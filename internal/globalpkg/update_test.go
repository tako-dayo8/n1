package globalpkg_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/pelletier/go-toml/v2"

	"github.com/tako-dayo8/n1/internal/globalpkg"
	"github.com/tako-dayo8/n1/internal/linker"
	"github.com/tako-dayo8/n1/internal/lockfile"
	"github.com/tako-dayo8/n1/internal/project"
	"github.com/tako-dayo8/n1/internal/registry"
)

func TestAddAutoResolvesPeerDependenciesAndLockfileV3(t *testing.T) {
	reg := newMockNPMRegistry(t, map[string]mockPkgEntry{
		"peer-cli": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {
					Version: "1.0.0",
					PeerDependencies: map[string]string{
						"peer-core":     "^1.0.0",
						"optional-peer": "^1.0.0",
					},
					PeerDependenciesMeta: map[string]registry.PeerDepMeta{
						"optional-peer": {Optional: true},
					},
					Bin:   map[string]string{"peer-cli": "bin/cli.js"},
					Files: map[string]string{"bin/cli.js": "#!/usr/bin/env node\nconsole.log('peer-cli 1.0.0');\n"},
				},
			},
		},
		"peer-core": {
			DistTags: map[string]string{"latest": "1.4.0"},
			Versions: map[string]mockVersionSpec{
				"1.4.0": {
					Version: "1.4.0",
					Dependencies: map[string]string{
						"peer-helper": "^2.0.0",
					},
					PeerDependencies: map[string]string{
						"peer-leaf": "^3.0.0",
					},
					Bin:   map[string]string{"peer-core-bin": "bin/core.js"},
					Files: map[string]string{"bin/core.js": "#!/usr/bin/env node\nconsole.log('peer-core');\n"},
				},
			},
		},
		"peer-helper": {
			DistTags: map[string]string{"latest": "2.1.0"},
			Versions: map[string]mockVersionSpec{
				"2.1.0": {
					Version: "2.1.0",
				},
			},
		},
		"peer-leaf": {
			DistTags: map[string]string{"latest": "3.2.0"},
			Versions: map[string]mockVersionSpec{
				"3.2.0": {
					Version: "3.2.0",
					Bin:     map[string]string{"peer-leaf-bin": "bin/leaf.js"},
					Files:   map[string]string{"bin/leaf.js": "#!/usr/bin/env node\nconsole.log('peer-leaf');\n"},
				},
			},
		},
		"optional-peer": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {
					Version: "1.0.0",
				},
			},
		},
		"conflict-cli": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {
					Version: "1.0.0",
					Dependencies: map[string]string{
						"shared-lib": "1.0.0",
						"strict-ext": "^1.0.0",
					},
					Bin:   map[string]string{"conflict-cli": "bin/cli.js"},
					Files: map[string]string{"bin/cli.js": "#!/usr/bin/env node\nconsole.log('conflict-cli 1.0.0');\n"},
				},
			},
		},
		"shared-lib": {
			DistTags: map[string]string{"latest": "2.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {Version: "1.0.0"},
				"2.0.0": {Version: "2.0.0"},
			},
		},
		"strict-ext": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {
					Version: "1.0.0",
					PeerDependencies: map[string]string{
						"shared-lib": "^2.0.0",
					},
				},
			},
		},
	})

	t.Run("auto_resolves_required_peers_and_writes_lockfile_v3", func(t *testing.T) {
		cfg := isolateConfig(t, reg.server.URL)
		var progress bytes.Buffer
		mgr := globalpkg.NewManager(cfg)
		mgr.ProgressWriter = &progress

		reg.resetCounts()
		res, err := mgr.Add(context.Background(), []string{"peer-cli"})
		if err != nil {
			t.Fatalf("Add(peer-cli): %v", err)
		}
		// peer-cli + peer-core + peer-helper + peer-leaf = 4 (optional-peer excluded).
		if res.Downloaded != 4 {
			t.Errorf("Downloaded = %d, want 4", res.Downloaded)
		}
		if got := reg.tarballDownloadCount("optional-peer@1.0.0"); got != 0 {
			t.Errorf("optional-peer should not be downloaded, got %d downloads", got)
		}

		// Only peer-cli's own bin is exposed globally; peer bins must stay isolated.
		assertGlobalBinExposed(t, cfg, "peer-cli", "peer-cli", "peer-cli 1.0.0")
		assertPathMissing(t, exposedBinPath(cfg, "peer-core-bin"))
		assertPathMissing(t, exposedBinPath(cfg, "peer-leaf-bin"))

		// All required peers and their transitive dependencies must be linked into isolated node_modules.
		pkgRoot := isolatedPkgDir(cfg, "peer-cli")
		nm := filepath.Join(pkgRoot, "node_modules")
		for name, wantVer := range map[string]string{
			"peer-cli":    "1.0.0",
			"peer-core":   "1.4.0",
			"peer-helper": "2.1.0",
			"peer-leaf":   "3.2.0",
		} {
			pkgMeta, err := project.ReadPackageJSON(filepath.Join(nm, name))
			if err != nil {
				t.Fatalf("ReadPackageJSON(%s): %v", name, err)
			}
			if pkgMeta.Version != wantVer {
				t.Errorf("linked %s version = %q, want %q", name, pkgMeta.Version, wantVer)
			}
		}
		assertPathMissing(t, filepath.Join(nm, "optional-peer"))

		// Isolated n1.lock must be v3 and record PeerDependencies.
		lf, err := lockfile.Read(pkgRoot)
		if err != nil {
			t.Fatalf("lockfile.Read(%s): %v", pkgRoot, err)
		}
		if lf.LockfileVersion != 3 {
			t.Errorf("lockfile_version = %d, want 3", lf.LockfileVersion)
		}
		if lf.Root.Resolved["peer-cli"] != "1.0.0" {
			t.Errorf("Root.Resolved[peer-cli] = %q, want 1.0.0", lf.Root.Resolved["peer-cli"])
		}
		if lf.Root.Resolved["peer-core"] != "1.4.0" {
			t.Errorf("Root.Resolved[peer-core] = %q, want 1.4.0", lf.Root.Resolved["peer-core"])
		}
		if lf.Root.Resolved["peer-leaf"] != "3.2.0" {
			t.Errorf("Root.Resolved[peer-leaf] = %q, want 3.2.0", lf.Root.Resolved["peer-leaf"])
		}
		pkgMap := lf.PackageMap()
		cliPkg, ok := pkgMap[lockfile.PackageKey("peer-cli", "1.0.0")]
		if !ok {
			t.Fatal("missing peer-cli@1.0.0 in lockfile")
		}
		if !reflect.DeepEqual(cliPkg.PeerDependencies, map[string]string{"peer-core": "1.4.0"}) {
			t.Errorf("peer-cli PeerDependencies = %v, want map[peer-core:1.4.0]", cliPkg.PeerDependencies)
		}
		corePkg, ok := pkgMap[lockfile.PackageKey("peer-core", "1.4.0")]
		if !ok {
			t.Fatal("missing peer-core@1.4.0 in lockfile")
		}
		if !reflect.DeepEqual(corePkg.PeerDependencies, map[string]string{"peer-leaf": "3.2.0"}) {
			t.Errorf("peer-core PeerDependencies = %v, want map[peer-leaf:3.2.0]", corePkg.PeerDependencies)
		}
	})

	t.Run("emits_peer_conflict_warning_to_progress_writer_and_succeeds", func(t *testing.T) {
		cfg := isolateConfig(t, reg.server.URL)
		var progress bytes.Buffer
		mgr := globalpkg.NewManager(cfg)
		mgr.ProgressWriter = &progress

		res, err := mgr.Add(context.Background(), []string{"conflict-cli"})
		if err != nil {
			t.Fatalf("Add(conflict-cli) should warn and continue, got error: %v", err)
		}
		if len(res.Installed) != 1 || res.Installed[0].Version != "1.0.0" {
			t.Fatalf("unexpected Installed = %+v", res.Installed)
		}

		out := progress.String()
		if !strings.Contains(strings.ToLower(out), "warning:") || !strings.Contains(out, "strict-ext@1.0.0") || !strings.Contains(out, "shared-lib") {
			t.Errorf("expected unmet peer dependency warning in ProgressWriter, got:\n%s", out)
		}

		// Lockfile v3 records the resolved (incompatible) peer version and shared-lib@1.0.0 is linked.
		pkgRoot := isolatedPkgDir(cfg, "conflict-cli")
		lf, err := lockfile.Read(pkgRoot)
		if err != nil {
			t.Fatalf("lockfile.Read: %v", err)
		}
		if lf.LockfileVersion != 3 {
			t.Errorf("lockfile_version = %d, want 3", lf.LockfileVersion)
		}
		extPkg, ok := lf.PackageMap()[lockfile.PackageKey("strict-ext", "1.0.0")]
		if !ok {
			t.Fatal("missing strict-ext@1.0.0 in lockfile")
		}
		if extPkg.PeerDependencies["shared-lib"] != "1.0.0" {
			t.Errorf("strict-ext PeerDependencies[shared-lib] = %q, want 1.0.0", extPkg.PeerDependencies["shared-lib"])
		}
	})

	t.Run("nil_progress_writer_does_not_panic_on_peer_warning", func(t *testing.T) {
		cfg := isolateConfig(t, reg.server.URL)
		mgr := globalpkg.NewManager(cfg)
		mgr.ProgressWriter = nil

		if _, err := mgr.Add(context.Background(), []string{"conflict-cli"}); err != nil {
			t.Fatalf("Add(conflict-cli) with nil ProgressWriter: %v", err)
		}
	})
}

