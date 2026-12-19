package resolver_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/tako-dayo8/n1/internal/lockfile"
	"github.com/tako-dayo8/n1/internal/registry"
	"github.com/tako-dayo8/n1/internal/resolver"
)

func makePeerVersionMeta(
	name, version string,
	deps, optDeps, peerDeps map[string]string,
	peerMeta map[string]registry.PeerDepMeta,
) registry.VersionMeta {
	vm := makeVersionMeta(name, version, deps, nil)
	vm.OptionalDependencies = optDeps
	vm.PeerDependencies = peerDeps
	vm.PeerDependenciesMeta = peerMeta
	return vm
}

func TestPeerWarningString(t *testing.T) {
	t.Run("incompatible installed version", func(t *testing.T) {
		w := resolver.PeerWarning{
			Requester:        "eslint-plugin-react@7.37.0",
			PeerName:         "eslint",
			ExpectedRange:    "^8.0.0 || ^9.0.0",
			InstalledVersion: "7.32.0",
		}
		want := "warning: unmet peer dependency: eslint-plugin-react@7.37.0 expects eslint@^8.0.0 || ^9.0.0, but 7.32.0 is installed"
		if got := w.String(); got != want {
			t.Fatalf("PeerWarning.String() = %q, want %q", got, want)
		}
	})

	t.Run("missing installed version", func(t *testing.T) {
		w := resolver.PeerWarning{
			Requester:        "plugin@1.0.0",
			PeerName:         "missing-peer",
			ExpectedRange:    "^2.0.0",
			InstalledVersion: "",
		}
		want := "warning: unmet peer dependency: plugin@1.0.0 expects missing-peer@^2.0.0, but none is installed"
		if got := w.String(); got != want {
			t.Fatalf("PeerWarning.String() = %q, want %q", got, want)
		}
	})
}

func TestResolvePeerMissingRequiredAutoResolvedAndHoisted(t *testing.T) {
	// plugin@1.0.0 has missing required peer react@^18.0.0.
	// react@18.3.1 has transitive regular dep loose-envify@^1.1.0 and
	// transitive required peer scheduler@^0.23.0 (multi-iteration fixed-point).
	fetcher := newMockFetcher(map[string]*registry.PackageMeta{
		"plugin": makePackageMeta("plugin", map[string]string{"latest": "1.0.0"},
			makePeerVersionMeta("plugin", "1.0.0", nil, nil,
				map[string]string{"react": "^18.0.0"}, nil),
		),
		"react": makePackageMeta("react", map[string]string{"latest": "19.0.0"},
			makePeerVersionMeta("react", "18.2.0",
				map[string]string{"loose-envify": "^1.1.0"}, nil,
				map[string]string{"scheduler": "^0.23.0"}, nil),
			makePeerVersionMeta("react", "18.3.1",
				map[string]string{"loose-envify": "^1.1.0"}, nil,
				map[string]string{"scheduler": "^0.23.0"}, nil),
			makeVersionMeta("react", "19.0.0", nil, nil),
		),
		"loose-envify": makePackageMeta("loose-envify", map[string]string{"latest": "1.4.0"},
			makeVersionMeta("loose-envify", "1.4.0", nil, nil),
		),
		"scheduler": makePackageMeta("scheduler", map[string]string{"latest": "0.23.0"},
			makeVersionMeta("scheduler", "0.23.0", nil, nil),
		),
	})

	inputRequired := map[string]string{"plugin": "^1.0.0"}
	root := resolver.RootDeps{Required: inputRequired}

	res, err := resolver.ResolveGraph(context.Background(), fetcher, root, 4)
	if err != nil {
		t.Fatalf("ResolveGraph() error = %v", err)
	}

	// Verify caller's RootDeps map was not mutated (package.json untouched).
	wantInputRequired := map[string]string{"plugin": "^1.0.0"}
	if !reflect.DeepEqual(inputRequired, wantInputRequired) {
		t.Fatalf("inputRequired mutated to %v, want %v", inputRequired, wantInputRequired)
	}

	wantRootResolved := map[string]string{
		"plugin":    "1.0.0",
		"react":     "18.3.1",
		"scheduler": "0.23.0",
	}
	if !reflect.DeepEqual(res.RootResolved, wantRootResolved) {
		t.Fatalf("RootResolved = %v, want %v", res.RootResolved, wantRootResolved)
	}

	// Verify all packages exist and are marked required (Optional == false).
	for _, key := range []string{"plugin@1.0.0", "react@18.3.1", "loose-envify@1.4.0", "scheduler@0.23.0"} {
		pkg, ok := res.Packages[key]
		if !ok {
			t.Fatalf("missing package %s in result.Packages", key)
		}
		if pkg.Optional {
			t.Errorf("package %s has Optional=true, want false", key)
		}
	}

	if got := res.Packages["plugin@1.0.0"].PeerDependencies; !reflect.DeepEqual(got, map[string]string{"react": "18.3.1"}) {
		t.Errorf("plugin@1.0.0 PeerDependencies = %v, want {react: 18.3.1}", got)
	}
	if got := res.Packages["react@18.3.1"].PeerDependencies; !reflect.DeepEqual(got, map[string]string{"scheduler": "0.23.0"}) {
		t.Errorf("react@18.3.1 PeerDependencies = %v, want {scheduler: 0.23.0}", got)
	}
	if got := res.Packages["react@18.3.1"].Dependencies; !reflect.DeepEqual(got, map[string]string{"loose-envify": "1.4.0"}) {
		t.Errorf("react@18.3.1 Dependencies = %v, want {loose-envify: 1.4.0}", got)
	}
	if len(res.PeerWarnings) != 0 || len(res.Warnings) != 0 {
		t.Errorf("unexpected warnings: PeerWarnings=%v Warnings=%v", res.PeerWarnings, res.Warnings)
	}
}

func TestResolvePeerMetaOptional(t *testing.T) {
	t.Run("skipped when missing", func(t *testing.T) {
		fetcher := newMockFetcher(map[string]*registry.PackageMeta{
			"ui-lib": makePackageMeta("ui-lib", map[string]string{"latest": "1.0.0"},
				makePeerVersionMeta("ui-lib", "1.0.0", nil, nil,
					map[string]string{
						"react":     "^18.0.0",
						"react-dom": "^18.0.0",
					},
					map[string]registry.PeerDepMeta{
						"react-dom": {Optional: true},
					},
				),
			),
			"react": makePackageMeta("react", map[string]string{"latest": "18.3.1"},
				makeVersionMeta("react", "18.3.1", nil, nil),
			),
			"react-dom": makePackageMeta("react-dom", map[string]string{"latest": "18.3.1"},
				makeVersionMeta("react-dom", "18.3.1", nil, nil),
			),
		})

		res, err := resolver.Resolve(context.Background(), fetcher, map[string]string{"ui-lib": "^1.0.0"}, 4)
		if err != nil {
			t.Fatalf("Resolve() error = %v", err)
		}

		if _, exists := res.RootResolved["react-dom"]; exists {
			t.Fatalf("optional peer react-dom should not be auto-installed, RootResolved=%v", res.RootResolved)
		}
		if fetcher.count("react-dom") != 0 {
			t.Errorf("optional missing peer react-dom was fetched %d times, want 0", fetcher.count("react-dom"))
		}
		if res.RootResolved["react"] != "18.3.1" {
			t.Errorf("required peer react = %q, want 18.3.1", res.RootResolved["react"])
		}
		if got := res.Packages["ui-lib@1.0.0"].PeerDependencies; !reflect.DeepEqual(got, map[string]string{"react": "18.3.1"}) {
			t.Errorf("ui-lib@1.0.0 PeerDependencies = %v, want {react: 18.3.1}", got)
		}
		if len(res.PeerWarnings) != 0 || len(res.Warnings) != 0 {
			t.Errorf("unexpected warnings: PeerWarnings=%v Warnings=%v", res.PeerWarnings, res.Warnings)
		}
	})

	t.Run("linked without warning when installed and compatible", func(t *testing.T) {
		fetcher := newMockFetcher(map[string]*registry.PackageMeta{
			"ui-lib": makePackageMeta("ui-lib", map[string]string{"latest": "1.0.0"},
				makePeerVersionMeta("ui-lib", "1.0.0", nil, nil,
					map[string]string{"react-dom": "^18.0.0"},
					map[string]registry.PeerDepMeta{"react-dom": {Optional: true}},
				),
			),
			"react-dom": makePackageMeta("react-dom", map[string]string{"latest": "18.3.1"},
				makeVersionMeta("react-dom", "18.3.1", nil, nil),
			),
		})

		res, err := resolver.Resolve(context.Background(), fetcher, map[string]string{
			"ui-lib":    "^1.0.0",
			"react-dom": "^18.0.0",
		}, 4)
		if err != nil {
			t.Fatalf("Resolve() error = %v", err)
		}

		if got := res.Packages["ui-lib@1.0.0"].PeerDependencies; !reflect.DeepEqual(got, map[string]string{"react-dom": "18.3.1"}) {
			t.Errorf("ui-lib@1.0.0 PeerDependencies = %v, want {react-dom: 18.3.1}", got)
		}
		if len(res.PeerWarnings) != 0 || len(res.Warnings) != 0 {
			t.Errorf("unexpected warnings: PeerWarnings=%v Warnings=%v", res.PeerWarnings, res.Warnings)
		}
	})

	t.Run("warned when already installed and incompatible", func(t *testing.T) {
		fetcher := newMockFetcher(map[string]*registry.PackageMeta{
			"ui-lib": makePackageMeta("ui-lib", map[string]string{"latest": "1.0.0"},
				makePeerVersionMeta("ui-lib", "1.0.0", nil, nil,
					map[string]string{"react-dom": "^18.0.0"},
					map[string]registry.PeerDepMeta{"react-dom": {Optional: true}},
				),
			),
			"react-dom": makePackageMeta("react-dom", map[string]string{"latest": "18.3.1"},
				makeVersionMeta("react-dom", "17.0.2", nil, nil),
				makeVersionMeta("react-dom", "18.3.1", nil, nil),
			),
		})

		res, err := resolver.Resolve(context.Background(), fetcher, map[string]string{
			"ui-lib":    "^1.0.0",
			"react-dom": "17.0.2",
		}, 4)
		if err != nil {
			t.Fatalf("Resolve() error = %v", err)
		}

		if res.RootResolved["react-dom"] != "17.0.2" {
			t.Fatalf("RootResolved[react-dom] = %q, want 17.0.2", res.RootResolved["react-dom"])
		}
		if got := res.Packages["ui-lib@1.0.0"].PeerDependencies; !reflect.DeepEqual(got, map[string]string{"react-dom": "17.0.2"}) {
			t.Errorf("ui-lib@1.0.0 PeerDependencies = %v, want {react-dom: 17.0.2}", got)
		}
		wantPeerWarnings := []resolver.PeerWarning{{
			Requester:        "ui-lib@1.0.0",
			PeerName:         "react-dom",
			ExpectedRange:    "^18.0.0",
			InstalledVersion: "17.0.2",
		}}
		if !reflect.DeepEqual(res.PeerWarnings, wantPeerWarnings) {
			t.Fatalf("PeerWarnings = %#v, want %#v", res.PeerWarnings, wantPeerWarnings)
		}
		wantWarningLine := "warning: unmet peer dependency: ui-lib@1.0.0 expects react-dom@^18.0.0, but 17.0.2 is installed"
		if !slices.Contains(res.Warnings, wantWarningLine) {
			t.Fatalf("Warnings = %v, want to contain %q", res.Warnings, wantWarningLine)
		}
	})
}

