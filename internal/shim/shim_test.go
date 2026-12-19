package shim_test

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
	"reflect"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/tako-dayo8/n1/internal/shim"
	"github.com/tako-dayo8/n1/internal/toolchain"
)

func TestDetectMode(t *testing.T) {
	tests := []struct {
		name  string
		argv0 string
		want  shim.Mode
	}{
		// Node shim cases
		{name: "bare node", argv0: "node", want: shim.ModeNode},
		{name: "posix path node", argv0: "/home/u/.n1/bin/node", want: shim.ModeNode},
		{name: "uppercase node.exe", argv0: "NODE.EXE", want: shim.ModeNode},
		{name: "windows path node.exe", argv0: `C:\Users\u\.n1\bin\node.exe`, want: shim.ModeNode},
		{name: "relative posix node", argv0: "./node", want: shim.ModeNode},
		{name: "mixed case path node.exe", argv0: "/opt/N1/Bin/NoDe.ExE", want: shim.ModeNode},
		{name: "trimmed whitespace node", argv0: "  node  ", want: shim.ModeNode},

		// n1x shim cases
		{name: "bare n1x", argv0: "n1x", want: shim.ModeN1X},
		{name: "posix path n1x", argv0: "/home/u/.n1/bin/n1x", want: shim.ModeN1X},
		{name: "uppercase n1x.exe", argv0: "N1X.exe", want: shim.ModeN1X},
		{name: "windows path n1x.exe", argv0: `C:\n1\bin\n1x.exe`, want: shim.ModeN1X},
		{name: "relative posix n1x", argv0: "./n1x", want: shim.ModeN1X},
		{name: "trimmed whitespace n1x", argv0: "\tn1x\n", want: shim.ModeN1X},

		// npm shim cases
		{name: "bare npm", argv0: "npm", want: shim.ModeNPM},
		{name: "posix path npm", argv0: "/home/u/.n1/bin/npm", want: shim.ModeNPM},
		{name: "uppercase npm", argv0: "NPM", want: shim.ModeNPM},
		{name: "uppercase npm.exe", argv0: "NPM.EXE", want: shim.ModeNPM},
		{name: "windows path npm.exe", argv0: `C:\Users\u\.n1\bin\npm.exe`, want: shim.ModeNPM},
		{name: "relative posix npm", argv0: "./npm", want: shim.ModeNPM},
		{name: "mixed case path npm.exe", argv0: "/opt/N1/Bin/NpM.ExE", want: shim.ModeNPM},
		{name: "trimmed whitespace npm", argv0: "  npm  ", want: shim.ModeNPM},

		// npx shim cases
		{name: "bare npx", argv0: "npx", want: shim.ModeNPX},
		{name: "posix path npx", argv0: "/home/u/.n1/bin/npx", want: shim.ModeNPX},
		{name: "uppercase npx", argv0: "NPX", want: shim.ModeNPX},
		{name: "uppercase npx.exe", argv0: "NPX.exe", want: shim.ModeNPX},
		{name: "windows path npx.exe", argv0: `C:\n1\bin\npx.exe`, want: shim.ModeNPX},
		{name: "relative posix npx", argv0: "./npx", want: shim.ModeNPX},
		{name: "mixed case path npx.exe", argv0: "/opt/N1/Bin/NpX.ExE", want: shim.ModeNPX},
		{name: "trimmed whitespace npx", argv0: "\tnpx\n", want: shim.ModeNPX},

		// Default n1 cases (including non-shimmed tools and blank inputs)
		{name: "bare n1", argv0: "n1", want: shim.ModeN1},
		{name: "posix path n1", argv0: "/usr/local/bin/n1", want: shim.ModeN1},
		{name: "n1.exe", argv0: "n1.exe", want: shim.ModeN1},
		{name: "pnpm not shimmed", argv0: "pnpm", want: shim.ModeN1},
		{name: "yarn not shimmed", argv0: "yarn", want: shim.ModeN1},
		{name: "corepack not shimmed", argv0: "corepack", want: shim.ModeN1},
		{name: "npm-cli suffix mismatch", argv0: "npm-cli", want: shim.ModeN1},
		{name: "npx-helper suffix mismatch", argv0: "npx-helper", want: shim.ModeN1},
		{name: "npm.cmd not stripped", argv0: "npm.cmd", want: shim.ModeN1},
		{name: "double extension npm.exe.bak", argv0: "npm.exe.bak", want: shim.ModeN1},
		{name: "empty string", argv0: "", want: shim.ModeN1},
		{name: "whitespace only", argv0: "  ", want: shim.ModeN1},
		{name: "nodejs prefix mismatch", argv0: "nodejs", want: shim.ModeN1},
		{name: "n1x suffix mismatch", argv0: "n1x-helper", want: shim.ModeN1},
		{name: "double extension node.exe.bak", argv0: "node.exe.bak", want: shim.ModeN1},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := shim.DetectMode(tc.argv0)
			if got != tc.want {
				t.Fatalf("DetectMode(%q) = %q, want %q", tc.argv0, got, tc.want)
			}
		})
	}
}

