//go:build unix

package cmd

import (
	"fmt"
	"os"
	"syscall"
)

// runExternal replaces this process, so signals and the exit code need no
// forwarding. It only returns on failure.
func runExternal(path string, argv []string) error {
	return fmt.Errorf("running %s: %w", path, syscall.Exec(path, argv, os.Environ()))
}
