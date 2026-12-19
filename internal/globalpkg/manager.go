package globalpkg

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"

	"golang.org/x/sync/errgroup"

	"github.com/tako-dayo8/n1/internal/config"
	"github.com/tako-dayo8/n1/internal/linker"
	"github.com/tako-dayo8/n1/internal/lockfile"
	"github.com/tako-dayo8/n1/internal/pkgmgr"
	"github.com/tako-dayo8/n1/internal/platform"
	"github.com/tako-dayo8/n1/internal/registry"
	"github.com/tako-dayo8/n1/internal/resolver"
	"github.com/tako-dayo8/n1/internal/store"
)

var (
	// ErrPackageNotInstalled indicates that a requested global package is not installed.
	ErrPackageNotInstalled = errors.New("global package is not installed")
	// ErrReservedBinName indicates that a package declares a binary name reserved by n1.
	ErrReservedBinName = errors.New("binary name is reserved by n1")
	// ErrBinConflict indicates that a package binary name conflicts with an existing command.
	ErrBinConflict = errors.New("binary name conflicts with an existing command")
)

// Manager orchestrates isolated global package installation, removal, and listing.
type Manager struct {
	Config         *config.Config
	Registry       *registry.Client
	Store          *store.Store
	Linker         linker.Linker
	Platform       platform.Platform
	Concurrency    int
	ProgressWriter io.Writer
}

// AddResult describes the outcome of a Manager.Add operation.
type AddResult struct {
	Installed  []InstalledEntry // Packages added or updated in this call (sorted by Name asc)
	Downloaded int              // Total number of packages newly downloaded into the store
}

