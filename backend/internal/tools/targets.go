package tools

import (
	"encoding/json"
	"slices"
)

// TargetPaths returns the cleaned paths an effectful call's arguments name
// (its "path", "from" and "to", then those of every entry of "items", in
// order), without duplicates, as the call's preview lists them. Arguments that do not parse, and paths that
// cleanPath refuses, give nothing: the call itself would refuse them.
func TargetPaths(args json.RawMessage) []string {
	type paths struct {
		Path, From, To string
	}
	var a struct {
		paths
		Items []paths
	}
	if json.Unmarshal(args, &a) != nil {
		return nil
	}
	all := []string{a.Path, a.From, a.To}
	for _, it := range a.Items {
		all = append(all, it.Path, it.From, it.To)
	}
	var out []string
	for _, p := range all {
		if p == "" {
			continue
		}
		c, err := cleanPath(p)
		if err != nil {
			continue
		}
		if !slices.Contains(out, c) {
			out = append(out, c)
		}
	}
	return out
}

// UploadPaths returns the cleaned path of a call that uploads content (its
// arguments have "path" and "content"), else nothing: only an upload is
// postprocessed by oCIS (MKCOL, MOVE, COPY and DELETE are not).
func UploadPaths(args json.RawMessage) []string {
	var a struct {
		Path    string
		Content *json.RawMessage
	}
	if json.Unmarshal(args, &a) != nil || a.Content == nil || a.Path == "" {
		return nil
	}
	c, err := cleanPath(a.Path)
	if err != nil {
		return nil
	}
	return []string{c}
}

// WaitPaths returns the paths whose new content oCIS may still postprocess
// after the call (and so answer 425 for a while): the path of an upload
// (UploadPaths) and the destination of a copy. Moves, folders and a
// reorganization create no new content.
func WaitPaths(tool string, args json.RawMessage) []string {
	if tool != "files.copy" {
		return UploadPaths(args)
	}
	var a struct{ To string }
	if json.Unmarshal(args, &a) != nil || a.To == "" {
		return nil
	}
	c, err := cleanPath(a.To)
	if err != nil {
		return nil
	}
	return []string{c}
}
