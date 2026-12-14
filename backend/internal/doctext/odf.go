package doctext

import (
	"bufio"
	"bytes"
	"encoding/xml"
	"io"
	"regexp"
	"strconv"
	"strings"
)

func init() {
	converters[FormatODT] = func(r *run, data []byte) { convertODF(r, data, "text") }
	converters[FormatODS] = func(r *run, data []byte) { convertODF(r, data, "spreadsheet") }
	converters[FormatODP] = func(r *run, data []byte) { convertODF(r, data, "presentation") }
}

// odf holds the styles of an OpenDocument package.
type odf struct {
	r        *run
	bold     map[string]bool
	italic   map[string]bool
	parent   map[string]string
	numbered map[string]map[int]bool // list style -> level (1-based) -> numbered
}

func convertODF(r *run, data []byte, body string) {
	z := r.openZip(data)
	if m := z.tree("META-INF/manifest.xml"); m != nil && m.find("encryption-data") != nil {
		fail() // encrypted (password protected)
	}
	o := &odf{r: r, bold: map[string]bool{}, italic: map[string]bool{}, parent: map[string]string{}, numbered: map[string]map[int]bool{}}
	if s := z.xml("styles.xml"); s != nil {
		for {
			tok := s.next()
			if tok == nil {
				break
			}
			if st, ok := tok.(xml.StartElement); ok && (st.Name.Local == "styles" || st.Name.Local == "automatic-styles") {
				o.readStyles(s.subtree(st))
			}
		}
	}
	x := z.xml("content.xml")
	if x == nil {
		fail()
	}
	seen := false
	for {
		tok := x.next()
		if tok == nil {
			break
		}
		st, ok := tok.(xml.StartElement)
		if !ok {
			continue
		}
		switch st.Name.Local {
		case "automatic-styles":
			o.readStyles(x.subtree(st))
		case "font-face-decls", "scripts", "forms", "tracked-changes", "sequence-decls", "variable-decls", "user-field-decls", "calculation-settings", "named-expressions", "database-ranges":
			x.skip()
		case body:
			if st.Name.Space == nsOffice {
				seen = true
				switch body {
				case "text":
					o.text(x)
				case "spreadsheet":
					o.r.tables = min(countSheets(o.r, z), o.r.lim.maxSheets)
					o.spreadsheet(x)
				case "presentation":
					o.presentation(x)
				}
			}
		}
	}
	if !seen {
		fail()
	}
}

const (
	nsOffice = "urn:oasis:names:tc:opendocument:xmlns:office:1.0"
	nsTable  = "urn:oasis:names:tc:opendocument:xmlns:table:1.0"
	nsDraw   = "urn:oasis:names:tc:opendocument:xmlns:drawing:1.0"
)

func (o *odf) readStyles(n *node) {
	for _, s := range n.kids {
		name := s.attr("name")
		switch s.name.Local {
		case "style":
			if p := s.attr("parent-style-name"); p != "" {
				o.parent[name] = p
			}
			if tp := s.child("text-properties"); tp != nil {
				if w := tp.attr("font-weight"); w != "" {
					o.bold[name] = w == "bold" || (len(w) == 3 && w >= "600")
				}
				if f := tp.attr("font-style"); f != "" {
					o.italic[name] = f == "italic" || f == "oblique"
				}
			}
		case "list-style":
			lv := map[int]bool{}
			for _, l := range s.kids {
				level := atoiOr(l.attr("level"), 0)
				switch l.name.Local {
				case "list-level-style-number":
					lv[level] = l.attr("num-format") != ""
				case "list-level-style-bullet", "list-level-style-image":
					lv[level] = false
				}
			}
			o.numbered[name] = lv
		}
	}
}

// styled resolves a text style property through the parent chain.
func (o *odf) styled(m map[string]bool, style string) (bool, bool) {
	for i := 0; i < 16 && style != ""; i++ {
		if v, ok := m[style]; ok {
			return v, true
		}
		style = o.parent[style]
	}
	return false, false
}

