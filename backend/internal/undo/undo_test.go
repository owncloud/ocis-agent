package undo

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/owncloud/ocis-agent/backend/internal/ocisclient"
	"github.com/owncloud/ocis-agent/backend/internal/ocisclient/fakeocis"
	"github.com/owncloud/ocis-agent/backend/internal/store"
	"github.com/owncloud/ocis-agent/backend/internal/store/sqlite"
	"github.com/owncloud/ocis-agent/backend/internal/tools"
)

var bg = context.Background()

const (
	user  = "u1"
	drive = "drive1"
)

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

// tick moves the store's and the fake's clocks together.
func (f *fixture) tick(d time.Duration) {
	f.clk.Advance(d)
	f.fake.Advance(d)
}

func (c *clock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

type fixture struct {
	t    *testing.T
	st   store.Store
	clk  *clock
	fake *fakeocis.Server
	env  tools.Env
	reg  *tools.Registry
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	clk := &clock{t: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)}
	fake := fakeocis.New(t)
	fake.AddUser("einstein", "pw", user, drive)
	client, err := ocisclient.New(fake.URL)
	if err != nil {
		t.Fatal(err)
	}
	st, err := sqlite.Open(filepath.Join(t.TempDir(), "agent.db"), sqlite.WithClock(clk.Now))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.InTx(bg, func(tx store.Tx) error {
		return tx.PutUser(store.User{ID: user, Name: "einstein", PersonalDriveID: drive})
	}); err != nil {
		t.Fatal(err)
	}
	reg, err := tools.NewDefault()
	if err != nil {
		t.Fatal(err)
	}
	fake.Advance(clk.Now().Sub(fake.Now())) // one clock: trash times compare with approval times
	return &fixture{t: t, st: st, clk: clk, fake: fake, reg: reg,
		env: tools.Env{UserID: user, DriveID: drive, Creds: ocisclient.AppToken("einstein", "pw"), Files: client}}
}

// job is a claimed job whose calls the fixture runs and records like the
// gate and the executor (the store's approval rows with the stored outcome).
type job struct {
	f     *fixture
	claim store.Claim
	n     int
}

func (f *fixture) start(kind, ref string) *job {
	f.t.Helper()
	var c store.Claim
	if err := f.st.InTx(bg, func(tx store.Tx) error {
		if _, err := tx.InsertJob(store.Job{UserID: user, TriggerKind: kind, TriggerRef: ref, Goal: "g"}); err != nil {
			return err
		}
		var ok bool
		var err error
		c, ok, err = tx.ClaimNextJob("w", time.Hour)
		if err == nil && !ok {
			f.t.Fatal("nothing to claim")
		}
		return err
	}); err != nil {
		f.t.Fatal(err)
	}
	return &job{f: f, claim: c}
}

// record stores an approval of the job in state with the outcome JSON.
func (j *job) record(tool, args string, state store.ApprovalState, outcome []byte) store.Approval {
	j.n++
	return j.recordAs("c"+strconv.Itoa(j.n), tool, args, state, outcome, nil)
}

// recordAs is record with the call id, running during (if set) after the
// decision and before the outcome is settled (the call's own run time).
func (j *job) recordAs(call, tool, args string, state store.ApprovalState, outcome []byte, during func()) store.Approval {
	f := j.f
	f.t.Helper()
	f.tick(time.Second)
	canon, err := tools.Canonicalize(json.RawMessage(args))
	if err != nil {
		f.t.Fatal(err)
	}
	hash, _ := tools.ArgsHash(canon)
	var a store.Approval
	if err := f.st.InTx(bg, func(tx store.Tx) error {
		var err error
		a, err = tx.InsertApproval(store.Approval{UserID: user, JobID: j.claim.Job.ID, CallID: call, Tool: tool, Risk: "destructive",
			Args: canon, ArgsHash: hash, IdemKey: tools.IdemKey(j.claim.Job.ID, call, hash), ExpiresAt: f.clk.Now().Add(time.Hour)}, j.claim.Fence)
		if err != nil {
			return err
		}
		if _, err := tx.DecideApproval(user, a.ID, store.ApprovalApproved, "u1", hash); err != nil {
			return err
		}
		if state == store.ApprovalRejected {
			return nil
		}
		a, err = tx.TransitionApproval(user, a.ID, store.ApprovalApproved, store.ApprovalExecuting, store.ApprovalPatch{})
		return err
	}); err != nil {
		f.t.Fatal(err)
	}
	if state == store.ApprovalRejected || state == store.ApprovalExecuting {
		return a
	}
	if during != nil {
		during()
	}
	if err := f.st.InTx(bg, func(tx store.Tx) error {
		var err error
		a, err = tx.TransitionApproval(user, a.ID, store.ApprovalExecuting, state, store.ApprovalPatch{Result: outcome})
		return err
	}); err != nil {
		f.t.Fatal(err)
	}
	return a
}

