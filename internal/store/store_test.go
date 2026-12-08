package store_test

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"errors"
	"fmt"
	"hash"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/tako-dayo8/n1/internal/store"
)

type tarEntry struct {
	Name     string
	Typeflag byte
	Body     string
	Mode     int64
	Linkname string
}

func buildTarGz(t *testing.T, dstPath string, entries []tarEntry) string {
	t.Helper()

	if err := os.MkdirAll(filepath.Dir(dstPath), 0o755); err != nil {
		t.Fatalf("mkdir for tarball %s: %v", dstPath, err)
	}
	f, err := os.Create(dstPath)
	if err != nil {
		t.Fatalf("create tarball %s: %v", dstPath, err)
	}
	gzw := gzip.NewWriter(f)
	tw := tar.NewWriter(gzw)

	for _, e := range entries {
		typeflag := e.Typeflag
		if typeflag == 0 {
			typeflag = tar.TypeReg
		}
		mode := e.Mode
		if mode == 0 {
			if typeflag == tar.TypeDir {
				mode = 0o755
			} else {
				mode = 0o644
			}
		}
		hdr := &tar.Header{
			Name:     e.Name,
			Typeflag: typeflag,
			Mode:     mode,
			Linkname: e.Linkname,
		}
		if typeflag == tar.TypeReg {
			hdr.Size = int64(len(e.Body))
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatalf("write tar header %q: %v", e.Name, err)
		}
		if typeflag == tar.TypeReg && len(e.Body) > 0 {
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
		t.Fatalf("close tarball file: %v", err)
	}
	return dstPath
}

func computeSRI(t *testing.T, filePath, algo string) string {
	t.Helper()

	data, err := os.ReadFile(filePath)
	if err != nil {
		t.Fatalf("read %s for SRI: %v", filePath, err)
	}
	var h hash.Hash
	switch strings.ToLower(algo) {
	case "sha512":
		h = sha512.New()
	case "sha256":
		h = sha256.New()
	case "sha1":
		h = sha1.New()
	default:
		t.Fatalf("unknown test SRI algo %q", algo)
	}
	_, _ = h.Write(data)
	return algo + "-" + base64.StdEncoding.EncodeToString(h.Sum(nil))
}

func assertDirEmptyOrMissing(t *testing.T, dir string) {
	t.Helper()

	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	if err != nil {
		t.Fatalf("readdir %s: %v", dir, err)
	}
	if len(entries) != 0 {
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Errorf("expected %s to be clean/empty, found: %v", dir, names)
	}
}

func TestVerifyIntegrityValidAlgorithms(t *testing.T) {
	tmp := t.TempDir()
	filePath := filepath.Join(tmp, "payload.tgz")
	if err := os.WriteFile(filePath, []byte("deterministic-tarball-content-v1"), 0o644); err != nil {
		t.Fatalf("write payload: %v", err)
	}

	cases := []struct {
		name      string
		integrity string
	}{
		{"sha512", computeSRI(t, filePath, "sha512")},
		{"sha256", computeSRI(t, filePath, "sha256")},
		{"sha1", computeSRI(t, filePath, "sha1")},
		{"uppercase_algo", computeSRI(t, filePath, "SHA512")},
		{"surrounding_whitespace", "  \t" + computeSRI(t, filePath, "sha256") + "\n "},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := store.VerifyIntegrity(filePath, tc.integrity); err != nil {
				t.Errorf("VerifyIntegrity(%q) unexpected error: %v", tc.integrity, err)
			}
		})
	}
}

