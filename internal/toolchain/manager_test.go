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

	m.server = httptest.NewUnstartedServer(http.HandlerFunc(m.handleHTTP))
	m.server.Start()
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
		if _, err := os.Stat(cfg.DefaultVersionFile()); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("ResolveActive must remain read-only and not create %s (stat err = %v)", cfg.DefaultVersionFile(), err)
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

	t.Run("ResolveActive is read-only and does not write default-version on latest LTS fallback", func(t *testing.T) {
		platform := toolchain.CurrentPlatform()
		mirror := newMgrMockMirror(t, platform, mgrDefaultReleases())
		cfg := mgrNewIsolatedConfig(t, mirror.URL())
		mgr := toolchain.NewManager(cfg)
		workDir := t.TempDir()

		// Even when latest LTS is already installed, ResolveActive must stay side-effect-free.
		mgrSeedInstalledToolchain(t, cfg, platform, "22.11.0")

		res, err := mgr.ResolveActive(context.Background(), workDir)
		if err != nil {
			t.Fatalf("ResolveActive() error = %v", err)
		}
		if !res.Installed || res.Version != "22.11.0" || res.Source != toolchain.SourceLatestLTS {
			t.Errorf("res = %+v, want installed=true version=22.11.0 source=%q", res, toolchain.SourceLatestLTS)
		}
		if _, statErr := os.Stat(cfg.DefaultVersionFile()); !errors.Is(statErr, os.ErrNotExist) {
			t.Errorf("ResolveActive must not create default-version (stat err = %v)", statErr)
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

	t.Run("latest LTS fallback auto-installs, saves global default, and emits one-time notice", func(t *testing.T) {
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

		// Verify ~/.n1/default-version was persisted with the exact resolved version.
		defaultData, err := os.ReadFile(cfg.DefaultVersionFile())
		if err != nil {
			t.Fatalf("expected default-version file %q to be created: %v", cfg.DefaultVersionFile(), err)
		}
		if got := strings.TrimSpace(string(defaultData)); got != "22.11.0" {
			t.Errorf("default-version content = %q, want %q", got, "22.11.0")
		}

		wantNotice := "n1: no Node.js version configured; set global default to latest LTS v22.11.0 (change with \"n1 node use -g <version>\")\n"
		if notice.String() != wantNotice {
			t.Errorf("notice = %q, want %q", notice.String(), wantNotice)
		}
	})

	t.Run("second EnsureActive after LTS auto-default resolves silently offline via SourceGlobalDefault", func(t *testing.T) {
		platform := toolchain.CurrentPlatform()
		mirror := newMgrMockMirror(t, platform, mgrDefaultReleases())
		cfg := mgrNewIsolatedConfig(t, mirror.URL())
		mgr := toolchain.NewManager(cfg)
		workDir := t.TempDir()

		var firstNotice bytes.Buffer
		first, err := mgr.EnsureActive(context.Background(), workDir, &firstNotice)
		if err != nil {
			t.Fatalf("first EnsureActive() error = %v", err)
		}
		if first.Source != toolchain.SourceLatestLTS || first.Version != "22.11.0" {
			t.Fatalf("first res = %+v, want version=22.11.0 source=%q", first, toolchain.SourceLatestLTS)
		}
		if !strings.Contains(firstNotice.String(), "set global default to latest LTS v22.11.0") {
			t.Errorf("first notice = %q, expected global default notice", firstNotice.String())
		}

		// Point a new Manager at an unreachable mirror and delete the index cache
		// to prove the second call runs completely offline using default-version.
		offlineCfg := &config.Config{
			Home:       cfg.Home,
			NodeMirror: mgrUnreachableMirrorURL(t),
		}
		_ = os.Remove(cfg.NodeIndexCacheFile())
		offlineMgr := toolchain.NewManager(offlineCfg)

		var secondNotice bytes.Buffer
		second, err := offlineMgr.EnsureActive(context.Background(), workDir, &secondNotice)
		if err != nil {
			t.Fatalf("second EnsureActive() offline error = %v", err)
		}
		if !second.Installed || second.Version != "22.11.0" || second.Source != toolchain.SourceGlobalDefault {
			t.Errorf("second res = %+v, want installed=true version=22.11.0 source=%q", second, toolchain.SourceGlobalDefault)
		}
		if second.SourcePath != offlineCfg.DefaultVersionFile() {
			t.Errorf("second.SourcePath = %q, want %q", second.SourcePath, offlineCfg.DefaultVersionFile())
		}
		if secondNotice.Len() != 0 {
			t.Errorf("expected empty notice on second EnsureActive, got %q", secondNotice.String())
		}
	})

	t.Run("latest LTS fallback saves global default even when version is already installed", func(t *testing.T) {
		platform := toolchain.CurrentPlatform()
		mirror := newMgrMockMirror(t, platform, mgrDefaultReleases())
		cfg := mgrNewIsolatedConfig(t, mirror.URL())
		mgr := toolchain.NewManager(cfg)
		workDir := t.TempDir()

		// Pre-install latest LTS (e.g., via `n1 node install 22`) without setting default-version.
		mgrSeedInstalledToolchain(t, cfg, platform, "22.11.0")

		var firstNotice bytes.Buffer
		first, err := mgr.EnsureActive(context.Background(), workDir, &firstNotice)
		if err != nil {
			t.Fatalf("first EnsureActive() error = %v", err)
		}
		if !first.Installed || first.Version != "22.11.0" || first.Source != toolchain.SourceLatestLTS {
			t.Errorf("first res = %+v, want installed=true version=22.11.0 source=%q", first, toolchain.SourceLatestLTS)
		}
		if mirror.archiveHits.Load() != 0 {
			t.Errorf("expected 0 archive downloads for pre-installed LTS, got %d", mirror.archiveHits.Load())
		}
		defaultData, err := os.ReadFile(cfg.DefaultVersionFile())
		if err != nil {
			t.Fatalf("expected default-version to be written for pre-installed LTS: %v", err)
		}
		if got := strings.TrimSpace(string(defaultData)); got != "22.11.0" {
			t.Errorf("default-version content = %q, want %q", got, "22.11.0")
		}
		wantNotice := "n1: no Node.js version configured; set global default to latest LTS v22.11.0 (change with \"n1 node use -g <version>\")\n"
		if firstNotice.String() != wantNotice {
			t.Errorf("first notice = %q, want %q", firstNotice.String(), wantNotice)
		}

		var secondNotice bytes.Buffer
		second, err := mgr.EnsureActive(context.Background(), workDir, &secondNotice)
		if err != nil {
			t.Fatalf("second EnsureActive() error = %v", err)
		}
		if second.Source != toolchain.SourceGlobalDefault || second.Version != "22.11.0" {
			t.Errorf("second res = %+v, want version=22.11.0 source=%q", second, toolchain.SourceGlobalDefault)
		}
		if secondNotice.Len() != 0 {
			t.Errorf("expected silent second call, got %q", secondNotice.String())
		}
	})

	t.Run("failed download during latest LTS fallback does not create default-version", func(t *testing.T) {
		platform := toolchain.CurrentPlatform()
		mirror := newMgrMockMirror(t, platform, mgrDefaultReleases())
		mirror.setCorruptSHA("22.11.0", true)
		cfg := mgrNewIsolatedConfig(t, mirror.URL())
		mgr := toolchain.NewManager(cfg)
		workDir := t.TempDir()

		var notice bytes.Buffer
		_, err := mgr.EnsureActive(context.Background(), workDir, &notice)
		if err == nil {
			t.Fatal("expected EnsureActive to fail on checksum mismatch, got nil")
		}
		if _, statErr := os.Stat(cfg.DefaultVersionFile()); !errors.Is(statErr, os.ErrNotExist) {
			t.Errorf("default-version must not be created when download fails (stat err = %v)", statErr)
		}
		if notice.Len() != 0 {
			t.Errorf("expected no notice when download fails, got %q", notice.String())
		}
	})

	t.Run("unwritable default-version falls back gracefully without failing EnsureActive", func(t *testing.T) {
		platform := toolchain.CurrentPlatform()
		mirror := newMgrMockMirror(t, platform, mgrDefaultReleases())
		cfg := mgrNewIsolatedConfig(t, mirror.URL())
		mgr := toolchain.NewManager(cfg)
		workDir := t.TempDir()

		// Create default-version as a directory so WriteVersionFile fails cross-platform.
		if err := os.MkdirAll(cfg.DefaultVersionFile(), 0o755); err != nil {
			t.Fatalf("mkdir default-version dir: %v", err)
		}

		var notice bytes.Buffer
		res, err := mgr.EnsureActive(context.Background(), workDir, &notice)
		if err != nil {
			t.Fatalf("EnsureActive() should succeed when default-version cannot be written: %v", err)
		}
		if !res.Installed || res.Version != "22.11.0" || res.Source != toolchain.SourceLatestLTS {
			t.Errorf("res = %+v, want installed=true version=22.11.0 source=%q", res, toolchain.SourceLatestLTS)
		}
		wantFallback := "n1: no Node.js version configured; using latest LTS v22.11.0\n"
		if notice.String() != wantFallback {
			t.Errorf("notice = %q, want %q", notice.String(), wantFallback)
		}
	})

	t.Run("read-only N1_HOME with pre-installed LTS falls back gracefully", func(t *testing.T) {
		if runtime.GOOS == "windows" || os.Geteuid() == 0 {
			t.Skip("read-only directory permissions require non-root Unix")
		}

		platform := toolchain.CurrentPlatform()
		mirror := newMgrMockMirror(t, platform, mgrDefaultReleases())
		cfg := mgrNewIsolatedConfig(t, mirror.URL())
		mgr := toolchain.NewManager(cfg)
		workDir := t.TempDir()

		// Pre-install LTS and create writable cache dir, then make N1_HOME itself read-only
		// so creating default-version directly under N1_HOME fails with permission denied.
		mgrSeedInstalledToolchain(t, cfg, platform, "22.11.0")
		if err := os.MkdirAll(cfg.CacheDir(), 0o755); err != nil {
			t.Fatalf("mkdir cache dir: %v", err)
		}
		if err := os.Chmod(cfg.Home, 0o555); err != nil {
			t.Fatalf("chmod N1_HOME read-only: %v", err)
		}
		t.Cleanup(func() {
			_ = os.Chmod(cfg.Home, 0o755)
		})

		var notice bytes.Buffer
		res, err := mgr.EnsureActive(context.Background(), workDir, &notice)
		if err != nil {
			t.Fatalf("EnsureActive() should succeed on read-only N1_HOME: %v", err)
		}
		if !res.Installed || res.Version != "22.11.0" || res.Source != toolchain.SourceLatestLTS {
			t.Errorf("res = %+v, want installed=true version=22.11.0 source=%q", res, toolchain.SourceLatestLTS)
		}
		wantFallback := "n1: no Node.js version configured; using latest LTS v22.11.0\n"
		if notice.String() != wantFallback {
			t.Errorf("notice = %q, want %q", notice.String(), wantFallback)
		}
	})

	t.Run("latest LTS fallback succeeds with nil noticeWriter and still saves default-version", func(t *testing.T) {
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
		defaultData, err := os.ReadFile(cfg.DefaultVersionFile())
		if err != nil {
			t.Fatalf("expected default-version to be written with nil noticeWriter: %v", err)
		}
		if got := strings.TrimSpace(string(defaultData)); got != "22.11.0" {
			t.Errorf("default-version content = %q, want %q", got, "22.11.0")
		}
	})
}

func mgrListTestReleases() []mgrMockRelease {
	return []mgrMockRelease{
		{Version: "v23.1.0", Date: "2024-11-01", LTS: false},
		{Version: "v23.0.0", Date: "2024-10-16", LTS: false},
		{Version: "v22.11.0", Date: "2024-10-29", LTS: "Jod"},
		{Version: "v22.10.0", Date: "2024-10-16", LTS: false},
		{Version: "v20.18.0", Date: "2024-10-03", LTS: "Iron"},
		{Version: "v20.17.0", Date: "2024-08-22", LTS: "Iron"},
		{Version: "v18.20.4", Date: "2024-07-08", LTS: "Hydrogen"},
		{Version: "v18.20.3", Date: "2024-05-15", LTS: "Hydrogen"},
		{Version: "v16.20.2", Date: "2023-08-08", LTS: "Gallium"},
		{Version: "v14.21.3", Date: "2023-02-16", LTS: "Fermium"},
	}
}

func listItemVersions(items []toolchain.ListItem) []string {
	out := make([]string, len(items))
	for i, item := range items {
		out[i] = item.Version
	}
	return out
}

func assertStringSliceEqual(t *testing.T, label string, got, want []string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s = %v (len %d), want %v (len %d)", label, got, len(got), want, len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("%s[%d] = %q, want %q (full got=%v, want=%v)", label, i, got[i], want[i], got, want)
		}
	}
}

