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
	"github.com/tako-dayo8/n1/internal/lockfile"
	"github.com/tako-dayo8/n1/internal/pkgmgr"
	"github.com/tako-dayo8/n1/internal/project"
	"github.com/tako-dayo8/n1/internal/registry"
	"github.com/tako-dayo8/n1/internal/runner"
	"github.com/tako-dayo8/n1/internal/toolchain"
)

func executeCmd(opts cli.Options, args ...string) (string, string, error) {
	var stdout, stderr bytes.Buffer
	opts.Stdout = &stdout
	opts.Stderr = &stderr

	cmd := cli.NewRootCmd(opts)
	cmd.SetArgs(args)
	err := cmd.Execute()
	return stdout.String(), stderr.String(), err
}

func assertDirExists(t *testing.T, path string) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("expected directory %q to exist, got error: %v", path, err)
	}
	if !info.IsDir() {
		t.Fatalf("expected %q to be a directory, got mode %v", path, info.Mode())
	}
}

func assertN1HomeDirs(t *testing.T, n1Home string) {
	t.Helper()
	expectedDirs := []string{
		n1Home,
		filepath.Join(n1Home, "bin"),
		filepath.Join(n1Home, "toolchains"),
		filepath.Join(n1Home, "cache"),
		filepath.Join(n1Home, "cache", "metadata"),
		filepath.Join(n1Home, "cache", "store"),
		filepath.Join(n1Home, "cache", "x"),
		filepath.Join(n1Home, "tmp"),
	}
	for _, dir := range expectedDirs {
		assertDirExists(t, dir)
	}
}

func shimBinaryName(name string) string {
	if runtime.GOOS == "windows" {
		return name + ".exe"
	}
	return name
}

func assertShimsInstalled(t *testing.T, binDir, expectedTarget string) {
	t.Helper()

	for _, name := range []string{"node", "n1x"} {
		shimPath := filepath.Join(binDir, shimBinaryName(name))
		info, err := os.Lstat(shimPath)
		if err != nil {
			t.Fatalf("expected shim %q to exist, got error: %v", shimPath, err)
		}
		if runtime.GOOS != "windows" {
			if info.Mode()&os.ModeSymlink == 0 {
				t.Errorf("expected shim %q to be a symlink, got mode %v", shimPath, info.Mode())
			}
			if expectedTarget != "" {
				resolvedShim, err := filepath.EvalSymlinks(shimPath)
				if err != nil {
					t.Fatalf("EvalSymlinks(%q): %v", shimPath, err)
				}
				resolvedTarget, err := filepath.EvalSymlinks(expectedTarget)
				if err != nil {
					t.Fatalf("EvalSymlinks(%q): %v", expectedTarget, err)
				}
				shimStat, err := os.Stat(resolvedShim)
				if err != nil {
					t.Fatalf("stat resolved shim %q: %v", resolvedShim, err)
				}
				targetStat, err := os.Stat(resolvedTarget)
				if err != nil {
					t.Fatalf("stat resolved target %q: %v", resolvedTarget, err)
				}
				if !os.SameFile(shimStat, targetStat) {
					t.Errorf("shim %q resolves to %q, want %q", shimPath, resolvedShim, resolvedTarget)
				}
			}
		} else if !info.Mode().IsRegular() {
			t.Errorf("expected shim %q to be a regular file on Windows, got mode %v", shimPath, info.Mode())
		}
	}

	for _, forbidden := range []string{"npx", "npm"} {
		for _, candidate := range []string{
			filepath.Join(binDir, forbidden),
			filepath.Join(binDir, forbidden+".exe"),
		} {
			if _, err := os.Lstat(candidate); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("expected forbidden shim %q NOT to exist, lstat err: %v", candidate, err)
			}
		}
	}
}

func TestRootHelp(t *testing.T) {
	expectedSubcommands := []string{
		"setup",
		"upgrade",
		"list",
		"node",
		"init",
		"add",
		"install",
		"remove",
		"run",
		"x",
	}

	root := cli.NewRootCmd(cli.Options{})
	registered := make(map[string]bool)
	for _, sub := range root.Commands() {
		registered[sub.Name()] = true
	}
	for _, name := range expectedSubcommands {
		if !registered[name] {
			t.Errorf("expected subcommand %q to be registered on root command", name)
		}
	}
	if registered["use"] {
		t.Errorf("expected deprecated top-level subcommand \"use\" NOT to be registered on root command")
	}

	stdout, stderr, err := executeCmd(cli.Options{}, "--help")
	if err != nil {
		t.Fatalf("n1 --help failed: %v (stderr: %q)", err, stderr)
	}
	if stderr != "" {
		t.Errorf("expected empty stderr for --help, got %q", stderr)
	}

	for _, name := range expectedSubcommands {
		if !strings.Contains(stdout, name) {
			t.Errorf("expected --help output to list subcommand %q; output:\n%s", name, stdout)
		}
	}
	for _, line := range strings.Split(stdout, "\n") {
		fields := strings.Fields(line)
		if len(fields) > 0 && fields[0] == "use" {
			t.Errorf("expected --help output NOT to list top-level subcommand \"use\"; line: %q", line)
		}
	}
}

func TestRootVersion(t *testing.T) {
	t.Run("default version", func(t *testing.T) {
		stdout, stderr, err := executeCmd(cli.Options{}, "--version")
		if err != nil {
			t.Fatalf("n1 --version failed: %v (stderr: %q)", err, stderr)
		}
		if stderr != "" {
			t.Errorf("expected empty stderr, got %q", stderr)
		}
		if !strings.Contains(stdout, cli.Version) {
			t.Errorf("expected --version output %q to contain default cli.Version %q", stdout, cli.Version)
		}
	})

	t.Run("configured Options.Version", func(t *testing.T) {
		const customVersion = "1.2.3-test"
		stdout, stderr, err := executeCmd(cli.Options{Version: customVersion}, "--version")
		if err != nil {
			t.Fatalf("n1 --version failed: %v (stderr: %q)", err, stderr)
		}
		if stderr != "" {
			t.Errorf("expected empty stderr, got %q", stderr)
		}
		if !strings.Contains(stdout, customVersion) {
			t.Errorf("expected --version output %q to contain %q", stdout, customVersion)
		}
	})
}

func TestSetupCommand(t *testing.T) {
	currentExe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable(): %v", err)
	}

	t.Run("creates N1_HOME layout, installs node/n1x shims, and appends PATH to isolated bashrc", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("Unix shell profile (.bashrc) PATH modification test")
		}
		home := t.TempDir()
		n1Home := filepath.Join(t.TempDir(), "n1-home")
		t.Setenv("HOME", home)
		t.Setenv("SHELL", "/bin/bash")
		t.Setenv(config.EnvHome, n1Home)
		t.Setenv(config.EnvNodeMirror, "http://127.0.0.1:1")

		stdout, stderr, err := executeCmd(cli.Options{}, "setup")
		if err != nil {
			t.Fatalf("n1 setup failed: %v (stderr: %q)", err, stderr)
		}
		if stderr != "" {
			t.Errorf("expected empty stderr, got %q", stderr)
		}

		assertN1HomeDirs(t, n1Home)

		binDir := filepath.Join(n1Home, "bin")
		assertShimsInstalled(t, binDir, currentExe)

		wantShimLine := fmt.Sprintf("Installed shims in %s: node, n1x", binDir)
		if !strings.Contains(stdout, wantShimLine) {
			t.Errorf("expected setup output to contain %q; got:\n%s", wantShimLine, stdout)
		}

		bashrcPath := filepath.Join(home, ".bashrc")
		expectedExport := fmt.Sprintf(`export PATH="%s:$PATH"`, binDir)

		raw, err := os.ReadFile(bashrcPath)
		if err != nil {
			t.Fatalf("expected %s to be created: %v", bashrcPath, err)
		}
		if !strings.Contains(string(raw), expectedExport) {
			t.Errorf("expected %s to contain %q; got:\n%s", bashrcPath, expectedExport, string(raw))
		}

		if !strings.Contains(stdout, n1Home) {
			t.Errorf("expected setup output to contain N1_HOME %q; got:\n%s", n1Home, stdout)
		}
		if !strings.Contains(stdout, binDir) {
			t.Errorf("expected setup output to contain BinDir %q; got:\n%s", binDir, stdout)
		}
		if !strings.Contains(stdout, bashrcPath) {
			t.Errorf("expected setup output to contain profile path %q; got:\n%s", bashrcPath, stdout)
		}
		expectedReload := fmt.Sprintf("source %s", bashrcPath)
		if !strings.Contains(stdout, expectedReload) {
			t.Errorf("expected setup output to contain reload hint %q; got:\n%s", expectedReload, stdout)
		}
	})

	t.Run("idempotent on repeated runs without duplicating bashrc entry", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("Unix shell profile (.bashrc) PATH modification test")
		}
		home := t.TempDir()
		n1Home := filepath.Join(t.TempDir(), "n1-home-idempotent")
		t.Setenv("HOME", home)
		t.Setenv("SHELL", "/bin/bash")
		t.Setenv(config.EnvHome, n1Home)
		t.Setenv(config.EnvNodeMirror, "http://127.0.0.1:1")

		if _, stderr, err := executeCmd(cli.Options{}, "setup"); err != nil {
			t.Fatalf("first n1 setup failed: %v (stderr: %q)", err, stderr)
		}

		bashrcPath := filepath.Join(home, ".bashrc")
		firstContent, err := os.ReadFile(bashrcPath)
		if err != nil {
			t.Fatalf("read %s after first setup: %v", bashrcPath, err)
		}

		stdout2, stderr2, err := executeCmd(cli.Options{}, "setup")
		if err != nil {
			t.Fatalf("second n1 setup failed: %v (stderr: %q)", err, stderr2)
		}
		if stderr2 != "" {
			t.Errorf("expected empty stderr on second setup, got %q", stderr2)
		}

		assertN1HomeDirs(t, n1Home)
		binDir := filepath.Join(n1Home, "bin")
		assertShimsInstalled(t, binDir, currentExe)

		wantShimLine := fmt.Sprintf("Installed shims in %s: node, n1x", binDir)
		if !strings.Contains(stdout2, wantShimLine) {
			t.Errorf("expected second setup output to contain %q; got:\n%s", wantShimLine, stdout2)
		}

		secondContent, err := os.ReadFile(bashrcPath)
		if err != nil {
			t.Fatalf("read %s after second setup: %v", bashrcPath, err)
		}
		if !bytes.Equal(secondContent, firstContent) {
			t.Errorf("second n1 setup modified %s!\ngot:\n%s\nwant:\n%s", bashrcPath, string(secondContent), string(firstContent))
		}

		expectedExport := fmt.Sprintf(`export PATH="%s:$PATH"`, binDir)
		if count := strings.Count(string(secondContent), expectedExport); count != 1 {
			t.Errorf("expected %q to appear exactly once in %s, got %d:\n%s", expectedExport, bashrcPath, count, string(secondContent))
		}

		if !strings.Contains(strings.ToLower(stdout2), "already configured") {
			t.Errorf("expected second setup output to report PATH is already configured; got:\n%s", stdout2)
		}
		if !strings.Contains(stdout2, bashrcPath) {
			t.Errorf("expected second setup output to mention profile path %q; got:\n%s", bashrcPath, stdout2)
		}
		if !strings.Contains(stdout2, binDir) {
			t.Errorf("expected second setup output to mention bin dir %q; got:\n%s", binDir, stdout2)
		}
	})

	t.Run("--no-modify-path creates dirs, installs shims, and prints manual instructions without creating bashrc", func(t *testing.T) {
		home := t.TempDir()
		n1Home := filepath.Join(t.TempDir(), "n1-home-no-modify")
		t.Setenv("HOME", home)
		t.Setenv("SHELL", "/bin/bash")
		t.Setenv(config.EnvHome, n1Home)
		t.Setenv(config.EnvNodeMirror, "http://127.0.0.1:1")

		stdout, stderr, err := executeCmd(cli.Options{}, "setup", "--no-modify-path")
		if err != nil {
			t.Fatalf("n1 setup --no-modify-path failed: %v (stderr: %q)", err, stderr)
		}
		if stderr != "" {
			t.Errorf("expected empty stderr, got %q", stderr)
		}

		assertN1HomeDirs(t, n1Home)

		binDir := filepath.Join(n1Home, "bin")
		assertShimsInstalled(t, binDir, currentExe)

		wantShimLine := fmt.Sprintf("Installed shims in %s: node, n1x", binDir)
		if !strings.Contains(stdout, wantShimLine) {
			t.Errorf("expected stdout to contain %q; got:\n%s", wantShimLine, stdout)
		}

		expectedExport := fmt.Sprintf(`export PATH="%s:$PATH"`, binDir)
		if !strings.Contains(stdout, n1Home) {
			t.Errorf("expected stdout to contain N1_HOME %q; got:\n%s", n1Home, stdout)
		}
		if !strings.Contains(stdout, expectedExport) {
			t.Errorf("expected stdout to contain manual export instruction %q; got:\n%s", expectedExport, stdout)
		}
		if !strings.Contains(stdout, "fish_add_path") {
			t.Errorf("expected stdout to contain fish manual PATH instruction; got:\n%s", stdout)
		}
		if !strings.Contains(stdout, "PowerShell") {
			t.Errorf("expected stdout to contain PowerShell manual PATH instruction; got:\n%s", stdout)
		}

		bashrcPath := filepath.Join(home, ".bashrc")
		if _, statErr := os.Stat(bashrcPath); !errors.Is(statErr, os.ErrNotExist) {
			t.Errorf("expected %s not to be created with --no-modify-path, stat err: %v", bashrcPath, statErr)
		}
	})

	t.Run("--no-modify-path does not modify existing bashrc", func(t *testing.T) {
		home := t.TempDir()
		n1Home := filepath.Join(t.TempDir(), "n1-home-no-modify-existing")
		t.Setenv("HOME", home)
		t.Setenv("SHELL", "/bin/bash")
		t.Setenv(config.EnvHome, n1Home)
		t.Setenv(config.EnvNodeMirror, "http://127.0.0.1:1")

		bashrcPath := filepath.Join(home, ".bashrc")
		sentinel := []byte("# existing user bashrc\nexport FOO=bar\n")
		if err := os.WriteFile(bashrcPath, sentinel, 0o644); err != nil {
			t.Fatalf("write sentinel bashrc: %v", err)
		}

		_, stderr, err := executeCmd(cli.Options{}, "setup", "--no-modify-path")
		if err != nil {
			t.Fatalf("n1 setup --no-modify-path failed: %v (stderr: %q)", err, stderr)
		}
		if stderr != "" {
			t.Errorf("expected empty stderr, got %q", stderr)
		}

		assertShimsInstalled(t, filepath.Join(n1Home, "bin"), currentExe)

		after, err := os.ReadFile(bashrcPath)
		if err != nil {
			t.Fatalf("read bashrc after --no-modify-path: %v", err)
		}
		if !bytes.Equal(after, sentinel) {
			t.Errorf("existing %s was modified!\ngot:\n%s\nwant:\n%s", bashrcPath, string(after), string(sentinel))
		}
	})

	t.Run("respects Options.ExecutablePath pointing to a dummy regular executable file", func(t *testing.T) {
		home := t.TempDir()
		n1Home := filepath.Join(t.TempDir(), "n1-home-custom-exe")
		t.Setenv("HOME", home)
		t.Setenv("SHELL", "/bin/bash")
		t.Setenv(config.EnvHome, n1Home)
		t.Setenv(config.EnvNodeMirror, "http://127.0.0.1:1")

		dummyExe := filepath.Join(t.TempDir(), shimBinaryName("dummy-n1"))
		if err := os.WriteFile(dummyExe, []byte("#!/bin/sh\necho dummy\n"), 0o755); err != nil {
			t.Fatalf("write dummy executable: %v", err)
		}

		stdout, stderr, err := executeCmd(cli.Options{ExecutablePath: dummyExe}, "setup", "--no-modify-path")
		if err != nil {
			t.Fatalf("n1 setup with ExecutablePath failed: %v (stderr: %q)", err, stderr)
		}
		if stderr != "" {
			t.Errorf("expected empty stderr, got %q", stderr)
		}

		assertN1HomeDirs(t, n1Home)
		binDir := filepath.Join(n1Home, "bin")
		assertShimsInstalled(t, binDir, dummyExe)

		wantShimLine := fmt.Sprintf("Installed shims in %s: node, n1x", binDir)
		if !strings.Contains(stdout, wantShimLine) {
			t.Errorf("expected setup output to contain %q; got:\n%s", wantShimLine, stdout)
		}
	})

	t.Run("returns error when Options.ExecutablePath does not exist", func(t *testing.T) {
		home := t.TempDir()
		n1Home := filepath.Join(t.TempDir(), "n1-home-missing-exe")
		t.Setenv("HOME", home)
		t.Setenv("SHELL", "/bin/bash")
		t.Setenv(config.EnvHome, n1Home)
		t.Setenv(config.EnvNodeMirror, "http://127.0.0.1:1")

		missingExe := filepath.Join(t.TempDir(), "does-not-exist-n1")
		_, _, err := executeCmd(cli.Options{ExecutablePath: missingExe}, "setup")
		if err == nil {
			t.Fatal("expected n1 setup to fail when Options.ExecutablePath does not exist, got nil")
		}

		binDir := filepath.Join(n1Home, "bin")
		for _, name := range []string{"node", "n1x"} {
			shimPath := filepath.Join(binDir, shimBinaryName(name))
			if _, statErr := os.Lstat(shimPath); !errors.Is(statErr, os.ErrNotExist) {
				t.Errorf("expected shim %q not to be created on missing ExecutablePath, lstat err: %v", shimPath, statErr)
			}
		}
		bashrcPath := filepath.Join(home, ".bashrc")
		if _, statErr := os.Stat(bashrcPath); !errors.Is(statErr, os.ErrNotExist) {
			t.Errorf("expected %s not to be created when shim installation fails, stat err: %v", bashrcPath, statErr)
		}
	})

	t.Run("rejects unexpected positional args", func(t *testing.T) {
		home := t.TempDir()
		n1Home := filepath.Join(t.TempDir(), "n1-home-args")
		t.Setenv("HOME", home)
		t.Setenv("SHELL", "/bin/bash")
		t.Setenv(config.EnvHome, n1Home)
		t.Setenv(config.EnvNodeMirror, "http://127.0.0.1:1")

		_, _, err := executeCmd(cli.Options{}, "setup", "unexpected")
		if err == nil {
			t.Fatal("expected n1 setup with positional arg to return an error, got nil")
		}
		if _, statErr := os.Stat(n1Home); !errors.Is(statErr, os.ErrNotExist) {
			t.Errorf("expected N1_HOME %q not to be created on argument error, stat err: %v", n1Home, statErr)
		}
		bashrcPath := filepath.Join(home, ".bashrc")
		if _, statErr := os.Stat(bashrcPath); !errors.Is(statErr, os.ErrNotExist) {
			t.Errorf("expected %s not to be created on argument error, stat err: %v", bashrcPath, statErr)
		}
	})

	t.Run("returns error when N1_HOME path is blocked by regular file", func(t *testing.T) {
		home := t.TempDir()
		blocker := filepath.Join(t.TempDir(), "not-a-dir")
		if err := os.WriteFile(blocker, []byte("file"), 0o644); err != nil {
			t.Fatalf("write blocker file: %v", err)
		}
		t.Setenv("HOME", home)
		t.Setenv("SHELL", "/bin/bash")
		t.Setenv(config.EnvHome, blocker)
		t.Setenv(config.EnvNodeMirror, "http://127.0.0.1:1")

		_, _, err := executeCmd(cli.Options{}, "setup")
		if err == nil {
			t.Fatal("expected n1 setup to fail when N1_HOME is a regular file, got nil")
		}
		bashrcPath := filepath.Join(home, ".bashrc")
		if _, statErr := os.Stat(bashrcPath); !errors.Is(statErr, os.ErrNotExist) {
			t.Errorf("expected %s not to be created when EnsureDirs fails, stat err: %v", bashrcPath, statErr)
		}
	})
}

