package fakeocis

import (
	"encoding/xml"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"
)

// searchConfig holds the search settings and test hooks. Guarded by s.mu.
type searchConfig struct {
	content  bool                // content extraction (Tika) is on
	links    bool                // search results carry oc:privatelink (newer oCIS)
	override *string             // a raw 207 body for every search
	shares   map[string][]string // owner drive -> drives shared with its owner
	linkBase string              // base of private links; default the fake's URL
}

// SetContentSearch turns content search on or off (default off). oCIS
// matches content only with a content extractor such as Tika, which the dev
// stack does not run; there a content query matches nothing.
func (s *Server) SetContentSearch(on bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.search.content = on
}

// SetSearchPrivateLinks makes search results carry oc:privatelink, as newer
// oCIS does; 9.0.0-rc.1 (the default here) sends none.
func (s *Server) SetSearchPrivateLinks(on bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.search.links = on
}

// SetSearchResponse makes every search answer 207 with body as is (an empty
// body restores normal answers): for malformed-response tests.
func (s *Server) SetSearchResponse(body string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if body == "" {
		s.search.override = nil
		return
	}
	s.search.override = &body
}

// Share makes the drive shared visible to the owner of ownerDrive in
// unscoped searches (oCIS searches every space of the user, shares too).
func (s *Server) Share(ownerDrive, shared string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.search.shares == nil {
		s.search.shares = map[string][]string{}
	}
	s.search.shares[ownerDrive] = append(s.search.shares[ownerDrive], shared)
}

// SetPrivateLinkBase makes private links start with base instead of the
// fake's URL (as when OCIS_URL differs from the URL the sidecar uses).
func (s *Server) SetPrivateLinkBase(base string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.search.linkBase = base
}

// FileID returns the file id of the node at p ("" if there is none).
func (s *Server) FileID(driveID, p string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if n, ok := s.drives[driveID][path.Clean("/"+p)]; ok {
		return n.id
	}
	return ""
}

// SetFileID replaces the file id of the node at p (to send a foreign or
// broken id).
func (s *Server) SetFileID(driveID, p, id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if n, ok := s.drives[driveID][path.Clean("/"+p)]; ok {
		n.id = id
	}
}

// privateLink builds a private link the way oCIS does: <base>/f/<file id>,
// the id path-escaped ("!" becomes %21, "$" stays). Callers hold s.mu.
func (s *Server) privateLink(id string) string {
	base := s.search.linkBase
	if base == "" {
		base = s.URL
	}
	return base + "/f/" + url.PathEscape(id)
}

// scopeRe is the expression oCIS uses to cut the scope out of a query: the
// first "scope:" anywhere in the pattern, even inside quotes.
var scopeRe = regexp.MustCompile(`scope:\s*([^" "\n\r]*)`)

type searchHit struct {
	drive, path string
	n           *node
	highlight   string
}

