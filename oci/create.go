package oci

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/opencontainers/go-digest"
	"github.com/opencontainers/image-spec/identity"
	"github.com/opencontainers/image-spec/specs-go"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/sirupsen/logrus"
	"github.com/vbatts/go-mtree"
	"golang.org/x/sync/errgroup"
)

const (
	// MediaTypeSpec is the media type of an mtree spec. It is followed by +gzip
	// or +zstd if the spec is compressed.
	MediaTypeSpec = "application/vnd.mtree.v1"

	// ArtifactTypeRootfs is for an artifact with the spec of the root
	// filesystem of an image.
	ArtifactTypeRootfs = "application/vnd.mtree.rootfs.v1"

	// ArtifactTypeLayers is for an artifact with the spec of each layer of an
	// image, in the same order.
	ArtifactTypeLayers = "application/vnd.mtree.layers.v1"
)

const annotationPrefix = "io.github.vbatts.mtree."

// Annotations of the artifacts.
const (
	// On the manifest of either artifact.
	AnnotationKeywords = annotationPrefix + "keywords"
	AnnotationVersion  = annotationPrefix + "version"

	// On the spec of the root filesystem.
	AnnotationRootfsChainID = annotationPrefix + "rootfs.chainid"
	AnnotationRootfsDiffIDs = annotationPrefix + "rootfs.diffids"
	AnnotationUnioner       = annotationPrefix + "union.impl"

	// On the spec of each layer.
	AnnotationLayerDigest    = annotationPrefix + "layer.digest"
	AnnotationLayerDiffID    = annotationPrefix + "layer.diffid"
	AnnotationLayerIndex     = annotationPrefix + "layer.index"
	AnnotationLayerMediaType = annotationPrefix + "layer.mediatype"
)

// layerConcurrency is how many layers are read at once. Reading a layer can take
// up as much temporary space as the largest file in it.
const layerConcurrency = 4

// CreateOptions are the options of Create. The zero value is for the defaults.
type CreateOptions struct {
	// Keywords are those to have in the specs. The default is DefaultKeywords.
	Keywords []mtree.Keyword

	// Compression is for the specs. The default is Gzip.
	Compression Compression

	// Unioner is for the spec of the root filesystem. The default is
	// SpecUnioner.
	Unioner Unioner

	// SkipRootfs and SkipLayers are for leaving out one of the artifacts.
	SkipRootfs bool
	SkipLayers bool

	// Version is the version of the program, to have in the artifacts.
	Version string
}

// Artifact is an artifact about an image, which is the subject of its manifest.
type Artifact struct {
	// Descriptor is for Content, which is the encoded Manifest.
	Descriptor ocispec.Descriptor
	Manifest   ocispec.Manifest
	Content    []byte

	// Blobs are the contents of Manifest.Layers.
	Blobs [][]byte
}

// Artifacts are those created for an image. An artifact is nil if it was left
// out.
type Artifacts struct {
	Rootfs *Artifact
	Layers *Artifact
}

// Create creates the specs of an image. This reads all of its layers, and fails
// if any of these does not match the digests in the manifest and config.
//
// The result is always the same for the same image and options, for the same
// version of this module.
func Create(ctx context.Context, img *Image, opts CreateOptions) (*Artifacts, error) {
	if opts.SkipRootfs && opts.SkipLayers {
		return nil, errors.New("nothing to create, as both the rootfs and the layers are left out")
	}
	keywords, err := layerKeywords(opts.Keywords)
	if err != nil {
		return nil, err
	}

	layers := make([]Layer, len(img.Manifest.Layers))
	group, gctx := errgroup.WithContext(ctx)
	group.SetLimit(layerConcurrency)
	for i := range layers {
		group.Go(func() error {
			desc := img.Manifest.Layers[i]
			logrus.Debugf("reading layer %d: %s, %d bytes", i, desc.Digest, desc.Size)
			spec, err := img.readLayer(gctx, i, keywords)
			if err != nil {
				return fmt.Errorf("layer %d (%s): %w", i, desc.Digest, err)
			}
			layers[i] = Layer{
				Spec: spec,
				Open: func() (io.ReadCloser, error) { return img.openLayer(ctx, i) },
			}
			return nil
		})
	}
	if err := group.Wait(); err != nil {
		return nil, err
	}

	annotations := map[string]string{
		AnnotationKeywords: strings.Join(mtree.FromKeywords(keywords), ","),
	}
	if opts.Version != "" {
		annotations[AnnotationVersion] = opts.Version
	}

	var artifacts Artifacts
	if !opts.SkipLayers {
		b := artifactBuilder{compression: opts.Compression}
		for i, layer := range layers {
			desc := img.Manifest.Layers[i]
			err := b.add(layer.Spec, fmt.Sprintf("layer-%d.mtree", i), map[string]string{
				AnnotationLayerDigest:    desc.Digest.String(),
				AnnotationLayerDiffID:    img.DiffIDs()[i].String(),
				AnnotationLayerIndex:     strconv.Itoa(i),
				AnnotationLayerMediaType: desc.MediaType,
			})
			if err != nil {
				return nil, fmt.Errorf("layer %d: %w", i, err)
			}
		}
		if artifacts.Layers, err = b.build(ArtifactTypeLayers, img.Descriptor, annotations); err != nil {
			return nil, err
		}
	}

	if !opts.SkipRootfs {
		unioner := opts.Unioner
		if unioner == nil {
			unioner = SpecUnioner{}
		}
		rootfs, err := unioner.Union(ctx, layers)
		if err != nil {
			return nil, fmt.Errorf("rootfs: %w", err)
		}
		b := artifactBuilder{compression: opts.Compression}
		err = b.add(rootfs, "rootfs.mtree", map[string]string{
			AnnotationRootfsChainID: identity.ChainID(img.DiffIDs()).String(),
			AnnotationRootfsDiffIDs: joinDigests(img.DiffIDs()),
			AnnotationUnioner:       unioner.Name(),
		})
		if err != nil {
			return nil, fmt.Errorf("rootfs: %w", err)
		}
		if artifacts.Rootfs, err = b.build(ArtifactTypeRootfs, img.Descriptor, annotations); err != nil {
			return nil, err
		}
	}
	return &artifacts, nil
}

