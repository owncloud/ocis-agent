package app

import (
	"net/http"
	"strings"
	"testing"

	"github.com/owncloud/ocis-agent/backend/internal/llm/llmtest"
)

// The process loads the premade skills at start-up and serves them; the
// runner and the API share the one registry.
func TestThePremadeSkillsAreLoadedAndServed(t *testing.T) {
	f := newFixture(t, nil)
	a, err := Build(bg, f.cfg, f.st, Options{Provider: llmtest.New(), Log: quietLog()})
	if err != nil {
		t.Fatal(err)
	}
	if a.skills == nil {
		t.Fatal("no skills registry")
	}
	start(t, a)
	c := newClient(t, a, f.cfg.AllowedOrigin)
	r := c.must(http.StatusOK, login, http.MethodGet, "/agent-api/v1/skills", "")
	if !strings.HasPrefix(strings.TrimSpace(string(r.body)), `{"skills":[`) {
		t.Errorf("GET /skills = %s", r.body)
	}
}
