package store

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/tako-dayo8/n1/internal/config"
)

var (
	// ErrIntegrityMismatch indicates that a tarball's computed digest does not
	// match the expected W3C SRI integrity value.
	ErrIntegrityMismatch = errors.New("tarball integrity mismatch")

	// ErrInvalidArchivePath indicates that a tarball entry path or link target
	// is absolute, malformed, or attempts to escape the destination directory.
	ErrInvalidArchivePath = errors.New("invalid tarball entry path")
)

const maxSymlinkHops = 40

type sriCandidate struct {
	algo   string
	rawB64 string
	digest []byte
}

func integrityAlgoRank(algo string) int {
	switch algo {
	case "sha512":
		return 3
	case "sha256":
		return 2
	case "sha1":
		return 1
	default:
		return 0
	}
}

func newIntegrityHasher(algo string) (hash.Hash, error) {
	switch algo {
	case "sha512":
		return sha512.New(), nil
	case "sha256":
		return sha256.New(), nil
	case "sha1":
		return sha1.New(), nil
	default:
		return nil, fmt.Errorf("unsupported integrity algorithm %q", algo)
	}
}

func parseIntegrity(integrity string) (string, []sriCandidate, error) {
	trimmed := strings.TrimSpace(integrity)
	if trimmed == "" {
		return "", nil, errors.New("integrity string is empty")
	}

	tokens := strings.Fields(trimmed)
	bestRank := 0
	bestAlgo := ""
	byAlgo := make(map[string][]sriCandidate)

	for _, tok := range tokens {
		rawAlgo, b64, ok := strings.Cut(tok, "-")
		if !ok || rawAlgo == "" || b64 == "" {
			return "", nil, fmt.Errorf("malformed integrity token %q", tok)
		}

		algo := strings.ToLower(rawAlgo)
		rank := integrityAlgoRank(algo)
		if rank == 0 {
			continue
		}

		decoded, err := base64.StdEncoding.DecodeString(b64)
		if err != nil {
			return "", nil, fmt.Errorf("malformed base64 in integrity token %q: %w", tok, err)
		}
		if len(decoded) == 0 {
			return "", nil, fmt.Errorf("empty digest in integrity token %q", tok)
		}

		byAlgo[algo] = append(byAlgo[algo], sriCandidate{
			algo:   algo,
			rawB64: b64,
			digest: decoded,
		})
		if rank > bestRank {
			bestRank = rank
			bestAlgo = algo
		}
	}

	if bestRank == 0 {
		return "", nil, fmt.Errorf("unsupported integrity algorithm in %q", integrity)
	}

	return bestAlgo, byAlgo[bestAlgo], nil
}

// VerifyIntegrity verifies filePath against a W3C Subresource Integrity string
// ("<algo>-<base64>", optionally space-separated with multiple hashes).
// When multiple algorithms are present, the strongest supported algorithm is
// selected in order: sha512 > sha256 > sha1.
func VerifyIntegrity(filePath, integrity string) error {
	algo, candidates, err := parseIntegrity(integrity)
	if err != nil {
		return err
	}

	h, err := newIntegrityHasher(algo)
	if err != nil {
		return err
	}

	f, err := os.Open(filePath)
	if err != nil {
		return fmt.Errorf("open file for integrity verification %s: %w", filePath, err)
	}
	defer f.Close()

	if _, err := io.Copy(h, f); err != nil {
		return fmt.Errorf("hash file %s: %w", filePath, err)
	}

	actual := h.Sum(nil)
	for _, c := range candidates {
		if subtle.ConstantTimeCompare(actual, c.digest) == 1 {
			return nil
		}
	}

	actualB64 := base64.StdEncoding.EncodeToString(actual)
	return fmt.Errorf("%w: expected %s-%s, got %s-%s", ErrIntegrityMismatch, algo, candidates[0].rawB64, algo, actualB64)
}

