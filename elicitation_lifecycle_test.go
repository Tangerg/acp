package acp_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Tangerg/acp"
)

// A URL elicitation is the one exchange that can outlive its own response: an
// accept consents to start the out-of-band interaction, and the agent says later
// that the accepted interaction is finished.
func TestAURLElicitationIsFinishedByItsCompletion(t *testing.T) {
	accepted := make(chan acp.ElicitationID, 1)
	finished := make(chan acp.ElicitationID, 1)

	client, err := acp.NewClient(&acp.ClientConfig{
		SessionUpdate:     func(context.Context, *acp.ClientConn, *acp.SessionNotification) {},
		RequestPermission: denyingPermission,
		Elicitation: &acp.ElicitationHandlers{
			URL: func(
				_ context.Context, _ *acp.ClientConn, _ *acp.CreateElicitationRequest,
				mode *acp.ElicitationURLMode,
			) (*acp.CreateElicitationResponse, error) {
				accepted <- mode.ElicitationID
				return &acp.CreateElicitationResponse{
					Value: &acp.ElicitationAcceptAction{},
				}, nil
			},
			Complete: func(_ context.Context, _ *acp.ClientConn, notification *acp.CompleteElicitationNotification) {
				finished <- notification.ElicitationID
			},
		},
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}

	var elicitErr, completeErr error
	agent := testAgent(t, func(
		ctx context.Context,
		session *acp.AgentSession,
		_ *acp.PromptRequest,
	) (*acp.PromptResponse, error) {
		_, elicitErr = session.CreateElicitation(ctx, acp.NewURLElicitation("sign in", "elicit-1", "https://example.invalid/sign-in"))
		if elicitErr == nil {
			completeErr = session.Conn().CompleteElicitation(ctx, &acp.CompleteElicitationNotification{
				ElicitationID: "elicit-1",
			})
		}
		return &acp.PromptResponse{StopReason: acp.StopReasonEndTurn}, nil
	})

	session := connectAndOpen(t, client, agent)
	if _, err := promptAndWait(context.Background(), session, &acp.PromptParams{}); err != nil {
		t.Fatalf("Prompt: %v", err)
	}

	if elicitErr != nil {
		t.Fatalf("CreateElicitation: %v", elicitErr)
	}
	if completeErr != nil {
		t.Fatalf("CompleteElicitation: %v", completeErr)
	}
	if id := <-accepted; id != "elicit-1" {
		t.Errorf("the client accepted %q, want elicit-1", id)
	}
	if done := <-finished; done != "elicit-1" {
		t.Errorf("the client was told %q finished, want elicit-1", done)
	}
}

func TestOnlyAnAcceptedURLElicitationBecomesOutstanding(t *testing.T) {
	var handled int
	client, err := acp.NewClient(&acp.ClientConfig{
		SessionUpdate:     func(context.Context, *acp.ClientConn, *acp.SessionNotification) {},
		RequestPermission: denyingPermission,
		Elicitation: &acp.ElicitationHandlers{
			URL: func(
				context.Context, *acp.ClientConn, *acp.CreateElicitationRequest,
				*acp.ElicitationURLMode,
			) (*acp.CreateElicitationResponse, error) {
				handled++
				var action acp.CreateElicitationResponseValue
				switch handled {
				case 1:
					action = &acp.CreateElicitationResponseDecline{}
				case 2:
					action = &acp.CreateElicitationResponseCancel{}
				default:
					action = &acp.ElicitationAcceptAction{}
				}
				return &acp.CreateElicitationResponse{Value: action}, nil
			},
			Complete: func(context.Context, *acp.ClientConn, *acp.CompleteElicitationNotification) {},
		},
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}

	var createErrors, completionErrors []error
	agent := testAgent(t, func(
		ctx context.Context,
		session *acp.AgentSession,
		_ *acp.PromptRequest,
	) (*acp.PromptResponse, error) {
		params := acp.NewURLElicitation("sign in", "reusable", "https://example.invalid/sign-in")
		for range 3 {
			_, createErr := session.CreateElicitation(ctx, params)
			createErrors = append(createErrors, createErr)
			completionCtx := ctx
			if len(createErrors) == 3 {
				var cancel context.CancelFunc
				completionCtx, cancel = context.WithCancel(ctx)
				cancel()
			}
			completionErrors = append(completionErrors, session.Conn().CompleteElicitation(
				completionCtx,
				&acp.CompleteElicitationNotification{ElicitationID: "reusable"},
			))
		}
		completionErrors = append(completionErrors, session.Conn().CompleteElicitation(
			ctx,
			&acp.CompleteElicitationNotification{ElicitationID: "reusable"},
		))
		return &acp.PromptResponse{StopReason: acp.StopReasonEndTurn}, nil
	})

	session := connectAndOpen(t, client, agent)
	if _, err := promptAndWait(context.Background(), session, &acp.PromptParams{}); err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	for i, err := range createErrors {
		if err != nil {
			t.Errorf("CreateElicitation %d: %v", i+1, err)
		}
	}
	if completionErrors[0] == nil || completionErrors[1] == nil {
		t.Error("a declined or cancelled URL elicitation was treated as outstanding")
	}
	if !errors.Is(completionErrors[2], context.Canceled) {
		t.Errorf("the unsent completion returned %v, want context cancellation", completionErrors[2])
	}
	if completionErrors[3] != nil {
		t.Errorf("the accepted URL elicitation could not be retried: %v", completionErrors[3])
	}
}

// The identifier's lifetime, which the connection owns because neither side's
// application can see the whole set.
//
// An agent "MUST keep each elicitationId unique among outstanding URL
// elicitations on that Agent-Client connection", and a URL elicitation stays
// outstanding past its own response — an accept consents to start it and the
// completion says that accepted interaction is finished.
func TestAURLElicitationIdentifierIsUniqueWhileItIsOutstanding(t *testing.T) {
	accepted := make(chan struct{}, 4)
	client, err := acp.NewClient(&acp.ClientConfig{
		SessionUpdate:     func(context.Context, *acp.ClientConn, *acp.SessionNotification) {},
		RequestPermission: denyingPermission,
		Elicitation: &acp.ElicitationHandlers{
			URL: func(
				context.Context, *acp.ClientConn, *acp.CreateElicitationRequest,
				*acp.ElicitationURLMode,
			) (*acp.CreateElicitationResponse, error) {
				accepted <- struct{}{}
				return &acp.CreateElicitationResponse{Value: &acp.ElicitationAcceptAction{}}, nil
			},
			Complete: func(context.Context, *acp.ClientConn, *acp.CompleteElicitationNotification) {},
		},
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}

	page := func(id acp.ElicitationID) *acp.CreateElicitationParams {
		return acp.NewURLElicitation("sign in", id, "https://example.invalid/")
	}

	var reused, unopened, afterCompleting, secondCompletion error
	agent := testAgent(t, func(
		ctx context.Context,
		session *acp.AgentSession,
		_ *acp.PromptRequest,
	) (*acp.PromptResponse, error) {
		conn := session.Conn()
		if _, err := session.CreateElicitation(ctx, page("e-1")); err != nil {
			return nil, err
		}
		_, reused = session.CreateElicitation(ctx, page("e-1"))
		unopened = conn.CompleteElicitation(ctx, &acp.CompleteElicitationNotification{
			ElicitationID: "never-opened",
		})

		// Completing frees the name, so the same page may be opened again.
		if err := conn.CompleteElicitation(ctx, &acp.CompleteElicitationNotification{
			ElicitationID: "e-1",
		}); err != nil {
			return nil, err
		}
		secondCompletion = conn.CompleteElicitation(ctx, &acp.CompleteElicitationNotification{
			ElicitationID: "e-1",
		})
		_, afterCompleting = session.CreateElicitation(ctx, page("e-1"))
		return &acp.PromptResponse{StopReason: acp.StopReasonEndTurn}, nil
	})

	session := connectAndOpen(t, client, agent)
	if _, err := promptAndWait(context.Background(), session, &acp.PromptParams{}); err != nil {
		t.Fatalf("Prompt: %v", err)
	}

	if reused == nil || !strings.Contains(reused.Error(), "already in use") {
		t.Errorf("a second elicitation under a live identifier was answered %v, want a refusal", reused)
	}
	if unopened == nil || !strings.Contains(unopened.Error(), "not outstanding") {
		t.Errorf("completing an elicitation nothing opened was answered %v, want a refusal", unopened)
	}
	if secondCompletion == nil {
		t.Error("completing the same elicitation twice was allowed, so the second names nothing")
	}
	if afterCompleting != nil {
		t.Errorf("the identifier was not free again after its completion: %v", afterCompleting)
	}
	if len(accepted) != 2 {
		t.Errorf("the client accepted %d URL interactions, want 2: the first and the reuse after completion", len(accepted))
	}
}

func TestOutstandingURLBoundRetainsOnlyAcceptedInteractions(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	limit := acp.Limits{OutstandingElicitations: 2}
	finished := make(chan acp.ElicitationID, 3)
	client, err := acp.NewClient(&acp.ClientConfig{
		Limits:            limit,
		SessionUpdate:     func(context.Context, *acp.ClientConn, *acp.SessionNotification) {},
		RequestPermission: denyingPermission,
		Elicitation: &acp.ElicitationHandlers{
			URL: func(_ context.Context, _ *acp.ClientConn, _ *acp.CreateElicitationRequest,
				page *acp.ElicitationURLMode,
			) (*acp.CreateElicitationResponse, error) {
				if page.ElicitationID == "declined" {
					return &acp.CreateElicitationResponse{Value: &acp.CreateElicitationResponseDecline{}}, nil
				}
				return &acp.CreateElicitationResponse{Value: &acp.ElicitationAcceptAction{}}, nil
			},
			Complete: func(_ context.Context, _ *acp.ClientConn, n *acp.CompleteElicitationNotification) {
				finished <- n.ElicitationID
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	opened := make(chan *acp.AgentSession, 1)
	agent := openingAgentWith(t, limit, openTestSession, func(_ context.Context, session *acp.AgentSession) {
		opened <- session
	})
	connectAndOpen(t, client, agent)
	var session *acp.AgentSession
	select {
	case session = <-opened:
	case <-ctx.Done():
		t.Fatal("session did not open")
	}
	try := func(id acp.ElicitationID) error {
		_, err := session.CreateElicitation(ctx, acp.NewURLElicitation("sign in", id, "https://example.invalid/"))
		return err
	}
	create := func(id acp.ElicitationID) {
		t.Helper()
		if err := try(id); err != nil {
			t.Fatalf("create %q: %v", id, err)
		}
	}
	complete := func(id acp.ElicitationID) error {
		return session.Conn().CompleteElicitation(ctx, &acp.CompleteElicitationNotification{ElicitationID: id})
	}

	create("original")
	create("declined")
	create("second")
	if err := try("third"); !errors.Is(err, acp.ErrLimitExceeded) {
		t.Fatalf("new ID at capacity: got %v, want ErrLimitExceeded", err)
	}
	if err := try("original"); err == nil || !strings.Contains(err.Error(), "already in use") {
		t.Fatalf("reused outstanding ID at capacity: %v", err)
	}
	if err := complete("original"); err != nil {
		t.Fatalf("complete original at capacity: %v", err)
	}
	create("third")
	for _, id := range []acp.ElicitationID{"second", "third"} {
		if err := complete(id); err != nil {
			t.Fatalf("complete %q: %v", id, err)
		}
	}
	for _, want := range []acp.ElicitationID{"original", "second", "third"} {
		select {
		case got := <-finished:
			if got != want {
				t.Fatalf("client completed %q, want %q", got, want)
			}
		case <-ctx.Done():
			t.Fatalf("client did not receive completion for %q", want)
		}
	}
}
