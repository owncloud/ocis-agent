package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/owncloud/ocis-agent/backend/internal/memory"
	"github.com/owncloud/ocis-agent/backend/internal/ocisclient"
)

// files.reorganize: a whole folder reorganization (new folders, moves, items
// to the trash) as ONE call, so one approval, one preview and one action.
//
// The pure rules below hold in Prepare, Execute and Subset alike. Together
// they guarantee that no item changes the ETag of a later item's source (a
// folder's ETag moves with any change below it, a moved item keeps its own),
// so every source can be bound to the ETag it had when it was approved:
//   - every path is strictly inside base, passes cleanPath and is writable;
//   - every path occurs once (as a source or a target of one item);
//   - no strict ancestor of a source (move "from", trash "path") is the path
//     of any item, and no strict ancestor of a target (move "to", mkdir
//     "path") is, except that a target's direct parent may be the path of an
//     EARLIER mkdir (whose own path is checked the same way).

const (
	maxReorgItems     = 500
	maxReorgArgsBytes = 512 << 10
	reorgOpMkdir      = "mkdir"
	reorgOpMove       = "move"
	reorgOpTrash      = "trash"
)

var reorgIDRE = regexp.MustCompile(`^[A-Za-z0-9_-]{1,16}$`)

// Item statuses of an ItemRecord.
const (
	ItemDone    = "done"
	ItemSkipped = "skipped"
	ItemFailed  = "failed"
	ItemUnknown = "unknown"
)

// Fixed reasons of item records (never file data).
const (
	reasonItemChanged       = "the source changed since the approval"
	reasonItemGone          = "the source no longer exists"
	reasonItemAlready       = "it was already done"
	reasonItemTrashGone     = "it was already gone"
	reasonItemNoFolder      = "its new folder was not created"
	reasonItemDestExists    = "something already exists at the destination"
	reasonItemNoParent      = "the destination folder does not exist"
	reasonItemForbidden     = "access was not allowed"
	reasonItemUncertain     = "the outcome of this item is unknown; please verify it"
	reasonItemNotRun        = "not run: an earlier item failed with an unknown outcome"
	reasonItemNotRunYet     = "it had not run when this was checked"
	reasonItemMkdirTaken    = "something that is not a folder exists at the path"
	reasonItemUnknownMove   = "neither the expected source nor the expected destination was found"
	reasonItemNotDir        = "a folder on the way is not a folder"
	reasonItemRefused       = "the request was refused"
	reasonItemFolderExists  = "the folder already exists and was not created by this call"
	reasonItemAtDestination = "the item is already at its destination; this call did not move it"
	reasonItemNotChecked    = "it could not be checked in time"
	reasonItemPathChanged   = "the path changed while it was checked"
	reasonItemRetryStopped  = "not run by the retry, but an earlier attempt may have done it; please verify it"
	reasonItemStopped       = "not run: the job was stopped before this item"
	reasonItemUncheckable   = "not run: its source could not be checked"
	reasonItemAfterCheck    = "not run: an earlier item could not be checked"
	reasonItemContradicted  = "this call did it, but a later check did not find it so; please verify it"
	reasonItemMoveAmbiguous = "a different item is at the source, and the destination does not hold the approved item; please verify it"
	reasonItemTrashReplaced = "a different item is at its path; an earlier attempt may have trashed it before; please verify it"
	reasonItemJobEnded      = "not run: the job ended before this item"
)

// ItemRecord is the outcome of one item of a call with items (stored in
// the call's Result; one per item, skipped and not-run items included). Paths are the approved arguments; ETags come from
// oCIS. TrashKey is the key of a deleted item in the trash (its node id,
// known from a stat before the DELETE: oCIS answers a DELETE without one).
type ItemRecord struct {
	ID         string `json:"id"`
	Op         string `json:"op"`
	Path       string `json:"path,omitempty"`
	From       string `json:"from,omitempty"`
	To         string `json:"to,omitempty"`
	ETagBefore string `json:"etag_before,omitempty"`
	ETagAfter  string `json:"etag_after,omitempty"`
	TrashKey   string `json:"trash_key,omitempty"`
	// FileID is the oCIS file id of the item (overwrite, delete, trash),
	// Version the key of the version an overwrite superseded, and Ref the
	// original item an undo item reverses ("<approval id>/<item id>").
	FileID  string `json:"file_id,omitempty"`
	Version string `json:"version,omitempty"`
	Ref     string `json:"ref,omitempty"`
	// Also are the other original items an undo item reverses with it.
	Also   []string `json:"also,omitempty"`
	Status string   `json:"status"`
	Reason string   `json:"reason,omitempty"`
	// Observed marks a done item whose target state was FOUND, not produced
	// by a request of this attempt (a resume or a reconcile): it may be an
	// earlier attempt's work or the user's, so undo must not reverse it
	// without checking.
	Observed bool `json:"observed,omitempty"`
}

const schemaReorganize = `{"type":"object","properties":{` +
	`"base":{"type":"string","description":"Absolute path of the existing folder to reorganize; every item path must be inside it"},` +
	`"items":{"type":"array","minItems":1,"maxItems":500,"description":"The changes in the order they run","items":{"type":"object","properties":{` +
	`"id":{"type":"string","description":"Short unique id of the item (letters, digits, - and _, at most 16)"},` +
	`"op":{"type":"string","enum":["mkdir","move","trash"]},` +
	`"path":{"type":"string","description":"mkdir: the new folder; trash: the item to move to the trash"},` +
	`"from":{"type":"string","description":"move: the existing item"},` +
	`"to":{"type":"string","description":"move: the new path; it must not exist"}},` +
	`"required":["id","op"],"additionalProperties":false}}},` +
	`"required":["base","items"],"additionalProperties":false}`

// rawReorgItem uses pointers to tell an absent field from an empty one: a
// field that does not belong to the op must be absent.
type rawReorgItem struct {
	ID   string  `json:"id"`
	Op   string  `json:"op"`
	Path *string `json:"path"`
	From *string `json:"from"`
	To   *string `json:"to"`
}

type rawReorgArgs struct {
	Base  string         `json:"base"`
	Items []rawReorgItem `json:"items"`
}

type reorgItem struct {
	ID, Op         string
	Path, From, To string // cleaned
	dep            int    // index of the mkdir (undo: the restore) that creates the target's parent, or -1
	source, target string
	// undo items (files.undo): the reversed item, the trash key, file id
	// and version of a restore, and a trash that runs only on an empty
	// folder
	Ref, Key, FileID, Version string
	IfEmpty                   bool
	// Also: the other changes of the original this undo item reverses (a
	// chain of changes to one item collapsed into one inverse)
	Also []string
}

type reorgPlan struct {
	Base  string
	Items []reorgItem
	// verb starts the result summary ("reorganized", "undone")
	verb string
}

// below reports whether p is strictly below base.
func below(base, p string) bool {
	if base == "/" {
		return p != "/"
	}
	return strings.HasPrefix(p, base+"/")
}

func field(p *string, want bool, op, name string) (string, error) {
	switch {
	case want && p == nil:
		return "", invalid("a %s item needs %q", op, name)
	case !want && p != nil:
		return "", invalid("a %s item must not have %q", op, name)
	case !want:
		return "", nil
	}
	return cleanPath(*p)
}

