package toolchain_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tako-dayo8/n1/internal/toolchain"
)

func TestLTSName(t *testing.T) {
	t.Run("unmarshal false produces empty non-LTS", func(t *testing.T) {
		var lts toolchain.LTSName
		if err := json.Unmarshal([]byte(`false`), &lts); err != nil {
			t.Fatalf("Unmarshal(false) unexpected error: %v", err)
		}
		if lts != "" {
			t.Fatalf("LTSName = %q, want empty string", lts)
		}
		if lts.IsLTS() {
			t.Fatalf("IsLTS() = true, want false")
		}
	})

	t.Run("unmarshal string codename produces LTS", func(t *testing.T) {
		var lts toolchain.LTSName
		if err := json.Unmarshal([]byte(`"Jod"`), &lts); err != nil {
			t.Fatalf("Unmarshal(\"Jod\") unexpected error: %v", err)
		}
		if lts != "Jod" {
			t.Fatalf("LTSName = %q, want %q", lts, "Jod")
		}
		if !lts.IsLTS() {
			t.Fatalf("IsLTS() = false, want true")
		}
	})

	t.Run("unmarshal null produces empty non-LTS", func(t *testing.T) {
		var lts toolchain.LTSName = "Iron"
		if err := json.Unmarshal([]byte(`null`), &lts); err != nil {
			t.Fatalf("Unmarshal(null) unexpected error: %v", err)
		}
		if lts != "" {
			t.Fatalf("LTSName = %q, want empty string", lts)
		}
		if lts.IsLTS() {
			t.Fatalf("IsLTS() = true, want false")
		}
	})

	t.Run("unmarshal empty or whitespace string is non-LTS", func(t *testing.T) {
		for _, raw := range []string{`""`, `"   "`} {
			var lts toolchain.LTSName
			if err := json.Unmarshal([]byte(raw), &lts); err != nil {
				t.Fatalf("Unmarshal(%s) unexpected error: %v", raw, err)
			}
			if lts.IsLTS() {
				t.Fatalf("Unmarshal(%s): IsLTS() = true, want false", raw)
			}
		}
	})

	t.Run("unmarshal invalid JSON types returns error", func(t *testing.T) {
		invalidInputs := []string{`true`, `123`, `{}`, `[]`}
		for _, raw := range invalidInputs {
			var lts toolchain.LTSName
			if err := json.Unmarshal([]byte(raw), &lts); err == nil {
				t.Errorf("Unmarshal(%s) succeeded with %q, want error", raw, lts)
			}
		}
	})

	t.Run("unmarshal within Release slice and CleanVersion", func(t *testing.T) {
		payload := `[
			{"version":"v23.5.0","date":"2024-12-19","lts":false},
			{"version":"v22.11.0","date":"2024-10-29","lts":"Jod"},
			{"version":"20.18.1","date":"2024-11-20","lts":null}
		]`
		var releases []toolchain.Release
		if err := json.Unmarshal([]byte(payload), &releases); err != nil {
			t.Fatalf("Unmarshal releases unexpected error: %v", err)
		}
		if len(releases) != 3 {
			t.Fatalf("len(releases) = %d, want 3", len(releases))
		}
		if releases[0].LTS.IsLTS() || releases[0].CleanVersion() != "23.5.0" {
			t.Fatalf("releases[0] = %+v, want non-LTS 23.5.0", releases[0])
		}
		if !releases[1].LTS.IsLTS() || releases[1].LTS != "Jod" || releases[1].CleanVersion() != "22.11.0" {
			t.Fatalf("releases[1] = %+v, want LTS Jod 22.11.0", releases[1])
		}
		if releases[2].LTS.IsLTS() || releases[2].CleanVersion() != "20.18.1" {
			t.Fatalf("releases[2] = %+v, want non-LTS 20.18.1", releases[2])
		}
	})
}

type indexMetaFile struct {
	ETag      string `json:"etag"`
	FetchedAt string `json:"fetched_at"`
}

func readMetaFile(t *testing.T, metaPath string) indexMetaFile {
	t.Helper()
	data, err := os.ReadFile(metaPath)
	if err != nil {
		t.Fatalf("ReadFile(%s): %v", metaPath, err)
	}
	var m indexMetaFile
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatalf("Unmarshal(%s): %v", metaPath, err)
	}
	return m
}

func writeMetaFile(t *testing.T, metaPath, etag string, fetchedAt time.Time) {
	t.Helper()
	m := indexMetaFile{
		ETag:      etag,
		FetchedAt: fetchedAt.UTC().Format(time.RFC3339Nano),
	}
	data, err := json.Marshal(m)
	if err != nil {
		t.Fatalf("Marshal meta: %v", err)
	}
	if err := os.WriteFile(metaPath, append(data, '\n'), 0o644); err != nil {
		t.Fatalf("WriteFile(%s): %v", metaPath, err)
	}
}