// searchFiles serves the REPORT oc:search-files as measured on 9.0.0-rc.1.
// The request path is ignored; only "scope:" in the pattern scopes.
func (s *Server) searchFiles(w http.ResponseWriter, r *http.Request, a *account) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	var rep struct {
		XMLName xml.Name
		Pattern string `xml:"search>pattern"`
		Limit   string `xml:"search>limit"`
	}
	if xml.Unmarshal(body, &rep) != nil || rep.XMLName.Local != "search-files" {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.search.override != nil {
		w.Header().Set("Content-Type", "application/xml; charset=utf-8")
		w.WriteHeader(http.StatusMultiStatus)
		_, _ = io.WriteString(w, *s.search.override)
		return
	}
	q, scope := rep.Pattern, ""
	if m := scopeRe.FindStringSubmatch(q); len(m) >= 2 {
		q, scope = strings.TrimSpace(strings.ReplaceAll(q, m[0], "")), strings.TrimSpace(m[1])
	}
	if q == "" {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	drives := append([]string{a.driveID}, s.search.shares[a.driveID]...)
	folder := "/"
	if scope != "" {
		d, _, hasItem := strings.Cut(scope, "!")
		allowed := false
		for _, x := range drives {
			allowed = allowed || x == d
		}
		drives = nil
		if allowed {
			drives = []string{d}
			if hasItem {
				folder = ""
				for p, n := range s.drives[d] {
					if n.id == scope {
						folder = p
					}
				}
				if folder == "" {
					drives = nil
				}
			}
		}
	}
	match, ok := parseKQL(q)
	var hits []searchHit
	for _, d := range drives {
		if !ok {
			break
		}
		nodes := s.drives[d]
		keys := make([]string, 0, len(nodes))
		for k := range nodes {
			if k != "/" {
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		for _, k := range keys {
			n := nodes[k]
			doc := kqlDoc{name: path.Base(k), dir: n.dir}
			if s.search.content && !n.dir {
				doc.content = string(n.data)
			}
			if hit, hl := match(doc); hit {
				hits = append(hits, searchHit{drive: d, path: k, n: n, highlight: hl})
			}
		}
	}
	total := len(hits)
	limit, err := strconv.Atoi(strings.TrimSpace(rep.Limit))
	switch {
	case err != nil || limit == 0:
		limit = 200
	case limit < 0:
		limit = len(hits)
	}
	if len(hits) > limit {
		hits = hits[:limit]
	}
	// the folder filter runs after the limit, like in oCIS
	kept := hits[:0]
	for _, h := range hits {
		if folder == "/" || h.path == folder || strings.HasPrefix(h.path, folder+"/") {
			kept = append(kept, h)
		} else {
			total--
		}
	}
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?><d:multistatus xmlns:s="http://sabredav.org/ns" xmlns:d="DAV:" xmlns:oc="http://owncloud.org/ns">`)
	for _, h := range kept {
		s.writeSearchHit(&b, h)
	}
	b.WriteString(`</d:multistatus>`)
	w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	if len(kept) > 0 {
		w.Header().Set("Content-Range", fmt.Sprintf("rows 0-%d/%d", len(kept)-1, total))
	}
	w.WriteHeader(http.StatusMultiStatus)
	_, _ = io.WriteString(w, b.String())
}

func (s *Server) writeSearchHit(b *strings.Builder, h searchHit) {
	n := h.n
	parent := ""
	if pn, ok := s.drives[h.drive][path.Dir(h.path)]; ok {
		parent = pn.id
	}
	ctype := "httpd/unix-directory"
	if !n.dir {
		ctype = mime.TypeByExtension(path.Ext(h.path))
		if ctype == "" {
			ctype = "application/octet-stream"
		}
		ctype, _, _ = strings.Cut(ctype, ";")
	}
	fmt.Fprintf(b, `<d:response><d:href>%s</d:href><d:propstat><d:prop>`, xmlEscape(s.href(h.drive, h.path, false)))
	fmt.Fprintf(b, `<oc:fileid>%s</oc:fileid><oc:file-parent>%s</oc:file-parent><oc:name>%s</oc:name>`,
		xmlEscape(n.id), xmlEscape(parent), xmlEscape(path.Base(h.path)))
	fmt.Fprintf(b, `<d:getlastmodified>%s</d:getlastmodified><d:getcontenttype>%s</d:getcontenttype><oc:permissions>RDNVW</oc:permissions>`,
		n.mod.UTC().Format(http.TimeFormat), xmlEscape(ctype))
	fmt.Fprintf(b, `<oc:highlights>%s</oc:highlights><oc:spaceid>%s</oc:spaceid><oc:tags></oc:tags><d:getetag></d:getetag>`,
		xmlEscape(h.highlight), xmlEscape(h.drive))
	if n.dir {
		fmt.Fprintf(b, `<d:resourcetype><d:collection/></d:resourcetype><oc:size>0</oc:size>`)
	} else {
		fmt.Fprintf(b, `<d:resourcetype></d:resourcetype><d:getcontentlength>%d</d:getcontentlength>`, len(n.data))
	}
	b.WriteString(`<oc:score>2.5</oc:score>`)
	if s.search.links {
		fmt.Fprintf(b, `<oc:privatelink>%s</oc:privatelink>`, xmlEscape(s.privateLink(n.id)))
	}
	b.WriteString(`</d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response>`)
}

// kqlDoc is what a query is matched against.
type kqlDoc struct {
	name, content string // content is empty without content extraction
	dir           bool
}

type kqlMatch func(kqlDoc) (bool, string)

// parseKQL parses the subset of KQL the agent and the measurements use:
// name:"glob", content:"text", bare words (the whole name), parentheses,
// AND, OR and juxtaposition (AND). Any other key matches nothing; a stray
// quote fails the parse, which oCIS answers with an empty result.
func parseKQL(q string) (kqlMatch, bool) {
	toks, ok := kqlTokens(q)
	if !ok || len(toks) == 0 {
		return nil, false
	}
	p := &kqlParser{toks: toks}
	m, ok := p.or()
	if !ok || p.i != len(p.toks) {
		return nil, false
	}
	return m, true
}

func kqlTokens(q string) ([]string, bool) {
	var out []string
	rs := []rune(q)
	for i := 0; i < len(rs); {
		switch r := rs[i]; {
		case unicode.IsSpace(r):
			i++
		case r == '(' || r == ')':
			out = append(out, string(r))
			i++
		default:
			j := i
			for j < len(rs) && !unicode.IsSpace(rs[j]) && rs[j] != '(' && rs[j] != ')' {
				if rs[j] == '"' {
					k := j + 1
					for k < len(rs) && rs[k] != '"' {
						k++
					}
					if k >= len(rs) {
						return nil, false
					}
					j = k + 1
					break
				}
				j++
			}
			tok := string(rs[i:j])
			if j < len(rs) && !unicode.IsSpace(rs[j]) && rs[j] != '(' && rs[j] != ')' {
				return nil, false // text right after a closing quote
			}
			out = append(out, tok)
			i = j
		}
	}
	return out, true
}

type kqlParser struct {
	toks []string
	i    int
}

func (p *kqlParser) peek() string {
	if p.i < len(p.toks) {
		return p.toks[p.i]
	}
	return ""
}

func (p *kqlParser) or() (kqlMatch, bool) {
	left, ok := p.and()
	for ok && p.peek() == "OR" {
		p.i++
		var right kqlMatch
		right, ok = p.and()
		l, r := left, right
		left = func(d kqlDoc) (bool, string) {
			a, ha := l(d)
			b, hb := r(d)
			return a || b, ha + hb
		}
	}
	return left, ok
}

func (p *kqlParser) and() (kqlMatch, bool) {
	left, ok := p.unary()
	for ok {
		switch t := p.peek(); {
		case t == "AND":
			p.i++
		case t == "" || t == "OR" || t == ")":
			return left, true
		}
		var right kqlMatch
		right, ok = p.unary()
		l, r := left, right
		left = func(d kqlDoc) (bool, string) {
			a, ha := l(d)
			if !a {
				return false, ""
			}
			b, hb := r(d)
			return b, ha + hb
		}
	}
	return left, ok
}

func (p *kqlParser) unary() (kqlMatch, bool) {
	t := p.peek()
	switch t {
	case "", ")", "AND", "OR":
		return nil, false
	case "(":
		p.i++
		m, ok := p.or()
		if !ok || p.peek() != ")" {
			return nil, false
		}
		p.i++
		return m, true
	}
	p.i++
	key, val, hasKey := strings.Cut(t, ":")
	if !hasKey {
		key, val = "", t
	}
	if strings.HasPrefix(val, `"`) {
		val = strings.TrimSuffix(strings.TrimPrefix(val, `"`), `"`)
	}
	if strings.Contains(val, `"`) {
		return nil, false
	}
	val = strings.ToLower(val)
	switch strings.ToLower(key) {
	case "":
		return func(d kqlDoc) (bool, string) { return strings.ToLower(d.name) == val, "" }, true
	case "name":
		return func(d kqlDoc) (bool, string) { return glob(val, strings.ToLower(d.name)), "" }, true
	case "content":
		return func(d kqlDoc) (bool, string) {
			c := strings.ToLower(d.content)
			i := strings.Index(c, val)
			if val == "" || i < 0 {
				return false, ""
			}
			if len(c) != len(d.content) { // lower-casing moved the offsets
				return true, "<mark>" + val + "</mark>"
			}
			from, to := max(0, i-30), min(len(d.content), i+len(val)+30)
			return true, d.content[from:i] + "<mark>" + d.content[i:i+len(val)] + "</mark>" + d.content[i+len(val):to]
		}, true
	}
	return func(kqlDoc) (bool, string) { return false, "" }, true // an unknown field
}

// glob matches s against a pattern of literal runes, "*" and "?".
func glob(pattern, s string) bool {
	pr, sr := []rune(pattern), []rune(s)
	var match func(i, j int) bool
	match = func(i, j int) bool {
		for i < len(pr) {
			switch pr[i] {
			case '*':
				for k := j; k <= len(sr); k++ {
					if match(i+1, k) {
						return true
					}
				}
				return false
			case '?':
				if j >= len(sr) {
					return false
				}
			default:
				if j >= len(sr) || sr[j] != pr[i] {
					return false
				}
			}
			i++
			j++
		}
		return j == len(sr)
	}
	return match(0, 0)
}
