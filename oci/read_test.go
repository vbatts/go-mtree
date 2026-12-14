package oci

import (
	"archive/tar"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/vbatts/go-mtree"
)

func createArtifacts(t *testing.T, opts CreateOptions, layers ...[]byte) *Artifacts {
	t.Helper()
	l := newTestLayout(t)
	l.tag(l.image("linux/amd64", layers, nil), "v1")
	_, img := openTestStore(t, "oci:"+l.dir)
	artifacts, err := Create(t.Context(), img, opts)
	require.NoError(t, err)
	return artifacts
}

func TestReadArtifact(t *testing.T) {
	shortPushDelay(t)
	l := newTestLayout(t)
	l.tag(l.image("linux/amd64", testImageLayers(t), nil), "v1")
	store, img := openTestStore(t, "oci:"+l.dir)

	_, err := ReadArtifact(t.Context(), store, img, ArtifactTypeRootfs)
	assert.ErrorIs(t, err, ErrNoArtifact)

	push := func(opts CreateOptions, edit func(*Artifact)) *Artifacts {
		artifacts, err := Create(t.Context(), img, opts)
		require.NoError(t, err)
		if edit != nil {
			for _, a := range []**Artifact{&artifacts.Rootfs, &artifacts.Layers} {
				edit(*a)
				b := artifactBuilder{descs: (*a).Manifest.Layers, blobs: (*a).Blobs}
				*a, err = b.build((*a).Manifest.ArtifactType, *(*a).Manifest.Subject, (*a).Manifest.Annotations)
				require.NoError(t, err)
			}
		}
		_, err = artifacts.Push(t.Context(), store)
		require.NoError(t, err)
		return artifacts
	}
	// These are for something else than the image, so are not used.
	push(CreateOptions{}, func(a *Artifact) {
		for _, desc := range a.Manifest.Layers {
			delete(desc.Annotations, AnnotationRootfsChainID)
			delete(desc.Annotations, AnnotationLayerDiffID)
		}
	})
	push(CreateOptions{Version: "a"}, func(a *Artifact) { a.Manifest.Layers[0].MediaType = "text/plain" })
	push(CreateOptions{Version: "b"}, func(a *Artifact) {
		a.Manifest.Layers = append(a.Manifest.Layers, a.Manifest.Layers[0])
		a.Blobs = append(a.Blobs, a.Blobs[0])
	})
	for _, artifactType := range []string{ArtifactTypeRootfs, ArtifactTypeLayers} {
		_, err = ReadArtifact(t.Context(), store, img, artifactType)
		assert.ErrorIs(t, err, ErrNoArtifact, artifactType)
	}

	push(CreateOptions{Keywords: []mtree.Keyword{"type", "link", "mode"}}, nil)
	want := push(CreateOptions{Compression: Zstd}, nil)
	push(CreateOptions{Keywords: []mtree.Keyword{"type", "link", "mode", "size"}}, nil)
	for _, want := range []*Artifact{want.Rootfs, want.Layers} {
		got, err := ReadArtifact(t.Context(), store, img, want.Manifest.ArtifactType)
		require.NoError(t, err)
		assert.Equal(t, want.Content, got.Content, "the one with the most keywords")
		assert.Equal(t, want.Blobs, got.Blobs)
		assert.Equal(t, DefaultKeywords, got.Keywords())
	}

	// Having what is required comes before having the most.
	other := push(CreateOptions{Keywords: []mtree.Keyword{"type", "link", "mode", "sha1"}}, nil)
	got, err := ReadArtifact(t.Context(), store, img, ArtifactTypeRootfs, "sha1")
	require.NoError(t, err)
	assert.Equal(t, other.Rootfs.Content, got.Content)
	_, err = ReadArtifact(t.Context(), store, img, ArtifactTypeRootfs, "sha1", "size")
	assert.ErrorIs(t, err, ErrNoArtifact)
	assert.ErrorContains(t, err, "sha1,size")

	// A blob that is not what the manifest says is an error.
	desc := want.Rootfs.Manifest.Layers[0]
	require.NoError(t, os.WriteFile(l.path(desc.Digest), bytes.Repeat([]byte("x"), int(desc.Size)), 0o644))
	_, err = ReadArtifact(t.Context(), store, img, ArtifactTypeRootfs)
	assert.ErrorContains(t, err, "digest")
}

