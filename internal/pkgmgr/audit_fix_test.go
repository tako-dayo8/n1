package pkgmgr_test

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/tako-dayo8/n1/internal/audit"
	"github.com/tako-dayo8/n1/internal/lockfile"
	"github.com/tako-dayo8/n1/internal/pkgmgr"
	"github.com/tako-dayo8/n1/internal/project"
)

func TestManagerAuditFixMissingLockfile(t *testing.T) {
	reg := newMockNPMRegistry(t, nil)
	cfg := isolateEnv(t, reg.server.URL)
	mgr := pkgmgr.NewManager(cfg)

	projDir := createProject(t, "audit-no-lock", map[string]string{"lodash": "^4.17.0"}, nil)

	_, err := mgr.AuditFix(context.Background(), projDir, pkgmgr.AuditFixOptions{})
	if err == nil {
		t.Fatal("expected AuditFix without n1.lock to fail, got nil")
	}
	if !errors.Is(err, lockfile.ErrNotFound) {
		t.Errorf("expected lockfile.ErrNotFound, got: %v", err)
	}
	if !strings.Contains(err.Error(), "n1 install") {
		t.Errorf("expected error to mention \"n1 install\", got: %q", err.Error())
	}
}

func TestManagerAuditFixZeroVulnsNoOp(t *testing.T) {
	reg := newMockNPMRegistry(t, map[string]mockPkgEntry{
		"safe-pkg": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {Version: "1.0.0"},
			},
		},
	})
	reg.setAuditHandler(func(payload map[string][]string) (int, map[string][]mockAdvisory) {
		return http.StatusOK, map[string][]mockAdvisory{}
	})

	cfg := isolateEnv(t, reg.server.URL)
	mgr := pkgmgr.NewManager(cfg)

	projDir := createProject(t, "audit-zero-vulns", map[string]string{"safe-pkg": "^1.0.0"}, nil)
	if _, err := mgr.Install(context.Background(), projDir, false); err != nil {
		t.Fatalf("Install failed: %v", err)
	}

	pkgPath := filepath.Join(projDir, project.PackageJSONFile)
	lockPath := filepath.Join(projDir, lockfile.LockfileName)
	origPkg, _ := os.ReadFile(pkgPath)
	origLock, _ := os.ReadFile(lockPath)

	reg.resetCounts()
	report, err := mgr.AuditFix(context.Background(), projDir, pkgmgr.AuditFixOptions{
		AuditLevel: audit.SeverityLow,
	})
	if err != nil {
		t.Fatalf("AuditFix failed: %v", err)
	}
	if report.ManifestChanged {
		t.Error("expected ManifestChanged=false for 0-vuln no-op")
	}
	if len(report.Changes) != 0 {
		t.Errorf("expected 0 Changes, got %+v", report.Changes)
	}
	if len(report.Unfixable) != 0 {
		t.Errorf("expected 0 Unfixable, got %+v", report.Unfixable)
	}
	if report.Before.Summary.Total != 0 || report.After.Summary.Total != 0 {
		t.Errorf("expected 0 vulns before & after, got before=%d after=%d", report.Before.Summary.Total, report.After.Summary.Total)
	}
	if got := reg.auditHits.Load(); got != 1 {
		t.Errorf("expected exactly 1 audit scan for 0-vuln no-op, got %d", got)
	}
	if got := reg.metaHits.Load(); got != 0 {
		t.Errorf("expected 0 metadata fetches for 0-vuln no-op, got %d", got)
	}

	afterPkg, _ := os.ReadFile(pkgPath)
	afterLock, _ := os.ReadFile(lockPath)
	if string(afterPkg) != string(origPkg) || string(afterLock) != string(origLock) {
		t.Error("0-vuln AuditFix modified package.json or n1.lock")
	}
}