func TestPrependPath(t *testing.T) {
	sep := string(os.PathListSeparator)
	dir := filepath.Join("/n1", "toolchains", "node-v22.12.0", "bin")

	t.Run("prepends ahead of existing PATH and does not mutate input", func(t *testing.T) {
		orig := []string{
			"FOO=bar",
			"PATH=/usr/local/bin" + sep + "/usr/bin",
			"BAZ=qux",
		}
		snapshot := append([]string(nil), orig...)

		got := shim.PrependPath(orig, dir)
		want := []string{
			"FOO=bar",
			"PATH=" + dir + sep + "/usr/local/bin" + sep + "/usr/bin",
			"BAZ=qux",
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("PrependPath() = %#v, want %#v", got, want)
		}
		if !reflect.DeepEqual(orig, snapshot) {
			t.Fatalf("input slice was mutated: got %#v, want %#v", orig, snapshot)
		}

		// Mutating returned slice must not affect original slice.
		got[0] = "MUTATED=1"
		if orig[0] != "FOO=bar" {
			t.Fatalf("mutating output affected input slice: orig[0] = %q", orig[0])
		}
	})

	t.Run("adds PATH when missing from env", func(t *testing.T) {
		orig := []string{"HOME=/tmp/home", "SHELL=/bin/sh"}
		snapshot := append([]string(nil), orig...)

		got := shim.PrependPath(orig, dir)
		want := []string{"HOME=/tmp/home", "SHELL=/bin/sh", "PATH=" + dir}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("PrependPath() = %#v, want %#v", got, want)
		}
		if !reflect.DeepEqual(orig, snapshot) {
			t.Fatalf("input slice was mutated: got %#v, want %#v", orig, snapshot)
		}

		gotNil := shim.PrependPath(nil, dir)
		if !reflect.DeepEqual(gotNil, []string{"PATH=" + dir}) {
			t.Fatalf("PrependPath(nil, dir) = %#v, want %#v", gotNil, []string{"PATH=" + dir})
		}
	})

	t.Run("preserves case-insensitive PATH key name", func(t *testing.T) {
		for _, key := range []string{"Path", "path", "pAtH"} {
			orig := []string{"A=1", key + "=/usr/bin"}
			got := shim.PrependPath(orig, dir)
			want := []string{"A=1", key + "=" + dir + sep + "/usr/bin"}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("key %q: PrependPath() = %#v, want %#v", key, got, want)
			}
		}
	})

	t.Run("does not duplicate when dir is already first entry", func(t *testing.T) {
		cases := []struct {
			name    string
			pathVal string
		}{
			{name: "exact first with rest", pathVal: dir + sep + "/usr/bin"},
			{name: "exact single entry", pathVal: dir},
			{name: "trailing separator clean match", pathVal: dir + string(os.PathSeparator) + sep + "/usr/bin"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				orig := []string{"PATH=" + tc.pathVal}
				got := shim.PrependPath(orig, dir)
				if !reflect.DeepEqual(got, orig) {
					t.Fatalf("PrependPath() = %#v, want unchanged %#v", got, orig)
				}
			})
		}
	})

	t.Run("prepends when dir appears later in PATH", func(t *testing.T) {
		orig := []string{"PATH=/usr/bin" + sep + dir}
		got := shim.PrependPath(orig, dir)
		want := []string{"PATH=" + dir + sep + "/usr/bin" + sep + dir}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("PrependPath() = %#v, want %#v", got, want)
		}
	})

	t.Run("empty PATH value sets dir without trailing separator", func(t *testing.T) {
		orig := []string{"Path="}
		got := shim.PrependPath(orig, dir)
		want := []string{"Path=" + dir}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("PrependPath() = %#v, want %#v", got, want)
		}
	})

	t.Run("empty dir returns unchanged copy", func(t *testing.T) {
		orig := []string{"PATH=/usr/bin", "FOO=bar"}
		got := shim.PrependPath(orig, "")
		if !reflect.DeepEqual(got, orig) {
			t.Fatalf("PrependPath(orig, \"\") = %#v, want %#v", got, orig)
		}
		got[0] = "PATH=/mutated"
		if orig[0] != "PATH=/usr/bin" {
			t.Fatalf("empty dir did not return independent copy")
		}
	})

	t.Run("ignores malformed entries and non-PATH keys", func(t *testing.T) {
		orig := []string{"MALFORMED", "MYPATH=/opt/bin", "PATH_EXTRA=/extra"}
		got := shim.PrependPath(orig, dir)
		want := []string{"MALFORMED", "MYPATH=/opt/bin", "PATH_EXTRA=/extra", "PATH=" + dir}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("PrependPath() = %#v, want %#v", got, want)
		}
	})
}