func TestResolvePeerExistingDirectDepIncompatibleKeepsVersionAndWarns(t *testing.T) {
	fetcher := newMockFetcher(map[string]*registry.PackageMeta{
		"eslint": makePackageMeta("eslint", map[string]string{"latest": "9.10.0"},
			makeVersionMeta("eslint", "7.32.0", nil, nil),
			makeVersionMeta("eslint", "8.57.0", nil, nil),
			makeVersionMeta("eslint", "9.10.0", nil, nil),
		),
		"eslint-plugin-react": makePackageMeta("eslint-plugin-react", map[string]string{"latest": "7.37.0"},
			makePeerVersionMeta("eslint-plugin-react", "7.37.0", nil, nil,
				map[string]string{"eslint": "^8.0.0 || ^9.0.0"}, nil),
		),
	})

	res, err := resolver.Resolve(context.Background(), fetcher, map[string]string{
		"eslint":              "7.32.0",
		"eslint-plugin-react": "7.37.0",
	}, 4)
	if err != nil {
		t.Fatalf("Resolve() error = %v", err)
	}

	// Must keep existing version 7.32.0 and not install eslint 8 or 9.
	if res.RootResolved["eslint"] != "7.32.0" {
		t.Fatalf("RootResolved[eslint] = %q, want 7.32.0", res.RootResolved["eslint"])
	}
	if _, exists := res.Packages["eslint@8.57.0"]; exists {
		t.Errorf("unexpected eslint@8.57.0 installed")
	}
	if _, exists := res.Packages["eslint@9.10.0"]; exists {
		t.Errorf("unexpected eslint@9.10.0 installed")
	}
	if got := res.Packages["eslint-plugin-react@7.37.0"].PeerDependencies; !reflect.DeepEqual(got, map[string]string{"eslint": "7.32.0"}) {
		t.Errorf("eslint-plugin-react PeerDependencies = %v, want {eslint: 7.32.0}", got)
	}

	wantPeerWarnings := []resolver.PeerWarning{{
		Requester:        "eslint-plugin-react@7.37.0",
		PeerName:         "eslint",
		ExpectedRange:    "^8.0.0 || ^9.0.0",
		InstalledVersion: "7.32.0",
	}}
	if !reflect.DeepEqual(res.PeerWarnings, wantPeerWarnings) {
		t.Fatalf("PeerWarnings = %#v, want %#v", res.PeerWarnings, wantPeerWarnings)
	}
	wantWarnings := []string{
		"warning: unmet peer dependency: eslint-plugin-react@7.37.0 expects eslint@^8.0.0 || ^9.0.0, but 7.32.0 is installed",
	}
	if !reflect.DeepEqual(res.Warnings, wantWarnings) {
		t.Fatalf("Warnings = %v, want %v", res.Warnings, wantWarnings)
	}
}

func TestResolvePeerExistingCandidatePrecedence(t *testing.T) {
	t.Run("node own dependency takes precedence over RootResolved", func(t *testing.T) {
		fetcher := newMockFetcher(map[string]*registry.PackageMeta{
			"host": makePackageMeta("host", map[string]string{"latest": "2.0.0"},
				makeVersionMeta("host", "1.5.0", nil, nil),
				makeVersionMeta("host", "2.0.0", nil, nil),
			),
			"wrapper": makePackageMeta("wrapper", map[string]string{"latest": "1.0.0"},
				makePeerVersionMeta("wrapper", "1.0.0",
					map[string]string{"host": "^1.0.0"}, nil,
					map[string]string{"host": "^1.0.0"}, nil),
			),
		})

		res, err := resolver.Resolve(context.Background(), fetcher, map[string]string{
			"host":    "2.0.0",
			"wrapper": "1.0.0",
		}, 4)
		if err != nil {
			t.Fatalf("Resolve() error = %v", err)
		}

		if got := res.Packages["wrapper@1.0.0"].PeerDependencies["host"]; got != "1.5.0" {
			t.Fatalf("wrapper@1.0.0 PeerDependencies[host] = %q, want 1.5.0 (node direct dep)", got)
		}
		if len(res.PeerWarnings) != 0 {
			t.Errorf("unexpected PeerWarnings: %v", res.PeerWarnings)
		}
	})

	t.Run("existing transitive hoisted candidate satisfies peer without overwriting RootResolved", func(t *testing.T) {
		// app depends on shared@1.2.0 (not in RootResolved).
		// plugin declares peer shared@^1.0.0.
		// Hoisted candidate shared@1.2.0 exists in graph and satisfies plugin.
		fetcher := newMockFetcher(map[string]*registry.PackageMeta{
			"app": makePackageMeta("app", map[string]string{"latest": "1.0.0"},
				makeVersionMeta("app", "1.0.0", map[string]string{"shared": "1.2.0"}, nil),
			),
			"plugin": makePackageMeta("plugin", map[string]string{"latest": "1.0.0"},
				makePeerVersionMeta("plugin", "1.0.0", nil, nil,
					map[string]string{"shared": "^1.0.0"}, nil),
			),
			"shared": makePackageMeta("shared", map[string]string{"latest": "1.9.0"},
				makeVersionMeta("shared", "1.2.0", nil, nil),
				makeVersionMeta("shared", "1.9.0", nil, nil),
			),
		})

		res, err := resolver.Resolve(context.Background(), fetcher, map[string]string{
			"app":    "1.0.0",
			"plugin": "1.0.0",
		}, 4)
		if err != nil {
			t.Fatalf("Resolve() error = %v", err)
		}

		if got := res.Packages["plugin@1.0.0"].PeerDependencies["shared"]; got != "1.2.0" {
			t.Fatalf("plugin@1.0.0 PeerDependencies[shared] = %q, want 1.2.0", got)
		}
		if _, exists := res.Packages["shared@1.9.0"]; exists {
			t.Errorf("should reuse existing hoisted shared@1.2.0 rather than installing shared@1.9.0")
		}
		if len(res.PeerWarnings) != 0 {
			t.Errorf("unexpected PeerWarnings: %v", res.PeerWarnings)
		}
	})

	t.Run("multiple transitive versions tie-break by refcount then highest semver", func(t *testing.T) {
		// app-a depends on shared@1.2.0, app-b depends on shared@1.5.0 (equal refcount=1 -> highest semver 1.5.0 wins).
		fetcher := newMockFetcher(map[string]*registry.PackageMeta{
			"app-a": makePackageMeta("app-a", map[string]string{"latest": "1.0.0"},
				makeVersionMeta("app-a", "1.0.0", map[string]string{"shared": "1.2.0"}, nil),
			),
			"app-b": makePackageMeta("app-b", map[string]string{"latest": "1.0.0"},
				makeVersionMeta("app-b", "1.0.0", map[string]string{"shared": "1.5.0"}, nil),
			),
			"plugin": makePackageMeta("plugin", map[string]string{"latest": "1.0.0"},
				makePeerVersionMeta("plugin", "1.0.0", nil, nil,
					map[string]string{"shared": "^1.0.0"}, nil),
			),
			"shared": makePackageMeta("shared", map[string]string{"latest": "1.5.0"},
				makeVersionMeta("shared", "1.2.0", nil, nil),
				makeVersionMeta("shared", "1.5.0", nil, nil),
			),
		})

		res, err := resolver.Resolve(context.Background(), fetcher, map[string]string{
			"app-a":  "1.0.0",
			"app-b":  "1.0.0",
			"plugin": "1.0.0",
		}, 4)
		if err != nil {
			t.Fatalf("Resolve() error = %v", err)
		}

		if got := res.Packages["plugin@1.0.0"].PeerDependencies["shared"]; got != "1.5.0" {
			t.Fatalf("plugin@1.0.0 PeerDependencies[shared] = %q, want 1.5.0 (highest semver tie-break)", got)
		}
		if len(res.PeerWarnings) != 0 {
			t.Errorf("unexpected PeerWarnings: %v", res.PeerWarnings)
		}
	})
}

