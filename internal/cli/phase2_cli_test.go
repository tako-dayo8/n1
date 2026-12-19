package cli_test

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/tako-dayo8/n1/internal/cli"
	"github.com/tako-dayo8/n1/internal/config"
	"github.com/tako-dayo8/n1/internal/globalpkg"
	"github.com/tako-dayo8/n1/internal/lockfile"
	"github.com/tako-dayo8/n1/internal/pkgmgr"
	"github.com/tako-dayo8/n1/internal/platform"
	"github.com/tako-dayo8/n1/internal/project"
	"github.com/tako-dayo8/n1/internal/registry"
	"github.com/tako-dayo8/n1/internal/selfupdate"
	"github.com/tako-dayo8/n1/internal/toolchain"
)

type mockReleaseAsset struct {
	version       string
	archiveName   string
	archiveBytes  []byte
	checksumsText string
}

type mockReleaseServer struct {
	server *httptest.Server

	mu            sync.RWMutex
	latestVersion string
	assets        map[string]mockReleaseAsset

	latestHits   atomic.Int64
	checksumHits atomic.Int64
	archiveHits  atomic.Int64
}

func newMockReleaseServer(t *testing.T, latestVersion string, binaries map[string][]byte) *mockReleaseServer {
	t.Helper()

	platform := selfupdate.CurrentPlatform()
	m := &mockReleaseServer{
		latestVersion: strings.TrimPrefix(latestVersion, "v"),
		assets:        make(map[string]mockReleaseAsset, len(binaries)),
	}

	for rawVer, binBytes := range binaries {
		ver := strings.TrimPrefix(rawVer, "v")
		archiveName := releaseArchiveName(platform, ver)
		archiveBytes := buildReleaseArchive(t, platform, binBytes)
		sum := sha256.Sum256(archiveBytes)
		m.assets[ver] = mockReleaseAsset{
			version:       ver,
			archiveName:   archiveName,
			archiveBytes:  archiveBytes,
			checksumsText: fmt.Sprintf("%s  %s\n", hex.EncodeToString(sum[:]), archiveName),
		}
	}

	m.server = httptest.NewUnstartedServer(http.HandlerFunc(m.handleHTTP))
	m.server.Start()
	t.Cleanup(m.server.Close)
	return m
}

func (m *mockReleaseServer) setChecksumsText(version, text string) {
	ver := strings.TrimPrefix(version, "v")
	m.mu.Lock()
	defer m.mu.Unlock()
	asset, ok := m.assets[ver]
	if !ok {
		return
	}
	asset.checksumsText = text
	m.assets[ver] = asset
}

func (m *mockReleaseServer) resetCounts() {
	m.latestHits.Store(0)
	m.checksumHits.Store(0)
	m.archiveHits.Store(0)
}

func (m *mockReleaseServer) handleHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/latest" {
		m.latestHits.Add(1)
		m.mu.RLock()
		latest := m.latestVersion
		m.mu.RUnlock()
		if latest == "" {
			http.NotFound(w, r)
			return
		}
		http.Redirect(w, r, m.server.URL+"/tag/v"+latest, http.StatusFound)
		return
	}

	if strings.HasPrefix(r.URL.Path, "/tag/") {
		w.WriteHeader(http.StatusOK)
		return
	}

	if strings.HasPrefix(r.URL.Path, "/download/") {
		trimmed := strings.TrimPrefix(r.URL.Path, "/download/")
		parts := strings.SplitN(trimmed, "/", 2)
		if len(parts) != 2 || !strings.HasPrefix(parts[0], "v") {
			http.NotFound(w, r)
			return
		}
		ver := strings.TrimPrefix(parts[0], "v")
		file := parts[1]

		m.mu.RLock()
		asset, ok := m.assets[ver]
		m.mu.RUnlock()
		if !ok {
			http.NotFound(w, r)
			return
		}

		if file == "SHA256SUMS.txt" {
			m.checksumHits.Add(1)
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte(asset.checksumsText))
			return
		}
		if file == asset.archiveName {
			m.archiveHits.Add(1)
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = w.Write(asset.archiveBytes)
			return
		}
	}

	http.NotFound(w, r)
}

func releaseArchiveName(platform selfupdate.Platform, version string) string {
	ext := ".tar.gz"
	if platform.GOOS == "windows" {
		ext = ".zip"
	}
	return fmt.Sprintf("n1_%s_%s_%s%s", version, platform.GOOS, platform.GOARCH, ext)
}

func buildReleaseArchive(t *testing.T, platform selfupdate.Platform, binBytes []byte) []byte {
	t.Helper()

	var buf bytes.Buffer
	if platform.GOOS == "windows" {
		zw := zip.NewWriter(&buf)
		hdr := &zip.FileHeader{
			Name:   "n1.exe",
			Method: zip.Deflate,
		}
		hdr.SetMode(0o755)
		fw, err := zw.CreateHeader(hdr)
		if err != nil {
			t.Fatalf("create zip n1.exe entry: %v", err)
		}
		if _, err := fw.Write(binBytes); err != nil {
			t.Fatalf("write zip n1.exe entry: %v", err)
		}
		if err := zw.Close(); err != nil {
			t.Fatalf("close zip writer: %v", err)
		}
		return buf.Bytes()
	}

	gzw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gzw)
	if err := tw.WriteHeader(&tar.Header{
		Name:     "n1",
		Mode:     0o755,
		Size:     int64(len(binBytes)),
		Typeflag: tar.TypeReg,
	}); err != nil {
		t.Fatalf("write tar n1 header: %v", err)
	}
	if _, err := tw.Write(binBytes); err != nil {
		t.Fatalf("write tar n1 body: %v", err)
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("close tar writer: %v", err)
	}
	if err := gzw.Close(); err != nil {
		t.Fatalf("close gzip writer: %v", err)
	}
	return buf.Bytes()
}

func buildN1BinaryWithVersion(t *testing.T, outDir, version string) string {
	t.Helper()
	binPath := filepath.Join(outDir, shimBinaryName("n1"))
	ldflags := fmt.Sprintf("-X github.com/tako-dayo8/n1/internal/cli.Version=%s", version)
	buildCmd := exec.Command("go", "build", "-buildvcs=false", "-ldflags", ldflags, "-o", binPath, "../../cmd/n1")
	out, err := buildCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("failed to build cmd/n1 with version %q: %v\noutput:\n%s", version, err, string(out))
	}
	return binPath
}

func copyExecutableFile(t *testing.T, src, dst string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(dst), err)
	}
	in, err := os.Open(src)
	if err != nil {
		t.Fatalf("open %s: %v", src, err)
	}
	defer func() { _ = in.Close() }()

	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		t.Fatalf("create %s: %v", dst, err)
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		t.Fatalf("copy %s -> %s: %v", src, dst, err)
	}
	if err := out.Close(); err != nil {
		t.Fatalf("close %s: %v", dst, err)
	}
}

func fileSHA256Hex(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s for sha256: %v", path, err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func runUpgradeBinary(t *testing.T, binPath, workDir, n1Home, isoHome, releaseBaseURL string, args ...string) (string, string, int) {
	t.Helper()
	cmd := exec.Command(binPath, args...)
	if workDir != "" {
		cmd.Dir = workDir
	}

	env := isolatedEnvWithRegistry(n1Home, isoHome, "/bin/bash", "http://127.0.0.1:1", "http://127.0.0.1:1")
	filtered := make([]string, 0, len(env)+1)
	for _, kv := range env {
		if key, _, ok := strings.Cut(kv, "="); ok && strings.EqualFold(key, config.EnvReleaseBaseURL) {
			continue
		}
		filtered = append(filtered, kv)
	}
	filtered = append(filtered, config.EnvReleaseBaseURL+"="+releaseBaseURL)
	cmd.Env = filtered

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()
	exitCode := 0
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			exitCode = exitErr.ExitCode()
		} else {
			t.Fatalf("failed to execute binary %q %v: %v", binPath, args, err)
		}
	}
	return stdout.String(), stderr.String(), exitCode
}

func globalBinPath(n1Home, cmdName string) string {
	name := cmdName
	if runtime.GOOS == "windows" {
		name += ".cmd"
	}
	return filepath.Join(n1Home, "bin", name)
}

func isolateUpgradeEnv(t *testing.T, n1Home, releaseBaseURL string) {
	t.Helper()
	t.Setenv(config.EnvHome, n1Home)
	t.Setenv(config.EnvReleaseBaseURL, releaseBaseURL)
	t.Setenv(config.EnvNodeMirror, "http://127.0.0.1:1")
	t.Setenv(config.EnvRegistry, "http://127.0.0.1:1")
	t.Setenv("HOME", t.TempDir())
}