func TestVerifyIntegrityMultiHashSelectsStrongest(t *testing.T) {
	tmp := t.TempDir()
	filePath := filepath.Join(tmp, "payload.tgz")
	if err := os.WriteFile(filePath, []byte("multi-hash-test-payload"), 0o644); err != nil {
		t.Fatalf("write payload: %v", err)
	}

	otherPath := filepath.Join(tmp, "other.tgz")
	if err := os.WriteFile(otherPath, []byte("completely-different-payload"), 0o644); err != nil {
		t.Fatalf("write other payload: %v", err)
	}

	goodSHA512 := computeSRI(t, filePath, "sha512")
	goodSHA256 := computeSRI(t, filePath, "sha256")
	goodSHA1 := computeSRI(t, filePath, "sha1")

	badSHA512 := computeSRI(t, otherPath, "sha512")
	badSHA256 := computeSRI(t, otherPath, "sha256")
	badSHA1 := computeSRI(t, otherPath, "sha1")

	t.Run("sha512_beats_bad_sha1", func(t *testing.T) {
		sri := badSHA1 + " " + goodSHA512
		if err := store.VerifyIntegrity(filePath, sri); err != nil {
			t.Fatalf("expected sha512 to be chosen over sha1, got error: %v", err)
		}
	})

	t.Run("bad_sha512_overrides_good_sha1", func(t *testing.T) {
		sri := goodSHA1 + " " + badSHA512
		err := store.VerifyIntegrity(filePath, sri)
		if !errors.Is(err, store.ErrIntegrityMismatch) {
			t.Fatalf("expected ErrIntegrityMismatch when strongest sha512 mismatches (even with valid sha1), got: %v", err)
		}
	})

	t.Run("bad_sha256_overrides_good_sha1", func(t *testing.T) {
		sri := goodSHA1 + " " + badSHA256
		err := store.VerifyIntegrity(filePath, sri)
		if !errors.Is(err, store.ErrIntegrityMismatch) {
			t.Fatalf("expected ErrIntegrityMismatch when strongest sha256 mismatches, got: %v", err)
		}
	})

	t.Run("sha512_beats_bad_sha256", func(t *testing.T) {
		sri := badSHA256 + " " + goodSHA512
		if err := store.VerifyIntegrity(filePath, sri); err != nil {
			t.Fatalf("expected sha512 to win over sha256, got error: %v", err)
		}
	})

	t.Run("unsupported_algo_ignored_when_supported_present", func(t *testing.T) {
		sri := "sha384-AAAA " + goodSHA256
		if err := store.VerifyIntegrity(filePath, sri); err != nil {
			t.Fatalf("expected unsupported sha384 to be ignored and sha256 verified, got: %v", err)
		}
	})

	t.Run("multiple_same_strongest_algo_any_matches", func(t *testing.T) {
		sri := badSHA512 + " " + goodSHA512
		if err := store.VerifyIntegrity(filePath, sri); err != nil {
			t.Fatalf("expected matching candidate among strongest sha512 tokens to pass, got: %v", err)
		}
	})
}

func TestVerifyIntegrityTamperedFile(t *testing.T) {
	for _, algo := range []string{"sha512", "sha256", "sha1"} {
		t.Run(algo, func(t *testing.T) {
			tmp := t.TempDir()
			filePath := filepath.Join(tmp, "pkg.tgz")
			orig := []byte("original-package-bytes-12345")
			if err := os.WriteFile(filePath, orig, 0o644); err != nil {
				t.Fatalf("write file: %v", err)
			}
			sri := computeSRI(t, filePath, algo)

			tampered := append([]byte(nil), orig...)
			tampered[len(tampered)-1] ^= 0xff
			if err := os.WriteFile(filePath, tampered, 0o644); err != nil {
				t.Fatalf("write tampered file: %v", err)
			}

			err := store.VerifyIntegrity(filePath, sri)
			if !errors.Is(err, store.ErrIntegrityMismatch) {
				t.Fatalf("expected ErrIntegrityMismatch for tampered file (%s), got: %v", algo, err)
			}
		})
	}
}

func TestVerifyIntegrityInvalidInputs(t *testing.T) {
	tmp := t.TempDir()
	filePath := filepath.Join(tmp, "payload.tgz")
	if err := os.WriteFile(filePath, []byte("hello"), 0o644); err != nil {
		t.Fatalf("write payload: %v", err)
	}

	cases := []struct {
		name      string
		filePath  string
		integrity string
	}{
		{"empty_string", filePath, ""},
		{"whitespace_only", filePath, "   \t\n  "},
		{"missing_hyphen", filePath, "sha512abcdef"},
		{"empty_algo", filePath, "-AAAA"},
		{"empty_digest", filePath, "sha512-"},
		{"invalid_base64", filePath, "sha256-!!!not-base64!!!"},
		{"unsupported_md5", filePath, "md5-XUFAKrxLKna5cZ2REBfFkg=="},
		{"unsupported_sha384", filePath, "sha384-ol7t4Q=="},
		{"missing_file", filepath.Join(tmp, "nonexistent.tgz"), computeSRI(t, filePath, "sha512")},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := store.VerifyIntegrity(tc.filePath, tc.integrity)
			if err == nil {
				t.Fatalf("expected error for %s, got nil", tc.name)
			}
			if errors.Is(err, store.ErrIntegrityMismatch) {
				t.Errorf("expected non-mismatch error for %s, got ErrIntegrityMismatch: %v", tc.name, err)
			}
		})
	}
}

