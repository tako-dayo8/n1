package audit

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
)

// FormatReportText writes a human-readable summary of report to w.
func FormatReportText(w io.Writer, report Report) error {
	if w == nil {
		return errors.New("output writer is nil")
	}

	summary := effectiveSummary(report)
	if len(report.Findings) == 0 && summary.Total == 0 {
		if report.PackagesScanned == 0 {
			_, err := fmt.Fprintln(w, "0 vulnerabilities found.")
			return err
		}
		_, err := fmt.Fprintf(w, "No vulnerabilities found across %d %s.\n",
			report.PackagesScanned, pluralize(report.PackagesScanned, "package", "packages"))
		return err
	}

	for _, f := range report.Findings {
		sevLabel := strings.ToUpper(string(normalizeSeverity(f.Severity)))
		pkgLabel := formatPackageVersions(f.Package, f.InstalledVersions)
		if _, err := fmt.Fprintf(w, "%-10s%s\n", sevLabel, pkgLabel); err != nil {
			return err
		}
		if title := strings.TrimSpace(f.Title); title != "" {
			if _, err := fmt.Fprintf(w, "          %s\n", title); err != nil {
				return err
			}
		}
		if vuln := strings.TrimSpace(f.VulnerableVersions); vuln != "" {
			if _, err := fmt.Fprintf(w, "          Vulnerable: %s\n", vuln); err != nil {
				return err
			}
		}
		if url := strings.TrimSpace(f.URL); url != "" {
			if _, err := fmt.Fprintf(w, "          More info:  %s\n", url); err != nil {
				return err
			}
		}
		if _, err := fmt.Fprintln(w); err != nil {
			return err
		}
	}

	if _, err := fmt.Fprintf(w, "Found %d %s (%s) across %d %s.\n",
		summary.Total,
		pluralize(summary.Total, "vulnerability", "vulnerabilities"),
		formatSeverityBreakdown(summary),
		report.PackagesScanned,
		pluralize(report.PackagesScanned, "package", "packages"),
	); err != nil {
		return err
	}

	_, err := fmt.Fprintln(w, `Run "n1 audit --fix" to fix vulnerabilities within allowed ranges, or "n1 audit --fix --force" to allow major upgrades.`)
	return err
}

// FormatFixReportText writes a human-readable summary of an audit --fix
// operation to w.
func FormatFixReportText(w io.Writer, report AuditFixReport) error {
	if w == nil {
		return errors.New("output writer is nil")
	}

	beforeSummary := effectiveSummary(report.Before)
	afterSummary := effectiveSummary(report.After)
	if afterSummary.Total == 0 && len(report.Unfixable) > 0 {
		afterSummary = Summarize(report.Unfixable)
	}

	if beforeSummary.Total == 0 && afterSummary.Total == 0 && len(report.Changes) == 0 {
		return FormatReportText(w, report.Before)
	}

	fixedCount := beforeSummary.Total - afterSummary.Total
	if fixedCount < 0 {
		fixedCount = 0
	}

	if len(report.Changes) > 0 {
		if err := writeFixChangesHeader(w, report.DryRun, fixedCount, len(report.Changes)); err != nil {
			return err
		}

		maxNameLen := 0
		for _, ch := range report.Changes {
			if len(ch.Package) > maxNameLen {
				maxNameLen = len(ch.Package)
			}
		}
		for _, ch := range report.Changes {
			suffix := formatChangeSuffix(ch)
			if _, err := fmt.Fprintf(w, "  %-*s  %s -> %s%s\n", maxNameLen, ch.Package, ch.From, ch.To, suffix); err != nil {
				return err
			}
		}
		if _, err := fmt.Fprintln(w); err != nil {
			return err
		}
	} else {
		noFixMsg := "No vulnerabilities could be fixed automatically."
		if report.DryRun {
			noFixMsg = "[dry-run] No automatic fixes available."
		}
		if _, err := fmt.Fprintf(w, "%s\n\n", noFixMsg); err != nil {
			return err
		}
	}

	if afterSummary.Total == 0 {
		_, err := fmt.Fprintf(w, "Remaining vulnerabilities: 0 (was %d).\n", beforeSummary.Total)
		return err
	}

	if _, err := fmt.Fprintf(w, "Remaining vulnerabilities: %d (%s).\n",
		afterSummary.Total,
		formatSeverityBreakdown(afterSummary),
	); err != nil {
		return err
	}

	remaining := report.After.Findings
	if len(remaining) == 0 {
		remaining = report.Unfixable
	}

	maxSevLen := 0
	for _, f := range remaining {
		sevLen := len(string(normalizeSeverity(f.Severity)))
		if sevLen > maxSevLen {
			maxSevLen = sevLen
		}
	}

	reason := `requires major upgrade; run "n1 audit --fix --force" or update manually.`
	if report.Force {
		reason = "requires manual update (cannot be resolved automatically within dependency constraints)."
	}

	for _, f := range remaining {
		sevLabel := strings.ToUpper(string(normalizeSeverity(f.Severity)))
		pkgLabel := formatPackageVersions(f.Package, f.InstalledVersions)
		if _, err := fmt.Fprintf(w, "  %-*s  %s — %s\n", maxSevLen, sevLabel, pkgLabel, reason); err != nil {
			return err
		}
	}

	return nil
}

