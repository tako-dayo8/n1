package pkgmgr_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tako-dayo8/n1/internal/lockfile"
	"github.com/tako-dayo8/n1/internal/pkgmgr"
	"github.com/tako-dayo8/n1/internal/platform"
	"github.com/tako-dayo8/n1/internal/project"
	"github.com/tako-dayo8/n1/internal/registry"
	"github.com/tako-dayo8/n1/internal/store"
)

func writePackageJSONRaw(t *testing.T, dir string, content string) string {
	t.Helper()
	path := filepath.Join(dir, project.PackageJSONFile)
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write package.json: %v", err)
	}
	return path
}

func TestManagerPeerDependenciesEndToEndInstallAddRemove(t *testing.T) {
	reg := newMockNPMRegistry(t, map[string]mockPkgEntry{
		"ui-plugin": {
			DistTags: map[string]string{"latest": "1.2.0"},
			Versions: map[string]mockVersionSpec{
				"1.2.0": {
					Version: "1.2.0",
					PeerDependencies: map[string]string{
						"react":      "^18.0.0",
						"react-dom":  "^18.0.0",
						"optional-p": "^1.0.0",
					},
					PeerDependenciesMeta: map[string]registry.PeerDepMeta{
						"optional-p": {Optional: true},
					},
				},
			},
		},
		"eslint-plugin": {
			DistTags: map[string]string{"latest": "2.0.0"},
			Versions: map[string]mockVersionSpec{
				"2.0.0": {
					Version: "2.0.0",
					PeerDependencies: map[string]string{
						"eslint":     "^9.0.0",
						"eslint-opt": "^1.0.0",
					},
					PeerDependenciesMeta: map[string]registry.PeerDepMeta{
						"eslint-opt": {Optional: true},
					},
				},
			},
		},
		"react": {
			DistTags: map[string]string{"latest": "18.3.1"},
			Versions: map[string]mockVersionSpec{
				"18.3.1": {
					Version:      "18.3.1",
					Dependencies: map[string]string{"loose-envify": "^1.4.0"},
				},
			},
		},
		"react-dom": {
			DistTags: map[string]string{"latest": "18.3.1"},
			Versions: map[string]mockVersionSpec{
				"18.3.1": {
					Version:          "18.3.1",
					PeerDependencies: map[string]string{"react": "^18.0.0"},
				},
			},
		},
		"loose-envify": {
			DistTags: map[string]string{"latest": "1.4.0"},
			Versions: map[string]mockVersionSpec{
				"1.4.0": {Version: "1.4.0"},
			},
		},
		"optional-p": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {Version: "1.0.0"},
			},
		},
		"eslint": {
			DistTags: map[string]string{"latest": "9.10.0"},
			Versions: map[string]mockVersionSpec{
				"9.10.0": {Version: "9.10.0"},
			},
		},
		"eslint-opt": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {Version: "1.0.0"},
			},
		},
	})

	cfg := isolateEnv(t, reg.server.URL)
	var progress bytes.Buffer
	mgr := pkgmgr.NewManager(cfg)
	mgr.ProgressWriter = &progress

	projDir := createProject(t, "peer-e2e-app", map[string]string{"ui-plugin": "^1.0.0"}, nil)
	pkgPath := filepath.Join(projDir, project.PackageJSONFile)
	origPkgBytes, err := os.ReadFile(pkgPath)
	if err != nil {
		t.Fatalf("read initial package.json: %v", err)
	}

	// 1. Install auto-resolves required peers (react, react-dom) and transitive dep (loose-envify),
	// skips optional peer (optional-p), writes n1.lock v3, and leaves package.json untouched.
	res, err := mgr.Install(context.Background(), projDir, false)
	if err != nil {
		t.Fatalf("Install failed: %v", err)
	}
	if res.FromLockfile {
		t.Error("expected FromLockfile=false on initial install")
	}
	if res.TotalPackages != 4 {
		t.Errorf("TotalPackages = %d, want 4 (ui-plugin, react, react-dom, loose-envify)", res.TotalPackages)
	}
	if got := reg.tarballDownloadCount("optional-p@1.0.0"); got != 0 {
		t.Errorf("optional peer optional-p must not be downloaded, got %d downloads", got)
	}

	afterInstallPkgBytes, err := os.ReadFile(pkgPath)
	if err != nil {
		t.Fatalf("read package.json after install: %v", err)
	}
	if string(afterInstallPkgBytes) != string(origPkgBytes) {
		t.Errorf("Install must not modify package.json:\ngot:\n%s\nwant:\n%s", afterInstallPkgBytes, origPkgBytes)
	}

	nm := filepath.Join(projDir, "node_modules")
	for pkgName, wantVer := range map[string]string{
		"ui-plugin":    "1.2.0",
		"react":        "18.3.1",
		"react-dom":    "18.3.1",
		"loose-envify": "1.4.0",
	} {
		if got := readInstalledPkgVersion(t, filepath.Join(nm, pkgName)); got != wantVer {
			t.Errorf("node_modules/%s version = %q, want %q", pkgName, got, wantVer)
		}
	}
	assertPathMissing(t, filepath.Join(nm, "optional-p"))

	lf, err := lockfile.Read(projDir)
	if err != nil {
		t.Fatalf("lockfile.Read: %v", err)
	}
	if lf.LockfileVersion != 3 {
		t.Errorf("lockfile_version = %d, want 3", lf.LockfileVersion)
	}
	if lf.Root.Resolved["react"] != "18.3.1" || lf.Root.Resolved["react-dom"] != "18.3.1" {
		t.Errorf("expected auto-resolved peers in root.resolved, got %v", lf.Root.Resolved)
	}
	pkgMap := lf.PackageMap()
	uiNode, ok := pkgMap["ui-plugin@1.2.0"]
	if !ok {
		t.Fatal("missing ui-plugin@1.2.0 in n1.lock")
	}
	if uiNode.PeerDependencies["react"] != "18.3.1" || uiNode.PeerDependencies["react-dom"] != "18.3.1" {
		t.Errorf("ui-plugin peer_dependencies = %v, want react=18.3.1, react-dom=18.3.1", uiNode.PeerDependencies)
	}
	if _, hasOpt := uiNode.PeerDependencies["optional-p"]; hasOpt {
		t.Errorf("optional-p should not appear in ui-plugin peer_dependencies: %v", uiNode.PeerDependencies)
	}

	// Frozen install succeeds cleanly from the v3 lockfile.
	reg.resetCounts()
	frozenRes, err := mgr.Install(context.Background(), projDir, true)
	if err != nil {
		t.Fatalf("frozen Install failed: %v", err)
	}
	if !frozenRes.FromLockfile {
		t.Error("expected frozen Install FromLockfile=true")
	}
	if reg.metaHits.Load() != 0 || reg.tarballHits.Load() != 0 {
		t.Errorf("frozen Install should hit zero network calls, got meta=%d tarball=%d", reg.metaHits.Load(), reg.tarballHits.Load())
	}

	// 2. Add a package with required & optional peer: peer auto-installed in node_modules/n1.lock, NOT written to package.json.
	addRes, err := mgr.Add(context.Background(), projDir, []string{"eslint-plugin"}, true)
	if err != nil {
		t.Fatalf("Add(eslint-plugin) failed: %v", err)
	}
	if addRes.TotalPackages != 6 {
		t.Errorf("Add TotalPackages = %d, want 6 (ui-plugin, react, react-dom, loose-envify, eslint-plugin, eslint)", addRes.TotalPackages)
	}
	if got := readInstalledPkgVersion(t, filepath.Join(nm, "eslint")); got != "9.10.0" {
		t.Errorf("node_modules/eslint = %q, want 9.10.0", got)
	}
	assertPathMissing(t, filepath.Join(nm, "eslint-opt"))

	pkgAfterAdd, err := project.ReadPackageJSON(projDir)
	if err != nil {
		t.Fatalf("ReadPackageJSON after Add: %v", err)
	}
	if pkgAfterAdd.DevDependencies["eslint-plugin"] != "^2.0.0" {
		t.Errorf("devDependencies[eslint-plugin] = %q, want ^2.0.0", pkgAfterAdd.DevDependencies["eslint-plugin"])
	}
	if _, leaked := pkgAfterAdd.Dependencies["eslint"]; leaked {
		t.Errorf("auto-resolved peer eslint leaked into dependencies: %v", pkgAfterAdd.Dependencies)
	}
	if _, leaked := pkgAfterAdd.DevDependencies["eslint"]; leaked {
		t.Errorf("auto-resolved peer eslint leaked into devDependencies: %v", pkgAfterAdd.DevDependencies)
	}
	if _, leaked := pkgAfterAdd.Dependencies["react"]; leaked {
		t.Errorf("auto-resolved peer react leaked into dependencies: %v", pkgAfterAdd.Dependencies)
	}

	// 3. Remove eslint-plugin prunes its orphaned auto-resolved peer eslint from n1.lock and node_modules.
	rmRes, err := mgr.Remove(context.Background(), projDir, []string{"eslint-plugin"})
	if err != nil {
		t.Fatalf("Remove(eslint-plugin) failed: %v", err)
	}
	if rmRes.TotalPackages != 4 {
		t.Errorf("Remove TotalPackages = %d, want 4", rmRes.TotalPackages)
	}
	assertPathMissing(t, filepath.Join(nm, "eslint-plugin"))
	assertPathMissing(t, filepath.Join(nm, "eslint"))
	if got := readInstalledPkgVersion(t, filepath.Join(nm, "react")); got != "18.3.1" {
		t.Errorf("react should remain installed after removing eslint-plugin, got %q", got)
	}

	lfAfterRm, err := lockfile.Read(projDir)
	if err != nil {
		t.Fatalf("lockfile.Read after Remove: %v", err)
	}
	if _, exists := lfAfterRm.PackageMap()["eslint@9.10.0"]; exists {
		t.Error("orphaned peer eslint@9.10.0 should be pruned from n1.lock")
	}
}

