package doctext

import (
	"fmt"
	"strings"
	"testing"
)

const nsP = `xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships" xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main"`

func init() { fixtures["talk.pptx"] = buildPPTX }

func psp(ph, paras string) string {
	nv := `<p:nvPr/>`
	if ph != "" {
		nv = `<p:nvPr><p:ph ` + ph + `/></p:nvPr>`
	}
	return `<p:sp><p:nvSpPr><p:cNvPr id="2" name="Shape"/><p:cNvSpPr/>` + nv + `</p:nvSpPr><p:spPr/><p:txBody><a:bodyPr/><a:lstStyle/>` + paras + `</p:txBody></p:sp>`
}

func ap(lvl int, runs ...string) string {
	s := `<a:p>`
	if lvl > 0 {
		s += fmt.Sprintf(`<a:pPr lvl="%d"/>`, lvl)
	}
	for _, r := range runs {
		s += r
	}
	return s + `<a:endParaRPr lang="en-US"/></a:p>`
}

func ar(text string) string {
	return `<a:r><a:rPr lang="en-US" dirty="0"/><a:t>` + text + `</a:t></a:r>`
}

// pptxPackage builds a presentation of slides (shape trees) with optional
// notes (body text), in this order.
func pptxPackage(t testing.TB, slides []string, notes []string) []byte {
	files := []string{
		"[Content_Types].xml", `<?xml version="1.0" encoding="UTF-8" standalone="yes"?><Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"/>`,
		"_rels/.rels", `<?xml version="1.0" encoding="UTF-8" standalone="yes"?><Relationships ` + relNS + `><Relationship Id="rId1" Type="` + relT + `officeDocument" Target="ppt/presentation.xml"/></Relationships>`,
	}
	var ids, rels strings.Builder
	for i := range slides {
		// slide parts are numbered in reverse to prove the order comes from sldIdLst
		n := len(slides) - i
		fmt.Fprintf(&ids, `<p:sldId id="%d" r:id="rId%d"/>`, 256+i, 10+i)
		fmt.Fprintf(&rels, `<Relationship Id="rId%d" Type="%sslide" Target="slides/slide%d.xml"/>`, 10+i, relT, n)
		files = append(files, fmt.Sprintf("ppt/slides/slide%d.xml", n), `<?xml version="1.0" encoding="UTF-8" standalone="yes"?><p:sld `+nsP+`><p:cSld><p:spTree><p:nvGrpSpPr><p:cNvPr id="1" name=""/><p:cNvGrpSpPr/><p:nvPr/></p:nvGrpSpPr><p:grpSpPr/>`+slides[i]+`</p:spTree></p:cSld></p:sld>`)
		if i < len(notes) && notes[i] != "" {
			files = append(files,
				fmt.Sprintf("ppt/slides/_rels/slide%d.xml.rels", n), fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?><Relationships %s><Relationship Id="rId1" Type="%sslideLayout" Target="../slideLayouts/slideLayout1.xml"/><Relationship Id="rId2" Type="%snotesSlide" Target="../notesSlides/notesSlide%d.xml"/></Relationships>`, relNS, relT, relT, n),
				fmt.Sprintf("ppt/notesSlides/notesSlide%d.xml", n), `<?xml version="1.0" encoding="UTF-8" standalone="yes"?><p:notes `+nsP+`><p:cSld><p:spTree>`+psp(`type="sldImg"`, "")+psp(`type="body" idx="1"`, notes[i])+psp(`type="sldNum" sz="quarter" idx="10"`, ap(0, ar("3")))+`</p:spTree></p:cSld></p:notes>`)
		}
	}
	files = append(files,
		"ppt/presentation.xml", `<?xml version="1.0" encoding="UTF-8" standalone="yes"?><p:presentation `+nsP+`><p:sldMasterIdLst><p:sldMasterId id="2147483648" r:id="rId1"/></p:sldMasterIdLst><p:sldIdLst>`+ids.String()+`</p:sldIdLst><p:sldSz cx="12192000" cy="6858000"/></p:presentation>`,
		"ppt/_rels/presentation.xml.rels", `<?xml version="1.0" encoding="UTF-8" standalone="yes"?><Relationships `+relNS+`><Relationship Id="rId1" Type="`+relT+`slideMaster" Target="slideMasters/slideMaster1.xml"/>`+rels.String()+`</Relationships>`,
	)
	return zipOf(t, files...)
}

func buildPPTX(t testing.TB) []byte {
	table := `<p:graphicFrame><p:nvGraphicFramePr><p:cNvPr id="4" name="Table"/><p:cNvGraphicFramePr/><p:nvPr/></p:nvGraphicFramePr><p:xfrm/><a:graphic><a:graphicData uri="http://schemas.openxmlformats.org/drawingml/2006/table"><a:tbl><a:tblGrid><a:gridCol w="1"/><a:gridCol w="1"/></a:tblGrid>` +
		`<a:tr h="1"><a:tc><a:txBody><a:bodyPr/>` + ap(0, ar("Metric")) + `</a:txBody></a:tc><a:tc><a:txBody><a:bodyPr/>` + ap(0, ar("Value")) + `</a:txBody></a:tc></a:tr>` +
		`<a:tr h="1"><a:tc><a:txBody><a:bodyPr/>` + ap(0, ar("Users | active")) + `</a:txBody></a:tc><a:tc><a:txBody><a:bodyPr/>` + ap(0, ar("1,024")) + ap(0, ar("(May)")) + `</a:txBody></a:tc></a:tr>` +
		`</a:tbl></a:graphicData></a:graphic></p:graphicFrame>`
	slides := []string{
		psp(`type="ctrTitle"`, ap(0, ar("Roadmap 2027"))) + psp(`type="subTitle" idx="1"`, ap(0, ar("Product team"))),
		psp(`type="title"`, ap(0, ar("Goals"))) + psp(`idx="1"`, ap(0, ar("Ship the agent"))+ap(1, ar("Chat first"), `<a:r><a:rPr lang="en-US" b="1"/><a:t> then proactive</a:t></a:r>`)+ap(0, ar("# Keep it safe"))+ap(0)),
		`<p:grpSp><p:nvGrpSpPr><p:cNvPr id="5" name="Group"/><p:cNvGrpSpPr/><p:nvPr/></p:nvGrpSpPr><p:grpSpPr/>` + psp("", ap(0, ar("Grouped text"), `<a:br/>`, ar("second line"))) + `</p:grpSp>` + table,
	}
	notes := []string{"", ap(0, ar("Mention the "), `<a:r><a:rPr lang="en-US" i="1"/><a:t>pilot</a:t></a:r>`, ar(" results.")) + ap(0, ar("- Not a bullet in the notes")), ""}
	return pptxPackage(t, slides, notes)
}

func TestPPTXSlideCountIsCapped(t *testing.T) {
	var slides []string
	for i := 0; i < 4; i++ {
		slides = append(slides, psp(`type="title"`, ap(0, ar(fmt.Sprint("S", i)))))
	}
	lim := defaultLimits()
	lim.maxSheets = 3
	doc, err := extract(bg, FormatPPTX, pptxPackage(t, slides, nil), Options{MaxOutput: 1 << 20}, lim)
	if err != nil || doc.Markdown != "## Slide 1: S0\n\n## Slide 2: S1\n\n## Slide 3: S2\n\n… 1 more slides" {
		t.Fatalf("doc = %q, %v", doc.Markdown, err)
	}
}

func TestPPTXMissingSlideIsSkipped(t *testing.T) {
	data := pptxPackage(t, []string{psp(`type="title"`, ap(0, ar("A"))), psp(`type="title"`, ap(0, ar("B")))}, nil)
	// slide parts are numbered in reverse: the first slide is slide2.xml
	data = dropEntry(t, data, "ppt/slides/slide2.xml")
	doc, err := extract(bg, FormatPPTX, data, Options{MaxOutput: 1 << 20}, defaultLimits())
	if err != nil || doc.Markdown != "## Slide 1\n\n*(slide not found)*\n\n## Slide 2: B" {
		t.Fatalf("doc = %q, %v", doc.Markdown, err)
	}
}

// Line breaks and paragraphs in titles and table cells keep a separator.
func TestPPTXBreaksInTitlesAndCells(t *testing.T) {
	title := psp(`type="title"`, `<a:p>`+ar("Quarterly")+`<a:br/>`+ar("Results")+`</a:p>`+ap(0, ar("2026")))
	cell := func(paras string) string { return `<a:tc><a:txBody><a:bodyPr/>` + paras + `</a:txBody></a:tc>` }
	table := `<p:graphicFrame><p:nvGraphicFramePr><p:cNvPr id="3" name="T"/><p:cNvGraphicFramePr/><p:nvPr/></p:nvGraphicFramePr><p:xfrm/><a:graphic><a:graphicData><a:tbl>` +
		`<a:tr>` + cell(ap(0, ar("Head"))) + `</a:tr><a:tr>` + cell(`<a:p>`+ar("one")+`<a:br/>`+ar("two")+`</a:p>`+ap(0, ar("three"))) + `</a:tr></a:tbl></a:graphicData></a:graphic></p:graphicFrame>`
	doc, err := extract(bg, FormatPPTX, pptxPackage(t, []string{title + table}, nil), Options{MaxOutput: 1 << 20}, defaultLimits())
	if err != nil || !strings.Contains(doc.Markdown, "## Slide 1: Quarterly Results 2026\n") || !strings.Contains(doc.Markdown, "| one<br>two<br>three |") {
		t.Fatalf("%q %v", doc.Markdown, err)
	}
}
