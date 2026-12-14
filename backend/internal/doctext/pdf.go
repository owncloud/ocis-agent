package doctext

import (
	"bytes"
	"compress/zlib"
	"encoding/ascii85"
	"fmt"
	"io"
	"math"
	"reflect"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/ledongthuc/pdf"
)

func init() { converters[FormatPDF] = convertPDF }

// noTextNote is written at the top of a PDF with little or no text layer.
const noTextNote = "*(This PDF has little or no text layer; it may be a scanned document. Images are not read.)*"

// minRunesPerPage is the average below which a PDF counts as without a text
// layer.
const minRunesPerPage = 20

// maxFormDepth bounds nested form XObjects.
const maxFormDepth = 4

type pdfDoc struct {
	r     *run
	fonts map[string]fontEnc
	// streams already measured, by their object description
	measured map[string]streamInfo
	work     int64 // decode work spent
	text     int64 // bytes of text held in pieces
}

func convertPDF(r *run, data []byte) {
	if len(data) >= 8 && bytes.HasPrefix(data, []byte("%PDF-2.")) {
		// The reader only accepts 1.x headers; the version is the only
		// difference that matters here and has the same length.
		data = append([]byte("%PDF-1.7"), data[8:]...)
	}
	prescan(r, data)
	rd, err := pdf.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		fail() // malformed, or encrypted with a password
	}
	checkContainers(r, rd, data)
	if guard(func() bool { return !rd.Trailer().Key("Encrypt").IsNull() }) {
		// Even without a password: the encrypted streams could not be
		// measured by prescan.
		fail()
	}
	d := &pdfDoc{r: r, fonts: map[string]fontEnc{}, measured: map[string]streamInfo{}}
	root := guard(func() pdf.Value { return rd.Trailer().Key("Root").Key("Pages") })
	if root.Kind() != pdf.Dict {
		fail()
	}
	var pages []pdf.Value
	nodes := 0
	more := d.walk(root, 0, &nodes, &pages)
	var out [][]string
	collected, runes := 0, 0
	for _, p := range pages {
		r.check()
		paras := d.page(p)
		for _, s := range paras {
			collected += len(s)
			for _, c := range s {
				if !unicode.IsSpace(c) {
					runes++
				}
			}
		}
		out = append(out, paras)
		if collected > r.w.max {
			break // the output is cut there anyway
		}
	}
	if len(pages) == 0 {
		fail()
	}
	r.pages, r.more = len(pages), more
	if runes < minRunesPerPage*len(out) {
		r.noText = true
		r.w.block(noTextNote)
	}
	for i, paras := range out {
		r.w.block("<!-- page " + strconv.Itoa(i+1) + " -->")
		for _, s := range paras {
			r.w.block(mdText(s))
		}
	}
	if more || len(out) < len(pages) {
		r.w.block("… more pages not read")
	}
}

// prescan checks every stream of the raw file before the reader opens it.
// These are pre-checks that refuse the known ways to make the reader decode
// too much; the worker's OS limits are the real bound (and so is the
// deadline for lookup amplification: the reader has no resolve cache and
// decodes an object stream again at every Key or Index that lands in it).
// The reader decodes object streams, xref streams and CMaps itself, without
// limits, so they must be known to be small; checkContainers checks the
// object streams the reader's xref names from their real offsets once it
// has opened the file. Every stream's data starts right after a "stream"
// keyword and an end of line, so every such place is inflated (Flate, also
// inside ASCII85 as the reader cleans it) from there to the end of the
// file: whatever /Length the reader uses, it reads a prefix of that and
// gets at most as much (a keyword is "stream" after white space or ">"
// and before an end of line, as the reader reads it after a dictionary).
// The dictionary is the text after the last object header ("<n> <g> obj")
// within 64 KiB before the stream and after the previous stream keyword,
// and the keyword must follow its closing ">>" with only white space
// between; else the file is refused, except for a keyword with no header,
// endobj or endstream since the previous accepted one ("stream" in that
// stream's data, such as uncompressed XMP): it is checked strictly, the
// whole window as its dictionary, and does not move the window. Only a header
// that follows an object boundary (the file start, a bare endobj or
// endstream, or a %%EOF line, with nothing but white space between) is
// trusted; for any other (a dictionary over 64 KiB, a header in a comment)
// the stream is treated strictly: never skipped as passive, and capped like
// an object stream. A stream whose window names /ObjStm or /Extends or has
// an indirect /Type counts as an object stream: it may inflate to at most
// maxObjStm bytes, must be exactly Flate (no other filter, no
// /DecodeParms: the stream keywords inside it are looked for in what Flate
// gives, which must be what the reader reads) and must not use /Extends or
// hold a stream itself. Filters must be names (every /Filter key of a
// dictionary is checked on its own; the reader keeps the last): a chain of only Flate and ASCII85 stages must be
// one Flate, one ASCII85 or ASCII85 then Flate (a chain with any other
// filter is never decoded by the reader, which knows no other), and data
// that inflates to Flate data again is refused. Any /Encrypt fails the file
// before the reader opens it (opening would resolve it).
func prescan(r *run, data []byte) {
	if bytes.Contains(decodeNames(data), []byte("/Encrypt")) {
		fail()
	}
	keys := streamKeywords(r, data)
	var total int64
	prev := 0 // the end of the previous stream keyword
	for _, at := range keys {
		r.check()
		i := at + len("stream")
		from := max(prev, at-(64<<10))
		dict, window, anchored, ok := streamDict(data, from, at)
		switch {
		case ok:
			prev = i
		case prev > 0 && from == prev && lastObjHeader(data[from:at]) < 0 && !bytes.Contains(data[from:at], []byte("endobj")) && !bytes.Contains(data[from:at], []byte("endstream")):
			// nothing since the previous stream keyword ended an object or
			// began one: "stream" in that stream's data (uncompressed
			// metadata). In case it is a stream after all (behind a header
			// the scan cannot see) it is checked like one without a
			// trusted dictionary, the whole window as its dictionary, and
			// it does not move prev.
			window = decodeNames(data[from:at])
			dict = window
		default:
			fail()
		}
		if !filtersOK(dict) {
			fail()
		}
		// the object-stream rules apply when anything in the window says
		// so, not only the dictionary after the last header
		objStm := bytes.Contains(window, []byte("/ObjStm")) || bytes.Contains(window, []byte("/Extends")) || indirectType(window)
		if objStm && (bytes.Contains(window, []byte("/Extends")) || !flateOnly(dict)) {
			fail()
		}
		if anchored && !objStm && !bytes.Contains(window, []byte("/XRef")) && passive(dict) {
			continue // the reader never decodes it (an image, a font file, an attachment)
		}
		limit := min(r.lim.maxStream, r.lim.maxStreams-total)
		if objStm || !anchored {
			limit = min(limit, r.lim.maxObjStm)
		}
		start := i + 1
		if data[i] == '\r' && start < len(data) && data[start] == '\n' {
			start++
		}
		total += inflated(r, data[start:], limit, objStm)
	}
}