func TestExtractTarballStripFirstNormalCases(t *testing.T) {
	t.Run("npm_package_prefix_and_permissions", func(t *testing.T) {
		tmp := t.TempDir()
		tgz := buildTarGz(t, filepath.Join(tmp, "npm.tgz"), []tarEntry{
			{Name: "package/", Typeflag: tar.TypeDir, Mode: 0o755},
			{Name: "package/package.json", Body: `{"name":"demo","version":"1.0.0"}`, Mode: 0o644},
			{Name: "package/bin/", Typeflag: tar.TypeDir, Mode: 0o755},
			{Name: "package/bin/cli.sh", Body: "#!/bin/sh\necho hi\n", Mode: 0o755},
			{Name: "package/lib/index.js", Body: "module.exports = 42;\n", Mode: 0o644},
		})

		dest := filepath.Join(tmp, "out")
		if err := store.ExtractTarballStripFirst(tgz, dest); err != nil {
			t.Fatalf("ExtractTarballStripFirst failed: %v", err)
		}

		// Ensure "package" wrapper directory was stripped.
		if _, err := os.Stat(filepath.Join(dest, "package")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("expected leading package/ dir to be stripped, stat err=%v", err)
		}

		gotJSON, err := os.ReadFile(filepath.Join(dest, "package.json"))
		if err != nil {
			t.Fatalf("read package.json: %v", err)
		}
		if string(gotJSON) != `{"name":"demo","version":"1.0.0"}` {
			t.Errorf("package.json = %q", string(gotJSON))
		}

		gotJS, err := os.ReadFile(filepath.Join(dest, "lib", "index.js"))
		if err != nil {
			t.Fatalf("read lib/index.js: %v", err)
		}
		if string(gotJS) != "module.exports = 42;\n" {
			t.Errorf("lib/index.js = %q", string(gotJS))
		}

		if runtime.GOOS != "windows" {
			cliInfo, err := os.Stat(filepath.Join(dest, "bin", "cli.sh"))
			if err != nil {
				t.Fatalf("stat bin/cli.sh: %v", err)
			}
			if cliInfo.Mode().Perm() != 0o755 {
				t.Errorf("bin/cli.sh perm = %o, want 755", cliInfo.Mode().Perm())
			}

			jsInfo, err := os.Stat(filepath.Join(dest, "lib", "index.js"))
			if err != nil {
				t.Fatalf("stat lib/index.js: %v", err)
			}
			if jsInfo.Mode().Perm() != 0o644 {
				t.Errorf("lib/index.js perm = %o, want 644", jsInfo.Mode().Perm())
			}
		}
	})

	t.Run("dot_slash_package_prefix", func(t *testing.T) {
		tmp := t.TempDir()
		tgz := buildTarGz(t, filepath.Join(tmp, "dotslash.tgz"), []tarEntry{
			{Name: "./package/", Typeflag: tar.TypeDir},
			{Name: "./package/index.js", Body: "exports.ok = true;"},
			{Name: "././package/sub/data.txt", Body: "nested"},
		})

		dest := filepath.Join(tmp, "out")
		if err := store.ExtractTarballStripFirst(tgz, dest); err != nil {
			t.Fatalf("ExtractTarballStripFirst failed: %v", err)
		}

		got, err := os.ReadFile(filepath.Join(dest, "index.js"))
		if err != nil || string(got) != "exports.ok = true;" {
			t.Fatalf("index.js = %q, err = %v", string(got), err)
		}
		gotNested, err := os.ReadFile(filepath.Join(dest, "sub", "data.txt"))
		if err != nil || string(gotNested) != "nested" {
			t.Fatalf("sub/data.txt = %q, err = %v", string(gotNested), err)
		}
	})

	t.Run("arbitrary_top_dir_stripped", func(t *testing.T) {
		tmp := t.TempDir()
		tgz := buildTarGz(t, filepath.Join(tmp, "custom.tgz"), []tarEntry{
			{Name: "my-pkg-1.2.3/", Typeflag: tar.TypeDir},
			{Name: "my-pkg-1.2.3/src/main.js", Body: "console.log('ok');"},
		})

		dest := filepath.Join(tmp, "out")
		if err := store.ExtractTarballStripFirst(tgz, dest); err != nil {
			t.Fatalf("ExtractTarballStripFirst failed: %v", err)
		}

		got, err := os.ReadFile(filepath.Join(dest, "src", "main.js"))
		if err != nil || string(got) != "console.log('ok');" {
			t.Fatalf("src/main.js = %q, err = %v", string(got), err)
		}
		if _, err := os.Stat(filepath.Join(dest, "my-pkg-1.2.3")); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("expected arbitrary top dir to be stripped, stat err=%v", err)
		}
	})

	t.Run("root_level_regular_file_preserved", func(t *testing.T) {
		tmp := t.TempDir()
		tgz := buildTarGz(t, filepath.Join(tmp, "flat.tgz"), []tarEntry{
			{Name: "index.js", Body: "root-file"},
			{Name: "./standalone.txt", Body: "dot-root-file"},
		})

		dest := filepath.Join(tmp, "out")
		if err := store.ExtractTarballStripFirst(tgz, dest); err != nil {
			t.Fatalf("ExtractTarballStripFirst failed: %v", err)
		}

		got1, err := os.ReadFile(filepath.Join(dest, "index.js"))
		if err != nil || string(got1) != "root-file" {
			t.Fatalf("index.js = %q, err = %v", string(got1), err)
		}
		got2, err := os.ReadFile(filepath.Join(dest, "standalone.txt"))
		if err != nil || string(got2) != "dot-root-file" {
			t.Fatalf("standalone.txt = %q, err = %v", string(got2), err)
		}
	})

	t.Run("valid_relative_symlink_and_hardlink_inside_package", func(t *testing.T) {
		tmp := t.TempDir()
		tgz := buildTarGz(t, filepath.Join(tmp, "links.tgz"), []tarEntry{
			{Name: "package/lib/tool.js", Body: "tool-content", Mode: 0o755},
			{Name: "package/bin/tool", Typeflag: tar.TypeSymlink, Linkname: "../lib/tool.js"},
			{Name: "package/orig.txt", Body: "hardlinked-body", Mode: 0o644},
			{Name: "package/alias.txt", Typeflag: tar.TypeLink, Linkname: "package/orig.txt"},
		})

		dest := filepath.Join(tmp, "out")
		if err := store.ExtractTarballStripFirst(tgz, dest); err != nil {
			t.Fatalf("ExtractTarballStripFirst failed: %v", err)
		}

		symPath := filepath.Join(dest, "bin", "tool")
		symInfo, err := os.Lstat(symPath)
		if err != nil {
			t.Fatalf("lstat symlink: %v", err)
		}
		if symInfo.Mode()&os.ModeSymlink == 0 {
			t.Fatalf("expected %s to be a symlink", symPath)
		}
		linkTarget, err := os.Readlink(symPath)
		if err != nil {
			t.Fatalf("readlink: %v", err)
		}
		if filepath.ToSlash(linkTarget) != "../lib/tool.js" {
			t.Errorf("symlink target = %q, want ../lib/tool.js", linkTarget)
		}
		gotSymBody, err := os.ReadFile(symPath)
		if err != nil || string(gotSymBody) != "tool-content" {
			t.Fatalf("read through symlink = %q, err = %v", string(gotSymBody), err)
		}

		origInfo, err := os.Stat(filepath.Join(dest, "orig.txt"))
		if err != nil {
			t.Fatalf("stat orig.txt: %v", err)
		}
		aliasInfo, err := os.Stat(filepath.Join(dest, "alias.txt"))
		if err != nil {
			t.Fatalf("stat alias.txt: %v", err)
		}
		if !os.SameFile(origInfo, aliasInfo) {
			t.Errorf("expected alias.txt to be hardlinked to orig.txt")
		}
		gotAliasBody, err := os.ReadFile(filepath.Join(dest, "alias.txt"))
		if err != nil || string(gotAliasBody) != "hardlinked-body" {
			t.Fatalf("alias.txt = %q, err = %v", string(gotAliasBody), err)
		}
	})
}