func TestUpdateEmptyManifestAndValidation(t *testing.T) {
	reg := newMockNPMRegistry(t, map[string]mockPkgEntry{
		"alpha": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {
					Version: "1.0.0",
					Bin:     map[string]string{"alpha": "bin/alpha.js"},
					Files:   map[string]string{"bin/alpha.js": "#!/usr/bin/env node\nconsole.log('alpha 1.0.0');\n"},
				},
			},
		},
	})

	t.Run("empty_manifest_all_is_noop_offline", func(t *testing.T) {
		cfg := isolateConfig(t, reg.server.URL)
		mgr := globalpkg.NewManager(cfg)

		reg.resetCounts()
		res, err := mgr.Update(context.Background(), nil)
		if err != nil {
			t.Fatalf("Update(nil) on empty manifest: %v", err)
		}
		if res == nil {
			t.Fatal("expected non-nil UpdateResult")
		}
		if len(res.Updated) != 0 || len(res.UpToDate) != 0 || res.Downloaded != 0 {
			t.Errorf("expected empty UpdateResult, got %+v", res)
		}
		if reg.metaHits.Load() != 0 || reg.tarballHits.Load() != 0 {
			t.Errorf("expected 0 network calls on empty manifest, got meta=%d tarball=%d", reg.metaHits.Load(), reg.tarballHits.Load())
		}

		res2, err := mgr.Update(context.Background(), []string{})
		if err != nil {
			t.Fatalf("Update([]) on empty manifest: %v", err)
		}
		if len(res2.Updated) != 0 || len(res2.UpToDate) != 0 {
			t.Errorf("expected empty UpdateResult for empty slice, got %+v", res2)
		}
	})

	t.Run("empty_manifest_specific_name_returns_ErrPackageNotInstalled", func(t *testing.T) {
		cfg := isolateConfig(t, reg.server.URL)
		mgr := globalpkg.NewManager(cfg)

		reg.resetCounts()
		_, err := mgr.Update(context.Background(), []string{"alpha"})
		if !errors.Is(err, globalpkg.ErrPackageNotInstalled) {
			t.Fatalf("expected ErrPackageNotInstalled, got: %v", err)
		}
		if reg.metaHits.Load() != 0 {
			t.Errorf("expected 0 network calls when package is not installed, got %d", reg.metaHits.Load())
		}
	})

	t.Run("rejects_version_specs_empty_names_and_uninstalled_names", func(t *testing.T) {
		cfg := isolateConfig(t, reg.server.URL)
		mgr := globalpkg.NewManager(cfg)
		if _, err := mgr.Add(context.Background(), []string{"alpha"}); err != nil {
			t.Fatalf("Add(alpha): %v", err)
		}

		// Publish newer alpha so we can verify rejected calls never mutate alpha.
		reg.setPackage("alpha", mockPkgEntry{
			DistTags: map[string]string{"latest": "2.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {
					Version: "1.0.0",
					Bin:     map[string]string{"alpha": "bin/alpha.js"},
					Files:   map[string]string{"bin/alpha.js": "#!/usr/bin/env node\nconsole.log('alpha 1.0.0');\n"},
				},
				"2.0.0": {
					Version: "2.0.0",
					Bin:     map[string]string{"alpha": "bin/alpha.js"},
					Files:   map[string]string{"bin/alpha.js": "#!/usr/bin/env node\nconsole.log('alpha 2.0.0');\n"},
				},
			},
		})

		versionSpecs := []string{"alpha@2.0.0", "alpha@^2.0.0", "alpha@latest", "@scope/pkg@1.0.0"}
		for _, badSpec := range versionSpecs {
			reg.resetCounts()
			_, err := mgr.Update(context.Background(), []string{badSpec})
			if err == nil {
				t.Errorf("Update(%q): expected error for version spec, got nil", badSpec)
				continue
			}
			if !strings.Contains(err.Error(), "n1 add -g") {
				t.Errorf("Update(%q): expected error to hint 'n1 add -g', got: %v", badSpec, err)
			}
			if reg.metaHits.Load() != 0 {
				t.Errorf("Update(%q): expected 0 meta hits, got %d", badSpec, reg.metaHits.Load())
			}
		}

		for _, emptyName := range []string{"", "   "} {
			if _, err := mgr.Update(context.Background(), []string{emptyName}); err == nil {
				t.Errorf("Update(%q): expected error for empty name, got nil", emptyName)
			}
		}

		// Mixed installed + uninstalled batch must fail atomically before touching alpha.
		reg.resetCounts()
		_, err := mgr.Update(context.Background(), []string{"alpha", "nonexistent"})
		if !errors.Is(err, globalpkg.ErrPackageNotInstalled) {
			t.Fatalf("expected ErrPackageNotInstalled for mixed batch, got: %v", err)
		}
		if reg.metaHits.Load() != 0 {
			t.Errorf("expected 0 network calls on mixed uninstalled batch, got %d", reg.metaHits.Load())
		}

		// Verify alpha remained at 1.0.0.
		list, err := mgr.List()
		if err != nil {
			t.Fatalf("List: %v", err)
		}
		if len(list) != 1 || list[0].Version != "1.0.0" {
			t.Fatalf("alpha should remain unchanged at 1.0.0, got %+v", list)
		}
	})

	t.Run("nil_manager_nil_config_and_cancelled_context", func(t *testing.T) {
		var nilMgr *globalpkg.Manager
		if _, err := nilMgr.Update(context.Background(), nil); err == nil {
			t.Error("expected error for nil manager")
		}
		if _, err := (&globalpkg.Manager{}).Update(context.Background(), nil); err == nil {
			t.Error("expected error for nil config")
		}
		cfg := isolateConfig(t, reg.server.URL)
		mgr := globalpkg.NewManager(cfg)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if _, err := mgr.Update(ctx, nil); !errors.Is(err, context.Canceled) {
			t.Errorf("expected context.Canceled, got: %v", err)
		}
	})
}

