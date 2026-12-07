package toolchain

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

var (
	// ErrChecksumMismatch indicates that a downloaded file's SHA-256 digest
	// does not match the expected checksum.
	ErrChecksumMismatch = errors.New("sha256 checksum mismatch")

	// ErrInvalidArchivePath indicates that an archive entry path or link target
	// is absolute or attempts to escape the destination directory.
	ErrInvalidArchivePath = errors.New("invalid archive entry path")
)

const (
	maxSymlinkTargetBytes = 64 * 1024
	maxSymlinkHops        = 40
)

// ParseSHASUMS256 parses a SHASUMS256.txt document into a filename -> lowercase hex digest map.
func ParseSHASUMS256(content string) map[string]string {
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

// VerifyFileSHA256 streams path through SHA-256 and verifies it matches expectedHex.
func VerifyFileSHA256(path string, expectedHex string) error {
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open file for sha256 verification: %w", err)
	}
	defer f.Close()

	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return fmt.Errorf("hash file %s: %w", path, err)
	}

	actual := hex.EncodeToString(h.Sum(nil))
	expected := strings.ToLower(strings.TrimSpace(expectedHex))
	if actual != expected {
		return fmt.Errorf("%w: expected %s, got %s", ErrChecksumMismatch, expected, actual)
	}
	return nil
}

// ExtractTarGz safely extracts a .tar.gz archive into destDir with Zip Slip protection.
func ExtractTarGz(archivePath, destDir string) error {
	ext, err := newArchiveExtractor(destDir)
	if err != nil {
		return err
	}

	f, err := os.Open(archivePath)
	if err != nil {
		return fmt.Errorf("open tar.gz archive %s: %w", archivePath, err)
	}
	defer f.Close()

	gzr, err := gzip.NewReader(f)
	if err != nil {
		return fmt.Errorf("create gzip reader for %s: %w", archivePath, err)
	}
	defer gzr.Close()

	tr := tar.NewReader(gzr)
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

		target, err := safeArchivePath(ext.absDest, hdr.Name)
		if err != nil {
			return err
		}

		switch hdr.Typeflag {
		case tar.TypeDir:
			if target == ext.absDest {
				continue
			}
			if err := ext.extractDir(target); err != nil {
				return err
			}

		case tar.TypeReg:
			if target == ext.absDest {
				return fmt.Errorf("%w: regular file cannot overwrite destination root %q", ErrInvalidArchivePath, hdr.Name)
			}
			mode := (os.FileMode(hdr.Mode) & 0o777) | 0o600
			if err := ext.extractRegularFile(target, tr, mode); err != nil {
				return err
			}

		case tar.TypeSymlink:
			if target == ext.absDest {
				return fmt.Errorf("%w: symlink cannot overwrite destination root %q", ErrInvalidArchivePath, hdr.Name)
			}
			if err := ext.extractSymlink(target, hdr.Linkname); err != nil {
				return err
			}

		case tar.TypeLink:
			if target == ext.absDest {
				return fmt.Errorf("%w: hardlink cannot overwrite destination root %q", ErrInvalidArchivePath, hdr.Name)
			}
			if err := ext.extractHardlink(target, hdr.Linkname); err != nil {
				return err
			}

		default:
			return fmt.Errorf("unsupported tar entry type %q for %q", hdr.Typeflag, hdr.Name)
		}
	}

	if err := gzr.Close(); err != nil {
		return fmt.Errorf("close gzip reader: %w", err)
	}
	return nil
}

