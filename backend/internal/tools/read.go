package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/owncloud/ocis-agent/backend/internal/doctext"
	"github.com/owncloud/ocis-agent/backend/internal/ocisclient"
)

const (
	schemaNone = `{"type":"object","properties":{},"additionalProperties":false}`
	schemaPath = `{"type":"object","properties":{"path":{"type":"string","description":"Absolute path in the user's personal space, starting with /"}},"required":["path"],"additionalProperties":false}`
)

// base implements the descriptive half of Tool for the tools in this package.
type base struct {
	name, desc, schema string
	risk               Risk
}

func (b base) Name() string              { return b.name }
func (b base) Description() string       { return b.desc }
func (b base) Schema() json.RawMessage   { return json.RawMessage(b.schema) }
func (b base) Risk(json.RawMessage) Risk { return b.risk }
func (b base) AutoAllowed() bool         { return false }

type pathArgs struct {
	Path string `json:"path"`
}

func parsePath(raw json.RawMessage) (string, error) {
	a, err := parse[pathArgs](raw)
	if err != nil {
		return "", err
	}
	return cleanPath(a.Path)
}

// fmtEntry renders one entry as kind, size, modified, etag and path, separated
// by tabs. It goes into a Block: names are untrusted. C0 controls in names
// (newline, tab) are rejected upstream by ocisclient (hrefToPath), and
// visibleName escapes the other characters that break or reorder lines, so a
// name cannot forge extra lines or columns inside the Block.
func fmtEntry(e ocisclient.Entry) string {
	kind := "f"
	if e.Dir {
		kind = "d"
	}
	return fmt.Sprintf("%s\t%d\t%s\t%s\t%s", kind, e.Size, e.ModTime.UTC().Format(time.RFC3339), visibleName(e.ETag), visibleName(e.Path))
}

// mapErr turns an oCIS error into a refusal the model can read, or passes it
// through wrapped (so errors.Is still finds ocisclient.ErrUnauthorized).
func mapErr(err error, what string) error {
	switch {
	case errors.Is(err, ocisclient.ErrNotFound):
		return refuse("%s does not exist", what)
	case errors.Is(err, ocisclient.ErrNotDir):
		return refuse("%s is not a folder", what)
	case errors.Is(err, ocisclient.ErrTooLarge):
		return refuse("%s is too large to process", what)
	case errors.Is(err, ocisclient.ErrForbidden):
		return refuse("access to %s is not allowed", what)
	}
	return fmt.Errorf("tools: %s: %w", what, err)
}

// --- files.list_spaces ---

type listSpaces struct{ base }

// NewListSpaces returns files.list_spaces. The agent can use the personal
// space only, so there is nothing to choose and no id to reveal.
func NewListSpaces() Tool {
	return listSpaces{base{
		name:   "files.list_spaces",
		desc:   "List the spaces the agent can use. In this version that is only the user's personal space.",
		schema: schemaNone, risk: RiskRead,
	}}
}

func (listSpaces) Prepare(_ context.Context, _ Env, raw json.RawMessage) (Prepared, error) {
	_, err := parse[struct{}](raw)
	return Prepared{}, err
}

func (listSpaces) Execute(_ context.Context, _ Env, raw json.RawMessage, _ ExecInfo) (Result, error) {
	if _, err := parse[struct{}](raw); err != nil {
		return Result{}, err
	}
	return Result{Summary: "1 space: the user's personal space (the only space the agent can use)"}, nil
}

// --- files.list ---

type listTool struct{ base }

// NewList returns files.list.
func NewList() Tool {
	return listTool{base{
		name:   "files.list",
		desc:   "List the files and folders directly inside a folder of the personal space.",
		schema: schemaPath, risk: RiskRead,
	}}
}

func (listTool) Prepare(_ context.Context, _ Env, raw json.RawMessage) (Prepared, error) {
	_, err := parsePath(raw)
	return Prepared{}, err
}

func (listTool) Execute(ctx context.Context, env Env, raw json.RawMessage, _ ExecInfo) (Result, error) {
	p, err := parsePath(raw)
	if err != nil {
		return Result{}, err
	}
	entries, err := env.Files.List(ctx, env.Creds, env.DriveID, p)
	if err != nil {
		return Result{}, mapErr(err, p)
	}
	total := len(entries)
	limit := env.limits().MaxItems
	summary := fmt.Sprintf("%d item(s)", total)
	if total > limit {
		entries = entries[:limit]
		summary = fmt.Sprintf("%d item(s), truncated (%d in total)", limit, total)
	}
	lines := make([]string, len(entries))
	for i, e := range entries {
		lines[i] = fmtEntry(e)
	}
	return Result{Summary: summary, Blocks: []Block{{Source: "listing", Path: p, Content: strings.Join(lines, "\n")}}}, nil
}

