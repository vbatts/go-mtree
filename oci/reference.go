package oci

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/opencontainers/go-digest"
	"oras.land/oras-go/v2/registry"
)

const layoutPrefix = "oci:"

// Reference is the name of an image, in a registry or in an OCI image layout.
type Reference struct {
	// Layout is the directory of an OCI image layout. It is empty for an image
	// in a registry.
	Layout string

	// Registry and Repository are for an image in a registry.
	Registry   string
	Repository string

	// Name is a tag or digest. It can be empty for a layout, which then has to
	// have only one image.
	Name string
}

// ParseReference parses the name of an image:
//   - registry.example/app:1.4, or with @sha256:... for a digest, is in a registry.
//     As with docker, the registry is Docker Hub if there is none in the name,
//     and the tag is "latest" if there is neither a tag nor a digest.
//   - oci:./dir:1.4, or with @sha256:... for a digest, is in the OCI image layout
//     in that directory. The directory ends at the first colon.
func ParseReference(s string) (Reference, error) {
	if rest, ok := strings.CutPrefix(s, layoutPrefix); ok {
		return parseLayoutReference(rest)
	}

	name := s
	host, _, found := strings.Cut(name, "/")
	if !found {
		name = "docker.io/library/" + name
	} else if !strings.ContainsAny(host, ".:") && host != "localhost" {
		name = "docker.io/" + name
	}
	ref, err := registry.ParseReference(name)
	if err != nil {
		return Reference{}, fmt.Errorf("image %q: %w", s, err)
	}
	return Reference{
		Registry:   ref.Registry,
		Repository: ref.Repository,
		Name:       ref.ReferenceOrDefault(),
	}, nil
}

func parseLayoutReference(s string) (Reference, error) {
	var ref Reference
	if i := strings.LastIndex(s, "@"); i >= 0 {
		if d, err := digest.Parse(s[i+1:]); err == nil {
			s, ref.Name = s[:i], d.String()
		}
	}
	// On Windows there is a colon in the name of the volume.
	volume := filepath.VolumeName(s)
	dir, tag, _ := strings.Cut(s[len(volume):], ":")
	ref.Layout = volume + dir
	if ref.Layout == "" {
		return Reference{}, errors.New("no directory given for the OCI image layout")
	}
	if ref.Name == "" {
		ref.Name = tag
	}
	return ref, nil
}

// String returns the reference in the form that ParseReference takes.
func (r Reference) String() string {
	name := r.Registry + "/" + r.Repository
	if r.Layout != "" {
		name = layoutPrefix + r.Layout
	}
	switch {
	case r.Name == "":
		return name
	case digest.Digest(r.Name).Validate() == nil:
		return name + "@" + r.Name
	default:
		return name + ":" + r.Name
	}
}
