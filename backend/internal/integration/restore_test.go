//go:build integration && unix

package integration

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/owncloud/ocis-agent/backend/internal/ocisclient"
	"github.com/owncloud/ocis-agent/backend/internal/ocisclient/fakeocis"
)

// restoreEnv is one oCIS (the real one or fakeocis) for restoreFlow.
type restoreEnv struct {
	c     *ocisclient.Client
	cr    ocisclient.Creds
	drive string
	// del deletes a file (on the dev stack through the harness, so its trash
	// entries are purged)
	del func(p string) error
	// track records a path the flow may create (the harness's rules)
	track func(p string)
}

// restoreFlow lists and restores versions and a trash item of the file p
// through ocisclient and returns what it observed, one line per step, so
// that the dev stack and fakeocis can be compared line by line.
func restoreFlow(ctx context.Context, e restoreEnv, p string) ([]string, error) {
	var log []string
	add := func(format string, a ...any) { log = append(log, fmt.Sprintf(format, a...)) }
	errKind := func(err error) string {
		var se *ocisclient.StatusError
		switch {
		case err == nil:
			return "ok"
		case errors.Is(err, ocisclient.ErrRestoreUnconfirmed): // first: the restore happened
			return "ErrRestoreUnconfirmed"
		case errors.Is(err, ocisclient.ErrOutcomeUnknown):
			return "ErrOutcomeUnknown"
		case errors.Is(err, ocisclient.ErrNoParent):
			return "ErrNoParent"
		case errors.Is(err, ocisclient.ErrExists):
			return "ErrExists"
		case errors.Is(err, ocisclient.ErrPrecondition):
			return "ErrPrecondition"
		case errors.Is(err, ocisclient.ErrInvalidPath):
			return "ErrInvalidPath"
		case errors.Is(err, ocisclient.ErrNotFound):
			return "ErrNotFound"
		case errors.As(err, &se):
			return fmt.Sprintf("status %d", se.Status)
		}
		return "error"
	}

	// each ETag is taken once the upload has settled: postprocessing may
	// move it again after the PUT answered
	var etags []string
	for _, body := range []string{"v1", "v22", "v333"} {
		if _, err := e.c.Put(ctx, e.cr, e.drive, p, []byte(body), ""); err != nil {
			return log, fmt.Errorf("put: %w", err)
		}
		etag, err := settledETag(ctx, e, p)
		if err != nil {
			return log, err
		}
		etags = append(etags, etag)
	}
	st, err := e.c.Stat(ctx, e.cr, e.drive, p)
	if err != nil {
		return log, fmt.Errorf("stat: %w", err)
	}
	fid := st.ID
	node, ok := ocisclient.TrashKey(fid)
	if !ok {
		return log, fmt.Errorf("no trash key in the file id")
	}
	vs, err := e.c.ListVersions(ctx, e.cr, e.drive, fid)
	if err != nil {
		return log, fmt.Errorf("list versions: %w", err)
	}
	add("versions: %d", len(vs))
	if len(vs) != 2 {
		return log, fmt.Errorf("%d versions, want 2: the restore steps cannot run", len(vs))
	}
	add("version ETags are the replaced contents': %v", vs[0].ETag == etags[1] && vs[1].ETag == etags[0])
	add("key starts with the node id: %v", strings.HasPrefix(vs[0].Key, node+".REV."))
	add("restore oldest with a stale expected ETag: %s", errKind(e.c.RestoreVersion(ctx, e.cr, e.drive, p, fid, vs[1].Key, etags[0])))
	add("restore oldest: %s", errKind(e.c.RestoreVersion(ctx, e.cr, e.drive, p, fid, vs[1].Key, etags[2])))
	data, etag, err := e.c.Get(ctx, e.cr, e.drive, p, 100)
	add("content after restore: %q, new ETag: %v, %s", data, etag != etags[2] && etag != etags[0], errKind(err))
	after, err := e.c.ListVersions(ctx, e.cr, e.drive, fid)
	add("versions after restore: %d, newest is the replaced content: %v, %s", len(after), len(after) > 0 && after[0].ETag == etags[2], errKind(err))
	now, err := e.c.Stat(ctx, e.cr, e.drive, p)
	if err != nil {
		return log, fmt.Errorf("stat: %w", err)
	}
	add("restore the same key again: %s", errKind(e.c.RestoreVersion(ctx, e.cr, e.drive, p, fid, vs[1].Key, now.ETag)))
	add("restore a garbage key (refused before any request): %s", errKind(e.c.RestoreVersion(ctx, e.cr, e.drive, p, fid, "garbage", now.ETag)))

	beforeETag, err := settledETag(ctx, e, p)
	if err != nil {
		return log, err
	}
	if err := e.del(p); err != nil {
		return log, fmt.Errorf("delete: %w", err)
	}
	items, err := e.c.ListTrash(ctx, e.cr, e.drive)
	if err != nil {
		return log, fmt.Errorf("list trash: %w", err)
	}
	var item *ocisclient.TrashItem
	for i := range items {
		if items[i].Key == node {
			item = &items[i]
		}
	}
	add("trash item keyed by the node id: %v", item != nil)
	if item == nil {
		return log, errors.New("no trash item with the file's key: the trash restore steps cannot run")
	}
	add("trash item: name %v, original path %v, dir %v", item.Name == p[1:], item.OriginalPath == p, item.Dir)

	if _, err := e.c.Put(ctx, e.cr, e.drive, p, []byte("occupied"), ""); err != nil {
		return log, fmt.Errorf("put occupier: %w", err)
	}
	add("restore onto the taken path: %s", errKind(e.c.RestoreTrash(ctx, e.cr, e.drive, node, p)))
	data, _, _ = e.c.Get(ctx, e.cr, e.drive, p, 100)
	add("taken file kept: %v", string(data) == "occupied")
	if err := e.del(p); err != nil {
		return log, fmt.Errorf("delete occupier: %w", err)
	}
	add("restore to the original path: %s", errKind(e.c.RestoreTrash(ctx, e.cr, e.drive, node, p)))
	restored, err := e.c.Stat(ctx, e.cr, e.drive, p)
	add("restored file keeps id and ETag: %v %v, %s", restored.ID == fid, restored.ETag == beforeETag, errKind(err))
	e.track(p + "-again") // expected to fail, but a wrong outcome would create it
	add("restore the same key again: %s", errKind(e.c.RestoreTrash(ctx, e.cr, e.drive, node, p+"-again")))
	return log, nil
}

