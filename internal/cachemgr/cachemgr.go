package cachemgr

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/tako-dayo8/n1/internal/config"
)

// Target identifies a managed cache area under N1_HOME.
type Target string

const (
	// TargetMetadata is the npm abbreviated metadata cache directory (cache/metadata).
	TargetMetadata Target = "metadata"
	// TargetStore is the unpacked package store directory (cache/store).
	TargetStore Target = "store"
	// TargetX is the temporary isolated execution cache directory for n1x (cache/x).
	TargetX Target = "x"
	// TargetNodeIndex is the cached Node.js distribution index and its metadata sidecars.
	TargetNodeIndex Target = "node-index"
	// TargetTmp is the temporary staging directory (tmp).
	TargetTmp Target = "tmp"
)

// AllTargets lists all managed cache targets in canonical display order.
var AllTargets = []Target{
	TargetMetadata,
	TargetStore,
	TargetX,
	TargetNodeIndex,
	TargetTmp,
}

var canonicalTargets = [...]Target{
	TargetMetadata,
	TargetStore,
	TargetX,
	TargetNodeIndex,
	TargetTmp,
}

// AreaStatus reports the path, entry count, and total regular-file bytes for a cache target.
type AreaStatus struct {
	Target  Target `json:"target"`
	Path    string `json:"path"`
	Entries int    `json:"entries"`
	Bytes   int64  `json:"bytes"`
}

// StatusReport summarizes disk usage across all managed cache areas.
type StatusReport struct {
	CacheDir   string       `json:"cache_dir"`
	Areas      []AreaStatus `json:"areas"`
	TotalBytes int64        `json:"total_bytes"`
}

// CleanReport summarizes the entries and bytes cleaned (or scheduled for cleaning in dry-run mode).
type CleanReport struct {
	DryRun     bool         `json:"dry_run"`
	Areas      []AreaStatus `json:"areas"`
	FreedBytes int64        `json:"freed_bytes"`
}

// Manager inspects and cleans n1 cache areas while leaving protected areas
// (toolchains, global packages, bin shims, and default-version) untouched.
type Manager struct {
	Config *config.Config
}

// NewManager creates a Manager backed by cfg.
func NewManager(cfg *config.Config) *Manager {
	return &Manager{Config: cfg}
}

// ParseTargets validates and deduplicates raw target names.
// When args is empty, all managed targets are returned in canonical order.
func ParseTargets(args []string) ([]Target, error) {
	if len(args) == 0 {
		out := make([]Target, len(canonicalTargets))
		copy(out, canonicalTargets[:])
		return out, nil
	}

	seen := make(map[Target]bool, len(args))
	out := make([]Target, 0, len(args))
	for _, raw := range args {
		normalized := Target(strings.ToLower(strings.TrimSpace(raw)))
		if !isValidTarget(normalized) {
			return nil, unknownTargetError(raw)
		}
		if seen[normalized] {
			continue
		}
		seen[normalized] = true
		out = append(out, normalized)
	}
	return out, nil
}

// Dir returns the cleaned absolute path of the root cache directory.
func (m *Manager) Dir() (string, error) {
	if err := m.validateConfig(); err != nil {
		return "", err
	}
	return absCleanPath(m.Config.CacheDir())
}

// Status measures all five managed cache areas without modifying the filesystem.
// Non-existent directories and files are reported as 0 entries and 0 bytes.
func (m *Manager) Status() (*StatusReport, error) {
	cacheDir, err := m.Dir()
	if err != nil {
		return nil, err
	}

	areas := make([]AreaStatus, 0, len(canonicalTargets))
	var totalBytes int64
	for _, target := range canonicalTargets {
		area, err := m.measureTarget(target)
		if err != nil {
			return nil, err
		}
		areas = append(areas, area)
		totalBytes += area.Bytes
	}

	return &StatusReport{
		CacheDir:   cacheDir,
		Areas:      areas,
		TotalBytes: totalBytes,
	}, nil
}

// Clean removes contents of the selected cache targets (or all targets when targets is empty).
// When dryRun is true, no files or directories are modified and the report reflects what would be freed.
// For directory targets (metadata, store, x, tmp), Clean removes directory contents while preserving
// or recreating the empty directory with mode 0o755. For node-index, only the index cache files are removed.
func (m *Manager) Clean(targets []Target, dryRun bool) (*CleanReport, error) {
	if err := m.validateConfig(); err != nil {
		return nil, err
	}

	resolved, err := normalizeCleanTargets(targets)
	if err != nil {
		return nil, err
	}

	areas := make([]AreaStatus, 0, len(resolved))
	var freedBytes int64
	for _, target := range resolved {
		area, err := m.cleanTarget(target, dryRun)
		if err != nil {
			return nil, err
		}
		areas = append(areas, area)
		freedBytes += area.Bytes
	}

	return &CleanReport{
		DryRun:     dryRun,
		Areas:      areas,
		FreedBytes: freedBytes,
	}, nil
}

