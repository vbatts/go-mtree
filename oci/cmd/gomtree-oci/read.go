package main

import (
	"errors"
	"fmt"
	"strings"
	"unicode"

	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	cli "github.com/urfave/cli/v2"
	"github.com/vbatts/go-mtree"
	"github.com/vbatts/go-mtree/oci"
)

// readFlags are for the commands that read the specs of an image.
func readFlags() []cli.Flag {
	return append([]cli.Flag{
		&cli.BoolFlag{
			Name:  "create",
			Usage: "If the image has no specs then create them, which reads all of its layers. They are not stored",
		},
		addKeywordsFlag("Use specs that have the specified (delimited by comma or space) keywords as well. With --create, they are created with these if there are none"),
	}, sourceFlags()...)
}

// readArtifact reads the specs of an image, or creates them if asked to.
func readArtifact(c *cli.Context, name, artifactType string) (*oci.Image, *oci.Artifact, error) {
	changes, err := keywordFlagValues(c)
	if err != nil {
		return nil, nil, err
	}
	required, err := changes.named()
	if err != nil {
		return nil, nil, err
	}
	ref, store, img, err := openNamedImage(c, name)
	if err != nil {
		return nil, nil, err
	}
	artifact, err := oci.ReadArtifact(c.Context, store, img, artifactType, required...)
	if errors.Is(err, oci.ErrNoArtifact) {
		if !c.Bool("create") {
			return nil, nil, fmt.Errorf("%s: %w (%s): add them with \"gomtree oci push\", or use --create", ref, err, img.Descriptor.Digest)
		}
		keywords, err := defaultKeywords(c)
		if err != nil {
			return nil, nil, err
		}
		// What -R removes is left out of the comparison, rather than of the spec.
		keywords, err = keywordChanges{Add: mtree.FromKeywords(required)}.apply(keywords)
		if err != nil {
			return nil, nil, err
		}
		var artifacts *oci.Artifacts
		artifacts, err = oci.Create(c.Context, img, oci.CreateOptions{
			Keywords:    keywords,
			Compression: oci.None,
			SkipRootfs:  artifactType != oci.ArtifactTypeRootfs,
			SkipLayers:  artifactType != oci.ArtifactTypeLayers,
		})
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", ref, err)
		}
		if artifactType == oci.ArtifactTypeLayers {
			return img, artifacts.Layers, nil
		}
		return img, artifacts.Rootfs, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %w", ref, err)
	}
	return img, artifact, nil
}

func newShowCommand() *cli.Command {
	return &cli.Command{
		Name:      "show",
		Usage:     "Print the spec of the root filesystem of an image, or the entry for a path",
		ArgsUsage: "<image> [path]",
		Description: `Without a path this prints the whole spec, for use with "gomtree validate".

Symlinks in the path are followed, other than for its last element. The path that
is printed is the one without symlinks.`,
		Flags: append([]cli.Flag{
			&cli.BoolFlag{
				Name:    "recursive",
				Aliases: []string{"r"},
				Usage:   "Print the entries for all that is below the path as well, each with its full path",
			},
		}, readFlags()...),
		Action: func(c *cli.Context) error {
			if c.NArg() < 1 || c.NArg() > 2 {
				return errors.New("an image and optionally one path are required, after all of the options")
			}
			if c.Bool("recursive") && c.NArg() != 2 {
				return errors.New("--recursive needs a path, which can be /")
			}
			_, artifact, err := readArtifact(c, c.Args().First(), oci.ArtifactTypeRootfs)
			if err != nil {
				return err
			}
			if c.NArg() == 1 {
				text, err := artifact.SpecText(0)
				if err != nil {
					return err
				}
				_, err = c.App.Writer.Write(text)
				return err
			}
			spec, err := artifact.Spec(0)
			if err != nil {
				return err
			}
			entries, err := oci.LookupPath(spec, c.Args().Get(1), c.Bool("recursive"))
			if err != nil {
				return err
			}
			if len(entries) == 0 {
				return fmt.Errorf("%q is not in the image", c.Args().Get(1))
			}
			for _, e := range entries {
				if _, err := fmt.Fprintln(c.App.Writer, e); err != nil {
					return err
				}
			}
			return nil
		},
	}
}

