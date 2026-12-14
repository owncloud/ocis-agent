package ocr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/owncloud/ocis-agent/backend/internal/llm"
)

var bg = context.Background()

func newClient(t *testing.T, h http.HandlerFunc, mod ...func(*Config)) *Client {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	cfg := Config{BaseURL: srv.URL + "/v1", Model: "mistral-ocr-latest", APIKey: llm.Secret("sk-ocr"), AllowHTTP: true}
	for _, m := range mod {
		m(&cfg)
	}
	c, err := New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return c
}

func answer(pages ...string) string {
	var ps []string
	for i, p := range pages {
		b, _ := json.Marshal(p)
		ps = append(ps, fmt.Sprintf(`{"index":%d,"markdown":%s,"images":[],"dimensions":{"dpi":200,"height":2200,"width":1700}}`, i, b))
	}
	return `{"model":"mistral-ocr-2512","pages":[` + strings.Join(ps, ",") + `],"usage_info":{"pages_processed":` + fmt.Sprint(len(pages)) + `,"doc_size_bytes":10}}`
}

// The request is the documented shape of Mistral's POST /v1/ocr: the model,
// the PDF as a base64 data URI in a document_url chunk, the 0-based pages to
// read and no images; the file name is not sent.
func TestRequestShape(t *testing.T) {
	var got map[string]any
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/ocr" || r.Header.Get("Authorization") != "Bearer sk-ocr" ||
			r.Header.Get("Content-Type") != "application/json" {
			t.Errorf("%s %s auth=%q ct=%q", r.Method, r.URL.Path, r.Header.Get("Authorization"), r.Header.Get("Content-Type"))
		}
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Error(err)
		}
		io.WriteString(w, answer("page one", "page two"))
	})
	res, err := c.Recognize(bg, []byte("%PDF-1.7 data"), 2)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"model": "mistral-ocr-latest",
		"document": map[string]any{
			"type":         "document_url",
			"document_url": "data:application/pdf;base64,JVBERi0xLjcgZGF0YQ==",
		},
		"pages":                []any{0.0, 1.0},
		"include_image_base64": false,
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("request = %v\nwant      %v", got, want)
	}
	if len(res.Pages) != 2 || res.Pages[0].Markdown != "page one" || res.Pages[1].Index != 1 || res.Processed != 2 {
		t.Errorf("result = %+v", res)
	}
}

func TestPagesAreSortedAndProcessedIsReported(t *testing.T) {
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"pages":[{"index":2,"markdown":"c"},{"index":0,"markdown":"a"}],"usage_info":{"pages_processed":3}}`)
	})
	res, err := c.Recognize(bg, []byte("%PDF"), 3)
	if err != nil || len(res.Pages) != 2 || res.Pages[0].Markdown != "a" || res.Pages[1].Index != 2 || res.Processed != 3 {
		t.Fatalf("%+v %v", res, err)
	}
}

// Without usage the requested page count is what was asked for, an honest
// upper bound.
func TestMissingUsageCountsTheRequestedPages(t *testing.T) {
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"pages":[{"index":0,"markdown":"a"}]}`)
	})
	res, err := c.Recognize(bg, []byte("%PDF"), 4)
	if err != nil || res.Processed != 4 {
		t.Fatalf("%+v %v", res, err)
	}
}

func TestMalformedAnswers(t *testing.T) {
	for _, body := range []string{
		`not json`,
		`{}`,
		`{"pages":[{"index":0,"markdown":"a"},{"index":0,"markdown":"b"}]}`, // duplicate
		`{"pages":[{"index":2,"markdown":"a"}]}`,                            // not requested
		`{"pages":[{"index":-1,"markdown":"a"}]}`,
		`{"pages":[{"index":0}]}`, // no markdown
		`{"pages":[{"index":0,"markdown":"a"}],"usage_info":{"pages_processed":-1}}`,
		`{"pages":[{"index":0,"markdown":"a"}],"usage_info":{"pages_processed":9}}`, // more than requested
	} {
		c := newClient(t, func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, body) })
		if _, err := c.Recognize(bg, []byte("%PDF"), 2); !errors.Is(err, ErrMalformed) {
			t.Errorf("%s: %v", body, err)
		}
	}
}

func TestStatusErrorsCarryNoBody(t *testing.T) {
	for code, want := range map[int]error{
		401: ErrAuth, 403: ErrAuth, 429: ErrUnavailable, 500: ErrUnavailable, 503: ErrUnavailable, 408: ErrUnavailable,
		400: ErrRejected, 422: ErrRejected, 404: ErrRejected, 302: ErrRejected,
	} {
		c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
			if code == 302 {
				w.Header().Set("Location", "https://elsewhere.example/ocr")
			}
			w.WriteHeader(code)
			io.WriteString(w, "secret body sk-ocr")
		})
		_, err := c.Recognize(bg, []byte("%PDF"), 1)
		if !errors.Is(err, want) || strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), "sk-ocr") {
			t.Errorf("%d: %v", code, err)
		}
	}
}

func TestRedirectsAreNotFollowed(t *testing.T) {
	var hits atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1) }))
	defer other.Close()
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL, http.StatusTemporaryRedirect)
	})
	if _, err := c.Recognize(bg, []byte("%PDF"), 1); !errors.Is(err, ErrRejected) || hits.Load() != 0 {
		t.Fatalf("%v hits=%d", err, hits.Load())
	}
}

