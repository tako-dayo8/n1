package project_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/tako-dayo8/n1/internal/project"
)

func TestPackageJSONFileConstant(t *testing.T) {
	if project.PackageJSONFile != "package.json" {
		t.Fatalf("PackageJSONFile = %q, want %q", project.PackageJSONFile, "package.json")
	}
}

func TestFindRoot(t *testing.T) {
	t.Run("finds package.json in startDir itself", func(t *testing.T) {
		root := t.TempDir()
		writeFile(t, filepath.Join(root, project.PackageJSONFile), `{"name":"root-pkg"}`)

		got, err := project.FindRoot(root)
		if err != nil {
			t.Fatalf("FindRoot(%q) unexpected error: %v", root, err)
		}
		assertSamePath(t, got, root)
	})

	t.Run("walks upward from deeply nested subdirectory", func(t *testing.T) {
		root := t.TempDir()
		writeFile(t, filepath.Join(root, project.PackageJSONFile), `{"name":"ancestor-pkg"}`)

		deep := filepath.Join(root, "a", "b", "c", "d", "e")
		if err := os.MkdirAll(deep, 0o755); err != nil {
			t.Fatalf("MkdirAll: %v", err)
		}

		got, err := project.FindRoot(deep)
		if err != nil {
			t.Fatalf("FindRoot(%q) unexpected error: %v", deep, err)
		}
		assertSamePath(t, got, root)
	})

	t.Run("finds nearest ancestor when nested package.json exists", func(t *testing.T) {
		outer := t.TempDir()
		writeFile(t, filepath.Join(outer, project.PackageJSONFile), `{"name":"outer"}`)

		inner := filepath.Join(outer, "packages", "app")
		deep := filepath.Join(inner, "src", "components")
		if err := os.MkdirAll(deep, 0o755); err != nil {
			t.Fatalf("MkdirAll: %v", err)
		}
		writeFile(t, filepath.Join(inner, project.PackageJSONFile), `{"name":"inner"}`)

		got, err := project.FindRoot(deep)
		if err != nil {
			t.Fatalf("FindRoot(%q) unexpected error: %v", deep, err)
		}
		assertSamePath(t, got, inner)
	})

	t.Run("ignores directory named package.json and continues upward", func(t *testing.T) {
		root := t.TempDir()
		writeFile(t, filepath.Join(root, project.PackageJSONFile), `{"name":"real-root"}`)

		sub := filepath.Join(root, "sub")
		fakePkgDir := filepath.Join(sub, project.PackageJSONFile)
		if err := os.MkdirAll(fakePkgDir, 0o755); err != nil {
			t.Fatalf("MkdirAll fake package.json dir: %v", err)
		}
		leaf := filepath.Join(sub, "nested", "leaf")
		if err := os.MkdirAll(leaf, 0o755); err != nil {
			t.Fatalf("MkdirAll leaf: %v", err)
		}

		for _, start := range []string{sub, leaf} {
			got, err := project.FindRoot(start)
			if err != nil {
				t.Fatalf("FindRoot(%q) unexpected error: %v", start, err)
			}
			assertSamePath(t, got, root)
		}
	})

	t.Run("returns ErrNotFound when only a directory named package.json exists", func(t *testing.T) {
		dir := t.TempDir()
		ensureNoAncestorPackageJSON(t, dir)

		if err := os.MkdirAll(filepath.Join(dir, project.PackageJSONFile), 0o755); err != nil {
			t.Fatalf("MkdirAll: %v", err)
		}

		got, err := project.FindRoot(dir)
		if !errors.Is(err, project.ErrNotFound) {
			t.Fatalf("FindRoot(%q) err = %v, want errors.Is(_, ErrNotFound)", dir, err)
		}
		if got != "" {
			t.Fatalf("FindRoot(%q) root = %q, want empty string on error", dir, got)
		}
	})

	t.Run("returns ErrNotFound when no package.json exists up to root", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "isolated", "nested")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("MkdirAll: %v", err)
		}
		ensureNoAncestorPackageJSON(t, dir)

		got, err := project.FindRoot(dir)
		if !errors.Is(err, project.ErrNotFound) {
			t.Fatalf("FindRoot(%q) err = %v, want errors.Is(_, ErrNotFound)", dir, err)
		}
		if got != "" {
			t.Fatalf("FindRoot(%q) root = %q, want empty string on error", dir, got)
		}
	})

	t.Run("empty startDir resolves against cwd", func(t *testing.T) {
		root := t.TempDir()
		writeFile(t, filepath.Join(root, project.PackageJSONFile), `{"name":"cwd-pkg"}`)

		nested := filepath.Join(root, "src", "deep")
		if err := os.MkdirAll(nested, 0o755); err != nil {
			t.Fatalf("MkdirAll: %v", err)
		}

		t.Chdir(nested)
		got, err := project.FindRoot("")
		if err != nil {
			t.Fatalf("FindRoot(\"\") in nested cwd unexpected error: %v", err)
		}
		assertSamePath(t, got, root)
	})

	t.Run("empty startDir returns ErrNotFound when cwd has no ancestor package.json", func(t *testing.T) {
		dir := t.TempDir()
		ensureNoAncestorPackageJSON(t, dir)

		t.Chdir(dir)
		got, err := project.FindRoot("")
		if !errors.Is(err, project.ErrNotFound) {
			t.Fatalf("FindRoot(\"\") err = %v, want errors.Is(_, ErrNotFound)", err)
		}
		if got != "" {
			t.Fatalf("FindRoot(\"\") root = %q, want empty string on error", got)
		}
	})

	t.Run("relative startDir resolves correctly", func(t *testing.T) {
		root := t.TempDir()
		writeFile(t, filepath.Join(root, project.PackageJSONFile), `{"name":"rel-pkg"}`)

		sub := filepath.Join(root, "sub", "dir")
		if err := os.MkdirAll(sub, 0o755); err != nil {
			t.Fatalf("MkdirAll: %v", err)
		}

		t.Chdir(root)
		got, err := project.FindRoot(filepath.Join("sub", "dir"))
		if err != nil {
			t.Fatalf("FindRoot relative unexpected error: %v", err)
		}
		assertSamePath(t, got, root)
	})
}

