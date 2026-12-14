package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"path"
	"time"

	"github.com/owncloud/ocis-agent/backend/internal/memory"
	"github.com/owncloud/ocis-agent/backend/internal/ocisclient"
	"github.com/owncloud/ocis-agent/backend/internal/store"
)

// A conversation can be started about a selection: 1 to
// store.MaxContextItems files or folders of the caller's personal drive,
// each stat-ed with the request's own bearer. The selection is stored with
// the conversation and never changes; paths and names are untrusted.

// conversationMaxBody is the body limit of POST /conversations: 20 paths of
// up to 4 KiB, each escaped to at most twice its size (only '"' and '\'
// need an escape, and a path holds no control characters).
const conversationMaxBody = 256 << 10

// selectionCooldown is the per-user pause between two creates with a
// selection, which cost up to store.MaxContextItems stats in oCIS each.
const selectionCooldown = time.Second

type contextItemBody struct {
	Path json.RawMessage `json:"path"`
}

// errUpstreamMalformed: oCIS described an item without a usable file id.
var errUpstreamMalformed = newAPIError(http.StatusBadGateway, "upstream_unavailable")

// contextPaths checks the selection of a create body before anything is
// asked of oCIS: nil for no selection (absent or null), else 1 to
// store.MaxContextItems clean absolute paths that are neither the root nor
// reserved (memory.IsReserved). A missing or non-string path is
// errBadJSON; every other refusal is bad_context, with the item's index
// where one item is at fault.
func contextPaths(items []contextItemBody, present bool) ([]string, error) {
	if !present {
		return nil, nil
	}
	if len(items) == 0 || len(items) > store.MaxContextItems {
		return nil, errBadContext
	}
	paths := make([]string, len(items))
	for i, it := range items {
		p, err := jsonString(it.Path)
		if err != nil {
			return nil, err
		}
		if !usableContextPath(p) {
			return nil, &contextError{index: i}
		}
		paths[i] = p
	}
	return paths, nil
}

// usableContextPath: a valid context path outside the agent's folder.
func usableContextPath(p string) bool {
	return store.ValidateContextPath(p) == nil && !memory.IsReserved(p)
}

// statContext stats every path on the caller's personal drive with the
// request's bearer, in order. A missing item (or a path oCIS refuses as
// invalid), one oCIS reports at a reserved or unusable path, and a second
// occurrence of the same item are bad_context with that index; an item
// without a usable file id is upstream_unavailable; other oCIS errors are
// mapped as usual.
func (s *Server) statContext(ctx context.Context, p Principal, bearer ocisclient.Secret, paths []string) ([]store.ContextItem, error) {
	if s.d.Files == nil {
		return nil, newAPIError(http.StatusServiceUnavailable, "unavailable")
	}
	cr := ocisclient.Bearer(bearer)
	ids, seenPaths := map[string]bool{}, map[string]bool{}
	out := make([]store.ContextItem, 0, len(paths))
	for i, want := range paths {
		e, err := s.d.Files.Stat(ctx, cr, p.DriveID, want)
		switch {
		case errors.Is(err, ocisclient.ErrNotFound), errors.Is(err, ocisclient.ErrInvalidPath):
			return nil, &contextError{index: i}
		case err != nil:
			return nil, err
		}
		if store.ValidateFileID(e.ID) != nil {
			return nil, errUpstreamMalformed
		}
		if !usableContextPath(e.Path) || ids[e.ID] || seenPaths[e.Path] {
			return nil, &contextError{index: i}
		}
		ids[e.ID], seenPaths[e.Path] = true, true
		it := store.ContextItem{Path: e.Path, FileID: e.ID, Type: store.ItemFile, Name: path.Base(e.Path), Size: e.Size, ModTime: e.ModTime}
		if e.Dir {
			it.Type, it.Size = store.ItemFolder, 0 // oCIS reports no size for a folder
		}
		out = append(out, it)
	}
	return out, nil
}

func contextViewOf(items []store.ContextItem) []contextItemView {
	out := make([]contextItemView, 0, len(items))
	for _, it := range items {
		v := contextItemView{Path: it.Path, FileID: it.FileID, Type: it.Type, Name: it.Name, Modified: timeView(it.ModTime)}
		if it.Type != store.ItemFolder {
			size := it.Size
			v.Size = &size
		}
		out = append(out, v)
	}
	return out
}
