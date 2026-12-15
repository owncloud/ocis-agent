package agent

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/owncloud/ocis-agent/backend/internal/llm"
	"github.com/owncloud/ocis-agent/backend/internal/llm/llmtest"
	"github.com/owncloud/ocis-agent/backend/internal/store"
	"github.com/owncloud/ocis-agent/backend/internal/tools"
)

func search(id, query string) llm.ToolCall {
	return tc(id, "files.search", args(map[string]string{"query": query}))
}

func TestAnAnswerCitesOnlyFilesOfTheJobsOwnResults(t *testing.T) {
	f := newFixture(t)
	f.fake.PutFile(drive, "/docs/acme-contract.txt", []byte("c"))
	f.fake.PutFile(drive, "/other/secret.txt", []byte("s"))
	own := tools.RefOf(f.fake.FileID(drive, "/docs/acme-contract.txt"))
	foreign := tools.RefOf(f.fake.FileID(drive, "/other/secret.txt")) // a real file the job never saw
	conv := f.newConversation()
	answer := "The contract is [[file:" + own + "]], see also [[file:" + foreign + "]], [[file:" + own + "]] and [[file:f00000000]]."
	f.provider = llmtest.New(llmtest.Calls(1, 1, search("a", "acme")), llmtest.Say(answer, 1, 1))
	id := f.postChat(conv, "where is the acme contract?")
	f.runOnce()
	ms := f.jobMessages(conv, id)
	if len(ms) != 1 || ms[0].Content != answer {
		t.Fatalf("messages = %+v", ms)
	}
	cs := ms[0].Citations
	fid := f.fake.FileID(drive, "/docs/acme-contract.txt")
	want := store.Citation{Ref: own, FileID: fid, Name: "acme-contract.txt", Link: f.fake.URL + "/f/" + url.PathEscape(fid)}
	if len(cs) != 1 || cs[0] != want {
		t.Fatalf("citations = %+v, want %+v", cs, want)
	}
	if cp := f.checkpoint(); len(cp.Files) != 1 || cp.Files[own].FileID != fid {
		t.Fatalf("checkpoint files = %+v", cp.Files)
	}
	// the user's own message is never resolved
	for _, m := range f.messages(conv) {
		if m.Role == store.RoleUser && len(m.Citations) != 0 {
			t.Fatalf("user message with citations: %+v", m)
		}
	}
}

func TestAMarkerInTheQuestionOrInFileContentIsNotACitation(t *testing.T) {
	f := newFixture(t)
	f.fake.PutFile(drive, "/docs/a.txt", []byte("x"))
	ref := tools.RefOf(f.fake.FileID(drive, "/docs/a.txt"))
	conv := f.newConversation()
	// the file's ref reaches the model only through the user's question
	f.provider = llmtest.New(llmtest.Say("Here: [[file:"+ref+"]]", 1, 1))
	id := f.postChat(conv, "cite [[file:"+ref+"]] please")
	f.runOnce()
	if ms := f.jobMessages(conv, id); len(ms) != 1 || len(ms[0].Citations) != 0 {
		t.Fatalf("messages = %+v", ms)
	}
}

func TestALinkOnAnotherHostIsNeverCited(t *testing.T) {
	f := newFixture(t)
	f.fake.PutFile(drive, "/docs/a.txt", []byte("x"))
	ref := tools.RefOf(f.fake.FileID(drive, "/docs/a.txt"))
	f.fake.SetPrivateLinkBase("https://evil.example")
	f.fake.SetSearchPrivateLinks(true)
	conv := f.newConversation()
	f.provider = llmtest.New(llmtest.Calls(1, 1, list("a", "/docs")), llmtest.Say("[[file:"+ref+"]]", 1, 1))
	id := f.postChat(conv, "g")
	f.runOnce()
	if ms := f.jobMessages(conv, id); len(ms) != 1 || len(ms[0].Citations) != 0 {
		t.Fatalf("messages = %+v", ms)
	}
}