// run runs a real tool call (Prepare, Execute) and records it as executed.
func (j *job) run(tool, args string) store.Approval {
	f := j.f
	f.t.Helper()
	t, _ := f.reg.Get(tool)
	p, err := t.Prepare(bg, f.env, json.RawMessage(args))
	if err != nil {
		f.t.Fatalf("%s prepare: %v", tool, err)
	}
	res, err := t.Execute(bg, f.env, json.RawMessage(args), tools.ExecInfo{TargetETag: p.TargetETag})
	if err != nil {
		f.t.Fatalf("%s: %v", tool, err)
	}
	return j.record(tool, args, store.ApprovalExecuted, outcome("done", res.Items))
}

func outcome(state string, items []tools.ItemRecord) []byte {
	b, _ := json.Marshal(map[string]any{"outcome": state, "result": map[string]any{"summary": "s", "items": items}})
	return b
}

// end ends the job.
func (j *job) end(state store.JobState) {
	j.f.t.Helper()
	if err := j.f.st.InTx(bg, func(tx store.Tx) error {
		_, err := tx.ReleaseJob(j.claim, state, nil, "")
		return err
	}); err != nil {
		j.f.t.Fatal(err)
	}
}

func (f *fixture) load(orig, self string) Source {
	f.t.Helper()
	var s Source
	if err := f.st.View(bg, func(tx store.Tx) error {
		var err error
		s, err = Load(tx, user, orig, self)
		return err
	}); err != nil {
		f.t.Fatal(err)
	}
	return s
}

func (f *fixture) plan(orig, self string) Plan {
	f.t.Helper()
	p, err := Make(bg, f.env, f.load(orig, self))
	if err != nil {
		f.t.Fatal(err)
	}
	return p
}

type planItem struct {
	ID, Ref, Op, Path, From, To, ETag, Key, FileID, Version string
	IfEmpty                                                 bool `json:"if_empty"`
	Also                                                    []string
}

func items(t *testing.T, p Plan) []planItem {
	t.Helper()
	var a struct{ Items []planItem }
	if err := json.Unmarshal(p.Args, &a); err != nil {
		t.Fatalf("args %s: %v", p.Args, err)
	}
	return a.Items
}

func ops(list []planItem) string {
	var b []string
	for _, it := range list {
		s := it.Op + ":" + it.Path + it.From
		if it.To != "" {
			s += ">" + it.To
		}
		b = append(b, s)
	}
	return strings.Join(b, " ")
}

func reasons(p Plan) string {
	var b []string
	for _, c := range p.Cannot {
		b = append(b, c.Op+":"+c.Path+c.From+"="+c.Reason)
	}
	return strings.Join(b, " ")
}

// execute runs the plan with files.undo like the executor would.
func (f *fixture) execute(p Plan) tools.Result {
	f.t.Helper()
	u := tools.NewUndo()
	pr, err := u.Prepare(bg, f.env, p.Args)
	if err != nil {
		f.t.Fatalf("prepare: %v", err)
	}
	res, err := u.Execute(bg, f.env, p.Args, tools.ExecInfo{TargetETag: pr.TargetETag})
	if err != nil {
		f.t.Fatalf("undo: %v", err)
	}
	return res
}

// The inverse table: every single-request tool and its inverse, newest
// first, executed to the state before the job.
func TestThePlanInvertsEveryChangeNewestFirst(t *testing.T) {
	f := newFixture(t)
	f.fake.PutFile(drive, "/d/a.txt", []byte("a"))
	f.fake.PutFile(drive, "/d/b.txt", []byte("b"))
	f.fake.PutFile(drive, "/d/o.md", []byte("original"))
	f.fake.PutFile(drive, "/d/x.md", []byte("deleted"))
	j := f.start(store.TriggerChat, "")
	j.run("files.write_new", `{"path":"/d/n.md","content":"new"}`)
	j.run("files.create_folder", `{"path":"/d/F"}`)
	j.run("files.copy", `{"from":"/d/a.txt","to":"/d/c.txt"}`)
	j.run("files.move", `{"from":"/d/b.txt","to":"/d/F/b.txt"}`)
	j.run("files.overwrite", `{"path":"/d/o.md","content":"agent"}`)
	j.run("files.delete", `{"path":"/d/x.md"}`)
	j.end(store.JobSucceeded)

	src := f.load(j.claim.Job.ID, "")
	if src.Candidates() != 6 {
		t.Fatalf("candidates = %d", src.Candidates())
	}
	p := f.plan(j.claim.Job.ID, "")
	got := items(t, p)
	if ops(got) != "restore:/d/x.md restore_version:/d/o.md move:/d/F/b.txt>/d/b.txt trash:/d/c.txt trash:/d/F trash:/d/n.md" {
		t.Fatalf("plan = %s", ops(got))
	}
	if !got[4].IfEmpty || got[3].IfEmpty || got[3].ETag == "" || got[1].Version == "" || got[0].Key == "" {
		t.Fatalf("items = %+v", got)
	}
	if len(p.Cannot) != 0 || p.Items != 6 {
		t.Fatalf("cannot = %s", reasons(p))
	}
	res := f.execute(p)
	for _, r := range res.Items {
		if r.Status != tools.ItemDone {
			t.Fatalf("undo item %+v", r)
		}
	}
	for path, want := range map[string]string{"/d/a.txt": "a", "/d/b.txt": "b", "/d/o.md": "original", "/d/x.md": "deleted"} {
		if data, _, ok := f.fake.File(drive, path); !ok || string(data) != want {
			t.Errorf("%s = %q %v, want %q", path, data, ok, want)
		}
	}
	for _, gone := range []string{"/d/n.md", "/d/c.txt", "/d/F"} {
		if _, ok := f.fake.ETag(drive, gone); ok {
			t.Errorf("%s is still there", gone)
		}
	}
}