func TestInitCommand(t *testing.T) {
	noArgCases := []struct {
		name    string
		dirName string
		args    []string
	}{
		{name: "init without flags", dirName: "My-First-App", args: []string{"init"}},
		{name: "init with -y", dirName: "short_flag_app", args: []string{"init", "-y"}},
		{name: "init with --yes", dirName: "Long Flag App", args: []string{"init", "--yes"}},
	}

	for _, tc := range noArgCases {
		t.Run(tc.name, func(t *testing.T) {
			workDir := filepath.Join(t.TempDir(), tc.dirName)
			if err := os.MkdirAll(workDir, 0o755); err != nil {
				t.Fatalf("mkdir workDir: %v", err)
			}

			stdout, stderr, err := executeCmd(cli.Options{WorkDir: workDir}, tc.args...)
			if err != nil {
				t.Fatalf("n1 %v failed: %v (stderr: %q)", tc.args, err, stderr)
			}
			if stderr != "" {
				t.Errorf("expected empty stderr, got %q", stderr)
			}

			pkgPath := filepath.Join(workDir, project.PackageJSONFile)
			raw, err := os.ReadFile(pkgPath)
			if err != nil {
				t.Fatalf("expected %s to exist: %v", pkgPath, err)
			}
			if !json.Valid(raw) {
				t.Fatalf("generated package.json is not valid JSON:\n%s", string(raw))
			}

			pkg, err := project.ReadPackageJSON(workDir)
			if err != nil {
				t.Fatalf("ReadPackageJSON failed: %v", err)
			}
			expectedName := project.DefaultPackageName(workDir)
			if pkg.Name != expectedName {
				t.Errorf("pkg.Name = %q, want %q", pkg.Name, expectedName)
			}
			if pkg.Version == "" {
				t.Error("expected non-empty pkg.Version")
			}

			if !strings.Contains(stdout, pkgPath) {
				t.Errorf("expected stdout to contain created path %q; got:\n%s", pkgPath, stdout)
			}
			if !strings.Contains(stdout, pkg.Name) {
				t.Errorf("expected stdout to contain package name %q; got:\n%s", pkg.Name, stdout)
			}

			// Modify package.json with sentinel content and verify a second init fails without overwriting.
			sentinel := []byte("{\n  \"name\": \"existing-sentinel\",\n  \"version\": \"9.9.9\"\n}\n")
			if err := os.WriteFile(pkgPath, sentinel, 0o644); err != nil {
				t.Fatalf("write sentinel package.json: %v", err)
			}

			_, _, err = executeCmd(cli.Options{WorkDir: workDir}, tc.args...)
			if err == nil {
				t.Fatalf("expected second n1 %v to fail, got nil", tc.args)
			}
			if !errors.Is(err, project.ErrAlreadyExists) {
				t.Errorf("expected error wrapping project.ErrAlreadyExists, got: %v", err)
			}

			after, err := os.ReadFile(pkgPath)
			if err != nil {
				t.Fatalf("read package.json after failed second init: %v", err)
			}
			if !bytes.Equal(after, sentinel) {
				t.Errorf("existing package.json was modified!\ngot:\n%s\nwant:\n%s", string(after), string(sentinel))
			}
		})
	}

	namedCases := []struct {
		name string
		args []string
	}{
		{name: "init my-app", args: []string{"init", "my-app"}},
		{name: "init my-app -y", args: []string{"init", "my-app", "-y"}},
	}

	for _, tc := range namedCases {
		t.Run(tc.name, func(t *testing.T) {
			workDir := t.TempDir()
			stdout, stderr, err := executeCmd(cli.Options{WorkDir: workDir}, tc.args...)
			if err != nil {
				t.Fatalf("n1 %v failed: %v (stderr: %q)", tc.args, err, stderr)
			}
			if stderr != "" {
				t.Errorf("expected empty stderr, got %q", stderr)
			}

			targetDir := filepath.Join(workDir, "my-app")
			assertDirExists(t, targetDir)

			pkgPath := filepath.Join(targetDir, project.PackageJSONFile)
			raw, err := os.ReadFile(pkgPath)
			if err != nil {
				t.Fatalf("expected %s to exist: %v", pkgPath, err)
			}
			if !json.Valid(raw) {
				t.Fatalf("generated package.json is not valid JSON:\n%s", string(raw))
			}

			pkg, err := project.ReadPackageJSON(targetDir)
			if err != nil {
				t.Fatalf("ReadPackageJSON failed: %v", err)
			}
			if pkg.Name != "my-app" {
				t.Errorf("pkg.Name = %q, want %q", pkg.Name, "my-app")
			}
			if pkg.Version == "" {
				t.Error("expected non-empty pkg.Version")
			}

			if !strings.Contains(stdout, pkgPath) {
				t.Errorf("expected stdout to contain created path %q; got:\n%s", pkgPath, stdout)
			}
			if !strings.Contains(stdout, "my-app") {
				t.Errorf("expected stdout to contain package name %q; got:\n%s", "my-app", stdout)
			}
			if _, statErr := os.Stat(filepath.Join(workDir, project.PackageJSONFile)); !errors.Is(statErr, os.ErrNotExist) {
				t.Errorf("expected no package.json in parent workDir %q, stat err: %v", workDir, statErr)
			}
		})
	}

	t.Run("init nested/sub-app creates nested directory and package.json", func(t *testing.T) {
		workDir := t.TempDir()
		relArg := filepath.Join("nested", "sub-app")

		stdout, stderr, err := executeCmd(cli.Options{WorkDir: workDir}, "init", relArg)
		if err != nil {
			t.Fatalf("n1 init %s failed: %v (stderr: %q)", relArg, err, stderr)
		}
		if stderr != "" {
			t.Errorf("expected empty stderr, got %q", stderr)
		}

		targetDir := filepath.Join(workDir, "nested", "sub-app")
		assertDirExists(t, targetDir)

		pkgPath := filepath.Join(targetDir, project.PackageJSONFile)
		raw, err := os.ReadFile(pkgPath)
		if err != nil {
			t.Fatalf("expected %s to exist: %v", pkgPath, err)
		}
		if !json.Valid(raw) {
			t.Fatalf("generated package.json is not valid JSON:\n%s", string(raw))
		}

		pkg, err := project.ReadPackageJSON(targetDir)
		if err != nil {
			t.Fatalf("ReadPackageJSON failed: %v", err)
		}
		if pkg.Name != "sub-app" {
			t.Errorf("pkg.Name = %q, want %q", pkg.Name, "sub-app")
		}
		if !strings.Contains(stdout, pkgPath) {
			t.Errorf("expected stdout to contain created path %q; got:\n%s", pkgPath, stdout)
		}
		if !strings.Contains(stdout, "sub-app") {
			t.Errorf("expected stdout to contain package name %q; got:\n%s", "sub-app", stdout)
		}
	})

	t.Run("second n1 init my-app returns ErrAlreadyExists and preserves file byte-for-byte", func(t *testing.T) {
		workDir := t.TempDir()
		if _, stderr, err := executeCmd(cli.Options{WorkDir: workDir}, "init", "my-app"); err != nil {
			t.Fatalf("first n1 init my-app failed: %v (stderr: %q)", err, stderr)
		}

		pkgPath := filepath.Join(workDir, "my-app", project.PackageJSONFile)
		sentinel := []byte("{\n  \"name\": \"my-app\",\n  \"version\": \"2.3.4\",\n  \"private\": false\n}\n")
		if err := os.WriteFile(pkgPath, sentinel, 0o644); err != nil {
			t.Fatalf("write sentinel package.json: %v", err)
		}

		_, _, err := executeCmd(cli.Options{WorkDir: workDir}, "init", "my-app")
		if err == nil {
			t.Fatal("expected second n1 init my-app to fail, got nil")
		}
		if !errors.Is(err, project.ErrAlreadyExists) {
			t.Errorf("expected error wrapping project.ErrAlreadyExists, got: %v", err)
		}

		after, err := os.ReadFile(pkgPath)
		if err != nil {
			t.Fatalf("read package.json after failed second init: %v", err)
		}
		if !bytes.Equal(after, sentinel) {
			t.Errorf("existing package.json was modified!\ngot:\n%s\nwant:\n%s", string(after), string(sentinel))
		}
	})

	t.Run("rejects blank or whitespace project name", func(t *testing.T) {
		workDir := t.TempDir()
		_, _, err := executeCmd(cli.Options{WorkDir: workDir}, "init", "   ")
		if err == nil {
			t.Fatal("expected n1 init with whitespace arg to fail, got nil")
		}
		if _, statErr := os.Stat(filepath.Join(workDir, project.PackageJSONFile)); !errors.Is(statErr, os.ErrNotExist) {
			t.Errorf("expected package.json not to be created on blank arg error, stat err: %v", statErr)
		}
	})

	t.Run("rejects two or more positional args", func(t *testing.T) {
		workDir := t.TempDir()
		_, _, err := executeCmd(cli.Options{WorkDir: workDir}, "init", "a", "b")
		if err == nil {
			t.Fatal("expected n1 init with 2 positional args to fail, got nil")
		}
		for _, unexpected := range []string{
			filepath.Join(workDir, project.PackageJSONFile),
			filepath.Join(workDir, "a"),
			filepath.Join(workDir, "b"),
		} {
			if _, statErr := os.Stat(unexpected); !errors.Is(statErr, os.ErrNotExist) {
				t.Errorf("expected %q not to be created on argument error, stat err: %v", unexpected, statErr)
			}
		}
	})

	t.Run("returns error when target path is an existing regular file without overwriting it", func(t *testing.T) {
		workDir := t.TempDir()
		filePath := filepath.Join(workDir, "existing-file")
		sentinel := []byte("do not overwrite this regular file\n")
		if err := os.WriteFile(filePath, sentinel, 0o644); err != nil {
			t.Fatalf("write regular file: %v", err)
		}

		_, _, err := executeCmd(cli.Options{WorkDir: workDir}, "init", "existing-file")
		if err == nil {
			t.Fatal("expected n1 init targeting existing regular file to fail, got nil")
		}

		info, statErr := os.Stat(filePath)
		if statErr != nil {
			t.Fatalf("stat existing file after failed init: %v", statErr)
		}
		if info.IsDir() {
			t.Fatalf("expected %q to remain a regular file, became a directory", filePath)
		}
		after, err := os.ReadFile(filePath)
		if err != nil {
			t.Fatalf("read existing file after failed init: %v", err)
		}
		if !bytes.Equal(after, sentinel) {
			t.Errorf("existing file was modified!\ngot:\n%s\nwant:\n%s", string(after), string(sentinel))
		}
	})

	t.Run("defaults to current working directory when Options.WorkDir is empty", func(t *testing.T) {
		workDir := filepath.Join(t.TempDir(), "cwd-project")
		if err := os.MkdirAll(workDir, 0o755); err != nil {
			t.Fatalf("mkdir cwd-project: %v", err)
		}
		t.Chdir(workDir)

		stdout, stderr, err := executeCmd(cli.Options{}, "init", "-y")
		if err != nil {
			t.Fatalf("n1 init -y in cwd failed: %v (stderr: %q)", err, stderr)
		}
		if !strings.Contains(stdout, "cwd-project") {
			t.Errorf("expected stdout to mention cwd-project; got:\n%s", stdout)
		}
		pkg, err := project.ReadPackageJSON(workDir)
		if err != nil {
			t.Fatalf("ReadPackageJSON in cwd failed: %v", err)
		}
		if pkg.Name != "cwd-project" {
			t.Errorf("pkg.Name = %q, want %q", pkg.Name, "cwd-project")
		}
	})
}

type cliMockRelease struct {
	Version string `json:"version"`
	Date    string `json:"date"`
	LTS     any    `json:"lts"`
}

type cliMockMirror struct {
	server    *httptest.Server
	totalHits atomic.Int64
}

func newCLIMockMirror(t *testing.T) *cliMockMirror {
	t.Helper()

	platform := toolchain.CurrentPlatform()
	releases := []cliMockRelease{
		{Version: "v23.1.0", Date: "2024-11-01", LTS: false},
		{Version: "v22.11.0", Date: "2024-10-29", LTS: "Jod"},
		{Version: "v22.10.0", Date: "2024-10-16", LTS: false},
		{Version: "v20.18.0", Date: "2024-10-03", LTS: "Iron"},
		{Version: "v18.20.4", Date: "2024-07-08", LTS: "Hydrogen"},
		{Version: "v16.20.2", Date: "2023-08-08", LTS: "Gallium"},
	}

	archives := make(map[string][]byte, len(releases))
	shasums := make(map[string]string, len(releases))
	for _, rel := range releases {
		ver := strings.TrimPrefix(rel.Version, "v")
		archiveBytes := buildCLIArchive(t, platform, ver)
		archiveName, err := platform.ArchiveFilename(ver)
		if err != nil {
			t.Fatalf("ArchiveFilename(%q): %v", ver, err)
		}
		sum := sha256.Sum256(archiveBytes)
		archives[ver] = archiveBytes
		shasums[ver] = fmt.Sprintf("%s  %s\n", hex.EncodeToString(sum[:]), archiveName)
	}

	indexJSON, err := json.Marshal(releases)
	if err != nil {
		t.Fatalf("marshal mock index.json: %v", err)
	}

	mirror := &cliMockMirror{}
	mirror.server = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mirror.totalHits.Add(1)

		if r.URL.Path == "/index.json" {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("ETag", `"cli-v1"`)
			_, _ = w.Write(indexJSON)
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

		if file == "SHASUMS256.txt" {
			text, ok := shasums[ver]
			if !ok {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte(text))
			return
		}

		archiveName, err := platform.ArchiveFilename(ver)
		if err != nil || file != archiveName {
			http.NotFound(w, r)
			return
		}
		data, ok := archives[ver]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = w.Write(data)
	}))
	mirror.server.Start()
	t.Cleanup(mirror.server.Close)
	return mirror
}

func buildCLIArchive(t *testing.T, platform toolchain.Platform, version string) []byte {
	t.Helper()

	fakeNodeBody := []byte(fmt.Sprintf("#!/bin/sh\necho v%s\n", version))
	if platform.GOOS == "windows" {
		fakeNodeBody = []byte(fmt.Sprintf("@echo v%s\r\n", version))
	}
	return buildCLIArchiveWithNodeBody(t, platform, version, fakeNodeBody)
}

func buildCLIArchiveWithNodeBody(t *testing.T, platform toolchain.Platform, version string, fakeNodeBody []byte) []byte {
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
			t.Fatalf("create zip entry: %v", err)
		}
		if _, err := fw.Write(fakeNodeBody); err != nil {
			t.Fatalf("write zip entry: %v", err)
		}
		if err := zw.Close(); err != nil {
			t.Fatalf("close zip writer: %v", err)
		}

	default:
		t.Fatalf("unsupported archive extension %q", ext)
	}

	return buf.Bytes()
}

func unreachableMirrorURL(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	url := srv.URL
	srv.Close()
	return url
}

func isolateToolchainEnv(t *testing.T, n1Home, mirrorURL string) {
	t.Helper()
	t.Setenv(config.EnvHome, n1Home)
	t.Setenv(config.EnvNodeMirror, mirrorURL)
	t.Setenv(config.EnvRegistry, "http://127.0.0.1:1")
	t.Setenv("HOME", t.TempDir())
	t.Setenv("SHELL", "/bin/bash")
}

func isolateFullCLIEnv(t *testing.T, n1Home, mirrorURL, registryURL string) {
	t.Helper()
	t.Setenv(config.EnvHome, n1Home)
	t.Setenv(config.EnvNodeMirror, mirrorURL)
	t.Setenv(config.EnvRegistry, registryURL)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("SHELL", "/bin/bash")
}

func expectedInstalledNodeBin(t *testing.T, n1Home, version string) string {
	t.Helper()
	platform := toolchain.CurrentPlatform()
	distName, err := platform.DistDirName(version)
	if err != nil {
		t.Fatalf("DistDirName(%q): %v", version, err)
	}
	return filepath.Join(n1Home, "toolchains", distName, platform.NodeBinaryRelPath())
}

func seedInstalledNode(t *testing.T, n1Home, version string) string {
	t.Helper()
	nodeBin := expectedInstalledNodeBin(t, n1Home, version)
	if err := os.MkdirAll(filepath.Dir(nodeBin), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(nodeBin), err)
	}
	if err := os.WriteFile(nodeBin, []byte("#!/bin/sh\necho v"+version+"\n"), 0o755); err != nil {
		t.Fatalf("write fake node %s: %v", nodeBin, err)
	}
	return nodeBin
}

func assertDownloadProgressStderr(t *testing.T, stderr, version string) {
	t.Helper()
	if strings.Contains(stderr, "\r") {
		t.Errorf("expected non-TTY stderr without carriage return, got %q", stderr)
	}
	if strings.Contains(stderr, "\033") {
		t.Errorf("expected non-TTY stderr without ANSI escapes, got %q", stderr)
	}
	for _, want := range []string{
		"Downloading Node.js v" + version,
		"Downloaded Node.js v" + version,
		"Verifying SHA-256...",
		"Extracting Node.js v" + version + "...",
	} {
		if !strings.Contains(stderr, want) {
			t.Errorf("expected stderr to contain %q, got:\n%s", want, stderr)
		}
	}
}

func TestUseCommand(t *testing.T) {
	localCases := []struct {
		name        string
		spec        string
		wantVersion string
	}{
		{name: "major partial version 22", spec: "22", wantVersion: "22.11.0"},
		{name: "exact version 22.11.0", spec: "22.11.0", wantVersion: "22.11.0"},
		{name: "lts alias", spec: "lts", wantVersion: "22.11.0"},
	}

	for _, tc := range localCases {
		t.Run(tc.name, func(t *testing.T) {
			mirror := newCLIMockMirror(t)
			n1Home := filepath.Join(t.TempDir(), "n1-home")
			workDir := t.TempDir()
			isolateToolchainEnv(t, n1Home, mirror.server.URL)

			stdout, stderr, err := executeCmd(cli.Options{WorkDir: workDir}, "node", "use", tc.spec)
			if err != nil {
				t.Fatalf("n1 node use %s failed: %v (stderr: %q)", tc.spec, err, stderr)
			}
			assertDownloadProgressStderr(t, stderr, tc.wantVersion)
			if strings.Contains(stdout, "Downloading") {
				t.Errorf("expected stdout to stay clean of download progress, got %q", stdout)
			}

			nodeVersionPath := filepath.Join(workDir, ".node-version")
			raw, err := os.ReadFile(nodeVersionPath)
			if err != nil {
				t.Fatalf("read %s: %v", nodeVersionPath, err)
			}
			if string(raw) != tc.wantVersion+"\n" {
				t.Errorf(".node-version = %q, want %q", string(raw), tc.wantVersion+"\n")
			}

			nodeBin := expectedInstalledNodeBin(t, n1Home, tc.wantVersion)
			if _, err := os.Stat(nodeBin); err != nil {
				t.Errorf("expected installed node binary %s to exist: %v", nodeBin, err)
			}

			if !strings.Contains(stdout, "v"+tc.wantVersion) {
				t.Errorf("expected stdout to mention v%s; got:\n%s", tc.wantVersion, stdout)
			}
			if !strings.Contains(stdout, nodeVersionPath) {
				t.Errorf("expected stdout to mention %s; got:\n%s", nodeVersionPath, stdout)
			}

			// Cached second run must emit empty stderr while stdout stays clean.
			stdout2, stderr2, err := executeCmd(cli.Options{WorkDir: workDir}, "node", "use", tc.spec)
			if err != nil {
				t.Fatalf("second cached n1 node use %s failed: %v (stderr: %q)", tc.spec, err, stderr2)
			}
			if stderr2 != "" {
				t.Errorf("expected empty stderr on cached n1 node use %s, got %q", tc.spec, stderr2)
			}
			if !strings.Contains(stdout2, "v"+tc.wantVersion) {
				t.Errorf("expected cached stdout to mention v%s; got:\n%s", tc.wantVersion, stdout2)
			}
		})
	}

	t.Run("global mode with -g and --global writes default-version without creating .node-version", func(t *testing.T) {
		for _, flag := range []string{"-g", "--global"} {
			t.Run(flag, func(t *testing.T) {
				mirror := newCLIMockMirror(t)
				n1Home := filepath.Join(t.TempDir(), "n1-home")
				workDir := t.TempDir()
				isolateToolchainEnv(t, n1Home, mirror.server.URL)

				stdout, stderr, err := executeCmd(cli.Options{WorkDir: workDir}, "node", "use", flag, "20")
				if err != nil {
					t.Fatalf("n1 node use %s 20 failed: %v (stderr: %q)", flag, err, stderr)
				}
				assertDownloadProgressStderr(t, stderr, "20.18.0")
				if strings.Contains(stdout, "Downloading") {
					t.Errorf("expected stdout to stay clean of download progress, got %q", stdout)
				}

				defaultFile := filepath.Join(n1Home, "default-version")
				raw, err := os.ReadFile(defaultFile)
				if err != nil {
					t.Fatalf("read %s: %v", defaultFile, err)
				}
				if string(raw) != "20.18.0\n" {
					t.Errorf("default-version = %q, want %q", string(raw), "20.18.0\n")
				}

				nodeBin := expectedInstalledNodeBin(t, n1Home, "20.18.0")
				if _, err := os.Stat(nodeBin); err != nil {
					t.Errorf("expected installed node binary %s to exist: %v", nodeBin, err)
				}

				if _, statErr := os.Stat(filepath.Join(workDir, ".node-version")); !errors.Is(statErr, os.ErrNotExist) {
					t.Errorf("expected no .node-version in workDir for global mode, stat err: %v", statErr)
				}
				if !strings.Contains(stdout, "v20.18.0") || !strings.Contains(stdout, defaultFile) {
					t.Errorf("expected stdout to mention v20.18.0 and %s; got:\n%s", defaultFile, stdout)
				}

				// Cached second run must stay silent on stderr.
				_, stderr2, err := executeCmd(cli.Options{WorkDir: workDir}, "node", "use", flag, "20")
				if err != nil {
					t.Fatalf("cached n1 node use %s 20 failed: %v (stderr: %q)", flag, err, stderr2)
				}
				if stderr2 != "" {
					t.Errorf("expected empty stderr on cached n1 node use %s 20, got %q", flag, stderr2)
				}
			})
		}
	})

	t.Run("removed top-level n1 use fails with unknown command error", func(t *testing.T) {
		mirror := newCLIMockMirror(t)
		n1Home := filepath.Join(t.TempDir(), "n1-home")
		workDir := t.TempDir()
		isolateToolchainEnv(t, n1Home, mirror.server.URL)

		_, _, err := executeCmd(cli.Options{WorkDir: workDir}, "use", "22")
		if err == nil {
			t.Fatal("expected top-level n1 use 22 to fail, got nil")
		}
		if !strings.Contains(err.Error(), `unknown command "use"`) {
			t.Errorf("error = %q, want substring %q", err.Error(), `unknown command "use"`)
		}
		if _, statErr := os.Stat(filepath.Join(workDir, ".node-version")); !errors.Is(statErr, os.ErrNotExist) {
			t.Errorf("expected .node-version not to be created by removed n1 use, stat err: %v", statErr)
		}

		_, _, errG := executeCmd(cli.Options{WorkDir: workDir}, "use", "-g", "22")
		if errG == nil {
			t.Fatal("expected top-level n1 use -g 22 to fail, got nil")
		}
		if !strings.Contains(errG.Error(), `unknown command "use"`) {
			t.Errorf("error = %q, want substring %q", errG.Error(), `unknown command "use"`)
		}
		if _, statErr := os.Stat(filepath.Join(n1Home, "default-version")); !errors.Is(statErr, os.ErrNotExist) {
			t.Errorf("expected default-version not to be created by removed n1 use -g, stat err: %v", statErr)
		}

		helpOut, helpErr, errHelp := executeCmd(cli.Options{WorkDir: workDir}, "--help")
		if errHelp != nil {
			t.Fatalf("n1 --help failed: %v (stderr: %q)", errHelp, helpErr)
		}
		for _, line := range strings.Split(helpOut, "\n") {
			fields := strings.Fields(line)
			if len(fields) > 0 && fields[0] == "use" {
				t.Errorf("expected n1 --help NOT to list top-level command \"use\"; line: %q", line)
			}
		}
	})

	t.Run("error cases: blank arg, wrong arg count, unknown version", func(t *testing.T) {
		mirror := newCLIMockMirror(t)
		n1Home := filepath.Join(t.TempDir(), "n1-home")
		workDir := t.TempDir()
		isolateToolchainEnv(t, n1Home, mirror.server.URL)

		errCases := []struct {
			name            string
			args            []string
			wantErrContains string
		}{
			{name: "no args", args: []string{"node", "use"}, wantErrContains: "missing Node.js version"},
			{name: "removed top-level use no args", args: []string{"use"}, wantErrContains: `unknown command "use"`},
			{name: "too many args", args: []string{"node", "use", "20", "22"}, wantErrContains: "expected a single Node.js version"},
			{name: "removed top-level use too many args", args: []string{"use", "20", "22"}, wantErrContains: `unknown command "use"`},
			{name: "empty arg", args: []string{"node", "use", ""}, wantErrContains: "version cannot be empty"},
			{name: "whitespace arg", args: []string{"node", "use", "   "}, wantErrContains: "version cannot be empty"},
			{name: "unknown exact version", args: []string{"node", "use", "99.99.99"}},
			{name: "unknown major version", args: []string{"node", "use", "99"}},
		}

		for _, tc := range errCases {
			t.Run(tc.name, func(t *testing.T) {
				_, _, err := executeCmd(cli.Options{WorkDir: workDir}, tc.args...)
				if err == nil {
					t.Fatalf("expected error for n1 %v, got nil", tc.args)
				}
				if strings.Contains(err.Error(), "accepts 1 arg(s)") {
					t.Errorf("expected user-friendly error instead of raw Cobra message, got %q", err.Error())
				}
				if tc.wantErrContains != "" && !strings.Contains(err.Error(), tc.wantErrContains) {
					t.Errorf("error = %q, want substring %q", err.Error(), tc.wantErrContains)
				}
				if _, statErr := os.Stat(filepath.Join(workDir, ".node-version")); !errors.Is(statErr, os.ErrNotExist) {
					t.Errorf("expected .node-version not to be created on error for %v, stat err: %v", tc.args, statErr)
				}
			})
		}
	})
}

