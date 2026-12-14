package approvals

import (
	"context"
	"errors"
	"fmt"

	"github.com/owncloud/ocis-agent/backend/internal/audit"
	"github.com/owncloud/ocis-agent/backend/internal/store"
	"github.com/owncloud/ocis-agent/backend/internal/tools"
)

// ErrJobEnded means the approval's job is already finished (cancelled, failed
// or succeeded), so a decision would be meaningless.
var ErrJobEnded = errors.New("approvals: the job has ended; the approval can no longer be decided")

// DecisionItem is the user's decision on one approval. ArgsHash must be the
// hash the user was shown; a mismatch means the approval changed and the
// client must reload.
//
// Partial approves only the items with the ids in Items (for tools that
// implement tools.Subsetter): ArgsHash still binds the decision to the
// whole proposal the user saw, and the subset, its hash and its key are
// built through the tool and stored beside it. A partial decision must be
// approved; no items is a rejection, every item a plain approval.
type DecisionItem struct {
	ApprovalID string
	Decision   store.ApprovalState // approved or rejected
	ArgsHash   string
	Partial    bool
	Items      []string
}

// Decide records the user's decisions in one transaction: for every item it
// loads the approval, refuses if its job has ended, lets the store check
// ownership, state, expiry and the arguments hash, and audits the decision;
// afterwards each affected job is resumed if nothing is pending any more. If
// any item fails, none is applied. Only a request authenticated with the
// user's OIDC token may call this.
func (g *Gate) Decide(ctx context.Context, userID, decidedBy string, items []DecisionItem) ([]store.Approval, error) {
	if len(items) == 0 {
		return nil, store.Invalid("no decisions given")
	}
	if decidedBy == "" {
		return nil, store.Invalid("decidedBy is required")
	}
	for _, it := range items {
		if it.Decision != store.ApprovalApproved && it.Decision != store.ApprovalRejected {
			return nil, store.Invalid("a decision must be approved or rejected")
		}
	}
	var out []store.Approval
	var tampered *store.Approval // the approval whose stored arguments failed verification
	err := g.st.InTx(ctx, func(tx store.Tx) error {
		out, tampered = out[:0], nil
		seen := map[string]bool{}
		var jobs []string
		for _, it := range items {
			cur, err := tx.GetApproval(userID, it.ApprovalID)
			if err != nil {
				return err
			}
			job, err := tx.GetJob(userID, cur.JobID)
			if err != nil {
				return err
			}
			if job.State.Terminal() {
				return ErrJobEnded
			}
			a, detail, err := g.decideOne(tx, userID, decidedBy, cur, it)
			if errors.Is(err, ErrTampered) {
				tampered = &cur
			}
			if err != nil {
				return err
			}
			if err := g.event(tx, audit.Event{
				UserID: userID, JobID: a.JobID, Kind: audit.KindApprovalDecided, Tool: a.Tool, Risk: a.Risk,
				ArgsHash: a.ArgsHash, Cred: "oidc", Outcome: string(a.State), Detail: detail,
			}); err != nil {
				return err
			}
			out = append(out, a)
			if !seen[a.JobID] {
				seen[a.JobID] = true
				jobs = append(jobs, a.JobID)
			}
		}
		for _, j := range jobs {
			if _, err := tx.ResumeJobIfSettled(userID, j); err != nil {
				return err
			}
		}
		return nil
	})
	if tampered != nil {
		// nothing was decided; record the refusal like the runner does
		if aerr := g.st.InTx(context.WithoutCancel(ctx), func(tx store.Tx) error {
			return g.event(tx, audit.Event{
				UserID: userID, JobID: tampered.JobID, Kind: audit.KindTampered, Tool: tampered.Tool, Risk: tampered.Risk,
				Cred: "oidc", Outcome: "refused", Detail: "approval=" + tampered.ID,
			})
		}); aerr != nil {
			return nil, errors.Join(err, fmt.Errorf("approvals: audit tampered: %w", aerr))
		}
	}
	if err != nil {
		return nil, err
	}
	return out, nil
}

