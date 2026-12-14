package fakeocis

import (
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"
)

const (
	metaPrefix  = "/remote.php/dav/meta/"
	trashPrefix = davPrefix + "trash-bin/"
	// versionTime is the time format of version keys (oCIS:
	// <node id>.REV.2026-12-14T15:40:03.520858763Z)
	versionTime = "2006-01-02T15:04:05.000000000Z"
)

type version struct {
	key  string
	data []byte
	etag string
	mod  time.Time
}

// trashItem is one deleted file or folder. nodes holds the item ("") and,
// for a folder, everything below it by relative path ("/a.txt").
type trashItem struct {
	key     string
	orig    string
	deleted time.Time
	nodes   map[string]*node
}

// VersionInfo describes a version of a file.
type VersionInfo struct {
	Key     string
	Data    []byte
	ETag    string
	ModTime time.Time
}

// TrashInfo describes an item in a drive's trash.
type TrashInfo struct {
	Key          string // the node id of the deleted item
	OriginalPath string
	Dir          bool
	DeletedAt    time.Time
}

// FileID returns the oCIS file id (<drive>!<node id>) of the item at p.
func (s *Server) FileID(driveID, p string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n, ok := s.drives[driveID][path.Clean("/"+p)]
	if !ok {
		return "", false
	}
	return driveID + "!" + n.id, true
}

// Versions returns the versions of the file at p, newest first.
func (s *Server) Versions(driveID, p string) []VersionInfo {
	s.mu.Lock()
	defer s.mu.Unlock()
	n, ok := s.drives[driveID][path.Clean("/"+p)]
	if !ok {
		return nil
	}
	var out []VersionInfo
	for _, v := range n.versions {
		out = append(out, VersionInfo{Key: v.key, Data: append([]byte(nil), v.data...), ETag: v.etag, ModTime: v.mod})
	}
	return out
}

// Trash lists the drive's trash in deletion order.
func (s *Server) Trash(driveID string) []TrashInfo {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []TrashInfo
	for _, it := range s.trash[driveID] {
		out = append(out, TrashInfo{Key: it.key, OriginalPath: it.orig, Dir: it.nodes[""].dir, DeletedAt: it.deleted})
	}
	return out
}

// versionOf snapshots the current content of n as a version. Its key carries
// the content's modification time, moved forward where needed so that the
// keys of a node only grow: a key is never issued twice, also not after a
// restore consumed it (as in oCIS). Callers hold s.mu.
func (s *Server) versionOf(n *node) *version {
	t := n.mod.UTC()
	if last, ok := s.lastVersion[n.id]; ok && !t.After(last) {
		t = last.Add(time.Nanosecond)
	}
	s.lastVersion[n.id] = t
	return &version{key: n.id + ".REV." + t.Format(versionTime), data: n.data, etag: n.etag, mod: n.mod}
}

// toTrash moves the item at p (and everything below it) into the drive's
// trash under the item's node id. Callers hold s.mu.
func (s *Server) toTrash(drive string, nodes map[string]*node, p string) {
	it := &trashItem{key: nodes[p].id, orig: p, deleted: s.clock, nodes: map[string]*node{}}
	for k, n := range nodes {
		if k == p || strings.HasPrefix(k, p+"/") {
			it.nodes[strings.TrimPrefix(k, p)] = n
		}
	}
	remove(nodes, p)
	s.trash[drive] = append(s.trash[drive], it)
}

// findNode returns the path of the node with id in nodes.
func findNode(nodes map[string]*node, id string) (string, *node) {
	for p, n := range nodes {
		if n.id == id {
			return p, n
		}
	}
	return "", nil
}

