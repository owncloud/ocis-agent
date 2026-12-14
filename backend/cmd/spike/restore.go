package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/owncloud/ocis-agent/backend/internal/ocisclient"
)

const restorePropfind = `<?xml version="1.0"?><d:propfind xmlns:d="DAV:" xmlns:oc="http://owncloud.org/ns"><d:prop>` +
	`<d:getetag/><d:getlastmodified/><d:getcontentlength/><d:resourcetype/><oc:fileid/><oc:size/>` +
	`<oc:trashbin-original-filename/><oc:trashbin-original-location/><oc:trashbin-delete-timestamp/></d:prop></d:propfind>`

// restoreProbe measures listing and restoring file versions (meta endpoint,
// COPY) and personal-trash items (trash-bin endpoint, MOVE). Everything it
// creates lives below one folder whose trash entries it purges at the end.
type restoreProbe struct {
	ctx     context.Context
	c       *client
	cr      cred
	driveID string
	dir     string
	out     io.Writer

	mu  sync.Mutex
	ops []opMark
}

type opMark struct {
	at   time.Time
	name string
}

// mark records the start of an operation whose SSE events are reported. It
// first waits 1.5 s so that the events of the previous operation have arrived.
func (p *restoreProbe) mark(name string) {
	time.Sleep(1500 * time.Millisecond)
	p.mu.Lock()
	defer p.mu.Unlock()
	p.ops = append(p.ops, opMark{time.Now(), name})
}

func (p *restoreProbe) row(step, result string) { fmt.Fprintf(p.out, "| %s | %s |\n", step, result) }

func (p *restoreProbe) dav(name string) string { return davPath(p.driveID, name) }

func (p *restoreProbe) trash() string {
	return "/remote.php/dav/spaces/trash-bin/" + url.PathEscape(p.driveID)
}

func (p *restoreProbe) meta(fileID string) string {
	return "/remote.php/dav/meta/" + url.PathEscape(fileID) + "/v"
}

func (p *restoreProbe) req(method, pth string, hdr map[string]string, body string) (response, error) {
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	return p.c.do(p.ctx, p.cr, method, pth, hdr, rd)
}

func (p *restoreProbe) props(pth, depth string) (int, []davProps) {
	r, err := p.req("PROPFIND", pth, map[string]string{"Depth": depth}, restorePropfind)
	if err != nil {
		return 0, nil
	}
	if r.status != http.StatusMultiStatus {
		return r.status, nil
	}
	ps, _ := parseProps(r.body)
	return r.status, ps
}

func (p *restoreProbe) stat(name string) davProps {
	_, ps := p.props(p.dav(name), "0")
	if len(ps) == 0 {
		return davProps{}
	}
	return ps[0]
}

func (p *restoreProbe) get(name string) (int, string) {
	r, err := p.req(http.MethodGet, p.dav(name), nil, "")
	if err != nil {
		return 0, ""
	}
	return r.status, string(r.body)
}

// getAfterWrite GETs name right away and then every 20 ms for up to 3 s
// while it answers 425, and reports how many 425 answers it saw.
func (p *restoreProbe) getAfterWrite(name string) string {
	tooEarly := 0
	deadline := time.Now().Add(3 * time.Second)
	for {
		st, _ := p.get(name)
		if st != http.StatusTooEarly || time.Now().After(deadline) {
			return fmt.Sprintf("final %d after %d x 425", st, tooEarly)
		}
		tooEarly++
		time.Sleep(20 * time.Millisecond)
	}
}

// etagMoves samples the folder's ETag every 20 ms for d, starting from
// before (the value before the operation), and returns the distinct values
// seen after it.
func (p *restoreProbe) etagMoves(name, before string, d time.Duration) int {
	seen := map[string]bool{}
	last := before
	moves := 0
	for end := time.Now().Add(d); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		e := p.stat(name).ETag
		if e != "" && e != last && !seen[e] {
			seen[e] = true
			moves++
		}
		if e != "" {
			last = e
		}
	}
	return moves
}

