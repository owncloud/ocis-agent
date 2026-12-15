package storetest

import (
	"testing"
	"time"

	"github.com/owncloud/ocis-agent/backend/internal/store"
)

func init() { register("Undo", runUndo) }

// settleAs moves a pending approval through approved and executing to the
// state to (executed, failed or unknown), as the gate and the executor do.
func settleAs(t *testing.T, st store.Store, a store.Approval, to store.ApprovalState) {
	t.Helper()
	settleWith(t, st, a, to, `{"outcome":"done"}`)
}

// settleWith settles an approval with the stored result.
func settleWith(t *testing.T, st store.Store, a store.Approval, to store.ApprovalState, result string) {
	t.Helper()
	if _, err := decideApproval(st, a.UserID, a.ID, store.ApprovalApproved, a.ArgsHash); err != nil {
		t.Fatalf("decide: %v", err)
	}
	if _, err := transition(st, a.UserID, a.ID, store.ApprovalApproved, store.ApprovalExecuting, ""); err != nil {
		t.Fatalf("executing: %v", err)
	}
	if _, err := transition(st, a.UserID, a.ID, store.ApprovalExecuting, to, result); err != nil {
		t.Fatalf("%s: %v", to, err)
	}
}

func listUndo(t *testing.T, st store.Store, user, job string) []store.UndoJob {
	t.Helper()
	var out []store.UndoJob
	if err := viewErr(st, func(tx store.Tx) error {
		var err error
		out, err = tx.ListUndoJobs(user, job)
		return err
	}); err != nil {
		t.Fatalf("ListUndoJobs: %v", err)
	}
	return out
}

func jobStatus(t *testing.T, st store.Store, user, job string) store.JobStatus {
	t.Helper()
	var js store.JobStatus
	if err := viewErr(st, func(tx store.Tx) error {
		var err error
		js, err = tx.GetJobStatus(user, job)
		return err
	}); err != nil {
		t.Fatalf("GetJobStatus: %v", err)
	}
	return js
}

func runUndo(t *testing.T, f Factory) {
	t.Run("the undo jobs of a job are listed newest first", func(t *testing.T) {
		st, clk := open(t, f)
		mustUser(t, st, "u1")
		mustUser(t, st, "u2")
		orig := addJob(t, st, "u1", "tidy")
		other := addJob(t, st, "u1", "other")
		var undos []store.Job
		for range 2 {
			clk.Advance(time.Second)
			mustTx(t, st, func(tx store.Tx) error {
				j, err := tx.InsertJob(store.Job{UserID: "u1", TriggerKind: store.TriggerUndo, TriggerRef: orig.ID, Goal: store.UndoGoal})
				undos = append(undos, j)
				return err
			})
		}
		mustTx(t, st, func(tx store.Tx) error {
			// an undo of another job, and another user's job with the same ref
			if _, err := tx.InsertJob(store.Job{UserID: "u1", TriggerKind: store.TriggerUndo, TriggerRef: other.ID, Goal: store.UndoGoal}); err != nil {
				return err
			}
			_, err := tx.InsertJob(store.Job{UserID: "u2", TriggerKind: store.TriggerUndo, TriggerRef: orig.ID, Goal: store.UndoGoal})
			return err
		})
		got := listUndo(t, st, "u1", orig.ID)
		if len(got) != 2 || got[0].ID != undos[1].ID || got[1].ID != undos[0].ID || got[0].State != store.JobQueued ||
			!got[0].CreatedAt.After(got[1].CreatedAt) {
			t.Fatalf("undo jobs = %+v", got)
		}
		if got := listUndo(t, st, "u2", other.ID); len(got) != 0 {
			t.Fatalf("another user's undo jobs = %+v", got)
		}
		if got := listUndo(t, st, "u1", undos[0].ID); len(got) != 0 {
			t.Fatalf("an undo job has no undo jobs: %+v", got)
		}
	})

	t.Run("a job's effects count its executed and unknown approvals", func(t *testing.T) {
		st, clk := open(t, f)
		c := runningFor(t, st, "u1")
		var as []store.Approval
		mustTx(t, st, func(tx store.Tx) error {
			for i, tool := range []string{"files.delete", "files.move", "files.copy", "files.write_new", "files.undo", "files.overwrite"} {
				a := approvalFor(c, clk, string(rune('a'+i)))
				a.Tool = tool
				a, err := tx.InsertApproval(a, c.Fence)
				if err != nil {
					return err
				}
				as = append(as, a)
			}
			_, err := tx.ReleaseJob(c, store.JobWaitingApproval, nil, "")
			return err
		})
		if js := jobStatus(t, st, "u1", c.Job.ID); js.Effects != 0 {
			t.Fatalf("effects while pending = %d", js.Effects)
		}
		settleAs(t, st, as[0], store.ApprovalExecuted)
		settleAs(t, st, as[1], store.ApprovalUnknown)
		settleAs(t, st, as[2], store.ApprovalFailed)
		if _, err := decideApproval(st, "u1", as[3].ID, store.ApprovalRejected, as[3].ArgsHash); err != nil {
			t.Fatal(err)
		}
		settleAs(t, st, as[4], store.ApprovalExecuted) // an undo's own call is no effect to undo
		js := jobStatus(t, st, "u1", c.Job.ID)
		if js.Effects != 2 {
			t.Fatalf("effects = %d, want 2 (executed and unknown)", js.Effects)
		}
		// a call with items counts its done and unknown items (a skipped
		// or failed item changed nothing)
		settleWith(t, st, as[5], store.ApprovalExecuted, `{"outcome":"done","result":{"items":[`+
			`{"id":"1","status":"done"},{"id":"2","status":"unknown"},{"id":"3","status":"skipped"},{"id":"4","status":"done"}]}}`)
		if js := jobStatus(t, st, "u1", c.Job.ID); js.Effects != 5 {
			t.Fatalf("effects = %d, want 5 (2 calls and 3 items)", js.Effects)
		}
		var m map[string]store.JobStatus
		if err := viewErr(st, func(tx store.Tx) error {
			var err error
			m, err = tx.JobStatuses("u1", []string{c.Job.ID})
			return err
		}); err != nil || m[c.Job.ID].Effects != 5 {
			t.Fatalf("JobStatuses = %+v %v", m, err)
		}
	})
}
