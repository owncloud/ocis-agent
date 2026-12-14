package config

import (
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/owncloud/ocis-agent/backend/internal/llm"
)

// OCRConfig is the text recognition endpoint for PDFs without a text layer
// (the shape of Mistral's POST /v1/ocr). With no AGENT_OCR_* variable set
// it is off. The worker role sends such PDFs there.
type OCRConfig struct {
	BaseURL      string
	APIKey       llm.Secret
	Model        string
	AllowedHosts []string // empty: the host of BaseURL
	AllowHTTP    bool     // true only for an http:// loopback endpoint
	Timeout      time.Duration
	MaxPages     int   // pages recognised per file
	MaxBytes     int64 // largest file sent
	JobPages     int   // pages recognised per job and claim
}

// Enabled reports whether an OCR endpoint is configured.
func (o OCRConfig) Enabled() bool { return o.BaseURL != "" }

func loadOCR(getenv func(string) string) (OCRConfig, error) {
	names := []string{"AGENT_OCR_MODEL", "AGENT_OCR_API_KEY", "AGENT_OCR_API_KEY_FILE", "AGENT_OCR_ALLOWED_HOSTS",
		"AGENT_OCR_TIMEOUT", "AGENT_OCR_MAX_PAGES", "AGENT_OCR_MAX_BYTES", "AGENT_OCR_JOB_PAGES"}
	baseRaw := strings.TrimSpace(getenv("AGENT_OCR_BASE_URL"))
	if baseRaw == "" {
		for _, n := range names {
			if getenv(n) != "" {
				return OCRConfig{}, errors.New("AGENT_OCR_BASE_URL is required when other AGENT_OCR_ variables are set")
			}
		}
		return OCRConfig{}, nil
	}
	var o OCRConfig
	u, err := url.Parse(baseRaw)
	if err != nil || u.Host == "" || u.Hostname() == "" || strings.Contains(u.Host, "%") || (u.Scheme != "http" && u.Scheme != "https") {
		return OCRConfig{}, errors.New("AGENT_OCR_BASE_URL must be an http(s) URL with a host")
	}
	if u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return OCRConfig{}, errors.New("AGENT_OCR_BASE_URL must not contain credentials, a query or a fragment")
	}
	loopback := llm.IsLoopbackHost(u.Host)
	if u.Scheme == "http" {
		if !loopback {
			return OCRConfig{}, errors.New("AGENT_OCR_BASE_URL must use https unless the host is loopback")
		}
		o.AllowHTTP = true
	}
	o.BaseURL = u.Scheme + "://" + u.Host + strings.TrimRight(u.EscapedPath(), "/")

	o.Model = strings.TrimSpace(getenv("AGENT_OCR_MODEL"))
	if o.Model == "" {
		return OCRConfig{}, errors.New("AGENT_OCR_MODEL is required")
	}
	if !llm.ValidModelID(o.Model) {
		return OCRConfig{}, errors.New("AGENT_OCR_MODEL is not a valid model id")
	}

	keyRaw := strings.TrimSpace(getenv("AGENT_OCR_API_KEY"))
	keyFile := getenv("AGENT_OCR_API_KEY_FILE")
	if keyRaw != "" && keyFile != "" {
		return OCRConfig{}, errors.New("AGENT_OCR_API_KEY and AGENT_OCR_API_KEY_FILE are mutually exclusive")
	}
	key := keyRaw
	if keyFile != "" {
		b, err := readFile(keyFile)
		if err != nil {
			return OCRConfig{}, fmt.Errorf("AGENT_OCR_API_KEY_FILE: %w", err)
		}
		if key = strings.TrimSpace(string(b)); key == "" {
			return OCRConfig{}, errors.New("AGENT_OCR_API_KEY_FILE is empty")
		}
	}
	if key != "" && !llm.ValidAPIKey(key) {
		return OCRConfig{}, errors.New("AGENT_OCR_API_KEY (or AGENT_OCR_API_KEY_FILE) must be printable ASCII without spaces or line breaks")
	}
	if key == "" && !loopback {
		return OCRConfig{}, errors.New("AGENT_OCR_API_KEY (or AGENT_OCR_API_KEY_FILE) is required")
	}
	o.APIKey = llm.Secret(key)

	for _, h := range strings.Split(getenv("AGENT_OCR_ALLOWED_HOSTS"), ",") {
		if h = strings.ToLower(strings.TrimSpace(h)); h != "" {
			o.AllowedHosts = append(o.AllowedHosts, h)
		}
	}
	if !llm.HostAllowed(u.Host, o.AllowedHosts) {
		return OCRConfig{}, errors.New("AGENT_OCR_ALLOWED_HOSTS must contain the host of AGENT_OCR_BASE_URL")
	}

	o.Timeout = 60 * time.Second
	if raw := strings.TrimSpace(getenv("AGENT_OCR_TIMEOUT")); raw != "" {
		if o.Timeout, err = time.ParseDuration(raw); err != nil || o.Timeout < 5*time.Second || o.Timeout > 10*time.Minute {
			return OCRConfig{}, errors.New("AGENT_OCR_TIMEOUT must be a duration from 5s to 10m")
		}
	}
	intVar := func(name string, def, lo, hi int64) (int64, error) {
		raw := strings.TrimSpace(getenv(name))
		if raw == "" {
			return def, nil
		}
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || n < lo || n > hi {
			return 0, fmt.Errorf("%s must be a whole number from %d to %d", name, lo, hi)
		}
		return n, nil
	}
	pages, err := intVar("AGENT_OCR_MAX_PAGES", 20, 1, 50)
	if err != nil {
		return OCRConfig{}, err
	}
	if o.MaxBytes, err = intVar("AGENT_OCR_MAX_BYTES", 2<<20, 64<<10, 50<<20); err != nil {
		return OCRConfig{}, err
	}
	job, err := intVar("AGENT_OCR_JOB_PAGES", max(100, pages), 1, 1000)
	if err != nil {
		return OCRConfig{}, err
	}
	if job < pages {
		return OCRConfig{}, errors.New("AGENT_OCR_JOB_PAGES must be at least AGENT_OCR_MAX_PAGES")
	}
	o.MaxPages, o.JobPages = int(pages), int(job)
	return o, nil
}
