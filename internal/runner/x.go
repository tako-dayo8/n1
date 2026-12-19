package runner

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/tako-dayo8/n1/internal/config"
	"github.com/tako-dayo8/n1/internal/lockfile"
	"github.com/tako-dayo8/n1/internal/pkgmgr"
	"github.com/tako-dayo8/n1/internal/platform"
	"github.com/tako-dayo8/n1/internal/project"
	"github.com/tako-dayo8/n1/internal/registry"
	"github.com/tako-dayo8/n1/internal/resolver"
)

const xReadyMarker = ".n1x-ready.v3"

// RunX executes a package binary. When no explicit version range is specified
// and a matching binary exists in the current project's node_modules/.bin, that
// local binary is preferred. Otherwise, an isolated environment is materialized
// (and cached for reuse) under Config.XCacheDir() and executed with the active
// Node.js toolchain on PATH.
func (r *Runner) RunX(ctx context.Context, startDir, pkgSpec string, args []string) error {
	if err := r.requireConfig(); err != nil {
		return err
	}
	if ctx == nil {
		ctx = context.Background()
	}

	pkgName, versionRange, err := resolver.ParsePackageSpec(pkgSpec)
	if err != nil {
		return err
	}

	defaultCmd := registry.DefaultBinName(pkgName)
	workDir, err := resolveWorkDir(startDir)
	if err != nil {
		return err
	}

	stderr := r.stderr()
	nodeRes, err := r.toolchain().EnsureActive(ctx, workDir, stderr)
	if err != nil {
		return err
	}
	if nodeRes == nil {
		return errors.New("failed to resolve active Node.js toolchain")
	}

	// Priority 1: local project node_modules/.bin (only when no version range is specified).
	if versionRange == "" {
		if projectDir, findErr := project.FindRoot(workDir); findErr == nil {
			localBinDir := filepath.Join(projectDir, "node_modules", ".bin")
			if binPath, ok := findBinExecutable(localBinDir, defaultCmd); ok {
				cmd := exec.CommandContext(ctx, binPath, args...)
				cmd.Dir = workDir
				cmd.Env = buildExecEnv(nodeRes.BinDir, localBinDir)
				cmd.Stdin = r.stdin()
				cmd.Stdout = r.stdout()
				cmd.Stderr = stderr
				return runCmd(ctx, cmd, fmt.Sprintf("run %q", defaultCmd))
			}
		}
	}

	// Priority 2: ephemeral isolated cache under ~/.n1/cache/x/<encoded-pkg>@<resolved-ver>/.
	if err := r.Config.EnsureDirs(); err != nil {
		return err
	}

	pm := r.pkgMgr()
	meta, err := pm.Registry.FetchPackageMeta(ctx, pkgName)
	if err != nil {
		return fmt.Errorf("fetch metadata for %q: %w", pkgName, err)
	}

	vm, err := resolver.MatchVersion(versionRange, meta)
	if err != nil {
		return fmt.Errorf("resolve %s: %w", pkgSpec, err)
	}

	resolvedVer := strings.TrimSpace(vm.Version)
	if err := validateResolvedVersion(resolvedVer); err != nil {
		return fmt.Errorf("package %q: %w", pkgName, err)
	}

	envDir, err := r.ensureXEnv(ctx, pm, pkgName, resolvedVer, meta)
	if err != nil {
		return err
	}

	envBinDir := filepath.Join(envDir, "node_modules", ".bin")
	binPath, ok := findBinExecutable(envBinDir, defaultCmd)
	if !ok && len(vm.Bin) == 1 {
		for cmdName := range vm.Bin {
			if p, found := findBinExecutable(envBinDir, cmdName); found {
				binPath = p
				ok = true
			}
		}
	}
	if !ok {
		avail := availableBinNames(vm.Bin)
		if len(avail) > 0 {
			return fmt.Errorf("%w for %s@%s (tried %q; available: %s)", ErrBinNotFound, pkgName, resolvedVer, defaultCmd, strings.Join(avail, ", "))
		}
		return fmt.Errorf("%w for %s@%s", ErrBinNotFound, pkgName, resolvedVer)
	}

	cmd := exec.CommandContext(ctx, binPath, args...)
	cmd.Dir = workDir
	cmd.Env = buildExecEnv(nodeRes.BinDir, envBinDir)
	cmd.Stdin = r.stdin()
	cmd.Stdout = r.stdout()
	cmd.Stderr = stderr

	return runCmd(ctx, cmd, fmt.Sprintf("run %s@%s", pkgName, resolvedVer))
}

