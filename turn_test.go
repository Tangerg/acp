package acp_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Tangerg/acp"
	"github.com/Tangerg/acp/internal/jsontest"
	"github.com/Tangerg/acp/jsonrpc"
)

// A turn's lifetime, and the three things that used to be confused with it: the
// request that carries it, the caller waiting on it, and the handler serving it.

// A committed cancellation suppresses a dialog only for its active turn.
func TestPermissionRequestsDuringSessionCancellation(t *testing.T) {
	for name, active := range map[string]bool{"active turn": true, "idle session": false} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				asked := make(chan struct{}, 1)
				client, err := acp.NewClient(&acp.ClientConfig{
					SessionUpdate: func(context.Context, *acp.ClientConn, *acp.SessionNotification) {},
					RequestPermission: func(context.Context, *acp.ClientConn, *acp.RequestPermissionRequest) (*acp.RequestPermissionResponse, error) {
						asked <- struct{}{}
						return &acp.RequestPermissionResponse{Outcome: &acp.SelectedPermissionOutcome{OptionID: "yes"}}, nil
					},
				})
				if err != nil {
					t.Fatalf("NewClient: %v", err)
				}
				hold, release := context.WithCancel(t.Context())
				defer release()
				writing := make(chan struct{})
				conn, peer, ctx := rawAgentWithWrites(t, client, func(writeCtx context.Context, m jsonrpc.Message) error {
					if req, ok := m.(*jsonrpc.Request); ok && req.Method == "session/cancel" {
						close(writing)
						select {
						case <-hold.Done():
						case <-writeCtx.Done():
							return writeCtx.Err()
						}
					}
					return nil
				})
				session := openSession(ctx, t, conn, peer)
				prompted := make(chan error, 1)
				var prompt *jsonrpc.Request
				if active {
					go func() { _, err := promptAndWait(ctx, session, nil); prompted <- err }()
					prompt = expectCall(ctx, t, peer, "session/prompt")
				}
				permission := func(id int64, wantDialog bool) {
					t.Helper()
					reply := roundTrip(ctx, t, peer, id, "session/request_permission",
						`{"sessionId":"sess-1","toolCall":{"toolCallId":"call-1"},`+
							`"options":[{"optionId":"yes","name":"Allow","kind":"allow_once"}]}`)
					want := `{"outcome":{"outcome":"cancelled"}}`
					if wantDialog {
						want = `{"outcome":{"outcome":"selected","optionId":"yes"}}`
					}
					equal, err := jsontest.Equivalent(reply.Result, []byte(want))
					if reply.Error != nil || err != nil || !equal {
						t.Fatalf("permission %d: result %s, error %s, want %s", id, reply.Result, reply.Error, want)
					}
					select {
					case <-asked:
						if !wantDialog {
							t.Fatalf("permission %d opened a cancelled dialog", id)
						}
					default:
						if wantDialog {
							t.Fatalf("permission %d did not reach the handler", id)
						}
					}
				}
				abandoned, stop := context.WithCancel(ctx)
				stop()
				if err := session.Cancel(abandoned, nil); !errors.Is(err, context.Canceled) {
					t.Fatalf("Cancel on expired context: %v", err)
				}
				permission(76, true)

				cancelled := make(chan error, 1)
				go func() { cancelled <- session.Cancel(ctx, nil) }()
				<-writing
				permission(77, !active)
				release()
				expectNotification(ctx, t, peer, "session/cancel")
				if err := <-cancelled; err != nil {
					t.Fatalf("session.Cancel: %v", err)
				}
				permission(78, !active)
				if active {
					answerCall(ctx, t, peer, prompt, `{"stopReason":"cancelled"}`)
					if err := <-prompted; err != nil {
						t.Fatalf("Prompt: %v", err)
					}
				}
			})
		})
	}
}

