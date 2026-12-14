package doctext

import (
	"bytes"
	"encoding/ascii85"
	"errors"
	"fmt"
	"github.com/ledongthuc/pdf"
	"strings"
	"testing"
	"time"
)

// prescanned runs only the PDF pre-checks on data.
func prescanned(data []byte) error {
	_, err := runConverter(bg, Options{}, defaultLimits(), func(r *run) {
		prescan(r, data)
		r.w.block("passed")
	})
	return err
}

// streamObj is one indirect stream object with the given dictionary body.
func streamObj(dict string, data []byte) []byte {
	var b bytes.Buffer
	b.WriteString("%PDF-1.7\n7 0 obj\n<< " + dict + " >>\nstream\n")
	b.Write(data)
	b.WriteString("\nendstream\nendobj\n")
	return b.Bytes()
}

func a85(b []byte) []byte {
	out := make([]byte, ascii85.MaxEncodedLen(len(b)))
	n := ascii85.Encode(out, b)
	return append(out[:n], "~>"...)
}

// big is Flate data that inflates to more than an object stream may hold.
func big() []byte { return []byte(flate(strings.Repeat("1 0 ", 3<<18))) }

// The reviewers' round-2 bypasses of the pre-checks: each must be refused.
func TestPrescanFailsClosed(t *testing.T) {
	junk := a85(big())
	junk = append(junk[:10:10], append([]byte{0x80, ' ', '{'}, junk[10:]...)...) // the reader drops these
	for name, data := range map[string][]byte{
		"junk in ascii85":     streamObj("/Type /ObjStm /N 1 /First 4 /Filter [/ASCII85Decode /FlateDecode] /Length 9", junk),
		"indirect type":       streamObj("/Type 9 0 R /N 1 /First 4 /Filter /FlateDecode /Length 9", big()),
		"dict over 64KiB":     streamObj("/Type /ObjStm /Pad ("+strings.Repeat("a", 70<<10)+") /Filter /FlateDecode /Length 9", []byte(flate("1 0 1"))),
		"flate a85 flate":     streamObj("/Filter [/FlateDecode /ASCII85Decode /FlateDecode] /Length 9", []byte(flate("BT ET"))),
		"flate then a85":      streamObj("/Filter [/FlateDecode /ASCII85Decode] /Length 9", []byte(flate("BT ET"))),
		"two a85":             streamObj("/Filter [/ASCII85Decode /ASCII85Decode] /Length 9", a85([]byte("BT ET"))),
		"indirect filter":     streamObj("/Filter 9 0 R /Length 9", []byte("BT ET")),
		"indirect stage":      streamObj("/Filter [9 0 R] /Length 9", []byte("BT ET")),
		"one bad filter key":  streamObj("/Filter /FlateDecode /Filter [/FlateDecode /FlateDecode] /Length 9", []byte(flate("BT ET"))),
		"nested content":      streamObj("/Filter /FlateDecode /Length 9", []byte(flate(flate("BT ET")))),
		"image objstm":        streamObj("/Type /ObjStm /Subtype /Image /N 1 /First 4 /Filter /FlateDecode /Length 9", big()),
		"image xref":          streamObj("/Type /XRef /Subtype /Image /Filter /FlateDecode /Length 9", []byte(flate(flate("x")))),
		"no object":           []byte("%PDF-1.7\n<< /Filter /FlateDecode >>\nstream\n" + flate("BT ET") + "\nendstream\n"),
		"header in a comment": []byte("%PDF-1.7\n1 0 obj\n<< /Type /ObjStm /N 1 /First 4" + strings.Repeat(" ", 70<<10) + "\n%x 2 0 obj\n/Subtype /Image /Filter /FlateDecode >>\nstream\n" + string(big()) + "\nendstream\nendobj\n"),
		"endobj in a string":  []byte("%PDF-1.7\n1 0 obj\n<< /Type /ObjStm /N 1 /First 4 /S (endobj 2 0 obj) >>\nstream\n" + string(big()) + "\nendstream\n"),
		"pad before window":   []byte("%PDF-1.7\n1 0 obj\n<< /Type /ObjStm /N 1 /First 4 /Pad (" + strings.Repeat("a", 70<<10) + " 2 0 obj) >>\nstream\n" + string(big()) + "\nendstream\n"),
		"pad, escaped":        []byte("%PDF-1.7\n1 0 obj\n<< /Type /ObjStm /N 1 /First 4 /Pad (" + strings.Repeat("a", 70<<10) + " 2 0 obj \\( ) >>\nstream\n" + string(big()) + "\nendstream\n"),
		"pad, comment":        []byte("%PDF-1.7\n1 0 obj\n<< /Type /ObjStm /N 1 /First 4 /Pad (" + strings.Repeat("a", 70<<10) + " 2 0 obj % )\n >>\nstream\n" + string(big()) + "\nendstream\n"),
		"pad, balanced":       []byte("%PDF-1.7\n1 0 obj\n<< /Type /ObjStm /N 1 /First 4 /Pad (" + strings.Repeat("a", 70<<10) + " 2 0 obj ( ) ) >>\nstream\n" + string(big()) + "\nendstream\n"),
		"header in a string":  []byte("%PDF-1.7\n1 0 obj\n<< >>\nendobj\n7 0 obj\n<< /Type /ObjStm /N 1 /First 4 /X (1 0 obj) /Filter /FlateDecode >>\nstream\n" + string(big()) + "\nendstream\n"),
		"stream in the dict":  []byte("%PDF-1.7\n7 0 obj\n<< /Type /ObjStm /A << >>\nstream\n" + string(big()) + "\n>>\nendobj\n"),
		"name before data":    []byte("%PDF-1.7\n7 0 obj\n<< /Type /ObjStm /N 1 /First 4 /Filter /FlateDecode /stream\n" + string(big()) + "\n>>\nstream\nx\nendstream\nendobj\n"),
		"comment header":      []byte("%PDF-1.7\n7 0 obj\n<< /Length 5 >>\nstream\nBT ET\n8 %c\n0 obj\n<< /Type /ObjStm /N 1 /First 4 /Filter /FlateDecode >>\nstream\n" + string(big()) + "\nendstream\n"),
		"obj in a string":     []byte("%PDF-1.7\n7 0 obj\n<< /Type /ObjStm /N 1 /First 4 /X (obj) /Filter /FlateDecode >>\nstream\n" + string(big()) + "\nendstream\n"),
	} {
		if err := prescanned(data); !errors.Is(err, ErrUnreadable) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	for name, data := range map[string][]byte{
		"flate":           streamObj("/Filter /FlateDecode /Length 9", []byte(flate("BT ET"))),
		"two filter keys": streamObj("/Filter /FlateDecode /Length 9 /Filter /FlateDecode", []byte(flate("BT ET"))),
		"a85":             streamObj("/Filter /ASCII85Decode /Length 9", a85([]byte("BT ET"))),
		"a85 flate":       streamObj("/Filter [/ASCII85Decode /FlateDecode] /Length 9", a85([]byte(flate("BT ET")))),
		"one in array":    streamObj("/Filter [ /FlateDecode ] /Length 9", []byte(flate("BT ET"))),
		"image":           streamObj("/Subtype /Image /Filter /DCTDecode /Length 9", []byte{0xff, 0xd8, 0xff}),
		"never decoded":   streamObj("/Filter [/FlateDecode /DCTDecode] /Length 9", []byte(flate("x"))),
		"none":            streamObj("/Length 5", []byte("BT ET")),
		"big image":       streamObj("/Type /XObject /Subtype /Image /Filter /FlateDecode /Length 9", []byte(flate(strings.Repeat("\x00", 9<<20)))),
		"nested image":    streamObj("/Subtype/Image /Filter /FlateDecode /Length 9", []byte(flate(flate("pixels")))),
		"font file":       streamObj("/Length1 99 /Filter /FlateDecode /Length 9", []byte(flate(flate("glyphs")))),
		"attachment":      streamObj("/Type /EmbeddedFile /Filter /FlateDecode /Length 9", []byte(flate(flate("a zip")))),
		"string in dict":  streamObj("/Filter /FlateDecode /T (a (nested) string) /Length 9", []byte(flate("BT ET"))),
		"objstm":          streamObj("/Type /ObjStm /N 1 /First 4 /Filter /FlateDecode /Length 9", []byte(flate("8 0 (text)"))),
	} {
		if err := prescanned(data); err != nil {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

// The round-5 trick: the real object header more than 64 KiB before the
// stream, a fake one in a comment. The pre-checks then treat the stream
// strictly, and the object streams the reader's xref names are checked
// from their real offsets.
func TestHiddenObjectStreamsAreFound(t *testing.T) {
	fake := "%PDF-1.7\n1 0 obj\n<< /Type /ObjStm /N 1 /First 4" + strings.Repeat(" ", 70<<10) + "\n%x 2 0 obj\n/Subtype /Image "
	for name, data := range map[string][]byte{
		"objstm under the stream cap": []byte(fake + "/Filter /FlateDecode >>\nstream\n" + string(big()) + "\nendstream\nendobj\n"),
		"skipped as an image":         []byte(fake + "/Filter /FlateDecode >>\nstream\n" + flate(strings.Repeat("\x00", 20<<20)) + "\nendstream\nendobj\n"),
	} {
		if err := prescanned(data); !errors.Is(err, ErrUnreadable) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	dict, pages := objStmBody()
	if _, err := extract(bg, FormatPDF, containerPDF(dict, pages, false), Options{}, defaultLimits()); err != nil {
		t.Fatalf("a plain object stream: %v", err)
	}
	for name, data := range map[string][]byte{
		"hidden extends": containerPDF(dict+"/Extends 3 0 R ", pages, true),
		"hidden big":     containerPDF("/N 1 /First 4 ", []byte(flate("5 0 ("+strings.Repeat("a", 3<<20)+")")), true),
		"name stream":    containerPDF("/N 1 /First 4 /stream\n%%EOF\n9 0 obj\n<< /Subtype /Image >>\nendobj\n", []byte(flate("5 0 ("+strings.Repeat("a", 3<<20)+")")), false),
		"stream at end":  containerPDF("/N 1 /First 4 ", []byte(flate("5 0 << >> stream")), false),
	} {
		if _, err := extract(bg, FormatPDF, data, Options{}, defaultLimits()); !errors.Is(err, ErrUnreadable) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

// The reader's xref is read by reflection: pin that it works.
func TestTheReadersXrefIsReadable(t *testing.T) {
	dict, pages := objStmBody()
	data := containerPDF(dict, pages, false)
	rd, err := pdf.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	in := map[uint64]uint64{}
	if !xrefEntries(&run{lim: defaultLimits()}, rd, func(e xrefEntry) {
		if e.inStream {
			in[e.id] = e.stream
		}
	}) || in[5] != 3 || in[6] != 3 {
		t.Fatalf("entries in streams: %v", in)
	}
}

// Many stream keywords cost linear time, not quadratic.
func TestPrescanIsLinearInStreamKeywords(t *testing.T) {
	data := []byte("%PDF-1.7\n" + strings.Repeat("endobj 1 0 obj<<>>stream\nx", (2<<20)/27))
	start := time.Now()
	if err := prescanned(data); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("took %v", d)
	}
}

// Text that merely contains "stream" (uncompressed metadata) is not a
// stream keyword; a name /stream is not either.
func TestStreamInsideDataIsNotAKeyword(t *testing.T) {
	meta := pdfStream("/Type /Metadata /Subtype /XML", "<x:xmpmeta>a data stream\nof text</x:xmpmeta>")
	doc, err := extract(bg, FormatPDF, onePagePDF("BT /F1 9 Tf (fine) Tj ET", "<< >>", meta), Options{}, defaultLimits())
	if err != nil || !strings.Contains(doc.Markdown, "fine") {
		t.Fatalf("%q %v", doc.Markdown, err)
	}
	if !hasStreamToken([]byte("5 0 << >> stream"), true) || hasStreamToken([]byte("5 0 << >> stream"), false) || hasStreamToken([]byte("/stream\n"), true) {
		t.Fatal("hasStreamToken")
	}
}

// An object stream must be plain Flate: the stream keywords inside it are
// only looked for in Flate data, so an uncompressed, ASCII85-only or
// predicted one is refused, and so is a stream inside a Flate one.
func TestObjectStreamsMustBeFlate(t *testing.T) {
	dict, _ := objStmBody()
	pages := "<< /Type /Pages /Kids [6 0 R] /Count 1 >>"
	page := "<< /Type /Page /Parent 5 0 R /MediaBox [0 0 10 10] >>"
	plain := []byte(fmt.Sprintf("5 0 6 %d ", len(pages)+1) + pages + " " + page)
	for name, data := range map[string][]byte{
		"uncompressed":  containerPDF(dict+"/Filter [] ", plain, false),
		"no filter key": containerPDF(dict+"/Filter/X /Filter [] ", plain, false),
		"ascii85 only":  containerPDF(dict+"/Filter /ASCII85Decode ", a85(plain), false),
		"a85 flate":     containerPDF(dict+"/Filter [/ASCII85Decode /FlateDecode] ", a85([]byte(flate(string(plain)))), false),
		"predictor":     containerPDF(dict+"/DecodeParms << /Predictor 12 /Columns 4 >> ", []byte(flate(string(plain))), false),
	} {
		if _, err := extract(bg, FormatPDF, data, Options{}, defaultLimits()); !errors.Is(err, ErrUnreadable) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

// A stream read from an object stream (the reader reads its data from the
// file at an offset relative to the decoded container, and gives it no
// object number) fails the file wherever it is measured.
func TestStreamsInObjectStreamsFail(t *testing.T) {
	obj := "<< /Length 3 >> stream\nabc\nendstream"
	head := fmt.Sprintf("5 0 6 %d ", len(obj)+1)
	data := containerPDF(fmt.Sprintf("/N 2 /First %d ", len(head)), []byte(flate(head+obj+" null")), false)
	rd, err := pdf.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	_, err = runConverter(bg, Options{}, defaultLimits(), func(r *run) {
		d := &pdfDoc{r: r, fonts: map[string]fontEnc{}, measured: map[string]streamInfo{}}
		s := rd.Trailer().Key("Root").Key("Pages")
		if s.Kind() != pdf.Stream {
			t.Fatalf("kind %v", s.Kind())
		}
		d.measureOnce(s, false)
		r.w.block("measured")
	})
	if !errors.Is(err, ErrUnreadable) {
		t.Fatalf("err = %v", err)
	}
}

// Quartz (macOS) writes the /Filter key twice; the reader keeps the last.
func TestRepeatedFilterKeysConvert(t *testing.T) {
	data := pdfOf("",
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 /Resources << /Font << /F1 5 0 R >> >> >>",
		"<< /Type /Page /Parent 2 0 R /Contents 4 0 R >>",
		pdfStream("/Filter /FlateDecode /Filter /FlateDecode", flate("BT /F1 9 Tf (quartz) Tj ET")),
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>",
	)
	doc, err := extract(bg, FormatPDF, data, Options{}, defaultLimits())
	if err != nil || !strings.Contains(doc.Markdown, "quartz") {
		t.Fatalf("%q %v", doc.Markdown, err)
	}
}
