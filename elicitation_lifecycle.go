package acp

import (
	"errors"
	"fmt"
	"sync"
)

var errElicitationIDInUse = errors.New("acp: URL elicitation identifier is already in use")

// An ID belongs to exactly one set. Active operations protect a create or
// completion on the wire. The outstanding set holds accepted interactions in
// acceptance order and can forget the oldest because completion is optional.
type urlElicitations struct {
	mu          sync.Mutex
	active      map[ElicitationID]*urlElicitationOperation
	outstanding map[ElicitationID]uint64
	limit       int
	next        uint64
}

// Each operation has its own identity, so a late outcome cannot settle a
// subsequent operation on the same ID. A completion retains its original age.
type urlElicitationOperation struct {
	owner *urlElicitations
	id    ElicitationID
	order uint64
}

func newURLElicitations(limit int) *urlElicitations {
	return &urlElicitations{
		active:      make(map[ElicitationID]*urlElicitationOperation),
		outstanding: make(map[ElicitationID]uint64),
		limit:       limit,
	}
}

// reserve establishes uniqueness before a create reaches the wire or the user.
func (u *urlElicitations) reserve(id ElicitationID) (*urlElicitationOperation, error) {
	u.mu.Lock()
	defer u.mu.Unlock()

	if _, accepted := u.outstanding[id]; accepted || u.active[id] != nil {
		return nil, fmt.Errorf("%w: %q", errElicitationIDInUse, id)
	}
	if len(u.active) >= u.limit {
		return nil, fmt.Errorf("%w: URL elicitations in progress (limit %d)", ErrLimitExceeded, u.limit)
	}
	op := &urlElicitationOperation{owner: u, id: id}
	u.active[id] = op
	return op, nil
}

func (u *urlElicitations) beginCompletion(id ElicitationID) (*urlElicitationOperation, bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	order, ok := u.outstanding[id]
	if !ok {
		return nil, false
	}
	delete(u.outstanding, id)
	op := &urlElicitationOperation{owner: u, id: id, order: order}
	u.active[id] = op
	return op, true
}

// finish keeps an interaction outstanding after an accepting create or a
// completion write that the transport proved uncommitted.
func (op *urlElicitationOperation) finish(outstanding bool) {
	u := op.owner
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.active[op.id] != op {
		return
	}
	delete(u.active, op.id)
	if !outstanding {
		return
	}
	order := op.order
	if order == 0 {
		u.next++
		order = u.next
	}
	u.outstanding[op.id] = order
	if len(u.outstanding) > u.limit {
		oldest := op.id
		for id, age := range u.outstanding {
			if age < u.outstanding[oldest] {
				oldest = id
			}
		}
		delete(u.outstanding, oldest)
	}
}

// receiveCompletion leaves provisional, unknown and already completed IDs alone.
func (u *urlElicitations) receiveCompletion(id ElicitationID) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	_, known := u.outstanding[id]
	delete(u.outstanding, id)
	return known
}
