package approvals

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/owncloud/ocis-agent/backend/internal/audit"
	"github.com/owncloud/ocis-agent/backend/internal/auth"
	"github.com/owncloud/ocis-agent/backend/internal/store"
	"github.com/owncloud/ocis-agent/backend/internal/tools"
)

const davRoot = "/remote.php/dav/spaces/" + drive

// tidy proposes a reorganization of /D with six items and returns the
// pending approval.
func tidy(f *fixture) (store.Claim, store.Approval) {
	f.t.Helper()
	for _, n := range []string{"a", "b", "c", "d", "e"} {
		f.fake.PutFile(drive, "/D/"+n+".txt", []byte(n))
	}
	c, as := f.requested(call("c1", "files.reorganize", `{"base":"/D","items":[
	 {"id":"1","op":"mkdir","path":"/D/New"},
	 {"id":"2","op":"move","from":"/D/a.txt","to":"/D/New/a.txt"},
	 {"id":"3","op":"move","from":"/D/b.txt","to":"/D/New/b.txt"},
	 {"id":"4","op":"trash","path":"/D/c.txt"},
	 {"id":"5","op":"trash","path":"/D/d.txt"},
	 {"id":"6","op":"move","from":"/D/e.txt","to":"/D/e2.txt"}]}`))
	return c, as[0]
}

func partial(a store.Approval, ids ...string) DecisionItem {
	return DecisionItem{ApprovalID: a.ID, Decision: store.ApprovalApproved, ArgsHash: a.ArgsHash, Partial: true, Items: ids}
}

func (f *fixture) lastAudit(kind string) audit.Record {
	f.t.Helper()
	recs := f.records()
	for i := len(recs) - 1; i >= 0; i-- {
		if recs[i].Kind == kind {
			return recs[i]
		}
	}
	f.t.Fatalf("no %s event", kind)
	return audit.Record{}
}

func (f *fixture) writes() []string {
	var w []string
	for _, r := range f.fake.Requests() {
		switch r.Method {
		case "PUT", "MKCOL", "MOVE", "COPY", "DELETE":
			w = append(w, r.Method+" "+strings.TrimPrefix(r.Path, davRoot))
		}
	}
	return w
}

func TestAPartialApprovalExecutesExactlyTheTickedItems(t *testing.T) {
	f := newFixture(t)
	_, a := tidy(f)
	out, err := f.gate.Decide(bg, userID, userID, []DecisionItem{partial(a, "6", "1", "4", "2")})
	if err != nil {
		t.Fatal(err)
	}
	got := out[0]
	if got.State != store.ApprovalApproved || !got.Partial() || got.ArgsHash != a.ArgsHash || string(got.Args) != string(a.Args) {
		t.Fatalf("decided = %+v", got)
	}
	wantSub := `{"base":"/D","items":[{"id":"1","op":"mkdir","path":"/D/New"},{"from":"/D/a.txt","id":"2","op":"move","to":"/D/New/a.txt"},{"id":"4","op":"trash","path":"/D/c.txt"},{"from":"/D/e.txt","id":"6","op":"move","to":"/D/e2.txt"}]}`
	if string(got.ApprovedArgs) != wantSub {
		t.Fatalf("approved args = %s", got.ApprovedArgs)
	}
	if h, _ := tools.ArgsHash(got.ApprovedArgs); got.ApprovedArgsHash != h || got.ApprovedIdemKey != tools.IdemKey(a.JobID, a.CallID, h) {
		t.Fatalf("approved hash %s key %s", got.ApprovedArgsHash, got.ApprovedIdemKey)
	}
	ev := f.lastAudit(audit.KindApprovalDecided)
	if ev.Outcome != "approved" || ev.ArgsHash != a.ArgsHash ||
		!strings.Contains(ev.Detail, "approved_items=4") || !strings.Contains(ev.Detail, "unticked_items=2") ||
		!strings.Contains(ev.Detail, "approved_hash="+got.ApprovedArgsHash) {
		t.Fatalf("decision event = %+v", ev)
	}

	c := f.reclaim()
	f.fake.ResetRequests()
	res, err := f.ex.Run(bg, c, f.env, a.ID)
	if err != nil || res.State != OutcomeDone {
		t.Fatalf("run = %+v %v", res, err)
	}
	if w := strings.Join(f.writes(), ","); w != "MKCOL /D/New,MOVE /D/a.txt,DELETE /D/c.txt,MOVE /D/e.txt" {
		t.Fatalf("writes = %s", w)
	}
	for _, untouched := range []string{"/D/b.txt", "/D/d.txt"} {
		if _, _, ok := f.fake.File(drive, untouched); !ok {
			t.Fatalf("the unticked %s was changed", untouched)
		}
	}
	if !strings.Contains(res.Result.Summary, "the user approved 4 of 6 items; items 3,5 were left out and not run") {
		t.Fatalf("summary = %q", res.Result.Summary)
	}
	if len(res.Result.Items) != 4 || res.Result.Items[2].ID != "4" || res.Result.Items[2].Status != tools.ItemDone {
		t.Fatalf("records = %+v", res.Result.Items)
	}
	// the execution is keyed by the subset, and its records are stored
	if rec, err := f.idem(got.ApprovedIdemKey); err != nil || rec.State != store.IdemDone {
		t.Fatalf("subset record = %+v %v", rec, err)
	}
	if _, err := f.idem(a.IdemKey); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("the original key must not be used: %v", err)
	}
	so, err := store.DecodeOutcome(f.approvalOf(a.ID).Result)
	if err != nil || so.Result == nil || len(so.Result.Items) != 4 || so.Result.Items[3].From != "/D/e.txt" {
		t.Fatalf("stored outcome = %+v %v", so, err)
	}
	if ev := f.lastAudit(audit.KindActionExecuted); ev.ArgsHash != got.ApprovedArgsHash || ev.Risk != "destructive" {
		t.Fatalf("executed event = %+v", ev)
	}
}

// The risk recorded is the proposal's, the one the user decided on, even
// when the ticked items alone (no trash) would be a write.
func TestAPartialApprovalKeepsTheRiskOfTheProposal(t *testing.T) {
	f := newFixture(t)
	_, a := tidy(f)
	if _, err := f.gate.Decide(bg, userID, userID, []DecisionItem{partial(a, "1", "2")}); err != nil {
		t.Fatal(err)
	}
	c := f.reclaim()
	if _, err := f.ex.Run(bg, c, f.env, a.ID); err != nil {
		t.Fatal(err)
	}
	if ev := f.lastAudit(audit.KindActionExecuted); ev.Risk != "destructive" {
		t.Fatalf("executed event risk = %s", ev.Risk)
	}
	if _, _, ok := f.fake.File(drive, "/D/c.txt"); !ok {
		t.Fatal("an unticked trash item ran")
	}
}

func TestAPartialApprovalRefusesASelectionMissingItsNewFolder(t *testing.T) {
	f := newFixture(t)
	c, a := tidy(f)
	_, err := f.gate.Decide(bg, userID, userID, []DecisionItem{partial(a, "2", "4")})
	if !errors.Is(err, tools.ErrInconsistentSelection) {
		t.Fatalf("err = %v", err)
	}
	if got := f.approvalOf(a.ID); got.State != store.ApprovalPending || got.Partial() {
		t.Fatalf("approval = %+v", got)
	}
	if f.jobState(c.Job.ID) != store.JobWaitingApproval || strings.Contains(f.kinds(), "approval_decided") {
		t.Fatal("a refused selection decided something")
	}
}

func TestAnEmptySelectionIsARejection(t *testing.T) {
	f := newFixture(t)
	c, a := tidy(f)
	out, err := f.gate.Decide(bg, userID, userID, []DecisionItem{partial(a)})
	if err != nil || out[0].State != store.ApprovalRejected || out[0].Partial() {
		t.Fatalf("out = %+v %v", out, err)
	}
	ev := f.lastAudit(audit.KindApprovalDecided)
	if ev.Outcome != "rejected" || !strings.Contains(ev.Detail, "approved_items=0") || !strings.Contains(ev.Detail, "unticked_items=6") {
		t.Fatalf("event = %+v", ev)
	}
	if f.jobState(c.Job.ID) != store.JobQueued {
		t.Fatal("the job must resume after the rejection")
	}
}

func TestSelectingEveryItemIsAPlainApproval(t *testing.T) {
	f := newFixture(t)
	_, a := tidy(f)
	out, err := f.gate.Decide(bg, userID, userID, []DecisionItem{partial(a, "1", "2", "3", "4", "5", "6")})
	if err != nil || out[0].State != store.ApprovalApproved || out[0].Partial() {
		t.Fatalf("out = %+v %v", out, err)
	}
	if ev := f.lastAudit(audit.KindApprovalDecided); !strings.Contains(ev.Detail, "approved_items=6") || !strings.Contains(ev.Detail, "unticked_items=0") {
		t.Fatalf("event = %+v", ev)
	}
}

func TestPartialDecisionsThatMakeNoSenseAreInvalid(t *testing.T) {
	f := newFixture(t)
	_, a := tidy(f)
	_, as := f.requested(call("c9", "files.create_folder", `{"path":"/x"}`))
	rejectWithItems := partial(a, "1")
	rejectWithItems.Decision = store.ApprovalRejected
	for name, it := range map[string]DecisionItem{
		"a tool without items": partial(as[0], "1"),
		"a rejection":          rejectWithItems,
		"an unknown id":        partial(a, "1", "9"),
		"a duplicate id":       partial(a, "1", "1"),
	} {
		if _, err := f.gate.Decide(bg, userID, userID, []DecisionItem{it}); !errors.Is(err, store.ErrInvalid) {
			t.Errorf("%s: err = %v, want ErrInvalid", name, err)
		}
	}
	if f.approvalOf(a.ID).State != store.ApprovalPending {
		t.Fatal("an invalid decision changed the approval")
	}
}

