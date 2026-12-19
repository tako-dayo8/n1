//go:build windows

package globalpkg

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func binEntryPath(binDir, cmdName string) string {
	return filepath.Join(binDir, cmdName+".cmd")
}

func binLookupKey(cmdName string) string {
	return strings.ToLower(cmdName)
}

func stagedBinTargetPath(pkgDir, cmdName string) string {
	return filepath.Join(pkgDir, "node_modules", ".bin", cmdName+".cmd")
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
		return fmt.Errorf("compute relative bin wrapper path for %q: %w", cmdName, err)
	}

	winRelTarget := strings.ReplaceAll(filepath.ToSlash(relTarget), "/", `\`)
	content := fmt.Sprintf("@ECHO off\r\ncall \"%%~dp0\\%s\" %%*\r\n", winRelTarget)

	tmp, err := os.CreateTemp(cleanBinDir, ".n1-bin-tmp-*.cmd")
	if err != nil {
		return fmt.Errorf("create temp bin wrapper for %q: %w", cmdName, err)
	}
	tmpPath := tmp.Name()
	committed := false
	defer func() {
		if !committed {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := tmp.WriteString(content); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temp bin wrapper for %q: %w", cmdName, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp bin wrapper for %q: %w", cmdName, err)
	}
	if err := os.Chmod(tmpPath, 0o755); err != nil {
		return fmt.Errorf("chmod temp bin wrapper for %q: %w", cmdName, err)
	}

	wrapperPath := binEntryPath(cleanBinDir, cmdName)
	if err := os.Rename(tmpPath, wrapperPath); err != nil {
		return fmt.Errorf("install bin wrapper %s: %w", wrapperPath, err)
	}
	committed = true
	return nil
}