// A prompt that is refused does not keep the session it named.
//
// The turn is claimed during ordered admission, before the connection knows whether the
// request can be served at all. Releasing it only in the handler's own defer left
// every rejection path holding the session for the life of the connection, and
// every later prompt for that session refused as concurrent.
func TestARejectedPromptLeavesItsSessionFree(t *testing.T) {
	tests := map[string]struct {
		initializeFirst bool
		params          string
		says            string
	}{
		"before initialize": {
			params: `{"sessionId":"sess-1","prompt":[]}`,
			says:   "before initialize",
		},
		"with parameters that do not decode": {
			initializeFirst: true,
			// A decodable sessionId, so the turn is claimed before dispatch, and a
			// prompt that is not an array, so the handler's own decode fails.
			params: `{"sessionId":"sess-1","prompt":"not an array"}`,
			says:   "prompt",
		},
	}

	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			prompted := make(chan struct{}, 1)
			agent := testAgent(t, func(context.Context, *acp.AgentSession, *acp.PromptRequest) (*acp.PromptResponse, error) {
				prompted <- struct{}{}
				return &acp.PromptResponse{StopReason: acp.StopReasonEndTurn}, nil
			})
			stream, ctx := rawClientFor(t, agent)
			if test.initializeFirst {
				initializeRaw(ctx, t, stream)
			}

			rejected := roundTrip(ctx, t, stream, 10, "session/prompt", test.params)
			if rejected.Error == nil {
				t.Fatal("the prompt was accepted, so this test proves nothing about rejection")
			}
			if !strings.Contains(string(rejected.Error), test.says) {
				t.Errorf("rejected with %v, which is not the rejection this test meant", rejected.Error)
			}

			// The same session, with nothing running in it, must be usable.
			if !test.initializeFirst {
				initializeRaw(ctx, t, stream)
			}
			accepted := roundTrip(ctx, t, stream, 11, "session/prompt", `{"sessionId":"sess-1","prompt":[]}`)
			if accepted.Error != nil {
				t.Fatalf("the next prompt for the same session was refused with %v; the rejected one "+
					"is still holding the session", accepted.Error)
			}
			select {
			case <-prompted:
			default:
				t.Fatal("the accepted prompt never reached the handler")
			}
		})
	}
}

// A caller that stops waiting has not ended the turn.
//
// Prompt used to clear the session the moment it returned, whatever the reason.
// Cancelling its context therefore announced a fact the protocol had not
// established: the agent was still working, still owed an answer, and a second
// prompt could start underneath the first.
func TestACancelledPromptCallerDoesNotEndTheTurn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		asked := make(chan struct{}, 1)
		client, err := acp.NewClient(&acp.ClientConfig{
			SessionUpdate: func(context.Context, *acp.ClientConn, *acp.SessionNotification) {},
			RequestPermission: func(context.Context, *acp.ClientConn, *acp.RequestPermissionRequest) (*acp.RequestPermissionResponse, error) {
				asked <- struct{}{}
				return &acp.RequestPermissionResponse{
					Outcome: &acp.SelectedPermissionOutcome{OptionID: "yes"},
				}, nil
			},
		})
		if err != nil {
			t.Fatalf("NewClient: %v", err)
		}

		conn, stream, ctx := rawAgentFor(t, client)
		session := openSession(ctx, t, conn, stream)

		abandoned, giveUp := context.WithCancel(t.Context())
		failed := make(chan error, 1)
		go func() {
			_, err := promptAndWait(abandoned, session, &acp.PromptParams{})
			failed <- err
		}()
		prompt := expectCall(ctx, t, stream, "session/prompt")

		giveUp()
		if err := <-failed; !errors.Is(err, context.Canceled) {
			t.Fatalf("Prompt returned %v, want context.Canceled", err)
		}
		// The peer is told, as a courtesy on a budget of its own.
		expectNotification(ctx, t, stream, "$/cancel_request")

		// The turn is still the agent's to finish, so the session is not free.
		if _, err := promptAndWait(t.Context(), session, &acp.PromptParams{}); !errors.Is(
			err, acp.ErrPromptInProgress,
		) {
			t.Fatalf("a second prompt returned %v, want ErrPromptInProgress: the first turn is still "+
				"running and session/cancel names no turn", err)
		}

		// The documented sequence: give up waiting, then end the turn. The
		// cancellation must still find a turn to attach to.
		cancelled := make(chan error, 1)
		go func() { cancelled <- session.Cancel(t.Context(), nil) }()
		expectNotification(ctx, t, stream, "session/cancel")
		if err := <-cancelled; err != nil {
			t.Fatalf("Cancel: %v", err)
		}
		synctest.Wait()
		if _, err := promptAndWait(t.Context(), session, &acp.PromptParams{}); !errors.Is(
			err, acp.ErrPromptInProgress,
		) {
			t.Fatalf("a prompt was accepted after Cancel and before the agent answered: %v", err)
		}

		// The turn ends where the protocol says it ends.
		answerCall(ctx, t, stream, prompt, `{"stopReason":"cancelled"}`)
		synctest.Wait()

		// And now the session belongs to whatever comes next. The new turn's
		// permission requests are the user's again, which they would not be if the
		// cancelled turn's state were still standing.
		next := make(chan error, 1)
		go func() {
			_, err := promptAndWait(t.Context(), session, &acp.PromptParams{})
			next <- err
		}()
		second := expectCall(ctx, t, stream, "session/prompt")

		answer := roundTrip(ctx, t, stream, 78, "session/request_permission",
			`{"sessionId":"sess-1","toolCall":{"toolCallId":"call-2"},`+
				`"options":[{"optionId":"yes","name":"Allow","kind":"allow_once"}]}`)
		if answer.Error != nil {
			t.Fatalf("the new turn's permission request was refused: %v", answer.Error)
		}
		if got := string(answer.Result); !strings.Contains(got, `"selected"`) {
			t.Fatalf("the new turn's permission request was answered %s; the cancelled turn's state "+
				"is still standing", got)
		}
		select {
		case <-asked:
		default:
			t.Fatal("the new turn's permission request never reached the user")
		}

		answerCall(ctx, t, stream, second, `{"stopReason":"end_turn"}`)
		if err := <-next; err != nil {
			t.Fatalf("the next prompt: %v", err)
		}
	})
}

