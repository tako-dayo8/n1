package pkgmgr

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"
	"sync/atomic"

	"golang.org/x/sync/errgroup"

	"github.com/tako-dayo8/n1/internal/audit"
	"github.com/tako-dayo8/n1/internal/config"
	"github.com/tako-dayo8/n1/internal/linker"
	"github.com/tako-dayo8/n1/internal/lockfile"
	"github.com/tako-dayo8/n1/internal/platform"
	"github.com/tako-dayo8/n1/internal/project"
	"github.com/tako-dayo8/n1/internal/registry"
	"github.com/tako-dayo8/n1/internal/resolver"
	"github.com/tako-dayo8/n1/internal/store"
)

var (
	// ErrFrozenLockfile indicates that n1.lock is missing, unreadable, or out of
	// sync with package.json when --frozen-lockfile is requested.
	ErrFrozenLockfile = errors.New("n1.lock is missing or out of sync with package.json")

	// ErrPackageNotInManifest indicates that a package requested for removal,
	// update, or outdated inspection is not declared in package.json.
	ErrPackageNotInManifest = errors.New("package not found in package.json")

	// ErrUnsupportedPlatform indicates that a required package does not support
	// the target host OS, CPU architecture, or C library.
	ErrUnsupportedPlatform = errors.New("does not support this platform")
)

// GraphReport summarizes filtering performed while building a linker.Graph.
type GraphReport struct {
	SkippedOptional int
}

// Manager orchestrates dependency resolution, tarball caching, lockfile
// management, and node_modules linking for a project.
type Manager struct {
	Config         *config.Config
	Registry       *registry.Client
	AuditClient    *audit.Client
	Store          *store.Store
	Linker         linker.Linker
	Platform       platform.Platform
	Concurrency    int
	ProgressWriter io.Writer
}

// NewManager constructs a Manager configured from cfg with default registry,
// audit client, store, hoisted linker, and concurrency settings.
func NewManager(cfg *config.Config) *Manager {
	if cfg == nil {
		return &Manager{
			Linker:      linker.NewHoistedLinker(),
			Concurrency: resolver.DefaultConcurrency,
		}
	}
	return &Manager{
		Config:      cfg,
		Registry:    registry.NewClient(cfg.Registry, cfg.MetadataCacheDir()),
		AuditClient: audit.NewClient(cfg.Registry),
		Store:       store.New(cfg.StoreDir(), cfg.TmpDir()),
		Linker:      linker.NewHoistedLinker(),
		Concurrency: resolver.DefaultConcurrency,
	}
}

// AddResult describes the outcome of a Manager.Add operation.
type AddResult struct {
	ProjectDir    string
	Added         map[string]string // package name -> declared range written to package.json
	TotalPackages int
	Downloaded    int
}

// InstallResult describes the outcome of a Manager.Install operation.
type InstallResult struct {
	ProjectDir    string
	FromLockfile  bool
	TotalPackages int
	Downloaded    int
}

// RemoveResult describes the outcome of a Manager.Remove operation.
type RemoveResult struct {
	ProjectDir    string
	Removed       []string
	TotalPackages int
}

