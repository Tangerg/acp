package acp

import (
	"errors"
	"fmt"
)

const defaultLimit = 1024

// Limits bounds the protocol state one connection holds. A zero field takes its
// default of 1024; a negative one is refused at construction.
//
// Breaching QueuedDeliveries or InflightRequests ends the connection, because
// refusing to read would deadlock a notification handler waiting on a response
// behind it. QueuedDeliveries is usually the one worth raising: a turn's
// session/update stream is consumed by a handler that may render it, and only the
// application knows how slow that handler may be. Breaching PendingCalls refuses
// the new call with [ErrLimitExceeded] and leaves the connection usable.
// OutstandingElicitations bounds accepted URLs awaiting completion. A new
// acceptance displaces the oldest at the bound. A create is also refused when
// this many URL operations are already in progress.
type Limits struct {
	QueuedDeliveries        int
	InflightRequests        int
	PendingCalls            int
	OutstandingElicitations int
}

func (l Limits) resolve() (Limits, error) {
	for _, bound := range []struct {
		name  string
		value *int
	}{
		{"QueuedDeliveries", &l.QueuedDeliveries},
		{"InflightRequests", &l.InflightRequests},
		{"PendingCalls", &l.PendingCalls},
		{"OutstandingElicitations", &l.OutstandingElicitations},
	} {
		if *bound.value < 0 {
			return Limits{}, fmt.Errorf("acp: Limits.%s is %d; a bound cannot be negative", bound.name, *bound.value)
		}
		if *bound.value == 0 {
			*bound.value = defaultLimit
		}
	}
	return l, nil
}

// ErrLimitExceeded reports that a [Limits] bound was reached. The wrapped detail
// names which one.
var ErrLimitExceeded = errors.New("acp: limit exceeded")

var (
	errTooManyQueued       = fmt.Errorf("%w: queued deliveries", ErrLimitExceeded)
	errTooManyInflight     = fmt.Errorf("%w: inflight requests", ErrLimitExceeded)
	errTooManyPendingCalls = fmt.Errorf("%w: pending calls", ErrLimitExceeded)
)

func limitError(sentinel error, limit int) error {
	return fmt.Errorf("%w (limit %d)", sentinel, limit)
}
