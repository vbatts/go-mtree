package mtree

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/vbatts/go-mtree/pkg/govis"
)

// NewHierarchy returns an empty DirectoryHierarchy, to be populated with Add.
// Use this to create a spec in plain code, when there is no filesystem tree or
// archive to create it from.
func NewHierarchy() *DirectoryHierarchy {
	return &DirectoryHierarchy{}
}

// Add appends a FullType entry for path, with the given "keyword=value" pairs.
//
// The path is given in its plain form (it must not already be Vis encoded), and
// is always relative to the root of the hierarchy: it is cleaned as with
// CleanPath, and any leading "/" is dropped. Parent directories do not need to
// be added, but Compare and Check report any that are absent from the spec.
//
// Values are stored as provided, so whitespace within them must already be
// encoded (see govis.Vis and DefaultVisFlags). An error is returned, and nothing
// is added, for a keyval that could not be read back by ParseSpec.
func (dh *DirectoryHierarchy) Add(path string, keyvals ...KeyVal) error {
	if path == "" {
		return errors.New("path must not be empty")
	}
	for _, kv := range keyvals {
		if err := validateKeyVal(kv); err != nil {
			return fmt.Errorf("adding %q: %w", path, err)
		}
	}

	path = strings.TrimPrefix(filepath.ToSlash(CleanPath("/"+path)), "/")
	if path == "" {
		path = "."
	}
	name, err := govis.Vis(path, DefaultVisFlags)
	if err != nil {
		return fmt.Errorf("encoding path %q: %w", path, err)
	}
	// A "/" in the name is what distinguishes FullType from RelativeType once
	// this has been written out.
	if !strings.Contains(name, "/") {
		name = "./" + name
	}

	pos := len(dh.Entries)
	if pos > 0 {
		// Entries may have been removed or reordered by the caller.
		pos = max(pos, dh.Entries[pos-1].Pos+1)
	}
	dh.Entries = append(dh.Entries, Entry{
		Name:     name,
		Type:     FullType,
		Pos:      pos,
		Set:      dh.currentSet(),
		Keywords: keyValCopy(keyvals),
	})
	return nil
}

// currentSet returns the `/set` in effect at the end of the hierarchy, if any.
func (dh *DirectoryHierarchy) currentSet() *Entry {
	for i := len(dh.Entries) - 1; i >= 0; i-- {
		e := dh.Entries[i]
		switch e.Type {
		case SpecialType:
			switch e.Name {
			case "/set":
				return &e
			case "/unset":
				return nil
			}
		case RelativeType, FullType:
			return e.Set
		}
	}
	return nil
}

func validateKeyVal(kv KeyVal) error {
	s := string(kv)
	switch {
	case s == "" || strings.HasPrefix(s, "="):
		return fmt.Errorf("keyval %q has no keyword", s)
	case strings.ContainsFunc(s, unicode.IsSpace):
		return fmt.Errorf("keyval %q contains unencoded whitespace", s)
	case strings.HasSuffix(s, `\`):
		// ParseSpec would treat this as a line continuation.
		return fmt.Errorf("keyval %q ends with an unencoded backslash", s)
	}
	return nil
}
