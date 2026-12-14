// Package undo plans the undo of an ended job's file changes. The plan is
// computed by the server from what the job actually did (the item records
// of its approvals, internal/tools ItemRecord) and the current state of the
// files, never by the model, so it is deterministic. It becomes the
// arguments of one files.undo call, which the gate classifies and requests
// as one approval like any other action.
//
// From the original's records, newest first:
//
//	write_new, copy (destination)      -> trash, if it still has the ETag the job left
//	create_folder, reorganize mkdir    -> trash, only if empty when the item runs
//	move, reorganize move              -> move back, if unchanged and the old path is free
//	overwrite                          -> restore the superseded version, if the file has the ETag the job wrote
//	delete, reorganize trash           -> restore from the trash to the original path, if free
//
// A record of an uncertain outcome (an unknown approval or item, or a done
// item that was found rather than performed, Observed) gets only the
// inverses that are safe to confirm: move back (the item is at its new
// path and the old one is free) and restore from the trash (the entry is
// there); anything else is listed as "the outcome of the change is
// uncertain". Items an earlier undo job of the same original reversed are
// "already undone"; a rejected, partly approved or cancelled undo blocks
// nothing, since only done records count.
package undo

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/owncloud/ocis-agent/backend/internal/ocisclient"
	"github.com/owncloud/ocis-agent/backend/internal/store"
	"github.com/owncloud/ocis-agent/backend/internal/tools"
)

// Errors of Load.
var (
	// ErrNotEnded: the job has not ended yet.
	ErrNotEnded = errors.New("undo: the job has not ended")
	// ErrNotUndoable: the job is an undo job itself.
	ErrNotUndoable = errors.New("undo: an undo job cannot be undone")
)

// MaxItems is the most items one undo holds (files.undo's limit); the rest
// are listed as not in this undo.
const MaxItems = 500

// maxEarlierUndos caps the earlier undo jobs whose records are read.
const maxEarlierUndos = 200

// maxApprovals caps the original's approvals that are read (in pages);
// the rest are counted and listed as not in this undo.
const maxApprovals = 5000

// pageBytes bounds one page of approvals read by Load.
const pageBytes = 8 << 20

// Source is what a plan reads from the database.
type Source struct {
	Job       store.Job
	Approvals []store.Approval // the original's settled (and executing) approvals, in call order
	Undone    map[string]bool  // refs an earlier undo job reversed (a done record)
	// Unread counts approvals past maxApprovals (never read; listed as too
	// many)
	Unread int
}

// settledStates are the approval states Load reads: what ran (executed,
// failed, unknown) and what is still running (executing, listed as
// uncertain).
var settledStates = []store.ApprovalState{store.ApprovalExecuted, store.ApprovalFailed, store.ApprovalUnknown, store.ApprovalExecuting}

// listAll pages through the job's approvals in the states (newest first),
// at most max of them; it reports how many more there are.
func listAll(tx store.Tx, userID, jobID string, states []store.ApprovalState, max int) ([]store.Approval, int, error) {
	var out []store.Approval
	extra := 0
	f := store.ApprovalFilter{JobID: jobID, States: states, Limit: 500, MaxBytes: pageBytes}
	for {
		page, err := tx.ListApprovals(userID, f)
		if err != nil {
			return nil, 0, err
		}
		for _, a := range page {
			if len(out) < max {
				out = append(out, a)
			} else {
				extra++
			}
		}
		if len(page) == 0 || (len(page) < f.Limit && f.MaxBytes == 0) {
			return out, extra, nil
		}
		last := page[len(page)-1]
		f.Before = &store.PageKey{At: last.RequestedAt, ID: last.ID}
	}
}

