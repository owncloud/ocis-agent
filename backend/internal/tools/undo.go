package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"regexp"
	"strings"

	"github.com/owncloud/ocis-agent/backend/internal/ocisclient"
)

// files.undo: the inverse of a finished job's file changes, computed by the
// server (internal/undo) from the job's item records, never by the model.
// It is internal: never in the model-facing specs, and the gate refuses it
// in every job whose trigger kind is not undo. It runs on the machinery of
// files.reorganize (runItems, reconcileItems, subsetItems): one call, one
// approval, per-item records, suspension and partial approval.
//
// Items, in the order they run (newest original change first):
//   - trash {path, etag}: moves the item to the trash if it still has the
//     bound ETag (a file the job wrote, a copy's destination);
//   - trash {path, if_empty: true}: a folder the job created, moved to the
//     trash only if it is empty when the item runs (checked by listing it,
//     after the undo's earlier items moved things out of it); a folder that
//     holds anything else is kept;
//   - move {from, to, etag}: moves an item back if it is unchanged (bound
//     ETag) and its old path is free (Overwrite: F);
//   - restore {key, path}: restores a trash item to its original path if
//     the path is free;
//   - restore_version {path, file_id, version, etag}: restores the version
//     an overwrite superseded if the file still has the bound ETag (the one
//     the job wrote).
//
// The pure rules: 1 to 500 items, unique ids ([A-Za-z0-9_-]{1,16}) and refs
// (<approval id>/<item id>), every path clean and writable (not the root,
// not memory.IsReserved), the fields of each op and no others. A target
// (move "to", restore "path") whose parent folder is the path of an EARLIER
// restore depends on it: it is skipped when that restore was not done, and
// a partial approval keeping it without the restore is refused.

// UndoTool is the name of files.undo.
const UndoTool = "files.undo"

// Undo ops (trash and move are the reorganize ops).
const (
	undoOpRestore        = "restore"
	undoOpRestoreVersion = "restore_version"
)

// Fixed reasons of undo item records.
const (
	reasonItemNotEmpty     = "kept: the folder is not empty"
	reasonItemNotInTrash   = "it is no longer in the trash"
	reasonItemNoVersion    = "the earlier version no longer exists"
	reasonItemNotAFolder   = "something that is not a folder is at the path"
	reasonItemRestoreTaken = "a different item is at the path"
)

var (
	ulidRE    = regexp.MustCompile(`^[0-7][0-9A-HJKMNP-TV-Z]{25}$`)
	undoRefRE = regexp.MustCompile(`^[0-7][0-9A-HJKMNP-TV-Z]{25}/[A-Za-z0-9_-]{1,16}$`)
)

// maxETagBytes caps a bound ETag of an undo item.
const maxETagBytes = 200

// maxUndoTreeBytes is the preview size up to which the trees are kept; the
// rest of the 2 MiB is left to the can't-undo list.
const maxUndoTreeBytes = maxPreviewBytes * 3 / 4

// maxUndoAlso caps the other refs of one undo item.
const maxUndoAlso = 500

// MaxUndoArgsBytes is what the planner (internal/undo) may put into one
// files.undo call: three quarters of the argument limit, so a plan it made
// is never refused for its size.
const MaxUndoArgsBytes = maxReorgArgsBytes * 3 / 4

type rawUndoItem struct {
	ID      string    `json:"id"`
	Ref     string    `json:"ref"`
	Also    *[]string `json:"also"`
	Op      string    `json:"op"`
	Path    *string   `json:"path"`
	From    *string   `json:"from"`
	To      *string   `json:"to"`
	ETag    *string   `json:"etag"`
	IfEmpty *bool     `json:"if_empty"`
	Key     *string   `json:"key"`
	FileID  *string   `json:"file_id"`
	Version *string   `json:"version"`
}

type rawUndoArgs struct {
	Job   string        `json:"job"`
	Items []rawUndoItem `json:"items"`
}

// undoPlan is a parsed undo: the plan the batch runs and the bound ETags.
type undoPlan struct {
	reorgPlan
	Job   string
	etags map[string]string
}