// checkContainers checks every object stream the reader's xref names (the
// containers of objects stored in streams), from the offset the reader
// will use, before any lookup could decode one: a container stored in a
// stream itself, one whose dictionary uses /Extends or is not exactly
// Flate, or one that inflates past maxObjStm or holds a stream is refused. The xref is unexported, so
// reflection reads it (pinned by a test); if that fails, the file fails.
func checkContainers(r *run, rd *pdf.Reader, data []byte) {
	containers := map[uint64]bool{}
	if !xrefEntries(r, rd, func(e xrefEntry) {
		if e.inStream && len(containers) <= 100000 {
			containers[e.stream] = true
		}
	}) || len(containers) > 100000 {
		fail()
	}
	if len(containers) == 0 {
		return
	}
	var total int64
	xrefEntries(r, rd, func(e xrefEntry) {
		if !containers[e.id] {
			return
		}
		delete(containers, e.id)
		if e.inStream || e.offset < 0 || e.offset >= int64(len(data)) {
			fail()
		}
		rest := data[e.offset:min(int64(len(data)), e.offset+64<<10+16)]
		h := bytes.TrimLeft(rest, pdfSpace)
		if lastObjHeader(h[:min(len(h), 32)]) != 0 {
			fail()
		}
		// the keyword must follow the dictionary's closing ">>" (only
		// white space between), as the reader reads it
		hs, at := len(rest)-len(h), -1
		if e := dictEnd(h); e >= 0 {
			j := hs + e
			for j < len(rest) && isSpace(rest[j]) {
				j++
			}
			if keywordAt(rest, j, false) {
				at = j
			}
		}
		if at < 0 || !plainSyntax(rest[hs:at]) {
			fail() // no stream within 64 KiB of the header
		}
		dict := decodeNames(rest[:at])
		if bytes.Contains(dict, []byte("/Extends")) || !flateOnly(dict) {
			fail()
		}
		start := int(e.offset) + at + len("stream") + 1
		if data[start-1] == '\r' && start < len(data) && data[start] == '\n' {
			start++
		}
		total += inflated(r, data[start:], min(r.lim.maxObjStm, r.lim.maxStreams-total), true)
	})
	if len(containers) > 0 {
		fail() // a container the xref does not place
	}
}

// xrefEntry is one entry of the reader's cross-reference table.
type xrefEntry struct {
	id, stream uint64
	inStream   bool
	offset     int64
}

// xrefEntries calls fn for every entry of the reader's unexported xref
// table (dense and sparse), read by reflection; false if it cannot be read.
func xrefEntries(r *run, rd *pdf.Reader, fn func(xrefEntry)) (ok bool) {
	defer func() {
		if p := recover(); p != nil {
			if _, ours := p.(*stop); ours {
				panic(p)
			}
			ok = false
		}
	}()
	t := reflect.ValueOf(rd).Elem().FieldByName("xref")
	if !t.IsValid() || t.Kind() != reflect.Pointer || t.IsNil() {
		return false
	}
	t = t.Elem()
	entry := func(v reflect.Value) (xrefEntry, bool) {
		ptr, in, strm, off := v.FieldByName("ptr"), v.FieldByName("inStream"), v.FieldByName("stream"), v.FieldByName("offset")
		if !ptr.IsValid() || !in.IsValid() || !strm.IsValid() || !off.IsValid() {
			return xrefEntry{}, false
		}
		return xrefEntry{id: ptr.FieldByName("id").Uint(), stream: strm.FieldByName("id").Uint(), inStream: in.Bool(), offset: off.Int()}, true
	}
	dense, sparse := t.FieldByName("dense"), t.FieldByName("sparse")
	if !dense.IsValid() || dense.Kind() != reflect.Slice || !sparse.IsValid() || sparse.Kind() != reflect.Map {
		return false
	}
	for i := 0; i < dense.Len(); i++ {
		if i%4096 == 0 {
			r.check()
		}
		e, ok := entry(dense.Index(i))
		if !ok {
			return false
		}
		if e.id != 0 || e.offset != 0 || e.inStream {
			fn(e)
		}
	}
	it := sparse.MapRange()
	for it.Next() {
		r.check()
		e, ok := entry(it.Value())
		if !ok {
			return false
		}
		fn(e)
	}
	return true
}

// maxStreamKeywords caps the stream keywords of one PDF.
const maxStreamKeywords = 200000

// streamKeywords returns the offsets of every "stream" keyword (see
// keywordAt), at most maxStreamKeywords.
func streamKeywords(r *run, data []byte) []int {
	var keys []int
	for i := 0; i < len(data); {
		r.check()
		k := bytes.Index(data[i:], []byte("stream"))
		if k < 0 {
			break
		}
		at := i + k
		i = at + len("stream")
		if !keywordAt(data, at, false) {
			continue // part of another word ("endstream", "/stream"), or no end of line
		}
		if len(keys) == maxStreamKeywords {
			fail()
		}
		keys = append(keys, at)
	}
	return keys
}

// keywordAt reports whether b holds a "stream" keyword at at as the reader
// reads one after a dictionary: after its closing ">>" or white space
// (never after "/", which makes it a name, nor part of a longer word) and
// followed by an end of line, or, if final, by the end of b.
func keywordAt(b []byte, at int, final bool) bool {
	if at < 0 || !bytes.HasPrefix(b[at:], []byte("stream")) || at > 0 && !isSpace(b[at-1]) && b[at-1] != '>' {
		return false
	}
	e := at + len("stream")
	return e < len(b) && (b[e] == '\r' || b[e] == '\n') || final && e == len(b)
}

// pdfSpace holds the PDF white-space characters.
const pdfSpace = " \t\r\n\f\x00"

// keyAt returns the offsets just after every occurrence of the name key in
// dict (not a prefix of a longer name).
func keyAt(dict []byte, key string) []int {
	var at []int
	for i := 0; ; {
		k := bytes.Index(dict[i:], []byte(key))
		if k < 0 {
			return at
		}
		i += k + len(key)
		if i == len(dict) || !isRegular(dict[i]) {
			at = append(at, i)
		}
	}
}

// indirectType reports a /Type whose value is a reference ("/Type 9 0 R").
func indirectType(dict []byte) bool {
	for _, k := range keyAt(dict, "/Type") {
		f := strings.FieldsFunc(string(dict[k:min(len(dict), k+64)]), func(c rune) bool { return strings.ContainsRune(pdfSpace, c) })
		if len(f) >= 3 && digits(f[0]) && digits(f[1]) && strings.HasPrefix(f[2], "R") && (len(f[2]) == 1 || !isRegular(f[2][1])) {
			return true
		}
	}
	return false
}

func digits(s string) bool {
	return s != "" && strings.Trim(s, "0123456789") == ""
}

// lastObjHeader returns the offset of the last object header ("<n> <g>
// obj") in w, or -1.
func lastObjHeader(w []byte) int {
	for j := len(w); ; {
		k := bytes.LastIndex(w[:j], []byte("obj"))
		if k < 0 {
			return -1
		}
		j = k
		if e := k + 3; e < len(w) && isRegular(w[e]) {
			continue
		}
		i := k
		for _, part := range []func(byte) bool{isSpace, isDigit, isSpace, isDigit} {
			n := i
			for n > 0 && part(w[n-1]) {
				n--
			}
			if n == i {
				i = -1
				break
			}
			i = n
		}
		if i >= 0 && (i == 0 || !isRegular(w[i-1])) {
			return i
		}
	}
}

func isSpace(c byte) bool { return strings.IndexByte(pdfSpace, c) >= 0 }
func isDigit(c byte) bool { return c >= '0' && c <= '9' }

func isRegular(c byte) bool {
	return strings.IndexByte(" \t\r\n\f\x00()<>[]{}/%", c) < 0
}