func TestUpdateAllSpecificUpToDateAndObsoleteBins(t *testing.T) {
	reg := newMockNPMRegistry(t, map[string]mockPkgEntry{
		"alpha": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {
					Version: "1.0.0",
					Bin:     map[string]string{"alpha": "bin/alpha.js"},
					Files:   map[string]string{"bin/alpha.js": "#!/usr/bin/env node\nconsole.log('alpha 1.0.0');\n"},
				},
			},
		},
		"beta": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {
					Version: "1.0.0",
					Bin: map[string]string{
						"beta":        "bin/beta.js",
						"beta-legacy": "bin/legacy.js",
					},
					Files: map[string]string{
						"bin/beta.js":   "#!/usr/bin/env node\nconsole.log('beta 1.0.0');\n",
						"bin/legacy.js": "#!/usr/bin/env node\nconsole.log('beta-legacy 1.0.0');\n",
					},
				},
			},
		},
		"@scope/gamma": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {
					Version: "1.0.0",
					Bin:     map[string]string{"gamma": "bin/gamma.js"},
					Files:   map[string]string{"bin/gamma.js": "#!/usr/bin/env node\nconsole.log('gamma 1.0.0');\n"},
				},
			},
		},
	})

	cfg := isolateConfig(t, reg.server.URL)
	mgr := globalpkg.NewManager(cfg)

	// Install pinned older versions explicitly (Spec != "^1.0.0" for beta to verify Spec update too).
	if _, err := mgr.Add(context.Background(), []string{"alpha@1.0.0", "beta@1.0.0", "@scope/gamma"}); err != nil {
		t.Fatalf("initial Add: %v", err)
	}

	// Step 1: Already up to date healthy v3 packages must be skipped without downloads.
	reg.resetCounts()
	res, err := mgr.Update(context.Background(), nil)
	if err != nil {
		t.Fatalf("Update(nil) when already up to date: %v", err)
	}
	if len(res.Updated) != 0 {
		t.Errorf("Updated = %+v, want empty", res.Updated)
	}
	wantUpToDate := []string{"@scope/gamma", "alpha", "beta"}
	if !reflect.DeepEqual(res.UpToDate, wantUpToDate) {
		t.Errorf("UpToDate = %v, want %v", res.UpToDate, wantUpToDate)
	}
	if res.Downloaded != 0 || reg.tarballHits.Load() != 0 {
		t.Errorf("expected 0 downloads when up to date, got Downloaded=%d tarballHits=%d", res.Downloaded, reg.tarballHits.Load())
	}

	// Publish updates for alpha (adds new bin) and beta (drops beta-legacy, adds beta-v2).
	reg.setPackage("alpha", mockPkgEntry{
		DistTags: map[string]string{"latest": "1.2.0"},
		Versions: map[string]mockVersionSpec{
			"1.0.0": {
				Version: "1.0.0",
				Bin:     map[string]string{"alpha": "bin/alpha.js"},
				Files:   map[string]string{"bin/alpha.js": "#!/usr/bin/env node\nconsole.log('alpha 1.0.0');\n"},
			},
			"1.2.0": {
				Version: "1.2.0",
				Bin: map[string]string{
					"alpha":    "bin/alpha.js",
					"alpha-v2": "bin/alpha-v2.js",
				},
				Files: map[string]string{
					"bin/alpha.js":    "#!/usr/bin/env node\nconsole.log('alpha 1.2.0');\n",
					"bin/alpha-v2.js": "#!/usr/bin/env node\nconsole.log('alpha-v2 1.2.0');\n",
				},
			},
		},
	})
	reg.setPackage("beta", mockPkgEntry{
		DistTags: map[string]string{"latest": "2.0.0"},
		Versions: map[string]mockVersionSpec{
			"1.0.0": {
				Version: "1.0.0",
				Bin: map[string]string{
					"beta":        "bin/beta.js",
					"beta-legacy": "bin/legacy.js",
				},
				Files: map[string]string{
					"bin/beta.js":   "#!/usr/bin/env node\nconsole.log('beta 1.0.0');\n",
					"bin/legacy.js": "#!/usr/bin/env node\nconsole.log('beta-legacy 1.0.0');\n",
				},
			},
			"2.0.0": {
				Version: "2.0.0",
				Bin: map[string]string{
					"beta":    "bin/beta.js",
					"beta-v2": "bin/beta-v2.js",
				},
				Files: map[string]string{
					"bin/beta.js":    "#!/usr/bin/env node\nconsole.log('beta 2.0.0');\n",
					"bin/beta-v2.js": "#!/usr/bin/env node\nconsole.log('beta-v2 2.0.0');\n",
				},
			},
		},
	})

	// Step 2: Update only specific package ("alpha", with duplicate entry to test dedup).
	reg.resetCounts()
	res, err = mgr.Update(context.Background(), []string{"alpha", "alpha"})
	if err != nil {
		t.Fatalf("Update([alpha, alpha]): %v", err)
	}
	wantAlphaUpdate := []globalpkg.UpdateChange{
		{
			Name: "alpha",
			From: "1.0.0",
			To:   "1.2.0",
			Bins: []string{"alpha", "alpha-v2"},
		},
	}
	if !reflect.DeepEqual(res.Updated, wantAlphaUpdate) {
		t.Errorf("Updated = %+v, want %+v", res.Updated, wantAlphaUpdate)
	}
	if len(res.UpToDate) != 0 {
		t.Errorf("UpToDate = %v, want empty", res.UpToDate)
	}
	if res.Downloaded != 1 {
		t.Errorf("Downloaded = %d, want 1", res.Downloaded)
	}
	assertGlobalBinExposed(t, cfg, "alpha", "alpha", "alpha 1.2.0")
	assertGlobalBinExposed(t, cfg, "alpha", "alpha-v2", "alpha-v2 1.2.0")
	// beta must remain untouched at 1.0.0 with beta-legacy still exposed.
	assertGlobalBinExposed(t, cfg, "beta", "beta", "beta 1.0.0")
	assertGlobalBinExposed(t, cfg, "beta", "beta-legacy", "beta-legacy 1.0.0")

	// Step 3: Update all -> updates beta (cleaning up obsolete beta-legacy), skips @scope/gamma and alpha.
	reg.resetCounts()
	res, err = mgr.Update(context.Background(), nil)
	if err != nil {
		t.Fatalf("Update(nil): %v", err)
	}
	wantBetaUpdate := []globalpkg.UpdateChange{
		{
			Name: "beta",
			From: "1.0.0",
			To:   "2.0.0",
			Bins: []string{"beta", "beta-v2"},
		},
	}
	if !reflect.DeepEqual(res.Updated, wantBetaUpdate) {
		t.Errorf("Updated = %+v, want %+v", res.Updated, wantBetaUpdate)
	}
	if !reflect.DeepEqual(res.UpToDate, []string{"@scope/gamma", "alpha"}) {
		t.Errorf("UpToDate = %v, want [@scope/gamma alpha]", res.UpToDate)
	}
	assertGlobalBinExposed(t, cfg, "beta", "beta", "beta 2.0.0")
	assertGlobalBinExposed(t, cfg, "beta", "beta-v2", "beta-v2 2.0.0")
	assertPathMissing(t, exposedBinPath(cfg, "beta-legacy"))

	// Verify packages.toml has updated Version, Spec, and Bins for alpha and beta.
	entries, err := mgr.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	wantEntries := []globalpkg.InstalledEntry{
		{Name: "@scope/gamma", Spec: "^1.0.0", Version: "1.0.0", Bins: []string{"gamma"}},
		{Name: "alpha", Spec: "^1.2.0", Version: "1.2.0", Bins: []string{"alpha", "alpha-v2"}},
		{Name: "beta", Spec: "^2.0.0", Version: "2.0.0", Bins: []string{"beta", "beta-v2"}},
	}
	if !reflect.DeepEqual(entries, wantEntries) {
		t.Errorf("manifest entries = %+v, want %+v", entries, wantEntries)
	}

	// Verify isolated n1.lock for beta is v3 and points to 2.0.0.
	lf, err := lockfile.Read(isolatedPkgDir(cfg, "beta"))
	if err != nil {
		t.Fatalf("lockfile.Read(beta): %v", err)
	}
	if lf.LockfileVersion != lockfile.CurrentVersion || lf.Root.Resolved["beta"] != "2.0.0" {
		t.Errorf("beta lockfile = v%d resolved=%v, want v%d beta=2.0.0", lf.LockfileVersion, lf.Root.Resolved, lockfile.CurrentVersion)
	}
}

