package agent

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/owncloud/ocis-agent/backend/internal/approvals"
	"github.com/owncloud/ocis-agent/backend/internal/llm/llmtest"
	"github.com/owncloud/ocis-agent/backend/internal/store"
	"github.com/owncloud/ocis-agent/backend/internal/tools"
)

// A reorganization is one approval; approved in part, the runner executes
// exactly the ticked items and reports only their paths as its own writes.
func TestAPartlyApprovedReorganizationRunsOnlyTheTickedItems(t *testing.T) {
	f := newFixture(t)
	f.fake.PutFile(drive, "/D/a.txt", []byte("a"))
	f.fake.PutFile(drive, "/D/b.txt", []byte("b"))
	reorg := `{"base":"/D","items":[{"id":"1","op":"mkdir","path":"/D/New"},` +
		`{"id":"2","op":"move","from":"/D/a.txt","to":"/D/New/a.txt"},{"id":"3","op":"trash","path":"/D/b.txt"}]}`
	p := llmtest.New(llmtest.Calls(1, 1, tc("r", "files.reorganize", reorg)), llmtest.Say("tidied", 1, 1))
	f.provider = p
	f.enqueue("tidy /D")
	f.runOnce()
	as := f.approvals()
	if len(as) != 1 || as[0].Tool != "files.reorganize" || as[0].Risk != "destructive" || as[0].State != store.ApprovalPending {
		t.Fatalf("approvals = %+v", as)
	}
	if _, err := f.gate.Decide(bg, userID, "oidc-sub", []approvals.DecisionItem{{
		ApprovalID: as[0].ID, Decision: store.ApprovalApproved, ArgsHash: as[0].ArgsHash, Partial: true, Items: []string{"1", "2"},
	}}); err != nil {
		t.Fatal(err)
	}
	o := &fakeOwnWrites{}
	deps := f.deps()
	deps.OwnWrites = o
	r, err := NewRunner(deps)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Run(bg, f.claim()); err != nil {
		t.Fatal(err)
	}
	if f.job().State != store.JobSucceeded {
		t.Fatalf("job = %+v", f.job())
	}
	if _, _, ok := f.fake.File(drive, "/D/New/a.txt"); !ok {
		t.Fatal("the ticked move did not run")
	}
	if _, _, ok := f.fake.File(drive, "/D/b.txt"); !ok {
		t.Fatal("the unticked trash item ran")
	}
	if len(o.before) != 1 || !slices.Equal(o.before[0], []string{"/D/New", "/D/a.txt", "/D/New/a.txt"}) {
		t.Fatalf("own writes = %q", o.before)
	}
	if !o.multis[0] {
		t.Fatal("a reorganization not reported as a call of several requests (MaxWindow)")
	}
	tm := toolMessages(p.Requests()[1].Messages)
	if len(tm) != 1 || !strings.Contains(tm[0].Content, "the user approved 2 of 3 items; item 3 was left out and not run") {
		t.Fatalf("tool messages = %+v", tm)
	}
	got := f.approvals()[0]
	if got.State != store.ApprovalExecuted || !strings.Contains(string(got.Result), `"items"`) {
		t.Fatalf("approval = %s %s", got.State, got.Result)
	}
}

