package skills

import (
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/owncloud/ocis-agent/backend/internal/store"
	"github.com/owncloud/ocis-agent/backend/internal/tools"
)

var known = []string{"files.list", "files.stat", "files.read_text", "files.delete", "memory.read"}

const tidy = `---
# [a-z][a-z0-9-]{0,31}, unique
name: tidy
title: Tidy this folder
description: Proposes a cleaner folder structure as one reviewable change.
  # folder | file | files | any | none
accepts: folder
min_items: 1
max_items: 1
tools: [files.list, files.stat, files.read_text, memory.read]
---
List the folder first.

Then propose one change.
`

func TestParseReadsTheFrontMatterAndTheBody(t *testing.T) {
	s, err := Parse("tidy.md", []byte(tidy), known)
	if err != nil {
		t.Fatal(err)
	}
	want := Skill{
		Name: "tidy", Title: "Tidy this folder", Description: "Proposes a cleaner folder structure as one reviewable change.",
		Accepts: AcceptsFolder, MinItems: 1, MaxItems: 1,
		Tools: []string{"files.list", "files.read_text", "files.stat", "memory.read"},
		Body:  "List the folder first.\n\nThen propose one change.",
	}
	if s.Name != want.Name || s.Title != want.Title || s.Description != want.Description || s.Accepts != want.Accepts ||
		s.MinItems != 1 || s.MaxItems != 1 || !slices.Equal(s.Tools, want.Tools) || s.Body != want.Body {
		t.Errorf("parsed = %+v", s)
	}
	if js := s.JobSkill(); js.Skill != "tidy" || !slices.Equal(js.Tools, want.Tools) {
		t.Errorf("JobSkill = %+v", js)
	}
}

// Apostrophes inside a value are text; a colon after the first is too.
func TestParseKeepsPlainPunctuation(t *testing.T) {
	src := "---\nname: x\ntitle: The folder's files\ndescription: Sorts: by type, then date.\naccepts: any\ntools: []\n---\nbody\n"
	s, err := Parse("x.md", []byte(src), known)
	if err != nil || s.Title != "The folder's files" || s.Description != "Sorts: by type, then date." {
		t.Errorf("parsed = %+v %v", s, err)
	}
}

func TestParseDefaultsTheBoundsPerKind(t *testing.T) {
	for accepts, b := range map[string][2]int{"none": {0, 0}, "file": {1, 1}, "folder": {1, 1}, "files": {1, 20}, "any": {0, 20}} {
		src := "---\nname: x\ntitle: T\ndescription: D\naccepts: " + accepts + "\ntools: []\n---\nbody\n"
		s, err := Parse("x.md", []byte(src), known)
		if err != nil {
			t.Errorf("%s: %v", accepts, err)
			continue
		}
		if s.MinItems != b[0] || s.MaxItems != b[1] || s.Tools == nil || len(s.Tools) != 0 {
			t.Errorf("%s: bounds %d..%d tools %#v", accepts, s.MinItems, s.MaxItems, s.Tools)
		}
	}
}