func TestUpdateRefreshesUnhealthyOrV2InstallAndResolvesNewPeers(t *testing.T) {
	reg := newMockNPMRegistry(t, map[string]mockPkgEntry{
		"tool": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {
					Version: "1.0.0",
					Bin:     map[string]string{"tool": "bin/tool.js"},
					Files:   map[string]string{"bin/tool.js": "#!/usr/bin/env node\nconsole.log('tool 1.0.0');\n"},
				},
			},
		},
		"peer-dep": {
			DistTags: map[string]string{"latest": "1.5.0"},
			Versions: map[string]mockVersionSpec{
				"1.5.0": {Version: "1.5.0"},
			},
		},
	})

	t.Run("v2_lockfile_at_same_version_triggers_refresh_to_v3", func(t *testing.T) {
		cfg := isolateConfig(t, reg.server.URL)
		mgr := globalpkg.NewManager(cfg)
		if _, err := mgr.Add(context.Background(), []string{"tool"}); err != nil {
			t.Fatalf("Add(tool): %v", err)
		}

		// Simulate a Phase 2 v2 lockfile inside the isolated package directory.
		lockPath := filepath.Join(isolatedPkgDir(cfg, "tool"), lockfile.LockfileName)
		raw, err := os.ReadFile(lockPath)
		if err != nil {
			t.Fatalf("read n1.lock: %v", err)
		}
		downgraded := strings.Replace(string(raw), "lockfile_version = 3", "lockfile_version = 2", 1)
		if downgraded == string(raw) {
			t.Fatalf("expected lockfile_version = 3 in %s", lockPath)
		}
		if err := os.WriteFile(lockPath, []byte(downgraded), 0o644); err != nil {
			t.Fatalf("write downgraded v2 lockfile: %v", err)
		}

		res, err := mgr.Update(context.Background(), []string{"tool"})
		if err != nil {
			t.Fatalf("Update([tool]): %v", err)
		}
		if len(res.Updated) != 1 || res.Updated[0].Name != "tool" || res.Updated[0].From != "1.0.0" || res.Updated[0].To != "1.0.0" {
			t.Errorf("expected tool refresh 1.0.0 -> 1.0.0, got Updated=%+v UpToDate=%v", res.Updated, res.UpToDate)
		}

		lf, err := lockfile.Read(isolatedPkgDir(cfg, "tool"))
		if err != nil {
			t.Fatalf("lockfile.Read after refresh: %v", err)
		}
		if lf.LockfileVersion != 3 {
			t.Errorf("lockfile_version after refresh = %d, want 3", lf.LockfileVersion)
		}

		// Second update should now skip as UpToDate.
		res2, err := mgr.Update(context.Background(), []string{"tool"})
		if err != nil {
			t.Fatalf("second Update([tool]): %v", err)
		}
		if len(res2.Updated) != 0 || !reflect.DeepEqual(res2.UpToDate, []string{"tool"}) {
			t.Errorf("expected UpToDate=[tool], got Updated=%+v UpToDate=%v", res2.Updated, res2.UpToDate)
		}
	})

	t.Run("missing_node_modules_triggers_repair", func(t *testing.T) {
		cfg := isolateConfig(t, reg.server.URL)
		mgr := globalpkg.NewManager(cfg)
		if _, err := mgr.Add(context.Background(), []string{"tool"}); err != nil {
			t.Fatalf("Add(tool): %v", err)
		}

		nmDir := filepath.Join(isolatedPkgDir(cfg, "tool"), "node_modules")
		if err := os.RemoveAll(nmDir); err != nil {
			t.Fatalf("remove isolated node_modules: %v", err)
		}

		res, err := mgr.Update(context.Background(), []string{"tool"})
		if err != nil {
			t.Fatalf("Update([tool]): %v", err)
		}
		if len(res.Updated) != 1 || res.Updated[0].Name != "tool" {
			t.Errorf("expected tool repair in Updated, got Updated=%+v UpToDate=%v", res.Updated, res.UpToDate)
		}
		if _, err := project.ReadPackageJSON(filepath.Join(nmDir, "tool")); err != nil {
			t.Errorf("expected isolated node_modules/tool to be restored: %v", err)
		}
	})

	t.Run("update_auto_resolves_newly_added_peer_dependency", func(t *testing.T) {
		cfg := isolateConfig(t, reg.server.URL)
		mgr := globalpkg.NewManager(cfg)
		if _, err := mgr.Add(context.Background(), []string{"tool"}); err != nil {
			t.Fatalf("Add(tool): %v", err)
		}

		reg.setPackage("tool", mockPkgEntry{
			DistTags: map[string]string{"latest": "2.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {
					Version: "1.0.0",
					Bin:     map[string]string{"tool": "bin/tool.js"},
					Files:   map[string]string{"bin/tool.js": "#!/usr/bin/env node\nconsole.log('tool 1.0.0');\n"},
				},
				"2.0.0": {
					Version: "2.0.0",
					PeerDependencies: map[string]string{
						"peer-dep": "^1.0.0",
					},
					Bin:   map[string]string{"tool": "bin/tool.js"},
					Files: map[string]string{"bin/tool.js": "#!/usr/bin/env node\nconsole.log('tool 2.0.0');\n"},
				},
			},
		})

		res, err := mgr.Update(context.Background(), []string{"tool"})
		if err != nil {
			t.Fatalf("Update([tool]) to 2.0.0 with peer: %v", err)
		}
		if len(res.Updated) != 1 || res.Updated[0].To != "2.0.0" {
			t.Fatalf("unexpected Updated = %+v", res.Updated)
		}

		pkgRoot := isolatedPkgDir(cfg, "tool")
		peerMeta, err := project.ReadPackageJSON(filepath.Join(pkgRoot, "node_modules", "peer-dep"))
		if err != nil {
			t.Fatalf("expected peer-dep to be linked in isolated node_modules: %v", err)
		}
		if peerMeta.Version != "1.5.0" {
			t.Errorf("peer-dep version = %q, want 1.5.0", peerMeta.Version)
		}
		lf, err := lockfile.Read(pkgRoot)
		if err != nil {
			t.Fatalf("lockfile.Read: %v", err)
		}
		toolPkg := lf.PackageMap()[lockfile.PackageKey("tool", "2.0.0")]
		if toolPkg.PeerDependencies["peer-dep"] != "1.5.0" {
			t.Errorf("tool@2.0.0 PeerDependencies[peer-dep] = %q, want 1.5.0", toolPkg.PeerDependencies["peer-dep"])
		}
	})
}

