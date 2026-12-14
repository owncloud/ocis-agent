package doctext

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

const nsODF = `xmlns:office="urn:oasis:names:tc:opendocument:xmlns:office:1.0" xmlns:style="urn:oasis:names:tc:opendocument:xmlns:style:1.0" xmlns:text="urn:oasis:names:tc:opendocument:xmlns:text:1.0" xmlns:table="urn:oasis:names:tc:opendocument:xmlns:table:1.0" xmlns:draw="urn:oasis:names:tc:opendocument:xmlns:drawing:1.0" xmlns:fo="urn:oasis:names:tc:opendocument:xmlns:xsl-fo-compatible:1.0" xmlns:presentation="urn:oasis:names:tc:opendocument:xmlns:presentation:1.0" office:version="1.3"`

func init() {
	fixtures["notes.odt"] = buildODT
	fixtures["figures.ods"] = buildODS
	fixtures["deck.odp"] = buildODP
}

func odfPackage(t testing.TB, kind, autoStyles, body string, extra ...string) []byte {
	files := []string{
		"mimetype", "application/vnd.oasis.opendocument." + kind,
		"META-INF/manifest.xml", `<?xml version="1.0" encoding="UTF-8"?><manifest:manifest xmlns:manifest="urn:oasis:names:tc:opendocument:xmlns:manifest:1.0" manifest:version="1.3"><manifest:file-entry manifest:full-path="/" manifest:media-type="application/vnd.oasis.opendocument.` + kind + `"/><manifest:file-entry manifest:full-path="content.xml" manifest:media-type="text/xml"/></manifest:manifest>`,
		"styles.xml", `<?xml version="1.0" encoding="UTF-8"?><office:document-styles ` + nsODF + `><office:styles><style:style style:name="Strong_20_Emphasis" style:family="text"><style:text-properties fo:font-weight="bold"/></style:style><text:list-style style:name="Numbering_20_123"><text:list-level-style-number text:level="1" style:num-format="1"/><text:list-level-style-number text:level="2" style:num-format="a"/></text:list-style></office:styles></office:document-styles>`,
		"content.xml", `<?xml version="1.0" encoding="UTF-8"?><office:document-content ` + nsODF + `><office:font-face-decls/><office:automatic-styles>` + autoStyles + `</office:automatic-styles><office:body><office:` + kind + `>` + body + `</office:` + kind + `></office:body></office:document-content>`,
	}
	return zipOf(t, append(files, extra...)...)
}

func buildODT(t testing.TB) []byte {
	styles := `<style:style style:name="T1" style:family="text"><style:text-properties fo:font-style="italic"/></style:style><text:list-style style:name="L1"><text:list-level-style-bullet text:level="1" text:bullet-char="•"/><text:list-level-style-bullet text:level="2" text:bullet-char="◦"/></text:list-style>`
	body := `<text:sequence-decls><text:sequence-decl text:display-outline-level="0" text:name="Table"/></text:sequence-decls>` +
		`<text:h text:style-name="Heading_20_1" text:outline-level="1">Meeting notes</text:h>` +
		`<text:p text:style-name="Standard">Attendees agreed on the <text:span text:style-name="Strong_20_Emphasis">budget</text:span> and the <text:span text:style-name="T1">timeline</text:span>.<text:note text:note-class="footnote"><text:note-citation>1</text:note-citation><text:note-body><text:p>A footnote</text:p></text:note-body></text:note></text:p>` +
		`<text:p>Two<text:s text:c="3"/>spaces,  collapsed
  whitespace<text:tab/>and a<text:line-break/>line break.</text:p>` +
		`<text:p>- dash at the start | and a pipe</text:p>` +
		`<text:list text:style-name="L1"><text:list-item><text:p>Apples</text:p><text:list><text:list-item><text:p>Green</text:p></text:list-item></text:list></text:list-item><text:list-item><text:p>Pears</text:p></text:list-item></text:list>` +
		`<text:list text:style-name="Numbering_20_123"><text:list-item><text:p>Open</text:p></text:list-item><text:list-item><text:p>Close</text:p><text:list><text:list-item><text:p>Lock</text:p></text:list-item></text:list></text:list-item></text:list>` +
		`<text:section text:name="S1"><text:h text:outline-level="2">Actions</text:h>` +
		`<table:table table:name="Table1"><table:table-column table:number-columns-repeated="2"/><table:table-header-rows><table:table-row><table:table-cell office:value-type="string"><text:p>Who</text:p></table:table-cell><table:table-cell><text:p>What</text:p></table:table-cell></table:table-row></table:table-header-rows>` +
		`<table:table-row><table:table-cell><text:p>Ann</text:p></table:table-cell><table:table-cell><text:p>Book | room</text:p><text:p>by Friday</text:p></table:table-cell></table:table-row></table:table></text:section>` +
		`<text:p/>`
	return odfPackage(t, "text", styles, body)
}