func TestParseRefusesBadDefinitions(t *testing.T) {
	ok := func(fm string) string { return "---\n" + fm + "---\nbody\n" }
	base := "name: x\ntitle: T\ndescription: D\naccepts: any\n"
	for name, c := range map[string]struct{ file, src string }{
		"no front matter":        {"x.md", "name: x\nbody"},
		"unterminated":           {"x.md", "---\n" + base + "tools: []\nbody\n"},
		"file name mismatch":     {"y.md", ok(base + "tools: []\n")},
		"bad name":               {"X.md", ok("name: X\ntitle: T\ndescription: D\naccepts: any\ntools: []\n")},
		"long name":              {strings.Repeat("a", 33) + ".md", ok("name: " + strings.Repeat("a", 33) + "\ntitle: T\ndescription: D\naccepts: any\ntools: []\n")},
		"unknown key":            {"x.md", ok(base + "tools: []\nauto_approve: true\n")},
		"duplicate key":          {"x.md", ok(base + "tools: []\ntitle: U\n")},
		"missing tools":          {"x.md", ok(base)},
		"missing title":          {"x.md", ok("name: x\ndescription: D\naccepts: any\ntools: []\n")},
		"unknown tool":           {"x.md", ok(base + "tools: [files.list, files.nuke]\n")},
		"skills.use as a tool":   {"x.md", ok(base + "tools: [skills.use]\n")},
		"repeated tool":          {"x.md", ok(base + "tools: [files.list, files.list]\n")},
		"tools not a list":       {"x.md", ok(base + "tools: files.list\n")},
		"unknown accepts":        {"x.md", ok("name: x\ntitle: T\ndescription: D\naccepts: everything\ntools: []\n")},
		"bounds for none":        {"x.md", ok("name: x\ntitle: T\ndescription: D\naccepts: none\nmax_items: 1\ntools: []\n")},
		"two for file":           {"x.md", ok("name: x\ntitle: T\ndescription: D\naccepts: file\nmax_items: 2\ntools: []\n")},
		"min over max":           {"x.md", ok("name: x\ntitle: T\ndescription: D\naccepts: files\nmin_items: 3\nmax_items: 2\ntools: []\n")},
		"max over 20":            {"x.md", ok("name: x\ntitle: T\ndescription: D\naccepts: any\nmax_items: 21\ntools: []\n")},
		"zero for files":         {"x.md", ok("name: x\ntitle: T\ndescription: D\naccepts: files\nmin_items: 0\ntools: []\n")},
		"bad number":             {"x.md", ok("name: x\ntitle: T\ndescription: D\naccepts: any\nmax_items: two\ntools: []\n")},
		"empty body":             {"x.md", "---\n" + base + "tools: []\n---\n \n"},
		"control in title":       {"x.md", ok("name: x\ntitle: T‮\ndescription: D\naccepts: any\ntools: []\n")},
		"carriage return":        {"x.md", "---\r\n" + base + "tools: []\r\n---\r\nbody\r\n"},
		"line without a colon":   {"x.md", ok(base + "tools: []\njust words\n")},
		"body too large":         {"x.md", "---\n" + base + "tools: []\n---\n" + strings.Repeat("a", MaxBodyBytes+1)},
		"invalid UTF-8 in body":  {"x.md", "---\n" + base + "tools: []\n---\n\xff\n"},
		"empty title":            {"x.md", ok("name: x\ntitle:\ndescription: D\naccepts: any\ntools: []\n")},
		"description too long":   {"x.md", ok("name: x\ntitle: T\ndescription: " + strings.Repeat("d", maxDescriptionRunes+1) + "\naccepts: any\ntools: []\n")},
		"empty tool in the list": {"x.md", ok(base + "tools: [files.list, ]\n")},
		"trailing comment":       {"x.md", ok(base + "tools: []  # none\n")},
		"hash in a value":        {"x.md", ok("name: x\ntitle: Issue #4\ndescription: D\naccepts: any\ntools: []\n")},
		"double-quoted value":    {"x.md", ok("name: x\ntitle: \"T\"\ndescription: D\naccepts: any\ntools: []\n")},
		"single-quoted value":    {"x.md", ok("name: x\ntitle: T\ndescription: 'D'\naccepts: any\ntools: []\n")},
		"quoted tool":            {"x.md", ok(base + "tools: [\"files.list\"]\n")},
		"indented key":           {"x.md", ok(base + "  tools: []\n")},
		"tab-indented key":       {"x.md", ok("name: x\n\ttitle: T\ndescription: D\naccepts: any\ntools: []\n")},
		"nested list item":       {"x.md", ok(base + "tools: []\n  - files.list\n")},
	} {
		if _, err := Parse(c.file, []byte(c.src), known); err == nil {
			t.Errorf("%s: parsed", name)
		}
	}
}

func TestLoadReadsEveryMarkdownFileAndRefusesDuplicatesAndStrays(t *testing.T) {
	two := "---\nname: two\ntitle: Two\ndescription: D\naccepts: none\ntools: [files.list]\n---\nbody\n"
	r, err := Load(fstest.MapFS{
		"tidy.md":  {Data: []byte(tidy)},
		"two.md":   {Data: []byte(two)},
		".gitkeep": {Data: nil},
	}, known)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, s := range r.List() {
		names = append(names, s.Name)
	}
	if !slices.Equal(names, []string{"tidy", "two"}) {
		t.Errorf("names = %v", names)
	}
	if s, ok := r.Get("two"); !ok || s.Title != "Two" {
		t.Errorf("Get(two) = %+v %v", s, ok)
	}
	if _, ok := r.Get("nope"); ok {
		t.Error("Get(nope) found a skill")
	}
	if _, err := Load(fstest.MapFS{"notes.txt": {Data: []byte("x")}}, known); err == nil {
		t.Error("a stray file was accepted")
	}
	if _, err := Load(fstest.MapFS{"sub/tidy.md": {Data: []byte(tidy)}}, known); err == nil {
		t.Error("a sub directory was accepted")
	}
	if _, err := New(mustParse(t, tidy), mustParse(t, tidy)); err == nil {
		t.Error("a duplicate name was accepted")
	}
}