// text checks a plain field of an op: present (want) and well-formed, or
// absent.
func text(p *string, want bool, op, name string, ok func(string) bool) (string, error) {
	switch {
	case want && p == nil:
		return "", invalid("an undo %s item needs %q", op, name)
	case !want && p != nil:
		return "", invalid("an undo %s item must not have %q", op, name)
	case !want:
		return "", nil
	}
	if !ok(*p) {
		return "", invalid("the %q of an undo %s item is malformed", name, op)
	}
	return *p, nil
}

func goodETag(s string) bool {
	return s != "" && len(s) <= maxETagBytes && !strings.ContainsAny(s, "\r\n") && !strings.ContainsRune(s, 0)
}

// parseUndo decodes and checks the arguments against the pure rules.
func parseUndo(raw json.RawMessage) (undoPlan, error) {
	if len(raw) > maxReorgArgsBytes {
		return undoPlan{}, invalid("the arguments are larger than %d bytes", maxReorgArgsBytes)
	}
	a, err := parse[rawUndoArgs](raw)
	if err != nil {
		return undoPlan{}, err
	}
	if !ulidRE.MatchString(a.Job) {
		return undoPlan{}, invalid("job must be a job id")
	}
	if len(a.Items) == 0 || len(a.Items) > maxReorgItems {
		return undoPlan{}, invalid("an undo needs 1 to %d items", maxReorgItems)
	}
	plan := undoPlan{Job: a.Job, etags: map[string]string{},
		reorgPlan: reorgPlan{Base: "/", Items: make([]reorgItem, 0, len(a.Items)), verb: verbUndone}}
	ids, refs := map[string]bool{}, map[string]bool{}
	restores := map[string]int{} // path of a restore -> its index
	for i, ri := range a.Items {
		if !reorgIDRE.MatchString(ri.ID) {
			return undoPlan{}, invalid("item ids must be 1 to 16 letters, digits, - or _")
		}
		if ids[ri.ID] {
			return undoPlan{}, invalid("the item id %s appears twice", ri.ID)
		}
		ids[ri.ID] = true
		if !undoRefRE.MatchString(ri.Ref) {
			return undoPlan{}, invalid("item %s: ref must be <approval id>/<item id>", ri.ID)
		}
		if refs[ri.Ref] {
			return undoPlan{}, invalid("item %s: its ref appears twice", ri.ID)
		}
		refs[ri.Ref] = true
		var also []string
		if ri.Also != nil {
			if len(*ri.Also) == 0 || len(*ri.Also) > maxUndoAlso {
				return undoPlan{}, invalid("item %s: also must hold 1 to %d refs", ri.ID, maxUndoAlso)
			}
			for _, r := range *ri.Also {
				if !undoRefRE.MatchString(r) {
					return undoPlan{}, invalid("item %s: also must hold refs <approval id>/<item id>", ri.ID)
				}
				if refs[r] {
					return undoPlan{}, invalid("item %s: a ref appears twice", ri.ID)
				}
				refs[r] = true
			}
			also = *ri.Also
		}
		it := reorgItem{ID: ri.ID, Op: ri.Op, Ref: ri.Ref, Also: also, dep: -1}
		want := map[string]bool{}
		switch ri.Op {
		case reorgOpTrash:
			want["path"] = true
			switch {
			case ri.IfEmpty != nil && ri.ETag != nil:
				return undoPlan{}, invalid("item %s: a trash item has an etag or if_empty, not both", ri.ID)
			case ri.IfEmpty != nil && !*ri.IfEmpty:
				return undoPlan{}, invalid("item %s: if_empty can only be true", ri.ID)
			case ri.IfEmpty != nil:
				want["if_empty"], it.IfEmpty = true, true
			default:
				want["etag"] = true
			}
		case reorgOpMove:
			want["from"], want["to"], want["etag"] = true, true, true
		case undoOpRestore:
			want["key"], want["path"] = true, true
		case undoOpRestoreVersion:
			want["path"], want["file_id"], want["version"], want["etag"] = true, true, true, true
		default:
			return undoPlan{}, invalid("item %s: op must be trash, move, restore or restore_version", ri.ID)
		}
		if !want["if_empty"] && ri.IfEmpty != nil {
			return undoPlan{}, invalid("an undo %s item must not have %q", ri.Op, "if_empty")
		}
		var errs []error
		var etag string
		var e error
		it.Path, e = field(ri.Path, want["path"], ri.Op, "path")
		errs = append(errs, e)
		it.From, e = field(ri.From, want["from"], ri.Op, "from")
		errs = append(errs, e)
		it.To, e = field(ri.To, want["to"], ri.Op, "to")
		errs = append(errs, e)
		etag, e = text(ri.ETag, want["etag"], ri.Op, "etag", goodETag)
		errs = append(errs, e)
		it.Key, e = text(ri.Key, want["key"], ri.Op, "key", ocisclient.ValidKey)
		errs = append(errs, e)
		it.FileID, e = text(ri.FileID, want["file_id"], ri.Op, "file_id", func(s string) bool {
			_, ok := ocisclient.TrashKey(s)
			return ok && ocisclient.ValidKey(s)
		})
		errs = append(errs, e)
		it.Version, e = text(ri.Version, want["version"], ri.Op, "version", ocisclient.ValidKey)
		errs = append(errs, e)
		for _, err := range errs {
			if err != nil {
				return undoPlan{}, err
			}
		}
		if it.Version != "" {
			// oCIS restores the file the KEY names: it must be this file's
			node, _ := ocisclient.TrashKey(it.FileID)
			if !strings.HasPrefix(it.Version, node+".REV.") || len(it.Version) == len(node)+len(".REV.") {
				return undoPlan{}, invalid("item %s: the version is not one of this file", ri.ID)
			}
		}
		switch ri.Op {
		case reorgOpTrash, undoOpRestoreVersion:
			it.source = it.Path
		case reorgOpMove:
			it.source, it.target = it.From, it.To
		case undoOpRestore:
			it.target = it.Path
		}
		for _, p := range []string{it.source, it.target} {
			if p == "" {
				continue
			}
			if err := writable(p); err != nil {
				return undoPlan{}, err
			}
		}
		if it.target != "" {
			if j, ok := restores[path.Dir(it.target)]; ok {
				it.dep = j
			}
		}
		if ri.Op == undoOpRestore {
			restores[it.Path] = i
		}
		if etag != "" {
			plan.etags[it.ID] = etag
		}
		plan.Items = append(plan.Items, it)
	}
	plan.Base = commonBase(plan.Items)
	return plan, nil
}

