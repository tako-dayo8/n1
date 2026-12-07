package toolchain_test

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/tako-dayo8/n1/internal/config"
	"github.com/tako-dayo8/n1/internal/toolchain"
)

type mgrMockRelease struct {
	Version string   `json:"version"`
	Date    string   `json:"date"`
	LTS     any      `json:"lts"`
	Files   []string `json:"files,omitempty"`
}

type mgrMockMirror struct {
	t        *testing.T
	platform toolchain.Platform
	server   *httptest.Server

	mu         sync.RWMutex
	releases   []mgrMockRelease
	etag       string
	archives   map[string][]byte
	shasums    map[string]string
	corruptSHA map[string]bool

	indexHits   atomic.Int64
	shasumHits  atomic.Int64
	archiveHits atomic.Int64
	totalHits   atomic.Int64
}

func newMgrMockMirror(t *testing.T, platform toolchain.Platform, initial []mgrMockRelease) *mgrMockMirror {
	t.Helper()

	m := &mgrMockMirror{
		t:          t,
		platform:   platform,
		etag:       `"v1"`,
		archives:   make(map[string][]byte),
		shasums:    make(map[string]string),
		corruptSHA: make(map[string]bool),
	}

	for _, rel := range initial {
		m.addReleaseLocked(rel)
	}

	m.server = httptest.NewServer(http.HandlerFunc(m.handleHTTP))
	t.Cleanup(m.server.Close)
	return m
}

func (m *mgrMockMirror) URL() string {
	return m.server.URL
}

func (m *mgrMockMirror) resetHits() {
	m.indexHits.Store(0)
	m.shasumHits.Store(0)
	m.archiveHits.Store(0)
	m.totalHits.Store(0)
}

func (m *mgrMockMirror) addRelease(rel mgrMockRelease, newETag string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.addReleaseLocked(rel)
	if newETag != "" {
		m.etag = newETag
	}
}

func (m *mgrMockMirror) setCorruptSHA(version string, corrupt bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	clean := strings.TrimPrefix(strings.TrimSpace(version), "v")
	m.corruptSHA[clean] = corrupt
}

func (m *mgrMockMirror) addReleaseLocked(rel mgrMockRelease) {
	m.t.Helper()
	clean := strings.TrimPrefix(strings.TrimSpace(rel.Version), "v")
	if !strings.HasPrefix(rel.Version, "v") {
		rel.Version = "v" + clean
	}

	m.releases = append(m.releases, rel)
	archiveBytes := mgrBuildNodeArchive(m.t, m.platform, clean)
	archiveName, err := m.platform.ArchiveFilename(clean)
	if err != nil {
		m.t.Fatalf("ArchiveFilename(%q): %v", clean, err)
	}
	sum := sha256.Sum256(archiveBytes)
	m.archives[clean] = archiveBytes
	m.shasums[clean] = fmt.Sprintf("%s  %s\n", hex.EncodeToString(sum[:]), archiveName)
}