// spans collects the formatted text of a paragraph or heading.
func (o *odf) spans(n *node, out *[]span, bold, italic bool) {
	for _, c := range n.kids {
		if c.name.Local == "" {
			// XML whitespace collapses; text:s, text:tab and text:line-break are explicit
			t := collapseWS(c.text)
			*out = append(*out, span{text: t, bold: bold, italic: italic})
			continue
		}
		switch c.name.Local {
		case "s":
			*out = append(*out, span{text: strings.Repeat(" ", min(max(atoiOr(c.attr("c"), 1), 1), 100)), bold: bold, italic: italic})
		case "tab":
			*out = append(*out, span{text: "\t", bold: bold, italic: italic})
		case "line-break":
			*out = append(*out, span{text: "\n", bold: bold, italic: italic})
		case "note", "annotation", "annotation-end", "frame", "tracked-changes", "change", "change-start", "change-end":
			// notes, comments, drawings and change marks are not body text
		case "span", "a", "meta", "ruby", "ruby-base":
			b, i := bold, italic
			if st := c.attr("style-name"); st != "" {
				if v, ok := o.styled(o.bold, st); ok {
					b = v
				}
				if v, ok := o.styled(o.italic, st); ok {
					i = v
				}
			}
			o.spans(c, out, b, i)
		default:
			o.spans(c, out, bold, italic)
		}
	}
}

// collapseWS turns every run of XML whitespace into one space.
func collapseWS(s string) string {
	var b strings.Builder
	space := false
	for _, r := range s {
		if r == ' ' || r == '\t' || r == '\n' || r == '\r' {
			space = true
			continue
		}
		if space {
			b.WriteByte(' ')
			space = false
		}
		b.WriteRune(r)
	}
	if space {
		b.WriteByte(' ')
	}
	return b.String()
}

func spansText(spans []span) string {
	var b strings.Builder
	for _, s := range spans {
		b.WriteString(s.text)
	}
	return b.String()
}

// paragraphSpans returns the spans of a text:p or text:h with the
// paragraph style's own bold and italic as the base.
func (o *odf) paragraphSpans(p *node) []span {
	b, _ := o.styled(o.bold, p.attr("style-name"))
	i, _ := o.styled(o.italic, p.attr("style-name"))
	var spans []span
	o.spans(p, &spans, b, i)
	return spans
}

// block renders a text:p, text:h or text:list held in memory.
func (o *odf) block(n *node) {
	o.r.check()
	switch n.name.Local {
	case "h":
		if s := spansText(o.paragraphSpans(n)); strings.TrimSpace(s) != "" {
			o.r.w.heading(atoiOr(n.attrNS(":text:1.0", "outline-level"), 1), escapeInline(cleanText(s)))
		}
		o.frames(n)
	case "p":
		spans := o.paragraphSpans(n)
		if strings.TrimSpace(spansText(spans)) != "" {
			o.r.w.block(blockLines(mdSpans(spans)))
		}
		o.frames(n)
	case "list":
		o.list(n, n.attr("style-name"), 0, false)
	case "numbered-paragraph":
		o.numberedParagraph(n)
	case "table":
		t := newTableBuilder(o.r)
		o.tableRows(n, t)
		o.r.w.block(t.markdown())
	case "section", "index-body", "index-title", "table-of-content", "alphabetical-index", "illustration-index", "bibliography", "user-index", "object-index", "table-index", "frame", "text-box":
		for _, c := range n.kids {
			o.block(c)
		}
	}
}

// frames writes the text boxes inside a paragraph or heading (frames
// anchored to it; spans leaves them out) as blocks after it.
func (o *odf) frames(n *node) {
	for _, c := range n.kids {
		switch c.name.Local {
		case "frame":
			o.block(c)
		case "", "note", "annotation", "tracked-changes", "change", "p", "h":
		default:
			o.frames(c)
		}
	}
}

// list renders a text:list; bulletsOnly forces "-" markers (slides).
func (o *odf) list(n *node, style string, level int, bulletsOnly bool) {
	if s := n.attr("style-name"); s != "" {
		style = s
	}
	marker := "-"
	if !bulletsOnly && o.numbered[style][level+1] {
		marker = "1."
	}
	indent := strings.Repeat("   ", min(level, 8))
	for _, item := range n.kids {
		if item.name.Local != "list-item" && item.name.Local != "list-header" {
			continue
		}
		var parts []string
		var boxed []*node // paragraphs whose text boxes follow the item
		flush := func() {
			if len(parts) > 0 {
				o.r.w.item(indent + marker + " " + escapeLineStart(oneLine(strings.Join(parts, " "))))
				parts = nil
			}
			for _, p := range boxed {
				o.frames(p)
			}
			boxed = nil
		}
		for _, c := range item.kids {
			switch c.name.Local {
			case "p", "h":
				if md := mdSpans(o.paragraphSpans(c)); strings.TrimSpace(md) != "" {
					parts = append(parts, md)
				}
				boxed = append(boxed, c)
			case "list":
				flush()
				o.list(c, style, level+1, bulletsOnly)
			}
		}
		flush()
	}
}

