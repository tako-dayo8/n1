package registry

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/tako-dayo8/n1/internal/config"
)

const (
	// AbbreviatedAcceptHeader requests npm abbreviated package metadata to
	// minimize payload size during dependency resolution.
	AbbreviatedAcceptHeader = "application/vnd.npm.install-v1+json"

	defaultHTTPTimeout = 60 * time.Second
	maxMetadataBytes   = 64 << 20 // 64 MiB
)

// ErrPackageNotFound is returned when the registry responds with HTTP 404 for a package.
var ErrPackageNotFound = errors.New("package not found")

var defaultHTTPClient = &http.Client{Timeout: defaultHTTPTimeout}

// Dist holds tarball download and integrity metadata for a package version.
type Dist struct {
	Tarball   string `json:"tarball"`
	Shasum    string `json:"shasum,omitempty"`
	Integrity string `json:"integrity,omitempty"`
}

// EffectiveIntegrity returns the SRI integrity string for the distribution.
// It prefers Dist.Integrity and falls back to converting a 20-byte hex SHA-1
// Dist.Shasum into a "sha1-<base64>" SRI digest.
func (d Dist) EffectiveIntegrity() string {
	if integrity := strings.TrimSpace(d.Integrity); integrity != "" {
		return integrity
	}
	shasum := strings.TrimSpace(d.Shasum)
	if shasum == "" {
		return ""
	}
	raw, err := hex.DecodeString(shasum)
	if err != nil || len(raw) != 20 {
		return ""
	}
	return "sha1-" + base64.StdEncoding.EncodeToString(raw)
}

// PeerDepMeta holds optional metadata for a peer dependency declaration.
type PeerDepMeta struct {
	Optional bool `json:"optional,omitempty" toml:"optional,omitempty"`
}

// VersionMeta describes a single published version of an npm package.
type VersionMeta struct {
	Name                 string                 `json:"name"`
	Version              string                 `json:"version"`
	Dependencies         map[string]string      `json:"dependencies,omitempty"`
	OptionalDependencies map[string]string      `json:"optionalDependencies,omitempty"`
	PeerDependencies     map[string]string      `json:"peerDependencies,omitempty"`
	PeerDependenciesMeta map[string]PeerDepMeta `json:"peerDependenciesMeta,omitempty"`
	OS                   []string               `json:"os,omitempty"`
	CPU                  []string               `json:"cpu,omitempty"`
	Libc                 []string               `json:"libc,omitempty"`
	Dist                 Dist                   `json:"dist"`
	Bin                  map[string]string      `json:"-"`
}

// UnmarshalJSON decodes a VersionMeta object, normalizing the polymorphic npm
// "bin", "dependencies", "optionalDependencies", "peerDependencies",
// "peerDependenciesMeta", "os", "cpu", and "libc" fields.
func (v *VersionMeta) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if bytes.Equal(trimmed, []byte("null")) {
		return nil
	}

	var raw struct {
		Name                 string          `json:"name"`
		Version              string          `json:"version"`
		Dependencies         json.RawMessage `json:"dependencies"`
		OptionalDependencies json.RawMessage `json:"optionalDependencies"`
		PeerDependencies     json.RawMessage `json:"peerDependencies"`
		PeerDependenciesMeta json.RawMessage `json:"peerDependenciesMeta"`
		OS                   json.RawMessage `json:"os"`
		CPU                  json.RawMessage `json:"cpu"`
		Libc                 json.RawMessage `json:"libc"`
		Dist                 Dist            `json:"dist"`
		Bin                  json.RawMessage `json:"bin"`
	}
	if err := json.Unmarshal(trimmed, &raw); err != nil {
		return err
	}

	deps, err := parseDependencies(raw.Dependencies)
	if err != nil {
		return err
	}

	optDeps, err := parseDependencies(raw.OptionalDependencies)
	if err != nil {
		return err
	}

	peerDeps, err := parseDependencies(raw.PeerDependencies)
	if err != nil {
		return err
	}

	peerDepsMeta := parsePeerDependenciesMeta(raw.PeerDependenciesMeta)

	osList, err := parseStringOrSlice(raw.OS)
	if err != nil {
		return fmt.Errorf("unmarshal os: %w", err)
	}

	cpuList, err := parseStringOrSlice(raw.CPU)
	if err != nil {
		return fmt.Errorf("unmarshal cpu: %w", err)
	}

	libcList, err := parseStringOrSlice(raw.Libc)
	if err != nil {
		return fmt.Errorf("unmarshal libc: %w", err)
	}

	binMap, err := parseBin(raw.Bin, raw.Name)
	if err != nil {
		return err
	}

	*v = VersionMeta{
		Name:                 raw.Name,
		Version:              raw.Version,
		Dependencies:         deps,
		OptionalDependencies: optDeps,
		PeerDependencies:     peerDeps,
		PeerDependenciesMeta: peerDepsMeta,
		OS:                   osList,
		CPU:                  cpuList,
		Libc:                 libcList,
		Dist:                 raw.Dist,
		Bin:                  binMap,
	}
	return nil
}

