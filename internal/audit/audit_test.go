package audit_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tako-dayo8/n1/internal/audit"
	"github.com/tako-dayo8/n1/internal/config"
	"github.com/tako-dayo8/n1/internal/lockfile"
)

func TestParseSeverity(t *testing.T) {
	t.Parallel()

	valid := []struct {
		input string
		want  audit.Severity
	}{
		{"info", audit.SeverityInfo},
		{"low", audit.SeverityLow},
		{"moderate", audit.SeverityModerate},
		{"high", audit.SeverityHigh},
		{"critical", audit.SeverityCritical},
		{"INFO", audit.SeverityInfo},
		{"Low", audit.SeverityLow},
		{"  MoDeRaTe  ", audit.SeverityModerate},
		{"\tHIGH\n", audit.SeverityHigh},
		{" CRITICAL ", audit.SeverityCritical},
	}

	for _, tc := range valid {
		got, err := audit.ParseSeverity(tc.input)
		if err != nil {
			t.Errorf("ParseSeverity(%q) unexpected error: %v", tc.input, err)
			continue
		}
		if got != tc.want {
			t.Errorf("ParseSeverity(%q) = %q, want %q", tc.input, got, tc.want)
		}
	}

	invalid := []string{"", "   ", "medium", "warn", "warning", "urgent", "none", "severe"}
	for _, raw := range invalid {
		got, err := audit.ParseSeverity(raw)
		if err == nil {
			t.Errorf("ParseSeverity(%q) = %q, expected error", raw, got)
			continue
		}
		if !errors.Is(err, audit.ErrInvalidSeverity) {
			t.Errorf("ParseSeverity(%q) error = %v, want errors.Is(_, ErrInvalidSeverity)", raw, err)
		}
	}
}

func TestParseAuditLevel(t *testing.T) {
	t.Parallel()

	valid := []struct {
		input string
		want  audit.Severity
	}{
		{"low", audit.SeverityLow},
		{"moderate", audit.SeverityModerate},
		{"high", audit.SeverityHigh},
		{"critical", audit.SeverityCritical},
		{"LOW", audit.SeverityLow},
		{" Moderate ", audit.SeverityModerate},
		{"HIGH", audit.SeverityHigh},
		{"  cRiTiCaL\t", audit.SeverityCritical},
	}

	for _, tc := range valid {
		got, err := audit.ParseAuditLevel(tc.input)
		if err != nil {
			t.Errorf("ParseAuditLevel(%q) unexpected error: %v", tc.input, err)
			continue
		}
		if got != tc.want {
			t.Errorf("ParseAuditLevel(%q) = %q, want %q", tc.input, got, tc.want)
		}
	}

	// Spec §4.3: --audit-level only accepts low, moderate, high, critical (not info).
	invalid := []string{"info", "INFO", "", "   ", "medium", "none", "unknown"}
	for _, raw := range invalid {
		got, err := audit.ParseAuditLevel(raw)
		if err == nil {
			t.Errorf("ParseAuditLevel(%q) = %q, expected error", raw, got)
			continue
		}
		if !errors.Is(err, audit.ErrInvalidSeverity) {
			t.Errorf("ParseAuditLevel(%q) error = %v, want errors.Is(_, ErrInvalidSeverity)", raw, err)
		}
	}
}

func TestSeverityMethods(t *testing.T) {
	t.Parallel()

	ordered := []audit.Severity{
		audit.SeverityInfo,
		audit.SeverityLow,
		audit.SeverityModerate,
		audit.SeverityHigh,
		audit.SeverityCritical,
	}

	prevRank := 0
	for _, sev := range ordered {
		if !sev.Valid() {
			t.Errorf("Severity(%q).Valid() = false, want true", sev)
		}
		if sev.String() != string(sev) {
			t.Errorf("Severity(%q).String() = %q, want %q", sev, sev.String(), string(sev))
		}
		r := sev.Rank()
		if r <= prevRank {
			t.Errorf("Severity(%q).Rank() = %d, want > %d", sev, r, prevRank)
		}
		prevRank = r
	}

	for _, bad := range []audit.Severity{"", "medium", "unknown"} {
		if bad.Valid() {
			t.Errorf("Severity(%q).Valid() = true, want false", bad)
		}
		if bad.Rank() != 0 {
			t.Errorf("Severity(%q).Rank() = %d, want 0", bad, bad.Rank())
		}
	}
}

func TestNewClient(t *testing.T) {
	t.Parallel()

	c := audit.NewClient("")
	if c.RegistryURL != config.DefaultRegistry {
		t.Errorf("NewClient(\"\").RegistryURL = %q, want %q", c.RegistryURL, config.DefaultRegistry)
	}
	if c.HTTPClient == nil {
		t.Fatal("NewClient(\"\").HTTPClient is nil")
	}
	if c.HTTPClient.Timeout != audit.DefaultHTTPTimeout {
		t.Errorf("NewClient(\"\").HTTPClient.Timeout = %v, want %v", c.HTTPClient.Timeout, audit.DefaultHTTPTimeout)
	}

	c2 := audit.NewClient("  https://registry.example.test///  ")
	if c2.RegistryURL != "https://registry.example.test" {
		t.Errorf("NewClient trimmed URL = %q, want %q", c2.RegistryURL, "https://registry.example.test")
	}
}

func TestBuildPayload(t *testing.T) {
	t.Parallel()

	if got := audit.BuildPayload(nil); len(got) != 0 {
		t.Fatalf("BuildPayload(nil) = %v, want empty map", got)
	}
	if got := audit.BuildPayload(&lockfile.Lockfile{}); len(got) != 0 {
		t.Fatalf("BuildPayload(empty) = %v, want empty map", got)
	}

	lf := &lockfile.Lockfile{
		Packages: []lockfile.Package{
			{Name: "semver", Version: "10.0.0"},
			{Name: "lodash", Version: "4.17.20"},
			{Name: "semver", Version: "5.7.1"},
			{Name: "semver", Version: "7.5.2"},
			{Name: "semver", Version: "5.7.1"}, // duplicate
			{Name: " lodash ", Version: " 4.17.20 "},
			{Name: "", Version: "1.0.0"},
			{Name: "empty-ver", Version: "   "},
			{Name: "@scope/pkg", Version: "1.0.0-beta.2"},
			{Name: "@scope/pkg", Version: "1.0.0-alpha.1"},
			{Name: "@scope/pkg", Version: "1.0.0"},
			{Name: "nonsemver", Version: "zeta"},
			{Name: "nonsemver", Version: "alpha"},
		},
	}

	got := audit.BuildPayload(lf)
	want := map[string][]string{
		"@scope/pkg": {"1.0.0-alpha.1", "1.0.0-beta.2", "1.0.0"},
		"lodash":     {"4.17.20"},
		"nonsemver":  {"alpha", "zeta"},
		"semver":     {"5.7.1", "7.5.2", "10.0.0"},
	}

	if !reflect.DeepEqual(got, want) {
		t.Errorf("BuildPayload mismatch:\ngot:  %#v\nwant: %#v", got, want)
	}
}

