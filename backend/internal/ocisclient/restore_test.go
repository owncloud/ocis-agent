package ocisclient

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestStatReturnsTheFileID(t *testing.T) {
	f := newFixture(t)
	f.s.PutFile(testDrive, "/a.md", []byte("a"))
	want, _ := f.s.FileID(testDrive, "/a.md")
	e, err := f.c.Stat(bg, f.cr, testDrive, "/a.md")
	if err != nil || e.ID != want || !strings.HasPrefix(e.ID, testDrive+"!") {
		t.Fatalf("stat = %+v %v, want id %q", e, err, want)
	}
	// listings do not ask for the file id (it would make large Depth 1
	// answers bigger): only Stat does
	f.s.ResetRequests()
	list, err := f.c.List(bg, f.cr, testDrive, "/")
	if err != nil || len(list) != 1 || list[0].ID != "" {
		t.Fatalf("list = %+v %v, want no id", list, err)
	}
	for _, r := range f.s.Requests() {
		if r.Method == "PROPFIND" && r.Header.Get("Depth") != "0" && strings.Contains(r.Body, "fileid") {
			t.Fatalf("a Depth %s PROPFIND asked for oc:fileid", r.Header.Get("Depth"))
		}
	}
}

// versionsFixture writes v1, v22, v333 to /v.txt and returns its file id
// and the ETags the three uploads returned.
func versionsFixture(t *testing.T, f fixture) (string, []string) {
	t.Helper()
	var etags []string
	for _, body := range []string{"v1", "v22", "v333"} {
		e, err := f.c.Put(bg, f.cr, testDrive, "/v.txt", []byte(body), "")
		if err != nil {
			t.Fatal(err)
		}
		etags = append(etags, e)
		f.s.Advance(time.Second)
	}
	e, err := f.c.Stat(bg, f.cr, testDrive, "/v.txt")
	if err != nil {
		t.Fatal(err)
	}
	return e.ID, etags
}

func TestListVersions(t *testing.T) {
	f := newFixture(t)
	fid, etags := versionsFixture(t, f)
	vs, err := f.c.ListVersions(bg, f.cr, testDrive, fid)
	if err != nil {
		t.Fatal(err)
	}
	if len(vs) != 2 {
		t.Fatalf("versions = %+v", vs)
	}
	// newest first; a version carries the ETag the file had while it was current
	if vs[0].ETag != etags[1] || vs[1].ETag != etags[0] || vs[0].Size != 3 || vs[1].Size != 2 || vs[0].ModTime.IsZero() {
		t.Fatalf("versions = %+v, etags %v", vs, etags)
	}
	node := fid[strings.Index(fid, "!")+1:]
	if !strings.HasPrefix(vs[0].Key, node+".REV.") {
		t.Fatalf("key = %q", vs[0].Key)
	}

	// a folder and a file written once have none
	if err := f.c.Mkcol(bg, f.cr, testDrive, "/d"); err != nil {
		t.Fatal(err)
	}
	d, _ := f.c.Stat(bg, f.cr, testDrive, "/d")
	if vs, err := f.c.ListVersions(bg, f.cr, testDrive, d.ID); err != nil || len(vs) != 0 {
		t.Fatalf("folder versions = %+v %v", vs, err)
	}
	if _, err := f.c.ListVersions(bg, f.cr, testDrive, testDrive+"!unknown"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown file id = %v", err)
	}
}

func TestRestoreVersion(t *testing.T) {
	f := newFixture(t)
	fid, _ := versionsFixture(t, f)
	vs, _ := f.c.ListVersions(bg, f.cr, testDrive, fid)
	before, _ := f.c.Stat(bg, f.cr, testDrive, "/v.txt")
	root, _ := f.c.Stat(bg, f.cr, testDrive, "/")

	if err := f.c.RestoreVersion(bg, f.cr, testDrive, "/v.txt", fid, vs[1].Key, curETag(t, f, "/v.txt")); err != nil {
		t.Fatal(err)
	}
	data, etag, err := f.c.Get(bg, f.cr, testDrive, "/v.txt", 100)
	if err != nil || string(data) != "v1" || etag == before.ETag || etag == vs[1].ETag {
		t.Fatalf("after restore %q %q %v", data, etag, err)
	}
	if r2, _ := f.c.Stat(bg, f.cr, testDrive, "/"); r2.ETag == root.ETag {
		t.Fatal("the restore must move the folder etags")
	}
	// the version is consumed and the replaced content is now the newest
	after, _ := f.c.ListVersions(bg, f.cr, testDrive, fid)
	if len(after) != 2 || after[0].ETag != before.ETag || after[1].Key == vs[1].Key || after[0].Key == vs[1].Key {
		t.Fatalf("versions after restore = %+v", after)
	}
	// COPY carried the file's own path as Destination, no Overwrite and no
	// If-Match header
	reqs := f.s.Requests()
	var copyReq *http.Header
	for i := range reqs {
		if reqs[i].Method == "COPY" {
			copyReq = &reqs[i].Header
		}
	}
	if copyReq == nil || copyReq.Get("Overwrite") != "" || copyReq.Get("If-Match") != "" || !strings.HasSuffix(copyReq.Get("Destination"), "/remote.php/dav/spaces/"+testDrive+"/v.txt") {
		t.Fatalf("COPY headers = %v", copyReq)
	}

	// an already restored key is an ambiguous 500: no sentinel, the caller
	// confirms with ListVersions
	err = f.c.RestoreVersion(bg, f.cr, testDrive, "/v.txt", fid, vs[1].Key, curETag(t, f, "/v.txt"))
	var se *StatusError
	if !errors.As(err, &se) || se.Status != 500 || se.Method != "COPY" || errors.Is(err, ErrNotFound) {
		t.Fatalf("already restored = %v", err)
	}
	if !strings.Contains(err.Error(), "/remote.php/dav/meta/") {
		t.Fatalf("error must name the path: %v", err)
	}
	if err := f.c.RestoreVersion(bg, f.cr, testDrive, "/v.txt", fid, "garbage", `"e"`); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("garbage key = %v", err)
	}
}

