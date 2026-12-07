package toolchain_test

import (
	"archive/tar"
	"archive/zip"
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
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/tako-dayo8/n1/internal/toolchain"
)

type tarEntry struct {
	Name     string
	Typeflag byte
	Mode     int64
	Body     string
	Linkname string
}

type zipEntry struct {
	Name        string
	Body        string
	Mode        os.FileMode
	SetUnixMode bool
	IsDir       bool
}

func writeTarGz(t *testing.T, archivePath string, entries []tarEntry) {
	t.Helper()

	f, err := os.Create(archivePath)
	if err != nil {
		t.Fatalf("create tar.gz %s: %v", archivePath, err)
	}
	defer f.Close()

	gzw := gzip.NewWriter(f)
	tw := tar.NewWriter(gzw)

	for _, e := range entries {
		mode := e.Mode
		if mode == 0 {
			switch e.Typeflag {
			case tar.TypeDir:
				mode = 0o755
			case tar.TypeSymlink:
				mode = 0o777
			default:
				mode = 0o644
			}
		}
		hdr := &tar.Header{
			Name:     e.Name,
			Typeflag: e.Typeflag,
			Mode:     mode,
			Linkname: e.Linkname,
		}
		if e.Typeflag == tar.TypeReg {
			hdr.Size = int64(len(e.Body))
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatalf("write tar header %q: %v", e.Name, err)
		}
		if e.Typeflag == tar.TypeReg && len(e.Body) > 0 {
			if _, err := tw.Write([]byte(e.Body)); err != nil {
				t.Fatalf("write tar body %q: %v", e.Name, err)
			}
		}
	}

	if err := tw.Close(); err != nil {
		t.Fatalf("close tar writer: %v", err)
	}
	if err := gzw.Close(); err != nil {
		t.Fatalf("close gzip writer: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("close archive file: %v", err)
	}
}

func writeZip(t *testing.T, archivePath string, entries []zipEntry) {
	t.Helper()

	f, err := os.Create(archivePath)
	if err != nil {
		t.Fatalf("create zip %s: %v", archivePath, err)
	}
	defer f.Close()

	zw := zip.NewWriter(f)

	for _, e := range entries {
		hdr := &zip.FileHeader{
			Name:   e.Name,
			Method: zip.Deflate,
		}
		if e.SetUnixMode {
			hdr.SetMode(e.Mode)
		} else if e.IsDir && !strings.HasSuffix(hdr.Name, "/") {
			hdr.Name += "/"
		}
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			t.Fatalf("create zip entry %q: %v", e.Name, err)
		}
		if !e.IsDir && len(e.Body) > 0 {
			if _, err := w.Write([]byte(e.Body)); err != nil {
				t.Fatalf("write zip entry %q: %v", e.Name, err)
			}
		}
	}

	if err := zw.Close(); err != nil {
		t.Fatalf("close zip writer: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("close zip file: %v", err)
	}
}

func sha256HexBytes(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func sha256HexFile(t *testing.T, p string) string {
	t.Helper()
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("read file %s for sha256: %v", p, err)
	}
	return sha256HexBytes(data)
}

func assertDirEmpty(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return
		}
		t.Fatalf("read dir %s: %v", dir, err)
	}
	if len(entries) != 0 {
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Fatalf("expected dir %s to be empty, found leftover entries: %v", dir, names)
	}
}

func assertNotExists(t *testing.T, p string) {
	t.Helper()
	if _, err := os.Lstat(p); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected path %s not to exist, lstat err=%v", p, err)
	}
}

func TestPlatformMapping(t *testing.T) {
	cur := toolchain.CurrentPlatform()
	if cur.GOOS != runtime.GOOS || cur.GOARCH != runtime.GOARCH {
		t.Fatalf("CurrentPlatform() = %+v, want %s/%s", cur, runtime.GOOS, runtime.GOARCH)
	}

	cases := []struct {
		platform        toolchain.Platform
		wantOSArch      string
		wantExt         string
		wantDistDir     string
		wantArchiveFile string
		wantNodeRel     string
		wantBinDirRel   string
	}{
		{
			platform:        toolchain.Platform{GOOS: "linux", GOARCH: "amd64"},
			wantOSArch:      "linux-x64",
			wantExt:         ".tar.gz",
			wantDistDir:     "node-v22.11.0-linux-x64",
			wantArchiveFile: "node-v22.11.0-linux-x64.tar.gz",
			wantNodeRel:     filepath.Join("bin", "node"),
			wantBinDirRel:   "bin",
		},
		{
			platform:        toolchain.Platform{GOOS: "linux", GOARCH: "arm64"},
			wantOSArch:      "linux-arm64",
			wantExt:         ".tar.gz",
			wantDistDir:     "node-v22.11.0-linux-arm64",
			wantArchiveFile: "node-v22.11.0-linux-arm64.tar.gz",
			wantNodeRel:     filepath.Join("bin", "node"),
			wantBinDirRel:   "bin",
		},
		{
			platform:        toolchain.Platform{GOOS: "darwin", GOARCH: "amd64"},
			wantOSArch:      "darwin-x64",
			wantExt:         ".tar.gz",
			wantDistDir:     "node-v22.11.0-darwin-x64",
			wantArchiveFile: "node-v22.11.0-darwin-x64.tar.gz",
			wantNodeRel:     filepath.Join("bin", "node"),
			wantBinDirRel:   "bin",
		},
		{
			platform:        toolchain.Platform{GOOS: "darwin", GOARCH: "arm64"},
			wantOSArch:      "darwin-arm64",
			wantExt:         ".tar.gz",
			wantDistDir:     "node-v22.11.0-darwin-arm64",
			wantArchiveFile: "node-v22.11.0-darwin-arm64.tar.gz",
			wantNodeRel:     filepath.Join("bin", "node"),
			wantBinDirRel:   "bin",
		},
		{
			platform:        toolchain.Platform{GOOS: "windows", GOARCH: "amd64"},
			wantOSArch:      "win-x64",
			wantExt:         ".zip",
			wantDistDir:     "node-v22.11.0-win-x64",
			wantArchiveFile: "node-v22.11.0-win-x64.zip",
			wantNodeRel:     "node.exe",
			wantBinDirRel:   "",
		},
		{
			platform:        toolchain.Platform{GOOS: "windows", GOARCH: "arm64"},
			wantOSArch:      "win-arm64",
			wantExt:         ".zip",
			wantDistDir:     "node-v22.11.0-win-arm64",
			wantArchiveFile: "node-v22.11.0-win-arm64.zip",
			wantNodeRel:     "node.exe",
			wantBinDirRel:   "",
		},
	}

	for _, tc := range cases {
		name := tc.platform.GOOS + "_" + tc.platform.GOARCH
		t.Run(name, func(t *testing.T) {
			osArch, err := tc.platform.DistOSArch()
			if err != nil {
				t.Fatalf("DistOSArch() unexpected error: %v", err)
			}
			if osArch != tc.wantOSArch {
				t.Errorf("DistOSArch() = %q, want %q", osArch, tc.wantOSArch)
			}

			ext, err := tc.platform.ArchiveExt()
			if err != nil {
				t.Fatalf("ArchiveExt() unexpected error: %v", err)
			}
			if ext != tc.wantExt {
				t.Errorf("ArchiveExt() = %q, want %q", ext, tc.wantExt)
			}

			for _, verInput := range []string{"22.11.0", "v22.11.0", "  v22.11.0  "} {
				distDir, err := tc.platform.DistDirName(verInput)
				if err != nil {
					t.Fatalf("DistDirName(%q) unexpected error: %v", verInput, err)
				}
				if distDir != tc.wantDistDir {
					t.Errorf("DistDirName(%q) = %q, want %q", verInput, distDir, tc.wantDistDir)
				}

				archiveName, err := tc.platform.ArchiveFilename(verInput)
				if err != nil {
					t.Fatalf("ArchiveFilename(%q) unexpected error: %v", verInput, err)
				}
				if archiveName != tc.wantArchiveFile {
					t.Errorf("ArchiveFilename(%q) = %q, want %q", verInput, archiveName, tc.wantArchiveFile)
				}
			}

			if got := tc.platform.NodeBinaryRelPath(); got != tc.wantNodeRel {
				t.Errorf("NodeBinaryRelPath() = %q, want %q", got, tc.wantNodeRel)
			}
			if got := tc.platform.BinDirRelPath(); got != tc.wantBinDirRel {
				t.Errorf("BinDirRelPath() = %q, want %q", got, tc.wantBinDirRel)
			}
		})
	}
}