// parseReorg decodes and checks the arguments against the pure rules.
func parseReorg(raw json.RawMessage) (reorgPlan, error) {
	if len(raw) > maxReorgArgsBytes {
		return reorgPlan{}, invalid("the arguments are larger than %d bytes", maxReorgArgsBytes)
	}
	a, err := parse[rawReorgArgs](raw)
	if err != nil {
		return reorgPlan{}, err
	}
	base, err := cleanPath(a.Base)
	if err != nil {
		return reorgPlan{}, err
	}
	if memory.IsReserved(base) {
		return reorgPlan{}, refuse("paths under /.ocis-agent/ are reserved for the agent's memory; use the memory tools")
	}
	if len(a.Items) == 0 || len(a.Items) > maxReorgItems {
		return reorgPlan{}, invalid("a reorganization needs 1 to %d items", maxReorgItems)
	}
	plan := reorgPlan{Base: base, Items: make([]reorgItem, 0, len(a.Items)), verb: verbReorganized}
	ids := map[string]bool{}
	owner := map[string]int{} // path -> index of the item that names it
	for i, ri := range a.Items {
		if !reorgIDRE.MatchString(ri.ID) {
			return reorgPlan{}, invalid("item ids must be 1 to 16 letters, digits, - or _")
		}
		if ids[ri.ID] {
			return reorgPlan{}, invalid("the item id %s appears twice", ri.ID)
		}
		ids[ri.ID] = true
		it := reorgItem{ID: ri.ID, Op: ri.Op, dep: -1}
		var errs [3]error
		switch ri.Op {
		case reorgOpMkdir, reorgOpTrash:
			it.Path, errs[0] = field(ri.Path, true, ri.Op, "path")
			_, errs[1] = field(ri.From, false, ri.Op, "from")
			_, errs[2] = field(ri.To, false, ri.Op, "to")
			if ri.Op == reorgOpMkdir {
				it.target = it.Path
			} else {
				it.source = it.Path
			}
		case reorgOpMove:
			_, errs[0] = field(ri.Path, false, ri.Op, "path")
			it.From, errs[1] = field(ri.From, true, ri.Op, "from")
			it.To, errs[2] = field(ri.To, true, ri.Op, "to")
			it.source, it.target = it.From, it.To
		default:
			return reorgPlan{}, invalid("item %s: op must be mkdir, move or trash", ri.ID)
		}
		for _, err := range errs {
			if err != nil {
				return reorgPlan{}, err
			}
		}
		for _, p := range []string{it.source, it.target} {
			if p == "" {
				continue
			}
			// the write rules first: the root and the reserved folder are
			// refused as such, whatever the base
			if err := writable(p); err != nil {
				return reorgPlan{}, err
			}
			if !below(base, p) {
				return reorgPlan{}, refuse("item %s: %s is not inside %s", ri.ID, p, base)
			}
			if _, dup := owner[p]; dup {
				return reorgPlan{}, refuse("item %s: %s is already used by another item", ri.ID, p)
			}
			owner[p] = i
		}
		plan.Items = append(plan.Items, it)
	}
	for i := range plan.Items {
		it := &plan.Items[i]
		if it.source != "" {
			for anc := path.Dir(it.source); below(base, anc); anc = path.Dir(anc) {
				if _, used := owner[anc]; used {
					return reorgPlan{}, refuse("item %s: its source is inside %s, which another item changes", it.ID, anc)
				}
			}
		}
		if it.target != "" {
			anc := path.Dir(it.target)
			if j, used := owner[anc]; used && plan.Items[j].Op == reorgOpMkdir {
				if j > i {
					return reorgPlan{}, refuse("item %s: the folder %s must be created by an earlier item", it.ID, anc)
				}
				it.dep = j
				continue
			}
			for ; below(base, anc); anc = path.Dir(anc) {
				if _, used := owner[anc]; used {
					return reorgPlan{}, refuse("item %s: its destination is inside %s, which another item changes", it.ID, anc)
				}
			}
		}
	}
	return plan, nil
}

// --- the tool ---

type reorganize struct{ base }

// NewReorganize returns files.reorganize.
func NewReorganize() Tool {
	return reorganize{base{
		name: "files.reorganize",
		desc: "Reorganize a folder of the personal space in one step: create folders, move items and move items to the trash, in order. " +
			"The user approves it as one proposal and may leave out items. Moves never overwrite.",
		schema: schemaReorganize, risk: RiskDestructive,
	}}
}

// MultiRequest: one call sends a request per item.
func (reorganize) MultiRequest() bool { return true }

// Risk is the highest risk of the items: destructive with a trash item (or
// arguments that do not parse), else write.
func (reorganize) Risk(raw json.RawMessage) Risk {
	var a struct {
		Items []struct {
			Op string `json:"op"`
		} `json:"items"`
	}
	if json.Unmarshal(raw, &a) != nil || len(a.Items) == 0 {
		return RiskDestructive
	}
	for _, it := range a.Items {
		if it.Op != reorgOpMkdir && it.Op != reorgOpMove {
			return RiskDestructive
		}
	}
	return RiskWrite
}

// ReorgPreview is the preview of files.reorganize. Items is the flat list in
// order (with what Prepare found: kind, size and ETag of sources). Before and
// After are the affected part of base as it is and as it would be: nodes
// sorted by path, the base first, every node's parent listed too, so a
// client can draw both trees without calling oCIS. Item and Op name the item
// that changes a node (before: the move or trash of a source; after: a
// mkdir or the move's destination); nodes without an item are unchanged
// folders on the way.
type ReorgPreview struct {
	Action string      `json:"action"`
	Paths  []string    `json:"paths"`
	Detail string      `json:"detail"`
	Base   string      `json:"base"`
	Counts ReorgCounts `json:"counts"`
	Items  []ReorgItem `json:"items"`
	Before []ReorgNode `json:"before"`
	After  []ReorgNode `json:"after"`
}

// ReorgCounts counts the items per op.
type ReorgCounts struct {
	Mkdir int `json:"mkdir"`
	Move  int `json:"move"`
	Trash int `json:"trash"`
}

// ReorgItem is one entry of the preview's flat list.
type ReorgItem struct {
	ID   string `json:"id"`
	Op   string `json:"op"`
	Path string `json:"path,omitempty"`
	From string `json:"from,omitempty"`
	To   string `json:"to,omitempty"`
	Kind string `json:"kind"` // file or folder
	Size int64  `json:"size,omitempty"`
	ETag string `json:"etag,omitempty"`
}

// ReorgNode is one node of a preview tree.
type ReorgNode struct {
	Path string `json:"path"`
	Kind string `json:"kind"` // file or folder
	Item string `json:"item,omitempty"`
	Op   string `json:"op,omitempty"`
}

func kindOf(e ocisclient.Entry) string {
	if e.Dir {
		return "folder"
	}
	return "file"
}

// Prepare bounds: the preview is stored and shown as one document, and the
// checks talk to oCIS on behalf of the model's proposal.
const maxPreviewBytes = 2 << 20

