package shim

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/tako-dayo8/n1/internal/config"
	"github.com/tako-dayo8/n1/internal/toolchain"
)

// Mode represents the execution mode selected from argv[0].
type Mode string

const (
	ModeN1   Mode = "n1"
	ModeNode Mode = "node"
	ModeN1X  Mode = "n1x"
	ModeNPM  Mode = "npm"
	ModeNPX  Mode = "npx"
)

// ExecFunc executes binary with CLI arguments (without argv[0]) and environment
// variables, returning the process exit code and any launch error.
type ExecFunc func(binary string, args []string, env []string) (int, error)

// DetectMode inspects argv0 and returns the corresponding dispatch mode.
// Both POSIX and Windows path separators, case differences, and trailing ".exe"
// suffixes are normalized across all platforms.
func DetectMode(argv0 string) Mode {
	normalized := strings.TrimSpace(argv0)
	if normalized == "" {
		return ModeN1
	}
	normalized = strings.ReplaceAll(normalized, "\\", "/")
	base := path.Base(normalized)
	base = strings.ToLower(base)
	base = strings.TrimSuffix(base, ".exe")

	switch base {
	case "node":
		return ModeNode
	case "n1x":
		return ModeN1X
	case "npm":
		return ModeNPM
	case "npx":
		return ModeNPX
	default:
		return ModeN1
	}
}

// ExecBinary replaces the current process on Unix or runs a passthrough child
// process on Windows for binary with args (excluding argv[0]) and env.
func ExecBinary(binary string, args []string, env []string) (int, error) {
	if strings.TrimSpace(binary) == "" {
		return 1, errors.New("binary path is empty")
	}
	return execBinary(binary, args, env)
}

// PrependPath returns a new environment slice with dir prepended to PATH.
// It preserves case-insensitive PATH keys (such as "Path" on Windows), returns
// an unchanged copy when dir is empty, and avoids duplicating dir when it is
// already the first PATH entry.
func PrependPath(env []string, dir string) []string {
	out := make([]string, len(env))
	copy(out, env)

	if dir == "" {
		return out
	}

	sep := string(os.PathListSeparator)
	for i, entry := range out {
		key, val, ok := strings.Cut(entry, "=")
		if !ok || !strings.EqualFold(key, "PATH") {
			continue
		}
		if val == "" {
			out[i] = key + "=" + dir
			return out
		}
		first, _, _ := strings.Cut(val, sep)
		if first != "" && samePathDir(first, dir) {
			return out
		}
		out[i] = key + "=" + dir + sep + val
		return out
	}

	return append(out, "PATH="+dir)
}

// RunNodeShim resolves (and installs if missing) the active Node.js toolchain
// for workDir, prepends its bin directory to PATH, and delegates execution to
// execFn.
func RunNodeShim(ctx context.Context, args []string, workDir string, stderr io.Writer, execFn ExecFunc) int {
	if ctx == nil {
		ctx = context.Background()
	}
	if stderr == nil {
		stderr = os.Stderr
	}
	if execFn == nil {
		execFn = ExecBinary
	}

	res, _, ok := resolveActiveNode(ctx, workDir, stderr)
	if !ok {
		return 1
	}

	env := PrependPath(os.Environ(), res.BinDir)
	return invokeExec(res.NodeBin, args, env, stderr, execFn)
}

// RunBundledCLIShim resolves (and installs if missing) the active Node.js
// toolchain for workDir, locates the bundled "npm" or "npx" CLI entrypoint,
// prepends the toolchain bin directory to PATH, and delegates execution to
// execFn without emitting warnings or hints.
func RunBundledCLIShim(ctx context.Context, tool string, args []string, workDir string, stderr io.Writer, execFn ExecFunc) int {
	if ctx == nil {
		ctx = context.Background()
	}
	if stderr == nil {
		stderr = os.Stderr
	}
	if execFn == nil {
		execFn = ExecBinary
	}

	relCLIPath, err := toolchain.CurrentPlatform().BundledCLIRelPath(tool)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "n1: %v\n", err)
		return 1
	}

	res, exePath, ok := resolveActiveNode(ctx, workDir, stderr)
	if !ok {
		return 1
	}

	env := PrependPath(os.Environ(), res.BinDir)

	if strings.TrimSpace(res.Dir) != "" {
		cliJS := filepath.Join(res.Dir, relCLIPath)
		if isExistingFile(cliJS) {
			cliArgs := make([]string, 0, len(args)+1)
			cliArgs = append(cliArgs, cliJS)
			cliArgs = append(cliArgs, args...)
			return invokeExec(res.NodeBin, cliArgs, env, stderr, execFn)
		}
	}

	if runtime.GOOS != "windows" && strings.TrimSpace(res.BinDir) != "" {
		fallbackBin := filepath.Join(res.BinDir, tool)
		if isExistingFile(fallbackBin) {
			if exePath != "" && sameExecutablePath(fallbackBin, exePath) {
				_, _ = fmt.Fprintf(stderr, "n1: refusing to exec self (%s)\n", fallbackBin)
				return 1
			}
			return invokeExec(fallbackBin, args, env, stderr, execFn)
		}
	}

	_, _ = fmt.Fprintf(stderr, "n1: bundled %s not found in Node.js v%s (%s)\n", tool, res.Version, res.Dir)
	return 1
}

func resolveActiveNode(ctx context.Context, workDir string, stderr io.Writer) (*toolchain.ActiveResolution, string, bool) {
	cfg, err := config.Load()
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "n1: %v\n", err)
		return nil, "", false
	}

	mgr := toolchain.NewManager(cfg)
	mgr.ProgressWriter = stderr
	res, err := mgr.EnsureActive(ctx, workDir, stderr)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "n1: %v\n", err)
		return nil, "", false
	}
	if res == nil || strings.TrimSpace(res.NodeBin) == "" {
		_, _ = fmt.Fprintln(stderr, "n1: failed to resolve active node binary")
		return nil, "", false
	}

	exePath, exeErr := os.Executable()
	if exeErr != nil {
		exePath = ""
	}
	if exePath != "" && sameExecutablePath(res.NodeBin, exePath) {
		_, _ = fmt.Fprintf(stderr, "n1: refusing to exec self (%s)\n", res.NodeBin)
		return nil, "", false
	}

	return res, exePath, true
}

func invokeExec(binary string, args, env []string, stderr io.Writer, execFn ExecFunc) int {
	code, err := execFn(binary, args, env)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "n1: exec %s: %v\n", binary, err)
		if code != 0 {
			return code
		}
		return 1
	}
	return code
}

func isExistingFile(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.Mode().IsRegular()
}

func samePathDir(a, b string) bool {
	ca := filepath.Clean(a)
	cb := filepath.Clean(b)
	if runtime.GOOS == "windows" {
		return strings.EqualFold(ca, cb)
	}
	return ca == cb
}

func sameExecutablePath(a, b string) bool {
	ca := resolveCanonicalPath(a)
	cb := resolveCanonicalPath(b)
	if runtime.GOOS == "windows" {
		if strings.EqualFold(ca, cb) {
			return true
		}
	} else if ca == cb {
		return true
	}

	fiA, errA := os.Stat(ca)
	fiB, errB := os.Stat(cb)
	if errA == nil && errB == nil {
		return os.SameFile(fiA, fiB)
	}
	return false
}

func resolveCanonicalPath(p string) string {
	if abs, err := filepath.Abs(p); err == nil {
		p = abs
	}
	if realPath, err := filepath.EvalSymlinks(p); err == nil {
		p = realPath
	}
	return filepath.Clean(p)
}