// settledETag waits (up to 15 s) until p is no longer postprocessed and its
// ETag kept its value for a second, and returns it.
func settledETag(ctx context.Context, e restoreEnv, p string) (string, error) {
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		busy, err := e.c.Processing(ctx, e.cr, e.drive, p)
		if err != nil {
			return "", fmt.Errorf("processing: %w", err)
		}
		if busy {
			time.Sleep(100 * time.Millisecond)
			continue
		}
		a, err := e.c.Stat(ctx, e.cr, e.drive, p)
		if err != nil {
			return "", fmt.Errorf("stat: %w", err)
		}
		time.Sleep(time.Second)
		b, err := e.c.Stat(ctx, e.cr, e.drive, p)
		if err != nil {
			return "", fmt.Errorf("stat: %w", err)
		}
		if a.ETag == b.ETag && a.ETag != "" {
			return a.ETag, nil
		}
	}
	return "", fmt.Errorf("the ETag of %s did not settle", p)
}

// (i) versions and trash restore behave the same on the dev stack and on
// fakeocis (only the test's own file, which is deleted and purged at the end).
func scenarioRestoreFakeVsReal(t *testing.T, h *harness) {
	ctx := context.Background()
	bearer, err := h.bearer()
	if err != nil {
		t.Fatal(err)
	}
	real, err := ocisclient.New(h.base, ocisclient.WithHTTPClient(h.http))
	if err != nil {
		t.Fatal(err)
	}
	p := "/ocis-agent-it-" + strings.Trim(marker(), "[]") + ".txt"
	h.track(p)
	t.Cleanup(func() { h.davDelete(t, p); h.davDelete(t, p+"-again") })
	got, err := restoreFlow(ctx, restoreEnv{c: real, cr: ocisclient.Bearer(ocisclient.Secret(bearer)), drive: h.driveID, track: h.track, del: func(p string) error {
		st, err := h.remove(p)
		if err == nil && st != http.StatusNoContent {
			err = fmt.Errorf("DELETE = %d", st)
		}
		return err
	}}, p)
	if err != nil {
		t.Fatalf("dev stack: %v (after %v)", err, got)
	}

	fake := fakeocis.New(t)
	fake.AddUser(demoUser, demoPassword, "u1", "s1$p1")
	fc, err := ocisclient.New(fake.URL)
	if err != nil {
		t.Fatal(err)
	}
	cr := ocisclient.AppToken(demoUser, demoPassword)
	want, err := restoreFlow(ctx, restoreEnv{c: fc, cr: cr, drive: "s1$p1", track: func(string) {}, del: func(p string) error {
		return fc.Delete(ctx, cr, "s1$p1", p)
	}}, p)
	if err != nil {
		t.Fatalf("fakeocis: %v (after %v)", err, want)
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("the dev stack and fakeocis differ:\ndev stack:\n  %s\nfakeocis:\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
	t.Logf("dev stack and fakeocis agree:\n  %s", strings.Join(got, "\n  "))
}