func TestNodeListCommand(t *testing.T) {
	t.Run("empty state online shows Plan B Installed (none) and Available (latest per major)", func(t *testing.T) {
		mirror := newCLIMockMirror(t)
		n1Home := filepath.Join(t.TempDir(), "n1-home")
		workDir := t.TempDir()
		isolateToolchainEnv(t, n1Home, mirror.server.URL)

		stdout, stderr, err := executeCmd(cli.Options{WorkDir: workDir}, "node", "list")
		if err != nil {
			t.Fatalf("n1 node list failed: %v (stderr: %q)", err, stderr)
		}
		if stderr != "" {
			t.Errorf("expected empty stderr, got %q", stderr)
		}

		want := "Installed:\n  (none)\n\nAvailable (latest per major):\n  v23.1.0\n  v22.11.0   (LTS: Jod)\n  v20.18.0   (LTS: Iron)\n  v18.20.4   (LTS: Hydrogen)\n"
		if stdout != want {
			t.Errorf("n1 node list output =\n%q\nwant:\n%q", stdout, want)
		}
	})

	t.Run("empty state offline shows Installed (none) and offline note", func(t *testing.T) {
		n1Home := filepath.Join(t.TempDir(), "n1-home")
		workDir := t.TempDir()
		isolateToolchainEnv(t, n1Home, unreachableMirrorURL(t))

		stdout, stderr, err := executeCmd(cli.Options{WorkDir: workDir}, "node", "list")
		if err != nil {
			t.Fatalf("n1 node list failed: %v (stderr: %q)", err, stderr)
		}
		if stderr != "" {
			t.Errorf("expected empty stderr, got %q", stderr)
		}

		want := "Installed:\n  (none)\n\nAvailable:\n  (offline: unable to fetch remote versions)\n"
		if stdout != want {
			t.Errorf("offline empty n1 node list output =\n%q\nwant:\n%q", stdout, want)
		}
	})

	t.Run("lists installed newest-first with active and LTS annotations, Available latest per major, and ls alias", func(t *testing.T) {
		mirror := newCLIMockMirror(t)
		n1Home := filepath.Join(t.TempDir(), "n1-home")
		workDir := t.TempDir()
		isolateToolchainEnv(t, n1Home, mirror.server.URL)

		seedInstalledNode(t, n1Home, "20.18.0")
		seedInstalledNode(t, n1Home, "22.11.0")

		if err := os.WriteFile(filepath.Join(workDir, ".node-version"), []byte("22.11.0\n"), 0o644); err != nil {
			t.Fatalf("write .node-version: %v", err)
		}

		stdoutList, stderrList, err := executeCmd(cli.Options{WorkDir: workDir}, "node", "list")
		if err != nil {
			t.Fatalf("n1 node list failed: %v (stderr: %q)", err, stderrList)
		}
		if stderrList != "" {
			t.Errorf("expected empty stderr, got %q", stderrList)
		}

		want := "Installed:\n* v22.11.0   (active: .node-version, LTS: Jod)\n  v20.18.0   (LTS: Iron)\n\nAvailable (latest per major):\n  v23.1.0\n  v18.20.4   (LTS: Hydrogen)\n"
		if stdoutList != want {
			t.Errorf("n1 node list output =\n%q\nwant:\n%q", stdoutList, want)
		}

		stdoutLS, stderrLS, err := executeCmd(cli.Options{WorkDir: workDir}, "node", "ls")
		if err != nil {
			t.Fatalf("n1 node ls failed: %v (stderr: %q)", err, stderrLS)
		}
		if stderrLS != "" {
			t.Errorf("expected empty stderr for ls, got %q", stderrLS)
		}
		if stdoutLS != stdoutList {
			t.Errorf("n1 node ls output =\n%q\ndiffers from n1 node list:\n%q", stdoutLS, stdoutList)
		}
	})

	t.Run("Available (latest per major) shows (none) when all majors >= 18 are installed", func(t *testing.T) {
		mirror := newCLIMockMirror(t)
		n1Home := filepath.Join(t.TempDir(), "n1-home")
		workDir := t.TempDir()
		isolateToolchainEnv(t, n1Home, mirror.server.URL)

		for _, ver := range []string{"23.1.0", "22.11.0", "20.18.0", "18.20.4"} {
			seedInstalledNode(t, n1Home, ver)
		}

		stdout, stderr, err := executeCmd(cli.Options{WorkDir: workDir}, "node", "list")
		if err != nil {
			t.Fatalf("n1 node list failed: %v (stderr: %q)", err, stderr)
		}
		if stderr != "" {
			t.Errorf("expected empty stderr, got %q", stderr)
		}
		if !strings.Contains(stdout, "Available (latest per major):\n  (none)\n") {
			t.Errorf("expected Available (latest per major): (none); got:\n%s", stdout)
		}
	})

	t.Run("--installed makes zero HTTP requests and omits Available section", func(t *testing.T) {
		mirror := newCLIMockMirror(t)
		n1Home := filepath.Join(t.TempDir(), "n1-home")
		workDir := t.TempDir()
		isolateToolchainEnv(t, n1Home, mirror.server.URL)

		seedInstalledNode(t, n1Home, "18.20.4")
		seedInstalledNode(t, n1Home, "22.11.0")
		seedInstalledNode(t, n1Home, "20.18.0")
		if err := os.WriteFile(filepath.Join(workDir, ".node-version"), []byte("20.18.0\n"), 0o644); err != nil {
			t.Fatalf("write .node-version: %v", err)
		}

		stdout, stderr, err := executeCmd(cli.Options{WorkDir: workDir}, "node", "list", "--installed")
		if err != nil {
			t.Fatalf("n1 node list --installed failed: %v (stderr: %q)", err, stderr)
		}
		if stderr != "" {
			t.Errorf("expected empty stderr, got %q", stderr)
		}
		if mirror.totalHits.Load() != 0 {
			t.Errorf("expected 0 HTTP hits for --installed, got %d", mirror.totalHits.Load())
		}

		want := "Installed:\n  v22.11.0\n* v20.18.0   (active: .node-version)\n  v18.20.4\n"
		if stdout != want {
			t.Errorf("n1 node list --installed output =\n%q\nwant:\n%q", stdout, want)
		}
		if strings.Contains(stdout, "Available") {
			t.Errorf("expected no Available section with --installed; got:\n%s", stdout)
		}
	})

	t.Run("--lts filters both Installed and Available to LTS releases only", func(t *testing.T) {
		mirror := newCLIMockMirror(t)
		n1Home := filepath.Join(t.TempDir(), "n1-home")
		workDir := t.TempDir()
		isolateToolchainEnv(t, n1Home, mirror.server.URL)

		seedInstalledNode(t, n1Home, "23.1.0")  // non-LTS -> filtered out
		seedInstalledNode(t, n1Home, "22.11.0") // LTS Jod -> kept
		if err := os.WriteFile(filepath.Join(workDir, ".node-version"), []byte("22.11.0\n"), 0o644); err != nil {
			t.Fatalf("write .node-version: %v", err)
		}

		stdout, stderr, err := executeCmd(cli.Options{WorkDir: workDir}, "node", "list", "--lts")
		if err != nil {
			t.Fatalf("n1 node list --lts failed: %v (stderr: %q)", err, stderr)
		}
		if stderr != "" {
			t.Errorf("expected empty stderr, got %q", stderr)
		}

		want := "Installed:\n* v22.11.0   (active: .node-version, LTS: Jod)\n\nAvailable (latest per major):\n  v20.18.0   (LTS: Iron)\n  v18.20.4   (LTS: Hydrogen)\n"
		if stdout != want {
			t.Errorf("n1 node list --lts output =\n%q\nwant:\n%q", stdout, want)
		}
	})

	t.Run("--all shows Available (all) including historical patches and < 18 without duplicating installed", func(t *testing.T) {
		mirror := newCLIMockMirror(t)
		n1Home := filepath.Join(t.TempDir(), "n1-home")
		workDir := t.TempDir()
		isolateToolchainEnv(t, n1Home, mirror.server.URL)

		seedInstalledNode(t, n1Home, "22.11.0")
		if err := os.WriteFile(filepath.Join(workDir, ".node-version"), []byte("22.11.0\n"), 0o644); err != nil {
			t.Fatalf("write .node-version: %v", err)
		}

		stdout, stderr, err := executeCmd(cli.Options{WorkDir: workDir}, "node", "list", "--all")
		if err != nil {
			t.Fatalf("n1 node list --all failed: %v (stderr: %q)", err, stderr)
		}
		if stderr != "" {
			t.Errorf("expected empty stderr, got %q", stderr)
		}

		want := "Installed:\n* v22.11.0   (active: .node-version, LTS: Jod)\n\nAvailable (all):\n  v23.1.0\n  v22.10.0\n  v20.18.0   (LTS: Iron)\n  v18.20.4   (LTS: Hydrogen)\n  v16.20.2   (LTS: Gallium)\n"
		if stdout != want {
			t.Errorf("n1 node list --all output =\n%q\nwant:\n%q", stdout, want)
		}

		// Also verify --all --lts filters to all LTS patches including < 18.
		stdoutLTSAll, stderrLTSAll, err := executeCmd(cli.Options{WorkDir: workDir}, "node", "list", "--all", "--lts")
		if err != nil {
			t.Fatalf("n1 node list --all --lts failed: %v (stderr: %q)", err, stderrLTSAll)
		}
		wantLTSAll := "Installed:\n* v22.11.0   (active: .node-version, LTS: Jod)\n\nAvailable (all):\n  v20.18.0   (LTS: Iron)\n  v18.20.4   (LTS: Hydrogen)\n  v16.20.2   (LTS: Gallium)\n"
		if stdoutLTSAll != wantLTSAll {
			t.Errorf("n1 node list --all --lts output =\n%q\nwant:\n%q", stdoutLTSAll, wantLTSAll)
		}
	})

	t.Run("shows uninstalled active version hint when pinned version is missing", func(t *testing.T) {
		n1Home := filepath.Join(t.TempDir(), "n1-home")
		workDir := t.TempDir()
		isolateToolchainEnv(t, n1Home, unreachableMirrorURL(t))

		seedInstalledNode(t, n1Home, "20.18.0")
		if err := os.WriteFile(filepath.Join(workDir, ".node-version"), []byte("22.11.0\n"), 0o644); err != nil {
			t.Fatalf("write .node-version: %v", err)
		}

		stdout, stderr, err := executeCmd(cli.Options{WorkDir: workDir}, "node", "list")
		if err != nil {
			t.Fatalf("n1 node list failed: %v (stderr: %q)", err, stderr)
		}
		if stderr != "" {
			t.Errorf("expected empty stderr, got %q", stderr)
		}
		if !strings.Contains(stdout, "Installed:\n  v20.18.0\n") {
			t.Errorf("expected installed version v20.18.0 in output; got:\n%s", stdout)
		}
		if !strings.Contains(stdout, "v22.11.0") || !strings.Contains(stdout, ".node-version") || !strings.Contains(stdout, "not installed") {
			t.Errorf("expected uninstalled active version hint for v22.11.0 (.node-version); got:\n%s", stdout)
		}
		if !strings.Contains(stdout, "n1 node use 22.11.0") {
			t.Errorf("expected hint to suggest `n1 node use 22.11.0`; got:\n%s", stdout)
		}
		if !strings.Contains(stdout, "n1 node install 22.11.0") {
			t.Errorf("expected hint to suggest `n1 node install 22.11.0`; got:\n%s", stdout)
		}
		if !strings.Contains(stdout, "Available:\n  (offline: unable to fetch remote versions)\n") {
			t.Errorf("expected offline note in Available section; got:\n%s", stdout)
		}
	})

	t.Run("offline resilience: unreachable mirror still lists installed versions cleanly with offline note", func(t *testing.T) {
		n1Home := filepath.Join(t.TempDir(), "n1-home")
		workDir := t.TempDir()
		isolateToolchainEnv(t, n1Home, unreachableMirrorURL(t))

		seedInstalledNode(t, n1Home, "20.18.0")
		seedInstalledNode(t, n1Home, "22.11.0")
		if err := os.WriteFile(filepath.Join(workDir, ".node-version"), []byte("20.18.0\n"), 0o644); err != nil {
			t.Fatalf("write .node-version: %v", err)
		}

		stdout, stderr, err := executeCmd(cli.Options{WorkDir: workDir}, "node", "list")
		if err != nil {
			t.Fatalf("offline n1 node list failed: %v (stderr: %q)", err, stderr)
		}
		if stderr != "" {
			t.Errorf("expected empty stderr, got %q", stderr)
		}
		want := "Installed:\n  v22.11.0\n* v20.18.0   (active: .node-version)\n\nAvailable:\n  (offline: unable to fetch remote versions)\n"
		if stdout != want {
			t.Errorf("offline n1 node list output =\n%q\nwant:\n%q", stdout, want)
		}
	})

	t.Run("rejects unexpected positional arguments", func(t *testing.T) {
		n1Home := filepath.Join(t.TempDir(), "n1-home")
		workDir := t.TempDir()
		isolateToolchainEnv(t, n1Home, unreachableMirrorURL(t))

		if _, _, err := executeCmd(cli.Options{WorkDir: workDir}, "node", "list", "unexpected"); err == nil {
			t.Fatal("expected error for n1 node list with positional argument, got nil")
		}
	})
}

