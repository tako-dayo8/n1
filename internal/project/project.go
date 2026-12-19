package project

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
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

// PeerDepMeta describes optional metadata in package.json peerDependenciesMeta.
type PeerDepMeta struct {
	Optional bool `json:"optional,omitempty"`
}

// PackageJSON represents the fields of package.json managed by n1, preserving
// any unknown top-level keys verbatim in Extra across read/write round-trips.
type PackageJSON struct {
	Name                 string                     `json:"name,omitempty"`
	Version              string                     `json:"version,omitempty"`
	Description          string                     `json:"description,omitempty"`
	Private              bool                       `json:"private,omitempty"`
	Scripts              map[string]string          `json:"scripts,omitempty"`
	Dependencies         map[string]string          `json:"dependencies,omitempty"`
	DevDependencies      map[string]string          `json:"devDependencies,omitempty"`
	OptionalDependencies map[string]string          `json:"optionalDependencies,omitempty"`
	PeerDependencies     map[string]string          `json:"peerDependencies,omitempty"`
	PeerDependenciesMeta map[string]PeerDepMeta     `json:"peerDependenciesMeta,omitempty"`
	Engines              *Engines                   `json:"engines,omitempty"`
	Bin                  any                        `json:"bin,omitempty"`
	Extra                map[string]json.RawMessage `json:"-"`
}

type knownPackageJSON struct {
	Name                 string                 `json:"name,omitempty"`
	Version              string                 `json:"version,omitempty"`
	Description          string                 `json:"description,omitempty"`
	Private              bool                   `json:"private,omitempty"`
	Scripts              map[string]string      `json:"scripts,omitempty"`
	Dependencies         map[string]string      `json:"dependencies,omitempty"`
	DevDependencies      map[string]string      `json:"devDependencies,omitempty"`
	OptionalDependencies map[string]string      `json:"optionalDependencies,omitempty"`
	PeerDependencies     map[string]string      `json:"peerDependencies,omitempty"`
	PeerDependenciesMeta map[string]PeerDepMeta `json:"peerDependenciesMeta,omitempty"`
	Engines              *Engines               `json:"engines,omitempty"`
	Bin                  any                    `json:"bin,omitempty"`
}

func isKnownPackageJSONKey(key string) bool {
	switch key {
	case "name", "version", "description", "private", "scripts",
		"dependencies", "devDependencies", "optionalDependencies",
		"peerDependencies", "peerDependenciesMeta",
		"engines", "bin":
		return true
	default:
		return false
	}
}

// UnmarshalJSON decodes a package.json object into PackageJSON, populating known
// fields and storing all unknown top-level keys verbatim in Extra.
func (p *PackageJSON) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return errors.New("expected JSON object")
	}

	var rawMap map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &rawMap); err != nil {
		return err
	}

	var parsed PackageJSON
	for key, val := range rawMap {
		switch key {
		case "name":
			if err := json.Unmarshal(val, &parsed.Name); err != nil {
				return fmt.Errorf("unmarshal name: %w", err)
			}
		case "version":
			if err := json.Unmarshal(val, &parsed.Version); err != nil {
				return fmt.Errorf("unmarshal version: %w", err)
			}
		case "description":
			if err := json.Unmarshal(val, &parsed.Description); err != nil {
				return fmt.Errorf("unmarshal description: %w", err)
			}
		case "private":
			if err := json.Unmarshal(val, &parsed.Private); err != nil {
				return fmt.Errorf("unmarshal private: %w", err)
			}
		case "scripts":
			if err := json.Unmarshal(val, &parsed.Scripts); err != nil {
				return fmt.Errorf("unmarshal scripts: %w", err)
			}
		case "dependencies":
			if err := json.Unmarshal(val, &parsed.Dependencies); err != nil {
				return fmt.Errorf("unmarshal dependencies: %w", err)
			}
		case "devDependencies":
			if err := json.Unmarshal(val, &parsed.DevDependencies); err != nil {
				return fmt.Errorf("unmarshal devDependencies: %w", err)
			}
		case "optionalDependencies":
			if err := json.Unmarshal(val, &parsed.OptionalDependencies); err != nil {
				return fmt.Errorf("unmarshal optionalDependencies: %w", err)
			}
		case "peerDependencies":
			if err := json.Unmarshal(val, &parsed.PeerDependencies); err != nil {
				return fmt.Errorf("unmarshal peerDependencies: %w", err)
			}
		case "peerDependenciesMeta":
			if err := json.Unmarshal(val, &parsed.PeerDependenciesMeta); err != nil {
				return fmt.Errorf("unmarshal peerDependenciesMeta: %w", err)
			}
		case "engines":
			if err := json.Unmarshal(val, &parsed.Engines); err != nil {
				return fmt.Errorf("unmarshal engines: %w", err)
			}
		case "bin":
			if err := json.Unmarshal(val, &parsed.Bin); err != nil {
				return fmt.Errorf("unmarshal bin: %w", err)
			}
		default:
			if parsed.Extra == nil {
				parsed.Extra = make(map[string]json.RawMessage)
			}
			parsed.Extra[key] = bytes.Clone(val)
		}
	}

	*p = parsed
	return nil
}

// MarshalJSON encodes PackageJSON with known fields first in their canonical
// order, followed by any non-colliding Extra keys sorted alphabetically.
func (p PackageJSON) MarshalJSON() ([]byte, error) {
	known := knownPackageJSON{
		Name:                 p.Name,
		Version:              p.Version,
		Description:          p.Description,
		Private:              p.Private,
		Scripts:              p.Scripts,
		Dependencies:         p.Dependencies,
		DevDependencies:      p.DevDependencies,
		OptionalDependencies: p.OptionalDependencies,
		PeerDependencies:     p.PeerDependencies,
		PeerDependenciesMeta: p.PeerDependenciesMeta,
		Engines:              p.Engines,
		Bin:                  p.Bin,
	}

	knownBytes, err := marshalNoEscapeHTML(known)
	if err != nil {
		return nil, err
	}

	if len(p.Extra) == 0 {
		return knownBytes, nil
	}

	extraKeys := make([]string, 0, len(p.Extra))
	for k := range p.Extra {
		if isKnownPackageJSONKey(k) {
			continue
		}
		extraKeys = append(extraKeys, k)
	}
	if len(extraKeys) == 0 {
		return knownBytes, nil
	}
	sort.Strings(extraKeys)

	var out bytes.Buffer
	out.Grow(len(knownBytes) + len(extraKeys)*32)
	out.Write(knownBytes[:len(knownBytes)-1])
	hasFields := len(knownBytes) > 2

	for _, k := range extraKeys {
		if hasFields {
			out.WriteByte(',')
		}
		keyBytes, err := marshalNoEscapeHTML(k)
		if err != nil {
			return nil, fmt.Errorf("marshal extra key %q: %w", k, err)
		}
		out.Write(keyBytes)
		out.WriteByte(':')

		rawVal := bytes.TrimSpace(p.Extra[k])
		if len(rawVal) == 0 {
			out.WriteString("null")
		} else if err := json.Compact(&out, rawVal); err != nil {
			return nil, fmt.Errorf("invalid JSON in extra field %q: %w", k, err)
		}
		hasFields = true
	}

	out.WriteByte('}')
	return out.Bytes(), nil
}

func marshalNoEscapeHTML(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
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
