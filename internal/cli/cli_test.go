package cli_test

import (
	"bytes"
	"encoding/json"
	"errors"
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
	t.Run("creates N1_HOME layout and prints PATH guidance", func(t *testing.T) {
		n1Home := filepath.Join(t.TempDir(), "n1-home")
		t.Setenv(config.EnvHome, n1Home)

		stdout, stderr, err := executeCmd(cli.Options{}, "setup")
		if err != nil {
			t.Fatalf("n1 setup failed: %v (stderr: %q)", err, stderr)
		}
		if stderr != "" {
			t.Errorf("expected empty stderr, got %q", stderr)
		}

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

		binDir := filepath.Join(n1Home, "bin")
		if !strings.Contains(stdout, n1Home) {
			t.Errorf("expected setup output to contain N1_HOME %q; got:\n%s", n1Home, stdout)
		}
		if !strings.Contains(stdout, binDir) {
			t.Errorf("expected setup output to contain BinDir %q; got:\n%s", binDir, stdout)
		}
		if !strings.Contains(strings.ToUpper(stdout), "PATH") {
			t.Errorf("expected setup output to include PATH guidance; got:\n%s", stdout)
		}
	})

	t.Run("idempotent on repeated runs", func(t *testing.T) {
		n1Home := filepath.Join(t.TempDir(), "n1-home-idempotent")
		t.Setenv(config.EnvHome, n1Home)

		for i := range 2 {
			if _, _, err := executeCmd(cli.Options{}, "setup"); err != nil {
				t.Fatalf("n1 setup run %d failed: %v", i+1, err)
			}
		}
		assertDirExists(t, filepath.Join(n1Home, "bin"))
		assertDirExists(t, filepath.Join(n1Home, "tmp"))
	})

	t.Run("rejects unexpected positional args", func(t *testing.T) {
		n1Home := filepath.Join(t.TempDir(), "n1-home-args")
		t.Setenv(config.EnvHome, n1Home)

		_, _, err := executeCmd(cli.Options{}, "setup", "unexpected")
		if err == nil {
			t.Fatal("expected n1 setup with positional arg to return an error, got nil")
		}
		if _, statErr := os.Stat(n1Home); !errors.Is(statErr, os.ErrNotExist) {
			t.Errorf("expected N1_HOME %q not to be created on argument error, stat err: %v", n1Home, statErr)
		}
	})

	t.Run("returns error when N1_HOME path is blocked by regular file", func(t *testing.T) {
		blocker := filepath.Join(t.TempDir(), "not-a-dir")
		if err := os.WriteFile(blocker, []byte("file"), 0o644); err != nil {
			t.Fatalf("write blocker file: %v", err)
		}
		t.Setenv(config.EnvHome, blocker)

		_, _, err := executeCmd(cli.Options{}, "setup")
		if err == nil {
			t.Fatal("expected n1 setup to fail when N1_HOME is a regular file, got nil")
		}
	})
}

func TestInitCommand(t *testing.T) {
	cases := []struct {
		name    string
		dirName string
		args    []string
	}{
		{name: "init without flags", dirName: "My-First-App", args: []string{"init"}},
		{name: "init with -y", dirName: "short_flag_app", args: []string{"init", "-y"}},
		{name: "init with --yes", dirName: "Long Flag App", args: []string{"init", "--yes"}},
	}

	for _, tc := range cases {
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

	t.Run("rejects unexpected positional args", func(t *testing.T) {
		workDir := t.TempDir()
		_, _, err := executeCmd(cli.Options{WorkDir: workDir}, "init", "extra-arg")
		if err == nil {
			t.Fatal("expected n1 init with positional arg to fail, got nil")
		}
		if _, statErr := os.Stat(filepath.Join(workDir, project.PackageJSONFile)); !errors.Is(statErr, os.ErrNotExist) {
			t.Errorf("expected package.json not to be created on argument error, stat err: %v", statErr)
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

func envWithN1Home(n1Home string) []string {
	prefix := config.EnvHome + "="
	base := os.Environ()
	env := make([]string, 0, len(base)+1)
	for _, kv := range base {
		if strings.HasPrefix(kv, prefix) {
			continue
		}
		env = append(env, kv)
	}
	env = append(env, prefix+n1Home)
	return env
}

func runBinary(t *testing.T, binPath, workDir, n1Home string, args ...string) (string, string, int) {
	t.Helper()
	cmd := exec.Command(binPath, args...)
	if workDir != "" {
		cmd.Dir = workDir
	}
	cmd.Env = envWithN1Home(n1Home)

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

	t.Run("n1 --help exits 0", func(t *testing.T) {
		stdout, stderr, code := runBinary(t, binPath, "", n1Home, "--help")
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
		stdout, stderr, code := runBinary(t, binPath, "", n1Home, "--version")
		if code != 0 {
			t.Fatalf("exit code = %d, want 0 (stderr: %q)", code, stderr)
		}
		if !strings.Contains(stdout, cli.Version) {
			t.Errorf("expected --version output %q to contain %q", stdout, cli.Version)
		}
	})

	t.Run("n1 setup exits 0 and creates directory tree under N1_HOME", func(t *testing.T) {
		stdout, stderr, code := runBinary(t, binPath, "", n1Home, "setup")
		if code != 0 {
			t.Fatalf("exit code = %d, want 0 (stderr: %q)", code, stderr)
		}
		if stderr != "" {
			t.Errorf("expected empty stderr, got %q", stderr)
		}

		for _, rel := range []string{
			"",
			"bin",
			"toolchains",
			"cache",
			filepath.Join("cache", "metadata"),
			filepath.Join("cache", "store"),
			filepath.Join("cache", "x"),
			"tmp",
		} {
			assertDirExists(t, filepath.Join(n1Home, rel))
		}

		if !strings.Contains(stdout, n1Home) {
			t.Errorf("expected setup stdout to contain N1_HOME %q; got:\n%s", n1Home, stdout)
		}
		if !strings.Contains(stdout, filepath.Join(n1Home, "bin")) {
			t.Errorf("expected setup stdout to contain bin dir; got:\n%s", stdout)
		}
	})

	t.Run("n1 init -y creates package.json and second n1 init fails without overwriting", func(t *testing.T) {
		projDir := filepath.Join(t.TempDir(), "e2e-project")
		if err := os.MkdirAll(projDir, 0o755); err != nil {
			t.Fatalf("mkdir projDir: %v", err)
		}

		stdout, stderr, code := runBinary(t, binPath, projDir, n1Home, "init", "-y")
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
		_, stderr2, code2 := runBinary(t, binPath, projDir, n1Home, "init")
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
			_, stderr, code := runBinary(t, binPath, "", n1Home, args...)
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
