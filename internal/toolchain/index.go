package toolchain

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// IndexCacheTTL is the duration for which a cached Node.js index.json is considered fresh.
const IndexCacheTTL = time.Hour

// LTSName represents the "lts" field in Node.js index.json, which is either
// JSON false (non-LTS release) or a string codename (e.g. "Jod").
type LTSName string

// UnmarshalJSON decodes both JSON false/null (empty LTSName) and JSON string codenames.
func (l *LTSName) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return errors.New("empty lts field")
	}

	if bytes.Equal(trimmed, []byte("false")) || bytes.Equal(trimmed, []byte("null")) {
		*l = ""
		return nil
	}

	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return fmt.Errorf("unmarshal lts string: %w", err)
		}
		*l = LTSName(s)
		return nil
	}

	return fmt.Errorf("invalid lts field value: %s", string(trimmed))
}

// IsLTS reports whether this release belongs to an LTS line.
func (l LTSName) IsLTS() bool {
	return strings.TrimSpace(string(l)) != ""
}

// Release represents a single entry in Node.js dist/index.json.
type Release struct {
	Version string   `json:"version"`
	Date    string   `json:"date"`
	LTS     LTSName  `json:"lts"`
	Files   []string `json:"files,omitempty"`
}

// CleanVersion returns the release version with any leading "v" removed.
func (r Release) CleanVersion() string {
	return strings.TrimPrefix(strings.TrimSpace(r.Version), "v")
}

type indexMeta struct {
	ETag      string `json:"etag"`
	FetchedAt string `json:"fetched_at"`
}

// FetchIndex fetches the Node.js release index from <mirrorURL>/index.json,
// using cachePath and a sidecar metadata file (cachePath + ".meta") for TTL
// caching, ETag conditional requests, and offline stale-cache fallback.
func FetchIndex(ctx context.Context, client *http.Client, mirrorURL, cachePath string, forceRefresh bool) ([]Release, error) {
	baseURL := strings.TrimRight(strings.TrimSpace(mirrorURL), "/")
	if baseURL == "" {
		return nil, errors.New("mirror URL is empty")
	}
	if client == nil {
		client = http.DefaultClient
	}

	metaPath := ""
	if cachePath != "" {
		metaPath = cachePath + ".meta"
	}

	var (
		cachedReleases []Release
		hasCache       bool
		cachedETag     string
		fetchedAt      time.Time
		hasValidMeta   bool
	)

	if cachePath != "" {
		if releases, err := readCachedIndex(cachePath); err == nil {
			cachedReleases = releases
			hasCache = true
		}
		if meta, ts, err := readIndexMeta(metaPath); err == nil {
			cachedETag = meta.ETag
			fetchedAt = ts
			hasValidMeta = true
		}
	}

	if !forceRefresh && hasCache && hasValidMeta && time.Since(fetchedAt) < IndexCacheTTL {
		return cachedReleases, nil
	}

	endpoint := baseURL + "/index.json"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("create request for %s: %w", endpoint, err)
	}
	if hasCache && cachedETag != "" {
		req.Header.Set("If-None-Match", cachedETag)
	}

	resp, err := client.Do(req)
	if err != nil {
		if !forceRefresh && hasCache {
			return cachedReleases, nil
		}
		return nil, fmt.Errorf("fetch node index %s: %w", endpoint, err)
	}
	defer resp.Body.Close()

	switch resp.StatusCode {
	case http.StatusNotModified:
		_, _ = io.Copy(io.Discard, resp.Body)
		if !hasCache {
			return nil, fmt.Errorf("fetch node index %s: received 304 Not Modified without valid cache", endpoint)
		}
		if metaPath != "" {
			etag := resp.Header.Get("ETag")
			if etag == "" {
				etag = cachedETag
			}
			if err := writeIndexMeta(metaPath, etag, time.Now().UTC()); err != nil {
				return nil, fmt.Errorf("update node index metadata %s: %w", metaPath, err)
			}
		}
		return cachedReleases, nil

	case http.StatusOK:
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			return nil, fmt.Errorf("read node index response from %s: %w", endpoint, err)
		}
		releases, err := parseIndexJSON(body)
		if err != nil {
			return nil, fmt.Errorf("parse node index from %s: %w", endpoint, err)
		}
		if cachePath != "" {
			if err := writeFileAtomic(cachePath, body, 0o644); err != nil {
				return nil, fmt.Errorf("write node index cache %s: %w", cachePath, err)
			}
			if err := writeIndexMeta(metaPath, resp.Header.Get("ETag"), time.Now().UTC()); err != nil {
				return nil, fmt.Errorf("write node index metadata %s: %w", metaPath, err)
			}
		}
		return releases, nil

	default:
		_, _ = io.Copy(io.Discard, resp.Body)
		return nil, fmt.Errorf("fetch node index %s: unexpected HTTP status %d %s", endpoint, resp.StatusCode, resp.Status)
	}
}

func readCachedIndex(cachePath string) ([]Release, error) {
	data, err := os.ReadFile(cachePath)
	if err != nil {
		return nil, err
	}
	return parseIndexJSON(data)
}

func parseIndexJSON(data []byte) ([]Release, error) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || trimmed[0] != '[' {
		return nil, errors.New("expected JSON array")
	}
	var releases []Release
	if err := json.Unmarshal(trimmed, &releases); err != nil {
		return nil, err
	}
	return releases, nil
}

func readIndexMeta(metaPath string) (*indexMeta, time.Time, error) {
	data, err := os.ReadFile(metaPath)
	if err != nil {
		return nil, time.Time{}, err
	}
	var meta indexMeta
	if err := json.Unmarshal(data, &meta); err != nil {
		return nil, time.Time{}, err
	}
	if strings.TrimSpace(meta.FetchedAt) == "" {
		return nil, time.Time{}, errors.New("missing fetched_at in index metadata")
	}
	ts, err := time.Parse(time.RFC3339, meta.FetchedAt)
	if err != nil {
		return nil, time.Time{}, fmt.Errorf("parse fetched_at: %w", err)
	}
	return &meta, ts, nil
}

func writeIndexMeta(metaPath, etag string, fetchedAt time.Time) error {
	meta := indexMeta{
		ETag:      etag,
		FetchedAt: fetchedAt.UTC().Format(time.RFC3339Nano),
	}
	data, err := json.Marshal(meta)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return writeFileAtomic(metaPath, data, 0o644)
}

func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create directory %s: %w", dir, err)
	}

	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return fmt.Errorf("create temp file in %s: %w", dir, err)
	}
	tmpName := tmp.Name()
	committed := false
	defer func() {
		if !committed {
			_ = os.Remove(tmpName)
		}
	}()

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temp file %s: %w", tmpName, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp file %s: %w", tmpName, err)
	}
	if err := os.Chmod(tmpName, perm); err != nil {
		return fmt.Errorf("chmod temp file %s: %w", tmpName, err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("rename temp file to %s: %w", path, err)
	}
	committed = true
	return nil
}