// Load reads the original job, its approvals and the records of its earlier
// undo jobs (except self, the job planning now). ErrNotFound for an unknown
// job, ErrNotEnded or ErrNotUndoable.
func Load(tx store.Tx, userID, jobID, self string) (Source, error) {
	j, err := tx.GetJob(userID, jobID)
	if err != nil {
		return Source{}, err
	}
	if j.TriggerKind == store.TriggerUndo {
		return Source{}, ErrNotUndoable
	}
	if !j.State.Terminal() {
		return Source{}, ErrNotEnded
	}
	list, extra, err := listAll(tx, userID, jobID, settledStates, maxApprovals)
	if err != nil {
		return Source{}, fmt.Errorf("undo: list approvals: %w", err)
	}
	src := Source{Job: j, Undone: map[string]bool{}, Unread: extra}
	for _, a := range list {
		if a.Tool != tools.UndoTool {
			src.Approvals = append(src.Approvals, a)
		}
	}
	sort.SliceStable(src.Approvals, func(i, k int) bool { return before(src.Approvals[i], src.Approvals[k]) })
	undos, err := tx.ListUndoJobs(userID, jobID)
	if err != nil {
		return Source{}, fmt.Errorf("undo: list undo jobs: %w", err)
	}
	n := 0
	for _, u := range undos {
		if u.ID == self {
			continue
		}
		if n++; n > maxEarlierUndos {
			break
		}
		as, _, err := listAll(tx, userID, u.ID, []store.ApprovalState{store.ApprovalExecuted, store.ApprovalFailed, store.ApprovalUnknown}, maxApprovals)
		if err != nil {
			return Source{}, fmt.Errorf("undo: list undo approvals: %w", err)
		}
		for _, a := range as {
			if a.Tool != tools.UndoTool {
				continue
			}
			o, err := store.DecodeOutcome(a.Result)
			if err != nil || o.Result == nil {
				continue
			}
			for _, it := range o.Result.Items {
				if it.Status != tools.ItemDone {
					continue
				}
				for _, r := range append([]string{it.Ref}, it.Also...) {
					if r != "" {
						src.Undone[r] = true
					}
				}
			}
		}
	}
	return src, nil
}

// when is the time an approval's call ran (executed, else decided, else
// requested); only a tie-break within the call order.
func when(a store.Approval) time.Time {
	switch {
	case a.ExecutedAt != nil:
		return *a.ExecutedAt
	case a.DecidedAt != nil:
		return *a.DecidedAt
	}
	return a.RequestedAt
}

// since is the earliest time the approval's call can have changed a file:
// its decision (or its request), never its settling, which a reconcile can
// put minutes after the change.
func since(a store.Approval) time.Time {
	if a.DecidedAt != nil {
		return *a.DecidedAt
	}
	return a.RequestedAt
}

// callNumber is N of the runner's call id c<N> (-1 for another shape).
func callNumber(id string) int {
	n, err := strconv.Atoi(strings.TrimPrefix(id, "c"))
	if err != nil || !strings.HasPrefix(id, "c") {
		return -1
	}
	return n
}

// before orders a job's approvals by call: the runner runs a job's calls
// one at a time in call order (c<N>), and an approval's times say when it
// was decided or settled (a reconcile settles late), not when it ran. Time
// is only the tie-break.
func before(a, b store.Approval) bool {
	if na, nb := callNumber(a.CallID), callNumber(b.CallID); na != nb && na >= 0 && nb >= 0 {
		return na < nb
	}
	ta, tb := when(a), when(b)
	if !ta.Equal(tb) {
		return ta.Before(tb)
	}
	return a.ID < b.ID
}

// candidate is one change of the original that an undo may reverse.
type candidate struct {
	a         store.Approval
	rec       store.OutcomeItem
	ref       string
	uncertain bool
	content   *string // the content the call wrote (write_new, overwrite)
}

// inverse is the undo op of a record op ("" for none).
func inverse(op string) string {
	switch op {
	case tools.OpWriteNew, tools.OpCopy, tools.OpCreateFolder, "mkdir":
		return "trash"
	case tools.OpMove:
		return "move"
	case tools.OpOverwrite:
		return "restore_version"
	case tools.OpDelete, "trash":
		return "restore"
	}
	return ""
}

// safe reports an inverse that may be planned for an uncertain outcome.
func safe(inv string) bool { return inv == "move" || inv == "restore" }

// changes returns the original's changes newest first, and the changes it
// cannot even consider (made before undo existed, still executing, or with
// an unreadable outcome), with their fixed reasons.
func (s Source) changes() ([]candidate, []tools.CannotUndo) {
	var out []candidate
	var cannot []tools.CannotUndo
	for i := len(s.Approvals) - 1; i >= 0; i-- {
		a := s.Approvals[i]
		if a.State == store.ApprovalExecuting {
			cannot = append(cannot, legacy(a, tools.CannotUncertain))
			continue
		}
		o, err := store.DecodeOutcome(a.Result)
		if err != nil || len(a.Result) == 0 {
			if a.State != store.ApprovalFailed {
				cannot = append(cannot, legacy(a, tools.CannotUncertain))
			}
			continue
		}
		if o.Result == nil || len(o.Result.Items) == 0 {
			// no records: made before undo existed (a failed call changed nothing)
			if a.State != store.ApprovalFailed && o.Outcome != "failed" && o.Outcome != "expired" {
				reason := tools.CannotLegacy
				if !o.Certain() || a.State == store.ApprovalUnknown {
					reason = tools.CannotUncertain
				}
				cannot = append(cannot, legacy(a, reason))
			}
			continue
		}
		uncertain := a.State == store.ApprovalUnknown || !o.Certain()
		content := writtenContent(a)
		for k := len(o.Result.Items) - 1; k >= 0; k-- {
			rec := o.Result.Items[k]
			if rec.Status != tools.ItemDone && rec.Status != tools.ItemUnknown {
				continue // skipped or failed: nothing happened
			}
			out = append(out, candidate{a: a, rec: rec, ref: a.ID + "/" + rec.ID, content: content,
				uncertain: uncertain || rec.Status == tools.ItemUnknown || rec.Observed})
		}
	}
	return out, cannot
}

