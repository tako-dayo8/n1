package resolver

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/Masterminds/semver/v3"
	"golang.org/x/sync/errgroup"

	"github.com/tako-dayo8/n1/internal/lockfile"
	"github.com/tako-dayo8/n1/internal/registry"
)

// maxPeerIterations bounds the fixed-point peer resolution loop so cyclic or
// deeply nested peer graphs always terminate deterministically.
const maxPeerIterations = 32

type peerDecl struct {
	deps map[string]string
	meta map[string]registry.PeerDepMeta
}

type peerRequest struct {
	requesterKey  string
	expectedRange string
}

type peerRangeKey struct {
	peerName      string
	expectedRange string
}

type unresolvablePeerTracker struct {
	notFoundPackages map[string]bool
	unmatchedRanges  map[peerRangeKey]bool
}

func newUnresolvablePeerTracker() *unresolvablePeerTracker {
	return &unresolvablePeerTracker{
		notFoundPackages: make(map[string]bool),
		unmatchedRanges:  make(map[peerRangeKey]bool),
	}
}

func (t *unresolvablePeerTracker) isUnresolvable(peerName, peerRange string) bool {
	if t.notFoundPackages[peerName] {
		return true
	}
	return t.unmatchedRanges[peerRangeKey{
		peerName:      peerName,
		expectedRange: strings.TrimSpace(peerRange),
	}]
}

func (t *unresolvablePeerTracker) markNotFound(peerName string) {
	t.notFoundPackages[peerName] = true
}

func (t *unresolvablePeerTracker) markUnmatchedRange(peerName, peerRange string) {
	t.unmatchedRanges[peerRangeKey{
		peerName:      peerName,
		expectedRange: strings.TrimSpace(peerRange),
	}] = true
}

func normalizePeerDecl(
	deps map[string]string,
	meta map[string]registry.PeerDepMeta,
	ownerLabel string,
) (peerDecl, error) {
	if len(deps) == 0 && len(meta) == 0 {
		return peerDecl{}, nil
	}

	var normDeps map[string]string
	if len(deps) > 0 {
		normDeps = make(map[string]string, len(deps))
		for _, rawName := range sortedMapKeys(deps) {
			name := strings.TrimSpace(rawName)
			if name == "" {
				if ownerLabel == "root" {
					return peerDecl{}, errors.New("root peer dependency name must not be empty")
				}
				return peerDecl{}, fmt.Errorf("peer dependency name for %s must not be empty", ownerLabel)
			}
			normDeps[name] = deps[rawName]
		}
	}

	var normMeta map[string]registry.PeerDepMeta
	if len(meta) > 0 {
		for rawName, entry := range meta {
			if !entry.Optional {
				continue
			}
			name := strings.TrimSpace(rawName)
			if name == "" {
				continue
			}
			if normMeta == nil {
				normMeta = make(map[string]registry.PeerDepMeta)
			}
			normMeta[name] = registry.PeerDepMeta{Optional: true}
		}
	}

	return peerDecl{
		deps: normDeps,
		meta: normMeta,
	}, nil
}

func (s *resolveState) resolvePeers(ctx context.Context) error {
	if len(s.rootPeer) == 0 && len(s.peerDecls) == 0 {
		return nil
	}

	unresolvable := newUnresolvablePeerTracker()
	var finalWarnings []PeerWarning

	for range maxPeerIterations {
		if err := ctx.Err(); err != nil {
			return err
		}

		var iterWarnings []PeerWarning
		changed := false

		// Step B-1: root peerDependencies.
		b1Changed, b1Warnings, err := s.resolveRootPeers(ctx)
		if err != nil {
			return err
		}
		iterWarnings = append(iterWarnings, b1Warnings...)
		if b1Changed {
			changed = true
			s.applyEnrichedLibcAndOptionalFlags()
		}

		// Step B-2: package peerDependencies.
		b2Changed, b2Warnings, err := s.resolvePackagePeers(ctx, unresolvable)
		if err != nil {
			return err
		}
		iterWarnings = append(iterWarnings, b2Warnings...)
		if b2Changed {
			changed = true
			s.applyEnrichedLibcAndOptionalFlags()
		}

		finalWarnings = iterWarnings
		if !changed {
			break
		}
	}

	if err := ctx.Err(); err != nil {
		return err
	}

	// Step B-3: deduplicate and sort peer warnings.
	s.res.PeerWarnings = dedupAndSortPeerWarnings(finalWarnings)
	return nil
}

