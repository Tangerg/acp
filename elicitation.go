package acp

import (
	"context"
	"errors"
	"fmt"

	"github.com/Tangerg/acp/jsonrpc"
)

// ElicitationHandlers is a client's ability to put an elicitation in front of the
// user. The two modes are two independent capabilities, so they are two fields,
// and each advertises itself. Both arrive through one method, so a mode with no
// handler is refused with invalid-params: the method was advertised, the mode
// inside it was not.
//
// A handler receives the request and its Value, already asserted to the mode
// that chose the handler.
type ElicitationHandlers struct {
	Form func(
		ctx context.Context,
		conn *ClientConn,
		request *CreateElicitationRequest,
		mode *ElicitationFormMode,
	) (*CreateElicitationResponse, error)

	// Returning accept from URL consents to start the out-of-band interaction
	// and keeps its ID outstanding until the agent sends a completion; every
	// other action releases the ID.
	URL func(
		ctx context.Context,
		conn *ClientConn,
		request *CreateElicitationRequest,
		mode *ElicitationURLMode,
	) (*CreateElicitationResponse, error)

	// Complete is optional even with URL set, because an agent "MAY send
	// elicitation/complete". Without it the client still tracks accepted
	// interactions and ignores completions it does not recognise.
	Complete func(ctx context.Context, conn *ClientConn, notification *CompleteElicitationNotification)
}

// check refuses a group that renders no mode, and a completion handler no mode
// could reach.
func (e *ElicitationHandlers) check() error {
	if e == nil {
		return nil
	}
	if e.Form == nil && e.URL == nil {
		return errors.New("acp: ElicitationHandlers serves neither mode; set Form, URL, or both")
	}
	if e.URL == nil && e.Complete != nil {
		return errors.New("acp: ElicitationHandlers.Complete is set without URL, so it could never run")
	}
	return nil
}

// capabilities derives the advertisement. A mode without a handler is absent
// rather than false: a present `{}` is the only yes.
func (e *ElicitationHandlers) capabilities() Opt[ElicitationCapabilities] {
	if e == nil {
		return Opt[ElicitationCapabilities]{}
	}
	var advertised ElicitationCapabilities
	if e.Form != nil {
		advertised.Form = OptValue(ElicitationFormCapabilities{})
	}
	if e.URL != nil {
		advertised.URL = OptValue(ElicitationURLCapabilities{})
	}
	return OptValue(advertised)
}

// unserved reports the modes a stated advertisement claims that no handler
// renders. Advertising fewer modes than the handlers serve is the client's
// choice.
func (e *ElicitationHandlers) unserved(stated ClientCapabilities) []string {
	var unserved []string
	for _, mode := range []struct {
		elicitationMode
		served bool
	}{
		{elicitationForm, e != nil && e.Form != nil},
		{elicitationURL, e != nil && e.URL != nil},
	} {
		if mode.advertisedIn(stated) && !mode.served {
			unserved = append(unserved, mode.capability+" advertises a mode with no handler that renders it")
		}
	}
	return unserved
}

// CreateElicitationParams describes a form or URL interaction. Construct it with
// [NewFormElicitation] or [NewURLElicitation]. It can be reused across sessions.
// Sending its zero value returns an error.
type CreateElicitationParams struct {
	Message string
	// ToolCallID associates a session-scoped interaction with a tool call.
	// [AgentConn.CreateElicitation] rejects it on a request-scoped interaction.
	ToolCallID Opt[ToolCallID]
	Meta       Opt[Meta]

	mode CreateElicitationRequestValue
}

// NewFormElicitation takes a private copy of the requested form. Each send
// binds it to the session or inbound request that issued the operation.
func NewFormElicitation(message string, schema ElicitationSchema) *CreateElicitationParams {
	return &CreateElicitationParams{Message: message, mode: &ElicitationFormMode{RequestedSchema: deepCopy(schema)}}
}

// NewURLElicitation prepares an out-of-band interaction. An accepted ID
// belongs to its connection until completion or eviction at the configured limit.
func NewURLElicitation(message string, id ElicitationID, url string) *CreateElicitationParams {
	return &CreateElicitationParams{Message: message, mode: &ElicitationURLMode{ElicitationID: id, URL: url}}
}

// accepted reports an answer that consents to the elicitation, which for a URL
// mode is what makes its identifier outstanding.
func (c *CreateElicitationResponse) accepted() bool {
	_, accepted := c.acceptedAction()
	return accepted
}

