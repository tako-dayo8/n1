package linker_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha512"
	"encoding/base64"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/tako-dayo8/n1/internal/linker"
	"github.com/tako-dayo8/n1/internal/store"
)

func makeStorePkg(t *testing.T, storeRoot, dirName string, files map[string]string) string {
	t.Helper()

	pkgDir := filepath.Join(storeRoot, dirName)
	if err := os.MkdirAll(pkgDir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", pkgDir, err)
	}
	for rel, body := range files {
		full := filepath.Join(pkgDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatalf("mkdir parent for %s: %v", full, err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatalf("write %s: %v", full, err)
		}
	}
	return pkgDir
}

func placementsByPath(placements []linker.Placement) map[string]linker.PackageNode {
	m := make(map[string]linker.PackageNode, len(placements))
	for _, p := range placements {
		m[p.RelPath] = p.Node
	}
	return m
}

func assertPlacementVersions(t *testing.T, placements []linker.Placement, want map[string]string) {
	t.Helper()

	got := placementsByPath(placements)
	if len(got) != len(want) {
		t.Fatalf("placement count = %d, want %d\ngot:  %v\nwant: %v", len(got), len(want), got, want)
	}
	for rel, wantVer := range want {
		node, ok := got[rel]
		if !ok {
			t.Errorf("missing placement %q (want version %s)", rel, wantVer)
			continue
		}
		if node.Version != wantVer {
			t.Errorf("placement %q version = %q, want %q", rel, node.Version, wantVer)
		}
	}
}

func assertFileContent(t *testing.T, path, want string) {
	t.Helper()

	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	if string(got) != want {
		t.Errorf("%s content = %q, want %q", path, string(got), want)
	}
}

func TestComputeHoistLayoutEmptyGraph(t *testing.T) {
	placements, err := linker.ComputeHoistLayout(linker.Graph{})
	if err != nil {
		t.Fatalf("ComputeHoistLayout(empty) unexpected error: %v", err)
	}
	if len(placements) != 0 {
		t.Fatalf("expected 0 placements, got %d: %v", len(placements), placements)
	}
}

func TestComputeHoistLayoutFlatAndScoped(t *testing.T) {
	graph := linker.Graph{
		RootDeps: map[string]string{
			"express":     "4.19.2",
			"@types/node": "20.11.0",
		},
		Packages: map[string]linker.PackageNode{
			"express@4.19.2": {
				Name:    "express",
				Version: "4.19.2",
				Dependencies: map[string]string{
					"accepts": "1.3.8",
				},
			},
			"@types/node@20.11.0": {
				Name:    "@types/node",
				Version: "20.11.0",
			},
			"accepts@1.3.8": {
				Name:    "accepts",
				Version: "1.3.8",
				Dependencies: map[string]string{
					"@babel/helper": "7.24.0",
				},
			},
			"@babel/helper@7.24.0": {
				Name:    "@babel/helper",
				Version: "7.24.0",
			},
		},
	}

	placements, err := linker.ComputeHoistLayout(graph)
	if err != nil {
		t.Fatalf("ComputeHoistLayout failed: %v", err)
	}

	assertPlacementVersions(t, placements, map[string]string{
		"express":       "4.19.2",
		"@types/node":   "20.11.0",
		"accepts":       "1.3.8",
		"@babel/helper": "7.24.0",
	})

	// Determinism check: repeated calls must return identical order.
	placements2, err := linker.ComputeHoistLayout(graph)
	if err != nil {
		t.Fatalf("second ComputeHoistLayout failed: %v", err)
	}
	if len(placements) != len(placements2) {
		t.Fatalf("non-deterministic placement lengths: %d vs %d", len(placements), len(placements2))
	}
	for i := range placements {
		if placements[i].RelPath != placements2[i].RelPath || placements[i].Node.Version != placements2[i].Node.Version {
			t.Errorf("non-deterministic ordering at %d: %+v vs %+v", i, placements[i], placements2[i])
		}
	}
}

func TestComputeHoistLayoutRootDirectDepAlwaysWins(t *testing.T) {
	// Root wants chalk@5.0.0; three transitive packages all want chalk@4.1.2.
	// Root direct dep MUST still win top-level, with transitive conflicts nested under parents.
	graph := linker.Graph{
		RootDeps: map[string]string{
			"chalk": "5.0.0",
			"a":     "1.0.0",
			"b":     "1.0.0",
			"c":     "1.0.0",
		},
		Packages: map[string]linker.PackageNode{
			"chalk@5.0.0": {Name: "chalk", Version: "5.0.0"},
			"chalk@4.1.2": {Name: "chalk", Version: "4.1.2"},
			"a@1.0.0":     {Name: "a", Version: "1.0.0", Dependencies: map[string]string{"chalk": "4.1.2"}},
			"b@1.0.0":     {Name: "b", Version: "1.0.0", Dependencies: map[string]string{"chalk": "4.1.2"}},
			"c@1.0.0":     {Name: "c", Version: "1.0.0", Dependencies: map[string]string{"chalk": "4.1.2"}},
		},
	}

	placements, err := linker.ComputeHoistLayout(graph)
	if err != nil {
		t.Fatalf("ComputeHoistLayout failed: %v", err)
	}

	assertPlacementVersions(t, placements, map[string]string{
		"chalk":                "5.0.0",
		"a":                    "1.0.0",
		"b":                    "1.0.0",
		"c":                    "1.0.0",
		"a/node_modules/chalk": "4.1.2",
		"b/node_modules/chalk": "4.1.2",
		"c/node_modules/chalk": "4.1.2",
	})
}

func TestComputeHoistLayoutTransitiveConflictMajorityWins(t *testing.T) {
	// a and b want ms@2.1.3 (2 refs); c wants ms@2.0.0 (1 ref).
	// Majority version (ms@2.1.3) is hoisted top-level, minority (ms@2.0.0) nested under c.
	graph := linker.Graph{
		RootDeps: map[string]string{
			"a": "1.0.0",
			"b": "1.0.0",
			"c": "1.0.0",
		},
		Packages: map[string]linker.PackageNode{
			"a@1.0.0":  {Name: "a", Version: "1.0.0", Dependencies: map[string]string{"ms": "2.1.3"}},
			"b@1.0.0":  {Name: "b", Version: "1.0.0", Dependencies: map[string]string{"ms": "2.1.3"}},
			"c@1.0.0":  {Name: "c", Version: "1.0.0", Dependencies: map[string]string{"ms": "2.0.0"}},
			"ms@2.1.3": {Name: "ms", Version: "2.1.3"},
			"ms@2.0.0": {Name: "ms", Version: "2.0.0"},
		},
	}

	placements, err := linker.ComputeHoistLayout(graph)
	if err != nil {
		t.Fatalf("ComputeHoistLayout failed: %v", err)
	}

	assertPlacementVersions(t, placements, map[string]string{
		"a":                 "1.0.0",
		"b":                 "1.0.0",
		"c":                 "1.0.0",
		"ms":                "2.1.3",
		"c/node_modules/ms": "2.0.0",
	})
}

func TestComputeHoistLayoutTransitiveConflictTieBreaksBySemVer(t *testing.T) {
	graph := linker.Graph{
		RootDeps: map[string]string{
			"a": "1.0.0",
			"b": "1.0.0",
		},
		Packages: map[string]linker.PackageNode{
			"a@1.0.0":     {Name: "a", Version: "1.0.0", Dependencies: map[string]string{"debug": "3.2.7"}},
			"b@1.0.0":     {Name: "b", Version: "1.0.0", Dependencies: map[string]string{"debug": "4.3.4"}},
			"debug@3.2.7": {Name: "debug", Version: "3.2.7"},
			"debug@4.3.4": {Name: "debug", Version: "4.3.4"},
		},
	}

	placements, err := linker.ComputeHoistLayout(graph)
	if err != nil {
		t.Fatalf("ComputeHoistLayout failed: %v", err)
	}

	assertPlacementVersions(t, placements, map[string]string{
		"a":                    "1.0.0",
		"b":                    "1.0.0",
		"debug":                "4.3.4",
		"a/node_modules/debug": "3.2.7",
	})
}

func TestComputeHoistLayoutCircularDependencies(t *testing.T) {
	t.Run("direct_mutual_cycle", func(t *testing.T) {
		graph := linker.Graph{
			RootDeps: map[string]string{"a": "1.0.0"},
			Packages: map[string]linker.PackageNode{
				"a@1.0.0": {Name: "a", Version: "1.0.0", Dependencies: map[string]string{"b": "1.0.0"}},
				"b@1.0.0": {Name: "b", Version: "1.0.0", Dependencies: map[string]string{"a": "1.0.0"}},
			},
		}

		placements, err := linker.ComputeHoistLayout(graph)
		if err != nil {
			t.Fatalf("ComputeHoistLayout failed: %v", err)
		}

		assertPlacementVersions(t, placements, map[string]string{
			"a": "1.0.0",
			"b": "1.0.0",
		})
	})

	t.Run("conflict_cycle_A_B1_C1_B2", func(t *testing.T) {
		// Root -> A@1, B@1; A@1 -> B@1 -> C@1 -> B@2 -> C@1
		graph := linker.Graph{
			RootDeps: map[string]string{
				"a": "1.0.0",
				"b": "1.0.0",
			},
			Packages: map[string]linker.PackageNode{
				"a@1.0.0": {Name: "a", Version: "1.0.0", Dependencies: map[string]string{"b": "1.0.0"}},
				"b@1.0.0": {Name: "b", Version: "1.0.0", Dependencies: map[string]string{"c": "1.0.0"}},
				"c@1.0.0": {Name: "c", Version: "1.0.0", Dependencies: map[string]string{"b": "2.0.0"}},
				"b@2.0.0": {Name: "b", Version: "2.0.0", Dependencies: map[string]string{"c": "1.0.0"}},
			},
		}

		placements, err := linker.ComputeHoistLayout(graph)
		if err != nil {
			t.Fatalf("ComputeHoistLayout failed: %v", err)
		}

		assertPlacementVersions(t, placements, map[string]string{
			"a":                "1.0.0",
			"b":                "1.0.0",
			"c":                "1.0.0",
			"c/node_modules/b": "2.0.0",
		})
	})

	t.Run("alternating_conflict_cycle_terminates", func(t *testing.T) {
		// B@1 -> C@1 -> B@2 -> C@2 -> B@1 with top-level B@1 and C@1.
		// Without cycle detection, nesting would loop forever; must terminate cleanly.
		graph := linker.Graph{
			RootDeps: map[string]string{
				"b": "1.0.0",
				"c": "1.0.0",
			},
			Packages: map[string]linker.PackageNode{
				"b@1.0.0": {Name: "b", Version: "1.0.0", Dependencies: map[string]string{"c": "1.0.0"}},
				"c@1.0.0": {Name: "c", Version: "1.0.0", Dependencies: map[string]string{"b": "2.0.0"}},
				"b@2.0.0": {Name: "b", Version: "2.0.0", Dependencies: map[string]string{"c": "2.0.0"}},
				"c@2.0.0": {Name: "c", Version: "2.0.0", Dependencies: map[string]string{"b": "1.0.0"}},
			},
		}

		placements, err := linker.ComputeHoistLayout(graph)
		if err != nil {
			t.Fatalf("ComputeHoistLayout failed: %v", err)
		}

		assertPlacementVersions(t, placements, map[string]string{
			"b":                               "1.0.0",
			"c":                               "1.0.0",
			"c/node_modules/b":                "2.0.0",
			"c/node_modules/b/node_modules/c": "2.0.0",
			"c/node_modules/b/node_modules/c/node_modules/b": "1.0.0",
		})
	})

	t.Run("self_dependency", func(t *testing.T) {
		graph := linker.Graph{
			RootDeps: map[string]string{"self": "1.0.0"},
			Packages: map[string]linker.PackageNode{
				"self@1.0.0": {Name: "self", Version: "1.0.0", Dependencies: map[string]string{"self": "1.0.0"}},
			},
		}

		placements, err := linker.ComputeHoistLayout(graph)
		if err != nil {
			t.Fatalf("ComputeHoistLayout failed: %v", err)
		}

		assertPlacementVersions(t, placements, map[string]string{
			"self": "1.0.0",
		})
	})
}

func TestComputeHoistLayoutMissingAndInvalidPackages(t *testing.T) {
	t.Run("missing_root_package", func(t *testing.T) {
		graph := linker.Graph{
			RootDeps: map[string]string{"ghost": "1.0.0"},
			Packages: map[string]linker.PackageNode{},
		}
		if _, err := linker.ComputeHoistLayout(graph); err == nil {
			t.Fatalf("expected error for missing root package")
		}
	})

	t.Run("missing_transitive_package", func(t *testing.T) {
		graph := linker.Graph{
			RootDeps: map[string]string{"a": "1.0.0"},
			Packages: map[string]linker.PackageNode{
				"a@1.0.0": {Name: "a", Version: "1.0.0", Dependencies: map[string]string{"missing-dep": "2.0.0"}},
			},
		}
		if _, err := linker.ComputeHoistLayout(graph); err == nil {
			t.Fatalf("expected error for missing transitive package")
		}
	})

	t.Run("empty_root_version", func(t *testing.T) {
		graph := linker.Graph{
			RootDeps: map[string]string{"a": ""},
			Packages: map[string]linker.PackageNode{},
		}
		if _, err := linker.ComputeHoistLayout(graph); err == nil {
			t.Fatalf("expected error for empty root version")
		}
	})

	t.Run("invalid_package_names", func(t *testing.T) {
		badNames := []string{"../evil", ".bin", "node_modules", "@scope", "a/b", "/abs"}
		for _, bad := range badNames {
			graph := linker.Graph{
				RootDeps: map[string]string{bad: "1.0.0"},
				Packages: map[string]linker.PackageNode{
					linker.PackageKey(bad, "1.0.0"): {Name: bad, Version: "1.0.0"},
				},
			}
			if _, err := linker.ComputeHoistLayout(graph); err == nil {
				t.Errorf("expected error for invalid package name %q", bad)
			}
		}
	})

	t.Run("node_metadata_mismatch", func(t *testing.T) {
		graph := linker.Graph{
			RootDeps: map[string]string{"a": "1.0.0"},
			Packages: map[string]linker.PackageNode{
				"a@1.0.0": {Name: "a", Version: "2.0.0"},
			},
		}
		if _, err := linker.ComputeHoistLayout(graph); err == nil {
			t.Fatalf("expected error for node version mismatch")
		}
	})
}

func TestHoistedLinkerLinkHardlinkAndNestedLayout(t *testing.T) {
	tmp := t.TempDir()
	storeRoot := filepath.Join(tmp, "store")
	projectDir := filepath.Join(tmp, "project")
	if err := os.MkdirAll(projectDir, 0o755); err != nil {
		t.Fatalf("mkdir project: %v", err)
	}

	dirA := makeStorePkg(t, storeRoot, "a@1.0.0", map[string]string{
		"package.json": `{"name":"a","version":"1.0.0"}`,
		"lib/index.js": "module.exports = 'a';",
	})
	dirB := makeStorePkg(t, storeRoot, "b@1.0.0", map[string]string{
		"package.json": `{"name":"b","version":"1.0.0"}`,
		"index.js":     "module.exports = 'b';",
	})
	dirC := makeStorePkg(t, storeRoot, "c@1.0.0", map[string]string{
		"package.json": `{"name":"c","version":"1.0.0"}`,
		"index.js":     "module.exports = 'c';",
	})
	dirMS213 := makeStorePkg(t, storeRoot, "ms@2.1.3", map[string]string{
		"index.js": "module.exports = '2.1.3';",
	})
	dirMS200 := makeStorePkg(t, storeRoot, "ms@2.0.0", map[string]string{
		"index.js": "module.exports = '2.0.0';",
	})
	dirTypes := makeStorePkg(t, storeRoot, "@types+node@20.11.0", map[string]string{
		"index.d.ts": "declare module 'node:fs' {}",
	})

	graph := linker.Graph{
		RootDeps: map[string]string{
			"a":           "1.0.0",
			"b":           "1.0.0",
			"c":           "1.0.0",
			"@types/node": "20.11.0",
		},
		Packages: map[string]linker.PackageNode{
			"a@1.0.0":             {Name: "a", Version: "1.0.0", StoreDir: dirA, Dependencies: map[string]string{"ms": "2.1.3"}},
			"b@1.0.0":             {Name: "b", Version: "1.0.0", StoreDir: dirB, Dependencies: map[string]string{"ms": "2.1.3"}},
			"c@1.0.0":             {Name: "c", Version: "1.0.0", StoreDir: dirC, Dependencies: map[string]string{"ms": "2.0.0"}},
			"ms@2.1.3":            {Name: "ms", Version: "2.1.3", StoreDir: dirMS213},
			"ms@2.0.0":            {Name: "ms", Version: "2.0.0", StoreDir: dirMS200},
			"@types/node@20.11.0": {Name: "@types/node", Version: "20.11.0", StoreDir: dirTypes},
		},
	}

	l := linker.NewHoistedLinker()
	if err := l.Link(projectDir, graph); err != nil {
		t.Fatalf("Link failed: %v", err)
	}

	nm := filepath.Join(projectDir, "node_modules")
	assertFileContent(t, filepath.Join(nm, "a", "lib", "index.js"), "module.exports = 'a';")
	assertFileContent(t, filepath.Join(nm, "ms", "index.js"), "module.exports = '2.1.3';")
	assertFileContent(t, filepath.Join(nm, "c", "node_modules", "ms", "index.js"), "module.exports = '2.0.0';")
	assertFileContent(t, filepath.Join(nm, "@types", "node", "index.d.ts"), "declare module 'node:fs' {}")

	// Verify hardlink file identity between store file and node_modules file.
	pairs := [][2]string{
		{filepath.Join(dirA, "lib", "index.js"), filepath.Join(nm, "a", "lib", "index.js")},
		{filepath.Join(dirMS213, "index.js"), filepath.Join(nm, "ms", "index.js")},
		{filepath.Join(dirMS200, "index.js"), filepath.Join(nm, "c", "node_modules", "ms", "index.js")},
		{filepath.Join(dirTypes, "index.d.ts"), filepath.Join(nm, "@types", "node", "index.d.ts")},
	}
	for _, pair := range pairs {
		srcInfo, err := os.Stat(pair[0])
		if err != nil {
			t.Fatalf("stat store file %s: %v", pair[0], err)
		}
		dstInfo, err := os.Stat(pair[1])
		if err != nil {
			t.Fatalf("stat linked file %s: %v", pair[1], err)
		}
		if !os.SameFile(srcInfo, dstInfo) {
			t.Errorf("hardlink mismatch for %s -> %s: store and linked file are not the same file", pair[0], pair[1])
		}
	}
}

func TestHoistedLinkerLinkStaleRemovalAndZeroDepCleanup(t *testing.T) {
	tmp := t.TempDir()
	storeRoot := filepath.Join(tmp, "store")
	projectDir := filepath.Join(tmp, "project")
	if err := os.MkdirAll(projectDir, 0o755); err != nil {
		t.Fatalf("mkdir project: %v", err)
	}

	dirA := makeStorePkg(t, storeRoot, "pkg-a@1.0.0", map[string]string{
		"index.js": "a",
	})
	dirB := makeStorePkg(t, storeRoot, "pkg-b@1.0.0", map[string]string{
		"index.js":   "b",
		"bin/cli.js": "#!/usr/bin/env node\n",
	})

	l := linker.NewHoistedLinker()

	// Step 1: Link graph with pkg-a and pkg-b.
	graph1 := linker.Graph{
		RootDeps: map[string]string{"pkg-a": "1.0.0", "pkg-b": "1.0.0"},
		Packages: map[string]linker.PackageNode{
			"pkg-a@1.0.0": {Name: "pkg-a", Version: "1.0.0", StoreDir: dirA},
			"pkg-b@1.0.0": {Name: "pkg-b", Version: "1.0.0", StoreDir: dirB, Bin: map[string]string{"tool-b": "bin/cli.js"}},
		},
	}
	if err := l.Link(projectDir, graph1); err != nil {
		t.Fatalf("Link(graph1) failed: %v", err)
	}

	nm := filepath.Join(projectDir, "node_modules")
	// Plant an extra stale orphan directory inside node_modules.
	orphanFile := filepath.Join(nm, "stale-orphan", "index.js")
	if err := os.MkdirAll(filepath.Dir(orphanFile), 0o755); err != nil {
		t.Fatalf("mkdir orphan: %v", err)
	}
	if err := os.WriteFile(orphanFile, []byte("stale"), 0o644); err != nil {
		t.Fatalf("write orphan: %v", err)
	}

	// Step 2: Re-link with only pkg-a; pkg-b, tool-b, and stale-orphan must be removed.
	graph2 := linker.Graph{
		RootDeps: map[string]string{"pkg-a": "1.0.0"},
		Packages: map[string]linker.PackageNode{
			"pkg-a@1.0.0": {Name: "pkg-a", Version: "1.0.0", StoreDir: dirA},
		},
	}
	if err := l.Link(projectDir, graph2); err != nil {
		t.Fatalf("Link(graph2) failed: %v", err)
	}

	assertFileContent(t, filepath.Join(nm, "pkg-a", "index.js"), "a")
	for _, stalePath := range []string{
		filepath.Join(nm, "pkg-b"),
		filepath.Join(nm, "stale-orphan"),
		filepath.Join(nm, ".bin", "tool-b"),
	} {
		if _, err := os.Stat(stalePath); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("expected stale path %s to be removed, stat err=%v", stalePath, err)
		}
	}

	// Step 3: Link 0-dep graph; node_modules itself must be removed cleanly.
	if err := l.Link(projectDir, linker.Graph{}); err != nil {
		t.Fatalf("Link(empty) failed: %v", err)
	}
	if _, err := os.Stat(nm); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("expected node_modules to be removed for 0-dep graph, stat err=%v", err)
	}
}

