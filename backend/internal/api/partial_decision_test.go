package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/owncloud/ocis-agent/backend/internal/store"
	"github.com/owncloud/ocis-agent/backend/internal/tools"
)

const reorgArgs = `{"base":"/D","items":[{"id":"1","op":"mkdir","path":"/D/New"},{"from":"/D/a.txt","id":"2","op":"move","to":"/D/New/a.txt"},{"id":"3","op":"trash","path":"/D/c.txt"}]}`

// reorgApproval stores a pending files.reorganize approval.
func (s *stack) reorgApproval(t *testing.T, user string) store.Approval {
	t.Helper()
	c := s.startJob(t, user, "chat", "tidy")
	return s.requestApprovalsWith(t, c, func(a *store.Approval) {
		a.Tool, a.Risk = "files.reorganize", store.RiskDestructive
		a.TargetETag = `{"2":"\"e2\"","3":"\"e3\""}`
		// hashed and keyed as the gate does (a partial decision checks them)
		h, err := tools.ArgsHash(a.Args)
		if err != nil {
			t.Fatal(err)
		}
		a.ArgsHash, a.IdemKey = h, tools.IdemKey(a.JobID, a.CallID, h)
	}, reorgArgs)[0]
}

func partialDoc(hash string, items ...string) string {
	b, _ := json.Marshal(items)
	if items == nil {
		b = []byte("[]")
	}
	return fmt.Sprintf(`{"decision":"approve","args_hash":%q,"items":%s}`, hash, b)
}

func TestDecisionWithItemsApprovesASubset(t *testing.T) {
	s := newWorkStack(t)
	a := s.reorgApproval(t, einsteinID)
	w0 := s.wakes()
	rec := s.decide("einstein", a.ID, partialDoc(a.ArgsHash, "3", "1"))
	if rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	m := decode(t, rec)
	wantKeys(t, m, approvalKeys...)
	sub, err := tools.SubsetCall(tools.NewReorganize(), a.JobID, a.CallID, a.Args, []string{"1", "3"})
	if err != nil {
		t.Fatal(err)
	}
	got, _ := json.Marshal(m["approved_args"])
	if m["state"] != "approved" || string(got) != string(sub.Args) || m["approved_args_hash"] != sub.ArgsHash || m["args_hash"] != a.ArgsHash {
		t.Fatalf("view = %v", m)
	}
	stored := s.approval(t, einsteinID, a.ID)
	if !stored.Partial() || stored.ApprovedIdemKey != sub.IdemKey || string(stored.Args) != reorgArgs {
		t.Fatalf("stored = %+v", stored)
	}
	if s.wakes() != w0+1 {
		t.Error("a partial approval must wake the queue")
	}
	ev := s.auditKind(t, einsteinID, "approval_decided")
	if len(ev) != 1 || ev[0].Detail != "approval="+a.ID+" approved_items=2 unticked_items=1 approved_hash="+sub.ArgsHash {
		t.Fatalf("audit = %+v", ev)
	}
}

func TestDecisionWithItemsRefusesAnInconsistentSelection(t *testing.T) {
	s := newWorkStack(t)
	a := s.reorgApproval(t, einsteinID)
	wantError(t, s.decide("einstein", a.ID, partialDoc(a.ArgsHash, "2", "3")), http.StatusConflict, "inconsistent_selection")
	if got := s.approval(t, einsteinID, a.ID); got.State != store.ApprovalPending || got.Partial() {
		t.Fatalf("stored = %+v", got)
	}
	if len(s.auditKind(t, einsteinID, "approval_decided")) != 0 {
		t.Fatal("a refused selection was audited as a decision")
	}
}

func TestDecisionWithNoItemsIsARejection(t *testing.T) {
	s := newWorkStack(t)
	a := s.reorgApproval(t, einsteinID)
	rec := s.decide("einstein", a.ID, partialDoc(a.ArgsHash))
	if rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	if m := decode(t, rec); m["state"] != "rejected" || m["approved_args"] != nil {
		t.Fatalf("view = %v", m)
	}
}