func buildODS(t testing.TB) []byte {
	cell := func(v string) string {
		return `<table:table-cell office:value-type="string"><text:p>` + v + `</text:p></table:table-cell>`
	}
	num := func(v string) string {
		return `<table:table-cell office:value-type="float" office:value="` + v + `"><text:p>` + v + `</text:p></table:table-cell>`
	}
	body := `<table:calculation-settings/><table:table table:name="Sales"><table:table-column table:number-columns-repeated="1024"/>` +
		`<table:table-row>` + cell("Month") + cell("Units") + `<table:table-cell table:number-columns-repeated="1022"/></table:table-row>` +
		`<table:table-row>` + cell("Jan") + num("10") + `<table:table-cell table:number-columns-repeated="1022"/></table:table-row>` +
		`<table:table-row table:number-rows-repeated="3"><table:table-cell table:number-columns-repeated="1024"/></table:table-row>` +
		`<table:table-row>` + cell("Feb") + `<table:table-cell office:value-type="float" office:value="12.5"/>` + `</table:table-row>` +
		`<table:table-row table:number-rows-repeated="1048570"><table:table-cell table:number-columns-repeated="1024"/></table:table-row>` +
		`</table:table>` +
		`<table:table table:name="Notes | misc"><table:table-row><table:table-cell table:number-columns-repeated="2"/>` + cell("x\ny? no, *literal*") + `</table:table-row></table:table>` +
		`<table:named-expressions/>`
	return odfPackage(t, "spreadsheet", "", body)
}

func buildODP(t testing.TB) []byte {
	frame := func(class, inner string) string {
		return `<draw:frame presentation:class="` + class + `" svg:x="0" xmlns:svg="urn:oasis:names:tc:opendocument:xmlns:svg-compatible:1.0"><draw:text-box>` + inner + `</draw:text-box></draw:frame>`
	}
	body := `<draw:page draw:name="page1" draw:master-page-name="Default">` + frame("title", `<text:p>Welcome</text:p>`) + frame("subtitle", `<text:p>Kick-off</text:p>`) +
		`<presentation:notes><draw:page-thumbnail presentation:class="page"/>` + frame("notes", `<text:p>Say hello.</text:p><text:p>Then *start*.</text:p>`) + `</presentation:notes></draw:page>` +
		`<draw:page draw:name="page2">` + frame("title", `<text:p>Plan</text:p>`) + frame("outline", `<text:list><text:list-item><text:p>Phase one</text:p><text:list><text:list-item><text:p>Research</text:p></text:list-item></text:list></text:list-item><text:list-item><text:p>1. Phase two</text:p></text:list-item></text:list>`) +
		`<draw:frame><table:table><table:table-row><table:table-cell><text:p>A</text:p></table:table-cell><table:table-cell><text:p>B</text:p></table:table-cell></table:table-row><table:table-row><table:table-cell><text:p>1</text:p></table:table-cell><table:table-cell><text:p>2</text:p></table:table-cell></table:table-row></table:table></draw:frame></draw:page>` +
		`<draw:page draw:name="page3"><draw:custom-shape><text:p>Shape text</text:p></draw:custom-shape></draw:page>`
	return odfPackage(t, "presentation", "", body)
}

func TestEncryptedODFIsUnreadable(t *testing.T) {
	data := zipOf(t, "mimetype", "application/vnd.oasis.opendocument.text",
		"META-INF/manifest.xml", `<manifest:manifest xmlns:manifest="urn:oasis:names:tc:opendocument:xmlns:manifest:1.0"><manifest:file-entry manifest:full-path="content.xml" manifest:media-type="text/xml"><manifest:encryption-data manifest:checksum-type="SHA1/1K" manifest:checksum="x"><manifest:algorithm manifest:algorithm-name="Blowfish CFB" manifest:initialisation-vector="x"/></manifest:encryption-data></manifest:file-entry></manifest:manifest>`,
		"content.xml", "\x8a\x01binary")
	if Sniff("/secret.odt", data) != FormatODT {
		t.Fatal("sniff")
	}
	if _, err := Extract(bg, "/secret.odt", data, Options{}); !errors.Is(err, ErrUnreadable) {
		t.Fatalf("err = %v", err)
	}
}