func TestInstallShims(t *testing.T) {
	createFakeBinary := func(t *testing.T, p string, content string) string {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", filepath.Dir(p), err)
		}
		if err := os.WriteFile(p, []byte(content), 0o755); err != nil {
			t.Fatalf("write fake binary %s: %v", p, err)
		}
		return p
	}

	readDirNames := func(t *testing.T, dir string) []string {
		t.Helper()
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatalf("ReadDir(%s): %v", dir, err)
		}
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			names = append(names, e.Name())
		}
		sort.Strings(names)
		return names
	}

	expectedShimFileName := func(name string) string {
		if runtime.GOOS == "windows" {
			return name + ".exe"
		}
		return name
	}

	t.Run("ShimNames lists all 4 shims", func(t *testing.T) {
		want := []string{"node", "n1x", "npm", "npx"}
		if !reflect.DeepEqual(shim.ShimNames, want) {
			t.Fatalf("ShimNames = %v, want %v", shim.ShimNames, want)
		}
	})

	t.Run("installs node, n1x, npm, and npx and creates absolute symlinks when target is outside binDir", func(t *testing.T) {
		root := t.TempDir()
		binDir := filepath.Join(root, "n1", "bin")
		target := createFakeBinary(t, filepath.Join(root, "dist", "n1"), "#!/bin/sh\necho n1\n")

		installed, err := shim.InstallShims(binDir, target)
		if err != nil {
			t.Fatalf("InstallShims() unexpected error: %v", err)
		}
		if len(installed) != 4 {
			t.Fatalf("len(installed) = %d, want 4 (%+v)", len(installed), installed)
		}

		gotNames := make([]string, 0, len(installed))
		for _, s := range installed {
			gotNames = append(gotNames, s.Name)
		}
		sort.Strings(gotNames)
		if !reflect.DeepEqual(gotNames, []string{"n1x", "node", "npm", "npx"}) {
			t.Fatalf("installed shim names = %v, want [n1x node npm npx]", gotNames)
		}

		// Verify all 4 shims exist in binDir and out-of-scope tools (pnpm/yarn/corepack) do not.
		dirNames := readDirNames(t, binDir)
		wantDirNames := []string{
			expectedShimFileName("n1x"),
			expectedShimFileName("node"),
			expectedShimFileName("npm"),
			expectedShimFileName("npx"),
		}
		sort.Strings(wantDirNames)
		if !reflect.DeepEqual(dirNames, wantDirNames) {
			t.Fatalf("binDir entries = %v, want %v", dirNames, wantDirNames)
		}
		for _, forbidden := range []string{"pnpm", "yarn", "corepack", "pnpm.exe", "yarn.exe", "corepack.exe"} {
			if _, err := os.Lstat(filepath.Join(binDir, forbidden)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("out-of-scope shim %q should not exist (err=%v)", forbidden, err)
			}
		}

		realTarget, err := filepath.EvalSymlinks(target)
		if err != nil {
			t.Fatalf("EvalSymlinks(%s): %v", target, err)
		}
		absRealTarget, err := filepath.Abs(realTarget)
		if err != nil {
			t.Fatalf("Abs(%s): %v", realTarget, err)
		}

		if runtime.GOOS != "windows" {
			for _, s := range installed {
				if s.Method != "symlink" {
					t.Errorf("shim %s Method = %q, want \"symlink\"", s.Name, s.Method)
				}
				fi, err := os.Lstat(s.Path)
				if err != nil {
					t.Fatalf("Lstat(%s): %v", s.Path, err)
				}
				if fi.Mode()&os.ModeSymlink == 0 {
					t.Errorf("shim %s at %s is not a symlink", s.Name, s.Path)
				}
				linkDest, err := os.Readlink(s.Path)
				if err != nil {
					t.Fatalf("Readlink(%s): %v", s.Path, err)
				}
				if !filepath.IsAbs(linkDest) {
					t.Errorf("shim %s symlink target %q should be absolute", s.Name, linkDest)
				}
				if filepath.Clean(linkDest) != filepath.Clean(absRealTarget) {
					t.Errorf("shim %s symlink target = %q, want %q", s.Name, linkDest, absRealTarget)
				}
			}
		}
	})

	t.Run("resolves symlinked targetBinary to canonical absolute path", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("symlink target resolution check is Unix-specific")
		}
		root := t.TempDir()
		binDir := filepath.Join(root, "bin")
		realBin := createFakeBinary(t, filepath.Join(root, "real", "n1"), "#!/bin/sh\n")
		linkBin := filepath.Join(root, "links", "n1-link")
		if err := os.MkdirAll(filepath.Dir(linkBin), 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.Symlink(realBin, linkBin); err != nil {
			t.Fatalf("Symlink: %v", err)
		}

		installed, err := shim.InstallShims(binDir, linkBin)
		if err != nil {
			t.Fatalf("InstallShims() error: %v", err)
		}

		wantReal, err := filepath.EvalSymlinks(realBin)
		if err != nil {
			t.Fatalf("EvalSymlinks: %v", err)
		}
		for _, s := range installed {
			linkDest, err := os.Readlink(s.Path)
			if err != nil {
				t.Fatalf("Readlink(%s): %v", s.Path, err)
			}
			if filepath.Clean(linkDest) != filepath.Clean(wantReal) {
				t.Errorf("shim %s target = %q, want canonical %q", s.Name, linkDest, wantReal)
			}
		}
	})

	t.Run("creates relative symlinks when targetBinary is inside binDir", func(t *testing.T) {
		root := t.TempDir()
		binDir := filepath.Join(root, "bin")
		n1Name := expectedShimFileName("n1")
		target := createFakeBinary(t, filepath.Join(binDir, n1Name), "#!/bin/sh\necho n1\n")

		installed, err := shim.InstallShims(binDir, target)
		if err != nil {
			t.Fatalf("InstallShims() error: %v", err)
		}
		if len(installed) != 4 {
			t.Fatalf("len(installed) = %d, want 4", len(installed))
		}

		dirNames := readDirNames(t, binDir)
		wantDirNames := []string{
			n1Name,
			expectedShimFileName("n1x"),
			expectedShimFileName("node"),
			expectedShimFileName("npm"),
			expectedShimFileName("npx"),
		}
		sort.Strings(wantDirNames)
		if !reflect.DeepEqual(dirNames, wantDirNames) {
			t.Fatalf("binDir entries = %v, want %v", dirNames, wantDirNames)
		}

		if runtime.GOOS != "windows" {
			wantRealTarget, err := filepath.EvalSymlinks(target)
			if err != nil {
				t.Fatalf("EvalSymlinks: %v", err)
			}
			for _, s := range installed {
				linkDest, err := os.Readlink(s.Path)
				if err != nil {
					t.Fatalf("Readlink(%s): %v", s.Path, err)
				}
				if linkDest != "n1" {
					t.Errorf("shim %s symlink target = %q, want relative \"n1\"", s.Name, linkDest)
				}
				resolved, err := filepath.EvalSymlinks(s.Path)
				if err != nil {
					t.Fatalf("EvalSymlinks(%s): %v", s.Path, err)
				}
				if filepath.Clean(resolved) != filepath.Clean(wantRealTarget) {
					t.Errorf("shim %s resolves to %q, want %q", s.Name, resolved, wantRealTarget)
				}
			}
		}
	})

	t.Run("idempotent and atomic replacement with zero leftover temp files", func(t *testing.T) {
		root := t.TempDir()
		binDir := filepath.Join(root, "bin")
		target1 := createFakeBinary(t, filepath.Join(root, "v1", "n1"), "v1-binary")
		target2 := createFakeBinary(t, filepath.Join(root, "v2", "n1"), "v2-binary")

		// Initial install.
		if _, err := shim.InstallShims(binDir, target1); err != nil {
			t.Fatalf("first InstallShims() error: %v", err)
		}
		// Repeated idempotent install.
		if _, err := shim.InstallShims(binDir, target1); err != nil {
			t.Fatalf("second InstallShims() error: %v", err)
		}

		// Replace node/npm with regular files and n1x/npx with broken symlinks (or regular files on Windows).
		for _, name := range []string{"node", "npm"} {
			p := filepath.Join(binDir, expectedShimFileName(name))
			if err := os.Remove(p); err != nil {
				t.Fatalf("remove %s shim: %v", name, err)
			}
			if err := os.WriteFile(p, []byte("stale "+name+" file"), 0o644); err != nil {
				t.Fatalf("write stale %s file: %v", name, err)
			}
		}
		for _, name := range []string{"n1x", "npx"} {
			p := filepath.Join(binDir, expectedShimFileName(name))
			if err := os.Remove(p); err != nil {
				t.Fatalf("remove %s shim: %v", name, err)
			}
			if runtime.GOOS != "windows" {
				if err := os.Symlink(filepath.Join(root, "does-not-exist", "broken-"+name), p); err != nil {
					t.Fatalf("create broken symlink for %s: %v", name, err)
				}
			} else {
				if err := os.WriteFile(p, []byte("stale "+name+" file"), 0o644); err != nil {
					t.Fatalf("write stale %s file: %v", name, err)
				}
			}
		}

		// Re-install pointing to target2.
		installed, err := shim.InstallShims(binDir, target2)
		if err != nil {
			t.Fatalf("replacement InstallShims() error: %v", err)
		}

		// Verify zero leftover temp files or unexpected entries.
		dirNames := readDirNames(t, binDir)
		wantDirNames := []string{
			expectedShimFileName("n1x"),
			expectedShimFileName("node"),
			expectedShimFileName("npm"),
			expectedShimFileName("npx"),
		}
		sort.Strings(wantDirNames)
		if !reflect.DeepEqual(dirNames, wantDirNames) {
			t.Fatalf("binDir entries after replacement = %v, want %v (leftover temp files?)", dirNames, wantDirNames)
		}

		wantRealTarget2, err := filepath.EvalSymlinks(target2)
		if err != nil {
			t.Fatalf("EvalSymlinks(target2): %v", err)
		}
		for _, s := range installed {
			data, err := os.ReadFile(s.Path)
			if err != nil {
				t.Fatalf("ReadFile(%s): %v", s.Path, err)
			}
			if string(data) != "v2-binary" {
				t.Errorf("shim %s content = %q, want \"v2-binary\"", s.Name, string(data))
			}
			if runtime.GOOS != "windows" {
				linkDest, err := os.Readlink(s.Path)
				if err != nil {
					t.Fatalf("Readlink(%s): %v", s.Path, err)
				}
				if filepath.Clean(linkDest) != filepath.Clean(wantRealTarget2) {
					t.Errorf("shim %s target = %q, want %q", s.Name, linkDest, wantRealTarget2)
				}
			}
		}
	})

	t.Run("error cases", func(t *testing.T) {
		root := t.TempDir()
		binDir := filepath.Join(root, "bin")
		validTarget := createFakeBinary(t, filepath.Join(root, "n1"), "ok")
		dirTarget := filepath.Join(root, "some-dir")
		if err := os.MkdirAll(dirTarget, 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		selfOverwriteTarget := createFakeBinary(t, filepath.Join(binDir, expectedShimFileName("node")), "self")
		selfOverwriteNPM := createFakeBinary(t, filepath.Join(binDir, expectedShimFileName("npm")), "self-npm")
		selfOverwriteNPX := createFakeBinary(t, filepath.Join(binDir, expectedShimFileName("npx")), "self-npx")

		cases := []struct {
			name         string
			binDir       string
			targetBinary string
		}{
			{name: "empty binDir", binDir: "", targetBinary: validTarget},
			{name: "whitespace binDir", binDir: "   ", targetBinary: validTarget},
			{name: "empty targetBinary", binDir: binDir, targetBinary: ""},
			{name: "whitespace targetBinary", binDir: binDir, targetBinary: "  \t "},
			{name: "non-existent targetBinary", binDir: binDir, targetBinary: filepath.Join(root, "missing-n1")},
			{name: "directory as targetBinary", binDir: binDir, targetBinary: dirTarget},
			{name: "targetBinary collides with node shim destination", binDir: binDir, targetBinary: selfOverwriteTarget},
			{name: "targetBinary collides with npm shim destination", binDir: binDir, targetBinary: selfOverwriteNPM},
			{name: "targetBinary collides with npx shim destination", binDir: binDir, targetBinary: selfOverwriteNPX},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				_, err := shim.InstallShims(tc.binDir, tc.targetBinary)
				if err == nil {
					t.Fatalf("InstallShims(%q, %q) expected error, got nil", tc.binDir, tc.targetBinary)
				}
			})
		}
	})
}