func TestDecisionItemsRefusals(t *testing.T) {
	s := newWorkStack(t)
	a := s.reorgApproval(t, einsteinID)
	c := s.startJob(t, einsteinID, "chat", "w")
	plain := s.requestApprovals(t, c, `{"n":1}`)[0]
	many := make([]string, 501)
	for i := range many {
		many[i] = fmt.Sprint(i)
	}
	for name, body := range map[string]string{
		"with a rejection": fmt.Sprintf(`{"decision":"reject","args_hash":%q,"items":["1"]}`, a.ArgsHash),
		"an unknown id":    partialDoc(a.ArgsHash, "1", "9"),
		"a duplicate id":   partialDoc(a.ArgsHash, "1", "1"),
		"not an array":     fmt.Sprintf(`{"decision":"approve","args_hash":%q,"items":"1"}`, a.ArgsHash),
		"not strings":      fmt.Sprintf(`{"decision":"approve","args_hash":%q,"items":[1]}`, a.ArgsHash),
		"too many":         partialDoc(a.ArgsHash, many...),
	} {
		wantError(t, s.decide("einstein", a.ID, body), http.StatusBadRequest, "invalid_request")
		_ = name
	}
	wantError(t, s.decide("einstein", plain.ID, partialDoc(plain.ArgsHash, "1")), http.StatusBadRequest, "invalid_request")
	wantError(t, s.decide("einstein", a.ID, partialDoc("sha256:stale", "1")), http.StatusConflict, "stale_arguments")
	for _, x := range []store.Approval{a, plain} {
		if got := s.approval(t, einsteinID, x.ID); got.State != store.ApprovalPending {
			t.Fatalf("%s = %s", x.ID, got.State)
		}
	}
}

// "items": null is no selection: a plain decision of the whole call.
func TestDecisionItemsNullIsAPlainDecision(t *testing.T) {
	s := newWorkStack(t)
	a := s.reorgApproval(t, einsteinID)
	b := s.reorgApproval(t, marieID)
	rec := s.decide("einstein", a.ID, fmt.Sprintf(`{"decision":"approve","args_hash":%q,"items":null}`, a.ArgsHash))
	if rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	if got := s.approval(t, einsteinID, a.ID); got.State != store.ApprovalApproved || got.Partial() {
		t.Fatalf("stored = %+v", got)
	}
	rec = s.as("marie", http.MethodPost, bulkPath, fmt.Sprintf(`{"decision":"reject","items":[{"id":%q,"args_hash":%q,"items":null}]}`, b.ID, b.ArgsHash))
	if rec.Code != http.StatusOK {
		t.Fatalf("bulk %d %s", rec.Code, rec.Body.String())
	}
	if got := s.approval(t, marieID, b.ID); got.State != store.ApprovalRejected {
		t.Fatalf("bulk stored = %+v", got)
	}
}

func TestBulkDecisionWithItems(t *testing.T) {
	s := newWorkStack(t)
	a := s.reorgApproval(t, einsteinID)
	b := s.reorgApproval(t, marieID)
	body := fmt.Sprintf(`{"decision":"approve","items":[{"id":%q,"args_hash":%q,"items":["1","2"]}]}`, a.ID, a.ArgsHash)
	rec := s.as("einstein", http.MethodPost, bulkPath, body)
	if rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	if got := s.approval(t, einsteinID, a.ID); !got.Partial() || strings.Contains(string(got.ApprovedArgs), "trash") {
		t.Fatalf("stored = %+v", got)
	}
	bad := fmt.Sprintf(`{"decision":"approve","items":[{"id":%q,"args_hash":%q,"items":["3","2"]}]}`, b.ID, b.ArgsHash)
	wantError(t, s.as("marie", http.MethodPost, bulkPath, bad), http.StatusConflict, "inconsistent_selection")
}

func TestOutcomeViewCarriesTheItemRecords(t *testing.T) {
	s := newWorkStack(t)
	a := s.reorgApproval(t, einsteinID)
	s.decideInStore(t, a, store.ApprovalApproved)
	s.settle(t, a, store.ApprovalUnknown, `{"outcome":"unknown","reason":"verify","result":{"summary":"s","items":[`+
		`{"id":"2","op":"move","from":"/D/a.txt","to":"/D/New/a.txt","etag_before":"\"e2\"","etag_after":"\"e2\"","status":"done"},`+
		`{"id":"3","op":"trash","path":"/D/c.txt","etag_before":"\"e3\"","status":"unknown","reason":"r"}]}}`)
	m := s.getApproval(t, "einstein", a.ID)
	out := m["outcome"].(map[string]any)
	raw, _ := json.Marshal(out["items"])
	var items []store.OutcomeItem
	if err := json.Unmarshal(raw, &items); err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 || !reflect.DeepEqual(items[0], store.OutcomeItem{ID: "2", Op: "move", From: "/D/a.txt", To: "/D/New/a.txt", ETagBefore: `"e2"`, ETagAfter: `"e2"`, Status: "done"}) ||
		!reflect.DeepEqual(items[1], store.OutcomeItem{ID: "3", Op: "trash", Path: "/D/c.txt", ETagBefore: `"e3"`, Status: "unknown", Reason: "r"}) {
		t.Fatalf("items = %+v", items)
	}
	if out["state"] != "unknown" || m["needs_verification"] != true {
		t.Fatalf("outcome = %v", out)
	}
}