var (
	// maxPrepareRequests caps the stats of one Prepare (3 per item and the
	// base at most, so a valid call stays below it; a variable for tests).
	maxPrepareRequests = 1600
	// prepareTimeout bounds one Prepare (a variable for tests).
	prepareTimeout = 2 * time.Minute
)

var (
	errPrepareBudget   = refuse("checking the proposal needs too many requests to oCIS; propose fewer items")
	errPrepareTime     = refuse("checking the proposal took too long; propose fewer items")
	errPreviewTooLarge = refuse("the proposal is too large to preview (over 2 MiB with its folder trees); propose fewer items or shorter paths")
)

type statCache struct {
	env      Env
	cache    map[string]statResult
	requests int
}

type statResult struct {
	e  ocisclient.Entry
	ok bool
}

func (s *statCache) stat(ctx context.Context, p string) (ocisclient.Entry, bool, error) {
	if r, hit := s.cache[p]; hit {
		return r.e, r.ok, nil
	}
	if s.requests >= maxPrepareRequests {
		return ocisclient.Entry{}, false, errPrepareBudget
	}
	s.requests++
	e, ok, err := statMaybe(ctx, s.env, p)
	if err != nil {
		return e, ok, err
	}
	s.cache[p] = statResult{e, ok}
	return e, ok, nil
}

// treeBuilder collects the nodes of one preview tree and counts roughly
// how many bytes they will take.
type treeBuilder struct {
	base  string
	nodes map[string]ReorgNode
	bytes int
}

const nodeOverhead = 64 // the JSON around a node's path

func (b *treeBuilder) put(n ReorgNode) {
	if _, ok := b.nodes[n.Path]; !ok {
		b.bytes += len(n.Path) + nodeOverhead
	}
	b.nodes[n.Path] = n
}

func (b *treeBuilder) add(n ReorgNode) {
	b.put(n)
	for anc := path.Dir(n.Path); below(b.base, anc); anc = path.Dir(anc) {
		if _, ok := b.nodes[anc]; ok {
			break // its ancestors are there too
		}
		b.put(ReorgNode{Path: anc, Kind: "folder"})
	}
}

func (b *treeBuilder) list() []ReorgNode {
	out := make([]ReorgNode, 0, len(b.nodes)+1)
	out = append(out, ReorgNode{Path: b.base, Kind: "folder"})
	keys := make([]string, 0, len(b.nodes))
	for k := range b.nodes {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		out = append(out, b.nodes[k])
	}
	return out
}

func (t reorganize) Prepare(ctx context.Context, env Env, raw json.RawMessage) (Prepared, error) {
	plan, err := parseReorg(raw)
	if err != nil {
		return Prepared{}, err
	}
	pctx, cancel := context.WithTimeout(ctx, prepareTimeout)
	defer cancel()
	out, err := t.prepare(pctx, env, plan, raw)
	if err != nil && pctx.Err() != nil && ctx.Err() == nil {
		return Prepared{}, errPrepareTime
	}
	return out, err
}

func (t reorganize) prepare(ctx context.Context, env Env, plan reorgPlan, raw json.RawMessage) (Prepared, error) {
	sc := &statCache{env: env, cache: map[string]statResult{}}
	if e, ok, err := sc.stat(ctx, plan.Base); err != nil {
		return Prepared{}, err
	} else if !ok {
		return Prepared{}, refuse("%s does not exist", plan.Base)
	} else if !e.Dir {
		return Prepared{}, refuse("%s is not a folder", plan.Base)
	}
	doc := ReorgPreview{Action: "reorganize", Paths: TargetPaths(raw), Base: plan.Base}
	before := &treeBuilder{base: plan.Base, nodes: map[string]ReorgNode{}}
	after := &treeBuilder{base: plan.Base, nodes: map[string]ReorgNode{}}
	etags := map[string]string{}
	listBytes := len(raw) // the flat list and the paths repeat the arguments
	for _, it := range plan.Items {
		pi := ReorgItem{ID: it.ID, Op: it.Op, Path: it.Path, From: it.From, To: it.To, Kind: "folder"}
		if it.source != "" {
			e, ok, err := sc.stat(ctx, it.source)
			if err != nil {
				return Prepared{}, err
			}
			if !ok {
				return Prepared{}, refuse("item %s: %s does not exist", it.ID, it.source)
			}
			if e.ETag == "" {
				// the approval binds every source by its ETag
				return Prepared{}, refuse("item %s: %s has no ETag, so it cannot be bound to the approval", it.ID, it.source)
			}
			pi.Kind, pi.Size, pi.ETag = kindOf(e), e.Size, e.ETag
			if e.Dir {
				pi.Size = 0
			}
			etags[it.ID] = e.ETag
			listBytes += 2*len(e.ETag) + nodeOverhead
			before.add(ReorgNode{Path: it.source, Kind: pi.Kind, Item: it.ID, Op: it.Op})
			if parent := path.Dir(it.source); below(plan.Base, parent) {
				after.add(ReorgNode{Path: parent, Kind: "folder"})
			}
		}
		if it.target != "" {
			if _, ok, err := sc.stat(ctx, it.target); err != nil {
				return Prepared{}, err
			} else if ok {
				return Prepared{}, refuse("item %s: %s already exists", it.ID, it.target)
			}
			parent := path.Dir(it.target)
			if it.dep < 0 {
				e, ok, err := sc.stat(ctx, parent)
				switch {
				case err != nil:
					return Prepared{}, err
				case !ok:
					return Prepared{}, refuse("item %s: the folder %s does not exist", it.ID, parent)
				case !e.Dir:
					return Prepared{}, refuse("item %s: %s is not a folder", it.ID, parent)
				}
				if below(plan.Base, parent) {
					before.add(ReorgNode{Path: parent, Kind: "folder"})
				}
			}
			after.add(ReorgNode{Path: it.target, Kind: pi.Kind, Item: it.ID, Op: it.Op})
		}
		if listBytes+before.bytes+after.bytes > maxPreviewBytes {
			return Prepared{}, errPreviewTooLarge
		}
		switch it.Op {
		case reorgOpMkdir:
			doc.Counts.Mkdir++
		case reorgOpMove:
			doc.Counts.Move++
		case reorgOpTrash:
			doc.Counts.Trash++
		}
		doc.Items = append(doc.Items, pi)
	}
	doc.Before, doc.After = before.list(), after.list()
	doc.Detail = fmt.Sprintf("creates %d folders, moves %d items and moves %d items to the trash, in order; "+
		"an item whose source changed after the approval is skipped", doc.Counts.Mkdir, doc.Counts.Move, doc.Counts.Trash)
	b, err := json.Marshal(doc)
	if err != nil {
		return Prepared{}, err
	}
	if len(b) > maxPreviewBytes {
		return Prepared{}, errPreviewTooLarge
	}
	target := ""
	if len(etags) > 0 {
		tb, err := json.Marshal(etags)
		if err != nil {
			return Prepared{}, err
		}
		target = string(tb)
	}
	return Prepared{Preview: b, TargetETag: target}, nil
}

