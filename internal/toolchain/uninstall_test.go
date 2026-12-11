package toolchain_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tako-dayo8/n1/internal/config"
	"github.com/tako-dayo8/n1/internal/toolchain"
)

type forbidNetworkTransport struct {
	t     *testing.T
	calls atomic.Int64
}

func (f *forbidNetworkTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	f.calls.Add(1)
	if f.t != nil {
		f.t.Errorf("unexpected network request during offline Uninstall: %s %s", req.Method, req.URL.String())
	}
	return nil, fmt.Errorf("network access forbidden in uninstall tests: %s", req.URL.String())
}

type uninstallTestEnv struct {
	t         *testing.T
	cfg       *config.Config
	mgr       *toolchain.Manager
	workDir   string
	transport *forbidNetworkTransport
}

func newUninstallTestEnv(t *testing.T, platform toolchain.Platform, versions ...string) *uninstallTestEnv {
	t.Helper()

	root := t.TempDir()
	homeDir := filepath.Join(root, "n1-home")
	workDir := filepath.Join(root, "workspace")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatalf("create workDir: %v", err)
	}

	cfg := &config.Config{
		Home:           homeDir,
		NodeMirror:     "http://127.0.0.1:1",
		Registry:       "http://127.0.0.1:1",
		ReleaseBaseURL: "http://127.0.0.1:1",
	}
	if err := cfg.EnsureDirs(); err != nil {
		t.Fatalf("EnsureDirs: %v", err)
	}

	transport := &forbidNetworkTransport{t: t}
	mgr := toolchain.NewManager(cfg)
	mgr.Platform = platform
	mgr.Client = &http.Client{Transport: transport}

	env := &uninstallTestEnv{
		t:         t,
		cfg:       cfg,
		mgr:       mgr,
		workDir:   workDir,
		transport: transport,
	}

	for _, v := range versions {
		env.installFake(v)
	}

	return env
}

func (e *uninstallTestEnv) installFake(version string) string {
	e.t.Helper()

	distName, err := e.mgr.Platform.DistDirName(version)
	if err != nil {
		e.t.Fatalf("DistDirName(%q): %v", version, err)
	}

	dir := filepath.Join(e.cfg.ToolchainsDir(), distName)
	nodePath := filepath.Join(dir, e.mgr.Platform.NodeBinaryRelPath())
	if err := os.MkdirAll(filepath.Dir(nodePath), 0o755); err != nil {
		e.t.Fatalf("mkdir node bin dir for %s: %v", version, err)
	}
	if err := os.WriteFile(nodePath, []byte("#!/bin/sh\necho v"+version+"\n"), 0o755); err != nil {
		e.t.Fatalf("write fake node binary for %s: %v", version, err)
	}
	// Add a nested file so recursive directory removal is exercised.
	extraPath := filepath.Join(dir, "share", "doc", "README.txt")
	if err := os.MkdirAll(filepath.Dir(extraPath), 0o755); err != nil {
		e.t.Fatalf("mkdir extra dir for %s: %v", version, err)
	}
	if err := os.WriteFile(extraPath, []byte("node "+version), 0o644); err != nil {
		e.t.Fatalf("write extra file for %s: %v", version, err)
	}

	return dir
}

func (e *uninstallTestEnv) distDir(version string) string {
	e.t.Helper()
	distName, err := e.mgr.Platform.DistDirName(version)
	if err != nil {
		e.t.Fatalf("DistDirName(%q): %v", version, err)
	}
	return filepath.Join(e.cfg.ToolchainsDir(), distName)
}

func (e *uninstallTestEnv) assertInstalled(version string) {
	e.t.Helper()
	dir := e.distDir(version)
	if _, err := os.Stat(dir); err != nil {
		e.t.Fatalf("expected toolchain %s directory %s to exist, stat error: %v", version, dir, err)
	}
	_, ok, err := e.mgr.InstalledPath(version)
	if err != nil {
		e.t.Fatalf("InstalledPath(%q) error: %v", version, err)
	}
	if !ok {
		e.t.Fatalf("expected InstalledPath(%q) to report installed=true", version)
	}
}

func (e *uninstallTestEnv) assertRemoved(version string) {
	e.t.Helper()
	dir := e.distDir(version)
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		e.t.Fatalf("expected toolchain %s directory %s to be removed, stat err: %v", version, dir, err)
	}
	_, ok, err := e.mgr.InstalledPath(version)
	if err != nil {
		e.t.Fatalf("InstalledPath(%q) error: %v", version, err)
	}
	if ok {
		e.t.Fatalf("expected InstalledPath(%q) to report installed=false", version)
	}
}

func (e *uninstallTestEnv) writeWorkFile(relPath, content string) string {
	e.t.Helper()
	full := filepath.Join(e.workDir, relPath)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		e.t.Fatalf("mkdir for %s: %v", full, err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		e.t.Fatalf("write %s: %v", full, err)
	}
	return full
}

func (e *uninstallTestEnv) writeDefaultVersion(content string) {
	e.t.Helper()
	if err := os.WriteFile(e.cfg.DefaultVersionFile(), []byte(content), 0o644); err != nil {
		e.t.Fatalf("write default-version: %v", err)
	}
}

type cachedIndexEntry struct {
	Version string `json:"version"`
	Date    string `json:"date"`
	LTS     any    `json:"lts"`
}

func (e *uninstallTestEnv) writeCachedIndex(entries []cachedIndexEntry) {
	e.t.Helper()
	data, err := json.Marshal(entries)
	if err != nil {
		e.t.Fatalf("marshal cached index: %v", err)
	}
	cachePath := e.cfg.NodeIndexCacheFile()
	if err := os.MkdirAll(filepath.Dir(cachePath), 0o755); err != nil {
		e.t.Fatalf("mkdir cache dir: %v", err)
	}
	if err := os.WriteFile(cachePath, data, 0o644); err != nil {
		e.t.Fatalf("write node-index.json: %v", err)
	}
	meta := fmt.Sprintf(`{"etag":"\"v1\"","fetched_at":%q}`+"\n", time.Now().UTC().Format(time.RFC3339Nano))
	if err := os.WriteFile(cachePath+".meta", []byte(meta), 0o644); err != nil {
		e.t.Fatalf("write node-index.json.meta: %v", err)
	}
}

