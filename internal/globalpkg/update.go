package globalpkg

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/sync/errgroup"

	"github.com/tako-dayo8/n1/internal/lockfile"
	"github.com/tako-dayo8/n1/internal/platform"
	"github.com/tako-dayo8/n1/internal/registry"
	"github.com/tako-dayo8/n1/internal/resolver"
)

// UpdateChange describes a single global package updated or refreshed by Manager.Update.
type UpdateChange struct {
	Name string
	From string
	To   string
	Bins []string
}

// UpdateResult describes the outcome of a Manager.Update operation.
type UpdateResult struct {
	Updated    []UpdateChange // Updated packages (sorted by Name asc)
	UpToDate   []string       // Already up-to-date package names (sorted asc)
	Downloaded int            // Total number of packages newly downloaded into the store
}

// OutdatedEntry describes a globally installed package whose current version
// differs from either its wanted range match or the latest stable version.
type OutdatedEntry struct {
	Name     string `json:"name"`
	Current  string `json:"current"`
	Wanted   string `json:"wanted"`
	Latest   string `json:"latest"`
	Declared string `json:"declared"`
	Type     string `json:"type"`
}

// Update checks installed global packages (all of them when names is empty, or
// the specified subset otherwise) against fresh registry metadata and atomically
// updates any package that has a newer stable version or an unhealthy/outdated
// isolated installation.
func (m *Manager) Update(ctx context.Context, names []string) (*UpdateResult, error) {
	ctx, reg, st, lnk, conc, err := m.prepare(ctx)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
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

	if len(names) == 0 && len(currentManifest.Packages) == 0 {
		return &UpdateResult{}, nil
	}

	targets, err := selectTargetEntries(names, m.Config.GlobalPackagesDir(), currentManifest.Packages, existingByName, true)
	if err != nil {
		return nil, err
	}

	host := m.Platform
	if host.IsZero() {
		host, err = platform.Detect()
		if err != nil {
			return nil, err
		}
	}

	m.progressf("Checking %d global package(s) for updates...\n", len(targets))

	targetNames := make([]string, len(targets))
	for i, entry := range targets {
		targetNames[i] = entry.Name
	}

	prefetched, err := fetchPackageMetas(ctx, reg, targetNames, conc)
	if err != nil {
		return nil, err
	}

	fetcher := &prefetchedMetaFetcher{
		base:       reg,
		prefetched: prefetched,
	}

	plans := make([]*stagedPlan, 0, len(targets))
	allLockPkgs := make([]lockfile.Package, 0)
	var upToDate []string

	for _, entry := range targets {
		meta := prefetched[entry.Name]
		vm, err := resolver.MatchVersion("", meta)
		if err != nil {
			return nil, fmt.Errorf("resolve latest version for %q: %w", entry.Name, err)
		}
		latestVer := strings.TrimSpace(vm.Version)
		if latestVer == "" {
			return nil, fmt.Errorf("resolved empty version for %q", entry.Name)
		}

		targetDir, err := safePackageDir(m.Config.GlobalPackagesDir(), entry.Name)
		if err != nil {
			return nil, err
		}

		if entry.Version == latestVer && isIsolatedInstallHealthy(targetDir, entry.Name, latestVer) {
			upToDate = append(upToDate, entry.Name)
			continue
		}

		declaredSpec := "^" + latestVer
		plan, lockPkgs, err := m.planSinglePackage(
			ctx,
			fetcher,
			st,
			host,
			conc,
			entry.Name,
			declaredSpec,
			latestVer,
			existingByName,
		)
		if err != nil {
			return nil, err
		}
		plans = append(plans, plan)
		allLockPkgs = append(allLockPkgs, lockPkgs...)
	}

	slices.Sort(upToDate)

	if len(plans) == 0 {
		return &UpdateResult{
			UpToDate: upToDate,
		}, nil
	}

	if err := m.Config.EnsureDirs(); err != nil {
		return nil, err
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

	updated := make([]UpdateChange, 0, len(plans))
	for _, p := range plans {
		fromVer := ""
		if p.prevEntry != nil {
			fromVer = p.prevEntry.Version
		}
		updated = append(updated, UpdateChange{
			Name: p.entry.Name,
			From: fromVer,
			To:   p.entry.Version,
			Bins: normalizeBins(p.entry.Bins),
		})
	}
	slices.SortFunc(updated, func(a, b UpdateChange) int {
		return strings.Compare(a.Name, b.Name)
	})

	return &UpdateResult{
		Updated:    updated,
		UpToDate:   upToDate,
		Downloaded: downloaded,
	}, nil
}

// Outdated compares installed global packages (all of them when names is empty,
// or the requested subset otherwise) against registry metadata and returns
// entries where Current differs from Wanted or Latest, sorted by Name ascending.
func (m *Manager) Outdated(ctx context.Context, names []string) ([]OutdatedEntry, error) {
	ctx, reg, _, _, conc, err := m.prepare(ctx)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	currentManifest, err := readManifest(m.Config.GlobalManifestFile())
	if err != nil {
		return nil, err
	}

	existingByName := make(map[string]InstalledEntry, len(currentManifest.Packages))
	for _, entry := range currentManifest.Packages {
		existingByName[entry.Name] = cloneEntry(entry)
	}

	if len(names) == 0 && len(currentManifest.Packages) == 0 {
		return []OutdatedEntry{}, nil
	}

	targets, err := selectTargetEntries(names, m.Config.GlobalPackagesDir(), currentManifest.Packages, existingByName, false)
	if err != nil {
		return nil, err
	}

	targetNames := make([]string, len(targets))
	for i, entry := range targets {
		targetNames[i] = entry.Name
	}

	metas, err := fetchPackageMetas(ctx, reg, targetNames, conc)
	if err != nil {
		return nil, err
	}

	outdated := make([]OutdatedEntry, 0, len(targets))
	for _, entry := range targets {
		meta := metas[entry.Name]
		latestVM, err := resolver.MatchVersion("", meta)
		if err != nil {
			return nil, fmt.Errorf("resolve latest version for %q: %w", entry.Name, err)
		}
		latestVer := strings.TrimSpace(latestVM.Version)
		if latestVer == "" {
			return nil, fmt.Errorf("resolved empty version for %q", entry.Name)
		}

		wantedVer := latestVer
		if specRange := extractSpecRange(entry, meta); specRange != "" {
			wantedVM, matchErr := resolver.MatchVersion(specRange, meta)
			if matchErr == nil {
				if v := strings.TrimSpace(wantedVM.Version); v != "" {
					wantedVer = v
				}
			} else if errors.Is(matchErr, resolver.ErrVersionNotFound) {
				if strings.TrimSpace(entry.Version) != "" {
					wantedVer = entry.Version
				}
			} else {
				return nil, fmt.Errorf("resolve wanted version for %q (%s): %w", entry.Name, specRange, matchErr)
			}
		}

		if entry.Version != wantedVer || entry.Version != latestVer {
			outdated = append(outdated, OutdatedEntry{
				Name:     entry.Name,
				Current:  entry.Version,
				Wanted:   wantedVer,
				Latest:   latestVer,
				Declared: entry.Spec,
				Type:     "global",
			})
		}
	}

	slices.SortFunc(outdated, func(a, b OutdatedEntry) int {
		return strings.Compare(a.Name, b.Name)
	})

	return outdated, nil
}

func selectTargetEntries(
	names []string,
	packagesDir string,
	allEntries []InstalledEntry,
	existingByName map[string]InstalledEntry,
	hintAddGlobal bool,
) ([]InstalledEntry, error) {
	if len(names) == 0 {
		targets := make([]InstalledEntry, len(allEntries))
		for i, entry := range allEntries {
			targets[i] = cloneEntry(entry)
		}
		slices.SortFunc(targets, func(a, b InstalledEntry) int {
			return strings.Compare(a.Name, b.Name)
		})
		return targets, nil
	}

	dedup := make([]string, 0, len(names))
	seen := make(map[string]bool, len(names))
	for _, raw := range names {
		name, err := parseGlobalPackageName(raw, hintAddGlobal)
		if err != nil {
			return nil, err
		}
		if _, err := safePackageDir(packagesDir, name); err != nil {
			return nil, err
		}
		if seen[name] {
			continue
		}
		seen[name] = true
		dedup = append(dedup, name)
	}

	targets := make([]InstalledEntry, 0, len(dedup))
	for _, name := range dedup {
		entry, ok := existingByName[name]
		if !ok {
			return nil, fmt.Errorf("package %q: %w", name, ErrPackageNotInstalled)
		}
		targets = append(targets, cloneEntry(entry))
	}

	slices.SortFunc(targets, func(a, b InstalledEntry) int {
		return strings.Compare(a.Name, b.Name)
	})
	return targets, nil
}

func parseGlobalPackageName(raw string, hintAddGlobal bool) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", errors.New("package name must not be empty")
	}

	name, verRange, err := resolver.ParsePackageSpec(trimmed)
	if err != nil {
		return "", err
	}
	if verRange != "" {
		if hintAddGlobal {
			return "", fmt.Errorf("package %q includes a version specification; use \"n1 add -g %s\" to install a specific version", trimmed, trimmed)
		}
		return "", fmt.Errorf("package name %q must not include a version specification", trimmed)
	}
	return name, nil
}

