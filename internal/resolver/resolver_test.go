package resolver_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tako-dayo8/n1/internal/lockfile"
	"github.com/tako-dayo8/n1/internal/registry"
	"github.com/tako-dayo8/n1/internal/resolver"
)

type mockFetcher struct {
	mu      sync.Mutex
	metas   map[string]*registry.PackageMeta
	errs    map[string]error
	counts  map[string]int
	onFetch func(ctx context.Context, pkgName string) error
}

func newMockFetcher(metas map[string]*registry.PackageMeta) *mockFetcher {
	return &mockFetcher{
		metas:  metas,
		errs:   make(map[string]error),
		counts: make(map[string]int),
	}
}

func (m *mockFetcher) FetchPackageMeta(ctx context.Context, pkgName string) (*registry.PackageMeta, error) {
	m.mu.Lock()
	m.counts[pkgName]++
	onFetch := m.onFetch
	err := m.errs[pkgName]
	meta, ok := m.metas[pkgName]
	m.mu.Unlock()

	if onFetch != nil {
		if hookErr := onFetch(ctx, pkgName); hookErr != nil {
			return nil, hookErr
		}
	}

	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("%w: %s", registry.ErrPackageNotFound, pkgName)
	}
	return meta, nil
}

func (m *mockFetcher) count(pkgName string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.counts[pkgName]
}

func (m *mockFetcher) totalCalls() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	total := 0
	for _, c := range m.counts {
		total += c
	}
	return total
}

var _ resolver.MetaFetcher = (*mockFetcher)(nil)

type mockFullFetcher struct {
	*mockFetcher
	vmu            sync.Mutex
	versionMetas   map[string]*registry.VersionMeta
	versionErrs    map[string]error
	versionCounts  map[string]int
	onFetchVersion func(ctx context.Context, pkgName, version string) error
}

var (
	_ resolver.MetaFetcher        = (*mockFullFetcher)(nil)
	_ resolver.VersionMetaFetcher = (*mockFullFetcher)(nil)
)

func newMockFullFetcher(metas map[string]*registry.PackageMeta, versionMetas map[string]*registry.VersionMeta) *mockFullFetcher {
	if versionMetas == nil {
		versionMetas = make(map[string]*registry.VersionMeta)
	}
	return &mockFullFetcher{
		mockFetcher:   newMockFetcher(metas),
		versionMetas:  versionMetas,
		versionErrs:   make(map[string]error),
		versionCounts: make(map[string]int),
	}
}

func (m *mockFullFetcher) FetchVersionMeta(ctx context.Context, pkgName, version string) (*registry.VersionMeta, error) {
	key := lockfile.PackageKey(pkgName, version)
	m.vmu.Lock()
	m.versionCounts[key]++
	onFetch := m.onFetchVersion
	err := m.versionErrs[key]
	vm, ok := m.versionMetas[key]
	m.vmu.Unlock()

	if onFetch != nil {
		if hookErr := onFetch(ctx, pkgName, version); hookErr != nil {
			return nil, hookErr
		}
	}

	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("%w: %s", registry.ErrPackageNotFound, key)
	}
	return vm, nil
}

func (m *mockFullFetcher) versionCount(pkgName, version string) int {
	key := lockfile.PackageKey(pkgName, version)
	m.vmu.Lock()
	defer m.vmu.Unlock()
	return m.versionCounts[key]
}

func (m *mockFullFetcher) totalVersionCalls() int {
	m.vmu.Lock()
	defer m.vmu.Unlock()
	total := 0
	for _, c := range m.versionCounts {
		total += c
	}
	return total
}

func makeVersionMeta(name, version string, deps map[string]string, bin map[string]string) registry.VersionMeta {
	return registry.VersionMeta{
		Name:         name,
		Version:      version,
		Dependencies: deps,
		Dist: registry.Dist{
			Tarball:   fmt.Sprintf("https://registry.example.test/%s/-/%s-%s.tgz", name, name, version),
			Integrity: fmt.Sprintf("sha512-integrity-%s-%s", name, version),
		},
		Bin: bin,
	}
}

func makePlatformVersionMeta(
	name, version string,
	deps, optDeps, bin map[string]string,
	osList, cpuList, libcList []string,
) registry.VersionMeta {
	vm := makeVersionMeta(name, version, deps, bin)
	vm.OptionalDependencies = optDeps
	vm.OS = osList
	vm.CPU = cpuList
	vm.Libc = libcList
	return vm
}

func makePackageMeta(name string, distTags map[string]string, versions ...registry.VersionMeta) *registry.PackageMeta {
	vMap := make(map[string]registry.VersionMeta, len(versions))
	for _, vm := range versions {
		vMap[vm.Version] = vm
	}
	return &registry.PackageMeta{
		Name:     name,
		DistTags: distTags,
		Versions: vMap,
	}
}

func TestParsePackageSpec(t *testing.T) {
	t.Run("valid specs", func(t *testing.T) {
		tests := []struct {
			spec      string
			wantName  string
			wantRange string
		}{
			{spec: "lodash", wantName: "lodash", wantRange: ""},
			{spec: "lodash@^4.17.0", wantName: "lodash", wantRange: "^4.17.0"},
			{spec: "lodash@latest", wantName: "lodash", wantRange: "latest"},
			{spec: "  lodash@^4.17.0  ", wantName: "lodash", wantRange: "^4.17.0"},
			{spec: "@types/node", wantName: "@types/node", wantRange: ""},
			{spec: "@types/node@^22.0.0", wantName: "@types/node", wantRange: "^22.0.0"},
			{spec: "@scope/pkg@1.2.3", wantName: "@scope/pkg", wantRange: "1.2.3"},
			{spec: "@scope/pkg@next", wantName: "@scope/pkg", wantRange: "next"},
			{spec: "  @scope/pkg@>=1.0.0 <2.0.0  ", wantName: "@scope/pkg", wantRange: ">=1.0.0 <2.0.0"},
		}

		for _, tc := range tests {
			t.Run(tc.spec, func(t *testing.T) {
				gotName, gotRange, err := resolver.ParsePackageSpec(tc.spec)
				if err != nil {
					t.Fatalf("ParsePackageSpec(%q) unexpected error: %v", tc.spec, err)
				}
				if gotName != tc.wantName || gotRange != tc.wantRange {
					t.Fatalf("ParsePackageSpec(%q) = (%q, %q), want (%q, %q)", tc.spec, gotName, gotRange, tc.wantName, tc.wantRange)
				}
			})
		}
	})

	t.Run("error cases", func(t *testing.T) {
		invalidSpecs := []string{
			"",
			"   ",
			"\t\n",
			"@",
			"@scope",
			"@scope/",
			"@/pkg",
			"pkg@",
			"pkg@   ",
			"@scope/pkg@",
			"@scope/pkg@   ",
			"@scope/pkg/sub",
			"foo/bar",
			".",
			"..",
			"@./pkg",
			"@scope/..",
		}

		for _, spec := range invalidSpecs {
			t.Run(fmt.Sprintf("%q", spec), func(t *testing.T) {
				gotName, gotRange, err := resolver.ParsePackageSpec(spec)
				if err == nil {
					t.Fatalf("ParsePackageSpec(%q) = (%q, %q, nil), want error", spec, gotName, gotRange)
				}
			})
		}
	})
}