type hookLinker struct {
	base      linker.Linker
	afterLink func(projectDir string)
}

func (h *hookLinker) Link(projectDir string, graph linker.Graph) error {
	if err := h.base.Link(projectDir, graph); err != nil {
		return err
	}
	if h.afterLink != nil {
		h.afterLink(projectDir)
	}
	return nil
}

func TestUpdateRollbackSafetyOnFailure(t *testing.T) {
	t.Run("tarball_failure_leaves_existing_packages_untouched", func(t *testing.T) {
		reg := newMockNPMRegistry(t, map[string]mockPkgEntry{
			"good": {
				DistTags: map[string]string{"latest": "1.0.0"},
				Versions: map[string]mockVersionSpec{
					"1.0.0": {
						Version: "1.0.0",
						Bin:     map[string]string{"good": "bin/good.js"},
						Files:   map[string]string{"bin/good.js": "#!/usr/bin/env node\nconsole.log('good 1.0.0');\n"},
					},
				},
			},
			"broken": {
				DistTags: map[string]string{"latest": "1.0.0"},
				Versions: map[string]mockVersionSpec{
					"1.0.0": {
						Version: "1.0.0",
						Bin:     map[string]string{"broken": "bin/broken.js"},
						Files:   map[string]string{"bin/broken.js": "#!/usr/bin/env node\nconsole.log('broken 1.0.0');\n"},
					},
				},
			},
		})

		cfg := isolateConfig(t, reg.server.URL)
		mgr := globalpkg.NewManager(cfg)
		if _, err := mgr.Add(context.Background(), []string{"good", "broken"}); err != nil {
			t.Fatalf("initial Add: %v", err)
		}

		// Publish good@2.0.0 and broken@2.0.0 (HTTP 500 tarball).
		reg.setPackage("good", mockPkgEntry{
			DistTags: map[string]string{"latest": "2.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {
					Version: "1.0.0",
					Bin:     map[string]string{"good": "bin/good.js"},
					Files:   map[string]string{"bin/good.js": "#!/usr/bin/env node\nconsole.log('good 1.0.0');\n"},
				},
				"2.0.0": {
					Version: "2.0.0",
					Bin:     map[string]string{"good": "bin/good.js"},
					Files:   map[string]string{"bin/good.js": "#!/usr/bin/env node\nconsole.log('good 2.0.0');\n"},
				},
			},
		})
		reg.setPackage("broken", mockPkgEntry{
			DistTags: map[string]string{"latest": "2.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {
					Version: "1.0.0",
					Bin:     map[string]string{"broken": "bin/broken.js"},
					Files:   map[string]string{"bin/broken.js": "#!/usr/bin/env node\nconsole.log('broken 1.0.0');\n"},
				},
				"2.0.0": {
					Version:       "2.0.0",
					Bin:           map[string]string{"broken": "bin/broken.js"},
					Files:         map[string]string{"bin/broken.js": "#!/usr/bin/env node\nconsole.log('broken 2.0.0');\n"},
					TarballStatus: http.StatusInternalServerError,
				},
			},
		})

		if _, err := mgr.Update(context.Background(), nil); err == nil {
			t.Fatal("expected Update to fail when broken@2.0.0 tarball returns 500")
		}

		// Neither good nor broken may have been mutated.
		entries, err := mgr.List()
		if err != nil {
			t.Fatalf("List: %v", err)
		}
		for _, e := range entries {
			if e.Version != "1.0.0" {
				t.Errorf("package %s version = %q after failed batch update, want 1.0.0", e.Name, e.Version)
			}
		}
		assertGlobalBinExposed(t, cfg, "good", "good", "good 1.0.0")
		assertGlobalBinExposed(t, cfg, "broken", "broken", "broken 1.0.0")
	})

	t.Run("reserved_bin_in_new_version_rejected_without_mutating_old_version", func(t *testing.T) {
		reg := newMockNPMRegistry(t, map[string]mockPkgEntry{
			"safe-cli": {
				DistTags: map[string]string{"latest": "1.0.0"},
				Versions: map[string]mockVersionSpec{
					"1.0.0": {
						Version: "1.0.0",
						Bin:     map[string]string{"safe-cli": "bin/cli.js"},
						Files:   map[string]string{"bin/cli.js": "#!/usr/bin/env node\nconsole.log('safe-cli 1.0.0');\n"},
					},
				},
			},
		})

		cfg := isolateConfig(t, reg.server.URL)
		mgr := globalpkg.NewManager(cfg)
		if _, err := mgr.Add(context.Background(), []string{"safe-cli"}); err != nil {
			t.Fatalf("Add(safe-cli): %v", err)
		}

		reg.setPackage("safe-cli", mockPkgEntry{
			DistTags: map[string]string{"latest": "2.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {
					Version: "1.0.0",
					Bin:     map[string]string{"safe-cli": "bin/cli.js"},
					Files:   map[string]string{"bin/cli.js": "#!/usr/bin/env node\nconsole.log('safe-cli 1.0.0');\n"},
				},
				"2.0.0": {
					Version: "2.0.0",
					Bin:     map[string]string{"safe-cli": "bin/cli.js", "npm": "bin/npm.js"},
					Files: map[string]string{
						"bin/cli.js": "#!/usr/bin/env node\nconsole.log('safe-cli 2.0.0');\n",
						"bin/npm.js": "#!/usr/bin/env node\n",
					},
				},
			},
		})

		_, err := mgr.Update(context.Background(), []string{"safe-cli"})
		if !errors.Is(err, globalpkg.ErrReservedBinName) {
			t.Fatalf("expected ErrReservedBinName, got: %v", err)
		}
		assertGlobalBinExposed(t, cfg, "safe-cli", "safe-cli", "safe-cli 1.0.0")
		entries, err := mgr.List()
		if err != nil {
			t.Fatalf("List: %v", err)
		}
		if len(entries) != 1 || entries[0].Version != "1.0.0" {
			t.Errorf("safe-cli should stay at 1.0.0, got %+v", entries)
		}
	})

	t.Run("commit_phase_manifest_write_failure_rolls_back_dir_and_bins", func(t *testing.T) {
		if runtime.GOOS == "windows" || os.Geteuid() == 0 {
			t.Skip("chmod read-only directory test requires non-root Unix")
		}

		reg := newMockNPMRegistry(t, map[string]mockPkgEntry{
			"roll-cli": {
				DistTags: map[string]string{"latest": "1.0.0"},
				Versions: map[string]mockVersionSpec{
					"1.0.0": {
						Version: "1.0.0",
						Bin:     map[string]string{"roll-old": "bin/old.js"},
						Files:   map[string]string{"bin/old.js": "#!/usr/bin/env node\nconsole.log('roll 1.0.0');\n"},
					},
				},
			},
		})

		cfg := isolateConfig(t, reg.server.URL)
		mgr := globalpkg.NewManager(cfg)
		if _, err := mgr.Add(context.Background(), []string{"roll-cli"}); err != nil {
			t.Fatalf("Add(roll-cli): %v", err)
		}

		reg.setPackage("roll-cli", mockPkgEntry{
			DistTags: map[string]string{"latest": "2.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {
					Version: "1.0.0",
					Bin:     map[string]string{"roll-old": "bin/old.js"},
					Files:   map[string]string{"bin/old.js": "#!/usr/bin/env node\nconsole.log('roll 1.0.0');\n"},
				},
				"2.0.0": {
					Version: "2.0.0",
					Bin:     map[string]string{"roll-new": "bin/new.js"},
					Files:   map[string]string{"bin/new.js": "#!/usr/bin/env node\nconsole.log('roll 2.0.0');\n"},
				},
			},
		})

		// Make cfg.GlobalDir() read-only after staging succeeds so writeManifest fails during commit.
		globalDir := cfg.GlobalDir()
		t.Cleanup(func() { _ = os.Chmod(globalDir, 0o755) })
		mgr.Linker = &hookLinker{
			base: linker.NewHoistedLinker(),
			afterLink: func(_ string) {
				_ = os.Chmod(globalDir, 0o555)
			},
		}

		_, err := mgr.Update(context.Background(), []string{"roll-cli"})
		_ = os.Chmod(globalDir, 0o755)
		if err == nil {
			t.Fatal("expected Update to fail when packages.toml directory is read-only")
		}

		// Rollback must restore isolated dir (1.0.0), restore roll-old bin, remove roll-new bin, and preserve manifest.
		assertGlobalBinExposed(t, cfg, "roll-cli", "roll-old", "roll 1.0.0")
		assertPathMissing(t, exposedBinPath(cfg, "roll-new"))

		pkgMeta, err := project.ReadPackageJSON(filepath.Join(isolatedPkgDir(cfg, "roll-cli"), "node_modules", "roll-cli"))
		if err != nil {
			t.Fatalf("ReadPackageJSON after rollback: %v", err)
		}
		if pkgMeta.Version != "1.0.0" {
			t.Errorf("isolated roll-cli version after rollback = %q, want 1.0.0", pkgMeta.Version)
		}

		entries, err := mgr.List()
		if err != nil {
			t.Fatalf("List after rollback: %v", err)
		}
		want := []globalpkg.InstalledEntry{
			{Name: "roll-cli", Spec: "^1.0.0", Version: "1.0.0", Bins: []string{"roll-old"}},
		}
		if !reflect.DeepEqual(entries, want) {
			t.Errorf("manifest after rollback = %+v, want %+v", entries, want)
		}
	})
}

