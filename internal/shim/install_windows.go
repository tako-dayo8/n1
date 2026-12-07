//go:build windows

package shim

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

func installShim(absBinDir, name, realTarget string) (InstalledShim, error) {
	fileName := name + ".exe"
	if isSameFilePath(absBinDir, fileName, realTarget) {
		return InstalledShim{}, fmt.Errorf("refusing to overwrite target binary %s", realTarget)
	}

	tmpPath, method, err := stageShimFile(absBinDir, name, realTarget)
	if err != nil {
		return InstalledShim{}, err
	}

	destPath := filepath.Join(absBinDir, fileName)
	if err := replaceFile(tmpPath, destPath); err != nil {
		_ = os.Remove(tmpPath)
		return InstalledShim{}, fmt.Errorf("replace shim %s: %w", destPath, err)
	}

	return InstalledShim{
		Name:   name,
		Path:   destPath,
		Method: method,
	}, nil
}

func stageShimFile(dir, name, realTarget string) (string, string, error) {
	for range 16 {
		suffix, err := randomHex(8)
		if err != nil {
			return "", "", fmt.Errorf("generate temp shim name: %w", err)
		}
		tmpPath := filepath.Join(dir, fmt.Sprintf(".%s.tmp-%s.exe", name, suffix))

		if linkErr := os.Link(realTarget, tmpPath); linkErr == nil {
			return tmpPath, methodHardlink, nil
		} else if errors.Is(linkErr, os.ErrExist) {
			continue
		}

		if copyErr := copyFile(realTarget, tmpPath); copyErr == nil {
			return tmpPath, methodCopy, nil
		} else if errors.Is(copyErr, os.ErrExist) {
			continue
		} else {
			return "", "", fmt.Errorf("copy %s to %s: %w", realTarget, tmpPath, copyErr)
		}
	}
	return "", "", fmt.Errorf("stage shim in %s: too many name collisions", dir)
}

func copyFile(src, dst string) (retErr error) {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()

	info, err := in.Stat()
	if err != nil {
		return err
	}
	mode := info.Mode().Perm()
	if mode == 0 {
		mode = 0o755
	}

	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	defer func() {
		if retErr != nil {
			_ = out.Close()
			_ = os.Remove(dst)
		}
	}()

	if _, err := io.Copy(out, in); err != nil {
		return err
	}
	if err := out.Sync(); err != nil {
		return err
	}
	return out.Close()
}

func replaceFile(src, dst string) error {
	err := os.Rename(src, dst)
	if err == nil {
		return nil
	}

	info, statErr := os.Stat(dst)
	if statErr != nil || info.IsDir() {
		return err
	}

	suffix, randErr := randomHex(8)
	if randErr != nil {
		return err
	}
	backupPath := filepath.Join(filepath.Dir(dst), fmt.Sprintf(".%s.old-%s", filepath.Base(dst), suffix))
	if moveErr := os.Rename(dst, backupPath); moveErr != nil {
		return err
	}

	if replaceErr := os.Rename(src, dst); replaceErr != nil {
		_ = os.Rename(backupPath, dst)
		return replaceErr
	}

	_ = os.Remove(backupPath)
	return nil
}
