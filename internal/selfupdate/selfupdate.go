package selfupdate

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"github.com/tako-dayo8/n1/internal/config"
	"github.com/tako-dayo8/n1/internal/shim"
)

const (
	defaultHTTPTimeout = 5 * time.Minute
	maxSHASUMSBytes    = 4 << 20 // 4 MiB
	maxRedirects       = 10
)

var (
	// ErrInvalidVersion indicates that a target n1 version string does not match
	// the allowed SemVer format.
	ErrInvalidVersion = errors.New("invalid n1 version")
	// ErrChecksumMismatch indicates that the downloaded archive's SHA-256 digest
	// does not match SHA256SUMS.txt.
	ErrChecksumMismatch = errors.New("SHA-256 checksum mismatch")
	// ErrChecksumNotFound indicates that SHA256SUMS.txt does not contain an entry
	// for the target archive.
	ErrChecksumNotFound = errors.New("checksum entry not found")
	// ErrUnsupportedPlatform indicates that the target GOOS/GOARCH combination is
	// not supported by n1 releases.
	ErrUnsupportedPlatform = errors.New("unsupported platform")
)

var validVersionRegexp = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$`)

// Platform represents a target OS/architecture pair for n1 releases.
type Platform struct {
	GOOS   string
	GOARCH string
}

// Manager coordinates version resolution, download, verification, extraction,
// binary replacement, and shim resynchronization for n1 self-upgrades.
type Manager struct {
	Config         *config.Config
	Client         *http.Client
	Platform       Platform
	ProgressWriter io.Writer
}

// Options configures a single Upgrade operation.
type Options struct {
	CurrentVersion string
	TargetVersion  string
	ExecutablePath string
	CheckOnly      bool
	SyncShims      bool
}

// Result describes the outcome of an Upgrade operation.
type Result struct {
	CurrentVersion string
	TargetVersion  string
	AlreadyLatest  bool
	CheckOnly      bool
	Upgraded       bool
	ExecutablePath string
	ShimsSynced    bool
}

// NewManager creates a Manager configured with defaults for the current platform.
func NewManager(cfg *config.Config) *Manager {
	return &Manager{
		Config:   cfg,
		Client:   &http.Client{Timeout: defaultHTTPTimeout},
		Platform: CurrentPlatform(),
	}
}

// CurrentPlatform returns the Platform for the current runtime environment.
func CurrentPlatform() Platform {
	return Platform{
		GOOS:   runtime.GOOS,
		GOARCH: runtime.GOARCH,
	}
}

// Upgrade resolves the target n1 version, optionally downloads and verifies the
// release archive, atomically replaces the n1 binary, and resynchronizes shims.
func (m *Manager) Upgrade(ctx context.Context, opts Options) (*Result, error) {
	if m == nil || m.Config == nil {
		return nil, errors.New("selfupdate manager config must not be nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}

	platform := m.effectivePlatform()
	if err := platform.validate(); err != nil {
		return nil, err
	}

	client := m.httpClient()
	baseURL := strings.TrimRight(strings.TrimSpace(m.Config.ReleaseBaseURL), "/")
	if baseURL == "" {
		baseURL = config.DefaultReleaseBaseURL
	}

	rawTarget := strings.TrimSpace(opts.TargetVersion)
	if rawTarget == "" || strings.EqualFold(rawTarget, "latest") {
		m.logProgress("Resolving latest n1 release...")
		resolved, err := resolveLatestVersion(ctx, client, baseURL)
		if err != nil {
			return nil, err
		}
		rawTarget = resolved
	}

	targetVer, err := validateTargetVersion(rawTarget)
	if err != nil {
		return nil, err
	}

	currentVer := normalizeVersion(opts.CurrentVersion)
	result := &Result{
		CurrentVersion: currentVer,
		TargetVersion:  targetVer,
		CheckOnly:      opts.CheckOnly,
	}

	if currentVer != "" && currentVer == targetVer {
		result.AlreadyLatest = true
		return result, nil
	}
	if opts.CheckOnly {
		return result, nil
	}

	exePath, err := resolveExecutablePath(opts.ExecutablePath)
	if err != nil {
		return nil, err
	}

	if err := checkExecutableDirWritable(exePath, m.configuredBinDir()); err != nil {
		return nil, err
	}

	archiveName, err := platform.archiveName(targetVer)
	if err != nil {
		return nil, err
	}
	binaryName, err := platform.binaryName()
	if err != nil {
		return nil, err
	}

	tmpRoot := m.Config.TmpDir()
	if err := os.MkdirAll(tmpRoot, 0o755); err != nil {
		return nil, fmt.Errorf("create tmp directory %s: %w", tmpRoot, err)
	}
	stageDir, err := os.MkdirTemp(tmpRoot, "selfupdate-*")
	if err != nil {
		return nil, fmt.Errorf("create staging directory in %s: %w", tmpRoot, err)
	}
	defer func() { _ = os.RemoveAll(stageDir) }()

	tag := "v" + targetVer
	checksumsURL := fmt.Sprintf("%s/download/%s/SHA256SUMS.txt", baseURL, tag)
	archiveURL := fmt.Sprintf("%s/download/%s/%s", baseURL, tag, archiveName)

	m.logProgress("Downloading n1 %s (%s/%s)...", tag, platform.GOOS, platform.GOARCH)
	checksumsBody, err := fetchText(ctx, client, checksumsURL, maxSHASUMSBytes)
	if err != nil {
		return nil, fmt.Errorf("download SHA256SUMS.txt: %w", err)
	}

	sums := parseSHA256Sums(checksumsBody)
	expectedHash, ok := sums[archiveName]
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrChecksumNotFound, archiveName)
	}

	archivePath := filepath.Join(stageDir, archiveName)
	if err := downloadToFile(ctx, client, archiveURL, archivePath); err != nil {
		return nil, fmt.Errorf("download %s: %w", archiveName, err)
	}

	m.logProgress("Verifying SHA-256 checksum...")
	if err := verifyFileSHA256(archivePath, expectedHash); err != nil {
		return nil, fmt.Errorf("verify %s: %w", archiveName, err)
	}

	extractedBin := filepath.Join(stageDir, binaryName)
	if err := extractBinaryFromArchive(archivePath, extractedBin, binaryName, platform.archiveExt()); err != nil {
		return nil, fmt.Errorf("extract %s: %w", archiveName, err)
	}

	m.logProgress("Replacing binary at %s...", exePath)
	if err := replaceBinary(extractedBin, exePath); err != nil {
		if errors.Is(err, os.ErrPermission) {
			return nil, formatPermissionError(exePath, m.configuredBinDir(), err)
		}
		return nil, fmt.Errorf("replace binary %s: %w", exePath, err)
	}

	result.Upgraded = true
	result.ExecutablePath = exePath

	if opts.SyncShims && m.shouldSyncShims(exePath) {
		m.logProgress("Syncing shims in %s...", m.Config.BinDir())
		if _, err := shim.InstallShims(m.Config.BinDir(), exePath); err != nil {
			return nil, fmt.Errorf("sync shims in %s: %w", m.Config.BinDir(), err)
		}
		result.ShimsSynced = true
	}

	return result, nil
}

func (m *Manager) effectivePlatform() Platform {
	if m.Platform == (Platform{}) {
		return CurrentPlatform()
	}
	return m.Platform
}

func (m *Manager) httpClient() *http.Client {
	if m.Client != nil {
		return m.Client
	}
	return &http.Client{Timeout: defaultHTTPTimeout}
}

func (m *Manager) logProgress(format string, args ...any) {
	if m.ProgressWriter == nil {
		return
	}
	_, _ = fmt.Fprintf(m.ProgressWriter, format+"\n", args...)
}

func (p Platform) validate() error {
	switch p.GOOS {
	case "linux", "darwin", "windows":
		switch p.GOARCH {
		case "amd64", "arm64":
			return nil
		}
	}
	return fmt.Errorf("%w: %s/%s", ErrUnsupportedPlatform, p.GOOS, p.GOARCH)
}

func (p Platform) archiveExt() string {
	if p.GOOS == "windows" {
		return ".zip"
	}
	return ".tar.gz"
}

func (p Platform) archiveName(version string) (string, error) {
	if err := p.validate(); err != nil {
		return "", err
	}
	return fmt.Sprintf("n1_%s_%s_%s%s", version, p.GOOS, p.GOARCH, p.archiveExt()), nil
}

func (p Platform) binaryName() (string, error) {
	if err := p.validate(); err != nil {
		return "", err
	}
	if p.GOOS == "windows" {
		return "n1.exe", nil
	}
	return "n1", nil
}

func normalizeVersion(raw string) string {
	return strings.TrimPrefix(strings.TrimSpace(raw), "v")
}

func validateTargetVersion(raw string) (string, error) {
	v := normalizeVersion(raw)
	if !validVersionRegexp.MatchString(v) {
		return "", fmt.Errorf("%w: %q", ErrInvalidVersion, raw)
	}
	return v, nil
}

func resolveLatestVersion(ctx context.Context, client *http.Client, baseURL string) (string, error) {
	latestURL := baseURL + "/latest"

	var resolvedTag string
	clone := *client
	clone.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if tag, ok := extractTagFromURL(req.URL); ok {
			resolvedTag = tag
			return http.ErrUseLastResponse
		}
		if len(via) >= maxRedirects {
			return fmt.Errorf("stopped after %d redirects", maxRedirects)
		}
		return nil
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, latestURL, nil)
	if err != nil {
		return "", fmt.Errorf("create request for %s: %w", latestURL, err)
	}

	resp, err := clone.Do(req)
	if err != nil {
		return "", fmt.Errorf("resolve latest release from %s: %w", latestURL, err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resolvedTag != "" {
		return resolvedTag, nil
	}

	if resp.Request != nil && resp.Request.URL != nil {
		if tag, ok := extractTagFromURL(resp.Request.URL); ok {
			return tag, nil
		}
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 400 {
		return "", fmt.Errorf("resolve latest release from %s: unexpected HTTP status %s", latestURL, resp.Status)
	}

	finalURL := latestURL
	if resp.Request != nil && resp.Request.URL != nil {
		finalURL = resp.Request.URL.String()
	}
	return "", fmt.Errorf("resolve latest release from %s: redirect URL %s did not contain /tag/<version>", latestURL, finalURL)
}

func extractTagFromURL(u *url.URL) (string, bool) {
	if u == nil {
		return "", false
	}
	const marker = "/tag/"
	idx := strings.LastIndex(u.Path, marker)
	if idx < 0 {
		return "", false
	}
	tag := strings.TrimSuffix(u.Path[idx+len(marker):], "/")
	if tag == "" || strings.Contains(tag, "/") {
		return "", false
	}
	return tag, true
}

func fetchText(ctx context.Context, client *http.Client, targetURL string, maxBytes int64) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return "", fmt.Errorf("create request for %s: %w", targetURL, err)
	}

	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("GET %s: %w", targetURL, err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("GET %s: unexpected HTTP status %s", targetURL, resp.Status)
	}

	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return "", fmt.Errorf("read response body from %s: %w", targetURL, err)
	}
	if int64(len(data)) > maxBytes {
		return "", fmt.Errorf("response body from %s exceeds limit of %d bytes", targetURL, maxBytes)
	}
	return string(data), nil
}

func downloadToFile(ctx context.Context, client *http.Client, targetURL, destPath string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return fmt.Errorf("create request for %s: %w", targetURL, err)
	}

	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("GET %s: %w", targetURL, err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GET %s: unexpected HTTP status %s", targetURL, resp.Status)
	}

	f, err := os.Create(destPath)
	if err != nil {
		return fmt.Errorf("create file %s: %w", destPath, err)
	}

	_, copyErr := io.Copy(f, resp.Body)
	closeErr := f.Close()
	if copyErr != nil {
		return fmt.Errorf("write %s: %w", destPath, copyErr)
	}
	if closeErr != nil {
		return fmt.Errorf("close %s: %w", destPath, closeErr)
	}
	return nil
}

func resolveExecutablePath(explicitPath string) (string, error) {
	rawPath := strings.TrimSpace(explicitPath)
	if rawPath == "" {
		var err error
		rawPath, err = os.Executable()
		if err != nil {
			return "", fmt.Errorf("resolve current executable path: %w", err)
		}
	}

	absPath, err := filepath.Abs(rawPath)
	if err != nil {
		return "", fmt.Errorf("resolve executable absolute path %s: %w", rawPath, err)
	}
	absPath = filepath.Clean(absPath)

	resolved, err := filepath.EvalSymlinks(absPath)
	if err == nil {
		resolved = filepath.Clean(resolved)
		info, statErr := os.Stat(resolved)
		if statErr != nil {
			return "", fmt.Errorf("stat executable %s: %w", resolved, statErr)
		}
		if info.IsDir() {
			return "", fmt.Errorf("executable path %s is a directory", resolved)
		}
		return resolved, nil
	}

	if _, lstatErr := os.Lstat(absPath); !errors.Is(lstatErr, os.ErrNotExist) {
		return "", fmt.Errorf("resolve executable symlinks %s: %w", absPath, err)
	}

	parent := filepath.Dir(absPath)
	if resolvedParent, parentErr := filepath.EvalSymlinks(parent); parentErr == nil {
		return filepath.Join(filepath.Clean(resolvedParent), filepath.Base(absPath)), nil
	}
	return absPath, nil
}

func stageBinaryFile(srcPath, destDir, baseName string) (_ string, retErr error) {
	in, err := os.Open(srcPath)
	if err != nil {
		return "", fmt.Errorf("open extracted binary %s: %w", srcPath, err)
	}
	defer func() { _ = in.Close() }()

	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return "", fmt.Errorf("create target directory %s: %w", destDir, err)
	}

	out, err := os.CreateTemp(destDir, fmt.Sprintf(".%s.tmp-*", baseName))
	if err != nil {
		return "", fmt.Errorf("create temp binary in %s: %w", destDir, err)
	}
	stagedPath := out.Name()
	defer func() {
		if retErr != nil {
			_ = out.Close()
			_ = os.Remove(stagedPath)
		}
	}()

	if _, err := io.Copy(out, in); err != nil {
		return "", fmt.Errorf("copy new binary to %s: %w", stagedPath, err)
	}
	if err := out.Sync(); err != nil {
		return "", fmt.Errorf("sync temp binary %s: %w", stagedPath, err)
	}
	if err := out.Close(); err != nil {
		return "", fmt.Errorf("close temp binary %s: %w", stagedPath, err)
	}
	if err := os.Chmod(stagedPath, 0o755); err != nil {
		return "", fmt.Errorf("chmod temp binary %s: %w", stagedPath, err)
	}
	return stagedPath, nil
}

func (m *Manager) configuredBinDir() string {
	if m == nil || m.Config == nil || strings.TrimSpace(m.Config.Home) == "" {
		return ""
	}
	return m.Config.BinDir()
}

func checkExecutableDirWritable(exePath, binDir string) error {
	exeDir := filepath.Dir(exePath)
	info, err := os.Stat(exeDir)
	if err != nil {
		if errors.Is(err, os.ErrPermission) {
			return formatPermissionError(exePath, binDir, err)
		}
		return nil
	}
	if !info.IsDir() {
		return nil
	}

	probe, err := os.CreateTemp(exeDir, ".n1.permcheck-*")
	if err != nil {
		if errors.Is(err, os.ErrPermission) {
			return formatPermissionError(exePath, binDir, err)
		}
		return fmt.Errorf("check write permission in %s: %w", exeDir, err)
	}
	probePath := probe.Name()
	_ = probe.Close()
	_ = os.Remove(probePath)
	return nil
}

func formatPermissionError(exePath, binDir string, err error) error {
	return formatPermissionErrorForOS(runtime.GOOS, exePath, binDir, err)
}

func formatPermissionErrorForOS(goos, exePath, binDir string, err error) error {
	binDir = strings.TrimSpace(binDir)
	if binDir != "" && isPathInsideDir(binDir, exePath) {
		return fmt.Errorf(
			"permission denied updating %s: %w (check directory permissions on %s, or re-run with elevated privileges)",
			exePath, err, filepath.Dir(exePath),
		)
	}
	if goos == "windows" {
		if binDir != "" {
			return fmt.Errorf(
				"permission denied updating %s: %w (re-run from an Administrator terminal, or install n1 into %s)",
				exePath, err, binDir,
			)
		}
		return fmt.Errorf(
			"permission denied updating %s: %w (re-run from an Administrator terminal, or install n1 into a user-writable directory)",
			exePath, err,
		)
	}
	if binDir != "" {
		return fmt.Errorf(
			"permission denied updating %s: %w (re-run with elevated privileges, e.g. \"sudo n1 upgrade\", or install n1 into %s)",
			exePath, err, binDir,
		)
	}
	return fmt.Errorf(
		"permission denied updating %s: %w (re-run with elevated privileges, e.g. \"sudo n1 upgrade\", or install n1 into a user-writable directory)",
		exePath, err,
	)
}

func (m *Manager) shouldSyncShims(exePath string) bool {
	binDir := m.Config.BinDir()
	info, err := os.Stat(binDir)
	if err != nil || !info.IsDir() {
		return false
	}

	if isPathInsideDir(binDir, exePath) {
		return true
	}

	return hasExistingShims(binDir)
}

func isPathInsideDir(dir, target string) bool {
	realDir := canonicalPath(dir)
	realTarget := canonicalPath(target)
	if runtime.GOOS == "windows" {
		realDir = strings.ToLower(realDir)
		realTarget = strings.ToLower(realTarget)
	}
	rel, err := filepath.Rel(realDir, realTarget)
	if err != nil {
		return false
	}
	if rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	return true
}

func canonicalPath(p string) string {
	abs, err := filepath.Abs(p)
	if err == nil {
		p = abs
	}
	p = filepath.Clean(p)
	if resolved, err := filepath.EvalSymlinks(p); err == nil {
		return filepath.Clean(resolved)
	}
	return p
}

func hasExistingShims(binDir string) bool {
	for _, name := range shim.ShimNames {
		candidates := []string{name}
		if runtime.GOOS == "windows" {
			candidates = append(candidates, name+".exe")
		}
		for _, candidate := range candidates {
			if _, err := os.Lstat(filepath.Join(binDir, candidate)); err == nil {
				return true
			}
		}
	}
	return false
}