func TestManagerPeerDependencyIncompatibleWarningSucceeds(t *testing.T) {
	reg := newMockNPMRegistry(t, map[string]mockPkgEntry{
		"react": {
			DistTags: map[string]string{"latest": "18.3.1"},
			Versions: map[string]mockVersionSpec{
				"17.0.2": {Version: "17.0.2"},
				"18.3.1": {Version: "18.3.1"},
			},
		},
		"react-widget": {
			DistTags: map[string]string{"latest": "3.0.0"},
			Versions: map[string]mockVersionSpec{
				"3.0.0": {
					Version:          "3.0.0",
					PeerDependencies: map[string]string{"react": "^18.0.0"},
				},
			},
		},
		"another-widget": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {
					Version:          "1.0.0",
					PeerDependencies: map[string]string{"react": "^18.0.0"},
				},
			},
		},
	})

	cfg := isolateEnv(t, reg.server.URL)
	var progress bytes.Buffer
	mgr := pkgmgr.NewManager(cfg)
	mgr.ProgressWriter = &progress

	projDir := createProject(t, "peer-conflict-app", map[string]string{
		"react":        "17.0.2",
		"react-widget": "^3.0.0",
	}, nil)

	// Install MUST succeed, preserve react@17.0.2, and emit warning on ProgressWriter.
	res, err := mgr.Install(context.Background(), projDir, false)
	if err != nil {
		t.Fatalf("Install with incompatible peer should succeed, got error: %v", err)
	}
	if res.TotalPackages != 2 {
		t.Errorf("TotalPackages = %d, want 2 (react, react-widget)", res.TotalPackages)
	}
	if got := readInstalledPkgVersion(t, filepath.Join(projDir, "node_modules", "react")); got != "17.0.2" {
		t.Errorf("existing react should be preserved at 17.0.2, got %q", got)
	}
	out := progress.String()
	if !strings.Contains(out, "warning: unmet peer dependency:") ||
		!strings.Contains(out, "react-widget@3.0.0") ||
		!strings.Contains(out, "react@^18.0.0") ||
		!strings.Contains(out, "17.0.2") {
		t.Errorf("expected unmet peer warning on ProgressWriter, got:\n%s", out)
	}

	// Add with an incompatible existing peer also emits warning and succeeds.
	progress.Reset()
	if _, err := mgr.Add(context.Background(), projDir, []string{"another-widget"}, false); err != nil {
		t.Fatalf("Add(another-widget) should succeed despite peer mismatch: %v", err)
	}
	if !strings.Contains(progress.String(), "another-widget@1.0.0") {
		t.Errorf("expected unmet peer warning for another-widget@1.0.0 on ProgressWriter, got:\n%s", progress.String())
	}
}

