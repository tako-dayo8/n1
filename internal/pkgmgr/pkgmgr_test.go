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
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/tako-dayo8/n1/internal/audit"
	"github.com/tako-dayo8/n1/internal/config"
	"github.com/tako-dayo8/n1/internal/lockfile"
	"github.com/tako-dayo8/n1/internal/pkgmgr"
	"github.com/tako-dayo8/n1/internal/platform"
	"github.com/tako-dayo8/n1/internal/project"
	"github.com/tako-dayo8/n1/internal/registry"
	"github.com/tako-dayo8/n1/internal/store"
)

type mockVersionSpec struct {
	Version              string
	Dependencies         map[string]string
	OptionalDependencies map[string]string
	PeerDependencies     map[string]string
	PeerDependenciesMeta map[string]registry.PeerDepMeta
	OS                   []string
	CPU                  []string
	Libc                 []string
	OmitLibcInPackument  bool
	Bin                  any // string or map[string]string
	Files                map[string]string
	TamperTarball        bool
	TarballStatus        int
}

type mockAdvisory struct {
	ID                 int    `json:"id"`
	URL                string `json:"url"`
	Title              string `json:"title"`
	Severity           string `json:"severity"`
	VulnerableVersions string `json:"vulnerable_versions"`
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
	etagGen  map[string]int

	auditHandler  func(payload map[string][]string) (int, map[string][]mockAdvisory)
	auditPayloads []map[string][]string
	auditHits     atomic.Int64

	tarballDownloads map[string]int // "<name>@<version>" -> download count (guarded by mu)
	metaHits         atomic.Int64
	versionMetaHits  atomic.Int64
	tarballHits      atomic.Int64
}

func newMockNPMRegistry(t *testing.T, pkgs map[string]mockPkgEntry) *mockNPMRegistry {
	t.Helper()

	r := &mockNPMRegistry{
		t:                t,
		packages:         make(map[string]mockPkgEntry, len(pkgs)),
		tarballs:         make(map[string]builtTarball),
		etagGen:          make(map[string]int, len(pkgs)),
		tarballDownloads: make(map[string]int),
	}

	for name, entry := range pkgs {
		r.setPackageLocked(name, entry)
	}

	r.server = httptest.NewUnstartedServer(http.HandlerFunc(r.handleHTTP))
	r.server.Start()
	t.Cleanup(r.server.Close)
	return r
}

func (r *mockNPMRegistry) setPackageLocked(name string, entry mockPkgEntry) {
	r.packages[name] = entry
	r.etagGen[name]++
	for ver, spec := range entry.Versions {
		v := spec.Version
		if v == "" {
			v = ver
		}
		key := name + "@" + v
		if _, exists := r.tarballs[key]; exists {
			continue
		}
		tgz := buildMockTarball(r.t, name, v, spec.Files)
		sum := sha512.Sum512(tgz)
		integrity := "sha512-" + base64.StdEncoding.EncodeToString(sum[:])

		served := tgz
		if spec.TamperTarball {
			served = append([]byte(nil), tgz...)
			served[len(served)-1] ^= 0xff
		}
		r.tarballs[key] = builtTarball{
			bytes:     served,
			integrity: integrity,
			status:    spec.TarballStatus,
		}
	}
}

func (r *mockNPMRegistry) setPackage(name string, entry mockPkgEntry) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.setPackageLocked(name, entry)
}

func (r *mockNPMRegistry) setAuditHandler(fn func(payload map[string][]string) (int, map[string][]mockAdvisory)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.auditHandler = fn
}

func (r *mockNPMRegistry) getAuditPayloads() []map[string][]string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]map[string][]string, len(r.auditPayloads))
	copy(out, r.auditPayloads)
	return out
}

func (r *mockNPMRegistry) resetCounts() {
	r.metaHits.Store(0)
	r.versionMetaHits.Store(0)
	r.tarballHits.Store(0)
	r.auditHits.Store(0)
	r.mu.Lock()
	clear(r.tarballDownloads)
	r.auditPayloads = nil
	r.mu.Unlock()
}

func (r *mockNPMRegistry) tarballDownloadCount(pkgKey string) int {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.tarballDownloads[pkgKey]
}

