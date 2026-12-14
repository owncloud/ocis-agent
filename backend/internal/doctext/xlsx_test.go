package doctext

import (
	"encoding/xml"
	"fmt"
	"strings"
	"testing"
)

const nsS = `xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"`

func init() { fixtures["budget.xlsx"] = buildXLSX }

// xlsxPackage builds a workbook; sheets are name/sheetData pairs.
func xlsxPackage(t testing.TB, shared []string, sheets ...string) []byte {
	return xlsxPackagePr(t, "", shared, sheets...)
}

// xlsxPackagePr is xlsxPackage with workbook properties (workbookPr
// attributes).
func xlsxPackagePr(t testing.TB, pr string, shared []string, sheets ...string) []byte {
	var wb, wbRels strings.Builder
	files := []string{
		"[Content_Types].xml", `<?xml version="1.0" encoding="UTF-8" standalone="yes"?><Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"><Default Extension="xml" ContentType="application/xml"/></Types>`,
		"_rels/.rels", `<?xml version="1.0" encoding="UTF-8" standalone="yes"?><Relationships ` + relNS + `><Relationship Id="rId1" Type="` + relT + `officeDocument" Target="xl/workbook.xml"/></Relationships>`,
	}
	wbRels.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?><Relationships ` + relNS + `><Relationship Id="rIdS" Type="` + relT + `sharedStrings" Target="sharedStrings.xml"/><Relationship Id="rIdT" Type="` + relT + `styles" Target="/xl/styles.xml"/>`)
	wb.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?><workbook ` + nsS + `><workbookPr ` + pr + `/><bookViews><workbookView/></bookViews><sheets>`)
	for i := 0; i+1 < len(sheets); i += 2 {
		n := i/2 + 1
		if sheets[i+1] == "chart" {
			fmt.Fprintf(&wb, `<sheet name="%s" sheetId="%d" r:id="rId%d"/>`, sheets[i], n, n)
			fmt.Fprintf(&wbRels, `<Relationship Id="rId%d" Type="%schartsheet" Target="chartsheets/sheet%d.xml"/>`, n, relT, n)
			continue
		}
		fmt.Fprintf(&wb, `<sheet name="%s" sheetId="%d" r:id="rId%d"/>`, sheets[i], n, n)
		fmt.Fprintf(&wbRels, `<Relationship Id="rId%d" Type="%sworksheet" Target="worksheets/sheet%d.xml"/>`, n, relT, n)
		files = append(files, fmt.Sprintf("xl/worksheets/sheet%d.xml", n), `<?xml version="1.0" encoding="UTF-8" standalone="yes"?><worksheet `+nsS+`><dimension ref="A1:C4"/><sheetData>`+sheets[i+1]+`</sheetData><pageMargins left="0.7"/></worksheet>`)
	}
	wb.WriteString(`</sheets></workbook>`)
	wbRels.WriteString(`</Relationships>`)
	var sst strings.Builder
	fmt.Fprintf(&sst, `<?xml version="1.0" encoding="UTF-8" standalone="yes"?><sst %s count="%d" uniqueCount="%d">`, nsS, len(shared), len(shared))
	for _, s := range shared {
		sst.WriteString(`<si>` + s + `</si>`)
	}
	sst.WriteString(`</sst>`)
	files = append(files,
		"xl/workbook.xml", wb.String(),
		"xl/_rels/workbook.xml.rels", wbRels.String(),
		"xl/sharedStrings.xml", sst.String(),
		"xl/styles.xml", `<?xml version="1.0" encoding="UTF-8" standalone="yes"?><styleSheet `+nsS+`><numFmts count="2"><numFmt numFmtId="164" formatCode="dd/mm/yyyy"/><numFmt numFmtId="165" formatCode="&quot;Day&quot; 0.00"/></numFmts><cellXfs count="4"><xf numFmtId="0"/><xf numFmtId="164"/><xf numFmtId="165"/><xf numFmtId="14"/></cellXfs></styleSheet>`,
	)
	return zipOf(t, files...)
}

func buildXLSX(t testing.TB) []byte {
	shared := []string{`<t>Item</t>`, `<t>Cost</t>`, `<t>Due</t>`, `<r><rPr><b/></rPr><t>Laptop</t></r><r><t xml:space="preserve"> (new)</t></r>`, `<t>a|b</t>`, `<t xml:space="preserve">two
lines</t>`, `<t>東京</t><rPh sb="0" eb="2"><t>トウキョウ</t></rPh>`, `<t>**bold?**</t>`}
	costs := `<row r="1" spans="1:3"><c r="A1" t="s"><v>0</v></c><c r="B1" t="s"><v>1</v></c><c r="C1" t="s"><v>2</v></c></row>` +
		`<row r="2"><c r="A2" t="s"><v>3</v></c><c r="B2"><v>1299.5</v></c><c r="C2" s="1"><v>46023</v></c></row>` +
		`<row r="3"><c r="A3" t="s"><v>4</v></c><c r="B3" s="2"><v>7</v></c><c r="C3" s="3"><v>46023.5</v></c></row>` +
		`<row r="4"/>` +
		`<row r="5"><c r="A5" t="s"><v>5</v></c><c r="B5"><f>SUM(B2:B3)</f><v>1306.5</v></c><c r="C5" t="b"><v>1</v></c></row>`
	other := `<row r="3"><c r="B3" t="inlineStr"><is><t>Inline</t></is></c><c r="D3" t="s"><v>6</v></c></row>` +
		`<row r="4"><c r="C4" t="e"><v>#DIV/0!</v></c><c r="D4" t="s"><v>7</v></c></row>`
	// Excel's 1900 system counts a 29 February 1900 that never was
	early := `<row r="1"><c r="A1" s="3"><v>1</v></c><c r="B1" s="3"><v>59</v></c><c r="C1" s="3"><v>60</v></c><c r="D1" s="3"><v>61</v></c></row>`
	return xlsxPackage(t, shared, "Costs", costs, "Chart", "chart", "Other | sheet", other, "Empty", ``, "Early", early)
}