func TestVersionArgumentsAreValidated(t *testing.T) {
	f := newFixture(t)
	own := testDrive + "!n"
	for _, bad := range []string{"", ".", "..", "a/b", "a?b", "a#b", "a\x00b", "a\nb"} {
		for _, id := range []string{bad, testDrive + "!" + bad} {
			if _, err := f.c.ListVersions(bg, f.cr, testDrive, id); !errors.Is(err, ErrInvalidPath) {
				t.Errorf("ListVersions(%q) = %v", id, err)
			}
			if err := f.c.RestoreVersion(bg, f.cr, testDrive, "/a", id, "k", `"e"`); !errors.Is(err, ErrInvalidPath) {
				t.Errorf("RestoreVersion id %q = %v", id, err)
			}
		}
		if err := f.c.RestoreVersion(bg, f.cr, testDrive, "/a", own, bad, `"e"`); !errors.Is(err, ErrInvalidPath) {
			t.Errorf("RestoreVersion key %q = %v", bad, err)
		}
	}
	// a file id of another drive (or none at all) is refused
	for _, id := range []string{"other$drive!n", testDrive + "x!n", "n", testDrive + "!"} {
		if _, err := f.c.ListVersions(bg, f.cr, testDrive, id); !errors.Is(err, ErrInvalidPath) {
			t.Errorf("ListVersions(%q) = %v", id, err)
		}
		if err := f.c.RestoreVersion(bg, f.cr, testDrive, "/a", id, "k", `"e"`); !errors.Is(err, ErrInvalidPath) {
			t.Errorf("RestoreVersion id %q = %v", id, err)
		}
	}
	if err := f.c.RestoreVersion(bg, f.cr, testDrive, "/", own, "k", `"e"`); !errors.Is(err, ErrInvalidPath) {
		t.Errorf("RestoreVersion onto the root = %v", err)
	}
	if n := len(f.s.Requests()); n != 0 {
		t.Fatalf("%d request(s) were sent", n)
	}
}

func TestRestoreVersionRefusesAPathOfAnotherFile(t *testing.T) {
	f := newFixture(t)
	fid, _ := versionsFixture(t, f)
	vs, _ := f.c.ListVersions(bg, f.cr, testDrive, fid)
	f.s.PutFile(testDrive, "/other.txt", []byte("other"))
	f.s.ResetRequests()
	for _, p := range []string{"/other.txt", "/missing.txt", "/dir"} {
		if p == "/dir" {
			f.s.PutFile(testDrive, "/dir/x", []byte("x"))
		}
		err := f.c.RestoreVersion(bg, f.cr, testDrive, p, fid, vs[0].Key, `"e"`)
		if p == "/missing.txt" {
			if !errors.Is(err, ErrNotFound) {
				t.Errorf("RestoreVersion at a missing path = %v", err)
			}
			continue
		}
		if !errors.Is(err, ErrPrecondition) {
			t.Errorf("RestoreVersion at %s = %v, want ErrPrecondition", p, err)
		}
	}
	for _, r := range f.s.Requests() {
		if r.Method == "COPY" {
			t.Fatal("no COPY may be sent when the path names another file")
		}
	}
	if data, _, _ := f.s.File(testDrive, "/v.txt"); string(data) != "v333" {
		t.Fatalf("the file changed: %q", data)
	}
}

func TestRestoreVersionChecksTheExpectedETag(t *testing.T) {
	f := newFixture(t)
	fid, _ := versionsFixture(t, f)
	vs, _ := f.c.ListVersions(bg, f.cr, testDrive, fid)
	cur, _ := f.c.Stat(bg, f.cr, testDrive, "/v.txt")
	f.s.ResetRequests()
	if err := f.c.RestoreVersion(bg, f.cr, testDrive, "/v.txt", fid, vs[0].Key, `"stale"`); !errors.Is(err, ErrPrecondition) {
		t.Fatalf("stale expected ETag = %v", err)
	}
	for _, r := range f.s.Requests() {
		if r.Method == "COPY" {
			t.Fatal("no COPY may be sent for a stale ETag")
		}
	}
	if err := f.c.RestoreVersion(bg, f.cr, testDrive, "/v.txt", fid, vs[0].Key, cur.ETag); err != nil {
		t.Fatalf("matching expected ETag = %v", err)
	}
	if err := f.c.RestoreVersion(bg, f.cr, testDrive, "/v.txt", fid, vs[1].Key, "bad\netag"); err == nil {
		t.Fatal("an ETag with a line break must be refused")
	}
}

// moveAfterCopy proxies to the fake and, once a COPY has been answered, moves
// /v.txt to /moved.txt (the file moves between the restore and its check).
func moveAfterCopy(t *testing.T, f fixture) *Client {
	t.Helper()
	target, _ := url.Parse(f.s.URL)
	proxy := httputil.NewSingleHostReverseProxy(target)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxy.ServeHTTP(w, r)
		if r.Method == "COPY" {
			req, _ := http.NewRequest("MOVE", f.s.URL+"/remote.php/dav/spaces/"+testDrive+"/v.txt", nil)
			req.SetBasicAuth("einstein", testPass)
			req.Header.Set("Destination", f.s.URL+"/remote.php/dav/spaces/"+testDrive+"/moved.txt")
			if resp, err := http.DefaultClient.Do(req); err == nil {
				resp.Body.Close()
			}
		}
	}))
	t.Cleanup(srv.Close)
	return mustClient(t, srv.URL)
}

func TestRestoreVersionReportsAFileThatMovedAway(t *testing.T) {
	f := newFixture(t)
	fid, _ := versionsFixture(t, f)
	vs, _ := f.c.ListVersions(bg, f.cr, testDrive, fid)
	err := moveAfterCopy(t, f).RestoreVersion(bg, f.cr, testDrive, "/v.txt", fid, vs[1].Key, curETag(t, f, "/v.txt"))
	if !errors.Is(err, ErrRestoreUnconfirmed) {
		t.Fatalf("file moved during the restore = %v, want ErrRestoreUnconfirmed", err)
	}
	// the check's own error (here a 404) must not leak out as a sentinel: the
	// restore happened, it is not a certain failure
	for _, other := range []error{ErrNotFound, ErrUnauthorized, ErrForbidden, context.Canceled, context.DeadlineExceeded} {
		if errors.Is(err, other) {
			t.Fatalf("unconfirmed restore also matches %v: %v", other, err)
		}
	}
	if data, _, _ := f.s.File(testDrive, "/moved.txt"); string(data) != "v1" {
		t.Fatalf("the restore itself happened: %q", data)
	}
}

