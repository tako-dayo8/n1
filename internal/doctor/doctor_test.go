package doctor_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tako-dayo8/n1/internal/config"
	"github.com/tako-dayo8/n1/internal/doctor"
	"github.com/tako-dayo8/n1/internal/lockfile"
	"github.com/tako-dayo8/n1/internal/project"
	"github.com/tako-dayo8/n1/internal/shim"
	"github.com/tako-dayo8/n1/internal/toolchain"
)

type testEnv struct {
	cfg     *config.Config
	exePath string
	workDir string
	runner  *doctor.Runner
}

func newHealthyEnv(t *testing.T) *testEnv {
	t.Helper()

	base := t.TempDir()
	home := filepath.Join(base, "n1-home")
	workDir := filepath.Join(base, "workspace")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatalf("mkdir workDir: %v", err)
	}

	cfg := &config.Config{
		Home:       home,
		NodeMirror: "http://127.0.0.1:0",
		Registry:   "http://127.0.0.1:0",
	}
	if err := cfg.EnsureDirs(); err != nil {
		t.Fatalf("EnsureDirs: %v", err)
	}

	exeName := "n1"
	if runtime.GOOS == "windows" {
		exeName = "n1.exe"
	}
	exePath := filepath.Join(cfg.BinDir(), exeName)
	writeFile(t, exePath, []byte("fake-n1-binary-v0.3.0"), 0o755)

	if _, err := shim.InstallShims(cfg.BinDir(), exePath); err != nil {
		t.Fatalf("InstallShims: %v", err)
	}

	plat := toolchain.CurrentPlatform()
	installFakeNode(t, cfg, plat, "22.11.0", true, true)
	writeFile(t, cfg.DefaultVersionFile(), []byte("22.11.0\n"), 0o644)

	binDir := cfg.BinDir()
	runner := doctor.NewRunner(cfg)
	runner.Platform = plat
	runner.PathEnv = func() string {
		return binDir + string(os.PathListSeparator) + "/usr/bin"
	}
	runner.LookPath = func(file string) (string, error) {
		name := file
		if plat.GOOS == "windows" && !strings.HasSuffix(strings.ToLower(name), ".exe") {
			name += ".exe"
		}
		return filepath.Join(binDir, name), nil
	}

	return &testEnv{
		cfg:     cfg,
		exePath: exePath,
		workDir: workDir,
		runner:  runner,
	}
}

func (e *testEnv) opts() doctor.Options {
	return doctor.Options{
		WorkDir:        e.workDir,
		Version:        "0.3.0",
		ExecutablePath: e.exePath,
	}
}

func writeFile(t *testing.T, path string, data []byte, perm os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir parent for %s: %v", path, err)
	}
	if err := os.WriteFile(path, data, perm); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func installFakeNode(t *testing.T, cfg *config.Config, plat toolchain.Platform, version string, withNodeBin, withNPMCLI bool) string {
	t.Helper()
	distName, err := plat.DistDirName(version)
	if err != nil {
		t.Fatalf("DistDirName(%q): %v", version, err)
	}
	tcDir := filepath.Join(cfg.ToolchainsDir(), distName)
	if err := os.MkdirAll(tcDir, 0o755); err != nil {
		t.Fatalf("mkdir tcDir: %v", err)
	}
	if withNodeBin {
		writeFile(t, filepath.Join(tcDir, plat.NodeBinaryRelPath()), []byte("fake-node"), 0o755)
	}
	if withNPMCLI {
		npmRel, err := plat.BundledCLIRelPath("npm")
		if err != nil {
			t.Fatalf("BundledCLIRelPath: %v", err)
		}
		writeFile(t, filepath.Join(tcDir, npmRel), []byte("console.log('npm')"), 0o644)
	}
	return tcDir
}

func findCheck(t *testing.T, rep *doctor.Report, id string) doctor.CheckResult {
	t.Helper()
	for _, c := range rep.Checks {
		if c.ID == id {
			return c
		}
	}
	t.Fatalf("check %q not found in report: %+v", id, rep.Checks)
	return doctor.CheckResult{}
}

func assertSummaryMatches(t *testing.T, rep *doctor.Report) {
	t.Helper()
	var okC, fixedC, warnC, failC int
	for _, c := range rep.Checks {
		switch c.Status {
		case doctor.StatusOK:
			okC++
		case doctor.StatusFixed:
			fixedC++
		case doctor.StatusWarn:
			warnC++
		case doctor.StatusFail:
			failC++
		default:
			t.Errorf("unexpected status %q for check %q", c.Status, c.ID)
		}
	}
	if rep.OK != okC || rep.Fixed != fixedC || rep.Warn != warnC || rep.Fail != failC {
		t.Errorf("summary counts mismatch: got (ok=%d fixed=%d warn=%d fail=%d), want (%d %d %d %d)",
			rep.OK, rep.Fixed, rep.Warn, rep.Fail, okC, fixedC, warnC, failC)
	}
}

func TestRunnerValidationAndCanonicalOrder(t *testing.T) {
	t.Parallel()

	t.Run("nil runner and invalid config", func(t *testing.T) {
		t.Parallel()

		var nilRunner *doctor.Runner
		if _, err := nilRunner.Run(context.Background(), doctor.Options{}); err == nil {
			t.Fatal("expected error for nil runner")
		}

		r := &doctor.Runner{}
		if _, err := r.Run(context.Background(), doctor.Options{}); err == nil {
			t.Fatal("expected error for nil config")
		}

		r2 := doctor.NewRunner(&config.Config{Home: "   "})
		if _, err := r2.Run(context.Background(), doctor.Options{}); err == nil {
			t.Fatal("expected error for empty home")
		}
	})

	t.Run("healthy offline run order and counts", func(t *testing.T) {
		t.Parallel()

		env := newHealthyEnv(t)
		rep, err := env.runner.Run(nil, env.opts()) //nolint:staticcheck // intentionally verifying nil ctx handling
		if err != nil {
			t.Fatalf("Run: %v", err)
		}

		wantOrder := []string{"home", "path", "shims", "node", "global", "tmp", "project"}
		if len(rep.Checks) != len(wantOrder) {
			t.Fatalf("got %d checks, want %d", len(rep.Checks), len(wantOrder))
		}
		for i, wantID := range wantOrder {
			if rep.Checks[i].ID != wantID {
				t.Errorf("check[%d].ID = %q, want %q", i, rep.Checks[i].ID, wantID)
			}
			if rep.Checks[i].Status != doctor.StatusOK {
				t.Errorf("check %q status = %q (%s), want ok", wantID, rep.Checks[i].Status, rep.Checks[i].Message)
			}
		}
		assertSummaryMatches(t, rep)
		if rep.HasFailures() {
			t.Errorf("HasFailures() = true, want false")
		}
		if rep.Home != env.cfg.Home {
			t.Errorf("Report.Home = %q, want %q", rep.Home, env.cfg.Home)
		}
		if rep.Version != "0.3.0" {
			t.Errorf("Report.Version = %q, want %q", rep.Version, "0.3.0")
		}
	})
}

func TestCheckHome(t *testing.T) {
	t.Parallel()

	t.Run("healthy dirs -> ok", func(t *testing.T) {
		t.Parallel()
		env := newHealthyEnv(t)
		rep, err := env.runner.Run(context.Background(), env.opts())
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		got := findCheck(t, rep, "home")
		if got.Status != doctor.StatusOK {
			t.Fatalf("status = %q, want ok (msg: %s)", got.Status, got.Message)
		}
	})

	t.Run("missing dirs -> fail, --fix recreates -> fixed", func(t *testing.T) {
		t.Parallel()
		env := newHealthyEnv(t)
		if err := os.RemoveAll(env.cfg.StoreDir()); err != nil {
			t.Fatalf("remove store dir: %v", err)
		}
		if err := os.RemoveAll(env.cfg.TmpDir()); err != nil {
			t.Fatalf("remove tmp dir: %v", err)
		}

		rep, err := env.runner.Run(context.Background(), env.opts())
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		got := findCheck(t, rep, "home")
		if got.Status != doctor.StatusFail {
			t.Fatalf("status = %q, want fail (msg: %s)", got.Status, got.Message)
		}
		if !rep.HasFailures() {
			t.Errorf("expected HasFailures() == true")
		}

		fixOpts := env.opts()
		fixOpts.Fix = true
		repFixed, err := env.runner.Run(context.Background(), fixOpts)
		if err != nil {
			t.Fatalf("Run(--fix): %v", err)
		}
		gotFixed := findCheck(t, repFixed, "home")
		if gotFixed.Status != doctor.StatusFixed {
			t.Fatalf("status after --fix = %q, want fixed (msg: %s)", gotFixed.Status, gotFixed.Message)
		}
		for _, dir := range []string{env.cfg.StoreDir(), env.cfg.TmpDir()} {
			info, statErr := os.Stat(dir)
			if statErr != nil || !info.IsDir() {
				t.Errorf("expected recreated directory %s, err=%v", dir, statErr)
			}
		}

		// Subsequent run without --fix should now report ok.
		repAfter, err := env.runner.Run(context.Background(), env.opts())
		if err != nil {
			t.Fatalf("Run(after fix): %v", err)
		}
		if gotAfter := findCheck(t, repAfter, "home"); gotAfter.Status != doctor.StatusOK {
			t.Fatalf("status after follow-up = %q, want ok (msg: %s)", gotAfter.Status, gotAfter.Message)
		}
	})

	t.Run("file blocking required dir -> unfixable fail", func(t *testing.T) {
		t.Parallel()
		env := newHealthyEnv(t)
		if err := os.RemoveAll(env.cfg.TmpDir()); err != nil {
			t.Fatalf("remove tmp dir: %v", err)
		}
		writeFile(t, env.cfg.TmpDir(), []byte("blocking-file"), 0o644)

		rep, err := env.runner.Run(context.Background(), env.opts())
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		got := findCheck(t, rep, "home")
		if got.Status != doctor.StatusFail {
			t.Fatalf("status = %q, want fail (msg: %s)", got.Status, got.Message)
		}

		fixOpts := env.opts()
		fixOpts.Fix = true
		repFix, err := env.runner.Run(context.Background(), fixOpts)
		if err != nil {
			t.Fatalf("Run(--fix): %v", err)
		}
		gotFix := findCheck(t, repFix, "home")
		if gotFix.Status != doctor.StatusFail {
			t.Fatalf("status after --fix = %q, want fail (msg: %s)", gotFix.Status, gotFix.Message)
		}
		// Blocking file must not be silently deleted.
		data, readErr := os.ReadFile(env.cfg.TmpDir())
		if readErr != nil || string(data) != "blocking-file" {
			t.Errorf("blocking file unexpectedly altered: data=%q err=%v", string(data), readErr)
		}
	})

	t.Run("unwritable dir -> fail even with --fix", func(t *testing.T) {
		t.Parallel()
		if runtime.GOOS == "windows" || os.Geteuid() == 0 {
			t.Skip("chmod read-only test requires non-root Unix")
		}
		env := newHealthyEnv(t)
		storeDir := env.cfg.StoreDir()
		if err := os.Chmod(storeDir, 0o555); err != nil {
			t.Fatalf("chmod 0555: %v", err)
		}
		t.Cleanup(func() { _ = os.Chmod(storeDir, 0o755) })

		fixOpts := env.opts()
		fixOpts.Fix = true
		rep, err := env.runner.Run(context.Background(), fixOpts)
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		got := findCheck(t, rep, "home")
		if got.Status != doctor.StatusFail {
			t.Fatalf("status = %q, want fail (msg: %s)", got.Status, got.Message)
		}
	})
}

