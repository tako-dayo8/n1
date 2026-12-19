package cli_test

import (
	"bytes"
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
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/tako-dayo8/n1/internal/audit"
	"github.com/tako-dayo8/n1/internal/cachemgr"
	"github.com/tako-dayo8/n1/internal/cli"
	"github.com/tako-dayo8/n1/internal/config"
	"github.com/tako-dayo8/n1/internal/doctor"
	"github.com/tako-dayo8/n1/internal/globalpkg"
	"github.com/tako-dayo8/n1/internal/lockfile"
	"github.com/tako-dayo8/n1/internal/pkgmgr"
	"github.com/tako-dayo8/n1/internal/project"
	"github.com/tako-dayo8/n1/internal/runner"
	"github.com/tako-dayo8/n1/internal/shim"
)

// phase3MockPkgVersion describes one version of a package in phase3MockRegistry.
type phase3MockPkgVersion struct {
	Dependencies         map[string]string
	OptionalDependencies map[string]string
	PeerDependencies     map[string]string
	PeerDependenciesMeta map[string]map[string]bool
	Bin                  map[string]string
	Files                map[string]string
}

// phase3MockAdvisory defines an advisory rule served by /-/npm/v1/security/advisories/bulk.
type phase3MockAdvisory struct {
	ID                 int
	URL                string
	Title              string
	Severity           string
	VulnerableVersions string
	AffectedVersions   []string // exact versions matched by this mock advisory
}

type phase3MockRegistry struct {
	server *httptest.Server

	mu         sync.RWMutex
	packages   map[string]map[string]phase3MockPkgVersion
	distTags   map[string]map[string]string
	tarballs   map[string]cliMockTarball
	etagSeq    map[string]int
	advisories map[string][]phase3MockAdvisory
	pingStatus int

	metaHits    atomic.Int32
	tarballHits atomic.Int32
	auditHits   atomic.Int32
	pingHits    atomic.Int32
}

func newPhase3MockRegistry(t *testing.T) *phase3MockRegistry {
	t.Helper()

	r := &phase3MockRegistry{
		packages:   make(map[string]map[string]phase3MockPkgVersion),
		distTags:   make(map[string]map[string]string),
		tarballs:   make(map[string]cliMockTarball),
		etagSeq:    make(map[string]int),
		advisories: make(map[string][]phase3MockAdvisory),
		pingStatus: http.StatusOK,
	}
	r.server = httptest.NewServer(http.HandlerFunc(r.handleHTTP))
	t.Cleanup(r.server.Close)
	return r
}

func (r *phase3MockRegistry) publish(t *testing.T, name, ver string, spec phase3MockPkgVersion, setLatest bool) {
	t.Helper()

	files := spec.Files
	if len(files) == 0 {
		files = map[string]string{
			"index.js": fmt.Sprintf("module.exports = %q;\n", name+"@"+ver),
		}
	}
	tgz := buildCLIPkgTarball(t, name, ver, files)
	sum := sha512.Sum512(tgz)
	tb := cliMockTarball{
		bytes:     tgz,
		integrity: "sha512-" + base64.StdEncoding.EncodeToString(sum[:]),
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	if r.packages[name] == nil {
		r.packages[name] = make(map[string]phase3MockPkgVersion)
	}
	r.packages[name][ver] = spec
	r.tarballs[name+"@"+ver] = tb

	if r.distTags[name] == nil {
		r.distTags[name] = make(map[string]string)
	}
	if setLatest || r.distTags[name]["latest"] == "" {
		r.distTags[name]["latest"] = ver
	}
	r.etagSeq[name]++
}

func (r *phase3MockRegistry) setAdvisories(advs map[string][]phase3MockAdvisory) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.advisories = make(map[string][]phase3MockAdvisory, len(advs))
	for pkg, list := range advs {
		cp := make([]phase3MockAdvisory, len(list))
		copy(cp, list)
		r.advisories[pkg] = cp
	}
}

func (r *phase3MockRegistry) setPingStatus(status int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.pingStatus = status
}

func (r *phase3MockRegistry) handleHTTP(w http.ResponseWriter, req *http.Request) {
	switch req.URL.Path {
	case "/-/ping":
		r.pingHits.Add(1)
		r.mu.RLock()
		status := r.pingStatus
		r.mu.RUnlock()
		w.WriteHeader(status)
		if status == http.StatusOK {
			_, _ = w.Write([]byte(`{}`))
		}
		return

	case audit.BulkAdvisoryPath:
		r.auditHits.Add(1)
		if req.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var payload map[string][]string
		if err := json.NewDecoder(req.Body).Decode(&payload); err != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}

		r.mu.RLock()
		resp := make(map[string][]map[string]any)
		for pkg, versions := range payload {
			advs := r.advisories[pkg]
			for _, adv := range advs {
				matched := false
				for _, installedVer := range versions {
					if slices.Contains(adv.AffectedVersions, installedVer) {
						matched = true
						break
					}
				}
				if matched {
					resp[pkg] = append(resp[pkg], map[string]any{
						"id":                  adv.ID,
						"url":                 adv.URL,
						"title":               adv.Title,
						"severity":            adv.Severity,
						"vulnerable_versions": adv.VulnerableVersions,
					})
				}
			}
		}
		r.mu.RUnlock()

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
		return
	}

	if strings.HasPrefix(req.URL.Path, "/tarballs/") {
		r.tarballHits.Add(1)
		trimmed := strings.TrimPrefix(req.URL.Path, "/tarballs/")
		idx := strings.LastIndex(trimmed, "/")
		if idx <= 0 {
			http.NotFound(w, req)
			return
		}
		pkgName := config.DecodePackageName(trimmed[:idx])
		fileName := trimmed[idx+1:]
		if !strings.HasSuffix(fileName, ".tgz") {
			http.NotFound(w, req)
			return
		}
		ver := strings.TrimSuffix(fileName, ".tgz")

		r.mu.RLock()
		tb, ok := r.tarballs[pkgName+"@"+ver]
		r.mu.RUnlock()
		if !ok {
			http.NotFound(w, req)
			return
		}
		w.Header().Set("Content-Type", "application/gzip")
		_, _ = w.Write(tb.bytes)
		return
	}

	r.metaHits.Add(1)
	pkgName := strings.TrimPrefix(req.URL.Path, "/")
	pkgName = strings.ReplaceAll(pkgName, "%2f", "/")
	pkgName = strings.ReplaceAll(pkgName, "%2F", "/")

	r.mu.RLock()
	versions, ok := r.packages[pkgName]
	if !ok {
		r.mu.RUnlock()
		http.NotFound(w, req)
		return
	}
	etag := fmt.Sprintf(`"p3-%s-%d"`, config.EncodePackageName(pkgName), r.etagSeq[pkgName])
	if req.Header.Get("If-None-Match") == etag {
		r.mu.RUnlock()
		w.Header().Set("ETag", etag)
		w.WriteHeader(http.StatusNotModified)
		return
	}

	distTags := make(map[string]string, len(r.distTags[pkgName]))
	for k, v := range r.distTags[pkgName] {
		distTags[k] = v
	}
	versJSON := make(map[string]any, len(versions))
	for ver, spec := range versions {
		tb := r.tarballs[pkgName+"@"+ver]
		vObj := map[string]any{
			"name":    pkgName,
			"version": ver,
			"dist": map[string]any{
				"tarball":   fmt.Sprintf("%s/tarballs/%s/%s.tgz", r.server.URL, config.EncodePackageName(pkgName), ver),
				"integrity": tb.integrity,
			},
		}
		if len(spec.Dependencies) > 0 {
			vObj["dependencies"] = spec.Dependencies
		}
		if len(spec.OptionalDependencies) > 0 {
			vObj["optionalDependencies"] = spec.OptionalDependencies
		}
		if len(spec.PeerDependencies) > 0 {
			vObj["peerDependencies"] = spec.PeerDependencies
		}
		if len(spec.PeerDependenciesMeta) > 0 {
			vObj["peerDependenciesMeta"] = spec.PeerDependenciesMeta
		}
		if len(spec.Bin) > 0 {
			vObj["bin"] = spec.Bin
		}
		versJSON[ver] = vObj
	}
	r.mu.RUnlock()

	doc := map[string]any{
		"name":      pkgName,
		"dist-tags": distTags,
		"versions":  versJSON,
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("ETag", etag)
	_ = json.NewEncoder(w).Encode(doc)
}

func assertExitCodeError(t *testing.T, err error, wantCode int) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected *runner.ExitCodeError with code %d, got nil", wantCode)
	}
	var exitErr *runner.ExitCodeError
	if !errors.As(err, &exitErr) || exitErr == nil {
		t.Fatalf("expected *runner.ExitCodeError, got %T: %v", err, err)
	}
	if exitErr.Code != wantCode {
		t.Fatalf("ExitCodeError.Code = %d, want %d", exitErr.Code, wantCode)
	}
}

