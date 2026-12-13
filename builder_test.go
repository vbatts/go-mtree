package mtree

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHierarchyAdd_roundTrip(t *testing.T) {
	// input path -> path expected back
	paths := []struct{ in, want string }{
		{".", "."},
		{"toplevel", "toplevel"},
		{"#hash", "#hash"},
		{"#dir/file", "#dir/file"},
		{"usr/bin/foo", "usr/bin/foo"},
		{"usr/bin/my file", "usr/bin/my file"},
		{"new\nline", "new\nline"},
		{`back\slash`, `back\slash`},
		{`trailing\`, `trailing\`},
		{"glob/*?[a]", "glob/*?[a]"},
		{"unicode/ü", "unicode/ü"},
		{"/absolute/path", "absolute/path"},
		{"unclean//a/../b/", "unclean/b"},
		{"../escape", "escape"},
	}

	dh := NewHierarchy()
	for _, p := range paths {
		if err := dh.Add(p.in, "type=file", "size=3"); err != nil {
			t.Fatalf("Add(%q): %v", p.in, err)
		}
	}

	var buf bytes.Buffer
	if _, err := dh.WriteTo(&buf); err != nil {
		t.Fatal(err)
	}
	parsed, err := ParseSpec(&buf)
	if err != nil {
		t.Fatal(err)
	}

	for name, h := range map[string]*DirectoryHierarchy{"built": dh, "parsed": parsed} {
		if len(h.Entries) != len(paths) {
			t.Fatalf("%s: expected %d entries, got %d", name, len(paths), len(h.Entries))
		}
		for i, e := range h.Entries {
			got, err := e.Path()
			if err != nil {
				t.Fatal(err)
			}
			if got != paths[i].want {
				t.Errorf("%s: expected path %q, got %q", name, paths[i].want, got)
			}
			if e.Type != FullType {
				t.Errorf("%s: %q: expected FullType, got %s", name, got, e.Type)
			}
			if len(e.Keywords) != 2 {
				t.Errorf("%s: %q: unexpected keywords %q", name, got, e.Keywords)
			}
		}
	}

	deltas, err := Compare(dh, parsed, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(deltas) != 0 {
		t.Errorf("unexpected deltas after round trip: %v", deltas)
	}
}

func TestHierarchyAdd_invalid(t *testing.T) {
	dh := NewHierarchy()
	if err := dh.Add("", "type=file"); err == nil {
		t.Error("expected an error for an empty path")
	}
	for _, kv := range []KeyVal{"", "=value", "link=a b", "link=a\nb", `link=a\`} {
		if err := dh.Add("foo", "type=file", kv); err == nil {
			t.Errorf("expected an error for keyval %q", kv)
		}
	}
	if len(dh.Entries) != 0 {
		t.Errorf("expected nothing to be added on error, got %v", dh.Entries)
	}
}

func TestHierarchyAdd_check(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "my file"), []byte("abc"), 0o644); err != nil {
		t.Fatal(err)
	}

	rootInfo, err := os.Stat(root)
	if err != nil {
		t.Fatal(err)
	}
	rootSize := KeyVal(fmt.Sprintf("size=%d", rootInfo.Size()))

	for size, want := range map[KeyVal]int{"size=3": 0, "size=4": 1} {
		dh := NewHierarchy()
		if err := dh.Add(".", "type=dir", rootSize); err != nil {
			t.Fatal(err)
		}
		if err := dh.Add("my file", "type=file", size); err != nil {
			t.Fatal(err)
		}
		deltas, err := Check(root, dh, []Keyword{"type", "size"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(deltas) != want {
			t.Errorf("%s: expected %d deltas, got %v", size, want, deltas)
		}
	}
}

// Entries added to an existing spec must be subject to its current /set, the
// same as they would be once written out and parsed.
func TestHierarchyAdd_existingSpec(t *testing.T) {
	for _, tt := range []struct {
		spec, want string
	}{
		{"/set uid=5\n", "5"},
		{"/set uid=5\n. type=dir\n    a type=file\n..\n", "5"},
		{"/set uid=5\n. type=dir\n..\n/set uid=6\n", "6"},
		{"/set uid=5\n. type=dir\n..\n/unset uid\n", ""},
	} {
		dh, err := ParseSpec(strings.NewReader(tt.spec))
		if err != nil {
			t.Fatal(err)
		}
		if err := dh.Add("b", "type=file"); err != nil {
			t.Fatal(err)
		}
		var buf bytes.Buffer
		if _, err := dh.WriteTo(&buf); err != nil {
			t.Fatal(err)
		}
		parsed, err := ParseSpec(&buf)
		if err != nil {
			t.Fatal(err)
		}
		for _, h := range []*DirectoryHierarchy{dh, parsed} {
			e := h.Entries[len(h.Entries)-1]
			if path, _ := e.Path(); path != "b" {
				t.Fatalf("%q: expected the last entry to be b, got %q", tt.spec, path)
			}
			if got := e.allKeysMap()["uid"].Value(); got != tt.want {
				t.Errorf("%q: expected uid %q, got %q", tt.spec, tt.want, got)
			}
		}
	}
}
