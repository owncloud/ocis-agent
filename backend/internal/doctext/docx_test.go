package doctext

import (
	"errors"
	"strings"
	"testing"
)

const (
	nsW   = `xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships" xmlns:mc="http://schemas.openxmlformats.org/markup-compatibility/2006" xmlns:wps="http://schemas.microsoft.com/office/word/2010/wordprocessingShape" xmlns:v="urn:schemas-microsoft-com:vml" mc:Ignorable="wps"`
	relNS = `xmlns="http://schemas.openxmlformats.org/package/2006/relationships"`
	relT  = "http://schemas.openxmlformats.org/officeDocument/2006/relationships/"
)

func init() { fixtures["report.docx"] = buildDOCX }

func docxPackage(t testing.TB, body string) []byte {
	return zipOf(t,
		"[Content_Types].xml", `<?xml version="1.0" encoding="UTF-8" standalone="yes"?><Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"><Default Extension="xml" ContentType="application/xml"/><Override PartName="/word/document.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.document.main+xml"/></Types>`,
		"_rels/.rels", `<?xml version="1.0" encoding="UTF-8" standalone="yes"?><Relationships `+relNS+`><Relationship Id="rId1" Type="`+relT+`officeDocument" Target="word/document.xml"/></Relationships>`,
		"word/_rels/document.xml.rels", `<?xml version="1.0" encoding="UTF-8" standalone="yes"?><Relationships `+relNS+`><Relationship Id="rId1" Type="`+relT+`styles" Target="styles.xml"/><Relationship Id="rId2" Type="`+relT+`numbering" Target="numbering.xml"/><Relationship Id="rId3" Type="`+relT+`hyperlink" Target="https://example.com" TargetMode="External"/></Relationships>`,
		"word/styles.xml", `<?xml version="1.0" encoding="UTF-8" standalone="yes"?><w:styles `+nsW+`>
<w:style w:type="paragraph" w:default="1" w:styleId="Normal"><w:name w:val="Normal"/></w:style>
<w:style w:type="paragraph" w:styleId="Title"><w:name w:val="Title"/><w:basedOn w:val="Normal"/></w:style>
<w:style w:type="paragraph" w:styleId="Heading1"><w:name w:val="heading 1"/><w:basedOn w:val="Normal"/><w:pPr><w:outlineLvl w:val="0"/></w:pPr></w:style>
<w:style w:type="paragraph" w:styleId="Heading2"><w:name w:val="heading 2"/><w:basedOn w:val="Normal"/><w:pPr><w:outlineLvl w:val="1"/></w:pPr></w:style>
<w:style w:type="paragraph" w:styleId="Berschrift3"><w:name w:val="Überschrift Drei"/><w:basedOn w:val="Normal"/><w:pPr><w:outlineLvl w:val="2"/></w:pPr></w:style>
<w:style w:type="paragraph" w:styleId="ListBullet"><w:name w:val="List Bullet"/><w:pPr><w:numPr><w:numId w:val="1"/></w:numPr></w:pPr></w:style>
</w:styles>`,
		"word/numbering.xml", `<?xml version="1.0" encoding="UTF-8" standalone="yes"?><w:numbering `+nsW+`>
<w:abstractNum w:abstractNumId="0"><w:lvl w:ilvl="0"><w:numFmt w:val="bullet"/><w:lvlText w:val="•"/></w:lvl><w:lvl w:ilvl="1"><w:numFmt w:val="bullet"/></w:lvl></w:abstractNum>
<w:abstractNum w:abstractNumId="1"><w:lvl w:ilvl="0"><w:numFmt w:val="decimal"/><w:lvlText w:val="%1."/></w:lvl><w:lvl w:ilvl="1"><w:numFmt w:val="lowerLetter"/></w:lvl></w:abstractNum>
<w:num w:numId="1"><w:abstractNumId w:val="0"/></w:num><w:num w:numId="2"><w:abstractNumId w:val="1"/></w:num>
</w:numbering>`,
		"word/document.xml", `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<w:document `+nsW+`><w:body>`+body+`<w:sectPr><w:pgSz w:w="11906" w:h="16838"/></w:sectPr></w:body></w:document>`,
	)
}