func TestHoistedLinkerLinkBinGenerationAndRootPriority(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix symlink and +x permission test")
	}

	tmp := t.TempDir()
	storeRoot := filepath.Join(tmp, "store")
	projectDir := filepath.Join(tmp, "project")
	if err := os.MkdirAll(projectDir, 0o755); err != nil {
		t.Fatalf("mkdir project: %v", err)
	}

	// All bin targets start as 0o644 to verify Link sets +x.
	dirRoot := makeStorePkg(t, storeRoot, "mmm-root@1.0.0", map[string]string{
		"bin/root-cli.js": "#!/usr/bin/env node\nconsole.log('root');\n",
	})
	dirTransBefore := makeStorePkg(t, storeRoot, "aaa-trans@1.0.0", map[string]string{
		"bin/trans-a.js": "#!/usr/bin/env node\nconsole.log('aaa-trans');\n",
	})
	dirTransAfter := makeStorePkg(t, storeRoot, "zzz-trans@1.0.0", map[string]string{
		"bin/trans-z.js": "#!/usr/bin/env node\nconsole.log('zzz-trans');\n",
	})
	dirScoped := makeStorePkg(t, storeRoot, "@acme+cli@1.0.0", map[string]string{
		"bin/acme.js": "#!/usr/bin/env node\nconsole.log('acme');\n",
	})
	dirNestedConflict := makeStorePkg(t, storeRoot, "zzz-trans@2.0.0", map[string]string{
		"bin/nested.js": "#!/usr/bin/env node\nconsole.log('nested');\n",
	})
	dirHolder := makeStorePkg(t, storeRoot, "holder@1.0.0", map[string]string{
		"index.js": "holder",
	})

	graph := linker.Graph{
		RootDeps: map[string]string{
			"mmm-root":  "1.0.0",
			"@acme/cli": "1.0.0",
			"holder":    "1.0.0",
		},
		Packages: map[string]linker.PackageNode{
			"mmm-root@1.0.0": {
				Name:     "mmm-root",
				Version:  "1.0.0",
				StoreDir: dirRoot,
				Bin: map[string]string{
					"shared-a": "bin/root-cli.js",
					"shared-z": "bin/root-cli.js",
					"onlyroot": "bin/root-cli.js",
				},
				Dependencies: map[string]string{
					"aaa-trans": "1.0.0",
					"zzz-trans": "1.0.0",
				},
			},
			"aaa-trans@1.0.0": {
				Name:     "aaa-trans",
				Version:  "1.0.0",
				StoreDir: dirTransBefore,
				Bin: map[string]string{
					"shared-a":  "bin/trans-a.js",
					"trans-cmd": "bin/trans-a.js",
				},
			},
			"zzz-trans@1.0.0": {
				Name:     "zzz-trans",
				Version:  "1.0.0",
				StoreDir: dirTransAfter,
				Bin: map[string]string{
					"shared-z": "bin/trans-z.js",
				},
			},
			"@acme/cli@1.0.0": {
				Name:     "@acme/cli",
				Version:  "1.0.0",
				StoreDir: dirScoped,
				Bin: map[string]string{
					"acme": "./bin/acme.js",
				},
			},
			// holder depends on zzz-trans@2.0.0 (nested under holder/node_modules/zzz-trans because tie-break gives 2.0.0? Wait: let's make 1.0.0 majority!).
			"holder@1.0.0": {
				Name:     "holder",
				Version:  "1.0.0",
				StoreDir: dirHolder,
				Dependencies: map[string]string{
					"zzz-trans": "2.0.0",
				},
			},
			"zzz-trans@2.0.0": {
				Name:     "zzz-trans",
				Version:  "2.0.0",
				StoreDir: dirNestedConflict,
				Bin: map[string]string{
					"nested-only": "bin/nested.js",
				},
			},
		},
	}

	// Ensure zzz-trans@1.0.0 has higher ref count than 2.0.0 so 1.0.0 is hoisted and 2.0.0 is nested under holder.
	graph.Packages["@acme/cli@1.0.0"] = linker.PackageNode{
		Name:         "@acme/cli",
		Version:      "1.0.0",
		StoreDir:     dirScoped,
		Bin:          map[string]string{"acme": "./bin/acme.js"},
		Dependencies: map[string]string{"zzz-trans": "1.0.0"},
	}

	l := linker.NewHoistedLinker()
	if err := l.Link(projectDir, graph); err != nil {
		t.Fatalf("Link failed: %v", err)
	}

	binDir := filepath.Join(projectDir, "node_modules", ".bin")

	checkBin := func(cmdName, wantRelTarget string) {
		t.Helper()
		linkPath := filepath.Join(binDir, cmdName)
		linfo, err := os.Lstat(linkPath)
		if err != nil {
			t.Fatalf("lstat .bin/%s: %v", cmdName, err)
		}
		if linfo.Mode()&os.ModeSymlink == 0 {
			t.Fatalf(".bin/%s is not a symlink", cmdName)
		}
		gotRel, err := os.Readlink(linkPath)
		if err != nil {
			t.Fatalf("readlink .bin/%s: %v", cmdName, err)
		}
		if filepath.IsAbs(gotRel) {
			t.Errorf(".bin/%s target %q must be relative", cmdName, gotRel)
		}
		if filepath.ToSlash(gotRel) != wantRelTarget {
			t.Errorf(".bin/%s target = %q, want %q", cmdName, filepath.ToSlash(gotRel), wantRelTarget)
		}

		// Verify target exists and has +x bits set.
		tinfo, err := os.Stat(linkPath)
		if err != nil {
			t.Fatalf("stat target via .bin/%s: %v", cmdName, err)
		}
		if tinfo.Mode().Perm()&0o111 != 0o111 {
			t.Errorf(".bin/%s target perm = %o, want +x (0111 bits set)", cmdName, tinfo.Mode().Perm())
		}
	}

	checkBin("onlyroot", "../mmm-root/bin/root-cli.js")
	checkBin("acme", "../@acme/cli/bin/acme.js")
	checkBin("trans-cmd", "../aaa-trans/bin/trans-a.js")
	// Root direct dep wins bin collision regardless of whether transitive pkg sorts before or after root pkg.
	checkBin("shared-a", "../mmm-root/bin/root-cli.js")
	checkBin("shared-z", "../mmm-root/bin/root-cli.js")

	// Nested (non-hoisted) package bin must NOT be exposed in top-level node_modules/.bin.
	if _, err := os.Lstat(filepath.Join(binDir, "nested-only")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("expected nested package bin 'nested-only' not to be placed in top-level .bin, err=%v", err)
	}
}