// A subset that was stored without the gate (a forged row) must never run.
func TestRunRefusesAStoredSubsetThatIsNotTheOriginals(t *testing.T) {
	forged := `{"base":"/D","items":[{"id":"1","op":"trash","path":"/D/keep.txt"}]}`
	fh, _ := tools.ArgsHash([]byte(forged))
	cases := map[string]func(a store.Approval) store.ApprovedSubset{
		"an item that was never proposed": func(a store.Approval) store.ApprovedSubset {
			return store.ApprovedSubset{Args: []byte(forged), ArgsHash: fh, IdemKey: tools.IdemKey(a.JobID, a.CallID, fh)}
		},
		"a key of another call": func(a store.Approval) store.ApprovedSubset {
			good, _ := tools.SubsetCall(tools.NewReorganize(), a.JobID, a.CallID, a.Args, []string{"1", "2"})
			return store.ApprovedSubset{Args: good.Args, ArgsHash: good.ArgsHash, IdemKey: tools.IdemKey(a.JobID, "c2", good.ArgsHash)}
		},
		"a hash of other arguments": func(a store.Approval) store.ApprovedSubset {
			good, _ := tools.SubsetCall(tools.NewReorganize(), a.JobID, a.CallID, a.Args, []string{"1", "2"})
			return store.ApprovedSubset{Args: good.Args, ArgsHash: fh, IdemKey: tools.IdemKey(a.JobID, a.CallID, fh)}
		},
	}
	for name, sub := range cases {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.fake.PutFile(drive, "/D/keep.txt", []byte("keep"))
			_, a := tidy(f)
			if err := f.st.InTx(bg, func(tx store.Tx) error {
				_, err := tx.DecideApprovalSubset(userID, a.ID, userID, a.ArgsHash, sub(a))
				if err != nil {
					return err
				}
				_, err = tx.ResumeJobIfSettled(userID, a.JobID)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			c := f.reclaim()
			f.fake.ResetRequests()
			if _, err := f.ex.Run(bg, c, f.env, a.ID); !errors.Is(err, ErrTampered) {
				t.Fatalf("run = %v, want ErrTampered", err)
			}
			if w := f.writes(); len(w) != 0 {
				t.Fatalf("a forged subset wrote: %v", w)
			}
			if f.approvalOf(a.ID).State != store.ApprovalApproved {
				t.Fatal("a refused run moved the approval")
			}
		})
	}
}

func TestAFailureMidBatchIsReconciledAndFinished(t *testing.T) {
	f := newFixture(t)
	_, a := tidy(f)
	f.fake.Fail("MOVE", davRoot+"/D/b.txt", http.StatusInternalServerError, 1)
	c := f.approve(a)
	out, err := f.ex.Run(bg, c, f.env, a.ID)
	if err != nil || out.State != OutcomeDone {
		t.Fatalf("run = %+v %v", out, err)
	}
	for _, r := range out.Result.Items {
		if r.Status != tools.ItemDone {
			t.Fatalf("item %s is %s after the retry", r.ID, r.Status)
		}
	}
	for _, gone := range []string{"/D/a.txt", "/D/b.txt", "/D/c.txt", "/D/d.txt", "/D/e.txt"} {
		if _, _, ok := f.fake.File(drive, gone); ok {
			t.Fatalf("%s is still there", gone)
		}
	}
}

// The item keeps failing: the call's outcome is unknown, and every item
// keeps its record (done before the failure, unknown from there).
func TestAnItemThatKeepsFailingLeavesAnUnknownOutcomeWithEveryRecord(t *testing.T) {
	f := newFixture(t)
	_, a := tidy(f)
	f.fake.Fail("MOVE", davRoot+"/D/b.txt", http.StatusInternalServerError, -1)
	c := f.approve(a)
	out, err := f.ex.Run(bg, c, f.env, a.ID)
	if err != nil || out.State != OutcomeUnknown {
		t.Fatalf("run = %+v %v", out, err)
	}
	got := f.approvalOf(a.ID)
	if got.State != store.ApprovalUnknown || !got.NeedsVerification() {
		t.Fatalf("approval = %+v", got)
	}
	so, err := store.DecodeOutcome(got.Result)
	if err != nil || so.Outcome != "unknown" || so.Result == nil || len(so.Result.Items) != 6 {
		t.Fatalf("stored = %s", got.Result)
	}
	want := []string{"done", "done", "unknown", "unknown", "unknown", "unknown"}
	for i, r := range so.Result.Items {
		if r.Status != want[i] {
			t.Fatalf("item %s: %s, want %s (%s)", r.ID, r.Status, want[i], got.Result)
		}
	}
	if _, _, ok := f.fake.File(drive, "/D/c.txt"); !ok {
		t.Fatal("items after the failing one ran")
	}
}

// A crash after the call leaves the subset's record started; once the job
// ended, ReconcileOrphans finds it by the subset's key and checks the subset.
func TestAnOrphanedPartialApprovalIsReconciledWithItsSubset(t *testing.T) {
	f := newFixture(t)
	_, a := tidy(f)
	if _, err := f.gate.Decide(bg, userID, userID, []DecisionItem{partial(a, "1", "2")}); err != nil {
		t.Fatal(err)
	}
	c := f.reclaim()
	f.crashAt("afterExecute")
	if _, err := f.ex.Run(bg, c, f.env, a.ID); !errors.Is(err, errCrash) {
		t.Fatalf("run = %v", err)
	}
	f.ex.hook = nil
	f.cancel(a.JobID)
	sum, err := f.ex.ReconcileOrphans(bg, f.envFor(), f.due(), 10)
	if err != nil || sum.Resolved != 1 {
		t.Fatalf("summary = %+v %v", sum, err)
	}
	got := f.approvalOf(a.ID)
	so, _ := store.DecodeOutcome(got.Result)
	if got.State != store.ApprovalExecuted || so.Result == nil || len(so.Result.Items) != 2 ||
		!strings.Contains(so.Result.Summary, "left out and not run") {
		t.Fatalf("approval = %s %s", got.State, got.Result)
	}
	if rec, err := f.idem(got.ApprovedIdemKey); err != nil || rec.State != store.IdemDone {
		t.Fatalf("record = %+v %v", rec, err)
	}
}

// A crash before the call ran anything: every record says "had not run",
// so the orphan is "not run" (failed), not partly run.
func TestAnOrphanedReorganizationThatNeverRanIsNotRun(t *testing.T) {
	f := newFixture(t)
	_, a := tidy(f)
	c := f.approve(a)
	f.crashAt("afterA")
	if _, err := f.ex.Run(bg, c, f.env, a.ID); !errors.Is(err, errCrash) {
		t.Fatalf("run = %v", err)
	}
	f.ex.hook = nil
	f.cancel(a.JobID)
	sum, err := f.ex.ReconcileOrphans(bg, f.envFor(), f.due(), 10)
	if err != nil || sum.Resolved != 1 {
		t.Fatalf("summary = %+v %v", sum, err)
	}
	got := f.approvalOf(a.ID)
	so, _ := store.DecodeOutcome(got.Result)
	if got.State != store.ApprovalFailed || so.Reason != notRetried {
		t.Fatalf("approval = %s %s", got.State, got.Result)
	}
	if w := f.writes(); len(w) != 0 {
		t.Fatalf("writes = %v", w)
	}
}

// A crash after some items ran: the orphan is unknown and keeps the records.
func TestAnOrphanedReorganizationThatPartlyRanIsUnknown(t *testing.T) {
	f := newFixture(t)
	_, a := tidy(f)
	c := f.approve(a)
	lost := f.fake.LoseResponse("MOVE", davRoot+"/D/b.txt", 1)
	ctx, cancel := context.WithCancel(bg)
	defer cancel()
	go func() { <-lost; cancel() }()
	if _, err := f.ex.Run(ctx, c, f.env, a.ID); err == nil {
		t.Fatal("an interrupted run returned no error")
	}
	f.cancel(a.JobID)
	sum, err := f.ex.ReconcileOrphans(bg, f.envFor(), f.due(), 10)
	if err != nil || sum.Resolved != 1 {
		t.Fatalf("summary = %+v %v", sum, err)
	}
	got := f.approvalOf(a.ID)
	so, _ := store.DecodeOutcome(got.Result)
	if got.State != store.ApprovalUnknown || so.Result == nil || len(so.Result.Items) != 6 || so.Result.Items[0].Status != tools.ItemDone {
		t.Fatalf("approval = %s %s", got.State, got.Result)
	}
}

// A job that ended only just now may still have its worker inside a long
// call: its records wait until the job ended EndedSettle ago.
func TestAnOrphanWaitsUntilItsJobEndedLongEnough(t *testing.T) {
	f := newFixture(t)
	_, a := crashedAndEnded(t, f, f.probes["probe.write"])
	f.clk.Advance(f.ex.cfg.RetrySettle + time.Second) // the record is old enough, the job end is not
	sum, err := f.ex.ReconcileOrphans(bg, f.envFor(), f.clk.Now(), 10)
	if err != nil || sum.Resolved != 0 || f.approvalOf(a.ID).State != store.ApprovalExecuting {
		t.Fatalf("summary = %+v %v", sum, err)
	}
	sum, err = f.ex.ReconcileOrphans(bg, f.envFor(), f.due(), 10)
	if err != nil || sum.Resolved != 1 {
		t.Fatalf("after the settle window: %+v %v", sum, err)
	}
}

// A check that never fits the caller's deadline settles unknown once the
// record is past the give-up age, so one large orphan cannot hold the task.
func TestACheckPastItsDeadlineAfterTheGiveUpAgeSettlesUnknown(t *testing.T) {
	f := newFixture(t)
	p := f.probes["probe.write"]
	var ctx context.Context
	p.recon = func(tools.ExecInfo) (tools.Reconciled, error) {
		<-ctx.Done()
		return tools.Reconciled{}, fmt.Errorf("stat: %w", ctx.Err())
	}
	_, a := crashedAndEnded(t, f, p)
	f.clk.Advance(25 * time.Hour)
	// the deadline starts after the setup, so a slow setup cannot use it up
	ctx, cancel := context.WithTimeout(bg, 50*time.Millisecond)
	defer cancel()
	_, _ = f.ex.ReconcileOrphans(ctx, f.envFor(), f.due(), 10)
	got := f.approvalOf(a.ID)
	so, _ := store.DecodeOutcome(got.Result)
	if got.State != store.ApprovalUnknown || so.Reason != reasonGaveUp {
		t.Fatalf("approval = %s %s", got.State, got.Result)
	}
}