// bigReorg proposes a mkdir and four moves into it and approves it whole;
// it returns the runner's claim of the resumed job.
func bigReorg(t *testing.T, f *fixture) store.Approval {
	t.Helper()
	for _, n := range []string{"a", "b", "c", "d"} {
		f.fake.PutFile(drive, "/D/"+n+".txt", []byte(n))
	}
	reorg := `{"base":"/D","items":[{"id":"1","op":"mkdir","path":"/D/New"},` +
		`{"id":"2","op":"move","from":"/D/a.txt","to":"/D/New/a.txt"},{"id":"3","op":"move","from":"/D/b.txt","to":"/D/New/b.txt"},` +
		`{"id":"4","op":"move","from":"/D/c.txt","to":"/D/New/c.txt"},{"id":"5","op":"move","from":"/D/d.txt","to":"/D/New/d.txt"}]}`
	f.provider = llmtest.New(llmtest.Calls(1, 1, tc("r", "files.reorganize", reorg)), llmtest.Say("tidied", 1, 1))
	f.enqueue("tidy /D")
	f.runOnce()
	a := f.approvals()[0]
	if _, err := f.gate.Decide(bg, userID, "oidc-sub", []approvals.DecisionItem{{
		ApprovalID: a.ID, Decision: store.ApprovalApproved, ArgsHash: a.ArgsHash}}); err != nil {
		t.Fatal(err)
	}
	f.cfg.StopCheckEvery = -1 // check before every item
	return a
}

func itemStatuses(t *testing.T, a store.Approval) string {
	t.Helper()
	so, err := store.DecodeOutcome(a.Result)
	if err != nil || so.Result == nil {
		t.Fatalf("outcome = %s %v", a.Result, err)
	}
	var b []string
	for _, it := range so.Result.Items {
		b = append(b, it.ID+"="+it.Status)
	}
	return strings.Join(b, " ")
}

// The kill switch turned on during a long batch stops it at the next item;
// the call settles with what ran and the job is cancelled.
func TestAKillSwitchStopsALongBatchBetweenItems(t *testing.T) {
	f := newFixture(t)
	a := bigReorg(t, f)
	f.fake.After("MOVE", "/remote.php/dav/spaces/"+drive+"/D/a.txt", 1, func() {
		if err := SetKillSwitch(bg, f.st, true); err != nil {
			t.Error(err)
		}
	})
	if err := f.runner().Run(bg, f.claim()); err != nil {
		t.Fatal(err)
	}
	if j := f.job(); j.State != store.JobCancelled || j.Error != ReasonKillSwitch {
		t.Fatalf("job = %s %q", j.State, j.Error)
	}
	got := f.approvalOf(a.ID)
	if got.State != store.ApprovalExecuted || itemStatuses(t, got) != "1=done 2=done 3=skipped 4=skipped 5=skipped" {
		t.Fatalf("approval = %s %s", got.State, got.Result)
	}
	if _, _, ok := f.fake.File(drive, "/D/b.txt"); !ok {
		t.Fatal("an item ran after the kill switch")
	}
	so, _ := store.DecodeOutcome(got.Result)
	if so.Reason == "" || so.Result.Items[2].Reason != "not run: the job was stopped before this item" ||
		so.Result.Items[4].Reason != "not run: the job was stopped before this item" {
		t.Fatalf("stopped reasons = %s", got.Result)
	}
	// settled for good: once the kill switch is off again nothing claims,
	// re-runs, resumes or reconciles the batch
	if rec := f.idemOf(a.ExecIdemKey()); rec.State != store.IdemDone || rec.Suspended {
		t.Fatalf("record = %s suspended %v, want done", rec.State, rec.Suspended)
	}
	if err := SetKillSwitch(bg, f.st, false); err != nil {
		t.Fatal(err)
	}
	requests := len(f.fake.Requests())
	f.clk.Advance(time.Hour)
	if _, ok := f.tryClaim(); ok {
		t.Fatal("the cancelled job was claimed again")
	}
	if sum, err := f.ex.ReconcileOrphans(bg, func(context.Context, string) (tools.Env, error) { return tools.Env{}, errors.New("no env") },
		f.clk.Now(), 10); err != nil || sum.Resolved != 0 || len(sum.Errors) != 0 {
		t.Fatalf("orphans = %+v %v", sum, err)
	}
	if n := len(f.fake.Requests()); n != requests {
		t.Fatalf("%d more oCIS requests after the stop", n-requests)
	}
	if again := f.approvalOf(a.ID); string(again.Result) != string(got.Result) || again.State != store.ApprovalExecuted {
		t.Fatalf("approval changed: %s %s", again.State, again.Result)
	}
}

