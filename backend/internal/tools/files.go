package tools

import (
	"crypto/sha256"
	"encoding/hex"
	"path"

	"github.com/owncloud/ocis-agent/backend/internal/ocisclient"
)

// FileRef is a file a tool result names, with the ref the model cites it by
// ([[file:<ref>]]). FileID and Link come from ocisclient, which accepts only
// ids of the user's drive and private links on the configured oCIS origin;
// Name and Path are untrusted file data.
type FileRef struct {
	Ref    string `json:"ref"`
	FileID string `json:"file_id"`
	Name   string `json:"name"`
	Path   string `json:"path"`
	Link   string `json:"link"`
	Dir    bool   `json:"dir,omitempty"`
}

// RefOf returns the ref of a file id: "f" and 8 hex digits of its SHA-256.
// The same file has the same ref in every result of a job, and the ref
// carries nothing the model could turn into a URL.
func RefOf(fileID string) string {
	sum := sha256.Sum256([]byte(fileID))
	return "f" + hex.EncodeToString(sum[:4])
}

// fileRef returns the ref of an entry with a file id and a verified link.
func fileRef(e ocisclient.Entry) (FileRef, bool) {
	if e.FileID == "" || e.Link == "" {
		return FileRef{}, false
	}
	return FileRef{Ref: RefOf(e.FileID), FileID: e.FileID, Name: path.Base(e.Path), Path: e.Path, Link: e.Link, Dir: e.Dir}, true
}

// fileRefs returns the refs of the entries that have one.
func fileRefs(entries []ocisclient.Entry) []FileRef {
	var out []FileRef
	for _, e := range entries {
		if r, ok := fileRef(e); ok {
			out = append(out, r)
		}
	}
	return out
}
