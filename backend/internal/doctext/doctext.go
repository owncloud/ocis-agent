// Package doctext converts the text of office documents and PDFs into
// Markdown for files.read_text. Every input is hostile: the zip container,
// the XML and the PDF objects are read under caps (entries, uncompressed
// bytes, XML depth and tokens, rows and columns, pages, time), parsing runs
// with panic recovery under a deadline, and errors are fixed texts that never
// carry parser or file text. The Markdown is for readability only; callers
// still treat it as untrusted data.
package doctext

import (
	"bytes"
	"context"
	"errors"
	"path"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"
)

// Format is a document format Extract converts.
type Format string

// Formats.
const (
	FormatDOCX Format = "DOCX"
	FormatXLSX Format = "XLSX"
	FormatPPTX Format = "PPTX"
	FormatODT  Format = "ODT"
	FormatODS  Format = "ODS"
	FormatODP  Format = "ODP"
	FormatPDF  Format = "PDF"
)

// Fixed errors. Their texts may be shown to the model.
var (
	ErrUnreadable  = errors.New("cannot read this document's text")
	ErrTimeout     = errors.New("reading this document's text took too long")
	ErrNotDocument = errors.New("doctext: not a supported document")
	// ErrUnavailable means no worker could convert the file now (it could
	// not start, or the kernel killed it before the deadline, as the OOM
	// killer does): it says nothing about the file.
	ErrUnavailable = errors.New("documents cannot be read right now")
	// ErrKilled (which also matches ErrUnavailable) means the worker had
	// the file and was killed by a signal before the deadline (the OOM
	// killer): not a verdict on the file, but the work was done.
	ErrKilled error = killedError{}
	// ErrInterrupted comes wrapped with the context's error when the
	// request ended after the worker had the file: the work was done (up
	// to there), unlike an end before the hand-over (the context's error
	// alone).
	ErrInterrupted = errors.New("doctext: the conversion was interrupted")
)

// DefaultTimeout bounds the extraction of one file.
const DefaultTimeout = 10 * time.Second

// Options configure one extraction.
type Options struct {
	// MaxOutput caps the Markdown in bytes, the truncation marker included.
	MaxOutput int
	// Timeout bounds the extraction (DefaultTimeout when zero).
	Timeout time.Duration
	// Owner (such as a user id) shares the worker slots fairly: while
	// another owner waits, an owner holding a slot gets no second one.
	Owner string
}

// Doc is the outcome of a successful extraction.
type Doc struct {
	Format   Format
	Markdown string
	// Truncated reports that the output reached MaxOutput (it ends in a marker).
	Truncated bool
	// NoTextLayer reports a PDF with little or no text (probably scanned).
	NoTextLayer bool
	// Pages is the number of pages of a PDF that were found (at most the
	// page cap); 0 for other formats.
	Pages int
	// PagesMore reports that the PDF has more pages than were found (the
	// page walk stopped at a cap).
	PagesMore bool
}

// limits are the caps of one extraction.
type limits struct {
	maxEntries    int   // zip entries
	maxEntryBytes int64 // uncompressed bytes of one zip entry
	maxUnzipped   int64 // uncompressed bytes of all entries read
	maxDepth      int   // XML nesting
	maxTokens     int64 // XML tokens of the whole document
	maxNodes      int   // nodes of one XML subtree held in memory
	maxRows       int   // rows per table or sheet (header included)
	maxCols       int   // columns per table or sheet
	maxSheets     int   // sheets, slides
	maxPages      int   // PDF pages
	maxPageNodes  int   // PDF page tree nodes visited and kids enumerated
	maxStream     int64 // decoded bytes of one PDF stream
	maxStreams    int64 // decoded bytes of all PDF streams, also per interpretation
	maxObjStm     int64 // decoded bytes of one PDF object stream
	maxOperands   int   // PDF operands between two operators
	maxDecodeWork int64 // PDF string bytes decoded times the size of their font's map
}