func TestResolveRootPeerDependencies(t *testing.T) {
	t.Run("required root peer auto-resolved and transitive deps included", func(t *testing.T) {
		fetcher := newMockFetcher(map[string]*registry.PackageMeta{
			"react": makePackageMeta("react", map[string]string{"latest": "18.3.1"},
				makeVersionMeta("react", "18.3.1", map[string]string{"loose-envify": "^1.1.0"}, nil),
			),
			"loose-envify": makePackageMeta("loose-envify", map[string]string{"latest": "1.4.0"},
				makeVersionMeta("loose-envify", "1.4.0", nil, nil),
			),
		})

		res, err := resolver.ResolveGraph(context.Background(), fetcher, resolver.RootDeps{
			Peer: map[string]string{"react": "^18.0.0"},
		}, 4)
		if err != nil {
			t.Fatalf("ResolveGraph() error = %v", err)
		}

		if res.RootResolved["react"] != "18.3.1" {
			t.Fatalf("RootResolved[react] = %q, want 18.3.1", res.RootResolved["react"])
		}
		for _, key := range []string{"react@18.3.1", "loose-envify@1.4.0"} {
			pkg, ok := res.Packages[key]
			if !ok {
				t.Fatalf("missing package %s", key)
			}
			if pkg.Optional {
				t.Errorf("package %s has Optional=true, want false", key)
			}
		}
		if len(res.PeerWarnings) != 0 {
			t.Errorf("unexpected PeerWarnings: %v", res.PeerWarnings)
		}
	})

	t.Run("optional root peer skipped when missing", func(t *testing.T) {
		fetcher := newMockFetcher(map[string]*registry.PackageMeta{
			"react": makePackageMeta("react", map[string]string{"latest": "18.3.1"},
				makeVersionMeta("react", "18.3.1", nil, nil),
			),
		})

		res, err := resolver.ResolveGraph(context.Background(), fetcher, resolver.RootDeps{
			Peer: map[string]string{"react": "^18.0.0"},
			PeerMeta: map[string]registry.PeerDepMeta{
				"react": {Optional: true},
			},
		}, 4)
		if err != nil {
			t.Fatalf("ResolveGraph() error = %v", err)
		}

		if len(res.RootResolved) != 0 || len(res.Packages) != 0 {
			t.Fatalf("expected empty resolution for optional-only root peer, got RootResolved=%v Packages=%v", res.RootResolved, res.Packages)
		}
		if fetcher.count("react") != 0 {
			t.Errorf("optional missing root peer should not be fetched, count=%d", fetcher.count("react"))
		}
		if len(res.PeerWarnings) != 0 {
			t.Errorf("unexpected PeerWarnings: %v", res.PeerWarnings)
		}
	})

	t.Run("required and optional root peers warn when already installed and incompatible", func(t *testing.T) {
		fetcher := newMockFetcher(map[string]*registry.PackageMeta{
			"react": makePackageMeta("react", map[string]string{"latest": "18.3.1"},
				makeVersionMeta("react", "17.0.2", nil, nil),
				makeVersionMeta("react", "18.3.1", nil, nil),
			),
			"typescript": makePackageMeta("typescript", map[string]string{"latest": "5.5.0"},
				makeVersionMeta("typescript", "4.9.5", nil, nil),
				makeVersionMeta("typescript", "5.5.0", nil, nil),
			),
		})

		res, err := resolver.ResolveGraph(context.Background(), fetcher, resolver.RootDeps{
			Required: map[string]string{
				"react":      "17.0.2",
				"typescript": "4.9.5",
			},
			Peer: map[string]string{
				"react":      "^18.0.0",
				"typescript": "^5.0.0",
			},
			PeerMeta: map[string]registry.PeerDepMeta{
				"typescript": {Optional: true},
			},
		}, 4)
		if err != nil {
			t.Fatalf("ResolveGraph() error = %v", err)
		}

		if res.RootResolved["react"] != "17.0.2" || res.RootResolved["typescript"] != "4.9.5" {
			t.Fatalf("RootResolved = %v, want react=17.0.2 and typescript=4.9.5", res.RootResolved)
		}

		wantPeerWarnings := []resolver.PeerWarning{
			{
				Requester:        "root",
				PeerName:         "react",
				ExpectedRange:    "^18.0.0",
				InstalledVersion: "17.0.2",
			},
			{
				Requester:        "root",
				PeerName:         "typescript",
				ExpectedRange:    "^5.0.0",
				InstalledVersion: "4.9.5",
			},
		}
		if !reflect.DeepEqual(res.PeerWarnings, wantPeerWarnings) {
			t.Fatalf("PeerWarnings = %#v, want %#v", res.PeerWarnings, wantPeerWarnings)
		}
		if len(res.Warnings) != 2 {
			t.Fatalf("Warnings = %v, want 2 formatted lines", res.Warnings)
		}
	})

	t.Run("optional root peer warns if pulled in at incompatible version by another package peer", func(t *testing.T) {
		fetcher := newMockFetcher(map[string]*registry.PackageMeta{
			"legacy-plugin": makePackageMeta("legacy-plugin", map[string]string{"latest": "1.0.0"},
				makePeerVersionMeta("legacy-plugin", "1.0.0", nil, nil,
					map[string]string{"react": "^17.0.0"}, nil),
			),
			"react": makePackageMeta("react", map[string]string{"latest": "18.3.1"},
				makeVersionMeta("react", "17.0.2", nil, nil),
				makeVersionMeta("react", "18.3.1", nil, nil),
			),
		})

		res, err := resolver.ResolveGraph(context.Background(), fetcher, resolver.RootDeps{
			Required: map[string]string{"legacy-plugin": "1.0.0"},
			Peer:     map[string]string{"react": "^18.0.0"},
			PeerMeta: map[string]registry.PeerDepMeta{"react": {Optional: true}},
		}, 4)
		if err != nil {
			t.Fatalf("ResolveGraph() error = %v", err)
		}

		if res.RootResolved["react"] != "17.0.2" {
			t.Fatalf("RootResolved[react] = %q, want 17.0.2", res.RootResolved["react"])
		}
		wantPeerWarnings := []resolver.PeerWarning{{
			Requester:        "root",
			PeerName:         "react",
			ExpectedRange:    "^18.0.0",
			InstalledVersion: "17.0.2",
		}}
		if !reflect.DeepEqual(res.PeerWarnings, wantPeerWarnings) {
			t.Fatalf("PeerWarnings = %#v, want %#v", res.PeerWarnings, wantPeerWarnings)
		}
	})

	t.Run("empty root peer name returns error", func(t *testing.T) {
		fetcher := newMockFetcher(nil)
		_, err := resolver.ResolveGraph(context.Background(), fetcher, resolver.RootDeps{
			Peer: map[string]string{"   ": "^1.0.0"},
		}, 4)
		if err == nil {
			t.Fatal("expected error for empty root peer dependency name, got nil")
		}
	})

	t.Run("unresolvable required root peer returns error", func(t *testing.T) {
		fetcher := newMockFetcher(map[string]*registry.PackageMeta{
			"react": makePackageMeta("react", map[string]string{"latest": "18.3.1"},
				makeVersionMeta("react", "18.3.1", nil, nil),
			),
		})
		_, err := resolver.ResolveGraph(context.Background(), fetcher, resolver.RootDeps{
			Peer: map[string]string{"react": "^99.0.0"},
		}, 4)
		if !errors.Is(err, resolver.ErrVersionNotFound) {
			t.Fatalf("ResolveGraph() error = %v, want ErrVersionNotFound", err)
		}
	})
}