// afterWrite measures a write that just returned: the GET 425 window and the
// folder ETag moves, concurrently.
func (p *restoreProbe) afterWrite(file, folder, folderBefore string) (get string, moves int) {
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { defer wg.Done(); moves = p.etagMoves(folder, folderBefore, 2*time.Second) }()
	get = p.getAfterWrite(file)
	wg.Wait()
	return get, moves
}

func st(r response, err error) string { return status(r, err) }

func probeRestore(ctx context.Context, c *client, cr cred, driveID string, out io.Writer) {
	p := &restoreProbe{ctx: ctx, c: c, cr: cr, driveID: driveID, out: out,
		dir: fmt.Sprintf("ocis-agent-spike-restore-%d", time.Now().UnixNano())}
	fmt.Fprintln(out, "## Versions and trash restore")
	fmt.Fprintf(out, "Probe folder `%s` (removed at the end, its trash entries purged)\n\n", p.dir)

	events, stop := p.listen(cr)
	defer p.cleanup()

	fmt.Fprintln(out, "| Step | Result |")
	fmt.Fprintln(out, "|---|---|")
	p.row("MKCOL probe folder", st(p.req("MKCOL", p.dav(p.dir), nil, "")))
	p.versions()
	p.trashProbe()
	p.overwrites()
	p.ancestors()

	time.Sleep(3 * time.Second) // late events
	stop()
	p.printEvents(<-events)
}

