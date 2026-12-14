package oci

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/vbatts/go-mtree"
	"github.com/vbatts/go-mtree/pkg/govis"
)

// Unioner creates the spec of the root filesystem that results from applying
// the layers of an image.
type Unioner interface {
	// Union applies the layers, which are ordered from the lowest to the
	// highest, as in an image manifest.
	Union(ctx context.Context, layers []Layer) (*mtree.DirectoryHierarchy, error)

	// Name identifies the implementation, as results may differ between them.
	Name() string
}

const (
	whiteoutPrefix = ".wh."
	// whiteoutMetaPrefix is for names that have a meaning of their own.
	whiteoutMetaPrefix = whiteoutPrefix + whiteoutPrefix
	whiteoutOpaque     = whiteoutMetaPrefix + ".opq"

	// maxSymlinks is how many symlinks are followed for one path, as on Linux.
	maxSymlinks = 40
)

// impliedDirKeyVals are for directories that are not in any layer themselves,
// but only as part of a path. These are the defaults of containerd.
var impliedDirKeyVals = []mtree.KeyVal{"mode=0755", "uid=0", "gid=0"}

// SpecUnioner is a Unioner that only uses the Spec of each layer, and neither
// the content of the layers nor the filesystem.
//
// It follows the image-spec, and containerd where that leaves things open:
// paths in a layer that go through a symlink of a lower layer are followed,
// unless the layer has an entry for the directory itself.
//
// It differs from containerd in that:
//   - a whiteout never removes a file of its own layer, as per the image-spec
//   - a file of a lower layer is replaced if a layer has paths below it, but not
//     the directory itself, which is an error in containerd
//   - the order of entries within a layer is not taken into account, which only
//     matters if a layer has the same path both directly and through a symlink
type SpecUnioner struct{}

var _ Unioner = SpecUnioner{}

// Name implements Unioner.
func (SpecUnioner) Name() string { return "go-mtree/oci.SpecUnioner" }

// Union implements Unioner.
func (SpecUnioner) Union(ctx context.Context, layers []Layer) (*mtree.DirectoryHierarchy, error) {
	u := newUnion()
	for _, layer := range layers {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if err := u.add(layer.Spec); err != nil {
			return nil, err
		}
	}
	u.root.setImplied(u.used)
	return u.root.hierarchy()
}

// node is a file or directory, and has its children if it is a directory.
type node struct {
	keys     []mtree.KeyVal
	children map[string]*node // nil if not a directory

	// layer is the one that the node is from.
	layer int
	// implied is for a directory that is only part of the path of others.
	implied bool
}

func newDir(keys []mtree.KeyVal, layer int) *node {
	return &node{
		keys:     keys,
		children: map[string]*node{},
		layer:    layer,
		implied:  len(keys) == 0,
	}
}

func (n *node) isDir() bool { return n.children != nil }

func (n *node) value(kw mtree.Keyword) string {
	for _, kv := range n.keys {
		if kv.Keyword() == kw {
			return kv.Value()
		}
	}
	return ""
}

// link returns the target of a symlink or an unresolved hardlink.
func (n *node) link() (string, error) {
	return govis.Unvis(n.value("link"), mtree.DefaultVisFlags)
}

func (n *node) isSymlink() bool { return n.value("type") == "link" }

// isHardlink is whether the node is a hardlink to a path that was not in the
// layer. The others have the keys of their target instead of a link.
func (n *node) isHardlink() bool {
	return n.value("type") == "file" && n.value("link") != ""
}