func TestManager_FetchReleases(t *testing.T) {
	t.Run("fetches index, uses fresh cache when forceRefresh is false, and refreshes when true", func(t *testing.T) {
		platform := toolchain.CurrentPlatform()
		initial := []mgrMockRelease{
			{Version: "v22.11.0", Date: "2024-10-29", LTS: "Jod"},
			{Version: "v20.18.0", Date: "2024-10-03", LTS: "Iron"},
		}
		mirror := newMgrMockMirror(t, platform, initial)
		cfg := mgrNewIsolatedConfig(t, mirror.URL())
		mgr := toolchain.NewManager(cfg)

		releases, err := mgr.FetchReleases(context.Background(), false)
		if err != nil {
			t.Fatalf("FetchReleases(false) error = %v", err)
		}
		if len(releases) != 2 {
			t.Fatalf("len(releases) = %d, want 2", len(releases))
		}
		if mirror.indexHits.Load() != 1 {
			t.Errorf("indexHits = %d, want 1", mirror.indexHits.Load())
		}

		// Second call with forceRefresh=false hits fresh cache with 0 additional HTTP requests.
		releases2, err := mgr.FetchReleases(context.Background(), false)
		if err != nil {
			t.Fatalf("second FetchReleases(false) error = %v", err)
		}
		if len(releases2) != 2 {
			t.Fatalf("len(releases2) = %d, want 2", len(releases2))
		}
		if mirror.indexHits.Load() != 1 {
			t.Errorf("expected cached fetch with indexHits=1, got %d", mirror.indexHits.Load())
		}

		// Publish new release and force refresh.
		mirror.addRelease(mgrMockRelease{
			Version: "v23.1.0",
			Date:    "2024-11-01",
			LTS:     false,
		}, `"v2"`)

		releases3, err := mgr.FetchReleases(context.Background(), true)
		if err != nil {
			t.Fatalf("FetchReleases(true) error = %v", err)
		}
		if len(releases3) != 3 {
			t.Fatalf("len(releases3) = %d, want 3", len(releases3))
		}
		if mirror.indexHits.Load() != 2 {
			t.Errorf("expected forceRefresh to hit mirror (indexHits=2), got %d", mirror.indexHits.Load())
		}
	})

	t.Run("returns error when mirror is unreachable and no cache exists", func(t *testing.T) {
		cfg := mgrNewIsolatedConfig(t, mgrUnreachableMirrorURL(t))
		mgr := toolchain.NewManager(cfg)

		if _, err := mgr.FetchReleases(context.Background(), false); err == nil {
			t.Fatal("expected error from unreachable mirror, got nil")
		}
	})

	t.Run("returns error when manager config is nil", func(t *testing.T) {
		var mgr toolchain.Manager
		if _, err := mgr.FetchReleases(context.Background(), false); err == nil {
			t.Fatal("expected error for nil config, got nil")
		}
	})
}

