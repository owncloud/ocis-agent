// Package skills holds the premade skills: server-side playbooks the user
// calls by /name in a chat or the model picks with skills.use. A skill is an
// embedded Markdown file premade/<name>.md with front matter (name, title,
// description, accepts, min_items, max_items, tools) and the instructions as
// its body. Definitions are ours and trusted; they are parsed and validated
// at start-up against the tool registry.
//
// The front matter is a small subset of YAML, and anything outside it is a
// start-up error: it starts with a "---" line and ends with the next one
// ("\n" line endings only); every other line is empty, a comment (its first
// non-blank character is "#") or "key: value" at the start of the line (no
// indentation or nesting) with one of the keys above,
// each at most once. Values are plain text up to the end of the line: no
// quoting (a value may not start or end with a quote; apostrophes inside
// are text), no "#" (comments go on their own line), no multi-line values.
// min_items and max_items are decimal integers; tools is a flow list
// "[a, b]" of bare tool names ("[]" for none).
//
// A skill can only narrow the tools of a job: the job's allowed set is the
// skill's tools (intersected with any earlier skill of the job), enforced by
// the approval gate from the database. It never skips an approval and never
// changes policy.
package skills

import (
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/owncloud/ocis-agent/backend/internal/store"
)

// What a skill accepts, checked against the conversation's selection.
const (
	AcceptsFolder = "folder" // exactly one folder
	AcceptsFile   = "file"   // exactly one file
	AcceptsFiles  = "files"  // files only, within the item bounds
	AcceptsAny    = "any"    // files and folders, within the item bounds (min 0: also no selection)
	AcceptsNone   = "none"   // only a conversation without a selection
)

// Limits of a definition.
const (
	MaxBodyBytes        = 16 << 10
	maxTitleRunes       = 80
	maxDescriptionRunes = 300
)

// Skill is one validated definition. Tools are sorted (never nil).
type Skill struct {
	Name        string
	Title       string
	Description string
	Accepts     string
	MinItems    int
	MaxItems    int
	Tools       []string
	Body        string // the instructions (trusted, ours)
}

// JobSkill is what a job the user started with /name stores (origin
// explicit; the runner's skills.use narrows with the tools only).
func (s Skill) JobSkill() store.JobSkill {
	return store.JobSkill{Skill: s.Name, Tools: slices.Clone(s.Tools), Origin: store.SkillExplicit}
}

// Applies reports whether the skill fits a conversation's selection.
func (s Skill) Applies(sel store.Selection) bool {
	n := sel.Items()
	in := n >= s.MinItems && n <= s.MaxItems
	switch s.Accepts {
	case AcceptsNone:
		return n == 0
	case AcceptsFolder:
		return sel.Only(store.ItemFolder) && in
	case AcceptsFile, AcceptsFiles:
		return sel.Only(store.ItemFile) && in
	case AcceptsAny:
		return in
	}
	return false
}

// defaultBounds are the item bounds of each kind when the front matter
// leaves them out.
var defaultBounds = map[string][2]int{
	AcceptsNone: {0, 0}, AcceptsFolder: {1, 1}, AcceptsFile: {1, 1},
	AcceptsFiles: {1, store.MaxContextItems}, AcceptsAny: {0, store.MaxContextItems},
}

func checkBounds(accepts string, min, max int) error {
	switch {
	case min < 0 || max < min || max > store.MaxContextItems:
		return fmt.Errorf("the item bounds must be 0 <= min_items <= max_items <= %d", store.MaxContextItems)
	case accepts == AcceptsNone && max != 0:
		return errors.New("accepts none takes no items")
	case (accepts == AcceptsFile || accepts == AcceptsFolder) && (min != 1 || max != 1):
		return fmt.Errorf("accepts %s takes exactly one item", accepts)
	case accepts == AcceptsFiles && min < 1:
		return errors.New("accepts files takes at least one item")
	}
	return nil
}

var keys = []string{"name", "title", "description", "accepts", "min_items", "max_items", "tools"}

// Parse reads and validates one definition. file is its file name
// (<name>.md); known are the tool names that exist. Every rule is checked:
// a front matter between "---" lines with exactly the known keys (name,
// title, description, accepts and tools required), the name equal to the
// file name, title and description of plain text, the item bounds of the
// accepted kind, known and distinct tools other than skills.use, and a
// non-empty body of at most MaxBodyBytes.
func Parse(file string, data []byte, known []string) (Skill, error) {
	s, err := parse(file, data, known)
	if err != nil {
		return Skill{}, fmt.Errorf("skills: %s: %w", file, err)
	}
	return s, nil
}

