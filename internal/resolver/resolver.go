package resolver

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/Masterminds/semver/v3"
	"golang.org/x/sync/errgroup"

	"github.com/tako-dayo8/n1/internal/lockfile"
	"github.com/tako-dayo8/n1/internal/platform"
	"github.com/tako-dayo8/n1/internal/registry"
)

// DefaultConcurrency is the default maximum number of concurrent metadata
// fetches and dependency edge resolutions performed by Resolve.
const DefaultConcurrency = 16

// ErrVersionNotFound indicates that no published version satisfies the requested range.
var ErrVersionNotFound = errors.New("matching package version not found")

// MetaFetcher retrieves npm abbreviated package metadata for a single package.
// *registry.Client implements this interface.
type MetaFetcher interface {
	FetchPackageMeta(ctx context.Context, pkgName string) (*registry.PackageMeta, error)
}

// VersionMetaFetcher retrieves the manifest for a specific published version of
// a package. *registry.Client implements this interface alongside MetaFetcher.
type VersionMetaFetcher interface {
	FetchVersionMeta(ctx context.Context, pkgName, version string) (*registry.VersionMeta, error)
}

// RootDeps separates required and optional root dependency specifications.
// When a package name appears in both Required and Optional, Optional takes
// precedence (matching npm semantics).
type RootDeps struct {
	Required map[string]string
	Optional map[string]string
}

// Result holds the resolved root dependencies, the complete logical dependency
// graph keyed by lockfile.PackageKey(name, version), and any non-fatal warnings
// (such as skipped optional dependencies).
type Result struct {
	RootResolved map[string]string
	Packages     map[string]lockfile.Package
	Warnings     []string
}