func TestMatchVersion(t *testing.T) {
	baseMeta := makePackageMeta("demo", map[string]string{
		"latest": "1.2.5",
		"next":   "2.0.0-beta.2",
		"beta":   "1.3.0-beta.1",
	},
		makeVersionMeta("demo", "0.9.0", nil, nil),
		makeVersionMeta("demo", "1.0.0", nil, nil),
		makeVersionMeta("demo", "1.2.0", nil, nil),
		makeVersionMeta("demo", "1.2.3", nil, nil),
		makeVersionMeta("demo", "1.2.5", nil, nil),
		makeVersionMeta("demo", "1.2.9-alpha.1", nil, nil),
		makeVersionMeta("demo", "1.3.0-beta.1", nil, nil),
		makeVersionMeta("demo", "1.4.0", nil, nil),
		makeVersionMeta("demo", "1.5.0-rc.1", nil, nil),
		makeVersionMeta("demo", "2.0.0-beta.2", nil, nil),
		makeVersionMeta("demo", "2.0.0", nil, nil),
		makeVersionMeta("demo", "2.1.4", nil, nil),
		makeVersionMeta("demo", "2.2.0-alpha.1", nil, nil),
		makeVersionMeta("demo", "3.0.0-alpha.1", nil, nil),
	)

	t.Run("dist tags latest empty star and custom", func(t *testing.T) {
		tests := []struct {
			versionRange string
			want         string
		}{
			{versionRange: "", want: "1.2.5"},
			{versionRange: "*", want: "1.2.5"},
			{versionRange: "latest", want: "1.2.5"},
			{versionRange: "  latest  ", want: "1.2.5"},
			{versionRange: "next", want: "2.0.0-beta.2"},
			{versionRange: "beta", want: "1.3.0-beta.1"},
		}
		for _, tc := range tests {
			t.Run(fmt.Sprintf("%q", tc.versionRange), func(t *testing.T) {
				got, err := resolver.MatchVersion(tc.versionRange, baseMeta)
				if err != nil {
					t.Fatalf("MatchVersion(%q) unexpected error: %v", tc.versionRange, err)
				}
				if got.Version != tc.want {
					t.Fatalf("MatchVersion(%q) = %q, want %q", tc.versionRange, got.Version, tc.want)
				}
			})
		}
	})

	t.Run("fallback to highest stable when no latest tag", func(t *testing.T) {
		noLatestMeta := makePackageMeta("no-latest", map[string]string{
			"next": "3.0.0-alpha.1",
		},
			makeVersionMeta("no-latest", "1.0.0", nil, nil),
			makeVersionMeta("no-latest", "2.1.4", nil, nil),
			makeVersionMeta("no-latest", "3.0.0-alpha.1", nil, nil),
		)

		for _, vr := range []string{"", "*", "latest"} {
			got, err := resolver.MatchVersion(vr, noLatestMeta)
			if err != nil {
				t.Fatalf("MatchVersion(%q) unexpected error: %v", vr, err)
			}
			if got.Version != "2.1.4" {
				t.Fatalf("MatchVersion(%q) = %q, want 2.1.4", vr, got.Version)
			}
		}
	})

	t.Run("fallback to highest stable when latest tag points to missing version", func(t *testing.T) {
		danglingLatestMeta := makePackageMeta("dangling", map[string]string{
			"latest": "9.9.9",
		},
			makeVersionMeta("dangling", "1.0.0", nil, nil),
			makeVersionMeta("dangling", "1.5.0", nil, nil),
			makeVersionMeta("dangling", "2.0.0-alpha.1", nil, nil),
		)

		got, err := resolver.MatchVersion("latest", danglingLatestMeta)
		if err != nil {
			t.Fatalf("MatchVersion(latest) unexpected error: %v", err)
		}
		if got.Version != "1.5.0" {
			t.Fatalf("MatchVersion(latest) = %q, want 1.5.0", got.Version)
		}
	})

	t.Run("fallback to highest prerelease when only prereleases exist", func(t *testing.T) {
		preOnlyMeta := makePackageMeta("pre-only", nil,
			makeVersionMeta("pre-only", "1.0.0-alpha.1", nil, nil),
			makeVersionMeta("pre-only", "1.0.0-beta.2", nil, nil),
		)

		got, err := resolver.MatchVersion("", preOnlyMeta)
		if err != nil {
			t.Fatalf("MatchVersion('') unexpected error: %v", err)
		}
		if got.Version != "1.0.0-beta.2" {
			t.Fatalf("MatchVersion('') = %q, want 1.0.0-beta.2", got.Version)
		}
	})

	t.Run("exact versions", func(t *testing.T) {
		tests := []struct {
			versionRange string
			want         string
		}{
			{versionRange: "1.2.3", want: "1.2.3"},
			{versionRange: "v1.2.3", want: "1.2.3"},
			{versionRange: "=1.2.3", want: "1.2.3"},
			{versionRange: "=v1.2.3", want: "1.2.3"},
			{versionRange: "= 1.2.3", want: "1.2.3"},
			{versionRange: "2.0.0-beta.2", want: "2.0.0-beta.2"},
		}
		for _, tc := range tests {
			t.Run(tc.versionRange, func(t *testing.T) {
				got, err := resolver.MatchVersion(tc.versionRange, baseMeta)
				if err != nil {
					t.Fatalf("MatchVersion(%q) unexpected error: %v", tc.versionRange, err)
				}
				if got.Version != tc.want {
					t.Fatalf("MatchVersion(%q) = %q, want %q", tc.versionRange, got.Version, tc.want)
				}
			})
		}
	})

	t.Run("semver ranges and prerelease handling", func(t *testing.T) {
		tests := []struct {
			versionRange string
			want         string
		}{
			{versionRange: "^1.2.0", want: "1.4.0"},
			{versionRange: "~1.2.0", want: "1.2.5"},
			{versionRange: ">=1.0.0 <2.0.0", want: "1.4.0"},
			{versionRange: ">= 1.0.0 < 2.0.0", want: "1.4.0"},
			{versionRange: "1.x", want: "1.4.0"},
			{versionRange: "1.0.0 - 2.0.0", want: "2.0.0"},
			{versionRange: "^1.0.0 || ^2.0.0", want: "2.1.4"},
			{versionRange: "^1.2.0 || ^0.9.0", want: "1.4.0"},
			{versionRange: ">=1.3.0-alpha.1 <1.4.0", want: "1.3.0-beta.1"},
			{versionRange: ">=2.0.0-beta.1 <2.0.0", want: "2.0.0-beta.2"},
			{versionRange: "^2.0.0-beta.1", want: "2.2.0-alpha.1"},
		}

		for _, tc := range tests {
			t.Run(tc.versionRange, func(t *testing.T) {
				got, err := resolver.MatchVersion(tc.versionRange, baseMeta)
				if err != nil {
					t.Fatalf("MatchVersion(%q) unexpected error: %v", tc.versionRange, err)
				}
				if got.Version != tc.want {
					t.Fatalf("MatchVersion(%q) = %q, want %q", tc.versionRange, got.Version, tc.want)
				}
			})
		}
	})

	t.Run("prerelease excluded by default when only prerelease is in range", func(t *testing.T) {
		meta := makePackageMeta("pre-check", nil,
			makeVersionMeta("pre-check", "1.0.0", nil, nil),
			makeVersionMeta("pre-check", "2.0.0-alpha.1", nil, nil),
		)

		_, err := resolver.MatchVersion("^2.0.0", meta)
		if !errors.Is(err, resolver.ErrVersionNotFound) {
			t.Fatalf("MatchVersion('^2.0.0') err = %v, want ErrVersionNotFound", err)
		}

		got, err := resolver.MatchVersion("^2.0.0-alpha.0", meta)
		if err != nil {
			t.Fatalf("MatchVersion('^2.0.0-alpha.0') unexpected error: %v", err)
		}
		if got.Version != "2.0.0-alpha.1" {
			t.Fatalf("MatchVersion('^2.0.0-alpha.0') = %q, want 2.0.0-alpha.1", got.Version)
		}
	})

	t.Run("errors: unmatched, invalid, nil meta, empty versions", func(t *testing.T) {
		if _, err := resolver.MatchVersion("^9.0.0", baseMeta); !errors.Is(err, resolver.ErrVersionNotFound) {
			t.Fatalf("unmatched range err = %v, want wrapping ErrVersionNotFound", err)
		}

		err := func() error {
			_, e := resolver.MatchVersion(">>not-a-semver", baseMeta)
			return e
		}()
		if err == nil {
			t.Fatal("invalid range returned nil error, want error")
		}
		if errors.Is(err, resolver.ErrVersionNotFound) {
			t.Fatalf("invalid range err = %v, should not wrap ErrVersionNotFound", err)
		}

		if _, err := resolver.MatchVersion("^1.0.0", nil); err == nil {
			t.Fatal("nil meta returned nil error, want error")
		}

		emptyMeta := &registry.PackageMeta{Name: "empty", Versions: map[string]registry.VersionMeta{}}
		if _, err := resolver.MatchVersion("^1.0.0", emptyMeta); !errors.Is(err, resolver.ErrVersionNotFound) {
			t.Fatalf("empty versions err = %v, want wrapping ErrVersionNotFound", err)
		}
	})

	t.Run("populates missing name and version from package metadata key", func(t *testing.T) {
		meta := &registry.PackageMeta{
			Name: "sparse",
			Versions: map[string]registry.VersionMeta{
				"1.0.0": {
					Dist: registry.Dist{Tarball: "https://example.test/sparse-1.0.0.tgz"},
				},
			},
		}
		got, err := resolver.MatchVersion("^1.0.0", meta)
		if err != nil {
			t.Fatalf("MatchVersion unexpected error: %v", err)
		}
		if got.Name != "sparse" || got.Version != "1.0.0" {
			t.Fatalf("got Name=%q Version=%q, want Name='sparse' Version='1.0.0'", got.Name, got.Version)
		}
	})
}

func TestResolveEmptyRootDeps(t *testing.T) {
	fetcher := newMockFetcher(nil)

	for _, deps := range []map[string]string{nil, {}} {
		res, err := resolver.Resolve(context.Background(), fetcher, deps, 4)
		if err != nil {
			t.Fatalf("Resolve(%v) unexpected error: %v", deps, err)
		}
		if len(res.RootResolved) != 0 {
			t.Fatalf("RootResolved = %v, want empty", res.RootResolved)
		}
		if len(res.Packages) != 0 {
			t.Fatalf("Packages = %v, want empty", res.Packages)
		}
	}

	if calls := fetcher.totalCalls(); calls != 0 {
		t.Fatalf("totalCalls = %d, want 0", calls)
	}
}

func TestResolveValidationErrors(t *testing.T) {
	if _, err := resolver.Resolve(context.Background(), nil, map[string]string{"a": "^1.0.0"}, 4); err == nil {
		t.Fatal("Resolve with nil fetcher returned nil error, want error")
	}

	fetcher := newMockFetcher(map[string]*registry.PackageMeta{
		"bad-child": makePackageMeta("bad-child", nil,
			makeVersionMeta("bad-child", "1.0.0", map[string]string{"  ": "^1.0.0"}, nil),
		),
		"nil-meta": nil,
	})

	if _, err := resolver.Resolve(context.Background(), fetcher, map[string]string{"  ": "^1.0.0"}, 4); err == nil {
		t.Fatal("Resolve with empty root dep name returned nil error, want error")
	}

	if _, err := resolver.Resolve(context.Background(), fetcher, map[string]string{"bad-child": "^1.0.0"}, 4); err == nil {
		t.Fatal("Resolve with empty transitive dep name returned nil error, want error")
	}

	if _, err := resolver.Resolve(context.Background(), fetcher, map[string]string{"nil-meta": "^1.0.0"}, 4); err == nil {
		t.Fatal("Resolve when fetcher returns nil metadata returned nil error, want error")
	}
}

func TestResolveSimpleTransitiveAndScopedGraph(t *testing.T) {
	shasumBytes := []byte("01234567890123456789") // 20 bytes
	shasumHex := hex.EncodeToString(shasumBytes)
	wantShasumSRI := "sha1-" + base64.StdEncoding.EncodeToString(shasumBytes)

	leafVM := registry.VersionMeta{
		Name:    "leaf",
		Version: "1.0.0",
		Dist: registry.Dist{
			Tarball: "https://registry.example.test/leaf/-/leaf-1.0.0.tgz",
			Shasum:  shasumHex,
		},
	}

	fetcher := newMockFetcher(map[string]*registry.PackageMeta{
		"app": makePackageMeta("app", map[string]string{"latest": "1.2.0"},
			makeVersionMeta("app", "1.0.0", nil, nil),
			makeVersionMeta("app", "1.2.0", map[string]string{
				"mid":         "^1.0.0",
				"@scope/util": "~3.1.0",
			}, map[string]string{"app": "bin/app.js"}),
		),
		"@scope/cli": makePackageMeta("@scope/cli", map[string]string{"latest": "2.1.0"},
			makeVersionMeta("@scope/cli", "2.1.0", map[string]string{
				"@scope/util": "^3.1.0",
			}, map[string]string{"cli": "dist/cli.js"}),
		),
		"mid": makePackageMeta("mid", nil,
			makeVersionMeta("mid", "1.4.0", map[string]string{"leaf": "1.0.0"}, nil),
			makeVersionMeta("mid", "1.5.0", map[string]string{"leaf": "1.0.0"}, nil),
		),
		"@scope/util": makePackageMeta("@scope/util", nil,
			makeVersionMeta("@scope/util", "3.1.2", map[string]string{"leaf": "^1.0.0"}, nil),
			makeVersionMeta("@scope/util", "3.2.0", nil, nil),
		),
		"leaf": makePackageMeta("leaf", nil, leafVM),
	})

	res, err := resolver.Resolve(context.Background(), fetcher, map[string]string{
		"app":        "^1.0.0",
		"@scope/cli": "^2.0.0",
	}, 0) // also exercises DefaultConcurrency fallback when maxConcurrency <= 0
	if err != nil {
		t.Fatalf("Resolve unexpected error: %v", err)
	}

	wantRoot := map[string]string{
		"app":        "1.2.0",
		"@scope/cli": "2.1.0",
	}
	if !reflect.DeepEqual(res.RootResolved, wantRoot) {
		t.Fatalf("RootResolved = %v, want %v", res.RootResolved, wantRoot)
	}

	wantPackages := map[string]lockfile.Package{
		lockfile.PackageKey("app", "1.2.0"): {
			Name:      "app",
			Version:   "1.2.0",
			Resolved:  "https://registry.example.test/app/-/app-1.2.0.tgz",
			Integrity: "sha512-integrity-app-1.2.0",
			Bin:       map[string]string{"app": "bin/app.js"},
			Dependencies: map[string]string{
				"mid":         "1.5.0",
				"@scope/util": "3.1.2",
			},
		},
		lockfile.PackageKey("@scope/cli", "2.1.0"): {
			Name:      "@scope/cli",
			Version:   "2.1.0",
			Resolved:  "https://registry.example.test/@scope/cli/-/@scope/cli-2.1.0.tgz",
			Integrity: "sha512-integrity-@scope/cli-2.1.0",
			Bin:       map[string]string{"cli": "dist/cli.js"},
			Dependencies: map[string]string{
				"@scope/util": "3.2.0",
			},
		},
		lockfile.PackageKey("mid", "1.5.0"): {
			Name:      "mid",
			Version:   "1.5.0",
			Resolved:  "https://registry.example.test/mid/-/mid-1.5.0.tgz",
			Integrity: "sha512-integrity-mid-1.5.0",
			Dependencies: map[string]string{
				"leaf": "1.0.0",
			},
		},
		lockfile.PackageKey("@scope/util", "3.1.2"): {
			Name:      "@scope/util",
			Version:   "3.1.2",
			Resolved:  "https://registry.example.test/@scope/util/-/@scope/util-3.1.2.tgz",
			Integrity: "sha512-integrity-@scope/util-3.1.2",
			Dependencies: map[string]string{
				"leaf": "1.0.0",
			},
		},
		lockfile.PackageKey("@scope/util", "3.2.0"): {
			Name:      "@scope/util",
			Version:   "3.2.0",
			Resolved:  "https://registry.example.test/@scope/util/-/@scope/util-3.2.0.tgz",
			Integrity: "sha512-integrity-@scope/util-3.2.0",
		},
		lockfile.PackageKey("leaf", "1.0.0"): {
			Name:      "leaf",
			Version:   "1.0.0",
			Resolved:  "https://registry.example.test/leaf/-/leaf-1.0.0.tgz",
			Integrity: wantShasumSRI,
		},
	}

	if !reflect.DeepEqual(res.Packages, wantPackages) {
		t.Fatalf("Packages mismatch:\ngot:  %#v\nwant: %#v", res.Packages, wantPackages)
	}

	// Verify Bin map was cloned rather than aliased to fetcher metadata.
	res.Packages[lockfile.PackageKey("app", "1.2.0")].Bin["app"] = "mutated"
	if fetcher.metas["app"].Versions["1.2.0"].Bin["app"] != "bin/app.js" {
		t.Fatal("mutating Result.Packages.Bin mutated source PackageMeta.Bin")
	}
}