func TestHoistedLinkerLinkRejectsMaliciousBinDeclarations(t *testing.T) {
	cases := []struct {
		name string
		bin  map[string]string
	}{
		{"traversal_cmd_name", map[string]string{"../evil": "bin/cli.js"}},
		{"slash_cmd_name", map[string]string{"sub/evil": "bin/cli.js"}},
		{"dotdot_cmd_name", map[string]string{"..": "bin/cli.js"}},
		{"embedded_dotdot_cmd_name", map[string]string{"foo..bar": "bin/cli.js"}},
		{"empty_cmd_name", map[string]string{"": "bin/cli.js"}},
		{"nul_cmd_name", map[string]string{"evil\x00cmd": "bin/cli.js"}},
		{"escape_bin_target", map[string]string{"cli": "../outside.js"}},
		{"deep_escape_bin_target", map[string]string{"cli": "bin/../../outside.js"}},
		{"absolute_bin_target", map[string]string{"cli": "/etc/passwd"}},
		{"windows_drive_bin_target", map[string]string{"cli": `C:\evil.js`}},
		{"empty_bin_target", map[string]string{"cli": ""}},
		{"missing_bin_target", map[string]string{"cli": "bin/nonexistent.js"}},
		{"directory_bin_target", map[string]string{"cli": "bin"}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tmp := t.TempDir()
			storeRoot := filepath.Join(tmp, "store")
			projectDir := filepath.Join(tmp, "project")
			if err := os.MkdirAll(projectDir, 0o755); err != nil {
				t.Fatalf("mkdir project: %v", err)
			}

			pkgDir := makeStorePkg(t, storeRoot, "badbin@1.0.0", map[string]string{
				"bin/cli.js": "#!/usr/bin/env node\n",
			})

			graph := linker.Graph{
				RootDeps: map[string]string{"badbin": "1.0.0"},
				Packages: map[string]linker.PackageNode{
					"badbin@1.0.0": {
						Name:     "badbin",
						Version:  "1.0.0",
						StoreDir: pkgDir,
						Bin:      tc.bin,
					},
				},
			}

			l := linker.NewHoistedLinker()
			if err := l.Link(projectDir, graph); err == nil {
				t.Fatalf("case %s: expected error for malicious/invalid bin %v, got nil", tc.name, tc.bin)
			}

			// Ensure nothing was written outside node_modules/.bin.
			if _, err := os.Lstat(filepath.Join(projectDir, "node_modules", "evil")); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("case %s: malicious bin escaped .bin directory!", tc.name)
			}
		})
	}
}