func TestReadPackageJSON(t *testing.T) {
	t.Run("reads full manifest with string bin", func(t *testing.T) {
		dir := t.TempDir()
		raw := `{
  "name": "@scope/demo-app",
  "version": "2.3.4",
  "description": "Full manifest test",
  "private": true,
  "scripts": {
    "build": "tsc -p .",
    "test": "node --test"
  },
  "dependencies": {
    "express": "^4.21.0",
    "lodash": "4.17.21"
  },
  "devDependencies": {
    "typescript": "^5.7.0"
  },
  "engines": {
    "node": ">=18 <23"
  },
  "bin": "./bin/demo.js"
}
`
		writeFile(t, filepath.Join(dir, project.PackageJSONFile), raw)

		got, err := project.ReadPackageJSON(dir)
		if err != nil {
			t.Fatalf("ReadPackageJSON unexpected error: %v", err)
		}

		want := &project.PackageJSON{
			Name:        "@scope/demo-app",
			Version:     "2.3.4",
			Description: "Full manifest test",
			Private:     true,
			Scripts: map[string]string{
				"build": "tsc -p .",
				"test":  "node --test",
			},
			Dependencies: map[string]string{
				"express": "^4.21.0",
				"lodash":  "4.17.21",
			},
			DevDependencies: map[string]string{
				"typescript": "^5.7.0",
			},
			Engines: &project.Engines{
				Node: ">=18 <23",
			},
			Bin: "./bin/demo.js",
		}

		if !reflect.DeepEqual(got, want) {
			t.Fatalf("ReadPackageJSON mismatch:\n got: %#v\nwant: %#v", got, want)
		}
	})

	t.Run("reads manifest with map bin", func(t *testing.T) {
		dir := t.TempDir()
		raw := `{
  "name": "typescript",
  "version": "5.7.2",
  "bin": {
    "tsc": "bin/tsc",
    "tsserver": "bin/tsserver"
  }
}
`
		writeFile(t, filepath.Join(dir, project.PackageJSONFile), raw)

		got, err := project.ReadPackageJSON(dir)
		if err != nil {
			t.Fatalf("ReadPackageJSON unexpected error: %v", err)
		}
		if got.Name != "typescript" || got.Version != "5.7.2" {
			t.Fatalf("unexpected name/version: %#v", got)
		}

		binMap, ok := got.Bin.(map[string]any)
		if !ok {
			t.Fatalf("Bin type = %T, want map[string]any", got.Bin)
		}
		wantBin := map[string]any{
			"tsc":      "bin/tsc",
			"tsserver": "bin/tsserver",
		}
		if !reflect.DeepEqual(binMap, wantBin) {
			t.Fatalf("Bin = %#v, want %#v", binMap, wantBin)
		}
	})

	t.Run("reads minimal empty object", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, filepath.Join(dir, project.PackageJSONFile), "{}\n")

		got, err := project.ReadPackageJSON(dir)
		if err != nil {
			t.Fatalf("ReadPackageJSON unexpected error: %v", err)
		}
		if got == nil {
			t.Fatal("ReadPackageJSON returned nil without error")
		}
	})

	t.Run("missing file returns error wrapping ErrNotFound", func(t *testing.T) {
		dir := t.TempDir()

		got, err := project.ReadPackageJSON(dir)
		if !errors.Is(err, project.ErrNotFound) {
			t.Fatalf("ReadPackageJSON err = %v, want errors.Is(_, ErrNotFound)", err)
		}
		if got != nil {
			t.Fatalf("ReadPackageJSON pkg = %#v, want nil", got)
		}
	})

	t.Run("nonexistent directory returns error wrapping ErrNotFound", func(t *testing.T) {
		missing := filepath.Join(t.TempDir(), "does-not-exist")

		got, err := project.ReadPackageJSON(missing)
		if !errors.Is(err, project.ErrNotFound) {
			t.Fatalf("ReadPackageJSON err = %v, want errors.Is(_, ErrNotFound)", err)
		}
		if got != nil {
			t.Fatalf("ReadPackageJSON pkg = %#v, want nil", got)
		}
	})

	t.Run("package.json as directory returns error", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.MkdirAll(filepath.Join(dir, project.PackageJSONFile), 0o755); err != nil {
			t.Fatalf("MkdirAll: %v", err)
		}

		got, err := project.ReadPackageJSON(dir)
		if err == nil {
			t.Fatalf("ReadPackageJSON on directory package.json succeeded: %#v", got)
		}
	})

	invalidCases := []struct {
		name    string
		content string
	}{
		{name: "malformed json", content: `{"name": "broken"`},
		{name: "trailing comma", content: `{"name": "broken",}`},
		{name: "empty file", content: ``},
		{name: "whitespace only", content: "   \n\t  "},
		{name: "json array", content: `[]`},
		{name: "json non-empty array", content: `["a", "b"]`},
		{name: "json string", content: `"str"`},
		{name: "json null", content: `null`},
		{name: "json number", content: `42`},
		{name: "json boolean", content: `true`},
	}

	for _, tc := range invalidCases {
		t.Run("rejects "+tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeFile(t, filepath.Join(dir, project.PackageJSONFile), tc.content)

			got, err := project.ReadPackageJSON(dir)
			if err == nil {
				t.Fatalf("ReadPackageJSON(%s) expected error, got pkg=%#v", tc.name, got)
			}
			if got != nil {
				t.Fatalf("ReadPackageJSON(%s) returned non-nil pkg on error: %#v", tc.name, got)
			}
		})
	}
}

