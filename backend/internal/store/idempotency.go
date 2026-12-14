package store

import (
	"encoding/json"
	"time"
)

// IdemState is the state of an idempotency record.
type IdemState string

// Idempotency states.
const (
	IdemStarted IdemState = "started"
	IdemDone    IdemState = "done"
	IdemFailed  IdemState = "failed"
)

// Valid reports whether s is a known state.
func (s IdemState) Valid() bool {
	return s == IdemStarted || s == IdemDone || s == IdemFailed
}

// IdemRecord remembers that a side-effecting call was started for a key, and
// how it ended. A record that stays started after a crash means the outcome
// of the call is unknown.
type IdemRecord struct {
	Key        string
	UserID     string
	Tool       string
	State      IdemState
	StartedAt  time.Time
	FinishedAt *time.Time
	Result     json.RawMessage
	// Suspended: the started call stopped cleanly between two of its steps
	// (a pause) and its worker recorded that under the job's lease, after
	// the call returned: no request of it is in flight, so the next claim
	// may resume it at once. Result then holds the partial result.
	Suspended bool
	// SettleUntil (zero: none) holds a started record of a still-active job
	// back: an executor that finds such a record of an earlier claim waits
	// until then before reconciling it, so the previous worker has stopped
	// unless its process stalled between its lease check and sending
	// (DeferIdempotent).
	SettleUntil time.Time
}