// FormatReportJSON encodes report as indented JSON to w.
func FormatReportJSON(w io.Writer, report Report) error {
	if w == nil {
		return errors.New("output writer is nil")
	}
	if report.Findings == nil {
		report.Findings = []Finding{}
	}
	return encodeIndentedJSON(w, report)
}

// FormatFixReportJSON encodes report as indented JSON to w.
func FormatFixReportJSON(w io.Writer, report AuditFixReport) error {
	if w == nil {
		return errors.New("output writer is nil")
	}
	if report.Changes == nil {
		report.Changes = []AuditFixChange{}
	}
	if report.Before.Findings == nil {
		report.Before.Findings = []Finding{}
	}
	if report.After.Findings == nil {
		report.After.Findings = []Finding{}
	}
	return encodeIndentedJSON(w, report)
}

func encodeIndentedJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func effectiveSummary(report Report) Summary {
	if report.Summary.Total == 0 && len(report.Findings) > 0 {
		return Summarize(report.Findings)
	}
	return report.Summary
}

func formatSeverityBreakdown(s Summary) string {
	base := fmt.Sprintf("%d critical, %d high, %d moderate, %d low", s.Critical, s.High, s.Moderate, s.Low)
	if s.Info > 0 {
		return fmt.Sprintf("%s, %d info", base, s.Info)
	}
	return base
}

func formatPackageVersions(pkg string, versions []string) string {
	if len(versions) == 0 {
		return pkg
	}
	return fmt.Sprintf("%s (%s)", pkg, strings.Join(versions, ", "))
}

func formatChangeSuffix(ch AuditFixChange) string {
	oldRange := strings.TrimSpace(ch.OldRange)
	newRange := strings.TrimSpace(ch.NewRange)
	if oldRange != "" && newRange != "" && oldRange != newRange {
		return fmt.Sprintf(" (package.json: %s -> %s)", oldRange, newRange)
	}
	if ch.MajorChange {
		return " (major)"
	}
	return ""
}

func writeFixChangesHeader(w io.Writer, dryRun bool, fixedCount, updatedCount int) error {
	pkgWord := pluralize(updatedCount, "package", "packages")
	vulnWord := pluralize(fixedCount, "vulnerability", "vulnerabilities")
	switch {
	case dryRun && fixedCount > 0:
		_, err := fmt.Fprintf(w, "[dry-run] Would fix %d %s by updating %d %s:\n", fixedCount, vulnWord, updatedCount, pkgWord)
		return err
	case dryRun:
		_, err := fmt.Fprintf(w, "[dry-run] Would update %d %s:\n", updatedCount, pkgWord)
		return err
	case fixedCount > 0:
		_, err := fmt.Fprintf(w, "Fixed %d %s by updating %d %s:\n", fixedCount, vulnWord, updatedCount, pkgWord)
		return err
	default:
		_, err := fmt.Fprintf(w, "Updated %d %s:\n", updatedCount, pkgWord)
		return err
	}
}

func pluralize(n int, singular, plural string) string {
	if n == 1 {
		return singular
	}
	return plural
}
