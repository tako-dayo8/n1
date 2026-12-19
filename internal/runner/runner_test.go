package runner_test

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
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

	"github.com/tako-dayo8/n1/internal/config"
	"github.com/tako-dayo8/n1/internal/platform"
	"github.com/tako-dayo8/n1/internal/project"
	"github.com/tako-dayo8/n1/internal/registry"
	"github.com/tako-dayo8/n1/internal/runner"
	"github.com/tako-dayo8/n1/internal/toolchain"
)

type mockNodeRelease struct {
	Version string `json:"version"`
	Date    string `json:"date"`
	LTS     any    `json:"lts"`
}

type mockNodeMirror struct {
	t        *testing.T
	server   *httptest.Server
	platform toolchain.Platform

	mu       sync.RWMutex
	releases []mockNodeRelease
	archives map[string][]byte
	shasums  map[string]string

	indexHits   atomic.Int64
	archiveHits atomic.Int64
}

func newMockNodeMirror(t *testing.T, releases []mockNodeRelease, extraBins map[string]string) *mockNodeMirror {
	t.Helper()

	m := &mockNodeMirror{
		t:        t,
		platform: toolchain.CurrentPlatform(),
		archives: make(map[string][]byte),
		shasums:  make(map[string]string),
	}

	for _, rel := range releases {
		clean := strings.TrimPrefix(strings.TrimSpace(rel.Version), "v")
		if !strings.HasPrefix(rel.Version, "v") {
			rel.Version = "v" + clean
		}
		m.releases = append(m.releases, rel)

		archiveBytes := buildFakeNodeArchive(t, m.platform, clean, extraBins)
		archiveName, err := m.platform.ArchiveFilename(clean)
		if err != nil {
			t.Fatalf("ArchiveFilename(%q): %v", clean, err)
		}
		sum := sha256.Sum256(archiveBytes)
		m.archives[clean] = archiveBytes
		m.shasums[clean] = fmt.Sprintf("%s  %s\n", hex.EncodeToString(sum[:]), archiveName)
	}

	m.server = httptest.NewUnstartedServer(http.HandlerFunc(m.handleHTTP))
	m.server.Start()
	t.Cleanup(m.server.Close)
	return m
}

func (m *mockNodeMirror) URL() string {
	return m.server.URL
}

func (m *mockNodeMirror) handleHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/index.json" {
		m.indexHits.Add(1)
		m.mu.RLock()
		releases := make([]mockNodeRelease, len(m.releases))
		copy(releases, m.releases)
		m.mu.RUnlock()

		body, err := json.Marshal(releases)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
		return
	}

	trimmed := strings.TrimPrefix(r.URL.Path, "/")
	parts := strings.SplitN(trimmed, "/", 2)
	if len(parts) != 2 || !strings.HasPrefix(parts[0], "v") {
		http.NotFound(w, r)
		return
	}
	ver := strings.TrimPrefix(parts[0], "v")
	file := parts[1]

	m.mu.RLock()
	defer m.mu.RUnlock()

	if file == "SHASUMS256.txt" {
		shasumText, ok := m.shasums[ver]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write([]byte(shasumText))
		return
	}

	archiveName, err := m.platform.ArchiveFilename(ver)
	if err != nil || file != archiveName {
		http.NotFound(w, r)
		return
	}
	archiveBytes, ok := m.archives[ver]
	if !ok {
		http.NotFound(w, r)
		return
	}
	m.archiveHits.Add(1)
	w.Header().Set("Content-Type", "application/octet-stream")
	_, _ = w.Write(archiveBytes)
}

func buildFakeNodeArchive(t *testing.T, platform toolchain.Platform, version string, extraBins map[string]string) []byte {
	t.Helper()

	distDir, err := platform.DistDirName(version)
	if err != nil {
		t.Fatalf("DistDirName(%q): %v", version, err)
	}
	ext, err := platform.ArchiveExt()
	if err != nil {
		t.Fatalf("ArchiveExt(): %v", err)
	}

	nodeEntry := filepath.ToSlash(filepath.Join(distDir, platform.NodeBinaryRelPath()))
	fakeNodeBody := []byte(fmt.Sprintf("#!/bin/sh\necho v%s\n", version))
	if platform.GOOS == "windows" {
		fakeNodeBody = []byte(fmt.Sprintf("@echo v%s\r\n", version))
	}

	var buf bytes.Buffer
	switch ext {
	case ".tar.gz":
		gzw := gzip.NewWriter(&buf)
		tw := tar.NewWriter(gzw)

		if err := tw.WriteHeader(&tar.Header{
			Name:     distDir + "/",
			Mode:     0o755,
			Typeflag: tar.TypeDir,
		}); err != nil {
			t.Fatalf("write tar root dir: %v", err)
		}

		binRel := platform.BinDirRelPath()
		if binRel != "" {
			if err := tw.WriteHeader(&tar.Header{
				Name:     distDir + "/" + filepath.ToSlash(binRel) + "/",
				Mode:     0o755,
				Typeflag: tar.TypeDir,
			}); err != nil {
				t.Fatalf("write tar bin dir: %v", err)
			}
		}

		writeTarExec := func(entryName string, body []byte) {
			if err := tw.WriteHeader(&tar.Header{
				Name:     entryName,
				Mode:     0o755,
				Size:     int64(len(body)),
				Typeflag: tar.TypeReg,
			}); err != nil {
				t.Fatalf("write tar header %q: %v", entryName, err)
			}
			if _, err := tw.Write(body); err != nil {
				t.Fatalf("write tar body %q: %v", entryName, err)
			}
		}

		writeTarExec(nodeEntry, fakeNodeBody)
		for binName, content := range extraBins {
			rel := binName
			if binRel != "" {
				rel = filepath.ToSlash(filepath.Join(binRel, binName))
			}
			writeTarExec(distDir+"/"+rel, []byte(content))
		}

		if err := tw.Close(); err != nil {
			t.Fatalf("close tar writer: %v", err)
		}
		if err := gzw.Close(); err != nil {
			t.Fatalf("close gzip writer: %v", err)
		}

	case ".zip":
		zw := zip.NewWriter(&buf)
		fw, err := zw.Create(nodeEntry)
		if err != nil {
			t.Fatalf("create zip entry %q: %v", nodeEntry, err)
		}
		if _, err := fw.Write(fakeNodeBody); err != nil {
			t.Fatalf("write zip entry %q: %v", nodeEntry, err)
		}
		if err := zw.Close(); err != nil {
			t.Fatalf("close zip writer: %v", err)
		}

	default:
		t.Fatalf("unsupported archive ext %q", ext)
	}

	return buf.Bytes()
}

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
}

type mockPkgEntry struct {
	DistTags map[string]string
	Versions map[string]mockVersionSpec
}

type builtTarball struct {
	bytes     []byte
	integrity string
}

type mockNPMRegistry struct {
	t        *testing.T
	server   *httptest.Server
	mu       sync.RWMutex
	packages map[string]mockPkgEntry
	tarballs map[string]builtTarball

	tarballDownloads map[string]int // "<name>@<version>" -> count (guarded by mu)
	metaHits         atomic.Int64
	versionMetaHits  atomic.Int64
	meta304Hits      atomic.Int64
	tarballHits      atomic.Int64
}

func newMockNPMRegistry(t *testing.T, pkgs map[string]mockPkgEntry) *mockNPMRegistry {
	t.Helper()

	r := &mockNPMRegistry{
		t:                t,
		packages:         make(map[string]mockPkgEntry, len(pkgs)),
		tarballs:         make(map[string]builtTarball),
		tarballDownloads: make(map[string]int),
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
			r.tarballs[name+"@"+v] = builtTarball{
				bytes:     tgz,
				integrity: integrity,
			}
		}
	}

	r.server = httptest.NewUnstartedServer(http.HandlerFunc(r.handleHTTP))
	r.server.Start()
	t.Cleanup(r.server.Close)
	return r
}

