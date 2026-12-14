package oci

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"runtime"
	"slices"
	"strings"

	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"oras.land/oras-go/v2/content"
)

// Media types of images that are not in the OCI format.
const (
	dockerManifestList  = "application/vnd.docker.distribution.manifest.list.v2+json"
	dockerManifest      = "application/vnd.docker.distribution.manifest.v2+json"
	dockerConfig        = "application/vnd.docker.container.image.v1+json"
	dockerLayer         = "application/vnd.docker.image.rootfs.diff.tar"
	dockerLayerGzip     = "application/vnd.docker.image.rootfs.diff.tar.gzip"
	dockerForeignLayer  = "application/vnd.docker.image.rootfs.foreign.diff.tar.gzip"
	nondistributable    = "application/vnd.oci.image.layer.nondistributable.v1.tar"
	unknownMediaType    = "application/octet-stream"
	maxMetadataSize     = 16 << 20
	zstdMediaTypeSuffix = "+zstd"
	gzipMediaTypeSuffix = "+gzip"
)

var layerMediaTypes = []string{
	ocispec.MediaTypeImageLayer,
	ocispec.MediaTypeImageLayerGzip,
	ocispec.MediaTypeImageLayerZstd,
	nondistributable,
	nondistributable + gzipMediaTypeSuffix,
	nondistributable + zstdMediaTypeSuffix,
	dockerLayer,
	dockerLayerGzip,
	dockerForeignLayer,
}

// Image is an image for one platform.
type Image struct {
	// Descriptor is for the manifest. It is the subject of the artifacts.
	Descriptor ocispec.Descriptor
	Manifest   ocispec.Manifest
	Config     ocispec.Image

	source Source
}

// DiffIDs returns the digests of the uncompressed layers, lowest first.
func (img *Image) DiffIDs() []digest.Digest { return img.Config.RootFS.DiffIDs }

// ParsePlatform parses a platform such as linux/amd64 or linux/arm/v7.
func ParsePlatform(s string) (*ocispec.Platform, error) {
	parts := strings.Split(s, "/")
	if len(parts) < 2 || len(parts) > 3 || slices.Contains(parts, "") {
		return nil, fmt.Errorf("platform %q is not in the form os/arch[/variant]", s)
	}
	p := &ocispec.Platform{OS: parts[0], Architecture: parts[1]}
	if len(parts) == 3 {
		p.Variant = parts[2]
	}
	return p, nil
}

func platformString(p *ocispec.Platform) string {
	s := p.OS + "/" + p.Architecture
	if p.Variant != "" {
		s += "/" + p.Variant
	}
	return s
}

// defaultPlatform is the one of the host, with linux for the hosts that run
// containers in a virtual machine.
func defaultPlatform() *ocispec.Platform {
	p := &ocispec.Platform{OS: runtime.GOOS, Architecture: runtime.GOARCH}
	if p.OS != "windows" {
		p.OS = "linux"
	}
	return p
}

func samePlatform(a, b *ocispec.Platform) bool {
	return a.OS == b.OS && a.Architecture == b.Architecture && variant(a) == variant(b)
}

// variant returns the variant of a platform, with the default one if there is
// none.
func variant(p *ocispec.Platform) string {
	if p.Variant != "" {
		return p.Variant
	}
	switch p.Architecture {
	case "arm":
		return "v7"
	case "arm64":
		return "v8"
	case "amd64":
		return "v1"
	}
	return ""
}

// LoadImage reads the manifest and config of an image. The name is a tag or
// digest. If it is for an image with several platforms then this returns the
// one for platform, or for the host if platform is nil.
func LoadImage(ctx context.Context, src Source, name string, platform *ocispec.Platform) (*Image, error) {
	desc, err := src.Resolve(ctx, name)
	if err != nil {
		return nil, err
	}
	data, err := fetch(ctx, src, &desc)
	if err != nil {
		return nil, err
	}

	fromIndex := false
	if desc.MediaType == ocispec.MediaTypeImageIndex || desc.MediaType == dockerManifestList {
		var index ocispec.Index
		if err := json.Unmarshal(data, &index); err != nil {
			return nil, fmt.Errorf("index %s: %w", desc.Digest, err)
		}
		selected, err := selectPlatform(index.Manifests, platform)
		if err != nil {
			return nil, fmt.Errorf("index %s: %w", desc.Digest, err)
		}
		desc = selected
		fromIndex = desc.Platform != nil
		if data, err = fetch(ctx, src, &desc); err != nil {
			return nil, err
		}
	}

	if desc.MediaType != ocispec.MediaTypeImageManifest && desc.MediaType != dockerManifest {
		return nil, fmt.Errorf("%s is not an image, but %q", desc.Digest, desc.MediaType)
	}
	img := &Image{
		// Without what is only about this one reference to the manifest.
		Descriptor: ocispec.Descriptor{MediaType: desc.MediaType, Digest: desc.Digest, Size: desc.Size},
		source:     src,
	}
	if err := json.Unmarshal(data, &img.Manifest); err != nil {
		return nil, fmt.Errorf("manifest %s: %w", desc.Digest, err)
	}
	config := img.Manifest.Config
	if config.MediaType != ocispec.MediaTypeImageConfig && config.MediaType != dockerConfig {
		return nil, fmt.Errorf("manifest %s is not for a container image, as its config is %q", desc.Digest, config.MediaType)
	}
	if data, err = fetch(ctx, src, &config); err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}
	if err := json.Unmarshal(data, &img.Config); err != nil {
		return nil, fmt.Errorf("config %s: %w", config.Digest, err)
	}

	if platform != nil && !fromIndex {
		got := img.Config.Platform
		if got.Variant == "" {
			got.Variant = platform.Variant // commonly not set
		}
		if !samePlatform(&got, platform) {
			return nil, fmt.Errorf("the image is for %s, not %s", platformString(&img.Config.Platform), platformString(platform))
		}
	}

	if len(img.Manifest.Layers) == 0 {
		return nil, errors.New("the image has no layers")
	}
	if layers, ids := len(img.Manifest.Layers), len(img.DiffIDs()); layers != ids {
		return nil, fmt.Errorf("the manifest has %d layers, but the config has %d", layers, ids)
	}
	for i, layer := range img.Manifest.Layers {
		if !slices.Contains(layerMediaTypes, layer.MediaType) {
			return nil, fmt.Errorf("layer %d: media type %q is not supported", i, layer.MediaType)
		}
		if err := img.DiffIDs()[i].Validate(); err != nil {
			return nil, fmt.Errorf("layer %d: diff_id: %w", i, err)
		}
	}
	return img, nil
}