func TestResolvePeerMultipleRequestersIntersectionAndDisjoint(t *testing.T) {
	t.Run("selects highest version in intersection", func(t *testing.T) {
		fetcher := newMockFetcher(map[string]*registry.PackageMeta{
			"pkg-a": makePackageMeta("pkg-a", map[string]string{"latest": "1.0.0"},
				makePeerVersionMeta("pkg-a", "1.0.0", nil, nil,
					map[string]string{"react": "^18.0.0"}, nil),
			),
			"pkg-b": makePackageMeta("pkg-b", map[string]string{"latest": "1.0.0"},
				makePeerVersionMeta("pkg-b", "1.0.0", nil, nil,
					map[string]string{"react": ">=18.2.0 <18.3.0"}, nil),
			),
			"react": makePackageMeta("react", map[string]string{"latest": "19.0.0"},
				makeVersionMeta("react", "18.1.0", nil, nil),
				makeVersionMeta("react", "18.2.0", nil, nil),
				makeVersionMeta("react", "18.2.5", nil, nil),
				makeVersionMeta("react", "18.3.1", nil, nil),
				makeVersionMeta("react", "19.0.0", nil, nil),
			),
		})

		res, err := resolver.Resolve(context.Background(), fetcher, map[string]string{
			"pkg-a": "1.0.0",
			"pkg-b": "1.0.0",
		}, 4)
		if err != nil {
			t.Fatalf("Resolve() error = %v", err)
		}

		if res.RootResolved["react"] != "18.2.5" {
			t.Fatalf("RootResolved[react] = %q, want 18.2.5 (highest in intersection)", res.RootResolved["react"])
		}
		if res.Packages["pkg-a@1.0.0"].PeerDependencies["react"] != "18.2.5" {
			t.Errorf("pkg-a PeerDependencies[react] = %q, want 18.2.5", res.Packages["pkg-a@1.0.0"].PeerDependencies["react"])
		}
		if res.Packages["pkg-b@1.0.0"].PeerDependencies["react"] != "18.2.5" {
			t.Errorf("pkg-b PeerDependencies[react] = %q, want 18.2.5", res.Packages["pkg-b@1.0.0"].PeerDependencies["react"])
		}
		if len(res.PeerWarnings) != 0 {
			t.Errorf("unexpected PeerWarnings: %v", res.PeerWarnings)
		}
	})

	t.Run("all wildcard ranges pick latest", func(t *testing.T) {
		fetcher := newMockFetcher(map[string]*registry.PackageMeta{
			"pkg-a": makePackageMeta("pkg-a", map[string]string{"latest": "1.0.0"},
				makePeerVersionMeta("pkg-a", "1.0.0", nil, nil,
					map[string]string{"util": "*"}, nil),
			),
			"pkg-b": makePackageMeta("pkg-b", map[string]string{"latest": "1.0.0"},
				makePeerVersionMeta("pkg-b", "1.0.0", nil, nil,
					map[string]string{"util": ""}, nil),
			),
			"util": makePackageMeta("util", map[string]string{"latest": "2.1.0"},
				makeVersionMeta("util", "1.0.0", nil, nil),
				makeVersionMeta("util", "2.1.0", nil, nil),
				makeVersionMeta("util", "3.0.0-alpha.1", nil, nil),
			),
		})

		res, err := resolver.Resolve(context.Background(), fetcher, map[string]string{
			"pkg-a": "1.0.0",
			"pkg-b": "1.0.0",
		}, 4)
		if err != nil {
			t.Fatalf("Resolve() error = %v", err)
		}
		if res.RootResolved["util"] != "2.1.0" {
			t.Fatalf("RootResolved[util] = %q, want 2.1.0", res.RootResolved["util"])
		}
		if len(res.PeerWarnings) != 0 {
			t.Errorf("unexpected PeerWarnings: %v", res.PeerWarnings)
		}
	})

	t.Run("intersection with exact version, =v prefix, dist-tag, and wildcard", func(t *testing.T) {
		fetcher := newMockFetcher(map[string]*registry.PackageMeta{
			"p-exact": makePackageMeta("p-exact", map[string]string{"latest": "1.0.0"},
				makePeerVersionMeta("p-exact", "1.0.0", nil, nil, map[string]string{
					"lib-a": "1.2.0",
					"lib-b": "=v2.0.0",
					"lib-c": "next",
					"lib-d": "latest",
				}, nil),
			),
			"p-range": makePackageMeta("p-range", map[string]string{"latest": "1.0.0"},
				makePeerVersionMeta("p-range", "1.0.0", nil, nil, map[string]string{
					"lib-a": "^1.0.0",
					"lib-b": "*",
					"lib-c": ">=2.0.0-0",
					"lib-d": "^1.0.0",
				}, nil),
			),
			"lib-a": makePackageMeta("lib-a", map[string]string{"latest": "1.5.0"},
				makeVersionMeta("lib-a", "1.2.0", nil, nil),
				makeVersionMeta("lib-a", "1.5.0", nil, nil),
			),
			"lib-b": makePackageMeta("lib-b", map[string]string{"latest": "2.1.0"},
				makeVersionMeta("lib-b", "2.0.0", nil, nil),
				makeVersionMeta("lib-b", "2.1.0", nil, nil),
			),
			"lib-c": makePackageMeta("lib-c", map[string]string{"latest": "1.0.0", "next": "2.0.0-rc.1"},
				makeVersionMeta("lib-c", "1.0.0", nil, nil),
				makeVersionMeta("lib-c", "2.0.0-rc.1", nil, nil),
			),
			// lib-d has no dist-tags["latest"] -> falls back to highest stable in intersection.
			"lib-d": makePackageMeta("lib-d", nil,
				makeVersionMeta("lib-d", "1.3.0", nil, nil),
				makeVersionMeta("lib-d", "1.4.0-alpha.1", nil, nil),
				makeVersionMeta("lib-d", "2.0.0", nil, nil),
			),
		})

		res, err := resolver.Resolve(context.Background(), fetcher, map[string]string{
			"p-exact": "1.0.0",
			"p-range": "1.0.0",
		}, 4)
		if err != nil {
			t.Fatalf("Resolve() error = %v", err)
		}

		if res.RootResolved["lib-a"] != "1.2.0" {
			t.Errorf("lib-a = %q, want 1.2.0", res.RootResolved["lib-a"])
		}
		if res.RootResolved["lib-b"] != "2.0.0" {
			t.Errorf("lib-b = %q, want 2.0.0", res.RootResolved["lib-b"])
		}
		if res.RootResolved["lib-c"] != "2.0.0-rc.1" {
			t.Errorf("lib-c = %q, want 2.0.0-rc.1", res.RootResolved["lib-c"])
		}
		if res.RootResolved["lib-d"] != "1.3.0" {
			t.Errorf("lib-d = %q, want 1.3.0", res.RootResolved["lib-d"])
		}
		if len(res.PeerWarnings) != 0 {
			t.Errorf("unexpected PeerWarnings: %v", res.PeerWarnings)
		}
	})

	t.Run("disjoint ranges resolve deterministically by first sorted requester and warn unsatisfied", func(t *testing.T) {
		makeFetcher := func() *mockFetcher {
			return newMockFetcher(map[string]*registry.PackageMeta{
				"alpha-plugin": makePackageMeta("alpha-plugin", map[string]string{"latest": "1.0.0"},
					makePeerVersionMeta("alpha-plugin", "1.0.0", nil, nil,
						map[string]string{"react": "^18.0.0"}, nil),
				),
				"zeta-plugin": makePackageMeta("zeta-plugin", map[string]string{"latest": "1.0.0"},
					makePeerVersionMeta("zeta-plugin", "1.0.0", nil, nil,
						map[string]string{"react": "^19.0.0"}, nil),
				),
				"mid-plugin": makePackageMeta("mid-plugin", map[string]string{"latest": "1.0.0"},
					makePeerVersionMeta("mid-plugin", "1.0.0", nil, nil,
						map[string]string{"react": "^17.0.0"}, nil),
				),
				"react": makePackageMeta("react", map[string]string{"latest": "19.0.0"},
					makeVersionMeta("react", "17.0.2", nil, nil),
					makeVersionMeta("react", "18.3.1", nil, nil),
					makeVersionMeta("react", "19.0.0", nil, nil),
				),
			})
		}

		var baseline *resolver.Result
		for i := range 10 {
			res, err := resolver.Resolve(context.Background(), makeFetcher(), map[string]string{
				"zeta-plugin":  "1.0.0",
				"mid-plugin":   "1.0.0",
				"alpha-plugin": "1.0.0",
			}, 4)
			if err != nil {
				t.Fatalf("run %d: Resolve() error = %v", i, err)
			}

			// alpha-plugin@1.0.0 sorts first -> react@^18.0.0 -> 18.3.1.
			if res.RootResolved["react"] != "18.3.1" {
				t.Fatalf("run %d: RootResolved[react] = %q, want 18.3.1", i, res.RootResolved["react"])
			}

			wantPeerWarnings := []resolver.PeerWarning{
				{
					Requester:        "mid-plugin@1.0.0",
					PeerName:         "react",
					ExpectedRange:    "^17.0.0",
					InstalledVersion: "18.3.1",
				},
				{
					Requester:        "zeta-plugin@1.0.0",
					PeerName:         "react",
					ExpectedRange:    "^19.0.0",
					InstalledVersion: "18.3.1",
				},
			}
			if !reflect.DeepEqual(res.PeerWarnings, wantPeerWarnings) {
				t.Fatalf("run %d: PeerWarnings = %#v, want %#v", i, res.PeerWarnings, wantPeerWarnings)
			}

			// Every requester still records the resolved peer edge.
			for _, key := range []string{"alpha-plugin@1.0.0", "mid-plugin@1.0.0", "zeta-plugin@1.0.0"} {
				if got := res.Packages[key].PeerDependencies["react"]; got != "18.3.1" {
					t.Errorf("run %d: %s PeerDependencies[react] = %q, want 18.3.1", i, key, got)
				}
			}

			if baseline == nil {
				baseline = res
			} else if !reflect.DeepEqual(res, baseline) {
				t.Fatalf("run %d: non-deterministic result\ngot:  %#v\nwant: %#v", i, res, baseline)
			}
		}
	})
}

func TestResolvePeerCyclicAndSelfPeer(t *testing.T) {
	t.Run("mutual cyclic peerDependencies converge deterministically", func(t *testing.T) {
		fetcher := newMockFetcher(map[string]*registry.PackageMeta{
			"peer-a": makePackageMeta("peer-a", map[string]string{"latest": "1.0.0"},
				makePeerVersionMeta("peer-a", "1.0.0", nil, nil,
					map[string]string{"peer-b": "^1.0.0"}, nil),
			),
			"peer-b": makePackageMeta("peer-b", map[string]string{"latest": "1.2.0"},
				makePeerVersionMeta("peer-b", "1.2.0", nil, nil,
					map[string]string{"peer-a": "^1.0.0"}, nil),
			),
		})

		res, err := resolver.Resolve(context.Background(), fetcher, map[string]string{"peer-a": "^1.0.0"}, 4)
		if err != nil {
			t.Fatalf("Resolve() error = %v", err)
		}

		wantRoot := map[string]string{
			"peer-a": "1.0.0",
			"peer-b": "1.2.0",
		}
		if !reflect.DeepEqual(res.RootResolved, wantRoot) {
			t.Fatalf("RootResolved = %v, want %v", res.RootResolved, wantRoot)
		}
		if res.Packages["peer-a@1.0.0"].PeerDependencies["peer-b"] != "1.2.0" {
			t.Errorf("peer-a PeerDependencies = %v, want peer-b=1.2.0", res.Packages["peer-a@1.0.0"].PeerDependencies)
		}
		if res.Packages["peer-b@1.2.0"].PeerDependencies["peer-a"] != "1.0.0" {
			t.Errorf("peer-b PeerDependencies = %v, want peer-a=1.0.0", res.Packages["peer-b@1.2.0"].PeerDependencies)
		}
		if len(res.PeerWarnings) != 0 {
			t.Errorf("unexpected PeerWarnings: %v", res.PeerWarnings)
		}
	})

	t.Run("3-node cyclic peerDependencies with version mismatch converges cleanly", func(t *testing.T) {
		fetcher := newMockFetcher(map[string]*registry.PackageMeta{
			"a": makePackageMeta("a", map[string]string{"latest": "1.0.0"},
				makePeerVersionMeta("a", "1.0.0", nil, nil, map[string]string{"b": "^1.0.0"}, nil),
			),
			"b": makePackageMeta("b", map[string]string{"latest": "1.0.0"},
				makePeerVersionMeta("b", "1.0.0", nil, nil, map[string]string{"c": "^1.0.0"}, nil),
			),
			"c": makePackageMeta("c", map[string]string{"latest": "1.0.0"},
				makePeerVersionMeta("c", "1.0.0", nil, nil, map[string]string{"a": "^2.0.0"}, nil),
			),
		})

		res, err := resolver.Resolve(context.Background(), fetcher, map[string]string{"a": "1.0.0"}, 4)
		if err != nil {
			t.Fatalf("Resolve() error = %v", err)
		}

		wantRoot := map[string]string{"a": "1.0.0", "b": "1.0.0", "c": "1.0.0"}
		if !reflect.DeepEqual(res.RootResolved, wantRoot) {
			t.Fatalf("RootResolved = %v, want %v", res.RootResolved, wantRoot)
		}
		wantWarnings := []resolver.PeerWarning{{
			Requester:        "c@1.0.0",
			PeerName:         "a",
			ExpectedRange:    "^2.0.0",
			InstalledVersion: "1.0.0",
		}}
		if !reflect.DeepEqual(res.PeerWarnings, wantWarnings) {
			t.Fatalf("PeerWarnings = %#v, want %#v", res.PeerWarnings, wantWarnings)
		}
	})

	t.Run("self-peer satisfied immediately by own version", func(t *testing.T) {
		fetcher := newMockFetcher(map[string]*registry.PackageMeta{
			"selfie": makePackageMeta("selfie", map[string]string{"latest": "2.0.0"},
				makePeerVersionMeta("selfie", "1.2.3", nil, nil,
					map[string]string{"selfie": "^1.0.0"}, nil),
				makeVersionMeta("selfie", "2.0.0", nil, nil),
			),
		})

		res, err := resolver.Resolve(context.Background(), fetcher, map[string]string{"selfie": "1.2.3"}, 4)
		if err != nil {
			t.Fatalf("Resolve() error = %v", err)
		}

		if res.RootResolved["selfie"] != "1.2.3" {
			t.Fatalf("RootResolved[selfie] = %q, want 1.2.3", res.RootResolved["selfie"])
		}
		if res.Packages["selfie@1.2.3"].PeerDependencies["selfie"] != "1.2.3" {
			t.Errorf("selfie@1.2.3 PeerDependencies = %v, want {selfie: 1.2.3}", res.Packages["selfie@1.2.3"].PeerDependencies)
		}
		if len(res.PeerWarnings) != 0 {
			t.Errorf("unexpected PeerWarnings: %v", res.PeerWarnings)
		}
		if fetcher.count("selfie") != 1 {
			t.Errorf("selfie fetched %d times, want 1", fetcher.count("selfie"))
		}
	})
}