func (e *uninstallTestEnv) assertZeroNetworkCalls() {
	e.t.Helper()
	if n := e.transport.calls.Load(); n != 0 {
		e.t.Fatalf("expected 0 network calls, got %d", n)
	}
}

func removedVersions(res *toolchain.UninstallResult) []string {
	if res == nil {
		return nil
	}
	out := make([]string, len(res.Removed))
	for i, item := range res.Removed {
		out[i] = item.Version
	}
	return out
}

func TestUninstallExactVersionMatch(t *testing.T) {
	plat := toolchain.Platform{GOOS: "linux", GOARCH: "amd64"}

	tests := []struct {
		name      string
		installed []string
		spec      string
		wantVer   string
		keepVer   string
	}{
		{
			name:      "exact without v prefix",
			installed: []string{"22.11.0", "20.18.0"},
			spec:      "22.11.0",
			wantVer:   "22.11.0",
			keepVer:   "20.18.0",
		},
		{
			name:      "exact with v prefix",
			installed: []string{"22.11.0", "20.18.0"},
			spec:      "v22.11.0",
			wantVer:   "22.11.0",
			keepVer:   "20.18.0",
		},
		{
			name:      "exact with surrounding whitespace",
			installed: []string{"22.11.0", "20.18.0"},
			spec:      "  v22.11.0 \t",
			wantVer:   "22.11.0",
			keepVer:   "20.18.0",
		},
		{
			name:      "prerelease exact without v prefix",
			installed: []string{"27.0.0-alpha.1", "27.0.0-alpha.2", "22.11.0"},
			spec:      "27.0.0-alpha.1",
			wantVer:   "27.0.0-alpha.1",
			keepVer:   "27.0.0-alpha.2",
		},
		{
			name:      "prerelease exact with v prefix",
			installed: []string{"27.0.0-alpha.1", "22.11.0"},
			spec:      "v27.0.0-alpha.1",
			wantVer:   "27.0.0-alpha.1",
			keepVer:   "22.11.0",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			env := newUninstallTestEnv(t, plat, tc.installed...)
			wantDir := env.distDir(tc.wantVer)

			res, err := env.mgr.Uninstall([]string{tc.spec}, toolchain.UninstallOptions{
				WorkDir: env.workDir,
			})
			if err != nil {
				t.Fatalf("Uninstall(%q) unexpected error: %v", tc.spec, err)
			}
			if res == nil {
				t.Fatalf("Uninstall(%q) returned nil result", tc.spec)
			}
			if len(res.Removed) != 1 {
				t.Fatalf("expected 1 removed version, got %d (%v)", len(res.Removed), removedVersions(res))
			}
			if res.Removed[0].Version != tc.wantVer {
				t.Errorf("Removed[0].Version = %q, want %q", res.Removed[0].Version, tc.wantVer)
			}
			if res.Removed[0].Dir != wantDir {
				t.Errorf("Removed[0].Dir = %q, want %q", res.Removed[0].Dir, wantDir)
			}
			if res.RemovedDefault {
				t.Errorf("expected RemovedDefault=false, got true (DefaultVersion=%q)", res.DefaultVersion)
			}
			if res.DefaultVersion != "" {
				t.Errorf("expected empty DefaultVersion, got %q", res.DefaultVersion)
			}

			env.assertRemoved(tc.wantVer)
			env.assertInstalled(tc.keepVer)
			env.assertZeroNetworkCalls()
		})
	}
}

func TestUninstallWindowsLayout(t *testing.T) {
	plat := toolchain.Platform{GOOS: "windows", GOARCH: "amd64"}
	env := newUninstallTestEnv(t, plat, "22.11.0", "20.18.0")

	res, err := env.mgr.Uninstall([]string{"22"}, toolchain.UninstallOptions{
		WorkDir: env.workDir,
	})
	if err != nil {
		t.Fatalf("Uninstall on windows layout failed: %v", err)
	}
	if len(res.Removed) != 1 || res.Removed[0].Version != "22.11.0" {
		t.Fatalf("unexpected Removed: %+v", res.Removed)
	}
	env.assertRemoved("22.11.0")
	env.assertInstalled("20.18.0")
	env.assertZeroNetworkCalls()
}

func TestUninstallPartialPrefixMatch(t *testing.T) {
	plat := toolchain.Platform{GOOS: "linux", GOARCH: "amd64"}

	tests := []struct {
		name      string
		installed []string
		spec      string
		wantVer   string
		keepVers  []string
	}{
		{
			name:      "major prefix without v",
			installed: []string{"22.11.0", "20.18.0"},
			spec:      "22",
			wantVer:   "22.11.0",
			keepVers:  []string{"20.18.0"},
		},
		{
			name:      "major prefix with v",
			installed: []string{"22.11.0", "20.18.0"},
			spec:      "v22",
			wantVer:   "22.11.0",
			keepVers:  []string{"20.18.0"},
		},
		{
			name:      "major.minor prefix disambiguates multiple minors",
			installed: []string{"22.11.0", "22.10.0", "20.18.0"},
			spec:      "22.11",
			wantVer:   "22.11.0",
			keepVers:  []string{"22.10.0", "20.18.0"},
		},
		{
			name:      "major.minor prefix with v",
			installed: []string{"22.11.0", "22.10.0"},
			spec:      "v22.11",
			wantVer:   "22.11.0",
			keepVers:  []string{"22.10.0"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			env := newUninstallTestEnv(t, plat, tc.installed...)

			res, err := env.mgr.Uninstall([]string{tc.spec}, toolchain.UninstallOptions{
				WorkDir: env.workDir,
			})
			if err != nil {
				t.Fatalf("Uninstall(%q) unexpected error: %v", tc.spec, err)
			}
			if len(res.Removed) != 1 || res.Removed[0].Version != tc.wantVer {
				t.Fatalf("Removed = %v, want [%s]", removedVersions(res), tc.wantVer)
			}
			env.assertRemoved(tc.wantVer)
			for _, keep := range tc.keepVers {
				env.assertInstalled(keep)
			}
			env.assertZeroNetworkCalls()
		})
	}
}

