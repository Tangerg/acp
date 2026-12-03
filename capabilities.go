package acp

import (
	"maps"
	"slices"
)

// The capability table: on what condition a peer may be asked to serve each
// standard method.
//
// It is hand-maintained because the schema links a method to its gating
// capability only in prose. capabilities_internals_test.go holds it against the
// generated method table in both directions, so a schema release that adds or
// drops a method fails rather than leaving a hole in the gate.

// A methodCapability is the advertisement that gates a method: one leaf of one
// side's capabilities, read and written through the same descriptor so that the
// gate and the derived advertisement cannot name different leaves.
type methodCapability interface {
	path() string
	advertisedBy(agreed *Negotiated) bool
}

// A capabilityLeaf is one leaf of [AgentCapabilities] or [ClientCapabilities].
// set is nil where the advertisement is derived from a handler group rather than
// from one handler.
type capabilityLeaf[Capabilities any] struct {
	leafPath string
	// of picks the side of the agreement the leaf belongs to.
	of func(*Negotiated) *Capabilities
	capabilityField[Capabilities]
}

type capabilityField[C any] struct {
	get func(*C) bool
	set func(*C)
}

func boolField[C any](field func(*C) *bool) capabilityField[C] {
	return capabilityField[C]{
		get: func(c *C) bool { return *field(c) },
		set: func(c *C) { *field(c) = true },
	}
}

func objectField[C, V any](field func(*C) *Opt[V]) capabilityField[C] {
	var empty V
	return capabilityField[C]{
		get: func(c *C) bool { return hasCapability(*field(c)) },
		set: func(c *C) { *field(c) = OptValue(empty) },
	}
}

func (c capabilityLeaf[Capabilities]) path() string { return c.leafPath }

func (c capabilityLeaf[Capabilities]) advertisedBy(agreed *Negotiated) bool {
	return c.get(c.of(agreed))
}

func agentLeaf(
	leaf string,
	field capabilityField[AgentCapabilities],
) capabilityLeaf[AgentCapabilities] {
	return capabilityLeaf[AgentCapabilities]{
		leafPath:        "agentCapabilities." + leaf,
		of:              func(agreed *Negotiated) *AgentCapabilities { return &agreed.AgentCapabilities },
		capabilityField: field,
	}
}

func clientLeaf(
	leaf string,
	field capabilityField[ClientCapabilities],
) capabilityLeaf[ClientCapabilities] {
	return capabilityLeaf[ClientCapabilities]{
		leafPath:        "clientCapabilities." + leaf,
		of:              func(agreed *Negotiated) *ClientCapabilities { return &agreed.ClientCapabilities },
		capabilityField: field,
	}
}

// gates maps every standard method to its gating capability. A nil entry is a
// baseline method no capability gates: the lifecycle, a turn, cancellation, and
// the two session methods an agent offers by data rather than by advertisement
// (modes and configuration options it returns from session/new).
var gates = map[string]methodCapability{
	methodInitialize:               nil,
	methodAuthenticate:             nil,
	methodSessionNew:               nil,
	methodSessionPrompt:            nil,
	methodSessionCancel:            nil,
	methodSessionUpdate:            nil,
	methodSessionRequestPermission: nil,
	methodSessionSetMode:           nil,
	methodSessionSetConfigOption:   nil,
	methodCancelRequest:            nil,

	methodSessionLoad: agentLeaf("loadSession",
		boolField(func(c *AgentCapabilities) *bool { return &c.LoadSession })),
	methodLogout: agentLeaf("auth.logout",
		objectField(func(c *AgentCapabilities) *Opt[LogoutCapabilities] { return &c.Auth.Logout })),
	methodSessionList: agentLeaf("sessionCapabilities.list",
		objectField(func(c *AgentCapabilities) *Opt[SessionListCapabilities] { return &c.SessionCapabilities.List })),
	methodSessionDelete: agentLeaf("sessionCapabilities.delete",
		objectField(func(c *AgentCapabilities) *Opt[SessionDeleteCapabilities] { return &c.SessionCapabilities.Delete })),
	methodSessionResume: agentLeaf("sessionCapabilities.resume",
		objectField(func(c *AgentCapabilities) *Opt[SessionResumeCapabilities] { return &c.SessionCapabilities.Resume })),
	methodSessionClose: agentLeaf("sessionCapabilities.close",
		objectField(func(c *AgentCapabilities) *Opt[SessionCloseCapabilities] { return &c.SessionCapabilities.Close })),

	methodFsReadTextFile: clientLeaf("fs.readTextFile",
		boolField(func(c *ClientCapabilities) *bool { return &c.Fs.ReadTextFile })),
	methodFsWriteTextFile: clientLeaf("fs.writeTextFile",
		boolField(func(c *ClientCapabilities) *bool { return &c.Fs.WriteTextFile })),
	// One boolean for all five terminal methods, which is why the handler group
	// is all five or none.
	methodTerminalCreate:      terminalCapability,
	methodTerminalOutput:      terminalCapability,
	methodTerminalWaitForExit: terminalCapability,
	methodTerminalKill:        terminalCapability,
	methodTerminalRelease:     terminalCapability,

	// The elicitation modes gate a parameter rather than a method; the method is
	// available when any mode is. elicitation/complete exists only to finish a
	// URL elicitation, so the url mode gates it.
	methodElicitationCreate:   clientLeaf("elicitation", capabilityField[ClientCapabilities]{get: anyElicitationMode}),
	methodElicitationComplete: clientLeaf(elicitationURL.leaf, capabilityField[ClientCapabilities]{get: elicitationURL.advertisedIn}),
}

var terminalCapability = clientLeaf("terminal",
	boolField(func(c *ClientCapabilities) *bool { return &c.Terminal }))

// hasCapability reads a capability object: a present `{}` is the only yes, and
// both absent and null are no.
func hasCapability[T any](capability Opt[T]) bool {
	_, present := capability.Get()
	return present
}

// advertise derives one side's advertisement from the methods it serves.
func advertise[Capabilities any](serves func(method string) bool) Capabilities {
	var advertised Capabilities
	for _, method := range slices.Sorted(maps.Keys(gates)) {
		if leaf, ok := gates[method].(capabilityLeaf[Capabilities]); ok && leaf.set != nil && serves(method) {
			leaf.set(&advertised)
		}
	}
	return advertised
}

// unservedMethods reports the methods a stated advertisement claims that its
// handlers do not serve, in a stable order.
func unservedMethods[Capabilities any](stated Capabilities, serves func(method string) bool) []string {
	var unserved []string
	for _, method := range slices.Sorted(maps.Keys(gates)) {
		if leaf, ok := gates[method].(capabilityLeaf[Capabilities]); ok && leaf.get(&stated) && !serves(method) {
			unserved = append(unserved, leaf.path()+" advertises "+method+" without the handler that serves it")
		}
	}
	return unserved
}
