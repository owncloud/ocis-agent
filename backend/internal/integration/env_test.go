//go:build unix

package integration

import (
	"encoding/base64"
	"os"
	"strings"
	"testing"

	"github.com/owncloud/ocis-agent/backend/internal/config"
)

// sidecarEnv is the whole environment of the sidecar the harness starts, built
// in one place so a unit test can check it without the dev stack (PATH, HOME
// and TMPDIR come from the host).
func sidecarEnv(base, key, dataDir, apiAddr, debugAddr, llmURL string) []string {
	return []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + os.Getenv("HOME"),
		"TMPDIR=" + os.TempDir(),
		"AGENT_OCIS_URL=" + base,
		"AGENT_ALLOWED_ORIGIN=" + base,
		"AGENT_INSECURE=true",
		"AGENT_MASTER_KEY=" + key,
		"AGENT_DATA_DIR=" + dataDir,
		"AGENT_HTTP_ADDR=" + apiAddr,
		"AGENT_DEBUG_ADDR=" + debugAddr,
		"AGENT_ROLES=api,worker",
		"AGENT_LLM_BASE_URL=" + llmURL,
		"AGENT_LLM_MODEL=fake-model",
		"AGENT_LLM_TIMEOUT=10s",
		"AGENT_LLM_IDLE_TIMEOUT=5s", // must be below the total timeout; 5s is the lowest value config accepts
		"AGENT_WORKERS=2",
		"AGENT_LEASE_TTL=30s",
		"AGENT_SHUTDOWN_DRAIN=5s",
		"AGENT_TOKEN_SWEEP_INTERVAL=1m",
		"AGENT_API_RATE=50",
		"AGENT_API_BURST=200",
		"AGENT_LOG_LEVEL=debug",
	}
}

// TestSidecarEnvIsAccepted checks the harness environment against
// config.Load only (for example an idle timeout below the total LLM
// timeout). Start-up also runs the checks of app.Build, which this test
// does not cover.
func TestSidecarEnvIsAccepted(t *testing.T) {
	key := base64.StdEncoding.EncodeToString(make([]byte, 32))
	env := sidecarEnv("https://localhost:9443", key, t.TempDir(), "127.0.0.1:1", "127.0.0.1:2", "http://127.0.0.1:3/v1")
	vars := map[string]string{}
	for _, kv := range env {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			t.Fatalf("malformed entry %q", kv)
		}
		if _, dup := vars[k]; dup {
			t.Fatalf("%s is set twice (entry %q)", k, kv)
		}
		vars[k] = v
	}
	if _, err := config.Load(func(k string) string { return vars[k] }); err != nil {
		t.Fatalf("config.Load refuses the harness environment: %v", err)
	}
}