func TestRestoreVersionUnconfirmedWhenTheCheckFails(t *testing.T) {
	f := newFixture(t)
	fid, _ := versionsFixture(t, f)
	vs, _ := f.c.ListVersions(bg, f.cr, testDrive, fid)
	// the stat before the COPY succeeds, the one after it gets a 401
	etag := curETag(t, f, "/v.txt")
	f.s.FailAfter("PROPFIND", "/remote.php/dav/spaces/", 401, 1, 1)
	err := f.c.RestoreVersion(bg, f.cr, testDrive, "/v.txt", fid, vs[1].Key, etag)
	if !errors.Is(err, ErrRestoreUnconfirmed) || errors.Is(err, ErrUnauthorized) {
		t.Fatalf("failed check = %v, want ErrRestoreUnconfirmed only", err)
	}
	if data, _, _ := f.s.File(testDrive, "/v.txt"); string(data) != "v1" {
		t.Fatalf("the restore happened: %q", data)
	}
}

func TestRestoreVersionRefusesAKeyOfAnotherFile(t *testing.T) {
	f := newFixture(t)
	fid, _ := versionsFixture(t, f)
	f.s.PutFile(testDrive, "/b.txt", []byte("b1"))
	f.s.PutFile(testDrive, "/b.txt", []byte("b2"))
	b, _ := f.c.Stat(bg, f.cr, testDrive, "/b.txt")
	bvs, _ := f.c.ListVersions(bg, f.cr, testDrive, b.ID)
	node, _ := TrashKey(fid)
	f.s.ResetRequests()
	for _, k := range []string{bvs[0].Key, "garbage", node, node + ".REV", "x" + node + ".REV.2020-01-01T00:00:00Z"} {
		if err := f.c.RestoreVersion(bg, f.cr, testDrive, "/v.txt", fid, k, `"e"`); !errors.Is(err, ErrInvalidPath) {
			t.Errorf("key %q = %v, want ErrInvalidPath", k, err)
		}
	}
	if n := len(f.s.Requests()); n != 0 {
		t.Fatalf("%d request(s) were sent", n)
	}
	if data, _, _ := f.s.File(testDrive, "/b.txt"); string(data) != "b2" {
		t.Fatalf("b.txt changed: %q", data)
	}
}

func TestNoMethodCanAddressTheTrashAsADrive(t *testing.T) {
	f := newFixture(t)
	f.s.PutFile(testDrive, "/a.txt", []byte("a"))
	if err := f.c.Delete(bg, f.cr, testDrive, "/a.txt"); err != nil {
		t.Fatal(err)
	}
	f.s.ResetRequests()
	for _, d := range []string{"trash-bin", "Trash-Bin"} {
		for _, p := range []string{"/" + testDrive, "/" + testDrive + "/x"} {
			if err := f.c.Delete(bg, f.cr, d, p); !errors.Is(err, ErrInvalidPath) {
				t.Errorf("Delete(%q, %q) = %v", d, p, err)
			}
			if _, err := f.c.Stat(bg, f.cr, d, p); !errors.Is(err, ErrInvalidPath) {
				t.Errorf("Stat(%q, %q) = %v", d, p, err)
			}
			if err := f.c.Move(bg, f.cr, d, p, "/y"); !errors.Is(err, ErrInvalidPath) {
				t.Errorf("Move(%q) = %v", d, err)
			}
			if _, err := f.c.Put(bg, f.cr, d, p, []byte("x"), ""); !errors.Is(err, ErrInvalidPath) {
				t.Errorf("Put(%q) = %v", d, err)
			}
		}
		if _, err := f.c.ListTrash(bg, f.cr, d); !errors.Is(err, ErrInvalidPath) {
			t.Errorf("ListTrash(%q) = %v", d, err)
		}
		if err := f.c.RestoreTrash(bg, f.cr, d, "k", "/x"); !errors.Is(err, ErrInvalidPath) {
			t.Errorf("RestoreTrash(%q) = %v", d, err)
		}
	}
	for _, r := range f.s.Requests() {
		if strings.HasPrefix(r.Path, "/remote.php/dav/spaces/trash-bin") && r.Method != "PROPFIND" && r.Method != "MOVE" {
			t.Fatalf("a %s reached the trash: %s", r.Method, r.Path)
		}
	}
	if len(f.s.Trash(testDrive)) != 1 {
		t.Fatal("the trash must be intact")
	}
}

func curETag(t *testing.T, f fixture, p string) string {
	t.Helper()
	e, err := f.c.Stat(bg, f.cr, testDrive, p)
	if err != nil {
		t.Fatal(err)
	}
	return e.ETag
}

func TestRestoreVersionNeedsAnExpectedETag(t *testing.T) {
	f := newFixture(t)
	fid, _ := versionsFixture(t, f)
	vs, _ := f.c.ListVersions(bg, f.cr, testDrive, fid)
	f.s.ResetRequests()
	for _, e := range []string{"", "bad\netag", "a\rb"} {
		if err := f.c.RestoreVersion(bg, f.cr, testDrive, "/v.txt", fid, vs[0].Key, e); !errors.Is(err, ErrInvalid) {
			t.Errorf("expected ETag %q = %v, want ErrInvalid", e, err)
		}
	}
	if n := len(f.s.Requests()); n != 0 {
		t.Fatalf("%d request(s) were sent", n)
	}
}