// A pause during a long batch does not consume the approval: the call is
// suspended, the job requeued, and once resumed every approved item runs
// exactly once.
func TestAPauseSuspendsALongBatchAndTheResumeRunsEveryItemOnce(t *testing.T) {
	f := newFixture(t)
	a := bigReorg(t, f)
	f.fake.After("MOVE", "/remote.php/dav/spaces/"+drive+"/D/a.txt", 1, func() {
		if err := f.st.InTx(bg, func(tx store.Tx) error { _, err := tx.PausePolicy(userID, store.PauseUser); return err }); err != nil {
			t.Error(err)
		}
	})
	o := &fakeOwnWrites{}
	deps := f.deps()
	deps.OwnWrites = o
	r, err := NewRunner(deps)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Run(bg, f.claim()); err != nil {
		t.Fatal(err)
	}
	assertRequeued(t, f, DefaultConfig().PausedDelay)
	if got := f.approvalOf(a.ID); got.State != store.ApprovalExecuting {
		t.Fatalf("approval = %s, want still executing", got.State)
	}
	if _, _, ok := f.fake.File(drive, "/D/b.txt"); !ok {
		t.Fatal("an item ran during the pause")
	}
	if err := f.st.InTx(bg, func(tx store.Tx) error { _, err := tx.ClearPause(userID, store.PauseUser); return err }); err != nil {
		t.Fatal(err)
	}
	f.clk.Advance(DefaultConfig().PausedDelay)
	if err := r.Run(bg, f.claim()); err != nil {
		t.Fatal(err)
	}
	// the resumed call is this claim's write too
	if b, a := o.counts(); b != 2 || a != 1 {
		t.Fatalf("own writes: before %d, after a done write %d", b, a)
	}
	if f.job().State != store.JobSucceeded {
		t.Fatalf("job = %+v", f.job())
	}
	got := f.approvalOf(a.ID)
	if got.State != store.ApprovalExecuted || itemStatuses(t, got) != "1=done 2=done 3=done 4=done 5=done" {
		t.Fatalf("approval = %s %s", got.State, got.Result)
	}
	so, _ := store.DecodeOutcome(got.Result)
	// the items done before the pause keep the record of this call's work
	for _, it := range so.Result.Items {
		if it.Observed {
			t.Fatalf("item %s is only observed: %s", it.ID, got.Result)
		}
	}
	moves := map[string]int{}
	for _, r := range f.fake.Requests() {
		if r.Method == "MOVE" {
			moves[r.Path]++
		}
	}
	for _, n := range []string{"a", "b", "c", "d"} {
		if moves["/remote.php/dav/spaces/"+drive+"/D/"+n+".txt"] != 1 {
			t.Fatalf("moves = %v, want each item once", moves)
		}
	}
}

// A job cancelled (here by the user) while its batch runs stops at the
// next item: the job no longer runs under the claim's lease.
func TestACancelledJobStopsItsBatch(t *testing.T) {
	f := newFixture(t)
	a := bigReorg(t, f)
	c := f.claim()
	f.fake.After("MOVE", "/remote.php/dav/spaces/"+drive+"/D/b.txt", 1, func() {
		if err := f.st.InTx(bg, func(tx store.Tx) error { return tx.CancelJob(userID, c.Job.ID) }); err != nil {
			t.Error(err)
		}
	})
	_ = f.runner().Run(bg, c) // the lease is gone: Run may report it
	got := f.approvalOf(a.ID)
	if got.State != store.ApprovalExecuted || itemStatuses(t, got) != "1=done 2=done 3=done 4=skipped 5=skipped" {
		t.Fatalf("approval = %s %s", got.State, got.Result)
	}
	if _, _, ok := f.fake.File(drive, "/D/c.txt"); !ok {
		t.Fatal("an item ran after the job was cancelled")
	}
}