func (r *Runner) ensureXEnv(
	ctx context.Context,
	pm *pkgmgr.Manager,
	pkgName string,
	resolvedVer string,
	prefetched *registry.PackageMeta,
) (string, error) {
	xCacheDir := filepath.Clean(r.Config.XCacheDir())
	envDir := filepath.Join(xCacheDir, fmt.Sprintf("%s@%s", config.EncodePackageName(pkgName), resolvedVer))
	if filepath.Dir(filepath.Clean(envDir)) != xCacheDir {
		return "", fmt.Errorf("invalid n1x cache path for %s@%s", pkgName, resolvedVer)
	}

	readyFile := filepath.Join(envDir, xReadyMarker)
	if fileExistsNonDir(readyFile) {
		return envDir, nil
	}

	host := pm.Platform
	if host.IsZero() {
		var err error
		host, err = platform.Detect()
		if err != nil {
			return "", err
		}
	}

	fetcher := resolver.MetaFetcher(pm.Registry)
	if prefetched != nil {
		fetcher = &prefetchedMetaFetcher{
			base:    pm.Registry,
			pkgName: pkgName,
			meta:    prefetched,
		}
	}

	res, err := resolver.ResolveGraph(ctx, fetcher, resolver.RootDeps{
		Required: map[string]string{pkgName: resolvedVer},
	}, pm.Concurrency)
	if err != nil {
		return "", err
	}
	if pm.ProgressWriter != nil {
		for _, w := range res.Warnings {
			if strings.HasPrefix(strings.ToLower(w), "warning:") {
				_, _ = fmt.Fprintf(pm.ProgressWriter, "%s\n", w)
				continue
			}
			_, _ = fmt.Fprintf(pm.ProgressWriter, "Warning: %s\n", w)
		}
	}

	pkgs := make([]lockfile.Package, 0, len(res.Packages))
	for _, p := range res.Packages {
		pkgs = append(pkgs, p)
	}

	graph, _, err := pkgmgr.BuildLinkerGraph(res.RootResolved, pkgs, pm.Store, host)
	if err != nil {
		return "", err
	}

	filteredPkgs := make([]lockfile.Package, 0, len(graph.Packages))
	for _, p := range pkgs {
		if _, ok := graph.Packages[lockfile.PackageKey(p.Name, p.Version)]; ok {
			filteredPkgs = append(filteredPkgs, p)
		}
	}

	if _, err := pm.EnsurePackages(ctx, filteredPkgs); err != nil {
		return "", err
	}

	stageDir, err := os.MkdirTemp(r.Config.TmpDir(), "n1x-env-*")
	if err != nil {
		return "", fmt.Errorf("create n1x staging directory: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			_ = os.RemoveAll(stageDir)
		}
	}()

	if err := pm.Linker.Link(stageDir, graph); err != nil {
		return "", fmt.Errorf("link n1x environment for %s@%s: %w", pkgName, resolvedVer, err)
	}

	stageReady := filepath.Join(stageDir, xReadyMarker)
	if err := os.WriteFile(stageReady, []byte(resolvedVer+"\n"), 0o644); err != nil {
		return "", fmt.Errorf("write n1x ready marker: %w", err)
	}

	if err := os.MkdirAll(xCacheDir, 0o755); err != nil {
		return "", fmt.Errorf("create n1x cache directory %s: %w", xCacheDir, err)
	}

	if err := os.Rename(stageDir, envDir); err != nil {
		if fileExistsNonDir(readyFile) {
			return envDir, nil
		}
		// Remove any incomplete/corrupt target directory and retry commit once.
		_ = os.RemoveAll(envDir)
		if retryErr := os.Rename(stageDir, envDir); retryErr != nil {
			if fileExistsNonDir(readyFile) {
				return envDir, nil
			}
			return "", fmt.Errorf("commit n1x environment %s: %w", envDir, retryErr)
		}
	}
	committed = true
	return envDir, nil
}

type prefetchedMetaFetcher struct {
	base    resolver.MetaFetcher
	pkgName string
	meta    *registry.PackageMeta
}

var _ resolver.VersionMetaFetcher = (*prefetchedMetaFetcher)(nil)

func (f *prefetchedMetaFetcher) FetchPackageMeta(ctx context.Context, pkgName string) (*registry.PackageMeta, error) {
	if pkgName == f.pkgName && f.meta != nil {
		return f.meta, nil
	}
	return f.base.FetchPackageMeta(ctx, pkgName)
}

func (f *prefetchedMetaFetcher) FetchVersionMeta(ctx context.Context, pkgName, version string) (*registry.VersionMeta, error) {
	if vf, ok := f.base.(resolver.VersionMetaFetcher); ok {
		return vf.FetchVersionMeta(ctx, pkgName, version)
	}
	meta, err := f.FetchPackageMeta(ctx, pkgName)
	if err != nil {
		return nil, err
	}
	vm, err := resolver.MatchVersion(version, meta)
	if err != nil {
		return nil, err
	}
	return &vm, nil
}

func resolveWorkDir(startDir string) (string, error) {
	dir := strings.TrimSpace(startDir)
	if dir == "" {
		var err error
		dir, err = os.Getwd()
		if err != nil {
			return "", fmt.Errorf("get working directory: %w", err)
		}
	}
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return "", fmt.Errorf("resolve working directory %q: %w", dir, err)
	}
	return filepath.Clean(absDir), nil
}

func validateResolvedVersion(ver string) error {
	if ver == "" || ver == "." || ver == ".." {
		return fmt.Errorf("invalid resolved version %q", ver)
	}
	if strings.ContainsAny(ver, `/\`+"\x00\r\n") || strings.Contains(ver, "..") {
		return fmt.Errorf("invalid resolved version %q", ver)
	}
	return nil
}

func availableBinNames(bins map[string]string) []string {
	if len(bins) == 0 {
		return nil
	}
	names := make([]string, 0, len(bins))
	for k := range bins {
		names = append(names, k)
	}
	slices.Sort(names)
	return names
}