func parsePeerDependenciesMeta(raw json.RawMessage) map[string]PeerDepMeta {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) || trimmed[0] != '{' {
		return nil
	}

	var rawMap map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &rawMap); err != nil {
		return nil
	}

	out := make(map[string]PeerDepMeta)
	for name, entryRaw := range rawMap {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		entryTrimmed := bytes.TrimSpace(entryRaw)
		if len(entryTrimmed) == 0 || entryTrimmed[0] != '{' {
			continue
		}
		var meta PeerDepMeta
		if err := json.Unmarshal(entryTrimmed, &meta); err != nil {
			continue
		}
		if meta.Optional {
			out[name] = PeerDepMeta{Optional: true}
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func parseStringOrSlice(raw json.RawMessage) ([]string, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, nil
	}

	switch trimmed[0] {
	case '"':
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return nil, err
		}
		s = strings.TrimSpace(s)
		if s == "" {
			return nil, nil
		}
		return []string{s}, nil

	case '[':
		var arr []string
		if err := json.Unmarshal(trimmed, &arr); err != nil {
			return nil, err
		}
		out := make([]string, 0, len(arr))
		for _, item := range arr {
			item = strings.TrimSpace(item)
			if item == "" {
				continue
			}
			out = append(out, item)
		}
		if len(out) == 0 {
			return nil, nil
		}
		return out, nil

	default:
		return nil, fmt.Errorf("expected string or array of strings, got %s", string(trimmed))
	}
}

func parseDependencies(raw json.RawMessage) (map[string]string, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, nil
	}
	if trimmed[0] == '[' {
		var arr []json.RawMessage
		if err := json.Unmarshal(trimmed, &arr); err != nil {
			return nil, fmt.Errorf("unmarshal dependencies: %w", err)
		}
		if len(arr) == 0 {
			return nil, nil
		}
		return nil, errors.New("unmarshal dependencies: expected object, got non-empty array")
	}
	var deps map[string]string
	if err := json.Unmarshal(trimmed, &deps); err != nil {
		return nil, fmt.Errorf("unmarshal dependencies: %w", err)
	}
	return deps, nil
}

func parseBin(raw json.RawMessage, pkgName string) (map[string]string, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, nil
	}

	switch trimmed[0] {
	case '"':
		var binPath string
		if err := json.Unmarshal(trimmed, &binPath); err != nil {
			return nil, fmt.Errorf("unmarshal bin string: %w", err)
		}
		binPath = strings.TrimSpace(binPath)
		if binPath == "" {
			return nil, nil
		}
		return map[string]string{DefaultBinName(pkgName): binPath}, nil

	case '{':
		var rawMap map[string]string
		if err := json.Unmarshal(trimmed, &rawMap); err != nil {
			return nil, fmt.Errorf("unmarshal bin object: %w", err)
		}
		cleaned := make(map[string]string, len(rawMap))
		for k, val := range rawMap {
			k = strings.TrimSpace(k)
			val = strings.TrimSpace(val)
			if k == "" || val == "" {
				continue
			}
			cleaned[k] = val
		}
		if len(cleaned) == 0 {
			return nil, nil
		}
		return cleaned, nil

	case '[':
		var arr []json.RawMessage
		if err := json.Unmarshal(trimmed, &arr); err != nil {
			return nil, fmt.Errorf("unmarshal bin array: %w", err)
		}
		if len(arr) == 0 {
			return nil, nil
		}
		return nil, errors.New("unmarshal bin: unsupported non-empty array")

	default:
		return nil, fmt.Errorf("unmarshal bin: unsupported JSON value %s", string(trimmed))
	}
}

