package lockfile_test

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/tako-dayo8/n1/internal/lockfile"
	"github.com/tako-dayo8/n1/internal/project"
)

func TestPackageKey(t *testing.T) {
	tests := []struct {
		name    string
		version string
		want    string
	}{
		{name: "lodash", version: "4.17.21", want: "lodash@4.17.21"},
		{name: "@types/node", version: "22.10.0", want: "@types/node@22.10.0"},
		{name: "pkg", version: "1.0.0-alpha.1", want: "pkg@1.0.0-alpha.1"},
	}

	for _, tc := range tests {
		if got := lockfile.PackageKey(tc.name, tc.version); got != tc.want {
			t.Errorf("PackageKey(%q, %q) = %q, want %q", tc.name, tc.version, got, tc.want)
		}
	}
}

func TestMarshalDeterminismAndRoundTrip(t *testing.T) {
	// Construct two logically identical lockfiles with different ordering,
	// empty vs nil maps, and LockfileVersion 0 vs 1.
	lf1 := &lockfile.Lockfile{
		LockfileVersion: 0, // Marshal should encode as CurrentVersion without mutating input.
		Root: lockfile.Root{
			Name: "demo-app",
			Dependencies: map[string]string{
				"zlib":        "^2.0.0",
				"accepts":     "^1.3.8",
				"@types/node": "^22.0.0",
			},
			DevDependencies: map[string]string{
				"typescript": "^5.7.0",
				"eslint":     "^9.0.0",
			},
			Resolved: map[string]string{
				"zlib":        "2.0.0",
				"accepts":     "1.3.8",
				"@types/node": "22.10.0",
				"typescript":  "5.7.2",
				"eslint":      "9.1.0",
			},
		},
		Packages: []lockfile.Package{
			{
				Name:      "zlib",
				Version:   "2.0.0",
				Resolved:  "https://registry.npmjs.org/zlib/-/zlib-2.0.0.tgz",
				Integrity: "sha512-zlib200",
				Bin:       map[string]string{},
			},
			{
				Name:      "semver-pkg",
				Version:   "1.10.0",
				Resolved:  "https://registry.npmjs.org/semver-pkg/-/semver-pkg-1.10.0.tgz",
				Integrity: "sha512-1100",
			},
			{
				Name:      "semver-pkg",
				Version:   "1.2.0",
				Resolved:  "https://registry.npmjs.org/semver-pkg/-/semver-pkg-1.2.0.tgz",
				Integrity: "sha512-120",
			},
			{
				Name:      "semver-pkg",
				Version:   "1.0.0",
				Resolved:  "https://registry.npmjs.org/semver-pkg/-/semver-pkg-1.0.0.tgz",
				Integrity: "sha512-100",
			},
			{
				Name:      "semver-pkg",
				Version:   "1.0.0-alpha.1",
				Resolved:  "https://registry.npmjs.org/semver-pkg/-/semver-pkg-1.0.0-alpha.1.tgz",
				Integrity: "sha512-100alpha1",
			},
			{
				Name:      "typescript",
				Version:   "5.7.2",
				Resolved:  "https://registry.npmjs.org/typescript/-/typescript-5.7.2.tgz",
				Integrity: "sha512-ts572",
				Bin: map[string]string{
					"tsserver": "bin/tsserver",
					"tsc":      "bin/tsc",
				},
				Dependencies: map[string]string{},
			},
			{
				Name:      "accepts",
				Version:   "1.3.8",
				Resolved:  "https://registry.npmjs.org/accepts/-/accepts-1.3.8.tgz",
				Integrity: "sha512-accepts138",
				Dependencies: map[string]string{
					"negotiator": "0.6.3",
					"mime-types": "2.1.35",
				},
			},
			{
				Name:      "@types/node",
				Version:   "22.10.0",
				Resolved:  "https://registry.npmjs.org/@types/node/-/node-22.10.0.tgz",
				Integrity: "sha512-typesnode",
			},
		},
	}

	lf2 := &lockfile.Lockfile{
		LockfileVersion: lockfile.CurrentVersion,
		Root: lockfile.Root{
			Name: "demo-app",
			Dependencies: map[string]string{
				"@types/node": "^22.0.0",
				"accepts":     "^1.3.8",
				"zlib":        "^2.0.0",
			},
			DevDependencies: map[string]string{
				"eslint":     "^9.0.0",
				"typescript": "^5.7.0",
			},
			Resolved: map[string]string{
				"@types/node": "22.10.0",
				"accepts":     "1.3.8",
				"eslint":      "9.1.0",
				"typescript":  "5.7.2",
				"zlib":        "2.0.0",
			},
		},
		Packages: []lockfile.Package{
			{
				Name:      "@types/node",
				Version:   "22.10.0",
				Resolved:  "https://registry.npmjs.org/@types/node/-/node-22.10.0.tgz",
				Integrity: "sha512-typesnode",
			},
			{
				Name:      "accepts",
				Version:   "1.3.8",
				Resolved:  "https://registry.npmjs.org/accepts/-/accepts-1.3.8.tgz",
				Integrity: "sha512-accepts138",
				Dependencies: map[string]string{
					"mime-types": "2.1.35",
					"negotiator": "0.6.3",
				},
			},
			{
				Name:      "semver-pkg",
				Version:   "1.0.0-alpha.1",
				Resolved:  "https://registry.npmjs.org/semver-pkg/-/semver-pkg-1.0.0-alpha.1.tgz",
				Integrity: "sha512-100alpha1",
			},
			{
				Name:      "semver-pkg",
				Version:   "1.0.0",
				Resolved:  "https://registry.npmjs.org/semver-pkg/-/semver-pkg-1.0.0.tgz",
				Integrity: "sha512-100",
			},
			{
				Name:      "semver-pkg",
				Version:   "1.2.0",
				Resolved:  "https://registry.npmjs.org/semver-pkg/-/semver-pkg-1.2.0.tgz",
				Integrity: "sha512-120",
			},
			{
				Name:      "semver-pkg",
				Version:   "1.10.0",
				Resolved:  "https://registry.npmjs.org/semver-pkg/-/semver-pkg-1.10.0.tgz",
				Integrity: "sha512-1100",
			},
			{
				Name:      "typescript",
				Version:   "5.7.2",
				Resolved:  "https://registry.npmjs.org/typescript/-/typescript-5.7.2.tgz",
				Integrity: "sha512-ts572",
				Bin: map[string]string{
					"tsc":      "bin/tsc",
					"tsserver": "bin/tsserver",
				},
			},
			{
				Name:      "zlib",
				Version:   "2.0.0",
				Resolved:  "https://registry.npmjs.org/zlib/-/zlib-2.0.0.tgz",
				Integrity: "sha512-zlib200",
			},
		},
	}

	// Capture original input state of lf1 to verify Marshal does not mutate it.
	origOrder := make([]string, len(lf1.Packages))
	for i, p := range lf1.Packages {
		origOrder[i] = lockfile.PackageKey(p.Name, p.Version)
	}

	b1, err := lockfile.Marshal(lf1)
	if err != nil {
		t.Fatalf("Marshal(lf1) failed: %v", err)
	}
	b2, err := lockfile.Marshal(lf2)
	if err != nil {
		t.Fatalf("Marshal(lf2) failed: %v", err)
	}

	if !bytes.Equal(b1, b2) {
		t.Fatalf("Marshal outputs differ for logically identical lockfiles:\n--- b1 ---\n%s\n--- b2 ---\n%s", b1, b2)
	}
	if len(b1) == 0 || b1[len(b1)-1] != '\n' {
		t.Fatalf("Marshal output must end with trailing newline, got %q", string(b1))
	}

	// Verify lf1 was NOT mutated.
	if lf1.LockfileVersion != 0 {
		t.Errorf("Marshal mutated input LockfileVersion: got %d, want 0", lf1.LockfileVersion)
	}
	if lf1.Packages[0].Bin == nil {
		t.Errorf("Marshal mutated input Packages[0].Bin from empty map to nil")
	}
	for i, p := range lf1.Packages {
		if got := lockfile.PackageKey(p.Name, p.Version); got != origOrder[i] {
			t.Errorf("Marshal mutated input Packages order at index %d: got %q, want %q", i, got, origOrder[i])
		}
	}

	// Round-trip via Unmarshal and check sorted order.
	parsed, err := lockfile.Unmarshal(b1)
	if err != nil {
		t.Fatalf("Unmarshal(b1) failed: %v", err)
	}
	if parsed.LockfileVersion != lockfile.CurrentVersion {
		t.Errorf("parsed.LockfileVersion = %d, want %d", parsed.LockfileVersion, lockfile.CurrentVersion)
	}

	wantOrder := []string{
		"@types/node@22.10.0",
		"accepts@1.3.8",
		"semver-pkg@1.0.0-alpha.1",
		"semver-pkg@1.0.0",
		"semver-pkg@1.2.0",
		"semver-pkg@1.10.0",
		"typescript@5.7.2",
		"zlib@2.0.0",
	}
	if len(parsed.Packages) != len(wantOrder) {
		t.Fatalf("len(parsed.Packages) = %d, want %d", len(parsed.Packages), len(wantOrder))
	}
	for i, want := range wantOrder {
		got := lockfile.PackageKey(parsed.Packages[i].Name, parsed.Packages[i].Version)
		if got != want {
			t.Errorf("parsed.Packages[%d] = %q, want %q", i, got, want)
		}
	}

	if !reflect.DeepEqual(parsed, lf2) {
		t.Errorf("round-tripped lockfile differs from expected normalized lockfile:\ngot:  %+v\nwant: %+v", parsed, lf2)
	}

	// Re-marshaling parsed lockfile must produce identical bytes.
	b3, err := lockfile.Marshal(parsed)
	if err != nil {
		t.Fatalf("Marshal(parsed) failed: %v", err)
	}
	if !bytes.Equal(b1, b3) {
		t.Errorf("re-marshaled bytes differ from initial Marshal output")
	}
}

