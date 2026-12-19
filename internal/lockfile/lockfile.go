package lockfile

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Masterminds/semver/v3"
	"github.com/pelletier/go-toml/v2"

	"github.com/tako-dayo8/n1/internal/project"
)

const (
	// LockfileName is the filename of the n1 TOML lockfile.
	LockfileName = "n1.lock"

	// CurrentVersion is the current supported schema version of n1.lock.
	CurrentVersion = 3
)

var (
	// ErrNotFound indicates that n1.lock does not exist in the target directory.
	ErrNotFound = errors.New("n1.lock not found")

	// ErrUnsupportedVersion indicates that lockfile_version is missing or unsupported.
	ErrUnsupportedVersion = errors.New("unsupported lockfile version")
)

// VersionError reports that a lockfile declared an unsupported schema version.
// It wraps ErrUnsupportedVersion so callers can match with errors.Is and
// inspect Got and Want with errors.As.
type VersionError struct {
	Got  int
	Want int
}

// Error implements the error interface.
func (e *VersionError) Error() string {
	if e == nil {
		return ErrUnsupportedVersion.Error()
	}
	return fmt.Sprintf("%s: got %d, want %d", ErrUnsupportedVersion.Error(), e.Got, e.Want)
}

// Unwrap returns ErrUnsupportedVersion so errors.Is(err, ErrUnsupportedVersion) matches.
func (e *VersionError) Unwrap() error {
	return ErrUnsupportedVersion
}

// PeerDepMeta records optional metadata for a root peerDependency declaration.
type PeerDepMeta struct {
	Optional bool `toml:"optional,omitempty"`
}

// Root records the root project's declared dependency snapshot and direct resolutions.
type Root struct {
	Name                 string                 `toml:"name,omitempty"`
	Dependencies         map[string]string      `toml:"dependencies,omitempty"`
	DevDependencies      map[string]string      `toml:"dev_dependencies,omitempty"`
	OptionalDependencies map[string]string      `toml:"optional_dependencies,omitempty"`
	PeerDependencies     map[string]string      `toml:"peer_dependencies,omitempty"`
	PeerDependenciesMeta map[string]PeerDepMeta `toml:"peer_dependencies_meta,omitempty"`
	Resolved             map[string]string      `toml:"resolved,omitempty"`
}

// Package represents a single resolved package node in the logical dependency graph.
type Package struct {
	Name                 string            `toml:"name"`
	Version              string            `toml:"version"`
	Resolved             string            `toml:"resolved"`
	Integrity            string            `toml:"integrity,omitempty"`
	Optional             bool              `toml:"optional,omitempty"`
	OS                   []string          `toml:"os,omitempty"`
	CPU                  []string          `toml:"cpu,omitempty"`
	Libc                 []string          `toml:"libc,omitempty"`
	Bin                  map[string]string `toml:"bin,omitempty"`
	Dependencies         map[string]string `toml:"dependencies,omitempty"`
	OptionalDependencies map[string]string `toml:"optional_dependencies,omitempty"`
	PeerDependencies     map[string]string `toml:"peer_dependencies,omitempty"`
}

// Lockfile is the layout-independent logical dependency graph stored in n1.lock.
type Lockfile struct {
	LockfileVersion int       `toml:"lockfile_version"`
	Root            Root      `toml:"root"`
	Packages        []Package `toml:"packages,omitempty"`
}

// PackageKey returns the canonical lookup key for a package name and version.
func PackageKey(name, version string) string {
	return name + "@" + version
}