func (p *restoreProbe) versions() {
	f := p.dir + "/v.txt"
	var etags []string
	for i, body := range []string{"v1", "v22", "v333"} {
		r, err := p.req(http.MethodPut, p.dav(f), nil, body)
		p.row(fmt.Sprintf("PUT v.txt #%d", i+1), st(r, err))
		etags = append(etags, r.header.Get("ETag"))
		time.Sleep(50 * time.Millisecond)
	}
	fid := p.stat(f).FileID
	p.row("oc:fileid of v.txt has a node id after `!`", fmt.Sprint(nodeID(fid) != ""))
	if nodeID(fid) == "" || !ocisclient.ValidKey(fid) {
		p.row("abort", "no usable file id")
		return
	}

	code, vs := p.props(p.meta(fid), "1")
	keys := versionKeys(vs)
	p.row("PROPFIND meta/<fileid>/v Depth 1", fmt.Sprintf("%d, %d entries, %d versions", code, len(vs), len(keys)))
	if len(keys) != 2 {
		p.row("abort", "expected 2 versions")
		return
	}
	p.row("self entry href", fmt.Sprintf("`%s`", strings.ReplaceAll(vs[0].Href, nodeID(fid), "<node>")))
	p.row("version key shape", fmt.Sprintf("`%s`", strings.ReplaceAll(keys[0].key, nodeID(fid), "<node>")))
	p.row("key prefix is the file's node id + `.REV.`", fmt.Sprint(strings.HasPrefix(keys[0].key, nodeID(fid)+".REV.")))
	p.row("versions newest first (by key)", fmt.Sprint(keys[0].key > keys[1].key))
	p.row("version ETags = ETags of PUT #2 and #1 (the replaced content)", fmt.Sprint(keys[0].etag == etags[1] && keys[1].etag == etags[0]))
	p.row("version sizes", keys[0].size+", "+keys[1].size)
	p.row("version has oc:fileid", fmt.Sprint(keys[0].fileID != ""))

	_, gvs := p.props(p.meta(p.stat(p.dir).FileID), "1")
	p.row("versions of a folder", fmt.Sprintf("%d versions", len(versionKeys(gvs))))
	_, _ = p.req(http.MethodPut, p.dav(p.dir+"/one.txt"), nil, "x")
	code, ovs := p.props(p.meta(p.stat(p.dir+"/one.txt").FileID), "1")
	p.row("versions of a file written once", fmt.Sprintf("%d, %d versions", code, len(versionKeys(ovs))))

	oldest := keys[1]
	r, err := p.req(http.MethodGet, p.meta(fid)+"/"+url.PathEscape(oldest.key), nil, "")
	p.row("GET oldest version", fmt.Sprintf("%s, content is v1: %v, ETag header = version ETag: %v", st(r, err), string(r.body) == "v1", r.header.Get("ETag") == oldest.etag))

	before := p.stat(f)
	folderBefore := p.stat(p.dir).ETag
	restoredAt := time.Now().UTC()
	p.mark("version restore")
	r, err = p.req("COPY", p.meta(fid)+"/"+url.PathEscape(oldest.key),
		map[string]string{"Destination": p.c.base + p.dav(f), "Overwrite": "F"}, "")
	p.row("COPY oldest version onto the (existing) file, Overwrite: F", st(r, err))
	get, moves := p.afterWrite(f, p.dir, folderBefore)
	p.row("GET right after the restore", get)
	p.row("probe folder ETag moves within 2 s", fmt.Sprint(moves))
	after := p.stat(f)
	_, content := p.get(f)
	p.row("content after restore", fmt.Sprintf("`%s`", content))
	p.row("file ETag changed / = old version ETag", fmt.Sprintf("%v / %v", after.ETag != before.ETag, after.ETag == oldest.etag))
	p.row("file mtime after restore", fmt.Sprintf("%s (restore at %s, version mtime %s)", after.Modified, restoredAt.Format(http.TimeFormat), oldest.mod))
	p.row("file id unchanged", fmt.Sprint(after.FileID == fid))
	_, vs2 := p.props(p.meta(fid), "1")
	keys2 := versionKeys(vs2)
	has := false
	for _, k := range keys2 {
		has = has || k.key == oldest.key
	}
	p.row("versions after restore", fmt.Sprintf("%d, restored key still listed: %v, newest ETag = ETag before restore: %v", len(keys2), has, len(keys2) > 0 && keys2[0].etag == before.ETag))

	p.row("COPY the already restored key again", st(p.req("COPY", p.meta(fid)+"/"+url.PathEscape(oldest.key),
		map[string]string{"Destination": p.c.base + p.dav(f)}, "")))
	p.row("GET the already restored key", st(p.req(http.MethodGet, p.meta(fid)+"/"+url.PathEscape(oldest.key), nil, "")))
	p.row("COPY a well-formed unknown key", st(p.req("COPY", p.meta(fid)+"/"+url.PathEscape(nodeID(fid)+".REV.2020-01-01T00:00:00.000000000Z"),
		map[string]string{"Destination": p.c.base + p.dav(f)}, "")))
	p.row("COPY a garbage key", st(p.req("COPY", p.meta(fid)+"/garbage", map[string]string{"Destination": p.c.base + p.dav(f)}, "")))
	p.row("PROPFIND versions of an unknown file id", st(p.req("PROPFIND", p.meta(p.driveID+"!00000000-0000-0000-0000-000000000000"), map[string]string{"Depth": "1"}, "")))
	p.row("PROPFIND versions of a garbage file id", st(p.req("PROPFIND", p.meta("garbage"), map[string]string{"Depth": "1"}, "")))

	if len(keys2) > 0 {
		p.mark("version COPY with another Destination")
		r, err := p.req("COPY", p.meta(fid)+"/"+url.PathEscape(keys2[0].key),
			map[string]string{"Destination": p.c.base + p.dav(p.dir+"/elsewhere.txt"), "Overwrite": "F"}, "")
		code, _ := p.get(p.dir + "/elsewhere.txt")
		_, content := p.get(f)
		p.row("COPY newest version with Destination = another (new) path", fmt.Sprintf("%s; other path GET %d; original file now `%s`", st(r, err), code, content))
	}
	// a fresh listing: the COPY above consumed keys2[0]
	if _, vs3 := p.props(p.meta(fid), "1"); len(versionKeys(vs3)) > 0 {
		_, before := p.get(f)
		r, err := p.req("COPY", p.meta(fid)+"/"+url.PathEscape(versionKeys(vs3)[0].key),
			map[string]string{"Destination": p.c.base + p.dav(f), "If-Match": `"bogus"`}, "")
		_, after := p.get(f)
		p.row("COPY a version with a wrong If-Match", fmt.Sprintf("%s; content changed: %v", st(r, err), before != after))
	}
	// as ocisclient sends it: the file's own path as Destination, no Overwrite
	if _, vs4 := p.props(p.meta(fid), "1"); len(versionKeys(vs4)) > 0 {
		_, before := p.get(f)
		r, err := p.req("COPY", p.meta(fid)+"/"+url.PathEscape(versionKeys(vs4)[0].key), map[string]string{"Destination": p.c.base + p.dav(f)}, "")
		_, after := p.get(f)
		p.row("COPY a version, Destination only (no Overwrite header)", fmt.Sprintf("%s; content changed: %v", st(r, err), before != after))
	}
	p.row("versions survive delete + restore", p.versionsAcrossTrash(f, fid))
	p.crossKey()
}