// meta serves /remote.php/dav/meta/<file id>/v[/<key>]: the versions of a
// file, with the quirks measured on oCIS 9.0.0-rc.1.
func (s *Server) meta(w http.ResponseWriter, r *http.Request, a *account) {
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, metaPrefix), "/")
	fid := parts[0]
	drive, id, _ := strings.Cut(fid, "!")
	s.mu.Lock()
	defer s.mu.Unlock()
	nodes := s.drives[drive]
	if nodes == nil || drive != a.driveID || id == "" {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	p, n := findNode(nodes, id)
	if n == nil {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	rest := strings.Trim(strings.Join(parts[1:], "/"), "/")
	switch {
	case rest == "":
		// measured: meta/<file id> itself (without /v) is a 400
		w.WriteHeader(http.StatusBadRequest)
		return
	case r.Method == "PROPFIND" && rest == "v":
		s.versionsPropfind(w, r, fid, n)
		return
	case !strings.HasPrefix(rest, "v/") || strings.Contains(rest[2:], "/"):
		w.WriteHeader(http.StatusNotFound)
		return
	}
	key := rest[2:]
	keyNode, _, isKey := strings.Cut(key, ".REV.")
	if !isKey || keyNode == "" {
		w.WriteHeader(http.StatusNotFound) // not a version key at all
		return
	}
	// measured: the key names the file the version belongs to, the file id
	// in the URL only has to exist (COPY meta/A/v/<key of B> restores B; a
	// GET under the wrong id is not measured and behaves the same)
	if keyNode != id {
		if p, n = findNode(nodes, keyNode); n == nil {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
	}
	idx := -1
	for i, v := range n.versions {
		if v.key == key {
			idx = i
		}
	}
	if idx < 0 {
		// measured: a well-formed unknown or already restored key is a 500
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	v := n.versions[idx]
	switch r.Method {
	case http.MethodGet:
		w.Header().Set("ETag", v.etag)
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = w.Write(v.data)
	case "COPY":
		// measured: Destination and Overwrite are ignored, the version is
		// restored onto the file itself and consumed, the replaced content
		// becomes the newest version, the file gets a new etag and mtime
		rest := append(append([]*version(nil), n.versions[:idx]...), n.versions[idx+1:]...)
		restored := &node{id: n.id, data: append([]byte(nil), v.data...), versions: append([]*version{s.versionOf(n)}, rest...)}
		nodes[p] = restored
		s.bump(nodes, p)
		w.WriteHeader(http.StatusNoContent)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (s *Server) versionsPropfind(w http.ResponseWriter, r *http.Request, fid string, n *node) {
	base := metaPrefix + url.PathEscape(fid)
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="utf-8"?><d:multistatus xmlns:d="DAV:" xmlns:oc="http://owncloud.org/ns">`)
	fmt.Fprintf(&b, `<d:response><d:href>%s/</d:href><d:propstat><d:prop><d:resourcetype><d:collection/></d:resourcetype></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response>`, xmlEscape(base))
	if r.Header.Get("Depth") != "0" {
		for _, v := range n.versions {
			fmt.Fprintf(&b, `<d:response><d:href>%s/v/%s</d:href><d:propstat><d:prop><oc:fileid>%s</oc:fileid><d:getetag>%s</d:getetag><d:resourcetype></d:resourcetype><d:getcontentlength>%d</d:getcontentlength><d:getlastmodified>%s</d:getlastmodified></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response>`,
				xmlEscape(base), xmlEscape(url.PathEscape(v.key)), xmlEscape("versions$!"+n.id+"@"+v.key), v.etag, len(v.data), v.mod.UTC().Format(http.TimeFormat))
		}
	}
	b.WriteString(`</d:multistatus>`)
	w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	w.WriteHeader(http.StatusMultiStatus)
	_, _ = io.WriteString(w, b.String())
}

// trashReq serves /remote.php/dav/spaces/trash-bin/<drive>[/<key>]: the
// personal trash, with the quirks measured on oCIS 9.0.0-rc.1.
func (s *Server) trashReq(w http.ResponseWriter, r *http.Request, a *account) {
	drive, key, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, trashPrefix), "/")
	key = strings.TrimSuffix(key, "/")
	s.mu.Lock()
	defer s.mu.Unlock()
	nodes := s.drives[drive]
	if nodes == nil || drive != a.driveID {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	idx := -1
	for i, it := range s.trash[drive] {
		if key != "" && it.key == key {
			idx = i
		}
	}
	switch {
	case r.Method == "PROPFIND" && key == "":
		s.trashPropfind(w, r, drive)
	case r.Method == "PROPFIND":
		if idx < 0 {
			w.WriteHeader(http.StatusInternalServerError) // measured: 500, not 404
			return
		}
		s.trashItemPropfind(w, r, drive, s.trash[drive][idx])
	case r.Method == "MOVE" && key != "":
		s.trashRestore(w, r, drive, nodes, idx)
	case r.Method == http.MethodDelete && key == "":
		// as in oCIS: a DELETE of the trash root empties the whole trash
		s.trash[drive] = nil
		w.WriteHeader(http.StatusNoContent)
	case r.Method == http.MethodDelete:
		if idx < 0 {
			w.WriteHeader(http.StatusConflict) // measured: an unknown key is a 409
			return
		}
		s.trash[drive] = append(s.trash[drive][:idx], s.trash[drive][idx+1:]...)
		w.WriteHeader(http.StatusNoContent)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (s *Server) trashRestore(w http.ResponseWriter, r *http.Request, drive string, nodes map[string]*node, idx int) {
	if idx < 0 {
		w.WriteHeader(http.StatusNotFound) // unknown, garbage or already restored
		return
	}
	du, err := url.Parse(r.Header.Get("Destination"))
	prefix := davPrefix + drive
	if err != nil || !strings.HasPrefix(du.Path, prefix+"/") {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	dst := path.Clean(strings.TrimPrefix(du.Path, prefix))
	if dst == "/" {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	if pn, ok := nodes[path.Dir(dst)]; !ok || !pn.dir {
		w.WriteHeader(http.StatusConflict)
		return
	}
	status := http.StatusCreated
	if _, exists := nodes[dst]; exists {
		if r.Header.Get("Overwrite") == "F" {
			w.WriteHeader(http.StatusPreconditionFailed)
			return
		}
		// measured: without Overwrite: F the taken path is replaced and its
		// item goes to the trash
		s.toTrash(drive, nodes, dst)
		status = http.StatusNoContent
	}
	it := s.trash[drive][idx]
	for i, o := range s.trash[drive] {
		if o == it {
			s.trash[drive] = append(s.trash[drive][:i], s.trash[drive][i+1:]...)
			break
		}
	}
	// measured: the restored item keeps its id, etag and mtime; its folders
	// get new etags
	for rel, n := range it.nodes {
		nodes[dst+rel] = n
	}
	s.bump(nodes, path.Dir(dst))
	w.WriteHeader(status)
}

func (s *Server) trashHref(drive, key string, dir bool) string {
	h := trashPrefix + url.PathEscape(drive)
	if key != "" {
		h += "/" + url.PathEscape(key)
	}
	if dir {
		h += "/"
	}
	return h
}

func writeTrashEntry(b *strings.Builder, href string, it *trashItem, rel string, n *node) {
	orig := it.orig + rel
	fmt.Fprintf(b, `<d:response><d:href>%s</d:href><d:propstat><d:prop><oc:trashbin-original-filename>%s</oc:trashbin-original-filename><oc:trashbin-original-location>%s</oc:trashbin-original-location><oc:trashbin-delete-timestamp>%s</oc:trashbin-delete-timestamp><oc:trashbin-delete-datetime>%s</oc:trashbin-delete-datetime>`,
		xmlEscape(href), xmlEscape(path.Base(orig)), xmlEscape(strings.TrimPrefix(orig, "/")),
		strconv.FormatInt(it.deleted.Unix(), 10), it.deleted.UTC().Format("Mon, 02 Jan 2006 15:04:05 -0700"))
	if n.dir {
		b.WriteString(`<d:resourcetype><d:collection/></d:resourcetype>`)
	} else {
		// measured: oCIS reports 0 for every trashed file, and no etag
		b.WriteString(`<d:getcontentlength>0</d:getcontentlength><d:resourcetype></d:resourcetype>`)
	}
	b.WriteString(`</d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response>`)
}

func (s *Server) trashPropfind(w http.ResponseWriter, r *http.Request, drive string) {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="utf-8"?><d:multistatus xmlns:d="DAV:" xmlns:oc="http://owncloud.org/ns">`)
	fmt.Fprintf(&b, `<d:response><d:href>%s</d:href><d:propstat><d:prop><d:resourcetype><d:collection/></d:resourcetype></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response>`,
		xmlEscape(s.trashHref(drive, "", true)))
	if r.Header.Get("Depth") != "0" {
		for _, it := range s.trash[drive] {
			writeTrashEntry(&b, s.trashHref(drive, it.key, it.nodes[""].dir), it, "", it.nodes[""])
		}
	}
	b.WriteString(`</d:multistatus>`)
	w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	w.WriteHeader(http.StatusMultiStatus)
	_, _ = io.WriteString(w, b.String())
}

// trashItemPropfind lists one trash item and, for a folder at Depth 1, its
// direct children (href <key>/<name>, as measured). Restoring such a child
// on its own is not modelled (a MOVE of <key>/<name> answers 404 here), and
// ocisclient refuses keys with a "/".
func (s *Server) trashItemPropfind(w http.ResponseWriter, r *http.Request, drive string, it *trashItem) {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="utf-8"?><d:multistatus xmlns:d="DAV:" xmlns:oc="http://owncloud.org/ns">`)
	root := it.nodes[""]
	writeTrashEntry(&b, s.trashHref(drive, it.key, root.dir), it, "", root)
	if r.Header.Get("Depth") != "0" && root.dir {
		for rel, n := range it.nodes {
			if rel != "" && path.Dir(rel) == "/" {
				href := strings.TrimSuffix(s.trashHref(drive, it.key, true), "/") + rel
				writeTrashEntry(&b, href, it, rel, n)
			}
		}
	}
	b.WriteString(`</d:multistatus>`)
	w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	w.WriteHeader(http.StatusMultiStatus)
	_, _ = io.WriteString(w, b.String())
}