func TestNodeInstallCommand(t *testing.T) {
	cases := []struct {
		name        string
		args        []string
		wantVersion string
	}{
		{name: "node install major 22", args: []string{"node", "install", "22"}, wantVersion: "22.11.0"},
		{name: "node i exact 20.18.0", args: []string{"node", "i", "20.18.0"}, wantVersion: "20.18.0"},
		{name: "node install lts", args: []string{"node", "install", "lts"}, wantVersion: "22.11.0"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mirror := newCLIMockMirror(t)
			n1Home := filepath.Join(t.TempDir(), "n1-home")
			workDir := t.TempDir()
			isolateToolchainEnv(t, n1Home, mirror.server.URL)

			stdout, stderr, err := executeCmd(cli.Options{WorkDir: workDir}, tc.args...)
			if err != nil {
				t.Fatalf("n1 %v failed: %v (stderr: %q)", tc.args, err, stderr)
			}
			assertDownloadProgressStderr(t, stderr, tc.wantVersion)
			if strings.Contains(stdout, "Downloading") {
				t.Errorf("expected stdout to stay clean of download progress, got %q", stdout)
			}

			nodeBin := expectedInstalledNodeBin(t, n1Home, tc.wantVersion)
			if _, err := os.Stat(nodeBin); err != nil {
				t.Fatalf("expected installed node binary %s to exist: %v", nodeBin, err)
			}

			// Must NOT create .node-version or default-version.
			if _, statErr := os.Stat(filepath.Join(workDir, ".node-version")); !errors.Is(statErr, os.ErrNotExist) {
				t.Errorf("expected .node-version not to be created by n1 %v, stat err: %v", tc.args, statErr)
			}
			if _, statErr := os.Stat(filepath.Join(n1Home, "default-version")); !errors.Is(statErr, os.ErrNotExist) {
				t.Errorf("expected default-version not to be created by n1 %v, stat err: %v", tc.args, statErr)
			}

			if !strings.Contains(stdout, "v"+tc.wantVersion) {
				t.Errorf("expected stdout to mention v%s; got:\n%s", tc.wantVersion, stdout)
			}
			if !strings.Contains(stdout, filepath.Join(n1Home, "toolchains")) {
				t.Errorf("expected stdout to mention toolchains dir; got:\n%s", stdout)
			}

			// Cached second run must emit empty stderr while stdout stays clean.
			stdout2, stderr2, err := executeCmd(cli.Options{WorkDir: workDir}, tc.args...)
			if err != nil {
				t.Fatalf("second cached n1 %v failed: %v (stderr: %q)", tc.args, err, stderr2)
			}
			if stderr2 != "" {
				t.Errorf("expected empty stderr on cached n1 %v, got %q", tc.args, stderr2)
			}
			if !strings.Contains(stdout2, "v"+tc.wantVersion) {
				t.Errorf("expected cached stdout to mention v%s; got:\n%s", tc.wantVersion, stdout2)
			}
		})
	}

	t.Run("multi-version install downloads all without switching", func(t *testing.T) {
		mirror := newCLIMockMirror(t)
		n1Home := filepath.Join(t.TempDir(), "n1-home")
		workDir := t.TempDir()
		isolateToolchainEnv(t, n1Home, mirror.server.URL)

		stdout, stderr, err := executeCmd(cli.Options{WorkDir: workDir}, "node", "install", "22", "20")
		if err != nil {
			t.Fatalf("n1 node install 22 20 failed: %v (stderr: %q)", err, stderr)
		}
		assertDownloadProgressStderr(t, stderr, "22.11.0")
		assertDownloadProgressStderr(t, stderr, "20.18.0")
		if strings.Contains(stdout, "Downloading") {
			t.Errorf("expected stdout to stay clean of download progress, got %q", stdout)
		}

		for _, ver := range []string{"22.11.0", "20.18.0"} {
			nodeBin := expectedInstalledNodeBin(t, n1Home, ver)
			if _, err := os.Stat(nodeBin); err != nil {
				t.Fatalf("expected installed node binary %s to exist: %v", nodeBin, err)
			}
			wantPrefix := "Installed Node.js v" + ver + " at "
			if !strings.Contains(stdout, wantPrefix) {
				t.Errorf("expected stdout to contain %q; got:\n%s", wantPrefix, stdout)
			}
		}
		idx22 := strings.Index(stdout, "Installed Node.js v22.11.0")
		idx20 := strings.Index(stdout, "Installed Node.js v20.18.0")
		if idx22 < 0 || idx20 < 0 || idx22 > idx20 {
			t.Errorf("expected v22.11.0 output before v20.18.0; got:\n%s", stdout)
		}

		if _, statErr := os.Stat(filepath.Join(workDir, ".node-version")); !errors.Is(statErr, os.ErrNotExist) {
			t.Errorf("expected .node-version not to be created by multi-version node install, stat err: %v", statErr)
		}
		if _, statErr := os.Stat(filepath.Join(n1Home, "default-version")); !errors.Is(statErr, os.ErrNotExist) {
			t.Errorf("expected default-version not to be created by multi-version node install, stat err: %v", statErr)
		}

		// Cached second run emits empty stderr and prints both versions cleanly.
		stdout2, stderr2, err := executeCmd(cli.Options{WorkDir: workDir}, "node", "install", "22", "20")
		if err != nil {
			t.Fatalf("cached n1 node install 22 20 failed: %v (stderr: %q)", err, stderr2)
		}
		if stderr2 != "" {
			t.Errorf("expected empty stderr on cached multi-version install, got %q", stderr2)
		}
		if !strings.Contains(stdout2, "Installed Node.js v22.11.0") || !strings.Contains(stdout2, "Installed Node.js v20.18.0") {
			t.Errorf("expected cached stdout to contain both versions; got:\n%s", stdout2)
		}
	})

	t.Run("deduplicates aliases and duplicate specs resolving to the same version", func(t *testing.T) {
		mirror := newCLIMockMirror(t)
		n1Home := filepath.Join(t.TempDir(), "n1-home")
		workDir := t.TempDir()
		isolateToolchainEnv(t, n1Home, mirror.server.URL)

		stdout, stderr, err := executeCmd(cli.Options{WorkDir: workDir}, "node", "install", "22", "lts", " 22 ")
		if err != nil {
			t.Fatalf("n1 node install 22 lts failed: %v (stderr: %q)", err, stderr)
		}
		assertDownloadProgressStderr(t, stderr, "22.11.0")
		if count := strings.Count(stderr, "Downloading Node.js v22.11.0"); count != 1 {
			t.Errorf("expected v22.11.0 to be downloaded once, got %d in stderr:\n%s", count, stderr)
		}
		if count := strings.Count(stdout, "Installed Node.js v22.11.0"); count != 1 {
			t.Errorf("expected Installed Node.js v22.11.0 once in stdout, got %d:\n%s", count, stdout)
		}
		nodeBin := expectedInstalledNodeBin(t, n1Home, "22.11.0")
		if _, err := os.Stat(nodeBin); err != nil {
			t.Fatalf("expected installed node binary %s to exist: %v", nodeBin, err)
		}
	})

	t.Run("blank arg in multi-arg list fails upfront with 0 HTTP requests", func(t *testing.T) {
		mirror := newCLIMockMirror(t)
		n1Home := filepath.Join(t.TempDir(), "n1-home")
		workDir := t.TempDir()
		isolateToolchainEnv(t, n1Home, mirror.server.URL)

		stdout, stderr, err := executeCmd(cli.Options{WorkDir: workDir}, "node", "install", "22", "   ")
		if err == nil {
			t.Fatal("expected error for n1 node install 22 \"   \", got nil")
		}
		if hits := mirror.totalHits.Load(); hits != 0 {
			t.Errorf("expected 0 HTTP requests on upfront validation failure, got %d", hits)
		}
		if stdout != "" {
			t.Errorf("expected empty stdout on upfront validation failure, got %q", stdout)
		}
		if stderr != "" {
			t.Errorf("expected empty stderr on upfront validation failure, got %q", stderr)
		}
		if _, statErr := os.Stat(expectedInstalledNodeBin(t, n1Home, "22.11.0")); !errors.Is(statErr, os.ErrNotExist) {
			t.Errorf("expected v22.11.0 not to be installed when later arg is blank, stat err: %v", statErr)
		}
	})

	t.Run("unknown version in multi-arg list returns error naming the failing spec", func(t *testing.T) {
		mirror := newCLIMockMirror(t)
		n1Home := filepath.Join(t.TempDir(), "n1-home")
		workDir := t.TempDir()
		isolateToolchainEnv(t, n1Home, mirror.server.URL)

		_, _, err := executeCmd(cli.Options{WorkDir: workDir}, "node", "install", "22", "99")
		if err == nil {
			t.Fatal("expected error for n1 node install 22 99, got nil")
		}
		if !strings.Contains(err.Error(), "99") {
			t.Errorf("expected error to name failing spec \"99\", got: %v", err)
		}
		if !errors.Is(err, toolchain.ErrVersionNotFound) {
			t.Errorf("expected error wrapping toolchain.ErrVersionNotFound, got: %v", err)
		}
		if _, statErr := os.Stat(filepath.Join(workDir, ".node-version")); !errors.Is(statErr, os.ErrNotExist) {
			t.Errorf("expected .node-version not to exist on error, stat err: %v", statErr)
		}
		if _, statErr := os.Stat(filepath.Join(n1Home, "default-version")); !errors.Is(statErr, os.ErrNotExist) {
			t.Errorf("expected default-version not to exist on error, stat err: %v", statErr)
		}
	})

	t.Run("error cases: missing arg, blank arg, unknown version", func(t *testing.T) {
		mirror := newCLIMockMirror(t)
		n1Home := filepath.Join(t.TempDir(), "n1-home")
		workDir := t.TempDir()
		isolateToolchainEnv(t, n1Home, mirror.server.URL)

		errCases := []struct {
			name            string
			args            []string
			wantErrContains string
		}{
			{name: "missing arg", args: []string{"node", "install"}, wantErrContains: "missing Node.js version"},
			{name: "missing arg via alias i", args: []string{"node", "i"}, wantErrContains: "missing Node.js version"},
			{name: "empty arg", args: []string{"node", "install", ""}, wantErrContains: "version cannot be empty"},
			{name: "whitespace arg", args: []string{"node", "install", "   "}, wantErrContains: "version cannot be empty"},
			{name: "unknown exact version", args: []string{"node", "install", "99.99.99"}},
			{name: "unknown major version", args: []string{"node", "install", "99"}},
		}

		for _, tc := range errCases {
			t.Run(tc.name, func(t *testing.T) {
				_, _, err := executeCmd(cli.Options{WorkDir: workDir}, tc.args...)
				if err == nil {
					t.Fatalf("expected error for n1 %v, got nil", tc.args)
				}
				if strings.Contains(err.Error(), "requires at least 1 arg(s)") {
					t.Errorf("expected user-friendly error instead of raw Cobra message, got %q", err.Error())
				}
				if tc.wantErrContains != "" && !strings.Contains(err.Error(), tc.wantErrContains) {
					t.Errorf("error = %q, want substring %q", err.Error(), tc.wantErrContains)
				}
				if _, statErr := os.Stat(filepath.Join(workDir, ".node-version")); !errors.Is(statErr, os.ErrNotExist) {
					t.Errorf("expected .node-version not to exist on error for %v, stat err: %v", tc.args, statErr)
				}
				if _, statErr := os.Stat(filepath.Join(n1Home, "default-version")); !errors.Is(statErr, os.ErrNotExist) {
					t.Errorf("expected default-version not to exist on error for %v, stat err: %v", tc.args, statErr)
				}
			})
		}
	})

	t.Run("n1 node --help lists install, use, and list subcommands", func(t *testing.T) {
		stdout, stderr, err := executeCmd(cli.Options{}, "node", "--help")
		if err != nil {
			t.Fatalf("n1 node --help failed: %v (stderr: %q)", err, stderr)
		}
		for _, sub := range []string{"install", "use", "list"} {
			if !strings.Contains(stdout, sub) {
				t.Errorf("expected n1 node --help to list %s; got:\n%s", sub, stdout)
			}
		}
	})
}

func buildN1Binary(t *testing.T) string {
	t.Helper()
	binName := "n1"
	if runtime.GOOS == "windows" {
		binName += ".exe"
	}
	binPath := filepath.Join(t.TempDir(), binName)

	buildCmd := exec.Command("go", "build", "-buildvcs=false", "-o", binPath, "../../cmd/n1")
	out, err := buildCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("failed to build cmd/n1: %v\noutput:\n%s", err, string(out))
	}
	return binPath
}

func isolatedEnvWithRegistry(n1Home, home, shell, nodeMirror, registryURL string) []string {
	n1Prefix := config.EnvHome + "="
	mirrorPrefix := config.EnvNodeMirror + "="
	registryPrefix := config.EnvRegistry + "="
	base := os.Environ()
	env := make([]string, 0, len(base)+5)
	for _, kv := range base {
		if strings.HasPrefix(kv, n1Prefix) ||
			strings.HasPrefix(kv, mirrorPrefix) ||
			strings.HasPrefix(kv, registryPrefix) ||
			strings.HasPrefix(kv, "HOME=") ||
			strings.HasPrefix(kv, "SHELL=") {
			continue
		}
		env = append(env, kv)
	}
	env = append(env,
		n1Prefix+n1Home,
		"HOME="+home,
		"SHELL="+shell,
	)
	if nodeMirror != "" {
		env = append(env, mirrorPrefix+nodeMirror)
	}
	if registryURL != "" {
		env = append(env, registryPrefix+registryURL)
	}
	return env
}

func runBinary(t *testing.T, binPath, workDir, n1Home, home, shell string, args ...string) (string, string, int) {
	t.Helper()
	return runBinaryWithMirror(t, binPath, workDir, n1Home, home, shell, "http://127.0.0.1:1", args...)
}

func runBinaryWithMirror(t *testing.T, binPath, workDir, n1Home, home, shell, nodeMirror string, args ...string) (string, string, int) {
	t.Helper()
	return runBinaryWithEndpoints(t, binPath, workDir, n1Home, home, shell, nodeMirror, "http://127.0.0.1:1", args...)
}

func runBinaryWithRegistry(t *testing.T, binPath, workDir, n1Home, home, shell, registryURL string, args ...string) (string, string, int) {
	t.Helper()
	return runBinaryWithEndpoints(t, binPath, workDir, n1Home, home, shell, "http://127.0.0.1:1", registryURL, args...)
}