// A reorganization is reversed item by item, newest first: its moves out of
// a new folder come before the folder's trash.
func TestThePlanReversesAReorganization(t *testing.T) {
	f := newFixture(t)
	f.fake.PutFile(drive, "/Downloads/inv.pdf", []byte("invoice"))
	f.fake.PutFile(drive, "/Downloads/setup.exe", []byte("bin"))
	j := f.start(store.TriggerChat, "")
	j.run("files.reorganize", `{"base":"/Downloads","items":[{"id":"1","op":"mkdir","path":"/Downloads/Invoices"},`+
		`{"id":"2","op":"move","from":"/Downloads/inv.pdf","to":"/Downloads/Invoices/inv.pdf"},{"id":"3","op":"trash","path":"/Downloads/setup.exe"}]}`)
	j.end(store.JobSucceeded)
	p := f.plan(j.claim.Job.ID, "")
	if got := ops(items(t, p)); got != "restore:/Downloads/setup.exe move:/Downloads/Invoices/inv.pdf>/Downloads/inv.pdf trash:/Downloads/Invoices" {
		t.Fatalf("plan = %s", got)
	}
	f.execute(p)
	if _, ok := f.fake.ETag(drive, "/Downloads/Invoices"); ok {
		t.Fatal("the emptied folder must go")
	}
	if _, ok := f.fake.ETag(drive, "/Downloads/setup.exe"); !ok {
		t.Fatal("setup.exe must be back")
	}
}

func TestFoldersLastPutsAFolderTrashAfterTheMovesOutOfIt(t *testing.T) {
	in := []item{
		{ID: "u1", Op: "trash", Path: "/F", IfEmpty: true},
		{ID: "u2", Op: "move", From: "/F/a", To: "/a"},
		{ID: "u3", Op: "trash", Path: "/G/x", ETag: "e"},
		{ID: "u4", Op: "move", From: "/F/sub/b", To: "/b"},
		{ID: "u5", Op: "trash", Path: "/H", IfEmpty: true},
	}
	var got []string
	for _, it := range foldersLast(in) {
		got = append(got, it.ID)
	}
	if strings.Join(got, ",") != "u2,u3,u4,u1,u5" {
		t.Fatalf("order = %v", got)
	}
}

// What changed since, what is gone and an old path that is taken are left
// out with fixed reasons; a write whose ETag moved but whose content is
// the job's is still undone.
func TestThePlanChecksTheCurrentState(t *testing.T) {
	f := newFixture(t)
	f.fake.PutFile(drive, "/d/b.txt", []byte("b"))
	f.fake.PutFile(drive, "/d/m.txt", []byte("m"))
	j := f.start(store.TriggerChat, "")
	j.run("files.write_new", `{"path":"/d/edited.md","content":"agent"}`)
	j.run("files.write_new", `{"path":"/d/gone.md","content":"agent"}`)
	j.run("files.write_new", `{"path":"/d/same.md","content":"agent"}`)
	j.run("files.move", `{"from":"/d/b.txt","to":"/d/b2.txt"}`)
	j.run("files.move", `{"from":"/d/m.txt","to":"/d/m2.txt"}`)
	j.end(store.JobSucceeded)
	f.fake.PutFile(drive, "/d/edited.md", []byte("the user's"))
	if err := f.env.Files.Delete(bg, f.env.Creds, drive, "/d/gone.md"); err != nil {
		t.Fatal(err)
	}
	f.fake.PutFile(drive, "/d/same.md", []byte("agent")) // new ETag, same content
	f.fake.PutFile(drive, "/d/b.txt", []byte("a new b")) // the old path is taken
	f.fake.PutFile(drive, "/d/m2.txt", []byte("changed"))
	p := f.plan(j.claim.Job.ID, "")
	if got := ops(items(t, p)); got != "trash:/d/same.md" {
		t.Fatalf("plan = %s", got)
	}
	want := "move:/d/m.txt=" + tools.CannotChanged + " move:/d/b.txt=" + tools.CannotTaken + " write_new:/d/gone.md=" + tools.CannotGone +
		" write_new:/d/edited.md=" + tools.CannotChanged
	if got := reasons(p); got != want {
		t.Fatalf("cannot = %s\nwant     %s", got, want)
	}
	if p.CannotTotal != 4 {
		t.Fatalf("total = %d", p.CannotTotal)
	}
}

