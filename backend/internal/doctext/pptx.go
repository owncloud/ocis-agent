package doctext

import (
	"strconv"
	"strings"
)

func init() { converters[FormatPPTX] = convertPPTX }

func convertPPTX(r *run, data []byte) {
	z := r.openZip(data)
	main := z.mainPart()
	if !strings.HasPrefix(main, "ppt/") {
		fail()
	}
	pres := z.tree(main)
	if pres == nil {
		fail()
	}
	rels := z.rels(main)
	var slides []string
	if l := pres.child("sldIdLst"); l != nil {
		for _, s := range l.kids {
			if s.name.Local == "sldId" {
				slides = append(slides, relTarget(rels, s.attrNS("/relationships", "id")))
			}
		}
	}
	for i, part := range slides {
		if !sheetsCapped(r, i, len(slides), "slides") {
			break
		}
		r.check()
		slide := z.tree(part)
		if slide == nil {
			r.w.heading(2, "Slide "+strconv.Itoa(i+1))
			r.w.block("*(slide not found)*")
			continue
		}
		var title string
		var body []string
		pptShapes(slide, func(sp *node, ph string) {
			if (ph == "title" || ph == "ctrTitle") && title == "" {
				title = oneLine(escapeInline(cleanText(pptPlain(sp))))
				return
			}
			body = append(body, pptText(r, sp, true)...)
		})
		head := "Slide " + strconv.Itoa(i+1)
		if title != "" {
			head += ": " + title
		}
		r.w.heading(2, head)
		for _, b := range body {
			if strings.HasPrefix(b, "|") {
				r.w.block(b)
			} else {
				r.w.item(b)
			}
		}
		var notes []string
		if np := relOfType(z.rels(part), "/notesSlide"); np != "" {
			if n := z.tree(np); n != nil {
				pptShapes(n, func(sp *node, ph string) {
					if ph == "body" {
						notes = append(notes, pptText(r, sp, false)...)
					}
				})
			}
		}
		if len(notes) > 0 {
			r.w.block("**Notes:**")
			for _, n := range notes {
				r.w.block(n)
			}
		}
	}
}

// pptShapes calls fn for every shape and graphic frame of a slide's shape
// tree, in order, with the shape's placeholder type.
func pptShapes(n *node, fn func(sp *node, ph string)) {
	for _, c := range n.kids {
		switch {
		case c.name.Local == "":
		case isFallback(c.name):
		case c.name.Local == "sp" || c.name.Local == "graphicFrame":
			ph := ""
			if p := c.find("ph"); p != nil {
				ph = p.attr("type")
				if ph == "" {
					ph = "body" // a placeholder without a type is a body
				}
			}
			fn(c, ph)
		default:
			pptShapes(c, fn)
		}
	}
}

// pptText renders a shape's paragraphs as list items (bullets) or as
// paragraphs, and its tables as Markdown tables.
func pptText(r *run, sp *node, bullets bool) []string {
	var out []string
	if tbl := sp.find("tbl"); tbl != nil && sp.name.Local == "graphicFrame" {
		var rows [][]string
		for _, tr := range tbl.kids {
			if tr.name.Local != "tr" {
				continue
			}
			var cells []string
			for _, tc := range tr.kids {
				if tc.name.Local != "tc" {
					continue
				}
				var parts []string
				if tb := tc.child("txBody"); tb != nil {
					for _, p := range tb.kids {
						if p.name.Local == "p" {
							if s := strings.TrimSpace(pptParaText(p)); s != "" {
								parts = append(parts, s)
							}
						}
					}
				}
				cells = append(cells, strings.Join(parts, "\n"))
			}
			rows = append(rows, cells)
		}
		t := newTableBuilder(r)
		for _, row := range rows {
			t.add(row)
		}
		if s := t.markdown(); s != "" {
			out = append(out, s)
		}
		return out
	}
	tb := sp.child("txBody")
	if tb == nil {
		return nil
	}
	for _, p := range tb.kids {
		if p.name.Local != "p" {
			continue
		}
		lvl := 0
		if ppr := p.child("pPr"); ppr != nil {
			lvl = min(max(atoiOr(ppr.attr("lvl"), 0), 0), 8)
		}
		var spans []span
		for _, c := range p.kids {
			switch c.name.Local {
			case "r", "fld":
				b, i := false, false
				if rpr := c.child("rPr"); rpr != nil {
					b, i = rpr.attr("b") == "1" || rpr.attr("b") == "true", rpr.attr("i") == "1" || rpr.attr("i") == "true"
				}
				if t := c.child("t"); t != nil {
					spans = append(spans, span{text: textOf(t), bold: b, italic: i})
				}
			case "br":
				spans = append(spans, span{text: "\n"})
			}
		}
		md := mdSpans(spans)
		if strings.TrimSpace(md) == "" {
			continue
		}
		if bullets {
			out = append(out, strings.Repeat("   ", lvl)+"- "+escapeLineStart(oneLine(md)))
		} else {
			out = append(out, blockLines(md))
		}
	}
	return out
}

// pptParaText is the plain text of an a:p: its runs and fields, a line
// break for a:br.
func pptParaText(p *node) string {
	var b strings.Builder
	for _, c := range p.kids {
		switch c.name.Local {
		case "r", "fld":
			if t := c.child("t"); t != nil {
				b.WriteString(textOf(t))
			}
		case "br":
			b.WriteByte('\n')
		}
	}
	return b.String()
}

// pptPlain is the plain text of a shape's paragraphs, one per line.
func pptPlain(sp *node) string {
	var parts []string
	if tb := sp.child("txBody"); tb != nil {
		for _, p := range tb.kids {
			if p.name.Local == "p" {
				parts = append(parts, pptParaText(p))
			}
		}
	}
	return strings.Join(parts, "\n")
}
