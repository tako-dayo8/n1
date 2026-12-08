package pkgmgr_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha512"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/tako-dayo8/n1/internal/config"
	"github.com/tako-dayo8/n1/internal/lockfile"
	"github.com/tako-dayo8/n1/internal/pkgmgr"
	"github.com/tako-dayo8/n1/internal/project"
	"github.com/tako-dayo8/n1/internal/registry"
	"github.com/tako-dayo8/n1/internal/store"
)

type mockVersionSpec struct {
	Version       string
	Dependencies  map[string]string
	Bin           any // string or map[string]string
	Files         map[string]string
	TamperTarball bool
	TarballStatus int
}

type mockPkgEntry struct {
	DistTags map[string]string
	Versions map[string]mockVersionSpec
}

type builtTarball struct {
	bytes     []byte
	integrity string
	status    int
}

type mockNPMRegistry struct {
	t        *testing.T
	server   *httptest.Server
	mu       sync.RWMutex
	packages map[string]mockPkgEntry
	tarballs map[string]builtTarball // "<name>@<version>" -> tarball

	metaHits    atomic.Int64
	tarballHits atomic.Int64
}

func newMockNPMRegistry(t *testing.T, pkgs map[string]mockPkgEntry) *mockNPMRegistry {
	t.Helper()

	r := &mockNPMRegistry{
		t:        t,
		packages: make(map[string]mockPkgEntry, len(pkgs)),
		tarballs: make(map[string]builtTarball),
	}

	for name, entry := range pkgs {
		r.packages[name] = entry
		for ver, spec := range entry.Versions {
			v := spec.Version
			if v == "" {
				v = ver
			}
			tgz := buildMockTarball(t, name, v, spec.Files)
			sum := sha512.Sum512(tgz)
			integrity := "sha512-" + base64.StdEncoding.EncodeToString(sum[:])

			served := tgz
			if spec.TamperTarball {
				served = append([]byte(nil), tgz...)
				served[len(served)-1] ^= 0xff
			}
			r.tarballs[name+"@"+v] = builtTarball{
				bytes:     served,
				integrity: integrity,
				status:    spec.TarballStatus,
			}
		}
	}

	r.server = httptest.NewUnstartedServer(http.HandlerFunc(r.handleHTTP))
	r.server.Start()
	t.Cleanup(r.server.Close)
	return r
}

func (r *mockNPMRegistry) resetCounts() {
	r.metaHits.Store(0)
	r.tarballHits.Store(0)
}