// closingServer reads each request and closes the connection without an
// answer: the request may have been applied, the client cannot know.
func closingServer(t *testing.T) *Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "PROPFIND" {
			w.WriteHeader(http.StatusMultiStatus)
			_, _ = w.Write([]byte(`<d:multistatus xmlns:d="DAV:" xmlns:oc="http://owncloud.org/ns"><d:response><d:href>/remote.php/dav/spaces/s$p/v.txt</d:href><d:propstat><d:prop><oc:fileid>s$p!n</oc:fileid><d:getetag>"e"</d:getetag></d:prop></d:propstat></d:response></d:multistatus>`))
			return
		}
		conn, _, err := w.(http.Hijacker).Hijack()
		if err == nil {
			conn.Close()
		}
	}))
	t.Cleanup(srv.Close)
	return mustClient(t, srv.URL)
}

func TestRestoreOutcomeUnknown(t *testing.T) {
	f := newFixture(t)
	fid, _ := versionsFixture(t, f)
	vs, _ := f.c.ListVersions(bg, f.cr, testDrive, fid)

	// 5xx other than the measured 500 of an unknown key: unknown
	for _, code := range []int{502, 503, 504} {
		f.s.Fail("COPY", "/remote.php/dav/meta/", code, 1)
		err := f.c.RestoreVersion(bg, f.cr, testDrive, "/v.txt", fid, vs[0].Key, curETag(t, f, "/v.txt"))
		if !errors.Is(err, ErrOutcomeUnknown) || errors.Is(err, ErrRestoreUnconfirmed) {
			t.Errorf("COPY %d = %v, want ErrOutcomeUnknown", code, err)
		}
	}
	// the 500 is definite (key unknown or already restored)
	f.s.Fail("COPY", "/remote.php/dav/meta/", 500, 1)
	if err := f.c.RestoreVersion(bg, f.cr, testDrive, "/v.txt", fid, vs[0].Key, curETag(t, f, "/v.txt")); errors.Is(err, ErrOutcomeUnknown) {
		t.Errorf("COPY 500 = %v, must not be unknown", err)
	}
	// a dropped connection: unknown
	err := closingServer(t).RestoreVersion(bg, AppToken("u", "t"), "s$p", "/v.txt", "s$p!n", "n.REV.2026-12-14T15:40:03.520858763Z", `"e"`)
	if !errors.Is(err, ErrOutcomeUnknown) {
		t.Errorf("dropped connection = %v, want ErrOutcomeUnknown", err)
	}
	if err := closingServer(t).RestoreTrash(bg, AppToken("u", "t"), "s$p", "k", "/x"); !errors.Is(err, ErrOutcomeUnknown) {
		t.Errorf("dropped connection (trash) = %v, want ErrOutcomeUnknown", err)
	}

	// trash: every 5xx and a lost response are unknown
	f.s.PutFile(testDrive, "/t.txt", []byte("t"))
	key, _ := TrashKey(func() string { e, _ := f.c.Stat(bg, f.cr, testDrive, "/t.txt"); return e.ID }())
	if err := f.c.Delete(bg, f.cr, testDrive, "/t.txt"); err != nil {
		t.Fatal(err)
	}
	for _, code := range []int{500, 502, 503} {
		f.s.Fail("MOVE", "/remote.php/dav/spaces/trash-bin/", code, 1)
		if err := f.c.RestoreTrash(bg, f.cr, testDrive, key, "/t.txt"); !errors.Is(err, ErrOutcomeUnknown) {
			t.Errorf("MOVE %d = %v, want ErrOutcomeUnknown", code, err)
		}
	}
	lost := f.s.LoseResponse("MOVE", "/remote.php/dav/spaces/trash-bin/", 1)
	ctx, cancel := context.WithCancel(bg)
	go func() { <-lost; cancel() }()
	if err := f.c.RestoreTrash(ctx, f.cr, testDrive, key, "/t.txt"); !errors.Is(err, ErrOutcomeUnknown) || !errors.Is(err, context.Canceled) {
		t.Fatalf("lost MOVE = %v, want ErrOutcomeUnknown and context.Canceled", err)
	}
	// the restore happened: a retry now says the key is gone, which after an
	// unknown outcome is reconciled with a Stat of the destination
	if err := f.c.RestoreTrash(bg, f.cr, testDrive, key, "/t.txt"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("retry = %v", err)
	}
	if e, err := f.c.Stat(bg, f.cr, testDrive, "/t.txt"); err != nil || e.ID == "" {
		t.Fatalf("the restored file must be there: %+v %v", e, err)
	}
	// refusals before sending are not unknown
	if err := f.c.RestoreTrash(bg, Creds{}, testDrive, key, "/t.txt"); !errors.Is(err, ErrNoCredentials) || errors.Is(err, ErrOutcomeUnknown) {
		t.Fatalf("no credentials = %v", err)
	}
}

func TestListTrashBlanksUnsafeNames(t *testing.T) {
	const self = `<d:response><d:href>/remote.php/dav/spaces/trash-bin/dr/</d:href></d:response>`
	for _, name := range []string{"a&#x9;b", "a&#xA;b", "a\u0085b", "a\u2028b", "a\u202Eb", "a\u2066b", "a\u200Fb", "a\u061Cb"} {
		n := name
		body := `<d:multistatus xmlns:d="DAV:" xmlns:oc="http://owncloud.org/ns">` + self + `<d:response><d:href>/remote.php/dav/spaces/trash-bin/dr/k</d:href><d:propstat><d:prop><oc:trashbin-original-filename>` + n +
			`</oc:trashbin-original-filename><oc:trashbin-original-location>d/` + n + `</oc:trashbin-original-location></d:prop></d:propstat></d:response></d:multistatus>`
		items, err := serveMultistatus(t, body).ListTrash(bg, AppToken("u", "t"), "dr")
		if err != nil || len(items) != 1 || items[0].Name != "" || items[0].OriginalPath != "" || items[0].Key != "k" {
			t.Errorf("name %q = %+v %v, want the item without name and path", name, items, err)
		}
	}
}