func TestResolveMultiVersionCoexistence(t *testing.T) {
	fetcher := newMockFetcher(map[string]*registry.PackageMeta{
		"a": makePackageMeta("a", nil,
			makeVersionMeta("a", "1.0.0", map[string]string{"shared": "^1.0.0"}, nil),
		),
		"b": makePackageMeta("b", nil,
			makeVersionMeta("b", "1.0.0", map[string]string{"shared": "^2.0.0"}, nil),
		),
		"shared": makePackageMeta("shared", nil,
			makeVersionMeta("shared", "1.2.0", map[string]string{"sub": "^1.0.0"}, nil),
			makeVersionMeta("shared", "1.4.2", map[string]string{"sub": "^1.0.0"}, nil),
			makeVersionMeta("shared", "2.0.0", map[string]string{"sub": "^2.0.0"}, nil),
			makeVersionMeta("shared", "2.3.1", map[string]string{"sub": "^2.0.0"}, nil),
		),
		"sub": makePackageMeta("sub", nil,
			makeVersionMeta("sub", "1.1.0", nil, nil),
			makeVersionMeta("sub", "2.5.0", nil, nil),
		),
	})

	res, err := resolver.Resolve(context.Background(), fetcher, map[string]string{
		"a": "^1.0.0",
		"b": "^1.0.0",
	}, 4)
	if err != nil {
		t.Fatalf("Resolve unexpected error: %v", err)
	}

	if got := res.Packages[lockfile.PackageKey("a", "1.0.0")].Dependencies; !reflect.DeepEqual(got, map[string]string{"shared": "1.4.2"}) {
		t.Fatalf("a@1.0.0 deps = %v, want shared=1.4.2", got)
	}
	if got := res.Packages[lockfile.PackageKey("b", "1.0.0")].Dependencies; !reflect.DeepEqual(got, map[string]string{"shared": "2.3.1"}) {
		t.Fatalf("b@1.0.0 deps = %v, want shared=2.3.1", got)
	}
	if got := res.Packages[lockfile.PackageKey("shared", "1.4.2")].Dependencies; !reflect.DeepEqual(got, map[string]string{"sub": "1.1.0"}) {
		t.Fatalf("shared@1.4.2 deps = %v, want sub=1.1.0", got)
	}
	if got := res.Packages[lockfile.PackageKey("shared", "2.3.1")].Dependencies; !reflect.DeepEqual(got, map[string]string{"sub": "2.5.0"}) {
		t.Fatalf("shared@2.3.1 deps = %v, want sub=2.5.0", got)
	}

	for _, key := range []string{
		lockfile.PackageKey("a", "1.0.0"),
		lockfile.PackageKey("b", "1.0.0"),
		lockfile.PackageKey("shared", "1.4.2"),
		lockfile.PackageKey("shared", "2.3.1"),
		lockfile.PackageKey("sub", "1.1.0"),
		lockfile.PackageKey("sub", "2.5.0"),
	} {
		if _, ok := res.Packages[key]; !ok {
			t.Fatalf("missing expected package %q in Packages", key)
		}
	}
	if len(res.Packages) != 6 {
		t.Fatalf("len(Packages) = %d, want 6", len(res.Packages))
	}
	if got := fetcher.count("shared"); got != 1 {
		t.Fatalf("FetchPackageMeta('shared') count = %d, want 1", got)
	}
}

func TestResolveCircularDependencies(t *testing.T) {
	t.Run("mutual cycle a -> b -> a", func(t *testing.T) {
		fetcher := newMockFetcher(map[string]*registry.PackageMeta{
			"a": makePackageMeta("a", nil,
				makeVersionMeta("a", "1.0.0", map[string]string{"b": "^1.0.0"}, nil),
			),
			"b": makePackageMeta("b", nil,
				makeVersionMeta("b", "1.2.0", map[string]string{"a": "^1.0.0"}, nil),
			),
		})

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		res, err := resolver.Resolve(ctx, fetcher, map[string]string{"a": "^1.0.0"}, 4)
		if err != nil {
			t.Fatalf("Resolve unexpected error: %v", err)
		}

		if len(res.Packages) != 2 {
			t.Fatalf("len(Packages) = %d, want 2", len(res.Packages))
		}
		if got := res.Packages[lockfile.PackageKey("a", "1.0.0")].Dependencies; !reflect.DeepEqual(got, map[string]string{"b": "1.2.0"}) {
			t.Fatalf("a@1.0.0 deps = %v, want {b: 1.2.0}", got)
		}
		if got := res.Packages[lockfile.PackageKey("b", "1.2.0")].Dependencies; !reflect.DeepEqual(got, map[string]string{"a": "1.0.0"}) {
			t.Fatalf("b@1.2.0 deps = %v, want {a: 1.0.0}", got)
		}
	})

	t.Run("self loop a -> a", func(t *testing.T) {
		fetcher := newMockFetcher(map[string]*registry.PackageMeta{
			"a": makePackageMeta("a", nil,
				makeVersionMeta("a", "1.0.0", map[string]string{"a": "^1.0.0"}, nil),
			),
		})

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		res, err := resolver.Resolve(ctx, fetcher, map[string]string{"a": "^1.0.0"}, 4)
		if err != nil {
			t.Fatalf("Resolve unexpected error: %v", err)
		}

		if len(res.Packages) != 1 {
			t.Fatalf("len(Packages) = %d, want 1", len(res.Packages))
		}
		if got := res.Packages[lockfile.PackageKey("a", "1.0.0")].Dependencies; !reflect.DeepEqual(got, map[string]string{"a": "1.0.0"}) {
			t.Fatalf("a@1.0.0 deps = %v, want {a: 1.0.0}", got)
		}
	})
}

