package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/owncloud/ocis-agent/backend/internal/ocisclient"
)

const undoJob = "01JABCDEFGHJKMNPQRSTVWXYZ0"

// ref is the ref of item id of an original approval.
func ref(id string) string { return "01JAPPRVXX0000000000000000/" + id }

// afterTidy is the state after tidyArgs ran: the invoice moved into a new
// folder and setup.exe in the trash. It returns the fixture, the trash key
// of setup.exe and the ETag of the moved invoice.
func afterTidy(t *testing.T) (fixture, string, string) {
	t.Helper()
	f := tidyFixture(t)
	canon, info, _ := prepareReorg(t, f, tidyArgs)
	res, err := NewReorganize().Execute(bg, f.env, canon, info)
	if err != nil || statuses(res.Items) != "1=done 2=done 3=done" {
		t.Fatalf("tidy = %+v %v", res.Items, err)
	}
	inv, _ := f.fake.ETag(testDrive, "/Downloads/Invoices/inv-0425.pdf")
	return f, res.Items[2].TrashKey, inv
}

// undoArgs is the undo of the tidy, newest first: restore setup.exe, move
// the invoice back, trash the folder if empty.
func undoArgs(key, inv string) string {
	return fmt.Sprintf(`{"job":%q,"items":[
 {"id":"u1","ref":%q,"op":"restore","key":%q,"path":"/Downloads/setup.exe"},
 {"id":"u2","ref":%q,"op":"move","from":"/Downloads/Invoices/inv-0425.pdf","to":"/Downloads/inv-0425.pdf","etag":%q},
 {"id":"u3","ref":%q,"op":"trash","path":"/Downloads/Invoices","if_empty":true}]}`,
		undoJob, ref("3"), key, ref("2"), inv, ref("1"))
}

func prepareUndo(t *testing.T, f fixture, args string) (json.RawMessage, ExecInfo, Prepared) {
	t.Helper()
	canon, err := Canonicalize(json.RawMessage(args))
	if err != nil {
		t.Fatal(err)
	}
	p, err := NewUndo().Prepare(bg, f.env, canon)
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	return canon, ExecInfo{IdemKey: "k", TargetETag: p.TargetETag}, p
}

func TestUndoParseRefusals(t *testing.T) {
	f := newFixture(t)
	item := func(s string) string { return fmt.Sprintf(`{"job":%q,"items":[%s]}`, undoJob, s) }
	r := ref("1")
	for name, args := range map[string]string{
		"no items":           fmt.Sprintf(`{"job":%q,"items":[]}`, undoJob),
		"bad job":            `{"job":"x","items":[{"id":"u1","ref":"` + r + `","op":"trash","path":"/a","etag":"\"e\""}]}`,
		"bad ref":            item(`{"id":"u1","ref":"x","op":"trash","path":"/a","etag":"\"e\""}`),
		"repeated ref":       item(`{"id":"u1","ref":"` + r + `","op":"trash","path":"/a","etag":"\"e\""},{"id":"u2","ref":"` + r + `","op":"trash","path":"/b","etag":"\"e\""}`),
		"unknown op":         item(`{"id":"u1","ref":"` + r + `","op":"mkdir","path":"/a"}`),
		"trash without etag": item(`{"id":"u1","ref":"` + r + `","op":"trash","path":"/a"}`),
		"trash with both":    item(`{"id":"u1","ref":"` + r + `","op":"trash","path":"/a","etag":"\"e\"","if_empty":true}`),
		"if_empty false":     item(`{"id":"u1","ref":"` + r + `","op":"trash","path":"/a","if_empty":false}`),
		"move without etag":  item(`{"id":"u1","ref":"` + r + `","op":"move","from":"/a","to":"/b"}`),
		"move with a key":    item(`{"id":"u1","ref":"` + r + `","op":"move","from":"/a","to":"/b","etag":"\"e\"","key":"k"}`),
		"restore bad key":    item(`{"id":"u1","ref":"` + r + `","op":"restore","key":"a/b","path":"/a"}`),
		"restore a root":     item(`{"id":"u1","ref":"` + r + `","op":"restore","key":"k","path":"/"}`),
		"reserved":           item(`{"id":"u1","ref":"` + r + `","op":"restore","key":"k","path":"/.ocis-agent/memory/x.md"}`),
		"version of another": item(`{"id":"u1","ref":"` + r + `","op":"restore_version","path":"/a","file_id":"drive1!n1","version":"n2.REV.2026-01-01T00:00:00.000000000Z","etag":"\"e\""}`),
		"version bad id":     item(`{"id":"u1","ref":"` + r + `","op":"restore_version","path":"/a","file_id":"n1","version":"n1.REV.x","etag":"\"e\""}`),
		"etag with newline":  item(`{"id":"u1","ref":"` + r + `","op":"trash","path":"/a","etag":"\"e\n\""}`),
		"unknown field":      item(`{"id":"u1","ref":"` + r + `","op":"trash","path":"/a","etag":"\"e\"","x":1}`),
	} {
		t.Run(name, func(t *testing.T) {
			_, err := NewUndo().Prepare(bg, f.env, json.RawMessage(args))
			if !errors.Is(err, ErrInvalidArgs) && !errors.Is(err, ErrRefused) {
				t.Fatalf("err = %v, want a refusal", err)
			}
			if _, err := NewUndo().Execute(bg, f.env, json.RawMessage(args), ExecInfo{}); !errors.Is(err, ErrInvalidArgs) && !errors.Is(err, ErrRefused) {
				t.Fatalf("Execute err = %v, want the same refusal", err)
			}
		})
	}
}

