package doctor

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
)

// FormatText writes a human-readable diagnostic report to w.
func FormatText(w io.Writer, r Report) error {
	if w == nil {
		return errors.New("output writer is nil")
	}

	if ver := formatHeaderVersion(r.Version); ver != "" {
		if _, err := fmt.Fprintf(w, "n1 doctor (%s)\n\n", ver); err != nil {
			return err
		}
	} else if _, err := fmt.Fprint(w, "n1 doctor\n\n"); err != nil {
		return err
	}

	idWidth := len("hint:")
	for _, c := range r.Checks {
		if len(c.ID) > idWidth {
			idWidth = len(c.ID)
		}
	}

	for _, c := range r.Checks {
		tag := statusTag(c.Status)
		if _, err := fmt.Fprintf(w, "%-7s %-*s  %s\n", tag, idWidth, c.ID, c.Message); err != nil {
			return err
		}
		if hint := strings.TrimSpace(c.Hint); hint != "" {
			if _, err := fmt.Fprintf(w, "%-7s %-*s  %s\n", "", idWidth, "hint:", hint); err != nil {
				return err
			}
		}
	}

	okCount, fixedCount, warnCount, failCount := effectiveCounts(r)
	_, err := fmt.Fprintf(w, "\nSummary: %d ok, %d fixed, %d warn, %d fail\n",
		okCount, fixedCount, warnCount, failCount)
	return err
}

// FormatJSON encodes r as indented JSON to w.
func FormatJSON(w io.Writer, r Report) error {
	if w == nil {
		return errors.New("output writer is nil")
	}
	if r.Checks == nil {
		r.Checks = []CheckResult{}
	}
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	return enc.Encode(r)
}

func formatHeaderVersion(raw string) string {
	v := strings.TrimSpace(raw)
	if v == "" {
		return ""
	}
	if strings.HasPrefix(v, "v") {
		return v
	}
	if v[0] >= '0' && v[0] <= '9' {
		return "v" + v
	}
	return v
}

func statusTag(s Status) string {
	switch s {
	case StatusOK:
		return "[OK]"
	case StatusFixed:
		return "[FIXED]"
	case StatusWarn:
		return "[WARN]"
	case StatusFail:
		return "[FAIL]"
	default:
		return fmt.Sprintf("[%s]", strings.ToUpper(string(s)))
	}
}

func effectiveCounts(r Report) (okCount, fixedCount, warnCount, failCount int) {
	if r.OK != 0 || r.Fixed != 0 || r.Warn != 0 || r.Fail != 0 || len(r.Checks) == 0 {
		return r.OK, r.Fixed, r.Warn, r.Fail
	}
	for _, c := range r.Checks {
		switch c.Status {
		case StatusOK:
			okCount++
		case StatusFixed:
			fixedCount++
		case StatusWarn:
			warnCount++
		case StatusFail:
			failCount++
		}
	}
	return okCount, fixedCount, warnCount, failCount
}
