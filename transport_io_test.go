package acp_test

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Tangerg/acp"
)

// A whole turn over newline-delimited JSON, which is the transport a local
// deployment actually uses.
//
// The in-memory transport carries messages rather than bytes on purpose — an
// in-memory transport that encoded and re-decoded would be testing the codec a
// second time and hiding a framing bug rather than exposing one. So the framing
// is tested here, and it is tested by running a turn through it rather than by
// asserting on bytes: a framer whose answer depends on where a read splits is the
// defect this exists to catch.
func TestATurnOverNewlineDelimitedJSON(t *testing.T) {
	// Two pipes crossed over, which is what a subprocess's stdin and stdout are.
	clientReads, agentWrites := io.Pipe()
	agentReads, clientWrites := io.Pipe()

	clientSide := acp.NewIOTransport(&acp.IOConfig{
		Reader: clientReads, Writer: clientWrites,
		Close: func() error { return errors.Join(clientReads.Close(), clientWrites.Close()) },
	})
	agentSide := acp.NewIOTransport(&acp.IOConfig{
		Reader: agentReads, Writer: agentWrites,
		Close: func() error { return errors.Join(agentReads.Close(), agentWrites.Close()) },
	})

	updates := make(chan string, 4)
	client, err := acp.NewClient(&acp.ClientConfig{
		SessionUpdate: func(_ context.Context, _ *acp.ClientConn, notification *acp.SessionNotification) {
			if chunk, ok := notification.Update.(*acp.AgentMessageChunk); ok {
				if text, ok := chunk.Content.(*acp.TextContent); ok {
					updates <- text.Text
				}
			}
		},
		RequestPermission: denyingPermission,
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}

	agent := testAgent(t, func(ctx context.Context, session *acp.AgentSession, request *acp.PromptRequest) (*acp.PromptResponse, error) {
		// A message with a newline and a quote in it, because those are what
		// framing gets wrong: a newline inside a string is not a message boundary.
		text, ok := request.Prompt[0].(*acp.TextContent)
		if !ok {
			return nil, errors.New("the prompt did not survive the wire")
		}
		if updateErr := session.Update(ctx, &acp.SessionUpdateParams{
			Update: &acp.AgentMessageChunk{
				Content: &acp.TextContent{Text: "echo: " + text.Text},
			},
		}); updateErr != nil {
			return nil, updateErr
		}
		return &acp.PromptResponse{StopReason: acp.StopReasonEndTurn}, nil
	})

	ctx := context.Background()
	agentConn, err := agent.Connect(ctx, agentSide)
	if err != nil {
		t.Fatalf("Agent.Connect: %v", err)
	}
	defer agentConn.Close() //nolint:errcheck // idempotent.

	conn, err := client.Connect(ctx, clientSide)
	if err != nil {
		t.Fatalf("Client.Connect: %v", err)
	}
	defer conn.Close() //nolint:errcheck // idempotent.

	session, _, err := conn.NewSession(ctx, &acp.NewSessionRequest{Cwd: "/w"})
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}

	const awkward = "a line\nand \"another\", with a tab\there"
	response, err := promptAndWait(ctx, session, &acp.PromptParams{
		Prompt: []acp.ContentBlock{&acp.TextContent{Text: awkward}},
	})
	if err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	if response.StopReason != acp.StopReasonEndTurn {
		t.Errorf("stop reason = %q", response.StopReason)
	}
	if echoed := <-updates; echoed != "echo: "+awkward {
		t.Errorf("the text did not survive the wire: %q", echoed)
	}
}

// Closing a byte-stream connection unblocks the read that is parked on it, which
// is the one thing the Connection contract insists Close does.
func TestClosingAByteStreamUnblocksItsRead(t *testing.T) {
	reader, writer := io.Pipe()
	transport := acp.NewIOTransport(&acp.IOConfig{
		Reader: reader, Writer: writer,
		Close: func() error { return errors.Join(reader.Close(), writer.Close()) },
	})

	stream, err := transport.Connect(context.Background())
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}

	parked := make(chan error, 1)
	go func() {
		_, err := stream.Read(context.Background())
		parked <- err
	}()

	if err := stream.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := <-parked; err == nil {
		t.Fatal("the parked Read returned no error, so it was not unblocked by Close")
	}

	// And Close is idempotent.
	if err := stream.Close(); err != nil {
		t.Fatalf("the second Close reported %v", err)
	}
	// And a transport is connected at most once.
	if _, err := transport.Connect(context.Background()); err == nil {
		t.Fatal("the transport was connected twice")
	}
}