func TestWritePackageJSON(t *testing.T) {
	t.Run("rejects nil PackageJSON", func(t *testing.T) {
		dir := t.TempDir()

		err := project.WritePackageJSON(dir, nil)
		if err == nil {
			t.Fatal("WritePackageJSON(dir, nil) expected error, got nil")
		}

		if _, statErr := os.Stat(filepath.Join(dir, project.PackageJSONFile)); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("package.json should not be created on nil input, statErr=%v", statErr)
		}
	})

	t.Run("formats with 2-space indent, trailing newline, and no HTML escaping", func(t *testing.T) {
		dir := t.TempDir()
		pkg := &project.PackageJSON{
			Name:    "format-test",
			Version: "1.0.0",
			Private: true,
			Scripts: map[string]string{
				"check": "echo a && echo b",
			},
			Engines: &project.Engines{
				Node: ">=18 <23",
			},
		}

		if err := project.WritePackageJSON(dir, pkg); err != nil {
			t.Fatalf("WritePackageJSON unexpected error: %v", err)
		}

		data, err := os.ReadFile(filepath.Join(dir, project.PackageJSONFile))
		if err != nil {
			t.Fatalf("ReadFile: %v", err)
		}
		text := string(data)

		if !strings.HasSuffix(text, "\n") {
			t.Errorf("expected trailing newline, got %q", text)
		}
		if strings.Contains(text, "\t") {
			t.Errorf("expected 2-space indentation without tabs, got:\n%s", text)
		}
		if !strings.Contains(text, "\n  \"name\": \"format-test\"") {
			t.Errorf("expected 2-space indent for top-level field, got:\n%s", text)
		}
		if !strings.Contains(text, "\n    \"node\": \">=18 <23\"") {
			t.Errorf("expected 4-space indent for nested engines.node with unescaped range, got:\n%s", text)
		}
		if strings.Contains(text, `\u003c`) || strings.Contains(text, `\u003e`) || strings.Contains(text, `\u0026`) {
			t.Errorf("HTML characters must not be escaped, got:\n%s", text)
		}
		if !strings.Contains(text, `"echo a && echo b"`) {
			t.Errorf("expected unescaped '&&' in script, got:\n%s", text)
		}
	})

	t.Run("atomic write leaves no leftover tmp files", func(t *testing.T) {
		dir := t.TempDir()
		pkg1 := &project.PackageJSON{Name: "first", Version: "1.0.0"}
		pkg2 := &project.PackageJSON{Name: "second", Version: "2.0.0"}

		if err := project.WritePackageJSON(dir, pkg1); err != nil {
			t.Fatalf("first WritePackageJSON failed: %v", err)
		}
		if err := project.WritePackageJSON(dir, pkg2); err != nil {
			t.Fatalf("second WritePackageJSON failed: %v", err)
		}

		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatalf("ReadDir: %v", err)
		}
		if len(entries) != 1 || entries[0].Name() != project.PackageJSONFile {
			names := make([]string, 0, len(entries))
			for _, e := range entries {
				names = append(names, e.Name())
			}
			t.Fatalf("unexpected directory entries after WritePackageJSON: %v (want only [%s])", names, project.PackageJSONFile)
		}

		got, err := project.ReadPackageJSON(dir)
		if err != nil {
			t.Fatalf("ReadPackageJSON after overwrite: %v", err)
		}
		if got.Name != "second" || got.Version != "2.0.0" {
			t.Fatalf("overwritten content mismatch: %#v", got)
		}
	})

	t.Run("round-trip preserves data accurately with string bin", func(t *testing.T) {
		dir := t.TempDir()
		want := &project.PackageJSON{
			Name:        "roundtrip-str",
			Version:     "0.1.0",
			Description: "Round-trip verification",
			Private:     true,
			Scripts: map[string]string{
				"dev":   "node index.js",
				"build": "esbuild src/index.ts --bundle && echo done",
			},
			Dependencies: map[string]string{
				"express": "^4.21.0",
			},
			DevDependencies: map[string]string{
				"@types/node": "^22.0.0",
			},
			Engines: &project.Engines{
				Node: ">=18 <23",
			},
			Bin: "bin/cli.js",
		}

		if err := project.WritePackageJSON(dir, want); err != nil {
			t.Fatalf("WritePackageJSON: %v", err)
		}
		got, err := project.ReadPackageJSON(dir)
		if err != nil {
			t.Fatalf("ReadPackageJSON: %v", err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("round-trip mismatch:\n got: %#v\nwant: %#v", got, want)
		}
	})

	t.Run("round-trip preserves data accurately with map bin", func(t *testing.T) {
		dir := t.TempDir()
		want := &project.PackageJSON{
			Name:    "@org/roundtrip-map",
			Version: "3.2.1",
			Bin: map[string]any{
				"cli-a": "bin/a.js",
				"cli-b": "bin/b.js",
			},
		}

		if err := project.WritePackageJSON(dir, want); err != nil {
			t.Fatalf("WritePackageJSON: %v", err)
		}
		got, err := project.ReadPackageJSON(dir)
		if err != nil {
			t.Fatalf("ReadPackageJSON: %v", err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("round-trip mismatch:\n got: %#v\nwant: %#v", got, want)
		}
	})

	t.Run("returns error for nonexistent target directory", func(t *testing.T) {
		missing := filepath.Join(t.TempDir(), "no-such-dir")
		err := project.WritePackageJSON(missing, &project.PackageJSON{Name: "x"})
		if err == nil {
			t.Fatal("WritePackageJSON into nonexistent dir expected error, got nil")
		}
	})
}

func TestDefaultPackageName(t *testing.T) {
	npmSafePattern := regexp.MustCompile(`^[a-z0-9]([a-z0-9._-]*[a-z0-9])?$`)

	exactCases := []struct {
		name string
		dir  string
		want string
	}{
		{name: "already safe", dir: "/workspace/my-app", want: "my-app"},
		{name: "uppercase to lowercase", dir: "/workspace/MyApp", want: "myapp"},
		{name: "spaces collapsed to single dash", dir: "/workspace/My   Cool   App", want: "my-cool-app"},
		{name: "multiple dashes collapsed", dir: "/workspace/foo---bar--baz", want: "foo-bar-baz"},
		{name: "special chars replaced and trimmed", dir: "/workspace/Hello@World!!", want: "hello-world"},
		{name: "leading and trailing dots trimmed", dir: "/workspace/...my-app...", want: "my-app"},
		{name: "leading and trailing dashes trimmed", dir: "/workspace/---my-app---", want: "my-app"},
		{name: "mixed leading and trailing dots and dashes trimmed", dir: "/workspace/.-.my-app.-.", want: "my-app"},
		{name: "hidden directory leading dot trimmed", dir: "/workspace/.secret-proj", want: "secret-proj"},
		{name: "empty string fallback", dir: "", want: "n1-project"},
		{name: "whitespace only fallback", dir: "   ", want: "n1-project"},
		{name: "filesystem root fallback", dir: "/", want: "n1-project"},
		{name: "symbols only fallback", dir: "/workspace/!!!@@@###", want: "n1-project"},
		{name: "dashes only fallback", dir: "/workspace/---", want: "n1-project"},
		{name: "dots only fallback", dir: "/workspace/...", want: "n1-project"},
		{name: "dots and dashes only fallback", dir: "/workspace/.-.-.", want: "n1-project"},
		{name: "non-ascii only fallback", dir: "/workspace/日本語プロジェクト", want: "n1-project"},
	}

	for _, tc := range exactCases {
		t.Run(tc.name, func(t *testing.T) {
			got := project.DefaultPackageName(tc.dir)
			if got != tc.want {
				t.Fatalf("DefaultPackageName(%q) = %q, want %q", tc.dir, got, tc.want)
			}
			if !npmSafePattern.MatchString(got) {
				t.Fatalf("DefaultPackageName(%q) = %q is not npm-safe", tc.dir, got)
			}
		})
	}

	t.Run("normalizes mixed uppercase spaces underscore and punctuation", func(t *testing.T) {
		got := project.DefaultPackageName("/tmp/My Cool_App!!")
		if !npmSafePattern.MatchString(got) {
			t.Fatalf("DefaultPackageName returned non-npm-safe name %q", got)
		}
		if strings.Contains(got, "--") {
			t.Fatalf("DefaultPackageName did not collapse consecutive dashes: %q", got)
		}
		if got != "my-cool_app" && got != "my-cool-app" {
			t.Fatalf("DefaultPackageName(\"/tmp/My Cool_App!!\") = %q, want \"my-cool_app\" or \"my-cool-app\"", got)
		}
	})
}

func TestInit(t *testing.T) {
	t.Run("creates minimal package.json with derived name", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "My Sample App")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("MkdirAll: %v", err)
		}

		pkg, err := project.Init(dir)
		if err != nil {
			t.Fatalf("Init(%q) unexpected error: %v", dir, err)
		}
		if pkg == nil {
			t.Fatal("Init returned nil *PackageJSON")
		}

		wantName := project.DefaultPackageName(dir)
		if pkg.Name != wantName {
			t.Errorf("pkg.Name = %q, want %q", pkg.Name, wantName)
		}
		if pkg.Version != "1.0.0" {
			t.Errorf("pkg.Version = %q, want %q", pkg.Version, "1.0.0")
		}
		if !pkg.Private {
			t.Errorf("pkg.Private = false, want true")
		}
		if pkg.Scripts == nil {
			t.Errorf("pkg.Scripts = nil, want non-nil map")
		}

		raw, err := os.ReadFile(filepath.Join(dir, project.PackageJSONFile))
		if err != nil {
			t.Fatalf("ReadFile package.json: %v", err)
		}
		if !json.Valid(raw) {
			t.Fatalf("generated package.json is not valid JSON:\n%s", string(raw))
		}
		if !strings.HasSuffix(string(raw), "\n") {
			t.Errorf("generated package.json missing trailing newline")
		}

		readBack, err := project.ReadPackageJSON(dir)
		if err != nil {
			t.Fatalf("ReadPackageJSON after Init: %v", err)
		}
		if readBack.Name != wantName || readBack.Version != "1.0.0" || !readBack.Private {
			t.Fatalf("ReadPackageJSON mismatch after Init: %#v", readBack)
		}
	})

	t.Run("refuses to overwrite existing package.json and preserves content byte-for-byte", func(t *testing.T) {
		dir := t.TempDir()
		original := []byte("{\n  \"name\": \"custom-existing\",\n  \"version\": \"9.9.9\",\n  \"extra\": [1, 2, 3]\n}\n")
		pkgPath := filepath.Join(dir, project.PackageJSONFile)
		if err := os.WriteFile(pkgPath, original, 0o644); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}

		pkg, err := project.Init(dir)
		if !errors.Is(err, project.ErrAlreadyExists) {
			t.Fatalf("Init on existing package.json err = %v, want errors.Is(_, ErrAlreadyExists)", err)
		}
		if pkg != nil {
			t.Fatalf("Init returned non-nil pkg on ErrAlreadyExists: %#v", pkg)
		}

		after, err := os.ReadFile(pkgPath)
		if err != nil {
			t.Fatalf("ReadFile after refused Init: %v", err)
		}
		if !bytes.Equal(after, original) {
			t.Fatalf("existing package.json was modified!\n got: %q\nwant: %q", string(after), string(original))
		}
	})

	t.Run("empty dir initializes in cwd", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "CWD Init Project")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("MkdirAll: %v", err)
		}
		t.Chdir(dir)

		pkg, err := project.Init("")
		if err != nil {
			t.Fatalf("Init(\"\") unexpected error: %v", err)
		}
		if pkg == nil {
			t.Fatal("Init(\"\") returned nil *PackageJSON")
		}
		wantName := project.DefaultPackageName(dir)
		if pkg.Name != wantName {
			t.Errorf("pkg.Name = %q, want %q", pkg.Name, wantName)
		}
		if pkg.Version != "1.0.0" {
			t.Errorf("pkg.Version = %q, want %q", pkg.Version, "1.0.0")
		}
		if !pkg.Private {
			t.Errorf("pkg.Private = false, want true")
		}
		if pkg.Scripts == nil {
			t.Errorf("pkg.Scripts = nil, want non-nil map")
		}

		if _, err := os.Stat(filepath.Join(dir, project.PackageJSONFile)); err != nil {
			t.Fatalf("package.json not created in cwd: %v", err)
		}

		if _, err := project.Init(""); !errors.Is(err, project.ErrAlreadyExists) {
			t.Fatalf("second Init(\"\") err = %v, want errors.Is(_, ErrAlreadyExists)", err)
		}
	})

	t.Run("creates non-existent target directory and writes package.json", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "my-app")

		pkg, err := project.Init(dir)
		if err != nil {
			t.Fatalf("Init(%q) unexpected error: %v", dir, err)
		}
		if pkg == nil {
			t.Fatal("Init returned nil *PackageJSON")
		}
		if pkg.Name != "my-app" {
			t.Errorf("pkg.Name = %q, want %q", pkg.Name, "my-app")
		}
		if pkg.Version != "1.0.0" {
			t.Errorf("pkg.Version = %q, want %q", pkg.Version, "1.0.0")
		}
		if !pkg.Private {
			t.Errorf("pkg.Private = false, want true")
		}
		if pkg.Scripts == nil {
			t.Errorf("pkg.Scripts = nil, want non-nil map")
		}

		info, err := os.Stat(dir)
		if err != nil {
			t.Fatalf("Stat(%q): %v", dir, err)
		}
		if !info.IsDir() {
			t.Fatalf("expected %q to be a directory", dir)
		}

		raw, err := os.ReadFile(filepath.Join(dir, project.PackageJSONFile))
		if err != nil {
			t.Fatalf("ReadFile package.json: %v", err)
		}
		if !json.Valid(raw) {
			t.Fatalf("generated package.json is not valid JSON:\n%s", string(raw))
		}
		if !strings.HasSuffix(string(raw), "\n") {
			t.Errorf("generated package.json missing trailing newline")
		}

		readBack, err := project.ReadPackageJSON(dir)
		if err != nil {
			t.Fatalf("ReadPackageJSON after Init: %v", err)
		}
		if readBack.Name != "my-app" || readBack.Version != "1.0.0" || !readBack.Private {
			t.Fatalf("ReadPackageJSON mismatch after Init: %#v", readBack)
		}
	})

	t.Run("creates nested non-existent directories and writes package.json", func(t *testing.T) {
		root := t.TempDir()
		parentDir := filepath.Join(root, "apps")
		dir := filepath.Join(parentDir, "web-app")

		pkg, err := project.Init(dir)
		if err != nil {
			t.Fatalf("Init(%q) unexpected error: %v", dir, err)
		}
		if pkg == nil {
			t.Fatal("Init returned nil *PackageJSON")
		}
		if pkg.Name != "web-app" {
			t.Errorf("pkg.Name = %q, want %q", pkg.Name, "web-app")
		}
		if pkg.Version != "1.0.0" {
			t.Errorf("pkg.Version = %q, want %q", pkg.Version, "1.0.0")
		}
		if !pkg.Private {
			t.Errorf("pkg.Private = false, want true")
		}

		for _, d := range []string{parentDir, dir} {
			info, err := os.Stat(d)
			if err != nil {
				t.Fatalf("Stat(%q): %v", d, err)
			}
			if !info.IsDir() {
				t.Fatalf("expected %q to be a directory", d)
			}
		}

		readBack, err := project.ReadPackageJSON(dir)
		if err != nil {
			t.Fatalf("ReadPackageJSON after Init: %v", err)
		}
		if readBack.Name != "web-app" || readBack.Version != "1.0.0" || !readBack.Private {
			t.Fatalf("ReadPackageJSON mismatch after Init: %#v", readBack)
		}
	})

	t.Run("returns error and preserves file when target path is a regular file", func(t *testing.T) {
		filePath := filepath.Join(t.TempDir(), "existing-file")
		original := []byte("original file content\n")
		if err := os.WriteFile(filePath, original, 0o644); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}

		pkg, err := project.Init(filePath)
		if err == nil {
			t.Fatalf("Init(%q) expected error for regular file target, got nil (pkg=%#v)", filePath, pkg)
		}
		if pkg != nil {
			t.Fatalf("Init(%q) returned non-nil pkg on error: %#v", filePath, pkg)
		}

		info, err := os.Stat(filePath)
		if err != nil {
			t.Fatalf("Stat(%q) after failed Init: %v", filePath, err)
		}
		if info.IsDir() {
			t.Fatalf("target path %q was replaced with a directory", filePath)
		}

		after, err := os.ReadFile(filePath)
		if err != nil {
			t.Fatalf("ReadFile(%q) after failed Init: %v", filePath, err)
		}
		if !bytes.Equal(after, original) {
			t.Fatalf("existing file was modified!\n got: %q\nwant: %q", string(after), string(original))
		}
	})
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("WriteFile(%q): %v", path, err)
	}
}