// A Retry verdict whose records only show skipped (a changed source) and
// not-run items means nothing ran: the orphan is "not run".
func TestAnOrphanWhoseRecordsOnlySkippedIsNotRun(t *testing.T) {
	f := newFixture(t)
	p := f.probes["probe.write"]
	p.recon = func(tools.ExecInfo) (tools.Reconciled, error) {
		return tools.Reconciled{State: tools.ReconRetry, Result: tools.Result{Items: []tools.ItemRecord{
			{ID: "1", Status: tools.ItemSkipped}, {ID: "2", Status: tools.ItemUnknown}}}}, nil
	}
	_, a := crashedAndEnded(t, f, p)
	if sum, err := f.ex.ReconcileOrphans(bg, f.envFor(), f.due(), 10); err != nil || sum.Resolved != 1 {
		t.Fatalf("summary = %+v %v", sum, err)
	}
	got := f.approvalOf(a.ID)
	so, _ := store.DecodeOutcome(got.Result)
	if got.State != store.ApprovalFailed || so.Reason != notRetried || so.Result == nil || len(so.Result.Items) != 2 {
		t.Fatalf("approval = %s %s", got.State, got.Result)
	}
}

// A call stopped between its items (kill switch, pause, the job ended) has
// a known outcome: what ran is recorded, the rest did not run.
func TestAStoppedCallIsDoneWithItsRecords(t *testing.T) {
	f := newFixture(t)
	p := f.probes["probe.write"]
	p.run = func(tools.ExecInfo) (tools.Result, error) {
		return tools.Result{Summary: "1 of 2 done", Items: []tools.ItemRecord{
			{ID: "1", Status: tools.ItemDone}, {ID: "2", Status: tools.ItemSkipped}}}, fmt.Errorf("item 2: %w", tools.ErrStopped)
	}
	c, a := approvedWrite(t, f, p)
	out, err := f.ex.Run(bg, c, f.env, a.ID)
	if err != nil || out.State != OutcomeDone || out.Reason != reasonStopped || len(out.Result.Items) != 2 {
		t.Fatalf("run = %+v %v", out, err)
	}
	if p.execs.Load() != 1 || f.approvalOf(a.ID).State != store.ApprovalExecuted {
		t.Fatalf("execs %d, approval %s", p.execs.Load(), f.approvalOf(a.ID).State)
	}
	if ev := f.lastAudit(audit.KindActionExecuted); !strings.Contains(ev.Detail, reasonStopped) {
		t.Fatalf("executed event detail = %q", ev.Detail)
	}
}

// A pause between items suspends the call: the record stays started and
// marked under the lease, the approval stays executing, and the next Run
// resumes it at once (even within RetrySettle) with the records of the
// work done before the pause (Prior).
func TestAPausedCallIsSuspendedAndResumedAtOnce(t *testing.T) {
	f := newFixture(t)
	p := f.probes["probe.write"]
	p.run = func(info tools.ExecInfo) (tools.Result, error) {
		if len(info.Prior) == 0 {
			return tools.Result{Items: []tools.ItemRecord{{ID: "1", Status: tools.ItemDone, ETagAfter: "own"}, {ID: "2", Status: tools.ItemSkipped}}},
				errors.Join(tools.ErrStopped, tools.ErrPause)
		}
		return tools.Result{Summary: "2 of 2", Items: []tools.ItemRecord{{ID: "1", Status: tools.ItemDone, Observed: true}, {ID: "2", Status: tools.ItemDone}}}, nil
	}
	c, a := approvedWrite(t, f, p)
	if _, err := f.ex.Run(bg, c, f.env, a.ID); !errors.Is(err, ErrSuspended) {
		t.Fatalf("run = %v, want suspended", err)
	}
	if got := f.approvalOf(a.ID); got.State != store.ApprovalExecuting {
		t.Fatalf("approval = %s", got.State)
	}
	rec, err := f.idem(a.IdemKey)
	if err != nil || rec.State != store.IdemStarted || !rec.Suspended || !strings.Contains(string(rec.Result), `"own"`) {
		t.Fatalf("record = %+v %v", rec, err)
	}
	out, err := f.ex.Run(bg, c, f.env, a.ID)
	// nothing of the suspended attempt is in flight: the items without a
	// record of their own run under the first-attempt rules (Resume false)
	if err != nil || out.State != OutcomeDone || p.execs.Load() != 2 || p.lastInfo().Resume {
		t.Fatalf("resume = %+v %v, execs %d", out, err, p.execs.Load())
	}
	if out.Result.Summary != tools.ItemsSummary(out.Result.Items) {
		t.Fatalf("summary %q is not recomputed from the merged records", out.Result.Summary)
	}
	if it := out.Result.Items[0]; it.Observed || it.ETagAfter != "own" {
		t.Fatalf("the work before the pause lost its record: %+v", it)
	}
	if prior := p.lastInfo().Prior; len(prior) != 2 || prior[0].ETagAfter != "own" {
		t.Fatalf("the resume did not get the suspension's records: %+v", prior)
	}
}

// A suspended call whose resume crashes is an ordinary unfinished record
// again: the next Run reconciles it instead of running it at once.
func TestACrashedResumeIsReconciledNotResumedBlindly(t *testing.T) {
	f := newFixture(t)
	p := f.probes["probe.write"]
	p.run = func(tools.ExecInfo) (tools.Result, error) {
		return tools.Result{Items: []tools.ItemRecord{{ID: "1", Status: tools.ItemDone}}}, errors.Join(tools.ErrStopped, tools.ErrPause)
	}
	recons := 0
	p.recon = func(tools.ExecInfo) (tools.Reconciled, error) {
		recons++
		return tools.Reconciled{State: tools.ReconUnknown, Result: tools.Result{Items: []tools.ItemRecord{{ID: "1", Status: tools.ItemDone, Observed: true}}}}, nil
	}
	c, a := approvedWrite(t, f, p)
	if _, err := f.ex.Run(bg, c, f.env, a.ID); !errors.Is(err, ErrSuspended) {
		t.Fatalf("run = %v", err)
	}
	f.crashAt("afterExecute")
	if _, err := f.ex.Run(bg, c, f.env, a.ID); !errors.Is(err, errCrash) {
		t.Fatalf("resume = %v", err)
	}
	f.ex.hook = nil
	out, err := f.ex.Run(bg, c, f.env, a.ID)
	if err != nil || out.State != OutcomeUnknown || recons != 1 || p.execs.Load() != 2 {
		t.Fatalf("after the crash = %+v %v, reconciles %d, execs %d", out, err, recons, p.execs.Load())
	}
	if it := out.Result.Items[0]; it.Observed {
		t.Fatalf("the record of the work before the pause was lost: %+v", it)
	}
}

// The attempt's own done records survive the reconcile that follows a
// failure (only observed by the check).
func TestTheAttemptsOwnDoneRecordsSurviveItsReconcile(t *testing.T) {
	f := newFixture(t)
	p := f.probes["probe.write"]
	p.run = func(tools.ExecInfo) (tools.Result, error) {
		return tools.Result{Items: []tools.ItemRecord{{ID: "1", Status: tools.ItemDone, ETagAfter: "own"}, {ID: "2", Status: tools.ItemUnknown}}},
			errors.New("timeout")
	}
	p.recon = func(tools.ExecInfo) (tools.Reconciled, error) {
		return tools.Reconciled{State: tools.ReconUnknown, Result: tools.Result{Items: []tools.ItemRecord{
			{ID: "1", Status: tools.ItemDone, Observed: true}, {ID: "2", Status: tools.ItemUnknown}}}}, nil
	}
	c, a := approvedWrite(t, f, p)
	out, err := f.ex.Run(bg, c, f.env, a.ID)
	if err != nil || out.State != OutcomeUnknown || len(out.Result.Items) != 2 || out.Result.Items[0].Observed || out.Result.Items[0].ETagAfter != "own" {
		t.Fatalf("run = %+v %v", out, err)
	}
}

// The note on the items left out also reaches the reason (the audit detail
// and the step) of an outcome that is not done.
func TestTheLeftOutNoteReachesTheReasonOfAnOutcomeThatIsNotDone(t *testing.T) {
	f := newFixture(t)
	_, a := tidy(f)
	got, err := f.gate.Decide(bg, userID, userID, []DecisionItem{partial(a, "1", "2")})
	if err != nil {
		t.Fatal(err)
	}
	tool, _ := f.reg.Get("files.reorganize")
	j := job{tool: tool, approval: &got[0]}
	for _, o := range []Outcome{
		{State: OutcomeFailed, Reason: "refused"},
		{State: OutcomeUnknown, Reason: "verify", Result: tools.Result{Summary: "s", Items: []tools.ItemRecord{{ID: "1"}}}},
	} {
		out := leftOut(o, j)
		if !strings.Contains(out.Reason, "items 3,4,5,6 were left out") || !strings.Contains(out.detail(), "left out") {
			t.Fatalf("%s: %+v", o.State, out)
		}
	}
}

// A partial decision on a pending approval that has expired is 410, like a
// plain one, before the selection is looked at.
func TestAPartialDecisionOnAnExpiredApprovalIsExpired(t *testing.T) {
	f := newFixture(t)
	_, a := tidy(f)
	f.clk.Advance(f.gate.cfg.ApprovalTTL + time.Second)
	if _, err := f.gate.Decide(bg, userID, userID, []DecisionItem{partial(a, "1", "99")}); !errors.Is(err, store.ErrExpired) {
		t.Fatalf("err = %v", err)
	}
}

// pausing is a probe run that stops for a pause with item 1 done by it.
func pausing(info tools.ExecInfo) (tools.Result, error) {
	return tools.Result{Items: []tools.ItemRecord{{ID: "1", Status: tools.ItemDone, ETagAfter: "own"},
		{ID: "2", Status: tools.ItemSkipped, Reason: tools.ReasonItemStopped}}}, errors.Join(tools.ErrStopped, tools.ErrPause)
}

