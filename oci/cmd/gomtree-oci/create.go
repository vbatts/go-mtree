package main

import (
	"errors"
	"fmt"
	"os"
	"strings"

	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/sirupsen/logrus"
	cli "github.com/urfave/cli/v2"
	"github.com/vbatts/go-mtree"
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
		Flags: []cli.Flag{
			&cli.StringFlag{
				Name:     "output",
				Aliases:  []string{"o"},
				Usage:    "Write to `DIR`, which is created if it does not exist, and has to be empty",
				Required: true,
			},
			&cli.StringFlag{
				Name:  "platform",
				Usage: "Use the image for this platform, as `OS/ARCH[/VARIANT]` (default: the platform of the host)",
			},
			&cli.StringFlag{
				Name:    "use-keywords",
				Aliases: []string{"k"},
				Usage:   "Use only the specified (delimited by comma or space) keywords",
				Value:   strings.Join(mtree.FromKeywords(oci.DefaultKeywords), ","),
			},
			&cli.StringFlag{
				Name:  "compress",
				Usage: "How to compress the specs: none, gzip or zstd",
				Value: string(oci.Gzip),
			},
			&cli.BoolFlag{
				Name:  "rootfs-only",
				Usage: "Only write the spec of the root filesystem",
			},
			&cli.BoolFlag{
				Name:  "layers-only",
				Usage: "Only write the specs of the layers",
			},
			&cli.BoolFlag{
				Name:  "plain-http",
				Usage: "Use HTTP instead of HTTPS for the registry (always so for localhost)",
			},
		},
		Action: createAction,
	}
}

func createAction(c *cli.Context) error {
	if c.NArg() != 1 {
		return errors.New("exactly one image is required, after all of the options")
	}
	if c.Bool("rootfs-only") && c.Bool("layers-only") {
		return errors.New("--rootfs-only and --layers-only cannot be used together")
	}
	compression, err := oci.ParseCompression(c.String("compress"))
	if err != nil {
		return err
	}
	var platform *ocispec.Platform
	if c.IsSet("platform") {
		if platform, err = oci.ParsePlatform(c.String("platform")); err != nil {
			return err
		}
	}
	keywords := mtree.ToKeywords(strings.Fields(strings.ReplaceAll(c.String("use-keywords"), ",", " ")))
	// Find out about this before reading the whole image.
	dir := c.String("output")
	if entries, err := os.ReadDir(dir); err == nil && len(entries) > 0 {
		return fmt.Errorf("directory %q is not empty", dir)
	}

	ref, err := oci.ParseReference(c.Args().First())
	if err != nil {
		return err
	}
	src, err := ref.Open(c.Context, oci.OpenOptions{PlainHTTP: c.Bool("plain-http")})
	if err != nil {
		return err
	}
	img, err := oci.LoadImage(c.Context, src, ref.Name, platform)
	if err != nil {
		return fmt.Errorf("%s: %w", ref, err)
	}
	logrus.Debugf("image manifest: %s, %d layers", img.Descriptor.Digest, len(img.Manifest.Layers))

	artifacts, err := oci.Create(c.Context, img, oci.CreateOptions{
		Keywords:    keywords,
		Compression: compression,
		SkipRootfs:  c.Bool("layers-only"),
		SkipLayers:  c.Bool("rootfs-only"),
		Version:     c.App.Version,
	})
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