func (r *mockNPMRegistry) handleHTTP(w http.ResponseWriter, req *http.Request) {
	if req.URL.Path == audit.BulkAdvisoryPath {
		if req.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		r.auditHits.Add(1)
		var payload map[string][]string
		if err := json.NewDecoder(req.Body).Decode(&payload); err != nil {
			http.Error(w, fmt.Sprintf("decode bulk advisory payload: %v", err), http.StatusBadRequest)
			return
		}
		r.mu.Lock()
		r.auditPayloads = append(r.auditPayloads, payload)
		handler := r.auditHandler
		r.mu.Unlock()

		status := http.StatusOK
		var respBody map[string][]mockAdvisory
		if handler != nil {
			status, respBody = handler(payload)
		}
		if status == 0 {
			status = http.StatusOK
		}
		if status != http.StatusOK {
			w.WriteHeader(status)
			return
		}
		if respBody == nil {
			respBody = map[string][]mockAdvisory{}
		}
		raw, err := json.Marshal(respBody)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(raw)
		return
	}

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
		pkgKey := pkgName + "@" + ver

		r.mu.Lock()
		tb, ok := r.tarballs[pkgKey]
		if ok {
			r.tarballDownloads[pkgKey]++
		}
		r.mu.Unlock()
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

	escaped := strings.TrimPrefix(req.URL.EscapedPath(), "/")
	encodedPkg, encodedVer, hasVer := strings.Cut(escaped, "/")
	if hasVer && strings.Contains(encodedVer, "/") {
		http.NotFound(w, req)
		return
	}

	pkgName, err := url.PathUnescape(encodedPkg)
	if err != nil {
		http.Error(w, fmt.Sprintf("invalid package path %q: %v", escaped, err), http.StatusBadRequest)
		return
	}
	if strings.HasPrefix(pkgName, "@") && !strings.Contains(encodedPkg, "%2f") && !strings.Contains(encodedPkg, "%2F") {
		http.Error(w, fmt.Sprintf("scoped package path %q must encode slash as %%2f", req.URL.EscapedPath()), http.StatusBadRequest)
		return
	}

	r.mu.RLock()
	entry, ok := r.packages[pkgName]
	etagVersion := r.etagGen[pkgName]
	r.mu.RUnlock()
	if !ok {
		http.NotFound(w, req)
		return
	}

	type rawDist struct {
		Tarball   string `json:"tarball"`
		Integrity string `json:"integrity"`
	}
	type rawVersion struct {
		Name                 string                          `json:"name"`
		Version              string                          `json:"version"`
		Dependencies         map[string]string               `json:"dependencies,omitempty"`
		OptionalDependencies map[string]string               `json:"optionalDependencies,omitempty"`
		PeerDependencies     map[string]string               `json:"peerDependencies,omitempty"`
		PeerDependenciesMeta map[string]registry.PeerDepMeta `json:"peerDependenciesMeta,omitempty"`
		OS                   []string                        `json:"os,omitempty"`
		CPU                  []string                        `json:"cpu,omitempty"`
		Libc                 []string                        `json:"libc,omitempty"`
		Bin                  any                             `json:"bin,omitempty"`
		Dist                 rawDist                         `json:"dist"`
	}
	type rawMeta struct {
		Name     string                `json:"name"`
		DistTags map[string]string     `json:"dist-tags,omitempty"`
		Versions map[string]rawVersion `json:"versions"`
	}

	buildRawVersion := func(v string, spec mockVersionSpec, forPackument bool) rawVersion {
		r.mu.RLock()
		tb := r.tarballs[pkgName+"@"+v]
		r.mu.RUnlock()
		tarballURL := fmt.Sprintf("%s/tarballs/%s/%s.tgz", r.server.URL, config.EncodePackageName(pkgName), v)
		libc := spec.Libc
		if forPackument && spec.OmitLibcInPackument {
			libc = nil
		}
		return rawVersion{
			Name:                 pkgName,
			Version:              v,
			Dependencies:         spec.Dependencies,
			OptionalDependencies: spec.OptionalDependencies,
			PeerDependencies:     spec.PeerDependencies,
			PeerDependenciesMeta: spec.PeerDependenciesMeta,
			OS:                   spec.OS,
			CPU:                  spec.CPU,
			Libc:                 libc,
			Bin:                  spec.Bin,
			Dist: rawDist{
				Tarball:   tarballURL,
				Integrity: tb.integrity,
			},
		}
	}

	if hasVer {
		r.versionMetaHits.Add(1)
		wantVer, err := url.PathUnescape(encodedVer)
		if err != nil {
			http.Error(w, fmt.Sprintf("invalid version path %q: %v", encodedVer, err), http.StatusBadRequest)
			return
		}
		var foundSpec mockVersionSpec
		var foundVer string
		found := false
		for ver, spec := range entry.Versions {
			v := spec.Version
			if v == "" {
				v = ver
			}
			if v == wantVer {
				foundSpec = spec
				foundVer = v
				found = true
				break
			}
		}
		if !found {
			http.NotFound(w, req)
			return
		}
		payload, err := json.Marshal(buildRawVersion(foundVer, foundSpec, false))
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(payload)
		return
	}

	etag := fmt.Sprintf(`"mock-%s-v%d"`, config.EncodePackageName(pkgName), etagVersion)
	if req.Header.Get("If-None-Match") == etag {
		w.Header().Set("ETag", etag)
		w.WriteHeader(http.StatusNotModified)
		return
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
		meta.Versions[v] = buildRawVersion(v, spec, true)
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

func TestManagerOptionalDependenciesMultiHostAndFrozenCrossPlatform(t *testing.T) {
	const ver = "0.28.2"

	allPlatformPkgs := []string{
		"@esbuild/linux-x64",
		"@esbuild/linux-x64-musl",
		"@esbuild/darwin-arm64",
		"@esbuild/win32-x64",
	}

	reg := newMockNPMRegistry(t, map[string]mockPkgEntry{
		"esbuild": {
			DistTags: map[string]string{"latest": ver},
			Versions: map[string]mockVersionSpec{
				ver: {
					Version: ver,
					OptionalDependencies: map[string]string{
						"@esbuild/linux-x64":      ver,
						"@esbuild/linux-x64-musl": ver,
						"@esbuild/darwin-arm64":   ver,
						"@esbuild/win32-x64":      ver,
					},
					Bin: map[string]string{"esbuild": "bin/esbuild.js"},
					Files: map[string]string{
						"bin/esbuild.js": "#!/usr/bin/env node\nconsole.log('esbuild');\n",
					},
				},
			},
		},
		"@esbuild/linux-x64": {
			DistTags: map[string]string{"latest": ver},
			Versions: map[string]mockVersionSpec{
				ver: {
					Version:             ver,
					OS:                  []string{"linux"},
					CPU:                 []string{"x64"},
					Libc:                []string{"glibc"},
					OmitLibcInPackument: true,
					Files:               map[string]string{"platform.txt": "linux-x64-glibc\n"},
				},
			},
		},
		"@esbuild/linux-x64-musl": {
			DistTags: map[string]string{"latest": ver},
			Versions: map[string]mockVersionSpec{
				ver: {
					Version:             ver,
					OS:                  []string{"linux"},
					CPU:                 []string{"x64"},
					Libc:                []string{"musl"},
					OmitLibcInPackument: true,
					Files:               map[string]string{"platform.txt": "linux-x64-musl\n"},
				},
			},
		},
		"@esbuild/darwin-arm64": {
			DistTags: map[string]string{"latest": ver},
			Versions: map[string]mockVersionSpec{
				ver: {
					Version: ver,
					OS:      []string{"darwin"},
					CPU:     []string{"arm64"},
					Files:   map[string]string{"platform.txt": "darwin-arm64\n"},
				},
			},
		},
		"@esbuild/win32-x64": {
			DistTags: map[string]string{"latest": ver},
			Versions: map[string]mockVersionSpec{
				ver: {
					Version: ver,
					OS:      []string{"win32"},
					CPU:     []string{"x64"},
					Files:   map[string]string{"platform.txt": "win32-x64\n"},
				},
			},
		},
	})

	hosts := []struct {
		name    string
		host    platform.Platform
		wantPkg string
	}{
		{
			name:    "linux-x64-glibc",
			host:    platform.Platform{OS: "linux", CPU: "x64", Libc: "glibc"},
			wantPkg: "@esbuild/linux-x64",
		},
		{
			name:    "linux-x64-musl",
			host:    platform.Platform{OS: "linux", CPU: "x64", Libc: "musl"},
			wantPkg: "@esbuild/linux-x64-musl",
		},
		{
			name:    "darwin-arm64",
			host:    platform.Platform{OS: "darwin", CPU: "arm64"},
			wantPkg: "@esbuild/darwin-arm64",
		},
		{
			name:    "win32-x64",
			host:    platform.Platform{OS: "win32", CPU: "x64"},
			wantPkg: "@esbuild/win32-x64",
		},
	}

	assertHostOutcome := func(t *testing.T, projDir string, host platform.Platform, wantPkg, progress string) []byte {
		t.Helper()

		if got := reg.tarballHits.Load(); got != 2 {
			t.Errorf("host %s: tarballHits = %d, want 2 (esbuild + %s)", host, got, wantPkg)
		}
		if got := reg.tarballDownloadCount("esbuild@" + ver); got != 1 {
			t.Errorf("host %s: esbuild tarball downloads = %d, want 1", host, got)
		}
		if got := reg.tarballDownloadCount(wantPkg + "@" + ver); got != 1 {
			t.Errorf("host %s: %s tarball downloads = %d, want 1", host, wantPkg, got)
		}
		for _, other := range allPlatformPkgs {
			if other == wantPkg {
				continue
			}
			if got := reg.tarballDownloadCount(other + "@" + ver); got != 0 {
				t.Errorf("host %s: unexpected download of non-matching platform package %s (%d times)", host, other, got)
			}
		}

		nm := filepath.Join(projDir, "node_modules")
		if got := readInstalledPkgVersion(t, filepath.Join(nm, "esbuild")); got != ver {
			t.Errorf("host %s: installed esbuild = %q, want %q", host, got, ver)
		}
		if got := readInstalledPkgVersion(t, filepath.Join(nm, filepath.FromSlash(wantPkg))); got != ver {
			t.Errorf("host %s: installed %s = %q, want %q", host, wantPkg, got, ver)
		}
		for _, other := range allPlatformPkgs {
			if other == wantPkg {
				continue
			}
			assertPathMissing(t, filepath.Join(nm, filepath.FromSlash(other)))
		}

		wantProgress := fmt.Sprintf("Linking 2 package(s) (3 platform-specific optional package(s) skipped for %s)...", host.String())
		if !strings.Contains(progress, wantProgress) {
			t.Errorf("host %s: progress output missing %q\ngot:\n%s", host, wantProgress, progress)
		}

		lf, err := lockfile.Read(projDir)
		if err != nil {
			t.Fatalf("host %s: lockfile.Read: %v", host, err)
		}
		if lf.LockfileVersion != lockfile.CurrentVersion {
			t.Errorf("host %s: lockfile_version = %d, want %d", host, lf.LockfileVersion, lockfile.CurrentVersion)
		}
		if len(lf.Packages) != 5 {
			t.Errorf("host %s: lockfile package count = %d, want 5 (all platforms recorded)", host, len(lf.Packages))
		}
		pkgMap := lf.PackageMap()
		for _, optName := range allPlatformPkgs {
			entry, ok := pkgMap[optName+"@"+ver]
			if !ok {
				t.Errorf("host %s: n1.lock missing %s@%s", host, optName, ver)
				continue
			}
			if !entry.Optional {
				t.Errorf("host %s: n1.lock %s@%s Optional = false, want true", host, optName, ver)
			}
		}

		rawLock, err := os.ReadFile(filepath.Join(projDir, lockfile.LockfileName))
		if err != nil {
			t.Fatalf("host %s: read n1.lock: %v", host, err)
		}
		return rawLock
	}

	var linuxPkgJSON []byte
	var addLockBaseline []byte

	t.Run("Add across all 4 hosts filters downloads and yields identical v2 n1.lock", func(t *testing.T) {
		for _, tc := range hosts {
			cfg := isolateEnv(t, reg.server.URL)
			var progress bytes.Buffer
			mgr := pkgmgr.NewManager(cfg)
			mgr.Platform = tc.host
			mgr.ProgressWriter = &progress

			projDir := createProject(t, "multi-host-app", nil, nil)
			reg.resetCounts()

			res, err := mgr.Add(context.Background(), projDir, []string{"esbuild"}, false)
			if err != nil {
				t.Fatalf("host %s: Add(esbuild): %v", tc.name, err)
			}
			if res.TotalPackages != 2 {
				t.Errorf("host %s: TotalPackages = %d, want 2", tc.name, res.TotalPackages)
			}
			if res.Downloaded != 2 {
				t.Errorf("host %s: Downloaded = %d, want 2", tc.name, res.Downloaded)
			}
			if reg.versionMetaHits.Load() == 0 {
				t.Errorf("host %s: expected FetchVersionMeta hits for exact optionalDependencies", tc.name)
			}

			rawLock := assertHostOutcome(t, projDir, tc.host, tc.wantPkg, progress.String())
			if addLockBaseline == nil {
				addLockBaseline = rawLock
				var readErr error
				linuxPkgJSON, readErr = os.ReadFile(filepath.Join(projDir, project.PackageJSONFile))
				if readErr != nil {
					t.Fatalf("read package.json: %v", readErr)
				}
			} else if !bytes.Equal(addLockBaseline, rawLock) {
				t.Errorf("D1 invariant violated: n1.lock on %s differs from linux-x64-glibc\n--- linux-x64-glibc ---\n%s\n--- %s ---\n%s",
					tc.name, string(addLockBaseline), tc.name, string(rawLock))
			}
		}
	})

	t.Run("Install across all 4 hosts filters downloads and yields identical v2 n1.lock", func(t *testing.T) {
		for _, tc := range hosts {
			cfg := isolateEnv(t, reg.server.URL)
			var progress bytes.Buffer
			mgr := pkgmgr.NewManager(cfg)
			mgr.Platform = tc.host
			mgr.ProgressWriter = &progress

			projDir := createProject(t, "multi-host-app", map[string]string{"esbuild": "^" + ver}, nil)
			reg.resetCounts()

			res, err := mgr.Install(context.Background(), projDir, false)
			if err != nil {
				t.Fatalf("host %s: Install: %v", tc.name, err)
			}
			if res.FromLockfile {
				t.Errorf("host %s: expected FromLockfile=false on fresh Install", tc.name)
			}
			if res.TotalPackages != 2 {
				t.Errorf("host %s: TotalPackages = %d, want 2", tc.name, res.TotalPackages)
			}
			if res.Downloaded != 2 {
				t.Errorf("host %s: Downloaded = %d, want 2", tc.name, res.Downloaded)
			}

			rawLock := assertHostOutcome(t, projDir, tc.host, tc.wantPkg, progress.String())
			if !bytes.Equal(addLockBaseline, rawLock) {
				t.Errorf("D1 invariant violated: Install n1.lock on %s differs from Add baseline\n--- baseline ---\n%s\n--- %s ---\n%s",
					tc.name, string(addLockBaseline), tc.name, string(rawLock))
			}
		}
	})

	t.Run("cross-platform frozen lockfile generated on linux/x64/glibc installs darwin/arm64", func(t *testing.T) {
		if len(addLockBaseline) == 0 || len(linuxPkgJSON) == 0 {
			t.Fatal("prerequisite linux/x64/glibc lockfile not generated")
		}

		projDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(projDir, project.PackageJSONFile), linuxPkgJSON, 0o644); err != nil {
			t.Fatalf("write package.json: %v", err)
		}
		if err := os.WriteFile(filepath.Join(projDir, lockfile.LockfileName), addLockBaseline, 0o644); err != nil {
			t.Fatalf("write n1.lock: %v", err)
		}

		cfg := isolateEnv(t, reg.server.URL)
		var progress bytes.Buffer
		mgr := pkgmgr.NewManager(cfg)
		darwinHost := platform.Platform{OS: "darwin", CPU: "arm64"}
		mgr.Platform = darwinHost
		mgr.ProgressWriter = &progress

		reg.resetCounts()
		res, err := mgr.Install(context.Background(), projDir, true)
		if err != nil {
			t.Fatalf("cross-platform frozen Install failed: %v", err)
		}
		if !res.FromLockfile {
			t.Error("expected FromLockfile=true on cross-platform frozen Install")
		}
		if res.TotalPackages != 2 {
			t.Errorf("TotalPackages = %d, want 2", res.TotalPackages)
		}
		if res.Downloaded != 2 {
			t.Errorf("Downloaded = %d, want 2", res.Downloaded)
		}
		if hits := reg.metaHits.Load(); hits != 0 {
			t.Errorf("expected 0 metadata HTTP hits on frozen lockfile install, got %d", hits)
		}

		gotLock := assertHostOutcome(t, projDir, darwinHost, "@esbuild/darwin-arm64", progress.String())
		if !bytes.Equal(addLockBaseline, gotLock) {
			t.Error("frozen Install must not modify n1.lock")
		}
	})
}

func TestManagerRequiredPlatformMismatch(t *testing.T) {
	reg := newMockNPMRegistry(t, map[string]mockPkgEntry{
		"darwin-only": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {
					Version: "1.0.0",
					OS:      []string{"darwin"},
					CPU:     []string{"arm64"},
				},
			},
		},
		"musl-only": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {
					Version: "1.0.0",
					OS:      []string{"linux"},
					CPU:     []string{"x64"},
					Libc:    []string{"musl"},
				},
			},
		},
	})

	linuxGlibc := platform.Platform{OS: "linux", CPU: "x64", Libc: "glibc"}

	t.Run("Install fails with ErrUnsupportedPlatform mentioning required os/cpu and host", func(t *testing.T) {
		cfg := isolateEnv(t, reg.server.URL)
		mgr := pkgmgr.NewManager(cfg)
		mgr.Platform = linuxGlibc

		projDir := createProject(t, "req-mismatch-install", map[string]string{"darwin-only": "^1.0.0"}, nil)
		reg.resetCounts()

		_, err := mgr.Install(context.Background(), projDir, false)
		if err == nil {
			t.Fatal("expected Install to fail for incompatible required dependency, got nil")
		}
		if !errors.Is(err, pkgmgr.ErrUnsupportedPlatform) {
			t.Fatalf("expected errors.Is(err, pkgmgr.ErrUnsupportedPlatform), got: %v", err)
		}
		msg := err.Error()
		for _, want := range []string{"darwin-only@1.0.0", "os=[darwin]", "cpu=[arm64]", "linux-x64 (glibc)"} {
			if !strings.Contains(msg, want) {
				t.Errorf("error message %q missing %q", msg, want)
			}
		}
		if got := reg.tarballHits.Load(); got != 0 {
			t.Errorf("expected 0 tarball downloads on platform mismatch, got %d", got)
		}
		assertPathMissing(t, filepath.Join(projDir, "node_modules"))
		assertPathMissing(t, filepath.Join(projDir, lockfile.LockfileName))
	})

	t.Run("Add fails with ErrUnsupportedPlatform and leaves package.json unchanged", func(t *testing.T) {
		cfg := isolateEnv(t, reg.server.URL)
		mgr := pkgmgr.NewManager(cfg)
		mgr.Platform = linuxGlibc

		projDir := createProject(t, "req-mismatch-add", nil, nil)
		pkgPath := filepath.Join(projDir, project.PackageJSONFile)
		before, err := os.ReadFile(pkgPath)
		if err != nil {
			t.Fatalf("read package.json before: %v", err)
		}

		reg.resetCounts()
		_, err = mgr.Add(context.Background(), projDir, []string{"musl-only"}, false)
		if err == nil {
			t.Fatal("expected Add(musl-only) to fail on linux/x64/glibc, got nil")
		}
		if !errors.Is(err, pkgmgr.ErrUnsupportedPlatform) {
			t.Fatalf("expected errors.Is(err, pkgmgr.ErrUnsupportedPlatform), got: %v", err)
		}
		msg := err.Error()
		for _, want := range []string{"musl-only@1.0.0", "libc=[musl]", "linux-x64 (glibc)"} {
			if !strings.Contains(msg, want) {
				t.Errorf("error message %q missing %q", msg, want)
			}
		}
		if got := reg.tarballHits.Load(); got != 0 {
			t.Errorf("expected 0 tarball downloads on failed Add, got %d", got)
		}
		after, err := os.ReadFile(pkgPath)
		if err != nil {
			t.Fatalf("read package.json after: %v", err)
		}
		if !bytes.Equal(before, after) {
			t.Errorf("package.json mutated on failed Add:\nbefore:\n%s\nafter:\n%s", before, after)
		}
		assertPathMissing(t, filepath.Join(projDir, lockfile.LockfileName))
	})
}

