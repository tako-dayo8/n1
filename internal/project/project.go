package project

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	// PackageJSONFile is the standard npm project manifest filename.
	PackageJSONFile = "package.json"

	defaultPackageName   = "n1-project"
	maxPackageNameLength = 214
)

var (
	// ErrNotFound indicates that no package.json could be found.
	ErrNotFound = errors.New("package.json not found")
	// ErrAlreadyExists indicates that package.json already exists in the target directory.
	ErrAlreadyExists = errors.New("package.json already exists")
)

// Engines specifies runtime version constraints in package.json.
type Engines struct {
	Node string `json:"node,omitempty"`
}

// PackageJSON represents the fields of package.json managed by n1.
type PackageJSON struct {
	Name            string            `json:"name,omitempty"`
	Version         string            `json:"version,omitempty"`
	Description     string            `json:"description,omitempty"`
	Private         bool              `json:"private,omitempty"`
	Scripts         map[string]string `json:"scripts,omitempty"`
	Dependencies    map[string]string `json:"dependencies,omitempty"`
	DevDependencies map[string]string `json:"devDependencies,omitempty"`
	Engines         *Engines          `json:"engines,omitempty"`
	Bin             any               `json:"bin,omitempty"`
}

// FindRoot walks upward from startDir (or the current working directory if empty)
// until it finds a directory containing a non-directory package.json file.
func FindRoot(startDir string) (string, error) {
	dir, err := normalizeDir(startDir)
	if err != nil {
		return "", err
	}

	for {
		candidate := filepath.Join(dir, PackageJSONFile)
		info, err := os.Stat(candidate)
		if err == nil && !info.IsDir() {
			return dir, nil
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("stat %s: %w", candidate, err)
		}

		parent := filepath.Dir(dir)
		if parent == dir {
			return "", ErrNotFound
		}
		dir = parent
	}
}

// ReadPackageJSON reads and unmarshals package.json from dir.
func ReadPackageJSON(dir string) (*PackageJSON, error) {
	path := filepath.Join(dir, PackageJSONFile)
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("read %s: %w", path, ErrNotFound)
		}
		return nil, fmt.Errorf("read %s: %w", path, err)
	}

	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, fmt.Errorf("parse %s: expected JSON object", path)
	}

	var pkg PackageJSON
	if err := json.Unmarshal(trimmed, &pkg); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	return &pkg, nil
}

// WritePackageJSON atomically writes pkg to package.json inside dir using
// 2-space indentation, unescaped HTML characters, and a trailing newline.
func WritePackageJSON(dir string, pkg *PackageJSON) error {
	if pkg == nil {
		return errors.New("package.json cannot be nil")
	}

	if dir == "" {
		dir = "."
	}

	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(pkg); err != nil {
		return fmt.Errorf("encode %s: %w", PackageJSONFile, err)
	}

	tmp, err := os.CreateTemp(dir, ".package.json.tmp-*")
	if err != nil {
		return fmt.Errorf("create temp file for %s: %w", PackageJSONFile, err)
	}
	tmpName := tmp.Name()
	committed := false
	defer func() {
		if !committed {
			_ = os.Remove(tmpName)
		}
	}()

	if _, err := tmp.Write(buf.Bytes()); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temp file for %s: %w", PackageJSONFile, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp file for %s: %w", PackageJSONFile, err)
	}
	if err := os.Chmod(tmpName, 0o644); err != nil {
		return fmt.Errorf("chmod temp file for %s: %w", PackageJSONFile, err)
	}

	target := filepath.Join(dir, PackageJSONFile)
	if err := os.Rename(tmpName, target); err != nil {
		return fmt.Errorf("rename temp file to %s: %w", target, err)
	}
	committed = true
	return nil
}

// DefaultPackageName derives a safe lowercase npm-compatible package name from
// the base name of dir, falling back to "n1-project" if empty or invalid.
func DefaultPackageName(dir string) string {
	if strings.TrimSpace(dir) == "" {
		return defaultPackageName
	}

	cleaned := filepath.Clean(dir)
	base := filepath.Base(cleaned)
	if base == "." || base == ".." {
		absDir, err := normalizeDir(dir)
		if err != nil {
			return defaultPackageName
		}
		base = filepath.Base(absDir)
	}
	var b strings.Builder
	b.Grow(len(base))
	prevDash := false
	for _, r := range strings.ToLower(base) {
		isAllowed := (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '.' || r == '_' || r == '-'
		if !isAllowed {
			r = '-'
		}
		if r == '-' {
			if prevDash {
				continue
			}
			prevDash = true
		} else {
			prevDash = false
		}
		b.WriteRune(r)
	}

	name := strings.Trim(b.String(), "-.")
	if !isValidPackageName(name) {
		return defaultPackageName
	}
	return name
}

// Init creates a minimal package.json in dir (or the current working directory if empty).
// If dir does not exist yet, it is created along with any missing parent directories.
// If package.json already exists, it returns ErrAlreadyExists without overwriting.
func Init(dir string) (*PackageJSON, error) {
	absDir, err := normalizeDir(dir)
	if err != nil {
		return nil, err
	}

	info, err := os.Stat(absDir)
	if err == nil {
		if !info.IsDir() {
			return nil, fmt.Errorf("target path %s exists and is not a directory", absDir)
		}
	} else if errors.Is(err, os.ErrNotExist) {
		if err := os.MkdirAll(absDir, 0o755); err != nil {
			return nil, fmt.Errorf("create directory %s: %w", absDir, err)
		}
	} else {
		return nil, fmt.Errorf("stat %s: %w", absDir, err)
	}

	target := filepath.Join(absDir, PackageJSONFile)
	if _, err := os.Stat(target); err == nil {
		return nil, ErrAlreadyExists
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("stat %s: %w", target, err)
	}

	pkg := &PackageJSON{
		Name:    DefaultPackageName(absDir),
		Version: "1.0.0",
		Private: true,
		Scripts: map[string]string{},
	}
	if err := WritePackageJSON(absDir, pkg); err != nil {
		return nil, err
	}
	return pkg, nil
}

func normalizeDir(dir string) (string, error) {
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

func isValidPackageName(name string) bool {
	if name == "" || len(name) > maxPackageNameLength {
		return false
	}
	if strings.HasPrefix(name, "_") || strings.HasPrefix(name, ".") {
		return false
	}
	if name == "node_modules" || name == "favicon.ico" {
		return false
	}
	return true
}