func TestUndoIsAnInternalMultiRequestToolWithItems(t *testing.T) {
	u := NewUndo()
	if !IsInternal(u) || !IsMultiRequest(u) {
		t.Fatal("files.undo must be internal and multi-request")
	}
	if _, ok := u.(Subsetter); !ok {
		t.Fatal("files.undo must allow partial approval")
	}
	if _, ok := u.(Reconciler); !ok {
		t.Fatal("files.undo must reconcile")
	}
	reg, err := NewDefault()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := reg.Get(UndoTool); !ok {
		t.Fatal("files.undo must be registered (the executor runs it)")
	}
	for _, s := range reg.Specs() {
		if s.Name == UndoTool {
			t.Fatal("files.undo must never be in the model-facing specs")
		}
	}
	for _, n := range reg.ModelNames() {
		if n == UndoTool {
			t.Fatal("a skill must never be able to name files.undo")
		}
	}
	if u.Risk(json.RawMessage(`{"items":[{"op":"move"},{"op":"restore"}]}`)) != RiskWrite ||
		u.Risk(json.RawMessage(`{"items":[{"op":"move"},{"op":"trash"}]}`)) != RiskDestructive ||
		u.Risk(json.RawMessage(`{"items":[{"op":"restore_version"}]}`)) != RiskDestructive ||
		u.Risk(json.RawMessage(`x`)) != RiskDestructive {
		t.Fatal("risk: destructive with a trash or a version restore, else write")
	}
}

