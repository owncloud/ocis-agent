package doctext

import (
	"bytes"
	"crypto/md5"
	"crypto/rc4"
	"encoding/binary"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/ledongthuc/pdf"
)

// Inputs of a few KB that used to cost seconds or gigabytes.

func TestManySpansAreLinear(t *testing.T) {
	body := `<text:p>` + strings.Repeat(`<text:s text:c="100"/>a`, 60000) + `</text:p>`
	start := time.Now()
	_, err := extract(bg, FormatODT, odfPackage(t, "text", "", body), Options{MaxOutput: 64 << 10, Timeout: 5 * time.Second}, defaultLimits())
	if err != nil || time.Since(start) > 3*time.Second {
		t.Fatalf("err = %v after %v", err, time.Since(start))
	}
}

func TestHugeCellsAreCut(t *testing.T) {
	var rows strings.Builder
	for r := 1; r <= 4; r++ {
		fmt.Fprintf(&rows, `<row r="%d">`, r)
		for c := 0; c < 50; c++ {
			rows.WriteString(`<c t="s"><v>0</v></c>`)
		}
		rows.WriteString(`</row>`)
	}
	data := xlsxPackage(t, []string{"<t>" + strings.Repeat("|", 2<<20) + "</t>"}, "S", rows.String())
	doc, err := extract(bg, FormatXLSX, data, Options{MaxOutput: 1 << 20}, defaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(doc.Markdown, strings.Repeat(`\|`, 100)+"…") || strings.Contains(doc.Markdown, strings.Repeat(`\|`, maxCellBytes+1)) {
		t.Fatalf("cells must be cut at %d bytes", maxCellBytes)
	}
	if got := mdCell(strings.Repeat("é", maxCellBytes)); len(got) > 2*maxCellBytes+len("…") {
		t.Fatalf("cell = %d bytes", len(got))
	}
}

func onePagePDF(content string, extra ...string) []byte {
	objs := append([]string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 /Resources << /Font << /F1 5 0 R >> /XObject << /X 6 0 R >> >> >>",
		"<< /Type /Page /Parent 2 0 R /Contents 4 0 R >>",
		pdfStream("/Filter /FlateDecode", flate(content)),
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>",
	}, extra...)
	return pdfOf("", objs...)
}