// commonBase is the deepest folder strictly above every path of the items.
func commonBase(items []reorgItem) string {
	base := ""
	for _, it := range items {
		for _, p := range []string{it.source, it.target} {
			if p == "" {
				continue
			}
			d := path.Dir(p)
			if base == "" {
				base = d
				continue
			}
			for base != "/" && d != base && !strings.HasPrefix(d, base+"/") {
				base = path.Dir(base)
			}
		}
	}
	if base == "" {
		return "/"
	}
	return base
}

// --- the tool ---

type undo struct{ base }

// NewUndo returns files.undo.
func NewUndo() Tool {
	return undo{base{
		name:   UndoTool,
		desc:   "Undo the file changes of a finished task (made by the server, never offered to the model).",
		schema: `{"type":"object"}`, risk: RiskDestructive,
	}}
}

// Internal: never offered to the model.
func (undo) Internal() bool { return true }

// MultiRequest: one call sends a request per item.
func (undo) MultiRequest() bool { return true }

// Risk is destructive with a trash or a version restore (or arguments that
// do not parse), else write.
func (undo) Risk(raw json.RawMessage) Risk {
	var a struct {
		Items []struct {
			Op string `json:"op"`
		} `json:"items"`
	}
	if json.Unmarshal(raw, &a) != nil || len(a.Items) == 0 {
		return RiskDestructive
	}
	for _, it := range a.Items {
		if it.Op != reorgOpMove && it.Op != undoOpRestore {
			return RiskDestructive
		}
	}
	return RiskWrite
}

// UndoPreview is the preview of files.undo: the reorganize preview's shape
// (items and the before and after trees) with the undo's counts and the
// changes it leaves out (CannotUndo, added by the server's planner with
// WithCannotUndo: fixed reasons only; at most a capped list, the total in
// CannotUndoTotal).
type UndoPreview struct {
	Action          string       `json:"action"`
	Job             string       `json:"job"`
	Paths           []string     `json:"paths"`
	Detail          string       `json:"detail"`
	Base            string       `json:"base"`
	Counts          UndoCounts   `json:"counts"`
	Items           []ReorgItem  `json:"items"`
	Before          []ReorgNode  `json:"before"`
	After           []ReorgNode  `json:"after"`
	CannotUndo      []CannotUndo `json:"cannot_undo"`
	CannotUndoTotal int          `json:"cannot_undo_total"`
	// TreesOmitted: the trees would make the preview too large, so before
	// and after are empty and only the item list is shown
	TreesOmitted bool `json:"trees_omitted"`
}