func (m *mgrMockMirror) handleHTTP(w http.ResponseWriter, r *http.Request) {
	m.totalHits.Add(1)

	if r.URL.Path == "/index.json" {
		m.indexHits.Add(1)
		m.mu.RLock()
		etag := m.etag
		releases := make([]mgrMockRelease, len(m.releases))
		copy(releases, m.releases)
		m.mu.RUnlock()

		if etag != "" && r.Header.Get("If-None-Match") == etag {
			w.Header().Set("ETag", etag)
			w.WriteHeader(http.StatusNotModified)
			return
		}

		body, err := json.Marshal(releases)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if etag != "" {
			w.Header().Set("ETag", etag)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
		return
	}

	// Expected paths: /v<ver>/SHASUMS256.txt or /v<ver>/<archiveFilename>
	trimmed := strings.TrimPrefix(r.URL.Path, "/")
	parts := strings.SplitN(trimmed, "/", 2)
	if len(parts) != 2 || !strings.HasPrefix(parts[0], "v") {
		http.NotFound(w, r)
		return
	}
	ver := strings.TrimPrefix(parts[0], "v")
	file := parts[1]

	m.mu.RLock()
	defer m.mu.RUnlock()

	if file == "SHASUMS256.txt" {
		m.shasumHits.Add(1)
		shasumText, ok := m.shasums[ver]
		if !ok {
			http.NotFound(w, r)
			return
		}
		if m.corruptSHA[ver] {
			archiveName, _ := m.platform.ArchiveFilename(ver)
			shasumText = strings.Repeat("0", 64) + "  " + archiveName + "\n"
		}
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write([]byte(shasumText))
		return
	}

	archiveName, err := m.platform.ArchiveFilename(ver)
	if err != nil || file != archiveName {
		http.NotFound(w, r)
		return
	}
	archiveBytes, ok := m.archives[ver]
	if !ok {
		http.NotFound(w, r)
		return
	}
	m.archiveHits.Add(1)
	w.Header().Set("Content-Type", "application/octet-stream")
	_, _ = w.Write(archiveBytes)
}

func mgrBuildNodeArchive(t *testing.T, platform toolchain.Platform, version string) []byte {
	t.Helper()

	distDir, err := platform.DistDirName(version)
	if err != nil {
		t.Fatalf("DistDirName(%q): %v", version, err)
	}
	ext, err := platform.ArchiveExt()
	if err != nil {
		t.Fatalf("ArchiveExt(): %v", err)
	}

	nodeEntry := filepath.ToSlash(filepath.Join(distDir, platform.NodeBinaryRelPath()))
	fakeNodeBody := []byte(fmt.Sprintf("#!/bin/sh\necho v%s\n", version))
	if platform.GOOS == "windows" {
		fakeNodeBody = []byte(fmt.Sprintf("@echo v%s\r\n", version))
	}

	var buf bytes.Buffer
	switch ext {
	case ".tar.gz":
		gzw := gzip.NewWriter(&buf)
		tw := tar.NewWriter(gzw)

		dirHdr := &tar.Header{
			Name:     distDir + "/",
			Mode:     0o755,
			Typeflag: tar.TypeDir,
		}
		if err := tw.WriteHeader(dirHdr); err != nil {
			t.Fatalf("write tar root dir: %v", err)
		}

		if binRel := platform.BinDirRelPath(); binRel != "" {
			binHdr := &tar.Header{
				Name:     distDir + "/" + filepath.ToSlash(binRel) + "/",
				Mode:     0o755,
				Typeflag: tar.TypeDir,
			}
			if err := tw.WriteHeader(binHdr); err != nil {
				t.Fatalf("write tar bin dir: %v", err)
			}
		}

		nodeHdr := &tar.Header{
			Name:     nodeEntry,
			Mode:     0o755,
			Size:     int64(len(fakeNodeBody)),
			Typeflag: tar.TypeReg,
		}
		if err := tw.WriteHeader(nodeHdr); err != nil {
			t.Fatalf("write tar node header: %v", err)
		}
		if _, err := tw.Write(fakeNodeBody); err != nil {
			t.Fatalf("write tar node body: %v", err)
		}
		if err := tw.Close(); err != nil {
			t.Fatalf("close tar writer: %v", err)
		}
		if err := gzw.Close(); err != nil {
			t.Fatalf("close gzip writer: %v", err)
		}

	case ".zip":
		zw := zip.NewWriter(&buf)
		fw, err := zw.Create(nodeEntry)
		if err != nil {
			t.Fatalf("create zip entry %q: %v", nodeEntry, err)
		}
		if _, err := fw.Write(fakeNodeBody); err != nil {
			t.Fatalf("write zip entry %q: %v", nodeEntry, err)
		}
		if err := zw.Close(); err != nil {
			t.Fatalf("close zip writer: %v", err)
		}

	default:
		t.Fatalf("unsupported test archive extension %q", ext)
	}

	return buf.Bytes()
}

func mgrNewIsolatedConfig(t *testing.T, mirrorURL string) *config.Config {
	t.Helper()
	n1Home := filepath.Join(t.TempDir(), "n1-home")
	isoHome := t.TempDir()

	t.Setenv(config.EnvHome, n1Home)
	t.Setenv(config.EnvNodeMirror, mirrorURL)
	t.Setenv("HOME", isoHome)
	t.Setenv("SHELL", "/bin/bash")

	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("config.Load(): %v", err)
	}
	return cfg
}

func mgrUnreachableMirrorURL(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	url := srv.URL
	srv.Close()
	return url
}

func mgrSeedInstalledToolchain(t *testing.T, cfg *config.Config, platform toolchain.Platform, version string) string {
	t.Helper()
	distName, err := platform.DistDirName(version)
	if err != nil {
		t.Fatalf("DistDirName(%q): %v", version, err)
	}
	dir := filepath.Join(cfg.ToolchainsDir(), distName)
	nodeBin := filepath.Join(dir, platform.NodeBinaryRelPath())
	if err := os.MkdirAll(filepath.Dir(nodeBin), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(nodeBin), err)
	}
	if err := os.WriteFile(nodeBin, []byte("#!/bin/sh\necho v"+version+"\n"), 0o755); err != nil {
		t.Fatalf("write fake node binary %s: %v", nodeBin, err)
	}
	return dir
}

func mgrDefaultReleases() []mgrMockRelease {
	return []mgrMockRelease{
		{Version: "v23.1.0", Date: "2024-11-01", LTS: false},
		{Version: "v22.11.0", Date: "2024-10-29", LTS: "Jod"},
		{Version: "v22.10.0", Date: "2024-10-16", LTS: false},
		{Version: "v20.18.0", Date: "2024-10-03", LTS: "Iron"},
		{Version: "v18.20.4", Date: "2024-07-08", LTS: "Hydrogen"},
	}
}