// Uncertain originals: an unknown approval does not block the undo, but
// only its safe inverses are planned, after checking the current state.
func TestThePlanTakesOnlySafeInversesOfUncertainOutcomes(t *testing.T) {
	f := newFixture(t)
	moved := f.fake.PutFile(drive, "/d/F/a.txt", []byte("a")) // the move landed
	f.fake.PutFile(drive, "/d/x.md", []byte("x"))
	id, _ := f.fake.FileID(drive, "/d/x.md")
	key, _ := ocisclient.TrashKey(id)
	if err := f.env.Files.Delete(bg, f.env.Creds, drive, "/d/x.md"); err != nil {
		t.Fatal(err)
	}
	j := f.start(store.TriggerChat, "")
	recs := []tools.ItemRecord{
		{ID: "1", Op: "mkdir", Path: "/d/F", Status: tools.ItemDone},
		{ID: "2", Op: "move", From: "/d/a.txt", To: "/d/F/a.txt", ETagBefore: moved, Status: tools.ItemUnknown},
		{ID: "3", Op: "trash", Path: "/d/x.md", TrashKey: key, Status: tools.ItemUnknown},
	}
	j.record("files.reorganize", `{"base":"/d","items":[{"id":"1","op":"mkdir","path":"/d/F"},{"id":"2","op":"move","from":"/d/a.txt","to":"/d/F/a.txt"},{"id":"3","op":"trash","path":"/d/x.md"}]}`,
		store.ApprovalUnknown, outcome("unknown", recs))
	j.run("files.write_new", `{"path":"/d/sure.md","content":"c"}`)
	unknownWrite := j.record("files.write_new", `{"path":"/d/maybe.md","content":"c"}`, store.ApprovalUnknown,
		outcome("unknown", []tools.ItemRecord{{ID: "1", Op: tools.OpWriteNew, Path: "/d/maybe.md", Status: tools.ItemUnknown}}))
	_ = unknownWrite
	j.end(store.JobSucceeded)
	p := f.plan(j.claim.Job.ID, "")
	if got := ops(items(t, p)); got != "trash:/d/sure.md restore:/d/x.md move:/d/F/a.txt>/d/a.txt" {
		t.Fatalf("plan = %s", got)
	}
	want := "write_new:/d/maybe.md=" + tools.CannotUncertain + " mkdir:/d/F=" + tools.CannotUncertain
	if got := reasons(p); got != want {
		t.Fatalf("cannot = %s\nwant     %s", got, want)
	}
	// once the move is no longer confirmed, it is left out too
	f.fake.PutFile(drive, "/d/F/a.txt", []byte("someone else's"))
	p = f.plan(j.claim.Job.ID, "")
	if got := ops(items(t, p)); got != "trash:/d/sure.md restore:/d/x.md" {
		t.Fatalf("plan = %s", got)
	}
}

// Undoing again: done records of earlier undo jobs count as already undone;
// a rejected, a partly approved and a cancelled undo block nothing else.
func TestThePlanAfterPartialRejectedAndCancelledUndos(t *testing.T) {
	f := newFixture(t)
	j := f.start(store.TriggerChat, "")
	a1 := j.run("files.write_new", `{"path":"/d1.md","content":"1"}`)
	a2 := j.run("files.write_new", `{"path":"/d2.md","content":"2"}`)
	j.end(store.JobSucceeded)
	orig := j.claim.Job.ID

	// a rejected undo
	r := f.start(store.TriggerUndo, orig)
	p := f.plan(orig, r.claim.Job.ID)
	r.record(tools.UndoTool, string(p.Args), store.ApprovalRejected, nil)
	r.end(store.JobSucceeded)
	// a cancelled undo that never got an approval
	c := f.start(store.TriggerUndo, orig)
	c.end(store.JobCancelled)
	if got := ops(items(t, f.plan(orig, ""))); got != "trash:/d2.md trash:/d1.md" {
		t.Fatalf("after rejected and cancelled undos: %s", got)
	}

	// a partly approved undo that reversed only d2
	u := f.start(store.TriggerUndo, orig)
	p = f.plan(orig, u.claim.Job.ID)
	sub, err := tools.NewUndo().(tools.Subsetter).Subset(p.Args, []string{"u1"})
	if err != nil {
		t.Fatal(err)
	}
	res := f.execute(Plan{Args: sub})
	u.record(tools.UndoTool, string(p.Args), store.ApprovalExecuted, outcome("done", res.Items))
	u.end(store.JobSucceeded)
	if res.Items[0].Ref != a2.ID+"/1" {
		t.Fatalf("ref = %s", res.Items[0].Ref)
	}

	src := f.load(orig, "")
	if src.Candidates() != 1 {
		t.Fatalf("candidates = %d", src.Candidates())
	}
	p = f.plan(orig, "")
	if got := ops(items(t, p)); got != "trash:/d1.md" || items(t, p)[0].Ref != a1.ID+"/1" {
		t.Fatalf("plan = %s", got)
	}
	if got := reasons(p); got != "write_new:/d2.md="+tools.CannotUndone {
		t.Fatalf("cannot = %s", got)
	}
}