func TestResolveSingleflightDeduplication(t *testing.T) {
	const fanout = 16

	metas := make(map[string]*registry.PackageMeta, fanout+1)
	rootDeps := make(map[string]string, fanout)

	metas["common"] = makePackageMeta("common", map[string]string{"latest": "1.2.3"},
		makeVersionMeta("common", "1.2.3", nil, nil),
	)

	for i := 0; i < fanout; i++ {
		name := fmt.Sprintf("pkg-%02d", i)
		rootDeps[name] = "^1.0.0"
		metas[name] = makePackageMeta(name, nil,
			makeVersionMeta(name, "1.0.0", map[string]string{"common": "^1.0.0"}, nil),
		)
	}

	fetcher := newMockFetcher(metas)
	var commonCalls atomic.Int32
	fetcher.onFetch = func(ctx context.Context, pkgName string) error {
		if pkgName == "common" {
			commonCalls.Add(1)
			// Hold the first request open briefly so all concurrent peers hit singleflight.
			select {
			case <-time.After(40 * time.Millisecond):
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return nil
	}

	res, err := resolver.Resolve(context.Background(), fetcher, rootDeps, fanout)
	if err != nil {
		t.Fatalf("Resolve unexpected error: %v", err)
	}

	if got := commonCalls.Load(); got != 1 {
		t.Fatalf("concurrent FetchPackageMeta('common') calls = %d, want 1", got)
	}
	if got := fetcher.count("common"); got != 1 {
		t.Fatalf("fetcher.count('common') = %d, want 1", got)
	}
	if len(res.Packages) != fanout+1 {
		t.Fatalf("len(Packages) = %d, want %d", len(res.Packages), fanout+1)
	}
	for i := 0; i < fanout; i++ {
		name := fmt.Sprintf("pkg-%02d", i)
		deps := res.Packages[lockfile.PackageKey(name, "1.0.0")].Dependencies
		if !reflect.DeepEqual(deps, map[string]string{"common": "1.2.3"}) {
			t.Fatalf("%s deps = %v, want {common: 1.2.3}", name, deps)
		}
	}
}

func TestResolveErrorPropagationAndCancellation(t *testing.T) {
	t.Run("root fetcher error", func(t *testing.T) {
		sentinel := errors.New("registry boom")
		fetcher := newMockFetcher(nil)
		fetcher.errs["broken"] = sentinel

		_, err := resolver.Resolve(context.Background(), fetcher, map[string]string{"broken": "^1.0.0"}, 4)
		if !errors.Is(err, sentinel) {
			t.Fatalf("Resolve err = %v, want wrapping %v", err, sentinel)
		}
	})

	t.Run("transitive fetcher error", func(t *testing.T) {
		sentinel := errors.New("transitive network failure")
		fetcher := newMockFetcher(map[string]*registry.PackageMeta{
			"rootpkg": makePackageMeta("rootpkg", nil,
				makeVersionMeta("rootpkg", "1.0.0", map[string]string{"child": "^1.0.0"}, nil),
			),
		})
		fetcher.errs["child"] = sentinel

		_, err := resolver.Resolve(context.Background(), fetcher, map[string]string{"rootpkg": "^1.0.0"}, 4)
		if !errors.Is(err, sentinel) {
			t.Fatalf("Resolve err = %v, want wrapping %v", err, sentinel)
		}
	})

	t.Run("transitive version not found error", func(t *testing.T) {
		fetcher := newMockFetcher(map[string]*registry.PackageMeta{
			"rootpkg": makePackageMeta("rootpkg", nil,
				makeVersionMeta("rootpkg", "1.0.0", map[string]string{"child": "^5.0.0"}, nil),
			),
			"child": makePackageMeta("child", nil,
				makeVersionMeta("child", "1.0.0", nil, nil),
			),
		})

		_, err := resolver.Resolve(context.Background(), fetcher, map[string]string{"rootpkg": "^1.0.0"}, 4)
		if !errors.Is(err, resolver.ErrVersionNotFound) {
			t.Fatalf("Resolve err = %v, want wrapping ErrVersionNotFound", err)
		}
	})

	t.Run("pre-canceled context", func(t *testing.T) {
		fetcher := newMockFetcher(map[string]*registry.PackageMeta{
			"a": makePackageMeta("a", nil, makeVersionMeta("a", "1.0.0", nil, nil)),
		})
		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		_, err := resolver.Resolve(ctx, fetcher, map[string]string{"a": "^1.0.0"}, 4)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Resolve with canceled ctx err = %v, want wrapping context.Canceled", err)
		}
	})

	t.Run("in-flight context cancellation", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		started := make(chan struct{})
		var once sync.Once

		fetcher := newMockFetcher(map[string]*registry.PackageMeta{
			"slow-a": makePackageMeta("slow-a", nil, makeVersionMeta("slow-a", "1.0.0", nil, nil)),
			"slow-b": makePackageMeta("slow-b", nil, makeVersionMeta("slow-b", "1.0.0", nil, nil)),
		})
		fetcher.onFetch = func(fetchCtx context.Context, pkgName string) error {
			once.Do(func() { close(started) })
			<-fetchCtx.Done()
			return fetchCtx.Err()
		}

		errCh := make(chan error, 1)
		go func() {
			_, err := resolver.Resolve(ctx, fetcher, map[string]string{
				"slow-a": "^1.0.0",
				"slow-b": "^1.0.0",
			}, 4)
			errCh <- err
		}()

		select {
		case <-started:
			cancel()
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for fetch to start")
		}

		select {
		case err := <-errCh:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("Resolve err = %v, want wrapping context.Canceled", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for Resolve to return after cancellation")
		}
	})
}

func TestResolveDeterminism(t *testing.T) {
	metas := map[string]*registry.PackageMeta{
		"alpha": makePackageMeta("alpha", nil,
			makeVersionMeta("alpha", "1.0.0", map[string]string{"shared": "^1.0.0", "@org/core": "^2.0.0"}, map[string]string{"alpha": "bin/alpha.js"}),
		),
		"beta": makePackageMeta("beta", nil,
			makeVersionMeta("beta", "2.1.0", map[string]string{"shared": "^2.0.0", "gamma": "~1.3.0"}, nil),
		),
		"gamma": makePackageMeta("gamma", nil,
			makeVersionMeta("gamma", "1.3.4", map[string]string{"@org/core": "^2.0.0", "delta": "*"}, nil),
		),
		"delta": makePackageMeta("delta", map[string]string{"latest": "0.8.2"},
			makeVersionMeta("delta", "0.8.2", map[string]string{"gamma": "^1.3.0"}, nil), // cycle back to gamma
		),
		"shared": makePackageMeta("shared", nil,
			makeVersionMeta("shared", "1.5.0", map[string]string{"@org/core": "^2.0.0"}, nil),
			makeVersionMeta("shared", "2.4.0", map[string]string{"@org/core": "^2.0.0"}, nil),
		),
		"@org/core": makePackageMeta("@org/core", nil,
			makeVersionMeta("@org/core", "2.2.1", nil, nil),
		),
	}

	rootDeps := map[string]string{
		"alpha":     "^1.0.0",
		"beta":      "^2.0.0",
		"@org/core": "^2.0.0",
	}

	var baseline *resolver.Result
	concurrencies := []int{1, 2, 4, 8, 16}

	for i := 0; i < 20; i++ {
		fetcher := newMockFetcher(metas)
		runIdx := i
		fetcher.onFetch = func(ctx context.Context, pkgName string) error {
			// Introduce varying small delays so goroutine completion order differs across runs.
			delay := time.Duration((len(pkgName)+runIdx)%5) * time.Millisecond
			select {
			case <-time.After(delay):
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		}

		res, err := resolver.Resolve(context.Background(), fetcher, rootDeps, concurrencies[i%len(concurrencies)])
		if err != nil {
			t.Fatalf("run %d unexpected error: %v", i, err)
		}

		if baseline == nil {
			baseline = res
			continue
		}
		if !reflect.DeepEqual(res.RootResolved, baseline.RootResolved) {
			t.Fatalf("run %d RootResolved = %#v, want %#v", i, res.RootResolved, baseline.RootResolved)
		}
		if !reflect.DeepEqual(res.Packages, baseline.Packages) {
			t.Fatalf("run %d Packages = %#v, want %#v", i, res.Packages, baseline.Packages)
		}
	}
}

func TestResolveEsbuildMultiPlatformAndExactFastPath(t *testing.T) {
	t.Run("resolves all platforms host-independently via FetchVersionMeta without packument", func(t *testing.T) {
		esbuildOptDeps := map[string]string{
			"@esbuild/linux-x64":      "0.28.2",
			"@esbuild/linux-arm64":    "0.28.2",
			"@esbuild/darwin-arm64":   "0.28.2",
			"@esbuild/win32-x64":      "0.28.2",
			"@esbuild/linux-x64-musl": "0.28.2",
			"@esbuild/freebsd-x64":    "0.28.2-beta.1",
		}

		linuxX64 := makePlatformVersionMeta("@esbuild/linux-x64", "0.28.2", nil, nil, nil, []string{"linux"}, []string{"x64"}, []string{"glibc"})
		linuxArm64 := makePlatformVersionMeta("@esbuild/linux-arm64", "0.28.2", nil, nil, nil, []string{"linux"}, []string{"arm64"}, nil)
		darwinArm64 := makePlatformVersionMeta("@esbuild/darwin-arm64", "0.28.2", nil, nil, nil, []string{"darwin"}, []string{"arm64"}, nil)
		win32X64 := makePlatformVersionMeta("@esbuild/win32-x64", "0.28.2", nil, nil, nil, []string{"win32"}, []string{"x64"}, nil)
		// Unsorted, whitespace-padded, duplicated slices verify normalization.
		linuxMusl := makePlatformVersionMeta(
			"@esbuild/linux-x64-musl", "0.28.2", nil, nil, nil,
			[]string{" linux ", "linux", ""},
			[]string{"x64", "x64"},
			[]string{"musl", " musl ", ""},
		)
		freebsdX64 := makePlatformVersionMeta("@esbuild/freebsd-x64", "0.28.2-beta.1", nil, nil, nil, []string{"freebsd"}, []string{"x64"}, nil)

		fetcher := newMockFullFetcher(
			map[string]*registry.PackageMeta{
				"esbuild": makePackageMeta("esbuild", map[string]string{"latest": "0.28.2"},
					makePlatformVersionMeta("esbuild", "0.28.2", nil, esbuildOptDeps, map[string]string{"esbuild": "bin/esbuild"}, nil, nil, nil),
				),
			},
			map[string]*registry.VersionMeta{
				lockfile.PackageKey("@esbuild/linux-x64", "0.28.2"):          &linuxX64,
				lockfile.PackageKey("@esbuild/linux-arm64", "0.28.2"):        &linuxArm64,
				lockfile.PackageKey("@esbuild/darwin-arm64", "0.28.2"):       &darwinArm64,
				lockfile.PackageKey("@esbuild/win32-x64", "0.28.2"):          &win32X64,
				lockfile.PackageKey("@esbuild/linux-x64-musl", "0.28.2"):     &linuxMusl,
				lockfile.PackageKey("@esbuild/freebsd-x64", "0.28.2-beta.1"): &freebsdX64,
			},
		)

		res, err := resolver.Resolve(context.Background(), fetcher, map[string]string{"esbuild": "^0.28.0"}, 8)
		if err != nil {
			t.Fatalf("Resolve unexpected error: %v", err)
		}
		if len(res.Warnings) != 0 {
			t.Fatalf("Warnings = %v, want empty", res.Warnings)
		}
		if got := res.RootResolved["esbuild"]; got != "0.28.2" {
			t.Fatalf("RootResolved[esbuild] = %q, want 0.28.2", got)
		}

		// Verify exact-version fast path: FetchVersionMeta called once per optional pkg,
		// and FetchPackageMeta (packument) NOT called for any of them.
		if got := fetcher.count("esbuild"); got != 1 {
			t.Errorf("FetchPackageMeta(esbuild) = %d, want 1", got)
		}
		if got := fetcher.versionCount("esbuild", "0.28.2"); got != 0 {
			t.Errorf("FetchVersionMeta(esbuild@0.28.2) = %d, want 0", got)
		}
		for pkgName, ver := range esbuildOptDeps {
			if got := fetcher.count(pkgName); got != 0 {
				t.Errorf("FetchPackageMeta(%s) = %d, want 0 (exact-version fast path must skip packument)", pkgName, got)
			}
			if got := fetcher.versionCount(pkgName, ver); got != 1 {
				t.Errorf("FetchVersionMeta(%s@%s) = %d, want 1", pkgName, ver, got)
			}
		}

		// Verify esbuild parent entry.
		esbuildPkg, ok := res.Packages[lockfile.PackageKey("esbuild", "0.28.2")]
		if !ok {
			t.Fatalf("missing esbuild@0.28.2 in Packages")
		}
		if esbuildPkg.Optional {
			t.Errorf("esbuild@0.28.2 Optional = true, want false")
		}
		if esbuildPkg.Dependencies != nil {
			t.Errorf("esbuild@0.28.2 Dependencies = %v, want nil", esbuildPkg.Dependencies)
		}
		if !reflect.DeepEqual(esbuildPkg.OptionalDependencies, esbuildOptDeps) {
			t.Errorf("esbuild@0.28.2 OptionalDependencies = %v, want %v", esbuildPkg.OptionalDependencies, esbuildOptDeps)
		}

		// Verify all platform packages were resolved with Optional=true and normalized OS/CPU/Libc.
		wantPlatforms := map[string]struct {
			os   []string
			cpu  []string
			libc []string
		}{
			lockfile.PackageKey("@esbuild/linux-x64", "0.28.2"):          {os: []string{"linux"}, cpu: []string{"x64"}, libc: []string{"glibc"}},
			lockfile.PackageKey("@esbuild/linux-arm64", "0.28.2"):        {os: []string{"linux"}, cpu: []string{"arm64"}},
			lockfile.PackageKey("@esbuild/darwin-arm64", "0.28.2"):       {os: []string{"darwin"}, cpu: []string{"arm64"}},
			lockfile.PackageKey("@esbuild/win32-x64", "0.28.2"):          {os: []string{"win32"}, cpu: []string{"x64"}},
			lockfile.PackageKey("@esbuild/linux-x64-musl", "0.28.2"):     {os: []string{"linux"}, cpu: []string{"x64"}, libc: []string{"musl"}},
			lockfile.PackageKey("@esbuild/freebsd-x64", "0.28.2-beta.1"): {os: []string{"freebsd"}, cpu: []string{"x64"}},
		}
		if len(res.Packages) != 1+len(wantPlatforms) {
			t.Fatalf("len(Packages) = %d, want %d", len(res.Packages), 1+len(wantPlatforms))
		}
		for key, want := range wantPlatforms {
			pkg, exists := res.Packages[key]
			if !exists {
				t.Fatalf("missing platform package %q in Packages", key)
			}
			if !pkg.Optional {
				t.Errorf("%s Optional = false, want true", key)
			}
			if !reflect.DeepEqual(pkg.OS, want.os) {
				t.Errorf("%s OS = %v, want %v", key, pkg.OS, want.os)
			}
			if !reflect.DeepEqual(pkg.CPU, want.cpu) {
				t.Errorf("%s CPU = %v, want %v", key, pkg.CPU, want.cpu)
			}
			if !reflect.DeepEqual(pkg.Libc, want.libc) {
				t.Errorf("%s Libc = %v, want %v", key, pkg.Libc, want.libc)
			}
		}
	})

	t.Run("singleflight deduplicates concurrent FetchVersionMeta calls", func(t *testing.T) {
		const fanout = 8
		metas := make(map[string]*registry.PackageMeta, fanout)
		rootDeps := make(map[string]string, fanout)
		for i := 0; i < fanout; i++ {
			name := fmt.Sprintf("wrapper-%02d", i)
			rootDeps[name] = "^1.0.0"
			metas[name] = makePackageMeta(name, nil,
				makePlatformVersionMeta(name, "1.0.0", nil, map[string]string{"@shared/native": "1.2.3"}, nil, nil, nil, nil),
			)
		}
		nativeVM := makePlatformVersionMeta("@shared/native", "1.2.3", nil, nil, nil, []string{"linux"}, []string{"x64"}, []string{"glibc"})
		fetcher := newMockFullFetcher(metas, map[string]*registry.VersionMeta{
			lockfile.PackageKey("@shared/native", "1.2.3"): &nativeVM,
		})
		var nativeCalls atomic.Int32
		fetcher.onFetchVersion = func(ctx context.Context, pkgName, version string) error {
			if pkgName == "@shared/native" {
				nativeCalls.Add(1)
				select {
				case <-time.After(30 * time.Millisecond):
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			return nil
		}

		res, err := resolver.Resolve(context.Background(), fetcher, rootDeps, fanout)
		if err != nil {
			t.Fatalf("Resolve unexpected error: %v", err)
		}
		if got := nativeCalls.Load(); got != 1 {
			t.Fatalf("concurrent FetchVersionMeta(@shared/native@1.2.3) calls = %d, want 1", got)
		}
		if got := fetcher.count("@shared/native"); got != 0 {
			t.Fatalf("FetchPackageMeta(@shared/native) = %d, want 0", got)
		}
		if pkg, ok := res.Packages[lockfile.PackageKey("@shared/native", "1.2.3")]; !ok || !pkg.Optional {
			t.Fatalf("unexpected @shared/native@1.2.3 package: %+v (ok=%v)", pkg, ok)
		}
	})
}

func TestResolveRangeOptionalLibcEnrichment(t *testing.T) {
	t.Run("enriches libc via FetchVersionMeta only for linux-allowing optional range edges", func(t *testing.T) {
		muslVerMeta := makePlatformVersionMeta("@rollup/rollup-linux-x64-musl", "4.24.0", nil, nil, nil, []string{"linux"}, []string{"x64"}, []string{"musl"})
		anyOSVerMeta := makePlatformVersionMeta("@rollup/rollup-any-os", "4.24.0", nil, nil, nil, nil, nil, []string{"glibc"})
		notDarwinVerMeta := makePlatformVersionMeta("@rollup/rollup-not-darwin", "4.24.0", nil, nil, nil, []string{"!darwin"}, nil, []string{"musl"})
		vPrefixedVerMeta := makePlatformVersionMeta("@rollup/rollup-v-prefixed", "4.24.0", nil, nil, nil, []string{"linux"}, []string{"x64"}, []string{"glibc"})

		fetcher := newMockFullFetcher(
			map[string]*registry.PackageMeta{
				"rollup": makePackageMeta("rollup", nil,
					makePlatformVersionMeta("rollup", "4.24.0",
						map[string]string{
							"req-linux-dep": "^1.0.0",
						},
						map[string]string{
							"@rollup/rollup-linux-x64-musl": "^4.0.0",
							"@rollup/rollup-any-os":         "^4.0.0",
							"@rollup/rollup-not-darwin":     "^4.0.0",
							"@rollup/rollup-darwin-arm64":   "^4.0.0",
							"@rollup/rollup-win32-x64":      "^4.0.0",
							"@rollup/rollup-not-linux":      "^4.0.0",
							"@rollup/rollup-already-libc":   "^4.0.0",
							"@rollup/rollup-v-prefixed":     "v4.24.0",
						},
						nil, nil, nil, nil,
					),
				),
				"req-linux-dep": makePackageMeta("req-linux-dep", nil,
					makePlatformVersionMeta("req-linux-dep", "1.0.0", nil, nil, nil, []string{"linux"}, []string{"x64"}, nil),
				),
				"@rollup/rollup-linux-x64-musl": makePackageMeta("@rollup/rollup-linux-x64-musl", nil,
					makePlatformVersionMeta("@rollup/rollup-linux-x64-musl", "4.20.0", nil, nil, nil, []string{"linux"}, []string{"x64"}, nil),
					makePlatformVersionMeta("@rollup/rollup-linux-x64-musl", "4.24.0", nil, nil, nil, []string{"linux"}, []string{"x64"}, nil),
				),
				"@rollup/rollup-any-os": makePackageMeta("@rollup/rollup-any-os", nil,
					makePlatformVersionMeta("@rollup/rollup-any-os", "4.24.0", nil, nil, nil, nil, nil, nil),
				),
				"@rollup/rollup-not-darwin": makePackageMeta("@rollup/rollup-not-darwin", nil,
					makePlatformVersionMeta("@rollup/rollup-not-darwin", "4.24.0", nil, nil, nil, []string{"!darwin"}, nil, nil),
				),
				"@rollup/rollup-darwin-arm64": makePackageMeta("@rollup/rollup-darwin-arm64", nil,
					makePlatformVersionMeta("@rollup/rollup-darwin-arm64", "4.24.0", nil, nil, nil, []string{"darwin"}, []string{"arm64"}, nil),
				),
				"@rollup/rollup-win32-x64": makePackageMeta("@rollup/rollup-win32-x64", nil,
					makePlatformVersionMeta("@rollup/rollup-win32-x64", "4.24.0", nil, nil, nil, []string{"win32"}, []string{"x64"}, nil),
				),
				"@rollup/rollup-not-linux": makePackageMeta("@rollup/rollup-not-linux", nil,
					makePlatformVersionMeta("@rollup/rollup-not-linux", "4.24.0", nil, nil, nil, []string{"!linux"}, nil, nil),
				),
				"@rollup/rollup-already-libc": makePackageMeta("@rollup/rollup-already-libc", nil,
					makePlatformVersionMeta("@rollup/rollup-already-libc", "4.24.0", nil, nil, nil, []string{"linux"}, []string{"x64"}, []string{"glibc"}),
				),
				"@rollup/rollup-v-prefixed": makePackageMeta("@rollup/rollup-v-prefixed", nil,
					makePlatformVersionMeta("@rollup/rollup-v-prefixed", "4.24.0", nil, nil, nil, []string{"linux"}, []string{"x64"}, nil),
				),
			},
			map[string]*registry.VersionMeta{
				lockfile.PackageKey("@rollup/rollup-linux-x64-musl", "4.24.0"): &muslVerMeta,
				lockfile.PackageKey("@rollup/rollup-any-os", "4.24.0"):         &anyOSVerMeta,
				lockfile.PackageKey("@rollup/rollup-not-darwin", "4.24.0"):     &notDarwinVerMeta,
				lockfile.PackageKey("@rollup/rollup-v-prefixed", "4.24.0"):     &vPrefixedVerMeta,
			},
		)

		res, err := resolver.Resolve(context.Background(), fetcher, map[string]string{"rollup": "^4.0.0"}, 4)
		if err != nil {
			t.Fatalf("Resolve unexpected error: %v", err)
		}
		if len(res.Warnings) != 0 {
			t.Fatalf("Warnings = %v, want empty", res.Warnings)
		}

		// Should have used packument + 1 FetchVersionMeta enrichment call for each Linux-compatible range optional.
		enrichedExpectations := map[string][]string{
			"@rollup/rollup-linux-x64-musl": {"musl"},
			"@rollup/rollup-any-os":         {"glibc"},
			"@rollup/rollup-not-darwin":     {"musl"},
			"@rollup/rollup-v-prefixed":     {"glibc"},
		}
		for name, wantLibc := range enrichedExpectations {
			if got := fetcher.count(name); got != 1 {
				t.Errorf("FetchPackageMeta(%s) = %d, want 1", name, got)
			}
			if got := fetcher.versionCount(name, "4.24.0"); got != 1 {
				t.Errorf("FetchVersionMeta(%s@4.24.0) = %d, want 1", name, got)
			}
			pkg := res.Packages[lockfile.PackageKey(name, "4.24.0")]
			if !reflect.DeepEqual(pkg.Libc, wantLibc) {
				t.Errorf("%s Libc = %v, want %v", name, pkg.Libc, wantLibc)
			}
			if !pkg.Optional {
				t.Errorf("%s Optional = false, want true", name)
			}
		}

		// Non-Linux OS, already-populated libc, and required deps must NOT call FetchVersionMeta.
		noEnrich := []struct {
			name string
			ver  string
		}{
			{"@rollup/rollup-darwin-arm64", "4.24.0"},
			{"@rollup/rollup-win32-x64", "4.24.0"},
			{"@rollup/rollup-not-linux", "4.24.0"},
			{"@rollup/rollup-already-libc", "4.24.0"},
			{"req-linux-dep", "1.0.0"},
		}
		for _, tc := range noEnrich {
			if got := fetcher.count(tc.name); got != 1 {
				t.Errorf("FetchPackageMeta(%s) = %d, want 1", tc.name, got)
			}
			if got := fetcher.versionCount(tc.name, tc.ver); got != 0 {
				t.Errorf("FetchVersionMeta(%s@%s) = %d, want 0", tc.name, tc.ver, got)
			}
		}
	})

	t.Run("gracefully tolerates 404 from version endpoint during libc enrichment", func(t *testing.T) {
		fetcher := newMockFullFetcher(
			map[string]*registry.PackageMeta{
				"parent": makePackageMeta("parent", nil,
					makePlatformVersionMeta("parent", "1.0.0", nil, map[string]string{"opt-linux": "^1.0.0"}, nil, nil, nil, nil),
				),
				"opt-linux": makePackageMeta("opt-linux", nil,
					makePlatformVersionMeta("opt-linux", "1.2.0", nil, nil, nil, []string{"linux"}, []string{"x64"}, nil),
				),
			},
			nil, // versionMetas empty => FetchVersionMeta returns registry.ErrPackageNotFound
		)

		res, err := resolver.Resolve(context.Background(), fetcher, map[string]string{"parent": "^1.0.0"}, 4)
		if err != nil {
			t.Fatalf("Resolve unexpected error on 404 libc enrichment: %v", err)
		}
		if len(res.Warnings) != 0 {
			t.Fatalf("Warnings = %v, want empty", res.Warnings)
		}
		if got := fetcher.versionCount("opt-linux", "1.2.0"); got != 1 {
			t.Errorf("FetchVersionMeta(opt-linux@1.2.0) = %d, want 1", got)
		}
		pkg, ok := res.Packages[lockfile.PackageKey("opt-linux", "1.2.0")]
		if !ok {
			t.Fatalf("missing opt-linux@1.2.0 in Packages")
		}
		if pkg.Libc != nil {
			t.Errorf("opt-linux@1.2.0 Libc = %v, want nil", pkg.Libc)
		}
		if !pkg.Optional {
			t.Errorf("opt-linux@1.2.0 Optional = false, want true")
		}
	})

	t.Run("non-404 error from version endpoint during libc enrichment is fatal", func(t *testing.T) {
		sentinel := errors.New("HTTP 500 internal server error")
		fetcher := newMockFullFetcher(
			map[string]*registry.PackageMeta{
				"parent": makePackageMeta("parent", nil,
					makePlatformVersionMeta("parent", "1.0.0", nil, map[string]string{"opt-linux": "^1.0.0"}, nil, nil, nil, nil),
				),
				"opt-linux": makePackageMeta("opt-linux", nil,
					makePlatformVersionMeta("opt-linux", "1.2.0", nil, nil, nil, []string{"linux"}, []string{"x64"}, nil),
				),
			},
			nil,
		)
		fetcher.versionErrs[lockfile.PackageKey("opt-linux", "1.2.0")] = sentinel

		_, err := resolver.Resolve(context.Background(), fetcher, map[string]string{"parent": "^1.0.0"}, 4)
		if !errors.Is(err, sentinel) {
			t.Fatalf("Resolve err = %v, want wrapping %v", err, sentinel)
		}
	})
}

func TestResolveFallbackWithoutVersionMetaFetcher(t *testing.T) {
	// mockFetcher intentionally implements only MetaFetcher, not VersionMetaFetcher.
	fetcher := newMockFetcher(map[string]*registry.PackageMeta{
		"esbuild": makePackageMeta("esbuild", nil,
			makePlatformVersionMeta("esbuild", "0.28.2", nil, map[string]string{
				"@esbuild/linux-x64":    "0.28.2",
				"@esbuild/darwin-arm64": "^0.28.0",
			}, nil, nil, nil, nil),
		),
		"@esbuild/linux-x64": makePackageMeta("@esbuild/linux-x64", nil,
			makePlatformVersionMeta("@esbuild/linux-x64", "0.28.2", nil, nil, nil, []string{"linux"}, []string{"x64"}, nil),
		),
		"@esbuild/darwin-arm64": makePackageMeta("@esbuild/darwin-arm64", nil,
			makePlatformVersionMeta("@esbuild/darwin-arm64", "0.28.2", nil, nil, nil, []string{"darwin"}, []string{"arm64"}, nil),
		),
	})

	if _, ok := resolver.MetaFetcher(fetcher).(resolver.VersionMetaFetcher); ok {
		t.Fatal("mockFetcher must not implement VersionMetaFetcher for fallback test")
	}

	res, err := resolver.Resolve(context.Background(), fetcher, map[string]string{"esbuild": "^0.28.0"}, 4)
	if err != nil {
		t.Fatalf("Resolve unexpected error: %v", err)
	}
	if len(res.Warnings) != 0 {
		t.Fatalf("Warnings = %v, want empty", res.Warnings)
	}
	if got := fetcher.count("@esbuild/linux-x64"); got != 1 {
		t.Errorf("FetchPackageMeta(@esbuild/linux-x64) = %d, want 1 (fallback to packument)", got)
	}
	if got := fetcher.count("@esbuild/darwin-arm64"); got != 1 {
		t.Errorf("FetchPackageMeta(@esbuild/darwin-arm64) = %d, want 1", got)
	}

	linuxPkg, ok := res.Packages[lockfile.PackageKey("@esbuild/linux-x64", "0.28.2")]
	if !ok || !linuxPkg.Optional || !reflect.DeepEqual(linuxPkg.OS, []string{"linux"}) || !reflect.DeepEqual(linuxPkg.CPU, []string{"x64"}) {
		t.Fatalf("unexpected @esbuild/linux-x64 package: %+v (ok=%v)", linuxPkg, ok)
	}
	darwinPkg, ok := res.Packages[lockfile.PackageKey("@esbuild/darwin-arm64", "0.28.2")]
	if !ok || !darwinPkg.Optional || !reflect.DeepEqual(darwinPkg.OS, []string{"darwin"}) || !reflect.DeepEqual(darwinPkg.CPU, []string{"arm64"}) {
		t.Fatalf("unexpected @esbuild/darwin-arm64 package: %+v (ok=%v)", darwinPkg, ok)
	}
}

func TestResolveOptionalFailurePolicy(t *testing.T) {
	t.Run("skips 404 and ErrVersionNotFound with deterministic warnings", func(t *testing.T) {
		okOptVM := makePlatformVersionMeta("ok-opt", "1.0.0", nil, nil, nil, []string{"linux"}, nil, nil)
		fetcher := newMockFullFetcher(
			map[string]*registry.PackageMeta{
				"parent": makePackageMeta("parent", nil,
					makePlatformVersionMeta("parent", "1.0.0", nil, map[string]string{
						"missing-exact":   "1.0.0",
						"unmatched-exact": "2.0.0",
						"missing-range":   "^1.0.0",
						"unmatched-range": "^9.0.0",
						"ok-opt":          "1.0.0",
					}, nil, nil, nil, nil),
				),
				"unmatched-range": makePackageMeta("unmatched-range", nil,
					makeVersionMeta("unmatched-range", "1.0.0", nil, nil),
				),
			},
			map[string]*registry.VersionMeta{
				lockfile.PackageKey("ok-opt", "1.0.0"): &okOptVM,
			},
		)
		fetcher.versionErrs[lockfile.PackageKey("unmatched-exact", "2.0.0")] = fmt.Errorf("%w: unmatched-exact@2.0.0", resolver.ErrVersionNotFound)

		res, err := resolver.Resolve(context.Background(), fetcher, map[string]string{"parent": "^1.0.0"}, 4)
		if err != nil {
			t.Fatalf("Resolve unexpected error: %v", err)
		}

		// Only parent and ok-opt should be in Packages.
		if len(res.Packages) != 2 {
			t.Fatalf("len(Packages) = %d, want 2: %v", len(res.Packages), res.Packages)
		}
		parentPkg := res.Packages[lockfile.PackageKey("parent", "1.0.0")]
		if !reflect.DeepEqual(parentPkg.OptionalDependencies, map[string]string{"ok-opt": "1.0.0"}) {
			t.Errorf("parent.OptionalDependencies = %v, want {ok-opt: 1.0.0}", parentPkg.OptionalDependencies)
		}

		// Warnings must be deterministically sorted and match expected prefixes.
		wantPrefixes := []string{
			"skipped optional dependency missing-exact@1.0.0 required by parent@1.0.0:",
			"skipped optional dependency missing-range@^1.0.0 required by parent@1.0.0:",
			"skipped optional dependency unmatched-exact@2.0.0 required by parent@1.0.0:",
			"skipped optional dependency unmatched-range@^9.0.0 required by parent@1.0.0:",
		}
		if len(res.Warnings) != len(wantPrefixes) {
			t.Fatalf("len(Warnings) = %d, want %d:\n%v", len(res.Warnings), len(wantPrefixes), res.Warnings)
		}
		for i, prefix := range wantPrefixes {
			if !strings.HasPrefix(res.Warnings[i], prefix) {
				t.Errorf("Warnings[%d] = %q, want prefix %q", i, res.Warnings[i], prefix)
			}
		}
	})

	t.Run("500 or network error on exact optional is fatal", func(t *testing.T) {
		sentinel := errors.New("HTTP 503 service unavailable")
		fetcher := newMockFullFetcher(
			map[string]*registry.PackageMeta{
				"parent": makePackageMeta("parent", nil,
					makePlatformVersionMeta("parent", "1.0.0", nil, map[string]string{"broken-opt": "1.0.0"}, nil, nil, nil, nil),
				),
			},
			nil,
		)
		fetcher.versionErrs[lockfile.PackageKey("broken-opt", "1.0.0")] = sentinel

		_, err := resolver.Resolve(context.Background(), fetcher, map[string]string{"parent": "^1.0.0"}, 4)
		if !errors.Is(err, sentinel) {
			t.Fatalf("Resolve err = %v, want wrapping %v", err, sentinel)
		}
	})

	t.Run("500 or network error on range optional is fatal", func(t *testing.T) {
		sentinel := errors.New("network reset by peer")
		fetcher := newMockFullFetcher(
			map[string]*registry.PackageMeta{
				"parent": makePackageMeta("parent", nil,
					makePlatformVersionMeta("parent", "1.0.0", nil, map[string]string{"broken-range-opt": "^1.0.0"}, nil, nil, nil, nil),
				),
			},
			nil,
		)
		fetcher.errs["broken-range-opt"] = sentinel

		_, err := resolver.Resolve(context.Background(), fetcher, map[string]string{"parent": "^1.0.0"}, 4)
		if !errors.Is(err, sentinel) {
			t.Fatalf("Resolve err = %v, want wrapping %v", err, sentinel)
		}
	})

	t.Run("context canceled on exact optional is fatal", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		fetcher := newMockFullFetcher(
			map[string]*registry.PackageMeta{
				"parent": makePackageMeta("parent", nil,
					makePlatformVersionMeta("parent", "1.0.0", nil, map[string]string{"slow-opt": "1.0.0"}, nil, nil, nil, nil),
				),
			},
			nil,
		)
		fetcher.onFetchVersion = func(fetchCtx context.Context, pkgName, version string) error {
			cancel()
			<-fetchCtx.Done()
			return fetchCtx.Err()
		}

		_, err := resolver.Resolve(ctx, fetcher, map[string]string{"parent": "^1.0.0"}, 4)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Resolve err = %v, want wrapping context.Canceled", err)
		}
	})

	t.Run("context canceled on range optional is fatal", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		fetcher := newMockFullFetcher(
			map[string]*registry.PackageMeta{
				"parent": makePackageMeta("parent", nil,
					makePlatformVersionMeta("parent", "1.0.0", nil, map[string]string{"slow-range-opt": "^1.0.0"}, nil, nil, nil, nil),
				),
			},
			nil,
		)
		fetcher.onFetch = func(fetchCtx context.Context, pkgName string) error {
			if pkgName == "slow-range-opt" {
				cancel()
				<-fetchCtx.Done()
				return fetchCtx.Err()
			}
			return nil
		}

		_, err := resolver.Resolve(ctx, fetcher, map[string]string{"parent": "^1.0.0"}, 4)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Resolve err = %v, want wrapping context.Canceled", err)
		}
	})

	t.Run("invalid semver range on optional is fatal", func(t *testing.T) {
		fetcher := newMockFullFetcher(
			map[string]*registry.PackageMeta{
				"parent": makePackageMeta("parent", nil,
					makePlatformVersionMeta("parent", "1.0.0", nil, map[string]string{"bad-range-opt": ">>not-valid"}, nil, nil, nil, nil),
				),
				"bad-range-opt": makePackageMeta("bad-range-opt", nil,
					makeVersionMeta("bad-range-opt", "1.0.0", nil, nil),
				),
			},
			nil,
		)

		_, err := resolver.Resolve(context.Background(), fetcher, map[string]string{"parent": "^1.0.0"}, 4)
		if err == nil {
			t.Fatal("Resolve with invalid optional semver range returned nil error, want error")
		}
	})

	t.Run("nil version meta returned on exact optional is fatal", func(t *testing.T) {
		fetcher := newMockFullFetcher(
			map[string]*registry.PackageMeta{
				"parent": makePackageMeta("parent", nil,
					makePlatformVersionMeta("parent", "1.0.0", nil, map[string]string{"nil-opt": "1.0.0"}, nil, nil, nil, nil),
				),
			},
			map[string]*registry.VersionMeta{
				lockfile.PackageKey("nil-opt", "1.0.0"): nil,
			},
		)

		_, err := resolver.Resolve(context.Background(), fetcher, map[string]string{"parent": "^1.0.0"}, 4)
		if err == nil {
			t.Fatal("Resolve with nil version meta returned nil error, want error")
		}
	})
}