// --- files.stat ---

type statTool struct{ base }

// NewStat returns files.stat.
func NewStat() Tool {
	return statTool{base{
		name:   "files.stat",
		desc:   "Show the type, size, modification time and ETag of a file or folder.",
		schema: schemaPath, risk: RiskRead,
	}}
}

func (statTool) Prepare(_ context.Context, _ Env, raw json.RawMessage) (Prepared, error) {
	_, err := parsePath(raw)
	return Prepared{}, err
}

func (statTool) Execute(ctx context.Context, env Env, raw json.RawMessage, _ ExecInfo) (Result, error) {
	p, err := parsePath(raw)
	if err != nil {
		return Result{}, err
	}
	e, err := env.Files.Stat(ctx, env.Creds, env.DriveID, p)
	if err != nil {
		return Result{}, mapErr(err, p)
	}
	summary := "folder"
	if !e.Dir {
		summary = fmt.Sprintf("file, %d bytes", e.Size)
	}
	return Result{Summary: summary, Blocks: []Block{{Source: "metadata", Path: p, Content: fmtEntry(e)}}}, nil
}

// --- files.read_text ---

// MaxDocumentBytes caps the Markdown of one converted document. The runner
// omits a block over 64 KiB from the model's view, so a longer conversion
// would cost read budget and show nothing; cut below that, it ends in a
// truncation marker instead.
const MaxDocumentBytes = 60 << 10

// MinDocumentBudget is the read budget a file with a document's name needs:
// below it the file is not downloaded (a conversion would buy nothing).
const MinDocumentBudget = 4 << 10

// MinConversionCharge is what every conversion costs at least (capped by
// the remaining budget), and MaxConversions caps the conversions of a job
// per claim (budgets are fresh per claim; a job has at most MaxRuns
// claims): a worker process is not free even for a short document.
const (
	MinConversionCharge = 16 << 10
	MaxConversions      = 50
)

// FailedDocumentCharge is what a failed conversion costs at least (capped by
// the remaining budget): a timeout costs exactly this, an unreadable
// document its size if that is more. MaxFailedDocuments failed conversions
// end the document reads of a job, so small hostile files cannot keep the
// worker slots busy for minutes.
const (
	FailedDocumentCharge = 64 << 10
	MaxFailedDocuments   = 20
)

const (
	tooManyFailures    = "too many documents could not be read in this job; no more are converted"
	tooManyConversions = "this job has converted as many documents as it may; no more are converted"
)

// normETag returns an ETag without a weak marker and quotes, so the forms
// PROPFIND and GET send compare equal.
func normETag(e string) string {
	return strings.Trim(strings.TrimPrefix(e, "W/"), `"`)
}

// extractDocument converts a document (a variable for tests), and
// beforeGet runs before the download (tests only). Production code only
// reads them, so concurrent jobs do not race; tests set them while no
// Execute runs, and no test in this package runs in parallel (t.Parallel):
// keep it that way, or inject them through Env.
var (
	extractDocument = doctext.Extract
	beforeGet       func()
)

const readTextDesc = "Read a file of the personal space. Text and Markdown files come as they are; " +
	"PDF, DOCX, XLSX, PPTX, ODT, ODS and ODP files as Markdown converted from the document " +
	"(#, | and * are structure, not file text; PDF pages start with <!-- page n -->). Binary and very large files: metadata only."

type readText struct{ base }

// NewReadText returns files.read_text.
func NewReadText() Tool {
	return readText{base{
		name:   "files.read_text",
		desc:   readTextDesc,
		schema: schemaPath, risk: RiskRead,
	}}
}

func (readText) Prepare(_ context.Context, _ Env, raw json.RawMessage) (Prepared, error) {
	_, err := parsePath(raw)
	return Prepared{}, err
}

func metadataResult(summary string, e ocisclient.Entry) Result {
	return Result{Summary: summary, Blocks: []Block{{Source: "metadata", Path: e.Path, Content: fmtEntry(e)}}}
}