func TestFetchIndex(t *testing.T) {
	const (
		indexV1 = `[
			{"version":"v22.11.0","date":"2024-10-29","lts":"Jod"},
			{"version":"v20.18.0","date":"2024-10-03","lts":"Iron"}
		]`
		indexV2 = `[
			{"version":"v23.5.0","date":"2024-12-19","lts":false},
			{"version":"v22.12.0","date":"2024-12-03","lts":"Jod"}
		]`
	)

	t.Run("initial fetch writes cache and meta and second fetch within TTL hits cache", func(t *testing.T) {
		var reqCount atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/index.json" {
				http.NotFound(w, r)
				return
			}
			reqCount.Add(1)
			w.Header().Set("ETag", `"etag-v1"`)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(indexV1))
		}))
		defer srv.Close()

		cacheDir := filepath.Join(t.TempDir(), "cache")
		cachePath := filepath.Join(cacheDir, "node-index.json")
		metaPath := cachePath + ".meta"

		releases, err := toolchain.FetchIndex(context.Background(), srv.Client(), srv.URL, cachePath, false)
		if err != nil {
			t.Fatalf("first FetchIndex unexpected error: %v", err)
		}
		if len(releases) != 2 || releases[0].CleanVersion() != "22.11.0" || releases[0].LTS != "Jod" {
			t.Fatalf("unexpected releases from first fetch: %+v", releases)
		}
		if got := reqCount.Load(); got != 1 {
			t.Fatalf("HTTP request count after first fetch = %d, want 1", got)
		}

		// Verify cachePath and .meta exist with expected content and no temp leftovers.
		if _, err := os.Stat(cachePath); err != nil {
			t.Fatalf("cache file %s missing: %v", cachePath, err)
		}
		meta := readMetaFile(t, metaPath)
		if meta.ETag != `"etag-v1"` {
			t.Fatalf("meta.ETag = %q, want %q", meta.ETag, `"etag-v1"`)
		}
		ts, err := time.Parse(time.RFC3339, meta.FetchedAt)
		if err != nil {
			t.Fatalf("meta.FetchedAt %q is not valid RFC3339: %v", meta.FetchedAt, err)
		}
		if time.Since(ts) > time.Minute {
			t.Fatalf("meta.FetchedAt %v is unexpectedly old", ts)
		}
		assertDirEntryNames(t, cacheDir, []string{"node-index.json", "node-index.json.meta"})

		// Second fetch within TTL must hit cache without making an HTTP request.
		releases2, err := toolchain.FetchIndex(context.Background(), srv.Client(), srv.URL, cachePath, false)
		if err != nil {
			t.Fatalf("second FetchIndex unexpected error: %v", err)
		}
		if len(releases2) != 2 || releases2[0].CleanVersion() != "22.11.0" || releases2[1].CleanVersion() != "20.18.0" {
			t.Fatalf("unexpected cached releases: %+v", releases2)
		}
		if got := reqCount.Load(); got != 1 {
			t.Fatalf("HTTP request count after cached fetch = %d, want 1", got)
		}
	})

	t.Run("forceRefresh sends If-None-Match and handles 304 Not Modified", func(t *testing.T) {
		var (
			reqCount    atomic.Int32
			seenIfMatch atomic.Value
		)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			n := reqCount.Add(1)
			if n == 1 {
				w.Header().Set("ETag", `"etag-v1"`)
				_, _ = w.Write([]byte(indexV1))
				return
			}
			seenIfMatch.Store(r.Header.Get("If-None-Match"))
			w.WriteHeader(http.StatusNotModified)
		}))
		defer srv.Close()

		cachePath := filepath.Join(t.TempDir(), "node-index.json")
		metaPath := cachePath + ".meta"

		// Initial fetch.
		if _, err := toolchain.FetchIndex(context.Background(), srv.Client(), srv.URL, cachePath, false); err != nil {
			t.Fatalf("initial FetchIndex unexpected error: %v", err)
		}

		// Backdate fetched_at slightly so we can confirm 304 refreshes metadata.
		olderTS := time.Now().UTC().Add(-15 * time.Minute)
		writeMetaFile(t, metaPath, `"etag-v1"`, olderTS)

		releases, err := toolchain.FetchIndex(context.Background(), srv.Client(), srv.URL, cachePath, true)
		if err != nil {
			t.Fatalf("forceRefresh FetchIndex (304) unexpected error: %v", err)
		}
		if got := reqCount.Load(); got != 2 {
			t.Fatalf("HTTP request count = %d, want 2", got)
		}
		if got, _ := seenIfMatch.Load().(string); got != `"etag-v1"` {
			t.Fatalf("If-None-Match header = %q, want %q", got, `"etag-v1"`)
		}
		if len(releases) != 2 || releases[0].CleanVersion() != "22.11.0" {
			t.Fatalf("unexpected releases from 304 response: %+v", releases)
		}

		meta := readMetaFile(t, metaPath)
		if meta.ETag != `"etag-v1"` {
			t.Fatalf("refreshed meta.ETag = %q, want %q", meta.ETag, `"etag-v1"`)
		}
		refreshedTS, err := time.Parse(time.RFC3339, meta.FetchedAt)
		if err != nil {
			t.Fatalf("parse refreshed meta.FetchedAt: %v", err)
		}
		if !refreshedTS.After(olderTS) {
			t.Fatalf("refreshed fetched_at (%v) should be after previous (%v)", refreshedTS, olderTS)
		}
	})

	t.Run("forceRefresh with 200 OK updates cache atomically with new releases", func(t *testing.T) {
		var (
			reqCount    atomic.Int32
			seenIfMatch atomic.Value
		)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			n := reqCount.Add(1)
			if n == 1 {
				w.Header().Set("ETag", `"etag-v1"`)
				_, _ = w.Write([]byte(indexV1))
				return
			}
			seenIfMatch.Store(r.Header.Get("If-None-Match"))
			w.Header().Set("ETag", `"etag-v2"`)
			_, _ = w.Write([]byte(indexV2))
		}))
		defer srv.Close()

		cacheDir := filepath.Join(t.TempDir(), "cache")
		cachePath := filepath.Join(cacheDir, "node-index.json")
		metaPath := cachePath + ".meta"

		if _, err := toolchain.FetchIndex(context.Background(), srv.Client(), srv.URL, cachePath, false); err != nil {
			t.Fatalf("initial FetchIndex unexpected error: %v", err)
		}

		releases, err := toolchain.FetchIndex(context.Background(), srv.Client(), srv.URL, cachePath, true)
		if err != nil {
			t.Fatalf("forceRefresh FetchIndex (200) unexpected error: %v", err)
		}
		if got, _ := seenIfMatch.Load().(string); got != `"etag-v1"` {
			t.Fatalf("If-None-Match = %q, want %q", got, `"etag-v1"`)
		}
		if len(releases) != 2 || releases[0].CleanVersion() != "23.5.0" || releases[1].CleanVersion() != "22.12.0" {
			t.Fatalf("unexpected updated releases: %+v", releases)
		}

		meta := readMetaFile(t, metaPath)
		if meta.ETag != `"etag-v2"` {
			t.Fatalf("updated meta.ETag = %q, want %q", meta.ETag, `"etag-v2"`)
		}
		assertDirEntryNames(t, cacheDir, []string{"node-index.json", "node-index.json.meta"})

		// Verify subsequent non-forced fetch reads the updated cache without hitting the server.
		cached, err := toolchain.FetchIndex(context.Background(), srv.Client(), srv.URL, cachePath, false)
		if err != nil {
			t.Fatalf("post-update cached FetchIndex unexpected error: %v", err)
		}
		if got := reqCount.Load(); got != 2 {
			t.Fatalf("HTTP request count = %d, want 2", got)
		}
		if len(cached) != 2 || cached[0].CleanVersion() != "23.5.0" {
			t.Fatalf("cached releases after update = %+v, want v2 releases", cached)
		}
	})

	t.Run("transport failure with stale cache falls back when not forceRefresh and fails otherwise", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("ETag", `"etag-stale"`)
			_, _ = w.Write([]byte(indexV1))
		}))

		cachePath := filepath.Join(t.TempDir(), "node-index.json")
		metaPath := cachePath + ".meta"

		if _, err := toolchain.FetchIndex(context.Background(), srv.Client(), srv.URL, cachePath, false); err != nil {
			srv.Close()
			t.Fatalf("seed FetchIndex unexpected error: %v", err)
		}
		// Close server to induce transport failure.
		closedURL := srv.URL
		client := srv.Client()
		srv.Close()

		// Backdate .meta past IndexCacheTTL so cache is stale.
		staleTS := time.Now().UTC().Add(-(toolchain.IndexCacheTTL + 10*time.Minute))
		writeMetaFile(t, metaPath, `"etag-stale"`, staleTS)

		// !forceRefresh + stale cache -> falls back to stale cache.
		releases, err := toolchain.FetchIndex(context.Background(), client, closedURL, cachePath, false)
		if err != nil {
			t.Fatalf("expected stale cache fallback on transport error, got error: %v", err)
		}
		if len(releases) != 2 || releases[0].CleanVersion() != "22.11.0" {
			t.Fatalf("unexpected stale fallback releases: %+v", releases)
		}

		// forceRefresh=true + stale cache -> must return error.
		if _, err := toolchain.FetchIndex(context.Background(), client, closedURL, cachePath, true); err == nil {
			t.Fatalf("expected error on transport failure with forceRefresh=true, got nil")
		}

		// !forceRefresh + no cache -> must return error.
		noCachePath := filepath.Join(t.TempDir(), "missing-index.json")
		if _, err := toolchain.FetchIndex(context.Background(), client, closedURL, noCachePath, false); err == nil {
			t.Fatalf("expected error on transport failure with no cache, got nil")
		}
	})

	t.Run("HTTP 500 with no cache returns error", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "internal error", http.StatusInternalServerError)
		}))
		defer srv.Close()

		cachePath := filepath.Join(t.TempDir(), "node-index.json")
		if _, err := toolchain.FetchIndex(context.Background(), srv.Client(), srv.URL, cachePath, false); err == nil {
			t.Fatalf("expected error on HTTP 500 with no cache, got nil")
		}
		if _, err := os.Stat(cachePath); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("cache file should not exist after HTTP 500, stat err = %v", err)
		}
	})

	t.Run("empty mirror URL and invalid JSON return errors", func(t *testing.T) {
		cachePath := filepath.Join(t.TempDir(), "node-index.json")
		if _, err := toolchain.FetchIndex(context.Background(), http.DefaultClient, "   ", cachePath, false); err == nil {
			t.Fatalf("expected error for empty mirror URL, got nil")
		}

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`{"not":"an array"}`))
		}))
		defer srv.Close()

		if _, err := toolchain.FetchIndex(context.Background(), srv.Client(), srv.URL, cachePath, false); err == nil {
			t.Fatalf("expected error for non-array JSON payload, got nil")
		}
	})
}