// numberedParagraph renders a text:numbered-paragraph (a paragraph or
// heading with its own list number) as a list item at its text:level; the
// generated text:number label is left out, like a list's.
func (o *odf) numberedParagraph(n *node) {
	level := min(max(atoiOr(n.attrNS(":text:1.0", "level"), 1), 1), 9) - 1
	marker := "-"
	if o.numbered[n.attr("style-name")][level+1] {
		marker = "1."
	}
	var parts []string
	for _, c := range n.kids {
		if c.name.Local == "p" || c.name.Local == "h" {
			if md := mdSpans(o.paragraphSpans(c)); strings.TrimSpace(md) != "" {
				parts = append(parts, md)
			}
		}
	}
	if len(parts) > 0 {
		o.r.w.item(strings.Repeat("   ", min(level, 8)) + marker + " " + escapeLineStart(oneLine(strings.Join(parts, " "))))
	}
	for _, c := range n.kids {
		if c.name.Local == "p" || c.name.Local == "h" {
			o.frames(c)
		}
	}
}

// repeat reads a number-*-repeated attribute (at least 1).
func repeat(n *node, attr string) int64 {
	v, err := strconv.ParseInt(n.attr(attr), 10, 64)
	if err != nil || v < 1 {
		return 1
	}
	return min(v, 1<<24)
}

// cellText joins the paragraphs of a table cell, falling back to its
// office:value.
func (o *odf) cellText(c *node) string {
	var parts []string
	for _, p := range c.kids {
		switch p.name.Local {
		case "p", "h":
			if s := strings.TrimSpace(spansText(o.paragraphSpans(p))); s != "" {
				parts = append(parts, s)
			}
		case "list":
			parts = append(parts, o.paras(p)...)
		}
	}
	if len(parts) == 0 {
		for _, a := range []string{"value", "date-value", "time-value", "boolean-value", "string-value"} {
			if v := c.attrNS(":office:1.0", a); v != "" {
				return v
			}
		}
	}
	return strings.Join(parts, "\n")
}

// paras returns the text of the paragraphs and headings below n (line
// breaks, tabs and spaces as spans maps them), one entry each, leaving out
// alt text (svg:title, svg:desc), notes and annotations.
func (o *odf) paras(n *node) []string {
	var out []string
	for _, c := range n.kids {
		o.r.check()
		switch c.name.Local {
		case "", "title", "desc", "note", "annotation":
		case "p", "h":
			if s := strings.TrimSpace(spansText(o.paragraphSpans(c))); s != "" {
				out = append(out, s)
			}
		default:
			out = append(out, o.paras(c)...)
		}
	}
	return out
}

// rowCells returns the first maxCols non-empty cells of a table:table-row
// by column (1-based) and the last column with content.
func (o *odf) rowCells(row *node) (map[int64]string, int64) {
	cells := map[int64]string{}
	var col, extent int64 = 1, 0
	for _, c := range row.kids {
		if c.name.Local != "table-cell" && c.name.Local != "covered-table-cell" {
			continue
		}
		n := repeat(c, "number-columns-repeated")
		if v := o.cellText(c); strings.TrimSpace(v) != "" {
			for i := int64(0); i < n && len(cells) < o.r.lim.maxCols; i++ {
				cells[col+i] = v
			}
			extent = col + n - 1
		}
		col += n
	}
	return cells, extent
}

// tableRows adds the rows of a table held in memory (ODT, ODP).
func (o *odf) tableRows(n *node, t *tableBuilder) {
	for _, c := range n.kids {
		switch c.name.Local {
		case "table-row":
			o.addRow(t, c)
		case "table-header-rows", "table-rows", "table-row-group":
			o.tableRows(c, t)
		}
	}
}

// addRow adds a table:table-row to a table (ODT, ODP).
func (o *odf) addRow(t *tableBuilder, c *node) {
	cells, extent := o.rowCells(c)
	row := make([]string, min(extent, int64(o.r.lim.maxCols)))
	for k, v := range cells {
		if k-1 < int64(len(row)) {
			row[k-1] = v
		}
	}
	n := repeat(c, "number-rows-repeated")
	if extent == 0 {
		n = 1 // an empty row once, not a million times
	}
	for i := int64(0); i < n; i++ {
		if len(t.rows) >= o.r.lim.maxRows {
			t.total += n - i
			break
		}
		t.add(row)
	}
	t.cols = max(t.cols, extent)
}