// crossKey: COPY meta/<id of A>/v/<a version key of B>: whose content is
// restored, and onto which file?
func (p *restoreProbe) crossKey() {
	a, b := p.dir+"/cross-a.txt", p.dir+"/cross-b.txt"
	for _, f := range []string{a, b} {
		_, _ = p.req(http.MethodPut, p.dav(f), nil, path.Base(f)+"-1")
		_, _ = p.req(http.MethodPut, p.dav(f), nil, path.Base(f)+"-2")
	}
	fa, fb := p.stat(a).FileID, p.stat(b).FileID
	_, bvs := p.props(p.meta(fb), "1")
	keys := versionKeys(bvs)
	if !ocisclient.ValidKey(fa) || len(keys) == 0 {
		p.row("COPY meta/<A>/v/<key of B>", "skipped: no file id or no version of B")
		return
	}
	r, err := p.req("COPY", p.meta(fa)+"/"+url.PathEscape(keys[0].key), map[string]string{"Destination": p.c.base + p.dav(a)}, "")
	_, ca := p.get(a)
	_, cb := p.get(b)
	p.row("COPY meta/<A>/v/<key of B>", fmt.Sprintf("%s; A now `%s`, B now `%s`", st(r, err), ca, cb))
}

// ancestors: MOVE and COPY of a file onto its own parent folder, and a
// PROPFIND of meta/<file id> without /v.
func (p *restoreProbe) ancestors() {
	sub := p.dir + "/anc"
	f := sub + "/s.txt"
	_, _ = p.req("MKCOL", p.dav(sub), nil, "")
	_, _ = p.req(http.MethodPut, p.dav(f), nil, "s")
	for _, method := range []string{"MOVE", "COPY"} {
		for _, ow := range []string{"", "T", "F"} {
			hdr := map[string]string{"Destination": p.c.base + p.dav(sub)}
			if ow != "" {
				hdr["Overwrite"] = ow
			}
			r, err := p.req(method, p.dav(f), hdr, "")
			code, _ := p.get(f)
			p.row(fmt.Sprintf("%s of a file onto its parent folder, Overwrite %q", method, ow), fmt.Sprintf("%s; file still GET %d", st(r, err), code))
		}
	}
	fid := p.stat(f).FileID
	if ocisclient.ValidKey(fid) {
		p.row("PROPFIND meta/<file id> (without /v), Depth 1", st(p.req("PROPFIND", "/remote.php/dav/meta/"+url.PathEscape(fid), map[string]string{"Depth": "1"}, "")))
	}
}

