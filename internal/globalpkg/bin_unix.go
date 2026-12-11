//go:build !windows

package globalpkg

import (
	"fmt"
	"os"
	"path/filepath"
)

func binEntryPath(binDir, cmdName string) string {
	return filepath.Join(binDir, cmdName)
}

func binLookupKey(cmdName string) string {
	return cmdName
}

func stagedBinTargetPath(pkgDir, cmdName string) string {
	return filepath.Join(pkgDir, "node_modules", ".bin", cmdName)
}

func verifyStagedBinTarget(pkgDir, cmdName string) error {
	targetPath := stagedBinTargetPath(pkgDir, cmdName)
	info, err := os.Stat(targetPath)
	if err != nil {
		return fmt.Errorf("stat staged bin target %s for %q: %w", targetPath, cmdName, err)
	}
	if info.IsDir() {
		return fmt.Errorf("staged bin target %s for %q is a directory", targetPath, cmdName)
	}

	mode := info.Mode().Perm()
	if mode&0o111 != 0o111 {
		if err := os.Chmod(targetPath, mode|0o111); err != nil {
			return fmt.Errorf("chmod bin target %s for %q: %w", targetPath, cmdName, err)
		}
	}
	return nil
}

func installBinEntry(binDir, pkgDir, cmdName string) error {
	if err := verifyStagedBinTarget(pkgDir, cmdName); err != nil {
		return err
	}

	cleanBinDir := filepath.Clean(binDir)
	targetPath := stagedBinTargetPath(filepath.Clean(pkgDir), cmdName)
	relTarget, err := filepath.Rel(cleanBinDir, targetPath)
	if err != nil {
		return fmt.Errorf("compute relative bin symlink for %q: %w", cmdName, err)
	}

	tmpFile, err := os.CreateTemp(cleanBinDir, ".n1-bin-tmp-*")
	if err != nil {
		return fmt.Errorf("reserve temp bin symlink for %q: %w", cmdName, err)
	}
	tmpPath := tmpFile.Name()
	if err := tmpFile.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("close temp bin placeholder for %q: %w", cmdName, err)
	}
	if err := os.Remove(tmpPath); err != nil {
		return fmt.Errorf("prepare temp bin symlink path for %q: %w", cmdName, err)
	}

	if err := os.Symlink(relTarget, tmpPath); err != nil {
		return fmt.Errorf("create bin symlink %s -> %s: %w", tmpPath, relTarget, err)
	}

	linkPath := binEntryPath(cleanBinDir, cmdName)
	if err := os.Rename(tmpPath, linkPath); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("install bin symlink %s -> %s: %w", linkPath, relTarget, err)
	}
	return nil
}
