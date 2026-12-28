package acp

import (
	"context"
	"sync"
)

// A turn is one session/prompt. session/cancel names a session and not a turn,
// so a session has at most one active turn, and each side keeps that rule and
// the obligations around cancelling it in one piece of per-session state with
// one lock.

// clientTurns owns, per session, the active turn and the cancellations writing
// for it. A turn record is its identity: delayed work keeps the old record rather
// than finding a newer turn by its session ID.
type clientTurns struct {
	mu       sync.Mutex
	sessions map[SessionID]*clientTurn
}

type clientTurn struct {
	owner   *clientTurns
	session SessionID
	running bool
	// sent closes once the prompt's write has finished, which a cancellation
	// waits for so that it cannot reach the peer ahead of the prompt it names.
	sent chan struct{}
	// cancelled is set when a cancellation is committed to the wire. Permission
	// requests that arrive afterwards are answered cancelled without a dialog.
	cancelled bool
	// cancelling counts cancellations still writing; idle closes when it returns
	// to zero, so a prompt started meanwhile waits rather than being cancelled.
	cancelling int
	idle       chan struct{}
	pending    map[*inboundRequest]bool
}

// clientCancellation is one in-flight session/cancel and the permission requests
// it owes a cancelled answer.
type clientCancellation struct {
	turn       *clientTurn
	promptSent <-chan struct{}
	pending    []*inboundRequest
}

// begin claims the session's turn, waiting out a cancellation that is still
// writing.
func (t *clientTurns) begin(ctx context.Context, session SessionID) (*clientTurn, error) {
	for {
		t.mu.Lock()
		turn := t.turn(session)
		switch {
		case turn.running:
			t.mu.Unlock()
			return nil, ErrPromptInProgress
		case turn.cancelling > 0:
			idle := turn.idle
			t.mu.Unlock()
			select {
			case <-idle:
				continue
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		default:
			turn.running = true
			turn.cancelled = false
			turn.sent = make(chan struct{})
			t.mu.Unlock()
			return turn, nil
		}
	}
}

func (t *clientTurn) complete() {
	t.owner.mu.Lock()
	defer t.owner.mu.Unlock()
	t.running = false
	t.release()
}

// release forgets a turn record nothing refers to any more. Called under the
// owner's lock.
func (t *clientTurn) release() {
	if !t.running && t.cancelling == 0 && t.owner.sessions[t.session] == t {
		delete(t.owner.sessions, t.session)
	}
}

func (t *clientTurns) turn(id SessionID) *clientTurn {
	if t.sessions == nil {
		t.sessions = make(map[SessionID]*clientTurn)
	}
	turn := t.sessions[id]
	if turn == nil {
		turn = &clientTurn{owner: t, session: id, pending: make(map[*inboundRequest]bool)}
		t.sessions[id] = turn
	}
	return turn
}

// A permissionAdmission is how a permission request relates to its session's
// turn, decided in wire order.
type permissionAdmission uint8

const (
	// permissionUnowned has no active turn: the grammar does not make permission
	// requests children of a prompt, so it is served normally.
	permissionUnowned permissionAdmission = iota
	permissionOwned
	permissionCancelled
)

// registerPermission files a permission request under its session's turn. The
// returned turn is also its cleanup target, so a late handler cannot alter the
// next turn's pending set.
func (t *clientTurns) registerPermission(session SessionID, call *inboundRequest) (permissionAdmission, *clientTurn) {
	t.mu.Lock()
	defer t.mu.Unlock()
	turn := t.sessions[session]
	switch {
	case turn == nil || !turn.running:
		return permissionUnowned, nil
	case turn.cancelled:
		return permissionCancelled, nil
	default:
		turn.pending[call] = true
		return permissionOwned, turn
	}
}

func (t *clientTurn) forgetPermission(call *inboundRequest) {
	t.owner.mu.Lock()
	defer t.owner.mu.Unlock()
	delete(t.pending, call)
}

// beginCancellation commits a cancellation. Every concurrent cancellation sees
// the same pending requests until they settle, so one cannot overtake writes the
// other still owns.
func (t *clientTurns) beginCancellation(session SessionID, target *clientTurn) clientCancellation {
	t.mu.Lock()
	defer t.mu.Unlock()
	// Check and reserve under the same lock. A successor cannot slip between
	// the identity check and the write that still names only the session.
	if target != nil && (!target.running || t.sessions[session] != target) {
		return clientCancellation{}
	}
	turn := t.turn(session)
	turn.cancelled = true
	if turn.cancelling == 0 {
		turn.idle = make(chan struct{})
	}
	turn.cancelling++
	pending := make([]*inboundRequest, 0, len(turn.pending))
	for call := range turn.pending {
		pending = append(pending, call)
	}
	return clientCancellation{turn: turn, promptSent: turn.sent, pending: pending}
}

func (c clientCancellation) finish() {
	turn := c.turn
	turn.owner.mu.Lock()
	defer turn.owner.mu.Unlock()
	turn.cancelling--
	if turn.cancelling == 0 {
		close(turn.idle)
	}
	turn.release()
}

// agentTurns indexes uncommitted prompts. A present entry holds the handler's
// cancel function until session/cancel or session/close claims it. A nil entry
// keeps the session occupied until that handler commits a cancelled result.
type agentTurns struct {
	mu       sync.Mutex
	sessions map[SessionID]context.CancelCauseFunc
}

func (t *agentTurns) claim(session SessionID, cancel context.CancelCauseFunc) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, running := t.sessions[session]; running {
		return false
	}
	if t.sessions == nil {
		t.sessions = make(map[SessionID]context.CancelCauseFunc)
	}
	t.sessions[session] = cancel
	return true
}

func (t *agentTurns) cancel(session SessionID, cause error) {
	t.mu.Lock()
	cancel := t.sessions[session]
	if cancel != nil {
		t.sessions[session] = nil
	}
	t.mu.Unlock()
	if cancel != nil {
		cancel(cause)
	}
}

// commit ends the turn and reports whether it was cancelled. Only the handler of
// an admitted prompt commits it. Releasing the slot and deciding the result
// together lets the peer start its next turn during Write.
func (t *agentTurns) commit(session SessionID) (cancelled bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	cancelled = t.sessions[session] == nil
	delete(t.sessions, session)
	return cancelled
}
