package tools

import (
	"encoding/json"
	"fmt"
)

// Subsetter is implemented by tools whose calls consist of items the user
// may approve in part (files.reorganize). Both methods are pure.
type Subsetter interface {
	// Subset returns the canonical arguments that keep exactly the items
	// with these ids, in their original order. ErrInvalidArgs for unknown,
	// duplicate or no ids; ErrInconsistentSelection for a selection that
	// keeps an item depending on one it leaves out.
	Subset(args json.RawMessage, ids []string) (json.RawMessage, error)
	// ItemIDs returns the item ids of the arguments, in order.
	ItemIDs(args json.RawMessage) ([]string, error)
}

// Subset is a partly approved call: the arguments that execute, their hash
// and idempotency key, and how many of the call's items they keep.
type Subset struct {
	Args     json.RawMessage
	ArgsHash string
	IdemKey  string
	Approved int
	Total    int
}

// SubsetCall builds the subset of a call's (canonical) arguments for these
// item ids through the tool, canonicalises it again and computes its hash
// and its idempotency key (job id, call id, subset hash). A selection of
// every item returns the original arguments and hash.
func SubsetCall(t Tool, jobID, callID string, args json.RawMessage, ids []string) (Subset, error) {
	s, ok := t.(Subsetter)
	if !ok {
		return Subset{}, invalid("this action cannot be approved in part")
	}
	all, err := s.ItemIDs(args)
	if err != nil {
		return Subset{}, err
	}
	sub, err := s.Subset(args, ids)
	if err != nil {
		return Subset{}, err
	}
	canon, err := Canonicalize(sub)
	if err != nil {
		return Subset{}, err
	}
	hash, err := ArgsHash(canon)
	if err != nil {
		return Subset{}, err
	}
	return Subset{Args: canon, ArgsHash: hash, IdemKey: IdemKey(jobID, callID, hash), Approved: len(ids), Total: len(all)}, nil
}

// VerifySubset checks a stored partial approval before it executes: the
// subset must be exactly what SubsetCall builds from the original
// arguments for the subset's own item ids (so it keeps only original items,
// unchanged and in order), and its hash and key must be its own.
func VerifySubset(t Tool, jobID, callID string, args, subset json.RawMessage, subsetHash, subsetKey string) error {
	s, ok := t.(Subsetter)
	if !ok {
		return fmt.Errorf("tools: %s cannot be approved in part", t.Name())
	}
	ids, err := s.ItemIDs(subset)
	if err != nil {
		return fmt.Errorf("tools: the subset is invalid: %w", err)
	}
	want, err := SubsetCall(t, jobID, callID, args, ids)
	if err != nil {
		return fmt.Errorf("tools: the subset does not fit the arguments: %w", err)
	}
	if string(want.Args) != string(subset) || want.ArgsHash != subsetHash || want.IdemKey != subsetKey {
		return fmt.Errorf("tools: the subset does not match the arguments, its hash or its key")
	}
	if want.Approved == want.Total {
		return fmt.Errorf("tools: a subset must leave out at least one item")
	}
	return nil
}

// LeftOut returns a fixed note for the model about a partial approval: how
// many items the user approved and the ids of those left out (ids only,
// cut after about 300 bytes). It is empty when the tool has no items or
// nothing was left out.
func LeftOut(t Tool, args, subset json.RawMessage) string {
	s, ok := t.(Subsetter)
	if !ok {
		return ""
	}
	all, err := s.ItemIDs(args)
	if err != nil {
		return ""
	}
	kept, err := s.ItemIDs(subset)
	if err != nil {
		return ""
	}
	in := make(map[string]bool, len(kept))
	for _, id := range kept {
		in[id] = true
	}
	var out []string
	for _, id := range all {
		if !in[id] {
			out = append(out, id)
		}
	}
	if len(out) == 0 {
		return ""
	}
	if len(out) == 1 {
		return fmt.Sprintf("the user approved %d of %d items; item %s was left out and not run", len(kept), len(all), out[0])
	}
	return fmt.Sprintf("the user approved %d of %d items; items %s were left out and not run", len(kept), len(all), idList(out))
}
