package config_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tako-dayo8/n1/internal/config"
)

func TestConstants(t *testing.T) {
	if config.DefaultNodeMirror != "https://nodejs.org/dist" {
		t.Errorf("DefaultNodeMirror = %q, want %q", config.DefaultNodeMirror, "https://nodejs.org/dist")
	}
	if config.DefaultRegistry != "https://registry.npmjs.org" {
		t.Errorf("DefaultRegistry = %q, want %q", config.DefaultRegistry, "https://registry.npmjs.org")
	}
	if config.DefaultReleaseBaseURL != "https://github.com/tako-dayo8/n1/releases" {
		t.Errorf("DefaultReleaseBaseURL = %q, want %q", config.DefaultReleaseBaseURL, "https://github.com/tako-dayo8/n1/releases")
	}
	if config.EnvHome != "N1_HOME" {
		t.Errorf("EnvHome = %q, want %q", config.EnvHome, "N1_HOME")
	}
	if config.EnvNodeMirror != "N1_NODE_MIRROR" {
		t.Errorf("EnvNodeMirror = %q, want %q", config.EnvNodeMirror, "N1_NODE_MIRROR")
	}
	if config.EnvRegistry != "N1_REGISTRY" {
		t.Errorf("EnvRegistry = %q, want %q", config.EnvRegistry, "N1_REGISTRY")
	}
	if config.EnvReleaseBaseURL != "N1_RELEASE_BASE_URL" {
		t.Errorf("EnvReleaseBaseURL = %q, want %q", config.EnvReleaseBaseURL, "N1_RELEASE_BASE_URL")
	}
}

func TestLoadDefaults(t *testing.T) {
	t.Setenv(config.EnvHome, "")
	t.Setenv(config.EnvNodeMirror, "")
	t.Setenv(config.EnvRegistry, "")
	t.Setenv(config.EnvReleaseBaseURL, "")
	if err := os.Unsetenv(config.EnvReleaseBaseURL); err != nil {
		t.Fatalf("os.Unsetenv(%q) failed: %v", config.EnvReleaseBaseURL, err)
	}

	userHome, err := os.UserHomeDir()
	if err != nil {
		t.Fatalf("os.UserHomeDir() failed: %v", err)
	}
	wantHome := filepath.Clean(filepath.Join(userHome, ".n1"))

	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("Load() unexpected error: %v", err)
	}
	if cfg == nil {
		t.Fatal("Load() returned nil config")
	}
	if cfg.Home != wantHome {
		t.Errorf("Home = %q, want %q", cfg.Home, wantHome)
	}
	if !filepath.IsAbs(cfg.Home) {
		t.Errorf("Home = %q, want absolute path", cfg.Home)
	}
	if cfg.NodeMirror != config.DefaultNodeMirror {
		t.Errorf("NodeMirror = %q, want %q", cfg.NodeMirror, config.DefaultNodeMirror)
	}
	if cfg.Registry != config.DefaultRegistry {
		t.Errorf("Registry = %q, want %q", cfg.Registry, config.DefaultRegistry)
	}
	if cfg.ReleaseBaseURL != config.DefaultReleaseBaseURL {
		t.Errorf("ReleaseBaseURL = %q, want %q", cfg.ReleaseBaseURL, config.DefaultReleaseBaseURL)
	}
}

func TestLoadWhitespaceOnlyFallsBackToDefaults(t *testing.T) {
	t.Setenv(config.EnvHome, "   \t\n  ")
	t.Setenv(config.EnvNodeMirror, "  \t ")
	t.Setenv(config.EnvRegistry, "\n   ")
	t.Setenv(config.EnvReleaseBaseURL, " \t\n ")

	userHome, err := os.UserHomeDir()
	if err != nil {
		t.Fatalf("os.UserHomeDir() failed: %v", err)
	}
	wantHome := filepath.Clean(filepath.Join(userHome, ".n1"))

	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("Load() unexpected error: %v", err)
	}
	if cfg.Home != wantHome {
		t.Errorf("Home = %q, want %q", cfg.Home, wantHome)
	}
	if cfg.NodeMirror != config.DefaultNodeMirror {
		t.Errorf("NodeMirror = %q, want %q", cfg.NodeMirror, config.DefaultNodeMirror)
	}
	if cfg.Registry != config.DefaultRegistry {
		t.Errorf("Registry = %q, want %q", cfg.Registry, config.DefaultRegistry)
	}
	if cfg.ReleaseBaseURL != config.DefaultReleaseBaseURL {
		t.Errorf("ReleaseBaseURL = %q, want %q", cfg.ReleaseBaseURL, config.DefaultReleaseBaseURL)
	}
}

