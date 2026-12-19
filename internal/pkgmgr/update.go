package pkgmgr

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/Masterminds/semver/v3"
	"golang.org/x/sync/errgroup"

	"github.com/tako-dayo8/n1/internal/lockfile"
	"github.com/tako-dayo8/n1/internal/project"
	"github.com/tako-dayo8/n1/internal/registry"
	"github.com/tako-dayo8/n1/internal/resolver"
)

// UpdateChange describes a single package version change produced by Update.
type UpdateChange struct {
	Name     string `json:"name"`
	From     string `json:"from"`
	To       string `json:"to"`
	Direct   bool   `json:"direct"`
	OldRange string `json:"old_range,omitempty"`
	NewRange string `json:"new_range,omitempty"`
}

// UpdateResult describes the outcome of a Manager.Update operation.
type UpdateResult struct {
	ProjectDir      string         `json:"project_dir"`
	Changes         []UpdateChange `json:"changes"`
	ManifestChanged bool           `json:"manifest_changed"`
	TotalPackages   int            `json:"total_packages"`
	Downloaded      int            `json:"downloaded"`
}

// Update updates project dependencies in startDir.
//
// When pkgs is empty, all declared dependencies (dependencies, devDependencies,
// optionalDependencies, and non-optional peerDependencies) are updated.
// When pkgs is non-empty, only the named packages (and their subtrees) are
// re-resolved while unspecified direct dependencies preserve their existing
// lockfile versions via Preferred hints.
//
// By default (latest == false), package.json is left untouched and packages are
// updated within their declared SemVer ranges. When latest is true, target
// packages are upgraded to their latest stable versions and their ranges in
// package.json are updated (preserving a leading "~", otherwise using "^").
func (m *Manager) Update(ctx context.Context, startDir string, pkgs []string, latest bool) (*UpdateResult, error) {
	ctx, reg, st, lnk, conc, err := m.prepare(ctx)
	if err != nil {
		return nil, err
	}

	requested, err := parsePackageNamesOnly(pkgs, `use "n1 add" to install a specific version`)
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

	for _, name := range requested {
		if !isPackageDeclared(pkg, name) {
			return nil, fmt.Errorf("%q: %w", name, ErrPackageNotInManifest)
		}
	}

	oldLF, oldLFErr := lockfile.Read(projectDir)
	if oldLFErr != nil {
		if errors.Is(oldLFErr, lockfile.ErrNotFound) || errors.Is(oldLFErr, lockfile.ErrUnsupportedVersion) {
			oldLF = nil
		} else {
			return nil, oldLFErr
		}
	}

	host, err := resolveHostPlatform(m.Platform)
	if err != nil {
		return nil, err
	}

	nextPkg := clonePackageJSON(pkg)
	manifestChanged := false
	prefetched := make(map[string]*registry.PackageMeta)
	oldRanges := make(map[string]string)
	newRanges := make(map[string]string)

	var targets []string
	if len(requested) > 0 {
		targets = requested
	} else {
		targets = targetDirectDepsForUpdate(pkg, false)
	}

	if latest && len(targets) > 0 {
		m.progressf("Checking latest versions...\n")
		metas, fetchErr := fetchPackageMetasConcurrent(ctx, reg, targets, conc)
		if fetchErr != nil {
			return nil, fetchErr
		}
		for name, meta := range metas {
			prefetched[name] = meta
		}

		includeOptionalPeer := len(requested) > 0
		for _, name := range targets {
			meta := metas[name]
			vm, matchErr := resolver.MatchVersion("", meta)
			if matchErr != nil {
				return nil, fmt.Errorf("resolve latest version for %q: %w", name, matchErr)
			}
			ver := strings.TrimSpace(vm.Version)
			if ver == "" {
				return nil, fmt.Errorf("resolved empty version for %q", name)
			}

			oldRng, newRng, changed := updatePackageJSONRange(nextPkg, name, ver, includeOptionalPeer)
			if changed {
				manifestChanged = true
				if oldRng != newRng {
					oldRanges[name] = oldRng
					newRanges[name] = newRng
				}
			}
		}
	}

	var opts resolver.ResolveOptions
	if len(requested) > 0 && oldLF != nil {
		opts.Preferred = buildPartialUpdatePreferred(nextPkg, oldLF, requested)
	}

	fetcher := resolver.MetaFetcher(reg)
	if len(prefetched) > 0 {
		fetcher = &prefetchedMetaFetcher{
			base:       reg,
			prefetched: prefetched,
		}
	}

	rootDeps := rootDepsFromPackageJSON(nextPkg)
	if hasAnyRootDeps(rootDeps) {
		m.progressf("Resolving dependencies...\n")
	}

	res, err := resolver.ResolveGraphWithOptions(ctx, fetcher, rootDeps, conc, opts)
	if err != nil {
		return nil, err
	}
	m.emitWarnings(res.Warnings)

	newLF := buildLockfile(nextPkg, res)
	graph, report, err := BuildLinkerGraph(newLF.Root.Resolved, newLF.Packages, st, host)
	if err != nil {
		return nil, err
	}

	changes := computeUpdateChanges(nextPkg, oldLF, newLF, oldRanges, newRanges)

	needsWrite := len(changes) > 0 || manifestChanged || oldLF == nil || !oldLF.MatchesManifest(nextPkg) || !lockfilesEqual(oldLF, newLF)
	needsLink := needsWrite || (len(graph.Packages) > 0 && !dirExists(filepath.Join(projectDir, "node_modules")))

	downloaded := 0
	if needsLink {
		filteredPkgs := filterPackagesForGraph(newLF.Packages, graph)
		downloaded, err = m.downloadMissing(ctx, reg, st, conc, filteredPkgs)
		if err != nil {
			return nil, err
		}

		m.logLinking(len(graph.Packages), report.SkippedOptional, host)
		if err := lnk.Link(projectDir, graph); err != nil {
			return nil, fmt.Errorf("link node_modules: %w", err)
		}
	}

	if needsWrite {
		if err := lockfile.Write(projectDir, newLF); err != nil {
			return nil, err
		}
	}
	if manifestChanged {
		if err := project.WritePackageJSON(projectDir, nextPkg); err != nil {
			return nil, err
		}
	}

	return &UpdateResult{
		ProjectDir:      projectDir,
		Changes:         changes,
		ManifestChanged: manifestChanged,
		TotalPackages:   len(graph.Packages),
		Downloaded:      downloaded,
	}, nil
}