func TestResolvePeerOptionalPackageBehavior(t *testing.T) {
	t.Run("optional package never auto-installs missing peer and emits no warning", func(t *testing.T) {
		macOpt := makePlatformVersionMeta(
			"fsevents-plugin", "1.0.0",
			nil, nil, nil,
			[]string{"darwin"}, []string{"arm64"}, nil,
		)
		macOpt.PeerDependencies = map[string]string{
			"macos-peer": "^1.0.0",
		}

		fetcher := newMockFetcher(map[string]*registry.PackageMeta{
			"watcher": makePackageMeta("watcher", map[string]string{"latest": "1.0.0"},
				makePeerVersionMeta("watcher", "1.0.0", nil, map[string]string{"fsevents-plugin": "^1.0.0"}, nil, nil),
			),
			"fsevents-plugin": makePackageMeta("fsevents-plugin", map[string]string{"latest": "1.0.0"}, macOpt),
			"macos-peer": makePackageMeta("macos-peer", map[string]string{"latest": "1.0.0"},
				makeVersionMeta("macos-peer", "1.0.0", nil, nil),
			),
		})

		res, err := resolver.Resolve(context.Background(), fetcher, map[string]string{"watcher": "1.0.0"}, 4)
		if err != nil {
			t.Fatalf("Resolve() error = %v", err)
		}

		if !res.Packages["fsevents-plugin@1.0.0"].Optional {
			t.Fatalf("expected fsevents-plugin@1.0.0 to be Optional=true")
		}
		if _, exists := res.RootResolved["macos-peer"]; exists {
			t.Fatalf("optional package must not auto-install macos-peer, RootResolved=%v", res.RootResolved)
		}
		if _, exists := res.Packages["macos-peer@1.0.0"]; exists {
			t.Fatalf("optional package must not add macos-peer to Packages")
		}
		if fetcher.count("macos-peer") != 0 {
			t.Errorf("macos-peer fetched %d times, want 0", fetcher.count("macos-peer"))
		}
		if len(res.Packages["fsevents-plugin@1.0.0"].PeerDependencies) != 0 {
			t.Errorf("fsevents-plugin PeerDependencies = %v, want empty", res.Packages["fsevents-plugin@1.0.0"].PeerDependencies)
		}
		if len(res.PeerWarnings) != 0 || len(res.Warnings) != 0 {
			t.Errorf("unexpected warnings: PeerWarnings=%v Warnings=%v", res.PeerWarnings, res.Warnings)
		}
	})

	t.Run("optional package links existing peer without warning even if incompatible", func(t *testing.T) {
		optPlugin := makePeerVersionMeta(
			"opt-plugin", "1.0.0",
			nil, nil,
			map[string]string{
				"react":        "^17.0.0", // incompatible with installed 18.3.1
				"missing-peer": "^1.0.0",  // missing -> must not auto-install
			},
			nil,
		)

		fetcher := newMockFetcher(map[string]*registry.PackageMeta{
			"opt-plugin": makePackageMeta("opt-plugin", map[string]string{"latest": "1.0.0"}, optPlugin),
			"react": makePackageMeta("react", map[string]string{"latest": "18.3.1"},
				makeVersionMeta("react", "18.3.1", nil, nil),
			),
			"missing-peer": makePackageMeta("missing-peer", map[string]string{"latest": "1.0.0"},
				makeVersionMeta("missing-peer", "1.0.0", nil, nil),
			),
		})

		res, err := resolver.ResolveGraph(context.Background(), fetcher, resolver.RootDeps{
			Required: map[string]string{"react": "18.3.1"},
			Optional: map[string]string{"opt-plugin": "1.0.0"},
		}, 4)
		if err != nil {
			t.Fatalf("ResolveGraph() error = %v", err)
		}

		pkg := res.Packages["opt-plugin@1.0.0"]
		if !pkg.Optional {
			t.Fatalf("expected opt-plugin@1.0.0 to be Optional=true")
		}
		if !reflect.DeepEqual(pkg.PeerDependencies, map[string]string{"react": "18.3.1"}) {
			t.Errorf("opt-plugin PeerDependencies = %v, want {react: 18.3.1}", pkg.PeerDependencies)
		}
		if _, exists := res.RootResolved["missing-peer"]; exists {
			t.Errorf("optional package must not auto-install missing-peer")
		}
		if len(res.PeerWarnings) != 0 || len(res.Warnings) != 0 {
			t.Errorf("optional package must not emit peer warnings, got PeerWarnings=%v Warnings=%v", res.PeerWarnings, res.Warnings)
		}
	})

	t.Run("required package does not bind to optional-only transitive candidate", func(t *testing.T) {
		// opt-host (optional) depends on shared@1.0.0 (optional-only in graph).
		// req-plugin (required) declares peer shared@^2.0.0.
		// req-plugin must NOT bind to optional-only shared@1.0.0; it should auto-install shared@2.0.0.
		fetcher := newMockFetcher(map[string]*registry.PackageMeta{
			"opt-host": makePackageMeta("opt-host", map[string]string{"latest": "1.0.0"},
				makeVersionMeta("opt-host", "1.0.0", map[string]string{"shared": "1.0.0"}, nil),
			),
			"req-plugin": makePackageMeta("req-plugin", map[string]string{"latest": "1.0.0"},
				makePeerVersionMeta("req-plugin", "1.0.0", nil, nil,
					map[string]string{"shared": "^2.0.0"}, nil),
			),
			"shared": makePackageMeta("shared", map[string]string{"latest": "2.0.0"},
				makeVersionMeta("shared", "1.0.0", nil, nil),
				makeVersionMeta("shared", "2.0.0", nil, nil),
			),
		})

		res, err := resolver.ResolveGraph(context.Background(), fetcher, resolver.RootDeps{
			Required: map[string]string{"req-plugin": "1.0.0"},
			Optional: map[string]string{"opt-host": "1.0.0"},
		}, 4)
		if err != nil {
			t.Fatalf("ResolveGraph() error = %v", err)
		}

		if res.RootResolved["shared"] != "2.0.0" {
			t.Fatalf("RootResolved[shared] = %q, want 2.0.0", res.RootResolved["shared"])
		}
		if res.Packages["req-plugin@1.0.0"].PeerDependencies["shared"] != "2.0.0" {
			t.Errorf("req-plugin PeerDependencies[shared] = %q, want 2.0.0", res.Packages["req-plugin@1.0.0"].PeerDependencies["shared"])
		}
		if res.Packages["shared@2.0.0"].Optional {
			t.Errorf("shared@2.0.0 should be Optional=false")
		}
		if !res.Packages["shared@1.0.0"].Optional {
			t.Errorf("shared@1.0.0 should remain Optional=true")
		}
		if len(res.PeerWarnings) != 0 {
			t.Errorf("unexpected PeerWarnings: %v", res.PeerWarnings)
		}
	})

	t.Run("optional package links existing optional-only transitive candidate", func(t *testing.T) {
		fetcher := newMockFetcher(map[string]*registry.PackageMeta{
			"opt-host": makePackageMeta("opt-host", map[string]string{"latest": "1.0.0"},
				makePeerVersionMeta("opt-host", "1.0.0", nil, map[string]string{"opt-helper": "1.0.0"}, nil, nil),
			),
			"opt-plugin": makePackageMeta("opt-plugin", map[string]string{"latest": "1.0.0"},
				makePeerVersionMeta("opt-plugin", "1.0.0", nil, nil, map[string]string{"opt-helper": "^1.0.0"}, nil),
			),
			"opt-helper": makePackageMeta("opt-helper", map[string]string{"latest": "1.0.0"},
				makeVersionMeta("opt-helper", "1.0.0", nil, nil),
			),
		})

		res, err := resolver.ResolveGraph(context.Background(), fetcher, resolver.RootDeps{
			Optional: map[string]string{
				"opt-host":   "1.0.0",
				"opt-plugin": "1.0.0",
			},
		}, 4)
		if err != nil {
			t.Fatalf("ResolveGraph() error = %v", err)
		}

		if got := res.Packages["opt-plugin@1.0.0"].PeerDependencies["opt-helper"]; got != "1.0.0" {
			t.Fatalf("opt-plugin PeerDependencies[opt-helper] = %q, want 1.0.0", got)
		}
		if !res.Packages["opt-helper@1.0.0"].Optional {
			t.Errorf("opt-helper@1.0.0 should remain Optional=true")
		}
		if len(res.PeerWarnings) != 0 {
			t.Errorf("unexpected PeerWarnings: %v", res.PeerWarnings)
		}
	})
}