// The own-writes hook is called from a defer: a panic in the call still
// ends its marks.
func TestTheOwnWritesHookEndsEvenWhenTheCallPanics(t *testing.T) {
	called, done := 0, true
	hook := func(_ context.Context, d bool) { called++; done = d }
	func() {
		defer func() { _ = recover() }()
		_, _ = withWriteHook(bg, hook, func() (approvals.Outcome, error) { panic("boom") })
	}()
	if called != 1 || done {
		t.Fatalf("hook called %d times, done %v", called, done)
	}
	if _, err := withWriteHook(bg, hook, func() (approvals.Outcome, error) {
		return approvals.Outcome{State: approvals.OutcomeDone}, nil
	}); err != nil || called != 2 || !done {
		t.Fatalf("hook called %d times, done %v", called, done)
	}
}

func (f *fixture) approvalOf(id string) store.Approval {
	f.t.Helper()
	for _, a := range f.approvals() {
		if a.ID == id {
			return a
		}
	}
	f.t.Fatalf("no approval %s", id)
	return store.Approval{}
}

func (f *fixture) idemOf(key string) store.IdemRecord {
	f.t.Helper()
	var rec store.IdemRecord
	if err := f.st.View(bg, func(tx store.Tx) error {
		var err error
		rec, err = tx.GetIdempotent(userID, key)
		return err
	}); err != nil {
		f.t.Fatal(err)
	}
	return rec
}

// A lease lost in the middle of a batch (another worker took the job over)
// is noticed right before the next changing request, unthrottled: that
// request is never sent, and the record stays started for the new holder.
func TestALeaseLostMidBatchSendsNoFurtherChange(t *testing.T) {
	f := newFixture(t)
	a := bigReorg(t, f)
	f.cfg.StopCheckEvery = time.Hour // the per-item check would not notice
	c := f.claim()
	var c2 store.Claim
	f.fake.After("MOVE", "/remote.php/dav/spaces/"+drive+"/D/a.txt", 1, func() { c2 = f.takeover() })
	if err := f.runner().Run(bg, c); !errors.Is(err, store.ErrFenceLost) {
		t.Fatalf("err = %v, want a lost lease", err)
	}
	if n := f.modifying("/D/b.txt"); n != 0 {
		t.Fatalf("%d changing requests for the next item after the lease was lost", n)
	}
	if rec := f.idemOf(a.ExecIdemKey()); rec.State != store.IdemStarted || rec.Suspended {
		t.Fatalf("record = %s suspended %v", rec.State, rec.Suspended)
	}
	if got := f.approvalOf(a.ID); got.State != store.ApprovalExecuting {
		t.Fatalf("approval = %s", got.State)
	}
	// the new holder holds the record of a call of several requests back
	// for the reclaim window, then reconciles and finishes it
	if err := f.runner().Run(bg, c2); err != nil {
		t.Fatal(err)
	}
	if j := f.job(); j.State != store.JobQueued || !j.NotBefore.Equal(f.clk.Now().Add(45*time.Second)) {
		t.Fatalf("the record was not held back: job %s, not before %v", j.State, j.NotBefore)
	}
	f.clk.Advance(45 * time.Second)
	if err := f.runner().Run(bg, f.claim()); err != nil {
		t.Fatal(err)
	}
	if got := f.approvalOf(a.ID); got.State != store.ApprovalExecuted || itemStatuses(t, got) != "1=done 2=done 3=done 4=done 5=done" {
		t.Fatalf("approval = %s %s", got.State, got.Result)
	}
	for _, n := range []string{"a", "b", "c", "d"} {
		if m := f.modifying("/D/" + n + ".txt"); m != 1 {
			t.Fatalf("%s.txt changed %d times", n, m)
		}
	}
}