func TestUpgradeCommand(t *testing.T) {
	t.Run("--check reports update available without downloading archive", func(t *testing.T) {
		srv := newMockReleaseServer(t, "0.2.0", map[string][]byte{
			"0.2.0": []byte("new-binary-0.2.0"),
		})
		n1Home := filepath.Join(t.TempDir(), "n1-home")
		isolateUpgradeEnv(t, n1Home, srv.server.URL)

		exePath := filepath.Join(n1Home, "bin", shimBinaryName("n1"))
		if err := os.MkdirAll(filepath.Dir(exePath), 0o755); err != nil {
			t.Fatalf("mkdir bin: %v", err)
		}
		if err := os.WriteFile(exePath, []byte("old-binary-0.1.0"), 0o755); err != nil {
			t.Fatalf("write dummy exe: %v", err)
		}

		stdout, stderr, err := executeCmd(cli.Options{
			Version:        "0.1.0",
			ExecutablePath: exePath,
		}, "upgrade", "--check")
		if err != nil {
			t.Fatalf("n1 upgrade --check failed: %v (stderr: %q)", err, stderr)
		}
		wantStdout := "Update available: v0.1.0 -> v0.2.0\n"
		if stdout != wantStdout {
			t.Errorf("stdout = %q, want %q", stdout, wantStdout)
		}
		if srv.latestHits.Load() != 1 {
			t.Errorf("latestHits = %d, want 1", srv.latestHits.Load())
		}
		if srv.checksumHits.Load() != 0 || srv.archiveHits.Load() != 0 {
			t.Errorf("expected 0 downloads on --check, got checksum=%d archive=%d", srv.checksumHits.Load(), srv.archiveHits.Load())
		}
		gotExe, err := os.ReadFile(exePath)
		if err != nil {
			t.Fatalf("read dummy exe: %v", err)
		}
		if string(gotExe) != "old-binary-0.1.0" {
			t.Errorf("executable modified during --check: got %q", string(gotExe))
		}
	})

	t.Run("--check explicit downgrade prints Target version message", func(t *testing.T) {
		srv := newMockReleaseServer(t, "0.2.0", map[string][]byte{
			"0.1.0": []byte("binary-0.1.0"),
			"0.2.0": []byte("binary-0.2.0"),
		})
		n1Home := filepath.Join(t.TempDir(), "n1-home")
		isolateUpgradeEnv(t, n1Home, srv.server.URL)

		for _, targetArg := range []string{"0.1.0", "v0.1.0"} {
			stdout, stderr, err := executeCmd(cli.Options{
				Version: "0.2.0",
			}, "upgrade", targetArg, "--check")
			if err != nil {
				t.Fatalf("n1 upgrade %s --check failed: %v (stderr: %q)", targetArg, err, stderr)
			}
			wantStdout := "Target version: v0.1.0 (current: v0.2.0)\n"
			if stdout != wantStdout {
				t.Errorf("target %q stdout = %q, want %q", targetArg, stdout, wantStdout)
			}
		}
		if srv.latestHits.Load() != 0 || srv.checksumHits.Load() != 0 || srv.archiveHits.Load() != 0 {
			t.Errorf("expected 0 HTTP hits for explicit version --check, got latest=%d checksum=%d archive=%d",
				srv.latestHits.Load(), srv.checksumHits.Load(), srv.archiveHits.Load())
		}
	})

	t.Run("already up to date skips download", func(t *testing.T) {
		srv := newMockReleaseServer(t, "0.2.0", map[string][]byte{
			"0.2.0": []byte("binary-0.2.0"),
		})
		n1Home := filepath.Join(t.TempDir(), "n1-home")
		isolateUpgradeEnv(t, n1Home, srv.server.URL)

		for _, args := range [][]string{
			{"upgrade"},
			{"upgrade", "--check"},
			{"upgrade", "v0.2.0"},
		} {
			stdout, stderr, err := executeCmd(cli.Options{
				Version: "0.2.0",
			}, args...)
			if err != nil {
				t.Fatalf("n1 %v failed: %v (stderr: %q)", args, err, stderr)
			}
			wantStdout := "n1 is already up to date (v0.2.0)\n"
			if stdout != wantStdout {
				t.Errorf("n1 %v stdout = %q, want %q", args, stdout, wantStdout)
			}
		}
		if srv.checksumHits.Load() != 0 || srv.archiveHits.Load() != 0 {
			t.Errorf("expected 0 downloads when already up to date, got checksum=%d archive=%d",
				srv.checksumHits.Load(), srv.archiveHits.Load())
		}
	})

	t.Run("argument validation errors: too many args, empty arg, invalid version", func(t *testing.T) {
		srv := newMockReleaseServer(t, "0.2.0", nil)
		n1Home := filepath.Join(t.TempDir(), "n1-home")
		isolateUpgradeEnv(t, n1Home, srv.server.URL)

		_, _, err := executeCmd(cli.Options{Version: "0.1.0"}, "upgrade", "0.2.0", "0.3.0")
		if err == nil || !strings.Contains(err.Error(), "expected at most one version argument") {
			t.Errorf("too many args error = %v, want 'expected at most one version argument'", err)
		}

		_, _, err = executeCmd(cli.Options{Version: "0.1.0"}, "upgrade", "   ")
		if err == nil || !strings.Contains(err.Error(), "version cannot be empty") {
			t.Errorf("empty version error = %v, want 'version cannot be empty'", err)
		}

		for _, badVer := range []string{"../evil", "not-a-semver", "1.2", "v1.2.3/../../x"} {
			_, _, err = executeCmd(cli.Options{Version: "0.1.0"}, "upgrade", badVer)
			if !errors.Is(err, selfupdate.ErrInvalidVersion) {
				t.Errorf("invalid version %q error = %v, want errors.Is(_, selfupdate.ErrInvalidVersion)", badVer, err)
			}
		}
	})

	t.Run("explicit target version replaces ExecutablePath and reports Upgraded message", func(t *testing.T) {
		srv := newMockReleaseServer(t, "0.3.0", map[string][]byte{
			"0.2.0": []byte("unit-binary-0.2.0"),
		})
		n1Home := filepath.Join(t.TempDir(), "n1-home")
		isolateUpgradeEnv(t, n1Home, srv.server.URL)

		exePath := filepath.Join(n1Home, "bin", shimBinaryName("n1"))
		if err := os.MkdirAll(filepath.Dir(exePath), 0o755); err != nil {
			t.Fatalf("mkdir bin: %v", err)
		}
		if err := os.WriteFile(exePath, []byte("unit-binary-0.1.0"), 0o755); err != nil {
			t.Fatalf("write exe: %v", err)
		}

		stdout, stderr, err := executeCmd(cli.Options{
			Version:        "v0.1.0",
			ExecutablePath: exePath,
		}, "upgrade", "v0.2.0")
		if err != nil {
			t.Fatalf("n1 upgrade v0.2.0 failed: %v (stderr: %q)", err, stderr)
		}
		resolvedExe, err := filepath.EvalSymlinks(exePath)
		if err != nil {
			resolvedExe = exePath
		}
		resolvedExe = filepath.Clean(resolvedExe)
		wantStdout := fmt.Sprintf("Upgraded n1 from v0.1.0 to v0.2.0 (%s)\n", resolvedExe)
		if stdout != wantStdout {
			t.Errorf("stdout = %q, want %q", stdout, wantStdout)
		}
		gotExe, readErr := os.ReadFile(exePath)
		if readErr != nil {
			t.Fatalf("read upgraded exe: %v", readErr)
		}
		if string(gotExe) != "unit-binary-0.2.0" {
			t.Errorf("upgraded exe content = %q, want %q", string(gotExe), "unit-binary-0.2.0")
		}
	})

	t.Run("checksum mismatch aborts without modifying target executable", func(t *testing.T) {
		srv := newMockReleaseServer(t, "0.2.0", map[string][]byte{
			"0.2.0": []byte("tampered-binary-0.2.0"),
		})
		platform := selfupdate.CurrentPlatform()
		archiveName := releaseArchiveName(platform, "0.2.0")
		srv.setChecksumsText("0.2.0", strings.Repeat("0", 64)+"  "+archiveName+"\n")

		n1Home := filepath.Join(t.TempDir(), "n1-home")
		isolateUpgradeEnv(t, n1Home, srv.server.URL)

		exePath := filepath.Join(n1Home, "bin", shimBinaryName("n1"))
		if err := os.MkdirAll(filepath.Dir(exePath), 0o755); err != nil {
			t.Fatalf("mkdir bin: %v", err)
		}
		if err := os.WriteFile(exePath, []byte("original-0.1.0"), 0o755); err != nil {
			t.Fatalf("write exe: %v", err)
		}

		_, _, err := executeCmd(cli.Options{
			Version:        "0.1.0",
			ExecutablePath: exePath,
		}, "upgrade")
		if !errors.Is(err, selfupdate.ErrChecksumMismatch) {
			t.Fatalf("expected ErrChecksumMismatch, got %v", err)
		}

		gotExe, readErr := os.ReadFile(exePath)
		if readErr != nil {
			t.Fatalf("read exe after checksum failure: %v", readErr)
		}
		if string(gotExe) != "original-0.1.0" {
			t.Errorf("executable modified after checksum mismatch: got %q, want %q", string(gotExe), "original-0.1.0")
		}
	})
}

func TestUpgradeRealBinaryIntegration(t *testing.T) {
	buildDir010 := t.TempDir()
	buildDir020 := t.TempDir()
	bin010Built := buildN1BinaryWithVersion(t, buildDir010, "0.1.0")
	bin020Built := buildN1BinaryWithVersion(t, buildDir020, "0.2.0")

	bin020Bytes, err := os.ReadFile(bin020Built)
	if err != nil {
		t.Fatalf("read built 0.2.0 binary: %v", err)
	}
	bin020Sum := sha256.Sum256(bin020Bytes)
	bin020Hex := hex.EncodeToString(bin020Sum[:])

	srv := newMockReleaseServer(t, "0.2.0", map[string][]byte{
		"0.2.0": bin020Bytes,
	})

	n1Home := filepath.Join(t.TempDir(), "n1-home")
	isoHome := t.TempDir()
	workDir := t.TempDir()

	binDir := filepath.Join(n1Home, "bin")
	installedBin := filepath.Join(binDir, shimBinaryName("n1"))
	copyExecutableFile(t, bin010Built, installedBin)

	// Initialize N1_HOME layout and node/n1x shims using the real 0.1.0 binary.
	setupOut, setupErr, setupCode := runUpgradeBinary(
		t, installedBin, workDir, n1Home, isoHome, srv.server.URL,
		"setup", "--no-modify-path",
	)
	if setupCode != 0 {
		t.Fatalf("n1 setup --no-modify-path exit code = %d, want 0 (stdout: %q, stderr: %q)", setupCode, setupOut, setupErr)
	}
	assertShimsInstalled(t, binDir, installedBin)

	// Confirm initial version is 0.1.0.
	verOut0, verErr0, verCode0 := runUpgradeBinary(
		t, installedBin, workDir, n1Home, isoHome, srv.server.URL,
		"--version",
	)
	if verCode0 != 0 || !strings.Contains(verOut0, "n1 version 0.1.0") {
		t.Fatalf("initial --version = (code=%d, stdout=%q, stderr=%q), want n1 version 0.1.0", verCode0, verOut0, verErr0)
	}

	// On Windows, seed a stale .old backup to verify cleanup during replacement.
	var staleBackupPath string
	if runtime.GOOS == "windows" {
		staleBackupPath = filepath.Join(binDir, fmt.Sprintf(".%s.old-stale001", filepath.Base(installedBin)))
		if err := os.WriteFile(staleBackupPath, []byte("stale-backup"), 0o644); err != nil {
			t.Fatalf("write stale backup: %v", err)
		}
	}

	// 1. `n1 upgrade --check` -> reports update available and leaves 0.1.0 untouched.
	checkOut, checkErr, checkCode := runUpgradeBinary(
		t, installedBin, workDir, n1Home, isoHome, srv.server.URL,
		"upgrade", "--check",
	)
	if checkCode != 0 {
		t.Fatalf("n1 upgrade --check exit code = %d, want 0 (stderr: %q)", checkCode, checkErr)
	}
	wantCheckOut := "Update available: v0.1.0 -> v0.2.0\n"
	if checkOut != wantCheckOut {
		t.Errorf("n1 upgrade --check stdout = %q, want %q", checkOut, wantCheckOut)
	}
	if srv.archiveHits.Load() != 0 || srv.checksumHits.Load() != 0 {
		t.Errorf("expected 0 downloads during --check, got checksum=%d archive=%d", srv.checksumHits.Load(), srv.archiveHits.Load())
	}

	verAfterCheck, verAfterCheckErr, verAfterCheckCode := runUpgradeBinary(
		t, installedBin, workDir, n1Home, isoHome, srv.server.URL,
		"--version",
	)
	if verAfterCheckCode != 0 || !strings.Contains(verAfterCheck, "n1 version 0.1.0") {
		t.Fatalf("--version after --check = (code=%d, stdout=%q, stderr=%q), want n1 version 0.1.0", verAfterCheckCode, verAfterCheck, verAfterCheckErr)
	}

	// 2. `n1 upgrade` -> real self-replacement from 0.1.0 to 0.2.0 + shim sync.
	upgOut, upgErr, upgCode := runUpgradeBinary(
		t, installedBin, workDir, n1Home, isoHome, srv.server.URL,
		"upgrade",
	)
	if upgCode != 0 {
		t.Fatalf("n1 upgrade exit code = %d, want 0 (stdout: %q, stderr: %q)", upgCode, upgOut, upgErr)
	}
	if !strings.HasPrefix(upgOut, "Upgraded n1 from v0.1.0 to v0.2.0 (") {
		t.Errorf("n1 upgrade stdout = %q, want prefix %q", upgOut, "Upgraded n1 from v0.1.0 to v0.2.0 (")
	}
	for _, wantProgress := range []string{
		"Resolving latest n1 release...",
		"Downloading n1 v0.2.0",
		"Verifying SHA-256 checksum...",
		"Replacing binary at",
		"Syncing shims in",
	} {
		if !strings.Contains(upgErr, wantProgress) {
			t.Errorf("expected upgrade stderr to contain %q, got:\n%s", wantProgress, upgErr)
		}
	}

	// Re-run upgraded binary and verify it now reports 0.2.0.
	verOut1, verErr1, verCode1 := runUpgradeBinary(
		t, installedBin, workDir, n1Home, isoHome, srv.server.URL,
		"--version",
	)
	if verCode1 != 0 || !strings.Contains(verOut1, "n1 version 0.2.0") {
		t.Fatalf("post-upgrade --version = (code=%d, stdout=%q, stderr=%q), want n1 version 0.2.0", verCode1, verOut1, verErr1)
	}
	if gotHex := fileSHA256Hex(t, installedBin); gotHex != bin020Hex {
		t.Errorf("installed binary SHA-256 = %s, want %s", gotHex, bin020Hex)
	}

	// Verify shims are synced and n1x shim executes cleanly.
	assertShimsInstalled(t, binDir, installedBin)
	if runtime.GOOS == "windows" {
		for _, shimName := range []string{"node", "n1x", "npm", "npx"} {
			shimPath := filepath.Join(binDir, shimBinaryName(shimName))
			if gotShimHex := fileSHA256Hex(t, shimPath); gotShimHex != bin020Hex {
				t.Errorf("Windows shim %s SHA-256 = %s, want synced 0.2.0 digest %s", shimName, gotShimHex, bin020Hex)
			}
		}
		if _, err := os.Lstat(staleBackupPath); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("expected stale Windows backup %s to be cleaned up, lstat err: %v", staleBackupPath, err)
		}
	}

	n1xShim := filepath.Join(binDir, shimBinaryName("n1x"))
	xHelpOut, xHelpErr, xHelpCode := runUpgradeBinary(
		t, n1xShim, workDir, n1Home, isoHome, srv.server.URL,
		"--help",
	)
	if xHelpCode != 0 {
		t.Fatalf("upgraded n1x --help exit code = %d, want 0 (stderr: %q)", xHelpCode, xHelpErr)
	}
	if !strings.Contains(xHelpOut, "Execute a package binary") {
		t.Errorf("upgraded n1x --help stdout = %q, want substring %q", xHelpOut, "Execute a package binary")
	}

	// 3. Re-run `n1 upgrade` -> already up to date with 0 new downloads.
	srv.resetCounts()
	againOut, againErr, againCode := runUpgradeBinary(
		t, installedBin, workDir, n1Home, isoHome, srv.server.URL,
		"upgrade",
	)
	if againCode != 0 {
		t.Fatalf("second n1 upgrade exit code = %d, want 0 (stderr: %q)", againCode, againErr)
	}
	wantAgainOut := "n1 is already up to date (v0.2.0)\n"
	if againOut != wantAgainOut {
		t.Errorf("second n1 upgrade stdout = %q, want %q", againOut, wantAgainOut)
	}
	if srv.checksumHits.Load() != 0 || srv.archiveHits.Load() != 0 {
		t.Errorf("expected 0 downloads on second n1 upgrade, got checksum=%d archive=%d", srv.checksumHits.Load(), srv.archiveHits.Load())
	}
}