// itemETags decodes the approved per-item ETags (Prepared.TargetETag): every
// source item needs one.
func itemETags(plan reorgPlan, target string) (map[string]string, error) {
	etags := map[string]string{}
	needs := false
	for _, it := range plan.Items {
		needs = needs || it.source != ""
	}
	if !needs {
		return etags, nil
	}
	if target == "" || json.Unmarshal([]byte(target), &etags) != nil {
		return nil, errNoTargetETag
	}
	for _, it := range plan.Items {
		if it.source != "" && etags[it.ID] == "" {
			return nil, errNoTargetETag
		}
	}
	return etags, nil
}

func (it reorgItem) record(etags map[string]string) ItemRecord {
	return ItemRecord{ID: it.ID, Op: it.Op, Path: it.Path, From: it.From, To: it.To, ETagBefore: etags[it.ID],
		Ref: it.Ref, Also: it.Also, TrashKey: it.Key, FileID: it.FileID, Version: it.Version}
}

// Execute applies the items in order. A record claims only what this
// attempt did: on a first attempt, a source already gone, a folder that
// already exists or an item already at its destination is skipped (it is
// not the call's work). On a resume (ExecInfo.Resume: Reconcile said Retry,
// or a suspended retry resumes) state matching the call is taken as done
// with Observed set (found, not performed by this attempt; it may be an
// earlier attempt's or the user's, so undo must not reverse it unchecked).
// A source whose ETag changed since the approval is skipped, and the
// dependants of a folder that is not done are skipped. A request without a
// definite answer stops the batch (that item unknown; skipped if only reads
// were sent), and so do the end of ctx and a hit of Env.Stopped (asked
// before every item; ErrStopped, joined with the cause, ErrPause for a
// pause); the rest are not run, and the records come back WITH the error.
// A batch may run far longer than one quick write: its stop check sees a
// cancelled job within seconds, a lost lease ends its context, and
// ReconcileOrphans waits EndedSettle after the job ended, so it never
// races a running batch.
func (t reorganize) Execute(ctx context.Context, env Env, raw json.RawMessage, info ExecInfo) (Result, error) {
	plan, err := parseReorg(raw)
	if err != nil {
		return Result{}, err
	}
	etags, err := itemETags(plan, info.TargetETag)
	if err != nil {
		return Result{}, err
	}
	return runItems(ctx, env, plan, etags, info)
}

// runItems is the batch of a call with items (files.reorganize,
// files.undo), as documented on reorganize.Execute.
func runItems(ctx context.Context, env Env, plan reorgPlan, etags map[string]string, info ExecInfo) (Result, error) {
	run := newReorgRun(env, plan, etags, info.Resume)
	recs := make([]ItemRecord, len(plan.Items))
	// prior reports a definite record the suspended attempt left for item
	// i and puts its outcome on the item's own record
	prior := func(i int) bool {
		if i >= len(info.Prior) || info.Prior[i].ID != plan.Items[i].ID || !definiteRecord(info.Prior[i]) {
			return false
		}
		p := info.Prior[i]
		recs[i] = plan.Items[i].record(etags)
		recs[i].Status, recs[i].Reason, recs[i].ETagAfter, recs[i].Observed = p.Status, p.Reason, p.ETagAfter, p.Observed
		return true
	}
	// stop ends the batch at item i: it gets status and reason, the rest
	// are skipped with rest, except those with a definite prior record; on
	// a resume (retry rules) an earlier attempt may have done the rest, so
	// they are unknown "not run by the retry", as in the executor's
	// stoppedOutcome
	stop := func(i int, status, reason, rest string, cause error) (Result, error) {
		fileID, key := recs[i].FileID, recs[i].TrashKey
		recs[i] = plan.Items[i].record(etags)
		recs[i].Status, recs[i].Reason = status, reason
		if status == ItemUnknown && plan.Items[i].Op == reorgOpTrash {
			// a trash item without an answer may be in the trash: an undo
			// looks for it under its key
			recs[i].FileID, recs[i].TrashKey = fileID, key
		}
		for j := i + 1; j < len(recs); j++ {
			if prior(j) {
				continue
			}
			recs[j] = plan.Items[j].record(etags)
			recs[j].Status, recs[j].Reason = ItemSkipped, rest
			if info.Resume {
				recs[j].Status, recs[j].Reason = ItemUnknown, reasonItemRetryStopped
			}
		}
		return itemsResult(plan.verb, recs), fmt.Errorf("tools: %s item %s: %w", plan.verb, plan.Items[i].ID, cause)
	}
	for i, it := range plan.Items {
		recs[i] = it.record(etags)
		if prior(i) {
			continue // settled by the suspended attempt: no request needed
		}
		if err := ctx.Err(); err != nil {
			return stop(i, ItemSkipped, reasonItemStopped, reasonItemStopped, errors.Join(ErrStopped, err))
		}
		if env.Stopped != nil {
			if err := env.Stopped(ctx); err != nil {
				return stop(i, ItemSkipped, reasonItemStopped, reasonItemStopped, errors.Join(ErrStopped, err))
			}
		}
		if it.dep >= 0 && recs[it.dep].Status != ItemDone {
			recs[i].Status, recs[i].Reason = ItemSkipped, reasonItemNoFolder
			continue
		}
		sent := false // a changing request went out for this item
		err := run.apply(ctx, it, &recs[i], &sent)
		var fail itemFail
		var guard guardError
		switch {
		case errors.As(err, &guard):
			// stopped right before a changing request: nothing of it went out
			return stop(i, ItemSkipped, reasonItemStopped, reasonItemStopped, errors.Join(ErrStopped, guard.err))
		case err != nil && (!sent || errors.As(err, new(refusedRead))) && ctx.Err() != nil:
			// the context ended during a read (also one after a refused
			// change): nothing changing is in flight
			return stop(i, ItemSkipped, reasonItemStopped, reasonItemStopped, errors.Join(ErrStopped, ctx.Err()))
		case errors.Is(err, ocisclient.ErrUnauthorized):
			// oCIS refused the credentials before doing anything: a clean
			// stop, suspended like a pause until the credentials work again
			return stop(i, ItemSkipped, reasonItemStopped, reasonItemStopped, errors.Join(ErrStopped, ErrPause, err))
		case errors.Is(err, errPathChanged):
			return stop(i, ItemUnknown, reasonItemPathChanged, reasonItemNotRun, err)
		case errors.Is(err, errMoveAmbiguous):
			return stop(i, ItemUnknown, reasonItemMoveAmbiguous, reasonItemNotRun, err)
		case errors.Is(err, errTrashReplaced):
			return stop(i, ItemUnknown, reasonItemTrashReplaced, reasonItemNotRun, err)
		case errors.As(err, &fail):
			recs[i] = it.record(etags)
			recs[i].Status, recs[i].Reason = ItemFailed, string(fail)
		case isDefinite(err):
			recs[i] = it.record(etags)
			recs[i].Status, recs[i].Reason = ItemFailed, reasonItemRefused
		case err != nil && (!sent || errors.As(err, new(refusedRead))):
			// only reads failed (an outage), or a read after oCIS refused
			// the change: the item certainly did not run, so the call
			// suspends and the job is requeued soon, as for a 401
			return stop(i, ItemSkipped, reasonItemUncheckable, reasonItemAfterCheck, errors.Join(ErrStopped, ErrPause, ErrCheckFailed, err))
		case err != nil:
			return stop(i, ItemUnknown, reasonItemUncertain, reasonItemNotRun, err)
		}
	}
	return itemsResult(plan.verb, recs), nil
}