func assertSamePath(t *testing.T, got, want string) {
	t.Helper()
	gotAbs, err := filepath.Abs(got)
	if err != nil {
		t.Fatalf("filepath.Abs(%q): %v", got, err)
	}
	wantAbs, err := filepath.Abs(want)
	if err != nil {
		t.Fatalf("filepath.Abs(%q): %v", want, err)
	}
	if resolved, err := filepath.EvalSymlinks(gotAbs); err == nil {
		gotAbs = resolved
	}
	if resolved, err := filepath.EvalSymlinks(wantAbs); err == nil {
		wantAbs = resolved
	}
	if gotAbs != wantAbs {
		t.Fatalf("path = %q, want %q", gotAbs, wantAbs)
	}
}

func ensureNoAncestorPackageJSON(t *testing.T, dir string) {
	t.Helper()
	cur, err := filepath.Abs(dir)
	if err != nil {
		t.Fatalf("filepath.Abs(%q): %v", dir, err)
	}
	for {
		candidate := filepath.Join(cur, project.PackageJSONFile)
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
			t.Fatalf("test environment precondition failed: ancestor %q already exists", candidate)
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return
		}
		cur = parent
	}
}

func TestPackageJSONOptionalDependencies(t *testing.T) {
	t.Run("reads and writes optionalDependencies without placing it in Extra", func(t *testing.T) {
		dir := t.TempDir()
		raw := `{
  "name": "opt-app",
  "version": "1.0.0",
  "dependencies": {
    "esbuild": "^0.28.2"
  },
  "devDependencies": {
    "typescript": "^5.7.0"
  },
  "optionalDependencies": {
    "fsevents": "^2.3.3",
    "@esbuild/linux-x64": "0.28.2"
  }
}
`
		writeFile(t, filepath.Join(dir, project.PackageJSONFile), raw)

		got, err := project.ReadPackageJSON(dir)
		if err != nil {
			t.Fatalf("ReadPackageJSON failed: %v", err)
		}
		wantOpt := map[string]string{
			"fsevents":           "^2.3.3",
			"@esbuild/linux-x64": "0.28.2",
		}
		if !reflect.DeepEqual(got.OptionalDependencies, wantOpt) {
			t.Fatalf("OptionalDependencies = %#v, want %#v", got.OptionalDependencies, wantOpt)
		}
		if _, exists := got.Extra["optionalDependencies"]; exists {
			t.Errorf("optionalDependencies must not appear in Extra: %#v", got.Extra)
		}

		// Modify optionalDependencies, write back, and re-read.
		got.OptionalDependencies["@rollup/rollup-linux-x64-musl"] = "4.70.2"
		delete(got.OptionalDependencies, "fsevents")
		if err := project.WritePackageJSON(dir, got); err != nil {
			t.Fatalf("WritePackageJSON failed: %v", err)
		}

		after, err := project.ReadPackageJSON(dir)
		if err != nil {
			t.Fatalf("ReadPackageJSON after write failed: %v", err)
		}
		wantAfter := map[string]string{
			"@esbuild/linux-x64":            "0.28.2",
			"@rollup/rollup-linux-x64-musl": "4.70.2",
		}
		if !reflect.DeepEqual(after.OptionalDependencies, wantAfter) {
			t.Fatalf("OptionalDependencies after round-trip = %#v, want %#v", after.OptionalDependencies, wantAfter)
		}
		if after.Extra != nil {
			t.Errorf("expected nil Extra, got %#v", after.Extra)
		}
	})

	t.Run("omits optionalDependencies when nil or empty", func(t *testing.T) {
		dir := t.TempDir()
		pkg := &project.PackageJSON{
			Name:                 "no-opt",
			Version:              "1.0.0",
			OptionalDependencies: map[string]string{},
		}
		if err := project.WritePackageJSON(dir, pkg); err != nil {
			t.Fatalf("WritePackageJSON failed: %v", err)
		}
		data, err := os.ReadFile(filepath.Join(dir, project.PackageJSONFile))
		if err != nil {
			t.Fatalf("ReadFile: %v", err)
		}
		if strings.Contains(string(data), "optionalDependencies") {
			t.Errorf("expected empty optionalDependencies to be omitted, got:\n%s", string(data))
		}
	})

	t.Run("rejects invalid optionalDependencies type", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, filepath.Join(dir, project.PackageJSONFile), `{"name":"bad","optionalDependencies":["fsevents"]}`)
		if _, err := project.ReadPackageJSON(dir); err == nil {
			t.Fatalf("expected error for array optionalDependencies, got nil")
		}
	})
}