func TestPlatformErrors(t *testing.T) {
	unsupportedPlatforms := []toolchain.Platform{
		{GOOS: "freebsd", GOARCH: "amd64"},
		{GOOS: "plan9", GOARCH: "arm64"},
		{GOOS: "linux", GOARCH: "386"},
		{GOOS: "linux", GOARCH: "riscv64"},
		{GOOS: "darwin", GOARCH: "386"},
		{GOOS: "windows", GOARCH: "386"},
		{GOOS: "", GOARCH: "amd64"},
		{GOOS: "linux", GOARCH: ""},
		{GOOS: "", GOARCH: ""},
	}

	for _, p := range unsupportedPlatforms {
		t.Run("unsupported_"+p.GOOS+"_"+p.GOARCH, func(t *testing.T) {
			if _, err := p.DistOSArch(); err == nil {
				t.Errorf("DistOSArch(%+v) expected error, got nil", p)
			}
			if _, err := p.DistDirName("22.11.0"); err == nil {
				t.Errorf("DistDirName(%+v) expected error, got nil", p)
			}
			if _, err := p.ArchiveFilename("22.11.0"); err == nil {
				t.Errorf("ArchiveFilename(%+v) expected error, got nil", p)
			}
		})
	}

	for _, p := range []toolchain.Platform{
		{GOOS: "freebsd", GOARCH: "amd64"},
		{GOOS: "plan9", GOARCH: "amd64"},
		{GOOS: "", GOARCH: "amd64"},
	} {
		if _, err := p.ArchiveExt(); err == nil {
			t.Errorf("ArchiveExt(%+v) expected error, got nil", p)
		}
	}

	validPlatform := toolchain.Platform{GOOS: "linux", GOARCH: "amd64"}
	invalidVersions := []string{"", "   ", "v", " v ", "../22.11.0", "22.11.0/sub", `22.11.0\sub`}
	for _, ver := range invalidVersions {
		t.Run("invalid_version_"+ver, func(t *testing.T) {
			if _, err := validPlatform.DistDirName(ver); err == nil {
				t.Errorf("DistDirName(%q) expected error, got nil", ver)
			}
			if _, err := validPlatform.ArchiveFilename(ver); err == nil {
				t.Errorf("ArchiveFilename(%q) expected error, got nil", ver)
			}
		})
	}
}

func TestParseSHASUMS256(t *testing.T) {
	h1 := strings.Repeat("a", 64)
	h2 := strings.Repeat("b", 64)
	h3 := strings.Repeat("c", 64)
	h4 := strings.Repeat("d", 64)
	h5 := strings.Repeat("e", 64)
	h6Upper := "0123456789ABCDEF" + strings.Repeat("F", 48)
	h6Lower := strings.ToLower(h6Upper)

	content := strings.Join([]string{
		"",
		"   ",
		"# Official Node.js SHASUMS256.txt",
		"  # Indented comment line",
		fmt.Sprintf("%s  node-v22.11.0-linux-x64.tar.gz", h1),
		fmt.Sprintf("%s node-v22.11.0-darwin-arm64.tar.gz", h2),
		fmt.Sprintf("%s\tnode-v22.11.0-linux-arm64.tar.gz", h3),
		fmt.Sprintf("%s  *node-v22.11.0-win-x64.zip", h4),
		fmt.Sprintf("%s  ./node-v22.11.0-win-arm64.zip\r", h5),
		fmt.Sprintf("%s  *./node-v22.11.0-darwin-x64.tar.gz\r", h6Upper),
		// Malformed lines that must be ignored:
		"not-a-valid-line",
		"1234abcd  too-short.tar.gz",
		strings.Repeat("g", 64) + "  non-hex.tar.gz",
		h1 + "   ",
		h1 + "  *./",
	}, "\n")

	got := toolchain.ParseSHASUMS256(content)
	want := map[string]string{
		"node-v22.11.0-linux-x64.tar.gz":    h1,
		"node-v22.11.0-darwin-arm64.tar.gz": h2,
		"node-v22.11.0-linux-arm64.tar.gz":  h3,
		"node-v22.11.0-win-x64.zip":         h4,
		"node-v22.11.0-win-arm64.zip":       h5,
		"node-v22.11.0-darwin-x64.tar.gz":   h6Lower,
	}

	if len(got) != len(want) {
		t.Fatalf("ParseSHASUMS256 returned %d entries (%v), want %d (%v)", len(got), got, len(want), want)
	}
	for k, wv := range want {
		if gv, ok := got[k]; !ok || gv != wv {
			t.Errorf("ParseSHASUMS256[%q] = %q (ok=%v), want %q", k, gv, ok, wv)
		}
	}
}