func TestMarshalErrorsAndEmpty(t *testing.T) {
	if _, err := lockfile.Marshal(nil); err == nil {
		t.Fatalf("Marshal(nil) expected error, got nil")
	}

	empty := &lockfile.Lockfile{
		Root: lockfile.Root{
			Name:            "empty-app",
			Dependencies:    map[string]string{},
			DevDependencies: map[string]string{},
			Resolved:        map[string]string{},
		},
		Packages: []lockfile.Package{},
	}

	data, err := lockfile.Marshal(empty)
	if err != nil {
		t.Fatalf("Marshal(empty) failed: %v", err)
	}
	if len(data) == 0 || data[len(data)-1] != '\n' {
		t.Fatalf("Marshal(empty) should end with newline, got %q", string(data))
	}

	parsed, err := lockfile.Unmarshal(data)
	if err != nil {
		t.Fatalf("Unmarshal(empty) failed: %v", err)
	}
	if parsed.LockfileVersion != lockfile.CurrentVersion {
		t.Errorf("parsed.LockfileVersion = %d, want %d", parsed.LockfileVersion, lockfile.CurrentVersion)
	}
	if parsed.Root.Name != "empty-app" {
		t.Errorf("parsed.Root.Name = %q, want %q", parsed.Root.Name, "empty-app")
	}
	if len(parsed.Packages) != 0 {
		t.Errorf("len(parsed.Packages) = %d, want 0", len(parsed.Packages))
	}
}