// RemoveResult describes the outcome of a Manager.Remove operation.
type RemoveResult struct {
	Removed     []string // Removed package names
	RemovedBins []string // Command names removed from ~/.n1/bin (sorted asc)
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

type parsedSpec struct {
	name     string
	rawRange string
}

type stagedPlan struct {
	entry        InstalledEntry
	prevEntry    *InstalledEntry
	lockfile     *lockfile.Lockfile
	graph        linker.Graph
	report       pkgmgr.GraphReport
	targetDir    string
	stageDir     string
	swapped      bool
	backupDir    string
	backupParent string
}

// List returns all globally installed packages from packages.toml sorted by Name ascending.
// When packages.toml does not exist, it returns an empty slice and nil error without network access.
func (m *Manager) List() ([]InstalledEntry, error) {
	if m == nil {
		return nil, errors.New("global package manager is nil")
	}
	if m.Config == nil {
		return nil, errors.New("global package manager config is nil")
	}

	mf, err := readManifest(m.Config.GlobalManifestFile())
	if err != nil {
		return nil, err
	}
	if len(mf.Packages) == 0 {
		return []InstalledEntry{}, nil
	}

	entries := make([]InstalledEntry, len(mf.Packages))
	for i, pkg := range mf.Packages {
		entries[i] = cloneEntry(pkg)
	}
	return entries, nil
}

// Add resolves, isolates, and installs the specified packages globally, exposing
// only each target package's own bin entries in ~/.n1/bin/.
func (m *Manager) Add(ctx context.Context, specs []string) (*AddResult, error) {
	ctx, reg, st, lnk, conc, err := m.prepare(ctx)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(specs) == 0 {
		return nil, errors.New("at least one package specification is required")
	}

	// Parse all specs and deduplicate by package name (last wins).
	dedup := make(map[string]parsedSpec, len(specs))
	for _, raw := range specs {
		name, rawRange, err := resolver.ParsePackageSpec(raw)
		if err != nil {
			return nil, err
		}
		if _, err := safePackageDir(m.Config.GlobalPackagesDir(), name); err != nil {
			return nil, err
		}
		dedup[name] = parsedSpec{
			name:     name,
			rawRange: rawRange,
		}
	}

	orderedSpecs := make([]parsedSpec, 0, len(dedup))
	for _, ps := range dedup {
		orderedSpecs = append(orderedSpecs, ps)
	}
	slices.SortFunc(orderedSpecs, func(a, b parsedSpec) int {
		return strings.Compare(a.name, b.name)
	})

	if err := m.Config.EnsureDirs(); err != nil {
		return nil, err
	}

	host := m.Platform
	if host.IsZero() {
		host, err = platform.Detect()
		if err != nil {
			return nil, err
		}
	}

	currentManifest, err := readManifest(m.Config.GlobalManifestFile())
	if err != nil {
		return nil, err
	}

	existingByName := make(map[string]InstalledEntry, len(currentManifest.Packages))
	oldBinOwner := make(map[string]string)
	for _, entry := range currentManifest.Packages {
		existingByName[entry.Name] = cloneEntry(entry)
		for _, binName := range entry.Bins {
			oldBinOwner[binLookupKey(binName)] = entry.Name
		}
	}

	m.progressf("Resolving %d global package(s)...\n", len(orderedSpecs))

	prefetched := make(map[string]*registry.PackageMeta)
	plans := make([]*stagedPlan, 0, len(orderedSpecs))
	allLockPkgs := make([]lockfile.Package, 0)

	for _, ps := range orderedSpecs {
		declaredSpec := ps.rawRange
		resolveRange := ps.rawRange

		if declaredSpec == "" {
			meta, ok := prefetched[ps.name]
			if !ok {
				meta, err = reg.FetchPackageMeta(ctx, ps.name)
				if err != nil {
					return nil, fmt.Errorf("fetch metadata for %q: %w", ps.name, err)
				}
				prefetched[ps.name] = meta
			}
			vm, err := resolver.MatchVersion("", meta)
			if err != nil {
				return nil, fmt.Errorf("resolve latest version for %q: %w", ps.name, err)
			}
			ver := strings.TrimSpace(vm.Version)
			if ver == "" {
				return nil, fmt.Errorf("resolved empty version for %q", ps.name)
			}
			declaredSpec = "^" + ver
			resolveRange = ver
		}

		fetcher := resolver.MetaFetcher(reg)
		if len(prefetched) > 0 {
			fetcher = &prefetchedMetaFetcher{
				base:       reg,
				prefetched: prefetched,
			}
		}

		plan, lockPkgs, err := m.planSinglePackage(
			ctx,
			fetcher,
			st,
			host,
			conc,
			ps.name,
			declaredSpec,
			resolveRange,
			existingByName,
		)
		if err != nil {
			return nil, err
		}
		plans = append(plans, plan)
		allLockPkgs = append(allLockPkgs, lockPkgs...)
	}

	downloaded, err := m.stageAndCommitPlans(
		ctx,
		reg,
		st,
		lnk,
		conc,
		host,
		plans,
		allLockPkgs,
		existingByName,
		oldBinOwner,
	)
	if err != nil {
		return nil, err
	}

	installed := make([]InstalledEntry, 0, len(plans))
	for _, p := range plans {
		installed = append(installed, cloneEntry(p.entry))
	}
	slices.SortFunc(installed, func(a, b InstalledEntry) int {
		return strings.Compare(a.Name, b.Name)
	})

	return &AddResult{
		Installed:  installed,
		Downloaded: downloaded,
	}, nil
}

func (m *Manager) planSinglePackage(
	ctx context.Context,
	fetcher resolver.MetaFetcher,
	st *store.Store,
	host platform.Platform,
	conc int,
	pkgName string,
	declaredSpec string,
	resolveRange string,
	existingByName map[string]InstalledEntry,
) (*stagedPlan, []lockfile.Package, error) {
	res, err := resolver.ResolveGraph(ctx, fetcher, resolver.RootDeps{
		Required: map[string]string{pkgName: resolveRange},
	}, conc)
	if err != nil {
		return nil, nil, err
	}
	m.emitWarnings(res.Warnings)

	resolvedVer := strings.TrimSpace(res.RootResolved[pkgName])
	if resolvedVer == "" {
		return nil, nil, fmt.Errorf("resolved empty version for %q", pkgName)
	}
	rootPkg, ok := res.Packages[lockfile.PackageKey(pkgName, resolvedVer)]
	if !ok {
		return nil, nil, fmt.Errorf("resolved root package %s@%s missing from dependency graph", pkgName, resolvedVer)
	}

	bins := extractPackageBins(rootPkg.Bin)
	targetDir, err := safePackageDir(m.Config.GlobalPackagesDir(), pkgName)
	if err != nil {
		return nil, nil, err
	}

	lf := buildLockfile(pkgName, declaredSpec, res)
	graph, report, err := pkgmgr.BuildLinkerGraph(lf.Root.Resolved, lf.Packages, st, host)
	if err != nil {
		return nil, nil, err
	}

	lockPkgs := make([]lockfile.Package, 0, len(graph.Packages))
	for _, pkg := range lf.Packages {
		if _, ok := graph.Packages[lockfile.PackageKey(pkg.Name, pkg.Version)]; ok {
			lockPkgs = append(lockPkgs, pkg)
		}
	}

	var prev *InstalledEntry
	if old, exists := existingByName[pkgName]; exists {
		cp := cloneEntry(old)
		prev = &cp
	}

	plan := &stagedPlan{
		entry: InstalledEntry{
			Name:    pkgName,
			Spec:    declaredSpec,
			Version: resolvedVer,
			Bins:    bins,
		},
		prevEntry: prev,
		lockfile:  lf,
		graph:     graph,
		report:    report,
		targetDir: targetDir,
	}
	return plan, lockPkgs, nil
}

func (m *Manager) stageAndCommitPlans(
	ctx context.Context,
	reg *registry.Client,
	st *store.Store,
	lnk linker.Linker,
	conc int,
	host platform.Platform,
	plans []*stagedPlan,
	allLockPkgs []lockfile.Package,
	existingByName map[string]InstalledEntry,
	oldBinOwner map[string]string,
) (int, error) {
	batchNames := make(map[string]bool, len(plans))
	for _, p := range plans {
		batchNames[p.entry.Name] = true
	}

	// Pre-validate all declared bin names (validity, reserved names, conflicts, unmanaged files).
	binDir := m.Config.BinDir()
	batchBinOwner := make(map[string]string)
	for _, p := range plans {
		for _, cmd := range p.entry.Bins {
			if err := validateBinName(cmd); err != nil {
				return 0, fmt.Errorf("package %q: %w", p.entry.Name, err)
			}
			if isReservedBinName(cmd) {
				return 0, fmt.Errorf("package %q declares reserved binary %q: %w", p.entry.Name, cmd, ErrReservedBinName)
			}

			key := binLookupKey(cmd)
			if otherPkg, dup := batchBinOwner[key]; dup {
				return 0, fmt.Errorf("binary %q is declared by both %q and %q: %w", cmd, otherPkg, p.entry.Name, ErrBinConflict)
			}
			batchBinOwner[key] = p.entry.Name

			owner, managed := oldBinOwner[key]
			if managed && owner != p.entry.Name && !batchNames[owner] {
				return 0, fmt.Errorf("binary %q is already owned by global package %q: %w", cmd, owner, ErrBinConflict)
			}
			if !managed {
				entryPath := binEntryPath(binDir, cmd)
				if _, statErr := os.Lstat(entryPath); statErr == nil {
					return 0, fmt.Errorf("binary %q already exists at %s and is not managed by n1: %w", cmd, entryPath, ErrBinConflict)
				} else if !errors.Is(statErr, os.ErrNotExist) {
					return 0, fmt.Errorf("check existing bin entry %s: %w", entryPath, statErr)
				}
			}
		}
	}

	// Download any missing tarballs across all staged global packages.
	downloaded, err := m.downloadMissing(ctx, reg, st, conc, allLockPkgs)
	if err != nil {
		return 0, err
	}

	// Stage each isolated package directory under cfg.TmpDir() before touching global state.
	defer func() {
		for _, p := range plans {
			if !p.swapped && p.stageDir != "" {
				_ = os.RemoveAll(p.stageDir)
			}
		}
	}()

	for _, p := range plans {
		stageDir, err := os.MkdirTemp(m.Config.TmpDir(), "global-pkg-*")
		if err != nil {
			return 0, fmt.Errorf("create staging directory for %q: %w", p.entry.Name, err)
		}
		p.stageDir = stageDir

		if p.report.SkippedOptional > 0 {
			m.progressf("Linking %s@%s (%d package(s), %d platform-specific optional package(s) skipped for %s)...\n",
				p.entry.Name, p.entry.Version, len(p.graph.Packages), p.report.SkippedOptional, host.String())
		} else if len(p.graph.Packages) > 0 {
			m.progressf("Linking %s@%s (%d package(s))...\n", p.entry.Name, p.entry.Version, len(p.graph.Packages))
		}
		if err := lnk.Link(stageDir, p.graph); err != nil {
			return 0, fmt.Errorf("link isolated node_modules for %q: %w", p.entry.Name, err)
		}
		if err := lockfile.Write(stageDir, p.lockfile); err != nil {
			return 0, fmt.Errorf("write lockfile for %q: %w", p.entry.Name, err)
		}
		for _, cmd := range p.entry.Bins {
			if err := verifyStagedBinTarget(stageDir, cmd); err != nil {
				return 0, fmt.Errorf("package %q: %w", p.entry.Name, err)
			}
		}
	}

	// Commit phase: swap staged directories into ~/.n1/global/packages/, update ~/.n1/bin/,
	// clean up obsolete bins, and atomically update packages.toml. Roll back on any error.
	var createdNewBins []string
	touchedOldOwners := make(map[string]InstalledEntry)

	rollback := func() {
		for i := len(plans) - 1; i >= 0; i-- {
			p := plans[i]
			if !p.swapped {
				continue
			}
			_ = os.RemoveAll(p.targetDir)
			if p.backupDir != "" {
				_ = os.Rename(p.backupDir, p.targetDir)
			}
			if p.backupParent != "" {
				_ = os.RemoveAll(p.backupParent)
				p.backupParent = ""
			}
		}
		for _, cmd := range createdNewBins {
			_, _ = removeBinEntry(binDir, cmd)
		}
		for _, oldEntry := range touchedOldOwners {
			oldDir, dirErr := safePackageDir(m.Config.GlobalPackagesDir(), oldEntry.Name)
			if dirErr != nil {
				continue
			}
			for _, oldCmd := range oldEntry.Bins {
				if isReservedBinName(oldCmd) || validateBinName(oldCmd) != nil {
					continue
				}
				_ = installBinEntry(binDir, oldDir, oldCmd)
			}
		}
	}

	for _, p := range plans {
		if err := swapStagedDir(m.Config.TmpDir(), p); err != nil {
			rollback()
			return 0, err
		}
	}

	for _, p := range plans {
		for _, cmd := range p.entry.Bins {
			key := binLookupKey(cmd)
			if owner, managed := oldBinOwner[key]; managed {
				if oldEntry, ok := existingByName[owner]; ok {
					touchedOldOwners[owner] = oldEntry
				}
			} else {
				createdNewBins = append(createdNewBins, cmd)
			}
			if err := installBinEntry(binDir, p.targetDir, cmd); err != nil {
				rollback()
				return 0, fmt.Errorf("expose binary %q for %q: %w", cmd, p.entry.Name, err)
			}
		}
	}

	// Remove obsolete bin entries from reinstalled packages that are no longer claimed.
	for _, p := range plans {
		if p.prevEntry == nil {
			continue
		}
		for _, oldCmd := range p.prevEntry.Bins {
			if isReservedBinName(oldCmd) || validateBinName(oldCmd) != nil {
				continue
			}
			if _, stillClaimed := batchBinOwner[binLookupKey(oldCmd)]; stillClaimed {
				continue
			}
			touchedOldOwners[p.prevEntry.Name] = *p.prevEntry
			if _, err := removeBinEntry(binDir, oldCmd); err != nil {
				rollback()
				return 0, fmt.Errorf("remove obsolete binary %q for %q: %w", oldCmd, p.entry.Name, err)
			}
		}
	}

	// Build and atomically write the updated manifest.
	updatedByName := make(map[string]InstalledEntry, len(existingByName)+len(plans))
	for name, entry := range existingByName {
		updatedByName[name] = entry
	}
	for _, p := range plans {
		cp := cloneEntry(p.entry)
		updatedByName[cp.Name] = cp
	}

	nextManifest := &Manifest{
		ManifestVersion: CurrentManifestVersion,
		Packages:        make([]InstalledEntry, 0, len(updatedByName)),
	}
	for _, entry := range updatedByName {
		nextManifest.Packages = append(nextManifest.Packages, entry)
	}
	nextManifest.normalize()

	if err := writeManifest(m.Config.GlobalManifestFile(), nextManifest); err != nil {
		rollback()
		return 0, err
	}

	// Clean up backups after commit succeeds.
	for _, p := range plans {
		if p.backupParent != "" {
			_ = os.RemoveAll(p.backupParent)
		}
	}

	return downloaded, nil
}

// Remove uninstalls the specified global packages, deleting their owned bin
// entries from ~/.n1/bin/, their isolated package directories, and updating packages.toml.
// All requested names are validated against packages.toml before any deletion occurs.
func (m *Manager) Remove(ctx context.Context, names []string) (*RemoveResult, error) {
	if m == nil {
		return nil, errors.New("global package manager is nil")
	}
	if m.Config == nil {
		return nil, errors.New("global package manager config is nil")
	}
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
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

	manifest, err := readManifest(m.Config.GlobalManifestFile())
	if err != nil {
		return nil, err
	}

	byName := make(map[string]InstalledEntry, len(manifest.Packages))
	for _, entry := range manifest.Packages {
		byName[entry.Name] = cloneEntry(entry)
	}

	// Pre-validate every requested package exists and resolves to a safe directory
	// before modifying anything on disk.
	targetDirs := make(map[string]string, len(cleaned))
	for _, name := range cleaned {
		if _, ok := byName[name]; !ok {
			return nil, fmt.Errorf("package %q: %w", name, ErrPackageNotInstalled)
		}
		dir, err := safePackageDir(m.Config.GlobalPackagesDir(), name)
		if err != nil {
			return nil, err
		}
		targetDirs[name] = dir
	}

	binDir := m.Config.BinDir()
	removedBinSet := make(map[string]bool)
	for _, name := range cleaned {
		entry := byName[name]
		for _, cmd := range entry.Bins {
			if isReservedBinName(cmd) || validateBinName(cmd) != nil {
				continue
			}
			existed, err := removeBinEntry(binDir, cmd)
			if err != nil {
				return nil, fmt.Errorf("remove binary %q for %q: %w", cmd, name, err)
			}
			if existed {
				removedBinSet[cmd] = true
			}
		}
	}

	packagesRoot := filepath.Clean(m.Config.GlobalPackagesDir())
	for _, name := range cleaned {
		pkgDir := filepath.Clean(targetDirs[name])
		if filepath.Dir(pkgDir) != packagesRoot {
			return nil, fmt.Errorf("refusing to remove directory %s outside %s", pkgDir, packagesRoot)
		}
		if err := os.RemoveAll(pkgDir); err != nil {
			return nil, fmt.Errorf("remove global package directory %s: %w", pkgDir, err)
		}
	}

	removeSet := make(map[string]bool, len(cleaned))
	for _, name := range cleaned {
		removeSet[name] = true
	}

	nextManifest := &Manifest{
		ManifestVersion: CurrentManifestVersion,
	}
	for _, entry := range manifest.Packages {
		if removeSet[entry.Name] {
			continue
		}
		nextManifest.Packages = append(nextManifest.Packages, cloneEntry(entry))
	}
	nextManifest.normalize()

	if err := writeManifest(m.Config.GlobalManifestFile(), nextManifest); err != nil {
		return nil, err
	}

	var removedBins []string
	if len(removedBinSet) > 0 {
		removedBins = make([]string, 0, len(removedBinSet))
		for cmd := range removedBinSet {
			removedBins = append(removedBins, cmd)
		}
		slices.Sort(removedBins)
	}

	return &RemoveResult{
		Removed:     cleaned,
		RemovedBins: removedBins,
	}, nil
}

func (m *Manager) prepare(ctx context.Context) (context.Context, *registry.Client, *store.Store, linker.Linker, int, error) {
	if m == nil {
		return nil, nil, nil, nil, 0, errors.New("global package manager is nil")
	}
	if m.Config == nil {
		return nil, nil, nil, nil, 0, errors.New("global package manager config is nil")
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
			defer func() { _ = os.Remove(tmpPath) }()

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
		if strings.HasPrefix(strings.ToLower(strings.TrimSpace(w)), "warning:") {
			m.progressf("%s\n", w)
			continue
		}
		m.progressf("Warning: %s\n", w)
	}
}

func swapStagedDir(tmpDir string, p *stagedPlan) error {
	_, statErr := os.Lstat(p.targetDir)
	exists := statErr == nil
	if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
		return fmt.Errorf("stat global package directory %s: %w", p.targetDir, statErr)
	}

	if exists {
		backupParent, err := os.MkdirTemp(tmpDir, "global-backup-*")
		if err != nil {
			return fmt.Errorf("create backup directory for %q: %w", p.entry.Name, err)
		}
		backupDir := filepath.Join(backupParent, "prev")
		if err := os.Rename(p.targetDir, backupDir); err != nil {
			_ = os.RemoveAll(backupParent)
			return fmt.Errorf("backup existing global package %q: %w", p.entry.Name, err)
		}
		if err := os.Rename(p.stageDir, p.targetDir); err != nil {
			_ = os.Rename(backupDir, p.targetDir)
			_ = os.RemoveAll(backupParent)
			return fmt.Errorf("commit global package %q to %s: %w", p.entry.Name, p.targetDir, err)
		}
		p.backupParent = backupParent
		p.backupDir = backupDir
		p.swapped = true
		return nil
	}

	if err := os.Rename(p.stageDir, p.targetDir); err != nil {
		return fmt.Errorf("commit global package %q to %s: %w", p.entry.Name, p.targetDir, err)
	}
	p.swapped = true
	return nil
}