// legacy is the entry of an approval without records.
func legacy(a store.Approval, reason string) tools.CannotUndo {
	var p struct{ Path, From, To string }
	_ = json.Unmarshal(a.ExecArgs(), &p)
	return tools.CannotUndo{ID: a.ID, Op: strings.TrimPrefix(a.Tool, "files."), Path: p.Path, From: p.From, To: p.To, Reason: reason}
}

// writtenContent is the content a write_new or overwrite call wrote.
func writtenContent(a store.Approval) *string {
	if a.Tool != "files.write_new" && a.Tool != "files.overwrite" {
		return nil
	}
	var p struct {
		Content *string `json:"content"`
	}
	if json.Unmarshal(a.ExecArgs(), &p) != nil {
		return nil
	}
	return p.Content
}

// Candidates counts the changes an undo could still reverse, from the
// database alone: records of a change with an inverse (only a safe one for
// an uncertain outcome) that no earlier undo reversed. Zero means nothing
// is left to undo.
func (s Source) Candidates() int {
	cs, _ := s.changes()
	var fwd []candidate
	for _, c := range cs {
		if inverse(c.rec.Op) != "" && !s.Undone[c.ref] {
			fwd = append([]candidate{c}, fwd...)
		}
	}
	n := 0
	for _, ch := range chains(fwd) {
		if ch.created && (ch.deleted || ch.pCur == "") {
			continue // created and removed again: nothing to undo
		}
		for _, c := range ch.all {
			if !c.uncertain || safe(inverse(c.rec.Op)) {
				n++
			}
		}
	}
	return n
}

// Legacy counts the original's changes made before undo existed (executed
// without item records).
func (s Source) Legacy() int {
	_, cannot := s.changes()
	n := 0
	for _, c := range cannot {
		if c.Reason == tools.CannotLegacy {
			n++
		}
	}
	return n
}

// Plan is a computed undo: the files.undo arguments (nil when no item is
// left) and the changes it leaves out.
type Plan struct {
	Args  json.RawMessage
	Items int
	// Cannot lists the changes left out with their fixed reasons (at most
	// tools.MaxCannotUndo; CannotTotal counts them all).
	Cannot      []tools.CannotUndo
	CannotTotal int
	// Unchecked: no item could be planned, and every change left out that
	// had an inverse could not be checked (an outage)
	Unchecked bool
}

// item is one files.undo argument item.
type item struct {
	ID      string   `json:"id"`
	Ref     string   `json:"ref"`
	Also    []string `json:"also,omitempty"`
	Op      string   `json:"op"`
	Path    string   `json:"path,omitempty"`
	From    string   `json:"from,omitempty"`
	To      string   `json:"to,omitempty"`
	ETag    string   `json:"etag,omitempty"`
	IfEmpty bool     `json:"if_empty,omitempty"`
	Key     string   `json:"key,omitempty"`
	FileID  string   `json:"file_id,omitempty"`
	Version string   `json:"version,omitempty"`
	// refs: every change the item reverses (not encoded: Ref and Also)
	refs []candidate
	// folder: the item moves a folder (its paths below re-root later items)
	folder bool
}

