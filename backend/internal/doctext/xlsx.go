package doctext

import (
	"encoding/xml"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

func init() { converters[FormatXLSX] = convertXLSX }

type xlsx struct {
	r      *run
	shared []string
	dates  map[int]int // cell style index -> date format kind
	// date1904: serials count from 1904-01-01 (old Mac workbooks)
	date1904 bool
}

func convertXLSX(r *run, data []byte) {
	z := r.openZip(data)
	main := z.mainPart()
	if !strings.HasPrefix(main, "xl/") {
		fail()
	}
	wb := z.tree(main)
	if wb == nil {
		fail()
	}
	rels := z.rels(main)
	x := &xlsx{r: r, dates: map[int]int{}}
	if pr := wb.child("workbookPr"); pr != nil {
		v := strings.ToLower(pr.attr("date1904"))
		x.date1904 = v == "1" || v == "true"
	}
	if p := relOfType(rels, "/sharedStrings"); p != "" {
		x.readShared(z.xml(p))
	}
	if p := relOfType(rels, "/styles"); p != "" {
		x.readStyles(z.tree(p))
	}
	sheets := wb.child("sheets")
	if sheets == nil {
		fail()
	}
	var list []*node
	for _, s := range sheets.kids {
		if s.name.Local == "sheet" {
			list = append(list, s)
		}
	}
	r.tables = min(len(list), r.lim.maxSheets)
	for i, s := range list {
		if !sheetsCapped(r, i, len(list), "sheets") {
			break
		}
		r.w.heading(2, escapeInline(cleanText(s.attr("name"))))
		part := relTarget(rels, s.attrNS("/relationships", "id"))
		if part == "" || !strings.Contains(strings.ToLower(part), "worksheets/") {
			r.w.block("*(not a worksheet)*")
			continue
		}
		if z.file(part) == nil {
			r.w.block("*(sheet not found)*")
			continue
		}
		r.w.block(x.sheet(z.xml(part)))
	}
}

// siText is the text of a shared or inline string: its t elements, without
// phonetic runs.
func siText(n *node) string {
	var b strings.Builder
	var walk func(*node)
	walk = func(m *node) {
		for _, c := range m.kids {
			switch c.name.Local {
			case "t":
				b.WriteString(textOf(c))
			case "rPh", "phoneticPr":
			default:
				walk(c)
			}
		}
	}
	walk(n)
	return b.String()
}

func (x *xlsx) readShared(s *xmlStream) {
	if s == nil {
		return
	}
	for {
		tok := s.next()
		if tok == nil {
			return
		}
		if st, ok := tok.(xml.StartElement); ok && st.Name.Local == "si" {
			x.shared = append(x.shared, siText(s.subtree(st)))
		}
	}
}

// The kinds of number format a cell may have.
const (
	dateNone      = iota // a number
	dateDay              // a date, maybe with a time
	dateTime             // a time of day only
	dateElapsedH         // elapsed hours and minutes ([h]:mm)
	dateElapsedHS        // elapsed hours, minutes and seconds ([h]:mm:ss)
	dateElapsedM         // elapsed minutes ([mm])
	dateElapsedMS        // elapsed minutes and seconds ([mm]:ss)
	dateElapsedS         // elapsed seconds ([ss])
)

// builtinDates are the kinds of the built-in number formats that show
// dates or times (27-36 and 50-58 are the East Asian ones).
var builtinDates = func() map[int]int {
	m := map[int]int{}
	for _, r := range [][2]int{{14, 22}, {27, 36}, {45, 47}, {50, 58}} {
		for id := r[0]; id <= r[1]; id++ {
			m[id] = dateDay
		}
	}
	for _, id := range []int{18, 19, 20, 21, 32, 33, 34, 35, 45, 47, 55, 56} {
		m[id] = dateTime
	}
	m[46] = dateElapsedHS // [h]:mm:ss
	return m
}()

// isDateFormat reports whether a custom format code shows a date or time.
func isDateFormat(code string) bool { return dateKind(code) != dateNone }

// dateKind classifies a custom format code by its y, m, d, h and s outside
// quotes, brackets and escapes (\x, and _x and *x, which name a character
// to pad with or repeat): a non-empty bracket of only h, m or s ([h],
// [mm], [ss]) is an elapsed time, an h or s without a y or d is a time of
// day only, anything else with a y, m or d a date. Other brackets
// (colours, conditions, locales) count for nothing.
func dateKind(code string) int {
	plain := stripQuoted(code)
	var day, month, clock, secs bool
	elapsed := byte(0)
	for i := 0; i < len(plain); i++ {
		c := plain[i] | 0x20 // lower case for letters
		if plain[i] == '[' {
			e := strings.IndexByte(plain[i:], ']')
			if e < 0 {
				break
			}
			if in := strings.ToLower(plain[i+1 : i+e]); in != "" && strings.Trim(in, "hms") == "" && elapsed == 0 {
				elapsed = in[0]
			}
			i += e
			continue
		}
		switch c {
		case 'y', 'd':
			day = true
		case 'm':
			month = true
		case 'h':
			clock = true
		case 's':
			clock, secs = true, true
		}
	}
	switch {
	case elapsed == 'h' && secs:
		return dateElapsedHS
	case elapsed == 'h':
		return dateElapsedH
	case elapsed == 'm' && secs:
		return dateElapsedMS
	case elapsed == 'm':
		return dateElapsedM
	case elapsed == 's':
		return dateElapsedS
	case day:
		return dateDay
	case clock:
		return dateTime
	case month:
		return dateDay // months only
	}
	return dateNone
}

// stripQuoted drops the quoted parts and escaped characters of a format
// code.
func stripQuoted(code string) string {
	var b strings.Builder
	quoted := false
	for i := 0; i < len(code); i++ {
		switch c := code[i]; {
		case c == '"':
			quoted = !quoted
		case quoted:
		case c == '\\', c == '_', c == '*':
			i++
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

func (x *xlsx) readStyles(n *node) {
	if n == nil {
		return
	}
	custom := map[int]int{}
	if fmts := n.child("numFmts"); fmts != nil {
		for _, f := range fmts.kids {
			if f.name.Local == "numFmt" {
				custom[atoiOr(f.attr("numFmtId"), -1)] = dateKind(f.attr("formatCode"))
			}
		}
	}
	if xfs := n.child("cellXfs"); xfs != nil {
		i := 0
		for _, xf := range xfs.kids {
			if xf.name.Local != "xf" {
				continue
			}
			id := atoiOr(xf.attr("numFmtId"), 0)
			if d, ok := custom[id]; ok {
				x.dates[i] = d
			} else {
				x.dates[i] = builtinDates[id]
			}
			i++
		}
	}
}

// excelDate renders a serial as an ISO date (with the time when it has
// one). In the 1900 system Excel counts a 29 February 1900 that never was:
// serials from 61 on are one day ahead of a count from 1899-12-31, and 60
// is that day itself, and 0 is Excel's 1900-01-00. A time-only format
// shows the clock only, an elapsed one ([h], [mm], [ss]) the total.
func excelDate(v string, date1904 bool, kind int) string {
	f, err := strconv.ParseFloat(v, 64)
	if err != nil || f < 0 || f > 2958465 || math.IsNaN(f) {
		return v
	}
	// round to whole seconds first, then split: 0.999999 is the next day
	total := math.Round(f * 86400)
	day := math.Floor(total / 86400)
	secs := time.Duration(total-day*86400) * time.Second
	var date string
	switch {
	case date1904:
		date = time.Date(1904, 1, 1, 0, 0, 0, 0, time.UTC).AddDate(0, 0, int(day)).Format("2006-01-02")
	case day == 60:
		date = "1900-02-29"
	case day < 60:
		date = time.Date(1899, 12, 31, 0, 0, 0, 0, time.UTC).AddDate(0, 0, int(day)).Format("2006-01-02")
	default:
		date = time.Date(1899, 12, 30, 0, 0, 0, 0, time.UTC).AddDate(0, 0, int(day)).Format("2006-01-02")
	}
	clock := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC).Add(secs).Format("15:04:05")
	t := int64(total)
	switch kind {
	case dateTime:
		return clock // the time of day, whatever the day
	case dateElapsedH:
		return fmt.Sprintf("%d:%02d", t/3600, t/60%60)
	case dateElapsedHS:
		return fmt.Sprintf("%d:%02d:%02d", t/3600, t/60%60, t%60)
	case dateElapsedM:
		return fmt.Sprintf("%d", t/60)
	case dateElapsedMS:
		return fmt.Sprintf("%d:%02d", t/60, t%60)
	case dateElapsedS:
		return fmt.Sprintf("%d", t)
	}
	switch {
	case day == 0 && secs == 0 && !date1904:
		return "1900-01-00" // as Excel shows serial 0
	case secs == 0:
		return date
	case day == 0: // a time of day only, in either date system
		return clock
	}
	return date + " " + clock
}

func (x *xlsx) cell(c *node) string {
	v := ""
	if n := c.child("v"); n != nil {
		v = textOf(n)
	}
	switch c.attr("t") {
	case "s":
		i, err := strconv.Atoi(strings.TrimSpace(v))
		if err != nil || i < 0 || i >= len(x.shared) {
			return ""
		}
		return x.shared[i]
	case "inlineStr":
		if is := c.child("is"); is != nil {
			return siText(is)
		}
		return ""
	case "b":
		if c.child("v") == nil {
			return ""
		}
		if strings.TrimSpace(v) == "1" {
			return "TRUE"
		}
		return "FALSE"
	case "str", "e":
		return v
	}
	if s := c.attr("s"); s != "" && x.dates[atoiOr(s, -1)] != dateNone && v != "" {
		return excelDate(v, x.date1904, x.dates[atoiOr(s, -1)])
	}
	return v
}

func (x *xlsx) sheet(s *xmlStream) string {
	if s == nil {
		fail()
	}
	b := newSheetBuilder(x.r)
	for {
		tok := s.next()
		if tok == nil {
			return b.markdown()
		}
		st, ok := tok.(xml.StartElement)
		if !ok || st.Name.Local != "row" {
			continue
		}
		row := s.subtree(st)
		cells := map[int64]string{}
		var col, extent int64 = 1, 0
		for _, c := range row.kids {
			if c.name.Local != "c" {
				continue
			}
			if cc, _, ok := colRef(c.attr("r")); ok {
				col = cc
			}
			if v := x.cell(c); strings.TrimSpace(v) != "" {
				if len(cells) < x.r.lim.maxCols {
					cells[col] = v
				}
				extent = max(extent, col)
			}
			col++
		}
		b.row(cells, extent, 1)
	}
}