func TestManager_ListInstalled(t *testing.T) {
	t.Run("missing toolchains directory returns empty slice without error", func(t *testing.T) {
		cfg := mgrNewIsolatedConfig(t, mgrUnreachableMirrorURL(t))
		mgr := toolchain.NewManager(cfg)

		got, err := mgr.ListInstalled()
		if err != nil {
			t.Fatalf("ListInstalled() error = %v, want nil", err)
		}
		if len(got) != 0 {
			t.Errorf("ListInstalled() = %+v, want empty slice", got)
		}
	})

	t.Run("empty toolchains directory returns empty slice without error", func(t *testing.T) {
		cfg := mgrNewIsolatedConfig(t, mgrUnreachableMirrorURL(t))
		if err := os.MkdirAll(cfg.ToolchainsDir(), 0o755); err != nil {
			t.Fatalf("mkdir toolchains: %v", err)
		}
		mgr := toolchain.NewManager(cfg)

		got, err := mgr.ListInstalled()
		if err != nil {
			t.Fatalf("ListInstalled() error = %v, want nil", err)
		}
		if len(got) != 0 {
			t.Errorf("ListInstalled() = %+v, want empty slice", got)
		}
	})

	t.Run("sorts multiple versions SemVer descending and ignores incomplete or other-platform entries", func(t *testing.T) {
		platform := toolchain.CurrentPlatform()
		cfg := mgrNewIsolatedConfig(t, mgrUnreachableMirrorURL(t))
		if err := os.MkdirAll(cfg.ToolchainsDir(), 0o755); err != nil {
			t.Fatalf("mkdir toolchains: %v", err)
		}

		// Seed valid versions out of order (including 22.11.0 vs 22.2.0 to verify SemVer, not lexical sort).
		validVersions := []string{"18.20.4", "22.2.0", "20.18.0", "22.11.0"}
		expectedDirs := make(map[string]string, len(validVersions))
		for _, v := range validVersions {
			expectedDirs[v] = mgrSeedInstalledToolchain(t, cfg, platform, v)
		}

		// Incomplete dir: exists with matching platform name, but missing node binary.
		incompleteName, err := platform.DistDirName("21.5.0")
		if err != nil {
			t.Fatalf("DistDirName(21.5.0): %v", err)
		}
		if err := os.MkdirAll(filepath.Join(cfg.ToolchainsDir(), incompleteName), 0o755); err != nil {
			t.Fatalf("mkdir incomplete dir: %v", err)
		}

		// Incomplete dir: node binary path is a directory instead of a file.
		dirAsBinName, err := platform.DistDirName("21.6.0")
		if err != nil {
			t.Fatalf("DistDirName(21.6.0): %v", err)
		}
		if err := os.MkdirAll(filepath.Join(cfg.ToolchainsDir(), dirAsBinName, platform.NodeBinaryRelPath()), 0o755); err != nil {
			t.Fatalf("mkdir node-bin-as-dir: %v", err)
		}

		// Other platform dir with valid binary for that platform.
		otherPlatform := toolchain.Platform{GOOS: "windows", GOARCH: "amd64"}
		if platform == otherPlatform {
			otherPlatform = toolchain.Platform{GOOS: "linux", GOARCH: "amd64"}
		}
		mgrSeedInstalledToolchain(t, cfg, otherPlatform, "23.1.0")

		// Another foreign platform dir.
		otherPlatform2 := toolchain.Platform{GOOS: "darwin", GOARCH: "arm64"}
		if platform == otherPlatform2 {
			otherPlatform2 = toolchain.Platform{GOOS: "linux", GOARCH: "arm64"}
		}
		mgrSeedInstalledToolchain(t, cfg, otherPlatform2, "23.2.0")

		// Stray non-matching files and directories.
		if err := os.WriteFile(filepath.Join(cfg.ToolchainsDir(), "README.txt"), []byte("ignore"), 0o644); err != nil {
			t.Fatalf("write stray file: %v", err)
		}
		if err := os.MkdirAll(filepath.Join(cfg.ToolchainsDir(), "node-v"), 0o755); err != nil {
			t.Fatalf("mkdir stray dir: %v", err)
		}

		mgr := toolchain.NewManager(cfg)
		got, err := mgr.ListInstalled()
		if err != nil {
			t.Fatalf("ListInstalled() error = %v", err)
		}

		wantOrder := []string{"22.11.0", "22.2.0", "20.18.0", "18.20.4"}
		if len(got) != len(wantOrder) {
			t.Fatalf("ListInstalled() len = %d (%+v), want %d (%v)", len(got), got, len(wantOrder), wantOrder)
		}

		for i, wantVer := range wantOrder {
			if got[i].Version != wantVer {
				t.Errorf("got[%d].Version = %q, want %q", i, got[i].Version, wantVer)
			}
			wantDir := expectedDirs[wantVer]
			if got[i].Dir != wantDir {
				t.Errorf("got[%d].Dir = %q, want %q", i, got[i].Dir, wantDir)
			}
			wantBin := filepath.Join(wantDir, platform.NodeBinaryRelPath())
			if got[i].NodeBin != wantBin {
				t.Errorf("got[%d].NodeBin = %q, want %q", i, got[i].NodeBin, wantBin)
			}
			wantBinDir := wantDir
			if rel := platform.BinDirRelPath(); rel != "" {
				wantBinDir = filepath.Join(wantDir, rel)
			}
			if got[i].BinDir != wantBinDir {
				t.Errorf("got[%d].BinDir = %q, want %q", i, got[i].BinDir, wantBinDir)
			}
		}
	})
}