func TestPackageJSONRoundTripPreservesExtraKeys(t *testing.T) {
	dir := t.TempDir()
	original := `{
  "name": "preserve-pkg",
  "version": "1.2.3",
  "description": "Preserve unknown fields",
  "private": true,
  "type": "module",
  "main": "./dist/index.cjs",
  "exports": {
    ".": {
      "types": "./dist/index.d.ts",
      "import": "./dist/index.mjs",
      "require": "./dist/index.cjs"
    },
    "./subpath": ["./dist/sub-a.js", "./dist/sub-b.js"]
  },
  "peerDependencies": {
    "react": ">=18 <22",
    "typescript": ">=5.0.0"
  },
  "files": ["dist", "README.md", "LICENSE"],
  "license": "MPL-2.0",
  "keywords": ["node", "cli", "package-manager"],
  "customBool": false,
  "customNum": 42,
  "customNull": null,
  "customNested": {
    "flag": true,
    "range": ">=18 <22 && !=20.0.0"
  },
  "dependencies": {
    "lodash": "^4.17.21",
    "old-dep": "^1.0.0"
  },
  "optionalDependencies": {
    "fsevents": "^2.3.3"
  }
}
`
	writeFile(t, filepath.Join(dir, project.PackageJSONFile), original)

	// Step 1: ReadPackageJSON.
	pkg, err := project.ReadPackageJSON(dir)
	if err != nil {
		t.Fatalf("ReadPackageJSON failed: %v", err)
	}
	wantExtraKeys := []string{
		"customBool", "customNested", "customNull", "customNum",
		"exports", "files", "keywords", "license", "main", "type",
	}
	for _, k := range wantExtraKeys {
		if _, ok := pkg.Extra[k]; !ok {
			t.Errorf("missing expected Extra key %q", k)
		}
	}
	if _, ok := pkg.Extra["peerDependencies"]; ok {
		t.Errorf("peerDependencies is a known key and must not appear in Extra: %#v", pkg.Extra)
	}
	wantPeers := map[string]string{
		"react":      ">=18 <22",
		"typescript": ">=5.0.0",
	}
	if !reflect.DeepEqual(pkg.PeerDependencies, wantPeers) {
		t.Errorf("PeerDependencies = %#v, want %#v", pkg.PeerDependencies, wantPeers)
	}

	// Step 2: Modify Dependencies (add, update, remove) and WritePackageJSON.
	pkg.Dependencies["tsx"] = "^4.19.0"
	pkg.Dependencies["lodash"] = "^4.17.22"
	delete(pkg.Dependencies, "old-dep")

	if err := project.WritePackageJSON(dir, pkg); err != nil {
		t.Fatalf("WritePackageJSON failed: %v", err)
	}

	// Step 3: ReadPackageJSON again and verify both modified Dependencies and all Extra keys.
	roundTripped, err := project.ReadPackageJSON(dir)
	if err != nil {
		t.Fatalf("ReadPackageJSON after write failed: %v", err)
	}
	wantDeps := map[string]string{
		"lodash": "^4.17.22",
		"tsx":    "^4.19.0",
	}
	if !reflect.DeepEqual(roundTripped.Dependencies, wantDeps) {
		t.Errorf("Dependencies = %#v, want %#v", roundTripped.Dependencies, wantDeps)
	}
	wantOpt := map[string]string{"fsevents": "^2.3.3"}
	if !reflect.DeepEqual(roundTripped.OptionalDependencies, wantOpt) {
		t.Errorf("OptionalDependencies = %#v, want %#v", roundTripped.OptionalDependencies, wantOpt)
	}
	if !reflect.DeepEqual(roundTripped.PeerDependencies, wantPeers) {
		t.Errorf("PeerDependencies after round-trip = %#v, want %#v", roundTripped.PeerDependencies, wantPeers)
	}
	if _, ok := roundTripped.Extra["peerDependencies"]; ok {
		t.Errorf("roundTripped.Extra must not contain known key peerDependencies")
	}

	// Compare semantic JSON equality of every preserved Extra key against original.
	var origMap, afterMap map[string]any
	if err := json.Unmarshal([]byte(original), &origMap); err != nil {
		t.Fatalf("unmarshal original JSON: %v", err)
	}
	afterRaw, err := os.ReadFile(filepath.Join(dir, project.PackageJSONFile))
	if err != nil {
		t.Fatalf("ReadFile after write: %v", err)
	}
	if err := json.Unmarshal(afterRaw, &afterMap); err != nil {
		t.Fatalf("unmarshal after JSON: %v", err)
	}
	for _, k := range wantExtraKeys {
		if !reflect.DeepEqual(afterMap[k], origMap[k]) {
			t.Errorf("preserved key %q mismatch:\n got: %#v\nwant: %#v", k, afterMap[k], origMap[k])
		}
		if _, ok := roundTripped.Extra[k]; !ok {
			t.Errorf("roundTripped.Extra missing key %q", k)
		}
	}
}