func TestCompareVersions(t *testing.T) {
	tests := []struct {
		name string
		a, b string
		want int
	}{
		{name: "equal without prefix", a: "22.11.0", b: "22.11.0", want: 0},
		{name: "equal ignoring leading v", a: "v22.11.0", b: "22.11.0", want: 0},
		{name: "major comparison", a: "20.18.1", b: "22.11.0", want: -1},
		{name: "minor numeric vs lexical", a: "22.11.0", b: "22.2.0", want: 1},
		{name: "major double-digit vs single-digit", a: "10.0.0", b: "9.9.9", want: 1},
		{name: "patch comparison", a: "v22.11.0", b: "v22.11.1", want: -1},
		{name: "prerelease lower than release", a: "22.11.0-rc.1", b: "22.11.0", want: -1},
		{name: "non-semver lexical fallback less", a: "alpha", b: "beta", want: -1},
		{name: "non-semver lexical fallback equal", a: "custom", b: "custom", want: 0},
		{name: "non-semver lexical fallback greater", a: "zeta", b: "alpha", want: 1},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := toolchain.CompareVersions(tc.a, tc.b)
			if got != tc.want {
				t.Fatalf("CompareVersions(%q, %q) = %d, want %d", tc.a, tc.b, got, tc.want)
			}
		})
	}
}