func TestManagerRootPeerDependenciesAndRemoveRootPeer(t *testing.T) {
	reg := newMockNPMRegistry(t, map[string]mockPkgEntry{
		"react": {
			DistTags: map[string]string{"latest": "18.3.1"},
			Versions: map[string]mockVersionSpec{
				"18.3.1": {Version: "18.3.1"},
			},
		},
		"vue": {
			DistTags: map[string]string{"latest": "3.5.0"},
			Versions: map[string]mockVersionSpec{
				"3.5.0": {Version: "3.5.0"},
			},
		},
	})

	cfg := isolateEnv(t, reg.server.URL)
	mgr := pkgmgr.NewManager(cfg)

	projDir := t.TempDir()
	initialPkg := `{
  "name": "lib-with-root-peers",
  "version": "1.0.0",
  "peerDependencies": {
    "react": "^18.0.0",
    "vue": "^3.0.0"
  },
  "peerDependenciesMeta": {
    "vue": {
      "optional": true
    }
  }
}
`
	pkgPath := writePackageJSONRaw(t, projDir, initialPkg)

	res, err := mgr.Install(context.Background(), projDir, false)
	if err != nil {
		t.Fatalf("Install failed: %v", err)
	}
	if res.TotalPackages != 1 {
		t.Errorf("TotalPackages = %d, want 1 (react only; vue is optional peer)", res.TotalPackages)
	}
	nm := filepath.Join(projDir, "node_modules")
	if got := readInstalledPkgVersion(t, filepath.Join(nm, "react")); got != "18.3.1" {
		t.Errorf("node_modules/react = %q, want 18.3.1", got)
	}
	assertPathMissing(t, filepath.Join(nm, "vue"))
	if got := reg.tarballDownloadCount("vue@3.5.0"); got != 0 {
		t.Errorf("optional root peer vue must not be downloaded, got %d", got)
	}

	// package.json must remain untouched by Install.
	afterBytes, err := os.ReadFile(pkgPath)
	if err != nil {
		t.Fatalf("read package.json: %v", err)
	}
	if string(afterBytes) != initialPkg {
		t.Errorf("Install modified package.json unexpectedly:\n%s", afterBytes)
	}

	lf, err := lockfile.Read(projDir)
	if err != nil {
		t.Fatalf("lockfile.Read: %v", err)
	}
	if lf.LockfileVersion != 3 {
		t.Errorf("lockfile_version = %d, want 3", lf.LockfileVersion)
	}
	if lf.Root.PeerDependencies["react"] != "^18.0.0" || lf.Root.PeerDependencies["vue"] != "^3.0.0" {
		t.Errorf("n1.lock root.peer_dependencies = %v", lf.Root.PeerDependencies)
	}
	if !lf.Root.PeerDependenciesMeta["vue"].Optional {
		t.Errorf("n1.lock root.peer_dependencies_meta missing optional vue: %v", lf.Root.PeerDependenciesMeta)
	}

	// Remove can remove a package declared in root peerDependencies + peerDependenciesMeta.
	rmRes, err := mgr.Remove(context.Background(), projDir, []string{"react", "vue"})
	if err != nil {
		t.Fatalf("Remove(react, vue) failed: %v", err)
	}
	if rmRes.TotalPackages != 0 {
		t.Errorf("TotalPackages after removing all root peers = %d, want 0", rmRes.TotalPackages)
	}
	pkgAfterRm, err := project.ReadPackageJSON(projDir)
	if err != nil {
		t.Fatalf("ReadPackageJSON: %v", err)
	}
	if len(pkgAfterRm.PeerDependencies) != 0 || len(pkgAfterRm.PeerDependenciesMeta) != 0 {
		t.Errorf("expected empty peerDependencies & meta after remove, got peers=%v meta=%v",
			pkgAfterRm.PeerDependencies, pkgAfterRm.PeerDependenciesMeta)
	}
	assertPathMissing(t, filepath.Join(nm, "react"))
}