// A suspended call whose job ends while it waits (cancelled while queued)
// is an orphan: nothing of it is in flight, so after EndedSettle it is
// settled as stopped (done) with the suspension's records, never
// reconciled into unknown.
func TestASuspendedCallOfAnEndedJobIsSettledWithItsRecords(t *testing.T) {
	f := newFixture(t)
	p := f.probes["probe.write"]
	p.run = pausing
	recons := 0
	p.recon = func(tools.ExecInfo) (tools.Reconciled, error) {
		recons++
		return tools.Reconciled{State: tools.ReconRetry, Result: tools.Result{Items: []tools.ItemRecord{
			{ID: "1", Status: tools.ItemDone, Observed: true}, {ID: "2", Status: tools.ItemUnknown}}}}, nil
	}
	c, a := approvedWrite(t, f, p)
	if _, err := f.ex.Run(bg, c, f.env, a.ID); !errors.Is(err, ErrSuspended) {
		t.Fatalf("run = %v", err)
	}
	f.cancel(c.Job.ID)
	f.clk.Advance(f.ex.cfg.RetrySettle + time.Second)
	if sum, err := f.ex.ReconcileOrphans(bg, f.envFor(), f.clk.Now(), 10); err != nil || sum.Resolved != 0 {
		t.Fatalf("within EndedSettle: %+v %v", sum, err)
	}
	if sum, err := f.ex.ReconcileOrphans(bg, f.envFor(), f.due(), 10); err != nil || sum.Resolved != 1 {
		t.Fatalf("after EndedSettle: %+v %v", sum, err)
	}
	got := f.approvalOf(a.ID)
	so, _ := store.DecodeOutcome(got.Result)
	if got.State != store.ApprovalExecuted || !so.Stopped || so.Result == nil || len(so.Result.Items) != 2 ||
		so.Result.Items[0].Observed || so.Result.Items[0].ETagAfter != "own" || so.Result.Items[1].Reason != tools.ReasonItemStopped {
		t.Fatalf("approval = %s %s", got.State, got.Result)
	}
	if recons != 0 {
		t.Fatalf("a suspended orphan was reconciled %d times", recons)
	}
}

// Whatever an orphan settles to, the records of its suspension stay: here
// a resumed call crashed (an ordinary started record again) and the user
// has no usable credentials any more.
func TestAnOrphanWithoutCredentialsKeepsTheSuspensionsRecords(t *testing.T) {
	f := newFixture(t)
	p := f.probes["probe.write"]
	p.run = pausing
	c, a := approvedWrite(t, f, p)
	if _, err := f.ex.Run(bg, c, f.env, a.ID); !errors.Is(err, ErrSuspended) {
		t.Fatalf("run = %v", err)
	}
	f.crashAt("afterExecute")
	if _, err := f.ex.Run(bg, c, f.env, a.ID); !errors.Is(err, errCrash) {
		t.Fatalf("resume = %v", err)
	}
	f.ex.hook = nil
	f.cancel(c.Job.ID)
	if sum, err := f.ex.ReconcileOrphans(bg, f.envBy(map[string]error{userID: auth.ErrCredentialInvalid}), f.due(), 10); err != nil || sum.Resolved != 1 {
		t.Fatalf("summary = %+v %v", sum, err)
	}
	got := f.approvalOf(a.ID)
	so, _ := store.DecodeOutcome(got.Result)
	if got.State != store.ApprovalUnknown || so.Reason != reasonNoCredentials || so.Result == nil || len(so.Result.Items) != 2 {
		t.Fatalf("approval = %s %s", got.State, got.Result)
	}
}

// A failed reconcile verdict keeps the item records too.
func TestAFailedReconcileVerdictKeepsTheRecords(t *testing.T) {
	f := newFixture(t)
	p := f.probes["probe.write"]
	p.run = func(tools.ExecInfo) (tools.Result, error) {
		return tools.Result{Items: []tools.ItemRecord{{ID: "1", Status: tools.ItemFailed}}}, errors.New("timeout")
	}
	p.recon = func(tools.ExecInfo) (tools.Reconciled, error) {
		return tools.Reconciled{State: tools.ReconFailed, Reason: "taken", Result: tools.Result{Items: []tools.ItemRecord{{ID: "1", Status: tools.ItemFailed}}}}, nil
	}
	c, a := approvedWrite(t, f, p)
	out, err := f.ex.Run(bg, c, f.env, a.ID)
	if err != nil || out.State != OutcomeFailed || len(out.Result.Items) != 1 {
		t.Fatalf("run = %+v %v", out, err)
	}
}

// A suspension older than SuspendMaxAge is not resumed: it is settled as
// stopped (done, "stopped") with its records.
func TestAnOldSuspensionIsSettledAsStopped(t *testing.T) {
	f := newFixture(t)
	p := f.probes["probe.write"]
	p.run = pausing
	c, a := approvedWrite(t, f, p)
	if _, err := f.ex.Run(bg, c, f.env, a.ID); !errors.Is(err, ErrSuspended) {
		t.Fatalf("run = %v", err)
	}
	f.clk.Advance(f.ex.cfg.SuspendMaxAge + time.Hour)
	out, err := f.ex.Run(bg, c, f.env, a.ID)
	if err != nil || out.State != OutcomeDone || !out.Stopped || out.Reason != reasonStopped || p.execs.Load() != 1 {
		t.Fatalf("run = %+v %v, execs %d", out, err, p.execs.Load())
	}
	got := f.approvalOf(a.ID)
	so, _ := store.DecodeOutcome(got.Result)
	if got.State != store.ApprovalExecuted || !so.Stopped || so.Result == nil || so.Result.Items[1].Reason != tools.ReasonItemStopped ||
		!strings.Contains(so.Result.Summary, "1 of 2 items done") {
		t.Fatalf("approval = %s %s", got.State, got.Result)
	}
}