// specTree returns the entries of a spec as a tree.
func specTree(dh *mtree.DirectoryHierarchy) (*node, error) {
	root := newDir(nil, 0)
	for _, e := range dh.Entries {
		if e.Type != mtree.RelativeType && e.Type != mtree.FullType {
			continue
		}
		p, err := e.Path()
		if err != nil {
			return nil, fmt.Errorf("path of entry %q: %w", e.Name, err)
		}
		keys := slices.Clone(e.AllKeys())

		dir, name := root, ""
		if p != "." {
			parts := strings.Split(p, "/")
			name = parts[len(parts)-1]
			for _, part := range parts[:len(parts)-1] {
				next := dir.children[part]
				if next == nil {
					next = newDir(nil, 0)
					dir.children[part] = next
				}
				if !next.isDir() {
					return nil, fmt.Errorf("%q is in %q, which is not a directory", p, part)
				}
				dir = next
			}
		}

		switch existing := dir.children[name]; {
		case !e.IsDir():
			if p == "." || existing != nil {
				return nil, fmt.Errorf("%q has conflicting entries", p)
			}
			dir.children[name] = &node{keys: keys}
		default:
			// A directory that is not in the layer itself has only a type.
			if len(keys) <= 1 {
				keys = nil
			}
			n := newDir(keys, 0)
			if p == "." {
				n = root
			} else if existing != nil {
				if !existing.isDir() {
					return nil, fmt.Errorf("%q has conflicting entries", p)
				}
				n = existing
			} else {
				dir.children[name] = n
			}
			if keys != nil {
				n.keys, n.implied = keys, false
			}
		}
	}
	return root, nil
}

type union struct {
	root  *node
	layer int             // the number of layers so far
	used  []mtree.Keyword // in any of the layers
}

func newUnion() *union { return &union{root: newDir(nil, 0)} }

// add applies the spec of the next layer.
func (u *union) add(spec *mtree.DirectoryHierarchy) error {
	i := u.layer
	if spec == nil {
		return fmt.Errorf("layer %d: no spec", i)
	}
	for _, kw := range spec.UsedKeywords() {
		if kw == "nlink" {
			// Links can be added and removed by any layer.
			return fmt.Errorf("layer %d: keyword %q is not supported", i, kw)
		}
		if !slices.Contains(u.used, kw) {
			u.used = append(u.used, kw)
		}
	}
	tree, err := specTree(spec)
	if err != nil {
		return fmt.Errorf("layer %d: %w", i, err)
	}
	u.layer++ // a node of layer 0 is what there is before any layer
	if err := u.apply(tree); err != nil {
		return fmt.Errorf("layer %d: %w", i, err)
	}
	return nil
}

func (u *union) apply(tree *node) error {
	// The targets are what they were before this layer.
	if err := u.resolveHardlinks(tree, "."); err != nil {
		return err
	}
	u.applyDir(u.root, tree, ".")
	return nil
}

// resolveHardlinks gives hardlinks to a file in a lower layer the keys of that
// file. They keep these if the target is changed or removed later on.
func (u *union) resolveHardlinks(n *node, p string) error {
	for _, name := range slices.Sorted(maps.Keys(n.children)) {
		c, p := n.children[name], path.Join(p, name)
		if c.isDir() {
			if err := u.resolveHardlinks(c, p); err != nil {
				return err
			}
			continue
		}
		if !c.isHardlink() {
			continue
		}
		linkname, err := c.link()
		if err != nil {
			return fmt.Errorf("hardlink %q: %w", p, err)
		}
		_, target := u.lookup(linkname)
		if target == nil || target.isDir() {
			return fmt.Errorf("hardlink %q: target %q is not a file in this or a lower layer", p, linkname)
		}
		c.keys = target.keys
	}
	return nil
}

// lookup finds a path, and returns it without any symlinks. These are followed
// except for the last element, as for the target of a hardlink or for lstat(2).
func (u *union) lookup(p string) (string, *node) {
	p = path.Clean("/" + p)
	if p == "/" {
		return ".", u.root
	}
	dir, dirPath, _ := u.followDir(path.Dir(p), false)
	if dir == nil {
		return "", nil
	}
	return path.Join(dirPath, path.Base(p)), dir.children[path.Base(p)]
}

var errSymlinkLoop = errors.New("too many levels of symbolic links")

