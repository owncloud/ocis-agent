package tools

import (
	"errors"
	"fmt"
)

// Sentinels. Their messages, and the messages of errors that match them, are
// safe to show to the model and the user.
var (
	// ErrInvalidArgs: the arguments are malformed or out of range.
	ErrInvalidArgs = errors.New("tools: invalid arguments")
	// ErrRefused: a policy or state refusal (the target exists, a reserved
	// path, a read budget used up). The model may read the reason.
	ErrRefused = errors.New("tools: refused")
	// ErrTargetChanged: an overwrite or delete target no longer matches what
	// the user approved. Nothing was changed.
	ErrTargetChanged = errors.New("tools: the target changed since it was approved")
	// ErrInconsistentSelection: a partial approval keeps an item whose
	// destination folder is created by an item it leaves out.
	ErrInconsistentSelection = errors.New("tools: a selected item goes into a new folder that is not selected")
	// ErrStopped: Env.Stopped asked a long call to stop between two of its
	// steps (kill switch, pause, the job ended). The result returned with it
	// is definite: what ran is recorded, the rest did not run.
	ErrStopped = errors.New("tools: the call was stopped before every step ran")
	// ErrPause is what Env.Stopped returns (wrapped) for a pause: the call
	// is suspended, not settled, and resumes at the job's next claim.
	ErrPause = errors.New("tools: the call is paused")
	// ErrLeaseLost is what Env.Stopped or Env.Guard returns (wrapped) when
	// another claim holds the job now: the call stops before sending
	// anything more.
	ErrLeaseLost = errors.New("tools: the job's lease is lost")
	// ErrCheckFailed is returned (joined with ErrStopped and ErrPause) when
	// only the reads before an item failed without a definite answer (an
	// outage): nothing of that item was sent, so the call is suspended and
	// the job requeued to try again soon, as for a 401.
	ErrCheckFailed = errors.New("tools: a check before a step failed")
)

type reasonError struct {
	kind error
	msg  string
}

func (e *reasonError) Error() string        { return e.msg }
func (e *reasonError) Is(target error) bool { return target == e.kind }

func invalid(format string, a ...any) error {
	return &reasonError{kind: ErrInvalidArgs, msg: "invalid arguments: " + fmt.Sprintf(format, a...)}
}

func refuse(format string, a ...any) error {
	return &reasonError{kind: ErrRefused, msg: fmt.Sprintf(format, a...)}
}

func changed(format string, a ...any) error {
	return &reasonError{kind: ErrTargetChanged, msg: fmt.Sprintf(format, a...)}
}