func TestUninstallPrefixBoundaryNoFalseMatch(t *testing.T) {
	plat := toolchain.Platform{GOOS: "linux", GOARCH: "amd64"}

	tests := []struct {
		name      string
		installed []string
		spec      string
	}{
		{
			name:      "2 must not match 22.11.0",
			installed: []string{"22.11.0"},
			spec:      "2",
		},
		{
			name:      "v2 must not match 22.11.0",
			installed: []string{"22.11.0"},
			spec:      "v2",
		},
		{
			name:      "22.1 must not match 22.10.0 or 22.11.0",
			installed: []string{"22.10.0", "22.11.0"},
			spec:      "22.1",
		},
		{
			name:      "v22.1 must not match 22.10.0",
			installed: []string{"22.10.0"},
			spec:      "v22.1",
		},
		{
			name:      "exact 22.11.0 must not match prerelease 22.11.0-rc.1",
			installed: []string{"22.11.0-rc.1"},
			spec:      "22.11.0",
		},
		{
			name:      "exact 22.11.0-rc.1 must not match stable 22.11.0",
			installed: []string{"22.11.0"},
			spec:      "22.11.0-rc.1",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			env := newUninstallTestEnv(t, plat, tc.installed...)

			res, err := env.mgr.Uninstall([]string{tc.spec}, toolchain.UninstallOptions{
				WorkDir: env.workDir,
			})
			if !errors.Is(err, toolchain.ErrVersionNotInstalled) {
				t.Fatalf("Uninstall(%q) error = %v, want ErrVersionNotInstalled", tc.spec, err)
			}
			if res != nil {
				t.Errorf("expected nil result on error, got %+v", res)
			}
			for _, ver := range tc.installed {
				env.assertInstalled(ver)
			}
			env.assertZeroNetworkCalls()
		})
	}
}

func TestUninstallAmbiguousPartialMatch(t *testing.T) {
	plat := toolchain.Platform{GOOS: "linux", GOARCH: "amd64"}

	tests := []struct {
		name       string
		installed  []string
		spec       string
		candidates []string
	}{
		{
			name:       "major matches two installed versions",
			installed:  []string{"22.10.0", "22.11.0", "20.18.0"},
			spec:       "22",
			candidates: []string{"22.10.0", "22.11.0"},
		},
		{
			name:       "major with v prefix matches two installed versions",
			installed:  []string{"22.10.0", "22.11.0"},
			spec:       "v22",
			candidates: []string{"22.10.0", "22.11.0"},
		},
		{
			name:       "major.minor matches two patches",
			installed:  []string{"22.11.0", "22.11.1", "22.10.0"},
			spec:       "22.11",
			candidates: []string{"22.11.0", "22.11.1"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			env := newUninstallTestEnv(t, plat, tc.installed...)

			res, err := env.mgr.Uninstall([]string{tc.spec}, toolchain.UninstallOptions{
				WorkDir: env.workDir,
			})
			if !errors.Is(err, toolchain.ErrAmbiguousVersion) {
				t.Fatalf("Uninstall(%q) error = %v, want ErrAmbiguousVersion", tc.spec, err)
			}
			if res != nil {
				t.Errorf("expected nil result on error, got %+v", res)
			}
			msg := err.Error()
			for _, cand := range tc.candidates {
				if !strings.Contains(msg, cand) {
					t.Errorf("ambiguous error message %q missing candidate %q", msg, cand)
				}
			}
			for _, ver := range tc.installed {
				env.assertInstalled(ver)
			}
			env.assertZeroNetworkCalls()
		})
	}
}

func TestUninstallNotInstalled(t *testing.T) {
	plat := toolchain.Platform{GOOS: "linux", GOARCH: "amd64"}

	t.Run("missing exact version", func(t *testing.T) {
		env := newUninstallTestEnv(t, plat, "22.11.0")

		_, err := env.mgr.Uninstall([]string{"20.18.0"}, toolchain.UninstallOptions{WorkDir: env.workDir})
		if !errors.Is(err, toolchain.ErrVersionNotInstalled) {
			t.Fatalf("error = %v, want ErrVersionNotInstalled", err)
		}
		env.assertInstalled("22.11.0")
		env.assertZeroNetworkCalls()
	})

	t.Run("missing partial version", func(t *testing.T) {
		env := newUninstallTestEnv(t, plat, "22.11.0")

		_, err := env.mgr.Uninstall([]string{"20"}, toolchain.UninstallOptions{WorkDir: env.workDir})
		if !errors.Is(err, toolchain.ErrVersionNotInstalled) {
			t.Fatalf("error = %v, want ErrVersionNotInstalled", err)
		}
		env.assertInstalled("22.11.0")
		env.assertZeroNetworkCalls()
	})

	t.Run("no toolchains installed and toolchains dir absent", func(t *testing.T) {
		env := newUninstallTestEnv(t, plat)
		if err := os.RemoveAll(env.cfg.ToolchainsDir()); err != nil {
			t.Fatalf("remove toolchains dir: %v", err)
		}

		_, err := env.mgr.Uninstall([]string{"22.11.0"}, toolchain.UninstallOptions{WorkDir: env.workDir})
		if !errors.Is(err, toolchain.ErrVersionNotInstalled) {
			t.Fatalf("error = %v, want ErrVersionNotInstalled", err)
		}
		env.assertZeroNetworkCalls()
	})
}