func (r *mockNPMRegistry) URL() string {
	return r.server.URL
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

	etag := fmt.Sprintf(`"mock-%s"`, config.EncodePackageName(pkgName))
	if req.Header.Get("If-None-Match") == etag {
		r.meta304Hits.Add(1)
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

type runnerTestEnv struct {
	cfg    *config.Config
	r      *runner.Runner
	mirror *mockNodeMirror
	reg    *mockNPMRegistry
	stdout *bytes.Buffer
	stderr *bytes.Buffer
	n1Home string
}

var defaultNodeReleases = []mockNodeRelease{
	{Version: "v22.12.0", Date: "2024-12-01", LTS: "Jod"},
	{Version: "v20.18.0", Date: "2024-10-01", LTS: "Iron"},
}

func setupRunnerEnv(t *testing.T, releases []mockNodeRelease, extraNodeBins map[string]string, pkgs map[string]mockPkgEntry) *runnerTestEnv {
	t.Helper()

	if len(releases) == 0 {
		releases = defaultNodeReleases
	}
	mirror := newMockNodeMirror(t, releases, extraNodeBins)
	reg := newMockNPMRegistry(t, pkgs)

	root := t.TempDir()
	n1Home := filepath.Join(root, "n1home")
	fakeHome := filepath.Join(root, "home")
	if err := os.MkdirAll(fakeHome, 0o755); err != nil {
		t.Fatalf("mkdir fakeHome: %v", err)
	}

	t.Setenv("N1_HOME", n1Home)
	t.Setenv("N1_NODE_MIRROR", mirror.URL())
	t.Setenv("N1_REGISTRY", reg.URL())
	t.Setenv("HOME", fakeHome)
	t.Setenv("USERPROFILE", fakeHome)
	t.Setenv("SHELL", "/bin/sh")

	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("config.Load(): %v", err)
	}

	var stdout, stderr bytes.Buffer
	r := runner.New(cfg)
	r.Stdout = &stdout
	r.Stderr = &stderr
	r.Stdin = strings.NewReader("")

	return &runnerTestEnv{
		cfg:    cfg,
		r:      r,
		mirror: mirror,
		reg:    reg,
		stdout: &stdout,
		stderr: &stderr,
		n1Home: n1Home,
	}
}

func expectedNodeBinDir(t *testing.T, n1Home, version string) string {
	t.Helper()
	p := toolchain.CurrentPlatform()
	distName, err := p.DistDirName(version)
	if err != nil {
		t.Fatalf("DistDirName(%q): %v", version, err)
	}
	dir := filepath.Join(n1Home, "toolchains", distName)
	if rel := p.BinDirRelPath(); rel != "" {
		dir = filepath.Join(dir, rel)
	}
	return dir
}

func writePackageJSON(t *testing.T, dir string, data map[string]any) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", dir, err)
	}
	raw, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		t.Fatalf("marshal package.json: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "package.json"), append(raw, '\n'), 0o644); err != nil {
		t.Fatalf("write package.json: %v", err)
	}
}

func writeExecutable(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir parent for %s: %v", path, err)
	}
	if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
		t.Fatalf("write executable %s: %v", path, err)
	}
}

func evalPath(t *testing.T, p string) string {
	t.Helper()
	resolved, err := filepath.EvalSymlinks(p)
	if err != nil {
		return filepath.Clean(p)
	}
	return filepath.Clean(resolved)
}

func TestExitCodeError(t *testing.T) {
	var nilErr *runner.ExitCodeError
	if got := nilErr.Error(); got != "exit status 0" {
		t.Fatalf("nil ExitCodeError.Error() = %q, want %q", got, "exit status 0")
	}
	err7 := &runner.ExitCodeError{Code: 7}
	if got := err7.Error(); got != "exit status 7" {
		t.Fatalf("ExitCodeError{7}.Error() = %q, want %q", got, "exit status 7")
	}
}

func TestListScripts(t *testing.T) {
	env := setupRunnerEnv(t, nil, nil, nil)

	t.Run("returns scripts map from project root and nested subdirectory", func(t *testing.T) {
		projDir := t.TempDir()
		writePackageJSON(t, projDir, map[string]any{
			"name":    "demo",
			"version": "1.0.0",
			"scripts": map[string]string{
				"build": "echo building",
				"test":  "echo testing",
			},
		})
		nested := filepath.Join(projDir, "src", "components", "deep")
		if err := os.MkdirAll(nested, 0o755); err != nil {
			t.Fatalf("mkdir nested: %v", err)
		}

		for _, start := range []string{projDir, nested} {
			gotDir, scripts, err := env.r.ListScripts(start)
			if err != nil {
				t.Fatalf("ListScripts(%q): %v", start, err)
			}
			if evalPath(t, gotDir) != evalPath(t, projDir) {
				t.Errorf("ListScripts(%q) projectDir = %q, want %q", start, gotDir, projDir)
			}
			if len(scripts) != 2 || scripts["build"] != "echo building" || scripts["test"] != "echo testing" {
				t.Errorf("ListScripts(%q) scripts = %#v, want build & test", start, scripts)
			}
		}
	})

	t.Run("returns nearest ancestor package.json when nested", func(t *testing.T) {
		outerDir := t.TempDir()
		writePackageJSON(t, outerDir, map[string]any{
			"name": "outer",
			"scripts": map[string]string{
				"outer-only": "echo outer",
			},
		})
		innerDir := filepath.Join(outerDir, "packages", "inner")
		writePackageJSON(t, innerDir, map[string]any{
			"name": "inner",
			"scripts": map[string]string{
				"inner-only": "echo inner",
			},
		})
		leafDir := filepath.Join(innerDir, "lib")
		if err := os.MkdirAll(leafDir, 0o755); err != nil {
			t.Fatalf("mkdir leaf: %v", err)
		}

		gotDir, scripts, err := env.r.ListScripts(leafDir)
		if err != nil {
			t.Fatalf("ListScripts(leafDir): %v", err)
		}
		if evalPath(t, gotDir) != evalPath(t, innerDir) {
			t.Errorf("projectDir = %q, want %q", gotDir, innerDir)
		}
		if scripts["inner-only"] != "echo inner" || scripts["outer-only"] != "" {
			t.Errorf("scripts = %#v, want only inner-only", scripts)
		}
	})

	t.Run("returns empty scripts when package.json omits scripts", func(t *testing.T) {
		projDir := t.TempDir()
		writePackageJSON(t, projDir, map[string]any{
			"name":    "no-scripts",
			"version": "1.0.0",
		})
		gotDir, scripts, err := env.r.ListScripts(projDir)
		if err != nil {
			t.Fatalf("ListScripts(): %v", err)
		}
		if evalPath(t, gotDir) != evalPath(t, projDir) {
			t.Errorf("projectDir = %q, want %q", gotDir, projDir)
		}
		if len(scripts) != 0 {
			t.Errorf("expected empty scripts, got %#v", scripts)
		}
	})

	t.Run("returns project.ErrNotFound when no package.json exists", func(t *testing.T) {
		emptyDir := filepath.Join(t.TempDir(), "isolated", "sub")
		if err := os.MkdirAll(emptyDir, 0o755); err != nil {
			t.Fatalf("mkdir emptyDir: %v", err)
		}
		_, _, err := env.r.ListScripts(emptyDir)
		if !errors.Is(err, project.ErrNotFound) {
			t.Fatalf("ListScripts(emptyDir) err = %v, want errors.Is(_, project.ErrNotFound)", err)
		}
	})
}

