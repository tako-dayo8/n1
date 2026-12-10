package toolchain

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/Masterminds/semver/v3"
)

var (
	// ErrVersionNotInstalled indicates that a requested Node.js version is not installed locally.
	ErrVersionNotInstalled = errors.New("Node.js version is not installed")
	// ErrAmbiguousVersion indicates that a partial version spec matches multiple installed Node.js versions.
	ErrAmbiguousVersion = errors.New("version matches multiple installed Node.js versions")
	// ErrVersionProtected indicates that a Node.js version is active or configured as global default
	// and cannot be uninstalled without Force enabled.
	ErrVersionProtected = errors.New("cannot uninstall active or global default Node.js version")
)

// UninstallOptions configures Manager.Uninstall behavior.
type UninstallOptions struct {
	WorkDir string
	Force   bool
}

// UninstallResult describes the Node.js toolchains removed by Manager.Uninstall
// and whether the global default version was removed.
type UninstallResult struct {
	Removed        []InstalledVersion
	RemovedDefault bool
	DefaultVersion string
}

// Uninstall removes one or more locally installed Node.js toolchains offline.
// All specifications are resolved, deduplicated, checked against active/global
// default protection (unless opts.Force is true), and path-validated before any
// directory is deleted from disk.
func (m *Manager) Uninstall(specs []string, opts UninstallOptions) (*UninstallResult, error) {
	if err := m.requireConfig(); err != nil {
		return nil, err
	}
	if len(specs) == 0 {
		return nil, errors.New("at least one Node.js version specification is required")
	}

	rawToolchainsDir := strings.TrimSpace(m.Config.ToolchainsDir())
	if rawToolchainsDir == "" {
		return nil, errors.New("toolchains directory is empty")
	}
	toolchainsDir := filepath.Clean(rawToolchainsDir)

	installed, err := m.ListInstalled()
	if err != nil {
		return nil, err
	}

	// Pre-validate and resolve all specs before deleting anything on disk.
	targets := make([]InstalledVersion, 0, len(specs))
	seen := make(map[string]struct{}, len(specs))
	for _, spec := range specs {
		match, resolveErr := resolveInstalledSpec(spec, installed)
		if resolveErr != nil {
			return nil, resolveErr
		}
		if _, dup := seen[match.Version]; dup {
			continue
		}
		seen[match.Version] = struct{}{}
		targets = append(targets, match)
	}

	// Load cached index offline if available; fall back to installed versions when
	// no cached index exists or when a stale cache cannot resolve a local spec.
	var cachedReleases []Release
	if cachePath := m.Config.NodeIndexCacheFile(); cachePath != "" {
		if cached, readErr := readCachedIndex(cachePath); readErr == nil {
			cachedReleases = cached
		}
	}
	installedReleases := releasesFromInstalled(installed)

	defaultVersion, err := m.resolveGlobalDefaultOffline(cachedReleases, installedReleases, installed)
	if err != nil {
		return nil, err
	}

	if !opts.Force {
		protectedReasons := make(map[string]string)
		if defaultVersion != "" {
			protectedReasons[defaultVersion] = "global default"
		}

		active := m.resolveActiveOfflineForUninstall(opts.WorkDir, cachedReleases, installedReleases)
		if active != nil && active.Source != SourceLatestLTS && active.Version != "" {
			reason := fmt.Sprintf("active via %s", active.Source)
			if active.Source == SourceGlobalDefault {
				reason = "global default"
			}
			if existing, exists := protectedReasons[active.Version]; exists && existing != reason {
				protectedReasons[active.Version] = reason + " and " + existing
			} else {
				protectedReasons[active.Version] = reason
			}
		}

		for _, target := range targets {
			if reason, protected := protectedReasons[target.Version]; protected {
				return nil, fmt.Errorf(
					"%w: Node.js v%s (%s); re-run with --force to remove anyway",
					ErrVersionProtected,
					target.Version,
					reason,
				)
			}
		}
	}

	// Verify every target path is strictly a direct child of ToolchainsDir() before deleting any.
	for _, target := range targets {
		if err := validateDirectChildDir(toolchainsDir, target.Dir); err != nil {
			return nil, err
		}
	}

	res := &UninstallResult{
		Removed: make([]InstalledVersion, 0, len(targets)),
	}
	for _, target := range targets {
		if err := os.RemoveAll(target.Dir); err != nil {
			return nil, fmt.Errorf("remove Node.js v%s directory %s: %w", target.Version, target.Dir, err)
		}
		res.Removed = append(res.Removed, target)
		if defaultVersion != "" && target.Version == defaultVersion {
			res.RemovedDefault = true
			res.DefaultVersion = defaultVersion
		}
	}

	return res, nil
}