func TestUninstallInvalidSpecsAndNilManager(t *testing.T) {
	plat := toolchain.Platform{GOOS: "linux", GOARCH: "amd64"}

	t.Run("nil manager and nil config", func(t *testing.T) {
		var nilMgr *toolchain.Manager
		if _, err := nilMgr.Uninstall([]string{"22.11.0"}, toolchain.UninstallOptions{}); err == nil {
			t.Fatal("expected error for nil Manager")
		}
		emptyMgr := &toolchain.Manager{}
		if _, err := emptyMgr.Uninstall([]string{"22.11.0"}, toolchain.UninstallOptions{}); err == nil {
			t.Fatal("expected error for Manager with nil Config")
		}
	})

	invalidCases := []struct {
		name  string
		specs []string
	}{
		{name: "nil specs", specs: nil},
		{name: "empty specs slice", specs: []string{}},
		{name: "empty string spec", specs: []string{""}},
		{name: "whitespace spec", specs: []string{"   \t\n "}},
		{name: "bare v", specs: []string{"v"}},
		{name: "path traversal parent", specs: []string{"../22.11.0"}},
		{name: "slash in spec", specs: []string{"22/11/0"}},
		{name: "backslash in spec", specs: []string{`22\11.0`}},
		{name: "double dot", specs: []string{".."}},
		{name: "semver caret range", specs: []string{"^22.0.0"}},
		{name: "semver comparator range", specs: []string{">=22.0.0"}},
		{name: "wildcard x", specs: []string{"22.x"}},
		{name: "alias lts", specs: []string{"lts"}},
		{name: "alias latest", specs: []string{"latest"}},
		{name: "non-numeric text", specs: []string{"iron"}},
		{name: "trailing dot", specs: []string{"22."}},
		{name: "empty minor segment", specs: []string{"22..0"}},
		{name: "four numeric parts", specs: []string{"22.11.0.1"}},
		{name: "trailing hyphen prerelease", specs: []string{"22.11.0-"}},
		{name: "empty prerelease identifier", specs: []string{"22.11.0-alpha..1"}},
		{name: "invalid char in prerelease", specs: []string{"22.11.0-alpha_1"}},
		{name: "partial with prerelease", specs: []string{"22.11-alpha.1"}},
	}

	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			env := newUninstallTestEnv(t, plat, "22.11.0")

			res, err := env.mgr.Uninstall(tc.specs, toolchain.UninstallOptions{
				WorkDir: env.workDir,
			})
			if err == nil {
				t.Fatalf("Uninstall(%v) expected error, got nil (res=%+v)", tc.specs, res)
			}
			// Invalid spec errors should not be masked as protection errors.
			if errors.Is(err, toolchain.ErrVersionProtected) {
				t.Errorf("Uninstall(%v) unexpectedly returned ErrVersionProtected: %v", tc.specs, err)
			}
			env.assertInstalled("22.11.0")
			env.assertZeroNetworkCalls()
		})
	}
}