func TestGlobalPackageCommands(t *testing.T) {
	reg := newCLIMockNPMRegistry(t, map[string]cliMockPkgEntry{
		"typescript": {
			DistTags: map[string]string{"latest": "5.7.2"},
			Versions: map[string]cliMockPkgVersion{
				"5.7.2": {
					Version: "5.7.2",
					Bin: map[string]string{
						"tsc":      "bin/tsc.js",
						"tsserver": "bin/tsserver.js",
					},
					Files: map[string]string{
						"bin/tsc.js":      "#!/usr/bin/env node\nconsole.log('tsc 5.7.2');\n",
						"bin/tsserver.js": "#!/usr/bin/env node\nconsole.log('tsserver 5.7.2');\n",
					},
				},
			},
		},
		"@biomejs/biome": {
			DistTags: map[string]string{"latest": "1.9.4"},
			Versions: map[string]cliMockPkgVersion{
				"1.9.4": {
					Version: "1.9.4",
					Bin: map[string]string{
						"biome": "bin/biome.js",
					},
					Files: map[string]string{
						"bin/biome.js": "#!/usr/bin/env node\nconsole.log('biome 1.9.4');\n",
					},
				},
			},
		},
		"no-bin-pkg": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]cliMockPkgVersion{
				"1.0.0": {
					Version: "1.0.0",
					Files: map[string]string{
						"index.js": "module.exports = 'no-bin';\n",
					},
				},
			},
		},
		"conflict-cli": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]cliMockPkgVersion{
				"1.0.0": {
					Version: "1.0.0",
					Bin: map[string]string{
						"tsc": "bin/tsc.js",
					},
					Files: map[string]string{
						"bin/tsc.js": "#!/usr/bin/env node\nconsole.log('conflict');\n",
					},
				},
			},
		},
		"evil-node": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]cliMockPkgVersion{
				"1.0.0": {
					Version: "1.0.0",
					Bin:     map[string]string{"node": "bin/node.js"},
					Files:   map[string]string{"bin/node.js": "#!/usr/bin/env node\n"},
				},
			},
		},
		"evil-n1": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]cliMockPkgVersion{
				"1.0.0": {
					Version: "1.0.0",
					Bin:     map[string]string{"n1": "bin/n1.js"},
					Files:   map[string]string{"bin/n1.js": "#!/usr/bin/env node\n"},
				},
			},
		},
		"evil-n1x": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]cliMockPkgVersion{
				"1.0.0": {
					Version: "1.0.0",
					Bin:     map[string]string{"n1x": "bin/n1x.js"},
					Files:   map[string]string{"bin/n1x.js": "#!/usr/bin/env node\n"},
				},
			},
		},
	})

	t.Run("add -g, list -g, remove -g work outside any project directory with exact output formats", func(t *testing.T) {
		n1Home := filepath.Join(t.TempDir(), "n1-home")
		emptyWorkDir := t.TempDir() // No package.json here.
		isolateFullCLIEnv(t, n1Home, "http://127.0.0.1:1", reg.server.URL)

		// 1. Empty `n1 list -g` and `n1 ls -g`.
		for _, args := range [][]string{{"list", "-g"}, {"ls", "--global"}} {
			stdout, stderr, err := executeCmd(cli.Options{WorkDir: emptyWorkDir}, args...)
			if err != nil {
				t.Fatalf("n1 %v failed: %v (stderr: %q)", args, err, stderr)
			}
			if stderr != "" {
				t.Errorf("expected empty stderr for n1 %v, got %q", args, stderr)
			}
			wantEmpty := "Global packages:\n  (none)\n"
			if stdout != wantEmpty {
				t.Errorf("n1 %v stdout =\n%q\nwant:\n%q", args, stdout, wantEmpty)
			}
		}

		// 2. Reject `-g -D` combination.
		for _, args := range [][]string{
			{"add", "-g", "-D", "typescript"},
			{"add", "--global", "--save-dev", "typescript"},
		} {
			_, _, err := executeCmd(cli.Options{WorkDir: emptyWorkDir}, args...)
			if err == nil || !strings.Contains(err.Error(), "cannot use --global (-g) and --save-dev (-D) together") {
				t.Errorf("n1 %v error = %v, want mutually exclusive flag error", args, err)
			}
		}

		// 3. Single package: `n1 add -g typescript`.
		addOut, addErr, err := executeCmd(cli.Options{WorkDir: emptyWorkDir}, "add", "-g", "typescript")
		if err != nil {
			t.Fatalf("n1 add -g typescript failed: %v (stderr: %q)", err, addErr)
		}
		wantAddTS := "Installed globally: typescript@5.7.2 (bins: tsc, tsserver)\n"
		if addOut != wantAddTS {
			t.Errorf("n1 add -g typescript stdout = %q, want %q", addOut, wantAddTS)
		}
		for _, cmdName := range []string{"tsc", "tsserver"} {
			if _, statErr := os.Lstat(globalBinPath(n1Home, cmdName)); statErr != nil {
				t.Errorf("expected exposed global bin %q to exist: %v", cmdName, statErr)
			}
		}

		// 4. Multiple + scoped + no-bin packages: `n1 add -g @biomejs/biome no-bin-pkg`.
		multiOut, multiErr, err := executeCmd(cli.Options{WorkDir: emptyWorkDir}, "add", "-g", "@biomejs/biome", "no-bin-pkg")
		if err != nil {
			t.Fatalf("n1 add -g @biomejs/biome no-bin-pkg failed: %v (stderr: %q)", err, multiErr)
		}
		wantMultiOut := "Installed globally: @biomejs/biome@1.9.4 (bins: biome)\n" +
			"Installed globally: no-bin-pkg@1.0.0\n"
		if multiOut != wantMultiOut {
			t.Errorf("multi add stdout =\n%q\nwant:\n%q", multiOut, wantMultiOut)
		}
		if _, statErr := os.Lstat(globalBinPath(n1Home, "biome")); statErr != nil {
			t.Errorf("expected exposed global bin biome to exist: %v", statErr)
		}

		// 5. `n1 list -g` populated matches SPEC_PHASE2 §4.5 alignment format.
		listOut, listErr, err := executeCmd(cli.Options{WorkDir: emptyWorkDir}, "list", "-g")
		if err != nil {
			t.Fatalf("n1 list -g failed: %v (stderr: %q)", err, listErr)
		}
		if listErr != "" {
			t.Errorf("expected empty stderr for n1 list -g, got %q", listErr)
		}
		wantListOut := "Global packages:\n" +
			"  @biomejs/biome@1.9.4   (bins: biome)\n" +
			"  no-bin-pkg@1.0.0\n" +
			"  typescript@5.7.2       (bins: tsc, tsserver)\n"
		if listOut != wantListOut {
			t.Errorf("n1 list -g stdout =\n%q\nwant:\n%q", listOut, wantListOut)
		}

		// 6. Local `n1 list` (without -g) inside a project still shows local project dependencies.
		projDir := t.TempDir()
		if err := project.WritePackageJSON(projDir, &project.PackageJSON{
			Name:    "my-local-proj",
			Version: "1.0.0",
			Dependencies: map[string]string{
				"lodash": "^4.17.21",
			},
		}); err != nil {
			t.Fatalf("write local package.json: %v", err)
		}
		localListOut, localListErr, err := executeCmd(cli.Options{WorkDir: projDir}, "list")
		if err != nil {
			t.Fatalf("n1 list in project failed: %v (stderr: %q)", err, localListErr)
		}
		wantLocalList := "Dependencies:\n  lodash ^4.17.21 (not installed)\n"
		if localListOut != wantLocalList {
			t.Errorf("local n1 list stdout =\n%q\nwant:\n%q", localListOut, wantLocalList)
		}

		// 7. Bin conflict with existing global package fails.
		_, _, err = executeCmd(cli.Options{WorkDir: emptyWorkDir}, "add", "-g", "conflict-cli")
		if !errors.Is(err, globalpkg.ErrBinConflict) {
			t.Errorf("expected ErrBinConflict for conflict-cli, got %v", err)
		}

		// 8. `n1 remove -g typescript` removes bins and package dir.
		rmTSOut, rmTSErr, err := executeCmd(cli.Options{WorkDir: emptyWorkDir}, "remove", "-g", "typescript")
		if err != nil {
			t.Fatalf("n1 remove -g typescript failed: %v (stderr: %q)", err, rmTSErr)
		}
		wantRmTS := "Removed globally: typescript (bins removed: tsc, tsserver)\n"
		if rmTSOut != wantRmTS {
			t.Errorf("n1 remove -g typescript stdout = %q, want %q", rmTSOut, wantRmTS)
		}
		for _, cmdName := range []string{"tsc", "tsserver"} {
			if _, statErr := os.Lstat(globalBinPath(n1Home, cmdName)); !errors.Is(statErr, os.ErrNotExist) {
				t.Errorf("expected removed global bin %q not to exist, lstat err: %v", cmdName, statErr)
			}
		}
		if _, statErr := os.Stat(filepath.Join(n1Home, "global", "packages", "typescript")); !errors.Is(statErr, os.ErrNotExist) {
			t.Errorf("expected typescript isolated dir to be removed, stat err: %v", statErr)
		}

		// 9. Alias `n1 rm -g @biomejs/biome` removes scoped package & bin.
		rmBiomeOut, rmBiomeErr, err := executeCmd(cli.Options{WorkDir: emptyWorkDir}, "rm", "-g", "@biomejs/biome")
		if err != nil {
			t.Fatalf("n1 rm -g @biomejs/biome failed: %v (stderr: %q)", err, rmBiomeErr)
		}
		wantRmBiome := "Removed globally: @biomejs/biome (bins removed: biome)\n"
		if rmBiomeOut != wantRmBiome {
			t.Errorf("n1 rm -g @biomejs/biome stdout = %q, want %q", rmBiomeOut, wantRmBiome)
		}
		if _, statErr := os.Lstat(globalBinPath(n1Home, "biome")); !errors.Is(statErr, os.ErrNotExist) {
			t.Errorf("expected biome bin to be removed, lstat err: %v", statErr)
		}

		// 10. Remove no-bin package -> omits "(bins removed: ...)".
		rmNoBinOut, rmNoBinErr, err := executeCmd(cli.Options{WorkDir: emptyWorkDir}, "remove", "-g", "no-bin-pkg")
		if err != nil {
			t.Fatalf("n1 remove -g no-bin-pkg failed: %v (stderr: %q)", err, rmNoBinErr)
		}
		wantRmNoBin := "Removed globally: no-bin-pkg\n"
		if rmNoBinOut != wantRmNoBin {
			t.Errorf("n1 remove -g no-bin-pkg stdout = %q, want %q", rmNoBinOut, wantRmNoBin)
		}

		// 11. Removing a missing global package fails with ErrPackageNotInstalled.
		_, _, err = executeCmd(cli.Options{WorkDir: emptyWorkDir}, "remove", "-g", "nonexistent-pkg")
		if !errors.Is(err, globalpkg.ErrPackageNotInstalled) {
			t.Errorf("expected ErrPackageNotInstalled for nonexistent-pkg, got %v", err)
		}

		// 12. List is empty again.
		finalListOut, _, err := executeCmd(cli.Options{WorkDir: emptyWorkDir}, "list", "-g")
		if err != nil {
			t.Fatalf("final n1 list -g failed: %v", err)
		}
		if finalListOut != "Global packages:\n  (none)\n" {
			t.Errorf("final n1 list -g stdout = %q, want empty global list", finalListOut)
		}
	})

	t.Run("rejects reserved binary names node, n1, n1x", func(t *testing.T) {
		n1Home := filepath.Join(t.TempDir(), "n1-home")
		workDir := t.TempDir()
		isolateFullCLIEnv(t, n1Home, "http://127.0.0.1:1", reg.server.URL)

		for _, pkgName := range []string{"evil-node", "evil-n1", "evil-n1x"} {
			_, _, err := executeCmd(cli.Options{WorkDir: workDir}, "add", "-g", pkgName)
			if !errors.Is(err, globalpkg.ErrReservedBinName) {
				t.Errorf("n1 add -g %s error = %v, want errors.Is(_, globalpkg.ErrReservedBinName)", pkgName, err)
			}
		}

		listOut, _, err := executeCmd(cli.Options{WorkDir: workDir}, "list", "-g")
		if err != nil {
			t.Fatalf("n1 list -g after reserved rejections failed: %v", err)
		}
		if listOut != "Global packages:\n  (none)\n" {
			t.Errorf("expected no global packages installed after reserved rejections, got:\n%s", listOut)
		}
	})
}

