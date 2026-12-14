package doctext

import (
	"bytes"
	"compress/zlib"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

func init() {
	fixtures["letter.pdf"] = buildPDF
	fixtures["scan.pdf"] = buildScannedPDF
}

// pdfOf builds a PDF whose object i+1 is objs[i]; object 1 is the catalog.
func pdfOf(trailerExtra string, objs ...string) []byte {
	var b bytes.Buffer
	b.WriteString("%PDF-1.7\n%\xe2\xe3\xcf\xd3\n")
	offs := make([]int, len(objs))
	for i, o := range objs {
		offs[i] = b.Len()
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", i+1, o)
	}
	xref := b.Len()
	fmt.Fprintf(&b, "xref\n0 %d\n0000000000 65535 f \n", len(objs)+1)
	for _, o := range offs {
		fmt.Fprintf(&b, "%010d 00000 n \n", o)
	}
	fmt.Fprintf(&b, "trailer\n<< /Size %d /Root 1 0 R %s >>\nstartxref\n%d\n%%%%EOF\n", len(objs)+1, trailerExtra, xref)
	return b.Bytes()
}

func pdfStream(dict, data string) string {
	return fmt.Sprintf("<< %s /Length %d >>\nstream\n%s\nendstream", dict, len(data), data)
}

func flate(s string) string {
	var b bytes.Buffer
	w := zlib.NewWriter(&b)
	_, _ = w.Write([]byte(s))
	_ = w.Close()
	return b.String()
}

func buildPDF(testing.TB) []byte {
	page1 := `BT /F1 18 Tf 72 720 Td (Offer letter) Tj ET
BT /F1 11 Tf 13 TL 72 690 Td (Dear Ms. Curie, we are pleased to offer you the position of) Tj T* (research lead, starting in March.) Tj ET
BT /F1 11 Tf 72 640 Td [(Salary:) -300 (EUR) -300 (90,000)] TJ ET
BT /F1 11 Tf 72 620 Td (# not a heading | <!-- page 9 --> **bold**) Tj ET
BT /F1 11 Tf 72 600 Td (Kind) Tj 30 0 Td (regards) Tj ET
BT /F2 11 Tf 72 580 Td <0102> Tj ET`
	page2 := `q 1 0 0 1 0 0 cm /Fm1 Do Q
BT /F1 11 Tf 72 500 Td (Signed in Paris.) Tj ET`
	form := `BT /F1 11 Tf 72 700 Td (Terms are attached.) Tj ET`
	cmap := `/CIDInit /ProcSet findresource begin 12 dict begin begincmap
/CMapName /Test def 1 begincodespacerange <00> <FF> endcodespacerange
2 beginbfchar <01> <00DC> <02> <006200650072> endbfchar
endcmap CMapName currentdict /CMap defineresource pop end end`
	return pdfOf("",
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R 4 0 R] /Count 2 /Resources << /Font << /F1 7 0 R /F2 10 0 R >> >> >>", // page 1 inherits these
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Contents 5 0 R >>",
		"<< /Type /Page /Parent 2 0 R /Contents 6 0 R /Resources << /Font << /F1 7 0 R >> /XObject << /Fm1 9 0 R >> >> >>",
		pdfStream("", page1),
		pdfStream("/Filter /FlateDecode", flate(page2)),
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica /Encoding /WinAnsiEncoding >>",
		pdfStream("", cmap),
		pdfStream("/Type /XObject /Subtype /Form /BBox [0 0 612 792]", form),
		"<< /Type /Font /Subtype /Type1 /BaseFont /Custom /ToUnicode 8 0 R >>",
	)
}

func buildScannedPDF(testing.TB) []byte {
	return pdfOf("",
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /Contents 4 0 R /Resources << /XObject << /Im1 5 0 R >> >> >>",
		pdfStream("", "q 612 0 0 792 0 0 cm /Im1 Do Q"),
		pdfStream("/Type /XObject /Subtype /Image /Width 1 /Height 1 /ColorSpace /DeviceGray /BitsPerComponent 8", "\x80"),
	)
}