// A started record a reclaim finds (its worker lost the job, here before
// it could even mark the suspension) is held back for ReclaimSettle, so
// the previous worker has certainly stopped, and then reconciled, not
// resumed.
func TestAReclaimedRecordIsHeldBackThenReconciled(t *testing.T) {
	f := newFixture(t)
	ex, err := NewExecutor(f.st, f.reg, Config{Now: f.clk.Now, ReclaimSettle: 47 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	p := f.probes["probe.write"]
	p.multi = true // a call of many requests is always held back
	var c2 store.Claim
	p.run = func(info tools.ExecInfo) (tools.Result, error) {
		// the lease runs out during the call and another claim takes the job
		f.clk.Advance(3 * time.Minute)
		if err := f.st.InTx(bg, func(tx store.Tx) error {
			_, err := tx.ReapExpired(5, func(int) time.Duration { return 0 })
			return err
		}); err != nil {
			t.Error(err)
		}
		c2 = f.reclaim()
		return pausing(info)
	}
	c, a := approvedWrite(t, f, p)
	if _, err := ex.Run(bg, c, f.env, a.ID); err == nil || errors.Is(err, ErrSuspended) {
		t.Fatalf("a suspension without the lease = %v", err)
	}
	if rec, _ := f.idem(a.IdemKey); rec.State != store.IdemStarted || rec.Suspended {
		t.Fatalf("record = %+v", rec)
	}
	if got := f.approvalOf(a.ID); got.State != store.ApprovalExecuting {
		t.Fatalf("approval = %s", got.State)
	}
	recons := 0
	p.run = func(tools.ExecInfo) (tools.Result, error) { return tools.Result{Summary: "ok"}, nil }
	p.recon = func(tools.ExecInfo) (tools.Reconciled, error) {
		recons++
		return tools.Reconciled{State: tools.ReconRetry}, nil
	}
	var d *DeferredError
	if _, err := ex.Run(bg, c2, f.env, a.ID); !errors.As(err, &d) || !errors.Is(err, ErrDeferred) || d.Delay != 47*time.Second {
		t.Fatalf("first sight = %v", err)
	}
	f.clk.Advance(20 * time.Second)
	if _, err := ex.Run(bg, c2, f.env, a.ID); !errors.As(err, &d) || d.Delay != 27*time.Second || recons != 0 {
		t.Fatalf("within the window = %v, reconciles %d", err, recons)
	}
	f.clk.Advance(27 * time.Second)
	out, err := ex.Run(bg, c2, f.env, a.ID)
	if err != nil || recons != 1 || out.State != OutcomeDone || p.execs.Load() != 2 || !p.lastInfo().Resume {
		t.Fatalf("after the window = %+v %v, reconciles %d, execs %d", out, err, recons, p.execs.Load())
	}
}

// bigTidy requests a reorganization of n items: a new folder and n-1 moves.
func bigTidy(f *fixture, n int) (store.Claim, store.Approval) {
	f.t.Helper()
	var b strings.Builder
	b.WriteString(`{"base":"/D","items":[{"id":"1","op":"mkdir","path":"/D/New"}`)
	for i := 2; i <= n; i++ {
		f.fake.PutFile(drive, fmt.Sprintf("/D/f%d.txt", i), []byte("x"))
		fmt.Fprintf(&b, `,{"id":"%d","op":"move","from":"/D/f%d.txt","to":"/D/New/f%d.txt"}`, i, i, i)
	}
	b.WriteString(`]}`)
	_, as := f.requested(call("c1", "files.reorganize", b.String()))
	return f.approve(as[0]), as[0]
}

// A context that ends between items (a shutdown drain) leaves nothing in
// flight: the call is suspended with its records under the lease, and the
// next claim resumes it with them, so the items done before stay
// performed (not observed).
func TestAContextEndBetweenItemsSuspendsTheCall(t *testing.T) {
	f := newFixture(t)
	c, a := bigTidy(f, 500)
	ctx, cancel := context.WithCancel(bg)
	defer cancel()
	checks := 0
	env := f.env
	env.Stopped = func(context.Context) error {
		if checks++; checks == 300 {
			cancel() // SIGTERM while item 300 starts
		}
		return nil
	}
	if _, err := f.ex.Run(ctx, c, env, a.ID); !errors.Is(err, ErrSuspended) {
		t.Fatalf("run = %v, want suspended", err)
	}
	rec, err := f.idem(a.IdemKey)
	if err != nil || rec.State != store.IdemStarted || !rec.Suspended || f.approvalOf(a.ID).State != store.ApprovalExecuting {
		t.Fatalf("record = %+v %v", rec, err)
	}
	out, err := f.ex.Run(bg, c, f.env, a.ID)
	if err != nil || out.State != OutcomeDone || out.Stopped || len(out.Result.Items) != 500 {
		t.Fatalf("resume = %+v %v", out.State, err)
	}
	for i, it := range out.Result.Items {
		if it.Status != tools.ItemDone || it.Observed {
			t.Fatalf("item %d = %+v", i+1, it)
		}
	}
	if out.Result.Summary != tools.ItemsSummary(out.Result.Items) {
		t.Fatalf("summary = %q", out.Result.Summary)
	}
}

// A lease lost mid-batch (another worker claimed the job) stops the call
// before its next changing request; the record stays an ordinary started
// one for the new holder, who reconciles it.
func TestALeaseLostMidBatchSendsNothingMore(t *testing.T) {
	f := newFixture(t)
	c, a := bigTidy(f, 10)
	guards := 0
	env := f.env
	env.Guard = func(context.Context) error {
		if guards++; guards == 4 {
			f.restart() // the reaper and another worker took the job
			return tools.ErrLeaseLost
		}
		return nil
	}
	f.fake.ResetRequests()
	if _, err := f.ex.Run(bg, c, env, a.ID); !errors.Is(err, store.ErrFenceLost) {
		t.Fatalf("run = %v, want a lost lease", err)
	}
	if w := f.writes(); len(w) != 3 {
		t.Fatalf("writes = %v", w)
	}
	rec, err := f.idem(a.IdemKey)
	if err != nil || rec.State != store.IdemStarted || rec.Suspended {
		t.Fatalf("record = %+v %v", rec, err)
	}
}

// An item this call did that a later check did not find so ("please verify
// it") makes the outcome uncertain: the call settles unknown with its
// records, listed as needing verification and acknowledgeable.
func TestAContradictedItemMakesTheOutcomeUnknown(t *testing.T) {
	f := newFixture(t)
	p := f.probes["probe.write"]
	p.run = func(info tools.ExecInfo) (tools.Result, error) {
		if len(info.Prior) == 0 {
			return pausing(info)
		}
		return tools.Result{Items: []tools.ItemRecord{{ID: "1", Status: tools.ItemUnknown}, {ID: "2", Status: tools.ItemDone}}}, nil
	}
	c, a := approvedWrite(t, f, p)
	if _, err := f.ex.Run(bg, c, f.env, a.ID); !errors.Is(err, ErrSuspended) {
		t.Fatalf("run = %v", err)
	}
	out, err := f.ex.Run(bg, c, f.env, a.ID)
	if err != nil || out.State != OutcomeUnknown || len(out.Result.Items) != 2 || out.Result.Items[0].Status != tools.ItemDone {
		t.Fatalf("run = %+v %v", out, err)
	}
	got := f.approvalOf(a.ID)
	if got.State != store.ApprovalUnknown || !got.NeedsVerification() {
		t.Fatalf("approval = %s %s", got.State, got.Result)
	}
	if _, err := f.gate.Acknowledge(bg, userID, a.ID, userID); err != nil {
		t.Fatalf("acknowledge = %v", err)
	}
}

// A suspended partial approval whose job ended is settled as stopped with
// the note on the items the user left out.
func TestASuspendedPartialOrphanKeepsTheLeftOutNote(t *testing.T) {
	f := newFixture(t)
	_, a := tidy(f)
	if _, err := f.gate.Decide(bg, userID, userID, []DecisionItem{partial(a, "1", "2", "4")}); err != nil {
		t.Fatal(err)
	}
	c := f.reclaim()
	checks := 0
	env := f.env
	env.Stopped = func(context.Context) error {
		if checks++; checks == 2 {
			return tools.ErrPause
		}
		return nil
	}
	if _, err := f.ex.Run(bg, c, env, a.ID); !errors.Is(err, ErrSuspended) {
		t.Fatalf("run = %v", err)
	}
	f.cancel(a.JobID)
	if sum, err := f.ex.ReconcileOrphans(bg, f.envFor(), f.due(), 10); err != nil || sum.Resolved != 1 {
		t.Fatalf("summary = %+v %v", sum, err)
	}
	got := f.approvalOf(a.ID)
	so, _ := store.DecodeOutcome(got.Result)
	if got.State != store.ApprovalExecuted || !so.Stopped || so.Result == nil || !strings.Contains(so.Result.Summary, "were left out and not run") {
		t.Fatalf("approval = %s %s", got.State, got.Result)
	}
}

// takeoverAfter lets the claim's lease (2 minutes) run out d after now and
// claims the job again, as another worker.
func (f *fixture) takeoverAfter(d time.Duration) store.Claim {
	f.t.Helper()
	f.clk.Advance(d)
	if err := f.st.InTx(bg, func(tx store.Tx) error {
		_, err := tx.ReapExpired(5, func(int) time.Duration { return 0 })
		return err
	}); err != nil {
		f.t.Fatal(err)
	}
	return f.reclaim()
}

// A single-request call (here a probe write) left started by a worker that
// lost the job is held back only while its record is younger than
// ReclaimSettle (for the remainder); an older one is reconciled at once,
// without a requeue.
func TestASingleRequestRecordIsHeldBackOnlyWhileYoung(t *testing.T) {
	for name, tc := range map[string]struct {
		before, after time.Duration // clock moves before the call and after it
		wantDelay     time.Duration // 0: reconciled at once
	}{
		"young": {before: 110 * time.Second, after: 15 * time.Second, wantDelay: 30 * time.Second},
		"old":   {before: 0, after: 3 * time.Minute},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			ex, err := NewExecutor(f.st, f.reg, Config{Now: f.clk.Now, ReclaimSettle: 45 * time.Second})
			if err != nil {
				t.Fatal(err)
			}
			p := f.probes["probe.write"]
			c, a := approvedWrite(t, f, p)
			f.clk.Advance(tc.before)
			ex.hook = func(s string) error {
				if s == "afterExecute" {
					return errCrash
				}
				return nil
			}
			if _, err := ex.Run(bg, c, f.env, a.ID); !errors.Is(err, errCrash) {
				t.Fatalf("run = %v", err)
			}
			ex.hook = nil
			c2 := f.takeoverAfter(tc.after)
			p.recon = func(tools.ExecInfo) (tools.Reconciled, error) {
				return tools.Reconciled{State: tools.ReconDone, Result: tools.Result{Summary: "found"}}, nil
			}
			out, err := ex.Run(bg, c2, f.env, a.ID)
			var d *DeferredError
			switch {
			case tc.wantDelay > 0 && (!errors.As(err, &d) || d.Delay != tc.wantDelay):
				t.Fatalf("young record = %+v %v, want held back %v", out, err, tc.wantDelay)
			case tc.wantDelay == 0 && (err != nil || out.State != OutcomeDone || !out.Reconciled):
				t.Fatalf("old record = %+v %v, want reconciled at once", out, err)
			}
			if tc.wantDelay > 0 {
				f.clk.Advance(tc.wantDelay)
				if out, err := ex.Run(bg, c2, f.env, a.ID); err != nil || out.State != OutcomeDone || !out.Reconciled {
					t.Fatalf("after the hold = %+v %v", out, err)
				}
			}
		})
	}
}

// A suspension past SuspendMaxAge is not resumed: begin leaves the mark, so
// a crash between transactions A and B still finds a suspended record, and
// the next run settles it as stopped without running anything.
func TestAnOldSuspensionStaysSuspendedUntilItIsSettled(t *testing.T) {
	f := newFixture(t)
	p := f.probes["probe.write"]
	p.run = pausing
	c, a := approvedWrite(t, f, p)
	if _, err := f.ex.Run(bg, c, f.env, a.ID); !errors.Is(err, ErrSuspended) {
		t.Fatalf("run = %v", err)
	}
	f.clk.Advance(f.ex.cfg.SuspendMaxAge + time.Hour)
	f.crashAt("afterA")
	if _, err := f.ex.Run(bg, c, f.env, a.ID); !errors.Is(err, errCrash) {
		t.Fatalf("run = %v", err)
	}
	if rec, _ := f.idem(a.IdemKey); rec.State != store.IdemStarted || !rec.Suspended {
		t.Fatalf("record = %+v, want still suspended", rec)
	}
	f.ex.hook = nil
	out, err := f.ex.Run(bg, c, f.env, a.ID)
	if err != nil || out.State != OutcomeDone || !out.Stopped || p.execs.Load() != 1 {
		t.Fatalf("run = %+v %v, execs %d", out, err, p.execs.Load())
	}
}

// A resumed suspension that crashed is reconciled; when the verdict is
// Retry, the retry still gets the suspension's records (Prior), so items
// with a definite record never run again.
func TestTheRetryOfACrashedResumeKeepsThePrior(t *testing.T) {
	f := newFixture(t)
	p := f.probes["probe.write"]
	p.run = pausing
	p.recon = func(tools.ExecInfo) (tools.Reconciled, error) { return tools.Reconciled{State: tools.ReconRetry}, nil }
	c, a := approvedWrite(t, f, p)
	if _, err := f.ex.Run(bg, c, f.env, a.ID); !errors.Is(err, ErrSuspended) {
		t.Fatalf("run = %v", err)
	}
	f.crashAt("afterExecute")
	if _, err := f.ex.Run(bg, c, f.env, a.ID); !errors.Is(err, errCrash) {
		t.Fatalf("resume = %v", err)
	}
	f.ex.hook = nil
	f.clk.Advance(f.ex.cfg.RetrySettle + time.Second)
	p.run = func(info tools.ExecInfo) (tools.Result, error) {
		return tools.Result{Items: []tools.ItemRecord{{ID: "1", Status: tools.ItemDone, ETagAfter: "own"}, {ID: "2", Status: tools.ItemDone}}}, nil
	}
	out, err := f.ex.Run(bg, c, f.env, a.ID)
	if err != nil || out.State != OutcomeDone || p.execs.Load() != 3 {
		t.Fatalf("retry = %+v %v, execs %d", out, err, p.execs.Load())
	}
	if info := p.lastInfo(); !info.Resume || len(info.Prior) != 2 || info.Prior[0].ETagAfter != "own" {
		t.Fatalf("the retry did not get the suspension's records: %+v", info)
	}
}

