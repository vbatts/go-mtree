//go:build !unix

package cmd

import (
	"errors"
	"fmt"
	"os"
	"os/exec"

	cli "github.com/urfave/cli/v2"
)

// runExternal runs the command to completion, and exits with its exit code.
func runExternal(path string, argv []string) error {
	cmd := exec.Command(path, argv[1:]...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr

	err := cmd.Run()
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		// The command has already reported its own error.
		return cli.Exit("", exitErr.ExitCode())
	}
	if err != nil {
		return fmt.Errorf("running %s: %w", path, err)
	}
	return nil
}