func TestVerifyFileSHA256(t *testing.T) {
	dir := t.TempDir()
	filePath := filepath.Join(dir, "payload.bin")
	payload := []byte("deterministic node archive payload\n")
	if err := os.WriteFile(filePath, payload, 0o644); err != nil {
		t.Fatalf("write payload: %v", err)
	}
	expected := sha256HexBytes(payload)

	t.Run("valid_lowercase", func(t *testing.T) {
		if err := toolchain.VerifyFileSHA256(filePath, expected); err != nil {
			t.Fatalf("VerifyFileSHA256 valid lowercase failed: %v", err)
		}
	})

	t.Run("valid_uppercase_trimmed", func(t *testing.T) {
		if err := toolchain.VerifyFileSHA256(filePath, "  "+strings.ToUpper(expected)+"\n"); err != nil {
			t.Fatalf("VerifyFileSHA256 valid uppercase failed: %v", err)
		}
	})

	t.Run("tampered_file_mismatch", func(t *testing.T) {
		tamperedPath := filepath.Join(dir, "tampered.bin")
		if err := os.WriteFile(tamperedPath, append([]byte(nil), append(payload, '!')...), 0o644); err != nil {
			t.Fatalf("write tampered payload: %v", err)
		}
		err := toolchain.VerifyFileSHA256(tamperedPath, expected)
		if !errors.Is(err, toolchain.ErrChecksumMismatch) {
			t.Fatalf("VerifyFileSHA256 tampered error = %v, want wrapping ErrChecksumMismatch", err)
		}
	})

	t.Run("missing_file_error", func(t *testing.T) {
		err := toolchain.VerifyFileSHA256(filepath.Join(dir, "does-not-exist"), expected)
		if err == nil {
			t.Fatal("VerifyFileSHA256 missing file expected error, got nil")
		}
		if errors.Is(err, toolchain.ErrChecksumMismatch) {
			t.Fatalf("VerifyFileSHA256 missing file should not wrap ErrChecksumMismatch: %v", err)
		}
	})
}

func TestExtractTarGzValidLayout(t *testing.T) {
	root := t.TempDir()
	archivePath := filepath.Join(root, "node-v22.11.0-linux-x64.tar.gz")
	destDir := filepath.Join(root, "dest")

	const dist = "node-v22.11.0-linux-x64"
	const nodeScript = "#!/bin/sh\necho v22.11.0\n"
	const npmScript = "#!/usr/bin/env node\nconsole.log('npm');\n"
	const readmeText = "Node.js Distribution\n"

	writeTarGz(t, archivePath, []tarEntry{
		{Name: dist + "/", Typeflag: tar.TypeDir, Mode: 0o755},
		{Name: dist + "/bin/", Typeflag: tar.TypeDir, Mode: 0o755},
		{Name: dist + "/lib/node_modules/npm/bin/", Typeflag: tar.TypeDir, Mode: 0o755},
		{Name: dist + "/bin/node", Typeflag: tar.TypeReg, Mode: 0o755, Body: nodeScript},
		{Name: dist + "/lib/node_modules/npm/bin/npm-cli.js", Typeflag: tar.TypeReg, Mode: 0o755, Body: npmScript},
		{Name: dist + "/bin/npm", Typeflag: tar.TypeSymlink, Linkname: "../lib/node_modules/npm/bin/npm-cli.js"},
		{Name: dist + "/README.md", Typeflag: tar.TypeReg, Mode: 0o644, Body: readmeText},
		{Name: dist + "/LICENSE", Typeflag: tar.TypeLink, Linkname: dist + "/README.md"},
	})

	if err := toolchain.ExtractTarGz(archivePath, destDir); err != nil {
		t.Fatalf("ExtractTarGz failed: %v", err)
	}

	nodePath := filepath.Join(destDir, dist, "bin", "node")
	gotNode, err := os.ReadFile(nodePath)
	if err != nil {
		t.Fatalf("read extracted node binary: %v", err)
	}
	if string(gotNode) != nodeScript {
		t.Errorf("node binary content = %q, want %q", string(gotNode), nodeScript)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(nodePath)
		if err != nil {
			t.Fatalf("stat node binary: %v", err)
		}
		if perm := info.Mode().Perm(); perm != 0o755 {
			t.Errorf("node binary mode = %#o, want 0755", perm)
		}
	}

	npmLink := filepath.Join(destDir, dist, "bin", "npm")
	fi, err := os.Lstat(npmLink)
	if err != nil {
		t.Fatalf("lstat bin/npm: %v", err)
	}
	if fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("expected bin/npm to be a symlink, mode=%v", fi.Mode())
	}
	linkTarget, err := os.Readlink(npmLink)
	if err != nil {
		t.Fatalf("readlink bin/npm: %v", err)
	}
	wantTarget := filepath.FromSlash("../lib/node_modules/npm/bin/npm-cli.js")
	if linkTarget != wantTarget {
		t.Errorf("bin/npm symlink target = %q, want %q", linkTarget, wantTarget)
	}
	gotNpm, err := os.ReadFile(npmLink)
	if err != nil {
		t.Fatalf("read through bin/npm symlink: %v", err)
	}
	if string(gotNpm) != npmScript {
		t.Errorf("bin/npm resolved content = %q, want %q", string(gotNpm), npmScript)
	}

	gotLicense, err := os.ReadFile(filepath.Join(destDir, dist, "LICENSE"))
	if err != nil {
		t.Fatalf("read hardlinked LICENSE: %v", err)
	}
	if string(gotLicense) != readmeText {
		t.Errorf("LICENSE content = %q, want %q", string(gotLicense), readmeText)
	}
}

