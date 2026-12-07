package toolchain

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/Masterminds/semver/v3"
)

// ErrVersionNotFound indicates that no Node.js release matched the requested version spec.
var ErrVersionNotFound = errors.New("matching Node.js version not found")

// CompareVersions compares two version strings by parsed SemVer (ignoring an
// optional leading "v"), returning -1 if a < b, 0 if a == b, or 1 if a > b.
// If either string is not valid SemVer, it falls back to lexical comparison.
func CompareVersions(a, b string) int {
	va, errA := parseSemver(a)
	vb, errB := parseSemver(b)
	if errA == nil && errB == nil {
		return va.Compare(vb)
	}
	return strings.Compare(a, b)
}

// NormalizeExactVersion checks whether spec (trimmed, with an optional single
// leading "v") is a strict MAJOR.MINOR.PATCH version consisting of 3 numeric
// parts without operators, wildcards, prereleases, or build metadata.
func NormalizeExactVersion(spec string) (string, bool) {
	s := strings.TrimSpace(spec)
	s = strings.TrimPrefix(s, "v")
	if s == "" {
		return "", false
	}

	parts := strings.Split(s, ".")
	if len(parts) != 3 {
		return "", false
	}
	for _, part := range parts {
		if _, ok := parseStrictUint(part); !ok {
			return "", false
		}
	}
	return s, true
}

// ResolveVersion resolves a Node.js version specification against releases.
// It supports aliases ("latest", "node", "current", "lts", "lts/*", "lts/<codename>"),
// exact versions ("22.11.0", "v22.11.0"), partial versions ("22", "v22", "22.11", "v22.11"),
// and SemVer ranges (e.g. ">=18 <23", "^20.10.0", "~22.0.0", "22.x").
// Resolution never relies on input slice order and always selects the highest
// SemVer candidate (preferring LTS for SemVer ranges when any LTS matches).
func ResolveVersion(spec string, releases []Release) (*Release, error) {
	trimmed := strings.TrimSpace(spec)
	if trimmed == "" {
		return nil, errors.New("version specification is empty")
	}

	lower := strings.ToLower(trimmed)

	// 1. Aliases (case-insensitive)
	switch lower {
	case "latest", "node", "current":
		best, ok := pickHighestRelease(releases, func(_ Release, v *semver.Version) bool {
			return v.Prerelease() == ""
		})
		if !ok {
			return nil, fmt.Errorf("%w: %s", ErrVersionNotFound, trimmed)
		}
		return best, nil

	case "lts", "lts/*":
		best, ok := pickHighestRelease(releases, func(r Release, _ *semver.Version) bool {
			return r.LTS.IsLTS()
		})
		if !ok {
			return nil, fmt.Errorf("%w: %s", ErrVersionNotFound, trimmed)
		}
		return best, nil
	}

	if strings.HasPrefix(lower, "lts/") {
		codename := strings.TrimSpace(trimmed[4:])
		if codename == "" {
			return nil, fmt.Errorf("%w: %s", ErrVersionNotFound, trimmed)
		}
		best, ok := pickHighestRelease(releases, func(r Release, _ *semver.Version) bool {
			return r.LTS.IsLTS() && strings.EqualFold(string(r.LTS), codename)
		})
		if !ok {
			return nil, fmt.Errorf("%w: %s", ErrVersionNotFound, trimmed)
		}
		return best, nil
	}

	// 2. Exact version (e.g. 22.11.0, v22.11.0, or exact prerelease 27.0.0-alpha.0.2.0)
	if exact, ok := NormalizeExactVersion(trimmed); ok {
		for _, r := range releases {
			if r.CleanVersion() == exact {
				match := r
				return &match, nil
			}
		}
		return nil, fmt.Errorf("%w: %s", ErrVersionNotFound, trimmed)
	}
	if exactPre, ok := exactPrereleaseVersion(trimmed); ok {
		for _, r := range releases {
			if r.CleanVersion() == exactPre {
				match := r
				return &match, nil
			}
		}
		return nil, fmt.Errorf("%w: %s", ErrVersionNotFound, trimmed)
	}

	// 3. Partial major or major.minor (e.g. 22, v22, 22.11, v22.11) — stable releases only
	if major, minor, hasMinor, ok := parsePartialVersion(trimmed); ok {
		best, found := pickHighestRelease(releases, func(_ Release, v *semver.Version) bool {
			if v.Prerelease() != "" {
				return false
			}
			if v.Major() != major {
				return false
			}
			if hasMinor && v.Minor() != minor {
				return false
			}
			return true
		})
		if !found {
			return nil, fmt.Errorf("%w: %s", ErrVersionNotFound, trimmed)
		}
		return best, nil
	}

	// 4. SemVer range constraint (prefer highest matching LTS, fallback to highest overall)
	constraint, err := semver.NewConstraint(trimmed)
	if err != nil {
		return nil, fmt.Errorf("invalid version specification %q: %w", trimmed, err)
	}

	var (
		bestLTS    Release
		bestLTSVer *semver.Version
		bestAny    Release
		bestAnyVer *semver.Version
	)

	for _, r := range releases {
		v, err := parseSemver(r.CleanVersion())
		if err != nil {
			continue
		}
		if !constraint.Check(v) {
			continue
		}
		if bestAnyVer == nil || v.GreaterThan(bestAnyVer) {
			bestAny = r
			bestAnyVer = v
		}
		if r.LTS.IsLTS() && (bestLTSVer == nil || v.GreaterThan(bestLTSVer)) {
			bestLTS = r
			bestLTSVer = v
		}
	}

	if bestLTSVer != nil {
		match := bestLTS
		return &match, nil
	}
	if bestAnyVer != nil {
		match := bestAny
		return &match, nil
	}
	return nil, fmt.Errorf("%w: %s", ErrVersionNotFound, trimmed)
}

