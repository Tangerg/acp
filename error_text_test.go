package acp_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/Tangerg/acp"
	"github.com/Tangerg/acp/jsonrpc"
)

const packagePrefix = "acp: "

func TestALocalErrorNamesThePackageOnce(t *testing.T) {
	allow := acp.PermissionOption{OptionID: "allow", Name: "Allow", Kind: acp.PermissionOptionKindAllowOnce}
	requestPermission := func(options ...acp.PermissionOption) func(context.Context, *acp.AgentSession) error {
		return func(ctx context.Context, session *acp.AgentSession) error {
			_, err := session.RequestPermission(ctx, &acp.RequestPermissionParams{
				ToolCall: acp.ToolCallUpdate{ToolCallID: "write"},
				Options:  options,
			})
			return err
		}
	}
	askForm := func(branch *acp.StringPropertySchema) func(context.Context, *acp.AgentSession) error {
		return func(ctx context.Context, session *acp.AgentSession) error {
			_, err := session.CreateElicitation(ctx, acp.NewFormElicitation("which branch?", acp.ElicitationSchema{
				Type:       acp.ElicitationSchemaTypeObject,
				Properties: map[string]acp.ElicitationPropertySchema{"branch": branch},
			}))
			return err
		}
	}

	for _, test := range []struct {
		name   string
		answer string
		ask    func(context.Context, *acp.AgentSession) error
	}{
		{"an option offered twice", `{}`, requestPermission(allow, allow)},
		{"an outcome that was not offered", `{"outcome":{"outcome":"selected","optionId":"other"}}`, requestPermission(allow)},
		{"a result that does not decode", `{}`, requestPermission(allow)},
		{"a form that does not compile", `{}`, askForm(&acp.StringPropertySchema{Pattern: acp.OptValue("[")})},
		{"an answer that does not match its form", `{"action":"accept","content":{"branch":5}}`, askForm(&acp.StringPropertySchema{})},
	} {
		t.Run(test.name, func(t *testing.T) {
			requireNamedOnce(t, inHandDrivenTurn(t, test.answer, test.ask))
		})
	}
	t.Run("params that do not encode", func(t *testing.T) {
		conn, _, ctx := rawAgentFor(t, testClient(t))
		requireNamedOnce(t, conn.Call(ctx, "_test/probe", func() {}, nil))
	})
	t.Run("metadata that does not encode", func(t *testing.T) {
		requireNamedOnce(t, new(acp.Meta).Set("key", func() {}))
	})
	t.Run("a connection its transport ended", func(t *testing.T) {
		conn, err := testClient(t).Connect(t.Context(), new(nilRequestTransport))
		if err != nil {
			t.Fatalf("Connect: %v", err)
		}
		requireNamedOnce(t, conn.Wait())
		ended := conn.Call(t.Context(), "_test/probe", nil, nil)
		if !errors.Is(ended, acp.ErrConnectionClosed) {
			t.Errorf("a call on the ended connection reported %v, want ErrConnectionClosed", ended)
		}
		requireNamedOnce(t, ended)
	})
}

func requireNamedOnce(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("the operation succeeded, so there is no error to read")
	}
	if message := err.Error(); !strings.HasPrefix(message, packagePrefix) || strings.Count(message, packagePrefix) != 1 {
		t.Errorf("the error reads %q, want %q once, at its start", message, packagePrefix)
	}
}