func TestJobsMadeBeforeUndoExistedCannotBeUndone(t *testing.T) {
	f := newFixture(t)
	j := f.start(store.TriggerChat, "")
	j.record("files.delete", `{"path":"/old.md"}`, store.ApprovalExecuted, []byte(`{"outcome":"done","result":{"summary":"deleted the item (moved to the trash)"}}`))
	j.record("files.move", `{"from":"/a","to":"/b"}`, store.ApprovalFailed, []byte(`{"outcome":"failed","reason":"x"}`))
	j.end(store.JobSucceeded)
	src := f.load(j.claim.Job.ID, "")
	if src.Candidates() != 0 || src.Legacy() != 1 {
		t.Fatalf("candidates = %d, legacy = %d", src.Candidates(), src.Legacy())
	}
	p := f.plan(j.claim.Job.ID, "")
	if p.Args != nil || p.Items != 0 {
		t.Fatalf("args = %s", p.Args)
	}
	if got := reasons(p); got != "delete:/old.md="+tools.CannotLegacy {
		t.Fatalf("cannot = %s", got)
	}
}

func TestLoadRefusesLiveAndUndoJobs(t *testing.T) {
	f := newFixture(t)
	live := f.start(store.TriggerChat, "")
	err := f.st.View(bg, func(tx store.Tx) error { _, err := Load(tx, user, live.claim.Job.ID, ""); return err })
	if err != ErrNotEnded {
		t.Fatalf("live: %v", err)
	}
	live.end(store.JobSucceeded)
	u := f.start(store.TriggerUndo, live.claim.Job.ID)
	u.end(store.JobSucceeded)
	err = f.st.View(bg, func(tx store.Tx) error { _, err := Load(tx, user, u.claim.Job.ID, ""); return err })
	if err != ErrNotUndoable {
		t.Fatalf("undo job: %v", err)
	}
}

// done returns the statuses of the result's items.
func statuses(res tools.Result) string {
	var b []string
	for _, r := range res.Items {
		b = append(b, r.ID+"="+r.Status)
	}
	return strings.Join(b, " ")
}

func (f *fixture) content(p string) string {
	f.t.Helper()
	data, _, ok := f.fake.File(drive, p)
	if !ok {
		return "<gone>"
	}
	return string(data)
}

// A delete (or a reorganize trash) confirmed only by a reconcile has no
// trash key and settles minutes after the DELETE: its entry is found from
// the approval's decision on, not from its settling.
func TestARestoreFindsTheEntryOfADeleteConfirmedLater(t *testing.T) {
	f := newFixture(t)
	f.fake.PutFile(drive, "/d/x.md", []byte("x"))
	f.fake.PutFile(drive, "/d/y.md", []byte("y"))
	ex, _ := f.fake.ETag(drive, "/d/x.md")
	ey, _ := f.fake.ETag(drive, "/d/y.md")
	j := f.start(store.TriggerChat, "")
	gone := func(p string) func() {
		return func() {
			if err := f.env.Files.Delete(bg, f.env.Creds, drive, p); err != nil {
				t.Fatal(err)
			}
			f.tick(3 * time.Minute) // the reconcile settles it later
		}
	}
	j.recordAs("c1", "files.delete", `{"path":"/d/x.md"}`, store.ApprovalExecuted, outcome("done", []tools.ItemRecord{
		{ID: "1", Op: tools.OpDelete, Path: "/d/x.md", ETagBefore: ex, Status: tools.ItemDone, Observed: true}}), gone("/d/x.md"))
	j.recordAs("c2", "files.reorganize", `{"base":"/d","items":[{"id":"1","op":"trash","path":"/d/y.md"}]}`, store.ApprovalExecuted,
		outcome("done", []tools.ItemRecord{{ID: "1", Op: "trash", Path: "/d/y.md", ETagBefore: ey, Status: tools.ItemDone, Observed: true}}), gone("/d/y.md"))
	j.end(store.JobSucceeded)
	p := f.plan(j.claim.Job.ID, "")
	if got := ops(items(t, p)); got != "restore:/d/y.md restore:/d/x.md" {
		t.Fatalf("plan = %s (cannot %s)", got, reasons(p))
	}
	f.execute(p)
	if f.content("/d/x.md") != "x" || f.content("/d/y.md") != "y" {
		t.Fatal("not restored")
	}
}