func parse(file string, data []byte, known []string) (Skill, error) {
	text := string(data)
	switch {
	case !utf8.ValidString(text):
		return Skill{}, errors.New("not valid UTF-8")
	case strings.ContainsRune(text, '\r'):
		return Skill{}, errors.New("use \\n line endings")
	}
	rest, ok := strings.CutPrefix(text, "---\n")
	if !ok {
		return Skill{}, errors.New("no front matter")
	}
	front, body, ok := strings.Cut(rest, "\n---\n")
	if !ok {
		if front, ok = strings.CutSuffix(rest, "\n---"); !ok {
			return Skill{}, errors.New("the front matter does not end")
		}
		body = ""
	}
	fields := map[string]string{}
	for _, raw := range strings.Split(front, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue // a comment line
		}
		if line[0] != raw[0] {
			return Skill{}, errors.New("a key line must start at the beginning of the line (no indentation, no nesting)")
		}
		if strings.Contains(line, "#") {
			return Skill{}, errors.New("a '#' is allowed only at the start of a comment line, not in a value")
		}
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			return Skill{}, errors.New("a front matter line has no key")
		}
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		if quoted(v) {
			return Skill{}, fmt.Errorf("the value of %q is quoted: values are plain text without quotes", k)
		}
		if !slices.Contains(keys, k) {
			return Skill{}, fmt.Errorf("unknown key %q", k)
		}
		if _, dup := fields[k]; dup {
			return Skill{}, fmt.Errorf("key %q twice", k)
		}
		fields[k] = v
	}
	for _, k := range []string{"name", "title", "description", "accepts", "tools"} {
		if _, ok := fields[k]; !ok {
			return Skill{}, fmt.Errorf("key %q is missing", k)
		}
	}
	s := Skill{
		Name: fields["name"], Title: fields["title"], Description: fields["description"], Accepts: fields["accepts"],
		Body: strings.TrimSpace(body),
	}
	if file != s.Name+".md" {
		return Skill{}, errors.New("the file name must be <name>.md")
	}
	b, ok := defaultBounds[s.Accepts]
	if !ok {
		return Skill{}, fmt.Errorf("unknown accepts %q", s.Accepts)
	}
	s.MinItems, s.MaxItems = b[0], b[1]
	for k, dst := range map[string]*int{"min_items": &s.MinItems, "max_items": &s.MaxItems} {
		if v, ok := fields[k]; ok {
			n, err := strconv.Atoi(v)
			if err != nil {
				return Skill{}, fmt.Errorf("%s is not a number", k)
			}
			*dst = n
		}
	}
	tools, err := parseList(fields["tools"])
	if err != nil {
		return Skill{}, err
	}
	s.Tools = tools
	if err := validate(s, known); err != nil {
		return Skill{}, err
	}
	s.Tools = sortedTools(s.Tools)
	return s, nil
}

// sortedTools is a sorted copy (never nil).
func sortedTools(t []string) []string {
	out := slices.Sorted(slices.Values(t))
	if out == nil {
		out = []string{}
	}
	return out
}

// quoted reports a value that starts or ends with a quote (YAML quoting,
// which this subset does not have). Apostrophes inside a value are text.
func quoted(v string) bool {
	return strings.HasPrefix(v, `"`) || strings.HasSuffix(v, `"`) || strings.HasPrefix(v, "'") || strings.HasSuffix(v, "'")
}

// parseList reads a flow list "[a, b]" of bare words.
func parseList(v string) ([]string, error) {
	inner, ok := strings.CutPrefix(v, "[")
	if ok {
		inner, ok = strings.CutSuffix(inner, "]")
	}
	if !ok {
		return nil, errors.New("tools must be a list [a, b]")
	}
	out := []string{}
	if strings.TrimSpace(inner) == "" {
		return out, nil
	}
	for _, t := range strings.Split(inner, ",") {
		t = strings.TrimSpace(t)
		if t == "" {
			return nil, errors.New("an empty tool name")
		}
		if quoted(t) {
			return nil, errors.New("tool names are written without quotes")
		}
		out = append(out, t)
	}
	return out, nil
}