func TestResolveDualRequiredAndOptionalOptionalWins(t *testing.T) {
	t.Run("root level optional overrides required", func(t *testing.T) {
		fetcher := newMockFullFetcher(
			map[string]*registry.PackageMeta{
				"keep": makePackageMeta("keep", nil, makeVersionMeta("keep", "1.0.0", nil, nil)),
				"dual": makePackageMeta("dual", nil,
					makeVersionMeta("dual", "1.5.0", nil, nil),
					makeVersionMeta("dual", "2.3.0", nil, nil),
				),
			},
			nil,
		)

		res, err := resolver.ResolveGraph(context.Background(), fetcher, resolver.RootDeps{
			Required: map[string]string{
				"keep": "^1.0.0",
				"dual": "^1.0.0",
			},
			Optional: map[string]string{
				"dual": "^2.0.0",
			},
		}, 4)
		if err != nil {
			t.Fatalf("ResolveGraph unexpected error: %v", err)
		}

		if got := res.RootResolved["dual"]; got != "2.3.0" {
			t.Fatalf("RootResolved[dual] = %q, want 2.3.0 (optional range must win)", got)
		}
		if _, exists := res.Packages[lockfile.PackageKey("dual", "1.5.0")]; exists {
			t.Errorf("dual@1.5.0 should not be resolved when optional overrides required")
		}
		dualPkg, ok := res.Packages[lockfile.PackageKey("dual", "2.3.0")]
		if !ok {
			t.Fatalf("missing dual@2.3.0 in Packages")
		}
		if !dualPkg.Optional {
			t.Errorf("dual@2.3.0 Optional = false, want true (optional wins at root)")
		}
		if res.Packages[lockfile.PackageKey("keep", "1.0.0")].Optional {
			t.Errorf("keep@1.0.0 Optional = true, want false")
		}
	})

	t.Run("root level optional override is skippable on missing version", func(t *testing.T) {
		fetcher := newMockFullFetcher(
			map[string]*registry.PackageMeta{
				"dual": makePackageMeta("dual", nil,
					makeVersionMeta("dual", "1.0.0", nil, nil),
				),
			},
			nil,
		)

		res, err := resolver.ResolveGraph(context.Background(), fetcher, resolver.RootDeps{
			Required: map[string]string{"dual": "^1.0.0"},
			Optional: map[string]string{"dual": "^9.0.0"},
		}, 4)
		if err != nil {
			t.Fatalf("ResolveGraph unexpected error: %v", err)
		}
		if _, ok := res.RootResolved["dual"]; ok {
			t.Errorf("RootResolved[dual] should be absent when optional override was skipped")
		}
		if len(res.Packages) != 0 {
			t.Errorf("Packages = %v, want empty", res.Packages)
		}
		if len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "skipped optional dependency dual@^9.0.0 required by root:") {
			t.Errorf("Warnings = %v, want 1 warning for skipped dual@^9.0.0", res.Warnings)
		}
	})

	t.Run("transitive level optional overrides required", func(t *testing.T) {
		dualV2 := makePlatformVersionMeta("dual", "2.0.0", nil, nil, nil, []string{"linux"}, []string{"x64"}, nil)
		fetcher := newMockFullFetcher(
			map[string]*registry.PackageMeta{
				"parent": makePackageMeta("parent", nil,
					makePlatformVersionMeta("parent", "1.0.0",
						map[string]string{"dual": "^1.0.0", "req-only": "^1.0.0"},
						map[string]string{"dual": "2.0.0", "missing-dual": "1.0.0"},
						nil, nil, nil, nil,
					),
				),
				"req-only": makePackageMeta("req-only", nil,
					makeVersionMeta("req-only", "1.0.0", nil, nil),
				),
				"dual": makePackageMeta("dual", nil,
					makeVersionMeta("dual", "1.5.0", nil, nil),
					dualV2,
				),
			},
			map[string]*registry.VersionMeta{
				lockfile.PackageKey("dual", "2.0.0"): &dualV2,
			},
		)
		// Also declare missing-dual in parent's Dependencies to verify optional override skips 404.
		parentVM := fetcher.metas["parent"].Versions["1.0.0"]
		parentVM.Dependencies["missing-dual"] = "^1.0.0"
		fetcher.metas["parent"].Versions["1.0.0"] = parentVM

		res, err := resolver.Resolve(context.Background(), fetcher, map[string]string{"parent": "^1.0.0"}, 4)
		if err != nil {
			t.Fatalf("Resolve unexpected error: %v", err)
		}

		parentPkg := res.Packages[lockfile.PackageKey("parent", "1.0.0")]
		if !reflect.DeepEqual(parentPkg.Dependencies, map[string]string{"req-only": "1.0.0"}) {
			t.Errorf("parent.Dependencies = %v, want {req-only: 1.0.0}", parentPkg.Dependencies)
		}
		if !reflect.DeepEqual(parentPkg.OptionalDependencies, map[string]string{"dual": "2.0.0"}) {
			t.Errorf("parent.OptionalDependencies = %v, want {dual: 2.0.0}", parentPkg.OptionalDependencies)
		}
		if got := fetcher.count("dual"); got != 0 {
			t.Errorf("FetchPackageMeta(dual) = %d, want 0 (exact optional fast path)", got)
		}
		if got := fetcher.versionCount("dual", "2.0.0"); got != 1 {
			t.Errorf("FetchVersionMeta(dual@2.0.0) = %d, want 1", got)
		}
		if !res.Packages[lockfile.PackageKey("dual", "2.0.0")].Optional {
			t.Errorf("dual@2.0.0 Optional = false, want true")
		}
		if len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "skipped optional dependency missing-dual@1.0.0 required by parent@1.0.0:") {
			t.Errorf("Warnings = %v, want 1 warning for skipped missing-dual", res.Warnings)
		}
	})
}