func TestManager_EnsureVersion(t *testing.T) {
	t.Run("installs from mock mirror on first call and cleans up staging tmp", func(t *testing.T) {
		platform := toolchain.CurrentPlatform()
		mirror := newMgrMockMirror(t, platform, mgrDefaultReleases())
		cfg := mgrNewIsolatedConfig(t, mirror.URL())
		mgr := toolchain.NewManager(cfg)

		installed, err := mgr.EnsureVersion(context.Background(), "22")
		if err != nil {
			t.Fatalf("EnsureVersion(22) error = %v", err)
		}
		if installed.Version != "22.11.0" {
			t.Errorf("installed.Version = %q, want %q", installed.Version, "22.11.0")
		}

		info, err := os.Stat(installed.NodeBin)
		if err != nil {
			t.Fatalf("stat installed NodeBin %q: %v", installed.NodeBin, err)
		}
		if info.IsDir() {
			t.Fatalf("expected NodeBin %q to be a regular file, got directory", installed.NodeBin)
		}
		if runtime.GOOS != "windows" && info.Mode()&0o111 == 0 {
			t.Errorf("expected NodeBin %q to be executable, mode = %v", installed.NodeBin, info.Mode())
		}

		if mirror.indexHits.Load() != 1 {
			t.Errorf("indexHits = %d, want 1", mirror.indexHits.Load())
		}
		if mirror.shasumHits.Load() != 1 {
			t.Errorf("shasumHits = %d, want 1", mirror.shasumHits.Load())
		}
		if mirror.archiveHits.Load() != 1 {
			t.Errorf("archiveHits = %d, want 1", mirror.archiveHits.Load())
		}

		tmpEntries, err := os.ReadDir(cfg.TmpDir())
		if err != nil {
			t.Fatalf("ReadDir(TmpDir): %v", err)
		}
		if len(tmpEntries) != 0 {
			t.Errorf("expected TmpDir to be clean after install, found %d entries", len(tmpEntries))
		}
	})

	t.Run("exact version already installed takes offline fast path with zero HTTP calls", func(t *testing.T) {
		platform := toolchain.CurrentPlatform()
		mirror := newMgrMockMirror(t, platform, mgrDefaultReleases())
		cfg := mgrNewIsolatedConfig(t, mirror.URL())
		mgr := toolchain.NewManager(cfg)

		first, err := mgr.EnsureVersion(context.Background(), "22.11.0")
		if err != nil {
			t.Fatalf("initial EnsureVersion(22.11.0) error = %v", err)
		}

		// Verify 0 HTTP calls against counting mirror.
		mirror.resetHits()
		second, err := mgr.EnsureVersion(context.Background(), "22.11.0")
		if err != nil {
			t.Fatalf("second EnsureVersion(22.11.0) error = %v", err)
		}
		if mirror.totalHits.Load() != 0 {
			t.Errorf("expected 0 HTTP calls on cached exact version, got %d", mirror.totalHits.Load())
		}
		if second.Version != first.Version || second.NodeBin != first.NodeBin {
			t.Errorf("second = %+v, want %+v", second, first)
		}

		// Point manager to an unreachable mirror and test both "22.11.0" and "v22.11.0".
		cfg.NodeMirror = mgrUnreachableMirrorURL(t)
		for _, spec := range []string{"22.11.0", "v22.11.0"} {
			got, err := mgr.EnsureVersion(context.Background(), spec)
			if err != nil {
				t.Fatalf("offline EnsureVersion(%q) error = %v", spec, err)
			}
			if got.Version != "22.11.0" {
				t.Errorf("offline EnsureVersion(%q).Version = %q, want 22.11.0", spec, got.Version)
			}
			if got.NodeBin != first.NodeBin {
				t.Errorf("offline EnsureVersion(%q).NodeBin = %q, want %q", spec, got.NodeBin, first.NodeBin)
			}
		}
	})

	t.Run("retries with forceRefresh when cached index is stale and missing newly added version", func(t *testing.T) {
		platform := toolchain.CurrentPlatform()
		initialReleases := []mgrMockRelease{
			{Version: "v20.18.0", Date: "2024-10-03", LTS: "Iron"},
			{Version: "v22.10.0", Date: "2024-10-16", LTS: false},
		}
		mirror := newMgrMockMirror(t, platform, initialReleases)
		cfg := mgrNewIsolatedConfig(t, mirror.URL())
		mgr := toolchain.NewManager(cfg)

		// Populate fresh index cache via first EnsureVersion.
		if _, err := mgr.EnsureVersion(context.Background(), "20"); err != nil {
			t.Fatalf("EnsureVersion(20) error = %v", err)
		}
		if mirror.indexHits.Load() != 1 {
			t.Fatalf("expected 1 index fetch to populate cache, got %d", mirror.indexHits.Load())
		}

		// Publish a brand new release on the mirror while local cache TTL is still fresh.
		mirror.addRelease(mgrMockRelease{
			Version: "v22.11.0",
			Date:    "2024-10-29",
			LTS:     "Jod",
		}, `"v2"`)

		// Requesting the newly published exact version misses the fresh cache,
		// triggering forceRefresh and installing 22.11.0.
		got, err := mgr.EnsureVersion(context.Background(), "22.11.0")
		if err != nil {
			t.Fatalf("EnsureVersion(22.11.0) after stale cache error = %v", err)
		}
		if got.Version != "22.11.0" {
			t.Errorf("got.Version = %q, want %q", got.Version, "22.11.0")
		}
		if mirror.indexHits.Load() != 2 {
			t.Errorf("expected forceRefresh to trigger second index fetch (indexHits=2), got %d", mirror.indexHits.Load())
		}
		if _, err := os.Stat(got.NodeBin); err != nil {
			t.Errorf("expected installed NodeBin %q to exist: %v", got.NodeBin, err)
		}
	})

	t.Run("returns errors for empty spec, unknown version, and checksum mismatch", func(t *testing.T) {
		platform := toolchain.CurrentPlatform()
		mirror := newMgrMockMirror(t, platform, mgrDefaultReleases())
		cfg := mgrNewIsolatedConfig(t, mirror.URL())
		mgr := toolchain.NewManager(cfg)

		if _, err := mgr.EnsureVersion(context.Background(), "   "); err == nil {
			t.Error("expected error for blank spec, got nil")
		}
		if mirror.totalHits.Load() != 0 {
			t.Errorf("expected 0 HTTP hits for blank spec, got %d", mirror.totalHits.Load())
		}

		if _, err := mgr.EnsureVersion(context.Background(), "99.99.99"); !errors.Is(err, toolchain.ErrVersionNotFound) {
			t.Errorf("expected ErrVersionNotFound for unknown version, got %v", err)
		}

		mirror.setCorruptSHA("20.18.0", true)
		if _, err := mgr.EnsureVersion(context.Background(), "20.18.0"); !errors.Is(err, toolchain.ErrChecksumMismatch) {
			t.Errorf("expected ErrChecksumMismatch for corrupted SHASUMS256, got %v", err)
		}

		// Ensure no broken toolchain directory was left behind on checksum failure.
		if _, found, err := mgr.InstalledPath("20.18.0"); err != nil || found {
			t.Errorf("InstalledPath(20.18.0) after failed install = (found=%v, err=%v), want (false, nil)", found, err)
		}
	})
}

