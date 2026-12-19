package globalpkg_test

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
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/pelletier/go-toml/v2"

	"github.com/tako-dayo8/n1/internal/config"
	"github.com/tako-dayo8/n1/internal/globalpkg"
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
	revs     map[string]int          // "<name>" -> revision for ETag invalidation

	tarballDownloads map[string]int // "<name>@<version>" -> count (guarded by mu)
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
		revs:             make(map[string]int, len(pkgs)),
		tarballDownloads: make(map[string]int),
	}

	for name, entry := range pkgs {
		r.setPackage(name, entry)
	}

	// Use NewUnstartedServer so r.server is initialized before any request handler runs.
	r.server = httptest.NewUnstartedServer(http.HandlerFunc(r.handleHTTP))
	r.server.Start()
	t.Cleanup(r.server.Close)
	return r
}

func (r *mockNPMRegistry) setPackage(name string, entry mockPkgEntry) {
	r.t.Helper()

	built := make(map[string]builtTarball, len(entry.Versions))
	for ver, spec := range entry.Versions {
		v := spec.Version
		if v == "" {
			v = ver
		}
		tgz := buildMockTarball(r.t, name, v, spec.Bin, spec.Files)
		sum := sha512.Sum512(tgz)
		integrity := "sha512-" + base64.StdEncoding.EncodeToString(sum[:])

		served := tgz
		if spec.TamperTarball {
			served = append([]byte(nil), tgz...)
			served[len(served)-1] ^= 0xff
		}
		built[name+"@"+v] = builtTarball{
			bytes:     served,
			integrity: integrity,
			status:    spec.TarballStatus,
		}
	}

	r.mu.Lock()
	r.packages[name] = entry
	r.revs[name]++
	for k, tb := range built {
		r.tarballs[k] = tb
	}
	r.mu.Unlock()
}

func (r *mockNPMRegistry) resetCounts() {
	r.metaHits.Store(0)
	r.versionMetaHits.Store(0)
	r.tarballHits.Store(0)
	r.mu.Lock()
	clear(r.tarballDownloads)
	r.mu.Unlock()
}

func (r *mockNPMRegistry) tarballDownloadCount(pkgKey string) int {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.tarballDownloads[pkgKey]
}

