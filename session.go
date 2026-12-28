package acp

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/Tangerg/acp/jsonrpc"
)

// ErrPromptInProgress refuses a second concurrent prompt on one session.
// session/cancel carries only a session identifier, which is coherent only if a
// session has at most one active turn. A session is still safe for concurrent
// use; it is overlapping prompts that are refused.
var ErrPromptInProgress = errors.New("acp: prompt already in progress for this session")

// A ClientSession is one conversation, as the client sees it. It binds the
// session identifier to its connection and holds no other state, so two handles
// for one session are interchangeable: compare them by [ClientSession.ID]. A
// [SessionID] outlives its connection; a handle does not, so reopening a session
// on another connection gives a handle bound to that one.
type ClientSession struct {
	id   SessionID
	conn *ClientConn
}

func (s *ClientSession) ID() SessionID { return s.id }

func (s *ClientSession) Conn() *ClientConn { return s.conn }

// Prompt starts one turn and returns once its prompt is on the wire.
// [PromptTurn.Cancel] targets this turn even if the caller runs late. While
// the turn runs the agent streams session/update notifications and may call back
// into this client. [PromptTurn.Wait] returns the agent's answer.
//
// ctx bounds only sending the prompt. A prompt started while a cancellation of
// the same session is still being written waits for it to finish.
func (s *ClientSession) Prompt(ctx context.Context, params *PromptParams) (*PromptTurn, error) {
	turn, err := s.conn.turns.begin(ctx, s.id)
	if err != nil {
		return nil, err
	}
	// The response observer ends the turn even after every waiter has left, and
	// losing the connection without an answer ends it too.
	call, err := s.conn.sendStandard(ctx, methodSessionPrompt, params.bind(s.id), callObserver{
		accept: func(*jsonrpc.Response) error {
			turn.complete()
			return nil
		},
		abandon: turn.complete,
	})
	close(turn.sent)
	if err != nil {
		turn.complete()
		return nil, err
	}
	return &PromptTurn{session: s, turn: turn, call: call, waiting: make(chan struct{}, 1)}, nil
}

// A PromptTurn is a sent prompt whose turn the agent has not necessarily
// answered yet.
type PromptTurn struct {
	session *ClientSession
	turn    *clientTurn
	call    outboundCall
	// waiting admits one waiter at a time, so the answer is received once and
	// kept for every later Wait.
	waiting  chan struct{}
	answered bool
	response *PromptResponse
	err      error
}

// Wait returns the agent's answer to the prompt. Cancelling ctx stops this call
// waiting and cancels the JSON-RPC request; it does not end the turn, which
// outlives the call until the agent answers, and a later Wait can still receive
// that answer. [PromptTurn.Cancel] requests a stop.
func (t *PromptTurn) Wait(ctx context.Context) (*PromptResponse, error) {
	select {
	case t.waiting <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	defer func() { <-t.waiting }()
	if t.answered {
		return t.response, t.err
	}
	response := new(PromptResponse)
	raw, err := t.session.conn.await(ctx, t.call)
	if err != nil && ctx.Err() != nil && errors.Is(err, ctx.Err()) {
		return nil, err
	}
	if err == nil {
		err = decodeResponse(raw, response)
	}
	if err != nil {
		response = nil
	}
	t.answered, t.response, t.err = true, response, err
	return response, err
}

// Cancel requests cancellation of this prompt only. Once the peer has answered,
// it succeeds without sending anything, even if the session has another turn.
// As with [ClientSession.Cancel], ctx gates admission and Wait receives the answer.
func (t *PromptTurn) Cancel(ctx context.Context, params *CancelParams) error {
	return t.session.cancel(ctx, params, t.turn)
}

// Cancel sends session/cancel for whichever turn is current, even on an idle
// session. Use [PromptTurn.Cancel] when an action belongs to a specific prompt.
// The agent must still answer the outstanding prompt, with the cancelled stop
// reason, and may send final tool-call updates before it does, so a client keeps
// accepting session/update after cancelling.
//
// The cancellation is committed once it starts: ctx gates only whether it
// starts. Pending permission requests for the session are answered cancelled
// before session/cancel is sent, and the notification waits for the prompt it
// names to be on the wire; a failure to write it ends the connection, because
// the two peers would otherwise disagree about the turn.
func (s *ClientSession) Cancel(ctx context.Context, params *CancelParams) error {
	return s.cancel(ctx, params, nil)
}

func (s *ClientSession) cancel(ctx context.Context, params *CancelParams, target *clientTurn) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	conn := s.conn
	cancellation := conn.turns.beginCancellation(s.id, target)
	if cancellation.turn == nil {
		return nil
	}
	defer cancellation.finish()
	for _, call := range cancellation.pending {
		//nolint:contextcheck // a committed cancellation's answers are the connection's to write.
		conn.respond(call, cancelledPermission(), nil)
	}
	if cancellation.promptSent != nil {
		select {
		case <-cancellation.promptSent:
		case <-conn.done():
			return conn.life.failure()
		}
	}
	writeCtx, cancel := conn.life.detached()
	defer cancel()
	//nolint:contextcheck // a committed cancellation is the connection's to finish, past ctx.
	if err := conn.notifyStandard(writeCtx, methodSessionCancel, params.bind(s.id)); err != nil {
		conn.logger.Error("sending session/cancel failed; ending the connection", slog.Any("error", err))
		conn.terminate(err)
		return err
	}
	return nil
}

