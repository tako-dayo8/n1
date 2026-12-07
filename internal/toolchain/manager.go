package toolchain

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/tako-dayo8/n1/internal/config"
)

const defaultHTTPTimeout = 5 * time.Minute

// Manager orchestrates Node.js toolchain discovery, resolution, installation,
// and version pinning under an n1 configuration.
type Manager struct {
	Config   *config.Config
	Client   *http.Client
	Platform Platform
}

// InstalledVersion describes a Node.js toolchain installed on disk.
type InstalledVersion struct {
	Version string
	Dir     string
	NodeBin string
	BinDir  string
}

// ActiveResolution describes the active Node.js version resolved for a directory,
// along with its source and local installation state.
type ActiveResolution struct {
	Version    string
	Spec       string
	Source     VersionSource
	SourcePath string
	Installed  bool
	Dir        string
	NodeBin    string
	BinDir     string
}

// NewManager constructs a Manager with default HTTP client timeout and current platform.
func NewManager(cfg *config.Config) *Manager {
	return &Manager{
		Config:   cfg,
		Client:   &http.Client{Timeout: defaultHTTPTimeout},
		Platform: CurrentPlatform(),
	}
}

func (m *Manager) requireConfig() error {
	if m == nil || m.Config == nil {
		return errors.New("toolchain manager config is nil")
	}
	return nil
}

func (m *Manager) httpClient() *http.Client {
	if m != nil && m.Client != nil {
		return m.Client
	}
	return &http.Client{Timeout: defaultHTTPTimeout}
}

func (m *Manager) platform() Platform {
	if m != nil && m.Platform != (Platform{}) {
		return m.Platform
	}
	return CurrentPlatform()
}

func makeInstalledVersion(version, dir string, p Platform) *InstalledVersion {
	binDir := dir
	if rel := p.BinDirRelPath(); rel != "" {
		binDir = filepath.Join(dir, rel)
	}
	return &InstalledVersion{
		Version: version,
		Dir:     dir,
		NodeBin: filepath.Join(dir, p.NodeBinaryRelPath()),
		BinDir:  binDir,
	}
}

// InstalledPath reports whether the exact Node.js version is installed under
// Config.ToolchainsDir() with a valid non-directory node binary.
func (m *Manager) InstalledPath(version string) (*InstalledVersion, bool, error) {
	if err := m.requireConfig(); err != nil {
		return nil, false, err
	}

	ver, err := normalizeVersion(version)
	if err != nil {
		return nil, false, err
	}

	p := m.platform()
	distName, err := p.DistDirName(ver)
	if err != nil {
		return nil, false, err
	}

	dir := filepath.Join(m.Config.ToolchainsDir(), distName)
	dirInfo, err := os.Stat(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("stat toolchain directory %s: %w", dir, err)
	}
	if !dirInfo.IsDir() {
		return nil, false, nil
	}

	if relBinDir := p.BinDirRelPath(); relBinDir != "" {
		binDirPath := filepath.Join(dir, relBinDir)
		binDirInfo, err := os.Stat(binDirPath)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil, false, nil
			}
			return nil, false, fmt.Errorf("stat toolchain bin directory %s: %w", binDirPath, err)
		}
		if !binDirInfo.IsDir() {
			return nil, false, nil
		}
	}

	nodeBin := filepath.Join(dir, p.NodeBinaryRelPath())
	binInfo, err := os.Stat(nodeBin)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("stat node binary %s: %w", nodeBin, err)
	}
	if binInfo.IsDir() {
		return nil, false, nil
	}

	return makeInstalledVersion(ver, dir, p), true, nil
}

// ListInstalled scans Config.ToolchainsDir() for installed Node.js toolchains
// matching the manager's platform and returns them sorted newest first.
func (m *Manager) ListInstalled() ([]InstalledVersion, error) {
	if err := m.requireConfig(); err != nil {
		return nil, err
	}

	p := m.platform()
	osArch, err := p.DistOSArch()
	if err != nil {
		return nil, err
	}

	toolchainsDir := m.Config.ToolchainsDir()
	entries, err := os.ReadDir(toolchainsDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("read toolchains directory %s: %w", toolchainsDir, err)
	}

	const prefix = "node-v"
	suffix := "-" + osArch

	var installed []InstalledVersion
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasPrefix(name, prefix) || !strings.HasSuffix(name, suffix) || len(name) <= len(prefix)+len(suffix) {
			continue
		}
		ver := name[len(prefix) : len(name)-len(suffix)]
		if ver == "" {
			continue
		}

		dir := filepath.Join(toolchainsDir, name)
		dirInfo, err := os.Stat(dir)
		if err != nil || !dirInfo.IsDir() {
			continue
		}

		nodeBin := filepath.Join(dir, p.NodeBinaryRelPath())
		if !fileExistsNonDir(nodeBin) {
			continue
		}

		installed = append(installed, *makeInstalledVersion(ver, dir, p))
	}

	sort.Slice(installed, func(i, j int) bool {
		return CompareVersions(installed[i].Version, installed[j].Version) > 0
	})

	return installed, nil
}

func (m *Manager) resolveFromIndex(ctx context.Context, spec string) (*Release, error) {
	if ctx == nil {
		ctx = context.Background()
	}

	client := m.httpClient()
	mirror := m.Config.NodeMirror
	cachePath := m.Config.NodeIndexCacheFile()

	releases, err := FetchIndex(ctx, client, mirror, cachePath, false)
	if err != nil {
		return nil, err
	}

	rel, err := ResolveVersion(spec, releases)
	if err == nil {
		return rel, nil
	}
	if !errors.Is(err, ErrVersionNotFound) {
		return nil, err
	}

	releases, err = FetchIndex(ctx, client, mirror, cachePath, true)
	if err != nil {
		return nil, err
	}
	return ResolveVersion(spec, releases)
}

