package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/owncloud/ocis-agent/backend/internal/store"
)

// contextBody is a create body with the given paths as context.
func contextBody(paths ...string) string {
	items := make([]map[string]string, 0, len(paths))
	for _, p := range paths {
		items = append(items, map[string]string{"path": p})
	}
	b, _ := json.Marshal(map[string]any{"context": items})
	return string(b)
}

type errorWithIndex struct {
	Error struct {
		Code      string `json:"code"`
		Message   string `json:"message"`
		RequestID string `json:"request_id"`
		Index     *int   `json:"index"`
	} `json:"error"`
}

func (s *stack) convCount(t *testing.T, user string) int {
	t.Helper()
	var n int
	if err := s.st.View(bg, func(tx store.Tx) error {
		var err error
		n, err = tx.CountConversations(user)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestCreateConversationWithContext(t *testing.T) {
	s := newChatStack(t)
	s.fake.PutFile(einsteinDrive, "/Downloads/x.bin", []byte("x"))
	s.fake.PutFile(einsteinDrive, "/Docs/a b.md", []byte("abc"))
	dl, _ := s.fake.FileID(einsteinDrive, "/Downloads")
	ab, _ := s.fake.FileID(einsteinDrive, "/Docs/a b.md")
	s.fake.ResetRequests()

	v := s.newConv(t, "einstein", `{"title":"About these","context":[{"path":"/Downloads"},{"path":"/Docs/a b.md"}]}`)
	three := int64(3)
	want := []contextItemView{
		{Path: "/Downloads", FileID: dl, Type: "folder", Name: "Downloads"}, // a folder has no size
		{Path: "/Docs/a b.md", FileID: ab, Type: "file", Name: "a b.md", Size: &three},
	}
	check := func(what string, got []contextItemView) {
		t.Helper()
		if len(got) != len(want) {
			t.Fatalf("%s: context = %+v", what, got)
		}
		for i := range want {
			g := got[i]
			if g.Modified == nil || *g.Modified == "" {
				t.Errorf("%s: item %d has no modified time", what, i)
			}
			g.Modified = nil
			if (g.Size == nil) != (want[i].Size == nil) || (g.Size != nil && *g.Size != *want[i].Size) {
				t.Errorf("%s: item %d size = %v, want %v", what, i, g.Size, want[i].Size)
			}
			w := want[i]
			g.Size, w.Size = nil, nil
			if g != w {
				t.Errorf("%s: item %d = %+v, want %+v", what, i, g, want[i])
			}
		}
	}
	check("create", v.Context)
	if !strings.Contains(s.as("einstein", http.MethodGet, convPath+"/"+v.ID, "").Body.String(), `"type":"folder","name":"Downloads","size":null`) {
		t.Error("a folder's size is not null")
	}
	if v.Title != "About these" {
		t.Errorf("title = %q", v.Title)
	}
	// stat with the user's own bearer on the personal drive
	for _, r := range s.fake.Requests() {
		if r.Method != "PROPFIND" || !strings.Contains(r.Path, einsteinDrive) || r.Header.Get("Authorization") != "Bearer oidc.einstein" {
			t.Errorf("request %s %s auth %q", r.Method, r.Path, r.Header.Get("Authorization"))
		}
	}
	if n := len(s.fake.Requests()); n != 2 {
		t.Errorf("%d requests to oCIS, want 2 stats", n)
	}

	rec := s.as("einstein", http.MethodGet, convPath+"/"+v.ID, "")
	var got conversationView
	strictDecode(t, rec.Body.String(), &got)
	check("get", got.Context)

	rec = s.as("einstein", http.MethodGet, convPath, "")
	var page struct {
		Conversations []conversationView `json:"conversations"`
		NextCursor    *string            `json:"next_cursor"`
	}
	strictDecode(t, rec.Body.String(), &page)
	if len(page.Conversations) != 1 {
		t.Fatalf("list = %s", rec.Body.String())
	}
	check("list", page.Conversations[0].Context)

	// a rename keeps the context; a plain conversation has an empty list
	rec = s.as("einstein", http.MethodPut, convPath+"/"+v.ID, `{"title":"x"}`)
	strictDecode(t, rec.Body.String(), &got)
	check("rename", got.Context)
	plain := s.newConv(t, "einstein", "")
	if plain.Context == nil || len(plain.Context) != 0 {
		t.Errorf("plain context = %#v, want []", plain.Context)
	}
	if !strings.Contains(s.as("einstein", http.MethodGet, convPath+"/"+plain.ID, "").Body.String(), `"context":[]`) {
		t.Error("a conversation without a selection does not carry context: []")
	}
}

func TestCreateConversationContextValidation(t *testing.T) {
	s := newChatStack(t)
	s.fake.PutFile(einsteinDrive, "/Docs/a.md", []byte("abc"))
	s.fake.PutFile(einsteinDrive, "/.ocis-agent/memory/profile.md", []byte("me"))
	s.fake.PutFile(marieDrive, "/Secret/m.md", []byte("marie's"))
	var many []string
	for i := range store.MaxContextItems + 1 {
		p := fmt.Sprintf("/f%02d.md", i)
		s.fake.PutFile(einsteinDrive, p, []byte("x"))
		many = append(many, p)
	}
	idx := func(i int) *int { return &i }
	for _, c := range []struct {
		name  string
		body  string
		index *int
		code  string
		stats bool // oCIS is asked before the refusal
	}{
		{name: "empty list", body: `{"context":[]}`, code: "bad_context"},
		{name: "over 20", body: contextBody(many...), code: "bad_context"},
		{name: "root", body: contextBody("/"), index: idx(0), code: "bad_context"},
		{name: "relative", body: contextBody("/Docs/a.md", "Docs"), index: idx(1), code: "bad_context"},
		{name: "not clean", body: contextBody("/Docs/"), index: idx(0), code: "bad_context"},
		{name: "dot segment", body: contextBody("/Docs/../Docs/a.md"), index: idx(0), code: "bad_context"},
		{name: "control character", body: contextBody("/Docs/a\u202e.md"), index: idx(0), code: "bad_context"},
		{name: "reserved folder", body: contextBody("/Docs/a.md", "/.ocis-agent"), index: idx(1), code: "bad_context"},
		{name: "reserved file", body: contextBody("/.ocis-agent/memory/profile.md"), index: idx(0), code: "bad_context"},
		{name: "reserved, other case", body: contextBody("/.OCIS-Agent/memory"), index: idx(0), code: "bad_context"},
		{name: "missing", body: contextBody("/Docs/a.md", "/Docs/nope.md"), index: idx(1), code: "bad_context", stats: true},
		{name: "another user's file", body: contextBody("/Secret/m.md"), index: idx(0), code: "bad_context", stats: true},
		{name: "twice", body: contextBody("/Docs/a.md", "/f00.md", "/Docs/a.md"), index: idx(2), code: "bad_context", stats: true},
		{name: "unknown item field", body: `{"context":[{"path":"/Docs/a.md","file_id":"x"}]}`, code: "invalid_request"},
		{name: "key case", body: `{"context":[{"Path":"/Docs/a.md"}]}`, code: "invalid_request"},
		{name: "path not a string", body: `{"context":[{"path":1}]}`, code: "invalid_request"},
		{name: "path missing", body: `{"context":[{}]}`, code: "invalid_request"},
		{name: "context not a list", body: `{"context":{"path":"/Docs/a.md"}}`, code: "invalid_request"},
		{name: "item not an object", body: `{"context":["/Docs/a.md"]}`, code: "invalid_request"},
	} {
		t.Run(c.name, func(t *testing.T) {
			s.fake.Advance(time.Second) // past the selection cooldown
			s.fake.ResetRequests()
			rec := s.as("einstein", http.MethodPost, convPath, c.body)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d %s", rec.Code, rec.Body.String())
			}
			var e errorWithIndex
			strictDecode(t, rec.Body.String(), &e)
			if e.Error.Code != c.code || e.Error.Message != errorMessages[c.code] {
				t.Errorf("error = %+v", e.Error)
			}
			switch {
			case c.index == nil && e.Error.Index != nil:
				t.Errorf("index = %d, want none", *e.Error.Index)
			case c.index != nil && (e.Error.Index == nil || *e.Error.Index != *c.index):
				t.Errorf("index = %v, want %d (%s)", e.Error.Index, *c.index, rec.Body.String())
			}
			if n := len(s.fake.Requests()); !c.stats && n != 0 {
				t.Errorf("%d requests to oCIS before a refusal the API can make itself", n)
			}
			if n := s.convCount(t, einsteinID); n != 0 {
				t.Errorf("%d conversations stored", n)
			}
		})
	}
	// exactly 20 is fine
	s.fake.Advance(time.Second)
	if v := s.newConv(t, "einstein", contextBody(many[:store.MaxContextItems]...)); len(v.Context) != store.MaxContextItems {
		t.Fatalf("20 items: %d", len(v.Context))
	}
}

func TestCreateConversationWithContextNeedsEnrolment(t *testing.T) {
	s := newStack(t)
	s.fake.PutFile(einsteinDrive, "/Docs/a.md", []byte("abc"))
	s.fake.ResetRequests()
	rec := s.as("einstein", http.MethodPost, convPath, contextBody("/Docs/a.md"))
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"not_enrolled"`) {
		t.Fatalf("status = %d %s", rec.Code, rec.Body.String())
	}
	for _, r := range s.fake.Requests() {
		if r.Method == "PROPFIND" {
			t.Errorf("stat before the enrolment check: %s", r.Path)
		}
	}
}

func TestCreateConversationWithContextUpstreamErrors(t *testing.T) {
	s := newChatStack(t)
	s.fake.PutFile(einsteinDrive, "/Docs/a.md", []byte("abc"))
	s.fake.Fail("PROPFIND", "", http.StatusInternalServerError, 1)
	rec := s.as("einstein", http.MethodPost, convPath, contextBody("/Docs/a.md"))
	if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), `"upstream_unavailable"`) {
		t.Fatalf("oCIS 500: %d %s", rec.Code, rec.Body.String())
	}
	if n := s.convCount(t, einsteinID); n != 0 {
		t.Fatalf("%d conversations stored", n)
	}
	// without a file stater the API cannot check a selection
	s2 := newStack(t, func(d *Deps) { d.Files = nil })
	s2.enroll(t, "einstein")
	rec = s2.as("einstein", http.MethodPost, convPath, contextBody("/Docs/a.md"))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("no stater: %d %s", rec.Code, rec.Body.String())
	}
	if rec := s2.as("einstein", http.MethodPost, convPath, `{"title":"plain"}`); rec.Code != http.StatusCreated {
		t.Fatalf("plain create without a stater: %d", rec.Code)
	}
}

func TestListConversationsByFileID(t *testing.T) {
	s := newChatStack(t)
	s.fake.PutFile(einsteinDrive, "/Downloads/x.bin", []byte("x"))
	s.fake.PutFile(einsteinDrive, "/Docs/a.md", []byte("abc"))
	s.fake.PutFile(marieDrive, "/Mine/m.md", []byte("m"))
	dl, _ := s.fake.FileID(einsteinDrive, "/Downloads")
	mine, _ := s.fake.FileID(marieDrive, "/Mine/m.md")

	a := s.newConv(t, "einstein", contextBody("/Downloads"))
	s.fake.Advance(1e9)
	b := s.newConv(t, "einstein", contextBody("/Docs/a.md"))
	s.fake.Advance(1e9)
	c := s.newConv(t, "einstein", contextBody("/Docs/a.md", "/Downloads"))
	s.fake.Advance(1e9)
	s.newConv(t, "einstein", "")
	m := s.newConv(t, "marie", contextBody("/Mine/m.md"))
	s.fake.Advance(1e9)

	type page struct {
		Conversations []conversationView `json:"conversations"`
		NextCursor    *string            `json:"next_cursor"`
	}
	list := func(login, q string) (int, page, string) {
		rec := s.as(login, http.MethodGet, convPath+"?"+q, "")
		var p page
		if rec.Code == http.StatusOK {
			strictDecode(t, rec.Body.String(), &p)
		}
		return rec.Code, p, rec.Body.String()
	}
	ids := func(p page) []string {
		var out []string
		for _, c := range p.Conversations {
			out = append(out, c.ID)
		}
		return out
	}
	fid := url.QueryEscape(dl)
	if st, p, body := list("einstein", "file_id="+fid); st != 200 || !equalStrings(ids(p), []string{c.ID, a.ID}) || p.NextCursor != nil {
		t.Fatalf("file_id = %d %v (%s)", st, ids(p), body)
	}
	// paging
	st, p1, _ := list("einstein", "file_id="+fid+"&limit=1")
	if st != 200 || !equalStrings(ids(p1), []string{c.ID}) || p1.NextCursor == nil || len(p1.Conversations[0].Context) != 2 {
		t.Fatalf("page 1 = %d %+v", st, p1)
	}
	st, p2, _ := list("einstein", "file_id="+fid+"&limit=1&cursor="+*p1.NextCursor)
	if st != 200 || !equalStrings(ids(p2), []string{a.ID}) {
		t.Fatalf("page 2 = %d %v", st, ids(p2))
	}
	if p2.NextCursor != nil {
		st, p3, _ := list("einstein", "file_id="+fid+"&limit=1&cursor="+*p2.NextCursor)
		if st != 200 || len(p3.Conversations) != 0 || p3.NextCursor != nil {
			t.Fatalf("page 3 = %d %+v", st, p3)
		}
	}
	// another user's file id never shows their conversations, nor ours to them
	if st, p, _ := list("einstein", "file_id="+url.QueryEscape(mine)); st != 200 || len(p.Conversations) != 0 {
		t.Fatalf("foreign file id = %d %v", st, ids(p))
	}
	if st, p, _ := list("marie", "file_id="+fid); st != 200 || len(p.Conversations) != 0 {
		t.Fatalf("marie with einstein's id = %d %v", st, ids(p))
	}
	if st, p, _ := list("marie", "file_id="+url.QueryEscape(mine)); st != 200 || !equalStrings(ids(p), []string{m.ID}) {
		t.Fatalf("marie = %d %v", st, ids(p))
	}
	// strict query: a cursor outside the filtered list, a foreign cursor,
	// malformed, empty or repeated file ids
	for _, q := range []string{
		"file_id=" + fid + "&cursor=" + b.ID,
		"file_id=" + fid + "&cursor=" + m.ID,
		"file_id=",
		"file_id=a%20b",
		"file_id=" + strings.Repeat("x", store.MaxFileIDBytes+1),
		"file_id=" + fid + "&file_id=" + fid,
		"fileid=" + fid,
	} {
		if st, _, body := list("einstein", q); st != http.StatusBadRequest || !strings.Contains(body, `"invalid_request"`) {
			t.Errorf("%s = %d %s", q, st, body)
		}
	}
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestABadTitleIsRefusedBeforeOCISIsAsked(t *testing.T) {
	s := newChatStack(t)
	s.fake.PutFile(einsteinDrive, "/Docs/a.md", []byte("abc"))
	s.fake.ResetRequests()
	for _, title := range []string{strings.Repeat("x", store.MaxConversationTitle+1), "a\\u0007b"} {
		body := `{"title":"` + title + `","context":[{"path":"/Docs/a.md"}]}`
		rec := s.as("einstein", http.MethodPost, convPath, body)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"invalid_request"`) {
			t.Fatalf("title %q = %d %s", title, rec.Code, rec.Body.String())
		}
	}
	if n := len(s.fake.Requests()); n != 0 {
		t.Fatalf("%d requests to oCIS for a refused title", n)
	}
	if n := s.convCount(t, einsteinID); n != 0 {
		t.Fatalf("%d conversations stored", n)
	}
	// and the cooldown was not used up by them
	if v := s.newConv(t, "einstein", `{"title":"ok","context":[{"path":"/Docs/a.md"}]}`); len(v.Context) != 1 {
		t.Fatalf("context = %+v", v.Context)
	}
}