func TestMarshalPayloadDeterminism(t *testing.T) {
	t.Parallel()

	emptyBytes, err := audit.MarshalPayload(map[string][]string{
		"":      {"1.0.0"},
		"blank": {"", "   "},
	})
	if err != nil {
		t.Fatalf("MarshalPayload(empty) error: %v", err)
	}
	if string(emptyBytes) != "{}" {
		t.Errorf("MarshalPayload(empty) = %s, want {}", emptyBytes)
	}

	inputs := []map[string][]string{
		{
			"zeta":       {"2.0.0", "1.0.0", "2.0.0"},
			"lodash":     {"4.17.20"},
			"semver":     {"10.0.0", "5.7.1", "7.5.2", "7.5.2"},
			"@scope/pkg": {"1.2.0", "1.10.0", "1.2.0"},
		},
		{
			"@scope/pkg": {"1.10.0", " 1.2.0 ", ""},
			"semver":     {"7.5.2", "10.0.0", "5.7.1"},
			"lodash":     {"4.17.20", "4.17.20"},
			"zeta":       {"1.0.0", "2.0.0"},
			"   ":        {"9.9.9"},
			"empty":      {},
		},
	}

	wantJSON := `{"@scope/pkg":["1.2.0","1.10.0"],"lodash":["4.17.20"],"semver":["5.7.1","7.5.2","10.0.0"],"zeta":["1.0.0","2.0.0"]}`

	for i, in := range inputs {
		for rep := range 5 {
			got, err := audit.MarshalPayload(in)
			if err != nil {
				t.Fatalf("input[%d] rep %d MarshalPayload error: %v", i, rep, err)
			}
			if string(got) != wantJSON {
				t.Fatalf("input[%d] rep %d MarshalPayload =\n  %s\nwant:\n  %s", i, rep, got, wantJSON)
			}
		}
	}
}

func TestScanSkipsNetworkWhenNoPackages(t *testing.T) {
	t.Parallel()

	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	client := audit.NewClient(srv.URL)

	cases := []struct {
		name      string
		lf        *lockfile.Lockfile
		level     audit.Severity
		wantLevel audit.Severity
	}{
		{
			name:      "nil lockfile default level",
			lf:        nil,
			level:     "",
			wantLevel: audit.DefaultAuditLevel,
		},
		{
			name:      "empty lockfile explicit level",
			lf:        &lockfile.Lockfile{},
			level:     audit.SeverityHigh,
			wantLevel: audit.SeverityHigh,
		},
		{
			name: "only invalid empty entries",
			lf: &lockfile.Lockfile{
				Packages: []lockfile.Package{
					{Name: "", Version: "1.0.0"},
					{Name: "foo", Version: ""},
				},
			},
			level:     audit.SeverityModerate,
			wantLevel: audit.SeverityModerate,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rep, err := client.Scan(context.Background(), tc.lf, tc.level)
			if err != nil {
				t.Fatalf("Scan error: %v", err)
			}
			if rep.PackagesScanned != 0 {
				t.Errorf("PackagesScanned = %d, want 0", rep.PackagesScanned)
			}
			if rep.AuditLevel != tc.wantLevel {
				t.Errorf("AuditLevel = %q, want %q", rep.AuditLevel, tc.wantLevel)
			}
			if rep.Summary.Total != 0 {
				t.Errorf("Summary.Total = %d, want 0", rep.Summary.Total)
			}
			if rep.Findings == nil || len(rep.Findings) != 0 {
				t.Errorf("Findings = %#v, want non-nil empty slice", rep.Findings)
			}
			if rep.ExceedsLevel(audit.SeverityLow) {
				t.Error("ExceedsLevel(low) = true, want false")
			}
		})
	}

	if got := hits.Load(); got != 0 {
		t.Errorf("expected 0 HTTP requests for empty/nil lockfiles, got %d", got)
	}
}

func TestScanValidationErrorsSkipNetwork(t *testing.T) {
	t.Parallel()

	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()

	var nilClient *audit.Client
	if _, err := nilClient.Scan(context.Background(), nil, audit.SeverityLow); err == nil {
		t.Error("nil Client.Scan expected error, got nil")
	}

	client := audit.NewClient(srv.URL)
	lf := &lockfile.Lockfile{
		Packages: []lockfile.Package{{Name: "lodash", Version: "4.17.20"}},
	}
	_, err := client.Scan(context.Background(), lf, audit.Severity("urgent"))
	if !errors.Is(err, audit.ErrInvalidSeverity) {
		t.Errorf("Scan(invalid severity) error = %v, want ErrInvalidSeverity", err)
	}
	if hits.Load() != 0 {
		t.Errorf("expected 0 HTTP requests on invalid severity, got %d", hits.Load())
	}
}