func TestNodeUninstallCommand(t *testing.T) {
	t.Run("0 args returns usage error matching node use/install", func(t *testing.T) {
		n1Home := filepath.Join(t.TempDir(), "n1-home")
		workDir := t.TempDir()
		isolateToolchainEnv(t, n1Home, unreachableMirrorURL(t))

		_, _, err := executeCmd(cli.Options{WorkDir: workDir}, "node", "uninstall")
		if err == nil {
			t.Fatal("expected error for 0 args, got nil")
		}
		wantErr := `missing Node.js version (usage: n1 node uninstall <version...>, e.g. "n1 node uninstall 22")`
		if err.Error() != wantErr {
			t.Errorf("error = %q, want %q", err.Error(), wantErr)
		}
	})

	t.Run("uninstalls non-active versions offline and supports rm and remove aliases", func(t *testing.T) {
		n1Home := filepath.Join(t.TempDir(), "n1-home")
		workDir := t.TempDir()
		isolateToolchainEnv(t, n1Home, unreachableMirrorURL(t))

		node18 := seedInstalledNode(t, n1Home, "18.20.4")
		node20 := seedInstalledNode(t, n1Home, "20.18.0")
		node22 := seedInstalledNode(t, n1Home, "22.11.0")
		dir18 := filepath.Dir(filepath.Dir(node18))
		dir20 := filepath.Dir(filepath.Dir(node20))
		dir22 := filepath.Dir(filepath.Dir(node22))
		if runtime.GOOS == "windows" {
			dir18 = filepath.Dir(node18)
			dir20 = filepath.Dir(node20)
			dir22 = filepath.Dir(node22)
		}

		// Uninstall exact version via `n1 node uninstall`.
		out1, err1, err := executeCmd(cli.Options{WorkDir: workDir}, "node", "uninstall", "18.20.4")
		if err != nil {
			t.Fatalf("n1 node uninstall 18.20.4 failed: %v (stderr: %q)", err, err1)
		}
		if err1 != "" {
			t.Errorf("expected empty stderr, got %q", err1)
		}
		if out1 != "Uninstalled Node.js v18.20.4\n" {
			t.Errorf("stdout = %q, want %q", out1, "Uninstalled Node.js v18.20.4\n")
		}
		if _, statErr := os.Stat(dir18); !errors.Is(statErr, os.ErrNotExist) {
			t.Errorf("expected %s to be deleted, stat err: %v", dir18, statErr)
		}

		// Alias `rm` with unambiguous partial version `20`.
		out2, err2, err := executeCmd(cli.Options{WorkDir: workDir}, "node", "rm", "20")
		if err != nil {
			t.Fatalf("n1 node rm 20 failed: %v (stderr: %q)", err, err2)
		}
		if out2 != "Uninstalled Node.js v20.18.0\n" {
			t.Errorf("stdout = %q, want %q", out2, "Uninstalled Node.js v20.18.0\n")
		}
		if _, statErr := os.Stat(dir20); !errors.Is(statErr, os.ErrNotExist) {
			t.Errorf("expected %s to be deleted, stat err: %v", dir20, statErr)
		}

		// Alias `remove` with exact version.
		out3, err3, err := executeCmd(cli.Options{WorkDir: workDir}, "node", "remove", "22.11.0")
		if err != nil {
			t.Fatalf("n1 node remove 22.11.0 failed: %v (stderr: %q)", err, err3)
		}
		if out3 != "Uninstalled Node.js v22.11.0\n" {
			t.Errorf("stdout = %q, want %q", out3, "Uninstalled Node.js v22.11.0\n")
		}
		if _, statErr := os.Stat(dir22); !errors.Is(statErr, os.ErrNotExist) {
			t.Errorf("expected %s to be deleted, stat err: %v", dir22, statErr)
		}
	})

	t.Run("protects active and global default versions without --force, removes with --force/-f and warns on stderr", func(t *testing.T) {
		n1Home := filepath.Join(t.TempDir(), "n1-home")
		workDir := t.TempDir()
		isolateToolchainEnv(t, n1Home, unreachableMirrorURL(t))

		node20 := seedInstalledNode(t, n1Home, "20.18.0")
		node22 := seedInstalledNode(t, n1Home, "22.11.0")

		// Pin 22.11.0 in .node-version and set 20.18.0 as global default.
		if err := os.WriteFile(filepath.Join(workDir, ".node-version"), []byte("22.11.0\n"), 0o644); err != nil {
			t.Fatalf("write .node-version: %v", err)
		}
		defaultFile := filepath.Join(n1Home, "default-version")
		if err := os.WriteFile(defaultFile, []byte("20.18.0\n"), 0o644); err != nil {
			t.Fatalf("write default-version: %v", err)
		}

		// Active project version is protected without --force.
		_, _, err := executeCmd(cli.Options{WorkDir: workDir}, "node", "uninstall", "22.11.0")
		if !errors.Is(err, toolchain.ErrVersionProtected) {
			t.Fatalf("expected ErrVersionProtected for active 22.11.0, got %v", err)
		}
		if !strings.Contains(err.Error(), "--force") {
			t.Errorf("expected protection error to suggest --force, got %q", err.Error())
		}
		if _, statErr := os.Stat(node22); statErr != nil {
			t.Errorf("expected protected active 22.11.0 to remain installed: %v", statErr)
		}

		// Global default is protected without --force.
		_, _, err = executeCmd(cli.Options{WorkDir: workDir}, "node", "uninstall", "20.18.0")
		if !errors.Is(err, toolchain.ErrVersionProtected) {
			t.Fatalf("expected ErrVersionProtected for global default 20.18.0, got %v", err)
		}
		if !strings.Contains(err.Error(), "global default") {
			t.Errorf("expected protection error to mention global default, got %q", err.Error())
		}
		if _, statErr := os.Stat(node20); statErr != nil {
			t.Errorf("expected protected global default 20.18.0 to remain installed: %v", statErr)
		}

		// `-f` forces uninstall of active project version (not global default -> no default warning).
		outActive, errActive, err := executeCmd(cli.Options{WorkDir: workDir}, "node", "uninstall", "-f", "22.11.0")
		if err != nil {
			t.Fatalf("n1 node uninstall -f 22.11.0 failed: %v (stderr: %q)", err, errActive)
		}
		if outActive != "Uninstalled Node.js v22.11.0\n" {
			t.Errorf("stdout = %q, want %q", outActive, "Uninstalled Node.js v22.11.0\n")
		}
		if errActive != "" {
			t.Errorf("expected empty stderr when uninstalling non-default active version, got %q", errActive)
		}
		if _, statErr := os.Stat(node22); !errors.Is(statErr, os.ErrNotExist) {
			t.Errorf("expected 22.11.0 to be removed after -f, stat err: %v", statErr)
		}

		// `--force` removes global default, warns on stderr, and preserves default-version file.
		outDef, errDef, err := executeCmd(cli.Options{WorkDir: workDir}, "node", "uninstall", "--force", "20.18.0")
		if err != nil {
			t.Fatalf("n1 node uninstall --force 20.18.0 failed: %v (stderr: %q)", err, errDef)
		}
		if outDef != "Uninstalled Node.js v20.18.0\n" {
			t.Errorf("stdout = %q, want %q", outDef, "Uninstalled Node.js v20.18.0\n")
		}
		wantWarn := "Warning: removed global default Node.js v20.18.0; run \"n1 node use -g <version>\" to set a new default\n"
		if errDef != wantWarn {
			t.Errorf("stderr = %q, want %q", errDef, wantWarn)
		}
		if _, statErr := os.Stat(node20); !errors.Is(statErr, os.ErrNotExist) {
			t.Errorf("expected 20.18.0 to be removed after --force, stat err: %v", statErr)
		}
		rawDefault, readErr := os.ReadFile(defaultFile)
		if readErr != nil {
			t.Fatalf("expected default-version file to be preserved: %v", readErr)
		}
		if string(rawDefault) != "20.18.0\n" {
			t.Errorf("default-version content = %q, want %q", string(rawDefault), "20.18.0\n")
		}
	})

	t.Run("ambiguous partial version and not-installed errors", func(t *testing.T) {
		n1Home := filepath.Join(t.TempDir(), "n1-home")
		workDir := t.TempDir()
		isolateToolchainEnv(t, n1Home, unreachableMirrorURL(t))

		node2210 := seedInstalledNode(t, n1Home, "22.10.0")
		node2211 := seedInstalledNode(t, n1Home, "22.11.0")

		_, _, err := executeCmd(cli.Options{WorkDir: workDir}, "node", "uninstall", "22")
		if !errors.Is(err, toolchain.ErrAmbiguousVersion) {
			t.Fatalf("expected ErrAmbiguousVersion for partial '22', got %v", err)
		}
		if !strings.Contains(err.Error(), "v22.10.0") || !strings.Contains(err.Error(), "v22.11.0") {
			t.Errorf("expected ambiguous error to list both candidates, got %q", err.Error())
		}
		if _, statErr := os.Stat(node2210); statErr != nil {
			t.Errorf("expected 22.10.0 to remain installed after ambiguous error: %v", statErr)
		}
		if _, statErr := os.Stat(node2211); statErr != nil {
			t.Errorf("expected 22.11.0 to remain installed after ambiguous error: %v", statErr)
		}

		_, _, errNotFound := executeCmd(cli.Options{WorkDir: workDir}, "node", "uninstall", "99.99.99")
		if !errors.Is(errNotFound, toolchain.ErrVersionNotInstalled) {
			t.Errorf("expected ErrVersionNotInstalled for 99.99.99, got %v", errNotFound)
		}
	})

	t.Run("uninstalls multiple versions in a single invocation with deduplication", func(t *testing.T) {
		n1Home := filepath.Join(t.TempDir(), "n1-home")
		workDir := t.TempDir()
		isolateToolchainEnv(t, n1Home, unreachableMirrorURL(t))

		node18 := seedInstalledNode(t, n1Home, "18.20.4")
		node20 := seedInstalledNode(t, n1Home, "20.18.0")

		stdout, stderr, err := executeCmd(cli.Options{WorkDir: workDir}, "node", "uninstall", "18", "20.18.0", "18.20.4")
		if err != nil {
			t.Fatalf("multi uninstall failed: %v (stderr: %q)", err, stderr)
		}
		if stderr != "" {
			t.Errorf("expected empty stderr, got %q", stderr)
		}
		wantStdout := "Uninstalled Node.js v18.20.4\nUninstalled Node.js v20.18.0\n"
		if stdout != wantStdout {
			t.Errorf("stdout = %q, want %q", stdout, wantStdout)
		}
		if _, statErr := os.Stat(node18); !errors.Is(statErr, os.ErrNotExist) {
			t.Errorf("expected 18.20.4 to be deleted, stat err: %v", statErr)
		}
		if _, statErr := os.Stat(node20); !errors.Is(statErr, os.ErrNotExist) {
			t.Errorf("expected 20.18.0 to be deleted, stat err: %v", statErr)
		}
	})

	t.Run("n1 node --help lists uninstall subcommand", func(t *testing.T) {
		stdout, stderr, err := executeCmd(cli.Options{}, "node", "--help")
		if err != nil {
			t.Fatalf("n1 node --help failed: %v (stderr: %q)", err, stderr)
		}
		if !strings.Contains(stdout, "uninstall") {
			t.Errorf("expected n1 node --help to list uninstall; got:\n%s", stdout)
		}
	})
}