// ExtractZip safely extracts a .zip archive into destDir with Zip Slip protection.
func ExtractZip(archivePath, destDir string) error {
	ext, err := newArchiveExtractor(destDir)
	if err != nil {
		return err
	}

	zr, err := zip.OpenReader(archivePath)
	if err != nil {
		return fmt.Errorf("open zip archive %s: %w", archivePath, err)
	}
	defer zr.Close()

	for _, f := range zr.File {
		target, err := safeArchivePath(ext.absDest, f.Name)
		if err != nil {
			return err
		}

		fileMode := f.Mode()
		if f.FileInfo().IsDir() || strings.HasSuffix(f.Name, "\\") {
			if target == ext.absDest {
				continue
			}
			if err := ext.extractDir(target); err != nil {
				return err
			}
			continue
		}

		if target == ext.absDest {
			return fmt.Errorf("%w: archive entry cannot overwrite destination root %q", ErrInvalidArchivePath, f.Name)
		}

		if fileMode&os.ModeSymlink != 0 {
			linkTarget, err := readZipSymlinkTarget(f)
			if err != nil {
				return err
			}
			if err := ext.extractSymlink(target, linkTarget); err != nil {
				return err
			}
			continue
		}

		var mode os.FileMode
		if f.ExternalAttrs>>16 == 0 {
			mode = 0o644
		} else {
			mode = (fileMode & 0o777) | 0o600
		}
		if err := ext.extractZipFile(target, f, mode); err != nil {
			return err
		}
	}

	return nil
}

type recordedSymlink struct {
	realParent string
	linkname   string
}

type archiveExtractor struct {
	absDest  string
	realDest string
	symlinks map[string]recordedSymlink
}

func newArchiveExtractor(destDir string) (*archiveExtractor, error) {
	absDest, err := filepath.Abs(destDir)
	if err != nil {
		return nil, fmt.Errorf("resolve extract destination %s: %w", destDir, err)
	}
	absDest = filepath.Clean(absDest)

	if err := os.MkdirAll(absDest, 0o755); err != nil {
		return nil, fmt.Errorf("create extract destination %s: %w", absDest, err)
	}

	realDest, err := filepath.EvalSymlinks(absDest)
	if err != nil {
		return nil, fmt.Errorf("resolve symlinks for destination %s: %w", absDest, err)
	}
	return &archiveExtractor{
		absDest:  absDest,
		realDest: filepath.Clean(realDest),
		symlinks: make(map[string]recordedSymlink),
	}, nil
}

func readZipSymlinkTarget(f *zip.File) (string, error) {
	rc, err := f.Open()
	if err != nil {
		return "", fmt.Errorf("open zip symlink entry %q: %w", f.Name, err)
	}
	defer rc.Close()

	data, err := io.ReadAll(io.LimitReader(rc, maxSymlinkTargetBytes+1))
	if err != nil {
		return "", fmt.Errorf("read zip symlink entry %q: %w", f.Name, err)
	}
	if len(data) > maxSymlinkTargetBytes {
		return "", fmt.Errorf("%w: symlink target too long for %q", ErrInvalidArchivePath, f.Name)
	}
	return string(data), nil
}

func (e *archiveExtractor) extractZipFile(target string, f *zip.File, mode os.FileMode) error {
	rc, err := f.Open()
	if err != nil {
		return fmt.Errorf("open zip entry %q: %w", f.Name, err)
	}
	defer rc.Close()

	return e.extractRegularFile(target, rc, mode)
}

func safeArchivePath(absDest, entryName string) (string, error) {
	if entryName == "" {
		return "", fmt.Errorf("%w: empty entry path", ErrInvalidArchivePath)
	}
	if strings.ContainsRune(entryName, '\x00') {
		return "", fmt.Errorf("%w: path %q contains NUL byte", ErrInvalidArchivePath, entryName)
	}
	if isAbsoluteOrDrivePath(entryName) {
		return "", fmt.Errorf("%w: absolute path %q", ErrInvalidArchivePath, entryName)
	}

	slashPath := strings.ReplaceAll(entryName, "\\", "/")
	cleaned := path.Clean(slashPath)
	if cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return "", fmt.Errorf("%w: path escapes destination %q", ErrInvalidArchivePath, entryName)
	}

	target := filepath.Join(absDest, filepath.FromSlash(cleaned))
	if !isWithinDir(absDest, target) {
		return "", fmt.Errorf("%w: path escapes destination %q", ErrInvalidArchivePath, entryName)
	}
	return target, nil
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