func TestScanBulkAdvisoryHappyPath(t *testing.T) {
	t.Parallel()

	var capturedMethod, capturedPath, capturedContentType, capturedAccept, capturedBody string
	var hits atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		capturedMethod = r.Method
		capturedPath = r.URL.Path
		capturedContentType = r.Header.Get("Content-Type")
		capturedAccept = r.Header.Get("Accept")
		body, _ := io.ReadAll(r.Body)
		capturedBody = string(body)

		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"zeta": [
				{
					"id": 300,
					"url": "https://github.com/advisories/GHSA-300",
					"title": "Low issue in zeta",
					"severity": "low",
					"vulnerable_versions": "<2.1.0"
				},
				{
					"id": 301,
					"url": "https://github.com/advisories/GHSA-301",
					"title": "Info notice in zeta",
					"severity": "info",
					"vulnerable_versions": "*"
				},
				{
					"id": 302,
					"url": "https://github.com/advisories/GHSA-302",
					"title": "Unknown severity falls back to info",
					"severity": "unrecognized",
					"vulnerable_versions": ">= 1.0.0 < 3.0.0"
				}
			],
			"lodash": [
				{
					"id": 100,
					"url": "",
					"title": "",
					"severity": "moderate",
					"vulnerable_versions": "<4.17.21"
				},
				{
					"id": 100,
					"url": "https://github.com/advisories/GHSA-100",
					"title": "Prototype Pollution in lodash",
					"severity": "HIGH",
					"vulnerable_versions": "<4.17.21"
				},
				{
					"id": 105,
					"url": "https://github.com/advisories/GHSA-105",
					"title": "Command Injection in lodash",
					"severity": "high",
					"vulnerable_versions": "<4.17.21"
				}
			],
			"alpha": [
				{
					"id": 50,
					"url": "https://github.com/advisories/GHSA-050",
					"title": "Critical RCE in alpha",
					"severity": "critical",
					"vulnerable_versions": "<1.1.0"
				},
				{
					"id": 200,
					"url": "https://github.com/advisories/GHSA-200",
					"title": "High bug in alpha",
					"severity": "high",
					"vulnerable_versions": "<1.2.0"
				}
			],
			"semver": [
				{
					"id": 400,
					"url": "https://github.com/advisories/GHSA-400",
					"title": "ReDoS in semver",
					"severity": "moderate",
					"vulnerable_versions": "<5.7.2"
				}
			]
		}`))
	}))
	defer srv.Close()

	lf := &lockfile.Lockfile{
		Packages: []lockfile.Package{
			{Name: "zeta", Version: "2.0.0"},
			{Name: "lodash", Version: "4.17.20"},
			{Name: "semver", Version: "7.5.2"},
			{Name: "semver", Version: "5.7.1"},
			{Name: "alpha", Version: "1.0.0"},
			{Name: "clean", Version: "3.0.0"},
			{Name: "lodash", Version: "4.17.20"}, // duplicate lock entry
		},
	}

	// Zero HTTPClient should fall back to defaultHTTPClient cleanly.
	client := &audit.Client{RegistryURL: srv.URL + "/"}
	report, err := client.Scan(context.Background(), lf, audit.SeverityModerate)
	if err != nil {
		t.Fatalf("Scan unexpected error: %v", err)
	}

	if hits.Load() != 1 {
		t.Errorf("expected 1 HTTP request, got %d", hits.Load())
	}
	if capturedMethod != http.MethodPost {
		t.Errorf("method = %q, want POST", capturedMethod)
	}
	if capturedPath != audit.BulkAdvisoryPath {
		t.Errorf("path = %q, want %q", capturedPath, audit.BulkAdvisoryPath)
	}
	if capturedContentType != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", capturedContentType)
	}
	if capturedAccept != "application/json" {
		t.Errorf("Accept = %q, want application/json", capturedAccept)
	}
	wantReqBody := `{"alpha":["1.0.0"],"clean":["3.0.0"],"lodash":["4.17.20"],"semver":["5.7.1","7.5.2"],"zeta":["2.0.0"]}`
	if capturedBody != wantReqBody {
		t.Errorf("request body =\n  %s\nwant:\n  %s", capturedBody, wantReqBody)
	}

	// Unique (package, version) pairs: alpha@1.0.0, clean@3.0.0, lodash@4.17.20, semver@5.7.1, semver@7.5.2, zeta@2.0.0 => 6.
	if report.PackagesScanned != 6 {
		t.Errorf("PackagesScanned = %d, want 6", report.PackagesScanned)
	}
	if report.AuditLevel != audit.SeverityModerate {
		t.Errorf("AuditLevel = %q, want %q", report.AuditLevel, audit.SeverityModerate)
	}

	// Expected deterministic order: Severity desc -> Package asc -> ID asc.
	// Deduplicated (lodash, 100) keeps higher severity (high) and fills Title & URL.
	wantFindings := []audit.Finding{
		{
			ID:                 50,
			Package:            "alpha",
			InstalledVersions:  []string{"1.0.0"},
			Severity:           audit.SeverityCritical,
			Title:              "Critical RCE in alpha",
			URL:                "https://github.com/advisories/GHSA-050",
			VulnerableVersions: "<1.1.0",
		},
		{
			ID:                 200,
			Package:            "alpha",
			InstalledVersions:  []string{"1.0.0"},
			Severity:           audit.SeverityHigh,
			Title:              "High bug in alpha",
			URL:                "https://github.com/advisories/GHSA-200",
			VulnerableVersions: "<1.2.0",
		},
		{
			ID:                 100,
			Package:            "lodash",
			InstalledVersions:  []string{"4.17.20"},
			Severity:           audit.SeverityHigh,
			Title:              "Prototype Pollution in lodash",
			URL:                "https://github.com/advisories/GHSA-100",
			VulnerableVersions: "<4.17.21",
		},
		{
			ID:                 105,
			Package:            "lodash",
			InstalledVersions:  []string{"4.17.20"},
			Severity:           audit.SeverityHigh,
			Title:              "Command Injection in lodash",
			URL:                "https://github.com/advisories/GHSA-105",
			VulnerableVersions: "<4.17.21",
		},
		{
			ID:                 400,
			Package:            "semver",
			InstalledVersions:  []string{"5.7.1"}, // 7.5.2 excluded by <5.7.2
			Severity:           audit.SeverityModerate,
			Title:              "ReDoS in semver",
			URL:                "https://github.com/advisories/GHSA-400",
			VulnerableVersions: "<5.7.2",
		},
		{
			ID:                 300,
			Package:            "zeta",
			InstalledVersions:  []string{"2.0.0"},
			Severity:           audit.SeverityLow,
			Title:              "Low issue in zeta",
			URL:                "https://github.com/advisories/GHSA-300",
			VulnerableVersions: "<2.1.0",
		},
		{
			ID:                 301,
			Package:            "zeta",
			InstalledVersions:  []string{"2.0.0"},
			Severity:           audit.SeverityInfo,
			Title:              "Info notice in zeta",
			URL:                "https://github.com/advisories/GHSA-301",
			VulnerableVersions: "*",
		},
		{
			ID:                 302,
			Package:            "zeta",
			InstalledVersions:  []string{"2.0.0"},
			Severity:           audit.SeverityInfo,
			Title:              "Unknown severity falls back to info",
			URL:                "https://github.com/advisories/GHSA-302",
			VulnerableVersions: ">= 1.0.0 < 3.0.0",
		},
	}

	if !reflect.DeepEqual(report.Findings, wantFindings) {
		t.Fatalf("Findings mismatch:\ngot:  %#v\nwant: %#v", report.Findings, wantFindings)
	}

	wantSummary := audit.Summary{
		Info:     2,
		Low:      1,
		Moderate: 1,
		High:     3,
		Critical: 1,
		Total:    8,
	}
	if report.Summary != wantSummary {
		t.Errorf("Summary = %+v, want %+v", report.Summary, wantSummary)
	}

	// ExceedsLevel across all severities (since critical is present, all valid levels return true).
	for _, lvl := range []audit.Severity{
		audit.SeverityInfo,
		audit.SeverityLow,
		audit.SeverityModerate,
		audit.SeverityHigh,
		audit.SeverityCritical,
		"", // falls back to report.AuditLevel (moderate)
	} {
		if !report.ExceedsLevel(lvl) {
			t.Errorf("report.ExceedsLevel(%q) = false, want true", lvl)
		}
	}
	if report.ExceedsLevel(audit.Severity("invalid")) {
		t.Error("report.ExceedsLevel(invalid) = true, want false")
	}

	// AvoidRanges extraction: unique & lexicographically sorted per package.
	wantAvoid := map[string][]string{
		"alpha":  {"<1.1.0", "<1.2.0"},
		"lodash": {"<4.17.21"},
		"semver": {"<5.7.2"},
		"zeta":   {"*", "<2.1.0", ">= 1.0.0 < 3.0.0"},
	}
	if gotAvoid := report.AvoidRanges(); !reflect.DeepEqual(gotAvoid, wantAvoid) {
		t.Errorf("AvoidRanges mismatch:\ngot:  %#v\nwant: %#v", gotAvoid, wantAvoid)
	}
}

func TestScanEmptyAdvisoriesResponse(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()

	client := audit.NewClient(srv.URL)
	lf := &lockfile.Lockfile{
		Packages: []lockfile.Package{
			{Name: "lodash", Version: "4.17.21"},
			{Name: "semver", Version: "7.6.0"},
		},
	}

	rep, err := client.Scan(context.Background(), lf, "")
	if err != nil {
		t.Fatalf("Scan error: %v", err)
	}
	if rep.PackagesScanned != 2 {
		t.Errorf("PackagesScanned = %d, want 2", rep.PackagesScanned)
	}
	if rep.AuditLevel != audit.DefaultAuditLevel {
		t.Errorf("AuditLevel = %q, want %q", rep.AuditLevel, audit.DefaultAuditLevel)
	}
	if rep.Summary.Total != 0 {
		t.Errorf("Summary = %+v, want all zeros", rep.Summary)
	}
	if rep.Findings == nil || len(rep.Findings) != 0 {
		t.Errorf("Findings = %#v, want non-nil empty slice", rep.Findings)
	}
	if rep.ExceedsLevel(audit.SeverityLow) {
		t.Error("ExceedsLevel(low) = true, want false")
	}
}

func TestScanDeduplicationMergesVersionsAndHandlesEdgeRanges(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"multi": [
				{
					"id": 900,
					"url": "https://github.com/advisories/GHSA-900",
					"title": "Multi-range advisory",
					"severity": "high",
					"vulnerable_versions": ">=2.0.0 <2.5.0"
				},
				{
					"id": 900,
					"url": "https://github.com/advisories/GHSA-900",
					"title": "Multi-range advisory",
					"severity": "high",
					"vulnerable_versions": "<1.5.0"
				},
				{
					"id": 901,
					"title": "Unparseable range falls back to all installed",
					"severity": "low",
					"vulnerable_versions": ">>>invalid<<<"
				},
				{
					"id": 902,
					"title": "Non-matching range falls back to all installed",
					"severity": "info",
					"vulnerable_versions": "<0.1.0"
				}
			],
			"extra-uninstalled": [
				{
					"id": 903,
					"title": "Uninstalled package advisory",
					"severity": "low",
					"vulnerable_versions": "<1.0.0"
				}
			],
			"   ": [
				{
					"id": 904,
					"title": "Blank package name ignored",
					"severity": "critical"
				}
			]
		}`))
	}))
	defer srv.Close()

	lf := &lockfile.Lockfile{
		Packages: []lockfile.Package{
			{Name: "multi", Version: "1.2.0"},
			{Name: "multi", Version: "2.3.0"},
			{Name: "multi", Version: "3.0.0"},
		},
	}

	rep, err := audit.NewClient(srv.URL).Scan(context.Background(), lf, audit.SeverityLow)
	if err != nil {
		t.Fatalf("Scan error: %v", err)
	}
	if len(rep.Findings) != 4 {
		t.Fatalf("len(Findings) = %d, want 4: %+v", len(rep.Findings), rep.Findings)
	}

	// Finding 0: (multi, 900) merged versions 1.2.0 & 2.3.0 (excluding 3.0.0), sorted ascending.
	if f := rep.Findings[0]; f.ID != 900 || !reflect.DeepEqual(f.InstalledVersions, []string{"1.2.0", "2.3.0"}) {
		t.Errorf("Findings[0] = %+v, want ID=900 InstalledVersions=[1.2.0 2.3.0]", f)
	}
	// Extra uninstalled package has empty InstalledVersions slice.
	if f := rep.Findings[1]; f.Package != "extra-uninstalled" || len(f.InstalledVersions) != 0 {
		t.Errorf("Findings[1] = %+v, want extra-uninstalled with empty InstalledVersions", f)
	}
	// Unparseable range falls back to all 3 installed versions.
	if f := rep.Findings[2]; f.ID != 901 || !reflect.DeepEqual(f.InstalledVersions, []string{"1.2.0", "2.3.0", "3.0.0"}) {
		t.Errorf("Findings[2] = %+v, want ID=901 with all installed versions", f)
	}
	// Non-matching range falls back to all 3 installed versions.
	if f := rep.Findings[3]; f.ID != 902 || !reflect.DeepEqual(f.InstalledVersions, []string{"1.2.0", "2.3.0", "3.0.0"}) {
		t.Errorf("Findings[3] = %+v, want ID=902 with all installed versions", f)
	}
}

