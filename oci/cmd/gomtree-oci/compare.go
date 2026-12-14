package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/sirupsen/logrus"
	cli "github.com/urfave/cli/v2"
	"github.com/vbatts/go-mtree"
	"github.com/vbatts/go-mtree/oci"
)

// errDifferent is for exiting with 1, without a message. Like with diff(1), the
// exit code is 2 for any other error.
var errDifferent = cli.Exit("", 1)

// compareAction has the exit codes of diff(1).
func compareAction(action cli.ActionFunc) cli.ActionFunc {
	return func(c *cli.Context) error {
		err := action(c)
		if err == nil || err == errDifferent {
			return err
		}
		logrus.Error(err)
		return cli.Exit("", 2)
	}
}

const compareDescription = `Each line has a path with "+" if it is only in the second one, "-" if it is only
in the first one, or "M" and what is different.

The exit code is 0 if there are no differences, 1 if there are, and 2 if there was
an error.`

func formatFlag() cli.Flag {
	return &cli.StringFlag{
		Name:  "result-format",
		Usage: "How to print the differences: text, json or path",
		Value: "text",
	}
}

var deltaFormats = map[string]func(io.Writer, []mtree.InodeDelta) error{
	"text": func(w io.Writer, deltas []mtree.InodeDelta) error {
		for _, d := range deltas {
			if _, err := fmt.Fprintln(w, formatDelta(d)); err != nil {
				return err
			}
		}
		return nil
	},
	"json": func(w io.Writer, deltas []mtree.InodeDelta) error {
		if deltas == nil {
			deltas = []mtree.InodeDelta{}
		}
		return json.NewEncoder(w).Encode(deltas)
	},
	"path": func(w io.Writer, deltas []mtree.InodeDelta) error {
		for _, d := range deltas {
			if _, err := fmt.Fprintln(w, oci.EncodePath(d.Path())); err != nil {
				return err
			}
		}
		return nil
	},
}

func formatDelta(d mtree.InodeDelta) string {
	p := oci.EncodePath(d.Path())
	switch d.Type() {
	case mtree.Extra:
		return "+ " + p
	case mtree.Missing:
		return "- " + p
	}
	var keys []string
	for _, k := range d.Diff() {
		keys = append(keys, formatKey(k.Name(), k.Old(), k.New()))
	}
	return "M " + p + "  " + strings.Join(keys, ", ")
}

// printDeltas prints the differences, and returns errDifferent if there are any.
func printDeltas(c *cli.Context, deltas []mtree.InodeDelta) error {
	if err := deltaFormats[c.String("result-format")](c.App.Writer, deltas); err != nil {
		return err
	}
	if len(deltas) > 0 {
		return errDifferent
	}
	return nil
}

func checkFormat(c *cli.Context) error {
	if _, ok := deltaFormats[c.String("result-format")]; !ok {
		return fmt.Errorf("unknown format %q, only text, json and path are supported", c.String("result-format"))
	}
	return nil
}

// compareFlags are for the commands that compare the keywords of specs.
func compareFlags() []cli.Flag {
	return append([]cli.Flag{
		useKeywordsFlag("Compare only the specified (delimited by comma or space) keywords (default: all that the spec was created with)"),
		removeKeywordsFlag("Do not compare the specified keywords"),
		formatFlag(),
	}, readFlags()...)
}

func newDiffCommand() *cli.Command {
	return &cli.Command{
		Name:        "diff",
		Usage:       "Compare the root filesystems of two images",
		ArgsUsage:   "<image> <image>",
		Description: compareDescription,
		Flags:       compareFlags(),
		Action: compareAction(func(c *cli.Context) error {
			if c.NArg() != 2 {
				return errors.New("two images are required, after all of the options")
			}
			if err := checkFormat(c); err != nil {
				return err
			}
			_, a, err := readArtifact(c, c.Args().Get(0), oci.ArtifactTypeRootfs)
			if err != nil {
				return err
			}
			_, b, err := readArtifact(c, c.Args().Get(1), oci.ArtifactTypeRootfs)
			if err != nil {
				return err
			}
			changes, err := keywordFlagValues(c)
			if err != nil {
				return err
			}
			selected, err := changes.apply(slices.Concat(a.Keywords(), b.Keywords()))
			if err != nil {
				return err
			}
			deltas, keywords, err := oci.CompareRootfs(a, b, selected...)
			if err != nil {
				return err
			}
			for _, kw := range selected {
				if !slices.Contains(keywords, kw) {
					logrus.Warnf("not comparing %s, as only one of the images has it in its spec", kw)
				}
			}
			return printDeltas(c, deltas)
		}),
	}
}

func newValidateCommand() *cli.Command {
	return &cli.Command{
		Name:      "validate",
		Usage:     "Compare a directory to the root filesystem of an image",
		ArgsUsage: "<image>",
		Description: compareDescription + `

The first one is the image, and the second one is the directory. Reading all of a
root filesystem, and its owners being right, usually requires root.`,
		Flags: append([]cli.Flag{
			&cli.StringFlag{
				Name:     "path",
				Aliases:  []string{"p"},
				Usage:    "The `DIR` to compare",
				Required: true,
			},
			&cli.BoolFlag{
				Name:    "ignore-extra",
				Aliases: []string{"e"},
				Usage:   "Ignore what is in the directory but not in the image",
			},
			&cli.BoolFlag{
				Name:    "no-xdev",
				Aliases: []string{"x"},
				Usage:   "Ignore other filesystems that are mounted in the directory, such as /proc of a container",
			},
		}, compareFlags()...),
		Action: compareAction(func(c *cli.Context) error {
			if c.NArg() != 1 {
				return errors.New("exactly one image is required, after all of the options")
			}
			if err := checkFormat(c); err != nil {
				return err
			}
			_, rootfs, err := readArtifact(c, c.Args().First(), oci.ArtifactTypeRootfs)
			if err != nil {
				return err
			}
			changes, err := keywordFlagValues(c)
			if err != nil {
				return err
			}
			keywords, err := changes.apply(rootfs.Keywords())
			if err != nil {
				return err
			}
			deltas, err := oci.CheckDir(c.String("path"), rootfs, oci.CheckOptions{
				Keywords:      keywords,
				IgnoreExtra:   c.Bool("ignore-extra"),
				OneFileSystem: c.Bool("no-xdev"),
			})
			if err != nil {
				return err
			}
			return printDeltas(c, deltas)
		}),
	}
}
