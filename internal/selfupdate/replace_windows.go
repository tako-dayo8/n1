//go:build windows

package selfupdate

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func replaceBinary(newBinaryPath, exePath string) error {
	dir := filepath.Dir(exePath)
	base := filepath.Base(exePath)

	cleanupStaleBackups(dir, base)

	tmpPath, err := stageBinaryFile(newBinaryPath, dir, base)
	if err != nil {
		return err
	}

	_, statErr := os.Stat(exePath)
	if errors.Is(statErr, os.ErrNotExist) {
		if err := os.Rename(tmpPath, exePath); err != nil {
			_ = os.Remove(tmpPath)
			return fmt.Errorf("install binary %s: %w", exePath, err)
		}
		return nil
	}
	if statErr != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("stat target binary %s: %w", exePath, statErr)
	}

	backupPath, err := uniqueBackupPath(dir, base)
	if err != nil {
		_ = os.Remove(tmpPath)
		return err
	}

	if err := os.Rename(exePath, backupPath); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("move current binary %s to backup %s: %w", exePath, backupPath, err)
	}

	if err := os.Rename(tmpPath, exePath); err != nil {
		_ = os.Rename(backupPath, exePath)
		_ = os.Remove(tmpPath)
		return fmt.Errorf("move new binary into place at %s: %w", exePath, err)
	}

	// Best-effort removal: Windows may hold an execution lock on the old image until exit.
	_ = os.Remove(backupPath)
	return nil
}

func cleanupStaleBackups(dir, base string) {
	prefix := strings.ToLower(fmt.Sprintf(".%s.old-", base))
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		if strings.HasPrefix(strings.ToLower(entry.Name()), prefix) {
			_ = os.Remove(filepath.Join(dir, entry.Name()))
		}
	}
}

func uniqueBackupPath(dir, base string) (string, error) {
	for range 16 {
		suffix, err := randomHex(8)
		if err != nil {
			return "", fmt.Errorf("generate backup filename: %w", err)
		}
		candidate := filepath.Join(dir, fmt.Sprintf(".%s.old-%s", base, suffix))
		if _, err := os.Lstat(candidate); errors.Is(err, os.ErrNotExist) {
			return candidate, nil
		}
	}
	return "", fmt.Errorf("generate backup filename in %s: too many name collisions", dir)
}

func randomHex(byteLen int) (string, error) {
	buf := make([]byte, byteLen)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}