// Normalize canonicalizes the lockfile in place so serialization is deterministic.
func (l *Lockfile) Normalize() {
	if l == nil {
		return
	}
	if l.LockfileVersion == 0 {
		l.LockfileVersion = CurrentVersion
	}

	l.Root.Dependencies = nilIfEmpty(l.Root.Dependencies)
	l.Root.DevDependencies = nilIfEmpty(l.Root.DevDependencies)
	l.Root.OptionalDependencies = nilIfEmpty(l.Root.OptionalDependencies)
	l.Root.PeerDependencies = nilIfEmpty(l.Root.PeerDependencies)
	l.Root.PeerDependenciesMeta = normalizePeerDepMeta(l.Root.PeerDependenciesMeta)
	l.Root.Resolved = nilIfEmpty(l.Root.Resolved)

	if len(l.Packages) == 0 {
		l.Packages = nil
		return
	}

	for i := range l.Packages {
		l.Packages[i].OS = normalizeStringSlice(l.Packages[i].OS)
		l.Packages[i].CPU = normalizeStringSlice(l.Packages[i].CPU)
		l.Packages[i].Libc = normalizeStringSlice(l.Packages[i].Libc)
		l.Packages[i].Bin = nilIfEmpty(l.Packages[i].Bin)
		l.Packages[i].Dependencies = nilIfEmpty(l.Packages[i].Dependencies)
		l.Packages[i].OptionalDependencies = nilIfEmpty(l.Packages[i].OptionalDependencies)
		l.Packages[i].PeerDependencies = nilIfEmpty(l.Packages[i].PeerDependencies)
	}

	slices.SortStableFunc(l.Packages, comparePackages)
}

// PackageMap returns a lookup map of all packages keyed by PackageKey(name, version).
func (l *Lockfile) PackageMap() map[string]Package {
	if l == nil || len(l.Packages) == 0 {
		return map[string]Package{}
	}

	m := make(map[string]Package, len(l.Packages))
	for _, p := range l.Packages {
		m[PackageKey(p.Name, p.Version)] = p
	}
	return m
}

// MatchesManifest reports whether l is a valid, complete CurrentVersion lockfile
// matching the declared dependencies, devDependencies, optionalDependencies,
// peerDependencies, and peerDependenciesMeta of pkg.
func (l *Lockfile) MatchesManifest(pkg *project.PackageJSON) bool {
	if l == nil || pkg == nil || l.LockfileVersion != CurrentVersion {
		return false
	}
	if !equalStringMaps(l.Root.Dependencies, pkg.Dependencies) {
		return false
	}
	if !equalStringMaps(l.Root.DevDependencies, pkg.DevDependencies) {
		return false
	}
	if !equalStringMaps(l.Root.OptionalDependencies, pkg.OptionalDependencies) {
		return false
	}
	if !equalStringMaps(l.Root.PeerDependencies, pkg.PeerDependencies) {
		return false
	}
	if !equalNormalizedPeerDepMeta(l.Root.PeerDependenciesMeta, pkg.PeerDependenciesMeta) {
		return false
	}

	pkgMap := l.PackageMap()

	for name := range pkg.Dependencies {
		if _, isOpt := pkg.OptionalDependencies[name]; isOpt {
			continue
		}
		ver, ok := l.Root.Resolved[name]
		if !ok || ver == "" {
			return false
		}
		if _, ok := pkgMap[PackageKey(name, ver)]; !ok {
			return false
		}
	}
	for name := range pkg.DevDependencies {
		if _, isOpt := pkg.OptionalDependencies[name]; isOpt {
			continue
		}
		ver, ok := l.Root.Resolved[name]
		if !ok || ver == "" {
			return false
		}
		if _, ok := pkgMap[PackageKey(name, ver)]; !ok {
			return false
		}
	}
	for name := range pkg.OptionalDependencies {
		ver, ok := l.Root.Resolved[name]
		if !ok {
			continue
		}
		if ver == "" {
			return false
		}
		if _, ok := pkgMap[PackageKey(name, ver)]; !ok {
			return false
		}
	}
	for name := range pkg.PeerDependencies {
		ver, ok := l.Root.Resolved[name]
		if pkg.PeerDependenciesMeta[name].Optional {
			if !ok {
				continue
			}
		} else if !ok {
			return false
		}
		if ver == "" {
			return false
		}
		if _, ok := pkgMap[PackageKey(name, ver)]; !ok {
			return false
		}
	}

	peerResolvedRefs := make(map[string]struct{})
	for _, p := range l.Packages {
		for depName, depVer := range p.Dependencies {
			if depVer == "" {
				return false
			}
			if _, ok := pkgMap[PackageKey(depName, depVer)]; !ok {
				return false
			}
		}
		for optName, optVer := range p.OptionalDependencies {
			if optVer == "" {
				return false
			}
			if _, ok := pkgMap[PackageKey(optName, optVer)]; !ok {
				return false
			}
		}
		for peerName, peerVer := range p.PeerDependencies {
			if peerVer == "" {
				return false
			}
			key := PackageKey(peerName, peerVer)
			if _, ok := pkgMap[key]; !ok {
				return false
			}
			peerResolvedRefs[key] = struct{}{}
		}
	}

	for name, ver := range l.Root.Resolved {
		if ver == "" {
			return false
		}
		key := PackageKey(name, ver)
		if _, ok := pkgMap[key]; !ok {
			return false
		}
		_, inDeps := pkg.Dependencies[name]
		_, inDevDeps := pkg.DevDependencies[name]
		_, inOptDeps := pkg.OptionalDependencies[name]
		_, inPeerDeps := pkg.PeerDependencies[name]
		_, inPkgPeerRef := peerResolvedRefs[key]
		if !inDeps && !inDevDeps && !inOptDeps && !inPeerDeps && !inPkgPeerRef {
			return false
		}
	}

	return true
}