// UndoCounts counts the items of an undo per op.
type UndoCounts struct {
	Trash          int `json:"trash"`
	Move           int `json:"move"`
	Restore        int `json:"restore"`
	RestoreVersion int `json:"restore_version"`
}

// CannotUndo is a change of the original job an undo leaves out, with a
// fixed reason. ID is the original item's ref, Op its op and the paths its
// paths (as the original's approved arguments name them).
type CannotUndo struct {
	ID     string `json:"id,omitempty"`
	Op     string `json:"op"`
	Path   string `json:"path,omitempty"`
	From   string `json:"from,omitempty"`
	To     string `json:"to,omitempty"`
	Reason string `json:"reason"`
}

// Fixed reasons of CannotUndo.
const (
	CannotLegacy      = "made before undo existed"
	CannotUncertain   = "the outcome of the change is uncertain"
	CannotChanged     = "it was changed since"
	CannotGone        = "it no longer exists"
	CannotTaken       = "something else is at its old path"
	CannotNotInTrash  = "it is no longer in the trash"
	CannotNoVersion   = "the earlier version was not found"
	CannotUndone      = "already undone"
	CannotUnchecked   = "it could not be checked"
	CannotTooMany     = "not in this undo (too many changes); undo the task again for it"
	CannotUnsupported = "this kind of change cannot be undone"
	// CannotRemovedAgain: the job created it and removed it again itself
	CannotRemovedAgain = "the task removed it again itself"
	// CannotFolderChanged: a folder whose contents changed since (or that
	// the task itself changed inside, which its ETag cannot tell apart)
	CannotFolderChanged = "the folder's contents changed since"
)

// MaxCannotUndo caps the CannotUndo list of a preview.
const MaxCannotUndo = 1000

// WithCannotUndo returns an undo preview with the planner's list of
// changes it leaves out (capped at MaxCannotUndo) and their total.
func WithCannotUndo(preview json.RawMessage, list []CannotUndo, total int) (json.RawMessage, error) {
	var doc UndoPreview
	if err := json.Unmarshal(preview, &doc); err != nil || doc.Action != "undo" {
		return nil, errors.New("tools: not an undo preview")
	}
	if len(list) > MaxCannotUndo {
		list = list[:MaxCannotUndo]
	}
	if list == nil {
		list = []CannotUndo{}
	}
	if total < len(list) {
		total = len(list)
	}
	// the list is cut to what fits beside the rest of the preview (total
	// still counts every entry)
	for {
		doc.CannotUndo, doc.CannotUndoTotal = list, total
		b, err := json.Marshal(doc)
		if err != nil {
			return nil, err
		}
		if len(b) <= maxPreviewBytes {
			return b, nil
		}
		if len(list) == 0 {
			return nil, errPreviewTooLarge
		}
		list = list[:len(list)*3/4]
	}
}

// Prepare checks the arguments and builds the preview. Unlike a
// reorganization it refuses nothing it finds: the planner has just checked
// every item and Execute checks it again, so a stat that fails here only
// leaves the item's kind a guess.
func (t undo) Prepare(ctx context.Context, env Env, raw json.RawMessage) (Prepared, error) {
	plan, err := parseUndo(raw)
	if err != nil {
		return Prepared{}, err
	}
	pctx, cancel := context.WithTimeout(ctx, prepareTimeout)
	defer cancel()
	return t.prepare(pctx, env, plan, raw)
}

