package approvals

import (
	"context"
	"errors"
	"github.com/owncloud/ocis-agent/backend/internal/audit"
	"github.com/owncloud/ocis-agent/backend/internal/tools"
	"strings"
	"testing"
	"time"

	"github.com/owncloud/ocis-agent/backend/internal/store"
)

// claimSkill inserts a job running the skill and claims it.
func (f *fixture) claimSkill(sk store.JobSkill) store.Claim {
	f.t.Helper()
	var c store.Claim
	if err := f.st.InTx(bg, func(tx store.Tx) error {
		if _, err := tx.InsertJob(store.Job{UserID: userID, TriggerKind: store.TriggerChat, Goal: "g", JobSkill: sk}); err != nil {
			return err
		}
		var ok bool
		var err error
		c, ok, err = tx.ClaimNextJob("w1", 2*time.Minute)
		if err == nil && !ok {
			f.t.Fatal("nothing to claim")
		}
		return err
	}); err != nil {
		f.t.Fatal(err)
	}
	return c
}

func TestClassifyDeniesToolsOutsideTheJobsSkill(t *testing.T) {
	f := newFixture(t)
	f.fake.PutFile(drive, "/a.txt", []byte("x"))
	c := f.claimSkill(store.JobSkill{Skill: "summarize", Tools: []string{"files.read_text", "probe.read"}, Origin: store.SkillExplicit})
	for _, cl := range []Call{
		call("c1", "files.delete", `{"path":"/a.txt"}`),
		call("c2", "probe.destroy", `{}`),
		call("c3", "memory.write", `{"name":"profile.md","content":"x","mode":"append"}`),
		call("c4", "files.list", `{"path":"/"}`),
	} {
		d := f.classify(c, cl)
		if d.Kind != KindDeny || d.Reason != NotAvailableText {
			t.Errorf("%s: decision %+v, want the not-allowed denial", cl.Tool, d)
		}
	}
	if p, _ := f.probes["probe.destroy"].seen(); len(p) != 0 {
		t.Error("a hidden tool was prepared")
	}
	if d := f.classify(c, call("c5", "probe.read", `{}`)); d.Kind != KindAllow {
		t.Errorf("an allowed tool: %+v", d)
	}
	if d := f.classify(c, call("c6", "files.read_text", `{"path":"/a.txt"}`)); d.Kind != KindAllow {
		t.Errorf("an allowed tool: %+v", d)
	}
}

func TestAnEmptySkillToolListAllowsNoTool(t *testing.T) {
	f := newFixture(t)
	c := f.claimSkill(store.JobSkill{Skill: "talk", Tools: []string{}, Origin: store.SkillExplicit})
	if d := f.classify(c, call("c1", "probe.read", `{}`)); d.Kind != KindDeny || d.Reason != NotAvailableText {
		t.Errorf("decision %+v", d)
	}
}

func TestAJobWithoutASkillMayCallEveryTool(t *testing.T) {
	f := newFixture(t)
	c := f.claim()
	if d := f.classify(c, call("c1", "probe.destroy", `{}`)); d.Kind != KindApprove {
		t.Errorf("decision %+v", d)
	}
}