func (r *mockNPMRegistry) handleHTTP(w http.ResponseWriter, req *http.Request) {
	if strings.HasPrefix(req.URL.Path, "/tarballs/") {
		r.tarballHits.Add(1)
		// Path format: /tarballs/<encodedName>/<version>.tgz
		trimmed := strings.TrimPrefix(req.URL.Path, "/tarballs/")
		idx := strings.LastIndex(trimmed, "/")
		if idx <= 0 {
			http.NotFound(w, req)
			return
		}
		encodedName := trimmed[:idx]
		fileName := trimmed[idx+1:]
		if !strings.HasSuffix(fileName, ".tgz") {
			http.NotFound(w, req)
			return
		}
		pkgName := config.DecodePackageName(encodedName)
		ver := strings.TrimSuffix(fileName, ".tgz")

		r.mu.RLock()
		tb, ok := r.tarballs[pkgName+"@"+ver]
		r.mu.RUnlock()
		if !ok {
			http.NotFound(w, req)
			return
		}
		if tb.status != 0 && tb.status != http.StatusOK {
			w.WriteHeader(tb.status)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = w.Write(tb.bytes)
		return
	}

	r.metaHits.Add(1)
	if gotAccept := req.Header.Get("Accept"); gotAccept != registry.AbbreviatedAcceptHeader {
		http.Error(w, fmt.Sprintf("unexpected Accept header %q", gotAccept), http.StatusBadRequest)
		return
	}

	pkgName := strings.TrimPrefix(req.URL.Path, "/")
	if strings.HasPrefix(pkgName, "@") && !strings.Contains(req.URL.EscapedPath(), "%2f") && !strings.Contains(req.URL.EscapedPath(), "%2F") {
		http.Error(w, fmt.Sprintf("scoped package path %q must encode slash as %%2f", req.URL.EscapedPath()), http.StatusBadRequest)
		return
	}

	r.mu.RLock()
	entry, ok := r.packages[pkgName]
	r.mu.RUnlock()
	if !ok {
		http.NotFound(w, req)
		return
	}

	etag := fmt.Sprintf(`"mock-%s"`, config.EncodePackageName(pkgName))
	if req.Header.Get("If-None-Match") == etag {
		w.Header().Set("ETag", etag)
		w.WriteHeader(http.StatusNotModified)
		return
	}

	type rawDist struct {
		Tarball   string `json:"tarball"`
		Integrity string `json:"integrity"`
	}
	type rawVersion struct {
		Name         string            `json:"name"`
		Version      string            `json:"version"`
		Dependencies map[string]string `json:"dependencies,omitempty"`
		Bin          any               `json:"bin,omitempty"`
		Dist         rawDist           `json:"dist"`
	}
	type rawMeta struct {
		Name     string                `json:"name"`
		DistTags map[string]string     `json:"dist-tags,omitempty"`
		Versions map[string]rawVersion `json:"versions"`
	}

	meta := rawMeta{
		Name:     pkgName,
		DistTags: entry.DistTags,
		Versions: make(map[string]rawVersion, len(entry.Versions)),
	}
	for ver, spec := range entry.Versions {
		v := spec.Version
		if v == "" {
			v = ver
		}
		tb := r.tarballs[pkgName+"@"+v]
		tarballURL := fmt.Sprintf("%s/tarballs/%s/%s.tgz", r.server.URL, config.EncodePackageName(pkgName), v)
		meta.Versions[v] = rawVersion{
			Name:         pkgName,
			Version:      v,
			Dependencies: spec.Dependencies,
			Bin:          spec.Bin,
			Dist: rawDist{
				Tarball:   tarballURL,
				Integrity: tb.integrity,
			},
		}
	}

	payload, err := json.Marshal(meta)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("ETag", etag)
	_, _ = w.Write(payload)
}

func buildMockTarball(t *testing.T, pkgName, version string, files map[string]string) []byte {
	t.Helper()

	var buf bytes.Buffer
	gzw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gzw)

	allFiles := make(map[string]string, len(files)+2)
	for k, v := range files {
		allFiles[k] = v
	}
	if _, hasPkg := allFiles["package.json"]; !hasPkg {
		pkgJSON, err := json.Marshal(map[string]any{
			"name":    pkgName,
			"version": version,
		})
		if err != nil {
			t.Fatalf("marshal tarball package.json: %v", err)
		}
		allFiles["package.json"] = string(pkgJSON) + "\n"
	}
	if _, hasIndex := allFiles["index.js"]; !hasIndex {
		allFiles["index.js"] = fmt.Sprintf("module.exports = { name: %q, version: %q };\n", pkgName, version)
	}

	if err := tw.WriteHeader(&tar.Header{
		Name:     "package/",
		Typeflag: tar.TypeDir,
		Mode:     0o755,
	}); err != nil {
		t.Fatalf("write root dir tar header: %v", err)
	}

	for relPath, content := range allFiles {
		data := []byte(content)
		if err := tw.WriteHeader(&tar.Header{
			Name:     "package/" + strings.TrimPrefix(relPath, "/"),
			Typeflag: tar.TypeReg,
			Mode:     0o644,
			Size:     int64(len(data)),
		}); err != nil {
			t.Fatalf("write tar header %q: %v", relPath, err)
		}
		if _, err := tw.Write(data); err != nil {
			t.Fatalf("write tar body %q: %v", relPath, err)
		}
	}

	if err := tw.Close(); err != nil {
		t.Fatalf("close tar writer: %v", err)
	}
	if err := gzw.Close(); err != nil {
		t.Fatalf("close gzip writer: %v", err)
	}
	return buf.Bytes()
}

func isolateEnv(t *testing.T, registryURL string) *config.Config {
	t.Helper()

	home := t.TempDir()
	n1Home := filepath.Join(t.TempDir(), "n1-home")
	t.Setenv("HOME", home)
	t.Setenv("SHELL", "/bin/bash")
	t.Setenv(config.EnvHome, n1Home)
	t.Setenv(config.EnvRegistry, registryURL)
	t.Setenv(config.EnvNodeMirror, "http://127.0.0.1:1")

	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("config.Load(): %v", err)
	}
	return cfg
}

func createProject(t *testing.T, name string, deps, devDeps map[string]string) string {
	t.Helper()

	dir := t.TempDir()
	pkg := &project.PackageJSON{
		Name:            name,
		Version:         "1.0.0",
		Private:         true,
		Dependencies:    deps,
		DevDependencies: devDeps,
	}
	if err := project.WritePackageJSON(dir, pkg); err != nil {
		t.Fatalf("WritePackageJSON: %v", err)
	}
	return dir
}

func readInstalledPkgVersion(t *testing.T, pkgDir string) string {
	t.Helper()
	pkg, err := project.ReadPackageJSON(pkgDir)
	if err != nil {
		t.Fatalf("ReadPackageJSON(%q): %v", pkgDir, err)
	}
	return pkg.Version
}

func assertPathMissing(t *testing.T, p string) {
	t.Helper()
	if _, err := os.Lstat(p); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("expected %q not to exist, lstat err: %v", p, err)
	}
}