func TestExtractTarGzZipSlipSecurity(t *testing.T) {
	cases := []struct {
		name        string
		entries     []tarEntry
		checkEscape string // optional relative path from parent dir that must not exist
	}{
		{
			name: "dotdot_escape",
			entries: []tarEntry{
				{Name: "../escape.txt", Typeflag: tar.TypeReg, Mode: 0o644, Body: "pwned"},
			},
			checkEscape: "escape.txt",
		},
		{
			name: "nested_dotdot_escape",
			entries: []tarEntry{
				{Name: "a/../../escape.txt", Typeflag: tar.TypeReg, Mode: 0o644, Body: "pwned"},
			},
			checkEscape: "escape.txt",
		},
		{
			name: "absolute_entry_path",
			entries: []tarEntry{
				{Name: "/etc/evil", Typeflag: tar.TypeReg, Mode: 0o644, Body: "pwned"},
			},
		},
		{
			name: "windows_drive_entry_path",
			entries: []tarEntry{
				{Name: `C:\evil.txt`, Typeflag: tar.TypeReg, Mode: 0o644, Body: "pwned"},
			},
		},
		{
			name: "absolute_symlink_target",
			entries: []tarEntry{
				{Name: "bin/evil", Typeflag: tar.TypeSymlink, Linkname: "/etc/passwd"},
			},
		},
		{
			name: "direct_relative_symlink_escape",
			entries: []tarEntry{
				{Name: "bin/evil", Typeflag: tar.TypeSymlink, Linkname: "../../../etc/passwd"},
			},
		},
		{
			name: "symlink_chain_escape_forward",
			entries: []tarEntry{
				{Name: "d1/d2/s1", Typeflag: tar.TypeSymlink, Linkname: "../.."},
				{Name: "d1/d2/escape", Typeflag: tar.TypeSymlink, Linkname: "s1/../outside"},
			},
		},
		{
			name: "symlink_chain_escape_reverse",
			entries: []tarEntry{
				{Name: "d1/d2/escape", Typeflag: tar.TypeSymlink, Linkname: "s1/../outside"},
				{Name: "d1/d2/s1", Typeflag: tar.TypeSymlink, Linkname: "../.."},
			},
		},
		{
			name: "symlink_loop",
			entries: []tarEntry{
				{Name: "a", Typeflag: tar.TypeSymlink, Linkname: "b"},
				{Name: "b", Typeflag: tar.TypeSymlink, Linkname: "a"},
			},
		},
		{
			name: "hardlink_escape_relative",
			entries: []tarEntry{
				{Name: "evil_link", Typeflag: tar.TypeLink, Linkname: "../outside.txt"},
			},
		},
		{
			name: "hardlink_escape_nested",
			entries: []tarEntry{
				{Name: "evil_link", Typeflag: tar.TypeLink, Linkname: "a/../../outside.txt"},
			},
		},
		{
			name: "hardlink_escape_absolute",
			entries: []tarEntry{
				{Name: "evil_link", Typeflag: tar.TypeLink, Linkname: "/etc/passwd"},
			},
		},
		{
			name: "hardlink_escape_via_symlink_chain",
			entries: []tarEntry{
				{Name: "d1/d2/s1", Typeflag: tar.TypeSymlink, Linkname: "../.."},
				{Name: "evil_link", Typeflag: tar.TypeLink, Linkname: "d1/d2/s1/../outside.txt"},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			parent := t.TempDir()
			// Create an outside file in parent so hardlink attacks would otherwise have a real target.
			outsideFile := filepath.Join(parent, "outside.txt")
			if err := os.WriteFile(outsideFile, []byte("secret"), 0o600); err != nil {
				t.Fatalf("create outside.txt: %v", err)
			}

			archivePath := filepath.Join(parent, "malicious.tar.gz")
			destDir := filepath.Join(parent, "dest")
			writeTarGz(t, archivePath, tc.entries)

			err := toolchain.ExtractTarGz(archivePath, destDir)
			if !errors.Is(err, toolchain.ErrInvalidArchivePath) {
				t.Fatalf("ExtractTarGz(%s) error = %v, want wrapping ErrInvalidArchivePath", tc.name, err)
			}
			if tc.checkEscape != "" {
				assertNotExists(t, filepath.Join(parent, tc.checkEscape))
			}
		})
	}
}

