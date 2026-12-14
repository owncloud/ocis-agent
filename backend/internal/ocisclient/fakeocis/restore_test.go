package fakeocis

import (
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

const trashURL = "/remote.php/dav/spaces/trash-bin/" + drv

var (
	fileIDRE = regexp.MustCompile(`<oc:fileid>([^<]*)</oc:fileid>`)
	hrefRE   = regexp.MustCompile(`<d:href>([^<]*)</d:href>`)
	etagRE   = regexp.MustCompile(`<d:getetag>([^<]*)</d:getetag>`)
)

func fileID(t *testing.T, s *Server, p string) string {
	t.Helper()
	_, _, body := call(t, s, "PROPFIND", dav+p, einstein, map[string]string{"Depth": "0"}, "")
	m := fileIDRE.FindStringSubmatch(body)
	if m == nil {
		t.Fatalf("no oc:fileid in %s", body)
	}
	return m[1]
}

func metaV(fid string) string { return "/remote.php/dav/meta/" + url.PathEscape(fid) + "/v" }

func versionHrefs(t *testing.T, s *Server, fid string) []string {
	t.Helper()
	st, _, body := call(t, s, "PROPFIND", metaV(fid), einstein, map[string]string{"Depth": "1"}, "")
	if st != 207 {
		t.Fatalf("PROPFIND versions = %d", st)
	}
	var out []string
	for _, m := range hrefRE.FindAllStringSubmatch(body, -1) {
		if strings.Contains(m[1], "/v/") {
			out = append(out, m[1])
		}
	}
	return out
}

func key(href string) string { return href[strings.LastIndex(strings.TrimRight(href, "/"), "/")+1:] }

func TestFileIDsAreStable(t *testing.T) {
	s := newFake(t)
	call(t, s, "PUT", dav+"/a.md", einstein, nil, "one")
	id := fileID(t, s, "/a.md")
	if !strings.HasPrefix(id, drv+"!") || len(id) <= len(drv)+1 {
		t.Fatalf("file id %q must be <drive>!<node>", id)
	}
	call(t, s, "PUT", dav+"/a.md", einstein, nil, "two")
	if got := fileID(t, s, "/a.md"); got != id {
		t.Fatalf("overwrite changed the id: %q -> %q", id, got)
	}
	call(t, s, "MOVE", dav+"/a.md", einstein, map[string]string{"Destination": s.URL + dav + "/b.md"}, "")
	if got := fileID(t, s, "/b.md"); got != id {
		t.Fatalf("move changed the id: %q -> %q", id, got)
	}
	call(t, s, "COPY", dav+"/b.md", einstein, map[string]string{"Destination": s.URL + dav + "/c.md"}, "")
	if got := fileID(t, s, "/c.md"); got == id {
		t.Fatal("a copy must get a new id")
	}
}

func TestVersionsQuirks(t *testing.T) {
	s := newFake(t)
	var etags []string
	for _, body := range []string{"v1", "v22", "v333"} {
		_, hdr, _ := call(t, s, "PUT", dav+"/v.txt", einstein, nil, body)
		etags = append(etags, hdr.Get("ETag"))
		s.Advance(time.Second)
	}
	fid := fileID(t, s, "/v.txt")
	node := fid[strings.Index(fid, "!")+1:]
	_, _, body := call(t, s, "PROPFIND", metaV(fid), einstein, map[string]string{"Depth": "1"}, "")
	if !strings.Contains(body, "/remote.php/dav/meta/"+url.PathEscape(fid)+"/</d:href>") || !strings.Contains(url.PathEscape(fid), "%21") {
		t.Fatalf("self href must be meta/<fileid with %%21>/: %s", body)
	}
	hrefs := versionHrefs(t, s, fid)
	if len(hrefs) != 2 {
		t.Fatalf("versions = %v", hrefs)
	}
	newest, oldest := key(hrefs[0]), key(hrefs[1])
	if !strings.HasPrefix(newest, node+".REV.") || newest <= oldest {
		t.Fatalf("keys %q, %q: want <node>.REV.<time>, newest first", newest, oldest)
	}
	if got := etagRE.FindAllStringSubmatch(body, -1); len(got) != 2 || got[0][1] != etags[1] || got[1][1] != etags[0] {
		t.Fatalf("version etags = %v, want the replaced contents' %v", got, etags[:2])
	}

	// GET of a version: its content and its etag
	st, hdr, content := call(t, s, "GET", metaV(fid)+"/"+oldest, einstein, nil, "")
	if st != 200 || content != "v1" || hdr.Get("ETag") != etags[0] {
		t.Fatalf("GET version = %d %q %q", st, content, hdr.Get("ETag"))
	}

	// restore: Overwrite, If-Match and Destination are ignored, the version is consumed
	// and the replaced content becomes the newest version
	rootBefore := etagAt(t, s, "/")
	_, curETag, _ := s.File(drv, "/v.txt")
	st = status(t, s, "COPY", metaV(fid)+"/"+oldest, einstein,
		map[string]string{"Destination": s.URL + dav + "/elsewhere.txt", "Overwrite": "F", "If-Match": `"stale"`}, "")
	if st != 204 {
		t.Fatalf("restore = %d", st)
	}
	data, newETag, _ := s.File(drv, "/v.txt")
	if string(data) != "v1" || newETag == curETag || newETag == etags[0] {
		t.Fatalf("after restore %q %q", data, newETag)
	}
	if _, _, ok := s.File(drv, "/elsewhere.txt"); ok {
		t.Fatal("the destination must be ignored")
	}
	if etagAt(t, s, "/") == rootBefore {
		t.Fatal("a restore must propagate the etag")
	}
	hrefs = versionHrefs(t, s, fid)
	if len(hrefs) != 2 || key(hrefs[0]) == oldest || key(hrefs[1]) == oldest {
		t.Fatalf("versions after restore = %v", hrefs)
	}
	_, _, body = call(t, s, "PROPFIND", metaV(fid), einstein, map[string]string{"Depth": "1"}, "")
	if got := etagRE.FindAllStringSubmatch(body, -1); got[0][1] != curETag {
		t.Fatalf("newest version etag = %v, want the replaced %q", got[0], curETag)
	}

	// already restored or unknown well-formed keys: 500; garbage: 404
	for _, k := range []string{oldest, node + ".REV.2020-01-01T00:00:00Z"} {
		if st := status(t, s, "COPY", metaV(fid)+"/"+k, einstein, map[string]string{"Destination": s.URL + dav + "/v.txt"}, ""); st != 500 {
			t.Fatalf("COPY %s = %d, want 500", k, st)
		}
		if st := status(t, s, "GET", metaV(fid)+"/"+k, einstein, nil, ""); st != 500 {
			t.Fatalf("GET %s = %d, want 500", k, st)
		}
	}
	if st := status(t, s, "COPY", metaV(fid)+"/garbage", einstein, map[string]string{"Destination": s.URL + dav + "/v.txt"}, ""); st != 404 {
		t.Fatalf("garbage key = %d", st)
	}
	if st := status(t, s, "PROPFIND", metaV(drv+"!unknown"), einstein, map[string]string{"Depth": "1"}, ""); st != 404 {
		t.Fatalf("unknown file id = %d", st)
	}
	// another user's file is not found
	if st := status(t, s, "PROPFIND", metaV(fid), cr{user: "marie", secret: "radioactivity"}, map[string]string{"Depth": "1"}, ""); st != 404 {
		t.Fatalf("foreign file id = %d", st)
	}
	// folders and files written once have no versions
	call(t, s, "MKCOL", dav+"/d", einstein, nil, "")
	call(t, s, "PUT", dav+"/once.txt", einstein, nil, "x")
	for _, p := range []string{"/d", "/once.txt"} {
		if got := versionHrefs(t, s, fileID(t, s, p)); len(got) != 0 {
			t.Fatalf("versions of %s = %v", p, got)
		}
	}
	// an out-of-band edit (PutFile) makes a version too
	s.PutFile(drv, "/once.txt", []byte("edited"))
	if got := s.Versions(drv, "/once.txt"); len(got) != 1 || string(got[0].Data) != "x" {
		t.Fatalf("Versions = %+v", got)
	}
}

func etagAt(t *testing.T, s *Server, p string) string {
	t.Helper()
	_, _, body := call(t, s, "PROPFIND", dav+p, einstein, map[string]string{"Depth": "0"}, "")
	m := etagRE.FindStringSubmatch(body)
	if m == nil {
		t.Fatalf("no etag for %s", p)
	}
	return m[1]
}

func TestTrashQuirks(t *testing.T) {
	s := newFake(t)
	call(t, s, "MKCOL", dav+"/d", einstein, nil, "")
	call(t, s, "PUT", dav+"/d/t.txt", einstein, nil, "hi")
	fid := fileID(t, s, "/d/t.txt")
	node := fid[strings.Index(fid, "!")+1:]
	etag := etagAt(t, s, "/d/t.txt")
	s.Advance(time.Minute)
	call(t, s, "DELETE", dav+"/d/t.txt", einstein, nil, "")

	st, _, body := call(t, s, "PROPFIND", trashURL, einstein, map[string]string{"Depth": "1"}, "")
	if st != 207 {
		t.Fatalf("trash = %d", st)
	}
	for _, want := range []string{
		"<d:href>" + trashURL + "/</d:href>",
		"<d:href>" + trashURL + "/" + node + "</d:href>",
		"<oc:trashbin-original-filename>t.txt</oc:trashbin-original-filename>",
		"<oc:trashbin-original-location>d/t.txt</oc:trashbin-original-location>",
		"<oc:trashbin-delete-timestamp>" + strconv.FormatInt(s.Now().Unix(), 10) + "</oc:trashbin-delete-timestamp>",
		"<d:getcontentlength>0</d:getcontentlength>", // oCIS reports 0 for trashed files
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("trash listing lacks %s:\n%s", want, body)
		}
	}
	if strings.Contains(body, "getetag>\"") {
		t.Fatal("trash entries carry no etag")
	}
	if got := s.Trash(drv); len(got) != 1 || got[0].Key != node || got[0].OriginalPath != "/d/t.txt" {
		t.Fatalf("Trash = %+v", got)
	}

	item := trashURL + "/" + node
	dest := func(p string) map[string]string {
		return map[string]string{"Destination": s.URL + dav + p, "Overwrite": "F"}
	}
	// a taken original path: 412 with Overwrite: F, the file is untouched
	call(t, s, "PUT", dav+"/d/t.txt", einstein, nil, "occupied")
	if st := status(t, s, "MOVE", item, einstein, dest("/d/t.txt"), ""); st != 412 {
		t.Fatalf("restore onto a taken path = %d", st)
	}
	if data, _, _ := s.File(drv, "/d/t.txt"); string(data) != "occupied" {
		t.Fatalf("taken file = %q", data)
	}
	if st := status(t, s, "MOVE", item, einstein, dest("/missing/t.txt"), ""); st != 409 {
		t.Fatalf("restore with a missing parent = %d", st)
	}
	call(t, s, "DELETE", dav+"/d/t.txt", einstein, nil, "")

	dirBefore := etagAt(t, s, "/d")
	if st := status(t, s, "MOVE", item, einstein, dest("/d/t.txt"), ""); st != 201 {
		t.Fatalf("restore = %d", st)
	}
	if data, _, _ := s.File(drv, "/d/t.txt"); string(data) != "hi" {
		t.Fatalf("restored = %q", data)
	}
	if fileID(t, s, "/d/t.txt") != fid || etagAt(t, s, "/d/t.txt") != etag {
		t.Fatal("a restore keeps the file id and the etag")
	}
	if etagAt(t, s, "/d") == dirBefore {
		t.Fatal("a restore must propagate the etag")
	}
	// already restored, unknown or garbage keys: 404; PROPFIND of a gone key: 500
	for _, k := range []string{node, "00000000-0000-0000-0000-000000000000", "garbage"} {
		if st := status(t, s, "MOVE", trashURL+"/"+k, einstein, dest("/d/x.txt"), ""); st != 404 {
			t.Fatalf("MOVE %s = %d", k, st)
		}
	}
	if st := status(t, s, "PROPFIND", item, einstein, map[string]string{"Depth": "0"}, ""); st != 500 {
		t.Fatalf("PROPFIND restored key = %d", st)
	}
	// a second delete of the same file gets the same key
	call(t, s, "DELETE", dav+"/d/t.txt", einstein, nil, "")
	if st := status(t, s, "PROPFIND", item, einstein, map[string]string{"Depth": "0"}, ""); st != 207 {
		t.Fatalf("PROPFIND trashed key = %d", st)
	}
	// without Overwrite: F a restore replaces a taken path (the old file goes to the trash)
	call(t, s, "PUT", dav+"/d/t.txt", einstein, nil, "occupied2")
	if st := status(t, s, "MOVE", item, einstein, map[string]string{"Destination": s.URL + dav + "/d/t.txt"}, ""); st != 204 {
		t.Fatalf("restore without Overwrite onto a taken path = %d", st)
	}
	if data, _, _ := s.File(drv, "/d/t.txt"); string(data) != "hi" || len(s.Trash(drv)) != 2 {
		t.Fatalf("after overwrite: %q, trash %+v", data, s.Trash(drv))
	}

	// a folder is one entry; its children come back with it
	call(t, s, "MKCOL", dav+"/d/sub", einstein, nil, "")
	call(t, s, "PUT", dav+"/d/sub/a.txt", einstein, nil, "a")
	sub := fileID(t, s, "/d/sub")
	call(t, s, "DELETE", dav+"/d/sub", einstein, nil, "")
	_, _, body = call(t, s, "PROPFIND", trashURL, einstein, map[string]string{"Depth": "1"}, "")
	subKey := sub[strings.Index(sub, "!")+1:]
	if !strings.Contains(body, trashURL+"/"+subKey+"/</d:href>") || strings.Contains(body, "d/sub/a.txt") {
		t.Fatalf("folder entry: %s", body)
	}
	if st := status(t, s, "MOVE", trashURL+"/"+subKey, einstein, dest("/d/sub"), ""); st != 201 {
		t.Fatalf("restore folder = %d", st)
	}
	if data, _, ok := s.File(drv, "/d/sub/a.txt"); !ok || string(data) != "a" {
		t.Fatal("the folder's child must come back")
	}

	// purge: 204, unknown key 409; another user's trash is 404
	other := s.Trash(drv)[0].Key
	if st := status(t, s, "DELETE", trashURL+"/"+other, einstein, nil, ""); st != 204 {
		t.Fatalf("purge = %d", st)
	}
	if st := status(t, s, "DELETE", trashURL+"/"+other, einstein, nil, ""); st != 409 {
		t.Fatalf("purge unknown = %d", st)
	}
	if st := status(t, s, "PROPFIND", trashURL, cr{user: "marie", secret: "radioactivity"}, map[string]string{"Depth": "1"}, ""); st != 404 {
		t.Fatalf("foreign trash = %d", st)
	}
}

