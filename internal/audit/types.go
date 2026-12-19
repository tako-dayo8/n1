package audit

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// Severity represents the severity level of a security advisory.
type Severity string

const (
	SeverityInfo     Severity = "info"
	SeverityLow      Severity = "low"
	SeverityModerate Severity = "moderate"
	SeverityHigh     Severity = "high"
	SeverityCritical Severity = "critical"

	// DefaultAuditLevel is the default minimum severity threshold that causes
	// an audit to report a failing exit status.
	DefaultAuditLevel Severity = SeverityLow
)

var (
	// ErrInvalidSeverity indicates that a severity or audit-level string is not recognized.
	ErrInvalidSeverity = errors.New("invalid audit severity")

	// ErrUnsupportedEndpoint indicates that the configured registry does not
	// implement the npm bulk security advisories endpoint.
	ErrUnsupportedEndpoint = errors.New("registry does not support bulk security audit endpoint")
)

// ParseSeverity parses a case-insensitive severity string into a canonical Severity.
// Accepted values are info, low, moderate, high, and critical.
func ParseSeverity(raw string) (Severity, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case string(SeverityInfo):
		return SeverityInfo, nil
	case string(SeverityLow):
		return SeverityLow, nil
	case string(SeverityModerate):
		return SeverityModerate, nil
	case string(SeverityHigh):
		return SeverityHigh, nil
	case string(SeverityCritical):
		return SeverityCritical, nil
	default:
		return "", fmt.Errorf("%w: %q (valid values: info, low, moderate, high, critical)", ErrInvalidSeverity, raw)
	}
}

// ParseAuditLevel parses a case-insensitive --audit-level flag value.
// Accepted values are low, moderate, high, and critical.
func ParseAuditLevel(raw string) (Severity, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case string(SeverityLow):
		return SeverityLow, nil
	case string(SeverityModerate):
		return SeverityModerate, nil
	case string(SeverityHigh):
		return SeverityHigh, nil
	case string(SeverityCritical):
		return SeverityCritical, nil
	default:
		return "", fmt.Errorf("%w: %q (valid values: low, moderate, high, critical)", ErrInvalidSeverity, raw)
	}
}

// String returns the canonical lowercase name of the severity.
func (s Severity) String() string {
	return string(s)
}

// Rank returns the numeric ordering weight of the severity, from 1 (info) to
// 5 (critical). Unrecognized severities return 0.
func (s Severity) Rank() int {
	switch Severity(strings.ToLower(strings.TrimSpace(string(s)))) {
	case SeverityInfo:
		return 1
	case SeverityLow:
		return 2
	case SeverityModerate:
		return 3
	case SeverityHigh:
		return 4
	case SeverityCritical:
		return 5
	default:
		return 0
	}
}

// Valid reports whether s is one of the known severity levels.
func (s Severity) Valid() bool {
	return s.Rank() > 0
}

// Finding describes a single deduplicated security advisory affecting a package.
type Finding struct {
	ID                 int      `json:"id"`
	Package            string   `json:"package"`
	InstalledVersions  []string `json:"installed_versions"`
	Severity           Severity `json:"severity"`
	Title              string   `json:"title"`
	URL                string   `json:"url"`
	VulnerableVersions string   `json:"vulnerable_versions"`
}

// Summary aggregates vulnerability finding counts by severity.
type Summary struct {
	Info     int `json:"info"`
	Low      int `json:"low"`
	Moderate int `json:"moderate"`
	High     int `json:"high"`
	Critical int `json:"critical"`
	Total    int `json:"total"`
}

// Report contains the complete result of a security audit scan.
type Report struct {
	PackagesScanned int       `json:"packages_scanned"`
	AuditLevel      Severity  `json:"audit_level"`
	Summary         Summary   `json:"summary"`
	Findings        []Finding `json:"findings"`
}