// A shutdown (the run's context ends) between two items leaves nothing in
// flight: the call is suspended with its records, and the claim after the
// shutdown resumes it at once, so the items done before keep the record of
// this call's work (performed, not observed) and every item runs once.
func TestAShutdownMidBatchSuspendsTheCallWithItsRecords(t *testing.T) {
	f := newFixture(t)
	a := bigReorg(t, f)
	ctx, cancel := context.WithCancel(bg)
	defer cancel()
	// SIGTERM while item 4 checks its source (a read: nothing changing in flight)
	f.fake.After("PROPFIND", "/remote.php/dav/spaces/"+drive+"/D/c.txt", 1, cancel)
	if err := f.runner().Run(ctx, f.claim()); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want the context's end", err)
	}
	if rec := f.idemOf(a.ExecIdemKey()); rec.State != store.IdemStarted || !rec.Suspended {
		t.Fatalf("record = %s suspended %v", rec.State, rec.Suspended)
	}
	if err := f.runner().Run(bg, f.takeover()); err != nil {
		t.Fatal(err)
	}
	if f.job().State != store.JobSucceeded {
		t.Fatalf("job = %+v", f.job())
	}
	got := f.approvalOf(a.ID)
	if got.State != store.ApprovalExecuted || itemStatuses(t, got) != "1=done 2=done 3=done 4=done 5=done" {
		t.Fatalf("approval = %s %s", got.State, got.Result)
	}
	so, _ := store.DecodeOutcome(got.Result)
	for _, it := range so.Result.Items {
		if it.Observed {
			t.Fatalf("item %s is only observed: %s", it.ID, got.Result)
		}
	}
	for _, n := range []string{"a", "b", "c", "d"} {
		if m := f.modifying("/D/" + n + ".txt"); m != 1 {
			t.Fatalf("%s.txt changed %d times", n, m)
		}
	}
}

// The lease check retries a failed read once; a second failure stops the
// batch closed (nothing more is sent), suspends it and requeues the job
// after the short RequeueDelay, and the next claim resumes it.
func TestAnUnreadableLeaseSuspendsTheBatchAndRetriesSoon(t *testing.T) {
	for name, fails := range map[string]int{"one failed read": 1, "two failed reads": 2} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			a := bigReorg(t, f)
			f.fake.After("MOVE", "/remote.php/dav/spaces/"+drive+"/D/a.txt", 1, func() { f.faults.failNext("ViewAssertLease", fails) })
			if err := f.runner().Run(bg, f.claim()); err != nil {
				t.Fatal(err)
			}
			if fails == 1 {
				if got := f.approvalOf(a.ID); got.State != store.ApprovalExecuted || itemStatuses(t, got) != "1=done 2=done 3=done 4=done 5=done" {
					t.Fatalf("approval = %s %s", got.State, got.Result)
				}
				return
			}
			assertRequeued(t, f, requeueDelay(DefaultConfig().RequeueDelay, f.job().Runs)) // backed off per run
			if m := f.modifying("/D/b.txt"); m != 0 {
				t.Fatalf("b.txt changed %d times after the failed check", m)
			}
			if rec := f.idemOf(a.ExecIdemKey()); rec.State != store.IdemStarted || !rec.Suspended {
				t.Fatalf("record = %s suspended %v", rec.State, rec.Suspended)
			}
			f.clk.Advance(f.job().NotBefore.Sub(f.clk.Now()))
			if err := f.runner().Run(bg, f.claim()); err != nil {
				t.Fatal(err)
			}
			if got := f.approvalOf(a.ID); got.State != store.ApprovalExecuted || itemStatuses(t, got) != "1=done 2=done 3=done 4=done 5=done" {
				t.Fatalf("approval = %s %s", got.State, got.Result)
			}
		})
	}
}

