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
	serving   methodSide
	methods   map[string]*methodBinding[Conn]
	extension *methodBinding[Conn]
}

// newDispatcher keeps the rows that are bound: a method whose handler is not set
// has no row, so it is neither advertised nor dispatched to.
func newDispatcher[Conn any](serving methodSide, methods map[string]*methodBinding[Conn], extension *methodBinding[Conn]) *dispatcher[Conn] {
	maps.DeleteFunc(methods, func(_ string, binding *methodBinding[Conn]) bool { return binding == nil })
	return &dispatcher[Conn]{serving: serving, methods: methods, extension: extension}
}

// serves reports whether a standard method has a row, which is what a derived
// advertisement and a stated one are both held to.
func (d *dispatcher[Conn]) serves(method string) bool {
	_, bound := d.methods[method]
	return bound
}

// A dispatch is a dispatcher serving one connection, as that link's receiver.
type dispatch[Conn any] struct {
	*dispatcher[Conn]
	conn        Conn
	negotiation *negotiation
}

// resolveBinding selects the binding that serves a request under the agreement at
// this point in wire order, or says why the peer may not be served.
func (d *dispatch[Conn]) resolveBinding(request *jsonrpc.Request) (*methodBinding[Conn], *Error) {
	method := request.Method
	agreed := d.negotiation.agreed()
	// Anything else served before initialize would be served under capabilities
	// nobody has exchanged.
	if agreed == nil && method != methodInitialize {
		return nil, newError(ErrorCodeInvalidRequest, "method %q arrived before initialize", method)
	}
	descriptor, standard := standardMethods[method]
	if !standard {
		return d.extension, nil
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
		if err := agreed.refusesInbound(method); err != nil {
			return nil, err
		}
	}
	binding, bound := d.methods[method]
	if !bound {
		return nil, methodNotImplemented(method)
	}
	return binding, nil
}

func (d *dispatch[Conn]) register(call *inboundRequest) registration {
	binding, err := d.resolveBinding(&call.Request)
	if err != nil {
		return answered(nil, err)
	}
	return binding.request(d, call)
}

func (d *dispatch[Conn]) serveNotification(ctx context.Context, request *jsonrpc.Request) error {
	binding, err := d.resolveBinding(request)
	if err != nil {
		return err
	}
	return binding.notify(ctx, d.conn, request)
}

func methodNotImplemented(method string) *Error {
	return newError(ErrorCodeMethodNotFound, "method %q is not implemented", method)
}
