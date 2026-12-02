package acp

import (
	"context"
	"errors"
	"testing"

	"github.com/Tangerg/acp/jsonrpc"
)

func TestURLCreateDecisionIsVisibleDuringItsResponseWrite(t *testing.T) {
	for _, test := range []struct {
		name           string
		result         *CreateElicitationResponse
		wantCompletion bool
	}{
		{"accept", &CreateElicitationResponse{Value: &ElicitationAcceptAction{}}, true},
		{"decline", &CreateElicitationResponse{Value: &CreateElicitationResponseDecline{}}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			var completed int
			conn := newTestClientConnWith(t, ClientConfig{Elicitation: &ElicitationHandlers{
				URL: func(context.Context, *ClientConn, *CreateElicitationRequest, *ElicitationURLMode) (*CreateElicitationResponse, error) {
					return test.result, nil
				},
				Complete: func(context.Context, *ClientConn, *CompleteElicitationNotification) { completed++ },
			}})
			conn.negotiation.accept(&InitializeRequest{ClientCapabilities: conn.client.capabilities}, &InitializeResponse{})
			stream := &observedResponseStream{observed: make(chan jsonrpc.Message), resume: make(chan struct{})}
			conn.transport = stream
			request := rawCall(1, methodElicitationCreate,
				`{"message":"sign in","mode":"url","url":"https://example.invalid/","elicitationId":"page","sessionId":"s"}`)
			call, err := conn.requests.accept(t.Context(), request)
			if err != nil {
				t.Fatal(err)
			}
			conn.deliverCall(call, request)
			response := (<-stream.observed).(*jsonrpc.Response)
			if test.wantCompletion {
				conn.deliver(delivery{message: rawNotification(methodElicitationComplete, `{"elicitationId":"page"}`)})
			}
			_, reuseErr := conn.elicitations.reserve("page")
			close(stream.resume)
			conn.life.work.Wait()
			if response.Error != nil || reuseErr != nil || (completed == 1) != test.wantCompletion {
				t.Fatalf("response error = %s, reuse = %v, completions = %d", response.Error, reuseErr, completed)
			}
		})
	}
}

func TestURLLifecycleCommitsOnlyAcceptedElicitations(t *testing.T) {
	elicitations := newURLElicitations(1)

	declined, err := elicitations.reserve("same")
	if err != nil {
		t.Fatalf("reserve declined elicitation: %v", err)
	}
	if _, duplicateErr := elicitations.reserve("same"); !errors.Is(duplicateErr, errElicitationIDInUse) {
		t.Fatalf("duplicate reservation returned %v, want errElicitationIDInUse", duplicateErr)
	}
	if _, limitErr := elicitations.reserve("other"); !errors.Is(limitErr, ErrLimitExceeded) {
		t.Fatalf("a reservation past a bound held by a provisional one returned %v, want ErrLimitExceeded", limitErr)
	}
	if _, outstanding := elicitations.beginCompletion("same"); outstanding {
		t.Fatal("a provisional elicitation was treated as accepted")
	}
	declined.decide(false)

	accepted, err := elicitations.reserve("same")
	if err != nil {
		t.Fatalf("the declined elicitation did not release its ID: %v", err)
	}
	accepted.decide(true)
	completion, outstanding := elicitations.beginCompletion("same")
	if !outstanding {
		t.Fatal("the accepted elicitation was not outstanding")
	}
	if _, concurrent := elicitations.beginCompletion("same"); concurrent {
		t.Fatal("two completions claimed the same elicitation")
	}

	completion.unsent()
	retry, outstanding := elicitations.beginCompletion("same")
	if !outstanding {
		t.Fatal("a completion known not to have been sent could not be retried")
	}
	retry.sent()
	if _, err := elicitations.reserve("same"); err != nil {
		t.Fatalf("a completed elicitation did not release its ID: %v", err)
	}
}

func TestCallerCancellationStillObservesAStateOwningResponse(t *testing.T) {
	elicitations := newURLElicitations(1)
	reservation, err := elicitations.reserve("late")
	if err != nil {
		t.Fatal(err)
	}

	life := newLifetime()
	// The test exercises await without running a connection. Prevent its remote
	// cancellation side job from being admitted; that job is independent of the
	// waiter-retention invariant under test.
	life.mu.Lock()
	life.stopped = true
	life.mu.Unlock()
	l := &link{life: life, calls: newCalls(1)}
	call, beginErr := l.calls.begin(func(*jsonrpc.Response) error {
		reservation.decide(true)
		return nil
	}, func() { reservation.decide(false) })
	if beginErr != nil {
		t.Fatal(beginErr)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := l.await(ctx, call); !errors.Is(err, context.Canceled) {
		t.Fatalf("await returned %v, want context cancellation", err)
	}
	l.calls.deliver(&jsonrpc.Response{ID: call.id})
	if _, outstanding := elicitations.beginCompletion("late"); !outstanding {
		t.Fatal("the caller retired a response that owned the elicitation's final state")
	}
}

func TestAStaleCompletionCannotChangeAReusedID(t *testing.T) {
	elicitations := newURLElicitations(1)

	first, err := elicitations.reserve("same")
	if err != nil {
		t.Fatal(err)
	}
	first.decide(true)
	stale, ok := elicitations.beginCompletion("same")
	if !ok {
		t.Fatal("begin first completion")
	}
	stale.sent()

	second, err := elicitations.reserve("same")
	if err != nil {
		t.Fatal(err)
	}
	second.decide(true)
	stale.unsent()

	if !elicitations.receiveCompletion("same") {
		t.Fatal("the stale transaction changed the newer elicitation")
	}
}

// Completing an accepted interaction is optional, so the bound forgets the oldest
// outstanding one rather than refusing the next elicitation.
func TestTheOldestOutstandingElicitationIsForgottenAtTheBound(t *testing.T) {
	elicitations := newURLElicitations(2)
	for _, id := range []ElicitationID{"first", "second"} {
		reservation, err := elicitations.reserve(id)
		if err != nil {
			t.Fatal(err)
		}
		reservation.decide(true)
	}
	if _, err := elicitations.reserve("third"); err != nil {
		t.Fatalf("a new elicitation was refused at the bound: %v", err)
	}
	if elicitations.receiveCompletion("first") {
		t.Fatal("the oldest outstanding elicitation was not the one forgotten")
	}
	if !elicitations.receiveCompletion("second") {
		t.Fatal("a newer outstanding elicitation was forgotten")
	}
}
