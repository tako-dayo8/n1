package audit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/Masterminds/semver/v3"

	"github.com/tako-dayo8/n1/internal/config"
	"github.com/tako-dayo8/n1/internal/lockfile"
)

const (
	// BulkAdvisoryPath is the npm registry bulk security advisory endpoint path.
	BulkAdvisoryPath = "/-/npm/v1/security/advisories/bulk"

	// DefaultHTTPTimeout is the default HTTP timeout for audit requests.
	DefaultHTTPTimeout = 30 * time.Second

	maxResponseBytes   = 32 << 20 // 32 MiB
	maxErrorDrainBytes = 64 << 10 // 64 KiB
)

var defaultHTTPClient = &http.Client{Timeout: DefaultHTTPTimeout}

var opSpaceReplacer = strings.NewReplacer(
	">= ", ">=",
	"<= ", "<=",
	"=> ", "=>",
	"=< ", "=<",
	"!= ", "!=",
	"~> ", "~>",
	"> ", ">",
	"< ", "<",
	"= ", "=",
	"~ ", "~",
	"^ ", "^",
)

// Client queries an npm-compatible registry bulk security advisory endpoint.
type Client struct {
	RegistryURL string
	HTTPClient  *http.Client
}

// NewClient constructs a Client targeting registryURL. When registryURL is
// empty, it defaults to config.DefaultRegistry.
func NewClient(registryURL string) *Client {
	reg := strings.TrimRight(strings.TrimSpace(registryURL), "/")
	if reg == "" {
		reg = config.DefaultRegistry
	}
	return &Client{
		RegistryURL: reg,
		HTTPClient:  &http.Client{Timeout: DefaultHTTPTimeout},
	}
}

func (c *Client) httpClient() *http.Client {
	if c.HTTPClient != nil {
		return c.HTTPClient
	}
	return defaultHTTPClient
}

func (c *Client) registryURL() string {
	reg := strings.TrimRight(strings.TrimSpace(c.RegistryURL), "/")
	if reg == "" {
		return config.DefaultRegistry
	}
	return reg
}

func (c *Client) endpointURL() string {
	return c.registryURL() + BulkAdvisoryPath
}

// BuildPayload extracts a deterministic map of package names to unique, sorted
// installed version lists from lf.
func BuildPayload(lf *lockfile.Lockfile) map[string][]string {
	payload := make(map[string][]string)
	if lf == nil || len(lf.Packages) == 0 {
		return payload
	}

	seen := make(map[string]map[string]struct{})
	for _, p := range lf.Packages {
		name := strings.TrimSpace(p.Name)
		ver := strings.TrimSpace(p.Version)
		if name == "" || ver == "" {
			continue
		}
		vers, ok := seen[name]
		if !ok {
			vers = make(map[string]struct{})
			seen[name] = vers
		}
		if _, dup := vers[ver]; dup {
			continue
		}
		vers[ver] = struct{}{}
		payload[name] = append(payload[name], ver)
	}

	for name := range payload {
		slices.SortFunc(payload[name], compareVersions)
	}

	return payload
}

// MarshalPayload canonically serializes a bulk advisory request payload into
// deterministic JSON with sorted package keys and sorted, unique version slices.
func MarshalPayload(payload map[string][]string) ([]byte, error) {
	canonical := make(map[string][]string, len(payload))
	for rawName, rawVersions := range payload {
		name := strings.TrimSpace(rawName)
		if name == "" {
			continue
		}
		seen := make(map[string]struct{}, len(rawVersions))
		vers := make([]string, 0, len(rawVersions))
		for _, rawVer := range rawVersions {
			ver := strings.TrimSpace(rawVer)
			if ver == "" {
				continue
			}
			if _, dup := seen[ver]; dup {
				continue
			}
			seen[ver] = struct{}{}
			vers = append(vers, ver)
		}
		if len(vers) == 0 {
			continue
		}
		slices.SortFunc(vers, compareVersions)
		canonical[name] = vers
	}

	// encoding/json.Marshal sorts map keys lexicographically, guaranteeing
	// deterministic JSON output when version slices are also sorted.
	data, err := json.Marshal(canonical)
	if err != nil {
		return nil, fmt.Errorf("marshal bulk audit payload: %w", err)
	}
	return data, nil
}

type rawAdvisory struct {
	ID                 int    `json:"id"`
	URL                string `json:"url"`
	Title              string `json:"title"`
	Severity           string `json:"severity"`
	VulnerableVersions string `json:"vulnerable_versions"`
}