func TestNormalizeExactVersion(t *testing.T) {
	valid := []struct {
		in   string
		want string
	}{
		{in: "22.11.0", want: "22.11.0"},
		{in: "v22.11.0", want: "22.11.0"},
		{in: "  v20.18.1  ", want: "20.18.1"},
		{in: "0.12.7", want: "0.12.7"},
		{in: "0.0.0", want: "0.0.0"},
	}
	for _, tc := range valid {
		got, ok := toolchain.NormalizeExactVersion(tc.in)
		if !ok || got != tc.want {
			t.Errorf("NormalizeExactVersion(%q) = (%q, %v), want (%q, true)", tc.in, got, ok, tc.want)
		}
	}

	invalid := []string{
		"",
		"   ",
		"v",
		"22",
		"v22",
		"22.11",
		"v22.11",
		"22.11.0.1",
		"22.11.0-rc.1",
		"22.11.0+build.1",
		"^22.11.0",
		"~22.11.0",
		">=22.11.0",
		"22.x",
		"lts",
		"latest",
		"01.2.3",
		"22.01.0",
		"22.11.00",
		"vv22.11.0",
		"V22.11.0",
		"-1.0.0",
	}
	for _, in := range invalid {
		got, ok := toolchain.NormalizeExactVersion(in)
		if ok || got != "" {
			t.Errorf("NormalizeExactVersion(%q) = (%q, %v), want (\"\", false)", in, got, ok)
		}
	}
}

func unsortedSampleReleases() []toolchain.Release {
	return []toolchain.Release{
		{Version: "v20.10.0", Date: "2023-11-22", LTS: "Iron"},
		{Version: "v23.2.0", Date: "2024-11-12", LTS: ""},
		{Version: "v18.20.4", Date: "2024-07-08", LTS: "Hydrogen"},
		{Version: "v22.11.0", Date: "2024-10-29", LTS: "Jod"},
		{Version: "v20.18.1", Date: "2024-11-20", LTS: "Iron"},
		{Version: "v22.9.0", Date: "2024-09-17", LTS: ""},
		{Version: "v23.5.0", Date: "2024-12-19", LTS: ""},
		{Version: "v22.10.0", Date: "2024-10-16", LTS: ""},
		{Version: "v22.11.1", Date: "2024-11-15", LTS: "Jod"},
		{Version: "v18.19.0", Date: "2023-11-29", LTS: "Hydrogen"},
		{Version: "v22.10.1", Date: "2024-10-20", LTS: ""},
		{Version: "v20.18.0", Date: "2024-10-03", LTS: "Iron"},
	}
}

func reverseReleases(in []toolchain.Release) []toolchain.Release {
	out := make([]toolchain.Release, len(in))
	for i := range in {
		out[len(in)-1-i] = in[i]
	}
	return out
}