func TestPDFOperandRunsAreCapped(t *testing.T) {
	lim := defaultLimits()
	lim.maxOperands = 1000
	if _, err := extract(bg, FormatPDF, onePagePDF(strings.Repeat("1 ", 5000)), Options{}, lim); !errors.Is(err, ErrUnreadable) {
		t.Fatalf("err = %v", err)
	}
	// operators reset the run; strings are one operand each
	ok := "BT /F1 9 Tf " + strings.Repeat("(a\\) b) Tj [(x) -20 (y)] TJ ", 2000) + "ET BI /W 1 /H 1 ID \x00\x01 1 1 1 EI"
	if _, err := extract(bg, FormatPDF, onePagePDF(ok), Options{}, lim); err != nil {
		t.Fatalf("a normal stream: err = %v", err)
	}
	// as the reader does, inline image data is read as tokens (operands),
	// and a name defined in a dictionary opened with begin is pushed
	// without an operator
	for name, content := range map[string]string{
		"inline image": "BI /W 1 /H 1 ID " + strings.Repeat("1 ", 5000) + "EI",
		"defined name": "<< >> begin /k 1 def " + strings.Repeat("k ", 5000) + "end",
		"definitions":  "<< >> begin " + defs(5000) + "end",
	} {
		if _, err := extract(bg, FormatPDF, onePagePDF(content), Options{}, lim); !errors.Is(err, ErrUnreadable) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

// The reader reads an array of content parts as one stream with nothing
// between them, so the runs are measured on the joined bytes: a comment
// that one part leaves open swallows the next part's first line, and a
// part that defines names defines them for the next.
func TestPDFContentPartsAreMeasuredJoined(t *testing.T) {
	lim := defaultLimits()
	lim.maxOperands = 1000
	parts := func(a, b string) []byte {
		return pdfOf("",
			"<< /Type /Catalog /Pages 2 0 R >>",
			"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
			"<< /Type /Page /Parent 2 0 R /Contents [4 0 R 5 0 R] >>",
			pdfStream("", a),
			pdfStream("", b),
		)
	}
	ones := strings.Repeat("1 ", 600)
	for name, data := range map[string][]byte{
		"split comment": parts(ones+"%", "Q\n"+ones),
		"definitions":   parts("<< >> begin /k 1 def\n", strings.Repeat("k ", 5000)),
	} {
		if _, err := extract(bg, FormatPDF, data, Options{}, lim); !errors.Is(err, ErrUnreadable) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	if _, err := extract(bg, FormatPDF, parts(ones+"q 1 0 0 1 0 0 cm\n", "Q\n"+ones+"Q"), Options{}, lim); err != nil {
		t.Errorf("normal parts: %v", err)
	}
}

// Where the reader would hit a parse error the scan fails rather than
// guess how the reader recovers.
func TestPDFMalformedContentFails(t *testing.T) {
	lim := defaultLimits()
	lim.maxOperands = 1000
	ones := strings.Repeat("1 ", 600)
	for name, content := range map[string]string{
		"keyword in array": ones + "[ Q " + ones,
		"keyword in dict":  ones + "<< /A Q " + ones,
		"bad hex":          "[<zz " + ones,
		"odd hex":          "[<abc> " + ones,
		"bad escape":       `[(\q ` + ones,
		"octal over 255":   `[(\777 ` + ones,
		"stray bracket":    "[ >> " + ones,
		"deep nesting":     strings.Repeat("[", 101),
		"encoded name":     "<< >> begin /T#6A 0 def " + strings.Repeat("Tj ", 5000),
	} {
		if _, err := extract(bg, FormatPDF, onePagePDF(content), Options{}, lim); !errors.Is(err, ErrUnreadable) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	for name, content := range map[string]string{
		"escapes":      `BT /F1 9 Tf (a\n\r\t\b\f\(\)\\\101\7 \` + "\n" + `b) Tj ET`,
		"hex":          "BT /F1 9 Tf <48 65 6C6c6F> Tj <> Tj ET",
		"name escapes": "/Name#20x gs",
		"nested":       "[ << /A [ 1 2.5 -3 +.5 null true ] >> ] Q",
		// at the top level a lexer error ends the reader's reading of the
		// stream: what follows is never read, so it is not counted
		"bad name escape": ones + "/A#zz " + ones + ones,
		"stray paren":     ones + ") " + ones + ones,
		"huge integer":    ones + "99999999999999999999 " + ones + ones,
		"lone dot":        ones + ". " + ones + ones,
		"bad hex":         ones + "<zz " + ones + ones,
		"bad escape":      ones + `(\q ` + ones + ones,
		"stray closer":    "] >> Q",
		"braces":          "{ } Q",
	} {
		if _, err := extract(bg, FormatPDF, onePagePDF(content), Options{}, lim); err != nil {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

// defs defines n distinct names, each followed by an operator.
func defs(n int) string {
	var b strings.Builder
	for i := range n {
		fmt.Fprintf(&b, "/k%d 1 def x ", i)
	}
	return b.String()
}

func TestPDFFormsCountEveryTimeTheyAreDrawn(t *testing.T) {
	form := pdfStream("/Type /XObject /Subtype /Form", "BT /F1 9 Tf ("+strings.Repeat("A", 100<<10)+") Tj ET")
	lim := defaultLimits()
	lim.maxStreams = 1 << 20
	if _, err := extract(bg, FormatPDF, onePagePDF(strings.Repeat("/X Do ", 1000), form), Options{}, lim); !errors.Is(err, ErrUnreadable) {
		t.Fatalf("err = %v", err)
	}
}

func TestPDFBombsAnywhereInTheFileAreRefused(t *testing.T) {
	// an object stream or any other stream: every stream of the file is
	// inflated once, under the caps, before the reader sees it
	bomb := pdfStream("/Type /ObjStm /N 1 /First 4 /Filter /FlateDecode", flate("1 0 ("+strings.Repeat("A", 4<<20)+")"))
	lim := defaultLimits()
	lim.maxStream = 1 << 20
	if _, err := extract(bg, FormatPDF, onePagePDF("BT /F1 9 Tf (x) Tj ET", "<< >>", bomb), Options{}, lim); !errors.Is(err, ErrUnreadable) {
		t.Fatalf("err = %v", err)
	}
}

func TestPDFDecodeWorkIsCapped(t *testing.T) {
	var cmap strings.Builder
	cmap.WriteString("1 begincodespacerange <00> <FF> endcodespacerange\n")
	for b := 0; b < 20; b++ {
		cmap.WriteString("100 beginbfchar\n")
		for i := 0; i < 100; i++ {
			cmap.WriteString("<01> <0041>\n")
		}
		cmap.WriteString("endbfchar\n")
	}
	data := pdfOf("",
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 /Resources << /Font << /F1 5 0 R >> >> >>",
		"<< /Type /Page /Parent 2 0 R /Contents 4 0 R >>",
		pdfStream("", "BT /F1 9 Tf ("+strings.Repeat("\x01", 100<<10)+") Tj ET"),
		"<< /Type /Font /Subtype /Type1 /BaseFont /X /ToUnicode 6 0 R >>",
		pdfStream("", cmap.String()),
	)
	lim := defaultLimits()
	lim.maxDecodeWork = 1 << 20
	if _, err := extract(bg, FormatPDF, data, Options{}, lim); !errors.Is(err, ErrUnreadable) {
		t.Fatalf("err = %v", err)
	}
	if _, err := extract(bg, FormatPDF, data, Options{}, defaultLimits()); err != nil {
		t.Fatalf("within the default work: err = %v", err)
	}
}

// rc4PDF builds a PDF encrypted (RC4, 40 bit) with an empty user password,
// which the reader can open.
func rc4PDF(content string) []byte {
	pad := []byte("\x28\xbf\x4e\x5e\x4e\x75\x8a\x41\x64\x00\x4e\x56\xff\xfa\x01\x08\x2e\x2e\x00\xb6\xd0\x68\x3e\x80\x2f\x0c\xa9\xfe\x64\x53\x69\x7a")
	o := make([]byte, 32)
	for i := range o {
		o[i] = byte(i)
	}
	id := []byte("0123456789abcdef")
	p := int32(-4)
	h := md5.New()
	h.Write(pad)
	h.Write(o)
	_ = binary.Write(h, binary.LittleEndian, p)
	h.Write(id)
	key := h.Sum(nil)[:5]
	enc := func(b []byte, obj int) []byte {
		k := md5.Sum(append(append([]byte{}, key...), byte(obj), byte(obj>>8), byte(obj>>16), 0, 0))
		c, _ := rc4.NewCipher(k[:10])
		out := make([]byte, len(b))
		c.XORKeyStream(out, b)
		return out
	}
	u := enc0(key, pad)
	hex := func(b []byte) string { return fmt.Sprintf("<%x>", b) }
	return pdfOf(fmt.Sprintf("/Encrypt 6 0 R /ID [%s %s]", hex(id), hex(id)),
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 /Resources << /Font << /F1 5 0 R >> >> >>",
		"<< /Type /Page /Parent 2 0 R /Contents 4 0 R >>",
		pdfStream("", string(enc([]byte(content), 4))),
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>",
		fmt.Sprintf("<< /Filter /Standard /V 1 /R 2 /O %s /U %s /P %d >>", hex(o), hex(u), p),
	)
}

func enc0(key, b []byte) []byte {
	c, _ := rc4.NewCipher(key)
	out := make([]byte, len(b))
	c.XORKeyStream(out, b)
	return out
}

func TestEncryptedPDFWithoutPasswordIsRefusedToo(t *testing.T) {
	// the reader opens it (empty user password), but its streams cannot be
	// measured before decryption: refused like any encrypted document
	data := rc4PDF("BT /F1 9 Tf (secret text) Tj ET")
	rd, err := pdf.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatalf("the fixture must open with the empty password: %v", err)
	}
	if text, err := rd.Page(1).GetPlainText(nil); err != nil || !strings.Contains(text, "secret text") {
		t.Fatalf("the fixture must decrypt: %q %v", text, err)
	}
	if _, err := extract(bg, FormatPDF, data, Options{}, defaultLimits()); !errors.Is(err, ErrUnreadable) {
		t.Fatalf("err = %v", err)
	}
}

func TestPDFStaticChecks(t *testing.T) {
	small := func(dict, content string) []byte {
		return onePagePDF("BT /F1 9 Tf (x) Tj ET", "<< >>", pdfStream(dict, content))
	}
	for name, data := range map[string][]byte{
		"extends":        small("/Type /ObjStm /N 1 /First 4 /Extends 7 0 R /Filter /FlateDecode", flate("1 0 1")),
		"escaped names":  small("/Type /Obj#53tm /N 1 /First 4 /Ext#65nds 7 0 R /Filter /FlateDecode", flate("1 0 1")),
		"nested stream":  small("/Type /ObjStm /N 1 /First 4 /Filter /FlateDecode", flate("1 0 << /Length 1 >>\nstream\nx\nendstream")),
		"two flates":     small("/Filter [/FlateDecode /FlateDecode]", flate(flate("BT ET"))),
		"flate in flate": small("/Filter 9 0 R", flate(flate("BT ET"))),
		"big objstm":     small("/Type /ObjStm /N 1 /First 4 /Filter /FlateDecode", flate("1 0 ("+strings.Repeat("a", 3<<20)+")")),
	} {
		if _, err := extract(bg, FormatPDF, data, Options{}, defaultLimits()); !errors.Is(err, ErrUnreadable) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	ok := onePagePDF("BT /F1 9 Tf (fine) Tj ET", "<< >>", pdfStream("/Type /ObjStm /N 1 /First 4 /Filter /FlateDecode", flate("8 0 (text about a stream)")))
	if doc, err := extract(bg, FormatPDF, ok, Options{}, defaultLimits()); err != nil || !strings.Contains(doc.Markdown, "fine") {
		t.Fatalf("a small object stream: %v", err)
	}
}

// The measure cache key is the stream's file offset, read without printing
// the dictionary (which may be large): two streams with equal headers get
// different keys, and a stream keeps its key.
func TestStreamKeysTellEqualHeadersApart(t *testing.T) {
	pad := "/Pad [" + strings.Repeat("1 ", 20000) + "]"
	data := pdfOf("",
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /Contents [4 0 R 5 0 R] >>",
		pdfStream(pad, "abc"),
		pdfStream(pad, "xyz"),
	)
	rd, err := pdf.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	c := rd.Page(1).V.Key("Contents")
	a, b := streamKey(c.Index(0)), streamKey(c.Index(1))
	if a == b || a != streamKey(c.Index(0)) || !strings.HasPrefix(a, "@") || len(a) > 32 {
		t.Fatalf("keys %q %q", a, b)
	}
	if off := bytes.Index(data, []byte("stream\nabc")) + len("stream\n"); a != fmt.Sprintf("@%d/4/0/3/<nil>", off) {
		t.Fatalf("key %q, data at %d", a, off)
	}
}

// A content stream drawn once counts its decoded size once against
// maxStreams (measuring it and interpreting it are one decode).
func TestAStreamDrawnOnceCountsOnce(t *testing.T) {
	content := "BT /F1 9 Tf (counted once) Tj ET " + strings.Repeat("0 0 m ", 2000)
	lim := defaultLimits()
	lim.maxStreams = int64(len(content)) * 3 / 2
	doc, err := extract(bg, FormatPDF, onePagePDF(content), Options{}, lim)
	if err != nil || !strings.Contains(doc.Markdown, "counted once") {
		t.Fatalf("%q %v", doc.Markdown, err)
	}
}

// A part of /Contents that cannot be decoded is skipped; the others are
// still read.
func TestAnUndecodableContentPartIsSkipped(t *testing.T) {
	data := pdfOf("",
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 /Resources << /Font << /F1 6 0 R >> >> >>",
		"<< /Type /Page /Parent 2 0 R /Contents [4 0 R 5 0 R] >>",
		pdfStream("/Filter /FlateDecode", "not flate data"),
		pdfStream("", "BT /F1 9 Tf (still read) Tj ET"),
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>",
	)
	doc, err := extract(bg, FormatPDF, data, Options{}, defaultLimits())
	if err != nil || !strings.Contains(doc.Markdown, "still read") {
		t.Fatalf("%q %v", doc.Markdown, err)
	}
}

// fontsPDF has one page that uses n fonts, all with the ToUnicode CMap
// cmap (one stream they share).
func fontsPDF(n int, cmap string) []byte {
	var res, content strings.Builder
	objs := []string{"<< /Type /Catalog /Pages 2 0 R >>", "", "<< /Type /Page /Parent 2 0 R /Contents 4 0 R >>", "", pdfStream("/Filter /FlateDecode", flate(cmap))}
	for i := 0; i < n; i++ {
		fmt.Fprintf(&res, "/F%d %d 0 R ", i, 6+i)
		fmt.Fprintf(&content, "BT /F%d 9 Tf (a) Tj ET\n", i)
		objs = append(objs, fmt.Sprintf("<< /Type /Font /Subtype /Type1 /BaseFont /X%d /ToUnicode 5 0 R >>", i))
	}
	objs[1] = "<< /Type /Pages /Kids [3 0 R] /Count 1 /Resources << /Font << " + res.String() + ">> >> >>"
	objs[3] = pdfStream("", content.String())
	return pdfOf("", objs...)
}

// A ToUnicode stream shared by many fonts is decoded for each of them, and
// every decode counts against the decoded total.
func TestPDFSharedToUnicodeCountsEveryDecode(t *testing.T) {
	cmap := "begincmap 1 begincodespacerange <00> <FF> endcodespacerange endcmap" + strings.Repeat(" ", 1<<20)
	if _, err := extract(bg, FormatPDF, fontsPDF(3, cmap), Options{}, defaultLimits()); err != nil {
		t.Fatalf("a few fonts: %v", err)
	}
	if _, err := extract(bg, FormatPDF, fontsPDF(100, cmap), Options{}, defaultLimits()); !errors.Is(err, ErrUnreadable) {
		t.Fatalf("err = %v", err)
	}
}

// The reader's CMap callback leaves the operands of an operator it does
// not know on the stack, so a ToUnicode CMap's operands only go away where
// the callback pops them.
func TestPDFCMapOperandsStayOnTheStack(t *testing.T) {
	lim := defaultLimits()
	lim.maxOperands = 1000
	var good strings.Builder
	good.WriteString("/CIDInit /ProcSet findresource begin 12 dict begin begincmap /CMapName /X def\n1 begincodespacerange <00> <FF> endcodespacerange\n")
	for b := 0; b < 20; b++ {
		good.WriteString("100 beginbfchar\n" + strings.Repeat("<01> <0041>\n", 100) + "endbfchar\n")
	}
	good.WriteString("5 beginbfrange " + strings.Repeat("<00> <01> [<0041> <0042>] ", 5) + "endbfrange\n")
	good.WriteString("endcmap CMapName currentdict /CMap defineresource pop end end\n")
	if _, err := extract(bg, FormatPDF, fontsPDF(1, good.String()), Options{}, lim); err != nil {
		t.Fatalf("a normal CMap: %v", err)
	}
	for name, cmap := range map[string]string{
		"unknown operators": strings.Repeat(strings.Repeat("1 ", 400)+"x ", 3),
		"bad range":         "1 begincodespacerange <00> <FFFF> endcodespacerange " + strings.Repeat("<01> <0041> 1 beginbfchar endbfchar ", 600),
		"short count":       strings.Repeat("<01> <0041> 5 beginbfchar endbfchar ", 600),
	} {
		if _, err := extract(bg, FormatPDF, fontsPDF(1, cmap), Options{}, lim); !errors.Is(err, ErrUnreadable) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

// Content streams have no PostScript dictionaries: dict, begin, end, def,
// currentdict and pop (none is a PDF content operator) fail the file.
func TestPDFContentRefusesPostScriptKeywords(t *testing.T) {
	for _, kw := range []string{"<< >> dict", "<< >> begin", "end", "/k 1 def", "currentdict", "1 pop"} {
		if _, err := extract(bg, FormatPDF, onePagePDF("BT /F1 9 Tf (a) Tj ET "+kw), Options{}, defaultLimits()); !errors.Is(err, ErrUnreadable) {
			t.Errorf("%s: err = %v", kw, err)
		}
	}
}

// A ToUnicode CMap may only have the standard shape: begin on a fresh
// dictionary, def of a literal name to a literal value, literal block
// counts, no definition of an operator; what def stores stays counted.
func TestPDFCMapShapeIsRestricted(t *testing.T) {
	lim := defaultLimits()
	lim.maxOperands = 1000
	arr := "[" + strings.Repeat("1 ", 600) + "]"
	head := "/CIDInit /ProcSet findresource begin 12 dict begin begincmap "
	for name, cmap := range map[string]string{
		"currentdict begin": head + strings.Repeat("currentdict begin /a "+arr+" def end ", 3),
		"def then end":      strings.Repeat("12 dict begin /a "+arr+" def a end ", 3),
		"looked-up key":     head + "/k /x def k 1 def",
		"looked-up value":   head + "/k 1 def /j k def",
		"defined count":     head + "/n 5 def n begincodespacerange <00> <FF> endcodespacerange",
		"operator name":     head + "/endbfchar pop <01> <0041> 1 beginbfchar endbfchar endbfchar " + strings.Repeat("<01> <0041> 1 beginbfchar endbfchar ", 600),
		"defines operator":  head + "/endbfchar 1 def",
		"begin non-dict":    "1 begin",
	} {
		if _, err := extract(bg, FormatPDF, fontsPDF(1, cmap), Options{}, lim); !errors.Is(err, ErrUnreadable) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

// The reader reads the value of a dictionary key with readObject, which
// takes ">>" as a null value: "<< /a >>" does not close. A closer where a
// value belongs, or anything but a name where a key belongs, fails.
func TestPDFDictionaryKeysNeedValues(t *testing.T) {
	lim := defaultLimits()
	lim.maxOperands = 1000
	ones := strings.Repeat("1 ", 600)
	for name, content := range map[string]string{
		"key without value":  strings.Repeat(ones+"<< /a >> Q ", 20) + "(x) Tj",
		"nested":             "<< /x << /a >> >> Tj",
		"then a lexer error": "<< /a >> ) " + strings.Repeat("1 ", 20000),
		"value in key place": "<< 1 2 >> Q",
		"string key":         "<< (a) 1 >> Q",
		"array in dict":      "<< /a ] >> Q",
	} {
		if _, err := extract(bg, FormatPDF, onePagePDF(content), Options{}, lim); !errors.Is(err, ErrUnreadable) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	if _, err := extract(bg, FormatPDF, fontsPDF(1, "<01> <0041> 1 beginbfchar << /a >> endbfchar"), Options{}, lim); !errors.Is(err, ErrUnreadable) {
		t.Errorf("cmap: err = %v", err)
	}
	for name, content := range map[string]string{
		"dict":   "/P << /MCID 0 /A [1 2] /D << /E (x) >> >> BDC EMC",
		"empty":  "<< >> pop",
		"arrays": "[ [ 1 ] << /a 1 >> ] Q",
	} {
		if name == "empty" {
			content = "/P << >> BDC EMC"
		}
		if _, err := extract(bg, FormatPDF, onePagePDF(content), Options{}, lim); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}