func TestManager_Use(t *testing.T) {
	t.Run("local mode installs toolchain and writes .node-version without leading v", func(t *testing.T) {
		platform := toolchain.CurrentPlatform()
		mirror := newMgrMockMirror(t, platform, mgrDefaultReleases())
		cfg := mgrNewIsolatedConfig(t, mirror.URL())
		mgr := toolchain.NewManager(cfg)
		workDir := t.TempDir()

		installed, writtenPath, err := mgr.Use(context.Background(), "22", workDir, false)
		if err != nil {
			t.Fatalf("Use(22, local) error = %v", err)
		}
		if installed.Version != "22.11.0" {
			t.Errorf("installed.Version = %q, want %q", installed.Version, "22.11.0")
		}

		wantPath := filepath.Join(workDir, ".node-version")
		if writtenPath != wantPath {
			t.Errorf("writtenPath = %q, want %q", writtenPath, wantPath)
		}

		data, err := os.ReadFile(wantPath)
		if err != nil {
			t.Fatalf("read %s: %v", wantPath, err)
		}
		if string(data) != "22.11.0\n" {
			t.Errorf(".node-version content = %q, want %q (no leading v)", string(data), "22.11.0\n")
		}

		// Default version file must not be created in local mode.
		if _, err := os.Stat(cfg.DefaultVersionFile()); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("expected default-version not to exist in local mode, stat err = %v", err)
		}

		// Switching local version with leading "v" still writes clean version without leading "v".
		installed2, writtenPath2, err := mgr.Use(context.Background(), "v20.18.0", workDir, false)
		if err != nil {
			t.Fatalf("Use(v20.18.0, local) error = %v", err)
		}
		if installed2.Version != "20.18.0" {
			t.Errorf("installed2.Version = %q, want %q", installed2.Version, "20.18.0")
		}
		if writtenPath2 != wantPath {
			t.Errorf("writtenPath2 = %q, want %q", writtenPath2, wantPath)
		}
		data2, err := os.ReadFile(wantPath)
		if err != nil {
			t.Fatalf("read updated %s: %v", wantPath, err)
		}
		if string(data2) != "20.18.0\n" {
			t.Errorf("updated .node-version content = %q, want %q", string(data2), "20.18.0\n")
		}
	})

	t.Run("global mode installs toolchain and writes default-version without creating .node-version", func(t *testing.T) {
		platform := toolchain.CurrentPlatform()
		mirror := newMgrMockMirror(t, platform, mgrDefaultReleases())
		cfg := mgrNewIsolatedConfig(t, mirror.URL())
		mgr := toolchain.NewManager(cfg)
		workDir := t.TempDir()

		installed, writtenPath, err := mgr.Use(context.Background(), "lts", workDir, true)
		if err != nil {
			t.Fatalf("Use(lts, global) error = %v", err)
		}
		if installed.Version != "22.11.0" {
			t.Errorf("installed.Version = %q, want %q", installed.Version, "22.11.0")
		}

		wantPath := cfg.DefaultVersionFile()
		if writtenPath != wantPath {
			t.Errorf("writtenPath = %q, want %q", writtenPath, wantPath)
		}

		data, err := os.ReadFile(wantPath)
		if err != nil {
			t.Fatalf("read %s: %v", wantPath, err)
		}
		if string(data) != "22.11.0\n" {
			t.Errorf("default-version content = %q, want %q", string(data), "22.11.0\n")
		}

		// Local .node-version must not be created in global mode.
		if _, err := os.Stat(filepath.Join(workDir, ".node-version")); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("expected .node-version not to exist in global mode, stat err = %v", err)
		}
	})
}