func runBinaryWithEndpoints(t *testing.T, binPath, workDir, n1Home, home, shell, nodeMirror, registryURL string, args ...string) (string, string, int) {
	t.Helper()
	cmd := exec.Command(binPath, args...)
	if workDir != "" {
		cmd.Dir = workDir
	}
	cmd.Env = isolatedEnvWithRegistry(n1Home, home, shell, nodeMirror, registryURL)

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

func TestBinaryE2E(t *testing.T) {
	binPath := buildN1Binary(t)
	n1Home := filepath.Join(t.TempDir(), "e2e-n1-home")
	isoHome := t.TempDir()
	const bashShell = "/bin/bash"

	t.Run("n1 --help exits 0", func(t *testing.T) {
		stdout, stderr, code := runBinary(t, binPath, "", n1Home, isoHome, bashShell, "--help")
		if code != 0 {
			t.Fatalf("exit code = %d, want 0 (stderr: %q)", code, stderr)
		}
		for _, sub := range []string{"setup", "upgrade", "list", "node", "init", "add", "install", "remove", "run", "x"} {
			if !strings.Contains(stdout, sub) {
				t.Errorf("expected --help output to contain %q; got:\n%s", sub, stdout)
			}
		}
		for _, line := range strings.Split(stdout, "\n") {
			fields := strings.Fields(line)
			if len(fields) > 0 && fields[0] == "use" {
				t.Errorf("expected --help output NOT to list removed top-level command \"use\"; line: %q", line)
			}
		}
	})

	t.Run("n1 --version exits 0", func(t *testing.T) {
		stdout, stderr, code := runBinary(t, binPath, "", n1Home, isoHome, bashShell, "--version")
		if code != 0 {
			t.Fatalf("exit code = %d, want 0 (stderr: %q)", code, stderr)
		}
		if !strings.Contains(stdout, cli.Version) {
			t.Errorf("expected --version output %q to contain %q", stdout, cli.Version)
		}
	})

	t.Run("n1 setup creates dirs, writes PATH to isolated bashrc, and is idempotent", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("Unix shell profile (.bashrc) PATH modification test")
		}
		setupHome := t.TempDir()
		setupN1Home := filepath.Join(t.TempDir(), "e2e-setup-n1-home")

		stdout, stderr, code := runBinary(t, binPath, "", setupN1Home, setupHome, bashShell, "setup")
		if code != 0 {
			t.Fatalf("first n1 setup exit code = %d, want 0 (stderr: %q)", code, stderr)
		}
		if stderr != "" {
			t.Errorf("expected empty stderr, got %q", stderr)
		}

		assertN1HomeDirs(t, setupN1Home)

		binDir := filepath.Join(setupN1Home, "bin")
		assertShimsInstalled(t, binDir, binPath)

		wantShimLine := fmt.Sprintf("Installed shims in %s: node, n1x", binDir)
		if !strings.Contains(stdout, wantShimLine) {
			t.Errorf("expected setup stdout to contain %q; got:\n%s", wantShimLine, stdout)
		}

		bashrcPath := filepath.Join(setupHome, ".bashrc")
		expectedExport := fmt.Sprintf(`export PATH="%s:$PATH"`, binDir)

		firstBashrc, err := os.ReadFile(bashrcPath)
		if err != nil {
			t.Fatalf("expected %s to exist after n1 setup: %v", bashrcPath, err)
		}
		if !strings.Contains(string(firstBashrc), expectedExport) {
			t.Errorf("expected %s to contain %q; got:\n%s", bashrcPath, expectedExport, string(firstBashrc))
		}
		if !strings.Contains(stdout, setupN1Home) {
			t.Errorf("expected setup stdout to contain N1_HOME %q; got:\n%s", setupN1Home, stdout)
		}
		if !strings.Contains(stdout, binDir) {
			t.Errorf("expected setup stdout to contain bin dir %q; got:\n%s", binDir, stdout)
		}
		if !strings.Contains(stdout, bashrcPath) {
			t.Errorf("expected setup stdout to contain profile path %q; got:\n%s", bashrcPath, stdout)
		}
		if !strings.Contains(stdout, fmt.Sprintf("source %s", bashrcPath)) {
			t.Errorf("expected setup stdout to contain reload hint; got:\n%s", stdout)
		}

		// Second n1 setup must exit 0 without duplicating the PATH entry.
		stdout2, stderr2, code2 := runBinary(t, binPath, "", setupN1Home, setupHome, bashShell, "setup")
		if code2 != 0 {
			t.Fatalf("second n1 setup exit code = %d, want 0 (stderr: %q)", code2, stderr2)
		}
		if stderr2 != "" {
			t.Errorf("expected empty stderr on second setup, got %q", stderr2)
		}
		if !strings.Contains(strings.ToLower(stdout2), "already configured") {
			t.Errorf("expected second setup stdout to report already configured; got:\n%s", stdout2)
		}
		if !strings.Contains(stdout2, wantShimLine) {
			t.Errorf("expected second setup stdout to contain %q; got:\n%s", wantShimLine, stdout2)
		}
		assertShimsInstalled(t, binDir, binPath)

		secondBashrc, err := os.ReadFile(bashrcPath)
		if err != nil {
			t.Fatalf("read %s after second n1 setup: %v", bashrcPath, err)
		}
		if !bytes.Equal(secondBashrc, firstBashrc) {
			t.Errorf("second n1 setup modified %s!\ngot:\n%s\nwant:\n%s", bashrcPath, string(secondBashrc), string(firstBashrc))
		}
		if count := strings.Count(string(secondBashrc), expectedExport); count != 1 {
			t.Errorf("expected %q to appear once in %s, got %d", expectedExport, bashrcPath, count)
		}
	})

	t.Run("n1 setup --no-modify-path exits 0 without touching fresh bashrc", func(t *testing.T) {
		freshHome := t.TempDir()
		freshN1Home := filepath.Join(t.TempDir(), "e2e-no-modify-n1-home")

		stdout, stderr, code := runBinary(t, binPath, "", freshN1Home, freshHome, bashShell, "setup", "--no-modify-path")
		if code != 0 {
			t.Fatalf("n1 setup --no-modify-path exit code = %d, want 0 (stderr: %q)", code, stderr)
		}
		if stderr != "" {
			t.Errorf("expected empty stderr, got %q", stderr)
		}

		assertN1HomeDirs(t, freshN1Home)

		binDir := filepath.Join(freshN1Home, "bin")
		assertShimsInstalled(t, binDir, binPath)

		wantShimLine := fmt.Sprintf("Installed shims in %s: node, n1x", binDir)
		if !strings.Contains(stdout, wantShimLine) {
			t.Errorf("expected stdout to contain %q; got:\n%s", wantShimLine, stdout)
		}

		expectedExport := fmt.Sprintf(`export PATH="%s:$PATH"`, binDir)
		if !strings.Contains(stdout, expectedExport) {
			t.Errorf("expected stdout to contain manual export instruction %q; got:\n%s", expectedExport, stdout)
		}

		bashrcPath := filepath.Join(freshHome, ".bashrc")
		if _, statErr := os.Stat(bashrcPath); !errors.Is(statErr, os.ErrNotExist) {
			t.Errorf("expected %s not to exist after --no-modify-path, stat err: %v", bashrcPath, statErr)
		}
	})

	t.Run("n1 init -y creates package.json and second n1 init fails without overwriting", func(t *testing.T) {
		projDir := filepath.Join(t.TempDir(), "e2e-project")
		if err := os.MkdirAll(projDir, 0o755); err != nil {
			t.Fatalf("mkdir projDir: %v", err)
		}

		stdout, stderr, code := runBinary(t, binPath, projDir, n1Home, isoHome, bashShell, "init", "-y")
		if code != 0 {
			t.Fatalf("first n1 init -y exit code = %d, want 0 (stderr: %q)", code, stderr)
		}
		if !strings.Contains(stdout, "e2e-project") {
			t.Errorf("expected stdout to mention e2e-project; got:\n%s", stdout)
		}

		pkgPath := filepath.Join(projDir, project.PackageJSONFile)
		firstContent, err := os.ReadFile(pkgPath)
		if err != nil {
			t.Fatalf("expected %s to exist: %v", pkgPath, err)
		}
		if !json.Valid(firstContent) {
			t.Fatalf("created package.json is not valid JSON:\n%s", string(firstContent))
		}

		// Second init must fail with non-zero exit code and preserve the file.
		_, stderr2, code2 := runBinary(t, binPath, projDir, n1Home, isoHome, bashShell, "init")
		if code2 == 0 {
			t.Fatal("expected second n1 init to exit non-zero, got 0")
		}
		if strings.TrimSpace(stderr2) == "" {
			t.Error("expected non-empty error message on stderr for duplicate init")
		}

		secondContent, err := os.ReadFile(pkgPath)
		if err != nil {
			t.Fatalf("read package.json after duplicate init: %v", err)
		}
		if !bytes.Equal(secondContent, firstContent) {
			t.Errorf("duplicate n1 init modified existing package.json!\ngot:\n%s\nwant:\n%s", string(secondContent), string(firstContent))
		}
	})

	t.Run("n1 init my-cli-app creates project dir and package.json, and second run fails without overwriting", func(t *testing.T) {
		parentDir := t.TempDir()

		stdout, stderr, code := runBinary(t, binPath, parentDir, n1Home, isoHome, bashShell, "init", "my-cli-app")
		if code != 0 {
			t.Fatalf("first n1 init my-cli-app exit code = %d, want 0 (stderr: %q)", code, stderr)
		}
		if stderr != "" {
			t.Errorf("expected empty stderr, got %q", stderr)
		}

		targetDir := filepath.Join(parentDir, "my-cli-app")
		assertDirExists(t, targetDir)

		pkgPath := filepath.Join(targetDir, project.PackageJSONFile)
		firstContent, err := os.ReadFile(pkgPath)
		if err != nil {
			t.Fatalf("expected %s to exist: %v", pkgPath, err)
		}
		if !json.Valid(firstContent) {
			t.Fatalf("created package.json is not valid JSON:\n%s", string(firstContent))
		}

		pkg, err := project.ReadPackageJSON(targetDir)
		if err != nil {
			t.Fatalf("ReadPackageJSON failed: %v", err)
		}
		if pkg.Name != "my-cli-app" {
			t.Errorf("pkg.Name = %q, want %q", pkg.Name, "my-cli-app")
		}
		if !strings.Contains(stdout, pkgPath) {
			t.Errorf("expected stdout to contain %q; got:\n%s", pkgPath, stdout)
		}
		if !strings.Contains(stdout, "my-cli-app") {
			t.Errorf("expected stdout to mention my-cli-app; got:\n%s", stdout)
		}

		// Second init with the same project name must fail non-zero without overwriting.
		_, stderr2, code2 := runBinary(t, binPath, parentDir, n1Home, isoHome, bashShell, "init", "my-cli-app")
		if code2 == 0 {
			t.Fatal("expected second n1 init my-cli-app to exit non-zero, got 0")
		}
		if strings.TrimSpace(stderr2) == "" {
			t.Error("expected non-empty error message on stderr for duplicate init")
		}

		secondContent, err := os.ReadFile(pkgPath)
		if err != nil {
			t.Fatalf("read package.json after duplicate init: %v", err)
		}
		if !bytes.Equal(secondContent, firstContent) {
			t.Errorf("duplicate n1 init my-cli-app modified existing package.json!\ngot:\n%s\nwant:\n%s", string(secondContent), string(firstContent))
		}
	})

	t.Run("n1 node install, n1 node use, n1 node list flags, and n1 node use -g work end-to-end against local mock mirror", func(t *testing.T) {
		mirror := newCLIMockMirror(t)
		tcN1Home := filepath.Join(t.TempDir(), "e2e-tc-n1-home")
		tcHome := t.TempDir()
		projDir := t.TempDir()
		otherDir := t.TempDir()

		// 1. n1 node install 20 -> downloads & installs 20.18.0 WITHOUT creating .node-version or default-version.
		niOut, niErr, niCode := runBinaryWithMirror(t, binPath, projDir, tcN1Home, tcHome, bashShell, mirror.server.URL, "node", "install", "20")
		if niCode != 0 {
			t.Fatalf("n1 node install 20 exit code = %d, want 0 (stderr: %q)", niCode, niErr)
		}
		assertDownloadProgressStderr(t, niErr, "20.18.0")
		if !strings.Contains(niOut, "v20.18.0") {
			t.Errorf("expected n1 node install 20 stdout to mention v20.18.0; got:\n%s", niOut)
		}
		if strings.Contains(niOut, "Downloading") {
			t.Errorf("expected n1 node install 20 stdout to stay clean of progress; got:\n%s", niOut)
		}
		nodeBin20 := expectedInstalledNodeBin(t, tcN1Home, "20.18.0")
		if _, err := os.Stat(nodeBin20); err != nil {
			t.Fatalf("expected installed node binary %s to exist: %v", nodeBin20, err)
		}
		nodeVersionPath := filepath.Join(projDir, ".node-version")
		if _, statErr := os.Stat(nodeVersionPath); !errors.Is(statErr, os.ErrNotExist) {
			t.Errorf("expected n1 node install 20 not to create .node-version, stat err: %v", statErr)
		}
		defaultVerPath := filepath.Join(tcN1Home, "default-version")
		if _, statErr := os.Stat(defaultVerPath); !errors.Is(statErr, os.ErrNotExist) {
			t.Errorf("expected n1 node install 20 not to create default-version, stat err: %v", statErr)
		}

		// 2. n1 node use 22 -> installs 22.11.0 and writes .node-version.
		stdout, stderr, code := runBinaryWithMirror(t, binPath, projDir, tcN1Home, tcHome, bashShell, mirror.server.URL, "node", "use", "22")
		if code != 0 {
			t.Fatalf("n1 node use 22 exit code = %d, want 0 (stderr: %q)", code, stderr)
		}
		assertDownloadProgressStderr(t, stderr, "22.11.0")
		if !strings.Contains(stdout, "v22.11.0") {
			t.Errorf("expected n1 node use 22 stdout to mention v22.11.0; got:\n%s", stdout)
		}
		if strings.Contains(stdout, "Downloading") {
			t.Errorf("expected n1 node use 22 stdout to stay clean of progress; got:\n%s", stdout)
		}

		rawNV, err := os.ReadFile(nodeVersionPath)
		if err != nil {
			t.Fatalf("read %s: %v", nodeVersionPath, err)
		}
		if string(rawNV) != "22.11.0\n" {
			t.Errorf(".node-version = %q, want %q", string(rawNV), "22.11.0\n")
		}

		nodeBin22 := expectedInstalledNodeBin(t, tcN1Home, "22.11.0")
		if _, err := os.Stat(nodeBin22); err != nil {
			t.Fatalf("expected installed node binary %s to exist: %v", nodeBin22, err)
		}

		// 3. n1 node list -> Plan B Installed: + Available (latest per major):
		listOut, listErr, listCode := runBinaryWithMirror(t, binPath, projDir, tcN1Home, tcHome, bashShell, mirror.server.URL, "node", "list")
		if listCode != 0 {
			t.Fatalf("n1 node list exit code = %d, want 0 (stderr: %q)", listCode, listErr)
		}
		if listErr != "" {
			t.Errorf("expected empty stderr for n1 node list, got %q", listErr)
		}
		wantProjList := "Installed:\n* v22.11.0   (active: .node-version, LTS: Jod)\n  v20.18.0   (LTS: Iron)\n\nAvailable (latest per major):\n  v23.1.0\n  v18.20.4   (LTS: Hydrogen)\n"
		if listOut != wantProjList {
			t.Errorf("n1 node list in projDir =\n%q\nwant:\n%q", listOut, wantProjList)
		}

		// 4. n1 node list --installed -> Installed section only (even with unreachable mirror).
		instOut, instErr, instCode := runBinaryWithMirror(t, binPath, projDir, tcN1Home, tcHome, bashShell, "http://127.0.0.1:1", "node", "list", "--installed")
		if instCode != 0 {
			t.Fatalf("n1 node list --installed exit code = %d, want 0 (stderr: %q)", instCode, instErr)
		}
		if instErr != "" {
			t.Errorf("expected empty stderr for n1 node list --installed, got %q", instErr)
		}
		wantInstList := "Installed:\n* v22.11.0   (active: .node-version, LTS: Jod)\n  v20.18.0   (LTS: Iron)\n"
		if instOut != wantInstList {
			t.Errorf("n1 node list --installed =\n%q\nwant:\n%q", instOut, wantInstList)
		}

		// 5. n1 node list --lts -> filters out non-LTS v23.1.0.
		ltsOut, ltsErr, ltsCode := runBinaryWithMirror(t, binPath, projDir, tcN1Home, tcHome, bashShell, mirror.server.URL, "node", "list", "--lts")
		if ltsCode != 0 {
			t.Fatalf("n1 node list --lts exit code = %d, want 0 (stderr: %q)", ltsCode, ltsErr)
		}
		if ltsErr != "" {
			t.Errorf("expected empty stderr for n1 node list --lts, got %q", ltsErr)
		}
		wantLTSList := "Installed:\n* v22.11.0   (active: .node-version, LTS: Jod)\n  v20.18.0   (LTS: Iron)\n\nAvailable (latest per major):\n  v18.20.4   (LTS: Hydrogen)\n"
		if ltsOut != wantLTSList {
			t.Errorf("n1 node list --lts =\n%q\nwant:\n%q", ltsOut, wantLTSList)
		}

		// 6. n1 node list --all -> includes historical v22.10.0 and v16.20.2 without duplicating installed.
		allOut, allErr, allCode := runBinaryWithMirror(t, binPath, projDir, tcN1Home, tcHome, bashShell, mirror.server.URL, "node", "list", "--all")
		if allCode != 0 {
			t.Fatalf("n1 node list --all exit code = %d, want 0 (stderr: %q)", allCode, allErr)
		}
		if allErr != "" {
			t.Errorf("expected empty stderr for n1 node list --all, got %q", allErr)
		}
		wantAllList := "Installed:\n* v22.11.0   (active: .node-version, LTS: Jod)\n  v20.18.0   (LTS: Iron)\n\nAvailable (all):\n  v23.1.0\n  v22.10.0\n  v18.20.4   (LTS: Hydrogen)\n  v16.20.2   (LTS: Gallium)\n"
		if allOut != wantAllList {
			t.Errorf("n1 node list --all =\n%q\nwant:\n%q", allOut, wantAllList)
		}

		// 7. n1 node use -g 20 -> writes default-version using already installed 20.18.0.
		gOut, gErr, gCode := runBinaryWithMirror(t, binPath, projDir, tcN1Home, tcHome, bashShell, mirror.server.URL, "node", "use", "-g", "20")
		if gCode != 0 {
			t.Fatalf("n1 node use -g 20 exit code = %d, want 0 (stderr: %q)", gCode, gErr)
		}
		if gErr != "" {
			t.Errorf("expected empty stderr for n1 node use -g 20, got %q", gErr)
		}
		if !strings.Contains(gOut, "v20.18.0") {
			t.Errorf("expected n1 node use -g 20 stdout to mention v20.18.0; got:\n%s", gOut)
		}

		rawDef, err := os.ReadFile(defaultVerPath)
		if err != nil {
			t.Fatalf("read %s: %v", defaultVerPath, err)
		}
		if string(rawDef) != "20.18.0\n" {
			t.Errorf("default-version = %q, want %q", string(rawDef), "20.18.0\n")
		}

		// 8. n1 node ls in projDir matches n1 node list.
		lsOut, lsErr, lsCode := runBinaryWithMirror(t, binPath, projDir, tcN1Home, tcHome, bashShell, mirror.server.URL, "node", "ls")
		if lsCode != 0 {
			t.Fatalf("n1 node ls exit code = %d, want 0 (stderr: %q)", lsCode, lsErr)
		}
		if lsOut != wantProjList {
			t.Errorf("n1 node ls in projDir =\n%q\nwant:\n%q", lsOut, wantProjList)
		}

		// 9. n1 node list in directory without .node-version highlights global default v20.18.0.
		otherOut, otherErr, otherCode := runBinaryWithMirror(t, binPath, otherDir, tcN1Home, tcHome, bashShell, mirror.server.URL, "node", "list")
		if otherCode != 0 {
			t.Fatalf("n1 node list in otherDir exit code = %d, want 0 (stderr: %q)", otherCode, otherErr)
		}
		wantOtherList := "Installed:\n  v22.11.0   (LTS: Jod)\n* v20.18.0   (active: default, LTS: Iron)\n\nAvailable (latest per major):\n  v23.1.0\n  v18.20.4   (LTS: Hydrogen)\n"
		if otherOut != wantOtherList {
			t.Errorf("n1 node list in otherDir =\n%q\nwant:\n%q", otherOut, wantOtherList)
		}

		// 10. Unknown version exits non-zero with error message on stderr for both node use and node install.
		for _, args := range [][]string{{"node", "use", "99.99.99"}, {"node", "install", "99.99.99"}} {
			_, badErr, badCode := runBinaryWithMirror(t, binPath, projDir, tcN1Home, tcHome, bashShell, mirror.server.URL, args...)
			if badCode == 0 {
				t.Fatalf("expected n1 %v to exit non-zero, got 0", args)
			}
			if strings.TrimSpace(badErr) == "" {
				t.Errorf("expected non-empty stderr for n1 %v", args)
			}
		}
	})

	t.Run("n1 node install 22 20 installs multiple versions end-to-end against local mock mirror", func(t *testing.T) {
		mirror := newCLIMockMirror(t)
		multiN1Home := filepath.Join(t.TempDir(), "e2e-multi-node-install-home")
		multiHome := t.TempDir()
		projDir := t.TempDir()

		stdout, stderr, code := runBinaryWithMirror(t, binPath, projDir, multiN1Home, multiHome, bashShell, mirror.server.URL, "node", "install", "22", "20")
		if code != 0 {
			t.Fatalf("n1 node install 22 20 exit code = %d, want 0 (stderr: %q)", code, stderr)
		}
		assertDownloadProgressStderr(t, stderr, "22.11.0")
		assertDownloadProgressStderr(t, stderr, "20.18.0")
		if strings.Contains(stdout, "Downloading") {
			t.Errorf("expected n1 node install 22 20 stdout to stay clean of progress; got:\n%s", stdout)
		}
		for _, ver := range []string{"22.11.0", "20.18.0"} {
			if !strings.Contains(stdout, "Installed Node.js v"+ver) {
				t.Errorf("expected stdout to contain Installed Node.js v%s; got:\n%s", ver, stdout)
			}
			nodeBin := expectedInstalledNodeBin(t, multiN1Home, ver)
			if _, err := os.Stat(nodeBin); err != nil {
				t.Fatalf("expected installed node binary %s to exist: %v", nodeBin, err)
			}
		}
		if _, statErr := os.Stat(filepath.Join(projDir, ".node-version")); !errors.Is(statErr, os.ErrNotExist) {
			t.Errorf("expected n1 node install 22 20 not to create .node-version, stat err: %v", statErr)
		}
		if _, statErr := os.Stat(filepath.Join(multiN1Home, "default-version")); !errors.Is(statErr, os.ErrNotExist) {
			t.Errorf("expected n1 node install 22 20 not to create default-version, stat err: %v", statErr)
		}
	})
}

func newShimMockMirror(t *testing.T) *cliMockMirror {
	t.Helper()

	platform := toolchain.CurrentPlatform()
	releases := []cliMockRelease{
		{Version: "v22.11.0", Date: "2024-10-29", LTS: "Jod"},
		{Version: "v20.18.0", Date: "2024-10-03", LTS: "Iron"},
	}

	archives := make(map[string][]byte, len(releases))
	shasums := make(map[string]string, len(releases))
	for _, rel := range releases {
		ver := strings.TrimPrefix(rel.Version, "v")
		script := fmt.Sprintf(`#!/bin/sh
code=0
for arg in "$@"; do
  case "$arg" in
    -v|--version)
      printf 'v%s\n'
      ;;
    --stdout=*)
      printf '%%s\n' "${arg#--stdout=}"
      ;;
    --stderr=*)
      printf '%%s\n' "${arg#--stderr=}" >&2
      ;;
    --exit=*)
      code="${arg#--exit=}"
      ;;
    --echo-args)
      for a in "$@"; do
        printf 'ARG:%%s\n' "$a"
      done
      ;;
    --print-path)
      printf 'PATH:%%s\n' "$PATH"
      ;;
  esac
done
exit "$code"
`, ver)
		archiveBytes := buildCLIArchiveWithNodeBody(t, platform, ver, []byte(script))
		archiveName, err := platform.ArchiveFilename(ver)
		if err != nil {
			t.Fatalf("ArchiveFilename(%q): %v", ver, err)
		}
		sum := sha256.Sum256(archiveBytes)
		archives[ver] = archiveBytes
		shasums[ver] = fmt.Sprintf("%s  %s\n", hex.EncodeToString(sum[:]), archiveName)
	}

	indexJSON, err := json.Marshal(releases)
	if err != nil {
		t.Fatalf("marshal shim mock index.json: %v", err)
	}

	mirror := &cliMockMirror{}
	mirror.server = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mirror.totalHits.Add(1)

		if r.URL.Path == "/index.json" {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("ETag", `"shim-v1"`)
			_, _ = w.Write(indexJSON)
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

		if file == "SHASUMS256.txt" {
			text, ok := shasums[ver]
			if !ok {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte(text))
			return
		}

		archiveName, err := platform.ArchiveFilename(ver)
		if err != nil || file != archiveName {
			http.NotFound(w, r)
			return
		}
		data, ok := archives[ver]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = w.Write(data)
	}))
	mirror.server.Start()
	t.Cleanup(mirror.server.Close)
	return mirror
}

func extractPrintedPathFirstEntry(t *testing.T, stdout string) string {
	t.Helper()
	for _, line := range strings.Split(stdout, "\n") {
		if pathVal, ok := strings.CutPrefix(line, "PATH:"); ok {
			first, _, _ := strings.Cut(pathVal, string(os.PathListSeparator))
			return first
		}
	}
	t.Fatalf("expected PATH: line in stdout; got:\n%s", stdout)
	return ""
}