func TestPackageJSONNoHTMLEscapingInKnownAndExtra(t *testing.T) {
	dir := t.TempDir()
	input := `{
  "name": "html-unescaped",
  "version": "1.0.0",
  "scripts": {
    "check": "node -e 'process.exit(1 < 2 && 3 > 2 ? 0 : 1)'"
  },
  "dependencies": {
    "dep-a": ">=18 <22"
  },
  "optionalDependencies": {
    "opt-a": ">=1.0.0 <2.0.0"
  },
  "engines": {
    "node": ">=18 <22"
  },
  "peerDependencies": {
    "react": ">=18 <22",
    "next": ">=14 <16"
  },
  "customExpr": "a >=18 && b <22",
  "custom<>&Key": {
    "range": ">=18 <22"
  }
}
`
	writeFile(t, filepath.Join(dir, project.PackageJSONFile), input)

	pkg, err := project.ReadPackageJSON(dir)
	if err != nil {
		t.Fatalf("ReadPackageJSON failed: %v", err)
	}
	if err := project.WritePackageJSON(dir, pkg); err != nil {
		t.Fatalf("WritePackageJSON failed: %v", err)
	}

	rawBytes, err := os.ReadFile(filepath.Join(dir, project.PackageJSONFile))
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	text := string(rawBytes)

	for _, escaped := range []string{`\u003c`, `\u003e`, `\u0026`} {
		if strings.Contains(text, escaped) {
			t.Errorf("output must not contain HTML-escaped sequence %s:\n%s", escaped, text)
		}
	}

	wantSubstrings := []string{
		`"dep-a": ">=18 <22"`,
		`"opt-a": ">=1.0.0 <2.0.0"`,
		`"node": ">=18 <22"`,
		`"react": ">=18 <22"`,
		`"next": ">=14 <16"`,
		`"customExpr": "a >=18 && b <22"`,
		`"custom<>&Key": {`,
		`1 < 2 && 3 > 2`,
	}
	for _, want := range wantSubstrings {
		if !strings.Contains(text, want) {
			t.Errorf("expected unescaped substring %q in output:\n%s", want, text)
		}
	}
}

