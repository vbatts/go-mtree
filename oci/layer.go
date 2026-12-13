package oci

import (
	"fmt"
	"io"
	"slices"

	"github.com/vbatts/go-mtree"
)

// DefaultKeywords are the keywords of a spec, unless others are asked for.
var DefaultKeywords = []mtree.Keyword{"type", "mode", "uid", "gid", "size", "link", "sha256digest", "xattr"}

// Layer is one layer of an image.
type Layer struct {
	// Spec has the entries of the layer as they are stored, so including
	// whiteouts. See ReadLayer.
	Spec *mtree.DirectoryHierarchy

	// Open returns the uncompressed tar archive of the layer. It may be nil if
	// the Unioner does not need it.
	Open func() (io.ReadCloser, error)
}

// ReadLayer creates the spec of a layer from its uncompressed tar archive, and
// reads r to the end. If keywords is empty then DefaultKeywords are used.
//
// The spec is always the same for the same archive and keywords.
func ReadLayer(r io.Reader, keywords []mtree.Keyword) (*mtree.DirectoryHierarchy, error) {
	if keywords == nil || len(keywords) == 0 {
		keywords = DefaultKeywords
	}
	// These are for recognizing hardlinks to a file in a lower layer, and
	// directories that are only part of a path.
	for _, required := range []mtree.Keyword{"type", "link", "mode"} {
		if !slices.Contains(keywords, required) {
			return nil, fmt.Errorf("keyword %q is required for the spec of a layer", required)
		}
	}

	str := mtree.NewWalkOptionsFrom(keywords).SetReproducible(true).TarStreamer(r)
	defer str.Close()
	if _, err := io.Copy(io.Discard, str); err != nil {
		return nil, err
	}
	// There can be padding after the end of the archive.
	if _, err := io.Copy(io.Discard, r); err != nil {
		return nil, err
	}
	return str.Hierarchy()
}
