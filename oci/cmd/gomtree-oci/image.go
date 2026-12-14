package main

import (
	"errors"
	"fmt"
	"strings"

	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/sirupsen/logrus"
	cli "github.com/urfave/cli/v2"
	"github.com/vbatts/go-mtree"
	"github.com/vbatts/go-mtree/oci"
)

// imageFlags are for the commands that create specs from an image.
func imageFlags() []cli.Flag {
	return append([]cli.Flag{
		useKeywordsFlag("Use only the specified (delimited by comma or space) keywords (default: those of the configuration file, or else " +
			strings.Join(mtree.FromKeywords(oci.DefaultKeywords), ",") + ")"),
		addKeywordsFlag("Add the specified keywords to the default ones, or to those of -k"),
		removeKeywordsFlag("Remove the specified keywords, after adding those of -K. type, mode and link are always required"),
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
	}, sourceFlags()...)
}

// sourceFlags are for all commands that read an image.
func sourceFlags() []cli.Flag {
	return []cli.Flag{
		&cli.StringFlag{
			Name:  "platform",
			Usage: "Use the image for this platform, as `OS/ARCH[/VARIANT]` (default: the platform of the host)",
		},
		&cli.BoolFlag{
			Name:  "plain-http",
			Usage: "Use HTTP instead of HTTPS for the registry (always so for localhost)",
		},
	}
}

// createOptions returns the options from imageFlags.
func createOptions(c *cli.Context) (oci.CreateOptions, error) {
	if c.Bool("rootfs-only") && c.Bool("layers-only") {
		return oci.CreateOptions{}, errors.New("--rootfs-only and --layers-only cannot be used together")
	}
	compression, err := oci.ParseCompression(c.String("compress"))
	if err != nil {
		return oci.CreateOptions{}, err
	}
	changes, err := keywordFlagValues(c)
	if err != nil {
		return oci.CreateOptions{}, err
	}
	keywords, err := defaultKeywords(c)
	if err != nil {
		return oci.CreateOptions{}, err
	}
	if keywords, err = changes.apply(keywords); err != nil {
		return oci.CreateOptions{}, err
	}
	return oci.CreateOptions{
		Keywords:    keywords,
		Compression: compression,
		SkipRootfs:  c.Bool("layers-only"),
		SkipLayers:  c.Bool("rootfs-only"),
		Version:     c.App.Version,
	}, nil
}

// openImage opens the image that is the only argument.
func openImage(c *cli.Context) (oci.Reference, oci.Store, *oci.Image, error) {
	if c.NArg() != 1 {
		return oci.Reference{}, nil, nil, errors.New("exactly one image is required, after all of the options")
	}
	return openNamedImage(c, c.Args().First())
}

func openNamedImage(c *cli.Context, name string) (oci.Reference, oci.Store, *oci.Image, error) {
	fail := func(err error) (oci.Reference, oci.Store, *oci.Image, error) {
		return oci.Reference{}, nil, nil, err
	}
	var platform *ocispec.Platform
	if c.IsSet("platform") {
		var err error
		if platform, err = oci.ParsePlatform(c.String("platform")); err != nil {
			return fail(err)
		}
	}
	ref, store, err := openStore(c, name)
	if err != nil {
		return fail(err)
	}
	img, err := oci.LoadImage(c.Context, store, ref.Name, platform)
	if err != nil {
		return fail(fmt.Errorf("%s: %w", ref, err))
	}
	logrus.Debugf("image manifest: %s, %d layers", img.Descriptor.Digest, len(img.Manifest.Layers))
	return ref, store, img, nil
}

func openStore(c *cli.Context, name string) (oci.Reference, oci.Store, error) {
	ref, err := oci.ParseReference(name)
	if err != nil {
		return oci.Reference{}, nil, err
	}
	store, err := ref.Open(c.Context, oci.OpenOptions{PlainHTTP: c.Bool("plain-http")})
	return ref, store, err
}