func TestManagerIncompatibleOptionalParentExcludesExclusiveTransitiveDeps(t *testing.T) {
	reg := newMockNPMRegistry(t, map[string]mockPkgEntry{
		"app-core": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {
					Version: "1.0.0",
					Dependencies: map[string]string{
						"shared-util": "^1.0.0",
					},
					OptionalDependencies: map[string]string{
						"darwin-addon": "1.0.0",
					},
				},
			},
		},
		"darwin-addon": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {
					Version: "1.0.0",
					OS:      []string{"darwin"},
					Dependencies: map[string]string{
						"darwin-exclusive-child": "^1.0.0",
						"shared-util":            "^1.0.0",
					},
				},
			},
		},
		"darwin-exclusive-child": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {
					Version: "1.0.0",
					Dependencies: map[string]string{
						"darwin-exclusive-grandchild": "^1.0.0",
					},
				},
			},
		},
		"darwin-exclusive-grandchild": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {Version: "1.0.0"},
			},
		},
		"shared-util": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {Version: "1.0.0"},
			},
		},
	})

	t.Run("linux skips incompatible optional parent and its exclusive descendants while keeping shared required child", func(t *testing.T) {
		cfg := isolateEnv(t, reg.server.URL)
		mgr := pkgmgr.NewManager(cfg)
		mgr.Platform = platform.Platform{OS: "linux", CPU: "x64", Libc: "glibc"}

		projDir := createProject(t, "opt-transitive-linux", map[string]string{"app-core": "^1.0.0"}, nil)
		reg.resetCounts()

		res, err := mgr.Install(context.Background(), projDir, false)
		if err != nil {
			t.Fatalf("Install failed: %v", err)
		}
		if res.TotalPackages != 2 {
			t.Errorf("TotalPackages = %d, want 2 (app-core, shared-util)", res.TotalPackages)
		}
		if res.Downloaded != 2 {
			t.Errorf("Downloaded = %d, want 2", res.Downloaded)
		}
		if got := reg.tarballHits.Load(); got != 2 {
			t.Errorf("tarballHits = %d, want 2", got)
		}

		for _, kept := range []string{"app-core@1.0.0", "shared-util@1.0.0"} {
			if got := reg.tarballDownloadCount(kept); got != 1 {
				t.Errorf("%s download count = %d, want 1", kept, got)
			}
		}
		for _, excluded := range []string{
			"darwin-addon@1.0.0",
			"darwin-exclusive-child@1.0.0",
			"darwin-exclusive-grandchild@1.0.0",
		} {
			if got := reg.tarballDownloadCount(excluded); got != 0 {
				t.Errorf("%s download count = %d, want 0", excluded, got)
			}
		}

		nm := filepath.Join(projDir, "node_modules")
		if got := readInstalledPkgVersion(t, filepath.Join(nm, "app-core")); got != "1.0.0" {
			t.Errorf("app-core = %q, want 1.0.0", got)
		}
		if got := readInstalledPkgVersion(t, filepath.Join(nm, "shared-util")); got != "1.0.0" {
			t.Errorf("shared-util = %q, want 1.0.0", got)
		}
		assertPathMissing(t, filepath.Join(nm, "darwin-addon"))
		assertPathMissing(t, filepath.Join(nm, "darwin-exclusive-child"))
		assertPathMissing(t, filepath.Join(nm, "darwin-exclusive-grandchild"))

		lf, err := lockfile.Read(projDir)
		if err != nil {
			t.Fatalf("lockfile.Read: %v", err)
		}
		pkgMap := lf.PackageMap()
		if len(pkgMap) != 5 {
			t.Errorf("n1.lock package count = %d, want 5", len(pkgMap))
		}
		if pkgMap["shared-util@1.0.0"].Optional {
			t.Error("shared-util@1.0.0 should have Optional=false because it is reachable via required path")
		}
		for _, optKey := range []string{
			"darwin-addon@1.0.0",
			"darwin-exclusive-child@1.0.0",
			"darwin-exclusive-grandchild@1.0.0",
		} {
			if !pkgMap[optKey].Optional {
				t.Errorf("%s should have Optional=true in n1.lock", optKey)
			}
		}
	})

	t.Run("darwin installs optional parent and all of its transitive descendants", func(t *testing.T) {
		cfg := isolateEnv(t, reg.server.URL)
		mgr := pkgmgr.NewManager(cfg)
		mgr.Platform = platform.Platform{OS: "darwin", CPU: "arm64"}

		projDir := createProject(t, "opt-transitive-darwin", map[string]string{"app-core": "^1.0.0"}, nil)
		reg.resetCounts()

		res, err := mgr.Install(context.Background(), projDir, false)
		if err != nil {
			t.Fatalf("Install failed: %v", err)
		}
		if res.TotalPackages != 5 || res.Downloaded != 5 {
			t.Errorf("TotalPackages=%d Downloaded=%d, want 5 and 5", res.TotalPackages, res.Downloaded)
		}
		if got := reg.tarballHits.Load(); got != 5 {
			t.Errorf("tarballHits = %d, want 5", got)
		}
		nm := filepath.Join(projDir, "node_modules")
		for _, name := range []string{
			"app-core",
			"shared-util",
			"darwin-addon",
			"darwin-exclusive-child",
			"darwin-exclusive-grandchild",
		} {
			if got := readInstalledPkgVersion(t, filepath.Join(nm, name)); got != "1.0.0" {
				t.Errorf("installed %s = %q, want 1.0.0", name, got)
			}
		}
	})
}

