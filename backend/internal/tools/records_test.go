package tools

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/owncloud/ocis-agent/backend/internal/ocisclient"
)

// oneItem returns the single item record of a single-request tool's result.
func oneItem(t *testing.T, res Result) ItemRecord {
	t.Helper()
	if len(res.Items) != 1 {
		t.Fatalf("items = %+v, want one record", res.Items)
	}
	return res.Items[0]
}

func TestWriteNewRecordsTheETagItWrote(t *testing.T) {
	f := newFixture(t)
	f.put("/docs/x", "")
	res, err := f.run(t, NewWriteNew(), `{"path":"/docs/new.md","content":"hi"}`)
	if err != nil {
		t.Fatal(err)
	}
	etag, _ := f.fake.ETag(testDrive, "/docs/new.md")
	rec := oneItem(t, res)
	if rec.ID != "1" || rec.Op != OpWriteNew || rec.Path != "/docs/new.md" || rec.Status != ItemDone || rec.ETagAfter != etag || rec.Observed {
		t.Fatalf("record = %+v, want write_new done with ETag %s", rec, etag)
	}
	if res.Summary != "created the file (2 bytes)" {
		t.Fatalf("summary = %q", res.Summary)
	}
}

func TestCreateFolderRecordsOnlyAFolderItCreated(t *testing.T) {
	f := newFixture(t)
	f.put("/docs/x", "")
	res, err := f.run(t, NewCreateFolder(), `{"path":"/docs/new"}`)
	if err != nil {
		t.Fatal(err)
	}
	if rec := oneItem(t, res); rec.Op != OpCreateFolder || rec.Path != "/docs/new" || rec.Status != ItemDone {
		t.Fatalf("record = %+v", rec)
	}
	// a folder the user created between the approval and the call is not
	// the call's: skipped, so an undo never trashes it
	if err := f.env.Files.Mkcol(bg, f.env.Creds, testDrive, "/docs/theirs"); err != nil {
		t.Fatal(err)
	}
	res, err = NewCreateFolder().Execute(bg, f.env, json.RawMessage(`{"path":"/docs/theirs"}`), ExecInfo{})
	if err != nil || res.Summary != "the folder already exists" {
		t.Fatalf("res = %+v %v", res, err)
	}
	if rec := oneItem(t, res); rec.Status != ItemSkipped || rec.Reason != reasonItemFolderExists {
		t.Fatalf("record = %+v, want skipped", rec)
	}
	// a reconcile that finds the folder cannot tell whose it is: observed
	rc, err := NewCreateFolder().(Reconciler).Reconcile(bg, f.env, json.RawMessage(`{"path":"/docs/theirs"}`), ExecInfo{})
	if err != nil || rc.State != ReconDone {
		t.Fatalf("reconcile = %+v %v", rc, err)
	}
	if rec := oneItem(t, rc.Result); rec.Status != ItemDone || !rec.Observed {
		t.Fatalf("reconciled record = %+v, want done and observed", rec)
	}
}

func TestMoveAndCopyRecordTheDestinationETag(t *testing.T) {
	f := newFixture(t)
	before := f.put("/docs/a.md", "a")
	res, err := f.run(t, NewMove(), `{"from":"/docs/a.md","to":"/docs/b.md"}`)
	if err != nil {
		t.Fatal(err)
	}
	rec := oneItem(t, res)
	if rec.Op != OpMove || rec.From != "/docs/a.md" || rec.To != "/docs/b.md" || rec.ETagAfter != before || rec.Status != ItemDone {
		t.Fatalf("move record = %+v, want the kept ETag %s", rec, before)
	}
	res, err = f.run(t, NewCopy(), `{"from":"/docs/b.md","to":"/docs/c.md"}`)
	if err != nil {
		t.Fatal(err)
	}
	etag, _ := f.fake.ETag(testDrive, "/docs/c.md")
	if rec := oneItem(t, res); rec.Op != OpCopy || rec.To != "/docs/c.md" || rec.ETagAfter != etag || rec.Status != ItemDone {
		t.Fatalf("copy record = %+v, want ETag %s", rec, etag)
	}
	rc, err := NewMove().(Reconciler).Reconcile(bg, f.env, json.RawMessage(`{"from":"/docs/a.md","to":"/docs/b.md"}`), ExecInfo{})
	if err != nil || rc.State != ReconDone {
		t.Fatalf("reconcile = %+v %v", rc, err)
	}
	if rec := oneItem(t, rc.Result); rec.Status != ItemDone || !rec.Observed || rec.ETagAfter != before {
		t.Fatalf("reconciled move = %+v", rec)
	}
}

