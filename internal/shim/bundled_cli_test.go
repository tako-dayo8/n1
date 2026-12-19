package shim_test

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/tako-dayo8/n1/internal/shim"
	"github.com/tako-dayo8/n1/internal/toolchain"
)

type bundledArchiveOptions struct {
	includeCLIJS   bool
	includeUnixBin bool
}

func newBundledNodeMirror(t *testing.T, releases []mockNodeRelease, opts bundledArchiveOptions) *mockNodeMirror {
	t.Helper()

	m := &mockNodeMirror{
		t:        t,
		platform: toolchain.CurrentPlatform(),
		archives: make(map[string][]byte),
		shasums:  make(map[string]string),
	}

	for _, rel := range releases {
		clean := strings.TrimPrefix(strings.TrimSpace(rel.Version), "v")
		if !strings.HasPrefix(rel.Version, "v") {
			rel.Version = "v" + clean
		}
		m.releases = append(m.releases, rel)

		archiveBytes := buildFakeNodeArchiveWithBundledCLI(t, m.platform, clean, opts)
		archiveName, err := m.platform.ArchiveFilename(clean)
		if err != nil {
			t.Fatalf("ArchiveFilename(%q): %v", clean, err)
		}
		sum := sha256.Sum256(archiveBytes)
		m.archives[clean] = archiveBytes
		m.shasums[clean] = fmt.Sprintf("%s  %s\n", hex.EncodeToString(sum[:]), archiveName)
	}

	m.server = httptest.NewUnstartedServer(http.HandlerFunc(m.handleHTTP))
	m.server.Start()
	t.Cleanup(m.server.Close)
	return m
}

func buildFakeNodeArchiveWithBundledCLI(t *testing.T, platform toolchain.Platform, version string, opts bundledArchiveOptions) []byte {
	t.Helper()

	distDir, err := platform.DistDirName(version)
	if err != nil {
		t.Fatalf("DistDirName(%q): %v", version, err)
	}
	ext, err := platform.ArchiveExt()
	if err != nil {
		t.Fatalf("ArchiveExt(): %v", err)
	}

	type archiveFile struct {
		relPath string
		mode    int64
		body    []byte
	}

	fakeNodeBody := []byte(fmt.Sprintf("#!/bin/sh\necho v%s\n", version))
	if platform.GOOS == "windows" {
		fakeNodeBody = []byte(fmt.Sprintf("@echo v%s\r\n", version))
	}
	files := []archiveFile{
		{
			relPath: filepath.ToSlash(platform.NodeBinaryRelPath()),
			mode:    0o755,
			body:    fakeNodeBody,
		},
	}

	if opts.includeCLIJS {
		for _, tool := range []string{"npm", "npx"} {
			rel, err := platform.BundledCLIRelPath(tool)
			if err != nil {
				t.Fatalf("BundledCLIRelPath(%q): %v", tool, err)
			}
			files = append(files, archiveFile{
				relPath: filepath.ToSlash(rel),
				mode:    0o644,
				body:    []byte(fmt.Sprintf("// bundled %s-cli.js for Node v%s\n", tool, version)),
			})
		}
	}

	if opts.includeUnixBin && platform.GOOS != "windows" {
		for _, tool := range []string{"npm", "npx"} {
			files = append(files, archiveFile{
				relPath: filepath.ToSlash(filepath.Join(platform.BinDirRelPath(), tool)),
				mode:    0o755,
				body:    []byte(fmt.Sprintf("#!/bin/sh\necho fallback-%s-%s\n", tool, version)),
			})
		}
	}

	var buf bytes.Buffer
	switch ext {
	case ".tar.gz":
		gzw := gzip.NewWriter(&buf)
		tw := tar.NewWriter(gzw)

		seenDirs := map[string]bool{}
		addDir := func(dir string) {
			dir = strings.TrimSuffix(dir, "/")
			if dir == "" || dir == "." || seenDirs[dir] {
				return
			}
			seenDirs[dir] = true
			if err := tw.WriteHeader(&tar.Header{
				Name:     dir + "/",
				Mode:     0o755,
				Typeflag: tar.TypeDir,
			}); err != nil {
				t.Fatalf("write tar dir %q: %v", dir, err)
			}
		}

		addDir(distDir)
		for _, f := range files {
			fullPath := distDir + "/" + f.relPath
			parts := strings.Split(fullPath, "/")
			for i := 1; i < len(parts); i++ {
				addDir(strings.Join(parts[:i], "/"))
			}
			if err := tw.WriteHeader(&tar.Header{
				Name:     fullPath,
				Mode:     f.mode,
				Size:     int64(len(f.body)),
				Typeflag: tar.TypeReg,
			}); err != nil {
				t.Fatalf("write tar header %q: %v", fullPath, err)
			}
			if _, err := tw.Write(f.body); err != nil {
				t.Fatalf("write tar body %q: %v", fullPath, err)
			}
		}

		if err := tw.Close(); err != nil {
			t.Fatalf("close tar writer: %v", err)
		}
		if err := gzw.Close(); err != nil {
			t.Fatalf("close gzip writer: %v", err)
		}

	case ".zip":
		zw := zip.NewWriter(&buf)
		for _, f := range files {
			fullPath := distDir + "/" + f.relPath
			fw, err := zw.Create(fullPath)
			if err != nil {
				t.Fatalf("create zip entry %q: %v", fullPath, err)
			}
			if _, err := fw.Write(f.body); err != nil {
				t.Fatalf("write zip entry %q: %v", fullPath, err)
			}
		}
		if err := zw.Close(); err != nil {
			t.Fatalf("close zip writer: %v", err)
		}

	default:
		t.Fatalf("unsupported archive ext %q", ext)
	}

	return buf.Bytes()
}

