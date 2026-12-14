package oci

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"

	"github.com/opencontainers/go-digest"
	"github.com/opencontainers/image-spec/specs-go"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/stretchr/testify/assert"
)

// testRegistry is a registry with the content of a testLayout, as the repository
// test/app.
type testRegistry struct {
	password  string // for basic authentication
	referrers bool   // has the referrers API

	// onTag is called when a tag is pushed, with the previous digest. If it
	// returns false then the tag is left as it was.
	onTag func(tag string, previous digest.Digest) bool

	mu      sync.Mutex
	layout  *testLayout
	tags    map[string]digest.Digest
	pushed  []digest.Digest // manifests
	deletes int
}

// serve returns the host of the registry.
func (l *testLayout) serve(r *testRegistry) string {
	r.layout, r.tags = l, map[string]digest.Digest{}
	for _, desc := range l.index.Manifests {
		r.tags[desc.Annotations[ocispec.AnnotationRefName]] = desc.Digest
	}
	srv := httptest.NewServer(r)
	l.t.Cleanup(srv.Close)
	return strings.TrimPrefix(srv.URL, "http://")
}

func (r *testRegistry) read(d digest.Digest) ([]byte, error) {
	if err := d.Validate(); err != nil {
		return nil, err
	}
	return os.ReadFile(r.layout.path(d))
}

func (r *testRegistry) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, got, _ := req.BasicAuth(); got != r.password {
		w.Header().Set("WWW-Authenticate", `Basic realm="test"`)
		w.WriteHeader(http.StatusUnauthorized)
		return
	}

	kind, name, _ := strings.Cut(strings.TrimPrefix(req.URL.Path, "/v2/test/app/"), "/")
	switch {
	case req.Method == http.MethodPost && kind == "blobs":
		w.Header().Set("Location", "/v2/test/app/uploads/1")
		w.WriteHeader(http.StatusAccepted)
	case req.Method == http.MethodPut:
		data, err := io.ReadAll(req.Body)
		assert.NoError(r.layout.t, err)
		d := digest.FromBytes(data)
		if kind == "uploads" && d.String() != req.URL.Query().Get("digest") {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		assert.NoError(r.layout.t, os.WriteFile(r.layout.path(d), data, 0o644))
		if kind == "manifests" {
			r.putManifest(w, name, data)
		}
		w.Header().Set("Docker-Content-Digest", d.String())
		w.WriteHeader(http.StatusCreated)
	case req.Method == http.MethodDelete:
		r.deletes++
		w.WriteHeader(http.StatusMethodNotAllowed)
	case kind == "referrers" && r.referrers:
		w.Header().Set("Content-Type", ocispec.MediaTypeImageIndex)
		assert.NoError(r.layout.t, json.NewEncoder(w).Encode(r.referrersOf(name)))
	case kind == "manifests" || kind == "blobs":
		if d, ok := r.tags[name]; ok {
			name = d.String()
		}
		data, err := r.read(digest.Digest(name))
		if err != nil {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if kind == "manifests" {
			var manifest ocispec.Manifest
			assert.NoError(r.layout.t, json.Unmarshal(data, &manifest))
			w.Header().Set("Content-Type", manifest.MediaType)
		}
		w.Header().Set("Docker-Content-Digest", name)
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		if req.Method != http.MethodHead {
			_, _ = w.Write(data)
		}
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (r *testRegistry) putManifest(w http.ResponseWriter, name string, data []byte) {
	var manifest ocispec.Manifest
	assert.NoError(r.layout.t, json.Unmarshal(data, &manifest))
	d := digest.FromBytes(data)
	r.pushed = append(r.pushed, d)
	for _, desc := range append(manifest.Layers, manifest.Config) {
		if desc.Digest != "" {
			_, err := r.read(desc.Digest)
			assert.NoError(r.layout.t, err, "blobs have to be there before the manifest")
		}
	}
	if digest.Digest(name).Validate() != nil && (r.onTag == nil || r.onTag(name, r.tags[name])) {
		r.tags[name] = d
	}
	if manifest.Subject != nil && r.referrers {
		w.Header().Set("OCI-Subject", manifest.Subject.Digest.String())
	}
}

func (r *testRegistry) referrersOf(subject string) ocispec.Index {
	index := ocispec.Index{
		Versioned: specs.Versioned{SchemaVersion: 2},
		MediaType: ocispec.MediaTypeImageIndex,
		Manifests: []ocispec.Descriptor{},
	}
	seen := map[digest.Digest]bool{}
	for _, d := range r.pushed {
		data, err := r.read(d)
		assert.NoError(r.layout.t, err)
		var manifest ocispec.Manifest
		assert.NoError(r.layout.t, json.Unmarshal(data, &manifest))
		if !seen[d] && manifest.Subject != nil && manifest.Subject.Digest.String() == subject {
			index.Manifests = append(index.Manifests, ocispec.Descriptor{
				MediaType: manifest.MediaType, ArtifactType: manifest.ArtifactType, Digest: d, Size: int64(len(data)),
			})
		}
		seen[d] = true
	}
	return index
}