func wp(style, text string) string {
	ppr := ""
	if style != "" {
		ppr = `<w:pPr><w:pStyle w:val="` + style + `"/></w:pPr>`
	}
	return `<w:p>` + ppr + `<w:r><w:t xml:space="preserve">` + text + `</w:t></w:r></w:p>`
}

func wli(numID, ilvl, text string) string {
	return `<w:p><w:pPr><w:pStyle w:val="ListParagraph"/><w:numPr><w:ilvl w:val="` + ilvl + `"/><w:numId w:val="` + numID + `"/></w:numPr></w:pPr><w:r><w:t>` + text + `</w:t></w:r></w:p>`
}

func wtc(paras ...string) string {
	s := `<w:tc><w:tcPr><w:tcW w:w="3000" w:type="dxa"/></w:tcPr>`
	for _, p := range paras {
		s += wp("", p)
	}
	return s + `</w:tc>`
}

func buildDOCX(t testing.TB) []byte {
	body := wp("Title", "Quarterly report") +
		wp("Heading1", "Summary") +
		`<w:p><w:r><w:t xml:space="preserve">Revenue grew by </w:t></w:r><w:r><w:rPr><w:b/></w:rPr><w:t>12 %</w:t></w:r><w:r><w:t xml:space="preserve"> and costs fell </w:t></w:r><w:r><w:rPr><w:i/><w:iCs/></w:rPr><w:t>slightly</w:t></w:r><w:r><w:rPr><w:b w:val="0"/></w:rPr><w:t>.</w:t></w:r></w:p>` +
		wp("", "# not a heading, *not* emphasis, a | pipe") +
		wp("", "1. not a list either") +
		wli("1", "0", "First point") +
		wli("1", "1", "Nested point") +
		wli("1", "0", "Second point") +
		wp("ListBullet", "Bullet from the style") +
		wli("2", "0", "Step one") +
		wli("2", "1", "Sub-step") +
		wli("2", "0", "Step two") +
		wp("Heading2", "Figures") +
		`<w:tbl><w:tblPr><w:tblStyle w:val="TableGrid"/></w:tblPr><w:tblGrid><w:gridCol w:w="3000"/><w:gridCol w:w="3000"/><w:gridCol w:w="3000"/></w:tblGrid>` +
		`<w:tr>` + wtc("Region") + wtc("Q1") + wtc("Q2") + `</w:tr>` +
		`<w:tr>` + wtc("North | East") + wtc("1,200") + wtc("1,350") + `</w:tr>` +
		`<w:tr>` + wtc("South", "(estimated)") + `<w:tc><w:tcPr><w:gridSpan w:val="2"/></w:tcPr>` + wp("", "n/a") + `</w:tc></w:tr>` +
		`</w:tbl>` +
		wp("Berschrift3", "Notes") +
		`<w:p><w:r><w:t>Line one</w:t></w:r><w:r><w:br/><w:t>line two</w:t><w:tab/><w:t>tabbed</w:t></w:r></w:p>` +
		`<w:p><w:r><w:t xml:space="preserve">Kept </w:t></w:r><w:del w:id="1" w:author="a"><w:r><w:delText>removed </w:delText></w:r></w:del><w:ins w:id="2" w:author="a"><w:r><w:t>inserted</w:t></w:r></w:ins><w:r><w:fldChar w:fldCharType="begin"/></w:r><w:r><w:instrText> PAGE </w:instrText></w:r><w:hyperlink r:id="rId3"><w:r><w:t xml:space="preserve"> link text</w:t></w:r></w:hyperlink></w:p>` +
		`<w:p><w:r><mc:AlternateContent><mc:Choice Requires="wps"><w:drawing><wps:wsp><wps:txbx><w:txbxContent>` + wp("", "Text box content") + `</w:txbxContent></wps:txbx></wps:wsp></w:drawing></mc:Choice><mc:Fallback><w:pict><v:shape><v:textbox><w:txbxContent>` + wp("", "Text box content") + `</w:txbxContent></v:textbox></v:shape></w:pict></mc:Fallback></mc:AlternateContent></w:r></w:p>` +
		`<w:p/>` +
		`<w:sdt><w:sdtContent>` + wp("", "Inside a content control") + `</w:sdtContent></w:sdt>`
	return docxPackage(t, body)
}