func TestCheckPath(t *testing.T) {
	t.Parallel()

	t.Run("BinDir missing from PATH -> warn", func(t *testing.T) {
		t.Parallel()
		env := newHealthyEnv(t)
		env.runner.PathEnv = func() string { return "/usr/local/bin:/usr/bin:/bin" }

		rep, err := env.runner.Run(context.Background(), env.opts())
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		got := findCheck(t, rep, "path")
		if got.Status != doctor.StatusWarn {
			t.Fatalf("status = %q, want warn (msg: %s)", got.Status, got.Message)
		}
		if !strings.Contains(got.Hint, "n1 setup") {
			t.Errorf("hint = %q, expected mention of n1 setup", got.Hint)
		}
	})

	t.Run("shadowed by another node and npm -> warn with conflicting path", func(t *testing.T) {
		t.Parallel()
		env := newHealthyEnv(t)
		binDir := env.cfg.BinDir()
		env.runner.PathEnv = func() string { return "/usr/local/bin" + string(os.PathListSeparator) + binDir }
		env.runner.LookPath = func(file string) (string, error) {
			switch file {
			case "node":
				return "/usr/local/bin/node", nil
			case "npm":
				return "/opt/nvm/versions/node/v20/bin/npm", nil
			default:
				return filepath.Join(binDir, file), nil
			}
		}

		rep, err := env.runner.Run(context.Background(), env.opts())
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		got := findCheck(t, rep, "path")
		if got.Status != doctor.StatusWarn {
			t.Fatalf("status = %q, want warn (msg: %s)", got.Status, got.Message)
		}
		if !strings.Contains(got.Message, "/usr/local/bin/node") {
			t.Errorf("message %q should include conflicting node path", got.Message)
		}
		if !strings.Contains(got.Message, "/opt/nvm/versions/node/v20/bin/npm") {
			t.Errorf("message %q should include conflicting npm path", got.Message)
		}
	})

	t.Run("BinDir first for all 4 tools -> ok", func(t *testing.T) {
		t.Parallel()
		env := newHealthyEnv(t)
		var lookedUp []string
		binDir := env.cfg.BinDir()
		env.runner.LookPath = func(file string) (string, error) {
			lookedUp = append(lookedUp, file)
			return filepath.Join(binDir, file), nil
		}

		rep, err := env.runner.Run(context.Background(), env.opts())
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		got := findCheck(t, rep, "path")
		if got.Status != doctor.StatusOK {
			t.Fatalf("status = %q, want ok (msg: %s)", got.Status, got.Message)
		}
		if len(lookedUp) != len(shim.ShimNames) {
			t.Errorf("looked up %v, want all %v", lookedUp, shim.ShimNames)
		}
	})

	t.Run("BinDir on PATH but shim not found via LookPath -> warn", func(t *testing.T) {
		t.Parallel()
		env := newHealthyEnv(t)
		binDir := env.cfg.BinDir()
		env.runner.LookPath = func(file string) (string, error) {
			if file == "npx" {
				return "", errors.New("executable file not found in $PATH")
			}
			return filepath.Join(binDir, file), nil
		}

		rep, err := env.runner.Run(context.Background(), env.opts())
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		got := findCheck(t, rep, "path")
		if got.Status != doctor.StatusWarn {
			t.Fatalf("status = %q, want warn (msg: %s)", got.Status, got.Message)
		}
		if !strings.Contains(got.Message, "npx") {
			t.Errorf("message %q should mention missing tool npx", got.Message)
		}
	})

	t.Run("Windows semicolon-delimited and case-insensitive PATH handling", func(t *testing.T) {
		t.Parallel()

		winCfg := &config.Config{Home: `C:\Users\Alice\.n1`}
		winPlat := toolchain.Platform{GOOS: "windows", GOARCH: "amd64"}
		workDir := t.TempDir()

		// 1. All 4 tools resolved case-insensitively with quotes & trailing slash -> ok
		rOK := doctor.NewRunner(winCfg)
		rOK.Platform = winPlat
		rOK.PathEnv = func() string {
			return `C:\Windows\System32;"c:\users\alice\.n1\bin\";D:\Tools`
		}
		rOK.LookPath = func(file string) (string, error) {
			return `c:\USERS\ALICE\.n1\BIN\` + file + `.exe`, nil
		}
		repOK, err := rOK.Run(context.Background(), doctor.Options{WorkDir: workDir})
		if err != nil {
			t.Fatalf("Run(win ok): %v", err)
		}
		if got := findCheck(t, repOK, "path"); got.Status != doctor.StatusOK {
			t.Fatalf("win path ok check: status = %q, want ok (msg: %s)", got.Status, got.Message)
		}

		// 2. Shadowed by Program Files Node -> warn with conflicting path
		rShadow := doctor.NewRunner(winCfg)
		rShadow.Platform = winPlat
		rShadow.PathEnv = func() string {
			return `C:\Program Files\nodejs;C:\Users\Alice\.n1\bin`
		}
		rShadow.LookPath = func(file string) (string, error) {
			if file == "node" {
				return `C:\Program Files\nodejs\node.exe`, nil
			}
			return `C:\Users\Alice\.n1\bin\` + file + `.exe`, nil
		}
		repShadow, err := rShadow.Run(context.Background(), doctor.Options{WorkDir: workDir})
		if err != nil {
			t.Fatalf("Run(win shadow): %v", err)
		}
		gotShadow := findCheck(t, repShadow, "path")
		if gotShadow.Status != doctor.StatusWarn {
			t.Fatalf("win path shadow check: status = %q, want warn (msg: %s)", gotShadow.Status, gotShadow.Message)
		}
		if !strings.Contains(gotShadow.Message, `C:\Program Files\nodejs\node.exe`) {
			t.Errorf("message %q should contain conflicting Windows node path", gotShadow.Message)
		}

		// 3. Missing from semicolon-delimited PATH -> warn
		rMiss := doctor.NewRunner(winCfg)
		rMiss.Platform = winPlat
		rMiss.PathEnv = func() string {
			return `C:\Windows\System32;C:\Program Files\nodejs`
		}
		repMiss, err := rMiss.Run(context.Background(), doctor.Options{WorkDir: workDir})
		if err != nil {
			t.Fatalf("Run(win missing): %v", err)
		}
		if got := findCheck(t, repMiss, "path"); got.Status != doctor.StatusWarn {
			t.Fatalf("win path missing check: status = %q, want warn (msg: %s)", got.Status, got.Message)
		}

		// 4. UNC path on Windows PATH -> ok
		uncCfg := &config.Config{Home: `\\fileserver\share\.n1`}
		rUNC := doctor.NewRunner(uncCfg)
		rUNC.Platform = winPlat
		rUNC.PathEnv = func() string {
			return `C:\Windows;\\FILESERVER\SHARE\.n1\BIN`
		}
		rUNC.LookPath = func(file string) (string, error) {
			return `\\fileserver\share\.n1\bin\` + file + `.exe`, nil
		}
		repUNC, err := rUNC.Run(context.Background(), doctor.Options{WorkDir: workDir})
		if err != nil {
			t.Fatalf("Run(win unc): %v", err)
		}
		if got := findCheck(t, repUNC, "path"); got.Status != doctor.StatusOK {
			t.Fatalf("win unc path check: status = %q, want ok (msg: %s)", got.Status, got.Message)
		}
	})
}

func TestCheckShims(t *testing.T) {
	t.Parallel()

	t.Run("all 4 shims valid -> ok", func(t *testing.T) {
		t.Parallel()
		env := newHealthyEnv(t)
		rep, err := env.runner.Run(context.Background(), env.opts())
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if got := findCheck(t, rep, "shims"); got.Status != doctor.StatusOK {
			t.Fatalf("status = %q, want ok (msg: %s)", got.Status, got.Message)
		}
	})

	t.Run("missing shim -> fail, --fix resyncs -> fixed", func(t *testing.T) {
		t.Parallel()
		env := newHealthyEnv(t)
		targetName := "npm"
		if runtime.GOOS == "windows" {
			targetName += ".exe"
		}
		if err := os.Remove(filepath.Join(env.cfg.BinDir(), targetName)); err != nil {
			t.Fatalf("remove npm shim: %v", err)
		}

		rep, err := env.runner.Run(context.Background(), env.opts())
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		got := findCheck(t, rep, "shims")
		if got.Status != doctor.StatusFail {
			t.Fatalf("status = %q, want fail (msg: %s)", got.Status, got.Message)
		}
		if !strings.Contains(got.Message, "npm") {
			t.Errorf("message %q should mention missing npm shim", got.Message)
		}

		fixOpts := env.opts()
		fixOpts.Fix = true
		repFix, err := env.runner.Run(context.Background(), fixOpts)
		if err != nil {
			t.Fatalf("Run(--fix): %v", err)
		}
		if gotFix := findCheck(t, repFix, "shims"); gotFix.Status != doctor.StatusFixed {
			t.Fatalf("status after --fix = %q, want fixed (msg: %s)", gotFix.Status, gotFix.Message)
		}

		repAfter, err := env.runner.Run(context.Background(), env.opts())
		if err != nil {
			t.Fatalf("Run(after): %v", err)
		}
		if gotAfter := findCheck(t, repAfter, "shims"); gotAfter.Status != doctor.StatusOK {
			t.Fatalf("status after resync = %q, want ok (msg: %s)", gotAfter.Status, gotAfter.Message)
		}
	})

	t.Run("broken and stale symlinks -> fail, --fix resyncs -> fixed", func(t *testing.T) {
		t.Parallel()
		if runtime.GOOS == "windows" {
			t.Skip("symlink shim test applies to Unix platforms")
		}

		env := newHealthyEnv(t)
		binDir := env.cfg.BinDir()

		// Replace "node" with broken symlink.
		nodeShim := filepath.Join(binDir, "node")
		if err := os.Remove(nodeShim); err != nil {
			t.Fatalf("remove node shim: %v", err)
		}
		if err := os.Symlink(filepath.Join(binDir, "nonexistent-n1"), nodeShim); err != nil {
			t.Fatalf("create broken symlink: %v", err)
		}

		// Replace "npx" with stale symlink pointing to a different binary.
		otherBin := filepath.Join(t.TempDir(), "old-n1")
		writeFile(t, otherBin, []byte("old-binary"), 0o755)
		npxShim := filepath.Join(binDir, "npx")
		if err := os.Remove(npxShim); err != nil {
			t.Fatalf("remove npx shim: %v", err)
		}
		if err := os.Symlink(otherBin, npxShim); err != nil {
			t.Fatalf("create stale symlink: %v", err)
		}

		rep, err := env.runner.Run(context.Background(), env.opts())
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		got := findCheck(t, rep, "shims")
		if got.Status != doctor.StatusFail {
			t.Fatalf("status = %q, want fail (msg: %s)", got.Status, got.Message)
		}
		if !strings.Contains(got.Message, "broken symlink") || !strings.Contains(got.Message, "different binary") {
			t.Errorf("message %q should report broken and stale symlinks", got.Message)
		}

		fixOpts := env.opts()
		fixOpts.Fix = true
		repFix, err := env.runner.Run(context.Background(), fixOpts)
		if err != nil {
			t.Fatalf("Run(--fix): %v", err)
		}
		if gotFix := findCheck(t, repFix, "shims"); gotFix.Status != doctor.StatusFixed {
			t.Fatalf("status after --fix = %q, want fixed (msg: %s)", gotFix.Status, gotFix.Message)
		}

		// Verify all 4 shims now resolve to env.exePath.
		exeInfo, err := os.Stat(env.exePath)
		if err != nil {
			t.Fatalf("stat exe: %v", err)
		}
		for _, name := range shim.ShimNames {
			info, statErr := os.Stat(filepath.Join(binDir, name))
			if statErr != nil {
				t.Fatalf("stat resynced shim %s: %v", name, statErr)
			}
			if !os.SameFile(info, exeInfo) {
				t.Errorf("shim %s does not point to exePath after --fix", name)
			}
		}
	})

	t.Run("Windows .exe copy matching vs mismatched SHA-256", func(t *testing.T) {
		t.Parallel()
		base := t.TempDir()
		cfg := &config.Config{Home: filepath.Join(base, "home")}
		if err := cfg.EnsureDirs(); err != nil {
			t.Fatalf("EnsureDirs: %v", err)
		}
		exeContent := []byte("windows-n1-exe-content")
		exePath := filepath.Join(cfg.BinDir(), "n1.exe")
		writeFile(t, exePath, exeContent, 0o755)
		for _, name := range shim.ShimNames {
			writeFile(t, filepath.Join(cfg.BinDir(), name+".exe"), exeContent, 0o755)
		}

		r := doctor.NewRunner(cfg)
		r.Platform = toolchain.Platform{GOOS: "windows", GOARCH: "amd64"}
		r.PathEnv = func() string { return cfg.BinDir() }
		r.LookPath = func(file string) (string, error) {
			return filepath.Join(cfg.BinDir(), file+".exe"), nil
		}

		rep, err := r.Run(context.Background(), doctor.Options{WorkDir: base, ExecutablePath: exePath})
		if err != nil {
			t.Fatalf("Run(win shims ok): %v", err)
		}
		if got := findCheck(t, rep, "shims"); got.Status != doctor.StatusOK {
			t.Fatalf("status = %q, want ok (msg: %s)", got.Status, got.Message)
		}

		// Corrupt one .exe copy to a different binary.
		writeFile(t, filepath.Join(cfg.BinDir(), "npm.exe"), []byte("stale-different-content"), 0o755)
		repBad, err := r.Run(context.Background(), doctor.Options{WorkDir: base, ExecutablePath: exePath})
		if err != nil {
			t.Fatalf("Run(win shims stale): %v", err)
		}
		if got := findCheck(t, repBad, "shims"); got.Status != doctor.StatusFail {
			t.Fatalf("status = %q, want fail (msg: %s)", got.Status, got.Message)
		}
	})

	t.Run("missing ExecutablePath target -> fail", func(t *testing.T) {
		t.Parallel()
		env := newHealthyEnv(t)
		opts := env.opts()
		opts.ExecutablePath = filepath.Join(t.TempDir(), "does-not-exist")
		rep, err := env.runner.Run(context.Background(), opts)
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if got := findCheck(t, rep, "shims"); got.Status != doctor.StatusFail {
			t.Fatalf("status = %q, want fail (msg: %s)", got.Status, got.Message)
		}
	})
}

func TestCheckNode(t *testing.T) {
	t.Parallel()

	t.Run("valid default-version + installed Node with bundled npm-cli.js -> ok", func(t *testing.T) {
		t.Parallel()
		env := newHealthyEnv(t)
		rep, err := env.runner.Run(context.Background(), env.opts())
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		got := findCheck(t, rep, "node")
		if got.Status != doctor.StatusOK {
			t.Fatalf("status = %q, want ok (msg: %s)", got.Status, got.Message)
		}
		if !strings.Contains(got.Message, "22.11.0") {
			t.Errorf("message %q should contain active version 22.11.0", got.Message)
		}
	})

	t.Run("invalid default-version -> fail", func(t *testing.T) {
		t.Parallel()

		cases := []struct {
			name    string
			content string
		}{
			{"malformed spec", "not-a-valid-version!!\n"},
			{"empty or comments only", "# just a comment\n   \n"},
			{"invalid lts codename", "lts/foo/bar\n"},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				env := newHealthyEnv(t)
				writeFile(t, env.cfg.DefaultVersionFile(), []byte(tc.content), 0o644)

				rep, err := env.runner.Run(context.Background(), env.opts())
				if err != nil {
					t.Fatalf("Run: %v", err)
				}
				if got := findCheck(t, rep, "node"); got.Status != doctor.StatusFail {
					t.Fatalf("status = %q, want fail (msg: %s)", got.Status, got.Message)
				}
			})
		}
	})

	t.Run("default-version is a directory -> fail", func(t *testing.T) {
		t.Parallel()
		env := newHealthyEnv(t)
		if err := os.Remove(env.cfg.DefaultVersionFile()); err != nil {
			t.Fatalf("remove default-version: %v", err)
		}
		if err := os.MkdirAll(env.cfg.DefaultVersionFile(), 0o755); err != nil {
			t.Fatalf("mkdir default-version: %v", err)
		}

		rep, err := env.runner.Run(context.Background(), env.opts())
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if got := findCheck(t, rep, "node"); got.Status != doctor.StatusFail {
			t.Fatalf("status = %q, want fail (msg: %s)", got.Status, got.Message)
		}
	})

	t.Run("uninstalled active version -> warn", func(t *testing.T) {
		t.Parallel()
		env := newHealthyEnv(t)
		writeFile(t, env.cfg.DefaultVersionFile(), []byte("24.0.0\n"), 0o644)

		rep, err := env.runner.Run(context.Background(), env.opts())
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		got := findCheck(t, rep, "node")
		if got.Status != doctor.StatusWarn {
			t.Fatalf("status = %q, want warn (msg: %s)", got.Status, got.Message)
		}
		if !strings.Contains(got.Message, "24.0.0") {
			t.Errorf("message %q should mention 24.0.0", got.Message)
		}
	})

	t.Run("no version configured (latest LTS fallback without index) -> warn", func(t *testing.T) {
		t.Parallel()
		env := newHealthyEnv(t)
		if err := os.Remove(env.cfg.DefaultVersionFile()); err != nil {
			t.Fatalf("remove default-version: %v", err)
		}

		rep, err := env.runner.Run(context.Background(), env.opts())
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		got := findCheck(t, rep, "node")
		if got.Status != doctor.StatusWarn {
			t.Fatalf("status = %q, want warn (msg: %s)", got.Status, got.Message)
		}
	})

	t.Run("missing NodeBin in installed toolchain -> fail", func(t *testing.T) {
		t.Parallel()
		env := newHealthyEnv(t)
		plat := toolchain.CurrentPlatform()
		installFakeNode(t, env.cfg, plat, "20.18.0", false, true)
		writeFile(t, env.cfg.DefaultVersionFile(), []byte("20.18.0\n"), 0o644)

		rep, err := env.runner.Run(context.Background(), env.opts())
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		got := findCheck(t, rep, "node")
		if got.Status != doctor.StatusFail {
			t.Fatalf("status = %q, want fail (msg: %s)", got.Status, got.Message)
		}
		if !strings.Contains(strings.ToLower(got.Message), "binary") {
			t.Errorf("message %q should explain missing node binary", got.Message)
		}
	})

	t.Run("missing bundled npm -> fail, Unix bin/npm fallback -> ok", func(t *testing.T) {
		t.Parallel()
		env := newHealthyEnv(t)
		plat := toolchain.CurrentPlatform()
		tcDir := installFakeNode(t, env.cfg, plat, "20.17.0", true, false)
		writeFile(t, env.cfg.DefaultVersionFile(), []byte("20.17.0\n"), 0o644)

		rep, err := env.runner.Run(context.Background(), env.opts())
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if got := findCheck(t, rep, "node"); got.Status != doctor.StatusFail {
			t.Fatalf("status without bundled npm = %q, want fail (msg: %s)", got.Status, got.Message)
		}

		if plat.GOOS != "windows" {
			writeFile(t, filepath.Join(tcDir, plat.BinDirRelPath(), "npm"), []byte("#!/bin/sh\n"), 0o755)
			repFallback, err := env.runner.Run(context.Background(), env.opts())
			if err != nil {
				t.Fatalf("Run(fallback): %v", err)
			}
			if got := findCheck(t, repFallback, "node"); got.Status != doctor.StatusOK {
				t.Fatalf("status with bin/npm fallback = %q, want ok (msg: %s)", got.Status, got.Message)
			}
		}
	})

	t.Run("partial version resolves offline from locally installed toolchains and .node-version", func(t *testing.T) {
		t.Parallel()
		env := newHealthyEnv(t)
		writeFile(t, filepath.Join(env.workDir, ".node-version"), []byte("22\n"), 0o644)

		rep, err := env.runner.Run(context.Background(), env.opts())
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		got := findCheck(t, rep, "node")
		if got.Status != doctor.StatusOK {
			t.Fatalf("status = %q, want ok (msg: %s)", got.Status, got.Message)
		}
		if !strings.Contains(got.Message, "22.11.0") || !strings.Contains(got.Message, ".node-version") {
			t.Errorf("message %q should reflect resolved 22.11.0 from .node-version", got.Message)
		}
	})

	t.Run("Windows toolchain layout -> ok", func(t *testing.T) {
		t.Parallel()
		base := t.TempDir()
		cfg := &config.Config{Home: filepath.Join(base, "home")}
		if err := cfg.EnsureDirs(); err != nil {
			t.Fatalf("EnsureDirs: %v", err)
		}
		winPlat := toolchain.Platform{GOOS: "windows", GOARCH: "amd64"}
		installFakeNode(t, cfg, winPlat, "22.11.0", true, true)
		writeFile(t, cfg.DefaultVersionFile(), []byte("22.11.0\n"), 0o644)

		r := doctor.NewRunner(cfg)
		r.Platform = winPlat
		rep, err := r.Run(context.Background(), doctor.Options{WorkDir: base})
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if got := findCheck(t, rep, "node"); got.Status != doctor.StatusOK {
			t.Fatalf("win node status = %q, want ok (msg: %s)", got.Status, got.Message)
		}
	})

	t.Run("cached node-index.json resolves lts offline", func(t *testing.T) {
		t.Parallel()
		env := newHealthyEnv(t)
		writeFile(t, env.cfg.DefaultVersionFile(), []byte("lts\n"), 0o644)
		writeFile(t, env.cfg.NodeIndexCacheFile(), []byte(`[{"version":"v22.11.0","lts":"Jod"}]`), 0o644)

		rep, err := env.runner.Run(context.Background(), env.opts())
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		got := findCheck(t, rep, "node")
		if got.Status != doctor.StatusOK {
			t.Fatalf("status = %q, want ok (msg: %s)", got.Status, got.Message)
		}
		if !strings.Contains(got.Message, "22.11.0") {
			t.Errorf("message %q should mention resolved LTS 22.11.0", got.Message)
		}
	})

	t.Run("invalid .node-version in workDir -> fail", func(t *testing.T) {
		t.Parallel()
		env := newHealthyEnv(t)
		writeFile(t, filepath.Join(env.workDir, ".node-version"), []byte("bad/version/spec\n"), 0o644)

		rep, err := env.runner.Run(context.Background(), env.opts())
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if got := findCheck(t, rep, "node"); got.Status != doctor.StatusFail {
			t.Fatalf("status = %q, want fail (msg: %s)", got.Status, got.Message)
		}
	})

	t.Run("broken symlink at default-version -> fail", func(t *testing.T) {
		t.Parallel()
		if runtime.GOOS == "windows" {
			t.Skip("unix symlink test")
		}
		env := newHealthyEnv(t)
		if err := os.Remove(env.cfg.DefaultVersionFile()); err != nil {
			t.Fatalf("remove default-version: %v", err)
		}
		if err := os.Symlink(filepath.Join(env.cfg.Home, "missing-target"), env.cfg.DefaultVersionFile()); err != nil {
			t.Fatalf("symlink default-version: %v", err)
		}

		rep, err := env.runner.Run(context.Background(), env.opts())
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		got := findCheck(t, rep, "node")
		if got.Status != doctor.StatusFail {
			t.Fatalf("status = %q, want fail (msg: %s)", got.Status, got.Message)
		}
		if !strings.Contains(got.Message, "broken symlink") {
			t.Errorf("message %q should mention broken symlink", got.Message)
		}
	})
}

func TestCheckGlobal(t *testing.T) {
	t.Parallel()

	writeGlobalManifest := func(t *testing.T, cfg *config.Config, content string) {
		t.Helper()
		writeFile(t, cfg.GlobalManifestFile(), []byte(content), 0o644)
	}

	setupUnixGlobalPkg := func(t *testing.T, cfg *config.Config, pkgName, cmd string, createExposed bool) (pkgDir, stagedBin, exposedBin string) {
		t.Helper()
		pkgDir = filepath.Join(cfg.GlobalPackagesDir(), config.EncodePackageName(pkgName))
		stagedBin = filepath.Join(pkgDir, "node_modules", ".bin", cmd)
		writeFile(t, stagedBin, []byte("#!/bin/sh\necho ok\n"), 0o755)
		exposedBin = filepath.Join(cfg.BinDir(), cmd)
		if createExposed {
			rel, err := filepath.Rel(cfg.BinDir(), stagedBin)
			if err != nil {
				t.Fatalf("filepath.Rel: %v", err)
			}
			if err := os.Symlink(rel, exposedBin); err != nil {
				t.Fatalf("symlink exposed bin: %v", err)
			}
		}
		return pkgDir, stagedBin, exposedBin
	}

	t.Run("no global packages -> ok", func(t *testing.T) {
		t.Parallel()
		env := newHealthyEnv(t)
		rep, err := env.runner.Run(context.Background(), env.opts())
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if got := findCheck(t, rep, "global"); got.Status != doctor.StatusOK {
			t.Fatalf("status = %q, want ok (msg: %s)", got.Status, got.Message)
		}
	})

	t.Run("valid manifest, isolated dirs, and exposed bins -> ok", func(t *testing.T) {
		t.Parallel()
		if runtime.GOOS == "windows" {
			t.Skip("unix symlink global bin test")
		}
		env := newHealthyEnv(t)
		setupUnixGlobalPkg(t, env.cfg, "tsx", "tsx", true)
		setupUnixGlobalPkg(t, env.cfg, "@biomejs/biome", "biome", true)
		writeGlobalManifest(t, env.cfg, `manifest_version = 1

[[packages]]
name = "tsx"
spec = "tsx"
version = "4.19.0"
bins = ["tsx"]

[[packages]]
name = "@biomejs/biome"
spec = "@biomejs/biome"
version = "1.9.4"
bins = ["biome"]
`)

		rep, err := env.runner.Run(context.Background(), env.opts())
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		got := findCheck(t, rep, "global")
		if got.Status != doctor.StatusOK {
			t.Fatalf("status = %q, want ok (msg: %s)", got.Status, got.Message)
		}
		if !strings.Contains(got.Message, "2 global packages") {
			t.Errorf("message %q should mention 2 global packages", got.Message)
		}
	})

	t.Run("missing or broken exposed bin pointing to valid isolated dir -> fixed under --fix", func(t *testing.T) {
		t.Parallel()
		if runtime.GOOS == "windows" {
			t.Skip("unix symlink global bin test")
		}
		env := newHealthyEnv(t)
		_, stagedA, exposedA := setupUnixGlobalPkg(t, env.cfg, "tool-a", "toola", false) // missing exposed bin
		_, stagedB, exposedB := setupUnixGlobalPkg(t, env.cfg, "tool-b", "toolb", false)
		// Create broken symlink for toolb.
		if err := os.Symlink("../global/packages/tool-b/node_modules/.bin/deleted", exposedB); err != nil {
			t.Fatalf("create broken global symlink: %v", err)
		}

		writeGlobalManifest(t, env.cfg, `manifest_version = 1

[[packages]]
name = "tool-a"
spec = "tool-a"
version = "1.0.0"
bins = ["toola"]

[[packages]]
name = "tool-b"
spec = "tool-b"
version = "1.0.0"
bins = ["toolb"]
`)

		// Without --fix: warn.
		rep, err := env.runner.Run(context.Background(), env.opts())
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if got := findCheck(t, rep, "global"); got.Status != doctor.StatusWarn {
			t.Fatalf("status without --fix = %q, want warn (msg: %s)", got.Status, got.Message)
		}

		// With --fix: fixed.
		fixOpts := env.opts()
		fixOpts.Fix = true
		repFix, err := env.runner.Run(context.Background(), fixOpts)
		if err != nil {
			t.Fatalf("Run(--fix): %v", err)
		}
		if gotFix := findCheck(t, repFix, "global"); gotFix.Status != doctor.StatusFixed {
			t.Fatalf("status with --fix = %q, want fixed (msg: %s)", gotFix.Status, gotFix.Message)
		}

		// Verify both exposed bins now resolve to their staged targets.
		for _, pair := range [][2]string{{exposedA, stagedA}, {exposedB, stagedB}} {
			expInfo, err := os.Stat(pair[0])
			if err != nil {
				t.Fatalf("stat %s: %v", pair[0], err)
			}
			stgInfo, err := os.Stat(pair[1])
			if err != nil {
				t.Fatalf("stat %s: %v", pair[1], err)
			}
			if !os.SameFile(expInfo, stgInfo) {
				t.Errorf("%s does not point to %s after --fix", pair[0], pair[1])
			}
		}

		// Follow-up without --fix -> ok.
		repAfter, err := env.runner.Run(context.Background(), env.opts())
		if err != nil {
			t.Fatalf("Run(after): %v", err)
		}
		if got := findCheck(t, repAfter, "global"); got.Status != doctor.StatusOK {
			t.Fatalf("status after fix = %q, want ok (msg: %s)", got.Status, got.Message)
		}
	})

	t.Run("unrelated valid symlink or regular file conflict -> NOT overwritten by --fix", func(t *testing.T) {
		t.Parallel()
		if runtime.GOOS == "windows" {
			t.Skip("unix symlink global conflict test")
		}
		env := newHealthyEnv(t)
		_, _, exposedSym := setupUnixGlobalPkg(t, env.cfg, "my-cli", "mycli", false)
		_, _, exposedReg := setupUnixGlobalPkg(t, env.cfg, "other-cli", "othercli", false)

		// Unrelated valid symlink outside global/packages/.
		externalTarget := filepath.Join(t.TempDir(), "custom-user-tool")
		writeFile(t, externalTarget, []byte("user-owned-script"), 0o755)
		if err := os.Symlink(externalTarget, exposedSym); err != nil {
			t.Fatalf("create unrelated symlink: %v", err)
		}

		// Unmanaged regular file in BinDir.
		writeFile(t, exposedReg, []byte("do-not-clobber"), 0o755)

		writeGlobalManifest(t, env.cfg, `manifest_version = 1

[[packages]]
name = "my-cli"
spec = "my-cli"
version = "1.0.0"
bins = ["mycli"]

[[packages]]
name = "other-cli"
spec = "other-cli"
version = "1.0.0"
bins = ["othercli"]
`)

		fixOpts := env.opts()
		fixOpts.Fix = true
		rep, err := env.runner.Run(context.Background(), fixOpts)
		if err != nil {
			t.Fatalf("Run(--fix): %v", err)
		}
		got := findCheck(t, rep, "global")
		if got.Status != doctor.StatusFail {
			t.Fatalf("status = %q, want fail (msg: %s)", got.Status, got.Message)
		}

		// Verify unrelated symlink still points to externalTarget.
		linkDest, err := os.Readlink(exposedSym)
		if err != nil {
			t.Fatalf("Readlink(%s): %v", exposedSym, err)
		}
		if linkDest != externalTarget {
			t.Errorf("unrelated symlink was overwritten: got %q, want %q", linkDest, externalTarget)
		}

		// Verify regular file was not touched.
		regData, err := os.ReadFile(exposedReg)
		if err != nil {
			t.Fatalf("ReadFile(%s): %v", exposedReg, err)
		}
		if string(regData) != "do-not-clobber" {
			t.Errorf("unmanaged regular file was overwritten: got %q", string(regData))
		}
	})

	t.Run("corrupt manifest -> fail", func(t *testing.T) {
		t.Parallel()
		env := newHealthyEnv(t)
		writeGlobalManifest(t, env.cfg, "manifest_version = [broken toml\n")

		rep, err := env.runner.Run(context.Background(), env.opts())
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if got := findCheck(t, rep, "global"); got.Status != doctor.StatusFail {
			t.Fatalf("status = %q, want fail (msg: %s)", got.Status, got.Message)
		}
	})

	t.Run("missing isolated dir -> fail even with --fix", func(t *testing.T) {
		t.Parallel()
		env := newHealthyEnv(t)
		writeGlobalManifest(t, env.cfg, `manifest_version = 1

[[packages]]
name = "ghost-pkg"
spec = "ghost-pkg"
version = "1.0.0"
bins = ["ghost"]
`)

		fixOpts := env.opts()
		fixOpts.Fix = true
		rep, err := env.runner.Run(context.Background(), fixOpts)
		if err != nil {
			t.Fatalf("Run(--fix): %v", err)
		}
		got := findCheck(t, rep, "global")
		if got.Status != doctor.StatusFail {
			t.Fatalf("status = %q, want fail (msg: %s)", got.Status, got.Message)
		}
		if !strings.Contains(got.Message, "ghost-pkg") {
			t.Errorf("message %q should mention ghost-pkg", got.Message)
		}
	})

	t.Run("reserved bin name in manifest -> fail", func(t *testing.T) {
		t.Parallel()
		env := newHealthyEnv(t)
		pkgDir := filepath.Join(env.cfg.GlobalPackagesDir(), config.EncodePackageName("sneaky"))
		if err := os.MkdirAll(pkgDir, 0o755); err != nil {
			t.Fatalf("mkdir pkgDir: %v", err)
		}
		writeGlobalManifest(t, env.cfg, `manifest_version = 1

[[packages]]
name = "sneaky"
spec = "sneaky"
version = "1.0.0"
bins = ["npm"]
`)

		rep, err := env.runner.Run(context.Background(), env.opts())
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		got := findCheck(t, rep, "global")
		if got.Status != doctor.StatusFail {
			t.Fatalf("status = %q, want fail (msg: %s)", got.Status, got.Message)
		}
		if !strings.Contains(got.Message, "reserved") {
			t.Errorf("message %q should mention reserved command conflict", got.Message)
		}
	})

	t.Run("missing staged binary and invalid bin name -> fail", func(t *testing.T) {
		t.Parallel()
		env := newHealthyEnv(t)
		pkgDir := filepath.Join(env.cfg.GlobalPackagesDir(), config.EncodePackageName("partial-pkg"))
		if err := os.MkdirAll(pkgDir, 0o755); err != nil {
			t.Fatalf("mkdir pkgDir: %v", err)
		}
		writeGlobalManifest(t, env.cfg, `manifest_version = 1

[[packages]]
name = "partial-pkg"
spec = "partial-pkg"
version = "1.0.0"
bins = ["missing-bin", "../escape"]
`)

		rep, err := env.runner.Run(context.Background(), env.opts())
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		got := findCheck(t, rep, "global")
		if got.Status != doctor.StatusFail {
			t.Fatalf("status = %q, want fail (msg: %s)", got.Status, got.Message)
		}
		if !strings.Contains(got.Message, "staged binary missing") || !strings.Contains(got.Message, "invalid bin command name") {
			t.Errorf("message %q should report missing staged bin and invalid bin name", got.Message)
		}
	})

	t.Run("stale symlink inside global/packages/ repaired alongside unfixable package -> still fail", func(t *testing.T) {
		t.Parallel()
		if runtime.GOOS == "windows" {
			t.Skip("unix symlink global test")
		}
		env := newHealthyEnv(t)
		_, stagedGood, exposedGood := setupUnixGlobalPkg(t, env.cfg, "good-pkg", "goodcmd", false)
		// Stale symlink pointing to another existing file under global/packages/.
		otherStaged := filepath.Join(env.cfg.GlobalPackagesDir(), "old-pkg", "node_modules", ".bin", "goodcmd")
		writeFile(t, otherStaged, []byte("#!/bin/sh\necho old\n"), 0o755)
		relOld, err := filepath.Rel(env.cfg.BinDir(), otherStaged)
		if err != nil {
			t.Fatalf("filepath.Rel: %v", err)
		}
		if err := os.Symlink(relOld, exposedGood); err != nil {
			t.Fatalf("symlink stale global bin: %v", err)
		}

		writeGlobalManifest(t, env.cfg, `manifest_version = 1

[[packages]]
name = "good-pkg"
spec = "good-pkg"
version = "1.0.0"
bins = ["goodcmd"]

[[packages]]
name = "missing-pkg"
spec = "missing-pkg"
version = "1.0.0"
bins = ["missingcmd"]
`)

		fixOpts := env.opts()
		fixOpts.Fix = true
		rep, err := env.runner.Run(context.Background(), fixOpts)
		if err != nil {
			t.Fatalf("Run(--fix): %v", err)
		}
		if got := findCheck(t, rep, "global"); got.Status != doctor.StatusFail {
			t.Fatalf("status = %q, want fail while missing-pkg remains (msg: %s)", got.Status, got.Message)
		}

		// The stale global/packages/ symlink should have been repaired to stagedGood.
		expInfo, err := os.Stat(exposedGood)
		if err != nil {
			t.Fatalf("stat exposedGood: %v", err)
		}
		stgInfo, err := os.Stat(stagedGood)
		if err != nil {
			t.Fatalf("stat stagedGood: %v", err)
		}
		if !os.SameFile(expInfo, stgInfo) {
			t.Errorf("expected stale global/packages/ symlink to be relinked to %s", stagedGood)
		}
	})

	t.Run("Windows .cmd global wrappers: fixable stale wrapper vs unmanaged conflict", func(t *testing.T) {
		t.Parallel()
		base := t.TempDir()
		cfg := &config.Config{Home: filepath.Join(base, "home")}
		if err := cfg.EnsureDirs(); err != nil {
			t.Fatalf("EnsureDirs: %v", err)
		}
		pkgDir := filepath.Join(cfg.GlobalPackagesDir(), config.EncodePackageName("win-tool"))
		stagedCmd := filepath.Join(pkgDir, "node_modules", ".bin", "wintool.cmd")
		writeFile(t, stagedCmd, []byte("@ECHO off\r\necho hi\r\n"), 0o755)

		writeGlobalManifest(t, cfg, `manifest_version = 1

[[packages]]
name = "win-tool"
spec = "win-tool"
version = "1.0.0"
bins = ["wintool"]
`)

		r := doctor.NewRunner(cfg)
		r.Platform = toolchain.Platform{GOOS: "windows", GOARCH: "amd64"}

		// 1. Stale n1-generated wrapper -> warn, then --fix repairs -> fixed.
		exposedCmd := filepath.Join(cfg.BinDir(), "wintool.cmd")
		writeFile(t, exposedCmd, []byte("@ECHO off\r\ncall \"%~dp0\\..\\global\\packages\\old-tool\\node_modules\\.bin\\wintool.cmd\" %*\r\n"), 0o755)

		repWarn, err := r.Run(context.Background(), doctor.Options{WorkDir: base})
		if err != nil {
			t.Fatalf("Run(win global warn): %v", err)
		}
		if got := findCheck(t, repWarn, "global"); got.Status != doctor.StatusWarn {
			t.Fatalf("status = %q, want warn (msg: %s)", got.Status, got.Message)
		}

		repFix, err := r.Run(context.Background(), doctor.Options{WorkDir: base, Fix: true})
		if err != nil {
			t.Fatalf("Run(win global fix): %v", err)
		}
		if got := findCheck(t, repFix, "global"); got.Status != doctor.StatusFixed {
			t.Fatalf("status after fix = %q, want fixed (msg: %s)", got.Status, got.Message)
		}

		repOK, err := r.Run(context.Background(), doctor.Options{WorkDir: base})
		if err != nil {
			t.Fatalf("Run(win global ok): %v", err)
		}
		if got := findCheck(t, repOK, "global"); got.Status != doctor.StatusOK {
			t.Fatalf("status after follow-up = %q, want ok (msg: %s)", got.Status, got.Message)
		}

		// 2. Unrelated custom .cmd file -> fail and NOT overwritten by --fix.
		customContent := "@echo off\r\necho custom user script\r\n"
		writeFile(t, exposedCmd, []byte(customContent), 0o755)
		repConflict, err := r.Run(context.Background(), doctor.Options{WorkDir: base, Fix: true})
		if err != nil {
			t.Fatalf("Run(win global conflict): %v", err)
		}
		if got := findCheck(t, repConflict, "global"); got.Status != doctor.StatusFail {
			t.Fatalf("status on custom .cmd conflict = %q, want fail (msg: %s)", got.Status, got.Message)
		}
		afterData, err := os.ReadFile(exposedCmd)
		if err != nil {
			t.Fatalf("ReadFile(%s): %v", exposedCmd, err)
		}
		if string(afterData) != customContent {
			t.Errorf("custom .cmd file was overwritten: got %q", string(afterData))
		}
	})
}

func TestCheckTmp(t *testing.T) {
	t.Parallel()

	t.Run("empty -> ok", func(t *testing.T) {
		t.Parallel()
		env := newHealthyEnv(t)
		rep, err := env.runner.Run(context.Background(), env.opts())
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if got := findCheck(t, rep, "tmp"); got.Status != doctor.StatusOK {
			t.Fatalf("status = %q, want ok (msg: %s)", got.Status, got.Message)
		}
	})

	t.Run("leftover files -> warn, --fix cleans -> fixed", func(t *testing.T) {
		t.Parallel()
		env := newHealthyEnv(t)
		writeFile(t, filepath.Join(env.cfg.TmpDir(), "partial.tgz"), bytes.Repeat([]byte("a"), 2048), 0o644)
		writeFile(t, filepath.Join(env.cfg.TmpDir(), "extract-dir", "file.txt"), []byte("leftover"), 0o644)

		rep, err := env.runner.Run(context.Background(), env.opts())
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		got := findCheck(t, rep, "tmp")
		if got.Status != doctor.StatusWarn {
			t.Fatalf("status = %q, want warn (msg: %s)", got.Status, got.Message)
		}
		if !strings.Contains(got.Message, "2") {
			t.Errorf("message %q should report 2 leftover entries", got.Message)
		}

		fixOpts := env.opts()
		fixOpts.Fix = true
		repFix, err := env.runner.Run(context.Background(), fixOpts)
		if err != nil {
			t.Fatalf("Run(--fix): %v", err)
		}
		if gotFix := findCheck(t, repFix, "tmp"); gotFix.Status != doctor.StatusFixed {
			t.Fatalf("status after --fix = %q, want fixed (msg: %s)", gotFix.Status, gotFix.Message)
		}

		// TmpDir must still exist and be empty.
		entries, err := os.ReadDir(env.cfg.TmpDir())
		if err != nil {
			t.Fatalf("ReadDir(tmp): %v", err)
		}
		if len(entries) != 0 {
			t.Errorf("expected empty tmp dir after --fix, got %d entries", len(entries))
		}

		repAfter, err := env.runner.Run(context.Background(), env.opts())
		if err != nil {
			t.Fatalf("Run(after): %v", err)
		}
		if gotAfter := findCheck(t, repAfter, "tmp"); gotAfter.Status != doctor.StatusOK {
			t.Fatalf("status after cleanup = %q, want ok (msg: %s)", gotAfter.Status, gotAfter.Message)
		}
	})
}

func TestCheckProject(t *testing.T) {
	t.Parallel()

	writeValidProject := func(t *testing.T, dir string) (*project.PackageJSON, *lockfile.Lockfile) {
		t.Helper()
		pkg := &project.PackageJSON{
			Name:    "demo-app",
			Version: "1.0.0",
			Dependencies: map[string]string{
				"lodash": "^4.17.21",
			},
		}
		if err := project.WritePackageJSON(dir, pkg); err != nil {
			t.Fatalf("WritePackageJSON: %v", err)
		}
		lf := &lockfile.Lockfile{
			LockfileVersion: lockfile.CurrentVersion,
			Root: lockfile.Root{
				Name: "demo-app",
				Dependencies: map[string]string{
					"lodash": "^4.17.21",
				},
				Resolved: map[string]string{
					"lodash": "4.17.21",
				},
			},
			Packages: []lockfile.Package{
				{
					Name:     "lodash",
					Version:  "4.17.21",
					Resolved: "https://registry.npmjs.org/lodash/-/lodash-4.17.21.tgz",
				},
			},
		}
		if err := lockfile.Write(dir, lf); err != nil {
			t.Fatalf("lockfile.Write: %v", err)
		}
		if err := os.MkdirAll(filepath.Join(dir, "node_modules", "lodash"), 0o755); err != nil {
			t.Fatalf("mkdir node_modules: %v", err)
		}
		return pkg, lf
	}

	t.Run("outside project -> ok (skipped)", func(t *testing.T) {
		t.Parallel()
		env := newHealthyEnv(t)
		rep, err := env.runner.Run(context.Background(), env.opts())
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		got := findCheck(t, rep, "project")
		if got.Status != doctor.StatusOK {
			t.Fatalf("status = %q, want ok (msg: %s)", got.Status, got.Message)
		}
		if !strings.Contains(strings.ToLower(got.Message), "skipped") {
			t.Errorf("message %q should indicate project check was skipped", got.Message)
		}
	})

	t.Run("valid package.json + v3 matching lockfile + node_modules -> ok (including from subdir)", func(t *testing.T) {
		t.Parallel()
		env := newHealthyEnv(t)
		writeValidProject(t, env.workDir)

		subDir := filepath.Join(env.workDir, "src", "nested")
		if err := os.MkdirAll(subDir, 0o755); err != nil {
			t.Fatalf("mkdir subDir: %v", err)
		}
		opts := env.opts()
		opts.WorkDir = subDir

		rep, err := env.runner.Run(context.Background(), opts)
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if got := findCheck(t, rep, "project"); got.Status != doctor.StatusOK {
			t.Fatalf("status = %q, want ok (msg: %s)", got.Status, got.Message)
		}
	})

	t.Run("v2 lockfile -> warn", func(t *testing.T) {
		t.Parallel()
		env := newHealthyEnv(t)
		writeValidProject(t, env.workDir)
		writeFile(t, filepath.Join(env.workDir, lockfile.LockfileName), []byte("lockfile_version = 2\n\n[root]\nname = \"demo-app\"\n"), 0o644)

		rep, err := env.runner.Run(context.Background(), env.opts())
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		got := findCheck(t, rep, "project")
		if got.Status != doctor.StatusWarn {
			t.Fatalf("status = %q, want warn (msg: %s)", got.Status, got.Message)
		}
		if !strings.Contains(got.Message, "version 2") {
			t.Errorf("message %q should report lockfile version 2", got.Message)
		}
	})

	t.Run("mismatched lockfile -> warn", func(t *testing.T) {
		t.Parallel()
		env := newHealthyEnv(t)
		pkg, _ := writeValidProject(t, env.workDir)
		pkg.Dependencies["express"] = "^4.21.0"
		if err := project.WritePackageJSON(env.workDir, pkg); err != nil {
			t.Fatalf("WritePackageJSON: %v", err)
		}

		rep, err := env.runner.Run(context.Background(), env.opts())
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		got := findCheck(t, rep, "project")
		if got.Status != doctor.StatusWarn {
			t.Fatalf("status = %q, want warn (msg: %s)", got.Status, got.Message)
		}
		if !strings.Contains(strings.ToLower(got.Message), "out of sync") {
			t.Errorf("message %q should report out of sync lockfile", got.Message)
		}
	})

	t.Run("missing lockfile -> warn", func(t *testing.T) {
		t.Parallel()
		env := newHealthyEnv(t)
		writeValidProject(t, env.workDir)
		if err := os.Remove(filepath.Join(env.workDir, lockfile.LockfileName)); err != nil {
			t.Fatalf("remove lockfile: %v", err)
		}

		rep, err := env.runner.Run(context.Background(), env.opts())
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if got := findCheck(t, rep, "project"); got.Status != doctor.StatusWarn {
			t.Fatalf("status = %q, want warn (msg: %s)", got.Status, got.Message)
		}
	})

	t.Run("missing node_modules -> warn", func(t *testing.T) {
		t.Parallel()
		env := newHealthyEnv(t)
		writeValidProject(t, env.workDir)
		if err := os.RemoveAll(filepath.Join(env.workDir, "node_modules")); err != nil {
			t.Fatalf("remove node_modules: %v", err)
		}

		rep, err := env.runner.Run(context.Background(), env.opts())
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		got := findCheck(t, rep, "project")
		if got.Status != doctor.StatusWarn {
			t.Fatalf("status = %q, want warn (msg: %s)", got.Status, got.Message)
		}
		if !strings.Contains(got.Message, "node_modules") {
			t.Errorf("message %q should mention missing node_modules", got.Message)
		}
	})

	t.Run("invalid package.json -> fail", func(t *testing.T) {
		t.Parallel()
		env := newHealthyEnv(t)
		writeFile(t, filepath.Join(env.workDir, "package.json"), []byte(`{"name": "broken",`), 0o644)

		rep, err := env.runner.Run(context.Background(), env.opts())
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		got := findCheck(t, rep, "project")
		if got.Status != doctor.StatusFail {
			t.Fatalf("status = %q, want fail (msg: %s)", got.Status, got.Message)
		}
	})

	t.Run("corrupt n1.lock -> fail", func(t *testing.T) {
		t.Parallel()
		env := newHealthyEnv(t)
		writeValidProject(t, env.workDir)
		writeFile(t, filepath.Join(env.workDir, lockfile.LockfileName), []byte("lockfile_version = [corrupt"), 0o644)

		rep, err := env.runner.Run(context.Background(), env.opts())
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if got := findCheck(t, rep, "project"); got.Status != doctor.StatusFail {
			t.Fatalf("status = %q, want fail (msg: %s)", got.Status, got.Message)
		}
	})

	t.Run("node_modules is a regular file -> fail", func(t *testing.T) {
		t.Parallel()
		env := newHealthyEnv(t)
		writeValidProject(t, env.workDir)
		nm := filepath.Join(env.workDir, "node_modules")
		if err := os.RemoveAll(nm); err != nil {
			t.Fatalf("remove node_modules: %v", err)
		}
		writeFile(t, nm, []byte("not-a-dir"), 0o644)

		rep, err := env.runner.Run(context.Background(), env.opts())
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if got := findCheck(t, rep, "project"); got.Status != doctor.StatusFail {
			t.Fatalf("status = %q, want fail (msg: %s)", got.Status, got.Message)
		}
	})
}

func TestCheckOnline(t *testing.T) {
	t.Parallel()

	t.Run("skipped when Online == false", func(t *testing.T) {
		t.Parallel()
		var hits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			w.WriteHeader(http.StatusOK)
		}))
		t.Cleanup(srv.Close)

		env := newHealthyEnv(t)
		env.cfg.NodeMirror = srv.URL
		env.cfg.Registry = srv.URL
		env.runner.Client = srv.Client()

		opts := env.opts()
		opts.Online = false
		rep, err := env.runner.Run(context.Background(), opts)
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		for _, c := range rep.Checks {
			if c.ID == "online" {
				t.Fatalf("online check should not run when Online==false")
			}
		}
		if hits.Load() != 0 {
			t.Errorf("expected 0 HTTP requests when Online==false, got %d", hits.Load())
		}
	})

	t.Run("mock 200 -> ok with latency", func(t *testing.T) {
		t.Parallel()
		mirrorSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodHead && r.URL.Path == "/index.json" {
				w.WriteHeader(http.StatusOK)
				return
			}
			w.WriteHeader(http.StatusNotFound)
		}))
		t.Cleanup(mirrorSrv.Close)

		regSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet && r.URL.Path == "/-/ping" {
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{}`))
				return
			}
			w.WriteHeader(http.StatusNotFound)
		}))
		t.Cleanup(regSrv.Close)

		env := newHealthyEnv(t)
		env.cfg.NodeMirror = mirrorSrv.URL
		env.cfg.Registry = regSrv.URL
		env.runner.Client = mirrorSrv.Client()

		// Deterministic clock to verify latency formatting (15ms and 25ms).
		var mu sync.Mutex
		baseTime := time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC)
		ticks := []time.Time{
			baseTime,
			baseTime.Add(15 * time.Millisecond),
			baseTime.Add(20 * time.Millisecond),
			baseTime.Add(45 * time.Millisecond),
		}
		tickIdx := 0
		env.runner.Now = func() time.Time {
			mu.Lock()
			defer mu.Unlock()
			if tickIdx >= len(ticks) {
				return ticks[len(ticks)-1]
			}
			ts := ticks[tickIdx]
			tickIdx++
			return ts
		}

		opts := env.opts()
		opts.Online = true
		rep, err := env.runner.Run(context.Background(), opts)
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if len(rep.Checks) != 8 {
			t.Fatalf("got %d checks, want 8", len(rep.Checks))
		}
		got := findCheck(t, rep, "online")
		if got.Status != doctor.StatusOK {
			t.Fatalf("status = %q, want ok (msg: %s)", got.Status, got.Message)
		}
		if !strings.Contains(got.Message, "15ms") || !strings.Contains(got.Message, "25ms") {
			t.Errorf("message %q should include latencies 15ms and 25ms", got.Message)
		}
		assertSummaryMatches(t, rep)
	})

	t.Run("HEAD 405 -> GET fallback with Range header, registry 404 -> HEAD root fallback", func(t *testing.T) {
		t.Parallel()
		var gotMirrorHead atomic.Bool
		var gotMirrorGetRange atomic.Bool
		mirrorSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/index.json" {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			switch r.Method {
			case http.MethodHead:
				gotMirrorHead.Store(true)
				w.WriteHeader(http.StatusMethodNotAllowed)
			case http.MethodGet:
				if r.Header.Get("Range") == "bytes=0-0" {
					gotMirrorGetRange.Store(true)
				}
				w.WriteHeader(http.StatusPartialContent)
				_, _ = w.Write([]byte("["))
			default:
				w.WriteHeader(http.StatusBadRequest)
			}
		}))
		t.Cleanup(mirrorSrv.Close)

		var gotRegPing atomic.Bool
		var gotRegRootHead atomic.Bool
		regSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet && r.URL.Path == "/-/ping" {
				gotRegPing.Store(true)
				w.WriteHeader(http.StatusNotFound)
				return
			}
			if r.Method == http.MethodHead && r.URL.Path == "/" {
				gotRegRootHead.Store(true)
				w.WriteHeader(http.StatusOK)
				return
			}
			w.WriteHeader(http.StatusBadRequest)
		}))
		t.Cleanup(regSrv.Close)

		env := newHealthyEnv(t)
		env.cfg.NodeMirror = mirrorSrv.URL
		env.cfg.Registry = regSrv.URL
		env.runner.Client = mirrorSrv.Client()

		opts := env.opts()
		opts.Online = true
		rep, err := env.runner.Run(context.Background(), opts)
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		got := findCheck(t, rep, "online")
		if got.Status != doctor.StatusOK {
			t.Fatalf("status = %q, want ok (msg: %s)", got.Status, got.Message)
		}
		if !gotMirrorHead.Load() || !gotMirrorGetRange.Load() {
			t.Errorf("expected mirror HEAD followed by ranged GET fallback (head=%v, getRange=%v)",
				gotMirrorHead.Load(), gotMirrorGetRange.Load())
		}
		if !gotRegPing.Load() || !gotRegRootHead.Load() {
			t.Errorf("expected registry GET /-/ping followed by HEAD / fallback (ping=%v, rootHead=%v)",
				gotRegPing.Load(), gotRegRootHead.Load())
		}
	})

	t.Run("500 -> fail", func(t *testing.T) {
		t.Parallel()
		mirrorSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
		}))
		t.Cleanup(mirrorSrv.Close)

		regSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
		}))
		t.Cleanup(regSrv.Close)

		env := newHealthyEnv(t)
		env.cfg.NodeMirror = mirrorSrv.URL
		env.cfg.Registry = regSrv.URL
		env.runner.Client = mirrorSrv.Client()

		opts := env.opts()
		opts.Online = true
		rep, err := env.runner.Run(context.Background(), opts)
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		got := findCheck(t, rep, "online")
		if got.Status != doctor.StatusFail {
			t.Fatalf("status = %q, want fail (msg: %s)", got.Status, got.Message)
		}
		if !strings.Contains(got.Message, "500") {
			t.Errorf("message %q should mention HTTP 500", got.Message)
		}
		if !rep.HasFailures() {
			t.Errorf("expected HasFailures() == true")
		}
	})

	t.Run("unreachable server -> fail", func(t *testing.T) {
		t.Parallel()
		closedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
		closedURL := closedSrv.URL
		closedSrv.Close()

		env := newHealthyEnv(t)
		env.cfg.NodeMirror = closedURL
		env.cfg.Registry = closedURL
		env.runner.Client = &http.Client{Timeout: 2 * time.Second}

		opts := env.opts()
		opts.Online = true
		rep, err := env.runner.Run(context.Background(), opts)
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		got := findCheck(t, rep, "online")
		if got.Status != doctor.StatusFail {
			t.Fatalf("status = %q, want fail (msg: %s)", got.Status, got.Message)
		}
	})

	t.Run("empty mirror and registry URLs -> fail", func(t *testing.T) {
		t.Parallel()
		env := newHealthyEnv(t)
		env.cfg.NodeMirror = ""
		env.cfg.Registry = ""

		opts := env.opts()
		opts.Online = true
		rep, err := env.runner.Run(context.Background(), opts)
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		got := findCheck(t, rep, "online")
		if got.Status != doctor.StatusFail {
			t.Fatalf("status = %q, want fail (msg: %s)", got.Status, got.Message)
		}
	})

	t.Run("fallback endpoints returning 500 -> fail", func(t *testing.T) {
		t.Parallel()
		mirrorSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodHead {
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			w.WriteHeader(http.StatusServiceUnavailable)
		}))
		t.Cleanup(mirrorSrv.Close)

		regSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/-/ping" {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.WriteHeader(http.StatusBadGateway)
		}))
		t.Cleanup(regSrv.Close)

		env := newHealthyEnv(t)
		env.cfg.NodeMirror = mirrorSrv.URL
		env.cfg.Registry = regSrv.URL
		env.runner.Client = mirrorSrv.Client()

		opts := env.opts()
		opts.Online = true
		rep, err := env.runner.Run(context.Background(), opts)
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		got := findCheck(t, rep, "online")
		if got.Status != doctor.StatusFail {
			t.Fatalf("status = %q, want fail (msg: %s)", got.Status, got.Message)
		}
		if !strings.Contains(got.Message, "503") || !strings.Contains(got.Message, "502") {
			t.Errorf("message %q should include fallback HTTP 503 and 502 errors", got.Message)
		}
	})
}