// streamDict returns the text between the last object header within 64 KiB
// before a stream and the stream, with name escapes (#xx) decoded, as the
// reader would see the names. ok is false without an object header, or with
// a second one after the end of the previous object (or the window's
// start).
func streamDict(data []byte, from, at int) (dict, window []byte, anchored, ok bool) {
	w := data[from:at]
	k := lastObjHeader(w)
	if k < 0 {
		return nil, nil, false, false
	}
	// a second header since the previous object ended is refused: one of
	// them is not real (a string that imitates a header would hide the
	// dictionary before it)
	end := 0
	for _, kw := range []string{"endobj", "endstream"} {
		if e := bytes.LastIndex(w[:k], []byte(kw)); e >= 0 {
			end = max(end, e+len(kw))
		}
	}
	if lastObjHeader(w[end:k]) >= 0 || !plainSyntax(w[k:]) {
		return nil, nil, false, false
	}
	// the keyword must follow the header's dictionary, with only white
	// space between: a keyword anywhere else is not this object's stream
	if e := dictEnd(w[k:]); e < 0 || len(bytes.TrimLeft(w[k+e:], pdfSpace)) != 0 {
		return nil, nil, false, false
	}
	return decodeNames(w[k:]), decodeNames(w), boundaryBefore(data, from+k), true
}

// dictEnd returns the offset just after the closing ">>" of the dictionary
// that follows the object header b starts with ("<n> <g> obj", white
// space, "<<"), or -1: nested dictionaries, literal strings (with their
// escapes and nested parentheses) and hexadecimal strings are skipped as
// the reader's lexer skips them.
func dictEnd(b []byte) int {
	i := 0
	for _, part := range []func(byte) bool{isDigit, isSpace, isDigit, isSpace} {
		n := i
		for i < len(b) && part(b[i]) {
			i++
		}
		if i == n {
			return -1
		}
	}
	if !bytes.HasPrefix(b[i:], []byte("obj")) {
		return -1
	}
	for i += len("obj"); i < len(b) && isSpace(b[i]); i++ {
	}
	if !bytes.HasPrefix(b[i:], []byte("<<")) {
		return -1
	}
	depth := 0
	for i < len(b) {
		switch c := b[i]; {
		case c == '<' && i+1 < len(b) && b[i+1] == '<':
			depth++
			i += 2
		case c == '>' && i+1 < len(b) && b[i+1] == '>':
			depth--
			i += 2
			if depth == 0 {
				return i
			}
		case c == '<':
			k := bytes.IndexByte(b[i:], '>')
			if k < 0 {
				return -1
			}
			i += k + 1
		case c == '(':
			n := 0
			for ; i < len(b); i++ {
				switch b[i] {
				case '\\':
					i++
				case '(':
					n++
				case ')':
					n--
				}
				if n == 0 {
					break
				}
			}
			if n != 0 {
				return -1
			}
			i++
		default:
			i++
		}
	}
	return -1
}

// boundaryBefore reports whether the object header at h follows an object
// boundary: the file's start (only comment lines before it), a bare endobj
// or endstream keyword on a line without a comment, or a %%EOF line, with
// nothing but white space between.
func boundaryBefore(data []byte, h int) bool {
	before := bytes.TrimRight(data[max(0, h-(64<<10)):h], pdfSpace)
	whole := h <= 64<<10
	lineStart := bytes.LastIndexAny(before, "\r\n") + 1
	line := before[lineStart:]
	switch {
	case bytes.HasPrefix(line, []byte("%%EOF")):
		return true
	case bytes.HasSuffix(line, []byte("endobj")), bytes.HasSuffix(line, []byte("endstream")):
		kw := len(line) - len("endobj")
		if bytes.HasSuffix(line, []byte("endstream")) {
			kw = len(line) - len("endstream")
		}
		return (kw == 0 || isSpace(line[kw-1])) && bytes.IndexByte(line, '%') < 0
	case whole:
		for _, l := range bytes.FieldsFunc(before, func(c rune) bool { return c == '\r' || c == '\n' }) {
			if l = bytes.TrimLeft(l, pdfSpace); len(l) > 0 && l[0] != '%' {
				return false
			}
		}
		return true
	}
	return false
}

// plainSyntax reports whether b (from an object header to its stream) is
// outside any string: its literal strings close, and no ")", backslash or
// comment appears outside them. A header found inside a string (one that
// began before it) fails, since the string's end then shows as an
// unbalanced ")"; backslashes and comments, which mean something else
// inside a string, are refused too.
func plainSyntax(b []byte) bool {
	depth := 0
	for i := 0; i < len(b); i++ {
		c := b[i]
		if depth > 0 {
			switch c {
			case '\\':
				i++
			case '(':
				depth++
			case ')':
				depth--
			}
			continue
		}
		switch c {
		case '(':
			depth = 1
		case ')', '\\', '%':
			return false
		}
	}
	return depth == 0
}

// decodeNames returns w with name escapes (#xx) decoded, as the reader
// sees the names.
func decodeNames(w []byte) []byte {
	if bytes.IndexByte(w, '#') < 0 {
		return w
	}
	out := make([]byte, 0, len(w))
	for j := 0; j < len(w); j++ {
		if w[j] == '#' && j+2 < len(w) {
			if v, err := strconv.ParseUint(string(w[j+1:j+3]), 16, 8); err == nil {
				out = append(out, byte(v))
				j += 2
				continue
			}
		}
		out = append(out, w[j])
	}
	return out
}

// passive reports a stream the reader never decodes for text: an image, an
// embedded file or a font program (/Length1..3 or a compact font format).
func passive(dict []byte) bool {
	for _, k := range []string{"/Length1", "/Length2", "/Length3"} {
		if len(keyAt(dict, k)) > 0 {
			return true
		}
	}
	for _, k := range keyAt(dict, "/Subtype") {
		switch nameAt(bytes.TrimLeft(dict[k:], pdfSpace)) {
		case "Image", "Type1C", "CIDFontType0C", "OpenType":
			return true
		}
	}
	for _, k := range keyAt(dict, "/Type") {
		if nameAt(bytes.TrimLeft(dict[k:], pdfSpace)) == "EmbeddedFile" {
			return true
		}
	}
	return false
}

// filtersOK checks the /Filter keys of a stream dictionary: each must be a
// name or an array of names, and a chain of only Flate and ASCII85 stages
// must be [Flate], [ASCII85] or [ASCII85 Flate]. A dictionary may repeat
// the key (Quartz writes it twice; the reader keeps the last), so every
// one is checked on its own.
func filtersOK(dict []byte) bool {
	for _, k := range keyAt(dict, "/Filter") {
		names, ok := filterAt(dict[k:])
		if !ok {
			return false
		}
		other := false
		for _, n := range names {
			if n != "FlateDecode" && n != "ASCII85Decode" {
				other = true
			}
		}
		switch strings.Join(names, " ") {
		case "", "FlateDecode", "ASCII85Decode", "ASCII85Decode FlateDecode":
		default:
			if !other {
				return false
			}
		}
	}
	return true
}

// flateOnly reports a dictionary whose every /Filter is exactly Flate (a
// name or a one-element array) and that has no /DecodeParms: an object
// stream's data must be what inflated() measured, byte for byte.
func flateOnly(dict []byte) bool {
	keys := keyAt(dict, "/Filter")
	if len(keys) == 0 || len(keyAt(dict, "/DecodeParms")) > 0 {
		return false
	}
	for _, k := range keys {
		if names, ok := filterAt(dict[k:]); !ok || len(names) != 1 || names[0] != "FlateDecode" {
			return false
		}
	}
	return true
}

// filterAt parses the value of a /Filter key (rest starts after the key):
// a name or an array of names; false for anything else, such as an
// indirect /Filter, whose chain cannot be known here.
func filterAt(rest []byte) ([]string, bool) {
	rest = bytes.TrimLeft(rest, pdfSpace)
	var names []string
	switch {
	case len(rest) > 0 && rest[0] == '/':
		names = []string{nameAt(rest)}
	case len(rest) > 0 && rest[0] == '[':
		end := bytes.IndexByte(rest, ']')
		if end < 0 {
			return nil, false
		}
		for _, f := range bytes.FieldsFunc(rest[1:end], func(c rune) bool { return strings.ContainsRune(pdfSpace, c) }) {
			for len(f) > 0 {
				if f[0] != '/' {
					return nil, false // a reference or anything but a name
				}
				n := nameAt(f)
				names = append(names, n)
				f = f[1+len(n):]
			}
		}
	default:
		return nil, false
	}
	return names, true
}