func TestManagerAdd(t *testing.T) {
	reg := newMockNPMRegistry(t, map[string]mockPkgEntry{
		"lodash": {
			DistTags: map[string]string{"latest": "4.17.21"},
			Versions: map[string]mockVersionSpec{
				"4.17.20": {Version: "4.17.20"},
				"4.17.21": {Version: "4.17.21"},
			},
		},
		"my-cli": {
			DistTags: map[string]string{"latest": "1.2.0"},
			Versions: map[string]mockVersionSpec{
				"1.2.0": {
					Version: "1.2.0",
					Bin:     map[string]string{"my-cli": "bin/cli.js"},
					Files: map[string]string{
						"bin/cli.js": "#!/usr/bin/env node\nconsole.log('my-cli 1.2.0');\n",
					},
				},
			},
		},
		"@scope/tool": {
			DistTags: map[string]string{"latest": "2.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {Version: "1.0.0"},
				"1.2.3": {
					Version: "1.2.3",
					Bin:     "bin/tool.js",
					Files: map[string]string{
						"bin/tool.js": "#!/usr/bin/env node\nconsole.log('tool 1.2.3');\n",
					},
				},
				"2.0.0": {Version: "2.0.0"},
			},
		},
		"tampered-pkg": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {
					Version:       "1.0.0",
					TamperTarball: true,
				},
			},
		},
	})

	t.Run("bare spec, explicit scoped range, bin symlink, and -D move between sections", func(t *testing.T) {
		cfg := isolateEnv(t, reg.server.URL)
		var progress bytes.Buffer
		mgr := pkgmgr.NewManager(cfg)
		mgr.ProgressWriter = &progress

		projDir := createProject(t, "add-app", nil, nil)
		subDir := filepath.Join(projDir, "src", "nested")
		if err := os.MkdirAll(subDir, 0o755); err != nil {
			t.Fatalf("mkdir subDir: %v", err)
		}

		// 1. Add bare specs (lodash, my-cli) from nested subdirectory.
		res, err := mgr.Add(context.Background(), subDir, []string{"lodash", "my-cli"}, false)
		if err != nil {
			t.Fatalf("Add(lodash, my-cli): %v", err)
		}
		if res.ProjectDir != projDir {
			t.Errorf("res.ProjectDir = %q, want %q", res.ProjectDir, projDir)
		}
		if res.Added["lodash"] != "^4.17.21" {
			t.Errorf("Added[lodash] = %q, want %q", res.Added["lodash"], "^4.17.21")
		}
		if res.Added["my-cli"] != "^1.2.0" {
			t.Errorf("Added[my-cli] = %q, want %q", res.Added["my-cli"], "^1.2.0")
		}
		if res.TotalPackages != 2 {
			t.Errorf("TotalPackages = %d, want 2", res.TotalPackages)
		}
		if res.Downloaded != 2 {
			t.Errorf("Downloaded = %d, want 2", res.Downloaded)
		}

		pkg, err := project.ReadPackageJSON(projDir)
		if err != nil {
			t.Fatalf("ReadPackageJSON: %v", err)
		}
		if pkg.Dependencies["lodash"] != "^4.17.21" {
			t.Errorf("package.json dependencies[lodash] = %q, want ^4.17.21", pkg.Dependencies["lodash"])
		}
		if pkg.Dependencies["my-cli"] != "^1.2.0" {
			t.Errorf("package.json dependencies[my-cli] = %q, want ^1.2.0", pkg.Dependencies["my-cli"])
		}
		if len(pkg.DevDependencies) != 0 {
			t.Errorf("expected empty devDependencies, got %v", pkg.DevDependencies)
		}

		// Verify n1.lock written and matches manifest.
		lf, err := lockfile.Read(projDir)
		if err != nil {
			t.Fatalf("lockfile.Read: %v", err)
		}
		if !lf.MatchesManifest(pkg) {
			t.Error("expected n1.lock to match package.json after Add")
		}
		if lf.Root.Resolved["lodash"] != "4.17.21" {
			t.Errorf("lockfile root.resolved[lodash] = %q, want 4.17.21", lf.Root.Resolved["lodash"])
		}

		// Verify hoisted node_modules and .bin executable symlink.
		if ver := readInstalledPkgVersion(t, filepath.Join(projDir, "node_modules", "lodash")); ver != "4.17.21" {
			t.Errorf("installed lodash version = %q, want 4.17.21", ver)
		}
		if ver := readInstalledPkgVersion(t, filepath.Join(projDir, "node_modules", "my-cli")); ver != "1.2.0" {
			t.Errorf("installed my-cli version = %q, want 1.2.0", ver)
		}

		binLink := filepath.Join(projDir, "node_modules", ".bin", "my-cli")
		if runtime.GOOS != "windows" {
			linfo, err := os.Lstat(binLink)
			if err != nil {
				t.Fatalf("lstat %s: %v", binLink, err)
			}
			if linfo.Mode()&os.ModeSymlink == 0 {
				t.Errorf("expected %s to be a symlink, got mode %v", binLink, linfo.Mode())
			}
			statInfo, err := os.Stat(binLink)
			if err != nil {
				t.Fatalf("stat %s: %v", binLink, err)
			}
			if statInfo.Mode().Perm()&0o111 == 0 {
				t.Errorf("expected bin target %s to be executable, mode %v", binLink, statInfo.Mode().Perm())
			}
		}

		// 2. Add explicit scoped range as devDependency (-D): @scope/tool@^1.0.0 -> resolves 1.2.3 (not 2.0.0).
		res2, err := mgr.Add(context.Background(), projDir, []string{"@scope/tool@^1.0.0"}, true)
		if err != nil {
			t.Fatalf("Add(@scope/tool@^1.0.0, dev): %v", err)
		}
		if res2.Added["@scope/tool"] != "^1.0.0" {
			t.Errorf("Added[@scope/tool] = %q, want ^1.0.0", res2.Added["@scope/tool"])
		}
		if res2.TotalPackages != 3 {
			t.Errorf("TotalPackages = %d, want 3", res2.TotalPackages)
		}

		pkg, err = project.ReadPackageJSON(projDir)
		if err != nil {
			t.Fatalf("ReadPackageJSON after dev add: %v", err)
		}
		if pkg.DevDependencies["@scope/tool"] != "^1.0.0" {
			t.Errorf("devDependencies[@scope/tool] = %q, want ^1.0.0", pkg.DevDependencies["@scope/tool"])
		}
		if ver := readInstalledPkgVersion(t, filepath.Join(projDir, "node_modules", "@scope", "tool")); ver != "1.2.3" {
			t.Errorf("installed @scope/tool version = %q, want 1.2.3", ver)
		}
		if runtime.GOOS != "windows" {
			toolBin := filepath.Join(projDir, "node_modules", ".bin", "tool")
			if _, err := os.Stat(toolBin); err != nil {
				t.Errorf("expected scoped package string bin %s to exist: %v", toolBin, err)
			}
		}

		// 3. Move lodash from dependencies -> devDependencies via saveDev=true.
		if _, err := mgr.Add(context.Background(), projDir, []string{"lodash"}, true); err != nil {
			t.Fatalf("Add(lodash, dev) to move section: %v", err)
		}
		pkg, err = project.ReadPackageJSON(projDir)
		if err != nil {
			t.Fatalf("ReadPackageJSON after move: %v", err)
		}
		if _, inDeps := pkg.Dependencies["lodash"]; inDeps {
			t.Errorf("expected lodash to be removed from dependencies when added with -D; deps=%v", pkg.Dependencies)
		}
		if pkg.DevDependencies["lodash"] != "^4.17.21" {
			t.Errorf("expected lodash in devDependencies as ^4.17.21, got %q", pkg.DevDependencies["lodash"])
		}

		lf, err = lockfile.Read(projDir)
		if err != nil {
			t.Fatalf("lockfile.Read after move: %v", err)
		}
		if !lf.MatchesManifest(pkg) {
			t.Error("expected n1.lock to match package.json after moving lodash to devDependencies")
		}
	})

	t.Run("failed add on 404 leaves package.json unchanged", func(t *testing.T) {
		cfg := isolateEnv(t, reg.server.URL)
		mgr := pkgmgr.NewManager(cfg)

		projDir := createProject(t, "fail-404", map[string]string{"lodash": "^4.17.21"}, nil)
		pkgPath := filepath.Join(projDir, project.PackageJSONFile)
		before, err := os.ReadFile(pkgPath)
		if err != nil {
			t.Fatalf("read package.json before: %v", err)
		}

		_, err = mgr.Add(context.Background(), projDir, []string{"does-not-exist"}, false)
		if err == nil {
			t.Fatal("expected Add of nonexistent package to fail, got nil")
		}
		if !errors.Is(err, registry.ErrPackageNotFound) {
			t.Errorf("expected error wrapping registry.ErrPackageNotFound, got: %v", err)
		}

		after, err := os.ReadFile(pkgPath)
		if err != nil {
			t.Fatalf("read package.json after: %v", err)
		}
		if !bytes.Equal(before, after) {
			t.Errorf("package.json was modified on 404 failure!\nbefore:\n%s\nafter:\n%s", before, after)
		}
		assertPathMissing(t, filepath.Join(projDir, lockfile.LockfileName))
	})

	t.Run("failed add on tampered tarball integrity mismatch leaves package.json unchanged", func(t *testing.T) {
		cfg := isolateEnv(t, reg.server.URL)
		mgr := pkgmgr.NewManager(cfg)

		projDir := createProject(t, "fail-integrity", nil, nil)
		pkgPath := filepath.Join(projDir, project.PackageJSONFile)
		before, err := os.ReadFile(pkgPath)
		if err != nil {
			t.Fatalf("read package.json before: %v", err)
		}

		_, err = mgr.Add(context.Background(), projDir, []string{"tampered-pkg"}, false)
		if err == nil {
			t.Fatal("expected Add of tampered tarball package to fail, got nil")
		}
		if !errors.Is(err, store.ErrIntegrityMismatch) {
			t.Errorf("expected error wrapping store.ErrIntegrityMismatch, got: %v", err)
		}

		after, err := os.ReadFile(pkgPath)
		if err != nil {
			t.Fatalf("read package.json after: %v", err)
		}
		if !bytes.Equal(before, after) {
			t.Errorf("package.json was modified on integrity failure!\nbefore:\n%s\nafter:\n%s", before, after)
		}
		assertPathMissing(t, filepath.Join(projDir, lockfile.LockfileName))
		assertPathMissing(t, filepath.Join(projDir, "node_modules"))
	})
}