func TestFindTrashTakesTheNewestEntrySinceTheBound(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	list := []ocisclient.TrashItem{
		{Key: "old", OriginalPath: "/a", DeletedAt: t0.Add(-time.Hour)},
		{Key: "k1", OriginalPath: "/a", DeletedAt: t0.Add(2 * time.Minute)},
		{Key: "k2", OriginalPath: "/a", DeletedAt: t0.Add(4 * time.Minute)},
		{Key: "b", OriginalPath: "/b", DeletedAt: t0.Add(4 * time.Minute)},
	}
	if got := findTrash(list, "/a", t0); got != "k2" {
		t.Fatalf("newest = %q", got)
	}
	if got := findTrash(list[:1], "/a", t0); got != "" {
		t.Fatalf("an entry from before the approval = %q", got)
	}
	tie := append(list, ocisclient.TrashItem{Key: "k3", OriginalPath: "/a", DeletedAt: t0.Add(4 * time.Minute)})
	if got := findTrash(tie, "/a", t0); got != "" {
		t.Fatalf("two newest = %q", got)
	}
}

// Several changes of one item in one job collapse into one net inverse,
// bound to the item's current state.
func TestAChainOfChangesToOneItemIsUndoneAsAWhole(t *testing.T) {
	t.Run("write_new then overwrite: trash", func(t *testing.T) {
		f := newFixture(t)
		j := f.start(store.TriggerChat, "")
		w := j.run("files.write_new", `{"path":"/a.txt","content":"one"}`)
		o := j.run("files.overwrite", `{"path":"/a.txt","content":"two"}`)
		j.end(store.JobSucceeded)
		p := f.plan(j.claim.Job.ID, "")
		got := items(t, p)
		if ops(got) != "trash:/a.txt" || got[0].Ref != o.ID+"/1" || len(got[0].Also) != 1 || got[0].Also[0] != w.ID+"/1" {
			t.Fatalf("plan = %s %+v (cannot %s)", ops(got), got, reasons(p))
		}
		if res := f.execute(p); statuses(res) != "u1=done" || f.content("/a.txt") != "<gone>" {
			t.Fatalf("undo = %s, file %s", statuses(res), f.content("/a.txt"))
		}
		if src := f.load(j.claim.Job.ID, ""); src.Candidates() != 2 {
			t.Fatalf("candidates = %d", src.Candidates())
		}
	})
	t.Run("two overwrites: the version before the first", func(t *testing.T) {
		f := newFixture(t)
		f.fake.PutFile(drive, "/o.md", []byte("original"))
		j := f.start(store.TriggerChat, "")
		j.run("files.overwrite", `{"path":"/o.md","content":"first"}`)
		j.run("files.overwrite", `{"path":"/o.md","content":"second"}`)
		j.end(store.JobSucceeded)
		p := f.plan(j.claim.Job.ID, "")
		if got := ops(items(t, p)); got != "restore_version:/o.md" {
			t.Fatalf("plan = %s (cannot %s)", got, reasons(p))
		}
		if res := f.execute(p); statuses(res) != "u1=done" || f.content("/o.md") != "original" {
			t.Fatalf("undo = %s, file %q", statuses(res), f.content("/o.md"))
		}
	})
	t.Run("a to b to c: one move back", func(t *testing.T) {
		f := newFixture(t)
		f.fake.PutFile(drive, "/a.txt", []byte("a"))
		j := f.start(store.TriggerChat, "")
		j.run("files.move", `{"from":"/a.txt","to":"/b.txt"}`)
		j.run("files.move", `{"from":"/b.txt","to":"/c.txt"}`)
		j.end(store.JobSucceeded)
		p := f.plan(j.claim.Job.ID, "")
		if got := ops(items(t, p)); got != "move:/c.txt>/a.txt" {
			t.Fatalf("plan = %s (cannot %s)", got, reasons(p))
		}
		if res := f.execute(p); statuses(res) != "u1=done" || f.content("/a.txt") != "a" {
			t.Fatalf("undo = %s", statuses(res))
		}
	})
	t.Run("overwrite, move, delete: restore to the old path, then the version", func(t *testing.T) {
		f := newFixture(t)
		f.fake.PutFile(drive, "/o.md", []byte("original"))
		j := f.start(store.TriggerChat, "")
		j.run("files.overwrite", `{"path":"/o.md","content":"agent"}`)
		j.run("files.move", `{"from":"/o.md","to":"/p.md"}`)
		j.run("files.delete", `{"path":"/p.md"}`)
		j.end(store.JobSucceeded)
		p := f.plan(j.claim.Job.ID, "")
		if got := ops(items(t, p)); got != "restore:/o.md restore_version:/o.md" {
			t.Fatalf("plan = %s (cannot %s)", got, reasons(p))
		}
		if res := f.execute(p); statuses(res) != "u1=done u2=done" || f.content("/o.md") != "original" || f.content("/p.md") != "<gone>" {
			t.Fatalf("undo = %s, file %q", statuses(res), f.content("/o.md"))
		}
	})
	t.Run("written then deleted by the task: nothing to do", func(t *testing.T) {
		f := newFixture(t)
		j := f.start(store.TriggerChat, "")
		j.run("files.write_new", `{"path":"/t.md","content":"tmp"}`)
		j.run("files.delete", `{"path":"/t.md"}`)
		j.end(store.JobSucceeded)
		p := f.plan(j.claim.Job.ID, "")
		if p.Args != nil || reasons(p) != "delete:/t.md="+tools.CannotRemovedAgain+" write_new:/t.md="+tools.CannotRemovedAgain {
			t.Fatalf("plan %s, cannot %s", p.Args, reasons(p))
		}
		if n := f.load(j.claim.Job.ID, "").Candidates(); n != 0 {
			t.Fatalf("candidates = %d", n)
		}
	})
}