// Install materializes node_modules for the project containing startDir.
// When n1.lock exists and matches package.json, it installs directly from the
// lockfile; otherwise it re-resolves dependencies and updates n1.lock (unless
// frozen is true, in which case it returns ErrFrozenLockfile).
func (m *Manager) Install(ctx context.Context, startDir string, frozen bool) (*InstallResult, error) {
	ctx, reg, st, lnk, conc, err := m.prepare(ctx)
	if err != nil {
		return nil, err
	}

	if err := m.Config.EnsureDirs(); err != nil {
		return nil, err
	}

	projectDir, err := project.FindRoot(startDir)
	if err != nil {
		return nil, err
	}

	pkg, err := project.ReadPackageJSON(projectDir)
	if err != nil {
		return nil, err
	}

	lf, lfErr := lockfile.Read(projectDir)
	if lfErr == nil && lf.MatchesManifest(pkg) {
		host, err := resolveHostPlatform(m.Platform)
		if err != nil {
			return nil, err
		}

		graph, report, err := BuildLinkerGraph(lf.Root.Resolved, lf.Packages, st, host)
		if err != nil {
			return nil, err
		}

		filteredPkgs := filterPackagesForGraph(lf.Packages, graph)
		downloaded, err := m.downloadMissing(ctx, reg, st, conc, filteredPkgs)
		if err != nil {
			return nil, err
		}

		m.logLinking(len(graph.Packages), report.SkippedOptional, host)
		if err := lnk.Link(projectDir, graph); err != nil {
			return nil, fmt.Errorf("link node_modules: %w", err)
		}

		return &InstallResult{
			ProjectDir:    projectDir,
			FromLockfile:  true,
			TotalPackages: len(graph.Packages),
			Downloaded:    downloaded,
		}, nil
	}

	var verErr *lockfile.VersionError
	isVersionMismatch := errors.As(lfErr, &verErr)

	if frozen {
		if isVersionMismatch {
			return nil, fmt.Errorf("%w: %w; re-run \"n1 install\" without --frozen-lockfile to regenerate it", ErrFrozenLockfile, lfErr)
		}
		if lfErr != nil {
			return nil, fmt.Errorf("%w: %w", ErrFrozenLockfile, lfErr)
		}
		return nil, fmt.Errorf("%w: package.json dependencies do not match %s", ErrFrozenLockfile, lockfile.LockfileName)
	}

	host, err := resolveHostPlatform(m.Platform)
	if err != nil {
		return nil, err
	}

	if isVersionMismatch {
		wantVer := verErr.Want
		if wantVer == 0 {
			wantVer = lockfile.CurrentVersion
		}
		m.progressf("%s uses version %d (current is %d); re-resolving dependencies...\n",
			lockfile.LockfileName, verErr.Got, wantVer)
	}

	rootDeps := rootDepsFromPackageJSON(pkg)
	if hasAnyRootDeps(rootDeps) {
		m.progressf("Resolving dependencies...\n")
	}

	res, err := resolver.ResolveGraph(ctx, reg, rootDeps, conc)
	if err != nil {
		return nil, err
	}
	m.emitWarnings(res.Warnings)

	lf = buildLockfile(pkg, res)
	graph, report, err := BuildLinkerGraph(lf.Root.Resolved, lf.Packages, st, host)
	if err != nil {
		return nil, err
	}

	filteredPkgs := filterPackagesForGraph(lf.Packages, graph)
	downloaded, err := m.downloadMissing(ctx, reg, st, conc, filteredPkgs)
	if err != nil {
		return nil, err
	}

	m.logLinking(len(graph.Packages), report.SkippedOptional, host)
	if err := lnk.Link(projectDir, graph); err != nil {
		return nil, fmt.Errorf("link node_modules: %w", err)
	}

	if err := lockfile.Write(projectDir, lf); err != nil {
		return nil, err
	}

	return &InstallResult{
		ProjectDir:    projectDir,
		FromLockfile:  false,
		TotalPackages: len(graph.Packages),
		Downloaded:    downloaded,
	}, nil
}

