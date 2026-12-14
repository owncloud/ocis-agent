package ocisclient

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	metaPrefix  = "/remote.php/dav/meta/"
	trashPrefix = davPrefix + "trash-bin/"
	// trashMaxBody caps a trash listing: about 45000 items at the ~700 bytes
	// oCIS sends per item. A larger trash fails with ErrTooLarge.
	trashMaxBody = 32 << 20
)

const trashPropfindBody = `<?xml version="1.0" encoding="utf-8"?><d:propfind xmlns:d="DAV:" xmlns:oc="http://owncloud.org/ns"><d:prop>` +
	`<oc:trashbin-original-filename/><oc:trashbin-original-location/><oc:trashbin-delete-timestamp/><d:resourcetype/></d:prop></d:propfind>`

// Version is an earlier content of a file (oCIS keeps one per overwrite).
type Version struct {
	// Key names the version for RestoreVersion: "<node id>.REV.<time>". A
	// restore consumes it (the version leaves the list).
	Key     string
	Size    int64
	ETag    string // the ETag the file had while this content was current
	ModTime time.Time
}

// TrashItem is a deleted file or folder in a personal drive's trash. Name
// and OriginalPath come from oCIS and are untrusted data.
type TrashItem struct {
	// Key identifies the item for RestoreTrash. It is the node id of the
	// deleted item (the part of its file id after "!"), so it stays the same
	// when the item is restored and deleted again.
	Key string
	// Name is the original file name, or empty if it holds a control, line
	// separator or bidi character (unsafeText). Callers still escape it like
	// any listing name.
	Name string
	// OriginalPath is where the item was deleted from (absolute in the
	// drive), or empty if oCIS sent no clean path or one with such a
	// character.
	OriginalPath string
	Dir          bool
	DeletedAt    time.Time // second precision
}

// failureCategory names the kind of an error with fixed text.
func failureCategory(err error) string {
	switch {
	case errors.Is(err, ErrNotFound):
		return "not found"
	case errors.Is(err, ErrUnauthorized):
		return "unauthorized"
	case errors.Is(err, ErrForbidden):
		return "forbidden"
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return "cancelled or timed out"
	}
	return "other error"
}

// sendFailure turns an error of c.do for a state-changing request into
// ErrOutcomeUnknown, unless it was refused before anything was sent. A
// cancelled or expired context stays matchable; any other cause is reduced
// to a fixed category.
func sendFailure(method, logPath string, err error) error {
	switch {
	case errors.Is(err, ErrNoCredentials), errors.Is(err, ErrInvalidPath):
		return err
	case errors.Is(err, context.Canceled):
		return fmt.Errorf("ocisclient: %s %s: %w: %w", method, logPath, ErrOutcomeUnknown, context.Canceled)
	case errors.Is(err, context.DeadlineExceeded):
		return fmt.Errorf("ocisclient: %s %s: %w: %w", method, logPath, ErrOutcomeUnknown, context.DeadlineExceeded)
	case errors.Is(err, ErrTooLarge):
		return fmt.Errorf("ocisclient: %s %s: %w (response too large)", method, logPath, ErrOutcomeUnknown)
	}
	return fmt.Errorf("ocisclient: %s %s: %w (transport error)", method, logPath, ErrOutcomeUnknown)
}

// unsafeText reports whether s holds a character that must not reach a
// name or path unescaped: C0 and C1 controls, DEL, line and paragraph
// separators, bidi controls and marks.
func unsafeText(s string) bool {
	for _, r := range s {
		switch {
		case r < 0x20, r >= 0x7f && r <= 0x9f, r == 0x2028, r == 0x2029,
			r >= 0x202a && r <= 0x202e, r >= 0x2066 && r <= 0x2069,
			r == 0x200e, r == 0x200f, r == 0x061c:
			return true
		}
	}
	return false
}

// ValidKey reports whether s can be used as a version or trash key (one URL
// path segment): not empty, not "." or "..", no "/", "?", "#" or control
// character. The methods here refuse other keys before sending anything.
func ValidKey(s string) bool { return validSegment(s) }