func TestLoadCustomOverrides(t *testing.T) {
	t.Run("absolute uncleaned N1_HOME is cleaned", func(t *testing.T) {
		base := t.TempDir()
		rawHome := filepath.Join(base, "sub", "..", "n1-custom") + string(filepath.Separator)
		wantHome := filepath.Join(base, "n1-custom")

		t.Setenv(config.EnvHome, rawHome)
		t.Setenv(config.EnvNodeMirror, "")
		t.Setenv(config.EnvRegistry, "")
		t.Setenv(config.EnvReleaseBaseURL, "")

		cfg, err := config.Load()
		if err != nil {
			t.Fatalf("Load() unexpected error: %v", err)
		}
		if cfg.Home != wantHome {
			t.Errorf("Home = %q, want %q", cfg.Home, wantHome)
		}
		if !filepath.IsAbs(cfg.Home) {
			t.Errorf("Home = %q, want absolute path", cfg.Home)
		}
	})

	t.Run("relative N1_HOME resolved to clean absolute path", func(t *testing.T) {
		workDir := t.TempDir()
		t.Chdir(workDir)

		cwd, err := os.Getwd()
		if err != nil {
			t.Fatalf("os.Getwd() failed: %v", err)
		}

		t.Setenv(config.EnvHome, filepath.Join(".", "nested", "..", "my-n1"))
		t.Setenv(config.EnvNodeMirror, "")
		t.Setenv(config.EnvRegistry, "")
		t.Setenv(config.EnvReleaseBaseURL, "")

		cfg, err := config.Load()
		if err != nil {
			t.Fatalf("Load() unexpected error: %v", err)
		}

		wantHome := filepath.Clean(filepath.Join(cwd, "my-n1"))
		if !filepath.IsAbs(cfg.Home) {
			t.Errorf("Home = %q, want absolute path", cfg.Home)
		}
		if cfg.Home != wantHome {
			t.Errorf("Home = %q, want %q", cfg.Home, wantHome)
		}
	})

	t.Run("mirror and registry trailing slashes trimmed", func(t *testing.T) {
		cases := []struct {
			name         string
			mirrorEnv    string
			wantMirror   string
			registryEnv  string
			wantRegistry string
		}{
			{
				name:         "no trailing slash",
				mirrorEnv:    "https://mirror.example.com/dist",
				wantMirror:   "https://mirror.example.com/dist",
				registryEnv:  "https://registry.example.com",
				wantRegistry: "https://registry.example.com",
			},
			{
				name:         "single trailing slash",
				mirrorEnv:    "https://mirror.example.com/dist/",
				wantMirror:   "https://mirror.example.com/dist",
				registryEnv:  "http://127.0.0.1:4873/",
				wantRegistry: "http://127.0.0.1:4873",
			},
			{
				name:         "multiple trailing slashes",
				mirrorEnv:    "https://mirror.example.com/dist///",
				wantMirror:   "https://mirror.example.com/dist",
				registryEnv:  "http://127.0.0.1:4873////",
				wantRegistry: "http://127.0.0.1:4873",
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Setenv(config.EnvHome, t.TempDir())
				t.Setenv(config.EnvNodeMirror, tc.mirrorEnv)
				t.Setenv(config.EnvRegistry, tc.registryEnv)
				t.Setenv(config.EnvReleaseBaseURL, "")

				cfg, err := config.Load()
				if err != nil {
					t.Fatalf("Load() unexpected error: %v", err)
				}
				if cfg.NodeMirror != tc.wantMirror {
					t.Errorf("NodeMirror = %q, want %q", cfg.NodeMirror, tc.wantMirror)
				}
				if cfg.Registry != tc.wantRegistry {
					t.Errorf("Registry = %q, want %q", cfg.Registry, tc.wantRegistry)
				}
			})
		}
	})

	t.Run("release base URL override and trailing slashes trimmed", func(t *testing.T) {
		cases := []struct {
			name    string
			unset   bool
			envVal  string
			wantURL string
		}{
			{
				name:    "unset falls back to default",
				unset:   true,
				wantURL: config.DefaultReleaseBaseURL,
			},
			{
				name:    "empty string falls back to default",
				envVal:  "",
				wantURL: config.DefaultReleaseBaseURL,
			},
			{
				name:    "whitespace only falls back to default",
				envVal:  "  \t\n ",
				wantURL: config.DefaultReleaseBaseURL,
			},
			{
				name:    "no trailing slash",
				envVal:  "https://releases.example.com/n1",
				wantURL: "https://releases.example.com/n1",
			},
			{
				name:    "single trailing slash",
				envVal:  "https://releases.example.com/n1/",
				wantURL: "https://releases.example.com/n1",
			},
			{
				name:    "multiple trailing slashes",
				envVal:  "http://127.0.0.1:8080/releases///",
				wantURL: "http://127.0.0.1:8080/releases",
			},
			{
				name:    "surrounding whitespace and trailing slashes",
				envVal:  "  https://releases.example.com/n1//  ",
				wantURL: "https://releases.example.com/n1",
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Setenv(config.EnvHome, t.TempDir())
				t.Setenv(config.EnvNodeMirror, "")
				t.Setenv(config.EnvRegistry, "")
				t.Setenv(config.EnvReleaseBaseURL, tc.envVal)
				if tc.unset {
					if err := os.Unsetenv(config.EnvReleaseBaseURL); err != nil {
						t.Fatalf("os.Unsetenv(%q) failed: %v", config.EnvReleaseBaseURL, err)
					}
				}

				cfg, err := config.Load()
				if err != nil {
					t.Fatalf("Load() unexpected error: %v", err)
				}
				if cfg.ReleaseBaseURL != tc.wantURL {
					t.Errorf("ReleaseBaseURL = %q, want %q", cfg.ReleaseBaseURL, tc.wantURL)
				}
			})
		}
	})
}

