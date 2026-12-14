//go:build integration && unix

package integration

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
)

// scenarioUndo writes a file and overwrites it in one task (two approved
// calls), then undoes the task: the undo job plans without the model, asks
// one files.undo approval whose one item reverses both changes and,
// approved, moves the file to the trash; a second undo finds nothing left.
func scenarioUndo(t *testing.T, h *harness) {
	h.enrol(t)
	conv := h.conversation(t)
	m := marker()
	path := "/ocis-agent-it-" + strings.Trim(m, "[]") + ".txt"
	h.track(path)
	t.Cleanup(func() { h.davDelete(t, path) })
	h.llm.on(m, func(req llmRequest) llmTurn {
		switch len(req.toolResults()) {
		case 0:
			return llmTurn{Tool: "files.write_new", Args: map[string]string{"path": path, "content": "undo me " + m}}
		case 1:
			return llmTurn{Tool: "files.overwrite", Args: map[string]string{"path": path, "content": "changed " + m}}
		}
		return llmTurn{Text: "Done."}
	})
	sent := h.send(t, conv, "Write a file and change it "+m)
	for n := 1; n <= 2; n++ {
		h.waitJob(t, sent.Job.ID, "waiting_approval")
		var a approvalDoc
		for _, x := range h.jobApprovals(t, sent.Job.ID) {
			if x.State == "pending" {
				a = x
			}
		}
		if a.ID == "" {
			t.Fatalf("no pending approval for call %d", n)
		}
		h.expect(t, http.StatusOK, http.MethodPost, "/approvals/"+a.ID+"/decision",
			map[string]string{"decision": "approve", "args_hash": a.ArgsHash}, nil)
		if n == 1 {
			// wait until the job asks for the overwrite
			deadline := time.Now().Add(jobTimeout)
			for len(h.jobApprovals(t, sent.Job.ID)) < 2 && time.Now().Before(deadline) {
				time.Sleep(200 * time.Millisecond)
			}
		}
	}
	h.waitJob(t, sent.Job.ID, "succeeded")
	if !h.exists(t, path) {
		t.Fatalf("%s was not written", path)
	}
	asked := len(h.llm.requests(m))

	var undoJob struct {
		ID          string `json:"id"`
		TriggerKind string `json:"trigger_kind"`
		TriggerRef  string `json:"trigger_ref"`
	}
	h.expect(t, http.StatusAccepted, http.MethodPost, "/jobs/"+sent.Job.ID+"/undo", nil, &undoJob)
	if undoJob.TriggerKind != "undo" || undoJob.TriggerRef != sent.Job.ID {
		t.Fatalf("undo job = %+v", undoJob)
	}
	h.waitJob(t, undoJob.ID, "waiting_approval")
	list := h.jobApprovals(t, undoJob.ID)
	if len(list) != 1 || list[0].Tool != "files.undo" || list[0].State != "pending" {
		t.Fatalf("undo approvals = %+v", list)
	}
	var args struct {
		Job   string `json:"job"`
		Items []struct {
			Op   string   `json:"op"`
			Path string   `json:"path"`
			Also []string `json:"also"`
		} `json:"items"`
	}
	if err := json.Unmarshal(list[0].Args, &args); err != nil || args.Job != sent.Job.ID || len(args.Items) != 1 ||
		args.Items[0].Op != "trash" || args.Items[0].Path != path || len(args.Items[0].Also) != 1 {
		t.Fatalf("undo arguments = %s", list[0].Args)
	}
	h.expect(t, http.StatusOK, http.MethodPost, "/approvals/"+list[0].ID+"/decision",
		map[string]string{"decision": "approve", "args_hash": list[0].ArgsHash}, nil)
	j := h.waitJob(t, undoJob.ID, "succeeded")
	if j.Answer != "Undo finished: 2 of 2 changes were undone." {
		t.Fatalf("undo answer = %q", j.Answer)
	}
	h.trashed(path) // the agent moved it to the trash: purge it at the end
	if h.exists(t, path) {
		t.Fatalf("%s is still there after the undo", path)
	}
	if n := len(h.llm.requests(m)); n != asked {
		t.Fatalf("the undo asked the model (%d requests, want %d)", n, asked)
	}
	r := h.callRetry(t, http.MethodPost, "/jobs/"+sent.Job.ID+"/undo", nil)
	if r.status != http.StatusConflict || r.errorCode() != "nothing_to_undo" {
		t.Fatalf("second undo = %s", r)
	}
}