func TestManagerAuditFixStepASafeInRangeDirectAndIndirect(t *testing.T) {
	// Initial registry state before safe patch versions are published.
	reg := newMockNPMRegistry(t, map[string]mockPkgEntry{
		"lodash": {
			DistTags: map[string]string{"latest": "4.17.20"},
			Versions: map[string]mockVersionSpec{
				"4.17.20": {Version: "4.17.20"},
			},
		},
		"parent-p1": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {
					Version:      "1.0.0",
					Dependencies: map[string]string{"child-p1": "^1.0.0"},
				},
			},
		},
		"child-p1": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {Version: "1.0.0"},
			},
		},
		"parent-p2": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {
					Version:      "1.0.0",
					Dependencies: map[string]string{"child-p2": "1.0.0"},
				},
			},
		},
		"child-p2": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {Version: "1.0.0"},
			},
		},
		"unrelated": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {Version: "1.0.0"},
			},
		},
	})

	cfg := isolateEnv(t, reg.server.URL)
	mgr := pkgmgr.NewManager(cfg)

	projDir := createProject(t, "audit-step-a", map[string]string{
		"lodash":    "^4.17.0",
		"parent-p1": "^1.0.0",
		"parent-p2": "^1.0.0",
		"unrelated": "^1.0.0",
	}, nil)
	if _, err := mgr.Install(context.Background(), projDir, false); err != nil {
		t.Fatalf("initial Install failed: %v", err)
	}

	pkgPath := filepath.Join(projDir, project.PackageJSONFile)
	origPkgBytes, _ := os.ReadFile(pkgPath)

	// Publish fixed versions plus an unrelated newer version that should stay pinned.
	reg.setPackage("lodash", mockPkgEntry{
		DistTags: map[string]string{"latest": "4.17.21"},
		Versions: map[string]mockVersionSpec{
			"4.17.20": {Version: "4.17.20"},
			"4.17.21": {Version: "4.17.21"},
		},
	})
	reg.setPackage("parent-p1", mockPkgEntry{
		DistTags: map[string]string{"latest": "1.5.0"},
		Versions: map[string]mockVersionSpec{
			"1.0.0": {
				Version:      "1.0.0",
				Dependencies: map[string]string{"child-p1": "^1.0.0"},
			},
			"1.5.0": {
				Version:      "1.5.0",
				Dependencies: map[string]string{"child-p1": "^1.0.0"},
			},
		},
	})
	reg.setPackage("child-p1", mockPkgEntry{
		DistTags: map[string]string{"latest": "1.0.2"},
		Versions: map[string]mockVersionSpec{
			"1.0.0": {Version: "1.0.0"},
			"1.0.2": {Version: "1.0.2"},
		},
	})
	reg.setPackage("parent-p2", mockPkgEntry{
		DistTags: map[string]string{"latest": "1.1.0"},
		Versions: map[string]mockVersionSpec{
			"1.0.0": {
				Version:      "1.0.0",
				Dependencies: map[string]string{"child-p2": "1.0.0"},
			},
			"1.1.0": {
				Version:      "1.1.0",
				Dependencies: map[string]string{"child-p2": "^1.1.0"},
			},
		},
	})
	reg.setPackage("child-p2", mockPkgEntry{
		DistTags: map[string]string{"latest": "1.1.0"},
		Versions: map[string]mockVersionSpec{
			"1.0.0": {Version: "1.0.0"},
			"1.1.0": {Version: "1.1.0"},
		},
	})
	reg.setPackage("unrelated", mockPkgEntry{
		DistTags: map[string]string{"latest": "1.9.0"},
		Versions: map[string]mockVersionSpec{
			"1.0.0": {Version: "1.0.0"},
			"1.9.0": {Version: "1.9.0"},
		},
	})

	reg.setAuditHandler(func(payload map[string][]string) (int, map[string][]mockAdvisory) {
		resp := make(map[string][]mockAdvisory)
		if slices.Contains(payload["lodash"], "4.17.20") {
			resp["lodash"] = []mockAdvisory{{
				ID:                 101,
				Title:              "Prototype Pollution in lodash",
				Severity:           "high",
				URL:                "https://advisories.example/101",
				VulnerableVersions: "<4.17.21",
			}}
		}
		if slices.Contains(payload["child-p1"], "1.0.0") {
			resp["child-p1"] = []mockAdvisory{{
				ID:                 102,
				Title:              "ReDoS in child-p1",
				Severity:           "moderate",
				URL:                "https://advisories.example/102",
				VulnerableVersions: "<1.0.2",
			}}
		}
		if slices.Contains(payload["child-p2"], "1.0.0") {
			resp["child-p2"] = []mockAdvisory{{
				ID:                 103,
				Title:              "XSS in child-p2",
				Severity:           "critical",
				URL:                "https://advisories.example/103",
				VulnerableVersions: "<1.1.0",
			}}
		}
		return http.StatusOK, resp
	})

	reg.resetCounts()
	report, err := mgr.AuditFix(context.Background(), projDir, pkgmgr.AuditFixOptions{
		Force:      false,
		DryRun:     false,
		AuditLevel: audit.SeverityLow,
	})
	if err != nil {
		t.Fatalf("AuditFix Step A failed: %v", err)
	}
	if report.DryRun || report.Force || report.ManifestChanged {
		t.Errorf("unexpected flags: dryRun=%v force=%v manifestChanged=%v", report.DryRun, report.Force, report.ManifestChanged)
	}
	if report.Before.Summary.Total != 3 {
		t.Errorf("Before.Summary.Total = %d, want 3", report.Before.Summary.Total)
	}
	if report.After.Summary.Total != 0 {
		t.Errorf("After.Summary.Total = %d, want 0 (findings=%+v)", report.After.Summary.Total, report.After.Findings)
	}
	if len(report.Unfixable) != 0 {
		t.Errorf("expected 0 unfixable findings, got %+v", report.Unfixable)
	}
	if got := reg.auditHits.Load(); got != 2 {
		t.Errorf("expected 2 audit calls (initial + final re-scan), got %d", got)
	}

	// package.json must remain byte-for-byte untouched in Step A.
	afterPkgBytes, _ := os.ReadFile(pkgPath)
	if string(afterPkgBytes) != string(origPkgBytes) {
		t.Errorf("Step A modified package.json:\n%s", afterPkgBytes)
	}

	nm := filepath.Join(projDir, "node_modules")
	wantVersions := map[string]string{
		"lodash":    "4.17.21",
		"parent-p1": "1.0.0", // pinned; child-p1 fixed in Pass 1 without bumping parent-p1
		"child-p1":  "1.0.2",
		"parent-p2": "1.1.0", // bumped in Pass 2 to pull safe child-p2@1.1.0
		"child-p2":  "1.1.0",
		"unrelated": "1.0.0", // pinned; unaffected package must not churn
	}
	for name, wantVer := range wantVersions {
		if got := readInstalledPkgVersion(t, filepath.Join(nm, name)); got != wantVer {
			t.Errorf("node_modules/%s = %q, want %q", name, got, wantVer)
		}
	}

	lf, err := lockfile.Read(projDir)
	if err != nil {
		t.Fatalf("lockfile.Read: %v", err)
	}
	if lf.Root.Resolved["lodash"] != "4.17.21" || lf.Root.Resolved["parent-p2"] != "1.1.0" || lf.Root.Resolved["unrelated"] != "1.0.0" {
		t.Errorf("unexpected n1.lock root.resolved: %v", lf.Root.Resolved)
	}
}