func TestRunScript(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell script assertions run on Unix")
	}

	t.Run("runs from project root even when startDir is nested subdirectory", func(t *testing.T) {
		env := setupRunnerEnv(t, nil, nil, nil)
		projDir := t.TempDir()
		writePackageJSON(t, projDir, map[string]any{
			"name":    "cwd-test",
			"version": "1.0.0",
			"scripts": map[string]string{
				"where": "pwd",
			},
		})
		if err := os.WriteFile(filepath.Join(projDir, ".node-version"), []byte("20.18.0\n"), 0o644); err != nil {
			t.Fatalf("write .node-version: %v", err)
		}
		nestedDir := filepath.Join(projDir, "a", "b", "c")
		if err := os.MkdirAll(nestedDir, 0o755); err != nil {
			t.Fatalf("mkdir nested: %v", err)
		}

		if err := env.r.RunScript(context.Background(), nestedDir, "where", nil); err != nil {
			t.Fatalf("RunScript(where): %v (stderr=%q)", err, env.stderr.String())
		}
		gotCwd := strings.TrimSpace(env.stdout.String())
		if evalPath(t, gotCwd) != evalPath(t, projDir) {
			t.Fatalf("script cwd = %q, want project root %q", gotCwd, projDir)
		}
	})

	t.Run("PATH has project node_modules/.bin before active Node BinDir", func(t *testing.T) {
		extraNodeBins := map[string]string{
			"overlap-tool": "#!/bin/sh\necho from-node-bin\n",
		}
		env := setupRunnerEnv(t, defaultNodeReleases, extraNodeBins, nil)

		projDir := t.TempDir()
		writePackageJSON(t, projDir, map[string]any{
			"name":    "path-order-test",
			"version": "1.0.0",
			"scripts": map[string]string{
				"check": "printf 'PATH=%s\\nLOCAL=%s\\nOVERLAP=%s\\nNODE=%s\\n' \"$PATH\" \"$(local-tool)\" \"$(overlap-tool)\" \"$(node -v)\"",
			},
		})
		if err := os.WriteFile(filepath.Join(projDir, ".node-version"), []byte("20.18.0\n"), 0o644); err != nil {
			t.Fatalf("write .node-version: %v", err)
		}

		localBinDir := filepath.Join(projDir, "node_modules", ".bin")
		writeExecutable(t, filepath.Join(localBinDir, "local-tool"), "#!/bin/sh\necho local-tool-ok\n")
		writeExecutable(t, filepath.Join(localBinDir, "overlap-tool"), "#!/bin/sh\necho from-local-bin\n")

		if err := env.r.RunScript(context.Background(), projDir, "check", nil); err != nil {
			t.Fatalf("RunScript(check): %v (stderr=%q)", err, env.stderr.String())
		}

		lines := strings.Split(strings.TrimSpace(env.stdout.String()), "\n")
		kv := make(map[string]string, len(lines))
		for _, line := range lines {
			k, v, ok := strings.Cut(line, "=")
			if ok {
				kv[k] = v
			}
		}

		pathEntries := strings.Split(kv["PATH"], string(os.PathListSeparator))
		wantNodeBinDir := expectedNodeBinDir(t, env.n1Home, "20.18.0")
		if len(pathEntries) < 2 {
			t.Fatalf("expected at least 2 PATH entries, got %q", kv["PATH"])
		}
		if filepath.Clean(pathEntries[0]) != filepath.Clean(localBinDir) {
			t.Errorf("PATH[0] = %q, want local node_modules/.bin %q", pathEntries[0], localBinDir)
		}
		if filepath.Clean(pathEntries[1]) != filepath.Clean(wantNodeBinDir) {
			t.Errorf("PATH[1] = %q, want active Node BinDir %q", pathEntries[1], wantNodeBinDir)
		}
		if kv["LOCAL"] != "local-tool-ok" {
			t.Errorf("LOCAL = %q, want %q", kv["LOCAL"], "local-tool-ok")
		}
		if kv["OVERLAP"] != "from-local-bin" {
			t.Errorf("OVERLAP = %q, want %q (node_modules/.bin must precede Node BinDir)", kv["OVERLAP"], "from-local-bin")
		}
		if kv["NODE"] != "v20.18.0" {
			t.Errorf("NODE = %q, want %q", kv["NODE"], "v20.18.0")
		}

		// Switch .node-version to 22.12.0 and verify active node updates.
		if err := os.WriteFile(filepath.Join(projDir, ".node-version"), []byte("22.12.0\n"), 0o644); err != nil {
			t.Fatalf("update .node-version: %v", err)
		}
		env.stdout.Reset()
		env.stderr.Reset()
		if err := env.r.RunScript(context.Background(), projDir, "check", nil); err != nil {
			t.Fatalf("RunScript(check) after node switch: %v (stderr=%q)", err, env.stderr.String())
		}
		if !strings.Contains(env.stdout.String(), "NODE=v22.12.0") {
			t.Fatalf("expected NODE=v22.12.0 after switching .node-version, got:\n%s", env.stdout.String())
		}
	})

	t.Run("passes extra args including spaces, single quotes, and flags intact", func(t *testing.T) {
		env := setupRunnerEnv(t, nil, nil, nil)
		projDir := t.TempDir()
		writePackageJSON(t, projDir, map[string]any{
			"name":    "args-test",
			"version": "1.0.0",
			"scripts": map[string]string{
				"echo-args": "dump-args",
			},
		})
		if err := os.WriteFile(filepath.Join(projDir, ".node-version"), []byte("20.18.0\n"), 0o644); err != nil {
			t.Fatalf("write .node-version: %v", err)
		}
		writeExecutable(t, filepath.Join(projDir, "node_modules", ".bin", "dump-args"),
			"#!/bin/sh\nfor a in \"$@\"; do printf '[%s]\\n' \"$a\"; done\n")

		extra := []string{"hello world", "it's", "--watch", "--foo=bar", "two 'single' quotes"}
		if err := env.r.RunScript(context.Background(), projDir, "echo-args", extra); err != nil {
			t.Fatalf("RunScript(echo-args): %v (stderr=%q)", err, env.stderr.String())
		}

		want := "[hello world]\n[it's]\n[--watch]\n[--foo=bar]\n[two 'single' quotes]\n"
		if got := env.stdout.String(); got != want {
			t.Fatalf("stdout =\n%q\nwant:\n%q", got, want)
		}
	})

	t.Run("does not automatically execute pre<script> or post<script> hooks", func(t *testing.T) {
		env := setupRunnerEnv(t, nil, nil, nil)
		projDir := t.TempDir()
		writePackageJSON(t, projDir, map[string]any{
			"name":    "no-hooks-test",
			"version": "1.0.0",
			"scripts": map[string]string{
				"prebuild":  "echo PRE_RAN && touch pre.ran",
				"build":     "echo MAIN_BUILD_OK",
				"postbuild": "echo POST_RAN && touch post.ran",
			},
		})
		if err := os.WriteFile(filepath.Join(projDir, ".node-version"), []byte("20.18.0\n"), 0o644); err != nil {
			t.Fatalf("write .node-version: %v", err)
		}

		if err := env.r.RunScript(context.Background(), projDir, "build", nil); err != nil {
			t.Fatalf("RunScript(build): %v (stderr=%q)", err, env.stderr.String())
		}
		if got := env.stdout.String(); got != "MAIN_BUILD_OK\n" {
			t.Fatalf("stdout = %q, want %q (prebuild/postbuild must not run)", got, "MAIN_BUILD_OK\n")
		}
		for _, marker := range []string{"pre.ran", "post.ran"} {
			if _, err := os.Stat(filepath.Join(projDir, marker)); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("hook marker %s should not exist (err=%v)", marker, err)
			}
		}
	})

	t.Run("propagates exact non-zero exit code via ExitCodeError", func(t *testing.T) {
		env := setupRunnerEnv(t, nil, nil, nil)
		projDir := t.TempDir()
		writePackageJSON(t, projDir, map[string]any{
			"name":    "exit-code-test",
			"version": "1.0.0",
			"scripts": map[string]string{
				"fail7": "echo failing >&2; exit 7",
			},
		})
		if err := os.WriteFile(filepath.Join(projDir, ".node-version"), []byte("20.18.0\n"), 0o644); err != nil {
			t.Fatalf("write .node-version: %v", err)
		}

		err := env.r.RunScript(context.Background(), projDir, "fail7", nil)
		if err == nil {
			t.Fatalf("expected non-zero exit error, got nil")
		}
		var exitErr *runner.ExitCodeError
		if !errors.As(err, &exitErr) {
			t.Fatalf("err = %T (%v), want *runner.ExitCodeError", err, err)
		}
		if exitErr.Code != 7 {
			t.Fatalf("ExitCodeError.Code = %d, want 7", exitErr.Code)
		}
		if !strings.Contains(env.stderr.String(), "failing") {
			t.Errorf("expected script stderr to contain 'failing', got %q", env.stderr.String())
		}
	})

	t.Run("missing script returns ErrScriptNotFound and blank script returns error", func(t *testing.T) {
		env := setupRunnerEnv(t, nil, nil, nil)
		projDir := t.TempDir()
		writePackageJSON(t, projDir, map[string]any{
			"name":    "missing-script-test",
			"version": "1.0.0",
			"scripts": map[string]string{
				"build": "echo ok",
			},
		})

		err := env.r.RunScript(context.Background(), projDir, "does-not-exist", nil)
		if !errors.Is(err, runner.ErrScriptNotFound) {
			t.Fatalf("RunScript(missing) err = %v, want errors.Is(_, runner.ErrScriptNotFound)", err)
		}

		for _, blank := range []string{"", "   ", "\t\n"} {
			if err := env.r.RunScript(context.Background(), projDir, blank, nil); err == nil {
				t.Errorf("RunScript(%q) = nil, want error", blank)
			}
		}
	})

	t.Run("no package.json returns project.ErrNotFound", func(t *testing.T) {
		env := setupRunnerEnv(t, nil, nil, nil)
		emptyDir := t.TempDir()
		err := env.r.RunScript(context.Background(), emptyDir, "build", nil)
		if !errors.Is(err, project.ErrNotFound) {
			t.Fatalf("RunScript(no package.json) err = %v, want project.ErrNotFound", err)
		}
	})

	t.Run("wires stdin and rejects nil runner or nil config", func(t *testing.T) {
		env := setupRunnerEnv(t, nil, nil, nil)
		projDir := t.TempDir()
		writePackageJSON(t, projDir, map[string]any{
			"name": "stdin-test",
			"scripts": map[string]string{
				"cat": "cat",
			},
		})
		if err := os.WriteFile(filepath.Join(projDir, ".node-version"), []byte("20.18.0\n"), 0o644); err != nil {
			t.Fatalf("write .node-version: %v", err)
		}
		env.r.Stdin = strings.NewReader("from-stdin-42\n")
		if err := env.r.RunScript(context.Background(), projDir, "cat", nil); err != nil {
			t.Fatalf("RunScript(cat): %v", err)
		}
		if got := env.stdout.String(); got != "from-stdin-42\n" {
			t.Fatalf("stdout = %q, want %q", got, "from-stdin-42\n")
		}

		var nilRunner *runner.Runner
		if err := nilRunner.RunScript(context.Background(), projDir, "cat", nil); err == nil {
			t.Errorf("nil Runner.RunScript expected error, got nil")
		}
		if err := (&runner.Runner{}).RunScript(context.Background(), projDir, "cat", nil); err == nil {
			t.Errorf("Runner with nil Config expected error, got nil")
		}
	})
}