// nameAt returns the name that b starts with (b[0] is '/').
func nameAt(b []byte) string {
	if len(b) == 0 || b[0] != '/' {
		return ""
	}
	end := 1
	for end < len(b) && isRegular(b[end]) {
		end++
	}
	return string(b[1:end])
}

// alphaReader mirrors the reader's ASCII85 cleaning: it keeps only the
// characters '!' to 'u' and 'z' and ends at the first '~'.
type alphaReader struct {
	src io.Reader
	eod bool
}

func (a *alphaReader) Read(p []byte) (int, error) {
	if a.eod {
		return 0, io.EOF
	}
	n, err := a.src.Read(p)
	out := 0
	for _, c := range p[:n] {
		if c == '~' {
			a.eod = true
			return out, io.EOF
		}
		if c >= '!' && c <= 'u' || c == 'z' {
			p[out] = c
			out++
		}
	}
	return out, err
}

// inflated inflates seg as Flate data (directly or inside ASCII85) up to
// limit bytes, failing past it, and returns the size; data that is not
// Flate counts nothing. Inflated data that is Flate again is refused; for an
// object stream, so is data that holds a stream.
func inflated(r *run, seg []byte, limit int64, objStm bool) int64 {
	var best int64
	for _, a85 := range []bool{false, true} {
		var src io.Reader = bytes.NewReader(seg)
		if a85 {
			src = ascii85.NewDecoder(&alphaReader{src: src})
		}
		zr, err := zlib.NewReader(src)
		if err != nil {
			continue
		}
		var head, tail []byte
		buf := make([]byte, 32<<10)
		var n int64
		for {
			r.check()
			k, err := zr.Read(buf)
			if objStm {
				win := append(tail, buf[:k]...)
				if hasStreamToken(win, err != nil) {
					fail()
				}
				tail = append(tail[:0], win[max(0, len(win)-8):]...)
			}
			if len(head) < 64<<10 {
				head = append(head, buf[:min(k, 64<<10-len(head))]...)
			}
			n += int64(k)
			if n > limit {
				fail()
			}
			if err != nil {
				break
			}
		}
		if isFlate(head) {
			fail()
		}
		best = max(best, n)
	}
	return best
}

// hasStreamToken reports a "stream" keyword (see keywordAt) in b; final
// says b ends the data, so a keyword at its very end counts too.
func hasStreamToken(b []byte, final bool) bool {
	for i := 0; ; {
		k := bytes.Index(b[i:], []byte("stream"))
		if k < 0 {
			return false
		}
		if keywordAt(b, i+k, final) {
			return true
		}
		i += k + len("stream")
	}
}

// isFlate reports data that starts with a zlib header and inflates.
func isFlate(b []byte) bool {
	if len(b) < 2 || b[0]&0x0f != 8 || (uint16(b[0])<<8|uint16(b[1]))%31 != 0 {
		return false
	}
	zr, err := zlib.NewReader(bytes.NewReader(b))
	if err != nil {
		return false
	}
	var one [1]byte
	n, _ := zr.Read(one[:])
	return n > 0
}

// guard runs f, turning a panic of the PDF reader into a failure (and
// passing the extraction's own stops through).
func guard[T any](f func() T) (v T) {
	defer func() {
		if p := recover(); p != nil {
			if _, ours := p.(*stop); ours {
				panic(p)
			}
			fail()
		}
	}()
	return f()
}

// walk collects the pages of a page tree node in order, within the depth,
// node and page caps; it reports whether pages were left out.
func (d *pdfDoc) walk(n pdf.Value, depth int, nodes *int, pages *[]pdf.Value) bool {
	d.r.check()
	*nodes++
	if depth > 64 || *nodes > d.r.lim.maxPageNodes {
		return true
	}
	kids := guard(func() pdf.Value { return n.Key("Kids") })
	typ := guard(func() string { return n.Key("Type").Name() })
	if typ == "Page" || (typ != "Pages" && kids.Kind() != pdf.Array) {
		if len(*pages) >= d.r.lim.maxPages {
			return true
		}
		*pages = append(*pages, n)
		return false
	}
	// Resolving a kid parses it again each time, so a node listing a huge
	// node (or itself) many times is costly: every enumerated kid counts.
	*nodes += kids.Len()
	if *nodes > d.r.lim.maxPageNodes {
		return true
	}
	more := false
	for i := 0; i < kids.Len(); i++ {
		d.r.check()
		k := guard(func() pdf.Value { return kids.Index(i) })
		if k.Kind() != pdf.Dict {
			continue
		}
		if d.walk(k, depth+1, nodes, pages) {
			more = true
			if len(*pages) >= d.r.lim.maxPages || *nodes > d.r.lim.maxPageNodes {
				return true
			}
		}
	}
	return more
}

// streamInfo is what measure learned about a stream.
type streamInfo struct {
	ok   bool
	size int64
}

// measureOnce decodes a stream once (cached by identity and use) under the
// size caps and models its operand stack (as a ToUnicode CMap if cmap), so
// that the interpreter never meets a decompression bomb or an endless
// operand stack. ok is false for a stream that cannot be decoded; fresh
// reports whether this call decoded it rather than finding it in the cache
// (a caller that has the reader decode it again counts info.size again).
func (d *pdfDoc) measureOnce(s pdf.Value, cmap bool) (streamInfo, bool) {
	if s.Kind() != pdf.Stream {
		return streamInfo{}, false
	}
	key := streamKey(s)
	if cmap {
		key = "cmap" + key
	}
	if info, seen := d.measured[key]; seen {
		return info, false
	}
	info := streamInfo{ok: true}
	func() {
		defer func() {
			if p := recover(); p != nil {
				if _, ours := p.(*stop); ours {
					panic(p)
				}
				info.ok = false
			}
		}()
		rc := s.Reader()
		defer rc.Close()
		var data []byte
		buf := make([]byte, 32<<10)
		for {
			d.r.check()
			k, err := rc.Read(buf)
			data = append(data, buf[:k]...)
			d.r.decoded += int64(k)
			if int64(len(data)) > d.r.lim.maxStream || d.r.decoded > d.r.lim.maxStreams {
				fail()
			}
			if err == io.EOF {
				break
			}
			if err != nil {
				info.ok = false
				return
			}
		}
		info.size = int64(len(data))
		operandRuns(d.r, data, cmap)
	}()
	if len(d.measured) < 100000 {
		d.measured[key] = info
	}
	return info, true
}

// joinedRuns measures the operand runs of content parts on their joined
// decoded bytes (at most maxStream, counted as decoded again), as the
// reader's Interpret reads an array of parts.
func (d *pdfDoc) joinedRuns(parts []pdf.Value) {
	var joined []byte
	buf := make([]byte, 32<<10)
	for _, p := range parts {
		func() {
			defer func() {
				if x := recover(); x != nil {
					if _, ours := x.(*stop); ours {
						panic(x)
					}
					fail() // it decoded before
				}
			}()
			rc := p.Reader()
			defer rc.Close()
			for {
				d.r.check()
				k, err := rc.Read(buf)
				joined = append(joined, buf[:k]...)
				d.r.decoded += int64(k)
				if int64(len(joined)) > d.r.lim.maxStream || d.r.decoded > d.r.lim.maxStreams {
					fail()
				}
				if err == io.EOF {
					return
				}
				if err != nil {
					fail()
				}
			}
		}()
	}
	operandRuns(d.r, joined, false)
}