// PackageMeta represents npm abbreviated package metadata for a single package.
type PackageMeta struct {
	Name     string                 `json:"name"`
	DistTags map[string]string      `json:"dist-tags,omitempty"`
	Versions map[string]VersionMeta `json:"versions"`
}

// UnmarshalJSON decodes PackageMeta and ensures each VersionMeta has its Name
// populated from PackageMeta.Name (re-normalizing string bin entries if needed).
func (p *PackageMeta) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if bytes.Equal(trimmed, []byte("null")) {
		return nil
	}

	meta, err := unmarshalPackageMeta(trimmed, "")
	if err != nil {
		return err
	}
	*p = meta
	return nil
}

func unmarshalPackageMeta(data []byte, fallbackName string) (PackageMeta, error) {
	type packageMetaAlias PackageMeta
	var aux packageMetaAlias
	if err := json.Unmarshal(data, &aux); err != nil {
		return PackageMeta{}, err
	}
	meta := PackageMeta(aux)
	normalizePackageMeta(&meta, fallbackName)
	return meta, nil
}

func normalizePackageMeta(meta *PackageMeta, fallbackName string) {
	if meta == nil {
		return
	}
	pkgName := strings.TrimSpace(meta.Name)
	if pkgName == "" {
		pkgName = strings.TrimSpace(fallbackName)
		if pkgName != "" {
			meta.Name = pkgName
		}
	}

	for ver, vm := range meta.Versions {
		changed := false
		if strings.TrimSpace(vm.Name) == "" && pkgName != "" {
			vm.Name = pkgName
			changed = true
		}
		if len(vm.Bin) == 1 {
			if target, ok := vm.Bin[""]; ok {
				binName := DefaultBinName(vm.Name)
				if binName != "" && target != "" {
					vm.Bin = map[string]string{binName: target}
				} else {
					vm.Bin = nil
				}
				changed = true
			}
		}
		if changed {
			meta.Versions[ver] = vm
		}
	}
}

// DefaultBinName returns the default executable name for an npm package when
// package.json declares "bin" as a string (e.g. "@scope/pkg" -> "pkg", "pkg" -> "pkg").
func DefaultBinName(pkgName string) string {
	name := strings.TrimSpace(pkgName)
	if strings.HasPrefix(name, "@") {
		if _, after, ok := strings.Cut(name, "/"); ok {
			return strings.TrimSpace(after)
		}
	}
	return name
}

// EncodeRegistryPath encodes an npm package name for use in a registry URL path.
// Scoped packages are encoded as "@<escaped-scope>%2f<escaped-name>" (e.g.
// "@types/node" -> "@types%2fnode"); unscoped names are path-escaped.
func EncodeRegistryPath(pkgName string) string {
	name := strings.TrimSpace(pkgName)
	if name == "" {
		return ""
	}
	if strings.HasPrefix(name, "@") {
		if scope, pkg, ok := strings.Cut(name[1:], "/"); ok {
			return "@" + url.PathEscape(scope) + "%2f" + url.PathEscape(pkg)
		}
	}
	return url.PathEscape(name)
}

// Client fetches npm abbreviated package metadata with ETag caching and
// downloads package tarballs.
type Client struct {
	RegistryURL string
	CacheDir    string
	HTTPClient  *http.Client

	mu       sync.Mutex
	pkgLocks map[string]*sync.Mutex
}

