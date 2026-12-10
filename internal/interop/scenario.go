// Package interop drives the Go client used to record and verify reference SDK transcripts.
package interop

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/Tangerg/acp"
)

// Scenario identifies one recorded conversation and the user actions that produce it.
type Scenario struct {
	Name string
	File string
	play func(context.Context, *acp.ClientConn, *observations) error
}

// Scenarios are the exchanges covered by the reference agent.
var Scenarios = [...]Scenario{
	{Name: "a full turn with a permission prompt", File: "turn.json", play: promptTurn("turn")},
	{Name: "a cancelled turn whose final updates still arrive", File: "cancel.json", play: playCancel},
	{Name: "authentication as control flow", File: "auth.json", play: playAuth},
	{Name: "the workspace operations", File: "workspace.json", play: promptTurn("workspace")},
	{Name: "both elicitation modes", File: "elicitation.json", play: promptTurn("elicit")},
}

// Run plays the scenario and returns the observations after every handler has finished.
func (s Scenario) Run(ctx context.Context, transport acp.Transport) (Observed, error) {
	seen := &observations{updated: make(chan struct{})}
	client, err := interopClient(seen)
	if err != nil {
		return Observed{}, err
	}
	conn, err := client.Connect(ctx, transport)
	if err != nil {
		return Observed{}, err
	}
	playErr := s.play(ctx, conn, seen)
	closeErr := conn.Close()
	waitErr := conn.Wait()
	if runErr := errors.Join(playErr, closeErr, waitErr); runErr != nil {
		return Observed{}, runErr
	}
	return seen.Observed, nil
}

type observations struct {
	mu sync.Mutex
	Observed
	// updated closes at the first update, which is how a scenario knows a turn is
	// under way.
	updated chan struct{}
}

func (o *observations) update(text string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.Updates = append(o.Updates, text)
	if len(o.Updates) == 1 {
		close(o.updated)
	}
}

func interopClient(seen *observations) (*acp.Client, error) {
	return acp.NewClient(&acp.ClientConfig{
		Info: &acp.Implementation{Name: "acp-go-interop", Version: "0.0.0"},
		SessionUpdate: func(_ context.Context, _ *acp.ClientConn, notification *acp.SessionNotification) {
			seen.update(describeUpdate(notification.Update))
		},
		RequestPermission: func(
			_ context.Context,
			_ *acp.ClientConn,
			request *acp.RequestPermissionRequest,
		) (*acp.RequestPermissionResponse, error) {
			seen.mu.Lock()
			seen.PermissionRequests++
			seen.mu.Unlock()
			return &acp.RequestPermissionResponse{
				Outcome: &acp.SelectedPermissionOutcome{OptionID: request.Options[0].OptionID},
			}, nil
		},
		// Both modes, because the capability the client advertises is what decides
		// whether the reference implementation may send either.
		Elicitation: &acp.ElicitationHandlers{
			Form: func(
				_ context.Context,
				_ *acp.ClientConn,
				request *acp.CreateElicitationRequest,
				mode *acp.ElicitationFormMode,
			) (*acp.CreateElicitationResponse, error) {
				seen.mu.Lock()
				seen.Elicitations = append(seen.Elicitations,
					"form:"+describeScope(mode.Value)+":"+request.Message)
				seen.mu.Unlock()
				answer := acp.ElicitationContentValueString("main")
				return &acp.CreateElicitationResponse{
					Value: &acp.ElicitationAcceptAction{
						Content: acp.OptValue(map[string]acp.ElicitationContentValue{"branch": &answer}),
					},
				}, nil
			},
			URL: func(
				_ context.Context,
				_ *acp.ClientConn,
				_ *acp.CreateElicitationRequest,
				mode *acp.ElicitationURLMode,
			) (*acp.CreateElicitationResponse, error) {
				seen.mu.Lock()
				seen.Elicitations = append(seen.Elicitations, "url:"+string(mode.ElicitationID))
				seen.mu.Unlock()
				return &acp.CreateElicitationResponse{
					Value: &acp.ElicitationAcceptAction{},
				}, nil
			},
			Complete: func(_ context.Context, _ *acp.ClientConn, notification *acp.CompleteElicitationNotification) {
				seen.mu.Lock()
				seen.ElicitationsDone = append(seen.ElicitationsDone, string(notification.ElicitationID))
				seen.mu.Unlock()
			},
		},
		ReadTextFile: func(
			_ context.Context,
			_ *acp.ClientConn,
			request *acp.ReadTextFileRequest,
		) (*acp.ReadTextFileResponse, error) {
			seen.mu.Lock()
			seen.FilesRead = append(seen.FilesRead, request.Path)
			seen.mu.Unlock()
			return &acp.ReadTextFileResponse{Content: "the file's contents"}, nil
		},
		WriteTextFile: func(
			_ context.Context,
			_ *acp.ClientConn,
			request *acp.WriteTextFileRequest,
		) (*acp.WriteTextFileResponse, error) {
			seen.mu.Lock()
			seen.FilesWritten = append(seen.FilesWritten, request.Path)
			seen.mu.Unlock()
			return &acp.WriteTextFileResponse{}, nil
		},
		Terminal: &acp.TerminalHandlers{
			Create: func(
				_ context.Context,
				_ *acp.ClientConn,
				_ *acp.CreateTerminalRequest,
			) (*acp.CreateTerminalResponse, error) {
				seen.mu.Lock()
				seen.TerminalsCreated++
				seen.mu.Unlock()
				return &acp.CreateTerminalResponse{TerminalID: "interop-terminal"}, nil
			},
			Output: func(
				_ context.Context,
				_ *acp.ClientConn,
				_ *acp.TerminalOutputRequest,
			) (*acp.TerminalOutputResponse, error) {
				return &acp.TerminalOutputResponse{Output: "done\n", Truncated: false}, nil
			},
			WaitForExit: func(
				_ context.Context,
				_ *acp.ClientConn,
				_ *acp.WaitForTerminalExitRequest,
			) (*acp.WaitForTerminalExitResponse, error) {
				return &acp.WaitForTerminalExitResponse{ExitCode: acp.OptValue(uint32(0))}, nil
			},
			Kill: func(_ context.Context, _ *acp.ClientConn, _ *acp.KillTerminalRequest) (*acp.KillTerminalResponse, error) {
				return &acp.KillTerminalResponse{}, nil
			},
			Release: func(_ context.Context, _ *acp.ClientConn, _ *acp.ReleaseTerminalRequest) (*acp.ReleaseTerminalResponse, error) {
				return &acp.ReleaseTerminalResponse{}, nil
			},
		},
	})
}