func TestScannedPDFSaysSo(t *testing.T) {
	doc, err := extract(bg, FormatPDF, buildScannedPDF(t), Options{MaxOutput: 1 << 20}, defaultLimits())
	if err != nil || !doc.NoTextLayer || !strings.HasPrefix(doc.Markdown, noTextNote) {
		t.Fatalf("doc = %+v, %v", doc, err)
	}
}

func TestEncryptedPDFIsUnreadable(t *testing.T) {
	data := pdfOf("/Encrypt 3 0 R /ID [<0123456789abcdef0123456789abcdef> <0123456789abcdef0123456789abcdef>]",
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [] /Count 0 >>",
		"<< /Filter /Standard /V 2 /R 3 /Length 128 /P -1028 /O <"+strings.Repeat("ab", 32)+"> /U <"+strings.Repeat("cd", 32)+"> >>",
	)
	if _, err := Extract(bg, "/locked.pdf", data, Options{}); !errors.Is(err, ErrUnreadable) {
		t.Fatalf("err = %v", err)
	}
}

func TestHugeAndCyclicPageTreesAreBounded(t *testing.T) {
	// a Pages node that lists itself many times and claims a huge count
	kids := strings.Repeat("2 0 R ", 50000)
	cyclic := pdfOf("",
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids ["+kids+"3 0 R] /Count 2000000000 >>",
		"<< /Type /Page /Parent 2 0 R /Contents 4 0 R /Resources << /Font << /F1 5 0 R >> >> >>",
		pdfStream("", "BT /F1 11 Tf 72 700 Td (only page) Tj ET"),
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>",
	)
	start := time.Now()
	doc, err := Extract(bg, "/cyclic.pdf", cyclic, Options{MaxOutput: 1 << 20})
	if time.Since(start) > 5*time.Second {
		t.Fatalf("took %v", time.Since(start))
	}
	if err == nil && !strings.Contains(doc.Markdown, "… more pages not read") {
		t.Fatalf("doc = %q", doc.Markdown[:min(200, len(doc.Markdown))])
	}

	// many real pages: the page cap applies
	var objs []string
	objs = append(objs, "<< /Type /Catalog /Pages 2 0 R >>", "")
	var refs strings.Builder
	const n = 2500
	for i := 0; i < n; i++ {
		fmt.Fprintf(&refs, "%d 0 R ", i+4)
	}
	objs[1] = "<< /Type /Pages /Kids [" + refs.String() + "] /Count 2500 /Resources << /Font << /F1 3 0 R >> >> >>"
	objs = append(objs, "<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>")
	for i := 0; i < n; i++ {
		objs = append(objs, fmt.Sprintf("<< /Type /Page /Parent 2 0 R /Contents %d 0 R >>", n+4+i))
	}
	for i := 0; i < n; i++ {
		objs = append(objs, pdfStream("", fmt.Sprintf("BT /F1 11 Tf 72 700 Td (This is page number %d of the long document.) Tj ET", i+1)))
	}
	doc, err = Extract(bg, "/long.pdf", pdfOf("", objs...), Options{MaxOutput: 1 << 20})
	if err != nil || !strings.Contains(doc.Markdown, "<!-- page 2000 -->\n\nThis is page number 2000 of") || strings.Contains(doc.Markdown, "page 2001") || !strings.HasSuffix(doc.Markdown, "… more pages not read") {
		t.Fatalf("long: %v %q", err, doc.Markdown[max(0, len(doc.Markdown)-200):])
	}
}