func TestPackageJSONDeterministicOrderingAndNoDuplicateKeys(t *testing.T) {
	t.Run("known fields precede alphabetically sorted Extra keys and duplicate known keys in Extra are ignored", func(t *testing.T) {
		dir := t.TempDir()
		pkg := &project.PackageJSON{
			Name:        "ordered-pkg",
			Version:     "2.0.0",
			Description: "Deterministic ordering test",
			Private:     true,
			Scripts:     map[string]string{"test": "node --test"},
			Dependencies: map[string]string{
				"esbuild": "^0.28.2",
			},
			DevDependencies: map[string]string{
				"typescript": "^5.7.0",
			},
			OptionalDependencies: map[string]string{
				"fsevents": "^2.3.3",
			},
			PeerDependencies: map[string]string{
				"react": ">=18 <22",
			},
			PeerDependenciesMeta: map[string]project.PeerDepMeta{
				"react": {Optional: true},
			},
			Engines: &project.Engines{Node: ">=18 <22"},
			Bin:     "./bin/cli.js",
			Extra: map[string]json.RawMessage{
				// Unknown keys in intentionally unsorted order.
				"zebra":    json.RawMessage(`"last"`),
				"type":     json.RawMessage(`"module"`),
				"alpha":    json.RawMessage(`"first-extra"`),
				"main":     json.RawMessage(`"./index.js"`),
				"exports":  json.RawMessage(`{".":"./index.js"}`),
				"files":    json.RawMessage(`["dist"]`),
				"license":  json.RawMessage(`"MPL-2.0"`),
				"keywords": json.RawMessage(`["n1"]`),
				// Colliding known key names that MUST be ignored (no duplicates).
				"name":                 json.RawMessage(`"shadow-name"`),
				"version":              json.RawMessage(`"9.9.9"`),
				"dependencies":         json.RawMessage(`{"evil":"1.0.0"}`),
				"optionalDependencies": json.RawMessage(`{"evil-opt":"1.0.0"}`),
				"peerDependencies":     json.RawMessage(`{"evil-peer":"1.0.0"}`),
				"peerDependenciesMeta": json.RawMessage(`{"evil-peer":{"optional":true}}`),
				"engines":              json.RawMessage(`{"node":">=99"}`),
				"bin":                  json.RawMessage(`"./shadow.js"`),
			},
		}

		if err := project.WritePackageJSON(dir, pkg); err != nil {
			t.Fatalf("WritePackageJSON failed: %v", err)
		}
		firstBytes, err := os.ReadFile(filepath.Join(dir, project.PackageJSONFile))
		if err != nil {
			t.Fatalf("ReadFile: %v", err)
		}

		// Parse top-level JSON keys in exact wire order and verify zero duplicates.
		gotKeys := parseTopLevelJSONKeys(t, firstBytes)
		wantKeys := []string{
			// Known fields in canonical struct order:
			"name",
			"version",
			"description",
			"private",
			"scripts",
			"dependencies",
			"devDependencies",
			"optionalDependencies",
			"peerDependencies",
			"peerDependenciesMeta",
			"engines",
			"bin",
			// Non-colliding Extra keys in alphabetical order:
			"alpha",
			"exports",
			"files",
			"keywords",
			"license",
			"main",
			"type",
			"zebra",
		}
		if !reflect.DeepEqual(gotKeys, wantKeys) {
			t.Fatalf("top-level JSON key order mismatch:\n got: %v\nwant: %v\nraw:\n%s", gotKeys, wantKeys, string(firstBytes))
		}

		// Verify struct values won over colliding Extra entries.
		readBack, err := project.ReadPackageJSON(dir)
		if err != nil {
			t.Fatalf("ReadPackageJSON: %v", err)
		}
		if readBack.Name != "ordered-pkg" || readBack.Version != "2.0.0" {
			t.Errorf("known fields overwritten by Extra: name=%q version=%q", readBack.Name, readBack.Version)
		}
		if _, hasEvil := readBack.Dependencies["evil"]; hasEvil {
			t.Errorf("colliding Extra dependencies leaked into output: %#v", readBack.Dependencies)
		}
		if _, hasEvil := readBack.PeerDependencies["evil-peer"]; hasEvil {
			t.Errorf("colliding Extra peerDependencies leaked into output: %#v", readBack.PeerDependencies)
		}
		if _, hasEvil := readBack.PeerDependenciesMeta["evil-peer"]; hasEvil {
			t.Errorf("colliding Extra peerDependenciesMeta leaked into output: %#v", readBack.PeerDependenciesMeta)
		}

		// Verify deterministic byte-for-byte output across repeated writes.
		for i := range 5 {
			if err := project.WritePackageJSON(dir, pkg); err != nil {
				t.Fatalf("repeat WritePackageJSON %d failed: %v", i, err)
			}
			againBytes, err := os.ReadFile(filepath.Join(dir, project.PackageJSONFile))
			if err != nil {
				t.Fatalf("repeat ReadFile %d: %v", i, err)
			}
			if !bytes.Equal(againBytes, firstBytes) {
				t.Fatalf("non-deterministic output on write %d:\n got:\n%s\nwant:\n%s", i, string(againBytes), string(firstBytes))
			}
		}
	})

	t.Run("Extra-only PackageJSON without known fields marshals cleanly", func(t *testing.T) {
		dir := t.TempDir()
		pkg := &project.PackageJSON{
			Extra: map[string]json.RawMessage{
				"type":    json.RawMessage(`"module"`),
				"license": json.RawMessage(`"MPL-2.0"`),
				"empty":   nil,
			},
		}
		if err := project.WritePackageJSON(dir, pkg); err != nil {
			t.Fatalf("WritePackageJSON failed: %v", err)
		}
		raw, err := os.ReadFile(filepath.Join(dir, project.PackageJSONFile))
		if err != nil {
			t.Fatalf("ReadFile: %v", err)
		}
		gotKeys := parseTopLevelJSONKeys(t, raw)
		wantKeys := []string{"empty", "license", "type"}
		if !reflect.DeepEqual(gotKeys, wantKeys) {
			t.Fatalf("keys = %v, want %v\nraw:\n%s", gotKeys, wantKeys, string(raw))
		}
		if !strings.Contains(string(raw), `"empty": null`) {
			t.Errorf("expected nil Extra RawMessage to encode as null, got:\n%s", string(raw))
		}
	})

	t.Run("Extra containing only colliding known keys produces no duplicates", func(t *testing.T) {
		dir := t.TempDir()
		pkg := &project.PackageJSON{
			Name: "only-known",
			Extra: map[string]json.RawMessage{
				"name":    json.RawMessage(`"ignored"`),
				"version": json.RawMessage(`"9.9.9"`),
			},
		}
		if err := project.WritePackageJSON(dir, pkg); err != nil {
			t.Fatalf("WritePackageJSON failed: %v", err)
		}
		raw, err := os.ReadFile(filepath.Join(dir, project.PackageJSONFile))
		if err != nil {
			t.Fatalf("ReadFile: %v", err)
		}
		gotKeys := parseTopLevelJSONKeys(t, raw)
		wantKeys := []string{"name"}
		if !reflect.DeepEqual(gotKeys, wantKeys) {
			t.Fatalf("keys = %v, want %v\nraw:\n%s", gotKeys, wantKeys, string(raw))
		}
	})

	t.Run("invalid JSON in Extra returns error from WritePackageJSON", func(t *testing.T) {
		dir := t.TempDir()
		pkg := &project.PackageJSON{
			Name: "bad-extra",
			Extra: map[string]json.RawMessage{
				"broken": json.RawMessage(`{not valid json`),
			},
		}
		if err := project.WritePackageJSON(dir, pkg); err == nil {
			t.Fatalf("WritePackageJSON expected error for invalid Extra JSON, got nil")
		}
	})
}