// selectPlatform returns the manifest for a platform.
func selectPlatform(manifests []ocispec.Descriptor, platform *ocispec.Platform) (ocispec.Descriptor, error) {
	want := platform
	if want == nil {
		want = defaultPlatform()
	}
	var available []string
	var without []ocispec.Descriptor
	for _, desc := range manifests {
		switch {
		case desc.Platform == nil:
			without = append(without, desc)
		case samePlatform(desc.Platform, want):
			return desc, nil
		case desc.Platform.OS != "unknown": // such as attestations
			available = append(available, platformString(desc.Platform))
		}
	}
	if len(available) == 0 && len(without) == 1 {
		return without[0], nil
	}
	return ocispec.Descriptor{}, fmt.Errorf("no image for %s, only for: %s", platformString(want), strings.Join(available, ", "))
}

// fetch returns the verified content of a manifest or config. If the media type
// of the descriptor is not known then it is set from the content.
func fetch(ctx context.Context, src Source, desc *ocispec.Descriptor) ([]byte, error) {
	data, err := fetchMax(ctx, src, *desc, maxMetadataSize)
	if err != nil {
		return nil, err
	}

	// This is so for a digest that is not in the index.json of a layout.
	if desc.MediaType == unknownMediaType || desc.MediaType == "" {
		var manifest struct {
			MediaType string          `json:"mediaType"`
			Layers    json.RawMessage `json:"layers"`
			Manifests json.RawMessage `json:"manifests"`
		}
		if err := json.Unmarshal(data, &manifest); err != nil {
			return nil, fmt.Errorf("%s is not a manifest: %w", desc.Digest, err)
		}
		switch {
		case manifest.MediaType != "":
			desc.MediaType = manifest.MediaType
		case manifest.Manifests != nil:
			desc.MediaType = ocispec.MediaTypeImageIndex
		case manifest.Layers != nil:
			desc.MediaType = ocispec.MediaTypeImageManifest
		}
	}
	return data, nil
}

// fetchMax returns the verified content of a descriptor, if it is not too large.
func fetchMax(ctx context.Context, src Source, desc ocispec.Descriptor, maxSize int64) ([]byte, error) {
	if desc.Size > maxSize {
		return nil, fmt.Errorf("%s is too large: %d bytes", desc.Digest, desc.Size)
	}
	rc, err := src.Fetch(ctx, desc)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	data, err := content.ReadAll(rc, desc)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", desc.Digest, err)
	}
	return data, nil
}

// openLayer returns the uncompressed tar archive of a layer. Once it is read to
// the end it is verified against both digests of the layer, and gives an error
// instead of io.EOF if it does not match.
func (img *Image) openLayer(ctx context.Context, i int) (io.ReadCloser, error) {
	desc := img.Manifest.Layers[i]
	rc, err := img.source.Fetch(ctx, desc)
	if err != nil {
		return nil, err
	}
	blob := content.NewVerifyReader(&contextReader{ctx: ctx, r: rc}, desc)
	tr, err := decompress(blob)
	if err != nil {
		rc.Close()
		return nil, err
	}
	return &layerReader{
		blob:     blob,
		tar:      tr,
		rc:       rc,
		diffID:   img.DiffIDs()[i],
		verifier: img.DiffIDs()[i].Verifier(),
	}, nil
}

type layerReader struct {
	blob     *content.VerifyReader
	tar      io.ReadCloser
	rc       io.ReadCloser
	diffID   digest.Digest
	verifier digest.Verifier
}

func (r *layerReader) Read(p []byte) (int, error) {
	n, err := r.tar.Read(p)
	r.verifier.Write(p[:n]) //nolint:errcheck // never fails
	if err == io.EOF {
		if verr := r.verify(); verr != nil {
			err = verr
		}
	}
	return n, err
}

func (r *layerReader) verify() error {
	if _, err := io.Copy(io.Discard, r.blob); err != nil {
		return err
	}
	if err := r.blob.Verify(); err != nil {
		return fmt.Errorf("layer blob: %w", err)
	}
	if !r.verifier.Verified() {
		return fmt.Errorf("the uncompressed layer does not match its diff_id %s", r.diffID)
	}
	return nil
}

func (r *layerReader) Close() error {
	return errors.Join(r.tar.Close(), r.rc.Close())
}

// contextReader stops reading once the context is done, as reading a file does
// not do that by itself.
type contextReader struct {
	ctx context.Context
	r   io.Reader
}

func (r *contextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(p)
}