func TestUninstallActiveAndDefaultProtection(t *testing.T) {
	plat := toolchain.Platform{GOOS: "linux", GOARCH: "amd64"}

	t.Run("protected by .node-version in workDir", func(t *testing.T) {
		env := newUninstallTestEnv(t, plat, "22.11.0", "20.18.0")
		env.writeWorkFile(".node-version", "v22.11.0\n")

		_, err := env.mgr.Uninstall([]string{"22.11.0"}, toolchain.UninstallOptions{WorkDir: env.workDir})
		if !errors.Is(err, toolchain.ErrVersionProtected) {
			t.Fatalf("error = %v, want ErrVersionProtected", err)
		}
		if !strings.Contains(err.Error(), ".node-version") {
			t.Errorf("error %q should mention .node-version", err.Error())
		}
		if !strings.Contains(err.Error(), "--force") {
			t.Errorf("error %q should hint --force", err.Error())
		}
		env.assertInstalled("22.11.0")

		// Uninstalling the inactive version still succeeds.
		res, err := env.mgr.Uninstall([]string{"20.18.0"}, toolchain.UninstallOptions{WorkDir: env.workDir})
		if err != nil {
			t.Fatalf("uninstalling inactive version failed: %v", err)
		}
		if len(res.Removed) != 1 || res.Removed[0].Version != "20.18.0" {
			t.Fatalf("unexpected removed: %v", removedVersions(res))
		}
		env.assertRemoved("20.18.0")
		env.assertInstalled("22.11.0")
		env.assertZeroNetworkCalls()
	})

	t.Run("protected by .node-version in ancestor directory", func(t *testing.T) {
		env := newUninstallTestEnv(t, plat, "22.11.0", "20.18.0")
		env.writeWorkFile(".node-version", "22.11.0\n")
		nestedDir := filepath.Join(env.workDir, "packages", "web")
		if err := os.MkdirAll(nestedDir, 0o755); err != nil {
			t.Fatalf("mkdir nested: %v", err)
		}

		_, err := env.mgr.Uninstall([]string{"22"}, toolchain.UninstallOptions{WorkDir: nestedDir})
		if !errors.Is(err, toolchain.ErrVersionProtected) {
			t.Fatalf("error = %v, want ErrVersionProtected", err)
		}
		env.assertInstalled("22.11.0")
		env.assertZeroNetworkCalls()
	})

	t.Run("protected by .nvmrc", func(t *testing.T) {
		env := newUninstallTestEnv(t, plat, "22.11.0", "20.18.0")
		env.writeWorkFile(".nvmrc", "22.11.0\n")

		_, err := env.mgr.Uninstall([]string{"22.11.0"}, toolchain.UninstallOptions{WorkDir: env.workDir})
		if !errors.Is(err, toolchain.ErrVersionProtected) {
			t.Fatalf("error = %v, want ErrVersionProtected", err)
		}
		if !strings.Contains(err.Error(), ".nvmrc") {
			t.Errorf("error %q should mention .nvmrc", err.Error())
		}
		env.assertInstalled("22.11.0")
		env.assertZeroNetworkCalls()
	})

	t.Run("protected by package.json engines.node via cached node-index.json", func(t *testing.T) {
		env := newUninstallTestEnv(t, plat, "22.11.0", "20.18.0", "18.20.4")
		env.writeCachedIndex([]cachedIndexEntry{
			{Version: "v22.11.0", Date: "2024-11-01", LTS: "Jod"},
			{Version: "v20.18.0", Date: "2024-10-01", LTS: "Iron"},
			{Version: "v18.20.4", Date: "2024-07-01", LTS: "Hydrogen"},
		})
		env.writeWorkFile("package.json", `{"name":"app","engines":{"node":">=20.0.0 <22.0.0"}}`)

		_, err := env.mgr.Uninstall([]string{"20.18.0"}, toolchain.UninstallOptions{WorkDir: env.workDir})
		if !errors.Is(err, toolchain.ErrVersionProtected) {
			t.Fatalf("error = %v, want ErrVersionProtected", err)
		}
		if !strings.Contains(err.Error(), "engines.node") && !strings.Contains(err.Error(), "package.json") {
			t.Errorf("error %q should mention package.json / engines.node", err.Error())
		}
		env.assertInstalled("20.18.0")

		// Versions outside engines.node remain removable.
		res, err := env.mgr.Uninstall([]string{"22.11.0"}, toolchain.UninstallOptions{WorkDir: env.workDir})
		if err != nil {
			t.Fatalf("uninstalling non-active 22.11.0 failed: %v", err)
		}
		if len(res.Removed) != 1 || res.Removed[0].Version != "22.11.0" {
			t.Fatalf("unexpected removed: %v", removedVersions(res))
		}
		env.assertRemoved("22.11.0")
		env.assertInstalled("20.18.0")
		env.assertZeroNetworkCalls()
	})

	t.Run("protected by global default-version alone", func(t *testing.T) {
		env := newUninstallTestEnv(t, plat, "22.11.0", "20.18.0")
		env.writeDefaultVersion("22.11.0\n")

		_, err := env.mgr.Uninstall([]string{"22.11.0"}, toolchain.UninstallOptions{WorkDir: env.workDir})
		if !errors.Is(err, toolchain.ErrVersionProtected) {
			t.Fatalf("error = %v, want ErrVersionProtected", err)
		}
		if !strings.Contains(strings.ToLower(err.Error()), "default") {
			t.Errorf("error %q should mention default", err.Error())
		}
		env.assertInstalled("22.11.0")
		env.assertZeroNetworkCalls()
	})

	t.Run("global default-version stays protected even when .node-version selects a different version", func(t *testing.T) {
		env := newUninstallTestEnv(t, plat, "22.11.0", "20.18.0", "18.20.4")
		env.writeDefaultVersion("22.11.0\n")
		env.writeWorkFile(".node-version", "20.18.0\n")

		// Global default (22.11.0) MUST still be protected.
		_, err := env.mgr.Uninstall([]string{"22.11.0"}, toolchain.UninstallOptions{WorkDir: env.workDir})
		if !errors.Is(err, toolchain.ErrVersionProtected) {
			t.Fatalf("uninstalling global default while .node-version differs: error = %v, want ErrVersionProtected", err)
		}
		if !strings.Contains(strings.ToLower(err.Error()), "default") {
			t.Errorf("error %q should mention global default", err.Error())
		}
		env.assertInstalled("22.11.0")

		// Active project version (20.18.0) MUST ALSO be protected.
		_, err = env.mgr.Uninstall([]string{"20.18.0"}, toolchain.UninstallOptions{WorkDir: env.workDir})
		if !errors.Is(err, toolchain.ErrVersionProtected) {
			t.Fatalf("uninstalling .node-version active version: error = %v, want ErrVersionProtected", err)
		}
		if !strings.Contains(err.Error(), ".node-version") {
			t.Errorf("error %q should mention .node-version", err.Error())
		}
		env.assertInstalled("20.18.0")

		// Third, unprotected version (18.20.4) can be uninstalled freely.
		res, err := env.mgr.Uninstall([]string{"18.20.4"}, toolchain.UninstallOptions{WorkDir: env.workDir})
		if err != nil {
			t.Fatalf("uninstalling unprotected 18.20.4 failed: %v", err)
		}
		if len(res.Removed) != 1 || res.Removed[0].Version != "18.20.4" {
			t.Fatalf("unexpected removed: %v", removedVersions(res))
		}
		env.assertRemoved("18.20.4")
		env.assertInstalled("22.11.0")
		env.assertInstalled("20.18.0")
		env.assertZeroNetworkCalls()
	})

	t.Run("partial default-version resolved via cached node-index.json is protected", func(t *testing.T) {
		env := newUninstallTestEnv(t, plat, "22.11.0", "20.18.0")
		env.writeCachedIndex([]cachedIndexEntry{
			{Version: "v22.11.0", Date: "2024-11-01", LTS: "Jod"},
			{Version: "v20.18.0", Date: "2024-10-01", LTS: "Iron"},
		})
		env.writeDefaultVersion("22\n")
		env.writeWorkFile(".node-version", "20.18.0\n")

		_, err := env.mgr.Uninstall([]string{"22.11.0"}, toolchain.UninstallOptions{WorkDir: env.workDir})
		if !errors.Is(err, toolchain.ErrVersionProtected) {
			t.Fatalf("error = %v, want ErrVersionProtected", err)
		}
		env.assertInstalled("22.11.0")
		env.assertZeroNetworkCalls()
	})

	t.Run("partial default-version and .node-version without cached index still protect installed match", func(t *testing.T) {
		env := newUninstallTestEnv(t, plat, "22.11.0", "20.18.0", "18.20.4")
		// No cached node-index.json written.
		env.writeDefaultVersion("# pinned default\nv22\n")
		env.writeWorkFile(".node-version", "20\n")

		if _, err := env.mgr.Uninstall([]string{"22.11.0"}, toolchain.UninstallOptions{WorkDir: env.workDir}); !errors.Is(err, toolchain.ErrVersionProtected) {
			t.Fatalf("uninstalling partial default without cache: error = %v, want ErrVersionProtected", err)
		}
		if _, err := env.mgr.Uninstall([]string{"20.18.0"}, toolchain.UninstallOptions{WorkDir: env.workDir}); !errors.Is(err, toolchain.ErrVersionProtected) {
			t.Fatalf("uninstalling partial .node-version without cache: error = %v, want ErrVersionProtected", err)
		}

		res, err := env.mgr.Uninstall([]string{"18.20.4"}, toolchain.UninstallOptions{WorkDir: env.workDir})
		if err != nil {
			t.Fatalf("uninstalling unprotected 18.20.4 failed: %v", err)
		}
		if len(res.Removed) != 1 || res.Removed[0].Version != "18.20.4" {
			t.Fatalf("unexpected removed: %v", removedVersions(res))
		}
		env.assertRemoved("18.20.4")
		env.assertInstalled("22.11.0")
		env.assertInstalled("20.18.0")
		env.assertZeroNetworkCalls()
	})

	t.Run("default-version pointing to uninstalled version or comments-only does not block other versions", func(t *testing.T) {
		env := newUninstallTestEnv(t, plat, "22.11.0", "20.18.0")
		env.writeDefaultVersion("16.20.2\n")

		res, err := env.mgr.Uninstall([]string{"22.11.0"}, toolchain.UninstallOptions{WorkDir: env.workDir})
		if err != nil {
			t.Fatalf("Uninstall failed when default-version is uninstalled 16.20.2: %v", err)
		}
		if res.RemovedDefault || res.DefaultVersion != "" {
			t.Errorf("expected RemovedDefault=false, got %v %q", res.RemovedDefault, res.DefaultVersion)
		}
		env.assertRemoved("22.11.0")

		env.writeDefaultVersion("# comment only\n   \n")
		res, err = env.mgr.Uninstall([]string{"20.18.0"}, toolchain.UninstallOptions{WorkDir: env.workDir})
		if err != nil {
			t.Fatalf("Uninstall failed when default-version has comments only: %v", err)
		}
		if res.RemovedDefault {
			t.Errorf("expected RemovedDefault=false for comment-only default-version")
		}
		env.assertRemoved("20.18.0")
		env.assertZeroNetworkCalls()
	})

	t.Run("same version in both .node-version and default-version is protected and sets RemovedDefault with force", func(t *testing.T) {
		env := newUninstallTestEnv(t, plat, "22.11.0", "20.18.0")
		env.writeDefaultVersion("22.11.0\n")
		env.writeWorkFile(".node-version", "22.11.0\n")

		if _, err := env.mgr.Uninstall([]string{"22.11.0"}, toolchain.UninstallOptions{WorkDir: env.workDir}); !errors.Is(err, toolchain.ErrVersionProtected) {
			t.Fatalf("expected ErrVersionProtected, got %v", err)
		}
		env.assertInstalled("22.11.0")

		res, err := env.mgr.Uninstall([]string{"22.11.0"}, toolchain.UninstallOptions{
			WorkDir: env.workDir,
			Force:   true,
		})
		if err != nil {
			t.Fatalf("Uninstall with Force=true failed: %v", err)
		}
		if !res.RemovedDefault || res.DefaultVersion != "22.11.0" {
			t.Fatalf("expected RemovedDefault=true DefaultVersion=22.11.0, got %v %q", res.RemovedDefault, res.DefaultVersion)
		}
		env.assertRemoved("22.11.0")
		env.assertZeroNetworkCalls()
	})

	t.Run("empty WorkDir defaults to os.Getwd", func(t *testing.T) {
		env := newUninstallTestEnv(t, plat, "22.11.0")
		env.writeWorkFile(".node-version", "22.11.0\n")

		origWD, err := os.Getwd()
		if err != nil {
			t.Fatalf("Getwd: %v", err)
		}
		if err := os.Chdir(env.workDir); err != nil {
			t.Fatalf("Chdir(%s): %v", env.workDir, err)
		}
		t.Cleanup(func() {
			_ = os.Chdir(origWD)
		})

		_, err = env.mgr.Uninstall([]string{"22.11.0"}, toolchain.UninstallOptions{WorkDir: ""})
		if !errors.Is(err, toolchain.ErrVersionProtected) {
			t.Fatalf("error = %v, want ErrVersionProtected when WorkDir is empty", err)
		}
		env.assertInstalled("22.11.0")
		env.assertZeroNetworkCalls()
	})
}