func TestManagerAuditFixUnfixableInRangePreservesCurrentWithoutChurn(t *testing.T) {
	reg := newMockNPMRegistry(t, map[string]mockPkgEntry{
		"vuln-lib": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {Version: "1.0.0"},
			},
		},
	})

	cfg := isolateEnv(t, reg.server.URL)
	mgr := pkgmgr.NewManager(cfg)

	projDir := createProject(t, "audit-no-churn", map[string]string{"vuln-lib": "^1.0.0"}, nil)
	if _, err := mgr.Install(context.Background(), projDir, false); err != nil {
		t.Fatalf("initial Install failed: %v", err)
	}

	pkgPath := filepath.Join(projDir, project.PackageJSONFile)
	lockPath := filepath.Join(projDir, lockfile.LockfileName)
	origPkg, _ := os.ReadFile(pkgPath)
	origLock, _ := os.ReadFile(lockPath)

	// Publish 1.2.0 (still vulnerable!) and 2.0.0 (safe, but major / out-of-range).
	reg.setPackage("vuln-lib", mockPkgEntry{
		DistTags: map[string]string{"latest": "2.0.0"},
		Versions: map[string]mockVersionSpec{
			"1.0.0": {Version: "1.0.0"},
			"1.2.0": {Version: "1.2.0"},
			"2.0.0": {Version: "2.0.0"},
		},
	})
	reg.setAuditHandler(func(payload map[string][]string) (int, map[string][]mockAdvisory) {
		resp := make(map[string][]mockAdvisory)
		for _, v := range payload["vuln-lib"] {
			if strings.HasPrefix(v, "1.") {
				resp["vuln-lib"] = []mockAdvisory{{
					ID:                 201,
					Title:              "Major-only fix in vuln-lib",
					Severity:           "high",
					URL:                "https://advisories.example/201",
					VulnerableVersions: "<2.0.0",
				}}
				break
			}
		}
		return http.StatusOK, resp
	})

	reg.resetCounts()
	report, err := mgr.AuditFix(context.Background(), projDir, pkgmgr.AuditFixOptions{
		Force:      false,
		DryRun:     false,
		AuditLevel: audit.SeverityLow,
	})
	if err != nil {
		t.Fatalf("AuditFix failed: %v", err)
	}
	if len(report.Changes) != 0 {
		t.Errorf("expected 0 changes (must not churn 1.0.0 -> 1.2.0), got %+v", report.Changes)
	}
	if report.ManifestChanged {
		t.Error("expected ManifestChanged=false")
	}
	if len(report.Unfixable) != 1 || report.Unfixable[0].Package != "vuln-lib" {
		t.Errorf("expected vuln-lib in Unfixable, got %+v", report.Unfixable)
	}
	if report.After.Summary.Total != 1 {
		t.Errorf("After.Summary.Total = %d, want 1", report.After.Summary.Total)
	}
	if got := readInstalledPkgVersion(t, filepath.Join(projDir, "node_modules", "vuln-lib")); got != "1.0.0" {
		t.Errorf("vuln-lib should remain at 1.0.0, got %q", got)
	}

	afterPkg, _ := os.ReadFile(pkgPath)
	afterLock, _ := os.ReadFile(lockPath)
	if string(afterPkg) != string(origPkg) || string(afterLock) != string(origLock) {
		t.Error("unfixable in-range AuditFix mutated package.json or n1.lock")
	}
}

