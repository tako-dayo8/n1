package pkgmgr_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tako-dayo8/n1/internal/lockfile"
	"github.com/tako-dayo8/n1/internal/pkgmgr"
	"github.com/tako-dayo8/n1/internal/project"
)

func TestManagerUpdateInRangeLeavesManifestUntouched(t *testing.T) {
	reg := newMockNPMRegistry(t, map[string]mockPkgEntry{
		"lodash": {
			DistTags: map[string]string{"latest": "4.17.20"},
			Versions: map[string]mockVersionSpec{
				"4.17.20": {Version: "4.17.20"},
			},
		},
		"vite": {
			DistTags: map[string]string{"latest": "5.4.10"},
			Versions: map[string]mockVersionSpec{
				"5.4.10": {Version: "5.4.10"},
			},
		},
	})

	cfg := isolateEnv(t, reg.server.URL)
	mgr := pkgmgr.NewManager(cfg)

	projDir := createProject(t, "update-inrange-app",
		map[string]string{"lodash": "^4.17.0"},
		map[string]string{"vite": "~5.4.0"},
	)
	if _, err := mgr.Install(context.Background(), projDir, false); err != nil {
		t.Fatalf("initial Install failed: %v", err)
	}

	pkgPath := filepath.Join(projDir, project.PackageJSONFile)
	origPkgBytes, err := os.ReadFile(pkgPath)
	if err != nil {
		t.Fatalf("read package.json: %v", err)
	}

	// Publish newer in-range versions plus a major version of vite (6.0.3) that must NOT be installed without --latest.
	reg.setPackage("lodash", mockPkgEntry{
		DistTags: map[string]string{"latest": "4.17.21"},
		Versions: map[string]mockVersionSpec{
			"4.17.20": {Version: "4.17.20"},
			"4.17.21": {Version: "4.17.21"},
		},
	})
	reg.setPackage("vite", mockPkgEntry{
		DistTags: map[string]string{"latest": "6.0.3"},
		Versions: map[string]mockVersionSpec{
			"5.4.10": {Version: "5.4.10"},
			"5.4.11": {Version: "5.4.11"},
			"5.5.0":  {Version: "5.5.0"}, // outside ~5.4.0
			"6.0.3":  {Version: "6.0.3"}, // outside ~5.4.0
		},
	})

	res, err := mgr.Update(context.Background(), projDir, nil, false)
	if err != nil {
		t.Fatalf("Update failed: %v", err)
	}
	if res.ManifestChanged {
		t.Error("expected ManifestChanged=false for in-range Update")
	}
	if len(res.Changes) != 2 {
		t.Fatalf("len(Changes) = %d, want 2: %+v", len(res.Changes), res.Changes)
	}
	if res.Changes[0].Name != "lodash" || res.Changes[0].From != "4.17.20" || res.Changes[0].To != "4.17.21" || !res.Changes[0].Direct {
		t.Errorf("unexpected change[0]: %+v", res.Changes[0])
	}
	if res.Changes[1].Name != "vite" || res.Changes[1].From != "5.4.10" || res.Changes[1].To != "5.4.11" || !res.Changes[1].Direct {
		t.Errorf("unexpected change[1]: %+v", res.Changes[1])
	}
	if res.Changes[0].OldRange != "" || res.Changes[0].NewRange != "" || res.Changes[1].OldRange != "" || res.Changes[1].NewRange != "" {
		t.Errorf("in-range Update should not report range changes: %+v", res.Changes)
	}

	afterPkgBytes, err := os.ReadFile(pkgPath)
	if err != nil {
		t.Fatalf("read package.json after update: %v", err)
	}
	if string(afterPkgBytes) != string(origPkgBytes) {
		t.Errorf("package.json was modified during in-range Update:\n%s", afterPkgBytes)
	}

	nm := filepath.Join(projDir, "node_modules")
	if got := readInstalledPkgVersion(t, filepath.Join(nm, "lodash")); got != "4.17.21" {
		t.Errorf("node_modules/lodash = %q, want 4.17.21", got)
	}
	if got := readInstalledPkgVersion(t, filepath.Join(nm, "vite")); got != "5.4.11" {
		t.Errorf("node_modules/vite = %q, want 5.4.11", got)
	}

	lf, err := lockfile.Read(projDir)
	if err != nil {
		t.Fatalf("lockfile.Read: %v", err)
	}
	if lf.LockfileVersion != 3 {
		t.Errorf("lockfile_version = %d, want 3", lf.LockfileVersion)
	}
	if lf.Root.Resolved["lodash"] != "4.17.21" || lf.Root.Resolved["vite"] != "5.4.11" {
		t.Errorf("unexpected lockfile root.resolved: %v", lf.Root.Resolved)
	}
}