func TestManagerV1LockfileMigration(t *testing.T) {
	reg := newMockNPMRegistry(t, map[string]mockPkgEntry{
		"esbuild": {
			DistTags: map[string]string{"latest": "0.28.2"},
			Versions: map[string]mockVersionSpec{
				"0.28.2": {
					Version: "0.28.2",
					OptionalDependencies: map[string]string{
						"@esbuild/linux-x64":    "0.28.2",
						"@esbuild/darwin-arm64": "0.28.2",
					},
				},
			},
		},
		"@esbuild/linux-x64": {
			DistTags: map[string]string{"latest": "0.28.2"},
			Versions: map[string]mockVersionSpec{
				"0.28.2": {
					Version: "0.28.2",
					OS:      []string{"linux"},
					CPU:     []string{"x64"},
				},
			},
		},
		"@esbuild/darwin-arm64": {
			DistTags: map[string]string{"latest": "0.28.2"},
			Versions: map[string]mockVersionSpec{
				"0.28.2": {
					Version: "0.28.2",
					OS:      []string{"darwin"},
					CPU:     []string{"arm64"},
				},
			},
		},
	})

	cfg := isolateEnv(t, reg.server.URL)
	var progress bytes.Buffer
	mgr := pkgmgr.NewManager(cfg)
	mgr.Platform = platform.Platform{OS: "linux", CPU: "x64", Libc: "glibc"}
	mgr.ProgressWriter = &progress

	projDir := createProject(t, "v1-migration-app", map[string]string{"esbuild": "^0.28.2"}, nil)
	v1Lock := `lockfile_version = 1

[root]
name = "v1-migration-app"

[root.dependencies]
esbuild = "^0.28.2"

[root.resolved]
esbuild = "0.28.2"

[[packages]]
name = "esbuild"
version = "0.28.2"
resolved = "` + reg.server.URL + `/tarballs/esbuild/0.28.2.tgz"
`
	lockPath := filepath.Join(projDir, lockfile.LockfileName)
	if err := os.WriteFile(lockPath, []byte(v1Lock), 0o644); err != nil {
		t.Fatalf("write v1 n1.lock: %v", err)
	}

	const migrationNotice = "n1.lock uses version 1 (current is 3); re-resolving dependencies..."

	// 1. --frozen-lockfile MUST fail wrapping ErrFrozenLockfile with regeneration guidance and leave v1 n1.lock untouched.
	_, err := mgr.Install(context.Background(), projDir, true)
	if err == nil {
		t.Fatal("expected frozen Install with v1 n1.lock to fail, got nil")
	}
	if !errors.Is(err, pkgmgr.ErrFrozenLockfile) {
		t.Errorf("expected errors.Is(err, pkgmgr.ErrFrozenLockfile), got: %v", err)
	}
	if !errors.Is(err, lockfile.ErrUnsupportedVersion) {
		t.Errorf("expected errors.Is(err, lockfile.ErrUnsupportedVersion), got: %v", err)
	}
	if !strings.Contains(err.Error(), "without --frozen-lockfile to regenerate it") {
		t.Errorf("frozen v1 error missing regeneration guidance: %q", err.Error())
	}
	if strings.Contains(progress.String(), migrationNotice) {
		t.Errorf("frozen v1 failure should not emit non-frozen migration notice, got:\n%s", progress.String())
	}
	afterFrozen, err := os.ReadFile(lockPath)
	if err != nil {
		t.Fatalf("read n1.lock after frozen failure: %v", err)
	}
	if string(afterFrozen) != v1Lock {
		t.Error("v1 n1.lock was modified on failed frozen Install")
	}

	// 2. Non-frozen Install emits the one-time migration notice and regenerates v2 n1.lock.
	progress.Reset()
	reg.resetCounts()
	res, err := mgr.Install(context.Background(), projDir, false)
	if err != nil {
		t.Fatalf("non-frozen Install migration failed: %v", err)
	}
	if res.FromLockfile {
		t.Error("expected FromLockfile=false when regenerating v1 n1.lock")
	}
	if res.TotalPackages != 2 {
		t.Errorf("TotalPackages = %d, want 2 (esbuild + @esbuild/linux-x64)", res.TotalPackages)
	}
	if count := strings.Count(progress.String(), migrationNotice); count != 1 {
		t.Errorf("expected migration notice exactly once, got %d times in:\n%s", count, progress.String())
	}

	lf, err := lockfile.Read(projDir)
	if err != nil {
		t.Fatalf("lockfile.Read after migration: %v", err)
	}
	if lf.LockfileVersion != lockfile.CurrentVersion {
		t.Errorf("migrated lockfile_version = %d, want %d", lf.LockfileVersion, lockfile.CurrentVersion)
	}
	pkgMap := lf.PackageMap()
	if _, ok := pkgMap["@esbuild/linux-x64@0.28.2"]; !ok {
		t.Error("expected migrated v2 n1.lock to include @esbuild/linux-x64@0.28.2")
	}
	if _, ok := pkgMap["@esbuild/darwin-arm64@0.28.2"]; !ok {
		t.Error("expected migrated v2 n1.lock to include @esbuild/darwin-arm64@0.28.2")
	}

	nm := filepath.Join(projDir, "node_modules")
	if got := readInstalledPkgVersion(t, filepath.Join(nm, "@esbuild", "linux-x64")); got != "0.28.2" {
		t.Errorf("installed @esbuild/linux-x64 = %q, want 0.28.2", got)
	}
	assertPathMissing(t, filepath.Join(nm, "@esbuild", "darwin-arm64"))

	// 3. Subsequent Install uses v2 fast path and does not repeat the migration notice.
	progress.Reset()
	reg.resetCounts()
	res2, err := mgr.Install(context.Background(), projDir, false)
	if err != nil {
		t.Fatalf("post-migration Install failed: %v", err)
	}
	if !res2.FromLockfile {
		t.Error("expected FromLockfile=true after v2 regeneration")
	}
	if strings.Contains(progress.String(), migrationNotice) {
		t.Errorf("migration notice must not repeat after regeneration:\n%s", progress.String())
	}
}