func TestLookupPath(t *testing.T) {
	spec, err := createArtifacts(t, CreateOptions{},
		archive(t, dir("usr"), dir("usr/bin"), file("usr/bin/sh", "1"), symlink("bin", "usr/bin"), symlink("usr/bin/ash", "sh"),
			symlink("loop", "loop"), dir("d e"), file("d e/new\nline", "2"), file("d e/x\xff", "3")),
	).Rootfs.Spec(0)
	require.NoError(t, err)

	for _, tc := range []struct {
		path      string
		recursive bool
		want      []string
	}{
		{"/", false, []string{". " + dirKeys}},
		{"usr/bin/sh", false, []string{"./usr/bin/sh " + fileKeys("1")}},
		{"/bin/sh", false, []string{"./usr/bin/sh " + fileKeys("1")}},
		{"/bin/../../../usr/./bin/ash", false, []string{"./usr/bin/ash " + symlinkKeys("sh")}},
		{"/bin", false, []string{"./bin " + symlinkKeys("usr/bin")}},
		{"/bin", true, []string{"./bin " + symlinkKeys("usr/bin")}},
		{"/d e", true, []string{`./d\040e ` + dirKeys, `./d\040e/new\012line ` + fileKeys("2"), `./d\040e/x\377 ` + fileKeys("3")}},
		{"/missing", false, nil},
		{"/usr/bin/sh/x", false, nil},
		{"/loop/x", false, nil},
	} {
		t.Run(fmt.Sprintf("%s %t", tc.path, tc.recursive), func(t *testing.T) {
			entries, err := LookupPath(spec, tc.path, tc.recursive)
			require.NoError(t, err)
			require.Len(t, entries, len(tc.want))
			var lines bytes.Buffer
			for i, e := range entries {
				assert.ElementsMatch(t, strings.Fields(tc.want[i]), strings.Fields(e.String()))
				fmt.Fprintln(&lines, e)
			}
			// The lines are a valid spec by themselves.
			dh, err := mtree.ParseSpec(&lines)
			require.NoError(t, err)
			for i, e := range dh.Entries {
				p, err := e.Path()
				require.NoError(t, err)
				assert.Equal(t, entries[i].Path, p)
			}
		})
	}
}

func TestPathHistory(t *testing.T) {
	layers := []Layer{
		testLayer(t, dir("d"), file("d/a", "1"), file("d/b", "1"), file("implied/x", "1"), symlink("l", "d")),
		testLayer(t, dir("d"), file("d/a", "2")),
		testLayer(t, dir("d"), file("d/a", "2")),
		testLayer(t, whiteout("d/.wh.a"), dir("implied").mode(0700)),
		testLayer(t, file("d/a", "1"), hardlink("h", "d/b")),
		testLayer(t, whiteout("d/.wh..wh..opq"), whiteout(".wh.never")),
		testLayer(t, file("d", "1")),
		testLayer(t, whiteout(".wh.d"), whiteout(".wh.l"), file("l/a", "1")),
	}
	var specs []*mtree.DirectoryHierarchy
	for _, layer := range layers {
		// As when it was stored.
		var buf bytes.Buffer
		_, err := layer.Spec.WriteTo(&buf)
		require.NoError(t, err)
		spec, err := mtree.ParseSpec(&buf)
		require.NoError(t, err)
		specs = append(specs, spec)
	}

	for p, want := range map[string][]string{
		"/d/a":     {"0 added d/a size=1", "1 modified d/a size=1", "2 rewritten d/a size=1", "3 removed d/a", "4 added d/a size=1", "5 removed d/a"},
		"/l/a":     {"0 added d/a size=1", "1 modified d/a size=1", "2 rewritten d/a size=1", "3 removed d/a", "4 added d/a size=1", "5 removed d/a", "7 added l/a size=1"},
		"/d/b":     {"0 added d/b size=1", "5 removed d/b"},
		"/h":       {"4 added h size=1"},
		"/d":       {"0 added d mode=0755", "6 modified d mode=0644", "7 removed d"},
		"/implied": {"0 added implied mode=0755", "3 modified implied mode=0700"},
		"/never":   nil,
	} {
		t.Run(p, func(t *testing.T) {
			changes, err := PathHistory(specs, p)
			require.NoError(t, err)
			var got []string
			for i, c := range changes {
				s := fmt.Sprintf("%d %s ", c.Layer, c.Type)
				if c.New == nil {
					s += c.Old.Path
				} else {
					kw := strings.Split(want[min(i, len(want)-1)], " ")
					key, _, _ := strings.Cut(kw[len(kw)-1], "=")
					s += c.New.Path
					for _, kv := range c.New.Keys {
						if string(kv.Keyword()) == key {
							s += " " + string(kv)
						}
					}
				}
				got = append(got, s)
			}
			assert.Equal(t, want, got)
		})
	}
}

func deltaStrings(deltas []mtree.InodeDelta) []string {
	list := []string{}
	for _, d := range deltas {
		s := string(d.Type()) + " " + d.Path()
		for _, k := range d.Diff() {
			s += " " + string(k.Name())
		}
		list = append(list, s)
	}
	return list
}