func TestManagerAuditFixStepBForceMajorUpgradeRevertsUnhelpfulParentAndReportsUnfixable(t *testing.T) {
	reg := newMockNPMRegistry(t, map[string]mockPkgEntry{
		"direct-vuln": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {Version: "1.0.0"},
			},
		},
		"good-parent": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {
					Version:      "1.0.0",
					Dependencies: map[string]string{"good-leaf": "1.0.0"},
				},
			},
		},
		"good-leaf": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {Version: "1.0.0"},
			},
		},
		"bad-parent": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {
					Version:      "1.0.0",
					Dependencies: map[string]string{"stuck-leaf": "1.0.0"},
				},
			},
		},
		"stuck-leaf": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {Version: "1.0.0"},
			},
		},
		"pinned-safe": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {Version: "1.0.0"},
			},
		},
	})

	cfg := isolateEnv(t, reg.server.URL)
	mgr := pkgmgr.NewManager(cfg)

	projDir := createProject(t, "audit-step-b-force", map[string]string{
		"direct-vuln": "~1.0.0",
		"good-parent": "^1.0.0",
		"bad-parent":  "^1.0.0",
		"pinned-safe": "^1.0.0",
	}, nil)
	if _, err := mgr.Install(context.Background(), projDir, false); err != nil {
		t.Fatalf("initial Install failed: %v", err)
	}

	// Publish major versions:
	// - direct-vuln@2.1.0 is safe (fixes direct-vuln)
	// - good-parent@2.0.0 pulls good-leaf@2.0.0 (fixes good-leaf)
	// - bad-parent@2.0.0 STILL pins stuck-leaf@1.0.0 (unhelpful -> must be reverted!)
	// - pinned-safe@2.0.0 must stay untouched at 1.0.0
	reg.setPackage("direct-vuln", mockPkgEntry{
		DistTags: map[string]string{"latest": "2.1.0"},
		Versions: map[string]mockVersionSpec{
			"1.0.0": {Version: "1.0.0"},
			"2.1.0": {Version: "2.1.0"},
		},
	})
	reg.setPackage("good-parent", mockPkgEntry{
		DistTags: map[string]string{"latest": "2.0.0"},
		Versions: map[string]mockVersionSpec{
			"1.0.0": {
				Version:      "1.0.0",
				Dependencies: map[string]string{"good-leaf": "1.0.0"},
			},
			"2.0.0": {
				Version:      "2.0.0",
				Dependencies: map[string]string{"good-leaf": "^2.0.0"},
			},
		},
	})
	reg.setPackage("good-leaf", mockPkgEntry{
		DistTags: map[string]string{"latest": "2.0.0"},
		Versions: map[string]mockVersionSpec{
			"1.0.0": {Version: "1.0.0"},
			"2.0.0": {Version: "2.0.0"},
		},
	})
	reg.setPackage("bad-parent", mockPkgEntry{
		DistTags: map[string]string{"latest": "2.0.0"},
		Versions: map[string]mockVersionSpec{
			"1.0.0": {
				Version:      "1.0.0",
				Dependencies: map[string]string{"stuck-leaf": "1.0.0"},
			},
			"2.0.0": {
				Version:      "2.0.0",
				Dependencies: map[string]string{"stuck-leaf": "1.0.0"},
			},
		},
	})
	reg.setPackage("pinned-safe", mockPkgEntry{
		DistTags: map[string]string{"latest": "2.0.0"},
		Versions: map[string]mockVersionSpec{
			"1.0.0": {Version: "1.0.0"},
			"2.0.0": {Version: "2.0.0"},
		},
	})

	reg.setAuditHandler(func(payload map[string][]string) (int, map[string][]mockAdvisory) {
		resp := make(map[string][]mockAdvisory)
		if slices.Contains(payload["direct-vuln"], "1.0.0") {
			resp["direct-vuln"] = []mockAdvisory{{
				ID:                 301,
				Title:              "Direct major vuln",
				Severity:           "critical",
				URL:                "https://advisories.example/301",
				VulnerableVersions: "<2.0.0",
			}}
		}
		if slices.Contains(payload["good-leaf"], "1.0.0") {
			resp["good-leaf"] = []mockAdvisory{{
				ID:                 302,
				Title:              "Fixable indirect vuln",
				Severity:           "high",
				URL:                "https://advisories.example/302",
				VulnerableVersions: "<2.0.0",
			}}
		}
		if slices.Contains(payload["stuck-leaf"], "1.0.0") {
			resp["stuck-leaf"] = []mockAdvisory{{
				ID:                 303,
				Title:              "Unfixable indirect vuln",
				Severity:           "high",
				URL:                "https://advisories.example/303",
				VulnerableVersions: "<2.0.0",
			}}
		}
		return http.StatusOK, resp
	})

	reg.resetCounts()
	report, err := mgr.AuditFix(context.Background(), projDir, pkgmgr.AuditFixOptions{
		Force:      true,
		DryRun:     false,
		AuditLevel: audit.SeverityLow,
	})
	if err != nil {
		t.Fatalf("AuditFix(--force) failed: %v", err)
	}
	if !report.Force || report.DryRun || !report.ManifestChanged {
		t.Errorf("unexpected flags: force=%v dryRun=%v manifestChanged=%v", report.Force, report.DryRun, report.ManifestChanged)
	}
	if report.Before.Summary.Total != 3 {
		t.Errorf("Before.Summary.Total = %d, want 3", report.Before.Summary.Total)
	}
	if report.After.Summary.Total != 1 {
		t.Errorf("After.Summary.Total = %d, want 1 (stuck-leaf only), findings=%+v", report.After.Summary.Total, report.After.Findings)
	}
	if len(report.Unfixable) != 1 || report.Unfixable[0].Package != "stuck-leaf" {
		t.Errorf("Unfixable = %+v, want [stuck-leaf]", report.Unfixable)
	}
	if got := reg.auditHits.Load(); got != 2 {
		t.Errorf("expected 2 audit scans (initial + post-apply re-scan), got %d", got)
	}

	// Verify package.json ranges: direct-vuln (~2.1.0), good-parent (^2.0.0), bad-parent reverted (^1.0.0), pinned-safe (^1.0.0).
	pkgAfter, err := project.ReadPackageJSON(projDir)
	if err != nil {
		t.Fatalf("ReadPackageJSON: %v", err)
	}
	if pkgAfter.Dependencies["direct-vuln"] != "~2.1.0" {
		t.Errorf("direct-vuln range = %q, want ~2.1.0 (~ preserved)", pkgAfter.Dependencies["direct-vuln"])
	}
	if pkgAfter.Dependencies["good-parent"] != "^2.0.0" {
		t.Errorf("good-parent range = %q, want ^2.0.0", pkgAfter.Dependencies["good-parent"])
	}
	if pkgAfter.Dependencies["bad-parent"] != "^1.0.0" {
		t.Errorf("unhelpful bad-parent should be reverted to ^1.0.0, got %q", pkgAfter.Dependencies["bad-parent"])
	}
	if pkgAfter.Dependencies["pinned-safe"] != "^1.0.0" {
		t.Errorf("pinned-safe should stay ^1.0.0, got %q", pkgAfter.Dependencies["pinned-safe"])
	}

	// Verify node_modules matches.
	nm := filepath.Join(projDir, "node_modules")
	wantNM := map[string]string{
		"direct-vuln": "2.1.0",
		"good-parent": "2.0.0",
		"good-leaf":   "2.0.0",
		"bad-parent":  "1.0.0",
		"stuck-leaf":  "1.0.0",
		"pinned-safe": "1.0.0",
	}
	for name, wantVer := range wantNM {
		if got := readInstalledPkgVersion(t, filepath.Join(nm, name)); got != wantVer {
			t.Errorf("node_modules/%s = %q, want %q", name, got, wantVer)
		}
	}

	changeByPkg := make(map[string]audit.AuditFixChange, len(report.Changes))
	for _, ch := range report.Changes {
		changeByPkg[ch.Package] = ch
	}
	if _, hasBad := changeByPkg["bad-parent"]; hasBad {
		t.Errorf("reverted bad-parent must not be listed in Changes: %+v", report.Changes)
	}
	if ch, ok := changeByPkg["direct-vuln"]; !ok || !ch.Direct || !ch.MajorChange || ch.OldRange != "~1.0.0" || ch.NewRange != "~2.1.0" {
		t.Errorf("unexpected direct-vuln change: %+v", ch)
	}
	if ch, ok := changeByPkg["good-parent"]; !ok || !ch.Direct || !ch.MajorChange || ch.OldRange != "^1.0.0" || ch.NewRange != "^2.0.0" {
		t.Errorf("unexpected good-parent change: %+v", ch)
	}

	// Re-running AuditFix(--force) when only stuck-leaf remains must be a complete no-op and revert bad-parent.
	pkgBeforeSecond, _ := os.ReadFile(filepath.Join(projDir, project.PackageJSONFile))
	lockBeforeSecond, _ := os.ReadFile(filepath.Join(projDir, lockfile.LockfileName))
	secondReport, err := mgr.AuditFix(context.Background(), projDir, pkgmgr.AuditFixOptions{
		Force:      true,
		DryRun:     false,
		AuditLevel: audit.SeverityLow,
	})
	if err != nil {
		t.Fatalf("second AuditFix(--force) failed: %v", err)
	}
	if secondReport.ManifestChanged || len(secondReport.Changes) != 0 {
		t.Errorf("expected no-op when only unhelpful parent remains, got manifestChanged=%v changes=%+v",
			secondReport.ManifestChanged, secondReport.Changes)
	}
	if len(secondReport.Unfixable) != 1 || secondReport.Unfixable[0].Package != "stuck-leaf" {
		t.Errorf("expected stuck-leaf in Unfixable on second run, got %+v", secondReport.Unfixable)
	}
	pkgAfterSecond, _ := os.ReadFile(filepath.Join(projDir, project.PackageJSONFile))
	lockAfterSecond, _ := os.ReadFile(filepath.Join(projDir, lockfile.LockfileName))
	if string(pkgAfterSecond) != string(pkgBeforeSecond) || string(lockAfterSecond) != string(lockBeforeSecond) {
		t.Error("no-op --force run unexpectedly mutated disk files")
	}
}