// overwrites: MOVE and COPY of a file onto a taken path without
// Overwrite: F (and with T): is the replaced item trashed or destroyed?
func (p *restoreProbe) overwrites() {
	for _, method := range []string{"MOVE", "COPY"} {
		for _, ow := range []string{"", "T"} {
			src := fmt.Sprintf("%s/ow-src-%s%s.txt", p.dir, method, ow)
			dst := fmt.Sprintf("%s/ow-dst-%s%s.txt", p.dir, method, ow)
			_, _ = p.req(http.MethodPut, p.dav(src), nil, "src")
			_, _ = p.req(http.MethodPut, p.dav(dst), nil, "dst")
			id := p.stat(dst).FileID
			hdr := map[string]string{"Destination": p.c.base + p.dav(dst)}
			label := "no Overwrite header"
			if ow != "" {
				hdr["Overwrite"], label = ow, "Overwrite: "+ow
			}
			r, err := p.req(method, p.dav(src), hdr, "")
			_, content := p.get(dst)
			_, trashed, terr := p.trashEntry(dst)
			after := p.stat(dst).FileID
			_, vs := p.props(p.meta(after), "1")
			p.row(fmt.Sprintf("%s onto a taken file, %s", method, label), fmt.Sprintf("%s; content `%s`; replaced item in the trash: %v (%s); target keeps its file id: %v; target versions %d",
				st(r, err), content, trashed > 0, found(trashed, terr), id != "" && id == after, len(versionKeys(vs))))
		}
	}
}

// versionsAcrossTrash deletes the file, restores it from the trash and lists
// its versions again.
func (p *restoreProbe) versionsAcrossTrash(f, fid string) string {
	_, before := p.props(p.meta(fid), "1")
	p.mark("DELETE v.txt")
	if _, err := p.req(http.MethodDelete, p.dav(f), nil, ""); err != nil {
		return "delete failed"
	}
	key := p.trashKey(f)
	p.mark("trash restore of v.txt")
	r, err := p.restore(key, f, map[string]string{"Overwrite": "F"})
	_, after := p.props(p.meta(fid), "1")
	return fmt.Sprintf("restore %s; versions %d before, %d after; file id unchanged: %v",
		st(r, err), len(versionKeys(before)), len(versionKeys(after)), p.stat(f).FileID == fid)
}

type versionKey struct{ key, etag, size, mod, fileID string }

func versionKeys(ps []davProps) []versionKey {
	var out []versionKey
	for _, e := range ps {
		if strings.Contains(e.Href, "/v/") {
			out = append(out, versionKey{lastSegment(e.Href), e.ETag, e.Length, e.Modified, e.FileID})
		}
	}
	return out
}

// trashKey returns the key of the newest trash entry whose original location
// is name.
func (p *restoreProbe) trashKey(name string) string {
	e, _, _ := p.trashEntry(name) // a failed listing yields no key: nothing is sent
	return lastSegment(e.Href)
}

// trashMaxBody caps the probe's trash listings (the dev trash can be large).
const trashMaxBody = 64 << 20

// trashList lists the whole trash; a failed, oversized or unparseable
// listing is an error.
func (p *restoreProbe) trashList() ([]davProps, error) {
	r, err := p.c.doLimit(p.ctx, p.cr, "PROPFIND", p.trash(), map[string]string{"Depth": "1"}, strings.NewReader(restorePropfind), trashMaxBody)
	if err != nil {
		return nil, err
	}
	if r.status != http.StatusMultiStatus {
		return nil, fmt.Errorf("PROPFIND of the trash = %d", r.status)
	}
	return parseProps(r.body)
}

// itemProps PROPFINDs one trash item; without a usable key nothing is sent
// (it would address the trash root).
func (p *restoreProbe) itemProps(key, depth string) (int, []davProps) {
	if !ocisclient.ValidKey(key) {
		return 0, nil
	}
	return p.props(p.trash()+"/"+url.PathEscape(key), depth)
}

// itemStatus is the status of a PROPFIND of one trash item, or "no key".
func (p *restoreProbe) itemStatus(key, depth string) string {
	if !ocisclient.ValidKey(key) {
		return "no key"
	}
	return st(p.req("PROPFIND", p.trash()+"/"+url.PathEscape(key), map[string]string{"Depth": depth}, ""))
}

// trashEntry returns the newest trash entry whose original location is
// name and how many there are; a failed listing is returned as the error.
func (p *restoreProbe) trashEntry(name string) (davProps, int, error) {
	ps, err := p.trashList()
	if err != nil {
		return davProps{}, 0, err
	}
	e, n := pickEntry(ps, name)
	return e, n, nil
}

