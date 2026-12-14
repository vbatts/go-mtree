package oci

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"

	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"oras.land/oras-go/v2/content/oci"
	"oras.land/oras-go/v2/errdef"
	"oras.land/oras-go/v2/registry"
	"oras.land/oras-go/v2/registry/remote"
	"oras.land/oras-go/v2/registry/remote/auth"
	"oras.land/oras-go/v2/registry/remote/credentials"
	"oras.land/oras-go/v2/registry/remote/retry"
)

// Source is where an image is read from.
type Source interface {
	// Resolve returns the descriptor for a tag or digest.
	Resolve(ctx context.Context, name string) (ocispec.Descriptor, error)

	// Fetch returns the content of a descriptor. It is up to the caller to
	// verify the content.
	Fetch(ctx context.Context, desc ocispec.Descriptor) (io.ReadCloser, error)
}

// Store is where an image is, and where artifacts for it can be stored. It is a
// repository of a registry, or an OCI image layout.
type Store interface {
	Source

	// Exists returns whether the store has the content of a descriptor.
	Exists(ctx context.Context, desc ocispec.Descriptor) (bool, error)

	// Push stores the content of a descriptor. It is not an error if the store
	// already has it.
	Push(ctx context.Context, desc ocispec.Descriptor, data []byte) error

	// Referrers returns the descriptors of the manifests of an artifact type
	// that have the given manifest as their subject.
	Referrers(ctx context.Context, subject ocispec.Descriptor, artifactType string) ([]ocispec.Descriptor, error)
}

// OpenOptions are the options of Reference.Open.
type OpenOptions struct {
	// PlainHTTP is whether to use HTTP for the registry, rather than HTTPS. This
	// is always the case for a registry on localhost.
	PlainHTTP bool

	// Credentials are for the registry. If nil then those of docker are used, as
	// stored by "docker login".
	Credentials credentials.Store
}

// Open returns the registry repository or OCI image layout of the reference.
func (r Reference) Open(ctx context.Context, opts OpenOptions) (Store, error) {
	if r.Layout != "" {
		store, err := oci.NewFromFS(ctx, os.DirFS(r.Layout))
		if err != nil {
			return nil, fmt.Errorf("%s: %w", r.Layout, err)
		}
		return &layout{ReadOnlyStore: store, dir: r.Layout}, nil
	}

	repo, err := remote.NewRepository(r.Registry + "/" + r.Repository)
	if err != nil {
		return nil, err
	}
	repo.PlainHTTP = opts.PlainHTTP || isLocalhost(r.Registry)
	store := opts.Credentials
	if store == nil {
		if store, err = credentials.NewStoreFromDocker(credentials.StoreOptions{}); err != nil {
			return nil, fmt.Errorf("registry credentials: %w", err)
		}
	}
	repo.Client = &auth.Client{
		Client:     retry.DefaultClient,
		Header:     http.Header{"User-Agent": {"gomtree-oci"}},
		Cache:      auth.NewCache(),
		Credential: credentials.Credential(store),
	}
	// Otherwise the index that a fallback tag had before is deleted each time that
	// it is changed, for which permission is often missing. With concurrent
	// changes it can also be the one that is in use.
	repo.SkipReferrersGC = true
	return &repository{repo}, nil
}

type repository struct {
	*remote.Repository
}

// Push implements Store.
func (r *repository) Push(ctx context.Context, desc ocispec.Descriptor, data []byte) error {
	return ignoreExists(r.Repository.Push(ctx, desc, bytes.NewReader(data)))
}

// Referrers implements Store.
func (r *repository) Referrers(ctx context.Context, subject ocispec.Descriptor, artifactType string) ([]ocispec.Descriptor, error) {
	return registry.Referrers(ctx, r.Repository, subject, artifactType)
}

func ignoreExists(err error) error {
	if errors.Is(err, errdef.ErrAlreadyExists) {
		return nil
	}
	return err
}

