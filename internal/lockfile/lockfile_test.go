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
	// empty vs nil maps, and LockfileVersion 0 vs CurrentVersion.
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

func TestCurrentVersionIsV3(t *testing.T) {
	if lockfile.CurrentVersion != 3 {
		t.Fatalf("CurrentVersion = %d, want 3", lockfile.CurrentVersion)
	}
	var nilVerErr *lockfile.VersionError
	if got := nilVerErr.Error(); got != lockfile.ErrUnsupportedVersion.Error() {
		t.Errorf("(*VersionError)(nil).Error() = %q, want %q", got, lockfile.ErrUnsupportedVersion.Error())
	}
}

func TestUnmarshalErrors(t *testing.T) {
	tests := []struct {
		name            string
		input           string
		wantUnsupported bool
		wantGotVersion  int
	}{
		{
			name:            "missing lockfile_version",
			input:           "[root]\nname = \"app\"\n",
			wantUnsupported: true,
			wantGotVersion:  0,
		},
		{
			name:            "legacy lockfile_version 1",
			input:           "lockfile_version = 1\n\n[root]\nname = \"app\"\n\n[root.dependencies]\nlodash = \"^4.17.21\"\n\n[root.resolved]\nlodash = \"4.17.21\"\n\n[[packages]]\nname = \"lodash\"\nversion = \"4.17.21\"\nresolved = \"https://registry.npmjs.org/lodash/-/lodash-4.17.21.tgz\"\nintegrity = \"sha512-abc\"\n",
			wantUnsupported: true,
			wantGotVersion:  1,
		},
		{
			name:            "legacy lockfile_version 2",
			input:           "lockfile_version = 2\n\n[root]\nname = \"app\"\n\n[root.dependencies]\nesbuild = \"^0.28.0\"\n\n[root.resolved]\nesbuild = \"0.28.2\"\n",
			wantUnsupported: true,
			wantGotVersion:  2,
		},
		{
			name:            "future lockfile_version 4",
			input:           "lockfile_version = 4\n[root]\nname = \"app\"\n",
			wantUnsupported: true,
			wantGotVersion:  4,
		},
		{
			name:            "negative lockfile_version",
			input:           "lockfile_version = -1\n[root]\nname = \"app\"\n",
			wantUnsupported: true,
			wantGotVersion:  -1,
		},
		{
			name:            "malformed TOML",
			input:           "lockfile_version = 3\n[[packages\nname = \"broken\"\n",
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
			var verErr *lockfile.VersionError
			isVerErr := errors.As(err, &verErr)
			if isVerErr != tc.wantUnsupported {
				t.Fatalf("errors.As(err, &verErr) = %v, want %v (err: %v)", isVerErr, tc.wantUnsupported, err)
			}
			if tc.wantUnsupported {
				if verErr.Got != tc.wantGotVersion || verErr.Want != lockfile.CurrentVersion {
					t.Errorf("VersionError = {Got: %d, Want: %d}, want {Got: %d, Want: %d}",
						verErr.Got, verErr.Want, tc.wantGotVersion, lockfile.CurrentVersion)
				}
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

	t.Run("v1 lockfile returns ErrUnsupportedVersion and VersionError{1,3}", func(t *testing.T) {
		dir := t.TempDir()
		content := "lockfile_version = 1\n[root]\nname = \"legacy-app\"\n"
		if err := os.WriteFile(filepath.Join(dir, lockfile.LockfileName), []byte(content), 0o644); err != nil {
			t.Fatalf("WriteFile failed: %v", err)
		}
		_, err := lockfile.Read(dir)
		if err == nil {
			t.Fatalf("Read expected error for v1 lockfile, got nil")
		}
		if !errors.Is(err, lockfile.ErrUnsupportedVersion) {
			t.Errorf("Read error = %v, want wrapped ErrUnsupportedVersion", err)
		}
		var verErr *lockfile.VersionError
		if !errors.As(err, &verErr) {
			t.Fatalf("Read error = %v, want wrapped *VersionError", err)
		}
		if verErr.Got != 1 || verErr.Want != 3 {
			t.Errorf("VersionError = {Got: %d, Want: %d}, want {Got: 1, Want: 3}", verErr.Got, verErr.Want)
		}
		if !strings.Contains(verErr.Error(), "got 1, want 3") {
			t.Errorf("VersionError.Error() = %q, want substring %q", verErr.Error(), "got 1, want 3")
		}
	})

	t.Run("v2 lockfile returns ErrUnsupportedVersion and VersionError{2,3}", func(t *testing.T) {
		dir := t.TempDir()
		content := "lockfile_version = 2\n[root]\nname = \"v2-app\"\n"
		if err := os.WriteFile(filepath.Join(dir, lockfile.LockfileName), []byte(content), 0o644); err != nil {
			t.Fatalf("WriteFile failed: %v", err)
		}
		_, err := lockfile.Read(dir)
		if err == nil {
			t.Fatalf("Read expected error for v2 lockfile, got nil")
		}
		if !errors.Is(err, lockfile.ErrUnsupportedVersion) {
			t.Errorf("Read error = %v, want wrapped ErrUnsupportedVersion", err)
		}
		var verErr *lockfile.VersionError
		if !errors.As(err, &verErr) {
			t.Fatalf("Read error = %v, want wrapped *VersionError", err)
		}
		if verErr.Got != 2 || verErr.Want != 3 {
			t.Errorf("VersionError = {Got: %d, Want: %d}, want {Got: 2, Want: 3}", verErr.Got, verErr.Want)
		}
		if !strings.Contains(verErr.Error(), "got 2, want 3") {
			t.Errorf("VersionError.Error() = %q, want substring %q", verErr.Error(), "got 2, want 3")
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
		var verErr *lockfile.VersionError
		if !errors.As(err, &verErr) || verErr.Got != 99 || verErr.Want != 3 {
			t.Errorf("VersionError = %+v, want {Got: 99, Want: 3}", verErr)
		}
	})

	t.Run("malformed TOML returns error", func(t *testing.T) {
		dir := t.TempDir()
		content := "lockfile_version = 3\n[root\nname = \"bad\"\n"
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
		if err := lockfile.Write(missingDir, &lockfile.Lockfile{LockfileVersion: lockfile.CurrentVersion}); err == nil {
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
			name: "legacy lockfile version 1 rejected",
			lf: func() *lockfile.Lockfile {
				lf := baseLockfile()
				lf.LockfileVersion = 1
				return lf
			},
			manifest: baseManifest,
			want:     false,
		},
		{
			name: "legacy lockfile version 2 rejected",
			lf: func() *lockfile.Lockfile {
				lf := baseLockfile()
				lf.LockfileVersion = 2
				return lf
			},
			manifest: baseManifest,
			want:     false,
		},
		{
			name: "future lockfile version 4 rejected",
			lf: func() *lockfile.Lockfile {
				lf := baseLockfile()
				lf.LockfileVersion = 4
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

func TestV2FieldsRoundTripOmissionAndDeterminism(t *testing.T) {
	t.Run("TOML round-trip and disk Write/Read with all v2 fields", func(t *testing.T) {
		lf := &lockfile.Lockfile{
			LockfileVersion: lockfile.CurrentVersion,
			Root: lockfile.Root{
				Name: "esbuild-app",
				Dependencies: map[string]string{
					"esbuild": "^0.28.0",
				},
				OptionalDependencies: map[string]string{
					"fsevents": "^2.3.3",
				},
				Resolved: map[string]string{
					"esbuild":  "0.28.2",
					"fsevents": "2.3.3",
				},
			},
			Packages: []lockfile.Package{
				{
					Name:      "@esbuild/darwin-arm64",
					Version:   "0.28.2",
					Resolved:  "https://registry.npmjs.org/@esbuild/darwin-arm64/-/darwin-arm64-0.28.2.tgz",
					Integrity: "sha512-darwin-arm64",
					Optional:  true,
					OS:        []string{"darwin"},
					CPU:       []string{"arm64"},
				},
				{
					Name:      "@esbuild/linux-x64",
					Version:   "0.28.2",
					Resolved:  "https://registry.npmjs.org/@esbuild/linux-x64/-/linux-x64-0.28.2.tgz",
					Integrity: "sha512-linux-x64",
					Optional:  true,
					OS:        []string{"linux"},
					CPU:       []string{"x64"},
					Libc:      []string{"glibc"},
				},
				{
					Name:      "esbuild",
					Version:   "0.28.2",
					Resolved:  "https://registry.npmjs.org/esbuild/-/esbuild-0.28.2.tgz",
					Integrity: "sha512-esbuild",
					Bin:       map[string]string{"esbuild": "bin/esbuild"},
					OptionalDependencies: map[string]string{
						"@esbuild/darwin-arm64": "0.28.2",
						"@esbuild/linux-x64":    "0.28.2",
					},
				},
				{
					Name:      "fsevents",
					Version:   "2.3.3",
					Resolved:  "https://registry.npmjs.org/fsevents/-/fsevents-2.3.3.tgz",
					Integrity: "sha512-fsevents",
					Optional:  true,
					OS:        []string{"darwin"},
				},
			},
		}

		data, err := lockfile.Marshal(lf)
		if err != nil {
			t.Fatalf("Marshal failed: %v", err)
		}
		tomlStr := string(data)
		for _, wantSubstr := range []string{
			"lockfile_version = 3",
			"[root.optional_dependencies]",
			"fsevents = '^2.3.3'",
			"optional = true",
			"os = ['linux']",
			"cpu = ['x64']",
			"libc = ['glibc']",
			"[packages.optional_dependencies]",
		} {
			// go-toml may use single or double quotes; check normalized quote form.
			altSubstr := strings.ReplaceAll(wantSubstr, "'", "\"")
			if !strings.Contains(tomlStr, wantSubstr) && !strings.Contains(tomlStr, altSubstr) {
				t.Errorf("marshaled TOML missing %q (or %q):\n%s", wantSubstr, altSubstr, tomlStr)
			}
		}

		parsed, err := lockfile.Unmarshal(data)
		if err != nil {
			t.Fatalf("Unmarshal failed: %v", err)
		}
		if !reflect.DeepEqual(parsed, lf) {
			t.Fatalf("round-trip mismatch:\ngot:  %#v\nwant: %#v", parsed, lf)
		}

		dir := t.TempDir()
		if err := lockfile.Write(dir, lf); err != nil {
			t.Fatalf("Write failed: %v", err)
		}
		fromDisk, err := lockfile.Read(dir)
		if err != nil {
			t.Fatalf("Read failed: %v", err)
		}
		if !reflect.DeepEqual(fromDisk, lf) {
			t.Fatalf("Write/Read round-trip mismatch:\ngot:  %#v\nwant: %#v", fromDisk, lf)
		}
	})

	t.Run("omits empty v2 fields in TOML", func(t *testing.T) {
		lf := &lockfile.Lockfile{
			LockfileVersion: lockfile.CurrentVersion,
			Root: lockfile.Root{
				Name:                 "minimal",
				Dependencies:         map[string]string{"ms": "^2.1.3"},
				OptionalDependencies: map[string]string{},
				Resolved:             map[string]string{"ms": "2.1.3"},
			},
			Packages: []lockfile.Package{
				{
					Name:                 "ms",
					Version:              "2.1.3",
					Resolved:             "https://registry.npmjs.org/ms/-/ms-2.1.3.tgz",
					Integrity:            "sha512-ms",
					Optional:             false,
					OS:                   []string{"", "   "},
					CPU:                  []string{},
					Libc:                 nil,
					OptionalDependencies: map[string]string{},
				},
			},
		}

		data, err := lockfile.Marshal(lf)
		if err != nil {
			t.Fatalf("Marshal failed: %v", err)
		}
		tomlStr := string(data)
		for _, forbidden := range []string{
			"optional_dependencies",
			"optional =",
			"os =",
			"cpu =",
			"libc =",
		} {
			if strings.Contains(tomlStr, forbidden) {
				t.Errorf("marshaled TOML unexpectedly contains %q:\n%s", forbidden, tomlStr)
			}
		}

		parsed, err := lockfile.Unmarshal(data)
		if err != nil {
			t.Fatalf("Unmarshal failed: %v", err)
		}
		if parsed.Root.OptionalDependencies != nil {
			t.Errorf("parsed.Root.OptionalDependencies = %v, want nil", parsed.Root.OptionalDependencies)
		}
		p := parsed.Packages[0]
		if p.Optional || p.OS != nil || p.CPU != nil || p.Libc != nil || p.OptionalDependencies != nil {
			t.Errorf("parsed empty package v2 fields not zeroed: %+v", p)
		}
	})

	t.Run("Normalize sorts dedupes OS CPU Libc and Marshal preserves input", func(t *testing.T) {
		origOS := []string{"win32", " linux ", "darwin", "linux", "", "  "}
		origCPU := []string{"x64", "arm64", " x64 ", ""}
		origLibc := []string{"musl", "glibc", "musl", " "}

		lfRaw := &lockfile.Lockfile{
			LockfileVersion: 0,
			Root: lockfile.Root{
				Name:                 "norm-app",
				OptionalDependencies: map[string]string{"b": "^2.0.0", "a": "^1.0.0"},
				Resolved:             map[string]string{"a": "1.0.0", "b": "2.0.0"},
			},
			Packages: []lockfile.Package{
				{
					Name:                 "b",
					Version:              "2.0.0",
					Resolved:             "https://registry.example.test/b-2.0.0.tgz",
					Optional:             true,
					OS:                   origOS,
					CPU:                  origCPU,
					Libc:                 origLibc,
					OptionalDependencies: map[string]string{},
				},
				{
					Name:                 "a",
					Version:              "1.0.0",
					Resolved:             "https://registry.example.test/a-1.0.0.tgz",
					OS:                   []string{" ", ""},
					OptionalDependencies: map[string]string{"b": "2.0.0"},
				},
			},
		}

		lfCanonical := &lockfile.Lockfile{
			LockfileVersion: lockfile.CurrentVersion,
			Root: lockfile.Root{
				Name:                 "norm-app",
				OptionalDependencies: map[string]string{"a": "^1.0.0", "b": "^2.0.0"},
				Resolved:             map[string]string{"a": "1.0.0", "b": "2.0.0"},
			},
			Packages: []lockfile.Package{
				{
					Name:                 "a",
					Version:              "1.0.0",
					Resolved:             "https://registry.example.test/a-1.0.0.tgz",
					OptionalDependencies: map[string]string{"b": "2.0.0"},
				},
				{
					Name:     "b",
					Version:  "2.0.0",
					Resolved: "https://registry.example.test/b-2.0.0.tgz",
					Optional: true,
					OS:       []string{"darwin", "linux", "win32"},
					CPU:      []string{"arm64", "x64"},
					Libc:     []string{"glibc", "musl"},
				},
			},
		}

		bRaw, err := lockfile.Marshal(lfRaw)
		if err != nil {
			t.Fatalf("Marshal(lfRaw) failed: %v", err)
		}
		bCanonical, err := lockfile.Marshal(lfCanonical)
		if err != nil {
			t.Fatalf("Marshal(lfCanonical) failed: %v", err)
		}
		if !bytes.Equal(bRaw, bCanonical) {
			t.Fatalf("Marshal outputs differ:\n--- raw ---\n%s\n--- canonical ---\n%s", bRaw, bCanonical)
		}

		// Verify Marshal did NOT mutate lfRaw's slices or maps.
		if !reflect.DeepEqual(lfRaw.Packages[0].OS, []string{"win32", " linux ", "darwin", "linux", "", "  "}) {
			t.Errorf("Marshal mutated input OS slice: got %v", lfRaw.Packages[0].OS)
		}
		if !reflect.DeepEqual(lfRaw.Packages[0].CPU, []string{"x64", "arm64", " x64 ", ""}) {
			t.Errorf("Marshal mutated input CPU slice: got %v", lfRaw.Packages[0].CPU)
		}
		if !reflect.DeepEqual(lfRaw.Packages[0].Libc, []string{"musl", "glibc", "musl", " "}) {
			t.Errorf("Marshal mutated input Libc slice: got %v", lfRaw.Packages[0].Libc)
		}
		if lfRaw.Packages[0].OptionalDependencies == nil {
			t.Errorf("Marshal mutated input OptionalDependencies from empty map to nil")
		}

		// Now call Normalize() in-place and inspect exact values.
		lfRaw.Normalize()
		if lfRaw.LockfileVersion != lockfile.CurrentVersion {
			t.Errorf("Normalize LockfileVersion = %d, want %d", lfRaw.LockfileVersion, lockfile.CurrentVersion)
		}
		if lfRaw.Packages[0].Name != "a" || lfRaw.Packages[0].OS != nil {
			t.Errorf("Packages[0] after Normalize = %+v, want a with nil OS", lfRaw.Packages[0])
		}
		pkgB := lfRaw.Packages[1]
		if !reflect.DeepEqual(pkgB.OS, []string{"darwin", "linux", "win32"}) {
			t.Errorf("pkgB.OS = %v, want [darwin linux win32]", pkgB.OS)
		}
		if !reflect.DeepEqual(pkgB.CPU, []string{"arm64", "x64"}) {
			t.Errorf("pkgB.CPU = %v, want [arm64 x64]", pkgB.CPU)
		}
		if !reflect.DeepEqual(pkgB.Libc, []string{"glibc", "musl"}) {
			t.Errorf("pkgB.Libc = %v, want [glibc musl]", pkgB.Libc)
		}
		if pkgB.OptionalDependencies != nil {
			t.Errorf("pkgB.OptionalDependencies = %v, want nil", pkgB.OptionalDependencies)
		}
	})
}

func TestMatchesManifestOptionalDependencies(t *testing.T) {
	baseManifest := func() *project.PackageJSON {
		return &project.PackageJSON{
			Name: "opt-app",
			Dependencies: map[string]string{
				"esbuild": "^0.28.0",
			},
			OptionalDependencies: map[string]string{
				"fsevents": "^2.3.3",
			},
		}
	}

	baseLockfile := func() *lockfile.Lockfile {
		return &lockfile.Lockfile{
			LockfileVersion: lockfile.CurrentVersion,
			Root: lockfile.Root{
				Name: "opt-app",
				Dependencies: map[string]string{
					"esbuild": "^0.28.0",
				},
				OptionalDependencies: map[string]string{
					"fsevents": "^2.3.3",
				},
				Resolved: map[string]string{
					"esbuild":  "0.28.2",
					"fsevents": "2.3.3",
				},
			},
			Packages: []lockfile.Package{
				{
					Name:     "@esbuild/linux-x64",
					Version:  "0.28.2",
					Resolved: "https://registry.npmjs.org/@esbuild/linux-x64/-/linux-x64-0.28.2.tgz",
					Optional: true,
					OS:       []string{"linux"},
					CPU:      []string{"x64"},
				},
				{
					Name:     "esbuild",
					Version:  "0.28.2",
					Resolved: "https://registry.npmjs.org/esbuild/-/esbuild-0.28.2.tgz",
					OptionalDependencies: map[string]string{
						"@esbuild/linux-x64": "0.28.2",
					},
				},
				{
					Name:     "fsevents",
					Version:  "2.3.3",
					Resolved: "https://registry.npmjs.org/fsevents/-/fsevents-2.3.3.tgz",
					Optional: true,
					OS:       []string{"darwin"},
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
			name:     "exact match with root and transitive optionalDependencies",
			lf:       baseLockfile,
			manifest: baseManifest,
			want:     true,
		},
		{
			name: "nil vs empty optionalDependencies treated equal",
			lf: func() *lockfile.Lockfile {
				return &lockfile.Lockfile{
					LockfileVersion: lockfile.CurrentVersion,
					Root: lockfile.Root{
						OptionalDependencies: map[string]string{},
					},
				}
			},
			manifest: func() *project.PackageJSON {
				return &project.PackageJSON{}
			},
			want: true,
		},
		{
			name: "added optionalDependency in manifest rejected",
			lf:   baseLockfile,
			manifest: func() *project.PackageJSON {
				m := baseManifest()
				m.OptionalDependencies["extra-opt"] = "^1.0.0"
				return m
			},
			want: false,
		},
		{
			name: "removed optionalDependency in manifest rejected",
			lf:   baseLockfile,
			manifest: func() *project.PackageJSON {
				m := baseManifest()
				delete(m.OptionalDependencies, "fsevents")
				return m
			},
			want: false,
		},
		{
			name: "changed optionalDependency range in manifest rejected",
			lf:   baseLockfile,
			manifest: func() *project.PackageJSON {
				m := baseManifest()
				m.OptionalDependencies["fsevents"] = "^2.4.0"
				return m
			},
			want: false,
		},
		{
			name: "skipped root optional absent from Root.Resolved is valid",
			lf: func() *lockfile.Lockfile {
				lf := baseLockfile()
				delete(lf.Root.Resolved, "fsevents")
				// Drop fsevents package as well since it was skipped during resolution.
				lf.Packages = lf.Packages[:2]
				return lf
			},
			manifest: baseManifest,
			want:     true,
		},
		{
			name: "skipped root optional also listed in dependencies is valid (optional wins)",
			lf: func() *lockfile.Lockfile {
				lf := baseLockfile()
				lf.Root.Dependencies["fsevents"] = "^2.0.0"
				delete(lf.Root.Resolved, "fsevents")
				lf.Packages = lf.Packages[:2]
				return lf
			},
			manifest: func() *project.PackageJSON {
				m := baseManifest()
				m.Dependencies["fsevents"] = "^2.0.0"
				return m
			},
			want: true,
		},
		{
			name: "skipped root optional also listed in devDependencies is valid (optional wins)",
			lf: func() *lockfile.Lockfile {
				lf := baseLockfile()
				lf.Root.DevDependencies = map[string]string{"fsevents": "^2.0.0"}
				delete(lf.Root.Resolved, "fsevents")
				lf.Packages = lf.Packages[:2]
				return lf
			},
			manifest: func() *project.PackageJSON {
				m := baseManifest()
				m.DevDependencies = map[string]string{"fsevents": "^2.0.0"}
				return m
			},
			want: true,
		},
		{
			name: "resolved root optional with empty version rejected",
			lf: func() *lockfile.Lockfile {
				lf := baseLockfile()
				lf.Root.Resolved["fsevents"] = ""
				return lf
			},
			manifest: baseManifest,
			want:     false,
		},
		{
			name: "resolved root optional missing from Packages rejected",
			lf: func() *lockfile.Lockfile {
				lf := baseLockfile()
				// Keep fsevents in Root.Resolved, but drop it from Packages.
				lf.Packages = lf.Packages[:2]
				return lf
			},
			manifest: baseManifest,
			want:     false,
		},
		{
			name: "stray key in Root.Resolved rejected",
			lf: func() *lockfile.Lockfile {
				lf := baseLockfile()
				lf.Root.Resolved["stray-pkg"] = "1.0.0"
				lf.Packages = append(lf.Packages, lockfile.Package{
					Name:     "stray-pkg",
					Version:  "1.0.0",
					Resolved: "https://registry.npmjs.org/stray-pkg/-/stray-pkg-1.0.0.tgz",
				})
				return lf
			},
			manifest: baseManifest,
			want:     false,
		},
		{
			name: "missing transitive optionalDependency package in Packages rejected",
			lf: func() *lockfile.Lockfile {
				lf := baseLockfile()
				// Drop @esbuild/linux-x64 while esbuild.OptionalDependencies still references it.
				lf.Packages = lf.Packages[1:]
				return lf
			},
			manifest: baseManifest,
			want:     false,
		},
		{
			name: "empty transitive optionalDependency version rejected",
			lf: func() *lockfile.Lockfile {
				lf := baseLockfile()
				lf.Packages[1].OptionalDependencies["@esbuild/linux-x64"] = ""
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

func TestV3PeerFieldsRoundTripNormalizationAndDeterminism(t *testing.T) {
	t.Run("TOML round-trip and disk Write/Read with all v3 peer fields", func(t *testing.T) {
		lf := &lockfile.Lockfile{
			LockfileVersion: lockfile.CurrentVersion,
			Root: lockfile.Root{
				Name: "peer-app",
				Dependencies: map[string]string{
					"eslint-plugin-react": "^7.37.0",
				},
				PeerDependencies: map[string]string{
					"react":        "^18.0.0",
					"@types/react": "^18.0.0",
				},
				PeerDependenciesMeta: map[string]lockfile.PeerDepMeta{
					"@types/react": {Optional: true},
				},
				Resolved: map[string]string{
					"eslint":              "9.10.0",
					"eslint-plugin-react": "7.37.0",
					"react":               "18.3.1",
				},
			},
			Packages: []lockfile.Package{
				{
					Name:      "eslint",
					Version:   "9.10.0",
					Resolved:  "https://registry.npmjs.org/eslint/-/eslint-9.10.0.tgz",
					Integrity: "sha512-eslint",
				},
				{
					Name:      "eslint-plugin-react",
					Version:   "7.37.0",
					Resolved:  "https://registry.npmjs.org/eslint-plugin-react/-/eslint-plugin-react-7.37.0.tgz",
					Integrity: "sha512-epr",
					PeerDependencies: map[string]string{
						"eslint": "9.10.0",
					},
				},
				{
					Name:      "react",
					Version:   "18.3.1",
					Resolved:  "https://registry.npmjs.org/react/-/react-18.3.1.tgz",
					Integrity: "sha512-react",
				},
			},
		}

		data, err := lockfile.Marshal(lf)
		if err != nil {
			t.Fatalf("Marshal failed: %v", err)
		}
		tomlStr := string(data)
		for _, wantSubstr := range []string{
			"lockfile_version = 3",
			"[root.peer_dependencies]",
			"react = '^18.0.0'",
			"peer_dependencies_meta",
			"optional = true",
			"[packages.peer_dependencies]",
			"eslint = '9.10.0'",
		} {
			altSubstr := strings.ReplaceAll(wantSubstr, "'", "\"")
			if !strings.Contains(tomlStr, wantSubstr) && !strings.Contains(tomlStr, altSubstr) {
				t.Errorf("marshaled TOML missing %q (or %q):\n%s", wantSubstr, altSubstr, tomlStr)
			}
		}

		parsed, err := lockfile.Unmarshal(data)
		if err != nil {
			t.Fatalf("Unmarshal failed: %v", err)
		}
		if !reflect.DeepEqual(parsed, lf) {
			t.Fatalf("round-trip mismatch:\ngot:  %#v\nwant: %#v", parsed, lf)
		}

		dir := t.TempDir()
		if err := lockfile.Write(dir, lf); err != nil {
			t.Fatalf("Write failed: %v", err)
		}
		fromDisk, err := lockfile.Read(dir)
		if err != nil {
			t.Fatalf("Read failed: %v", err)
		}
		if !reflect.DeepEqual(fromDisk, lf) {
			t.Fatalf("Write/Read round-trip mismatch:\ngot:  %#v\nwant: %#v", fromDisk, lf)
		}
	})

	t.Run("omits empty peer fields and false-only PeerDependenciesMeta in TOML", func(t *testing.T) {
		lf := &lockfile.Lockfile{
			LockfileVersion: lockfile.CurrentVersion,
			Root: lockfile.Root{
				Name:             "no-peers",
				Dependencies:     map[string]string{"ms": "^2.1.3"},
				PeerDependencies: map[string]string{},
				PeerDependenciesMeta: map[string]lockfile.PeerDepMeta{
					"react": {Optional: false},
				},
				Resolved: map[string]string{"ms": "2.1.3"},
			},
			Packages: []lockfile.Package{
				{
					Name:             "ms",
					Version:          "2.1.3",
					Resolved:         "https://registry.npmjs.org/ms/-/ms-2.1.3.tgz",
					Integrity:        "sha512-ms",
					PeerDependencies: map[string]string{},
				},
			},
		}

		data, err := lockfile.Marshal(lf)
		if err != nil {
			t.Fatalf("Marshal failed: %v", err)
		}
		tomlStr := string(data)
		for _, forbidden := range []string{
			"peer_dependencies",
			"peer_dependencies_meta",
		} {
			if strings.Contains(tomlStr, forbidden) {
				t.Errorf("marshaled TOML unexpectedly contains %q:\n%s", forbidden, tomlStr)
			}
		}

		parsed, err := lockfile.Unmarshal(data)
		if err != nil {
			t.Fatalf("Unmarshal failed: %v", err)
		}
		if parsed.Root.PeerDependencies != nil || parsed.Root.PeerDependenciesMeta != nil {
			t.Errorf("expected nil root peer fields after unmarshal, got peers=%v meta=%v",
				parsed.Root.PeerDependencies, parsed.Root.PeerDependenciesMeta)
		}
		if parsed.Packages[0].PeerDependencies != nil {
			t.Errorf("expected nil package PeerDependencies, got %v", parsed.Packages[0].PeerDependencies)
		}
	})

	t.Run("Normalize normalizes PeerDependenciesMeta and Marshal is deterministic without mutating input", func(t *testing.T) {
		lfRaw := &lockfile.Lockfile{
			LockfileVersion: 0,
			Root: lockfile.Root{
				Name: "norm-peers",
				PeerDependencies: map[string]string{
					"z-peer": "^2.0.0",
					"a-peer": "^1.0.0",
				},
				PeerDependenciesMeta: map[string]lockfile.PeerDepMeta{
					"z-peer": {Optional: true},
					"a-peer": {Optional: false},
					"b-peer": {},
				},
				Resolved: map[string]string{
					"a-peer": "1.0.0",
					"plugin": "3.0.0",
				},
			},
			Packages: []lockfile.Package{
				{
					Name:      "plugin",
					Version:   "3.0.0",
					Resolved:  "https://example.invalid/plugin-3.0.0.tgz",
					Integrity: "sha512-plugin",
					PeerDependencies: map[string]string{
						"z-peer": "2.0.0",
						"a-peer": "1.0.0",
					},
				},
				{
					Name:             "a-peer",
					Version:          "1.0.0",
					Resolved:         "https://example.invalid/a-peer-1.0.0.tgz",
					Integrity:        "sha512-a",
					PeerDependencies: map[string]string{},
				},
			},
		}

		lfCanonical := &lockfile.Lockfile{
			LockfileVersion: lockfile.CurrentVersion,
			Root: lockfile.Root{
				Name: "norm-peers",
				PeerDependencies: map[string]string{
					"a-peer": "^1.0.0",
					"z-peer": "^2.0.0",
				},
				PeerDependenciesMeta: map[string]lockfile.PeerDepMeta{
					"z-peer": {Optional: true},
				},
				Resolved: map[string]string{
					"a-peer": "1.0.0",
					"plugin": "3.0.0",
				},
			},
			Packages: []lockfile.Package{
				{
					Name:      "a-peer",
					Version:   "1.0.0",
					Resolved:  "https://example.invalid/a-peer-1.0.0.tgz",
					Integrity: "sha512-a",
				},
				{
					Name:      "plugin",
					Version:   "3.0.0",
					Resolved:  "https://example.invalid/plugin-3.0.0.tgz",
					Integrity: "sha512-plugin",
					PeerDependencies: map[string]string{
						"a-peer": "1.0.0",
						"z-peer": "2.0.0",
					},
				},
			},
		}

		bRaw, err := lockfile.Marshal(lfRaw)
		if err != nil {
			t.Fatalf("Marshal(lfRaw) failed: %v", err)
		}
		bCanonical, err := lockfile.Marshal(lfCanonical)
		if err != nil {
			t.Fatalf("Marshal(lfCanonical) failed: %v", err)
		}
		if !bytes.Equal(bRaw, bCanonical) {
			t.Fatalf("Marshal outputs differ:\n--- raw ---\n%s\n--- canonical ---\n%s", bRaw, bCanonical)
		}

		// Verify Marshal did NOT mutate lfRaw's PeerDependenciesMeta or empty Package.PeerDependencies.
		if len(lfRaw.Root.PeerDependenciesMeta) != 3 {
			t.Errorf("Marshal mutated input Root.PeerDependenciesMeta: %#v", lfRaw.Root.PeerDependenciesMeta)
		}
		if lfRaw.Packages[1].PeerDependencies == nil {
			t.Errorf("Marshal mutated input Package.PeerDependencies from empty map to nil")
		}

		// Call Normalize in-place and inspect exact values.
		lfRaw.Normalize()
		wantMeta := map[string]lockfile.PeerDepMeta{"z-peer": {Optional: true}}
		if !reflect.DeepEqual(lfRaw.Root.PeerDependenciesMeta, wantMeta) {
			t.Errorf("Normalize Root.PeerDependenciesMeta = %#v, want %#v", lfRaw.Root.PeerDependenciesMeta, wantMeta)
		}
		if lfRaw.Packages[0].Name != "a-peer" || lfRaw.Packages[0].PeerDependencies != nil {
			t.Errorf("Normalize Packages[0] = %+v, want a-peer with nil PeerDependencies", lfRaw.Packages[0])
		}
	})
}

func TestMatchesManifestPeerDependencies(t *testing.T) {
	baseManifest := func() *project.PackageJSON {
		return &project.PackageJSON{
			Name: "peer-project",
			Dependencies: map[string]string{
				"eslint-plugin-react": "^7.37.0",
			},
			PeerDependencies: map[string]string{
				"react":        "^18.0.0",
				"@types/react": "^18.0.0",
			},
			PeerDependenciesMeta: map[string]project.PeerDepMeta{
				"@types/react": {Optional: true},
			},
		}
	}

	// Includes:
	// - direct dep eslint-plugin-react@7.37.0 with package peer eslint@9.10.0
	// - auto-resolved transitive peer eslint@9.10.0 in Root.Resolved (NOT in package.json)
	// - required root peer react@18.3.1 in Root.Resolved and Packages
	// - optional root peer @types/react omitted from Root.Resolved
	baseLockfile := func() *lockfile.Lockfile {
		return &lockfile.Lockfile{
			LockfileVersion: lockfile.CurrentVersion,
			Root: lockfile.Root{
				Name: "peer-project",
				Dependencies: map[string]string{
					"eslint-plugin-react": "^7.37.0",
				},
				PeerDependencies: map[string]string{
					"react":        "^18.0.0",
					"@types/react": "^18.0.0",
				},
				PeerDependenciesMeta: map[string]lockfile.PeerDepMeta{
					"@types/react": {Optional: true},
				},
				Resolved: map[string]string{
					"eslint":              "9.10.0",
					"eslint-plugin-react": "7.37.0",
					"react":               "18.3.1",
				},
			},
			Packages: []lockfile.Package{
				{
					Name:     "eslint",
					Version:  "9.10.0",
					Resolved: "https://registry.npmjs.org/eslint/-/eslint-9.10.0.tgz",
				},
				{
					Name:     "eslint-plugin-react",
					Version:  "7.37.0",
					Resolved: "https://registry.npmjs.org/eslint-plugin-react/-/eslint-plugin-react-7.37.0.tgz",
					PeerDependencies: map[string]string{
						"eslint": "9.10.0",
					},
				},
				{
					Name:     "react",
					Version:  "18.3.1",
					Resolved: "https://registry.npmjs.org/react/-/react-18.3.1.tgz",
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
			name:     "exact match with required root peer, omitted optional root peer, and auto-resolved transitive peer",
			lf:       baseLockfile,
			manifest: baseManifest,
			want:     true,
		},
		{
			name: "optional root peer resolved and present in Packages is valid",
			lf: func() *lockfile.Lockfile {
				lf := baseLockfile()
				lf.Root.Resolved["@types/react"] = "18.3.5"
				lf.Packages = append(lf.Packages, lockfile.Package{
					Name:     "@types/react",
					Version:  "18.3.5",
					Resolved: "https://registry.npmjs.org/@types/react/-/react-18.3.5.tgz",
				})
				return lf
			},
			manifest: baseManifest,
			want:     true,
		},
		{
			name: "PeerDependenciesMeta optional:false in manifest matches normalized lockfile",
			lf:   baseLockfile,
			manifest: func() *project.PackageJSON {
				m := baseManifest()
				m.PeerDependenciesMeta["react"] = project.PeerDepMeta{Optional: false}
				return m
			},
			want: true,
		},
		{
			name: "PeerDependenciesMeta optional:false in lockfile matches manifest without it",
			lf: func() *lockfile.Lockfile {
				lf := baseLockfile()
				lf.Root.PeerDependenciesMeta["react"] = lockfile.PeerDepMeta{Optional: false}
				return lf
			},
			manifest: baseManifest,
			want:     true,
		},
		{
			name: "nil vs empty PeerDependencies and PeerDependenciesMeta treated equal",
			lf: func() *lockfile.Lockfile {
				return &lockfile.Lockfile{
					LockfileVersion: lockfile.CurrentVersion,
					Root: lockfile.Root{
						PeerDependencies:     map[string]string{},
						PeerDependenciesMeta: map[string]lockfile.PeerDepMeta{"unused": {Optional: false}},
					},
				}
			},
			manifest: func() *project.PackageJSON {
				return &project.PackageJSON{
					PeerDependenciesMeta: map[string]project.PeerDepMeta{"other": {Optional: false}},
				}
			},
			want: true,
		},
		{
			name: "self-peer reference on package is valid",
			lf: func() *lockfile.Lockfile {
				return &lockfile.Lockfile{
					LockfileVersion: lockfile.CurrentVersion,
					Root: lockfile.Root{
						Dependencies: map[string]string{"self-pkg": "^1.0.0"},
						Resolved:     map[string]string{"self-pkg": "1.0.0"},
					},
					Packages: []lockfile.Package{
						{
							Name:             "self-pkg",
							Version:          "1.0.0",
							Resolved:         "https://example.invalid/self-pkg-1.0.0.tgz",
							PeerDependencies: map[string]string{"self-pkg": "1.0.0"},
						},
					},
				}
			},
			manifest: func() *project.PackageJSON {
				return &project.PackageJSON{
					Dependencies: map[string]string{"self-pkg": "^1.0.0"},
				}
			},
			want: true,
		},
		{
			name: "added root peerDependency in manifest rejected",
			lf:   baseLockfile,
			manifest: func() *project.PackageJSON {
				m := baseManifest()
				m.PeerDependencies["react-dom"] = "^18.0.0"
				return m
			},
			want: false,
		},
		{
			name: "removed root peerDependency in manifest rejected",
			lf:   baseLockfile,
			manifest: func() *project.PackageJSON {
				m := baseManifest()
				delete(m.PeerDependencies, "react")
				return m
			},
			want: false,
		},
		{
			name: "changed root peerDependency range in manifest rejected",
			lf:   baseLockfile,
			manifest: func() *project.PackageJSON {
				m := baseManifest()
				m.PeerDependencies["react"] = "^19.0.0"
				return m
			},
			want: false,
		},
		{
			name: "changed root peerDependenciesMeta optional flag (optional -> required) rejected",
			lf:   baseLockfile,
			manifest: func() *project.PackageJSON {
				m := baseManifest()
				m.PeerDependenciesMeta["@types/react"] = project.PeerDepMeta{Optional: false}
				return m
			},
			want: false,
		},
		{
			name: "changed root peerDependenciesMeta optional flag (required -> optional) rejected",
			lf:   baseLockfile,
			manifest: func() *project.PackageJSON {
				m := baseManifest()
				m.PeerDependenciesMeta["react"] = project.PeerDepMeta{Optional: true}
				return m
			},
			want: false,
		},
		{
			name: "missing required root peer in Root.Resolved rejected",
			lf: func() *lockfile.Lockfile {
				lf := baseLockfile()
				delete(lf.Root.Resolved, "react")
				return lf
			},
			manifest: baseManifest,
			want:     false,
		},
		{
			name: "empty version for required root peer in Root.Resolved rejected",
			lf: func() *lockfile.Lockfile {
				lf := baseLockfile()
				lf.Root.Resolved["react"] = ""
				return lf
			},
			manifest: baseManifest,
			want:     false,
		},
		{
			name: "required root peer missing from Packages rejected",
			lf: func() *lockfile.Lockfile {
				lf := baseLockfile()
				lf.Packages = lf.Packages[:2] // drop react
				return lf
			},
			manifest: baseManifest,
			want:     false,
		},
		{
			name: "optional root peer present in Root.Resolved with empty version rejected",
			lf: func() *lockfile.Lockfile {
				lf := baseLockfile()
				lf.Root.Resolved["@types/react"] = ""
				return lf
			},
			manifest: baseManifest,
			want:     false,
		},
		{
			name: "optional root peer present in Root.Resolved but missing from Packages rejected",
			lf: func() *lockfile.Lockfile {
				lf := baseLockfile()
				lf.Root.Resolved["@types/react"] = "18.3.5"
				return lf
			},
			manifest: baseManifest,
			want:     false,
		},
		{
			name: "package PeerDependencies referencing missing package in Packages rejected",
			lf: func() *lockfile.Lockfile {
				lf := baseLockfile()
				// Drop eslint from Packages while eslint-plugin-react.PeerDependencies still references it.
				lf.Packages = lf.Packages[1:]
				return lf
			},
			manifest: baseManifest,
			want:     false,
		},
		{
			name: "package PeerDependencies with empty version string rejected",
			lf: func() *lockfile.Lockfile {
				lf := baseLockfile()
				lf.Packages[1].PeerDependencies["eslint"] = ""
				return lf
			},
			manifest: baseManifest,
			want:     false,
		},
		{
			name: "Root.Resolved auto-resolved peer version mismatching package PeerDependencies rejected",
			lf: func() *lockfile.Lockfile {
				lf := baseLockfile()
				// Root.Resolved points to eslint@8.57.0, while eslint-plugin-react references eslint@9.10.0.
				lf.Root.Resolved["eslint"] = "8.57.0"
				lf.Packages = append(lf.Packages, lockfile.Package{
					Name:     "eslint",
					Version:  "8.57.0",
					Resolved: "https://registry.npmjs.org/eslint/-/eslint-8.57.0.tgz",
				})
				return lf
			},
			manifest: baseManifest,
			want:     false,
		},
		{
			name: "unreferenced stray entry in Root.Resolved rejected even when present in Packages",
			lf: func() *lockfile.Lockfile {
				lf := baseLockfile()
				lf.Root.Resolved["unreferenced-peer"] = "1.0.0"
				lf.Packages = append(lf.Packages, lockfile.Package{
					Name:     "unreferenced-peer",
					Version:  "1.0.0",
					Resolved: "https://registry.npmjs.org/unreferenced-peer/-/unreferenced-peer-1.0.0.tgz",
				})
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