func TestOutdatedEmptyManifestAndValidation(t *testing.T) {
	reg := newMockNPMRegistry(t, map[string]mockPkgEntry{
		"alpha": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {Version: "1.0.0"},
			},
		},
	})

	t.Run("empty_manifest_returns_non_nil_empty_slice_offline", func(t *testing.T) {
		cfg := isolateConfig(t, reg.server.URL)
		mgr := globalpkg.NewManager(cfg)

		reg.resetCounts()
		out, err := mgr.Outdated(context.Background(), nil)
		if err != nil {
			t.Fatalf("Outdated(nil) on empty manifest: %v", err)
		}
		if out == nil {
			t.Fatal("expected non-nil empty slice, got nil")
		}
		if len(out) != 0 {
			t.Errorf("len(out) = %d, want 0", len(out))
		}
		rawJSON, err := json.Marshal(out)
		if err != nil {
			t.Fatalf("json.Marshal(out): %v", err)
		}
		if string(rawJSON) != "[]" {
			t.Errorf("json.Marshal(out) = %s, want []", string(rawJSON))
		}
		if reg.metaHits.Load() != 0 {
			t.Errorf("expected 0 network calls on empty manifest, got %d", reg.metaHits.Load())
		}
	})

	t.Run("validation_errors_and_uninstalled_packages", func(t *testing.T) {
		cfg := isolateConfig(t, reg.server.URL)
		mgr := globalpkg.NewManager(cfg)
		if _, err := mgr.Add(context.Background(), []string{"alpha"}); err != nil {
			t.Fatalf("Add(alpha): %v", err)
		}

		reg.resetCounts()
		if _, err := mgr.Outdated(context.Background(), []string{"missing-pkg"}); !errors.Is(err, globalpkg.ErrPackageNotInstalled) {
			t.Fatalf("expected ErrPackageNotInstalled, got: %v", err)
		}
		if _, err := mgr.Outdated(context.Background(), []string{"alpha", "missing-pkg"}); !errors.Is(err, globalpkg.ErrPackageNotInstalled) {
			t.Fatalf("expected ErrPackageNotInstalled for mixed batch, got: %v", err)
		}
		if _, err := mgr.Outdated(context.Background(), []string{"alpha@1.0.0"}); err == nil {
			t.Fatal("expected error for version spec in Outdated")
		}
		if _, err := mgr.Outdated(context.Background(), []string{""}); err == nil {
			t.Fatal("expected error for empty package name in Outdated")
		}
		if reg.metaHits.Load() != 0 {
			t.Errorf("expected 0 network calls on validation errors, got %d", reg.metaHits.Load())
		}

		var nilMgr *globalpkg.Manager
		if _, err := nilMgr.Outdated(context.Background(), nil); err == nil {
			t.Error("expected error for nil manager")
		}
		if _, err := (&globalpkg.Manager{}).Outdated(context.Background(), nil); err == nil {
			t.Error("expected error for nil config")
		}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if _, err := mgr.Outdated(ctx, nil); !errors.Is(err, context.Canceled) {
			t.Errorf("expected context.Canceled, got: %v", err)
		}
	})
}

