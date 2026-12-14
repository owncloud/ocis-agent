package approvals

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/owncloud/ocis-agent/backend/internal/auth"
	"github.com/owncloud/ocis-agent/backend/internal/ocisclient"
	"github.com/owncloud/ocis-agent/backend/internal/store"
	"github.com/owncloud/ocis-agent/backend/internal/tools"
)

func (f *fixture) envFor() EnvFunc {
	return func(context.Context, string) (tools.Env, error) { return f.env, nil }
}

func (f *fixture) cancel(jobID string) {
	f.t.Helper()
	if err := f.st.InTx(bg, func(tx store.Tx) error { return tx.CancelJob(userID, jobID) }); err != nil {
		f.t.Fatal(err)
	}
}

// due moves the clock past the retry settle window and the ended-job settle
// window and returns a cut-off that covers every record started so far.
func (f *fixture) due() time.Time {
	f.clk.Advance(max(f.ex.cfg.RetrySettle, f.ex.cfg.EndedSettle) + time.Second)
	return f.clk.Now().Add(time.Second)
}

// crashedAndEnded leaves an approval executing and its record started because
// the worker died after the call, and then the job ends.
func crashedAndEnded(t *testing.T, f *fixture, p *probe) (store.Claim, store.Approval) {
	t.Helper()
	c, a := approvedWrite(t, f, p)
	f.crashAt("afterExecute")
	if _, err := f.ex.Run(bg, c, f.env, a.ID); !errors.Is(err, errCrash) {
		t.Fatalf("err = %v", err)
	}
	f.ex.hook = nil
	f.cancel(c.Job.ID)
	return c, a
}

func TestOrphansOfEndedJobsAreResolvedByTheTool(t *testing.T) {
	for name, tc := range map[string]struct {
		verdict tools.Reconciled
		err     error
		want    store.ApprovalState
		detail  string
	}{
		"done":    {verdict: tools.Reconciled{State: tools.ReconDone, Result: tools.Result{Summary: "it is there"}}, want: store.ApprovalExecuted, detail: "reconciled: it is there"},
		"failed":  {verdict: tools.Reconciled{State: tools.ReconFailed, Reason: "conflict"}, want: store.ApprovalFailed, detail: "reconciled: conflict"},
		"retry":   {verdict: tools.Reconciled{State: tools.ReconRetry}, want: store.ApprovalFailed, detail: "not run"},
		"unknown": {verdict: tools.Reconciled{State: tools.ReconUnknown}, want: store.ApprovalUnknown, detail: "reconciled:"},
		"error":   {err: errors.New("cannot check"), want: store.ApprovalUnknown, detail: "reconciled:"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			p := f.probes["probe.write"]
			p.recon = func(tools.ExecInfo) (tools.Reconciled, error) { return tc.verdict, tc.err }
			_, a := crashedAndEnded(t, f, p)
			sum, err := f.ex.ReconcileOrphans(bg, f.envFor(), f.due(), 100)
			if err != nil || sum.Resolved != 1 || sum.Skipped != 0 || len(sum.Errors) != 0 {
				t.Fatalf("summary = %+v %v", sum, err)
			}
			if got := f.approvalOf(a.ID).State; got != tc.want {
				t.Fatalf("approval state = %s, want %s", got, tc.want)
			}
			if rec, _ := f.idem(a.IdemKey); rec.State == store.IdemStarted {
				t.Fatal("the record must be finished")
			}
			recs := f.records()
			last := recs[len(recs)-1]
			if last.Kind != "action_executed" || !strings.Contains(last.Detail, tc.detail) {
				t.Fatalf("last audit = %+v, want detail containing %q", last, tc.detail)
			}
			if p.execs.Load() != 1 {
				t.Fatalf("execs = %d: reconciling an ended job must never execute again", p.execs.Load())
			}
			// resolved once: a second pass finds nothing
			if again, _ := f.ex.ReconcileOrphans(bg, f.envFor(), f.due(), 100); again.Resolved != 0 {
				t.Fatalf("second pass resolved %d", again.Resolved)
			}
		})
	}
}