func (t undo) prepare(ctx context.Context, env Env, plan undoPlan, raw json.RawMessage) (Prepared, error) {
	doc := UndoPreview{Action: "undo", Job: plan.Job, Paths: TargetPaths(raw), Base: plan.Base, CannotUndo: []CannotUndo{}}
	before := &treeBuilder{base: plan.Base, nodes: map[string]ReorgNode{}}
	after := &treeBuilder{base: plan.Base, nodes: map[string]ReorgNode{}}
	sc := &statCache{env: env, cache: map[string]statResult{}}
	var trash map[string]bool // trash key -> folder, listed once if needed
	listBytes := len(raw)
	for _, it := range plan.Items {
		pi := ReorgItem{ID: it.ID, Op: it.Op, Path: it.Path, From: it.From, To: it.To, Kind: "file", ETag: plan.etags[it.ID]}
		if it.IfEmpty {
			pi.Kind = "folder"
		}
		if it.source != "" {
			if e, ok, err := sc.stat(ctx, it.source); err == nil && ok {
				pi.Kind, pi.Size = kindOf(e), e.Size
				if e.Dir {
					pi.Size = 0
				}
			} else if errors.Is(err, ocisclient.ErrUnauthorized) || (err != nil && ctx.Err() != nil) {
				return Prepared{}, err
			}
		}
		if it.Op == undoOpRestore {
			if trash == nil {
				trash = map[string]bool{}
				if list, err := env.Files.ListTrash(ctx, env.Creds, env.DriveID); err == nil {
					for _, ti := range list {
						trash[ti.Key] = ti.Dir
					}
				} else if errors.Is(err, ocisclient.ErrUnauthorized) {
					return Prepared{}, err
				}
			}
			if trash[it.Key] {
				pi.Kind = "folder"
			}
		}
		switch it.Op {
		case reorgOpTrash:
			before.add(ReorgNode{Path: it.Path, Kind: pi.Kind, Item: it.ID, Op: it.Op})
			if parent := path.Dir(it.Path); below(plan.Base, parent) {
				after.add(ReorgNode{Path: parent, Kind: "folder"})
			}
			doc.Counts.Trash++
		case reorgOpMove:
			before.add(ReorgNode{Path: it.From, Kind: pi.Kind, Item: it.ID, Op: it.Op})
			if parent := path.Dir(it.To); below(plan.Base, parent) {
				before.add(ReorgNode{Path: parent, Kind: "folder"})
			}
			if parent := path.Dir(it.From); below(plan.Base, parent) {
				after.add(ReorgNode{Path: parent, Kind: "folder"})
			}
			after.add(ReorgNode{Path: it.To, Kind: pi.Kind, Item: it.ID, Op: it.Op})
			doc.Counts.Move++
		case undoOpRestore:
			if parent := path.Dir(it.Path); below(plan.Base, parent) {
				before.add(ReorgNode{Path: parent, Kind: "folder"})
			}
			after.add(ReorgNode{Path: it.Path, Kind: pi.Kind, Item: it.ID, Op: it.Op})
			doc.Counts.Restore++
		case undoOpRestoreVersion:
			before.add(ReorgNode{Path: it.Path, Kind: pi.Kind, Item: it.ID, Op: it.Op})
			after.add(ReorgNode{Path: it.Path, Kind: pi.Kind, Item: it.ID, Op: it.Op})
			doc.Counts.RestoreVersion++
		}
		listBytes += len(pi.ETag) + nodeOverhead
		if !doc.TreesOmitted && listBytes+before.bytes+after.bytes > maxUndoTreeBytes {
			// a plan within the argument limit always gets a preview: the
			// list of items alone fits
			doc.TreesOmitted = true
		}
		doc.Items = append(doc.Items, pi)
	}
	dropTrashed(after, plan.Items)
	doc.Before, doc.After = before.list(), after.list()
	if doc.TreesOmitted {
		doc.Before, doc.After = []ReorgNode{}, []ReorgNode{}
	}
	doc.Detail = fmt.Sprintf("moves %d items back, restores %d items from the trash, restores the earlier version of %d files "+
		"and moves %d items to the trash, in order; an item changed since is skipped, and a folder is moved to the trash only if it is empty",
		doc.Counts.Move, doc.Counts.Restore, doc.Counts.RestoreVersion, doc.Counts.Trash)
	b, err := json.Marshal(doc)
	if err != nil {
		return Prepared{}, err
	}
	if len(b) > maxUndoTreeBytes && !doc.TreesOmitted {
		doc.TreesOmitted, doc.Before, doc.After = true, []ReorgNode{}, []ReorgNode{}
		if b, err = json.Marshal(doc); err != nil {
			return Prepared{}, err
		}
	}
	if len(b) > maxPreviewBytes {
		return Prepared{}, errPreviewTooLarge // not for arguments within MaxUndoArgsBytes
	}
	return Prepared{Preview: b}, nil
}