// The gate reads the job's tools from the database on every call, never
// from the claim: a narrowing during the run takes effect at once, and a
// stale claim cannot widen the set.
func TestClassifyReadsTheToolSetFromTheDatabase(t *testing.T) {
	f := newFixture(t)
	c := f.claim()
	if err := f.st.InTx(bg, func(tx store.Tx) error {
		_, err := tx.NarrowJobSkill(userID, c.Job.ID, "summarize", []string{"probe.read"}, c.Fence)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if c.Job.Restricted() {
		t.Fatal("the claim snapshot was changed")
	}
	if d := f.classify(c, call("c1", "probe.destroy", `{}`)); d.Kind != KindDeny || d.Reason != NotAvailableText {
		t.Errorf("after narrowing: %+v", d)
	}
	// a second gate over the same database (a restart) refuses it too
	g, err := NewGate(f.st, f.reg, Config{Now: f.clk.Now})
	if err != nil {
		t.Fatal(err)
	}
	if d, err := g.Classify(bg, c, f.env, call("c2", "probe.destroy", `{}`)); err != nil || d.Kind != KindDeny {
		t.Errorf("after a restart: %+v %v", d, err)
	}
}

// Request re-checks the job's tools in its transaction: a call classified
// before the set narrowed is never recorded for approval.
func TestRequestRefusesACallTheSkillNoLongerAllows(t *testing.T) {
	f := newFixture(t)
	c := f.claim()
	cl := call("c1", "probe.destroy", `{}`)
	d := f.classify(c, cl)
	if d.Kind != KindApprove {
		t.Fatalf("decision %+v", d)
	}
	if err := f.st.InTx(bg, func(tx store.Tx) error {
		_, err := tx.NarrowJobSkill(userID, c.Job.ID, "summarize", []string{"probe.read"}, c.Fence)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	_, err := f.gate.Request(bg, c, []Pending{{Call: cl, Decision: d}}, []byte(`{}`))
	if !errors.Is(err, ErrNotAllowed) {
		t.Fatalf("Request: %v, want ErrNotAllowed", err)
	}
	if as := f.approvals(c.Job.ID); len(as) != 0 {
		t.Errorf("approvals = %+v", as)
	}
	if s := f.jobState(c.Job.ID); s != store.JobRunning {
		t.Errorf("job = %s", s)
	}
}

func (f *fixture) narrow(c store.Claim, tools ...string) {
	f.t.Helper()
	if err := f.st.InTx(bg, func(tx store.Tx) error {
		_, err := tx.NarrowJobSkill(userID, c.Job.ID, "summarize", tools, c.Fence)
		return err
	}); err != nil {
		f.t.Fatal(err)
	}
}

// The executor refuses a tool outside the job's set itself, whatever the
// caller classified before: reads before they run, auto writes and approved
// actions in transaction A, with nothing executed or recorded.
func TestTheExecutorRefusesAToolOutsideTheJobsSet(t *testing.T) {
	t.Run("read", func(t *testing.T) {
		f := newFixture(t)
		c := f.claim()
		cl := call("c1", "probe.read", `{}`)
		d := f.classify(c, cl)
		f.narrow(c, "files.list")
		if _, err := f.ex.RunRead(bg, c, f.env, d, cl); !errors.Is(err, ErrNotAllowed) {
			t.Fatalf("RunRead: %v", err)
		}
		if n := f.probes["probe.read"].execs.Load(); n != 0 || len(f.steps(c.Job.ID)) != 0 {
			t.Errorf("%d executes, steps %+v", n, f.steps(c.Job.ID))
		}
	})
	t.Run("auto write", func(t *testing.T) {
		f := newFixture(t)
		c := f.claim()
		cl := call("c1", "probe.auto", `{}`)
		d := f.classify(c, cl)
		f.narrow(c, "files.list")
		if _, err := f.ex.RunAuto(bg, c, f.env, d, cl); !errors.Is(err, ErrNotAllowed) {
			t.Fatalf("RunAuto: %v", err)
		}
		if n := f.probes["probe.auto"].execs.Load(); n != 0 {
			t.Errorf("%d executes", n)
		}
		if _, err := f.idem(d.IdemKey); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("idempotency record: %v", err)
		}
	})
	t.Run("approved action", func(t *testing.T) {
		f := newFixture(t)
		_, as := f.requested(call("c1", "probe.destroy", `{}`))
		c := f.approve(as[0])
		f.narrow(c, "files.list")
		out, err := f.ex.Run(bg, c, f.env, as[0].ID)
		if err != nil || out.State != OutcomeFailed || out.Reason != NotAvailableText {
			t.Fatalf("Run = %+v %v", out, err)
		}
		if n := f.probes["probe.destroy"].execs.Load(); n != 0 {
			t.Errorf("%d executes", n)
		}
		a := f.approvalOf(as[0].ID)
		if a.State != store.ApprovalFailed || decodeOutcome(a.Result).Reason != NotAvailableText {
			t.Errorf("approval = %s %s", a.State, a.Result)
		}
		if _, err := f.idem(a.IdemKey); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("idempotency record: %v", err)
		}
		if f.jobState(c.Job.ID) != store.JobRunning {
			t.Errorf("job = %s, want it still running", f.jobState(c.Job.ID))
		}
		var denied *audit.Record
		for _, r := range f.records() {
			if r.Kind == audit.KindPolicyDenied {
				denied = &r
			}
		}
		if denied == nil || denied.Tool != "probe.destroy" || denied.Outcome != "denied" || !strings.Contains(denied.Detail, NotAvailableText) {
			t.Errorf("policy_denied = %+v (kinds %s)", denied, f.kinds())
		}
		steps := f.steps(c.Job.ID)
		if len(steps) == 0 || steps[len(steps)-1].Status != OutcomeFailed.String() || steps[len(steps)-1].ApprovalID != a.ID {
			t.Errorf("steps = %+v", steps)
		}
		// a second Run returns the stored outcome
		if again, err := f.ex.Run(bg, c, f.env, as[0].ID); err != nil || again.State != OutcomeFailed || again.Reason != NotAvailableText {
			t.Errorf("again = %+v %v", again, err)
		}
	})
	t.Run("an executing approval is still reconciled", func(t *testing.T) {
		f := newFixture(t)
		p := f.probes["probe.destroy"]
		p.recon = func(tools.ExecInfo) (tools.Reconciled, error) {
			return tools.Reconciled{State: tools.ReconDone, Result: tools.Result{Summary: "it happened"}}, nil
		}
		_, as := f.requested(call("c1", "probe.destroy", `{}`))
		c := f.approve(as[0])
		f.crashAt("afterExecute")
		if _, err := f.ex.Run(bg, c, f.env, as[0].ID); !errors.Is(err, errCrash) {
			t.Fatalf("crash: %v", err)
		}
		f.ex.hook = nil
		f.narrow(c, "files.list")
		out, err := f.ex.Run(bg, c, f.env, as[0].ID)
		if err != nil || out.State != OutcomeDone {
			t.Fatalf("Run = %+v %v", out, err)
		}
		if s := f.approvalOf(as[0].ID).State; s != store.ApprovalExecuted {
			t.Errorf("approval = %s", s)
		}
	})
	t.Run("a Retry verdict is not run once the set excludes the tool", func(t *testing.T) {
		f := newFixture(t)
		p := f.probes["probe.destroy"]
		p.recon = func(tools.ExecInfo) (tools.Reconciled, error) {
			return tools.Reconciled{State: tools.ReconRetry}, nil
		}
		_, as := f.requested(call("c1", "probe.destroy", `{}`))
		c := f.approve(as[0])
		f.crashAt("afterExecute")
		if _, err := f.ex.Run(bg, c, f.env, as[0].ID); !errors.Is(err, errCrash) {
			t.Fatalf("crash: %v", err)
		}
		c = f.restart() // past RetrySettle: a Retry verdict would run it again
		f.narrow(c, "files.list")
		out, err := f.ex.Run(bg, c, f.env, as[0].ID)
		if err != nil || out.State != OutcomeFailed || out.Reason != notRunNotAllowed {
			t.Fatalf("Run = %+v %v", out, err)
		}
		if n := p.execs.Load(); n != 1 {
			t.Errorf("%d executes, want only the first", n)
		}
		if s := f.approvalOf(as[0].ID).State; s != store.ApprovalFailed {
			t.Errorf("approval = %s", s)
		}
	})
	t.Run("an auto write with a record is still reconciled", func(t *testing.T) {
		f := newFixture(t)
		p := f.probes["probe.auto"]
		p.recon = func(tools.ExecInfo) (tools.Reconciled, error) {
			return tools.Reconciled{State: tools.ReconDone, Result: tools.Result{Summary: "it happened"}}, nil
		}
		c := f.claim()
		cl := call("c1", "probe.auto", `{}`)
		d := f.classify(c, cl)
		f.crashAt("afterExecute")
		if _, err := f.ex.RunAuto(bg, c, f.env, d, cl); !errors.Is(err, errCrash) {
			t.Fatalf("crash: %v", err)
		}
		f.ex.hook = nil
		f.narrow(c, "files.list")
		out, err := f.ex.RunAuto(bg, c, f.env, d, cl)
		if err != nil || out.State != OutcomeDone {
			t.Fatalf("RunAuto = %+v %v", out, err)
		}
		if n := p.execs.Load(); n != 1 {
			t.Errorf("%d executes, want the first only", n)
		}
		if r, err := f.idem(d.IdemKey); err != nil || r.State == store.IdemStarted {
			t.Errorf("record = %+v %v", r, err)
		}
	})
}

// A call suspended between its items is not resumed once the job's set
// excludes its tool: nothing more of it runs, and it is settled as stopped
// with the records of what ran (a stopped first attempt: done, stopped).
func TestASuspendedCallIsNotResumedOnceTheSetExcludesItsTool(t *testing.T) {
	f := newFixture(t)
	p := f.probes["probe.write"]
	p.run = pausing
	c, a := approvedWrite(t, f, p)
	if _, err := f.ex.Run(bg, c, f.env, a.ID); !errors.Is(err, ErrSuspended) {
		t.Fatalf("run = %v", err)
	}
	f.narrow(c, "files.list")
	out, err := f.ex.Run(bg, c, f.env, a.ID)
	if err != nil || out.State != OutcomeDone || !out.Stopped || len(out.Result.Items) != 2 ||
		out.Result.Items[0].Status != tools.ItemDone || out.Result.Items[1].Status != tools.ItemSkipped {
		t.Fatalf("run = %+v %v", out, err)
	}
	if n := p.execs.Load(); n != 1 {
		t.Fatalf("%d executes, want only the first", n)
	}
	if got := f.approvalOf(a.ID); got.State != store.ApprovalExecuted {
		t.Fatalf("approval = %s", got.State)
	}
}

// failSkillStore fails every GetJobSkill, like a database read error.
type failSkillStore struct{ store.Store }

var errSkillRead = errors.New("skill read failed")

func (s failSkillStore) InTx(ctx context.Context, fn func(tx store.Tx) error) error {
	return s.Store.InTx(ctx, func(tx store.Tx) error { return fn(failSkillTx{tx}) })
}

func (s failSkillStore) View(ctx context.Context, fn func(tx store.Tx) error) error {
	return s.Store.View(ctx, func(tx store.Tx) error { return fn(failSkillTx{tx}) })
}

type failSkillTx struct{ store.Tx }

func (failSkillTx) GetJobSkill(string, string) (store.JobSkill, error) {
	return store.JobSkill{}, errSkillRead
}

// A suspension is resumed only after the set check succeeded: a failing
// read of the job's set is an error, and the call stays suspended.
func TestASuspensionIsNotResumedWhenTheSetCannotBeRead(t *testing.T) {
	f := newFixture(t)
	p := f.probes["probe.write"]
	p.run = pausing
	c, a := approvedWrite(t, f, p)
	if _, err := f.ex.Run(bg, c, f.env, a.ID); !errors.Is(err, ErrSuspended) {
		t.Fatalf("run = %v", err)
	}
	ex, err := NewExecutor(failSkillStore{f.st}, f.reg, Config{Now: f.clk.Now, ReclaimSettle: -1})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ex.Run(bg, c, f.env, a.ID); !errors.Is(err, errSkillRead) {
		t.Fatalf("run = %v, want the read error", err)
	}
	if n := p.execs.Load(); n != 1 {
		t.Fatalf("%d executes: resumed without the set check", n)
	}
	rec, err := f.idem(f.approvalOf(a.ID).ExecIdemKey())
	if err != nil || rec.State != store.IdemStarted || !rec.Suspended {
		t.Fatalf("record = %+v %v", rec, err)
	}
}

// A suspended RETRY (it ran under the resume rules) whose tool the set now
// excludes settles as unknown: an earlier attempt may have done the items
// it had not run.
func TestASuspendedRetryWhoseToolIsExcludedIsUnknown(t *testing.T) {
	f := newFixture(t)
	p := f.probes["probe.write"]
	runs := 0
	p.run = func(info tools.ExecInfo) (tools.Result, error) {
		if runs++; runs == 1 {
			return tools.Result{Items: []tools.ItemRecord{{ID: "1", Status: tools.ItemUnknown}, {ID: "2", Status: tools.ItemUnknown}}}, errors.New("timeout")
		}
		return pausing(info) // the retry is paused
	}
	p.recon = func(tools.ExecInfo) (tools.Reconciled, error) {
		return tools.Reconciled{State: tools.ReconRetry}, nil
	}
	c, a := approvedWrite(t, f, p)
	if _, err := f.ex.Run(bg, c, f.env, a.ID); !errors.Is(err, ErrSuspended) {
		t.Fatalf("run = %v", err)
	}
	f.narrow(c, "files.list")
	out, err := f.ex.Run(bg, c, f.env, a.ID)
	if err != nil || out.State != OutcomeUnknown || len(out.Result.Items) != 2 ||
		out.Result.Items[1].Reason != tools.ReasonItemRetryStopped {
		t.Fatalf("run = %+v %v", out, err)
	}
	if n := p.execs.Load(); n != 2 {
		t.Fatalf("%d executes", n)
	}
}

// A Retry verdict on a call some of whose items ran, when the set no
// longer allows the tool, is unknown with the records, not "not run".
func TestARetryOfAPartlyRunCallThatIsNoLongerAllowedIsUnknown(t *testing.T) {
	f := newFixture(t)
	p := f.probes["probe.write"]
	p.run = func(tools.ExecInfo) (tools.Result, error) {
		return tools.Result{Items: []tools.ItemRecord{{ID: "1", Status: tools.ItemDone}, {ID: "2", Status: tools.ItemUnknown}}}, errors.New("timeout")
	}
	c, a := approvedWrite(t, f, p)
	p.recon = func(tools.ExecInfo) (tools.Reconciled, error) {
		f.narrow(c, "files.list") // a skill narrowed the job meanwhile
		return tools.Reconciled{State: tools.ReconRetry, Result: tools.Result{Items: []tools.ItemRecord{
			{ID: "1", Status: tools.ItemDone, Observed: true}, {ID: "2", Status: tools.ItemUnknown, Reason: "it had not run when this was checked"}}}}, nil
	}
	out, err := f.ex.Run(bg, c, f.env, a.ID)
	if err != nil || out.State != OutcomeUnknown || len(out.Result.Items) != 2 || out.Result.Items[0].Status != tools.ItemDone {
		t.Fatalf("run = %+v %v", out, err)
	}
	if n := p.execs.Load(); n != 1 {
		t.Fatalf("%d executes: retried although the tool is excluded", n)
	}
	if got := f.approvalOf(a.ID); got.State != store.ApprovalUnknown {
		t.Fatalf("approval = %s", got.State)
	}
}
