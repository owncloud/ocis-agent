package store

import (
	"regexp"
	"slices"
)

// SkillsUseTool is the tool the model picks a skill with. It is the
// runner's own and always allowed, so it is never part of a skill's tools.
const SkillsUseTool = "skills.use"

// MaxSkillTools caps the tools of one skill.
const MaxSkillTools = 64

var (
	skillNameRE = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)
	toolNameRE  = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}(\.[a-z][a-z0-9_]{0,31}){1,3}$`)
)

// ValidSkillName reports a skill name: [a-z][a-z0-9-]{0,31}.
func ValidSkillName(s string) bool { return skillNameRE.MatchString(s) }

// ValidToolName reports a dotted lower-case tool name ("files.read_text").
func ValidToolName(s string) bool { return toolNameRE.MatchString(s) }

// Who chose a job's skill.
const (
	SkillExplicit = "explicit" // the user, with /name: follow-ups inherit it
	SkillModel    = "model"    // the model, with skills.use: never inherited
)

// JobSkill is the skill a job runs with and the tools it may call. A job
// without a skill (zero value, Tools nil) may call every tool; with one it
// may call only Tools (an empty, non-nil list: none) plus SkillsUseTool.
// Within a job the set only ever shrinks (NarrowJobSkill intersects).
type JobSkill struct {
	Skill  string
	Tools  []string // sorted, unique; nil means no restriction
	Origin string   // SkillExplicit or SkillModel; "" without a skill
}

// Restricted reports a job whose tools are limited by a skill.
func (s JobSkill) Restricted() bool { return s.Tools != nil }

// Allows reports whether the job may call the tool. SkillsUseTool is always
// allowed.
func (s JobSkill) Allows(tool string) bool {
	if tool == SkillsUseTool || s.Tools == nil {
		return true
	}
	_, found := slices.BinarySearch(s.Tools, tool)
	return found
}

// ValidateJobSkill checks a job's skill: none (both fields empty, Tools
// nil), or a valid name with at most MaxSkillTools distinct valid tool
// names other than SkillsUseTool (possibly none, a non-nil empty list) and
// an origin.
func ValidateJobSkill(s JobSkill) error {
	switch {
	case s.Skill == "" && s.Tools == nil && s.Origin == "":
		return nil
	case s.Skill == "" || s.Tools == nil:
		return Invalid("a job's skill needs a name and a tool list")
	case s.Origin != SkillExplicit && s.Origin != SkillModel:
		return Invalid("a job's skill needs its origin")
	case !ValidSkillName(s.Skill):
		return Invalid("invalid skill name")
	case len(s.Tools) > MaxSkillTools:
		return Invalid("a skill has at most %d tools", MaxSkillTools)
	}
	seen := make(map[string]bool, len(s.Tools))
	for _, t := range s.Tools {
		switch {
		case !ValidToolName(t), t == SkillsUseTool:
			return Invalid("invalid tool name in a skill")
		case seen[t]:
			return Invalid("a tool is listed twice in a skill")
		}
		seen[t] = true
	}
	return nil
}

// NormalJobSkill returns s with its tools sorted (a copy; Tools stays nil
// or non-nil as given).
func NormalJobSkill(s JobSkill) JobSkill {
	if s.Tools != nil {
		s.Tools = slices.Sorted(slices.Values(s.Tools))
		if s.Tools == nil {
			s.Tools = []string{}
		}
	}
	return s
}

// Intersect returns the tools of both sorted lists (never nil).
func Intersect(a, b []string) []string {
	out := []string{}
	for _, t := range a {
		if _, ok := slices.BinarySearch(b, t); ok {
			out = append(out, t)
		}
	}
	return out
}