func TestExtractZipValidLayout(t *testing.T) {
	t.Run("unix_modes_and_symlink", func(t *testing.T) {
		root := t.TempDir()
		archivePath := filepath.Join(root, "node-v22.11.0-linux-x64.zip")
		destDir := filepath.Join(root, "dest")

		const dist = "node-v22.11.0-linux-x64"
		const nodeScript = "#!/bin/sh\necho node\n"
		const npmScript = "console.log('npm');\n"

		writeZip(t, archivePath, []zipEntry{
			{Name: dist + "/", IsDir: true, SetUnixMode: true, Mode: os.ModeDir | 0o755},
			{Name: dist + "/bin/", IsDir: true, SetUnixMode: true, Mode: os.ModeDir | 0o755},
			{Name: dist + "/lib/node_modules/npm/bin/", IsDir: true, SetUnixMode: true, Mode: os.ModeDir | 0o755},
			{Name: dist + "/bin/node", Body: nodeScript, SetUnixMode: true, Mode: 0o755},
			{Name: dist + "/lib/node_modules/npm/bin/npm-cli.js", Body: npmScript, SetUnixMode: true, Mode: 0o755},
			{
				Name:        dist + "/bin/npm",
				Body:        "../lib/node_modules/npm/bin/npm-cli.js",
				SetUnixMode: true,
				Mode:        os.ModeSymlink | 0o777,
			},
		})

		if err := toolchain.ExtractZip(archivePath, destDir); err != nil {
			t.Fatalf("ExtractZip failed: %v", err)
		}

		nodePath := filepath.Join(destDir, dist, "bin", "node")
		gotNode, err := os.ReadFile(nodePath)
		if err != nil {
			t.Fatalf("read extracted bin/node: %v", err)
		}
		if string(gotNode) != nodeScript {
			t.Errorf("bin/node content = %q, want %q", string(gotNode), nodeScript)
		}
		if runtime.GOOS != "windows" {
			info, err := os.Stat(nodePath)
			if err != nil {
				t.Fatalf("stat bin/node: %v", err)
			}
			if perm := info.Mode().Perm(); perm != 0o755 {
				t.Errorf("bin/node mode = %#o, want 0755", perm)
			}
		}

		npmLink := filepath.Join(destDir, dist, "bin", "npm")
		fi, err := os.Lstat(npmLink)
		if err != nil {
			t.Fatalf("lstat bin/npm: %v", err)
		}
		if fi.Mode()&os.ModeSymlink == 0 {
			t.Fatalf("expected bin/npm to be a symlink, mode=%v", fi.Mode())
		}
		gotNpm, err := os.ReadFile(npmLink)
		if err != nil {
			t.Fatalf("read through bin/npm symlink: %v", err)
		}
		if string(gotNpm) != npmScript {
			t.Errorf("bin/npm content = %q, want %q", string(gotNpm), npmScript)
		}
	})

	t.Run("windows_layout_without_unix_attrs", func(t *testing.T) {
		root := t.TempDir()
		archivePath := filepath.Join(root, "node-v22.11.0-win-x64.zip")
		destDir := filepath.Join(root, "dest")

		const dist = "node-v22.11.0-win-x64"
		const nodeExe = "MZ-fake-windows-node-binary"

		writeZip(t, archivePath, []zipEntry{
			{Name: dist + "/", IsDir: true},
			{Name: dist + "/node.exe", Body: nodeExe},
			{Name: dist + "/npm.cmd", Body: "@echo off\r\n"},
		})

		if err := toolchain.ExtractZip(archivePath, destDir); err != nil {
			t.Fatalf("ExtractZip windows layout failed: %v", err)
		}

		gotExe, err := os.ReadFile(filepath.Join(destDir, dist, "node.exe"))
		if err != nil {
			t.Fatalf("read node.exe: %v", err)
		}
		if string(gotExe) != nodeExe {
			t.Errorf("node.exe content = %q, want %q", string(gotExe), nodeExe)
		}
	})
}

func TestExtractZipZipSlipSecurity(t *testing.T) {
	cases := []struct {
		name        string
		entries     []zipEntry
		checkEscape string
	}{
		{
			name: "dotdot_escape",
			entries: []zipEntry{
				{Name: "../escape.txt", Body: "pwned"},
			},
			checkEscape: "escape.txt",
		},
		{
			name: "nested_dotdot_escape",
			entries: []zipEntry{
				{Name: "a/../../escape.txt", Body: "pwned"},
			},
			checkEscape: "escape.txt",
		},
		{
			name: "backslash_dotdot_escape",
			entries: []zipEntry{
				{Name: `a\..\..\escape.txt`, Body: "pwned"},
			},
			checkEscape: "escape.txt",
		},
		{
			name: "absolute_entry_path",
			entries: []zipEntry{
				{Name: "/etc/evil", Body: "pwned"},
			},
		},
		{
			name: "windows_drive_entry_path",
			entries: []zipEntry{
				{Name: `C:\evil.txt`, Body: "pwned"},
			},
		},
		{
			name: "absolute_symlink_target",
			entries: []zipEntry{
				{Name: "bin/evil", Body: "/etc/passwd", SetUnixMode: true, Mode: os.ModeSymlink | 0o777},
			},
		},
		{
			name: "direct_relative_symlink_escape",
			entries: []zipEntry{
				{Name: "bin/evil", Body: "../../../etc/passwd", SetUnixMode: true, Mode: os.ModeSymlink | 0o777},
			},
		},
		{
			name: "symlink_chain_escape_forward",
			entries: []zipEntry{
				{Name: "d1/d2/s1", Body: "../..", SetUnixMode: true, Mode: os.ModeSymlink | 0o777},
				{Name: "d1/d2/escape", Body: "s1/../outside", SetUnixMode: true, Mode: os.ModeSymlink | 0o777},
			},
		},
		{
			name: "symlink_chain_escape_reverse",
			entries: []zipEntry{
				{Name: "d1/d2/escape", Body: "s1/../outside", SetUnixMode: true, Mode: os.ModeSymlink | 0o777},
				{Name: "d1/d2/s1", Body: "../..", SetUnixMode: true, Mode: os.ModeSymlink | 0o777},
			},
		},
		{
			name: "symlink_loop",
			entries: []zipEntry{
				{Name: "a", Body: "b", SetUnixMode: true, Mode: os.ModeSymlink | 0o777},
				{Name: "b", Body: "a", SetUnixMode: true, Mode: os.ModeSymlink | 0o777},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			parent := t.TempDir()
			archivePath := filepath.Join(parent, "malicious.zip")
			destDir := filepath.Join(parent, "dest")
			writeZip(t, archivePath, tc.entries)

			err := toolchain.ExtractZip(archivePath, destDir)
			if !errors.Is(err, toolchain.ErrInvalidArchivePath) {
				t.Fatalf("ExtractZip(%s) error = %v, want wrapping ErrInvalidArchivePath", tc.name, err)
			}
			if tc.checkEscape != "" {
				assertNotExists(t, filepath.Join(parent, tc.checkEscape))
			}
		})
	}
}

