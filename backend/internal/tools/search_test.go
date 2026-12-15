package tools

import (
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"testing"

	"github.com/owncloud/ocis-agent/backend/internal/ocisclient"
)

func seedSearch(f fixture) {
	f.put("/acme-root.txt", "x")
	f.put("/docs/acme-contract.txt", "Termination date 2027. zebrafish")
	f.put("/docs/sub/Acme Notes.md", "notes")
	f.put("/docsx/acme-elsewhere.txt", "x")
	f.put("/.ocis-agent/memory/acme.md", "memory")
	f.put("/.ocis-agent/README.md", "acme readme")
}

// searchLines returns the block's lines split into columns.
func searchLines(t *testing.T, res Result) [][]string {
	t.Helper()
	if len(res.Blocks) != 1 || res.Blocks[0].Source != "search" {
		t.Fatalf("blocks = %+v", res.Blocks)
	}
	if res.Blocks[0].Content == "" {
		return nil
	}
	var out [][]string
	for _, l := range strings.Split(res.Blocks[0].Content, "\n") {
		out = append(out, strings.Split(l, "\t"))
	}
	return out
}

func TestSearchListsMatchesWithRefsAndNeverReservedPaths(t *testing.T) {
	f := newFixture(t)
	seedSearch(f)
	res, err := f.run(t, NewSearch(), `{"query":"ACME"}`)
	if err != nil {
		t.Fatal(err)
	}
	lines := searchLines(t, res)
	var paths []string
	for _, cols := range lines {
		if len(cols) != 6 {
			t.Fatalf("columns = %q", cols)
		}
		paths = append(paths, cols[5])
	}
	if strings.Join(paths, ",") != "/acme-root.txt,/docs/acme-contract.txt,/docs/sub/Acme Notes.md,/docsx/acme-elsewhere.txt" {
		t.Fatalf("paths = %v", paths)
	}
	if res.Summary != "4 match(es)" {
		t.Fatalf("summary = %q", res.Summary)
	}
	if len(res.Files) != 4 {
		t.Fatalf("files = %+v", res.Files)
	}
	for i, fr := range res.Files {
		id := f.fake.FileID(testDrive, fr.Path)
		if fr.Ref != lines[i][4] || fr.FileID != id || fr.Path != paths[i] || fr.Link != f.fake.URL+"/f/"+url.PathEscape(id) ||
			fr.Name != paths[i][strings.LastIndex(paths[i], "/")+1:] || fr.Ref != RefOf(id) {
			t.Fatalf("file %d = %+v (line %q)", i, fr, lines[i])
		}
	}
	if !strings.HasPrefix(res.Files[0].Ref, "f") || len(res.Files[0].Ref) != 9 {
		t.Fatalf("ref = %q", res.Files[0].Ref)
	}
}

func TestSearchFolderNarrowsAndReservedFoldersAreRefused(t *testing.T) {
	f := newFixture(t)
	seedSearch(f)
	res, err := f.run(t, NewSearch(), `{"query":"acme","folder":"/docs/"}`)
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, cols := range searchLines(t, res) {
		paths = append(paths, cols[5])
	}
	if strings.Join(paths, ",") != "/docs/acme-contract.txt,/docs/sub/Acme Notes.md" {
		t.Fatalf("paths = %v", paths)
	}
	for _, folder := range []string{"/.ocis-agent", "/.ocis-agent/memory", "/.OCIS-AGENT"} {
		_, err := f.run(t, NewSearch(), `{"query":"acme","folder":"`+folder+`"}`)
		if !errors.Is(err, ErrRefused) {
			t.Fatalf("folder %s: %v", folder, err)
		}
	}
}

