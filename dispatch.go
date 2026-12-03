package acp

import (
	"context"
	"maps"

	"github.com/Tangerg/acp/jsonrpc"
)

// A dispatcher is one peer's inbound half of the protocol: the standard methods
// it serves, and where the extension methods it does not define go. One client
// or agent shares it across its connections; a [dispatch] serves one of them.
type dispatcher[Conn any] struct {
	serving        methodSide
	methods        map[string]*methodBinding[Conn]
	callFallback   func(context.Context, Conn, *ExtRequest) (any, error)
	notifyFallback func(context.Context, Conn, *ExtNotification)
}

// newDispatcher keeps the rows that are bound: a method whose handler is not set
// has no row, so it is neither advertised nor dispatched to.
func newDispatcher[Conn any](
	serving methodSide,
	methods map[string]*methodBinding[Conn],
	callFallback func(context.Context, Conn, *ExtRequest) (any, error),
	notifyFallback func(context.Context, Conn, *ExtNotification),
) *dispatcher[Conn] {
	maps.DeleteFunc(methods, func(_ string, binding *methodBinding[Conn]) bool { return binding == nil })
	return &dispatcher[Conn]{
		serving:        serving,
		methods:        methods,
		callFallback:   callFallback,
		notifyFallback: notifyFallback,
	}
}

// serves reports whether a standard method has a row, which is what a derived
// advertisement and a stated one are both held to.
func (d *dispatcher[Conn]) serves(method string) bool {
	_, bound := d.methods[method]
	return bound
}

// A dispatch is a dispatcher serving one connection, and that connection's link
// side.
type dispatch[Conn any] struct {
	*dispatcher[Conn]
	conn        Conn
	negotiation *negotiation
}

// judge selects the binding under the agreement at this point in wire order.
// An extension has no standard binding and keeps its raw parameters.
func (d *dispatch[Conn]) judge(request *jsonrpc.Request) (*methodBinding[Conn], *Error) {
	method := request.Method
	agreed := d.negotiation.agreed()
	// Anything else served before initialize would be served under capabilities
	// nobody has exchanged.
	if agreed == nil && method != methodInitialize {
		return nil, newError(ErrorCodeInvalidRequest, "method %q arrived before initialize", method)
	}
	descriptor, standard := standardMethods[method]
	if !standard {
		return nil, nil
	}
	switch {
	case request.IsCall() && descriptor.shape == shapeNotification:
		return nil, newError(ErrorCodeMethodNotFound, "method %q is a notification and has no request form", method)
	case !request.IsCall() && descriptor.shape == shapeRequest:
		return nil, newError(ErrorCodeMethodNotFound, "method %q is a request and arrived without an id", method)
	case descriptor.side != d.serving && descriptor.side != sideProtocol:
		return nil, newError(ErrorCodeMethodNotFound, "method %q is served by the other peer", method)
	}
	if agreed != nil {
		if refusal := agreed.refusesInbound(method); refusal != nil {
			return nil, refusal
		}
	}
	binding, bound := d.methods[method]
	if !bound {
		return nil, methodNotImplemented(method)
	}
	return binding, nil
}

func (d *dispatch[Conn]) register(call *inboundRequest) registration {
	binding, refusal := d.judge(&call.Request)
	switch {
	case refusal != nil:
		return answered(nil, refusal)
	case binding != nil:
		return binding.request(d, call)
	case d.callFallback == nil || !reservedForExtensions(call.Method):
		return answered(nil, methodNotImplemented(call.Method))
	}
	extension := &ExtRequest{Method: call.Method, Params: call.Params}
	return registration{run: func() (any, error) {
		result, err := d.callFallback(call.ctx, d.conn, extension)
		if result == nil && err == nil {
			return struct{}{}, nil
		}
		return result, err
	}}
}

// serveNotification handles one notification on the ordered delivery loop. One
// this side does not recognise is ignored silently, as the protocol asks, which
// also keeps today's fallback from claiming tomorrow's standard notification. A
// standard one it refuses is returned to be logged.
func (d *dispatch[Conn]) serveNotification(ctx context.Context, request *jsonrpc.Request) error {
	binding, refusal := d.judge(request)
	switch {
	case refusal != nil:
		return refusal
	case binding != nil:
		return binding.notify(ctx, d.conn, request)
	case d.notifyFallback != nil && reservedForExtensions(request.Method):
		d.notifyFallback(ctx, d.conn, &ExtNotification{Method: request.Method, Params: request.Params})
	}
	return nil
}

func methodNotImplemented(method string) *Error {
	return newError(ErrorCodeMethodNotFound, "method %q is not implemented", method)
}