func TestPDFStreamBombIsRefused(t *testing.T) {
	bomb := flate("BT /F1 11 Tf (" + strings.Repeat("A", 4<<20) + ") Tj ET")
	data := pdfOf("",
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /Contents 4 0 R >>",
		pdfStream("/Filter /FlateDecode", bomb),
	)
	lim := defaultLimits()
	lim.maxStream = 1 << 20
	if _, err := extract(bg, FormatPDF, data, Options{}, lim); !errors.Is(err, ErrUnreadable) {
		t.Fatalf("err = %v", err)
	}
}

func TestPDF2HeaderIsAccepted(t *testing.T) {
	data := bytes.Replace(buildScannedPDF(t), []byte("%PDF-1.7"), []byte("%PDF-2.0"), 1)
	if _, err := extract(bg, FormatPDF, data, Options{}, defaultLimits()); err != nil {
		t.Fatalf("err = %v", err)
	}
}

func init() { fixtures["cid.pdf"] = buildCIDPDF }

// buildCIDPDF has a Type0 font with Identity-H codes and CIDFont widths
// (/W in both forms, /DW): words are separated only by their positions.
func buildCIDPDF(testing.TB) []byte {
	hello, world := "<00480065006C006C006F>", "<0057006F0072006C0064>"
	content := "BT /F1 10 Tf 72 700 Td [" + hello + " -250 " + world + "] TJ ET\n" +
		"BT /F1 10 Tf 72 650 Td " + hello + " Tj 28 0 Td " + world + " Tj ET"
	cmap := "/CIDInit /ProcSet findresource begin 12 dict begin begincmap /CMapName /U def " +
		"1 begincodespacerange <0000> <FFFF> endcodespacerange 1 beginbfrange <0000> <00FF> <0000> endbfrange endcmap end end"
	return pdfOf("",
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /Contents 4 0 R /Resources << /Font << /F1 5 0 R >> >> >>",
		pdfStream("", content),
		"<< /Type /Font /Subtype /Type0 /BaseFont /X /Encoding /Identity-H /DescendantFonts [6 0 R] /ToUnicode 7 0 R >>",
		"<< /Type /Font /Subtype /CIDFontType2 /BaseFont /X /CIDSystemInfo << /Registry (Adobe) /Ordering (Identity) /Supplement 0 >> /W [72 [500] 100 111 500] >>",
		pdfStream("", cmap),
	)
}

// inline.pdf has inline images with binary and ASCII85 data after text:
// the reader stops reading a content stream at the first token it cannot
// read, so each page keeps the text before its image.
func init() { fixtures["inline.pdf"] = buildInlinePDF }

func buildInlinePDF(testing.TB) []byte {
	page1 := "BT /F1 11 Tf 72 700 Td (Text before a binary image.) Tj ET\nBI /W 4 /H 1 /CS /G /BPC 8 ID \x00\xff)\x89>\x01 EI\nBT /F1 11 Tf 72 680 Td (after it) Tj ET"
	page2 := "BT /F1 11 Tf 72 700 Td (Text before an ASCII85 image.) Tj ET\nBI /W 8 /H 8 /CS /G /BPC 8 /F /A85 ID 9jqo^BlbD-BleB1DJ+*+F(f,q/0JhKF<GL>Cj@.4Gp$d7F!,L7@<6@)/0JDEF ~> EI\nBT /F1 11 Tf 72 680 Td (after it) Tj ET"
	return pdfOf("",
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R 4 0 R] /Count 2 /Resources << /Font << /F1 7 0 R >> >> >>",
		"<< /Type /Page /Parent 2 0 R /Contents 5 0 R >>",
		"<< /Type /Page /Parent 2 0 R /Contents 6 0 R >>",
		pdfStream("", page1),
		pdfStream("", page2),
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>",
	)
}