func TestUndoPrepareBuildsTheTreesOfTheRestore(t *testing.T) {
	f, key, inv := afterTidy(t)
	_, _, p := prepareUndo(t, f, undoArgs(key, inv))
	var doc UndoPreview
	if err := json.Unmarshal(p.Preview, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Action != "undo" || doc.Job != undoJob || doc.Base != "/Downloads" ||
		doc.Counts != (UndoCounts{Trash: 1, Move: 1, Restore: 1}) || len(doc.Items) != 3 || doc.CannotUndo == nil {
		t.Fatalf("preview = %s", p.Preview)
	}
	if doc.Items[0].Op != "restore" || doc.Items[0].Kind != "file" || doc.Items[2].Kind != "folder" {
		t.Fatalf("items = %+v", doc.Items)
	}
	nodes := func(ns []ReorgNode) string {
		var b []string
		for _, n := range ns {
			b = append(b, n.Path+":"+n.Op)
		}
		return strings.Join(b, " ")
	}
	if got := nodes(doc.Before); got != "/Downloads: /Downloads/Invoices:trash /Downloads/Invoices/inv-0425.pdf:move" {
		t.Errorf("before = %s", got)
	}
	if got := nodes(doc.After); got != "/Downloads: /Downloads/inv-0425.pdf:move /Downloads/setup.exe:restore" {
		t.Errorf("after = %s", got)
	}
	if p.TargetETag != "" {
		t.Errorf("the item ETags are in the arguments, not the target: %q", p.TargetETag)
	}
}

func TestWithCannotUndoAddsTheServersList(t *testing.T) {
	f, key, inv := afterTidy(t)
	_, _, p := prepareUndo(t, f, undoArgs(key, inv))
	out, err := WithCannotUndo(p.Preview, []CannotUndo{{ID: "4", Op: "write_new", Path: "/Downloads/n.md", Reason: CannotChanged}}, 3)
	if err != nil {
		t.Fatal(err)
	}
	var doc UndoPreview
	if err := json.Unmarshal(out, &doc); err != nil || len(doc.CannotUndo) != 1 || doc.CannotUndoTotal != 3 || len(doc.Items) != 3 {
		t.Fatalf("preview = %s %v", out, err)
	}
	if _, err := WithCannotUndo(json.RawMessage(`{"action":"reorganize"}`), nil, 0); err == nil {
		t.Fatal("only an undo preview takes the list")
	}
}

func TestUndoReversesATidy(t *testing.T) {
	f, key, inv := afterTidy(t)
	canon, info, _ := prepareUndo(t, f, undoArgs(key, inv))
	res, err := NewUndo().Execute(bg, f.env, canon, info)
	if err != nil || statuses(res.Items) != "u1=done u2=done u3=done" {
		t.Fatalf("undo = %+v %v", res.Items, err)
	}
	if data, _, ok := f.fake.File(testDrive, "/Downloads/setup.exe"); !ok || string(data) != "binary" {
		t.Fatal("setup.exe was not restored")
	}
	if e, ok := f.fake.ETag(testDrive, "/Downloads/inv-0425.pdf"); !ok || e != inv {
		t.Fatal("the invoice was not moved back")
	}
	if _, ok := f.fake.ETag(testDrive, "/Downloads/Invoices"); ok {
		t.Fatal("the emptied folder was not trashed")
	}
	if res.Items[0].Ref != ref("3") || res.Items[0].TrashKey != key || res.Items[0].Path != "/Downloads/setup.exe" {
		t.Fatalf("record = %+v", res.Items[0])
	}
	if !strings.HasPrefix(res.Summary, "undone: 3 of 3 items done") {
		t.Fatalf("summary = %q", res.Summary)
	}
}

func TestUndoKeepsAFolderThatIsNotEmptyAtExecution(t *testing.T) {
	f, key, inv := afterTidy(t)
	canon, info, _ := prepareUndo(t, f, undoArgs(key, inv))
	f.put("/Downloads/Invoices/mine.pdf", "the user's") // after the approval
	res, err := NewUndo().Execute(bg, f.env, canon, info)
	if err != nil || statuses(res.Items) != "u1=done u2=done u3=skipped" || res.Items[2].Reason != reasonItemNotEmpty {
		t.Fatalf("undo = %+v %v", res.Items, err)
	}
	if _, ok := f.fake.ETag(testDrive, "/Downloads/Invoices/mine.pdf"); !ok {
		t.Fatal("the user's file must stay")
	}
}

func TestUndoSkipsWhatChangedSinceAndWhatIsTaken(t *testing.T) {
	f, key, inv := afterTidy(t)
	canon, info, _ := prepareUndo(t, f, undoArgs(key, inv))
	f.put("/Downloads/setup.exe", "a new one")                  // the old path is taken
	f.put("/Downloads/Invoices/inv-0425.pdf", "edited invoice") // changed since
	res, err := NewUndo().Execute(bg, f.env, canon, info)
	if err != nil || statuses(res.Items) != "u1=failed u2=skipped u3=skipped" {
		t.Fatalf("undo = %+v %v", res.Items, err)
	}
	if res.Items[0].Reason != reasonItemDestExists || res.Items[1].Reason != reasonItemChanged || res.Items[2].Reason != reasonItemNotEmpty {
		t.Fatalf("reasons = %+v", res.Items)
	}
	if tr := f.fake.Trash(testDrive); len(tr) != 1 || tr[0].Key != key {
		t.Fatalf("the trash item must stay: %+v", tr)
	}
}

func TestUndoTrashesAWrittenFileOnlyWhileItHasTheBoundETag(t *testing.T) {
	f := newFixture(t)
	etag := f.put("/docs/n.md", "agent")
	args := fmt.Sprintf(`{"job":%q,"items":[{"id":"u1","ref":%q,"op":"trash","path":"/docs/n.md","etag":%q}]}`, undoJob, ref("1"), etag)
	canon, info, _ := prepareUndo(t, f, args)
	f.put("/docs/n.md", "the user's edit")
	res, err := NewUndo().Execute(bg, f.env, canon, info)
	if err != nil || statuses(res.Items) != "u1=skipped" || res.Items[0].Reason != reasonItemChanged {
		t.Fatalf("undo = %+v %v", res.Items, err)
	}
	f2 := newFixture(t)
	etag = f2.put("/docs/n.md", "agent")
	args = fmt.Sprintf(`{"job":%q,"items":[{"id":"u1","ref":%q,"op":"trash","path":"/docs/n.md","etag":%q}]}`, undoJob, ref("1"), etag)
	canon, info, _ = prepareUndo(t, f2, args)
	if res, err := NewUndo().Execute(bg, f2.env, canon, info); err != nil || statuses(res.Items) != "u1=done" {
		t.Fatalf("undo = %+v %v", res.Items, err)
	}
	if _, ok := f2.fake.ETag(testDrive, "/docs/n.md"); ok {
		t.Fatal("not trashed")
	}
}

func TestUndoRestoresTheSupersededVersion(t *testing.T) {
	f := newFixture(t)
	f.put("/docs/a.md", "original")
	res, err := f.run(t, NewOverwrite(), `{"path":"/docs/a.md","content":"agent"}`)
	if err != nil {
		t.Fatal(err)
	}
	rec := res.Items[0]
	args := fmt.Sprintf(`{"job":%q,"items":[{"id":"u1","ref":%q,"op":"restore_version","path":"/docs/a.md","file_id":%q,"version":%q,"etag":%q}]}`,
		undoJob, ref("1"), rec.FileID, rec.Version, rec.ETagAfter)
	canon, info, p := prepareUndo(t, f, args)
	var doc UndoPreview
	if err := json.Unmarshal(p.Preview, &doc); err != nil || doc.Counts.RestoreVersion != 1 || doc.Base != "/docs" {
		t.Fatalf("preview = %s %v", p.Preview, err)
	}
	out, err := NewUndo().Execute(bg, f.env, canon, info)
	if err != nil || statuses(out.Items) != "u1=done" {
		t.Fatalf("undo = %+v %v", out.Items, err)
	}
	if data, _, _ := f.fake.File(testDrive, "/docs/a.md"); string(data) != "original" {
		t.Fatalf("content = %q", data)
	}
	// a second run finds the version consumed and the ETag moved: skipped
	if again, err := NewUndo().Execute(bg, f.env, canon, info); err != nil || statuses(again.Items) != "u1=skipped" {
		t.Fatalf("again = %+v %v", again.Items, err)
	}
}

func TestUndoSkipsTheDependantsOfARestoreThatDidNotHappen(t *testing.T) {
	f := newFixture(t)
	f.put("/X/a.txt", "a")
	moved := f.put("/Y/b.txt", "b")
	id, _ := f.fake.FileID(testDrive, "/X")
	key, _ := ocisclient.TrashKey(id)
	if err := f.env.Files.Delete(bg, f.env.Creds, testDrive, "/X"); err != nil {
		t.Fatal(err)
	}
	args := fmt.Sprintf(`{"job":%q,"items":[
 {"id":"u1","ref":%q,"op":"restore","key":%q,"path":"/X"},
 {"id":"u2","ref":%q,"op":"move","from":"/Y/b.txt","to":"/X/b.txt","etag":%q}]}`, undoJob, ref("2"), key, ref("1"), moved)
	canon, info, _ := prepareUndo(t, f, args)
	f.put("/X/other.txt", "taken") // the old folder exists again: the restore fails
	res, err := NewUndo().Execute(bg, f.env, canon, info)
	if err != nil || statuses(res.Items) != "u1=failed u2=skipped" || res.Items[1].Reason != reasonItemNoFolder {
		t.Fatalf("undo = %+v %v", res.Items, err)
	}
	// a selection keeping u2 without u1 is refused
	if _, err := NewUndo().(Subsetter).Subset(canon, []string{"u2"}); !errors.Is(err, ErrInconsistentSelection) {
		t.Fatalf("subset err = %v", err)
	}
	sub, err := NewUndo().(Subsetter).Subset(canon, []string{"u1"})
	if err != nil {
		t.Fatal(err)
	}
	if ids, _ := NewUndo().(Subsetter).ItemIDs(sub); strings.Join(ids, ",") != "u1" {
		t.Fatalf("subset ids = %v", ids)
	}
}

// A crash mid-undo: the restore's response was lost after oCIS applied it.
// Reconcile finds it done by the key of the item at its path and the rest
// not run yet (Retry); the resumed attempt takes it as observed and goes on.
func TestUndoReconcileAfterACrashMidUndo(t *testing.T) {
	f, key, inv := afterTidy(t)
	canon, info, _ := prepareUndo(t, f, undoArgs(key, inv))
	lost := f.fake.LoseResponse("MOVE", "/remote.php/dav/spaces/trash-bin/", 1)
	ctx, cancel := context.WithCancel(bg)
	go func() { <-lost; cancel() }()
	if res, err := NewUndo().Execute(ctx, f.env, canon, info); err == nil || len(res.Items) != 3 || res.Items[0].Status != ItemUnknown {
		t.Fatalf("Execute = %+v %v, want u1 unknown", res.Items, err)
	}
	r, err := NewUndo().(Reconciler).Reconcile(bg, f.env, canon, info)
	if err != nil || r.State != ReconRetry || statuses(r.Result.Items) != "u1=done u2=unknown u3=unknown" {
		t.Fatalf("reconcile = %v %+v %v", r.State, r.Result.Items, err)
	}
	resumed := info
	resumed.Resume = true
	res, err := NewUndo().Execute(bg, f.env, canon, resumed)
	if err != nil || statuses(res.Items) != "u1=done u2=done u3=done" || !res.Items[0].Observed || res.Items[1].Observed {
		t.Fatalf("resume = %+v %v", res.Items, err)
	}
}

func TestUndoReconcileVerdictsOfTheRestoreOps(t *testing.T) {
	t.Run("all done", func(t *testing.T) {
		f, key, inv := afterTidy(t)
		canon, info, _ := prepareUndo(t, f, undoArgs(key, inv))
		if _, err := NewUndo().Execute(bg, f.env, canon, info); err != nil {
			t.Fatal(err)
		}
		r, err := NewUndo().(Reconciler).Reconcile(bg, f.env, canon, info)
		if err != nil || r.State != ReconDone || statuses(r.Result.Items) != "u1=done u2=done u3=done" {
			t.Fatalf("%v %+v %v", r.State, r.Result.Items, err)
		}
	})
	t.Run("a different item at the restore path", func(t *testing.T) {
		f, key, inv := afterTidy(t)
		canon, info, _ := prepareUndo(t, f, undoArgs(key, inv))
		f.put("/Downloads/setup.exe", "other")
		r, err := NewUndo().(Reconciler).Reconcile(bg, f.env, canon, info)
		if err != nil || r.Result.Items[0].Status != ItemFailed {
			t.Fatalf("%v %+v %v", r.State, r.Result.Items, err)
		}
	})
	t.Run("a version restore", func(t *testing.T) {
		f := newFixture(t)
		f.put("/docs/a.md", "original")
		res, _ := f.run(t, NewOverwrite(), `{"path":"/docs/a.md","content":"agent"}`)
		rec := res.Items[0]
		args := fmt.Sprintf(`{"job":%q,"items":[{"id":"u1","ref":%q,"op":"restore_version","path":"/docs/a.md","file_id":%q,"version":%q,"etag":%q}]}`,
			undoJob, ref("1"), rec.FileID, rec.Version, rec.ETagAfter)
		canon, info, _ := prepareUndo(t, f, args)
		rc := NewUndo().(Reconciler)
		if r, err := rc.Reconcile(bg, f.env, canon, info); err != nil || r.State != ReconRetry {
			t.Fatalf("before: %v %v", r.State, err)
		}
		if _, err := NewUndo().Execute(bg, f.env, canon, info); err != nil {
			t.Fatal(err)
		}
		if r, err := rc.Reconcile(bg, f.env, canon, info); err != nil || r.State != ReconDone {
			t.Fatalf("after: %v %+v %v", r.State, r.Result.Items, err)
		}
	})
}

// An item may reverse several changes of the original (a collapsed chain):
// its other refs are "also", unique across the plan and kept in its record.
func TestUndoItemsCarryTheirOtherRefs(t *testing.T) {
	f := newFixture(t)
	f.fake.PutFile(testDrive, "/a.txt", []byte("a"))
	e, _ := f.fake.ETag(testDrive, "/a.txt")
	args := fmt.Sprintf(`{"job":%q,"items":[{"id":"u1","ref":%q,"also":[%q,%q],"op":"trash","path":"/a.txt","etag":%q}]}`,
		undoJob, ref("2"), ref("1"), ref("3"), e)
	canon, info, _ := prepareUndo(t, f, args)
	res, err := NewUndo().Execute(bg, f.env, canon, info)
	if err != nil || len(res.Items) != 1 || res.Items[0].Status != ItemDone {
		t.Fatalf("undo = %+v %v", res.Items, err)
	}
	if got := strings.Join(res.Items[0].Also, ","); got != ref("1")+","+ref("3") {
		t.Fatalf("also = %q", got)
	}
	for name, bad := range map[string]string{
		"also repeats the ref": fmt.Sprintf(`{"job":%q,"items":[{"id":"u1","ref":%q,"also":[%q],"op":"trash","path":"/a","etag":"\"e\""}]}`, undoJob, ref("1"), ref("1")),
		"also of another item": fmt.Sprintf(`{"job":%q,"items":[{"id":"u1","ref":%q,"op":"trash","path":"/a","etag":"\"e\""},{"id":"u2","ref":%q,"also":[%q],"op":"trash","path":"/b","etag":"\"e\""}]}`, undoJob, ref("1"), ref("2"), ref("1")),
		"bad also":             fmt.Sprintf(`{"job":%q,"items":[{"id":"u1","ref":%q,"also":["x"],"op":"trash","path":"/a","etag":"\"e\""}]}`, undoJob, ref("1")),
		"empty also":           fmt.Sprintf(`{"job":%q,"items":[{"id":"u1","ref":%q,"also":[],"op":"trash","path":"/a","etag":"\"e\""}]}`, undoJob, ref("1")),
	} {
		if _, err := NewUndo().Prepare(bg, f.env, json.RawMessage(bad)); !errors.Is(err, ErrInvalidArgs) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

// A plan within the argument limit always gets a preview: when its trees
// would be too large they are left out (trees_omitted), and the can't-undo
// list is cut to fit (its total still counts every entry).
func TestUndoPreviewAlwaysFitsAPlanWithinTheLimit(t *testing.T) {
	f := newFixture(t)
	deep := "/" + strings.Repeat("d", 200)
	for i := 0; i < 6; i++ {
		deep += "/" + strings.Repeat(string(rune('a'+i)), 200)
	}
	var items []string
	for i := 0; i < 200; i++ {
		// a distinct chain of 300 short folders each: the trees list every one
		p := fmt.Sprintf("/i%03d", i) + strings.Repeat("/s", 300) + "/f"
		items = append(items, fmt.Sprintf(`{"id":"u%d","ref":%q,"op":"trash","path":%q,"etag":"\"e\""}`, i+1, ref(fmt.Sprint(i+1)), p))
	}
	args := fmt.Sprintf(`{"job":%q,"items":[%s]}`, undoJob, strings.Join(items, ","))
	if len(args) > MaxUndoArgsBytes {
		t.Fatalf("test arguments too large: %d", len(args))
	}
	canon, err := Canonicalize(json.RawMessage(args))
	if err != nil {
		t.Fatal(err)
	}
	p, err := NewUndo().Prepare(bg, f.env, canon)
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	var cannot []CannotUndo
	for i := 0; i < MaxCannotUndo; i++ {
		cannot = append(cannot, CannotUndo{ID: "x", Op: "write_new", Path: deep + "/" + strings.Repeat("y", 2000), Reason: CannotChanged})
	}
	out, err := WithCannotUndo(p.Preview, cannot, 5000)
	if err != nil {
		t.Fatalf("with cannot: %v", err)
	}
	var doc UndoPreview
	if err := json.Unmarshal(out, &doc); err != nil || len(out) > maxPreviewBytes {
		t.Fatalf("preview %d bytes: %v", len(out), err)
	}
	if !doc.TreesOmitted || len(doc.Before) != 0 || len(doc.After) != 0 {
		t.Fatalf("trees omitted %v, %d and %d nodes", doc.TreesOmitted, len(doc.Before), len(doc.After))
	}
	if len(doc.Items) != 200 || doc.CannotUndoTotal != 5000 || len(doc.CannotUndo) == 0 || len(doc.CannotUndo) >= MaxCannotUndo {
		t.Fatalf("items %d, cannot %d of %d", len(doc.Items), len(doc.CannotUndo), doc.CannotUndoTotal)
	}
}
