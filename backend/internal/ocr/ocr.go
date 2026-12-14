// Package ocr is a client for a text recognition (OCR) endpoint with the
// shape of Mistral's POST /v1/ocr. files.read_text uses it for PDFs without
// a text layer. The file leaves the sidecar to that endpoint, which the
// operator chooses. Its answer is untrusted data like any file content.
package ocr

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/owncloud/ocis-agent/backend/internal/llm"
)

// Errors. They never carry a response body, a URL or the key.
var (
	ErrInvalid     = errors.New("ocr: invalid request")
	ErrAuth        = errors.New("ocr: the endpoint refused the credentials")
	ErrUnavailable = errors.New("ocr: the endpoint is unavailable")
	ErrRejected    = errors.New("ocr: the endpoint rejected the request")
	ErrMalformed   = errors.New("ocr: malformed answer")
	ErrTooLarge    = errors.New("ocr: the answer is too large")
)

const (
	// MaxPages is the most pages one call may ask for (the documented
	// limit of Mistral OCR is 1000 pages per document).
	MaxPages       = 1000
	defaultTimeout = 60 * time.Second
	// the answer carries layout data (bounding boxes, dimensions) next to
	// the Markdown; the tool asks for at most a few dozen pages
	defaultMaxResponse   = 8 << 20
	maxResponseCap       = 64 << 20
	defaultMaxConcurrent = 2
)

// Config configures the client.
type Config struct {
	BaseURL      string     // e.g. https://api.mistral.ai/v1; the client posts to <BaseURL>/ocr
	APIKey       llm.Secret // may be empty only for a loopback host
	Model        string     // e.g. mistral-ocr-latest
	AllowedHosts []string   // egress guard; empty means the base URL's host
	AllowHTTP    bool       // permit http:// for a loopback host
	HTTPClient   *http.Client
	// Timeout bounds one call, reading the answer included (default 60s).
	Timeout time.Duration
	// MaxResponseBytes caps the answer (default 8 MiB).
	MaxResponseBytes int64
	// MaxConcurrent caps the calls in flight (default 2); more wait.
	MaxConcurrent int
}

// Page is the recognised text of one page, as Markdown. Index is 0-based.
type Page struct {
	Index    int
	Markdown string
}

// Result is the answer of one call. Processed is the number of pages the
// endpoint reports as processed (what it bills), or the pages asked for
// when it reports none.
type Result struct {
	Pages     []Page
	Processed int
}

// Client calls the OCR endpoint.
type Client struct {
	endpoint    string
	model       string
	key         *llm.Secret // behind a pointer so printing the client cannot show it
	client      *http.Client
	maxResponse int64
	slots       chan struct{}
}

// New validates the configuration and returns the client.
func New(cfg Config) (*Client, error) {
	u, err := url.Parse(cfg.BaseURL)
	if err != nil || u.Host == "" || u.Hostname() == "" {
		return nil, errors.New("ocr: base URL is not a valid URL")
	}
	switch u.Scheme {
	case "https":
	case "http":
		if !cfg.AllowHTTP || !llm.IsLoopbackHost(u.Host) {
			return nil, errors.New("ocr: base URL must use https (http only for a loopback host)")
		}
	default:
		return nil, errors.New("ocr: base URL must start with https://")
	}
	if u.User != nil || u.ForceQuery || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("ocr: base URL must not contain credentials, a query or a fragment")
	}
	if !llm.ValidModelID(cfg.Model) {
		return nil, errors.New("ocr: the model id is missing or invalid")
	}
	if cfg.APIKey != "" && !llm.ValidAPIKey(string(cfg.APIKey)) {
		return nil, errors.New("ocr: the API key contains characters outside printable ASCII")
	}
	if cfg.APIKey == "" && !llm.IsLoopbackHost(u.Host) {
		return nil, errors.New("ocr: an API key is required for a non-loopback endpoint")
	}
	if !llm.HostAllowed(u.Host, cfg.AllowedHosts) {
		return nil, errors.New("ocr: base URL host is not on the allow-list")
	}
	if cfg.Timeout < 0 || cfg.MaxResponseBytes < 0 || cfg.MaxConcurrent < 0 {
		return nil, errors.New("ocr: negative limits")
	}
	client := &http.Client{}
	if cfg.HTTPClient != nil {
		c := *cfg.HTTPClient
		client = &c
	}
	client.Timeout = cfg.Timeout
	if client.Timeout == 0 {
		client.Timeout = defaultTimeout
	}
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	c := &Client{
		endpoint:    strings.TrimRight(u.String(), "/") + "/ocr",
		model:       cfg.Model,
		client:      client,
		maxResponse: cfg.MaxResponseBytes,
	}
	if c.maxResponse == 0 {
		c.maxResponse = defaultMaxResponse
	}
	c.maxResponse = min(c.maxResponse, maxResponseCap)
	n := cfg.MaxConcurrent
	if n == 0 {
		n = defaultMaxConcurrent
	}
	c.slots = make(chan struct{}, n)
	if cfg.APIKey != "" {
		k := cfg.APIKey
		c.key = &k
	}
	return c, nil
}

