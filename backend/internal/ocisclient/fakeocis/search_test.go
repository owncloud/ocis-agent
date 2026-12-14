package fakeocis

import (
	"encoding/xml"
	"net/url"
	"strconv"
	"strings"
	"testing"
)

func searchBody(pattern string, limit int) string {
	var b strings.Builder
	_ = xml.EscapeText(&b, []byte(pattern))
	return `<?xml version="1.0"?><oc:search-files xmlns:d="DAV:" xmlns:oc="http://owncloud.org/ns">` +
		`<d:prop><oc:fileid/><oc:privatelink/></d:prop><oc:search><oc:pattern>` + b.String() +
		`</oc:pattern><oc:limit>` + strconv.Itoa(limit) + `</oc:limit></oc:search></oc:search-files>`
}

type searchMS struct {
	Responses []struct {
		Href  string `xml:"href"`
		Props struct {
			FileID      string  `xml:"fileid"`
			Name        string  `xml:"name"`
			ETag        *string `xml:"getetag"`
			PrivateLink *string `xml:"privatelink"`
			Highlights  string  `xml:"highlights"`
			Type        struct {
				Collection *struct{} `xml:"collection"`
			} `xml:"resourcetype"`
		} `xml:"propstat>prop"`
	} `xml:"response"`
}

func search(t *testing.T, s *Server, reqPath, pattern string, limit int) (int, string, searchMS) {
	t.Helper()
	st, hdr, body := call(t, s, "REPORT", reqPath, einstein, map[string]string{"Content-Type": "application/xml"}, searchBody(pattern, limit))
	var ms searchMS
	if st == 207 {
		if err := xml.Unmarshal([]byte(body), &ms); err != nil {
			t.Fatalf("decode: %v\n%s", err, body)
		}
	}
	return st, hdr.Get("Content-Range"), ms
}

func hrefPaths(t *testing.T, ms searchMS) []string {
	t.Helper()
	var out []string
	for _, r := range ms.Responses {
		u, err := url.Parse(r.Href)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, strings.TrimPrefix(u.Path, dav))
	}
	return out
}

func seedSearch(s *Server) {
	s.PutFile(drv, "/acme-root.txt", []byte("x"))
	s.PutFile(drv, "/docs/acme-contract.txt", []byte("Termination date 2027. zebrafish"))
	s.PutFile(drv, "/docs/sub dir/Acme Notes über.md", []byte("notes"))
	s.PutFile(drv, "/docs/.hidden-acme.txt", []byte("h"))
	s.PutFile(drv, "/.ocis-agent/memory/acme.md", []byte("memory"))
	s.PutFile(other, "/acme-marie.txt", []byte("x"))
}

// Measured on 9.0.0-rc.1: the REPORT goes to /remote.php/dav/spaces/ (the
// request path does not scope anything), "scope:<drive id>" in the pattern
// scopes, a name pattern is case-insensitive and hidden files and folders
// match too; hrefs carry no trailing slash; the response has no
// oc:privatelink and an empty d:getetag, and Content-Range counts the rows.
func TestSearchByNameInTheScopedDrive(t *testing.T) {
	s := newFake(t)
	seedSearch(s)
	st, rng, ms := search(t, s, "/remote.php/dav/spaces/", `scope:`+drv+` name:"*ACME*"`, 30)
	if st != 207 {
		t.Fatalf("status %d", st)
	}
	got := strings.Join(hrefPaths(t, ms), ",")
	want := "/.ocis-agent/memory/acme.md,/acme-root.txt,/docs/.hidden-acme.txt,/docs/acme-contract.txt,/docs/sub dir/Acme Notes über.md"
	if got != want {
		t.Fatalf("hits = %s", got)
	}
	if rng != "rows 0-4/5" {
		t.Fatalf("Content-Range = %q", rng)
	}
	for _, r := range ms.Responses {
		if r.Props.PrivateLink != nil {
			t.Fatal("9.0.0-rc.1 sends no oc:privatelink in search results")
		}
		if r.Props.ETag == nil || *r.Props.ETag != "" {
			t.Fatal("the ETag of a search result is empty")
		}
		if !strings.HasPrefix(r.Props.FileID, drv+"!") {
			t.Fatalf("file id %q", r.Props.FileID)
		}
	}
	// the request path is ignored
	_, _, ms2 := search(t, s, dav+"/docs", `scope:`+drv+` name:"*acme*"`, 30)
	if len(ms2.Responses) != 5 {
		t.Fatalf("a request path must not scope: %d hits", len(ms2.Responses))
	}
	// folders match without a trailing slash
	_, _, dirs := search(t, s, "/remote.php/dav/spaces/", `scope:`+drv+` name:"*sub*"`, 30)
	if p := hrefPaths(t, dirs); len(p) != 1 || p[0] != "/docs/sub dir" || dirs.Responses[0].Props.Type.Collection == nil {
		t.Fatalf("folder hit = %v", p)
	}
}