func TestCreatingWithASelectionHasACooldown(t *testing.T) {
	s := newChatStack(t)
	s.fake.PutFile(einsteinDrive, "/Docs/a.md", []byte("abc"))
	s.newConv(t, "einstein", contextBody("/Docs/a.md"))
	s.fake.ResetRequests()
	rec := s.as("einstein", http.MethodPost, convPath, contextBody("/Docs/a.md"))
	if rec.Code != http.StatusTooManyRequests || !strings.Contains(rec.Body.String(), `"rate_limited"`) || rec.Header().Get("Retry-After") != "1" {
		t.Fatalf("second create = %d %s (Retry-After %q)", rec.Code, rec.Body.String(), rec.Header().Get("Retry-After"))
	}
	if n := len(s.fake.Requests()); n != 0 {
		t.Fatalf("%d requests to oCIS inside the cooldown", n)
	}
	// a refused selection uses it up too
	s.fake.Advance(time.Second)
	if rec := s.as("einstein", http.MethodPost, convPath, contextBody("/Docs/nope.md")); rec.Code != http.StatusBadRequest {
		t.Fatalf("missing item = %d", rec.Code)
	}
	if rec := s.as("einstein", http.MethodPost, convPath, contextBody("/Docs/a.md")); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("after a refused selection = %d", rec.Code)
	}
	// conversations without a selection, sending and other users are not held back
	plain := s.newConv(t, "einstein", "")
	s.send(t, "einstein", plain.ID, "hi")
	s.fake.PutFile(marieDrive, "/m.md", []byte("m"))
	s.newConv(t, "marie", contextBody("/m.md"))
	s.fake.Advance(time.Second)
	s.newConv(t, "einstein", contextBody("/Docs/a.md"))
}