func TestExtractTarballStripFirstZipSlipMatrix(t *testing.T) {
	cases := []struct {
		name    string
		entries []tarEntry
	}{
		{
			name: "strip_then_parent_escape",
			entries: []tarEntry{
				{Name: "package/../escape.txt", Body: "pwned"},
			},
		},
		{
			name: "strip_then_deep_parent_escape",
			entries: []tarEntry{
				{Name: "package/a/b/../../../escape.txt", Body: "pwned"},
			},
		},
		{
			name: "direct_parent_escape",
			entries: []tarEntry{
				{Name: "../escape.txt", Body: "pwned"},
			},
		},
		{
			name: "dotslash_parent_escape",
			entries: []tarEntry{
				{Name: "./../escape.txt", Body: "pwned"},
			},
		},
		{
			name: "absolute_unix_entry",
			entries: []tarEntry{
				{Name: "/tmp/n1-zipslip-escape.txt", Body: "pwned"},
			},
		},
		{
			name: "absolute_windows_drive_entry",
			entries: []tarEntry{
				{Name: `C:\evil\escape.txt`, Body: "pwned"},
			},
		},
		{
			name: "backslash_parent_escape",
			entries: []tarEntry{
				{Name: `package\..\escape.txt`, Body: "pwned"},
			},
		},
		{
			name: "regular_file_targets_dest_root",
			entries: []tarEntry{
				{Name: "package/.", Typeflag: tar.TypeReg, Body: "pwned"},
			},
		},
		{
			name: "symlink_direct_escape",
			entries: []tarEntry{
				{Name: "package/evil", Typeflag: tar.TypeSymlink, Linkname: "../outside"},
			},
		},
		{
			name: "symlink_nested_escape",
			entries: []tarEntry{
				{Name: "package/a/b/evil", Typeflag: tar.TypeSymlink, Linkname: "../../../outside"},
			},
		},
		{
			name: "symlink_absolute_target",
			entries: []tarEntry{
				{Name: "package/evil", Typeflag: tar.TypeSymlink, Linkname: "/etc/passwd"},
			},
		},
		{
			name: "symlink_empty_target",
			entries: []tarEntry{
				{Name: "package/evil", Typeflag: tar.TypeSymlink, Linkname: ""},
			},
		},
		{
			name: "symlink_forward_chain_escape",
			entries: []tarEntry{
				{Name: "package/sub/up", Typeflag: tar.TypeSymlink, Linkname: ".."},
				{Name: "package/escape", Typeflag: tar.TypeSymlink, Linkname: "sub/up/../outside"},
			},
		},
		{
			name: "symlink_forward_chain_double_escape",
			entries: []tarEntry{
				{Name: "package/sub/up", Typeflag: tar.TypeSymlink, Linkname: ".."},
				{Name: "package/escape", Typeflag: tar.TypeSymlink, Linkname: "sub/up/../../outside"},
			},
		},
		{
			name: "symlink_reverse_chain_escape",
			entries: []tarEntry{
				{Name: "package/escape", Typeflag: tar.TypeSymlink, Linkname: "sub/up/../outside"},
				{Name: "package/sub/up", Typeflag: tar.TypeSymlink, Linkname: ".."},
			},
		},
		{
			name: "symlink_self_loop",
			entries: []tarEntry{
				{Name: "package/self", Typeflag: tar.TypeSymlink, Linkname: "self"},
			},
		},
		{
			name: "symlink_mutual_loop",
			entries: []tarEntry{
				{Name: "package/a", Typeflag: tar.TypeSymlink, Linkname: "b"},
				{Name: "package/b", Typeflag: tar.TypeSymlink, Linkname: "a"},
			},
		},
		{
			name: "hardlink_strip_escape",
			entries: []tarEntry{
				{Name: "package/evil", Typeflag: tar.TypeLink, Linkname: "package/../outside.txt"},
			},
		},
		{
			name: "hardlink_direct_escape",
			entries: []tarEntry{
				{Name: "package/evil", Typeflag: tar.TypeLink, Linkname: "../outside.txt"},
			},
		},
		{
			name: "hardlink_absolute_escape",
			entries: []tarEntry{
				{Name: "package/evil", Typeflag: tar.TypeLink, Linkname: "/etc/passwd"},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			parent := t.TempDir()
			dest := filepath.Join(parent, "dest")
			// Pre-create a file outside dest so hardlink/symlink targets exist if not blocked.
			outsideFile := filepath.Join(parent, "outside.txt")
			if err := os.WriteFile(outsideFile, []byte("secret"), 0o644); err != nil {
				t.Fatalf("write outside file: %v", err)
			}

			tgz := buildTarGz(t, filepath.Join(parent, "malicious.tgz"), tc.entries)
			err := store.ExtractTarballStripFirst(tgz, dest)
			if !errors.Is(err, store.ErrInvalidArchivePath) {
				t.Fatalf("case %s: expected ErrInvalidArchivePath, got: %v", tc.name, err)
			}

			// Verify no escaped file was written in parent directory.
			if _, statErr := os.Stat(filepath.Join(parent, "escape.txt")); !errors.Is(statErr, os.ErrNotExist) {
				t.Errorf("case %s: escape.txt was written outside destDir!", tc.name)
			}
		})
	}
}

