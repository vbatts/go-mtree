package oci

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/opencontainers/go-digest"
	"github.com/opencontainers/image-spec/specs-go"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/vbatts/go-mtree"
	"oras.land/oras-go/v2/registry/remote/auth"
	"oras.land/oras-go/v2/registry/remote/credentials"
)

// testLayout is an OCI image layout that is written directly, as some of the
// tests are for what is not valid.
type testLayout struct {
	t     *testing.T
	dir   string
	index ocispec.Index
}

func newTestLayout(t *testing.T) *testLayout {
	l := &testLayout{t: t, dir: t.TempDir()}
	l.index.SchemaVersion = 2
	require.NoError(t, os.MkdirAll(filepath.Join(l.dir, "blobs", "sha256"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(l.dir, "oci-layout"), []byte(`{"imageLayoutVersion":"1.0.0"}`), 0o644))
	l.writeIndex()
	return l
}

func (l *testLayout) writeIndex() {
	data, err := json.Marshal(l.index)
	require.NoError(l.t, err)
	require.NoError(l.t, os.WriteFile(filepath.Join(l.dir, "index.json"), data, 0o644))
}

func (l *testLayout) path(d digest.Digest) string {
	return filepath.Join(l.dir, "blobs", d.Algorithm().String(), d.Encoded())
}

func (l *testLayout) blob(mediaType string, data []byte) ocispec.Descriptor {
	desc := ocispec.Descriptor{MediaType: mediaType, Digest: digest.FromBytes(data), Size: int64(len(data))}
	require.NoError(l.t, os.WriteFile(l.path(desc.Digest), data, 0o644))
	return desc
}

func (l *testLayout) json(mediaType string, v any) ocispec.Descriptor {
	data, err := json.Marshal(v)
	require.NoError(l.t, err)
	return l.blob(mediaType, data)
}

func (l *testLayout) tag(desc ocispec.Descriptor, name string) {
	desc.Annotations = map[string]string{ocispec.AnnotationRefName: name}
	l.index.Manifests = append(l.index.Manifests, desc)
	l.writeIndex()
}

// image adds an image. The function edit can change it first.
func (l *testLayout) image(platform string, layers [][]byte, edit func(*ocispec.Manifest, *ocispec.Image)) ocispec.Descriptor {
	p, err := ParsePlatform(platform)
	require.NoError(l.t, err)
	config := ocispec.Image{Platform: *p}
	config.RootFS.Type = "layers"
	manifest := ocispec.Manifest{
		Versioned: specs.Versioned{SchemaVersion: 2},
		MediaType: ocispec.MediaTypeImageManifest,
	}
	kinds := []Compression{Gzip, Zstd, None}
	for i, layer := range layers {
		compressed, suffix, _, err := kinds[i%len(kinds)].compress(layer)
		require.NoError(l.t, err)
		manifest.Layers = append(manifest.Layers, l.blob(ocispec.MediaTypeImageLayer+suffix, compressed))
		config.RootFS.DiffIDs = append(config.RootFS.DiffIDs, digest.FromBytes(layer))
	}
	if edit != nil {
		edit(&manifest, &config)
	}
	if manifest.Config.Digest == "" {
		manifest.Config = l.json(ocispec.MediaTypeImageConfig, config)
	}
	desc := l.json(ocispec.MediaTypeImageManifest, manifest)
	desc.Platform = p
	return desc
}

func testImageLayers(t *testing.T) [][]byte {
	return [][]byte{
		archive(t, dir("./"), dir("etc/"), file("etc/a", "a"), file("etc/b", "b")),
		archive(t, whiteout("etc/.wh.a"), hardlink("etc/c", "etc/b")),
		archive(t, file("etc/b", "new"), symlink("d", "etc")),
	}
}

func loadAndCreate(t *testing.T, name string, platform *ocispec.Platform, open OpenOptions, opts CreateOptions) (*Image, *Artifacts, error) {
	t.Helper()
	ref, err := ParseReference(name)
	require.NoError(t, err)
	src, err := ref.Open(context.Background(), open)
	if err != nil {
		return nil, nil, err
	}
	img, err := LoadImage(context.Background(), src, ref.Name, platform)
	if err != nil {
		return nil, nil, err
	}
	artifacts, err := Create(context.Background(), img, opts)
	return img, artifacts, err
}

func parseBlob(t *testing.T, data []byte) *mtree.DirectoryHierarchy {
	t.Helper()
	r, err := decompress(bytes.NewReader(data))
	require.NoError(t, err)
	defer r.Close()
	dh, err := mtree.ParseSpec(r)
	require.NoError(t, err)
	return dh
}

func TestCreate(t *testing.T) {
	l := newTestLayout(t)
	layers := testImageLayers(t)
	desc := l.image("linux/amd64", layers, nil)
	l.tag(desc, "v1")

	for _, compression := range []Compression{"", None, Gzip, Zstd} {
		t.Run("compression="+string(compression), func(t *testing.T) {
			opts := CreateOptions{Compression: compression, Version: "v0"}
			img, artifacts, err := loadAndCreate(t, "oci:"+l.dir+":v1", nil, OpenOptions{}, opts)
			require.NoError(t, err)

			suffix, ext := "+gzip", ".gz"
			switch compression {
			case None:
				suffix, ext = "", ""
			case Zstd:
				suffix, ext = "+zstd", ".zst"
			}

			for _, a := range []*Artifact{artifacts.Rootfs, artifacts.Layers} {
				assert.Equal(t, digest.FromBytes(a.Content), a.Descriptor.Digest)
				assert.EqualValues(t, len(a.Content), a.Descriptor.Size)
				var manifest ocispec.Manifest
				require.NoError(t, json.Unmarshal(a.Content, &manifest))
				assert.Equal(t, a.Manifest, manifest)
				assert.Equal(t, a.Descriptor.ArtifactType, manifest.ArtifactType)
				assert.Equal(t, digest.FromString("{}"), manifest.Config.Digest)
				assert.Equal(t, map[string]string{
					"io.github.vbatts.mtree.keywords": "type,mode,uid,gid,size,link,sha256digest,xattr",
					"io.github.vbatts.mtree.version":  "v0",
				}, manifest.Annotations)
				// The platform and annotations are not part of the subject.
				assert.Equal(t, &ocispec.Descriptor{MediaType: desc.MediaType, Digest: desc.Digest, Size: desc.Size}, manifest.Subject)
				require.Len(t, a.Blobs, len(manifest.Layers))
				for i, d := range manifest.Layers {
					assert.Equal(t, "application/vnd.mtree.v1"+suffix, d.MediaType)
					assert.Equal(t, digest.FromBytes(a.Blobs[i]), d.Digest)
					assert.EqualValues(t, len(a.Blobs[i]), d.Size)
				}
			}

			d0, d1, d2 := digest.FromBytes(layers[0]), digest.FromBytes(layers[1]), digest.FromBytes(layers[2])
			assert.Equal(t, "application/vnd.mtree.rootfs.v1", artifacts.Rootfs.Descriptor.ArtifactType)
			require.Len(t, artifacts.Rootfs.Blobs, 1)
			assert.Equal(t, map[string]string{
				"io.github.vbatts.mtree.rootfs.chainid": digest.FromString(digest.FromString(d0.String()+" "+d1.String()).String() + " " + d2.String()).String(),
				"io.github.vbatts.mtree.rootfs.diffids": fmt.Sprintf("%s,%s,%s", d0, d1, d2),
				"io.github.vbatts.mtree.union.impl":     "go-mtree/oci.SpecUnioner",
				"org.opencontainers.image.title":        "rootfs.mtree" + ext,
			}, artifacts.Rootfs.Manifest.Layers[0].Annotations)
			paths := written(t, parseBlob(t, artifacts.Rootfs.Blobs[0]))
			got := map[string]string{}
			for p, keys := range paths {
				got[p] = strings.Join(keys, " ")
			}
			assert.Len(t, got, 5)
			assert.Contains(t, got["etc/b"], "size=3 ")
			assert.Contains(t, got["etc/c"], "size=1 ")
			assert.Contains(t, got["d"], "link=etc")

			assert.Equal(t, "application/vnd.mtree.layers.v1", artifacts.Layers.Descriptor.ArtifactType)
			require.Len(t, artifacts.Layers.Blobs, 3)
			for i, d := range artifacts.Layers.Manifest.Layers {
				assert.Equal(t, map[string]string{
					"io.github.vbatts.mtree.layer.digest":    img.Manifest.Layers[i].Digest.String(),
					"io.github.vbatts.mtree.layer.diffid":    digest.FromBytes(layers[i]).String(),
					"io.github.vbatts.mtree.layer.index":     fmt.Sprint(i),
					"io.github.vbatts.mtree.layer.mediatype": img.Manifest.Layers[i].MediaType,
					"org.opencontainers.image.title":         fmt.Sprintf("layer-%d.mtree%s", i, ext),
				}, d.Annotations)
			}
			assert.Contains(t, written(t, parseBlob(t, artifacts.Layers.Blobs[1])), "etc/.wh.a")

			_, again, err := loadAndCreate(t, "oci:"+l.dir+":v1", nil, OpenOptions{}, opts)
			require.NoError(t, err)
			assert.Equal(t, artifacts, again)
		})
	}

	t.Run("only one", func(t *testing.T) {
		_, all, err := loadAndCreate(t, "oci:"+l.dir+":v1", nil, OpenOptions{}, CreateOptions{})
		require.NoError(t, err)
		_, rootfs, err := loadAndCreate(t, "oci:"+l.dir+":v1", nil, OpenOptions{}, CreateOptions{SkipLayers: true})
		require.NoError(t, err)
		assert.Equal(t, &Artifacts{Rootfs: all.Rootfs}, rootfs)
		_, layers, err := loadAndCreate(t, "oci:"+l.dir+":v1", nil, OpenOptions{}, CreateOptions{SkipRootfs: true})
		require.NoError(t, err)
		assert.Equal(t, &Artifacts{Layers: all.Layers}, layers)
		_, _, err = loadAndCreate(t, "oci:"+l.dir+":v1", nil, OpenOptions{}, CreateOptions{SkipRootfs: true, SkipLayers: true})
		assert.Error(t, err)
	})

	t.Run("directory", func(t *testing.T) {
		_, a, err := loadAndCreate(t, "oci:"+l.dir+":v1", nil, OpenOptions{}, CreateOptions{})
		require.NoError(t, err)
		out := filepath.Join(t.TempDir(), "a", "b")
		require.NoError(t, a.WriteDir(out))
		entries, err := os.ReadDir(out)
		require.NoError(t, err)
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		assert.Equal(t, []string{"layer-0.mtree.gz", "layer-1.mtree.gz", "layer-2.mtree.gz", "layers.json", "rootfs.json", "rootfs.mtree.gz"}, names)
		data, err := os.ReadFile(filepath.Join(out, "rootfs.json"))
		require.NoError(t, err)
		assert.Equal(t, a.Rootfs.Content, data)
		assert.ErrorContains(t, a.WriteDir(out), "not empty")
	})
}

// A layer that is not what the manifest and config say has to be an error, and
// not just a different spec.
func TestCreateMismatch(t *testing.T) {
	layers := testImageLayers(t)
	for name, tc := range map[string]struct {
		edit func(*testLayout, *ocispec.Manifest, *ocispec.Image)
		err  string
	}{
		"diff_id": {
			edit: func(_ *testLayout, _ *ocispec.Manifest, c *ocispec.Image) {
				c.RootFS.DiffIDs[1] = digest.FromString("other")
			},
			err: "layer 1 .* does not match its diff_id",
		},
		"swapped layers": {
			edit: func(_ *testLayout, m *ocispec.Manifest, _ *ocispec.Image) {
				m.Layers[0], m.Layers[1] = m.Layers[1], m.Layers[0]
			},
			err: "does not match its diff_id",
		},
		"blob of the same size": {
			edit: func(l *testLayout, m *ocispec.Manifest, _ *ocispec.Image) {
				data := bytes.Replace(layers[2], []byte("new"), []byte("old"), 1)
				require.NoError(l.t, os.WriteFile(l.path(m.Layers[2].Digest), data, 0o644))
			},
			err: "layer 2 .* layer blob: .*digest",
		},
		"truncated between entries": {
			edit: func(l *testLayout, m *ocispec.Manifest, _ *ocispec.Image) {
				// Without the last entry and the end of archive marker, which is
				// still a valid archive.
				require.NoError(l.t, os.Truncate(l.path(m.Layers[2].Digest), int64(len(layers[2])-3*512)))
			},
			err: "layer 2",
		},
		"truncated gzip": {
			edit: func(l *testLayout, m *ocispec.Manifest, _ *ocispec.Image) {
				require.NoError(l.t, os.Truncate(l.path(m.Layers[0].Digest), m.Layers[0].Size-20))
			},
			err: "layer 0",
		},
		"missing blob": {
			edit: func(l *testLayout, m *ocispec.Manifest, _ *ocispec.Image) {
				require.NoError(l.t, os.Remove(l.path(m.Layers[1].Digest)))
			},
			err: "layer 1 .*not found",
		},
		"number of layers": {
			edit: func(_ *testLayout, m *ocispec.Manifest, _ *ocispec.Image) { m.Layers = m.Layers[:2] },
			err:  "manifest has 2 layers, but the config has 3",
		},
		"no layers": {
			edit: func(_ *testLayout, m *ocispec.Manifest, c *ocispec.Image) {
				m.Layers, c.RootFS.DiffIDs = nil, nil
			},
			err: "no layers",
		},
		"invalid diff_id": {
			edit: func(_ *testLayout, _ *ocispec.Manifest, c *ocispec.Image) { c.RootFS.DiffIDs[0] = "sha256:no" },
			err:  "layer 0: diff_id",
		},
		"layer media type": {
			edit: func(_ *testLayout, m *ocispec.Manifest, _ *ocispec.Image) {
				m.Layers[0].MediaType += "+encrypted"
			},
			err: "layer 0: media type .* not supported",
		},
		"not a container image": {
			edit: func(l *testLayout, m *ocispec.Manifest, _ *ocispec.Image) {
				m.Config = l.blob(ocispec.MediaTypeEmptyJSON, []byte("{}"))
			},
			err: "not for a container image",
		},
	} {
		t.Run(name, func(t *testing.T) {
			l := newTestLayout(t)
			l.tag(l.image("linux/amd64", layers, func(m *ocispec.Manifest, c *ocispec.Image) { tc.edit(l, m, c) }), "v1")
			_, artifacts, err := loadAndCreate(t, "oci:"+l.dir+":v1", nil, OpenOptions{}, CreateOptions{})
			require.Error(t, err)
			assert.Regexp(t, tc.err, err.Error())
			assert.Nil(t, artifacts)
		})
	}
}

func TestCreateCanceled(t *testing.T) {
	l := newTestLayout(t)
	l.tag(l.image("linux/amd64", testImageLayers(t), nil), "v1")
	ref, err := ParseReference("oci:" + l.dir)
	require.NoError(t, err)
	src, err := ref.Open(context.Background(), OpenOptions{})
	require.NoError(t, err)
	img, err := LoadImage(context.Background(), src, ref.Name, nil)
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = Create(ctx, img, CreateOptions{})
	assert.ErrorIs(t, err, context.Canceled)
}

func TestLoadImagePlatform(t *testing.T) {
	l := newTestLayout(t)
	amd64 := l.image("linux/amd64", [][]byte{archive(t, file("amd64", ""))}, nil)
	arm64 := l.image("linux/arm64/v8", [][]byte{archive(t, file("arm64", ""))}, nil)
	armv6 := l.image("linux/arm/v6", [][]byte{archive(t, file("armv6", ""))}, nil)
	armv7 := l.image("linux/arm/v7", [][]byte{archive(t, file("armv7", ""))}, nil)
	attestation := l.image("unknown/unknown", [][]byte{archive(t)}, nil)
	index := l.json(ocispec.MediaTypeImageIndex, ocispec.Index{
		Versioned: specs.Versioned{SchemaVersion: 2},
		Manifests: []ocispec.Descriptor{attestation, armv6, amd64, arm64, armv7},
	})
	l.tag(index, "multi")
	single := l.image("linux/amd64", [][]byte{archive(t, file("single", ""))}, nil)
	l.tag(single, "single")
	noPlatform := arm64
	noPlatform.Platform = nil
	l.tag(l.json(ocispec.MediaTypeImageIndex, ocispec.Index{Manifests: []ocispec.Descriptor{noPlatform}}), "without")
	l.tag(l.json(ocispec.MediaTypeImageIndex, ocispec.Index{}), "empty")

	for _, tc := range []struct {
		name, platform string
		want           ocispec.Descriptor
		err            string
	}{
		{name: ":multi", platform: "linux/amd64", want: amd64},
		{name: ":multi", platform: "linux/arm64", want: arm64},
		{name: ":multi", platform: "linux/arm", want: armv7},
		{name: ":multi", platform: "linux/arm/v6", want: armv6},
		{name: ":multi", platform: "linux/s390x", err: "no image for linux/s390x, only for: linux/arm/v6, linux/amd64, linux/arm64/v8, linux/arm/v7"},
		{name: ":single", want: single},
		{name: ":single", platform: "linux/amd64", want: single},
		{name: ":single", platform: "linux/arm64", err: "the image is for linux/amd64, not linux/arm64"},
		{name: ":without", want: arm64},
		{name: ":without", platform: "linux/arm64", want: arm64},
		{name: ":without", platform: "linux/amd64", err: "not linux/amd64"},
		{name: ":empty", platform: "linux/amd64", err: "no image for"},
		{name: ":missing", err: "not found"},
		{name: "", err: "tag or digest is required"},
		{name: "@" + index.Digest.String(), platform: "linux/amd64", want: amd64},
		// This one is not in index.json.
		{name: "@" + arm64.Digest.String(), want: arm64},
		{name: "@" + amd64.Digest.String(), platform: "linux/arm64", err: "not linux/arm64"},
	} {
		t.Run(tc.name+" "+tc.platform, func(t *testing.T) {
			var platform *ocispec.Platform
			if tc.platform != "" {
				var err error
				platform, err = ParsePlatform(tc.platform)
				require.NoError(t, err)
			}
			ref, err := ParseReference("oci:" + l.dir + tc.name)
			require.NoError(t, err)
			src, err := ref.Open(context.Background(), OpenOptions{})
			require.NoError(t, err)
			img, err := LoadImage(context.Background(), src, ref.Name, platform)
			if tc.err != "" {
				assert.ErrorContains(t, err, tc.err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, ocispec.Descriptor{MediaType: tc.want.MediaType, Digest: tc.want.Digest, Size: tc.want.Size}, img.Descriptor)
		})
	}
}

// serve serves the layout as the repository test/app, with basic
// authentication if there is a password.
func (l *testLayout) serve(password string) string {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, got, _ := r.BasicAuth(); got != password {
			w.Header().Set("WWW-Authenticate", `Basic realm="test"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		kind, name, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/v2/test/app/"), "/")
		for _, desc := range l.index.Manifests {
			if desc.Annotations[ocispec.AnnotationRefName] == name {
				name = desc.Digest.String()
			}
		}
		var data []byte
		d, err := digest.Parse(name)
		if err == nil {
			data, err = os.ReadFile(l.path(d))
		}
		if err != nil {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if kind == "manifests" {
			var manifest struct {
				MediaType string `json:"mediaType"`
			}
			assert.NoError(l.t, json.Unmarshal(data, &manifest))
			w.Header().Set("Content-Type", manifest.MediaType)
		}
		w.Header().Set("Docker-Content-Digest", name)
		w.Header().Set("Content-Length", fmt.Sprint(len(data)))
		if r.Method != http.MethodHead {
			_, _ = io.Copy(w, bytes.NewReader(data))
		}
	}))
	l.t.Cleanup(srv.Close)
	return strings.TrimPrefix(srv.URL, "http://")
}

func TestCreateFromRegistry(t *testing.T) {
	l := newTestLayout(t)
	desc := l.image("linux/amd64", testImageLayers(t), nil)
	l.tag(l.json(ocispec.MediaTypeImageIndex, ocispec.Index{
		Versioned: specs.Versioned{SchemaVersion: 2},
		MediaType: ocispec.MediaTypeImageIndex,
		Manifests: []ocispec.Descriptor{desc},
	}), "v1")
	amd64 := &ocispec.Platform{OS: "linux", Architecture: "amd64"}
	_, want, err := loadAndCreate(t, "oci:"+l.dir+":v1", amd64, OpenOptions{}, CreateOptions{})
	require.NoError(t, err)

	host := l.serve("")
	none := OpenOptions{Credentials: credentials.NewMemoryStore()}
	for _, name := range []string{":v1", "@" + desc.Digest.String()} {
		_, got, err := loadAndCreate(t, host+"/test/app"+name, amd64, none, CreateOptions{})
		require.NoError(t, err)
		assert.Equal(t, want, got)
	}
	_, _, err = loadAndCreate(t, host+"/test/app:v2", amd64, none, CreateOptions{})
	assert.ErrorContains(t, err, "not found")

	host = l.serve("secret")
	_, _, err = loadAndCreate(t, host+"/test/app:v1", amd64, none, CreateOptions{})
	assert.ErrorContains(t, err, "credential not found")
	store := credentials.NewMemoryStore()
	require.NoError(t, store.Put(context.Background(), host, auth.Credential{Username: "user", Password: "secret"}))
	_, got, err := loadAndCreate(t, host+"/test/app:v1", amd64, OpenOptions{Credentials: store}, CreateOptions{})
	require.NoError(t, err)
	assert.Equal(t, want, got)
}

func TestParseReference(t *testing.T) {
	d := digest.FromString("").String()
	for s, tc := range map[string]struct {
		want Reference
		str  string
	}{
		"debian":                       {Reference{"", "docker.io", "library/debian", "latest"}, "docker.io/library/debian:latest"},
		"debian:testing":               {Reference{"", "docker.io", "library/debian", "testing"}, "docker.io/library/debian:testing"},
		"moby/buildkit":                {Reference{"", "docker.io", "moby/buildkit", "latest"}, "docker.io/moby/buildkit:latest"},
		"localhost/app":                {Reference{"", "localhost", "app", "latest"}, "localhost/app:latest"},
		"localhost:5000/a/b:c":         {Reference{"", "localhost:5000", "a/b", "c"}, "localhost:5000/a/b:c"},
		"registry.example/app@" + d:    {Reference{"", "registry.example", "app", d}, "registry.example/app@" + d},
		"registry.example/app:v1@" + d: {Reference{"", "registry.example", "app", d}, "registry.example/app@" + d},
		"oci:./dir":                    {Reference{Layout: "./dir"}, "oci:./dir"},
		"oci:./dir:v1":                 {Reference{Layout: "./dir", Name: "v1"}, "oci:./dir:v1"},
		"oci:/a@b/c:v1":                {Reference{Layout: "/a@b/c", Name: "v1"}, "oci:/a@b/c:v1"},
		"oci:dir:docker.io/app:v1":     {Reference{Layout: "dir", Name: "docker.io/app:v1"}, "oci:dir:docker.io/app:v1"},
		"oci:dir@" + d:                 {Reference{Layout: "dir", Name: d}, "oci:dir@" + d},
		"oci:dir:v1@" + d:              {Reference{Layout: "dir", Name: d}, "oci:dir@" + d},
	} {
		got, err := ParseReference(s)
		if assert.NoError(t, err, s) {
			assert.Equal(t, tc.want, got, s)
			assert.Equal(t, tc.str, got.String(), s)
		}
	}
	for _, s := range []string{"", "oci:", "oci::v1", "registry.example/App", "registry.example/app:a b", "registry.example/app@sha256:no"} {
		_, err := ParseReference(s)
		assert.Error(t, err, s)
	}
}

func TestLayerKeywords(t *testing.T) {
	got, err := layerKeywords([]mtree.Keyword{"type", "mode", "link", "sha256", "sha256digest", "type", "xattrs"})
	require.NoError(t, err)
	assert.Equal(t, []mtree.Keyword{"type", "mode", "link", "sha256digest", "xattr"}, got)
	_, err = layerKeywords([]mtree.Keyword{"type", "mode", "link", "sha265digest"})
	assert.ErrorContains(t, err, `unknown keyword "sha265digest"`)
	_, err = layerKeywords([]mtree.Keyword{"type", "mode"})
	assert.ErrorContains(t, err, `"link" is required`)
}
