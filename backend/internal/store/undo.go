package store

import "time"

// TriggerUndo is the trigger kind of a job that undoes the file changes of
// an earlier, ended job (its TriggerRef). It runs without the model: the
// runner plans the undo from the original's item records and requests one
// files.undo approval.
const TriggerUndo = "undo"

// UndoGoal is the fixed goal of an undo job.
const UndoGoal = "Undo the file changes of an earlier task"

// UndoJob is one undo job of an original job (ListUndoJobs).
type UndoJob struct {
	ID        string
	State     JobState
	CreatedAt time.Time
}