func TestResolveVersion(t *testing.T) {
	unsorted := unsortedSampleReleases()
	reversed := reverseReleases(unsorted)

	tests := []struct {
		name string
		spec string
		want string
	}{
		// Exact versions
		{name: "exact without v", spec: "22.11.0", want: "22.11.0"},
		{name: "exact with v", spec: "v22.11.0", want: "22.11.0"},
		{name: "exact with surrounding whitespace", spec: "  v20.10.0  ", want: "20.10.0"},

		// Partial major
		{name: "partial major 22", spec: "22", want: "22.11.1"},
		{name: "partial major v22", spec: "v22", want: "22.11.1"},
		{name: "partial major 23", spec: "23", want: "23.5.0"},
		{name: "partial major 20", spec: "20", want: "20.18.1"},

		// Partial minor
		{name: "partial minor 22.11", spec: "22.11", want: "22.11.1"},
		{name: "partial minor v22.11", spec: "v22.11", want: "22.11.1"},
		{name: "partial minor 22.10", spec: "22.10", want: "22.10.1"},

		// Aliases
		{name: "alias latest", spec: "latest", want: "23.5.0"},
		{name: "alias node", spec: "node", want: "23.5.0"},
		{name: "alias current", spec: "current", want: "23.5.0"},
		{name: "alias LATEST case-insensitive", spec: "LATEST", want: "23.5.0"},
		{name: "alias lts", spec: "lts", want: "22.11.1"},
		{name: "alias lts/*", spec: "lts/*", want: "22.11.1"},
		{name: "alias lts/jod", spec: "lts/jod", want: "22.11.1"},
		{name: "alias lts/IRON case-insensitive", spec: "lts/IRON", want: "20.18.1"},
		{name: "alias lts/Hydrogen", spec: "lts/Hydrogen", want: "18.20.4"},

		// SemVer ranges (LTS preferred when any LTS matches; fallback to highest non-LTS)
		{name: "range >=18 <23 prefers highest LTS", spec: ">=18 <23", want: "22.11.1"},
		{name: "range >=18 prefers highest LTS over higher non-LTS 23.x", spec: ">=18", want: "22.11.1"},
		{name: "range ^20.10.0", spec: "^20.10.0", want: "20.18.1"},
		{name: "range ~22.10.0 falls back to highest non-LTS in 22.10.x", spec: "~22.10.0", want: "22.10.1"},
		{name: "range OR prefers highest LTS over higher non-LTS", spec: ">=18.0.0 || >=20.0.0", want: "22.11.1"},
		{name: "range >=23.0.0 falls back to highest non-LTS", spec: ">=23.0.0", want: "23.5.0"},
		{name: "range 22.x picks highest 22.x LTS", spec: "22.x", want: "22.11.1"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			for orderName, rels := range map[string][]toolchain.Release{
				"unsorted": unsorted,
				"reversed": reversed,
			} {
				got, err := toolchain.ResolveVersion(tc.spec, rels)
				if err != nil {
					t.Fatalf("[%s] ResolveVersion(%q) unexpected error: %v", orderName, tc.spec, err)
				}
				if got.CleanVersion() != tc.want {
					t.Fatalf("[%s] ResolveVersion(%q) = %q, want %q", orderName, tc.spec, got.CleanVersion(), tc.want)
				}
			}
		})
	}

	t.Run("error cases", func(t *testing.T) {
		t.Run("empty spec", func(t *testing.T) {
			for _, spec := range []string{"", "   ", "\t\n"} {
				if _, err := toolchain.ResolveVersion(spec, unsorted); err == nil {
					t.Errorf("ResolveVersion(%q) succeeded, want error", spec)
				}
			}
		})

		t.Run("unmatched versions wrap ErrVersionNotFound", func(t *testing.T) {
			notFoundSpecs := []string{
				"99.0.0",
				"v19.0.0",
				"99",
				"22.99",
				"lts/nonexistent",
				"lts/",
				">=99.0.0",
			}
			for _, spec := range notFoundSpecs {
				_, err := toolchain.ResolveVersion(spec, unsorted)
				if err == nil {
					t.Errorf("ResolveVersion(%q) succeeded, want ErrVersionNotFound", spec)
					continue
				}
				if !errors.Is(err, toolchain.ErrVersionNotFound) {
					t.Errorf("ResolveVersion(%q) error = %v, want errors.Is(_, ErrVersionNotFound)", spec, err)
				}
			}
		})

		t.Run("lts against non-LTS-only releases wraps ErrVersionNotFound", func(t *testing.T) {
			nonLTSOnly := []toolchain.Release{
				{Version: "v23.5.0", LTS: ""},
				{Version: "v23.2.0", LTS: ""},
			}
			_, err := toolchain.ResolveVersion("lts", nonLTSOnly)
			if !errors.Is(err, toolchain.ErrVersionNotFound) {
				t.Fatalf("ResolveVersion(\"lts\", nonLTSOnly) err = %v, want ErrVersionNotFound", err)
			}
		})

		t.Run("latest against empty releases wraps ErrVersionNotFound", func(t *testing.T) {
			_, err := toolchain.ResolveVersion("latest", nil)
			if !errors.Is(err, toolchain.ErrVersionNotFound) {
				t.Fatalf("ResolveVersion(\"latest\", nil) err = %v, want ErrVersionNotFound", err)
			}
		})

		t.Run("invalid SemVer range returns error", func(t *testing.T) {
			for _, spec := range []string{"not-a-valid-range!!!", ">=abc", ">>20.0.0"} {
				_, err := toolchain.ResolveVersion(spec, unsorted)
				if err == nil {
					t.Errorf("ResolveVersion(%q) succeeded, want error", spec)
					continue
				}
				if errors.Is(err, toolchain.ErrVersionNotFound) {
					t.Errorf("ResolveVersion(%q) returned ErrVersionNotFound (%v), want invalid range error", spec, err)
				}
			}
		})
	})

	t.Run("prerelease filtering and explicit prerelease resolution", func(t *testing.T) {
		releasesWithAlpha := []toolchain.Release{
			{Version: "v27.0.0-alpha.0.2.0", Date: "2026-11-01", LTS: ""},
			{Version: "v26.14.0", Date: "2026-10-29", LTS: "Krypton"},
			{Version: "v24.10.0", Date: "2025-10-20", LTS: "Jod"},
		}
		reversedAlpha := reverseReleases(releasesWithAlpha)

		for orderName, rels := range map[string][]toolchain.Release{
			"unsorted": releasesWithAlpha,
			"reversed": reversedAlpha,
		} {
			// latest, node, current must select highest stable v26.14.0, NOT v27.0.0-alpha.0.2.0.
			for _, alias := range []string{"latest", "node", "current", "LATEST", "lts", "lts/*"} {
				got, err := toolchain.ResolveVersion(alias, rels)
				if err != nil {
					t.Fatalf("[%s] ResolveVersion(%q) unexpected error: %v", orderName, alias, err)
				}
				if got.CleanVersion() != "26.14.0" {
					t.Errorf("[%s] ResolveVersion(%q) = %q, want %q (must exclude prerelease)", orderName, alias, got.CleanVersion(), "26.14.0")
				}
			}

			// Partial major/minor matching only a prerelease must return ErrVersionNotFound.
			for _, partial := range []string{"27", "v27", "27.0", "v27.0"} {
				got, err := toolchain.ResolveVersion(partial, rels)
				if !errors.Is(err, toolchain.ErrVersionNotFound) {
					t.Errorf("[%s] ResolveVersion(%q) = (%+v, %v), want ErrVersionNotFound", orderName, partial, got, err)
				}
			}

			// Explicit prerelease version resolves cleanly with or without leading "v".
			for _, explicit := range []string{"27.0.0-alpha.0.2.0", "v27.0.0-alpha.0.2.0", "  v27.0.0-alpha.0.2.0  "} {
				got, err := toolchain.ResolveVersion(explicit, rels)
				if err != nil {
					t.Fatalf("[%s] ResolveVersion(%q) unexpected error: %v", orderName, explicit, err)
				}
				if got.CleanVersion() != "27.0.0-alpha.0.2.0" {
					t.Errorf("[%s] ResolveVersion(%q) = %q, want %q", orderName, explicit, got.CleanVersion(), "27.0.0-alpha.0.2.0")
				}
			}

			// Non-existent explicit prerelease returns ErrVersionNotFound.
			if _, err := toolchain.ResolveVersion("27.0.0-alpha.9.9.9", rels); !errors.Is(err, toolchain.ErrVersionNotFound) {
				t.Errorf("[%s] ResolveVersion(unknown prerelease) err = %v, want ErrVersionNotFound", orderName, err)
			}
		}
	})
}