func buildPartialUpdatePreferred(
	pkg *project.PackageJSON,
	oldLF *lockfile.Lockfile,
	targetNames []string,
) map[string]string {
	if oldLF == nil {
		return nil
	}
	targetSet := make(map[string]bool, len(targetNames))
	for _, name := range targetNames {
		targetSet[name] = true
	}

	declaredDirect := declaredDirectDepSet(pkg)
	targetReachable := collectReachableNamesFromLockfile(oldLF, targetNames)

	preferred := make(map[string]string)
	for name, ver := range oldLF.Root.Resolved {
		if targetSet[name] || strings.TrimSpace(ver) == "" {
			continue
		}
		if declaredDirect[name] || !targetReachable[name] {
			preferred[name] = ver
		}
	}

	versionsByName := packageVersionsMap(oldLF)
	for name, vers := range versionsByName {
		if targetSet[name] || targetReachable[name] {
			continue
		}
		if _, already := preferred[name]; already {
			continue
		}
		if len(vers) == 1 {
			preferred[name] = vers[0]
		}
	}

	if len(preferred) == 0 {
		return nil
	}
	return preferred
}

func computeUpdateChanges(
	pkg *project.PackageJSON,
	oldLF *lockfile.Lockfile,
	newLF *lockfile.Lockfile,
	oldRanges map[string]string,
	newRanges map[string]string,
) []UpdateChange {
	directSet := declaredDirectDepSet(pkg)
	oldRoot := map[string]string(nil)
	if oldLF != nil {
		oldRoot = oldLF.Root.Resolved
	}
	newRoot := map[string]string(nil)
	if newLF != nil {
		newRoot = newLF.Root.Resolved
	}

	changes := make([]UpdateChange, 0)
	recorded := make(map[string]bool)

	directNames := make([]string, 0, len(directSet))
	for name := range directSet {
		directNames = append(directNames, name)
	}
	slices.Sort(directNames)

	for _, name := range directNames {
		fromVer := oldRoot[name]
		toVer := newRoot[name]
		oldRng := oldRanges[name]
		newRng := newRanges[name]
		if oldRng == newRng {
			oldRng = ""
			newRng = ""
		}
		if fromVer == toVer && oldRng == "" {
			continue
		}
		changes = append(changes, UpdateChange{
			Name:     name,
			From:     fromVer,
			To:       toVer,
			Direct:   true,
			OldRange: oldRng,
			NewRange: newRng,
		})
		recorded[name] = true
	}

	if oldLF != nil && newLF != nil {
		oldVersMap := packageVersionsMap(oldLF)
		newVersMap := packageVersionsMap(newLF)

		allNames := make(map[string]struct{}, len(oldVersMap)+len(newVersMap))
		for name := range oldVersMap {
			allNames[name] = struct{}{}
		}
		for name := range newVersMap {
			allNames[name] = struct{}{}
		}

		for _, name := range slices.Sorted(maps.Keys(allNames)) {
			if recorded[name] {
				continue
			}
			fromVer, toVer, changed := diffPackageVersions(oldVersMap[name], newVersMap[name])
			if !changed {
				continue
			}
			changes = append(changes, UpdateChange{
				Name:   name,
				From:   fromVer,
				To:     toVer,
				Direct: false,
			})
		}
	}

	slices.SortFunc(changes, func(a, b UpdateChange) int {
		return strings.Compare(a.Name, b.Name)
	})
	return changes
}