func expectedToolchainDirAndCLI(t *testing.T, n1Home, version, tool string) (toolchainDir, nodeBin, binDir, cliJS string) {
	t.Helper()
	p := toolchain.CurrentPlatform()
	distName, err := p.DistDirName(version)
	if err != nil {
		t.Fatalf("DistDirName(%q): %v", version, err)
	}
	toolchainDir = filepath.Join(n1Home, "toolchains", distName)
	nodeBin, binDir = expectedToolchainPaths(t, n1Home, version)
	relCLI, err := p.BundledCLIRelPath(tool)
	if err != nil {
		t.Fatalf("BundledCLIRelPath(%q): %v", tool, err)
	}
	cliJS = filepath.Join(toolchainDir, relCLI)
	return toolchainDir, nodeBin, binDir, cliJS
}

func TestRunBundledCLIShim(t *testing.T) {
	defaultReleases := []mockNodeRelease{
		{Version: "v22.12.0", Date: "2024-12-01", LTS: "Jod"},
		{Version: "v20.18.0", Date: "2024-10-01", LTS: "Iron"},
	}

	t.Run("primary cli.js execution for npm and npx with auto-download, PATH prepend, args forwarding, exit code passthrough, and zero warning output", func(t *testing.T) {
		mirror := newBundledNodeMirror(t, defaultReleases, bundledArchiveOptions{
			includeCLIJS:   true,
			includeUnixBin: true, // Verify cli.js takes priority over bin/<tool> when both exist.
		})
		n1Home := isolateShimEnv(t, mirror.URL())

		projDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(projDir, ".node-version"), []byte("20.18.0\n"), 0o644); err != nil {
			t.Fatalf("write .node-version: %v", err)
		}
		// Include n1.lock and package.json to verify complete transparency (zero warnings/hints).
		if err := os.WriteFile(filepath.Join(projDir, "package.json"), []byte(`{"name":"demo","version":"1.0.0"}`), 0o644); err != nil {
			t.Fatalf("write package.json: %v", err)
		}
		if err := os.WriteFile(filepath.Join(projDir, "n1.lock"), []byte("lockfile_version = 3\n"), 0o644); err != nil {
			t.Fatalf("write n1.lock: %v", err)
		}

		_, wantNodeBin, wantBinDir, wantNPMCLI := expectedToolchainDirAndCLI(t, n1Home, "20.18.0", "npm")
		_, _, _, wantNPXCLI := expectedToolchainDirAndCLI(t, n1Home, "20.18.0", "npx")

		// First call: npm auto-downloads toolchain and executes node <npm-cli.js> <args...>.
		var gotBin string
		var gotArgs []string
		var gotEnv []string
		var stderr bytes.Buffer

		origArgs := []string{"publish", "--tag", "next", "--access", "public"}
		origArgsCopy := append([]string(nil), origArgs...)
		code := shim.RunBundledCLIShim(context.Background(), "npm", origArgs, projDir, &stderr, func(binary string, args []string, env []string) (int, error) {
			gotBin = binary
			gotArgs = append([]string(nil), args...)
			gotEnv = append([]string(nil), env...)
			return 0, nil
		})

		if code != 0 {
			t.Fatalf("RunBundledCLIShim(npm) exit code = %d, want 0 (stderr=%q)", code, stderr.String())
		}
		assertShimProgressStderr(t, stderr.String(), "20.18.0")
		if mirror.archiveHits.Load() != 1 {
			t.Errorf("archiveHits = %d, want 1", mirror.archiveHits.Load())
		}
		if filepath.Clean(gotBin) != filepath.Clean(wantNodeBin) {
			t.Errorf("exec binary = %q, want NodeBin %q", gotBin, wantNodeBin)
		}
		wantExecArgs := append([]string{wantNPMCLI}, origArgsCopy...)
		if !reflect.DeepEqual(gotArgs, wantExecArgs) {
			t.Errorf("exec args = %#v, want %#v", gotArgs, wantExecArgs)
		}
		if !reflect.DeepEqual(origArgs, origArgsCopy) {
			t.Errorf("caller args slice was mutated: got %#v, want %#v", origArgs, origArgsCopy)
		}
		firstDir, found := firstPathEntry(gotEnv)
		if !found || filepath.Clean(firstDir) != filepath.Clean(wantBinDir) {
			t.Errorf("first PATH entry = %q (found=%v), want %q", firstDir, found, wantBinDir)
		}

		// Second call (cached): npm with n1.lock present emits ZERO warnings/hints and passes through exit code.
		stderr.Reset()
		code2 := shim.RunBundledCLIShim(context.Background(), "npm", []string{"install"}, projDir, &stderr, func(binary string, args []string, env []string) (int, error) {
			gotBin = binary
			gotArgs = append([]string(nil), args...)
			return 42, nil
		})
		if code2 != 42 {
			t.Fatalf("RunBundledCLIShim(npm cached) exit code = %d, want 42 (stderr=%q)", code2, stderr.String())
		}
		if stderr.Len() != 0 {
			t.Errorf("expected zero warning/stderr output on cached npm run with n1.lock, got %q", stderr.String())
		}
		if mirror.archiveHits.Load() != 1 {
			t.Errorf("archiveHits after cached run = %d, want 1", mirror.archiveHits.Load())
		}
		if filepath.Clean(gotBin) != filepath.Clean(wantNodeBin) {
			t.Errorf("cached npm binary = %q, want %q", gotBin, wantNodeBin)
		}
		if !reflect.DeepEqual(gotArgs, []string{wantNPMCLI, "install"}) {
			t.Errorf("cached npm args = %#v, want %#v", gotArgs, []string{wantNPMCLI, "install"})
		}

		// Third call (cached): npx executes node <npx-cli.js> <args...> with zero warnings and passes through exit code.
		stderr.Reset()
		npxArgs := []string{"create-vite@latest", "my-app", "--", "--template", "react-ts"}
		code3 := shim.RunBundledCLIShim(context.Background(), "npx", npxArgs, projDir, &stderr, func(binary string, args []string, env []string) (int, error) {
			gotBin = binary
			gotArgs = append([]string(nil), args...)
			gotEnv = append([]string(nil), env...)
			return 130, nil
		})
		if code3 != 130 {
			t.Fatalf("RunBundledCLIShim(npx) exit code = %d, want 130 (stderr=%q)", code3, stderr.String())
		}
		if stderr.Len() != 0 {
			t.Errorf("expected zero warning/stderr output on cached npx run, got %q", stderr.String())
		}
		if filepath.Clean(gotBin) != filepath.Clean(wantNodeBin) {
			t.Errorf("npx exec binary = %q, want NodeBin %q", gotBin, wantNodeBin)
		}
		wantNPXExecArgs := append([]string{wantNPXCLI}, npxArgs...)
		if !reflect.DeepEqual(gotArgs, wantNPXExecArgs) {
			t.Errorf("npx exec args = %#v, want %#v", gotArgs, wantNPXExecArgs)
		}
		firstDir, found = firstPathEntry(gotEnv)
		if !found || filepath.Clean(firstDir) != filepath.Clean(wantBinDir) {
			t.Errorf("npx first PATH entry = %q (found=%v), want %q", firstDir, found, wantBinDir)
		}

		// Fourth call: empty/nil args still passes [cliJS] cleanly.
		stderr.Reset()
		code4 := shim.RunBundledCLIShim(context.Background(), "npm", nil, projDir, &stderr, func(binary string, args []string, env []string) (int, error) {
			gotArgs = append([]string(nil), args...)
			return 0, nil
		})
		if code4 != 0 {
			t.Fatalf("RunBundledCLIShim(npm, nil args) exit code = %d, want 0 (stderr=%q)", code4, stderr.String())
		}
		if stderr.Len() != 0 {
			t.Errorf("expected zero stderr output, got %q", stderr.String())
		}
		if !reflect.DeepEqual(gotArgs, []string{wantNPMCLI}) {
			t.Errorf("nil args exec args = %#v, want [%q]", gotArgs, wantNPMCLI)
		}
	})

	t.Run("switching .node-version switches bundled cli.js and PATH", func(t *testing.T) {
		mirror := newBundledNodeMirror(t, defaultReleases, bundledArchiveOptions{includeCLIJS: true})
		n1Home := isolateShimEnv(t, mirror.URL())

		projDir := t.TempDir()
		nodeVerFile := filepath.Join(projDir, ".node-version")
		if err := os.WriteFile(nodeVerFile, []byte("20.18.0\n"), 0o644); err != nil {
			t.Fatalf("write .node-version: %v", err)
		}

		var bin1, cli1, path1 string
		var bin2, cli2, path2 string
		var stderr bytes.Buffer

		code1 := shim.RunBundledCLIShim(context.Background(), "npm", []string{"-v"}, projDir, &stderr, func(binary string, args []string, env []string) (int, error) {
			bin1 = binary
			if len(args) > 0 {
				cli1 = args[0]
			}
			path1, _ = firstPathEntry(env)
			return 0, nil
		})
		if code1 != 0 {
			t.Fatalf("first RunBundledCLIShim() = %d, stderr=%q", code1, stderr.String())
		}

		if err := os.WriteFile(nodeVerFile, []byte("22.12.0\n"), 0o644); err != nil {
			t.Fatalf("update .node-version: %v", err)
		}
		stderr.Reset()

		code2 := shim.RunBundledCLIShim(context.Background(), "npm", []string{"-v"}, projDir, &stderr, func(binary string, args []string, env []string) (int, error) {
			bin2 = binary
			if len(args) > 0 {
				cli2 = args[0]
			}
			path2, _ = firstPathEntry(env)
			return 0, nil
		})
		if code2 != 0 {
			t.Fatalf("second RunBundledCLIShim() = %d, stderr=%q", code2, stderr.String())
		}

		_, wantBin1, wantPath1, wantCLI1 := expectedToolchainDirAndCLI(t, n1Home, "20.18.0", "npm")
		_, wantBin2, wantPath2, wantCLI2 := expectedToolchainDirAndCLI(t, n1Home, "22.12.0", "npm")

		if filepath.Clean(bin1) != filepath.Clean(wantBin1) || filepath.Clean(cli1) != filepath.Clean(wantCLI1) || filepath.Clean(path1) != filepath.Clean(wantPath1) {
			t.Errorf("v20.18.0 resolved (%q, %q, %q), want (%q, %q, %q)", bin1, cli1, path1, wantBin1, wantCLI1, wantPath1)
		}
		if filepath.Clean(bin2) != filepath.Clean(wantBin2) || filepath.Clean(cli2) != filepath.Clean(wantCLI2) || filepath.Clean(path2) != filepath.Clean(wantPath2) {
			t.Errorf("v22.12.0 resolved (%q, %q, %q), want (%q, %q, %q)", bin2, cli2, path2, wantBin2, wantCLI2, wantPath2)
		}
	})

	t.Run("Unix bin/<tool> fallback executes when cli.js is absent", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("bin/<tool> fallback is Unix-only per spec")
		}

		mirror := newBundledNodeMirror(t, defaultReleases, bundledArchiveOptions{
			includeCLIJS:   false,
			includeUnixBin: true,
		})
		n1Home := isolateShimEnv(t, mirror.URL())

		projDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(projDir, ".node-version"), []byte("20.18.0\n"), 0o644); err != nil {
			t.Fatalf("write .node-version: %v", err)
		}

		_, _, wantBinDir, _ := expectedToolchainDirAndCLI(t, n1Home, "20.18.0", "npm")

		// Prime toolchain install via first npm call, then test both npm and npx fallbacks on cached toolchain.
		for i, tool := range []string{"npm", "npx"} {
			var gotBin string
			var gotArgs []string
			var gotEnv []string
			var stderr bytes.Buffer

			wantArgs := []string{"--version", "--json"}
			code := shim.RunBundledCLIShim(context.Background(), tool, wantArgs, projDir, &stderr, func(binary string, args []string, env []string) (int, error) {
				gotBin = binary
				gotArgs = append([]string(nil), args...)
				gotEnv = append([]string(nil), env...)
				return 7, nil
			})
			if code != 7 {
				t.Fatalf("fallback RunBundledCLIShim(%q) exit code = %d, want 7 (stderr=%q)", tool, code, stderr.String())
			}
			wantFallback := filepath.Join(wantBinDir, tool)
			if filepath.Clean(gotBin) != filepath.Clean(wantFallback) {
				t.Errorf("fallback %q binary = %q, want %q", tool, gotBin, wantFallback)
			}
			if !reflect.DeepEqual(gotArgs, wantArgs) {
				t.Errorf("fallback %q args = %#v, want %#v (should not prepend cli.js)", tool, gotArgs, wantArgs)
			}
			firstDir, found := firstPathEntry(gotEnv)
			if !found || filepath.Clean(firstDir) != filepath.Clean(wantBinDir) {
				t.Errorf("fallback %q first PATH entry = %q (found=%v), want %q", tool, firstDir, found, wantBinDir)
			}
			if i > 0 && stderr.Len() != 0 {
				t.Errorf("expected empty stderr on cached fallback run for %q, got %q", tool, stderr.String())
			}
		}

		// Verify a directory placed at cli.js path does not falsely match as a file and still falls back to bin/npm.
		_, _, _, cliJSPath := expectedToolchainDirAndCLI(t, n1Home, "20.18.0", "npm")
		if err := os.MkdirAll(cliJSPath, 0o755); err != nil {
			t.Fatalf("mkdir fake dir at cliJS path: %v", err)
		}
		var gotBin string
		var stderr bytes.Buffer
		code := shim.RunBundledCLIShim(context.Background(), "npm", []string{"-v"}, projDir, &stderr, func(binary string, args []string, env []string) (int, error) {
			gotBin = binary
			return 0, nil
		})
		if code != 0 {
			t.Fatalf("RunBundledCLIShim with directory at cli.js exit code = %d, want 0 (stderr=%q)", code, stderr.String())
		}
		if filepath.Clean(gotBin) != filepath.Clean(filepath.Join(wantBinDir, "npm")) {
			t.Errorf("expected fallback bin/npm when cli.js is a directory, got %q", gotBin)
		}
	})

	t.Run("missing bundled tool returns exit code 1 with clear stderr message", func(t *testing.T) {
		mirror := newBundledNodeMirror(t, defaultReleases, bundledArchiveOptions{
			includeCLIJS:   false,
			includeUnixBin: false,
		})
		n1Home := isolateShimEnv(t, mirror.URL())

		projDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(projDir, ".node-version"), []byte("20.18.0\n"), 0o644); err != nil {
			t.Fatalf("write .node-version: %v", err)
		}

		wantDir, _, _, _ := expectedToolchainDirAndCLI(t, n1Home, "20.18.0", "npm")

		for _, tool := range []string{"npm", "npx"} {
			t.Run("missing_"+tool, func(t *testing.T) {
				execCalled := false
				var stderr bytes.Buffer
				code := shim.RunBundledCLIShim(context.Background(), tool, []string{"-v"}, projDir, &stderr, func(binary string, args []string, env []string) (int, error) {
					execCalled = true
					return 0, nil
				})
				if code != 1 {
					t.Fatalf("RunBundledCLIShim(%q) exit code = %d, want 1 (stderr=%q)", tool, code, stderr.String())
				}
				if execCalled {
					t.Fatalf("ExecFunc must not be called when bundled %s is missing", tool)
				}
				wantMsg := fmt.Sprintf("n1: bundled %s not found in Node.js v20.18.0 (%s)", tool, wantDir)
				if !strings.Contains(stderr.String(), wantMsg) {
					t.Errorf("stderr = %q, want substring %q", stderr.String(), wantMsg)
				}
			})
		}

		// On Unix, a directory at bin/npm must also be rejected as missing rather than executed.
		if runtime.GOOS != "windows" {
			_, _, binDir, _ := expectedToolchainDirAndCLI(t, n1Home, "20.18.0", "npm")
			if err := os.MkdirAll(filepath.Join(binDir, "npm"), 0o755); err != nil {
				t.Fatalf("mkdir bin/npm dir: %v", err)
			}
			execCalled := false
			var stderr bytes.Buffer
			code := shim.RunBundledCLIShim(context.Background(), "npm", []string{"-v"}, projDir, &stderr, func(binary string, args []string, env []string) (int, error) {
				execCalled = true
				return 0, nil
			})
			if code != 1 || execCalled {
				t.Fatalf("directory at bin/npm: code=%d execCalled=%v, want code=1 execCalled=false", code, execCalled)
			}
			if !strings.Contains(stderr.String(), "bundled npm not found") {
				t.Errorf("stderr = %q, want missing bundled npm message", stderr.String())
			}
		}
	})

	t.Run("invalid tool name fails immediately without network or exec", func(t *testing.T) {
		mirror := newBundledNodeMirror(t, defaultReleases, bundledArchiveOptions{includeCLIJS: true})
		_ = isolateShimEnv(t, mirror.URL())

		projDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(projDir, ".node-version"), []byte("20.18.0\n"), 0o644); err != nil {
			t.Fatalf("write .node-version: %v", err)
		}

		invalidTools := []string{"", "   ", "node", "n1", "n1x", "pnpm", "yarn", "corepack", "NPM", "NPX", "../npm"}
		for _, tool := range invalidTools {
			t.Run("invalid_"+tool, func(t *testing.T) {
				execCalled := false
				var stderr bytes.Buffer
				code := shim.RunBundledCLIShim(context.Background(), tool, []string{"-v"}, projDir, &stderr, func(binary string, args []string, env []string) (int, error) {
					execCalled = true
					return 0, nil
				})
				if code != 1 {
					t.Fatalf("RunBundledCLIShim(%q) exit code = %d, want 1", tool, code)
				}
				if execCalled {
					t.Fatalf("ExecFunc must not be called for invalid tool %q", tool)
				}
				if strings.TrimSpace(stderr.String()) == "" {
					t.Errorf("expected error message on stderr for invalid tool %q", tool)
				}
			})
		}

		if mirror.indexHits.Load() != 0 || mirror.archiveHits.Load() != 0 {
			t.Errorf("invalid tool should fail before network resolution: indexHits=%d archiveHits=%d", mirror.indexHits.Load(), mirror.archiveHits.Load())
		}
	})

	t.Run("self-exec guard refuses recursive execution for both NodeBin and Unix fallback bin", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("symlink self-exec test is Unix-specific")
		}

		exePath, err := os.Executable()
		if err != nil {
			t.Fatalf("os.Executable(): %v", err)
		}

		t.Run("NodeBin symlinked to self", func(t *testing.T) {
			mirror := newBundledNodeMirror(t, defaultReleases, bundledArchiveOptions{includeCLIJS: true})
			n1Home := isolateShimEnv(t, mirror.URL())

			projDir := t.TempDir()
			if err := os.WriteFile(filepath.Join(projDir, ".node-version"), []byte("20.18.0\n"), 0o644); err != nil {
				t.Fatalf("write .node-version: %v", err)
			}

			// First run installs toolchain.
			var stderr bytes.Buffer
			if code := shim.RunBundledCLIShim(context.Background(), "npm", []string{"-v"}, projDir, &stderr, func(string, []string, []string) (int, error) {
				return 0, nil
			}); code != 0 {
				t.Fatalf("setup run failed with code %d: %s", code, stderr.String())
			}

			_, nodeBin, _, _ := expectedToolchainDirAndCLI(t, n1Home, "20.18.0", "npm")
			if err := os.Remove(nodeBin); err != nil {
				t.Fatalf("remove fake nodeBin: %v", err)
			}
			if err := os.Symlink(exePath, nodeBin); err != nil {
				t.Fatalf("symlink nodeBin to self: %v", err)
			}

			execCalled := false
			stderr.Reset()
			code := shim.RunBundledCLIShim(context.Background(), "npm", []string{"-v"}, projDir, &stderr, func(string, []string, []string) (int, error) {
				execCalled = true
				return 0, nil
			})
			if code != 1 {
				t.Fatalf("self-exec guard (NodeBin) exit code = %d, want 1", code)
			}
			if execCalled {
				t.Fatalf("ExecFunc must not be called when NodeBin points to self")
			}
			if !strings.Contains(stderr.String(), "refusing to exec self") {
				t.Errorf("stderr = %q, want self-exec refusal message", stderr.String())
			}
		})

		t.Run("Unix fallback bin/<tool> symlinked to self", func(t *testing.T) {
			mirror := newBundledNodeMirror(t, defaultReleases, bundledArchiveOptions{
				includeCLIJS:   false,
				includeUnixBin: true,
			})
			n1Home := isolateShimEnv(t, mirror.URL())

			projDir := t.TempDir()
			if err := os.WriteFile(filepath.Join(projDir, ".node-version"), []byte("20.18.0\n"), 0o644); err != nil {
				t.Fatalf("write .node-version: %v", err)
			}

			// Prime toolchain install.
			var stderr bytes.Buffer
			if code := shim.RunBundledCLIShim(context.Background(), "npm", []string{"-v"}, projDir, &stderr, func(string, []string, []string) (int, error) {
				return 0, nil
			}); code != 0 {
				t.Fatalf("setup run failed with code %d: %s", code, stderr.String())
			}

			_, _, binDir, _ := expectedToolchainDirAndCLI(t, n1Home, "20.18.0", "npm")
			for _, tool := range []string{"npm", "npx"} {
				fallbackBin := filepath.Join(binDir, tool)
				if err := os.Remove(fallbackBin); err != nil {
					t.Fatalf("remove fake fallback %s: %v", fallbackBin, err)
				}
				if err := os.Symlink(exePath, fallbackBin); err != nil {
					t.Fatalf("symlink fallback %s to self: %v", fallbackBin, err)
				}

				execCalled := false
				stderr.Reset()
				code := shim.RunBundledCLIShim(context.Background(), tool, []string{"-v"}, projDir, &stderr, func(string, []string, []string) (int, error) {
					execCalled = true
					return 0, nil
				})
				if code != 1 {
					t.Fatalf("self-exec guard (fallback %s) exit code = %d, want 1", tool, code)
				}
				if execCalled {
					t.Fatalf("ExecFunc must not be called when fallback %s points to self", tool)
				}
				if !strings.Contains(stderr.String(), "refusing to exec self") {
					t.Errorf("stderr (%s) = %q, want self-exec refusal message", tool, stderr.String())
				}
			}
		})
	})

	t.Run("ExecFunc error handling, nil context, and unresolvable version", func(t *testing.T) {
		mirror := newBundledNodeMirror(t, defaultReleases, bundledArchiveOptions{includeCLIJS: true})
		_ = isolateShimEnv(t, mirror.URL())

		projDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(projDir, ".node-version"), []byte("20.18.0\n"), 0o644); err != nil {
			t.Fatalf("write .node-version: %v", err)
		}

		// Nil context succeeds.
		var stderr bytes.Buffer
		//nolint:staticcheck // intentionally testing nil context handling
		code := shim.RunBundledCLIShim(nil, "npm", []string{"-v"}, projDir, &stderr, func(string, []string, []string) (int, error) {
			return 0, nil
		})
		if code != 0 {
			t.Fatalf("RunBundledCLIShim(nil, ...) exit code = %d, want 0 (stderr=%q)", code, stderr.String())
		}

		// ExecFunc returns (0, err) -> normalized to exit code 1 with error message.
		stderr.Reset()
		code1 := shim.RunBundledCLIShim(context.Background(), "npm", []string{"-v"}, projDir, &stderr, func(string, []string, []string) (int, error) {
			return 0, errors.New("spawn failure")
		})
		if code1 != 1 {
			t.Fatalf("ExecFunc (0, err) exit code = %d, want 1", code1)
		}
		if !strings.Contains(stderr.String(), "spawn failure") {
			t.Errorf("stderr = %q, want substring \"spawn failure\"", stderr.String())
		}

		// ExecFunc returns (126, err) -> preserves non-zero exit code 126.
		stderr.Reset()
		code2 := shim.RunBundledCLIShim(context.Background(), "npx", []string{"-v"}, projDir, &stderr, func(string, []string, []string) (int, error) {
			return 126, errors.New("permission denied")
		})
		if code2 != 126 {
			t.Fatalf("ExecFunc (126, err) exit code = %d, want 126", code2)
		}
		if !strings.Contains(stderr.String(), "permission denied") {
			t.Errorf("stderr = %q, want substring \"permission denied\"", stderr.String())
		}

		// Unresolvable version fails with exit code 1 without invoking ExecFunc.
		badProjDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(badProjDir, ".node-version"), []byte("99.99.99\n"), 0o644); err != nil {
			t.Fatalf("write bad .node-version: %v", err)
		}
		stderr.Reset()
		execCalled := false
		code3 := shim.RunBundledCLIShim(context.Background(), "npm", []string{"-v"}, badProjDir, &stderr, func(string, []string, []string) (int, error) {
			execCalled = true
			return 0, nil
		})
		if code3 != 1 {
			t.Fatalf("unresolvable version exit code = %d, want 1", code3)
		}
		if execCalled {
			t.Fatalf("ExecFunc must not be called when version is unresolvable")
		}
		if strings.TrimSpace(stderr.String()) == "" {
			t.Errorf("expected stderr error for unresolvable version")
		}
	})
}