// Marshal deterministically encodes l into TOML with a trailing newline.
// The input Lockfile is not mutated.
func Marshal(l *Lockfile) ([]byte, error) {
	if l == nil {
		return nil, errors.New("lockfile cannot be nil")
	}

	cp := cloneLockfile(l)
	cp.Normalize()

	data, err := toml.Marshal(cp)
	if err != nil {
		return nil, fmt.Errorf("encode %s: %w", LockfileName, err)
	}
	if len(data) > 0 && data[len(data)-1] != '\n' {
		data = append(data, '\n')
	}
	return data, nil
}

// Unmarshal decodes TOML lockfile bytes and validates the schema version.
func Unmarshal(data []byte) (*Lockfile, error) {
	var lf Lockfile
	if err := toml.Unmarshal(data, &lf); err != nil {
		return nil, fmt.Errorf("parse %s: %w", LockfileName, err)
	}
	if lf.LockfileVersion != CurrentVersion {
		return nil, &VersionError{Got: lf.LockfileVersion, Want: CurrentVersion}
	}
	return &lf, nil
}

// Read reads and parses n1.lock from dir.
func Read(dir string) (*Lockfile, error) {
	if dir == "" {
		dir = "."
	}
	path := filepath.Join(dir, LockfileName)
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("read %s: %w", path, ErrNotFound)
		}
		return nil, fmt.Errorf("read %s: %w", path, err)
	}

	lf, err := Unmarshal(data)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	return lf, nil
}