func TestCompareRootfs(t *testing.T) {
	a := createArtifacts(t, CreateOptions{}, archive(t, file("a", "1"), file("b", "1"), file("c", "1"), file("f", "1"), file("same", "1")),
		archive(t, file("gone", "1"))).Rootfs
	b := createArtifacts(t, CreateOptions{Compression: Zstd}, archive(t, file("a", "2"), file("b", "1").owner(1, 2), file("c", "1").xattr("user.x", "1"),
		dir("f"), file("new", ""), file("same", "1"))).Rootfs
	deltas, keywords, err := CompareRootfs(a, b)
	require.NoError(t, err)
	assert.Equal(t, DefaultKeywords, keywords)
	assert.Equal(t, []string{
		"modified a sha256digest", "modified b gid uid", "modified c xattr.user.x",
		"modified f mode sha256digest size type", "missing gone", "extra new",
	}, deltaStrings(deltas))

	deltas, keywords, err = CompareRootfs(a, b, "type", "xattrs", "sha1")
	require.NoError(t, err)
	assert.Equal(t, []mtree.Keyword{"type", "xattr"}, keywords)
	assert.Equal(t, []string{"modified c xattr.user.x", "modified f type", "missing gone", "extra new"}, deltaStrings(deltas))
	deltas, _, err = CompareRootfs(a, b, "type", "mode")
	require.NoError(t, err)
	assert.Equal(t, []string{"modified f mode type", "missing gone", "extra new"}, deltaStrings(deltas))
	_, _, err = CompareRootfs(a, b, "sha1")
	assert.ErrorContains(t, err, "no keywords in common")

	deltas, _, err = CompareRootfs(a, a)
	require.NoError(t, err)
	assert.Empty(t, deltas)

	// Keywords that only one has are not a difference in every file.
	c := createArtifacts(t, CreateOptions{Keywords: []mtree.Keyword{"type", "link", "mode", "sha512digest"}},
		archive(t, file("a", "2"), file("b", "1").owner(1, 2), file("c", "1"), file("f", "1").mode(0o600), file("same", "1"), file("gone", "1"))).Rootfs
	deltas, keywords, err = CompareRootfs(a, c)
	require.NoError(t, err)
	assert.Equal(t, []mtree.Keyword{"type", "mode", "link"}, keywords)
	assert.Equal(t, []string{"modified f mode"}, deltaStrings(deltas))
}

// extract writes an archive to a new directory, without the owners.
func extract(t *testing.T, data []byte) string {
	t.Helper()
	root := t.TempDir()
	require.NoError(t, os.Chmod(root, 0o755))
	tr := tar.NewReader(bytes.NewReader(data))
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return root
		}
		require.NoError(t, err)
		name := filepath.Join(root, hdr.Name)
		switch hdr.Typeflag {
		case tar.TypeDir:
			require.NoError(t, os.MkdirAll(name, 0o700))
		case tar.TypeSymlink:
			require.NoError(t, os.Symlink(hdr.Linkname, name))
			continue
		default:
			content, err := io.ReadAll(tr)
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(name, content, 0o600))
		}
		require.NoError(t, os.Chmod(name, os.FileMode(hdr.Mode)))
	}
}

func TestCheckDir(t *testing.T) {
	owned := func(e entry) entry { return e.owner(os.Getuid(), os.Getgid()) }
	data := archive(t, owned(dir(".")), owned(dir("d")), owned(file("d/a", "1")), owned(file("d/b", "1")), owned(file("c", "1")), owned(symlink("s", "c")))
	rootfs := createArtifacts(t, CreateOptions{}, data).Rootfs
	root := extract(t, data)

	check := func(opts CheckOptions) []string {
		t.Helper()
		deltas, err := CheckDir(root, rootfs, opts)
		require.NoError(t, err)
		return deltaStrings(deltas)
	}
	assert.Empty(t, check(CheckOptions{}))
	assert.Empty(t, check(CheckOptions{OneFileSystem: true}))

	require.NoError(t, os.WriteFile(filepath.Join(root, "d", "a"), []byte("2"), 0o644))
	require.NoError(t, os.Remove(filepath.Join(root, "d", "b")))
	require.NoError(t, os.WriteFile(filepath.Join(root, "extra"), nil, 0o644))
	require.NoError(t, os.Chmod(filepath.Join(root, "c"), 0o600))
	assert.Equal(t, []string{"modified c mode", "modified d/a sha256digest", "missing d/b", "extra extra"}, check(CheckOptions{}))
	assert.Equal(t, []string{"modified c mode", "modified d/a sha256digest", "missing d/b"}, check(CheckOptions{IgnoreExtra: true}))
	assert.Equal(t, []string{"modified d/a sha256digest", "missing d/b", "extra extra"}, check(CheckOptions{Keywords: []mtree.Keyword{"sha256"}}))

	_, err := CheckDir(root, rootfs, CheckOptions{Keywords: []mtree.Keyword{"sha512digest"}})
	assert.ErrorContains(t, err, "created without")
	_, err = CheckDir(filepath.Join(root, "c"), rootfs, CheckOptions{})
	assert.ErrorContains(t, err, "not a directory")
	_, err = CheckDir(filepath.Join(root, "missing"), rootfs, CheckOptions{})
	assert.ErrorIs(t, err, os.ErrNotExist)

	link := filepath.Join(t.TempDir(), "link")
	require.NoError(t, os.Symlink(root, link))
	deltas, err := CheckDir(link, rootfs, CheckOptions{IgnoreExtra: true})
	require.NoError(t, err)
	assert.Len(t, deltas, 3, "the directory that a symlink is to")
}