func TestShimBinaryE2E(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell fake node scripts require Unix")
	}

	binPath := buildN1Binary(t)
	mirror := newShimMockMirror(t)

	n1Home := filepath.Join(t.TempDir(), "shim-e2e-n1-home")
	isoHome := t.TempDir()
	const bashShell = "/bin/bash"

	// 1. Run `n1 setup --no-modify-path` -> verify node and n1x symlinks exist and point to compiled n1 binary.
	setupOut, setupErr, setupCode := runBinaryWithMirror(
		t, binPath, "", n1Home, isoHome, bashShell, mirror.server.URL,
		"setup", "--no-modify-path",
	)
	if setupCode != 0 {
		t.Fatalf("n1 setup --no-modify-path exit code = %d, want 0 (stderr: %q)", setupCode, setupErr)
	}
	if setupErr != "" {
		t.Errorf("expected empty stderr from n1 setup, got %q", setupErr)
	}

	binDir := filepath.Join(n1Home, "bin")
	wantShimMsg := fmt.Sprintf("Installed shims in %s: node, n1x", binDir)
	if !strings.Contains(setupOut, wantShimMsg) {
		t.Errorf("expected setup stdout to contain %q; got:\n%s", wantShimMsg, setupOut)
	}
	assertShimsInstalled(t, binDir, binPath)

	nodeShim := filepath.Join(binDir, shimBinaryName("node"))
	n1xShim := filepath.Join(binDir, shimBinaryName("n1x"))

	// 2. Temp project dir with .node-version = 22.11.0 (WITHOUT running `n1 use` beforehand).
	projDir := t.TempDir()
	nodeVersionPath := filepath.Join(projDir, ".node-version")
	if err := os.WriteFile(nodeVersionPath, []byte("22.11.0\n"), 0o644); err != nil {
		t.Fatalf("write .node-version: %v", err)
	}

	nodeBin22 := expectedInstalledNodeBin(t, n1Home, "22.11.0")
	if _, err := os.Stat(nodeBin22); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected %s not to exist before first node shim invocation, stat err: %v", nodeBin22, err)
	}

	stdout, stderr, code := runBinaryWithMirror(t, nodeShim, projDir, n1Home, isoHome, bashShell, mirror.server.URL, "-v")
	if code != 0 {
		t.Fatalf("node shim -v (22.11.0) exit code = %d, want 0 (stderr: %q)", code, stderr)
	}
	assertDownloadProgressStderr(t, stderr, "22.11.0")
	if stdout != "v22.11.0\n" {
		t.Errorf("node shim -v stdout = %q, want %q", stdout, "v22.11.0\n")
	}
	if _, err := os.Stat(nodeBin22); err != nil {
		t.Fatalf("expected auto-downloaded node binary %s to exist: %v", nodeBin22, err)
	}

	// Second execution uses already-installed 22.11.0 without hitting the mirror.
	hitsAfterFirst := mirror.totalHits.Load()
	stdout2, stderr2, code2 := runBinaryWithMirror(t, nodeShim, projDir, n1Home, isoHome, bashShell, mirror.server.URL, "-v")
	if code2 != 0 || stderr2 != "" || stdout2 != "v22.11.0\n" {
		t.Fatalf("cached node shim -v = (stdout=%q, stderr=%q, code=%d), want (stdout=%q, stderr=%q, code=0)", stdout2, stderr2, code2, "v22.11.0\n", "")
	}
	if mirror.totalHits.Load() != hitsAfterFirst {
		t.Errorf("expected cached node shim invocation to make 0 HTTP hits, got %d new hits", mirror.totalHits.Load()-hitsAfterFirst)
	}

	// 3. Transparent argument passing, stdout/stderr propagation, PATH prepending, and non-zero exit code (7).
	argOut, argErr, argCode := runBinaryWithMirror(
		t, nodeShim, projDir, n1Home, isoHome, bashShell, mirror.server.URL,
		"--stdout=hello from node",
		"--stderr=warning from node",
		"--echo-args",
		"--print-path",
		"arg with spaces",
		"--flag=value",
		"--exit=7",
	)
	if argCode != 7 {
		t.Fatalf("node shim --exit=7 exit code = %d, want 7 (stdout: %q, stderr: %q)", argCode, argOut, argErr)
	}
	if argErr != "warning from node\n" {
		t.Errorf("node shim stderr = %q, want %q", argErr, "warning from node\n")
	}
	for _, wantLine := range []string{
		"hello from node\n",
		"ARG:--stdout=hello from node\n",
		"ARG:--stderr=warning from node\n",
		"ARG:--echo-args\n",
		"ARG:--print-path\n",
		"ARG:arg with spaces\n",
		"ARG:--flag=value\n",
		"ARG:--exit=7\n",
	} {
		if !strings.Contains(argOut, wantLine) {
			t.Errorf("expected node shim stdout to contain %q; got:\n%s", wantLine, argOut)
		}
	}
	if gotFirstPath := extractPrintedPathFirstEntry(t, argOut); gotFirstPath != filepath.Dir(nodeBin22) {
		t.Errorf("first PATH entry = %q, want %q", gotFirstPath, filepath.Dir(nodeBin22))
	}

	// 4. Switch .node-version to 20.18.0 -> transparently downloads and switches to v20.18.0.
	if err := os.WriteFile(nodeVersionPath, []byte("20.18.0\n"), 0o644); err != nil {
		t.Fatalf("update .node-version to 20.18.0: %v", err)
	}
	nodeBin20 := expectedInstalledNodeBin(t, n1Home, "20.18.0")
	if _, err := os.Stat(nodeBin20); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected %s not to exist before switching .node-version, stat err: %v", nodeBin20, err)
	}

	swOut, swErr, swCode := runBinaryWithMirror(t, nodeShim, projDir, n1Home, isoHome, bashShell, mirror.server.URL, "-v", "--print-path")
	if swCode != 0 {
		t.Fatalf("node shim -v (20.18.0) exit code = %d, want 0 (stderr: %q)", swCode, swErr)
	}
	assertDownloadProgressStderr(t, swErr, "20.18.0")
	if !strings.HasPrefix(swOut, "v20.18.0\n") {
		t.Errorf("expected stdout to start with %q; got:\n%s", "v20.18.0\n", swOut)
	}
	if gotFirstPath := extractPrintedPathFirstEntry(t, swOut); gotFirstPath != filepath.Dir(nodeBin20) {
		t.Errorf("first PATH entry after switch = %q, want %q", gotFirstPath, filepath.Dir(nodeBin20))
	}
	if _, err := os.Stat(nodeBin20); err != nil {
		t.Fatalf("expected auto-downloaded node binary %s to exist: %v", nodeBin20, err)
	}

	// 5. Fallback to latest LTS when no version file or global default exists.
	unconfiguredDir := t.TempDir()
	fbOut, fbErr, fbCode := runBinaryWithMirror(t, nodeShim, unconfiguredDir, n1Home, isoHome, bashShell, mirror.server.URL, "-v")
	if fbCode != 0 {
		t.Fatalf("node shim fallback -v exit code = %d, want 0 (stderr: %q)", fbCode, fbErr)
	}
	if fbOut != "v22.11.0\n" {
		t.Errorf("node shim fallback stdout = %q, want %q", fbOut, "v22.11.0\n")
	}
	if !strings.Contains(fbErr, "latest LTS") || !strings.Contains(fbErr, "v22.11.0") {
		t.Errorf("expected stderr notice about latest LTS v22.11.0, got %q", fbErr)
	}

	// 6. Execute `<N1_HOME>/bin/n1x remote-cli hello --flag` -> transparent argv[0] == "n1x"
	//    executes real packages from local mock N1_REGISTRY with active Node.js on PATH and exact exit code propagation.
	reg := newCLIMockNPMRegistry(t, map[string]cliMockPkgEntry{
		"remote-cli": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]cliMockPkgVersion{
				"1.0.0": {
					Version: "1.0.0",
					Bin:     map[string]string{"remote-cli": "bin/remote-cli"},
					Files: map[string]string{
						"bin/remote-cli": fakeCLIShellScript("REMOTE_CLI_1.0.0"),
					},
				},
			},
		},
	})

	xOut, xErr, xCode := runBinaryWithEndpoints(
		t, n1xShim, projDir, n1Home, isoHome, bashShell, mirror.server.URL, reg.server.URL,
		"remote-cli", "hello", "--flag",
	)
	if xCode != 0 {
		t.Fatalf("n1x remote-cli hello --flag exit code = %d, want 0 (stdout: %q, stderr: %q)", xCode, xOut, xErr)
	}
	if !strings.Contains(xErr, "Downloading 1 package(s)...") {
		t.Errorf("expected download progress on stderr for first uncached n1x run, got %q", xErr)
	}
	wantXOut := "REMOTE_CLI_1.0.0|NODE=v20.18.0|ARGS=hello --flag\n"
	if xOut != wantXOut {
		t.Errorf("n1x remote-cli hello --flag stdout = %q, want %q", xOut, wantXOut)
	}

	// Verify --help is forwarded to the package binary instead of intercepted by Cobra,
	// and cached ephemeral env is reused without re-downloading tarballs.
	reg.resetCounts()
	helpOut, helpErr, helpCode := runBinaryWithEndpoints(
		t, n1xShim, projDir, n1Home, isoHome, bashShell, mirror.server.URL, reg.server.URL,
		"remote-cli", "--help",
	)
	if helpCode != 0 {
		t.Fatalf("n1x remote-cli --help exit code = %d, want 0 (stderr: %q)", helpCode, helpErr)
	}
	if helpErr != "" {
		t.Errorf("expected empty stderr for n1x remote-cli --help, got %q", helpErr)
	}
	wantHelpOut := "REMOTE_CLI_1.0.0|NODE=v20.18.0|ARGS=--help\n"
	if helpOut != wantHelpOut {
		t.Errorf("n1x remote-cli --help stdout = %q, want %q", helpOut, wantHelpOut)
	}
	if hits := reg.tarballHits.Load(); hits != 0 {
		t.Errorf("expected 0 tarball HTTP hits on cached n1x invocation, got %d", hits)
	}

	// Verify exact non-zero exit code propagation with clean stderr (no "Error: exit status N").
	failOut, failErr, failCode := runBinaryWithEndpoints(
		t, n1xShim, projDir, n1Home, isoHome, bashShell, mirror.server.URL, reg.server.URL,
		"remote-cli", "--stderr=remote-cli failed", "--exit=13",
	)
	if failCode != 13 {
		t.Fatalf("n1x remote-cli --exit=13 exit code = %d, want 13 (stdout: %q, stderr: %q)", failCode, failOut, failErr)
	}
	if failErr != "remote-cli failed\n" {
		t.Errorf("n1x remote-cli --exit=13 stderr = %q, want %q", failErr, "remote-cli failed\n")
	}
	if strings.Contains(failErr, "Error:") || strings.Contains(failErr, "exit status") {
		t.Errorf("expected clean stderr without Cobra/runner wrapper noise, got %q", failErr)
	}
}

type cliMockPkgVersion struct {
	Version      string
	Dependencies map[string]string
	Bin          any
	Files        map[string]string
}

type cliMockPkgEntry struct {
	DistTags map[string]string
	Versions map[string]cliMockPkgVersion
}

type cliMockTarball struct {
	bytes     []byte
	integrity string
}

type cliMockNPMRegistry struct {
	server   *httptest.Server
	mu       sync.RWMutex
	packages map[string]cliMockPkgEntry
	tarballs map[string]cliMockTarball

	metaHits    atomic.Int64
	tarballHits atomic.Int64
}

func newCLIMockNPMRegistry(t *testing.T, pkgs map[string]cliMockPkgEntry) *cliMockNPMRegistry {
	t.Helper()

	r := &cliMockNPMRegistry{
		packages: make(map[string]cliMockPkgEntry, len(pkgs)),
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

func (r *cliMockNPMRegistry) resetCounts() {
	r.metaHits.Store(0)
	r.tarballHits.Store(0)
}

func (r *cliMockNPMRegistry) handleHTTP(w http.ResponseWriter, req *http.Request) {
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

	r.metaHits.Add(1)
	if gotAccept := req.Header.Get("Accept"); gotAccept != registry.AbbreviatedAcceptHeader {
		http.Error(w, fmt.Sprintf("unexpected Accept header %q", gotAccept), http.StatusBadRequest)
		return
	}

	pkgName := strings.TrimPrefix(req.URL.Path, "/")
	r.mu.RLock()
	entry, ok := r.packages[pkgName]
	if !ok {
		r.mu.RUnlock()
		http.NotFound(w, req)
		return
	}

	type rawDist struct {
		Tarball   string `json:"tarball"`
		Integrity string `json:"integrity"`
	}
	type rawVersion struct {
		Name         string            `json:"name"`
		Version      string            `json:"version"`
		Dependencies map[string]string `json:"dependencies,omitempty"`
		Bin          any               `json:"bin,omitempty"`
		Dist         rawDist           `json:"dist"`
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
		meta.Versions[v] = rawVersion{
			Name:         pkgName,
			Version:      v,
			Dependencies: spec.Dependencies,
			Bin:          spec.Bin,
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
	w.Header().Set("ETag", fmt.Sprintf(`"cli-%s"`, config.EncodePackageName(pkgName)))
	_, _ = w.Write(payload)
}

func buildCLIPkgTarball(t *testing.T, pkgName, version string, files map[string]string) []byte {
	t.Helper()

	var buf bytes.Buffer
	gzw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gzw)

	allFiles := make(map[string]string, len(files)+2)
	for k, v := range files {
		allFiles[k] = v
	}
	if _, hasPkg := allFiles["package.json"]; !hasPkg {
		pkgJSON, err := json.Marshal(map[string]any{
			"name":    pkgName,
			"version": version,
		})
		if err != nil {
			t.Fatalf("marshal tarball package.json: %v", err)
		}
		allFiles["package.json"] = string(pkgJSON) + "\n"
	}
	if _, hasIndex := allFiles["index.js"]; !hasIndex {
		allFiles["index.js"] = fmt.Sprintf("module.exports = { name: %q, version: %q };\n", pkgName, version)
	}

	if err := tw.WriteHeader(&tar.Header{
		Name:     "package/",
		Typeflag: tar.TypeDir,
		Mode:     0o755,
	}); err != nil {
		t.Fatalf("write package/ dir header: %v", err)
	}

	for relPath, content := range allFiles {
		data := []byte(content)
		if err := tw.WriteHeader(&tar.Header{
			Name:     "package/" + strings.TrimPrefix(relPath, "/"),
			Typeflag: tar.TypeReg,
			Mode:     0o644,
			Size:     int64(len(data)),
		}); err != nil {
			t.Fatalf("write tar header %q: %v", relPath, err)
		}
		if _, err := tw.Write(data); err != nil {
			t.Fatalf("write tar body %q: %v", relPath, err)
		}
	}

	if err := tw.Close(); err != nil {
		t.Fatalf("close tar writer: %v", err)
	}
	if err := gzw.Close(); err != nil {
		t.Fatalf("close gzip writer: %v", err)
	}
	return buf.Bytes()
}

func isolatePkgCLIEnv(t *testing.T, registryURL string) string {
	t.Helper()
	n1Home := filepath.Join(t.TempDir(), "n1-home")
	t.Setenv("HOME", t.TempDir())
	t.Setenv("SHELL", "/bin/bash")
	t.Setenv(config.EnvHome, n1Home)
	t.Setenv(config.EnvRegistry, registryURL)
	t.Setenv(config.EnvNodeMirror, "http://127.0.0.1:1")
	return n1Home
}

func standardCLIMockPackages() map[string]cliMockPkgEntry {
	return map[string]cliMockPkgEntry{
		"my-cli": {
			DistTags: map[string]string{"latest": "1.2.0"},
			Versions: map[string]cliMockPkgVersion{
				"1.2.0": {
					Version:      "1.2.0",
					Dependencies: map[string]string{"my-helper": "^1.0.0"},
					Bin:          map[string]string{"my-cli": "bin/my-cli.js"},
					Files: map[string]string{
						"bin/my-cli.js": "#!/usr/bin/env node\nconsole.log('my-cli');\n",
					},
				},
			},
		},
		"my-helper": {
			DistTags: map[string]string{"latest": "1.0.5"},
			Versions: map[string]cliMockPkgVersion{
				"1.0.5": {Version: "1.0.5"},
			},
		},
		"@scope/dev": {
			DistTags: map[string]string{"latest": "2.1.0"},
			Versions: map[string]cliMockPkgVersion{
				"1.4.0": {Version: "1.4.0"},
				"2.1.0": {Version: "2.1.0"},
			},
		},
	}
}

func TestAddCommand(t *testing.T) {
	reg := newCLIMockNPMRegistry(t, standardCLIMockPackages())

	t.Run("n1 add and n1 add -D update package.json, n1.lock, node_modules, and .bin", func(t *testing.T) {
		isolatePkgCLIEnv(t, reg.server.URL)
		projDir := t.TempDir()
		if _, err := project.Init(projDir); err != nil {
			t.Fatalf("project.Init: %v", err)
		}

		stdout, _, err := executeCmd(cli.Options{WorkDir: projDir}, "add", "my-cli")
		if err != nil {
			t.Fatalf("n1 add my-cli failed: %v", err)
		}
		if !strings.Contains(stdout, "my-cli@^1.2.0") {
			t.Errorf("expected stdout to mention my-cli@^1.2.0; got:\n%s", stdout)
		}

		stdoutDev, _, err := executeCmd(cli.Options{WorkDir: projDir}, "add", "-D", "@scope/dev@^1.0.0")
		if err != nil {
			t.Fatalf("n1 add -D @scope/dev@^1.0.0 failed: %v", err)
		}
		if !strings.Contains(stdoutDev, "@scope/dev@^1.0.0") {
			t.Errorf("expected stdout to mention @scope/dev@^1.0.0; got:\n%s", stdoutDev)
		}

		pkg, err := project.ReadPackageJSON(projDir)
		if err != nil {
			t.Fatalf("ReadPackageJSON: %v", err)
		}
		if pkg.Dependencies["my-cli"] != "^1.2.0" {
			t.Errorf("dependencies[my-cli] = %q, want ^1.2.0", pkg.Dependencies["my-cli"])
		}
		if pkg.DevDependencies["@scope/dev"] != "^1.0.0" {
			t.Errorf("devDependencies[@scope/dev] = %q, want ^1.0.0", pkg.DevDependencies["@scope/dev"])
		}

		lf, err := lockfile.Read(projDir)
		if err != nil {
			t.Fatalf("lockfile.Read: %v", err)
		}
		if !lf.MatchesManifest(pkg) {
			t.Error("expected n1.lock to match package.json")
		}
		if lf.Root.Resolved["@scope/dev"] != "1.4.0" {
			t.Errorf("lockfile resolved @scope/dev = %q, want 1.4.0", lf.Root.Resolved["@scope/dev"])
		}

		assertDirExists(t, filepath.Join(projDir, "node_modules", "my-cli"))
		assertDirExists(t, filepath.Join(projDir, "node_modules", "my-helper"))
		assertDirExists(t, filepath.Join(projDir, "node_modules", "@scope", "dev"))
		if runtime.GOOS != "windows" {
			binPath := filepath.Join(projDir, "node_modules", ".bin", "my-cli")
			info, err := os.Lstat(binPath)
			if err != nil {
				t.Fatalf("lstat %s: %v", binPath, err)
			}
			if info.Mode()&os.ModeSymlink == 0 {
				t.Errorf("expected %s to be a symlink, got mode %v", binPath, info.Mode())
			}
		}
	})

	t.Run("n1 add requires at least one argument and preserves package.json on 404", func(t *testing.T) {
		isolatePkgCLIEnv(t, reg.server.URL)
		projDir := t.TempDir()
		if _, err := project.Init(projDir); err != nil {
			t.Fatalf("project.Init: %v", err)
		}

		if _, _, err := executeCmd(cli.Options{WorkDir: projDir}, "add"); err == nil {
			t.Fatal("expected n1 add with no args to fail, got nil")
		}

		pkgPath := filepath.Join(projDir, project.PackageJSONFile)
		before, err := os.ReadFile(pkgPath)
		if err != nil {
			t.Fatalf("read package.json: %v", err)
		}

		_, _, err = executeCmd(cli.Options{WorkDir: projDir}, "add", "missing-pkg")
		if err == nil {
			t.Fatal("expected n1 add missing-pkg to fail, got nil")
		}
		if !errors.Is(err, registry.ErrPackageNotFound) {
			t.Errorf("expected error wrapping registry.ErrPackageNotFound, got: %v", err)
		}

		after, err := os.ReadFile(pkgPath)
		if err != nil {
			t.Fatalf("read package.json after failed add: %v", err)
		}
		if !bytes.Equal(before, after) {
			t.Error("package.json was modified on failed n1 add")
		}
	})
}

func TestInstallCommand(t *testing.T) {
	reg := newCLIMockNPMRegistry(t, standardCLIMockPackages())

	t.Run("n1 install, n1 i lockfile fast path, and --frozen-lockfile enforcement", func(t *testing.T) {
		isolatePkgCLIEnv(t, reg.server.URL)
		projDir := t.TempDir()
		if err := project.WritePackageJSON(projDir, &project.PackageJSON{
			Name:            "cli-install-test",
			Version:         "1.0.0",
			Dependencies:    map[string]string{"my-cli": "^1.2.0"},
			DevDependencies: map[string]string{"@scope/dev": "^2.0.0"},
		}); err != nil {
			t.Fatalf("WritePackageJSON: %v", err)
		}

		// Missing lockfile + --frozen-lockfile fails with ErrFrozenLockfile.
		_, _, err := executeCmd(cli.Options{WorkDir: projDir}, "install", "--frozen-lockfile")
		if err == nil {
			t.Fatal("expected n1 install --frozen-lockfile without n1.lock to fail")
		}
		if !errors.Is(err, pkgmgr.ErrFrozenLockfile) {
			t.Errorf("expected error wrapping pkgmgr.ErrFrozenLockfile, got: %v", err)
		}

		// Fresh install creates n1.lock and node_modules.
		reg.resetCounts()
		stdout, _, err := executeCmd(cli.Options{WorkDir: projDir}, "install")
		if err != nil {
			t.Fatalf("n1 install failed: %v", err)
		}
		if !strings.Contains(stdout, "Installed 3 packages") {
			t.Errorf("expected stdout to contain 'Installed 3 packages'; got:\n%s", stdout)
		}
		if reg.metaHits.Load() == 0 {
			t.Error("expected metadata HTTP hits on fresh install")
		}

		// Delete node_modules and run `n1 i --frozen-lockfile` -> uses lockfile fast path (0 metadata requests).
		if err := os.RemoveAll(filepath.Join(projDir, "node_modules")); err != nil {
			t.Fatalf("remove node_modules: %v", err)
		}
		reg.resetCounts()
		stdoutFast, _, err := executeCmd(cli.Options{WorkDir: projDir}, "i", "--frozen-lockfile")
		if err != nil {
			t.Fatalf("n1 i --frozen-lockfile failed: %v", err)
		}
		if !strings.Contains(stdoutFast, "(from n1.lock)") {
			t.Errorf("expected stdout to mention '(from n1.lock)'; got:\n%s", stdoutFast)
		}
		if hits := reg.metaHits.Load(); hits != 0 {
			t.Errorf("expected 0 metadata HTTP hits on n1 i --frozen-lockfile, got %d", hits)
		}
		assertDirExists(t, filepath.Join(projDir, "node_modules", "my-cli"))
		assertDirExists(t, filepath.Join(projDir, "node_modules", "my-helper"))
		assertDirExists(t, filepath.Join(projDir, "node_modules", "@scope", "dev"))

		// Mutate package.json -> n1 i --frozen-lockfile fails with ErrFrozenLockfile.
		if err := project.WritePackageJSON(projDir, &project.PackageJSON{
			Name:         "cli-install-test",
			Version:      "1.0.0",
			Dependencies: map[string]string{"my-cli": "^1.2.0"},
		}); err != nil {
			t.Fatalf("WritePackageJSON out-of-sync: %v", err)
		}
		_, _, err = executeCmd(cli.Options{WorkDir: projDir}, "i", "--frozen-lockfile")
		if err == nil {
			t.Fatal("expected n1 i --frozen-lockfile to fail on out-of-sync package.json")
		}
		if !errors.Is(err, pkgmgr.ErrFrozenLockfile) {
			t.Errorf("expected error wrapping pkgmgr.ErrFrozenLockfile, got: %v", err)
		}

		// Unexpected positional argument rejected.
		if _, _, err := executeCmd(cli.Options{WorkDir: projDir}, "install", "my-cli"); err == nil {
			t.Fatal("expected n1 install with positional arg to fail")
		}
	})
}

func TestRemoveCommand(t *testing.T) {
	reg := newCLIMockNPMRegistry(t, standardCLIMockPackages())

	t.Run("n1 remove and n1 rm prune orphans and remove node_modules when empty", func(t *testing.T) {
		isolatePkgCLIEnv(t, reg.server.URL)
		projDir := t.TempDir()
		if _, err := project.Init(projDir); err != nil {
			t.Fatalf("project.Init: %v", err)
		}

		if _, _, err := executeCmd(cli.Options{WorkDir: projDir}, "add", "my-cli"); err != nil {
			t.Fatalf("n1 add my-cli: %v", err)
		}
		if _, _, err := executeCmd(cli.Options{WorkDir: projDir}, "add", "-D", "@scope/dev"); err != nil {
			t.Fatalf("n1 add -D @scope/dev: %v", err)
		}

		// Nonexistent package fails with ErrPackageNotInManifest.
		_, _, err := executeCmd(cli.Options{WorkDir: projDir}, "rm", "nonexistent")
		if err == nil {
			t.Fatal("expected n1 rm nonexistent to fail, got nil")
		}
		if !errors.Is(err, pkgmgr.ErrPackageNotInManifest) {
			t.Errorf("expected error wrapping pkgmgr.ErrPackageNotInManifest, got: %v", err)
		}

		// Remove my-cli via `rm` alias -> prunes my-cli and orphaned my-helper, keeps @scope/dev.
		stdout, _, err := executeCmd(cli.Options{WorkDir: projDir}, "rm", "my-cli")
		if err != nil {
			t.Fatalf("n1 rm my-cli failed: %v", err)
		}
		if !strings.Contains(stdout, "Removed my-cli") {
			t.Errorf("expected stdout to mention 'Removed my-cli'; got:\n%s", stdout)
		}

		if _, err := os.Lstat(filepath.Join(projDir, "node_modules", "my-cli")); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("expected node_modules/my-cli to be removed, lstat err: %v", err)
		}
		if _, err := os.Lstat(filepath.Join(projDir, "node_modules", "my-helper")); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("expected orphaned node_modules/my-helper to be pruned, lstat err: %v", err)
		}
		assertDirExists(t, filepath.Join(projDir, "node_modules", "@scope", "dev"))

		// Remove last package via `remove` -> node_modules removed completely.
		stdout2, _, err := executeCmd(cli.Options{WorkDir: projDir}, "remove", "@scope/dev")
		if err != nil {
			t.Fatalf("n1 remove @scope/dev failed: %v", err)
		}
		if !strings.Contains(stdout2, "0 packages remaining") {
			t.Errorf("expected stdout to mention '0 packages remaining'; got:\n%s", stdout2)
		}
		if _, err := os.Lstat(filepath.Join(projDir, "node_modules")); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("expected node_modules to be removed when 0 deps remain, lstat err: %v", err)
		}

		// Rejects 0 args.
		if _, _, err := executeCmd(cli.Options{WorkDir: projDir}, "remove"); err == nil {
			t.Fatal("expected n1 remove with no args to fail")
		}
	})
}