// paths are the paths an item reads or changes.
func (it item) paths() []string {
	var out []string
	for _, p := range []string{it.Path, it.From, it.To} {
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

// planner holds the per-plan caches.
type planner struct {
	env    tools.Env
	stats  map[string]stat
	trash  []ocisclient.TrashItem
	listed bool
}

type stat struct {
	e  ocisclient.Entry
	ok bool
}

// errCheck is a check without a definite answer (an outage): the change is
// listed as "could not be checked". A 401 is returned as is.
var errCheck = errors.New("undo: a check failed")

func (p *planner) stat(ctx context.Context, path string) (ocisclient.Entry, bool, error) {
	if s, hit := p.stats[path]; hit {
		return s.e, s.ok, nil
	}
	e, err := p.env.Files.Stat(ctx, p.env.Creds, p.env.DriveID, path)
	switch {
	case err == nil:
	case errors.Is(err, ocisclient.ErrNotFound):
		p.stats[path] = stat{}
		return ocisclient.Entry{}, false, nil
	case errors.Is(err, ocisclient.ErrUnauthorized), ctx.Err() != nil:
		return ocisclient.Entry{}, false, err
	default:
		return ocisclient.Entry{}, false, errCheck
	}
	p.stats[path] = stat{e: e, ok: true}
	return e, true, nil
}

// trashItems lists the trash once per plan.
func (p *planner) trashItems(ctx context.Context) ([]ocisclient.TrashItem, error) {
	if p.listed {
		return p.trash, nil
	}
	list, err := p.env.Files.ListTrash(ctx, p.env.Creds, p.env.DriveID)
	if err != nil {
		if errors.Is(err, ocisclient.ErrUnauthorized) || ctx.Err() != nil {
			return nil, err
		}
		return nil, errCheck
	}
	p.trash, p.listed = list, true
	return list, nil
}

// sameContent reports whether the file at path holds content (an upload's
// ETag may move once more when oCIS postprocesses it).
func (p *planner) sameContent(ctx context.Context, path string, content *string) (bool, error) {
	if content == nil {
		return false, nil
	}
	data, _, err := p.env.Files.Get(ctx, p.env.Creds, p.env.DriveID, path, int64(len(*content))+1)
	switch {
	case err == nil:
		return string(data) == *content, nil
	case errors.Is(err, ocisclient.ErrUnauthorized), ctx.Err() != nil:
		return false, err
	case errors.Is(err, ocisclient.ErrTooLarge), errors.Is(err, ocisclient.ErrNotFound):
		return false, nil
	}
	return false, errCheck
}

// unchanged reports whether e at path is what the job left: a file with
// the recorded ETag or the content the job wrote last; a folder with the
// recorded ETag, unless the job itself changed something below it later
// (then its ETag cannot tell, and only its identity is checked).
func (p *planner) unchanged(ctx context.Context, e ocisclient.Entry, path, etag string, content *string, dirtyBelow bool) (bool, error) {
	if e.Dir {
		return dirtyBelow || (etag != "" && e.ETag == etag), nil
	}
	if etag != "" && e.ETag == etag {
		return true, nil
	}
	return p.sameContent(ctx, path, content)
}

// --- chains ---

// chain is every change the job made to one item, oldest first: a file or
// folder it created (write_new, create_folder, mkdir, a copy's destination)
// or one that existed before (moved, overwritten, deleted). Its changes
// are undone together by the net inverse, bound to the item's current
// state, so a later change of the same item never makes the inverse of an
// earlier one look "changed since".
//
// Paths are kept in the frame of the chain's newest change: the undo runs
// newest change first, so when it reaches this chain every newer change
// (of other items: a parent folder moved or deleted later) is undone
// already and the item is where it was right after its newest change.
type chain struct {
	created bool // the job created it
	mkdir   bool // a folder created by create_folder or mkdir (trashed only when empty)
	// origin and cur are tracked as later changes move a parent folder;
	// pOrigin and pCur are their values at the chain's newest change
	origin, cur   string
	pOrigin, pCur string
	deleted       bool
	del           candidate // the delete, if deleted
	position      []candidate
	content       []candidate // overwrites of an item that existed
	all           []candidate
	newest        int // index of the newest change in job order
	lastETag      string
	lastContent   *string
	fileID        string
	// dirtyBelow: the job changed something below the item after the
	// item's newest change (a folder's ETag then moved)
	dirtyBelow bool
	uncertain  bool // any change uncertain
	posUnsure  bool
	contUnsure bool
}

func below(p, dir string) bool {
	return dir == "/" && p != "/" || strings.HasPrefix(p, dir+"/")
}

func reroot(p, from, to string) string {
	if p == from {
		return to
	}
	if below(p, from) {
		return to + strings.TrimPrefix(p, from)
	}
	return p
}

// target is the path a change leaves its item at ("" for a delete).
func target(r store.OutcomeItem) string {
	switch r.Op {
	case tools.OpMove, tools.OpCopy:
		return r.To
	case tools.OpDelete, "trash":
		return ""
	}
	return r.Path
}

// chains links the changes (oldest first) to the items they changed.
func chains(cs []candidate) []*chain {
	var out []*chain
	at := map[string]*chain{}
	live := func() []*chain {
		var l []*chain
		for _, c := range out {
			if c.cur != "" {
				l = append(l, c)
			}
		}
		return l
	}
	for i, cand := range cs {
		r := cand.rec
		var c *chain
		switch r.Op {
		case tools.OpWriteNew, tools.OpCreateFolder, "mkdir", tools.OpCopy:
			c = &chain{created: true, mkdir: r.Op == tools.OpCreateFolder || r.Op == "mkdir", cur: target(r)}
			out = append(out, c)
		case tools.OpMove:
			if c = at[r.From]; c == nil {
				c = &chain{origin: r.From, cur: r.From}
				out = append(out, c)
			}
			delete(at, r.From)
			// a moved folder takes everything below it along
			for _, o := range live() {
				if o != c {
					o.cur, o.origin = reroot(o.cur, r.From, r.To), reroot(o.origin, r.From, r.To)
				}
			}
			for p, o := range at {
				if below(p, r.From) {
					delete(at, p)
					at[o.cur] = o
				}
			}
			c.cur = r.To
			c.position = append(c.position, cand)
			c.posUnsure = c.posUnsure || cand.uncertain
		case tools.OpOverwrite:
			if c = at[r.Path]; c == nil {
				c = &chain{origin: r.Path, cur: r.Path}
				out = append(out, c)
			}
			if !c.created {
				c.content = append(c.content, cand)
				c.contUnsure = c.contUnsure || cand.uncertain
			}
		case tools.OpDelete, "trash":
			if c = at[r.Path]; c == nil {
				c = &chain{origin: r.Path, cur: r.Path}
				out = append(out, c)
			}
			delete(at, r.Path)
			// what was below it went to the trash with it
			for p, o := range at {
				if below(p, r.Path) {
					delete(at, p)
					o.cur = ""
				}
			}
			c.deleted, c.del, c.cur = true, cand, ""
			c.position = append(c.position, cand)
			c.posUnsure = c.posUnsure || cand.uncertain
		default:
			continue
		}
		if c.cur != "" {
			at[c.cur] = c
		}
		// the job changed something below every other live item above it
		for _, p := range []string{r.Path, r.From, r.To} {
			if p == "" {
				continue
			}
			for _, o := range live() {
				if o != c && below(p, o.cur) {
					o.dirtyBelow = true
				}
			}
		}
		c.all = append(c.all, cand)
		c.newest, c.pOrigin, c.pCur, c.dirtyBelow = i, c.origin, c.cur, false
		c.uncertain = c.uncertain || cand.uncertain
		if r.FileID != "" {
			c.fileID = r.FileID
		}
		switch {
		case r.ETagAfter != "":
			c.lastETag = r.ETagAfter
		case r.Op == tools.OpMove && r.ETagBefore != "":
			c.lastETag = r.ETagBefore // MOVE keeps the item's ETag
		case r.Op != tools.OpMove:
			c.lastETag = ""
		}
		switch r.Op {
		case tools.OpWriteNew, tools.OpOverwrite:
			c.lastContent = cand.content
		case tools.OpCopy, tools.OpCreateFolder, "mkdir":
			c.lastContent = nil
		}
	}
	return out
}

// --- the plan ---

// planState is the plan being built on the planner's caches.
type planState struct {
	*planner
	items  []item
	bytes  int // the encoded size of items so far
	cannot []tools.CannotUndo
	total  int
	// checked counts changes whose state could be checked (or needed no
	// check); unchecked those that failed for an outage
	checked, unchecked int
}

func (ps *planState) skip(cs []candidate, reason string) {
	for i := len(cs) - 1; i >= 0; i-- { // newest first, like the plan
		c := cs[i]
		ps.total++
		if reason == tools.CannotUnchecked {
			ps.unchecked++
		}
		if len(ps.cannot) < tools.MaxCannotUndo {
			ps.cannot = append(ps.cannot, tools.CannotUndo{ID: c.ref, Op: c.rec.Op, Path: c.rec.Path, From: c.rec.From, To: c.rec.To, Reason: reason})
		}
	}
}

// itemOverhead is the encoded size of an item beyond its fields.
const itemOverhead = 120

func size(it item) int {
	n := itemOverhead + len(it.Ref) + len(it.Path) + len(it.From) + len(it.To) + len(it.ETag) + len(it.Key) + len(it.FileID) + len(it.Version)
	for _, a := range it.Also {
		n += len(a) + 3
	}
	return n * 2 // JSON escaping of the worst characters (and the canonical form) stays within it
}

// add appends the items of one chain, or lists their changes as too many
// when they do not fit (by count or by encoded size).
func (ps *planState) add(its ...item) {
	for _, it := range its {
		if len(ps.items) >= MaxItems || ps.bytes+size(it) > tools.MaxUndoArgsBytes-1024 {
			ps.skip(it.refs, tools.CannotTooMany)
			continue
		}
		it.Ref = it.refs[len(it.refs)-1].ref
		it.Also = nil
		for _, c := range it.refs[:len(it.refs)-1] {
			it.Also = append(it.Also, c.ref)
		}
		ps.bytes += size(it)
		ps.checked += len(it.refs)
		if it.folder && it.Op == "move" {
			ps.hoist(it)
			continue
		}
		ps.items = append(ps.items, it)
	}
}

// hoist puts a folder's move back before the items already planned below
// it (the job changed them after moving the folder): they then run at
// their paths in the folder's old place, and the folder's bound state is
// the one before any of them. If an item already planned touches the
// folder itself, its old place or a folder above either, the move stays
// last.
func (ps *planState) hoist(m item) {
	k := -1
	for i, it := range ps.items {
		for _, p := range it.paths() {
			if p == m.From || p == m.To || below(m.From, p) || below(m.To, p) || below(p, m.To) {
				ps.items = append(ps.items, m)
				return
			}
			if k < 0 && below(p, m.From) {
				k = i
			}
		}
	}
	if k < 0 {
		ps.items = append(ps.items, m)
		return
	}
	for i := k; i < len(ps.items); i++ {
		it := &ps.items[i]
		it.Path, it.From, it.To = reroot(it.Path, m.From, m.To), reroot(it.From, m.From, m.To), reroot(it.To, m.From, m.To)
	}
	ps.items = append(ps.items[:k], append([]item{m}, ps.items[k:]...)...)
}

// covered reports whether an item already planned changes p itself or a
// folder above it: the state found now is not the one the item will meet,
// so the chain is planned without a check, bound to the recorded state.
func (ps *planState) covered(paths ...string) bool {
	for _, it := range ps.items {
		for _, a := range it.paths() {
			for _, p := range paths {
				if p != "" && (a == p || below(p, a)) {
					return true
				}
			}
		}
	}
	return false
}

// Make computes the plan: the net inverse of each item's chain of changes,
// newest chain first, checked against the current state of the files (with
// the env's credentials; a 401 is returned, any other failed check lists
// the changes as "could not be checked"), within MaxItems items and
// tools.MaxUndoArgsBytes. A chain whose paths an item already planned
// changes is planned without a check (the state it finds then is the
// undo's own); the executor checks every item again when it runs.
func Make(ctx context.Context, env tools.Env, s Source) (Plan, error) {
	cs, cannot := s.changes()
	ps := &planState{planner: &planner{env: env, stats: map[string]stat{}}, cannot: cannot, total: len(cannot)}
	if s.Unread > 0 {
		ps.total += s.Unread
		if len(ps.cannot) < tools.MaxCannotUndo {
			ps.cannot = append(ps.cannot, tools.CannotUndo{Op: "more", Reason: tools.CannotTooMany})
		}
	}
	// oldest first for the chains
	var fwd []candidate
	for _, c := range cs { // newest first
		switch {
		case s.Undone[c.ref]:
			ps.skip([]candidate{c}, tools.CannotUndone)
		case inverse(c.rec.Op) == "":
			ps.skip([]candidate{c}, tools.CannotUnsupported)
		default:
			fwd = append([]candidate{c}, fwd...)
		}
	}
	list := chains(fwd)
	sort.SliceStable(list, func(i, k int) bool { return list[i].newest > list[k].newest })
	for _, c := range list {
		if err := ps.plan(ctx, c); err != nil {
			return Plan{}, err
		}
	}
	ps.items = foldersLast(ps.items)
	out := Plan{Items: len(ps.items), Cannot: ps.cannot, CannotTotal: ps.total}
	if out.Cannot == nil {
		out.Cannot = []tools.CannotUndo{}
	}
	if len(ps.items) == 0 {
		out.Unchecked = ps.unchecked > 0 && ps.checked == 0
		return out, nil
	}
	for i := range ps.items {
		ps.items[i].ID = "u" + strconv.Itoa(i+1)
	}
	b, err := json.Marshal(struct {
		Job   string `json:"job"`
		Items []item `json:"items"`
	}{s.Job.ID, ps.items})
	if err != nil {
		return Plan{}, err
	}
	if out.Args, err = tools.Canonicalize(b); err != nil {
		return Plan{}, err
	}
	if len(out.Args) > tools.MaxUndoArgsBytes {
		return Plan{}, errors.New("undo: the plan outgrew its size bound") // size() is an upper bound
	}
	return out, nil
}

// foldersLast moves every trash of a created folder after the items that
// move something out of it (or otherwise touch a path below it), keeping
// the order otherwise.
func foldersLast(items []item) []item {
	for pass := 0; pass < len(items); pass++ {
		moved := false
		for i := 0; i < len(items); i++ {
			if !items[i].IfEmpty {
				continue
			}
			last := -1
			for k := i + 1; k < len(items); k++ {
				for _, p := range items[k].paths() {
					if strings.HasPrefix(p, items[i].Path+"/") {
						last = k
					}
				}
			}
			if last > i {
				f := items[i]
				copy(items[i:last], items[i+1:last+1])
				items[last] = f
				moved = true
			}
		}
		if !moved {
			break
		}
	}
	return items
}

// fail sorts a check error: a 401 or the end of ctx stops the plan, any
// other failed check lists the changes as "could not be checked".
func (ps *planState) fail(err error, cs []candidate) error {
	if errors.Is(err, errCheck) {
		ps.skip(cs, tools.CannotUnchecked)
		return nil
	}
	return err
}

// plan plans one chain: its items, or its changes with the reason they are
// left out.
func (ps *planState) plan(ctx context.Context, c *chain) error {
	if c.created {
		return ps.planCreated(ctx, c)
	}
	if c.deleted {
		return ps.planDeleted(ctx, c)
	}
	return ps.planPresent(ctx, c)
}

// planCreated: what the job created goes to the trash (a folder only while
// empty), bound to its current state; nothing if the job removed it again.
func (ps *planState) planCreated(ctx context.Context, c *chain) error {
	switch {
	case c.deleted || c.pCur == "":
		ps.skip(c.all, tools.CannotRemovedAgain)
		return nil
	case c.uncertain:
		ps.skip(c.all, tools.CannotUncertain)
		return nil
	}
	it := item{Op: "trash", Path: c.pCur, refs: c.all}
	if ps.covered(c.pCur) {
		switch {
		case c.mkdir:
			it.IfEmpty = true
		case c.lastETag == "":
			ps.skip(c.all, tools.CannotUnchecked)
			return nil
		default:
			it.ETag = c.lastETag
		}
		ps.add(it)
		return nil
	}
	e, ok, err := ps.stat(ctx, c.pCur)
	switch {
	case err != nil:
		return ps.fail(err, c.all)
	case !ok:
		ps.skip(c.all, tools.CannotGone)
		return nil
	case c.mkdir && !e.Dir:
		ps.skip(c.all, tools.CannotChanged)
		return nil
	case c.mkdir:
		it.IfEmpty = true
		ps.add(it)
		return nil
	case e.Dir:
		// a copied folder: kept once anything below it changed (its ETag
		// moved); a folder the job itself changed below cannot be told
		if c.dirtyBelow || c.lastETag == "" || e.ETag != c.lastETag {
			ps.skip(c.all, tools.CannotFolderChanged)
			return nil
		}
	default:
		same, err := ps.unchanged(ctx, e, c.pCur, c.lastETag, c.lastContent, false)
		if err != nil {
			return ps.fail(err, c.all)
		}
		if !same {
			ps.skip(c.all, tools.CannotChanged)
			return nil
		}
	}
	if e.ETag == "" {
		ps.skip(c.all, tools.CannotUnchecked)
		return nil
	}
	it.ETag = e.ETag
	ps.add(it)
	return nil
}

// version finds the key of the version from before the chain's first
// overwrite: recorded by the overwrite, else looked up by its ETag.
func (ps *planState) version(ctx context.Context, c *chain, fileID string) (string, string, error) {
	first := c.content[0].rec
	if first.Version != "" {
		return first.Version, "", nil
	}
	if fileID == "" || first.ETagBefore == "" {
		return "", tools.CannotNoVersion, nil
	}
	vs, err := ps.env.Files.ListVersions(ctx, ps.env.Creds, ps.env.DriveID, fileID)
	switch {
	case errors.Is(err, ocisclient.ErrUnauthorized), err != nil && ctx.Err() != nil:
		return "", "", err
	case errors.Is(err, ocisclient.ErrNotFound):
		return "", tools.CannotNoVersion, nil
	case err != nil:
		return "", "", errCheck
	}
	for _, v := range vs {
		if v.ETag == first.ETagBefore {
			return v.Key, "", nil
		}
	}
	return "", tools.CannotNoVersion, nil
}

// planDeleted: an item that existed and that the job deleted (after
// moving or overwriting it, maybe) is restored from the trash straight to
// its old path, then its earlier version (a trash restore keeps the
// item's ETag, so the version restore is bound to the ETag it was
// deleted with).
func (ps *planState) planDeleted(ctx context.Context, c *chain) error {
	all := c.all
	list, err := ps.trashItems(ctx)
	if err != nil {
		return ps.fail(err, all)
	}
	r := c.del.rec
	key := r.TrashKey
	if key == "" {
		key = findTrash(list, r.Path, since(c.del.a))
	}
	found := false
	for _, t := range list {
		found = found || (key != "" && t.Key == key)
	}
	if !found {
		ps.skip(all, tools.CannotNotInTrash)
		return nil
	}
	if !ps.covered(c.pOrigin) {
		if _, taken, err := ps.stat(ctx, c.pOrigin); err != nil {
			return ps.fail(err, all)
		} else if taken {
			ps.skip(all, tools.CannotTaken)
			return nil
		}
	}
	restore := item{Op: "restore", Key: key, Path: c.pOrigin, refs: c.position}
	if len(c.content) == 0 {
		ps.add(restore)
		return nil
	}
	if c.contUnsure {
		ps.add(restore)
		ps.skip(c.content, tools.CannotUncertain)
		return nil
	}
	fileID := c.fileID
	if fileID == "" || r.ETagBefore == "" {
		ps.add(restore)
		ps.skip(c.content, tools.CannotUnchecked)
		return nil
	}
	key, reason, err := ps.version(ctx, c, fileID)
	if err != nil {
		if errors.Is(err, errCheck) {
			ps.add(restore)
		}
		return ps.fail(err, c.content)
	}
	if reason != "" {
		ps.add(restore)
		ps.skip(c.content, reason)
		return nil
	}
	ps.add(restore, item{Op: "restore_version", Path: c.pOrigin, FileID: fileID, Version: key, ETag: r.ETagBefore, refs: c.content})
	return nil
}

// planPresent: an item that existed and is still there is moved back to
// its old path (if the job moved it) and gets its earlier version back (if
// the job overwrote it), both bound to its current ETag (a MOVE keeps it).
func (ps *planState) planPresent(ctx context.Context, c *chain) error {
	all := c.all
	bind, fileID, dir := c.lastETag, c.fileID, false
	unchecked := ps.covered(c.pCur, c.pOrigin)
	if unchecked {
		if bind == "" {
			ps.skip(all, tools.CannotUnchecked)
			return nil
		}
	} else {
		e, ok, err := ps.stat(ctx, c.pCur)
		switch {
		case err != nil:
			return ps.fail(err, all)
		case !ok:
			ps.skip(all, tools.CannotGone)
			return nil
		case fileID != "" && e.ID != "" && e.ID != fileID:
			ps.skip(all, tools.CannotChanged)
			return nil
		}
		same, err := ps.unchanged(ctx, e, c.pCur, c.lastETag, c.lastContent, c.dirtyBelow)
		if err != nil {
			return ps.fail(err, all)
		}
		switch {
		case !same && e.Dir:
			ps.skip(all, tools.CannotFolderChanged)
			return nil
		case !same:
			ps.skip(all, tools.CannotChanged)
			return nil
		case e.ETag == "":
			ps.skip(all, tools.CannotUnchecked)
			return nil
		}
		bind, dir = e.ETag, e.Dir
		if e.ID != "" {
			fileID = e.ID
		}
	}
	var its []item
	at := c.pCur
	if c.pOrigin != c.pCur && len(c.position) > 0 {
		taken := false
		if !unchecked {
			_, t, err := ps.stat(ctx, c.pOrigin)
			if err != nil {
				return ps.fail(err, all)
			}
			taken = t
		}
		if taken {
			ps.skip(c.position, tools.CannotTaken)
		} else {
			its = append(its, item{Op: "move", From: c.pCur, To: c.pOrigin, ETag: bind, refs: c.position, folder: dir})
			at = c.pOrigin
		}
	}
	if len(c.content) > 0 {
		switch {
		case c.contUnsure:
			ps.skip(c.content, tools.CannotUncertain)
		case fileID == "":
			ps.skip(c.content, tools.CannotUnchecked)
		default:
			key, reason, err := ps.version(ctx, c, fileID)
			switch {
			case err != nil && !errors.Is(err, errCheck):
				return err
			case err != nil:
				ps.skip(c.content, tools.CannotUnchecked)
			case reason != "":
				ps.skip(c.content, reason)
			default:
				its = append(its, item{Op: "restore_version", Path: at, FileID: fileID, Version: key, ETag: bind, refs: c.content})
			}
		}
	}
	ps.add(its...)
	return nil
}

// findTrash finds the trash key of an item deleted from p without a
// recorded key (a reconcile that only found it gone): the newest entry with
// that original path deleted at or after since, the approval's decision (a
// minute of clock skew allowed; never its settling, which a reconcile puts
// minutes later), if there is exactly one such newest entry.
func findTrash(list []ocisclient.TrashItem, p string, since time.Time) string {
	key := ""
	var at time.Time
	tie := false
	for _, t := range list {
		if t.OriginalPath != p || t.DeletedAt.Before(since.Add(-time.Minute)) {
			continue
		}
		switch {
		case key == "" || t.DeletedAt.After(at):
			key, at, tie = t.Key, t.DeletedAt, false
		case t.DeletedAt.Equal(at):
			tie = true
		}
	}
	if tie {
		return "" // two candidates: nobody can tell which
	}
	return key
}