func plain(s string, max int) bool {
	if s == "" || utf8.RuneCountInString(s) > max {
		return false
	}
	return store.ValidateTitle(s) == nil // no control, separator or bidi characters
}

func validate(s Skill, known []string) error {
	switch {
	case !store.ValidSkillName(s.Name):
		return errors.New("the name must match [a-z][a-z0-9-]{0,31}")
	case !plain(s.Title, maxTitleRunes):
		return fmt.Errorf("the title needs 1 to %d characters of plain text", maxTitleRunes)
	case !plain(s.Description, maxDescriptionRunes):
		return fmt.Errorf("the description needs 1 to %d characters of plain text", maxDescriptionRunes)
	case s.Body == "":
		return errors.New("the body is empty")
	case len(s.Body) > MaxBodyBytes:
		return fmt.Errorf("the body is longer than %d bytes", MaxBodyBytes)
	}
	if err := checkBounds(s.Accepts, s.MinItems, s.MaxItems); err != nil {
		return err
	}
	for _, t := range s.Tools {
		if !slices.Contains(known, t) {
			return fmt.Errorf("unknown tool %q", t)
		}
	}
	return store.ValidateJobSkill(s.JobSkill())
}

// Registry is the set of skills, by name.
type Registry struct {
	list []Skill // sorted by name
}

// New builds a registry of already parsed skills (tests build fixtures with
// it): names must be valid and unique, accepts known and the bounds fit it.
func New(skills ...Skill) (*Registry, error) {
	r := &Registry{}
	for _, s := range skills {
		if !store.ValidSkillName(s.Name) {
			return nil, fmt.Errorf("skills: invalid name %q", s.Name)
		}
		if _, ok := defaultBounds[s.Accepts]; !ok {
			return nil, fmt.Errorf("skills: %s: unknown accepts", s.Name)
		}
		if err := checkBounds(s.Accepts, s.MinItems, s.MaxItems); err != nil {
			return nil, fmt.Errorf("skills: %s: %w", s.Name, err)
		}
		if _, dup := r.Get(s.Name); dup {
			return nil, fmt.Errorf("skills: duplicate skill %q", s.Name)
		}
		s.Tools = sortedTools(s.Tools)
		if err := store.ValidateJobSkill(s.JobSkill()); err != nil {
			return nil, fmt.Errorf("skills: %s: %w", s.Name, err)
		}
		r.list = append(r.list, s)
	}
	slices.SortFunc(r.list, func(a, b Skill) int { return strings.Compare(a.Name, b.Name) })
	return r, nil
}

// Load parses every <name>.md file at the root of fsys. Dot files are
// ignored; any other file or a directory is an error.
func Load(fsys fs.FS, known []string) (*Registry, error) {
	entries, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return nil, fmt.Errorf("skills: %w", err)
	}
	var list []Skill
	for _, e := range entries {
		name := e.Name()
		switch {
		case strings.HasPrefix(name, "."):
			continue
		case e.IsDir() || path.Ext(name) != ".md":
			return nil, fmt.Errorf("skills: %s is not a skill definition", name)
		}
		data, err := fs.ReadFile(fsys, name)
		if err != nil {
			return nil, fmt.Errorf("skills: %w", err)
		}
		s, err := Parse(name, data, known)
		if err != nil {
			return nil, err
		}
		list = append(list, s)
	}
	return New(list...)
}

//go:embed all:premade
var premade embed.FS

// Premade loads the embedded premade skills against the known tool names.
// A bad definition fails the start-up.
func Premade(known []string) (*Registry, error) {
	sub, err := fs.Sub(premade, "premade")
	if err != nil {
		return nil, fmt.Errorf("skills: %w", err)
	}
	return Load(sub, known)
}

// Get returns the skill with this name.
func (r *Registry) Get(name string) (Skill, bool) {
	if r == nil {
		return Skill{}, false
	}
	for _, s := range r.list {
		if s.Name == name {
			return s, true
		}
	}
	return Skill{}, false
}

// List returns every skill, sorted by name.
func (r *Registry) List() []Skill {
	if r == nil {
		return nil
	}
	return slices.Clone(r.list)
}

// Applicable returns the skills that fit the selection, sorted by name.
func (r *Registry) Applicable(sel store.Selection) []Skill {
	var out []Skill
	for _, s := range r.List() {
		if s.Applies(sel) {
			out = append(out, s)
		}
	}
	return out
}