func TestRunX(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell script assertions run on Unix")
	}

	t.Run("prefers local node_modules/.bin when no version specified with 0 registry requests", func(t *testing.T) {
		pkgs := map[string]mockPkgEntry{
			"my-tool": {
				DistTags: map[string]string{"latest": "2.0.0"},
				Versions: map[string]mockVersionSpec{
					"2.0.0": {
						Version: "2.0.0",
						Bin:     map[string]string{"my-tool": "bin/cli.sh"},
						Files: map[string]string{
							"bin/cli.sh": "#!/bin/sh\necho REMOTE-2.0.0\n",
						},
					},
				},
			},
		}
		env := setupRunnerEnv(t, nil, nil, pkgs)

		projDir := t.TempDir()
		writePackageJSON(t, projDir, map[string]any{
			"name":    "local-priority",
			"version": "1.0.0",
		})
		if err := os.WriteFile(filepath.Join(projDir, ".node-version"), []byte("20.18.0\n"), 0o644); err != nil {
			t.Fatalf("write .node-version: %v", err)
		}
		writeExecutable(t, filepath.Join(projDir, "node_modules", ".bin", "my-tool"),
			"#!/bin/sh\nprintf 'SRC=LOCAL\\nPWD=%s\\nNODE=%s\\nARGS=%s\\n' \"$(pwd)\" \"$(node -v)\" \"$*\"\n")

		nestedDir := filepath.Join(projDir, "sub", "dir")
		if err := os.MkdirAll(nestedDir, 0o755); err != nil {
			t.Fatalf("mkdir nestedDir: %v", err)
		}

		if err := env.r.RunX(context.Background(), nestedDir, "my-tool", []string{"arg1", "arg2"}); err != nil {
			t.Fatalf("RunX(my-tool): %v (stderr=%q)", err, env.stderr.String())
		}

		if env.reg.metaHits.Load() != 0 {
			t.Errorf("registry metaHits = %d, want 0 (local bin must not hit registry)", env.reg.metaHits.Load())
		}
		if env.reg.tarballHits.Load() != 0 {
			t.Errorf("registry tarballHits = %d, want 0 (local bin must not hit registry)", env.reg.tarballHits.Load())
		}

		out := env.stdout.String()
		if !strings.Contains(out, "SRC=LOCAL") {
			t.Errorf("expected SRC=LOCAL, got:\n%s", out)
		}
		if !strings.Contains(out, "NODE=v20.18.0") {
			t.Errorf("expected NODE=v20.18.0, got:\n%s", out)
		}
		if !strings.Contains(out, "ARGS=arg1 arg2") {
			t.Errorf("expected ARGS=arg1 arg2, got:\n%s", out)
		}
		for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
			if pwd, ok := strings.CutPrefix(line, "PWD="); ok {
				if evalPath(t, pwd) != evalPath(t, nestedDir) {
					t.Errorf("local RunX cwd = %q, want user startDir %q", pwd, nestedDir)
				}
			}
		}
	})

	t.Run("explicit version bypasses local node_modules/.bin and installs into cache/x", func(t *testing.T) {
		pkgs := map[string]mockPkgEntry{
			"my-tool": {
				DistTags: map[string]string{"latest": "2.0.0"},
				Versions: map[string]mockVersionSpec{
					"1.0.0": {
						Version: "1.0.0",
						Bin:     map[string]string{"my-tool": "bin/cli.sh"},
						Files: map[string]string{
							"bin/cli.sh": "#!/bin/sh\necho REMOTE-1.0.0\n",
						},
					},
					"2.0.0": {
						Version: "2.0.0",
						Bin:     map[string]string{"my-tool": "bin/cli.sh"},
						Files: map[string]string{
							"bin/cli.sh": "#!/bin/sh\nprintf 'SRC=REMOTE-2.0.0\\nARGS=%s\\n' \"$*\"\n",
						},
					},
				},
			},
		}
		env := setupRunnerEnv(t, nil, nil, pkgs)

		projDir := t.TempDir()
		writePackageJSON(t, projDir, map[string]any{
			"name":    "bypass-local",
			"version": "1.0.0",
		})
		if err := os.WriteFile(filepath.Join(projDir, ".node-version"), []byte("20.18.0\n"), 0o644); err != nil {
			t.Fatalf("write .node-version: %v", err)
		}
		writeExecutable(t, filepath.Join(projDir, "node_modules", ".bin", "my-tool"),
			"#!/bin/sh\necho SRC=LOCAL\n")

		if err := env.r.RunX(context.Background(), projDir, "my-tool@2.0.0", []string{"arg1"}); err != nil {
			t.Fatalf("RunX(my-tool@2.0.0): %v (stderr=%q)", err, env.stderr.String())
		}

		out := env.stdout.String()
		if !strings.Contains(out, "SRC=REMOTE-2.0.0") {
			t.Fatalf("expected SRC=REMOTE-2.0.0 (bypassing local bin), got:\n%s", out)
		}
		if !strings.Contains(out, "ARGS=arg1") {
			t.Errorf("expected ARGS=arg1, got:\n%s", out)
		}
		if env.reg.tarballHits.Load() != 1 {
			t.Errorf("tarballHits = %d, want 1", env.reg.tarballHits.Load())
		}

		wantCacheDir := filepath.Join(env.cfg.XCacheDir(), "my-tool@2.0.0")
		if _, err := os.Stat(filepath.Join(wantCacheDir, "node_modules", ".bin", "my-tool")); err != nil {
			t.Errorf("expected cached binary at %s: %v", wantCacheDir, err)
		}
	})

	t.Run("ephemeral cache reuse downloads zero tarballs on second run", func(t *testing.T) {
		pkgs := map[string]mockPkgEntry{
			"remote-cli": {
				DistTags: map[string]string{"latest": "1.0.0"},
				Versions: map[string]mockVersionSpec{
					"1.0.0": {
						Version: "1.0.0",
						Bin:     map[string]string{"remote-cli": "bin/remote.sh"},
						Files: map[string]string{
							"bin/remote.sh": "#!/bin/sh\nprintf 'REMOTE-CLI:%s\\n' \"$*\"\n",
						},
					},
				},
			},
		}
		env := setupRunnerEnv(t, nil, nil, pkgs)

		workDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(workDir, ".node-version"), []byte("20.18.0\n"), 0o644); err != nil {
			t.Fatalf("write .node-version: %v", err)
		}

		if err := env.r.RunX(context.Background(), workDir, "remote-cli@1.0.0", []string{"first"}); err != nil {
			t.Fatalf("first RunX: %v (stderr=%q)", err, env.stderr.String())
		}
		if got := env.stdout.String(); got != "REMOTE-CLI:first\n" {
			t.Fatalf("first stdout = %q, want %q", got, "REMOTE-CLI:first\n")
		}
		if env.reg.tarballHits.Load() != 1 {
			t.Fatalf("tarballHits after first run = %d, want 1", env.reg.tarballHits.Load())
		}

		// Plant a sentinel inside the cached env to prove the exact directory is reused.
		cacheDir := filepath.Join(env.cfg.XCacheDir(), "remote-cli@1.0.0")
		sentinel := filepath.Join(cacheDir, ".reuse-sentinel")
		if err := os.WriteFile(sentinel, []byte("keep"), 0o644); err != nil {
			t.Fatalf("write sentinel: %v", err)
		}

		env.stdout.Reset()
		env.stderr.Reset()

		if err := env.r.RunX(context.Background(), workDir, "remote-cli@1.0.0", []string{"second"}); err != nil {
			t.Fatalf("second RunX: %v (stderr=%q)", err, env.stderr.String())
		}
		if got := env.stdout.String(); got != "REMOTE-CLI:second\n" {
			t.Fatalf("second stdout = %q, want %q", got, "REMOTE-CLI:second\n")
		}
		if env.reg.tarballHits.Load() != 1 {
			t.Fatalf("tarballHits after second run = %d, want 1 (zero new tarball downloads)", env.reg.tarballHits.Load())
		}
		if _, err := os.Stat(sentinel); err != nil {
			t.Errorf("expected cached env sentinel %s to remain intact on reuse: %v", sentinel, err)
		}
	})

	t.Run("scoped package (@scope/tool) uses encoded cache dir and default bin name", func(t *testing.T) {
		pkgs := map[string]mockPkgEntry{
			"@scope/tool": {
				DistTags: map[string]string{"latest": "1.2.3"},
				Versions: map[string]mockVersionSpec{
					"1.2.3": {
						Version: "1.2.3",
						Bin:     "bin/tool.sh",
						Files: map[string]string{
							"bin/tool.sh": "#!/bin/sh\nprintf 'SCOPED:%s\\n' \"$*\"\n",
						},
					},
				},
			},
		}
		env := setupRunnerEnv(t, nil, nil, pkgs)

		workDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(workDir, ".node-version"), []byte("20.18.0\n"), 0o644); err != nil {
			t.Fatalf("write .node-version: %v", err)
		}

		if err := env.r.RunX(context.Background(), workDir, "@scope/tool", []string{"check", "--fix"}); err != nil {
			t.Fatalf("RunX(@scope/tool): %v (stderr=%q)", err, env.stderr.String())
		}
		if got := env.stdout.String(); got != "SCOPED:check --fix\n" {
			t.Fatalf("stdout = %q, want %q", got, "SCOPED:check --fix\n")
		}

		wantCacheDir := filepath.Join(env.cfg.XCacheDir(), "@scope+tool@1.2.3")
		if _, err := os.Stat(filepath.Join(wantCacheDir, "node_modules", ".bin", "tool")); err != nil {
			t.Errorf("expected scoped cache binary under %s: %v", wantCacheDir, err)
		}
	})

	t.Run("single-bin fallback executes sole bin when name differs from package name", func(t *testing.T) {
		pkgs := map[string]mockPkgEntry{
			"my-pkg": {
				DistTags: map[string]string{"latest": "1.0.0"},
				Versions: map[string]mockVersionSpec{
					"1.0.0": {
						Version: "1.0.0",
						Bin:     map[string]string{"custom-cmd": "bin/custom.sh"},
						Files: map[string]string{
							"bin/custom.sh": "#!/bin/sh\nprintf 'CUSTOM-CMD:%s\\n' \"$*\"\n",
						},
					},
				},
			},
		}
		env := setupRunnerEnv(t, nil, nil, pkgs)

		workDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(workDir, ".node-version"), []byte("20.18.0\n"), 0o644); err != nil {
			t.Fatalf("write .node-version: %v", err)
		}

		if err := env.r.RunX(context.Background(), workDir, "my-pkg", []string{"hello"}); err != nil {
			t.Fatalf("RunX(my-pkg single-bin): %v (stderr=%q)", err, env.stderr.String())
		}
		if got := env.stdout.String(); got != "CUSTOM-CMD:hello\n" {
			t.Fatalf("stdout = %q, want %q", got, "CUSTOM-CMD:hello\n")
		}
	})

	t.Run("runs in user startDir (not cache/x) with active Node on PATH", func(t *testing.T) {
		pkgs := map[string]mockPkgEntry{
			"env-probe": {
				DistTags: map[string]string{"latest": "1.0.0"},
				Versions: map[string]mockVersionSpec{
					"1.0.0": {
						Version: "1.0.0",
						Bin:     map[string]string{"env-probe": "bin/probe.sh"},
						Files: map[string]string{
							"bin/probe.sh": "#!/bin/sh\nprintf 'PWD=%s\\nNODE=%s\\nPATH=%s\\n' \"$(pwd)\" \"$(node -v)\" \"$PATH\"\n",
						},
					},
				},
			},
		}
		env := setupRunnerEnv(t, nil, nil, pkgs)

		// Standalone startDir with NO package.json, pinned to Node 22.12.0 via .node-version.
		startDir := filepath.Join(t.TempDir(), "user-workspace")
		if err := os.MkdirAll(startDir, 0o755); err != nil {
			t.Fatalf("mkdir startDir: %v", err)
		}
		if err := os.WriteFile(filepath.Join(startDir, ".node-version"), []byte("22.12.0\n"), 0o644); err != nil {
			t.Fatalf("write .node-version: %v", err)
		}

		if err := env.r.RunX(context.Background(), startDir, "env-probe", nil); err != nil {
			t.Fatalf("RunX(env-probe): %v (stderr=%q)", err, env.stderr.String())
		}

		kv := make(map[string]string)
		for _, line := range strings.Split(strings.TrimSpace(env.stdout.String()), "\n") {
			if k, v, ok := strings.Cut(line, "="); ok {
				kv[k] = v
			}
		}

		if evalPath(t, kv["PWD"]) != evalPath(t, startDir) {
			t.Errorf("PWD = %q, want user startDir %q", kv["PWD"], startDir)
		}
		if strings.HasPrefix(evalPath(t, kv["PWD"]), evalPath(t, env.cfg.XCacheDir())) {
			t.Errorf("PWD %q must NOT be inside XCacheDir %q", kv["PWD"], env.cfg.XCacheDir())
		}
		if kv["NODE"] != "v22.12.0" {
			t.Errorf("NODE = %q, want %q", kv["NODE"], "v22.12.0")
		}

		wantEnvBinDir := filepath.Join(env.cfg.XCacheDir(), "env-probe@1.0.0", "node_modules", ".bin")
		wantNodeBinDir := expectedNodeBinDir(t, env.n1Home, "22.12.0")
		pathEntries := strings.Split(kv["PATH"], string(os.PathListSeparator))
		if len(pathEntries) < 2 {
			t.Fatalf("expected at least 2 PATH entries, got %q", kv["PATH"])
		}
		if filepath.Clean(pathEntries[0]) != filepath.Clean(wantEnvBinDir) {
			t.Errorf("PATH[0] = %q, want %q", pathEntries[0], wantEnvBinDir)
		}
		if filepath.Clean(pathEntries[1]) != filepath.Clean(wantNodeBinDir) {
			t.Errorf("PATH[1] = %q, want %q", pathEntries[1], wantNodeBinDir)
		}
	})

	t.Run("propagates exact non-zero ExitCodeError for both local and remote binaries", func(t *testing.T) {
		pkgs := map[string]mockPkgEntry{
			"remote-fail": {
				DistTags: map[string]string{"latest": "1.0.0"},
				Versions: map[string]mockVersionSpec{
					"1.0.0": {
						Version: "1.0.0",
						Bin:     map[string]string{"remote-fail": "bin/fail.sh"},
						Files: map[string]string{
							"bin/fail.sh": "#!/bin/sh\necho remote-boom >&2\nexit 13\n",
						},
					},
				},
			},
		}
		env := setupRunnerEnv(t, nil, nil, pkgs)

		projDir := t.TempDir()
		writePackageJSON(t, projDir, map[string]any{"name": "exit-proj"})
		if err := os.WriteFile(filepath.Join(projDir, ".node-version"), []byte("20.18.0\n"), 0o644); err != nil {
			t.Fatalf("write .node-version: %v", err)
		}
		writeExecutable(t, filepath.Join(projDir, "node_modules", ".bin", "local-fail"),
			"#!/bin/sh\nexit 9\n")

		// Local binary non-zero exit code.
		err := env.r.RunX(context.Background(), projDir, "local-fail", nil)
		var localExit *runner.ExitCodeError
		if !errors.As(err, &localExit) || localExit.Code != 9 {
			t.Fatalf("local RunX err = %v, want *runner.ExitCodeError{Code: 9}", err)
		}

		// Remote binary non-zero exit code.
		err = env.r.RunX(context.Background(), projDir, "remote-fail@1.0.0", nil)
		var remoteExit *runner.ExitCodeError
		if !errors.As(err, &remoteExit) || remoteExit.Code != 13 {
			t.Fatalf("remote RunX err = %v, want *runner.ExitCodeError{Code: 13}", err)
		}
		if !strings.Contains(env.stderr.String(), "remote-boom") {
			t.Errorf("expected stderr to contain 'remote-boom', got %q", env.stderr.String())
		}
	})

	t.Run("package with no bins or ambiguous multiple bins returns ErrBinNotFound", func(t *testing.T) {
		pkgs := map[string]mockPkgEntry{
			"no-bin-pkg": {
				DistTags: map[string]string{"latest": "1.0.0"},
				Versions: map[string]mockVersionSpec{
					"1.0.0": {
						Version: "1.0.0",
						Files: map[string]string{
							"index.js": "module.exports = 1;\n",
						},
					},
				},
			},
			"multi-bin-pkg": {
				DistTags: map[string]string{"latest": "1.0.0"},
				Versions: map[string]mockVersionSpec{
					"1.0.0": {
						Version: "1.0.0",
						Bin: map[string]string{
							"alpha": "bin/alpha.sh",
							"beta":  "bin/beta.sh",
						},
						Files: map[string]string{
							"bin/alpha.sh": "#!/bin/sh\necho alpha\n",
							"bin/beta.sh":  "#!/bin/sh\necho beta\n",
						},
					},
				},
			},
		}
		env := setupRunnerEnv(t, nil, nil, pkgs)
		workDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(workDir, ".node-version"), []byte("20.18.0\n"), 0o644); err != nil {
			t.Fatalf("write .node-version: %v", err)
		}

		err := env.r.RunX(context.Background(), workDir, "no-bin-pkg", nil)
		if !errors.Is(err, runner.ErrBinNotFound) {
			t.Fatalf("RunX(no-bin-pkg) err = %v, want errors.Is(_, runner.ErrBinNotFound)", err)
		}

		err = env.r.RunX(context.Background(), workDir, "multi-bin-pkg", nil)
		if !errors.Is(err, runner.ErrBinNotFound) {
			t.Fatalf("RunX(multi-bin-pkg) err = %v, want errors.Is(_, runner.ErrBinNotFound)", err)
		}
		if !strings.Contains(err.Error(), "alpha") || !strings.Contains(err.Error(), "beta") {
			t.Errorf("expected ErrBinNotFound message to list available bins (alpha, beta), got %q", err.Error())
		}
	})

	t.Run("links transitive dependencies and recovers from incomplete cache dir", func(t *testing.T) {
		pkgs := map[string]mockPkgEntry{
			"dep-lib": {
				DistTags: map[string]string{"latest": "1.0.0"},
				Versions: map[string]mockVersionSpec{
					"1.0.0": {
						Version: "1.0.0",
						Files: map[string]string{
							"data.txt": "DEP-OK\n",
						},
					},
				},
			},
			"app-cli": {
				DistTags: map[string]string{"latest": "1.0.0"},
				Versions: map[string]mockVersionSpec{
					"1.0.0": {
						Version:      "1.0.0",
						Dependencies: map[string]string{"dep-lib": "^1.0.0"},
						Bin:          map[string]string{"app-cli": "bin/app.sh"},
						Files: map[string]string{
							"bin/app.sh": "#!/bin/sh\nBIN_DIR=$(dirname \"$0\")\ncat \"$BIN_DIR/../dep-lib/data.txt\"\n",
						},
					},
				},
			},
		}
		env := setupRunnerEnv(t, nil, nil, pkgs)
		workDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(workDir, ".node-version"), []byte("20.18.0\n"), 0o644); err != nil {
			t.Fatalf("write .node-version: %v", err)
		}

		// Simulate an interrupted/incomplete cache directory without ready marker.
		incompleteDir := filepath.Join(env.cfg.XCacheDir(), "app-cli@1.0.0")
		if err := os.MkdirAll(incompleteDir, 0o755); err != nil {
			t.Fatalf("mkdir incompleteDir: %v", err)
		}
		staleFile := filepath.Join(incompleteDir, "stale.tmp")
		if err := os.WriteFile(staleFile, []byte("corrupt"), 0o644); err != nil {
			t.Fatalf("write stale.tmp: %v", err)
		}

		if err := env.r.RunX(context.Background(), workDir, "app-cli@1.0.0", nil); err != nil {
			t.Fatalf("RunX(app-cli@1.0.0): %v (stderr=%q)", err, env.stderr.String())
		}
		if got := env.stdout.String(); got != "DEP-OK\n" {
			t.Fatalf("stdout = %q, want %q", got, "DEP-OK\n")
		}
		if _, err := os.Stat(staleFile); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("expected stale file %s to be replaced on cache recovery, err=%v", staleFile, err)
		}
	})

	t.Run("rejects invalid package specs and nil runner/config", func(t *testing.T) {
		env := setupRunnerEnv(t, nil, nil, nil)
		workDir := t.TempDir()

		for _, badSpec := range []string{"", "   ", "@scope/", "foo@"} {
			if err := env.r.RunX(context.Background(), workDir, badSpec, nil); err == nil {
				t.Errorf("RunX(%q) = nil, want error", badSpec)
			}
		}

		var nilRunner *runner.Runner
		if err := nilRunner.RunX(context.Background(), workDir, "foo", nil); err == nil {
			t.Errorf("nil Runner.RunX expected error, got nil")
		}
		if err := (&runner.Runner{}).RunX(context.Background(), workDir, "foo", nil); err == nil {
			t.Errorf("Runner with nil Config expected error, got nil")
		}
	})
}