// Scan sends the packages from lf to the registry bulk security advisory
// endpoint and returns a deduplicated, sorted audit Report.
//
// When lf is nil or contains no packages, Scan returns an empty report without
// making a network request. If level is empty, DefaultAuditLevel is used.
func (c *Client) Scan(ctx context.Context, lf *lockfile.Lockfile, level Severity) (*Report, error) {
	if c == nil {
		return nil, errors.New("audit client is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}

	if strings.TrimSpace(string(level)) == "" {
		level = DefaultAuditLevel
	} else {
		parsed, err := ParseSeverity(string(level))
		if err != nil {
			return nil, err
		}
		level = parsed
	}

	payload := BuildPayload(lf)
	packagesScanned := countPayloadPackages(payload)
	if packagesScanned == 0 {
		return &Report{
			PackagesScanned: 0,
			AuditLevel:      level,
			Findings:        []Finding{},
		}, nil
	}

	reqBody, err := MarshalPayload(payload)
	if err != nil {
		return nil, err
	}

	endpoint := c.endpointURL()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(reqBody))
	if err != nil {
		return nil, fmt.Errorf("create audit request (%s): %w", endpoint, err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	resp, err := c.httpClient().Do(req)
	if err != nil {
		return nil, fmt.Errorf("audit request (%s): %w", endpoint, err)
	}
	defer resp.Body.Close()

	switch {
	case resp.StatusCode == http.StatusNotFound ||
		resp.StatusCode == http.StatusMethodNotAllowed ||
		resp.StatusCode == http.StatusNotImplemented:
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxErrorDrainBytes))
		return nil, fmt.Errorf("%w (%s)", ErrUnsupportedEndpoint, endpoint)
	case resp.StatusCode < 200 || resp.StatusCode >= 300:
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxErrorDrainBytes))
		return nil, fmt.Errorf("audit request (%s): unexpected HTTP status %s", endpoint, resp.Status)
	}

	respBody, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read audit response (%s): %w", endpoint, err)
	}
	if int64(len(respBody)) > maxResponseBytes {
		return nil, fmt.Errorf("audit response (%s) exceeds limit of %d bytes", endpoint, maxResponseBytes)
	}

	findings, err := parseBulkResponse(respBody, payload)
	if err != nil {
		return nil, fmt.Errorf("parse audit response (%s): %w", endpoint, err)
	}

	return &Report{
		PackagesScanned: packagesScanned,
		AuditLevel:      level,
		Summary:         Summarize(findings),
		Findings:        findings,
	}, nil
}

func countPayloadPackages(payload map[string][]string) int {
	total := 0
	for _, vers := range payload {
		total += len(vers)
	}
	return total
}

type findingKey struct {
	pkg string
	id  int
}

func parseBulkResponse(data []byte, installed map[string][]string) ([]Finding, error) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, errors.New("expected JSON object")
	}

	var raw map[string][]rawAdvisory
	if err := json.Unmarshal(trimmed, &raw); err != nil {
		return nil, err
	}

	byKey := make(map[findingKey]Finding)
	for _, rawPkg := range slices.Sorted(maps.Keys(raw)) {
		advisories := raw[rawPkg]
		pkg := strings.TrimSpace(rawPkg)
		if pkg == "" || len(advisories) == 0 {
			continue
		}
		installedVers := installed[pkg]

		for _, adv := range advisories {
			sev := normalizeSeverity(Severity(adv.Severity))
			vulnRange := strings.TrimSpace(adv.VulnerableVersions)
			matchedVers := matchInstalledVersions(installedVers, vulnRange)

			key := findingKey{pkg: pkg, id: adv.ID}
			if existing, dup := byKey[key]; dup {
				existing.InstalledVersions = mergeVersions(existing.InstalledVersions, matchedVers)
				if sev.Rank() > existing.Severity.Rank() {
					existing.Severity = sev
				}
				if existing.Title == "" {
					existing.Title = strings.TrimSpace(adv.Title)
				}
				if existing.URL == "" {
					existing.URL = strings.TrimSpace(adv.URL)
				}
				if existing.VulnerableVersions == "" {
					existing.VulnerableVersions = vulnRange
				}
				byKey[key] = existing
				continue
			}

			byKey[key] = Finding{
				ID:                 adv.ID,
				Package:            pkg,
				InstalledVersions:  matchedVers,
				Severity:           sev,
				Title:              strings.TrimSpace(adv.Title),
				URL:                strings.TrimSpace(adv.URL),
				VulnerableVersions: vulnRange,
			}
		}
	}

	findings := make([]Finding, 0, len(byKey))
	for _, f := range byKey {
		findings = append(findings, f)
	}
	SortFindings(findings)
	return findings, nil
}

func matchInstalledVersions(installed []string, vulnerableRange string) []string {
	if len(installed) == 0 {
		return []string{}
	}

	trimmed := strings.TrimSpace(vulnerableRange)
	if trimmed == "" || trimmed == "*" {
		return slices.Clone(installed)
	}

	constraint, err := semver.NewConstraint(normalizeConstraint(trimmed))
	if err != nil {
		return slices.Clone(installed)
	}

	matched := make([]string, 0, len(installed))
	for _, rawVer := range installed {
		v, err := semver.NewVersion(strings.TrimSpace(rawVer))
		if err != nil {
			continue
		}
		if constraint.Check(v) {
			matched = append(matched, rawVer)
		}
	}
	if len(matched) == 0 {
		return slices.Clone(installed)
	}
	return matched
}

func mergeVersions(a, b []string) []string {
	if len(a) == 0 && len(b) == 0 {
		return []string{}
	}
	seen := make(map[string]struct{}, len(a)+len(b))
	out := make([]string, 0, len(a)+len(b))
	for _, ver := range a {
		if _, ok := seen[ver]; ok {
			continue
		}
		seen[ver] = struct{}{}
		out = append(out, ver)
	}
	for _, ver := range b {
		if _, ok := seen[ver]; ok {
			continue
		}
		seen[ver] = struct{}{}
		out = append(out, ver)
	}
	slices.SortFunc(out, compareVersions)
	return out
}

func normalizeConstraint(raw string) string {
	collapsed := strings.Join(strings.Fields(raw), " ")
	return opSpaceReplacer.Replace(collapsed)
}

func compareVersions(a, b string) int {
	va, errA := semver.NewVersion(a)
	vb, errB := semver.NewVersion(b)
	if errA == nil && errB == nil {
		if c := va.Compare(vb); c != 0 {
			return c
		}
	}
	return strings.Compare(a, b)
}