func TestStorePutTarballScopedAndUnscoped(t *testing.T) {
	tmp := t.TempDir()
	storeDir := filepath.Join(tmp, "store")
	tmpDir := filepath.Join(tmp, "tmp")
	s := store.New(storeDir, tmpDir)

	cases := []struct {
		name        string
		pkgName     string
		version     string
		wantDirName string
	}{
		{"unscoped", "lodash", "4.17.21", "lodash@4.17.21"},
		{"scoped", "@types/node", "20.11.0", "@types+node@20.11.0"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			wantPath := filepath.Join(storeDir, tc.wantDirName)
			if got := s.PackageDir(tc.pkgName, tc.version); got != wantPath {
				t.Fatalf("PackageDir(%q, %q) = %q, want %q", tc.pkgName, tc.version, got, wantPath)
			}
			if s.Has(tc.pkgName, tc.version) {
				t.Fatalf("Has(%q, %q) = true before PutTarball", tc.pkgName, tc.version)
			}

			tgz := buildTarGz(t, filepath.Join(tmp, tc.name+".tgz"), []tarEntry{
				{Name: "package/package.json", Body: fmt.Sprintf(`{"name":%q,"version":%q}`, tc.pkgName, tc.version)},
				{Name: "package/index.js", Body: "module.exports = true;"},
			})
			sri := computeSRI(t, tgz, "sha512")

			gotDir, err := s.PutTarball(tc.pkgName, tc.version, tgz, sri)
			if err != nil {
				t.Fatalf("PutTarball failed: %v", err)
			}
			if gotDir != wantPath {
				t.Errorf("PutTarball dir = %q, want %q", gotDir, wantPath)
			}
			if !s.Has(tc.pkgName, tc.version) {
				t.Errorf("Has(%q, %q) = false after PutTarball", tc.pkgName, tc.version)
			}

			gotBody, err := os.ReadFile(filepath.Join(gotDir, "index.js"))
			if err != nil || string(gotBody) != "module.exports = true;" {
				t.Errorf("extracted index.js = %q, err = %v", string(gotBody), err)
			}
			assertDirEmptyOrMissing(t, tmpDir)
		})
	}
}