func TestPhase3ListPeerDependencies(t *testing.T) {
	t.Run("displays PeerDependencies with optional annotations and proper spacing across all four sections", func(t *testing.T) {
		workDir := t.TempDir()
		if err := project.WritePackageJSON(workDir, &project.PackageJSON{
			Name:    "peer-list-app",
			Version: "1.0.0",
			Dependencies: map[string]string{
				"lodash": "^4.17.21",
			},
			DevDependencies: map[string]string{
				"vitest": "^2.0.0",
			},
			OptionalDependencies: map[string]string{
				"fsevents": "^2.3.0",
			},
			PeerDependencies: map[string]string{
				"react":      "^18.0.0",
				"react-dom":  "^18.0.0",
				"typescript": "^5.0.0",
				"zod":        "^3.0.0",
			},
			PeerDependenciesMeta: map[string]project.PeerDepMeta{
				"typescript": {Optional: true},
				"zod":        {Optional: true},
			},
		}); err != nil {
			t.Fatalf("write package.json: %v", err)
		}

		lf := &lockfile.Lockfile{
			LockfileVersion: lockfile.CurrentVersion,
			Root: lockfile.Root{
				Name: "peer-list-app",
				Resolved: map[string]string{
					"lodash":     "4.17.21",
					"vitest":     "2.1.0",
					"fsevents":   "2.3.3",
					"react":      "18.3.1",
					"typescript": "5.7.2",
				},
			},
		}
		if err := lockfile.Write(workDir, lf); err != nil {
			t.Fatalf("write n1.lock: %v", err)
		}

		stdout, stderr, err := executeCmd(cli.Options{WorkDir: workDir}, "list")
		if err != nil {
			t.Fatalf("n1 list failed: %v (stderr: %q)", err, stderr)
		}
		if stderr != "" {
			t.Errorf("expected empty stderr, got %q", stderr)
		}

		want := "Dependencies:\n" +
			"  lodash ^4.17.21 -> 4.17.21\n" +
			"\n" +
			"DevDependencies:\n" +
			"  vitest ^2.0.0 -> 2.1.0\n" +
			"\n" +
			"OptionalDependencies:\n" +
			"  fsevents ^2.3.0 -> 2.3.3\n" +
			"\n" +
			"PeerDependencies:\n" +
			"  react ^18.0.0 -> 18.3.1\n" +
			"  react-dom ^18.0.0 (not installed)\n" +
			"  typescript ^5.0.0 -> 5.7.2 (optional)\n" +
			"  zod ^3.0.0 (not installed) (optional)\n"
		if stdout != want {
			t.Errorf("n1 list stdout =\n%q\nwant:\n%q", stdout, want)
		}

		// Verify `n1 ls` alias matches identically.
		lsOut, lsErr, err := executeCmd(cli.Options{WorkDir: workDir}, "ls")
		if err != nil {
			t.Fatalf("n1 ls failed: %v (stderr: %q)", err, lsErr)
		}
		if lsOut != stdout {
			t.Errorf("n1 ls stdout differs from n1 list:\ngot:\n%s\nwant:\n%s", lsOut, stdout)
		}
	})

	t.Run("peerDependencies only omits empty Dependencies section without leading blank line", func(t *testing.T) {
		workDir := t.TempDir()
		if err := project.WritePackageJSON(workDir, &project.PackageJSON{
			Name:    "peer-only-lib",
			Version: "1.0.0",
			PeerDependencies: map[string]string{
				"react":      "^18.0.0",
				"typescript": "^5.0.0",
			},
			PeerDependenciesMeta: map[string]project.PeerDepMeta{
				"typescript": {Optional: true},
			},
		}); err != nil {
			t.Fatalf("write package.json: %v", err)
		}

		stdout, stderr, err := executeCmd(cli.Options{WorkDir: workDir}, "list")
		if err != nil {
			t.Fatalf("n1 list failed: %v (stderr: %q)", err, stderr)
		}
		if stderr != "" {
			t.Errorf("expected empty stderr, got %q", stderr)
		}

		want := "PeerDependencies:\n" +
			"  react ^18.0.0 (not installed)\n" +
			"  typescript ^5.0.0 (not installed) (optional)\n"
		if stdout != want {
			t.Errorf("n1 list peer-only stdout =\n%q\nwant:\n%q", stdout, want)
		}
	})
}

