package pkgmgr

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/Masterminds/semver/v3"

	"github.com/tako-dayo8/n1/internal/audit"
	"github.com/tako-dayo8/n1/internal/lockfile"
	"github.com/tako-dayo8/n1/internal/project"
	"github.com/tako-dayo8/n1/internal/registry"
	"github.com/tako-dayo8/n1/internal/resolver"
)

var auditOpSpaceReplacer = strings.NewReplacer(
	">= ", ">=",
	"<= ", "<=",
	"=> ", "=>",
	"=< ", "=<",
	"!= ", "!=",
	"~> ", "~>",
	"> ", ">",
	"< ", "<",
	"= ", "=",
	"~ ", "~",
	"^ ", "^",
)

// AuditFixOptions configures Manager.AuditFix behavior.
type AuditFixOptions struct {
	Force      bool
	DryRun     bool
	AuditLevel audit.Severity
}

// AuditFix scans the project's n1.lock for security vulnerabilities and
// automatically resolves safe versions within declared SemVer ranges (Step A).
// When opts.Force is true, direct dependencies that are directly vulnerable or
// transitively reach remaining vulnerabilities may also be upgraded across
// major versions (Step B), updating package.json ranges accordingly.
//
// When opts.DryRun is true, package.json, n1.lock, and node_modules are never
// modified, while the candidate lockfile is still re-scanned to populate After
// and Unfixable in the returned report.
func (m *Manager) AuditFix(ctx context.Context, startDir string, opts AuditFixOptions) (*audit.AuditFixReport, error) {
	ctx, reg, st, lnk, conc, err := m.prepare(ctx)
	if err != nil {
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

	oldLF, err := lockfile.Read(projectDir)
	if err != nil {
		if errors.Is(err, lockfile.ErrNotFound) {
			return nil, fmt.Errorf("%w; run \"n1 install\" first", err)
		}
		return nil, err
	}

	ac := m.auditClient()
	beforeReport, err := ac.Scan(ctx, oldLF, opts.AuditLevel)
	if err != nil {
		return nil, err
	}

	if len(beforeReport.Findings) == 0 {
		return &audit.AuditFixReport{
			DryRun:          opts.DryRun,
			Force:           opts.Force,
			ManifestChanged: false,
			Changes:         []audit.AuditFixChange{},
			Before:          *beforeReport,
			After:           *beforeReport,
		}, nil
	}

	avoidRanges := beforeReport.AvoidRanges()
	beforeInstances := countVulnInstances(beforeReport.Findings)

	// Step A (Pass 1): safe in-range fix (package.json untouched). Keep all
	// existing versions in Preferred so AvoidRanges upgrades vulnerable packages
	// when a safe in-range version exists and falls back to their current
	// version when none exists.
	preferredA1 := buildAuditPreferred(oldLF, nil)
	resA1, err := resolver.ResolveGraphWithOptions(
		ctx,
		reg,
		rootDepsFromPackageJSON(pkg),
		conc,
		resolver.ResolveOptions{
			Preferred:   preferredA1,
			AvoidRanges: avoidRanges,
		},
	)
	if err != nil {
		return nil, err
	}

	finalPkg := clonePackageJSON(pkg)
	var finalRes *resolver.Result
	finalLF := oldLF
	remainingBest := beforeReport.Findings
	bestInstances := beforeInstances

	lfA1 := buildLockfile(finalPkg, resA1)
	remA1 := remainingFindingsInLockfile(beforeReport.Findings, lfA1)
	if instA1 := countVulnInstances(remA1); instA1 < bestInstances {
		finalRes = resA1
		finalLF = lfA1
		remainingBest = remA1
		bestInstances = instA1
	}

	// Step A (Pass 2): if vulnerabilities remain, try unpinning strict
	// ancestors of remaining vulnerable (name@version) nodes so in-range parent
	// updates can pull safe transitive versions. Accept only if vulnerability
	// count strictly decreases.
	if len(remainingBest) > 0 {
		strictAncestors := collectStrictAncestorsOfKeys(finalLF, vulnerablePackageKeys(remainingBest))
		if len(strictAncestors) > 0 {
			preferredA2 := buildAuditPreferred(oldLF, strictAncestors)
			resA2, errA2 := resolver.ResolveGraphWithOptions(
				ctx,
				reg,
				rootDepsFromPackageJSON(pkg),
				conc,
				resolver.ResolveOptions{
					Preferred:   preferredA2,
					AvoidRanges: avoidRanges,
				},
			)
			if errA2 != nil {
				return nil, errA2
			}
			lfA2 := buildLockfile(finalPkg, resA2)
			remA2 := remainingFindingsInLockfile(beforeReport.Findings, lfA2)
			if instA2 := countVulnInstances(remA2); instA2 < bestInstances {
				finalRes = resA2
				finalLF = lfA2
				remainingBest = remA2
			}
		}
	}

	manifestChanged := false

	// Step B: optional --force direct dependency major upgrades.
	if opts.Force && len(remainingBest) > 0 {
		forcedPkg, forcedRes, forcedLF, forcedChanged, forceErr := m.tryForceAuditFix(
			ctx,
			reg,
			conc,
			oldLF,
			finalPkg,
			finalLF,
			beforeReport.Findings,
			remainingBest,
			avoidRanges,
		)
		if forceErr != nil {
			return nil, forceErr
		}
		if forcedChanged {
			finalPkg = forcedPkg
			finalRes = forcedRes
			finalLF = forcedLF
			manifestChanged = true
		}
	}

	if finalRes != nil {
		m.emitWarnings(finalRes.Warnings)
	}

	changes := computeAuditFixChanges(pkg, finalPkg, oldLF, finalLF)
	hasUpdates := len(changes) > 0 || manifestChanged

	if opts.DryRun {
		afterReport, scanErr := ac.Scan(ctx, finalLF, opts.AuditLevel)
		if scanErr != nil {
			return nil, scanErr
		}
		var unfixable []audit.Finding
		if len(afterReport.Findings) > 0 {
			unfixable = slices.Clone(afterReport.Findings)
		}
		return &audit.AuditFixReport{
			DryRun:          true,
			Force:           opts.Force,
			ManifestChanged: manifestChanged,
			Changes:         changes,
			Unfixable:       unfixable,
			Before:          *beforeReport,
			After:           *afterReport,
		}, nil
	}

	if hasUpdates {
		if err := m.Config.EnsureDirs(); err != nil {
			return nil, err
		}

		host, err := resolveHostPlatform(m.Platform)
		if err != nil {
			return nil, err
		}

		graph, report, err := BuildLinkerGraph(finalLF.Root.Resolved, finalLF.Packages, st, host)
		if err != nil {
			return nil, err
		}

		filteredPkgs := filterPackagesForGraph(finalLF.Packages, graph)
		if _, err := m.downloadMissing(ctx, reg, st, conc, filteredPkgs); err != nil {
			return nil, err
		}

		m.logLinking(len(graph.Packages), report.SkippedOptional, host)
		if err := lnk.Link(projectDir, graph); err != nil {
			return nil, fmt.Errorf("link node_modules: %w", err)
		}

		if err := lockfile.Write(projectDir, finalLF); err != nil {
			return nil, err
		}
		if manifestChanged {
			if err := project.WritePackageJSON(projectDir, finalPkg); err != nil {
				return nil, err
			}
		}
	}

	afterReport := beforeReport
	if hasUpdates {
		scanned, scanErr := ac.Scan(ctx, finalLF, opts.AuditLevel)
		if scanErr != nil {
			return nil, scanErr
		}
		afterReport = scanned
	}

	var unfixable []audit.Finding
	if len(afterReport.Findings) > 0 {
		unfixable = slices.Clone(afterReport.Findings)
	}

	return &audit.AuditFixReport{
		DryRun:          false,
		Force:           opts.Force,
		ManifestChanged: manifestChanged,
		Changes:         changes,
		Unfixable:       unfixable,
		Before:          *beforeReport,
		After:           *afterReport,
	}, nil
}

func (m *Manager) tryForceAuditFix(
	ctx context.Context,
	reg *registry.Client,
	conc int,
	oldLF *lockfile.Lockfile,
	basePkg *project.PackageJSON,
	baseLF *lockfile.Lockfile,
	allFindings []audit.Finding,
	remainingBase []audit.Finding,
	avoidRanges map[string][]string,
) (
	forcedPkg *project.PackageJSON,
	forcedRes *resolver.Result,
	forcedLF *lockfile.Lockfile,
	changed bool,
	err error,
) {
	stillVulnNames := vulnerablePackageSet(remainingBase)
	stillVulnKeys := vulnerablePackageKeys(remainingBase)
	forceTargets, parentVulnReach := findForceUpgradeDirectTargets(basePkg, baseLF, stillVulnNames, stillVulnKeys)
	if len(forceTargets) == 0 {
		return nil, nil, nil, false, nil
	}

	metas, err := fetchPackageMetasConcurrent(ctx, reg, forceTargets, conc)
	if err != nil {
		return nil, nil, nil, false, err
	}

	candidatePkg := clonePackageJSON(basePkg)
	upgradedTargets := make(map[string]bool)
	for _, name := range forceTargets {
		meta := metas[name]
		vm, matchErr := resolver.MatchVersionWithOptions("", meta, "", avoidRanges[name])
		if matchErr != nil {
			continue
		}
		ver := strings.TrimSpace(vm.Version)
		if ver == "" {
			continue
		}
		// Do not perform a breaking upgrade on a directly vulnerable package
		// if even the best available latest version is still vulnerable.
		if stillVulnNames[name] && isVersionInAnyRange(ver, avoidRanges[name]) {
			continue
		}
		if _, _, rangeChanged := updatePackageJSONRange(candidatePkg, name, ver, false); rangeChanged {
			upgradedTargets[name] = true
		}
	}

	if len(upgradedTargets) == 0 {
		return nil, nil, nil, false, nil
	}

	strictAncestors := collectStrictAncestorsOfKeys(baseLF, stillVulnKeys)

	resolveCandidate := func(pkgCopy *project.PackageJSON, excludeNames map[string]bool) (*resolver.Result, *lockfile.Lockfile, error) {
		fetcher := resolver.MetaFetcher(&prefetchedMetaFetcher{
			base:       reg,
			prefetched: metas,
		})
		excluded := make(map[string]bool, len(excludeNames)+len(strictAncestors))
		for name := range strictAncestors {
			excluded[name] = true
		}
		for name := range excludeNames {
			excluded[name] = true
		}
		preferred := buildAuditPreferred(oldLF, excluded)
		res, resErr := resolver.ResolveGraphWithOptions(
			ctx,
			fetcher,
			rootDepsFromPackageJSON(pkgCopy),
			conc,
			resolver.ResolveOptions{
				Preferred:   preferred,
				AvoidRanges: avoidRanges,
			},
		)
		if resErr != nil {
			return nil, nil, resErr
		}
		return res, buildLockfile(pkgCopy, res), nil
	}

	resB, lfB, err := resolveCandidate(candidatePkg, upgradedTargets)
	if err != nil {
		return nil, nil, nil, false, err
	}

	remainingB := remainingFindingsInLockfile(allFindings, lfB)

	// Revert any indirect-only parent upgrades that failed to remove at least
	// one previously reachable vulnerable (name@version) key from their
	// dependency subgraph.
	revertedAny := false
	stillVulnKeysB := vulnerablePackageKeys(remainingB)
	for name := range upgradedTargets {
		if stillVulnNames[name] {
			continue
		}
		beforeVulnKeys := parentVulnReach[name]
		if len(beforeVulnKeys) == 0 {
			continue
		}
		afterReachKeys := collectReachableKeysFromLockfile(lfB, []string{name})
		fixedAtLeastOne := false
		for vulnKey := range beforeVulnKeys {
			if !stillVulnKeysB[vulnKey] || !afterReachKeys[vulnKey] {
				fixedAtLeastOne = true
				break
			}
		}
		if !fixedAtLeastOne {
			restorePackageJSONRange(candidatePkg, basePkg, name)
			delete(upgradedTargets, name)
			revertedAny = true
		}
	}

	if len(upgradedTargets) == 0 {
		return nil, nil, nil, false, nil
	}

	if revertedAny {
		resB, lfB, err = resolveCandidate(candidatePkg, upgradedTargets)
		if err != nil {
			return nil, nil, nil, false, err
		}
		remainingB = remainingFindingsInLockfile(allFindings, lfB)
	}

	if countVulnInstances(remainingB) >= countVulnInstances(remainingBase) {
		return nil, nil, nil, false, nil
	}

	return candidatePkg, resB, lfB, true, nil
}

func restorePackageJSONRange(dst, src *project.PackageJSON, name string) {
	restoreSection := func(dstMap, srcMap map[string]string) {
		if prev, ok := srcMap[name]; ok {
			if dstMap != nil {
				dstMap[name] = prev
			}
		}
	}
	restoreSection(dst.OptionalDependencies, src.OptionalDependencies)
	restoreSection(dst.Dependencies, src.Dependencies)
	restoreSection(dst.DevDependencies, src.DevDependencies)
	restoreSection(dst.PeerDependencies, src.PeerDependencies)
}

func findForceUpgradeDirectTargets(
	pkg *project.PackageJSON,
	lf *lockfile.Lockfile,
	stillVulnNames map[string]bool,
	stillVulnKeys map[string]bool,
) (targets []string, parentVulnReach map[string]map[string]bool) {
	directCandidates := targetDirectDepsForUpdate(pkg, false)
	parentVulnReach = make(map[string]map[string]bool)

	for _, name := range directCandidates {
		if stillVulnNames[name] {
			targets = append(targets, name)
			continue
		}
		reachableKeys := collectReachableKeysFromLockfile(lf, []string{name})
		var reachedVulnKeys map[string]bool
		for vulnKey := range stillVulnKeys {
			if reachableKeys[vulnKey] {
				if reachedVulnKeys == nil {
					reachedVulnKeys = make(map[string]bool)
				}
				reachedVulnKeys[vulnKey] = true
			}
		}
		if len(reachedVulnKeys) > 0 {
			targets = append(targets, name)
			parentVulnReach[name] = reachedVulnKeys
		}
	}

	slices.Sort(targets)
	return targets, parentVulnReach
}

func buildAuditPreferred(
	oldLF *lockfile.Lockfile,
	excluded map[string]bool,
) map[string]string {
	if oldLF == nil {
		return nil
	}

	preferred := make(map[string]string)
	for name, ver := range oldLF.Root.Resolved {
		if excluded[name] || strings.TrimSpace(ver) == "" {
			continue
		}
		preferred[name] = ver
	}

	versionsByName := packageVersionsMap(oldLF)
	for name, vers := range versionsByName {
		if excluded[name] {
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

// collectStrictAncestorsOfKeys returns the set of package names that have a
// directed dependency path of length >= 1 to any target (name@version) key in
// lf, excluding package names that are themselves among targetKeys.
func collectStrictAncestorsOfKeys(lf *lockfile.Lockfile, targetKeys map[string]bool) map[string]bool {
	if lf == nil || len(targetKeys) == 0 {
		return nil
	}

	targetPkgNames := make(map[string]bool, len(targetKeys))
	pkgMap := lf.PackageMap()
	for key := range targetKeys {
		if p, ok := pkgMap[key]; ok {
			targetPkgNames[p.Name] = true
		}
	}

	reverseParents := make(map[string]map[string]bool)
	addReverse := func(childKey, parentKey string) {
		if childKey == "" || parentKey == "" || childKey == parentKey {
			return
		}
		set := reverseParents[childKey]
		if set == nil {
			set = make(map[string]bool)
			reverseParents[childKey] = set
		}
		set[parentKey] = true
	}

	for _, p := range lf.Packages {
		parentKey := lockfile.PackageKey(p.Name, p.Version)
		for depName, depVer := range p.Dependencies {
			addReverse(lockfile.PackageKey(depName, depVer), parentKey)
		}
		for optName, optVer := range p.OptionalDependencies {
			addReverse(lockfile.PackageKey(optName, optVer), parentKey)
		}
		for peerName, peerVer := range p.PeerDependencies {
			addReverse(lockfile.PackageKey(peerName, peerVer), parentKey)
		}
	}

	visitedKeys := make(map[string]bool, len(targetKeys))
	queue := make([]string, 0, len(targetKeys))
	for key := range targetKeys {
		visitedKeys[key] = true
		queue = append(queue, key)
	}

	ancestors := make(map[string]bool)
	for head := 0; head < len(queue); head++ {
		currKey := queue[head]
		for parentKey := range reverseParents[currKey] {
			if visitedKeys[parentKey] {
				continue
			}
			visitedKeys[parentKey] = true
			queue = append(queue, parentKey)
			if p, ok := pkgMap[parentKey]; ok && !targetPkgNames[p.Name] {
				ancestors[p.Name] = true
			}
		}
	}

	if len(ancestors) == 0 {
		return nil
	}
	return ancestors
}

func collectReachableKeysFromLockfile(lf *lockfile.Lockfile, startNames []string) map[string]bool {
	reachable := make(map[string]bool)
	if lf == nil || len(startNames) == 0 {
		return reachable
	}

	pkgMap := lf.PackageMap()
	queue := make([]string, 0, len(startNames))

	enqueue := func(name, ver string) {
		if name == "" || ver == "" {
			return
		}
		key := lockfile.PackageKey(name, ver)
		if reachable[key] {
			return
		}
		if _, ok := pkgMap[key]; ok {
			reachable[key] = true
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

func vulnerablePackageKeys(findings []audit.Finding) map[string]bool {
	keys := make(map[string]bool)
	for _, f := range findings {
		name := strings.TrimSpace(f.Package)
		if name == "" {
			continue
		}
		for _, ver := range f.InstalledVersions {
			v := strings.TrimSpace(ver)
			if v == "" {
				continue
			}
			keys[lockfile.PackageKey(name, v)] = true
		}
	}
	return keys
}

func vulnerablePackageSet(findings []audit.Finding) map[string]bool {
	set := make(map[string]bool, len(findings))
	for _, f := range findings {
		if name := strings.TrimSpace(f.Package); name != "" {
			set[name] = true
		}
	}
	return set
}

func remainingFindingsInLockfile(findings []audit.Finding, lf *lockfile.Lockfile) []audit.Finding {
	if len(findings) == 0 || lf == nil || len(lf.Packages) == 0 {
		return nil
	}

	versionsByPkg := packageVersionsMap(lf)
	var remaining []audit.Finding

	for _, f := range findings {
		installed := versionsByPkg[f.Package]
		if len(installed) == 0 {
			continue
		}
		matched := matchingVulnerableVersions(installed, f.VulnerableVersions, f.InstalledVersions)
		if len(matched) == 0 {
			continue
		}
		cp := f
		cp.InstalledVersions = matched
		remaining = append(remaining, cp)
	}

	audit.SortFindings(remaining)
	return remaining
}

func matchingVulnerableVersions(installed []string, vulnRange string, origInstalled []string) []string {
	trimmed := strings.TrimSpace(vulnRange)
	if trimmed == "" || trimmed == "*" {
		return slices.Clone(installed)
	}

	c, err := semver.NewConstraint(normalizeAuditConstraint(trimmed))
	if err != nil {
		// Fall back to checking if any originally affected version is still present.
		origSet := make(map[string]bool, len(origInstalled))
		for _, v := range origInstalled {
			origSet[v] = true
		}
		var out []string
		for _, v := range installed {
			if origSet[v] {
				out = append(out, v)
			}
		}
		return out
	}
	c.IncludePrerelease = true

	var matched []string
	for _, rawVer := range installed {
		v, vErr := semver.NewVersion(strings.TrimSpace(rawVer))
		if vErr != nil {
			continue
		}
		if c.Check(v) {
			matched = append(matched, rawVer)
		}
	}
	return matched
}

func isVersionInAnyRange(ver string, ranges []string) bool {
	if len(ranges) == 0 {
		return false
	}
	v, err := semver.NewVersion(strings.TrimSpace(ver))
	if err != nil {
		return false
	}
	for _, raw := range ranges {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		if trimmed == "*" {
			return true
		}
		c, cErr := semver.NewConstraint(normalizeAuditConstraint(trimmed))
		if cErr != nil {
			continue
		}
		c.IncludePrerelease = true
		if c.Check(v) {
			return true
		}
	}
	return false
}

func normalizeAuditConstraint(raw string) string {
	collapsed := strings.Join(strings.Fields(raw), " ")
	return auditOpSpaceReplacer.Replace(collapsed)
}

func countVulnInstances(findings []audit.Finding) int {
	total := 0
	for _, f := range findings {
		if len(f.InstalledVersions) == 0 {
			total++
			continue
		}
		total += len(f.InstalledVersions)
	}
	return total
}

func computeAuditFixChanges(
	oldPkg *project.PackageJSON,
	newPkg *project.PackageJSON,
	oldLF *lockfile.Lockfile,
	newLF *lockfile.Lockfile,
) []audit.AuditFixChange {
	directSet := declaredDirectDepSet(oldPkg)
	oldVersMap := packageVersionsMap(oldLF)
	newVersMap := packageVersionsMap(newLF)

	allNames := make(map[string]struct{}, len(directSet)+len(oldVersMap)+len(newVersMap))
	for name := range directSet {
		allNames[name] = struct{}{}
	}
	for name := range oldVersMap {
		allNames[name] = struct{}{}
	}
	for name := range newVersMap {
		allNames[name] = struct{}{}
	}

	changes := make([]audit.AuditFixChange, 0)
	for _, name := range slices.Sorted(maps.Keys(allNames)) {
		if directSet[name] {
			fromVer := ""
			toVer := ""
			if oldLF != nil {
				fromVer = oldLF.Root.Resolved[name]
			}
			if newLF != nil {
				toVer = newLF.Root.Resolved[name]
			}
			oldRng := declaredRangeFor(oldPkg, name)
			newRng := declaredRangeFor(newPkg, name)
			if oldRng == newRng {
				oldRng = ""
				newRng = ""
			}
			if fromVer != toVer || oldRng != "" {
				changes = append(changes, audit.AuditFixChange{
					Package:     name,
					From:        fromVer,
					To:          toVer,
					Direct:      true,
					MajorChange: isMajorChange(fromVer, toVer),
					OldRange:    oldRng,
					NewRange:    newRng,
				})
				continue
			}
			// Fall through to check if a nested duplicate copy of this direct
			// dependency changed version.
		}

		fromVer, toVer, changed := diffPackageVersions(oldVersMap[name], newVersMap[name])
		if !changed {
			continue
		}
		changes = append(changes, audit.AuditFixChange{
			Package:     name,
			From:        fromVer,
			To:          toVer,
			Direct:      false,
			MajorChange: isMajorChangeRange(fromVer, toVer),
		})
	}

	return changes
}

func isMajorChange(from, to string) bool {
	vf, errF := semver.NewVersion(strings.TrimSpace(from))
	vt, errT := semver.NewVersion(strings.TrimSpace(to))
	if errF != nil || errT != nil {
		return false
	}
	return vf.Major() != vt.Major()
}

func isMajorChangeRange(from, to string) bool {
	fromParts := strings.Split(from, ",")
	toParts := strings.Split(to, ",")
	if len(fromParts) == 0 || len(toParts) == 0 {
		return false
	}
	return isMajorChange(fromParts[0], toParts[len(toParts)-1])
}