func TestStorePutTarballFastPathViaHas(t *testing.T) {
	tmp := t.TempDir()
	s := store.New(filepath.Join(tmp, "store"), filepath.Join(tmp, "tmp"))

	tgz := buildTarGz(t, filepath.Join(tmp, "pkg.tgz"), []tarEntry{
		{Name: "package/index.js", Body: "v1"},
	})
	sri := computeSRI(t, tgz, "sha512")

	dir1, err := s.PutTarball("fastpkg", "1.0.0", tgz, sri)
	if err != nil {
		t.Fatalf("first PutTarball failed: %v", err)
	}

	// Write a marker to prove fast path does not re-extract or overwrite.
	marker := filepath.Join(dir1, ".cached-marker")
	if err := os.WriteFile(marker, []byte("keep"), 0o644); err != nil {
		t.Fatalf("write marker: %v", err)
	}

	// Call PutTarball again with a missing tarball and invalid integrity; Has() fast path should short-circuit.
	dir2, err := s.PutTarball("fastpkg", "1.0.0", filepath.Join(tmp, "does-not-exist.tgz"), "sha512-invalid")
	if err != nil {
		t.Fatalf("fast-path PutTarball failed: %v", err)
	}
	if dir2 != dir1 {
		t.Errorf("fast-path dir = %q, want %q", dir2, dir1)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Errorf("expected cached marker to remain untouched, err = %v", err)
	}
}

