package doctext

import (
	"regexp"
	"strconv"
	"strings"

	"github.com/owncloud/ocis-agent/backend/internal/textcap"
)

// truncMarker ends an output that reached its cap.
const truncMarker = "\n\n… (truncated)"

// inlineSpecial are the characters escaped everywhere: they could start
// emphasis, code, links, HTML or a table cell.
const inlineSpecial = "\\`*_[]<>|~"

// cleanText drops C0 controls other than tab and newline (and DEL) and
// normalises line ends.
func cleanText(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	return strings.Map(func(r rune) rune {
		if (r < 0x20 && r != '\t' && r != '\n') || r == 0x7f {
			return -1
		}
		return r
	}, s)
}

// escapeInline backslash-escapes the inline Markdown characters of s.
func escapeInline(s string) string {
	if !strings.ContainsAny(s, inlineSpecial) {
		return s
	}
	var b strings.Builder
	for _, r := range s {
		if strings.ContainsRune(inlineSpecial, r) {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}

// escapeLineStart makes an (already inline-escaped) line unable to start a
// block: leading blanks (indented code) go, and a heading, list, quote or
// setext marker gets a backslash.
func escapeLineStart(line string) string {
	line = strings.TrimLeft(line, " \t")
	if line == "" {
		return line
	}
	switch line[0] {
	case '#', '=', '-', '+':
		return "\\" + line
	}
	i := 0
	for i < len(line) && line[i] >= '0' && line[i] <= '9' {
		i++
	}
	if i > 0 && i < len(line) && (line[i] == '.' || line[i] == ')') {
		return line[:i] + "\\" + line[i:]
	}
	return line
}

// blockLines applies escapeLineStart to every line of an inline-escaped text.
func blockLines(s string) string {
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i] = escapeLineStart(l)
	}
	return strings.Join(lines, "\n")
}

// mdText renders plain text as Markdown paragraph text.
func mdText(s string) string { return blockLines(escapeInline(cleanText(s))) }

// oneLine renders text for a heading or list item: no line breaks.
func oneLine(s string) string {
	return strings.Join(strings.Fields(strings.ReplaceAll(s, "\n", " ")), " ")
}

// maxCellBytes caps the raw text of one table cell (a shared string may be
// referenced by every cell of a sheet).
const maxCellBytes = 2048

// mdCell renders text as the content of a table cell.
func mdCell(s string) string { return mdCellCap(s, maxCellBytes) }

// mdCellCap renders text as a table cell of at most max bytes (cut with
// "…"; escaping may lengthen it, so the cut is retried shorter).
func mdCellCap(s string, max int) string {
	render := func(s string) string {
		s = strings.TrimSpace(escapeInline(cleanText(s)))
		s = strings.ReplaceAll(s, "\t", " ")
		return strings.ReplaceAll(s, "\n", "<br>")
	}
	if len(s) <= max {
		if r := render(s); len(r) <= max {
			return r
		}
	}
	for n := max; n > 0; n = n * 2 / 3 {
		if r := render(textcap.Cut(s, n) + "…"); len(r) <= max {
			return r
		}
	}
	return "…"
}

// span is a run of text with one formatting.
type span struct {
	text         string
	bold, italic bool
}

// blankLine matches a line break, a line of only blanks and another break.
var blankLine = regexp.MustCompile(`\n[ \t]*\n`)

// mdSpans renders runs as inline Markdown: adjacent runs of the same
// formatting are merged, blanks at the edges of emphasis move outside it.
// The result is inline-escaped; line starts are not yet escaped.
func mdSpans(spans []span) string {
	var b strings.Builder
	for i := 0; i < len(spans); {
		j := i + 1
		var run strings.Builder
		run.WriteString(spans[i].text)
		for j < len(spans) && spans[j].bold == spans[i].bold && spans[j].italic == spans[i].italic {
			run.WriteString(spans[j].text)
			j++
		}
		text := cleanText(run.String())
		mark := ""
		if spans[i].bold {
			mark += "**"
		}
		if spans[i].italic {
			mark += "*"
		}
		if mark == "" {
			b.WriteString(escapeInline(text))
		} else {
			// emphasis cannot span a blank line: wrap each piece between
			// blank lines on its own
			seps := blankLine.FindAllString(text, -1)
			for k, piece := range blankLine.Split(text, -1) {
				if k > 0 {
					b.WriteString(seps[k-1])
				}
				core := strings.TrimSpace(piece)
				if core == "" {
					b.WriteString(escapeInline(piece))
					continue
				}
				lead := piece[:strings.Index(piece, core)]
				trail := piece[len(lead)+len(core):]
				b.WriteString(lead + mark + escapeInline(core) + mark + trail)
			}
		}
		i = j
	}
	return b.String()
}