// streamKey identifies a stream for the measure cache by the file offset of
// its data, its object number and generation (unexported fields, read by
// reflection without printing the dictionary; pinned by a test), its
// /Length and its /Filter. A stream with object number 0 was read from an
// object stream, where no stream may be (the reader would read its data
// from the file at an offset relative to the decoded container): it fails
// the file, and so does a stream whose fields cannot be read.
func streamKey(s pdf.Value) string {
	if v := reflect.ValueOf(s).FieldByName("data"); v.IsValid() && v.Kind() == reflect.Interface {
		if e := v.Elem(); e.IsValid() && e.Kind() == reflect.Struct {
			off, ptr := e.FieldByName("offset"), e.FieldByName("ptr")
			if off.IsValid() && off.CanInt() && ptr.IsValid() && ptr.Kind() == reflect.Struct {
				id, gen := ptr.FieldByName("id"), ptr.FieldByName("gen")
				if id.IsValid() && id.CanUint() && gen.IsValid() && gen.CanUint() && id.Uint() != 0 {
					filter := s.Key("Filter").String()
					if len(filter) > 256 {
						fail()
					}
					return fmt.Sprintf("@%d/%d/%d/%d/%s", off.Int(), id.Uint(), gen.Uint(), s.Key("Length").Int64(), filter)
				}
			}
		}
	}
	fail()
	return ""
}

// Kinds of the values operandRuns keeps on its model of the reader's stack.
const (
	valOther     = iota
	valInt       // a literal integer
	valString    // a literal string (num is its length)
	valName      // a literal name
	valFreshDict // a dictionary just made by dict or findresource
	valLookup    // a value Interpret pushed for a defined word
)

// stackVal is one value on the model stack: its kind, the integer or the
// string's byte length, and its weight (the tokens it holds).
type stackVal struct {
	kind   int
	num    int64
	weight int
}

// cmapOps are the operators the reader's CMap callback acts on.
var cmapOps = map[string]bool{
	"findresource": true, "begincmap": true, "endcmap": true, "defineresource": true,
	"begincodespacerange": true, "endcodespacerange": true, "beginbfchar": true,
	"endbfchar": true, "beginbfrange": true, "endbfrange": true,
}