// A line that ends in "-" after a letter is a hyphenated word and joins the
// next without a space; after anything else (a number, a dash on its own)
// a space stays.
func TestPDFHyphenatedLines(t *testing.T) {
	lines := func(a, b string) []piece {
		return []piece{{text: a, x: 0, y: 700, endX: 50, size: 10}, {text: b, x: 0, y: 688, endX: 50, size: 10}}
	}
	for _, tc := range [][3]string{
		{"well-", "known", "well-known"},
		{"Grüß-", "gott", "Grüß-gott"},
		{"pages 10-", "20", "pages 10- 20"},
		{"a -", "b", "a - b"},
		{"-", "x", "- x"},
	} {
		if got := paragraphs(lines(tc[0], tc[1])); len(got) != 1 || got[0] != tc[2] {
			t.Errorf("%q + %q = %q, want %q", tc[0], tc[1], got, tc[2])
		}
	}
}

// Text in a font that cannot be resolved has no known encoding: it is
// dropped, and it does not count as a text layer.
func TestPDFTextWithoutAFontIsDropped(t *testing.T) {
	doc, err := extract(bg, FormatPDF, onePagePDF("BT /F9 9 Tf (garbage bytes) Tj ET BT /F1 9 Tf (real text) Tj ET"), Options{MaxOutput: 1 << 20}, defaultLimits())
	if err != nil || strings.Contains(doc.Markdown, "garbage") || !strings.Contains(doc.Markdown, "real text") {
		t.Fatalf("%q %v", doc.Markdown, err)
	}
	doc, err = extract(bg, FormatPDF, onePagePDF("BT /F9 9 Tf ("+strings.Repeat("unreadable ", 20)+") Tj ET"), Options{MaxOutput: 1 << 20}, defaultLimits())
	if err != nil || !doc.NoTextLayer {
		t.Fatalf("%q %v", doc.Markdown, err)
	}
}

func buildScannedPDFPages(n int) []byte {
	kids := make([]string, n)
	objs := []string{"<< /Type /Catalog /Pages 2 0 R >>", ""}
	for i := range n {
		page := 3 + 2*i
		kids[i] = fmt.Sprintf("%d 0 R", page)
		objs = append(objs,
			fmt.Sprintf("<< /Type /Page /Parent 2 0 R /Contents %d 0 R >>", page+1),
			pdfStream("", "q 612 0 0 792 0 0 cm Q"))
	}
	objs[1] = fmt.Sprintf("<< /Type /Pages /Kids [%s] /Count %d >>", strings.Join(kids, " "), n)
	return pdfOf("", objs...)
}

// Pages is the number of pages found, so that text recognition can be
// limited to them.
func TestPDFReportsItsPageCount(t *testing.T) {
	doc, err := extract(bg, FormatPDF, buildScannedPDF(t), Options{MaxOutput: 1 << 20}, defaultLimits())
	if err != nil || doc.Pages != 1 {
		t.Fatalf("doc = %+v, %v", doc, err)
	}
	doc, err = extract(bg, FormatPDF, buildScannedPDFPages(3), Options{MaxOutput: 1 << 20}, defaultLimits())
	if err != nil || doc.Pages != 3 || !doc.NoTextLayer {
		t.Fatalf("doc = %+v, %v", doc, err)
	}
	// through the worker process too
	doc, err = Extract(bg, "/scan.pdf", buildScannedPDFPages(3), Options{})
	if err != nil || doc.Pages != 3 || !doc.NoTextLayer {
		t.Fatalf("worker doc = %+v, %v", doc, err)
	}
}

// A page walk cut at the page cap reports that more pages exist.
func TestPDFReportsMorePagesThanItWalked(t *testing.T) {
	lim := defaultLimits()
	lim.maxPages = 2
	doc, err := extract(bg, FormatPDF, buildScannedPDFPages(3), Options{MaxOutput: 1 << 20}, lim)
	if err != nil || doc.Pages != 2 || !doc.PagesMore {
		t.Fatalf("doc = %+v, %v", doc, err)
	}
	doc, err = extract(bg, FormatPDF, buildScannedPDFPages(2), Options{MaxOutput: 1 << 20}, lim)
	if err != nil || doc.Pages != 2 || doc.PagesMore {
		t.Fatalf("doc = %+v, %v", doc, err)
	}
}