func TestManager_List(t *testing.T) {
	t.Run("default list sorts installed newest-first with active/LTS metadata and shows latest per major >= 18", func(t *testing.T) {
		platform := toolchain.CurrentPlatform()
		mirror := newMgrMockMirror(t, platform, mgrListTestReleases())
		cfg := mgrNewIsolatedConfig(t, mirror.URL())
		mgr := toolchain.NewManager(cfg)
		workDir := t.TempDir()

		// Install:
		// - 22.11.0 (latest patch of major 22, LTS Jod) -> major 22 must NOT leak 22.10.0 into Available
		// - 20.17.0 (older patch of major 20, LTS Iron) -> newer 20.18.0 MUST appear in Available
		// - 23.1.0 is NOT installed -> 23.1.0 MUST appear in Available
		// - 18.20.4 is NOT installed -> 18.20.4 MUST appear in Available
		// - 16.20.2 & 14.21.3 are < 18 -> MUST be excluded from default Available
		mgrSeedInstalledToolchain(t, cfg, platform, "20.17.0")
		mgrSeedInstalledToolchain(t, cfg, platform, "22.11.0")

		if err := os.WriteFile(filepath.Join(workDir, ".node-version"), []byte("22.11.0\n"), 0o644); err != nil {
			t.Fatalf("write .node-version: %v", err)
		}

		res, err := mgr.List(context.Background(), workDir, toolchain.ListOptions{})
		if err != nil {
			t.Fatalf("List() error = %v", err)
		}
		if res.Offline || res.OfflineErr != nil {
			t.Fatalf("expected online ListResult, got Offline=%v OfflineErr=%v", res.Offline, res.OfflineErr)
		}
		if res.Active == nil || res.Active.Version != "22.11.0" || res.Active.Source != toolchain.SourceNodeVersion || !res.Active.Installed {
			t.Fatalf("res.Active = %+v, want version=22.11.0 source=.node-version installed=true", res.Active)
		}

		assertStringSliceEqual(t, "Installed versions", listItemVersions(res.Installed), []string{"22.11.0", "20.17.0"})

		// Check metadata on Installed items.
		if !res.Installed[0].Installed || !res.Installed[0].Active || res.Installed[0].ActiveSource != toolchain.SourceNodeVersion || res.Installed[0].LTS != "Jod" {
			t.Errorf("Installed[0] = %+v, want Installed=true Active=true Source=.node-version LTS=Jod", res.Installed[0])
		}
		if !res.Installed[1].Installed || res.Installed[1].Active || res.Installed[1].ActiveSource != "" || res.Installed[1].LTS != "Iron" {
			t.Errorf("Installed[1] = %+v, want Installed=true Active=false Source=\"\" LTS=Iron", res.Installed[1])
		}

		// Available: 23.1.0, 20.18.0 (newer patch for installed 20.17.0), 18.20.4.
		// Excludes 22.11.0 (installed), 22.10.0 (older patch of installed latest major 22), 23.0.0, 20.17.0, 18.20.3, 16.20.2, 14.21.3.
		assertStringSliceEqual(t, "Available versions", listItemVersions(res.Available), []string{"23.1.0", "20.18.0", "18.20.4"})

		if res.Available[0].Installed || res.Available[0].LTS.IsLTS() {
			t.Errorf("Available[0] = %+v, want Installed=false non-LTS", res.Available[0])
		}
		if res.Available[1].Installed || res.Available[1].LTS != "Iron" {
			t.Errorf("Available[1] = %+v, want Installed=false LTS=Iron", res.Available[1])
		}
		if res.Available[2].Installed || res.Available[2].LTS != "Hydrogen" {
			t.Errorf("Available[2] = %+v, want Installed=false LTS=Hydrogen", res.Available[2])
		}
	})

	t.Run("InstalledOnly makes zero HTTP requests and skips Available", func(t *testing.T) {
		platform := toolchain.CurrentPlatform()
		mirror := newMgrMockMirror(t, platform, mgrListTestReleases())
		cfg := mgrNewIsolatedConfig(t, mirror.URL())
		mgr := toolchain.NewManager(cfg)
		workDir := t.TempDir()

		mgrSeedInstalledToolchain(t, cfg, platform, "18.20.4")
		mgrSeedInstalledToolchain(t, cfg, platform, "22.11.0")
		if err := os.WriteFile(filepath.Join(workDir, ".node-version"), []byte("18.20.4\n"), 0o644); err != nil {
			t.Fatalf("write .node-version: %v", err)
		}

		res, err := mgr.List(context.Background(), workDir, toolchain.ListOptions{InstalledOnly: true})
		if err != nil {
			t.Fatalf("List(InstalledOnly) error = %v", err)
		}
		if mirror.totalHits.Load() != 0 {
			t.Errorf("expected 0 HTTP requests for InstalledOnly, got %d", mirror.totalHits.Load())
		}
		if res.Offline || res.OfflineErr != nil {
			t.Errorf("expected Offline=false OfflineErr=nil for InstalledOnly, got Offline=%v err=%v", res.Offline, res.OfflineErr)
		}
		if len(res.Available) != 0 {
			t.Errorf("expected empty Available for InstalledOnly, got %+v", res.Available)
		}
		assertStringSliceEqual(t, "Installed versions", listItemVersions(res.Installed), []string{"22.11.0", "18.20.4"})
		if res.Installed[0].Active {
			t.Errorf("expected 22.11.0 not active, got %+v", res.Installed[0])
		}
		if !res.Installed[1].Active || res.Installed[1].ActiveSource != toolchain.SourceNodeVersion {
			t.Errorf("expected 18.20.4 active from .node-version, got %+v", res.Installed[1])
		}

		// Also verify against an unreachable mirror (still succeeds with Offline=false).
		cfgUnreachable := mgrNewIsolatedConfig(t, mgrUnreachableMirrorURL(t))
		mgrSeedInstalledToolchain(t, cfgUnreachable, platform, "20.18.0")
		res2, err := toolchain.NewManager(cfgUnreachable).List(context.Background(), workDir, toolchain.ListOptions{InstalledOnly: true})
		if err != nil {
			t.Fatalf("List(InstalledOnly, unreachable mirror) error = %v", err)
		}
		if res2.Offline || res2.OfflineErr != nil {
			t.Errorf("expected Offline=false for InstalledOnly with unreachable mirror, got Offline=%v err=%v", res2.Offline, res2.OfflineErr)
		}
		assertStringSliceEqual(t, "Installed versions (unreachable mirror)", listItemVersions(res2.Installed), []string{"20.18.0"})
		if len(res2.Available) != 0 {
			t.Errorf("expected empty Available, got %+v", res2.Available)
		}
	})

	t.Run("InstalledOnly uses existing local index cache for LTS metadata without HTTP requests", func(t *testing.T) {
		platform := toolchain.CurrentPlatform()
		mirror := newMgrMockMirror(t, platform, mgrListTestReleases())
		cfg := mgrNewIsolatedConfig(t, mirror.URL())
		mgr := toolchain.NewManager(cfg)
		workDir := t.TempDir()

		// Populate index cache first.
		if _, err := mgr.FetchReleases(context.Background(), false); err != nil {
			t.Fatalf("FetchReleases() error = %v", err)
		}
		mirror.resetHits()

		mgrSeedInstalledToolchain(t, cfg, platform, "23.1.0")
		mgrSeedInstalledToolchain(t, cfg, platform, "22.11.0")

		res, err := mgr.List(context.Background(), workDir, toolchain.ListOptions{
			InstalledOnly: true,
			LTSOnly:       true,
		})
		if err != nil {
			t.Fatalf("List(InstalledOnly, LTSOnly) error = %v", err)
		}
		if mirror.totalHits.Load() != 0 {
			t.Errorf("expected 0 HTTP requests for InstalledOnly+LTSOnly, got %d", mirror.totalHits.Load())
		}
		assertStringSliceEqual(t, "Installed LTS versions", listItemVersions(res.Installed), []string{"22.11.0"})
		if res.Installed[0].LTS != "Jod" {
			t.Errorf("Installed[0].LTS = %q, want Jod", res.Installed[0].LTS)
		}
		if len(res.Available) != 0 {
			t.Errorf("expected empty Available, got %+v", res.Available)
		}
	})

	t.Run("LTSOnly filters both Installed and Available to LTS releases only", func(t *testing.T) {
		platform := toolchain.CurrentPlatform()
		mirror := newMgrMockMirror(t, platform, mgrListTestReleases())
		cfg := mgrNewIsolatedConfig(t, mirror.URL())
		mgr := toolchain.NewManager(cfg)
		workDir := t.TempDir()

		mgrSeedInstalledToolchain(t, cfg, platform, "23.1.0")  // non-LTS -> filtered out
		mgrSeedInstalledToolchain(t, cfg, platform, "22.11.0") // LTS Jod -> kept
		mgrSeedInstalledToolchain(t, cfg, platform, "20.17.0") // LTS Iron (older patch) -> kept

		res, err := mgr.List(context.Background(), workDir, toolchain.ListOptions{LTSOnly: true})
		if err != nil {
			t.Fatalf("List(LTSOnly) error = %v", err)
		}
		if res.Offline {
			t.Fatalf("expected online result, got Offline=true (%v)", res.OfflineErr)
		}

		assertStringSliceEqual(t, "Installed LTS", listItemVersions(res.Installed), []string{"22.11.0", "20.17.0"})
		for _, item := range res.Installed {
			if !item.LTS.IsLTS() {
				t.Errorf("expected LTS item in Installed, got %+v", item)
			}
		}

		// Available: excludes 23.1.0 (non-LTS), excludes 22.x (latest 22.11.0 installed),
		// includes 20.18.0 (newer LTS patch) and 18.20.4 (latest major 18 LTS), excludes < 18.
		assertStringSliceEqual(t, "Available LTS", listItemVersions(res.Available), []string{"20.18.0", "18.20.4"})
		for _, item := range res.Available {
			if !item.LTS.IsLTS() {
				t.Errorf("expected LTS item in Available, got %+v", item)
			}
		}
	})

	t.Run("All includes all non-installed historical patches including < 18 without duplicating installed versions", func(t *testing.T) {
		platform := toolchain.CurrentPlatform()
		mirror := newMgrMockMirror(t, platform, mgrListTestReleases())
		cfg := mgrNewIsolatedConfig(t, mirror.URL())
		mgr := toolchain.NewManager(cfg)
		workDir := t.TempDir()

		mgrSeedInstalledToolchain(t, cfg, platform, "22.11.0")
		mgrSeedInstalledToolchain(t, cfg, platform, "20.17.0")

		res, err := mgr.List(context.Background(), workDir, toolchain.ListOptions{All: true})
		if err != nil {
			t.Fatalf("List(All) error = %v", err)
		}
		if res.Offline {
			t.Fatalf("expected online result, got Offline=true (%v)", res.OfflineErr)
		}

		assertStringSliceEqual(t, "Installed", listItemVersions(res.Installed), []string{"22.11.0", "20.17.0"})
		wantAvailable := []string{
			"23.1.0",
			"23.0.0",
			"22.10.0",
			"20.18.0",
			"18.20.4",
			"18.20.3",
			"16.20.2",
			"14.21.3",
		}
		assertStringSliceEqual(t, "Available (All)", listItemVersions(res.Available), wantAvailable)

		// Verify All + LTSOnly combination includes historical LTS patches (< 18 included), excludes non-LTS and installed.
		resLTSAll, err := mgr.List(context.Background(), workDir, toolchain.ListOptions{All: true, LTSOnly: true})
		if err != nil {
			t.Fatalf("List(All, LTSOnly) error = %v", err)
		}
		assertStringSliceEqual(t, "Available (All+LTSOnly)", listItemVersions(resLTSAll.Available), []string{
			"20.18.0",
			"18.20.4",
			"18.20.3",
			"16.20.2",
			"14.21.3",
		})
	})

	t.Run("offline fallback returns Offline=true with OfflineErr and still returns Installed without error", func(t *testing.T) {
		platform := toolchain.CurrentPlatform()
		cfg := mgrNewIsolatedConfig(t, mgrUnreachableMirrorURL(t))
		mgr := toolchain.NewManager(cfg)
		workDir := t.TempDir()

		mgrSeedInstalledToolchain(t, cfg, platform, "18.20.4")
		mgrSeedInstalledToolchain(t, cfg, platform, "22.11.0")
		if err := os.WriteFile(filepath.Join(workDir, ".node-version"), []byte("22.11.0\n"), 0o644); err != nil {
			t.Fatalf("write .node-version: %v", err)
		}

		res, err := mgr.List(context.Background(), workDir, toolchain.ListOptions{})
		if err != nil {
			t.Fatalf("offline List() error = %v, want nil", err)
		}
		if !res.Offline {
			t.Error("expected res.Offline = true")
		}
		if res.OfflineErr == nil {
			t.Error("expected res.OfflineErr != nil")
		}
		if len(res.Available) != 0 {
			t.Errorf("expected empty Available when offline, got %+v", res.Available)
		}
		assertStringSliceEqual(t, "Installed (offline)", listItemVersions(res.Installed), []string{"22.11.0", "18.20.4"})
		if !res.Installed[0].Active || res.Installed[0].ActiveSource != toolchain.SourceNodeVersion {
			t.Errorf("expected Installed[0] active from .node-version, got %+v", res.Installed[0])
		}
		if res.Active == nil || res.Active.Version != "22.11.0" || !res.Active.Installed {
			t.Errorf("res.Active = %+v, want version=22.11.0 installed=true", res.Active)
		}
	})

	t.Run("excludes prereleases by default and includes them with All=true", func(t *testing.T) {
		platform := toolchain.CurrentPlatform()
		releases := []mgrMockRelease{
			{Version: "v27.0.0-alpha.0.2.0", Date: "2026-11-01", LTS: false},
			{Version: "v26.15.0-alpha.1", Date: "2026-11-02", LTS: false},
			{Version: "v26.14.0", Date: "2026-10-29", LTS: "Krypton"},
			{Version: "v22.11.0", Date: "2024-10-29", LTS: "Jod"},
		}
		mirror := newMgrMockMirror(t, platform, releases)
		cfg := mgrNewIsolatedConfig(t, mirror.URL())
		mgr := toolchain.NewManager(cfg)
		workDir := t.TempDir()

		defaultRes, err := mgr.List(context.Background(), workDir, toolchain.ListOptions{All: false})
		if err != nil {
			t.Fatalf("List(All:false) error = %v", err)
		}
		assertStringSliceEqual(t, "Available (default)", listItemVersions(defaultRes.Available), []string{"26.14.0", "22.11.0"})

		allRes, err := mgr.List(context.Background(), workDir, toolchain.ListOptions{All: true})
		if err != nil {
			t.Fatalf("List(All:true) error = %v", err)
		}
		assertStringSliceEqual(t, "Available (All)", listItemVersions(allRes.Available), []string{
			"27.0.0-alpha.0.2.0",
			"26.15.0-alpha.1",
			"26.14.0",
			"22.11.0",
		})
	})
}