func (m *Manager) validateConfig() error {
	if m == nil || m.Config == nil {
		return errors.New("cache manager config is nil")
	}
	if strings.TrimSpace(m.Config.Home) == "" {
		return errors.New("config home directory is empty")
	}
	return nil
}

func (m *Manager) targetPath(target Target) (string, error) {
	switch target {
	case TargetMetadata:
		return absCleanPath(m.Config.MetadataCacheDir())
	case TargetStore:
		return absCleanPath(m.Config.StoreDir())
	case TargetX:
		return absCleanPath(m.Config.XCacheDir())
	case TargetNodeIndex:
		return absCleanPath(m.Config.NodeIndexCacheFile())
	case TargetTmp:
		return absCleanPath(m.Config.TmpDir())
	default:
		return "", unknownTargetError(string(target))
	}
}

func (m *Manager) nodeIndexFiles() (string, []string, error) {
	primary, err := m.targetPath(TargetNodeIndex)
	if err != nil {
		return "", nil, err
	}
	return primary, []string{
		primary,
		primary + ".meta",
		primary + ".etag",
	}, nil
}

func (m *Manager) measureTarget(target Target) (AreaStatus, error) {
	if target == TargetNodeIndex {
		return m.measureNodeIndex()
	}

	dir, err := m.targetPath(target)
	if err != nil {
		return AreaStatus{}, err
	}
	entries, size, err := measureDir(dir)
	if err != nil {
		return AreaStatus{}, fmt.Errorf("measure cache target %s: %w", target, err)
	}
	return AreaStatus{
		Target:  target,
		Path:    dir,
		Entries: entries,
		Bytes:   size,
	}, nil
}

func (m *Manager) measureNodeIndex() (AreaStatus, error) {
	primary, files, err := m.nodeIndexFiles()
	if err != nil {
		return AreaStatus{}, err
	}

	var (
		present    bool
		totalBytes int64
	)
	for _, p := range files {
		info, err := os.Lstat(p)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return AreaStatus{}, fmt.Errorf("stat node-index cache file %s: %w", p, err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			// Do not follow symlinks; count presence without external target size.
			present = true
			continue
		}
		if info.IsDir() {
			return AreaStatus{}, fmt.Errorf("node-index cache path %s is a directory", p)
		}
		present = true
		if info.Mode().IsRegular() {
			totalBytes += info.Size()
		}
	}

	entries := 0
	if present {
		entries = 1
	}
	return AreaStatus{
		Target:  TargetNodeIndex,
		Path:    primary,
		Entries: entries,
		Bytes:   totalBytes,
	}, nil
}

func (m *Manager) cleanTarget(target Target, dryRun bool) (AreaStatus, error) {
	if target == TargetNodeIndex {
		return m.cleanNodeIndex(dryRun)
	}

	dir, err := m.targetPath(target)
	if err != nil {
		return AreaStatus{}, err
	}

	info, err := os.Lstat(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			if !dryRun {
				if mkErr := os.MkdirAll(dir, 0o755); mkErr != nil {
					return AreaStatus{}, fmt.Errorf("create cache directory %s: %w", dir, mkErr)
				}
			}
			return AreaStatus{
				Target:  target,
				Path:    dir,
				Entries: 0,
				Bytes:   0,
			}, nil
		}
		return AreaStatus{}, fmt.Errorf("stat cache directory %s: %w", dir, err)
	}

	if info.Mode()&os.ModeSymlink != 0 {
		return AreaStatus{}, fmt.Errorf("cache target %s path %s is a symlink; refusing to follow", target, dir)
	}
	if !info.IsDir() {
		return AreaStatus{}, fmt.Errorf("cache target %s path %s is not a directory", target, dir)
	}

	entries, size, err := measureDir(dir)
	if err != nil {
		return AreaStatus{}, fmt.Errorf("measure cache target %s: %w", target, err)
	}
	status := AreaStatus{
		Target:  target,
		Path:    dir,
		Entries: entries,
		Bytes:   size,
	}
	if dryRun {
		return status, nil
	}

	dirEntries, err := os.ReadDir(dir)
	if err != nil {
		return AreaStatus{}, fmt.Errorf("read cache directory %s: %w", dir, err)
	}
	for _, entry := range dirEntries {
		childPath := filepath.Join(dir, entry.Name())
		if err := removePathSafe(childPath); err != nil {
			return AreaStatus{}, fmt.Errorf("remove %s: %w", childPath, err)
		}
	}

	if err := os.MkdirAll(dir, 0o755); err != nil {
		return AreaStatus{}, fmt.Errorf("ensure cache directory %s: %w", dir, err)
	}

	return status, nil
}