func TestDownloadAndInstallTarGzEndToEnd(t *testing.T) {
	cases := []struct {
		name       string
		platform   toolchain.Platform
		versionArg string
		cleanVer   string
		trailing   string
	}{
		{
			name:       "linux_amd64",
			platform:   toolchain.Platform{GOOS: "linux", GOARCH: "amd64"},
			versionArg: "22.11.0",
			cleanVer:   "22.11.0",
			trailing:   "",
		},
		{
			name:       "darwin_arm64_v_prefix",
			platform:   toolchain.Platform{GOOS: "darwin", GOARCH: "arm64"},
			versionArg: "v22.11.0",
			cleanVer:   "22.11.0",
			trailing:   "/",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			distName, err := tc.platform.DistDirName(tc.cleanVer)
			if err != nil {
				t.Fatalf("DistDirName: %v", err)
			}
			archiveName, err := tc.platform.ArchiveFilename(tc.cleanVer)
			if err != nil {
				t.Fatalf("ArchiveFilename: %v", err)
			}

			const nodeBody = "#!/bin/sh\necho v22.11.0\n"
			const npmBody = "console.log('npm');\n"

			archiveFile := filepath.Join(root, archiveName)
			writeTarGz(t, archiveFile, []tarEntry{
				{Name: distName + "/", Typeflag: tar.TypeDir, Mode: 0o755},
				{Name: distName + "/bin/", Typeflag: tar.TypeDir, Mode: 0o755},
				{Name: distName + "/lib/node_modules/npm/bin/", Typeflag: tar.TypeDir, Mode: 0o755},
				{Name: distName + "/bin/node", Typeflag: tar.TypeReg, Mode: 0o755, Body: nodeBody},
				{Name: distName + "/lib/node_modules/npm/bin/npm-cli.js", Typeflag: tar.TypeReg, Mode: 0o755, Body: npmBody},
				{Name: distName + "/bin/npm", Typeflag: tar.TypeSymlink, Linkname: "../lib/node_modules/npm/bin/npm-cli.js"},
			})

			archiveBytes, err := os.ReadFile(archiveFile)
			if err != nil {
				t.Fatalf("read archive: %v", err)
			}
			shasums := fmt.Sprintf("%s  %s\n", sha256HexBytes(archiveBytes), archiveName)

			var reqCount atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				reqCount.Add(1)
				switch r.URL.Path {
				case "/v" + tc.cleanVer + "/SHASUMS256.txt":
					_, _ = w.Write([]byte(shasums))
				case "/v" + tc.cleanVer + "/" + archiveName:
					_, _ = w.Write(archiveBytes)
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()

			toolchainsDir := filepath.Join(root, "toolchains")
			tmpDir := filepath.Join(root, "tmp")

			gotDir, err := toolchain.DownloadAndInstall(
				context.Background(),
				srv.Client(),
				srv.URL+tc.trailing,
				tc.versionArg,
				tc.platform,
				toolchainsDir,
				tmpDir,
			)
			if err != nil {
				t.Fatalf("DownloadAndInstall first call failed: %v", err)
			}

			wantDir := filepath.Join(toolchainsDir, distName)
			if gotDir != wantDir {
				t.Fatalf("DownloadAndInstall returned %q, want %q", gotDir, wantDir)
			}

			nodeBin := filepath.Join(gotDir, tc.platform.NodeBinaryRelPath())
			gotNode, err := os.ReadFile(nodeBin)
			if err != nil {
				t.Fatalf("read installed node binary: %v", err)
			}
			if string(gotNode) != nodeBody {
				t.Errorf("installed node binary = %q, want %q", string(gotNode), nodeBody)
			}
			if runtime.GOOS != "windows" {
				info, err := os.Stat(nodeBin)
				if err != nil {
					t.Fatalf("stat installed node binary: %v", err)
				}
				if perm := info.Mode().Perm(); perm != 0o755 {
					t.Errorf("installed node binary mode = %#o, want 0755", perm)
				}
			}

			gotNpm, err := os.ReadFile(filepath.Join(gotDir, "bin", "npm"))
			if err != nil {
				t.Fatalf("read installed bin/npm symlink: %v", err)
			}
			if string(gotNpm) != npmBody {
				t.Errorf("installed bin/npm = %q, want %q", string(gotNpm), npmBody)
			}

			assertDirEmpty(t, tmpDir)
			if got := reqCount.Load(); got != 2 {
				t.Fatalf("HTTP requests after initial install = %d, want 2", got)
			}

			// Fast path: second call must return existing finalDir with ZERO HTTP requests.
			gotDir2, err := toolchain.DownloadAndInstall(
				context.Background(),
				srv.Client(),
				srv.URL+tc.trailing,
				tc.versionArg,
				tc.platform,
				toolchainsDir,
				tmpDir,
			)
			if err != nil {
				t.Fatalf("DownloadAndInstall fast-path call failed: %v", err)
			}
			if gotDir2 != wantDir {
				t.Fatalf("DownloadAndInstall fast-path returned %q, want %q", gotDir2, wantDir)
			}
			if got := reqCount.Load(); got != 2 {
				t.Fatalf("HTTP requests after fast-path call = %d, want 2 (0 new requests)", got)
			}
			assertDirEmpty(t, tmpDir)
		})
	}
}

