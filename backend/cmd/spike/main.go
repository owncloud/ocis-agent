// Command spike is a throwaway probe for app-token self-renewal, SSE file events,
// the WebDAV conditional-request behaviour the agent's write tools rely on and
// listing and restoring file versions and trash items. It
// prints a markdown report on stdout. Never print a token: everything goes
// through redact().
package main

import (
	"context"
	"flag"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"
)

func main() {
	var (
		base      = flag.String("base", "", "oCIS base URL through the dev proxy, e.g. https://localhost:9200 (required)")
		user      = flag.String("user", "einstein", "oCIS user")
		pass      = flag.String("pass", "relativity", "oCIS user password (needs PROXY_ENABLE_BASIC_AUTH=true)")
		insecure  = flag.Bool("insecure", true, "skip TLS verification (dev stack uses a self-signed cert)")
		sseWindow = flag.Duration("sse-window", 15*time.Second, "how long to listen for SSE events per run")
		probes    = flag.String("probes", "sse,conditional,restore,renewal", "comma-separated probes to run: sse, conditional, restore, renewal")
	)
	flag.Parse()

	if *base == "" {
		fmt.Fprintln(os.Stderr, "spike: -base is required (the oCIS dev stack URL, e.g. https://localhost:9200); `make spike` passes it")
		os.Exit(1)
	}

	on, err := enabled(*probes)
	if err != nil {
		fmt.Fprintln(os.Stderr, "spike:", err)
		os.Exit(1)
	}
	if err := run(*base, *user, *pass, *insecure, *sseWindow, on); err != nil {
		fmt.Fprintln(os.Stderr, "spike:", err)
		os.Exit(1)
	}
}

func run(base, user, pass string, insecure bool, window time.Duration, on map[string]bool) error {
	ctx := context.Background()
	c := newClient(strings.TrimRight(base, "/"), insecure)
	out := os.Stdout
	owner := cred{user, pass}

	fmt.Fprintf(out, "# Spike report %s\n\n", time.Now().UTC().Format(time.RFC3339))
	fmt.Fprintf(out, "Target: %s as `%s`\n\n", base, user)

	resp, tok, err := c.createToken(ctx, owner, "ocis-agent-spike")
	if err != nil {
		return fmt.Errorf("create first token: %w", err)
	}
	if tok == nil {
		return fmt.Errorf("create first token: status %d body %q (is auth-app running and PROXY_ENABLE_APP_AUTH=true?)",
			resp.status, redact(string(resp.body), pass))
	}
	app := cred{user, tok.Token}
	defer func() {
		_, _ = c.deleteByLabel(ctx, owner, "ocis-agent-spike")
		_, _ = c.deleteByLabel(ctx, owner, "ocis-agent-spike-renewed")
	}()

	fmt.Fprintln(out, "## Setup")
	fmt.Fprintf(out, "- POST /auth-app/tokens authenticated with the user password: **%d** (200 is expected: the handler writes the body before WriteHeader(201))\n", resp.status)
	fmt.Fprintf(out, "- token expires %s, label %q\n", tok.ExpirationDate.Format(time.RFC3339), tok.Label)
	meResp, meErr := c.me(ctx, app)
	fmt.Fprintf(out, "- GET /graph/v1.0/me with the app token (Basic auth): %s\n", status(meResp, meErr))
	if meErr != nil || meResp.status != http.StatusOK {
		return fmt.Errorf("the new app token does not authenticate against Graph (status %s); cannot continue", status(meResp, meErr))
	}
	driveID, err := c.personalDriveID(ctx, app)
	if err != nil {
		return fmt.Errorf("find personal drive: %w", err)
	}
	fmt.Fprintf(out, "- personal drive id: `%s`\n\n", driveID)

	if on["sse"] {
		fmt.Fprintln(out, "## SSE file events")
		probeSSE(ctx, c, "app token (Basic auth)", app, driveID, window, out)
		probeSSE(ctx, c, "user password (control)", owner, driveID, window, out)
	}
	if on["conditional"] {
		probeConditional(ctx, c, app, driveID, out)
	}
	if on["restore"] {
		probeRestore(ctx, c, app, driveID, out)
	}
	// The renewal probe runs last: it deletes the original token when renewal works, which
	// would break the probes above.
	if on["renewal"] {
		probeRenewal(ctx, c, app, tok, out)
	}
	return nil
}

// enabled parses the -probes list; an unknown or missing name is an error.
func enabled(list string) (map[string]bool, error) {
	on := map[string]bool{}
	for _, p := range strings.Split(list, ",") {
		p = strings.TrimSpace(p)
		switch p {
		case "sse", "conditional", "restore", "renewal":
			on[p] = true
		default:
			return nil, fmt.Errorf("unknown probe %q (want sse, conditional, restore or renewal)", p)
		}
	}
	return on, nil
}
