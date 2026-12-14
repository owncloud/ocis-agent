package doctext

import (
	"flag"
	"os"
	"path/filepath"
	"testing"
)

// -update regenerates the fixture documents under testdata from their
// builders and rewrites the golden Markdown next to them. Review the diff.
var update = flag.Bool("update", false, "rewrite the testdata fixtures and golden files")

// fixtures maps a testdata file name to the builder of its content. The
// documents are small hand-written packages modelled on what Word, Excel,
// PowerPoint and LibreOffice write.
var fixtures = map[string]func(testing.TB) []byte{}

func TestGoldenMarkdown(t *testing.T) {
	if len(fixtures) == 0 {
		t.Fatal("no fixtures")
	}
	for name, build := range fixtures {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join("testdata", name)
			if *update {
				if err := os.WriteFile(path, build(t), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			doc, err := Extract(bg, "/"+name, data, Options{MaxOutput: 1 << 20})
			if err != nil {
				t.Fatalf("extract: %v", err)
			}
			if *update {
				if err := os.WriteFile(path+".md", []byte(doc.Markdown), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(path + ".md")
			if err != nil {
				t.Fatal(err)
			}
			if doc.Markdown != string(want) {
				t.Fatalf("markdown of %s =\n%s\n--- want ---\n%s", name, doc.Markdown, want)
			}
		})
	}
}