func (c *CreateElicitationResponse) acceptedAction() (*ElicitationAcceptAction, bool) {
	if c == nil {
		return nil, false
	}
	action, accepted := c.Value.(*ElicitationAcceptAction)
	return action, accepted && action != nil
}

// Both wire modes refer to the same two scope definitions in the schema.
type elicitationScope interface {
	ElicitationFormModeValue
	ElicitationURLModeValue
}

func (c *AgentConn) createElicitation(
	ctx context.Context,
	params *CreateElicitationParams,
	scope elicitationScope,
	parent *inboundRequest,
) (*CreateElicitationResponse, error) {
	if params == nil {
		params = new(CreateElicitationParams)
	}
	request := &CreateElicitationRequest{Message: params.Message, Meta: params.Meta}
	switch mode := params.mode.(type) {
	case *ElicitationURLMode:
		page := *mode
		page.Value = scope
		request.Value = &page
		return c.createURLElicitation(ctx, request, page.ElicitationID, parent)
	case *ElicitationFormMode:
		form := *mode
		form.Value = scope
		request.Value = &form
		return c.createFormElicitation(ctx, request, form.RequestedSchema, parent)
	default:
		return nil, errors.New("acp: create a form or URL elicitation before sending it")
	}
}

func (c *AgentConn) createFormElicitation(
	ctx context.Context, request *CreateElicitationRequest, schema ElicitationSchema, parent *inboundRequest,
) (*CreateElicitationResponse, error) {
	form, err := newCompiledForm(schema)
	if err != nil {
		return nil, err
	}
	call, err := c.sendElicitation(ctx, request, parent, nil, nil)
	if err != nil {
		return nil, err
	}
	response, err := awaitFor[CreateElicitationResponse](ctx, c.link, call)
	if err != nil {
		return nil, err
	}
	if bad := form.validateResponse(ctx, response); bad != nil {
		return nil, bad
	}
	return response, nil
}

// createURLElicitation reserves the ID before the request can reach the wire.
// The response, even one arriving after the caller left, alone decides whether
// the interaction became outstanding.
func (c *AgentConn) createURLElicitation(
	ctx context.Context,
	request *CreateElicitationRequest,
	id ElicitationID,
	parent *inboundRequest,
) (*CreateElicitationResponse, error) {
	reservation, err := c.elicitations.reserve(id)
	if err != nil {
		return nil, err
	}
	response := new(CreateElicitationResponse)
	reject := func() { reservation.decide(false) }
	call, err := c.sendElicitation(ctx, request, parent, func(answer *jsonrpc.Response) error {
		if decodeErr := decodeResponse(answer, response); decodeErr != nil {
			reject()
			return decodeErr
		}
		reservation.decide(response.accepted())
		return nil
	}, reject)
	if err != nil {
		reject()
		return nil, err
	}
	if _, awaitErr := c.await(ctx, call); awaitErr != nil {
		return nil, awaitErr
	}
	return response, nil
}

// sendElicitation holds a request-scoped elicitation's parent send gate during
// the write, so the write commits before the parent's answer.
func (c *AgentConn) sendElicitation(
	ctx context.Context,
	request *CreateElicitationRequest,
	parent *inboundRequest,
	accept func(*jsonrpc.Response) error,
	abandon func(),
) (outboundCall, error) {
	if parent != nil {
		if err := parent.beginSending(ctx); err != nil {
			return outboundCall{}, err
		}
		defer parent.finishSending()
	}
	return c.sendStandard(ctx, methodElicitationCreate, request, accept, abandon)
}

// An elicitationMode is one of the two shapes a client can render, as the
// parameter capability that advertises it.
type elicitationMode struct {
	parameterCapability
	// leaf is the capability's path under clientCapabilities.
	leaf string
	get  func(ElicitationCapabilities) bool
}

// advertisedIn reads the mode from a client advertisement; an absent elicitation
// object advertises no mode.
func (m elicitationMode) advertisedIn(client ClientCapabilities) bool {
	elicitation, _ := client.Elicitation.Get()
	return m.get(elicitation)
}

func newElicitationMode(tag, leaf string, get func(ElicitationCapabilities) bool) elicitationMode {
	mode := elicitationMode{leaf: leaf, get: get}
	mode.parameterCapability = parameterCapability{
		value:      fmt.Sprintf("a %q elicitation", tag),
		capability: "clientCapabilities." + leaf,
		advertised: func(n *Negotiated) bool { return mode.advertisedIn(n.ClientCapabilities) },
	}
	return mode
}

