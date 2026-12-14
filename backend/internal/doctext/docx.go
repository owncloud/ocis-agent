package doctext

import (
	"encoding/xml"
	"strconv"
	"strings"
)

func init() { converters[FormatDOCX] = convertDOCX }

// wordStyle is what a paragraph style says about headings and lists.
type wordStyle struct {
	name, basedOn string
	outline       int // outline level 0..8, -1 if none
	numID, ilvl   string
}

type docx struct {
	r       *run
	styles  map[string]wordStyle
	numFmt  map[string]map[string]string // numId -> ilvl -> numFmt
	pending []*node                      // text box paragraphs of the current paragraph
}

func convertDOCX(r *run, data []byte) {
	z := r.openZip(data)
	main := z.mainPart()
	if !strings.HasPrefix(main, "word/") {
		fail()
	}
	d := &docx{r: r, styles: map[string]wordStyle{}, numFmt: map[string]map[string]string{}}
	rels := z.rels(main)
	if p := relOfType(rels, "/styles"); p != "" {
		d.readStyles(z.tree(p))
	}
	if p := relOfType(rels, "/numbering"); p != "" {
		d.readNumbering(z.tree(p))
	}
	x := z.xml(main)
	if x == nil {
		fail()
	}
	for {
		tok := x.next()
		if tok == nil {
			return
		}
		s, ok := tok.(xml.StartElement)
		if !ok {
			continue
		}
		switch {
		case isFallback(s.Name):
			x.skip()
		case s.Name.Local == "p":
			d.paragraph(x.subtree(s))
		case s.Name.Local == "tbl":
			d.table(x)
		}
	}
}

// onOff reads a w:b/w:i style toggle.
func onOff(n *node) bool {
	if n == nil {
		return false
	}
	switch strings.ToLower(n.attr("val")) {
	case "0", "false", "off", "none":
		return false
	}
	return true
}

func atoiOr(s string, def int) int {
	n, err := strconv.Atoi(s)
	if err != nil {
		return def
	}
	return n
}

func (d *docx) readStyles(n *node) {
	if n == nil {
		return
	}
	for _, s := range n.kids {
		if s.name.Local != "style" {
			continue
		}
		st := wordStyle{outline: -1}
		if c := s.child("name"); c != nil {
			st.name = c.attr("val")
		}
		if c := s.child("basedOn"); c != nil {
			st.basedOn = c.attr("val")
		}
		if ppr := s.child("pPr"); ppr != nil {
			if c := ppr.child("outlineLvl"); c != nil {
				st.outline = atoiOr(c.attr("val"), -1)
			}
			if np := ppr.child("numPr"); np != nil {
				if c := np.child("numId"); c != nil {
					st.numID = c.attr("val")
				}
				if c := np.child("ilvl"); c != nil {
					st.ilvl = c.attr("val")
				}
			}
		}
		d.styles[s.attr("styleId")] = st
	}
}

func (d *docx) readNumbering(n *node) {
	if n == nil {
		return
	}
	abstract := map[string]map[string]string{}
	for _, a := range n.kids {
		if a.name.Local != "abstractNum" {
			continue
		}
		lv := map[string]string{}
		for _, l := range a.kids {
			if l.name.Local == "lvl" {
				if f := l.child("numFmt"); f != nil {
					lv[l.attr("ilvl")] = f.attr("val")
				}
			}
		}
		abstract[a.attr("abstractNumId")] = lv
	}
	for _, m := range n.kids {
		if m.name.Local == "num" {
			if a := m.child("abstractNumId"); a != nil {
				d.numFmt[m.attr("numId")] = abstract[a.attr("val")]
			}
		}
	}
}