// A stream that is not the protocol is a failure the reader reports, not one it
// tries to recover from. Blank lines are the exception: skipping them keeps a
// stream somebody pretty-printed readable rather than fatal.
func TestByteStreamFramingRefusesWhatIsNotAMessage(t *testing.T) {
	tests := []struct {
		name    string
		stream  string
		refused bool
	}{
		{name: "a blank line before a message", stream: "\n\n{\"jsonrpc\":\"2.0\",\"method\":\"x\"}\n"},
		{name: "a message with no trailing newline", stream: `{"jsonrpc":"2.0","method":"x"}`},
		{name: "not JSON at all", stream: "hello\n", refused: true},
		{name: "JSON that is not a message", stream: "[1,2,3]\n", refused: true},
		{name: "the wrong protocol version", stream: `{"jsonrpc":"1.0","method":"x"}` + "\n", refused: true},
		{name: "Unicode text", stream: `{"jsonrpc":"2.0","method":"x","params":{"text":"你好"}}`},
		{name: "invalid UTF-8 method", stream: "{\"jsonrpc\":\"2.0\",\"method\":\"\xff\"}", refused: true},
		{name: "invalid UTF-8 payload", stream: "{\"jsonrpc\":\"2.0\",\"method\":\"x\",\"params\":{\"text\":\"\xff\"}}", refused: true},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			stream, err := acp.NewIOTransport(&acp.IOConfig{
				Reader: strings.NewReader(test.stream), Writer: io.Discard,
				Close: func() error { return nil },
			}).Connect(context.Background())
			if err != nil {
				t.Fatalf("Connect: %v", err)
			}
			defer stream.Close() //nolint:errcheck // idempotent.

			_, err = stream.Read(context.Background())
			if test.refused && err == nil {
				t.Fatal("the reader accepted something that is not a message")
			}
			if !test.refused && err != nil {
				t.Fatalf("the reader refused a message: %v", err)
			}
		})
	}
}

// Constructors retain configuration for Connect, so invalid zero values must be
// reported at that boundary rather than dereferenced in a read, write, or process
// setup path. Only a zero grace has default meaning; a negative duration is a
// configuration error rather than a second spelling of the default.
func TestTransportConfigurationErrorsDoNotPanic(t *testing.T) {
	tests := map[string]acp.Transport{
		"nil IO config": acp.NewIOTransport(nil),
		"nil IO reader": acp.NewIOTransport(&acp.IOConfig{
			Writer: io.Discard, Close: func() error { return nil },
		}),
		"nil IO writer": acp.NewIOTransport(&acp.IOConfig{
			Reader: strings.NewReader(""), Close: func() error { return nil },
		}),
		"nil IO close": acp.NewIOTransport(&acp.IOConfig{
			Reader: strings.NewReader(""), Writer: io.Discard,
		}),
		"nil command config": acp.NewCommandTransport(nil),
		"nil command":        acp.NewCommandTransport(&acp.CommandConfig{}),
		"negative grace": acp.NewCommandTransport(&acp.CommandConfig{
			Command:          exec.CommandContext(context.Background(), "true"),
			TerminationGrace: -time.Second,
		}),
	}
	for name, transport := range tests {
		t.Run(name, func(t *testing.T) {
			if _, err := transport.Connect(context.Background()); err == nil {
				t.Fatal("Connect accepted an invalid transport configuration")
			}
		})
	}
}

func TestEveryTransportClaimsOneAttemptEvenWhenSetupIsCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	command := exec.CommandContext(context.Background(), "true")
	memory, _ := acp.NewInMemoryTransports()
	for name, transport := range map[string]acp.Transport{
		"IO": acp.NewIOTransport(&acp.IOConfig{
			Reader: strings.NewReader(""), Writer: io.Discard,
			Close: func() error { return nil },
		}),
		"command": acp.NewCommandTransport(&acp.CommandConfig{Command: command}),
		"stdio":   acp.NewStdioTransport(),
		"memory":  memory,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := transport.Connect(ctx); !errors.Is(err, context.Canceled) {
				t.Fatalf("Connect returned %v, want context.Canceled", err)
			}
			if _, err := transport.Connect(ctx); err == nil || errors.Is(err, context.Canceled) {
				t.Errorf("second Connect = %v, want transport already used", err)
			}
		})
	}
	if command.Process != nil {
		t.Fatal("the command was started after its setup context was cancelled")
	}
}

// The command transport starts a process and reaps it. The agent here is a
// program that answers initialize and nothing else, which is enough to prove the
// pipes are wired to the right ends.
func TestTheCommandTransportStartsAndReapsAnAgent(t *testing.T) {
	// A minimal agent: read one line, answer it, exit. Written as a shell command
	// so that the test needs no second binary.
	const script = `read -r line; printf '%s\n' ` +
		`'{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1}}'`

	ctx := context.Background()
	cmd := exec.CommandContext(ctx, "sh", "-c", script)
	transport := acp.NewCommandTransport(&acp.CommandConfig{Command: cmd})

	conn, err := testClient(t).Connect(ctx, transport)
	if err != nil {
		t.Fatalf("Client.Connect over a subprocess: %v", err)
	}

	if err := conn.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := conn.Wait(); err != nil {
		t.Errorf("Wait reported %v, want nil after a local Close", err)
	}
	if _, err := transport.Connect(ctx); err == nil {
		t.Error("the transport was connected twice")
	}
}