// isDefinite reports an error that means the request was refused.
func isDefinite(err error) bool {
	return err != nil && (errors.Is(err, ErrRefused) || errors.Is(err, ErrInvalidArgs) || errors.Is(err, ErrTargetChanged))
}

// guardError is Env.Guard refusing a changing request.
type guardError struct{ err error }

func (e guardError) Error() string { return "tools: guard: " + e.err.Error() }

// guard asks Env.Guard before a changing request and marks it sent.
func (r reorgRun) guard(ctx context.Context, sent *bool) error {
	if r.env.Guard != nil {
		if err := r.env.Guard(ctx); err != nil {
			return guardError{err}
		}
	}
	*sent = true
	return nil
}

// refusedRead is a read that failed after oCIS clearly refused the item's
// change (a MOVE answered 404 or as existing, a MKCOL answered as
// existing): the request changed nothing, so the failed read is a clean
// stop like a failed check before the request, not an unknown outcome.
type refusedRead struct{ err error }

func (e refusedRead) Error() string { return e.err.Error() }
func (e refusedRead) Unwrap() error { return e.err }

// afterRefusal marks a failed follow-up read of a refused change (verdicts
// such as errPathChanged and errItemLost stay what they are).
func afterRefusal(err error) error {
	if err == nil || errors.Is(err, errPathChanged) || errors.Is(err, errItemLost) {
		return err
	}
	return refusedRead{err}
}

// itemFail is a definite failure of one item with its fixed reason.
type itemFail string

func (e itemFail) Error() string { return "tools: item failed: " + string(e) }

type reorgRun struct {
	env      Env
	plan     reorgPlan
	etags    map[string]string
	resume   bool
	byTarget map[string]reorgItem // target path: its item
	budget   *int                 // requests left (Reconcile); nil is no cap
	// oursSeen caches ours per folder within one run: Reconcile changes
	// nothing, and Execute drops it after every request that changed
	// something (changed)
	oursSeen map[string]bool
}

func newReorgRun(env Env, plan reorgPlan, etags map[string]string, resume bool) reorgRun {
	by := map[string]reorgItem{}
	for _, it := range plan.Items {
		if it.target != "" {
			by[it.target] = it
		}
	}
	return reorgRun{env: env, plan: plan, etags: etags, resume: resume, byTarget: by, oursSeen: map[string]bool{}}
}

// changed drops the ours cache after a request that changed something.
func (r reorgRun) changed() { clear(r.oursSeen) }

// Reconcile bounds (variables for tests): a check of 500 items needs at
// most two requests each, and it must leave the scheduler's 2-minute
// maintenance task time for other orphans.
var (
	maxReconcileRequests = 1600
	reconcileTimeout     = 75 * time.Second
	errReconBudget       = errors.New("tools: reconcile request budget exhausted")
)

// spend takes one request from the budget.
func (r reorgRun) spend() error {
	if r.budget == nil {
		return nil
	}
	if *r.budget <= 0 {
		return errReconBudget
	}
	*r.budget--
	return nil
}

// statMaybe is stat under the request budget: a refusal (not a folder on
// the way, forbidden) is an itemFail, any other error has no definite
// answer.
func (r reorgRun) statMaybe(ctx context.Context, p string) (ocisclient.Entry, bool, error) {
	if err := r.spend(); err != nil {
		return ocisclient.Entry{}, false, err
	}
	return r.stat(ctx, p)
}

// stat stats p for an item: a refusal is an itemFail with a fixed reason;
// any other error has no definite answer.
func (r reorgRun) stat(ctx context.Context, p string) (ocisclient.Entry, bool, error) {
	e, err := r.env.Files.Stat(ctx, r.env.Creds, r.env.DriveID, p)
	switch {
	case err == nil:
		return e, true, nil
	case errors.Is(err, ocisclient.ErrNotFound):
		return ocisclient.Entry{}, false, nil
	case errors.Is(err, ocisclient.ErrNotDir):
		return ocisclient.Entry{}, false, itemFail(reasonItemNotDir)
	case errors.Is(err, ocisclient.ErrForbidden):
		return ocisclient.Entry{}, false, itemFail(reasonItemForbidden)
	}
	return ocisclient.Entry{}, false, fmt.Errorf("tools: stat: %w", err)
}

var (
	errItemLost = errors.New("tools: the item is neither at its source nor at its destination")
	// errMoveAmbiguous, errTrashReplaced: a resume found a different item
	// at the source and cannot tell whether the earlier attempt did the item
	errMoveAmbiguous = errors.New("tools: a different item is at the source and the destination does not hold the approved one")
	errTrashReplaced = errors.New("tools: a different item is at the path of a trash item")
	// errPathChanged: a MKCOL was refused as existing, but nothing is there
	// any more; no definite answer
	errPathChanged = errors.New("tools: the path changed while it was checked")
)

// ours reports whether the folder at p (a mkdir target Prepare saw absent)
// is this call's: everything in it is the call's (a move target with the
// approved ETag, or a mkdir target that is itself ours). An empty folder
// counts (a MKCOL whose response was lost); its record is observed, so an
// undo never deletes it unchecked. Anything else in it makes it not ours.
func (r reorgRun) ours(ctx context.Context, p string) (bool, error) {
	if mine, ok := r.oursSeen[p]; ok {
		return mine, nil
	}
	mine, err := r.oursUncached(ctx, p)
	if err == nil && r.oursSeen != nil {
		r.oursSeen[p] = mine
	}
	return mine, err
}

func (r reorgRun) oursUncached(ctx context.Context, p string) (bool, error) {
	if err := r.spend(); err != nil {
		return false, err
	}
	children, err := r.env.Files.List(ctx, r.env.Creds, r.env.DriveID, p)
	switch {
	case err == nil:
	case ctx.Err() == nil && (errors.Is(err, ocisclient.ErrNotFound) || errors.Is(err, ocisclient.ErrNotDir) || errors.Is(err, ocisclient.ErrForbidden)):
		return false, nil // a definite answer: it is not (or no longer) the call's folder
	default:
		// no definite answer (a 401, an outage, the end of ctx): not known
		return false, fmt.Errorf("tools: list: %w", err)
	}
	for _, c := range children {
		it, ok := r.byTarget[c.Path]
		switch {
		case !ok:
			return false, nil
		case it.Op == reorgOpMove && (c.ETag == "" || c.ETag != r.etags[it.ID]):
			return false, nil
		case it.Op == reorgOpMkdir:
			if !c.Dir {
				return false, nil
			}
			mine, err := r.ours(ctx, c.Path)
			if err != nil || !mine {
				return false, err
			}
		}
	}
	return true, nil
}

