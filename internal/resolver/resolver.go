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

// Result holds the resolved root dependencies and the complete logical
// dependency graph keyed by lockfile.PackageKey(name, version).
type Result struct {
	RootResolved map[string]string
	Packages     map[string]lockfile.Package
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

type resolvedNode struct {
	name    string
	version string
	meta    registry.VersionMeta
}

// Resolve builds the complete logical dependency graph for rootDeps using
// bounded concurrent BFS resolution and singleflight metadata caching.
// Only transitive "dependencies" are resolved (MVP excludes optionalDependencies,
// peerDependencies, and transitive devDependencies).
func Resolve(ctx context.Context, fetcher MetaFetcher, rootDeps map[string]string, maxConcurrency int) (*Result, error) {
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
		RootResolved: make(map[string]string, len(rootDeps)),
		Packages:     make(map[string]lockfile.Package),
	}
	if len(rootDeps) == 0 {
		return res, nil
	}

	cache := newMetaCache(fetcher)
	visited := make(map[string]bool)

	var (
		mu   sync.Mutex
		wave []resolvedNode
	)

	// Wave 0: validate and resolve all root dependencies concurrently.
	rootNames := sortedMapKeys(rootDeps)
	for _, rawName := range rootNames {
		if strings.TrimSpace(rawName) == "" {
			return nil, errors.New("root dependency name must not be empty")
		}
	}

	g, gCtx := errgroup.WithContext(ctx)
	g.SetLimit(maxConcurrency)

	for _, rawName := range rootNames {
		depName := strings.TrimSpace(rawName)
		depRange := rootDeps[rawName]

		g.Go(func() error {
			if err := gCtx.Err(); err != nil {
				return err
			}
			meta, err := cache.get(gCtx, depName)
			if err != nil {
				return fmt.Errorf("fetch metadata for %q: %w", depName, err)
			}
			vm, err := MatchVersion(depRange, meta)
			if err != nil {
				return fmt.Errorf("resolve %s@%s: %w", depName, depRange, err)
			}
			resolvedVer := strings.TrimSpace(vm.Version)
			if resolvedVer == "" {
				return fmt.Errorf("resolved empty version for %s@%s", depName, depRange)
			}
			key := lockfile.PackageKey(depName, resolvedVer)

			mu.Lock()
			res.RootResolved[depName] = resolvedVer
			if !visited[key] {
				visited[key] = true
				wave = append(wave, resolvedNode{
					name:    depName,
					version: resolvedVer,
					meta:    vm,
				})
			}
			mu.Unlock()
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}

	// Subsequent BFS waves: resolve transitive dependencies for newly visited nodes.
	for len(wave) > 0 {
		if err := ctx.Err(); err != nil {
			return nil, err
		}

		slices.SortFunc(wave, func(a, b resolvedNode) int {
			return strings.Compare(lockfile.PackageKey(a.name, a.version), lockfile.PackageKey(b.name, b.version))
		})

		for _, node := range wave {
			parentKey := lockfile.PackageKey(node.name, node.version)
			for rawChildName := range node.meta.Dependencies {
				if strings.TrimSpace(rawChildName) == "" {
					return nil, fmt.Errorf("dependency name for %s must not be empty", parentKey)
				}
			}
		}

		childDepsPerNode := make([]map[string]string, len(wave))
		var nextWave []resolvedNode

		wg, wgCtx := errgroup.WithContext(ctx)
		wg.SetLimit(maxConcurrency)

		for idx, node := range wave {
			if len(node.meta.Dependencies) == 0 {
				continue
			}

			childDepsPerNode[idx] = make(map[string]string, len(node.meta.Dependencies))
			parentKey := lockfile.PackageKey(node.name, node.version)
			depNames := sortedMapKeys(node.meta.Dependencies)

			for _, rawChildName := range depNames {
				childName := strings.TrimSpace(rawChildName)
				childRange := node.meta.Dependencies[rawChildName]
				nodeIdx := idx

				wg.Go(func() error {
					if err := wgCtx.Err(); err != nil {
						return err
					}
					meta, err := cache.get(wgCtx, childName)
					if err != nil {
						return fmt.Errorf("fetch metadata for %q (required by %s): %w", childName, parentKey, err)
					}
					vm, err := MatchVersion(childRange, meta)
					if err != nil {
						return fmt.Errorf("resolve dependency %s@%s of %s: %w", childName, childRange, parentKey, err)
					}
					childVer := strings.TrimSpace(vm.Version)
					if childVer == "" {
						return fmt.Errorf("resolved empty version for dependency %s@%s of %s", childName, childRange, parentKey)
					}
					childKey := lockfile.PackageKey(childName, childVer)

					mu.Lock()
					childDepsPerNode[nodeIdx][childName] = childVer
					if !visited[childKey] {
						visited[childKey] = true
						nextWave = append(nextWave, resolvedNode{
							name:    childName,
							version: childVer,
							meta:    vm,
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
				Name:         node.name,
				Version:      node.version,
				Resolved:     node.meta.Dist.Tarball,
				Integrity:    node.meta.Dist.EffectiveIntegrity(),
				Bin:          cloneStringMap(node.meta.Bin),
				Dependencies: nilIfEmpty(childDepsPerNode[idx]),
			}
		}

		wave = nextWave
	}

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