// ExceedsLevel reports whether the report contains at least one vulnerability
// whose severity meets or exceeds level. If level is empty, it falls back to
// r.AuditLevel and then DefaultAuditLevel.
func (r Report) ExceedsLevel(level Severity) bool {
	if strings.TrimSpace(string(level)) == "" {
		if strings.TrimSpace(string(r.AuditLevel)) != "" {
			level = r.AuditLevel
		} else {
			level = DefaultAuditLevel
		}
	}

	threshold := level.Rank()
	if threshold == 0 {
		return false
	}

	if len(r.Findings) > 0 {
		for _, f := range r.Findings {
			if normalizeSeverity(f.Severity).Rank() >= threshold {
				return true
			}
		}
		return false
	}

	return r.Summary.countAtOrAbove(threshold) > 0
}

// AvoidRanges extracts unique, sorted vulnerable version ranges per package
// from r.Findings.
func (r Report) AvoidRanges() map[string][]string {
	return AvoidRanges(r.Findings)
}

// AuditFixChange describes a single package version update performed (or
// planned during --dry-run) by n1 audit --fix.
type AuditFixChange struct {
	Package     string `json:"package"`
	From        string `json:"from"`
	To          string `json:"to"`
	Direct      bool   `json:"direct"`
	MajorChange bool   `json:"major_change,omitempty"`
	OldRange    string `json:"old_range,omitempty"`
	NewRange    string `json:"new_range,omitempty"`
}

// AuditFixReport summarizes the outcome of n1 audit --fix.
type AuditFixReport struct {
	DryRun          bool             `json:"dry_run"`
	Force           bool             `json:"force"`
	ManifestChanged bool             `json:"manifest_changed"`
	Changes         []AuditFixChange `json:"changes"`
	Unfixable       []Finding        `json:"unfixable,omitempty"`
	Before          Report           `json:"before"`
	After           Report           `json:"after"`
}

// Summarize computes severity counts for the given findings.
func Summarize(findings []Finding) Summary {
	var s Summary
	for _, f := range findings {
		switch normalizeSeverity(f.Severity) {
		case SeverityCritical:
			s.Critical++
		case SeverityHigh:
			s.High++
		case SeverityModerate:
			s.Moderate++
		case SeverityLow:
			s.Low++
		default:
			s.Info++
		}
		s.Total++
	}
	return s
}

// AvoidRanges extracts unique, lexicographically sorted vulnerable version
// ranges grouped by package name from findings.
func AvoidRanges(findings []Finding) map[string][]string {
	result := make(map[string][]string)
	if len(findings) == 0 {
		return result
	}

	seen := make(map[string]map[string]struct{})
	for _, f := range findings {
		pkg := strings.TrimSpace(f.Package)
		rng := strings.TrimSpace(f.VulnerableVersions)
		if pkg == "" || rng == "" {
			continue
		}
		set, ok := seen[pkg]
		if !ok {
			set = make(map[string]struct{})
			seen[pkg] = set
		}
		if _, exists := set[rng]; exists {
			continue
		}
		set[rng] = struct{}{}
		result[pkg] = append(result[pkg], rng)
	}

	for pkg := range result {
		slices.Sort(result[pkg])
	}

	return result
}

// SortFindings sorts findings in place by Severity descending, Package
// ascending, and ID ascending.
func SortFindings(findings []Finding) {
	slices.SortStableFunc(findings, compareFindings)
}

func compareFindings(a, b Finding) int {
	if c := cmp.Compare(b.Severity.Rank(), a.Severity.Rank()); c != 0 {
		return c
	}
	if c := strings.Compare(a.Package, b.Package); c != 0 {
		return c
	}
	return cmp.Compare(a.ID, b.ID)
}

func (s Summary) countAtOrAbove(threshold int) int {
	total := 0
	if SeverityCritical.Rank() >= threshold {
		total += s.Critical
	}
	if SeverityHigh.Rank() >= threshold {
		total += s.High
	}
	if SeverityModerate.Rank() >= threshold {
		total += s.Moderate
	}
	if SeverityLow.Rank() >= threshold {
		total += s.Low
	}
	if SeverityInfo.Rank() >= threshold {
		total += s.Info
	}
	return total
}

func normalizeSeverity(raw Severity) Severity {
	if parsed, err := ParseSeverity(string(raw)); err == nil {
		return parsed
	}
	return SeverityInfo
}