func fetchPackageMetas(
	ctx context.Context,
	reg *registry.Client,
	names []string,
	conc int,
) (map[string]*registry.PackageMeta, error) {
	results := make([]*registry.PackageMeta, len(names))
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(conc)

	for i, name := range names {
		idx := i
		pkgName := name
		g.Go(func() error {
			if err := gctx.Err(); err != nil {
				return err
			}
			meta, err := reg.FetchPackageMeta(gctx, pkgName)
			if err != nil {
				return fmt.Errorf("fetch metadata for %q: %w", pkgName, err)
			}
			if meta == nil {
				return fmt.Errorf("empty metadata returned for %q", pkgName)
			}
			results[idx] = meta
			return nil
		})
	}

	if err := g.Wait(); err != nil {
		return nil, err
	}

	metas := make(map[string]*registry.PackageMeta, len(names))
	for i, name := range names {
		metas[name] = results[i]
	}
	return metas, nil
}

func isIsolatedInstallHealthy(pkgDir, pkgName, expectedVersion string) bool {
	if strings.TrimSpace(pkgDir) == "" || strings.TrimSpace(expectedVersion) == "" {
		return false
	}

	lf, err := lockfile.Read(pkgDir)
	if err != nil || lf == nil || lf.LockfileVersion != lockfile.CurrentVersion {
		return false
	}
	if lf.Root.Resolved[pkgName] != expectedVersion {
		return false
	}
	if _, ok := lf.PackageMap()[lockfile.PackageKey(pkgName, expectedVersion)]; !ok {
		return false
	}

	nmInfo, err := os.Stat(filepath.Join(pkgDir, "node_modules"))
	if err != nil || !nmInfo.IsDir() {
		return false
	}
	return true
}

func extractSpecRange(entry InstalledEntry, meta *registry.PackageMeta) string {
	spec := strings.TrimSpace(entry.Spec)
	if spec == "" {
		return ""
	}
	if meta != nil && strings.TrimSpace(meta.DistTags[spec]) != "" {
		return spec
	}
	if name, verRange, err := resolver.ParsePackageSpec(spec); err == nil && name == entry.Name {
		return strings.TrimSpace(verRange)
	}
	return spec
}