func isWithinDir(baseDir, target string) bool {
	rel, err := filepath.Rel(baseDir, target)
	if err != nil {
		return false
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	return true
}

// resolveWithinDest walks relPath segment by segment from startDir without
// lexically collapsing ".." across symlinks, resolving any encountered symlinks
// via os.Readlink and verifying that every step stays within realDest.
func resolveWithinDest(realDest, startDir, relPath string, depth int) (string, error) {
	if depth > maxSymlinkHops {
		return "", fmt.Errorf("%w: symlink resolution depth exceeded", ErrInvalidArchivePath)
	}
	if strings.ContainsRune(relPath, '\x00') {
		return "", fmt.Errorf("%w: path %q contains NUL byte", ErrInvalidArchivePath, relPath)
	}
	if isAbsoluteOrDrivePath(relPath) {
		return "", fmt.Errorf("%w: absolute path %q", ErrInvalidArchivePath, relPath)
	}

	cur := filepath.Clean(startDir)
	if !isWithinDir(realDest, cur) {
		return "", fmt.Errorf("%w: base path escapes destination %q", ErrInvalidArchivePath, startDir)
	}

	slashPath := strings.ReplaceAll(relPath, "\\", "/")
	for _, seg := range strings.Split(slashPath, "/") {
		switch seg {
		case "", ".":
			continue
		case "..":
			cur = filepath.Dir(cur)
			if !isWithinDir(realDest, cur) {
				return "", fmt.Errorf("%w: path %q escapes destination", ErrInvalidArchivePath, relPath)
			}
		default:
			next := filepath.Join(cur, seg)
			if !isWithinDir(realDest, next) {
				return "", fmt.Errorf("%w: path %q escapes destination", ErrInvalidArchivePath, relPath)
			}

			fi, err := os.Lstat(next)
			if errors.Is(err, os.ErrNotExist) {
				cur = next
				continue
			}
			if err != nil {
				return "", fmt.Errorf("%w: stat %q: %v", ErrInvalidArchivePath, next, err)
			}

			if fi.Mode()&os.ModeSymlink != 0 {
				linkTarget, err := os.Readlink(next)
				if err != nil {
					return "", fmt.Errorf("%w: readlink %q: %v", ErrInvalidArchivePath, next, err)
				}
				if linkTarget == "" || isAbsoluteOrDrivePath(linkTarget) {
					return "", fmt.Errorf("%w: invalid symlink target %q", ErrInvalidArchivePath, linkTarget)
				}
				resolved, err := resolveWithinDest(realDest, cur, linkTarget, depth+1)
				if err != nil {
					return "", err
				}
				cur = resolved
				continue
			}

			cur = next
		}
	}

	if !isWithinDir(realDest, cur) {
		return "", fmt.Errorf("%w: path %q escapes destination", ErrInvalidArchivePath, relPath)
	}
	return cur, nil
}

func (e *archiveExtractor) ensureParentWithin(parentDir string) (string, error) {
	relParent, err := filepath.Rel(e.absDest, parentDir)
	if err != nil || relParent == ".." || strings.HasPrefix(relParent, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("%w: parent path escapes destination %q", ErrInvalidArchivePath, parentDir)
	}
	if _, err := resolveWithinDest(e.realDest, e.realDest, relParent, 0); err != nil {
		return "", err
	}

	if err := os.MkdirAll(parentDir, 0o755); err != nil {
		return "", fmt.Errorf("create parent directory %s: %w", parentDir, err)
	}

	realParent, err := filepath.EvalSymlinks(parentDir)
	if err != nil {
		return "", fmt.Errorf("resolve parent directory %s: %w", parentDir, err)
	}
	realParent = filepath.Clean(realParent)
	if !isWithinDir(e.realDest, realParent) {
		return "", fmt.Errorf("%w: resolved parent escapes destination %q", ErrInvalidArchivePath, parentDir)
	}
	return realParent, nil
}

func (e *archiveExtractor) extractDir(target string) error {
	if _, err := e.ensureParentWithin(filepath.Dir(target)); err != nil {
		return err
	}
	relTarget, err := filepath.Rel(e.absDest, target)
	if err != nil || relTarget == ".." || strings.HasPrefix(relTarget, ".."+string(filepath.Separator)) {
		return fmt.Errorf("%w: directory escapes destination %q", ErrInvalidArchivePath, target)
	}
	if _, err := resolveWithinDest(e.realDest, e.realDest, relTarget, 0); err != nil {
		return err
	}

	if err := os.MkdirAll(target, 0o755); err != nil {
		return fmt.Errorf("create directory %s: %w", target, err)
	}
	realTarget, err := filepath.EvalSymlinks(target)
	if err != nil {
		return fmt.Errorf("resolve directory %s: %w", target, err)
	}
	if !isWithinDir(e.realDest, filepath.Clean(realTarget)) {
		return fmt.Errorf("%w: directory escapes destination %q", ErrInvalidArchivePath, target)
	}
	return nil
}

func (e *archiveExtractor) extractRegularFile(target string, r io.Reader, mode os.FileMode) error {
	if _, err := e.ensureParentWithin(filepath.Dir(target)); err != nil {
		return err
	}
	if err := removeIfSymlink(target); err != nil {
		return err
	}
	delete(e.symlinks, target)

	out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return fmt.Errorf("create file %s: %w", target, err)
	}

	_, copyErr := io.Copy(out, r)
	closeErr := out.Close()
	if copyErr != nil {
		return fmt.Errorf("write file %s: %w", target, copyErr)
	}
	if closeErr != nil {
		return fmt.Errorf("close file %s: %w", target, closeErr)
	}
	if err := os.Chmod(target, mode); err != nil {
		return fmt.Errorf("chmod file %s: %w", target, err)
	}
	return nil
}