func TestManagerInstall(t *testing.T) {
	reg := newMockNPMRegistry(t, map[string]mockPkgEntry{
		"alpha": {
			DistTags: map[string]string{"latest": "1.1.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {Version: "1.0.0", Dependencies: map[string]string{"util": "^1.0.0"}},
				"1.1.0": {Version: "1.1.0", Dependencies: map[string]string{"util": "^1.0.0"}},
			},
		},
		"beta": {
			DistTags: map[string]string{"latest": "2.0.0"},
			Versions: map[string]mockVersionSpec{
				"2.0.0": {Version: "2.0.0"},
			},
		},
		"util": {
			DistTags: map[string]string{"latest": "1.3.0"},
			Versions: map[string]mockVersionSpec{
				"1.3.0": {Version: "1.3.0"},
			},
		},
	})

	t.Run("fresh install, lockfile fast path with zero metadata requests, cold store rebuild, and out-of-sync handling", func(t *testing.T) {
		cfg := isolateEnv(t, reg.server.URL)
		mgr := pkgmgr.NewManager(cfg)

		projDir := createProject(t, "install-app", map[string]string{"alpha": "^1.0.0"}, nil)

		// 1. Fresh install without n1.lock -> resolves, writes n1.lock, builds node_modules.
		reg.resetCounts()
		res, err := mgr.Install(context.Background(), projDir, false)
		if err != nil {
			t.Fatalf("fresh Install failed: %v", err)
		}
		if res.FromLockfile {
			t.Error("expected FromLockfile=false on fresh install without n1.lock")
		}
		if res.TotalPackages != 2 {
			t.Errorf("TotalPackages = %d, want 2", res.TotalPackages)
		}
		if res.Downloaded != 2 {
			t.Errorf("Downloaded = %d, want 2", res.Downloaded)
		}
		if reg.metaHits.Load() == 0 {
			t.Error("expected metadata HTTP requests on fresh install")
		}
		if ver := readInstalledPkgVersion(t, filepath.Join(projDir, "node_modules", "alpha")); ver != "1.1.0" {
			t.Errorf("installed alpha = %q, want 1.1.0", ver)
		}
		if ver := readInstalledPkgVersion(t, filepath.Join(projDir, "node_modules", "util")); ver != "1.3.0" {
			t.Errorf("installed util = %q, want 1.3.0", ver)
		}

		// 2. Lockfile fast path (warm store): delete node_modules, run Install -> ZERO metadata AND ZERO tarball requests.
		if err := os.RemoveAll(filepath.Join(projDir, "node_modules")); err != nil {
			t.Fatalf("remove node_modules: %v", err)
		}
		reg.resetCounts()
		res2, err := mgr.Install(context.Background(), projDir, false)
		if err != nil {
			t.Fatalf("lockfile fast-path Install failed: %v", err)
		}
		if !res2.FromLockfile {
			t.Error("expected FromLockfile=true when n1.lock matches package.json")
		}
		if res2.TotalPackages != 2 {
			t.Errorf("TotalPackages = %d, want 2", res2.TotalPackages)
		}
		if res2.Downloaded != 0 {
			t.Errorf("Downloaded = %d, want 0 from warm store", res2.Downloaded)
		}
		if hits := reg.metaHits.Load(); hits != 0 {
			t.Errorf("expected 0 metadata HTTP requests on lockfile fast path, got %d", hits)
		}
		if hits := reg.tarballHits.Load(); hits != 0 {
			t.Errorf("expected 0 tarball HTTP requests with warm store, got %d", hits)
		}
		if ver := readInstalledPkgVersion(t, filepath.Join(projDir, "node_modules", "alpha")); ver != "1.1.0" {
			t.Errorf("rebuilt alpha = %q, want 1.1.0", ver)
		}
		if ver := readInstalledPkgVersion(t, filepath.Join(projDir, "node_modules", "util")); ver != "1.3.0" {
			t.Errorf("rebuilt util = %q, want 1.3.0", ver)
		}

		// 3. Lockfile fast path (cold store + frozen=true): delete node_modules and store -> ZERO metadata requests, downloads tarballs from n1.lock.
		if err := os.RemoveAll(filepath.Join(projDir, "node_modules")); err != nil {
			t.Fatalf("remove node_modules: %v", err)
		}
		if err := os.RemoveAll(cfg.StoreDir()); err != nil {
			t.Fatalf("remove store dir: %v", err)
		}
		reg.resetCounts()
		res3, err := mgr.Install(context.Background(), projDir, true)
		if err != nil {
			t.Fatalf("frozen cold-store Install failed: %v", err)
		}
		if !res3.FromLockfile {
			t.Error("expected FromLockfile=true on frozen install")
		}
		if res3.Downloaded != 2 {
			t.Errorf("Downloaded = %d, want 2 from cold store", res3.Downloaded)
		}
		if hits := reg.metaHits.Load(); hits != 0 {
			t.Errorf("expected 0 metadata HTTP requests on cold-store frozen install, got %d", hits)
		}
		if hits := reg.tarballHits.Load(); hits != 2 {
			t.Errorf("expected 2 tarball HTTP requests on cold-store frozen install, got %d", hits)
		}
		if ver := readInstalledPkgVersion(t, filepath.Join(projDir, "node_modules", "alpha")); ver != "1.1.0" {
			t.Errorf("cold-rebuilt alpha = %q, want 1.1.0", ver)
		}

		// 4. Modify package.json so it is out of sync with n1.lock.
		pkg, err := project.ReadPackageJSON(projDir)
		if err != nil {
			t.Fatalf("ReadPackageJSON: %v", err)
		}
		pkg.DevDependencies = map[string]string{"beta": "^2.0.0"}
		if err := project.WritePackageJSON(projDir, pkg); err != nil {
			t.Fatalf("WritePackageJSON: %v", err)
		}

		lockBefore, err := os.ReadFile(filepath.Join(projDir, lockfile.LockfileName))
		if err != nil {
			t.Fatalf("read n1.lock before frozen check: %v", err)
		}

		// 4a. --frozen-lockfile MUST fail wrapping ErrFrozenLockfile without modifying n1.lock.
		_, err = mgr.Install(context.Background(), projDir, true)
		if err == nil {
			t.Fatal("expected frozen Install to fail when package.json is out of sync with n1.lock")
		}
		if !errors.Is(err, pkgmgr.ErrFrozenLockfile) {
			t.Errorf("expected error wrapping pkgmgr.ErrFrozenLockfile, got: %v", err)
		}
		lockAfterFrozen, err := os.ReadFile(filepath.Join(projDir, lockfile.LockfileName))
		if err != nil {
			t.Fatalf("read n1.lock after frozen failure: %v", err)
		}
		if !bytes.Equal(lockBefore, lockAfterFrozen) {
			t.Error("n1.lock was modified on failed frozen Install")
		}

		// 4b. Non-frozen Install re-resolves and updates n1.lock and node_modules.
		res4, err := mgr.Install(context.Background(), projDir, false)
		if err != nil {
			t.Fatalf("non-frozen Install after manifest change failed: %v", err)
		}
		if res4.FromLockfile {
			t.Error("expected FromLockfile=false when package.json changed")
		}
		if res4.TotalPackages != 3 {
			t.Errorf("TotalPackages = %d, want 3", res4.TotalPackages)
		}
		if ver := readInstalledPkgVersion(t, filepath.Join(projDir, "node_modules", "beta")); ver != "2.0.0" {
			t.Errorf("installed beta = %q, want 2.0.0", ver)
		}
		lf, err := lockfile.Read(projDir)
		if err != nil {
			t.Fatalf("lockfile.Read after re-resolve: %v", err)
		}
		if !lf.MatchesManifest(pkg) {
			t.Error("expected updated n1.lock to match modified package.json")
		}
	})

	t.Run("missing n1.lock with --frozen-lockfile fails wrapping ErrFrozenLockfile", func(t *testing.T) {
		cfg := isolateEnv(t, reg.server.URL)
		mgr := pkgmgr.NewManager(cfg)

		projDir := createProject(t, "missing-lock", map[string]string{"beta": "^2.0.0"}, nil)

		_, err := mgr.Install(context.Background(), projDir, true)
		if err == nil {
			t.Fatal("expected frozen Install without n1.lock to fail, got nil")
		}
		if !errors.Is(err, pkgmgr.ErrFrozenLockfile) {
			t.Errorf("expected error wrapping pkgmgr.ErrFrozenLockfile, got: %v", err)
		}
		assertPathMissing(t, filepath.Join(projDir, lockfile.LockfileName))
		assertPathMissing(t, filepath.Join(projDir, "node_modules"))
	})
}