func TestResolveOptionalFlagReachability(t *testing.T) {
	sharedOptVM := makePlatformVersionMeta("shared-libc", "1.0.0", nil, nil, nil, []string{"linux"}, []string{"x64"}, []string{"glibc"})

	fetcher := newMockFullFetcher(
		map[string]*registry.PackageMeta{
			"req-root": makePackageMeta("req-root", nil,
				makeVersionMeta("req-root", "1.0.0", map[string]string{
					"shared":      "^1.0.0",
					"shared-libc": "^1.0.0",
				}, nil),
			),
			"wrapper": makePackageMeta("wrapper", nil,
				makePlatformVersionMeta("wrapper", "1.0.0", nil, map[string]string{
					"opt-parent": "^1.0.0",
				}, nil, nil, nil, nil),
			),
			"opt-parent": makePackageMeta("opt-parent", nil,
				makePlatformVersionMeta("opt-parent", "1.0.0",
					map[string]string{
						"opt-child": "^1.0.0",
						"shared":    "^1.0.0",
					},
					map[string]string{
						"opt-cycle-a": "^1.0.0",
					},
					nil, []string{"linux"}, []string{"x64"}, nil,
				),
			),
			"opt-child": makePackageMeta("opt-child", nil,
				makeVersionMeta("opt-child", "1.0.0", map[string]string{
					"opt-grandchild": "^1.0.0",
				}, nil),
			),
			"opt-grandchild": makePackageMeta("opt-grandchild", nil,
				makeVersionMeta("opt-grandchild", "1.0.0", nil, nil),
			),
			"opt-cycle-a": makePackageMeta("opt-cycle-a", nil,
				makeVersionMeta("opt-cycle-a", "1.0.0", map[string]string{"opt-cycle-b": "^1.0.0"}, nil),
			),
			"opt-cycle-b": makePackageMeta("opt-cycle-b", nil,
				makeVersionMeta("opt-cycle-b", "1.0.0", map[string]string{"opt-cycle-a": "^1.0.0"}, nil),
			),
			"shared": makePackageMeta("shared", nil,
				makeVersionMeta("shared", "1.0.0", nil, nil),
			),
			"shared-libc": makePackageMeta("shared-libc", nil,
				makePlatformVersionMeta("shared-libc", "1.0.0", nil, nil, nil, []string{"linux"}, []string{"x64"}, nil),
			),
		},
		map[string]*registry.VersionMeta{
			lockfile.PackageKey("shared-libc", "1.0.0"): &sharedOptVM,
		},
	)

	res, err := resolver.ResolveGraph(context.Background(), fetcher, resolver.RootDeps{
		Required: map[string]string{
			"req-root": "^1.0.0",
			"wrapper":  "^1.0.0",
		},
		Optional: map[string]string{
			"shared-libc": "1.0.0",
		},
	}, 4)
	if err != nil {
		t.Fatalf("ResolveGraph unexpected error: %v", err)
	}

	wantOptional := map[string]bool{
		lockfile.PackageKey("req-root", "1.0.0"):       false,
		lockfile.PackageKey("wrapper", "1.0.0"):        false,
		lockfile.PackageKey("shared", "1.0.0"):         false, // reached via BOTH required and optional paths
		lockfile.PackageKey("shared-libc", "1.0.0"):    false, // reached via root optional AND req-root required
		lockfile.PackageKey("opt-parent", "1.0.0"):     true,
		lockfile.PackageKey("opt-child", "1.0.0"):      true, // required child of optional-only node
		lockfile.PackageKey("opt-grandchild", "1.0.0"): true, // transitive descendant of optional-only node
		lockfile.PackageKey("opt-cycle-a", "1.0.0"):    true, // cycle inside optional-only subgraph
		lockfile.PackageKey("opt-cycle-b", "1.0.0"):    true,
	}
	if len(res.Packages) != len(wantOptional) {
		t.Fatalf("len(Packages) = %d, want %d", len(res.Packages), len(wantOptional))
	}
	for key, wantOpt := range wantOptional {
		pkg, ok := res.Packages[key]
		if !ok {
			t.Fatalf("missing expected package %q", key)
		}
		if pkg.Optional != wantOpt {
			t.Errorf("%s Optional = %v, want %v", key, pkg.Optional, wantOpt)
		}
	}

	// Verify libc discovered on the optional edge is consistently attached to shared-libc even though Optional=false.
	if got := res.Packages[lockfile.PackageKey("shared-libc", "1.0.0")].Libc; !reflect.DeepEqual(got, []string{"glibc"}) {
		t.Errorf("shared-libc@1.0.0 Libc = %v, want [glibc]", got)
	}
}