// operandRuns scans a content stream (cmap false) or a ToUnicode CMap (cmap
// true) as the reader's Interpret reads it, keeping a model of the reader's
// operand stack (every value weighed by the tokens it holds), and fails the
// file when the values counted exceed maxOperands. The model is exact in
// the length of the stack and conservative in the count: only the pops
// that can make room in a real file subtract, and anything that would need
// a finer model fails the file.
//
// The tokens are the reader's: inline image data (ID to EI) is read as
// tokens too; numbers, strings, names, arrays, dictionaries, true, false
// and null are values; every other word is a keyword. A content stream may
// not use Interpret's PostScript keywords (dict, currentdict, begin, end,
// def, pop; none is a PDF operator), and every other keyword calls the
// text interpreter, which clears the stack. A CMap may use them only in
// the standard shape: begin on a dictionary just made by dict or
// findresource (at most 32 open), def of a literal name that is no CMap
// operator to a value that is not a looked-up one, currentdict with a
// dictionary open; what def stores stays counted, end, def and pop
// subtract nothing, a word defined in an open dictionary is pushed (as the
// reader does), and the reader's CMap callback pops what it pops
// (findresource, begincmap, endcmap, defineresource, and the begin and end
// of codespace, bfchar and bfrange blocks, whose counts must be literal
// integers; only the pops at the end of a block subtract). After an end
// with too few operands or a bad codespace range the callback pops nothing
// more.
//
// A lexer error at the top level (a hexadecimal string with a non-hex
// digit or an odd number of digits, an invalid escape or an octal escape
// over 255 in a literal string, a malformed #xx in a name, a number out of
// range, a stray ")" or ">") ends the reader's reading of the stream (it
// is not recovered there; a page keeps the text read so far, a CMap is
// dropped), so the scan ends there too. Inside an array or dictionary the
// reader drops the object and goes on from where the error left it, so the
// file fails instead, and so it does on a keyword other than null inside
// an object, a closing "]" or ">>" that does not match what is open, a
// closer where a dictionary expects a key's value (the reader reads it as
// a null value and stays inside the dictionary), anything but a name where
// it expects a key, or nesting deeper than 100.
func operandRuns(r *run, b []byte, cmap bool) {
	var stack []stackVal
	live := 0
	var dicts []map[string]bool // the names defined in each open dictionary
	var open []byte             // the arrays ('[') and dictionaries ('<') being read
	grow := func(w int) {
		if live += w; live > r.lim.maxOperands {
			fail()
		}
	}
	// expect[i] is true while the dictionary open[i] has read a key and
	// waits for its value
	var expect []bool
	push := func(v stackVal) {
		if k := len(open) - 1; k >= 0 { // part of the object being read
			if open[k] == '<' {
				switch {
				case expect[k]:
					expect[k] = false // the value of the key read
				case v.kind == valName:
					expect[k] = true // a key: its value follows
				default:
					fail() // the reader expects a key; where it resumes is unknown
				}
			}
			stack[len(stack)-1].weight += v.weight
		} else {
			stack = append(stack, v)
		}
		grow(v.weight)
	}
	// pop removes the top value; only a pop that frees it subtracts
	pop := func(frees bool) stackVal {
		if len(stack) == 0 {
			return stackVal{}
		}
		v := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if frees {
			live -= v.weight
		}
		return v
	}
	defined := func(w string) bool {
		for _, d := range dicts {
			if d[w] {
				return true
			}
		}
		return false
	}
	// the CMap callback's state: the count of the open block, and whether
	// it has given up
	n, failed := int64(-1), false
	callback := func(op string) {
		if !cmap {
			for len(stack) > 0 {
				pop(true)
			}
			return
		}
		if failed || !cmapOps[op] {
			return
		}
		switch op {
		case "findresource":
			pop(false)
			pop(false)
			push(stackVal{kind: valFreshDict, weight: 1})
		case "begincmap":
			push(stackVal{kind: valOther, weight: 1})
		case "endcmap":
			pop(false)
		case "begincodespacerange", "beginbfchar", "beginbfrange":
			v := pop(false)
			if v.kind != valInt {
				fail() // a count the model cannot know
			}
			n = v.num
		case "endcodespacerange", "endbfchar", "endbfrange":
			per := int64(2)
			if op == "endbfrange" {
				per = 3
			}
			if n < 0 || n > int64(len(stack))/per {
				failed = true
				return
			}
			for k := int64(0); k < n; k++ {
				if op != "endcodespacerange" {
					for j := int64(0); j < per; j++ {
						pop(true)
					}
					continue
				}
				hi, lo := pop(true), pop(true)
				if hi.kind == valLookup || lo.kind == valLookup {
					fail() // a string the model cannot measure
				}
				hl, ll := hi.num, lo.num
				if hi.kind != valString {
					hl = 0
				}
				if lo.kind != valString {
					ll = 0
				}
				if ll == 0 || ll != hl || ll > 4 {
					failed = true
					return
				}
			}
			n = -1
		case "defineresource":
			pop(false)
			v := pop(false)
			pop(false)
			push(v)
		}
	}
	regular := func(c byte) bool {
		return !isSpace(c) && !strings.ContainsRune("()<>[]{}/%", rune(c))
	}
	unhex := func(c byte) int {
		switch {
		case '0' <= c && c <= '9':
			return int(c - '0')
		case 'a' <= c && c <= 'f':
			return int(c-'a') + 10
		case 'A' <= c && c <= 'F':
			return int(c-'A') + 10
		}
		return -1
	}
	closeAt := func(kind byte) {
		switch {
		case len(open) == 0:
			push(stackVal{weight: 1}) // Interpret pushes a null for a stray closer
		case open[len(open)-1] == kind && !expect[len(open)-1]:
			open, expect = open[:len(open)-1], expect[:len(expect)-1]
		default:
			// a mismatch, or a closer where a dictionary expects a value
			// (the reader takes it as a null value: it does not close)
			fail()
		}
	}
	opening := func(kind byte) {
		push(stackVal{kind: valOther, weight: 1})
		open, expect = append(open, kind), append(expect, false)
		if len(open) > 100 {
			fail()
		}
	}
	// lexErr is a lexer error: at the top level the reader stops reading
	// (the scan returns), inside an object the file fails
	lexErr := func() {
		if len(open) > 0 {
			fail()
		}
	}
	for i := 0; i < len(b); {
		if i&0xffff == 0 {
			r.check()
		}
		c := b[i]
		switch {
		case isSpace(c):
			i++
		case c == '%':
			for i < len(b) && b[i] != '\n' && b[i] != '\r' {
				i++
			}
		case c == '(':
			depth, size := 1, int64(0)
			for i++; i < len(b) && depth > 0; i++ {
				switch b[i] {
				case '(':
					depth++
					size++
				case ')':
					if depth--; depth > 0 {
						size++
					}
				case '\\':
					i++
					if i >= len(b) {
						break
					}
					switch e := b[i]; {
					case e == '\r':
						if i+1 < len(b) && b[i+1] == '\n' {
							i++
						}
					case e == '\n':
					case strings.IndexByte("nrbtf()\\", e) >= 0:
						size++
					case e >= '0' && e <= '7':
						x := int(e - '0')
						for k := 0; k < 2 && i+1 < len(b) && b[i+1] >= '0' && b[i+1] <= '7'; k++ {
							i++
							x = x*8 + int(b[i]-'0')
						}
						if x > 255 {
							lexErr()
							return
						}
						size++
					default: // an invalid escape
						lexErr()
						return
					}
				default:
					size++
				}
			}
			push(stackVal{kind: valString, num: size, weight: 1})
		case c == '<' && i+1 < len(b) && b[i+1] == '<':
			i += 2
			opening('<')
		case c == '>' && i+1 < len(b) && b[i+1] == '>':
			i += 2
			closeAt('<')
		case c == '<':
			digits := 0
			for i++; i < len(b) && b[i] != '>'; i++ {
				if isSpace(b[i]) {
					continue
				}
				if unhex(b[i]) < 0 {
					lexErr()
					return
				}
				digits++
			}
			if digits%2 != 0 && i < len(b) {
				lexErr()
				return
			}
			i++
			push(stackVal{kind: valString, num: int64(digits / 2), weight: 1})
		case c == '[':
			i++
			opening('[')
		case c == ']':
			i++
			closeAt('[')
		case c == ')', c == '>': // the reader's "unexpected delimiter"
			lexErr()
			return
		case c == '/':
			for i++; i < len(b) && regular(b[i]); i++ {
				if b[i] == '#' {
					if i+2 >= len(b) || unhex(b[i+1]) < 0 || unhex(b[i+2]) < 0 {
						lexErr()
						return
					}
					i += 2
				}
			}
			push(stackVal{kind: valName, weight: 1})
			if cmap && len(open) == 0 {
				stack[len(stack)-1].num = int64(i) // where the name ends, for def
			}
		default: // a word ('{' and '}' are words of one character)
			j := i + 1
			if c != '{' && c != '}' {
				for j < len(b) && regular(b[j]) {
					j++
				}
			}
			tok := string(b[i:j])
			i = j
			switch {
			case tok == "true", tok == "false", tok == "null":
				push(stackVal{weight: 1})
				continue
			case isInteger(tok):
				x, err := strconv.ParseInt(tok, 10, 64)
				if err != nil {
					lexErr()
					return
				}
				push(stackVal{kind: valInt, num: x, weight: 1})
				continue
			case isReal(tok):
				if _, err := strconv.ParseFloat(tok, 64); err != nil {
					lexErr()
					return
				}
				push(stackVal{weight: 1})
				continue
			case len(open) > 0:
				fail() // the reader cannot read a keyword inside an object
			}
			switch tok {
			case "dict", "currentdict", "begin", "end", "def", "pop":
				if !cmap {
					fail() // no PDF content operator
				}
			}
			switch {
			case tok == "dict":
				pop(false)
				push(stackVal{kind: valFreshDict, weight: 1})
			case tok == "currentdict":
				if len(dicts) == 0 {
					return // the reader panics: nothing more is read
				}
				push(stackVal{kind: valOther, weight: 1})
			case tok == "begin":
				if pop(false).kind != valFreshDict {
					fail()
				}
				if dicts = append(dicts, map[string]bool{}); len(dicts) > 32 {
					fail()
				}
			case tok == "end":
				if len(dicts) == 0 {
					return // the reader panics: nothing more is read
				}
				dicts = dicts[:len(dicts)-1]
			case tok == "def":
				v := pop(false)
				if len(dicts) == 0 {
					continue // the reader drops the value
				}
				k := pop(false)
				if v.kind == valLookup || k.kind != valName {
					fail()
				}
				name := decodeName(b, k.num)
				if cmapOps[name] {
					fail()
				}
				dicts[len(dicts)-1][name] = true
			case tok == "pop":
				pop(false)
			case defined(tok):
				push(stackVal{kind: valLookup, weight: 1})
			default:
				callback(tok)
			}
		}
	}
}

// decodeName returns the name (#xx decoded) that ends at end in b, which
// the scan has checked.
func decodeName(b []byte, end int64) string {
	start := bytes.LastIndexByte(b[:end], '/') + 1
	var nm []byte
	for i := start; i < int(end); i++ {
		if b[i] == '#' && i+2 < int(end) {
			nm = append(nm, byte(hexVal(b[i+1])<<4|hexVal(b[i+2])))
			i += 2
			continue
		}
		nm = append(nm, b[i])
	}
	return string(nm)
}

func hexVal(c byte) int {
	switch {
	case c >= 'a':
		return int(c-'a') + 10
	case c >= 'A':
		return int(c-'A') + 10
	}
	return int(c - '0')
}

// isInteger and isReal classify a word as the reader does.
func isInteger(s string) bool {
	if s != "" && (s[0] == '+' || s[0] == '-') {
		s = s[1:]
	}
	return s != "" && strings.Trim(s, "0123456789") == ""
}

func isReal(s string) bool {
	if s != "" && (s[0] == '+' || s[0] == '-') {
		s = s[1:]
	}
	return s != "" && strings.Count(s, ".") == 1 && strings.Trim(s, "0123456789.") == ""
}

// fontEnc is a font's decoder and the cost of decoding one byte with it
// (the reader scans the whole map for every code).
type fontEnc struct {
	enc  pdf.TextEncoding
	cost int64
	// the widths of a Type0 font with Identity-H/V codes (code = CID), from
	// its CIDFont's /W and /DW; cid is nil for other fonts
	cid map[int]float64
	dw  float64
}

// maxCIDWidths caps the widths read from one CIDFont's /W.
const maxCIDWidths = 65536