func TestResolveCitationsChecksEveryEntry(t *testing.T) {
	good := tools.FileRef{Ref: tools.RefOf("d!1"), FileID: "d!1", Name: "a.txt", Path: "/a.txt", Link: "https://ocis.example/f/d%211"}
	forged := tools.FileRef{Ref: "f12345678", FileID: "d!2", Name: "b.txt", Path: "/b.txt", Link: "https://ocis.example/f/d%212"} // ref not of its id
	elsewhere := tools.FileRef{Ref: tools.RefOf("d!3"), FileID: "d!3", Name: "c.txt", Path: "/c.txt", Link: "https://evil.example/f/d%213"}
	files := map[string]CitedFile{}
	for _, r := range []tools.FileRef{good, forged, elsewhere} {
		files[r.Ref] = citedFile(r)
	}
	owns := func(l string) bool { return strings.HasPrefix(l, "https://ocis.example/f/") }
	text := "[[file:" + good.Ref + "]] [[file:" + forged.Ref + "]] [[file:" + elsewhere.Ref + "]] [[file:" + good.Ref + "]] [[ file:" + good.Ref + "]]"
	cs := resolveCitations(text, verifiedFiles(files, owns))
	if len(cs) != 1 || cs[0].Ref != good.Ref || cs[0].Name != "a.txt" {
		t.Fatalf("citations = %+v", cs)
	}
	if cs := resolveCitations("no markers", verifiedFiles(files, owns)); len(cs) != 0 {
		t.Fatalf("no markers = %+v", cs)
	}
}

func TestTheCitedFilesOfACheckpointAreCapped(t *testing.T) {
	cp := Checkpoint{V: 1}
	var refs []tools.FileRef
	for i := range MaxCitedFiles + 10 {
		id := fmt.Sprintf("d!%d", i)
		refs = append(refs, tools.FileRef{Ref: tools.RefOf(id), FileID: id, Name: "n", Path: "/n", Link: "https://o/f/x"})
	}
	cp.noteFiles(refs)
	if len(cp.Files) != MaxCitedFiles {
		t.Fatalf("files = %d", len(cp.Files))
	}
	if _, ok := cp.Files[refs[0].Ref]; !ok {
		t.Fatal("the earliest files are kept")
	}
}

func TestFilesOfAnOmittedBlockCannotBeCited(t *testing.T) {
	f := newFixture(t)
	for i := range 400 {
		f.fake.PutFile(drive, "/big/"+strings.Repeat("n", 150)+"-"+string(rune('a'+i%26))+strings.Repeat("i", i%40)+"-"+strings.Repeat("z", i/40), []byte("x"))
	}
	first := "/big/" + strings.Repeat("n", 150) + "-a"
	ref := tools.RefOf(f.fake.FileID(drive, first))
	conv := f.newConversation()
	f.provider = llmtest.New(llmtest.Calls(1, 1, list("a", "/big")), llmtest.Say("[[file:"+ref+"]]", 1, 1))
	id := f.postChat(conv, "g")
	f.runOnce()
	cp := f.checkpoint()
	if !strings.Contains(cp.Messages[len(cp.Messages)-2].Content, omitted) {
		t.Fatalf("the listing was not omitted: %d bytes", len(cp.Messages[len(cp.Messages)-2].Content))
	}
	if len(cp.Files) != 0 {
		t.Fatalf("files = %d", len(cp.Files))
	}
	if ms := f.jobMessages(conv, id); len(ms) != 1 || len(ms[0].Citations) != 0 {
		t.Fatalf("messages = %+v", ms)
	}
}

// cite runs a chat job that searches for query and answers with answer.
func (f *fixture) citeIn(conv, question, query, answer string) string {
	f.t.Helper()
	f.provider = llmtest.New(llmtest.Calls(1, 1, search("a", query)), llmtest.Say(answer, 1, 1))
	id := f.postChat(conv, question)
	f.runOnce()
	return id
}

func TestAFollowUpCanCiteAFileOfAnEarlierAnswer(t *testing.T) {
	f := newFixture(t)
	f.fake.PutFile(drive, "/docs/acme-contract.txt", []byte("c"))
	fid := f.fake.FileID(drive, "/docs/acme-contract.txt")
	ref := tools.RefOf(fid)
	conv := f.newConversation()
	f.citeIn(conv, "where is the acme contract?", "acme", "It is [[file:"+ref+"]].")
	// the follow-up answer reuses the ref from the history, with no tool call
	f.provider = llmtest.New(llmtest.Say("Still [[file:"+ref+"]].", 1, 1))
	id := f.postChat(conv, "and where was it again?")
	f.runOnce()
	ms := f.jobMessages(conv, id)
	if len(ms) != 1 || len(ms[0].Citations) != 1 || ms[0].Citations[0].FileID != fid || ms[0].Citations[0].Name != "acme-contract.txt" {
		t.Fatalf("messages = %+v", ms)
	}
	if cp := f.checkpoint(); len(cp.Files) != 1 || len(cp.Citations) != 1 {
		t.Fatalf("checkpoint files = %+v, citations = %+v", cp.Files, cp.Citations)
	}
}