func diffPackageVersions(oldVers, newVers []string) (fromVer, toVer string, changed bool) {
	if len(oldVers) == 0 || len(newVers) == 0 || slices.Equal(oldVers, newVers) {
		return "", "", false
	}

	oldSet := make(map[string]bool, len(oldVers))
	for _, v := range oldVers {
		oldSet[v] = true
	}
	newSet := make(map[string]bool, len(newVers))
	for _, v := range newVers {
		newSet[v] = true
	}

	var removed, added []string
	for _, v := range oldVers {
		if !newSet[v] {
			removed = append(removed, v)
		}
	}
	for _, v := range newVers {
		if !oldSet[v] {
			added = append(added, v)
		}
	}

	switch {
	case len(removed) > 0 && len(added) > 0:
		return strings.Join(removed, ", "), strings.Join(added, ", "), true
	case len(removed) > 0:
		// One or more old versions were deduplicated into remaining new version(s).
		return strings.Join(removed, ", "), strings.Join(newVers, ", "), true
	default:
		return strings.Join(oldVers, ", "), strings.Join(newVers, ", "), true
	}
}

func fetchPackageMetasConcurrent(
	ctx context.Context,
	reg *registry.Client,
	names []string,
	concurrency int,
) (map[string]*registry.PackageMeta, error) {
	if len(names) == 0 {
		return map[string]*registry.PackageMeta{}, nil
	}
	if concurrency <= 0 {
		concurrency = resolver.DefaultConcurrency
	}

	metas := make(map[string]*registry.PackageMeta, len(names))
	var mu sync.Mutex

	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(concurrency)

	for _, name := range names {
		pkgName := name
		g.Go(func() error {
			meta, err := reg.FetchPackageMeta(gctx, pkgName)
			if err != nil {
				return fmt.Errorf("fetch metadata for %q: %w", pkgName, err)
			}
			mu.Lock()
			metas[pkgName] = meta
			mu.Unlock()
			return nil
		})
	}

	if err := g.Wait(); err != nil {
		return nil, err
	}
	return metas, nil
}

func parsePackageNamesOnly(rawSpecs []string, hint string) ([]string, error) {
	if len(rawSpecs) == 0 {
		return nil, nil
	}
	cleaned := make([]string, 0, len(rawSpecs))
	seen := make(map[string]bool, len(rawSpecs))
	for _, raw := range rawSpecs {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			return nil, errors.New("package name must not be empty")
		}
		name, verRange, err := resolver.ParsePackageSpec(trimmed)
		if err != nil {
			return nil, err
		}
		if verRange != "" {
			if hint != "" {
				return nil, fmt.Errorf("version range is not supported for %q; %s", trimmed, hint)
			}
			return nil, fmt.Errorf("version range is not supported for %q", trimmed)
		}
		if seen[name] {
			continue
		}
		seen[name] = true
		cleaned = append(cleaned, name)
	}
	return cleaned, nil
}

func isPackageDeclared(pkg *project.PackageJSON, name string) bool {
	if pkg == nil {
		return false
	}
	if _, ok := pkg.Dependencies[name]; ok {
		return true
	}
	if _, ok := pkg.DevDependencies[name]; ok {
		return true
	}
	if _, ok := pkg.OptionalDependencies[name]; ok {
		return true
	}
	if _, ok := pkg.PeerDependencies[name]; ok {
		return true
	}
	return false
}

func declaredDirectDepSet(pkg *project.PackageJSON) map[string]bool {
	out := make(map[string]bool)
	if pkg == nil {
		return out
	}
	for name := range pkg.Dependencies {
		out[name] = true
	}
	for name := range pkg.DevDependencies {
		out[name] = true
	}
	for name := range pkg.OptionalDependencies {
		out[name] = true
	}
	for name := range pkg.PeerDependencies {
		out[name] = true
	}
	return out
}