func TestPhase3UpdateCommand(t *testing.T) {
	t.Run("does NOT register up alias and n1 up returns unknown command error", func(t *testing.T) {
		root := cli.NewRootCmd(cli.Options{})
		var updateCmdFound bool
		for _, sub := range root.Commands() {
			if sub.Name() == "update" {
				updateCmdFound = true
				if len(sub.Aliases) != 0 {
					t.Errorf("expected update command to have NO aliases, got %v", sub.Aliases)
				}
			}
			if sub.Name() == "up" || slices.Contains(sub.Aliases, "up") {
				t.Errorf("found forbidden 'up' command/alias on %q", sub.Name())
			}
		}
		if !updateCmdFound {
			t.Fatal("expected 'update' subcommand to be registered")
		}

		_, _, err := executeCmd(cli.Options{}, "up")
		if err == nil {
			t.Fatal("expected `n1 up` to return unknown command error, got nil")
		}
		if !strings.Contains(strings.ToLower(err.Error()), "unknown command") {
			t.Errorf("expected unknown command error for `n1 up`, got: %v", err)
		}
	})

	t.Run("project range-respecting update, partial update, up-to-date, --latest, and invalid args", func(t *testing.T) {
		reg := newPhase3MockRegistry(t)
		reg.publish(t, "alpha", "1.0.0", phase3MockPkgVersion{}, true)
		reg.publish(t, "beta", "1.0.0", phase3MockPkgVersion{}, true)
		reg.publish(t, "tilde-pkg", "1.0.0", phase3MockPkgVersion{}, true)

		n1Home := filepath.Join(t.TempDir(), "n1-home")
		projDir := t.TempDir()
		isolateFullCLIEnv(t, n1Home, "http://127.0.0.1:1", reg.server.URL)

		if err := project.WritePackageJSON(projDir, &project.PackageJSON{
			Name:    "update-proj",
			Version: "1.0.0",
			Dependencies: map[string]string{
				"alpha":     "^1.0.0",
				"beta":      "^1.0.0",
				"tilde-pkg": "~1.0.0",
			},
		}); err != nil {
			t.Fatalf("write package.json: %v", err)
		}

		// Initial install pins 1.0.0 for all three.
		if _, stderr, err := executeCmd(cli.Options{WorkDir: projDir}, "install"); err != nil {
			t.Fatalf("initial n1 install failed: %v (stderr: %q)", err, stderr)
		}

		// 1. Up-to-date check when no newer versions exist.
		upToDateOut, _, err := executeCmd(cli.Options{WorkDir: projDir}, "update")
		if err != nil {
			t.Fatalf("n1 update (up to date) failed: %v", err)
		}
		if upToDateOut != "All dependencies are up to date.\n" {
			t.Errorf("up-to-date stdout = %q, want %q", upToDateOut, "All dependencies are up to date.\n")
		}

		// Publish newer minor/patch and major versions.
		reg.publish(t, "alpha", "1.2.0", phase3MockPkgVersion{}, false)
		reg.publish(t, "alpha", "2.0.0", phase3MockPkgVersion{}, true)
		reg.publish(t, "beta", "1.1.0", phase3MockPkgVersion{}, false)
		reg.publish(t, "beta", "2.0.0", phase3MockPkgVersion{}, true)
		reg.publish(t, "tilde-pkg", "1.0.5", phase3MockPkgVersion{}, false)
		reg.publish(t, "tilde-pkg", "1.1.0", phase3MockPkgVersion{}, false)
		reg.publish(t, "tilde-pkg", "2.0.0", phase3MockPkgVersion{}, true)

		pkgJSONPath := filepath.Join(projDir, project.PackageJSONFile)
		pkgBytesBefore, err := os.ReadFile(pkgJSONPath)
		if err != nil {
			t.Fatalf("read package.json before partial update: %v", err)
		}

		// 2. Partial update: `n1 update alpha` updates ONLY alpha within ^1.0.0 (to 1.2.0), keeping beta & tilde-pkg pinned at 1.0.0.
		partialOut, partialErr, err := executeCmd(cli.Options{WorkDir: projDir}, "update", "alpha")
		if err != nil {
			t.Fatalf("n1 update alpha failed: %v (stderr: %q)", err, partialErr)
		}
		if !strings.Contains(partialOut, "Updated 1 package in ") || !strings.Contains(partialOut, "alpha  1.0.0 -> 1.2.0") {
			t.Errorf("unexpected partial update stdout:\n%s", partialOut)
		}
		if strings.Contains(partialOut, "beta") || strings.Contains(partialOut, "tilde-pkg") {
			t.Errorf("partial update should not update unspecified packages; stdout:\n%s", partialOut)
		}
		// package.json must remain byte-for-byte untouched.
		pkgBytesAfterPartial, err := os.ReadFile(pkgJSONPath)
		if err != nil {
			t.Fatalf("read package.json after partial update: %v", err)
		}
		if !bytes.Equal(pkgBytesBefore, pkgBytesAfterPartial) {
			t.Errorf("expected package.json to be untouched on non---latest partial update")
		}
		lfPartial, err := lockfile.Read(projDir)
		if err != nil {
			t.Fatalf("read n1.lock after partial update: %v", err)
		}
		if lfPartial.Root.Resolved["alpha"] != "1.2.0" || lfPartial.Root.Resolved["beta"] != "1.0.0" || lfPartial.Root.Resolved["tilde-pkg"] != "1.0.0" {
			t.Errorf("unexpected resolved map after partial update: %v", lfPartial.Root.Resolved)
		}

		// 3. Full range-respecting update: `n1 update` updates beta -> 1.1.0 and tilde-pkg -> 1.0.5 (~1.0.0 respects patch only), package.json untouched.
		rangeOut, rangeErr, err := executeCmd(cli.Options{WorkDir: projDir}, "update")
		if err != nil {
			t.Fatalf("n1 update failed: %v (stderr: %q)", err, rangeErr)
		}
		if !strings.Contains(rangeOut, "Updated 2 packages in ") ||
			!strings.Contains(rangeOut, "beta") || !strings.Contains(rangeOut, "1.0.0 -> 1.1.0") ||
			!strings.Contains(rangeOut, "tilde-pkg") || !strings.Contains(rangeOut, "1.0.0 -> 1.0.5") {
			t.Errorf("unexpected range update stdout:\n%s", rangeOut)
		}
		pkgBytesAfterRange, err := os.ReadFile(pkgJSONPath)
		if err != nil {
			t.Fatalf("read package.json after range update: %v", err)
		}
		if !bytes.Equal(pkgBytesBefore, pkgBytesAfterRange) {
			t.Errorf("expected package.json to be untouched on range-respecting update")
		}
		lfRange, err := lockfile.Read(projDir)
		if err != nil {
			t.Fatalf("read n1.lock after range update: %v", err)
		}
		if lfRange.Root.Resolved["alpha"] != "1.2.0" || lfRange.Root.Resolved["beta"] != "1.1.0" || lfRange.Root.Resolved["tilde-pkg"] != "1.0.5" {
			t.Errorf("unexpected resolved map after range update: %v", lfRange.Root.Resolved)
		}

		// 4. `--latest` updates across major versions and rewrites package.json ranges (preserving ~ vs ^).
		latestOut, latestErr, err := executeCmd(cli.Options{WorkDir: projDir}, "update", "--latest", "alpha", "tilde-pkg")
		if err != nil {
			t.Fatalf("n1 update --latest alpha tilde-pkg failed: %v (stderr: %q)", err, latestErr)
		}
		if !strings.Contains(latestOut, "Updated 2 packages in ") ||
			!strings.Contains(latestOut, "alpha") || !strings.Contains(latestOut, "1.2.0 -> 2.0.0 (package.json: ^1.0.0 -> ^2.0.0)") ||
			!strings.Contains(latestOut, "tilde-pkg") || !strings.Contains(latestOut, "1.0.5 -> 2.0.0 (package.json: ~1.0.0 -> ~2.0.0)") {
			t.Errorf("unexpected --latest stdout:\n%s", latestOut)
		}
		pkgAfterLatest, err := project.ReadPackageJSON(projDir)
		if err != nil {
			t.Fatalf("read package.json after --latest: %v", err)
		}
		if pkgAfterLatest.Dependencies["alpha"] != "^2.0.0" {
			t.Errorf("alpha range = %q, want ^2.0.0", pkgAfterLatest.Dependencies["alpha"])
		}
		if pkgAfterLatest.Dependencies["tilde-pkg"] != "~2.0.0" {
			t.Errorf("tilde-pkg range = %q, want ~2.0.0", pkgAfterLatest.Dependencies["tilde-pkg"])
		}
		if pkgAfterLatest.Dependencies["beta"] != "^1.0.0" {
			t.Errorf("unspecified beta range changed to %q, want ^1.0.0", pkgAfterLatest.Dependencies["beta"])
		}
		lfLatest, err := lockfile.Read(projDir)
		if err != nil {
			t.Fatalf("read n1.lock after --latest: %v", err)
		}
		if lfLatest.Root.Resolved["alpha"] != "2.0.0" || lfLatest.Root.Resolved["tilde-pkg"] != "2.0.0" || lfLatest.Root.Resolved["beta"] != "1.1.0" {
			t.Errorf("unexpected resolved map after --latest: %v", lfLatest.Root.Resolved)
		}

		// 5. Invalid args: undeclared package and versioned spec.
		_, _, errNotInManifest := executeCmd(cli.Options{WorkDir: projDir}, "update", "nonexistent-pkg")
		if !errors.Is(errNotInManifest, pkgmgr.ErrPackageNotInManifest) {
			t.Errorf("expected pkgmgr.ErrPackageNotInManifest, got %v", errNotInManifest)
		}
		_, _, errVersioned := executeCmd(cli.Options{WorkDir: projDir}, "update", "alpha@2.0.0")
		if errVersioned == nil || !strings.Contains(errVersioned.Error(), "n1 add") {
			t.Errorf("expected versioned arg error mentioning 'n1 add', got %v", errVersioned)
		}
	})

	t.Run("global mode (-g/--global) empty, up-to-date, update, --latest, and missing package", func(t *testing.T) {
		reg := newPhase3MockRegistry(t)
		reg.publish(t, "my-cli-tool", "1.0.0", phase3MockPkgVersion{
			Bin: map[string]string{"my-tool": "bin/cli.js"},
			Files: map[string]string{
				"bin/cli.js": "#!/usr/bin/env node\nconsole.log('1.0.0');\n",
			},
		}, true)

		n1Home := filepath.Join(t.TempDir(), "n1-home-global-update")
		isolateFullCLIEnv(t, n1Home, "http://127.0.0.1:1", reg.server.URL)

		// 1. Empty global registry.
		emptyOut, emptyErr, err := executeCmd(cli.Options{}, "update", "-g")
		if err != nil {
			t.Fatalf("n1 update -g (empty) failed: %v (stderr: %q)", err, emptyErr)
		}
		if emptyOut != "No global packages installed.\n" {
			t.Errorf("empty global update stdout = %q, want %q", emptyOut, "No global packages installed.\n")
		}

		// 2. Install global package v1.0.0.
		if _, addErr, err := executeCmd(cli.Options{}, "add", "-g", "my-cli-tool"); err != nil {
			t.Fatalf("n1 add -g my-cli-tool failed: %v (stderr: %q)", err, addErr)
		}

		// 3. Already up-to-date.
		upToDateOut, _, err := executeCmd(cli.Options{}, "update", "-g")
		if err != nil {
			t.Fatalf("n1 update -g (up to date) failed: %v", err)
		}
		if upToDateOut != "All global packages are up to date.\n" {
			t.Errorf("up-to-date global stdout = %q, want %q", upToDateOut, "All global packages are up to date.\n")
		}

		// 4. Publish 1.1.0 and update globally.
		reg.publish(t, "my-cli-tool", "1.1.0", phase3MockPkgVersion{
			Bin: map[string]string{"my-tool": "bin/cli.js"},
			Files: map[string]string{
				"bin/cli.js": "#!/usr/bin/env node\nconsole.log('1.1.0');\n",
			},
		}, true)

		updOut, updErr, err := executeCmd(cli.Options{}, "update", "-g")
		if err != nil {
			t.Fatalf("n1 update -g failed: %v (stderr: %q)", err, updErr)
		}
		if !strings.Contains(updOut, "Updated 1 global package:") ||
			!strings.Contains(updOut, "my-cli-tool  1.0.0 -> 1.1.0 (bins: my-tool)") {
			t.Errorf("unexpected global update stdout:\n%s", updOut)
		}

		// 5. Publish 2.0.0 and verify `--global --latest` works seamlessly with explicit package name.
		reg.publish(t, "my-cli-tool", "2.0.0", phase3MockPkgVersion{
			Bin: map[string]string{"my-tool": "bin/cli.js"},
			Files: map[string]string{
				"bin/cli.js": "#!/usr/bin/env node\nconsole.log('2.0.0');\n",
			},
		}, true)

		updLatestOut, updLatestErr, err := executeCmd(cli.Options{}, "update", "--global", "--latest", "my-cli-tool")
		if err != nil {
			t.Fatalf("n1 update --global --latest my-cli-tool failed: %v (stderr: %q)", err, updLatestErr)
		}
		if !strings.Contains(updLatestOut, "my-cli-tool  1.1.0 -> 2.0.0 (bins: my-tool)") {
			t.Errorf("unexpected global --latest stdout:\n%s", updLatestOut)
		}

		// 6. Unknown global package returns ErrPackageNotInstalled.
		_, _, missingErr := executeCmd(cli.Options{}, "update", "-g", "no-such-global")
		if !errors.Is(missingErr, globalpkg.ErrPackageNotInstalled) {
			t.Errorf("expected globalpkg.ErrPackageNotInstalled, got %v", missingErr)
		}
	})
}

