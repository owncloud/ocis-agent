package ocisclient

import (
	"context"
	"encoding/xml"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Search limits enforced by the client.
const (
	MaxSearchLimit     = 200 // results asked of oCIS (its own default page)
	MaxSearchTerms     = 8
	MaxSearchTermBytes = 100
	maxFileIDBytes     = 512
	maxHighlightBytes  = 1 << 10
	// searchPath is where oCIS Web sends the search REPORT. The request path
	// does not scope the search (measured); only "scope:" in the pattern does.
	searchPath = "/remote.php/dav/spaces/"
)

// SearchQuery is a search of one drive. Every term must match (AND); a term
// matches a file whose name contains it, case-insensitively, or (only where
// oCIS extracts content, with Tika) whose content contains it. "*" and "?"
// in a term are wildcards within the name.
type SearchQuery struct {
	Terms []string
	Limit int // 1..MaxSearchLimit results asked of oCIS
}

// SearchHit is one result. ETag is always empty (oCIS sends none in search
// results). Highlights is the content snippet oCIS sends, untrusted, with
// <mark> around the match; empty without content extraction.
type SearchHit struct {
	Entry
	Highlights string
}

// SearchResult is what Search found. Total is the number of matches oCIS
// reports (Content-Range), at least len(Hits). Dropped counts results left
// out because they were unusable: outside the drive, the drive root, an
// unusable name, or without a file id of the drive.
type SearchResult struct {
	Hits    []SearchHit
	Total   int
	Dropped int
}

// validID reports whether id is a file id of drive: "<drive>!<item>" with an
// item of URL-safe characters only, so the private link built from it has no
// further path segment, query or fragment.
func validID(drive, id string) bool {
	item, ok := strings.CutPrefix(id, drive+"!")
	if !ok || drive == "" || item == "" || len(id) > maxFileIDBytes {
		return false
	}
	for _, r := range item {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' || r == '.' || r == '~') {
			return false
		}
	}
	return true
}

// PrivateLink returns the private link of a file id of drive, built like
// oCIS builds oc:privatelink: <oCIS URL>/f/<path-escaped id>. It refuses an
// id of another drive or of an unexpected shape.
func (c *Client) PrivateLink(drive, id string) (string, bool) {
	if !validID(drive, id) || strings.ContainsAny(drive, "/?#!\"") || strings.ContainsFunc(drive, unicode.IsSpace) {
		return "", false
	}
	return c.base + "/f/" + url.PathEscape(id), true
}

// OwnsLink reports whether link is a private link on this client's oCIS
// origin: the same scheme and host, the path /f/<one segment>, no
// credentials, query or fragment.
func (c *Client) OwnsLink(link string) bool {
	u, err := url.Parse(link)
	if err != nil || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.Contains(link, "#") {
		return false
	}
	b, err := url.Parse(c.base)
	if err != nil || u.Scheme != b.Scheme || !strings.EqualFold(u.Host, b.Host) {
		return false
	}
	seg, ok := strings.CutPrefix(u.Path, "/f/")
	return ok && seg != "" && !strings.Contains(seg, "/")
}

// fileRef checks a file id and private link from oCIS. The id must belong
// to drive. A private link oCIS sent is used only if it is on this client's
// origin and names the same id; otherwise none is used (a link elsewhere is
// refused, not rewritten). Without one the link is built from the id.
func (c *Client) fileRef(drive, rawID, rawLink string) (id, link string) {
	rawID, rawLink = strings.TrimSpace(rawID), strings.TrimSpace(rawLink)
	built, ok := c.PrivateLink(drive, rawID)
	if !ok {
		return "", ""
	}
	if rawLink == "" {
		return rawID, built
	}
	u, err := url.Parse(rawLink)
	if err != nil || !c.OwnsLink(rawLink) || u.Path != "/f/"+rawID {
		return rawID, ""
	}
	return rawID, built
}

// checkTerm refuses a term that could change the query: a quote ends the KQL
// string (KQL strings have no escapes), "scope:" anywhere is cut out by oCIS
// as the search scope (even inside quotes) and "vault:" switches the mode.
func checkTerm(t string) error {
	switch {
	case strings.TrimSpace(t) == "", len(t) > MaxSearchTermBytes, !utf8.ValidString(t), strings.Contains(t, `"`):
		return ErrInvalidQuery
	}
	low := strings.ToLower(t)
	if strings.Contains(low, "scope:") || strings.Contains(low, "vault:") {
		return ErrInvalidQuery
	}
	for _, r := range t {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == 0x2028 || r == 0x2029 {
			return ErrInvalidQuery
		}
	}
	return nil
}

// buildSearchPattern builds the KQL pattern: the scope first (oCIS takes the
// first "scope:"), then every term quoted, as name and as content.
func buildSearchPattern(drive string, terms []string) (string, error) {
	if drive == "" || strings.ContainsAny(drive, "/?#!\"") || strings.ContainsFunc(drive, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	}) {
		return "", ErrInvalidPath
	}
	if len(terms) == 0 || len(terms) > MaxSearchTerms {
		return "", ErrInvalidQuery
	}
	parts := make([]string, len(terms))
	for i, t := range terms {
		if err := checkTerm(t); err != nil {
			return "", err
		}
		parts[i] = `(name:"*` + t + `*" OR content:"` + t + `")`
	}
	return "scope:" + drive + " " + strings.Join(parts, " AND "), nil
}