func TestSearchRefusesQueriesThatCouldEscapeTheirScope(t *testing.T) {
	f := newFixture(t)
	seedSearch(f)
	f.fake.ResetRequests()
	for _, args := range []string{
		`{}`, `{"query":""}`, `{"query":"   "}`, `{"query":"a\"b"}`, `{"query":"x\" OR name:\"*"}`,
		`{"query":"scope:other!x acme"}`, `{"query":"acme Scope:x"}`, `{"query":"vault:true"}`,
		`{"query":"a\nb"}`, `{"query":"a‮b"}`, `{"query":"a​b"}`, `{"query":"` + strings.Repeat("a", 201) + `"}`,
		`{"query":"a b c d e f g h i"}`, `{"query":"a","limit":0}`, `{"query":"a","limit":51}`,
		`{"query":"a","folder":"docs"}`, `{"query":"a","folder":"/docs/../x"}`, `{"query":"a","drive":"other"}`,
		`{"query":"a","Query":"b"}`,
	} {
		if _, err := f.run(t, NewSearch(), args); !errors.Is(err, ErrInvalidArgs) {
			t.Fatalf("%s: %v", args, err)
		}
	}
	if n := len(f.fake.Requests()); n != 0 {
		t.Fatalf("%d requests for refused queries", n)
	}
}

func TestSearchCapsAndCountsAgainstTheReadBudget(t *testing.T) {
	f := newFixture(t)
	for i := range 30 {
		f.put("/many/acme-"+string(rune('a'+i%26))+strings.Repeat("x", i)+".txt", "x")
	}
	res, err := f.run(t, NewSearch(), `{"query":"acme","limit":5}`)
	if err != nil {
		t.Fatal(err)
	}
	if n := len(searchLines(t, res)); n != 5 || len(res.Files) != 5 {
		t.Fatalf("lines %d files %d", n, len(res.Files))
	}
	if res.Summary != "30 match(es); showing the first 5" {
		t.Fatalf("summary = %q", res.Summary)
	}
	f.env.Reads = NewReadBudget(int64(len(res.Blocks[0].Content)) + 10)
	if _, err := f.run(t, NewSearch(), `{"query":"acme","limit":5}`); err != nil {
		t.Fatal(err)
	}
	if left := f.env.Reads.Remaining(); left != 10 {
		t.Fatalf("budget left %d", left)
	}
	if _, err := f.run(t, NewSearch(), `{"query":"acme","limit":5}`); !errors.Is(err, ErrRefused) {
		t.Fatalf("over budget: %v", err)
	}
}

func TestSearchEscapesNamesAndSnippets(t *testing.T) {
	f := newFixture(t)
	f.put("/docs/evil‮txt.exe acme", "x")
	f.put("/docs/contract.txt", "intro \tzebrafish‮ end")
	f.fake.SetContentSearch(true)
	res, err := f.run(t, NewSearch(), `{"query":"acme"}`)
	if err != nil {
		t.Fatal(err)
	}
	if c := res.Blocks[0].Content; !strings.Contains(c, `evil\u{202E}txt.exe acme`) || strings.ContainsRune(c, 0x202e) {
		t.Fatalf("name not escaped: %q", c)
	}
	res, err = f.run(t, NewSearch(), `{"query":"zebrafish"}`)
	if err != nil {
		t.Fatal(err)
	}
	lines := searchLines(t, res)
	if len(lines) != 1 || len(lines[0]) != 7 || !strings.HasPrefix(lines[0][6], "match: ") ||
		!strings.Contains(lines[0][6], `\u{0009}<mark>zebrafish</mark>\u{202E}`) {
		t.Fatalf("snippet = %q", lines)
	}
	if strings.Contains(res.Summary, "zebrafish") {
		t.Fatal("the summary must not carry search text")
	}
}

func TestSearchErrorsFailClosed(t *testing.T) {
	f := newFixture(t)
	f.fake.SetSearchResponse("<broken")
	if _, err := f.run(t, NewSearch(), `{"query":"acme"}`); !errors.Is(err, ocisclient.ErrMalformed) {
		t.Fatalf("malformed: %v", err)
	}
	f.fake.SetSearchResponse("")
	f.fake.Fail("REPORT", "/", 401, 1)
	if _, err := f.run(t, NewSearch(), `{"query":"acme"}`); !errors.Is(err, ocisclient.ErrUnauthorized) {
		t.Fatalf("401: %v", err)
	}
}