func TestPhase3OutdatedCommand(t *testing.T) {
	t.Run("project table output with (not installed), --json, filter, up-to-date [], and ALWAYS exit 0", func(t *testing.T) {
		reg := newPhase3MockRegistry(t)
		reg.publish(t, "alpha", "1.0.0", phase3MockPkgVersion{}, false)
		reg.publish(t, "alpha", "1.2.0", phase3MockPkgVersion{}, false)
		reg.publish(t, "alpha", "2.0.0", phase3MockPkgVersion{}, true)
		reg.publish(t, "dev-tool", "1.0.0", phase3MockPkgVersion{}, false)
		reg.publish(t, "dev-tool", "1.5.0", phase3MockPkgVersion{}, true)
		reg.publish(t, "uninstalled-pkg", "3.0.0", phase3MockPkgVersion{}, true)
		reg.publish(t, "current-pkg", "1.0.0", phase3MockPkgVersion{}, true)
		reg.publish(t, "opt-pkg", "1.0.0", phase3MockPkgVersion{}, false)
		reg.publish(t, "opt-pkg", "1.1.0", phase3MockPkgVersion{}, true)
		reg.publish(t, "peer-pkg", "18.0.0", phase3MockPkgVersion{}, false)
		reg.publish(t, "peer-pkg", "18.3.0", phase3MockPkgVersion{}, true)

		n1Home := filepath.Join(t.TempDir(), "n1-home-outdated")
		projDir := t.TempDir()
		isolateFullCLIEnv(t, n1Home, "http://127.0.0.1:1", reg.server.URL)

		if err := project.WritePackageJSON(projDir, &project.PackageJSON{
			Name:    "outdated-proj",
			Version: "1.0.0",
			Dependencies: map[string]string{
				"alpha":           "^1.0.0",
				"current-pkg":     "^1.0.0",
				"uninstalled-pkg": "^3.0.0",
			},
			DevDependencies: map[string]string{
				"dev-tool": "^1.0.0",
			},
			OptionalDependencies: map[string]string{
				"opt-pkg": "^1.0.0",
			},
			PeerDependencies: map[string]string{
				"peer-pkg": "^18.0.0",
			},
		}); err != nil {
			t.Fatalf("write package.json: %v", err)
		}

		// 0. Before n1.lock exists, all dependencies report (not installed) and exit 0.
		noLockOut, _, err := executeCmd(cli.Options{WorkDir: projDir}, "outdated")
		if err != nil {
			t.Fatalf("n1 outdated without lockfile MUST exit 0, got: %v", err)
		}
		if !strings.Contains(noLockOut, "(not installed)") || !strings.Contains(noLockOut, "optionalDependencies") || !strings.Contains(noLockOut, "peerDependencies") {
			t.Errorf("expected (not installed), optionalDependencies, and peerDependencies without lockfile:\n%s", noLockOut)
		}

		// Write lockfile with older alpha/dev-tool/opt-pkg/peer-pkg, up-to-date current-pkg, and missing uninstalled-pkg.
		lf := &lockfile.Lockfile{
			LockfileVersion: lockfile.CurrentVersion,
			Root: lockfile.Root{
				Name: "outdated-proj",
				Resolved: map[string]string{
					"alpha":       "1.0.0",
					"current-pkg": "1.0.0",
					"dev-tool":    "1.0.0",
					"opt-pkg":     "1.0.0",
					"peer-pkg":    "18.0.0",
				},
			},
		}
		if err := lockfile.Write(projDir, lf); err != nil {
			t.Fatalf("write n1.lock: %v", err)
		}

		// 1. Table output — MUST return nil (exit 0) even with outdated packages!
		tableOut, tableErr, err := executeCmd(cli.Options{WorkDir: projDir}, "outdated")
		if err != nil {
			t.Fatalf("n1 outdated MUST exit 0 even when outdated entries exist, got err: %v (stderr: %q)", err, tableErr)
		}
		for _, wantSubstr := range []string{
			"Package", "Current", "Wanted", "Latest", "Type",
			"alpha", "1.0.0", "1.2.0", "2.0.0", "dependencies",
			"dev-tool", "1.5.0", "devDependencies",
			"opt-pkg", "1.1.0", "optionalDependencies",
			"peer-pkg", "18.0.0", "18.3.0", "peerDependencies",
			"uninstalled-pkg", "(not installed)", "3.0.0",
		} {
			if !strings.Contains(tableOut, wantSubstr) {
				t.Errorf("expected outdated table to contain %q; got:\n%s", wantSubstr, tableOut)
			}
		}
		if strings.Contains(tableOut, "current-pkg") {
			t.Errorf("expected up-to-date current-pkg to be omitted from outdated table:\n%s", tableOut)
		}

		// Verify alphabetical ordering: alpha < dev-tool < opt-pkg < peer-pkg < uninstalled-pkg.
		idxAlpha := strings.Index(tableOut, "alpha")
		idxDev := strings.Index(tableOut, "dev-tool")
		idxOpt := strings.Index(tableOut, "opt-pkg")
		idxPeer := strings.Index(tableOut, "peer-pkg")
		idxUninst := strings.Index(tableOut, "uninstalled-pkg")
		if !(idxAlpha < idxDev && idxDev < idxOpt && idxOpt < idxPeer && idxPeer < idxUninst) {
			t.Errorf("expected sorted order alpha < dev-tool < opt-pkg < peer-pkg < uninstalled-pkg; output:\n%s", tableOut)
		}

		// 2. JSON output — MUST return nil (exit 0) and decode cleanly.
		jsonOut, jsonErr, err := executeCmd(cli.Options{WorkDir: projDir}, "outdated", "--json")
		if err != nil {
			t.Fatalf("n1 outdated --json failed: %v (stderr: %q)", err, jsonErr)
		}
		var entries []pkgmgr.OutdatedEntry
		if err := json.Unmarshal([]byte(jsonOut), &entries); err != nil {
			t.Fatalf("unmarshal outdated --json failed: %v\nraw:\n%s", err, jsonOut)
		}
		if len(entries) != 5 {
			t.Fatalf("outdated --json len = %d, want 5: %+v", len(entries), entries)
		}
		if entries[0].Name != "alpha" || entries[0].Current != "1.0.0" || entries[0].Wanted != "1.2.0" || entries[0].Latest != "2.0.0" || entries[0].Declared != "^1.0.0" || entries[0].Type != "dependencies" {
			t.Errorf("unexpected entries[0]: %+v", entries[0])
		}
		if entries[1].Name != "dev-tool" || entries[1].Type != "devDependencies" {
			t.Errorf("unexpected entries[1]: %+v", entries[1])
		}
		if entries[2].Name != "opt-pkg" || entries[2].Type != "optionalDependencies" {
			t.Errorf("unexpected entries[2]: %+v", entries[2])
		}
		if entries[3].Name != "peer-pkg" || entries[3].Type != "peerDependencies" {
			t.Errorf("unexpected entries[3]: %+v", entries[3])
		}
		if entries[4].Name != "uninstalled-pkg" || entries[4].Current != "" || entries[4].Wanted != "3.0.0" || entries[4].Latest != "3.0.0" {
			t.Errorf("unexpected entries[4]: %+v", entries[4])
		}

		// 3. Filter to a single up-to-date package -> text & `[]` JSON, exit 0.
		upTextOut, _, err := executeCmd(cli.Options{WorkDir: projDir}, "outdated", "current-pkg")
		if err != nil {
			t.Fatalf("n1 outdated current-pkg failed: %v", err)
		}
		if upTextOut != "All packages are up to date.\n" {
			t.Errorf("up-to-date outdated stdout = %q, want %q", upTextOut, "All packages are up to date.\n")
		}
		upJSONOut, _, err := executeCmd(cli.Options{WorkDir: projDir}, "outdated", "current-pkg", "--json")
		if err != nil {
			t.Fatalf("n1 outdated current-pkg --json failed: %v", err)
		}
		if strings.TrimSpace(upJSONOut) != "[]" {
			t.Errorf("up-to-date outdated --json = %q, want \"[]\"", strings.TrimSpace(upJSONOut))
		}

		// 4. Filter with undeclared package returns error.
		if _, _, err := executeCmd(cli.Options{WorkDir: projDir}, "outdated", "not-declared"); err == nil {
			t.Error("expected error for undeclared package in n1 outdated")
		}
	})

	t.Run("global mode (-g/--global) table, --json, up-to-date [], and exit 0", func(t *testing.T) {
		reg := newPhase3MockRegistry(t)
		reg.publish(t, "g-tool", "1.0.0", phase3MockPkgVersion{
			Bin: map[string]string{"g-tool": "cli.js"},
			Files: map[string]string{
				"cli.js": "#!/usr/bin/env node\nconsole.log('1.0.0');\n",
			},
		}, true)

		n1Home := filepath.Join(t.TempDir(), "n1-home-outdated-global")
		isolateFullCLIEnv(t, n1Home, "http://127.0.0.1:1", reg.server.URL)

		// Empty global -> up to date / []
		emptyJSON, _, err := executeCmd(cli.Options{}, "outdated", "-g", "--json")
		if err != nil {
			t.Fatalf("n1 outdated -g --json (empty) failed: %v", err)
		}
		if strings.TrimSpace(emptyJSON) != "[]" {
			t.Errorf("empty global outdated --json = %q, want []", strings.TrimSpace(emptyJSON))
		}

		// Install g-tool@1.0.0, then publish 1.3.0.
		if _, addErr, err := executeCmd(cli.Options{}, "add", "-g", "g-tool"); err != nil {
			t.Fatalf("n1 add -g g-tool failed: %v (stderr: %q)", err, addErr)
		}
		reg.publish(t, "g-tool", "1.3.0", phase3MockPkgVersion{
			Bin: map[string]string{"g-tool": "cli.js"},
			Files: map[string]string{
				"cli.js": "#!/usr/bin/env node\nconsole.log('1.3.0');\n",
			},
		}, true)

		gTable, gErr, err := executeCmd(cli.Options{}, "outdated", "-g")
		if err != nil {
			t.Fatalf("n1 outdated -g MUST exit 0, got err: %v (stderr: %q)", err, gErr)
		}
		if !strings.Contains(gTable, "g-tool") || !strings.Contains(gTable, "1.0.0") || !strings.Contains(gTable, "1.3.0") || !strings.Contains(gTable, "global") {
			t.Errorf("unexpected global outdated table:\n%s", gTable)
		}

		gJSON, _, err := executeCmd(cli.Options{}, "outdated", "--global", "--json")
		if err != nil {
			t.Fatalf("n1 outdated --global --json failed: %v", err)
		}
		var gEntries []pkgmgr.OutdatedEntry
		if err := json.Unmarshal([]byte(gJSON), &gEntries); err != nil {
			t.Fatalf("unmarshal global outdated --json: %v", err)
		}
		if len(gEntries) != 1 || gEntries[0].Name != "g-tool" || gEntries[0].Current != "1.0.0" || gEntries[0].Latest != "1.3.0" || gEntries[0].Type != "global" {
			t.Errorf("unexpected global outdated entries: %+v", gEntries)
		}
	})
}