// measured on oCIS 9.0.0-rc.1: without Overwrite: F a MOVE onto a taken path
// sends the replaced item to the trash, a COPY overwrites the target in place
// (it keeps its id and the replaced content becomes a version)
func TestOverwritingMoveTrashesAndCopyVersions(t *testing.T) {
	s := newFake(t)
	for _, ow := range []string{"", "T"} {
		hdr := func(dst string) map[string]string {
			h := map[string]string{"Destination": s.URL + dav + dst}
			if ow != "" {
				h["Overwrite"] = ow
			}
			return h
		}
		call(t, s, "PUT", dav+"/src.txt", einstein, nil, "src")
		call(t, s, "PUT", dav+"/mv.txt", einstein, nil, "replaced-by-move")
		mvID := fileID(t, s, "/mv.txt")
		if st := status(t, s, "MOVE", dav+"/src.txt", einstein, hdr("/mv.txt"), ""); st != 204 {
			t.Fatalf("MOVE onto a taken path (Overwrite %q) = %d", ow, st)
		}
		found := false
		for _, it := range s.Trash(drv) {
			found = found || ("/mv.txt" == it.OriginalPath && drv+"!"+it.Key == mvID)
		}
		if !found {
			t.Fatalf("the item a MOVE replaced must be in the trash: %+v", s.Trash(drv))
		}

		call(t, s, "PUT", dav+"/src.txt", einstein, nil, "src")
		call(t, s, "PUT", dav+"/cp.txt", einstein, nil, "replaced-by-copy")
		cpID := fileID(t, s, "/cp.txt")
		n := len(s.Trash(drv))
		if st := status(t, s, "COPY", dav+"/src.txt", einstein, hdr("/cp.txt"), ""); st != 204 {
			t.Fatalf("COPY onto a taken path (Overwrite %q) = %d", ow, st)
		}
		data, _, _ := s.File(drv, "/cp.txt")
		vs := s.Versions(drv, "/cp.txt")
		if string(data) != "src" || fileID(t, s, "/cp.txt") != cpID || len(s.Trash(drv)) != n ||
			len(vs) == 0 || string(vs[0].Data) != "replaced-by-copy" {
			t.Fatalf("COPY over a file: %q, versions %+v, trash %d -> %d", data, vs, n, len(s.Trash(drv)))
		}
		call(t, s, "DELETE", dav+"/cp.txt", einstein, nil, "")
		call(t, s, "DELETE", dav+"/mv.txt", einstein, nil, "")
	}
}