// followDir finds the directory that an absolute path leads to, with symlinks
// followed within the root. If create is set then directories that do not exist
// are created, in the place of a file if need be. Otherwise it returns nil for
// these. The path that is returned has no symlinks, and is relative to the root.
func (u *union) followDir(p string, create bool) (*node, string, error) {
	todo := strings.Split(p, "/")
	stack := []*node{u.root}
	names := []string{"."}
	links := 0
	for len(todo) > 0 {
		name := todo[0]
		todo = todo[1:]
		dir := stack[len(stack)-1]
		switch name {
		case "", ".":
			continue
		case "..":
			if len(stack) > 1 {
				stack, names = stack[:len(stack)-1], names[:len(names)-1]
			}
			continue
		}
		next := dir.children[name]
		if next != nil && next.isSymlink() {
			if links++; links > maxSymlinks {
				return nil, "", errSymlinkLoop
			}
			target, err := next.link()
			if err != nil {
				return nil, "", err
			}
			if path.IsAbs(target) {
				stack, names = stack[:1], names[:1]
			}
			todo = append(strings.Split(target, "/"), todo...)
			continue
		}
		if next == nil || !next.isDir() {
			if !create {
				return nil, "", nil
			}
			next = newDir(nil, u.layer)
			dir.children[name] = next
		}
		stack, names = append(stack, next), append(names, name)
	}
	return stack[len(stack)-1], path.Join(names...), nil
}

// applyDir applies the directory from of a layer to the directory to, both of
// which are at path p.
func (u *union) applyDir(to, from *node, p string) {
	if !from.implied {
		to.keys, to.layer, to.implied = from.keys, u.layer, false
	}

	// Whiteouts are only for lower layers, so it does not matter where they are
	// in the layer.
	names := slices.Sorted(maps.Keys(from.children))
	for _, name := range names {
		if name == whiteoutOpaque {
			to.removeLower(u.layer)
		} else if hidden, ok := strings.CutPrefix(name, whiteoutPrefix); ok && !strings.HasPrefix(name, whiteoutMetaPrefix) {
			if c := to.children[hidden]; c != nil && c.removeLower(u.layer) {
				delete(to.children, hidden)
			}
		}
	}

	for _, name := range names {
		if strings.HasPrefix(name, whiteoutPrefix) {
			continue
		}
		c, p := from.children[name], path.Join(p, name)
		existing := to.children[name]
		switch {
		case !c.isDir():
			to.children[name] = &node{keys: c.keys, layer: u.layer}
		case existing != nil && existing.isDir():
			u.applyDir(existing, c, p)
		case existing != nil && existing.isSymlink() && c.implied:
			target, _, err := u.followDir("/"+p, true)
			if err != nil {
				// It leads nowhere, so there is only the path itself.
				target = newDir(nil, u.layer)
				to.children[name] = target
			}
			u.applyDir(target, c, p)
		default:
			dir := newDir(nil, u.layer)
			to.children[name] = dir
			u.applyDir(dir, c, p)
		}
	}
}

// removeLower removes the children that are not from the given layer, and
// returns whether the node itself is to be removed as well.
func (n *node) removeLower(layer int) bool {
	for name, c := range n.children {
		if c.removeLower(layer) {
			delete(n.children, name)
		}
	}
	return n.layer != layer && len(n.children) == 0
}

// setImplied completes the directories that are not in any layer, with those of
// the keywords that are in use.
func (n *node) setImplied(used []mtree.Keyword) {
	if !n.isDir() {
		return
	}
	if n.implied {
		n.keys = []mtree.KeyVal{"type=dir"}
		for _, kv := range impliedDirKeyVals {
			if slices.Contains(used, kv.Keyword()) {
				n.keys = append(n.keys, kv)
			}
		}
	}
	for _, c := range n.children {
		c.setImplied(used)
	}
}

// walk calls fn for the node and then for all below it, unless fn returns false.
func (n *node) walk(p string, fn func(p string, n *node) bool) {
	if !fn(p, n) {
		return
	}
	for _, name := range slices.Sorted(maps.Keys(n.children)) {
		n.children[name].walk(path.Join(p, name), fn)
	}
}