func targetDirectDepsForUpdate(pkg *project.PackageJSON, includeOptionalPeers bool) []string {
	if pkg == nil {
		return nil
	}
	set := make(map[string]struct{})
	for name := range pkg.Dependencies {
		set[name] = struct{}{}
	}
	for name := range pkg.DevDependencies {
		set[name] = struct{}{}
	}
	for name := range pkg.OptionalDependencies {
		set[name] = struct{}{}
	}
	for name := range pkg.PeerDependencies {
		if !includeOptionalPeers && pkg.PeerDependenciesMeta[name].Optional {
			continue
		}
		set[name] = struct{}{}
	}
	names := make([]string, 0, len(set))
	for name := range set {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

func declaredRangeFor(pkg *project.PackageJSON, name string) string {
	if pkg == nil {
		return ""
	}
	if v, ok := pkg.OptionalDependencies[name]; ok {
		return v
	}
	if v, ok := pkg.Dependencies[name]; ok {
		return v
	}
	if v, ok := pkg.DevDependencies[name]; ok {
		return v
	}
	if v, ok := pkg.PeerDependencies[name]; ok {
		return v
	}
	return ""
}

func formatUpdatedRange(oldRange, newVer string) string {
	trimmed := strings.TrimSpace(oldRange)
	if strings.HasPrefix(trimmed, "~") {
		return "~" + newVer
	}
	return "^" + newVer
}

func updatePackageJSONRange(
	pkg *project.PackageJSON,
	name string,
	newVer string,
	includeOptionalPeer bool,
) (oldRange, newRange string, changed bool) {
	oldRange = declaredRangeFor(pkg, name)

	updateSection := func(m map[string]string) {
		prev, ok := m[name]
		if !ok {
			return
		}
		next := formatUpdatedRange(prev, newVer)
		if next != prev {
			m[name] = next
			changed = true
		}
	}

	updateSection(pkg.OptionalDependencies)
	updateSection(pkg.Dependencies)
	updateSection(pkg.DevDependencies)
	if includeOptionalPeer || !pkg.PeerDependenciesMeta[name].Optional {
		updateSection(pkg.PeerDependencies)
	}

	newRange = declaredRangeFor(pkg, name)
	return oldRange, newRange, changed
}

func collectReachableNamesFromLockfile(lf *lockfile.Lockfile, startNames []string) map[string]bool {
	reachable := make(map[string]bool)
	if lf == nil || len(startNames) == 0 {
		return reachable
	}

	pkgMap := lf.PackageMap()
	visitedKeys := make(map[string]bool)
	queue := make([]string, 0, len(startNames))

	enqueue := func(name, ver string) {
		if name == "" {
			return
		}
		reachable[name] = true
		if ver == "" {
			return
		}
		key := lockfile.PackageKey(name, ver)
		if visitedKeys[key] {
			return
		}
		if _, ok := pkgMap[key]; ok {
			visitedKeys[key] = true
			queue = append(queue, key)
		}
	}

	for _, name := range startNames {
		enqueue(name, lf.Root.Resolved[name])
	}

	for head := 0; head < len(queue); head++ {
		p := pkgMap[queue[head]]
		for depName, depVer := range p.Dependencies {
			enqueue(depName, depVer)
		}
		for optName, optVer := range p.OptionalDependencies {
			enqueue(optName, optVer)
		}
		for peerName, peerVer := range p.PeerDependencies {
			enqueue(peerName, peerVer)
		}
	}

	return reachable
}

func packageVersionsMap(lf *lockfile.Lockfile) map[string][]string {
	out := make(map[string][]string)
	if lf == nil || len(lf.Packages) == 0 {
		return out
	}

	seen := make(map[string]map[string]bool)
	for _, p := range lf.Packages {
		if p.Name == "" || p.Version == "" {
			continue
		}
		set := seen[p.Name]
		if set == nil {
			set = make(map[string]bool)
			seen[p.Name] = set
		}
		if set[p.Version] {
			continue
		}
		set[p.Version] = true
		out[p.Name] = append(out[p.Name], p.Version)
	}

	for name := range out {
		slices.SortFunc(out[name], compareVersions)
	}
	return out
}

func compareVersions(a, b string) int {
	va, errA := semver.NewVersion(strings.TrimSpace(a))
	vb, errB := semver.NewVersion(strings.TrimSpace(b))
	if errA == nil && errB == nil {
		if c := va.Compare(vb); c != 0 {
			return c
		}
	}
	return strings.Compare(a, b)
}

func lockfilesEqual(a, b *lockfile.Lockfile) bool {
	if a == nil || b == nil {
		return a == b
	}
	ab, errA := lockfile.Marshal(a)
	bb, errB := lockfile.Marshal(b)
	if errA != nil || errB != nil {
		return false
	}
	return bytes.Equal(ab, bb)
}

func dirExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}