func newHistoryCommand() *cli.Command {
	return &cli.Command{
		Name:      "history",
		Usage:     "Show which layers of an image added, changed or removed a path",
		ArgsUsage: "<image> <path>",
		Description: `For each of these layers this prints its position, its digest, and how it was
created if the image has that. A file is "rewritten" if a layer has it again with
no difference in the keywords. For a directory, this is not about what is in it.`,
		Flags: readFlags(),
		Action: func(c *cli.Context) error {
			if c.NArg() != 2 {
				return errors.New("an image and a path are required, after all of the options")
			}
			img, artifact, err := readArtifact(c, c.Args().First(), oci.ArtifactTypeLayers)
			if err != nil {
				return err
			}
			specs := make([]*mtree.DirectoryHierarchy, len(artifact.Blobs))
			for i := range specs {
				if specs[i], err = artifact.Spec(i); err != nil {
					return err
				}
			}
			changes, err := oci.PathHistory(specs, c.Args().Get(1))
			if err != nil {
				return err
			}
			if len(changes) == 0 {
				return fmt.Errorf("%q is not in any layer of the image", c.Args().Get(1))
			}
			createdBy := layersCreatedBy(img)
			for _, change := range changes {
				fmt.Fprintf(c.App.Writer, "layer %d  %s", change.Layer, img.Manifest.Layers[change.Layer].Digest)
				if by := createdBy[change.Layer]; by != "" {
					fmt.Fprintf(c.App.Writer, "  %s", by)
				}
				fmt.Fprintf(c.App.Writer, "\n  %s\n", formatChange(change))
			}
			return nil
		},
	}
}

func formatChange(change oci.PathChange) string {
	switch {
	case change.New == nil:
		return fmt.Sprintf("%-9s  %s", change.Type, oci.EncodePath(change.Old.Path))
	case change.Type == oci.Modified && change.Old.Path == change.New.Path:
		keys := formatKeys(change.Old.Keys, change.New.Keys)
		return fmt.Sprintf("%-9s  %s  %s", change.Type, oci.EncodePath(change.New.Path), keys)
	default:
		return fmt.Sprintf("%-9s  %s", change.Type, change.New)
	}
}

// formatKeys returns the differences between two lists of keywords.
func formatKeys(from, to []mtree.KeyVal) string {
	value := func(list []mtree.KeyVal, kw mtree.Keyword) *string {
		for _, kv := range list {
			if kv.Keyword() == kw {
				v := kv.Value()
				return &v
			}
		}
		return nil
	}
	var parts []string
	for _, kv := range to {
		if v := value(from, kv.Keyword()); v == nil || *v != kv.Value() {
			now := kv.Value()
			parts = append(parts, formatKey(kv.Keyword(), v, &now))
		}
	}
	for _, kv := range from {
		if value(to, kv.Keyword()) == nil {
			was := kv.Value()
			parts = append(parts, formatKey(kv.Keyword(), &was, nil))
		}
	}
	return strings.Join(parts, ", ")
}

func formatKey(kw mtree.Keyword, from, to *string) string {
	str := func(s *string) string {
		if s == nil {
			return "(none)"
		}
		return *s
	}
	return fmt.Sprintf("%s %s -> %s", kw, str(from), str(to))
}

// layersCreatedBy returns how each layer was created, in a form for one line. It
// is empty for all if the image does not have this for exactly its layers.
func layersCreatedBy(img *oci.Image) []string {
	layers := make([]string, len(img.Manifest.Layers))
	var history []ocispec.History
	for _, h := range img.Config.History {
		if !h.EmptyLayer {
			history = append(history, h)
		}
	}
	if len(history) != len(layers) {
		return layers
	}
	const maxLen = 100
	for i, h := range history {
		// It is from the image, so it can have anything in it.
		text := strings.Map(func(r rune) rune {
			if unicode.IsPrint(r) {
				return r
			}
			return ' '
		}, h.CreatedBy)
		runes := []rune(strings.Join(strings.Fields(text), " "))
		if len(runes) > maxLen {
			runes = append(runes[:maxLen-1], '…')
		}
		layers[i] = string(runes)
	}
	return layers
}