func TestOutdatedFieldsFilteringSortingAndDistTagMatchingPackageName(t *testing.T) {
	reg := newMockNPMRegistry(t, map[string]mockPkgEntry{
		"zeta": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {Version: "1.0.0"},
			},
		},
		"alpha": {
			DistTags: map[string]string{"latest": "1.2.0"},
			Versions: map[string]mockVersionSpec{
				"1.2.0": {Version: "1.2.0"},
			},
		},
		"beta": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {Version: "1.0.0"},
			},
		},
		"@scope/delta": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {Version: "1.0.0"},
			},
		},
		"next": {
			DistTags: map[string]string{
				"latest": "15.0.0",
				"next":   "15.1.0-canary.1",
			},
			Versions: map[string]mockVersionSpec{
				"15.0.0":          {Version: "15.0.0"},
				"15.1.0-canary.1": {Version: "15.1.0-canary.1"},
			},
		},
	})

	cfg := isolateConfig(t, reg.server.URL)
	mgr := globalpkg.NewManager(cfg)

	// Install packages in unsorted order with different spec styles.
	if _, err := mgr.Add(context.Background(), []string{
		"zeta@^1.0.0",
		"alpha@^1.0.0",
		"beta",
		"@scope/delta@~1.0.0",
		"next@next",
	}); err != nil {
		t.Fatalf("initial Add: %v", err)
	}

	// Publish newer versions and advance the "next" dist-tag on the "next" package.
	reg.setPackage("zeta", mockPkgEntry{
		DistTags: map[string]string{"latest": "2.1.0"},
		Versions: map[string]mockVersionSpec{
			"1.0.0": {Version: "1.0.0"},
			"1.3.0": {Version: "1.3.0"},
			"2.1.0": {Version: "2.1.0"},
		},
	})
	reg.setPackage("alpha", mockPkgEntry{
		DistTags: map[string]string{"latest": "2.0.0"},
		Versions: map[string]mockVersionSpec{
			"1.2.0": {Version: "1.2.0"},
			"2.0.0": {Version: "2.0.0"},
		},
	})
	reg.setPackage("@scope/delta", mockPkgEntry{
		DistTags: map[string]string{"latest": "1.2.0"},
		Versions: map[string]mockVersionSpec{
			"1.0.0": {Version: "1.0.0"},
			"1.0.5": {Version: "1.0.5"},
			"1.2.0": {Version: "1.2.0"},
		},
	})
	reg.setPackage("next", mockPkgEntry{
		DistTags: map[string]string{
			"latest": "15.0.0",
			"next":   "15.1.0-canary.2",
		},
		Versions: map[string]mockVersionSpec{
			"15.0.0":          {Version: "15.0.0"},
			"15.1.0-canary.1": {Version: "15.1.0-canary.1"},
			"15.1.0-canary.2": {Version: "15.1.0-canary.2"},
		},
	})

	// All outdated packages must be sorted deterministically ascending by Name; beta (up-to-date) omitted.
	out, err := mgr.Outdated(context.Background(), nil)
	if err != nil {
		t.Fatalf("Outdated(nil): %v", err)
	}
	want := []globalpkg.OutdatedEntry{
		{
			Name:     "@scope/delta",
			Current:  "1.0.0",
			Wanted:   "1.0.5",
			Latest:   "1.2.0",
			Declared: "~1.0.0",
			Type:     "global",
		},
		{
			Name:     "alpha",
			Current:  "1.2.0",
			Wanted:   "1.2.0",
			Latest:   "2.0.0",
			Declared: "^1.0.0",
			Type:     "global",
		},
		{
			Name:     "next",
			Current:  "15.1.0-canary.1",
			Wanted:   "15.1.0-canary.2",
			Latest:   "15.0.0",
			Declared: "next",
			Type:     "global",
		},
		{
			Name:     "zeta",
			Current:  "1.0.0",
			Wanted:   "1.3.0",
			Latest:   "2.1.0",
			Declared: "^1.0.0",
			Type:     "global",
		},
	}
	if !reflect.DeepEqual(out, want) {
		t.Fatalf("Outdated(nil) =\n%+v\nwant:\n%+v", out, want)
	}

	// Verify JSON schema keys match SPEC_PHASE3.md §4.2.
	encoded, err := json.Marshal(out)
	if err != nil {
		t.Fatalf("json.Marshal(out): %v", err)
	}
	var decoded []map[string]any
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatalf("json.Unmarshal(out): %v", err)
	}
	if len(decoded) != len(want) {
		t.Fatalf("JSON array len = %d, want %d", len(decoded), len(want))
	}
	for _, item := range decoded {
		if item["type"] != "global" {
			t.Errorf("JSON entry type = %v, want global", item["type"])
		}
		for _, key := range []string{"name", "current", "wanted", "latest", "declared", "type"} {
			if _, ok := item[key]; !ok {
				t.Errorf("JSON entry missing key %q: %+v", key, item)
			}
		}
	}

	// Filtering by specific names fetches only those packages and sorts deterministically.
	reg.resetCounts()
	filtered, err := mgr.Outdated(context.Background(), []string{"zeta", "next", "zeta"})
	if err != nil {
		t.Fatalf("Outdated([zeta, next, zeta]): %v", err)
	}
	if !reflect.DeepEqual(filtered, []globalpkg.OutdatedEntry{want[2], want[3]}) {
		t.Errorf("filtered Outdated = %+v, want [next, zeta]", filtered)
	}
	if got := reg.metaHits.Load(); got != 2 {
		t.Errorf("expected exactly 2 metadata fetches for filtered Outdated, got %d", got)
	}

	// Filtering on an up-to-date package returns non-nil empty slice.
	upToDateOnly, err := mgr.Outdated(context.Background(), []string{"beta"})
	if err != nil {
		t.Fatalf("Outdated([beta]): %v", err)
	}
	if upToDateOnly == nil || len(upToDateOnly) != 0 {
		t.Errorf("Outdated([beta]) = %#v, want non-nil empty slice", upToDateOnly)
	}
}