func TestLateCancellationCannotReachTheNextTurn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		conn, peer, ctx := rawAgentFor(t, testClient(t))
		session := openSession(ctx, t, conn, peer)
		start := func() (*acp.PromptTurn, *jsonrpc.Request) {
			t.Helper()
			sent := make(chan *acp.PromptTurn, 1)
			go func() {
				turn, err := session.Prompt(ctx, nil)
				if err != nil {
					t.Errorf("Prompt: %v", err)
				}
				sent <- turn
			}()
			request := expectCall(ctx, t, peer, "session/prompt")
			return <-sent, request
		}
		first, request := start()
		answerCall(ctx, t, peer, request, `{"stopReason":"end_turn"}`)
		if _, err := first.Wait(ctx); err != nil {
			t.Fatalf("first.Wait: %v", err)
		}
		next, request := start()
		cancelled := make(chan error, 1)
		go func() { cancelled <- first.Cancel(ctx, nil) }()
		synctest.Wait()
		select {
		case err := <-cancelled:
			if err != nil {
				t.Fatalf("first.Cancel: %v", err)
			}
		default:
			t.Fatal("late cancellation wrote to the peer")
		}
		go func() { cancelled <- next.Cancel(ctx, nil) }()
		expectNotification(ctx, t, peer, "session/cancel")
		if err := <-cancelled; err != nil {
			t.Fatalf("next.Cancel: %v", err)
		}
		answerCall(ctx, t, peer, request, `{"stopReason":"cancelled"}`)
		if _, err := next.Wait(ctx); err != nil {
			t.Fatalf("next.Wait: %v", err)
		}
	})
}

