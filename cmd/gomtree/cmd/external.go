package cmd

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"

	cli "github.com/urfave/cli/v2"
)

// NewOCICommand returns the "oci" subcommand, which is implemented by the
// separate gomtree-oci executable. It lives in its own Go module
// (github.com/vbatts/go-mtree/oci), so that the dependencies needed to work
// with registries and images stay out of this one.
func NewOCICommand() *cli.Command {
	return newExternalCommand(
		"oci",
		"Work with mtree specs of OCI images (requires gomtree-oci)",
		"go install github.com/vbatts/go-mtree/oci/cmd/gomtree-oci@latest",
	)
}

// newExternalCommand returns a subcommand that hands over to the executable
// "gomtree-<name>". Every argument after the subcommand is passed on verbatim,
// including flags like --help, and the environment, standard streams and exit
// code are those of the external command.
func newExternalCommand(name, usage, installHint string) *cli.Command {
	return &cli.Command{
		Name:            name,
		Usage:           usage,
		ArgsUsage:       "[arguments...]",
		SkipFlagParsing: true,
		HideHelp:        true, // --help and help belong to the external command
		Action: func(c *cli.Context) error {
			bin := "gomtree-" + name
			path, err := findExternal(bin)
			if errors.Is(err, exec.ErrNotFound) {
				return fmt.Errorf("%q needs the %s executable, which is not next to gomtree nor in $PATH; to install it: %s", name, bin, installHint)
			}
			if err != nil {
				return err
			}
			return runExternal(path, append([]string{bin}, c.Args().Slice()...))
		},
	}
}

// findExternal looks for the executable next to the running gomtree, so that
// the two are used as a matching pair, and then in $PATH.
func findExternal(bin string) (string, error) {
	if self, err := os.Executable(); err == nil {
		sibling := filepath.Join(filepath.Dir(self), bin)
		if runtime.GOOS == "windows" {
			sibling += ".exe"
		}
		path, err := exec.LookPath(sibling)
		if err == nil {
			return path, nil
		}
		if !errors.Is(err, exec.ErrNotFound) && !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
	}
	return exec.LookPath(bin)
}