// A moved folder with changes below it: the folder goes back first (bound
// to its current state, which the job's own changes below moved), then the
// changes below at their paths in the old place.
func TestAMovedFolderWithChangesBelowIt(t *testing.T) {
	f := newFixture(t)
	f.fake.PutFile(drive, "/F/x.md", []byte("x"))
	j := f.start(store.TriggerChat, "")
	j.run("files.move", `{"from":"/F","to":"/G"}`)
	j.run("files.overwrite", `{"path":"/G/x.md","content":"agent"}`)
	j.run("files.write_new", `{"path":"/G/y.md","content":"new"}`)
	j.end(store.JobSucceeded)
	p := f.plan(j.claim.Job.ID, "")
	if got := ops(items(t, p)); got != "move:/G>/F trash:/F/y.md restore_version:/F/x.md" {
		t.Fatalf("plan = %s (cannot %s)", got, reasons(p))
	}
	if res := f.execute(p); statuses(res) != "u1=done u2=done u3=done" {
		t.Fatalf("undo = %s %+v", statuses(res), res.Items)
	}
	if f.content("/F/x.md") != "x" || f.content("/F/y.md") != "<gone>" || f.content("/G/x.md") != "<gone>" {
		t.Fatalf("state: x %q y %q", f.content("/F/x.md"), f.content("/F/y.md"))
	}
}

// Within a job the calls ran in their call order (c<N>), whatever the
// settle times say (an unknown outcome settles at its reconcile).
func TestTheChangesOfAJobAreOrderedByCall(t *testing.T) {
	f := newFixture(t)
	f.fake.PutFile(drive, "/c.txt", []byte("a")) // the state after both moves
	e, _ := f.fake.ETag(drive, "/c.txt")
	j := f.start(store.TriggerChat, "")
	// c2 settles first, c1 (unknown, reconciled later) after it
	j.recordAs("c2", "files.move", `{"from":"/b.txt","to":"/c.txt"}`, store.ApprovalExecuted, outcome("done", []tools.ItemRecord{
		{ID: "1", Op: tools.OpMove, From: "/b.txt", To: "/c.txt", ETagBefore: e, ETagAfter: e, Status: tools.ItemDone}}), nil)
	j.recordAs("c1", "files.move", `{"from":"/a.txt","to":"/b.txt"}`, store.ApprovalUnknown, outcome("unknown", []tools.ItemRecord{
		{ID: "1", Op: tools.OpMove, From: "/a.txt", To: "/b.txt", ETagBefore: e, Status: tools.ItemUnknown}}), nil)
	j.end(store.JobSucceeded)
	if got := ops(items(t, f.plan(j.claim.Job.ID, ""))); got != "move:/c.txt>/a.txt" {
		t.Fatalf("plan = %s", got)
	}
}

// An approval still executing (its outcome being reconciled) is listed as
// uncertain, never dropped.
func TestAnExecutingApprovalIsListedAsUncertain(t *testing.T) {
	f := newFixture(t)
	j := f.start(store.TriggerChat, "")
	j.recordAs("c1", "files.write_new", `{"path":"/w.md","content":"c"}`, store.ApprovalExecuting, nil, nil)
	j.end(store.JobSucceeded)
	if got := reasons(f.plan(j.claim.Job.ID, "")); got != "write_new:/w.md="+tools.CannotUncertain {
		t.Fatalf("cannot = %s", got)
	}
}