func TestManager_ResolveActive(t *testing.T) {
	t.Run("follows strict priority order across project files, parent dirs, default-version, and latest LTS", func(t *testing.T) {
		platform := toolchain.CurrentPlatform()
		mirror := newMgrMockMirror(t, platform, mgrDefaultReleases())
		cfg := mgrNewIsolatedConfig(t, mirror.URL())
		mgr := toolchain.NewManager(cfg)

		// Pre-install 20.18.0 so we can observe Installed=true vs Installed=false.
		mgrSeedInstalledToolchain(t, cfg, platform, "20.18.0")

		root := t.TempDir()
		child := filepath.Join(root, "packages", "web")
		if err := os.MkdirAll(child, 0o755); err != nil {
			t.Fatalf("mkdir child: %v", err)
		}

		// 1. Nothing configured -> latest LTS fallback (22.11.0, not installed).
		res, err := mgr.ResolveActive(context.Background(), child)
		if err != nil {
			t.Fatalf("ResolveActive(fallback) error = %v", err)
		}
		if res.Version != "22.11.0" || res.Source != toolchain.SourceLatestLTS || res.Installed {
			t.Errorf("fallback resolution = %+v, want version=22.11.0 source=%q installed=false", res, toolchain.SourceLatestLTS)
		}

		// 2. Global default-version beats latest LTS.
		if err := toolchain.WriteVersionFile(cfg.DefaultVersionFile(), "20.18.0"); err != nil {
			t.Fatalf("write default-version: %v", err)
		}
		res, err = mgr.ResolveActive(context.Background(), child)
		if err != nil {
			t.Fatalf("ResolveActive(default) error = %v", err)
		}
		if res.Version != "20.18.0" || res.Source != toolchain.SourceGlobalDefault || !res.Installed {
			t.Errorf("default resolution = %+v, want version=20.18.0 source=%q installed=true", res, toolchain.SourceGlobalDefault)
		}

		// 3. package.json engines.node beats default-version and prefers LTS in range (>=20 <24 -> 22.11.0 LTS over 23.1.0).
		pkgJSON := `{"name":"demo","engines":{"node":">=20 <24"}}`
		if err := os.WriteFile(filepath.Join(root, "package.json"), []byte(pkgJSON), 0o644); err != nil {
			t.Fatalf("write package.json: %v", err)
		}
		res, err = mgr.ResolveActive(context.Background(), child)
		if err != nil {
			t.Fatalf("ResolveActive(engines.node) error = %v", err)
		}
		if res.Version != "22.11.0" || res.Source != toolchain.SourceEnginesNode {
			t.Errorf("engines.node resolution = %+v, want version=22.11.0 source=%q", res, toolchain.SourceEnginesNode)
		}

		// 4. .nvmrc in same directory beats package.json engines.node.
		if err := os.WriteFile(filepath.Join(root, ".nvmrc"), []byte("18\n"), 0o644); err != nil {
			t.Fatalf("write .nvmrc: %v", err)
		}
		res, err = mgr.ResolveActive(context.Background(), child)
		if err != nil {
			t.Fatalf("ResolveActive(.nvmrc) error = %v", err)
		}
		if res.Version != "18.20.4" || res.Source != toolchain.SourceNVMRC {
			t.Errorf(".nvmrc resolution = %+v, want version=18.20.4 source=%q", res, toolchain.SourceNVMRC)
		}

		// 5. .node-version in parent beats .nvmrc in parent.
		if err := os.WriteFile(filepath.Join(root, ".node-version"), []byte("v20.18.0\n"), 0o644); err != nil {
			t.Fatalf("write parent .node-version: %v", err)
		}
		res, err = mgr.ResolveActive(context.Background(), child)
		if err != nil {
			t.Fatalf("ResolveActive(parent .node-version) error = %v", err)
		}
		if res.Version != "20.18.0" || res.Source != toolchain.SourceNodeVersion || !res.Installed {
			t.Errorf("parent .node-version resolution = %+v, want version=20.18.0 source=%q installed=true", res, toolchain.SourceNodeVersion)
		}

		// 6. Closer child .nvmrc beats ancestor .node-version (directory-first lookup).
		if err := os.WriteFile(filepath.Join(child, ".nvmrc"), []byte("lts/jod\n"), 0o644); err != nil {
			t.Fatalf("write child .nvmrc: %v", err)
		}
		res, err = mgr.ResolveActive(context.Background(), child)
		if err != nil {
			t.Fatalf("ResolveActive(child .nvmrc) error = %v", err)
		}
		if res.Version != "22.11.0" || res.Source != toolchain.SourceNVMRC {
			t.Errorf("child .nvmrc resolution = %+v, want version=22.11.0 source=%q", res, toolchain.SourceNVMRC)
		}
	})

	t.Run("exact pinned version takes offline fast path with zero HTTP calls", func(t *testing.T) {
		platform := toolchain.CurrentPlatform()
		cfg := mgrNewIsolatedConfig(t, mgrUnreachableMirrorURL(t))
		mgr := toolchain.NewManager(cfg)
		workDir := t.TempDir()

		if err := os.WriteFile(filepath.Join(workDir, ".node-version"), []byte("v22.11.0\n"), 0o644); err != nil {
			t.Fatalf("write .node-version: %v", err)
		}

		// Exact version not yet installed: still resolves offline without hitting mirror.
		resUninstalled, err := mgr.ResolveActive(context.Background(), workDir)
		if err != nil {
			t.Fatalf("offline ResolveActive(uninstalled) error = %v", err)
		}
		if resUninstalled.Version != "22.11.0" || resUninstalled.Source != toolchain.SourceNodeVersion || resUninstalled.Installed {
			t.Errorf("resUninstalled = %+v, want version=22.11.0 source=.node-version installed=false", resUninstalled)
		}
		if resUninstalled.Dir != "" || resUninstalled.NodeBin != "" || resUninstalled.BinDir != "" {
			t.Errorf("expected empty paths when uninstalled, got %+v", resUninstalled)
		}

		// Exact version installed: resolves offline and populates Dir/NodeBin/BinDir.
		dir := mgrSeedInstalledToolchain(t, cfg, platform, "22.11.0")
		resInstalled, err := mgr.ResolveActive(context.Background(), workDir)
		if err != nil {
			t.Fatalf("offline ResolveActive(installed) error = %v", err)
		}
		if !resInstalled.Installed || resInstalled.Version != "22.11.0" || resInstalled.Dir != dir {
			t.Errorf("resInstalled = %+v, want installed=true version=22.11.0 dir=%q", resInstalled, dir)
		}
		if resInstalled.NodeBin != filepath.Join(dir, platform.NodeBinaryRelPath()) {
			t.Errorf("resInstalled.NodeBin = %q, want %q", resInstalled.NodeBin, filepath.Join(dir, platform.NodeBinaryRelPath()))
		}
	})
}

