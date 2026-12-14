package oci

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"time"

	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/sirupsen/logrus"
	"github.com/vbatts/go-mtree"
	"golang.org/x/sync/errgroup"
	"oras.land/oras-go/v2/errdef"
)

const (
	// pushConcurrency is how many specs are pushed at once.
	pushConcurrency = 4

	// pushAttempts is how many times an artifact is pushed at most, if it cannot
	// be found afterwards.
	pushAttempts = 8
)

// pushDelay is the shortest time to wait before looking up artifacts again. The
// actual time is random and up to twice as long, so that clients that were in
// each other's way are less likely to be so again.
var pushDelay = 250 * time.Millisecond

// PushResult is the result of Artifacts.Push.
type PushResult struct {
	// FallbackTag is the tag that refers to the artifacts, if the registry does
	// not have the referrers API. It is updated by clients, so artifacts can get
	// lost if several of these push artifacts for the same image at once, or if
	// one does not update the tag properly.
	FallbackTag string
}

// Push stores the artifacts next to their image, which dst has to have already.
//
// Afterwards it looks them up, and tries again if they cannot be found. This is
// for registries without the referrers API, see PushResult.
func (a *Artifacts) Push(ctx context.Context, dst Store) (*PushResult, error) {
	var artifacts []*Artifact
	for _, artifact := range []*Artifact{a.Layers, a.Rootfs} {
		if artifact != nil {
			artifacts = append(artifacts, artifact)
		}
	}
	if len(artifacts) == 0 {
		return nil, errors.New("there are no artifacts to push")
	}
	subject := *artifacts[0].Manifest.Subject
	if ok, err := dst.Exists(ctx, subject); err != nil {
		return nil, err
	} else if !ok {
		return nil, fmt.Errorf("the image %s is not there, so the artifacts would not be found", subject.Digest)
	}

	// The manifests are last, and one after the other, as each can be a change to
	// the same fallback tag.
	for _, artifact := range artifacts {
		if err := artifact.pushBlobs(ctx, dst); err != nil {
			return nil, err
		}
	}
	for _, artifact := range artifacts {
		if err := dst.Push(ctx, artifact.Descriptor, artifact.Content); err != nil {
			return nil, fmt.Errorf("manifest %s: %w", artifact.Descriptor.Digest, err)
		}
	}

	fallbackTag := ""
	for attempt, found := 1, 0; ; {
		missing, err := missingArtifacts(ctx, dst, subject, artifacts)
		if err != nil {
			return nil, err
		}
		if len(missing) == 0 {
			if fallbackTag == "" {
				if fallbackTag, err = findFallbackTag(ctx, dst, subject, artifacts[0]); err != nil {
					return nil, err
				}
			}
			// Another client can still be about to replace the tag with an index
			// from before this push, so look twice.
			if found++; fallbackTag == "" || found == 2 {
				return &PushResult{FallbackTag: fallbackTag}, nil
			}
		} else {
			found = 0
			if attempt == pushAttempts {
				return nil, fmt.Errorf("pushed, but %s cannot be found as a referrer of the image %s", missing[0].Descriptor.Digest, subject.Digest)
			}
		}
		if err := sleep(ctx, pushDelay+rand.N(pushDelay)); err != nil {
			return nil, err
		}
		for _, artifact := range missing {
			logrus.Debugf("pushing %s again, as it cannot be found", artifact.Descriptor.Digest)
			if err := dst.Push(ctx, artifact.Descriptor, artifact.Content); err != nil {
				return nil, fmt.Errorf("manifest %s: %w", artifact.Descriptor.Digest, err)
			}
		}
		if len(missing) > 0 {
			attempt++
		}
	}
}

