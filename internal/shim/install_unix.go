//go:build !windows

package shim

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

func installShim(absBinDir, name, realTarget string) (InstalledShim, error) {
	if isSameFilePath(absBinDir, name, realTarget) {
		return InstalledShim{}, fmt.Errorf("refusing to overwrite target binary %s", realTarget)
	}

	linkTarget := realTarget
	if sameDir(filepath.Dir(realTarget), absBinDir) {
		linkTarget = filepath.Base(realTarget)
	}

	tmpPath, err := createTempSymlink(absBinDir, name, linkTarget)
	if err != nil {
		return InstalledShim{}, err
	}

	destPath := filepath.Join(absBinDir, name)
	if err := os.Rename(tmpPath, destPath); err != nil {
		_ = os.Remove(tmpPath)
		return InstalledShim{}, fmt.Errorf("replace shim %s: %w", destPath, err)
	}

	return InstalledShim{
		Name:   name,
		Path:   destPath,
		Method: methodSymlink,
	}, nil
}

func sameDir(a, b string) bool {
	if filepath.Clean(a) == filepath.Clean(b) {
		return true
	}
	ra, errA := filepath.EvalSymlinks(a)
	rb, errB := filepath.EvalSymlinks(b)
	if errA == nil && errB == nil {
		return filepath.Clean(ra) == filepath.Clean(rb)
	}
	return false
}

func createTempSymlink(dir, name, target string) (string, error) {
	for range 16 {
		suffix, err := randomHex(8)
		if err != nil {
			return "", fmt.Errorf("generate temp symlink name: %w", err)
		}
		tmpPath := filepath.Join(dir, fmt.Sprintf(".%s.tmp-%s", name, suffix))
		err = os.Symlink(target, tmpPath)
		if err == nil {
			return tmpPath, nil
		}
		if errors.Is(err, os.ErrExist) {
			continue
		}
		return "", fmt.Errorf("create temp symlink %s: %w", tmpPath, err)
	}
	return "", fmt.Errorf("create temp symlink in %s: too many name collisions", dir)
}