func TestManagerV2ToV3LockfileMigrationAndFrozenRejection(t *testing.T) {
	reg := newMockNPMRegistry(t, map[string]mockPkgEntry{
		"plugin-pkg": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {
					Version:          "1.0.0",
					PeerDependencies: map[string]string{"host-peer": "^2.0.0"},
				},
			},
		},
		"host-peer": {
			DistTags: map[string]string{"latest": "2.4.0"},
			Versions: map[string]mockVersionSpec{
				"2.4.0": {Version: "2.4.0"},
			},
		},
	})

	cfg := isolateEnv(t, reg.server.URL)
	var progress bytes.Buffer
	mgr := pkgmgr.NewManager(cfg)
	mgr.ProgressWriter = &progress

	projDir := createProject(t, "v2-migration-app", map[string]string{"plugin-pkg": "^1.0.0"}, nil)
	v2Lock := `lockfile_version = 2

[root]
name = "v2-migration-app"

[root.dependencies]
plugin-pkg = "^1.0.0"

[root.resolved]
plugin-pkg = "1.0.0"

[[packages]]
name = "plugin-pkg"
version = "1.0.0"
resolved = "` + reg.server.URL + `/tarballs/plugin-pkg/1.0.0.tgz"
`
	lockPath := filepath.Join(projDir, lockfile.LockfileName)
	if err := os.WriteFile(lockPath, []byte(v2Lock), 0o644); err != nil {
		t.Fatalf("write v2 n1.lock: %v", err)
	}

	const expectedNotice = "n1.lock uses version 2 (current is 3); re-resolving dependencies..."

	// 1. --frozen-lockfile MUST reject v2 lockfile with ErrFrozenLockfile + ErrUnsupportedVersion and leave v2 file intact.
	_, err := mgr.Install(context.Background(), projDir, true)
	if err == nil {
		t.Fatal("expected frozen Install on v2 n1.lock to fail, got nil")
	}
	if !errors.Is(err, pkgmgr.ErrFrozenLockfile) {
		t.Errorf("expected ErrFrozenLockfile, got: %v", err)
	}
	if !errors.Is(err, lockfile.ErrUnsupportedVersion) {
		t.Errorf("expected lockfile.ErrUnsupportedVersion, got: %v", err)
	}
	if !strings.Contains(err.Error(), "without --frozen-lockfile to regenerate it") {
		t.Errorf("expected regeneration guidance in error, got: %q", err.Error())
	}
	if strings.Contains(progress.String(), expectedNotice) {
		t.Errorf("frozen failure must not print non-frozen migration notice, got:\n%s", progress.String())
	}
	stillV2, err := os.ReadFile(lockPath)
	if err != nil {
		t.Fatalf("read n1.lock after frozen failure: %v", err)
	}
	if string(stillV2) != v2Lock {
		t.Error("v2 n1.lock was modified on failed frozen Install")
	}

	// 2. Non-frozen Install emits v2 -> v3 notice once, re-resolves with peerDependencies, and writes v3 n1.lock.
	progress.Reset()
	res, err := mgr.Install(context.Background(), projDir, false)
	if err != nil {
		t.Fatalf("non-frozen Install v2->v3 migration failed: %v", err)
	}
	if res.FromLockfile {
		t.Error("expected FromLockfile=false on v2->v3 migration")
	}
	if res.TotalPackages != 2 {
		t.Errorf("TotalPackages = %d, want 2 (plugin-pkg + auto-resolved host-peer)", res.TotalPackages)
	}
	if count := strings.Count(progress.String(), expectedNotice); count != 1 {
		t.Errorf("expected migration notice once, got %d in:\n%s", count, progress.String())
	}

	lf, err := lockfile.Read(projDir)
	if err != nil {
		t.Fatalf("lockfile.Read after v2->v3 migration: %v", err)
	}
	if lf.LockfileVersion != 3 {
		t.Errorf("lockfile_version = %d, want 3", lf.LockfileVersion)
	}
	if lf.Root.Resolved["host-peer"] != "2.4.0" {
		t.Errorf("expected migrated v3 lockfile to resolve host-peer@2.4.0, got %v", lf.Root.Resolved)
	}
	if got := readInstalledPkgVersion(t, filepath.Join(projDir, "node_modules", "host-peer")); got != "2.4.0" {
		t.Errorf("node_modules/host-peer = %q, want 2.4.0", got)
	}

	// 3. Subsequent Install uses v3 fast path and does not repeat migration notice.
	progress.Reset()
	res2, err := mgr.Install(context.Background(), projDir, false)
	if err != nil {
		t.Fatalf("subsequent Install failed: %v", err)
	}
	if !res2.FromLockfile {
		t.Error("expected FromLockfile=true after v3 migration")
	}
	if strings.Contains(progress.String(), expectedNotice) {
		t.Errorf("migration notice must not repeat:\n%s", progress.String())
	}
}