// inHandDrivenTurn runs ask in an agent's prompt handler, answers whatever it asks
// the client with result, and returns what ask reported.
func inHandDrivenTurn(t *testing.T, result string, ask func(context.Context, *acp.AgentSession) error) error {
	t.Helper()

	reported := make(chan error, 1)
	stream, ctx := rawClientFor(t, testAgent(t, func(ctx context.Context, session *acp.AgentSession, _ *acp.PromptRequest) (*acp.PromptResponse, error) {
		reported <- ask(ctx, session)
		return &acp.PromptResponse{StopReason: acp.StopReasonEndTurn}, nil
	}))
	for id, request := range []struct{ method, params string }{
		{"initialize", `{"protocolVersion":1,"clientCapabilities":{"elicitation":{"form":{}}}}`},
		{"session/new", `{"cwd":"/w","mcpServers":[]}`},
	} {
		if response := roundTrip(ctx, t, stream, int64(id), request.method, request.params); response.Error != nil {
			t.Fatalf("%s was refused: %s", request.method, response.Error)
		}
	}
	writeRaw(ctx, t, stream, `{"jsonrpc":"2.0","id":9,"method":"session/prompt","params":{"sessionId":"`+testSessionID+`","prompt":[]}}`)
	if question, asked := readRaw(ctx, t, stream).(*jsonrpc.Request); asked {
		writeRaw(ctx, t, stream, fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":%s}`, idOf(t, question), result))
	}
	return <-reported
}

// A nilRequestTransport answers the handshake and then breaks the Connection
// contract with a nil request.
type nilRequestTransport struct {
	answerThenEOF
}

func (t *nilRequestTransport) Connect(ctx context.Context) (acp.Connection, error) {
	if _, err := t.answerThenEOF.Connect(ctx); err != nil {
		return nil, err
	}
	return t, nil
}

func (t *nilRequestTransport) Read(ctx context.Context) (jsonrpc.Message, error) {
	message, err := t.answerThenEOF.Read(ctx)
	if errors.Is(err, io.EOF) {
		return (*jsonrpc.Request)(nil), nil
	}
	return message, err
}

// The peer is told what was wrong with its message. Which package said so is not
// part of that: the peer's own error names the package it uses.
func TestAPeerIsNotToldWhichPackageRefusedIt(t *testing.T) {
	const (
		permission = `{"sessionId":"s","toolCall":{"toolCallId":"write"},"options":[%s]}`
		allow      = `{"optionId":"allow","name":"Allow","kind":"allow_once"}`
		page       = `{"sessionId":"s","message":"sign in","mode":"url","elicitationId":"e","url":"https://example.invalid/"}`
	)
	for _, test := range []struct {
		name string
		// requests are sent in order, each with its own id unless sameID is set.
		requests []struct{ method, params string }
		sameID   bool
		code     acp.ErrorCode
		says     string
	}{
		{
			name:     "an option offered twice",
			requests: []struct{ method, params string }{{"session/request_permission", fmt.Sprintf(permission, allow+","+allow)}},
			code:     acp.ErrorCodeInvalidParams,
			says:     "offered more than once",
		},
		{
			name: "a form that does not compile",
			requests: []struct{ method, params string }{{"elicitation/create", `{"sessionId":"s","message":"which branch?","mode":"form",` +
				`"requestedSchema":{"type":"object","properties":{"branch":{"type":"string","pattern":"["}}}}`}},
			code: acp.ErrorCodeInvalidParams,
			says: "invalid elicitation schema",
		},
		{
			name:     "a URL identifier still in use",
			requests: []struct{ method, params string }{{"elicitation/create", page}, {"elicitation/create", page}},
			code:     acp.ErrorCodeInvalidParams,
			says:     "already in use",
		},
		{
			name: "a value the schema does not define",
			requests: []struct{ method, params string }{
				{"session/request_permission", fmt.Sprintf(permission, `{"optionId":"allow","name":"Allow","kind":"allow_twice"}`)},
			},
			code: acp.ErrorCodeInvalidParams,
			says: `"allow_twice" is not a PermissionOptionKind`,
		},
		{
			name: "a request id still being served",
			requests: []struct{ method, params string }{
				{"session/request_permission", fmt.Sprintf(permission, allow)},
				{"session/request_permission", fmt.Sprintf(permission, allow)},
			},
			sameID: true,
			code:   acp.ErrorCodeInvalidRequest,
			says:   "still being served",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			client, err := acp.NewClient(&acp.ClientConfig{
				SessionUpdate: func(context.Context, *acp.ClientConn, *acp.SessionNotification) {},
				RequestPermission: func(ctx context.Context, _ *acp.ClientConn, _ *acp.RequestPermissionRequest) (*acp.RequestPermissionResponse, error) {
					<-ctx.Done() // Held open so that its id stays in use.
					return nil, ctx.Err()
				},
				Elicitation: &acp.ElicitationHandlers{
					Form: func(context.Context, *acp.ClientConn, *acp.CreateElicitationRequest, *acp.ElicitationFormMode) (*acp.CreateElicitationResponse, error) {
						return &acp.CreateElicitationResponse{Value: &acp.CreateElicitationResponseDecline{}}, nil
					},
					URL: func(context.Context, *acp.ClientConn, *acp.CreateElicitationRequest, *acp.ElicitationURLMode) (*acp.CreateElicitationResponse, error) {
						return &acp.CreateElicitationResponse{Value: &acp.ElicitationAcceptAction{}}, nil
					},
				},
			})
			if err != nil {
				t.Fatalf("NewClient: %v", err)
			}
			_, stream, ctx := rawAgentFor(t, client)
			for i, request := range test.requests {
				id := i
				if test.sameID {
					id = 0
				}
				writeRaw(ctx, t, stream, fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":%q,"params":%s}`, id, request.method, request.params))
			}

			var refusal acp.Error
			for {
				response, ok := readRaw(ctx, t, stream).(*jsonrpc.Response)
				if !ok {
					t.Fatal("the client sent a request of its own")
				}
				if response.Error == nil {
					continue
				}
				if err := json.Unmarshal(response.Error, &refusal); err != nil {
					t.Fatalf("decoding the error %s: %v", response.Error, err)
				}
				break
			}
			if refusal.Code != test.code || !strings.Contains(refusal.Message, test.says) {
				t.Errorf("the peer read %d %q, want %d saying %q", refusal.Code, refusal.Message, test.code, test.says)
			}
			if strings.Contains(refusal.Message, packagePrefix) {
				t.Errorf("the peer read %q, which names this package", refusal.Message)
			}
		})
	}
}