func (s *resolveState) resolveRootPeers(ctx context.Context) (bool, []PeerWarning, error) {
	if len(s.rootPeer) == 0 {
		return false, nil, nil
	}

	type missingRootPeer struct {
		name      string
		peerRange string
	}

	var (
		warnings []PeerWarning
		missing  []missingRootPeer
	)

	for _, peerName := range sortedMapKeys(s.rootPeer) {
		peerRange := s.rootPeer[peerName]
		isOptional := s.rootPeerMeta[peerName].Optional

		if actualVer, exists := s.res.RootResolved[peerName]; exists {
			satisfied, err := s.satisfiesPeerRange(ctx, peerName, actualVer, peerRange)
			if err != nil {
				return false, nil, err
			}
			if !satisfied {
				warnings = append(warnings, PeerWarning{
					Requester:        "root",
					PeerName:         peerName,
					ExpectedRange:    peerRange,
					InstalledVersion: actualVer,
				})
			}
			continue
		}

		if isOptional {
			continue
		}

		missing = append(missing, missingRootPeer{
			name:      peerName,
			peerRange: peerRange,
		})
	}

	if len(missing) == 0 {
		return false, warnings, nil
	}

	metas := make([]*registry.PackageMeta, len(missing))
	g, gCtx := errgroup.WithContext(ctx)
	g.SetLimit(s.maxConcurrency)

	for idx, item := range missing {
		g.Go(func() error {
			meta, err := s.cache.get(gCtx, item.name)
			if err != nil {
				return fmt.Errorf("fetch metadata for root peer dependency %q: %w", item.name, err)
			}
			metas[idx] = meta
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return false, nil, err
	}

	var wave []resolvedNode
	for idx, item := range missing {
		vm, err := MatchVersionWithOptions(
			item.peerRange,
			metas[idx],
			s.opts.preferredFor(item.name),
			s.opts.avoidRangesFor(item.name),
		)
		if err != nil {
			return false, nil, fmt.Errorf("resolve root peer dependency %s@%s: %w", item.name, item.peerRange, err)
		}
		resolvedVer := strings.TrimSpace(vm.Version)
		if resolvedVer == "" {
			return false, nil, fmt.Errorf("resolved empty version for root peer dependency %s@%s", item.name, item.peerRange)
		}

		s.res.RootResolved[item.name] = resolvedVer
		key := lockfile.PackageKey(item.name, resolvedVer)
		if libc := normalizeStringSlice(vm.Libc); len(libc) > 0 && len(s.enrichedLibc[key]) == 0 {
			s.enrichedLibc[key] = libc
		}
		if !s.visited[key] {
			s.visited[key] = true
			wave = append(wave, resolvedNode{
				name:    item.name,
				version: resolvedVer,
				meta:    vm,
			})
		}
	}

	if len(wave) > 0 {
		if err := s.expandWave(ctx, wave); err != nil {
			return false, nil, err
		}
	}

	return true, warnings, nil
}

func (s *resolveState) resolvePackagePeers(
	ctx context.Context,
	unresolvable *unresolvablePeerTracker,
) (bool, []PeerWarning, error) {
	if len(s.res.Packages) == 0 || len(s.peerDecls) == 0 {
		return false, nil, nil
	}

	pkgKeys := sortedPackageKeys(s.res.Packages)
	reqHoistedCandidates := computeHoistedCandidates(s.res.Packages, false)
	allHoistedCandidates := computeHoistedCandidates(s.res.Packages, true)
	missingPeers := make(map[string][]peerRequest)

	var (
		warnings []PeerWarning
		changed  bool
	)

	for _, nodeKey := range pkgKeys {
		decl, hasPeers := s.peerDecls[nodeKey]
		if !hasPeers || len(decl.deps) == 0 {
			continue
		}

		pkg := s.res.Packages[nodeKey]
		pkgModified := false

		for _, peerName := range sortedMapKeys(decl.deps) {
			peerRange := decl.deps[peerName]
			isOptionalPeer := decl.meta[peerName].Optional

			// Self-peer is immediately satisfied by the package's own version.
			if peerName == pkg.Name {
				if pkg.PeerDependencies[peerName] != pkg.Version {
					if pkg.PeerDependencies == nil {
						pkg.PeerDependencies = make(map[string]string)
					}
					pkg.PeerDependencies[peerName] = pkg.Version
					pkgModified = true
					changed = true
				}
				continue
			}

			candidates := reqHoistedCandidates
			if pkg.Optional {
				candidates = allHoistedCandidates
			}
			if actualVer, exists := findExistingPeer(pkg, peerName, s.res.RootResolved, candidates); exists {
				if pkg.PeerDependencies[peerName] != actualVer {
					if pkg.PeerDependencies == nil {
						pkg.PeerDependencies = make(map[string]string)
					}
					pkg.PeerDependencies[peerName] = actualVer
					pkgModified = true
					changed = true
				}
				if !pkg.Optional {
					satisfied, err := s.satisfiesPeerRange(ctx, peerName, actualVer, peerRange)
					if err != nil {
						return false, nil, err
					}
					if !satisfied {
						warnings = append(warnings, PeerWarning{
							Requester:        nodeKey,
							PeerName:         peerName,
							ExpectedRange:    peerRange,
							InstalledVersion: actualVer,
						})
					}
				}
				continue
			}

			// Optional packages never auto-install new peers and emit no warnings.
			if pkg.Optional || isOptionalPeer {
				continue
			}

			if unresolvable.isUnresolvable(peerName, peerRange) {
				warnings = append(warnings, PeerWarning{
					Requester:        nodeKey,
					PeerName:         peerName,
					ExpectedRange:    peerRange,
					InstalledVersion: "",
				})
				continue
			}

			missingPeers[peerName] = append(missingPeers[peerName], peerRequest{
				requesterKey:  nodeKey,
				expectedRange: peerRange,
			})
		}

		if pkgModified {
			pkg.PeerDependencies = nilIfEmpty(pkg.PeerDependencies)
			s.res.Packages[nodeKey] = pkg
		}
	}

	if len(missingPeers) == 0 {
		return changed, warnings, nil
	}

	missingNames := make([]string, 0, len(missingPeers))
	for name := range missingPeers {
		missingNames = append(missingNames, name)
	}
	slices.Sort(missingNames)

	type fetchedPeerMeta struct {
		meta     *registry.PackageMeta
		notFound bool
	}

	fetched := make([]fetchedPeerMeta, len(missingNames))
	g, gCtx := errgroup.WithContext(ctx)
	g.SetLimit(s.maxConcurrency)

	for idx, peerName := range missingNames {
		g.Go(func() error {
			meta, err := s.cache.get(gCtx, peerName)
			if err != nil {
				if ctx.Err() == nil && errors.Is(err, registry.ErrPackageNotFound) {
					fetched[idx] = fetchedPeerMeta{notFound: true}
					return nil
				}
				return fmt.Errorf("fetch metadata for peer dependency %q: %w", peerName, err)
			}
			fetched[idx] = fetchedPeerMeta{meta: meta}
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return false, nil, err
	}

	var wave []resolvedNode
	for idx, peerName := range missingNames {
		reqs := missingPeers[peerName]
		if fetched[idx].notFound {
			unresolvable.markNotFound(peerName)
			for _, req := range reqs {
				warnings = append(warnings, PeerWarning{
					Requester:        req.requesterKey,
					PeerName:         peerName,
					ExpectedRange:    req.expectedRange,
					InstalledVersion: "",
				})
			}
			continue
		}

		meta := fetched[idx].meta
		vm, ok := resolveMissingPeerVersion(
			reqs,
			meta,
			s.opts.preferredFor(peerName),
			s.opts.avoidRangesFor(peerName),
		)
		if !ok {
			for _, req := range reqs {
				unresolvable.markUnmatchedRange(peerName, req.expectedRange)
				warnings = append(warnings, PeerWarning{
					Requester:        req.requesterKey,
					PeerName:         peerName,
					ExpectedRange:    req.expectedRange,
					InstalledVersion: "",
				})
			}
			continue
		}

		resolvedVer := strings.TrimSpace(vm.Version)
		if resolvedVer == "" {
			return false, nil, fmt.Errorf("resolved empty version for peer dependency %q", peerName)
		}

		s.res.RootResolved[peerName] = resolvedVer
		changed = true

		peerKey := lockfile.PackageKey(peerName, resolvedVer)
		if libc := normalizeStringSlice(vm.Libc); len(libc) > 0 && len(s.enrichedLibc[peerKey]) == 0 {
			s.enrichedLibc[peerKey] = libc
		}
		if !s.visited[peerKey] {
			s.visited[peerKey] = true
			wave = append(wave, resolvedNode{
				name:    peerName,
				version: resolvedVer,
				meta:    vm,
			})
		}

		for _, req := range reqs {
			pkg := s.res.Packages[req.requesterKey]
			if pkg.PeerDependencies == nil {
				pkg.PeerDependencies = make(map[string]string)
			}
			pkg.PeerDependencies[peerName] = resolvedVer
			s.res.Packages[req.requesterKey] = pkg

			if !satisfiesRangeWithMeta(resolvedVer, req.expectedRange, meta) {
				warnings = append(warnings, PeerWarning{
					Requester:        req.requesterKey,
					PeerName:         peerName,
					ExpectedRange:    req.expectedRange,
					InstalledVersion: resolvedVer,
				})
			}
		}
	}

	if len(wave) > 0 {
		if err := s.expandWave(ctx, wave); err != nil {
			return false, nil, err
		}
	}

	return changed, warnings, nil
}

func resolveMissingPeerVersion(
	reqs []peerRequest,
	meta *registry.PackageMeta,
	preferred string,
	avoidRanges []string,
) (registry.VersionMeta, bool) {
	if len(reqs) == 0 || meta == nil || len(meta.Versions) == 0 {
		return registry.VersionMeta{}, false
	}

	if len(reqs) == 1 {
		vm, err := MatchVersionWithOptions(reqs[0].expectedRange, meta, preferred, avoidRanges)
		if err != nil {
			return registry.VersionMeta{}, false
		}
		return vm, true
	}

	ranges := make([]string, len(reqs))
	for i, req := range reqs {
		ranges[i] = req.expectedRange
	}

	if vm, ok := matchPeerIntersection(ranges, meta, preferred, avoidRanges); ok {
		return vm, true
	}

	// Empty intersection: fall back to the first sorted requester whose range
	// matches a published version.
	for _, req := range reqs {
		vm, err := MatchVersionWithOptions(req.expectedRange, meta, preferred, avoidRanges)
		if err == nil {
			return vm, true
		}
	}

	return registry.VersionMeta{}, false
}

func matchPeerIntersection(
	ranges []string,
	meta *registry.PackageMeta,
	preferred string,
	avoidRanges []string,
) (registry.VersionMeta, bool) {
	if len(ranges) == 0 || meta == nil || len(meta.Versions) == 0 {
		return registry.VersionMeta{}, false
	}

	allWildcard := true
	for _, r := range ranges {
		trimmed := strings.TrimSpace(r)
		if trimmed != "" && trimmed != "*" {
			allWildcard = false
			break
		}
	}
	if allWildcard {
		vm, err := MatchVersionWithOptions("*", meta, preferred, avoidRanges)
		return vm, err == nil
	}

	preds := make([]func(verKey string, v *semver.Version) bool, 0, len(ranges))
	for _, r := range ranges {
		pred, ok := compileRangePredicate(r, meta)
		if !ok {
			return registry.VersionMeta{}, false
		}
		preds = append(preds, pred)
	}

	matchesAll := func(verKey string, v *semver.Version) bool {
		for _, pred := range preds {
			if !pred(verKey, v) {
				return false
			}
		}
		return true
	}

	avoid := compileAvoidConstraints(avoidRanges)
	pref := strings.TrimSpace(preferred)
	if pref != "" {
		if vm, ok := meta.Versions[pref]; ok {
			if pv, err := semver.NewVersion(pref); err == nil && matchesAll(pref, pv) && !isAvoidedSemver(pv, avoid) {
				return finalizeVersionMeta(meta, pref, vm), true
			}
		}
	}

	if len(avoid) > 0 {
		if vm, ok := pickHighestVersionKeyed(meta, func(verKey string, v *semver.Version) bool {
			return matchesAll(verKey, v) && !isAvoidedSemver(v, avoid)
		}); ok {
			return vm, true
		}
		if pref != "" {
			if vm, ok := meta.Versions[pref]; ok {
				if pv, err := semver.NewVersion(pref); err == nil && matchesAll(pref, pv) {
					return finalizeVersionMeta(meta, pref, vm), true
				}
			}
		}
	}

	return pickHighestVersionKeyed(meta, matchesAll)
}

func resolveDistTagVersion(tag string, meta *registry.PackageMeta) (string, bool) {
	if meta == nil || len(meta.DistTags) == 0 {
		return "", false
	}
	tagVer := strings.TrimSpace(meta.DistTags[tag])
	if tagVer == "" {
		return "", false
	}
	if _, exists := meta.Versions[tagVer]; !exists {
		return "", false
	}
	return tagVer, true
}

func compileRangePredicate(rawRange string, meta *registry.PackageMeta) (func(verKey string, v *semver.Version) bool, bool) {
	trimmed := strings.TrimSpace(rawRange)
	if trimmed == "" || trimmed == "*" {
		return func(_ string, v *semver.Version) bool {
			return v != nil
		}, true
	}

	if tagVer, ok := resolveDistTagVersion(trimmed, meta); ok {
		tagSemver, tagErr := semver.NewVersion(tagVer)
		return func(verKey string, v *semver.Version) bool {
			if strings.TrimSpace(verKey) == tagVer {
				return true
			}
			return tagErr == nil && v != nil && v.Equal(tagSemver)
		}, true
	}
	if trimmed == "latest" {
		requireStable := hasStableVersion(meta)
		return func(_ string, v *semver.Version) bool {
			if v == nil {
				return false
			}
			if requireStable {
				return v.Prerelease() == ""
			}
			return true
		}, true
	}

	if meta != nil {
		if _, ok := meta.Versions[trimmed]; ok {
			exactSemver, exactErr := semver.NewVersion(trimmed)
			return func(verKey string, v *semver.Version) bool {
				if verKey == trimmed {
					return true
				}
				return exactErr == nil && v != nil && v.Equal(exactSemver)
			}, true
		}
		cleanExact := strings.TrimSpace(strings.TrimPrefix(trimmed, "="))
		cleanExact = strings.TrimPrefix(cleanExact, "v")
		cleanExact = strings.TrimPrefix(cleanExact, "V")
		if cleanExact != "" && cleanExact != trimmed {
			if _, ok := meta.Versions[cleanExact]; ok {
				exactSemver, exactErr := semver.NewVersion(cleanExact)
				return func(verKey string, v *semver.Version) bool {
					if verKey == cleanExact {
						return true
					}
					return exactErr == nil && v != nil && v.Equal(exactSemver)
				}, true
			}
		}
	}

	constraint, err := semver.NewConstraint(normalizeConstraint(trimmed))
	if err != nil {
		return nil, false
	}
	return func(_ string, v *semver.Version) bool {
		return v != nil && constraint.Check(v)
	}, true
}

func pickHighestVersionKeyed(
	meta *registry.PackageMeta,
	match func(verKey string, v *semver.Version) bool,
) (registry.VersionMeta, bool) {
	var (
		bestKey string
		bestVM  registry.VersionMeta
		bestVer *semver.Version
	)

	for verKey, vm := range meta.Versions {
		v, err := semver.NewVersion(strings.TrimSpace(verKey))
		if err != nil {
			continue
		}
		if !match(verKey, v) {
			continue
		}
		if bestVer == nil || v.GreaterThan(bestVer) || (v.Equal(bestVer) && verKey > bestKey) {
			bestKey = verKey
			bestVM = vm
			bestVer = v
		}
	}

	if bestVer == nil {
		return registry.VersionMeta{}, false
	}
	return finalizeVersionMeta(meta, bestKey, bestVM), true
}

func (s *resolveState) satisfiesPeerRange(ctx context.Context, peerName, installedVer, peerRange string) (bool, error) {
	if satisfied, decided := satisfiesRangeNoMeta(installedVer, peerRange); decided {
		return satisfied, nil
	}
	// Fallback for dist-tag peer ranges (e.g. "latest", "next"): check package metadata.
	meta, err := s.cache.get(ctx, peerName)
	if err != nil {
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		return false, nil
	}
	if meta == nil {
		return false, nil
	}
	return satisfiesRangeWithMeta(installedVer, peerRange, meta), nil
}

func satisfiesRangeNoMeta(installedVer, peerRange string) (satisfied, decided bool) {
	ver := strings.TrimSpace(installedVer)
	if ver == "" {
		return false, true
	}

	trimmed := strings.TrimSpace(peerRange)
	if trimmed == "" || trimmed == "*" {
		return true, true
	}
	if ver == trimmed {
		return true, true
	}

	cleanExact := strings.TrimSpace(strings.TrimPrefix(trimmed, "="))
	cleanExact = strings.TrimPrefix(cleanExact, "v")
	cleanExact = strings.TrimPrefix(cleanExact, "V")
	if cleanExact != "" && cleanExact == ver {
		return true, true
	}

	constraint, err := semver.NewConstraint(normalizeConstraint(trimmed))
	if err != nil {
		// Might be a dist-tag (e.g. "latest" or "next"); defer to metadata lookup.
		return false, false
	}

	v, err := semver.NewVersion(ver)
	if err != nil {
		return false, true
	}
	return constraint.Check(v), true
}

func satisfiesRangeWithMeta(installedVer, peerRange string, meta *registry.PackageMeta) bool {
	if satisfied, decided := satisfiesRangeNoMeta(installedVer, peerRange); decided {
		return satisfied
	}

	ver := strings.TrimSpace(installedVer)
	trimmed := strings.TrimSpace(peerRange)
	if tagVer, ok := resolveDistTagVersion(trimmed, meta); ok {
		if tagVer == ver {
			return true
		}
		v1, err1 := semver.NewVersion(ver)
		v2, err2 := semver.NewVersion(tagVer)
		return err1 == nil && err2 == nil && v1.Equal(v2)
	}
	if trimmed == "latest" {
		v, err := semver.NewVersion(ver)
		if err != nil {
			return false
		}
		if hasStableVersion(meta) {
			return v.Prerelease() == ""
		}
		return true
	}
	return false
}

func findExistingPeer(
	pkg lockfile.Package,
	peerName string,
	rootResolved map[string]string,
	hoistedCandidates map[string]string,
) (string, bool) {
	if ver, ok := pkg.Dependencies[peerName]; ok && ver != "" {
		return ver, true
	}
	if ver, ok := rootResolved[peerName]; ok && ver != "" {
		return ver, true
	}
	if ver, ok := hoistedCandidates[peerName]; ok && ver != "" {
		return ver, true
	}
	return "", false
}

// computeHoistedCandidates mirrors HoistedLinker.ComputeHoistLayout by
// selecting the most-referenced version of each package name present in pkgs,
// breaking ties by highest SemVer version and then lexicographical order.
// When includeOptional is false, optional-only packages are excluded so
// required packages do not bind to platform-specific optional dependencies.
func computeHoistedCandidates(pkgs map[string]lockfile.Package, includeOptional bool) map[string]string {
	if len(pkgs) == 0 {
		return nil
	}

	refCounts := make(map[string]map[string]int)
	ensureCandidate := func(name, ver string) {
		if name == "" || ver == "" {
			return
		}
		if refCounts[name] == nil {
			refCounts[name] = make(map[string]int)
		}
		if _, ok := refCounts[name][ver]; !ok {
			refCounts[name][ver] = 0
		}
	}

	for _, key := range sortedPackageKeys(pkgs) {
		p := pkgs[key]
		if !includeOptional && p.Optional {
			continue
		}
		ensureCandidate(p.Name, p.Version)
		for _, depName := range sortedMapKeys(p.Dependencies) {
			depVer := p.Dependencies[depName]
			depPkg, exists := pkgs[lockfile.PackageKey(depName, depVer)]
			if exists && (includeOptional || !depPkg.Optional) {
				ensureCandidate(depName, depVer)
				refCounts[depName][depVer]++
			}
		}
		if includeOptional {
			for _, optName := range sortedMapKeys(p.OptionalDependencies) {
				optVer := p.OptionalDependencies[optName]
				if _, exists := pkgs[lockfile.PackageKey(optName, optVer)]; exists {
					ensureCandidate(optName, optVer)
					refCounts[optName][optVer]++
				}
			}
		}
	}

	hoisted := make(map[string]string, len(refCounts))
	for name, counts := range refCounts {
		bestVer := ""
		bestCount := -1
		for ver, c := range counts {
			if bestVer == "" || c > bestCount || (c == bestCount && compareSemverDesc(ver, bestVer) > 0) {
				bestVer = ver
				bestCount = c
			}
		}
		if bestVer != "" {
			hoisted[name] = bestVer
		}
	}

	return hoisted
}

func compareSemverDesc(a, b string) int {
	va, errA := semver.NewVersion(a)
	vb, errB := semver.NewVersion(b)
	if errA == nil && errB == nil {
		if c := va.Compare(vb); c != 0 {
			return c
		}
	}
	return strings.Compare(a, b)
}

func sortedPackageKeys(pkgs map[string]lockfile.Package) []string {
	keys := make([]string, 0, len(pkgs))
	for k := range pkgs {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

func dedupAndSortPeerWarnings(warnings []PeerWarning) []PeerWarning {
	if len(warnings) == 0 {
		return nil
	}

	out := slices.Clone(warnings)
	slices.SortFunc(out, func(a, b PeerWarning) int {
		if c := strings.Compare(a.Requester, b.Requester); c != 0 {
			return c
		}
		if c := strings.Compare(a.PeerName, b.PeerName); c != 0 {
			return c
		}
		if c := strings.Compare(a.ExpectedRange, b.ExpectedRange); c != 0 {
			return c
		}
		return strings.Compare(a.InstalledVersion, b.InstalledVersion)
	})

	out = slices.CompactFunc(out, func(a, b PeerWarning) bool {
		return a.Requester == b.Requester && a.PeerName == b.PeerName
	})

	return out
}
