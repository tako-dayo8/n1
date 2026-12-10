package cli_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/tako-dayo8/n1/internal/cli"
	"github.com/tako-dayo8/n1/internal/lockfile"
	"github.com/tako-dayo8/n1/internal/project"
)

func TestPackageListCommand(t *testing.T) {
	t.Run("empty dependencies prints Dependencies (none)", func(t *testing.T) {
		workDir := t.TempDir()
		if err := project.WritePackageJSON(workDir, &project.PackageJSON{
			Name:    "empty-app",
			Version: "1.0.0",
			Private: true,
		}); err != nil {
			t.Fatalf("write package.json: %v", err)
		}

		stdout, stderr, err := executeCmd(cli.Options{WorkDir: workDir}, "list")
		if err != nil {
			t.Fatalf("n1 list failed: %v (stderr: %q)", err, stderr)
		}
		if stderr != "" {
			t.Errorf("expected empty stderr, got %q", stderr)
		}
		want := "Dependencies:\n  (none)\n"
		if stdout != want {
			t.Errorf("n1 list output =\n%q\nwant:\n%q", stdout, want)
		}
	})

	t.Run("lists sorted dependencies and devDependencies with resolved versions from n1.lock and ls alias", func(t *testing.T) {
		workDir := t.TempDir()
		if err := project.WritePackageJSON(workDir, &project.PackageJSON{
			Name:    "demo-app",
			Version: "1.0.0",
			Dependencies: map[string]string{
				"lodash":  "^4.17.21",
				"express": "^4.21.0",
			},
			DevDependencies: map[string]string{
				"typescript":  "^5.7.0",
				"@types/node": "^22.0.0",
			},
		}); err != nil {
			t.Fatalf("write package.json: %v", err)
		}

		lf := &lockfile.Lockfile{
			LockfileVersion: lockfile.CurrentVersion,
			Root: lockfile.Root{
				Name: "demo-app",
				Dependencies: map[string]string{
					"express": "^4.21.0",
					"lodash":  "^4.17.21",
				},
				DevDependencies: map[string]string{
					"@types/node": "^22.0.0",
					"typescript":  "^5.7.0",
				},
				Resolved: map[string]string{
					"express":     "4.21.2",
					"lodash":      "4.17.21",
					"@types/node": "22.10.1",
					"typescript":  "5.7.2",
				},
			},
		}
		if err := lockfile.Write(workDir, lf); err != nil {
			t.Fatalf("write n1.lock: %v", err)
		}

		stdout, stderr, err := executeCmd(cli.Options{WorkDir: workDir}, "list")
		if err != nil {
			t.Fatalf("n1 list failed: %v (stderr: %q)", err, stderr)
		}
		if stderr != "" {
			t.Errorf("expected empty stderr, got %q", stderr)
		}

		want := "Dependencies:\n" +
			"  express ^4.21.0 -> 4.21.2\n" +
			"  lodash ^4.17.21 -> 4.17.21\n" +
			"\n" +
			"DevDependencies:\n" +
			"  @types/node ^22.0.0 -> 22.10.1\n" +
			"  typescript ^5.7.0 -> 5.7.2\n"
		if stdout != want {
			t.Errorf("n1 list output =\n%q\nwant:\n%q", stdout, want)
		}

		stdoutLS, stderrLS, err := executeCmd(cli.Options{WorkDir: workDir}, "ls")
		if err != nil {
			t.Fatalf("n1 ls failed: %v (stderr: %q)", err, stderrLS)
		}
		if stderrLS != "" {
			t.Errorf("expected empty stderr for n1 ls, got %q", stderrLS)
		}
		if stdoutLS != stdout {
			t.Errorf("n1 ls output =\n%q\ndiffers from n1 list:\n%q", stdoutLS, stdout)
		}
	})

	t.Run("marks dependencies as not installed when n1.lock is absent or incomplete", func(t *testing.T) {
		workDir := t.TempDir()
		if err := project.WritePackageJSON(workDir, &project.PackageJSON{
			Name:    "partial-app",
			Version: "1.0.0",
			Dependencies: map[string]string{
				"express": "^4.21.0",
				"lodash":  "^4.17.21",
			},
		}); err != nil {
			t.Fatalf("write package.json: %v", err)
		}

		// Without n1.lock
		stdoutNoLock, stderrNoLock, err := executeCmd(cli.Options{WorkDir: workDir}, "list")
		if err != nil {
			t.Fatalf("n1 list without lockfile failed: %v (stderr: %q)", err, stderrNoLock)
		}
		wantNoLock := "Dependencies:\n" +
			"  express ^4.21.0 (not installed)\n" +
			"  lodash ^4.17.21 (not installed)\n"
		if stdoutNoLock != wantNoLock {
			t.Errorf("n1 list without lockfile =\n%q\nwant:\n%q", stdoutNoLock, wantNoLock)
		}

		// With partial n1.lock
		lf := &lockfile.Lockfile{
			LockfileVersion: lockfile.CurrentVersion,
			Root: lockfile.Root{
				Name: "partial-app",
				Resolved: map[string]string{
					"express": "4.21.2",
				},
			},
		}
		if err := lockfile.Write(workDir, lf); err != nil {
			t.Fatalf("write n1.lock: %v", err)
		}

		stdoutPartial, stderrPartial, err := executeCmd(cli.Options{WorkDir: workDir}, "list")
		if err != nil {
			t.Fatalf("n1 list with partial lockfile failed: %v (stderr: %q)", err, stderrPartial)
		}
		wantPartial := "Dependencies:\n" +
			"  express ^4.21.0 -> 4.21.2\n" +
			"  lodash ^4.17.21 (not installed)\n"
		if stdoutPartial != wantPartial {
			t.Errorf("n1 list with partial lockfile =\n%q\nwant:\n%q", stdoutPartial, wantPartial)
		}
	})

	t.Run("devDependencies only omits empty Dependencies section and resolves from nested subdirectory", func(t *testing.T) {
		workDir := t.TempDir()
		if err := project.WritePackageJSON(workDir, &project.PackageJSON{
			Name:    "dev-only",
			Version: "1.0.0",
			DevDependencies: map[string]string{
				"vitest": "^2.0.0",
			},
		}); err != nil {
			t.Fatalf("write package.json: %v", err)
		}

		nestedDir := filepath.Join(workDir, "src", "components")
		if err := os.MkdirAll(nestedDir, 0o755); err != nil {
			t.Fatalf("mkdir nested: %v", err)
		}

		stdout, stderr, err := executeCmd(cli.Options{WorkDir: nestedDir}, "list")
		if err != nil {
			t.Fatalf("n1 list from nested dir failed: %v (stderr: %q)", err, stderr)
		}
		if stderr != "" {
			t.Errorf("expected empty stderr, got %q", stderr)
		}
		want := "DevDependencies:\n  vitest ^2.0.0 (not installed)\n"
		if stdout != want {
			t.Errorf("n1 list dev-only output =\n%q\nwant:\n%q", stdout, want)
		}
	})

	t.Run("errors when package.json is missing, lockfile is corrupted, or positional args are given", func(t *testing.T) {
		emptyDir := t.TempDir()
		if _, _, err := executeCmd(cli.Options{WorkDir: emptyDir}, "list"); err == nil {
			t.Fatal("expected error when package.json is missing, got nil")
		}

		badLockDir := t.TempDir()
		if err := project.WritePackageJSON(badLockDir, &project.PackageJSON{Name: "bad-lock"}); err != nil {
			t.Fatalf("write package.json: %v", err)
		}
		if err := os.WriteFile(filepath.Join(badLockDir, lockfile.LockfileName), []byte("not valid toml = [[["), 0o644); err != nil {
			t.Fatalf("write bad n1.lock: %v", err)
		}
		if _, _, err := executeCmd(cli.Options{WorkDir: badLockDir}, "list"); err == nil {
			t.Fatal("expected error when n1.lock is corrupted, got nil")
		}

		if _, _, err := executeCmd(cli.Options{WorkDir: badLockDir}, "list", "unexpected"); err == nil {
			t.Fatal("expected error for unexpected positional argument, got nil")
		}
	})
}