func TestStorePutTarballIntegrityVerifiedBeforeExtractAndCleanOnFailure(t *testing.T) {
	t.Run("tampered_tarball_leaves_no_final_dir_and_clean_tmp", func(t *testing.T) {
		tmp := t.TempDir()
		storeDir := filepath.Join(tmp, "store")
		tmpDir := filepath.Join(tmp, "tmp")
		s := store.New(storeDir, tmpDir)

		tgz := buildTarGz(t, filepath.Join(tmp, "good.tgz"), []tarEntry{
			{Name: "package/index.js", Body: "clean"},
		})
		origSRI := computeSRI(t, tgz, "sha512")

		// Tamper the tarball after computing its SRI.
		raw, err := os.ReadFile(tgz)
		if err != nil {
			t.Fatalf("read tgz: %v", err)
		}
		raw[len(raw)-1] ^= 0x01
		if err := os.WriteFile(tgz, raw, 0o644); err != nil {
			t.Fatalf("write tampered tgz: %v", err)
		}

		_, err = s.PutTarball("tampered-pkg", "1.0.0", tgz, origSRI)
		if !errors.Is(err, store.ErrIntegrityMismatch) {
			t.Fatalf("expected ErrIntegrityMismatch, got: %v", err)
		}
		if s.Has("tampered-pkg", "1.0.0") {
			t.Errorf("expected Has=false after integrity failure")
		}
		if _, statErr := os.Stat(s.PackageDir("tampered-pkg", "1.0.0")); !errors.Is(statErr, os.ErrNotExist) {
			t.Errorf("expected final package dir not to exist, stat err=%v", statErr)
		}
		assertDirEmptyOrMissing(t, tmpDir)
	})

	t.Run("integrity_checked_before_gzip_extract", func(t *testing.T) {
		tmp := t.TempDir()
		storeDir := filepath.Join(tmp, "store")
		tmpDir := filepath.Join(tmp, "tmp")
		s := store.New(storeDir, tmpDir)

		// Not even a valid gzip archive — if extraction ran first, we'd get a gzip error instead of ErrIntegrityMismatch.
		notATarball := filepath.Join(tmp, "not-a-tarball.bin")
		if err := os.WriteFile(notATarball, []byte("plain non-gzip garbage"), 0o644); err != nil {
			t.Fatalf("write file: %v", err)
		}
		wrongSRI := "sha512-" + base64.StdEncoding.EncodeToString(make([]byte, 64))

		_, err := s.PutTarball("bad-archive", "1.0.0", notATarball, wrongSRI)
		if !errors.Is(err, store.ErrIntegrityMismatch) {
			t.Fatalf("expected ErrIntegrityMismatch before extraction, got: %v", err)
		}
		if s.Has("bad-archive", "1.0.0") {
			t.Errorf("expected Has=false")
		}
		assertDirEmptyOrMissing(t, tmpDir)
	})

	t.Run("zipslip_extraction_failure_leaves_clean_store_and_tmp", func(t *testing.T) {
		tmp := t.TempDir()
		storeDir := filepath.Join(tmp, "store")
		tmpDir := filepath.Join(tmp, "tmp")
		s := store.New(storeDir, tmpDir)

		maliciousTgz := buildTarGz(t, filepath.Join(tmp, "evil.tgz"), []tarEntry{
			{Name: "package/../escape.txt", Body: "pwned"},
		})
		validSRI := computeSRI(t, maliciousTgz, "sha512")

		_, err := s.PutTarball("evil-pkg", "1.0.0", maliciousTgz, validSRI)
		if !errors.Is(err, store.ErrInvalidArchivePath) {
			t.Fatalf("expected ErrInvalidArchivePath, got: %v", err)
		}
		if s.Has("evil-pkg", "1.0.0") {
			t.Errorf("expected Has=false after extraction failure")
		}
		assertDirEmptyOrMissing(t, tmpDir)
	})
}