func TestPkgBinaryE2E(t *testing.T) {
	binPath := buildN1Binary(t)
	reg := newCLIMockNPMRegistry(t, standardCLIMockPackages())

	n1Home := filepath.Join(t.TempDir(), "pkg-e2e-n1-home")
	isoHome := t.TempDir()
	const bashShell = "/bin/bash"
	projDir := filepath.Join(t.TempDir(), "pkg-e2e-app")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatalf("mkdir projDir: %v", err)
	}

	// 1. n1 init -y
	initOut, initErr, initCode := runBinaryWithRegistry(t, binPath, projDir, n1Home, isoHome, bashShell, reg.server.URL, "init", "-y")
	if initCode != 0 {
		t.Fatalf("n1 init -y exit code = %d, want 0 (stderr: %q)", initCode, initErr)
	}
	if !strings.Contains(initOut, "pkg-e2e-app") {
		t.Errorf("expected init stdout to mention pkg-e2e-app; got:\n%s", initOut)
	}

	// 2. n1 add my-cli (with .bin entry and transitive dep my-helper)
	addOut, addErr, addCode := runBinaryWithRegistry(t, binPath, projDir, n1Home, isoHome, bashShell, reg.server.URL, "add", "my-cli")
	if addCode != 0 {
		t.Fatalf("n1 add my-cli exit code = %d, want 0 (stderr: %q)", addCode, addErr)
	}
	if !strings.Contains(addOut, "my-cli@^1.2.0") {
		t.Errorf("expected n1 add my-cli stdout to mention my-cli@^1.2.0; got:\n%s", addOut)
	}

	// 3. n1 add -D @scope/dev
	devOut, devErr, devCode := runBinaryWithRegistry(t, binPath, projDir, n1Home, isoHome, bashShell, reg.server.URL, "add", "-D", "@scope/dev")
	if devCode != 0 {
		t.Fatalf("n1 add -D @scope/dev exit code = %d, want 0 (stderr: %q)", devCode, devErr)
	}
	if !strings.Contains(devOut, "@scope/dev@^2.1.0") {
		t.Errorf("expected n1 add -D @scope/dev stdout to mention @scope/dev@^2.1.0; got:\n%s", devOut)
	}

	// Verify package.json, valid TOML n1.lock, node_modules/, and node_modules/.bin/my-cli.
	pkg, err := project.ReadPackageJSON(projDir)
	if err != nil {
		t.Fatalf("ReadPackageJSON: %v", err)
	}
	if pkg.Dependencies["my-cli"] != "^1.2.0" {
		t.Errorf("package.json dependencies[my-cli] = %q, want ^1.2.0", pkg.Dependencies["my-cli"])
	}
	if pkg.DevDependencies["@scope/dev"] != "^2.1.0" {
		t.Errorf("package.json devDependencies[@scope/dev] = %q, want ^2.1.0", pkg.DevDependencies["@scope/dev"])
	}

	lf, err := lockfile.Read(projDir)
	if err != nil {
		t.Fatalf("lockfile.Read (valid TOML): %v", err)
	}
	if !lf.MatchesManifest(pkg) {
		t.Error("expected n1.lock to match package.json after adds")
	}
	if len(lf.Packages) != 3 {
		t.Errorf("expected 3 packages in n1.lock (my-cli, my-helper, @scope/dev), got %d", len(lf.Packages))
	}

	nm := filepath.Join(projDir, "node_modules")
	assertDirExists(t, filepath.Join(nm, "my-cli"))
	assertDirExists(t, filepath.Join(nm, "my-helper"))
	assertDirExists(t, filepath.Join(nm, "@scope", "dev"))

	binEntry := filepath.Join(nm, ".bin", "my-cli")
	if runtime.GOOS != "windows" {
		linfo, err := os.Lstat(binEntry)
		if err != nil {
			t.Fatalf("lstat %s: %v", binEntry, err)
		}
		if linfo.Mode()&os.ModeSymlink == 0 {
			t.Errorf("expected %s to be a symlink, got mode %v", binEntry, linfo.Mode())
		}
		sinfo, err := os.Stat(binEntry)
		if err != nil {
			t.Fatalf("stat %s: %v", binEntry, err)
		}
		if sinfo.Mode().Perm()&0o111 == 0 {
			t.Errorf("expected %s target to be executable, mode %v", binEntry, sinfo.Mode().Perm())
		}
	}

	// 4. Delete node_modules & run `n1 i --frozen-lockfile` -> zero metadata HTTP requests, rebuilds everything.
	if err := os.RemoveAll(nm); err != nil {
		t.Fatalf("remove node_modules: %v", err)
	}
	reg.resetCounts()
	instOut, instErr, instCode := runBinaryWithRegistry(t, binPath, projDir, n1Home, isoHome, bashShell, reg.server.URL, "i", "--frozen-lockfile")
	if instCode != 0 {
		t.Fatalf("n1 i --frozen-lockfile exit code = %d, want 0 (stderr: %q)", instCode, instErr)
	}
	if !strings.Contains(instOut, "(from n1.lock)") {
		t.Errorf("expected n1 i --frozen-lockfile stdout to mention '(from n1.lock)'; got:\n%s", instOut)
	}
	if hits := reg.metaHits.Load(); hits != 0 {
		t.Errorf("expected 0 metadata HTTP hits on n1 i --frozen-lockfile, got %d", hits)
	}
	assertDirExists(t, filepath.Join(nm, "my-cli"))
	assertDirExists(t, filepath.Join(nm, "my-helper"))
	assertDirExists(t, filepath.Join(nm, "@scope", "dev"))
	if runtime.GOOS != "windows" {
		if _, err := os.Lstat(binEntry); err != nil {
			t.Errorf("expected %s to be recreated after frozen install: %v", binEntry, err)
		}
	}

	// 5. Run `n1 rm my-cli` and verify orphan cleanup (my-cli, my-helper, and .bin/my-cli gone; @scope/dev preserved).
	rmOut, rmErr, rmCode := runBinaryWithRegistry(t, binPath, projDir, n1Home, isoHome, bashShell, reg.server.URL, "rm", "my-cli")
	if rmCode != 0 {
		t.Fatalf("n1 rm my-cli exit code = %d, want 0 (stderr: %q)", rmCode, rmErr)
	}
	if !strings.Contains(rmOut, "Removed my-cli") {
		t.Errorf("expected n1 rm my-cli stdout to mention 'Removed my-cli'; got:\n%s", rmOut)
	}

	pkgAfterRm, err := project.ReadPackageJSON(projDir)
	if err != nil {
		t.Fatalf("ReadPackageJSON after rm: %v", err)
	}
	if len(pkgAfterRm.Dependencies) != 0 {
		t.Errorf("expected empty dependencies after n1 rm my-cli, got %v", pkgAfterRm.Dependencies)
	}
	if pkgAfterRm.DevDependencies["@scope/dev"] != "^2.1.0" {
		t.Errorf("expected @scope/dev to remain in devDependencies, got %v", pkgAfterRm.DevDependencies)
	}

	lfAfterRm, err := lockfile.Read(projDir)
	if err != nil {
		t.Fatalf("lockfile.Read after rm: %v", err)
	}
	if !lfAfterRm.MatchesManifest(pkgAfterRm) {
		t.Error("expected n1.lock to match package.json after n1 rm my-cli")
	}
	pmAfterRm := lfAfterRm.PackageMap()
	if _, ok := pmAfterRm["my-cli@1.2.0"]; ok {
		t.Error("expected my-cli@1.2.0 to be removed from n1.lock")
	}
	if _, ok := pmAfterRm["my-helper@1.0.5"]; ok {
		t.Error("expected orphaned my-helper@1.0.5 to be removed from n1.lock")
	}
	if _, ok := pmAfterRm["@scope/dev@2.1.0"]; !ok {
		t.Error("expected @scope/dev@2.1.0 to remain in n1.lock")
	}

	for _, removedPath := range []string{
		filepath.Join(nm, "my-cli"),
		filepath.Join(nm, "my-helper"),
		binEntry,
	} {
		if _, err := os.Lstat(removedPath); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("expected %s to be removed after n1 rm my-cli, lstat err: %v", removedPath, err)
		}
	}
	assertDirExists(t, filepath.Join(nm, "@scope", "dev"))

	// 6. Remove remaining devDependency -> node_modules directory itself is removed.
	_, rmDevErr, rmDevCode := runBinaryWithRegistry(t, binPath, projDir, n1Home, isoHome, bashShell, reg.server.URL, "remove", "@scope/dev")
	if rmDevCode != 0 {
		t.Fatalf("n1 remove @scope/dev exit code = %d, want 0 (stderr: %q)", rmDevCode, rmDevErr)
	}
	if _, err := os.Lstat(nm); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("expected node_modules to be removed when 0 packages remain, lstat err: %v", err)
	}

	// 7. Removing nonexistent package exits non-zero with error message on stderr.
	_, badRmErr, badRmCode := runBinaryWithRegistry(t, binPath, projDir, n1Home, isoHome, bashShell, reg.server.URL, "rm", "does-not-exist")
	if badRmCode == 0 {
		t.Fatal("expected n1 rm does-not-exist to exit non-zero, got 0")
	}
	if strings.TrimSpace(badRmErr) == "" {
		t.Error("expected non-empty stderr on failed n1 rm")
	}
}

func fakeCLIShellScript(tag string) string {
	return fmt.Sprintf(`#!/bin/sh
code=0
for arg in "$@"; do
  case "$arg" in
    --stderr=*)
      printf '%%s\n' "${arg#--stderr=}" >&2
      ;;
    --exit=*)
      code="${arg#--exit=}"
      ;;
  esac
done
printf '%s|NODE=%%s|ARGS=%%s\n' "$(node -v)" "$*"
exit "$code"
`, tag)
}

func captureExecuteArgs(t *testing.T, args []string) (string, string, int) {
	t.Helper()

	origStdout := os.Stdout
	origStderr := os.Stderr

	outR, outW, err := os.Pipe()
	if err != nil {
		t.Fatalf("create stdout pipe: %v", err)
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		_ = outR.Close()
		_ = outW.Close()
		t.Fatalf("create stderr pipe: %v", err)
	}

	var outBuf, errBuf bytes.Buffer
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, _ = io.Copy(&outBuf, outR)
	}()
	go func() {
		defer wg.Done()
		_, _ = io.Copy(&errBuf, errR)
	}()

	os.Stdout = outW
	os.Stderr = errW
	exitCode := func() int {
		defer func() {
			os.Stdout = origStdout
			os.Stderr = origStderr
		}()
		return cli.ExecuteArgs(args)
	}()

	_ = outW.Close()
	_ = errW.Close()
	wg.Wait()
	_ = outR.Close()
	_ = errR.Close()

	return outBuf.String(), errBuf.String(), exitCode
}

func TestRunCommand(t *testing.T) {
	t.Run("0 args prints sorted Available scripts", func(t *testing.T) {
		n1Home := filepath.Join(t.TempDir(), "n1-home")
		isolateFullCLIEnv(t, n1Home, "http://127.0.0.1:1", "http://127.0.0.1:1")

		projDir := t.TempDir()
		if err := project.WritePackageJSON(projDir, &project.PackageJSON{
			Name:    "run-list-app",
			Version: "1.0.0",
			Scripts: map[string]string{
				"zebra": "echo zebra",
				"build": "echo build",
				"alpha": "echo alpha",
			},
		}); err != nil {
			t.Fatalf("WritePackageJSON: %v", err)
		}

		stdout, stderr, err := executeCmd(cli.Options{WorkDir: projDir}, "run")
		if err != nil {
			t.Fatalf("n1 run failed: %v (stderr: %q)", err, stderr)
		}
		if stderr != "" {
			t.Errorf("expected empty stderr, got %q", stderr)
		}
		want := "Available scripts:\n  alpha: echo alpha\n  build: echo build\n  zebra: echo zebra\n"
		if stdout != want {
			t.Errorf("n1 run stdout =\n%q\nwant:\n%q", stdout, want)
		}
	})

	t.Run("0 args prints empty-scripts message when package.json has no scripts", func(t *testing.T) {
		n1Home := filepath.Join(t.TempDir(), "n1-home")
		isolateFullCLIEnv(t, n1Home, "http://127.0.0.1:1", "http://127.0.0.1:1")

		projDir := t.TempDir()
		if err := project.WritePackageJSON(projDir, &project.PackageJSON{
			Name:    "run-empty-app",
			Version: "1.0.0",
		}); err != nil {
			t.Fatalf("WritePackageJSON: %v", err)
		}

		stdout, stderr, err := executeCmd(cli.Options{WorkDir: projDir}, "run")
		if err != nil {
			t.Fatalf("n1 run failed: %v (stderr: %q)", err, stderr)
		}
		if stderr != "" {
			t.Errorf("expected empty stderr, got %q", stderr)
		}
		want := "No scripts defined in package.json.\n"
		if stdout != want {
			t.Errorf("n1 run stdout = %q, want %q", stdout, want)
		}
	})

	t.Run("0 args outside project returns project.ErrNotFound", func(t *testing.T) {
		n1Home := filepath.Join(t.TempDir(), "n1-home")
		isolateFullCLIEnv(t, n1Home, "http://127.0.0.1:1", "http://127.0.0.1:1")

		emptyDir := t.TempDir()
		_, _, err := executeCmd(cli.Options{WorkDir: emptyDir}, "run")
		if err == nil {
			t.Fatal("expected n1 run outside project to fail, got nil")
		}
		if !errors.Is(err, project.ErrNotFound) {
			t.Errorf("expected error wrapping project.ErrNotFound, got: %v", err)
		}
	})

	t.Run("missing script wraps runner.ErrScriptNotFound", func(t *testing.T) {
		n1Home := filepath.Join(t.TempDir(), "n1-home")
		isolateFullCLIEnv(t, n1Home, "http://127.0.0.1:1", "http://127.0.0.1:1")

		projDir := t.TempDir()
		if err := project.WritePackageJSON(projDir, &project.PackageJSON{
			Name:    "run-missing-app",
			Version: "1.0.0",
			Scripts: map[string]string{
				"build": "echo ok",
			},
		}); err != nil {
			t.Fatalf("WritePackageJSON: %v", err)
		}

		_, _, err := executeCmd(cli.Options{WorkDir: projDir}, "run", "missing")
		if err == nil {
			t.Fatal("expected n1 run missing to fail, got nil")
		}
		if !errors.Is(err, runner.ErrScriptNotFound) {
			t.Errorf("expected error wrapping runner.ErrScriptNotFound, got: %v", err)
		}
	})

	t.Run("passes extra args cleanly with and without double-dash separator and forwards flags like --help", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("POSIX shell script assertions require Unix")
		}

		n1Home := filepath.Join(t.TempDir(), "n1-home")
		isolateFullCLIEnv(t, n1Home, "http://127.0.0.1:1", "http://127.0.0.1:1")
		seedInstalledNode(t, n1Home, "22.11.0")

		projDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(projDir, ".node-version"), []byte("22.11.0\n"), 0o644); err != nil {
			t.Fatalf("write .node-version: %v", err)
		}
		if err := project.WritePackageJSON(projDir, &project.PackageJSON{
			Name:    "run-args-app",
			Version: "1.0.0",
			Scripts: map[string]string{
				"build": `sh -c 'printf "NODE=%s\n" "$(node -v)"; for a in "$@"; do printf "ARG=%s\n" "$a"; done' --`,
			},
		}); err != nil {
			t.Fatalf("WritePackageJSON: %v", err)
		}

		cases := []struct {
			name    string
			args    []string
			wantOut string
		}{
			{
				name:    "with -- separator",
				args:    []string{"run", "build", "--", "--watch"},
				wantOut: "NODE=v22.11.0\nARG=--watch\n",
			},
			{
				name:    "without -- separator",
				args:    []string{"run", "build", "--watch"},
				wantOut: "NODE=v22.11.0\nARG=--watch\n",
			},
			{
				name:    "multiple args with spaces after --",
				args:    []string{"run", "build", "--", "--watch", "hello world"},
				wantOut: "NODE=v22.11.0\nARG=--watch\nARG=hello world\n",
			},
			{
				name:    "forwards --help to script instead of Cobra",
				args:    []string{"run", "build", "--help"},
				wantOut: "NODE=v22.11.0\nARG=--help\n",
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				stdout, stderr, err := executeCmd(cli.Options{WorkDir: projDir}, tc.args...)
				if err != nil {
					t.Fatalf("n1 %v failed: %v (stderr: %q)", tc.args, err, stderr)
				}
				if stderr != "" {
					t.Errorf("expected empty stderr for n1 %v, got %q", tc.args, stderr)
				}
				if stdout != tc.wantOut {
					t.Errorf("n1 %v stdout =\n%q\nwant:\n%q", tc.args, stdout, tc.wantOut)
				}
			})
		}
	})

	t.Run("non-zero script exit code returns ExitCodeError and ExecuteArgs exits cleanly without Error wrapper", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("POSIX shell script assertions require Unix")
		}

		n1Home := filepath.Join(t.TempDir(), "n1-home")
		isolateFullCLIEnv(t, n1Home, "http://127.0.0.1:1", "http://127.0.0.1:1")
		seedInstalledNode(t, n1Home, "22.11.0")

		projDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(projDir, ".node-version"), []byte("22.11.0\n"), 0o644); err != nil {
			t.Fatalf("write .node-version: %v", err)
		}
		if err := project.WritePackageJSON(projDir, &project.PackageJSON{
			Name:    "run-exit-app",
			Version: "1.0.0",
			Scripts: map[string]string{
				"fail":       "printf 'custom-fail-stderr\\n' >&2; exit 42",
				"silentfail": "exit 7",
			},
		}); err != nil {
			t.Fatalf("WritePackageJSON: %v", err)
		}

		// 1. Direct Cobra Execute returns *runner.ExitCodeError with exact code 42.
		_, stderr, err := executeCmd(cli.Options{WorkDir: projDir}, "run", "fail")
		if err == nil {
			t.Fatal("expected n1 run fail to return an error, got nil")
		}
		var exitErr *runner.ExitCodeError
		if !errors.As(err, &exitErr) {
			t.Fatalf("expected error matching *runner.ExitCodeError, got %T: %v", err, err)
		}
		if exitErr.Code != 42 {
			t.Errorf("exitErr.Code = %d, want 42", exitErr.Code)
		}
		if stderr != "custom-fail-stderr\n" {
			t.Errorf("stderr = %q, want %q", stderr, "custom-fail-stderr\n")
		}

		// 2. ExecuteArgs propagates exact exit code WITHOUT printing "Error: exit status N".
		t.Chdir(projDir)

		_, execErr42, code42 := captureExecuteArgs(t, []string{"run", "fail"})
		if code42 != 42 {
			t.Errorf("ExecuteArgs(run fail) = %d, want 42 (stderr: %q)", code42, execErr42)
		}
		if execErr42 != "custom-fail-stderr\n" {
			t.Errorf("ExecuteArgs(run fail) stderr = %q, want %q", execErr42, "custom-fail-stderr\n")
		}
		if strings.Contains(execErr42, "Error:") || strings.Contains(execErr42, "exit status") {
			t.Errorf("expected ExecuteArgs not to print 'Error: exit status N', got %q", execErr42)
		}

		_, execErr7, code7 := captureExecuteArgs(t, []string{"run", "silentfail"})
		if code7 != 7 {
			t.Errorf("ExecuteArgs(run silentfail) = %d, want 7 (stderr: %q)", code7, execErr7)
		}
		if execErr7 != "" {
			t.Errorf("expected empty stderr for ExecuteArgs(run silentfail), got %q", execErr7)
		}

		// 3. Non-ExitCodeError via ExecuteArgs returns 1 and prints "Error: ...".
		_, execMissingErr, codeMissing := captureExecuteArgs(t, []string{"run", "missing"})
		if codeMissing != 1 {
			t.Errorf("ExecuteArgs(run missing) = %d, want 1", codeMissing)
		}
		if !strings.Contains(execMissingErr, "Error:") {
			t.Errorf("expected ExecuteArgs(run missing) stderr to contain 'Error:', got %q", execMissingErr)
		}

		// 4. Successful ExecuteArgs returns 0.
		listOut, listErr, codeList := captureExecuteArgs(t, []string{"run"})
		if codeList != 0 {
			t.Errorf("ExecuteArgs(run) = %d, want 0 (stderr: %q)", codeList, listErr)
		}
		if !strings.Contains(listOut, "Available scripts:") {
			t.Errorf("expected ExecuteArgs(run) stdout to contain 'Available scripts:', got %q", listOut)
		}
	})
}