func TestHoistedLinkerLinkSymlinkSecurityAndCleanup(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix symlink security test")
	}

	t.Run("chained_dangling_symlink_escape_rejected_with_cleanup", func(t *testing.T) {
		tmp := t.TempDir()
		storeRoot := filepath.Join(tmp, "store")
		projectDir := filepath.Join(tmp, "project")
		if err := os.MkdirAll(projectDir, 0o755); err != nil {
			t.Fatalf("mkdir project: %v", err)
		}

		pkgDir := makeStorePkg(t, storeRoot, "evil-chain@1.0.0", map[string]string{
			"package.json": `{"name":"evil-chain","version":"1.0.0"}`,
		})
		if err := os.MkdirAll(filepath.Join(pkgDir, "sub"), 0o755); err != nil {
			t.Fatalf("mkdir sub: %v", err)
		}
		// sub/up -> .. (points to package root)
		if err := os.Symlink("..", filepath.Join(pkgDir, "sub", "up")); err != nil {
			t.Fatalf("symlink sub/up: %v", err)
		}
		// escape -> sub/up/../../outside (lexically "outside" inside package root,
		// but following sub/up -> pkgRoot then ../../ escapes package root!)
		if err := os.Symlink("sub/up/../../outside", filepath.Join(pkgDir, "escape")); err != nil {
			t.Fatalf("symlink escape: %v", err)
		}

		graph := linker.Graph{
			RootDeps: map[string]string{"evil-chain": "1.0.0"},
			Packages: map[string]linker.PackageNode{
				"evil-chain@1.0.0": {Name: "evil-chain", Version: "1.0.0", StoreDir: pkgDir},
			},
		}

		l := linker.NewHoistedLinker()
		err := l.Link(projectDir, graph)
		if err == nil {
			t.Fatalf("expected Link to reject chained dangling symlink escape, got nil")
		}
		if !strings.Contains(err.Error(), "escape") {
			t.Logf("rejected with error: %v", err)
		}

		// Failed package materialization must be cleaned up.
		destPkg := filepath.Join(projectDir, "node_modules", "evil-chain")
		if _, statErr := os.Lstat(destPkg); !errors.Is(statErr, os.ErrNotExist) {
			t.Errorf("expected failed package dir %s to be cleaned up, lstat err=%v", destPkg, statErr)
		}
	})

	t.Run("symlink_loop_rejected_with_cleanup", func(t *testing.T) {
		tmp := t.TempDir()
		storeRoot := filepath.Join(tmp, "store")
		projectDir := filepath.Join(tmp, "project")
		if err := os.MkdirAll(projectDir, 0o755); err != nil {
			t.Fatalf("mkdir project: %v", err)
		}

		pkgDir := makeStorePkg(t, storeRoot, "loop-pkg@1.0.0", map[string]string{
			"index.js": "ok",
		})
		if err := os.Symlink("b", filepath.Join(pkgDir, "a")); err != nil {
			t.Fatalf("symlink a: %v", err)
		}
		if err := os.Symlink("a", filepath.Join(pkgDir, "b")); err != nil {
			t.Fatalf("symlink b: %v", err)
		}

		graph := linker.Graph{
			RootDeps: map[string]string{"loop-pkg": "1.0.0"},
			Packages: map[string]linker.PackageNode{
				"loop-pkg@1.0.0": {Name: "loop-pkg", Version: "1.0.0", StoreDir: pkgDir},
			},
		}

		l := linker.NewHoistedLinker()
		if err := l.Link(projectDir, graph); err == nil {
			t.Fatalf("expected Link to reject symlink loop, got nil")
		}

		destPkg := filepath.Join(projectDir, "node_modules", "loop-pkg")
		if _, statErr := os.Lstat(destPkg); !errors.Is(statErr, os.ErrNotExist) {
			t.Errorf("expected failed package dir %s to be cleaned up, lstat err=%v", destPkg, statErr)
		}
	})

	t.Run("direct_escape_and_absolute_symlinks_rejected_with_cleanup", func(t *testing.T) {
		targets := []struct {
			name   string
			target string
		}{
			{"direct_escape", "../outside"},
			{"absolute_target", "/etc/passwd"},
		}
		for _, tc := range targets {
			t.Run(tc.name, func(t *testing.T) {
				tmp := t.TempDir()
				storeRoot := filepath.Join(tmp, "store")
				projectDir := filepath.Join(tmp, "project")
				if err := os.MkdirAll(projectDir, 0o755); err != nil {
					t.Fatalf("mkdir project: %v", err)
				}

				pkgDir := makeStorePkg(t, storeRoot, "bad-sym@1.0.0", map[string]string{
					"index.js": "ok",
				})
				if err := os.Symlink(tc.target, filepath.Join(pkgDir, "evil")); err != nil {
					t.Fatalf("symlink: %v", err)
				}

				graph := linker.Graph{
					RootDeps: map[string]string{"bad-sym": "1.0.0"},
					Packages: map[string]linker.PackageNode{
						"bad-sym@1.0.0": {Name: "bad-sym", Version: "1.0.0", StoreDir: pkgDir},
					},
				}

				if err := linker.NewHoistedLinker().Link(projectDir, graph); err == nil {
					t.Fatalf("expected Link to reject symlink %q, got nil", tc.target)
				}

				destPkg := filepath.Join(projectDir, "node_modules", "bad-sym")
				if _, statErr := os.Lstat(destPkg); !errors.Is(statErr, os.ErrNotExist) {
					t.Errorf("expected failed package dir %s to be cleaned up, lstat err=%v", destPkg, statErr)
				}
			})
		}
	})

	t.Run("valid_internal_relative_symlink_preserved", func(t *testing.T) {
		tmp := t.TempDir()
		storeRoot := filepath.Join(tmp, "store")
		projectDir := filepath.Join(tmp, "project")
		if err := os.MkdirAll(projectDir, 0o755); err != nil {
			t.Fatalf("mkdir project: %v", err)
		}

		pkgDir := makeStorePkg(t, storeRoot, "good-sym@1.0.0", map[string]string{
			"lib/main.js": "module.exports = 'ok';",
		})
		if err := os.MkdirAll(filepath.Join(pkgDir, "bin"), 0o755); err != nil {
			t.Fatalf("mkdir bin: %v", err)
		}
		if err := os.Symlink("../lib/main.js", filepath.Join(pkgDir, "bin", "main")); err != nil {
			t.Fatalf("symlink: %v", err)
		}

		graph := linker.Graph{
			RootDeps: map[string]string{"good-sym": "1.0.0"},
			Packages: map[string]linker.PackageNode{
				"good-sym@1.0.0": {Name: "good-sym", Version: "1.0.0", StoreDir: pkgDir},
			},
		}

		if err := linker.NewHoistedLinker().Link(projectDir, graph); err != nil {
			t.Fatalf("Link failed for valid internal symlink: %v", err)
		}

		symPath := filepath.Join(projectDir, "node_modules", "good-sym", "bin", "main")
		info, err := os.Lstat(symPath)
		if err != nil {
			t.Fatalf("lstat %s: %v", symPath, err)
		}
		if info.Mode()&os.ModeSymlink == 0 {
			t.Errorf("expected %s to remain a symlink", symPath)
		}
		assertFileContent(t, symPath, "module.exports = 'ok';")
	})
}

