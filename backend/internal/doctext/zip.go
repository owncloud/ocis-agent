package doctext

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"io"
	"path"
	"strings"
)

// zipDoc is an opened zip package. Part names are matched case-insensitively
// (OOXML part names are case-insensitive).
type zipDoc struct {
	r     *run
	files map[string]*zip.File
}

func (r *run) openZip(data []byte) *zipDoc {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil || len(zr.File) > r.lim.maxEntries {
		fail()
	}
	z := &zipDoc{r: r, files: make(map[string]*zip.File, len(zr.File))}
	for _, f := range zr.File {
		k := strings.ToLower(strings.TrimPrefix(f.Name, "/"))
		if _, dup := z.files[k]; !dup {
			z.files[k] = f
		}
	}
	return z
}

func (z *zipDoc) file(name string) *zip.File {
	return z.files[strings.ToLower(strings.TrimPrefix(name, "/"))]
}

// countingReader counts the uncompressed bytes of one entry against the
// entry and the total cap and fails past either.
type countingReader struct {
	r    *run
	src  io.Reader
	n    int64
	maxN int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	c.r.check()
	n, err := c.src.Read(p)
	c.n += int64(n)
	c.r.unzipped += int64(n)
	if c.n > c.maxN || c.r.unzipped > c.r.lim.maxUnzipped {
		fail()
	}
	return n, err
}

// open returns a capped reader of the entry, or nil if there is none.
func (z *zipDoc) open(name string) io.ReadCloser {
	f := z.file(name)
	if f == nil {
		return nil
	}
	rc, err := f.Open()
	if err != nil {
		fail()
	}
	return struct {
		io.Reader
		io.Closer
	}{&countingReader{r: z.r, src: rc, maxN: z.r.lim.maxEntryBytes}, rc}
}

// read returns the whole entry, or nil if there is none.
func (z *zipDoc) read(name string) []byte {
	rc := z.open(name)
	if rc == nil {
		return nil
	}
	defer rc.Close()
	b, err := io.ReadAll(rc)
	if err != nil {
		fail()
	}
	return b
}

// xml returns a capped XML stream of the entry, or nil if there is none.
func (z *zipDoc) xml(name string) *xmlStream {
	rc := z.open(name)
	if rc == nil {
		return nil
	}
	return newXMLStream(z.r, rc)
}

// tree parses a whole (small) entry into a node, or returns nil.
func (z *zipDoc) tree(name string) *node {
	x := z.xml(name)
	if x == nil {
		return nil
	}
	return x.root()
}

// rel is one OOXML relationship.
type rel struct{ id, typ, target string }

// rels reads the relationships of a part ("" for the package) with targets
// resolved to part names. External targets are dropped.
func (z *zipDoc) rels(part string) []rel {
	dir, base := path.Split(part)
	n := z.tree(dir + "_rels/" + base + ".rels")
	if n == nil {
		return nil
	}
	var out []rel
	for _, c := range n.kids {
		if c.name.Local != "Relationship" || strings.EqualFold(c.attr("TargetMode"), "External") {
			continue
		}
		t := c.attr("Target")
		if strings.HasPrefix(t, "/") {
			t = strings.TrimPrefix(path.Clean(t), "/")
		} else {
			t = strings.TrimPrefix(path.Clean("/"+dir+t), "/")
		}
		out = append(out, rel{id: c.attr("Id"), typ: c.attr("Type"), target: t})
	}
	return out
}

// relTarget returns the target of the relationship with id, or "".
func relTarget(rs []rel, id string) string {
	for _, r := range rs {
		if r.id == id {
			return r.target
		}
	}
	return ""
}

// relOfType returns the first target whose type ends in suffix, or "".
func relOfType(rs []rel, suffix string) string {
	for _, r := range rs {
		if strings.HasSuffix(r.typ, suffix) {
			return r.target
		}
	}
	return ""
}

// mainPart returns the OOXML main part (officeDocument relationship), with
// the standard part names as a fallback.
func (z *zipDoc) mainPart() string {
	if t := relOfType(z.rels(""), "/officeDocument"); t != "" && z.file(t) != nil {
		return strings.ToLower(t)
	}
	for _, p := range []string{"word/document.xml", "xl/workbook.xml", "ppt/presentation.xml"} {
		if z.file(p) != nil {
			return p
		}
	}
	return ""
}

// --- capped XML ---