func TestPhase3AuditCommand(t *testing.T) {
	t.Run("flag validation rejects --force/--dry-run without --fix and invalid --audit-level with 0 HTTP hits", func(t *testing.T) {
		reg := newPhase3MockRegistry(t)
		n1Home := filepath.Join(t.TempDir(), "n1-home-audit-flags")
		projDir := t.TempDir()
		isolateFullCLIEnv(t, n1Home, "http://127.0.0.1:1", reg.server.URL)

		if _, _, err := executeCmd(cli.Options{WorkDir: projDir}, "audit", "--force"); err == nil || !strings.Contains(err.Error(), "--fix") {
			t.Errorf("expected error for --force without --fix mentioning --fix, got %v", err)
		}
		if _, _, err := executeCmd(cli.Options{WorkDir: projDir}, "audit", "--dry-run"); err == nil || !strings.Contains(err.Error(), "--fix") {
			t.Errorf("expected error for --dry-run without --fix mentioning --fix, got %v", err)
		}
		_, _, badLevelErr := executeCmd(cli.Options{WorkDir: projDir}, "audit", "--audit-level", "bogus")
		if badLevelErr == nil {
			t.Fatal("expected error for invalid --audit-level")
		}
		var exitErr *runner.ExitCodeError
		if errors.As(badLevelErr, &exitErr) {
			t.Errorf("expected regular validation error (not ExitCodeError) for invalid --audit-level, got %v", badLevelErr)
		}
		if reg.auditHits.Load() != 0 {
			t.Errorf("expected 0 advisory hits on flag validation errors, got %d", reg.auditHits.Load())
		}

		// Missing n1.lock returns error wrapping lockfile.ErrNotFound with `n1 install` hint.
		if err := project.WritePackageJSON(projDir, &project.PackageJSON{Name: "no-lock", Version: "1.0.0"}); err != nil {
			t.Fatalf("write package.json: %v", err)
		}
		_, _, noLockErr := executeCmd(cli.Options{WorkDir: projDir}, "audit")
		if !errors.Is(noLockErr, lockfile.ErrNotFound) || !strings.Contains(noLockErr.Error(), "n1 install") {
			t.Errorf("expected lockfile.ErrNotFound mentioning 'n1 install', got %v", noLockErr)
		}

		// Empty lockfile (0 packages) returns 0 vulnerabilities without hitting advisory API.
		if err := lockfile.Write(projDir, &lockfile.Lockfile{
			LockfileVersion: lockfile.CurrentVersion,
			Root:            lockfile.Root{Name: "no-lock"},
		}); err != nil {
			t.Fatalf("write empty n1.lock: %v", err)
		}
		emptyAuditOut, emptyAuditErr, err := executeCmd(cli.Options{WorkDir: projDir}, "audit")
		if err != nil {
			t.Fatalf("empty lockfile audit failed: %v (stderr: %q)", err, emptyAuditErr)
		}
		if emptyAuditOut != "0 vulnerabilities found.\n" {
			t.Errorf("empty lockfile audit stdout = %q, want %q", emptyAuditOut, "0 vulnerabilities found.\n")
		}
		if reg.auditHits.Load() != 0 {
			t.Errorf("expected 0 advisory hits for empty lockfile, got %d", reg.auditHits.Load())
		}
	})

	t.Run("scan clean, scan vulnerable via ExitCodeError, --audit-level filtering, and --json", func(t *testing.T) {
		reg := newPhase3MockRegistry(t)
		reg.publish(t, "safe-pkg", "1.0.0", phase3MockPkgVersion{}, true)
		reg.publish(t, "vuln-mod", "1.0.0", phase3MockPkgVersion{}, true)
		reg.publish(t, "vuln-high", "1.0.0", phase3MockPkgVersion{}, true)

		n1Home := filepath.Join(t.TempDir(), "n1-home-audit-scan")
		projDir := t.TempDir()
		isolateFullCLIEnv(t, n1Home, "http://127.0.0.1:1", reg.server.URL)

		if err := project.WritePackageJSON(projDir, &project.PackageJSON{
			Name:    "audit-scan-proj",
			Version: "1.0.0",
			Dependencies: map[string]string{
				"safe-pkg":  "^1.0.0",
				"vuln-mod":  "^1.0.0",
				"vuln-high": "^1.0.0",
			},
		}); err != nil {
			t.Fatalf("write package.json: %v", err)
		}
		if _, stderr, err := executeCmd(cli.Options{WorkDir: projDir}, "install"); err != nil {
			t.Fatalf("install failed: %v (stderr: %q)", err, stderr)
		}

		// 1. Clean scan -> exit 0.
		cleanOut, cleanErr, err := executeCmd(cli.Options{WorkDir: projDir}, "audit")
		if err != nil {
			t.Fatalf("clean n1 audit failed: %v (stderr: %q)", err, cleanErr)
		}
		if cleanErr != "" {
			t.Errorf("expected empty stderr on clean audit, got %q", cleanErr)
		}
		if !strings.Contains(cleanOut, "No vulnerabilities found across 3 packages.") {
			t.Errorf("unexpected clean audit stdout:\n%s", cleanOut)
		}

		// Clean --json -> valid report with empty findings array.
		cleanJSON, _, err := executeCmd(cli.Options{WorkDir: projDir}, "audit", "--json")
		if err != nil {
			t.Fatalf("clean n1 audit --json failed: %v", err)
		}
		var cleanRep audit.Report
		if err := json.Unmarshal([]byte(cleanJSON), &cleanRep); err != nil {
			t.Fatalf("unmarshal clean audit --json: %v", err)
		}
		if cleanRep.PackagesScanned != 3 || cleanRep.Summary.Total != 0 || len(cleanRep.Findings) != 0 {
			t.Errorf("unexpected clean JSON report: %+v", cleanRep)
		}

		// 2. Configure moderate + high advisories.
		reg.setAdvisories(map[string][]phase3MockAdvisory{
			"vuln-mod": {
				{
					ID:                 2001,
					URL:                "https://github.com/advisories/GHSA-mod-2001",
					Title:              "Moderate ReDoS in vuln-mod",
					Severity:           "moderate",
					VulnerableVersions: "<1.1.0",
					AffectedVersions:   []string{"1.0.0"},
				},
			},
			"vuln-high": {
				{
					ID:                 2002,
					URL:                "https://github.com/advisories/GHSA-high-2002",
					Title:              "Prototype Pollution in vuln-high",
					Severity:           "high",
					VulnerableVersions: "<2.0.0",
					AffectedVersions:   []string{"1.0.0"},
				},
			},
		})

		// Vulnerable scan -> returns *runner.ExitCodeError{Code: 1} with empty stderr.
		vulnOut, vulnErr, err := executeCmd(cli.Options{WorkDir: projDir}, "audit")
		assertExitCodeError(t, err, 1)
		if vulnErr != "" {
			t.Errorf("expected empty stderr (no duplicate Error line) on vulnerable audit, got %q", vulnErr)
		}
		for _, wantSubstr := range []string{
			"HIGH", "vuln-high (1.0.0)", "Prototype Pollution in vuln-high",
			"MODERATE", "vuln-mod (1.0.0)", "Moderate ReDoS in vuln-mod",
			"Found 2 vulnerabilities (0 critical, 1 high, 1 moderate, 0 low) across 3 packages.",
			`Run "n1 audit --fix"`,
		} {
			if !strings.Contains(vulnOut, wantSubstr) {
				t.Errorf("expected vulnerable audit stdout to contain %q; got:\n%s", wantSubstr, vulnOut)
			}
		}

		// 3. --audit-level threshold filtering:
		// critical -> above high -> exit 0 (report still prints findings).
		critOut, critErr, err := executeCmd(cli.Options{WorkDir: projDir}, "audit", "--audit-level", "critical")
		if err != nil {
			t.Fatalf("expected exit 0 with --audit-level critical when max severity is high, got %v (stderr: %q)", err, critErr)
		}
		if !strings.Contains(critOut, "vuln-high") {
			t.Errorf("expected findings still printed when below --audit-level; got:\n%s", critOut)
		}

		// Case-insensitive HIGH -> exit 1.
		_, _, highErr := executeCmd(cli.Options{WorkDir: projDir}, "audit", "--audit-level", "HIGH")
		assertExitCodeError(t, highErr, 1)

		// 4. --json on vulnerable scan -> returns ExitCodeError{Code: 1} and valid JSON.
		vulnJSON, vulnJSONErr, err := executeCmd(cli.Options{WorkDir: projDir}, "audit", "--json")
		assertExitCodeError(t, err, 1)
		if vulnJSONErr != "" {
			t.Errorf("expected empty stderr on vulnerable audit --json, got %q", vulnJSONErr)
		}
		var vulnRep audit.Report
		if err := json.Unmarshal([]byte(vulnJSON), &vulnRep); err != nil {
			t.Fatalf("unmarshal vulnerable audit --json: %v\nraw:\n%s", err, vulnJSON)
		}
		if vulnRep.PackagesScanned != 3 || vulnRep.Summary.Total != 2 || vulnRep.Summary.High != 1 || vulnRep.Summary.Moderate != 1 {
			t.Errorf("unexpected vulnerable audit JSON report: %+v", vulnRep)
		}
		if len(vulnRep.Findings) != 2 || vulnRep.Findings[0].Severity != audit.SeverityHigh || vulnRep.Findings[1].Severity != audit.SeverityModerate {
			t.Errorf("expected findings sorted high -> moderate, got: %+v", vulnRep.Findings)
		}

		// 5. Verify cli.ExecuteArgs returns 1 with NO "Error:" written to stderr for ExitCodeError.
		origWD, err := os.Getwd()
		if err != nil {
			t.Fatalf("getwd: %v", err)
		}
		if err := os.Chdir(projDir); err != nil {
			t.Fatalf("chdir projDir: %v", err)
		}
		t.Cleanup(func() { _ = os.Chdir(origWD) })

		oldStdout, oldStderr := os.Stdout, os.Stderr
		rOut, wOut, err := os.Pipe()
		if err != nil {
			t.Fatalf("pipe stdout: %v", err)
		}
		rErr, wErr, err := os.Pipe()
		if err != nil {
			t.Fatalf("pipe stderr: %v", err)
		}
		os.Stdout, os.Stderr = wOut, wErr
		code := cli.ExecuteArgs([]string{"audit"})
		_ = wOut.Close()
		_ = wErr.Close()
		os.Stdout, os.Stderr = oldStdout, oldStderr

		var capturedOut, capturedErr bytes.Buffer
		_, _ = capturedOut.ReadFrom(rOut)
		_, _ = capturedErr.ReadFrom(rErr)
		_ = rOut.Close()
		_ = rErr.Close()

		if code != 1 {
			t.Errorf("ExecuteArgs([audit]) code = %d, want 1", code)
		}
		if capturedErr.Len() != 0 {
			t.Errorf("expected zero bytes on stderr from ExecuteArgs([audit]), got %q", capturedErr.String())
		}
		if !strings.Contains(capturedOut.String(), "Found 2 vulnerabilities") {
			t.Errorf("expected report on stdout from ExecuteArgs([audit]), got:\n%s", capturedOut.String())
		}
	})

	t.Run("--fix safe in-range, --fix --dry-run zero disk writes, and --fix --force major upgrade", func(t *testing.T) {
		reg := newPhase3MockRegistry(t)
		reg.publish(t, "patchable", "1.0.0", phase3MockPkgVersion{}, true)
		reg.publish(t, "major-only", "1.0.0", phase3MockPkgVersion{}, true)

		n1Home := filepath.Join(t.TempDir(), "n1-home-audit-fix")
		projDir := t.TempDir()
		isolateFullCLIEnv(t, n1Home, "http://127.0.0.1:1", reg.server.URL)

		if err := project.WritePackageJSON(projDir, &project.PackageJSON{
			Name:    "audit-fix-proj",
			Version: "1.0.0",
			Dependencies: map[string]string{
				"patchable":  "^1.0.0",
				"major-only": "^1.0.0",
			},
		}); err != nil {
			t.Fatalf("write package.json: %v", err)
		}
		if _, stderr, err := executeCmd(cli.Options{WorkDir: projDir}, "install"); err != nil {
			t.Fatalf("initial install failed: %v (stderr: %q)", err, stderr)
		}

		// Now publish fixed versions: patchable@1.1.0 (in-range) and major-only@2.0.0 (major upgrade).
		reg.publish(t, "patchable", "1.1.0", phase3MockPkgVersion{}, true)
		reg.publish(t, "major-only", "2.0.0", phase3MockPkgVersion{}, true)
		reg.setAdvisories(map[string][]phase3MockAdvisory{
			"patchable": {
				{
					ID:                 3001,
					URL:                "https://github.com/advisories/GHSA-patch-3001",
					Title:              "In-range vuln in patchable",
					Severity:           "moderate",
					VulnerableVersions: "<1.1.0",
					AffectedVersions:   []string{"1.0.0"},
				},
			},
			"major-only": {
				{
					ID:                 3002,
					URL:                "https://github.com/advisories/GHSA-major-3002",
					Title:              "Major-only vuln in major-only",
					Severity:           "high",
					VulnerableVersions: "<2.0.0",
					AffectedVersions:   []string{"1.0.0"},
				},
			},
		})

		pkgPath := filepath.Join(projDir, project.PackageJSONFile)
		lockPath := filepath.Join(projDir, lockfile.LockfileName)
		patchableIndex := filepath.Join(projDir, "node_modules", "patchable", "index.js")
		majorIndex := filepath.Join(projDir, "node_modules", "major-only", "index.js")

		origPkgBytes, err := os.ReadFile(pkgPath)
		if err != nil {
			t.Fatalf("read original package.json: %v", err)
		}
		origLockBytes, err := os.ReadFile(lockPath)
		if err != nil {
			t.Fatalf("read original n1.lock: %v", err)
		}
		origPatchableJS, err := os.ReadFile(patchableIndex)
		if err != nil {
			t.Fatalf("read original patchable/index.js: %v", err)
		}
		origMajorJS, err := os.ReadFile(majorIndex)
		if err != nil {
			t.Fatalf("read original major-only/index.js: %v", err)
		}

		// 1. `--fix --dry-run` performs ZERO disk writes to package.json, n1.lock, and node_modules.
		dryOut, _, dryErr := executeCmd(cli.Options{WorkDir: projDir}, "audit", "--fix", "--dry-run")
		assertExitCodeError(t, dryErr, 1) // major-only still remains without --force
		if !strings.Contains(dryOut, "[dry-run]") || !strings.Contains(dryOut, "patchable") || !strings.Contains(dryOut, "1.0.0 -> 1.1.0") {
			t.Errorf("unexpected --fix --dry-run output:\n%s", dryOut)
		}

		// Also verify `--fix --dry-run --json` has dry_run: true and still zero disk writes.
		dryJSONOut, _, dryJSONErr := executeCmd(cli.Options{WorkDir: projDir}, "audit", "--fix", "--dry-run", "--json")
		assertExitCodeError(t, dryJSONErr, 1)
		var dryRep audit.AuditFixReport
		if err := json.Unmarshal([]byte(dryJSONOut), &dryRep); err != nil {
			t.Fatalf("unmarshal --fix --dry-run --json: %v", err)
		}
		if !dryRep.DryRun || dryRep.ManifestChanged || len(dryRep.Changes) != 1 || dryRep.Changes[0].Package != "patchable" || dryRep.Changes[0].To != "1.1.0" {
			t.Errorf("unexpected --fix --dry-run JSON report: %+v", dryRep)
		}

		// Assert zero disk mutations across package.json, n1.lock, and node_modules.
		if got, _ := os.ReadFile(pkgPath); !bytes.Equal(got, origPkgBytes) {
			t.Error("--fix --dry-run modified package.json!")
		}
		if got, _ := os.ReadFile(lockPath); !bytes.Equal(got, origLockBytes) {
			t.Error("--fix --dry-run modified n1.lock!")
		}
		if got, _ := os.ReadFile(patchableIndex); !bytes.Equal(got, origPatchableJS) {
			t.Error("--fix --dry-run modified node_modules/patchable/index.js!")
		}
		if got, _ := os.ReadFile(majorIndex); !bytes.Equal(got, origMajorJS) {
			t.Error("--fix --dry-run modified node_modules/major-only/index.js!")
		}

		// 2. `--fix` (safe in-range only): updates patchable to 1.1.0, leaves package.json untouched, major-only stays 1.0.0 (exit 1).
		fixOut, _, fixErr := executeCmd(cli.Options{WorkDir: projDir}, "audit", "--fix")
		assertExitCodeError(t, fixErr, 1)
		if !strings.Contains(fixOut, "Fixed 1 vulnerability by updating 1 package:") ||
			!strings.Contains(fixOut, "patchable  1.0.0 -> 1.1.0") ||
			!strings.Contains(fixOut, "Remaining vulnerabilities: 1") ||
			!strings.Contains(fixOut, `n1 audit --fix --force`) {
			t.Errorf("unexpected --fix output:\n%s", fixOut)
		}
		if got, _ := os.ReadFile(pkgPath); !bytes.Equal(got, origPkgBytes) {
			t.Error("safe --fix should NOT modify package.json!")
		}
		lfAfterSafeFix, err := lockfile.Read(projDir)
		if err != nil {
			t.Fatalf("read n1.lock after safe --fix: %v", err)
		}
		if lfAfterSafeFix.Root.Resolved["patchable"] != "1.1.0" || lfAfterSafeFix.Root.Resolved["major-only"] != "1.0.0" {
			t.Errorf("unexpected lockfile after safe --fix: %v", lfAfterSafeFix.Root.Resolved)
		}
		if gotPatchJS, _ := os.ReadFile(patchableIndex); !strings.Contains(string(gotPatchJS), "patchable@1.1.0") {
			t.Errorf("expected node_modules/patchable to be updated to 1.1.0, got %q", string(gotPatchJS))
		}

		// 3. `--fix --force --dry-run`: plans major upgrade, exits 0 (0 remaining in dry-run preview), zero disk writes.
		lockBeforeForceDry, _ := os.ReadFile(lockPath)
		forceDryOut, _, forceDryErr := executeCmd(cli.Options{WorkDir: projDir}, "audit", "--fix", "--force", "--dry-run")
		if forceDryErr != nil {
			t.Fatalf("expected --fix --force --dry-run to exit 0 when all remaining vulns are fixable, got %v", forceDryErr)
		}
		if !strings.Contains(forceDryOut, "[dry-run]") || !strings.Contains(forceDryOut, "major-only") || !strings.Contains(forceDryOut, "1.0.0 -> 2.0.0") {
			t.Errorf("unexpected --fix --force --dry-run output:\n%s", forceDryOut)
		}
		if got, _ := os.ReadFile(pkgPath); !bytes.Equal(got, origPkgBytes) {
			t.Error("--fix --force --dry-run modified package.json!")
		}
		if got, _ := os.ReadFile(lockPath); !bytes.Equal(got, lockBeforeForceDry) {
			t.Error("--fix --force --dry-run modified n1.lock!")
		}

		// 4. `--fix --force`: performs major upgrade of major-only -> 2.0.0, updates package.json to ^2.0.0, re-scans clean -> exit 0.
		forceOut, _, forceErr := executeCmd(cli.Options{WorkDir: projDir}, "audit", "--fix", "--force")
		if forceErr != nil {
			t.Fatalf("expected --fix --force to exit 0 after fixing all vulns, got %v", forceErr)
		}
		if !strings.Contains(forceOut, "Fixed 1 vulnerability by updating 1 package:") ||
			!strings.Contains(forceOut, "major-only  1.0.0 -> 2.0.0 (package.json: ^1.0.0 -> ^2.0.0)") ||
			!strings.Contains(forceOut, "Remaining vulnerabilities: 0 (was 1).") {
			t.Errorf("unexpected --fix --force output:\n%s", forceOut)
		}
		pkgAfterForce, err := project.ReadPackageJSON(projDir)
		if err != nil {
			t.Fatalf("read package.json after --fix --force: %v", err)
		}
		if pkgAfterForce.Dependencies["major-only"] != "^2.0.0" {
			t.Errorf("expected major-only range updated to ^2.0.0, got %q", pkgAfterForce.Dependencies["major-only"])
		}
		if gotMajorJS, _ := os.ReadFile(majorIndex); !strings.Contains(string(gotMajorJS), "major-only@2.0.0") {
			t.Errorf("expected node_modules/major-only to be updated to 2.0.0, got %q", string(gotMajorJS))
		}
	})

	t.Run("--fix safe in-range resolves all vulnerabilities and exits 0 without touching package.json", func(t *testing.T) {
		reg := newPhase3MockRegistry(t)
		reg.publish(t, "lib-a", "1.0.0", phase3MockPkgVersion{}, true)

		n1Home := filepath.Join(t.TempDir(), "n1-home-audit-safe-clean")
		projDir := t.TempDir()
		isolateFullCLIEnv(t, n1Home, "http://127.0.0.1:1", reg.server.URL)

		if err := project.WritePackageJSON(projDir, &project.PackageJSON{
			Name:    "audit-safe-only",
			Version: "1.0.0",
			Dependencies: map[string]string{
				"lib-a": "^1.0.0",
			},
		}); err != nil {
			t.Fatalf("write package.json: %v", err)
		}
		if _, stderr, err := executeCmd(cli.Options{WorkDir: projDir}, "install"); err != nil {
			t.Fatalf("install failed: %v (stderr: %q)", err, stderr)
		}
		pkgBefore, _ := os.ReadFile(filepath.Join(projDir, project.PackageJSONFile))

		reg.publish(t, "lib-a", "1.0.1", phase3MockPkgVersion{}, true)
		reg.setAdvisories(map[string][]phase3MockAdvisory{
			"lib-a": {
				{
					ID:                 4001,
					URL:                "https://github.com/advisories/GHSA-liba-4001",
					Title:              "Patchable bug in lib-a",
					Severity:           "high",
					VulnerableVersions: "<1.0.1",
					AffectedVersions:   []string{"1.0.0"},
				},
			},
		})

		out, _, err := executeCmd(cli.Options{WorkDir: projDir}, "audit", "--fix")
		if err != nil {
			t.Fatalf("expected --fix to resolve all vulns and exit 0, got %v", err)
		}
		if !strings.Contains(out, "Remaining vulnerabilities: 0 (was 1).") {
			t.Errorf("unexpected --fix output:\n%s", out)
		}
		pkgAfter, _ := os.ReadFile(filepath.Join(projDir, project.PackageJSONFile))
		if !bytes.Equal(pkgBefore, pkgAfter) {
			t.Error("expected package.json untouched by safe in-range --fix")
		}
	})
}