// pickEntry returns the entry for name with the largest delete timestamp
// (compared as numbers) and the number of entries for name.
func pickEntry(ps []davProps, name string) (davProps, int) {
	var best davProps
	bestTS := int64(-1)
	n := 0
	for _, e := range ps {
		if e.OrigLoc != name {
			continue
		}
		n++
		ts, err := strconv.ParseInt(e.DeleteTS, 10, 64)
		if err != nil {
			ts = -1
		}
		if n == 1 || ts > bestTS {
			best, bestTS = e, ts
		}
	}
	return best, n
}

// found reports a count from trashEntry, or the listing's failure.
func found(n int, err error) string {
	if err != nil {
		return "trash listing failed: " + err.Error()
	}
	return strconv.Itoa(n)
}

// errNoKey: a trash request without a usable key is never sent.
var errNoKey = errors.New("skipped: no valid trash key")

func (p *restoreProbe) restore(key, to string, hdr map[string]string) (response, error) {
	if !ocisclient.ValidKey(key) {
		return response{}, errNoKey
	}
	h := map[string]string{"Destination": p.c.base + p.dav(to)}
	for k, v := range hdr {
		h[k] = v
	}
	return p.req("MOVE", p.trash()+"/"+url.PathEscape(key), h, "")
}

// purge deletes one trash entry for good.
func (p *restoreProbe) purge(key string) (response, error) {
	if !ocisclient.ValidKey(key) {
		return response{}, errNoKey
	}
	return p.req(http.MethodDelete, p.trash()+"/"+url.PathEscape(key), nil, "")
}