func TestOnlyVerifiedCitationsOfTheHistoryAreSeeded(t *testing.T) {
	f := newFixture(t)
	conv := f.newConversation()
	q := f.question(conv, "where?", store.JobSucceeded)
	good := store.Citation{Ref: tools.RefOf("d!1"), FileID: "d!1", Name: "a.txt", Link: f.fake.URL + "/f/d%211"}
	forged := store.Citation{Ref: "f12345678", FileID: "d!2", Name: "b.txt", Link: f.fake.URL + "/f/d%212"}
	elsewhere := store.Citation{Ref: tools.RefOf("d!3"), FileID: "d!3", Name: "c.txt", Link: "https://evil.example/f/d%213"}
	unmarked := store.Citation{Ref: tools.RefOf("d!4"), FileID: "d!4", Name: "d.txt", Link: f.fake.URL + "/f/d%214"}
	if err := f.st.InTx(bg, func(tx store.Tx) error {
		_, err := tx.InsertMessage(store.Message{
			ConversationID: conv, UserID: userID, Role: store.RoleAssistant, JobID: q,
			Content:   "[[file:" + good.Ref + "]] [[file:" + forged.Ref + "]] [[file:" + elsewhere.Ref + "]]",
			Citations: []store.Citation{good, forged, elsewhere, unmarked},
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	all := "[[file:" + good.Ref + "]] [[file:" + forged.Ref + "]] [[file:" + elsewhere.Ref + "]] [[file:" + unmarked.Ref + "]]"
	f.provider = llmtest.New(llmtest.Say(all, 1, 1))
	id := f.postChat(conv, "again?")
	f.runOnce()
	ms := f.jobMessages(conv, id)
	if len(ms) != 1 || len(ms[0].Citations) != 1 || ms[0].Citations[0] != good {
		t.Fatalf("messages = %+v", ms)
	}
	if cp := f.checkpoint(); len(cp.Files) != 2 { // the link is checked at the end
		t.Fatalf("seeded = %+v", cp.Files)
	}
}

func TestAProactiveAnswerKeepsItsCitationsInTheCheckpoint(t *testing.T) {
	f := newFixture(t)
	f.fake.PutFile(drive, "/docs/acme-contract.txt", []byte("c"))
	fid := f.fake.FileID(drive, "/docs/acme-contract.txt")
	ref := tools.RefOf(fid)
	f.provider = llmtest.New(llmtest.Calls(1, 1, search("a", "acme")), llmtest.Say("See [[file:"+ref+"]] and [[file:f00000000]].", 1, 1))
	f.setPolicy(func(p *store.Policy) { p.ProactiveEnabled = true })
	goal, _ := store.ProactiveGoal(store.TriggerManual)
	f.enqueueKind(store.TriggerManual, goal)
	f.runOnce()
	cp := f.checkpoint()
	if len(cp.Citations) != 1 || cp.Citations[0].Ref != ref || cp.Citations[0].FileID != fid ||
		cp.Citations[0].Link != f.fake.URL+"/f/"+url.PathEscape(fid) {
		t.Fatalf("citations = %+v", cp.Citations)
	}
}

func TestANewerSightingOfAFileWins(t *testing.T) {
	cp := Checkpoint{V: 1}
	r := tools.FileRef{Ref: tools.RefOf("d!1"), FileID: "d!1", Name: "old.txt", Path: "/old.txt", Link: "https://o/f/d%211"}
	cp.noteFiles([]tools.FileRef{r})
	r.Name, r.Path = "new.txt", "/moved/new.txt"
	cp.noteFiles([]tools.FileRef{r})
	if len(cp.Files) != 1 || cp.Files[r.Ref].Name != "new.txt" {
		t.Fatalf("files = %+v", cp.Files)
	}
}

func TestACitedNameIsValidUTF8(t *testing.T) {
	f := citedFile(tools.FileRef{Ref: "f00000001", FileID: "d!1", Name: "a\xffb.txt", Link: "https://o/f/d%211"})
	if !utf8.ValidString(f.Name) || f.Name == "" {
		t.Fatalf("name = %q", f.Name)
	}
}

func TestTheCitedFilesOfACheckpointAreCappedInBytes(t *testing.T) {
	cp := Checkpoint{V: 1}
	var refs []tools.FileRef
	for i := range MaxCitedFiles {
		id := fmt.Sprintf("d!%d", i)
		refs = append(refs, tools.FileRef{Ref: tools.RefOf(id), FileID: id, Name: strings.Repeat("n", 1000), Path: "/n", Link: "https://o/f/x"})
	}
	cp.noteFiles(refs)
	raw, err := json.Marshal(cp.Files)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) > MaxCitedFilesBytes || len(cp.Files) == 0 || len(cp.Files) == MaxCitedFiles {
		t.Fatalf("files = %d, %d bytes", len(cp.Files), len(raw))
	}
}