// Write marshals l and atomically writes n1.lock inside dir.
func Write(dir string, l *Lockfile) error {
	data, err := Marshal(l)
	if err != nil {
		return err
	}

	if dir == "" {
		dir = "."
	}

	tmp, err := os.CreateTemp(dir, ".n1.lock.tmp-*")
	if err != nil {
		return fmt.Errorf("create temp file for %s: %w", LockfileName, err)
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
		return fmt.Errorf("write temp file for %s: %w", LockfileName, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp file for %s: %w", LockfileName, err)
	}
	if err := os.Chmod(tmpName, 0o644); err != nil {
		return fmt.Errorf("chmod temp file for %s: %w", LockfileName, err)
	}

	target := filepath.Join(dir, LockfileName)
	if err := os.Rename(tmpName, target); err != nil {
		return fmt.Errorf("rename temp file to %s: %w", target, err)
	}
	committed = true
	return nil
}

func cloneLockfile(l *Lockfile) *Lockfile {
	cp := &Lockfile{
		LockfileVersion: l.LockfileVersion,
		Root: Root{
			Name:                 l.Root.Name,
			Dependencies:         cloneStringMap(l.Root.Dependencies),
			DevDependencies:      cloneStringMap(l.Root.DevDependencies),
			OptionalDependencies: cloneStringMap(l.Root.OptionalDependencies),
			PeerDependencies:     cloneStringMap(l.Root.PeerDependencies),
			PeerDependenciesMeta: clonePeerDepMeta(l.Root.PeerDependenciesMeta),
			Resolved:             cloneStringMap(l.Root.Resolved),
		},
	}
	if len(l.Packages) > 0 {
		cp.Packages = make([]Package, len(l.Packages))
		for i, p := range l.Packages {
			cp.Packages[i] = Package{
				Name:                 p.Name,
				Version:              p.Version,
				Resolved:             p.Resolved,
				Integrity:            p.Integrity,
				Optional:             p.Optional,
				OS:                   cloneStringSlice(p.OS),
				CPU:                  cloneStringSlice(p.CPU),
				Libc:                 cloneStringSlice(p.Libc),
				Bin:                  cloneStringMap(p.Bin),
				Dependencies:         cloneStringMap(p.Dependencies),
				OptionalDependencies: cloneStringMap(p.OptionalDependencies),
				PeerDependencies:     cloneStringMap(p.PeerDependencies),
			}
		}
	}
	return cp
}

func cloneStringSlice(s []string) []string {
	if len(s) == 0 {
		return nil
	}
	return slices.Clone(s)
}

func normalizeStringSlice(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	out := make([]string, 0, len(in))
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		out = append(out, s)
	}
	if len(out) == 0 {
		return nil
	}
	slices.Sort(out)
	out = slices.Compact(out)
	return out
}

func cloneStringMap(m map[string]string) map[string]string {
	if len(m) == 0 {
		return nil
	}
	return maps.Clone(m)
}

func clonePeerDepMeta(m map[string]PeerDepMeta) map[string]PeerDepMeta {
	if len(m) == 0 {
		return nil
	}
	return maps.Clone(m)
}

func normalizePeerDepMeta(m map[string]PeerDepMeta) map[string]PeerDepMeta {
	if len(m) == 0 {
		return nil
	}
	out := make(map[string]PeerDepMeta, len(m))
	for k, v := range m {
		if !v.Optional {
			continue
		}
		out[k] = PeerDepMeta{Optional: true}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func equalNormalizedPeerDepMeta(a map[string]PeerDepMeta, b map[string]project.PeerDepMeta) bool {
	aCount := 0
	for k, av := range a {
		if !av.Optional {
			continue
		}
		aCount++
		if !b[k].Optional {
			return false
		}
	}
	bCount := 0
	for _, bv := range b {
		if bv.Optional {
			bCount++
		}
	}
	return aCount == bCount
}

func nilIfEmpty(m map[string]string) map[string]string {
	if len(m) == 0 {
		return nil
	}
	return m
}

func equalStringMaps(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, av := range a {
		bv, ok := b[k]
		if !ok || av != bv {
			return false
		}
	}
	return true
}

func comparePackages(a, b Package) int {
	if c := strings.Compare(a.Name, b.Name); c != 0 {
		return c
	}
	if c := compareVersions(a.Version, b.Version); c != 0 {
		return c
	}
	if c := strings.Compare(a.Resolved, b.Resolved); c != 0 {
		return c
	}
	return strings.Compare(a.Integrity, b.Integrity)
}

func compareVersions(a, b string) int {
	va, errA := semver.NewVersion(a)
	vb, errB := semver.NewVersion(b)
	if errA == nil && errB == nil {
		if c := va.Compare(vb); c != 0 {
			return c
		}
	}
	return strings.Compare(a, b)
}