// A context that ends while a MOVE is in flight (its response lost) is not
// a clean stop: the call is not suspended, its record stays started and
// its approval executing, and the next claim holds it back and reconciles.
func TestAContextEndDuringAChangingRequestIsNeverASuspension(t *testing.T) {
	f := newFixture(t)
	c, a := bigTidy(f, 5)
	ex, err := NewExecutor(f.st, f.reg, Config{Now: f.clk.Now, ReclaimSettle: 45 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	lost := f.fake.LoseResponse("MOVE", davRoot+"/D/f3.txt", 1)
	ctx, cancel := context.WithCancel(bg)
	defer cancel()
	go func() { <-lost; cancel() }()
	if _, err := ex.Run(ctx, c, f.env, a.ID); err == nil || errors.Is(err, ErrSuspended) {
		t.Fatalf("run = %v, want interrupted, not suspended", err)
	}
	if rec, _ := f.idem(a.IdemKey); rec.State != store.IdemStarted || rec.Suspended {
		t.Fatalf("record = %+v", rec)
	}
	if got := f.approvalOf(a.ID); got.State != store.ApprovalExecuting {
		t.Fatalf("approval = %s", got.State)
	}
	c2 := f.takeoverAfter(3 * time.Minute)
	var d *DeferredError
	if _, err := ex.Run(bg, c2, f.env, a.ID); !errors.As(err, &d) || d.Delay != 45*time.Second {
		t.Fatalf("takeover = %v, want held back", err)
	}
	f.clk.Advance(45 * time.Second)
	out, err := ex.Run(bg, c2, f.env, a.ID)
	if err != nil || out.State != OutcomeDone || len(out.Result.Items) != 5 {
		t.Fatalf("after the hold = %+v %v", out, err)
	}
	if it := out.Result.Items[2]; it.Status != tools.ItemDone || !it.Observed {
		t.Fatalf("the lost MOVE = %+v, want done and observed", it)
	}
	// the items performed before the interruption keep their own record
	for _, it := range out.Result.Items[:2] {
		if it.Status != tools.ItemDone || it.Observed {
			t.Fatalf("performed item = %+v, want done, not observed", it)
		}
	}
}

// A retry that is suspended keeps the failed first attempt's own records
// in the suspension: a done item it performed is not turned into one the
// retry only observed.
func TestASuspendedRetryKeepsTheFirstAttemptsRecords(t *testing.T) {
	f := newFixture(t)
	p := f.probes["probe.write"]
	p.run = func(info tools.ExecInfo) (tools.Result, error) {
		if !info.Resume {
			return tools.Result{Items: []tools.ItemRecord{{ID: "1", Status: tools.ItemDone, ETagAfter: "own"}, {ID: "2", Status: tools.ItemUnknown}}},
				errors.New("timeout")
		}
		return tools.Result{Items: []tools.ItemRecord{{ID: "1", Status: tools.ItemDone, Observed: true}, {ID: "2", Status: tools.ItemSkipped, Reason: tools.ReasonItemStopped}}},
			errors.Join(tools.ErrStopped, tools.ErrPause)
	}
	p.recon = func(tools.ExecInfo) (tools.Reconciled, error) {
		return tools.Reconciled{State: tools.ReconRetry, Result: tools.Result{Items: []tools.ItemRecord{
			{ID: "1", Status: tools.ItemDone, Observed: true}, {ID: "2", Status: tools.ItemUnknown}}}}, nil
	}
	c, a := approvedWrite(t, f, p)
	if _, err := f.ex.Run(bg, c, f.env, a.ID); !errors.Is(err, ErrSuspended) {
		t.Fatalf("run = %v", err)
	}
	rec, _ := f.idem(a.IdemKey)
	if items := ownItems(&rec); len(items) != 2 || items[0].Observed || items[0].ETagAfter != "own" {
		t.Fatalf("suspension = %s", rec.Result)
	}
	// the suspended attempt was a retry: its resume keeps the resume rules
	p.run = func(info tools.ExecInfo) (tools.Result, error) {
		return tools.Result{Items: []tools.ItemRecord{{ID: "1", Status: tools.ItemDone, ETagAfter: "own"}, {ID: "2", Status: tools.ItemDone}}}, nil
	}
	out, err := f.ex.Run(bg, c, f.env, a.ID)
	if err != nil || out.State != OutcomeDone || !p.lastInfo().Resume || len(p.lastInfo().Prior) != 2 {
		t.Fatalf("resume = %+v %v, info %+v", out, err, p.lastInfo())
	}
}

// The real tool: the first attempt's MKCOL lands but answers 503, the
// reconcile says Retry, and the retry is suspended before it reaches the
// mkdir. The resume runs under the resume rules too, so the folder found
// is the call's (done, observed) and its dependants run.
func TestTheResumeOfASuspendedRetryFindsTheEarlierFolder(t *testing.T) {
	f := newFixture(t)
	_, a := tidy(f)
	if _, err := f.gate.Decide(bg, userID, userID, []DecisionItem{partial(a, "1", "2", "3")}); err != nil {
		t.Fatal(err)
	}
	c := f.reclaim()
	f.fake.ApplyThenFail("MKCOL", davRoot+"/D/New", http.StatusServiceUnavailable, 1)
	checks := 0
	env := f.env
	env.Stopped = func(context.Context) error {
		if checks++; checks == 2 { // the retry's first item
			return tools.ErrPause
		}
		return nil
	}
	if _, err := f.ex.Run(bg, c, env, a.ID); !errors.Is(err, ErrSuspended) {
		t.Fatalf("run = %v, want the retry suspended", err)
	}
	rec, _ := f.idem(f.approvalOf(a.ID).ExecIdemKey())
	if s, ok := decodeSuspension(&rec); !ok || !s.Resume {
		t.Fatalf("suspension = %s, want resume recorded", rec.Result)
	}
	out, err := f.ex.Run(bg, c, f.env, a.ID)
	if err != nil || out.State != OutcomeDone || len(out.Result.Items) != 3 {
		t.Fatalf("resume = %+v %v", out, err)
	}
	if it := out.Result.Items[0]; it.Status != tools.ItemDone || !it.Observed {
		t.Fatalf("mkdir = %+v, want done and observed", it)
	}
	for _, it := range out.Result.Items[1:] {
		if it.Status != tools.ItemDone || it.Observed {
			t.Fatalf("dependant = %+v, want run", it)
		}
	}
}

// A job that ends (the user cancels it) while its batch runs, noticed by
// the end of the context before any stop check sees it: the suspension
// cannot be written (the job ended), so the call is settled as stopped
// with what ran instead of staying open.
func TestABatchWhoseJobEndedBeforeItsStopCheckIsSettledAsStopped(t *testing.T) {
	f := newFixture(t)
	c, a := bigTidy(f, 6)
	ctx, cancel := context.WithCancel(bg)
	defer cancel()
	checks := 0
	env := f.env
	env.Stopped = func(context.Context) error {
		if checks++; checks == 4 {
			f.cancel(c.Job.ID) // the user cancels ...
			cancel()           // ... and the renewal ends the job's context first
		}
		return nil
	}
	out, err := f.ex.Run(ctx, c, env, a.ID)
	if err != nil || out.State != OutcomeDone || !out.Stopped {
		t.Fatalf("run = %+v %v", out, err)
	}
	got := f.approvalOf(a.ID)
	so, _ := store.DecodeOutcome(got.Result)
	if got.State != store.ApprovalExecuted || !so.Stopped || so.Result == nil || len(so.Result.Items) != 6 {
		t.Fatalf("approval = %s %s", got.State, got.Result)
	}
	for i, it := range so.Result.Items {
		want := tools.ItemDone
		if i >= 3 {
			want = tools.ItemSkipped
		}
		if it.Status != want || it.Observed {
			t.Fatalf("item %d = %+v", i+1, it)
		}
	}
	if rec, _ := f.idem(a.IdemKey); rec.State != store.IdemDone {
		t.Fatalf("record = %s", rec.State)
	}
}

// A suspension whose payload is unreadable (or has no time) is settled as
// unknown, not as "0 of 0 done", by the next run and by the orphan pass.
func TestAnUnreadableSuspensionIsSettledUnknown(t *testing.T) {
	for _, ended := range []bool{false, true} {
		t.Run(fmt.Sprintf("ended=%v", ended), func(t *testing.T) {
			f := newFixture(t)
			p := f.probes["probe.write"]
			p.run = pausing
			c, a := approvedWrite(t, f, p)
			if _, err := f.ex.Run(bg, c, f.env, a.ID); !errors.Is(err, ErrSuspended) {
				t.Fatalf("run = %v", err)
			}
			if err := f.st.InTx(bg, func(tx store.Tx) error {
				return tx.SuspendIdempotent(userID, a.IdemKey, json.RawMessage(`{"items":[]}`))
			}); err != nil {
				t.Fatal(err)
			}
			if ended {
				f.cancel(c.Job.ID)
				if sum, err := f.ex.ReconcileOrphans(bg, f.envFor(), f.due(), 10); err != nil || sum.Resolved != 1 {
					t.Fatalf("orphans = %+v %v", sum, err)
				}
			} else if out, err := f.ex.Run(bg, c, f.env, a.ID); err != nil || out.State != OutcomeUnknown {
				t.Fatalf("run = %+v %v", out, err)
			}
			if got := f.approvalOf(a.ID); got.State != store.ApprovalUnknown || p.execs.Load() != 1 {
				t.Fatalf("approval = %s %s, execs %d", got.State, got.Result, p.execs.Load())
			}
		})
	}
}

// A resumed batch that is stopped again before its first item keeps the
// suspension's done records: suspended again, and then stopped by the
// kill switch, the outcome is stopped (not unknown) with items 1-5 done
// and not contradicted.
func TestAResumeStoppedBeforeItsFirstItemKeepsTheDoneItems(t *testing.T) {
	f := newFixture(t)
	c, a := bigTidy(f, 10)
	checks := 0
	env := f.env
	env.Stopped = func(context.Context) error {
		if checks++; checks == 6 {
			return tools.ErrPause
		}
		return nil
	}
	if _, err := f.ex.Run(bg, c, env, a.ID); !errors.Is(err, ErrSuspended) {
		t.Fatalf("run = %v", err)
	}
	env.Stopped = func(context.Context) error { return tools.ErrPause }
	if _, err := f.ex.Run(bg, c, env, a.ID); !errors.Is(err, ErrSuspended) {
		t.Fatalf("second run = %v", err)
	}
	env.Stopped = func(context.Context) error { return errors.New("kill switch") }
	out, err := f.ex.Run(bg, c, env, a.ID)
	if err != nil || out.State != OutcomeDone || !out.Stopped {
		t.Fatalf("third run = %+v %v", out, err)
	}
	for i, it := range out.Result.Items {
		want := tools.ItemSkipped
		if i < 5 {
			want = tools.ItemDone
		}
		if it.Status != want || it.Observed || (i < 5 && it.Reason != "") {
			t.Fatalf("item %d = %+v", i+1, it)
		}
	}
}

// The retry after a Retry verdict gets the failed attempt's definite
// records as Prior: a mkdir it skipped because the user's own (empty)
// folder was there is not taken as the call's, and nothing is moved into
// that folder.
func TestTheRetryKeepsTheFirstAttemptsDecisions(t *testing.T) {
	f := newFixture(t)
	_, a := tidy(f)
	if _, err := f.gate.Decide(bg, userID, userID, []DecisionItem{{ApprovalID: a.ID, Decision: store.ApprovalApproved, ArgsHash: a.ArgsHash}}); err != nil {
		t.Fatal(err)
	}
	c := f.reclaim()
	// the user creates the folder after the approval
	if err := f.env.Files.Mkcol(bg, f.env.Creds, f.env.DriveID, "/D/New"); err != nil {
		t.Fatal(err)
	}
	f.fake.Fail("MOVE", davRoot+"/D/e.txt", http.StatusServiceUnavailable, 1)
	out, err := f.ex.Run(bg, c, f.env, a.ID)
	if err != nil || out.State != OutcomeDone {
		t.Fatalf("run = %+v %v", out, err)
	}
	if _, _, ok := f.fake.File(drive, "/D/a.txt"); !ok {
		t.Fatal("a file was moved into the user's own folder")
	}
	if got := out.Result.Items[0]; got.Status != tools.ItemSkipped || got.Observed {
		t.Fatalf("mkdir = %+v, want skipped (the user's folder)", got)
	}
	if got := out.Result.Items[5]; got.Status != tools.ItemDone {
		t.Fatalf("the retried move = %+v", got)
	}
}

// A contradiction the reconcile found survives the retry that follows it.
func TestAContradictionFoundByTheReconcileSurvivesTheRetry(t *testing.T) {
	f := newFixture(t)
	p := f.probes["probe.write"]
	p.run = func(info tools.ExecInfo) (tools.Result, error) {
		if !info.Resume {
			return tools.Result{Items: []tools.ItemRecord{{ID: "1", Status: tools.ItemDone, ETagAfter: "own"}, {ID: "2", Status: tools.ItemUnknown}}}, errors.New("timeout")
		}
		return tools.Result{Items: []tools.ItemRecord{{ID: "1", Status: tools.ItemDone, ETagAfter: "own"}, {ID: "2", Status: tools.ItemDone}}}, nil
	}
	p.recon = func(tools.ExecInfo) (tools.Reconciled, error) {
		return tools.Reconciled{State: tools.ReconRetry, Result: tools.Result{Items: []tools.ItemRecord{
			{ID: "1", Status: tools.ItemSkipped, Reason: "the source changed"}, {ID: "2", Status: tools.ItemUnknown, Reason: "not run yet"}}}}, nil
	}
	c, a := approvedWrite(t, f, p)
	out, err := f.ex.Run(bg, c, f.env, a.ID)
	if err != nil || out.State != OutcomeUnknown || out.Result.Items[0].Reason != tools.ReasonItemContradicted {
		t.Fatalf("run = %+v %v", out, err)
	}
	if prior := p.lastInfo().Prior; len(prior) != 2 || prior[0].Status != tools.ItemDone {
		t.Fatalf("the retry's Prior = %+v", prior)
	}
}

// retryStoppedProbe: the first attempt's item 2 fails without a definite
// answer, the reconcile says Retry, and the retry stops (stop) before it.
func retryStoppedProbe(f *fixture, stop error) *probe {
	p := f.probes["probe.write"]
	p.run = func(info tools.ExecInfo) (tools.Result, error) {
		if !info.Resume {
			return tools.Result{Items: []tools.ItemRecord{{ID: "1", Status: tools.ItemDone, ETagAfter: "own"},
				{ID: "2", Status: tools.ItemUnknown, Reason: "the outcome of this item is unknown; please verify it"}}}, errors.New("timeout")
		}
		return tools.Result{Items: []tools.ItemRecord{{ID: "1", Status: tools.ItemDone, ETagAfter: "own"},
			{ID: "2", Status: tools.ItemSkipped, Reason: tools.ReasonItemStopped}}}, errors.Join(tools.ErrStopped, stop)
	}
	p.recon = func(tools.ExecInfo) (tools.Reconciled, error) {
		return tools.Reconciled{State: tools.ReconRetry, Result: tools.Result{Items: []tools.ItemRecord{
			{ID: "1", Status: tools.ItemDone, Observed: true}, {ID: "2", Status: tools.ItemUnknown, Reason: "not run yet"}}}}, nil
	}
	return p
}

func (f *fixture) wantUncertainItem2(a store.Approval) {
	f.t.Helper()
	got := f.approvalOf(a.ID)
	so, _ := store.DecodeOutcome(got.Result)
	if got.State != store.ApprovalUnknown || !got.NeedsVerification() || so.Result == nil || len(so.Result.Items) != 2 ||
		so.Result.Items[0].Status != tools.ItemDone || so.Result.Items[1].Status != tools.ItemUnknown {
		f.t.Fatalf("approval = %s %s", got.State, got.Result)
	}
}

// A retry stopped (here by the kill switch) before an item whose earlier
// outcome is unknown does not call it "not run": the item stays unknown
// and the user is asked to verify it.
func TestAStoppedRetryLeavesItemsOfAnUnknownEarlierOutcomeUnknown(t *testing.T) {
	f := newFixture(t)
	p := retryStoppedProbe(f, errors.New("kill switch"))
	c, a := approvedWrite(t, f, p)
	out, err := f.ex.Run(bg, c, f.env, a.ID)
	if err != nil || out.State != OutcomeUnknown {
		t.Fatalf("run = %+v %v", out, err)
	}
	f.wantUncertainItem2(a)
}

// The same for a suspended retry that is settled later: too old to resume,
// or by the orphan pass after its job ended.
func TestASettledSuspendedRetryLeavesUnknownItemsUnknown(t *testing.T) {
	for _, how := range []string{"too old", "orphan"} {
		t.Run(how, func(t *testing.T) {
			f := newFixture(t)
			p := retryStoppedProbe(f, tools.ErrPause)
			c, a := approvedWrite(t, f, p)
			if _, err := f.ex.Run(bg, c, f.env, a.ID); !errors.Is(err, ErrSuspended) {
				t.Fatalf("run = %v", err)
			}
			if how == "too old" {
				f.clk.Advance(f.ex.cfg.SuspendMaxAge + time.Hour)
				if out, err := f.ex.Run(bg, c, f.env, a.ID); err != nil || out.State != OutcomeUnknown {
					t.Fatalf("settle = %+v %v", out, err)
				}
			} else {
				f.cancel(c.Job.ID)
				if sum, err := f.ex.ReconcileOrphans(bg, f.envFor(), f.due(), 10); err != nil || sum.Resolved != 1 {
					t.Fatalf("orphans = %+v %v", sum, err)
				}
			}
			f.wantUncertainItem2(a)
		})
	}
}

// A partial decision on a proposal whose stored arguments no longer parse
// is refused as tampered and audited like the runner's refusal.
func TestAPartialDecisionOnTamperedArgumentsIsAudited(t *testing.T) {
	f := newFixture(t)
	c := f.claim()
	var a store.Approval
	if err := f.st.InTx(bg, func(tx store.Tx) error {
		var err error
		a, err = tx.InsertApproval(store.Approval{UserID: userID, JobID: c.Job.ID, CallID: "c1", Tool: "files.reorganize",
			Args: json.RawMessage(`{"base":"/D","items":"x"}`), ArgsHash: "h", IdemKey: c.Job.ID + ":c1:h", Risk: store.RiskDestructive,
			ExpiresAt: f.clk.Now().Add(time.Hour)}, c.Fence)
		if err != nil {
			return err
		}
		_, err = tx.ReleaseJob(c, store.JobWaitingApproval, nil, "")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	_, err := f.gate.Decide(bg, userID, userID, []DecisionItem{{ApprovalID: a.ID, Decision: store.ApprovalApproved, ArgsHash: "h", Partial: true, Items: []string{"1"}}})
	if !errors.Is(err, ErrTampered) {
		t.Fatalf("decide = %v", err)
	}
	ev := f.lastAudit(audit.KindTampered)
	if ev.JobID != c.Job.ID || ev.Tool != "files.reorganize" || ev.Outcome != "refused" {
		t.Fatalf("tampered event = %+v", ev)
	}
	if got := f.approvalOf(a.ID); got.State != store.ApprovalPending {
		t.Fatalf("approval = %s", got.State)
	}
}

// A stale worker never settles the record of a claim that took over its
// job, also not once that job ended: worker A stalls between items, the
// reaper requeues, B claims, resumes the call, does item 2 and is paused
// (suspended with item 2 done), the user cancels the job, then A wakes.
// Whether A's stop settles as stopped or its suspension fails, A returns a
// lost lease and leaves B's suspension to the orphan pass.
func TestAStaleWorkerLeavesTheRecordOfANewerClaim(t *testing.T) {
	for name, stop := range map[string]error{
		"stopped": errors.New("stop requested"),
		"paused":  tools.ErrPause,
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			c, a := bigTidy(f, 4)
			checks := 0
			env := f.env
			env.Stopped = func(context.Context) error {
				if checks++; checks != 2 {
					return nil
				}
				// A stalls past the lease TTL: B takes the job over
				c2 := f.restart()
				f.clk.Advance(f.ex.cfg.ReclaimSettle + time.Second)
				envB := f.env
				bChecks := 0
				envB.Stopped = func(context.Context) error {
					if bChecks++; bChecks == 3 {
						return tools.ErrPause // B is paused after item 2
					}
					return nil
				}
				if _, err := f.ex.Run(bg, c2, envB, a.ID); !errors.Is(err, ErrSuspended) {
					t.Fatalf("B = %v, want suspended", err)
				}
				f.cancel(c.Job.ID)
				return stop
			}
			_, err := f.ex.Run(bg, c, env, a.ID)
			if !errors.Is(err, store.ErrFenceLost) {
				t.Fatalf("A = %v, want a lost lease", err)
			}
			got := f.approvalOf(a.ID)
			if got.State != store.ApprovalExecuting {
				t.Fatalf("approval = %s %s", got.State, got.Result)
			}
			rec, err := f.idem(got.ExecIdemKey())
			if err != nil || rec.State != store.IdemStarted || !rec.Suspended {
				t.Fatalf("record = %+v %v", rec, err)
			}
			s, ok := decodeSuspension(&rec)
			if !ok || len(s.Items) != 4 || s.Items[1].Status != tools.ItemDone || s.Items[1].Observed {
				t.Fatalf("B's suspension = %+v", s.Items)
			}
		})
	}
}

// The last-claim check is per job: a cancel that lets another of the
// user's jobs be claimed (the user's lease fence moves) still settles the
// cancelled call as stopped with its own done records, not leaving it to
// the orphan pass (which could only observe them).
func TestACancelWithAnotherJobClaimedSettlesAsStopped(t *testing.T) {
	f := newFixture(t)
	c, a := bigTidy(f, 4)
	checks := 0
	env := f.env
	env.Stopped = func(context.Context) error {
		if checks++; checks != 3 {
			return nil
		}
		f.cancel(c.Job.ID)
		if err := f.st.InTx(bg, func(tx store.Tx) error {
			_, err := tx.InsertJob(store.Job{UserID: userID, TriggerKind: "chat", Goal: "next"})
			return err
		}); err != nil {
			t.Fatal(err)
		}
		f.clk.Advance(3 * time.Minute) // the cancelled job's lease ran out
		var other store.Claim
		if err := f.st.InTx(bg, func(tx store.Tx) error {
			var ok bool
			var err error
			other, ok, err = tx.ClaimNextJob("w2", 2*time.Minute)
			if err == nil && !ok {
				t.Fatal("the other job was not claimable")
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if other.Job.ID == c.Job.ID || other.Fence <= c.Fence {
			t.Fatalf("claimed %+v", other)
		}
		return errors.New("stop requested")
	}
	out, err := f.ex.Run(bg, c, env, a.ID)
	if err != nil || out.State != OutcomeDone || !out.Stopped {
		t.Fatalf("run = %+v %v", out, err)
	}
	got := f.approvalOf(a.ID)
	if got.State != store.ApprovalExecuted {
		t.Fatalf("approval = %s %s", got.State, got.Result)
	}
	for i, it := range out.Result.Items {
		done := i < 2
		if (it.Status == tools.ItemDone) != done || it.Observed {
			t.Fatalf("item %d = %+v", i+1, it)
		}
	}
}

// The last-claim check of the unfenced record applies to every call of
// several requests, also to an outcome without item records: after a
// takeover the stale worker leaves it to the newer claim.
func TestAStaleMultiRequestCallLeavesAnItemlessOutcome(t *testing.T) {
	f := newFixture(t)
	p := f.probes["probe.write"]
	p.multi = true
	c, a := approvedWrite(t, f, p)
	p.run = func(tools.ExecInfo) (tools.Result, error) {
		f.restart() // another worker took the job over meanwhile
		return tools.Result{}, fmt.Errorf("%w: no", tools.ErrRefused)
	}
	if _, err := f.ex.Run(bg, c, f.env, a.ID); !errors.Is(err, store.ErrFenceLost) {
		t.Fatalf("run = %v, want a lost lease", err)
	}
	if got := f.approvalOf(a.ID); got.State != store.ApprovalExecuting {
		t.Fatalf("approval = %s", got.State)
	}
}

// A single-request call keeps recording its known outcome after a takeover.
func TestAStaleSingleRequestCallStillRecordsItsOutcome(t *testing.T) {
	f := newFixture(t)
	p := f.probes["probe.write"]
	c, a := approvedWrite(t, f, p)
	p.run = func(tools.ExecInfo) (tools.Result, error) {
		f.restart()
		return tools.Result{}, fmt.Errorf("%w: no", tools.ErrRefused)
	}
	if out, err := f.ex.Run(bg, c, f.env, a.ID); err != nil || out.State != OutcomeFailed {
		t.Fatalf("run = %+v %v", out, err)
	}
	if got := f.approvalOf(a.ID); got.State != store.ApprovalFailed {
		t.Fatalf("approval = %s", got.State)
	}
}

// A contradiction found by the reconcile of a resumed call's failure
// survives the executor's own merge: after a pause, the user reverts item
// 1, item 2's request fails, and the check finds item 1 undone; whether
// the verdict is Done or Retry (and the retry then does everything), the
// outcome is unknown.
func TestAContradictionAfterAResumedFailureIsKept(t *testing.T) {
	for name, verdict := range map[string]tools.ReconState{"done": tools.ReconDone, "retry": tools.ReconRetry} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			p := f.probes["probe.write"]
			p.multi = true
			runs := 0
			p.run = func(info tools.ExecInfo) (tools.Result, error) {
				switch runs++; runs {
				case 1:
					return pausing(info)
				case 2: // the resume: item 1 from Prior, item 2 times out
					return tools.Result{Items: []tools.ItemRecord{info.Prior[0], {ID: "2", Status: tools.ItemUnknown}}}, errors.New("timeout")
				}
				return tools.Result{Items: []tools.ItemRecord{info.Prior[0], {ID: "2", Status: tools.ItemDone}}}, nil
			}
			p.recon = func(tools.ExecInfo) (tools.Reconciled, error) {
				return tools.Reconciled{State: verdict, Result: tools.Result{Items: []tools.ItemRecord{
					{ID: "1", Status: tools.ItemUnknown, Reason: "found undone"},
					{ID: "2", Status: tools.ItemDone, Observed: true},
				}}}, nil
			}
			c, a := approvedWrite(t, f, p)
			if _, err := f.ex.Run(bg, c, f.env, a.ID); !errors.Is(err, ErrSuspended) {
				t.Fatalf("run = %v", err)
			}
			out, err := f.ex.Run(bg, c, f.env, a.ID)
			if err != nil || out.State != OutcomeUnknown || out.Result.Items[0].Reason != tools.ReasonItemContradicted {
				t.Fatalf("run = %+v %v", out, err)
			}
			if got := f.approvalOf(a.ID); got.State != store.ApprovalUnknown || !got.NeedsVerification() {
				t.Fatalf("approval = %s %s", got.State, got.Result)
			}
		})
	}
}

// A partial decision on an approval that is no longer decidable gets the
// state's error (decided: ErrConflict, expired: ErrExpired) before any
// check of the selection, also for a rejection naming items and for a
// tool that cannot be approved in part.
func TestAPartialDecisionChecksDecidabilityFirst(t *testing.T) {
	t.Run("decided", func(t *testing.T) {
		f := newFixture(t)
		_, a := tidy(f)
		if _, err := f.gate.Decide(bg, userID, userID, []DecisionItem{item(a, store.ApprovalRejected)}); err != nil {
			t.Fatal(err)
		}
		rejectItems := partial(a, "1")
		rejectItems.Decision = store.ApprovalRejected
		if _, err := f.gate.Decide(bg, userID, userID, []DecisionItem{rejectItems}); !errors.Is(err, store.ErrConflict) {
			t.Fatalf("decide = %v, want ErrConflict", err)
		}
	})
	t.Run("expired, not a subsetter", func(t *testing.T) {
		f := newFixture(t)
		_, as := f.requested(call("c1", "files.create_folder", `{"path":"/a"}`))
		f.clk.Advance(169 * time.Hour)
		if _, err := f.gate.Decide(bg, userID, userID, []DecisionItem{partial(as[0], "1")}); !errors.Is(err, store.ErrExpired) {
			t.Fatalf("decide = %v, want ErrExpired", err)
		}
	})
}

// A partial decision checks the stored arguments against their own hash
// and key before building the subset: valid items under a hash (or key)
// that does not match are tampered, refused and audited, never decided.
func TestAPartialDecisionOnArgumentsThatDoNotMatchTheirHashIsTampered(t *testing.T) {
	args := json.RawMessage(`{"base":"/D","items":[{"id":"1","op":"mkdir","path":"/D/New"},{"id":"2","op":"mkdir","path":"/D/Other"}]}`)
	good, err := tools.ArgsHash(args)
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct{ hash, key func(job string) string }{
		"hash": {func(string) string { return "sha256:00" }, func(job string) string { return tools.IdemKey(job, "c1", "sha256:00") }},
		"key":  {func(string) string { return good }, func(job string) string { return job + ":c1:other" }},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			c := f.claim()
			var a store.Approval
			if err := f.st.InTx(bg, func(tx store.Tx) error {
				var err error
				a, err = tx.InsertApproval(store.Approval{UserID: userID, JobID: c.Job.ID, CallID: "c1", Tool: "files.reorganize",
					Args: args, ArgsHash: tc.hash(c.Job.ID), IdemKey: tc.key(c.Job.ID), Risk: store.RiskWrite,
					ExpiresAt: f.clk.Now().Add(time.Hour)}, c.Fence)
				if err != nil {
					return err
				}
				_, err = tx.ReleaseJob(c, store.JobWaitingApproval, nil, "")
				return err
			}); err != nil {
				t.Fatal(err)
			}
			_, err := f.gate.Decide(bg, userID, userID, []DecisionItem{{ApprovalID: a.ID, Decision: store.ApprovalApproved,
				ArgsHash: a.ArgsHash, Partial: true, Items: []string{"1"}}})
			if !errors.Is(err, ErrTampered) {
				t.Fatalf("decide = %v", err)
			}
			if ev := f.lastAudit(audit.KindTampered); ev.JobID != c.Job.ID {
				t.Fatalf("tampered event = %+v", ev)
			}
			if got := f.approvalOf(a.ID); got.State != store.ApprovalPending {
				t.Fatalf("approval = %s", got.State)
			}
		})
	}
}
