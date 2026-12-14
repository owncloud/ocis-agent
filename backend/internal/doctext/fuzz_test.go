package doctext

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// fuzzOpt keeps one input short: a hang shows up as ErrTimeout, not as a
// stuck fuzzer.
var fuzzOpt = Options{MaxOutput: 64 << 10, Timeout: 2 * time.Second}

// checkOutcome is what every entry point guarantees for any input: one of
// the fixed errors, or valid UTF-8 within the output cap. Fuzz inputs are
// small, so a timeout means a pathological slowdown and fails too.
func checkOutcome(t *testing.T, doc Doc, err error) {
	t.Helper()
	if err != nil {
		if !errors.Is(err, ErrUnreadable) && !errors.Is(err, ErrNotDocument) {
			t.Fatalf("unexpected error %v", err)
		}
		return
	}
	if len(doc.Markdown) > fuzzOpt.MaxOutput || !utf8.ValidString(doc.Markdown) {
		t.Fatalf("output of %d bytes, valid UTF-8 %t", len(doc.Markdown), utf8.ValidString(doc.Markdown))
	}
}

func seedFiles(f *testing.F) {
	files, _ := filepath.Glob(filepath.Join("testdata", "*"))
	for _, p := range files {
		if strings.HasSuffix(p, ".md") {
			continue
		}
		if b, err := os.ReadFile(p); err == nil {
			f.Add(filepath.Base(p), b)
		}
	}
}

// FuzzExtract feeds whole files (any format, any name) to the extraction
// the worker runs (sniffing included).
func FuzzExtract(f *testing.F) {
	seedFiles(f)
	f.Add("/a.docx", []byte("PK\x03\x04"))
	f.Fuzz(func(t *testing.T, name string, data []byte) {
		doc, err := extractLocal(bg, name, data, fuzzOpt)
		checkOutcome(t, doc, err)
	})
}

// FuzzPDF feeds raw bytes to the PDF converter.
func FuzzPDF(f *testing.F) {
	for _, b := range []func(testing.TB) []byte{buildPDF, buildScannedPDF} {
		f.Add(b(f))
	}
	f.Add([]byte("%PDF-1.7\n%%EOF\n"))
	for _, layers := range []int{1, 2} {
		for _, hostile := range []bool{false, true} {
			f.Add(objStmPDF(1, layers, hostile, hostile))
		}
	}
	f.Add(rc4PDF("BT /F1 9 Tf (x) Tj ET"))
	for _, dict := range []string{"/Type 9 0 R /Filter /FlateDecode", "/Filter [/ASCII85Decode /FlateDecode]", "/Filter [/FlateDecode /ASCII85Decode /FlateDecode]"} {
		f.Add(onePagePDF("BT /F1 9 Tf (x) Tj ET", "<< >>", pdfStream(dict, string(a85([]byte(flate("8 0 (x)")))))))
	}
	f.Add([]byte("%PDF-1.7\n1 0 obj\n<< /Type /ObjStm /N 1 /First 4 /S (endobj 2 0 obj) /Filter /FlateDecode >>\nstream\n" + flate("1 0 1") + "\nendstream\nendobj\n"))
	f.Add([]byte("%PDF-1.7\n1 0 obj\n<< /Type /ObjStm /N 1 /First 4 /Pad (" + strings.Repeat("a", 70<<10) + " 2 0 obj) /Filter /FlateDecode >>\nstream\n" + flate("1 0 1") + "\nendstream\nendobj\n"))
	dict, pages := objStmBody()
	f.Add(containerPDF(dict, pages, false))
	f.Add(containerPDF(dict+"/Extends 3 0 R ", pages, true))
	f.Fuzz(func(t *testing.T, data []byte) {
		doc, err := extract(bg, FormatPDF, data, fuzzOpt, defaultLimits())
		checkOutcome(t, doc, err)
	})
}

// FuzzPDFContent feeds a page content stream to the PDF interpreter.
func FuzzPDFContent(f *testing.F) {
	f.Add("BT /F1 11 Tf 72 700 Td (hello) Tj T* [(a) -300 (b)] TJ ET")
	f.Add("q 1 0 0 1 0 0 cm /Fm1 Do Q BT /F2 9 Tf <0102> Tj ET")
	f.Fuzz(func(t *testing.T, content string) {
		data := pdfOf("",
			"<< /Type /Catalog /Pages 2 0 R >>",
			"<< /Type /Pages /Kids [3 0 R] /Count 1 /Resources << /Font << /F1 5 0 R /F2 6 0 R >> /XObject << /Fm1 8 0 R >> >> >>",
			"<< /Type /Page /Parent 2 0 R /Contents 4 0 R >>",
			pdfStream("", content),
			"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica /Encoding /WinAnsiEncoding >>",
			"<< /Type /Font /Subtype /Type0 /BaseFont /X /Encoding /Identity-H /ToUnicode 7 0 R >>",
			pdfStream("", "1 begincodespacerange <0000> <FFFF> endcodespacerange 1 beginbfrange <0001> <0002> <0041> endbfrange"),
			pdfStream("/Type /XObject /Subtype /Form", content),
		)
		doc, err := extract(bg, FormatPDF, data, fuzzOpt, defaultLimits())
		checkOutcome(t, doc, err)
	})
}