func TestDetectVersionSpec(t *testing.T) {
	t.Run("same-directory priority: .node-version > .nvmrc > package.json engines.node", func(t *testing.T) {
		dir := t.TempDir()
		nodeVerPath := filepath.Join(dir, ".node-version")
		nvmrcPath := filepath.Join(dir, ".nvmrc")
		pkgPath := filepath.Join(dir, "package.json")

		writeTestFile(t, pkgPath, `{"name":"app","engines":{"node":">=18 <23"}}`)
		writeTestFile(t, nvmrcPath, "20.18.0\n")
		writeTestFile(t, nodeVerPath, "22.11.0\n")

		// All three present -> .node-version wins.
		got, err := toolchain.DetectVersionSpec(dir, "")
		if err != nil {
			t.Fatalf("DetectVersionSpec unexpected error: %v", err)
		}
		assertDetected(t, got, "22.11.0", toolchain.SourceNodeVersion, nodeVerPath)

		// Remove .node-version -> .nvmrc wins.
		if err := os.Remove(nodeVerPath); err != nil {
			t.Fatalf("Remove .node-version: %v", err)
		}
		got, err = toolchain.DetectVersionSpec(dir, "")
		if err != nil {
			t.Fatalf("DetectVersionSpec unexpected error: %v", err)
		}
		assertDetected(t, got, "20.18.0", toolchain.SourceNVMRC, nvmrcPath)

		// Remove .nvmrc -> package.json (engines.node) wins.
		if err := os.Remove(nvmrcPath); err != nil {
			t.Fatalf("Remove .nvmrc: %v", err)
		}
		got, err = toolchain.DetectVersionSpec(dir, "")
		if err != nil {
			t.Fatalf("DetectVersionSpec unexpected error: %v", err)
		}
		assertDetected(t, got, ">=18 <23", toolchain.SourceEnginesNode, pkgPath)
	})

	t.Run("upward directory walk finds ancestor files", func(t *testing.T) {
		t.Run("finds parent .node-version", func(t *testing.T) {
			root := t.TempDir()
			nested := filepath.Join(root, "packages", "web", "src")
			mkdirAll(t, nested)
			nvPath := filepath.Join(root, ".node-version")
			writeTestFile(t, nvPath, "v22.11.0\n")

			got, err := toolchain.DetectVersionSpec(nested, "")
			if err != nil {
				t.Fatalf("DetectVersionSpec unexpected error: %v", err)
			}
			assertDetected(t, got, "v22.11.0", toolchain.SourceNodeVersion, nvPath)
		})

		t.Run("finds parent .nvmrc", func(t *testing.T) {
			root := t.TempDir()
			nested := filepath.Join(root, "a", "b")
			mkdirAll(t, nested)
			nvmrcPath := filepath.Join(root, ".nvmrc")
			writeTestFile(t, nvmrcPath, "lts/jod\n")

			got, err := toolchain.DetectVersionSpec(nested, "")
			if err != nil {
				t.Fatalf("DetectVersionSpec unexpected error: %v", err)
			}
			assertDetected(t, got, "lts/jod", toolchain.SourceNVMRC, nvmrcPath)
		})

		t.Run("finds parent package.json engines.node", func(t *testing.T) {
			root := t.TempDir()
			nested := filepath.Join(root, "src", "utils")
			mkdirAll(t, nested)
			pkgPath := filepath.Join(root, "package.json")
			writeTestFile(t, pkgPath, `{"name":"root","engines":{"node":"^20.10.0"}}`)

			got, err := toolchain.DetectVersionSpec(nested, "")
			if err != nil {
				t.Fatalf("DetectVersionSpec unexpected error: %v", err)
			}
			assertDetected(t, got, "^20.10.0", toolchain.SourceEnginesNode, pkgPath)
		})

		t.Run("closer dir engines.node wins over parent dir .node-version", func(t *testing.T) {
			root := t.TempDir()
			child := filepath.Join(root, "subproject")
			deep := filepath.Join(child, "src")
			mkdirAll(t, deep)

			writeTestFile(t, filepath.Join(root, ".node-version"), "18.20.4\n")
			childPkg := filepath.Join(child, "package.json")
			writeTestFile(t, childPkg, `{"name":"sub","engines":{"node":">=22.0.0"}}`)

			got, err := toolchain.DetectVersionSpec(deep, "")
			if err != nil {
				t.Fatalf("DetectVersionSpec unexpected error: %v", err)
			}
			assertDetected(t, got, ">=22.0.0", toolchain.SourceEnginesNode, childPkg)
		})

		t.Run("package.json without engines.node falls through to parent", func(t *testing.T) {
			root := t.TempDir()
			child := filepath.Join(root, "sub")
			mkdirAll(t, child)

			parentNV := filepath.Join(root, ".node-version")
			writeTestFile(t, parentNV, "22.11.0\n")
			writeTestFile(t, filepath.Join(child, "package.json"), `{"name":"sub"}`)

			got, err := toolchain.DetectVersionSpec(child, "")
			if err != nil {
				t.Fatalf("DetectVersionSpec unexpected error: %v", err)
			}
			assertDetected(t, got, "22.11.0", toolchain.SourceNodeVersion, parentNV)
		})
	})

	t.Run("skips blank lines and # comment lines in .node-version and .nvmrc", func(t *testing.T) {
		dir := t.TempDir()
		nvPath := filepath.Join(dir, ".node-version")
		writeTestFile(t, nvPath, "\n   \n# project node version\n  # indented comment\n  v22.11.0  \n20.0.0\n")

		got, err := toolchain.DetectVersionSpec(dir, "")
		if err != nil {
			t.Fatalf("DetectVersionSpec (.node-version) unexpected error: %v", err)
		}
		assertDetected(t, got, "v22.11.0", toolchain.SourceNodeVersion, nvPath)

		dir2 := t.TempDir()
		nvmrcPath := filepath.Join(dir2, ".nvmrc")
		writeTestFile(t, nvmrcPath, "\r\n# nvm config\n\t\n  lts/iron \r\n")

		got2, err := toolchain.DetectVersionSpec(dir2, "")
		if err != nil {
			t.Fatalf("DetectVersionSpec (.nvmrc) unexpected error: %v", err)
		}
		assertDetected(t, got2, "lts/iron", toolchain.SourceNVMRC, nvmrcPath)

		// Comment-only .node-version falls through to .nvmrc in same directory.
		dir3 := t.TempDir()
		writeTestFile(t, filepath.Join(dir3, ".node-version"), "# only a comment\n\n")
		nvmrc3 := filepath.Join(dir3, ".nvmrc")
		writeTestFile(t, nvmrc3, "20.18.1\n")

		got3, err := toolchain.DetectVersionSpec(dir3, "")
		if err != nil {
			t.Fatalf("DetectVersionSpec (fallthrough) unexpected error: %v", err)
		}
		assertDetected(t, got3, "20.18.1", toolchain.SourceNVMRC, nvmrc3)
	})

	t.Run("falls back to defaultVersionFile when no ancestor file exists", func(t *testing.T) {
		workDir := filepath.Join(t.TempDir(), "empty-project")
		mkdirAll(t, workDir)
		defaultFile := filepath.Join(t.TempDir(), "default-version")
		writeTestFile(t, defaultFile, "# global default\n20.18.1\n")

		got, err := toolchain.DetectVersionSpec(workDir, defaultFile)
		if err != nil {
			t.Fatalf("DetectVersionSpec unexpected error: %v", err)
		}
		assertDetected(t, got, "20.18.1", toolchain.SourceGlobalDefault, defaultFile)
	})

	t.Run("falls back to SourceLatestLTS when neither ancestor nor default file exists", func(t *testing.T) {
		workDir := filepath.Join(t.TempDir(), "empty-project")
		mkdirAll(t, workDir)
		missingDefault := filepath.Join(t.TempDir(), "does-not-exist")

		got, err := toolchain.DetectVersionSpec(workDir, missingDefault)
		if err != nil {
			t.Fatalf("DetectVersionSpec unexpected error: %v", err)
		}
		assertDetected(t, got, "lts", toolchain.SourceLatestLTS, "")

		got2, err := toolchain.DetectVersionSpec(workDir, "")
		if err != nil {
			t.Fatalf("DetectVersionSpec (empty default path) unexpected error: %v", err)
		}
		assertDetected(t, got2, "lts", toolchain.SourceLatestLTS, "")
	})

	t.Run("malformed package.json returns error", func(t *testing.T) {
		dir := t.TempDir()
		writeTestFile(t, filepath.Join(dir, "package.json"), `{"name": "broken", "engines": `)

		if _, err := toolchain.DetectVersionSpec(dir, ""); err == nil {
			t.Fatalf("DetectVersionSpec with malformed package.json succeeded, want error")
		}
	})
}