func pickHighestRelease(releases []Release, match func(Release, *semver.Version) bool) (*Release, bool) {
	var (
		best    Release
		bestVer *semver.Version
	)
	for _, r := range releases {
		v, err := parseSemver(r.CleanVersion())
		if err != nil {
			continue
		}
		if !match(r, v) {
			continue
		}
		if bestVer == nil || v.GreaterThan(bestVer) {
			best = r
			bestVer = v
		}
	}
	if bestVer == nil {
		return nil, false
	}
	res := best
	return &res, true
}

func parseSemver(raw string) (*semver.Version, error) {
	clean := strings.TrimPrefix(strings.TrimSpace(raw), "v")
	if clean == "" {
		return nil, errors.New("empty version")
	}
	return semver.NewVersion(clean)
}

func exactPrereleaseVersion(spec string) (string, bool) {
	if strings.ContainsAny(spec, " \t\r\n<>=~^*|,!") {
		return "", false
	}
	v, err := parseSemver(spec)
	if err != nil || v.Prerelease() == "" {
		return "", false
	}
	return strings.TrimPrefix(spec, "v"), true
}

func parsePartialVersion(spec string) (major, minor uint64, hasMinor, ok bool) {
	s := strings.TrimPrefix(strings.TrimSpace(spec), "v")
	if s == "" {
		return 0, 0, false, false
	}
	parts := strings.Split(s, ".")
	switch len(parts) {
	case 1:
		maj, valid := parseStrictUint(parts[0])
		if !valid {
			return 0, 0, false, false
		}
		return maj, 0, false, true
	case 2:
		maj, validMaj := parseStrictUint(parts[0])
		min, validMin := parseStrictUint(parts[1])
		if !validMaj || !validMin {
			return 0, 0, false, false
		}
		return maj, min, true, true
	default:
		return 0, 0, false, false
	}
}

func parseStrictUint(part string) (uint64, bool) {
	if part == "" {
		return 0, false
	}
	if len(part) > 1 && part[0] == '0' {
		return 0, false
	}
	for i := 0; i < len(part); i++ {
		if part[i] < '0' || part[i] > '9' {
			return 0, false
		}
	}
	n, err := strconv.ParseUint(part, 10, 64)
	if err != nil {
		return 0, false
	}
	return n, true
}