func TestOrphansOfActiveJobsAreLeftToTheJob(t *testing.T) {
	f := newFixture(t)
	p := f.probes["probe.write"]
	c, a := approvedWrite(t, f, p)
	f.crashAt("afterExecute")
	if _, err := f.ex.Run(bg, c, f.env, a.ID); !errors.Is(err, errCrash) {
		t.Fatal(err)
	}
	f.ex.hook = nil
	sum, err := f.ex.ReconcileOrphans(bg, f.envFor(), f.due(), 100)
	// The active job's record is not even listed (Skipped stays 0).
	if err != nil || sum.Resolved != 0 || sum.Skipped != 0 || len(sum.Errors) != 0 {
		t.Fatalf("summary = %+v %v", sum, err)
	}
	if rec, _ := f.idem(a.IdemKey); rec.State != store.IdemStarted || f.approvalOf(a.ID).State != store.ApprovalExecuting {
		t.Fatal("an active job's record must stay untouched")
	}
}

func TestOnlyOldEnoughRecordsAreConsidered(t *testing.T) {
	f := newFixture(t)
	p := f.probes["probe.write"]
	_, a := crashedAndEnded(t, f, p)
	sum, err := f.ex.ReconcileOrphans(bg, f.envFor(), f.clk.Now().Add(-time.Hour), 100)
	if err != nil || sum.Resolved != 0 || sum.Skipped != 0 {
		t.Fatalf("summary = %+v %v", sum, err)
	}
	if f.approvalOf(a.ID).State != store.ApprovalExecuting {
		t.Fatal("a young record must not be touched")
	}
}

func TestAnAutoAllowedOrphanIsFinishedAsUnknown(t *testing.T) {
	f := newFixture(t)
	p := f.probes["probe.auto"]
	c := f.claim()
	cl := call("m1", "probe.auto", `{"n":1}`)
	d := f.classify(c, cl)
	f.crashAt("afterExecute")
	if _, err := f.ex.RunAuto(bg, c, f.env, d, cl); !errors.Is(err, errCrash) {
		t.Fatal(err)
	}
	f.ex.hook = nil
	f.cancel(c.Job.ID)
	sum, err := f.ex.ReconcileOrphans(bg, f.envFor(), f.due(), 100)
	if err != nil || sum.Resolved != 1 {
		t.Fatalf("summary = %+v %v", sum, err)
	}
	rec, err := f.idem(d.IdemKey)
	if err != nil || rec.State != store.IdemFailed || !strings.Contains(string(rec.Result), `"outcome":"unknown"`) {
		t.Fatalf("record = %+v %v", rec, err)
	}
	if p.execs.Load() != 1 {
		t.Fatal("nothing may run again")
	}
}

func TestAFailingEnvLeavesTheRecordAloneAndIsReported(t *testing.T) {
	f := newFixture(t)
	p := f.probes["probe.write"]
	_, a := crashedAndEnded(t, f, p)
	boom := errors.New("no credentials")
	sum, err := f.ex.ReconcileOrphans(bg, func(context.Context, string) (tools.Env, error) { return tools.Env{}, boom }, f.due(), 100)
	if err != nil || sum.Resolved != 0 || len(sum.Errors) != 1 || !errors.Is(sum.Errors[0], boom) {
		t.Fatalf("summary = %+v %v", sum, err)
	}
	if rec, _ := f.idem(a.IdemKey); rec.State != store.IdemStarted || f.approvalOf(a.ID).State != store.ApprovalExecuting {
		t.Fatal("a failed attempt must leave the record untouched for the next pass")
	}
}