func TestListVersionsRefusesForeignKeysAndSortsFallbacksLast(t *testing.T) {
	entry := func(k, mod string) string {
		return `<d:response><d:href>/remote.php/dav/meta/s$p%21n/v/` + k + `</d:href><d:propstat><d:prop><d:getetag>"` + k + `"</d:getetag><d:getlastmodified>` + mod + `</d:getlastmodified></d:prop></d:propstat></d:response>`
	}
	const self = `<d:response><d:href>/remote.php/dav/meta/s$p%21n/</d:href></d:response>`
	ms := func(es ...string) string {
		return `<d:multistatus xmlns:d="DAV:">` + self + strings.Join(es, "") + `</d:multistatus>`
	}
	for _, k := range []string{"other.REV.2026-12-14T15:40:03.000000002Z", "n.REV.", "garbage"} {
		if _, err := serveMultistatus(t, ms(entry(k, "Mon, 14 Dec 2026 15:40:03 GMT"))).ListVersions(bg, AppToken("u", "t"), "s$p", "s$p!n"); !errors.Is(err, ErrMalformed) {
			t.Errorf("key %q = %v, want ErrMalformed", k, err)
		}
	}
	vs, err := serveMultistatus(t, ms(
		entry("n.REV.odd-b", "Mon, 14 Dec 2026 15:50:00 GMT"),
		entry("n.REV.2026-12-14T15:40:01.000000000Z", "Mon, 14 Dec 2026 15:40:01 GMT"),
		entry("n.REV.odd-a", "Mon, 14 Dec 2026 15:50:00 GMT"),
		entry("n.REV.odd-c", "Mon, 14 Dec 2026 15:55:00 GMT"),
		entry("n.REV.2026-12-14T15:40:02.000000000Z", "Mon, 14 Dec 2026 15:40:02 GMT"),
	)).ListVersions(bg, AppToken("u", "t"), "s$p", "s$p!n")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, v := range vs {
		got = append(got, strings.TrimPrefix(v.Key, "n.REV."))
	}
	// parseable key times first (newest first), then the others by mtime, then key
	if strings.Join(got, ",") != "2026-12-14T15:40:02.000000000Z,2026-12-14T15:40:01.000000000Z,odd-c,odd-b,odd-a" {
		t.Fatalf("order = %v", got)
	}
}

func TestTrashKey(t *testing.T) {
	for id, want := range map[string]string{"s$p!abc": "abc", "6cb9$4c51!4471-a": "4471-a"} {
		if got, ok := TrashKey(id); !ok || got != want {
			t.Errorf("TrashKey(%q) = %q %v", id, got, ok)
		}
	}
	for _, id := range []string{"", "nobang", "s$p!", "s$p!..", "s$p!.", "s$p!a/b", "s$p!a\x00"} {
		if got, ok := TrashKey(id); ok || got != "" {
			t.Errorf("TrashKey(%q) = %q %v, want none", id, got, ok)
		}
	}
	f := newFixture(t)
	f.s.PutFile(testDrive, "/a.txt", []byte("a"))
	e, _ := f.c.Stat(bg, f.cr, testDrive, "/a.txt")
	if err := f.c.Delete(bg, f.cr, testDrive, "/a.txt"); err != nil {
		t.Fatal(err)
	}
	items, _ := f.c.ListTrash(bg, f.cr, testDrive)
	if k, ok := TrashKey(e.ID); !ok || len(items) != 1 || items[0].Key != k {
		t.Fatalf("TrashKey(%q) = %q, trash %+v", e.ID, k, items)
	}
}

func TestListTrashReadsALargeTrash(t *testing.T) {
	// about 9 MiB: more than the 4 MiB of other listings
	var b strings.Builder
	b.WriteString(`<d:multistatus xmlns:d="DAV:" xmlns:oc="http://owncloud.org/ns"><d:response><d:href>/remote.php/dav/spaces/trash-bin/dr/</d:href></d:response>`)
	const n = 15000
	for i := 0; i < n; i++ {
		fmt.Fprintf(&b, `<d:response><d:href>/remote.php/dav/spaces/trash-bin/dr/%08d-0000-4000-8000-000000000000</d:href><d:propstat><d:prop><oc:trashbin-original-filename>file-%d.txt</oc:trashbin-original-filename><oc:trashbin-original-location>some/folder/file-%d.txt</oc:trashbin-original-location><oc:trashbin-delete-timestamp>1797262852</oc:trashbin-delete-timestamp><oc:trashbin-delete-datetime>Mon, 14 Dec 2026 15:40:52 +0000</oc:trashbin-delete-datetime><d:getcontentlength>0</d:getcontentlength><d:resourcetype></d:resourcetype></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response>`, i, i, i)
	}
	b.WriteString(`</d:multistatus>`)
	if b.Len() < 8<<20 {
		t.Fatalf("fixture too small: %d", b.Len())
	}
	items, err := serveMultistatus(t, b.String()).ListTrash(bg, AppToken("u", "t"), "dr")
	if err != nil || len(items) != n {
		t.Fatalf("ListTrash = %d items, %v", len(items), err)
	}
}

func serveMultistatus(t *testing.T, body string) *Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusMultiStatus)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return mustClient(t, srv.URL)
}

func TestParsesARealOCISVersionListing(t *testing.T) {
	// captured from oCIS 9.0.0-rc.1 ("!" escaped as %21 in the hrefs, the self
	// entry outside /v/)
	const real = `<d:multistatus xmlns:s="http://sabredav.org/ns" xmlns:d="DAV:" xmlns:oc="http://owncloud.org/ns"><d:response><d:href>/remote.php/dav/meta/6cb9$4c51%214471/</d:href><d:propstat><d:prop><d:resourcetype><d:collection/></d:resourcetype></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat><d:propstat><d:prop><d:getetag></d:getetag><d:getlastmodified></d:getlastmodified><d:getcontentlength></d:getcontentlength></d:prop><d:status>HTTP/1.1 404 Not Found</d:status></d:propstat></d:response>` +
		`<d:response><d:href>/remote.php/dav/meta/6cb9$4c51%214471/v/4471.REV.2026-12-14T15:40:03.520858763Z</d:href><d:propstat><d:prop><d:getetag>"c0fb"</d:getetag><d:getlastmodified>Mon, 14 Dec 2026 15:40:03 GMT</d:getlastmodified><d:getcontentlength>3</d:getcontentlength><d:resourcetype></d:resourcetype><oc:fileid>versions$!4471@4471.REV.2026-12-14T15:40:03.520858763Z</oc:fileid></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response></d:multistatus>`
	vs, err := serveMultistatus(t, real).ListVersions(bg, AppToken("u", "t"), "6cb9$4c51", "6cb9$4c51!4471")
	if err != nil {
		t.Fatal(err)
	}
	want := time.Date(2026, 12, 14, 15, 40, 3, 0, time.UTC)
	if len(vs) != 1 || vs[0].Key != "4471.REV.2026-12-14T15:40:03.520858763Z" || vs[0].ETag != `"c0fb"` || vs[0].Size != 3 || !vs[0].ModTime.Equal(want) {
		t.Fatalf("versions = %+v", vs)
	}
}