func isLocalhost(hostport string) bool {
	host, _, err := net.SplitHostPort(hostport)
	if err != nil {
		host = hostport
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

type layout struct {
	*oci.ReadOnlyStore
	dir string
}

// Resolve implements Source. Without a name it returns the only image.
func (l *layout) Resolve(ctx context.Context, name string) (ocispec.Descriptor, error) {
	if name != "" {
		return l.ReadOnlyStore.Resolve(ctx, name)
	}
	data, err := os.ReadFile(filepath.Join(l.dir, ocispec.ImageIndexFile))
	if err != nil {
		return ocispec.Descriptor{}, err
	}
	var index ocispec.Index
	if err := json.Unmarshal(data, &index); err != nil {
		return ocispec.Descriptor{}, fmt.Errorf("%s: %w", ocispec.ImageIndexFile, err)
	}
	// Artifacts for an image are in the index as well, see Push.
	images := slices.DeleteFunc(index.Manifests, func(desc ocispec.Descriptor) bool {
		return desc.ArtifactType != ""
	})
	if len(images) != 1 {
		return ocispec.Descriptor{}, errors.New("a tag or digest is required, as the layout does not have exactly one image")
	}
	return images[0], nil
}

// Push implements Store. Manifests are also added to the index of the layout.
//
// The store of oras-go for writing is not used, as that writes the index anew
// from what it knows about it, in a random order and not atomically. It also
// leaves another directory in the layout.
func (l *layout) Push(ctx context.Context, desc ocispec.Descriptor, data []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if digest.FromBytes(data) != desc.Digest || int64(len(data)) != desc.Size {
		return fmt.Errorf("%s: the content does not match the descriptor", desc.Digest)
	}
	if ok, err := l.Exists(ctx, desc); err != nil {
		return err
	} else if !ok {
		dir := filepath.Join(l.dir, ocispec.ImageBlobsDir, desc.Digest.Algorithm().String())
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
		if err := writeFile(filepath.Join(dir, desc.Digest.Encoded()), data, 0o644); err != nil {
			return err
		}
	}
	if desc.MediaType != ocispec.MediaTypeImageManifest {
		return nil
	}
	if err := l.addToIndex(desc); err != nil {
		return fmt.Errorf("%s: %w", filepath.Join(l.dir, ocispec.ImageIndexFile), err)
	}
	return nil
}

// addToIndex adds a manifest to the index of the layout, and leaves everything
// else in there as it is.
func (l *layout) addToIndex(desc ocispec.Descriptor) error {
	name := filepath.Join(l.dir, ocispec.ImageIndexFile)
	info, err := os.Stat(name)
	if err != nil {
		return err
	}
	data, err := os.ReadFile(name)
	if err != nil {
		return err
	}
	var index map[string]json.RawMessage
	if err := json.Unmarshal(data, &index); err != nil {
		return err
	}
	var manifests []json.RawMessage
	if raw, ok := index["manifests"]; ok {
		if err := json.Unmarshal(raw, &manifests); err != nil {
			return err
		}
	}
	for _, raw := range manifests {
		var existing ocispec.Descriptor
		if err := json.Unmarshal(raw, &existing); err != nil {
			return err
		}
		if existing.Digest == desc.Digest {
			return nil
		}
	}
	raw, err := json.Marshal(desc)
	if err != nil {
		return err
	}
	if index["manifests"], err = json.Marshal(append(manifests, raw)); err != nil {
		return err
	}
	if data, err = json.Marshal(index); err != nil {
		return err
	}
	return writeFile(name, data, info.Mode().Perm())
}

// writeFile writes a file so that there is never only a part of it.
func writeFile(name string, data []byte, perm os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(name), ".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // fails once it is renamed
	_, err = tmp.Write(data)
	if err := errors.Join(err, tmp.Chmod(perm), tmp.Close()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), name)
}

// Referrers implements Store.
func (l *layout) Referrers(ctx context.Context, subject ocispec.Descriptor, artifactType string) ([]ocispec.Descriptor, error) {
	// What is already open does not have the changes since then.
	store, err := oci.NewFromFS(ctx, os.DirFS(l.dir))
	if err != nil {
		return nil, err
	}
	return registry.Referrers(ctx, store, subject, artifactType)
}