type searchMultistatus struct {
	XMLName   xml.Name `xml:"DAV: multistatus"`
	Responses []struct {
		Href      string `xml:"href"`
		Propstats []struct {
			Prop struct {
				FileID      string `xml:"http://owncloud.org/ns fileid"`
				PrivateLink string `xml:"http://owncloud.org/ns privatelink"`
				Highlights  string `xml:"http://owncloud.org/ns highlights"`
				Size        string `xml:"http://owncloud.org/ns size"`
				Length      string `xml:"getcontentlength"`
				Modified    string `xml:"getlastmodified"`
				Type        struct {
					Collection *struct{} `xml:"collection"`
				} `xml:"resourcetype"`
			} `xml:"prop"`
		} `xml:"propstat"`
	} `xml:"response"`
}

// Search runs oCIS's own search (REPORT oc:search-files, as oCIS Web does)
// scoped to drive. oCIS ranks the results; ETags are not part of them.
// Results outside the drive, the root and unusable ones are dropped and
// counted. A response that cannot be parsed fails with ErrMalformed.
func (c *Client) Search(ctx context.Context, cr Creds, drive string, q SearchQuery) (SearchResult, error) {
	pattern, err := buildSearchPattern(drive, q.Terms)
	if err != nil {
		return SearchResult{}, err
	}
	if q.Limit < 1 || q.Limit > MaxSearchLimit {
		return SearchResult{}, ErrInvalidQuery
	}
	var body strings.Builder
	body.WriteString(`<?xml version="1.0" encoding="UTF-8"?><oc:search-files xmlns:d="DAV:" xmlns:oc="http://owncloud.org/ns"><d:prop>` +
		`<oc:fileid/><oc:name/><d:getcontentlength/><oc:size/><d:getlastmodified/><d:resourcetype/><oc:privatelink/><oc:highlights/>` +
		`</d:prop><oc:search><oc:pattern>`)
	_ = xml.EscapeText(&body, []byte(pattern))
	body.WriteString(`</oc:pattern><oc:limit>` + strconv.Itoa(q.Limit) + `</oc:limit></oc:search></oc:search-files>`)
	resp, err := c.do(ctx, cr, "REPORT", searchPath, nil,
		map[string]string{"Content-Type": "application/xml; charset=utf-8"}, []byte(body.String()), maxBody)
	if err != nil {
		return SearchResult{}, err
	}
	if resp.status != http.StatusMultiStatus {
		return SearchResult{}, statusError("REPORT", searchPath, resp.status, nil)
	}
	var ms searchMultistatus
	if err := xml.Unmarshal(resp.body, &ms); err != nil {
		return SearchResult{}, fmt.Errorf("ocisclient: REPORT: %w", ErrMalformed)
	}
	var res SearchResult
	for _, r := range ms.Responses {
		p, err := c.hrefToPath("REPORT", r.Href, drive)
		if err != nil || p == "/" {
			res.Dropped++
			continue
		}
		h := SearchHit{Entry: Entry{Path: p}}
		var rawID, rawLink string
		for _, ps := range r.Propstats {
			pr := ps.Prop
			if rawID == "" {
				rawID = pr.FileID
			}
			if rawLink == "" {
				rawLink = pr.PrivateLink
			}
			if h.Highlights == "" {
				h.Highlights = pr.Highlights
			}
			if pr.Type.Collection != nil {
				h.Dir = true
			}
			for _, l := range []string{pr.Length, pr.Size} {
				if n, err := strconv.ParseInt(strings.TrimSpace(l), 10, 64); err == nil && n >= 0 && h.Size == 0 {
					h.Size = n
				}
			}
			if t, err := http.ParseTime(strings.TrimSpace(pr.Modified)); err == nil {
				h.ModTime = t.UTC()
			}
		}
		h.FileID, h.Link = c.fileRef(drive, rawID, rawLink)
		if h.FileID == "" {
			res.Dropped++
			continue
		}
		if len(h.Highlights) > maxHighlightBytes {
			cut := maxHighlightBytes
			for cut > 0 && !utf8.RuneStart(h.Highlights[cut]) {
				cut--
			}
			h.Highlights = h.Highlights[:cut]
		}
		res.Hits = append(res.Hits, h)
	}
	res.Total = len(res.Hits)
	if n, ok := rangeTotal(resp.header.Get("Content-Range")); ok && n-res.Dropped > res.Total {
		res.Total = n - res.Dropped
	}
	return res, nil
}

// rangeTotal reads the total of "rows 0-<n>/<total>".
func rangeTotal(h string) (int, bool) {
	_, total, ok := strings.Cut(strings.TrimSpace(h), "/")
	if !ok || !strings.HasPrefix(strings.TrimSpace(h), "rows ") {
		return 0, false
	}
	n, err := strconv.Atoi(total)
	if err != nil || n < 0 {
		return 0, false
	}
	return n, true
}
