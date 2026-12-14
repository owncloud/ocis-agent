package store

import (
	"errors"
	"strings"
	"testing"
)

func item(p, id, typ string) ContextItem {
	name := p[strings.LastIndex(p, "/")+1:]
	return ContextItem{Path: p, FileID: id, Type: typ, Name: name}
}

func TestValidateContextPath(t *testing.T) {
	for _, ok := range []string{"/a", "/Downloads", "/a b/c.md", "/ünï/😀.txt", "/" + strings.Repeat("x", MaxContextPathBytes-1)} {
		if err := ValidateContextPath(ok); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "/", "a", "a/b", "/a/", "//a", "/a/./b", "/a/../b", "/a\nb", "/a\u202eb", "/a\u2028b", "/a\x00",
		"/" + strings.Repeat("x", MaxContextPathBytes), "/\xff"} {
		if err := ValidateContextPath(bad); !errors.Is(err, ErrInvalid) {
			t.Errorf("%q: %v, want ErrInvalid", bad, err)
		}
	}
}

func TestValidateFileID(t *testing.T) {
	for _, ok := range []string{"a", "1284d238-aa92-42ce-bdc4-0b0000009157$4c510ada-c86b-4815-8820-42cdf82c3d51!4c510ada", strings.Repeat("x", MaxFileIDBytes)} {
		if err := ValidateFileID(ok); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "a b", "a\nb", "é", strings.Repeat("x", MaxFileIDBytes+1)} {
		if err := ValidateFileID(bad); !errors.Is(err, ErrInvalid) {
			t.Errorf("%q: %v, want ErrInvalid", bad, err)
		}
	}
}

func TestValidateContext(t *testing.T) {
	if err := ValidateContext(nil); err != nil {
		t.Fatalf("no context: %v", err)
	}
	var max []ContextItem
	for i := range MaxContextItems {
		max = append(max, item("/f"+strings.Repeat("x", i), "id"+strings.Repeat("x", i), ItemFile))
	}
	if err := ValidateContext(max); err != nil {
		t.Fatalf("%d items: %v", MaxContextItems, err)
	}
	over := append(max, item("/over", "over", ItemFolder))
	bad := map[string][]ContextItem{
		"too many":        over,
		"root":            {{Path: "/", FileID: "r", Type: ItemFolder, Name: ""}},
		"relative":        {item("a", "a", ItemFile)},
		"no file id":      {item("/a", "", ItemFile)},
		"unknown type":    {item("/a", "a", "link")},
		"wrong name":      {{Path: "/a/b", FileID: "b", Type: ItemFile, Name: "a"}},
		"negative size":   {{Path: "/a", FileID: "a", Type: ItemFile, Name: "a", Size: -1}},
		"same file id":    {item("/a", "x", ItemFile), item("/b", "x", ItemFile)},
		"same path":       {item("/a", "x", ItemFile), item("/a", "y", ItemFile)},
		"control in path": {item("/a\tb", "x", ItemFile)},
	}
	for name, items := range bad {
		if err := ValidateContext(items); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v, want ErrInvalid", name, err)
		}
	}
}

func TestSelection(t *testing.T) {
	c := Conversation{Context: []ContextItem{item("/a", "1", ItemFolder), item("/b.md", "2", ItemFile), item("/c.md", "3", ItemFile)}}
	s := c.Selection()
	if s != (Selection{Files: 2, Folders: 1}) || s.Items() != 3 || s.Only(ItemFile) || s.Only(ItemFolder) {
		t.Fatalf("selection = %+v items %d", s, s.Items())
	}
	if s := SelectionOf(c.Context[:1]); !s.Only(ItemFolder) || s.Only(ItemFile) || s.Items() != 1 {
		t.Fatalf("one folder = %+v", s)
	}
	if s := SelectionOf(c.Context[1:]); !s.Only(ItemFile) || s.Items() != 2 {
		t.Fatalf("two files = %+v", s)
	}
	if s := (Conversation{}).Selection(); s.Items() != 0 || s.Only(ItemFile) || s.Only(ItemFolder) || s.Only("any") {
		t.Fatalf("no selection = %+v", s)
	}
}