func TestPathMethods(t *testing.T) {
	home := filepath.Join(t.TempDir(), "n1-home")
	cfg := &config.Config{
		Home:           home,
		NodeMirror:     config.DefaultNodeMirror,
		Registry:       config.DefaultRegistry,
		ReleaseBaseURL: config.DefaultReleaseBaseURL,
	}

	cases := []struct {
		name string
		got  string
		want string
	}{
		{"BinDir", cfg.BinDir(), filepath.Join(home, "bin")},
		{"ToolchainsDir", cfg.ToolchainsDir(), filepath.Join(home, "toolchains")},
		{"CacheDir", cfg.CacheDir(), filepath.Join(home, "cache")},
		{"MetadataCacheDir", cfg.MetadataCacheDir(), filepath.Join(home, "cache", "metadata")},
		{"StoreDir", cfg.StoreDir(), filepath.Join(home, "cache", "store")},
		{"XCacheDir", cfg.XCacheDir(), filepath.Join(home, "cache", "x")},
		{"TmpDir", cfg.TmpDir(), filepath.Join(home, "tmp")},
		{"GlobalDir", cfg.GlobalDir(), filepath.Join(home, "global")},
		{"GlobalPackagesDir", cfg.GlobalPackagesDir(), filepath.Join(home, "global", "packages")},
		{"GlobalManifestFile", cfg.GlobalManifestFile(), filepath.Join(home, "global", "packages.toml")},
		{"DefaultVersionFile", cfg.DefaultVersionFile(), filepath.Join(home, "default-version")},
		{"NodeIndexCacheFile", cfg.NodeIndexCacheFile(), filepath.Join(home, "cache", "node-index.json")},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.got != tc.want {
				t.Errorf("%s() = %q, want %q", tc.name, tc.got, tc.want)
			}
		})
	}
}