func (e *archiveExtractor) extractSymlink(target, linkname string) error {
	if linkname == "" {
		return fmt.Errorf("%w: empty symlink target", ErrInvalidArchivePath)
	}
	if strings.ContainsRune(linkname, '\x00') {
		return fmt.Errorf("%w: symlink target %q contains NUL byte", ErrInvalidArchivePath, linkname)
	}
	if isAbsoluteOrDrivePath(linkname) {
		return fmt.Errorf("%w: absolute symlink target %q", ErrInvalidArchivePath, linkname)
	}

	realParent, err := e.ensureParentWithin(filepath.Dir(target))
	if err != nil {
		return err
	}

	if _, err := resolveWithinDest(e.realDest, realParent, linkname, 0); err != nil {
		return fmt.Errorf("symlink target %q: %w", linkname, err)
	}

	if err := removeIfExists(target); err != nil {
		return err
	}
	delete(e.symlinks, target)

	relLink := filepath.FromSlash(strings.ReplaceAll(linkname, "\\", "/"))
	if err := os.Symlink(relLink, target); err != nil {
		return fmt.Errorf("create symlink %s -> %s: %w", target, relLink, err)
	}

	e.symlinks[target] = recordedSymlink{
		realParent: realParent,
		linkname:   linkname,
	}

	// Re-validate all recorded symlinks so reverse-order chains or loops are caught.
	for _, rec := range e.symlinks {
		if _, err := resolveWithinDest(e.realDest, rec.realParent, rec.linkname, 0); err != nil {
			_ = os.Remove(target)
			delete(e.symlinks, target)
			return fmt.Errorf("symlink chain %q: %w", rec.linkname, err)
		}
	}

	return nil
}

func (e *archiveExtractor) extractHardlink(target, linkname string) error {
	linkTarget, err := safeArchivePath(e.absDest, linkname)
	if err != nil {
		return fmt.Errorf("invalid hardlink target %q: %w", linkname, err)
	}
	if linkTarget == e.absDest {
		return fmt.Errorf("%w: hardlink target cannot be destination root %q", ErrInvalidArchivePath, linkname)
	}

	if _, err := resolveWithinDest(e.realDest, e.realDest, linkname, 0); err != nil {
		return fmt.Errorf("hardlink target %q: %w", linkname, err)
	}

	if _, err := e.ensureParentWithin(filepath.Dir(target)); err != nil {
		return err
	}

	if err := removeIfExists(target); err != nil {
		return err
	}
	delete(e.symlinks, target)

	if err := os.Link(linkTarget, target); err != nil {
		return fmt.Errorf("create hardlink %s -> %s: %w", target, linkTarget, err)
	}
	return nil
}

func removeIfSymlink(p string) error {
	fi, err := os.Lstat(p)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("stat %s: %w", p, err)
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		if err := os.Remove(p); err != nil {
			return fmt.Errorf("remove existing symlink %s: %w", p, err)
		}
	}
	return nil
}

func removeIfExists(p string) error {
	if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove existing path %s: %w", p, err)
	}
	return nil
}