func TestListVersionsSortsNewestFirstItself(t *testing.T) {
	entry := func(k, mod string) string {
		return `<d:response><d:href>/remote.php/dav/meta/s$p%21n/v/` + k + `</d:href><d:propstat><d:prop><d:getetag>"` + k + `"</d:getetag><d:getlastmodified>` + mod + `</d:getlastmodified></d:prop></d:propstat></d:response>`
	}
	const self = `<d:response><d:href>/remote.php/dav/meta/s$p%21n/</d:href></d:response>`
	// shuffled; two versions in the same second differ only in the key
	body := `<d:multistatus xmlns:d="DAV:">` +
		entry("n.REV.2026-12-14T15:40:03.000000002Z", "Mon, 14 Dec 2026 15:40:03 GMT") + self +
		entry("n.REV.2026-12-14T15:40:01.520858763Z", "Mon, 14 Dec 2026 15:40:01 GMT") +
		entry("n.REV.2026-12-14T15:40:09.000000000Z", "Mon, 14 Dec 2026 15:40:09 GMT") +
		entry("n.REV.2026-12-14T15:40:03.000000001Z", "Mon, 14 Dec 2026 15:40:03 GMT") + `</d:multistatus>`
	vs, err := serveMultistatus(t, body).ListVersions(bg, AppToken("u", "t"), "s$p", "s$p!n")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, v := range vs {
		got = append(got, v.Key[len("n.REV.2026-12-14T15:40:"):])
	}
	if strings.Join(got, ",") != "09.000000000Z,03.000000002Z,03.000000001Z,01.520858763Z" {
		t.Fatalf("order = %v", got)
	}
}

func TestStatTrimsTheFileIDAndNeedsItsNamespace(t *testing.T) {
	const ms = `<d:multistatus xmlns:d="DAV:" xmlns:oc="http://owncloud.org/ns" xmlns:x="urn:other"><d:response><d:href>/remote.php/dav/spaces/dr/a</d:href><d:propstat><d:prop><x:fileid>wrong</x:fileid><oc:fileid>
  dr!n1  </oc:fileid><d:getetag>"1"</d:getetag></d:prop></d:propstat></d:response></d:multistatus>`
	e, err := serveMultistatus(t, ms).Stat(bg, AppToken("u", "t"), "dr", "/a")
	if err != nil || e.ID != "dr!n1" {
		t.Fatalf("stat = %+v %v, want id dr!n1", e, err)
	}
}

func TestListVersionsRejectsHostileHrefs(t *testing.T) {
	const self = `<d:response><d:href>/remote.php/dav/meta/s$p%21n/</d:href><d:propstat><d:prop><d:resourcetype><d:collection/></d:resourcetype></d:prop></d:propstat></d:response>`
	for _, href := range []string{
		"/remote.php/dav/meta/s$p%21other/v/k",
		"/remote.php/dav/meta/s$p%21n/v/a/b",
		"/remote.php/dav/meta/s$p%21n/v/a%2Fb",
		"/remote.php/dav/meta/s$p%21n/v/..",
		"/remote.php/dav/meta/s$p%21n/v/a%00b",
		"/remote.php/dav/meta/s$p%21n/x/k",
		"https://evil.example/remote.php/dav/meta/s$p%21n/v/k",
	} {
		body := `<d:multistatus xmlns:d="DAV:">` + self + `<d:response><d:href>` + href +
			`</d:href><d:propstat><d:prop><d:getetag>"1"</d:getetag></d:prop></d:propstat></d:response></d:multistatus>`
		if vs, err := serveMultistatus(t, body).ListVersions(bg, AppToken("u", "t"), "s$p", "s$p!n"); !errors.Is(err, ErrMalformed) {
			t.Errorf("href %q = %+v %v, want ErrMalformed", href, vs, err)
		}
	}
	// a version without an ETag cannot be trusted either
	noETag := `<d:multistatus xmlns:d="DAV:">` + self + `<d:response><d:href>/remote.php/dav/meta/s$p%21n/v/k</d:href><d:propstat><d:prop><d:getcontentlength>1</d:getcontentlength></d:prop></d:propstat></d:response></d:multistatus>`
	if _, err := serveMultistatus(t, noETag).ListVersions(bg, AppToken("u", "t"), "s$p", "s$p!n"); !errors.Is(err, ErrMalformed) {
		t.Errorf("no etag = %v", err)
	}
	if _, err := serveMultistatus(t, "not xml").ListVersions(bg, AppToken("u", "t"), "s$p", "s$p!n"); !errors.Is(err, ErrMalformed) {
		t.Errorf("not xml = %v", err)
	}
}