func (readText) Execute(ctx context.Context, env Env, raw json.RawMessage, _ ExecInfo) (Result, error) {
	p, err := parsePath(raw)
	if err != nil {
		return Result{}, err
	}
	if env.Reads == nil {
		// a nil budget is no cap at all, so the per-job conversion and
		// failure caps would be off too: the runner always sets one
		return Result{}, refuse("files.read_text has no read budget in this job")
	}
	st, err := env.Files.Stat(ctx, env.Creds, env.DriveID, p)
	if err != nil {
		return Result{}, mapErr(err, p)
	}
	if st.Dir {
		return Result{}, refuse("%s is a folder; use files.list", p)
	}
	limit := env.limits().MaxReadBytes
	if st.Size > limit {
		return metadataResult(fmt.Sprintf("the file is %d bytes, larger than the read limit of %d; metadata only", st.Size, limit), st), nil
	}
	// Nothing is downloaded that the budget could not pay for: a file larger
	// than what is left, or one with a document's name below
	// MinDocumentBudget, is refused first.
	docName := doctext.DocumentName(p)
	// (an empty file costs nothing and is read even with no budget left)
	if left := env.Reads.Remaining(); st.Size > 0 && (st.Size > left || docName && left < MinDocumentBudget) {
		return Result{}, refuse("the job's read budget is used up")
	}
	convert := docName
	if e := normETag(st.ETag); docName && e != "" {
		if verdict, ok := env.Reads.verdict(p + "\x00" + e); ok {
			if errors.Is(verdict, doctext.ErrUnreadable) {
				return Result{}, refuse("%s", verdict.Error())
			}
			convert = false // not a document: text or binary
		}
	}
	if beforeGet != nil {
		beforeGet()
	}
	data, etag, err := env.Files.Get(ctx, env.Creds, env.DriveID, p, limit)
	if errors.Is(err, ocisclient.ErrTooLarge) { // it grew since the stat
		return metadataResult(fmt.Sprintf("the file is larger than the read limit of %d; metadata only", limit), st), nil
	}
	if err != nil {
		return Result{}, mapErr(err, p)
	}
	if int64(len(data)) > env.Reads.Remaining() { // it grew since the stat
		return Result{}, refuse("the job's read budget is used up")
	}
	if normETag(etag) != normETag(st.ETag) {
		// another version than the stat's: the stat's verdict says nothing
		// about it (readDocument checks the download's own)
		convert = docName
	}
	if convert && doctext.Candidate(p, data) {
		res, err := readDocument(ctx, env, p, normETag(etag), data, limit)
		if !errors.Is(err, doctext.ErrNotDocument) {
			return res, err
		}
	}
	if !utf8.Valid(data) || strings.ContainsRune(string(data), 0) {
		return metadataResult("binary file, metadata only", st), nil
	}
	if err := env.Reads.Take(int64(len(data))); err != nil {
		return Result{}, refuse("the job's read budget is used up")
	}
	return Result{
		Summary: fmt.Sprintf("read %d bytes", len(data)),
		Blocks:  []Block{{Source: "file", Path: p, SHA256: sha256Hex(data), Content: string(data)}},
	}, nil
}