// streamTable reads a table:table (its start already read) row by row.
func (o *odf) streamTable(x *xmlStream) {
	t := newTableBuilder(o.r)
	for depth := 1; depth > 0; {
		switch tok := x.next().(type) {
		case nil:
			fail()
		case xml.StartElement:
			switch tok.Name.Local {
			case "table-row":
				o.addRow(t, x.subtree(tok))
			case "table-header-rows", "table-rows", "table-row-group":
				depth++
			default:
				x.skip()
			}
		case xml.EndElement:
			depth--
		}
	}
	o.r.w.block(t.markdown())
}

// text streams office:text: blocks are read one at a time.
func (o *odf) text(x *xmlStream) {
	for depth := 1; depth > 0; {
		switch tok := x.next().(type) {
		case nil:
			fail()
		case xml.StartElement:
			switch tok.Name.Local {
			case "p", "h", "list", "numbered-paragraph":
				o.block(x.subtree(tok))
			case "table":
				o.streamTable(x)
			case "section", "index-body", "index-title", "table-of-content", "alphabetical-index", "illustration-index", "bibliography", "user-index", "object-index", "table-index", "frame", "text-box":
				depth++
			default:
				x.skip()
			}
		case xml.EndElement:
			depth--
		}
	}
}

// spreadsheet streams office:spreadsheet: one heading and table per sheet,
// rows read one at a time.
func (o *odf) spreadsheet(x *xmlStream) {
	shown, more := 0, 0
	for depth := 1; depth > 0; {
		switch tok := x.next().(type) {
		case nil:
			fail()
		case xml.StartElement:
			if tok.Name.Local != "table" || tok.Name.Space != nsTable {
				x.skip()
				continue
			}
			if shown >= o.r.lim.maxSheets {
				more++
				x.skip()
				continue
			}
			shown++
			o.r.w.heading(2, escapeInline(cleanText(startAttr(tok, "name"))))
			o.r.w.block(o.sheet(x))
		case xml.EndElement:
			depth--
		}
	}
	if more > 0 {
		o.r.w.block("… " + thousands(int64(more)) + " more sheets")
	}
}

func (o *odf) sheet(x *xmlStream) string {
	b := newSheetBuilder(o.r)
	for depth := 1; depth > 0; {
		switch tok := x.next().(type) {
		case nil:
			fail()
		case xml.StartElement:
			switch tok.Name.Local {
			case "table-row":
				row := x.subtree(tok)
				cells, extent := o.rowCells(row)
				b.row(cells, extent, repeat(row, "number-rows-repeated"))
			case "table-header-rows", "table-rows", "table-row-group":
				depth++
			default:
				x.skip()
			}
		case xml.EndElement:
			depth--
		}
	}
	return b.markdown()
}

// presentation streams office:presentation: one draw:page at a time.
func (o *odf) presentation(x *xmlStream) {
	shown, more := 0, 0
	for depth := 1; depth > 0; {
		switch tok := x.next().(type) {
		case nil:
			fail()
		case xml.StartElement:
			if tok.Name.Local != "page" || tok.Name.Space != nsDraw {
				x.skip()
				continue
			}
			if shown >= o.r.lim.maxSheets {
				more++
				x.skip()
				continue
			}
			shown++
			o.page(x.subtree(tok), shown)
		case xml.EndElement:
			depth--
		}
	}
	if more > 0 {
		o.r.w.block("… " + thousands(int64(more)) + " more slides")
	}
}