func TestExecBinary_EmptyPath(t *testing.T) {
	for _, bin := range []string{"", "   ", "\t\n"} {
		code, err := shim.ExecBinary(bin, []string{"-v"}, os.Environ())
		if err == nil {
			t.Fatalf("ExecBinary(%q) expected error, got nil", bin)
		}
		if code == 0 {
			t.Fatalf("ExecBinary(%q) expected non-zero exit code, got 0", bin)
		}
	}
}

type mockNodeRelease struct {
	Version string `json:"version"`
	Date    string `json:"date"`
	LTS     any    `json:"lts"`
}

type mockNodeMirror struct {
	t        *testing.T
	platform toolchain.Platform
	server   *httptest.Server

	mu       sync.RWMutex
	releases []mockNodeRelease
	archives map[string][]byte
	shasums  map[string]string

	indexHits   atomic.Int64
	archiveHits atomic.Int64
}

func newMockNodeMirror(t *testing.T, releases []mockNodeRelease) *mockNodeMirror {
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

		archiveBytes := buildFakeNodeArchive(t, m.platform, clean)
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

func (m *mockNodeMirror) URL() string {
	return m.server.URL
}

func (m *mockNodeMirror) handleHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/index.json" {
		m.indexHits.Add(1)
		m.mu.RLock()
		releases := make([]mockNodeRelease, len(m.releases))
		copy(releases, m.releases)
		m.mu.RUnlock()

		body, err := json.Marshal(releases)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
		return
	}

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
		shasumText, ok := m.shasums[ver]
		if !ok {
			http.NotFound(w, r)
			return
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

func buildFakeNodeArchive(t *testing.T, platform toolchain.Platform, version string) []byte {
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

		if err := tw.WriteHeader(&tar.Header{
			Name:     distDir + "/",
			Mode:     0o755,
			Typeflag: tar.TypeDir,
		}); err != nil {
			t.Fatalf("write tar root dir: %v", err)
		}

		if binRel := platform.BinDirRelPath(); binRel != "" {
			if err := tw.WriteHeader(&tar.Header{
				Name:     distDir + "/" + filepath.ToSlash(binRel) + "/",
				Mode:     0o755,
				Typeflag: tar.TypeDir,
			}); err != nil {
				t.Fatalf("write tar bin dir: %v", err)
			}
		}

		if err := tw.WriteHeader(&tar.Header{
			Name:     nodeEntry,
			Mode:     0o755,
			Size:     int64(len(fakeNodeBody)),
			Typeflag: tar.TypeReg,
		}); err != nil {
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
		t.Fatalf("unsupported archive ext %q", ext)
	}

	return buf.Bytes()
}

func isolateShimEnv(t *testing.T, mirrorURL string) string {
	t.Helper()

	root := t.TempDir()
	n1Home := filepath.Join(root, "n1home")
	fakeHome := filepath.Join(root, "home")
	if err := os.MkdirAll(fakeHome, 0o755); err != nil {
		t.Fatalf("mkdir fakeHome: %v", err)
	}

	t.Setenv("N1_HOME", n1Home)
	t.Setenv("N1_NODE_MIRROR", mirrorURL)
	t.Setenv("HOME", fakeHome)
	t.Setenv("USERPROFILE", fakeHome)
	t.Setenv("SHELL", "/bin/sh")
	return n1Home
}

func expectedToolchainPaths(t *testing.T, n1Home, version string) (nodeBin, binDir string) {
	t.Helper()
	p := toolchain.CurrentPlatform()
	distName, err := p.DistDirName(version)
	if err != nil {
		t.Fatalf("DistDirName(%q): %v", version, err)
	}
	dir := filepath.Join(n1Home, "toolchains", distName)
	nodeBin = filepath.Join(dir, p.NodeBinaryRelPath())
	binDir = dir
	if rel := p.BinDirRelPath(); rel != "" {
		binDir = filepath.Join(dir, rel)
	}
	return nodeBin, binDir
}

func firstPathEntry(env []string) (string, bool) {
	sep := string(os.PathListSeparator)
	for _, entry := range env {
		key, val, ok := strings.Cut(entry, "=")
		if !ok || !strings.EqualFold(key, "PATH") {
			continue
		}
		first, _, _ := strings.Cut(val, sep)
		return first, true
	}
	return "", false
}

func assertShimProgressStderr(t *testing.T, stderr, version string) {
	t.Helper()
	if strings.Contains(stderr, "\r") {
		t.Errorf("expected non-TTY shim stderr without carriage return, got %q", stderr)
	}
	if strings.Contains(stderr, "\033") {
		t.Errorf("expected non-TTY shim stderr without ANSI escapes, got %q", stderr)
	}
	for _, want := range []string{
		"Downloading Node.js v" + version,
		"Downloaded Node.js v" + version,
		"Verifying SHA-256...",
		"Extracting Node.js v" + version + "...",
	} {
		if !strings.Contains(stderr, want) {
			t.Errorf("expected shim stderr to contain %q, got:\n%s", want, stderr)
		}
	}
}

func TestRunNodeShim(t *testing.T) {
	defaultReleases := []mockNodeRelease{
		{Version: "v23.5.0", Date: "2025-01-01", LTS: false},
		{Version: "v22.12.0", Date: "2024-12-01", LTS: "Jod"},
		{Version: "v20.18.0", Date: "2024-10-01", LTS: "Iron"},
	}

	t.Run("auto-downloads missing version, prepends BinDir to PATH, passes args and propagates exit codes", func(t *testing.T) {
		mirror := newMockNodeMirror(t, defaultReleases)
		n1Home := isolateShimEnv(t, mirror.URL())

		projDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(projDir, ".node-version"), []byte("20.18.0\n"), 0o644); err != nil {
			t.Fatalf("write .node-version: %v", err)
		}

		wantNodeBin, wantBinDir := expectedToolchainPaths(t, n1Home, "20.18.0")

		var gotBin string
		var gotArgs []string
		var gotEnv []string
		var stderr bytes.Buffer

		cliArgs := []string{"-e", "console.log('hi')", "--no-warnings"}
		code := shim.RunNodeShim(context.Background(), cliArgs, projDir, &stderr, func(binary string, args []string, env []string) (int, error) {
			gotBin = binary
			gotArgs = append([]string(nil), args...)
			gotEnv = append([]string(nil), env...)
			return 0, nil
		})

		if code != 0 {
			t.Fatalf("RunNodeShim() exit code = %d, want 0 (stderr=%q)", code, stderr.String())
		}
		assertShimProgressStderr(t, stderr.String(), "20.18.0")
		if mirror.archiveHits.Load() != 1 {
			t.Errorf("archiveHits = %d, want 1", mirror.archiveHits.Load())
		}
		if filepath.Clean(gotBin) != filepath.Clean(wantNodeBin) {
			t.Errorf("exec binary = %q, want %q", gotBin, wantNodeBin)
		}
		if _, err := os.Stat(gotBin); err != nil {
			t.Errorf("expected downloaded node binary at %s to exist: %v", gotBin, err)
		}
		if !reflect.DeepEqual(gotArgs, cliArgs) {
			t.Errorf("exec args = %#v, want %#v", gotArgs, cliArgs)
		}
		firstDir, found := firstPathEntry(gotEnv)
		if !found {
			t.Fatalf("PATH missing from exec env")
		}
		if filepath.Clean(firstDir) != filepath.Clean(wantBinDir) {
			t.Errorf("first PATH entry = %q, want %q", firstDir, wantBinDir)
		}

		// Second call should reuse installed toolchain (no re-download) and propagate non-zero exit code 42.
		stderr.Reset()
		wantArgs2 := []string{"--version"}
		code2 := shim.RunNodeShim(context.Background(), wantArgs2, projDir, &stderr, func(binary string, args []string, env []string) (int, error) {
			gotBin = binary
			gotArgs = append([]string(nil), args...)
			return 42, nil
		})
		if code2 != 42 {
			t.Fatalf("RunNodeShim() second call exit code = %d, want 42 (stderr=%q)", code2, stderr.String())
		}
		if stderr.Len() != 0 {
			t.Errorf("expected empty stderr on cached re-exec, got %q", stderr.String())
		}
		if mirror.archiveHits.Load() != 1 {
			t.Errorf("archiveHits after cached run = %d, want 1", mirror.archiveHits.Load())
		}
		if !reflect.DeepEqual(gotArgs, wantArgs2) {
			t.Errorf("second call args = %#v, want %#v", gotArgs, wantArgs2)
		}
	})

	t.Run("switching .node-version routes to different NodeBin", func(t *testing.T) {
		mirror := newMockNodeMirror(t, defaultReleases)
		n1Home := isolateShimEnv(t, mirror.URL())

		projDir := t.TempDir()
		nodeVerFile := filepath.Join(projDir, ".node-version")
		if err := os.WriteFile(nodeVerFile, []byte("20.18.0\n"), 0o644); err != nil {
			t.Fatalf("write .node-version: %v", err)
		}

		var bin1, bin2 string
		var path1, path2 string
		var stderr bytes.Buffer

		code1 := shim.RunNodeShim(context.Background(), []string{"-v"}, projDir, &stderr, func(binary string, args []string, env []string) (int, error) {
			bin1 = binary
			path1, _ = firstPathEntry(env)
			return 0, nil
		})
		if code1 != 0 {
			t.Fatalf("first RunNodeShim() = %d, stderr=%q", code1, stderr.String())
		}
		assertShimProgressStderr(t, stderr.String(), "20.18.0")

		// Switch pinned version to 22.12.0.
		if err := os.WriteFile(nodeVerFile, []byte("22.12.0\n"), 0o644); err != nil {
			t.Fatalf("update .node-version: %v", err)
		}
		stderr.Reset()

		code2 := shim.RunNodeShim(context.Background(), []string{"-v"}, projDir, &stderr, func(binary string, args []string, env []string) (int, error) {
			bin2 = binary
			path2, _ = firstPathEntry(env)
			return 0, nil
		})
		if code2 != 0 {
			t.Fatalf("second RunNodeShim() = %d, stderr=%q", code2, stderr.String())
		}
		assertShimProgressStderr(t, stderr.String(), "22.12.0")

		wantBin1, wantPath1 := expectedToolchainPaths(t, n1Home, "20.18.0")
		wantBin2, wantPath2 := expectedToolchainPaths(t, n1Home, "22.12.0")

		if filepath.Clean(bin1) != filepath.Clean(wantBin1) {
			t.Errorf("first binary = %q, want %q", bin1, wantBin1)
		}
		if filepath.Clean(path1) != filepath.Clean(wantPath1) {
			t.Errorf("first PATH[0] = %q, want %q", path1, wantPath1)
		}
		if filepath.Clean(bin2) != filepath.Clean(wantBin2) {
			t.Errorf("second binary = %q, want %q", bin2, wantBin2)
		}
		if filepath.Clean(path2) != filepath.Clean(wantPath2) {
			t.Errorf("second PATH[0] = %q, want %q", path2, wantPath2)
		}
		if bin1 == bin2 {
			t.Fatalf("expected different NodeBin paths after switching .node-version, both were %q", bin1)
		}
	})

	t.Run("fallback to latest LTS writes notice to stderr and auto-downloads", func(t *testing.T) {
		mirror := newMockNodeMirror(t, defaultReleases)
		n1Home := isolateShimEnv(t, mirror.URL())

		emptyProjDir := t.TempDir()
		var gotBin string
		var gotEnv []string
		var stderr bytes.Buffer

		code := shim.RunNodeShim(context.Background(), []string{"-v"}, emptyProjDir, &stderr, func(binary string, args []string, env []string) (int, error) {
			gotBin = binary
			gotEnv = append([]string(nil), env...)
			return 0, nil
		})
		if code != 0 {
			t.Fatalf("RunNodeShim() exit code = %d, want 0 (stderr=%q)", code, stderr.String())
		}

		// Latest LTS among defaultReleases is v22.12.0 (v23.5.0 is non-LTS).
		wantBin, wantBinDir := expectedToolchainPaths(t, n1Home, "22.12.0")
		if filepath.Clean(gotBin) != filepath.Clean(wantBin) {
			t.Errorf("exec binary = %q, want latest LTS %q", gotBin, wantBin)
		}
		firstDir, found := firstPathEntry(gotEnv)
		if !found || filepath.Clean(firstDir) != filepath.Clean(wantBinDir) {
			t.Errorf("first PATH entry = %q (found=%v), want %q", firstDir, found, wantBinDir)
		}
		if mirror.archiveHits.Load() != 1 {
			t.Errorf("archiveHits = %d, want 1", mirror.archiveHits.Load())
		}

		notice := stderr.String()
		if !strings.Contains(notice, "LTS") || !strings.Contains(notice, "22.12.0") {
			t.Errorf("stderr notice = %q, want mention of LTS fallback and version 22.12.0", notice)
		}
		assertShimProgressStderr(t, notice, "22.12.0")
	})

	t.Run("error from ExecFunc prints error to stderr and returns non-zero", func(t *testing.T) {
		mirror := newMockNodeMirror(t, defaultReleases)
		_ = isolateShimEnv(t, mirror.URL())

		projDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(projDir, ".node-version"), []byte("20.18.0\n"), 0o644); err != nil {
			t.Fatalf("write .node-version: %v", err)
		}

		// Case 1: ExecFunc returns (0, err) -> RunNodeShim normalizes exit code to 1.
		var stderr1 bytes.Buffer
		code1 := shim.RunNodeShim(context.Background(), []string{"-v"}, projDir, &stderr1, func(binary string, args []string, env []string) (int, error) {
			return 0, errors.New("launch failure")
		})
		if code1 == 0 {
			t.Fatalf("RunNodeShim() returned 0 on ExecFunc error, want non-zero")
		}
		if !strings.Contains(stderr1.String(), "launch failure") {
			t.Errorf("stderr = %q, want it to contain \"launch failure\"", stderr1.String())
		}

		// Case 2: ExecFunc returns (126, err) -> RunNodeShim preserves non-zero exit code 126.
		var stderr2 bytes.Buffer
		code2 := shim.RunNodeShim(context.Background(), []string{"-v"}, projDir, &stderr2, func(binary string, args []string, env []string) (int, error) {
			return 126, errors.New("permission denied")
		})
		if code2 != 126 {
			t.Fatalf("RunNodeShim() returned %d, want 126", code2)
		}
		if !strings.Contains(stderr2.String(), "permission denied") {
			t.Errorf("stderr = %q, want it to contain \"permission denied\"", stderr2.String())
		}
	})

	t.Run("unresolvable version prints error to stderr and returns 1", func(t *testing.T) {
		mirror := newMockNodeMirror(t, defaultReleases)
		_ = isolateShimEnv(t, mirror.URL())

		projDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(projDir, ".node-version"), []byte("99.99.99\n"), 0o644); err != nil {
			t.Fatalf("write .node-version: %v", err)
		}

		execCalled := false
		var stderr bytes.Buffer
		code := shim.RunNodeShim(context.Background(), []string{"-v"}, projDir, &stderr, func(binary string, args []string, env []string) (int, error) {
			execCalled = true
			return 0, nil
		})
		if code != 1 {
			t.Fatalf("RunNodeShim() exit code = %d, want 1", code)
		}
		if execCalled {
			t.Fatalf("ExecFunc should not be called when version is unresolvable")
		}
		if strings.TrimSpace(stderr.String()) == "" {
			t.Fatalf("expected error message on stderr, got empty output")
		}
	})

	t.Run("nil context succeeds and self-exec guard refuses recursive exec", func(t *testing.T) {
		mirror := newMockNodeMirror(t, defaultReleases)
		n1Home := isolateShimEnv(t, mirror.URL())

		projDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(projDir, ".node-version"), []byte("20.18.0\n"), 0o644); err != nil {
			t.Fatalf("write .node-version: %v", err)
		}

		// Verify nil context is handled gracefully.
		var stderr bytes.Buffer
		//nolint:staticcheck // intentionally testing nil context handling
		code := shim.RunNodeShim(nil, []string{"-v"}, projDir, &stderr, func(binary string, args []string, env []string) (int, error) {
			return 0, nil
		})
		if code != 0 {
			t.Fatalf("RunNodeShim(nil, ...) exit code = %d, want 0 (stderr=%q)", code, stderr.String())
		}

		if runtime.GOOS == "windows" {
			return
		}

		// Point installed node binary to os.Executable() to verify self-exec guard.
		exePath, err := os.Executable()
		if err != nil {
			t.Fatalf("os.Executable(): %v", err)
		}
		nodeBin, _ := expectedToolchainPaths(t, n1Home, "20.18.0")
		if err := os.Remove(nodeBin); err != nil {
			t.Fatalf("remove fake node bin: %v", err)
		}
		if err := os.Symlink(exePath, nodeBin); err != nil {
			t.Fatalf("symlink nodeBin to self: %v", err)
		}

		execCalled := false
		stderr.Reset()
		guardCode := shim.RunNodeShim(context.Background(), []string{"-v"}, projDir, &stderr, func(binary string, args []string, env []string) (int, error) {
			execCalled = true
			return 0, nil
		})
		if guardCode != 1 {
			t.Fatalf("self-exec guard exit code = %d, want 1", guardCode)
		}
		if execCalled {
			t.Fatalf("ExecFunc must not be invoked when resolved NodeBin points to current executable")
		}
		if !strings.Contains(stderr.String(), "refusing to exec self") {
			t.Errorf("stderr = %q, want self-exec refusal message", stderr.String())
		}
	})
}
