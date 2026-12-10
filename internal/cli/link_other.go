//go:build !windows

package cli

import (
	"fmt"
	"os"
)

func createLink(it LinkItem, opts Options) (string, error) {
	absSource, err := absoluteCleanPath(it.Source)
	if err != nil {
		return "", err
	}
	if err := os.Symlink(absSource, it.Target); err != nil {
		return "", fmt.Errorf("create symlink failed: %s -> %s: %w", it.Target, absSource, err)
	}
	return "symlink", nil
}