func mustParse(t *testing.T, src string) Skill {
	t.Helper()
	s, err := Parse("tidy.md", []byte(src), known)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// Every premade skill (embedded) must validate against the real tools: a bad
// one fails this test and the start-up.
func TestThePremadeSkillsValidateAgainstTheToolRegistry(t *testing.T) {
	reg, err := tools.NewDefault()
	if err != nil {
		t.Fatal(err)
	}
	r, err := Premade(reg.ModelNames())
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range r.List() {
		for _, tool := range s.Tools {
			if _, ok := reg.Get(tool); !ok {
				t.Errorf("%s: unknown tool %s", s.Name, tool)
			}
		}
	}
}

func TestApplies(t *testing.T) {
	sel := func(files, folders int) store.Selection { return store.Selection{Files: files, Folders: folders} }
	def := func(accepts string, min, max int) Skill {
		return Skill{Name: "x", Accepts: accepts, MinItems: min, MaxItems: max}
	}
	for _, c := range []struct {
		s    Skill
		sel  store.Selection
		want bool
	}{
		{def(AcceptsNone, 0, 0), sel(0, 0), true},
		{def(AcceptsNone, 0, 0), sel(1, 0), false},
		{def(AcceptsFolder, 1, 1), sel(0, 1), true},
		{def(AcceptsFolder, 1, 1), sel(0, 2), false},
		{def(AcceptsFolder, 1, 1), sel(1, 1), false},
		{def(AcceptsFolder, 1, 1), sel(0, 0), false},
		{def(AcceptsFile, 1, 1), sel(1, 0), true},
		{def(AcceptsFile, 1, 1), sel(0, 1), false},
		{def(AcceptsFiles, 2, 2), sel(2, 0), true},
		{def(AcceptsFiles, 2, 2), sel(1, 0), false},
		{def(AcceptsFiles, 2, 2), sel(3, 0), false},
		{def(AcceptsFiles, 2, 2), sel(1, 1), false},
		{def(AcceptsAny, 0, 20), sel(0, 0), true},
		{def(AcceptsAny, 1, 1), sel(0, 0), false},
		{def(AcceptsAny, 1, 1), sel(1, 0), true},
		{def(AcceptsAny, 1, 1), sel(0, 1), true},
		{def(AcceptsAny, 1, 1), sel(1, 1), false},
	} {
		if got := c.s.Applies(c.sel); got != c.want {
			t.Errorf("%s %d..%d with %+v: %v, want %v", c.s.Accepts, c.s.MinItems, c.s.MaxItems, c.sel, got, c.want)
		}
	}
	r, err := New(def(AcceptsNone, 0, 0), Skill{Name: "y", Accepts: AcceptsFolder, MinItems: 1, MaxItems: 1})
	if err != nil {
		t.Fatal(err)
	}
	if got := r.Applicable(sel(0, 1)); len(got) != 1 || got[0].Name != "y" {
		t.Errorf("applicable = %+v", got)
	}
}

func TestParseUseArguments(t *testing.T) {
	for raw, want := range map[string]string{`{"name":"tidy"}`: "tidy", `{ "name" : "a-b" }`: "a-b"} {
		if got, err := ParseUse(raw); err != nil || got != want {
			t.Errorf("%s: %q %v", raw, got, err)
		}
	}
	for _, raw := range []string{``, `[]`, `{}`, `{"name":""}`, `{"name":"Tidy"}`, `{"name":"tidy","x":1}`,
		`{"name":"tidy","Name":"x"}`, `{"Name":"tidy"}`, `{"NAME":"tidy"}`, `{"name":"tidy","name":"x"}`, `{"name":1}`, `"tidy"`} {
		if _, err := ParseUse(raw); err == nil {
			t.Errorf("%s: accepted", raw)
		}
	}
	name, desc, schema := UseSpec()
	if name != store.SkillsUseTool || desc == "" || !strings.Contains(string(schema), `"name"`) {
		t.Errorf("spec = %s %q %s", name, desc, schema)
	}
}