func TestHoistedLinkerPreservesExecutableBitFromTarball(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("executable mode bits are POSIX-specific")
	}

	tmp := t.TempDir()
	storeRoot := filepath.Join(tmp, "store")
	storeTmp := filepath.Join(tmp, "tmp")
	projectDir := filepath.Join(tmp, "project")
	if err := os.MkdirAll(projectDir, 0o755); err != nil {
		t.Fatalf("mkdir project: %v", err)
	}

	// Build a tarball resembling a native optional binary package (e.g. @esbuild/linux-x64)
	// that ships a 0755 executable at bin/esbuild without declaring a package.json "bin" entry.
	var tgzBuf bytes.Buffer
	gzw := gzip.NewWriter(&tgzBuf)
	tw := tar.NewWriter(gzw)

	for _, dir := range []string{"package/", "package/bin/"} {
		if err := tw.WriteHeader(&tar.Header{
			Name:     dir,
			Typeflag: tar.TypeDir,
			Mode:     0o755,
		}); err != nil {
			t.Fatalf("write tar dir header %q: %v", dir, err)
		}
	}

	entries := []struct {
		name string
		mode int64
		body []byte
	}{
		{
			name: "package/package.json",
			mode: 0o644,
			body: []byte(`{"name":"@esbuild/linux-x64","version":"0.28.2"}` + "\n"),
		},
		{
			name: "package/bin/esbuild",
			mode: 0o755,
			body: []byte("#!/bin/sh\necho esbuild-exec-ok\n"),
		},
	}
	for _, e := range entries {
		if err := tw.WriteHeader(&tar.Header{
			Name:     e.name,
			Typeflag: tar.TypeReg,
			Mode:     e.mode,
			Size:     int64(len(e.body)),
		}); err != nil {
			t.Fatalf("write tar header %q: %v", e.name, err)
		}
		if _, err := tw.Write(e.body); err != nil {
			t.Fatalf("write tar body %q: %v", e.name, err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("close tar writer: %v", err)
	}
	if err := gzw.Close(); err != nil {
		t.Fatalf("close gzip writer: %v", err)
	}

	tarballBytes := tgzBuf.Bytes()
	sum := sha512.Sum512(tarballBytes)
	integrity := "sha512-" + base64.StdEncoding.EncodeToString(sum[:])

	tarballPath := filepath.Join(tmp, "esbuild-linux-x64.tgz")
	if err := os.WriteFile(tarballPath, tarballBytes, 0o644); err != nil {
		t.Fatalf("write tarball: %v", err)
	}

	st := store.New(storeRoot, storeTmp)
	pkgStoreDir, err := st.PutTarball("@esbuild/linux-x64", "0.28.2", tarballPath, integrity)
	if err != nil {
		t.Fatalf("store.PutTarball: %v", err)
	}

	storeBin := filepath.Join(pkgStoreDir, "bin", "esbuild")
	storeInfo, err := os.Stat(storeBin)
	if err != nil {
		t.Fatalf("stat store binary %s: %v", storeBin, err)
	}
	if storeInfo.Mode().Perm()&0o111 == 0 {
		t.Fatalf("expected extracted store binary %s to be executable, got mode %o", storeBin, storeInfo.Mode().Perm())
	}

	graph := linker.Graph{
		RootDeps: map[string]string{
			"@esbuild/linux-x64": "0.28.2",
		},
		Packages: map[string]linker.PackageNode{
			"@esbuild/linux-x64@0.28.2": {
				Name:     "@esbuild/linux-x64",
				Version:  "0.28.2",
				StoreDir: pkgStoreDir,
			},
		},
	}

	if err := linker.NewHoistedLinker().Link(projectDir, graph); err != nil {
		t.Fatalf("HoistedLinker.Link: %v", err)
	}

	linkedBin := filepath.Join(projectDir, "node_modules", "@esbuild", "linux-x64", "bin", "esbuild")
	linkedInfo, err := os.Stat(linkedBin)
	if err != nil {
		t.Fatalf("stat linked binary %s: %v", linkedBin, err)
	}
	if linkedInfo.Mode().Perm()&0o111 == 0 {
		t.Fatalf("expected linked binary %s to preserve executable bit (mode & 0o111 != 0), got mode %o", linkedBin, linkedInfo.Mode().Perm())
	}

	out, err := exec.Command(linkedBin).Output()
	if err != nil {
		t.Fatalf("execute linked binary %s: %v", linkedBin, err)
	}
	if string(out) != "esbuild-exec-ok\n" {
		t.Errorf("linked binary output = %q, want %q", string(out), "esbuild-exec-ok\n")
	}

	linkedPkgJSON := filepath.Join(projectDir, "node_modules", "@esbuild", "linux-x64", "package.json")
	pkgJSONInfo, err := os.Stat(linkedPkgJSON)
	if err != nil {
		t.Fatalf("stat linked package.json: %v", err)
	}
	if pkgJSONInfo.Mode().Perm()&0o111 != 0 {
		t.Errorf("expected non-executable package.json to keep non-executable mode, got %o", pkgJSONInfo.Mode().Perm())
	}
}