// describeUpdate reduces an update to something a transcript can assert on. The
// arm and its salient field, not the whole payload: the messages are already in
// the transcript, and what this records is what the client made of them.
func describeUpdate(update acp.SessionUpdate) string {
	switch update := update.(type) {
	case *acp.AgentMessageChunk:
		if text, ok := update.Content.(*acp.TextContent); ok {
			return "agent_message_chunk:" + text.Text
		}
		return "agent_message_chunk"
	case *acp.ToolCall:
		return "tool_call:" + string(update.ToolCallID)
	case *acp.ToolCallUpdate:
		status, _ := update.Status.Get()
		return "tool_call_update:" + string(status)
	default:
		return fmt.Sprintf("%T", update)
	}
}

func promptTurn(text string) func(context.Context, *acp.ClientConn, *observations) error {
	return func(ctx context.Context, conn *acp.ClientConn, seen *observations) error {
		session, _, err := conn.NewSession(ctx, &acp.NewSessionRequest{Cwd: "/w"})
		if err != nil {
			return err
		}
		turn, err := session.Prompt(ctx, &acp.PromptParams{
			Prompt: []acp.ContentBlock{&acp.TextContent{Text: text}},
		})
		if err != nil {
			return err
		}
		response, err := turn.Wait(ctx)
		if err != nil {
			return err
		}
		seen.mu.Lock()
		seen.StopReason = string(response.StopReason)
		seen.mu.Unlock()
		return nil
	}
}

func playCancel(ctx context.Context, conn *acp.ClientConn, seen *observations) error {
	session, _, err := conn.NewSession(ctx, &acp.NewSessionRequest{Cwd: "/w"})
	if err != nil {
		return err
	}

	turn, err := session.Prompt(ctx, &acp.PromptParams{
		Prompt: []acp.ContentBlock{&acp.TextContent{Text: "cancel"}},
	})
	if err != nil {
		return err
	}
	prompted := make(chan error, 1)
	var response *acp.PromptResponse
	go func() {
		var promptErr error
		response, promptErr = turn.Wait(ctx)
		prompted <- promptErr
	}()

	select {
	case <-seen.updated:
	case promptErr := <-prompted:
		return errors.Join(errors.New("the turn ended before its first update"), promptErr)
	case <-ctx.Done():
		return fmt.Errorf("waiting for the turn's first update: %w", ctx.Err())
	}
	if cancelErr := session.Cancel(ctx, nil); cancelErr != nil {
		return cancelErr
	}
	if promptErr := <-prompted; promptErr != nil {
		return promptErr
	}

	seen.mu.Lock()
	seen.StopReason = string(response.StopReason)
	seen.mu.Unlock()
	return nil
}

func playAuth(ctx context.Context, conn *acp.ClientConn, seen *observations) error {
	_, _, err := conn.NewSession(ctx, &acp.NewSessionRequest{Cwd: "/auth"})
	if !errors.Is(err, acp.ErrAuthRequired) {
		return errors.Join(errors.New("expected ErrAuthRequired from session/new"), err)
	}
	seen.mu.Lock()
	seen.AuthRequired = true
	seen.mu.Unlock()

	if _, authErr := conn.Authenticate(ctx, &acp.AuthenticateRequest{MethodID: "interop"}); authErr != nil {
		return authErr
	}
	if _, _, sessionErr := conn.NewSession(ctx, &acp.NewSessionRequest{Cwd: "/auth"}); sessionErr != nil {
		return sessionErr
	}
	seen.mu.Lock()
	seen.Authenticated = true
	seen.mu.Unlock()
	return nil
}

// describeScope names which of the two scopes an elicitation arrived under,
// without the request identifier a request scope carries: a replaying client
// mints its own identifiers, so the recorded one would not match.
func describeScope(scope acp.ElicitationFormModeValue) string {
	switch scope := scope.(type) {
	case *acp.ElicitationSessionScope:
		if id, tied := scope.ToolCallID.Get(); tied {
			return "session/" + string(id)
		}
		return "session"
	case *acp.ElicitationRequestScope:
		return "request"
	default:
		return "unknown"
	}
}
