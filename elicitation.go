package acp

import (
	"cmp"
	"context"
	"errors"
	"fmt"

	"github.com/Tangerg/acp/jsonrpc"
)

// ElicitationHandlers renders the modes advertised by a client. Each handler
// receives its request and the corresponding typed mode. The client refuses
// every unadvertised mode with invalid params before invoking a handler.
// Identify the requesting agent and let users decline or cancel either mode.
type ElicitationHandlers struct {
	// Form lets users review and edit their answers before submission.
	Form func(ctx context.Context, conn *ClientConn, request *CreateElicitationRequest, mode *ElicitationFormMode) (*CreateElicitationResponse, error)

	// URL shows the full URL and target host. Open it in a secure context only
	// after explicit consent. Prefetching would contact the host before consent.
	// Returning accept keeps its ID outstanding until completion or disconnect.
	URL func(ctx context.Context, conn *ClientConn, request *CreateElicitationRequest, mode *ElicitationURLMode) (*CreateElicitationResponse, error)

	// Complete is optional even with URL set, because an agent "MAY send
	// elicitation/complete". Without it the client still tracks accepted
	// interactions and ignores completions it does not recognise.
	Complete func(ctx context.Context, conn *ClientConn, notification *CompleteElicitationNotification)
}

// capabilities derives the modes the configured handlers can render.
func (e *ElicitationHandlers) capabilities() (Opt[ElicitationCapabilities], error) {
	var absent Opt[ElicitationCapabilities]
	if e == nil {
		return absent, nil
	}
	var modes ElicitationCapabilities
	if e.Form != nil {
		elicitationForm.set(&modes)
	}
	switch {
	case e.URL != nil:
		elicitationURL.set(&modes)
	case e.Complete != nil:
		return absent, errors.New("acp: ElicitationHandlers.Complete requires URL")
	case e.Form == nil:
		return absent, errors.New("acp: ElicitationHandlers requires Form, URL, or both")
	}
	return OptValue(modes), nil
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

// NewFormElicitation takes a private copy of a form for non-sensitive input.
// Each send binds it to the session or inbound request that issued it.
// Use [NewURLElicitation] for credentials and other sensitive interactions.
func NewFormElicitation(message string, schema ElicitationSchema) *CreateElicitationParams {
	return &CreateElicitationParams{Message: message, mode: &ElicitationFormMode{RequestedSchema: deepCopy(schema)}}
}

// NewURLElicitation prepares an out-of-band interaction. An accepted ID
// belongs to its connection until completion or connection shutdown.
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

// An elicitationScope is a session or a request. Both wire modes refer to the
// same two scope definitions in the schema.
type elicitationScope interface {
	ElicitationFormModeValue
	ElicitationURLModeValue
}

func (c *AgentConn) createElicitation(ctx context.Context, params *CreateElicitationParams, scope elicitationScope, parent *inboundRequest) (*CreateElicitationResponse, error) {
	params = cmp.Or(params, new(CreateElicitationParams))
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

func (c *AgentConn) createFormElicitation(ctx context.Context, request *CreateElicitationRequest, schema ElicitationSchema, parent *inboundRequest) (*CreateElicitationResponse, error) {
	form, err := newCompiledForm(schema)
	if err != nil {
		return nil, fmt.Errorf("acp: %w", err)
	}
	call, err := c.sendElicitation(ctx, request, parent, callObserver{})
	if err != nil {
		return nil, err
	}
	response, err := awaitFor[CreateElicitationResponse](ctx, c.link, call)
	if err != nil {
		return nil, err
	}
	if answerErr := form.validateResponse(ctx, response); answerErr != nil {
		return nil, fmt.Errorf("acp: %w", answerErr)
	}
	return response, nil
}

// createURLElicitation reserves the ID before the request can reach the wire.
// The response, even one arriving after the caller left, alone decides whether
// the interaction became outstanding.
func (c *AgentConn) createURLElicitation(ctx context.Context, request *CreateElicitationRequest, id ElicitationID, parent *inboundRequest) (*CreateElicitationResponse, error) {
	reservation, err := c.elicitations.reserve(id)
	if err != nil {
		return nil, err
	}
	response := new(CreateElicitationResponse)
	reject := func() { reservation.finish(false) }
	call, err := c.sendElicitation(ctx, request, parent, callObserver{
		accept: func(answer *jsonrpc.Response) error {
			if decodeErr := decodeResponse(answer, response); decodeErr != nil {
				reject()
				return decodeErr
			}
			reservation.finish(response.accepted())
			return nil
		},
		abandon: reject,
	})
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
func (c *AgentConn) sendElicitation(ctx context.Context, request *CreateElicitationRequest, parent *inboundRequest, observer callObserver) (outboundCall, error) {
	if parent != nil {
		if err := parent.beginSending(ctx); err != nil {
			return outboundCall{}, err
		}
		defer parent.finishSending()
	}
	return c.sendStandard(ctx, methodElicitationCreate, request, observer)
}

// An elicitationMode is one of the two shapes a client can render, as the
// parameter capability that advertises it.
type elicitationMode struct {
	parameterCapability
	// leaf is the capability's path under clientCapabilities.
	leaf string
	capabilityField[ElicitationCapabilities]
}

// advertisedIn reads the mode from a client advertisement; an absent elicitation
// object advertises no mode.
func (m elicitationMode) advertisedIn(client *ClientCapabilities) bool {
	elicitation, _ := client.Elicitation.Get()
	return m.get(&elicitation)
}

func newElicitationMode(tag, leaf string, field capabilityField[ElicitationCapabilities]) elicitationMode {
	mode := elicitationMode{leaf: leaf, capabilityField: field}
	mode.parameterCapability = parameterCapability{
		value:      fmt.Sprintf("a %q elicitation", tag),
		capability: "clientCapabilities." + leaf,
		advertised: func(n *Negotiated) bool { return mode.advertisedIn(&n.ClientCapabilities) },
	}
	return mode
}

var (
	elicitationForm = newElicitationMode(createElicitationRequestValueFormTag, "elicitation.form",
		objectField(func(c *ElicitationCapabilities) *Opt[ElicitationFormCapabilities] { return &c.Form }))
	elicitationURL = newElicitationMode(createElicitationRequestValueURLTag, "elicitation.url",
		objectField(func(c *ElicitationCapabilities) *Opt[ElicitationURLCapabilities] { return &c.URL }))
)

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
		return answered(nil, newError(ErrorCodeInvalidParams,
			"URL elicitation identifier %q is already in use", url.ElicitationID))
	}
	if err != nil {
		return answered(nil, err)
	}
	call.replyReady = func(result any) {
		response, _ := result.(*CreateElicitationResponse)
		reservation.finish(response.accepted())
	}
	return registration{}
}

// serveElicitation routes an elicitation to the handler for its mode. A form is
// compiled before the handler sees it and the handler's answer is held to it.
func serveElicitation(handlers ElicitationHandlers) requestHandler[*ClientConn, *CreateElicitationRequest, CreateElicitationResponse] {
	return func(ctx context.Context, c *ClientConn, request *CreateElicitationRequest) (*CreateElicitationResponse, error) {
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
			if answerErr := form.validateResponse(ctx, response); answerErr != nil {
				// The answer violates the peer's valid schema, so the fault is this
				// handler's rather than the request's.
				return nil, fmt.Errorf("the form handler's answer is invalid: %w", answerErr)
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
func serveCompletion(complete notificationHandler[*ClientConn, CompleteElicitationNotification]) notificationHandler[*ClientConn, CompleteElicitationNotification] {
	return func(ctx context.Context, c *ClientConn, notification *CompleteElicitationNotification) {
		if c.elicitations.receiveCompletion(notification.ElicitationID) && complete != nil {
			complete(ctx, c, notification)
		}
	}
}

// servingRequestKey is where a handler's context carries the request it is
// serving, because no handle names an inbound call: its identifier is not handed
// out. The connection knows it already, to answer it.
type servingRequestKey struct{}

func withServingRequest(ctx context.Context, request *inboundRequest) context.Context {
	return context.WithValue(ctx, servingRequestKey{}, request)
}

func servingRequest(ctx context.Context) (*inboundRequest, bool) {
	request, serving := ctx.Value(servingRequestKey{}).(*inboundRequest)
	return request, serving
}