// The first item of a batch is checked too (the stop check starts unthrottled).
func TestTheFirstItemOfABatchIsChecked(t *testing.T) {
	f := newFixture(t)
	a := bigReorg(t, f)
	f.cfg.StopCheckEvery = time.Hour
	// the kill switch flips after the runner's own checks, right before the call
	f.faults.afterCommit("BeginIdempotent", func() {
		if err := SetKillSwitch(bg, f.st, true); err != nil {
			t.Error(err)
		}
	})
	_ = f.runner().Run(bg, f.claim())
	got := f.approvalOf(a.ID)
	if got.State != store.ApprovalExecuted || itemStatuses(t, got) != "1=skipped 2=skipped 3=skipped 4=skipped 5=skipped" {
		t.Fatalf("approval = %s %s", got.State, got.Result)
	}
	if m := f.modifying("/D/New"); m != 0 {
		t.Fatal("the first item ran after the kill switch")
	}
}

// A 401 on a changing request of a batch did nothing: the call is
// suspended (not unknown), the 401 is reported to the credentials and the
// job requeued after the short RequeueDelay (a 401 from a token our own
// renewal just replaced must not stall the batch; credentials found
// invalid pause the user, so the job is not claimed meanwhile); the resume
// runs the rest once.
func TestA401MidBatchSuspendsTheCallAndIsReported(t *testing.T) {
	f := newFixture(t)
	a := bigReorg(t, f)
	f.fake.Fail("MOVE", "/remote.php/dav/spaces/"+drive+"/D/b.txt", http.StatusUnauthorized, 1)
	if err := f.runner().Run(bg, f.claim()); err != nil {
		t.Fatal(err)
	}
	assertRequeued(t, f, requeueDelay(DefaultConfig().RequeueDelay, f.job().Runs)) // backed off per run
	if n := f.creds.unauthorized.Load(); n != 1 {
		t.Fatalf("%d 401 reports", n)
	}
	if rec := f.idemOf(a.ExecIdemKey()); rec.State != store.IdemStarted || !rec.Suspended {
		t.Fatalf("record = %s suspended %v", rec.State, rec.Suspended)
	}
	f.clk.Advance(f.job().NotBefore.Sub(f.clk.Now()))
	if err := f.runner().Run(bg, f.claim()); err != nil {
		t.Fatal(err)
	}
	if got := f.approvalOf(a.ID); got.State != store.ApprovalExecuted || itemStatuses(t, got) != "1=done 2=done 3=done 4=done 5=done" {
		t.Fatalf("approval = %s %s", got.State, got.Result)
	}
}

// A source check that fails without an answer (an outage) before any
// changing request of its item is a clean stop: the call is suspended (no
// reconcile against the same outage, no unknown outcome) and the job
// requeued after the short RequeueDelay; the resume runs the rest once.
func TestAFailedSourceCheckMidBatchSuspendsTheCall(t *testing.T) {
	f := newFixture(t)
	a := bigReorg(t, f)
	f.fake.Fail("PROPFIND", "/remote.php/dav/spaces/"+drive+"/D/b.txt", http.StatusServiceUnavailable, 1)
	if err := f.runner().Run(bg, f.claim()); err != nil {
		t.Fatal(err)
	}
	assertRequeued(t, f, requeueDelay(DefaultConfig().RequeueDelay, f.job().Runs)) // backed off per run
	if n := f.creds.unauthorized.Load(); n != 0 {
		t.Fatalf("%d 401 reports for an outage", n)
	}
	if rec := f.idemOf(a.ExecIdemKey()); rec.State != store.IdemStarted || !rec.Suspended {
		t.Fatalf("record = %s suspended %v", rec.State, rec.Suspended)
	}
	if got := f.approvalOf(a.ID); got.State != store.ApprovalExecuting {
		t.Fatalf("approval = %s", got.State)
	}
	f.clk.Advance(f.job().NotBefore.Sub(f.clk.Now()))
	if err := f.runner().Run(bg, f.claim()); err != nil {
		t.Fatal(err)
	}
	if got := f.approvalOf(a.ID); got.State != store.ApprovalExecuted || itemStatuses(t, got) != "1=done 2=done 3=done 4=done 5=done" {
		t.Fatalf("approval = %s %s", got.State, got.Result)
	}
}