func TestWriteVersionFile(t *testing.T) {
	t.Run("creates parent dirs, strips leading v, writes newline, no temp leftovers", func(t *testing.T) {
		base := t.TempDir()
		targetDir := filepath.Join(base, "nested", "dir")
		targetPath := filepath.Join(targetDir, ".node-version")

		if err := toolchain.WriteVersionFile(targetPath, "  v22.11.0  "); err != nil {
			t.Fatalf("WriteVersionFile unexpected error: %v", err)
		}

		data, err := os.ReadFile(targetPath)
		if err != nil {
			t.Fatalf("ReadFile(%s): %v", targetPath, err)
		}
		if string(data) != "22.11.0\n" {
			t.Fatalf("file content = %q, want %q", string(data), "22.11.0\n")
		}
		assertDirEntryNames(t, targetDir, []string{".node-version"})
	})

	t.Run("overwrites existing version file atomically without temp leftovers", func(t *testing.T) {
		dir := t.TempDir()
		targetPath := filepath.Join(dir, "default-version")

		if err := toolchain.WriteVersionFile(targetPath, "20.18.0"); err != nil {
			t.Fatalf("initial WriteVersionFile unexpected error: %v", err)
		}
		if err := toolchain.WriteVersionFile(targetPath, "v22.12.0"); err != nil {
			t.Fatalf("overwrite WriteVersionFile unexpected error: %v", err)
		}

		data, err := os.ReadFile(targetPath)
		if err != nil {
			t.Fatalf("ReadFile: %v", err)
		}
		if string(data) != "22.12.0\n" {
			t.Fatalf("file content = %q, want %q", string(data), "22.12.0\n")
		}
		assertDirEntryNames(t, dir, []string{"default-version"})
	})

	t.Run("rejects empty path or empty version", func(t *testing.T) {
		dir := t.TempDir()
		if err := toolchain.WriteVersionFile("   ", "22.11.0"); err == nil {
			t.Errorf("WriteVersionFile with empty path succeeded, want error")
		}
		for _, badVer := range []string{"", "   ", "v", " v "} {
			if err := toolchain.WriteVersionFile(filepath.Join(dir, ".node-version"), badVer); err == nil {
				t.Errorf("WriteVersionFile with version %q succeeded, want error", badVer)
			}
		}
	})
}

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("MkdirAll(%s): %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("WriteFile(%s): %v", path, err)
	}
}