func TestASweepNeverTouchesACallStillInFlightOfACancelledJob(t *testing.T) {
	f := newFixture(t)
	p := f.probes["probe.write"]
	c, a := approvedWrite(t, f, p)
	var sum ReconcileSummary
	var sweepErr error
	p.run = func(tools.ExecInfo) (tools.Result, error) {
		f.cancel(c.Job.ID)
		// a cut-off in the future: only the settle window protects the record
		sum, sweepErr = f.ex.ReconcileOrphans(bg, f.envFor(), f.clk.Now().Add(time.Hour), 100)
		return tools.Result{Summary: "done late"}, nil
	}
	out, err := f.ex.Run(bg, c, f.env, a.ID)
	if sweepErr != nil || sum.Resolved != 0 || sum.Skipped != 0 || len(sum.Errors) != 0 {
		t.Fatalf("sweep = %+v %v, want it to leave the record alone", sum, sweepErr)
	}
	if err != nil || out.State != OutcomeDone {
		t.Fatalf("run = %+v %v", out, err)
	}
	if got := f.approvalOf(a.ID).State; got != store.ApprovalExecuted {
		t.Fatalf("approval state = %s, want executed", got)
	}
}

func TestAnUnauthorizedReconcileIsReportedAndLeavesTheRecordOpen(t *testing.T) {
	f := newFixture(t)
	p := f.probes["probe.write"]
	p.recon = func(tools.ExecInfo) (tools.Reconciled, error) {
		return tools.Reconciled{}, fmt.Errorf("stat: %w", ocisclient.ErrUnauthorized)
	}
	_, a := crashedAndEnded(t, f, p)
	sum, err := f.ex.ReconcileOrphans(bg, f.envFor(), f.due(), 100)
	if err != nil || sum.Resolved != 0 || len(sum.Errors) != 1 || !errors.Is(sum.Errors[0], ocisclient.ErrUnauthorized) {
		t.Fatalf("summary = %+v %v", sum, err)
	}
	if rec, _ := f.idem(a.IdemKey); rec.State != store.IdemStarted || f.approvalOf(a.ID).State != store.ApprovalExecuting {
		t.Fatal("the record must stay open for the next pass")
	}
}

func TestARecordWhoseJobIsGoneIsFinishedAsUnknown(t *testing.T) {
	f := newFixture(t)
	f.seedRecord("ghost-job:c1:hash", "probe.write")
	sum, err := f.ex.ReconcileOrphans(bg, f.envFor(), f.due(), 100)
	if err != nil || sum.Resolved != 1 || len(sum.Errors) != 0 {
		t.Fatalf("summary = %+v %v", sum, err)
	}
	rec, err := f.idem("ghost-job:c1:hash")
	if err != nil || rec.State != store.IdemFailed || !strings.Contains(string(rec.Result), `"outcome":"unknown"`) {
		t.Fatalf("record = %+v %v", rec, err)
	}
}

func TestAConcurrentFinalisationIsAnErrorAndLeavesTheRecordUntouched(t *testing.T) {
	f := newFixture(t)
	p := f.probes["probe.write"]
	_, a := crashedAndEnded(t, f, p)
	racing := func(context.Context, string) (tools.Env, error) {
		// someone else settles the approval between the read and our write
		f.move(a, store.ApprovalExecuting, store.ApprovalFailed)
		return f.env, nil
	}
	sum, err := f.ex.ReconcileOrphans(bg, racing, f.due(), 100)
	if err != nil || sum.Resolved != 0 || len(sum.Errors) != 1 || !errors.Is(sum.Errors[0], store.ErrConflict) {
		t.Fatalf("summary = %+v %v", sum, err)
	}
	if rec, _ := f.idem(a.IdemKey); rec.State != store.IdemStarted {
		t.Fatalf("record = %+v, want it untouched", rec)
	}
}

func TestAnOrphanFailureReasonIsCapped(t *testing.T) {
	f := newFixture(t)
	p := f.probes["probe.write"]
	p.recon = func(tools.ExecInfo) (tools.Reconciled, error) {
		return tools.Reconciled{State: tools.ReconFailed, Reason: strings.Repeat("é", 1000)}, nil
	}
	_, a := crashedAndEnded(t, f, p)
	if sum, err := f.ex.ReconcileOrphans(bg, f.envFor(), f.due(), 100); err != nil || sum.Resolved != 1 {
		t.Fatalf("summary = %+v %v", sum, err)
	}
	if got := decodeOutcome(f.approvalOf(a.ID).Result).Reason; len(got) > maxReason || got == "" {
		t.Fatalf("stored reason has %d bytes", len(got))
	}
}

