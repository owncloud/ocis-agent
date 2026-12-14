package doctext

import (
	"strings"
	"testing"
)

func TestTextEscapesMarkdownThatWouldChangeTheStructure(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"plain words", "plain words"},
		{"# not a heading", `\# not a heading`},
		{"- not a list", `\- not a list`},
		{"+ not a list", `\+ not a list`},
		{"* not a list", `\* not a list`},
		{"12. not a list", `12\. not a list`},
		{"3) not a list", `3\) not a list`},
		{"> not a quote", `\> not a quote`},
		{"===", `\===`},
		{"    not code", "not code"},
		{"```", "\\`\\`\\`"},
		{"a | b", `a \| b`},
		{"**not bold** and _not italic_", `\*\*not bold\*\* and \_not italic\_`},
		{"[link](http://x)", `\[link\](http://x)`},
		{"<b>html</b>", `\<b\>html\</b\>`},
		{`back\slash`, `back\\slash`},
		{"line one\n# line two", "line one\n\\# line two"},
		{"tab\tstays", "tab\tstays"},
		{"bell\x07gone\r\nnext", "bellgone\nnext"},
	} {
		if got := mdText(tc.in); got != tc.want {
			t.Errorf("mdText(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestCellsEscapePipesAndNewlines(t *testing.T) {
	if got := mdCell(" a|b\nc\r\nd "); got != `a\|b<br>c<br>d` {
		t.Fatalf("cell = %q", got)
	}
	if got := mdCell("# x"); got != "# x" {
		t.Fatalf("a cell is never a block start: %q", got)
	}
}

func TestSpansKeepBoldAndItalic(t *testing.T) {
	got := mdSpans([]span{{text: "plain "}, {text: "bold ", bold: true}, {text: "both", bold: true, italic: true}, {text: " it", italic: true}, {text: "*"}})
	if want := `plain **bold** ***both*** *it*\*`; got != want {
		t.Fatalf("spans = %q, want %q", got, want)
	}
	if got := mdSpans([]span{{text: "   ", bold: true}, {text: "x"}}); got != "   x" {
		t.Fatalf("whitespace-only bold = %q", got)
	}
}

func TestTableRendersHeaderAndCapsWithMarkers(t *testing.T) {
	got := mdTable([][]string{{"a", "b|c"}, {"1"}, {"2", "3", "4"}}, 0, 0, limits{maxRows: 10, maxCols: 10}, 1000)
	want := "| a | b\\|c |  |\n| --- | --- | --- |\n| 1 |  |  |\n| 2 | 3 | 4 |"
	if got != want {
		t.Fatalf("table =\n%s\nwant\n%s", got, want)
	}
	rows := [][]string{}
	for i := 0; i < 5; i++ {
		rows = append(rows, []string{"x", "y", "z"})
	}
	got = mdTable(rows, 50000, 7, limits{maxRows: 3, maxCols: 2}, 1000)
	want = "| x | y |\n| --- | --- |\n| x | y |\n| x | y |\n\n… 49,997 more rows\n… 5 more columns"
	if got != want {
		t.Fatalf("capped =\n%s\nwant\n%s", got, want)
	}
	if mdTable(nil, 0, 0, limits{maxRows: 3, maxCols: 3}, 1000) != "" {
		t.Fatal("an empty table renders nothing")
	}
}

func TestTableBytesAreCappedButKeepTheFirstRow(t *testing.T) {
	rows := [][]string{{"h"}}
	for i := 0; i < 100; i++ {
		rows = append(rows, []string{"0123456789"})
	}
	got := mdTable(rows, 0, 0, limits{maxRows: 500, maxCols: 50}, 50)
	want := "| h |\n| --- |\n| 0123456789 |\n| 0123456789 |\n\n… 98 more rows"
	if got != want {
		t.Fatalf("table =\n%s\nwant\n%s", got, want)
	}
	if got := mdTable(rows[:3], 0, 0, limits{maxRows: 500, maxCols: 50}, 1); got != "| h |\n| --- |\n| 0… |\n\n… 1 more rows" { // cells shrink to fit
		t.Fatalf("tiny budget = %q", got)
	}
}

func TestWriterCapsOutputWithAMarker(t *testing.T) {
	w := newWriter(60)
	func() {
		defer func() {
			if r := recover(); r != errFull {
				t.Fatalf("recover = %v", r)
			}
		}()
		w.block("first block")
		w.item("- one")
		w.item("- two")
		w.block(strings.Repeat("é", 100))
		t.Fatal("the writer must stop when full")
	}()
	out := w.String()
	if len(out) > 60 || !strings.HasSuffix(out, truncMarker) || !strings.HasPrefix(out, "first block\n\n- one\n- two\n\n") || !w.full {
		t.Fatalf("out = %q (%d)", out, len(out))
	}
}

func TestThousands(t *testing.T) {
	for n, want := range map[int64]string{0: "0", 999: "999", 1000: "1,000", 49800: "49,800", 1234567: "1,234,567"} {
		if got := thousands(n); got != want {
			t.Errorf("thousands(%d) = %q", n, got)
		}
	}
}

// The header and the first data row stay within the table's byte share:
// with many wide cells the per-cell cap shrinks.
func TestTableHeaderAndFirstRowFitTheShare(t *testing.T) {
	wide := strings.Repeat("x*", 1500)
	row := make([]string, 50)
	for i := range row {
		row[i] = wide
	}
	for _, share := range []int{2048, 8192, 40000} {
		out := mdTable([][]string{row, row, row}, 0, 0, defaultLimits(), share)
		body, _, _ := strings.Cut(out, "\n\n")
		if len(body) > share {
			t.Errorf("share %d: %d bytes", share, len(body))
		}
		if lines := strings.Split(body, "\n"); len(lines) < 3 || !strings.Contains(lines[2], "x") {
			t.Errorf("share %d: header and first row must stay: %q", share, body[:min(len(body), 200)])
		}
	}
}

// A heading that ends in a run of # after a space would lose it (Markdown
// strips a closing sequence), so the run is escaped.
func TestHeadingsKeepATrailingHash(t *testing.T) {
	for text, want := range map[string]string{
		"Notes #": `## Notes \#`,
		"#":       `## \#`,
		"## x ##": `## ## x \##`,
		"C#":      "## C#",
		"a #b":    "## a #b",
	} {
		w := newWriter(1 << 10)
		w.heading(2, text)
		if got := w.String(); got != want {
			t.Errorf("%q: %q, want %q", text, got, want)
		}
	}
}

// Emphasis cannot span a blank line: each piece is wrapped on its own.
func TestEmphasisStopsAtBlankLines(t *testing.T) {
	for in, want := range map[string]string{
		"one\n\ntwo":     "**one**\n\n**two**",
		" one\n \n two ": " **one**\n \n **two** ",
		"one\ntwo":       "**one\ntwo**",
		"\n\nlast\n\n":   "\n\n**last**\n\n",
	} {
		if got := mdSpans([]span{{text: in, bold: true}}); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}