// dropTrashed removes the folders on the way that the undo moves to the
// trash from the after tree (a source's parent is added there as an
// unchanged folder), unless an item of the after tree lies at or below one.
func dropTrashed(after *treeBuilder, items []reorgItem) {
	for _, it := range items {
		if it.Op != reorgOpTrash {
			continue
		}
		inside := func(p string) bool { return p == it.Path || strings.HasPrefix(p, it.Path+"/") }
		keep := false
		for p, n := range after.nodes {
			if inside(p) && n.Item != "" {
				keep = true
				break
			}
		}
		if keep {
			continue
		}
		for p := range after.nodes {
			if inside(p) {
				delete(after.nodes, p)
			}
		}
	}
}

// Execute runs the items in order on the reorganize batch (runItems: the
// same stop checks, guard, suspension, prior records and resume rules).
func (t undo) Execute(ctx context.Context, env Env, raw json.RawMessage, info ExecInfo) (Result, error) {
	plan, err := parseUndo(raw)
	if err != nil {
		return Result{}, err
	}
	return runItems(ctx, env, plan.reorgPlan, plan.etags, info)
}

// Reconcile checks every item after a crash (reconcileItems).
func (t undo) Reconcile(ctx context.Context, env Env, raw json.RawMessage, _ ExecInfo) (Reconciled, error) {
	plan, err := parseUndo(raw)
	if err != nil {
		return Reconciled{}, err
	}
	return reconcileItems(ctx, env, plan.reorgPlan, plan.etags)
}

// ItemIDs returns the item ids of valid arguments, in order.
func (undo) ItemIDs(raw json.RawMessage) ([]string, error) {
	plan, err := parseUndo(raw)
	if err != nil {
		return nil, err
	}
	return planIDs(plan.reorgPlan), nil
}

// Subset keeps exactly the items with these ids (subsetItems); a kept
// item whose parent folder is restored by an item not kept is
// ErrInconsistentSelection.
func (undo) Subset(raw json.RawMessage, ids []string) (json.RawMessage, error) {
	plan, err := parseUndo(raw)
	if err != nil {
		return nil, err
	}
	return subsetItems(raw, plan.reorgPlan, ids)
}

// --- the undo ops on the batch ---

// applyTrashEmpty trashes a folder the job created if it is empty now.
func (r reorgRun) applyTrashEmpty(ctx context.Context, it reorgItem, rec *ItemRecord, sent *bool) error {
	e, ok, err := r.stat(ctx, it.Path)
	switch {
	case err != nil:
		return err
	case !ok && r.resume:
		rec.Status, rec.Reason, rec.Observed = ItemDone, reasonItemTrashGone, true
		return nil
	case !ok:
		rec.Status, rec.Reason = ItemSkipped, reasonItemTrashGone
		return nil
	case !e.Dir:
		rec.Status, rec.Reason = ItemSkipped, reasonItemNotAFolder
		return nil
	}
	children, err := r.env.Files.List(ctx, r.env.Creds, r.env.DriveID, it.Path)
	switch {
	case err == nil:
	case errors.Is(err, ocisclient.ErrForbidden):
		return itemFail(reasonItemForbidden)
	case errors.Is(err, ocisclient.ErrNotFound) && r.resume:
		rec.Status, rec.Reason, rec.Observed = ItemDone, reasonItemTrashGone, true
		return nil
	case errors.Is(err, ocisclient.ErrNotFound):
		rec.Status, rec.Reason = ItemSkipped, reasonItemTrashGone
		return nil
	default:
		return fmt.Errorf("tools: list: %w", err)
	}
	if len(children) > 0 {
		rec.Status, rec.Reason = ItemSkipped, reasonItemNotEmpty
		return nil
	}
	if err := r.guard(ctx, sent); err != nil {
		return err
	}
	switch err := r.env.Files.Delete(ctx, r.env.Creds, r.env.DriveID, it.Path); {
	case err == nil:
		r.changed()
		rec.Status = ItemDone
	case errors.Is(err, ocisclient.ErrNotFound) && r.resume:
		rec.Status, rec.Reason, rec.Observed = ItemDone, reasonItemTrashGone, true
	case errors.Is(err, ocisclient.ErrNotFound):
		rec.Status, rec.Reason = ItemSkipped, reasonItemTrashGone
	case errors.Is(err, ocisclient.ErrForbidden):
		rec.Status, rec.Reason = ItemFailed, reasonItemForbidden
	default:
		return err
	}
	return nil
}

