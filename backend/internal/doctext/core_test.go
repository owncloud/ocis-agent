package doctext

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"
)

var bg = context.Background()

// zipOf builds a zip archive of name/content pairs, in order.
func zipOf(t testing.TB, files ...string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for i := 0; i+1 < len(files); i += 2 {
		w, err := zw.CreateHeader(&zip.FileHeader{Name: files[i], Method: zip.Deflate, Modified: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(files[i+1])); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// testFormat registers a converter that renders the text of a.xml.
const testFormat Format = "TEST"

func init() {
	converters[testFormat] = func(r *run, data []byte) {
		z := r.openZip(data)
		x := z.xml("a.xml")
		if x == nil {
			fail()
		}
		for {
			tok := x.next()
			if tok == nil {
				return
			}
			if s, ok := tok.(text); ok {
				r.w.block(mdText(string(s)))
			}
		}
	}
}

func extractTest(t *testing.T, data []byte, lim limits) (Doc, error) {
	t.Helper()
	return extract(bg, testFormat, data, Options{MaxOutput: 1 << 20}, lim)
}

func TestExtractReadsAZipPart(t *testing.T) {
	doc, err := extractTest(t, zipOf(t, "A.XML", "<a><b>hello</b><c># world</c></a>"), defaultLimits())
	if err != nil || doc.Markdown != "hello\n\n\\# world" || doc.Format != testFormat {
		t.Fatalf("doc = %+v, %v", doc, err)
	}
}

func TestZipBombsAreRefused(t *testing.T) {
	lim := defaultLimits()
	lim.maxUnzipped = 1000
	bomb := zipOf(t, "a.xml", "<a>"+strings.Repeat("x", 100000)+"</a>")
	if len(bomb) > 1000 {
		t.Fatalf("the bomb is %d bytes", len(bomb))
	}
	if _, err := extractTest(t, bomb, lim); !errors.Is(err, ErrUnreadable) {
		t.Fatalf("total cap: err = %v", err)
	}
	lim = defaultLimits()
	lim.maxEntryBytes = 1000
	if _, err := extractTest(t, bomb, lim); !errors.Is(err, ErrUnreadable) {
		t.Fatalf("entry cap: err = %v", err)
	}
	lim = defaultLimits()
	lim.maxEntries = 3
	if _, err := extractTest(t, zipOf(t, "a.xml", "<a/>", "b", "", "c", "", "d", ""), lim); !errors.Is(err, ErrUnreadable) {
		t.Fatalf("entry count: err = %v", err)
	}
}

func TestDeepXMLAndTooManyTokensAreRefused(t *testing.T) {
	deep := strings.Repeat("<a>", 200) + "x" + strings.Repeat("</a>", 200)
	if _, err := extractTest(t, zipOf(t, "a.xml", deep), defaultLimits()); !errors.Is(err, ErrUnreadable) {
		t.Fatalf("deep: err = %v", err)
	}
	lim := defaultLimits()
	lim.maxTokens = 100
	if _, err := extractTest(t, zipOf(t, "a.xml", "<a>"+strings.Repeat("<b/>", 100)+"</a>"), lim); !errors.Is(err, ErrUnreadable) {
		t.Fatalf("tokens: err = %v", err)
	}
	if _, err := extractTest(t, zipOf(t, "a.xml", "<a><b></a>"), defaultLimits()); !errors.Is(err, ErrUnreadable) {
		t.Fatalf("malformed: err = %v", err)
	}
	if _, err := extractTest(t, []byte("not a zip"), defaultLimits()); !errors.Is(err, ErrUnreadable) {
		t.Fatalf("not a zip: err = %v", err)
	}
}

func TestErrorsNeverCarryParserOrFileText(t *testing.T) {
	_, err := extractTest(t, zipOf(t, "a.xml", "<a>SECRET<b></a>"), defaultLimits())
	if err == nil || err.Error() != "cannot read this document's text" {
		t.Fatalf("err = %v", err)
	}
}

func TestPanicsAreRecoveredAndSlowParsersStopped(t *testing.T) {
	converters["PANIC"] = func(*run, []byte) { var m map[string]int; m["x"]++ }
	stopped := make(chan struct{})
	converters["SLOW"] = func(r *run, _ []byte) {
		defer close(stopped)
		for {
			r.check()
			time.Sleep(time.Millisecond)
		}
	}
	t.Cleanup(func() { delete(converters, "PANIC"); delete(converters, "SLOW") })
	if _, err := extract(bg, "PANIC", nil, Options{}, defaultLimits()); !errors.Is(err, ErrUnreadable) {
		t.Fatalf("panic: err = %v", err)
	}
	start := time.Now()
	_, err := extract(bg, "SLOW", nil, Options{Timeout: 50 * time.Millisecond}, defaultLimits())
	if !errors.Is(err, ErrTimeout) || err.Error() != "reading this document's text took too long" || time.Since(start) > 2*time.Second {
		t.Fatalf("slow: err = %v after %v", err, time.Since(start))
	}
	select {
	case <-stopped:
	case <-time.After(2 * time.Second):
		t.Fatal("the parser goroutine must stop after the deadline")
	}
	ctx, cancel := context.WithCancel(bg)
	cancel()
	if _, err := extract(ctx, "SLOW", nil, Options{}, defaultLimits()); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled: err = %v", err)
	}
}

func TestOutputIsCappedWithAMarker(t *testing.T) {
	doc, err := extract(bg, testFormat, zipOf(t, "a.xml", "<a><b>"+strings.Repeat("word ", 100)+"</b><c>more</c></a>"), Options{MaxOutput: 100}, defaultLimits())
	if err != nil || !doc.Truncated || len(doc.Markdown) > 100 || !strings.HasSuffix(doc.Markdown, truncMarker) {
		t.Fatalf("doc = %+v, %v", doc, err)
	}
}

func TestSniffUsesTheContentFirstAndTheExtensionAsAHint(t *testing.T) {
	docx := zipOf(t, "[Content_Types].xml", "<Types/>", "_rels/.rels", `<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="word/document.xml"/></Relationships>`, "word/document.xml", "<x/>")
	xlsx := zipOf(t, "xl/workbook.xml", "<x/>")
	pptx := zipOf(t, "ppt/presentation.xml", "<x/>")
	odt := zipOf(t, "mimetype", "application/vnd.oasis.opendocument.text", "content.xml", "<x/>")
	ods := zipOf(t, "mimetype", "application/vnd.oasis.opendocument.spreadsheet", "content.xml", "<x/>")
	odp := zipOf(t, "mimetype", "application/vnd.oasis.opendocument.presentation-template", "content.xml", "<x/>")
	ole := append([]byte{0xD0, 0xCF, 0x11, 0xE0, 0xA1, 0xB1, 0x1A, 0xE1}, make([]byte, 100)...)
	for _, tc := range []struct {
		name string
		data []byte
		want Format
	}{
		{"/a.bin", docx, FormatDOCX},
		{"/a.txt", xlsx, FormatXLSX},
		{"/a", pptx, FormatPPTX},
		{"/a.zip", odt, FormatODT},
		{"/a", ods, FormatODS},
		{"/a", odp, FormatODP},
		{"/a.txt", []byte("%PDF-1.7\n..."), FormatPDF},
		{"/a.PDF", []byte("garbage\xff\x00"), FormatPDF},  // broken, but named as one: refused, not binary
		{"/a.docx", ole, FormatDOCX},                      // an encrypted OOXML file is an OLE2 container
		{"/a.doc", ole, ""},                               // legacy Word: not supported
		{"/a.pdf", []byte("just text, misnamed"), ""},     // text stays text
		{"/a.md", []byte("# notes"), ""},                  // plain text
		{"/a.zip", zipOf(t, "x.txt", "hello"), ""},        // an ordinary archive
		{"/a.xlsx", []byte{0x00, 0x01, 0xff}, FormatXLSX}, // broken, named as one
		{"/a.ODS", zipOf(t, "x.txt", "hello"), FormatODS}, // a zip named as one
	} {
		if got := Sniff(tc.name, tc.data); got != tc.want {
			t.Errorf("Sniff(%s) = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// replaceEntry returns a copy of the zip with one entry's content replaced.
func replaceEntry(t testing.TB, data []byte, name, content string) []byte {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	var files []string
	found := false
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(rc)
		_ = rc.Close()
		if err != nil {
			t.Fatal(err)
		}
		if f.Name == name {
			b, found = []byte(content), true
		}
		files = append(files, f.Name, string(b))
	}
	if !found {
		files = append(files, name, content)
	}
	return zipOf(t, files...)
}

// dropEntry returns a copy of the zip without one entry.
func dropEntry(t testing.TB, data []byte, name string) []byte {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	var files []string
	for _, f := range zr.File {
		if f.Name == name {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(rc)
		_ = rc.Close()
		files = append(files, f.Name, string(b))
	}
	return zipOf(t, files...)
}

// Sniffing a zip runs on the caller's run: an abort stops it.
func TestSniffingAZipStopsWhenAborted(t *testing.T) {
	data := docxPackage(t, wp("", "x"))
	r := &run{lim: defaultLimits()}
	r.abort.Store(true)
	defer func() {
		if p := recover(); p != errAbort {
			t.Fatalf("recovered %v", p)
		}
	}()
	r.sniff("/a.docx", data)
	t.Fatal("sniffing went on after the abort")
}