type wave5MockPkgVersion struct {
	Version              string
	Dependencies         map[string]string
	OptionalDependencies map[string]string
	OS                   []string
	CPU                  []string
	Libc                 []string
	Bin                  any
	Files                map[string]string
}

type wave5MockPkgEntry struct {
	DistTags map[string]string
	Versions map[string]wave5MockPkgVersion
}

type wave5MockNPMRegistry struct {
	server   *httptest.Server
	mu       sync.RWMutex
	packages map[string]wave5MockPkgEntry
	tarballs map[string]cliMockTarball

	metaHits        atomic.Int64
	versionMetaHits atomic.Int64
	tarballHits     atomic.Int64
}

func newWave5MockNPMRegistry(t *testing.T, pkgs map[string]wave5MockPkgEntry) *wave5MockNPMRegistry {
	t.Helper()

	r := &wave5MockNPMRegistry{
		packages: make(map[string]wave5MockPkgEntry, len(pkgs)),
		tarballs: make(map[string]cliMockTarball),
	}

	for name, entry := range pkgs {
		r.packages[name] = entry
		for ver, spec := range entry.Versions {
			v := spec.Version
			if v == "" {
				v = ver
			}
			tgz := buildCLIPkgTarball(t, name, v, spec.Files)
			sum := sha512.Sum512(tgz)
			r.tarballs[name+"@"+v] = cliMockTarball{
				bytes:     tgz,
				integrity: "sha512-" + base64.StdEncoding.EncodeToString(sum[:]),
			}
		}
	}

	r.server = httptest.NewUnstartedServer(http.HandlerFunc(r.handleHTTP))
	r.server.Start()
	t.Cleanup(r.server.Close)
	return r
}

func (r *wave5MockNPMRegistry) resetCounts() {
	r.metaHits.Store(0)
	r.versionMetaHits.Store(0)
	r.tarballHits.Store(0)
}

func (r *wave5MockNPMRegistry) tarballInfo(name, version string) (string, string) {
	r.mu.RLock()
	tb := r.tarballs[name+"@"+version]
	r.mu.RUnlock()
	tarballURL := fmt.Sprintf("%s/tarballs/%s/%s.tgz", r.server.URL, config.EncodePackageName(name), version)
	return tarballURL, tb.integrity
}