// text is character data (a copy).
type text string

// xmlStream reads tokens under the depth and the document's token cap.
type xmlStream struct {
	r     *run
	d     *xml.Decoder
	depth int
}

func newXMLStream(r *run, src io.Reader) *xmlStream {
	d := xml.NewDecoder(src)
	d.Strict = true
	return &xmlStream{r: r, d: d}
}

// next returns the next start element, end element or text, or nil at the
// end of the input. Malformed XML fails.
func (x *xmlStream) next() xml.Token {
	for {
		x.r.check()
		tok, err := x.d.Token()
		if err == io.EOF {
			if x.depth != 0 {
				fail()
			}
			return nil
		}
		if err != nil {
			fail()
		}
		x.r.tokens++
		if x.r.tokens > x.r.lim.maxTokens {
			fail()
		}
		switch t := tok.(type) {
		case xml.StartElement:
			x.depth++
			if x.depth > x.r.lim.maxDepth {
				fail()
			}
			return t.Copy()
		case xml.EndElement:
			x.depth--
			return t
		case xml.CharData:
			return text(t)
		}
	}
}

// node is an element held in memory; text nodes have an empty name.
type node struct {
	name  xml.Name
	attrs []xml.Attr
	kids  []*node
	text  string
}

// subtree reads the element started by start (already consumed) up to its
// end into a node, under the node cap.
func (x *xmlStream) subtree(start xml.StartElement) *node {
	root := &node{name: start.Name, attrs: start.Attr}
	stack := []*node{root}
	count := 1
	for len(stack) > 0 {
		tok := x.next()
		if tok == nil {
			fail()
		}
		top := stack[len(stack)-1]
		switch t := tok.(type) {
		case xml.StartElement:
			n := &node{name: t.Name, attrs: t.Attr}
			top.kids = append(top.kids, n)
			stack = append(stack, n)
			count++
		case xml.EndElement:
			stack = stack[:len(stack)-1]
		case text:
			top.kids = append(top.kids, &node{text: string(t)})
			count++
		}
		if count > x.r.lim.maxNodes {
			fail()
		}
	}
	return root
}

// root reads the whole document into a node.
func (x *xmlStream) root() *node {
	for {
		tok := x.next()
		if tok == nil {
			fail()
		}
		if s, ok := tok.(xml.StartElement); ok {
			return x.subtree(s)
		}
	}
}

// skip consumes the rest of the element whose start was just read.
func (x *xmlStream) skip() {
	for depth := 1; depth > 0; {
		switch x.next().(type) {
		case nil:
			fail()
		case xml.StartElement:
			depth++
		case xml.EndElement:
			depth--
		}
	}
}

// attr returns the value of the first attribute with this local name.
func (n *node) attr(local string) string {
	for _, a := range n.attrs {
		if a.Name.Local == local {
			return a.Value
		}
	}
	return ""
}

// attrNS returns the attribute with this local name in a namespace ending
// in nsSuffix.
func (n *node) attrNS(nsSuffix, local string) string {
	for _, a := range n.attrs {
		if a.Name.Local == local && strings.HasSuffix(a.Name.Space, nsSuffix) {
			return a.Value
		}
	}
	return ""
}

func startAttr(s xml.StartElement, local string) string {
	return (&node{attrs: s.Attr}).attr(local)
}

// child returns the first child element with this local name.
func (n *node) child(local string) *node {
	for _, c := range n.kids {
		if c.name.Local == local {
			return c
		}
	}
	return nil
}

// find returns the first descendant (depth first) with this local name.
func (n *node) find(local string) *node {
	for _, c := range n.kids {
		if c.name.Local == local {
			return c
		}
		if f := c.find(local); f != nil {
			return f
		}
	}
	return nil
}

// isFallback reports an mc:Fallback element, which repeats its mc:Choice.
func isFallback(name xml.Name) bool {
	return name.Local == "Fallback" && strings.Contains(name.Space, "markup-compatibility")
}

// allText concatenates the text below n, skipping mc:Fallback copies.
func (n *node) allText() string {
	var b strings.Builder
	var walk func(*node)
	walk = func(m *node) {
		if m.name.Local == "" {
			b.WriteString(m.text)
			return
		}
		if isFallback(m.name) {
			return
		}
		for _, c := range m.kids {
			walk(c)
		}
	}
	walk(n)
	return b.String()
}