// apply runs one item and fills its record; an itemFail is a definite
// failure, any other error means its outcome is not known.
func (r reorgRun) apply(ctx context.Context, it reorgItem, rec *ItemRecord, sent *bool) error {
	env := r.env
	set := func(status, reason string) { rec.Status, rec.Reason = status, reason }
	observed := func(reason string, etag string) {
		set(ItemDone, reason)
		rec.Observed, rec.ETagAfter = true, etag
	}
	afterETag := func(p string) {
		if e, ok, err := r.statMaybe(ctx, p); err == nil && ok {
			rec.ETagAfter = e.ETag
		}
	}
	switch {
	case it.Op == undoOpRestore:
		return r.applyRestore(ctx, it, rec, sent)
	case it.Op == undoOpRestoreVersion:
		return r.applyRestoreVersion(ctx, it, rec, sent)
	case it.Op == reorgOpTrash && it.IfEmpty:
		return r.applyTrashEmpty(ctx, it, rec, sent)
	}
	switch it.Op {
	case reorgOpMkdir:
		if err := r.guard(ctx, sent); err != nil {
			return err
		}
		switch err := env.Files.Mkcol(ctx, env.Creds, env.DriveID, it.Path); {
		case err == nil:
			r.changed()
			set(ItemDone, "")
			afterETag(it.Path)
		case errors.Is(err, ocisclient.ErrExists):
			e, ok, err := r.stat(ctx, it.Path)
			if err != nil {
				return afterRefusal(err)
			}
			if !ok {
				return errPathChanged
			}
			if !e.Dir {
				set(ItemFailed, reasonItemMkdirTaken)
				return nil
			}
			if !r.resume {
				set(ItemSkipped, reasonItemFolderExists) // the user's folder, not the call's
				return nil
			}
			mine, err := r.ours(ctx, it.Path)
			if err != nil {
				return afterRefusal(err)
			}
			if !mine {
				set(ItemSkipped, reasonItemFolderExists)
				return nil
			}
			observed(reasonItemAlready, e.ETag)
		case errors.Is(err, ocisclient.ErrNotFound):
			set(ItemFailed, reasonItemNoParent)
		case errors.Is(err, ocisclient.ErrForbidden):
			set(ItemFailed, reasonItemForbidden)
		default:
			return err
		}
		return nil
	}
	e, ok, err := r.stat(ctx, it.source)
	if err != nil {
		return err
	}
	switch {
	case ok && e.ETag != rec.ETagBefore && r.resume:
		// a different item at the source: the user's edit, or a new item
		// after the earlier attempt's request landed (its response lost)
		return r.replaced(ctx, it, rec)
	case ok && e.ETag != rec.ETagBefore:
		set(ItemSkipped, reasonItemChanged)
		return nil
	case !ok && it.Op == reorgOpTrash && r.resume:
		observed(reasonItemTrashGone, "")
		return nil
	case !ok && it.Op == reorgOpTrash:
		set(ItemSkipped, reasonItemTrashGone)
		return nil
	case !ok:
		return r.landed(ctx, it, rec, reasonItemGone)
	}
	if it.Op == reorgOpTrash {
		// the trash key is the item's node id, known only before the DELETE
		rec.FileID = e.ID
		rec.TrashKey, _ = ocisclient.TrashKey(e.ID)
		// oCIS ignores If-Match on DELETE: the comparison above is the guard
		if err := r.guard(ctx, sent); err != nil {
			return err
		}
		switch err := env.Files.Delete(ctx, env.Creds, env.DriveID, it.Path); {
		case err == nil:
			r.changed()
			set(ItemDone, "")
		case errors.Is(err, ocisclient.ErrNotFound) && r.resume:
			observed(reasonItemTrashGone, "")
		case errors.Is(err, ocisclient.ErrNotFound):
			set(ItemSkipped, reasonItemTrashGone)
		case errors.Is(err, ocisclient.ErrForbidden):
			set(ItemFailed, reasonItemForbidden)
		default:
			return err
		}
		return nil
	}
	// Overwrite: F is enforced by oCIS, so a destination is never replaced
	if err := r.guard(ctx, sent); err != nil {
		return err
	}
	switch err := env.Files.Move(ctx, env.Creds, env.DriveID, it.From, it.To); {
	case err == nil:
		r.changed()
		set(ItemDone, "")
		afterETag(it.To)
	case (errors.Is(err, ocisclient.ErrExists) || errors.Is(err, ocisclient.ErrNotFound)) && r.resume:
		// a late request of the earlier attempt may have landed meanwhile
		reason := reasonItemDestExists
		if errors.Is(err, ocisclient.ErrNotFound) {
			reason = reasonItemNoParent
		}
		if _, sok, serr := r.stat(ctx, it.From); serr != nil || sok {
			if serr != nil {
				return afterRefusal(serr)
			}
			set(ItemFailed, reason)
			return nil
		}
		return afterRefusal(r.landed(ctx, it, rec, reason))
	case errors.Is(err, ocisclient.ErrExists):
		set(ItemFailed, reasonItemDestExists)
	case errors.Is(err, ocisclient.ErrNotFound):
		// the source went away meanwhile, or the destination folder is missing
		_, sok, serr := r.stat(ctx, it.From)
		switch {
		case serr != nil:
			return afterRefusal(serr)
		case sok:
			set(ItemFailed, reasonItemNoParent)
		default:
			set(ItemSkipped, reasonItemGone)
		}
	case errors.Is(err, ocisclient.ErrForbidden):
		set(ItemFailed, reasonItemForbidden)
	default:
		return err
	}
	return nil
}

// replaced records an item whose source path holds a different item on a
// resume: a trash cannot be verified (oCIS has no trash lookup by path
// here, and a recreated path looks like an edit), so it is unknown; a move
// is the call's work if its destination holds the approved item
// (observed), unknown if it holds something else, else the source changed.
func (r reorgRun) replaced(ctx context.Context, it reorgItem, rec *ItemRecord) error {
	if it.Op == reorgOpTrash {
		return errTrashReplaced
	}
	d, ok, err := r.stat(ctx, it.To)
	var fail itemFail
	switch {
	case errors.As(err, &fail):
		// the destination cannot be read (forbidden, not a folder on the
		// way): nobody can tell, as in Reconcile
		return errMoveAmbiguous
	case err != nil:
		return err
	case ok && d.ETag == rec.ETagBefore:
		rec.Status, rec.Reason, rec.Observed, rec.ETagAfter = ItemDone, reasonItemAlready, true, d.ETag
	case ok:
		return errMoveAmbiguous
	default:
		rec.Status, rec.Reason = ItemSkipped, reasonItemChanged
	}
	return nil
}

// landed records a move whose source is gone: on a resume, a destination
// with the approved ETag is the call's earlier work (done, observed); on a
// first attempt it is not the call's (skipped). Anything else gets
// otherwise (skipped, or failed after a refused request on a resume).
func (r reorgRun) landed(ctx context.Context, it reorgItem, rec *ItemRecord, otherwise string) error {
	d, ok, err := r.stat(ctx, it.To)
	if err != nil {
		return err
	}
	switch {
	case !ok && r.resume && otherwise != reasonItemGone:
		// a resumed MOVE refused although its source is gone and nothing is
		// at the destination: nobody can tell where the item went
		return errItemLost
	case ok && d.ETag == rec.ETagBefore && r.resume:
		rec.Status, rec.Reason, rec.Observed, rec.ETagAfter = ItemDone, reasonItemAlready, true, d.ETag
	case ok && d.ETag == rec.ETagBefore:
		rec.Status, rec.Reason = ItemSkipped, reasonItemAtDestination
	case otherwise == reasonItemGone:
		rec.Status, rec.Reason = ItemSkipped, reasonItemGone
	default:
		rec.Status, rec.Reason = ItemFailed, otherwise
	}
	return nil
}