func removeBinEntry(binDir, cmdName string) (bool, error) {
	if isReservedBinName(cmdName) {
		return false, nil
	}
	if err := validateBinName(cmdName); err != nil {
		return false, err
	}
	cleanBinDir := filepath.Clean(binDir)
	entryPath := filepath.Clean(binEntryPath(cleanBinDir, cmdName))
	if filepath.Dir(entryPath) != cleanBinDir {
		return false, fmt.Errorf("refusing to remove bin entry %s outside %s", entryPath, cleanBinDir)
	}
	if err := os.Remove(entryPath); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, fmt.Errorf("remove bin entry %s: %w", entryPath, err)
	}
	return true, nil
}

func isReservedBinName(cmdName string) bool {
	base := strings.ToLower(strings.TrimSpace(cmdName))
	for {
		if strings.HasSuffix(base, ".exe") {
			base = strings.TrimSuffix(base, ".exe")
		} else if strings.HasSuffix(base, ".cmd") {
			base = strings.TrimSuffix(base, ".cmd")
		} else {
			break
		}
	}
	switch base {
	case "n1", "n1x", "node", "npm", "npx":
		return true
	default:
		return false
	}
}

func validateBinName(cmdName string) error {
	if cmdName == "" || cmdName == "." || cmdName == ".." || strings.TrimSpace(cmdName) != cmdName {
		return fmt.Errorf("invalid bin command name %q", cmdName)
	}
	for _, r := range cmdName {
		if r < 0x20 || r == 0x7f {
			return fmt.Errorf("invalid bin command name %q: contains control character", cmdName)
		}
	}
	if strings.ContainsAny(cmdName, `/\:`) || strings.Contains(cmdName, "..") {
		return fmt.Errorf("invalid bin command name %q", cmdName)
	}
	if filepath.Base(cmdName) != cmdName {
		return fmt.Errorf("invalid bin command name %q", cmdName)
	}
	return nil
}