func TestExceedsLevelMatrix(t *testing.T) {
	t.Parallel()

	levels := []audit.Severity{
		audit.SeverityInfo,
		audit.SeverityLow,
		audit.SeverityModerate,
		audit.SeverityHigh,
		audit.SeverityCritical,
	}

	for _, findingSev := range levels {
		rep := audit.Report{
			Findings: []audit.Finding{{ID: 1, Package: "pkg", Severity: findingSev}},
			Summary:  audit.Summarize([]audit.Finding{{ID: 1, Package: "pkg", Severity: findingSev}}),
		}
		summaryOnly := audit.Report{
			Summary: rep.Summary,
		}

		for _, threshold := range levels {
			want := findingSev.Rank() >= threshold.Rank()
			if got := rep.ExceedsLevel(threshold); got != want {
				t.Errorf("finding=%s threshold=%s: ExceedsLevel = %v, want %v", findingSev, threshold, got, want)
			}
			if got := summaryOnly.ExceedsLevel(threshold); got != want {
				t.Errorf("summaryOnly finding=%s threshold=%s: ExceedsLevel = %v, want %v", findingSev, threshold, got, want)
			}
		}
	}

	// Fallback behavior when level is empty: uses Report.AuditLevel, then DefaultAuditLevel (low).
	infoOnly := audit.Report{
		Findings: []audit.Finding{{ID: 1, Package: "pkg", Severity: audit.SeverityInfo}},
	}
	if infoOnly.ExceedsLevel("") {
		t.Error("info-only report with empty AuditLevel should not exceed default (low)")
	}
	infoOnly.AuditLevel = audit.SeverityInfo
	if !infoOnly.ExceedsLevel("") {
		t.Error("info-only report with AuditLevel=info should exceed empty level fallback")
	}

	moderateOnly := audit.Report{
		AuditLevel: audit.SeverityHigh,
		Findings:   []audit.Finding{{ID: 1, Package: "pkg", Severity: audit.SeverityModerate}},
	}
	if moderateOnly.ExceedsLevel("") {
		t.Error("moderate-only report with AuditLevel=high should not exceed empty level fallback")
	}
	if !moderateOnly.ExceedsLevel(audit.SeverityLow) {
		t.Error("moderate-only report should exceed explicit low threshold")
	}
}

