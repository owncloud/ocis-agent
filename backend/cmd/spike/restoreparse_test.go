package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const versionsBody = `<d:multistatus xmlns:d="DAV:" xmlns:oc="http://owncloud.org/ns">
<d:response><d:href>/remote.php/dav/meta/s$p%21n/</d:href><d:propstat><d:prop><d:resourcetype><d:collection/></d:resourcetype></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response>
<d:response><d:href>/remote.php/dav/meta/s$p%21n/v/n.REV.2026-12-14T15:40:03.520858763Z</d:href><d:propstat><d:prop><oc:fileid>versions$!n@n.REV.x</oc:fileid><d:getetag>"c0"</d:getetag><d:resourcetype></d:resourcetype><d:getcontentlength>3</d:getcontentlength></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat><d:propstat><d:prop><oc:file-parent></oc:file-parent></d:prop><d:status>HTTP/1.1 404 Not Found</d:status></d:propstat></d:response>
</d:multistatus>`

const trashBody = `<d:multistatus xmlns:d="DAV:" xmlns:oc="http://owncloud.org/ns">
<d:response><d:href>/remote.php/dav/spaces/trash-bin/s$p/0b23/</d:href><d:propstat><d:prop><oc:trashbin-original-filename>dir</oc:trashbin-original-filename><oc:trashbin-original-location>a/dir</oc:trashbin-original-location><oc:trashbin-delete-timestamp>1792068302</oc:trashbin-delete-timestamp><d:resourcetype><d:collection/></d:resourcetype><oc:size>4096</oc:size></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response>
</d:multistatus>`

func TestParsePropsVersions(t *testing.T) {
	got, err := parseProps([]byte(versionsBody))
	if err != nil || len(got) != 2 {
		t.Fatalf("got %v, %v", got, err)
	}
	if !got[0].Dir || got[1].Dir || got[1].ETag != `"c0"` || got[1].Length != "3" {
		t.Fatalf("got %+v", got)
	}
	if k := lastSegment(got[1].Href); k != "n.REV.2026-12-14T15:40:03.520858763Z" {
		t.Fatalf("key %q", k)
	}
}

func TestParsePropsTrash(t *testing.T) {
	got, err := parseProps([]byte(trashBody))
	if err != nil || len(got) != 1 {
		t.Fatalf("got %v, %v", got, err)
	}
	e := got[0]
	if !e.Dir || e.OrigName != "dir" || e.OrigLoc != "a/dir" || e.DeleteTS != "1792068302" || e.Size != "4096" || lastSegment(e.Href) != "0b23" {
		t.Fatalf("got %+v", e)
	}
	if _, err := parseProps([]byte("not xml")); err == nil {
		t.Fatal("expected an error")
	}
}

func TestLastSegmentNeverReturnsAPseudoKey(t *testing.T) {
	for _, href := range []string{"", "/", ".", "..", "/a/.", "/a/..", "%zz", "/a/b%2Fc/.."} {
		if got := lastSegment(href); got != "" {
			t.Errorf("lastSegment(%q) = %q, want empty", href, got)
		}
	}
	if got := lastSegment("/remote.php/dav/spaces/trash-bin/d/k1/"); got != "k1" {
		t.Errorf("got %q", got)
	}
}

func TestTrashRequestsNeedAValidKey(t *testing.T) {
	p := &restoreProbe{}
	for _, k := range []string{"", ".", "..", "a/b"} {
		if _, err := p.restore(k, "/x", nil); err == nil {
			t.Errorf("restore with key %q must be refused before any request", k)
		}
		if _, err := p.purge(k); err == nil {
			t.Errorf("purge with key %q must be refused before any request", k)
		}
	}
}

func TestEnabledRejectsUnknownProbes(t *testing.T) {
	if on, err := enabled("sse, restore"); err != nil || !on["sse"] || !on["restore"] || on["renewal"] {
		t.Fatalf("got %v %v", on, err)
	}
	for _, bad := range []string{"", "sse,bogus", "restor"} {
		if _, err := enabled(bad); err == nil {
			t.Errorf("enabled(%q) must fail", bad)
		}
	}
}

func TestTrashItemPropfindNeedsAKey(t *testing.T) {
	p := &restoreProbe{} // no client: any request would panic
	for _, k := range []string{"", ".", ".."} {
		if got := p.itemStatus(k, "0"); got != "no key" {
			t.Errorf("itemStatus(%q) = %q", k, got)
		}
		if code, ps := p.itemProps(k, "1"); code != 0 || ps != nil {
			t.Errorf("itemProps(%q) = %d %v", k, code, ps)
		}
	}
}

func TestResponsesOverTheCapAreErrorsNotTruncations(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(strings.Repeat("x", 2<<20)))
	}))
	defer srv.Close()
	c := newClient(srv.URL, false)
	if _, err := c.do(context.Background(), cred{"u", "p"}, http.MethodGet, "/", nil, nil); err == nil {
		t.Fatal("a body over the 1 MiB cap must be an error")
	}
	r, err := c.doLimit(context.Background(), cred{"u", "p"}, http.MethodGet, "/", nil, nil, 4<<20)
	if err != nil || len(r.body) != 2<<20 {
		t.Fatalf("doLimit = %d bytes, %v", len(r.body), err)
	}
}

func TestPickEntryComparesTimestampsNumerically(t *testing.T) {
	ps := []davProps{
		{Href: "/t/k1", OrigLoc: "a", DeleteTS: "1000"},
		{Href: "/t/k2", OrigLoc: "a", DeleteTS: "999"},
		{Href: "/t/k3", OrigLoc: "b", DeleteTS: "5000"},
		{Href: "/t/k4", OrigLoc: "a", DeleteTS: "garbage"},
	}
	e, n := pickEntry(ps, "a")
	if n != 3 || e.Href != "/t/k1" {
		t.Fatalf("pickEntry = %+v %d, want k1 of 3", e, n)
	}
	if _, n := pickEntry(ps, "none"); n != 0 {
		t.Fatalf("n = %d", n)
	}
}
