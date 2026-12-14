package oci

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/vbatts/go-mtree"
)

// CompareRootfs returns the differences between the root filesystems of two
// images, sorted by path. Only the keywords that both artifacts were created
// with are compared, and these are returned as well. If any keywords are given
// then others are not compared.
func CompareRootfs(a, b *Artifact, only ...mtree.Keyword) ([]mtree.InodeDelta, []mtree.Keyword, error) {
	keywords := slices.DeleteFunc(a.Keywords(), func(kw mtree.Keyword) bool {
		return !slices.Contains(b.Keywords(), kw) ||
			len(only) > 0 && !slices.ContainsFunc(only, func(o mtree.Keyword) bool { return o.Synonym() == kw })
	})
	if len(keywords) == 0 {
		return nil, nil, errors.New("the specs have no keywords in common to compare")
	}
	specA, err := a.Spec(0)
	if err != nil {
		return nil, nil, err
	}
	specB, err := b.Spec(0)
	if err != nil {
		return nil, nil, err
	}
	deltas, err := mtree.Compare(specA, specB, keywords)
	if err != nil {
		return nil, nil, err
	}
	sortDeltas(deltas)
	return deltas, keywords, nil
}

// CheckOptions are the options of CheckDir.
type CheckOptions struct {
	// Keywords are those to check. The default is all that the artifact was
	// created with, and it cannot have others.
	Keywords []mtree.Keyword

	// IgnoreExtra is for not returning what is in the directory but not in the
	// image.
	IgnoreExtra bool

	// OneFileSystem is for leaving out other filesystems that are mounted in the
	// directory, including where they are mounted.
	OneFileSystem bool
}

// CheckDir returns the differences between the root filesystem of an image and a
// directory, sorted by path. The directory is not changed.
func CheckDir(dir string, rootfs *Artifact, opts CheckOptions) ([]mtree.InodeDelta, error) {
	// Not only the keywords that are used in the spec: if an image has no xattr
	// at all, then one in the directory is still a difference.
	keywords := rootfs.Keywords()
	if len(opts.Keywords) > 0 {
		var selected []mtree.Keyword
		for _, kw := range opts.Keywords {
			kw = kw.Synonym()
			if !slices.Contains(keywords, kw) {
				return nil, fmt.Errorf("the spec was created without the keyword %q", kw)
			}
			selected = append(selected, kw)
		}
		keywords = selected
	}
	spec, err := rootfs.Spec(0)
	if err != nil {
		return nil, err
	}

	// A symlink would otherwise be taken for the root itself.
	if dir, err = filepath.EvalSymlinks(dir); err != nil {
		return nil, err
	}
	if info, err := os.Stat(dir); err != nil {
		return nil, err
	} else if !info.IsDir() {
		return nil, fmt.Errorf("%s is not a directory", dir)
	}
	walk := mtree.NewWalkOptionsFrom(nil).UseKeywords(keywords)
	var excluded []string
	if opts.OneFileSystem {
		isMount, err := mtree.ExcludeMountPoints(dir)
		if err != nil {
			return nil, err
		}
		walk.AddExclude(func(p string, info os.FileInfo) bool {
			if !isMount(p, info) {
				return false
			}
			if rel, err := filepath.Rel(dir, p); err == nil {
				excluded = append(excluded, filepath.ToSlash(rel))
			}
			return true
		})
	}
	actual, err := walk.Walk(dir)
	if err != nil {
		return nil, err
	}
	deltas, err := mtree.Compare(spec, actual, keywords)
	if err != nil {
		return nil, err
	}

	var results []mtree.InodeDelta
	for _, d := range deltas {
		switch d.Type() {
		case mtree.Extra:
			if opts.IgnoreExtra {
				continue
			}
		case mtree.Missing:
			if slices.ContainsFunc(excluded, func(mount string) bool {
				return d.Path() == mount || strings.HasPrefix(d.Path(), mount+"/")
			}) {
				continue
			}
		case mtree.Modified:
			keys := d.DiffPtr()
			isDir := d.New().IsDir()
			*keys = slices.DeleteFunc(*keys, func(kd mtree.KeyDelta) bool {
				return kd.Type() == mtree.Extra &&
					// Layers have no size for directories, it is up to the filesystem.
					(kd.Name() == "size" && isDir ||
						// This is set by the host, and not part of the image.
						kd.Name() == "xattr.security.selinux")
			})
			if len(*keys) == 0 {
				continue
			}
		}
		results = append(results, d)
	}
	sortDeltas(results)
	return results, nil
}

// sortDeltas sorts by path, as mtree.Compare returns them in any order.
func sortDeltas(deltas []mtree.InodeDelta) {
	slices.SortFunc(deltas, func(a, b mtree.InodeDelta) int { return cmp.Compare(a.Path(), b.Path()) })
	for _, d := range deltas {
		slices.SortFunc(d.Diff(), func(a, b mtree.KeyDelta) int { return cmp.Compare(a.Name(), b.Name()) })
	}
}