func TestResolveGraphRootDeps(t *testing.T) {
	t.Run("required plus resolved and skipped root optional dependencies", func(t *testing.T) {
		fseventsVM := makePlatformVersionMeta("fsevents", "2.3.3", nil, nil, nil, []string{"darwin"}, nil, nil)
		fetcher := newMockFullFetcher(
			map[string]*registry.PackageMeta{
				"app":      makePackageMeta("app", nil, makeVersionMeta("app", "1.0.0", nil, nil)),
				"fsevents": makePackageMeta("fsevents", nil, fseventsVM),
				"old-opt":  makePackageMeta("old-opt", nil, makeVersionMeta("old-opt", "1.0.0", nil, nil)),
			},
			map[string]*registry.VersionMeta{
				lockfile.PackageKey("fsevents", "2.3.3"): &fseventsVM,
			},
		)

		res, err := resolver.ResolveGraph(context.Background(), fetcher, resolver.RootDeps{
			Required: map[string]string{"app": "^1.0.0"},
			Optional: map[string]string{
				"fsevents":      "2.3.3",
				"missing-root":  "1.0.0",
				"missing-range": "^1.0.0",
				"old-opt":       "^5.0.0",
			},
		}, 4)
		if err != nil {
			t.Fatalf("ResolveGraph unexpected error: %v", err)
		}

		wantRoot := map[string]string{
			"app":      "1.0.0",
			"fsevents": "2.3.3",
		}
		if !reflect.DeepEqual(res.RootResolved, wantRoot) {
			t.Fatalf("RootResolved = %v, want %v", res.RootResolved, wantRoot)
		}
		if len(res.Packages) != 2 {
			t.Fatalf("len(Packages) = %d, want 2", len(res.Packages))
		}
		if res.Packages[lockfile.PackageKey("app", "1.0.0")].Optional {
			t.Errorf("app@1.0.0 Optional = true, want false")
		}
		if !res.Packages[lockfile.PackageKey("fsevents", "2.3.3")].Optional {
			t.Errorf("fsevents@2.3.3 Optional = false, want true")
		}

		wantWarningPrefixes := []string{
			"skipped optional dependency missing-range@^1.0.0 required by root:",
			"skipped optional dependency missing-root@1.0.0 required by root:",
			"skipped optional dependency old-opt@^5.0.0 required by root:",
		}
		if len(res.Warnings) != len(wantWarningPrefixes) {
			t.Fatalf("len(Warnings) = %d, want %d: %v", len(res.Warnings), len(wantWarningPrefixes), res.Warnings)
		}
		for i, prefix := range wantWarningPrefixes {
			if !strings.HasPrefix(res.Warnings[i], prefix) {
				t.Errorf("Warnings[%d] = %q, want prefix %q", i, res.Warnings[i], prefix)
			}
		}
	})

	t.Run("optional-only root deps and all-skipped root deps", func(t *testing.T) {
		fetcher := newMockFullFetcher(nil, nil)
		res, err := resolver.ResolveGraph(context.Background(), fetcher, resolver.RootDeps{
			Optional: map[string]string{"nonexistent": "1.0.0"},
		}, 4)
		if err != nil {
			t.Fatalf("ResolveGraph unexpected error: %v", err)
		}
		if len(res.RootResolved) != 0 || len(res.Packages) != 0 {
			t.Fatalf("expected empty graph when all root optional deps skipped, got RootResolved=%v Packages=%v", res.RootResolved, res.Packages)
		}
		if len(res.Warnings) != 1 {
			t.Fatalf("len(Warnings) = %d, want 1", len(res.Warnings))
		}
	})

	t.Run("empty RootDeps and nil context", func(t *testing.T) {
		fetcher := newMockFullFetcher(nil, nil)
		var nilCtx context.Context
		res, err := resolver.ResolveGraph(nilCtx, fetcher, resolver.RootDeps{}, 4)
		if err != nil {
			t.Fatalf("ResolveGraph(nil, empty) unexpected error: %v", err)
		}
		if len(res.RootResolved) != 0 || len(res.Packages) != 0 || len(res.Warnings) != 0 {
			t.Fatalf("unexpected non-empty result: %+v", res)
		}
		if fetcher.totalCalls() != 0 || fetcher.totalVersionCalls() != 0 {
			t.Fatalf("expected 0 fetcher calls, got pkg=%d ver=%d", fetcher.totalCalls(), fetcher.totalVersionCalls())
		}
	})

	t.Run("validation rejects empty root or transitive optional dep names", func(t *testing.T) {
		fetcher := newMockFullFetcher(map[string]*registry.PackageMeta{
			"bad-opt-child": makePackageMeta("bad-opt-child", nil,
				makePlatformVersionMeta("bad-opt-child", "1.0.0", nil, map[string]string{"   ": "^1.0.0"}, nil, nil, nil, nil),
			),
		}, nil)

		if _, err := resolver.ResolveGraph(context.Background(), fetcher, resolver.RootDeps{
			Optional: map[string]string{"  ": "^1.0.0"},
		}, 4); err == nil {
			t.Fatal("ResolveGraph with empty root optional dep name returned nil error, want error")
		}

		if _, err := resolver.Resolve(context.Background(), fetcher, map[string]string{"bad-opt-child": "^1.0.0"}, 4); err == nil {
			t.Fatal("Resolve with empty transitive optional dep name returned nil error, want error")
		}
	})
}