func (r *wave5MockNPMRegistry) handleHTTP(w http.ResponseWriter, req *http.Request) {
	if strings.HasPrefix(req.URL.Path, "/tarballs/") {
		r.tarballHits.Add(1)
		trimmed := strings.TrimPrefix(req.URL.Path, "/tarballs/")
		idx := strings.LastIndex(trimmed, "/")
		if idx <= 0 {
			http.NotFound(w, req)
			return
		}
		encodedName := trimmed[:idx]
		fileName := trimmed[idx+1:]
		if !strings.HasSuffix(fileName, ".tgz") {
			http.NotFound(w, req)
			return
		}
		pkgName := config.DecodePackageName(encodedName)
		ver := strings.TrimSuffix(fileName, ".tgz")

		r.mu.RLock()
		tb, ok := r.tarballs[pkgName+"@"+ver]
		r.mu.RUnlock()
		if !ok {
			http.NotFound(w, req)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = w.Write(tb.bytes)
		return
	}

	if gotAccept := req.Header.Get("Accept"); gotAccept != registry.AbbreviatedAcceptHeader {
		http.Error(w, fmt.Sprintf("unexpected Accept header %q", gotAccept), http.StatusBadRequest)
		return
	}

	type rawDist struct {
		Tarball   string `json:"tarball"`
		Integrity string `json:"integrity"`
	}
	type rawVersion struct {
		Name                 string            `json:"name"`
		Version              string            `json:"version"`
		Dependencies         map[string]string `json:"dependencies,omitempty"`
		OptionalDependencies map[string]string `json:"optionalDependencies,omitempty"`
		OS                   []string          `json:"os,omitempty"`
		CPU                  []string          `json:"cpu,omitempty"`
		Libc                 []string          `json:"libc,omitempty"`
		Bin                  any               `json:"bin,omitempty"`
		Dist                 rawDist           `json:"dist"`
	}

	escaped := strings.TrimPrefix(req.URL.EscapedPath(), "/")
	segments := strings.Split(escaped, "/")

	// Version-specific manifest: GET /<encoded-pkg>/<version>
	if len(segments) == 2 {
		r.versionMetaHits.Add(1)
		pkgName, err1 := url.PathUnescape(segments[0])
		ver, err2 := url.PathUnescape(segments[1])
		if err1 != nil || err2 != nil {
			http.NotFound(w, req)
			return
		}

		r.mu.RLock()
		entry, ok := r.packages[pkgName]
		if !ok {
			r.mu.RUnlock()
			http.NotFound(w, req)
			return
		}
		spec, ok := entry.Versions[ver]
		if !ok {
			r.mu.RUnlock()
			http.NotFound(w, req)
			return
		}
		v := spec.Version
		if v == "" {
			v = ver
		}
		tb := r.tarballs[pkgName+"@"+v]
		r.mu.RUnlock()

		tarballURL := fmt.Sprintf("%s/tarballs/%s/%s.tgz", r.server.URL, config.EncodePackageName(pkgName), v)
		payload, err := json.Marshal(rawVersion{
			Name:                 pkgName,
			Version:              v,
			Dependencies:         spec.Dependencies,
			OptionalDependencies: spec.OptionalDependencies,
			OS:                   spec.OS,
			CPU:                  spec.CPU,
			Libc:                 spec.Libc,
			Bin:                  spec.Bin,
			Dist: rawDist{
				Tarball:   tarballURL,
				Integrity: tb.integrity,
			},
		})
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(payload)
		return
	}

	// Package packument: GET /<encoded-pkg>
	r.metaHits.Add(1)
	pkgName, err := url.PathUnescape(escaped)
	if err != nil {
		http.NotFound(w, req)
		return
	}

	r.mu.RLock()
	entry, ok := r.packages[pkgName]
	if !ok {
		r.mu.RUnlock()
		http.NotFound(w, req)
		return
	}

	type rawMeta struct {
		Name     string                `json:"name"`
		DistTags map[string]string     `json:"dist-tags,omitempty"`
		Versions map[string]rawVersion `json:"versions"`
	}

	meta := rawMeta{
		Name:     pkgName,
		DistTags: entry.DistTags,
		Versions: make(map[string]rawVersion, len(entry.Versions)),
	}
	for ver, spec := range entry.Versions {
		v := spec.Version
		if v == "" {
			v = ver
		}
		tb := r.tarballs[pkgName+"@"+v]
		tarballURL := fmt.Sprintf("%s/tarballs/%s/%s.tgz", r.server.URL, config.EncodePackageName(pkgName), v)
		// Match real npm packument behavior: os/cpu/optionalDependencies are present,
		// while libc is served via the version-specific manifest endpoint.
		meta.Versions[v] = rawVersion{
			Name:                 pkgName,
			Version:              v,
			Dependencies:         spec.Dependencies,
			OptionalDependencies: spec.OptionalDependencies,
			OS:                   spec.OS,
			CPU:                  spec.CPU,
			Bin:                  spec.Bin,
			Dist: rawDist{
				Tarball:   tarballURL,
				Integrity: tb.integrity,
			},
		}
	}
	r.mu.RUnlock()

	payload, err := json.Marshal(meta)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("ETag", fmt.Sprintf(`"wave5-%s"`, config.EncodePackageName(pkgName)))
	_, _ = w.Write(payload)
}

func currentHostOS() string {
	return platform.FromGo(runtime.GOOS, runtime.GOARCH, "").OS
}

func oppositeHostOS() string {
	if runtime.GOOS == "darwin" {
		return "win32"
	}
	return "darwin"
}

func TestListOptionalDependencies(t *testing.T) {
	hostOS := currentHostOS()
	otherOS := oppositeHostOS()

	t.Run("renders OptionalDependencies after DevDependencies and filters incompatible host entries", func(t *testing.T) {
		n1Home := filepath.Join(t.TempDir(), "n1-home")
		projDir := t.TempDir()
		isolateFullCLIEnv(t, n1Home, "http://127.0.0.1:1", "http://127.0.0.1:1")

		if err := project.WritePackageJSON(projDir, &project.PackageJSON{
			Name:    "opt-list-app",
			Version: "1.0.0",
			Dependencies: map[string]string{
				"dep-a": "^1.0.0",
			},
			DevDependencies: map[string]string{
				"dev-b": "^2.0.0",
			},
			OptionalDependencies: map[string]string{
				"opt-compat":     "^1.0.0",
				"opt-incompat":   "^3.0.0",
				"opt-universal":  "^1.2.0",
				"opt-unresolved": "^4.0.0",
			},
		}); err != nil {
			t.Fatalf("write package.json: %v", err)
		}

		lf := &lockfile.Lockfile{
			LockfileVersion: lockfile.CurrentVersion,
			Root: lockfile.Root{
				Name: "opt-list-app",
				Dependencies: map[string]string{
					"dep-a": "^1.0.0",
				},
				DevDependencies: map[string]string{
					"dev-b": "^2.0.0",
				},
				OptionalDependencies: map[string]string{
					"opt-compat":     "^1.0.0",
					"opt-incompat":   "^3.0.0",
					"opt-universal":  "^1.2.0",
					"opt-unresolved": "^4.0.0",
				},
				Resolved: map[string]string{
					"dep-a":         "1.0.0",
					"dev-b":         "2.0.0",
					"opt-compat":    "1.0.0",
					"opt-incompat":  "3.0.0",
					"opt-universal": "1.2.0",
				},
			},
			Packages: []lockfile.Package{
				{
					Name:      "dep-a",
					Version:   "1.0.0",
					Resolved:  "https://example.invalid/dep-a-1.0.0.tgz",
					Integrity: "sha512-depa",
				},
				{
					Name:      "dev-b",
					Version:   "2.0.0",
					Resolved:  "https://example.invalid/dev-b-2.0.0.tgz",
					Integrity: "sha512-devb",
				},
				{
					Name:      "opt-compat",
					Version:   "1.0.0",
					Resolved:  "https://example.invalid/opt-compat-1.0.0.tgz",
					Integrity: "sha512-optcompat",
					Optional:  true,
					OS:        []string{hostOS},
				},
				{
					Name:      "opt-incompat",
					Version:   "3.0.0",
					Resolved:  "https://example.invalid/opt-incompat-3.0.0.tgz",
					Integrity: "sha512-optincompat",
					Optional:  true,
					OS:        []string{otherOS},
				},
				{
					Name:      "opt-universal",
					Version:   "1.2.0",
					Resolved:  "https://example.invalid/opt-universal-1.2.0.tgz",
					Integrity: "sha512-optuniv",
					Optional:  true,
				},
			},
		}
		if err := lockfile.Write(projDir, lf); err != nil {
			t.Fatalf("write v2 n1.lock: %v", err)
		}

		wantStdout := "Dependencies:\n" +
			"  dep-a ^1.0.0 -> 1.0.0\n" +
			"\n" +
			"DevDependencies:\n" +
			"  dev-b ^2.0.0 -> 2.0.0\n" +
			"\n" +
			"OptionalDependencies:\n" +
			"  opt-compat ^1.0.0 -> 1.0.0\n" +
			"  opt-incompat ^3.0.0 (not installed)\n" +
			"  opt-universal ^1.2.0 -> 1.2.0\n" +
			"  opt-unresolved ^4.0.0 (not installed)\n"

		for _, cmdName := range []string{"list", "ls"} {
			stdout, stderr, err := executeCmd(cli.Options{WorkDir: projDir}, cmdName)
			if err != nil {
				t.Fatalf("n1 %s failed: %v (stderr: %q)", cmdName, err, stderr)
			}
			if stderr != "" {
				t.Errorf("expected empty stderr for n1 %s, got %q", cmdName, stderr)
			}
			if stdout != wantStdout {
				t.Errorf("n1 %s stdout =\n%q\nwant:\n%q", cmdName, stdout, wantStdout)
			}
		}
	})

	t.Run("project with only optionalDependencies does not print Dependencies (none)", func(t *testing.T) {
		n1Home := filepath.Join(t.TempDir(), "n1-home")
		projDir := t.TempDir()
		isolateFullCLIEnv(t, n1Home, "http://127.0.0.1:1", "http://127.0.0.1:1")

		if err := project.WritePackageJSON(projDir, &project.PackageJSON{
			Name:    "opt-only-app",
			Version: "1.0.0",
			OptionalDependencies: map[string]string{
				"opt-compat":   "^1.0.0",
				"opt-incompat": "^2.0.0",
			},
		}); err != nil {
			t.Fatalf("write package.json: %v", err)
		}

		// Without n1.lock yet.
		outNoLock, errNoLock, err := executeCmd(cli.Options{WorkDir: projDir}, "list")
		if err != nil {
			t.Fatalf("n1 list without lockfile failed: %v (stderr: %q)", err, errNoLock)
		}
		wantNoLock := "OptionalDependencies:\n" +
			"  opt-compat ^1.0.0 (not installed)\n" +
			"  opt-incompat ^2.0.0 (not installed)\n"
		if outNoLock != wantNoLock {
			t.Errorf("n1 list (no lockfile) stdout =\n%q\nwant:\n%q", outNoLock, wantNoLock)
		}
		if strings.HasPrefix(outNoLock, "Dependencies:") || strings.Contains(outNoLock, "(none)") {
			t.Errorf("unexpected Dependencies (none) output for optional-only project: %q", outNoLock)
		}

		// With v2 n1.lock containing both resolved optional entries.
		lf := &lockfile.Lockfile{
			LockfileVersion: lockfile.CurrentVersion,
			Root: lockfile.Root{
				Name: "opt-only-app",
				OptionalDependencies: map[string]string{
					"opt-compat":   "^1.0.0",
					"opt-incompat": "^2.0.0",
				},
				Resolved: map[string]string{
					"opt-compat":   "1.0.0",
					"opt-incompat": "2.0.0",
				},
			},
			Packages: []lockfile.Package{
				{
					Name:      "opt-compat",
					Version:   "1.0.0",
					Resolved:  "https://example.invalid/opt-compat-1.0.0.tgz",
					Integrity: "sha512-optcompat",
					Optional:  true,
					OS:        []string{hostOS},
				},
				{
					Name:      "opt-incompat",
					Version:   "2.0.0",
					Resolved:  "https://example.invalid/opt-incompat-2.0.0.tgz",
					Integrity: "sha512-optincompat",
					Optional:  true,
					OS:        []string{otherOS},
				},
			},
		}
		if err := lockfile.Write(projDir, lf); err != nil {
			t.Fatalf("write v2 n1.lock: %v", err)
		}

		wantWithLock := "OptionalDependencies:\n" +
			"  opt-compat ^1.0.0 -> 1.0.0\n" +
			"  opt-incompat ^2.0.0 (not installed)\n"

		for _, cmdName := range []string{"list", "ls"} {
			stdout, stderr, err := executeCmd(cli.Options{WorkDir: projDir}, cmdName)
			if err != nil {
				t.Fatalf("n1 %s failed: %v (stderr: %q)", cmdName, err, stderr)
			}
			if stderr != "" {
				t.Errorf("expected empty stderr for n1 %s, got %q", cmdName, stderr)
			}
			if stdout != wantWithLock {
				t.Errorf("n1 %s stdout =\n%q\nwant:\n%q", cmdName, stdout, wantWithLock)
			}
		}
	})

	t.Run("end-to-end n1 install followed by n1 list reflects host-filtered root optionals", func(t *testing.T) {
		reg := newWave5MockNPMRegistry(t, map[string]wave5MockPkgEntry{
			"opt-host": {
				DistTags: map[string]string{"latest": "1.0.0"},
				Versions: map[string]wave5MockPkgVersion{
					"1.0.0": {
						Version: "1.0.0",
						OS:      []string{hostOS},
						Files:   map[string]string{"index.js": "module.exports = 'host';\n"},
					},
				},
			},
			"opt-other": {
				DistTags: map[string]string{"latest": "1.0.0"},
				Versions: map[string]wave5MockPkgVersion{
					"1.0.0": {
						Version: "1.0.0",
						OS:      []string{otherOS},
						Files:   map[string]string{"index.js": "module.exports = 'other';\n"},
					},
				},
			},
		})

		n1Home := filepath.Join(t.TempDir(), "n1-home")
		projDir := t.TempDir()
		isolateFullCLIEnv(t, n1Home, "http://127.0.0.1:1", reg.server.URL)

		if err := project.WritePackageJSON(projDir, &project.PackageJSON{
			Name:    "e2e-opt-list",
			Version: "1.0.0",
			OptionalDependencies: map[string]string{
				"opt-host":  "1.0.0",
				"opt-other": "1.0.0",
			},
		}); err != nil {
			t.Fatalf("write package.json: %v", err)
		}

		installOut, installErr, err := executeCmd(cli.Options{WorkDir: projDir}, "install")
		if err != nil {
			t.Fatalf("n1 install failed: %v (stderr: %q)", err, installErr)
		}
		if installOut != "Installed 1 packages\n" {
			t.Errorf("n1 install stdout = %q, want %q", installOut, "Installed 1 packages\n")
		}
		if reg.tarballHits.Load() != 1 {
			t.Errorf("tarballHits = %d, want 1 (only host-compatible optional downloaded)", reg.tarballHits.Load())
		}
		if _, err := os.Stat(filepath.Join(projDir, "node_modules", "opt-host", "index.js")); err != nil {
			t.Errorf("expected opt-host to be installed: %v", err)
		}
		if _, err := os.Stat(filepath.Join(projDir, "node_modules", "opt-other")); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("expected opt-other not to be installed, stat err: %v", err)
		}

		listOut, listErr, err := executeCmd(cli.Options{WorkDir: projDir}, "list")
		if err != nil {
			t.Fatalf("n1 list failed: %v (stderr: %q)", err, listErr)
		}
		if listErr != "" {
			t.Errorf("expected empty stderr for n1 list, got %q", listErr)
		}
		wantList := "OptionalDependencies:\n" +
			"  opt-host 1.0.0 -> 1.0.0\n" +
			"  opt-other 1.0.0 (not installed)\n"
		if listOut != wantList {
			t.Errorf("n1 list stdout =\n%q\nwant:\n%q", listOut, wantList)
		}
	})
}