// TrashKey returns the trash key a file or folder will have once it is
// deleted: the node id in its file id (Entry.ID, "<drive id>!<node id>").
func TrashKey(fileID string) (string, bool) {
	_, node, ok := strings.Cut(fileID, "!")
	if !ok || !validSegment(node) {
		return "", false
	}
	return node, true
}

// ownFileID reports whether fileID is a well-formed file id in drive.
func ownFileID(drive, fileID string) bool {
	_, ok := TrashKey(fileID)
	return ok && validSegment(fileID) && strings.HasPrefix(fileID, drive+"!")
}

// validSegment reports whether s can be one URL path segment: not empty, not
// "." or "..", no "/", "?", "#" or control character.
func validSegment(s string) bool {
	if s == "" || s == "." || s == ".." || strings.ContainsAny(s, "/?#") {
		return false
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

// hrefPath returns the decoded path of a PROPFIND href. An href on another
// host, with an encoded slash or a control character is ErrMalformed.
func (c *Client) hrefPath(href string) (string, error) {
	bad := fmt.Errorf("ocisclient: PROPFIND: href: %w", ErrMalformed)
	u, err := url.Parse(href)
	if err != nil {
		return "", bad
	}
	if u.Host != "" {
		base, err := url.Parse(c.base)
		if err != nil || !strings.EqualFold(u.Host, base.Host) {
			return "", bad
		}
	}
	if strings.Contains(strings.ToLower(u.EscapedPath()), "%2f") {
		return "", bad
	}
	for _, r := range u.Path {
		if r < 0x20 || r == 0x7f {
			return "", bad
		}
	}
	return u.Path, nil
}

// ListVersions lists the versions of the file with the oCIS file id fileID
// (Entry.ID), which must be in drive, newest first (sorted here by the time
// in the key, not trusting the server's order). A
// folder or a file written once has none. ErrNotFound if oCIS does not know
// the id.
func (c *Client) ListVersions(ctx context.Context, cr Creds, drive, fileID string) ([]Version, error) {
	if _, err := davTarget(drive, "/"); err != nil {
		return nil, err
	}
	if !ownFileID(drive, fileID) {
		return nil, ErrInvalidPath
	}
	logPath := metaPrefix + fileID + "/v"
	resp, err := c.do(ctx, cr, "PROPFIND", metaPrefix+url.PathEscape(fileID)+"/v", nil,
		map[string]string{"Depth": "1", "Content-Type": "application/xml; charset=utf-8"}, []byte(propfindBody), maxBody)
	if err != nil {
		return nil, err
	}
	if resp.status != http.StatusMultiStatus {
		return nil, statusError("PROPFIND", logPath, resp.status, nil)
	}
	var ms multistatus
	if err := xml.Unmarshal(resp.body, &ms); err != nil || len(ms.Responses) == 0 {
		return nil, fmt.Errorf("ocisclient: PROPFIND: %w", ErrMalformed)
	}
	self := metaPrefix + fileID
	node, _ := TrashKey(fileID)
	out := []Version{}
	for _, r := range ms.Responses {
		p, err := c.hrefPath(r.Href)
		if err != nil {
			return nil, err
		}
		p = strings.TrimSuffix(p, "/")
		if p == self || p == self+"/v" {
			continue
		}
		key, ok := strings.CutPrefix(p, self+"/v/")
		if !ok || !validSegment(key) {
			return nil, fmt.Errorf("ocisclient: PROPFIND: href outside the file's versions: %w", ErrMalformed)
		}
		if rest, ok := strings.CutPrefix(key, node+".REV."); !ok || rest == "" {
			return nil, fmt.Errorf("ocisclient: PROPFIND: a version key of another file: %w", ErrMalformed)
		}
		v := Version{Key: key}
		for _, ps := range r.Propstats {
			if ps.Prop.ETag != "" && v.ETag == "" {
				v.ETag = ps.Prop.ETag
			}
			if n, err := strconv.ParseInt(strings.TrimSpace(ps.Prop.Length), 10, 64); err == nil && n >= 0 {
				v.Size = n
			}
			if t, err := http.ParseTime(strings.TrimSpace(ps.Prop.Modified)); err == nil {
				v.ModTime = t.UTC()
			}
		}
		if v.ETag == "" {
			return nil, fmt.Errorf("ocisclient: PROPFIND: version without an ETag: %w", ErrMalformed)
		}
		out = append(out, v)
	}
	// newest first, whatever order oCIS sends: keys with a time (RFC 3339,
	// nanoseconds) by that time, before every key without one; those by
	// mtime; the key string breaks ties. Key times and mtimes never mix.
	sort.SliceStable(out, func(i, j int) bool {
		ti, oki := keyTime(out[i].Key)
		tj, okj := keyTime(out[j].Key)
		switch {
		case oki != okj:
			return oki
		case oki && !ti.Equal(tj):
			return ti.After(tj)
		case !oki && !out[i].ModTime.Equal(out[j].ModTime):
			return out[i].ModTime.After(out[j].ModTime)
		}
		return out[i].Key > out[j].Key
	})
	return out, nil
}

// keyTime is the time in a version key (<node id>.REV.<RFC 3339>).
func keyTime(key string) (time.Time, bool) {
	i := strings.LastIndex(key, ".REV.")
	if i < 0 {
		return time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339Nano, key[i+len(".REV."):])
	return t, err == nil
}

// RestoreVersion makes the version key the current content of the file with
// the id fileID (COPY to the meta endpoint). oCIS restores the file the KEY
// names and ignores the URL's file id, the Destination, Overwrite and
// If-Match (measured); because the key must start with the node id of
// fileID and ".REV." (ErrInvalidPath otherwise, nothing sent), the restore
// lands on the file the id names. ifETag is required (ErrInvalid otherwise):
// so that an approved path and content can never restore another file or
// overwrite a newer edit, RestoreVersion stats filePath first and refuses
// with ErrPrecondition, sending nothing, unless the entry there has exactly
// this id and this ETag (ErrNotFound if nothing is there). A change between
// that stat and the COPY is not prevented (oCIS offers no conditional
// restore). The COPY carries only the file's own path as Destination.
//
// Outcomes, to be checked in this order:
//   - nil: restored, and filePath still holds the file.
//   - ErrRestoreUnconfirmed: the COPY definitely succeeded, but the
//     confirming stat found another entry at filePath or failed (a 401 there
//     is reported only this way, with a fixed category in the text; the
//     next call surfaces it). It wraps no other sentinel.
//   - ErrOutcomeUnknown: the COPY may or may not have happened (dropped
//     connection, timeout, lost response, a 5xx other than 500); a cancelled
//     or expired context stays matchable. Reconcile with Stat and
//     ListVersions: a key that left the list was restored.
//   - anything else: not restored by this call. A 500 is the measured
//     answer for an unknown or already restored key and is taken as
//     definite (a StatusError without a sentinel; after an unknown outcome
//     it means the earlier attempt consumed the key); ErrNotFound for an
//     unknown file id.
//
// ocisclient knows nothing about the agent's reserved paths: callers must
// refuse a filePath for which memory.IsReserved is true.
func (c *Client) RestoreVersion(ctx context.Context, cr Creds, drive, filePath, fileID, key, ifETag string) error {
	dst, err := davTarget(drive, filePath)
	if err != nil {
		return err
	}
	if dst.clean == "/" || !ownFileID(drive, fileID) || !validSegment(key) {
		return ErrInvalidPath
	}
	// oCIS restores onto the file the KEY names, whatever the URL's file id
	// says (measured): a key must belong to fileID
	if node, _ := TrashKey(fileID); !strings.HasPrefix(key, node+".REV.") || len(key) == len(node)+len(".REV.") {
		return ErrInvalidPath
	}
	if ifETag == "" || strings.ContainsAny(ifETag, "\r\n") {
		return fmt.Errorf("ocisclient: RestoreVersion: an expected ETag is required: %w", ErrInvalid)
	}
	logPath := metaPrefix + fileID + "/v/" + key
	cur, err := c.Stat(ctx, cr, drive, filePath)
	if err != nil {
		return err
	}
	if cur.Dir || cur.ID != fileID {
		return fmt.Errorf("ocisclient: COPY %s: %s holds another file: %w", logPath, dst.log, ErrPrecondition)
	}
	if cur.ETag != ifETag {
		return fmt.Errorf("ocisclient: COPY %s: %s has another ETag: %w", logPath, dst.log, ErrPrecondition)
	}
	// WebDAV requires a Destination: the file's own path (oCIS ignores it);
	// no Overwrite header, since the restore replaces the content anyway
	hdr := map[string]string{"Destination": c.base + dst.esc}
	resp, err := c.do(ctx, cr, "COPY", metaPrefix+url.PathEscape(fileID)+"/v/"+url.PathEscape(key), nil, hdr, nil, maxBody)
	if err != nil {
		return sendFailure("COPY", logPath, err)
	}
	switch s := resp.status; {
	case s == http.StatusNoContent, s == http.StatusCreated, s == http.StatusOK:
	case s == http.StatusInternalServerError:
		// measured: the definite answer for an unknown or already restored
		// key (a real server failure looks the same: an accepted ambiguity)
		return statusError("COPY", logPath, s, nil)
	case s >= 500:
		return fmt.Errorf("ocisclient: COPY %s: %w (status %d)", logPath, ErrOutcomeUnknown, s)
	default:
		return statusError("COPY", logPath, s, nil)
	}
	after, err := c.Stat(ctx, cr, drive, filePath)
	if err != nil {
		// only the category of the check's failure, never its sentinel: the
		// restore happened, so it must not look like a certain failure
		return fmt.Errorf("ocisclient: COPY %s: %w (the check failed: %s)", logPath, ErrRestoreUnconfirmed, failureCategory(err))
	}
	if after.Dir || after.ID != fileID {
		return fmt.Errorf("ocisclient: COPY %s: %s no longer holds the file: %w", logPath, dst.log, ErrRestoreUnconfirmed)
	}
	return nil
}

type trashMultistatus struct {
	Responses []struct {
		Href      string `xml:"href"`
		Propstats []struct {
			Prop struct {
				Name     string `xml:"trashbin-original-filename"`
				Location string `xml:"trashbin-original-location"`
				Deleted  string `xml:"trashbin-delete-timestamp"`
				Type     struct {
					Collection *struct{} `xml:"collection"`
				} `xml:"resourcetype"`
			} `xml:"prop"`
		} `xml:"propstat"`
	} `xml:"response"`
}

// trashPath validates drive and returns the escaped and the logged path of
// its trash.
func trashPath(drive string) (esc, log string, err error) {
	if _, err := davTarget(drive, "/"); err != nil {
		return "", "", err
	}
	return trashPrefix + url.PathEscape(drive), trashPrefix + drive, nil
}

// originalPath turns oCIS' trashbin-original-location (relative, without a
// leading slash) into an absolute path, or "" if it is not a clean one.
func originalPath(loc string) string {
	if loc == "" || strings.HasPrefix(loc, "/") || unsafeText(loc) {
		return ""
	}
	p := "/" + loc
	if path.Clean(p) != p {
		return ""
	}
	return p
}

// ListTrash lists the trash of the personal drive, newest first. Only the
// deleted items themselves are listed, not what a deleted folder contains.
// oCIS sends no ETag and no size for trash items. The whole listing is read
// at once, at most trashMaxBody (32 MiB, about 45000 items); a larger trash
// fails with ErrTooLarge.
func (c *Client) ListTrash(ctx context.Context, cr Creds, drive string) ([]TrashItem, error) {
	esc, logPath, err := trashPath(drive)
	if err != nil {
		return nil, err
	}
	resp, err := c.do(ctx, cr, "PROPFIND", esc, nil,
		map[string]string{"Depth": "1", "Content-Type": "application/xml; charset=utf-8"}, []byte(trashPropfindBody), trashMaxBody)
	if err != nil {
		return nil, err
	}
	if resp.status != http.StatusMultiStatus {
		return nil, statusError("PROPFIND", logPath, resp.status, nil)
	}
	var ms trashMultistatus
	if err := xml.Unmarshal(resp.body, &ms); err != nil || len(ms.Responses) == 0 {
		return nil, fmt.Errorf("ocisclient: PROPFIND: %w", ErrMalformed)
	}
	out := []TrashItem{}
	for _, r := range ms.Responses {
		p, err := c.hrefPath(r.Href)
		if err != nil {
			return nil, err
		}
		p = strings.TrimSuffix(p, "/")
		if p == logPath {
			continue
		}
		key, ok := strings.CutPrefix(p, logPath+"/")
		if !ok || !validSegment(key) {
			return nil, fmt.Errorf("ocisclient: PROPFIND: href outside the trash: %w", ErrMalformed)
		}
		it := TrashItem{Key: key}
		for _, ps := range r.Propstats {
			if ps.Prop.Name != "" && it.Name == "" && !unsafeText(ps.Prop.Name) {
				it.Name = ps.Prop.Name
			}
			if ps.Prop.Location != "" && it.OriginalPath == "" {
				it.OriginalPath = originalPath(ps.Prop.Location)
			}
			if n, err := strconv.ParseInt(strings.TrimSpace(ps.Prop.Deleted), 10, 64); err == nil && it.DeletedAt.IsZero() {
				it.DeletedAt = time.Unix(n, 0).UTC()
			}
			if ps.Prop.Type.Collection != nil {
				it.Dir = true
			}
		}
		out = append(out, it)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if !out[i].DeletedAt.Equal(out[j].DeletedAt) {
			return out[i].DeletedAt.After(out[j].DeletedAt)
		}
		return out[i].Key < out[j].Key
	})
	return out, nil
}

// RestoreTrash restores the trash item key of the personal drive to the path
// to (MOVE with Overwrite: F, so a taken path is never replaced: without it
// oCIS would move the taken item to the trash). The item keeps its file id,
// ETag and mtime; its new parent folders get new ETags. ErrExists if to is
// taken (412), ErrNoParent if its parent folder is missing (409; unlike
// Move and Copy, which map a missing parent to ErrNotFound), ErrNotFound if
// the key is unknown or already restored, or the drive unknown (404).
// ErrOutcomeUnknown if the MOVE may have happened without a definite answer
// (dropped connection, timeout, lost response, any 5xx; a cancelled or
// expired context stays matchable): reconcile with a Stat of to (the item
// keeps its file id, so TrashKey of the entry there tells). After an unknown
// outcome a later ErrNotFound for the key is no failure either: it may be
// the earlier restore that consumed it, so reconcile the same way.
//
// ocisclient knows nothing about the agent's reserved paths: callers must
// refuse a destination, and an item whose TrashItem.OriginalPath (untrusted
// data from oCIS), for which memory.IsReserved is true.
func (c *Client) RestoreTrash(ctx context.Context, cr Creds, drive, key, to string) error {
	if !validSegment(key) {
		return ErrInvalidPath
	}
	esc, logPath, err := trashPath(drive)
	if err != nil {
		return err
	}
	dst, err := davTarget(drive, to)
	if err != nil {
		return err
	}
	if dst.clean == "/" {
		return ErrInvalidPath
	}
	hdr := map[string]string{"Destination": c.base + dst.esc, "Overwrite": "F"}
	logPath += "/" + key
	resp, err := c.do(ctx, cr, "MOVE", esc+"/"+url.PathEscape(key), nil, hdr, nil, maxBody)
	if err != nil {
		return sendFailure("MOVE", logPath, err)
	}
	switch s := resp.status; {
	case s == http.StatusCreated, s == http.StatusNoContent, s == http.StatusOK:
		return nil
	case s == http.StatusPreconditionFailed:
		return statusError("MOVE", logPath, s, ErrExists)
	case s == http.StatusConflict:
		return statusError("MOVE", logPath, s, ErrNoParent)
	case s >= 500:
		return fmt.Errorf("ocisclient: MOVE %s: %w (status %d)", logPath, ErrOutcomeUnknown, s)
	}
	return statusError("MOVE", logPath, resp.status, nil)
}