// oCIS never issues a version key twice: a key consumed by a restore stays
// unknown (500) even after later overwrites at the same mtime
func TestVersionKeysAreNeverReused(t *testing.T) {
	s := newFake(t)
	call(t, s, "PUT", dav+"/v.txt", einstein, nil, "v1")
	call(t, s, "PUT", dav+"/v.txt", einstein, nil, "v2")
	fid := fileID(t, s, "/v.txt")
	consumed := key(versionHrefs(t, s, fid)[0])
	if st := status(t, s, "COPY", metaV(fid)+"/"+consumed, einstein, map[string]string{"Destination": s.URL + dav + "/v.txt"}, ""); st != 204 {
		t.Fatalf("restore = %d", st)
	}
	seen := map[string]bool{consumed: true}
	for i := 0; i < 3; i++ { // the clock does not move: same mtime every time
		call(t, s, "PUT", dav+"/v.txt", einstein, nil, "again")
	}
	hrefs := versionHrefs(t, s, fid)
	for i, h := range hrefs {
		k := key(h)
		if k == consumed {
			t.Fatalf("the consumed key %q was issued again: %v", k, hrefs)
		}
		if i > 0 && k >= key(hrefs[i-1]) {
			t.Fatalf("keys must grow, newest first: %v", hrefs)
		}
		seen[k] = true
	}
	if st := status(t, s, "COPY", metaV(fid)+"/"+consumed, einstein, map[string]string{"Destination": s.URL + dav + "/v.txt"}, ""); st != 500 {
		t.Fatalf("restoring the consumed key again = %d, want 500", st)
	}
}