// ExtractTarballStripFirst extracts a .tgz tarball into destDir while stripping
// the leading directory component from every entry and enforcing Zip Slip and
// symlink-chain escape protection.
func ExtractTarballStripFirst(tarballPath, destDir string) error {
	if strings.TrimSpace(destDir) == "" {
		return errors.New("extract destination directory is empty")
	}

	ext, err := newTarballExtractor(destDir)
	if err != nil {
		return err
	}

	f, err := os.Open(tarballPath)
	if err != nil {
		return fmt.Errorf("open tarball %s: %w", tarballPath, err)
	}
	defer f.Close()

	gzr, err := gzip.NewReader(f)
	if err != nil {
		return fmt.Errorf("create gzip reader for %s: %w", tarballPath, err)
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

		isDir := hdr.Typeflag == tar.TypeDir
		relPath, skip, err := stripFirstComponent(hdr.Name, isDir)
		if err != nil {
			return err
		}
		if skip {
			continue
		}

		target, err := joinSafeTarget(ext.absDest, relPath, hdr.Name)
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

type recordedSymlink struct {
	realParent string
	linkname   string
}

type tarballExtractor struct {
	absDest  string
	realDest string
	symlinks map[string]recordedSymlink
}

func newTarballExtractor(destDir string) (*tarballExtractor, error) {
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

	return &tarballExtractor{
		absDest:  absDest,
		realDest: filepath.Clean(realDest),
		symlinks: make(map[string]recordedSymlink),
	}, nil
}

// stripFirstComponent normalizes leading "./", rejects absolute/drive/traversal
// paths, and strips the leading directory component from entryName.
// For entries with no "/" after removing leading "./": directories are skipped
// as the stripped root directory, while non-directory entries keep their filename.
func stripFirstComponent(entryName string, isDir bool) (rel string, skip bool, err error) {
	if entryName == "" {
		return "", false, fmt.Errorf("%w: empty entry path", ErrInvalidArchivePath)
	}
	if strings.ContainsRune(entryName, '\x00') {
		return "", false, fmt.Errorf("%w: path %q contains NUL byte", ErrInvalidArchivePath, entryName)
	}
	if isAbsoluteOrDrivePath(entryName) {
		return "", false, fmt.Errorf("%w: absolute path %q", ErrInvalidArchivePath, entryName)
	}

	slashPath := strings.ReplaceAll(entryName, "\\", "/")
	trimmed := slashPath
	for strings.HasPrefix(trimmed, "./") {
		trimmed = strings.TrimPrefix(trimmed, "./")
		trimmed = strings.TrimLeft(trimmed, "/")
	}

	if trimmed == "" || trimmed == "." {
		if isDir {
			return "", true, nil
		}
		return "", false, fmt.Errorf("%w: entry cannot target destination root %q", ErrInvalidArchivePath, entryName)
	}
	if isAbsoluteOrDrivePath(trimmed) {
		return "", false, fmt.Errorf("%w: absolute path %q", ErrInvalidArchivePath, entryName)
	}
	if trimmed == ".." || strings.HasPrefix(trimmed, "../") {
		return "", false, fmt.Errorf("%w: path escapes destination %q", ErrInvalidArchivePath, entryName)
	}

	_, rest, hasSlash := strings.Cut(trimmed, "/")
	if !hasSlash {
		if isDir {
			return "", true, nil
		}
		return trimmed, false, nil
	}

	rest = strings.TrimLeft(rest, "/")
	if rest == "" {
		if isDir {
			return "", true, nil
		}
		return "", false, fmt.Errorf("%w: entry cannot target destination root %q", ErrInvalidArchivePath, entryName)
	}
	if isAbsoluteOrDrivePath(rest) {
		return "", false, fmt.Errorf("%w: absolute path %q", ErrInvalidArchivePath, entryName)
	}

	cleaned := path.Clean(rest)
	if cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return "", false, fmt.Errorf("%w: path escapes destination %q", ErrInvalidArchivePath, entryName)
	}
	if cleaned == "." || cleaned == "" {
		if isDir {
			return "", true, nil
		}
		return "", false, fmt.Errorf("%w: entry cannot target destination root %q", ErrInvalidArchivePath, entryName)
	}
	if isAbsoluteOrDrivePath(cleaned) {
		return "", false, fmt.Errorf("%w: absolute path %q", ErrInvalidArchivePath, entryName)
	}

	return cleaned, false, nil
}

func joinSafeTarget(absDest, relSlashPath, rawName string) (string, error) {
	if relSlashPath == "" || relSlashPath == "." || relSlashPath == ".." || strings.HasPrefix(relSlashPath, "../") {
		return "", fmt.Errorf("%w: invalid normalized path for %q", ErrInvalidArchivePath, rawName)
	}
	target := filepath.Join(absDest, filepath.FromSlash(relSlashPath))
	if !isWithinDir(absDest, target) {
		return "", fmt.Errorf("%w: path escapes destination %q", ErrInvalidArchivePath, rawName)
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

func (e *tarballExtractor) ensureParentWithin(parentDir string) (string, error) {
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

func (e *tarballExtractor) extractDir(target string) error {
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

func (e *tarballExtractor) extractRegularFile(target string, r io.Reader, mode os.FileMode) error {
	realParent, err := e.ensureParentWithin(filepath.Dir(target))
	if err != nil {
		return err
	}
	realTarget := filepath.Join(realParent, filepath.Base(target))
	if !isWithinDir(e.realDest, realTarget) || realTarget == e.realDest {
		return fmt.Errorf("%w: path escapes destination %q", ErrInvalidArchivePath, target)
	}

	if err := removeIfSymlink(realTarget); err != nil {
		return err
	}
	delete(e.symlinks, realTarget)

	out, err := os.OpenFile(realTarget, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return fmt.Errorf("create file %s: %w", realTarget, err)
	}

	_, copyErr := io.Copy(out, r)
	closeErr := out.Close()
	if copyErr != nil {
		return fmt.Errorf("write file %s: %w", realTarget, copyErr)
	}
	if closeErr != nil {
		return fmt.Errorf("close file %s: %w", realTarget, closeErr)
	}
	if err := os.Chmod(realTarget, mode); err != nil {
		return fmt.Errorf("chmod file %s: %w", realTarget, err)
	}
	return nil
}

func (e *tarballExtractor) extractSymlink(target, linkname string) error {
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
	realTarget := filepath.Join(realParent, filepath.Base(target))
	if !isWithinDir(e.realDest, realTarget) || realTarget == e.realDest {
		return fmt.Errorf("%w: symlink escapes destination %q", ErrInvalidArchivePath, target)
	}

	if _, err := resolveWithinDest(e.realDest, realParent, linkname, 0); err != nil {
		return fmt.Errorf("symlink target %q: %w", linkname, err)
	}

	if err := removeIfExists(realTarget); err != nil {
		return err
	}
	delete(e.symlinks, realTarget)

	relLink := filepath.FromSlash(strings.ReplaceAll(linkname, "\\", "/"))
	if err := os.Symlink(relLink, realTarget); err != nil {
		return fmt.Errorf("create symlink %s -> %s: %w", realTarget, relLink, err)
	}

	e.symlinks[realTarget] = recordedSymlink{
		realParent: realParent,
		linkname:   linkname,
	}

	// Re-validate all recorded symlinks so reverse-order chains or loops are caught.
	for _, rec := range e.symlinks {
		if _, err := resolveWithinDest(e.realDest, rec.realParent, rec.linkname, 0); err != nil {
			_ = os.Remove(realTarget)
			delete(e.symlinks, realTarget)
			return fmt.Errorf("symlink chain %q: %w", rec.linkname, err)
		}
	}

	return nil
}

func (e *tarballExtractor) extractHardlink(target, linkname string) error {
	relLink, skip, err := stripFirstComponent(linkname, false)
	if err != nil {
		return fmt.Errorf("invalid hardlink target %q: %w", linkname, err)
	}
	if skip || relLink == "" {
		return fmt.Errorf("%w: hardlink target cannot be destination root %q", ErrInvalidArchivePath, linkname)
	}

	linkTarget, err := joinSafeTarget(e.absDest, relLink, linkname)
	if err != nil {
		return fmt.Errorf("invalid hardlink target %q: %w", linkname, err)
	}
	if linkTarget == e.absDest {
		return fmt.Errorf("%w: hardlink target cannot be destination root %q", ErrInvalidArchivePath, linkname)
	}

	resolvedLink, err := resolveWithinDest(e.realDest, e.realDest, relLink, 0)
	if err != nil {
		return fmt.Errorf("hardlink target %q: %w", linkname, err)
	}
	if !isWithinDir(e.realDest, resolvedLink) || resolvedLink == e.realDest {
		return fmt.Errorf("%w: hardlink target escapes destination %q", ErrInvalidArchivePath, linkname)
	}

	realParent, err := e.ensureParentWithin(filepath.Dir(target))
	if err != nil {
		return err
	}
	realTarget := filepath.Join(realParent, filepath.Base(target))
	if !isWithinDir(e.realDest, realTarget) || realTarget == e.realDest {
		return fmt.Errorf("%w: hardlink escapes destination %q", ErrInvalidArchivePath, target)
	}

	if err := removeIfExists(realTarget); err != nil {
		return err
	}
	delete(e.symlinks, realTarget)

	if err := os.Link(resolvedLink, realTarget); err != nil {
		return fmt.Errorf("create hardlink %s -> %s: %w", realTarget, resolvedLink, err)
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

// Store manages the unpacked package cache store with atomic staging and rename.
type Store struct {
	StoreDir string
	TmpDir   string
}

// New creates a new Store backed by storeDir and staging directory tmpDir.
func New(storeDir, tmpDir string) *Store {
	return &Store{
		StoreDir: storeDir,
		TmpDir:   tmpDir,
	}
}

// PackageDir returns the storage directory path for name@version.
func (s *Store) PackageDir(name, version string) string {
	if s == nil {
		return ""
	}
	return filepath.Join(s.StoreDir, fmt.Sprintf("%s@%s", config.EncodePackageName(name), version))
}

// Has reports whether the unpacked package directory for name@version already exists.
func (s *Store) Has(name, version string) bool {
	if s == nil || strings.TrimSpace(s.StoreDir) == "" || strings.TrimSpace(name) == "" || strings.TrimSpace(version) == "" {
		return false
	}
	info, err := os.Stat(s.PackageDir(name, version))
	return err == nil && info.IsDir()
}

// PutTarball verifies integrity (when non-empty), extracts tarballPath into an
// isolated staging directory under TmpDir, and atomically moves it into StoreDir.
func (s *Store) PutTarball(name, version, tarballPath, integrity string) (string, error) {
	if s == nil {
		return "", errors.New("store is nil")
	}
	if strings.TrimSpace(s.StoreDir) == "" {
		return "", errors.New("store directory is empty")
	}
	if strings.TrimSpace(s.TmpDir) == "" {
		return "", errors.New("store tmp directory is empty")
	}
	if strings.TrimSpace(name) == "" {
		return "", errors.New("package name is empty")
	}
	if strings.TrimSpace(version) == "" {
		return "", errors.New("package version is empty")
	}
	if strings.ContainsAny(name, "\\\x00") || strings.ContainsAny(version, "/\\\x00") {
		return "", fmt.Errorf("%w: invalid package identifier %s@%s", ErrInvalidArchivePath, name, version)
	}

	finalDir := s.PackageDir(name, version)
	cleanStore := filepath.Clean(s.StoreDir)
	cleanFinal := filepath.Clean(finalDir)
	if !isWithinDir(cleanStore, cleanFinal) || cleanFinal == cleanStore || filepath.Dir(cleanFinal) != cleanStore {
		return "", fmt.Errorf("%w: package path escapes store directory for %s@%s", ErrInvalidArchivePath, name, version)
	}

	if s.Has(name, version) {
		return finalDir, nil
	}

	if strings.TrimSpace(tarballPath) == "" {
		return "", errors.New("tarball path is empty")
	}

	if strings.TrimSpace(integrity) != "" {
		if err := VerifyIntegrity(tarballPath, integrity); err != nil {
			return "", err
		}
	}

	if err := os.MkdirAll(s.StoreDir, 0o755); err != nil {
		return "", fmt.Errorf("create store directory %s: %w", s.StoreDir, err)
	}
	if err := os.MkdirAll(s.TmpDir, 0o755); err != nil {
		return "", fmt.Errorf("create store tmp directory %s: %w", s.TmpDir, err)
	}

	stageDir, err := os.MkdirTemp(s.TmpDir, "pkg-extract-*")
	if err != nil {
		return "", fmt.Errorf("create staging directory in %s: %w", s.TmpDir, err)
	}
	defer os.RemoveAll(stageDir)

	extractDir := filepath.Join(stageDir, "pkg")
	if err := ExtractTarballStripFirst(tarballPath, extractDir); err != nil {
		return "", err
	}

	if err := os.Rename(extractDir, finalDir); err != nil {
		if s.Has(name, version) {
			return finalDir, nil
		}
		return "", fmt.Errorf("commit package %s@%s to store: %w", name, version, err)
	}

	return finalDir, nil
}