func TestManager_EnsureActive(t *testing.T) {
	t.Run("offline fast path for installed exact pinned version makes zero HTTP calls and writes no notice", func(t *testing.T) {
		platform := toolchain.CurrentPlatform()
		cfg := mgrNewIsolatedConfig(t, mgrUnreachableMirrorURL(t))
		mgr := toolchain.NewManager(cfg)
		workDir := t.TempDir()

		dir := mgrSeedInstalledToolchain(t, cfg, platform, "22.11.0")
		if err := os.WriteFile(filepath.Join(workDir, ".node-version"), []byte("22.11.0\n"), 0o644); err != nil {
			t.Fatalf("write .node-version: %v", err)
		}

		var notice bytes.Buffer
		res, err := mgr.EnsureActive(context.Background(), workDir, &notice)
		if err != nil {
			t.Fatalf("offline EnsureActive() error = %v", err)
		}
		if !res.Installed || res.Version != "22.11.0" || res.Dir != dir || res.Source != toolchain.SourceNodeVersion {
			t.Errorf("res = %+v, want installed=true version=22.11.0 dir=%q source=.node-version", res, dir)
		}
		if notice.Len() != 0 {
			t.Errorf("expected empty notice for pinned version, got %q", notice.String())
		}
	})

	t.Run("auto-installs missing pinned version without writing latest-LTS notice", func(t *testing.T) {
		platform := toolchain.CurrentPlatform()
		mirror := newMgrMockMirror(t, platform, mgrDefaultReleases())
		cfg := mgrNewIsolatedConfig(t, mirror.URL())
		mgr := toolchain.NewManager(cfg)
		workDir := t.TempDir()

		if err := os.WriteFile(filepath.Join(workDir, ".node-version"), []byte("20.18.0\n"), 0o644); err != nil {
			t.Fatalf("write .node-version: %v", err)
		}

		var notice bytes.Buffer
		res, err := mgr.EnsureActive(context.Background(), workDir, &notice)
		if err != nil {
			t.Fatalf("EnsureActive() error = %v", err)
		}
		if !res.Installed || res.Version != "20.18.0" || res.Source != toolchain.SourceNodeVersion {
			t.Errorf("res = %+v, want installed=true version=20.18.0 source=.node-version", res)
		}
		if _, err := os.Stat(res.NodeBin); err != nil {
			t.Errorf("expected installed NodeBin %q to exist: %v", res.NodeBin, err)
		}
		if notice.Len() != 0 {
			t.Errorf("expected empty notice for pinned version, got %q", notice.String())
		}
		// Exact version skips index.json and only downloads SHASUMS256 + archive.
		if mirror.indexHits.Load() != 0 {
			t.Errorf("expected 0 index hits for exact pinned version, got %d", mirror.indexHits.Load())
		}
	})

	t.Run("latest LTS fallback writes concise notice to noticeWriter and auto-installs", func(t *testing.T) {
		platform := toolchain.CurrentPlatform()
		mirror := newMgrMockMirror(t, platform, mgrDefaultReleases())
		cfg := mgrNewIsolatedConfig(t, mirror.URL())
		mgr := toolchain.NewManager(cfg)
		workDir := t.TempDir()

		var notice bytes.Buffer
		res, err := mgr.EnsureActive(context.Background(), workDir, &notice)
		if err != nil {
			t.Fatalf("EnsureActive(fallback) error = %v", err)
		}
		if !res.Installed {
			t.Fatalf("expected res.Installed=true after EnsureActive fallback")
		}
		if res.Version != "22.11.0" {
			t.Errorf("res.Version = %q, want %q (latest LTS)", res.Version, "22.11.0")
		}
		if res.Source != toolchain.SourceLatestLTS {
			t.Errorf("res.Source = %q, want %q", res.Source, toolchain.SourceLatestLTS)
		}
		if _, err := os.Stat(res.NodeBin); err != nil {
			t.Errorf("expected auto-installed NodeBin %q to exist: %v", res.NodeBin, err)
		}

		noticeText := notice.String()
		if strings.TrimSpace(noticeText) == "" {
			t.Fatal("expected concise notice on noticeWriter for latest LTS fallback, got empty string")
		}
		if !strings.Contains(noticeText, "v22.11.0") {
			t.Errorf("expected notice %q to mention resolved version v22.11.0", noticeText)
		}
		if !strings.Contains(strings.ToLower(noticeText), "lts") {
			t.Errorf("expected notice %q to mention LTS", noticeText)
		}
	})

	t.Run("latest LTS fallback succeeds with nil noticeWriter", func(t *testing.T) {
		platform := toolchain.CurrentPlatform()
		mirror := newMgrMockMirror(t, platform, mgrDefaultReleases())
		cfg := mgrNewIsolatedConfig(t, mirror.URL())
		mgr := toolchain.NewManager(cfg)
		workDir := t.TempDir()

		res, err := mgr.EnsureActive(context.Background(), workDir, nil)
		if err != nil {
			t.Fatalf("EnsureActive(fallback, nil writer) error = %v", err)
		}
		if !res.Installed || res.Version != "22.11.0" || res.Source != toolchain.SourceLatestLTS {
			t.Errorf("res = %+v, want installed=true version=22.11.0 source=latest LTS", res)
		}
	})
}