func TestUninstallSourceLatestLTSFallbackNotProtected(t *testing.T) {
	plat := toolchain.Platform{GOOS: "linux", GOARCH: "amd64"}
	env := newUninstallTestEnv(t, plat, "22.11.0", "20.18.0")

	// Even with a cached index identifying 22.11.0 as the latest LTS, there is no
	// .node-version, .nvmrc, engines.node, or default-version configured, so
	// SourceLatestLTS fallback must NOT block uninstall.
	env.writeCachedIndex([]cachedIndexEntry{
		{Version: "v23.2.0", Date: "2024-11-05", LTS: false},
		{Version: "v22.11.0", Date: "2024-11-01", LTS: "Jod"},
		{Version: "v20.18.0", Date: "2024-10-01", LTS: "Iron"},
	})

	// Sanity check that DetectVersionSpec indeed resolves to SourceLatestLTS here.
	detected, err := toolchain.DetectVersionSpec(env.workDir, env.cfg.DefaultVersionFile())
	if err != nil {
		t.Fatalf("DetectVersionSpec: %v", err)
	}
	if detected.Source != toolchain.SourceLatestLTS {
		t.Fatalf("expected SourceLatestLTS in clean test workspace, got %q (%s)", detected.Source, detected.SourcePath)
	}

	res, err := env.mgr.Uninstall([]string{"22.11.0"}, toolchain.UninstallOptions{
		WorkDir: env.workDir,
		Force:   false,
	})
	if err != nil {
		t.Fatalf("Uninstall of latest LTS fallback version failed unexpectedly: %v", err)
	}
	if len(res.Removed) != 1 || res.Removed[0].Version != "22.11.0" {
		t.Fatalf("unexpected removed: %v", removedVersions(res))
	}
	if res.RemovedDefault {
		t.Errorf("expected RemovedDefault=false, got true")
	}
	env.assertRemoved("22.11.0")
	env.assertInstalled("20.18.0")
	env.assertZeroNetworkCalls()
}