func TestResolvePeerUnresolvable404AndUnmatchableRange(t *testing.T) {
	t.Run("404 missing peer warns and converges cleanly alongside valid peers", func(t *testing.T) {
		fetcher := newMockFetcher(map[string]*registry.PackageMeta{
			"plugin": makePackageMeta("plugin", map[string]string{"latest": "1.0.0"},
				makePeerVersionMeta("plugin", "1.0.0", nil, nil, map[string]string{
					"ghost-peer": "^1.0.0",
					"real-peer":  "^1.0.0",
				}, nil),
			),
			"real-peer": makePackageMeta("real-peer", map[string]string{"latest": "1.2.0"},
				makeVersionMeta("real-peer", "1.2.0", nil, nil),
			),
		})

		res, err := resolver.Resolve(context.Background(), fetcher, map[string]string{"plugin": "1.0.0"}, 4)
		if err != nil {
			t.Fatalf("Resolve() error = %v", err)
		}

		if res.RootResolved["real-peer"] != "1.2.0" {
			t.Fatalf("RootResolved[real-peer] = %q, want 1.2.0", res.RootResolved["real-peer"])
		}
		if _, exists := res.RootResolved["ghost-peer"]; exists {
			t.Fatalf("ghost-peer should not be in RootResolved")
		}
		if fetcher.count("ghost-peer") != 1 {
			t.Errorf("ghost-peer fetched %d times, want 1 (cached + tracked unresolvable)", fetcher.count("ghost-peer"))
		}

		wantWarnings := []resolver.PeerWarning{{
			Requester:        "plugin@1.0.0",
			PeerName:         "ghost-peer",
			ExpectedRange:    "^1.0.0",
			InstalledVersion: "",
		}}
		if !reflect.DeepEqual(res.PeerWarnings, wantWarnings) {
			t.Fatalf("PeerWarnings = %#v, want %#v", res.PeerWarnings, wantWarnings)
		}
		wantLine := "warning: unmet peer dependency: plugin@1.0.0 expects ghost-peer@^1.0.0, but none is installed"
		if !slices.Contains(res.Warnings, wantLine) {
			t.Fatalf("Warnings = %v, want %q", res.Warnings, wantLine)
		}
	})

	t.Run("unmatchable range in earlier iteration does not block valid later requester", func(t *testing.T) {
		// Iteration 1:
		//   plugin-a@1.0.0 requests peer-x@^99.0.0 (unmatchable; peer-x only has 1.0.0)
		//   and bridge@^1.0.0 (valid, resolved in iter 1).
		// Iteration 2:
		//   bridge@1.0.0 requests peer-x@^1.0.0 (valid later requester!).
		//   Must NOT be blocked by plugin-a's earlier unmatched range for peer-x@^99.0.0.
		// Iteration 3:
		//   peer-x@1.0.0 is now in RootResolved, so plugin-a links peer-x@1.0.0 and
		//   emits PeerWarning with InstalledVersion="1.0.0", while bridge is satisfied.
		fetcher := newMockFetcher(map[string]*registry.PackageMeta{
			"plugin-a": makePackageMeta("plugin-a", map[string]string{"latest": "1.0.0"},
				makePeerVersionMeta("plugin-a", "1.0.0", nil, nil, map[string]string{
					"peer-x": "^99.0.0",
					"bridge": "^1.0.0",
				}, nil),
			),
			"bridge": makePackageMeta("bridge", map[string]string{"latest": "1.0.0"},
				makePeerVersionMeta("bridge", "1.0.0", nil, nil, map[string]string{
					"peer-x": "^1.0.0",
				}, nil),
			),
			"peer-x": makePackageMeta("peer-x", map[string]string{"latest": "1.0.0"},
				makeVersionMeta("peer-x", "1.0.0", nil, nil),
			),
		})

		res, err := resolver.Resolve(context.Background(), fetcher, map[string]string{"plugin-a": "1.0.0"}, 4)
		if err != nil {
			t.Fatalf("Resolve() error = %v", err)
		}

		if res.RootResolved["peer-x"] != "1.0.0" {
			t.Fatalf("RootResolved[peer-x] = %q, want 1.0.0 (valid later requester must succeed)", res.RootResolved["peer-x"])
		}
		if res.RootResolved["bridge"] != "1.0.0" {
			t.Fatalf("RootResolved[bridge] = %q, want 1.0.0", res.RootResolved["bridge"])
		}
		if res.Packages["bridge@1.0.0"].PeerDependencies["peer-x"] != "1.0.0" {
			t.Errorf("bridge@1.0.0 PeerDependencies[peer-x] = %q, want 1.0.0", res.Packages["bridge@1.0.0"].PeerDependencies["peer-x"])
		}
		if res.Packages["plugin-a@1.0.0"].PeerDependencies["peer-x"] != "1.0.0" {
			t.Errorf("plugin-a@1.0.0 PeerDependencies[peer-x] = %q, want 1.0.0", res.Packages["plugin-a@1.0.0"].PeerDependencies["peer-x"])
		}

		wantWarnings := []resolver.PeerWarning{{
			Requester:        "plugin-a@1.0.0",
			PeerName:         "peer-x",
			ExpectedRange:    "^99.0.0",
			InstalledVersion: "1.0.0",
		}}
		if !reflect.DeepEqual(res.PeerWarnings, wantWarnings) {
			t.Fatalf("PeerWarnings = %#v, want %#v", res.PeerWarnings, wantWarnings)
		}
	})

	t.Run("unmatchable range in same iteration does not block valid second requester", func(t *testing.T) {
		fetcher := newMockFetcher(map[string]*registry.PackageMeta{
			"a-bad": makePackageMeta("a-bad", map[string]string{"latest": "1.0.0"},
				makePeerVersionMeta("a-bad", "1.0.0", nil, nil,
					map[string]string{"peer-x": "^99.0.0"}, nil),
			),
			"b-good": makePackageMeta("b-good", map[string]string{"latest": "1.0.0"},
				makePeerVersionMeta("b-good", "1.0.0", nil, nil,
					map[string]string{"peer-x": "^1.0.0"}, nil),
			),
			"peer-x": makePackageMeta("peer-x", map[string]string{"latest": "1.0.0"},
				makeVersionMeta("peer-x", "1.0.0", nil, nil),
			),
		})

		res, err := resolver.Resolve(context.Background(), fetcher, map[string]string{
			"a-bad":  "1.0.0",
			"b-good": "1.0.0",
		}, 4)
		if err != nil {
			t.Fatalf("Resolve() error = %v", err)
		}

		if res.RootResolved["peer-x"] != "1.0.0" {
			t.Fatalf("RootResolved[peer-x] = %q, want 1.0.0", res.RootResolved["peer-x"])
		}
		wantWarnings := []resolver.PeerWarning{{
			Requester:        "a-bad@1.0.0",
			PeerName:         "peer-x",
			ExpectedRange:    "^99.0.0",
			InstalledVersion: "1.0.0",
		}}
		if !reflect.DeepEqual(res.PeerWarnings, wantWarnings) {
			t.Fatalf("PeerWarnings = %#v, want %#v", res.PeerWarnings, wantWarnings)
		}
	})

	t.Run("all requesters unmatchable converges cleanly with empty installed version warning", func(t *testing.T) {
		fetcher := newMockFetcher(map[string]*registry.PackageMeta{
			"plugin": makePackageMeta("plugin", map[string]string{"latest": "1.0.0"},
				makePeerVersionMeta("plugin", "1.0.0", nil, nil,
					map[string]string{"peer-x": "^99.0.0"}, nil),
			),
			"peer-x": makePackageMeta("peer-x", map[string]string{"latest": "1.0.0"},
				makeVersionMeta("peer-x", "1.0.0", nil, nil),
			),
		})

		res, err := resolver.Resolve(context.Background(), fetcher, map[string]string{"plugin": "1.0.0"}, 4)
		if err != nil {
			t.Fatalf("Resolve() error = %v", err)
		}

		if _, exists := res.RootResolved["peer-x"]; exists {
			t.Fatalf("peer-x should not be installed when range is unmatchable")
		}
		wantWarnings := []resolver.PeerWarning{{
			Requester:        "plugin@1.0.0",
			PeerName:         "peer-x",
			ExpectedRange:    "^99.0.0",
			InstalledVersion: "",
		}}
		if !reflect.DeepEqual(res.PeerWarnings, wantWarnings) {
			t.Fatalf("PeerWarnings = %#v, want %#v", res.PeerWarnings, wantWarnings)
		}
	})

	t.Run("non-404 network error during peer fetch returns error", func(t *testing.T) {
		netErr := errors.New("registry 503 unavailable")
		fetcher := newMockFetcher(map[string]*registry.PackageMeta{
			"plugin": makePackageMeta("plugin", map[string]string{"latest": "1.0.0"},
				makePeerVersionMeta("plugin", "1.0.0", nil, nil,
					map[string]string{"peer-x": "^1.0.0"}, nil),
			),
		})
		fetcher.errs["peer-x"] = netErr

		_, err := resolver.Resolve(context.Background(), fetcher, map[string]string{"plugin": "1.0.0"}, 4)
		if !errors.Is(err, netErr) {
			t.Fatalf("Resolve() error = %v, want wrapped %v", err, netErr)
		}
	})

	t.Run("dist-tag peer range satisfaction check", func(t *testing.T) {
		fetcher := newMockFetcher(map[string]*registry.PackageMeta{
			"plugin-ok": makePackageMeta("plugin-ok", map[string]string{"latest": "1.0.0"},
				makePeerVersionMeta("plugin-ok", "1.0.0", nil, nil,
					map[string]string{"framework": "next"}, nil),
			),
			"plugin-warn": makePackageMeta("plugin-warn", map[string]string{"latest": "1.0.0"},
				makePeerVersionMeta("plugin-warn", "1.0.0", nil, nil,
					map[string]string{"framework": "latest"}, nil),
			),
			"framework": makePackageMeta("framework", map[string]string{
				"latest": "1.0.0",
				"next":   "2.0.0-beta.1",
			},
				makeVersionMeta("framework", "1.0.0", nil, nil),
				makeVersionMeta("framework", "2.0.0-beta.1", nil, nil),
			),
		})

		res, err := resolver.Resolve(context.Background(), fetcher, map[string]string{
			"framework":   "2.0.0-beta.1",
			"plugin-ok":   "1.0.0",
			"plugin-warn": "1.0.0",
		}, 4)
		if err != nil {
			t.Fatalf("Resolve() error = %v", err)
		}

		wantWarnings := []resolver.PeerWarning{{
			Requester:        "plugin-warn@1.0.0",
			PeerName:         "framework",
			ExpectedRange:    "latest",
			InstalledVersion: "2.0.0-beta.1",
		}}
		if !reflect.DeepEqual(res.PeerWarnings, wantWarnings) {
			t.Fatalf("PeerWarnings = %#v, want %#v", res.PeerWarnings, wantWarnings)
		}
	})
}