func TestEnsureDirs(t *testing.T) {
	t.Run("creates full directory layout and is idempotent", func(t *testing.T) {
		home := filepath.Join(t.TempDir(), "n1")
		cfg := &config.Config{Home: home}

		if err := cfg.EnsureDirs(); err != nil {
			t.Fatalf("EnsureDirs() first call failed: %v", err)
		}

		expectedDirs := []string{
			cfg.Home,
			cfg.BinDir(),
			cfg.ToolchainsDir(),
			cfg.CacheDir(),
			cfg.MetadataCacheDir(),
			cfg.StoreDir(),
			cfg.XCacheDir(),
			cfg.TmpDir(),
			cfg.GlobalDir(),
			cfg.GlobalPackagesDir(),
		}

		for _, dir := range expectedDirs {
			info, err := os.Stat(dir)
			if err != nil {
				t.Fatalf("expected directory %q to exist: %v", dir, err)
			}
			if !info.IsDir() {
				t.Errorf("expected %q to be a directory, got mode %v", dir, info.Mode())
			}
		}

		// File paths defined by SPEC must not be created as directories by EnsureDirs.
		for _, filePath := range []string{cfg.DefaultVersionFile(), cfg.NodeIndexCacheFile(), cfg.GlobalManifestFile()} {
			if _, err := os.Stat(filePath); !os.IsNotExist(err) {
				t.Errorf("expected %q not to be created by EnsureDirs(), stat err = %v", filePath, err)
			}
		}

		// Place sentinel files and confirm repeated EnsureDirs is idempotent and non-destructive.
		sentinels := []string{
			filepath.Join(cfg.BinDir(), "sentinel"),
			filepath.Join(cfg.GlobalPackagesDir(), "sentinel"),
		}
		for _, sentinel := range sentinels {
			if err := os.WriteFile(sentinel, []byte("keep"), 0o644); err != nil {
				t.Fatalf("failed to write sentinel file %q: %v", sentinel, err)
			}
		}
		if err := cfg.EnsureDirs(); err != nil {
			t.Fatalf("EnsureDirs() second call failed: %v", err)
		}
		for _, sentinel := range sentinels {
			data, err := os.ReadFile(sentinel)
			if err != nil {
				t.Fatalf("sentinel file %q missing after second EnsureDirs(): %v", sentinel, err)
			}
			if string(data) != "keep" {
				t.Errorf("sentinel %q content = %q, want %q", sentinel, string(data), "keep")
			}
		}
	})

	t.Run("nil receiver returns error", func(t *testing.T) {
		var cfg *config.Config
		if err := cfg.EnsureDirs(); err == nil {
			t.Fatal("(*Config)(nil).EnsureDirs() = nil, want non-nil error")
		}
	})

	t.Run("empty Home returns error", func(t *testing.T) {
		cfg := &config.Config{Home: ""}
		if err := cfg.EnsureDirs(); err == nil {
			t.Fatal("EnsureDirs() with empty Home = nil, want non-nil error")
		}
	})

	t.Run("whitespace-only Home returns error", func(t *testing.T) {
		cfg := &config.Config{Home: "   \t\n"}
		if err := cfg.EnsureDirs(); err == nil {
			t.Fatal("EnsureDirs() with whitespace Home = nil, want non-nil error")
		}
	})

	t.Run("regular file blocking Home returns error", func(t *testing.T) {
		blocker := filepath.Join(t.TempDir(), "not-a-dir")
		if err := os.WriteFile(blocker, []byte("file"), 0o644); err != nil {
			t.Fatalf("failed to create blocker file: %v", err)
		}

		cfg := &config.Config{Home: blocker}
		if err := cfg.EnsureDirs(); err == nil {
			t.Fatal("EnsureDirs() with regular file at Home = nil, want non-nil error")
		}
	})

	t.Run("regular file blocking subdirectory returns error", func(t *testing.T) {
		home := filepath.Join(t.TempDir(), "n1")
		if err := os.MkdirAll(home, 0o755); err != nil {
			t.Fatalf("failed to create home dir: %v", err)
		}
		blocker := filepath.Join(home, "bin")
		if err := os.WriteFile(blocker, []byte("file"), 0o644); err != nil {
			t.Fatalf("failed to create blocker file: %v", err)
		}

		cfg := &config.Config{Home: home}
		if err := cfg.EnsureDirs(); err == nil {
			t.Fatal("EnsureDirs() with regular file at bin = nil, want non-nil error")
		}
	})

	t.Run("regular file blocking nested cache subdirectory returns error", func(t *testing.T) {
		home := filepath.Join(t.TempDir(), "n1")
		cacheDir := filepath.Join(home, "cache")
		if err := os.MkdirAll(cacheDir, 0o755); err != nil {
			t.Fatalf("failed to create cache dir: %v", err)
		}
		blocker := filepath.Join(cacheDir, "store")
		if err := os.WriteFile(blocker, []byte("file"), 0o644); err != nil {
			t.Fatalf("failed to create blocker file: %v", err)
		}

		cfg := &config.Config{Home: home}
		if err := cfg.EnsureDirs(); err == nil {
			t.Fatal("EnsureDirs() with regular file at cache/store = nil, want non-nil error")
		}
	})

	t.Run("regular file blocking global directory returns error", func(t *testing.T) {
		home := filepath.Join(t.TempDir(), "n1")
		if err := os.MkdirAll(home, 0o755); err != nil {
			t.Fatalf("failed to create home dir: %v", err)
		}
		blocker := filepath.Join(home, "global")
		if err := os.WriteFile(blocker, []byte("file"), 0o644); err != nil {
			t.Fatalf("failed to create blocker file: %v", err)
		}

		cfg := &config.Config{Home: home}
		if err := cfg.EnsureDirs(); err == nil {
			t.Fatal("EnsureDirs() with regular file at global = nil, want non-nil error")
		}
	})

	t.Run("regular file blocking global packages subdirectory returns error", func(t *testing.T) {
		home := filepath.Join(t.TempDir(), "n1")
		globalDir := filepath.Join(home, "global")
		if err := os.MkdirAll(globalDir, 0o755); err != nil {
			t.Fatalf("failed to create global dir: %v", err)
		}
		blocker := filepath.Join(globalDir, "packages")
		if err := os.WriteFile(blocker, []byte("file"), 0o644); err != nil {
			t.Fatalf("failed to create blocker file: %v", err)
		}

		cfg := &config.Config{Home: home}
		if err := cfg.EnsureDirs(); err == nil {
			t.Fatal("EnsureDirs() with regular file at global/packages = nil, want non-nil error")
		}
	})
}