func TestBuildLinkerGraphIncludesPeerDependenciesAndSkipsSelfPeer(t *testing.T) {
	st := store.New(t.TempDir(), t.TempDir())
	host := platform.Platform{OS: "linux", CPU: "x64", Libc: "glibc"}

	pkgs := []lockfile.Package{
		{
			Name:    "plugin",
			Version: "1.0.0",
			PeerDependencies: map[string]string{
				"plugin":    "1.0.0", // self peer must not create self-edge
				"peer-only": "2.0.0",
			},
		},
		{
			Name:    "peer-only",
			Version: "2.0.0",
			Dependencies: map[string]string{
				"peer-sub": "1.0.0",
			},
		},
		{
			Name:    "peer-sub",
			Version: "1.0.0",
		},
	}

	// Even when peer-only is only referenced via PeerDependencies (not RootResolved),
	// BuildLinkerGraph must traverse PeerDependencies and include both peer-only and peer-sub.
	graph, _, err := pkgmgr.BuildLinkerGraph(
		map[string]string{"plugin": "1.0.0"},
		pkgs,
		st,
		host,
	)
	if err != nil {
		t.Fatalf("BuildLinkerGraph failed: %v", err)
	}
	if len(graph.Packages) != 3 {
		t.Fatalf("graph.Packages len = %d, want 3 (plugin, peer-only, peer-sub)", len(graph.Packages))
	}
	pluginNode := graph.Packages["plugin@1.0.0"]
	if _, hasSelf := pluginNode.Dependencies["plugin"]; hasSelf {
		t.Errorf("self-peer should not appear as child dependency: %v", pluginNode.Dependencies)
	}
	if pluginNode.Dependencies["peer-only"] != "2.0.0" {
		t.Errorf("plugin should link peer-only@2.0.0, got deps=%v", pluginNode.Dependencies)
	}
	if _, ok := graph.Packages["peer-sub@1.0.0"]; !ok {
		t.Error("expected transitive dep of peer (peer-sub@1.0.0) in linker graph")
	}
}