func (o *odf) page(page *node, num int) {
	title := ""
	type item struct {
		n    *node
		kind string
	}
	var body []item
	var notes []*node
	var walk func(n *node, inNotes bool)
	walk = func(n *node, inNotes bool) {
		for _, c := range n.kids {
			switch c.name.Local {
			case "":
			case "notes":
				walk(c, true)
			case "frame", "custom-shape", "rect", "ellipse", "g":
				class := c.attrNS(":presentation:1.0", "class")
				switch {
				case inNotes && class == "notes":
					notes = append(notes, c)
				case inNotes:
				case (class == "title") && title == "":
					title = oneLine(escapeInline(cleanText(strings.Join(o.paras(c), " "))))
				default:
					walk(c, inNotes)
				}
			case "text-box":
				if !inNotes {
					walk(c, inNotes)
				}
			case "p", "h", "list", "table":
				if !inNotes {
					body = append(body, item{c, c.name.Local})
				}
			default:
				walk(c, inNotes)
			}
		}
	}
	walk(page, false)
	head := "Slide " + strconv.Itoa(num)
	if title != "" {
		head += ": " + title
	}
	o.r.w.heading(2, head)
	for _, b := range body {
		switch b.kind {
		case "list":
			o.list(b.n, "", 0, true)
		case "table":
			o.block(b.n)
		default:
			if md := mdSpans(o.paragraphSpans(b.n)); strings.TrimSpace(md) != "" {
				o.r.w.item("- " + escapeLineStart(oneLine(md)))
			}
		}
	}
	var noteBlocks []*node
	var collect func(n *node)
	collect = func(n *node) {
		for _, c := range n.kids {
			switch c.name.Local {
			case "p", "h", "list":
				noteBlocks = append(noteBlocks, c)
			case "":
			default:
				collect(c)
			}
		}
	}
	for _, n := range notes {
		collect(n)
	}
	var texts []*node
	for _, n := range noteBlocks {
		if strings.TrimSpace(n.allText()) != "" {
			texts = append(texts, n)
		}
	}
	if len(texts) > 0 {
		o.r.w.block("**Notes:**")
		for _, n := range texts {
			o.block(n)
		}
	}
}

// countSheets counts the sheets of content.xml with a byte scan (no XML
// parse; see countTables), so that each sheet of the streamed spreadsheet
// gets its share of the output. The scan reads the entry a second time
// under the per-entry cap; it is not counted against the total
// uncompressed size again.
func countSheets(r *run, z *zipDoc) int {
	unzipped := r.unzipped
	defer func() { r.unzipped = unzipped }()
	rc := z.open("content.xml")
	if rc == nil {
		return 0
	}
	defer rc.Close()
	return countTables(r, rc)
}

// xmlnsTable binds a prefix to the table namespace.
var xmlnsTable = regexp.MustCompile(`xmlns:([A-Za-z_][-A-Za-z0-9_.]*)\s*=\s*["']` + regexp.QuoteMeta(nsTable) + `["']`)

// countTables counts the <prefix:table> elements of content.xml, the
// prefix being the one its root element binds to the table namespace, and
// skips comments, CDATA sections and processing instructions. It is only a
// hint for sharing the output: without exactly one such binding on the
// root (or a root within 64 KiB) it is 0.
func countTables(r *run, rd io.Reader) int {
	br := bufio.NewReaderSize(rd, 64<<10)
	skipTo := func(end string) bool { // past the next end, false at EOF
		var last []byte
		for {
			c, err := br.ReadByte()
			if err != nil {
				return false
			}
			if last = append(last, c); len(last) > len(end) {
				last = last[1:]
			}
			if string(last) == end {
				return true
			}
		}
	}
	// skip comments and the like at the start; mark reports what follows
	mark := func() string {
		for _, m := range []string{"!--", "![CDATA[", "?", "!"} {
			if p, _ := br.Peek(len(m)); string(p) == m {
				return m
			}
		}
		return ""
	}
	ends := map[string]string{"!--": "-->", "![CDATA[": "]]>", "?": "?>", "!": ">"}
	var prefix string
	for prefix == "" {
		r.check()
		if !skipTo("<") {
			return 0
		}
		if m := mark(); m != "" {
			if !skipTo(ends[m]) {
				return 0
			}
			continue
		}
		tag, _ := br.Peek(64 << 10)
		end := bytes.IndexByte(tag, '>')
		if end < 0 {
			return 0
		}
		found := xmlnsTable.FindAllSubmatch(tag[:end], -1)
		if len(found) != 1 {
			return 0
		}
		prefix = string(found[0][1])
	}
	name := prefix + ":table"
	n := 0
	for i := 0; ; i++ {
		if i&0xffff == 0 {
			r.check()
		}
		if !skipTo("<") {
			return n
		}
		if m := mark(); m != "" {
			if !skipTo(ends[m]) {
				return n
			}
			continue
		}
		p, _ := br.Peek(len(name) + 1)
		if len(p) == len(name)+1 && string(p[:len(name)]) == name && strings.IndexByte(" \t\r\n>/", p[len(name)]) >= 0 {
			n++
		}
	}
}