func TestOrphansOfEndedJobsAreNotStarvedByOlderRecordsOfActiveJobs(t *testing.T) {
	f := newFixture(t)
	waiting, _ := f.requested(call("w1", "probe.write", `{}`))
	for i := 0; i < 150; i++ {
		f.seedRecord(fmt.Sprintf("%s:c%d:hash", waiting.Job.ID, i), "probe.write")
	}
	f.clk.Advance(time.Second)
	p := f.probes["probe.write"]
	p.recon = func(tools.ExecInfo) (tools.Reconciled, error) {
		return tools.Reconciled{State: tools.ReconDone, Result: tools.Result{Summary: "it is there"}}, nil
	}
	_, a := crashedAndEnded(t, f, p)

	sum, err := f.ex.ReconcileOrphans(bg, f.envFor(), f.due(), 100)
	if err != nil || sum.Resolved != 1 || len(sum.Errors) != 0 {
		t.Fatalf("summary = %+v %v, want the ended job's record resolved", sum, err)
	}
	if got := f.approvalOf(a.ID).State; got != store.ApprovalExecuted {
		t.Fatalf("approval = %s, want executed", got)
	}
	if rec, _ := f.idem(fmt.Sprintf("%s:c0:hash", waiting.Job.ID)); rec.State != store.IdemStarted {
		t.Fatalf("an active job's record was touched: %+v", rec)
	}
}

// interruptedWithItems leaves a started (not suspended) record with the
// items the call performed (the context ended while item 2 was in flight)
// and ends the job.
func interruptedWithItems(t *testing.T, f *fixture, p *probe) store.Approval {
	t.Helper()
	p.multi = true
	c, a := approvedWrite(t, f, p)
	ctx, cancel := context.WithCancel(bg)
	p.run = func(tools.ExecInfo) (tools.Result, error) {
		cancel()
		return tools.Result{Items: []tools.ItemRecord{{ID: "1", Status: tools.ItemDone}, {ID: "2", Status: tools.ItemUnknown}}}, ctx.Err()
	}
	if _, err := f.ex.Run(ctx, c, f.env, a.ID); !errors.Is(err, context.Canceled) {
		t.Fatalf("run = %v", err)
	}
	f.cancel(c.Job.ID)
	return a
}

// An orphan settled with item records carries their summary, also when
// the check could not tell (the default unknown) and for a reconcile that
// cannot tell (ReconUnknown), which gets the reason of that verdict, not
// "the job ended before the outcome was recorded".
func TestOrphanOutcomesWithItemsCarryTheirSummary(t *testing.T) {
	for name, tc := range map[string]struct {
		recon  func(tools.ExecInfo) (tools.Reconciled, error)
		reason string
	}{
		"check failed": {
			recon:  func(tools.ExecInfo) (tools.Reconciled, error) { return tools.Reconciled{}, errors.New("cannot check") },
			reason: reasonOrphanUnrecorded,
		},
		"unknown verdict": {
			recon: func(tools.ExecInfo) (tools.Reconciled, error) {
				return tools.Reconciled{State: tools.ReconUnknown, Reason: "ambiguous", Result: tools.Result{Items: []tools.ItemRecord{
					{ID: "1", Status: tools.ItemDone, Observed: true}, {ID: "2", Status: tools.ItemUnknown, Reason: "ambiguous"}}}}, nil
			},
			reason: reasonOrphanUnknown,
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			p := f.probes["probe.write"]
			a := interruptedWithItems(t, f, p)
			p.recon = tc.recon
			if _, err := f.ex.ReconcileOrphans(bg, f.envFor(), f.due(), 10); err != nil {
				t.Fatal(err)
			}
			got := f.approvalOf(a.ID)
			var s stored
			if err := json.Unmarshal(got.Result, &s); err != nil || s.Result == nil {
				t.Fatalf("result = %s %v", got.Result, err)
			}
			if got.State != store.ApprovalUnknown || s.Reason != tc.reason || len(s.Result.Items) != 2 ||
				s.Result.Summary != tools.ItemsSummary(s.Result.Items) || s.Result.Summary == "" {
				t.Fatalf("approval = %s %s", got.State, got.Result)
			}
		})
	}
}