// A stopped batch is done but marked stopped; other outcomes carry no flag.
func TestOutcomeViewMarksAStoppedBatch(t *testing.T) {
	s := newWorkStack(t)
	a := s.reorgApproval(t, einsteinID)
	s.decideInStore(t, a, store.ApprovalApproved)
	s.settle(t, a, store.ApprovalExecuted, `{"outcome":"done","stopped":true,"reason":"the job was stopped before every item ran; the items not run were not started",`+
		`"result":{"summary":"reorganized: 1 of 2 items done","items":[{"id":"1","op":"mkdir","path":"/D/New","status":"done"},`+
		`{"id":"2","op":"move","from":"/D/a.txt","to":"/D/New/a.txt","status":"skipped","reason":"not run: the job was stopped before this item"}]}}`)
	out := s.getApproval(t, "einstein", a.ID)["outcome"].(map[string]any)
	if out["state"] != "done" || out["stopped"] != true {
		t.Fatalf("outcome = %v", out)
	}
	b := s.reorgApproval(t, marieID)
	s.decideInStore(t, b, store.ApprovalApproved)
	s.settle(t, b, store.ApprovalExecuted, `{"outcome":"done","result":{"summary":"s"}}`)
	if out := s.getApproval(t, "marie", b.ID)["outcome"].(map[string]any); out["stopped"] != nil {
		t.Fatalf("a plain done outcome = %v", out)
	}
}

// A partial decision on a proposal whose stored arguments fail
// verification is a fixed 409 "tampered" (never a 500), and it is audited.
func TestAPartialDecisionOnTamperedArgumentsIsAFixedError(t *testing.T) {
	s := newWorkStack(t)
	c := s.startJob(t, einsteinID, "chat", "tidy")
	a := s.requestApprovalsWith(t, c, func(a *store.Approval) {
		a.Tool, a.Risk = "files.reorganize", store.RiskDestructive
	}, `{"base":"/D","items":"x"}`)[0]
	rec := s.decide("einstein", a.ID, partialDoc(a.ArgsHash, "1"))
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"tampered"`) {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	if ev := s.auditKind(t, einsteinID, "tampered"); len(ev) != 1 || ev[0].Outcome != "refused" {
		t.Fatalf("tampered events = %+v", ev)
	}
}

// A malformed selection is a malformed request (400) whatever the
// approval's state: it is parsed before the state is looked at, also for
// an approval already decided or with a stale hash.
func TestMalformedItemsAreRefusedBeforeTheState(t *testing.T) {
	s := newWorkStack(t)
	a := s.reorgApproval(t, einsteinID)
	if rec := s.decide("einstein", a.ID, partialDoc(a.ArgsHash, "1", "2", "3")); rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	for name, body := range map[string]string{
		"with a rejection":  fmt.Sprintf(`{"decision":"reject","args_hash":%q,"items":["1"]}`, a.ArgsHash),
		"not an array":      fmt.Sprintf(`{"decision":"approve","args_hash":%q,"items":"1"}`, a.ArgsHash),
		"not strings":       fmt.Sprintf(`{"decision":"approve","args_hash":%q,"items":[1]}`, a.ArgsHash),
		"stale and invalid": `{"decision":"approve","args_hash":"sha256:stale","items":[1]}`,
	} {
		rec := s.decide("einstein", a.ID, body)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body.String())
		}
	}
	// a well-formed selection on a decided approval is a conflict
	wantError(t, s.decide("einstein", a.ID, partialDoc(a.ArgsHash, "1")), http.StatusConflict, "already_decided")
}