// decideOne records one decision in tx and returns the approval and the
// detail of its audit event. A partial decision builds the subset through
// the tool (pure, no I/O) from the stored arguments.
func (g *Gate) decideOne(tx store.Tx, userID, decidedBy string, cur store.Approval, it DecisionItem) (store.Approval, string, error) {
	detail := "approval=" + cur.ID
	if !it.Partial {
		a, err := tx.DecideApproval(userID, it.ApprovalID, it.Decision, decidedBy, it.ArgsHash)
		return a, detail, err
	}
	// first the errors of a plain decision (the store's state and expiry
	// checks, with its clock), so a decided or expired approval answers as
	// documented whatever the request names
	if err := tx.ApprovalDecidable(userID, it.ApprovalID); err != nil {
		return store.Approval{}, "", err
	}
	if it.Decision != store.ApprovalApproved {
		return store.Approval{}, "", store.Invalid("only an approval can name items")
	}
	tool, ok := g.reg.Get(cur.Tool)
	if !ok {
		return store.Approval{}, "", store.Invalid("this action cannot be approved in part")
	}
	if _, ok := tool.(tools.Subsetter); !ok {
		return store.Approval{}, "", store.Invalid("this action cannot be approved in part")
	}
	if cur.ArgsHash != it.ArgsHash {
		// before parsing anything: the store reports a stale hash
		a, err := tx.DecideApproval(userID, it.ApprovalID, it.Decision, decidedBy, it.ArgsHash)
		return a, detail, err
	}
	// the stored arguments must be the ones hashed and keyed at request
	// time, as Run checks before executing: a subset of anything else is
	// never built
	if h, err := tools.ArgsHash(cur.Args); err != nil || h != cur.ArgsHash {
		return store.Approval{}, "", fmt.Errorf("%w: arguments hash", ErrTampered)
	}
	if tools.IdemKey(cur.JobID, cur.CallID, cur.ArgsHash) != cur.IdemKey {
		return store.Approval{}, "", fmt.Errorf("%w: idempotency key", ErrTampered)
	}
	all, err := tool.(tools.Subsetter).ItemIDs(cur.Args)
	if err != nil {
		return store.Approval{}, "", fmt.Errorf("%w: the stored arguments have no valid items", ErrTampered)
	}
	if len(it.Items) == 0 {
		// nothing ticked: the user rejected the whole proposal
		a, err := tx.DecideApproval(userID, it.ApprovalID, store.ApprovalRejected, decidedBy, it.ArgsHash)
		return a, detail + fmt.Sprintf(" approved_items=0 unticked_items=%d", len(all)), err
	}
	sub, err := tools.SubsetCall(tool, cur.JobID, cur.CallID, cur.Args, it.Items)
	switch {
	case errors.Is(err, tools.ErrInconsistentSelection):
		return store.Approval{}, "", err
	case err != nil:
		return store.Approval{}, "", store.Invalid("the selection of items is invalid")
	}
	detail += fmt.Sprintf(" approved_items=%d unticked_items=%d", sub.Approved, sub.Total-sub.Approved)
	if sub.Approved == sub.Total {
		a, err := tx.DecideApproval(userID, it.ApprovalID, store.ApprovalApproved, decidedBy, it.ArgsHash)
		return a, detail, err
	}
	a, err := tx.DecideApprovalSubset(userID, it.ApprovalID, decidedBy, it.ArgsHash, store.ApprovedSubset{
		Args: sub.Args, ArgsHash: sub.ArgsHash, IdemKey: sub.IdemKey,
	})
	return a, detail + " approved_hash=" + sub.ArgsHash, err
}

// Acknowledge records that the user checked the uncertain outcome of an
// approval (store.Approval.OutcomeUncertain) and audits it in the same
// transaction (job and approval ids and the tool, never arguments). The
// state does not change and nothing is woken or executed; a second
// acknowledgement returns the stored one and audits nothing.
// store.ErrConflict if the outcome is not uncertain. Only a request
// authenticated with the user's OIDC token may call this.
func (g *Gate) Acknowledge(ctx context.Context, userID, approvalID, by string) (store.Approval, error) {
	if by == "" {
		return store.Approval{}, store.Invalid("the acknowledging user is required")
	}
	var out store.Approval
	err := g.st.InTx(ctx, func(tx store.Tx) error {
		a, changed, err := tx.AcknowledgeApproval(userID, approvalID, by)
		if err != nil {
			return err
		}
		out = a
		if !changed {
			return nil
		}
		return g.event(tx, audit.Event{
			UserID: userID, JobID: a.JobID, Kind: audit.KindApprovalAcknowledged, Tool: a.Tool, Cred: "oidc",
			Detail: "approval=" + a.ID,
		})
	})
	if err != nil {
		return store.Approval{}, err
	}
	return out, nil
}

// ExpireAndResume expires every pending approval past its deadline, audits
// each, and wakes the jobs that were waiting for them, all in one
// transaction (the refs are returned only once, so a split would strand the
// job). It returns how many approvals expired. The scheduler calls it
// periodically.
func (g *Gate) ExpireAndResume(ctx context.Context) (int, error) {
	n := 0
	err := g.st.InTx(ctx, func(tx store.Tx) error {
		refs, err := tx.ExpireApprovals()
		if err != nil {
			return err
		}
		n = len(refs)
		type key struct{ user, job string }
		seen := map[key]bool{}
		var order []key
		for _, r := range refs {
			if err := g.event(tx, audit.Event{
				UserID: r.UserID, JobID: r.JobID, Kind: audit.KindApprovalExpired, Outcome: "expired", Detail: "approval=" + r.ID,
			}); err != nil {
				return err
			}
			k := key{r.UserID, r.JobID}
			if !seen[k] {
				seen[k] = true
				order = append(order, k)
			}
		}
		for _, k := range order {
			if _, err := tx.ResumeJobIfSettled(k.user, k.job); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return n, nil
}