func TestOutdatedSpecEdgeCases(t *testing.T) {
	reg := newMockNPMRegistry(t, map[string]mockPkgEntry{
		"empty-spec": {
			DistTags: map[string]string{"latest": "2.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {Version: "1.0.0"},
				"2.0.0": {Version: "2.0.0"},
			},
		},
		"next": {
			DistTags: map[string]string{
				"latest": "15.0.0",
				"next":   "15.1.0-canary.2",
			},
			Versions: map[string]mockVersionSpec{
				"15.0.0":          {Version: "15.0.0"},
				"15.1.0-canary.1": {Version: "15.1.0-canary.1"},
				"15.1.0-canary.2": {Version: "15.1.0-canary.2"},
			},
		},
		"unpublished-range": {
			DistTags: map[string]string{"latest": "2.0.0"},
			Versions: map[string]mockVersionSpec{
				"2.0.0": {Version: "2.0.0"},
			},
		},
	})

	cfg := isolateConfig(t, reg.server.URL)
	if err := cfg.EnsureDirs(); err != nil {
		t.Fatalf("EnsureDirs: %v", err)
	}

	// Write a hand-crafted manifest covering:
	// 1) empty Spec ("") -> Wanted equals Latest
	// 2) full spec form ("next@next") -> dist-tag "next" resolves Wanted
	// 3) range with no remaining matching versions ("^0.9.0") -> Wanted falls back to Current
	mf := globalpkg.Manifest{
		ManifestVersion: globalpkg.CurrentManifestVersion,
		Packages: []globalpkg.InstalledEntry{
			{Name: "empty-spec", Spec: "", Version: "1.0.0", Bins: []string{}},
			{Name: "next", Spec: "next@next", Version: "15.1.0-canary.1", Bins: []string{}},
			{Name: "unpublished-range", Spec: "^0.9.0", Version: "0.9.1", Bins: []string{}},
		},
	}
	raw, err := toml.Marshal(&mf)
	if err != nil {
		t.Fatalf("toml.Marshal: %v", err)
	}
	if err := os.WriteFile(cfg.GlobalManifestFile(), raw, 0o644); err != nil {
		t.Fatalf("write manifest: %v", err)
	}

	mgr := globalpkg.NewManager(cfg)
	out, err := mgr.Outdated(context.Background(), nil)
	if err != nil {
		t.Fatalf("Outdated(nil): %v", err)
	}
	want := []globalpkg.OutdatedEntry{
		{
			Name:     "empty-spec",
			Current:  "1.0.0",
			Wanted:   "2.0.0",
			Latest:   "2.0.0",
			Declared: "",
			Type:     "global",
		},
		{
			Name:     "next",
			Current:  "15.1.0-canary.1",
			Wanted:   "15.1.0-canary.2",
			Latest:   "15.0.0",
			Declared: "next@next",
			Type:     "global",
		},
		{
			Name:     "unpublished-range",
			Current:  "0.9.1",
			Wanted:   "0.9.1",
			Latest:   "2.0.0",
			Declared: "^0.9.0",
			Type:     "global",
		},
	}
	if !reflect.DeepEqual(out, want) {
		t.Errorf("Outdated(nil) =\n%+v\nwant:\n%+v", out, want)
	}
}
