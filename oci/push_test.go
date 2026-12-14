package oci

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/opencontainers/go-digest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/vbatts/go-mtree"
	"oras.land/oras-go/v2"
	"oras.land/oras-go/v2/registry/remote/credentials"
)

func shortPushDelay(t *testing.T) {
	before := pushDelay
	pushDelay = time.Millisecond
	t.Cleanup(func() { pushDelay = before })
}

func openTestStore(t *testing.T, name string) (Store, *Image) {
	t.Helper()
	ref, err := ParseReference(name)
	require.NoError(t, err)
	store, err := ref.Open(t.Context(), OpenOptions{Credentials: credentials.NewMemoryStore()})
	require.NoError(t, err)
	img, err := LoadImage(t.Context(), store, ref.Name, nil)
	require.NoError(t, err)
	return store, img
}

func assertPushed(t *testing.T, name string, want *Artifacts) {
	t.Helper()
	store, img := openTestStore(t, name)
	for _, artifact := range []*Artifact{want.Rootfs, want.Layers} {
		found, err := FindArtifacts(t.Context(), store, img, artifact.Descriptor.ArtifactType, DefaultKeywords)
		require.NoError(t, err)
		require.Len(t, found, 1)
		assert.Equal(t, artifact.Content, found[0].Content)
		for i, desc := range found[0].Manifest.Layers {
			data, err := fetch(t.Context(), store, &desc)
			require.NoError(t, err)
			assert.Equal(t, artifact.Blobs[i], data)
		}
	}
}

func TestPush(t *testing.T) {
	shortPushDelay(t)
	for _, kind := range []string{"layout", "referrers API", "fallback tag"} {
		t.Run(kind, func(t *testing.T) {
			l := newTestLayout(t)
			// The last two layers are the same, and so are their specs.
			layers := append(testImageLayers(t), archive(t), archive(t))
			desc := l.image("linux/amd64", layers, nil)
			l.tag(desc, "v1")
			name, reg := "oci:"+l.dir, &testRegistry{referrers: kind == "referrers API"}
			if kind != "layout" {
				name = l.serve(reg) + "/test/app:v1"
			}

			store, img := openTestStore(t, name)
			found, err := FindArtifacts(t.Context(), store, img, ArtifactTypeRootfs, nil)
			require.NoError(t, err)
			assert.Empty(t, found)

			artifacts, err := Create(t.Context(), img, CreateOptions{})
			require.NoError(t, err)
			for range 2 { // again is fine
				result, err := artifacts.Push(t.Context(), store)
				require.NoError(t, err)
				tag := ""
				if kind == "fallback tag" {
					tag = "sha256-" + desc.Digest.Encoded()
				}
				assert.Equal(t, tag, result.FallbackTag)
				assertPushed(t, name, artifacts)
			}
			assert.Zero(t, reg.deletes)

			found, err = FindArtifacts(t.Context(), store, img, ArtifactTypeRootfs, []mtree.Keyword{"type", "link", "mode"})
			require.NoError(t, err)
			assert.Empty(t, found, "other keywords")
			reordered := append(DefaultKeywords[2:len(DefaultKeywords):len(DefaultKeywords)], DefaultKeywords[:2]...)
			found, err = FindArtifacts(t.Context(), store, img, ArtifactTypeRootfs, reordered)
			require.NoError(t, err)
			assert.Len(t, found, 1, "the same keywords in another order")
		})
	}
}

func TestPushWithoutImage(t *testing.T) {
	l := newTestLayout(t)
	l.tag(l.image("linux/amd64", testImageLayers(t), nil), "v1")
	_, img := openTestStore(t, "oci:"+l.dir)
	artifacts, err := Create(t.Context(), img, CreateOptions{})
	require.NoError(t, err)

	other := newTestLayout(t)
	ref, err := ParseReference("oci:" + other.dir)
	require.NoError(t, err)
	dst, err := ref.Open(t.Context(), OpenOptions{})
	require.NoError(t, err)
	_, err = artifacts.Push(t.Context(), dst)
	assert.ErrorContains(t, err, "is not there")
	blobs, err := os.ReadDir(filepath.Join(other.dir, "blobs", "sha256"))
	require.NoError(t, err)
	assert.Empty(t, blobs)

	_, err = (&Artifacts{}).Push(t.Context(), dst)
	assert.ErrorContains(t, err, "no artifacts")
}

// Another client that updates the fallback tag at the same time can replace it
// with an index that does not have what was just pushed.
func TestPushLostUpdate(t *testing.T) {
	shortPushDelay(t)
	for _, tc := range []struct {
		lost int
		err  string
	}{{lost: 1}, {lost: 5}, {lost: 1000, err: "cannot be found as a referrer"}} {
		t.Run(fmt.Sprint(tc.lost), func(t *testing.T) {
			l := newTestLayout(t)
			l.tag(l.image("linux/amd64", testImageLayers(t), nil), "v1")
			lost := 0
			name := l.serve(&testRegistry{onTag: func(string, digest.Digest) bool {
				lost++
				return lost > tc.lost
			}}) + "/test/app:v1"
			store, img := openTestStore(t, name)
			artifacts, err := Create(t.Context(), img, CreateOptions{})
			require.NoError(t, err)
			_, err = artifacts.Push(t.Context(), store)
			if tc.err != "" {
				assert.ErrorContains(t, err, tc.err)
				return
			}
			require.NoError(t, err)
			assertPushed(t, name, artifacts)
		})
	}
}