func TestPackageJSONPeerDependenciesAndMeta(t *testing.T) {
	t.Run("round-trip preserves PeerDependencies, PeerDependenciesMeta, and Extra keys", func(t *testing.T) {
		dir := t.TempDir()
		raw := `{
  "name": "peer-lib",
  "version": "1.0.0",
  "type": "module",
  "dependencies": {
    "clsx": "^2.1.0"
  },
  "peerDependencies": {
    "react": ">=18 <20",
    "react-dom": ">=18 <20",
    "@types/react": ">=18"
  },
  "peerDependenciesMeta": {
    "@types/react": {
      "optional": true
    },
    "react": {
      "optional": false
    }
  },
  "exports": {
    ".": "./dist/index.js"
  },
  "sideEffects": false
}
`
		writeFile(t, filepath.Join(dir, project.PackageJSONFile), raw)

		got, err := project.ReadPackageJSON(dir)
		if err != nil {
			t.Fatalf("ReadPackageJSON failed: %v", err)
		}
		wantPeers := map[string]string{
			"react":        ">=18 <20",
			"react-dom":    ">=18 <20",
			"@types/react": ">=18",
		}
		wantPeerMeta := map[string]project.PeerDepMeta{
			"@types/react": {Optional: true},
			"react":        {Optional: false},
		}
		if !reflect.DeepEqual(got.PeerDependencies, wantPeers) {
			t.Fatalf("PeerDependencies = %#v, want %#v", got.PeerDependencies, wantPeers)
		}
		if !reflect.DeepEqual(got.PeerDependenciesMeta, wantPeerMeta) {
			t.Fatalf("PeerDependenciesMeta = %#v, want %#v", got.PeerDependenciesMeta, wantPeerMeta)
		}
		for _, known := range []string{"peerDependencies", "peerDependenciesMeta"} {
			if _, exists := got.Extra[known]; exists {
				t.Errorf("known key %q must not appear in Extra: %#v", known, got.Extra)
			}
		}
		for _, extraKey := range []string{"type", "exports", "sideEffects"} {
			if _, exists := got.Extra[extraKey]; !exists {
				t.Errorf("expected unknown key %q in Extra", extraKey)
			}
		}

		// Modify regular dependencies and write back; peer fields and Extra must be preserved.
		got.Dependencies["tailwind-merge"] = "^2.5.0"
		if err := project.WritePackageJSON(dir, got); err != nil {
			t.Fatalf("WritePackageJSON failed: %v", err)
		}

		rawAfter, err := os.ReadFile(filepath.Join(dir, project.PackageJSONFile))
		if err != nil {
			t.Fatalf("ReadFile after write: %v", err)
		}
		if strings.Contains(string(rawAfter), `\u003c`) || strings.Contains(string(rawAfter), `\u003e`) {
			t.Errorf("output must not HTML-escape peerDependencies ranges:\n%s", string(rawAfter))
		}
		if !strings.Contains(string(rawAfter), `"react": ">=18 <20"`) {
			t.Errorf("expected unescaped peer range in output:\n%s", string(rawAfter))
		}

		after, err := project.ReadPackageJSON(dir)
		if err != nil {
			t.Fatalf("ReadPackageJSON after write failed: %v", err)
		}
		if !reflect.DeepEqual(after.PeerDependencies, wantPeers) {
			t.Errorf("PeerDependencies after round-trip = %#v, want %#v", after.PeerDependencies, wantPeers)
		}
		if !reflect.DeepEqual(after.PeerDependenciesMeta, wantPeerMeta) {
			t.Errorf("PeerDependenciesMeta after round-trip = %#v, want %#v", after.PeerDependenciesMeta, wantPeerMeta)
		}
		if after.Dependencies["tailwind-merge"] != "^2.5.0" {
			t.Errorf("modified dependency missing after round-trip: %#v", after.Dependencies)
		}
		for _, extraKey := range []string{"type", "exports", "sideEffects"} {
			if _, exists := after.Extra[extraKey]; !exists {
				t.Errorf("unknown key %q lost from Extra after round-trip", extraKey)
			}
		}
		for _, known := range []string{"peerDependencies", "peerDependenciesMeta"} {
			if _, exists := after.Extra[known]; exists {
				t.Errorf("known key %q leaked into Extra after round-trip", known)
			}
		}
	})

	t.Run("omits empty peerDependencies and peerDependenciesMeta on write", func(t *testing.T) {
		dir := t.TempDir()
		pkg := &project.PackageJSON{
			Name:                 "no-peers",
			Version:              "1.0.0",
			PeerDependencies:     map[string]string{},
			PeerDependenciesMeta: map[string]project.PeerDepMeta{},
		}
		if err := project.WritePackageJSON(dir, pkg); err != nil {
			t.Fatalf("WritePackageJSON failed: %v", err)
		}
		data, err := os.ReadFile(filepath.Join(dir, project.PackageJSONFile))
		if err != nil {
			t.Fatalf("ReadFile: %v", err)
		}
		if strings.Contains(string(data), "peerDependencies") {
			t.Errorf("expected empty peerDependencies/peerDependenciesMeta to be omitted, got:\n%s", string(data))
		}
	})

	t.Run("rejects invalid peerDependencies and peerDependenciesMeta types", func(t *testing.T) {
		cases := []struct {
			name string
			json string
		}{
			{
				name: "peerDependencies as array",
				json: `{"name":"bad","peerDependencies":["react"]}`,
			},
			{
				name: "peerDependencies with non-string value",
				json: `{"name":"bad","peerDependencies":{"react":18}}`,
			},
			{
				name: "peerDependenciesMeta as array",
				json: `{"name":"bad","peerDependenciesMeta":["react"]}`,
			},
			{
				name: "peerDependenciesMeta with non-boolean optional",
				json: `{"name":"bad","peerDependenciesMeta":{"react":{"optional":"yes"}}}`,
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				dir := t.TempDir()
				writeFile(t, filepath.Join(dir, project.PackageJSONFile), tc.json)
				if _, err := project.ReadPackageJSON(dir); err == nil {
					t.Fatalf("ReadPackageJSON(%s) expected error, got nil", tc.name)
				}
			})
		}
	})
}

func parseTopLevelJSONKeys(t *testing.T, data []byte) []string {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(data))
	tok, err := dec.Token()
	if err != nil {
		t.Fatalf("read opening token: %v", err)
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		t.Fatalf("expected '{' opening token, got %v", tok)
	}

	var keys []string
	seen := make(map[string]int)
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			t.Fatalf("read key token: %v", err)
		}
		key, ok := keyTok.(string)
		if !ok {
			t.Fatalf("expected string key token, got %T (%v)", keyTok, keyTok)
		}
		seen[key]++
		if seen[key] > 1 {
			t.Errorf("duplicate top-level JSON key %q found in output:\n%s", key, string(data))
		}
		keys = append(keys, key)

		var skip json.RawMessage
		if err := dec.Decode(&skip); err != nil {
			t.Fatalf("decode value for key %q: %v", key, err)
		}
	}

	endTok, err := dec.Token()
	if err != nil {
		t.Fatalf("read closing token: %v", err)
	}
	if delim, ok := endTok.(json.Delim); !ok || delim != '}' {
		t.Fatalf("expected '}' closing token, got %v", endTok)
	}
	return keys
}
