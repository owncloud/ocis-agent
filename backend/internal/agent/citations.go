package agent

import (
	"regexp"
	"strings"

	"github.com/owncloud/ocis-agent/backend/internal/store"
	"github.com/owncloud/ocis-agent/backend/internal/textcap"
	"github.com/owncloud/ocis-agent/backend/internal/tools"
)

// MaxCitedFiles and MaxCitedFilesBytes cap the files a checkpoint remembers
// for citations, by count and by their approximate JSON size, well inside
// the checkpoint's 1 MiB.
const (
	MaxCitedFiles      = 500
	MaxCitedFilesBytes = 128 << 10
)

// citedOverhead is the JSON of one entry without its values (keys, quotes,
// separators).
const citedOverhead = 48

const maxCitedName = 1024

// CitedFile is a file a tool result of the job returned, by ref. Name is
// untrusted file data.
type CitedFile struct {
	FileID string `json:"file_id"`
	Name   string `json:"name"`
	Link   string `json:"link"`
}

// citedFile is the entry of r. Its name is valid UTF-8 (an invalid byte
// becomes U+FFFD), so storing a citation of it can never fail.
func citedFile(r tools.FileRef) CitedFile {
	return CitedFile{FileID: r.FileID, Name: textcap.Cut(strings.ToValidUTF8(r.Name, "\uFFFD"), maxCitedName), Link: r.Link}
}

func (f CitedFile) size(ref string) int {
	return citedOverhead + len(ref) + len(f.FileID) + len(f.Name) + len(f.Link)
}

// filesSize is the approximate JSON size of files.
func filesSize(files map[string]CitedFile) int {
	n := 0
	for ref, f := range files {
		n += f.size(ref)
	}
	return n
}

// noteFiles remembers the files of a tool result the model saw. A newer
// sighting of a ref replaces its entry (a file the job moved or renamed is
// cited under its current name); beyond MaxCitedFiles or MaxCitedFilesBytes
// new refs are dropped.
func (c *Checkpoint) noteFiles(refs []tools.FileRef) {
	total := filesSize(c.Files)
	for _, r := range refs {
		if r.Ref == "" || r.FileID == "" || r.Link == "" {
			continue
		}
		f := citedFile(r)
		old, seen := c.Files[r.Ref]
		grow := f.size(r.Ref)
		if seen {
			grow -= old.size(r.Ref)
		}
		if (!seen && len(c.Files) >= MaxCitedFiles) || total+grow > MaxCitedFilesBytes {
			continue
		}
		if c.Files == nil {
			c.Files = map[string]CitedFile{}
		}
		c.Files[r.Ref] = f
		total += grow
	}
}

// noteCitations remembers the files of earlier answers in the conversation
// prefix, so a follow-up can cite them again: only citations whose marker
// is still in the replayed text and whose ref is the ref of their file id,
// within the same caps as noteFiles (a file the job's own results return
// later replaces its entry). Their links are checked again at the end
// (verifiedFiles), like those of the job's own results.
func (c *Checkpoint) noteCitations(text string, cs []store.Citation) {
	marked := map[string]bool{}
	for _, m := range markerRe.FindAllStringSubmatch(text, -1) {
		marked[m[1]] = true
	}
	var refs []tools.FileRef
	for _, ct := range cs {
		if !marked[ct.Ref] || ct.FileID == "" || ct.Name == "" || tools.RefOf(ct.FileID) != ct.Ref {
			continue
		}
		if _, ok := c.Files[ct.Ref]; ok {
			continue
		}
		refs = append(refs, tools.FileRef{Ref: ct.Ref, FileID: ct.FileID, Name: ct.Name, Link: ct.Link})
	}
	c.noteFiles(refs)
}

// verifiedFiles keeps the files whose ref is the ref of their id and whose
// link owns says is a private link on the oCIS origin.
func verifiedFiles(files map[string]CitedFile, owns func(string) bool) map[string]CitedFile {
	out := map[string]CitedFile{}
	for ref, f := range files {
		if f.FileID != "" && f.Name != "" && tools.RefOf(f.FileID) == ref && owns != nil && owns(f.Link) {
			out[ref] = f
		}
	}
	return out
}

// markerRe is the citation marker the model writes: [[file:<ref>]].
var markerRe = regexp.MustCompile(`\[\[file:(f[0-9a-f]{8})\]\]`)

// resolveCitations returns the citations of the markers in text that name
// one of files, in the order of their first marker, each once and at most
// store.MaxCitations. Other markers stay plain text.
func resolveCitations(text string, files map[string]CitedFile) []store.Citation {
	var out []store.Citation
	seen := map[string]bool{}
	for _, m := range markerRe.FindAllStringSubmatch(text, -1) {
		ref := m[1]
		f, ok := files[ref]
		if !ok || seen[ref] {
			continue
		}
		if len(out) >= store.MaxCitations {
			break
		}
		seen[ref] = true
		out = append(out, store.Citation{Ref: ref, FileID: f.FileID, Name: f.Name, Link: f.Link})
	}
	return out
}
