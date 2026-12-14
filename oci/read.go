package oci

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/opencontainers/image-spec/identity"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/sirupsen/logrus"
	"github.com/vbatts/go-mtree"
	"github.com/vbatts/go-mtree/pkg/govis"
)

const (
	// maxSpecBlobSize and maxSpecSize are the most that is read for one spec,
	// compressed and not, as anyone who can push to a repository can add one.
	maxSpecBlobSize = 256 << 20
	maxSpecSize     = 1 << 30
)

// ErrNoArtifact is returned by ReadArtifact if there is no artifact for the
// image.
var ErrNoArtifact = errors.New("there are no mtree specs for the image")

// ReadArtifact returns an artifact of an image with its Blobs. The artifactType
// is either ArtifactTypeRootfs or ArtifactTypeLayers.
//
// If there are several then it is the one with the most keywords. Those without
// all of the required keywords are not used.
func ReadArtifact(ctx context.Context, src Store, img *Image, artifactType string, required ...mtree.Keyword) (*Artifact, error) {
	found, err := FindArtifacts(ctx, src, img, artifactType, nil)
	if err != nil {
		return nil, err
	}
	artifacts := slices.DeleteFunc(found, func(a *Artifact) bool {
		err := a.verify(img)
		if err != nil {
			logrus.Warnf("ignoring the artifact %s: %v", a.Descriptor.Digest, err)
		}
		return err != nil
	})
	if len(artifacts) == 0 {
		return nil, ErrNoArtifact
	}
	artifacts = slices.DeleteFunc(artifacts, func(a *Artifact) bool {
		return slices.ContainsFunc(required, func(kw mtree.Keyword) bool {
			return !slices.Contains(a.Keywords(), kw.Synonym())
		})
	})
	if len(artifacts) == 0 {
		return nil, fmt.Errorf("%w with the keywords %s", ErrNoArtifact, strings.Join(mtree.FromKeywords(required), ","))
	}
	// The order of referrers can be different each time.
	slices.SortFunc(artifacts, func(a, b *Artifact) int {
		return cmp.Or(
			cmp.Compare(len(b.Keywords()), len(a.Keywords())),
			cmp.Compare(a.Descriptor.Digest, b.Descriptor.Digest),
		)
	})
	artifact := artifacts[0]
	for _, other := range artifacts[1:] {
		if sameKeywords(artifact.Keywords(), mtree.FromKeywords(other.Keywords())) && !artifact.sameBlobs(other) {
			logrus.Warnf("there are several artifacts with the same keywords, using %s and not %s", artifact.Descriptor.Digest, other.Descriptor.Digest)
		}
	}
	for _, desc := range artifact.Manifest.Layers {
		blob, err := fetchMax(ctx, src, desc, maxSpecBlobSize)
		if err != nil {
			return nil, fmt.Errorf("artifact %s: %w", artifact.Descriptor.Digest, err)
		}
		artifact.Blobs = append(artifact.Blobs, blob)
	}
	return artifact, nil
}

// verify checks that the specs are said to be for the layers of the image. It
// cannot tell whether they are right, without creating them again.
func (a *Artifact) verify(img *Image) error {
	specs := a.Manifest.Layers
	for _, desc := range specs {
		if t, _, _ := strings.Cut(desc.MediaType, "+"); t != MediaTypeSpec {
			return fmt.Errorf("media type %q is not supported", desc.MediaType)
		}
	}
	if a.Manifest.ArtifactType == ArtifactTypeRootfs {
		if len(specs) != 1 {
			return fmt.Errorf("it has %d specs, rather than 1", len(specs))
		}
		if want := identity.ChainID(slices.Clone(img.DiffIDs())).String(); specs[0].Annotations[AnnotationRootfsChainID] != want {
			return errors.New("it is for other layers than those of the image")
		}
		return nil
	}
	if len(specs) != len(img.DiffIDs()) {
		return fmt.Errorf("it has %d specs, for %d layers", len(specs), len(img.DiffIDs()))
	}
	for i, desc := range specs {
		if desc.Annotations[AnnotationLayerDiffID] != img.DiffIDs()[i].String() {
			return fmt.Errorf("spec %d is not for that layer of the image", i)
		}
	}
	return nil
}

func (a *Artifact) sameBlobs(b *Artifact) bool {
	return slices.EqualFunc(a.Manifest.Layers, b.Manifest.Layers, func(x, y ocispec.Descriptor) bool {
		return x.Digest == y.Digest
	})
}

// Keywords returns the keywords that the specs were created with. Not all of
// these have to be used in a spec, such as xattr if there are none.
func (a *Artifact) Keywords() []mtree.Keyword {
	value := a.Manifest.Annotations[AnnotationKeywords]
	if value == "" {
		return nil
	}
	return mtree.ToKeywords(strings.Split(value, ","))
}

// SpecText returns the uncompressed text of one of the Blobs.
func (a *Artifact) SpecText(i int) ([]byte, error) {
	r, err := decompress(bytes.NewReader(a.Blobs[i]))
	if err != nil {
		return nil, err
	}
	defer r.Close()
	data, err := io.ReadAll(io.LimitReader(r, maxSpecSize+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxSpecSize {
		return nil, errors.New("the spec is too large")
	}
	return data, nil
}

// Spec returns one of the Blobs as a spec.
func (a *Artifact) Spec(i int) (*mtree.DirectoryHierarchy, error) {
	data, err := a.SpecText(i)
	if err != nil {
		return nil, fmt.Errorf("spec %s: %w", a.Manifest.Layers[i].Digest, err)
	}
	dh, err := mtree.ParseSpec(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("spec %s: %w", a.Manifest.Layers[i].Digest, err)
	}
	return dh, nil
}

// PathEntry is a path with its keywords, other than those without a value.
type PathEntry struct {
	// Path is relative to the root, which is ".".
	Path string
	Keys []mtree.KeyVal
}

// String returns the entry as a line of a spec, with the full path.
func (e PathEntry) String() string {
	return strings.Join(append([]string{EncodePath(e.Path)}, mtree.KeyValToString(e.Keys)...), " ")
}

// EncodePath returns a path in the form used for a spec, which is safe to print.
// It starts with "./", other than for the root.
func EncodePath(p string) string {
	enc, err := govis.Vis(p, mtree.DefaultVisFlags)
	if err != nil {
		enc = fmt.Sprintf("%q", p)
	}
	if p == "." {
		return enc
	}
	return "./" + enc
}

// LookupPath returns the entry for a path in the spec of a root filesystem. If
// recursive is set, then it is followed by the entries for all that is below it.
// The result is empty if there is no such path.
//
// Symlinks are followed, except for the last element of the path.
func LookupPath(spec *mtree.DirectoryHierarchy, p string, recursive bool) ([]PathEntry, error) {
	root, err := specTree(spec)
	if err != nil {
		return nil, err
	}
	u := union{root: root}
	real, n := u.lookup(p)
	if n == nil {
		return nil, nil
	}
	var entries []PathEntry
	n.walk(real, func(p string, n *node) bool {
		entries = append(entries, PathEntry{Path: p, Keys: n.keys})
		return recursive
	})
	return entries, nil
}