// Add resolves and adds specs to package.json (dependencies or devDependencies
// when saveDev is true), updates node_modules and n1.lock, and writes
// package.json only after download and linking succeed.
func (m *Manager) Add(ctx context.Context, startDir string, specs []string, saveDev bool) (*AddResult, error) {
	ctx, reg, st, lnk, conc, err := m.prepare(ctx)
	if err != nil {
		return nil, err
	}

	if len(specs) == 0 {
		return nil, errors.New("at least one package specification is required")
	}

	type parsedSpec struct {
		name     string
		rawRange string
	}
	parsed := make([]parsedSpec, 0, len(specs))
	for _, spec := range specs {
		name, rawRange, err := resolver.ParsePackageSpec(spec)
		if err != nil {
			return nil, err
		}
		parsed = append(parsed, parsedSpec{
			name:     name,
			rawRange: rawRange,
		})
	}

	if err := m.Config.EnsureDirs(); err != nil {
		return nil, err
	}

	projectDir, err := project.FindRoot(startDir)
	if err != nil {
		return nil, err
	}

	pkg, err := project.ReadPackageJSON(projectDir)
	if err != nil {
		return nil, err
	}

	host, err := resolveHostPlatform(m.Platform)
	if err != nil {
		return nil, err
	}

	nextPkg := clonePackageJSON(pkg)
	added := make(map[string]string, len(parsed))
	prefetched := make(map[string]*registry.PackageMeta)

	m.progressf("Resolving dependencies...\n")

	for _, ps := range parsed {
		declaredRange := ps.rawRange
		if declaredRange == "" {
			meta, ok := prefetched[ps.name]
			if !ok {
				var err error
				meta, err = reg.FetchPackageMeta(ctx, ps.name)
				if err != nil {
					return nil, fmt.Errorf("fetch metadata for %q: %w", ps.name, err)
				}
				prefetched[ps.name] = meta
			}
			vm, err := resolver.MatchVersion("latest", meta)
			if err != nil {
				return nil, fmt.Errorf("resolve latest version for %q: %w", ps.name, err)
			}
			ver := strings.TrimSpace(vm.Version)
			if ver == "" {
				return nil, fmt.Errorf("resolved empty version for %q", ps.name)
			}
			declaredRange = "^" + ver
		}

		if saveDev {
			if nextPkg.DevDependencies == nil {
				nextPkg.DevDependencies = make(map[string]string)
			}
			nextPkg.DevDependencies[ps.name] = declaredRange
			delete(nextPkg.Dependencies, ps.name)
			if len(nextPkg.Dependencies) == 0 {
				nextPkg.Dependencies = nil
			}
		} else {
			if nextPkg.Dependencies == nil {
				nextPkg.Dependencies = make(map[string]string)
			}
			nextPkg.Dependencies[ps.name] = declaredRange
			delete(nextPkg.DevDependencies, ps.name)
			if len(nextPkg.DevDependencies) == 0 {
				nextPkg.DevDependencies = nil
			}
		}
		delete(nextPkg.OptionalDependencies, ps.name)
		if len(nextPkg.OptionalDependencies) == 0 {
			nextPkg.OptionalDependencies = nil
		}
		added[ps.name] = declaredRange
	}

	fetcher := resolver.MetaFetcher(reg)
	if len(prefetched) > 0 {
		fetcher = &prefetchedMetaFetcher{
			base:       reg,
			prefetched: prefetched,
		}
	}

	res, err := resolver.ResolveGraph(ctx, fetcher, rootDepsFromPackageJSON(nextPkg), conc)
	if err != nil {
		return nil, err
	}
	m.emitWarnings(res.Warnings)

	lf := buildLockfile(nextPkg, res)
	graph, report, err := BuildLinkerGraph(lf.Root.Resolved, lf.Packages, st, host)
	if err != nil {
		return nil, err
	}

	filteredPkgs := filterPackagesForGraph(lf.Packages, graph)
	downloaded, err := m.downloadMissing(ctx, reg, st, conc, filteredPkgs)
	if err != nil {
		return nil, err
	}

	m.logLinking(len(graph.Packages), report.SkippedOptional, host)
	if err := lnk.Link(projectDir, graph); err != nil {
		return nil, fmt.Errorf("link node_modules: %w", err)
	}

	if err := lockfile.Write(projectDir, lf); err != nil {
		return nil, err
	}
	if err := project.WritePackageJSON(projectDir, nextPkg); err != nil {
		return nil, err
	}

	return &AddResult{
		ProjectDir:    projectDir,
		Added:         added,
		TotalPackages: len(graph.Packages),
		Downloaded:    downloaded,
	}, nil
}