func TestUnmarshalErrors(t *testing.T) {
	tests := []struct {
		name            string
		input           string
		wantUnsupported bool
	}{
		{
			name:            "missing lockfile_version",
			input:           "[root]\nname = \"app\"\n",
			wantUnsupported: true,
		},
		{
			name:            "future lockfile_version 2",
			input:           "lockfile_version = 2\n[root]\nname = \"app\"\n",
			wantUnsupported: true,
		},
		{
			name:            "negative lockfile_version",
			input:           "lockfile_version = -1\n[root]\nname = \"app\"\n",
			wantUnsupported: true,
		},
		{
			name:            "malformed TOML",
			input:           "lockfile_version = 1\n[[packages\nname = \"broken\"\n",
			wantUnsupported: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := lockfile.Unmarshal([]byte(tc.input))
			if err == nil {
				t.Fatalf("Unmarshal(%q) expected error, got nil", tc.name)
			}
			isUnsupported := errors.Is(err, lockfile.ErrUnsupportedVersion)
			if isUnsupported != tc.wantUnsupported {
				t.Errorf("errors.Is(err, ErrUnsupportedVersion) = %v, want %v (err: %v)", isUnsupported, tc.wantUnsupported, err)
			}
		})
	}
}

func TestReadWriteAtomicAndErrors(t *testing.T) {
	t.Run("write read overwrite and no temp files left", func(t *testing.T) {
		dir := t.TempDir()

		lf1 := &lockfile.Lockfile{
			LockfileVersion: lockfile.CurrentVersion,
			Root: lockfile.Root{
				Name:         "app",
				Dependencies: map[string]string{"lodash": "^4.17.21"},
				Resolved:     map[string]string{"lodash": "4.17.21"},
			},
			Packages: []lockfile.Package{
				{
					Name:      "lodash",
					Version:   "4.17.21",
					Resolved:  "https://registry.npmjs.org/lodash/-/lodash-4.17.21.tgz",
					Integrity: "sha512-v1",
				},
			},
		}

		if err := lockfile.Write(dir, lf1); err != nil {
			t.Fatalf("Write(lf1) failed: %v", err)
		}

		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatalf("ReadDir failed: %v", err)
		}
		if len(entries) != 1 || entries[0].Name() != lockfile.LockfileName {
			names := make([]string, 0, len(entries))
			for _, e := range entries {
				names = append(names, e.Name())
			}
			t.Fatalf("unexpected directory entries after Write: %v, want only [%s]", names, lockfile.LockfileName)
		}

		got1, err := lockfile.Read(dir)
		if err != nil {
			t.Fatalf("Read(lf1) failed: %v", err)
		}
		if !reflect.DeepEqual(got1, lf1) {
			t.Errorf("Read(lf1) mismatch:\ngot:  %+v\nwant: %+v", got1, lf1)
		}

		// Overwrite with updated lockfile and ensure no temp files linger.
		lf2 := &lockfile.Lockfile{
			LockfileVersion: lockfile.CurrentVersion,
			Root: lockfile.Root{
				Name:         "app",
				Dependencies: map[string]string{"ms": "^2.1.3"},
				Resolved:     map[string]string{"ms": "2.1.3"},
			},
			Packages: []lockfile.Package{
				{
					Name:      "ms",
					Version:   "2.1.3",
					Resolved:  "https://registry.npmjs.org/ms/-/ms-2.1.3.tgz",
					Integrity: "sha512-ms",
				},
			},
		}
		if err := lockfile.Write(dir, lf2); err != nil {
			t.Fatalf("Write(lf2) failed: %v", err)
		}

		entries, err = os.ReadDir(dir)
		if err != nil {
			t.Fatalf("ReadDir after overwrite failed: %v", err)
		}
		for _, e := range entries {
			if strings.Contains(e.Name(), ".tmp-") {
				t.Errorf("leftover temp file found: %s", e.Name())
			}
		}
		if len(entries) != 1 || entries[0].Name() != lockfile.LockfileName {
			t.Fatalf("expected only %s after overwrite, got %d entries", lockfile.LockfileName, len(entries))
		}

		got2, err := lockfile.Read(dir)
		if err != nil {
			t.Fatalf("Read(lf2) failed: %v", err)
		}
		if !reflect.DeepEqual(got2, lf2) {
			t.Errorf("Read(lf2) mismatch:\ngot:  %+v\nwant: %+v", got2, lf2)
		}
	})

	t.Run("missing file wraps ErrNotFound", func(t *testing.T) {
		dir := t.TempDir()
		_, err := lockfile.Read(dir)
		if err == nil {
			t.Fatalf("Read on empty dir expected error, got nil")
		}
		if !errors.Is(err, lockfile.ErrNotFound) {
			t.Errorf("Read error = %v, want wrapped ErrNotFound", err)
		}
	})

	t.Run("unsupported version wraps ErrUnsupportedVersion", func(t *testing.T) {
		dir := t.TempDir()
		content := "lockfile_version = 99\n[root]\nname = \"app\"\n"
		if err := os.WriteFile(filepath.Join(dir, lockfile.LockfileName), []byte(content), 0o644); err != nil {
			t.Fatalf("WriteFile failed: %v", err)
		}
		_, err := lockfile.Read(dir)
		if err == nil {
			t.Fatalf("Read expected error for unsupported version, got nil")
		}
		if !errors.Is(err, lockfile.ErrUnsupportedVersion) {
			t.Errorf("Read error = %v, want wrapped ErrUnsupportedVersion", err)
		}
	})

	t.Run("malformed TOML returns error", func(t *testing.T) {
		dir := t.TempDir()
		content := "lockfile_version = 1\n[root\nname = \"bad\"\n"
		if err := os.WriteFile(filepath.Join(dir, lockfile.LockfileName), []byte(content), 0o644); err != nil {
			t.Fatalf("WriteFile failed: %v", err)
		}
		_, err := lockfile.Read(dir)
		if err == nil {
			t.Fatalf("Read expected error for malformed TOML, got nil")
		}
		if errors.Is(err, lockfile.ErrNotFound) || errors.Is(err, lockfile.ErrUnsupportedVersion) {
			t.Errorf("malformed TOML error should not wrap ErrNotFound or ErrUnsupportedVersion: %v", err)
		}
	})

	t.Run("write error cases", func(t *testing.T) {
		dir := t.TempDir()
		if err := lockfile.Write(dir, nil); err == nil {
			t.Errorf("Write(dir, nil) expected error, got nil")
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatalf("ReadDir failed: %v", err)
		}
		if len(entries) != 0 {
			t.Errorf("Write(dir, nil) created files: %d", len(entries))
		}

		missingDir := filepath.Join(dir, "does-not-exist")
		if err := lockfile.Write(missingDir, &lockfile.Lockfile{LockfileVersion: 1}); err == nil {
			t.Errorf("Write to non-existent dir expected error, got nil")
		}
	})

	t.Run("empty dir defaults to cwd", func(t *testing.T) {
		dir := t.TempDir()
		t.Chdir(dir)

		lf := &lockfile.Lockfile{
			LockfileVersion: lockfile.CurrentVersion,
			Root:            lockfile.Root{Name: "cwd-app"},
		}
		if err := lockfile.Write("", lf); err != nil {
			t.Fatalf("Write(\"\", lf) failed: %v", err)
		}
		got, err := lockfile.Read("")
		if err != nil {
			t.Fatalf("Read(\"\") failed: %v", err)
		}
		if got.Root.Name != "cwd-app" {
			t.Errorf("got.Root.Name = %q, want %q", got.Root.Name, "cwd-app")
		}
	})
}