func TestEncodeAndDecodePackageName(t *testing.T) {
	cases := []struct {
		name    string
		raw     string
		encoded string
	}{
		{name: "unscoped lodash", raw: "lodash", encoded: "lodash"},
		{name: "unscoped express", raw: "express", encoded: "express"},
		{name: "unscoped with plus", raw: "a+b", encoded: "a+b"},
		{name: "scoped types/node", raw: "@types/node", encoded: "@types+node"},
		{name: "scoped biomejs/biome", raw: "@biomejs/biome", encoded: "@biomejs+biome"},
		{name: "scoped with plus in pkg", raw: "@scope/pkg+extra", encoded: "@scope+pkg+extra"},
		{name: "empty string", raw: "", encoded: ""},
		{name: "at-prefixed without slash", raw: "@onlyscope", encoded: "@onlyscope"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotEncoded := config.EncodePackageName(tc.raw)
			if gotEncoded != tc.encoded {
				t.Errorf("EncodePackageName(%q) = %q, want %q", tc.raw, gotEncoded, tc.encoded)
			}
			if strings.Contains(gotEncoded, "/") {
				t.Errorf("EncodePackageName(%q) = %q still contains '/'", tc.raw, gotEncoded)
			}

			gotDecoded := config.DecodePackageName(gotEncoded)
			if gotDecoded != tc.raw {
				t.Errorf("DecodePackageName(%q) = %q, want %q (round-trip failed)", gotEncoded, gotDecoded, tc.raw)
			}
		})
	}

	t.Run("DecodePackageName leaves already-decoded scoped name unchanged", func(t *testing.T) {
		if got := config.DecodePackageName("@types/node"); got != "@types/node" {
			t.Errorf("DecodePackageName(%q) = %q, want %q", "@types/node", got, "@types/node")
		}
	})
}