func safePackageDir(packagesDir, pkgName string) (string, error) {
	base := filepath.Clean(packagesDir)
	if base == "" || base == "." {
		return "", errors.New("global packages directory is empty")
	}
	encoded := config.EncodePackageName(pkgName)
	if encoded == "" || encoded == "." || encoded == ".." || strings.ContainsAny(encoded, "/\\\x00\r\n:") {
		return "", fmt.Errorf("invalid global package name %q", pkgName)
	}
	dir := filepath.Clean(filepath.Join(base, encoded))
	if filepath.Dir(dir) != base || filepath.Base(dir) != encoded {
		return "", fmt.Errorf("global package path for %q escapes %s", pkgName, base)
	}
	return dir, nil
}

func extractPackageBins(binMap map[string]string) []string {
	if len(binMap) == 0 {
		return []string{}
	}
	bins := make([]string, 0, len(binMap))
	for cmd := range binMap {
		bins = append(bins, cmd)
	}
	slices.Sort(bins)
	return bins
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

func buildLockfile(pkgName, declaredSpec string, res *resolver.Result) *lockfile.Lockfile {
	lf := &lockfile.Lockfile{
		LockfileVersion: lockfile.CurrentVersion,
		Root: lockfile.Root{
			Name:         pkgName,
			Dependencies: map[string]string{pkgName: declaredSpec},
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
