package acp_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/Tangerg/acp"
)

// A regression guard, not an optimisation target: nothing here has been tuned, and
// a number one of these produces is not a reason to tune anything. What they catch
// is a schema bump or codec change that makes the per-message path several times
// more expensive, which every other check in this repository misses because
// correctness is unaffected.
//
// The message is the one a turn sends most — an agent streaming its answer emits
// one session/update per chunk — so this is where a long turn spends its time.

func benchmarkNotification() *acp.SessionNotification {
	return &acp.SessionNotification{
		SessionID: "sess-1",
		Update: &acp.AgentMessageChunk{
			Content: &acp.TextContent{Text: "the quick brown fox jumps over the lazy dog"},
		},
	}
}

func BenchmarkEncodeSessionNotification(b *testing.B) {
	notification := benchmarkNotification()
	b.ReportAllocs()

	for b.Loop() {
		if _, err := json.Marshal(notification); err != nil {
			b.Fatalf("json.Marshal: %v", err)
		}
	}
}

func BenchmarkDecodeSessionNotification(b *testing.B) {
	encoded, err := json.Marshal(benchmarkNotification())
	if err != nil {
		b.Fatalf("json.Marshal: %v", err)
	}
	b.ReportAllocs()

	for b.Loop() {
		var decoded acp.SessionNotification
		if err := json.Unmarshal(encoded, &decoded); err != nil {
			b.Fatalf("json.Unmarshal: %v", err)
		}
	}
}

// The one that would show a regression in the ordered delivery stage rather than
// in the codec: the queue is what keeps a turn's updates ahead of its answer.
func BenchmarkPromptTurn(b *testing.B) {
	const updatesPerTurn = 16

	ctx := b.Context()

	agent, err := acp.NewAgent(&acp.AgentConfig{
		NewSession: openTestSession,
		Prompt: func(ctx context.Context, session *acp.AgentSession, _ *acp.PromptRequest) (*acp.PromptResponse, error) {
			for range updatesPerTurn {
				err := session.Update(ctx, &acp.SessionUpdateParams{
					Update: &acp.AgentMessageChunk{
						Content: &acp.TextContent{Text: "the quick brown fox jumps over the lazy dog"},
					},
				})
				if err != nil {
					return nil, err
				}
			}
			return &acp.PromptResponse{StopReason: acp.StopReasonEndTurn}, nil
		},
	})
	if err != nil {
		b.Fatalf("NewAgent: %v", err)
	}

	var received int
	client, err := acp.NewClient(&acp.ClientConfig{
		SessionUpdate: func(context.Context, *acp.ClientConn, *acp.SessionNotification) { received++ },
		RequestPermission: func(context.Context, *acp.ClientConn, *acp.RequestPermissionRequest) (*acp.RequestPermissionResponse, error) {
			return &acp.RequestPermissionResponse{}, nil
		},
	})
	if err != nil {
		b.Fatalf("NewClient: %v", err)
	}

	clientSide, agentSide := acp.NewInMemoryTransports()
	go func() { _ = agent.Run(ctx, agentSide) }()

	conn, err := client.Connect(ctx, clientSide)
	if err != nil {
		b.Fatalf("client.Connect: %v", err)
	}
	defer func() { _ = conn.Close() }()

	session, _, err := conn.NewSession(ctx, &acp.NewSessionRequest{Cwd: "/work"})
	if err != nil {
		b.Fatalf("conn.NewSession: %v", err)
	}

	prompt := &acp.PromptParams{Prompt: []acp.ContentBlock{&acp.TextContent{Text: "go"}}}
	b.ReportAllocs()

	for b.Loop() {
		if _, err := promptAndWait(ctx, session, prompt); err != nil {
			b.Fatalf("promptAndWait: %v", err)
		}
	}

	// Reported rather than asserted: a benchmark that fails is a test in the wrong
	// file. A turn that delivered no updates would still be worth noticing in the
	// output, because it would mean this measured an empty path.
	b.ReportMetric(float64(received)/float64(b.N), "updates/turn")
}