func TestPhase3CacheCommand(t *testing.T) {
	n1Home := filepath.Join(t.TempDir(), "n1-home-cache")
	isolateFullCLIEnv(t, n1Home, "http://127.0.0.1:1", "http://127.0.0.1:1")

	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}

	// 1. `n1 cache dir` prints cache directory and rejects extra args.
	dirOut, dirErr, err := executeCmd(cli.Options{}, "cache", "dir")
	if err != nil {
		t.Fatalf("n1 cache dir failed: %v (stderr: %q)", err, dirErr)
	}
	if dirErr != "" {
		t.Errorf("expected empty stderr for cache dir, got %q", dirErr)
	}
	if dirOut != cfg.CacheDir()+"\n" {
		t.Errorf("n1 cache dir = %q, want %q", dirOut, cfg.CacheDir()+"\n")
	}
	if _, _, err := executeCmd(cli.Options{}, "cache", "dir", "extra"); err == nil {
		t.Error("expected n1 cache dir with extra arg to fail")
	}

	// 2. `n1 cache status` on non-existent dirs returns 0 entries / 0 B cleanly (text & JSON).
	emptyStatusText, _, err := executeCmd(cli.Options{}, "cache", "status")
	if err != nil {
		t.Fatalf("n1 cache status (empty) failed: %v", err)
	}
	for _, target := range []string{"metadata", "store", "x", "node-index", "tmp", "Total: 0 B"} {
		if !strings.Contains(emptyStatusText, target) {
			t.Errorf("expected empty cache status text to contain %q; got:\n%s", target, emptyStatusText)
		}
	}
	emptyStatusJSON, _, err := executeCmd(cli.Options{}, "cache", "status", "--json")
	if err != nil {
		t.Fatalf("n1 cache status --json (empty) failed: %v", err)
	}
	var emptyReport cachemgr.StatusReport
	if err := json.Unmarshal([]byte(emptyStatusJSON), &emptyReport); err != nil {
		t.Fatalf("unmarshal empty cache status JSON: %v", err)
	}
	if emptyReport.CacheDir != cfg.CacheDir() || len(emptyReport.Areas) != 5 || emptyReport.TotalBytes != 0 {
		t.Errorf("unexpected empty cache status JSON report: %+v", emptyReport)
	}

	// 3. Populate all 5 cache targets AND all 4 protected locations.
	if err := cfg.EnsureDirs(); err != nil {
		t.Fatalf("EnsureDirs: %v", err)
	}

	writeSized := func(path string, size int) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
		}
		if err := os.WriteFile(path, bytes.Repeat([]byte("a"), size), 0o644); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
	}

	metaFile := filepath.Join(cfg.MetadataCacheDir(), "lodash.json")
	storeFile := filepath.Join(cfg.StoreDir(), "lodash@4.17.21", "index.js")
	xFile := filepath.Join(cfg.XCacheDir(), "tsx@4.0.0", "marker.txt")
	nodeIndexFile := cfg.NodeIndexCacheFile()
	tmpFile := filepath.Join(cfg.TmpDir(), "partial-dl.tmp")

	writeSized(metaFile, 100)
	writeSized(storeFile, 2048)
	writeSized(xFile, 512)
	writeSized(nodeIndexFile, 256)
	writeSized(tmpFile, 64)

	// Protected files that MUST NEVER be touched by `n1 cache clean`.
	protectedToolchain := filepath.Join(cfg.ToolchainsDir(), "node-v22.0.0", "bin", "node")
	protectedGlobal := filepath.Join(cfg.GlobalDir(), "packages.toml")
	protectedBin := filepath.Join(cfg.BinDir(), "n1-sentinel")
	protectedDefaultVer := cfg.DefaultVersionFile()
	writeSized(protectedToolchain, 32)
	writeSized(protectedGlobal, 32)
	writeSized(protectedBin, 32)
	writeSized(protectedDefaultVer, 16)

	// 4. `n1 cache status --json` and text reflect exact populated sizes.
	popStatusText, _, err := executeCmd(cli.Options{}, "cache", "status")
	if err != nil {
		t.Fatalf("n1 cache status (populated) failed: %v", err)
	}
	if !strings.Contains(popStatusText, "Cache root: "+cfg.CacheDir()) || !strings.Contains(popStatusText, "2.0 KiB") {
		t.Errorf("unexpected populated cache status text:\n%s", popStatusText)
	}

	popStatusJSON, _, err := executeCmd(cli.Options{}, "cache", "status", "--json")
	if err != nil {
		t.Fatalf("n1 cache status --json (populated) failed: %v", err)
	}
	var popReport cachemgr.StatusReport
	if err := json.Unmarshal([]byte(popStatusJSON), &popReport); err != nil {
		t.Fatalf("unmarshal populated cache status JSON: %v", err)
	}
	wantTotal := int64(100 + 2048 + 512 + 256 + 64)
	if popReport.TotalBytes != wantTotal {
		t.Errorf("cache status TotalBytes = %d, want %d (report: %+v)", popReport.TotalBytes, wantTotal, popReport)
	}

	// 5. Unknown target returns error without deleting anything.
	_, _, unknownErr := executeCmd(cli.Options{}, "cache", "clean", "toolchains")
	if unknownErr == nil {
		t.Fatal("expected unknown target error for `n1 cache clean toolchains`")
	}
	if !strings.Contains(unknownErr.Error(), "metadata") || !strings.Contains(unknownErr.Error(), "store") {
		t.Errorf("expected unknown target error to list valid targets, got: %v", unknownErr)
	}

	// 6. `--dry-run` deletes nothing.
	dryOut, _, err := executeCmd(cli.Options{}, "cache", "clean", "--dry-run")
	if err != nil {
		t.Fatalf("n1 cache clean --dry-run failed: %v", err)
	}
	if !strings.Contains(dryOut, "Dry run") || !strings.Contains(dryOut, "Would free:") {
		t.Errorf("unexpected cache clean --dry-run output:\n%s", dryOut)
	}
	for _, p := range []string{metaFile, storeFile, xFile, nodeIndexFile, tmpFile} {
		if _, statErr := os.Stat(p); statErr != nil {
			t.Errorf("expected %s to remain untouched after --dry-run: %v", p, statErr)
		}
	}

	// 7. Targeted clean (`metadata tmp`) cleans ONLY metadata and tmp; keeps dirs and other targets intact.
	targetOut, _, err := executeCmd(cli.Options{}, "cache", "clean", "metadata", "tmp")
	if err != nil {
		t.Fatalf("n1 cache clean metadata tmp failed: %v", err)
	}
	if !strings.Contains(targetOut, "Cleaned cache:") || !strings.Contains(targetOut, "Freed:") {
		t.Errorf("unexpected targeted clean output:\n%s", targetOut)
	}
	if _, err := os.Stat(metaFile); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("expected metaFile deleted, stat err: %v", err)
	}
	if _, err := os.Stat(tmpFile); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("expected tmpFile deleted, stat err: %v", err)
	}
	assertDirExists(t, cfg.MetadataCacheDir())
	assertDirExists(t, cfg.TmpDir())
	for _, kept := range []string{storeFile, xFile, nodeIndexFile} {
		if _, statErr := os.Stat(kept); statErr != nil {
			t.Errorf("expected untouched target file %s to still exist: %v", kept, statErr)
		}
	}

	// 8. Full clean (`n1 cache clean`) removes all remaining cache targets while leaving protected dirs untouched!
	fullOut, _, err := executeCmd(cli.Options{}, "cache", "clean")
	if err != nil {
		t.Fatalf("n1 cache clean failed: %v", err)
	}
	if !strings.Contains(fullOut, "Cleaned cache:") {
		t.Errorf("unexpected full clean output:\n%s", fullOut)
	}
	for _, cleaned := range []string{storeFile, xFile, nodeIndexFile} {
		if _, err := os.Stat(cleaned); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("expected %s to be deleted by full cache clean, stat err: %v", cleaned, err)
		}
	}
	for _, prot := range []string{protectedToolchain, protectedGlobal, protectedBin, protectedDefaultVer} {
		if _, statErr := os.Stat(prot); statErr != nil {
			t.Errorf("CRITICAL: protected file %s must NOT be touched by n1 cache clean: %v", prot, statErr)
		}
	}
}