func TestDOCXTableRowsAreCapped(t *testing.T) {
	var b strings.Builder
	b.WriteString(`<w:tbl>`)
	for i := 0; i < 600; i++ {
		b.WriteString(`<w:tr>` + wtc("a") + wtc("b") + `</w:tr>`)
	}
	b.WriteString(`</w:tbl>` + wp("", "after the table"))
	doc, err := extract(bg, FormatDOCX, docxPackage(t, b.String()), Options{MaxOutput: 1 << 20}, defaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(doc.Markdown, "\n\n… 100 more rows\n\nafter the table") || strings.Count(doc.Markdown, "| a | b |") != 500 {
		t.Fatalf("markdown tail = %q", doc.Markdown[len(doc.Markdown)-80:])
	}
}

func TestDOCXWithoutDocumentIsUnreadable(t *testing.T) {
	if _, err := extract(bg, FormatDOCX, zipOf(t, "x.xml", "<x/>"), Options{}, defaultLimits()); !errors.Is(err, ErrUnreadable) {
		t.Fatalf("err = %v", err)
	}
}

func TestDOCXMovedTextAppearsOnce(t *testing.T) {
	body := `<w:p><w:moveFrom w:id="1" w:author="a"><w:r><w:t>moved</w:t></w:r></w:moveFrom><w:r><w:t xml:space="preserve"> stays</w:t></w:r></w:p><w:p><w:moveTo w:id="2" w:author="a"><w:r><w:t>moved</w:t></w:r></w:moveTo></w:p>`
	doc, err := extract(bg, FormatDOCX, docxPackage(t, body), Options{MaxOutput: 1 << 20}, defaultLimits())
	if err != nil || doc.Markdown != "stays\n\nmoved" {
		t.Fatalf("doc = %q, %v", doc.Markdown, err)
	}
}

// A text box inside a table cell is part of the cell's text.
func TestDOCXTextBoxInATableCell(t *testing.T) {
	box := `<w:p><w:r><w:t>cell</w:t></w:r><w:r><w:drawing><wps:wsp><wps:txbx><w:txbxContent>` + wp("", "boxed") + `</w:txbxContent></wps:txbx></wps:wsp></w:drawing></w:r></w:p>`
	body := `<w:tbl><w:tr>` + wtc("H") + `</w:tr><w:tr><w:tc>` + box + `</w:tc></w:tr></w:tbl>`
	doc, err := extract(bg, FormatDOCX, docxPackage(t, body), Options{MaxOutput: 1 << 20}, defaultLimits())
	if err != nil || !strings.Contains(doc.Markdown, "| cell<br>boxed |") {
		t.Fatalf("doc = %q, %v", doc.Markdown, err)
	}
}

// A numPr with only an ilvl keeps the style's numbering at that level; an
// explicit numId 0 ends the list.
func TestDOCXLevelWithoutNumIDUsesTheStyle(t *testing.T) {
	body := `<w:p><w:pPr><w:pStyle w:val="ListBullet"/><w:numPr><w:ilvl w:val="1"/></w:numPr></w:pPr><w:r><w:t>nested</w:t></w:r></w:p>` +
		`<w:p><w:pPr><w:pStyle w:val="ListBullet"/><w:numPr><w:numId w:val="0"/></w:numPr></w:pPr><w:r><w:t>plain</w:t></w:r></w:p>`
	doc, err := extract(bg, FormatDOCX, docxPackage(t, body), Options{MaxOutput: 1 << 20}, defaultLimits())
	if err != nil || doc.Markdown != "   - nested\n\nplain" {
		t.Fatalf("doc = %q, %v", doc.Markdown, err)
	}
}