// The fixed reasons of checkOrphan's own unknown outcomes keep the summary
// of the records too (no usable credentials).
func TestAnOrphanWithoutCredentialsKeepsItsItemsSummary(t *testing.T) {
	f := newFixture(t)
	p := f.probes["probe.write"]
	a := interruptedWithItems(t, f, p)
	envFor := func(context.Context, string) (tools.Env, error) { return tools.Env{}, auth.ErrCredentialInvalid }
	if _, err := f.ex.ReconcileOrphans(bg, envFor, f.due(), 10); err != nil {
		t.Fatal(err)
	}
	got := f.approvalOf(a.ID)
	var s stored
	if err := json.Unmarshal(got.Result, &s); err != nil || s.Result == nil || s.Reason != reasonNoCredentials ||
		s.Result.Summary == "" || s.Result.Summary != tools.ItemsSummary(s.Result.Items) {
		t.Fatalf("approval = %s %s", got.State, got.Result)
	}
}

// A crashed call that certainly never ran (a Retry verdict without done
// items) is failed ("not run"), and its records say so: the items the
// check found not yet run are skipped "not run: the job ended before this
// item", not unknown, so nothing asks for verification.
func TestANeverRunOrphanRecordsItsItemsAsNotRun(t *testing.T) {
	f := newFixture(t)
	p := f.probes["probe.write"]
	p.recon = func(tools.ExecInfo) (tools.Reconciled, error) {
		return tools.Reconciled{State: tools.ReconRetry, Result: tools.Result{Items: []tools.ItemRecord{
			{ID: "1", Status: tools.ItemUnknown, Reason: "it had not run when this was checked"},
			{ID: "2", Status: tools.ItemSkipped, Reason: "the source changed since the approval"},
		}}}, nil
	}
	_, a := crashedAndEnded(t, f, p)
	if _, err := f.ex.ReconcileOrphans(bg, f.envFor(), f.due(), 10); err != nil {
		t.Fatal(err)
	}
	got := f.approvalOf(a.ID)
	var s stored
	if err := json.Unmarshal(got.Result, &s); err != nil || s.Result == nil {
		t.Fatalf("result = %s %v", got.Result, err)
	}
	it := s.Result.Items
	if got.State != store.ApprovalFailed || got.NeedsVerification() || len(it) != 2 ||
		it[0].Status != tools.ItemSkipped || it[0].Reason != tools.ReasonItemJobEnded ||
		it[1].Reason != "the source changed since the approval" || s.Result.Summary != tools.ItemsSummary(it) {
		t.Fatalf("approval = %s %s", got.State, got.Result)
	}
}

// A suspension that holds a contradicted item settles unknown in the
// orphan pass too, as in the executor.
func TestASuspendedOrphanWithAContradictionIsUnknown(t *testing.T) {
	f := newFixture(t)
	p := f.probes["probe.write"]
	runs := 0
	p.run = func(info tools.ExecInfo) (tools.Result, error) {
		if runs++; runs == 1 {
			return pausing(info)
		}
		// the resume finds item 1 undone and is paused again
		return tools.Result{Items: []tools.ItemRecord{{ID: "1", Status: tools.ItemUnknown, Reason: "found undone"},
			{ID: "2", Status: tools.ItemSkipped, Reason: tools.ReasonItemStopped}}}, errors.Join(tools.ErrStopped, tools.ErrPause)
	}
	c, a := approvedWrite(t, f, p)
	for range 2 {
		if _, err := f.ex.Run(bg, c, f.env, a.ID); !errors.Is(err, ErrSuspended) {
			t.Fatalf("run = %v", err)
		}
	}
	f.cancel(c.Job.ID)
	if _, err := f.ex.ReconcileOrphans(bg, f.envFor(), f.due(), 10); err != nil {
		t.Fatal(err)
	}
	if got := f.approvalOf(a.ID); got.State != store.ApprovalUnknown || !got.NeedsVerification() {
		t.Fatalf("approval = %s %s", got.State, got.Result)
	}
}