func TestResolveOptionalDeterminism(t *testing.T) {
	linuxX64VM := makePlatformVersionMeta("@esbuild/linux-x64", "0.28.2", nil, nil, nil, []string{"linux"}, []string{"x64"}, []string{"glibc"})
	darwinArm64VM := makePlatformVersionMeta("@esbuild/darwin-arm64", "0.28.2", nil, nil, nil, []string{"darwin"}, []string{"arm64"}, nil)
	win32X64VM := makePlatformVersionMeta("@esbuild/win32-x64", "0.28.2", nil, nil, nil, []string{"win32"}, []string{"x64"}, nil)
	rollupMuslVM := makePlatformVersionMeta("@rollup/rollup-linux-x64-musl", "4.24.0",
		map[string]string{"opt-helper": "^1.0.0"}, nil, nil,
		[]string{"linux", " linux "}, []string{"x64"}, []string{"musl", "musl"},
	)
	sharedNativeVM := makePlatformVersionMeta("shared-native", "1.0.0", nil, nil, nil, []string{"linux"}, []string{"x64"}, []string{"glibc"})

	baseMetas := map[string]*registry.PackageMeta{
		"esbuild": makePackageMeta("esbuild", nil,
			makePlatformVersionMeta("esbuild", "0.28.2",
				map[string]string{"shared-native": "^1.0.0"},
				map[string]string{
					"@esbuild/linux-x64":    "0.28.2",
					"@esbuild/darwin-arm64": "0.28.2",
					"@esbuild/win32-x64":    "0.28.2",
					"@esbuild/missing-a":    "0.28.2",
				},
				map[string]string{"esbuild": "bin/esbuild"},
				nil, nil, nil,
			),
		),
		"rollup": makePackageMeta("rollup", nil,
			makePlatformVersionMeta("rollup", "4.24.0", nil,
				map[string]string{
					"@rollup/rollup-linux-x64-musl": "^4.0.0",
					"@rollup/missing-b":             "^4.0.0",
					"shared-native":                 "1.0.0",
				},
				nil, nil, nil, nil,
			),
		),
		"@rollup/rollup-linux-x64-musl": makePackageMeta("@rollup/rollup-linux-x64-musl", nil,
			makePlatformVersionMeta("@rollup/rollup-linux-x64-musl", "4.24.0",
				map[string]string{"opt-helper": "^1.0.0"}, nil, nil,
				[]string{"linux"}, []string{"x64"}, nil, // libc omitted in packument
			),
		),
		"opt-helper": makePackageMeta("opt-helper", nil,
			makeVersionMeta("opt-helper", "1.2.0", nil, nil),
		),
		"shared-native": makePackageMeta("shared-native", nil,
			makePlatformVersionMeta("shared-native", "1.0.0", nil, nil, nil, []string{"linux"}, []string{"x64"}, nil),
		),
	}

	baseVersionMetas := map[string]*registry.VersionMeta{
		lockfile.PackageKey("@esbuild/linux-x64", "0.28.2"):            &linuxX64VM,
		lockfile.PackageKey("@esbuild/darwin-arm64", "0.28.2"):         &darwinArm64VM,
		lockfile.PackageKey("@esbuild/win32-x64", "0.28.2"):            &win32X64VM,
		lockfile.PackageKey("@rollup/rollup-linux-x64-musl", "4.24.0"): &rollupMuslVM,
		lockfile.PackageKey("shared-native", "1.0.0"):                  &sharedNativeVM,
	}

	rootDeps := resolver.RootDeps{
		Required: map[string]string{
			"esbuild": "^0.28.0",
			"rollup":  "^4.0.0",
		},
		Optional: map[string]string{
			"missing-root-opt": "^1.0.0",
		},
	}

	var (
		baseline     *resolver.Result
		baselineTOML []byte
	)
	concurrencies := []int{1, 16, 2, 8, 4}

	for i := 0; i < 20; i++ {
		fetcher := newMockFullFetcher(baseMetas, baseVersionMetas)
		runIdx := i
		fetcher.onFetch = func(ctx context.Context, pkgName string) error {
			delay := time.Duration((len(pkgName)+runIdx)%5) * time.Millisecond
			select {
			case <-time.After(delay):
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		fetcher.onFetchVersion = func(ctx context.Context, pkgName, version string) error {
			delay := time.Duration((len(pkgName)+len(version)+runIdx*3)%5) * time.Millisecond
			select {
			case <-time.After(delay):
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		}

		res, err := resolver.ResolveGraph(context.Background(), fetcher, rootDeps, concurrencies[i%len(concurrencies)])
		if err != nil {
			t.Fatalf("run %d (concurrency=%d) unexpected error: %v", i, concurrencies[i%len(concurrencies)], err)
		}

		pkgs := make([]lockfile.Package, 0, len(res.Packages))
		for _, p := range res.Packages {
			pkgs = append(pkgs, p)
		}
		lf := &lockfile.Lockfile{
			LockfileVersion: lockfile.CurrentVersion,
			Root: lockfile.Root{
				Name:                 "determinism-app",
				Dependencies:         rootDeps.Required,
				OptionalDependencies: rootDeps.Optional,
				Resolved:             res.RootResolved,
			},
			Packages: pkgs,
		}
		tomlBytes, err := lockfile.Marshal(lf)
		if err != nil {
			t.Fatalf("run %d lockfile.Marshal failed: %v", i, err)
		}

		if baseline == nil {
			baseline = res
			baselineTOML = tomlBytes
			continue
		}
		if !reflect.DeepEqual(res.RootResolved, baseline.RootResolved) {
			t.Fatalf("run %d RootResolved = %#v, want %#v", i, res.RootResolved, baseline.RootResolved)
		}
		if !reflect.DeepEqual(res.Packages, baseline.Packages) {
			t.Fatalf("run %d Packages = %#v, want %#v", i, res.Packages, baseline.Packages)
		}
		if !reflect.DeepEqual(res.Warnings, baseline.Warnings) {
			t.Fatalf("run %d Warnings = %#v, want %#v", i, res.Warnings, baseline.Warnings)
		}
		if !bytes.Equal(tomlBytes, baselineTOML) {
			t.Fatalf("run %d marshaled lockfile differs from baseline", i)
		}
	}
}
