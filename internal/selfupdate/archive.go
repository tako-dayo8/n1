package selfupdate

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
)

func parseSHA256Sums(content string) map[string]string {
	sums := make(map[string]string)
	for _, rawLine := range strings.Split(content, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}

		sepIdx := strings.IndexAny(line, " \t")
		if sepIdx < 0 {
			continue
		}

		digest := strings.ToLower(line[:sepIdx])
		if !isValidSHA256Hex(digest) {
			continue
		}

		filename := strings.TrimLeft(line[sepIdx:], " \t")
		filename = strings.TrimPrefix(filename, "*")
		filename = strings.TrimPrefix(filename, "./")
		if filename == "" {
			continue
		}

		sums[filename] = digest
	}
	return sums
}

func isValidSHA256Hex(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func verifyFileSHA256(filePath, expectedHex string) error {
	f, err := os.Open(filePath)
	if err != nil {
		return fmt.Errorf("open file for sha256 verification: %w", err)
	}
	defer func() { _ = f.Close() }()

	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return fmt.Errorf("hash file %s: %w", filePath, err)
	}

	actual := hex.EncodeToString(h.Sum(nil))
	expected := strings.ToLower(strings.TrimSpace(expectedHex))
	if actual != expected {
		return fmt.Errorf("%w: expected %s, got %s", ErrChecksumMismatch, expected, actual)
	}
	return nil
}

func extractBinaryFromArchive(archivePath, destPath, binaryName, archiveExt string) error {
	switch archiveExt {
	case ".tar.gz":
		return extractBinaryFromTarGz(archivePath, destPath, binaryName)
	case ".zip":
		return extractBinaryFromZip(archivePath, destPath, binaryName)
	default:
		return fmt.Errorf("unsupported archive format %q", archiveExt)
	}
}

func extractBinaryFromTarGz(archivePath, destPath, binaryName string) error {
	f, err := os.Open(archivePath)
	if err != nil {
		return fmt.Errorf("open tar.gz archive %s: %w", archivePath, err)
	}
	defer func() { _ = f.Close() }()

	gzr, err := gzip.NewReader(f)
	if err != nil {
		return fmt.Errorf("open gzip stream %s: %w", archivePath, err)
	}
	defer func() { _ = gzr.Close() }()

	tr := tar.NewReader(gzr)
	found := false

	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("read tar header: %w", err)
		}

		switch hdr.Typeflag {
		case tar.TypeXHeader, tar.TypeXGlobalHeader, tar.TypeGNULongName, tar.TypeGNULongLink:
			continue
		}

		cleaned, err := validateArchiveEntryPath(hdr.Name)
		if err != nil {
			return err
		}

		if hdr.Typeflag == tar.TypeSymlink || hdr.Typeflag == tar.TypeLink {
			return fmt.Errorf("archive %s contains disallowed link entry %q", filepath.Base(archivePath), hdr.Name)
		}

		if cleaned != binaryName {
			continue
		}

		if hdr.Typeflag != tar.TypeReg {
			return fmt.Errorf("archive entry %q is not a regular file", hdr.Name)
		}
		if found {
			return fmt.Errorf("archive %s contains duplicate binary entry %q", filepath.Base(archivePath), binaryName)
		}

		if err := writeRegularFile(destPath, tr); err != nil {
			return err
		}
		found = true
	}

	if err := gzr.Close(); err != nil {
		return fmt.Errorf("close gzip stream %s: %w", archivePath, err)
	}
	if !found {
		return fmt.Errorf("archive %s does not contain expected binary %q", filepath.Base(archivePath), binaryName)
	}
	return nil
}

func extractBinaryFromZip(archivePath, destPath, binaryName string) error {
	zr, err := zip.OpenReader(archivePath)
	if err != nil {
		return fmt.Errorf("open zip archive %s: %w", archivePath, err)
	}
	defer func() { _ = zr.Close() }()

	found := false
	for _, f := range zr.File {
		cleaned, err := validateArchiveEntryPath(f.Name)
		if err != nil {
			return err
		}

		mode := f.Mode()
		if mode&os.ModeSymlink != 0 {
			return fmt.Errorf("archive %s contains disallowed symlink entry %q", filepath.Base(archivePath), f.Name)
		}

		isDir := f.FileInfo().IsDir() || strings.HasSuffix(f.Name, "/") || strings.HasSuffix(f.Name, "\\")
		if cleaned != binaryName {
			continue
		}

		if isDir || !mode.IsRegular() {
			return fmt.Errorf("archive entry %q is not a regular file", f.Name)
		}
		if found {
			return fmt.Errorf("archive %s contains duplicate binary entry %q", filepath.Base(archivePath), binaryName)
		}

		if err := writeZipEntryToFile(f, destPath); err != nil {
			return err
		}
		found = true
	}

	if !found {
		return fmt.Errorf("archive %s does not contain expected binary %q", filepath.Base(archivePath), binaryName)
	}
	return nil
}

func writeZipEntryToFile(f *zip.File, destPath string) error {
	rc, err := f.Open()
	if err != nil {
		return fmt.Errorf("open zip entry %q: %w", f.Name, err)
	}

	writeErr := writeRegularFile(destPath, rc)
	closeErr := rc.Close()
	if writeErr != nil {
		return writeErr
	}
	if closeErr != nil {
		return fmt.Errorf("close zip entry %q: %w", f.Name, closeErr)
	}
	return nil
}

func writeRegularFile(destPath string, r io.Reader) error {
	out, err := os.OpenFile(destPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return fmt.Errorf("create extracted binary %s: %w", destPath, err)
	}

	_, copyErr := io.Copy(out, r)
	closeErr := out.Close()
	if copyErr != nil {
		return fmt.Errorf("write extracted binary %s: %w", destPath, copyErr)
	}
	if closeErr != nil {
		return fmt.Errorf("close extracted binary %s: %w", destPath, closeErr)
	}
	return nil
}

func validateArchiveEntryPath(entryName string) (string, error) {
	if entryName == "" {
		return "", errors.New("archive entry has empty path")
	}
	if strings.ContainsRune(entryName, '\x00') {
		return "", fmt.Errorf("archive entry %q contains NUL byte", entryName)
	}
	if isAbsoluteOrDrivePath(entryName) {
		return "", fmt.Errorf("archive entry %q uses absolute path", entryName)
	}

	slashPath := strings.ReplaceAll(entryName, "\\", "/")
	for _, seg := range strings.Split(slashPath, "/") {
		if seg == ".." {
			return "", fmt.Errorf("archive entry %q contains path traversal", entryName)
		}
	}

	cleaned := path.Clean(slashPath)
	if cleaned == ".." || strings.HasPrefix(cleaned, "../") || strings.HasPrefix(cleaned, "/") {
		return "", fmt.Errorf("archive entry %q escapes archive root", entryName)
	}
	return cleaned, nil
}

func isAbsoluteOrDrivePath(p string) bool {
	if strings.HasPrefix(p, "/") || strings.HasPrefix(p, "\\") || filepath.IsAbs(p) || filepath.VolumeName(p) != "" {
		return true
	}
	if len(p) >= 2 && p[1] == ':' && ((p[0] >= 'a' && p[0] <= 'z') || (p[0] >= 'A' && p[0] <= 'Z')) {
		return true
	}
	return false
}