func defaultLimits() limits {
	return limits{
		maxEntries:    10000,
		maxEntryBytes: 32 << 20,
		maxUnzipped:   64 << 20,
		maxDepth:      128,
		maxTokens:     4_000_000,
		maxNodes:      200_000,
		maxRows:       500,
		maxCols:       50,
		maxSheets:     200,
		maxPages:      2000,
		maxPageNodes:  100_000,
		maxStream:     8 << 20,
		maxStreams:    64 << 20,
		maxObjStm:     2 << 20,
		maxOperands:   100_000,
		maxDecodeWork: 1 << 31,
	}
}

// run is the state of one extraction. Converters signal failure by
// panicking (fail, errFull, errAbort); extract recovers.
type run struct {
	lim      limits
	w        *writer
	abort    atomic.Bool
	tokens   int64
	unzipped int64
	decoded  int64
	noText   bool
	pages    int    // PDF pages found
	more     bool   // the page walk stopped early
	format   Format // set by Sniff inside the run, for a truncated result
	// tables is the number of tables (sheets) the output is shared by, when
	// the converter knows it; 0 means unknown.
	tables int
}

// tableBytes is the size one table may take: a share of the output, so that
// one huge table or sheet leaves room for the ones after it.
func (r *run) tableBytes() int {
	if r.tables > 0 {
		return max(2048, r.w.max*9/10/r.tables)
	}
	return max(2048, r.w.max/4)
}

var (
	errBad   = &stop{"unreadable"}
	errAbort = &stop{"aborted"}
)

// fail ends the extraction as unreadable.
func fail() { panic(errBad) }

// check ends the extraction once its deadline passed.
func (r *run) check() {
	if r.abort.Load() {
		panic(errAbort)
	}
}

// converters maps a format to its converter, which writes to r.w.
var converters = map[Format]func(r *run, data []byte){}

// extractLocal sniffs and converts a document in this process. It runs in
// the worker child (see Extract); the sniffing is inside the deadline too.
func extractLocal(ctx context.Context, name string, data []byte, opt Options) (Doc, error) {
	return runConverter(ctx, opt, defaultLimits(), func(r *run) {
		f := r.sniff(name, data)
		conv := converters[f]
		if conv == nil {
			panic(errNotDoc)
		}
		r.format = f
		conv(r, data)
	})
}

// extract converts data as format f in this process.
func extract(ctx context.Context, f Format, data []byte, opt Options, lim limits) (Doc, error) {
	conv := converters[f]
	if conv == nil {
		return Doc{}, ErrNotDocument
	}
	return runConverter(ctx, opt, lim, func(r *run) {
		r.format = f
		conv(r, data)
	})
}

var errNotDoc = &stop{"not a document"}

// runConverter runs conv in a goroutine with panic recovery under the
// deadline. A converter that ignores the abort flag keeps its goroutine
// running after the deadline: only the worker process (Extract) bounds that.
func runConverter(ctx context.Context, opt Options, lim limits, conv func(r *run)) (Doc, error) {
	if err := ctx.Err(); err != nil {
		return Doc{}, err
	}
	if opt.Timeout <= 0 {
		opt.Timeout = DefaultTimeout
	}
	if opt.MaxOutput <= 0 {
		opt.MaxOutput = 2 << 20
	}
	r := &run{lim: lim, w: newWriter(opt.MaxOutput)}
	type outcome struct {
		doc Doc
		err error
	}
	done := make(chan outcome, 1)
	go func() {
		var o outcome
		defer func() {
			if p := recover(); p != nil {
				switch p {
				case errFull:
					o = outcome{doc: Doc{Format: r.format, Markdown: r.w.String(), Truncated: true, NoTextLayer: r.noText, Pages: r.pages, PagesMore: r.more}}
				case errAbort:
					o = outcome{err: ErrTimeout}
				case errNotDoc:
					o = outcome{err: ErrNotDocument}
				default:
					o = outcome{err: ErrUnreadable}
				}
			}
			done <- o
		}()
		conv(r)
		o = outcome{doc: Doc{Format: r.format, Markdown: r.w.String(), NoTextLayer: r.noText, Pages: r.pages, PagesMore: r.more}}
	}()
	timer := time.NewTimer(opt.Timeout)
	defer timer.Stop()
	select {
	case o := <-done:
		return o.doc, o.err
	case <-timer.C:
		r.abort.Store(true)
		return Doc{}, ErrTimeout
	case <-ctx.Done():
		r.abort.Store(true)
		return Doc{}, ctx.Err()
	}
}