// SetMode switches the agent's mode for this session. No capability gates it:
// an agent offers modes by returning them from session/new.
func (s *ClientSession) SetMode(ctx context.Context, params *SetSessionModeParams) (*SetSessionModeResponse, error) {
	return callFor[SetSessionModeResponse](ctx, &s.conn.endpoint, methodSessionSetMode, params.bind(s.id))
}

// SetConfigOption sets one of the configuration options the agent offered.
func (s *ClientSession) SetConfigOption(ctx context.Context, params *SetSessionConfigOptionParams) (*SetSessionConfigOptionResponse, error) {
	return callFor[SetSessionConfigOptionResponse](ctx, &s.conn.endpoint, methodSessionSetConfigOption, params.bind(s.id))
}

// Close ends the session and frees what the agent holds for it. The agent
// cancels work still running for the session first, so an outstanding Prompt
// answers with the cancelled stop reason. An agent answering resource-not-found
// has no such session, which leaves the same end state, so that is a successful
// close.
//
// Gated on agentCapabilities.sessionCapabilities.close.
func (s *ClientSession) Close(ctx context.Context, params *CloseSessionParams) (*CloseSessionResponse, error) {
	response, err := callFor[CloseSessionResponse](ctx, &s.conn.endpoint, methodSessionClose, params.bind(s.id))
	if errors.Is(err, ErrResourceNotFound) {
		return new(CloseSessionResponse), nil
	}
	return response, err
}

// An AgentSession is the same conversation as the agent sees it: a different
// set of operations, so a different type. It binds the session identifier to its
// connection and holds no other state. A handler may keep it beyond its own
// call, to send session/update from spawned work; it must not outlive the
// connection.
type AgentSession struct {
	id   SessionID
	conn *AgentConn
}

func (s *AgentSession) ID() SessionID { return s.id }

func (s *AgentSession) Conn() *AgentConn { return s.conn }

// Update sends the client one piece of a turn's output.
//
// After the client cancels the turn its handler's context is done, and an
// update sent with it fails; final tool-call updates for a cancelled turn are
// sent with a context that outlives it, such as context.WithoutCancel.
func (s *AgentSession) Update(ctx context.Context, params *SessionUpdateParams) error {
	return s.conn.notifyStandard(ctx, methodSessionUpdate, params.bind(s.id))
}

// RequestPermission asks the user to approve a tool call. A client that cancels
// the turn answers it with the cancelled outcome, so it never hangs on a turn
// that has ended. An outcome selecting an option that was not offered is refused.
func (s *AgentSession) RequestPermission(ctx context.Context, params *RequestPermissionParams) (*RequestPermissionResponse, error) {
	request := params.bind(s.id)
	offered, err := newPermissionOptions(request.Options)
	if err != nil {
		return nil, fmt.Errorf("acp: %w", err)
	}
	response, err := callFor[RequestPermissionResponse](ctx, &s.conn.endpoint, methodSessionRequestPermission, request)
	if err != nil {
		return nil, err
	}
	if outcomeErr := offered.check(response.Outcome); outcomeErr != nil {
		return nil, fmt.Errorf("acp: %w", outcomeErr)
	}
	return response, nil
}

// CreateElicitation asks the user for structured input within this session.
func (s *AgentSession) CreateElicitation(ctx context.Context, params *CreateElicitationParams) (*CreateElicitationResponse, error) {
	scope := &ElicitationSessionScope{SessionID: s.id}
	if params != nil {
		scope.ToolCallID = params.ToolCallID
	}
	return s.conn.createElicitation(ctx, params, scope, nil)
}

// ReadTextFile reads a text file from the client's workspace.
//
// Gated on clientCapabilities.fs.readTextFile.
func (s *AgentSession) ReadTextFile(ctx context.Context, params *ReadTextFileParams) (*ReadTextFileResponse, error) {
	return callFor[ReadTextFileResponse](ctx, &s.conn.endpoint, methodFsReadTextFile, params.bind(s.id))
}

// WriteTextFile writes a text file in the client's workspace.
//
// Gated on clientCapabilities.fs.writeTextFile.
func (s *AgentSession) WriteTextFile(ctx context.Context, params *WriteTextFileParams) (*WriteTextFileResponse, error) {
	return callFor[WriteTextFileResponse](ctx, &s.conn.endpoint, methodFsWriteTextFile, params.bind(s.id))
}

// CreateTerminal runs a command in the client's workspace and returns a handle to
// it, with the response for its _meta.
//
// Cancellation can race a terminal the client already created. A late success
// is released on a bounded cleanup budget, because the caller can no longer own
// it; a cleanup failure is logged.
//
// Gated on clientCapabilities.terminal.
func (s *AgentSession) CreateTerminal(ctx context.Context, params *CreateTerminalParams) (*TerminalHandle, *CreateTerminalResponse, error) {
	creation := &terminalCreation{session: s}
	call, err := s.conn.sendStandard(ctx, methodTerminalCreate, params.bind(s.id), callObserver{accept: creation.accept})
	if err != nil {
		return nil, nil, err
	}
	if _, awaitErr := s.conn.await(ctx, call); awaitErr != nil {
		creation.abandon() //nolint:contextcheck // cleanup owns a new deadline after the caller leaves.
		return nil, nil, awaitErr
	}
	handle, response := creation.take()
	return handle, response, nil
}