func TestTooLargeAnswer(t *testing.T) {
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, answer(strings.Repeat("x", 4096)))
	}, func(c *Config) { c.MaxResponseBytes = 1024 })
	if _, err := c.Recognize(bg, []byte("%PDF"), 1); !errors.Is(err, ErrTooLarge) {
		t.Fatal(err)
	}
}

func TestTimeoutIsAnOutageAndCancelIsTheContext(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}, func(c *Config) { c.Timeout = 100 * time.Millisecond })
	if _, err := c.Recognize(bg, []byte("%PDF"), 1); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("timeout: %v", err)
	}
	ctx, cancel := context.WithCancel(bg)
	time.AfterFunc(20*time.Millisecond, cancel)
	if _, err := c.Recognize(ctx, []byte("%PDF"), 1); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel: %v", err)
	}
}

func TestInvalidCalls(t *testing.T) {
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) { t.Error("no request expected") })
	for _, tc := range []struct {
		data  []byte
		pages int
	}{{nil, 1}, {[]byte("%PDF"), 0}, {[]byte("%PDF"), MaxPages + 1}} {
		if _, err := c.Recognize(bg, tc.data, tc.pages); !errors.Is(err, ErrInvalid) {
			t.Errorf("%d bytes, %d pages: %v", len(tc.data), tc.pages, err)
		}
	}
}

func TestAtMostMaxConcurrentCallsRun(t *testing.T) {
	var running, peak atomic.Int32
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		n := running.Add(1)
		for {
			p := peak.Load()
			if n <= p || peak.CompareAndSwap(p, n) {
				break
			}
		}
		time.Sleep(50 * time.Millisecond)
		running.Add(-1)
		io.WriteString(w, answer("a"))
	}, func(c *Config) { c.MaxConcurrent = 2 })
	done := make(chan error)
	for range 6 {
		go func() { _, err := c.Recognize(bg, []byte("%PDF"), 1); done <- err }()
	}
	for range 6 {
		if err := <-done; err != nil {
			t.Error(err)
		}
	}
	if peak.Load() != 2 {
		t.Errorf("peak = %d, want 2", peak.Load())
	}
}

func TestConfigRefusals(t *testing.T) {
	ok := Config{BaseURL: "https://api.mistral.ai/v1", Model: "mistral-ocr-latest", APIKey: "k"}
	if _, err := New(ok); err != nil {
		t.Fatalf("valid config: %v", err)
	}
	for name, mod := range map[string]func(*Config){
		"http":         func(c *Config) { c.BaseURL = "http://api.mistral.ai/v1"; c.AllowHTTP = true },
		"http off":     func(c *Config) { c.BaseURL = "http://127.0.0.1:9/v1" },
		"ftp":          func(c *Config) { c.BaseURL = "ftp://api.mistral.ai/v1" },
		"query":        func(c *Config) { c.BaseURL = "https://api.mistral.ai/v1?x=1" },
		"credentials":  func(c *Config) { c.BaseURL = "https://u:p@api.mistral.ai/v1" },
		"model":        func(c *Config) { c.Model = "" },
		"model chars":  func(c *Config) { c.Model = "a b" },
		"no key":       func(c *Config) { c.APIKey = "" },
		"key chars":    func(c *Config) { c.APIKey = "a b" },
		"allow-list":   func(c *Config) { c.AllowedHosts = []string{"other.example"} },
		"no host":      func(c *Config) { c.BaseURL = "https:///v1" },
		"bad url":      func(c *Config) { c.BaseURL = "::" },
		"empty":        func(c *Config) { c.BaseURL = "" },
		"concurrency":  func(c *Config) { c.MaxConcurrent = -1 },
		"neg timeout":  func(c *Config) { c.Timeout = -time.Second },
		"neg response": func(c *Config) { c.MaxResponseBytes = -1 },
	} {
		cfg := ok
		mod(&cfg)
		if _, err := New(cfg); err == nil {
			t.Errorf("%s: accepted", name)
		} else if strings.Contains(err.Error(), "sk") {
			t.Errorf("%s: %v", name, err)
		}
	}
	loop := Config{BaseURL: "http://127.0.0.1:9/v1", Model: "m", AllowHTTP: true}
	if _, err := New(loop); err != nil {
		t.Errorf("loopback without a key: %v", err)
	}
}

func TestTheKeyIsNeverPrinted(t *testing.T) {
	c, err := New(Config{BaseURL: "https://api.mistral.ai/v1", Model: "m", APIKey: "sk-very-secret"})
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"%v", "%+v", "%#v"} {
		if s := fmt.Sprintf(f, c); strings.Contains(s, "sk-very-secret") {
			t.Errorf("%s shows the key: %s", f, s)
		}
	}
}

func TestAnAllowedHostIsReached(t *testing.T) {
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, answer("a")) },
		func(c *Config) { c.AllowedHosts = []string{"127.0.0.1"} })
	if _, err := c.Recognize(bg, []byte("%PDF"), 1); err != nil {
		t.Fatalf("allowed host: %v", err)
	}
}

// The default answer cap holds a few megabytes of layout data next to the
// text of the pages asked for.
func TestTheDefaultAnswerCapIsEightMiB(t *testing.T) {
	big := answer(strings.Repeat("x", 7<<20))
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, big) })
	if _, err := c.Recognize(bg, []byte("%PDF"), 1); err != nil {
		t.Fatalf("7 MiB: %v", err)
	}
	c = newClient(t, func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, answer(strings.Repeat("x", 9<<20))) })
	if _, err := c.Recognize(bg, []byte("%PDF"), 1); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("9 MiB: %v", err)
	}
}