func TestNormalizeAndPackageMap(t *testing.T) {
	var nilLF *lockfile.Lockfile
	nilLF.Normalize() // must not panic
	if pm := nilLF.PackageMap(); pm == nil || len(pm) != 0 {
		t.Errorf("nilLF.PackageMap() = %v, want non-nil empty map", pm)
	}

	emptyLF := &lockfile.Lockfile{}
	if pm := emptyLF.PackageMap(); pm == nil || len(pm) != 0 {
		t.Errorf("emptyLF.PackageMap() = %v, want non-nil empty map", pm)
	}

	lf := &lockfile.Lockfile{
		Root: lockfile.Root{
			Dependencies:    map[string]string{},
			DevDependencies: map[string]string{},
			Resolved:        map[string]string{},
		},
		Packages: []lockfile.Package{
			{Name: "b", Version: "1.0.0", Bin: map[string]string{}, Dependencies: map[string]string{}},
			{Name: "a", Version: "1.10.0"},
			{Name: "a", Version: "1.2.0"},
			{Name: "a", Version: "not-semver-b"},
			{Name: "a", Version: "not-semver-a"},
		},
	}
	lf.Normalize()

	if lf.LockfileVersion != lockfile.CurrentVersion {
		t.Errorf("Normalize() LockfileVersion = %d, want %d", lf.LockfileVersion, lockfile.CurrentVersion)
	}
	if lf.Root.Dependencies != nil || lf.Root.DevDependencies != nil || lf.Root.Resolved != nil {
		t.Errorf("Normalize() should convert empty root maps to nil")
	}
	if lf.Packages[0].Version != "1.2.0" || lf.Packages[1].Version != "1.10.0" {
		t.Errorf("Normalize() failed SemVer ordering: got %q then %q", lf.Packages[0].Version, lf.Packages[1].Version)
	}

	pm := lf.PackageMap()
	if len(pm) != 5 {
		t.Fatalf("len(PackageMap) = %d, want 5", len(pm))
	}
	if got, ok := pm[lockfile.PackageKey("a", "1.10.0")]; !ok || got.Version != "1.10.0" {
		t.Errorf("PackageMap missing a@1.10.0")
	}
}

