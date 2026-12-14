package ocisclient

import (
	"errors"
	"net/url"
	"strings"
	"testing"
)

func TestEntriesCarryFileIDAndPrivateLink(t *testing.T) {
	f := newFixture(t)
	f.s.PutFile(testDrive, "/docs/a.md", []byte("x"))
	id := f.s.FileID(testDrive, "/docs/a.md")
	e, err := f.c.Stat(bg, f.cr, testDrive, "/docs/a.md")
	if err != nil {
		t.Fatal(err)
	}
	want := f.s.URL + "/f/" + strings.ReplaceAll(id, "!", "%21")
	if e.FileID != id || e.Link != want {
		t.Fatalf("entry = %q %q, want %q %q", e.FileID, e.Link, id, want)
	}
	list, err := f.c.List(bg, f.cr, testDrive, "/docs")
	if err != nil || len(list) != 1 || list[0].FileID != id || list[0].Link != want {
		t.Fatalf("list = %+v %v", list, err)
	}
	if got, ok := f.c.PrivateLink(testDrive, id); !ok || got != want {
		t.Fatalf("PrivateLink = %q %v", got, ok)
	}
	if !f.c.OwnsLink(want) {
		t.Fatal("OwnsLink refused its own link")
	}
}

func TestForeignOrBrokenIDsAndLinksAreNotUsed(t *testing.T) {
	f := newFixture(t)
	f.s.PutFile(testDrive, "/a.md", []byte("x"))
	f.s.PutFile(testDrive, "/b.md", []byte("x"))
	f.s.SetFileID(testDrive, "/b.md", "other$drive!abc")
	f.s.SetPrivateLinkBase("https://evil.example")
	a, err := f.c.Stat(bg, f.cr, testDrive, "/a.md")
	if err != nil {
		t.Fatal(err)
	}
	if a.FileID == "" || a.Link != "" {
		t.Fatalf("a link on another host must be refused: %+v", a)
	}
	b, err := f.c.Stat(bg, f.cr, testDrive, "/b.md")
	if err != nil {
		t.Fatal(err)
	}
	if b.FileID != "" || b.Link != "" {
		t.Fatalf("an id of another drive must be dropped: %+v", b)
	}
	for _, id := range []string{"", testDrive, testDrive + "!", testDrive + "!a/b", testDrive + "!a b", "x" + testDrive + "!a", testDrive + "!a?b"} {
		if _, ok := f.c.PrivateLink(testDrive, id); ok {
			t.Fatalf("PrivateLink accepted %q", id)
		}
	}
	for _, l := range []string{"https://evil.example/f/x", f.s.URL + "/g/x", f.s.URL + "/f/", f.s.URL + "/f/a/b",
		f.s.URL + "/f/x?y=1", f.s.URL + "/f/x#y", "javascript:alert(1)", strings.Replace(f.s.URL, "http://", "https://", 1) + "/f/x"} {
		if f.c.OwnsLink(l) {
			t.Fatalf("OwnsLink accepted %q", l)
		}
	}
}

func seed(f fixture) {
	f.s.PutFile(testDrive, "/acme-root.txt", []byte("x"))
	f.s.PutFile(testDrive, "/docs/acme-contract.txt", []byte("Termination 2027. zebrafish"))
	f.s.PutFile(testDrive, "/docs/sub/Acme Notes.md", []byte("notes"))
	f.s.PutFile(testDrive, "/.ocis-agent/memory/acme.md", []byte("m"))
}