func TestManagerAuditFixDryRunZeroDiskMutationWithCandidateRescan(t *testing.T) {
	reg := newMockNPMRegistry(t, map[string]mockPkgEntry{
		"inrange-pkg": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {Version: "1.0.0"},
			},
		},
		"major-pkg": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {Version: "1.0.0"},
			},
		},
	})

	cfg := isolateEnv(t, reg.server.URL)
	mgr := pkgmgr.NewManager(cfg)

	projDir := createProject(t, "audit-dry-run", map[string]string{
		"inrange-pkg": "^1.0.0",
		"major-pkg":   "^1.0.0",
	}, nil)
	if _, err := mgr.Install(context.Background(), projDir, false); err != nil {
		t.Fatalf("initial Install failed: %v", err)
	}

	pkgPath := filepath.Join(projDir, project.PackageJSONFile)
	lockPath := filepath.Join(projDir, lockfile.LockfileName)
	origPkg, _ := os.ReadFile(pkgPath)
	origLock, _ := os.ReadFile(lockPath)

	reg.setPackage("inrange-pkg", mockPkgEntry{
		DistTags: map[string]string{"latest": "1.0.5"},
		Versions: map[string]mockVersionSpec{
			"1.0.0": {Version: "1.0.0"},
			"1.0.5": {Version: "1.0.5"},
		},
	})
	reg.setPackage("major-pkg", mockPkgEntry{
		DistTags: map[string]string{"latest": "2.0.0"},
		Versions: map[string]mockVersionSpec{
			"1.0.0": {Version: "1.0.0"},
			"2.0.0": {Version: "2.0.0"},
		},
	})
	reg.setAuditHandler(func(payload map[string][]string) (int, map[string][]mockAdvisory) {
		resp := make(map[string][]mockAdvisory)
		if slices.Contains(payload["inrange-pkg"], "1.0.0") {
			resp["inrange-pkg"] = []mockAdvisory{{
				ID:                 401,
				Title:              "In-range vuln",
				Severity:           "moderate",
				URL:                "https://advisories.example/401",
				VulnerableVersions: "<1.0.5",
			}}
		}
		if slices.Contains(payload["major-pkg"], "1.0.0") {
			resp["major-pkg"] = []mockAdvisory{{
				ID:                 402,
				Title:              "Major vuln",
				Severity:           "high",
				URL:                "https://advisories.example/402",
				VulnerableVersions: "<2.0.0",
			}}
		}
		return http.StatusOK, resp
	})

	// 1. Dry-run without --force: plans inrange-pkg fix only, re-scans candidate lockfile, zero disk writes.
	reg.resetCounts()
	dryA, err := mgr.AuditFix(context.Background(), projDir, pkgmgr.AuditFixOptions{
		Force:      false,
		DryRun:     true,
		AuditLevel: audit.SeverityLow,
	})
	if err != nil {
		t.Fatalf("AuditFix(--dry-run) failed: %v", err)
	}
	if !dryA.DryRun || dryA.Force || dryA.ManifestChanged {
		t.Errorf("unexpected dryA flags: dryRun=%v force=%v manifestChanged=%v", dryA.DryRun, dryA.Force, dryA.ManifestChanged)
	}
	if len(dryA.Changes) != 1 || dryA.Changes[0].Package != "inrange-pkg" || dryA.Changes[0].To != "1.0.5" {
		t.Errorf("unexpected dryA changes: %+v", dryA.Changes)
	}
	if dryA.Before.Summary.Total != 2 || dryA.After.Summary.Total != 1 {
		t.Errorf("dryA summary: before=%d after=%d, want 2 -> 1", dryA.Before.Summary.Total, dryA.After.Summary.Total)
	}
	if len(dryA.Unfixable) != 1 || dryA.Unfixable[0].Package != "major-pkg" {
		t.Errorf("dryA Unfixable = %+v, want [major-pkg]", dryA.Unfixable)
	}
	if got := reg.auditHits.Load(); got != 2 {
		t.Errorf("dryA auditHits = %d, want 2 (initial + candidate re-scan)", got)
	}
	if payloads := reg.getAuditPayloads(); len(payloads) != 2 || !slices.Contains(payloads[1]["inrange-pkg"], "1.0.5") {
		t.Errorf("expected second audit payload to contain candidate inrange-pkg@1.0.5, got %+v", payloads)
	}
	if got := reg.tarballHits.Load(); got != 0 {
		t.Errorf("dry-run must not download tarballs, got %d hits", got)
	}

	// Verify zero disk mutation after dryA.
	if b, _ := os.ReadFile(pkgPath); string(b) != string(origPkg) {
		t.Error("dry-run (Step A) mutated package.json")
	}
	if b, _ := os.ReadFile(lockPath); string(b) != string(origLock) {
		t.Error("dry-run (Step A) mutated n1.lock")
	}
	if got := readInstalledPkgVersion(t, filepath.Join(projDir, "node_modules", "inrange-pkg")); got != "1.0.0" {
		t.Errorf("dry-run (Step A) mutated node_modules/inrange-pkg to %q", got)
	}

	// 2. Dry-run WITH --force: plans both fixes (ManifestChanged=true), re-scans candidate lockfile -> 0 vulns, still zero disk mutation!
	reg.resetCounts()
	dryB, err := mgr.AuditFix(context.Background(), projDir, pkgmgr.AuditFixOptions{
		Force:      true,
		DryRun:     true,
		AuditLevel: audit.SeverityLow,
	})
	if err != nil {
		t.Fatalf("AuditFix(--force --dry-run) failed: %v", err)
	}
	if !dryB.DryRun || !dryB.Force || !dryB.ManifestChanged {
		t.Errorf("unexpected dryB flags: dryRun=%v force=%v manifestChanged=%v", dryB.DryRun, dryB.Force, dryB.ManifestChanged)
	}
	if len(dryB.Changes) != 2 {
		t.Errorf("dryB Changes len = %d, want 2: %+v", len(dryB.Changes), dryB.Changes)
	}
	if dryB.Before.Summary.Total != 2 || dryB.After.Summary.Total != 0 || len(dryB.Unfixable) != 0 {
		t.Errorf("dryB after candidate rescan: before=%d after=%d unfixable=%+v", dryB.Before.Summary.Total, dryB.After.Summary.Total, dryB.Unfixable)
	}
	if payloads := reg.getAuditPayloads(); len(payloads) != 2 || !slices.Contains(payloads[1]["major-pkg"], "2.0.0") {
		t.Errorf("expected second dryB audit payload to contain candidate major-pkg@2.0.0, got %+v", payloads)
	}
	if got := reg.tarballHits.Load(); got != 0 {
		t.Errorf("dry-run --force must not download tarballs, got %d hits", got)
	}
	if b, _ := os.ReadFile(pkgPath); string(b) != string(origPkg) {
		t.Error("dry-run --force mutated package.json")
	}
	if b, _ := os.ReadFile(lockPath); string(b) != string(origLock) {
		t.Error("dry-run --force mutated n1.lock")
	}
	if got := readInstalledPkgVersion(t, filepath.Join(projDir, "node_modules", "major-pkg")); got != "1.0.0" {
		t.Errorf("dry-run --force mutated node_modules/major-pkg to %q", got)
	}
}