func TestDownloadAndInstallZipEndToEnd(t *testing.T) {
	root := t.TempDir()
	platform := toolchain.Platform{GOOS: "windows", GOARCH: "amd64"}
	const ver = "22.11.0"

	distName, err := platform.DistDirName(ver)
	if err != nil {
		t.Fatalf("DistDirName: %v", err)
	}
	archiveName, err := platform.ArchiveFilename(ver)
	if err != nil {
		t.Fatalf("ArchiveFilename: %v", err)
	}

	const nodeExeBody = "MZ-windows-node-22.11.0"
	archiveFile := filepath.Join(root, archiveName)
	writeZip(t, archiveFile, []zipEntry{
		{Name: distName + "/", IsDir: true},
		{Name: distName + "/node.exe", Body: nodeExeBody},
		{Name: distName + "/npm.cmd", Body: "@echo off\r\n"},
	})

	archiveBytes, err := os.ReadFile(archiveFile)
	if err != nil {
		t.Fatalf("read zip archive: %v", err)
	}
	shasums := fmt.Sprintf("%s  %s\n", sha256HexBytes(archiveBytes), archiveName)

	var reqCount atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reqCount.Add(1)
		switch r.URL.Path {
		case "/v" + ver + "/SHASUMS256.txt":
			_, _ = w.Write([]byte(shasums))
		case "/v" + ver + "/" + archiveName:
			_, _ = w.Write(archiveBytes)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	toolchainsDir := filepath.Join(root, "toolchains")
	tmpDir := filepath.Join(root, "tmp")

	gotDir, err := toolchain.DownloadAndInstall(
		context.Background(),
		srv.Client(),
		srv.URL,
		ver,
		platform,
		toolchainsDir,
		tmpDir,
	)
	if err != nil {
		t.Fatalf("DownloadAndInstall zip failed: %v", err)
	}

	wantDir := filepath.Join(toolchainsDir, distName)
	if gotDir != wantDir {
		t.Fatalf("DownloadAndInstall returned %q, want %q", gotDir, wantDir)
	}

	gotExe, err := os.ReadFile(filepath.Join(gotDir, platform.NodeBinaryRelPath()))
	if err != nil {
		t.Fatalf("read installed node.exe: %v", err)
	}
	if string(gotExe) != nodeExeBody {
		t.Errorf("installed node.exe = %q, want %q", string(gotExe), nodeExeBody)
	}

	assertDirEmpty(t, tmpDir)
	if got := reqCount.Load(); got != 2 {
		t.Fatalf("HTTP requests = %d, want 2", got)
	}

	// Fast path: zero HTTP requests on second call.
	gotDir2, err := toolchain.DownloadAndInstall(
		context.Background(),
		srv.Client(),
		srv.URL,
		ver,
		platform,
		toolchainsDir,
		tmpDir,
	)
	if err != nil {
		t.Fatalf("DownloadAndInstall zip fast-path failed: %v", err)
	}
	if gotDir2 != wantDir {
		t.Fatalf("fast-path returned %q, want %q", gotDir2, wantDir)
	}
	if got := reqCount.Load(); got != 2 {
		t.Fatalf("HTTP requests after fast-path = %d, want 2", got)
	}
	assertDirEmpty(t, tmpDir)
}

func TestDownloadAndInstallChecksumMismatch(t *testing.T) {
	root := t.TempDir()
	platform := toolchain.Platform{GOOS: "linux", GOARCH: "amd64"}
	const ver = "22.11.0"

	distName, _ := platform.DistDirName(ver)
	archiveName, _ := platform.ArchiveFilename(ver)

	archiveFile := filepath.Join(root, archiveName)
	writeTarGz(t, archiveFile, []tarEntry{
		{Name: distName + "/bin/node", Typeflag: tar.TypeReg, Mode: 0o755, Body: "node"},
	})
	archiveBytes, err := os.ReadFile(archiveFile)
	if err != nil {
		t.Fatalf("read archive: %v", err)
	}

	wrongHash := strings.Repeat("0", 64)
	shasums := fmt.Sprintf("%s  %s\n", wrongHash, archiveName)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v" + ver + "/SHASUMS256.txt":
			_, _ = w.Write([]byte(shasums))
		case "/v" + ver + "/" + archiveName:
			_, _ = w.Write(archiveBytes)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	toolchainsDir := filepath.Join(root, "toolchains")
	tmpDir := filepath.Join(root, "tmp")

	_, err = toolchain.DownloadAndInstall(
		context.Background(),
		srv.Client(),
		srv.URL,
		ver,
		platform,
		toolchainsDir,
		tmpDir,
	)
	if !errors.Is(err, toolchain.ErrChecksumMismatch) {
		t.Fatalf("DownloadAndInstall checksum mismatch error = %v, want wrapping ErrChecksumMismatch", err)
	}

	assertNotExists(t, filepath.Join(toolchainsDir, distName))
	assertDirEmpty(t, tmpDir)
}

func TestDownloadAndInstallMissingSHASUMSEntry(t *testing.T) {
	root := t.TempDir()
	platform := toolchain.Platform{GOOS: "linux", GOARCH: "amd64"}
	const ver = "22.11.0"
	distName, _ := platform.DistDirName(ver)

	var archiveRequested atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v"+ver+"/SHASUMS256.txt" {
			_, _ = w.Write([]byte(strings.Repeat("a", 64) + "  node-v22.11.0-darwin-arm64.tar.gz\n"))
			return
		}
		archiveRequested.Store(true)
		http.NotFound(w, r)
	}))
	defer srv.Close()

	toolchainsDir := filepath.Join(root, "toolchains")
	tmpDir := filepath.Join(root, "tmp")

	_, err := toolchain.DownloadAndInstall(
		context.Background(),
		srv.Client(),
		srv.URL,
		ver,
		platform,
		toolchainsDir,
		tmpDir,
	)
	if err == nil {
		t.Fatal("DownloadAndInstall expected error when archive missing from SHASUMS256.txt, got nil")
	}
	if archiveRequested.Load() {
		t.Error("expected archive not to be downloaded when SHASUMS256.txt lacks entry")
	}
	assertNotExists(t, filepath.Join(toolchainsDir, distName))
	assertDirEmpty(t, tmpDir)
}

func TestDownloadAndInstallHTTP404(t *testing.T) {
	platform := toolchain.Platform{GOOS: "linux", GOARCH: "amd64"}
	const ver = "22.11.0"
	distName, _ := platform.DistDirName(ver)
	archiveName, _ := platform.ArchiveFilename(ver)

	t.Run("shasums_404", func(t *testing.T) {
		root := t.TempDir()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.NotFound(w, r)
		}))
		defer srv.Close()

		toolchainsDir := filepath.Join(root, "toolchains")
		tmpDir := filepath.Join(root, "tmp")

		_, err := toolchain.DownloadAndInstall(
			context.Background(),
			srv.Client(),
			srv.URL,
			ver,
			platform,
			toolchainsDir,
			tmpDir,
		)
		if err == nil {
			t.Fatal("expected error on SHASUMS256.txt 404, got nil")
		}
		assertNotExists(t, filepath.Join(toolchainsDir, distName))
		assertDirEmpty(t, tmpDir)
	})

	t.Run("archive_404", func(t *testing.T) {
		root := t.TempDir()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/v"+ver+"/SHASUMS256.txt" {
				_, _ = w.Write([]byte(strings.Repeat("a", 64) + "  " + archiveName + "\n"))
				return
			}
			http.NotFound(w, r)
		}))
		defer srv.Close()

		toolchainsDir := filepath.Join(root, "toolchains")
		tmpDir := filepath.Join(root, "tmp")

		_, err := toolchain.DownloadAndInstall(
			context.Background(),
			srv.Client(),
			srv.URL,
			ver,
			platform,
			toolchainsDir,
			tmpDir,
		)
		if err == nil {
			t.Fatal("expected error on archive 404, got nil")
		}
		assertNotExists(t, filepath.Join(toolchainsDir, distName))
		assertDirEmpty(t, tmpDir)
	})
}