func TestOverwriteRecordsTheFileAndTheVersionItSuperseded(t *testing.T) {
	f := newFixture(t)
	old := f.put("/docs/a.md", "old")
	res, err := f.run(t, NewOverwrite(), `{"path":"/docs/a.md","content":"new"}`)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := f.fake.FileID(testDrive, "/docs/a.md")
	etag, _ := f.fake.ETag(testDrive, "/docs/a.md")
	vs := f.fake.Versions(testDrive, "/docs/a.md")
	if len(vs) != 1 || vs[0].ETag != old {
		t.Fatalf("versions = %+v", vs)
	}
	rec := oneItem(t, res)
	if rec.Op != OpOverwrite || rec.Path != "/docs/a.md" || rec.ETagBefore != old || rec.ETagAfter != etag ||
		rec.FileID != id || rec.Version != vs[0].Key || rec.Status != ItemDone {
		t.Fatalf("record = %+v, want file %s version %s", rec, id, vs[0].Key)
	}
}

func TestOverwriteStillRecordsWhenTheVersionLookupFails(t *testing.T) {
	f := newFixture(t)
	f.put("/docs/a.md", "old")
	f.fake.Fail("PROPFIND", "/remote.php/dav/meta/", 500, 5)
	res, err := f.run(t, NewOverwrite(), `{"path":"/docs/a.md","content":"new"}`)
	if err != nil {
		t.Fatal(err)
	}
	if rec := oneItem(t, res); rec.Status != ItemDone || rec.Version != "" || rec.FileID == "" {
		t.Fatalf("record = %+v, want done without a version", rec)
	}
}

func TestDeleteRecordsTheTrashKey(t *testing.T) {
	f := newFixture(t)
	etag := f.put("/docs/a.md", "a")
	id, _ := f.fake.FileID(testDrive, "/docs/a.md")
	key, _ := ocisclient.TrashKey(id)
	res, err := f.run(t, NewDelete(), `{"path":"/docs/a.md"}`)
	if err != nil {
		t.Fatal(err)
	}
	rec := oneItem(t, res)
	if rec.Op != OpDelete || rec.Path != "/docs/a.md" || rec.ETagBefore != etag || rec.TrashKey != key || rec.FileID != id || rec.Status != ItemDone {
		t.Fatalf("record = %+v, want trash key %s", rec, key)
	}
	if tr := f.fake.Trash(testDrive); len(tr) != 1 || tr[0].Key != key {
		t.Fatalf("trash = %+v", tr)
	}
}

func TestADeleteWithoutAnAnswerKeepsItsRecordAsUnknown(t *testing.T) {
	f := newFixture(t)
	f.put("/docs/a.md", "a")
	args := `{"path":"/docs/a.md"}`
	p := prepared(t, f, NewDelete(), args)
	f.fake.Fail("DELETE", "/remote.php/dav/spaces/", 503, 1)
	res, err := NewDelete().Execute(bg, f.env, json.RawMessage(args), ExecInfo{TargetETag: p.TargetETag})
	if err == nil || errors.Is(err, ErrRefused) {
		t.Fatalf("err = %v, want an outcome without an answer", err)
	}
	if rec := oneItem(t, res); rec.Status != ItemUnknown || rec.TrashKey == "" {
		t.Fatalf("record = %+v, want unknown with the trash key", rec)
	}
}

func TestSingleToolRecordsLeaveTheSummariesAlone(t *testing.T) {
	f := newFixture(t)
	f.put("/docs/a.md", "a")
	res, err := f.run(t, NewDelete(), `{"path":"/docs/a.md"}`)
	if err != nil || !strings.HasPrefix(res.Summary, "deleted the item") {
		t.Fatalf("res = %+v %v", res, err)
	}
	// already gone: nothing the call did
	res, err = NewDelete().Execute(bg, f.env, json.RawMessage(`{"path":"/docs/a.md"}`), ExecInfo{TargetETag: `"x"`})
	if err != nil || res.Summary != "the item was already gone" {
		t.Fatalf("res = %+v %v", res, err)
	}
	if rec := oneItem(t, res); rec.Status != ItemSkipped {
		t.Fatalf("record = %+v, want skipped", rec)
	}
}

// A trash item of a reorganization whose DELETE got no answer keeps its
// trash key, so an undo can look for it in the trash.
func TestReorganizeAnUnansweredTrashKeepsItsTrashKey(t *testing.T) {
	f := tidyFixture(t)
	exeID, _ := f.fake.FileID(testDrive, "/Downloads/setup.exe")
	key, _ := ocisclient.TrashKey(exeID)
	canon, info, _ := prepareReorg(t, f, tidyArgs)
	f.fake.Fail("DELETE", "/remote.php/dav/spaces/", 503, 1)
	res, err := NewReorganize().Execute(bg, f.env, canon, info)
	if err == nil {
		t.Fatal("want the unknown outcome's error")
	}
	if rec := res.Items[2]; rec.Status != ItemUnknown || rec.TrashKey != key || rec.FileID != exeID {
		t.Fatalf("record = %+v, want unknown with key %s", rec, key)
	}
}