func TestInstallLegacyV1LockfileMigration(t *testing.T) {
	hostOS := currentHostOS()
	otherOS := oppositeHostOS()

	reg := newWave5MockNPMRegistry(t, map[string]wave5MockPkgEntry{
		"app-core": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]wave5MockPkgVersion{
				"1.0.0": {
					Version: "1.0.0",
					OptionalDependencies: map[string]string{
						"native-compat": "1.0.0",
						"native-other":  "1.0.0",
					},
					Files: map[string]string{"index.js": "module.exports = 'core';\n"},
				},
			},
		},
		"native-compat": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]wave5MockPkgVersion{
				"1.0.0": {
					Version: "1.0.0",
					OS:      []string{hostOS},
					Files:   map[string]string{"index.js": "module.exports = 'compat';\n"},
				},
			},
		},
		"native-other": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]wave5MockPkgVersion{
				"1.0.0": {
					Version: "1.0.0",
					OS:      []string{otherOS},
					Files:   map[string]string{"index.js": "module.exports = 'other';\n"},
				},
			},
		},
	})

	n1Home := filepath.Join(t.TempDir(), "n1-home")
	projDir := t.TempDir()
	isolateFullCLIEnv(t, n1Home, "http://127.0.0.1:1", reg.server.URL)

	if err := project.WritePackageJSON(projDir, &project.PackageJSON{
		Name:    "v1-migration-app",
		Version: "1.0.0",
		Dependencies: map[string]string{
			"app-core": "^1.0.0",
		},
	}); err != nil {
		t.Fatalf("write package.json: %v", err)
	}

	coreURL, coreIntegrity := reg.tarballInfo("app-core", "1.0.0")
	v1LockContent := fmt.Sprintf(`lockfile_version = 1

[root]
name = "v1-migration-app"

[root.dependencies]
app-core = "^1.0.0"

[root.resolved]
app-core = "1.0.0"

[[packages]]
name = "app-core"
version = "1.0.0"
resolved = %q
integrity = %q
`, coreURL, coreIntegrity)
	lockPath := filepath.Join(projDir, lockfile.LockfileName)
	if err := os.WriteFile(lockPath, []byte(v1LockContent), 0o644); err != nil {
		t.Fatalf("write legacy v1 n1.lock: %v", err)
	}

	// 1. `n1 install --frozen-lockfile` on v1 lockfile fails with guidance mentioning `n1 install`.
	_, _, frozenErr := executeCmd(cli.Options{WorkDir: projDir}, "install", "--frozen-lockfile")
	if !errors.Is(frozenErr, pkgmgr.ErrFrozenLockfile) {
		t.Fatalf("expected ErrFrozenLockfile for v1 n1.lock with --frozen-lockfile, got %v", frozenErr)
	}
	if !errors.Is(frozenErr, lockfile.ErrUnsupportedVersion) {
		t.Errorf("expected frozen v1 error to wrap lockfile.ErrUnsupportedVersion, got %v", frozenErr)
	}
	if !strings.Contains(frozenErr.Error(), "n1 install") {
		t.Errorf("expected frozen v1 error to include guidance mentioning \"n1 install\", got %q", frozenErr.Error())
	}
	if reg.metaHits.Load() != 0 || reg.versionMetaHits.Load() != 0 || reg.tarballHits.Load() != 0 {
		t.Errorf("expected 0 registry hits on frozen v1 failure, got meta=%d versionMeta=%d tarball=%d",
			reg.metaHits.Load(), reg.versionMetaHits.Load(), reg.tarballHits.Load())
	}
	rawAfterFrozen, err := os.ReadFile(lockPath)
	if err != nil {
		t.Fatalf("read n1.lock after frozen failure: %v", err)
	}
	if string(rawAfterFrozen) != v1LockContent {
		t.Errorf("expected v1 n1.lock to remain untouched after --frozen-lockfile failure")
	}

	// 2. `n1 install` migrates v1 -> v2, emits migration notice once on stderr, and installs host optional.
	installOut, installErr, err := executeCmd(cli.Options{WorkDir: projDir}, "install")
	if err != nil {
		t.Fatalf("n1 install migration from v1 failed: %v (stderr: %q)", err, installErr)
	}
	if installOut != "Installed 2 packages\n" {
		t.Errorf("n1 install stdout = %q, want %q", installOut, "Installed 2 packages\n")
	}
	const wantNotice = "n1.lock uses version 1 (current is 3); re-resolving dependencies..."
	if gotCount := strings.Count(installErr, wantNotice); gotCount != 1 {
		t.Errorf("expected v1 migration notice exactly once on stderr, got count=%d in stderr:\n%s", gotCount, installErr)
	}

	lf, err := lockfile.Read(projDir)
	if err != nil {
		t.Fatalf("read regenerated v2 n1.lock: %v", err)
	}
	if lf.LockfileVersion != lockfile.CurrentVersion {
		t.Errorf("regenerated lockfile_version = %d, want %d", lf.LockfileVersion, lockfile.CurrentVersion)
	}
	if len(lf.Packages) != 3 {
		t.Errorf("regenerated lockfile package count = %d, want 3 (app-core + both platform optionals)", len(lf.Packages))
	}
	if _, err := os.Stat(filepath.Join(projDir, "node_modules", "native-compat", "index.js")); err != nil {
		t.Errorf("expected host-compatible optional native-compat to be installed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(projDir, "node_modules", "native-other")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("expected host-incompatible optional native-other not to be installed, stat err: %v", err)
	}

	// 3. Subsequent `n1 install --frozen-lockfile` succeeds with no migration notice.
	reg.resetCounts()
	frozenOut2, frozenErr2, err := executeCmd(cli.Options{WorkDir: projDir}, "install", "--frozen-lockfile")
	if err != nil {
		t.Fatalf("n1 install --frozen-lockfile after migration failed: %v (stderr: %q)", err, frozenErr2)
	}
	if frozenOut2 != "Installed 2 packages (from n1.lock)\n" {
		t.Errorf("post-migration frozen stdout = %q, want %q", frozenOut2, "Installed 2 packages (from n1.lock)\n")
	}
	if strings.Contains(frozenErr2, wantNotice) {
		t.Errorf("unexpected v1 migration notice after v2 regeneration: %q", frozenErr2)
	}
}