func TestODSRepeatedRowsAndColumnsCostNothing(t *testing.T) {
	// a non-empty cell repeated across the whole grid
	body := `<table:table table:name="Big"><table:table-row table:number-rows-repeated="1048576"><table:table-cell table:number-columns-repeated="16384" office:value-type="string"><text:p>x</text:p></table:table-cell></table:table-row></table:table><table:table table:name="After"><table:table-row><table:table-cell><text:p>still here</text:p></table:table-cell></table:table-row></table:table>`
	doc, err := extract(bg, FormatODS, odfPackage(t, "spreadsheet", "", body), Options{MaxOutput: 1 << 20}, defaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(doc.Markdown, "… 1,048,076 more rows\n… 16,334 more columns\n\n## After\n\n| still here |") {
		t.Fatalf("tail = %q", doc.Markdown[max(0, len(doc.Markdown)-200):])
	}
}

func TestODTLargeTablesAreStreamed(t *testing.T) {
	var b strings.Builder
	b.WriteString(`<table:table>`)
	for i := 0; i < 30000; i++ {
		b.WriteString(`<table:table-row><table:table-cell><text:p>a</text:p></table:table-cell><table:table-cell><text:p>b</text:p></table:table-cell></table:table-row>`)
	}
	b.WriteString(`</table:table><text:p>after</text:p>`)
	doc, err := extract(bg, FormatODT, odfPackage(t, "text", "", b.String()), Options{MaxOutput: 1 << 20}, defaultLimits())
	if err != nil || !strings.HasSuffix(doc.Markdown, "… 29,500 more rows\n\nafter") {
		t.Fatalf("doc = %q, %v", doc.Markdown[max(0, len(doc.Markdown)-80):], err)
	}
}

// Every sheet of a large spreadsheet gets its share of the output, so the
// last ones still appear.
func TestODSSheetsShareTheOutput(t *testing.T) {
	var b strings.Builder
	for s := 1; s <= 6; s++ {
		fmt.Fprintf(&b, `<table:table table:name="S%d">`, s)
		for i := 0; i < 500; i++ {
			fmt.Fprintf(&b, `<table:table-row><table:table-cell><text:p>sheet %d row %d with some text</text:p></table:table-cell></table:table-row>`, s, i)
		}
		b.WriteString(`</table:table>`)
	}
	doc, err := extract(bg, FormatODS, odfPackage(t, "spreadsheet", "", b.String()), Options{MaxOutput: 60 << 10}, defaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	for s := 1; s <= 6; s++ {
		if !strings.Contains(doc.Markdown, fmt.Sprintf("## S%d\n", s)) {
			t.Errorf("sheet S%d is missing", s)
		}
	}
}

// The sheet count follows the prefix content.xml binds to the table
// namespace and skips comments, CDATA and processing instructions; without
// a binding on the root it is 0 (no share).
func TestODSSheetCount(t *testing.T) {
	root := func(attrs, body string) string {
		return `<?xml version="1.0"?><!-- <table:table> --><office:document-content ` + attrs + `>` + body + `</office:document-content>`
	}
	nsT := `"urn:oasis:names:tc:opendocument:xmlns:table:1.0"`
	for name, tc := range map[string]struct {
		xml  string
		want int
	}{
		"plain":       {root(`xmlns:table=`+nsT, `<table:table><table:table-row/></table:table><table:table/>`), 2},
		"comments":    {root(`xmlns:table=`+nsT, `<!-- <table:table> <table:table> ---><table:table/><![CDATA[<table:table>]]><?pi <table:table>?>`), 1},
		"other name":  {root(`xmlns:t=`+nsT+` xmlns:table="urn:x"`, `<t:table/><t:table/><t:table/><table:table/>`), 3},
		"not bound":   {root(`xmlns:office="urn:x"`, `<table:table/>`), 0},
		"prefix only": {root(`xmlns:table=`+nsT, `<table:tables/><table:table-row/>`), 0},
	} {
		r := &run{lim: defaultLimits()}
		if got := countTables(r, strings.NewReader(tc.xml)); got != tc.want {
			t.Errorf("%s: %d sheets, want %d", name, got, tc.want)
		}
	}
}

// ODT text in frames (text boxes, anchored to a paragraph or the page) and
// in indexes and bibliographies is part of the text.
func TestODTFramesAndIndexes(t *testing.T) {
	body := `<text:p>Before<draw:frame><draw:text-box><text:p>boxed</text:p></draw:text-box></draw:frame> after</text:p>` +
		`<draw:frame><draw:text-box><text:p>page box</text:p></draw:text-box></draw:frame>` +
		`<text:alphabetical-index><text:index-body><text:p>Index entry</text:p></text:index-body></text:alphabetical-index>` +
		`<text:bibliography><text:index-body><text:p>Reference</text:p></text:index-body></text:bibliography>` +
		`<text:illustration-index><text:index-body><text:p>Figure 1</text:p></text:index-body></text:illustration-index>`
	doc, err := extract(bg, FormatODT, odfPackage(t, "text", "", body), Options{MaxOutput: 1 << 20}, defaultLimits())
	if err != nil || doc.Markdown != "Before after\n\nboxed\n\npage box\n\nIndex entry\n\nReference\n\nFigure 1" {
		t.Fatalf("doc = %q, %v", doc.Markdown, err)
	}
}

// An ODP title keeps its line breaks, tabs and spaces as separators and
// leaves out the frame's alt text; a list in a table cell keeps its items
// apart.
func TestODFBreaksInTitlesAndCells(t *testing.T) {
	title := `<draw:frame presentation:class="title"><svg:title xmlns:svg="urn:oasis:names:tc:opendocument:xmlns:svg-compatible:1.0">alt</svg:title><draw:text-box><text:p>Quarterly<text:line-break/>Results<text:tab/>2026</text:p></draw:text-box></draw:frame>`
	odp := odfPackage(t, "presentation", "", `<draw:page draw:name="p1">`+title+`</draw:page>`)
	doc, err := extract(bg, FormatODP, odp, Options{MaxOutput: 1 << 20}, defaultLimits())
	if err != nil || !strings.Contains(doc.Markdown, "## Slide 1: Quarterly Results 2026") || strings.Contains(doc.Markdown, "alt") {
		t.Fatalf("odp %q %v", doc.Markdown, err)
	}
	cell := `<table:table-cell><text:list><text:list-item><text:p>a</text:p></text:list-item><text:list-item><text:p>b</text:p></text:list-item></text:list></table:table-cell>`
	body := `<table:table table:name="S"><table:table-row><table:table-cell><text:p>H</text:p></table:table-cell></table:table-row><table:table-row>` + cell + `</table:table-row></table:table>`
	for _, kind := range []string{"spreadsheet", "text"} {
		doc, err := extract(bg, map[string]Format{"spreadsheet": FormatODS, "text": FormatODT}[kind], odfPackage(t, kind, "", body), Options{MaxOutput: 1 << 20}, defaultLimits())
		if err != nil || !strings.Contains(doc.Markdown, "| a<br>b |") {
			t.Errorf("%s %q %v", kind, doc.Markdown, err)
		}
	}
}

// A LibreOffice table of contents keeps its heading (text:index-title), a
// text:numbered-paragraph is a list item, and a text box in a list item
// follows the item.
func TestODTIndexTitlesNumberedParagraphsAndListFrames(t *testing.T) {
	body := `<text:table-of-content text:name="TOC1"><text:table-of-content-source/><text:index-body><text:index-title text:name="TOC1_Head"><text:p text:style-name="Contents_20_Heading">Table of Contents</text:p></text:index-title><text:p>Intro<text:tab/>1</text:p></text:index-body></text:table-of-content>` +
		`<text:numbered-paragraph text:list-id="l1" text:level="1"><text:number>1.</text:number><text:p>First step</text:p></text:numbered-paragraph>` +
		`<text:numbered-paragraph text:level="2"><text:h text:outline-level="2">Sub step</text:h></text:numbered-paragraph>` +
		`<text:list><text:list-item><text:p>Item<draw:frame><draw:text-box><text:p>boxed in item</text:p></draw:text-box></draw:frame></text:p></text:list-item><text:list-item><text:p>Next</text:p></text:list-item></text:list>`
	doc, err := extract(bg, FormatODT, odfPackage(t, "text", "", body), Options{MaxOutput: 1 << 20}, defaultLimits())
	want := "Table of Contents\n\nIntro\t1\n\n- First step\n   - Sub step\n- Item\n\nboxed in item\n\n- Next"
	if err != nil || doc.Markdown != want {
		t.Fatalf("doc = %q, %v\nwant %q", doc.Markdown, err, want)
	}
}
