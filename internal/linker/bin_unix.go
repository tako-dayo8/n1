//go:build !windows

package linker

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

func createBinEntry(binDir, cmdName, targetPath string) error {
	info, err := os.Stat(targetPath)
	if err != nil {
		return fmt.Errorf("stat bin target %s for %q: %w", targetPath, cmdName, err)
	}
	if info.IsDir() {
		return fmt.Errorf("bin target %s for %q is a directory", targetPath, cmdName)
	}

	mode := info.Mode().Perm()
	if mode&0o111 != 0o111 {
		if err := os.Chmod(targetPath, mode|0o111); err != nil {
			return fmt.Errorf("chmod bin target %s for %q: %w", targetPath, cmdName, err)
		}
	}

	relTarget, err := filepath.Rel(binDir, targetPath)
	if err != nil {
		return fmt.Errorf("compute relative bin path for %q: %w", cmdName, err)
	}

	linkPath := filepath.Join(binDir, cmdName)
	if err := os.Remove(linkPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove existing bin entry %s: %w", linkPath, err)
	}

	if err := os.Symlink(relTarget, linkPath); err != nil {
		return fmt.Errorf("create bin symlink %s -> %s: %w", linkPath, relTarget, err)
	}

	return nil
}
