package cli_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/tako-dayo8/n1/internal/cli"
	"github.com/tako-dayo8/n1/internal/config"
	"github.com/tako-dayo8/n1/internal/project"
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

func TestRootHelp(t *testing.T) {
	expectedSubcommands := []string{
		"setup",
		"use",
		"list",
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
	t.Run("creates N1_HOME layout and appends PATH to isolated bashrc", func(t *testing.T) {
		home := t.TempDir()
		n1Home := filepath.Join(t.TempDir(), "n1-home")
		t.Setenv("HOME", home)
		t.Setenv("SHELL", "/bin/bash")
		t.Setenv(config.EnvHome, n1Home)

		stdout, stderr, err := executeCmd(cli.Options{}, "setup")
		if err != nil {
			t.Fatalf("n1 setup failed: %v (stderr: %q)", err, stderr)
		}
		if stderr != "" {
			t.Errorf("expected empty stderr, got %q", stderr)
		}

		assertN1HomeDirs(t, n1Home)

		binDir := filepath.Join(n1Home, "bin")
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
		home := t.TempDir()
		n1Home := filepath.Join(t.TempDir(), "n1-home-idempotent")
		t.Setenv("HOME", home)
		t.Setenv("SHELL", "/bin/bash")
		t.Setenv(config.EnvHome, n1Home)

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

		secondContent, err := os.ReadFile(bashrcPath)
		if err != nil {
			t.Fatalf("read %s after second setup: %v", bashrcPath, err)
		}
		if !bytes.Equal(secondContent, firstContent) {
			t.Errorf("second n1 setup modified %s!\ngot:\n%s\nwant:\n%s", bashrcPath, string(secondContent), string(firstContent))
		}

		binDir := filepath.Join(n1Home, "bin")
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

	t.Run("--no-modify-path creates dirs and prints manual instructions without creating bashrc", func(t *testing.T) {
		home := t.TempDir()
		n1Home := filepath.Join(t.TempDir(), "n1-home-no-modify")
		t.Setenv("HOME", home)
		t.Setenv("SHELL", "/bin/bash")
		t.Setenv(config.EnvHome, n1Home)

		stdout, stderr, err := executeCmd(cli.Options{}, "setup", "--no-modify-path")
		if err != nil {
			t.Fatalf("n1 setup --no-modify-path failed: %v (stderr: %q)", err, stderr)
		}
		if stderr != "" {
			t.Errorf("expected empty stderr, got %q", stderr)
		}

		assertN1HomeDirs(t, n1Home)

		binDir := filepath.Join(n1Home, "bin")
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

		after, err := os.ReadFile(bashrcPath)
		if err != nil {
			t.Fatalf("read bashrc after --no-modify-path: %v", err)
		}
		if !bytes.Equal(after, sentinel) {
			t.Errorf("existing %s was modified!\ngot:\n%s\nwant:\n%s", bashrcPath, string(after), string(sentinel))
		}
	})

	t.Run("rejects unexpected positional args", func(t *testing.T) {
		home := t.TempDir()
		n1Home := filepath.Join(t.TempDir(), "n1-home-args")
		t.Setenv("HOME", home)
		t.Setenv("SHELL", "/bin/bash")
		t.Setenv(config.EnvHome, n1Home)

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

func TestStubCommands(t *testing.T) {
	cases := []struct {
		name string
		args []string
	}{
		{name: "use version", args: []string{"use", "22"}},
		{name: "use -g lts", args: []string{"use", "-g", "lts"}},
		{name: "use --global 20.10.0", args: []string{"use", "--global", "20.10.0"}},
		{name: "list", args: []string{"list"}},
		{name: "ls alias", args: []string{"ls"}},
		{name: "add pkg", args: []string{"add", "lodash"}},
		{name: "add -D pkg", args: []string{"add", "-D", "typescript"}},
		{name: "add --save-dev scoped pkg", args: []string{"add", "--save-dev", "@types/node"}},
		{name: "install", args: []string{"install"}},
		{name: "i alias", args: []string{"i"}},
		{name: "i --frozen-lockfile", args: []string{"i", "--frozen-lockfile"}},
		{name: "install --frozen-lockfile", args: []string{"install", "--frozen-lockfile"}},
		{name: "remove pkg", args: []string{"remove", "lodash"}},
		{name: "rm alias", args: []string{"rm", "lodash"}},
		{name: "run no args", args: []string{"run"}},
		{name: "run script with flag", args: []string{"run", "build", "--watch"}},
		{name: "run script with double dash", args: []string{"run", "build", "--", "--watch"}},
		{name: "x pkg args", args: []string{"x", "cowsay", "hello"}},
		{name: "x pkg with --help passthrough", args: []string{"x", "cowsay", "--help"}},
		{name: "x scoped pkg with version", args: []string{"x", "@biomejs/biome@1.9.0", "check"}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := executeCmd(cli.Options{}, tc.args...)
			if err == nil {
				t.Fatalf("expected error wrapping cli.ErrNotImplemented for %v, got nil", tc.args)
			}
			if !errors.Is(err, cli.ErrNotImplemented) {
				t.Errorf("for %v: expected error wrapping cli.ErrNotImplemented, got: %v", tc.args, err)
			}
		})
	}
}

func buildN1Binary(t *testing.T) string {
	t.Helper()
	binName := "n1"
	if runtime.GOOS == "windows" {
		binName += ".exe"
	}
	binPath := filepath.Join(t.TempDir(), binName)

	buildCmd := exec.Command("go", "build", "-o", binPath, "../../cmd/n1")
	out, err := buildCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("failed to build cmd/n1: %v\noutput:\n%s", err, string(out))
	}
	return binPath
}

func isolatedEnv(n1Home, home, shell string) []string {
	n1Prefix := config.EnvHome + "="
	base := os.Environ()
	env := make([]string, 0, len(base)+3)
	for _, kv := range base {
		if strings.HasPrefix(kv, n1Prefix) ||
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
	return env
}

func runBinary(t *testing.T, binPath, workDir, n1Home, home, shell string, args ...string) (string, string, int) {
	t.Helper()
	cmd := exec.Command(binPath, args...)
	if workDir != "" {
		cmd.Dir = workDir
	}
	cmd.Env = isolatedEnv(n1Home, home, shell)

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
		for _, sub := range []string{"setup", "use", "list", "init", "add", "install", "remove", "run", "x"} {
			if !strings.Contains(stdout, sub) {
				t.Errorf("expected --help output to contain %q; got:\n%s", sub, stdout)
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

	t.Run("stub command exits non-zero with error message on stderr", func(t *testing.T) {
		stubCases := [][]string{
			{"list"},
			{"use", "22"},
			{"add", "-D", "typescript"},
			{"i", "--frozen-lockfile"},
			{"rm", "lodash"},
			{"run", "build", "--watch"},
			{"x", "cowsay", "hello"},
		}
		for _, args := range stubCases {
			_, stderr, code := runBinary(t, binPath, "", n1Home, isoHome, bashShell, args...)
			if code == 0 {
				t.Errorf("n1 %v: expected non-zero exit code, got 0", args)
			}
			if strings.TrimSpace(stderr) == "" {
				t.Errorf("n1 %v: expected non-empty stderr error message", args)
			}
			if !strings.Contains(strings.ToLower(stderr), "not implemented") {
				t.Errorf("n1 %v: expected stderr to mention 'not implemented', got %q", args, stderr)
			}
		}
	})
}