func TestStorePutTarballConcurrentSamePackage(t *testing.T) {
	tmp := t.TempDir()
	storeDir := filepath.Join(tmp, "store")
	tmpDir := filepath.Join(tmp, "tmp")
	s := store.New(storeDir, tmpDir)

	tgz := buildTarGz(t, filepath.Join(tmp, "concurrent.tgz"), []tarEntry{
		{Name: "package/package.json", Body: `{"name":"@types/node","version":"20.11.0"}`},
		{Name: "package/index.d.ts", Body: "declare module 'fs' {}"},
	})
	sri := computeSRI(t, tgz, "sha512")

	const workers = 16
	start := make(chan struct{})
	var wg sync.WaitGroup
	errs := make([]error, workers)
	dirs := make([]string, workers)

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			dirs[idx], errs[idx] = s.PutTarball("@types/node", "20.11.0", tgz, sri)
		}(i)
	}

	close(start)
	wg.Wait()

	wantDir := s.PackageDir("@types/node", "20.11.0")
	for i := 0; i < workers; i++ {
		if errs[i] != nil {
			t.Errorf("worker %d PutTarball failed: %v", i, errs[i])
		}
		if dirs[i] != wantDir {
			t.Errorf("worker %d dir = %q, want %q", i, dirs[i], wantDir)
		}
	}

	if !s.Has("@types/node", "20.11.0") {
		t.Fatalf("expected package to exist in store")
	}
	got, err := os.ReadFile(filepath.Join(wantDir, "index.d.ts"))
	if err != nil || string(got) != "declare module 'fs' {}" {
		t.Errorf("extracted content = %q, err = %v", string(got), err)
	}
	assertDirEmptyOrMissing(t, tmpDir)
}

func TestStorePutTarballValidationErrors(t *testing.T) {
	tmp := t.TempDir()
	validStore := store.New(filepath.Join(tmp, "store"), filepath.Join(tmp, "tmp"))
	tgz := buildTarGz(t, filepath.Join(tmp, "ok.tgz"), []tarEntry{
		{Name: "package/index.js", Body: "ok"},
	})

	var nilStore *store.Store
	if _, err := nilStore.PutTarball("pkg", "1.0.0", tgz, ""); err == nil {
		t.Errorf("expected error for nil store")
	}
	if nilStore.Has("pkg", "1.0.0") {
		t.Errorf("expected nilStore.Has to return false")
	}
	if nilStore.PackageDir("pkg", "1.0.0") != "" {
		t.Errorf("expected nilStore.PackageDir to return empty string")
	}

	if _, err := store.New("", filepath.Join(tmp, "tmp")).PutTarball("pkg", "1.0.0", tgz, ""); err == nil {
		t.Errorf("expected error for empty StoreDir")
	}
	if _, err := store.New(filepath.Join(tmp, "store"), "").PutTarball("pkg", "1.0.0", tgz, ""); err == nil {
		t.Errorf("expected error for empty TmpDir")
	}
	if _, err := validStore.PutTarball("", "1.0.0", tgz, ""); err == nil {
		t.Errorf("expected error for empty package name")
	}
	if _, err := validStore.PutTarball("pkg", "", tgz, ""); err == nil {
		t.Errorf("expected error for empty version")
	}
	if _, err := validStore.PutTarball("pkg", "1.0.0", "", ""); err == nil {
		t.Errorf("expected error for empty tarball path")
	}
	if _, err := validStore.PutTarball(`pkg\..\escape`, "1.0.0", tgz, ""); !errors.Is(err, store.ErrInvalidArchivePath) {
		t.Errorf("expected ErrInvalidArchivePath for backslash name, got: %v", err)
	}
	if _, err := validStore.PutTarball("pkg\x00evil", "1.0.0", tgz, ""); !errors.Is(err, store.ErrInvalidArchivePath) {
		t.Errorf("expected ErrInvalidArchivePath for NUL byte name, got: %v", err)
	}
	if _, err := validStore.PutTarball("pkg", "1.0.0/../../escape", tgz, ""); !errors.Is(err, store.ErrInvalidArchivePath) {
		t.Errorf("expected ErrInvalidArchivePath for traversal version, got: %v", err)
	}
}
