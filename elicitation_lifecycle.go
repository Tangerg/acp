package acp

import (
	"errors"
	"fmt"
	"sync"
)

var errElicitationIDInUse = errors.New("acp: URL elicitation identifier is already in use")

// urlElicitations reserves the IDs of one connection's URL interactions. Presence
// in entries reserves an ID until the create is refused or the interaction
// completes. A nil entry is accepted and ready to complete. A non-nil entry
// belongs to one create or completion in progress.
type urlElicitations struct {
	mu      sync.Mutex
	entries map[ElicitationID]*urlElicitationOperation
	limit   int
}

type urlElicitationOperation struct {
	owner *urlElicitations
	id    ElicitationID
}

func newURLElicitations(limit int) *urlElicitations {
	return &urlElicitations{entries: make(map[ElicitationID]*urlElicitationOperation), limit: limit}
}

// reserve establishes uniqueness before a create reaches the wire or the user.
func (u *urlElicitations) reserve(id ElicitationID) (*urlElicitationOperation, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if _, exists := u.entries[id]; exists {
		return nil, fmt.Errorf("%w: %q", errElicitationIDInUse, id)
	}
	if len(u.entries) >= u.limit {
		return nil, fmt.Errorf("%w: URL elicitations (limit %d)", ErrLimitExceeded, u.limit)
	}
	return u.begin(id), nil
}

func (u *urlElicitations) beginCompletion(id ElicitationID) (*urlElicitationOperation, bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if op, exists := u.entries[id]; !exists || op != nil {
		return nil, false
	}
	return u.begin(id), true
}

// begin gives this operation its own identity under the registry lock. A late
// outcome from an earlier operation cannot settle the same ID a second time.
func (u *urlElicitations) begin(id ElicitationID) *urlElicitationOperation {
	op := &urlElicitationOperation{owner: u, id: id}
	u.entries[id] = op
	return op
}

// finish keeps an accepted create or a completion that committed no bytes.
func (op *urlElicitationOperation) finish(outstanding bool) {
	u := op.owner
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.entries[op.id] != op {
		return
	}
	if outstanding {
		u.entries[op.id] = nil
	} else {
		delete(u.entries, op.id)
	}
}

func (u *urlElicitations) receiveCompletion(id ElicitationID) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	if op, exists := u.entries[id]; !exists || op != nil {
		return false
	}
	delete(u.entries, id)
	return true
}