func mkdirAll(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("MkdirAll(%s): %v", dir, err)
	}
}

func assertDetected(t *testing.T, got *toolchain.DetectedVersion, wantSpec string, wantSource toolchain.VersionSource, wantPath string) {
	t.Helper()
	if got == nil {
		t.Fatalf("DetectedVersion is nil, want spec=%q source=%q path=%q", wantSpec, wantSource, wantPath)
	}
	if got.Spec != wantSpec {
		t.Errorf("DetectedVersion.Spec = %q, want %q", got.Spec, wantSpec)
	}
	if got.Source != wantSource {
		t.Errorf("DetectedVersion.Source = %q, want %q", got.Source, wantSource)
	}
	if filepath.Clean(got.SourcePath) != filepath.Clean(wantPath) && !(got.SourcePath == "" && wantPath == "") {
		t.Errorf("DetectedVersion.SourcePath = %q, want %q", got.SourcePath, wantPath)
	}
}

func assertDirEntryNames(t *testing.T, dir string, want []string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir(%s): %v", dir, err)
	}
	var got []string
	for _, e := range entries {
		got = append(got, e.Name())
	}
	if len(got) != len(want) {
		t.Fatalf("dir %s entries = %v, want %v", dir, got, want)
	}
	wantSet := make(map[string]bool, len(want))
	for _, w := range want {
		wantSet[w] = true
	}
	for _, g := range got {
		if !wantSet[g] {
			t.Fatalf("unexpected entry %q in dir %s (entries=%v, want=%v)", g, dir, got, want)
		}
		if strings.Contains(g, ".tmp-") {
			t.Fatalf("found leftover temp file %q in %s", g, dir)
		}
	}
}
