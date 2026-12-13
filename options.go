package mtree

import (
	"io"
	"slices"
)

// WalkOptions configures the creation or validation of a DirectoryHierarchy.
// The zero value is not useful; use NewWalkOptions to obtain a properly
// initialised instance.
//
// Methods return the receiver so calls can be chained:
//
//	dh, err := mtree.NewWalkOptions().
//	    AddKeywords("sha256digest").
//	    RemoveKeywords("time").
//	    Walk("/path/to/dir")
type WalkOptions struct {
	keywords []Keyword
	excludes []ExcludeFunc
	fsEval   FsEval

	reproducible bool
}

// NewWalkOptions returns a WalkOptions initialised with DefaultKeywords and no
// excludes.
func NewWalkOptions() *WalkOptions {
	return &WalkOptions{
		keywords: append([]Keyword{}, DefaultKeywords...),
	}
}

// NewWalkOptionsFrom returns a WalkOptions initialised with the given keyword
// set. Use this when a keyword set other than DefaultKeywords is needed as the
// starting point (e.g. DefaultTarKeywords).
func NewWalkOptionsFrom(kws []Keyword) *WalkOptions {
	return &WalkOptions{
		keywords: append([]Keyword{}, kws...),
	}
}

// UseKeywords replaces the keyword set entirely with kws.
// "type" is always prepended if not already present, because the hierarchy
// traversal depends on it.
func (o *WalkOptions) UseKeywords(kws []Keyword) *WalkOptions {
	if !InKeywordSlice("type", kws) {
		o.keywords = append([]Keyword{"type"}, kws...)
	} else {
		o.keywords = append([]Keyword{}, kws...)
	}
	return o
}

// AddKeywords appends kws to the current keyword set, skipping duplicates.
func (o *WalkOptions) AddKeywords(kws ...Keyword) *WalkOptions {
	for _, kw := range kws {
		if !InKeywordSlice(kw, o.keywords) {
			o.keywords = append(o.keywords, kw)
		}
	}
	return o
}

// RemoveKeywords removes kws from the current keyword set.
// Passing the special value "all" clears the keyword set entirely.
func (o *WalkOptions) RemoveKeywords(kws ...Keyword) *WalkOptions {
	if InKeywordSlice("all", kws) {
		o.keywords = []Keyword{}
		return o
	}
	o.keywords = slices.DeleteFunc(o.keywords, func(kw Keyword) bool {
		return InKeywordSlice(kw, kws)
	})
	return o
}

// AddExclude appends an ExcludeFunc to the exclude list.
func (o *WalkOptions) AddExclude(fn ExcludeFunc) *WalkOptions {
	o.excludes = append(o.excludes, fn)
	return o
}

// SetFsEval sets a custom FsEval implementation. Passing nil restores the
// default (DefaultFsEval).
func (o *WalkOptions) SetFsEval(fsEval FsEval) *WalkOptions {
	o.fsEval = fsEval
	return o
}

// SetReproducible sets whether the same input always results in an identical
// spec, for example to refer to the spec by its digest.
//
// The header comments for the user, machine, tree and date are left out, and the
// entries of an archive are sorted rather than in an order that depends on that
// of the archive. The order of the keywords remains the one they are given in.
func (o *WalkOptions) SetReproducible(reproducible bool) *WalkOptions {
	o.reproducible = reproducible
	return o
}

// Keywords returns a copy of the current keyword set.
func (o *WalkOptions) Keywords() []Keyword {
	return slices.Clone(o.keywords)
}

// Excludes returns a copy of the current exclude list.
func (o *WalkOptions) Excludes() []ExcludeFunc {
	return slices.Clone(o.excludes)
}

// Walk creates a DirectoryHierarchy rooted at root using these options.
// Unless SetReproducible is used, it is equivalent to calling
// mtree.Walk(root, excludes, keywords, fsEval).
func (o *WalkOptions) Walk(root string) (*DirectoryHierarchy, error) {
	return walkHierarchy(root, o.excludes, o.keywords, o.fsEval, o.reproducible)
}

// TarStreamer creates a DirectoryHierarchy from a tar archive using these
// options. Unless SetReproducible is used, it is equivalent to calling
// mtree.NewTarStreamer(r, excludes, keywords).
//
// The FsEval does not apply to archives.
func (o *WalkOptions) TarStreamer(r io.Reader) Streamer {
	return newTarStreamer(r, o.Excludes(), o.Keywords(), o.reproducible)
}

// Check validates root against dh using these options. It is equivalent to
// calling mtree.Check(root, dh, keywords, fsEval), except that the excludes are
// also applied when walking root.
//
// Excludes do not filter dh, so a path that is excluded here but present in dh
// is reported as Missing.
func (o *WalkOptions) Check(root string, dh *DirectoryHierarchy) ([]InodeDelta, error) {
	return check(root, o.excludes, dh, o.keywords, o.fsEval)
}
