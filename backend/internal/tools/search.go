package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/owncloud/ocis-agent/backend/internal/memory"
	"github.com/owncloud/ocis-agent/backend/internal/ocisclient"
)

const (
	schemaSearch = `{"type":"object","properties":{` +
		`"query":{"type":"string","maxLength":200,"description":"Words to look for, separated by spaces (at most 8). Every word must occur in the name (or, where the server indexes content, in the content). * and ? are wildcards."},` +
		`"folder":{"type":"string","description":"Optional: search only below this folder of the personal space; default the whole space"},` +
		`"limit":{"type":"integer","minimum":1,"maximum":50,"description":"Optional: most results to return; default 20"}` +
		`},"required":["query"],"additionalProperties":false}`

	searchMaxQueryBytes = 200
	searchDefaultLimit  = 20
	searchMaxLimit      = 50
	// searchSnippetBytes caps the match snippet of one line.
	searchSnippetBytes = 300
)

type searchArgs struct {
	Query  string  `json:"query"`
	Folder *string `json:"folder"`
	Limit  *int    `json:"limit"`
}

type searchCall struct {
	terms  []string
	folder string
	limit  int
}

type searchTool struct{ base }

// NewSearch returns files.search: oCIS's own search of the personal space.
func NewSearch() Tool {
	return searchTool{base{
		name: "files.search",
		desc: "Search the personal space with the server's search: every word of the query must occur in the name " +
			"(or the content, where indexed). Lines: kind, size, modified, ETag (-), ref, path, tab-separated, maybe \"match: snippet\". " +
			"Cite a file as [[file:<ref>]].",
		schema: schemaSearch, risk: RiskRead,
	}}
}

func (searchTool) parse(raw json.RawMessage) (searchCall, error) {
	a, err := parse[searchArgs](raw)
	if err != nil {
		return searchCall{}, err
	}
	c := searchCall{folder: "/", limit: searchDefaultLimit}
	q := a.Query
	switch {
	case strings.TrimSpace(q) == "":
		return searchCall{}, invalid("a query is required")
	case len(q) > searchMaxQueryBytes:
		return searchCall{}, invalid("the query is longer than %d bytes", searchMaxQueryBytes)
	case !utf8.ValidString(q):
		return searchCall{}, invalid("the query is not valid UTF-8")
	case strings.ContainsFunc(q, hiddenRune):
		return searchCall{}, invalid("the query contains control, invisible or direction-override characters")
	case strings.Contains(q, `"`):
		return searchCall{}, invalid("the query must not contain quotes")
	}
	low := strings.ToLower(q)
	if strings.Contains(low, "scope:") || strings.Contains(low, "vault:") {
		return searchCall{}, invalid("the query must not contain search options such as scope:")
	}
	c.terms = strings.Fields(q)
	if len(c.terms) > ocisclient.MaxSearchTerms {
		return searchCall{}, invalid("at most %d words", ocisclient.MaxSearchTerms)
	}
	for _, w := range c.terms {
		if len(w) > ocisclient.MaxSearchTermBytes {
			return searchCall{}, invalid("each word of the query must be at most %d bytes", ocisclient.MaxSearchTermBytes)
		}
	}
	if a.Limit != nil {
		if *a.Limit < 1 || *a.Limit > searchMaxLimit {
			return searchCall{}, invalid("limit must be between 1 and %d", searchMaxLimit)
		}
		c.limit = *a.Limit
	}
	if a.Folder != nil {
		f, err := cleanPath(*a.Folder)
		if err != nil {
			return searchCall{}, err
		}
		c.folder = f
	}
	if memory.IsReserved(c.folder) {
		return searchCall{}, refuse("paths under /.ocis-agent/ are reserved for the agent's memory; use the memory tools")
	}
	return c, nil
}

func (t searchTool) Prepare(_ context.Context, _ Env, raw json.RawMessage) (Prepared, error) {
	_, err := t.parse(raw)
	return Prepared{}, err
}

// snippet renders oCIS's match snippet for one line: capped and with every
// character that could break or reorder the line escaped.
func snippet(h string) string {
	h = strings.TrimSpace(h)
	if h == "" {
		return ""
	}
	if len(h) > searchSnippetBytes {
		cut := searchSnippetBytes
		for cut > 0 && !utf8.RuneStart(h[cut]) {
			cut--
		}
		h = h[:cut] + "…"
	}
	return "\tmatch: " + visibleName(h)
}

func (t searchTool) Execute(ctx context.Context, env Env, raw json.RawMessage, _ ExecInfo) (Result, error) {
	c, err := t.parse(raw)
	if err != nil {
		return Result{}, err
	}
	if env.Reads.Remaining() <= 0 {
		return Result{}, refuse("the job's read budget is used up")
	}
	// ask for oCIS's whole page: the reserved folder and the folder filter
	// are applied here, after oCIS's own limit
	res, err := env.Files.Search(ctx, env.Creds, env.DriveID, ocisclient.SearchQuery{Terms: c.terms, Limit: ocisclient.MaxSearchLimit})
	switch {
	case errors.Is(err, ocisclient.ErrInvalidQuery):
		return Result{}, invalid("the query cannot be searched")
	case err != nil:
		return Result{}, fmt.Errorf("tools: search: %w", err)
	}
	var kept []ocisclient.SearchHit
	for _, h := range res.Hits {
		if memory.IsReserved(h.Path) || !inside(h.Path, c.folder) || h.Path == c.folder {
			continue
		}
		kept = append(kept, h)
	}
	var lines []string
	var shown []ocisclient.Entry
	size := 0
	for _, h := range kept {
		if len(lines) >= c.limit {
			break
		}
		l := fmtEntry(h.Entry) + snippet(h.Highlights)
		if size+len(l)+1 > maxRecentBlockBytes {
			break
		}
		lines = append(lines, l)
		shown = append(shown, h.Entry)
		size += len(l) + 1
	}
	content := strings.Join(lines, "\n")
	if err := env.Reads.Take(int64(len(content))); err != nil {
		return Result{}, refuse("the job's read budget is used up")
	}
	summary := fmt.Sprintf("%d match(es)", len(kept))
	if len(lines) < len(kept) {
		summary += fmt.Sprintf("; showing the first %d", len(lines))
	}
	if len(res.Hits)+res.Dropped >= ocisclient.MaxSearchLimit && res.Total > len(res.Hits) {
		summary += "; the server found more than it returned, so narrow the query or the folder"
	}
	if res.Dropped > 0 {
		summary += fmt.Sprintf("; %d result(s) skipped as unusable", res.Dropped)
	}
	return Result{Summary: summary, Blocks: []Block{{Source: "search", Path: c.folder, Content: content}}, Files: fileRefs(shown)}, nil
}