func TestSearchWithoutScopeSpansEveryDriveOfTheUser(t *testing.T) {
	s := newFake(t)
	seedSearch(s)
	s.Share(drv, other) // marie's drive is shared with einstein
	_, _, ms := search(t, s, "/remote.php/dav/spaces/", `name:"*acme*"`, 30)
	found := false
	for _, r := range ms.Responses {
		if strings.Contains(r.Href, url.PathEscape(other)) || strings.Contains(r.Href, other) {
			found = true
		}
	}
	if !found {
		t.Fatal("an unscoped search must also return shared drives")
	}
	_, _, scoped := search(t, s, "/remote.php/dav/spaces/", `scope:`+drv+` name:"*acme*"`, 30)
	for _, r := range scoped.Responses {
		if strings.Contains(r.Href, other) {
			t.Fatal("a scoped search must not leave the drive")
		}
	}
}

func TestSearchQuirks(t *testing.T) {
	s := newFake(t)
	seedSearch(s)
	root := "/remote.php/dav/spaces/"
	// a bare word must equal the whole name
	if _, _, ms := search(t, s, root, `scope:`+drv+` acme`, 30); len(ms.Responses) != 0 {
		t.Fatalf("a bare word matched %d", len(ms.Responses))
	}
	// a quote inside the pattern: an empty result, no error
	if st, _, ms := search(t, s, root, `scope:`+drv+` name:"*a"cme*"`, 30); st != 207 || len(ms.Responses) != 0 {
		t.Fatalf("quote: %d %d", st, len(ms.Responses))
	}
	// nothing left once the scope is cut out: 400
	if st, _, _ := search(t, s, root, `scope:`+drv, 30); st != 400 {
		t.Fatalf("empty query = %d", st)
	}
	// an unknown scope finds nothing
	if _, _, ms := search(t, s, root, `scope:nope$x name:"*acme*"`, 30); len(ms.Responses) != 0 {
		t.Fatal("unknown scope")
	}
	// the first scope wins; a later one stays in the query and matches nothing
	if _, _, ms := search(t, s, root, `scope:`+drv+` name:"*acme*" scope:`+other, 30); len(ms.Responses) != 0 {
		t.Fatal("a second scope must stay in the query")
	}
	// content search needs content extraction (Tika), off in the dev stack
	q := `scope:` + drv + ` (name:"*zebrafish*" OR content:"zebrafish")`
	if _, _, ms := search(t, s, root, q, 30); len(ms.Responses) != 0 {
		t.Fatal("content matched without extraction")
	}
	s.SetContentSearch(true)
	_, _, ms := search(t, s, root, q, 30)
	if p := hrefPaths(t, ms); len(p) != 1 || p[0] != "/docs/acme-contract.txt" || !strings.Contains(ms.Responses[0].Props.Highlights, "<mark>zebrafish</mark>") {
		t.Fatalf("content hit = %v %+v", p, ms.Responses)
	}
	// AND of groups
	_, _, both := search(t, s, root, `scope:`+drv+` (name:"*acme*" OR content:"acme") AND (name:"*notes*" OR content:"notes")`, 30)
	if p := hrefPaths(t, both); len(p) != 1 || !strings.HasSuffix(p[0], "Acme Notes über.md") {
		t.Fatalf("and = %v", p)
	}
}

