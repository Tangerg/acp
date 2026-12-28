package main

import (
	"bytes"
	"errors"
	"fmt"
	"go/format"
	"slices"
	"strconv"
)

// The x-side values, which are also the names of meta.json's three directories.
const (
	sideNameAgent    = "agent"
	sideNameClient   = "client"
	sideNameProtocol = "protocol"
)

// sideConstants maps each x-side value to the Go constant the table emits.
var sideConstants = map[string]string{
	sideNameAgent:    "sideAgent",
	sideNameClient:   "sideClient",
	sideNameProtocol: "sideProtocol",
}

const (
	// Another protocol major needs a handshake and wire compatibility review.
	supportedProtocolMajor  = 1
	protocolVersionType     = "ProtocolVersion"
	protocolVersionConstant = "CurrentProtocolVersion"
)

// A MethodTable is meta.json: the protocol's method directory, keyed by an
// identifier and valued by the wire name.
type MethodTable struct {
	Version         int               `json:"version"`
	AgentMethods    map[string]string `json:"agentMethods"`
	ClientMethods   map[string]string `json:"clientMethods"`
	ProtocolMethods map[string]string `json:"protocolMethods"`
}

// A methodShape is whether a method expects a response.
type methodShape int

const (
	shapeRequest methodShape = iota
	shapeNotification
)

// goConstant is the name the emitted table gives the shape.
func (s methodShape) goConstant() string {
	if s == shapeNotification {
		return "shapeNotification"
	}
	return "shapeRequest"
}

// A Method is one entry of the generated table.
type Method struct {
	// Name is the wire name: "session/prompt".
	Name string
	// GoName is the unexported constant, from meta.json's identifier for the
	// method, because that identifier is what upstream chose to call it.
	GoName            string
	Side              string
	Shape             methodShape
	RequiresSessionID bool
	// Payloads are the definitions annotated with this method.
	Payloads []string
}

// sessionIDDefinition is the definition a payload's required property refers to
// when the payload is scoped to a session.
const sessionIDDefinition = "SessionId"

// planMethods builds the method table from meta.json and cross-checks it against
// the schema's own annotations and routing unions. A disagreement between them
// stops generation.
func planMethods(doc *Document, table *MethodTable) ([]*Method, error) {
	if table.Version != supportedProtocolMajor {
		return nil, fmt.Errorf("meta.json declares version %d, and only %d is implemented", table.Version, supportedProtocolMajor)
	}

	byName := make(map[string]*Method)
	for _, group := range []struct {
		side    string
		methods map[string]string
	}{
		{sideNameAgent, table.AgentMethods},
		{sideNameClient, table.ClientMethods},
		{sideNameProtocol, table.ProtocolMethods},
	} {
		for _, identifier := range sortedKeys(group.methods) {
			name := group.methods[identifier]
			if existing, seen := byName[name]; seen {
				return nil, fmt.Errorf("meta.json lists %q under both %s and %s, and a method served by "+
					"either peer is not implemented", name, existing.Side, group.side)
			}
			byName[name] = &Method{Name: name, GoName: "method" + goName(identifier), Side: group.side}
		}
	}

	for _, name := range sortedKeys(doc.Defs) {
		annotated := doc.Defs[name]
		if annotated.Method == "" {
			continue
		}
		method, listed := byName[annotated.Method]
		if !listed {
			return nil, fmt.Errorf("%s%s is annotated with method %q, which meta.json does not list",
				definitionPointer, name, annotated.Method)
		}
		if annotated.Side != method.Side {
			return nil, fmt.Errorf("meta.json lists %q as %s but %s says x-side %s",
				method.Name, method.Side, name, annotated.Side)
		}
		method.Payloads = append(method.Payloads, name)
	}

	routes, err := routingPayloads(doc)
	if err != nil {
		return nil, err
	}
	methods := make([]*Method, 0, len(byName))
	for _, name := range sortedKeys(byName) {
		method := byName[name]
		if shapeErr := finishMethod(doc, method, routes); shapeErr != nil {
			return nil, shapeErr
		}
		methods = append(methods, method)
	}
	return methods, nil
}

type payloadRole string

const (
	requestPayload      payloadRole = "Request"
	notificationPayload payloadRole = "Notification"
	responsePayload     payloadRole = "Response"
)

// routingPayloads is the role of every payload the schema's envelopes route. Each
// envelope is named for its sender. Requests and notifications are served by the
// recipient; responses are sent by the serving peer.
func routingPayloads(doc *Document) (map[string]payloadRole, error) {
	routes := make(map[string]payloadRole)
	for _, route := range []struct {
		envelope, side string
		role           payloadRole
	}{
		{"ClientRequest", sideNameAgent, requestPayload},
		{"ClientNotification", sideNameAgent, notificationPayload},
		{"AgentResponse", sideNameAgent, responsePayload},
		{"AgentRequest", sideNameClient, requestPayload},
		{"AgentNotification", sideNameClient, notificationPayload},
		{"ClientResponse", sideNameClient, responsePayload},
	} {
		envelope := doc.Defs[route.envelope]
		if envelope == nil {
			continue
		}
		property := "params"
		if route.role == responsePayload {
			property = "result"
		}
		for _, name := range envelopeRefs(envelope, property) {
			payload := doc.Defs[name]
			if payload == nil {
				return nil, fmt.Errorf("%s routes undefined payload %s", route.envelope, name)
			}
			// ExtRequest, ExtNotification and ExtResponse carry user-defined methods.
			if payload.Method == "" && name == "Ext"+string(route.role) {
				continue
			}
			if payload.Method == "" || payload.Side != route.side {
				return nil, fmt.Errorf("%s routes %s, which needs an x-method served by %s", route.envelope, name, route.side)
			}
			if previous, ok := routes[name]; ok && previous != route.role {
				return nil, fmt.Errorf("%s is routed as both %s and %s", name, previous, route.role)
			}
			routes[name] = route.role
		}
	}
	return routes, nil
}