func TestUninstallForceRemovesProtectedAndPreservesDefaultFile(t *testing.T) {
	plat := toolchain.Platform{GOOS: "linux", GOARCH: "amd64"}

	t.Run("force removes active .node-version without setting RemovedDefault", func(t *testing.T) {
		env := newUninstallTestEnv(t, plat, "22.11.0", "20.18.0")
		env.writeWorkFile(".node-version", "22.11.0\n")

		res, err := env.mgr.Uninstall([]string{"22.11.0"}, toolchain.UninstallOptions{
			WorkDir: env.workDir,
			Force:   true,
		})
		if err != nil {
			t.Fatalf("Uninstall with Force=true failed: %v", err)
		}
		if len(res.Removed) != 1 || res.Removed[0].Version != "22.11.0" {
			t.Fatalf("unexpected removed: %v", removedVersions(res))
		}
		if res.RemovedDefault {
			t.Errorf("expected RemovedDefault=false for project-only active version, got true")
		}
		if res.DefaultVersion != "" {
			t.Errorf("expected DefaultVersion=\"\", got %q", res.DefaultVersion)
		}
		env.assertRemoved("22.11.0")
		env.assertInstalled("20.18.0")
		env.assertZeroNetworkCalls()
	})

	t.Run("force removes global default, preserves default-version file, and reports RemovedDefault", func(t *testing.T) {
		env := newUninstallTestEnv(t, plat, "22.11.0", "20.18.0")
		const origDefaultContent = "22.11.0\n"
		env.writeDefaultVersion(origDefaultContent)

		res, err := env.mgr.Uninstall([]string{"22.11.0"}, toolchain.UninstallOptions{
			WorkDir: env.workDir,
			Force:   true,
		})
		if err != nil {
			t.Fatalf("Uninstall global default with Force=true failed: %v", err)
		}
		if len(res.Removed) != 1 || res.Removed[0].Version != "22.11.0" {
			t.Fatalf("unexpected removed: %v", removedVersions(res))
		}
		if !res.RemovedDefault {
			t.Fatalf("expected RemovedDefault=true, got false")
		}
		if res.DefaultVersion != "22.11.0" {
			t.Fatalf("DefaultVersion = %q, want %q", res.DefaultVersion, "22.11.0")
		}

		env.assertRemoved("22.11.0")
		env.assertInstalled("20.18.0")

		// default-version file must remain untouched on disk.
		data, err := os.ReadFile(env.cfg.DefaultVersionFile())
		if err != nil {
			t.Fatalf("expected default-version file to be preserved on disk, read error: %v", err)
		}
		if string(data) != origDefaultContent {
			t.Errorf("default-version content = %q, want %q", string(data), origDefaultContent)
		}
		env.assertZeroNetworkCalls()
	})

	t.Run("force removes global default when .node-version points elsewhere", func(t *testing.T) {
		env := newUninstallTestEnv(t, plat, "22.11.0", "20.18.0")
		const origDefaultContent = "22.11.0\n"
		env.writeDefaultVersion(origDefaultContent)
		env.writeWorkFile(".node-version", "20.18.0\n")

		res, err := env.mgr.Uninstall([]string{"22"}, toolchain.UninstallOptions{
			WorkDir: env.workDir,
			Force:   true,
		})
		if err != nil {
			t.Fatalf("Uninstall global default with Force=true failed: %v", err)
		}
		if !res.RemovedDefault || res.DefaultVersion != "22.11.0" {
			t.Fatalf("expected RemovedDefault=true DefaultVersion=22.11.0, got %v %q", res.RemovedDefault, res.DefaultVersion)
		}
		env.assertRemoved("22.11.0")
		env.assertInstalled("20.18.0")

		data, err := os.ReadFile(env.cfg.DefaultVersionFile())
		if err != nil {
			t.Fatalf("default-version file should be preserved: %v", err)
		}
		if string(data) != origDefaultContent {
			t.Errorf("default-version content = %q, want %q", string(data), origDefaultContent)
		}
		env.assertZeroNetworkCalls()
	})

	t.Run("force removes both active and default in one multi-spec call", func(t *testing.T) {
		env := newUninstallTestEnv(t, plat, "22.11.0", "20.18.0", "18.20.4")
		env.writeDefaultVersion("22.11.0\n")
		env.writeWorkFile(".node-version", "20.18.0\n")

		res, err := env.mgr.Uninstall([]string{"20.18.0", "22.11.0"}, toolchain.UninstallOptions{
			WorkDir: env.workDir,
			Force:   true,
		})
		if err != nil {
			t.Fatalf("Uninstall multi-spec with Force=true failed: %v", err)
		}
		got := removedVersions(res)
		want := []string{"20.18.0", "22.11.0"}
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Fatalf("Removed = %v, want %v", got, want)
		}
		if !res.RemovedDefault || res.DefaultVersion != "22.11.0" {
			t.Fatalf("expected RemovedDefault=true DefaultVersion=22.11.0, got %v %q", res.RemovedDefault, res.DefaultVersion)
		}
		env.assertRemoved("20.18.0")
		env.assertRemoved("22.11.0")
		env.assertInstalled("18.20.4")
		if _, err := os.Stat(env.cfg.DefaultVersionFile()); err != nil {
			t.Fatalf("default-version file must still exist: %v", err)
		}
		env.assertZeroNetworkCalls()
	})

	t.Run("force does not bypass missing or ambiguous errors", func(t *testing.T) {
		env := newUninstallTestEnv(t, plat, "22.10.0", "22.11.0")

		if _, err := env.mgr.Uninstall([]string{"20.18.0"}, toolchain.UninstallOptions{
			WorkDir: env.workDir,
			Force:   true,
		}); !errors.Is(err, toolchain.ErrVersionNotInstalled) {
			t.Fatalf("expected ErrVersionNotInstalled with Force=true, got %v", err)
		}

		if _, err := env.mgr.Uninstall([]string{"22"}, toolchain.UninstallOptions{
			WorkDir: env.workDir,
			Force:   true,
		}); !errors.Is(err, toolchain.ErrAmbiguousVersion) {
			t.Fatalf("expected ErrAmbiguousVersion with Force=true, got %v", err)
		}

		env.assertInstalled("22.10.0")
		env.assertInstalled("22.11.0")
		env.assertZeroNetworkCalls()
	})
}