func TestManager_ProgressWriter(t *testing.T) {
	t.Run("EnsureVersion writes clean non-TTY progress on fresh download and stays empty on cached fast path", func(t *testing.T) {
		platform := toolchain.CurrentPlatform()
		mirror := newMgrMockMirror(t, platform, mgrDefaultReleases())
		cfg := mgrNewIsolatedConfig(t, mirror.URL())
		mgr := toolchain.NewManager(cfg)

		var progressBuf bytes.Buffer
		mgr.ProgressWriter = &progressBuf

		installed, err := mgr.EnsureVersion(context.Background(), "22")
		if err != nil {
			t.Fatalf("EnsureVersion(22) fresh error = %v", err)
		}
		if installed.Version != "22.11.0" {
			t.Fatalf("installed.Version = %q, want %q", installed.Version, "22.11.0")
		}

		out := progressBuf.String()
		if strings.Contains(out, "\r") || strings.Contains(out, "\033") {
			t.Errorf("expected clean non-TTY progress without CR/ANSI, got %q", out)
		}
		for _, want := range []string{
			"Downloading Node.js v22.11.0",
			"Downloaded Node.js v22.11.0",
			"Verifying SHA-256...",
			"Extracting Node.js v22.11.0...",
		} {
			if !strings.Contains(out, want) {
				t.Errorf("expected ProgressWriter output to contain %q, got:\n%s", want, out)
			}
		}

		// Cached fast path (both exact spec and alias/major spec) must emit ZERO progress output.
		for _, spec := range []string{"22.11.0", "22"} {
			progressBuf.Reset()
			if _, err := mgr.EnsureVersion(context.Background(), spec); err != nil {
				t.Fatalf("EnsureVersion(%q) cached error = %v", spec, err)
			}
			if progressBuf.Len() != 0 {
				t.Errorf("EnsureVersion(%q) cached emitted unexpected progress %q", spec, progressBuf.String())
			}
		}
	})

	t.Run("EnsureActive writes progress on auto-download and stays silent when already installed", func(t *testing.T) {
		platform := toolchain.CurrentPlatform()
		mirror := newMgrMockMirror(t, platform, mgrDefaultReleases())
		cfg := mgrNewIsolatedConfig(t, mirror.URL())
		mgr := toolchain.NewManager(cfg)
		workDir := t.TempDir()

		if err := os.WriteFile(filepath.Join(workDir, ".node-version"), []byte("20.18.0\n"), 0o644); err != nil {
			t.Fatalf("write .node-version: %v", err)
		}

		var progressBuf bytes.Buffer
		var noticeBuf bytes.Buffer
		mgr.ProgressWriter = &progressBuf

		res, err := mgr.EnsureActive(context.Background(), workDir, &noticeBuf)
		if err != nil {
			t.Fatalf("EnsureActive() fresh error = %v", err)
		}
		if !res.Installed || res.Version != "20.18.0" {
			t.Fatalf("res = %+v, want installed v20.18.0", res)
		}
		out := progressBuf.String()
		if strings.Contains(out, "\r") || strings.Contains(out, "\033") {
			t.Errorf("expected clean non-TTY progress without CR/ANSI, got %q", out)
		}
		for _, want := range []string{
			"Downloading Node.js v20.18.0",
			"Verifying SHA-256...",
			"Extracting Node.js v20.18.0...",
		} {
			if !strings.Contains(out, want) {
				t.Errorf("expected EnsureActive progress output to contain %q, got:\n%s", want, out)
			}
		}

		progressBuf.Reset()
		if _, err := mgr.EnsureActive(context.Background(), workDir, &noticeBuf); err != nil {
			t.Fatalf("EnsureActive() cached error = %v", err)
		}
		if progressBuf.Len() != 0 {
			t.Errorf("expected empty ProgressWriter on cached EnsureActive, got %q", progressBuf.String())
		}
	})
}
