package shim

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

const (
	methodSymlink  = "symlink"
	methodHardlink = "hardlink"
	methodCopy     = "copy"
)

// ShimNames lists the shims installed under ~/.n1/bin (no npx or npm shims).
var ShimNames = []string{"node", "n1x"}

// InstalledShim describes a shim binary or symlink created by InstallShims.
type InstalledShim struct {
	Name   string
	Path   string
	Method string // "symlink", "hardlink", or "copy"
}

// InstallShims ensures binDir exists, validates targetBinary, and installs all
// shims in ShimNames pointing to targetBinary.
func InstallShims(binDir, targetBinary string) ([]InstalledShim, error) {
	if strings.TrimSpace(binDir) == "" {
		return nil, errors.New("bin directory is empty")
	}
	if strings.TrimSpace(targetBinary) == "" {
		return nil, errors.New("target binary path is empty")
	}

	absBinDir, err := filepath.Abs(binDir)
	if err != nil {
		return nil, fmt.Errorf("resolve bin directory %s: %w", binDir, err)
	}
	absBinDir = filepath.Clean(absBinDir)

	absTarget, err := filepath.Abs(targetBinary)
	if err != nil {
		return nil, fmt.Errorf("resolve target binary %s: %w", targetBinary, err)
	}
	realTarget, err := filepath.EvalSymlinks(absTarget)
	if err != nil {
		return nil, fmt.Errorf("resolve target binary %s: %w", targetBinary, err)
	}
	realTarget = filepath.Clean(realTarget)

	info, err := os.Stat(realTarget)
	if err != nil {
		return nil, fmt.Errorf("stat target binary %s: %w", realTarget, err)
	}
	if info.IsDir() {
		return nil, fmt.Errorf("target binary %s is a directory", realTarget)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("target binary %s is not a regular file", realTarget)
	}

	if err := os.MkdirAll(absBinDir, 0o755); err != nil {
		return nil, fmt.Errorf("create bin directory %s: %w", absBinDir, err)
	}

	installed := make([]InstalledShim, 0, len(ShimNames))
	for _, name := range ShimNames {
		s, err := installShim(absBinDir, name, realTarget)
		if err != nil {
			return nil, fmt.Errorf("install shim %s: %w", name, err)
		}
		installed = append(installed, s)
	}

	return installed, nil
}

func randomHex(byteLen int) (string, error) {
	buf := make([]byte, byteLen)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

func isSameFilePath(dir, name, realTarget string) bool {
	realDir := dir
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		realDir = resolved
	}
	candidate := filepath.Clean(filepath.Join(realDir, name))
	target := filepath.Clean(realTarget)
	if runtime.GOOS == "windows" {
		return strings.EqualFold(candidate, target)
	}
	return candidate == target
}
