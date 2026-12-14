package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/owncloud/ocis-agent/backend/internal/ocisclient"
)

const davBase = "/remote.php/dav/spaces/" + testDrive

const tidyArgs = `{"base":"/Downloads","items":[
 {"id":"1","op":"mkdir","path":"/Downloads/Invoices"},
 {"id":"2","op":"move","from":"/Downloads/inv-0425.pdf","to":"/Downloads/Invoices/inv-0425.pdf"},
 {"id":"3","op":"trash","path":"/Downloads/setup.exe"}]}`

func tidyFixture(t *testing.T) fixture {
	t.Helper()
	f := newFixture(t)
	f.put("/Downloads/inv-0425.pdf", "invoice")
	f.put("/Downloads/setup.exe", "binary")
	f.put("/Downloads/keep.txt", "keep")
	return f
}

// prepareReorg prepares args and returns the canonical args with the info
// Execute and Reconcile get.
func prepareReorg(t *testing.T, f fixture, args string) (json.RawMessage, ExecInfo, Prepared) {
	t.Helper()
	canon, err := Canonicalize(json.RawMessage(args))
	if err != nil {
		t.Fatal(err)
	}
	p, err := NewReorganize().Prepare(bg, f.env, canon)
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	return canon, ExecInfo{IdemKey: "k", TargetETag: p.TargetETag}, p
}

func statuses(items []ItemRecord) string {
	var b []string
	for _, it := range items {
		b = append(b, it.ID+"="+it.Status)
	}
	return strings.Join(b, " ")
}

func TestReorganizePrepareRefusals(t *testing.T) {
	f := tidyFixture(t)
	f.put("/Downloads/sub/x.txt", "x")
	f.put("/Downloads/Exists/y.txt", "y")
	f.put("/Other/z.txt", "z")
	f.put("/.ocis-agent/memory/profile.md", "m")
	many := make([]string, 501)
	for i := range many {
		many[i] = fmt.Sprintf(`{"id":"m%d","op":"mkdir","path":"/Downloads/d%d"}`, i, i)
	}
	cases := map[string]string{
		"escape from base":       `{"base":"/Downloads","items":[{"id":"1","op":"move","from":"/Downloads/keep.txt","to":"/Other/keep.txt"}]}`,
		"source outside base":    `{"base":"/Downloads","items":[{"id":"1","op":"trash","path":"/Other/z.txt"}]}`,
		"the base itself":        `{"base":"/Downloads","items":[{"id":"1","op":"trash","path":"/Downloads"}]}`,
		"dot-dot escape":         `{"base":"/Downloads","items":[{"id":"1","op":"trash","path":"/Downloads/../Other/z.txt"}]}`,
		"prefix but not inside":  `{"base":"/Down","items":[{"id":"1","op":"trash","path":"/Downloads/keep.txt"}]}`,
		"reserved base":          `{"base":"/.ocis-agent","items":[{"id":"1","op":"trash","path":"/.ocis-agent/memory"}]}`,
		"missing mkdir":          `{"base":"/Downloads","items":[{"id":"1","op":"move","from":"/Downloads/keep.txt","to":"/Downloads/New/keep.txt"}]}`,
		"mkdir after the move":   `{"base":"/Downloads","items":[{"id":"1","op":"move","from":"/Downloads/keep.txt","to":"/Downloads/New/keep.txt"},{"id":"2","op":"mkdir","path":"/Downloads/New"}]}`,
		"deep under a mkdir":     `{"base":"/Downloads","items":[{"id":"1","op":"mkdir","path":"/Downloads/New"},{"id":"2","op":"move","from":"/Downloads/keep.txt","to":"/Downloads/New/a/keep.txt"}]}`,
		"duplicate ids":          `{"base":"/Downloads","items":[{"id":"1","op":"mkdir","path":"/Downloads/A"},{"id":"1","op":"mkdir","path":"/Downloads/B"}]}`,
		"duplicate paths":        `{"base":"/Downloads","items":[{"id":"1","op":"trash","path":"/Downloads/keep.txt"},{"id":"2","op":"move","from":"/Downloads/keep.txt","to":"/Downloads/k.txt"}]}`,
		"duplicate targets":      `{"base":"/Downloads","items":[{"id":"1","op":"move","from":"/Downloads/keep.txt","to":"/Downloads/k.txt"},{"id":"2","op":"move","from":"/Downloads/setup.exe","to":"/Downloads/k.txt"}]}`,
		"too many items":         `{"base":"/Downloads","items":[` + strings.Join(many, ",") + `]}`,
		"no items":               `{"base":"/Downloads","items":[]}`,
		"case-variant keys":      `{"base":"/Downloads","items":[{"id":"1","ID":"2","op":"mkdir","path":"/Downloads/A"}]}`,
		"case-variant top keys":  `{"base":"/Downloads","Base":"/Other","items":[{"id":"1","op":"mkdir","path":"/Downloads/A"}]}`,
		"unknown op":             `{"base":"/Downloads","items":[{"id":"1","op":"copy","from":"/Downloads/keep.txt","to":"/Downloads/k.txt"}]}`,
		"field of another op":    `{"base":"/Downloads","items":[{"id":"1","op":"mkdir","path":"/Downloads/A","from":"/Downloads/keep.txt"}]}`,
		"empty unused field":     `{"base":"/Downloads","items":[{"id":"1","op":"mkdir","path":"/Downloads/A","to":""}]}`,
		"missing field":          `{"base":"/Downloads","items":[{"id":"1","op":"move","from":"/Downloads/keep.txt"}]}`,
		"unknown field":          `{"base":"/Downloads","items":[{"id":"1","op":"mkdir","path":"/Downloads/A","drive":"x"}]}`,
		"bad id":                 `{"base":"/Downloads","items":[{"id":"a:b","op":"mkdir","path":"/Downloads/A"}]}`,
		"long id":                `{"base":"/Downloads","items":[{"id":"12345678901234567","op":"mkdir","path":"/Downloads/A"}]}`,
		"missing source":         `{"base":"/Downloads","items":[{"id":"1","op":"trash","path":"/Downloads/nope.txt"}]}`,
		"existing target":        `{"base":"/Downloads","items":[{"id":"1","op":"move","from":"/Downloads/keep.txt","to":"/Downloads/setup.exe"}]}`,
		"existing mkdir":         `{"base":"/Downloads","items":[{"id":"1","op":"mkdir","path":"/Downloads/Exists"}]}`,
		"nested sources":         `{"base":"/Downloads","items":[{"id":"1","op":"move","from":"/Downloads/sub/x.txt","to":"/Downloads/x.txt"},{"id":"2","op":"trash","path":"/Downloads/sub"}]}`,
		"target inside a source": `{"base":"/Downloads","items":[{"id":"1","op":"move","from":"/Downloads/keep.txt","to":"/Downloads/sub/keep.txt"},{"id":"2","op":"trash","path":"/Downloads/sub"}]}`,
		"move into itself":       `{"base":"/Downloads","items":[{"id":"1","op":"move","from":"/Downloads/sub","to":"/Downloads/sub/deeper"}]}`,
		"target parent a file":   `{"base":"/Downloads","items":[{"id":"1","op":"move","from":"/Downloads/keep.txt","to":"/Downloads/setup.exe/keep.txt"}]}`,
		"base missing":           `{"base":"/Nope","items":[{"id":"1","op":"mkdir","path":"/Nope/A"}]}`,
		"base is a file":         `{"base":"/Downloads/keep.txt","items":[{"id":"1","op":"mkdir","path":"/Downloads/keep.txt/A"}]}`,
		"control character":      `{"base":"/Downloads","items":[{"id":"1","op":"mkdir","path":"/Downloads/A‮"}]}`,
		"not an object":          `[]`,
	}
	f.fake.ResetRequests()
	for name, args := range cases {
		_, err := NewReorganize().Prepare(bg, f.env, json.RawMessage(args))
		if !errors.Is(err, ErrInvalidArgs) && !errors.Is(err, ErrRefused) {
			t.Errorf("%s: Prepare = %v, want a refusal", name, err)
		}
	}
	if w := writeRequests(f.fake); len(w) != 0 {
		t.Fatalf("Prepare sent write requests: %v", w)
	}
}

func TestReorganizeExecuteRechecksThePureRules(t *testing.T) {
	f := tidyFixture(t)
	for _, args := range []string{
		`{"base":"/Downloads","items":[{"id":"1","op":"move","from":"/Downloads/keep.txt","to":"/Other/keep.txt"}]}`,
		`{"base":"/","items":[{"id":"1","op":"trash","path":"/.ocis-agent/memory"}]}`,
		`{"base":"/Downloads","items":[{"id":"1","op":"move","from":"/Downloads/keep.txt","to":"/Downloads/New/keep.txt"},{"id":"2","op":"mkdir","path":"/Downloads/New"}]}`,
	} {
		if _, err := NewReorganize().Execute(bg, f.env, json.RawMessage(args), ExecInfo{TargetETag: `{"1":"x"}`}); !errors.Is(err, ErrInvalidArgs) && !errors.Is(err, ErrRefused) {
			t.Errorf("Execute(%s) = %v, want a refusal", args, err)
		}
	}
	if w := writeRequests(f.fake); len(w) != 0 {
		t.Fatalf("refused calls sent write requests: %v", w)
	}
}

func TestReorganizeRiskIsTheHighestItem(t *testing.T) {
	tool := NewReorganize()
	if r := tool.Risk(json.RawMessage(tidyArgs)); r != RiskDestructive {
		t.Errorf("with a trash item: %s", r)
	}
	noTrash := `{"base":"/Downloads","items":[{"id":"1","op":"mkdir","path":"/Downloads/A"},{"id":"2","op":"move","from":"/Downloads/a","to":"/Downloads/A/a"}]}`
	if r := tool.Risk(json.RawMessage(noTrash)); r != RiskWrite {
		t.Errorf("without trash: %s", r)
	}
	for _, raw := range []string{"", "nope", `{"items":"x"}`} {
		if r := tool.Risk(json.RawMessage(raw)); r != RiskDestructive {
			t.Errorf("Risk(%q) = %s, want destructive (the worst case)", raw, r)
		}
	}
}

