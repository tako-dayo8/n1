package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	// DefaultNodeMirror is the default base URL for Node.js distributions.
	DefaultNodeMirror = "https://nodejs.org/dist"
	// DefaultRegistry is the default base URL for the npm registry.
	DefaultRegistry = "https://registry.npmjs.org"
	// DefaultReleaseBaseURL is the default base URL for n1 GitHub Releases.
	DefaultReleaseBaseURL = "https://github.com/tako-dayo8/n1/releases"

	// EnvHome is the environment variable overriding the n1 home directory.
	EnvHome = "N1_HOME"
	// EnvNodeMirror is the environment variable overriding the Node.js mirror URL.
	EnvNodeMirror = "N1_NODE_MIRROR"
	// EnvRegistry is the environment variable overriding the npm registry URL.
	EnvRegistry = "N1_REGISTRY"
	// EnvReleaseBaseURL is the environment variable overriding the n1 release base URL.
	EnvReleaseBaseURL = "N1_RELEASE_BASE_URL"
)

// Config holds resolved runtime paths and endpoint URLs for n1.
type Config struct {
	Home           string // Resolved N1_HOME (default: <UserHomeDir>/.n1), cleaned absolute path
	NodeMirror     string // Resolved N1_NODE_MIRROR (trailing slash trimmed)
	Registry       string // Resolved N1_REGISTRY (trailing slash trimmed)
	ReleaseBaseURL string // Resolved N1_RELEASE_BASE_URL (trailing slash trimmed)
}

// Load resolves Config from environment variables and defaults.
func Load() (*Config, error) {
	home := strings.TrimSpace(os.Getenv(EnvHome))
	if home == "" {
		userHome, err := os.UserHomeDir()
		if err != nil {
			return nil, fmt.Errorf("resolve user home directory: %w", err)
		}
		home = filepath.Join(userHome, ".n1")
	}

	absHome, err := filepath.Abs(home)
	if err != nil {
		return nil, fmt.Errorf("resolve %s absolute path: %w", EnvHome, err)
	}
	home = filepath.Clean(absHome)

	return &Config{
		Home:           home,
		NodeMirror:     resolveURL(os.Getenv(EnvNodeMirror), DefaultNodeMirror),
		Registry:       resolveURL(os.Getenv(EnvRegistry), DefaultRegistry),
		ReleaseBaseURL: resolveURL(os.Getenv(EnvReleaseBaseURL), DefaultReleaseBaseURL),
	}, nil
}

func resolveURL(raw, fallback string) string {
	u := strings.TrimSpace(raw)
	if u == "" {
		u = fallback
	}
	return strings.TrimRight(u, "/")
}

// BinDir returns the directory containing the n1 binary and shims.
func (c *Config) BinDir() string {
	return filepath.Join(c.Home, "bin")
}

// ToolchainsDir returns the directory storing unpacked Node.js toolchains.
func (c *Config) ToolchainsDir() string {
	return filepath.Join(c.Home, "toolchains")
}

// CacheDir returns the root cache directory.
func (c *Config) CacheDir() string {
	return filepath.Join(c.Home, "cache")
}

// MetadataCacheDir returns the npm abbreviated metadata cache directory.
func (c *Config) MetadataCacheDir() string {
	return filepath.Join(c.CacheDir(), "metadata")
}

// StoreDir returns the unpacked package store directory.
func (c *Config) StoreDir() string {
	return filepath.Join(c.CacheDir(), "store")
}

// XCacheDir returns the temporary isolated execution cache directory for n1x.
func (c *Config) XCacheDir() string {
	return filepath.Join(c.CacheDir(), "x")
}

// TmpDir returns the temporary staging directory on the same filesystem as Home.
func (c *Config) TmpDir() string {
	return filepath.Join(c.Home, "tmp")
}

// GlobalDir returns the root directory for globally installed packages and metadata.
func (c *Config) GlobalDir() string {
	return filepath.Join(c.Home, "global")
}

// GlobalPackagesDir returns the directory storing isolated global package installations.
func (c *Config) GlobalPackagesDir() string {
	return filepath.Join(c.GlobalDir(), "packages")
}

// GlobalManifestFile returns the path to the global packages manifest file.
func (c *Config) GlobalManifestFile() string {
	return filepath.Join(c.GlobalDir(), "packages.toml")
}

// DefaultVersionFile returns the path to the global default Node.js version file.
func (c *Config) DefaultVersionFile() string {
	return filepath.Join(c.Home, "default-version")
}

// NodeIndexCacheFile returns the path to the cached Node.js distribution index file.
func (c *Config) NodeIndexCacheFile() string {
	return filepath.Join(c.CacheDir(), "node-index.json")
}

// EnsureDirs creates all required directories under Home with mode 0755.
// It is idempotent and safe to call multiple times.
func (c *Config) EnsureDirs() error {
	if c == nil || strings.TrimSpace(c.Home) == "" {
		return errors.New("config home directory is empty")
	}

	dirs := []string{
		c.Home,
		c.BinDir(),
		c.ToolchainsDir(),
		c.CacheDir(),
		c.MetadataCacheDir(),
		c.StoreDir(),
		c.XCacheDir(),
		c.TmpDir(),
		c.GlobalDir(),
		c.GlobalPackagesDir(),
	}

	for _, dir := range dirs {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("create directory %s: %w", dir, err)
		}
	}

	return nil
}

// EncodePackageName normalizes a package name for safe filesystem storage by
// replacing "/" with "+" (e.g. "@types/node" -> "@types+node").
func EncodePackageName(name string) string {
	return strings.ReplaceAll(name, "/", "+")
}

// DecodePackageName reverses EncodePackageName for scoped packages by replacing
// the first "+" with "/" when the name starts with "@".
func DecodePackageName(encoded string) string {
	if strings.HasPrefix(encoded, "@") {
		return strings.Replace(encoded, "+", "/", 1)
	}
	return encoded
}