func TestRunXOptionalDependenciesAndLegacyMarker(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell script assertions run on Unix")
	}

	t.Run("downloads and links only host-matching optional binary package via Platform injection", func(t *testing.T) {
		const ver = "0.28.2"
		allPlatformPkgs := []string{
			"@x-esbuild/linux-x64",
			"@x-esbuild/linux-x64-musl",
			"@x-esbuild/darwin-arm64",
			"@x-esbuild/win32-x64",
		}

		pkgs := map[string]mockPkgEntry{
			"x-esbuild": {
				DistTags: map[string]string{"latest": ver},
				Versions: map[string]mockVersionSpec{
					ver: {
						Version: ver,
						OptionalDependencies: map[string]string{
							"@x-esbuild/linux-x64":      ver,
							"@x-esbuild/linux-x64-musl": ver,
							"@x-esbuild/darwin-arm64":   ver,
							"@x-esbuild/win32-x64":      ver,
						},
						Bin: map[string]string{"x-esbuild": "bin/run.sh"},
						Files: map[string]string{
							"bin/run.sh": "#!/bin/sh\nBIN_DIR=$(dirname \"$0\")\nfor f in \"$BIN_DIR\"/../@x-esbuild/*/platform.txt; do cat \"$f\"; done\n",
						},
					},
				},
			},
			"@x-esbuild/linux-x64": {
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
			"@x-esbuild/linux-x64-musl": {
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
			"@x-esbuild/darwin-arm64": {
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
			"@x-esbuild/win32-x64": {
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
		}

		cases := []struct {
			name       string
			host       platform.Platform
			wantPkg    string
			wantOutput string
		}{
			{
				name:       "linux-x64-glibc",
				host:       platform.Platform{OS: "linux", CPU: "x64", Libc: "glibc"},
				wantPkg:    "@x-esbuild/linux-x64",
				wantOutput: "linux-x64-glibc\n",
			},
			{
				name:       "linux-x64-musl",
				host:       platform.Platform{OS: "linux", CPU: "x64", Libc: "musl"},
				wantPkg:    "@x-esbuild/linux-x64-musl",
				wantOutput: "linux-x64-musl\n",
			},
			{
				name:       "darwin-arm64",
				host:       platform.Platform{OS: "darwin", CPU: "arm64"},
				wantPkg:    "@x-esbuild/darwin-arm64",
				wantOutput: "darwin-arm64\n",
			},
			{
				name:       "win32-x64",
				host:       platform.Platform{OS: "win32", CPU: "x64"},
				wantPkg:    "@x-esbuild/win32-x64",
				wantOutput: "win32-x64\n",
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				env := setupRunnerEnv(t, nil, nil, pkgs)
				env.r.PkgMgr.Platform = tc.host

				workDir := t.TempDir()
				if err := os.WriteFile(filepath.Join(workDir, ".node-version"), []byte("20.18.0\n"), 0o644); err != nil {
					t.Fatalf("write .node-version: %v", err)
				}

				if err := env.r.RunX(context.Background(), workDir, "x-esbuild@"+ver, nil); err != nil {
					t.Fatalf("RunX(x-esbuild@%s) on %s: %v (stderr=%q)", ver, tc.name, err, env.stderr.String())
				}

				if got := env.stdout.String(); got != tc.wantOutput {
					t.Errorf("stdout = %q, want %q", got, tc.wantOutput)
				}
				if got := env.reg.tarballHits.Load(); got != 2 {
					t.Errorf("tarballHits = %d, want 2 (x-esbuild + %s)", got, tc.wantPkg)
				}
				if got := env.reg.versionMetaHits.Load(); got == 0 {
					t.Error("expected FetchVersionMeta hits via runner prefetchedMetaFetcher")
				}
				if got := env.reg.tarballDownloadCount("x-esbuild@" + ver); got != 1 {
					t.Errorf("x-esbuild downloads = %d, want 1", got)
				}
				if got := env.reg.tarballDownloadCount(tc.wantPkg + "@" + ver); got != 1 {
					t.Errorf("%s downloads = %d, want 1", tc.wantPkg, got)
				}
				for _, other := range allPlatformPkgs {
					if other == tc.wantPkg {
						continue
					}
					if got := env.reg.tarballDownloadCount(other + "@" + ver); got != 0 {
						t.Errorf("unexpected download of non-matching optional package %s (%d times)", other, got)
					}
				}

				cacheDir := filepath.Join(env.cfg.XCacheDir(), "x-esbuild@"+ver)
				if _, err := os.Stat(filepath.Join(cacheDir, ".n1x-ready.v3")); err != nil {
					t.Errorf("expected .n1x-ready.v3 marker in %s: %v", cacheDir, err)
				}
				nm := filepath.Join(cacheDir, "node_modules")
				if _, err := os.Stat(filepath.Join(nm, filepath.FromSlash(tc.wantPkg), "platform.txt")); err != nil {
					t.Errorf("expected %s to be linked in cache node_modules: %v", tc.wantPkg, err)
				}
				for _, other := range allPlatformPkgs {
					if other == tc.wantPkg {
						continue
					}
					otherPath := filepath.Join(nm, filepath.FromSlash(other))
					if _, err := os.Lstat(otherPath); !errors.Is(err, os.ErrNotExist) {
						t.Errorf("expected non-matching optional package %s not to exist, lstat err=%v", otherPath, err)
					}
				}
			})
		}
	})

	t.Run("legacy .n1x-ready.v2 marker without .n1x-ready.v3 discards stale env and rebuilds with .n1x-ready.v3", func(t *testing.T) {
		pkgs := map[string]mockPkgEntry{
			"legacy-tool": {
				DistTags: map[string]string{"latest": "1.0.0"},
				Versions: map[string]mockVersionSpec{
					"1.0.0": {
						Version: "1.0.0",
						OptionalDependencies: map[string]string{
							"@legacy-tool/linux-x64":    "1.0.0",
							"@legacy-tool/darwin-arm64": "1.0.0",
						},
						Bin: map[string]string{"legacy-tool": "bin/tool.sh"},
						Files: map[string]string{
							"bin/tool.sh": "#!/bin/sh\nBIN_DIR=$(dirname \"$0\")\ncat \"$BIN_DIR/../@legacy-tool/linux-x64/marker.txt\"\n",
						},
					},
				},
			},
			"@legacy-tool/linux-x64": {
				DistTags: map[string]string{"latest": "1.0.0"},
				Versions: map[string]mockVersionSpec{
					"1.0.0": {
						Version: "1.0.0",
						OS:      []string{"linux"},
						CPU:     []string{"x64"},
						Libc:    []string{"glibc"},
						Files:   map[string]string{"marker.txt": "REBUILT-V3-NATIVE\n"},
					},
				},
			},
			"@legacy-tool/darwin-arm64": {
				DistTags: map[string]string{"latest": "1.0.0"},
				Versions: map[string]mockVersionSpec{
					"1.0.0": {
						Version: "1.0.0",
						OS:      []string{"darwin"},
						CPU:     []string{"arm64"},
						Files:   map[string]string{"marker.txt": "DARWIN-NATIVE\n"},
					},
				},
			},
		}

		env := setupRunnerEnv(t, nil, nil, pkgs)
		env.r.PkgMgr.Platform = platform.Platform{OS: "linux", CPU: "x64", Libc: "glibc"}

		workDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(workDir, ".node-version"), []byte("20.18.0\n"), 0o644); err != nil {
			t.Fatalf("write .node-version: %v", err)
		}

		// Plant a legacy v2 n1x cache environment with .n1x-ready.v2 (without .n1x-ready.v3).
		cacheDir := filepath.Join(env.cfg.XCacheDir(), "legacy-tool@1.0.0")
		if err := os.MkdirAll(cacheDir, 0o755); err != nil {
			t.Fatalf("mkdir legacy cacheDir: %v", err)
		}
		legacyMarker := filepath.Join(cacheDir, ".n1x-ready.v2")
		if err := os.WriteFile(legacyMarker, []byte("1.0.0\n"), 0o644); err != nil {
			t.Fatalf("write legacy .n1x-ready.v2: %v", err)
		}
		staleFile := filepath.Join(cacheDir, "stale-v2-artifact.txt")
		if err := os.WriteFile(staleFile, []byte("stale\n"), 0o644); err != nil {
			t.Fatalf("write stale sentinel: %v", err)
		}
		writeExecutable(t, filepath.Join(cacheDir, "node_modules", ".bin", "legacy-tool"),
			"#!/bin/sh\necho STALE-V2-ENV\n")

		// RunX must discard the v2 env, rebuild with v3 resolution, and write .n1x-ready.v3.
		if err := env.r.RunX(context.Background(), workDir, "legacy-tool@1.0.0", nil); err != nil {
			t.Fatalf("RunX(legacy-tool@1.0.0): %v (stderr=%q)", err, env.stderr.String())
		}
		if got := env.stdout.String(); got != "REBUILT-V3-NATIVE\n" {
			t.Fatalf("stdout = %q, want %q", got, "REBUILT-V3-NATIVE\n")
		}
		if got := env.reg.tarballHits.Load(); got != 2 {
			t.Errorf("tarballHits = %d, want 2 (legacy-tool + @legacy-tool/linux-x64)", got)
		}
		if got := env.reg.tarballDownloadCount("@legacy-tool/darwin-arm64@1.0.0"); got != 0 {
			t.Errorf("expected 0 downloads for @legacy-tool/darwin-arm64, got %d", got)
		}
		if _, err := os.Lstat(legacyMarker); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("expected legacy .n1x-ready.v2 to be removed after rebuild, lstat err=%v", err)
		}
		if _, err := os.Lstat(staleFile); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("expected stale-v2-artifact.txt to be removed after rebuild, lstat err=%v", err)
		}
		if _, err := os.Stat(filepath.Join(cacheDir, ".n1x-ready.v3")); err != nil {
			t.Errorf("expected .n1x-ready.v3 marker to exist after rebuild: %v", err)
		}
		if _, err := os.Lstat(filepath.Join(cacheDir, "node_modules", "@legacy-tool", "darwin-arm64")); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("expected non-matching darwin-arm64 not to exist in rebuilt env, lstat err=%v", err)
		}

		// Subsequent RunX reuses the rebuilt .n1x-ready.v3 cache with zero new tarball downloads.
		env.stdout.Reset()
		env.stderr.Reset()
		if err := env.r.RunX(context.Background(), workDir, "legacy-tool@1.0.0", nil); err != nil {
			t.Fatalf("second RunX(legacy-tool@1.0.0): %v (stderr=%q)", err, env.stderr.String())
		}
		if got := env.stdout.String(); got != "REBUILT-V3-NATIVE\n" {
			t.Fatalf("second stdout = %q, want %q", got, "REBUILT-V3-NATIVE\n")
		}
		if got := env.reg.tarballHits.Load(); got != 2 {
			t.Errorf("tarballHits after second run = %d, want 2 (cache hit)", got)
		}
	})
}