func TestManagerUpdatePartialPinsOtherDirectDepsAndUpdatesTargetPeer(t *testing.T) {
	reg := newMockNPMRegistry(t, map[string]mockPkgEntry{
		"a": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {
					Version:          "1.0.0",
					Dependencies:     map[string]string{"a-sub": "^1.0.0"},
					PeerDependencies: map[string]string{"a-peer": "^2.0.0"},
				},
			},
		},
		"a-sub": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {Version: "1.0.0"},
			},
		},
		"a-peer": {
			DistTags: map[string]string{"latest": "2.0.0"},
			Versions: map[string]mockVersionSpec{
				"2.0.0": {Version: "2.0.0"},
			},
		},
		"b": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {
					Version:      "1.0.0",
					Dependencies: map[string]string{"b-sub": "^1.0.0"},
				},
			},
		},
		"b-sub": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {Version: "1.0.0"},
			},
		},
	})

	cfg := isolateEnv(t, reg.server.URL)
	mgr := pkgmgr.NewManager(cfg)

	projDir := createProject(t, "partial-update-app", map[string]string{
		"a": "^1.0.0",
		"b": "^1.0.0",
	}, nil)
	if _, err := mgr.Install(context.Background(), projDir, false); err != nil {
		t.Fatalf("initial Install failed: %v", err)
	}

	// Publish newer versions for everything.
	reg.setPackage("a", mockPkgEntry{
		DistTags: map[string]string{"latest": "1.2.0"},
		Versions: map[string]mockVersionSpec{
			"1.0.0": {
				Version:          "1.0.0",
				Dependencies:     map[string]string{"a-sub": "^1.0.0"},
				PeerDependencies: map[string]string{"a-peer": "^2.0.0"},
			},
			"1.2.0": {
				Version:          "1.2.0",
				Dependencies:     map[string]string{"a-sub": "^1.0.0"},
				PeerDependencies: map[string]string{"a-peer": "^2.0.0"},
			},
		},
	})
	reg.setPackage("a-sub", mockPkgEntry{
		DistTags: map[string]string{"latest": "1.3.0"},
		Versions: map[string]mockVersionSpec{
			"1.0.0": {Version: "1.0.0"},
			"1.3.0": {Version: "1.3.0"},
		},
	})
	reg.setPackage("a-peer", mockPkgEntry{
		DistTags: map[string]string{"latest": "2.4.0"},
		Versions: map[string]mockVersionSpec{
			"2.0.0": {Version: "2.0.0"},
			"2.4.0": {Version: "2.4.0"},
		},
	})
	reg.setPackage("b", mockPkgEntry{
		DistTags: map[string]string{"latest": "1.9.0"},
		Versions: map[string]mockVersionSpec{
			"1.0.0": {
				Version:      "1.0.0",
				Dependencies: map[string]string{"b-sub": "^1.0.0"},
			},
			"1.9.0": {
				Version:      "1.9.0",
				Dependencies: map[string]string{"b-sub": "^1.0.0"},
			},
		},
	})
	reg.setPackage("b-sub", mockPkgEntry{
		DistTags: map[string]string{"latest": "1.5.0"},
		Versions: map[string]mockVersionSpec{
			"1.0.0": {Version: "1.0.0"},
			"1.5.0": {Version: "1.5.0"},
		},
	})

	res, err := mgr.Update(context.Background(), projDir, []string{"a"}, false)
	if err != nil {
		t.Fatalf("partial Update([a]) failed: %v", err)
	}
	if res.ManifestChanged {
		t.Error("expected ManifestChanged=false for partial in-range Update")
	}

	nm := filepath.Join(projDir, "node_modules")
	if got := readInstalledPkgVersion(t, filepath.Join(nm, "a")); got != "1.2.0" {
		t.Errorf("target a = %q, want 1.2.0", got)
	}
	if got := readInstalledPkgVersion(t, filepath.Join(nm, "a-sub")); got != "1.3.0" {
		t.Errorf("target transitive dep a-sub = %q, want 1.3.0", got)
	}
	if got := readInstalledPkgVersion(t, filepath.Join(nm, "a-peer")); got != "2.4.0" {
		t.Errorf("target auto-hoisted peer a-peer = %q, want 2.4.0", got)
	}
	if got := readInstalledPkgVersion(t, filepath.Join(nm, "b")); got != "1.0.0" {
		t.Errorf("unspecified direct dep b should stay pinned at 1.0.0, got %q", got)
	}
	if got := readInstalledPkgVersion(t, filepath.Join(nm, "b-sub")); got != "1.0.0" {
		t.Errorf("unspecified transitive dep b-sub should stay pinned at 1.0.0, got %q", got)
	}

	changeByName := make(map[string]pkgmgr.UpdateChange, len(res.Changes))
	for _, ch := range res.Changes {
		changeByName[ch.Name] = ch
	}
	if _, hasB := changeByName["b"]; hasB {
		t.Errorf("b must not be in Changes: %+v", res.Changes)
	}
	if _, hasBSub := changeByName["b-sub"]; hasBSub {
		t.Errorf("b-sub must not be in Changes: %+v", res.Changes)
	}
	if ch, ok := changeByName["a"]; !ok || ch.From != "1.0.0" || ch.To != "1.2.0" || !ch.Direct {
		t.Errorf("unexpected change for a: %+v", ch)
	}
	if ch, ok := changeByName["a-peer"]; !ok || ch.From != "2.0.0" || ch.To != "2.4.0" || ch.Direct {
		t.Errorf("unexpected change for a-peer: %+v", ch)
	}
	if ch, ok := changeByName["a-sub"]; !ok || ch.From != "1.0.0" || ch.To != "1.3.0" || ch.Direct {
		t.Errorf("unexpected change for a-sub: %+v", ch)
	}
}