func init() { fixtures["dates1904.xlsx"] = buildXLSX1904 }

func buildXLSX1904(t testing.TB) []byte {
	row := `<row r="1"><c r="A1" s="3"><v>0</v></c><c r="B1" s="3"><v>44561</v></c><c r="C1" s="1"><v>44561.25</v></c></row>`
	return xlsxPackagePr(t, `date1904="1" defaultThemeVersion="166925"`, nil, "Dates", row)
}

func TestXLSXFarCellsAndCaps(t *testing.T) {
	// A1 and XFD1048576: the used range is huge, the data is two cells.
	far := `<row r="1"><c r="A1" t="inlineStr"><is><t>top</t></is></c></row><row r="1048576"><c r="XFD1048576" t="inlineStr"><is><t>bottom</t></is></c></row>`
	var many strings.Builder
	for i := 1; i <= 2000; i++ {
		fmt.Fprintf(&many, `<row r="%d">`, i)
		for c := 0; c < 60; c++ {
			fmt.Fprintf(&many, `<c t="inlineStr"><is><t>r%dc%d</t></is></c>`, i, c)
		}
		many.WriteString(`</row>`)
	}
	data := xlsxPackage(t, nil, "Far", far, "Many", many.String(), "Last", `<row r="1"><c r="A1"><v>42</v></c></row>`)
	doc, err := extract(bg, FormatXLSX, data, Options{MaxOutput: 1 << 20}, defaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	md := doc.Markdown
	if !strings.Contains(md, "## Far\n\n| top |") || !strings.Contains(md, "… 16,334 more columns") {
		t.Fatalf("far: %q", md[:min(len(md), 400)])
	}
	if !strings.Contains(md, "… 1,500 more rows\n… 10 more columns\n\n## Last\n\n| 42 |\n| --- |") {
		t.Fatalf("many: %q", md[len(md)-200:])
	}
	if strings.Contains(md, "r500c0") && !strings.Contains(md, "r501c0") {
		// the header plus 499 data rows: row 500 is the last one kept
	} else {
		t.Fatal("exactly the first 500 rows must be kept")
	}
}

func TestXLSXSheetCountIsCapped(t *testing.T) {
	var sheets []string
	for i := 0; i < 5; i++ {
		sheets = append(sheets, fmt.Sprintf("S%d", i), `<row r="1"><c r="A1"><v>1</v></c></row>`)
	}
	lim := defaultLimits()
	lim.maxSheets = 2
	doc, err := extract(bg, FormatXLSX, xlsxPackage(t, nil, sheets...), Options{MaxOutput: 1 << 20}, lim)
	if err != nil || !strings.HasSuffix(doc.Markdown, "## S1\n\n| 1 |\n| --- |\n\n… 3 more sheets") {
		t.Fatalf("doc = %q, %v", doc.Markdown, err)
	}
}

// The seconds are rounded before the serial is split into day and time, so
// a time a hair before midnight is the next day, not 24:00:00.
func TestExcelDatesRoundBeforeSplitting(t *testing.T) {
	for v, want := range map[string]string{
		"45000.999999": excelDate("45001", false, dateDay),
		"45000.5":      excelDate("45000", false, dateDay) + " 12:00:00",
		"0.999999":     "1900-01-01",
		"59.9999999":   "1900-02-29",
		"1.0000001":    "1900-01-01",
	} {
		if got := excelDate(v, false, dateDay); got != want {
			t.Errorf("excelDate(%s) = %q, want %q", v, got, want)
		}
	}
	if got, want := excelDate("100.999999", true, dateDay), excelDate("101", true, dateDay); got != want {
		t.Errorf("1904: %q, want %q", got, want)
	}
}

// A sheet whose part is missing is noted; the other sheets still appear.
// The part name is matched case-insensitively.
func TestXLSXMissingSheetPart(t *testing.T) {
	data := xlsxPackage(t, nil, "Gone", `<row r="1"><c r="A1" t="str"><v>lost</v></c></row>`, "Kept", `<row r="1"><c r="A1" t="str"><v>here</v></c></row>`)
	data = dropEntry(t, data, "xl/worksheets/sheet1.xml")
	doc, err := extract(bg, FormatXLSX, data, Options{}, defaultLimits())
	if err != nil || !strings.Contains(doc.Markdown, "## Gone\n\n*(sheet not found)*") || !strings.Contains(doc.Markdown, "here") {
		t.Fatalf("%q %v", doc.Markdown, err)
	}
	upper := replaceEntry(t, xlsxPackage(t, nil, "A", `<row r="1"><c r="A1" t="str"><v>upper</v></c></row>`), "xl/_rels/workbook.xml.rels",
		`<?xml version="1.0" encoding="UTF-8" standalone="yes"?><Relationships `+relNS+`><Relationship Id="rId1" Type="`+relT+`worksheet" Target="Worksheets/sheet1.xml"/></Relationships>`)
	doc, err = extract(bg, FormatXLSX, upper, Options{}, defaultLimits())
	if err != nil || !strings.Contains(doc.Markdown, "upper") {
		t.Fatalf("upper-case part: %q %v", doc.Markdown, err)
	}
}

// Cells: a boolean without a value is empty; in a 1904 workbook a time
// below one day is the clock only, as in a 1900 workbook.
func TestXLSXCellEdgeCases(t *testing.T) {
	x := &xlsx{}
	if got := x.cell(&node{attrs: []xml.Attr{{Name: xml.Name{Local: "t"}, Value: "b"}}}); got != "" {
		t.Errorf("empty boolean = %q", got)
	}
	if got := excelDate("0.25", true, dateDay); got != "06:00:00" {
		t.Errorf("1904 time = %q", got)
	}
	if got := excelDate("0.25", false, dateDay); got != "06:00:00" {
		t.Errorf("1900 time = %q", got)
	}
}

// The built-in date and time formats include the East Asian ones (27-36,
// 50-58); the number formats around them do not.
func TestXLSXBuiltinDateFormats(t *testing.T) {
	for id := 0; id < 82; id++ {
		want := id >= 14 && id <= 22 || id >= 27 && id <= 36 || id >= 45 && id <= 47 || id >= 50 && id <= 58
		if (builtinDates[id] != dateNone) != want {
			t.Errorf("format %d: date = %v", id, builtinDates[id])
		}
	}
}

// The _x (space as wide as x) and *x (fill with x) escapes name a
// character, not a date part.
func TestXLSXDateFormatEscapes(t *testing.T) {
	for code, want := range map[string]bool{
		`#,##0_);(#,##0)`:   false,
		`0_m`:               false,
		`* #,##0;*d0`:       false,
		`_(* #,##0_)`:       false,
		`#,##0 \d`:          false,
		`"days" 0`:          false,
		`[Red]0`:            false,
		`dd/mm/yyyy`:        true,
		`_-* yyyy`:          true,
		`[$-409]h:mm AM/PM`: true,
	} {
		if got := isDateFormat(code); got != want {
			t.Errorf("%q: %v", code, got)
		}
	}
}

// Serial 0 in the 1900 system is Excel's 1900-01-00 with a date format
// and midnight with a time-only one; formats with an h or s but no y or d
// are time-only.
func TestXLSXSerialZero(t *testing.T) {
	for _, tc := range []struct {
		v        string
		date1904 bool
		kind     int
		want     string
	}{
		{"0", false, dateDay, "1900-01-00"},
		{"0", false, dateTime, "00:00:00"},
		{"0", true, dateDay, "1904-01-01"},
		{"0", true, dateTime, "00:00:00"},
		{"1", false, dateDay, "1900-01-01"},
		// a time-only format shows the clock, an elapsed one the total
		{"1.5", false, dateTime, "12:00:00"},
		{"1.5", false, dateElapsedHS, "36:00:00"},
		{"1.5", false, dateElapsedH, "36:00"},
		{"0.0625", false, dateElapsedMS, "90:00"},
		{"0.0625", false, dateElapsedS, "5400"},
	} {
		if got := excelDate(tc.v, tc.date1904, tc.kind); got != tc.want {
			t.Errorf("excelDate(%s, %v, %v) = %q, want %q", tc.v, tc.date1904, tc.kind, got, tc.want)
		}
	}
	for code, want := range map[string]int{
		"h:mm": dateTime, "[h]:mm:ss": dateElapsedHS, "[h]:mm": dateElapsedH, "[mm]:ss": dateElapsedMS, "[ss]": dateElapsedS,
		"mm:ss": dateTime, "dd/mm/yyyy": dateDay, "yyyy-mm-dd h:mm": dateDay, "0.00": dateNone,
		"[White]0.00": dateNone, "[]0": dateNone, "[White]dd/mm": dateDay, "[Red]mm": dateDay,
	} {
		if got := dateKind(code); got != want {
			t.Errorf("dateKind(%q) = %d, want %d", code, got, want)
		}
	}
	if builtinDates[46] != dateElapsedHS {
		t.Error("format 46 is elapsed")
	}
	if builtinDates[20] != dateTime || builtinDates[14] != dateDay || builtinDates[2] != dateNone {
		t.Error("built-in kinds")
	}
}