func TestUninstallMultiSpecPreValidationAtomicity(t *testing.T) {
	plat := toolchain.Platform{GOOS: "linux", GOARCH: "amd64"}

	tests := []struct {
		name      string
		installed []string
		setup     func(env *uninstallTestEnv)
		specs     []string
		wantErr   error // nil means any non-nil error
	}{
		{
			name:      "valid spec followed by missing spec deletes nothing",
			installed: []string{"22.11.0", "20.18.0"},
			specs:     []string{"20.18.0", "18.20.4"},
			wantErr:   toolchain.ErrVersionNotInstalled,
		},
		{
			name:      "valid spec followed by invalid spec deletes nothing",
			installed: []string{"22.11.0", "20.18.0"},
			specs:     []string{"20.18.0", "bad/spec"},
		},
		{
			name:      "valid spec followed by empty spec deletes nothing",
			installed: []string{"22.11.0", "20.18.0"},
			specs:     []string{"20.18.0", "   "},
		},
		{
			name:      "valid spec followed by ambiguous spec deletes nothing",
			installed: []string{"22.10.0", "22.11.0", "18.20.4"},
			specs:     []string{"18.20.4", "22"},
			wantErr:   toolchain.ErrAmbiguousVersion,
		},
		{
			name:      "valid spec followed by active .node-version protected spec deletes nothing",
			installed: []string{"22.11.0", "20.18.0"},
			setup: func(env *uninstallTestEnv) {
				env.writeWorkFile(".node-version", "22.11.0\n")
			},
			specs:   []string{"20.18.0", "22.11.0"},
			wantErr: toolchain.ErrVersionProtected,
		},
		{
			name:      "valid spec followed by global default protected spec deletes nothing",
			installed: []string{"22.11.0", "20.18.0"},
			setup: func(env *uninstallTestEnv) {
				env.writeDefaultVersion("22.11.0\n")
			},
			specs:   []string{"20.18.0", "22"},
			wantErr: toolchain.ErrVersionProtected,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			env := newUninstallTestEnv(t, plat, tc.installed...)
			if tc.setup != nil {
				tc.setup(env)
			}

			res, err := env.mgr.Uninstall(tc.specs, toolchain.UninstallOptions{
				WorkDir: env.workDir,
				Force:   false,
			})
			if err == nil {
				t.Fatalf("Uninstall(%v) expected error, got nil (res=%+v)", tc.specs, res)
			}
			if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
				t.Fatalf("Uninstall(%v) error = %v, want %v", tc.specs, err, tc.wantErr)
			}
			if res != nil {
				t.Errorf("expected nil result on validation failure, got %+v", res)
			}

			// Every previously installed version MUST still be present on disk.
			for _, ver := range tc.installed {
				env.assertInstalled(ver)
			}
			env.assertZeroNetworkCalls()
		})
	}
}

func TestUninstallDeduplicationPreservesOrder(t *testing.T) {
	plat := toolchain.Platform{GOOS: "linux", GOARCH: "amd64"}

	t.Run("duplicate specs pointing to same version", func(t *testing.T) {
		env := newUninstallTestEnv(t, plat, "22.11.0", "20.18.0")

		res, err := env.mgr.Uninstall([]string{"22.11.0", "v22.11.0", "22"}, toolchain.UninstallOptions{
			WorkDir: env.workDir,
		})
		if err != nil {
			t.Fatalf("Uninstall duplicates failed: %v", err)
		}
		got := removedVersions(res)
		want := []string{"22.11.0"}
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Fatalf("Removed = %v, want %v", got, want)
		}
		env.assertRemoved("22.11.0")
		env.assertInstalled("20.18.0")
		env.assertZeroNetworkCalls()
	})

	t.Run("interleaved duplicates preserve first-seen order", func(t *testing.T) {
		env := newUninstallTestEnv(t, plat, "22.11.0", "20.18.0", "18.20.4", "16.20.2")

		res, err := env.mgr.Uninstall(
			[]string{"20.18.0", "22", "v20.18.0", "22.11.0", "18", "v18.20"},
			toolchain.UninstallOptions{WorkDir: env.workDir},
		)
		if err != nil {
			t.Fatalf("Uninstall interleaved duplicates failed: %v", err)
		}
		got := removedVersions(res)
		want := []string{"20.18.0", "22.11.0", "18.20.4"}
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Fatalf("Removed = %v, want %v", got, want)
		}
		env.assertRemoved("20.18.0")
		env.assertRemoved("22.11.0")
		env.assertRemoved("18.20.4")
		env.assertInstalled("16.20.2")
		env.assertZeroNetworkCalls()
	})
}

func TestUninstallOfflineWithCorruptIndexCacheAndSiblingFiles(t *testing.T) {
	plat := toolchain.Platform{GOOS: "linux", GOARCH: "amd64"}
	env := newUninstallTestEnv(t, plat, "22.11.0", "20.18.0")

	// Write a corrupt cached node-index.json; offline Uninstall should still work
	// without attempting network requests or crashing.
	if err := os.WriteFile(env.cfg.NodeIndexCacheFile(), []byte("{not-json"), 0o644); err != nil {
		t.Fatalf("write corrupt cache: %v", err)
	}

	// Place an unrelated sibling file/dir inside toolchains/ to ensure only the
	// targeted toolchain directory is removed.
	siblingFile := filepath.Join(env.cfg.ToolchainsDir(), "keep-me.txt")
	if err := os.WriteFile(siblingFile, []byte("keep"), 0o644); err != nil {
		t.Fatalf("write sibling file: %v", err)
	}

	res, err := env.mgr.Uninstall([]string{"20.18.0"}, toolchain.UninstallOptions{
		WorkDir: env.workDir,
	})
	if err != nil {
		t.Fatalf("Uninstall with corrupt cache failed: %v", err)
	}
	if len(res.Removed) != 1 || res.Removed[0].Version != "20.18.0" {
		t.Fatalf("unexpected removed: %v", removedVersions(res))
	}

	env.assertRemoved("20.18.0")
	env.assertInstalled("22.11.0")
	if _, err := os.Stat(siblingFile); err != nil {
		t.Fatalf("sibling file should remain untouched: %v", err)
	}
	env.assertZeroNetworkCalls()
}