func TestAddRemovePreservesPackageJSONKeysAndOptionalDependencies(t *testing.T) {
	reg := newWave5MockNPMRegistry(t, map[string]wave5MockPkgEntry{
		"regular-pkg": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]wave5MockPkgVersion{
				"1.0.0": {
					Version: "1.0.0",
					Files:   map[string]string{"index.js": "module.exports = 'regular';\n"},
				},
			},
		},
		"opt-promote": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]wave5MockPkgVersion{
				"1.0.0": {
					Version: "1.0.0",
					Files:   map[string]string{"index.js": "module.exports = 'opt-promote';\n"},
				},
			},
		},
		"opt-dev": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]wave5MockPkgVersion{
				"1.0.0": {
					Version: "1.0.0",
					Files:   map[string]string{"index.js": "module.exports = 'opt-dev';\n"},
				},
			},
		},
		"opt-remove": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]wave5MockPkgVersion{
				"1.0.0": {
					Version: "1.0.0",
					Files:   map[string]string{"index.js": "module.exports = 'opt-remove';\n"},
				},
			},
		},
		"opt-keep": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]wave5MockPkgVersion{
				"1.0.0": {
					Version: "1.0.0",
					Files:   map[string]string{"index.js": "module.exports = 'opt-keep';\n"},
				},
			},
		},
		"react": {
			DistTags: map[string]string{"latest": "18.3.1"},
			Versions: map[string]wave5MockPkgVersion{
				"18.3.1": {
					Version: "18.3.1",
					Files:   map[string]string{"index.js": "module.exports = 'react';\n"},
				},
			},
		},
	})

	n1Home := filepath.Join(t.TempDir(), "n1-home")
	projDir := t.TempDir()
	isolateFullCLIEnv(t, n1Home, "http://127.0.0.1:1", reg.server.URL)

	initialPkgJSON := `{
  "name": "preserve-keys-app",
  "version": "1.0.0",
  "type": "module",
  "exports": {
    ".": "./dist/index.js",
    "./utils": "./dist/utils.js"
  },
  "peerDependencies": {
    "react": "^18.0.0"
  },
  "optionalDependencies": {
    "opt-promote": "^1.0.0",
    "opt-dev": "^1.0.0",
    "opt-remove": "^1.0.0",
    "opt-keep": "^1.0.0"
  }
}
`
	pkgJSONPath := filepath.Join(projDir, project.PackageJSONFile)
	if err := os.WriteFile(pkgJSONPath, []byte(initialPkgJSON), 0o644); err != nil {
		t.Fatalf("write initial package.json: %v", err)
	}

	assertPreservedUnknownKeys := func(t *testing.T, phase string) {
		t.Helper()
		raw, err := os.ReadFile(pkgJSONPath)
		if err != nil {
			t.Fatalf("[%s] read package.json: %v", phase, err)
		}
		var doc map[string]any
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatalf("[%s] unmarshal raw package.json: %v", phase, err)
		}
		if gotType, ok := doc["type"].(string); !ok || gotType != "module" {
			t.Errorf("[%s] package.json type = %#v, want \"module\"", phase, doc["type"])
		}
		exportsMap, ok := doc["exports"].(map[string]any)
		if !ok || exportsMap["."] != "./dist/index.js" || exportsMap["./utils"] != "./dist/utils.js" {
			t.Errorf("[%s] package.json exports = %#v, want preserved exports map", phase, doc["exports"])
		}
		peerMap, ok := doc["peerDependencies"].(map[string]any)
		if !ok || peerMap["react"] != "^18.0.0" {
			t.Errorf("[%s] package.json peerDependencies = %#v, want react=^18.0.0", phase, doc["peerDependencies"])
		}
	}

	// 1. `n1 add regular-pkg` preserves unknown keys and all optionalDependencies.
	// Root non-optional peerDependency "react" is auto-resolved (6 packages total) without being added to dependencies.
	addOut1, addErr1, err := executeCmd(cli.Options{WorkDir: projDir}, "add", "regular-pkg")
	if err != nil {
		t.Fatalf("n1 add regular-pkg failed: %v (stderr: %q)", err, addErr1)
	}
	if addOut1 != "Added regular-pkg@^1.0.0 (6 packages)\n" {
		t.Errorf("n1 add regular-pkg stdout = %q, want %q", addOut1, "Added regular-pkg@^1.0.0 (6 packages)\n")
	}
	assertPreservedUnknownKeys(t, "after add regular-pkg")
	if _, statErr := os.Stat(filepath.Join(projDir, "node_modules", "react", "index.js")); statErr != nil {
		t.Errorf("expected root peerDependency react to be auto-installed in node_modules: %v", statErr)
	}
	pkgAfterAdd1, err := project.ReadPackageJSON(projDir)
	if err != nil {
		t.Fatalf("read package.json after add regular-pkg: %v", err)
	}
	if _, inDeps := pkgAfterAdd1.Dependencies["react"]; inDeps {
		t.Errorf("expected auto-resolved peerDependency react NOT to be written into package.json dependencies")
	}

	// 2. `n1 add opt-promote` moves opt-promote from optionalDependencies to dependencies.
	addOut2, addErr2, err := executeCmd(cli.Options{WorkDir: projDir}, "add", "opt-promote")
	if err != nil {
		t.Fatalf("n1 add opt-promote failed: %v (stderr: %q)", err, addErr2)
	}
	if addOut2 != "Added opt-promote@^1.0.0 (6 packages)\n" {
		t.Errorf("n1 add opt-promote stdout = %q, want %q", addOut2, "Added opt-promote@^1.0.0 (6 packages)\n")
	}
	assertPreservedUnknownKeys(t, "after add opt-promote")

	pkgAfterPromote, err := project.ReadPackageJSON(projDir)
	if err != nil {
		t.Fatalf("read package.json after promote: %v", err)
	}
	if pkgAfterPromote.Dependencies["opt-promote"] != "^1.0.0" {
		t.Errorf("expected opt-promote in dependencies, got %v", pkgAfterPromote.Dependencies)
	}
	if _, stillOpt := pkgAfterPromote.OptionalDependencies["opt-promote"]; stillOpt {
		t.Errorf("expected opt-promote to be removed from optionalDependencies, got %v", pkgAfterPromote.OptionalDependencies)
	}

	// 3. `n1 add -D opt-dev` moves opt-dev from optionalDependencies to devDependencies.
	addOut3, addErr3, err := executeCmd(cli.Options{WorkDir: projDir}, "add", "-D", "opt-dev")
	if err != nil {
		t.Fatalf("n1 add -D opt-dev failed: %v (stderr: %q)", err, addErr3)
	}
	if addOut3 != "Added opt-dev@^1.0.0 (6 packages)\n" {
		t.Errorf("n1 add -D opt-dev stdout = %q, want %q", addOut3, "Added opt-dev@^1.0.0 (6 packages)\n")
	}
	assertPreservedUnknownKeys(t, "after add -D opt-dev")

	pkgAfterDev, err := project.ReadPackageJSON(projDir)
	if err != nil {
		t.Fatalf("read package.json after add -D: %v", err)
	}
	if pkgAfterDev.DevDependencies["opt-dev"] != "^1.0.0" {
		t.Errorf("expected opt-dev in devDependencies, got %v", pkgAfterDev.DevDependencies)
	}
	if _, stillOpt := pkgAfterDev.OptionalDependencies["opt-dev"]; stillOpt {
		t.Errorf("expected opt-dev to be removed from optionalDependencies, got %v", pkgAfterDev.OptionalDependencies)
	}

	// 4. `n1 remove opt-remove` removes a package listed only in optionalDependencies.
	rmOut1, rmErr1, err := executeCmd(cli.Options{WorkDir: projDir}, "remove", "opt-remove")
	if err != nil {
		t.Fatalf("n1 remove opt-remove failed: %v (stderr: %q)", err, rmErr1)
	}
	if rmOut1 != "Removed opt-remove (5 packages remaining)\n" {
		t.Errorf("n1 remove opt-remove stdout = %q, want %q", rmOut1, "Removed opt-remove (5 packages remaining)\n")
	}
	assertPreservedUnknownKeys(t, "after remove opt-remove")

	pkgAfterRm1, err := project.ReadPackageJSON(projDir)
	if err != nil {
		t.Fatalf("read package.json after remove opt-remove: %v", err)
	}
	if _, exists := pkgAfterRm1.OptionalDependencies["opt-remove"]; exists {
		t.Errorf("expected opt-remove to be removed from optionalDependencies, got %v", pkgAfterRm1.OptionalDependencies)
	}
	if pkgAfterRm1.OptionalDependencies["opt-keep"] != "^1.0.0" {
		t.Errorf("expected opt-keep to remain in optionalDependencies, got %v", pkgAfterRm1.OptionalDependencies)
	}
	if _, statErr := os.Stat(filepath.Join(projDir, "node_modules", "opt-remove")); !errors.Is(statErr, os.ErrNotExist) {
		t.Errorf("expected node_modules/opt-remove to be deleted, stat err: %v", statErr)
	}
	if _, statErr := os.Stat(filepath.Join(projDir, "node_modules", "opt-keep", "index.js")); statErr != nil {
		t.Errorf("expected node_modules/opt-keep to remain installed: %v", statErr)
	}

	// 5. `n1 rm opt-keep` removes the last optionalDependencies entry while preserving unknown keys.
	rmOut2, rmErr2, err := executeCmd(cli.Options{WorkDir: projDir}, "rm", "opt-keep")
	if err != nil {
		t.Fatalf("n1 rm opt-keep failed: %v (stderr: %q)", err, rmErr2)
	}
	if rmOut2 != "Removed opt-keep (4 packages remaining)\n" {
		t.Errorf("n1 rm opt-keep stdout = %q, want %q", rmOut2, "Removed opt-keep (4 packages remaining)\n")
	}
	assertPreservedUnknownKeys(t, "after rm opt-keep")

	pkgAfterRm2, err := project.ReadPackageJSON(projDir)
	if err != nil {
		t.Fatalf("read package.json after rm opt-keep: %v", err)
	}
	if len(pkgAfterRm2.OptionalDependencies) != 0 {
		t.Errorf("expected optionalDependencies to be empty, got %v", pkgAfterRm2.OptionalDependencies)
	}

	// 6. Removing an already-removed optional package returns ErrPackageNotInManifest.
	_, _, rmMissingErr := executeCmd(cli.Options{WorkDir: projDir}, "remove", "opt-keep")
	if !errors.Is(rmMissingErr, pkgmgr.ErrPackageNotInManifest) {
		t.Errorf("expected ErrPackageNotInManifest for removed opt-keep, got %v", rmMissingErr)
	}
	assertPreservedUnknownKeys(t, "after failed remove")
}

func TestInstallInvalidLibcEnvLinux(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("N1_LIBC is only evaluated on Linux")
	}

	reg := newWave5MockNPMRegistry(t, map[string]wave5MockPkgEntry{
		"demo-pkg": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]wave5MockPkgVersion{
				"1.0.0": {
					Version: "1.0.0",
					Files:   map[string]string{"index.js": "module.exports = 'demo';\n"},
				},
			},
		},
	})

	n1Home := filepath.Join(t.TempDir(), "n1-home")
	projDir := t.TempDir()
	isolateFullCLIEnv(t, n1Home, "http://127.0.0.1:1", reg.server.URL)
	t.Setenv(platform.EnvLibc, "invalid")

	if err := project.WritePackageJSON(projDir, &project.PackageJSON{
		Name:    "invalid-libc-app",
		Version: "1.0.0",
		Dependencies: map[string]string{
			"demo-pkg": "^1.0.0",
		},
	}); err != nil {
		t.Fatalf("write package.json: %v", err)
	}

	_, _, err := executeCmd(cli.Options{WorkDir: projDir}, "install")
	if err == nil {
		t.Fatal("expected n1 install to fail with N1_LIBC=invalid, got nil")
	}
	if !errors.Is(err, platform.ErrInvalidLibc) {
		t.Errorf("expected error wrapping platform.ErrInvalidLibc, got %v", err)
	}
	if !strings.Contains(err.Error(), platform.EnvLibc) || !strings.Contains(err.Error(), "invalid") {
		t.Errorf("expected error message to mention %s and invalid value, got %q", platform.EnvLibc, err.Error())
	}
	if reg.metaHits.Load() != 0 || reg.versionMetaHits.Load() != 0 || reg.tarballHits.Load() != 0 {
		t.Errorf("expected 0 registry hits when N1_LIBC is invalid, got meta=%d versionMeta=%d tarball=%d",
			reg.metaHits.Load(), reg.versionMetaHits.Load(), reg.tarballHits.Load())
	}

	// Also verify `n1 list` with root optionalDependencies and a v2 lockfile surfaces ErrInvalidLibc cleanly.
	optProjDir := t.TempDir()
	if err := project.WritePackageJSON(optProjDir, &project.PackageJSON{
		Name:    "invalid-libc-list",
		Version: "1.0.0",
		OptionalDependencies: map[string]string{
			"opt-pkg": "^1.0.0",
		},
	}); err != nil {
		t.Fatalf("write opt package.json: %v", err)
	}
	if err := lockfile.Write(optProjDir, &lockfile.Lockfile{
		LockfileVersion: lockfile.CurrentVersion,
		Root: lockfile.Root{
			Name:                 "invalid-libc-list",
			OptionalDependencies: map[string]string{"opt-pkg": "^1.0.0"},
			Resolved:             map[string]string{"opt-pkg": "1.0.0"},
		},
		Packages: []lockfile.Package{
			{
				Name:      "opt-pkg",
				Version:   "1.0.0",
				Resolved:  "https://example.invalid/opt-pkg-1.0.0.tgz",
				Integrity: "sha512-optpkg",
				Optional:  true,
				OS:        []string{"linux"},
				Libc:      []string{"glibc"},
			},
		},
	}); err != nil {
		t.Fatalf("write opt v2 n1.lock: %v", err)
	}
	_, _, listErr := executeCmd(cli.Options{WorkDir: optProjDir}, "list")
	if !errors.Is(listErr, platform.ErrInvalidLibc) {
		t.Errorf("expected n1 list with N1_LIBC=invalid to wrap platform.ErrInvalidLibc, got %v", listErr)
	}
}