// An agent that takes the hint is reaped by the first wait, and closing costs
// nothing.
//
// Closing the pipes is how a client says no more requests are coming. This agent
// reads until end of input and exits, which is what an agent should do.
func TestAnAgentThatExitsOnEndOfInputIsReapedAtOnce(t *testing.T) {
	// A grace far longer than the test's own patience: if this sequence ever needs
	// the grace at all, the test fails on its deadline rather than passing slowly.
	const grace = time.Hour

	stream := startAgentScript(t, `while read -r line; do :; done`, grace)
	if err := stream.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	// And it is idempotent, which matters more here than elsewhere: a process can
	// only be reaped once.
	if err := stream.Close(); err != nil {
		t.Fatalf("the second Close reported %v", err)
	}
}

// An agent that takes no hint at all is still gone when Close returns.
//
// This one ignores end of input and ignores being asked to stop, which is what a
// wedged agent looks like. Close used to wait on it for ever, and with it every
// caller of ClientConn.Close. Now each step has a deadline and the last step is not
// a request.
func TestAnAgentThatIgnoresEveryHintIsKilled(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the script is a POSIX shell script, and Windows has no signal to ignore")
	}
	// Short, because the test spends two of these on purpose. Nothing here sleeps
	// for a fixed time: the grace is the bound on how long a step may take, and the
	// steps end as soon as the process does.
	const grace = 50 * time.Millisecond

	// Ignores SIGTERM, and never reads its stdin, so end of input tells it nothing.
	stream := startAgentScript(t, `trap "" TERM; while :; do sleep 0.01; done`, grace)

	closed := make(chan error, 1)
	go func() { closed <- stream.Close() }()

	select {
	case err := <-closed:
		if err != nil {
			t.Fatalf("Close: %v", err)
		}
	case <-time.After(deadlockGuard):
		t.Fatal("Close did not return; a wedged agent still owns the client that started it")
	}
}

// startAgentScript runs a shell script as the agent and returns the connection to
// it. The script is the agent because the test needs no second binary.
func startAgentScript(t *testing.T, script string, grace time.Duration) acp.Connection {
	t.Helper()

	transport := acp.NewCommandTransport(&acp.CommandConfig{
		//nolint:gosec // the script is this file's own, and running one is the point.
		Command:          exec.CommandContext(context.Background(), "sh", "-c", script),
		TerminationGrace: grace,
	})
	stream, err := transport.Connect(context.Background())
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	t.Cleanup(func() { _ = stream.Close() })
	return stream
}

// stdioAgentEnv makes the test binary act as a stdio agent, so the stdio
// transport is tested with real inherited standard streams.
const stdioAgentEnv = "ACP_TEST_STDIO_AGENT"

// runStdioAgentUntilDeadline is the re-executed agent. Its result is the process
// exit status: zero only when Run stopped because its context did.
func runStdioAgentUntilDeadline() int {
	agent, err := acp.NewAgent(&acp.AgentConfig{
		NewSession: func(context.Context, *acp.AgentConn, *acp.NewSessionRequest) (*acp.NewSessionResponse, error) {
			return &acp.NewSessionResponse{SessionID: "s"}, nil
		},
		Prompt: func(context.Context, *acp.AgentSession, *acp.PromptRequest) (*acp.PromptResponse, error) {
			return &acp.PromptResponse{StopReason: acp.StopReasonEndTurn}, nil
		},
	})
	if err != nil {
		return 2
	}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if err := agent.Run(ctx, acp.NewStdioTransport()); !errors.Is(err, context.DeadlineExceeded) {
		return 3
	}
	return 0
}

// Inherited standard streams are usually blocking, so closing them would not end
// a pending read. An agent whose Run context ends must still stop while its
// client holds stdin open.
func TestAStdioAgentStopsWithItsContextWhileStdinStaysOpen(t *testing.T) {
	if os.Getenv(stdioAgentEnv) != "" {
		os.Exit(runStdioAgentUntilDeadline())
	}

	//nolint:gosec // the test binary re-executes itself as the agent.
	agent := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestAStdioAgentStopsWithItsContextWhileStdinStaysOpen$")
	agent.Env = append(os.Environ(), stdioAgentEnv+"=1")
	stdin, err := agent.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer stdin.Close() //nolint:errcheck // held open on purpose until the test ends.
	if err := agent.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan error, 1)
	go func() { exited <- agent.Wait() }()
	select {
	case err := <-exited:
		if err != nil {
			t.Fatalf("the agent exited with %v", err)
		}
	case <-time.After(deadlockGuard):
		_ = agent.Process.Kill()
		t.Fatal("the agent did not stop when its Run context ended while stdin stayed open")
	}
}