func TestListTrash(t *testing.T) {
	f := newFixture(t)
	f.s.PutFile(testDrive, "/d/t.txt", []byte("hi"))
	f.s.PutFile(testDrive, "/d/sub/a.txt", []byte("a"))
	tid, _ := f.s.FileID(testDrive, "/d/t.txt")
	sid, _ := f.s.FileID(testDrive, "/d/sub")
	if err := f.c.Delete(bg, f.cr, testDrive, "/d/t.txt"); err != nil {
		t.Fatal(err)
	}
	f.s.Advance(time.Minute)
	if err := f.c.Delete(bg, f.cr, testDrive, "/d/sub"); err != nil {
		t.Fatal(err)
	}
	items, err := f.c.ListTrash(bg, f.cr, testDrive)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 {
		t.Fatalf("trash = %+v", items)
	}
	// newest first; the key is the node id of the deleted item
	sub, file := items[0], items[1]
	if sub.Key != sid[strings.Index(sid, "!")+1:] || !sub.Dir || sub.Name != "sub" || sub.OriginalPath != "/d/sub" {
		t.Fatalf("folder item = %+v", sub)
	}
	if file.Key != tid[strings.Index(tid, "!")+1:] || file.Dir || file.Name != "t.txt" || file.OriginalPath != "/d/t.txt" ||
		!file.DeletedAt.Equal(f.s.Now().Add(-time.Minute)) || !sub.DeletedAt.Equal(f.s.Now()) {
		t.Fatalf("file item = %+v (now %v)", file, f.s.Now())
	}
	if _, err := f.c.ListTrash(bg, AppToken("einstein", "wrong"), testDrive); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("bad credentials = %v", err)
	}
	if _, err := f.c.ListTrash(bg, f.cr, "other$drive"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown drive = %v", err)
	}
}

func TestRestoreTrash(t *testing.T) {
	f := newFixture(t)
	f.s.PutFile(testDrive, "/d/t.txt", []byte("hi"))
	before, _ := f.c.Stat(bg, f.cr, testDrive, "/d/t.txt")
	if err := f.c.Delete(bg, f.cr, testDrive, "/d/t.txt"); err != nil {
		t.Fatal(err)
	}
	items, _ := f.c.ListTrash(bg, f.cr, testDrive)
	key := items[0].Key

	// a taken path is never overwritten
	f.s.PutFile(testDrive, "/d/t.txt", []byte("occupied"))
	if err := f.c.RestoreTrash(bg, f.cr, testDrive, key, "/d/t.txt"); !errors.Is(err, ErrExists) {
		t.Fatalf("onto a taken path = %v", err)
	}
	if data, _, _ := f.s.File(testDrive, "/d/t.txt"); string(data) != "occupied" {
		t.Fatalf("taken file = %q", data)
	}
	if err := f.c.RestoreTrash(bg, f.cr, testDrive, key, "/missing/t.txt"); !errors.Is(err, ErrNoParent) || errors.Is(err, ErrNotFound) {
		t.Fatalf("missing parent = %v, want ErrNoParent only", err)
	}
	dir, _ := f.c.Stat(bg, f.cr, testDrive, "/d")
	if err := f.c.RestoreTrash(bg, f.cr, testDrive, key, "/d/restored.txt"); err != nil {
		t.Fatal(err)
	}
	after, err := f.c.Stat(bg, f.cr, testDrive, "/d/restored.txt")
	if err != nil || after.ID != before.ID || after.ETag != before.ETag {
		t.Fatalf("restored = %+v %v, before %+v", after, err, before)
	}
	if d2, _ := f.c.Stat(bg, f.cr, testDrive, "/d"); d2.ETag == dir.ETag {
		t.Fatal("the restore must move the folder etag")
	}
	for _, k := range []string{key, "00000000-0000-0000-0000-000000000000"} {
		if err := f.c.RestoreTrash(bg, f.cr, testDrive, k, "/d/again.txt"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("restore %q = %v", k, err)
		}
	}
	// every MOVE carried Overwrite: F
	for _, r := range f.s.Requests() {
		if r.Method == "MOVE" && r.Header.Get("Overwrite") != "F" {
			t.Fatalf("MOVE without Overwrite: F: %v", r.Header)
		}
	}
}

func TestTrashArgumentsAreValidated(t *testing.T) {
	f := newFixture(t)
	for _, k := range []string{"", ".", "..", "a/b", "a?b", "a#b", "a\x00b", "a\x7fb"} {
		if err := f.c.RestoreTrash(bg, f.cr, testDrive, k, "/a"); !errors.Is(err, ErrInvalidPath) {
			t.Errorf("RestoreTrash key %q = %v", k, err)
		}
	}
	for _, to := range []string{"/", "", "/a/../b", "/a\x00"} {
		if err := f.c.RestoreTrash(bg, f.cr, testDrive, "k", to); !errors.Is(err, ErrInvalidPath) {
			t.Errorf("RestoreTrash to %q = %v", to, err)
		}
	}
	if _, err := f.c.ListTrash(bg, f.cr, "a/b"); !errors.Is(err, ErrInvalidPath) {
		t.Errorf("ListTrash bad drive = %v", err)
	}
	if n := len(f.s.Requests()); n != 0 {
		t.Fatalf("%d request(s) were sent", n)
	}
}