func TestManagerUpdateLatestRewritesRangesAndPreservesTilde(t *testing.T) {
	reg := newMockNPMRegistry(t, map[string]mockPkgEntry{
		"tilde-pkg": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {Version: "1.0.0"},
			},
		},
		"caret-pkg": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {Version: "1.0.0"},
			},
		},
		"exact-pkg": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {Version: "1.0.0"},
			},
		},
		"range-pkg": {
			DistTags: map[string]string{"latest": "1.2.0"},
			Versions: map[string]mockVersionSpec{
				"1.2.0": {Version: "1.2.0"},
			},
		},
		"opt-peer": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {Version: "1.0.0"},
			},
		},
	})

	cfg := isolateEnv(t, reg.server.URL)
	mgr := pkgmgr.NewManager(cfg)

	projDir := t.TempDir()
	writePackageJSONRaw(t, projDir, `{
  "name": "latest-update-app",
  "version": "1.0.0",
  "dependencies": {
    "tilde-pkg": "~1.0.0",
    "caret-pkg": "^1.0.0"
  },
  "devDependencies": {
    "exact-pkg": "1.0.0",
    "range-pkg": ">=1.0.0 <2.0.0"
  },
  "peerDependencies": {
    "opt-peer": "^1.0.0"
  },
  "peerDependenciesMeta": {
    "opt-peer": {
      "optional": true
    }
  }
}
`)
	if _, err := mgr.Install(context.Background(), projDir, false); err != nil {
		t.Fatalf("initial Install failed: %v", err)
	}

	// Publish major versions for all packages.
	reg.setPackage("tilde-pkg", mockPkgEntry{
		DistTags: map[string]string{"latest": "2.3.4"},
		Versions: map[string]mockVersionSpec{
			"1.0.0": {Version: "1.0.0"},
			"2.3.4": {Version: "2.3.4"},
		},
	})
	reg.setPackage("caret-pkg", mockPkgEntry{
		DistTags: map[string]string{"latest": "3.1.0"},
		Versions: map[string]mockVersionSpec{
			"1.0.0": {Version: "1.0.0"},
			"3.1.0": {Version: "3.1.0"},
		},
	})
	reg.setPackage("exact-pkg", mockPkgEntry{
		DistTags: map[string]string{"latest": "4.0.0"},
		Versions: map[string]mockVersionSpec{
			"1.0.0": {Version: "1.0.0"},
			"4.0.0": {Version: "4.0.0"},
		},
	})
	reg.setPackage("range-pkg", mockPkgEntry{
		DistTags: map[string]string{"latest": "5.2.0"},
		Versions: map[string]mockVersionSpec{
			"1.2.0": {Version: "1.2.0"},
			"5.2.0": {Version: "5.2.0"},
		},
	})
	reg.setPackage("opt-peer", mockPkgEntry{
		DistTags: map[string]string{"latest": "9.0.0"},
		Versions: map[string]mockVersionSpec{
			"1.0.0": {Version: "1.0.0"},
			"9.0.0": {Version: "9.0.0"},
		},
	})

	res, err := mgr.Update(context.Background(), projDir, nil, true)
	if err != nil {
		t.Fatalf("Update(--latest) failed: %v", err)
	}
	if !res.ManifestChanged {
		t.Error("expected ManifestChanged=true for Update(--latest)")
	}

	pkgAfter, err := project.ReadPackageJSON(projDir)
	if err != nil {
		t.Fatalf("ReadPackageJSON: %v", err)
	}
	if pkgAfter.Dependencies["tilde-pkg"] != "~2.3.4" {
		t.Errorf("tilde-pkg range = %q, want ~2.3.4 (~ preserved)", pkgAfter.Dependencies["tilde-pkg"])
	}
	if pkgAfter.Dependencies["caret-pkg"] != "^3.1.0" {
		t.Errorf("caret-pkg range = %q, want ^3.1.0", pkgAfter.Dependencies["caret-pkg"])
	}
	if pkgAfter.DevDependencies["exact-pkg"] != "^4.0.0" {
		t.Errorf("exact-pkg range = %q, want ^4.0.0", pkgAfter.DevDependencies["exact-pkg"])
	}
	if pkgAfter.DevDependencies["range-pkg"] != "^5.2.0" {
		t.Errorf("range-pkg range = %q, want ^5.2.0", pkgAfter.DevDependencies["range-pkg"])
	}
	// Optional root peer must not be touched by default Update(nil, true).
	if pkgAfter.PeerDependencies["opt-peer"] != "^1.0.0" {
		t.Errorf("optional root peer range = %q, want ^1.0.0 (untouched)", pkgAfter.PeerDependencies["opt-peer"])
	}

	changeByName := make(map[string]pkgmgr.UpdateChange, len(res.Changes))
	for _, ch := range res.Changes {
		changeByName[ch.Name] = ch
	}
	if ch := changeByName["tilde-pkg"]; ch.OldRange != "~1.0.0" || ch.NewRange != "~2.3.4" || ch.From != "1.0.0" || ch.To != "2.3.4" {
		t.Errorf("unexpected tilde-pkg change: %+v", ch)
	}
	if ch := changeByName["exact-pkg"]; ch.OldRange != "1.0.0" || ch.NewRange != "^4.0.0" || ch.From != "1.0.0" || ch.To != "4.0.0" {
		t.Errorf("unexpected exact-pkg change: %+v", ch)
	}

	// Up-to-date no-op check immediately after --latest update.
	reg.resetCounts()
	noopRes, err := mgr.Update(context.Background(), projDir, nil, true)
	if err != nil {
		t.Fatalf("up-to-date Update failed: %v", err)
	}
	if len(noopRes.Changes) != 0 {
		t.Errorf("expected 0 changes when up to date, got %+v", noopRes.Changes)
	}
	if noopRes.ManifestChanged {
		t.Error("expected ManifestChanged=false when up to date")
	}
	if noopRes.Downloaded != 0 {
		t.Errorf("expected Downloaded=0 when up to date, got %d", noopRes.Downloaded)
	}

	// If node_modules is deleted while up to date, Update must still rebuild node_modules.
	nm := filepath.Join(projDir, "node_modules")
	if err := os.RemoveAll(nm); err != nil {
		t.Fatalf("remove node_modules: %v", err)
	}
	rebuildRes, err := mgr.Update(context.Background(), projDir, nil, false)
	if err != nil {
		t.Fatalf("Update rebuild missing node_modules failed: %v", err)
	}
	if len(rebuildRes.Changes) != 0 {
		t.Errorf("expected 0 changes on node_modules rebuild, got %+v", rebuildRes.Changes)
	}
	if got := readInstalledPkgVersion(t, filepath.Join(nm, "tilde-pkg")); got != "2.3.4" {
		t.Errorf("expected rebuilt node_modules/tilde-pkg=2.3.4, got %q", got)
	}
}