func TestXCommand(t *testing.T) {
	t.Run("0 args fails arg validation", func(t *testing.T) {
		n1Home := filepath.Join(t.TempDir(), "n1-home")
		isolateFullCLIEnv(t, n1Home, "http://127.0.0.1:1", "http://127.0.0.1:1")

		_, _, err := executeCmd(cli.Options{WorkDir: t.TempDir()}, "x")
		if err == nil {
			t.Fatal("expected n1 x with 0 args to fail arg validation, got nil")
		}
	})

	t.Run("passes --flag and --help cleanly without Cobra intercepting and executes package binary", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("POSIX shell fake CLI scripts require Unix")
		}

		reg := newCLIMockNPMRegistry(t, map[string]cliMockPkgEntry{
			"flag-cli": {
				DistTags: map[string]string{"latest": "1.0.0"},
				Versions: map[string]cliMockPkgVersion{
					"1.0.0": {
						Version: "1.0.0",
						Bin:     map[string]string{"flag-cli": "bin/flag-cli"},
						Files: map[string]string{
							"bin/flag-cli": fakeCLIShellScript("FLAG_CLI_1.0.0"),
						},
					},
				},
			},
			"no-bin-pkg": {
				DistTags: map[string]string{"latest": "1.0.0"},
				Versions: map[string]cliMockPkgVersion{
					"1.0.0": {Version: "1.0.0"},
				},
			},
		})

		n1Home := filepath.Join(t.TempDir(), "n1-home")
		isolateFullCLIEnv(t, n1Home, "http://127.0.0.1:1", reg.server.URL)
		seedInstalledNode(t, n1Home, "22.11.0")

		projDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(projDir, ".node-version"), []byte("22.11.0\n"), 0o644); err != nil {
			t.Fatalf("write .node-version: %v", err)
		}

		// Flags after package name must not be parsed by Cobra (SetInterspersed(false)).
		stdout, stderr, err := executeCmd(cli.Options{WorkDir: projDir}, "x", "flag-cli", "--flag", "arg")
		if err != nil {
			t.Fatalf("n1 x flag-cli --flag arg failed: %v (stderr: %q)", err, stderr)
		}
		if !strings.Contains(stderr, "Downloading 1 package(s)...") {
			t.Errorf("expected download progress on stderr for first uncached n1 x run, got %q", stderr)
		}
		want := "FLAG_CLI_1.0.0|NODE=v22.11.0|ARGS=--flag arg\n"
		if stdout != want {
			t.Errorf("n1 x flag-cli --flag arg stdout = %q, want %q", stdout, want)
		}

		// --help after package name must also be forwarded to the binary, not intercepted by Cobra.
		helpOut, helpErr, err := executeCmd(cli.Options{WorkDir: projDir}, "x", "flag-cli", "--help", "--unknown-flag")
		if err != nil {
			t.Fatalf("n1 x flag-cli --help --unknown-flag failed: %v (stderr: %q)", err, helpErr)
		}
		if helpErr != "" {
			t.Errorf("expected empty stderr, got %q", helpErr)
		}
		wantHelp := "FLAG_CLI_1.0.0|NODE=v22.11.0|ARGS=--help --unknown-flag\n"
		if helpOut != wantHelp {
			t.Errorf("n1 x flag-cli --help --unknown-flag stdout = %q, want %q", helpOut, wantHelp)
		}

		// Non-zero exit code returns *runner.ExitCodeError with exact code.
		_, exitStderr, err := executeCmd(cli.Options{WorkDir: projDir}, "x", "flag-cli", "--stderr=flag-cli err", "--exit=17")
		if err == nil {
			t.Fatal("expected non-zero exit from n1 x flag-cli --exit=17, got nil")
		}
		var exitErr *runner.ExitCodeError
		if !errors.As(err, &exitErr) || exitErr.Code != 17 {
			t.Errorf("expected *runner.ExitCodeError{Code: 17}, got %T: %v", err, err)
		}
		if exitStderr != "flag-cli err\n" {
			t.Errorf("stderr = %q, want %q", exitStderr, "flag-cli err\n")
		}

		// Package without any bin returns runner.ErrBinNotFound.
		_, _, err = executeCmd(cli.Options{WorkDir: projDir}, "x", "no-bin-pkg")
		if err == nil {
			t.Fatal("expected n1 x no-bin-pkg to fail, got nil")
		}
		if !errors.Is(err, runner.ErrBinNotFound) {
			t.Errorf("expected error wrapping runner.ErrBinNotFound, got: %v", err)
		}
	})
}

func TestFullMVPBinaryE2E(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell fake node and CLI scripts require Unix")
	}

	binPath := buildN1Binary(t)
	mirror := newShimMockMirror(t)
	reg := newCLIMockNPMRegistry(t, map[string]cliMockPkgEntry{
		"my-cli": {
			DistTags: map[string]string{"latest": "1.2.0"},
			Versions: map[string]cliMockPkgVersion{
				"1.2.0": {
					Version:      "1.2.0",
					Dependencies: map[string]string{"my-helper": "^1.0.0"},
					Bin:          map[string]string{"my-cli": "bin/my-cli"},
					Files: map[string]string{
						"bin/my-cli": fakeCLIShellScript("MY_CLI_1.2.0"),
					},
				},
			},
		},
		"my-helper": {
			DistTags: map[string]string{"latest": "1.0.5"},
			Versions: map[string]cliMockPkgVersion{
				"1.0.5": {Version: "1.0.5"},
			},
		},
		"ephemeral-cli": {
			DistTags: map[string]string{"latest": "2.0.0"},
			Versions: map[string]cliMockPkgVersion{
				"1.0.0": {
					Version: "1.0.0",
					Bin:     map[string]string{"ephemeral-cli": "bin/ephemeral-cli"},
					Files: map[string]string{
						"bin/ephemeral-cli": fakeCLIShellScript("EPHEMERAL_CLI_1.0.0"),
					},
				},
				"2.0.0": {
					Version: "2.0.0",
					Bin:     map[string]string{"ephemeral-cli": "bin/ephemeral-cli"},
					Files: map[string]string{
						"bin/ephemeral-cli": fakeCLIShellScript("EPHEMERAL_CLI_2.0.0"),
					},
				},
			},
		},
	})

	n1Home := filepath.Join(t.TempDir(), "mvp-e2e-n1-home")
	isoHome := t.TempDir()
	workspaceDir := t.TempDir()
	const bashShell = "/bin/bash"

	// 1. `n1 setup --no-modify-path` -> initializes N1_HOME and installs node & n1x shims.
	setupOut, setupErr, setupCode := runBinaryWithEndpoints(
		t, binPath, workspaceDir, n1Home, isoHome, bashShell, mirror.server.URL, reg.server.URL,
		"setup", "--no-modify-path",
	)
	if setupCode != 0 {
		t.Fatalf("n1 setup --no-modify-path exit code = %d, want 0 (stderr: %q)", setupCode, setupErr)
	}
	if setupErr != "" {
		t.Errorf("expected empty stderr for n1 setup, got %q", setupErr)
	}
	assertN1HomeDirs(t, n1Home)
	binDir := filepath.Join(n1Home, "bin")
	assertShimsInstalled(t, binDir, binPath)
	if !strings.Contains(setupOut, fmt.Sprintf("Installed shims in %s: node, n1x", binDir)) {
		t.Errorf("expected setup stdout to mention installed shims; got:\n%s", setupOut)
	}

	nodeShim := filepath.Join(binDir, shimBinaryName("node"))
	n1xShim := filepath.Join(binDir, shimBinaryName("n1x"))

	// 2. `n1 init my-app` -> creates my-app/package.json.
	initOut, initErr, initCode := runBinaryWithEndpoints(
		t, binPath, workspaceDir, n1Home, isoHome, bashShell, mirror.server.URL, reg.server.URL,
		"init", "my-app",
	)
	if initCode != 0 {
		t.Fatalf("n1 init my-app exit code = %d, want 0 (stderr: %q)", initCode, initErr)
	}
	if initErr != "" {
		t.Errorf("expected empty stderr for n1 init my-app, got %q", initErr)
	}
	if !strings.Contains(initOut, "my-app") {
		t.Errorf("expected init stdout to mention my-app; got:\n%s", initOut)
	}
	appDir := filepath.Join(workspaceDir, "my-app")
	assertDirExists(t, appDir)

	// 3. `n1 node use 22.11.0` -> installs Node.js v22.11.0 and writes .node-version.
	useOut, useErr, useCode := runBinaryWithEndpoints(
		t, binPath, appDir, n1Home, isoHome, bashShell, mirror.server.URL, reg.server.URL,
		"node", "use", "22.11.0",
	)
	if useCode != 0 {
		t.Fatalf("n1 node use 22.11.0 exit code = %d, want 0 (stderr: %q)", useCode, useErr)
	}
	assertDownloadProgressStderr(t, useErr, "22.11.0")
	if !strings.Contains(useOut, "v22.11.0") {
		t.Errorf("expected n1 node use stdout to mention v22.11.0; got:\n%s", useOut)
	}
	rawNV, err := os.ReadFile(filepath.Join(appDir, ".node-version"))
	if err != nil {
		t.Fatalf("read .node-version: %v", err)
	}
	if string(rawNV) != "22.11.0\n" {
		t.Errorf(".node-version = %q, want %q", string(rawNV), "22.11.0\n")
	}

	// 4. `n1 add my-cli` -> updates package.json, n1.lock, node_modules, and .bin/my-cli.
	addOut, addErr, addCode := runBinaryWithEndpoints(
		t, binPath, appDir, n1Home, isoHome, bashShell, mirror.server.URL, reg.server.URL,
		"add", "my-cli",
	)
	if addCode != 0 {
		t.Fatalf("n1 add my-cli exit code = %d, want 0 (stderr: %q)", addCode, addErr)
	}
	if !strings.Contains(addOut, "my-cli@^1.2.0") {
		t.Errorf("expected n1 add stdout to mention my-cli@^1.2.0; got:\n%s", addOut)
	}
	assertDirExists(t, filepath.Join(appDir, "node_modules", "my-cli"))
	assertDirExists(t, filepath.Join(appDir, "node_modules", "my-helper"))
	if _, err := os.Lstat(filepath.Join(appDir, "node_modules", ".bin", "my-cli")); err != nil {
		t.Fatalf("expected node_modules/.bin/my-cli to exist: %v", err)
	}

	// 5. Add package.json scripts calling `my-cli` + `node -v` and a failing script.
	pkg, err := project.ReadPackageJSON(appDir)
	if err != nil {
		t.Fatalf("ReadPackageJSON: %v", err)
	}
	pkg.Scripts = map[string]string{
		"check": `sh -c 'printf "SCRIPT_NODE=%s\n" "$(node -v)"; my-cli "$@"' --`,
		"fail9": "printf 'script-boom\\n' >&2; exit 9",
	}
	if err := project.WritePackageJSON(appDir, pkg); err != nil {
		t.Fatalf("WritePackageJSON with scripts: %v", err)
	}

	// Verify `n1 run` lists scripts in sorted order.
	listRunOut, listRunErr, listRunCode := runBinaryWithEndpoints(
		t, binPath, appDir, n1Home, isoHome, bashShell, mirror.server.URL, reg.server.URL,
		"run",
	)
	if listRunCode != 0 {
		t.Fatalf("n1 run exit code = %d, want 0 (stderr: %q)", listRunCode, listRunErr)
	}
	if listRunErr != "" {
		t.Errorf("expected empty stderr for n1 run, got %q", listRunErr)
	}
	if !strings.Contains(listRunOut, "Available scripts:\n  check:") || !strings.Contains(listRunOut, "\n  fail9:") {
		t.Errorf("unexpected n1 run script listing:\n%s", listRunOut)
	}

	// 6. Run `n1 run check -- --hello` (and `n1 run check --hello`) -> verify output.
	wantCheckOut := "SCRIPT_NODE=v22.11.0\nMY_CLI_1.2.0|NODE=v22.11.0|ARGS=--hello\n"
	for _, runArgs := range [][]string{
		{"run", "check", "--", "--hello"},
		{"run", "check", "--hello"},
	} {
		checkOut, checkErr, checkCode := runBinaryWithEndpoints(
			t, binPath, appDir, n1Home, isoHome, bashShell, mirror.server.URL, reg.server.URL,
			runArgs...,
		)
		if checkCode != 0 {
			t.Fatalf("n1 %v exit code = %d, want 0 (stderr: %q)", runArgs, checkCode, checkErr)
		}
		if checkErr != "" {
			t.Errorf("expected empty stderr for n1 %v, got %q", runArgs, checkErr)
		}
		if checkOut != wantCheckOut {
			t.Errorf("n1 %v stdout =\n%q\nwant:\n%q", runArgs, checkOut, wantCheckOut)
		}
	}

	// 7. Run `<N1_HOME>/bin/node -v` -> resolves pinned v22.11.0 via node shim.
	nodeOut, nodeErr, nodeCode := runBinaryWithEndpoints(
		t, nodeShim, appDir, n1Home, isoHome, bashShell, mirror.server.URL, reg.server.URL,
		"-v",
	)
	if nodeCode != 0 {
		t.Fatalf("node shim -v exit code = %d, want 0 (stderr: %q)", nodeCode, nodeErr)
	}
	if nodeErr != "" {
		t.Errorf("expected empty stderr for cached node shim -v, got %q", nodeErr)
	}
	if nodeOut != "v22.11.0\n" {
		t.Errorf("node shim -v stdout = %q, want %q", nodeOut, "v22.11.0\n")
	}

	// 8. Run `<N1_HOME>/bin/n1x my-cli local-arg` -> local node_modules/.bin priority (0 registry hits, no x cache).
	reg.resetCounts()
	localXOut, localXErr, localXCode := runBinaryWithEndpoints(
		t, n1xShim, appDir, n1Home, isoHome, bashShell, mirror.server.URL, reg.server.URL,
		"my-cli", "local-arg",
	)
	if localXCode != 0 {
		t.Fatalf("n1x my-cli local-arg exit code = %d, want 0 (stderr: %q)", localXCode, localXErr)
	}
	if localXErr != "" {
		t.Errorf("expected empty stderr for n1x my-cli local-arg, got %q", localXErr)
	}
	wantLocalXOut := "MY_CLI_1.2.0|NODE=v22.11.0|ARGS=local-arg\n"
	if localXOut != wantLocalXOut {
		t.Errorf("n1x my-cli local-arg stdout = %q, want %q", localXOut, wantLocalXOut)
	}
	if reg.metaHits.Load() != 0 || reg.tarballHits.Load() != 0 {
		t.Errorf("expected 0 registry hits for local bin priority, got meta=%d tarball=%d", reg.metaHits.Load(), reg.tarballHits.Load())
	}
	if _, statErr := os.Stat(filepath.Join(n1Home, "cache", "x", "my-cli@1.2.0")); !errors.Is(statErr, os.ErrNotExist) {
		t.Errorf("expected local bin execution not to create x cache for my-cli@1.2.0, stat err: %v", statErr)
	}

	// 9. Run `<N1_HOME>/bin/n1x ephemeral-cli@1.0.0 remote-arg` -> ephemeral cache execution of pinned 1.0.0 (not latest 2.0.0).
	reg.resetCounts()
	ephOut, ephErr, ephCode := runBinaryWithEndpoints(
		t, n1xShim, appDir, n1Home, isoHome, bashShell, mirror.server.URL, reg.server.URL,
		"ephemeral-cli@1.0.0", "remote-arg",
	)
	if ephCode != 0 {
		t.Fatalf("n1x ephemeral-cli@1.0.0 remote-arg exit code = %d, want 0 (stderr: %q)", ephCode, ephErr)
	}
	if !strings.Contains(ephErr, "Downloading 1 package(s)...") {
		t.Errorf("expected download progress on stderr for first uncached n1x ephemeral-cli@1.0.0, got %q", ephErr)
	}
	wantEphOut := "EPHEMERAL_CLI_1.0.0|NODE=v22.11.0|ARGS=remote-arg\n"
	if ephOut != wantEphOut {
		t.Errorf("n1x ephemeral-cli@1.0.0 stdout = %q, want %q", ephOut, wantEphOut)
	}
	readyMarker := filepath.Join(n1Home, "cache", "x", "ephemeral-cli@1.0.0", ".n1x-ready.v2")
	if _, err := os.Stat(readyMarker); err != nil {
		t.Errorf("expected ephemeral x cache ready marker %s to exist: %v", readyMarker, err)
	}

	// Second ephemeral execution reuses cached environment with 0 tarball hits.
	reg.resetCounts()
	ephCachedOut, ephCachedErr, ephCachedCode := runBinaryWithEndpoints(
		t, n1xShim, appDir, n1Home, isoHome, bashShell, mirror.server.URL, reg.server.URL,
		"ephemeral-cli@1.0.0", "--flag", "cached-arg",
	)
	if ephCachedCode != 0 {
		t.Fatalf("cached n1x ephemeral-cli@1.0.0 exit code = %d, want 0 (stderr: %q)", ephCachedCode, ephCachedErr)
	}
	if ephCachedErr != "" {
		t.Errorf("expected empty stderr for cached n1x ephemeral-cli@1.0.0, got %q", ephCachedErr)
	}
	wantEphCachedOut := "EPHEMERAL_CLI_1.0.0|NODE=v22.11.0|ARGS=--flag cached-arg\n"
	if ephCachedOut != wantEphCachedOut {
		t.Errorf("cached n1x ephemeral-cli@1.0.0 stdout = %q, want %q", ephCachedOut, wantEphCachedOut)
	}
	if hits := reg.tarballHits.Load(); hits != 0 {
		t.Errorf("expected 0 tarball HTTP hits on cached ephemeral-cli@1.0.0 run, got %d", hits)
	}

	// 10. Non-zero exit code passthrough (exit 9) with clean stderr across `n1 run` and `n1x` (local + ephemeral).
	_, runFailErr, runFailCode := runBinaryWithEndpoints(
		t, binPath, appDir, n1Home, isoHome, bashShell, mirror.server.URL, reg.server.URL,
		"run", "fail9",
	)
	if runFailCode != 9 {
		t.Fatalf("n1 run fail9 exit code = %d, want 9 (stderr: %q)", runFailCode, runFailErr)
	}
	if runFailErr != "script-boom\n" {
		t.Errorf("n1 run fail9 stderr = %q, want %q", runFailErr, "script-boom\n")
	}
	if strings.Contains(runFailErr, "Error:") || strings.Contains(runFailErr, "exit status") {
		t.Errorf("expected clean stderr without Error/exit status wrapper for n1 run fail9, got %q", runFailErr)
	}

	_, xSilentErr, xSilentCode := runBinaryWithEndpoints(
		t, n1xShim, appDir, n1Home, isoHome, bashShell, mirror.server.URL, reg.server.URL,
		"my-cli", "--exit=9",
	)
	if xSilentCode != 9 {
		t.Fatalf("n1x my-cli --exit=9 exit code = %d, want 9 (stderr: %q)", xSilentCode, xSilentErr)
	}
	if xSilentErr != "" {
		t.Errorf("expected completely empty stderr for silent exit 9 via n1x, got %q", xSilentErr)
	}

	_, xEphFailErr, xEphFailCode := runBinaryWithEndpoints(
		t, n1xShim, appDir, n1Home, isoHome, bashShell, mirror.server.URL, reg.server.URL,
		"ephemeral-cli@1.0.0", "--stderr=ephemeral-boom", "--exit=9",
	)
	if xEphFailCode != 9 {
		t.Fatalf("n1x ephemeral-cli@1.0.0 --exit=9 exit code = %d, want 9 (stderr: %q)", xEphFailCode, xEphFailErr)
	}
	if xEphFailErr != "ephemeral-boom\n" {
		t.Errorf("n1x ephemeral-cli@1.0.0 --exit=9 stderr = %q, want %q", xEphFailErr, "ephemeral-boom\n")
	}
	if strings.Contains(xEphFailErr, "Error:") || strings.Contains(xEphFailErr, "exit status") {
		t.Errorf("expected clean stderr without Error/exit status wrapper for n1x ephemeral-cli@1.0.0, got %q", xEphFailErr)
	}
}
