package toolchain

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/tako-dayo8/n1/internal/project"
)

// VersionSource identifies where a Node.js version specification was detected from.
type VersionSource string

const (
	SourceNodeVersion   VersionSource = ".node-version"
	SourceNVMRC         VersionSource = ".nvmrc"
	SourceEnginesNode   VersionSource = "package.json (engines.node)"
	SourceGlobalDefault VersionSource = "default"
	SourceLatestLTS     VersionSource = "latest LTS"
)

// DetectedVersion holds a detected version specification and its provenance.
type DetectedVersion struct {
	Spec       string
	Source     VersionSource
	SourcePath string
}

// DetectVersionSpec walks upward from startDir (or the current working directory
// if empty) to the filesystem root, checking each directory in strict priority
// order: .node-version -> .nvmrc -> package.json (engines.node).
// If nothing is found in any ancestor directory, it checks defaultVersionFile,
// and finally falls back to "lts" (SourceLatestLTS).
func DetectVersionSpec(startDir string, defaultVersionFile string) (*DetectedVersion, error) {
	dir, err := normalizeStartDir(startDir)
	if err != nil {
		return nil, err
	}

	for {
		// 1. .node-version
		nodeVersionPath := filepath.Join(dir, string(SourceNodeVersion))
		spec, found, err := readFirstVersionLine(nodeVersionPath)
		if err != nil {
			return nil, err
		}
		if found {
			return &DetectedVersion{
				Spec:       spec,
				Source:     SourceNodeVersion,
				SourcePath: nodeVersionPath,
			}, nil
		}

		// 2. .nvmrc
		nvmrcPath := filepath.Join(dir, string(SourceNVMRC))
		spec, found, err = readFirstVersionLine(nvmrcPath)
		if err != nil {
			return nil, err
		}
		if found {
			return &DetectedVersion{
				Spec:       spec,
				Source:     SourceNVMRC,
				SourcePath: nvmrcPath,
			}, nil
		}

		// 3. package.json (engines.node)
		pkgPath := filepath.Join(dir, project.PackageJSONFile)
		info, err := os.Stat(pkgPath)
		if err == nil && info.Mode().IsRegular() {
			pkg, readErr := project.ReadPackageJSON(dir)
			if readErr != nil {
				if !errors.Is(readErr, project.ErrNotFound) {
					return nil, readErr
				}
			} else if pkg.Engines != nil {
				if engineSpec := strings.TrimSpace(pkg.Engines.Node); engineSpec != "" {
					return &DetectedVersion{
						Spec:       engineSpec,
						Source:     SourceEnginesNode,
						SourcePath: pkgPath,
					}, nil
				}
			}
		} else if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("stat %s: %w", pkgPath, err)
		}

		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}

	// 4. Global default version file
	if strings.TrimSpace(defaultVersionFile) != "" {
		spec, found, err := readFirstVersionLine(defaultVersionFile)
		if err != nil {
			return nil, err
		}
		if found {
			return &DetectedVersion{
				Spec:       spec,
				Source:     SourceGlobalDefault,
				SourcePath: defaultVersionFile,
			}, nil
		}
	}

	// 5. Fallback to latest LTS
	return &DetectedVersion{
		Spec:       "lts",
		Source:     SourceLatestLTS,
		SourcePath: "",
	}, nil
}

// WriteVersionFile atomically writes version (trimmed, without leading "v",
// followed by a newline) to path with mode 0644, creating parent directories
// as needed.
func WriteVersionFile(path, version string) error {
	if strings.TrimSpace(path) == "" {
		return errors.New("version file path is empty")
	}
	clean := strings.TrimPrefix(strings.TrimSpace(version), "v")
	if clean == "" {
		return errors.New("version cannot be empty")
	}
	return writeFileAtomic(path, []byte(clean+"\n"), 0o644)
}

func normalizeStartDir(startDir string) (string, error) {
	dir := strings.TrimSpace(startDir)
	if dir == "" {
		cwd, err := os.Getwd()
		if err != nil {
			return "", fmt.Errorf("get working directory: %w", err)
		}
		dir = cwd
	}
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return "", fmt.Errorf("resolve path %q: %w", dir, err)
	}
	return filepath.Clean(absDir), nil
}

func readFirstVersionLine(path string) (string, bool, error) {
	info, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", false, nil
		}
		return "", false, fmt.Errorf("stat %s: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return "", false, nil
	}

	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", false, nil
		}
		return "", false, fmt.Errorf("read %s: %w", path, err)
	}

	content := strings.TrimPrefix(string(data), "\uFEFF")
	for _, line := range strings.Split(content, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		return trimmed, true, nil
	}
	return "", false, nil
}