func TestReorganizePrepareBindsTheItemETagsAndBuildsBothTrees(t *testing.T) {
	f := tidyFixture(t)
	invETag, _ := f.fake.ETag(testDrive, "/Downloads/inv-0425.pdf")
	exeETag, _ := f.fake.ETag(testDrive, "/Downloads/setup.exe")
	canon, info, p := prepareReorg(t, f, tidyArgs)
	var etags map[string]string
	if err := json.Unmarshal([]byte(info.TargetETag), &etags); err != nil {
		t.Fatalf("TargetETag %q: %v", info.TargetETag, err)
	}
	if len(etags) != 2 || etags["2"] != invETag || etags["3"] != exeETag {
		t.Fatalf("item ETags = %v", etags)
	}
	var doc ReorgPreview
	if err := json.Unmarshal(p.Preview, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Action != "reorganize" || doc.Base != "/Downloads" || !slices.Equal(doc.Paths, TargetPaths(canon)) {
		t.Fatalf("preview head = %+v", doc)
	}
	if doc.Counts != (ReorgCounts{Mkdir: 1, Move: 1, Trash: 1}) {
		t.Errorf("counts = %+v", doc.Counts)
	}
	if len(doc.Items) != 3 || doc.Items[1].From != "/Downloads/inv-0425.pdf" || doc.Items[1].To != "/Downloads/Invoices/inv-0425.pdf" ||
		doc.Items[1].Kind != "file" || doc.Items[1].Size != 7 || doc.Items[1].ETag != invETag || doc.Items[0].Kind != "folder" ||
		doc.Items[2].Op != "trash" || doc.Items[2].Path != "/Downloads/setup.exe" {
		t.Errorf("flat list = %+v", doc.Items)
	}
	tree := func(nodes []ReorgNode) string {
		var b []string
		for _, n := range nodes {
			b = append(b, n.Path+"|"+n.Kind+"|"+n.Item+"|"+n.Op)
		}
		return strings.Join(b, "\n")
	}
	wantBefore := strings.Join([]string{
		"/Downloads|folder||",
		"/Downloads/inv-0425.pdf|file|2|move",
		"/Downloads/setup.exe|file|3|trash",
	}, "\n")
	wantAfter := strings.Join([]string{
		"/Downloads|folder||",
		"/Downloads/Invoices|folder|1|mkdir",
		"/Downloads/Invoices/inv-0425.pdf|file|2|move",
	}, "\n")
	if got := tree(doc.Before); got != wantBefore {
		t.Errorf("before:\n%s\nwant\n%s", got, wantBefore)
	}
	if got := tree(doc.After); got != wantAfter {
		t.Errorf("after:\n%s\nwant\n%s", got, wantAfter)
	}
	if w := writeRequests(f.fake); len(w) != 0 {
		t.Fatalf("Prepare wrote: %v", w)
	}
}

// Every node's parent is in the same tree, up to the base: the frontend can
// draw both trees from the preview alone.
func TestReorganizePreviewTreesAreClosedUnderParents(t *testing.T) {
	f := newFixture(t)
	f.put("/D/a/b/c.txt", "c")
	f.put("/D/x/y.txt", "y")
	args := `{"base":"/D","items":[
	 {"id":"1","op":"mkdir","path":"/D/x/New"},
	 {"id":"2","op":"mkdir","path":"/D/x/New/Deeper"},
	 {"id":"3","op":"move","from":"/D/a/b/c.txt","to":"/D/x/New/Deeper/c.txt"},
	 {"id":"4","op":"move","from":"/D/x/y.txt","to":"/D/a/y.txt"}]}`
	_, _, p := prepareReorg(t, f, args)
	var doc ReorgPreview
	if err := json.Unmarshal(p.Preview, &doc); err != nil {
		t.Fatal(err)
	}
	for name, nodes := range map[string][]ReorgNode{"before": doc.Before, "after": doc.After} {
		seen := map[string]bool{}
		for i, n := range nodes {
			if i > 0 && nodes[i-1].Path >= n.Path {
				t.Errorf("%s: not sorted at %s", name, n.Path)
			}
			if n.Path != "/D" && !seen[parentOf(n.Path)] {
				t.Errorf("%s: %s has no parent node", name, n.Path)
			}
			seen[n.Path] = true
		}
		if nodes[0].Path != "/D" {
			t.Errorf("%s: the base is not the first node", name)
		}
	}
}

func parentOf(p string) string {
	i := strings.LastIndex(p, "/")
	if i == 0 {
		return "/"
	}
	return p[:i]
}

func TestReorganizeExecutesTheItemsInOrderAndRecordsEach(t *testing.T) {
	f := tidyFixture(t)
	invETag, _ := f.fake.ETag(testDrive, "/Downloads/inv-0425.pdf")
	exeETag, _ := f.fake.ETag(testDrive, "/Downloads/setup.exe")
	exeID, _ := f.fake.FileID(testDrive, "/Downloads/setup.exe")
	exeKey, _ := ocisclient.TrashKey(exeID)
	canon, info, _ := prepareReorg(t, f, tidyArgs)
	f.fake.ResetRequests()
	res, err := NewReorganize().Execute(bg, f.env, canon, info)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(writeRequests(f.fake), ","); got != "MKCOL "+davBase+"/Downloads/Invoices,MOVE "+davBase+"/Downloads/inv-0425.pdf,DELETE "+davBase+"/Downloads/setup.exe" {
		t.Fatalf("writes = %s", got)
	}
	if data, _, ok := f.fake.File(testDrive, "/Downloads/Invoices/inv-0425.pdf"); !ok || string(data) != "invoice" {
		t.Fatal("the move did not happen")
	}
	if _, ok := f.fake.ETag(testDrive, "/Downloads/setup.exe"); ok {
		t.Fatal("the trash item is still there")
	}
	if statuses(res.Items) != "1=done 2=done 3=done" {
		t.Fatalf("records = %+v", res.Items)
	}
	// the folder's ETag right after its creation (the move into it moved it again)
	r := res.Items
	if r[0].Op != "mkdir" || r[0].Path != "/Downloads/Invoices" || r[0].ETagAfter == "" || r[0].ETagBefore != "" ||
		r[1].Op != "move" || r[1].From != "/Downloads/inv-0425.pdf" || r[1].To != "/Downloads/Invoices/inv-0425.pdf" ||
		r[1].ETagBefore != invETag || r[1].ETagAfter != invETag ||
		r[2].Op != "trash" || r[2].Path != "/Downloads/setup.exe" || r[2].ETagBefore != exeETag || r[2].ETagAfter != "" ||
		r[2].FileID != exeID || r[2].TrashKey != exeKey || exeKey == "" {
		t.Fatalf("records = %+v", r)
	}
	if strings.Contains(res.Summary, "Downloads") || !strings.Contains(res.Summary, "3 of 3") {
		t.Errorf("summary %q must carry counts, never names", res.Summary)
	}
}

func TestReorganizeSkipsAChangedSourceInsteadOfForcingIt(t *testing.T) {
	f := tidyFixture(t)
	canon, info, _ := prepareReorg(t, f, tidyArgs)
	f.put("/Downloads/inv-0425.pdf", "edited by the user")
	f.put("/Downloads/setup.exe", "a new version")
	res, err := NewReorganize().Execute(bg, f.env, canon, info)
	if err != nil {
		t.Fatal(err)
	}
	if statuses(res.Items) != "1=done 2=skipped 3=skipped" {
		t.Fatalf("records = %+v", res.Items)
	}
	if _, _, ok := f.fake.File(testDrive, "/Downloads/inv-0425.pdf"); !ok {
		t.Fatal("a changed source was moved")
	}
	if data, _, ok := f.fake.File(testDrive, "/Downloads/setup.exe"); !ok || string(data) != "a new version" {
		t.Fatal("a changed source was trashed")
	}
	for _, w := range writeRequests(f.fake) {
		if strings.HasPrefix(w, "MOVE") || strings.HasPrefix(w, "DELETE") {
			t.Fatalf("sent %s for a changed source", w)
		}
	}
}

func TestReorganizeSkipsTheDependantsOfAFolderItCouldNotCreate(t *testing.T) {
	f := tidyFixture(t)
	canon, info, _ := prepareReorg(t, f, tidyArgs)
	f.put("/Downloads/Invoices", "a file appeared where the folder should go")
	res, err := NewReorganize().Execute(bg, f.env, canon, info)
	if err != nil {
		t.Fatal(err)
	}
	if statuses(res.Items) != "1=failed 2=skipped 3=done" {
		t.Fatalf("records = %+v", res.Items)
	}
	if _, _, ok := f.fake.File(testDrive, "/Downloads/inv-0425.pdf"); !ok {
		t.Fatal("the dependant moved")
	}
}

func TestReorganizeExecuteNeedsTheItemETags(t *testing.T) {
	f := tidyFixture(t)
	canon, _, _ := prepareReorg(t, f, tidyArgs)
	for _, te := range []string{"", `{"2":"x"}`, `not json`} {
		if _, err := NewReorganize().Execute(bg, f.env, canon, ExecInfo{TargetETag: te}); err == nil {
			t.Errorf("TargetETag %q: executed", te)
		}
	}
	if w := writeRequests(f.fake); len(w) != 0 {
		t.Fatalf("wrote without the ETags: %v", w)
	}
}

// forty moves into a new folder; the request of item 18 fails
func crashArgs(t *testing.T, f fixture) string {
	t.Helper()
	items := []string{`{"id":"1","op":"mkdir","path":"/D/All"}`}
	for i := 2; i <= 41; i++ {
		f.put(fmt.Sprintf("/D/f%02d.txt", i), "x")
		items = append(items, fmt.Sprintf(`{"id":"%d","op":"move","from":"/D/f%02d.txt","to":"/D/All/f%02d.txt"}`, i, i, i))
	}
	return `{"base":"/D","items":[` + strings.Join(items, ",") + `]}`
}

func TestReorganizeAFailureMidBatchKeepsEveryRecordAndResumesIdempotently(t *testing.T) {
	f := newFixture(t)
	canon, info, _ := prepareReorg(t, f, crashArgs(t, f))
	tool := NewReorganize()
	f.fake.Fail("MOVE", davBase+"/D/f18.txt", http.StatusInternalServerError, 1)
	res, err := tool.Execute(bg, f.env, canon, info)
	if err == nil || errors.Is(err, ErrRefused) || errors.Is(err, ErrInvalidArgs) || errors.Is(err, ErrTargetChanged) {
		t.Fatalf("Execute = %v, want an uncertain error", err)
	}
	if len(res.Items) != 41 {
		t.Fatalf("records = %d", len(res.Items))
	}
	for i, r := range res.Items {
		want := "done"
		switch {
		case i == 17:
			want = "unknown"
		case i > 17:
			want = "skipped"
		}
		if r.Status != want {
			t.Fatalf("item %s: %s, want %s", r.ID, r.Status, want)
		}
	}
	// after the crash: 1-17 done, the rest untouched, so it may run again
	rec, err := tool.(Reconciler).Reconcile(bg, f.env, canon, info)
	if err != nil {
		t.Fatal(err)
	}
	if rec.State != ReconRetry {
		t.Fatalf("reconcile = %v, want retry", rec.State)
	}
	f.fake.ResetRequests()
	resume := info
	resume.Resume = true
	res, err = tool.Execute(bg, f.env, canon, resume)
	if err != nil {
		t.Fatal(err)
	}
	for i, r := range res.Items {
		// 1-17 were found done (by the first attempt): observed, not performed now
		if r.Status != "done" || r.Observed != (i < 17) {
			t.Fatalf("after the retry item %s is %s observed=%v", r.ID, r.Status, r.Observed)
		}
	}
	if n := len(writeRequests(f.fake)); n != 25 { // MKCOL answered "exists" + 24 moves
		t.Fatalf("the retry sent %d writes, want 25: %v", n, writeRequests(f.fake))
	}
	rec, err = tool.(Reconciler).Reconcile(bg, f.env, canon, info)
	if err != nil || rec.State != ReconDone || len(rec.Result.Items) != 41 {
		t.Fatalf("final reconcile = %+v, %v", rec.State, err)
	}
	for _, r := range rec.Result.Items {
		if !r.Observed {
			t.Fatalf("a reconcile performs nothing: item %s must be observed", r.ID)
		}
	}
}

// The response of item 18 is lost after oCIS applied it: reconcile finds it
// done by its ETag at the destination.
func TestReorganizeReconcileRecognisesADoneMoveByItsETag(t *testing.T) {
	f := newFixture(t)
	canon, info, _ := prepareReorg(t, f, crashArgs(t, f))
	lost := f.fake.LoseResponse("MOVE", davBase+"/D/f18.txt", 1)
	ctx, cancel := context.WithCancel(bg)
	go func() { <-lost; cancel() }()
	// the MOVE was in flight when the context ended: never a clean stop
	// (that would suspend the call and resume it unchecked)
	if res, err := NewReorganize().Execute(ctx, f.env, canon, info); err == nil || errors.Is(err, ErrStopped) ||
		len(res.Items) < 18 || res.Items[17].Status != ItemUnknown {
		t.Fatalf("Execute = %+v %v, want item 18 unknown and no clean stop", res.Items, err)
	}
	rec, err := NewReorganize().(Reconciler).Reconcile(bg, f.env, canon, info)
	if err != nil {
		t.Fatal(err)
	}
	if rec.State != ReconRetry {
		t.Fatalf("reconcile = %v", rec.State)
	}
	for i, r := range rec.Result.Items {
		want := "done"
		if i > 17 {
			want = "unknown" // not run when it was checked
		}
		if r.Status != want {
			t.Fatalf("item %s: %s, want %s", r.ID, r.Status, want)
		}
	}
}

func TestReorganizeReconcileVerdicts(t *testing.T) {
	setup := func(t *testing.T) (fixture, json.RawMessage, ExecInfo) {
		f := tidyFixture(t)
		canon, info, _ := prepareReorg(t, f, tidyArgs)
		return f, canon, info
	}
	rc := NewReorganize().(Reconciler)
	t.Run("nothing happened", func(t *testing.T) {
		f, canon, info := setup(t)
		if r, err := rc.Reconcile(bg, f.env, canon, info); err != nil || r.State != ReconRetry {
			t.Fatalf("%v %v", r.State, err)
		}
	})
	t.Run("all done", func(t *testing.T) {
		f, canon, info := setup(t)
		if _, err := NewReorganize().Execute(bg, f.env, canon, info); err != nil {
			t.Fatal(err)
		}
		r, err := rc.Reconcile(bg, f.env, canon, info)
		if err != nil || r.State != ReconDone || statuses(r.Result.Items) != "1=done 2=done 3=done" {
			t.Fatalf("%v %+v %v", r.State, r.Result.Items, err)
		}
	})
	t.Run("source and destination gone", func(t *testing.T) {
		f, canon, info := setup(t)
		if _, err := NewReorganize().Execute(bg, f.env, canon, info); err != nil {
			t.Fatal(err)
		}
		if err := f.env.Files.Delete(bg, f.env.Creds, testDrive, "/Downloads/Invoices/inv-0425.pdf"); err != nil {
			t.Fatal(err)
		}
		r, err := rc.Reconcile(bg, f.env, canon, info)
		// an emptied folder still counts as the call's (observed)
		if err != nil || r.State != ReconUnknown || statuses(r.Result.Items) != "1=done 2=unknown 3=done" {
			t.Fatalf("%v %+v %v", r.State, r.Result.Items, err)
		}
	})
	t.Run("a different file at the destination", func(t *testing.T) {
		f, canon, info := setup(t)
		if err := f.env.Files.Delete(bg, f.env.Creds, testDrive, "/Downloads/inv-0425.pdf"); err != nil {
			t.Fatal(err)
		}
		f.put("/Downloads/Invoices/inv-0425.pdf", "other")
		r, err := rc.Reconcile(bg, f.env, canon, info)
		if err != nil || r.State != ReconUnknown {
			t.Fatalf("%v %v", r.State, err)
		}
	})
	t.Run("a changed trash source cannot be verified", func(t *testing.T) {
		// an edit and a file recreated after the call's DELETE look alike
		// (the executor keeps the attempt's own definite skip, MergeItems)
		f, canon, info := setup(t)
		f.put("/Downloads/setup.exe", "changed")
		if _, err := NewReorganize().Execute(bg, f.env, canon, info); err != nil {
			t.Fatal(err)
		}
		r, err := rc.Reconcile(bg, f.env, canon, info)
		if err != nil || r.State != ReconUnknown || statuses(r.Result.Items) != "1=done 2=done 3=unknown" ||
			r.Result.Items[2].Reason != reasonItemTrashReplaced {
			t.Fatalf("%v %+v %v", r.State, r.Result.Items, err)
		}
	})
}

func TestReorganizeSubset(t *testing.T) {
	canon, err := Canonicalize(json.RawMessage(tidyArgs))
	if err != nil {
		t.Fatal(err)
	}
	tool := NewReorganize()
	hash, _ := ArgsHash(canon)
	t.Run("hash and key are recomputed", func(t *testing.T) {
		s, err := SubsetCall(tool, "job1", "c3", canon, []string{"3", "1"})
		if err != nil {
			t.Fatal(err)
		}
		want := `{"base":"/Downloads","items":[{"id":"1","op":"mkdir","path":"/Downloads/Invoices"},{"id":"3","op":"trash","path":"/Downloads/setup.exe"}]}`
		if string(s.Args) != want {
			t.Fatalf("subset = %s", s.Args)
		}
		h, _ := ArgsHash(s.Args)
		if s.ArgsHash != h || s.ArgsHash == hash || s.IdemKey != IdemKey("job1", "c3", h) {
			t.Fatalf("hash %s key %s", s.ArgsHash, s.IdemKey)
		}
		if s.Total != 3 || s.Approved != 2 {
			t.Fatalf("counts %d/%d", s.Approved, s.Total)
		}
		if err := VerifySubset(tool, "job1", "c3", canon, s.Args, s.ArgsHash, s.IdemKey); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("all ticked is the original", func(t *testing.T) {
		s, err := SubsetCall(tool, "job1", "c3", canon, []string{"1", "2", "3"})
		if err != nil || string(s.Args) != string(canon) || s.ArgsHash != hash || s.Approved != 3 {
			t.Fatalf("%s %v", s.Args, err)
		}
	})
	t.Run("a dependant of an unticked mkdir is refused", func(t *testing.T) {
		if _, err := SubsetCall(tool, "job1", "c3", canon, []string{"2", "3"}); !errors.Is(err, ErrInconsistentSelection) {
			t.Fatalf("err = %v", err)
		}
		nested := `{"base":"/D","items":[{"id":"a","op":"mkdir","path":"/D/A"},{"id":"b","op":"mkdir","path":"/D/A/B"},{"id":"c","op":"move","from":"/D/x","to":"/D/A/B/x"}]}`
		if _, err := SubsetCall(tool, "j", "c", json.RawMessage(nested), []string{"b", "c"}); !errors.Is(err, ErrInconsistentSelection) {
			t.Fatalf("transitive: err = %v", err)
		}
		if _, err := SubsetCall(tool, "j", "c", json.RawMessage(nested), []string{"a"}); err != nil {
			t.Fatalf("a folder without its items is fine: %v", err)
		}
	})
	t.Run("unknown, duplicate and no ids are invalid", func(t *testing.T) {
		for _, ids := range [][]string{{"9"}, {"1", "1"}, {}, nil, {"1", ""}} {
			if _, err := SubsetCall(tool, "job1", "c3", canon, ids); !errors.Is(err, ErrInvalidArgs) {
				t.Errorf("%q: err = %v", ids, err)
			}
		}
	})
	t.Run("a subset that is not the original's is tampered", func(t *testing.T) {
		s, _ := SubsetCall(tool, "job1", "c3", canon, []string{"1", "3"})
		forged := []string{
			`{"base":"/Downloads","items":[{"id":"1","op":"mkdir","path":"/Downloads/Invoices"},{"id":"3","op":"trash","path":"/Downloads/keep.txt"}]}`,
			`{"base":"/Downloads","items":[{"id":"3","op":"trash","path":"/Downloads/setup.exe"},{"id":"1","op":"mkdir","path":"/Downloads/Invoices"}]}`,
			`{"base":"/Downloads","items":[{"id":"1","op":"mkdir","path":"/Downloads/Invoices"},{"id":"4","op":"trash","path":"/Downloads/keep.txt"}]}`,
		}
		for _, fa := range forged {
			h, _ := ArgsHash(json.RawMessage(fa))
			if err := VerifySubset(tool, "job1", "c3", canon, json.RawMessage(fa), h, IdemKey("job1", "c3", h)); err == nil {
				t.Errorf("accepted %s", fa)
			}
		}
		if err := VerifySubset(tool, "job1", "c3", canon, s.Args, hash, s.IdemKey); err == nil {
			t.Error("accepted a wrong hash")
		}
		if err := VerifySubset(tool, "job2", "c3", canon, s.Args, s.ArgsHash, s.IdemKey); err == nil {
			t.Error("accepted a key of another job")
		}
		if err := VerifySubset(NewMove(), "job1", "c3", canon, s.Args, s.ArgsHash, s.IdemKey); err == nil {
			t.Error("accepted a tool without subsets")
		}
	})
	if _, ok := NewMove().(Subsetter); ok {
		t.Error("files.move must not take subsets")
	}
}

func TestTargetPathsOfAReorganizeNameEveryItemPath(t *testing.T) {
	got := TargetPaths(json.RawMessage(tidyArgs))
	want := []string{"/Downloads/Invoices", "/Downloads/inv-0425.pdf", "/Downloads/Invoices/inv-0425.pdf", "/Downloads/setup.exe"}
	if !slices.Equal(got, want) {
		t.Fatalf("TargetPaths = %q", got)
	}
}

// A refused stat after earlier items ran fails only that item: the call
// keeps every record and is never a certain failure as a whole.
func TestReorganizeARefusedStatMidBatchFailsOnlyThatItem(t *testing.T) {
	f := tidyFixture(t)
	canon, info, _ := prepareReorg(t, f, tidyArgs)
	f.fake.PutFile(testDrive, "/Downloads/Invoices/x", []byte("x")) // the folder appears meanwhile
	f.fake.Fail("PROPFIND", davBase+"/Downloads/Invoices", http.StatusForbidden, 1)
	res, err := NewReorganize().Execute(bg, f.env, canon, resumed(info))
	if err != nil {
		t.Fatalf("Execute = %v, want the records without an error", err)
	}
	if statuses(res.Items) != "1=failed 2=skipped 3=done" {
		t.Fatalf("records = %+v", res.Items)
	}
}

func resumed(info ExecInfo) ExecInfo { info.Resume = true; return info }

// A first attempt claims only what it did: an item already gone, a folder
// that already exists or an item already at its destination is not done.
func TestReorganizeAFirstAttemptNeverClaimsWhatItFound(t *testing.T) {
	f := tidyFixture(t)
	canon, info, _ := prepareReorg(t, f, tidyArgs)
	if err := f.env.Files.Delete(bg, f.env.Creds, testDrive, "/Downloads/setup.exe"); err != nil {
		t.Fatal(err)
	}
	if err := f.env.Files.Mkcol(bg, f.env.Creds, testDrive, "/Downloads/Invoices"); err != nil { // the user's own folder
		t.Fatal(err)
	}
	f.fake.ResetRequests()
	res, err := NewReorganize().Execute(bg, f.env, canon, info)
	if err != nil {
		t.Fatal(err)
	}
	if statuses(res.Items) != "1=skipped 2=skipped 3=skipped" {
		t.Fatalf("records = %+v", res.Items)
	}
	for _, r := range res.Items {
		if r.Observed {
			t.Fatalf("item %s: a skipped item is not observed", r.ID)
		}
	}
	if _, _, ok := f.fake.File(testDrive, "/Downloads/inv-0425.pdf"); !ok {
		t.Fatal("an item moved into the user's own folder")
	}
	for _, w := range writeRequests(f.fake) {
		if strings.HasPrefix(w, "MOVE") || strings.HasPrefix(w, "DELETE") {
			t.Fatalf("sent %s", w)
		}
	}
}

func TestReorganizeAFirstAttemptSkipsAnItemAlreadyAtItsDestination(t *testing.T) {
	f := tidyFixture(t)
	canon, info, _ := prepareReorg(t, f, tidyArgs)
	if err := f.env.Files.Mkcol(bg, f.env.Creds, testDrive, "/Downloads/Invoices"); err != nil {
		t.Fatal(err)
	}
	if err := f.env.Files.Move(bg, f.env.Creds, testDrive, "/Downloads/inv-0425.pdf", "/Downloads/Invoices/inv-0425.pdf"); err != nil {
		t.Fatal(err)
	}
	res, err := NewReorganize().Execute(bg, f.env, canon, info)
	if err != nil || res.Items[1].Status != ItemSkipped || res.Items[1].Observed {
		t.Fatalf("records = %+v %v", res.Items, err)
	}
}

// On a resume, state that matches the call is taken as done, marked
// observed (found, not performed by this attempt) so undo never reverses it.
func TestReorganizeAResumeAcceptsItsOwnEarlierWorkAsObserved(t *testing.T) {
	f := tidyFixture(t)
	canon, info, _ := prepareReorg(t, f, tidyArgs)
	if _, err := NewReorganize().Execute(bg, f.env, canon, info); err != nil {
		t.Fatal(err)
	}
	res, err := NewReorganize().Execute(bg, f.env, canon, resumed(info))
	if err != nil || statuses(res.Items) != "1=done 2=done 3=done" {
		t.Fatalf("records = %+v %v", res.Items, err)
	}
	for _, r := range res.Items {
		if !r.Observed {
			t.Fatalf("item %s must be observed", r.ID)
		}
	}
}

// A folder that holds something the call does not put there is not the
// call's: even on a resume it is not done, and its items are skipped.
func TestReorganizeAResumeRefusesAFolderThatIsNotTheCalls(t *testing.T) {
	f := tidyFixture(t)
	canon, info, _ := prepareReorg(t, f, tidyArgs)
	f.put("/Downloads/Invoices/users-own.pdf", "x")
	res, err := NewReorganize().Execute(bg, f.env, canon, resumed(info))
	if err != nil || res.Items[0].Status == ItemDone || res.Items[1].Status != ItemSkipped {
		t.Fatalf("records = %+v %v", res.Items, err)
	}
	if _, _, ok := f.fake.File(testDrive, "/Downloads/inv-0425.pdf"); !ok {
		t.Fatal("an item moved into a folder that is not the call's")
	}
	r, err := NewReorganize().(Reconciler).Reconcile(bg, f.env, canon, info)
	if err != nil || r.State != ReconUnknown || r.Result.Items[0].Status != ItemUnknown {
		t.Fatalf("reconcile = %v %+v %v", r.State, r.Result.Items, err)
	}
}

// A retried MOVE answered 412 because the first request landed late: the
// item is at its destination with the approved ETag, so it is done
// (observed). A first attempt answered 412 is a failure.
func TestReorganizeARetriedMoveAnswered412AfterTheFirstLandedIsDone(t *testing.T) {
	f := tidyFixture(t)
	canon, info, _ := prepareReorg(t, f, tidyArgs)
	f.fake.ApplyThenFail("MOVE", davBase+"/Downloads/inv-0425.pdf", http.StatusPreconditionFailed, 1)
	res, err := NewReorganize().Execute(bg, f.env, canon, resumed(info))
	if err != nil || res.Items[1].Status != ItemDone || !res.Items[1].Observed || res.Items[1].ETagAfter != res.Items[1].ETagBefore {
		t.Fatalf("records = %+v %v", res.Items, err)
	}

	f = tidyFixture(t)
	canon, info, _ = prepareReorg(t, f, tidyArgs)
	f.fake.ApplyThenFail("MOVE", davBase+"/Downloads/inv-0425.pdf", http.StatusPreconditionFailed, 1)
	res, err = NewReorganize().Execute(bg, f.env, canon, info)
	if err != nil || res.Items[1].Status != ItemFailed {
		t.Fatalf("first attempt records = %+v %v", res.Items, err)
	}
}

func TestReorganizeAnUndoneItemOnAResumeIsPerformedNotObserved(t *testing.T) {
	f := tidyFixture(t)
	canon, info, _ := prepareReorg(t, f, tidyArgs)
	res, err := NewReorganize().Execute(bg, f.env, canon, resumed(info))
	if err != nil || statuses(res.Items) != "1=done 2=done 3=done" {
		t.Fatalf("records = %+v %v", res.Items, err)
	}
	for _, r := range res.Items {
		if r.Observed {
			t.Fatalf("item %s was performed by this attempt", r.ID)
		}
	}
}

func TestReorganizeAForbiddenStatFailsTheItemWithItsReason(t *testing.T) {
	f := tidyFixture(t)
	canon, info, _ := prepareReorg(t, f, tidyArgs)
	f.fake.Fail("PROPFIND", davBase+"/Downloads/setup.exe", http.StatusForbidden, 1)
	res, err := NewReorganize().Execute(bg, f.env, canon, info)
	if err != nil || res.Items[2].Status != ItemFailed || res.Items[2].Reason != reasonItemForbidden {
		t.Fatalf("records = %+v %v", res.Items, err)
	}
}

// The before and after trees list every ancestor: deep distinct paths can
// make them much larger than the arguments, so the preview is capped.
func TestReorganizePreviewIsCapped(t *testing.T) {
	f := newFixture(t)
	seg := strings.Repeat("s", 9)
	var items []string
	for i := range 12 {
		p := fmt.Sprintf("/D/t%02d", i)
		for range 200 {
			p += "/" + seg
		}
		p += "/file.txt"
		f.put(p, "x")
		items = append(items, fmt.Sprintf(`{"id":"%d","op":"trash","path":%q}`, i, p))
	}
	args := `{"base":"/D","items":[` + strings.Join(items, ",") + `]}`
	if len(args) > maxReorgArgsBytes {
		t.Fatalf("the test arguments are too large: %d", len(args))
	}
	_, err := NewReorganize().Prepare(bg, f.env, json.RawMessage(args))
	if !errors.Is(err, ErrRefused) || !strings.Contains(err.Error(), "too large") {
		t.Fatalf("Prepare = %v, want a refusal for the preview size", err)
	}
	// a few of them fit
	small := `{"base":"/D","items":[` + strings.Join(items[:2], ",") + `]}`
	p, err := NewReorganize().Prepare(bg, f.env, json.RawMessage(small))
	if err != nil || len(p.Preview) > maxPreviewBytes {
		t.Fatalf("small: %d bytes, %v", len(p.Preview), err)
	}
}

func TestReorganizePrepareHasARequestBudgetAndADeadline(t *testing.T) {
	f := tidyFixture(t)
	old := maxPrepareRequests
	maxPrepareRequests = 3
	_, err := NewReorganize().Prepare(bg, f.env, json.RawMessage(tidyArgs))
	maxPrepareRequests = old
	if !errors.Is(err, ErrRefused) {
		t.Fatalf("over the request budget: %v", err)
	}
	oldT := prepareTimeout
	prepareTimeout = 100 * time.Millisecond
	defer func() { prepareTimeout = oldT }()
	f.fake.Hang("PROPFIND", davBase+"/Downloads/setup.exe")
	start := time.Now()
	_, err = NewReorganize().Prepare(bg, f.env, json.RawMessage(tidyArgs))
	if !errors.Is(err, ErrRefused) || time.Since(start) > 5*time.Second {
		t.Fatalf("past the deadline: %v after %v", err, time.Since(start))
	}
}

func TestReorganizeExecuteStopsWhenItsContextEnds(t *testing.T) {
	f := tidyFixture(t)
	canon, info, _ := prepareReorg(t, f, tidyArgs)
	ctx, cancel := context.WithCancel(bg)
	cancel()
	res, err := NewReorganize().Execute(ctx, f.env, canon, info)
	if !errors.Is(err, context.Canceled) || statuses(res.Items) != "1=skipped 2=skipped 3=skipped" {
		t.Fatalf("%+v %v", res.Items, err)
	}
	if w := writeRequests(f.fake); len(w) != 0 {
		t.Fatalf("wrote after the context ended: %v", w)
	}
}

// The runner's stop check (kill switch, pause, lease) is asked before every
// item; a hit stops the batch like the end of ctx: the rest is not run.
func TestReorganizeStopsWhenTheStopCheckHits(t *testing.T) {
	f := tidyFixture(t)
	canon, info, _ := prepareReorg(t, f, tidyArgs)
	calls := 0
	errKill := errors.New("kill switch")
	f.env.Stopped = func(context.Context) error {
		calls++
		if calls == 2 {
			return errKill
		}
		return nil
	}
	res, err := NewReorganize().Execute(bg, f.env, canon, info)
	if !errors.Is(err, ErrStopped) || !errors.Is(err, errKill) {
		t.Fatalf("Execute = %v", err)
	}
	if statuses(res.Items) != "1=done 2=skipped 3=skipped" || res.Items[1].Reason != reasonItemStopped || res.Items[2].Reason != reasonItemStopped {
		t.Fatalf("records = %+v", res.Items)
	}
	if _, _, ok := f.fake.File(testDrive, "/Downloads/inv-0425.pdf"); !ok {
		t.Fatal("an item ran after the stop")
	}
}

// Reconcile has a request budget and a deadline; past them the call is
// unknown, with the records gathered so far.
func TestReorganizeReconcileHasARequestBudgetAndADeadline(t *testing.T) {
	f := tidyFixture(t)
	canon, info, _ := prepareReorg(t, f, tidyArgs)
	if _, err := NewReorganize().Execute(bg, f.env, canon, info); err != nil {
		t.Fatal(err)
	}
	rc := NewReorganize().(Reconciler)
	old := maxReconcileRequests
	maxReconcileRequests = 2 // the mkdir check needs a stat and a listing
	r, err := rc.Reconcile(bg, f.env, canon, info)
	maxReconcileRequests = old
	if err != nil || r.State != ReconUnknown || statuses(r.Result.Items) != "1=done 2=unknown 3=unknown" ||
		r.Result.Items[2].Reason != reasonItemNotChecked {
		t.Fatalf("over the request budget: %v %+v %v", r.State, r.Result.Items, err)
	}
	oldT := reconcileTimeout
	reconcileTimeout = 100 * time.Millisecond
	defer func() { reconcileTimeout = oldT }()
	f.fake.Hang("PROPFIND", davBase+"/Downloads/setup.exe")
	start := time.Now()
	r, err = rc.Reconcile(bg, f.env, canon, info)
	if err != nil || r.State != ReconUnknown || r.Result.Items[2].Status != ItemUnknown || time.Since(start) > 5*time.Second {
		t.Fatalf("past the deadline: %v %+v %v after %v", r.State, r.Result.Items, err, time.Since(start))
	}
	// the caller's own context ending is still an error
	ctx, cancel := context.WithCancel(bg)
	cancel()
	if _, err := rc.Reconcile(ctx, f.env, canon, info); err == nil {
		t.Fatal("a cancelled reconcile returned no error")
	}
}

// An empty folder at a mkdir path (Prepare saw it absent) counts as the
// call's on a resume and in a reconcile (a MKCOL whose response was lost),
// observed so an undo does not delete it; on a first attempt it is not.
func TestReorganizeAnEmptyExistingFolderIsObservedOnAResume(t *testing.T) {
	f := tidyFixture(t)
	canon, info, _ := prepareReorg(t, f, tidyArgs)
	if err := f.env.Files.Mkcol(bg, f.env.Creds, f.env.DriveID, "/Downloads/Invoices"); err != nil {
		t.Fatal(err)
	}
	r, err := NewReorganize().(Reconciler).Reconcile(bg, f.env, canon, info)
	if err != nil || r.State != ReconRetry || r.Result.Items[0].Status != ItemDone || !r.Result.Items[0].Observed {
		t.Fatalf("reconcile = %v %+v %v", r.State, r.Result.Items, err)
	}
	res, err := NewReorganize().Execute(bg, f.env, canon, resumed(info))
	if err != nil || statuses(res.Items) != "1=done 2=done 3=done" || !res.Items[0].Observed || res.Items[1].Observed {
		t.Fatalf("resume = %+v %v", res.Items, err)
	}
	f = tidyFixture(t)
	canon, info, _ = prepareReorg(t, f, tidyArgs)
	if err := f.env.Files.Mkcol(bg, f.env.Creds, f.env.DriveID, "/Downloads/Invoices"); err != nil {
		t.Fatal(err)
	}
	if res, err := NewReorganize().Execute(bg, f.env, canon, info); err != nil || statuses(res.Items) != "1=skipped 2=skipped 3=done" {
		t.Fatalf("first attempt = %+v %v", res.Items, err)
	}
}

// The response of the MKCOL is lost: the check after it finds the empty
// folder as the call's, and the resumed attempt runs the other items.
func TestReorganizeALostMkcolResponseLetsTheBatchContinue(t *testing.T) {
	f := tidyFixture(t)
	canon, info, _ := prepareReorg(t, f, tidyArgs)
	lost := f.fake.LoseResponse("MKCOL", davBase+"/Downloads/Invoices", 1)
	ctx, cancel := context.WithCancel(bg)
	go func() { <-lost; cancel() }()
	if res, err := NewReorganize().Execute(ctx, f.env, canon, info); err == nil || errors.Is(err, ErrStopped) ||
		len(res.Items) == 0 || res.Items[0].Status != ItemUnknown {
		t.Fatalf("Execute = %+v %v, want the MKCOL unknown and no clean stop", res.Items, err)
	}
	r, err := NewReorganize().(Reconciler).Reconcile(bg, f.env, canon, info)
	if err != nil || r.State != ReconRetry {
		t.Fatalf("reconcile = %v %+v %v", r.State, r.Result.Items, err)
	}
	res, err := NewReorganize().Execute(bg, f.env, canon, resumed(info))
	if err != nil || statuses(res.Items) != "1=done 2=done 3=done" || !res.Items[0].Observed || res.Items[1].Observed || res.Items[2].Observed {
		t.Fatalf("resume = %+v %v", res.Items, err)
	}
}

// A nested new folder that is itself the call's counts for its parent.
func TestReorganizeANestedFolderOfTheCallCounts(t *testing.T) {
	f := tidyFixture(t)
	args := `{"base":"/Downloads","items":[{"id":"1","op":"mkdir","path":"/Downloads/A"},{"id":"2","op":"mkdir","path":"/Downloads/A/B"},` +
		`{"id":"3","op":"move","from":"/Downloads/inv-0425.pdf","to":"/Downloads/A/B/inv-0425.pdf"}]}`
	canon, info, _ := prepareReorg(t, f, args)
	if _, err := NewReorganize().Execute(bg, f.env, canon, info); err != nil {
		t.Fatal(err)
	}
	r, err := NewReorganize().(Reconciler).Reconcile(bg, f.env, canon, info)
	if err != nil || r.State != ReconDone || statuses(r.Result.Items) != "1=done 2=done 3=done" {
		t.Fatalf("reconcile = %v %+v %v", r.State, r.Result.Items, err)
	}
	f.put("/Downloads/A/B/users.txt", "x") // a foreign file deep down makes both not the call's
	r, err = NewReorganize().(Reconciler).Reconcile(bg, f.env, canon, info)
	if err != nil || r.State != ReconUnknown || r.Result.Items[0].Status != ItemUnknown || r.Result.Items[1].Status != ItemUnknown {
		t.Fatalf("with a foreign file = %v %+v %v", r.State, r.Result.Items, err)
	}
}

// A resumed MOVE answered 404 whose source is gone and whose destination is
// empty: nobody can tell where the item went, so it is unknown.
func TestReorganizeAResumedMoveWhoseItemVanishedIsUnknown(t *testing.T) {
	f := tidyFixture(t)
	canon, info, _ := prepareReorg(t, f, tidyArgs)
	// the source is there when it is checked and gone right after, so the
	// MOVE answers 404 and nothing is at the destination
	f.fake.After("PROPFIND", davBase+"/Downloads/inv-0425.pdf", 1, func() {
		_ = f.env.Files.Delete(bg, f.env.Creds, f.env.DriveID, "/Downloads/inv-0425.pdf")
	})
	res, err := NewReorganize().Execute(bg, f.env, canon, resumed(info))
	// the rest of a resume: an earlier attempt may have done it
	if err == nil || statuses(res.Items) != "1=done 2=unknown 3=unknown" || res.Items[2].Reason != reasonItemRetryStopped {
		t.Fatalf("records = %+v %v", res.Items, err)
	}
}

// A source PROPFIND that fails sends nothing that changes anything: the
// item is skipped as not run, and so are the rest.
func TestReorganizeAFailedSourceCheckIsNotRun(t *testing.T) {
	f := tidyFixture(t)
	canon, info, _ := prepareReorg(t, f, tidyArgs)
	f.fake.Fail("PROPFIND", davBase+"/Downloads/inv-0425.pdf", http.StatusInternalServerError, 1)
	res, err := NewReorganize().Execute(bg, f.env, canon, info)
	if err == nil || statuses(res.Items) != "1=done 2=skipped 3=skipped" ||
		res.Items[1].Reason != reasonItemUncheckable || res.Items[2].Reason != reasonItemAfterCheck {
		t.Fatalf("records = %+v %v", res.Items, err)
	}
}

// A folder holding an item the call moved there (with the approved ETag)
// is the call's, on a resume and in a reconcile.
func TestReorganizeAFolderHoldingAMovedItemIsTheCalls(t *testing.T) {
	f := tidyFixture(t)
	canon, info, _ := prepareReorg(t, f, tidyArgs)
	f.fake.Fail("DELETE", davBase+"/Downloads/setup.exe", http.StatusInternalServerError, 1)
	if _, err := NewReorganize().Execute(bg, f.env, canon, info); err == nil {
		t.Fatal("the failing delete returned no error")
	}
	r, err := NewReorganize().(Reconciler).Reconcile(bg, f.env, canon, info)
	if err != nil || r.State != ReconRetry || statuses(r.Result.Items) != "1=done 2=done 3=unknown" {
		t.Fatalf("reconcile = %v %+v %v", r.State, r.Result.Items, err)
	}
	res, err := NewReorganize().Execute(bg, f.env, canon, resumed(info))
	if err != nil || statuses(res.Items) != "1=done 2=done 3=done" || !res.Items[0].Observed {
		t.Fatalf("resume = %+v %v", res.Items, err)
	}
}

// A first attempt whose MOVE answers 404 looks at the source again: gone is
// skipped (someone else moved it), still there is a missing destination
// folder.
func TestReorganizeAFirstAttemptMove404(t *testing.T) {
	f := tidyFixture(t)
	canon, info, _ := prepareReorg(t, f, tidyArgs)
	f.fake.Fail("MOVE", davBase+"/Downloads/inv-0425.pdf", http.StatusNotFound, 1)
	res, err := NewReorganize().Execute(bg, f.env, canon, info)
	if err != nil || res.Items[1].Status != ItemFailed || res.Items[1].Reason != reasonItemNoParent {
		t.Fatalf("source still there: %+v %v", res.Items, err)
	}
	f = tidyFixture(t)
	canon, info, _ = prepareReorg(t, f, tidyArgs)
	f.fake.ApplyThenFail("MOVE", davBase+"/Downloads/inv-0425.pdf", http.StatusNotFound, 1)
	res, err = NewReorganize().Execute(bg, f.env, canon, info)
	if err != nil || res.Items[1].Status != ItemSkipped || res.Items[1].Reason != reasonItemGone {
		t.Fatalf("source gone: %+v %v", res.Items, err)
	}
}

// The attempt's own done records survive where a later check (reconcile or
// resume) only observed the same state.
func TestMergeItemsKeepsTheAttemptsOwnDoneRecords(t *testing.T) {
	own := []ItemRecord{
		{ID: "1", Status: ItemDone, ETagAfter: "a"},
		{ID: "2", Status: ItemDone, Observed: true},
		{ID: "3", Status: ItemUnknown},
		{ID: "4", Status: ItemDone},
	}
	found := []ItemRecord{
		{ID: "1", Status: ItemDone, Observed: true, ETagAfter: "b"},
		{ID: "2", Status: ItemDone, Observed: true},
		{ID: "3", Status: ItemDone, Observed: true},
		{ID: "4", Status: ItemUnknown},
	}
	got := MergeItems(own, found)
	if got[0].Observed || got[0].ETagAfter != "a" || got[0].Reason != "" || !got[1].Observed || !got[2].Observed {
		t.Fatalf("merged = %+v", got)
	}
	// own work the later check did not find stays, flagged
	if got[3].Status != ItemDone || got[3].Reason != reasonItemContradicted {
		t.Fatalf("contradicted = %+v", got[3])
	}
	// an own definite skip stays; a skip for an item never reached does not
	skips := MergeItems(
		[]ItemRecord{{ID: "1", Status: ItemSkipped, Reason: reasonItemChanged}, {ID: "2", Status: ItemSkipped, Reason: reasonItemStopped}},
		[]ItemRecord{{ID: "1", Status: ItemDone, Observed: true}, {ID: "2", Status: ItemDone}})
	if skips[0].Status != ItemSkipped || skips[1].Status != ItemDone {
		t.Fatalf("skips = %+v", skips)
	}
	if g := MergeItems(own[:2], found); len(g) != 4 || g[0].Observed || g[3].Status != ItemUnknown {
		t.Fatalf("a shorter list = %+v", g)
	}
	if g := MergeItems(nil, found); len(g) != 4 {
		t.Fatalf("no own records = %+v", g)
	}
}

// A resumed suspension continues where it stopped: items with a definite
// record of the earlier attempt are copied, not run again, and their
// dependants follow the stored status. Here the first attempt skipped an
// existing (empty, the user's) folder; the resume must not take it as the
// call's and move items into it.
func TestReorganizeAResumeCopiesTheDefiniteRecordsOfTheSuspension(t *testing.T) {
	f := tidyFixture(t)
	canon, info, _ := prepareReorg(t, f, tidyArgs)
	if err := f.env.Files.Mkcol(bg, f.env.Creds, f.env.DriveID, "/Downloads/Invoices"); err != nil {
		t.Fatal(err)
	}
	calls := 0
	f.env.Stopped = func(context.Context) error {
		calls++
		if calls == 2 {
			return ErrPause
		}
		return nil
	}
	first, err := NewReorganize().Execute(bg, f.env, canon, info)
	if !errors.Is(err, ErrPause) || statuses(first.Items) != "1=skipped 2=skipped 3=skipped" || first.Items[0].Reason != reasonItemFolderExists {
		t.Fatalf("first = %+v %v", first.Items, err)
	}
	f.env.Stopped = nil
	f.fake.ResetRequests()
	resume := resumed(info)
	resume.Prior = first.Items
	res, err := NewReorganize().Execute(bg, f.env, canon, resume)
	if err != nil || statuses(res.Items) != "1=skipped 2=skipped 3=done" ||
		res.Items[0].Reason != reasonItemFolderExists || res.Items[1].Reason != reasonItemNoFolder {
		t.Fatalf("resume = %+v %v", res.Items, err)
	}
	for _, w := range writeRequests(f.fake) {
		if strings.HasPrefix(w, "MKCOL") || strings.HasPrefix(w, "MOVE") {
			t.Fatalf("the resume ran a copied item again: %s", w)
		}
	}
	// a prior record of another item (or position) is ignored
	f = tidyFixture(t)
	canon, info, _ = prepareReorg(t, f, tidyArgs)
	resume = resumed(info)
	resume.Prior = []ItemRecord{{ID: "x", Status: ItemFailed}}
	if res, err := NewReorganize().Execute(bg, f.env, canon, resume); err != nil || statuses(res.Items) != "1=done 2=done 3=done" {
		t.Fatalf("foreign prior = %+v %v", res.Items, err)
	}
}

// Env.Guard (the lease) is asked right before every changing request: once
// it fails, nothing more is sent and the batch stops cleanly.
func TestReorganizeAsksTheGuardBeforeEveryChangingRequest(t *testing.T) {
	f := tidyFixture(t)
	canon, info, _ := prepareReorg(t, f, tidyArgs)
	guards := 0
	f.env.Guard = func(context.Context) error {
		guards++
		if guards == 2 {
			return ErrLeaseLost
		}
		return nil
	}
	res, err := NewReorganize().Execute(bg, f.env, canon, info)
	if !errors.Is(err, ErrStopped) || !errors.Is(err, ErrLeaseLost) || statuses(res.Items) != "1=done 2=skipped 3=skipped" ||
		res.Items[1].Reason != reasonItemStopped {
		t.Fatalf("records = %+v %v", res.Items, err)
	}
	for _, w := range writeRequests(f.fake) {
		if !strings.HasPrefix(w, "MKCOL") {
			t.Fatalf("sent %s after the guard failed", w)
		}
	}
}

// A context that ends while only reads are under way is a clean stop
// (nothing changing is in flight): ErrStopped with the context error.
func TestReorganizeAContextEndDuringAReadIsACleanStop(t *testing.T) {
	f := tidyFixture(t)
	canon, info, _ := prepareReorg(t, f, tidyArgs)
	ctx, cancel := context.WithCancel(bg)
	defer cancel()
	f.fake.Hang("PROPFIND", davBase+"/Downloads/inv-0425.pdf")
	go func() {
		for len(f.fake.Requests()) < 1 || !strings.Contains(f.fake.Requests()[len(f.fake.Requests())-1].Path, "inv-0425") {
			time.Sleep(5 * time.Millisecond)
		}
		cancel()
	}()
	res, err := NewReorganize().Execute(ctx, f.env, canon, info)
	if !errors.Is(err, ErrStopped) || !errors.Is(err, context.Canceled) || statuses(res.Items) != "1=done 2=skipped 3=skipped" ||
		res.Items[1].Reason != reasonItemStopped {
		t.Fatalf("records = %+v %v", res.Items, err)
	}
}

// Prior overlays only the outcome (status, reason, ETag after, observed)
// onto the item's own record: paths and the approved ETag come from the
// arguments. An observed done record is settled too and copied.
func TestReorganizePriorOverlaysOnlyTheOutcome(t *testing.T) {
	f := tidyFixture(t)
	canon, info, _ := prepareReorg(t, f, tidyArgs)
	resume := info
	resume.Prior = []ItemRecord{
		{ID: "1", Op: "trash", Path: "/elsewhere", Status: ItemDone, Observed: true, ETagAfter: "x"},
		{ID: "2", Op: "move", From: "/evil", To: "/evil2", ETagBefore: "forged", Status: ItemFailed, Reason: reasonItemDestExists},
	}
	res, err := NewReorganize().Execute(bg, f.env, canon, resume)
	if err != nil || statuses(res.Items) != "1=done 2=failed 3=done" {
		t.Fatalf("records = %+v %v", res.Items, err)
	}
	if r := res.Items[0]; r.Op != "mkdir" || r.Path != "/Downloads/Invoices" || !r.Observed || r.ETagAfter != "x" {
		t.Fatalf("item 1 = %+v", r)
	}
	if r := res.Items[1]; r.From != "/Downloads/inv-0425.pdf" || r.ETagBefore == "forged" || r.Reason != reasonItemDestExists {
		t.Fatalf("item 2 = %+v", r)
	}
	if w := writeRequests(f.fake); len(w) != 1 || !strings.HasPrefix(w[0], "DELETE") {
		t.Fatalf("writes = %v", w)
	}
}

// The root works as a base: items under it are allowed, while an item that
// IS the root or lies under the agent's reserved folder is refused by the
// write rules (writable, memory.IsReserved), at base "/" and below.
func TestReorganizeAtTheRootOfTheSpace(t *testing.T) {
	f := tidyFixture(t)
	f.put("/a.txt", "a")
	f.put("/b.txt", "b")
	canon, info, p := prepareReorg(t, f, `{"base":"/","items":[{"id":"1","op":"mkdir","path":"/New"},`+
		`{"id":"2","op":"move","from":"/a.txt","to":"/New/a.txt"},{"id":"3","op":"trash","path":"/b.txt"}]}`)
	if !strings.Contains(string(p.Preview), "a.txt") {
		t.Fatalf("preview = %s", p.Preview)
	}
	res, err := NewReorganize().Execute(bg, f.env, canon, info)
	if err != nil || statuses(res.Items) != "1=done 2=done 3=done" {
		t.Fatalf("records = %+v %v", res.Items, err)
	}
	if _, _, ok := f.fake.File(testDrive, "/New/a.txt"); !ok {
		t.Fatal("the move under the root did not run")
	}
	f.put("/.ocis-agent/memory/profile.md", "m")
	f.put("/Docs/x.txt", "x")
	const reserved = "reserved for the agent's memory"
	for args, want := range map[string]string{
		`{"base":"/","items":[{"id":"1","op":"trash","path":"/.ocis-agent/memory/profile.md"}]}`:                reserved,
		`{"base":"/","items":[{"id":"1","op":"mkdir","path":"/.OCIS-Agent"}]}`:                                  reserved,
		`{"base":"/","items":[{"id":"1","op":"move","from":"/Docs/x.txt","to":"/.ocis-agent/x.txt"}]}`:          reserved,
		`{"base":"/","items":[{"id":"1","op":"move","from":"/.ocis-agent/memory/profile.md","to":"/p.md"}]}`:    reserved,
		`{"base":"/","items":[{"id":"1","op":"trash","path":"/"}]}`:                                             "the root of the space cannot be modified",
		`{"base":"/","items":[{"id":"1","op":"move","from":"/Docs/x.txt","to":"/"}]}`:                           "the root of the space cannot be modified",
		`{"base":"/Docs","items":[{"id":"1","op":"trash","path":"/Docs"}]}`:                                     "is not inside",
		`{"base":"/Docs","items":[{"id":"1","op":"trash","path":"/.ocis-agent/memory/profile.md"}]}`:            reserved,
		`{"base":"/Docs","items":[{"id":"1","op":"move","from":"/Docs/x.txt","to":"/.ocis-agent/x.txt"}]}`:      reserved,
		`{"base":"/Docs","items":[{"id":"1","op":"move","from":"/Docs/x.txt","to":"/Docs/.ocis-agent/x.txt"}]}`: "",
	} {
		_, err := NewReorganize().Prepare(bg, f.env, json.RawMessage(args))
		if want == "" {
			continue // a folder named .ocis-agent below the root is not reserved
		}
		if !errors.Is(err, ErrRefused) || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: Prepare = %v, want %q", args, err, want)
		}
	}
}

// On a resume, a folder whose listing fails without a definite answer (a
// 503) is not "not ours": the refused MKCOL changed nothing, so the batch
// stops cleanly there and is suspended (ErrCheckFailed) to try again, and
// its dependants are not skipped for good under a done outcome.
func TestReorganizeAnUnlistableFolderOnAResumeStopsCleanly(t *testing.T) {
	f := tidyFixture(t)
	canon, info, _ := prepareReorg(t, f, tidyArgs)
	// an earlier attempt's MKCOL landed
	if err := f.env.Files.Mkcol(bg, f.env.Creds, f.env.DriveID, "/Downloads/Invoices"); err != nil {
		t.Fatal(err)
	}
	// the stat after the refused MKCOL succeeds, the listing then fails
	f.fake.After("PROPFIND", davBase+"/Downloads/Invoices", 1, func() {
		f.fake.Fail("PROPFIND", davBase+"/Downloads/Invoices", http.StatusServiceUnavailable, 1)
	})
	res, err := NewReorganize().Execute(bg, f.env, canon, resumed(info))
	if !errors.Is(err, ErrStopped) || !errors.Is(err, ErrPause) || !errors.Is(err, ErrCheckFailed) ||
		statuses(res.Items) != "1=skipped 2=unknown 3=unknown" || res.Items[0].Reason != reasonItemUncheckable ||
		res.Items[1].Reason != reasonItemRetryStopped {
		t.Fatalf("records = %+v %v", res.Items, err)
	}
}

// A MKCOL refused as existing whose path then holds nothing changed while
// it was checked: unknown, not "something that is not a folder exists".
func TestReorganizeAMkcolTargetThatVanishesIsUnknown(t *testing.T) {
	f := tidyFixture(t)
	canon, info, _ := prepareReorg(t, f, tidyArgs)
	f.fake.Fail("MKCOL", davBase+"/Downloads/Invoices", http.StatusMethodNotAllowed, 1)
	res, err := NewReorganize().Execute(bg, f.env, canon, info)
	if err == nil || statuses(res.Items) != "1=unknown 2=skipped 3=skipped" || res.Items[0].Reason != reasonItemPathChanged {
		t.Fatalf("records = %+v %v", res.Items, err)
	}
}

// One item whose path cannot be checked (forbidden; a stat never reports a
// folder on the way that is not a folder) is unknown in a reconcile; the other items keep
// their results.
func TestReorganizeReconcileKeepsCheckingPastARefusedStat(t *testing.T) {
	for name, status := range map[string]int{"forbidden": http.StatusForbidden} {
		t.Run(name, func(t *testing.T) {
			f := tidyFixture(t)
			canon, info, _ := prepareReorg(t, f, tidyArgs)
			if _, err := NewReorganize().Execute(bg, f.env, canon, info); err != nil {
				t.Fatal(err)
			}
			f.put("/Downloads/setup.exe", "binary again") // item 3 cannot be verified any more
			f.fake.Fail("PROPFIND", davBase+"/Downloads/inv-0425.pdf", status, -1)
			r, err := NewReorganize().(Reconciler).Reconcile(bg, f.env, canon, info)
			if err != nil || r.State != ReconUnknown || len(r.Result.Items) != 3 {
				t.Fatalf("reconcile = %v %+v %v", r.State, r.Result.Items, err)
			}
			if got := statuses(r.Result.Items); got != "1=done 2=unknown 3=unknown" {
				t.Fatalf("records = %s %+v", got, r.Result.Items)
			}
		})
	}
}

// A resumed batch stopped again before its first item keeps the definite
// records of the suspension (they need no request): only the items without
// one are "not run".
func TestReorganizeAResumeStoppedAtOnceKeepsItsPrior(t *testing.T) {
	f := tidyFixture(t)
	canon, info, _ := prepareReorg(t, f, tidyArgs)
	resume := info
	resume.Prior = []ItemRecord{
		{ID: "1", Status: ItemDone, ETagAfter: "e1"},
		{ID: "2", Status: ItemFailed, Reason: reasonItemDestExists},
		{ID: "3", Status: ItemSkipped, Reason: reasonItemStopped},
	}
	f.env.Stopped = func(context.Context) error { return ErrPause }
	f.fake.ResetRequests()
	res, err := NewReorganize().Execute(bg, f.env, canon, resume)
	if !errors.Is(err, ErrPause) || statuses(res.Items) != "1=done 2=failed 3=skipped" ||
		res.Items[0].ETagAfter != "e1" || res.Items[1].Reason != reasonItemDestExists || res.Items[2].Reason != reasonItemStopped {
		t.Fatalf("records = %+v %v", res.Items, err)
	}
	if n := len(f.fake.Requests()); n != 0 {
		t.Fatalf("%d requests", n)
	}
}

// Only a check that found an item undone contradicts the call's own done
// record (a reconcile's "it had not run when this was checked" did look);
// a later record that merely did not look at it does not.
func TestMergeItemsANotRunRecordIsNoContradiction(t *testing.T) {
	own := []ItemRecord{{ID: "1", Status: ItemDone, ETagAfter: "own"}, {ID: "2", Status: ItemDone}, {ID: "3", Status: ItemDone}, {ID: "4", Status: ItemDone}}
	found := []ItemRecord{
		{ID: "1", Status: ItemSkipped, Reason: reasonItemStopped},
		{ID: "2", Status: ItemUnknown, Reason: reasonItemNotRunYet},
		{ID: "3", Status: ItemSkipped, Reason: reasonItemChanged},
		{ID: "4", Status: ItemUnknown, Reason: reasonItemUnknownMove},
	}
	got := MergeItems(own, found)
	// "it had not run when this was checked" is a finding: the check looked
	for i, want := range []string{"", reasonItemContradicted, reasonItemContradicted, reasonItemContradicted} {
		if got[i].Status != ItemDone || got[i].Reason != want {
			t.Fatalf("item %d = %+v, want done %q", i+1, got[i], want)
		}
	}
}

// A source that reports no ETag cannot be bound to the approval: Prepare
// refuses it instead of preparing a call Execute must refuse.
func TestReorganizePrepareRefusesASourceWithoutAnETag(t *testing.T) {
	f := tidyFixture(t)
	f.fake.ClearETag(testDrive, "/Downloads/setup.exe")
	_, err := NewReorganize().Prepare(bg, f.env, json.RawMessage(tidyArgs))
	if !errors.Is(err, ErrRefused) || !strings.Contains(err.Error(), "no ETag") {
		t.Fatalf("Prepare = %v", err)
	}
}

// Reconcile checks nested new folders once each: the requests grow
// linearly with the depth, not quadratically.
func TestReorganizeReconcileChecksNestedFoldersOnce(t *testing.T) {
	f := newFixture(t)
	f.put("/D/x.txt", "x")
	var items []string
	p := "/D"
	for i := 1; i <= 12; i++ {
		p += fmt.Sprintf("/L%d", i)
		items = append(items, fmt.Sprintf(`{"id":"%d","op":"mkdir","path":"%s"}`, i, p))
	}
	canon, info, _ := prepareReorg(t, f, `{"base":"/D","items":[`+strings.Join(items, ",")+`]}`)
	if _, err := NewReorganize().Execute(bg, f.env, canon, info); err != nil {
		t.Fatal(err)
	}
	f.fake.ResetRequests()
	r, err := NewReorganize().(Reconciler).Reconcile(bg, f.env, canon, info)
	if err != nil || r.State != ReconDone {
		t.Fatalf("reconcile = %v %v", r.State, err)
	}
	if n := len(f.fake.Requests()); n > 2*12 {
		t.Fatalf("%d requests for 12 nested folders, want at most 24", n)
	}
}

// A 401 refuses a request before it does anything: the batch stops
// cleanly there (ErrStopped with ErrPause, so the call is suspended) and
// the 401 is reported.
func TestReorganizeA401StopsTheBatchCleanly(t *testing.T) {
	f := tidyFixture(t)
	canon, info, _ := prepareReorg(t, f, tidyArgs)
	f.fake.Fail("MOVE", davBase+"/Downloads/inv-0425.pdf", http.StatusUnauthorized, 1)
	res, err := NewReorganize().Execute(bg, f.env, canon, info)
	if !errors.Is(err, ErrStopped) || !errors.Is(err, ErrPause) || !errors.Is(err, ocisclient.ErrUnauthorized) ||
		statuses(res.Items) != "1=done 2=skipped 3=skipped" || res.Items[1].Reason != reasonItemStopped {
		t.Fatalf("records = %+v %v", res.Items, err)
	}
}

// A resumed Execute over nested new folders that already exist lists each
// folder once (its own cache, dropped after every request that changed
// something): linear, not quadratic.
func TestReorganizeAResumeChecksNestedFoldersOnce(t *testing.T) {
	f := newFixture(t)
	f.put("/D/x.txt", "x")
	var items []string
	p := "/D"
	for i := 1; i <= 12; i++ {
		p += fmt.Sprintf("/L%d", i)
		items = append(items, fmt.Sprintf(`{"id":"%d","op":"mkdir","path":"%s"}`, i, p))
	}
	canon, info, _ := prepareReorg(t, f, `{"base":"/D","items":[`+strings.Join(items, ",")+`]}`)
	if _, err := NewReorganize().Execute(bg, f.env, canon, info); err != nil {
		t.Fatal(err)
	}
	f.fake.ResetRequests()
	res, err := NewReorganize().Execute(bg, f.env, canon, resumed(info))
	if err != nil || !res.Items[0].Observed || !res.Items[11].Observed {
		t.Fatalf("resume = %+v %v", res.Items, err)
	}
	// per item a refused MKCOL and a stat, and one listing per folder
	if n := len(f.fake.Requests()); n > 3*12 {
		t.Fatalf("%d requests for 12 nested folders, want at most 36", n)
	}
}

// The cache never outlives a change: a folder found not the call's before
// a move into it is listed again after the move.
func TestReorganizeTheResumeCacheIsDroppedAfterAChange(t *testing.T) {
	r := reorgRun{oursSeen: map[string]bool{"/D/A": false}}
	r.changed()
	if len(r.oursSeen) != 0 {
		t.Fatalf("cache = %v", r.oursSeen)
	}
}

// Every fixed reason is classified: either it says the item was not looked
// at (no contradiction of an own done record) or it is a finding.
func TestEveryItemReasonIsClassified(t *testing.T) {
	notLooked := map[string]bool{
		reasonItemStopped: true, reasonItemNotRun: true, reasonItemAfterCheck: true, reasonItemUncheckable: true,
		reasonItemNotChecked: true, reasonItemRetryStopped: true, reasonItemTrashReplaced: true,
		reasonItemJobEnded: true,
	}
	for _, r := range []string{reasonItemChanged, reasonItemGone, reasonItemAlready, reasonItemTrashGone, reasonItemNoFolder,
		reasonItemDestExists, reasonItemNoParent, reasonItemForbidden, reasonItemUncertain, reasonItemNotRun, reasonItemNotRunYet,
		reasonItemMkdirTaken, reasonItemUnknownMove, reasonItemNotDir, reasonItemRefused, reasonItemFolderExists,
		reasonItemAtDestination, reasonItemNotChecked, reasonItemPathChanged, reasonItemRetryStopped, reasonItemStopped,
		reasonItemUncheckable, reasonItemAfterCheck, reasonItemContradicted, reasonItemMoveAmbiguous, reasonItemTrashReplaced,
		reasonItemJobEnded, reasonItemNotEmpty, reasonItemNotInTrash, reasonItemNoVersion, reasonItemNotAFolder,
		reasonItemRestoreTaken} {
		for _, st := range []string{ItemSkipped, ItemUnknown, ItemFailed} {
			if got := notChecked(ItemRecord{Status: st, Reason: r}); got != notLooked[r] {
				t.Errorf("notChecked(%s, %q) = %v", st, r, got)
			}
		}
	}
}

// A source check that fails without a definite answer (an outage) before
// any changing request is a clean stop: the item and the rest did not run
// and the call is suspended (ErrPause) to try again soon.
func TestReorganizeAFailedSourceCheckIsACleanStop(t *testing.T) {
	f := tidyFixture(t)
	canon, info, _ := prepareReorg(t, f, tidyArgs)
	f.fake.Fail("PROPFIND", davBase+"/Downloads/inv-0425.pdf", http.StatusServiceUnavailable, 1)
	res, err := NewReorganize().Execute(bg, f.env, canon, info)
	if !errors.Is(err, ErrStopped) || !errors.Is(err, ErrPause) || !errors.Is(err, ErrCheckFailed) ||
		statuses(res.Items) != "1=done 2=skipped 3=skipped" || res.Items[1].Reason != reasonItemUncheckable {
		t.Fatalf("records = %+v %v", res.Items, err)
	}
}

// Merging the call's own records twice changes nothing: a contradiction
// the first merge marked survives the second (the executor merges the own
// records again after resolve already did).
func TestMergeItemsIsIdempotent(t *testing.T) {
	own := []ItemRecord{
		{ID: "1", Status: ItemDone, ETagAfter: "own"},
		{ID: "2", Status: ItemDone},
		{ID: "3", Status: ItemSkipped, Reason: reasonItemChanged},
		{ID: "4", Status: ItemDone, Observed: true},
		{ID: "5", Status: ItemSkipped, Reason: reasonItemStopped},
	}
	found := []ItemRecord{
		{ID: "1", Status: ItemUnknown, Reason: reasonItemNotRunYet},
		{ID: "2", Status: ItemSkipped, Reason: reasonItemStopped},
		{ID: "3", Status: ItemDone, Observed: true},
		{ID: "4", Status: ItemFailed, Reason: reasonItemGone},
		{ID: "5", Status: ItemDone},
	}
	once := MergeItems(own, found)
	if once[0].Reason != reasonItemContradicted {
		t.Fatalf("first merge = %+v", once[0])
	}
	if twice := MergeItems(own, once); !reflect.DeepEqual(twice, once) {
		t.Fatalf("merged twice:\n%+v\nonce:\n%+v", twice, once)
	}
}

// A change that oCIS clearly refused (a MOVE answered 404, a MKCOL answered
// as existing) did nothing: a follow-up read that then fails is a clean
// stop (suspended, ErrCheckFailed), never an unknown outcome.
func TestAFailedReadAfterARefusedChangeIsACleanStop(t *testing.T) {
	t.Run("move", func(t *testing.T) {
		f := tidyFixture(t)
		canon, info, _ := prepareReorg(t, f, tidyArgs)
		src := davBase + "/Downloads/inv-0425.pdf"
		f.fake.Fail("MOVE", src, http.StatusNotFound, 1)
		// the source check before the MOVE passes, the one after it fails
		f.fake.After("PROPFIND", src, 1, func() { f.fake.Fail("PROPFIND", src, http.StatusServiceUnavailable, 1) })
		res, err := NewReorganize().Execute(bg, f.env, canon, info)
		if !errors.Is(err, ErrStopped) || !errors.Is(err, ErrPause) || !errors.Is(err, ErrCheckFailed) ||
			statuses(res.Items) != "1=done 2=skipped 3=skipped" || res.Items[1].Reason != reasonItemUncheckable {
			t.Fatalf("records = %+v %v", res.Items, err)
		}
	})
	t.Run("mkdir", func(t *testing.T) {
		f := tidyFixture(t)
		canon, info, _ := prepareReorg(t, f, tidyArgs)
		dir := davBase + "/Downloads/Invoices"
		f.fake.Fail("MKCOL", dir, http.StatusMethodNotAllowed, 1)
		f.fake.Fail("PROPFIND", dir, http.StatusServiceUnavailable, 1)
		res, err := NewReorganize().Execute(bg, f.env, canon, info)
		if !errors.Is(err, ErrStopped) || !errors.Is(err, ErrPause) || !errors.Is(err, ErrCheckFailed) ||
			statuses(res.Items) != "1=skipped 2=skipped 3=skipped" || res.Items[0].Reason != reasonItemUncheckable {
			t.Fatalf("records = %+v %v", res.Items, err)
		}
	})
}

// replacedSource leaves the world of a lost response: the earlier
// attempt's MKCOL and MOVE (and, with trash, its DELETE) landed, then the
// user created new files at the source paths.
func replacedSource(t *testing.T, f fixture, trash bool) {
	t.Helper()
	c := f.env.Files
	if err := c.Mkcol(bg, f.env.Creds, f.env.DriveID, "/Downloads/Invoices"); err != nil {
		t.Fatal(err)
	}
	if err := c.Move(bg, f.env.Creds, f.env.DriveID, "/Downloads/inv-0425.pdf", "/Downloads/Invoices/inv-0425.pdf"); err != nil {
		t.Fatal(err)
	}
	f.put("/Downloads/inv-0425.pdf", "a new invoice")
	if trash {
		if err := c.Delete(bg, f.env.Creds, f.env.DriveID, "/Downloads/setup.exe"); err != nil {
			t.Fatal(err)
		}
		f.put("/Downloads/setup.exe", "a new installer")
	}
}

// A source path that holds a different item on a resume or a reconcile is
// not "the source changed" without a look at the destination: the moved
// item at its destination is the call's work (observed), something else
// there is unknown, and a trash item whose path was recreated cannot be
// verified (unknown, never a definite skip).
func TestAReplacedSourceIsCheckedAtItsDestination(t *testing.T) {
	t.Run("resume: moved", func(t *testing.T) {
		f := tidyFixture(t)
		canon, info, _ := prepareReorg(t, f, tidyArgs)
		replacedSource(t, f, false)
		res, err := NewReorganize().Execute(bg, f.env, canon, resumed(info))
		if err != nil || statuses(res.Items) != "1=done 2=done 3=done" || !res.Items[1].Observed {
			t.Fatalf("records = %+v %v", res.Items, err)
		}
	})
	t.Run("resume: something else at the destination", func(t *testing.T) {
		f := tidyFixture(t)
		canon, info, _ := prepareReorg(t, f, tidyArgs)
		replacedSource(t, f, false)
		f.put("/Downloads/Invoices/inv-0425.pdf", "edited at the destination")
		// the suspended attempt recorded its MKCOL (else the folder, now
		// holding something else, is not the call's)
		info = resumed(info)
		info.Prior = []ItemRecord{{ID: "1", Op: reorgOpMkdir, Path: "/Downloads/Invoices", Status: ItemDone}}
		res, err := NewReorganize().Execute(bg, f.env, canon, info)
		if err == nil || statuses(res.Items) != "1=done 2=unknown 3=unknown" || res.Items[1].Reason != reasonItemMoveAmbiguous {
			t.Fatalf("records = %+v %v", res.Items, err)
		}
	})
	t.Run("resume: the destination cannot be read", func(t *testing.T) {
		f := tidyFixture(t)
		canon, info, _ := prepareReorg(t, f, tidyArgs)
		replacedSource(t, f, false)
		f.fake.Fail("PROPFIND", davBase+"/Downloads/Invoices/inv-0425.pdf", http.StatusForbidden, -1)
		info = resumed(info)
		info.Prior = []ItemRecord{{ID: "1", Op: reorgOpMkdir, Path: "/Downloads/Invoices", Status: ItemDone}}
		res, err := NewReorganize().Execute(bg, f.env, canon, info)
		// unknown, as in Reconcile: never a definite failure
		if err == nil || statuses(res.Items) != "1=done 2=unknown 3=unknown" || res.Items[1].Reason != reasonItemMoveAmbiguous {
			t.Fatalf("records = %+v %v", res.Items, err)
		}
	})
	t.Run("resume: trash recreated", func(t *testing.T) {
		f := tidyFixture(t)
		canon, info, _ := prepareReorg(t, f, tidyArgs)
		replacedSource(t, f, true)
		res, err := NewReorganize().Execute(bg, f.env, canon, resumed(info))
		if err == nil || statuses(res.Items) != "1=done 2=done 3=unknown" || res.Items[2].Reason != reasonItemTrashReplaced {
			t.Fatalf("records = %+v %v", res.Items, err)
		}
	})
	t.Run("first attempt: a changed source is skipped", func(t *testing.T) {
		f := tidyFixture(t)
		canon, info, _ := prepareReorg(t, f, tidyArgs)
		f.put("/Downloads/inv-0425.pdf", "edited")
		res, err := NewReorganize().Execute(bg, f.env, canon, info)
		if err != nil || statuses(res.Items) != "1=done 2=skipped 3=done" || res.Items[1].Reason != reasonItemChanged {
			t.Fatalf("records = %+v %v", res.Items, err)
		}
	})
	t.Run("resume: edited, not moved", func(t *testing.T) {
		f := tidyFixture(t)
		canon, info, _ := prepareReorg(t, f, tidyArgs)
		f.put("/Downloads/inv-0425.pdf", "edited")
		res, err := NewReorganize().Execute(bg, f.env, canon, resumed(info))
		if err != nil || statuses(res.Items) != "1=done 2=skipped 3=done" || res.Items[1].Reason != reasonItemChanged {
			t.Fatalf("records = %+v %v", res.Items, err)
		}
	})
	t.Run("reconcile", func(t *testing.T) {
		f := tidyFixture(t)
		canon, info, _ := prepareReorg(t, f, tidyArgs)
		replacedSource(t, f, false)
		rec, err := NewReorganize().(Reconciler).Reconcile(bg, f.env, canon, info)
		if err != nil || rec.State != ReconRetry || statuses(rec.Result.Items) != "1=done 2=done 3=unknown" ||
			rec.Result.Items[2].Reason != reasonItemNotRunYet || !rec.Result.Items[1].Observed {
			t.Fatalf("reconcile = %+v %v", rec, err)
		}
	})
	t.Run("reconcile: something else at the destination", func(t *testing.T) {
		f := tidyFixture(t)
		canon, info, _ := prepareReorg(t, f, tidyArgs)
		replacedSource(t, f, false)
		f.put("/Downloads/Invoices/inv-0425.pdf", "edited at the destination")
		rec, err := NewReorganize().(Reconciler).Reconcile(bg, f.env, canon, info)
		if err != nil || rec.State != ReconUnknown || rec.Result.Items[1].Status != ItemUnknown || rec.Result.Items[1].Reason != reasonItemMoveAmbiguous {
			t.Fatalf("reconcile = %+v %v", rec, err)
		}
	})
	t.Run("reconcile: trash recreated", func(t *testing.T) {
		f := tidyFixture(t)
		canon, info, _ := prepareReorg(t, f, tidyArgs)
		replacedSource(t, f, true)
		rec, err := NewReorganize().(Reconciler).Reconcile(bg, f.env, canon, info)
		if err != nil || rec.State != ReconUnknown || statuses(rec.Result.Items) != "1=done 2=done 3=unknown" ||
			rec.Result.Items[2].Reason != reasonItemTrashReplaced {
			t.Fatalf("reconcile = %+v %v", rec, err)
		}
	})
}

// Own records beyond the found ones (a shorter later record list) are kept.
func TestMergeItemsKeepsOwnRecordsBeyondTheFoundOnes(t *testing.T) {
	own := []ItemRecord{{ID: "1", Status: ItemDone}, {ID: "2", Status: ItemDone}, {ID: "3", Status: ItemSkipped, Reason: reasonItemChanged}}
	found := []ItemRecord{{ID: "1", Status: ItemDone, Observed: true}}
	got := MergeItems(own, found)
	if statuses(got) != "1=done 2=done 3=skipped" || got[0].Observed || got[2].Reason != reasonItemChanged {
		t.Fatalf("merged = %+v", got)
	}
	if again := MergeItems(own, got); !reflect.DeepEqual(again, got) {
		t.Fatalf("merged twice = %+v", again)
	}
}

// A batch stopped on a resume (retry rules) leaves the items after the
// stopped one unknown "not run by the retry, ...": an earlier attempt may
// have done them, as the executor's stoppedOutcome says.
func TestAStopOnAResumeLeavesTheRestForVerification(t *testing.T) {
	f := tidyFixture(t)
	canon, info, _ := prepareReorg(t, f, tidyArgs)
	checks := 0
	f.env.Stopped = func(context.Context) error {
		if checks++; checks == 2 {
			return errors.New("kill switch")
		}
		return nil
	}
	res, err := NewReorganize().Execute(bg, f.env, canon, resumed(info))
	if !errors.Is(err, ErrStopped) || statuses(res.Items) != "1=done 2=skipped 3=unknown" ||
		res.Items[1].Reason != reasonItemStopped || res.Items[2].Reason != reasonItemRetryStopped {
		t.Fatalf("records = %+v %v", res.Items, err)
	}
	// a first attempt's rest is skipped as before
	f2 := tidyFixture(t)
	canon, info, _ = prepareReorg(t, f2, tidyArgs)
	checks = 0
	f2.env.Stopped = f.env.Stopped
	res, err = NewReorganize().Execute(bg, f2.env, canon, info)
	if !errors.Is(err, ErrStopped) || statuses(res.Items) != "1=done 2=skipped 3=skipped" {
		t.Fatalf("first attempt records = %+v %v", res.Items, err)
	}
}