func (r *mockNPMRegistry) handleHTTP(w http.ResponseWriter, req *http.Request) {
	if strings.HasPrefix(req.URL.Path, "/tarballs/") {
		r.tarballHits.Add(1)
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
	if strings.HasPrefix(pkgName, "@") &&
		!strings.Contains(encodedPkg, "%2f") &&
		!strings.Contains(encodedPkg, "%2F") {
		http.Error(w, fmt.Sprintf("scoped package path %q must encode slash as %%2f", req.URL.EscapedPath()), http.StatusBadRequest)
		return
	}

	r.mu.RLock()
	entry, ok := r.packages[pkgName]
	rev := r.revs[pkgName]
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

	etag := fmt.Sprintf(`"mock-%s-r%d"`, config.EncodePackageName(pkgName), rev)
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

func buildMockTarball(t *testing.T, pkgName, version string, bin any, files map[string]string) []byte {
	t.Helper()

	var buf bytes.Buffer
	gzw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gzw)

	allFiles := make(map[string]string, len(files)+2)
	for k, v := range files {
		allFiles[k] = v
	}
	if _, hasPkg := allFiles["package.json"]; !hasPkg {
		pkgObj := map[string]any{
			"name":    pkgName,
			"version": version,
		}
		if bin != nil {
			pkgObj["bin"] = bin
		}
		pkgJSON, err := json.Marshal(pkgObj)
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

	keys := make([]string, 0, len(allFiles))
	for k := range allFiles {
		keys = append(keys, k)
	}
	slices.Sort(keys)

	for _, relPath := range keys {
		data := []byte(allFiles[relPath])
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

func isolateConfig(t *testing.T, registryURL string) *config.Config {
	t.Helper()
	return isolateConfigAt(t, filepath.Join(t.TempDir(), "n1-home"), registryURL)
}

func isolateConfigAt(t *testing.T, n1Home, registryURL string) *config.Config {
	t.Helper()

	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv(config.EnvHome, n1Home)
	t.Setenv(config.EnvRegistry, registryURL)
	t.Setenv(config.EnvNodeMirror, "http://127.0.0.1:1")

	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("config.Load(): %v", err)
	}
	return cfg
}

func exposedBinPath(cfg *config.Config, cmdName string) string {
	if runtime.GOOS == "windows" {
		return filepath.Join(cfg.BinDir(), cmdName+".cmd")
	}
	return filepath.Join(cfg.BinDir(), cmdName)
}

func isolatedPkgDir(cfg *config.Config, pkgName string) string {
	return filepath.Join(cfg.GlobalPackagesDir(), config.EncodePackageName(pkgName))
}

func assertPathMissing(t *testing.T, p string) {
	t.Helper()
	if _, err := os.Lstat(p); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("expected %q not to exist, lstat err: %v", p, err)
	}
}

func assertGlobalBinExposed(t *testing.T, cfg *config.Config, pkgName, cmdName, wantScriptSubstring string) {
	t.Helper()

	encoded := config.EncodePackageName(pkgName)
	binPath := exposedBinPath(cfg, cmdName)

	if runtime.GOOS == "windows" {
		raw, err := os.ReadFile(binPath)
		if err != nil {
			t.Fatalf("read Windows bin wrapper %s: %v", binPath, err)
		}
		content := string(raw)
		wantRel := fmt.Sprintf(`..\global\packages\%s\node_modules\.bin\%s.cmd`, encoded, cmdName)
		wantCall := fmt.Sprintf(`call "%%~dp0\%s" %%*`, wantRel)
		if !strings.HasPrefix(content, "@ECHO off") {
			t.Errorf("Windows bin wrapper %s missing @ECHO off header:\n%s", binPath, content)
		}
		if !strings.Contains(content, wantCall) {
			t.Errorf("Windows bin wrapper %s missing expected call %q:\ngot:\n%s", binPath, wantCall, content)
		}

		// Verify the referenced isolated .bin/<cmd>.cmd exists and points to a real script.
		isolatedCmd := filepath.Join(isolatedPkgDir(cfg, pkgName), "node_modules", ".bin", cmdName+".cmd")
		if _, err := os.Stat(isolatedCmd); err != nil {
			t.Fatalf("expected isolated Windows .bin wrapper %s to exist: %v", isolatedCmd, err)
		}
		if wantScriptSubstring != "" {
			isolatedCmdRaw, err := os.ReadFile(isolatedCmd)
			if err != nil {
				t.Fatalf("read isolated .bin wrapper %s: %v", isolatedCmd, err)
			}
			// Extract relative path from `node "%~dp0\<rel>" %*`.
			const marker = `"%~dp0\`
			idx := strings.Index(string(isolatedCmdRaw), marker)
			if idx < 0 {
				t.Fatalf("isolated .bin wrapper %s has unexpected format:\n%s", isolatedCmd, string(isolatedCmdRaw))
			}
			rest := string(isolatedCmdRaw)[idx+len(marker):]
			end := strings.Index(rest, `"`)
			if end < 0 {
				t.Fatalf("isolated .bin wrapper %s missing closing quote:\n%s", isolatedCmd, string(isolatedCmdRaw))
			}
			targetScript := filepath.Join(filepath.Dir(isolatedCmd), filepath.FromSlash(strings.ReplaceAll(rest[:end], `\`, "/")))
			scriptBytes, err := os.ReadFile(targetScript)
			if err != nil {
				t.Fatalf("read resolved Windows bin script %s: %v", targetScript, err)
			}
			if !strings.Contains(string(scriptBytes), wantScriptSubstring) {
				t.Errorf("resolved bin script %s does not contain %q:\n%s", targetScript, wantScriptSubstring, string(scriptBytes))
			}
		}
		return
	}

	// Unix: verify relative symlink, target resolution, executable permission, and script content.
	linfo, err := os.Lstat(binPath)
	if err != nil {
		t.Fatalf("lstat %s: %v", binPath, err)
	}
	if linfo.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("expected %s to be a symlink, got mode %v", binPath, linfo.Mode())
	}

	rawTarget, err := os.Readlink(binPath)
	if err != nil {
		t.Fatalf("readlink %s: %v", binPath, err)
	}
	if filepath.IsAbs(rawTarget) {
		t.Errorf("expected relative symlink for %s, got absolute %q", binPath, rawTarget)
	}
	wantRel := filepath.Join("..", "global", "packages", encoded, "node_modules", ".bin", cmdName)
	if rawTarget != wantRel {
		t.Errorf("symlink %s target = %q, want %q", binPath, rawTarget, wantRel)
	}

	resolved, err := filepath.EvalSymlinks(binPath)
	if err != nil {
		t.Fatalf("EvalSymlinks(%s): %v", binPath, err)
	}
	canonPkgRoot, err := filepath.EvalSymlinks(isolatedPkgDir(cfg, pkgName))
	if err != nil {
		t.Fatalf("EvalSymlinks(%s): %v", isolatedPkgDir(cfg, pkgName), err)
	}
	wantPrefix := filepath.Join(canonPkgRoot, "node_modules") + string(filepath.Separator)
	if !strings.HasPrefix(resolved, wantPrefix) {
		t.Errorf("resolved symlink %q is outside expected isolated node_modules %q", resolved, wantPrefix)
	}

	statInfo, err := os.Stat(binPath)
	if err != nil {
		t.Fatalf("stat %s: %v", binPath, err)
	}
	if statInfo.Mode().Perm()&0o111 == 0 {
		t.Errorf("expected bin target %s to be executable, mode %v", binPath, statInfo.Mode().Perm())
	}

	if wantScriptSubstring != "" {
		scriptBytes, err := os.ReadFile(resolved)
		if err != nil {
			t.Fatalf("read resolved bin script %s: %v", resolved, err)
		}
		if !strings.Contains(string(scriptBytes), wantScriptSubstring) {
			t.Errorf("resolved bin script %s does not contain %q:\n%s", resolved, wantScriptSubstring, string(scriptBytes))
		}
	}
}

func readRawManifest(t *testing.T, cfg *config.Config) globalpkg.Manifest {
	t.Helper()
	data, err := os.ReadFile(cfg.GlobalManifestFile())
	if err != nil {
		t.Fatalf("read packages.toml: %v", err)
	}
	var mf globalpkg.Manifest
	if err := toml.Unmarshal(data, &mf); err != nil {
		t.Fatalf("unmarshal packages.toml: %v\ncontent:\n%s", err, string(data))
	}
	return mf
}

func readInstalledPkgVersion(t *testing.T, pkgDir string) string {
	t.Helper()
	pkg, err := project.ReadPackageJSON(pkgDir)
	if err != nil {
		t.Fatalf("ReadPackageJSON(%q): %v", pkgDir, err)
	}
	return pkg.Version
}

func TestListEmptyOfflineAndValidation(t *testing.T) {
	reg := newMockNPMRegistry(t, nil)

	t.Run("missing packages.toml returns empty slice with nil error and zero network calls", func(t *testing.T) {
		cfg := isolateConfig(t, reg.server.URL)
		mgr := globalpkg.NewManager(cfg)

		reg.resetCounts()
		entries, err := mgr.List()
		if err != nil {
			t.Fatalf("List() returned error: %v", err)
		}
		if entries == nil || len(entries) != 0 {
			t.Fatalf("List() = %#v, want non-nil empty slice", entries)
		}
		if hits := reg.metaHits.Load() + reg.tarballHits.Load(); hits != 0 {
			t.Errorf("expected 0 network requests during List(), got %d", hits)
		}
		assertPathMissing(t, cfg.GlobalManifestFile())
	})

	t.Run("corrupted or unsupported manifest_version returns error", func(t *testing.T) {
		cfg := isolateConfig(t, reg.server.URL)
		if err := cfg.EnsureDirs(); err != nil {
			t.Fatalf("EnsureDirs: %v", err)
		}
		mgr := globalpkg.NewManager(cfg)

		if err := os.WriteFile(cfg.GlobalManifestFile(), []byte("not = [valid toml"), 0o644); err != nil {
			t.Fatalf("write invalid toml: %v", err)
		}
		if _, err := mgr.List(); err == nil {
			t.Error("expected List() to fail on invalid TOML, got nil")
		}

		if err := os.WriteFile(cfg.GlobalManifestFile(), []byte("manifest_version = 99\n"), 0o644); err != nil {
			t.Fatalf("write unsupported version: %v", err)
		}
		if _, err := mgr.List(); err == nil {
			t.Error("expected List() to fail on unsupported manifest_version, got nil")
		}
	})

	t.Run("nil manager and nil config return errors", func(t *testing.T) {
		var nilMgr *globalpkg.Manager
		if _, err := nilMgr.List(); err == nil {
			t.Error("expected nilMgr.List() error")
		}
		if _, err := nilMgr.Add(context.Background(), []string{"foo"}); err == nil {
			t.Error("expected nilMgr.Add() error")
		}
		if _, err := nilMgr.Remove(context.Background(), []string{"foo"}); err == nil {
			t.Error("expected nilMgr.Remove() error")
		}

		noCfgMgr := globalpkg.NewManager(nil)
		if _, err := noCfgMgr.List(); err == nil {
			t.Error("expected noCfgMgr.List() error")
		}
		if _, err := noCfgMgr.Add(context.Background(), []string{"foo"}); err == nil {
			t.Error("expected noCfgMgr.Add() error")
		}
		if _, err := noCfgMgr.Remove(context.Background(), []string{"foo"}); err == nil {
			t.Error("expected noCfgMgr.Remove() error")
		}
	})
}

func TestAddSingleMultipleScopedRangeAndNoBin(t *testing.T) {
	reg := newMockNPMRegistry(t, map[string]mockPkgEntry{
		"alpha": {
			DistTags: map[string]string{"latest": "1.2.0"},
			Versions: map[string]mockVersionSpec{
				"1.2.0": {
					Version: "1.2.0",
					Bin:     map[string]string{"alpha-cli": "bin/alpha.js"},
					Files: map[string]string{
						"bin/alpha.js": "#!/usr/bin/env node\nconsole.log('alpha-1.2.0');\n",
					},
				},
			},
		},
		"zebra": {
			DistTags: map[string]string{"latest": "3.0.0"},
			Versions: map[string]mockVersionSpec{
				"3.0.0": {
					Version: "3.0.0",
					Bin: map[string]string{
						"z-two": "bin/two.js",
						"z-one": "bin/one.js",
					},
					Files: map[string]string{
						"bin/one.js": "#!/usr/bin/env node\nconsole.log('zebra-one-3.0.0');\n",
						"bin/two.js": "#!/usr/bin/env node\nconsole.log('zebra-two-3.0.0');\n",
					},
				},
			},
		},
		"@scope/tool": {
			DistTags: map[string]string{"latest": "2.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {
					Version: "1.0.0",
					Bin:     "bin/tool.js",
					Files: map[string]string{
						"bin/tool.js": "#!/usr/bin/env node\nconsole.log('scope-tool-1.0.0');\n",
					},
				},
				"1.2.3": {
					Version: "1.2.3",
					Bin:     "bin/tool.js",
					Files: map[string]string{
						"bin/tool.js": "#!/usr/bin/env node\nconsole.log('scope-tool-1.2.3');\n",
					},
				},
				"2.0.0": {
					Version: "2.0.0",
					Bin:     "bin/tool.js",
					Files: map[string]string{
						"bin/tool.js": "#!/usr/bin/env node\nconsole.log('scope-tool-2.0.0');\n",
					},
				},
			},
		},
		"pinned-tool": {
			DistTags: map[string]string{"latest": "2.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {
					Version: "1.0.0",
					Bin:     map[string]string{"pinned": "bin/pinned.js"},
					Files: map[string]string{
						"bin/pinned.js": "#!/usr/bin/env node\nconsole.log('pinned-1.0.0');\n",
					},
				},
				"2.0.0": {
					Version: "2.0.0",
					Bin:     map[string]string{"pinned": "bin/pinned.js"},
					Files: map[string]string{
						"bin/pinned.js": "#!/usr/bin/env node\nconsole.log('pinned-2.0.0');\n",
					},
				},
			},
		},
		"lib-no-bin": {
			DistTags: map[string]string{"latest": "0.5.0"},
			Versions: map[string]mockVersionSpec{
				"0.5.0": {
					Version: "0.5.0",
				},
			},
		},
	})

	t.Run("single package, multiple packages, scoped package, version ranges, and no-bin package", func(t *testing.T) {
		cfg := isolateConfigAt(t, filepath.Join(t.TempDir(), "n1 home with spaces"), reg.server.URL)
		var progress bytes.Buffer
		mgr := globalpkg.NewManager(cfg)
		mgr.ProgressWriter = &progress

		// 1. Add single bare package.
		res1, err := mgr.Add(context.Background(), []string{"alpha"})
		if err != nil {
			t.Fatalf("Add(alpha): %v", err)
		}
		if res1.Downloaded != 1 {
			t.Errorf("Downloaded = %d, want 1", res1.Downloaded)
		}
		if len(res1.Installed) != 1 {
			t.Fatalf("len(Installed) = %d, want 1", len(res1.Installed))
		}
		if res1.Installed[0].Name != "alpha" || res1.Installed[0].Spec != "^1.2.0" || res1.Installed[0].Version != "1.2.0" {
			t.Errorf("unexpected alpha entry: %+v", res1.Installed[0])
		}
		if !slices.Equal(res1.Installed[0].Bins, []string{"alpha-cli"}) {
			t.Errorf("alpha bins = %v, want [alpha-cli]", res1.Installed[0].Bins)
		}
		if progress.Len() == 0 {
			t.Error("expected ProgressWriter to receive progress output")
		}
		assertGlobalBinExposed(t, cfg, "alpha", "alpha-cli", "alpha-1.2.0")

		// 2. Add multiple packages including scoped package with range and exact pinned version.
		// Also duplicate pinned-tool to verify last-spec-wins deduplication.
		res2, err := mgr.Add(context.Background(), []string{
			"zebra",
			"pinned-tool@2.0.0",
			"@scope/tool@^1.0.0",
			"pinned-tool@1.0.0",
		})
		if err != nil {
			t.Fatalf("Add(multiple): %v", err)
		}
		if res2.Downloaded != 3 {
			t.Errorf("Downloaded = %d, want 3", res2.Downloaded)
		}
		if len(res2.Installed) != 3 {
			t.Fatalf("len(Installed) = %d, want 3", len(res2.Installed))
		}
		// AddResult.Installed must be sorted by Name ascending.
		gotNames := []string{res2.Installed[0].Name, res2.Installed[1].Name, res2.Installed[2].Name}
		wantNames := []string{"@scope/tool", "pinned-tool", "zebra"}
		if !slices.Equal(gotNames, wantNames) {
			t.Errorf("Installed names = %v, want %v", gotNames, wantNames)
		}
		if res2.Installed[0].Version != "1.2.3" || res2.Installed[0].Spec != "^1.0.0" {
			t.Errorf("@scope/tool entry = %+v, want version 1.2.3 spec ^1.0.0", res2.Installed[0])
		}
		if !slices.Equal(res2.Installed[0].Bins, []string{"tool"}) {
			t.Errorf("@scope/tool bins = %v, want [tool]", res2.Installed[0].Bins)
		}
		if res2.Installed[1].Version != "1.0.0" || res2.Installed[1].Spec != "1.0.0" {
			t.Errorf("pinned-tool entry = %+v, want last-wins version 1.0.0 spec 1.0.0", res2.Installed[1])
		}
		if !slices.Equal(res2.Installed[2].Bins, []string{"z-one", "z-two"}) {
			t.Errorf("zebra bins = %v, want sorted [z-one z-two]", res2.Installed[2].Bins)
		}

		assertGlobalBinExposed(t, cfg, "@scope/tool", "tool", "scope-tool-1.2.3")
		assertGlobalBinExposed(t, cfg, "pinned-tool", "pinned", "pinned-1.0.0")
		assertGlobalBinExposed(t, cfg, "zebra", "z-one", "zebra-one-3.0.0")
		assertGlobalBinExposed(t, cfg, "zebra", "z-two", "zebra-two-3.0.0")

		// Verify scoped package isolated directory uses encoded name (@scope+tool).
		scopedDir := isolatedPkgDir(cfg, "@scope/tool")
		if filepath.Base(scopedDir) != "@scope+tool" {
			t.Fatalf("unexpected encoded dir basename %q", filepath.Base(scopedDir))
		}
		if ver := readInstalledPkgVersion(t, filepath.Join(scopedDir, "node_modules", "@scope", "tool")); ver != "1.2.3" {
			t.Errorf("isolated @scope/tool version = %q, want 1.2.3", ver)
		}

		// 3. Add package with NO bin field -> succeeds with empty Bins and creates no bin entries.
		binsBefore, err := os.ReadDir(cfg.BinDir())
		if err != nil {
			t.Fatalf("ReadDir(BinDir) before no-bin add: %v", err)
		}
		res3, err := mgr.Add(context.Background(), []string{"lib-no-bin"})
		if err != nil {
			t.Fatalf("Add(lib-no-bin): %v", err)
		}
		if len(res3.Installed) != 1 || res3.Installed[0].Name != "lib-no-bin" || len(res3.Installed[0].Bins) != 0 {
			t.Errorf("unexpected lib-no-bin entry: %+v", res3.Installed)
		}
		binsAfter, err := os.ReadDir(cfg.BinDir())
		if err != nil {
			t.Fatalf("ReadDir(BinDir) after no-bin add: %v", err)
		}
		if len(binsAfter) != len(binsBefore) {
			t.Errorf("expected no new bin entries for lib-no-bin: before=%d after=%d", len(binsBefore), len(binsAfter))
		}
		if _, err := lockfile.Read(isolatedPkgDir(cfg, "lib-no-bin")); err != nil {
			t.Errorf("expected valid n1.lock in isolated lib-no-bin dir: %v", err)
		}

		// 4. Verify List() returns defensive copies.
		listed, err := mgr.List()
		if err != nil {
			t.Fatalf("List(): %v", err)
		}
		if len(listed) != 5 {
			t.Fatalf("len(List()) = %d, want 5", len(listed))
		}
		listed[0].Name = "mutated"
		listed[0].Bins[0] = "mutated-bin"
		listedAgain, err := mgr.List()
		if err != nil {
			t.Fatalf("second List(): %v", err)
		}
		if listedAgain[0].Name != "@scope/tool" || listedAgain[0].Bins[0] != "tool" {
			t.Errorf("List() did not return defensive copy: %+v", listedAgain[0])
		}
	})
}

func TestAddTransitiveDepsIsolation(t *testing.T) {
	reg := newMockNPMRegistry(t, map[string]mockPkgEntry{
		"cli-with-deps": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {
					Version:      "1.0.0",
					Dependencies: map[string]string{"dep-with-bin": "^1.0.0"},
					Bin:          map[string]string{"root-cli": "bin/root.js"},
					Files: map[string]string{
						"bin/root.js": "#!/usr/bin/env node\nconsole.log('root-cli-1.0.0');\n",
					},
				},
			},
		},
		"dep-with-bin": {
			DistTags: map[string]string{"latest": "1.4.0"},
			Versions: map[string]mockVersionSpec{
				"1.4.0": {
					Version: "1.4.0",
					Bin: map[string]string{
						"dep-cli": "bin/dep.js",
						"node":    "bin/dep-node.js", // transitive dep bin must NOT be exposed or trigger reserved check
					},
					Files: map[string]string{
						"bin/dep.js":      "#!/usr/bin/env node\nconsole.log('dep-cli-1.4.0');\n",
						"bin/dep-node.js": "#!/usr/bin/env node\nconsole.log('dep-node-1.4.0');\n",
					},
				},
			},
		},
		"iso-v1": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {
					Version:      "1.0.0",
					Dependencies: map[string]string{"shared-lib": "^1.0.0"},
					Bin:          map[string]string{"iso-v1": "bin/iso.js"},
					Files: map[string]string{
						"bin/iso.js": "#!/usr/bin/env node\nconsole.log('iso-v1');\n",
					},
				},
			},
		},
		"iso-v2": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {
					Version:      "1.0.0",
					Dependencies: map[string]string{"shared-lib": "^2.0.0"},
					Bin:          map[string]string{"iso-v2": "bin/iso.js"},
					Files: map[string]string{
						"bin/iso.js": "#!/usr/bin/env node\nconsole.log('iso-v2');\n",
					},
				},
			},
		},
		"shared-lib": {
			DistTags: map[string]string{"latest": "2.3.0"},
			Versions: map[string]mockVersionSpec{
				"1.5.0": {Version: "1.5.0"},
				"2.3.0": {Version: "2.3.0"},
			},
		},
	})

	cfg := isolateConfig(t, reg.server.URL)
	mgr := globalpkg.NewManager(cfg)

	res, err := mgr.Add(context.Background(), []string{"cli-with-deps"})
	if err != nil {
		t.Fatalf("Add(cli-with-deps): %v", err)
	}
	if res.Downloaded != 2 {
		t.Errorf("Downloaded = %d, want 2 (root + transitive dep)", res.Downloaded)
	}
	if len(res.Installed) != 1 || !slices.Equal(res.Installed[0].Bins, []string{"root-cli"}) {
		t.Fatalf("expected only root-cli in Installed.Bins, got %+v", res.Installed)
	}

	// Only root package's bin is exposed in ~/.n1/bin/.
	assertGlobalBinExposed(t, cfg, "cli-with-deps", "root-cli", "root-cli-1.0.0")
	assertPathMissing(t, exposedBinPath(cfg, "dep-cli"))
	assertPathMissing(t, exposedBinPath(cfg, "node"))

	// Isolated directory has n1.lock and node_modules with both root and transitive dep.
	pkgDir := isolatedPkgDir(cfg, "cli-with-deps")
	lf, err := lockfile.Read(pkgDir)
	if err != nil {
		t.Fatalf("lockfile.Read(%s): %v", pkgDir, err)
	}
	if len(lf.Packages) != 2 {
		t.Errorf("isolated lockfile packages = %d, want 2", len(lf.Packages))
	}
	if ver := readInstalledPkgVersion(t, filepath.Join(pkgDir, "node_modules", "cli-with-deps")); ver != "1.0.0" {
		t.Errorf("isolated root version = %q, want 1.0.0", ver)
	}
	if ver := readInstalledPkgVersion(t, filepath.Join(pkgDir, "node_modules", "dep-with-bin")); ver != "1.4.0" {
		t.Errorf("isolated transitive dep version = %q, want 1.4.0", ver)
	}

	// Verify conflicting transitive versions across two global packages coexist cleanly via isolation.
	if _, err := mgr.Add(context.Background(), []string{"iso-v1", "iso-v2"}); err != nil {
		t.Fatalf("Add(iso-v1, iso-v2): %v", err)
	}
	if ver := readInstalledPkgVersion(t, filepath.Join(isolatedPkgDir(cfg, "iso-v1"), "node_modules", "shared-lib")); ver != "1.5.0" {
		t.Errorf("iso-v1 shared-lib = %q, want 1.5.0", ver)
	}
	if ver := readInstalledPkgVersion(t, filepath.Join(isolatedPkgDir(cfg, "iso-v2"), "node_modules", "shared-lib")); ver != "2.3.0" {
		t.Errorf("iso-v2 shared-lib = %q, want 2.3.0", ver)
	}
}

func TestManifestDeterministicSorting(t *testing.T) {
	reg := newMockNPMRegistry(t, map[string]mockPkgEntry{
		"zeta": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {
					Version: "1.0.0",
					Bin: map[string]string{
						"z-cmd": "bin/z.js",
						"a-cmd": "bin/a.js",
						"m-cmd": "bin/m.js",
					},
					Files: map[string]string{
						"bin/z.js": "#!/usr/bin/env node\n",
						"bin/a.js": "#!/usr/bin/env node\n",
						"bin/m.js": "#!/usr/bin/env node\n",
					},
				},
			},
		},
		"alpha": {
			DistTags: map[string]string{"latest": "2.0.0"},
			Versions: map[string]mockVersionSpec{
				"2.0.0": {
					Version: "2.0.0",
					Bin: map[string]string{
						"beta-bin":  "bin/b.js",
						"alpha-bin": "bin/a.js",
					},
					Files: map[string]string{
						"bin/a.js": "#!/usr/bin/env node\n",
						"bin/b.js": "#!/usr/bin/env node\n",
					},
				},
			},
		},
		"@biomejs/biome": {
			DistTags: map[string]string{"latest": "1.9.4"},
			Versions: map[string]mockVersionSpec{
				"1.9.4": {
					Version: "1.9.4",
					Bin:     map[string]string{"biome": "bin/biome.js"},
					Files: map[string]string{
						"bin/biome.js": "#!/usr/bin/env node\n",
					},
				},
			},
		},
	})

	cfg := isolateConfig(t, reg.server.URL)
	mgr := globalpkg.NewManager(cfg)

	// Install in reverse alphabetical order across separate calls.
	for _, spec := range []string{"zeta", "alpha", "@biomejs/biome"} {
		if _, err := mgr.Add(context.Background(), []string{spec}); err != nil {
			t.Fatalf("Add(%s): %v", spec, err)
		}
	}

	mf := readRawManifest(t, cfg)
	if mf.ManifestVersion != globalpkg.CurrentManifestVersion {
		t.Errorf("manifest_version = %d, want %d", mf.ManifestVersion, globalpkg.CurrentManifestVersion)
	}
	if len(mf.Packages) != 3 {
		t.Fatalf("len(mf.Packages) = %d, want 3", len(mf.Packages))
	}

	wantEntries := []globalpkg.InstalledEntry{
		{Name: "@biomejs/biome", Spec: "^1.9.4", Version: "1.9.4", Bins: []string{"biome"}},
		{Name: "alpha", Spec: "^2.0.0", Version: "2.0.0", Bins: []string{"alpha-bin", "beta-bin"}},
		{Name: "zeta", Spec: "^1.0.0", Version: "1.0.0", Bins: []string{"a-cmd", "m-cmd", "z-cmd"}},
	}
	for i, want := range wantEntries {
		got := mf.Packages[i]
		if got.Name != want.Name || got.Spec != want.Spec || got.Version != want.Version || !slices.Equal(got.Bins, want.Bins) {
			t.Errorf("mf.Packages[%d] = %+v, want %+v", i, got, want)
		}
	}

	listed, err := mgr.List()
	if err != nil {
		t.Fatalf("List(): %v", err)
	}
	for i, want := range wantEntries {
		got := listed[i]
		if got.Name != want.Name || got.Spec != want.Spec || got.Version != want.Version || !slices.Equal(got.Bins, want.Bins) {
			t.Errorf("List()[%d] = %+v, want %+v", i, got, want)
		}
	}
}

func TestAddReinstallUpgradeAndObsoleteBinCleanup(t *testing.T) {
	reg := newMockNPMRegistry(t, map[string]mockPkgEntry{
		"stable-pkg": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {
					Version: "1.0.0",
					Bin:     map[string]string{"stable-cmd": "bin/stable.js"},
					Files: map[string]string{
						"bin/stable.js": "#!/usr/bin/env node\nconsole.log('stable-1.0.0');\n",
					},
				},
			},
		},
		"evolving": {
			DistTags: map[string]string{"latest": "2.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {
					Version: "1.0.0",
					Bin: map[string]string{
						"keep-cmd":   "bin/keep.js",
						"legacy-cmd": "bin/legacy.js",
					},
					Files: map[string]string{
						"bin/keep.js":   "#!/usr/bin/env node\nconsole.log('evolving-keep-1.0.0');\n",
						"bin/legacy.js": "#!/usr/bin/env node\nconsole.log('evolving-legacy-1.0.0');\n",
					},
				},
				"2.0.0": {
					Version: "2.0.0",
					Bin: map[string]string{
						"keep-cmd":   "bin/keep.js",
						"modern-cmd": "bin/modern.js",
					},
					Files: map[string]string{
						"bin/keep.js":   "#!/usr/bin/env node\nconsole.log('evolving-keep-2.0.0');\n",
						"bin/modern.js": "#!/usr/bin/env node\nconsole.log('evolving-modern-2.0.0');\n",
					},
				},
				"3.0.0": {
					Version: "3.0.0",
					// No bins in v3.0.0.
				},
			},
		},
	})

	cfg := isolateConfig(t, reg.server.URL)
	mgr := globalpkg.NewManager(cfg)

	// Install stable-pkg and evolving@1.0.0.
	if _, err := mgr.Add(context.Background(), []string{"stable-pkg", "evolving@1.0.0"}); err != nil {
		t.Fatalf("initial Add: %v", err)
	}
	assertGlobalBinExposed(t, cfg, "stable-pkg", "stable-cmd", "stable-1.0.0")
	assertGlobalBinExposed(t, cfg, "evolving", "keep-cmd", "evolving-keep-1.0.0")
	assertGlobalBinExposed(t, cfg, "evolving", "legacy-cmd", "evolving-legacy-1.0.0")

	// Upgrade evolving to 2.0.0: legacy-cmd removed, modern-cmd added, keep-cmd updated, stable-pkg untouched.
	upRes, err := mgr.Add(context.Background(), []string{"evolving@2.0.0"})
	if err != nil {
		t.Fatalf("upgrade Add(evolving@2.0.0): %v", err)
	}
	if len(upRes.Installed) != 1 || upRes.Installed[0].Version != "2.0.0" || !slices.Equal(upRes.Installed[0].Bins, []string{"keep-cmd", "modern-cmd"}) {
		t.Fatalf("unexpected upgrade Installed: %+v", upRes.Installed)
	}

	assertPathMissing(t, exposedBinPath(cfg, "legacy-cmd"))
	assertGlobalBinExposed(t, cfg, "evolving", "keep-cmd", "evolving-keep-2.0.0")
	assertGlobalBinExposed(t, cfg, "evolving", "modern-cmd", "evolving-modern-2.0.0")
	assertGlobalBinExposed(t, cfg, "stable-pkg", "stable-cmd", "stable-1.0.0")

	listed, err := mgr.List()
	if err != nil {
		t.Fatalf("List after upgrade: %v", err)
	}
	if len(listed) != 2 || listed[0].Name != "evolving" || listed[0].Version != "2.0.0" || listed[1].Name != "stable-pkg" {
		t.Errorf("unexpected List() after upgrade: %+v", listed)
	}

	// Upgrade evolving to 3.0.0 (no bins): all old bins cleaned up, stable-pkg still intact.
	if _, err := mgr.Add(context.Background(), []string{"evolving@3.0.0"}); err != nil {
		t.Fatalf("Add(evolving@3.0.0): %v", err)
	}
	assertPathMissing(t, exposedBinPath(cfg, "keep-cmd"))
	assertPathMissing(t, exposedBinPath(cfg, "modern-cmd"))
	assertGlobalBinExposed(t, cfg, "stable-pkg", "stable-cmd", "stable-1.0.0")

	// Downgrade back to evolving@1.0.0 -> warm store reuse (0 tarballs downloaded).
	reg.resetCounts()
	downRes, err := mgr.Add(context.Background(), []string{"evolving@1.0.0"})
	if err != nil {
		t.Fatalf("downgrade Add(evolving@1.0.0): %v", err)
	}
	if downRes.Downloaded != 0 {
		t.Errorf("Downloaded = %d, want 0 from warm store", downRes.Downloaded)
	}
	if hits := reg.tarballHits.Load(); hits != 0 {
		t.Errorf("tarballHits = %d, want 0 from warm store", hits)
	}
	assertGlobalBinExposed(t, cfg, "evolving", "keep-cmd", "evolving-keep-1.0.0")
	assertGlobalBinExposed(t, cfg, "evolving", "legacy-cmd", "evolving-legacy-1.0.0")
}

func TestAddReservedBinNamesRejected(t *testing.T) {
	reservedCases := []string{
		"n1",
		"n1x",
		"node",
		"npm",
		"npx",
		"NODE",
		"NPM",
		"NPX",
		"n1.exe",
		"node.cmd",
		"N1X.CMD",
		"Node.EXE",
		"npm.exe",
		"npm.cmd",
		"NPX.cmd",
		"npx.exe",
		"Npm.CMD",
		"Npx.EXE",
	}

	pkgs := map[string]mockPkgEntry{
		"good-cli": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {
					Version: "1.0.0",
					Bin:     map[string]string{"good-cmd": "bin/good.js"},
					Files:   map[string]string{"bin/good.js": "#!/usr/bin/env node\n"},
				},
			},
		},
		"npm": {
			DistTags: map[string]string{"latest": "10.9.0"},
			Versions: map[string]mockVersionSpec{
				"10.9.0": {
					Version: "10.9.0",
					Bin: map[string]string{
						"npm": "bin/npm-cli.js",
						"npx": "bin/npx-cli.js",
					},
					Files: map[string]string{
						"bin/npm-cli.js": "#!/usr/bin/env node\n",
						"bin/npx-cli.js": "#!/usr/bin/env node\n",
					},
				},
			},
		},
		"npx": {
			DistTags: map[string]string{"latest": "10.2.2"},
			Versions: map[string]mockVersionSpec{
				"10.2.2": {
					Version: "10.2.2",
					Bin:     "bin/npx-cli.js",
					Files:   map[string]string{"bin/npx-cli.js": "#!/usr/bin/env node\n"},
				},
			},
		},
	}
	for i, binName := range reservedCases {
		pkgName := fmt.Sprintf("evil-pkg-%d", i)
		pkgs[pkgName] = mockPkgEntry{
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {
					Version: "1.0.0",
					Bin:     map[string]string{binName: "bin/evil.js"},
					Files:   map[string]string{"bin/evil.js": "#!/usr/bin/env node\n"},
				},
			},
		}
	}

	reg := newMockNPMRegistry(t, pkgs)
	cfg := isolateConfig(t, reg.server.URL)
	if err := cfg.EnsureDirs(); err != nil {
		t.Fatalf("EnsureDirs: %v", err)
	}

	// Pre-populate existing shims in ~/.n1/bin/ with sentinel contents.
	sentinels := map[string]string{
		"n1":       "n1-binary-sentinel",
		"n1x":      "n1x-shim-sentinel",
		"node":     "node-shim-sentinel",
		"npm":      "npm-shim-sentinel",
		"npx":      "npx-shim-sentinel",
		"n1.exe":   "n1-exe-sentinel",
		"n1x.exe":  "n1x-exe-sentinel",
		"node.exe": "node-exe-sentinel",
		"node.cmd": "node-cmd-sentinel",
		"npm.exe":  "npm-exe-sentinel",
		"npm.cmd":  "npm-cmd-sentinel",
		"npx.exe":  "npx-exe-sentinel",
		"npx.cmd":  "npx-cmd-sentinel",
	}
	for name, content := range sentinels {
		p := filepath.Join(cfg.BinDir(), name)
		if err := os.WriteFile(p, []byte(content), 0o755); err != nil {
			t.Fatalf("write sentinel %s: %v", p, err)
		}
	}

	mgr := globalpkg.NewManager(cfg)

	for i, binName := range reservedCases {
		pkgName := fmt.Sprintf("evil-pkg-%d", i)
		t.Run("reject_"+binName, func(t *testing.T) {
			_, err := mgr.Add(context.Background(), []string{pkgName})
			if err == nil {
				t.Fatalf("expected Add(%s) declaring reserved bin %q to fail, got nil", pkgName, binName)
			}
			if !errors.Is(err, globalpkg.ErrReservedBinName) {
				t.Errorf("expected ErrReservedBinName for %q, got: %v", binName, err)
			}
			assertPathMissing(t, isolatedPkgDir(cfg, pkgName))
		})
	}

	t.Run("reject_npm_and_npx_packages_directly", func(t *testing.T) {
		for _, pkgName := range []string{"npm", "npx"} {
			_, err := mgr.Add(context.Background(), []string{pkgName})
			if !errors.Is(err, globalpkg.ErrReservedBinName) {
				t.Errorf("Add(%q) expected ErrReservedBinName, got: %v", pkgName, err)
			}
			assertPathMissing(t, isolatedPkgDir(cfg, pkgName))
		}
	})

	t.Run("multi-package batch containing reserved bin fails atomically", func(t *testing.T) {
		for _, badPkg := range []string{"evil-pkg-0", "npm", "npx"} {
			_, err := mgr.Add(context.Background(), []string{"good-cli", badPkg})
			if !errors.Is(err, globalpkg.ErrReservedBinName) {
				t.Fatalf("Add(good-cli, %s) expected ErrReservedBinName, got: %v", badPkg, err)
			}
			assertPathMissing(t, isolatedPkgDir(cfg, "good-cli"))
			assertPathMissing(t, isolatedPkgDir(cfg, badPkg))
			assertPathMissing(t, exposedBinPath(cfg, "good-cmd"))
		}
	})

	// Verify all pre-existing shims remain completely untouched and manifest has no packages.
	for name, want := range sentinels {
		p := filepath.Join(cfg.BinDir(), name)
		got, err := os.ReadFile(p)
		if err != nil {
			t.Fatalf("read sentinel %s after rejections: %v", p, err)
		}
		if string(got) != want {
			t.Errorf("sentinel %s was modified: got %q, want %q", p, string(got), want)
		}
	}
	listed, err := mgr.List()
	if err != nil {
		t.Fatalf("List(): %v", err)
	}
	if len(listed) != 0 {
		t.Errorf("expected empty installed list after reserved bin rejections, got %+v", listed)
	}
}

func TestAddBinConflicts(t *testing.T) {
	reg := newMockNPMRegistry(t, map[string]mockPkgEntry{
		"owner-pkg": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {
					Version: "1.0.0",
					Bin:     map[string]string{"shared-cmd": "bin/cmd.js"},
					Files:   map[string]string{"bin/cmd.js": "#!/usr/bin/env node\nconsole.log('owner-1.0.0');\n"},
				},
				"2.0.0": {
					Version: "2.0.0",
					Bin:     map[string]string{"owner-new-cmd": "bin/new.js"},
					Files:   map[string]string{"bin/new.js": "#!/usr/bin/env node\nconsole.log('owner-2.0.0');\n"},
				},
			},
		},
		"rival-pkg": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {
					Version: "1.0.0",
					Bin:     map[string]string{"shared-cmd": "bin/cmd.js"},
					Files:   map[string]string{"bin/cmd.js": "#!/usr/bin/env node\nconsole.log('rival-1.0.0');\n"},
				},
			},
		},
		"twin-a": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {
					Version: "1.0.0",
					Bin:     map[string]string{"collide": "bin/a.js"},
					Files:   map[string]string{"bin/a.js": "#!/usr/bin/env node\n"},
				},
			},
		},
		"twin-b": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {
					Version: "1.0.0",
					Bin:     map[string]string{"collide": "bin/b.js"},
					Files:   map[string]string{"bin/b.js": "#!/usr/bin/env node\n"},
				},
			},
		},
		"custom-pkg": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {
					Version: "1.0.0",
					Bin:     map[string]string{"custom-tool": "bin/custom.js"},
					Files:   map[string]string{"bin/custom.js": "#!/usr/bin/env node\n"},
				},
			},
		},
	})

	t.Run("conflict with another installed global package mentions owner", func(t *testing.T) {
		cfg := isolateConfig(t, reg.server.URL)
		mgr := globalpkg.NewManager(cfg)

		if _, err := mgr.Add(context.Background(), []string{"owner-pkg@1.0.0"}); err != nil {
			t.Fatalf("Add(owner-pkg): %v", err)
		}

		_, err := mgr.Add(context.Background(), []string{"rival-pkg"})
		if err == nil {
			t.Fatal("expected ErrBinConflict when rival-pkg declares shared-cmd, got nil")
		}
		if !errors.Is(err, globalpkg.ErrBinConflict) {
			t.Errorf("expected ErrBinConflict, got: %v", err)
		}
		if !strings.Contains(err.Error(), "owner-pkg") || !strings.Contains(err.Error(), "shared-cmd") {
			t.Errorf("expected conflict error to mention owner-pkg and shared-cmd, got: %v", err)
		}

		// Owner remains intact, rival is not installed.
		assertGlobalBinExposed(t, cfg, "owner-pkg", "shared-cmd", "owner-1.0.0")
		assertPathMissing(t, isolatedPkgDir(cfg, "rival-pkg"))
		listed, err := mgr.List()
		if err != nil {
			t.Fatalf("List(): %v", err)
		}
		if len(listed) != 1 || listed[0].Name != "owner-pkg" {
			t.Errorf("expected only owner-pkg installed, got %+v", listed)
		}
	})

	t.Run("conflict between two packages in the same Add call", func(t *testing.T) {
		cfg := isolateConfig(t, reg.server.URL)
		mgr := globalpkg.NewManager(cfg)

		_, err := mgr.Add(context.Background(), []string{"twin-a", "twin-b"})
		if err == nil {
			t.Fatal("expected ErrBinConflict for twin-a and twin-b in same Add(), got nil")
		}
		if !errors.Is(err, globalpkg.ErrBinConflict) {
			t.Errorf("expected ErrBinConflict, got: %v", err)
		}
		assertPathMissing(t, isolatedPkgDir(cfg, "twin-a"))
		assertPathMissing(t, isolatedPkgDir(cfg, "twin-b"))
		assertPathMissing(t, exposedBinPath(cfg, "collide"))

		listed, err := mgr.List()
		if err != nil {
			t.Fatalf("List(): %v", err)
		}
		if len(listed) != 0 {
			t.Errorf("expected empty List() after batch conflict, got %+v", listed)
		}
	})

	t.Run("unmanaged pre-existing file in ~/.n1/bin is rejected and left untouched", func(t *testing.T) {
		cfg := isolateConfig(t, reg.server.URL)
		if err := cfg.EnsureDirs(); err != nil {
			t.Fatalf("EnsureDirs: %v", err)
		}

		unmanagedPath := exposedBinPath(cfg, "custom-tool")
		const sentinel = "user-placed-unmanaged-binary\n"
		if err := os.WriteFile(unmanagedPath, []byte(sentinel), 0o755); err != nil {
			t.Fatalf("write unmanaged file: %v", err)
		}

		mgr := globalpkg.NewManager(cfg)
		_, err := mgr.Add(context.Background(), []string{"custom-pkg"})
		if err == nil {
			t.Fatal("expected ErrBinConflict for unmanaged file, got nil")
		}
		if !errors.Is(err, globalpkg.ErrBinConflict) {
			t.Errorf("expected ErrBinConflict, got: %v", err)
		}

		got, err := os.ReadFile(unmanagedPath)
		if err != nil {
			t.Fatalf("read unmanaged file after rejection: %v", err)
		}
		if string(got) != sentinel {
			t.Errorf("unmanaged file content modified: got %q, want %q", string(got), sentinel)
		}
		assertPathMissing(t, isolatedPkgDir(cfg, "custom-pkg"))

		listed, err := mgr.List()
		if err != nil {
			t.Fatalf("List(): %v", err)
		}
		if len(listed) != 0 {
			t.Errorf("expected empty List() after unmanaged file conflict, got %+v", listed)
		}
	})

	t.Run("bin ownership handoff within same batch succeeds when previous owner drops bin", func(t *testing.T) {
		cfg := isolateConfig(t, reg.server.URL)
		mgr := globalpkg.NewManager(cfg)

		if _, err := mgr.Add(context.Background(), []string{"owner-pkg@1.0.0"}); err != nil {
			t.Fatalf("Add(owner-pkg@1.0.0): %v", err)
		}
		// Upgrade owner-pkg to 2.0.0 (drops shared-cmd) and install rival-pkg (claims shared-cmd) together.
		if _, err := mgr.Add(context.Background(), []string{"owner-pkg@2.0.0", "rival-pkg@1.0.0"}); err != nil {
			t.Fatalf("handoff Add: %v", err)
		}
		assertGlobalBinExposed(t, cfg, "owner-pkg", "owner-new-cmd", "owner-2.0.0")
		assertGlobalBinExposed(t, cfg, "rival-pkg", "shared-cmd", "rival-1.0.0")
	})
}

func TestRemoveSingleMultipleAndReservedProtection(t *testing.T) {
	reg := newMockNPMRegistry(t, map[string]mockPkgEntry{
		"pkg-a": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {
					Version: "1.0.0",
					Bin: map[string]string{
						"a2": "bin/a2.js",
						"a1": "bin/a1.js",
					},
					Files: map[string]string{
						"bin/a1.js": "#!/usr/bin/env node\n",
						"bin/a2.js": "#!/usr/bin/env node\n",
					},
				},
			},
		},
		"pkg-b": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {
					Version: "1.0.0",
					Bin:     map[string]string{"b1": "bin/b1.js"},
					Files:   map[string]string{"bin/b1.js": "#!/usr/bin/env node\n"},
				},
			},
		},
		"@scope/pkg-c": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {
					Version: "1.0.0",
					Bin:     map[string]string{"c1": "bin/c1.js"},
					Files:   map[string]string{"bin/c1.js": "#!/usr/bin/env node\n"},
				},
			},
		},
	})

	t.Run("remove single and multiple packages updates bins, isolated dirs, and manifest", func(t *testing.T) {
		cfg := isolateConfig(t, reg.server.URL)
		mgr := globalpkg.NewManager(cfg)

		if _, err := mgr.Add(context.Background(), []string{"pkg-a", "pkg-b", "@scope/pkg-c"}); err != nil {
			t.Fatalf("Add all: %v", err)
		}

		// Remove single package (with duplicate name in slice to test deduplication).
		rem1, err := mgr.Remove(context.Background(), []string{"pkg-b", "pkg-b"})
		if err != nil {
			t.Fatalf("Remove(pkg-b): %v", err)
		}
		if !slices.Equal(rem1.Removed, []string{"pkg-b"}) {
			t.Errorf("Removed = %v, want [pkg-b]", rem1.Removed)
		}
		if !slices.Equal(rem1.RemovedBins, []string{"b1"}) {
			t.Errorf("RemovedBins = %v, want [b1]", rem1.RemovedBins)
		}
		assertPathMissing(t, exposedBinPath(cfg, "b1"))
		assertPathMissing(t, isolatedPkgDir(cfg, "pkg-b"))

		// Other packages remain untouched.
		assertGlobalBinExposed(t, cfg, "pkg-a", "a1", "")
		assertGlobalBinExposed(t, cfg, "pkg-a", "a2", "")
		assertGlobalBinExposed(t, cfg, "@scope/pkg-c", "c1", "")

		// Remove multiple packages at once.
		rem2, err := mgr.Remove(context.Background(), []string{"@scope/pkg-c", "pkg-a"})
		if err != nil {
			t.Fatalf("Remove(@scope/pkg-c, pkg-a): %v", err)
		}
		if !slices.Equal(rem2.Removed, []string{"@scope/pkg-c", "pkg-a"}) {
			t.Errorf("Removed = %v, want [@scope/pkg-c pkg-a]", rem2.Removed)
		}
		if !slices.Equal(rem2.RemovedBins, []string{"a1", "a2", "c1"}) {
			t.Errorf("RemovedBins = %v, want sorted [a1 a2 c1]", rem2.RemovedBins)
		}
		assertPathMissing(t, exposedBinPath(cfg, "a1"))
		assertPathMissing(t, exposedBinPath(cfg, "a2"))
		assertPathMissing(t, exposedBinPath(cfg, "c1"))
		assertPathMissing(t, isolatedPkgDir(cfg, "pkg-a"))
		assertPathMissing(t, isolatedPkgDir(cfg, "@scope/pkg-c"))

		listed, err := mgr.List()
		if err != nil {
			t.Fatalf("List after removing all: %v", err)
		}
		if len(listed) != 0 {
			t.Errorf("expected empty List() after removing all, got %+v", listed)
		}
	})

	t.Run("reserved bins in ~/.n1/bin are never deleted even if tampered in packages.toml", func(t *testing.T) {
		cfg := isolateConfig(t, reg.server.URL)
		mgr := globalpkg.NewManager(cfg)

		if _, err := mgr.Add(context.Background(), []string{"pkg-b"}); err != nil {
			t.Fatalf("Add(pkg-b): %v", err)
		}

		// Place reserved shim files in ~/.n1/bin/.
		reservedFiles := map[string]string{
			"n1":       "n1-core",
			"n1x":      "n1x-shim",
			"node":     "node-shim",
			"n1.exe":   "n1-exe",
			"node.cmd": "node-cmd",
		}
		for name, content := range reservedFiles {
			if err := os.WriteFile(filepath.Join(cfg.BinDir(), name), []byte(content), 0o755); err != nil {
				t.Fatalf("write reserved shim %s: %v", name, err)
			}
		}

		// Tamper packages.toml so pkg-b claims reserved bin names alongside b1.
		tampered := globalpkg.Manifest{
			ManifestVersion: globalpkg.CurrentManifestVersion,
			Packages: []globalpkg.InstalledEntry{
				{
					Name:    "pkg-b",
					Spec:    "^1.0.0",
					Version: "1.0.0",
					Bins:    []string{"b1", "n1", "n1x", "node", "n1.exe", "node.cmd"},
				},
			},
		}
		data, err := toml.Marshal(tampered)
		if err != nil {
			t.Fatalf("marshal tampered manifest: %v", err)
		}
		if err := os.WriteFile(cfg.GlobalManifestFile(), data, 0o644); err != nil {
			t.Fatalf("write tampered manifest: %v", err)
		}

		rem, err := mgr.Remove(context.Background(), []string{"pkg-b"})
		if err != nil {
			t.Fatalf("Remove(pkg-b): %v", err)
		}
		if !slices.Equal(rem.RemovedBins, []string{"b1"}) {
			t.Errorf("RemovedBins = %v, want only [b1]", rem.RemovedBins)
		}
		assertPathMissing(t, exposedBinPath(cfg, "b1"))
		assertPathMissing(t, isolatedPkgDir(cfg, "pkg-b"))

		// Every reserved file must still exist untouched.
		for name, want := range reservedFiles {
			got, err := os.ReadFile(filepath.Join(cfg.BinDir(), name))
			if err != nil {
				t.Fatalf("reserved file %s was deleted or unreadable: %v", name, err)
			}
			if string(got) != want {
				t.Errorf("reserved file %s content = %q, want %q", name, string(got), want)
			}
		}
	})
}

func TestRemovePreValidationAtomicity(t *testing.T) {
	reg := newMockNPMRegistry(t, map[string]mockPkgEntry{
		"keep-me": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {
					Version: "1.0.0",
					Bin:     map[string]string{"keep-bin": "bin/keep.js"},
					Files:   map[string]string{"bin/keep.js": "#!/usr/bin/env node\nconsole.log('keep-1.0.0');\n"},
				},
			},
		},
	})

	cfg := isolateConfig(t, reg.server.URL)
	mgr := globalpkg.NewManager(cfg)

	if _, err := mgr.Add(context.Background(), []string{"keep-me"}); err != nil {
		t.Fatalf("Add(keep-me): %v", err)
	}
	manifestBefore, err := os.ReadFile(cfg.GlobalManifestFile())
	if err != nil {
		t.Fatalf("read manifest before: %v", err)
	}

	cases := [][]string{
		{"keep-me", "does-not-exist"},
		{"does-not-exist", "keep-me"},
	}
	for _, names := range cases {
		_, err := mgr.Remove(context.Background(), names)
		if err == nil {
			t.Fatalf("expected Remove(%v) to fail, got nil", names)
		}
		if !errors.Is(err, globalpkg.ErrPackageNotInstalled) {
			t.Errorf("Remove(%v) error = %v, want ErrPackageNotInstalled", names, err)
		}

		// Installed package, its bin, its isolated dir, and packages.toml must remain intact.
		assertGlobalBinExposed(t, cfg, "keep-me", "keep-bin", "keep-1.0.0")
		if _, err := os.Stat(isolatedPkgDir(cfg, "keep-me")); err != nil {
			t.Errorf("isolated dir for keep-me missing after failed Remove(%v): %v", names, err)
		}
		manifestAfter, err := os.ReadFile(cfg.GlobalManifestFile())
		if err != nil {
			t.Fatalf("read manifest after: %v", err)
		}
		if !bytes.Equal(manifestBefore, manifestAfter) {
			t.Errorf("packages.toml modified after failed Remove(%v)", names)
		}
	}
}

func TestWorksOutsideAnyProjectDirectory(t *testing.T) {
	reg := newMockNPMRegistry(t, map[string]mockPkgEntry{
		"standalone-cli": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {
					Version: "1.0.0",
					Bin:     map[string]string{"standalone": "bin/cli.js"},
					Files:   map[string]string{"bin/cli.js": "#!/usr/bin/env node\nconsole.log('standalone');\n"},
				},
			},
		},
	})

	cfg := isolateConfig(t, reg.server.URL)
	mgr := globalpkg.NewManager(cfg)

	// Switch working directory to an empty directory containing no package.json.
	origWD, err := os.Getwd()
	if err != nil {
		t.Fatalf("Getwd: %v", err)
	}
	emptyDir := t.TempDir()
	if err := os.Chdir(emptyDir); err != nil {
		t.Fatalf("Chdir(%s): %v", emptyDir, err)
	}
	t.Cleanup(func() {
		_ = os.Chdir(origWD)
	})

	entries, err := mgr.List()
	if err != nil || len(entries) != 0 {
		t.Fatalf("initial List() outside project = (%v, %v), want empty nil", entries, err)
	}

	if _, err := mgr.Add(context.Background(), []string{"standalone-cli"}); err != nil {
		t.Fatalf("Add() outside project failed: %v", err)
	}
	assertGlobalBinExposed(t, cfg, "standalone-cli", "standalone", "standalone")

	entries, err = mgr.List()
	if err != nil || len(entries) != 1 || entries[0].Name != "standalone-cli" {
		t.Fatalf("List() after Add outside project = (%+v, %v)", entries, err)
	}

	if _, err := mgr.Remove(context.Background(), []string{"standalone-cli"}); err != nil {
		t.Fatalf("Remove() outside project failed: %v", err)
	}
	assertPathMissing(t, exposedBinPath(cfg, "standalone"))

	// Ensure no project files (package.json, n1.lock, node_modules) were created in emptyDir.
	wdEntries, err := os.ReadDir(emptyDir)
	if err != nil {
		t.Fatalf("ReadDir(emptyDir): %v", err)
	}
	if len(wdEntries) != 0 {
		t.Errorf("expected empty working directory to remain untouched, found %d entries", len(wdEntries))
	}
}

func TestAddAndRemoveErrorCases(t *testing.T) {
	reg := newMockNPMRegistry(t, map[string]mockPkgEntry{
		"tampered-pkg": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {
					Version:       "1.0.0",
					Bin:           map[string]string{"tampered": "bin/cli.js"},
					Files:         map[string]string{"bin/cli.js": "#!/usr/bin/env node\n"},
					TamperTarball: true,
				},
			},
		},
		"valid-pkg": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {
					Version: "1.0.0",
					Bin:     map[string]string{"valid-cli": "bin/cli.js"},
					Files:   map[string]string{"bin/cli.js": "#!/usr/bin/env node\n"},
				},
			},
		},
		"traversal-bin-pkg": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {
					Version: "1.0.0",
					Bin:     map[string]string{"../escape": "bin/cli.js"},
					Files:   map[string]string{"bin/cli.js": "#!/usr/bin/env node\n"},
				},
			},
		},
		"missing-bin-target-pkg": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {
					Version: "1.0.0",
					Bin:     map[string]string{"broken-cli": "bin/does-not-exist.js"},
				},
			},
		},
	})

	t.Run("empty specs and empty remove names fail", func(t *testing.T) {
		cfg := isolateConfig(t, reg.server.URL)
		mgr := globalpkg.NewManager(cfg)

		if _, err := mgr.Add(context.Background(), nil); err == nil {
			t.Error("expected Add(nil) error")
		}
		if _, err := mgr.Add(context.Background(), []string{}); err == nil {
			t.Error("expected Add([]) error")
		}
		if _, err := mgr.Remove(context.Background(), nil); err == nil {
			t.Error("expected Remove(nil) error")
		}
		if _, err := mgr.Remove(context.Background(), []string{}); err == nil {
			t.Error("expected Remove([]) error")
		}
		if _, err := mgr.Remove(context.Background(), []string{"   "}); err == nil {
			t.Error("expected Remove([whitespace]) error")
		}
	})

	t.Run("404 package fails with ErrPackageNotFound without mutating state", func(t *testing.T) {
		cfg := isolateConfig(t, reg.server.URL)
		mgr := globalpkg.NewManager(cfg)

		_, err := mgr.Add(context.Background(), []string{"nonexistent-pkg"})
		if !errors.Is(err, registry.ErrPackageNotFound) {
			t.Fatalf("expected registry.ErrPackageNotFound, got: %v", err)
		}
		assertPathMissing(t, cfg.GlobalManifestFile())
	})

	t.Run("tampered tarball fails with ErrIntegrityMismatch without mutating state", func(t *testing.T) {
		cfg := isolateConfig(t, reg.server.URL)
		mgr := globalpkg.NewManager(cfg)

		_, err := mgr.Add(context.Background(), []string{"tampered-pkg"})
		if !errors.Is(err, store.ErrIntegrityMismatch) {
			t.Fatalf("expected store.ErrIntegrityMismatch, got: %v", err)
		}
		assertPathMissing(t, isolatedPkgDir(cfg, "tampered-pkg"))
		assertPathMissing(t, exposedBinPath(cfg, "tampered"))
		assertPathMissing(t, cfg.GlobalManifestFile())
	})

	t.Run("canceled context aborts Add and Remove", func(t *testing.T) {
		cfg := isolateConfig(t, reg.server.URL)
		mgr := globalpkg.NewManager(cfg)

		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		if _, err := mgr.Add(ctx, []string{"valid-pkg"}); !errors.Is(err, context.Canceled) {
			t.Errorf("Add with canceled ctx = %v, want context.Canceled", err)
		}
		if _, err := mgr.Remove(ctx, []string{"valid-pkg"}); !errors.Is(err, context.Canceled) {
			t.Errorf("Remove with canceled ctx = %v, want context.Canceled", err)
		}
		assertPathMissing(t, cfg.GlobalManifestFile())
	})

	t.Run("path traversal bin name is rejected without mutating state", func(t *testing.T) {
		cfg := isolateConfig(t, reg.server.URL)
		mgr := globalpkg.NewManager(cfg)

		if _, err := mgr.Add(context.Background(), []string{"traversal-bin-pkg"}); err == nil {
			t.Fatal("expected Add(traversal-bin-pkg) to fail, got nil")
		}
		assertPathMissing(t, isolatedPkgDir(cfg, "traversal-bin-pkg"))
		assertPathMissing(t, cfg.GlobalManifestFile())
	})

	t.Run("missing bin target inside tarball fails without leaving dangling bin or manifest entry", func(t *testing.T) {
		cfg := isolateConfig(t, reg.server.URL)
		mgr := globalpkg.NewManager(cfg)

		if _, err := mgr.Add(context.Background(), []string{"missing-bin-target-pkg"}); err == nil {
			t.Fatal("expected Add(missing-bin-target-pkg) to fail, got nil")
		}
		assertPathMissing(t, isolatedPkgDir(cfg, "missing-bin-target-pkg"))
		assertPathMissing(t, exposedBinPath(cfg, "broken-cli"))
		assertPathMissing(t, cfg.GlobalManifestFile())
	})

	t.Run("remove succeeds when bin was already deleted and zero-value Manager initializes defaults", func(t *testing.T) {
		cfg := isolateConfig(t, reg.server.URL)
		mgr := &globalpkg.Manager{Config: cfg}

		if _, err := mgr.Add(context.Background(), []string{"valid-pkg"}); err != nil {
			t.Fatalf("Add via zero-value Manager: %v", err)
		}
		if err := os.Remove(exposedBinPath(cfg, "valid-cli")); err != nil {
			t.Fatalf("manually remove exposed bin: %v", err)
		}

		rem, err := mgr.Remove(context.Background(), []string{"valid-pkg"})
		if err != nil {
			t.Fatalf("Remove after manual bin deletion: %v", err)
		}
		if !slices.Equal(rem.Removed, []string{"valid-pkg"}) {
			t.Errorf("Removed = %v, want [valid-pkg]", rem.Removed)
		}
		if len(rem.RemovedBins) != 0 {
			t.Errorf("RemovedBins = %v, want empty since bin was already absent", rem.RemovedBins)
		}
		assertPathMissing(t, isolatedPkgDir(cfg, "valid-pkg"))
	})
}

func TestManagerAddOptionalDependenciesPlatformFiltering(t *testing.T) {
	const tsxVer = "4.19.2"
	const esbuildVer = "0.28.2"

	allPlatformPkgs := []string{
		"@esbuild/linux-x64",
		"@esbuild/linux-x64-musl",
		"@esbuild/darwin-arm64",
		"@esbuild/win32-x64",
	}

	reg := newMockNPMRegistry(t, map[string]mockPkgEntry{
		"tsx": {
			DistTags: map[string]string{"latest": tsxVer},
			Versions: map[string]mockVersionSpec{
				tsxVer: {
					Version: tsxVer,
					Dependencies: map[string]string{
						"esbuild": "^0.28.0",
					},
					Bin: map[string]string{"tsx": "bin/tsx.js"},
					Files: map[string]string{
						"bin/tsx.js": "#!/usr/bin/env node\nconsole.log('tsx 4.19.2');\n",
					},
				},
			},
		},
		"esbuild": {
			DistTags: map[string]string{"latest": esbuildVer},
			Versions: map[string]mockVersionSpec{
				esbuildVer: {
					Version: esbuildVer,
					OptionalDependencies: map[string]string{
						"@esbuild/linux-x64":      esbuildVer,
						"@esbuild/linux-x64-musl": esbuildVer,
						"@esbuild/darwin-arm64":   esbuildVer,
						"@esbuild/win32-x64":      esbuildVer,
					},
					Bin: map[string]string{"esbuild": "bin/esbuild.js"},
					Files: map[string]string{
						"bin/esbuild.js": "#!/usr/bin/env node\nconsole.log('esbuild');\n",
					},
				},
			},
		},
		"@esbuild/linux-x64": {
			DistTags: map[string]string{"latest": esbuildVer},
			Versions: map[string]mockVersionSpec{
				esbuildVer: {
					Version:             esbuildVer,
					OS:                  []string{"linux"},
					CPU:                 []string{"x64"},
					Libc:                []string{"glibc"},
					OmitLibcInPackument: true,
					Files:               map[string]string{"platform.txt": "linux-x64-glibc\n"},
				},
			},
		},
		"@esbuild/linux-x64-musl": {
			DistTags: map[string]string{"latest": esbuildVer},
			Versions: map[string]mockVersionSpec{
				esbuildVer: {
					Version:             esbuildVer,
					OS:                  []string{"linux"},
					CPU:                 []string{"x64"},
					Libc:                []string{"musl"},
					OmitLibcInPackument: true,
					Files:               map[string]string{"platform.txt": "linux-x64-musl\n"},
				},
			},
		},
		"@esbuild/darwin-arm64": {
			DistTags: map[string]string{"latest": esbuildVer},
			Versions: map[string]mockVersionSpec{
				esbuildVer: {
					Version: esbuildVer,
					OS:      []string{"darwin"},
					CPU:     []string{"arm64"},
					Files:   map[string]string{"platform.txt": "darwin-arm64\n"},
				},
			},
		},
		"@esbuild/win32-x64": {
			DistTags: map[string]string{"latest": esbuildVer},
			Versions: map[string]mockVersionSpec{
				esbuildVer: {
					Version: esbuildVer,
					OS:      []string{"win32"},
					CPU:     []string{"x64"},
					Files:   map[string]string{"platform.txt": "win32-x64\n"},
				},
			},
		},
		"darwin-only-tool": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {
					Version: "1.0.0",
					OS:      []string{"darwin"},
					CPU:     []string{"arm64"},
					Bin:     map[string]string{"darwin-tool": "bin/cli.js"},
					Files:   map[string]string{"bin/cli.js": "#!/usr/bin/env node\n"},
				},
			},
		},
	})

	t.Run("tsx -> esbuild -> @esbuild/* downloads and links only host-matching native binary across 4 platforms", func(t *testing.T) {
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

		var lockBaseline []byte
		for _, tc := range hosts {
			cfg := isolateConfig(t, reg.server.URL)
			var progress bytes.Buffer
			mgr := globalpkg.NewManager(cfg)
			mgr.Platform = tc.host
			mgr.ProgressWriter = &progress

			reg.resetCounts()
			res, err := mgr.Add(context.Background(), []string{"tsx"})
			if err != nil {
				t.Fatalf("host %s: Add(tsx): %v", tc.name, err)
			}
			if res.Downloaded != 3 {
				t.Errorf("host %s: Downloaded = %d, want 3 (tsx + esbuild + %s)", tc.name, res.Downloaded, tc.wantPkg)
			}
			if got := reg.tarballHits.Load(); got != 3 {
				t.Errorf("host %s: tarballHits = %d, want 3", tc.name, got)
			}
			if got := reg.versionMetaHits.Load(); got == 0 {
				t.Errorf("host %s: expected FetchVersionMeta hits via globalpkg prefetchedMetaFetcher", tc.name)
			}
			for _, wantKey := range []string{"tsx@" + tsxVer, "esbuild@" + esbuildVer, tc.wantPkg + "@" + esbuildVer} {
				if got := reg.tarballDownloadCount(wantKey); got != 1 {
					t.Errorf("host %s: %s download count = %d, want 1", tc.name, wantKey, got)
				}
			}
			for _, other := range allPlatformPkgs {
				if other == tc.wantPkg {
					continue
				}
				if got := reg.tarballDownloadCount(other + "@" + esbuildVer); got != 0 {
					t.Errorf("host %s: unexpected download of non-matching platform package %s (%d times)", tc.name, other, got)
				}
			}

			// Only tsx bin is exposed globally (not transitive esbuild).
			assertGlobalBinExposed(t, cfg, "tsx", "tsx", "tsx 4.19.2")
			assertPathMissing(t, exposedBinPath(cfg, "esbuild"))

			// Isolated node_modules contains tsx, esbuild, and ONLY the host-matching @esbuild/* package.
			pkgRoot := isolatedPkgDir(cfg, "tsx")
			nm := filepath.Join(pkgRoot, "node_modules")
			for _, installed := range []struct {
				pkg string
				ver string
			}{
				{"tsx", tsxVer},
				{"esbuild", esbuildVer},
				{tc.wantPkg, esbuildVer},
			} {
				pkgMeta, err := project.ReadPackageJSON(filepath.Join(nm, filepath.FromSlash(installed.pkg)))
				if err != nil {
					t.Fatalf("host %s: ReadPackageJSON(%s): %v", tc.name, installed.pkg, err)
				}
				if pkgMeta.Version != installed.ver {
					t.Errorf("host %s: installed %s version = %q, want %q", tc.name, installed.pkg, pkgMeta.Version, installed.ver)
				}
			}
			for _, other := range allPlatformPkgs {
				if other == tc.wantPkg {
					continue
				}
				assertPathMissing(t, filepath.Join(nm, filepath.FromSlash(other)))
			}

			// Isolated n1.lock is v2, records all 6 packages, and is byte-for-byte identical across all 4 hosts.
			lf, err := lockfile.Read(pkgRoot)
			if err != nil {
				t.Fatalf("host %s: lockfile.Read(%s): %v", tc.name, pkgRoot, err)
			}
			if lf.LockfileVersion != lockfile.CurrentVersion {
				t.Errorf("host %s: lockfile_version = %d, want %d", tc.name, lf.LockfileVersion, lockfile.CurrentVersion)
			}
			if len(lf.Packages) != 6 {
				t.Errorf("host %s: lockfile package count = %d, want 6 (tsx + esbuild + 4 @esbuild/*)", tc.name, len(lf.Packages))
			}
			rawLock, err := os.ReadFile(filepath.Join(pkgRoot, lockfile.LockfileName))
			if err != nil {
				t.Fatalf("host %s: read isolated n1.lock: %v", tc.name, err)
			}
			if lockBaseline == nil {
				lockBaseline = rawLock
			} else if !bytes.Equal(lockBaseline, rawLock) {
				t.Errorf("host %s: isolated n1.lock differs from linux-x64-glibc baseline", tc.name)
			}

			wantProgress := fmt.Sprintf("3 platform-specific optional package(s) skipped for %s", tc.host.String())
			if !strings.Contains(progress.String(), wantProgress) {
				t.Errorf("host %s: progress output missing %q\ngot:\n%s", tc.name, wantProgress, progress.String())
			}
		}
	})

	t.Run("incompatible required global package fails with ErrUnsupportedPlatform without mutating state", func(t *testing.T) {
		cfg := isolateConfig(t, reg.server.URL)
		mgr := globalpkg.NewManager(cfg)
		mgr.Platform = platform.Platform{OS: "linux", CPU: "x64", Libc: "glibc"}

		reg.resetCounts()
		_, err := mgr.Add(context.Background(), []string{"darwin-only-tool"})
		if err == nil {
			t.Fatal("expected Add(darwin-only-tool) to fail on linux/x64/glibc, got nil")
		}
		if !errors.Is(err, pkgmgr.ErrUnsupportedPlatform) {
			t.Fatalf("expected errors.Is(err, pkgmgr.ErrUnsupportedPlatform), got: %v", err)
		}
		if got := reg.tarballHits.Load(); got != 0 {
			t.Errorf("expected 0 tarball downloads on required platform mismatch, got %d", got)
		}
		assertPathMissing(t, isolatedPkgDir(cfg, "darwin-only-tool"))
		assertPathMissing(t, exposedBinPath(cfg, "darwin-tool"))
		assertPathMissing(t, cfg.GlobalManifestFile())
	})
}