func TestSortFindingsAndAvoidRangesStandalone(t *testing.T) {
	t.Parallel()

	findings := []audit.Finding{
		{ID: 20, Package: "b", Severity: audit.SeverityHigh, VulnerableVersions: "<2.0.0"},
		{ID: 10, Package: "b", Severity: audit.SeverityHigh, VulnerableVersions: "<1.0.0"},
		{ID: 30, Package: "a", Severity: audit.SeverityHigh, VulnerableVersions: "<2.0.0"},
		{ID: 5, Package: "z", Severity: audit.SeverityCritical, VulnerableVersions: " <1.0.0 "},
		{ID: 1, Package: "a", Severity: audit.SeverityLow, VulnerableVersions: "<2.0.0"}, // duplicate range on a
		{ID: 2, Package: "", Severity: audit.SeverityInfo, VulnerableVersions: "<1.0.0"},
		{ID: 3, Package: "empty-range", Severity: audit.SeverityInfo, VulnerableVersions: "   "},
	}

	audit.SortFindings(findings)
	wantOrder := []struct {
		sev audit.Severity
		pkg string
		id  int
	}{
		{audit.SeverityCritical, "z", 5},
		{audit.SeverityHigh, "a", 30},
		{audit.SeverityHigh, "b", 10},
		{audit.SeverityHigh, "b", 20},
		{audit.SeverityLow, "a", 1},
		{audit.SeverityInfo, "", 2},
		{audit.SeverityInfo, "empty-range", 3},
	}

	for i, w := range wantOrder {
		f := findings[i]
		if f.Severity != w.sev || f.Package != w.pkg || f.ID != w.id {
			t.Errorf("findings[%d] = (%s, %q, %d), want (%s, %q, %d)",
				i, f.Severity, f.Package, f.ID, w.sev, w.pkg, w.id)
		}
	}

	avoid := audit.AvoidRanges(findings)
	wantAvoid := map[string][]string{
		"a": {"<2.0.0"},
		"b": {"<1.0.0", "<2.0.0"},
		"z": {"<1.0.0"},
	}
	if !reflect.DeepEqual(avoid, wantAvoid) {
		t.Errorf("AvoidRanges = %#v, want %#v", avoid, wantAvoid)
	}

	if empty := audit.AvoidRanges(nil); len(empty) != 0 {
		t.Errorf("AvoidRanges(nil) = %#v, want empty map", empty)
	}
}

func TestScanUnsupportedEndpoints(t *testing.T) {
	t.Parallel()

	statuses := []int{
		http.StatusNotFound,
		http.StatusMethodNotAllowed,
		http.StatusNotImplemented,
	}

	lf := &lockfile.Lockfile{
		Packages: []lockfile.Package{{Name: "lodash", Version: "4.17.20"}},
	}

	for _, code := range statuses {
		t.Run(http.StatusText(code), func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.Error(w, "not supported", code)
			}))
			defer srv.Close()

			client := audit.NewClient(srv.URL)
			_, err := client.Scan(context.Background(), lf, audit.SeverityLow)
			if err == nil {
				t.Fatalf("HTTP %d: expected error, got nil", code)
			}
			if !errors.Is(err, audit.ErrUnsupportedEndpoint) {
				t.Errorf("HTTP %d: error = %v, want errors.Is(_, ErrUnsupportedEndpoint)", code, err)
			}
			wantURL := srv.URL + audit.BulkAdvisoryPath
			if !strings.Contains(err.Error(), wantURL) {
				t.Errorf("HTTP %d: error %q does not include endpoint URL %q", code, err.Error(), wantURL)
			}
		})
	}
}

func TestScanHTTPErrors(t *testing.T) {
	t.Parallel()

	lf := &lockfile.Lockfile{
		Packages: []lockfile.Package{{Name: "lodash", Version: "4.17.20"}},
	}

	for _, code := range []int{http.StatusInternalServerError, http.StatusBadGateway, http.StatusForbidden} {
		t.Run(http.StatusText(code), func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.Error(w, "upstream failure", code)
			}))
			defer srv.Close()

			client := audit.NewClient(srv.URL)
			_, err := client.Scan(context.Background(), lf, audit.SeverityLow)
			if err == nil {
				t.Fatalf("HTTP %d: expected error, got nil", code)
			}
			if errors.Is(err, audit.ErrUnsupportedEndpoint) {
				t.Errorf("HTTP %d: should not wrap ErrUnsupportedEndpoint: %v", code, err)
			}
			if !strings.Contains(err.Error(), http.StatusText(code)) {
				t.Errorf("HTTP %d: error %q should mention status %q", code, err.Error(), http.StatusText(code))
			}
		})
	}
}