// NewClient creates a new npm registry client. When registryURL is empty, it
// defaults to config.DefaultRegistry.
func NewClient(registryURL, cacheDir string) *Client {
	reg := strings.TrimRight(strings.TrimSpace(registryURL), "/")
	if reg == "" {
		reg = config.DefaultRegistry
	}
	return &Client{
		RegistryURL: reg,
		CacheDir:    strings.TrimSpace(cacheDir),
		HTTPClient:  &http.Client{Timeout: defaultHTTPTimeout},
		pkgLocks:    make(map[string]*sync.Mutex),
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

func (c *Client) lockPackage(key string) func() {
	c.mu.Lock()
	if c.pkgLocks == nil {
		c.pkgLocks = make(map[string]*sync.Mutex)
	}
	pm, ok := c.pkgLocks[key]
	if !ok {
		pm = &sync.Mutex{}
		c.pkgLocks[key] = pm
	}
	c.mu.Unlock()

	pm.Lock()
	return pm.Unlock
}

// FetchPackageMeta retrieves abbreviated metadata for pkgName from the npm
// registry, using ETag conditional requests (If-None-Match / 304 Not Modified)
// and falling back to cached metadata on transport errors when available.
func (c *Client) FetchPackageMeta(ctx context.Context, pkgName string) (*PackageMeta, error) {
	if c == nil {
		return nil, errors.New("registry client is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}

	name := strings.TrimSpace(pkgName)
	if name == "" {
		return nil, errors.New("package name must not be empty")
	}
	encodedName := config.EncodePackageName(name)
	if encodedName == "." || encodedName == ".." || strings.ContainsAny(encodedName, `/\`) {
		return nil, fmt.Errorf("invalid package name %q", pkgName)
	}

	unlock := c.lockPackage(encodedName)
	defer unlock()

	var (
		jsonCachePath string
		etagCachePath string
		cachedMeta    *PackageMeta
		cachedETag    string
	)
	if cacheDir := strings.TrimSpace(c.CacheDir); cacheDir != "" {
		jsonCachePath = filepath.Join(cacheDir, encodedName+".json")
		etagCachePath = filepath.Join(cacheDir, encodedName+".etag")

		if meta, err := readCachedPackageMeta(jsonCachePath, name); err == nil {
			cachedMeta = meta
			if etagBytes, err := os.ReadFile(etagCachePath); err == nil {
				cachedETag = strings.TrimSpace(string(etagBytes))
			}
		}
	}

	endpoint := c.registryURL() + "/" + EncodeRegistryPath(name)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("create request for %s: %w", endpoint, err)
	}
	req.Header.Set("Accept", AbbreviatedAcceptHeader)
	if cachedMeta != nil && cachedETag != "" {
		req.Header.Set("If-None-Match", cachedETag)
	}

	resp, err := c.httpClient().Do(req)
	if err != nil {
		if !errors.Is(ctx.Err(), context.Canceled) && cachedMeta != nil {
			return cachedMeta, nil
		}
		return nil, fmt.Errorf("fetch package metadata for %q (%s): %w", name, endpoint, err)
	}
	defer resp.Body.Close()

	switch resp.StatusCode {
	case http.StatusNotModified:
		_, _ = io.Copy(io.Discard, resp.Body)
		if cachedMeta == nil {
			return nil, fmt.Errorf("fetch package metadata for %q (%s): received 304 Not Modified without valid cache", name, endpoint)
		}
		if etagCachePath != "" {
			if newETag := strings.TrimSpace(resp.Header.Get("ETag")); newETag != "" && newETag != cachedETag {
				if err := writeFileAtomic(etagCachePath, []byte(newETag), 0o644); err != nil {
					return nil, fmt.Errorf("update metadata etag cache %s: %w", etagCachePath, err)
				}
			}
		}
		return cachedMeta, nil

	case http.StatusOK:
		body, err := io.ReadAll(io.LimitReader(resp.Body, maxMetadataBytes+1))
		if err != nil {
			return nil, fmt.Errorf("read package metadata for %q (%s): %w", name, endpoint, err)
		}
		if int64(len(body)) > maxMetadataBytes {
			return nil, fmt.Errorf("package metadata for %q (%s) exceeds limit of %d bytes", name, endpoint, maxMetadataBytes)
		}

		meta, err := parsePackageMeta(body, name)
		if err != nil {
			return nil, fmt.Errorf("parse package metadata for %q (%s): %w", name, endpoint, err)
		}

		if jsonCachePath != "" {
			if err := writeFileAtomic(jsonCachePath, body, 0o644); err != nil {
				return nil, fmt.Errorf("write metadata cache %s: %w", jsonCachePath, err)
			}
			if etag := strings.TrimSpace(resp.Header.Get("ETag")); etag != "" {
				if err := writeFileAtomic(etagCachePath, []byte(etag), 0o644); err != nil {
					return nil, fmt.Errorf("write metadata etag cache %s: %w", etagCachePath, err)
				}
			} else {
				_ = os.Remove(etagCachePath)
			}
		}
		return meta, nil

	case http.StatusNotFound:
		_, _ = io.Copy(io.Discard, resp.Body)
		return nil, fmt.Errorf("fetch package metadata for %q (%s): %w", name, endpoint, ErrPackageNotFound)

	default:
		_, _ = io.Copy(io.Discard, resp.Body)
		return nil, fmt.Errorf("fetch package metadata for %q (%s): unexpected HTTP status %s", name, endpoint, resp.Status)
	}
}

// FetchVersionMeta retrieves the manifest for a specific published version of
// pkgName from the npm registry. Because published version manifests are
// immutable, valid cached files under <CacheDir>/versions/ are returned
// directly without making a network request.
func (c *Client) FetchVersionMeta(ctx context.Context, pkgName, version string) (*VersionMeta, error) {
	if c == nil {
		return nil, errors.New("registry client is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}

	if strings.ContainsAny(pkgName, "\x00\r\n") {
		return nil, fmt.Errorf("invalid package name %q", pkgName)
	}
	name := strings.TrimSpace(pkgName)
	if name == "" {
		return nil, errors.New("package name must not be empty")
	}
	encodedName := config.EncodePackageName(name)
	if encodedName == "." || encodedName == ".." || strings.ContainsAny(encodedName, `/\`) {
		return nil, fmt.Errorf("invalid package name %q", pkgName)
	}

	if strings.ContainsAny(version, "\x00\r\n") {
		return nil, fmt.Errorf("invalid package version %q", version)
	}
	ver := strings.TrimSpace(version)
	if ver == "" {
		return nil, errors.New("package version must not be empty")
	}
	if ver == "." || strings.Contains(ver, "..") || strings.ContainsAny(ver, `/\`) {
		return nil, fmt.Errorf("invalid package version %q", version)
	}

	unlock := c.lockPackage("version:" + encodedName + "@" + ver)
	defer unlock()

	var cachePath string
	if cacheDir := strings.TrimSpace(c.CacheDir); cacheDir != "" {
		cachePath = filepath.Join(cacheDir, "versions", fmt.Sprintf("%s@%s.json", encodedName, ver))
		if vm, err := readCachedVersionMeta(cachePath, name, ver); err == nil {
			return vm, nil
		} else if !errors.Is(err, os.ErrNotExist) {
			_ = os.Remove(cachePath)
		}
	}

	endpoint := c.registryURL() + "/" + EncodeRegistryPath(name) + "/" + url.PathEscape(ver)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("create request for %s: %w", endpoint, err)
	}
	req.Header.Set("Accept", AbbreviatedAcceptHeader)

	resp, err := c.httpClient().Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch version metadata for %q@%s (%s): %w", name, ver, endpoint, err)
	}
	defer resp.Body.Close()

	switch resp.StatusCode {
	case http.StatusOK:
		body, err := io.ReadAll(io.LimitReader(resp.Body, maxMetadataBytes+1))
		if err != nil {
			return nil, fmt.Errorf("read version metadata for %q@%s (%s): %w", name, ver, endpoint, err)
		}
		if int64(len(body)) > maxMetadataBytes {
			return nil, fmt.Errorf("version metadata for %q@%s (%s) exceeds limit of %d bytes", name, ver, endpoint, maxMetadataBytes)
		}

		vm, err := parseVersionMeta(body, name, ver)
		if err != nil {
			return nil, fmt.Errorf("parse version metadata for %q@%s (%s): %w", name, ver, endpoint, err)
		}

		if cachePath != "" {
			_ = writeFileAtomic(cachePath, body, 0o644)
		}
		return vm, nil

	case http.StatusNotFound:
		_, _ = io.Copy(io.Discard, resp.Body)
		return nil, fmt.Errorf("fetch version metadata for %q@%s (%s): %w", name, ver, endpoint, ErrPackageNotFound)

	default:
		_, _ = io.Copy(io.Discard, resp.Body)
		return nil, fmt.Errorf("fetch version metadata for %q@%s (%s): unexpected HTTP status %s", name, ver, endpoint, resp.Status)
	}
}

// DownloadTarball streams a package tarball from tarballURL into destPath.
// HTTP 200 is required; on error any partial destination file is closed and removed.
func (c *Client) DownloadTarball(ctx context.Context, tarballURL, destPath string) error {
	if c == nil {
		return errors.New("registry client is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}

	rawURL := strings.TrimSpace(tarballURL)
	if rawURL == "" {
		return errors.New("tarball URL must not be empty")
	}
	dest := strings.TrimSpace(destPath)
	if dest == "" {
		return errors.New("destination path must not be empty")
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return fmt.Errorf("create request for %s: %w", rawURL, err)
	}

	resp, err := c.httpClient().Do(req)
	if err != nil {
		return fmt.Errorf("download tarball %s: %w", rawURL, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, resp.Body)
		return fmt.Errorf("download tarball %s: unexpected HTTP status %s", rawURL, resp.Status)
	}

	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return fmt.Errorf("create directory for %s: %w", dest, err)
	}

	f, err := os.OpenFile(dest, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return fmt.Errorf("create tarball file %s: %w", dest, err)
	}

	if _, err := io.Copy(f, resp.Body); err != nil {
		_ = f.Close()
		_ = os.Remove(dest)
		return fmt.Errorf("write tarball %s: %w", dest, err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(dest)
		return fmt.Errorf("close tarball %s: %w", dest, err)
	}
	return nil
}

func readCachedPackageMeta(cachePath, fallbackName string) (*PackageMeta, error) {
	data, err := os.ReadFile(cachePath)
	if err != nil {
		return nil, err
	}
	return parsePackageMeta(data, fallbackName)
}

func readCachedVersionMeta(cachePath, fallbackName, fallbackVersion string) (*VersionMeta, error) {
	data, err := os.ReadFile(cachePath)
	if err != nil {
		return nil, err
	}
	return parseVersionMeta(data, fallbackName, fallbackVersion)
}

func parseVersionMeta(data []byte, fallbackName, fallbackVersion string) (*VersionMeta, error) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, errors.New("expected JSON object")
	}

	var vm VersionMeta
	if err := json.Unmarshal(trimmed, &vm); err != nil {
		return nil, err
	}
	normalizeVersionMeta(&vm, fallbackName, fallbackVersion)
	return &vm, nil
}

func normalizeVersionMeta(vm *VersionMeta, fallbackName, fallbackVersion string) {
	if vm == nil {
		return
	}
	if strings.TrimSpace(vm.Name) == "" {
		if name := strings.TrimSpace(fallbackName); name != "" {
			vm.Name = name
		}
	}
	if strings.TrimSpace(vm.Version) == "" {
		if ver := strings.TrimSpace(fallbackVersion); ver != "" {
			vm.Version = ver
		}
	}
	if len(vm.Bin) == 1 {
		if target, ok := vm.Bin[""]; ok {
			binName := DefaultBinName(vm.Name)
			if binName != "" && target != "" {
				vm.Bin = map[string]string{binName: target}
			} else {
				vm.Bin = nil
			}
		}
	}
}

func parsePackageMeta(data []byte, fallbackName string) (*PackageMeta, error) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, errors.New("expected JSON object")
	}

	meta, err := unmarshalPackageMeta(trimmed, fallbackName)
	if err != nil {
		return nil, err
	}
	return &meta, nil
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