func TestManagerVersionConflictAndCircularDeps(t *testing.T) {
	reg := newMockNPMRegistry(t, map[string]mockPkgEntry{
		"pkg-a": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {
					Version:      "1.0.0",
					Dependencies: map[string]string{"shared": "^1.0.0"},
				},
			},
		},
		"pkg-b": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {
					Version:      "1.0.0",
					Dependencies: map[string]string{"shared": "^2.0.0"},
				},
			},
		},
		"shared": {
			DistTags: map[string]string{"latest": "2.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {
					Version: "1.0.0",
					Files:   map[string]string{"marker.txt": "shared-v1\n"},
				},
				"2.0.0": {
					Version: "2.0.0",
					Files:   map[string]string{"marker.txt": "shared-v2\n"},
				},
			},
		},
		"cyc-a": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {
					Version:      "1.0.0",
					Dependencies: map[string]string{"cyc-b": "^1.0.0"},
				},
			},
		},
		"cyc-b": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {
					Version:      "1.0.0",
					Dependencies: map[string]string{"cyc-a": "^1.0.0"},
				},
			},
		},
	})

	cfg := isolateEnv(t, reg.server.URL)
	mgr := pkgmgr.NewManager(cfg)

	projDir := createProject(t, "conflict-and-cycle", map[string]string{
		"pkg-a": "^1.0.0",
		"pkg-b": "^1.0.0",
		"cyc-a": "^1.0.0",
	}, nil)

	res, err := mgr.Install(context.Background(), projDir, false)
	if err != nil {
		t.Fatalf("Install(conflict + cycle) failed: %v", err)
	}
	if res.TotalPackages != 6 {
		t.Errorf("TotalPackages = %d, want 6 (pkg-a, pkg-b, shared@1, shared@2, cyc-a, cyc-b)", res.TotalPackages)
	}

	// Verify lockfile contains both versions of shared and circular edges.
	lf, err := lockfile.Read(projDir)
	if err != nil {
		t.Fatalf("lockfile.Read: %v", err)
	}
	pkgMap := lf.PackageMap()
	for _, key := range []string{
		"pkg-a@1.0.0",
		"pkg-b@1.0.0",
		"shared@1.0.0",
		"shared@2.0.0",
		"cyc-a@1.0.0",
		"cyc-b@1.0.0",
	} {
		if _, ok := pkgMap[key]; !ok {
			t.Errorf("expected %s in n1.lock packages", key)
		}
	}
	if pkgMap["pkg-a@1.0.0"].Dependencies["shared"] != "1.0.0" {
		t.Errorf("pkg-a dep shared = %q, want 1.0.0", pkgMap["pkg-a@1.0.0"].Dependencies["shared"])
	}
	if pkgMap["pkg-b@1.0.0"].Dependencies["shared"] != "2.0.0" {
		t.Errorf("pkg-b dep shared = %q, want 2.0.0", pkgMap["pkg-b@1.0.0"].Dependencies["shared"])
	}
	if pkgMap["cyc-a@1.0.0"].Dependencies["cyc-b"] != "1.0.0" || pkgMap["cyc-b@1.0.0"].Dependencies["cyc-a"] != "1.0.0" {
		t.Errorf("expected circular edges between cyc-a and cyc-b, got cyc-a=%v cyc-b=%v",
			pkgMap["cyc-a@1.0.0"].Dependencies, pkgMap["cyc-b@1.0.0"].Dependencies)
	}

	// Verify hoisted + nested layout: tie-break hoists shared@2.0.0 to top-level, nests shared@1.0.0 under pkg-a.
	nm := filepath.Join(projDir, "node_modules")
	if ver := readInstalledPkgVersion(t, filepath.Join(nm, "shared")); ver != "2.0.0" {
		t.Errorf("top-level shared = %q, want 2.0.0", ver)
	}
	if ver := readInstalledPkgVersion(t, filepath.Join(nm, "pkg-a", "node_modules", "shared")); ver != "1.0.0" {
		t.Errorf("nested pkg-a/node_modules/shared = %q, want 1.0.0", ver)
	}
	assertPathMissing(t, filepath.Join(nm, "pkg-b", "node_modules", "shared"))

	// Verify circular packages exist at top level without runaway nesting.
	if ver := readInstalledPkgVersion(t, filepath.Join(nm, "cyc-a")); ver != "1.0.0" {
		t.Errorf("top-level cyc-a = %q, want 1.0.0", ver)
	}
	if ver := readInstalledPkgVersion(t, filepath.Join(nm, "cyc-b")); ver != "1.0.0" {
		t.Errorf("top-level cyc-b = %q, want 1.0.0", ver)
	}
	assertPathMissing(t, filepath.Join(nm, "cyc-a", "node_modules", "cyc-b"))
	assertPathMissing(t, filepath.Join(nm, "cyc-b", "node_modules", "cyc-a"))

	// Rebuild from lockfile with --frozen-lockfile and verify identical layout with 0 metadata hits.
	if err := os.RemoveAll(nm); err != nil {
		t.Fatalf("remove node_modules: %v", err)
	}
	reg.resetCounts()
	res2, err := mgr.Install(context.Background(), projDir, true)
	if err != nil {
		t.Fatalf("frozen Install(conflict + cycle) failed: %v", err)
	}
	if !res2.FromLockfile || reg.metaHits.Load() != 0 {
		t.Errorf("expected frozen fast path with 0 metadata hits; FromLockfile=%v metaHits=%d", res2.FromLockfile, reg.metaHits.Load())
	}
	if ver := readInstalledPkgVersion(t, filepath.Join(nm, "shared")); ver != "2.0.0" {
		t.Errorf("rebuilt top-level shared = %q, want 2.0.0", ver)
	}
	if ver := readInstalledPkgVersion(t, filepath.Join(nm, "pkg-a", "node_modules", "shared")); ver != "1.0.0" {
		t.Errorf("rebuilt nested shared = %q, want 1.0.0", ver)
	}
}