// A copied folder: trashed while it is as the copy left it, else kept with
// an accurate reason.
func TestACopiedFolder(t *testing.T) {
	f := newFixture(t)
	f.fake.PutFile(drive, "/S/a.md", []byte("a"))
	j := f.start(store.TriggerChat, "")
	j.run("files.copy", `{"from":"/S","to":"/C"}`)
	j.run("files.copy", `{"from":"/S","to":"/D"}`)
	j.end(store.JobSucceeded)
	f.fake.PutFile(drive, "/D/new.md", []byte("the user's"))
	p := f.plan(j.claim.Job.ID, "")
	if got := ops(items(t, p)); got != "trash:/C" {
		t.Fatalf("plan = %s", got)
	}
	if got := reasons(p); got != "copy:/S="+tools.CannotFolderChanged {
		t.Fatalf("cannot = %s", got)
	}
	if res := f.execute(p); statuses(res) != "u1=done" {
		t.Fatalf("undo = %s", statuses(res))
	}
}

// The plan's arguments stay within the size files.undo accepts; the
// changes that do not fit are listed as too many.
func TestThePlanIsCappedBySize(t *testing.T) {
	f := newFixture(t)
	dir := "/" + strings.Repeat("long-folder-name/", 50)
	j := f.start(store.TriggerChat, "")
	n := 400
	var recs []tools.ItemRecord
	var args []string
	for i := 0; i < n; i++ {
		p := dir + "f" + strconv.Itoa(i) + ".md"
		e := f.fake.PutFile(drive, p, []byte("x"))
		recs = append(recs, tools.ItemRecord{ID: strconv.Itoa(i + 1), Op: "trash", Path: p, ETagBefore: e, Status: tools.ItemDone})
		args = append(args, `{"id":"`+strconv.Itoa(i+1)+`","op":"trash","path":"`+p+`"}`)
		if err := f.env.Files.Delete(bg, f.env.Creds, drive, p); err != nil {
			t.Fatal(err)
		}
	}
	j.record("files.reorganize", `{"base":"/","items":[`+strings.Join(args, ",")+`]}`, store.ApprovalExecuted, outcome("done", recs))
	j.end(store.JobSucceeded)
	p := f.plan(j.claim.Job.ID, "")
	if len(p.Args) > tools.MaxUndoArgsBytes || p.Items == 0 || p.Items == n {
		t.Fatalf("args %d bytes, %d items", len(p.Args), p.Items)
	}
	if p.CannotTotal != n-p.Items || p.Cannot[0].Reason != tools.CannotTooMany {
		t.Fatalf("cannot %d (%s)", p.CannotTotal, p.Cannot[0].Reason)
	}
	if _, err := tools.NewUndo().Prepare(bg, f.env, p.Args); err != nil {
		t.Fatalf("prepare: %v", err)
	}
}

// Load reads every settled approval of the job, not only the first page.
func TestLoadReadsEveryApproval(t *testing.T) {
	f := newFixture(t)
	j := f.start(store.TriggerChat, "")
	for i := 0; i < 520; i++ {
		j.recordAs("c"+strconv.Itoa(i), "files.write_new", `{"path":"/w`+strconv.Itoa(i)+`.md","content":"c"}`, store.ApprovalExecuted,
			outcome("done", []tools.ItemRecord{{ID: "1", Op: tools.OpWriteNew, Path: "/w" + strconv.Itoa(i) + ".md", ETagAfter: `"e"`, Status: tools.ItemDone}}), nil)
	}
	j.end(store.JobSucceeded)
	if src := f.load(j.claim.Job.ID, ""); len(src.Approvals) != 520 || src.Candidates() != 520 {
		t.Fatalf("approvals = %d, candidates %d", len(src.Approvals), src.Candidates())
	}
}

// When no change could be checked (an outage), the plan says so.
func TestAPlanWhoseChecksAllFailedSaysSo(t *testing.T) {
	f := newFixture(t)
	j := f.start(store.TriggerChat, "")
	j.run("files.write_new", `{"path":"/w.md","content":"c"}`)
	j.end(store.JobSucceeded)
	f.fake.Fail("PROPFIND", "/remote.php/dav/spaces/"+drive+"/w.md", 503, 10)
	p := f.plan(j.claim.Job.ID, "")
	if p.Args != nil || !p.Unchecked || reasons(p) != "write_new:/w.md="+tools.CannotUnchecked {
		t.Fatalf("plan %s unchecked %v cannot %s", p.Args, p.Unchecked, reasons(p))
	}
}
