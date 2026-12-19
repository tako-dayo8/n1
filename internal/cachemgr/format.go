package cachemgr

import (
	"fmt"
	"strconv"
	"strings"
)

// FormatBytes formats a byte count into a human-readable string using binary
// IEC units: B, KiB, MiB, or GiB (e.g. "0 B", "512 B", "1.5 KiB", "84.5 MiB").
// Negative values are clamped to 0.
func FormatBytes(n int64) string {
	if n < 0 {
		n = 0
	}
	const (
		kib = 1024
		mib = 1024 * kib
		gib = 1024 * mib
	)
	switch {
	case n < kib:
		return fmt.Sprintf("%d B", n)
	case n < mib:
		return fmt.Sprintf("%.1f KiB", float64(n)/float64(kib))
	case n < gib:
		return fmt.Sprintf("%.1f MiB", float64(n)/float64(mib))
	default:
		return fmt.Sprintf("%.1f GiB", float64(n)/float64(gib))
	}
}

// FormatStatusText renders a human-readable table for a StatusReport.
func FormatStatusText(report *StatusReport) string {
	if report == nil {
		return ""
	}

	var b strings.Builder
	_, _ = fmt.Fprintf(&b, "Cache root: %s\n\n", report.CacheDir)
	writeAreasTable(&b, report.Areas)
	_, _ = fmt.Fprintf(&b, "\nTotal: %s\n", FormatBytes(report.TotalBytes))
	return b.String()
}

// FormatCleanText renders a human-readable summary for a CleanReport.
func FormatCleanText(report *CleanReport) string {
	if report == nil {
		return ""
	}

	var b strings.Builder
	if report.DryRun {
		b.WriteString("Dry run (no files removed):\n\n")
	} else {
		b.WriteString("Cleaned cache:\n\n")
	}

	writeAreasTable(&b, report.Areas)

	totalEntries := 0
	for _, area := range report.Areas {
		totalEntries += area.Entries
	}
	unit := "entries"
	if totalEntries == 1 {
		unit = "entry"
	}

	if report.DryRun {
		_, _ = fmt.Fprintf(&b, "\nWould free: %s (%d %s)\n", FormatBytes(report.FreedBytes), totalEntries, unit)
	} else {
		_, _ = fmt.Fprintf(&b, "\nFreed: %s (%d %s)\n", FormatBytes(report.FreedBytes), totalEntries, unit)
	}
	return b.String()
}

func writeAreasTable(b *strings.Builder, areas []AreaStatus) {
	const (
		hdrTarget  = "Target"
		hdrEntries = "Entries"
		hdrSize    = "Size"
		hdrPath    = "Path"
	)

	targetWidth := len(hdrTarget)
	entriesWidth := len(hdrEntries)
	sizeWidth := len(hdrSize)

	entryStrs := make([]string, len(areas))
	sizeStrs := make([]string, len(areas))
	for i, area := range areas {
		if w := len(area.Target); w > targetWidth {
			targetWidth = w
		}
		entryStr := strconv.Itoa(area.Entries)
		entryStrs[i] = entryStr
		if w := len(entryStr); w > entriesWidth {
			entriesWidth = w
		}
		sizeStr := FormatBytes(area.Bytes)
		sizeStrs[i] = sizeStr
		if w := len(sizeStr); w > sizeWidth {
			sizeWidth = w
		}
	}

	_, _ = fmt.Fprintf(b, "%-*s  %*s  %*s  %s\n",
		targetWidth, hdrTarget,
		entriesWidth, hdrEntries,
		sizeWidth, hdrSize,
		hdrPath,
	)
	for i, area := range areas {
		_, _ = fmt.Fprintf(b, "%-*s  %*s  %*s  %s\n",
			targetWidth, string(area.Target),
			entriesWidth, entryStrs[i],
			sizeWidth, sizeStrs[i],
			area.Path,
		)
	}
}