func TestScanInvalidJSONResponses(t *testing.T) {
	t.Parallel()

	lf := &lockfile.Lockfile{
		Packages: []lockfile.Package{{Name: "lodash", Version: "4.17.20"}},
	}

	cases := []struct {
		name string
		body string
	}{
		{"empty body", ""},
		{"whitespace only", "   \n\t  "},
		{"truncated json", `{"lodash": [`},
		{"json array", `[]`},
		{"json string", `"ok"`},
		{"json number", `42`},
		{"wrong value type", `{"lodash": "not-an-array"}`},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()

			client := audit.NewClient(srv.URL)
			_, err := client.Scan(context.Background(), lf, audit.SeverityLow)
			if err == nil {
				t.Fatalf("body %q: expected error, got nil", tc.body)
			}
		})
	}
}

func TestScanContextCancellationAndTimeout(t *testing.T) {
	t.Parallel()

	lf := &lockfile.Lockfile{
		Packages: []lockfile.Package{{Name: "lodash", Version: "4.17.20"}},
	}

	t.Run("canceled context", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`{}`))
		}))
		defer srv.Close()

		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		client := audit.NewClient(srv.URL)
		_, err := client.Scan(ctx, lf, audit.SeverityLow)
		if !errors.Is(err, context.Canceled) {
			t.Errorf("canceled Scan error = %v, want context.Canceled", err)
		}
	})

	t.Run("timeout", func(t *testing.T) {
		done := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-done:
			case <-r.Context().Done():
			}
		}))
		defer func() {
			close(done)
			srv.Close()
		}()

		client := audit.NewClient(srv.URL)
		client.HTTPClient = &http.Client{Timeout: 50 * time.Millisecond}

		_, err := client.Scan(context.Background(), lf, audit.SeverityLow)
		if err == nil {
			t.Fatal("timed-out Scan expected error, got nil")
		}
	})
}

func TestFormatReportText(t *testing.T) {
	t.Parallel()

	if err := audit.FormatReportText(nil, audit.Report{}); err == nil {
		t.Error("FormatReportText(nil, ...) expected error, got nil")
	}

	t.Run("zero packages scanned", func(t *testing.T) {
		var buf bytes.Buffer
		err := audit.FormatReportText(&buf, audit.Report{PackagesScanned: 0})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got, want := buf.String(), "0 vulnerabilities found.\n"; got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	})

	t.Run("one package scanned zero vulns", func(t *testing.T) {
		var buf bytes.Buffer
		err := audit.FormatReportText(&buf, audit.Report{PackagesScanned: 1})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got, want := buf.String(), "No vulnerabilities found across 1 package.\n"; got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	})

	t.Run("many packages scanned zero vulns", func(t *testing.T) {
		var buf bytes.Buffer
		err := audit.FormatReportText(&buf, audit.Report{PackagesScanned: 42})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got, want := buf.String(), "No vulnerabilities found across 42 packages.\n"; got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	})

	t.Run("single finding matches spec format", func(t *testing.T) {
		rep := audit.Report{
			PackagesScanned: 42,
			AuditLevel:      audit.SeverityLow,
			Findings: []audit.Finding{
				{
					ID:                 1095452,
					Package:            "lodash",
					InstalledVersions:  []string{"4.17.20"},
					Severity:           audit.SeverityHigh,
					Title:              "Prototype Pollution in lodash",
					VulnerableVersions: "<4.17.21",
					URL:                "https://github.com/advisories/GHSA-xxxx-xxxx-xxxx",
				},
			},
			// Intentionally leave Summary zero to verify effectiveSummary computation.
		}

		var buf bytes.Buffer
		if err := audit.FormatReportText(&buf, rep); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		want := strings.Join([]string{
			"HIGH      lodash (4.17.20)",
			"          Prototype Pollution in lodash",
			"          Vulnerable: <4.17.21",
			"          More info:  https://github.com/advisories/GHSA-xxxx-xxxx-xxxx",
			"",
			"Found 1 vulnerability (0 critical, 1 high, 0 moderate, 0 low) across 42 packages.",
			`Run "n1 audit --fix" to fix vulnerabilities within allowed ranges, or "n1 audit --fix --force" to allow major upgrades.`,
			"",
		}, "\n")

		if got := buf.String(); got != want {
			t.Errorf("FormatReportText mismatch:\ngot:\n%s\nwant:\n%s", got, want)
		}
	})

	t.Run("multiple findings including info severity", func(t *testing.T) {
		findings := []audit.Finding{
			{
				ID:                 1,
				Package:            "semver",
				InstalledVersions:  []string{"5.7.1", "7.5.2"},
				Severity:           audit.SeverityCritical,
				Title:              "Critical issue",
				VulnerableVersions: "<7.5.3",
			},
			{
				ID:       2,
				Package:  "notice-pkg",
				Severity: audit.SeverityInfo,
				Title:    "Informational notice",
			},
		}
		rep := audit.Report{
			PackagesScanned: 5,
			AuditLevel:      audit.SeverityLow,
			Summary:         audit.Summarize(findings),
			Findings:        findings,
		}

		var buf bytes.Buffer
		if err := audit.FormatReportText(&buf, rep); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		out := buf.String()
		for _, wantSub := range []string{
			"CRITICAL  semver (5.7.1, 7.5.2)",
			"INFO      notice-pkg",
			"Found 2 vulnerabilities (1 critical, 0 high, 0 moderate, 0 low, 1 info) across 5 packages.",
		} {
			if !strings.Contains(out, wantSub) {
				t.Errorf("output missing %q:\n%s", wantSub, out)
			}
		}
	})
}