func TestDownloadAndInstallMaliciousZipSlip(t *testing.T) {
	t.Run("tar_gz_zip_slip_valid_sha256", func(t *testing.T) {
		root := t.TempDir()
		platform := toolchain.Platform{GOOS: "linux", GOARCH: "amd64"}
		const ver = "22.11.0"
		distName, _ := platform.DistDirName(ver)
		archiveName, _ := platform.ArchiveFilename(ver)

		archiveFile := filepath.Join(root, archiveName)
		writeTarGz(t, archiveFile, []tarEntry{
			{Name: distName + "/bin/node", Typeflag: tar.TypeReg, Mode: 0o755, Body: "node"},
			{Name: "../escape.txt", Typeflag: tar.TypeReg, Mode: 0o644, Body: "escaped"},
		})

		archiveBytes, err := os.ReadFile(archiveFile)
		if err != nil {
			t.Fatalf("read malicious tar.gz: %v", err)
		}
		shasums := fmt.Sprintf("%s  %s\n", sha256HexFile(t, archiveFile), archiveName)

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/v" + ver + "/SHASUMS256.txt":
				_, _ = w.Write([]byte(shasums))
			case "/v" + ver + "/" + archiveName:
				_, _ = w.Write(archiveBytes)
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		toolchainsDir := filepath.Join(root, "toolchains")
		tmpDir := filepath.Join(root, "tmp")

		_, err = toolchain.DownloadAndInstall(
			context.Background(),
			srv.Client(),
			srv.URL,
			ver,
			platform,
			toolchainsDir,
			tmpDir,
		)
		if !errors.Is(err, toolchain.ErrInvalidArchivePath) {
			t.Fatalf("DownloadAndInstall malicious tar.gz error = %v, want wrapping ErrInvalidArchivePath", err)
		}

		assertNotExists(t, filepath.Join(toolchainsDir, distName))
		assertNotExists(t, filepath.Join(tmpDir, "escape.txt"))
		assertNotExists(t, filepath.Join(root, "escape.txt"))
		assertDirEmpty(t, tmpDir)
	})

	t.Run("zip_symlink_chain_valid_sha256", func(t *testing.T) {
		root := t.TempDir()
		platform := toolchain.Platform{GOOS: "windows", GOARCH: "amd64"}
		const ver = "22.11.0"
		distName, _ := platform.DistDirName(ver)
		archiveName, _ := platform.ArchiveFilename(ver)

		archiveFile := filepath.Join(root, archiveName)
		writeZip(t, archiveFile, []zipEntry{
			{Name: distName + "/node.exe", Body: "MZ"},
			{Name: "d1/d2/escape", Body: "s1/../outside", SetUnixMode: true, Mode: os.ModeSymlink | 0o777},
			{Name: "d1/d2/s1", Body: "../..", SetUnixMode: true, Mode: os.ModeSymlink | 0o777},
		})

		archiveBytes, err := os.ReadFile(archiveFile)
		if err != nil {
			t.Fatalf("read malicious zip: %v", err)
		}
		shasums := fmt.Sprintf("%s  %s\n", sha256HexFile(t, archiveFile), archiveName)

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/v" + ver + "/SHASUMS256.txt":
				_, _ = w.Write([]byte(shasums))
			case "/v" + ver + "/" + archiveName:
				_, _ = w.Write(archiveBytes)
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		toolchainsDir := filepath.Join(root, "toolchains")
		tmpDir := filepath.Join(root, "tmp")

		_, err = toolchain.DownloadAndInstall(
			context.Background(),
			srv.Client(),
			srv.URL,
			ver,
			platform,
			toolchainsDir,
			tmpDir,
		)
		if !errors.Is(err, toolchain.ErrInvalidArchivePath) {
			t.Fatalf("DownloadAndInstall malicious zip error = %v, want wrapping ErrInvalidArchivePath", err)
		}

		assertNotExists(t, filepath.Join(toolchainsDir, distName))
		assertDirEmpty(t, tmpDir)
	})
}

func TestDownloadAndInstallInvalidArgs(t *testing.T) {
	root := t.TempDir()
	validPlatform := toolchain.Platform{GOOS: "linux", GOARCH: "amd64"}

	cases := []struct {
		name          string
		mirrorURL     string
		version       string
		platform      toolchain.Platform
		toolchainsDir string
		tmpDir        string
	}{
		{
			name:          "empty_mirror",
			mirrorURL:     "   ",
			version:       "22.11.0",
			platform:      validPlatform,
			toolchainsDir: filepath.Join(root, "tc"),
			tmpDir:        filepath.Join(root, "tmp"),
		},
		{
			name:          "empty_toolchains_dir",
			mirrorURL:     "https://example.invalid",
			version:       "22.11.0",
			platform:      validPlatform,
			toolchainsDir: "",
			tmpDir:        filepath.Join(root, "tmp"),
		},
		{
			name:          "empty_tmp_dir",
			mirrorURL:     "https://example.invalid",
			version:       "22.11.0",
			platform:      validPlatform,
			toolchainsDir: filepath.Join(root, "tc"),
			tmpDir:        "",
		},
		{
			name:          "empty_version",
			mirrorURL:     "https://example.invalid",
			version:       "",
			platform:      validPlatform,
			toolchainsDir: filepath.Join(root, "tc"),
			tmpDir:        filepath.Join(root, "tmp"),
		},
		{
			name:          "unsupported_platform",
			mirrorURL:     "https://example.invalid",
			version:       "22.11.0",
			platform:      toolchain.Platform{GOOS: "freebsd", GOARCH: "amd64"},
			toolchainsDir: filepath.Join(root, "tc"),
			tmpDir:        filepath.Join(root, "tmp"),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := toolchain.DownloadAndInstall(
				context.Background(),
				http.DefaultClient,
				tc.mirrorURL,
				tc.version,
				tc.platform,
				tc.toolchainsDir,
				tc.tmpDir,
			); err == nil {
				t.Fatalf("DownloadAndInstall(%s) expected error, got nil", tc.name)
			}
		})
	}
}