func TestReportHasFailuresAndFormatting(t *testing.T) {
	t.Parallel()

	t.Run("HasFailures", func(t *testing.T) {
		t.Parallel()

		noFail := doctor.Report{
			Checks: []doctor.CheckResult{
				{ID: "home", Status: doctor.StatusOK},
				{ID: "shims", Status: doctor.StatusFixed},
				{ID: "path", Status: doctor.StatusWarn},
			},
			OK:    1,
			Fixed: 1,
			Warn:  1,
		}
		if noFail.HasFailures() {
			t.Errorf("expected HasFailures() == false for ok/fixed/warn only")
		}

		byCount := doctor.Report{Fail: 1}
		if !byCount.HasFailures() {
			t.Errorf("expected HasFailures() == true when Fail > 0")
		}

		byCheckStatus := doctor.Report{
			Checks: []doctor.CheckResult{
				{ID: "home", Status: doctor.StatusOK},
				{ID: "shims", Status: doctor.StatusFail},
			},
		}
		if !byCheckStatus.HasFailures() {
			t.Errorf("expected HasFailures() == true when Checks contains StatusFail")
		}
	})

	t.Run("FormatText", func(t *testing.T) {
		t.Parallel()

		if err := doctor.FormatText(nil, doctor.Report{}); err == nil {
			t.Fatal("expected error for nil writer")
		}

		rep := doctor.Report{
			Version: "0.3.0",
			Home:    "/home/user/.n1",
			Checks: []doctor.CheckResult{
				{ID: "home", Name: "N1_HOME", Status: doctor.StatusOK, Message: "N1_HOME directories are healthy (/home/user/.n1)"},
				{ID: "shims", Name: "Shims", Status: doctor.StatusFixed, Message: "Re-synced shims"},
				{ID: "project", Name: "Project", Status: doctor.StatusWarn, Message: "n1.lock is version 2 (current is 3)", Hint: `Run "n1 install" to migrate n1.lock to version 3`},
				{ID: "node", Name: "Node.js", Status: doctor.StatusFail, Message: "Node binary missing", Hint: "Reinstall Node"},
			},
		}

		var buf bytes.Buffer
		if err := doctor.FormatText(&buf, rep); err != nil {
			t.Fatalf("FormatText: %v", err)
		}
		out := buf.String()

		for _, want := range []string{
			"n1 doctor (v0.3.0)\n\n",
			"[OK]",
			"[FIXED]",
			"[WARN]",
			"[FAIL]",
			"hint:",
			`Run "n1 install" to migrate n1.lock to version 3`,
			"Summary: 1 ok, 1 fixed, 1 warn, 1 fail\n",
		} {
			if !strings.Contains(out, want) {
				t.Errorf("FormatText output missing %q:\n%s", want, out)
			}
		}

		// Empty version omits parenthesized version suffix; already-prefixed and non-numeric versions keep format.
		for _, tc := range []struct {
			ver  string
			want string
		}{
			{"", "n1 doctor\n\n"},
			{"v0.3.0", "n1 doctor (v0.3.0)\n\n"},
			{"dev", "n1 doctor (dev)\n\n"},
		} {
			buf.Reset()
			if err := doctor.FormatText(&buf, doctor.Report{Version: tc.ver}); err != nil {
				t.Fatalf("FormatText(%q): %v", tc.ver, err)
			}
			if !strings.HasPrefix(buf.String(), tc.want) {
				t.Errorf("version %q: expected header %q, got:\n%s", tc.ver, tc.want, buf.String())
			}
		}
	})

	t.Run("FormatJSON", func(t *testing.T) {
		t.Parallel()

		if err := doctor.FormatJSON(nil, doctor.Report{}); err == nil {
			t.Fatal("expected error for nil writer")
		}

		rep := doctor.Report{
			Version: "0.3.0",
			Home:    "/home/user/.n1",
			Checks: []doctor.CheckResult{
				{ID: "home", Name: "N1_HOME", Status: doctor.StatusOK, Message: "healthy"},
				{ID: "path", Name: "PATH", Status: doctor.StatusWarn, Message: "node -> /usr/bin/node", Hint: `Run "n1 setup" <now>`},
			},
			OK:   1,
			Warn: 1,
		}

		var buf bytes.Buffer
		if err := doctor.FormatJSON(&buf, rep); err != nil {
			t.Fatalf("FormatJSON: %v", err)
		}
		raw := buf.String()

		// HTML escaping must be disabled (keep -> and <now> intact).
		if !strings.Contains(raw, "node -> /usr/bin/node") || !strings.Contains(raw, "<now>") {
			t.Errorf("FormatJSON should not HTML-escape characters:\n%s", raw)
		}
		// Empty hint must be omitted via omitempty.
		if strings.Count(raw, `"hint"`) != 1 {
			t.Errorf("expected exactly 1 hint field in JSON (omitempty for empty hint):\n%s", raw)
		}

		var decoded doctor.Report
		if err := json.Unmarshal(buf.Bytes(), &decoded); err != nil {
			t.Fatalf("json.Unmarshal: %v", err)
		}
		if decoded.Version != rep.Version || decoded.Home != rep.Home ||
			decoded.OK != 1 || decoded.Warn != 1 || len(decoded.Checks) != 2 {
			t.Errorf("decoded report mismatch: %+v", decoded)
		}

		// Nil Checks slice encodes as [] rather than null.
		buf.Reset()
		if err := doctor.FormatJSON(&buf, doctor.Report{Version: "0.3.0"}); err != nil {
			t.Fatalf("FormatJSON(nil checks): %v", err)
		}
		if !strings.Contains(buf.String(), `"checks": []`) {
			t.Errorf("expected nil Checks to serialize as [], got:\n%s", buf.String())
		}
	})
}