// What is in the index of a layout already has to stay as it is, also if it is
// not known to the packages that are used.
func TestPushLayoutIndex(t *testing.T) {
	l := newTestLayout(t)
	a := l.image("linux/amd64", testImageLayers(t), nil)
	b := l.image("linux/arm64", [][]byte{archive(t, file("b", ""))}, nil)
	l.tag(a, "v1")
	l.tag(b, "v1") // the same name is allowed for another platform
	l.tag(a, "v2")
	name := filepath.Join(l.dir, "index.json")
	data, err := os.ReadFile(name)
	require.NoError(t, err)
	var before map[string]any
	require.NoError(t, json.Unmarshal(data, &before))
	before["x-unknown"] = map[string]any{"a": "b"}
	before["manifests"].([]any)[0].(map[string]any)["x-unknown"] = "c"
	data, err = json.Marshal(before)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(name, data, 0o644))
	require.NoError(t, os.Chmod(name, 0o600))

	store, img := openTestStore(t, "oci:"+l.dir+":v2")
	artifacts, err := Create(t.Context(), img, CreateOptions{})
	require.NoError(t, err)
	_, err = artifacts.Push(t.Context(), store)
	require.NoError(t, err)

	data, err = os.ReadFile(name)
	require.NoError(t, err)
	var after map[string]any
	require.NoError(t, json.Unmarshal(data, &after))
	manifests := after["manifests"].([]any)
	require.Len(t, manifests, 5)
	after["manifests"] = manifests[:3]
	assert.Equal(t, before, after)
	info, err := os.Stat(name)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	entries, err := os.ReadDir(l.dir)
	require.NoError(t, err)
	assert.Len(t, entries, 3, "no temporary files are left")
}

// TestPushRegistries is for actual registries, which are given as a comma
// separated list of addresses. It leaves the repositories gomtree-test/* there.
func TestPushRegistries(t *testing.T) {
	hosts := os.Getenv("GOMTREE_OCI_TEST_REGISTRIES")
	if hosts == "" {
		t.Skip("GOMTREE_OCI_TEST_REGISTRIES is not set")
	}
	for _, host := range strings.Split(hosts, ",") {
		t.Run(host, func(t *testing.T) {
			l := newTestLayout(t)
			// Different for each run, as it is not possible to clean up.
			layer := archive(t, file("now", time.Now().String()))
			desc := l.image("linux/amd64", append(testImageLayers(t), layer), nil)
			desc.Platform = nil
			l.tag(desc, "v1")
			ref, err := ParseReference("oci:" + l.dir)
			require.NoError(t, err)
			src, err := ref.Open(t.Context(), OpenOptions{})
			require.NoError(t, err)

			name := host + "/gomtree-test/push:v1"
			ref, err = ParseReference(name)
			require.NoError(t, err)
			dst, err := ref.Open(t.Context(), OpenOptions{})
			require.NoError(t, err)
			repo := dst.(*repository).Repository
			require.NoError(t, oras.CopyGraph(t.Context(), src.(*layout), repo, desc, oras.DefaultCopyGraphOptions))
			require.NoError(t, repo.Tag(t.Context(), desc, "v1"))

			// Each with other artifacts, as several clients at once.
			const clients = 8
			var wg sync.WaitGroup
			errs := make([]error, clients)
			all := make([]*Artifacts, clients)
			results := make([]*PushResult, clients)
			start := make(chan struct{})
			for i := range clients {
				store, img := openTestStore(t, name)
				all[i], err = Create(t.Context(), img, CreateOptions{Version: fmt.Sprint(i)})
				require.NoError(t, err)
				wg.Go(func() {
					<-start
					results[i], errs[i] = all[i].Push(context.Background(), store)
				})
			}
			close(start)
			wg.Wait()
			lost, fallback := 0, false
			store, img := openTestStore(t, name)
			for i := range clients {
				require.NoError(t, errs[i])
				missing, err := missingArtifacts(t.Context(), store, img.Descriptor, []*Artifact{all[i].Rootfs, all[i].Layers})
				require.NoError(t, err)
				lost += len(missing)
				fallback = fallback || results[i].FallbackTag != ""
			}
			t.Logf("fallback tag: %t, artifacts lost: %d of %d", fallback, lost, 2*clients)
			if !fallback {
				// With a fallback tag it is unlikely, but cannot be ruled out.
				assert.Zero(t, lost)
			}
		})
	}
}
