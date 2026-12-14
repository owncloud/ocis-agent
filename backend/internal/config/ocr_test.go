package config

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestOCRIsOffByDefault(t *testing.T) {
	cfg, err := Load(llmEnv(nil))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.OCR.Enabled() {
		t.Fatalf("OCR = %+v", cfg.OCR)
	}
}

func TestOCRLoadsFromTheEnvironment(t *testing.T) {
	cfg, err := Load(llmEnv(map[string]string{
		"AGENT_OCR_BASE_URL":      " https://api.mistral.ai/v1/ ",
		"AGENT_OCR_MODEL":         "mistral-ocr-latest",
		"AGENT_OCR_API_KEY":       " ocr-key ",
		"AGENT_OCR_ALLOWED_HOSTS": "API.mistral.ai, other.example",
	}))
	if err != nil {
		t.Fatal(err)
	}
	o := cfg.OCR
	if !o.Enabled() || o.BaseURL != "https://api.mistral.ai/v1" || o.Model != "mistral-ocr-latest" || o.APIKey.Reveal() != "ocr-key" || o.AllowHTTP {
		t.Fatalf("OCR = %+v", o)
	}
	if want := []string{"api.mistral.ai", "other.example"}; !reflect.DeepEqual(o.AllowedHosts, want) {
		t.Errorf("hosts = %v", o.AllowedHosts)
	}
	if o.Timeout != 60*time.Second || o.MaxPages != 20 || o.MaxBytes != 2<<20 || o.JobPages != 100 {
		t.Errorf("defaults = %+v", o)
	}
	cfg, err = Load(llmEnv(map[string]string{
		"AGENT_OCR_BASE_URL":  "http://127.0.0.1:8000/v1",
		"AGENT_OCR_MODEL":     "local-ocr",
		"AGENT_OCR_TIMEOUT":   "5m",
		"AGENT_OCR_MAX_PAGES": "50",
		"AGENT_OCR_MAX_BYTES": "1048576",
		"AGENT_OCR_JOB_PAGES": "1000",
	}))
	if err != nil {
		t.Fatal(err)
	}
	o = cfg.OCR
	if !o.AllowHTTP || o.APIKey != "" || o.Timeout != 5*time.Minute || o.MaxPages != 50 || o.MaxBytes != 1<<20 || o.JobPages != 1000 {
		t.Fatalf("OCR = %+v", o)
	}
}

func TestOCRKeyFromAFile(t *testing.T) {
	old := readFile
	defer func() { readFile = old }()
	readFile = func(name string) ([]byte, error) {
		if name == "/run/secrets/ocr" {
			return []byte("ocr-file\n"), nil
		}
		return nil, errors.New("open " + name + ": no such file")
	}
	cfg, err := Load(llmEnv(map[string]string{
		"AGENT_OCR_BASE_URL": "https://api.mistral.ai/v1", "AGENT_OCR_MODEL": "m", "AGENT_OCR_API_KEY_FILE": "/run/secrets/ocr",
	}))
	if err != nil || cfg.OCR.APIKey.Reveal() != "ocr-file" {
		t.Fatalf("%+v %v", cfg.OCR, err)
	}
}