type wireRequest struct {
	Model              string       `json:"model"`
	Document           wireDocument `json:"document"`
	Pages              []int        `json:"pages"`
	IncludeImageBase64 bool         `json:"include_image_base64"`
}

type wireDocument struct {
	Type        string `json:"type"`
	DocumentURL string `json:"document_url"`
}

type wireResponse struct {
	Pages *[]struct {
		Index    *int    `json:"index"`
		Markdown *string `json:"markdown"`
	} `json:"pages"`
	UsageInfo struct {
		PagesProcessed *int `json:"pages_processed"`
	} `json:"usage_info"`
}

func statusError(code int) error {
	switch {
	case code == http.StatusOK:
		return nil
	case code == http.StatusUnauthorized || code == http.StatusForbidden:
		return fmt.Errorf("%w: status %d", ErrAuth, code)
	case code == http.StatusTooManyRequests || code == http.StatusRequestTimeout || code >= 500:
		return fmt.Errorf("%w: status %d", ErrUnavailable, code)
	default:
		return fmt.Errorf("%w: status %d", ErrRejected, code)
	}
}

// Recognize sends the PDF and asks for its first pages pages (1 to
// MaxPages). No file name is sent and no images are requested.
func (c *Client) Recognize(ctx context.Context, pdf []byte, pages int) (Result, error) {
	if len(pdf) == 0 || pages < 1 || pages > MaxPages {
		return Result{}, ErrInvalid
	}
	select {
	case c.slots <- struct{}{}:
		defer func() { <-c.slots }()
	case <-ctx.Done():
		return Result{}, fmt.Errorf("ocr: %w", ctx.Err())
	}
	w := wireRequest{
		Model:    c.model,
		Document: wireDocument{Type: "document_url", DocumentURL: "data:application/pdf;base64," + base64.StdEncoding.EncodeToString(pdf)},
		Pages:    make([]int, pages),
	}
	for i := range w.Pages {
		w.Pages[i] = i
	}
	body, err := json.Marshal(w)
	if err != nil {
		return Result{}, ErrInvalid
	}
	hr, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(body))
	if err != nil {
		return Result{}, ErrInvalid
	}
	hr.Header.Set("Content-Type", "application/json")
	hr.Header.Set("Accept", "application/json")
	if c.key != nil {
		hr.Header.Set("Authorization", "Bearer "+c.key.Reveal())
	}
	resp, err := c.client.Do(hr)
	if err != nil {
		if cerr := ctx.Err(); cerr != nil {
			return Result{}, fmt.Errorf("ocr: %w", cerr)
		}
		return Result{}, fmt.Errorf("%w: transport error", ErrUnavailable)
	}
	defer resp.Body.Close()
	if err := statusError(resp.StatusCode); err != nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10)) // reuse the connection
		return Result{}, err
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, c.maxResponse+1))
	if err != nil {
		if cerr := ctx.Err(); cerr != nil {
			return Result{}, fmt.Errorf("ocr: %w", cerr)
		}
		return Result{}, fmt.Errorf("%w: reading the answer failed", ErrUnavailable)
	}
	if int64(len(raw)) > c.maxResponse {
		return Result{}, ErrTooLarge
	}
	return decode(raw, pages)
}

func malformed(what string) error { return fmt.Errorf("%w: %s", ErrMalformed, what) }

// decode checks the answer against the request: every page is one that was
// asked for, at most once, with its Markdown.
func decode(raw []byte, asked int) (Result, error) {
	var w wireResponse
	if err := json.Unmarshal(raw, &w); err != nil {
		return Result{}, malformed("not valid JSON")
	}
	if w.Pages == nil {
		return Result{}, malformed("no pages")
	}
	res := Result{Processed: asked}
	if p := w.UsageInfo.PagesProcessed; p != nil {
		if *p < 0 || *p > asked {
			return Result{}, malformed("bad page count")
		}
		res.Processed = *p
	}
	seen := make(map[int]bool, len(*w.Pages))
	for _, p := range *w.Pages {
		if p.Index == nil || p.Markdown == nil || *p.Index < 0 || *p.Index >= asked || seen[*p.Index] {
			return Result{}, malformed("bad page")
		}
		seen[*p.Index] = true
		res.Pages = append(res.Pages, Page{Index: *p.Index, Markdown: *p.Markdown})
	}
	slices.SortFunc(res.Pages, func(a, b Page) int { return a.Index - b.Index })
	return res, nil
}