func TestManagerUpdateRejectsVersionSpecsAndUndeclaredPackages(t *testing.T) {
	reg := newMockNPMRegistry(t, map[string]mockPkgEntry{
		"foo": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {Version: "1.0.0"},
			},
		},
		"@scope/bar": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {Version: "1.0.0"},
			},
		},
	})

	cfg := isolateEnv(t, reg.server.URL)
	mgr := pkgmgr.NewManager(cfg)

	projDir := createProject(t, "update-errors-app", map[string]string{
		"foo":        "^1.0.0",
		"@scope/bar": "^1.0.0",
	}, nil)

	// Rejects @ver spec (unscoped and scoped) with "n1 add" hint.
	for _, spec := range []string{"foo@2.0.0", "@scope/bar@^1.0.0"} {
		_, err := mgr.Update(context.Background(), projDir, []string{spec}, false)
		if err == nil {
			t.Fatalf("expected Update(%q) to fail, got nil", spec)
		}
		if !strings.Contains(err.Error(), "n1 add") {
			t.Errorf("Update(%q) error = %q, want hint mentioning \"n1 add\"", spec, err.Error())
		}
	}

	// Rejects undeclared package with ErrPackageNotInManifest.
	_, err := mgr.Update(context.Background(), projDir, []string{"not-in-manifest"}, false)
	if err == nil {
		t.Fatal("expected Update(not-in-manifest) to fail, got nil")
	}
	if !errors.Is(err, pkgmgr.ErrPackageNotInManifest) {
		t.Errorf("expected ErrPackageNotInManifest, got: %v", err)
	}

	// Rejects empty package name.
	if _, err := mgr.Update(context.Background(), projDir, []string{"  "}, false); err == nil {
		t.Fatal("expected Update with whitespace name to fail")
	}
}