func TestOCRRefusals(t *testing.T) {
	old := readFile
	defer func() { readFile = old }()
	readFile = func(name string) ([]byte, error) {
		switch name {
		case "/empty":
			return []byte(" \n"), nil
		case "/badkey":
			return []byte("ocr-secret\nX"), nil
		}
		return nil, errors.New("open " + name + ": no such file")
	}
	ok := map[string]string{"AGENT_OCR_BASE_URL": "https://api.mistral.ai/v1", "AGENT_OCR_MODEL": "m", "AGENT_OCR_API_KEY": "ocr-secret"}
	for _, tc := range []struct {
		over map[string]string
		want string
	}{
		{map[string]string{"AGENT_OCR_BASE_URL": "-"}, "AGENT_OCR_BASE_URL is required"},
		{map[string]string{"AGENT_OCR_BASE_URL": "-", "AGENT_OCR_API_KEY": "-", "AGENT_OCR_MAX_PAGES": "3"}, "AGENT_OCR_BASE_URL is required"},
		{map[string]string{"AGENT_OCR_BASE_URL": "http://api.mistral.ai/v1"}, "https"},
		{map[string]string{"AGENT_OCR_BASE_URL": "ftp://api.mistral.ai/v1"}, "AGENT_OCR_BASE_URL must be"},
		{map[string]string{"AGENT_OCR_BASE_URL": "https://u:p@api.mistral.ai/v1"}, "credentials"},
		{map[string]string{"AGENT_OCR_BASE_URL": "https://api.mistral.ai/v1?x"}, "query"},
		{map[string]string{"AGENT_OCR_MODEL": "-"}, "AGENT_OCR_MODEL is required"},
		{map[string]string{"AGENT_OCR_MODEL": "a b"}, "AGENT_OCR_MODEL is not a valid"},
		{map[string]string{"AGENT_OCR_API_KEY": "-"}, "AGENT_OCR_API_KEY (or AGENT_OCR_API_KEY_FILE) is required"},
		{map[string]string{"AGENT_OCR_API_KEY": "a b"}, "printable ASCII"},
		{map[string]string{"AGENT_OCR_API_KEY_FILE": "/x"}, "mutually exclusive"},
		{map[string]string{"AGENT_OCR_API_KEY": "-", "AGENT_OCR_API_KEY_FILE": "/empty"}, "is empty"},
		{map[string]string{"AGENT_OCR_API_KEY": "-", "AGENT_OCR_API_KEY_FILE": "/badkey"}, "printable ASCII"},
		{map[string]string{"AGENT_OCR_API_KEY": "-", "AGENT_OCR_API_KEY_FILE": "/missing"}, "AGENT_OCR_API_KEY_FILE"},
		{map[string]string{"AGENT_OCR_ALLOWED_HOSTS": "other.example"}, "AGENT_OCR_ALLOWED_HOSTS must contain"},
		{map[string]string{"AGENT_OCR_TIMEOUT": "1s"}, "AGENT_OCR_TIMEOUT"},
		{map[string]string{"AGENT_OCR_TIMEOUT": "11m"}, "AGENT_OCR_TIMEOUT"},
		{map[string]string{"AGENT_OCR_TIMEOUT": "x"}, "AGENT_OCR_TIMEOUT"},
		{map[string]string{"AGENT_OCR_MAX_PAGES": "0"}, "AGENT_OCR_MAX_PAGES"},
		{map[string]string{"AGENT_OCR_MAX_PAGES": "51"}, "AGENT_OCR_MAX_PAGES must be a whole number from 1 to 50"},
		{map[string]string{"AGENT_OCR_MAX_BYTES": "1000"}, "AGENT_OCR_MAX_BYTES"},
		{map[string]string{"AGENT_OCR_MAX_BYTES": "60000000"}, "AGENT_OCR_MAX_BYTES"},
		{map[string]string{"AGENT_OCR_JOB_PAGES": "0"}, "AGENT_OCR_JOB_PAGES"},
		{map[string]string{"AGENT_OCR_JOB_PAGES": "1001"}, "AGENT_OCR_JOB_PAGES must be a whole number from 1 to 1000"},
		{map[string]string{"AGENT_OCR_MAX_PAGES": "30", "AGENT_OCR_JOB_PAGES": "20"}, "AGENT_OCR_JOB_PAGES must be at least"},
	} {
		m := map[string]string{}
		for k, v := range ok {
			m[k] = v
		}
		for k, v := range tc.over {
			if v == "-" {
				delete(m, k)
			} else {
				m[k] = v
			}
		}
		_, err := Load(llmEnv(m))
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%v: err = %v, want %q", tc.over, err, tc.want)
		} else if strings.Contains(err.Error(), "ocr-secret") {
			t.Errorf("%v: the error shows the key: %v", tc.over, err)
		}
	}
}
