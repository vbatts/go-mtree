package oci

import (
	"slices"

	"github.com/vbatts/go-mtree"
)

// ChangeType is what a layer does to a path.
type ChangeType string

const (
	Added    ChangeType = "added"
	Modified ChangeType = "modified"
	Removed  ChangeType = "removed"

	// Rewritten is for a file that the layer has again, without a difference in
	// the keywords. This is not used for directories, as layers commonly have
	// those that lead to a file.
	Rewritten ChangeType = "rewritten"
)

// PathChange is a change to a path by a layer.
type PathChange struct {
	Layer int
	Type  ChangeType

	// Old and New are the entry before and after the layer. Old is nil if it was
	// added, and New if it was removed. Their paths are different from the one
	// asked for if that goes through symlinks, and from each other if a layer
	// changes these.
	Old, New *PathEntry
}

// PathHistory returns which layers changed a path in the root filesystem, given
// the specs of all layers. For a directory this is only about itself, and not
// about what is in it. The result is empty if the path is not in any layer.
func PathHistory(specs []*mtree.DirectoryHierarchy, p string) ([]PathChange, error) {
	u := newUnion()
	var changes []PathChange
	var old *PathEntry
	for i, spec := range specs {
		if err := u.add(spec); err != nil {
			return nil, err
		}
		var current *PathEntry
		rewritten := false
		if real, n := u.lookup(p); n != nil {
			// The keywords are for the final result, so not to be set in the tree.
			entry := node{keys: n.keys, implied: n.implied, layer: n.layer}
			if n.isDir() {
				entry.children = map[string]*node{}
			}
			entry.setImplied(u.used)
			current = &PathEntry{Path: real, Keys: entry.keys}
			rewritten = !n.isDir() && n.layer == u.layer
		}

		change := PathChange{Layer: i, Old: old, New: current}
		switch {
		case old == nil && current == nil:
			continue
		case old == nil:
			change.Type = Added
		case current == nil:
			change.Type = Removed
		case old.Path != current.Path || !sameKeys(old.Keys, current.Keys):
			change.Type = Modified
		case rewritten:
			change.Type = Rewritten
		default:
			continue
		}
		changes = append(changes, change)
		old = current
	}
	return changes, nil
}

func sameKeys(a, b []mtree.KeyVal) bool {
	if len(a) != len(b) {
		return false
	}
	for _, kv := range a {
		if !slices.Contains(b, kv) {
			return false
		}
	}
	return true
}
