package doctext

import (
	"strings"
)

// sheetBuilder collects the non-empty cells of one sheet sparsely: it keeps
// the first maxRows non-empty rows and counts the rest, so a cell at the far
// end of the grid costs nothing.
type sheetBuilder struct {
	r              *run
	kept           []sheetRow
	total          int64 // non-empty rows
	minCol, maxCol int64 // 1-based, over all non-empty cells
}

type sheetRow struct {
	cells map[int64]string
}

func newSheetBuilder(r *run) *sheetBuilder { return &sheetBuilder{r: r} }

// row adds one row; cells maps a 1-based column to its text (empty cells
// may be missing). extent is the last column with content, which may lie
// beyond the cells given: a caller may pass only the first maxCols non-empty
// cells of a row, since the rendered window (at most maxCols columns from
// the leftmost used one) never needs more. repeat > 1 adds the row that many
// times.
func (s *sheetBuilder) row(cells map[int64]string, extent, repeat int64) {
	s.r.check()
	nonEmpty := map[int64]string{}
	for c, v := range cells {
		if strings.TrimSpace(v) != "" {
			nonEmpty[c] = v
		}
	}
	if len(nonEmpty) == 0 || repeat <= 0 {
		return
	}
	for c := range nonEmpty {
		if s.minCol == 0 || c < s.minCol {
			s.minCol = c
		}
		s.maxCol = max(s.maxCol, c)
	}
	s.maxCol = max(s.maxCol, extent)
	for i := int64(0); i < repeat && len(s.kept) < s.r.lim.maxRows; i++ {
		s.kept = append(s.kept, sheetRow{cells: nonEmpty})
	}
	s.total += repeat
}

// markdown renders the kept rows as a table over the used columns.
func (s *sheetBuilder) markdown() string {
	if s.total == 0 {
		return "*(empty sheet)*"
	}
	width := min(s.maxCol-s.minCol+1, int64(s.r.lim.maxCols))
	rows := make([][]string, len(s.kept))
	for i, k := range s.kept {
		row := make([]string, width)
		for c, v := range k.cells {
			if j := c - s.minCol; j < width {
				row[j] = v
			}
		}
		rows[i] = row
	}
	return mdTable(rows, s.total, s.maxCol-s.minCol+1, s.r.lim, s.r.tableBytes())
}

// colRef parses the column and row of an A1 reference ("AB12" is 28, 12);
// ok is false for anything else.
func colRef(ref string) (col, row int64, ok bool) {
	i := 0
	for i < len(ref) && i < 3 {
		c := ref[i] | 0x20
		if c < 'a' || c > 'z' {
			break
		}
		col = col*26 + int64(c-'a'+1)
		i++
	}
	if i == 0 || i == len(ref) || len(ref)-i > 7 {
		return 0, 0, false
	}
	for _, c := range ref[i:] {
		if c < '0' || c > '9' {
			return 0, 0, false
		}
		row = row*10 + int64(c-'0')
	}
	return col, row, col > 0 && col <= 16384 && row > 0 && row <= 1048576
}

// sheetsCapped reports whether sheet (or slide) number i (0-based) is
// within the cap; at the first one past it, it writes the marker for the rest.
func sheetsCapped(r *run, i, total int, what string) bool {
	if i < r.lim.maxSheets {
		return true
	}
	if i == r.lim.maxSheets {
		r.w.block("… " + thousands(int64(total-i)) + " more " + what)
	}
	return false
}
