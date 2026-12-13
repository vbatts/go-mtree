package oci

import (
	"cmp"
	"maps"
	"path"
	"slices"

	"github.com/vbatts/go-mtree"
	"github.com/vbatts/go-mtree/pkg/govis"
)

// hierarchy returns the spec for a tree. It is always the same for the same
// tree, and lists files before directories like mtree.Walk does.
func (n *node) hierarchy() (*mtree.DirectoryHierarchy, error) {
	w := specWriter{dh: &mtree.DirectoryHierarchy{}}
	set := mtree.Entry{Type: mtree.SpecialType, Name: "/set", Keywords: commonKeyVals(n)}
	w.add(set)
	w.set = &w.dh.Entries[0]
	if err := w.addTree(n, ".", ".", nil); err != nil {
		return nil, err
	}
	return w.dh, nil
}

type specWriter struct {
	dh  *mtree.DirectoryHierarchy
	set *mtree.Entry
}

func (w *specWriter) add(e mtree.Entry) {
	e.Pos = len(w.dh.Entries)
	w.dh.Entries = append(w.dh.Entries, e)
}

func (w *specWriter) addTree(n *node, name, p string, parent *mtree.Entry) error {
	encName, err := govis.Vis(name, mtree.DefaultVisFlags)
	if err != nil {
		return err
	}
	e := &mtree.Entry{
		Type:   mtree.RelativeType,
		Name:   encName,
		Parent: parent,
		Set:    w.set,
	}
	for _, kv := range n.keys {
		if !slices.Contains(w.set.Keywords, kv) {
			e.Keywords = append(e.Keywords, kv)
		}
	}
	if !n.isDir() {
		w.add(*e)
		return nil
	}

	encPath, err := govis.Vis(p, mtree.DefaultVisFlags)
	if err != nil {
		return err
	}
	comment := mtree.Entry{Type: mtree.CommentType, Raw: "# " + encPath}
	w.add(mtree.Entry{Type: mtree.BlankType})
	w.add(comment)
	w.add(*e)
	names := slices.SortedFunc(maps.Keys(n.children), func(a, b string) int {
		aDir, bDir := n.children[a].isDir(), n.children[b].isDir()
		if aDir != bDir {
			if aDir {
				return 1
			}
			return -1
		}
		return cmp.Compare(a, b)
	})
	for _, name := range names {
		if err := w.addTree(n.children[name], name, path.Join(p, name), e); err != nil {
			return err
		}
	}
	w.add(comment)
	w.add(mtree.Entry{Type: mtree.DotDotType, Name: ".."})
	return nil
}

// commonKeyVals returns what to have in the /set: the most common owner and
// mode, provided that every entry has that keyword, as it would otherwise apply
// to those without.
func commonKeyVals(root *node) []mtree.KeyVal {
	total := 0
	counts := map[mtree.Keyword]map[mtree.KeyVal]int{"uid": {}, "gid": {}, "mode": {}}
	var count func(n *node)
	count = func(n *node) {
		total++
		for _, kv := range n.keys {
			if c, ok := counts[kv.Keyword()]; ok {
				c[kv]++
			}
		}
		for _, c := range n.children {
			count(c)
		}
	}
	count(root)

	set := []mtree.KeyVal{"type=file"}
	for _, kw := range []mtree.Keyword{"uid", "gid", "mode"} {
		sum := 0
		var best mtree.KeyVal
		for _, kv := range slices.Sorted(maps.Keys(counts[kw])) {
			sum += counts[kw][kv]
			if best == "" || counts[kw][kv] > counts[kw][best] {
				best = kv
			}
		}
		if sum == total {
			set = append(set, best)
		}
	}
	return set
}