func TestManagerRemove(t *testing.T) {
	reg := newMockNPMRegistry(t, map[string]mockPkgEntry{
		"parent-a": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {
					Version: "1.0.0",
					Dependencies: map[string]string{
						"orphan-dep": "^1.0.0",
						"common-dep": "^1.0.0",
					},
					Bin: map[string]string{"pa-cmd": "bin/pa.js"},
					Files: map[string]string{
						"bin/pa.js": "#!/usr/bin/env node\nconsole.log('pa');\n",
					},
				},
			},
		},
		"parent-b": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {
					Version:      "1.0.0",
					Dependencies: map[string]string{"common-dep": "^1.0.0"},
				},
			},
		},
		"orphan-dep": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {Version: "1.0.0"},
			},
		},
		"common-dep": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {Version: "1.0.0"},
			},
		},
	})

	cfg := isolateEnv(t, reg.server.URL)
	mgr := pkgmgr.NewManager(cfg)

	projDir := createProject(t, "remove-app", nil, nil)
	if _, err := mgr.Add(context.Background(), projDir, []string{"parent-a"}, false); err != nil {
		t.Fatalf("Add(parent-a): %v", err)
	}
	if _, err := mgr.Add(context.Background(), projDir, []string{"parent-b"}, true); err != nil {
		t.Fatalf("Add(parent-b, dev): %v", err)
	}

	nm := filepath.Join(projDir, "node_modules")
	for _, name := range []string{"parent-a", "parent-b", "orphan-dep", "common-dep"} {
		if ver := readInstalledPkgVersion(t, filepath.Join(nm, name)); ver != "1.0.0" {
			t.Fatalf("expected %s@1.0.0 before remove, got %q", name, ver)
		}
	}

	// 1. Removing a nonexistent package returns ErrPackageNotInManifest and mutates nothing on disk.
	pkgBefore, err := os.ReadFile(filepath.Join(projDir, project.PackageJSONFile))
	if err != nil {
		t.Fatalf("read package.json before bad remove: %v", err)
	}
	lockBefore, err := os.ReadFile(filepath.Join(projDir, lockfile.LockfileName))
	if err != nil {
		t.Fatalf("read n1.lock before bad remove: %v", err)
	}

	_, err = mgr.Remove(context.Background(), projDir, []string{"not-installed"})
	if err == nil {
		t.Fatal("expected Remove(not-installed) to fail, got nil")
	}
	if !errors.Is(err, pkgmgr.ErrPackageNotInManifest) {
		t.Errorf("expected error wrapping pkgmgr.ErrPackageNotInManifest, got: %v", err)
	}

	pkgAfterBad, _ := os.ReadFile(filepath.Join(projDir, project.PackageJSONFile))
	lockAfterBad, _ := os.ReadFile(filepath.Join(projDir, lockfile.LockfileName))
	if !bytes.Equal(pkgBefore, pkgAfterBad) {
		t.Error("package.json was mutated on failed Remove")
	}
	if !bytes.Equal(lockBefore, lockAfterBad) {
		t.Error("n1.lock was mutated on failed Remove")
	}
	if ver := readInstalledPkgVersion(t, filepath.Join(nm, "parent-a")); ver != "1.0.0" {
		t.Errorf("node_modules/parent-a changed on failed Remove")
	}

	// 2. Remove parent-a -> prunes parent-a, orphan-dep, and .bin/pa-cmd, while keeping parent-b and common-dep.
	rmRes, err := mgr.Remove(context.Background(), projDir, []string{"parent-a"})
	if err != nil {
		t.Fatalf("Remove(parent-a): %v", err)
	}
	if rmRes.TotalPackages != 2 {
		t.Errorf("TotalPackages after removing parent-a = %d, want 2 (parent-b, common-dep)", rmRes.TotalPackages)
	}

	pkg, err := project.ReadPackageJSON(projDir)
	if err != nil {
		t.Fatalf("ReadPackageJSON: %v", err)
	}
	if len(pkg.Dependencies) != 0 {
		t.Errorf("expected empty dependencies, got %v", pkg.Dependencies)
	}
	if pkg.DevDependencies["parent-b"] != "^1.0.0" {
		t.Errorf("expected parent-b to remain in devDependencies, got %v", pkg.DevDependencies)
	}

	lf, err := lockfile.Read(projDir)
	if err != nil {
		t.Fatalf("lockfile.Read: %v", err)
	}
	if !lf.MatchesManifest(pkg) {
		t.Error("expected n1.lock to match package.json after Remove(parent-a)")
	}
	pkgMap := lf.PackageMap()
	if _, exists := pkgMap["parent-a@1.0.0"]; exists {
		t.Error("expected parent-a@1.0.0 to be removed from n1.lock")
	}
	if _, exists := pkgMap["orphan-dep@1.0.0"]; exists {
		t.Error("expected orphan-dep@1.0.0 to be pruned from n1.lock")
	}
	if _, exists := pkgMap["parent-b@1.0.0"]; !exists {
		t.Error("expected parent-b@1.0.0 to remain in n1.lock")
	}
	if _, exists := pkgMap["common-dep@1.0.0"]; !exists {
		t.Error("expected common-dep@1.0.0 to remain in n1.lock")
	}

	assertPathMissing(t, filepath.Join(nm, "parent-a"))
	assertPathMissing(t, filepath.Join(nm, "orphan-dep"))
	assertPathMissing(t, filepath.Join(nm, ".bin", "pa-cmd"))
	if ver := readInstalledPkgVersion(t, filepath.Join(nm, "parent-b")); ver != "1.0.0" {
		t.Errorf("parent-b = %q, want 1.0.0", ver)
	}
	if ver := readInstalledPkgVersion(t, filepath.Join(nm, "common-dep")); ver != "1.0.0" {
		t.Errorf("common-dep = %q, want 1.0.0", ver)
	}

	// 3. Remove remaining dependency parent-b -> 0 deps remain -> node_modules directory is removed completely.
	rmRes2, err := mgr.Remove(context.Background(), projDir, []string{"parent-b"})
	if err != nil {
		t.Fatalf("Remove(parent-b): %v", err)
	}
	if rmRes2.TotalPackages != 0 {
		t.Errorf("TotalPackages after removing last dep = %d, want 0", rmRes2.TotalPackages)
	}
	assertPathMissing(t, nm)

	pkg, err = project.ReadPackageJSON(projDir)
	if err != nil {
		t.Fatalf("ReadPackageJSON after removing all: %v", err)
	}
	if len(pkg.Dependencies) != 0 || len(pkg.DevDependencies) != 0 {
		t.Errorf("expected no deps remaining, got deps=%v devDeps=%v", pkg.Dependencies, pkg.DevDependencies)
	}
	lf, err = lockfile.Read(projDir)
	if err != nil {
		t.Fatalf("lockfile.Read after removing all: %v", err)
	}
	if len(lf.Packages) != 0 {
		t.Errorf("expected 0 packages in n1.lock, got %d", len(lf.Packages))
	}
	if !lf.MatchesManifest(pkg) {
		t.Error("expected empty n1.lock to match empty package.json")
	}
}