func TestSearchScopesToTheDriveAndBuildsLinks(t *testing.T) {
	f := newFixture(t)
	seed(f)
	f.s.AddUser("marie", "radioactivity", "7a7a", "9999$other")
	f.s.PutFile("9999$other", "/acme-marie.txt", []byte("x"))
	f.s.Share(testDrive, "9999$other")
	f.s.ResetRequests()
	res, err := f.c.Search(bg, f.cr, testDrive, SearchQuery{Terms: []string{"acme"}, Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, h := range res.Hits {
		paths = append(paths, h.Path)
		if !strings.HasPrefix(h.FileID, testDrive+"!") || h.Link != f.s.URL+"/f/"+url.PathEscape(h.FileID) {
			t.Fatalf("hit %+v", h)
		}
	}
	if strings.Join(paths, ",") != "/.ocis-agent/memory/acme.md,/acme-root.txt,/docs/acme-contract.txt,/docs/sub/Acme Notes.md" {
		t.Fatalf("paths = %v", paths)
	}
	if res.Total != 4 {
		t.Fatalf("total = %d", res.Total)
	}
	reqs := f.s.Requests()
	if len(reqs) != 1 || reqs[0].Method != "REPORT" || reqs[0].Path != "/remote.php/dav/spaces/" {
		t.Fatalf("requests = %+v", reqs)
	}
}

func TestSearchQueryIsBuiltFromQuotedTerms(t *testing.T) {
	got, err := buildSearchPattern(testDrive, []string{"acme", "Notes über"})
	if err != nil {
		t.Fatal(err)
	}
	want := `scope:` + testDrive + ` (name:"*acme*" OR content:"acme") AND (name:"*Notes über*" OR content:"Notes über")`
	if got != want {
		t.Fatalf("pattern = %s", got)
	}
	f := newFixture(t)
	seed(f)
	res, err := f.c.Search(bg, f.cr, testDrive, SearchQuery{Terms: []string{"acme", "notes"}, Limit: 10})
	if err != nil || len(res.Hits) != 1 || res.Hits[0].Path != "/docs/sub/Acme Notes.md" {
		t.Fatalf("and = %+v %v", res, err)
	}
}

func TestSearchRefusesTermsThatCouldWidenTheQuery(t *testing.T) {
	f := newFixture(t)
	seed(f)
	f.s.ResetRequests()
	bad := [][]string{
		nil, {}, {""}, {"   "}, {`a"b`}, {`x" OR name:"*`}, {"scope:other$drive"}, {"a SCOPE:x"}, {"Vault:true"},
		{"a\nb"}, {"a‮b"}, {"a b"}, {"\x7f"}, {string([]byte{0xff})}, {strings.Repeat("a", MaxSearchTermBytes+1)},
		{"a", "b", "c", "d", "e", "f", "g", "h", "i"},
	}
	for _, terms := range bad {
		if _, err := f.c.Search(bg, f.cr, testDrive, SearchQuery{Terms: terms, Limit: 10}); !errors.Is(err, ErrInvalidQuery) {
			t.Fatalf("terms %q: %v", terms, err)
		}
	}
	for _, lim := range []int{0, -1, MaxSearchLimit + 1} {
		if _, err := f.c.Search(bg, f.cr, testDrive, SearchQuery{Terms: []string{"a"}, Limit: lim}); !errors.Is(err, ErrInvalidQuery) {
			t.Fatalf("limit %d: %v", lim, err)
		}
	}
	for _, d := range []string{"", "a b", `a"b`, "a/b", "a!b"} {
		if _, err := f.c.Search(bg, f.cr, d, SearchQuery{Terms: []string{"a"}, Limit: 10}); !errors.Is(err, ErrInvalidPath) {
			t.Fatalf("drive %q: %v", d, err)
		}
	}
	if n := len(f.s.Requests()); n != 0 {
		t.Fatalf("%d requests sent for refused queries", n)
	}
}

func TestSearchDropsHitsOutsideTheDrive(t *testing.T) {
	f := newFixture(t)
	id := testDrive + "!id-9"
	hit := func(href, fileID string) string {
		return `<d:response><d:href>` + href + `</d:href><d:propstat><d:prop><oc:fileid>` + fileID +
			`</oc:fileid><d:getlastmodified>Mon, 14 Dec 2026 23:08:42 GMT</d:getlastmodified><d:resourcetype/><d:getcontentlength>3</d:getcontentlength><oc:highlights>a &lt;mark&gt;b&lt;/mark&gt;</oc:highlights></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response>`
	}
	body := `<?xml version="1.0"?><d:multistatus xmlns:d="DAV:" xmlns:oc="http://owncloud.org/ns">` +
		hit("/remote.php/dav/spaces/"+testDrive+"/ok.txt", id) +
		hit("/remote.php/dav/spaces/9999$other/x.txt", "9999$other!id-1") + // another drive
		hit("/remote.php/dav/spaces/"+testDrive+"/y.txt", "9999$other!id-2") + // id of another drive
		hit("/remote.php/dav/spaces/"+testDrive+"/a%0Ab.txt", testDrive+"!id-3") + // control character
		hit("https://evil.example/remote.php/dav/spaces/"+testDrive+"/z.txt", testDrive+"!id-4") +
		hit("/remote.php/dav/spaces/"+testDrive, testDrive+"!root") + // the root itself
		hit("/remote.php/dav/spaces/"+testDrive+"/no-id.txt", "") +
		`</d:multistatus>`
	f.s.SetSearchResponse(body)
	res, err := f.c.Search(bg, f.cr, testDrive, SearchQuery{Terms: []string{"a"}, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Hits) != 1 || res.Hits[0].Path != "/ok.txt" || res.Hits[0].FileID != id || res.Hits[0].Size != 3 ||
		res.Hits[0].Highlights != "a <mark>b</mark>" || res.Hits[0].ModTime.IsZero() {
		t.Fatalf("hits = %+v", res.Hits)
	}
	if res.Dropped != 6 || res.Total != 1 {
		t.Fatalf("dropped %d total %d", res.Dropped, res.Total)
	}
}

func TestSearchFailsClosedOnAMalformedResponse(t *testing.T) {
	f := newFixture(t)
	for _, body := range []string{"<not xml", `<?xml version="1.0"?><d:other xmlns:d="DAV:"/>`} {
		f.s.SetSearchResponse(body)
		if _, err := f.c.Search(bg, f.cr, testDrive, SearchQuery{Terms: []string{"a"}, Limit: 10}); !errors.Is(err, ErrMalformed) {
			t.Fatalf("%q: %v", body, err)
		}
	}
	f.s.SetSearchResponse("")
	f.s.Fail("REPORT", "/remote.php/dav/spaces/", 401, 1)
	if _, err := f.c.Search(bg, f.cr, testDrive, SearchQuery{Terms: []string{"a"}, Limit: 10}); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("401: %v", err)
	}
	f.s.Fail("REPORT", "/remote.php/dav/spaces/", 500, 1)
	var se *StatusError
	if _, err := f.c.Search(bg, f.cr, testDrive, SearchQuery{Terms: []string{"a"}, Limit: 10}); !errors.As(err, &se) || se.Status != 500 {
		t.Fatalf("500: %v", err)
	}
}

func TestSearchUsesAVerifiedPrivateLinkFromTheResponse(t *testing.T) {
	f := newFixture(t)
	seed(f)
	f.s.SetSearchPrivateLinks(true)
	res, err := f.c.Search(bg, f.cr, testDrive, SearchQuery{Terms: []string{"root"}, Limit: 10})
	if err != nil || len(res.Hits) != 1 || res.Hits[0].Link != f.s.URL+"/f/"+url.PathEscape(res.Hits[0].FileID) {
		t.Fatalf("hits = %+v %v", res.Hits, err)
	}
	f.s.SetPrivateLinkBase("https://evil.example")
	res, err = f.c.Search(bg, f.cr, testDrive, SearchQuery{Terms: []string{"root"}, Limit: 10})
	if err != nil || len(res.Hits) != 1 || res.Hits[0].Link != "" || res.Hits[0].FileID == "" {
		t.Fatalf("a link on another host must be refused: %+v %v", res.Hits, err)
	}
}

func TestSearchErrorsNameTheirMethod(t *testing.T) {
	c, err := New("https://ocis.example")
	if err != nil {
		t.Fatal(err)
	}
	for _, href := range []string{"https://evil.example/remote.php/dav/spaces/d/a", "/remote.php/dav/spaces/other/a", "/remote.php/dav/spaces/d/a%2fb"} {
		_, err := c.hrefToPath("REPORT", href, "d")
		if err == nil || !errors.Is(err, ErrMalformed) || strings.Contains(err.Error(), "PROPFIND") || !strings.Contains(err.Error(), "REPORT") {
			t.Errorf("%s: %v", href, err)
		}
	}
}