// thousands formats n with comma separators.
func thousands(n int64) string {
	s := strconv.FormatInt(n, 10)
	neg := strings.HasPrefix(s, "-")
	s = strings.TrimPrefix(s, "-")
	var b strings.Builder
	for i, c := range s {
		if i > 0 && (len(s)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(c)
	}
	if neg {
		return "-" + b.String()
	}
	return b.String()
}

// mdTable renders rows (raw cell text, the first row is the header) as a
// Markdown table of at most lim.maxRows rows, lim.maxCols columns and about
// maxBytes bytes (the header and the first data row are always kept).
// totalRows and totalCols are the sizes of the whole table when the caller
// already cut it (0: len of rows and the widest row); the rest is reported
// with "… N more rows" and "… N more columns" markers.
func mdTable(rows [][]string, totalRows, totalCols int64, lim limits, maxBytes int) string {
	if len(rows) == 0 {
		return ""
	}
	width := 0
	for _, r := range rows {
		width = max(width, len(r))
	}
	if width == 0 {
		return ""
	}
	totalRows = max(totalRows, int64(len(rows)))
	totalCols = max(totalCols, int64(width))
	if len(rows) > lim.maxRows {
		rows = rows[:lim.maxRows]
	}
	width = min(width, lim.maxCols)
	// the header, the separator and the first data row must fit maxBytes
	cellCap := min(maxCellBytes, max(4, (maxBytes-(6*width+1))/(2*width)-3))
	var b strings.Builder
	line := func(cells []string) string {
		var l strings.Builder
		l.WriteString("|")
		for c := 0; c < width; c++ {
			v := ""
			if c < len(cells) {
				v = mdCellCap(cells[c], cellCap)
			}
			l.WriteString(" " + v + " |")
		}
		return l.String() + "\n"
	}
	b.WriteString(line(rows[0]))
	b.WriteString("|" + strings.Repeat(" --- |", width) + "\n")
	kept := 1
	for i, r := range rows[1:] {
		l := line(r)
		if i > 0 && b.Len()+len(l) > maxBytes {
			break
		}
		b.WriteString(l)
		kept++
	}
	rows = rows[:kept]
	out := strings.TrimSuffix(b.String(), "\n")
	var notes []string
	if more := totalRows - int64(len(rows)); more > 0 {
		notes = append(notes, "… "+thousands(more)+" more rows")
	}
	if more := totalCols - int64(width); more > 0 {
		notes = append(notes, "… "+thousands(more)+" more columns")
	}
	if len(notes) > 0 {
		out += "\n\n" + strings.Join(notes, "\n")
	}
	return out
}

// errFull is panicked by the writer when the output reached its cap.
var errFull = &stop{"full"}

type stop struct{ what string }

func (s *stop) Error() string { return "doctext: " + s.what }

// writer collects the Markdown output up to a cap.
type writer struct {
	b        strings.Builder
	max      int
	full     bool
	lastItem bool
}

func newWriter(max int) *writer { return &writer{max: max} }

func (w *writer) String() string { return w.b.String() }

// write appends s; on reaching the cap it writes what fits, the marker, and
// panics errFull.
func (w *writer) write(s string) {
	if w.full {
		panic(errFull)
	}
	if w.b.Len()+len(s) <= w.max {
		w.b.WriteString(s)
		return
	}
	w.full = true
	room := w.max - w.b.Len() - len(truncMarker)
	if room < 0 {
		cur := w.b.String()
		w.b.Reset()
		w.b.WriteString(textcap.Cut(cur, max(0, w.max-len(truncMarker))))
		room = 0
	}
	w.b.WriteString(textcap.Cut(s, room))
	if w.b.Len()+len(truncMarker) <= w.max {
		w.b.WriteString(truncMarker)
	}
	panic(errFull)
}

func (w *writer) sep(item bool) {
	if w.b.Len() == 0 {
		return
	}
	if item && w.lastItem {
		w.write("\n")
	} else {
		w.write("\n\n")
	}
}

// block writes a block (paragraph, heading, table) separated by a blank line.
func (w *writer) block(s string) {
	if s == "" {
		return
	}
	w.sep(false)
	w.lastItem = false
	w.write(s)
}

// item writes a list item line; consecutive items form one list.
func (w *writer) item(s string) {
	if s == "" {
		return
	}
	w.sep(true)
	w.lastItem = true
	w.write(s)
}

// heading writes a heading of level 1..6.
func (w *writer) heading(level int, text string) {
	text = oneLine(text)
	if text == "" {
		return
	}
	level = min(max(level, 1), 6)
	// a run of # at the end after a space (or the whole text) would be
	// read as the optional closing sequence and dropped
	if j := len(strings.TrimRight(text, "#")); j < len(text) && (j == 0 || text[j-1] == ' ') {
		text = text[:j] + `\` + text[j:]
	}
	w.block(strings.Repeat("#", level) + " " + text)
}