// A long oCIS outage does not use up the job's runs within minutes: each
// clean suspension for a failed check is requeued with a growing delay
// (RequeueDelay doubling per run, capped), so an hour of failed checks
// takes far fewer than MaxRuns claims and the batch then completes.
func TestRepeatedCheckFailuresBackOff(t *testing.T) {
	f := newFixture(t)
	a := bigReorg(t, f)
	f.fake.Fail("PROPFIND", "/remote.php/dav/spaces/"+drive+"/D/b.txt", http.StatusServiceUnavailable, -1)
	start := f.clk.Now()
	var last time.Duration
	for f.clk.Now().Sub(start) < time.Hour {
		c := f.claim()
		if err := f.runner().Run(bg, c); err != nil {
			t.Fatal(err)
		}
		j := f.job()
		if j.State != store.JobQueued {
			t.Fatalf("after %d runs within %v: job %s %q", c.Job.Runs, f.clk.Now().Sub(start), j.State, j.Error)
		}
		d := j.NotBefore.Sub(f.clk.Now())
		if d < last || d > maxRequeueDelay || d != requeueDelay(DefaultConfig().RequeueDelay, c.Job.Runs) {
			t.Fatalf("run %d: delay %v after %v", c.Job.Runs, d, last)
		}
		last = d
		f.clk.Advance(d)
	}
	if runs := f.job().Runs; runs > DefaultConfig().MaxRuns/2 {
		t.Fatalf("%d runs in an hour of outage", runs)
	}
	var span time.Duration
	for runs := 1; runs < DefaultConfig().MaxRuns; runs++ {
		span += requeueDelay(DefaultConfig().RequeueDelay, runs)
	}
	if span < 2*time.Hour {
		t.Fatalf("MaxRuns claims span only %v", span)
	}
	f.fake.ClearFaults()
	if err := f.runner().Run(bg, f.claim()); err != nil {
		t.Fatal(err)
	}
	if got := f.approvalOf(a.ID); got.State != store.ApprovalExecuted || itemStatuses(t, got) != "1=done 2=done 3=done 4=done 5=done" {
		t.Fatalf("approval = %s %s", got.State, got.Result)
	}
}

// A call suspended between its items whose tool a skill then excluded is
// not resumed: the runner arms no own-write marks for it (nothing of it
// runs), and the call is settled as stopped with what ran.
func TestASuspendedCallOutsideTheNarrowedSetGetsNoOwnWriteMarks(t *testing.T) {
	f := newFixture(t)
	a := bigReorg(t, f)
	f.fake.Fail("PROPFIND", "/remote.php/dav/spaces/"+drive+"/D/b.txt", http.StatusServiceUnavailable, 1)
	if err := f.runner().Run(bg, f.claim()); err != nil {
		t.Fatal(err)
	}
	if rec := f.idemOf(a.ExecIdemKey()); rec.State != store.IdemStarted || !rec.Suspended {
		t.Fatalf("record = %s suspended %v", rec.State, rec.Suspended)
	}
	f.clk.Advance(f.job().NotBefore.Sub(f.clk.Now()))
	c := f.claim()
	if err := f.st.InTx(bg, func(tx store.Tx) error {
		_, err := tx.NarrowJobSkill(userID, c.Job.ID, "summarize", []string{"files.list"}, c.Fence)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	o := &fakeOwnWrites{}
	deps := f.deps()
	deps.OwnWrites = o
	r, err := NewRunner(deps)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Run(bg, c); err != nil {
		t.Fatal(err)
	}
	if b, _ := o.counts(); b != 0 {
		t.Fatalf("BeforeWrite called %d times for a call that is not resumed", b)
	}
	if m := f.modifying("/D/b.txt"); m != 0 {
		t.Fatalf("b.txt changed %d times", m)
	}
	if got := f.approvalOf(a.ID); got.State != store.ApprovalExecuted || itemStatuses(t, got) != "1=done 2=done 3=skipped 4=skipped 5=skipped" {
		t.Fatalf("approval = %s %s", got.State, got.Result)
	}
}
