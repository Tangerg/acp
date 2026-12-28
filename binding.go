package acp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"

	"github.com/Tangerg/acp/jsonrpc"
)

// A methodBinding decodes the parameters at admission. The worker receives the
// action bound to that typed request, even when a later message renegotiates the
// link.
type methodBinding[Conn any] struct {
	request func(*dispatch[Conn], *inboundRequest) registration
	notify  func(context.Context, Conn, *jsonrpc.Request) error
}

// A requestHandler serves one method for the application. Conn is the handle the
// method is scoped to: a connection or a session.
type requestHandler[Conn, Request, Response any] func(context.Context, Conn, Request) (*Response, error)

type notificationHandler[Conn, Params any] func(context.Context, Conn, *Params)

// A registrar admits a request on the ordered delivery loop, before its handler
// starts. Returning a registration that already runs answers without the handler.
type registrar[Conn, Params any] func(Conn, *inboundRequest, *Params) registration

func bindRequest[Conn, Params any](prepare func(*dispatch[Conn], *inboundRequest, *Params) registration) *methodBinding[Conn] {
	return &methodBinding[Conn]{request: func(d *dispatch[Conn], call *inboundRequest) registration {
		params, err := decodeParams[Params](&call.Request)
		if err != nil {
			return answered(nil, err)
		}
		return prepare(d, call, params)
	}}
}

func handled[Conn, Params, Response any](handler requestHandler[Conn, *Params, Response]) *methodBinding[Conn] {
	return admitted(handler, nil)
}

func admitted[Conn, Params, Response any](handler requestHandler[Conn, *Params, Response], register registrar[Conn, Params]) *methodBinding[Conn] {
	if handler == nil {
		return nil
	}
	return bindRequest(func(d *dispatch[Conn], call *inboundRequest, params *Params) registration {
		var entry registration
		if register != nil {
			entry = register(d.conn, call, params)
			if entry.run != nil {
				return entry
			}
		}
		entry.run = func() (any, error) {
			response, err := handler(call.ctx, d.conn, params)
			if err != nil {
				return nil, err
			}
			if response == nil {
				return nil, newError(ErrorCodeInternalError, "handler for method %q returned a nil response", call.Method)
			}
			if checked, ok := any(response).(outboundChecked); ok {
				if checkErr := checked.checkOutbound(d.negotiation.agreed()); checkErr != nil {
					return nil, fmt.Errorf("acp: the handler for %q returned a response the negotiated capabilities do not permit: %w",
						call.Method, checkErr)
				}
			}
			return response, nil
		}
		return entry
	})
}

func notified[Conn, Params any](handler notificationHandler[Conn, Params]) *methodBinding[Conn] {
	return &methodBinding[Conn]{notify: func(ctx context.Context, conn Conn, request *jsonrpc.Request) error {
		params, err := decodeParams[Params](request)
		if err != nil {
			return err
		}
		handler(ctx, conn, params)
		return nil
	}}
}

// bindExtension serves every method the specification does not define. Only a name
// reserved for extensions reaches a fallback, which keeps today's fallback from
// claiming tomorrow's standard method. Any other request is answered as not
// implemented and any other notification is ignored, as the protocol asks.
func bindExtension[Conn any](callFallback func(context.Context, Conn, *ExtRequest) (any, error), notifyFallback notificationHandler[Conn, ExtNotification]) *methodBinding[Conn] {
	return &methodBinding[Conn]{
		request: func(d *dispatch[Conn], call *inboundRequest) registration {
			if callFallback == nil || !reservedForExtensions(call.Method) {
				return answered(nil, methodNotImplemented(call.Method))
			}
			extension := &ExtRequest{Method: call.Method, Params: call.Params}
			return registration{run: func() (any, error) {
				result, err := callFallback(call.ctx, d.conn, extension)
				if result == nil && err == nil {
					return struct{}{}, nil
				}
				return result, err
			}}
		},
		notify: func(ctx context.Context, conn Conn, request *jsonrpc.Request) error {
			if notifyFallback != nil && reservedForExtensions(request.Method) {
				notifyFallback(ctx, conn, &ExtNotification{Method: request.Method, Params: request.Params})
			}
			return nil
		},
	}
}

// emptyParams stands in for an absent or null params member, both of which the
// schema permits wherever a method requires no property.
var emptyParams = json.RawMessage(`{}`)

// decodeParams decodes a request's params into the method's own type. A failure
// is the peer sending something the schema does not permit.
func decodeParams[Params any](request *jsonrpc.Request) (*Params, error) {
	raw := request.Params
	if len(raw) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		raw = emptyParams
	}
	params := new(Params)
	if err := json.Unmarshal(raw, params); err != nil {
		return nil, newError(ErrorCodeInvalidParams, "params for method %q are invalid: %s", request.Method, err)
	}
	return params, nil
}

// A sessionScoped request names the session it belongs to, which is what lets
// one row hand a handle to every handler that needs one.
type sessionScoped interface {
	sessionID() SessionID
}

func (x *LoadSessionRequest) sessionID() SessionID            { return x.SessionID }
func (x *ResumeSessionRequest) sessionID() SessionID          { return x.SessionID }
func (x *SetSessionModeRequest) sessionID() SessionID         { return x.SessionID }
func (x *SetSessionConfigOptionRequest) sessionID() SessionID { return x.SessionID }
func (x *DeleteSessionRequest) sessionID() SessionID          { return x.SessionID }
func (x *CloseSessionRequest) sessionID() SessionID           { return x.SessionID }