func TestMatchVersionWithOptions(t *testing.T) {
	stableAndPrerelease := makePackageMeta("lodash", map[string]string{
		"latest": "4.17.21",
		"next":   "5.0.0-alpha.1",
	},
		makeVersionMeta("lodash", "4.17.19", nil, nil),
		makeVersionMeta("lodash", "4.17.20", nil, nil),
		makeVersionMeta("lodash", "4.17.21", nil, nil),
		makeVersionMeta("lodash", "5.0.0-alpha.1", nil, nil),
	)

	prereleaseOnly := makePackageMeta("pre-only", map[string]string{
		"latest": "1.0.0-alpha.1",
	},
		makeVersionMeta("pre-only", "1.0.0-alpha.1", nil, nil),
		makeVersionMeta("pre-only", "1.0.0-alpha.2", nil, nil),
	)

	tests := []struct {
		name        string
		versionRng  string
		meta        *registry.PackageMeta
		preferred   string
		avoidRanges []string
		wantVersion string
		wantErr     error
	}{
		{
			name:        "range: safe-preferred preserved over higher safe version",
			versionRng:  "^4.17.0",
			meta:        stableAndPrerelease,
			preferred:   "4.17.20",
			avoidRanges: []string{"<4.17.20"},
			wantVersion: "4.17.20",
		},
		{
			name:        "range: safe-best chosen when preferred is vulnerable",
			versionRng:  "^4.17.0",
			meta:        stableAndPrerelease,
			preferred:   "4.17.20",
			avoidRanges: []string{"<4.17.21"},
			wantVersion: "4.17.21",
		},
		{
			name:        "range: safe-best chosen when preferred is out of range",
			versionRng:  "~4.17.19",
			meta:        stableAndPrerelease,
			preferred:   "4.17.21",
			avoidRanges: []string{"<4.17.20"},
			wantVersion: "4.17.21", // ~4.17.19 matches >=4.17.19 <4.18.0
		},
		{
			name:        "range: unsafe-preferred chosen when all matching versions are vulnerable",
			versionRng:  "^4.17.0",
			meta:        stableAndPrerelease,
			preferred:   "4.17.20",
			avoidRanges: []string{"<5.0.0"},
			wantVersion: "4.17.20",
		},
		{
			name:        "range: unsafe-best fallback when all matching versions vulnerable and no preferred",
			versionRng:  "^4.17.0",
			meta:        stableAndPrerelease,
			preferred:   "",
			avoidRanges: []string{"<5.0.0"},
			wantVersion: "4.17.21",
		},
		{
			name:        "range: multiple avoid ranges skip all vulnerable versions",
			versionRng:  "^4.17.0",
			meta:        stableAndPrerelease,
			preferred:   "4.17.21",
			avoidRanges: []string{"<=4.17.19", ">=4.17.21"},
			wantVersion: "4.17.20",
		},
		{
			name:        "range: invalid avoid range ignored safely",
			versionRng:  "^4.17.0",
			meta:        stableAndPrerelease,
			preferred:   "",
			avoidRanges: []string{"not-a-valid-range", "<4.17.21"},
			wantVersion: "4.17.21",
		},
		{
			name:        "wildcard empty: safe-preferred preserved",
			versionRng:  "",
			meta:        stableAndPrerelease,
			preferred:   "4.17.20",
			avoidRanges: []string{"<4.17.20"},
			wantVersion: "4.17.20",
		},
		{
			name:        "wildcard star: skips vulnerable latest and picks highest safe stable",
			versionRng:  "*",
			meta:        stableAndPrerelease,
			preferred:   "4.17.21",
			avoidRanges: []string{">=4.17.21"},
			wantVersion: "4.17.20",
		},
		{
			name:        "wildcard latest: does NOT jump to prerelease when all stable versions are vulnerable (unsafe-preferred fallback)",
			versionRng:  "latest",
			meta:        stableAndPrerelease,
			preferred:   "4.17.20",
			avoidRanges: []string{"<5.0.0-0"},
			wantVersion: "4.17.20",
		},
		{
			name:        "wildcard empty: does NOT jump to prerelease when all stable versions are vulnerable (unsafe-best fallback)",
			versionRng:  "",
			meta:        stableAndPrerelease,
			preferred:   "",
			avoidRanges: []string{"<5.0.0-0"},
			wantVersion: "4.17.21",
		},
		{
			name:        "wildcard empty: selects safe prerelease when NO stable versions exist",
			versionRng:  "",
			meta:        prereleaseOnly,
			preferred:   "1.0.0-alpha.1",
			avoidRanges: []string{"<=1.0.0-alpha.1"},
			wantVersion: "1.0.0-alpha.2",
		},
		{
			name:        "explicit dist-tag returned verbatim",
			versionRng:  "next",
			meta:        stableAndPrerelease,
			preferred:   "4.17.20",
			avoidRanges: []string{">=5.0.0-0"},
			wantVersion: "5.0.0-alpha.1",
		},
		{
			name:        "exact version returned verbatim",
			versionRng:  "4.17.19",
			meta:        stableAndPrerelease,
			preferred:   "4.17.20",
			avoidRanges: []string{"<4.17.21"},
			wantVersion: "4.17.19",
		},
		{
			name:        "missing preferred falls back to safe-best",
			versionRng:  "^4.17.0",
			meta:        stableAndPrerelease,
			preferred:   "4.17.99",
			avoidRanges: []string{"<4.17.21"},
			wantVersion: "4.17.21",
		},
		{
			name:       "nil metadata errors",
			versionRng: "^1.0.0",
			meta:       nil,
			wantErr:    errors.New("package metadata is nil"),
		},
		{
			name:       "empty versions returns ErrVersionNotFound",
			versionRng: "^1.0.0",
			meta:       makePackageMeta("empty", nil),
			wantErr:    resolver.ErrVersionNotFound,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := resolver.MatchVersionWithOptions(tc.versionRng, tc.meta, tc.preferred, tc.avoidRanges)
			if tc.wantErr != nil {
				if err == nil {
					t.Fatalf("MatchVersionWithOptions() err = nil, want %v", tc.wantErr)
				}
				if errors.Is(tc.wantErr, resolver.ErrVersionNotFound) && !errors.Is(err, resolver.ErrVersionNotFound) {
					t.Fatalf("MatchVersionWithOptions() err = %v, want ErrVersionNotFound", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("MatchVersionWithOptions() unexpected error = %v", err)
			}
			if got.Version != tc.wantVersion {
				t.Fatalf("MatchVersionWithOptions() version = %q, want %q", got.Version, tc.wantVersion)
			}
		})
	}
}

func TestResolveGraphWithOptionsPreferredAndAvoidRanges(t *testing.T) {
	t.Run("partial update pins preferred packages while upgrading unpinned", func(t *testing.T) {
		fetcher := newMockFetcher(map[string]*registry.PackageMeta{
			"foo": makePackageMeta("foo", map[string]string{"latest": "1.2.0"},
				makeVersionMeta("foo", "1.0.0", nil, nil),
				makeVersionMeta("foo", "1.2.0", nil, nil),
			),
			"bar": makePackageMeta("bar", map[string]string{"latest": "2.3.0"},
				makeVersionMeta("bar", "2.1.0", nil, nil),
				makeVersionMeta("bar", "2.3.0", nil, nil),
			),
		})

		res, err := resolver.ResolveGraphWithOptions(
			context.Background(),
			fetcher,
			resolver.RootDeps{
				Required: map[string]string{
					"foo": "^1.0.0",
					"bar": "^2.0.0",
				},
			},
			4,
			resolver.ResolveOptions{
				Preferred: map[string]string{
					"bar": "2.1.0",
				},
			},
		)
		if err != nil {
			t.Fatalf("ResolveGraphWithOptions() error = %v", err)
		}

		wantRoot := map[string]string{
			"foo": "1.2.0",
			"bar": "2.1.0",
		}
		if !reflect.DeepEqual(res.RootResolved, wantRoot) {
			t.Fatalf("RootResolved = %v, want %v", res.RootResolved, wantRoot)
		}
	})

	t.Run("audit fix avoids vulnerable versions across direct, transitive, root peer, and multi-requester peer", func(t *testing.T) {
		fetcher := newMockFetcher(map[string]*registry.PackageMeta{
			"app": makePackageMeta("app", map[string]string{"latest": "1.0.0"},
				makeVersionMeta("app", "1.0.0", map[string]string{"sub": "^1.0.0"}, nil),
			),
			"sub": makePackageMeta("sub", map[string]string{"latest": "1.2.0"},
				makeVersionMeta("sub", "1.0.0", nil, nil), // vulnerable
				makeVersionMeta("sub", "1.1.0", nil, nil), // safe
				makeVersionMeta("sub", "1.2.0", nil, nil), // vulnerable
			),
			"unfixable": makePackageMeta("unfixable", map[string]string{"latest": "1.2.0"},
				makeVersionMeta("unfixable", "1.0.0", nil, nil), // all ^1.0.0 vulnerable
				makeVersionMeta("unfixable", "1.2.0", nil, nil),
			),
			"plugin-a": makePackageMeta("plugin-a", map[string]string{"latest": "1.0.0"},
				makePeerVersionMeta("plugin-a", "1.0.0", nil, nil,
					map[string]string{"shared-peer": "^2.0.0"}, nil),
			),
			"plugin-b": makePackageMeta("plugin-b", map[string]string{"latest": "1.0.0"},
				makePeerVersionMeta("plugin-b", "1.0.0", nil, nil,
					map[string]string{"shared-peer": ">=2.0.0 <2.5.0"}, nil),
			),
			"shared-peer": makePackageMeta("shared-peer", map[string]string{"latest": "2.4.0"},
				makeVersionMeta("shared-peer", "2.1.0", nil, nil), // vulnerable preferred
				makeVersionMeta("shared-peer", "2.2.0", nil, nil), // safe
				makeVersionMeta("shared-peer", "2.4.0", nil, nil), // vulnerable highest
			),
			"root-peer": makePackageMeta("root-peer", map[string]string{"latest": "3.1.0"},
				makeVersionMeta("root-peer", "3.0.0", nil, nil), // safe preferred
				makeVersionMeta("root-peer", "3.1.0", nil, nil),
			),
		})

		res, err := resolver.ResolveGraphWithOptions(
			context.Background(),
			fetcher,
			resolver.RootDeps{
				Required: map[string]string{
					"app":       "^1.0.0",
					"unfixable": "^1.0.0",
					"plugin-a":  "^1.0.0",
					"plugin-b":  "^1.0.0",
				},
				Peer: map[string]string{
					"root-peer": "^3.0.0",
				},
			},
			4,
			resolver.ResolveOptions{
				Preferred: map[string]string{
					"sub":         "1.0.0", // vulnerable -> should move to 1.1.0
					"unfixable":   "1.0.0", // all ^1.0.0 vulnerable -> unsafe-preferred keeps 1.0.0
					"shared-peer": "2.1.0", // vulnerable -> intersection safe-best chooses 2.2.0
					"root-peer":   "3.0.0", // safe -> preserved at 3.0.0
				},
				AvoidRanges: map[string][]string{
					"sub":         {"<=1.0.0", ">=1.2.0"},
					"unfixable":   {"<2.0.0"},
					"shared-peer": {"<=2.1.0", ">=2.4.0"},
				},
			},
		)
		if err != nil {
			t.Fatalf("ResolveGraphWithOptions() error = %v", err)
		}

		if got := res.Packages["app@1.0.0"].Dependencies["sub"]; got != "1.1.0" {
			t.Errorf("transitive sub = %q, want 1.1.0 (safe)", got)
		}
		if got := res.RootResolved["unfixable"]; got != "1.0.0" {
			t.Errorf("unfixable = %q, want 1.0.0 (unsafe-preferred fallback)", got)
		}
		if got := res.RootResolved["shared-peer"]; got != "2.2.0" {
			t.Errorf("shared-peer = %q, want 2.2.0 (safe-best in intersection)", got)
		}
		if got := res.RootResolved["root-peer"]; got != "3.0.0" {
			t.Errorf("root-peer = %q, want 3.0.0 (safe-preferred preserved)", got)
		}
		if len(res.PeerWarnings) != 0 {
			t.Errorf("unexpected PeerWarnings: %v", res.PeerWarnings)
		}
	})

	t.Run("peer intersection fallback order: safe-preferred and unsafe-preferred", func(t *testing.T) {
		makeFetcher := func() *mockFetcher {
			return newMockFetcher(map[string]*registry.PackageMeta{
				"p1": makePackageMeta("p1", map[string]string{"latest": "1.0.0"},
					makePeerVersionMeta("p1", "1.0.0", nil, nil, map[string]string{"core": "^1.0.0"}, nil),
				),
				"p2": makePackageMeta("p2", map[string]string{"latest": "1.0.0"},
					makePeerVersionMeta("p2", "1.0.0", nil, nil, map[string]string{"core": ">=1.1.0"}, nil),
				),
				"core": makePackageMeta("core", map[string]string{"latest": "1.3.0"},
					makeVersionMeta("core", "1.1.0", nil, nil),
					makeVersionMeta("core", "1.2.0", nil, nil),
					makeVersionMeta("core", "1.3.0", nil, nil),
				),
			})
		}

		// Safe-preferred (1.1.0) preserved over higher safe (1.3.0).
		res1, err := resolver.ResolveGraphWithOptions(context.Background(), makeFetcher(), resolver.RootDeps{
			Required: map[string]string{"p1": "1.0.0", "p2": "1.0.0"},
		}, 4, resolver.ResolveOptions{
			Preferred:   map[string]string{"core": "1.1.0"},
			AvoidRanges: map[string][]string{"core": {"<1.1.0"}},
		})
		if err != nil {
			t.Fatalf("safe-preferred error = %v", err)
		}
		if res1.RootResolved["core"] != "1.1.0" {
			t.Fatalf("safe-preferred core = %q, want 1.1.0", res1.RootResolved["core"])
		}

		// All intersection versions vulnerable -> unsafe-preferred (1.2.0) preserved over 1.3.0.
		res2, err := resolver.ResolveGraphWithOptions(context.Background(), makeFetcher(), resolver.RootDeps{
			Required: map[string]string{"p1": "1.0.0", "p2": "1.0.0"},
		}, 4, resolver.ResolveOptions{
			Preferred:   map[string]string{"core": "1.2.0"},
			AvoidRanges: map[string][]string{"core": {"<2.0.0"}},
		})
		if err != nil {
			t.Fatalf("unsafe-preferred error = %v", err)
		}
		if res2.RootResolved["core"] != "1.2.0" {
			t.Fatalf("unsafe-preferred core = %q, want 1.2.0", res2.RootResolved["core"])
		}
	})
}

func TestResolvePeerContextCancellation(t *testing.T) {
	t.Run("cancelled before start", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		fetcher := newMockFetcher(map[string]*registry.PackageMeta{
			"a": makePackageMeta("a", map[string]string{"latest": "1.0.0"},
				makeVersionMeta("a", "1.0.0", nil, nil),
			),
		})
		_, err := resolver.ResolveGraphWithOptions(ctx, fetcher, resolver.RootDeps{
			Peer: map[string]string{"a": "^1.0.0"},
		}, 4, resolver.ResolveOptions{})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("error = %v, want context.Canceled", err)
		}
	})

	t.Run("cancelled during root peer metadata fetch", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		fetcher := newMockFetcher(map[string]*registry.PackageMeta{
			"root-peer": makePackageMeta("root-peer", map[string]string{"latest": "1.0.0"},
				makeVersionMeta("root-peer", "1.0.0", nil, nil),
			),
		})
		fetcher.onFetch = func(fetchCtx context.Context, pkgName string) error {
			if pkgName == "root-peer" {
				cancel()
				return fetchCtx.Err()
			}
			return nil
		}

		_, err := resolver.ResolveGraph(ctx, fetcher, resolver.RootDeps{
			Peer: map[string]string{"root-peer": "^1.0.0"},
		}, 4)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("error = %v, want context.Canceled", err)
		}
	})

	t.Run("cancelled during package peer metadata fetch", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		fetcher := newMockFetcher(map[string]*registry.PackageMeta{
			"plugin": makePackageMeta("plugin", map[string]string{"latest": "1.0.0"},
				makePeerVersionMeta("plugin", "1.0.0", nil, nil,
					map[string]string{"peer-a": "^1.0.0"}, nil),
			),
			"peer-a": makePackageMeta("peer-a", map[string]string{"latest": "1.0.0"},
				makeVersionMeta("peer-a", "1.0.0", nil, nil),
			),
		})
		fetcher.onFetch = func(fetchCtx context.Context, pkgName string) error {
			if pkgName == "peer-a" {
				cancel()
				return fetchCtx.Err()
			}
			return nil
		}

		_, err := resolver.Resolve(ctx, fetcher, map[string]string{"plugin": "1.0.0"}, 4)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("error = %v, want context.Canceled", err)
		}
	})

	t.Run("cancelled during dist-tag peer satisfaction metadata fetch", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		// Use mockFullFetcher so exact optional root dep fetches version meta without
		// populating metaCache for "framework", forcing satisfiesPeerRange("latest")
		// to call cache.get("framework") in Phase B.
		vm := makeVersionMeta("framework", "1.0.0", nil, nil)
		fetcher := newMockFullFetcher(
			map[string]*registry.PackageMeta{
				"plugin": makePackageMeta("plugin", map[string]string{"latest": "1.0.0"},
					makePeerVersionMeta("plugin", "1.0.0", nil, nil,
						map[string]string{"framework": "next"}, nil),
				),
				"framework": makePackageMeta("framework", map[string]string{"next": "2.0.0-beta.1"}, vm),
			},
			map[string]*registry.VersionMeta{
				lockfile.PackageKey("framework", "1.0.0"): &vm,
			},
		)
		fetcher.onFetch = func(fetchCtx context.Context, pkgName string) error {
			if pkgName == "framework" {
				cancel()
				return fetchCtx.Err()
			}
			return nil
		}

		_, err := resolver.ResolveGraph(ctx, fetcher, resolver.RootDeps{
			Required: map[string]string{"plugin": "1.0.0"},
			Optional: map[string]string{"framework": "1.0.0"},
		}, 4)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("error = %v, want context.Canceled", err)
		}
	})
}