func (p *restoreProbe) trashProbe() {
	t := p.dir + "/t.txt"
	_, _ = p.req(http.MethodPut, p.dav(t), nil, "hi")
	orig := p.stat(t)
	folderBefore := p.stat(p.dir).ETag
	p.mark("DELETE t.txt")
	p.row("DELETE t.txt", st(p.req(http.MethodDelete, p.dav(t), nil, "")))
	p.row("probe folder ETag moves within 2 s after DELETE", fmt.Sprint(p.etagMoves(p.dir, folderBefore, 2*time.Second)))

	all, err := p.trashList()
	p.row("PROPFIND trash-bin/<drive> Depth 1", fmt.Sprintf("%d entries (self included), error: %v", len(all), err))
	if len(all) > 0 {
		p.row("self entry", fmt.Sprintf("href ends in `/`: %v, collection: %v", strings.HasSuffix(all[0].Href, "/"), all[0].Dir))
	}
	e, n, terr := p.trashEntry(t)
	key := lastSegment(e.Href)
	p.row("trash entry for t.txt", fmt.Sprintf("found %s; key = node id of the file: %v", found(n, terr), key != "" && key == nodeID(orig.FileID)))
	p.row("entry props", fmt.Sprintf("name `%s`, location `%s` (no leading slash), getcontentlength `%s` (file had 2 bytes), oc:size `%s`, getetag `%s`, oc:fileid `%s`, timestamp within 10 s of now: %v",
		e.OrigName, strings.TrimPrefix(e.OrigLoc, p.dir), e.Length, e.Size, e.ETag, e.FileID, tsNear(e.DeleteTS)))
	p.row("PROPFIND of the entry itself, Depth 0", p.itemStatus(key, "0"))

	_, _ = p.req(http.MethodPut, p.dav(t), nil, "occupied")
	p.mark("trash restore onto a taken path, Overwrite: F")
	r, err := p.restore(key, t, map[string]string{"Overwrite": "F"})
	_, content := p.get(t)
	p.row("MOVE restore onto a taken path, Overwrite: F", fmt.Sprintf("%s; taken file still `%s`", st(r, err), content))
	p.mark("trash restore, parent missing")
	r, err = p.restore(key, p.dir+"/missing/t.txt", map[string]string{"Overwrite": "F"})
	p.row("MOVE restore, parent folder missing", st(r, err))
	_, _ = p.req(http.MethodDelete, p.dav(t), nil, "") // the occupier goes to the trash too

	folderBefore = p.stat(p.dir).ETag
	p.mark("trash restore of t.txt")
	r, err = p.restore(key, t, map[string]string{"Overwrite": "F"})
	p.row("MOVE restore to the original path, Overwrite: F", st(r, err))
	get, moves := p.afterWrite(t, p.dir, folderBefore)
	p.row("GET right after the restore", get)
	p.row("probe folder ETag moves within 2 s", fmt.Sprint(moves))
	after := p.stat(t)
	_, content = p.get(t)
	p.row("restored file", fmt.Sprintf("content `%s`; file id same: %v; ETag same: %v; mtime same: %v (%s -> %s)",
		content, after.FileID == orig.FileID, after.ETag == orig.ETag, after.Modified == orig.Modified, orig.Modified, after.Modified))
	_, n, terr = p.trashEntry(t)
	p.row("trash entries for t.txt after restore", found(n, terr)+" (the occupier's)")
	p.mark("MOVE of already restored, unknown and garbage keys")
	p.row("MOVE the already restored key", st(p.restore(key, p.dir+"/t2.txt", map[string]string{"Overwrite": "F"})))
	p.row("PROPFIND the already restored key, Depth 0", p.itemStatus(key, "0"))
	p.row("MOVE an unknown uuid key", st(p.restore("00000000-0000-0000-0000-000000000000", p.dir+"/t2.txt", map[string]string{"Overwrite": "F"})))
	p.row("MOVE a garbage key", st(p.restore("garbage", p.dir+"/t2.txt", map[string]string{"Overwrite": "F"})))

	p.mark("later steps (deletes, restores, folder)")
	_, _ = p.req(http.MethodDelete, p.dav(t), nil, "")
	key2 := p.trashKey(t)
	p.row("key after a second delete of the restored file = first key", fmt.Sprint(key2 == key))
	r, err = p.restore(key2, p.dir+"/t-other.txt", map[string]string{"Overwrite": "F"})
	code, content := p.get(p.dir + "/t-other.txt")
	p.row("MOVE restore to another name", fmt.Sprintf("%s; GET %d `%s`", st(r, err), code, content))

	_, _ = p.req(http.MethodDelete, p.dav(p.dir+"/t-other.txt"), nil, "")
	key3 := p.trashKey(p.dir + "/t-other.txt")
	_, _ = p.req(http.MethodPut, p.dav(t), nil, "occupied2")
	r, err = p.restore(key3, t, nil)
	_, content = p.get(t)
	_, occ, terr := p.trashEntry(t)
	p.row("MOVE restore onto a taken path WITHOUT Overwrite header", fmt.Sprintf("%s; file now `%s`; trash entries for t.txt %s", st(r, err), content, found(occ, terr)))
	r, err = p.restore(key3, t, map[string]string{"Overwrite": "T"})
	_, content = p.get(t)
	p.row("MOVE restore onto a taken path, Overwrite: T", fmt.Sprintf("%s; file now `%s`", st(r, err), content))

	sub := p.dir + "/sub"
	_, _ = p.req("MKCOL", p.dav(sub), nil, "")
	_, _ = p.req(http.MethodPut, p.dav(sub+"/a.txt"), nil, "a")
	_, _ = p.req(http.MethodDelete, p.dav(sub), nil, "")
	se, _, serr := p.trashEntry(sub)
	_, child, cerr := p.trashEntry(sub + "/a.txt")
	if serr != nil || cerr != nil {
		p.row("deleted folder in the trash", "trash listing failed: "+errors.Join(serr, cerr).Error())
	}
	skey := lastSegment(se.Href)
	code, inner := p.itemProps(skey, "1")
	p.row("deleted folder in the trash", fmt.Sprintf("listed: %v, collection %v, oc:size `%s`; child listed separately: %v; PROPFIND entry Depth 1: %d, %d entries",
		skey != "", se.Dir, se.Size, child > 0, code, len(inner)))
	if len(inner) > 1 {
		p.row("child entry in the folder listing", fmt.Sprintf("href `%s`, location `%s`", strings.ReplaceAll(inner[1].Href, p.driveID, "<drive>"), strings.TrimPrefix(inner[1].OrigLoc, p.dir)))
	}
	r, err = p.restore(skey, sub, map[string]string{"Overwrite": "F"})
	code, content = p.get(sub + "/a.txt")
	p.row("MOVE restore of the folder", fmt.Sprintf("%s; child GET %d `%s`", st(r, err), code, content))
}