// Measured: a folder scope (its file id) filters the hits by path AFTER the
// limit, so a small limit can return nothing although matches exist inside.
func TestSearchFolderScopeFiltersAfterTheLimit(t *testing.T) {
	s := newFake(t)
	seedSearch(s)
	docs := s.FileID(drv, "/docs")
	root := "/remote.php/dav/spaces/"
	_, _, ms := search(t, s, root, `scope:`+docs+` name:"*acme*"`, 30)
	if len(ms.Responses) != 3 {
		t.Fatalf("folder scope = %v", hrefPaths(t, ms))
	}
	if _, _, one := search(t, s, root, `scope:`+docs+` name:"*acme*"`, 1); len(one.Responses) != 0 {
		t.Fatalf("limit 1 = %v", hrefPaths(t, one))
	}
	if _, rng, two := search(t, s, root, `scope:`+drv+` name:"*acme*"`, 2); len(two.Responses) != 2 || rng != "rows 0-1/5" {
		t.Fatalf("limit 2 = %d %q", len(two.Responses), rng)
	}
}

func TestSearchPrivateLinksAndOverride(t *testing.T) {
	s := newFake(t)
	seedSearch(s)
	s.SetSearchPrivateLinks(true) // newer oCIS (master) sends them
	_, _, ms := search(t, s, "/remote.php/dav/spaces/", `scope:`+drv+` name:"*root*"`, 30)
	if len(ms.Responses) != 1 || ms.Responses[0].Props.PrivateLink == nil ||
		*ms.Responses[0].Props.PrivateLink != s.URL+"/f/"+url.PathEscape(ms.Responses[0].Props.FileID) {
		t.Fatalf("private link = %+v", ms.Responses)
	}
	s.SetSearchResponse("<not xml")
	if st, _, body := call(t, s, "REPORT", "/remote.php/dav/spaces/", einstein, nil, searchBody(`scope:`+drv+` name:"*a*"`, 5)); st != 207 || body != "<not xml" {
		t.Fatalf("override = %d %q", st, body)
	}
}

// PROPFIND carries the file id and the private link, with "!" escaped as
// %21 (measured). A move keeps the id, a copy gets a new one.
func TestPropfindFileIDAndPrivateLink(t *testing.T) {
	s := newFake(t)
	s.PutFile(drv, "/a.txt", []byte("x"))
	id := s.FileID(drv, "/a.txt")
	if !strings.HasPrefix(id, drv+"!") {
		t.Fatalf("id %q", id)
	}
	_, _, body := call(t, s, "PROPFIND", dav+"/a.txt", einstein, map[string]string{"Depth": "0"}, "")
	link := s.URL + "/f/" + strings.ReplaceAll(id, "!", "%21")
	if !strings.Contains(body, "<oc:fileid>"+id+"</oc:fileid>") || !strings.Contains(body, "<oc:privatelink>"+link+"</oc:privatelink>") {
		t.Fatalf("propfind = %s", body)
	}
	if st := status(t, s, "MOVE", dav+"/a.txt", einstein, map[string]string{"Destination": s.URL + dav + "/b.txt"}, ""); st != 201 {
		t.Fatalf("move %d", st)
	}
	if s.FileID(drv, "/b.txt") != id {
		t.Fatal("a move must keep the file id")
	}
	if st := status(t, s, "COPY", dav+"/b.txt", einstein, map[string]string{"Destination": s.URL + dav + "/c.txt"}, ""); st != 201 {
		t.Fatalf("copy %d", st)
	}
	if c := s.FileID(drv, "/c.txt"); c == id || c == "" {
		t.Fatal("a copy gets a new file id")
	}
	s.PutFile(drv, "/b.txt", []byte("changed"))
	if s.FileID(drv, "/b.txt") != id {
		t.Fatal("an overwrite keeps the file id")
	}
	s.SetPrivateLinkBase("https://elsewhere.example")
	_, _, body = call(t, s, "PROPFIND", dav+"/b.txt", einstein, map[string]string{"Depth": "0"}, "")
	if !strings.Contains(body, "<oc:privatelink>https://elsewhere.example/f/") {
		t.Fatalf("link base = %s", body)
	}
	s.SetFileID(drv, "/b.txt", "foreign$x!y")
	if s.FileID(drv, "/b.txt") != "foreign$x!y" {
		t.Fatal("SetFileID")
	}
}