func TestRunXPeerDependenciesAutoResolved(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script test relies on POSIX sh")
	}

	t.Run("auto-resolves required peerDependencies into isolated node_modules and skips optional peers", func(t *testing.T) {
		pkgs := map[string]mockPkgEntry{
			"peer-cli": {
				DistTags: map[string]string{"latest": "1.0.0"},
				Versions: map[string]mockVersionSpec{
					"1.0.0": {
						Version: "1.0.0",
						PeerDependencies: map[string]string{
							"peer-core": "^2.0.0",
							"opt-peer":  "^1.0.0",
						},
						PeerDependenciesMeta: map[string]registry.PeerDepMeta{
							"opt-peer": {Optional: true},
						},
						Bin: map[string]string{"peer-cli": "bin/peer-cli.sh"},
						Files: map[string]string{
							"bin/peer-cli.sh": "#!/bin/sh\nBIN_DIR=$(dirname \"$0\")\ncat \"$BIN_DIR/../peer-core/peer.txt\"\n",
						},
					},
				},
			},
			"peer-core": {
				DistTags: map[string]string{"latest": "2.3.1"},
				Versions: map[string]mockVersionSpec{
					"2.3.1": {
						Version: "2.3.1",
						Dependencies: map[string]string{
							"peer-sub": "^1.0.0",
						},
						Files: map[string]string{"peer.txt": "PEER-CORE-2.3.1\n"},
					},
				},
			},
			"peer-sub": {
				DistTags: map[string]string{"latest": "1.1.0"},
				Versions: map[string]mockVersionSpec{
					"1.1.0": {
						Version: "1.1.0",
						Files:   map[string]string{"sub.txt": "PEER-SUB-1.1.0\n"},
					},
				},
			},
			"opt-peer": {
				DistTags: map[string]string{"latest": "1.0.0"},
				Versions: map[string]mockVersionSpec{
					"1.0.0": {
						Version: "1.0.0",
						Files:   map[string]string{"opt.txt": "OPT-PEER\n"},
					},
				},
			},
		}

		env := setupRunnerEnv(t, nil, nil, pkgs)
		workDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(workDir, ".node-version"), []byte("20.18.0\n"), 0o644); err != nil {
			t.Fatalf("write .node-version: %v", err)
		}

		if err := env.r.RunX(context.Background(), workDir, "peer-cli@1.0.0", nil); err != nil {
			t.Fatalf("RunX(peer-cli@1.0.0): %v (stderr=%q)", err, env.stderr.String())
		}

		if got := env.stdout.String(); got != "PEER-CORE-2.3.1\n" {
			t.Errorf("stdout = %q, want %q", got, "PEER-CORE-2.3.1\n")
		}
		if got := env.reg.tarballHits.Load(); got != 3 {
			t.Errorf("tarballHits = %d, want 3 (peer-cli + peer-core + peer-sub)", got)
		}
		if got := env.reg.tarballDownloadCount("peer-core@2.3.1"); got != 1 {
			t.Errorf("peer-core@2.3.1 downloads = %d, want 1", got)
		}
		if got := env.reg.tarballDownloadCount("peer-sub@1.1.0"); got != 1 {
			t.Errorf("peer-sub@1.1.0 downloads = %d, want 1", got)
		}
		if got := env.reg.tarballDownloadCount("opt-peer@1.0.0"); got != 0 {
			t.Errorf("expected 0 downloads for optional peer opt-peer, got %d", got)
		}

		cacheDir := filepath.Join(env.cfg.XCacheDir(), "peer-cli@1.0.0")
		if _, err := os.Stat(filepath.Join(cacheDir, ".n1x-ready.v3")); err != nil {
			t.Errorf("expected .n1x-ready.v3 marker: %v", err)
		}
		nm := filepath.Join(cacheDir, "node_modules")
		if _, err := os.Stat(filepath.Join(nm, "peer-core", "peer.txt")); err != nil {
			t.Errorf("expected peer-core linked in isolated node_modules: %v", err)
		}
		if _, err := os.Stat(filepath.Join(nm, "peer-sub", "sub.txt")); err != nil {
			t.Errorf("expected transitive peer-sub linked in isolated node_modules: %v", err)
		}
		if _, err := os.Lstat(filepath.Join(nm, "opt-peer")); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("expected optional peer opt-peer NOT to be linked, lstat err=%v", err)
		}

		// Second RunX reuses cached v3 env without downloading again.
		env.stdout.Reset()
		env.stderr.Reset()
		if err := env.r.RunX(context.Background(), workDir, "peer-cli@1.0.0", nil); err != nil {
			t.Fatalf("second RunX(peer-cli@1.0.0): %v (stderr=%q)", err, env.stderr.String())
		}
		if got := env.stdout.String(); got != "PEER-CORE-2.3.1\n" {
			t.Errorf("second stdout = %q, want %q", got, "PEER-CORE-2.3.1\n")
		}
		if got := env.reg.tarballHits.Load(); got != 3 {
			t.Errorf("tarballHits after cache hit = %d, want 3", got)
		}
	})

	t.Run("incompatible peer emits warning to ProgressWriter without failing RunX", func(t *testing.T) {
		pkgs := map[string]mockPkgEntry{
			"warn-cli": {
				DistTags: map[string]string{"latest": "1.0.0"},
				Versions: map[string]mockVersionSpec{
					"1.0.0": {
						Version: "1.0.0",
						Dependencies: map[string]string{
							"shared-peer": "1.0.0",
							"plugin-a":    "1.0.0",
						},
						Bin: map[string]string{"warn-cli": "bin/warn-cli.sh"},
						Files: map[string]string{
							"bin/warn-cli.sh": "#!/bin/sh\necho WARN-CLI-OK\n",
						},
					},
				},
			},
			"plugin-a": {
				DistTags: map[string]string{"latest": "1.0.0"},
				Versions: map[string]mockVersionSpec{
					"1.0.0": {
						Version: "1.0.0",
						PeerDependencies: map[string]string{
							"shared-peer": "^2.0.0",
						},
					},
				},
			},
			"shared-peer": {
				DistTags: map[string]string{"latest": "2.0.0"},
				Versions: map[string]mockVersionSpec{
					"1.0.0": {Version: "1.0.0"},
					"2.0.0": {Version: "2.0.0"},
				},
			},
		}

		env := setupRunnerEnv(t, nil, nil, pkgs)
		var progress bytes.Buffer
		env.r.PkgMgr.ProgressWriter = &progress

		workDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(workDir, ".node-version"), []byte("20.18.0\n"), 0o644); err != nil {
			t.Fatalf("write .node-version: %v", err)
		}

		if err := env.r.RunX(context.Background(), workDir, "warn-cli@1.0.0", nil); err != nil {
			t.Fatalf("RunX(warn-cli@1.0.0) should succeed despite peer warning: %v", err)
		}
		if got := env.stdout.String(); got != "WARN-CLI-OK\n" {
			t.Errorf("stdout = %q, want %q", got, "WARN-CLI-OK\n")
		}
		if !strings.Contains(progress.String(), "unmet peer dependency") || !strings.Contains(progress.String(), "shared-peer") {
			t.Errorf("expected unmet peer dependency warning on ProgressWriter, got:\n%s", progress.String())
		}
	})
}