// restored reports whether the item at p is the trash item key (a restored
// item keeps its file id, whose node id is the key).
func restored(e ocisclient.Entry, key string) bool {
	k, ok := ocisclient.TrashKey(e.ID)
	return ok && k == key
}

// applyRestore restores a trash item to its path if the path is free.
func (r reorgRun) applyRestore(ctx context.Context, it reorgItem, rec *ItemRecord, sent *bool) error {
	taken := func(e ocisclient.Entry) {
		if r.resume && restored(e, it.Key) {
			// a late request of an earlier attempt landed
			rec.Status, rec.Reason, rec.Observed, rec.ETagAfter = ItemDone, reasonItemAlready, true, e.ETag
			return
		}
		rec.Status, rec.Reason = ItemFailed, reasonItemDestExists
	}
	if e, ok, err := r.stat(ctx, it.Path); err != nil {
		return err
	} else if ok {
		taken(e)
		return nil
	}
	if err := r.guard(ctx, sent); err != nil {
		return err
	}
	err := r.env.Files.RestoreTrash(ctx, r.env.Creds, r.env.DriveID, it.Key, it.Path)
	switch {
	case err == nil:
		r.changed()
		rec.Status = ItemDone
		if e, ok, err := r.statMaybe(ctx, it.Path); err == nil && ok {
			rec.ETagAfter = e.ETag
		}
		return nil
	case errors.Is(err, ocisclient.ErrExists), errors.Is(err, ocisclient.ErrNotFound) && r.resume:
		// taken meanwhile, or (on a resume) the key consumed: by whom?
		e, ok, serr := r.stat(ctx, it.Path)
		switch {
		case serr != nil:
			return afterRefusal(serr)
		case ok:
			taken(e)
		case errors.Is(err, ocisclient.ErrExists):
			return errPathChanged
		default:
			rec.Status, rec.Reason = ItemSkipped, reasonItemNotInTrash
		}
		return nil
	case errors.Is(err, ocisclient.ErrNotFound):
		rec.Status, rec.Reason = ItemSkipped, reasonItemNotInTrash
	case errors.Is(err, ocisclient.ErrNoParent):
		rec.Status, rec.Reason = ItemFailed, reasonItemNoParent
	case errors.Is(err, ocisclient.ErrForbidden):
		rec.Status, rec.Reason = ItemFailed, reasonItemForbidden
	case errors.Is(err, ocisclient.ErrInvalidPath):
		rec.Status, rec.Reason = ItemFailed, reasonItemRefused
	default:
		return err
	}
	return nil
}

// versionGone reports whether the version key left the file's list (a
// restore consumes it). A failed lookup is an error.
func (r reorgRun) versionGone(ctx context.Context, it reorgItem) (bool, error) {
	if err := r.spend(); err != nil {
		return false, err
	}
	vs, err := r.env.Files.ListVersions(ctx, r.env.Creds, r.env.DriveID, it.FileID)
	if errors.Is(err, ocisclient.ErrNotFound) {
		return false, itemFail(reasonItemGone)
	}
	if err != nil {
		return false, fmt.Errorf("tools: list versions: %w", err)
	}
	for _, v := range vs {
		if v.Key == it.Version {
			return false, nil
		}
	}
	return true, nil
}

