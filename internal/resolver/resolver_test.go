package resolver_test

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"reflect"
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