// cidWidths reads /W and /DW of a Type0 font's descendant CIDFont.
func (d *pdfDoc) cidWidths(v pdf.Value, fe *fontEnc) {
	switch v.Key("Encoding").Name() {
	case "Identity-H", "Identity-V":
	default:
		return
	}
	cf := v.Key("DescendantFonts").Index(0)
	fe.cid, fe.dw = map[int]float64{}, 1000
	if dw := cf.Key("DW"); dw.Kind() == pdf.Integer || dw.Kind() == pdf.Real {
		fe.dw = finite(dw.Float64())
	}
	w := cf.Key("W")
	if w.Kind() != pdf.Array || w.Len() > 100000 {
		return
	}
	for i := 0; i+1 < w.Len() && len(fe.cid) < maxCIDWidths; {
		d.r.check()
		c := int(w.Index(i).Int64())
		if c < 0 || c > 0xffff {
			return
		}
		if a := w.Index(i + 1); a.Kind() == pdf.Array {
			for j := 0; j < a.Len() && c+j <= 0xffff && len(fe.cid) < maxCIDWidths; j++ {
				d.r.check()
				fe.cid[c+j] = finite(a.Index(j).Float64())
			}
			i += 2
			continue
		}
		if i+2 >= w.Len() {
			return
		}
		last, width := int(w.Index(i+1).Int64()), finite(w.Index(i+2).Float64())
		for g := c; g <= last && g <= 0xffff && len(fe.cid) < maxCIDWidths; g++ {
			d.r.check()
			fe.cid[g] = width
		}
		i += 3
	}
	fe.cost += int64(len(fe.cid)) / 64
}

// font returns the decoder of a font dictionary (cached by its
// description), measuring its ToUnicode CMap first.
func (d *pdfDoc) font(v pdf.Value) fontEnc {
	key := v.String()
	if fe, ok := d.fonts[key]; ok {
		return fe
	}
	var fe fontEnc
	func() {
		defer func() {
			if p := recover(); p != nil {
				if _, ours := p.(*stop); ours {
					panic(p)
				}
				fe = fontEnc{}
			}
		}()
		fe.cost = 1
		if tu := v.Key("ToUnicode"); tu.Kind() == pdf.Stream {
			// the reader decodes it again for every font that names it,
			// so every decode after the measuring one counts too
			info, fresh := d.measureOnce(tu, true)
			if !info.ok {
				return
			}
			if !fresh {
				if d.r.decoded += info.size; d.r.decoded > d.r.lim.maxStreams {
					fail()
				}
			}
			fe.cost += info.size / 8
		}
		if diff := v.Key("Encoding").Key("Differences"); diff.Kind() == pdf.Array {
			fe.cost += int64(diff.Len())
		}
		if v.Key("Subtype").Name() == "Type0" {
			d.cidWidths(v, &fe)
		}
		f := &pdf.Font{V: v}
		fe.enc = f.Encoder()
	}()
	if len(d.fonts) < 1000 {
		d.fonts[key] = fe
	}
	return fe
}

// matrix is a PDF transformation [a b c d e f].
type matrix [6]float64

var identity = matrix{1, 0, 0, 1, 0, 0}

// mul returns m × n (m applied first).
func (m matrix) mul(n matrix) matrix {
	return matrix{
		m[0]*n[0] + m[1]*n[2], m[0]*n[1] + m[1]*n[3],
		m[2]*n[0] + m[3]*n[2], m[2]*n[1] + m[3]*n[3],
		m[4]*n[0] + m[5]*n[2] + n[4], m[4]*n[1] + m[5]*n[3] + n[5],
	}
}

func finite(f float64) float64 {
	if math.IsNaN(f) || math.IsInf(f, 0) || math.Abs(f) > 1e9 {
		return 0
	}
	return f
}

func matrixOf(args []pdf.Value) (matrix, bool) {
	if len(args) != 6 {
		return identity, false
	}
	var m matrix
	for i, a := range args {
		m[i] = finite(a.Float64())
	}
	return m, true
}

// piece is one shown string, in device space.
type piece struct {
	text       string
	x, y, endX float64
	size       float64
}

// textState is the interpreter's state for one content stream.
type textState struct {
	d              *pdfDoc
	ctm            matrix
	stack          []matrix
	tm, tlm        matrix
	size, leading  float64
	charSp, wordSp float64
	scale          float64
	font           fontEnc
	twoByte        bool
	widths         []float64
	firstChar      int
	res            pdf.Value
	fonts          pdf.Value
	xobjects       pdf.Value
	pieces         *[]piece
	depth          int
}

// page returns the paragraphs of a page.
func (d *pdfDoc) page(p pdf.Value) (paras []string) {
	var pieces []piece
	func() {
		defer func() {
			if x := recover(); x != nil {
				if _, ours := x.(*stop); ours {
					panic(x)
				}
				// a malformed page keeps the text read so far
			}
		}()
		res := inherited(p, "Resources")
		d.content(p.Key("Contents"), res, identity, &pieces, 0)
	}()
	return paragraphs(pieces)
}

// inherited looks a key up through the Parent chain (bounded).
func inherited(p pdf.Value, key string) pdf.Value {
	for i := 0; i < 64 && p.Kind() == pdf.Dict; i++ {
		if v := p.Key(key); !v.IsNull() {
			return v
		}
		p = p.Key("Parent")
	}
	return pdf.Value{}
}

// content interprets a content stream (or an array of them) with resources.
func (d *pdfDoc) content(strm, res pdf.Value, ctm matrix, pieces *[]piece, depth int) {
	var parts []pdf.Value
	switch strm.Kind() {
	case pdf.Stream:
		parts = []pdf.Value{strm}
	case pdf.Array:
		if strm.Len() > 10000 {
			fail()
		}
		for i := 0; i < strm.Len(); i++ {
			d.r.check()
			parts = append(parts, strm.Index(i))
		}
	default:
		return
	}
	// The reader runs the parts of an array as one stream (an
	// io.MultiReader, no separator), so a part may end inside a token,
	// string or comment that the next one continues: the operand runs are
	// measured on the joined bytes, exactly what the reader reads, which
	// may be at most maxStream. Every interpretation counts its size (a
	// form drawn again counts again; the first time, the measuring decode
	// counted it). A part that cannot be decoded is skipped and the others
	// are run one by one, each its own stream (each was measured alone).
	var good []pdf.Value
	for _, p := range parts {
		d.r.check()
		info, fresh := d.measureOnce(p, false)
		if !info.ok {
			continue
		}
		good = append(good, p)
		if !fresh {
			d.r.decoded += info.size
		}
		if d.r.decoded > d.r.lim.maxStreams {
			fail()
		}
	}
	if len(good) > 1 && len(good) == len(parts) {
		d.joinedRuns(good)
	}
	if len(good) == 0 {
		return
	}
	st := &textState{d: d, ctm: ctm, tm: identity, tlm: identity, scale: 1, res: res, fonts: res.Key("Font"), xobjects: res.Key("XObject"), pieces: pieces, depth: depth}
	run := []pdf.Value{strm}
	if len(good) < len(parts) {
		run = good
	}
	for _, strm := range run {
		d.interpret(strm, st)
	}
}

// interpret runs one content stream (or an array of them) through st.
func (d *pdfDoc) interpret(strm pdf.Value, st *textState) {
	pdf.Interpret(strm, func(stk *pdf.Stack, op string) {
		d.r.check()
		n := stk.Len()
		if n > 64 {
			n = 64
		}
		args := make([]pdf.Value, n)
		for i := n - 1; i >= 0; i-- {
			args[i] = stk.Pop()
		}
		for stk.Len() > 0 {
			stk.Pop()
		}
		st.op(op, args)
	})
}