// envelopeRefs returns the definitions an envelope's property, in any of the
// envelope's arms, refers to.
func envelopeRefs(envelope *Schema, property string) []string {
	var refs []string
	for _, arm := range append([]*Schema{envelope}, envelope.Arms()...) {
		if schema := arm.Properties[property]; schema != nil {
			refs = append(refs, collectRefs(schema)...)
		}
	}
	return refs
}

func collectRefs(schema *Schema) []string {
	if schema == nil {
		return nil
	}
	refs := []string{}
	if name := schema.RefName(); name != "" {
		refs = append(refs, name)
	}
	for _, list := range [][]*Schema{schema.AllOf, schema.AnyOf, schema.OneOf} {
		for _, child := range list {
			refs = append(refs, collectRefs(child)...)
		}
	}
	return refs
}

func finishMethod(doc *Document, method *Method, routes map[string]payloadRole) error {
	if len(method.Payloads) == 0 {
		return fmt.Errorf("meta.json lists %q, which no payload in the schema is annotated with", method.Name)
	}

	// A method has a response exactly when one of its payloads is listed as a
	// response result. A request payload without one, or a notification payload
	// with one, contradicts the routing unions.
	var request, notification, response bool
	for _, payload := range method.Payloads {
		switch routes[payload] {
		case responsePayload:
			response = true
			continue
		case requestPayload:
			request = true
		case notificationPayload:
			notification = true
		default:
			if method.Side != sideNameProtocol {
				return fmt.Errorf("%s is annotated with %q but no peer envelope routes it", payload, method.Name)
			}
			notification = true
		}
		schema := doc.Defs[payload]
		for name, property := range schema.Properties {
			if slices.Contains(schema.Required, name) && property.SoleRef() == sessionIDDefinition {
				method.RequiresSessionID = true
				break
			}
		}
	}
	switch {
	case request && notification:
		return fmt.Errorf("%q is routed both as a request and as a notification, which is not implemented",
			method.Name)
	case request != response:
		return fmt.Errorf("%q needs a request and its response to be routed together", method.Name)
	case response:
		method.Shape = shapeRequest
	default:
		method.Shape = shapeNotification
	}

	return nil
}

// emitMethods writes the protocol version and method directory from meta.json.
func emitMethods(methods []*Method, table *MethodTable) ([]byte, error) {
	var out bytes.Buffer
	out.WriteString(comment("", []string{
		generatedHeader,
		"",
		fmt.Sprintf("Source: schema/meta.json, version %d, cross-checked against the x-method and", table.Version),
		"x-side annotations and the routing unions in schema/schema.json.",
	}))
	out.WriteString("\npackage acp\n\n")
	fmt.Fprintf(&out, "// %s is the ACP major version this package speaks.\nconst %s %s = %d\n\n",
		protocolVersionConstant, protocolVersionConstant, protocolVersionType, table.Version)

	out.WriteString("// The wire names of the methods the specification defines.\nconst (\n")
	for _, method := range methods {
		fmt.Fprintf(&out, "\t%s = %s\n", method.GoName, strconv.Quote(method.Name))
	}
	out.WriteString(")\n\n")

	out.WriteString("// A methodSide is which peer serves a method.\ntype methodSide uint8\n\nconst (\n")
	out.WriteString("\t// sideAgent is served by the agent, so a client sends it.\n\tsideAgent methodSide = iota\n")
	out.WriteString("\t// sideClient is served by the client, so an agent sends it.\n\tsideClient\n")
	out.WriteString("\t// sideProtocol belongs to the connection rather than to either peer.\n\tsideProtocol\n)\n\n")

	out.WriteString("// A methodShape is whether a method expects a response.\ntype methodShape uint8\n\nconst (\n")
	out.WriteString("\t// shapeRequest expects a response.\n\tshapeRequest methodShape = iota\n")
	out.WriteString("\t// shapeNotification has none.\n\tshapeNotification\n)\n\n")

	out.WriteString("type methodDescriptor struct {\n\tside              methodSide\n\tshape             methodShape\n\trequiresSessionID bool\n}\n\n")

	out.WriteString(comment("", []string{
		"standardMethods is every method the specification defines, and the set the",
		"extension API reserves: a standard method has exactly one path through the",
		"typed codec, the capability gate and the session binding.",
	}))
	out.WriteString("var standardMethods = map[string]methodDescriptor{\n")
	for _, method := range methods {
		fmt.Fprintf(&out, "\t%s: {side: %s, shape: %s", method.GoName, sideConstants[method.Side],
			method.Shape.goConstant())
		if method.RequiresSessionID {
			out.WriteString(", requiresSessionID: true")
		}
		out.WriteString("},\n")
	}
	out.WriteString("}\n\n")

	out.WriteString("// isStandardMethod reports whether the specification defines name.\n")
	out.WriteString("func isStandardMethod(name string) bool {\n")
	out.WriteString("\t_, standard := standardMethods[name]\n\treturn standard\n}\n")

	formatted, err := format.Source(out.Bytes())
	if err != nil {
		return out.Bytes(), fmt.Errorf("the generated method table does not parse: %w", err)
	}
	return formatted, nil
}

func loadMethodTable(data []byte) (*MethodTable, error) {
	var table MethodTable
	if err := strictDecode(data, &table); err != nil {
		return nil, err
	}
	if len(table.AgentMethods) == 0 || len(table.ClientMethods) == 0 {
		return nil, errors.New("meta.json lists no methods for one of the two peers")
	}
	return &table, nil
}