// headingLevel returns 1..9 for a heading paragraph, 0 otherwise.
func (d *docx) headingLevel(styleID string, direct int) int {
	if direct >= 0 && direct < 9 {
		return direct + 1
	}
	for i := 0; i < 16 && styleID != ""; i++ {
		st, ok := d.styles[styleID]
		name := strings.ToLower(st.name)
		if !ok {
			name = strings.ToLower(styleID)
		}
		switch {
		case name == "title":
			return 1
		case strings.HasPrefix(name, "heading"):
			if n := atoiOr(strings.TrimSpace(strings.TrimPrefix(name, "heading")), 0); n >= 1 && n <= 9 {
				return n
			}
		}
		if ok && st.outline >= 0 && st.outline < 9 {
			return st.outline + 1
		}
		styleID = st.basedOn
	}
	return 0
}

// listOf returns the numbering of a paragraph from its own numPr or its
// style chain: the numId comes from the first that names one (an explicit
// 0 means no list), the level from the paragraph if it gives one, else
// from the style that gave the numId.
func (d *docx) listOf(styleID string, numID, ilvl string) (string, string) {
	for i := 0; i < 16 && numID == "" && styleID != ""; i++ {
		st := d.styles[styleID]
		numID = st.numID
		if numID != "" && ilvl == "" {
			ilvl = st.ilvl
		}
		styleID = st.basedOn
	}
	return numID, ilvl
}

// runs collects the formatted text of a paragraph (and queues the
// paragraphs of text boxes).
func (d *docx) runs(n *node, out *[]span, bold, italic bool) {
	for _, c := range n.kids {
		switch c.name.Local {
		case "":
			// text outside w:t (whitespace between elements) is not content
		case "pPr", "rPr", "del", "moveFrom", "delText", "instrText", "footnoteReference", "endnoteReference", "commentReference":
		case "Fallback":
			if !isFallback(c.name) {
				d.runs(c, out, bold, italic)
			}
		case "r":
			b, i := bold, italic
			if rpr := c.child("rPr"); rpr != nil {
				b, i = onOff(rpr.child("b")), onOff(rpr.child("i"))
			}
			d.runs(c, out, b, i)
		case "t":
			*out = append(*out, span{text: textOf(c), bold: bold, italic: italic})
		case "tab", "ptab":
			*out = append(*out, span{text: "\t", bold: bold, italic: italic})
		case "br", "cr":
			*out = append(*out, span{text: "\n", bold: bold, italic: italic})
		case "noBreakHyphen":
			*out = append(*out, span{text: "-", bold: bold, italic: italic})
		case "txbxContent":
			for _, p := range c.kids {
				if p.name.Local == "p" || p.name.Local == "tbl" {
					d.pending = append(d.pending, p)
				}
			}
		default:
			d.runs(c, out, bold, italic)
		}
	}
}

// textOf returns the character data directly inside n.
func textOf(n *node) string {
	var b strings.Builder
	for _, c := range n.kids {
		if c.name.Local == "" {
			b.WriteString(c.text)
		}
	}
	return b.String()
}

func (d *docx) paragraph(p *node) {
	d.r.check()
	styleID, direct, numID, ilvl := "", -1, "", ""
	if ppr := p.child("pPr"); ppr != nil {
		if c := ppr.child("pStyle"); c != nil {
			styleID = c.attr("val")
		}
		if c := ppr.child("outlineLvl"); c != nil {
			direct = atoiOr(c.attr("val"), -1)
		}
		if np := ppr.child("numPr"); np != nil {
			if c := np.child("numId"); c != nil {
				numID = c.attr("val")
			}
			if c := np.child("ilvl"); c != nil {
				ilvl = c.attr("val")
			}
		}
	}
	var spans []span
	d.runs(p, &spans, false, false)
	boxes := d.pending
	d.pending = nil
	d.emit(spans, d.headingLevel(styleID, direct), styleID, numID, ilvl)
	for _, b := range boxes {
		if b.name.Local == "tbl" {
			d.tableNode(b)
		} else {
			d.paragraph(b)
		}
	}
}