func (st *textState) op(op string, args []pdf.Value) {
	num := func(i int) float64 {
		if i < len(args) {
			return finite(args[i].Float64())
		}
		return 0
	}
	switch op {
	case "q":
		if len(st.stack) < 64 {
			st.stack = append(st.stack, st.ctm)
		}
	case "Q":
		if len(st.stack) > 0 {
			st.ctm = st.stack[len(st.stack)-1]
			st.stack = st.stack[:len(st.stack)-1]
		}
	case "cm":
		if m, ok := matrixOf(args); ok {
			st.ctm = m.mul(st.ctm)
		}
	case "BT":
		st.tm, st.tlm = identity, identity
	case "Tf":
		if len(args) == 2 {
			st.size = num(1)
			st.setFont(args[0].Name())
		}
	case "Tc":
		st.charSp = num(0)
	case "Tw":
		st.wordSp = num(0)
	case "Tz":
		st.scale = num(0) / 100
	case "TL":
		st.leading = num(0)
	case "Td":
		st.move(num(0), num(1))
	case "TD":
		st.leading = -num(1)
		st.move(num(0), num(1))
	case "Tm":
		if m, ok := matrixOf(args); ok {
			st.tm, st.tlm = m, m
		}
	case "T*":
		st.move(0, -st.leading)
	case "Tj":
		if len(args) == 1 {
			st.show(args[0].RawString())
		}
	case "'":
		if len(args) == 1 {
			st.move(0, -st.leading)
			st.show(args[0].RawString())
		}
	case "\"":
		if len(args) == 3 {
			st.wordSp, st.charSp = num(0), num(1)
			st.move(0, -st.leading)
			st.show(args[2].RawString())
		}
	case "TJ":
		if len(args) == 1 && args[0].Kind() == pdf.Array {
			a := args[0]
			for i := 0; i < a.Len() && i < 100000; i++ {
				st.d.r.check()
				v := a.Index(i)
				if v.Kind() == pdf.String {
					st.show(v.RawString())
				} else {
					st.advance(-finite(v.Float64()) / 1000 * st.size * st.scale)
				}
			}
		}
	case "Do":
		if len(args) == 1 && st.depth < maxFormDepth {
			x := st.xobjects.Key(args[0].Name())
			if x.Kind() == pdf.Stream && x.Key("Subtype").Name() == "Form" {
				m := identity
				if mv := x.Key("Matrix"); mv.Kind() == pdf.Array && mv.Len() == 6 {
					vals := make([]pdf.Value, 6)
					for i := range vals {
						vals[i] = mv.Index(i)
					}
					m, _ = matrixOf(vals)
				}
				res := x.Key("Resources")
				if res.Kind() != pdf.Dict {
					res = st.res // a form without resources uses its parent's
				}
				st.d.content(x, res, m.mul(st.ctm), st.pieces, st.depth+1)
			}
		}
	}
}

func (st *textState) move(tx, ty float64) {
	st.tlm = matrix{1, 0, 0, 1, tx, ty}.mul(st.tlm)
	st.tm = st.tlm
}

func (st *textState) advance(tx float64) {
	st.tm = matrix{1, 0, 0, 1, tx, 0}.mul(st.tm)
}

func (st *textState) setFont(name string) {
	st.font, st.twoByte, st.widths, st.firstChar = fontEnc{}, false, nil, 0
	v := st.fonts.Key(name)
	if v.Kind() != pdf.Dict {
		return
	}
	st.font = st.d.font(v)
	st.twoByte = v.Key("Subtype").Name() == "Type0"
	if w := v.Key("Widths"); w.Kind() == pdf.Array && w.Len() <= 4096 {
		st.firstChar = int(v.Key("FirstChar").Int64())
		st.widths = make([]float64, w.Len())
		for i := range st.widths {
			st.d.r.check()
			st.widths[i] = finite(w.Index(i).Float64())
		}
	}
}

// width returns the advance of raw in unscaled text space.
func (st *textState) width(raw string) float64 {
	if st.twoByte {
		if st.font.cid == nil {
			return float64(len(raw)/2) * (st.size + st.charSp) * st.scale
		}
		var w float64
		for i := 0; i+1 < len(raw); i += 2 {
			g, ok := st.font.cid[int(raw[i])<<8|int(raw[i+1])]
			if !ok || g <= 0 {
				g = st.font.dw
			}
			w += g/1000*st.size + st.charSp
		}
		return w * st.scale
	}
	var w float64
	for i := 0; i < len(raw); i++ {
		g := 500.0
		if j := int(raw[i]) - st.firstChar; j >= 0 && j < len(st.widths) && st.widths[j] > 0 {
			g = st.widths[j]
		}
		w += g/1000*st.size + st.charSp
		if raw[i] == ' ' {
			w += st.wordSp
		}
	}
	return w * st.scale
}

func (st *textState) show(raw string) {
	if raw == "" {
		return
	}
	if st.font.enc == nil {
		// no font, or one the reader could not resolve: the bytes have no
		// known meaning, so they are not text (and no text layer)
		st.advance(st.width(raw))
		return
	}
	text := raw
	{
		st.d.work += int64(len(raw)) * st.font.cost
		if st.d.work > st.d.r.lim.maxDecodeWork {
			fail()
		}
		// in chunks, so a slow map cannot outlive the deadline
		var b strings.Builder
		for rest := raw; len(rest) > 0; {
			st.d.r.check()
			n := min(len(rest), 4096)
			b.WriteString(st.font.enc.Decode(rest[:n]))
			rest = rest[n:]
		}
		text = b.String()
	}
	if !utf8.ValidString(text) {
		text = strings.ToValidUTF8(text, "")
	}
	m := st.tm.mul(st.ctm)
	size := math.Abs(st.size) * math.Hypot(m[2], m[3])
	x, y := m[4], m[5]
	st.advance(st.width(raw))
	end := st.tm.mul(st.ctm)
	st.d.text += int64(len(text))
	if len(*st.pieces) < 1_000_000 && st.d.text <= 16<<20 {
		*st.pieces = append(*st.pieces, piece{text: text, x: x, y: y, endX: end[4], size: size})
	}
}

// hyphenated reports text that ends in "-" right after a letter.
func hyphenated(s string) bool {
	rest, ok := strings.CutSuffix(s, "-")
	if !ok {
		return false
	}
	r, _ := utf8.DecodeLastRuneInString(rest)
	return unicode.IsLetter(r)
}

// paragraphs joins pieces into lines (same baseline) and lines into
// paragraphs (normal line spacing); it does not guess headings or tables.
func paragraphs(pieces []piece) []string {
	type line struct {
		text    strings.Builder
		y, size float64
		endX    float64
	}
	var lines []*line
	var cur *line
	for _, p := range pieces {
		size := max(p.size, 1)
		if cur != nil && math.Abs(p.y-cur.y) <= 0.5*max(size, cur.size) {
			s := cur.text.String()
			if gap := p.x - cur.endX; gap > 0.2*size && s != "" && !strings.HasSuffix(s, " ") && !strings.HasPrefix(p.text, " ") {
				cur.text.WriteByte(' ')
			}
			cur.text.WriteString(p.text)
			cur.endX = p.endX
			cur.size = max(cur.size, size)
			continue
		}
		cur = &line{y: p.y, size: size, endX: p.endX}
		cur.text.WriteString(p.text)
		lines = append(lines, cur)
	}
	var out []string
	var para strings.Builder
	var prev *line
	flush := func() {
		if s := strings.TrimSpace(para.String()); s != "" {
			out = append(out, s)
		}
		para.Reset()
	}
	for _, l := range lines {
		t := strings.TrimSpace(strings.Join(strings.Fields(l.text.String()), " "))
		if t == "" {
			continue
		}
		if prev != nil {
			if math.Abs(prev.y-l.y) > 1.6*max(prev.size, l.size) {
				flush()
			} else if s := para.String(); hyphenated(s) {
				// a hyphenated line break: join without a space
			} else {
				para.WriteByte(' ')
			}
		}
		para.WriteString(t)
		prev = l
	}
	flush()
	return out
}