func TestResolveWarningsOrderingNonPeerThenPeer(t *testing.T) {
	// Ensure non-peer warnings (e.g. skipped optional dep) are sorted first,
	// followed by PeerWarnings in canonical (Requester, PeerName) order.
	fetcher := newMockFetcher(map[string]*registry.PackageMeta{
		"pkg-z": makePackageMeta("pkg-z", map[string]string{"latest": "1.0.0"},
			makePeerVersionMeta("pkg-z", "1.0.0", nil,
				map[string]string{"missing-opt": "^1.0.0"},
				map[string]string{"react": "^19.0.0"}, nil),
		),
		"pkg-a": makePackageMeta("pkg-a", map[string]string{"latest": "1.0.0"},
			makePeerVersionMeta("pkg-a", "1.0.0", nil, nil,
				map[string]string{"react": "^17.0.0"}, nil),
		),
		"react": makePackageMeta("react", map[string]string{"latest": "18.3.1"},
			makeVersionMeta("react", "18.3.1", nil, nil),
		),
	})

	res, err := resolver.Resolve(context.Background(), fetcher, map[string]string{
		"pkg-z": "1.0.0",
		"pkg-a": "1.0.0",
		"react": "18.3.1",
	}, 4)
	if err != nil {
		t.Fatalf("Resolve() error = %v", err)
	}

	if len(res.Warnings) != 3 {
		t.Fatalf("Warnings = %v, want 3 entries", res.Warnings)
	}
	if !strings.HasPrefix(res.Warnings[0], "skipped optional dependency missing-opt") {
		t.Errorf("Warnings[0] = %q, want skipped optional dependency warning first", res.Warnings[0])
	}
	wantPeer1 := fmt.Sprintf("warning: unmet peer dependency: pkg-a@1.0.0 expects react@^17.0.0, but 18.3.1 is installed")
	wantPeer2 := fmt.Sprintf("warning: unmet peer dependency: pkg-z@1.0.0 expects react@^19.0.0, but 18.3.1 is installed")
	if res.Warnings[1] != wantPeer1 || res.Warnings[2] != wantPeer2 {
		t.Errorf("peer warnings order:\ngot:  %v\nwant: [%q %q]", res.Warnings[1:], wantPeer1, wantPeer2)
	}
}

func TestResolvePeerWarningsSortedByRequesterThenPeerName(t *testing.T) {
	fetcher := newMockFetcher(map[string]*registry.PackageMeta{
		"plugin": makePackageMeta("plugin", map[string]string{"latest": "1.0.0"},
			makePeerVersionMeta("plugin", "1.0.0", nil, nil, map[string]string{
				"zeta":  "^2.0.0",
				"alpha": "^2.0.0",
			}, nil),
		),
		"zeta": makePackageMeta("zeta", map[string]string{"latest": "1.0.0"},
			makeVersionMeta("zeta", "1.0.0", nil, nil),
		),
		"alpha": makePackageMeta("alpha", map[string]string{"latest": "1.0.0"},
			makeVersionMeta("alpha", "1.0.0", nil, nil),
		),
	})

	res, err := resolver.Resolve(context.Background(), fetcher, map[string]string{
		"plugin": "1.0.0",
		"zeta":   "1.0.0",
		"alpha":  "1.0.0",
	}, 4)
	if err != nil {
		t.Fatalf("Resolve() error = %v", err)
	}

	want := []resolver.PeerWarning{
		{
			Requester:        "plugin@1.0.0",
			PeerName:         "alpha",
			ExpectedRange:    "^2.0.0",
			InstalledVersion: "1.0.0",
		},
		{
			Requester:        "plugin@1.0.0",
			PeerName:         "zeta",
			ExpectedRange:    "^2.0.0",
			InstalledVersion: "1.0.0",
		},
	}
	if !reflect.DeepEqual(res.PeerWarnings, want) {
		t.Fatalf("PeerWarnings = %#v, want %#v", res.PeerWarnings, want)
	}
}