func (m *Manager) cleanNodeIndex(dryRun bool) (AreaStatus, error) {
	status, err := m.measureNodeIndex()
	if err != nil {
		return AreaStatus{}, err
	}
	if dryRun || status.Entries == 0 {
		return status, nil
	}

	_, files, err := m.nodeIndexFiles()
	if err != nil {
		return AreaStatus{}, err
	}
	for _, p := range files {
		info, err := os.Lstat(p)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return AreaStatus{}, fmt.Errorf("stat node-index cache file %s: %w", p, err)
		}
		if info.Mode()&os.ModeSymlink == 0 && info.IsDir() {
			return AreaStatus{}, fmt.Errorf("node-index cache path %s is a directory", p)
		}
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			return AreaStatus{}, fmt.Errorf("remove %s: %w", p, err)
		}
	}

	return status, nil
}

// measureDir returns the count of direct child entries and the cumulative size
// of all regular files beneath dir. Symlinks are never followed.
func measureDir(dir string) (int, int64, error) {
	info, err := os.Lstat(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, 0, nil
		}
		return 0, 0, fmt.Errorf("stat %s: %w", dir, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		// Do not follow a symlinked cache area directory.
		return 0, 0, nil
	}
	if !info.IsDir() {
		return 0, 0, fmt.Errorf("path %s is not a directory", dir)
	}

	topEntries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, 0, nil
		}
		return 0, 0, fmt.Errorf("read directory %s: %w", dir, err)
	}

	var totalBytes int64
	err = filepath.WalkDir(dir, func(_ string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			if errors.Is(walkErr, os.ErrNotExist) {
				return nil
			}
			return walkErr
		}
		// Never follow symlinks or count external target sizes.
		if d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		fi, err := d.Info()
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return err
		}
		if fi.Mode().IsRegular() {
			totalBytes += fi.Size()
		}
		return nil
	})
	if err != nil {
		return 0, 0, fmt.Errorf("walk %s: %w", dir, err)
	}

	return len(topEntries), totalBytes, nil
}

// removePathSafe deletes path without following symlinks. If an initial RemoveAll
// fails (for example due to read-only permissions inside a cached package tree),
// it adds owner write permissions to non-symlink entries and retries once.
func removePathSafe(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}

	err = os.RemoveAll(path)
	if err == nil {
		return nil
	}
	if !info.IsDir() {
		_ = os.Chmod(path, info.Mode()|0o200)
		if retryErr := os.Remove(path); retryErr == nil || errors.Is(retryErr, os.ErrNotExist) {
			return nil
		}
		return err
	}

	// Best-effort make non-symlink directories and files writable before retrying.
	_ = filepath.WalkDir(path, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		fi, infoErr := d.Info()
		if infoErr != nil {
			return nil
		}
		if fi.IsDir() {
			_ = os.Chmod(p, fi.Mode()|0o700)
		} else if fi.Mode().IsRegular() {
			_ = os.Chmod(p, fi.Mode()|0o200)
		}
		return nil
	})

	return os.RemoveAll(path)
}

func normalizeCleanTargets(targets []Target) ([]Target, error) {
	if len(targets) == 0 {
		out := make([]Target, len(canonicalTargets))
		copy(out, canonicalTargets[:])
		return out, nil
	}

	seen := make(map[Target]bool, len(targets))
	out := make([]Target, 0, len(targets))
	for _, t := range targets {
		if !isValidTarget(t) {
			return nil, unknownTargetError(string(t))
		}
		if seen[t] {
			continue
		}
		seen[t] = true
		out = append(out, t)
	}
	return out, nil
}

func isValidTarget(t Target) bool {
	switch t {
	case TargetMetadata, TargetStore, TargetX, TargetNodeIndex, TargetTmp:
		return true
	default:
		return false
	}
}

func unknownTargetError(raw string) error {
	names := make([]string, len(canonicalTargets))
	for i, t := range canonicalTargets {
		names[i] = string(t)
	}
	return fmt.Errorf("unknown cache target %q (valid targets: %s)", raw, strings.Join(names, ", "))
}

func absCleanPath(p string) (string, error) {
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", fmt.Errorf("resolve absolute path %s: %w", p, err)
	}
	return filepath.Clean(abs), nil
}
