//go:build !windows

package selfupdate

import (
	"fmt"
	"os"
	"path/filepath"
)

func replaceBinary(newBinaryPath, exePath string) error {
	dir := filepath.Dir(exePath)
	base := filepath.Base(exePath)

	tmpPath, err := stageBinaryFile(newBinaryPath, dir, base)
	if err != nil {
		return err
	}

	if err := os.Rename(tmpPath, exePath); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("atomic rename %s -> %s: %w", tmpPath, exePath, err)
	}
	return nil
}