// readDocument converts a PDF or office document to Markdown, cut at the
// read limit, the job's remaining read budget and MaxDocumentBytes. The
// Markdown is untrusted like any file content; the refusals are fixed texts.
// An unreadable document is charged its size (at least
// FailedDocumentCharge) and remembered for the downloaded version (etag);
// a timeout says nothing about the file, so it is charged
// FailedDocumentCharge and not remembered. ErrNotDocument passes through
// (and is remembered): the caller treats the file as text or binary.
func readDocument(ctx context.Context, env Env, p, etag string, data []byte, limit int64) (Result, error) {
	key := p + "\x00" + etag
	if verdict, ok := env.Reads.verdict(key); ok && etag != "" {
		if errors.Is(verdict, doctext.ErrNotDocument) {
			return Result{}, verdict
		}
		// the version the download returned was judged before (the stat
		// named another): refused, and the download is charged like every
		// refusal after it
		env.Reads.Charge(int64(len(data)))
		return Result{}, refuse("%s", verdict.Error())
	}
	// a refusal here comes after the download (only the content tells a
	// document from text with a document's name), so it is charged the
	// file's size: no download is free
	if env.Reads.failures() >= MaxFailedDocuments {
		env.Reads.Charge(int64(len(data)))
		return Result{}, refuse(tooManyFailures)
	}
	left := env.Reads.Remaining()
	if left < MinDocumentBudget {
		env.Reads.Charge(int64(len(data)))
		return Result{}, refuse("the job's read budget is used up")
	}
	if !env.Reads.startConversion(MaxConversions) {
		env.Reads.Charge(int64(len(data)))
		return Result{}, refuse(tooManyConversions)
	}
	out := min(limit, left, MaxDocumentBytes)
	doc, err := extractDocument(ctx, p, data, doctext.Options{MaxOutput: int(out), Owner: env.UserID})
	switch {
	case errors.Is(err, doctext.ErrKilled):
		// killed with the file (the OOM killer): nothing is known about
		// the file, so it is not remembered, but the work was done and
		// the download is charged, at least MinConversionCharge
		env.Reads.Charge(max(int64(len(data)), MinConversionCharge))
		return Result{}, refuse("%s", doctext.ErrUnavailable.Error())
	case errors.Is(err, doctext.ErrUnavailable):
		// no worker could start: not counted and not remembered, but the
		// download is charged like every refusal after it
		env.Reads.endConversion()
		env.Reads.Charge(int64(len(data)))
		return Result{}, refuse("%s", doctext.ErrUnavailable.Error())
	case errors.Is(err, doctext.ErrUnreadable):
		env.Reads.fail(max(int64(len(data)), FailedDocumentCharge))
		if etag != "" {
			env.Reads.remember(key, doctext.ErrUnreadable)
		}
		return Result{}, refuse("%s", doctext.ErrUnreadable.Error())
	case errors.Is(err, doctext.ErrTimeout):
		env.Reads.fail(FailedDocumentCharge)
		return Result{}, refuse("%s", doctext.ErrTimeout.Error())
	case errors.Is(err, doctext.ErrNotDocument):
		// deliberately charged before the caller's Take of the text: a
		// worker ran, which costs MinConversionCharge whatever comes of
		// the file, and the text (or binary answer) is then charged or
		// refused on its own, as for any other file
		env.Reads.Charge(MinConversionCharge)
		if etag != "" {
			env.Reads.remember(key, doctext.ErrNotDocument)
		}
		return Result{}, err
	case errors.Is(err, doctext.ErrInterrupted):
		// the request ended after the worker had the file: the work was
		// done, so the conversion counts and costs its minimum
		env.Reads.Charge(MinConversionCharge)
		return Result{}, fmt.Errorf("tools: read a document: %w", err)
	case err != nil: // the context ended before the worker had the file
		env.Reads.endConversion()
		env.Reads.Charge(int64(len(data)))
		return Result{}, fmt.Errorf("tools: read a document: %w", err)
	}
	if doc.NoTextLayer && doc.Format == doctext.FormatPDF && env.OCR != nil {
		rec, err := env.OCR.recognise(ctx, env.UserID, env.Reads, data, doc.Pages, doc.PagesMore, int(out))
		if err != nil {
			// the conversion was done: it costs its minimum
			env.Reads.Charge(MinConversionCharge)
			return Result{}, err
		}
		if rec.note == "" {
			return documentResult(env, p, rec.markdown,
				fmt.Sprintf("PDF document without a text layer, text recognised by OCR: %d bytes from %d of %s page(s) of a file of %d bytes",
					len(rec.markdown), rec.pages, pageCount(doc), len(data))+rec.limit+truncNote(rec.truncated, out, limit))
		}
		return documentResult(env, p, doc.Markdown,
			docSummary(doc, len(data), out, limit)+"; the PDF has little or no text layer (maybe scanned); "+rec.note)
	}
	summary := docSummary(doc, len(data), out, limit)
	if doc.NoTextLayer {
		summary += "; the PDF has little or no text layer (maybe scanned)"
	}
	return documentResult(env, p, doc.Markdown, summary)
}

// pageCount is a PDF's page count for a summary.
func pageCount(doc doctext.Doc) string {
	if doc.PagesMore {
		return strconv.Itoa(doc.Pages) + " or more"
	}
	return strconv.Itoa(doc.Pages)
}

// docSummary describes a converted document; the fixed limits are named
// first, since they would cut it with any budget.
func docSummary(doc doctext.Doc, size int, out, limit int64) string {
	return fmt.Sprintf("%s document converted to Markdown: %d bytes from a file of %d bytes", doc.Format, len(doc.Markdown), size) +
		truncNote(doc.Truncated, out, limit)
}

func truncNote(truncated bool, out, limit int64) string {
	if !truncated {
		return ""
	}
	switch out {
	case MaxDocumentBytes:
		return fmt.Sprintf(", truncated at the per-document limit of %d bytes", MaxDocumentBytes)
	case limit:
		return fmt.Sprintf(", truncated at the read limit of %d bytes", limit)
	default:
		return ", truncated at the job's read budget"
	}
}

// documentResult charges the Markdown against the read budget (at least
// MinConversionCharge in all) and returns it as the file's block.
func documentResult(env Env, p, md, summary string) (Result, error) {
	if err := env.Reads.Take(int64(len(md))); err != nil {
		return Result{}, refuse("the job's read budget is used up")
	}
	env.Reads.Charge(MinConversionCharge - int64(len(md)))
	return Result{
		Summary: summary,
		Blocks:  []Block{{Source: "file", Path: p, SHA256: sha256Hex([]byte(md)), Content: md}},
	}, nil
}