// Remove deletes the specified packages from package.json, re-resolves the
// remaining dependency graph, rebuilds node_modules (pruning orphaned
// transitive dependencies), and atomically updates n1.lock and package.json.
func (m *Manager) Remove(ctx context.Context, startDir string, names []string) (*RemoveResult, error) {
	ctx, reg, st, lnk, conc, err := m.prepare(ctx)
	if err != nil {
		return nil, err
	}

	if len(names) == 0 {
		return nil, errors.New("at least one package name is required")
	}

	cleaned := make([]string, 0, len(names))
	seen := make(map[string]bool, len(names))
	for _, raw := range names {
		name := strings.TrimSpace(raw)
		if name == "" {
			return nil, errors.New("package name must not be empty")
		}
		if seen[name] {
			continue
		}
		seen[name] = true
		cleaned = append(cleaned, name)
	}

	projectDir, err := project.FindRoot(startDir)
	if err != nil {
		return nil, err
	}

	pkg, err := project.ReadPackageJSON(projectDir)
	if err != nil {
		return nil, err
	}

	nextPkg := clonePackageJSON(pkg)
	for _, name := range cleaned {
		if !isPackageDeclared(nextPkg, name) {
			return nil, fmt.Errorf("%q: %w", name, ErrPackageNotInManifest)
		}
	}

	for _, name := range cleaned {
		delete(nextPkg.Dependencies, name)
		delete(nextPkg.DevDependencies, name)
		delete(nextPkg.OptionalDependencies, name)
		delete(nextPkg.PeerDependencies, name)
		delete(nextPkg.PeerDependenciesMeta, name)
	}
	if len(nextPkg.Dependencies) == 0 {
		nextPkg.Dependencies = nil
	}
	if len(nextPkg.DevDependencies) == 0 {
		nextPkg.DevDependencies = nil
	}
	if len(nextPkg.OptionalDependencies) == 0 {
		nextPkg.OptionalDependencies = nil
	}
	if len(nextPkg.PeerDependencies) == 0 {
		nextPkg.PeerDependencies = nil
	}
	if len(nextPkg.PeerDependenciesMeta) == 0 {
		nextPkg.PeerDependenciesMeta = nil
	}

	if err := m.Config.EnsureDirs(); err != nil {
		return nil, err
	}

	host, err := resolveHostPlatform(m.Platform)
	if err != nil {
		return nil, err
	}

	remainingRootDeps := rootDepsFromPackageJSON(nextPkg)
	if hasAnyRootDeps(remainingRootDeps) {
		m.progressf("Resolving dependencies...\n")
	}

	res, err := resolver.ResolveGraph(ctx, reg, remainingRootDeps, conc)
	if err != nil {
		return nil, err
	}
	m.emitWarnings(res.Warnings)

	lf := buildLockfile(nextPkg, res)
	graph, report, err := BuildLinkerGraph(lf.Root.Resolved, lf.Packages, st, host)
	if err != nil {
		return nil, err
	}

	filteredPkgs := filterPackagesForGraph(lf.Packages, graph)
	if _, err := m.downloadMissing(ctx, reg, st, conc, filteredPkgs); err != nil {
		return nil, err
	}

	m.logLinking(len(graph.Packages), report.SkippedOptional, host)
	if err := lnk.Link(projectDir, graph); err != nil {
		return nil, fmt.Errorf("link node_modules: %w", err)
	}

	if err := lockfile.Write(projectDir, lf); err != nil {
		return nil, err
	}
	if err := project.WritePackageJSON(projectDir, nextPkg); err != nil {
		return nil, err
	}

	return &RemoveResult{
		ProjectDir:    projectDir,
		Removed:       cleaned,
		TotalPackages: len(graph.Packages),
	}, nil
}

// EnsurePackages ensures all packages in pkgs are present in the local package
// store, downloading and extracting any missing tarballs in parallel.
func (m *Manager) EnsurePackages(ctx context.Context, pkgs []lockfile.Package) (int, error) {
	ctx, reg, st, _, conc, err := m.prepare(ctx)
	if err != nil {
		return 0, err
	}
	if err := m.Config.EnsureDirs(); err != nil {
		return 0, err
	}
	return m.downloadMissing(ctx, reg, st, conc, pkgs)
}