func (d *docx) emit(spans []span, heading int, styleID, numID, ilvl string) {
	var plain strings.Builder
	for _, s := range spans {
		plain.WriteString(s.text)
	}
	if strings.TrimSpace(plain.String()) == "" {
		return
	}
	if heading > 0 {
		d.r.w.heading(heading, escapeInline(cleanText(plain.String())))
		return
	}
	numID, ilvl = d.listOf(styleID, numID, ilvl)
	if numID != "" && numID != "0" {
		level := min(max(atoiOr(ilvl, 0), 0), 8)
		marker := "-"
		switch f := d.numFmt[numID][strconv.Itoa(level)]; f {
		case "bullet", "":
		case "none":
			marker = ""
		default:
			marker = "1."
		}
		if marker != "" {
			d.r.w.item(strings.Repeat("   ", level) + marker + " " + escapeLineStart(oneLine(mdSpans(spans))))
			return
		}
	}
	d.r.w.block(blockLines(mdSpans(spans)))
}

// table streams a w:tbl (its start already read) row by row.
func (d *docx) table(x *xmlStream) {
	t := newTableBuilder(d.r)
	for depth := 1; depth > 0; {
		switch tok := x.next().(type) {
		case nil:
			fail()
		case xml.StartElement:
			switch tok.Name.Local {
			case "tr":
				t.add(d.rowCells(x.subtree(tok)))
			case "sdt", "sdtContent", "customXml":
				depth++
			default:
				x.skip()
			}
		case xml.EndElement:
			depth--
		}
	}
	d.r.w.block(t.markdown())
}

// tableNode renders a table held in memory (in a text box).
func (d *docx) tableNode(n *node) {
	t := newTableBuilder(d.r)
	var walk func(*node)
	walk = func(m *node) {
		for _, c := range m.kids {
			switch c.name.Local {
			case "tr":
				t.add(d.rowCells(c))
			case "sdt", "sdtContent", "customXml":
				walk(c)
			}
		}
	}
	walk(n)
	d.r.w.block(t.markdown())
}

func (d *docx) rowCells(tr *node) []string {
	var cells []string
	var walk func(*node)
	walk = func(m *node) {
		for _, c := range m.kids {
			switch c.name.Local {
			case "tc":
				cells = append(cells, cellText(c))
				if pr := c.child("tcPr"); pr != nil {
					if g := pr.child("gridSpan"); g != nil {
						for i := 1; i < min(atoiOr(g.attr("val"), 1), 64); i++ {
							cells = append(cells, "")
						}
					}
				}
			case "sdt", "sdtContent", "customXml":
				walk(c)
			}
		}
	}
	walk(tr)
	return cells
}

// cellText joins the paragraphs of a cell (nested tables and text boxes
// flattened).
func cellText(tc *node) string {
	var parts []string
	var walk func(*node)
	var para func(*node)
	// para adds a paragraph's text, then its text boxes (kept by runs)
	para = func(p *node) {
		d := &docx{}
		var spans []span
		d.runs(p, &spans, false, false)
		var b strings.Builder
		for _, s := range spans {
			b.WriteString(s.text)
		}
		if s := strings.TrimSpace(b.String()); s != "" {
			parts = append(parts, s)
		}
		for _, box := range d.pending {
			if box.name.Local == "p" {
				para(box)
			} else {
				walk(box)
			}
		}
	}
	walk = func(m *node) {
		for _, c := range m.kids {
			switch c.name.Local {
			case "p":
				para(c)
			case "tcPr":
			default:
				walk(c)
			}
		}
	}
	walk(tc)
	return strings.Join(parts, "\n")
}

// tableBuilder keeps the first rows of a table and counts the rest.
type tableBuilder struct {
	r     *run
	rows  [][]string
	total int64
	cols  int64
}

func newTableBuilder(r *run) *tableBuilder { return &tableBuilder{r: r} }

func (t *tableBuilder) add(cells []string) {
	t.r.check()
	t.total++
	t.cols = max(t.cols, int64(len(cells)))
	if len(t.rows) < t.r.lim.maxRows {
		if len(cells) > t.r.lim.maxCols {
			cells = cells[:t.r.lim.maxCols]
		}
		t.rows = append(t.rows, cells)
	}
}

func (t *tableBuilder) markdown() string {
	return mdTable(t.rows, t.total, t.cols, t.r.lim, t.r.tableBytes())
}
