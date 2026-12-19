package doctor

// Status represents the outcome of an individual diagnostic check.
type Status string

const (
	// StatusOK indicates that the check passed with no issues.
	StatusOK Status = "ok"
	// StatusWarn indicates a non-fatal condition or recommendation.
	StatusWarn Status = "warn"
	// StatusFail indicates a broken or invalid state that requires attention.
	StatusFail Status = "fail"
	// StatusFixed indicates an issue that was automatically repaired via --fix.
	StatusFixed Status = "fixed"
)

// CheckResult holds the diagnostic result of a single doctor check.
type CheckResult struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Status  Status `json:"status"`
	Message string `json:"message"`
	Hint    string `json:"hint,omitempty"`
}

// Report aggregates all diagnostic check results and summary counts.
type Report struct {
	Version string        `json:"version"`
	Home    string        `json:"home"`
	Checks  []CheckResult `json:"checks"`
	OK      int           `json:"ok"`
	Fixed   int           `json:"fixed"`
	Warn    int           `json:"warn"`
	Fail    int           `json:"fail"`
}

// HasFailures reports whether the report contains at least one failed check.
func (r Report) HasFailures() bool {
	if r.Fail > 0 {
		return true
	}
	for _, c := range r.Checks {
		if c.Status == StatusFail {
			return true
		}
	}
	return false
}

func (r *Report) addCheck(res CheckResult) {
	r.Checks = append(r.Checks, res)
	switch res.Status {
	case StatusOK:
		r.OK++
	case StatusFixed:
		r.Fixed++
	case StatusWarn:
		r.Warn++
	case StatusFail:
		r.Fail++
	}
}

// Options configures a single diagnostic run.
type Options struct {
	Fix            bool
	Online         bool
	WorkDir        string
	Version        string
	ExecutablePath string
}
