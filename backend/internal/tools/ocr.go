package tools

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/owncloud/ocis-agent/backend/internal/ocr"
	"github.com/owncloud/ocis-agent/backend/internal/textcap"
)

// Recognizer reads the text of a PDF; *ocr.Client implements it.
type Recognizer interface {
	Recognize(ctx context.Context, pdf []byte, pages int) (ocr.Result, error)
}

var _ Recognizer = (*ocr.Client)(nil)

// OCR configures the text recognition of PDFs without a text layer. The
// whole file goes to the operator's endpoint; what comes back is untrusted
// file data, cut and charged like extracted text.
type OCR struct {
	Client   Recognizer
	MaxPages int   // pages recognised per file
	MaxBytes int64 // largest file sent
	JobPages int   // pages recognised per job and claim
	// Log, if set, gets a line with the user id and a fixed category for
	// every failed recognition (never an error's text).
	Log *slog.Logger
}

// Fixed texts of text recognition.
const (
	ocrNote         = "*(Text recognised by OCR from a PDF without a text layer; it may contain recognition errors.)*"
	ocrMorePages    = "… more pages not recognised"
	ocrTruncated    = "\n\n… (truncated)"
	ocrUnavailable  = "text recognition is not available right now"
	ocrFailed       = "text recognition failed"
	ocrNoText       = "text recognition returned no text"
	ocrJobPagesUsed = "the job's text recognition allowance is used up"
)

// ocrPageBytes is the Markdown a recognised page is expected to give: a
// dense page of text is about 3,000 characters. No more pages are asked for
// (and billed) than the kept text can hold at that rate; the rest are
// marked as not recognised.
const ocrPageBytes = 3 << 10

// ocrPagesFor returns how many pages fit into out bytes of Markdown, at
// least one.
func ocrPagesFor(out int) int { return max(1, (out-512)/ocrPageBytes) }

// recognition is the outcome of recognise: Markdown, or a fixed note why
// there is none.
type recognition struct {
	markdown  string
	pages     int    // pages that came back
	limit     string // the summary's note when a cap left pages out
	truncated bool
	note      string
}

// takePages counts up to n pages against the job and returns how many it
// may ask for. A nil budget is no job cap beyond JobPages.
func (o *OCR) takePages(b *ReadBudget, n int) int {
	n = min(n, o.JobPages)
	if b == nil {
		return max(0, n)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	n = min(n, max(0, o.JobPages-b.ocrPages))
	b.ocrPages += n
	return n
}

// refundPages gives back pages the endpoint did not process.
func (b *ReadBudget) refundPages(n int) {
	if b == nil || n <= 0 {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.ocrPages = max(0, b.ocrPages-n)
}

// ocrCategory is the fixed log category of a failed recognition.
func ocrCategory(err error) string {
	switch {
	case errors.Is(err, ocr.ErrAuth):
		return "auth"
	case errors.Is(err, ocr.ErrRejected):
		return "rejected"
	case errors.Is(err, ocr.ErrMalformed):
		return "malformed"
	case errors.Is(err, ocr.ErrTooLarge):
		return "too_large"
	case errors.Is(err, ocr.ErrUnavailable):
		return "unavailable"
	}
	return "other"
}

// recognise sends a PDF of total pages (more: the page walk stopped early,
// so there are more) to the endpoint, at most MaxPages of them, what fits
// into out bytes and what the job has left, and builds Markdown of at most
// out bytes. The pages asked for count against the job (an endpoint may
// bill a call that failed); after an answer only the pages it processed
// count. Only a context error is returned as an error.
func (o *OCR) recognise(ctx context.Context, userID string, b *ReadBudget, data []byte, total int, more bool, out int) (recognition, error) {
	if int64(len(data)) > o.MaxBytes {
		return recognition{note: fmt.Sprintf("the file is larger than the text recognition limit of %d bytes", o.MaxBytes)}, nil
	}
	fit := ocrPagesFor(out)
	want := min(max(total, 1), o.MaxPages, ocr.MaxPages, fit)
	n := o.takePages(b, want)
	if n == 0 {
		return recognition{note: ocrJobPagesUsed}, nil
	}
	res, err := o.Client.Recognize(ctx, data, n)
	switch {
	case errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded):
		return recognition{}, fmt.Errorf("tools: recognise a document: %w", err)
	case err != nil:
		if o.Log != nil {
			o.Log.Warn("text recognition failed", "user", userID, "category", ocrCategory(err))
		}
		if errors.Is(err, ocr.ErrUnavailable) {
			return recognition{note: ocrUnavailable}, nil
		}
		return recognition{note: ocrFailed}, nil
	}
	b.refundPages(n - res.Processed)
	if len(res.Pages) == 0 {
		return recognition{note: ocrNoText}, nil
	}
	var sb strings.Builder
	sb.WriteString(ocrNote)
	for _, p := range res.Pages {
		sb.WriteString("\n\n<!-- page " + strconv.Itoa(p.Index+1) + " -->\n\n")
		sb.WriteString(cleanRecognised(p.Markdown))
	}
	r := recognition{pages: len(res.Pages)}
	if n < total || more {
		sb.WriteString("\n\n" + ocrMorePages)
		switch {
		case n >= total: // only the page walk's cap
		case n < want:
			r.limit = ", the job's text recognition allowance left out the rest"
		case want == o.MaxPages:
			r.limit = fmt.Sprintf(", at most %d pages per file", o.MaxPages)
		case want == fit:
			r.limit = fmt.Sprintf(", at most %d pages fit in the text kept", fit)
		}
	}
	r.markdown = sb.String()
	if len(r.markdown) > out {
		r.markdown = textcap.Cut(r.markdown, out-len(ocrTruncated)) + ocrTruncated
		r.truncated = true
	}
	return r, nil
}

// cleanRecognised makes recognised text valid UTF-8 without control
// characters other than tab and line feed. It stays untrusted: the runner
// fences it like any file content.
func cleanRecognised(s string) string {
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "�")
	}
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	return strings.Map(func(r rune) rune {
		if (r < 0x20 && r != '\n' && r != '\t') || r == 0x7f {
			return -1
		}
		return r
	}, s)
}