// fuzzPart fuzzes the main XML part of a format inside a valid package.
func fuzzPart(f *testing.F, format Format, seed string, pack func(testing.TB, string) []byte) {
	f.Add(seed)
	f.Add("<a>" + strings.Repeat("<b>", 50) + "</a>")
	f.Fuzz(func(t *testing.T, part string) {
		doc, err := extract(bg, format, pack(t, part), fuzzOpt, defaultLimits())
		checkOutcome(t, doc, err)
	})
}

func FuzzDOCX(f *testing.F) {
	fuzzPart(f, FormatDOCX, `<w:document `+nsW+`><w:body>`+wp("Heading1", "T")+wli("2", "1", "x")+`<w:tbl><w:tr>`+wtc("a")+`</w:tr></w:tbl></w:body></w:document>`, func(t testing.TB, part string) []byte {
		return replaceEntry(t, docxPackage(t, ""), "word/document.xml", part)
	})
}

func FuzzXLSX(f *testing.F) {
	fuzzPart(f, FormatXLSX, `<worksheet `+nsS+`><sheetData><row r="1"><c r="B1" t="s"><v>0</v></c><c r="C1" s="1"><v>4</v></c></row></sheetData></worksheet>`, func(t testing.TB, part string) []byte {
		return replaceEntry(t, xlsxPackage(t, []string{"<t>s</t>"}, "S", ""), "xl/worksheets/sheet1.xml", part)
	})
}

func FuzzPPTX(f *testing.F) {
	fuzzPart(f, FormatPPTX, `<p:sld `+nsP+`><p:cSld><p:spTree>`+psp(`type="title"`, ap(0, ar("T")))+psp("", ap(1, ar("b")))+`</p:spTree></p:cSld></p:sld>`, func(t testing.TB, part string) []byte {
		return replaceEntry(t, pptxPackage(t, []string{""}, []string{ap(0, ar("n"))}), "ppt/slides/slide1.xml", part)
	})
}

func FuzzODT(f *testing.F) {
	fuzzPart(f, FormatODT, `<text:h text:outline-level="2">H</text:h><text:list><text:list-item><text:p>a</text:p></text:list-item></text:list>`, func(t testing.TB, part string) []byte {
		return odfPackage(t, "text", "", part)
	})
}

func FuzzODS(f *testing.F) {
	fuzzPart(f, FormatODS, `<table:table table:name="S"><table:table-row table:number-rows-repeated="3"><table:table-cell table:number-columns-repeated="2"><text:p>x</text:p></table:table-cell></table:table-row></table:table>`, func(t testing.TB, part string) []byte {
		return odfPackage(t, "spreadsheet", "", part)
	})
}

func FuzzODP(f *testing.F) {
	fuzzPart(f, FormatODP, `<draw:page><draw:frame presentation:class="title"><draw:text-box><text:p>T</text:p></draw:text-box></draw:frame></draw:page>`, func(t testing.TB, part string) []byte {
		return odfPackage(t, "presentation", "", part)
	})
}

// FuzzMarkdownEscaping checks that escaped text cannot open a block or
// split a table cell.
func FuzzMarkdownEscaping(f *testing.F) {
	for _, s := range []string{"# x", "- x", "1. x", "a|b", "```", "> q", "  * x\n+ y", "<b>", "x\r\ny"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if !utf8.ValidString(s) {
			return
		}
		for _, line := range strings.Split(mdText(s), "\n") {
			if line == "" {
				continue
			}
			if strings.ContainsAny(line[:1], " \t#=-+>*_`|") {
				t.Fatalf("line %q starts a block", line)
			}
			if i := strings.IndexFunc(line, func(r rune) bool { return r < '0' || r > '9' }); i > 0 && (line[i] == '.' || line[i] == ')') {
				t.Fatalf("line %q starts a list", line)
			}
		}
		c := mdCell(s)
		if strings.Contains(c, "\n") || strings.Contains(strings.ReplaceAll(c, `\|`, ""), "|") {
			t.Fatalf("cell %q", c)
		}
	})
}
