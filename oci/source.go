package oci

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"

	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"oras.land/oras-go/v2/content/oci"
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
func (r Reference) Open(ctx context.Context, opts OpenOptions) (Source, error) {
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
	return repo, nil
}

func isLocalhost(registry string) bool {
	host, _, err := net.SplitHostPort(registry)
	if err != nil {
		host = registry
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
	if len(index.Manifests) != 1 {
		return ocispec.Descriptor{}, errors.New("a tag or digest is required, as the layout does not have exactly one image")
	}
	return index.Manifests[0], nil
}