// EnsureVersion resolves spec and ensures the corresponding Node.js toolchain
// is installed, returning its installation metadata.
func (m *Manager) EnsureVersion(ctx context.Context, spec string) (*InstalledVersion, error) {
	if err := m.requireConfig(); err != nil {
		return nil, err
	}
	if ctx == nil {
		ctx = context.Background()
	}

	trimmed := strings.TrimSpace(spec)
	if trimmed == "" {
		return nil, errors.New("version specification is empty")
	}

	if err := m.Config.EnsureDirs(); err != nil {
		return nil, err
	}

	// Fast path: exact version already installed locally without network access.
	if ver, ok := NormalizeExactVersion(trimmed); ok {
		installed, found, err := m.InstalledPath(ver)
		if err != nil {
			return nil, err
		}
		if found {
			return installed, nil
		}
	}

	rel, err := m.resolveFromIndex(ctx, trimmed)
	if err != nil {
		return nil, err
	}
	ver := rel.CleanVersion()

	if installed, found, err := m.InstalledPath(ver); err != nil {
		return nil, err
	} else if found {
		return installed, nil
	}

	p := m.platform()
	dir, err := DownloadAndInstall(
		ctx,
		m.httpClient(),
		m.Config.NodeMirror,
		ver,
		p,
		m.Config.ToolchainsDir(),
		m.Config.TmpDir(),
	)
	if err != nil {
		return nil, err
	}

	return makeInstalledVersion(ver, dir, p), nil
}

// Use ensures spec is installed and writes the resolved exact version to either
// the global default version file (when global is true) or <workDir>/.node-version.
func (m *Manager) Use(ctx context.Context, spec, workDir string, global bool) (*InstalledVersion, string, error) {
	if err := m.requireConfig(); err != nil {
		return nil, "", err
	}
	if ctx == nil {
		ctx = context.Background()
	}

	installed, err := m.EnsureVersion(ctx, spec)
	if err != nil {
		return nil, "", err
	}

	if global {
		targetPath := m.Config.DefaultVersionFile()
		if err := WriteVersionFile(targetPath, installed.Version); err != nil {
			return nil, "", err
		}
		return installed, targetPath, nil
	}

	absDir, err := normalizeStartDir(workDir)
	if err != nil {
		return nil, "", err
	}
	targetPath := filepath.Join(absDir, string(SourceNodeVersion))
	if err := WriteVersionFile(targetPath, installed.Version); err != nil {
		return nil, "", err
	}
	return installed, targetPath, nil
}

// ResolveActive detects and resolves the active Node.js version for startDir
// and reports whether that version is currently installed.
func (m *Manager) ResolveActive(ctx context.Context, startDir string) (*ActiveResolution, error) {
	if err := m.requireConfig(); err != nil {
		return nil, err
	}
	if ctx == nil {
		ctx = context.Background()
	}

	detected, err := DetectVersionSpec(startDir, m.Config.DefaultVersionFile())
	if err != nil {
		return nil, err
	}

	var ver string
	if exact, ok := NormalizeExactVersion(detected.Spec); ok {
		ver = exact
	} else {
		rel, err := m.resolveFromIndex(ctx, detected.Spec)
		if err != nil {
			return nil, err
		}
		ver = rel.CleanVersion()
	}

	installed, found, err := m.InstalledPath(ver)
	if err != nil {
		return nil, err
	}

	res := &ActiveResolution{
		Version:    ver,
		Spec:       detected.Spec,
		Source:     detected.Source,
		SourcePath: detected.SourcePath,
		Installed:  found,
	}
	if found {
		res.Dir = installed.Dir
		res.NodeBin = installed.NodeBin
		res.BinDir = installed.BinDir
	}
	return res, nil
}

// EnsureActive resolves the active Node.js version for startDir, emits a notice
// when falling back to latest LTS, and downloads/installs the toolchain if missing.
func (m *Manager) EnsureActive(ctx context.Context, startDir string, noticeWriter io.Writer) (*ActiveResolution, error) {
	if err := m.requireConfig(); err != nil {
		return nil, err
	}
	if ctx == nil {
		ctx = context.Background()
	}

	res, err := m.ResolveActive(ctx, startDir)
	if err != nil {
		return nil, err
	}

	if res.Source == SourceLatestLTS && noticeWriter != nil {
		_, _ = fmt.Fprintf(noticeWriter, "n1: no Node.js version configured; using latest LTS v%s\n", res.Version)
	}

	if !res.Installed {
		if err := m.Config.EnsureDirs(); err != nil {
			return nil, err
		}
		p := m.platform()
		dir, err := DownloadAndInstall(
			ctx,
			m.httpClient(),
			m.Config.NodeMirror,
			res.Version,
			p,
			m.Config.ToolchainsDir(),
			m.Config.TmpDir(),
		)
		if err != nil {
			return nil, err
		}
		inst := makeInstalledVersion(res.Version, dir, p)
		res.Installed = true
		res.Dir = inst.Dir
		res.NodeBin = inst.NodeBin
		res.BinDir = inst.BinDir
	}

	return res, nil
}