func sleep(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// pushBlobs pushes all that the manifest refers to, other than the subject.
func (a *Artifact) pushBlobs(ctx context.Context, dst Store) error {
	descs := append([]ocispec.Descriptor{a.Manifest.Config}, a.Manifest.Layers...)
	blobs := append([][]byte{ocispec.DescriptorEmptyJSON.Data}, a.Blobs...)

	group, ctx := errgroup.WithContext(ctx)
	group.SetLimit(pushConcurrency)
	seen := map[digest.Digest]bool{}
	for i, desc := range descs {
		// Empty layers all have the same spec.
		if seen[desc.Digest] {
			continue
		}
		seen[desc.Digest] = true
		group.Go(func() error {
			ok, err := dst.Exists(ctx, desc)
			if err == nil && !ok {
				err = dst.Push(ctx, desc, blobs[i])
			}
			if err != nil {
				return fmt.Errorf("blob %s: %w", desc.Digest, err)
			}
			return nil
		})
	}
	return group.Wait()
}

// missingArtifacts returns those that are not found as a referrer of subject.
func missingArtifacts(ctx context.Context, dst Store, subject ocispec.Descriptor, artifacts []*Artifact) ([]*Artifact, error) {
	var missing []*Artifact
	for _, artifact := range artifacts {
		referrers, err := dst.Referrers(ctx, subject, artifact.Descriptor.ArtifactType)
		if err != nil {
			return nil, fmt.Errorf("referrers of %s: %w", subject.Digest, err)
		}
		if !containsDigest(referrers, artifact.Descriptor.Digest) {
			missing = append(missing, artifact)
		}
	}
	return missing, nil
}

func containsDigest(descs []ocispec.Descriptor, d digest.Digest) bool {
	return slices.ContainsFunc(descs, func(desc ocispec.Descriptor) bool { return desc.Digest == d })
}

// findFallbackTag returns the fallback tag of the subject if it has the
// artifact, and is empty otherwise. A registry with the referrers API does not
// update the tag, even if there is one.
func findFallbackTag(ctx context.Context, dst Store, subject ocispec.Descriptor, artifact *Artifact) (string, error) {
	tag := subject.Digest.Algorithm().String() + "-" + subject.Digest.Encoded()
	desc, err := dst.Resolve(ctx, tag)
	if errors.Is(err, errdef.ErrNotFound) {
		return "", nil
	} else if err != nil {
		return "", err
	}
	data, err := fetch(ctx, dst, &desc)
	if err != nil {
		return "", err
	}
	var index ocispec.Index
	if err := json.Unmarshal(data, &index); err != nil {
		return "", fmt.Errorf("tag %s: %w", tag, err)
	}
	if !containsDigest(index.Manifests, artifact.Descriptor.Digest) {
		return "", nil
	}
	return tag, nil
}

// FindArtifacts returns the manifests of the artifacts that src has for an
// image. The artifactType is either ArtifactTypeRootfs or ArtifactTypeLayers.
// With keywords it only returns those with the same ones, in any order.
func FindArtifacts(ctx context.Context, src Store, img *Image, artifactType string, keywords []mtree.Keyword) ([]*Artifact, error) {
	if len(keywords) > 0 {
		var err error
		if keywords, err = layerKeywords(keywords); err != nil {
			return nil, err
		}
	}
	descs, err := src.Referrers(ctx, img.Descriptor, artifactType)
	if err != nil {
		return nil, fmt.Errorf("referrers of %s: %w", img.Descriptor.Digest, err)
	}
	var artifacts []*Artifact
	for _, desc := range descs {
		data, err := fetch(ctx, src, &desc)
		if errors.Is(err, errdef.ErrNotFound) {
			continue // it was deleted, but is still listed
		} else if err != nil {
			return nil, err
		}
		artifact := &Artifact{Descriptor: desc, Content: data}
		if err := json.Unmarshal(data, &artifact.Manifest); err != nil {
			return nil, fmt.Errorf("manifest %s: %w", desc.Digest, err)
		}
		m := artifact.Manifest
		// What is listed is not necessarily right, as clients can write it.
		if m.ArtifactType != artifactType || m.Subject == nil || m.Subject.Digest != img.Descriptor.Digest {
			continue
		}
		if len(keywords) > 0 && !sameKeywords(keywords, strings.Split(m.Annotations[AnnotationKeywords], ",")) {
			continue
		}
		artifacts = append(artifacts, artifact)
	}
	return artifacts, nil
}

func sameKeywords(a []mtree.Keyword, b []string) bool {
	return slices.Equal(slices.Sorted(slices.Values(mtree.FromKeywords(a))), slices.Sorted(slices.Values(b)))
}