func TestManagerOutdatedAllSectionsSortingFilteringAndMissingLockfile(t *testing.T) {
	reg := newMockNPMRegistry(t, map[string]mockPkgEntry{
		"a-dep": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {Version: "1.0.0"},
			},
		},
		"b-dev": {
			DistTags: map[string]string{"latest": "2.0.0"},
			Versions: map[string]mockVersionSpec{
				"2.0.0": {Version: "2.0.0"},
			},
		},
		"c-opt": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {Version: "1.0.0"},
			},
		},
		"d-peer": {
			DistTags: map[string]string{"latest": "3.0.0"},
			Versions: map[string]mockVersionSpec{
				"3.0.0": {Version: "3.0.0"},
			},
		},
		"e-uptodate": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {Version: "1.0.0"},
			},
		},
		"@scope/pkg": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {Version: "1.0.0"},
			},
		},
	})

	cfg := isolateEnv(t, reg.server.URL)
	mgr := pkgmgr.NewManager(cfg)

	projDir := t.TempDir()
	writePackageJSONRaw(t, projDir, `{
  "name": "outdated-all-sections",
  "version": "1.0.0",
  "dependencies": {
    "a-dep": "^1.0.0",
    "e-uptodate": "^1.0.0",
    "@scope/pkg": "~1.0.0"
  },
  "devDependencies": {
    "b-dev": "^2.0.0"
  },
  "optionalDependencies": {
    "c-opt": "^1.0.0"
  },
  "peerDependencies": {
    "d-peer": "^3.0.0"
  }
}
`)

	// 1. Missing lockfile: Current MUST be "" while Wanted & Latest are still reported for all 6 deps.
	missingEntries, err := mgr.Outdated(context.Background(), projDir, nil)
	if err != nil {
		t.Fatalf("Outdated without n1.lock failed: %v", err)
	}
	if len(missingEntries) != 6 {
		t.Fatalf("len(entries) without lockfile = %d, want 6: %+v", len(missingEntries), missingEntries)
	}
	wantMissingOrder := []string{"@scope/pkg", "a-dep", "b-dev", "c-opt", "d-peer", "e-uptodate"}
	for i, wantName := range wantMissingOrder {
		if missingEntries[i].Name != wantName {
			t.Errorf("missingEntries[%d].Name = %q, want %q", i, missingEntries[i].Name, wantName)
		}
		if missingEntries[i].Current != "" {
			t.Errorf("missingEntries[%d].Current = %q, want empty string when lockfile missing", i, missingEntries[i].Current)
		}
	}

	// 2. Install current versions, then verify up-to-date returns empty list.
	if _, err := mgr.Install(context.Background(), projDir, false); err != nil {
		t.Fatalf("Install failed: %v", err)
	}
	upToDate, err := mgr.Outdated(context.Background(), projDir, nil)
	if err != nil {
		t.Fatalf("Outdated (up to date) failed: %v", err)
	}
	if len(upToDate) != 0 {
		t.Errorf("expected 0 outdated entries after fresh install, got %+v", upToDate)
	}

	// 3. Publish updates across all 4 sections (keeping e-uptodate unchanged).
	reg.setPackage("@scope/pkg", mockPkgEntry{
		DistTags: map[string]string{"latest": "1.2.0"},
		Versions: map[string]mockVersionSpec{
			"1.0.0": {Version: "1.0.0"},
			"1.0.5": {Version: "1.0.5"},
			"1.2.0": {Version: "1.2.0"},
		},
	})
	reg.setPackage("a-dep", mockPkgEntry{
		DistTags: map[string]string{"latest": "2.0.0"},
		Versions: map[string]mockVersionSpec{
			"1.0.0": {Version: "1.0.0"},
			"1.4.0": {Version: "1.4.0"},
			"2.0.0": {Version: "2.0.0"},
		},
	})
	reg.setPackage("b-dev", mockPkgEntry{
		// Current == Wanted (2.0.0), but Latest == 3.0.0 -> MUST appear!
		DistTags: map[string]string{"latest": "3.0.0"},
		Versions: map[string]mockVersionSpec{
			"2.0.0": {Version: "2.0.0"},
			"3.0.0": {Version: "3.0.0"},
		},
	})
	reg.setPackage("c-opt", mockPkgEntry{
		DistTags: map[string]string{"latest": "1.1.0"},
		Versions: map[string]mockVersionSpec{
			"1.0.0": {Version: "1.0.0"},
			"1.1.0": {Version: "1.1.0"},
		},
	})
	reg.setPackage("d-peer", mockPkgEntry{
		DistTags: map[string]string{"latest": "4.0.0"},
		Versions: map[string]mockVersionSpec{
			"3.0.0": {Version: "3.0.0"},
			"3.2.1": {Version: "3.2.1"},
			"4.0.0": {Version: "4.0.0"},
		},
	})

	entries, err := mgr.Outdated(context.Background(), projDir, nil)
	if err != nil {
		t.Fatalf("Outdated failed: %v", err)
	}
	want := []pkgmgr.OutdatedEntry{
		{Name: "@scope/pkg", Current: "1.0.0", Wanted: "1.0.5", Latest: "1.2.0", Declared: "~1.0.0", Type: "dependencies"},
		{Name: "a-dep", Current: "1.0.0", Wanted: "1.4.0", Latest: "2.0.0", Declared: "^1.0.0", Type: "dependencies"},
		{Name: "b-dev", Current: "2.0.0", Wanted: "2.0.0", Latest: "3.0.0", Declared: "^2.0.0", Type: "devDependencies"},
		{Name: "c-opt", Current: "1.0.0", Wanted: "1.1.0", Latest: "1.1.0", Declared: "^1.0.0", Type: "optionalDependencies"},
		{Name: "d-peer", Current: "3.0.0", Wanted: "3.2.1", Latest: "4.0.0", Declared: "^3.0.0", Type: "peerDependencies"},
	}
	if len(entries) != len(want) {
		t.Fatalf("len(entries) = %d, want %d:\ngot:  %+v\nwant: %+v", len(entries), len(want), entries, want)
	}
	for i := range want {
		if entries[i] != want[i] {
			t.Errorf("entries[%d] =\n  %+v\nwant:\n  %+v", i, entries[i], want[i])
		}
	}

	// 4. Filter by specific package names (pass in reverse order -> output still sorted ascending).
	filtered, err := mgr.Outdated(context.Background(), projDir, []string{"d-peer", "a-dep", "e-uptodate"})
	if err != nil {
		t.Fatalf("filtered Outdated failed: %v", err)
	}
	if len(filtered) != 2 || filtered[0].Name != "a-dep" || filtered[1].Name != "d-peer" {
		t.Errorf("unexpected filtered entries: %+v", filtered)
	}

	// 5. Error on undeclared package and on @ver spec.
	if _, err := mgr.Outdated(context.Background(), projDir, []string{"ghost-pkg"}); !errors.Is(err, pkgmgr.ErrPackageNotInManifest) {
		t.Errorf("Outdated(ghost-pkg) err = %v, want ErrPackageNotInManifest", err)
	}
	if _, err := mgr.Outdated(context.Background(), projDir, []string{"a-dep@^1.0.0"}); err == nil {
		t.Error("expected Outdated(a-dep@^1.0.0) to fail with version spec error")
	}

	// 6. Empty project returns empty slice without error.
	emptyDir := createProject(t, "empty-outdated-app", nil, nil)
	emptyEntries, err := mgr.Outdated(context.Background(), emptyDir, nil)
	if err != nil {
		t.Fatalf("Outdated on empty project failed: %v", err)
	}
	if emptyEntries == nil || len(emptyEntries) != 0 {
		t.Errorf("expected empty non-nil slice for empty project, got %#v", emptyEntries)
	}
}
