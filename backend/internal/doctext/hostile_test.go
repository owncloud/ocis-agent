package doctext

import (
	"bytes"
	cflate "compress/flate"
	"compress/zlib"
	"fmt"
	"hash/adler32"
	"strings"
)

// Generators of the review's hostile PDFs: an object stream (found through
// an xref stream) that inflates to mb MiB, behind layers of FlateDecode,
// optionally with /Extends to itself and a stored deflate block that hides
// "endstream" from a lexical scan.
func objStmPDF(mb, layers int, extends, smuggle bool) []byte {
	z := func(b []byte) []byte {
		var buf bytes.Buffer
		w, _ := zlib.NewWriterLevel(&buf, zlib.BestCompression)
		_, _ = w.Write(b)
		_ = w.Close()
		return buf.Bytes()
	}
	chunk := bytes.Repeat([]byte("9 0 "), 1<<18)
	var l1 bytes.Buffer
	if smuggle {
		l1.Write([]byte{0x78, 0x01, 0x00, 0x0b, 0x00, 0xf4, 0xff})
		l1.WriteString("%endstream\n")
		fw, _ := cflate.NewWriter(&l1, cflate.BestCompression)
		ad := adler32.New()
		ad.Write([]byte("%endstream\n"))
		for i := 0; i < mb; i++ {
			_, _ = fw.Write(chunk)
			ad.Write(chunk)
		}
		_ = fw.Close()
		l1.Write(ad.Sum(nil))
	} else {
		zw, _ := zlib.NewWriterLevel(&l1, zlib.BestCompression)
		for i := 0; i < mb; i++ {
			_, _ = zw.Write(chunk)
		}
		_ = zw.Close()
	}
	data := l1.Bytes()
	for i := 1; i < layers; i++ {
		data = z(data)
	}
	filt := "[" + strings.Repeat("/FlateDecode ", layers) + "]"
	ext := ""
	if extends {
		ext = "/Extends 3 0 R "
	}
	var f bytes.Buffer
	off := map[int]int{}
	f.WriteString("%PDF-1.7\n")
	off[1] = f.Len()
	f.WriteString("1 0 obj\n<< /Type /Catalog /Pages 2 0 R >>\nendobj\n")
	off[3] = f.Len()
	fmt.Fprintf(&f, "3 0 obj\n<< /Type /ObjStm /N 1000000000 /First 10 %s/Filter %s /Length %d >>\nstream\n", ext, filt, len(data))
	f.Write(data)
	f.WriteString("\nendstream\nendobj\n")
	off[4] = f.Len()
	var x bytes.Buffer
	ent := func(t byte, a uint32, b uint16) {
		x.WriteByte(t)
		x.Write([]byte{byte(a >> 24), byte(a >> 16), byte(a >> 8), byte(a), byte(b >> 8), byte(b)})
	}
	ent(0, 0, 65535)
	ent(1, uint32(off[1]), 0)
	ent(2, 3, 0)
	ent(1, uint32(off[3]), 0)
	ent(1, uint32(off[4]), 0)
	fmt.Fprintf(&f, "4 0 obj\n<< /Type /XRef /Size 5 /W [1 4 2] /Root 1 0 R /Length %d >>\nstream\n", x.Len())
	f.Write(x.Bytes())
	f.WriteString("\nendstream\nendobj\n")
	fmt.Fprintf(&f, "startxref\n%d\n%%%%EOF\n", off[4])
	return f.Bytes()
}

// objStmBody is an object stream body holding the page tree (object 5) and
// one empty page (object 6), and the dictionary entries it needs.
func objStmBody() (dict string, payload []byte) {
	pages := "<< /Type /Pages /Kids [6 0 R] /Count 1 >>"
	page := "<< /Type /Page /Parent 5 0 R /MediaBox [0 0 10 10] >>"
	head := fmt.Sprintf("5 0 6 %d ", len(pages)+1)
	return fmt.Sprintf("/N 2 /First %d ", len(head)), []byte(flate(head + pages + " " + page))
}

// containerPDF has its page tree (objects 5 and 6) inside the object stream 3,
// whose dictionary gets dict; with pad the real header is pushed more than
// 64 KiB before "stream" and a fake header in a comment line claims an
// image (the round-5 trick).
func containerPDF(dict string, payload []byte, pad bool) []byte {
	var f bytes.Buffer
	off := map[int]int{}
	f.WriteString("%PDF-1.7\n")
	off[1] = f.Len()
	f.WriteString("1 0 obj\n<< /Type /Catalog /Pages 5 0 R >>\nendobj\n")
	off[3] = f.Len()
	f.WriteString("3 0 obj\n<< /Type /ObjStm " + dict)
	if pad {
		f.WriteString(strings.Repeat(" ", 70<<10) + "\n%x 9 0 obj\n/Subtype /Image ")
	}
	if !strings.Contains(dict, "/Filter") {
		f.WriteString("/Filter /FlateDecode ")
	}
	fmt.Fprintf(&f, "/Length %d >>\nstream\n", len(payload))
	f.Write(payload)
	f.WriteString("\nendstream\nendobj\n")
	off[4] = f.Len()
	var x bytes.Buffer
	ent := func(t byte, a uint32, b uint16) {
		x.WriteByte(t)
		x.Write([]byte{byte(a >> 24), byte(a >> 16), byte(a >> 8), byte(a), byte(b >> 8), byte(b)})
	}
	ent(0, 0, 65535)
	ent(1, uint32(off[1]), 0)
	ent(0, 0, 0)
	ent(1, uint32(off[3]), 0)
	ent(1, uint32(off[4]), 0)
	ent(2, 3, 0)
	ent(2, 3, 1)
	fmt.Fprintf(&f, "4 0 obj\n<< /Type /XRef /Size 7 /W [1 4 2] /Root 1 0 R /Length %d >>\nstream\n", x.Len())
	f.Write(x.Bytes())
	f.WriteString("\nendstream\nendobj\n")
	fmt.Fprintf(&f, "startxref\n%d\n%%%%EOF\n", off[4])
	return f.Bytes()
}
