package toolchain

import (
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"strings"
)

// Platform represents an OS/architecture pair for Node.js distributions.
type Platform struct {
	GOOS   string
	GOARCH string
}

// CurrentPlatform returns the Platform for the current runtime environment.
func CurrentPlatform() Platform {
	return Platform{
		GOOS:   runtime.GOOS,
		GOARCH: runtime.GOARCH,
	}
}

// DistOSArch maps the platform to the Node.js distribution OS-architecture identifier.
func (p Platform) DistOSArch() (string, error) {
	switch p.GOOS {
	case "linux":
		switch p.GOARCH {
		case "amd64":
			return "linux-x64", nil
		case "arm64":
			return "linux-arm64", nil
		}
	case "darwin":
		switch p.GOARCH {
		case "amd64":
			return "darwin-x64", nil
		case "arm64":
			return "darwin-arm64", nil
		}
	case "windows":
		switch p.GOARCH {
		case "amd64":
			return "win-x64", nil
		case "arm64":
			return "win-arm64", nil
		}
	}
	return "", fmt.Errorf("unsupported platform %s/%s", p.GOOS, p.GOARCH)
}

// ArchiveExt returns the archive file extension for the platform.
func (p Platform) ArchiveExt() (string, error) {
	switch p.GOOS {
	case "windows":
		return ".zip", nil
	case "linux", "darwin":
		return ".tar.gz", nil
	default:
		return "", fmt.Errorf("unsupported platform %s/%s", p.GOOS, p.GOARCH)
	}
}

// DistDirName returns the Node.js distribution directory name for the given version
// (e.g. "node-v22.11.0-linux-x64").
func (p Platform) DistDirName(version string) (string, error) {
	ver, err := normalizeVersion(version)
	if err != nil {
		return "", err
	}
	osArch, err := p.DistOSArch()
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("node-v%s-%s", ver, osArch), nil
}

// ArchiveFilename returns the Node.js distribution archive filename for the given version
// (e.g. "node-v22.11.0-linux-x64.tar.gz").
func (p Platform) ArchiveFilename(version string) (string, error) {
	distDir, err := p.DistDirName(version)
	if err != nil {
		return "", err
	}
	ext, err := p.ArchiveExt()
	if err != nil {
		return "", err
	}
	return distDir + ext, nil
}

// NodeBinaryRelPath returns the path to the node binary relative to a toolchain root.
func (p Platform) NodeBinaryRelPath() string {
	if p.GOOS == "windows" {
		return "node.exe"
	}
	return filepath.Join("bin", "node")
}

// BinDirRelPath returns the directory containing node executables relative to a toolchain root.
func (p Platform) BinDirRelPath() string {
	if p.GOOS == "windows" {
		return ""
	}
	return "bin"
}

// BundledCLIRelPath returns the relative path inside a Node.js toolchain
// directory to the bundled JS entrypoint for "npm" or "npx".
//
//	Unix:    lib/node_modules/npm/bin/<tool>-cli.js
//	Windows: node_modules/npm/bin/<tool>-cli.js
func (p Platform) BundledCLIRelPath(tool string) (string, error) {
	switch tool {
	case "npm", "npx":
	default:
		return "", fmt.Errorf("unsupported bundled CLI tool %q", tool)
	}
	script := tool + "-cli.js"
	if p.GOOS == "windows" {
		return filepath.Join("node_modules", "npm", "bin", script), nil
	}
	return filepath.Join("lib", "node_modules", "npm", "bin", script), nil
}

func normalizeVersion(version string) (string, error) {
	ver := strings.TrimSpace(version)
	ver = strings.TrimPrefix(ver, "v")
	ver = strings.TrimSpace(ver)
	if ver == "" {
		return "", errors.New("version must not be empty")
	}
	if strings.ContainsAny(ver, "/\\") || strings.Contains(ver, "..") {
		return "", fmt.Errorf("invalid version %q", version)
	}
	return ver, nil
}
