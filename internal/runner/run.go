package runner

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/tako-dayo8/n1/internal/config"
	"github.com/tako-dayo8/n1/internal/linker"
	"github.com/tako-dayo8/n1/internal/pkgmgr"
	"github.com/tako-dayo8/n1/internal/project"
	"github.com/tako-dayo8/n1/internal/registry"
	"github.com/tako-dayo8/n1/internal/resolver"
	"github.com/tako-dayo8/n1/internal/shim"
	"github.com/tako-dayo8/n1/internal/store"
	"github.com/tako-dayo8/n1/internal/toolchain"
)

var (
	// ErrScriptNotFound indicates that the requested script is not defined in package.json.
	ErrScriptNotFound = errors.New("script not found")

	// ErrBinNotFound indicates that no executable binary could be located for a package.
	ErrBinNotFound = errors.New("executable binary not found in package")
)

// ExitCodeError represents a child process that exited with a non-zero status code.
type ExitCodeError struct {
	Code int
}

// Error returns a formatted exit status description.
func (e *ExitCodeError) Error() string {
	if e == nil {
		return "exit status 0"
	}
	return fmt.Sprintf("exit status %d", e.Code)
}

// Runner executes package.json scripts (`n1 run`) and ephemeral package binaries (`n1x`).
type Runner struct {
	Config    *config.Config
	Toolchain *toolchain.Manager
	PkgMgr    *pkgmgr.Manager
	Stdout    io.Writer
	Stderr    io.Writer
	Stdin     io.Reader
}

// New creates a Runner initialized with default managers and standard I/O streams.
func New(cfg *config.Config) *Runner {
	return &Runner{
		Config:    cfg,
		Toolchain: toolchain.NewManager(cfg),
		PkgMgr:    pkgmgr.NewManager(cfg),
		Stdout:    os.Stdout,
		Stderr:    os.Stderr,
		Stdin:     os.Stdin,
	}
}

// ListScripts locates the project root from startDir, reads package.json, and
// returns the project directory alongside its declared scripts map.
func (r *Runner) ListScripts(startDir string) (projectDir string, scripts map[string]string, err error) {
	projectDir, err = project.FindRoot(startDir)
	if err != nil {
		return "", nil, err
	}
	pkg, err := project.ReadPackageJSON(projectDir)
	if err != nil {
		return "", nil, err
	}
	return projectDir, pkg.Scripts, nil
}

// RunScript runs the named script from the nearest project's package.json using
// the active Node.js toolchain and with <project>/node_modules/.bin and the
// active Node.js bin directory prepended to PATH.
// Per MVP scope, pre<script> and post<script> hooks are not executed.
func (r *Runner) RunScript(ctx context.Context, startDir, scriptName string, extraArgs []string) error {
	if err := r.requireConfig(); err != nil {
		return err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if strings.TrimSpace(scriptName) == "" {
		return errors.New("script name must not be empty")
	}

	projectDir, err := project.FindRoot(startDir)
	if err != nil {
		return err
	}

	pkg, err := project.ReadPackageJSON(projectDir)
	if err != nil {
		return err
	}

	scriptCmd, ok := pkg.Scripts[scriptName]
	if !ok {
		return fmt.Errorf("script %q: %w", scriptName, ErrScriptNotFound)
	}

	stderr := r.stderr()
	nodeRes, err := r.toolchain().EnsureActive(ctx, projectDir, stderr)
	if err != nil {
		return err
	}
	if nodeRes == nil {
		return errors.New("failed to resolve active Node.js toolchain")
	}

	localBinDir := filepath.Join(projectDir, "node_modules", ".bin")
	cmd := buildShellCmd(ctx, scriptCmd, extraArgs)
	cmd.Dir = projectDir
	cmd.Env = buildExecEnv(nodeRes.BinDir, localBinDir)
	cmd.Stdin = r.stdin()
	cmd.Stdout = r.stdout()
	cmd.Stderr = stderr

	return runCmd(ctx, cmd, fmt.Sprintf("run script %q", scriptName))
}

func (r *Runner) requireConfig() error {
	if r == nil {
		return errors.New("runner is nil")
	}
	if r.Config == nil {
		return errors.New("runner config is nil")
	}
	return nil
}

func (r *Runner) stdout() io.Writer {
	if r != nil && r.Stdout != nil {
		return r.Stdout
	}
	return os.Stdout
}

func (r *Runner) stderr() io.Writer {
	if r != nil && r.Stderr != nil {
		return r.Stderr
	}
	return os.Stderr
}

func (r *Runner) stdin() io.Reader {
	if r != nil && r.Stdin != nil {
		return r.Stdin
	}
	return os.Stdin
}

func (r *Runner) toolchain() *toolchain.Manager {
	var tc toolchain.Manager
	if r != nil && r.Toolchain != nil {
		tc = *r.Toolchain
	} else {
		tc = *toolchain.NewManager(r.Config)
	}
	if tc.Config == nil && r != nil {
		tc.Config = r.Config
	}
	if tc.ProgressWriter == nil {
		tc.ProgressWriter = r.stderr()
	}
	return &tc
}

func (r *Runner) pkgMgr() *pkgmgr.Manager {
	var pm pkgmgr.Manager
	if r != nil && r.PkgMgr != nil {
		pm = *r.PkgMgr
	} else {
		pm = *pkgmgr.NewManager(r.Config)
	}
	if pm.Config == nil && r != nil {
		pm.Config = r.Config
	}
	if pm.Registry == nil && pm.Config != nil {
		pm.Registry = registry.NewClient(pm.Config.Registry, pm.Config.MetadataCacheDir())
	}
	if pm.Store == nil && pm.Config != nil {
		pm.Store = store.New(pm.Config.StoreDir(), pm.Config.TmpDir())
	}
	if pm.Linker == nil {
		pm.Linker = linker.NewHoistedLinker()
	}
	if pm.Concurrency <= 0 {
		pm.Concurrency = resolver.DefaultConcurrency
	}
	if pm.ProgressWriter == nil {
		pm.ProgressWriter = r.stderr()
	}
	return &pm
}

func buildExecEnv(nodeBinDir, pkgBinDir string) []string {
	env := os.Environ()
	env = shim.PrependPath(env, nodeBinDir)
	env = shim.PrependPath(env, pkgBinDir)
	return env
}

func runCmd(ctx context.Context, cmd *exec.Cmd, label string) error {
	if err := cmd.Run(); err != nil {
		if ctx != nil && ctx.Err() != nil {
			return ctx.Err()
		}
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			code := exitErr.ExitCode()
			if code < 0 {
				code = 1
			}
			return &ExitCodeError{Code: code}
		}
		return fmt.Errorf("%s: %w", label, err)
	}
	return nil
}

func isValidBinName(name string) bool {
	if strings.TrimSpace(name) == "" || name == "." || name == ".." {
		return false
	}
	if strings.ContainsAny(name, `/\:`+"\x00\r\n") || strings.Contains(name, "..") {
		return false
	}
	return filepath.Base(name) == name
}

func fileExistsNonDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}
