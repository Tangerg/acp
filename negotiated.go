package acp

import (
	"sync"
	"sync/atomic"
)

// Negotiated is what initialize settled between the two peers: both sides'
// capabilities, identities and _meta, and the authentication methods the agent
// offered. The same value backs the capability gate, so [ClientConn.Negotiated]
// and [AgentConn.Negotiated] hand out a copy all the way down.
type Negotiated struct {
	ClientCapabilities ClientCapabilities
	ClientInfo         Opt[Implementation]
	ClientMeta         Opt[Meta]

	AgentCapabilities AgentCapabilities
	AgentInfo         Opt[Implementation]
	AgentMeta         Opt[Meta]

	// AuthMethods is where [ClientConn.Authenticate] takes its identifier from.
	AuthMethods []AuthMethod
}

// negotiation owns a connection's agreement. The agreement is replaced whole and
// read without copying, because once stored it is never mutated.
type negotiation struct {
	agreement atomic.Pointer[Negotiated]
	// opened closes once this side may send: on the client when initialize is
	// accepted, on the agent once the first accepted answer is on the wire, so
	// nothing it sends can precede the response that told the client what the
	// connection carries.
	opened   chan struct{}
	openOnce sync.Once
}

// handshakeIdentity copies the identity a peer advertises, once, at construction:
// the caller keeps its configuration and every connection encodes the copy.
func handshakeIdentity(info *Implementation, meta Meta) (Opt[Implementation], Opt[Meta]) {
	var configuredInfo Opt[Implementation]
	if info != nil {
		configuredInfo = OptValue(deepCopy(*info))
	}
	var configuredMeta Opt[Meta]
	if meta.Len() > 0 {
		configuredMeta = OptValue(deepCopy(meta))
	}
	return configuredInfo, configuredMeta
}

func newNegotiation() *negotiation {
	return &negotiation{opened: make(chan struct{})}
}

// agreed returns the current agreement, or nil before initialize was accepted.
func (n *negotiation) agreed() *Negotiated { return n.agreement.Load() }

func (n *negotiation) accept(request *InitializeRequest, response *InitializeResponse) {
	stored := deepCopy(Negotiated{
		ClientCapabilities: request.ClientCapabilities,
		ClientInfo:         request.ClientInfo,
		ClientMeta:         request.Meta,
		AgentCapabilities:  response.AgentCapabilities,
		AgentInfo:          response.AgentInfo,
		AgentMeta:          response.Meta,
		AuthMethods:        response.AuthMethods,
	})
	n.agreement.Store(&stored)
}

func (n *negotiation) open() { n.openOnce.Do(func() { close(n.opened) }) }

// advertises reports whether the agreement permits a standard method. A method
// with no gate row is no standard method, and nothing permits it.
func (n *Negotiated) advertises(method string) bool {
	gate, standard := gates[method]
	return standard && (gate == nil || gate.advertisedBy(n))
}

// refusesInbound answers a peer's request for a method this side never
// advertised: method-not-found, because that is what it was told. Only a
// standard method this side serves reaches it.
func (n *Negotiated) refusesInbound(method string) *Error {
	if n.advertises(method) {
		return nil
	}
	return newError(ErrorCodeMethodNotFound, "method %q was not advertised because %s is not set",
		method, gates[method].path())
}

// refusesOutbound refuses locally a call the peer never advertised. Only a
// standard method's own operation reaches it.
func (n *Negotiated) refusesOutbound(method string) error {
	if n.advertises(method) {
		return nil
	}
	return notAdvertised("method "+method, gates[method].path())
}

// authenticates checks an authenticate method identifier against what the agent
// offered. A terminal method is performed by running the agent again in a
// terminal, so the schema forbids passing it to authenticate.
func (n *Negotiated) authenticates(methodID AuthMethodID) error {
	return authenticationMethods(n.AuthMethods).accepts(methodID)
}