func TestMatchesManifest(t *testing.T) {
	baseManifest := func() *project.PackageJSON {
		return &project.PackageJSON{
			Name: "my-app",
			Dependencies: map[string]string{
				"express": "^4.21.0",
			},
			DevDependencies: map[string]string{
				"typescript": "^5.7.0",
			},
		}
	}

	baseLockfile := func() *lockfile.Lockfile {
		return &lockfile.Lockfile{
			LockfileVersion: lockfile.CurrentVersion,
			Root: lockfile.Root{
				Name: "my-app",
				Dependencies: map[string]string{
					"express": "^4.21.0",
				},
				DevDependencies: map[string]string{
					"typescript": "^5.7.0",
				},
				Resolved: map[string]string{
					"express":    "4.21.2",
					"typescript": "5.7.2",
				},
			},
			Packages: []lockfile.Package{
				{
					Name:     "accepts",
					Version:  "1.3.8",
					Resolved: "https://registry.npmjs.org/accepts/-/accepts-1.3.8.tgz",
				},
				{
					Name:         "express",
					Version:      "4.21.2",
					Resolved:     "https://registry.npmjs.org/express/-/express-4.21.2.tgz",
					Dependencies: map[string]string{"accepts": "1.3.8"},
				},
				{
					Name:     "typescript",
					Version:  "5.7.2",
					Resolved: "https://registry.npmjs.org/typescript/-/typescript-5.7.2.tgz",
				},
			},
		}
	}

	tests := []struct {
		name     string
		lf       func() *lockfile.Lockfile
		manifest func() *project.PackageJSON
		want     bool
	}{
		{
			name:     "exact match with transitive deps",
			lf:       baseLockfile,
			manifest: baseManifest,
			want:     true,
		},
		{
			name: "nil vs empty maps treated equal (lockfile nil, manifest empty)",
			lf: func() *lockfile.Lockfile {
				return &lockfile.Lockfile{LockfileVersion: lockfile.CurrentVersion}
			},
			manifest: func() *project.PackageJSON {
				return &project.PackageJSON{
					Dependencies:    map[string]string{},
					DevDependencies: map[string]string{},
				}
			},
			want: true,
		},
		{
			name: "nil vs empty maps treated equal (lockfile empty, manifest nil)",
			lf: func() *lockfile.Lockfile {
				return &lockfile.Lockfile{
					LockfileVersion: lockfile.CurrentVersion,
					Root: lockfile.Root{
						Dependencies:    map[string]string{},
						DevDependencies: map[string]string{},
						Resolved:        map[string]string{},
					},
				}
			},
			manifest: func() *project.PackageJSON {
				return &project.PackageJSON{}
			},
			want: true,
		},
		{
			name: "cyclic transitive dependencies all present",
			lf: func() *lockfile.Lockfile {
				return &lockfile.Lockfile{
					LockfileVersion: lockfile.CurrentVersion,
					Root: lockfile.Root{
						Dependencies: map[string]string{"a": "^1.0.0"},
						Resolved:     map[string]string{"a": "1.0.0"},
					},
					Packages: []lockfile.Package{
						{Name: "a", Version: "1.0.0", Dependencies: map[string]string{"b": "1.0.0"}},
						{Name: "b", Version: "1.0.0", Dependencies: map[string]string{"a": "1.0.0"}},
					},
				}
			},
			manifest: func() *project.PackageJSON {
				return &project.PackageJSON{
					Dependencies: map[string]string{"a": "^1.0.0"},
				}
			},
			want: true,
		},
		{
			name:     "nil lockfile rejected",
			lf:       func() *lockfile.Lockfile { return nil },
			manifest: baseManifest,
			want:     false,
		},
		{
			name:     "nil manifest rejected",
			lf:       baseLockfile,
			manifest: func() *project.PackageJSON { return nil },
			want:     false,
		},
		{
			name: "wrong lockfile version rejected",
			lf: func() *lockfile.Lockfile {
				lf := baseLockfile()
				lf.LockfileVersion = 2
				return lf
			},
			manifest: baseManifest,
			want:     false,
		},
		{
			name: "added dependency in manifest rejected",
			lf:   baseLockfile,
			manifest: func() *project.PackageJSON {
				m := baseManifest()
				m.Dependencies["lodash"] = "^4.17.21"
				return m
			},
			want: false,
		},
		{
			name: "added devDependency in manifest rejected",
			lf:   baseLockfile,
			manifest: func() *project.PackageJSON {
				m := baseManifest()
				m.DevDependencies["vitest"] = "^2.0.0"
				return m
			},
			want: false,
		},
		{
			name: "removed dependency in manifest rejected",
			lf:   baseLockfile,
			manifest: func() *project.PackageJSON {
				m := baseManifest()
				delete(m.Dependencies, "express")
				return m
			},
			want: false,
		},
		{
			name: "removed devDependency in manifest rejected",
			lf:   baseLockfile,
			manifest: func() *project.PackageJSON {
				m := baseManifest()
				delete(m.DevDependencies, "typescript")
				return m
			},
			want: false,
		},
		{
			name: "changed dependency range in manifest rejected",
			lf:   baseLockfile,
			manifest: func() *project.PackageJSON {
				m := baseManifest()
				m.Dependencies["express"] = "^5.0.0"
				return m
			},
			want: false,
		},
		{
			name: "changed devDependency range in manifest rejected",
			lf:   baseLockfile,
			manifest: func() *project.PackageJSON {
				m := baseManifest()
				m.DevDependencies["typescript"] = "~5.7.0"
				return m
			},
			want: false,
		},
		{
			name: "missing Root.Resolved for dependency rejected",
			lf: func() *lockfile.Lockfile {
				lf := baseLockfile()
				delete(lf.Root.Resolved, "express")
				return lf
			},
			manifest: baseManifest,
			want:     false,
		},
		{
			name: "missing Root.Resolved for devDependency rejected",
			lf: func() *lockfile.Lockfile {
				lf := baseLockfile()
				delete(lf.Root.Resolved, "typescript")
				return lf
			},
			manifest: baseManifest,
			want:     false,
		},
		{
			name: "empty string in Root.Resolved rejected",
			lf: func() *lockfile.Lockfile {
				lf := baseLockfile()
				lf.Root.Resolved["express"] = ""
				return lf
			},
			manifest: baseManifest,
			want:     false,
		},
		{
			name: "extra stale entry in Root.Resolved rejected",
			lf: func() *lockfile.Lockfile {
				lf := baseLockfile()
				lf.Root.Resolved["stale-pkg"] = "1.0.0"
				return lf
			},
			manifest: baseManifest,
			want:     false,
		},
		{
			name: "missing direct dependency package in Packages rejected",
			lf: func() *lockfile.Lockfile {
				lf := baseLockfile()
				lf.Packages = []lockfile.Package{lf.Packages[0], lf.Packages[2]} // drop express
				return lf
			},
			manifest: baseManifest,
			want:     false,
		},
		{
			name: "missing direct devDependency package in Packages rejected",
			lf: func() *lockfile.Lockfile {
				lf := baseLockfile()
				lf.Packages = []lockfile.Package{lf.Packages[0], lf.Packages[1]} // drop typescript
				return lf
			},
			manifest: baseManifest,
			want:     false,
		},
		{
			name: "missing transitive dependency in Packages rejected",
			lf: func() *lockfile.Lockfile {
				lf := baseLockfile()
				lf.Packages = []lockfile.Package{lf.Packages[1], lf.Packages[2]} // drop accepts
				return lf
			},
			manifest: baseManifest,
			want:     false,
		},
		{
			name: "empty transitive dependency version rejected",
			lf: func() *lockfile.Lockfile {
				lf := baseLockfile()
				lf.Packages[1].Dependencies["accepts"] = ""
				return lf
			},
			manifest: baseManifest,
			want:     false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := tc.lf().MatchesManifest(tc.manifest())
			if got != tc.want {
				t.Errorf("MatchesManifest() = %v, want %v", got, tc.want)
			}
		})
	}
}