// measured: a MOVE or COPY onto an ancestor of the source is 409 and changes
// nothing, whatever Overwrite says
func TestMoveCopyOntoAnAncestorIsRefused(t *testing.T) {
	s := newFake(t)
	s.PutFile(drv, "/d/a/s.txt", []byte("s"))
	for _, m := range []string{"MOVE", "COPY"} {
		for _, ow := range []string{"", "T", "F"} {
			h := map[string]string{"Destination": s.URL + dav + "/d/a"}
			if ow != "" {
				h["Overwrite"] = ow
			}
			if st := status(t, s, m, dav+"/d/a/s.txt", einstein, h, ""); st != 409 {
				t.Fatalf("%s onto an ancestor (Overwrite %q) = %d", m, ow, st)
			}
		}
	}
	if _, _, ok := s.File(drv, "/d/a/s.txt"); !ok || len(s.Trash(drv)) != 0 {
		t.Fatal("nothing may change")
	}
}

func TestMetaWithoutVersionsSegmentIsBadRequest(t *testing.T) {
	s := newFake(t)
	call(t, s, "PUT", dav+"/v.txt", einstein, nil, "v1")
	fid := fileID(t, s, "/v.txt")
	if st := status(t, s, "PROPFIND", "/remote.php/dav/meta/"+url.PathEscape(fid), einstein, map[string]string{"Depth": "1"}, ""); st != 400 {
		t.Fatalf("PROPFIND meta/<fid> = %d, want 400 (measured)", st)
	}
}