var (
	elicitationForm = newElicitationMode(createElicitationRequestValueFormTag, "elicitation.form",
		func(c ElicitationCapabilities) bool { return hasCapability(c.Form) })
	elicitationURL = newElicitationMode(createElicitationRequestValueURLTag, "elicitation.url",
		func(c ElicitationCapabilities) bool { return hasCapability(c.URL) })
)

// anyElicitationMode reports whether a client can render anything. The RFD is
// explicit that a present elicitation object with no mode advertises no modes,
// so it does not advertise the method either.
func anyElicitationMode(client ClientCapabilities) bool {
	return elicitationForm.advertisedIn(client) || elicitationURL.advertisedIn(client)
}

func elicitationModeOf(value CreateElicitationRequestValue) (elicitationMode, bool) {
	switch value.(type) {
	case *ElicitationFormMode:
		return elicitationForm, true
	case *ElicitationURLMode:
		return elicitationURL, true
	default:
		return elicitationMode{}, false
	}
}

// registerElicitation checks the advertised mode before reserving a URL ID or
// starting a handler. A client can offer a subset of the modes it implements.
func (c *ClientConn) registerElicitation(call *inboundRequest, request *CreateElicitationRequest) registration {
	if mode, known := elicitationModeOf(request.Value); known && !mode.advertised(c.negotiation.agreed()) {
		return answered(nil, mode.refusedInbound())
	}
	url, isURL := request.Value.(*ElicitationURLMode)
	if !isURL {
		return registration{}
	}
	reservation, err := c.elicitations.reserve(url.ElicitationID)
	if errors.Is(err, errElicitationIDInUse) {
		return answered(nil, newError(ErrorCodeInvalidParams, "%s", err))
	}
	if err != nil {
		return answered(nil, err)
	}
	call.replyReady = func(result any) {
		response, _ := result.(*CreateElicitationResponse)
		reservation.decide(response.accepted())
	}
	return registration{}
}

// serveElicitation routes an elicitation to the handler for its mode. A form is
// compiled before the handler sees it and the handler's answer is held to it.
func serveElicitation(
	handlers ElicitationHandlers,
) func(context.Context, *ClientConn, *CreateElicitationRequest) (*CreateElicitationResponse, error) {
	return func(ctx context.Context, c *ClientConn, request *CreateElicitationRequest) (
		*CreateElicitationResponse, error,
	) {
		switch mode := request.Value.(type) {
		case *ElicitationFormMode:
			form, err := newCompiledForm(mode.RequestedSchema)
			if err != nil {
				return nil, newError(ErrorCodeInvalidParams, "%s", err)
			}
			response, err := handlers.Form(ctx, c, request, mode)
			if err != nil || response == nil {
				return response, err
			}
			if bad := form.validateResponse(ctx, response); bad != nil {
				// The answer violates the peer's valid schema, so the fault is this
				// handler's rather than the request's.
				return nil, fmt.Errorf("acp: the form handler's answer is invalid: %w", bad)
			}
			return response, nil
		case *ElicitationURLMode:
			return handlers.URL(ctx, c, request, mode)
		default:
			// The catch-all included: guessing which known mode a future one
			// resembles would be worse than saying it is not implemented.
			return nil, newError(ErrorCodeInvalidParams, "the elicitation names a mode this package does not implement")
		}
	}
}

// serveCompletion clears a URL elicitation and then tells the application.
// "Clients MUST ignore notifications referencing unknown or already-completed
// IDs", and only the connection holds the set to tell them apart.
func serveCompletion(
	complete func(context.Context, *ClientConn, *CompleteElicitationNotification),
) func(context.Context, *ClientConn, *CompleteElicitationNotification) {
	return func(ctx context.Context, c *ClientConn, notification *CompleteElicitationNotification) {
		if c.elicitations.receiveCompletion(notification.ElicitationID) && complete != nil {
			complete(ctx, c, notification)
		}
	}
}

// The request a handler is serving travels on its context, because no handle
// names an inbound call: its identifier is not handed out. The connection knows
// it already, to answer it.
type servingRequestKey struct{}

func withServingRequest(ctx context.Context, request *inboundRequest) context.Context {
	return context.WithValue(ctx, servingRequestKey{}, request)
}

func servingRequest(ctx context.Context) (*inboundRequest, bool) {
	request, serving := ctx.Value(servingRequestKey{}).(*inboundRequest)
	return request, serving
}