func TestFormatReportJSON(t *testing.T) {
	t.Parallel()

	if err := audit.FormatReportJSON(nil, audit.Report{}); err == nil {
		t.Error("FormatReportJSON(nil, ...) expected error, got nil")
	}

	t.Run("zero vulns encodes empty findings array", func(t *testing.T) {
		var buf bytes.Buffer
		err := audit.FormatReportJSON(&buf, audit.Report{
			PackagesScanned: 3,
			AuditLevel:      audit.SeverityLow,
			Findings:        nil,
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		raw := buf.String()
		if !strings.Contains(raw, `"findings": []`) {
			t.Errorf("expected empty findings array in JSON, got:\n%s", raw)
		}

		var decoded audit.Report
		if err := json.Unmarshal(buf.Bytes(), &decoded); err != nil {
			t.Fatalf("invalid JSON: %v", err)
		}
		if decoded.PackagesScanned != 3 || decoded.AuditLevel != audit.SeverityLow || len(decoded.Findings) != 0 {
			t.Errorf("decoded mismatch: %+v", decoded)
		}
	})

	t.Run("vulns preserve angle brackets without HTML escaping", func(t *testing.T) {
		orig := audit.Report{
			PackagesScanned: 10,
			AuditLevel:      audit.SeverityModerate,
			Findings: []audit.Finding{
				{
					ID:                 1095452,
					Package:            "lodash",
					InstalledVersions:  []string{"4.17.20"},
					Severity:           audit.SeverityHigh,
					Title:              "Prototype Pollution in lodash",
					URL:                "https://github.com/advisories/GHSA-1234",
					VulnerableVersions: "<4.17.21",
				},
			},
		}
		orig.Summary = audit.Summarize(orig.Findings)

		var buf bytes.Buffer
		if err := audit.FormatReportJSON(&buf, orig); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		raw := buf.String()
		if !strings.Contains(raw, `"vulnerable_versions": "<4.17.21"`) {
			t.Errorf("expected unescaped <4.17.21 in JSON, got:\n%s", raw)
		}

		var decoded audit.Report
		if err := json.Unmarshal(buf.Bytes(), &decoded); err != nil {
			t.Fatalf("invalid JSON: %v", err)
		}
		if !reflect.DeepEqual(decoded, orig) {
			t.Errorf("round-trip mismatch:\ngot:  %#v\nwant: %#v", decoded, orig)
		}
	})
}

func TestFormatFixReportText(t *testing.T) {
	t.Parallel()

	if err := audit.FormatFixReportText(nil, audit.AuditFixReport{}); err == nil {
		t.Error("FormatFixReportText(nil, ...) expected error, got nil")
	}

	t.Run("zero vulns delegates to report format", func(t *testing.T) {
		var buf bytes.Buffer
		err := audit.FormatFixReportText(&buf, audit.AuditFixReport{
			Before: audit.Report{PackagesScanned: 12},
			After:  audit.Report{PackagesScanned: 12},
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got, want := buf.String(), "No vulnerabilities found across 12 packages.\n"; got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	})

	t.Run("fix resolves all vulnerabilities", func(t *testing.T) {
		beforeFinding := audit.Finding{
			ID: 1, Package: "lodash", InstalledVersions: []string{"4.17.20"}, Severity: audit.SeverityHigh,
		}
		rep := audit.AuditFixReport{
			Changes: []audit.AuditFixChange{
				{Package: "lodash", From: "4.17.20", To: "4.17.21", Direct: true},
			},
			Before: audit.Report{
				PackagesScanned: 10,
				Summary:         audit.Summarize([]audit.Finding{beforeFinding}),
				Findings:        []audit.Finding{beforeFinding},
			},
			After: audit.Report{
				PackagesScanned: 10,
			},
		}

		var buf bytes.Buffer
		if err := audit.FormatFixReportText(&buf, rep); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		want := strings.Join([]string{
			"Fixed 1 vulnerability by updating 1 package:",
			"  lodash  4.17.20 -> 4.17.21",
			"",
			"Remaining vulnerabilities: 0 (was 1).",
			"",
		}, "\n")
		if got := buf.String(); got != want {
			t.Errorf("mismatch:\ngot:\n%s\nwant:\n%s", got, want)
		}
	})

	t.Run("dry-run with planned fix and remaining major upgrade", func(t *testing.T) {
		remaining := audit.Finding{
			ID: 2, Package: "foo", InstalledVersions: []string{"1.2.0"}, Severity: audit.SeverityHigh,
		}
		beforeFindings := []audit.Finding{
			{ID: 1, Package: "lodash", InstalledVersions: []string{"4.17.20"}, Severity: audit.SeverityModerate},
			remaining,
		}
		rep := audit.AuditFixReport{
			DryRun: true,
			Changes: []audit.AuditFixChange{
				{Package: "lodash", From: "4.17.20", To: "4.17.21", Direct: true},
			},
			Before: audit.Report{
				PackagesScanned: 15,
				Summary:         audit.Summarize(beforeFindings),
				Findings:        beforeFindings,
			},
			After: audit.Report{
				PackagesScanned: 15,
				Summary:         audit.Summarize([]audit.Finding{remaining}),
				Findings:        []audit.Finding{remaining},
			},
		}

		var buf bytes.Buffer
		if err := audit.FormatFixReportText(&buf, rep); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		out := buf.String()
		for _, wantSub := range []string{
			"[dry-run] Would fix 1 vulnerability by updating 1 package:",
			"lodash  4.17.20 -> 4.17.21",
			"Remaining vulnerabilities: 1 (0 critical, 1 high, 0 moderate, 0 low).",
			`HIGH  foo (1.2.0) — requires major upgrade; run "n1 audit --fix --force" or update manually.`,
		} {
			if !strings.Contains(out, wantSub) {
				t.Errorf("output missing %q:\n%s", wantSub, out)
			}
		}
	})

	t.Run("dry-run no fixes available", func(t *testing.T) {
		finding := audit.Finding{
			ID: 2, Package: "foo", InstalledVersions: []string{"1.2.0"}, Severity: audit.SeverityHigh,
		}
		rep := audit.AuditFixReport{
			DryRun: true,
			Before: audit.Report{PackagesScanned: 5, Findings: []audit.Finding{finding}},
			After:  audit.Report{PackagesScanned: 5, Findings: []audit.Finding{finding}},
		}

		var buf bytes.Buffer
		if err := audit.FormatFixReportText(&buf, rep); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		out := buf.String()
		if !strings.Contains(out, "[dry-run] No automatic fixes available.") {
			t.Errorf("expected dry-run no-fix message, got:\n%s", out)
		}
	})

	t.Run("force with manifest range updates and unfixable transitive vuln", func(t *testing.T) {
		unfixable := audit.Finding{
			ID: 99, Package: "deep-dep", InstalledVersions: []string{"0.9.0"}, Severity: audit.SeverityCritical,
		}
		beforeFindings := []audit.Finding{
			{ID: 10, Package: "vite", InstalledVersions: []string{"5.4.10"}, Severity: audit.SeverityHigh},
			{ID: 11, Package: "other", InstalledVersions: []string{"1.0.0"}, Severity: audit.SeverityModerate},
			unfixable,
		}
		rep := audit.AuditFixReport{
			Force:           true,
			ManifestChanged: true,
			Changes: []audit.AuditFixChange{
				{
					Package:     "vite",
					From:        "5.4.10",
					To:          "6.0.3",
					Direct:      true,
					MajorChange: true,
					OldRange:    "^5.4.0",
					NewRange:    "^6.0.3",
				},
				{
					Package:     "other",
					From:        "1.0.0",
					To:          "2.0.0",
					Direct:      true,
					MajorChange: true,
				},
			},
			Unfixable: []audit.Finding{unfixable},
			Before: audit.Report{
				PackagesScanned: 20,
				Summary:         audit.Summarize(beforeFindings),
				Findings:        beforeFindings,
			},
			After: audit.Report{
				PackagesScanned: 20,
				// Leave Findings empty to verify Unfixable fallback rendering.
			},
		}

		var buf bytes.Buffer
		if err := audit.FormatFixReportText(&buf, rep); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		out := buf.String()
		for _, wantSub := range []string{
			"Fixed 2 vulnerabilities by updating 2 packages:",
			"vite   5.4.10 -> 6.0.3 (package.json: ^5.4.0 -> ^6.0.3)",
			"other  1.0.0 -> 2.0.0 (major)",
			"Remaining vulnerabilities: 1 (1 critical, 0 high, 0 moderate, 0 low).",
			"CRITICAL  deep-dep (0.9.0) — requires manual update (cannot be resolved automatically within dependency constraints).",
		} {
			if !strings.Contains(out, wantSub) {
				t.Errorf("output missing %q:\n%s", wantSub, out)
			}
		}
	})

	t.Run("no automatic fixes available non-dry-run", func(t *testing.T) {
		finding := audit.Finding{
			ID: 5, Package: "stuck", InstalledVersions: []string{"1.0.0"}, Severity: audit.SeverityLow,
		}
		rep := audit.AuditFixReport{
			Before: audit.Report{PackagesScanned: 3, Findings: []audit.Finding{finding}},
			After:  audit.Report{PackagesScanned: 3, Findings: []audit.Finding{finding}},
		}
		var buf bytes.Buffer
		if err := audit.FormatFixReportText(&buf, rep); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !strings.Contains(buf.String(), "No vulnerabilities could be fixed automatically.") {
			t.Errorf("expected non-dry-run no-fix message, got:\n%s", buf.String())
		}
	})

	t.Run("changes present with zero net fixed count (dry-run and real)", func(t *testing.T) {
		finding := audit.Finding{
			ID: 5, Package: "pkg", InstalledVersions: []string{"1.0.1"}, Severity: audit.SeverityModerate,
		}
		base := audit.AuditFixReport{
			Changes: []audit.AuditFixChange{
				{Package: "pkg", From: "1.0.0", To: "1.0.1", Direct: true},
			},
			Before: audit.Report{PackagesScanned: 2, Findings: []audit.Finding{finding}},
			After:  audit.Report{PackagesScanned: 2, Findings: []audit.Finding{finding}},
		}

		var buf bytes.Buffer
		if err := audit.FormatFixReportText(&buf, base); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !strings.Contains(buf.String(), "Updated 1 package:") {
			t.Errorf("expected 'Updated 1 package:' header, got:\n%s", buf.String())
		}

		dry := base
		dry.DryRun = true
		buf.Reset()
		if err := audit.FormatFixReportText(&buf, dry); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !strings.Contains(buf.String(), "[dry-run] Would update 1 package:") {
			t.Errorf("expected '[dry-run] Would update 1 package:' header, got:\n%s", buf.String())
		}
	})
}

func TestFormatFixReportJSON(t *testing.T) {
	t.Parallel()

	if err := audit.FormatFixReportJSON(nil, audit.AuditFixReport{}); err == nil {
		t.Error("FormatFixReportJSON(nil, ...) expected error, got nil")
	}

	t.Run("nil slices serialize as empty arrays and omit empty unfixable", func(t *testing.T) {
		var buf bytes.Buffer
		if err := audit.FormatFixReportJSON(&buf, audit.AuditFixReport{DryRun: true}); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		raw := buf.String()
		if !strings.Contains(raw, `"changes": []`) {
			t.Errorf("expected empty changes array:\n%s", raw)
		}
		if strings.Contains(raw, `"unfixable"`) {
			t.Errorf("expected unfixable to be omitted when empty:\n%s", raw)
		}
		if strings.Contains(raw, `"findings": null`) {
			t.Errorf("expected findings never serialized as null:\n%s", raw)
		}
	})

	t.Run("full fix report round-trip", func(t *testing.T) {
		unfixable := audit.Finding{
			ID:                 77,
			Package:            "transitive",
			InstalledVersions:  []string{"1.0.0"},
			Severity:           audit.SeverityHigh,
			Title:              "Unfixable vuln",
			URL:                "https://github.com/advisories/GHSA-77",
			VulnerableVersions: "<2.0.0",
		}
		orig := audit.AuditFixReport{
			DryRun:          false,
			Force:           true,
			ManifestChanged: true,
			Changes: []audit.AuditFixChange{
				{
					Package:     "vite",
					From:        "5.4.10",
					To:          "6.0.3",
					Direct:      true,
					MajorChange: true,
					OldRange:    "^5.4.0",
					NewRange:    "^6.0.3",
				},
			},
			Unfixable: []audit.Finding{unfixable},
			Before: audit.Report{
				PackagesScanned: 10,
				AuditLevel:      audit.SeverityLow,
				Summary:         audit.Summary{High: 1, Total: 1},
				Findings:        []audit.Finding{unfixable},
			},
			After: audit.Report{
				PackagesScanned: 10,
				AuditLevel:      audit.SeverityLow,
				Summary:         audit.Summary{High: 1, Total: 1},
				Findings:        []audit.Finding{unfixable},
			},
		}

		var buf bytes.Buffer
		if err := audit.FormatFixReportJSON(&buf, orig); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !strings.Contains(buf.String(), `"<2.0.0"`) {
			t.Errorf("expected unescaped <2.0.0 in JSON:\n%s", buf.String())
		}

		var decoded audit.AuditFixReport
		if err := json.Unmarshal(buf.Bytes(), &decoded); err != nil {
			t.Fatalf("invalid JSON: %v", err)
		}
		if !reflect.DeepEqual(decoded, orig) {
			t.Errorf("round-trip mismatch:\ngot:  %#v\nwant: %#v", decoded, orig)
		}
	})
}