// a DELETE of the trash root empties the whole trash, as in oCIS (so a client
// that sends it by mistake is caught by tests)
func TestDeleteOfTheTrashRootEmptiesIt(t *testing.T) {
	s := newFake(t)
	s.PutFile(drv, "/a.txt", []byte("a"))
	s.PutFile(drv, "/b.txt", []byte("b"))
	call(t, s, "DELETE", dav+"/a.txt", einstein, nil, "")
	call(t, s, "DELETE", dav+"/b.txt", einstein, nil, "")
	if st := status(t, s, "DELETE", trashURL, einstein, nil, ""); st != 204 || len(s.Trash(drv)) != 0 {
		t.Fatalf("DELETE trash root = %d, trash %+v", st, s.Trash(drv))
	}
}

// measured: the KEY names the file a restore lands on; the file id in the
// URL only has to exist (COPY meta/A/v/<key of B> restores B)
func TestVersionRestoreFollowsTheKey(t *testing.T) {
	s := newFake(t)
	for _, f := range []string{"a", "b"} {
		call(t, s, "PUT", dav+"/"+f+".txt", einstein, nil, f+"1")
		call(t, s, "PUT", dav+"/"+f+".txt", einstein, nil, f+"2")
	}
	a, b := fileID(t, s, "/a.txt"), fileID(t, s, "/b.txt")
	bKey := key(versionHrefs(t, s, b)[0])
	if st := status(t, s, "COPY", metaV(a)+"/"+bKey, einstein, map[string]string{"Destination": s.URL + dav + "/a.txt"}, ""); st != 204 {
		t.Fatalf("COPY meta/A/v/<B key> = %d", st)
	}
	da, _, _ := s.File(drv, "/a.txt")
	db, _, _ := s.File(drv, "/b.txt")
	if string(da) != "a2" || string(db) != "b1" {
		t.Fatalf("a = %q, b = %q: want b restored, a untouched", da, db)
	}
	if st := status(t, s, "GET", metaV(a)+"/"+bKey, einstein, nil, ""); st != 500 {
		t.Fatalf("GET of the consumed key = %d", st)
	}
}

func TestFailAfterSkipsMatches(t *testing.T) {
	s := newFake(t)
	s.FailAfter("GET", "/graph/", 503, 1, 1)
	for i, want := range []int{200, 503, 200} {
		if st := status(t, s, "GET", "/graph/v1.0/me", einstein, nil, ""); st != want {
			t.Fatalf("request %d = %d, want %d", i, st, want)
		}
	}
}

func TestRequestsRecordPropfindBodies(t *testing.T) {
	s := newFake(t)
	call(t, s, "PROPFIND", dav+"/", einstein, map[string]string{"Depth": "0"}, "<propfind-body/>")
	if r := s.Requests(); len(r) != 1 || r[0].Body != "<propfind-body/>" {
		t.Fatalf("requests = %+v", r)
	}
}
