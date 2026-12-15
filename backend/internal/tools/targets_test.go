package tools

import (
	"encoding/json"
	"slices"
	"testing"
)

func TestTargetPathsNameWhatEveryEffectfulFileToolChanges(t *testing.T) {
	f := newFixture(t)
	f.put("/a/file.md", "x")
	f.put("/b/keep.md", "x")
	calls := map[string]string{
		"files.create_folder": `{"path":"/a/new"}`,
		"files.write_new":     `{"path":"/a/new.md","content":"x"}`,
		"files.overwrite":     `{"path":"/a/file.md","content":"y"}`,
		"files.delete":        `{"path":"/a/file.md"}`,
		"files.move":          `{"from":"/a/file.md","to":"/b/moved.md"}`,
		"files.copy":          `{"from":"/a/file.md","to":"/b/copied.md"}`,
		"files.reorganize":    `{"base":"/","items":[{"id":"1","op":"mkdir","path":"/a/new"},{"id":"2","op":"move","from":"/a/file.md","to":"/a/new/file.md"},{"id":"3","op":"trash","path":"/b/keep.md"}]}`,
		"files.undo": `{"job":"01JAPPRVXX0000000000000000","items":[{"id":"1","ref":"01JAPPRVXX0000000000000000/1","op":"move","from":"/a/file.md","to":"/b/back.md","etag":"\"e\""},` +
			`{"id":"2","ref":"01JAPPRVXX0000000000000000/2","op":"restore","key":"k","path":"/a/restored.md"}]}`,
	}
	reg, err := NewDefault()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range reg.Names() {
		tool, _ := reg.Get(name)
		args, ok := calls[name]
		if tool.Risk(json.RawMessage(args)) == RiskRead || tool.AutoAllowed() {
			continue
		}
		if !ok {
			t.Errorf("%s: no test call: add one so its target paths are checked", name)
			continue
		}
		p, err := tool.Prepare(bg, f.env, json.RawMessage(args))
		if err != nil {
			t.Fatalf("%s: prepare: %v", name, err)
		}
		var doc PreviewDoc
		if err := json.Unmarshal(p.Preview, &doc); err != nil {
			t.Fatal(err)
		}
		if got := TargetPaths(json.RawMessage(args)); !slices.Equal(got, doc.Paths) {
			t.Errorf("%s: TargetPaths = %q, the preview names %q", name, got, doc.Paths)
		}
	}
}

func TestTargetPathsCleansAndDropsInvalidPaths(t *testing.T) {
	cases := map[string][]string{
		`{"path":"/a//b/"}`:         {"/a/b"},
		`{"from":"/x","to":"/y"}`:   {"/x", "/y"},
		`{"path":"relative"}`:       nil,
		`{"path":"/a/../b"}`:        nil,
		`{"path":"/a\u202eb"}`:      nil,
		`{"from":"/x","to":7}`:      nil,
		`[]`:                        nil,
		`not json`:                  nil,
		`{"content":"/not/a/path"}`: nil,
		`{"path":"/same","from":"/same","to":"/other"}`: {"/same", "/other"},
	}
	for args, want := range cases {
		if got := TargetPaths(json.RawMessage(args)); !slices.Equal(got, want) {
			t.Errorf("TargetPaths(%s) = %q, want %q", args, got, want)
		}
	}
}

// Only new content may be postprocessed (an upload, or the destination of
// a copy), so only those paths are waited on; a move, a folder and a
// reorganization are not.
func TestWaitPathsNameOnlyNewContent(t *testing.T) {
	cases := []struct {
		tool, args string
		want       []string
	}{
		{"files.write_new", `{"path":"/a/new.md","content":"x"}`, []string{"/a/new.md"}},
		{"files.overwrite", `{"path":"/a/new.md","content":""}`, []string{"/a/new.md"}},
		{"files.create_folder", `{"path":"/a/new"}`, nil},
		{"files.move", `{"from":"/a/f.md","to":"/b/f.md"}`, nil},
		{"files.copy", `{"from":"/a/f.md","to":"/b/f.md"}`, []string{"/b/f.md"}},
		{"files.reorganize", `{"base":"/","items":[{"id":"1","op":"mkdir","path":"/a/n"}]}`, nil},
		{"files.write_new", `not json`, nil},
	}
	for _, c := range cases {
		if got := WaitPaths(c.tool, json.RawMessage(c.args)); !slices.Equal(got, c.want) {
			t.Errorf("WaitPaths(%s, %s) = %q, want %q", c.tool, c.args, got, c.want)
		}
	}
}
