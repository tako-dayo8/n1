//go:build windows

package linker

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func createBinEntry(binDir, cmdName, targetPath string) error {
	info, err := os.Stat(targetPath)
	if err != nil {
		return fmt.Errorf("stat bin target %s for %q: %w", targetPath, cmdName, err)
	}
	if info.IsDir() {
		return fmt.Errorf("bin target %s for %q is a directory", targetPath, cmdName)
	}

	relTarget, err := filepath.Rel(binDir, targetPath)
	if err != nil {
		return fmt.Errorf("compute relative bin path for %q: %w", cmdName, err)
	}

	winRelTarget := strings.ReplaceAll(filepath.ToSlash(relTarget), "/", `\`)
	content := fmt.Sprintf("@ECHO off\r\nnode \"%%~dp0\\%s\" %%*\r\n", winRelTarget)

	wrapperPath := filepath.Join(binDir, cmdName+".cmd")
	if err := os.Remove(wrapperPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove existing bin wrapper %s: %w", wrapperPath, err)
	}

	if err := os.WriteFile(wrapperPath, []byte(content), 0o755); err != nil {
		return fmt.Errorf("write bin wrapper %s: %w", wrapperPath, err)
	}

	return nil
}
