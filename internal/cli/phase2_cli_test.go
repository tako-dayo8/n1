package cli_test

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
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
	"github.com/tako-dayo8/n1/internal/project"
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
		for _, shimName := range []string{"node", "n1x"} {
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