func TestManagerAuditFixFinalRescanReportsAdvisoryOnUpgradedVersion(t *testing.T) {
	reg := newMockNPMRegistry(t, map[string]mockPkgEntry{
		"shifting-pkg": {
			DistTags: map[string]string{"latest": "1.0.0"},
			Versions: map[string]mockVersionSpec{
				"1.0.0": {Version: "1.0.0"},
			},
		},
	})

	cfg := isolateEnv(t, reg.server.URL)
	mgr := pkgmgr.NewManager(cfg)

	projDir := createProject(t, "audit-rescan-app", map[string]string{"shifting-pkg": "^1.0.0"}, nil)
	if _, err := mgr.Install(context.Background(), projDir, false); err != nil {
		t.Fatalf("Install failed: %v", err)
	}

	reg.setPackage("shifting-pkg", mockPkgEntry{
		DistTags: map[string]string{"latest": "1.1.0"},
		Versions: map[string]mockVersionSpec{
			"1.0.0": {Version: "1.0.0"},
			"1.1.0": {Version: "1.1.0"},
		},
	})

	// Initial scan reports advisory #501 on 1.0.0 (<1.1.0); post-apply re-scan discovers advisory #502 on 1.1.0!
	reg.setAuditHandler(func(payload map[string][]string) (int, map[string][]mockAdvisory) {
		resp := make(map[string][]mockAdvisory)
		if slices.Contains(payload["shifting-pkg"], "1.0.0") {
			resp["shifting-pkg"] = []mockAdvisory{{
				ID:                 501,
				Title:              "Old advisory on 1.0.0",
				Severity:           "high",
				URL:                "https://advisories.example/501",
				VulnerableVersions: "<1.1.0",
			}}
		}
		if slices.Contains(payload["shifting-pkg"], "1.1.0") {
			resp["shifting-pkg"] = []mockAdvisory{{
				ID:                 502,
				Title:              "New advisory on 1.1.0",
				Severity:           "low",
				URL:                "https://advisories.example/502",
				VulnerableVersions: ">=1.1.0 <1.2.0",
			}}
		}
		return http.StatusOK, resp
	})

	reg.resetCounts()
	report, err := mgr.AuditFix(context.Background(), projDir, pkgmgr.AuditFixOptions{
		Force:      false,
		DryRun:     false,
		AuditLevel: audit.SeverityLow,
	})
	if err != nil {
		t.Fatalf("AuditFix failed: %v", err)
	}
	if got := reg.auditHits.Load(); got != 2 {
		t.Fatalf("expected 2 audit scans (before + after apply), got %d", got)
	}
	payloads := reg.getAuditPayloads()
	if !slices.Contains(payloads[0]["shifting-pkg"], "1.0.0") || !slices.Contains(payloads[1]["shifting-pkg"], "1.1.0") {
		t.Errorf("unexpected audit payloads: before=%v after=%v", payloads[0], payloads[1])
	}
	if len(report.Before.Findings) != 1 || report.Before.Findings[0].ID != 501 {
		t.Errorf("Before.Findings = %+v, want advisory #501", report.Before.Findings)
	}
	if len(report.After.Findings) != 1 || report.After.Findings[0].ID != 502 {
		t.Errorf("After.Findings = %+v, want advisory #502 from post-apply re-scan", report.After.Findings)
	}
	if len(report.Unfixable) != 1 || report.Unfixable[0].ID != 502 {
		t.Errorf("Unfixable = %+v, want advisory #502", report.Unfixable)
	}
}
