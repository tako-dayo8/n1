package doctor

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/tako-dayo8/n1/internal/config"
	"github.com/tako-dayo8/n1/internal/toolchain"
)

const (
	defaultOnlineTimeout = 10 * time.Second
	maxProbeDrainBytes   = 64 * 1024
)

// Runner executes n1 environment diagnostic checks with injectable seams for
// deterministic testing.
type Runner struct {
	Config   *config.Config
	Client   *http.Client
	Platform toolchain.Platform
	LookPath func(file string) (string, error)
	PathEnv  func() string
	Now      func() time.Time
}

// NewRunner constructs a Runner backed by cfg with default runtime dependencies.
func NewRunner(cfg *config.Config) *Runner {
	return &Runner{
		Config:   cfg,
		Client:   &http.Client{Timeout: defaultOnlineTimeout},
		Platform: toolchain.CurrentPlatform(),
	}
}

// Run executes all offline diagnostic checks (and the online connectivity check
// when opts.Online is true) and returns the aggregated Report.
func (r *Runner) Run(ctx context.Context, opts Options) (*Report, error) {
	if err := r.validateConfig(); err != nil {
		return nil, err
	}
	if ctx == nil {
		ctx = context.Background()
	}

	workDir, err := resolveWorkDir(opts.WorkDir)
	if err != nil {
		return nil, err
	}

	exePath := strings.TrimSpace(opts.ExecutablePath)
	if exePath == "" {
		if resolvedExe, exeErr := os.Executable(); exeErr == nil {
			exePath = resolvedExe
		}
	}

	checkCount := 7
	if opts.Online {
		checkCount = 8
	}

	report := &Report{
		Version: strings.TrimSpace(opts.Version),
		Home:    r.Config.Home,
		Checks:  make([]CheckResult, 0, checkCount),
	}

	// Run home first so --fix creates missing directories before subsequent checks.
	homeRes := r.checkHome(opts.Fix)
	// Run shims before path so --fix installs missing shims before LookPath runs,
	// while preserving the canonical output order (home, path, shims, ...).
	shimsRes := r.checkShims(opts.Fix, exePath)
	pathRes := r.checkPath()
	nodeRes := r.checkNode(workDir)
	globalRes := r.checkGlobal(opts.Fix)
	tmpRes := r.checkTmp(opts.Fix)
	projectRes := r.checkProject(workDir)

	report.addCheck(homeRes)
	report.addCheck(pathRes)
	report.addCheck(shimsRes)
	report.addCheck(nodeRes)
	report.addCheck(globalRes)
	report.addCheck(tmpRes)
	report.addCheck(projectRes)

	if opts.Online {
		report.addCheck(r.checkOnline(ctx))
	}

	return report, nil
}

func (r *Runner) validateConfig() error {
	if r == nil || r.Config == nil {
		return errors.New("doctor runner config is nil")
	}
	if strings.TrimSpace(r.Config.Home) == "" {
		return errors.New("config home directory is empty")
	}
	return nil
}

func (r *Runner) httpClient() *http.Client {
	if r != nil && r.Client != nil {
		return r.Client
	}
	return &http.Client{Timeout: defaultOnlineTimeout}
}

func (r *Runner) platform() toolchain.Platform {
	if r != nil && r.Platform != (toolchain.Platform{}) {
		return r.Platform
	}
	return toolchain.CurrentPlatform()
}

func (r *Runner) lookPath(file string) (string, error) {
	if r != nil && r.LookPath != nil {
		return r.LookPath(file)
	}
	return exec.LookPath(file)
}

func (r *Runner) pathEnv() string {
	if r != nil && r.PathEnv != nil {
		return r.PathEnv()
	}
	return os.Getenv("PATH")
}

func (r *Runner) now() time.Time {
	if r != nil && r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

func resolveWorkDir(workDir string) (string, error) {
	dir := strings.TrimSpace(workDir)
	if dir == "" {
		cwd, err := os.Getwd()
		if err != nil {
			return "", fmt.Errorf("get working directory: %w", err)
		}
		dir = cwd
	}
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return "", fmt.Errorf("resolve working directory %q: %w", dir, err)
	}
	return filepath.Clean(absDir), nil
}

func pluralize(n int, singular, plural string) string {
	if n == 1 {
		return singular
	}
	return plural
}