func tsNear(ts string) bool {
	var n int64
	if _, err := fmt.Sscan(ts, &n); err != nil {
		return false
	}
	d := time.Since(time.Unix(n, 0))
	return d > -10*time.Second && d < 10*time.Second
}

type timedEvent struct {
	at time.Time
	ev sseEvent
}

// listen opens the SSE stream for the probe's duration.
func (p *restoreProbe) listen(cr cred) (<-chan []timedEvent, func()) {
	out := make(chan []timedEvent, 1)
	sctx, cancel := context.WithCancel(p.ctx)
	req, err := http.NewRequestWithContext(sctx, http.MethodGet, p.c.base+ssePath, nil)
	if err != nil {
		out <- nil
		return out, cancel
	}
	req.SetBasicAuth(cr.user, cr.secret)
	req.Header.Set("Accept", "text/event-stream")
	resp, err := p.c.http.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		if resp != nil {
			resp.Body.Close()
		}
		out <- nil
		return out, cancel
	}
	go func() {
		defer resp.Body.Close()
		var evs []timedEvent
		_ = readSSE(resp.Body, func(e sseEvent) { evs = append(evs, timedEvent{time.Now(), e}) })
		out <- evs
	}()
	time.Sleep(time.Second) // let the stream settle
	return out, cancel
}

// printEvents attributes every event to the latest marked operation before it.
func (p *restoreProbe) printEvents(evs []timedEvent) {
	fmt.Fprintln(p.out)
	fmt.Fprintln(p.out, "SSE events (name only) after each marked operation:")
	p.mu.Lock()
	ops := append([]opMark(nil), p.ops...)
	p.mu.Unlock()
	sort.Slice(ops, func(i, j int) bool { return ops[i].at.Before(ops[j].at) })
	per := map[string][]string{}
	for _, e := range evs {
		op := "(before the first mark)"
		for _, o := range ops {
			if !e.at.Before(o.at) {
				op = o.name
			}
		}
		per[op] = append(per[op], e.ev.Name)
	}
	for _, o := range ops {
		fmt.Fprintf(p.out, "- %s: %s\n", o.name, strings.Join(per[o.name], ", "))
	}
	fmt.Fprintln(p.out)
}

// cleanup deletes the probe folder and purges every trash entry whose
// original location lies inside it (and nothing else).
func (p *restoreProbe) cleanup() {
	r, err := p.req(http.MethodDelete, p.dav(p.dir), nil, "")
	fmt.Fprintf(p.out, "- cleanup: DELETE probe folder %s\n", st(r, err))
	ps, err := p.trashList()
	if err != nil {
		fmt.Fprintf(p.out, "- cleanup: the trash could not be listed (%v): its probe entries are NOT purged\n\n", err)
		return
	}
	purged, failed := 0, 0
	var codes []string
	for _, e := range ps {
		if e.OrigLoc != p.dir && !strings.HasPrefix(e.OrigLoc, p.dir+"/") {
			continue
		}
		r, err := p.purge(lastSegment(e.Href))
		if err != nil || r.status/100 != 2 {
			failed++
		} else {
			purged++
		}
		codes = append(codes, st(r, err))
	}
	fmt.Fprintf(p.out, "- cleanup: purged %d trash entries (DELETE trash-bin/<drive>/<key>: %s), %d failed\n\n", purged, strings.Join(codes, ", "), failed)
}