// Once cancellation starts, the client must finish it even if the caller's
// deadline expires before the prompt reaches the peer.
func TestSessionCancellationCannotOvertakeItsPromptWrite(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		entered := make(chan struct{})
		cancelBegan := make(chan struct{})
		hold, release := context.WithCancel(t.Context())
		defer release()
		conn, peer, ctx := rawAgentWithWrites(t, testClient(t), func(writeCtx context.Context, m jsonrpc.Message) error {
			if req, ok := m.(*jsonrpc.Request); ok {
				switch req.Method {
				case "session/prompt":
					close(entered)
					select {
					case <-hold.Done():
					case <-writeCtx.Done():
						return writeCtx.Err()
					}
				case "session/cancel":
					close(cancelBegan)
				}
			}
			return nil
		})
		session := openSession(ctx, t, conn, peer)
		prompted := make(chan error, 1)
		go func() { _, err := promptAndWait(ctx, session, nil); prompted <- err }()
		<-entered
		deadline, stop := context.WithTimeout(ctx, time.Second)
		defer stop()
		cancelled := make(chan error, 1)
		go func() { cancelled <- session.Cancel(deadline, nil) }()
		synctest.Wait()
		<-deadline.Done()
		synctest.Wait()
		select {
		case <-cancelBegan:
			t.Fatal("cancellation reached the transport before the prompt")
		case err := <-cancelled:
			t.Fatalf("cancellation returned while its prompt was blocked: %v", err)
		default:
		}
		release()
		prompt := expectCall(ctx, t, peer, "session/prompt")
		expectNotification(ctx, t, peer, "session/cancel")
		if err := <-cancelled; err != nil {
			t.Fatalf("committed cancellation failed: %v", err)
		}
		answerCall(ctx, t, peer, prompt, `{"stopReason":"cancelled"}`)
		if err := <-prompted; err != nil {
			t.Fatalf("Prompt: %v", err)
		}
	})
}

// openSession runs session/new against a hand-driven agent and returns the handle
// the client built from the answer.
func openSession(ctx context.Context, t *testing.T, conn *acp.ClientConn, stream acp.Connection) *acp.ClientSession {
	t.Helper()

	type opened struct {
		session *acp.ClientSession
		err     error
	}
	done := make(chan opened, 1)
	go func() {
		session, _, err := conn.NewSession(ctx, &acp.NewSessionRequest{
			Cwd:        "/w",
			MCPServers: []acp.MCPServer{},
		})
		done <- opened{session, err}
	}()

	request := expectCall(ctx, t, stream, "session/new")
	answerCall(ctx, t, stream, request, `{"sessionId":"sess-1"}`)

	result := <-done
	if result.err != nil {
		t.Fatalf("NewSession: %v", result.err)
	}
	return result.session
}

// expectCall reads one message and insists it is a call of the method named.
func expectCall(ctx context.Context, t *testing.T, stream acp.Connection, method string) *jsonrpc.Request {
	t.Helper()

	message := readRaw(ctx, t, stream)
	request, ok := message.(*jsonrpc.Request)
	if !ok || !request.IsCall() || request.Method != method {
		t.Fatalf("read %#v, want a call of %s", message, method)
	}
	return request
}

func expectNotification(ctx context.Context, t *testing.T, stream acp.Connection, method string) {
	t.Helper()

	message := readRaw(ctx, t, stream)
	request, ok := message.(*jsonrpc.Request)
	if !ok || request.IsCall() || request.Method != method {
		t.Fatalf("read %#v, want a notification of %s", message, method)
	}
}

func answerCall(ctx context.Context, t *testing.T, stream acp.Connection, request *jsonrpc.Request, result string) {
	t.Helper()

	writeRaw(ctx, t, stream, fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":%s}`, idOf(t, request), result))
}

func TestCancellationWaitsForAClaimedPermissionAnswerToReachTheWire(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		client, err := acp.NewClient(&acp.ClientConfig{
			SessionUpdate: func(context.Context, *acp.ClientConn, *acp.SessionNotification) {},
			RequestPermission: func(context.Context, *acp.ClientConn, *acp.RequestPermissionRequest) (*acp.RequestPermissionResponse, error) {
				return &acp.RequestPermissionResponse{
					Outcome: &acp.SelectedPermissionOutcome{OptionID: "yes"},
				}, nil
			},
		})
		if err != nil {
			t.Fatalf("NewClient: %v", err)
		}

		responseBegan := make(chan struct{}, 1)
		release := make(chan struct{})
		cancelBegan := make(chan struct{}, 1)
		conn, stream, ctx := rawAgentWithWrites(t, client, func(writeCtx context.Context, m jsonrpc.Message) error {
			switch m := m.(type) {
			case *jsonrpc.Response:
				responseBegan <- struct{}{}
				select {
				case <-release:
				case <-writeCtx.Done():
					return writeCtx.Err()
				}
			case *jsonrpc.Request:
				if m.Method == "session/cancel" {
					cancelBegan <- struct{}{}
				}
			}
			return nil
		})
		session := openSession(ctx, t, conn, stream)

		prompted := make(chan error, 1)
		go func() {
			_, err := promptAndWait(t.Context(), session, &acp.PromptParams{})
			prompted <- err
		}()
		prompt := expectCall(ctx, t, stream, "session/prompt")

		writeRaw(ctx, t, stream, `{"jsonrpc":"2.0","id":78,"method":"session/request_permission",`+
			`"params":{"sessionId":"sess-1","toolCall":{"toolCallId":"call-2"},`+
			`"options":[{"optionId":"yes","name":"Allow","kind":"allow_once"}]}}`)
		<-responseBegan

		cancelled := make(chan error, 1)
		go func() { cancelled <- session.Cancel(t.Context(), nil) }()
		synctest.Wait()
		select {
		case <-cancelBegan:
			t.Fatal("session/cancel overtook a permission answer whose write had not settled")
		default:
		}

		close(release)
		permission := readRaw(ctx, t, stream)
		if response, ok := permission.(*jsonrpc.Response); !ok || response.Error != nil {
			t.Fatalf("read %#v, want the selected permission response", permission)
		}
		expectNotification(ctx, t, stream, "session/cancel")
		if err := <-cancelled; err != nil {
			t.Fatalf("Cancel: %v", err)
		}

		answerCall(ctx, t, stream, prompt, `{"stopReason":"cancelled"}`)
		if err := <-prompted; err != nil {
			t.Fatalf("Prompt: %v", err)
		}
	})
}