// applyRestoreVersion restores the version an overwrite superseded if the
// file still has the bound ETag (RestoreVersion checks id and ETag again
// right before its COPY).
func (r reorgRun) applyRestoreVersion(ctx context.Context, it reorgItem, rec *ItemRecord, sent *bool) error {
	e, ok, err := r.stat(ctx, it.Path)
	switch {
	case err != nil:
		return err
	case !ok:
		rec.Status, rec.Reason = ItemSkipped, reasonItemGone
		return nil
	case e.Dir || e.ID != it.FileID:
		rec.Status, rec.Reason = ItemSkipped, reasonItemRestoreTaken
		return nil
	case e.ETag != rec.ETagBefore:
		if r.resume {
			// an earlier attempt's restore moved the ETag and consumed the key
			gone, err := r.versionGone(ctx, it)
			if err != nil {
				return err
			}
			if gone {
				rec.Status, rec.Reason, rec.Observed, rec.ETagAfter = ItemDone, reasonItemAlready, true, e.ETag
				return nil
			}
		}
		rec.Status, rec.Reason = ItemSkipped, reasonItemChanged
		return nil
	}
	if err := r.guard(ctx, sent); err != nil {
		return err
	}
	err = r.env.Files.RestoreVersion(ctx, r.env.Creds, r.env.DriveID, it.Path, it.FileID, it.Version, rec.ETagBefore)
	var status *ocisclient.StatusError
	switch {
	case err == nil, errors.Is(err, ocisclient.ErrRestoreUnconfirmed):
		// restored (an unconfirmed restore definitely happened)
		r.changed()
		rec.Status = ItemDone
		if e, ok, err := r.statMaybe(ctx, it.Path); err == nil && ok {
			rec.ETagAfter = e.ETag
		}
	case errors.Is(err, ocisclient.ErrPrecondition):
		// changed between the two stats: nothing was sent
		rec.Status, rec.Reason = ItemSkipped, reasonItemChanged
	case errors.Is(err, ocisclient.ErrNotFound):
		rec.Status, rec.Reason = ItemSkipped, reasonItemGone
	case errors.Is(err, ocisclient.ErrForbidden):
		rec.Status, rec.Reason = ItemFailed, reasonItemForbidden
	case errors.Is(err, ocisclient.ErrInvalidPath), errors.Is(err, ocisclient.ErrInvalid):
		rec.Status, rec.Reason = ItemFailed, reasonItemRefused
	case errors.As(err, &status) && status.Status == 500 && !errors.Is(err, ocisclient.ErrOutcomeUnknown):
		// the measured definite answer for an unknown or consumed key
		rec.Status, rec.Reason = ItemFailed, reasonItemNoVersion
	default:
		return err
	}
	return nil
}

// checkTrashEmpty: a folder that is gone is done, one still there not yet.
func (r reorgRun) checkTrashEmpty(ctx context.Context, it reorgItem) (string, string, string, error) {
	e, ok, err := r.statMaybe(ctx, it.Path)
	switch {
	case err != nil:
		return "", "", "", err
	case !ok:
		return ItemDone, "", "", nil
	case !e.Dir:
		return ItemSkipped, reasonItemNotAFolder, "", nil
	}
	return "", "", "", nil
}

// checkRestore: the trash item at its path is done, a different item there
// failed, nothing there not yet.
func (r reorgRun) checkRestore(ctx context.Context, it reorgItem) (string, string, string, error) {
	e, ok, err := r.statMaybe(ctx, it.Path)
	switch {
	case err != nil:
		return "", "", "", err
	case ok && restored(e, it.Key):
		return ItemDone, "", e.ETag, nil
	case ok:
		return ItemFailed, reasonItemDestExists, "", nil
	}
	return "", "", "", nil
}

// checkRestoreVersion: the bound ETag still there is not yet; a consumed
// key is done; anything else changed.
func (r reorgRun) checkRestoreVersion(ctx context.Context, it reorgItem, before string) (string, string, string, error) {
	e, ok, err := r.statMaybe(ctx, it.Path)
	switch {
	case err != nil:
		return "", "", "", err
	case !ok:
		return ItemSkipped, reasonItemGone, "", nil
	case e.Dir || e.ID != it.FileID:
		return ItemSkipped, reasonItemRestoreTaken, "", nil
	case e.ETag == before:
		return "", "", "", nil
	}
	gone, err := r.versionGone(ctx, it)
	if err != nil {
		return "", "", "", err
	}
	if gone {
		return ItemDone, "", e.ETag, nil
	}
	return ItemSkipped, reasonItemChanged, "", nil
}

// the shapes the executor relies on
var (
	_ Subsetter  = undo{}
	_ Reconciler = undo{}
)