func TestParsesARealOCISTrashListing(t *testing.T) {
	// captured from oCIS 9.0.0-rc.1: no etag, getcontentlength 0 for a file,
	// the original location without a leading slash, folders with a trailing
	// slash
	const real = `<?xml version="1.0" encoding="utf-8"?><d:multistatus xmlns:d="DAV:" xmlns:s="http://sabredav.org/ns" xmlns:oc="http://owncloud.org/ns"><d:response><d:href>/remote.php/dav/spaces/trash-bin/6cb9$4c51/</d:href><d:propstat><d:prop><d:resourcetype><d:collection/></d:resourcetype></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat><d:propstat><d:prop><oc:trashbin-original-filename></oc:trashbin-original-filename></d:prop><d:status>HTTP/1.1 404 Not Found</d:status></d:propstat></d:response>` +
		`<d:response><d:href>/remote.php/dav/spaces/trash-bin/6cb9$4c51/0b2322fa-b1ec-4d58-8357-0e1feece348a/</d:href><d:propstat><d:prop><oc:trashbin-original-filename>zz-probe-dir</oc:trashbin-original-filename><oc:trashbin-original-location>zz-probe-dir</oc:trashbin-original-location><oc:trashbin-delete-datetime>Thu, 15 Oct 2026 12:45:02 +0000</oc:trashbin-delete-datetime><oc:trashbin-delete-timestamp>1792068302</oc:trashbin-delete-timestamp><d:resourcetype><d:collection/></d:resourcetype></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response>` +
		`<d:response><d:href>/remote.php/dav/spaces/trash-bin/6cb9$4c51/618659c0-2473-4a59-afd4-f3eff8b12f87</d:href><d:propstat><d:prop><oc:trashbin-original-filename>t.txt</oc:trashbin-original-filename><oc:trashbin-original-location>ocis-agent-probe-dir/t.txt</oc:trashbin-original-location><oc:trashbin-delete-datetime>Mon, 14 Dec 2026 15:40:52 +0000</oc:trashbin-delete-datetime><oc:trashbin-delete-timestamp>1797262852</oc:trashbin-delete-timestamp><d:getcontentlength>0</d:getcontentlength><d:resourcetype></d:resourcetype></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response></d:multistatus>`
	items, err := serveMultistatus(t, real).ListTrash(bg, AppToken("u", "t"), "6cb9$4c51")
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 {
		t.Fatalf("items = %+v", items)
	}
	file, dir := items[0], items[1]
	if file.Key != "618659c0-2473-4a59-afd4-f3eff8b12f87" || file.Dir || file.Name != "t.txt" ||
		file.OriginalPath != "/ocis-agent-probe-dir/t.txt" || !file.DeletedAt.Equal(time.Unix(1797262852, 0)) {
		t.Fatalf("file = %+v", file)
	}
	if dir.Key != "0b2322fa-b1ec-4d58-8357-0e1feece348a" || !dir.Dir || dir.OriginalPath != "/zz-probe-dir" {
		t.Fatalf("dir = %+v", dir)
	}
}

func TestListTrashRejectsHostileEntries(t *testing.T) {
	const self = `<d:response><d:href>/remote.php/dav/spaces/trash-bin/dr/</d:href><d:propstat><d:prop><d:resourcetype><d:collection/></d:resourcetype></d:prop></d:propstat></d:response>`
	entry := func(href, loc string) string {
		return `<d:multistatus xmlns:d="DAV:" xmlns:oc="http://owncloud.org/ns">` + self + `<d:response><d:href>` + href +
			`</d:href><d:propstat><d:prop><oc:trashbin-original-location>` + loc + `</oc:trashbin-original-location></d:prop></d:propstat></d:response></d:multistatus>`
	}
	for _, href := range []string{
		"/remote.php/dav/spaces/trash-bin/other/k",
		"/remote.php/dav/spaces/trash-bin/dr/k/child",
		"/remote.php/dav/spaces/trash-bin/dr/a%2Fb",
		"/remote.php/dav/spaces/trash-bin/dr/..",
		"/remote.php/dav/spaces/trash-bin/dr/a%00b",
		"https://evil.example/remote.php/dav/spaces/trash-bin/dr/k",
	} {
		if items, err := serveMultistatus(t, entry(href, "a.txt")).ListTrash(bg, AppToken("u", "t"), "dr"); !errors.Is(err, ErrMalformed) {
			t.Errorf("href %q = %+v %v, want ErrMalformed", href, items, err)
		}
	}
	// an unusable original location leaves the item listed without a path
	for _, loc := range []string{"../x", "a/../../x", "a&#x9;b", "a&#xA;b", "a//b", "/abs"} {
		items, err := serveMultistatus(t, entry("/remote.php/dav/spaces/trash-bin/dr/k", loc)).ListTrash(bg, AppToken("u", "t"), "dr")
		if err != nil || len(items) != 1 || items[0].OriginalPath != "" || items[0].Key != "k" {
			t.Errorf("location %q = %+v %v, want the item without a path", loc, items, err)
		}
	}
}

func TestRestoreFailureModes(t *testing.T) {
	f := newFixture(t)
	fid, _ := versionsFixture(t, f)
	vs, _ := f.c.ListVersions(bg, f.cr, testDrive, fid)

	f.s.Fail("PROPFIND", "/remote.php/dav/meta/", 503, 1)
	var se *StatusError
	if _, err := f.c.ListVersions(bg, f.cr, testDrive, fid); !errors.As(err, &se) || se.Status != 503 || se.Method != "PROPFIND" {
		t.Fatalf("injected 503 = %v", err)
	}
	f.s.Fail("PROPFIND", "/remote.php/dav/spaces/trash-bin/", 401, 1)
	if _, err := f.c.ListTrash(bg, f.cr, testDrive); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("injected 401 = %v", err)
	}
	f.s.Fail("COPY", "/remote.php/dav/meta/", 403, 1)
	if err := f.c.RestoreVersion(bg, f.cr, testDrive, "/v.txt", fid, vs[0].Key, curETag(t, f, "/v.txt")); !errors.Is(err, ErrForbidden) {
		t.Fatalf("injected 403 = %v", err)
	}

	// a lost response: the restore took effect, the caller sees its own deadline
	etag := curETag(t, f, "/v.txt")
	lost := f.s.LoseResponse("COPY", "/remote.php/dav/meta/", 1)
	ctx, cancel := context.WithCancel(bg)
	go func() { <-lost; cancel() }()
	if err := f.c.RestoreVersion(ctx, f.cr, testDrive, "/v.txt", fid, vs[0].Key, etag); !errors.Is(err, context.Canceled) || !errors.Is(err, ErrOutcomeUnknown) {
		t.Fatalf("lost response = %v, want ErrOutcomeUnknown and context.Canceled", err)
	}
	if data, _, _ := f.s.File(testDrive, "/v.txt"); string(data) != "v22" {
		t.Fatalf("the lost restore must have taken effect: %q", data)
	}

	f.s.Hang("MOVE", "/remote.php/dav/spaces/trash-bin/")
	hctx, hcancel := context.WithTimeout(bg, 150*time.Millisecond)
	defer hcancel()
	if err := f.c.RestoreTrash(hctx, f.cr, testDrive, "k", "/x"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("hung server = %v", err)
	}
}
