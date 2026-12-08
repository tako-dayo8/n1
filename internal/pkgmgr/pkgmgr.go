package pkgmgr

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"strings"
	"sync/atomic"

	"golang.org/x/sync/errgroup"

	"github.com/tako-dayo8/n1/internal/config"
	"github.com/tako-dayo8/n1/internal/linker"
	"github.com/tako-dayo8/n1/internal/lockfile"
	"github.com/tako-dayo8/n1/internal/project"
	"github.com/tako-dayo8/n1/internal/registry"
	"github.com/tako-dayo8/n1/internal/resolver"
	"github.com/tako-dayo8/n1/internal/store"
)

var (
	// ErrFrozenLockfile indicates that n1.lock is missing, unreadable, or out of
	// sync with package.json when --frozen-lockfile is requested.
	ErrFrozenLockfile = errors.New("n1.lock is missing or out of sync with package.json")

	// ErrPackageNotInManifest indicates that a package requested for removal is
	// not declared in package.json dependencies or devDependencies.
	ErrPackageNotInManifest = errors.New("package not found in package.json")
)

// Manager orchestrates dependency resolution, tarball caching, lockfile
// management, and node_modules linking for a project.
type Manager struct {
	Config         *config.Config
	Registry       *registry.Client
	Store          *store.Store
	Linker         linker.Linker
	Concurrency    int
	ProgressWriter io.Writer
}

// NewManager constructs a Manager configured from cfg with default registry,
// store, hoisted linker, and concurrency settings.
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
		downloaded, err := m.downloadMissing(ctx, reg, st, conc, lf.Packages)
		if err != nil {
			return nil, err
		}

		graph := buildLinkerGraph(lf, st)
		if len(graph.Packages) > 0 {
			m.progressf("Linking %d package(s)...\n", len(graph.Packages))
		}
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

	if frozen {
		if lfErr != nil {
			return nil, fmt.Errorf("%w: %w", ErrFrozenLockfile, lfErr)
		}
		return nil, fmt.Errorf("%w: package.json dependencies do not match %s", ErrFrozenLockfile, lockfile.LockfileName)
	}

	rootDeps := mergeRootDeps(pkg)
	if len(rootDeps) > 0 {
		m.progressf("Resolving dependencies...\n")
	}

	res, err := resolver.Resolve(ctx, reg, rootDeps, conc)
	if err != nil {
		return nil, err
	}

	lf = buildLockfile(pkg, res)
	downloaded, err := m.downloadMissing(ctx, reg, st, conc, lf.Packages)
	if err != nil {
		return nil, err
	}

	graph := buildLinkerGraph(lf, st)
	if len(graph.Packages) > 0 {
		m.progressf("Linking %d package(s)...\n", len(graph.Packages))
	}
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
		added[ps.name] = declaredRange
	}

	fetcher := resolver.MetaFetcher(reg)
	if len(prefetched) > 0 {
		fetcher = &prefetchedMetaFetcher{
			base:       reg,
			prefetched: prefetched,
		}
	}

	res, err := resolver.Resolve(ctx, fetcher, mergeRootDeps(nextPkg), conc)
	if err != nil {
		return nil, err
	}

	lf := buildLockfile(nextPkg, res)
	downloaded, err := m.downloadMissing(ctx, reg, st, conc, lf.Packages)
	if err != nil {
		return nil, err
	}

	graph := buildLinkerGraph(lf, st)
	if len(graph.Packages) > 0 {
		m.progressf("Linking %d package(s)...\n", len(graph.Packages))
	}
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
		_, inDeps := nextPkg.Dependencies[name]
		_, inDevDeps := nextPkg.DevDependencies[name]
		if !inDeps && !inDevDeps {
			return nil, fmt.Errorf("%q: %w", name, ErrPackageNotInManifest)
		}
	}

	for _, name := range cleaned {
		delete(nextPkg.Dependencies, name)
		delete(nextPkg.DevDependencies, name)
	}
	if len(nextPkg.Dependencies) == 0 {
		nextPkg.Dependencies = nil
	}
	if len(nextPkg.DevDependencies) == 0 {
		nextPkg.DevDependencies = nil
	}

	if err := m.Config.EnsureDirs(); err != nil {
		return nil, err
	}

	remainingRootDeps := mergeRootDeps(nextPkg)
	if len(remainingRootDeps) > 0 {
		m.progressf("Resolving dependencies...\n")
	}

	res, err := resolver.Resolve(ctx, reg, remainingRootDeps, conc)
	if err != nil {
		return nil, err
	}

	lf := buildLockfile(nextPkg, res)
	if _, err := m.downloadMissing(ctx, reg, st, conc, lf.Packages); err != nil {
		return nil, err
	}

	graph := buildLinkerGraph(lf, st)
	if len(graph.Packages) > 0 {
		m.progressf("Linking %d package(s)...\n", len(graph.Packages))
	}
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