func TestManagerOptionalDependenciesInPackageJSONAndUnknownKeysPreserved(t *testing.T) {
	reg := newMockNPMRegistry(t, map[string]mockPkgEntry{
		"core-lib": {
			DistTags: map[string]string{"latest": "1.2.0"},
			Versions: map[string]mockVersionSpec{
				"1.2.0": {Version: "1.2.0"},
			},
		},
		"opt-any": {
			DistTags: map[string]string{"latest": "2.0.0"},
			Versions: map[string]mockVersionSpec{
				"2.0.0": {Version: "2.0.0"},
			},
		},
		"opt-darwin": {
			DistTags: map[string]string{"latest": "3.0.0"},
			Versions: map[string]mockVersionSpec{
				"3.0.0": {
					Version: "3.0.0",
					OS:      []string{"darwin"},
				},
			},
		},
		"react": {
			DistTags: map[string]string{"latest": "18.3.1"},
			Versions: map[string]mockVersionSpec{
				"18.3.1": {Version: "18.3.1"},
			},
		},
	})

	cfg := isolateEnv(t, reg.server.URL)
	mgr := pkgmgr.NewManager(cfg)
	mgr.Platform = platform.Platform{OS: "linux", CPU: "x64", Libc: "glibc"}

	projDir := t.TempDir()
	initialPkgJSON := `{
  "name": "preserve-keys-app",
  "version": "1.0.0",
  "type": "module",
  "exports": {
    ".": "./dist/index.js",
    "./utils": "./dist/utils.js"
  },
  "peerDependencies": {
    "react": ">=18.0.0"
  },
  "optionalDependencies": {
    "opt-any": "^2.0.0",
    "opt-darwin": "^3.0.0"
  }
}
`
	pkgPath := filepath.Join(projDir, project.PackageJSONFile)
	if err := os.WriteFile(pkgPath, []byte(initialPkgJSON), 0o644); err != nil {
		t.Fatalf("write initial package.json: %v", err)
	}

	assertUnknownKeysIntact := func(t *testing.T, stage string) {
		t.Helper()
		rawBytes, err := os.ReadFile(pkgPath)
		if err != nil {
			t.Fatalf("%s: read package.json: %v", stage, err)
		}
		var doc map[string]any
		if err := json.Unmarshal(rawBytes, &doc); err != nil {
			t.Fatalf("%s: unmarshal package.json: %v\ncontent:\n%s", stage, err, string(rawBytes))
		}
		if got, _ := doc["type"].(string); got != "module" {
			t.Errorf("%s: package.json type = %v, want %q", stage, doc["type"], "module")
		}
		exportsMap, ok := doc["exports"].(map[string]any)
		if !ok || exportsMap["."] != "./dist/index.js" || exportsMap["./utils"] != "./dist/utils.js" {
			t.Errorf("%s: package.json exports corrupted: %#v", stage, doc["exports"])
		}
		peerMap, ok := doc["peerDependencies"].(map[string]any)
		if !ok || peerMap["react"] != ">=18.0.0" {
			t.Errorf("%s: package.json peerDependencies corrupted: %#v", stage, doc["peerDependencies"])
		}
	}

	// 1. Install handles root optionalDependencies + root peerDependencies: installs opt-any & react, skips opt-darwin on linux.
	reg.resetCounts()
	instRes, err := mgr.Install(context.Background(), projDir, false)
	if err != nil {
		t.Fatalf("Install failed: %v", err)
	}
	if instRes.TotalPackages != 2 {
		t.Errorf("Install TotalPackages = %d, want 2 (opt-any + root peer react)", instRes.TotalPackages)
	}
	if got := reg.tarballDownloadCount("opt-darwin@3.0.0"); got != 0 {
		t.Errorf("expected 0 downloads for incompatible root optional opt-darwin, got %d", got)
	}
	nm := filepath.Join(projDir, "node_modules")
	if got := readInstalledPkgVersion(t, filepath.Join(nm, "opt-any")); got != "2.0.0" {
		t.Errorf("installed opt-any = %q, want 2.0.0", got)
	}
	if got := readInstalledPkgVersion(t, filepath.Join(nm, "react")); got != "18.3.1" {
		t.Errorf("installed root peer react = %q, want 18.3.1", got)
	}
	assertPathMissing(t, filepath.Join(nm, "opt-darwin"))

	// 2. Add a required package keeps optionalDependencies and preserves unknown top-level keys.
	if _, err := mgr.Add(context.Background(), projDir, []string{"core-lib"}, false); err != nil {
		t.Fatalf("Add(core-lib) failed: %v", err)
	}
	assertUnknownKeysIntact(t, "after Add(core-lib)")

	pkg, err := project.ReadPackageJSON(projDir)
	if err != nil {
		t.Fatalf("ReadPackageJSON after Add(core-lib): %v", err)
	}
	if pkg.Dependencies["core-lib"] != "^1.2.0" {
		t.Errorf("dependencies[core-lib] = %q, want ^1.2.0", pkg.Dependencies["core-lib"])
	}
	if pkg.OptionalDependencies["opt-any"] != "^2.0.0" || pkg.OptionalDependencies["opt-darwin"] != "^3.0.0" {
		t.Errorf("optionalDependencies unexpected after Add(core-lib): %v", pkg.OptionalDependencies)
	}

	// 3. Add an existing optionalDependency as devDependency moves it out of optionalDependencies.
	if _, err := mgr.Add(context.Background(), projDir, []string{"opt-any"}, true); err != nil {
		t.Fatalf("Add(opt-any, dev) failed: %v", err)
	}
	assertUnknownKeysIntact(t, "after Add(opt-any, dev)")

	pkg, err = project.ReadPackageJSON(projDir)
	if err != nil {
		t.Fatalf("ReadPackageJSON after moving opt-any: %v", err)
	}
	if pkg.DevDependencies["opt-any"] != "^2.0.0" {
		t.Errorf("devDependencies[opt-any] = %q, want ^2.0.0", pkg.DevDependencies["opt-any"])
	}
	if _, stillOpt := pkg.OptionalDependencies["opt-any"]; stillOpt {
		t.Errorf("expected opt-any to be removed from optionalDependencies, got %v", pkg.OptionalDependencies)
	}
	if pkg.OptionalDependencies["opt-darwin"] != "^3.0.0" {
		t.Errorf("expected opt-darwin to remain in optionalDependencies, got %v", pkg.OptionalDependencies)
	}

	// 4. Remove a package declared only in optionalDependencies succeeds and preserves unknown top-level keys.
	rmRes, err := mgr.Remove(context.Background(), projDir, []string{"opt-darwin"})
	if err != nil {
		t.Fatalf("Remove(opt-darwin) failed: %v", err)
	}
	if rmRes.TotalPackages != 3 {
		t.Errorf("Remove(opt-darwin) TotalPackages = %d, want 3 (core-lib, opt-any, react)", rmRes.TotalPackages)
	}
	assertUnknownKeysIntact(t, "after Remove(opt-darwin)")

	pkg, err = project.ReadPackageJSON(projDir)
	if err != nil {
		t.Fatalf("ReadPackageJSON after Remove(opt-darwin): %v", err)
	}
	if len(pkg.OptionalDependencies) != 0 {
		t.Errorf("expected empty optionalDependencies after removing opt-darwin, got %v", pkg.OptionalDependencies)
	}

	lf, err := lockfile.Read(projDir)
	if err != nil {
		t.Fatalf("lockfile.Read after Remove(opt-darwin): %v", err)
	}
	if !lf.MatchesManifest(pkg) {
		t.Error("expected n1.lock to match package.json after Remove(opt-darwin)")
	}
	if _, exists := lf.PackageMap()["opt-darwin@3.0.0"]; exists {
		t.Error("expected opt-darwin@3.0.0 to be removed from n1.lock")
	}
}