// Verbs of the summaries of calls with items.
const (
	verbReorganized = "reorganized"
	verbUndone      = "undone"
)

// reorgResult summarises the records of a reorganization.
func reorgResult(recs []ItemRecord) Result { return itemsResult(verbReorganized, recs) }

// itemsResult summarises the records with counts and item ids only.
func itemsResult(verb string, recs []ItemRecord) Result {
	byStatus := map[string][]string{}
	for _, r := range recs {
		byStatus[r.Status] = append(byStatus[r.Status], r.ID)
	}
	s := fmt.Sprintf("%s: %d of %d items done", verb, len(byStatus[ItemDone]), len(recs))
	for _, st := range []string{ItemSkipped, ItemFailed, ItemUnknown} {
		if ids := byStatus[st]; len(ids) > 0 {
			s += fmt.Sprintf("; %d %s (items %s)", len(ids), st, idList(ids))
		}
	}
	return Result{Summary: s, Items: recs}
}

// idList joins item ids, cut after about 300 bytes.
func idList(ids []string) string {
	list := strings.Join(ids, ",")
	if len(list) > 300 {
		list = list[:strings.LastIndex(list[:300], ",")] + ",..."
	}
	return list
}

// Reconcile checks every item after a crash and performs nothing, so every
// item it finds done is Observed: done (a mkdir's folder exists holding
// only the call's targets; a move's source is gone and its destination has
// the approved ETag; a trash item is gone), skipped (the source changed),
// failed (the source is unchanged but the destination is taken, or a file
// sits where the folder should be), not run (everything as approved) or
// unknown (anything else, such as a new folder holding other items). Any
// unknown item makes the call unknown; otherwise any item not run makes it
// Retry (Execute resumes idempotently); otherwise it is done. Items not run
// are recorded as unknown, since such records are kept only when the call
// is not run again.
func (t reorganize) Reconcile(ctx context.Context, env Env, raw json.RawMessage, info ExecInfo) (Reconciled, error) {
	plan, err := parseReorg(raw)
	if err != nil {
		return Reconciled{}, err
	}
	etags, err := itemETags(plan, info.TargetETag)
	if err != nil {
		return Reconciled{}, err
	}
	return reconcileItems(ctx, env, plan, etags)
}

// reconcileItems checks every item of a call with items after a crash, as
// documented on reorganize.Reconcile.
func reconcileItems(ctx context.Context, env Env, plan reorgPlan, etags map[string]string) (Reconciled, error) {
	rctx, cancel := context.WithTimeout(ctx, reconcileTimeout)
	defer cancel()
	budget := maxReconcileRequests
	run := newReorgRun(env, plan, etags, true)
	run.budget = &budget
	recs := make([]ItemRecord, len(plan.Items))
	pending, unknown := false, false
	for i, it := range plan.Items {
		recs[i] = it.record(etags)
		st, reason, after, err := run.check(rctx, it, etags[it.ID])
		var refused itemFail
		if errors.As(err, &refused) {
			// this item's path cannot be checked (not a folder on the way,
			// forbidden): its outcome is unknown, the others are checked on
			st, reason, after, err = ItemUnknown, string(refused), "", nil
		}
		if err != nil && ctx.Err() == nil && !errors.Is(err, ocisclient.ErrUnauthorized) &&
			(rctx.Err() != nil || errors.Is(err, errReconBudget)) {
			// out of requests or time: what was not checked is unknown
			for j := i; j < len(recs); j++ {
				recs[j] = plan.Items[j].record(etags)
				recs[j].Status, recs[j].Reason = ItemUnknown, reasonItemNotChecked
			}
			return Reconciled{State: ReconUnknown, Result: itemsResult(plan.verb, recs), Reason: "some items could not be checked in time; please verify them"}, nil
		}
		if err != nil {
			return Reconciled{}, err
		}
		switch st {
		case "":
			pending = true
			st, reason = ItemUnknown, reasonItemNotRunYet
		case ItemUnknown:
			unknown = true
		case ItemDone:
			recs[i].Observed = true
		}
		recs[i].Status, recs[i].Reason, recs[i].ETagAfter = st, reason, after
	}
	res := itemsResult(plan.verb, recs)
	switch {
	case unknown:
		return Reconciled{State: ReconUnknown, Result: res, Reason: "the outcome of some items is unknown; please verify them"}, nil
	case pending:
		return Reconciled{State: ReconRetry, Result: res}, nil
	}
	return Reconciled{State: ReconDone, Result: res}, nil
}

// check classifies one item; an empty status means nothing happened yet.
func (r reorgRun) check(ctx context.Context, it reorgItem, before string) (status, reason, after string, err error) {
	switch {
	case it.Op == undoOpRestore:
		return r.checkRestore(ctx, it)
	case it.Op == undoOpRestoreVersion:
		return r.checkRestoreVersion(ctx, it, before)
	case it.Op == reorgOpTrash && it.IfEmpty:
		return r.checkTrashEmpty(ctx, it)
	}
	if it.Op == reorgOpMkdir {
		e, ok, err := r.statMaybe(ctx, it.Path)
		switch {
		case err != nil:
			return "", "", "", err
		case !ok:
			return "", "", "", nil
		case !e.Dir:
			return ItemFailed, reasonItemMkdirTaken, "", nil
		}
		mine, err := r.ours(ctx, it.Path)
		if err != nil {
			return "", "", "", err
		}
		if !mine {
			return ItemUnknown, reasonItemFolderExists, "", nil
		}
		return ItemDone, "", e.ETag, nil
	}
	src, sok, err := r.statMaybe(ctx, it.source)
	if err != nil {
		return "", "", "", err
	}
	if sok && src.ETag != before {
		// a different item at the source: the user's edit, or a new item
		// after the call's request landed (see reorgRun.replaced)
		if it.Op == reorgOpTrash {
			return ItemUnknown, reasonItemTrashReplaced, "", nil
		}
		dst, dok, err := r.statMaybe(ctx, it.To)
		switch {
		case err != nil:
			return "", "", "", err
		case dok && dst.ETag == before:
			return ItemDone, "", dst.ETag, nil
		case dok:
			return ItemUnknown, reasonItemMoveAmbiguous, "", nil
		}
		return ItemSkipped, reasonItemChanged, "", nil
	}
	if it.Op == reorgOpTrash {
		if sok {
			return "", "", "", nil
		}
		return ItemDone, "", "", nil
	}
	dst, dok, err := r.statMaybe(ctx, it.To)
	switch {
	case err != nil:
		return "", "", "", err
	case sok && dok:
		return ItemFailed, reasonItemDestExists, "", nil
	case sok:
		return "", "", "", nil
	case dok && dst.ETag == before:
		return ItemDone, "", dst.ETag, nil
	}
	return ItemUnknown, reasonItemUnknownMove, "", nil
}

// --- partial approval ---

// ItemIDs returns the item ids of valid arguments, in order.
func (reorganize) ItemIDs(raw json.RawMessage) ([]string, error) {
	plan, err := parseReorg(raw)
	if err != nil {
		return nil, err
	}
	return planIDs(plan), nil
}