var (
	magicPDF = []byte("%PDF-")
	magicZip = []byte("PK\x03\x04")
	magicOLE = []byte{0xD0, 0xCF, 0x11, 0xE0, 0xA1, 0xB1, 0x1A, 0xE1}
)

// byExt maps file extensions to formats (the hint).
var byExt = map[string]Format{
	".docx": FormatDOCX, ".docm": FormatDOCX, ".dotx": FormatDOCX,
	".xlsx": FormatXLSX, ".xlsm": FormatXLSX, ".xltx": FormatXLSX,
	".pptx": FormatPPTX, ".pptm": FormatPPTX, ".potx": FormatPPTX,
	".odt": FormatODT, ".ott": FormatODT,
	".ods": FormatODS, ".ots": FormatODS,
	".odp": FormatODP, ".otp": FormatODP,
	".pdf": FormatPDF,
}

// DocumentName reports whether name has the extension of a format Extract
// converts.
func DocumentName(name string) bool { return byExt[strings.ToLower(path.Ext(name))] != "" }

// Sniff returns the document format of data, or "" for anything else (plain
// text, other binaries). The content decides; the extension of name only
// settles a file the content does not identify, so a broken or encrypted
// document named as one is refused instead of shown as binary, while valid
// text stays text whatever its name.
func Sniff(name string, data []byte) Format {
	return (&run{lim: defaultLimits()}).sniff(name, data)
}

// sniff is Sniff on r: a zip is opened under r's abort flag.
func (r *run) sniff(name string, data []byte) Format {
	hint := byExt[strings.ToLower(path.Ext(name))]
	switch {
	case bytes.HasPrefix(data, magicPDF):
		return FormatPDF
	case bytes.HasPrefix(data, magicZip):
		if f := r.sniffZip(data); f != "" {
			return f
		}
		if hint != "" && hint != FormatPDF {
			return hint
		}
		return ""
	case bytes.HasPrefix(data, magicOLE):
		// Encrypted OOXML files are OLE2 containers; legacy .doc/.xls/.ppt
		// files are too, and are not supported.
		if hint != "" && hint != FormatPDF && !strings.HasPrefix(string(hint), "OD") {
			return hint
		}
		return ""
	}
	if utf8.Valid(data) && !bytes.ContainsRune(data, 0) {
		return ""
	}
	return hint
}

// sniffZip identifies an OOXML or ODF package from its entry names.
func (r *run) sniffZip(data []byte) Format {
	// only the mimetype and the package relationships are read here, under
	// smaller caps; the counters are the converter's again afterwards
	lim, unzipped, tokens := r.lim, r.unzipped, r.tokens
	r.lim.maxEntryBytes, r.lim.maxUnzipped = 256<<10, 512<<10
	var f Format
	func() {
		defer func() {
			r.lim, r.unzipped, r.tokens = lim, unzipped, tokens
			if p := recover(); p != nil {
				if s, ours := p.(*stop); ours && s != errBad {
					panic(p) // an abort (the deadline) is not "unidentified"
				}
			}
		}()
		z := r.openZip(data)
		if mt := z.file("mimetype"); mt != nil && mt.UncompressedSize64 < 200 {
			b := z.read("mimetype")
			switch s := strings.TrimSpace(string(b)); {
			case strings.HasPrefix(s, "application/vnd.oasis.opendocument.text"):
				f = FormatODT
			case strings.HasPrefix(s, "application/vnd.oasis.opendocument.spreadsheet"):
				f = FormatODS
			case strings.HasPrefix(s, "application/vnd.oasis.opendocument.presentation"):
				f = FormatODP
			}
			if f != "" {
				return
			}
		}
		main := z.mainPart()
		switch {
		case strings.HasPrefix(main, "word/"):
			f = FormatDOCX
		case strings.HasPrefix(main, "xl/"):
			f = FormatXLSX
		case strings.HasPrefix(main, "ppt/"):
			f = FormatPPTX
		}
	}()
	return f
}

type killedError struct{}

func (killedError) Error() string { return ErrUnavailable.Error() }
func (killedError) Unwrap() error { return ErrUnavailable }