// A cancellation holds its turn until the notification is on the wire.
//
// session/cancel names only a session, so which turn it cancels is decided by
// when it arrives. Releasing the session as soon as the old prompt was answered
// let the next turn start first, and the notification the caller had already
// asked for then cancelled it instead.
func TestACancellationThatHasNotBeenSentStillHoldsItsTurn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		client, err := acp.NewClient(&acp.ClientConfig{
			SessionUpdate:     func(context.Context, *acp.ClientConn, *acp.SessionNotification) {},
			RequestPermission: denyingPermission,
		})
		if err != nil {
			t.Fatalf("NewClient: %v", err)
		}

		startedCancel := make(chan struct{}, 1)
		conn, stream, ctx := rawAgentWithWrites(t, client, func(_ context.Context, m jsonrpc.Message) error {
			if req, ok := m.(*jsonrpc.Request); ok && req.Method == "session/cancel" {
				startedCancel <- struct{}{}
			}
			return nil
		})
		session := openSession(ctx, t, conn, stream)

		prompted := make(chan error, 1)
		go func() {
			_, err := promptAndWait(t.Context(), session, &acp.PromptParams{})
			prompted <- err
		}()
		first := expectCall(ctx, t, stream, "session/prompt")

		// Cancel starts and blocks writing its notification, because nothing is
		// reading this end yet. That is the interval the test is about.
		cancelled := make(chan error, 1)
		go func() { cancelled <- session.Cancel(t.Context(), nil) }()
		<-startedCancel

		// The agent answers the old turn first, which is exactly the ordering that
		// used to reopen the session.
		answerCall(ctx, t, stream, first, `{"stopReason":"cancelled"}`)
		if err := <-prompted; err != nil {
			t.Fatalf("Prompt: %v", err)
		}

		// A prompt started now waits for the cancellation rather than being sent
		// ahead of it, where the agent would apply that cancellation to this turn.
		waited, giveUp := context.WithTimeout(t.Context(), time.Second)
		defer giveUp()
		if _, err := promptAndWait(waited, session, &acp.PromptParams{}); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("a prompt did not wait out the unsent cancellation of the previous turn: %v", err)
		}

		// Once the notification is out, the session is the next turn's.
		expectNotification(ctx, t, stream, "session/cancel")
		if err := <-cancelled; err != nil {
			t.Fatalf("Cancel: %v", err)
		}

		next := make(chan error, 1)
		go func() {
			_, err := promptAndWait(t.Context(), session, &acp.PromptParams{})
			next <- err
		}()
		second := expectCall(ctx, t, stream, "session/prompt")
		answerCall(ctx, t, stream, second, `{"stopReason":"end_turn"}`)
		if err := <-next; err != nil {
			t.Fatalf("the next prompt: %v", err)
		}
	})
}
