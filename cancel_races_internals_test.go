package acp

import (
	"context"
	"encoding/json"
	"testing"
	"testing/synctest"

	"github.com/Tangerg/acp/jsonrpc"
)

// A cancellation that arrives before the turn's handler has started is applied to
// that turn, not lost.
//
// Ordered delivery sees the prompt before the cancellation, because that is the order
// the peer sent them. The goroutines that serve them do not, so the turn is claimed
// where the ordering is still intact — and the request's context exists from the
// moment it was read, so cancelling it before its handler runs means the handler
// starts already cancelled.
//
// It used to be lost: the turn was claimed inside the prompt handler, so a
// cancellation that arrived first found nothing on record and did nothing, and the
// turn then ran to completion having never been told.
func TestACancellationBeforeTheHandlerStartsIsNotLost(t *testing.T) {
	conn := newTestAgentConn(t)
	const session SessionID = testSessionID
	id := jsonrpc.Int64ID(1)

	// What ordered admission does before spawning anything to serve the request.
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	call, err := conn.requests.accept(ctx, inboundFor(id))
	if err != nil {
		t.Fatalf("accepting the request: %v", err)
	}
	if entry := conn.side.register(call, rawRequest(id, methodSessionPrompt, promptParams)); entry.automatic != nil {
		t.Fatalf("the prompt was answered automatically although the session had no turn: %v", entry.automatic.err)
	}

	conn.turns.cancel(session)
	select {
	case <-call.ctx.Done():
	default:
		t.Fatal("the cancellation arrived before the handler and was lost; the turn would have run " +
			"to completion having never been told")
	}
}

// A cancellation is applied where the peer put it: after the messages it sent
// first. A client answers a turn's outstanding permission requests before it
// cancels, and applying the cancellation when it is read would overtake those
// answers. So it is queued, and takes effect only when delivered.
func TestACancellationDoesNotOvertakeTheAnswersSentBeforeIt(t *testing.T) {
	conn := newTestAgentConn(t)
	id := jsonrpc.Int64ID(1)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	call, err := conn.requests.accept(ctx, inboundFor(id))
	if err != nil {
		t.Fatalf("accepting the request: %v", err)
	}
	conn.side.register(call, rawRequest(id, methodSessionPrompt, promptParams))

	conn.admitRequest(rawNotification(methodSessionCancel, cancelParams))
	select {
	case <-call.ctx.Done():
		t.Fatal("the cancellation was applied when read, overtaking the responses queued before it")
	default:
	}
	for _, pending := range conn.queue.take() {
		conn.deliver(pending)
	}
	select {
	case <-call.ctx.Done():
	default:
		t.Fatal("the delivered cancellation did not cancel the turn")
	}
}

// The peer can start a new turn while the previous result is still being written.
// Finishing that write must not release the newer prompt.
func TestAPromptReopensOnlyAfterResultCommit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		started := make(chan struct{})
		agent, err := NewAgent(&AgentConfig{
			NewSession: newSessionHandler,
			Prompt: func(ctx context.Context, _ *AgentSession, req *PromptRequest) (*PromptResponse, error) {
				if len(req.Prompt) > 0 {
					close(started)
					<-ctx.Done()
					return nil, ctx.Err()
				}
				return &PromptResponse{StopReason: StopReasonEndTurn}, nil
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		peer, conn := connectRawAgent(t, agent)
		defer conn.Close() //nolint:errcheck // test cleanup.
		initializeRawAgent(t, peer)
		writeRaw(t, peer, rawCall(2, methodSessionPrompt, promptParams))
		// The unbuffered transport holds the first response until the peer reads it.
		synctest.Wait()
		writeRaw(t, peer, rawCall(3, methodSessionPrompt,
			`{"sessionId":"sess-1","prompt":[{"type":"text","text":"wait"}]}`))
		synctest.Wait()
		select {
		case <-started:
		default:
			t.Fatal("second turn did not start while the first response was waiting to be read")
		}
		first := readRawResponse(t, peer)
		if first.ID != jsonrpc.Int64ID(2) || first.Error != nil {
			t.Fatalf("first prompt response = %+v", first)
		}
		synctest.Wait()
		writeRaw(t, peer, rawCall(4, methodSessionPrompt, promptParams))
		overlap := readRawResponse(t, peer)
		if overlap.ID != jsonrpc.Int64ID(4) || overlap.Error == nil || errorCodeOf(t, overlap) != ErrorCodeInvalidRequest {
			t.Fatalf("overlapping prompt response = %+v", overlap)
		}
		writeRaw(t, peer, rawNotification(methodSessionCancel, cancelParams))
		second := readRawResponse(t, peer)
		if second.ID != jsonrpc.Int64ID(3) || string(second.Result) != `{"stopReason":"cancelled"}` {
			t.Fatalf("cancelling the second prompt produced %+v", second)
		}
	})
}

// The two connections these tests drive directly: no transport, which is enough
// for registration and turn state, with an agreement already settled.
func newTestAgentConn(t *testing.T) *AgentConn {
	t.Helper()
	conn := newTestAgentConnWith(t, Limits{})
	conn.negotiation.accept(&InitializeRequest{}, &InitializeResponse{})
	conn.negotiation.open()
	return conn
}

func newTestClientConn(t *testing.T, config ClientConfig) *ClientConn {
	t.Helper()
	conn := newTestClientConnWith(t, config)
	conn.negotiation.accept(&InitializeRequest{}, &InitializeResponse{})
	conn.negotiation.open()
	return conn
}

func rawRequest(id jsonrpc.ID, method, params string) *jsonrpc.Request {
	return &jsonrpc.Request{ID: id, Method: method, Params: json.RawMessage(params)}
}
