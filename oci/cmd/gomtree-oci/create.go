package main

import (
	"fmt"
	"os"

	cli "github.com/urfave/cli/v2"
	"github.com/vbatts/go-mtree/oci"
)

func newCreateCommand() *cli.Command {
	return &cli.Command{
		Name:      "create",
		Usage:     "Create the mtree specs of an image, and write them to a directory",
		ArgsUsage: "<image>",
		Description: `The image is either in a registry, like registry.example/app:1.4, or in an OCI
image layout on disk, like oci:./dir:1.4. Either can have @sha256:... instead of
a tag.

This writes the spec of the root filesystem (rootfs.mtree), the spec of each
layer (layer-0.mtree and so on, from the lowest to the highest), and the
manifests of the two artifacts for these (rootfs.json and layers.json). Nothing
is pushed.`,
		Flags: append([]cli.Flag{
			&cli.StringFlag{
				Name:     "output",
				Aliases:  []string{"o"},
				Usage:    "Write to `DIR`, which is created if it does not exist, and has to be empty",
				Required: true,
			},
		}, imageFlags()...),
		Action: createAction,
	}
}

func createAction(c *cli.Context) error {
	opts, err := createOptions(c)
	if err != nil {
		return err
	}
	// Find out about this before reading the whole image.
	dir := c.String("output")
	if entries, err := os.ReadDir(dir); err == nil && len(entries) > 0 {
		return fmt.Errorf("directory %q is not empty", dir)
	}
	ref, _, img, err := openImage(c)
	if err != nil {
		return err
	}
	artifacts, err := oci.Create(c.Context, img, opts)
	if err != nil {
		return fmt.Errorf("%s: %w", ref, err)
	}
	if err := artifacts.WriteDir(dir); err != nil {
		return err
	}

	fmt.Fprintf(c.App.Writer, "image   %s\n", img.Descriptor.Digest)
	if a := artifacts.Rootfs; a != nil {
		fmt.Fprintf(c.App.Writer, "rootfs  %s\n", a.Descriptor.Digest)
	}
	if a := artifacts.Layers; a != nil {
		fmt.Fprintf(c.App.Writer, "layers  %s\n", a.Descriptor.Digest)
	}
	return nil
}
