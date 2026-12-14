package main

import (
	"fmt"

	"github.com/sirupsen/logrus"
	cli "github.com/urfave/cli/v2"
	"github.com/vbatts/go-mtree/oci"
)

func newPushCommand() *cli.Command {
	return &cli.Command{
		Name:      "push",
		Usage:     "Create the mtree specs of an image, and store them next to the image",
		ArgsUsage: "<image>",
		Description: `The image is given in the same way as for create. It is not changed itself: the
specs are stored as two artifacts that refer to it, one for the root filesystem
and one for the layers.

This is for a single platform of the image. Run it for each --platform to have
the specs for others.

Nothing is created for what the image already has, with the same keywords.`,
		Flags: append([]cli.Flag{
			&cli.StringFlag{
				Name:  "to",
				Usage: "Store the artifacts in the repository or OCI image layout of `IMAGE`, rather than where the image is read from. It has to have the same image already. A tag is ignored",
			},
			&cli.BoolFlag{
				Name:  "force",
				Usage: "Push also if the image already has specs with the same keywords, which are kept",
			},
		}, imageFlags()...),
		Action: pushAction,
	}
}

func pushAction(c *cli.Context) error {
	opts, err := createOptions(c)
	if err != nil {
		return err
	}
	ref, store, img, err := openImage(c)
	if err != nil {
		return err
	}
	dstRef, dst := ref, store
	if c.IsSet("to") {
		if dstRef, dst, err = openStore(c, c.String("to")); err != nil {
			return err
		}
		dstRef.Name = "" // the image is looked up by digest
		// Find out about this before reading the whole image.
		if ok, err := dst.Exists(c.Context, img.Descriptor); err != nil {
			return fmt.Errorf("%s: %w", dstRef, err)
		} else if !ok {
			return fmt.Errorf("%s: the image %s is not there, copy it first", dstRef, img.Descriptor.Digest)
		}
	}

	// What there is for each kind, in the order of the output.
	kinds := []struct {
		name, artifactType string
		skip               *bool
		existing           *oci.Artifact
	}{
		{name: "rootfs", artifactType: oci.ArtifactTypeRootfs, skip: &opts.SkipRootfs},
		{name: "layers", artifactType: oci.ArtifactTypeLayers, skip: &opts.SkipLayers},
	}
	if !c.Bool("force") {
		for i := range kinds {
			kind := &kinds[i]
			if *kind.skip {
				continue
			}
			found, err := oci.FindArtifacts(c.Context, dst, img, kind.artifactType, opts.Keywords)
			if err != nil {
				return fmt.Errorf("%s: %w", dstRef, err)
			}
			if len(found) > 0 {
				kind.existing, *kind.skip = found[0], true
			}
		}
	}

	artifacts, result := &oci.Artifacts{}, &oci.PushResult{}
	if !opts.SkipRootfs || !opts.SkipLayers {
		if artifacts, err = oci.Create(c.Context, img, opts); err != nil {
			return fmt.Errorf("%s: %w", ref, err)
		}
		if result, err = artifacts.Push(c.Context, dst); err != nil {
			return fmt.Errorf("%s: %w", dstRef, err)
		}
	}

	fmt.Fprintf(c.App.Writer, "image   %s\n", img.Descriptor.Digest)
	for i, pushed := range []*oci.Artifact{artifacts.Rootfs, artifacts.Layers} {
		if kind := kinds[i]; pushed != nil {
			fmt.Fprintf(c.App.Writer, "%s  %s\n", kind.name, pushed.Descriptor.Digest)
		} else if kind.existing != nil {
			fmt.Fprintf(c.App.Writer, "%s  %s (already there)\n", kind.name, kind.existing.Descriptor.Digest)
		}
	}
	if result.FallbackTag != "" {
		logrus.Warnf("the registry does not have the referrers API, so the artifacts are listed in the tag %s; "+
			"if others push artifacts for the same image at the same time then some can get lost", result.FallbackTag)
	}
	return nil
}