// planIDs returns the item ids of a plan, in order.
func planIDs(plan reorgPlan) []string {
	ids := make([]string, len(plan.Items))
	for i, it := range plan.Items {
		ids[i] = it.ID
	}
	return ids
}

// Subset keeps exactly the items with these ids, in their original order,
// byte for byte. Unknown, duplicate or no ids are ErrInvalidArgs; a kept
// item whose destination folder is created by an item NOT kept is
// ErrInconsistentSelection (refused rather than dropped, so what runs is
// exactly what the user ticked).
func (reorganize) Subset(raw json.RawMessage, ids []string) (json.RawMessage, error) {
	plan, err := parseReorg(raw)
	if err != nil {
		return nil, err
	}
	return subsetItems(raw, plan, ids)
}

// subsetItems keeps exactly the items of raw (parsed as plan) with these
// ids, as documented on reorganize.Subset.
func subsetItems(raw json.RawMessage, plan reorgPlan, ids []string) (json.RawMessage, error) {
	if len(ids) == 0 {
		return nil, invalid("a selection needs at least one item")
	}
	index := map[string]int{}
	for i, it := range plan.Items {
		index[it.ID] = i
	}
	keep := make([]bool, len(plan.Items))
	for _, id := range ids {
		i, ok := index[id]
		if !ok {
			return nil, invalid("the selection names an unknown item")
		}
		if keep[i] {
			return nil, invalid("the selection names an item twice")
		}
		keep[i] = true
	}
	for i, it := range plan.Items {
		if keep[i] && it.dep >= 0 && !keep[it.dep] {
			return nil, ErrInconsistentSelection
		}
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, invalid("malformed JSON")
	}
	var items []json.RawMessage
	if err := json.Unmarshal(doc["items"], &items); err != nil || len(items) != len(keep) {
		return nil, invalid("malformed JSON")
	}
	kept := make([]json.RawMessage, 0, len(ids))
	for i, item := range items {
		if keep[i] {
			kept = append(kept, item)
		}
	}
	b, err := json.Marshal(kept)
	if err != nil {
		return nil, err
	}
	doc["items"] = b
	out, err := json.Marshal(doc)
	if err != nil {
		return nil, err
	}
	return Canonicalize(out)
}

// MergeItems returns found (the records of a later check: a reconcile or a
// resumed attempt) with the attempt's own records kept where they tell what
// the call itself did, so an undo can reverse it: an own done record that
// was performed, not observed, is kept whatever the later check says (with
// a reason asking to verify it when the check did not find it done), and an
// own definite skip is kept unless the later attempt performed the item.
// Records are matched by position and id; own records beyond the found
// ones are appended, and with no found records it returns own. It is
// idempotent: MergeItems(own, MergeItems(own, found)) is
// MergeItems(own, found).
func MergeItems(own, found []ItemRecord) []ItemRecord {
	if len(found) == 0 {
		return own
	}
	out := append([]ItemRecord(nil), found...)
	for i := range out {
		if i >= len(own) || own[i].ID != out[i].ID {
			continue
		}
		o, f := own[i], out[i]
		switch {
		case o.Status == ItemDone && !o.Observed:
			// a found record already marked (an earlier merge of the same
			// own records) stays marked: merging twice changes nothing
			if f.Reason == reasonItemContradicted || (f.Status != ItemDone && !notChecked(f)) {
				o.Reason = reasonItemContradicted
			}
			out[i] = o
		case o.Status == ItemSkipped && definiteSkip(o.Reason) && !(f.Status == ItemDone && !f.Observed):
			out[i] = o
		}
	}
	if len(own) > len(out) {
		// found covers only a prefix: the call's own later records stay
		out = append(out, own[len(out):]...)
	}
	return out
}

// ReasonItemJobEnded is the reason of an item of a call that certainly
// never ran before its job ended (NotRun).
const ReasonItemJobEnded = reasonItemJobEnded

// NotRun rewrites the records of a call that certainly never ran (a Retry
// verdict without done items, settled because its job ended): every
// unknown item (not yet run when checked) becomes skipped "not run: the
// job ended before this item"; the others keep their record.
func NotRun(items []ItemRecord) []ItemRecord {
	if len(items) == 0 {
		return items
	}
	out := append([]ItemRecord(nil), items...)
	for i := range out {
		if out[i].Status == ItemUnknown {
			out[i].Status, out[i].Reason = ItemSkipped, reasonItemJobEnded
		}
	}
	return out
}

// DefiniteRecord reports a record of what an attempt itself settled (done,
// failed or a decided skip): as ExecInfo.Prior, such an item is not run
// again.
func DefiniteRecord(r ItemRecord) bool { return definiteRecord(r) }

// notChecked reports a record that says nothing about the item's state,
// because nothing looked at it: it was stopped before it (Stopped), not run
// after an earlier unknown or unchecked item (NotRun, AfterCheck), its
// source check failed without an answer (Uncheckable), a reconcile ran out
// of time or requests before it (NotChecked), or a stopped retry did not
// reach it (RetryStopped), or a trash item's path holds a different item,
// which cannot tell whether the call trashed it (TrashReplaced). Every
// other reason is a finding: a check looked
// and saw the item undone or different (NotRunYet is set by a reconcile
// that looked and found the item pending; Uncertain and PathChanged come
// from a request whose effect was not seen), so it contradicts the call's
// own done record. The status does not matter, only the reason.
func notChecked(r ItemRecord) bool {
	switch r.Reason {
	case reasonItemStopped, reasonItemNotRun, reasonItemAfterCheck, reasonItemUncheckable,
		reasonItemNotChecked, reasonItemRetryStopped, reasonItemTrashReplaced, reasonItemJobEnded:
		return true
	}
	return false
}

// definiteRecord reports a record of what an attempt itself settled: done
// (performed or observed), failed, or a skip it decided.
func definiteRecord(r ItemRecord) bool {
	switch r.Status {
	case ItemDone, ItemFailed:
		return true
	case ItemSkipped:
		return definiteSkip(r.Reason)
	}
	return false
}

// ReasonItemStopped is the reason of an item a stopped call did not run.
const ReasonItemStopped = reasonItemStopped

// ReasonItemRetryStopped is the reason of an item a stopped retry did not
// run although an earlier attempt may have done it (unknown).
const ReasonItemRetryStopped = reasonItemRetryStopped

// ReasonItemContradicted is the reason of an item this call did that a
// later check did not find so (MergeItems): the outcome is uncertain.
const ReasonItemContradicted = reasonItemContradicted

// ItemsSummary is the summary of item records (counts and ids only), as
// Execute writes it (the records of an undo carry the refs they reverse).
func ItemsSummary(recs []ItemRecord) string {
	for _, r := range recs {
		if r.Ref != "" {
			return itemsResult(verbUndone, recs).Summary
		}
	}
	return reorgResult(recs).Summary
}

// definiteSkip reports a skip this attempt decided (not one for an item it
// never reached).
func definiteSkip(reason string) bool {
	switch reason {
	case reasonItemNotRun, reasonItemStopped, reasonItemUncheckable, reasonItemAfterCheck, reasonItemNotRunYet, reasonItemNotChecked,
		reasonItemJobEnded:
		return false
	}
	return true
}