func TestSearchReportsWhenOCISHasMore(t *testing.T) {
	f := newFixture(t)
	for i := range 3 {
		f.put("/.ocis-agent/memory/acme-"+string(rune('a'+i))+".md", "m")
	}
	f.put("/acme.txt", "x")
	res, err := f.run(t, NewSearch(), `{"query":"acme"}`)
	if err != nil {
		t.Fatal(err)
	}
	if res.Summary != "1 match(es)" || len(res.Files) != 1 {
		t.Fatalf("reserved hits must not be counted: %q", res.Summary)
	}
}

func TestListingsCarryRefsOfTheirFiles(t *testing.T) {
	f := newFixture(t)
	f.put("/docs/a.md", "a")
	f.put("/docs/sub/c.md", "c")
	res, err := f.run(t, NewList(), `{"path":"/docs"}`)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Files) != 2 || res.Files[0].Path != "/docs/a.md" || res.Files[1].Path != "/docs/sub" || res.Files[1].Dir != true {
		t.Fatalf("files = %+v", res.Files)
	}
	if !strings.Contains(res.Blocks[0].Content, "\t"+res.Files[0].Ref+"\t/docs/a.md") {
		t.Fatalf("content = %q", res.Blocks[0].Content)
	}
	st, err := f.run(t, NewStat(), `{"path":"/docs/a.md"}`)
	if err != nil || len(st.Files) != 1 || st.Files[0].Ref != res.Files[0].Ref {
		t.Fatalf("stat = %+v %v", st, err)
	}
	rd, err := f.run(t, NewReadText(), `{"path":"/docs/a.md"}`)
	if err != nil || len(rd.Files) != 1 || rd.Files[0].Ref != res.Files[0].Ref {
		t.Fatalf("read = %+v %v", rd, err)
	}
	rc, err := f.run(t, newRecentChanges(f.fake.Now), `{}`)
	if err != nil || len(rc.Files) == 0 {
		t.Fatalf("recent = %+v %v", rc, err)
	}
	// a file without a usable link gets no ref
	f.fake.SetPrivateLinkBase("https://evil.example")
	res, err = f.run(t, NewList(), `{"path":"/docs"}`)
	if err != nil || len(res.Files) != 0 || !strings.Contains(res.Blocks[0].Content, "\t-\t/docs/a.md") {
		t.Fatalf("foreign link: %+v %v", res, err)
	}
}

func TestSearchSaysWhenTheServerHasMoreThanOnePage(t *testing.T) {
	f := newFixture(t)
	for i := range ocisclient.MaxSearchLimit + 10 {
		f.put("/p/acme-"+strings.Repeat("x", i)+".txt", "x")
	}
	res, err := f.run(t, NewSearch(), `{"query":"acme","limit":3}`)
	if err != nil {
		t.Fatal(err)
	}
	if res.Summary != "200 match(es); showing the first 3; the server found more than it returned, so narrow the query or the folder" {
		t.Fatalf("summary = %q", res.Summary)
	}
}

func TestSearchRefusesALongWordInPrepare(t *testing.T) {
	f := newFixture(t)
	word := strings.Repeat("a", 101)
	_, err := NewSearch().Prepare(bg, f.env, json.RawMessage(`{"query":"acme `+word+`"}`))
	if !errors.Is(err, ErrInvalidArgs) || !strings.Contains(err.Error(), "at most 100 bytes") {
		t.Fatalf("err = %v", err)
	}
	if _, err := NewSearch().Prepare(bg, f.env, json.RawMessage(`{"query":"acme `+word[:100]+`"}`)); err != nil {
		t.Fatalf("a 100-byte word: %v", err)
	}
}
