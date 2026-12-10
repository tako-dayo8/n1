package globalpkg

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/pelletier/go-toml/v2"
)

// CurrentManifestVersion is the current supported schema version of packages.toml.
const CurrentManifestVersion = 1

// Manifest represents the ~/.n1/global/packages.toml registry of globally
// installed packages and their exposed binaries.
type Manifest struct {
	ManifestVersion int              `toml:"manifest_version"`
	Packages        []InstalledEntry `toml:"packages"`
}

// InstalledEntry describes a single globally installed package in packages.toml.
type InstalledEntry struct {
	Name    string   `toml:"name"`
	Spec    string   `toml:"spec"`
	Version string   `toml:"version"`
	Bins    []string `toml:"bins"`
}

func (m *Manifest) normalize() {
	if m == nil {
		return
	}
	if m.ManifestVersion == 0 {
		m.ManifestVersion = CurrentManifestVersion
	}
	if len(m.Packages) == 0 {
		m.Packages = nil
		return
	}

	for i := range m.Packages {
		m.Packages[i].Bins = normalizeBins(m.Packages[i].Bins)
	}

	slices.SortStableFunc(m.Packages, func(a, b InstalledEntry) int {
		return strings.Compare(a.Name, b.Name)
	})
}

func normalizeBins(bins []string) []string {
	if len(bins) == 0 {
		return []string{}
	}
	cp := slices.Clone(bins)
	slices.Sort(cp)
	return slices.Compact(cp)
}

func cloneEntry(e InstalledEntry) InstalledEntry {
	return InstalledEntry{
		Name:    e.Name,
		Spec:    e.Spec,
		Version: e.Version,
		Bins:    normalizeBins(e.Bins),
	}
}

func cloneManifest(m *Manifest) *Manifest {
	if m == nil {
		return &Manifest{ManifestVersion: CurrentManifestVersion}
	}
	cp := &Manifest{
		ManifestVersion: m.ManifestVersion,
	}
	if len(m.Packages) > 0 {
		cp.Packages = make([]InstalledEntry, len(m.Packages))
		for i, pkg := range m.Packages {
			cp.Packages[i] = cloneEntry(pkg)
		}
	}
	return cp
}

func readManifest(path string) (*Manifest, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return &Manifest{ManifestVersion: CurrentManifestVersion}, nil
		}
		return nil, fmt.Errorf("read global manifest %s: %w", path, err)
	}

	var mf Manifest
	if err := toml.Unmarshal(data, &mf); err != nil {
		return nil, fmt.Errorf("parse global manifest %s: %w", path, err)
	}
	if mf.ManifestVersion != CurrentManifestVersion {
		return nil, fmt.Errorf("unsupported global manifest version in %s: got %d, want %d", path, mf.ManifestVersion, CurrentManifestVersion)
	}

	mf.normalize()
	return &mf, nil
}

func writeManifest(path string, mf *Manifest) error {
	if mf == nil {
		return errors.New("global manifest cannot be nil")
	}

	cp := cloneManifest(mf)
	if cp.ManifestVersion == 0 {
		cp.ManifestVersion = CurrentManifestVersion
	}
	if cp.ManifestVersion != CurrentManifestVersion {
		return fmt.Errorf("unsupported global manifest version: got %d, want %d", cp.ManifestVersion, CurrentManifestVersion)
	}
	cp.normalize()

	data, err := toml.Marshal(cp)
	if err != nil {
		return fmt.Errorf("encode global manifest: %w", err)
	}
	if len(data) > 0 && data[len(data)-1] != '\n' {
		data = append(data, '\n')
	}

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create global manifest directory %s: %w", dir, err)
	}

	tmp, err := os.CreateTemp(dir, ".packages.toml.tmp-*")
	if err != nil {
		return fmt.Errorf("create temp global manifest: %w", err)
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
		return fmt.Errorf("write temp global manifest: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp global manifest: %w", err)
	}
	if err := os.Chmod(tmpName, 0o644); err != nil {
		return fmt.Errorf("chmod temp global manifest: %w", err)
	}

	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("commit global manifest %s: %w", path, err)
	}
	committed = true
	return nil
}