func (m *Manager) prepare(ctx context.Context) (context.Context, *registry.Client, *store.Store, linker.Linker, int, error) {
	if m == nil {
		return nil, nil, nil, nil, 0, errors.New("package manager is nil")
	}
	if m.Config == nil {
		return nil, nil, nil, nil, 0, errors.New("package manager config is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}

	reg := m.Registry
	if reg == nil {
		reg = registry.NewClient(m.Config.Registry, m.Config.MetadataCacheDir())
	}

	st := m.Store
	if st == nil {
		st = store.New(m.Config.StoreDir(), m.Config.TmpDir())
	}

	lnk := m.Linker
	if lnk == nil {
		lnk = linker.NewHoistedLinker()
	}

	conc := m.Concurrency
	if conc <= 0 {
		conc = resolver.DefaultConcurrency
	}

	return ctx, reg, st, lnk, conc, nil
}

func (m *Manager) downloadMissing(
	ctx context.Context,
	reg *registry.Client,
	st *store.Store,
	concurrency int,
	pkgs []lockfile.Package,
) (int, error) {
	seen := make(map[string]bool, len(pkgs))
	missing := make([]lockfile.Package, 0, len(pkgs))
	for _, p := range pkgs {
		key := lockfile.PackageKey(p.Name, p.Version)
		if seen[key] {
			continue
		}
		seen[key] = true
		if !st.Has(p.Name, p.Version) {
			missing = append(missing, p)
		}
	}

	if len(missing) == 0 {
		return 0, nil
	}

	m.progressf("Downloading %d package(s)...\n", len(missing))

	tmpDir := m.Config.TmpDir()
	if strings.TrimSpace(tmpDir) == "" {
		tmpDir = st.TmpDir
	}

	var downloaded atomic.Int64
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(concurrency)

	for _, p := range missing {
		pkg := p
		g.Go(func() error {
			if err := gctx.Err(); err != nil {
				return err
			}

			tmpFile, err := os.CreateTemp(tmpDir, "tarball-*.tgz")
			if err != nil {
				return fmt.Errorf("create temp tarball for %s@%s: %w", pkg.Name, pkg.Version, err)
			}
			tmpPath := tmpFile.Name()
			defer os.Remove(tmpPath)

			if err := tmpFile.Close(); err != nil {
				return fmt.Errorf("close temp tarball for %s@%s: %w", pkg.Name, pkg.Version, err)
			}

			if err := reg.DownloadTarball(gctx, pkg.Resolved, tmpPath); err != nil {
				return fmt.Errorf("download %s@%s: %w", pkg.Name, pkg.Version, err)
			}

			if _, err := st.PutTarball(pkg.Name, pkg.Version, tmpPath, pkg.Integrity); err != nil {
				return fmt.Errorf("store %s@%s: %w", pkg.Name, pkg.Version, err)
			}

			downloaded.Add(1)
			return nil
		})
	}

	if err := g.Wait(); err != nil {
		return 0, err
	}

	return int(downloaded.Load()), nil
}

func (m *Manager) progressf(format string, args ...any) {
	if m == nil || m.ProgressWriter == nil {
		return
	}
	_, _ = fmt.Fprintf(m.ProgressWriter, format, args...)
}

func (m *Manager) emitWarnings(warnings []string) {
	for _, w := range warnings {
		if strings.HasPrefix(strings.ToLower(w), "warning:") {
			m.progressf("%s\n", w)
			continue
		}
		m.progressf("Warning: %s\n", w)
	}
}

func (m *Manager) logLinking(linkedCount, skippedOptional int, host platform.Platform) {
	if skippedOptional > 0 {
		m.progressf("Linking %d package(s) (%d platform-specific optional package(s) skipped for %s)...\n",
			linkedCount, skippedOptional, host.String())
		return
	}
	if linkedCount > 0 {
		m.progressf("Linking %d package(s)...\n", linkedCount)
	}
}

type prefetchedMetaFetcher struct {
	base       resolver.MetaFetcher
	prefetched map[string]*registry.PackageMeta
}

var _ resolver.VersionMetaFetcher = (*prefetchedMetaFetcher)(nil)

func (f *prefetchedMetaFetcher) FetchPackageMeta(ctx context.Context, pkgName string) (*registry.PackageMeta, error) {
	if meta, ok := f.prefetched[pkgName]; ok && meta != nil {
		return meta, nil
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

func resolveHostPlatform(p platform.Platform) (platform.Platform, error) {
	if !p.IsZero() {
		return p, nil
	}
	return platform.Detect()
}

func mergeRootDeps(pkg *project.PackageJSON) map[string]string {
	if pkg == nil {
		return nil
	}
	total := len(pkg.Dependencies) + len(pkg.DevDependencies)
	if total == 0 {
		return nil
	}
	merged := make(map[string]string, total)
	for k, v := range pkg.DevDependencies {
		merged[k] = v
	}
	for k, v := range pkg.Dependencies {
		merged[k] = v
	}
	return merged
}

func (m *Manager) auditClient() *audit.Client {
	if m != nil && m.AuditClient != nil {
		return m.AuditClient
	}
	regURL := ""
	if m != nil && m.Registry != nil {
		regURL = strings.TrimSpace(m.Registry.RegistryURL)
	}
	if regURL == "" && m != nil && m.Config != nil {
		regURL = strings.TrimSpace(m.Config.Registry)
	}
	return audit.NewClient(regURL)
}

func convertPeerMetaToRegistry(meta map[string]project.PeerDepMeta) map[string]registry.PeerDepMeta {
	if len(meta) == 0 {
		return nil
	}
	out := make(map[string]registry.PeerDepMeta, len(meta))
	for k, v := range meta {
		if !v.Optional {
			continue
		}
		out[k] = registry.PeerDepMeta{Optional: true}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func convertPeerMetaToLockfile(meta map[string]project.PeerDepMeta) map[string]lockfile.PeerDepMeta {
	if len(meta) == 0 {
		return nil
	}
	out := make(map[string]lockfile.PeerDepMeta, len(meta))
	for k, v := range meta {
		if !v.Optional {
			continue
		}
		out[k] = lockfile.PeerDepMeta{Optional: true}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func rootDepsFromPackageJSON(pkg *project.PackageJSON) resolver.RootDeps {
	if pkg == nil {
		return resolver.RootDeps{}
	}
	return resolver.RootDeps{
		Required: mergeRootDeps(pkg),
		Optional: pkg.OptionalDependencies,
		Peer:     pkg.PeerDependencies,
		PeerMeta: convertPeerMetaToRegistry(pkg.PeerDependenciesMeta),
	}
}

func hasAnyRootDeps(rootDeps resolver.RootDeps) bool {
	return len(rootDeps.Required) > 0 || len(rootDeps.Optional) > 0 || len(rootDeps.Peer) > 0
}

func buildLockfile(pkg *project.PackageJSON, res *resolver.Result) *lockfile.Lockfile {
	lf := &lockfile.Lockfile{
		LockfileVersion: lockfile.CurrentVersion,
		Root: lockfile.Root{
			Name:                 pkg.Name,
			Dependencies:         cloneNonEmptyMap(pkg.Dependencies),
			DevDependencies:      cloneNonEmptyMap(pkg.DevDependencies),
			OptionalDependencies: cloneNonEmptyMap(pkg.OptionalDependencies),
			PeerDependencies:     cloneNonEmptyMap(pkg.PeerDependencies),
			PeerDependenciesMeta: convertPeerMetaToLockfile(pkg.PeerDependenciesMeta),
		},
	}
	if res != nil {
		lf.Root.Resolved = cloneNonEmptyMap(res.RootResolved)
		if len(res.Packages) > 0 {
			lf.Packages = make([]lockfile.Package, 0, len(res.Packages))
			for _, p := range res.Packages {
				lf.Packages = append(lf.Packages, lockfile.Package{
					Name:                 p.Name,
					Version:              p.Version,
					Resolved:             p.Resolved,
					Integrity:            p.Integrity,
					Optional:             p.Optional,
					OS:                   cloneNonEmptySlice(p.OS),
					CPU:                  cloneNonEmptySlice(p.CPU),
					Libc:                 cloneNonEmptySlice(p.Libc),
					Bin:                  cloneNonEmptyMap(p.Bin),
					Dependencies:         cloneNonEmptyMap(p.Dependencies),
					OptionalDependencies: cloneNonEmptyMap(p.OptionalDependencies),
					PeerDependencies:     cloneNonEmptyMap(p.PeerDependencies),
				})
			}
		}
	}
	lf.Normalize()
	return lf
}

// BuildLinkerGraph constructs a host-filtered linker.Graph from the resolved
// root dependencies and lockfile packages. Optional packages incompatible with
// host (along with descendants reachable only through them) are omitted and
// counted in GraphReport.SkippedOptional. Required packages incompatible with
// host return an error wrapping ErrUnsupportedPlatform.
func BuildLinkerGraph(
	rootResolved map[string]string,
	pkgs []lockfile.Package,
	st *store.Store,
	host platform.Platform,
) (linker.Graph, GraphReport, error) {
	resolvedHost, err := resolveHostPlatform(host)
	if err != nil {
		return linker.Graph{}, GraphReport{}, err
	}

	pkgMap := make(map[string]lockfile.Package, len(pkgs))
	for _, p := range pkgs {
		pkgMap[lockfile.PackageKey(p.Name, p.Version)] = p
	}

	graph := linker.Graph{
		Packages: make(map[string]linker.PackageNode),
	}
	var report GraphReport
	if len(rootResolved) == 0 {
		return graph, report, nil
	}

	rootDeps := make(map[string]string, len(rootResolved))
	visited := make(map[string]bool)
	skipped := make(map[string]bool)
	queue := make([]string, 0, len(rootResolved))

	checkPackage := func(name, version string) (lockfile.Package, bool, error) {
		key := lockfile.PackageKey(name, version)
		p, ok := pkgMap[key]
		if !ok {
			return lockfile.Package{}, false, fmt.Errorf("missing package %s in lockfile", key)
		}
		if !resolvedHost.Matches(p.OS, p.CPU, p.Libc) {
			if p.Optional {
				skipped[key] = true
				return lockfile.Package{}, false, nil
			}
			return lockfile.Package{}, false, fmt.Errorf(
				"package %s@%s %w: requires %s, host is %s",
				p.Name,
				p.Version,
				ErrUnsupportedPlatform,
				formatRequirements(p.OS, p.CPU, p.Libc),
				resolvedHost.String(),
			)
		}
		return p, true, nil
	}

	for _, name := range slices.Sorted(maps.Keys(rootResolved)) {
		ver := rootResolved[name]
		p, include, err := checkPackage(name, ver)
		if err != nil {
			return linker.Graph{}, GraphReport{}, err
		}
		if !include {
			continue
		}
		rootDeps[name] = ver
		key := lockfile.PackageKey(p.Name, p.Version)
		if !visited[key] {
			visited[key] = true
			queue = append(queue, key)
		}
	}

	for head := 0; head < len(queue); head++ {
		key := queue[head]
		p := pkgMap[key]

		var nodeDeps map[string]string
		addChild := func(depName, depVer string) error {
			child, include, err := checkPackage(depName, depVer)
			if err != nil {
				return err
			}
			if !include {
				return nil
			}
			if nodeDeps == nil {
				nodeDeps = make(map[string]string)
			}
			nodeDeps[depName] = depVer
			childKey := lockfile.PackageKey(child.Name, child.Version)
			if !visited[childKey] {
				visited[childKey] = true
				queue = append(queue, childKey)
			}
			return nil
		}

		for _, depName := range slices.Sorted(maps.Keys(p.Dependencies)) {
			if _, overriddenByOpt := p.OptionalDependencies[depName]; overriddenByOpt {
				continue
			}
			if err := addChild(depName, p.Dependencies[depName]); err != nil {
				return linker.Graph{}, GraphReport{}, err
			}
		}
		for _, optName := range slices.Sorted(maps.Keys(p.OptionalDependencies)) {
			if err := addChild(optName, p.OptionalDependencies[optName]); err != nil {
				return linker.Graph{}, GraphReport{}, err
			}
		}
		for _, peerName := range slices.Sorted(maps.Keys(p.PeerDependencies)) {
			peerVer := p.PeerDependencies[peerName]
			if peerName == p.Name && peerVer == p.Version {
				continue
			}
			if _, inDeps := p.Dependencies[peerName]; inDeps {
				continue
			}
			if _, inOpt := p.OptionalDependencies[peerName]; inOpt {
				continue
			}
			if err := addChild(peerName, peerVer); err != nil {
				return linker.Graph{}, GraphReport{}, err
			}
		}

		storeDir := ""
		if st != nil {
			storeDir = st.PackageDir(p.Name, p.Version)
		}
		graph.Packages[linker.PackageKey(p.Name, p.Version)] = linker.PackageNode{
			Name:         p.Name,
			Version:      p.Version,
			StoreDir:     storeDir,
			Bin:          cloneNonEmptyMap(p.Bin),
			Dependencies: nodeDeps,
		}
	}

	graph.RootDeps = cloneNonEmptyMap(rootDeps)
	report.SkippedOptional = len(skipped)
	return graph, report, nil
}

func filterPackagesForGraph(pkgs []lockfile.Package, graph linker.Graph) []lockfile.Package {
	if len(pkgs) == 0 || len(graph.Packages) == 0 {
		return nil
	}
	filtered := make([]lockfile.Package, 0, len(graph.Packages))
	for _, p := range pkgs {
		if _, ok := graph.Packages[lockfile.PackageKey(p.Name, p.Version)]; ok {
			filtered = append(filtered, p)
		}
	}
	return filtered
}

func formatRequirements(osList, cpuList, libcList []string) string {
	parts := make([]string, 0, 3)
	if len(osList) > 0 {
		parts = append(parts, fmt.Sprintf("os=%v", osList))
	}
	if len(cpuList) > 0 {
		parts = append(parts, fmt.Sprintf("cpu=%v", cpuList))
	}
	if len(libcList) > 0 {
		parts = append(parts, fmt.Sprintf("libc=%v", libcList))
	}
	if len(parts) == 0 {
		return "platform constraints"
	}
	return strings.Join(parts, " ")
}

func clonePackageJSON(pkg *project.PackageJSON) *project.PackageJSON {
	if pkg == nil {
		return &project.PackageJSON{}
	}
	cp := &project.PackageJSON{
		Name:                 pkg.Name,
		Version:              pkg.Version,
		Description:          pkg.Description,
		Private:              pkg.Private,
		Scripts:              maps.Clone(pkg.Scripts),
		Dependencies:         maps.Clone(pkg.Dependencies),
		DevDependencies:      maps.Clone(pkg.DevDependencies),
		OptionalDependencies: maps.Clone(pkg.OptionalDependencies),
		PeerDependencies:     maps.Clone(pkg.PeerDependencies),
		PeerDependenciesMeta: maps.Clone(pkg.PeerDependenciesMeta),
		Bin:                  pkg.Bin,
	}
	if pkg.Engines != nil {
		e := *pkg.Engines
		cp.Engines = &e
	}
	if len(pkg.Extra) > 0 {
		cp.Extra = make(map[string]json.RawMessage, len(pkg.Extra))
		for k, v := range pkg.Extra {
			cp.Extra[k] = bytes.Clone(v)
		}
	}
	return cp
}

func cloneNonEmptyMap(m map[string]string) map[string]string {
	if len(m) == 0 {
		return nil
	}
	return maps.Clone(m)
}

func cloneNonEmptySlice(s []string) []string {
	if len(s) == 0 {
		return nil
	}
	return slices.Clone(s)
}