var opSpaceReplacer = strings.NewReplacer(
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

// ParsePackageSpec parses an npm package specification such as "lodash",
// "lodash@^4.17.21", "@types/node", or "@types/node@^22.0.0" into its package
// name and optional version range.
func ParsePackageSpec(spec string) (name, versionRange string, err error) {
	trimmed := strings.TrimSpace(spec)
	if trimmed == "" {
		return "", "", errors.New("package specification must not be empty")
	}

	if strings.HasPrefix(trimmed, "@") {
		rest := trimmed[1:]
		slashIdx := strings.IndexByte(rest, '/')
		if slashIdx <= 0 {
			return "", "", fmt.Errorf("invalid scoped package specification %q", spec)
		}

		scope := rest[:slashIdx]
		afterSlash := rest[slashIdx+1:]
		if afterSlash == "" {
			return "", "", fmt.Errorf("invalid scoped package specification %q: missing package name", spec)
		}

		pkgPart, rangePart, hasAt := strings.Cut(afterSlash, "@")
		if !isValidNameSegment(scope) || !isValidNameSegment(pkgPart) {
			return "", "", fmt.Errorf("invalid scoped package specification %q", spec)
		}
		versionRange = strings.TrimSpace(rangePart)
		if hasAt && versionRange == "" {
			return "", "", fmt.Errorf("invalid scoped package specification %q: missing version range", spec)
		}

		return "@" + scope + "/" + pkgPart, versionRange, nil
	}

	pkgName, rangePart, hasAt := strings.Cut(trimmed, "@")
	if !isValidNameSegment(pkgName) {
		return "", "", fmt.Errorf("invalid package specification %q", spec)
	}
	versionRange = strings.TrimSpace(rangePart)
	if hasAt && versionRange == "" {
		return "", "", fmt.Errorf("invalid package specification %q: missing version range", spec)
	}

	return pkgName, versionRange, nil
}

func isValidNameSegment(seg string) bool {
	if seg == "" || seg == "." || seg == ".." {
		return false
	}
	return !strings.ContainsAny(seg, " \t\r\n/@\\")
}

// MatchVersion selects the best matching VersionMeta from meta for the given
// npm versionRange, dist-tag, or exact version.
func MatchVersion(versionRange string, meta *registry.PackageMeta) (registry.VersionMeta, error) {
	if meta == nil {
		return registry.VersionMeta{}, errors.New("package metadata is nil")
	}
	if len(meta.Versions) == 0 {
		return registry.VersionMeta{}, fmt.Errorf("%w: no versions available for %q", ErrVersionNotFound, meta.Name)
	}

	trimmed := strings.TrimSpace(versionRange)

	// 1. Empty, "*", or "latest": prefer dist-tags["latest"], then highest stable
	// SemVer, falling back to highest overall SemVer if only prereleases exist.
	if trimmed == "" || trimmed == "*" || trimmed == "latest" {
		if vm, ok := matchDistTag("latest", meta); ok {
			return vm, nil
		}
		if vm, ok := pickHighestVersion(meta, func(v *semver.Version) bool {
			return v.Prerelease() == ""
		}); ok {
			return vm, nil
		}
		if vm, ok := pickHighestVersion(meta, func(*semver.Version) bool {
			return true
		}); ok {
			return vm, nil
		}
		return registry.VersionMeta{}, fmt.Errorf("%w: %s", ErrVersionNotFound, specLabel(meta.Name, trimmed))
	}

	// 2. Exact dist-tag match (e.g. "next", "beta").
	if vm, ok := matchDistTag(trimmed, meta); ok {
		return vm, nil
	}

	// 3. Exact version match (verbatim, or after stripping optional leading "=" and "v").
	if vm, ok := meta.Versions[trimmed]; ok {
		return finalizeVersionMeta(meta, trimmed, vm), nil
	}
	cleanExact := strings.TrimSpace(strings.TrimPrefix(trimmed, "="))
	cleanExact = strings.TrimPrefix(cleanExact, "v")
	cleanExact = strings.TrimPrefix(cleanExact, "V")
	if cleanExact != "" && cleanExact != trimmed {
		if vm, ok := meta.Versions[cleanExact]; ok {
			return finalizeVersionMeta(meta, cleanExact, vm), nil
		}
	}

	// 4. SemVer range constraint.
	normalized := normalizeConstraint(trimmed)
	constraint, err := semver.NewConstraint(normalized)
	if err != nil {
		return registry.VersionMeta{}, fmt.Errorf("invalid version range %q: %w", trimmed, err)
	}

	if vm, ok := pickHighestVersion(meta, func(v *semver.Version) bool {
		return constraint.Check(v)
	}); ok {
		return vm, nil
	}

	return registry.VersionMeta{}, fmt.Errorf("%w: %s", ErrVersionNotFound, specLabel(meta.Name, trimmed))
}

func matchDistTag(tag string, meta *registry.PackageMeta) (registry.VersionMeta, bool) {
	if len(meta.DistTags) == 0 {
		return registry.VersionMeta{}, false
	}
	ver, ok := meta.DistTags[tag]
	if !ok {
		return registry.VersionMeta{}, false
	}
	ver = strings.TrimSpace(ver)
	if ver == "" {
		return registry.VersionMeta{}, false
	}
	vm, exists := meta.Versions[ver]
	if !exists {
		return registry.VersionMeta{}, false
	}
	return finalizeVersionMeta(meta, ver, vm), true
}

func pickHighestVersion(meta *registry.PackageMeta, match func(*semver.Version) bool) (registry.VersionMeta, bool) {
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
		if !match(v) {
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

func finalizeVersionMeta(meta *registry.PackageMeta, key string, vm registry.VersionMeta) registry.VersionMeta {
	if strings.TrimSpace(vm.Version) == "" {
		vm.Version = strings.TrimSpace(key)
	}
	if strings.TrimSpace(vm.Name) == "" && strings.TrimSpace(meta.Name) != "" {
		vm.Name = strings.TrimSpace(meta.Name)
	}
	return vm
}

func normalizeConstraint(raw string) string {
	collapsed := strings.Join(strings.Fields(raw), " ")
	return opSpaceReplacer.Replace(collapsed)
}

func specLabel(pkgName, versionRange string) string {
	name := strings.TrimSpace(pkgName)
	if name == "" {
		return versionRange
	}
	if versionRange == "" {
		return name
	}
	return name + "@" + versionRange
}

type metaCall struct {
	done chan struct{}
	meta *registry.PackageMeta
	err  error
}

type metaCache struct {
	fetcher MetaFetcher
	mu      sync.Mutex
	calls   map[string]*metaCall
}

func newMetaCache(fetcher MetaFetcher) *metaCache {
	return &metaCache{
		fetcher: fetcher,
		calls:   make(map[string]*metaCall),
	}
}

func (c *metaCache) get(ctx context.Context, pkgName string) (*registry.PackageMeta, error) {
	c.mu.Lock()
	if call, ok := c.calls[pkgName]; ok {
		c.mu.Unlock()
		select {
		case <-call.done:
			return call.meta, call.err
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	call := &metaCall{done: make(chan struct{})}
	c.calls[pkgName] = call
	c.mu.Unlock()

	defer close(call.done)
	meta, err := c.fetcher.FetchPackageMeta(ctx, pkgName)
	if err == nil && meta == nil {
		err = fmt.Errorf("empty metadata returned for package %q", pkgName)
	}
	call.meta = meta
	call.err = err
	return meta, err
}

type versionMetaCall struct {
	done chan struct{}
	meta registry.VersionMeta
	err  error
}

type versionMetaCache struct {
	fetcher VersionMetaFetcher
	mu      sync.Mutex
	calls   map[string]*versionMetaCall
}

func newVersionMetaCache(fetcher VersionMetaFetcher) *versionMetaCache {
	if fetcher == nil {
		return nil
	}
	return &versionMetaCache{
		fetcher: fetcher,
		calls:   make(map[string]*versionMetaCall),
	}
}

func (c *versionMetaCache) get(ctx context.Context, pkgName, version string) (registry.VersionMeta, error) {
	key := lockfile.PackageKey(pkgName, version)
	c.mu.Lock()
	if call, ok := c.calls[key]; ok {
		c.mu.Unlock()
		select {
		case <-call.done:
			return call.meta, call.err
		case <-ctx.Done():
			return registry.VersionMeta{}, ctx.Err()
		}
	}
	call := &versionMetaCall{done: make(chan struct{})}
	c.calls[key] = call
	c.mu.Unlock()

	defer close(call.done)
	vm, err := c.fetcher.FetchVersionMeta(ctx, pkgName, version)
	if err == nil && vm == nil {
		err = fmt.Errorf("empty version metadata returned for %s@%s", pkgName, version)
	}
	if err == nil {
		resolved := *vm
		if strings.TrimSpace(resolved.Name) == "" {
			resolved.Name = pkgName
		}
		if strings.TrimSpace(resolved.Version) == "" {
			resolved.Version = version
		}
		call.meta = resolved
	}
	call.err = err
	return call.meta, call.err
}

type depEdge struct {
	name         string
	versionRange string
	optional     bool
}

type edgeResolution struct {
	version string
	meta    registry.VersionMeta
	skipped bool
	warning string
}

type resolvedNode struct {
	name    string
	version string
	meta    registry.VersionMeta
}

var linuxProbePlatform = platform.Platform{
	OS:   "linux",
	CPU:  "x64",
	Libc: platform.LibcGlibc,
}

func osAllowsLinux(osList []string) bool {
	if len(osList) == 0 {
		return true
	}
	return linuxProbePlatform.Matches(osList, nil, nil)
}

func exactSemverVersion(versionRange string) (string, bool) {
	trimmed := strings.TrimSpace(versionRange)
	if trimmed == "" || strings.ContainsAny(trimmed, " \t\r\n") {
		return "", false
	}
	v, err := semver.StrictNewVersion(trimmed)
	if err != nil || v.Metadata() != "" {
		return "", false
	}
	return trimmed, true
}

// collectEdges validates and merges required and optional dependency maps.
// When a name appears in both maps, npm semantics apply: it is treated as an
// optional edge using the optional range.
func collectEdges(required, optional map[string]string, ownerLabel string) (edges []depEdge, requiredNames []string, err error) {
	optMap := make(map[string]string, len(optional))
	for _, rawName := range sortedMapKeys(optional) {
		name := strings.TrimSpace(rawName)
		if name == "" {
			if ownerLabel == "root" {
				return nil, nil, errors.New("root optional dependency name must not be empty")
			}
			return nil, nil, fmt.Errorf("optional dependency name for %s must not be empty", ownerLabel)
		}
		optMap[name] = optional[rawName]
	}

	reqMap := make(map[string]string, len(required))
	for _, rawName := range sortedMapKeys(required) {
		name := strings.TrimSpace(rawName)
		if name == "" {
			if ownerLabel == "root" {
				return nil, nil, errors.New("root dependency name must not be empty")
			}
			return nil, nil, fmt.Errorf("dependency name for %s must not be empty", ownerLabel)
		}
		if _, overridden := optMap[name]; overridden {
			continue
		}
		reqMap[name] = required[rawName]
	}

	reqKeys := sortedMapKeys(reqMap)
	optKeys := sortedMapKeys(optMap)
	edges = make([]depEdge, 0, len(reqKeys)+len(optKeys))
	for _, name := range reqKeys {
		edges = append(edges, depEdge{
			name:         name,
			versionRange: reqMap[name],
			optional:     false,
		})
	}
	for _, name := range optKeys {
		edges = append(edges, depEdge{
			name:         name,
			versionRange: optMap[name],
			optional:     true,
		})
	}
	return edges, reqKeys, nil
}

func resolveEdge(
	ctx context.Context,
	cache *metaCache,
	vCache *versionMetaCache,
	edge depEdge,
	parentLabel string,
) (edgeResolution, error) {
	if err := ctx.Err(); err != nil {
		return edgeResolution{}, err
	}

	var (
		vm                  registry.VersionMeta
		fromVersionEndpoint bool
	)

	if edge.optional && vCache != nil {
		if exactVer, ok := exactSemverVersion(edge.versionRange); ok {
			fetched, err := vCache.get(ctx, edge.name, exactVer)
			if err != nil {
				if ctx.Err() == nil && (errors.Is(err, registry.ErrPackageNotFound) || errors.Is(err, ErrVersionNotFound)) {
					return edgeResolution{
						skipped: true,
						warning: fmt.Sprintf("skipped optional dependency %s@%s required by %s: %v", edge.name, edge.versionRange, parentLabel, err),
					}, nil
				}
				if parentLabel == "root" {
					return edgeResolution{}, fmt.Errorf("fetch version metadata for %s@%s: %w", edge.name, exactVer, err)
				}
				return edgeResolution{}, fmt.Errorf("fetch version metadata for %s@%s (optional dependency of %s): %w", edge.name, exactVer, parentLabel, err)
			}
			vm = fetched
			fromVersionEndpoint = true
		}
	}

	if !fromVersionEndpoint {
		meta, err := cache.get(ctx, edge.name)
		if err != nil {
			if edge.optional && ctx.Err() == nil && errors.Is(err, registry.ErrPackageNotFound) {
				return edgeResolution{
					skipped: true,
					warning: fmt.Sprintf("skipped optional dependency %s@%s required by %s: %v", edge.name, edge.versionRange, parentLabel, err),
				}, nil
			}
			if parentLabel == "root" {
				return edgeResolution{}, fmt.Errorf("fetch metadata for %q: %w", edge.name, err)
			}
			return edgeResolution{}, fmt.Errorf("fetch metadata for %q (required by %s): %w", edge.name, parentLabel, err)
		}

		matched, err := MatchVersion(edge.versionRange, meta)
		if err != nil {
			if edge.optional && ctx.Err() == nil && errors.Is(err, ErrVersionNotFound) {
				return edgeResolution{
					skipped: true,
					warning: fmt.Sprintf("skipped optional dependency %s@%s required by %s: %v", edge.name, edge.versionRange, parentLabel, err),
				}, nil
			}
			if parentLabel == "root" {
				return edgeResolution{}, fmt.Errorf("resolve %s@%s: %w", edge.name, edge.versionRange, err)
			}
			return edgeResolution{}, fmt.Errorf("resolve dependency %s@%s of %s: %w", edge.name, edge.versionRange, parentLabel, err)
		}
		vm = matched
	}

	resolvedVer := strings.TrimSpace(vm.Version)
	if resolvedVer == "" {
		if parentLabel == "root" {
			return edgeResolution{}, fmt.Errorf("resolved empty version for %s@%s", edge.name, edge.versionRange)
		}
		return edgeResolution{}, fmt.Errorf("resolved empty version for dependency %s@%s of %s", edge.name, edge.versionRange, parentLabel)
	}

	// Backfill libc from the version manifest endpoint when an optional edge was
	// resolved via packument (which omits libc on the npm registry) and the
	// package's os constraint can match Linux.
	if edge.optional && !fromVersionEndpoint && len(vm.Libc) == 0 && osAllowsLinux(vm.OS) && vCache != nil {
		fullVM, err := vCache.get(ctx, edge.name, resolvedVer)
		if err != nil {
			if !errors.Is(err, registry.ErrPackageNotFound) || ctx.Err() != nil {
				return edgeResolution{}, fmt.Errorf("fetch version metadata for %s@%s: %w", edge.name, resolvedVer, err)
			}
		} else if len(fullVM.Libc) > 0 {
			vm.Libc = normalizeStringSlice(fullVM.Libc)
		}
	}

	return edgeResolution{
		version: resolvedVer,
		meta:    vm,
	}, nil
}

// Resolve builds the complete logical dependency graph for rootDeps using
// bounded concurrent BFS resolution and singleflight metadata caching.
// It delegates to ResolveGraph with all rootDeps marked as required.
func Resolve(ctx context.Context, fetcher MetaFetcher, rootDeps map[string]string, maxConcurrency int) (*Result, error) {
	return ResolveGraph(ctx, fetcher, RootDeps{Required: rootDeps}, maxConcurrency)
}

// ResolveGraph builds the complete host-independent logical dependency graph
// for root (including both required dependencies and optionalDependencies)
// using bounded concurrent BFS resolution and singleflight metadata caching.
func ResolveGraph(ctx context.Context, fetcher MetaFetcher, root RootDeps, maxConcurrency int) (*Result, error) {
	if fetcher == nil {
		return nil, errors.New("metadata fetcher is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if maxConcurrency <= 0 {
		maxConcurrency = DefaultConcurrency
	}

	res := &Result{
		RootResolved: make(map[string]string, len(root.Required)+len(root.Optional)),
		Packages:     make(map[string]lockfile.Package),
	}
	if len(root.Required) == 0 && len(root.Optional) == 0 {
		return res, nil
	}

	rootEdges, rootReqNames, err := collectEdges(root.Required, root.Optional, "root")
	if err != nil {
		return nil, err
	}

	cache := newMetaCache(fetcher)
	var vCache *versionMetaCache
	if vf, ok := fetcher.(VersionMetaFetcher); ok {
		vCache = newVersionMetaCache(vf)
	}

	visited := make(map[string]bool)
	enrichedLibc := make(map[string][]string)

	var (
		mu   sync.Mutex
		wave []resolvedNode
	)

	// Wave 0: resolve all root required and optional dependencies concurrently.
	g, gCtx := errgroup.WithContext(ctx)
	g.SetLimit(maxConcurrency)

	for _, edge := range rootEdges {
		g.Go(func() error {
			edgeRes, err := resolveEdge(gCtx, cache, vCache, edge, "root")
			if err != nil {
				return err
			}
			if edgeRes.skipped {
				mu.Lock()
				res.Warnings = append(res.Warnings, edgeRes.warning)
				mu.Unlock()
				return nil
			}

			key := lockfile.PackageKey(edge.name, edgeRes.version)
			libc := normalizeStringSlice(edgeRes.meta.Libc)

			mu.Lock()
			res.RootResolved[edge.name] = edgeRes.version
			if len(libc) > 0 && len(enrichedLibc[key]) == 0 {
				enrichedLibc[key] = libc
			}
			if !visited[key] {
				visited[key] = true
				wave = append(wave, resolvedNode{
					name:    edge.name,
					version: edgeRes.version,
					meta:    edgeRes.meta,
				})
			}
			mu.Unlock()
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}

	// Subsequent BFS waves: resolve transitive dependencies and optionalDependencies
	// for newly visited nodes.
	for len(wave) > 0 {
		if err := ctx.Err(); err != nil {
			return nil, err
		}

		slices.SortFunc(wave, func(a, b resolvedNode) int {
			return strings.Compare(lockfile.PackageKey(a.name, a.version), lockfile.PackageKey(b.name, b.version))
		})

		nodeEdges := make([][]depEdge, len(wave))
		for idx, node := range wave {
			parentKey := lockfile.PackageKey(node.name, node.version)
			edges, _, err := collectEdges(node.meta.Dependencies, node.meta.OptionalDependencies, parentKey)
			if err != nil {
				return nil, err
			}
			nodeEdges[idx] = edges
		}

		childDepsPerNode := make([]map[string]string, len(wave))
		childOptDepsPerNode := make([]map[string]string, len(wave))
		var nextWave []resolvedNode

		wg, wgCtx := errgroup.WithContext(ctx)
		wg.SetLimit(maxConcurrency)

		for idx, node := range wave {
			edges := nodeEdges[idx]
			if len(edges) == 0 {
				continue
			}

			parentKey := lockfile.PackageKey(node.name, node.version)
			nodeIdx := idx

			for _, edge := range edges {
				wg.Go(func() error {
					edgeRes, err := resolveEdge(wgCtx, cache, vCache, edge, parentKey)
					if err != nil {
						return err
					}
					if edgeRes.skipped {
						mu.Lock()
						res.Warnings = append(res.Warnings, edgeRes.warning)
						mu.Unlock()
						return nil
					}

					childKey := lockfile.PackageKey(edge.name, edgeRes.version)
					libc := normalizeStringSlice(edgeRes.meta.Libc)

					mu.Lock()
					if edge.optional {
						if childOptDepsPerNode[nodeIdx] == nil {
							childOptDepsPerNode[nodeIdx] = make(map[string]string)
						}
						childOptDepsPerNode[nodeIdx][edge.name] = edgeRes.version
					} else {
						if childDepsPerNode[nodeIdx] == nil {
							childDepsPerNode[nodeIdx] = make(map[string]string)
						}
						childDepsPerNode[nodeIdx][edge.name] = edgeRes.version
					}
					if len(libc) > 0 && len(enrichedLibc[childKey]) == 0 {
						enrichedLibc[childKey] = libc
					}
					if !visited[childKey] {
						visited[childKey] = true
						nextWave = append(nextWave, resolvedNode{
							name:    edge.name,
							version: edgeRes.version,
							meta:    edgeRes.meta,
						})
					}
					mu.Unlock()
					return nil
				})
			}
		}

		if err := wg.Wait(); err != nil {
			return nil, err
		}

		for idx, node := range wave {
			key := lockfile.PackageKey(node.name, node.version)
			res.Packages[key] = lockfile.Package{
				Name:                 node.name,
				Version:              node.version,
				Resolved:             node.meta.Dist.Tarball,
				Integrity:            node.meta.Dist.EffectiveIntegrity(),
				OS:                   normalizeStringSlice(node.meta.OS),
				CPU:                  normalizeStringSlice(node.meta.CPU),
				Libc:                 normalizeStringSlice(node.meta.Libc),
				Bin:                  cloneStringMap(node.meta.Bin),
				Dependencies:         nilIfEmpty(childDepsPerNode[idx]),
				OptionalDependencies: nilIfEmpty(childOptDepsPerNode[idx]),
			}
		}

		wave = nextWave
	}

	// Post-processing: compute Optional flags deterministically by traversing
	// only required Dependencies edges starting from effective required root
	// dependencies, and apply any enriched libc metadata consistently.
	requiredReachable := make(map[string]bool)
	queue := make([]string, 0, len(rootReqNames))
	for _, name := range rootReqNames {
		if ver, ok := res.RootResolved[name]; ok {
			key := lockfile.PackageKey(name, ver)
			if _, exists := res.Packages[key]; exists && !requiredReachable[key] {
				requiredReachable[key] = true
				queue = append(queue, key)
			}
		}
	}
	for len(queue) > 0 {
		currKey := queue[0]
		queue = queue[1:]
		pkg := res.Packages[currKey]
		for _, depName := range sortedMapKeys(pkg.Dependencies) {
			depVer := pkg.Dependencies[depName]
			depKey := lockfile.PackageKey(depName, depVer)
			if _, exists := res.Packages[depKey]; exists && !requiredReachable[depKey] {
				requiredReachable[depKey] = true
				queue = append(queue, depKey)
			}
		}
	}

	for key, pkg := range res.Packages {
		if len(pkg.Libc) == 0 {
			if libc := enrichedLibc[key]; len(libc) > 0 {
				pkg.Libc = slices.Clone(libc)
			}
		}
		pkg.Optional = !requiredReachable[key]
		res.Packages[key] = pkg
	}

	slices.Sort(res.Warnings)

	return res, nil
}

func sortedMapKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

func cloneStringMap(m map[string]string) map[string]string {
	if len(m) == 0 {
		return nil
	}
	return maps.Clone(m)
}

func nilIfEmpty(m map[string]string) map[string]string {
	if len(m) == 0 {
		return nil
	}
	return m
}

func normalizeStringSlice(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	out := make([]string, 0, len(in))
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		out = append(out, s)
	}
	if len(out) == 0 {
		return nil
	}
	slices.Sort(out)
	out = slices.Compact(out)
	return out
}