func resolveInstalledSpec(spec string, installed []InstalledVersion) (InstalledVersion, error) {
	trimmed := strings.TrimSpace(spec)
	if trimmed == "" {
		return InstalledVersion{}, errors.New("version specification is empty")
	}

	if exact, ok := NormalizeExactVersion(trimmed); ok {
		for _, item := range installed {
			if item.Version == exact {
				return item, nil
			}
		}
		return InstalledVersion{}, fmt.Errorf("%w: %s", ErrVersionNotInstalled, trimmed)
	}

	if exactPre, ok := normalizeExactPrerelease(trimmed); ok {
		for _, item := range installed {
			if item.Version == exactPre {
				return item, nil
			}
		}
		return InstalledVersion{}, fmt.Errorf("%w: %s", ErrVersionNotInstalled, trimmed)
	}

	if major, minor, hasMinor, ok := parsePartialVersion(trimmed); ok {
		prefix := fmt.Sprintf("%d.", major)
		if hasMinor {
			prefix = fmt.Sprintf("%d.%d.", major, minor)
		}

		var matches []InstalledVersion
		for _, item := range installed {
			if strings.HasPrefix(item.Version, prefix) {
				matches = append(matches, item)
			}
		}

		switch len(matches) {
		case 0:
			return InstalledVersion{}, fmt.Errorf("%w: %s", ErrVersionNotInstalled, trimmed)
		case 1:
			return matches[0], nil
		default:
			candidates := make([]string, len(matches))
			for i, match := range matches {
				candidates[i] = "v" + match.Version
			}
			return InstalledVersion{}, fmt.Errorf(
				"%w: %q matches %s; specify an exact version (e.g. %s)",
				ErrAmbiguousVersion,
				trimmed,
				strings.Join(candidates, ", "),
				matches[0].Version,
			)
		}
	}

	return InstalledVersion{}, fmt.Errorf(
		"invalid Node.js version specification %q: expected an exact version (e.g. 22.11.0) or major/minor prefix (e.g. 22, 22.11)",
		trimmed,
	)
}

func normalizeExactPrerelease(spec string) (string, bool) {
	trimmed := strings.TrimSpace(spec)
	clean := strings.TrimPrefix(trimmed, "v")
	if clean == "" || strings.HasPrefix(clean, "v") || strings.ContainsAny(clean, " \t\r\n<>=~^*|,!+/\\") {
		return "", false
	}
	core, pre, hasDash := strings.Cut(clean, "-")
	if !hasDash || pre == "" {
		return "", false
	}
	if _, ok := NormalizeExactVersion(core); !ok {
		return "", false
	}
	v, err := semver.NewVersion(clean)
	if err != nil || v.Prerelease() == "" {
		return "", false
	}
	return clean, true
}

func releasesFromInstalled(installed []InstalledVersion) []Release {
	if len(installed) == 0 {
		return nil
	}
	releases := make([]Release, 0, len(installed))
	for _, item := range installed {
		releases = append(releases, Release{Version: "v" + item.Version})
	}
	return releases
}

func (m *Manager) resolveActiveOfflineForUninstall(workDir string, cachedReleases, installedReleases []Release) *ActiveResolution {
	if len(cachedReleases) > 0 {
		if active := m.resolveActiveOffline(workDir, cachedReleases); active != nil {
			return active
		}
	}
	if len(installedReleases) > 0 {
		return m.resolveActiveOffline(workDir, installedReleases)
	}
	return m.resolveActiveOffline(workDir, nil)
}

func (m *Manager) resolveGlobalDefaultOffline(cachedReleases, installedReleases []Release, installed []InstalledVersion) (string, error) {
	defaultFile := strings.TrimSpace(m.Config.DefaultVersionFile())
	if defaultFile == "" {
		return "", nil
	}

	spec, found, err := readFirstVersionLine(defaultFile)
	if err != nil {
		return "", fmt.Errorf("read global default version file %s: %w", defaultFile, err)
	}
	if !found {
		return "", nil
	}

	var ver string
	if exact, ok := NormalizeExactVersion(spec); ok {
		ver = exact
	} else if exactPre, ok := normalizeExactPrerelease(spec); ok {
		ver = exactPre
	} else if len(cachedReleases) > 0 {
		if rel, resolveErr := ResolveVersion(spec, cachedReleases); resolveErr == nil {
			ver = rel.CleanVersion()
		} else if len(installedReleases) > 0 {
			if rel, fallbackErr := ResolveVersion(spec, installedReleases); fallbackErr == nil {
				ver = rel.CleanVersion()
			}
		}
	} else if len(installedReleases) > 0 {
		if rel, resolveErr := ResolveVersion(spec, installedReleases); resolveErr == nil {
			ver = rel.CleanVersion()
		}
	}

	if ver == "" {
		return "", nil
	}
	for _, item := range installed {
		if item.Version == ver {
			return ver, nil
		}
	}
	return "", nil
}

func validateDirectChildDir(parentDir, targetDir string) error {
	if strings.TrimSpace(parentDir) == "" {
		return errors.New("toolchains directory is empty")
	}
	if strings.TrimSpace(targetDir) == "" {
		return errors.New("target toolchain directory is empty")
	}

	absParent, err := filepath.Abs(filepath.Clean(parentDir))
	if err != nil {
		return fmt.Errorf("resolve toolchains directory %q: %w", parentDir, err)
	}
	absTarget, err := filepath.Abs(filepath.Clean(targetDir))
	if err != nil {
		return fmt.Errorf("resolve target toolchain directory %q: %w", targetDir, err)
	}

	absParent = filepath.Clean(absParent)
	absTarget = filepath.Clean(absTarget)

	if absTarget == absParent {
		return fmt.Errorf("refusing to remove toolchains root directory %q", absTarget)
	}

	rel, err := filepath.Rel(absParent, absTarget)
	if err != nil {
		return fmt.Errorf("verify toolchain directory %q under %q: %w", absTarget, absParent, err)
	}
	if rel == "." || rel == ".." ||
		strings.HasPrefix(rel, ".."+string(filepath.Separator)) ||
		strings.ContainsRune(rel, filepath.Separator) ||
		strings.ContainsAny(rel, `/\`) {
		return fmt.Errorf("refusing to remove directory %q outside direct children of %q", absTarget, absParent)
	}
	if filepath.Dir(absTarget) != absParent {
		return fmt.Errorf("refusing to remove directory %q: parent is not %q", absTarget, absParent)
	}
	return nil
}