func (img *Image) readLayer(ctx context.Context, i int, keywords []mtree.Keyword) (*mtree.DirectoryHierarchy, error) {
	r, err := img.openLayer(ctx, i)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	return ReadLayer(r, keywords)
}

func joinDigests(digests []digest.Digest) string {
	list := make([]string, len(digests))
	for i, d := range digests {
		list[i] = d.String()
	}
	return strings.Join(list, ",")
}

type artifactBuilder struct {
	compression Compression
	descs       []ocispec.Descriptor
	blobs       [][]byte
}

// add adds a spec. The annotations are for its descriptor.
func (b *artifactBuilder) add(dh *mtree.DirectoryHierarchy, title string, annotations map[string]string) error {
	var buf bytes.Buffer
	if _, err := dh.WriteTo(&buf); err != nil {
		return err
	}
	blob, suffix, ext, err := b.compression.compress(buf.Bytes())
	if err != nil {
		return err
	}
	annotations[ocispec.AnnotationTitle] = title + ext
	b.descs = append(b.descs, ocispec.Descriptor{
		MediaType:   MediaTypeSpec + suffix,
		Digest:      digest.FromBytes(blob),
		Size:        int64(len(blob)),
		Annotations: annotations,
	})
	b.blobs = append(b.blobs, blob)
	return nil
}

func (b *artifactBuilder) build(artifactType string, subject ocispec.Descriptor, annotations map[string]string) (*Artifact, error) {
	empty := ocispec.DescriptorEmptyJSON
	empty.Data = nil
	manifest := ocispec.Manifest{
		Versioned:    specs.Versioned{SchemaVersion: 2},
		MediaType:    ocispec.MediaTypeImageManifest,
		ArtifactType: artifactType,
		Config:       empty,
		Layers:       b.descs,
		Subject:      &subject,
		Annotations:  annotations,
	}
	data, err := json.Marshal(manifest)
	if err != nil {
		return nil, err
	}
	return &Artifact{
		Descriptor: ocispec.Descriptor{
			MediaType:    manifest.MediaType,
			ArtifactType: artifactType,
			Digest:       digest.FromBytes(data),
			Size:         int64(len(data)),
		},
		Manifest: manifest,
		Content:  data,
		Blobs:    b.blobs,
	}, nil
}

// WriteDir writes the specs to a directory, along with the manifest of each
// artifact as rootfs.json and layers.json. The directory is created if it does
// not exist, and is otherwise required to be empty.
func (a *Artifacts) WriteDir(dir string) error {
	if err := checkEmptyDir(dir); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	for name, artifact := range map[string]*Artifact{"rootfs.json": a.Rootfs, "layers.json": a.Layers} {
		if artifact == nil {
			continue
		}
		for i, desc := range artifact.Manifest.Layers {
			file := filepath.Join(dir, desc.Annotations[ocispec.AnnotationTitle])
			if err := os.WriteFile(file, artifact.Blobs[i], 0o644); err != nil {
				return err
			}
		}
		if err := os.WriteFile(filepath.Join(dir, name), artifact.Content, 0o644); err != nil {
			return err
		}
	}
	return nil
}

// checkEmptyDir fails if there is anything in dir. It is fine if there is no
// such directory.
func checkEmptyDir(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if len(entries) > 0 {
		return fmt.Errorf("directory %q is not empty", dir)
	}
	return nil
}
