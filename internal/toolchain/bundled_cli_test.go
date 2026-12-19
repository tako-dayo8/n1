package toolchain_test

import (
	"path/filepath"
	"runtime"
	"testing"

	"github.com/tako-dayo8/n1/internal/toolchain"
)

func TestPlatformBundledCLIRelPath(t *testing.T) {
	unixNPM := filepath.Join("lib", "node_modules", "npm", "bin", "npm-cli.js")
	unixNPX := filepath.Join("lib", "node_modules", "npm", "bin", "npx-cli.js")
	winNPM := filepath.Join("node_modules", "npm", "bin", "npm-cli.js")
	winNPX := filepath.Join("node_modules", "npm", "bin", "npx-cli.js")

	validCases := []struct {
		name     string
		platform toolchain.Platform
		tool     string
		want     string
	}{
		{
			name:     "linux amd64 npm",
			platform: toolchain.Platform{GOOS: "linux", GOARCH: "amd64"},
			tool:     "npm",
			want:     unixNPM,
		},
		{
			name:     "linux arm64 npx",
			platform: toolchain.Platform{GOOS: "linux", GOARCH: "arm64"},
			tool:     "npx",
			want:     unixNPX,
		},
		{
			name:     "darwin amd64 npm",
			platform: toolchain.Platform{GOOS: "darwin", GOARCH: "amd64"},
			tool:     "npm",
			want:     unixNPM,
		},
		{
			name:     "darwin arm64 npx",
			platform: toolchain.Platform{GOOS: "darwin", GOARCH: "arm64"},
			tool:     "npx",
			want:     unixNPX,
		},
		{
			name:     "windows amd64 npm",
			platform: toolchain.Platform{GOOS: "windows", GOARCH: "amd64"},
			tool:     "npm",
			want:     winNPM,
		},
		{
			name:     "windows arm64 npx",
			platform: toolchain.Platform{GOOS: "windows", GOARCH: "arm64"},
			tool:     "npx",
			want:     winNPX,
		},
	}

	for _, tc := range validCases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := tc.platform.BundledCLIRelPath(tc.tool)
			if err != nil {
				t.Fatalf("BundledCLIRelPath(%q) unexpected error: %v", tc.tool, err)
			}
			if got != tc.want {
				t.Fatalf("BundledCLIRelPath(%q) = %q, want %q", tc.tool, got, tc.want)
			}
			if filepath.IsAbs(got) {
				t.Errorf("BundledCLIRelPath(%q) = %q, want relative path", tc.tool, got)
			}
		})
	}

	t.Run("current platform matches runtime GOOS layout", func(t *testing.T) {
		p := toolchain.CurrentPlatform()
		for _, tool := range []string{"npm", "npx"} {
			got, err := p.BundledCLIRelPath(tool)
			if err != nil {
				t.Fatalf("CurrentPlatform().BundledCLIRelPath(%q) unexpected error: %v", tool, err)
			}
			want := filepath.Join("lib", "node_modules", "npm", "bin", tool+"-cli.js")
			if runtime.GOOS == "windows" {
				want = filepath.Join("node_modules", "npm", "bin", tool+"-cli.js")
			}
			if got != want {
				t.Errorf("CurrentPlatform().BundledCLIRelPath(%q) = %q, want %q", tool, got, want)
			}
		}
	})

	invalidTools := []string{
		"",
		"   ",
		"node",
		"n1",
		"n1x",
		"pnpm",
		"yarn",
		"corepack",
		"NPM",
		"NPX",
		"npm.cmd",
		"npx.exe",
		" npm ",
		"../npm",
		"npm/cli",
	}

	platforms := []toolchain.Platform{
		{GOOS: "linux", GOARCH: "amd64"},
		{GOOS: "darwin", GOARCH: "arm64"},
		{GOOS: "windows", GOARCH: "amd64"},
	}

	for _, p := range platforms {
		for _, tool := range invalidTools {
			t.Run("reject_"+p.GOOS+"_"+tool, func(t *testing.T) {
				got, err := p.BundledCLIRelPath(tool)
				if err == nil {
					t.Fatalf("%s/%s BundledCLIRelPath(%q) expected error, got path %q", p.GOOS, p.GOARCH, tool, got)
				}
				if got != "" {
					t.Errorf("%s/%s BundledCLIRelPath(%q) returned non-empty path %q on error", p.GOOS, p.GOARCH, tool, got)
				}
			})
		}
	}
}