func TestPhase3DoctorCommand(t *testing.T) {
	makeDummyExe := func(t *testing.T) string {
		t.Helper()
		p := filepath.Join(t.TempDir(), shimBinaryName("n1"))
		if err := os.WriteFile(p, []byte("#!/bin/sh\necho n1\n"), 0o755); err != nil {
			t.Fatalf("write dummy n1 exe: %v", err)
		}
		return p
	}

	t.Run("offline healthy exits 0, broken shim/missing dir exits 1, --fix repairs and exits 0, --json works", func(t *testing.T) {
		n1Home := filepath.Join(t.TempDir(), "n1-home-doctor")
		workDir := t.TempDir() // clean non-project dir
		dummyExe := makeDummyExe(t)
		isolateFullCLIEnv(t, n1Home, "http://127.0.0.1:1", "http://127.0.0.1:1")

		cfg, err := config.Load()
		if err != nil {
			t.Fatalf("config.Load: %v", err)
		}
		// Ensure binDir is first on PATH so path check is healthy too.
		t.Setenv("PATH", cfg.BinDir()+string(os.PathListSeparator)+os.Getenv("PATH"))

		// 1. Fresh uninitialized N1_HOME (missing dirs + missing shims) -> exits 1 via ExitCodeError.
		failOut, failErr, err := executeCmd(cli.Options{
			WorkDir:        workDir,
			Version:        "0.3.0",
			ExecutablePath: dummyExe,
		}, "doctor")
		assertExitCodeError(t, err, 1)
		if failErr != "" {
			t.Errorf("expected empty stderr on doctor failure, got %q", failErr)
		}
		if !strings.Contains(failOut, "n1 doctor (v0.3.0)") ||
			!strings.Contains(failOut, "[FAIL]") ||
			!strings.Contains(failOut, "home") ||
			!strings.Contains(failOut, "shims") {
			t.Errorf("unexpected failing doctor output:\n%s", failOut)
		}

		// JSON output on failing state also returns ExitCodeError{Code: 1} and decodes 7 offline checks.
		failJSON, failJSONErr, err := executeCmd(cli.Options{
			WorkDir:        workDir,
			Version:        "0.3.0",
			ExecutablePath: dummyExe,
		}, "doctor", "--json")
		assertExitCodeError(t, err, 1)
		if failJSONErr != "" {
			t.Errorf("expected empty stderr on doctor --json failure, got %q", failJSONErr)
		}
		var failReport doctor.Report
		if err := json.Unmarshal([]byte(failJSON), &failReport); err != nil {
			t.Fatalf("unmarshal doctor --json: %v\nraw:\n%s", err, failJSON)
		}
		if failReport.Version != "0.3.0" || failReport.Home != n1Home || len(failReport.Checks) != 7 || failReport.Fail < 2 {
			t.Errorf("unexpected failing doctor JSON report: %+v", failReport)
		}

		// 2. Seed a broken shim and leftover tmp file, then run `n1 doctor --fix` -> repairs and exits 0.
		if err := os.MkdirAll(cfg.BinDir(), 0o755); err != nil {
			t.Fatalf("mkdir binDir: %v", err)
		}
		if runtime.GOOS != "windows" {
			if err := os.Symlink(filepath.Join(t.TempDir(), "dangling-target"), filepath.Join(cfg.BinDir(), "npm")); err != nil {
				t.Fatalf("create broken npm symlink: %v", err)
			}
		} else {
			if err := os.WriteFile(filepath.Join(cfg.BinDir(), "npm.exe"), []byte("stale-wrong-binary"), 0o755); err != nil {
				t.Fatalf("create broken npm.exe: %v", err)
			}
		}
		if err := os.MkdirAll(cfg.TmpDir(), 0o755); err != nil {
			t.Fatalf("mkdir tmpDir: %v", err)
		}
		leftoverTmp := filepath.Join(cfg.TmpDir(), "stale.tmp")
		if err := os.WriteFile(leftoverTmp, []byte("stale"), 0o644); err != nil {
			t.Fatalf("write leftover tmp: %v", err)
		}

		fixOut, fixErr, err := executeCmd(cli.Options{
			WorkDir:        workDir,
			Version:        "0.3.0",
			ExecutablePath: dummyExe,
		}, "doctor", "--fix")
		if err != nil {
			t.Fatalf("n1 doctor --fix failed: %v (stderr: %q)\nstdout:\n%s", err, fixErr, fixOut)
		}
		if !strings.Contains(fixOut, "[FIXED]") || !strings.Contains(fixOut, "0 fail") {
			t.Errorf("expected [FIXED] and 0 fail in doctor --fix output:\n%s", fixOut)
		}
		assertShimsInstalled(t, cfg.BinDir(), dummyExe)
		if _, statErr := os.Stat(leftoverTmp); !errors.Is(statErr, os.ErrNotExist) {
			t.Errorf("expected leftover tmp file to be removed by --fix, stat err: %v", statErr)
		}

		// 3. Subsequent offline `n1 doctor` is healthy -> exits 0 with 0 fail.
		okOut, okErr, err := executeCmd(cli.Options{
			WorkDir:        workDir,
			Version:        "0.3.0",
			ExecutablePath: dummyExe,
		}, "doctor")
		if err != nil {
			t.Fatalf("healthy n1 doctor failed: %v (stderr: %q)\nstdout:\n%s", err, okErr, okOut)
		}
		if okErr != "" {
			t.Errorf("expected empty stderr on healthy doctor, got %q", okErr)
		}
		if !strings.Contains(okOut, "[OK]") || !strings.Contains(okOut, "0 fail") {
			t.Errorf("unexpected healthy doctor output:\n%s", okOut)
		}
		if strings.Contains(okOut, "online") {
			t.Errorf("offline doctor should not run online check; got:\n%s", okOut)
		}
	})

	t.Run("--online checks mock Node mirror and npm registry, returning 0 on healthy and 1 on failure", func(t *testing.T) {
		var mirrorStatus atomic.Int32
		mirrorStatus.Store(http.StatusOK)
		mirrorSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/index.json" {
				st := int(mirrorStatus.Load())
				w.WriteHeader(st)
				if st == http.StatusOK {
					_, _ = w.Write([]byte(`[]`))
				}
				return
			}
			http.NotFound(w, r)
		}))
		t.Cleanup(mirrorSrv.Close)

		reg := newPhase3MockRegistry(t)
		n1Home := filepath.Join(t.TempDir(), "n1-home-doctor-online")
		workDir := t.TempDir()
		dummyExe := makeDummyExe(t)
		isolateFullCLIEnv(t, n1Home, mirrorSrv.URL, reg.server.URL)

		cfg, err := config.Load()
		if err != nil {
			t.Fatalf("config.Load: %v", err)
		}
		if err := cfg.EnsureDirs(); err != nil {
			t.Fatalf("EnsureDirs: %v", err)
		}
		if _, err := shim.InstallShims(cfg.BinDir(), dummyExe); err != nil {
			t.Fatalf("InstallShims: %v", err)
		}
		t.Setenv("PATH", cfg.BinDir()+string(os.PathListSeparator)+os.Getenv("PATH"))

		// 1. Online healthy -> exits 0, 8 checks, online check is ok.
		onlineJSON, onlineErr, err := executeCmd(cli.Options{
			WorkDir:        workDir,
			Version:        "0.3.0",
			ExecutablePath: dummyExe,
		}, "doctor", "--online", "--json")
		if err != nil {
			t.Fatalf("healthy n1 doctor --online --json failed: %v (stderr: %q)\nstdout:\n%s", err, onlineErr, onlineJSON)
		}
		var okRep doctor.Report
		if err := json.Unmarshal([]byte(onlineJSON), &okRep); err != nil {
			t.Fatalf("unmarshal doctor --online --json: %v", err)
		}
		if len(okRep.Checks) != 8 || okRep.Fail != 0 {
			t.Errorf("expected 8 checks and 0 fail for healthy --online, got: %+v", okRep)
		}
		lastCheck := okRep.Checks[len(okRep.Checks)-1]
		if lastCheck.ID != "online" || lastCheck.Status != doctor.StatusOK {
			t.Errorf("expected online check status ok, got %+v", lastCheck)
		}
		if reg.pingHits.Load() < 1 {
			t.Errorf("expected at least 1 ping hit to mock registry, got %d", reg.pingHits.Load())
		}

		// 2. Registry failure -> exits 1 via ExitCodeError, online check status is fail.
		reg.setPingStatus(http.StatusInternalServerError)
		failOnlineJSON, _, err := executeCmd(cli.Options{
			WorkDir:        workDir,
			Version:        "0.3.0",
			ExecutablePath: dummyExe,
		}, "doctor", "--online", "--json")
		assertExitCodeError(t, err, 1)
		var failRep doctor.Report
		if err := json.Unmarshal([]byte(failOnlineJSON), &failRep); err != nil {
			t.Fatalf("unmarshal failing doctor --online --json: %v", err)
		}
		if failRep.Fail != 1 || failRep.Checks[len(failRep.Checks)-1].ID != "online" || failRep.Checks[len(failRep.Checks)-1].Status != doctor.StatusFail {
			t.Errorf("expected online check fail in report, got: %+v", failRep)
		}

		// 3. Rejects unexpected positional arguments.
		if _, _, argErr := executeCmd(cli.Options{WorkDir: workDir}, "doctor", strconv.Itoa(1)); argErr == nil {
			t.Error("expected n1 doctor with positional arg to fail")
		}
	})
}