type prefetchedMetaFetcher struct {
	base       resolver.MetaFetcher
	prefetched map[string]*registry.PackageMeta
}

func (f *prefetchedMetaFetcher) FetchPackageMeta(ctx context.Context, pkgName string) (*registry.PackageMeta, error) {
	if meta, ok := f.prefetched[pkgName]; ok && meta != nil {
		return meta, nil
	}
	return f.base.FetchPackageMeta(ctx, pkgName)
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

func buildLockfile(pkg *project.PackageJSON, res *resolver.Result) *lockfile.Lockfile {
	lf := &lockfile.Lockfile{
		LockfileVersion: lockfile.CurrentVersion,
		Root: lockfile.Root{
			Name:            pkg.Name,
			Dependencies:    cloneNonEmptyMap(pkg.Dependencies),
			DevDependencies: cloneNonEmptyMap(pkg.DevDependencies),
		},
	}
	if res != nil {
		lf.Root.Resolved = cloneNonEmptyMap(res.RootResolved)
		if len(res.Packages) > 0 {
			lf.Packages = make([]lockfile.Package, 0, len(res.Packages))
			for _, p := range res.Packages {
				lf.Packages = append(lf.Packages, lockfile.Package{
					Name:         p.Name,
					Version:      p.Version,
					Resolved:     p.Resolved,
					Integrity:    p.Integrity,
					Bin:          cloneNonEmptyMap(p.Bin),
					Dependencies: cloneNonEmptyMap(p.Dependencies),
				})
			}
		}
	}
	lf.Normalize()
	return lf
}

func buildLinkerGraph(lf *lockfile.Lockfile, st *store.Store) linker.Graph {
	graph := linker.Graph{
		RootDeps: cloneNonEmptyMap(lf.Root.Resolved),
		Packages: make(map[string]linker.PackageNode, len(lf.Packages)),
	}
	for _, p := range lf.Packages {
		key := linker.PackageKey(p.Name, p.Version)
		graph.Packages[key] = linker.PackageNode{
			Name:         p.Name,
			Version:      p.Version,
			StoreDir:     st.PackageDir(p.Name, p.Version),
			Bin:          cloneNonEmptyMap(p.Bin),
			Dependencies: cloneNonEmptyMap(p.Dependencies),
		}
	}
	return graph
}

func clonePackageJSON(pkg *project.PackageJSON) *project.PackageJSON {
	if pkg == nil {
		return &project.PackageJSON{}
	}
	cp := &project.PackageJSON{
		Name:            pkg.Name,
		Version:         pkg.Version,
		Description:     pkg.Description,
		Private:         pkg.Private,
		Scripts:         maps.Clone(pkg.Scripts),
		Dependencies:    maps.Clone(pkg.Dependencies),
		DevDependencies: maps.Clone(pkg.DevDependencies),
		Bin:             pkg.Bin,
	}
	if pkg.Engines != nil {
		e := *pkg.Engines
		cp.Engines = &e
	}
	return cp
}

func cloneNonEmptyMap(m map[string]string) map[string]string {
	if len(m) == 0 {
		return nil
	}
	return maps.Clone(m)
}
