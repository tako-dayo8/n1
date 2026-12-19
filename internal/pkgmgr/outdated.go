package pkgmgr

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	"golang.org/x/sync/errgroup"

	"github.com/tako-dayo8/n1/internal/lockfile"
	"github.com/tako-dayo8/n1/internal/project"
	"github.com/tako-dayo8/n1/internal/resolver"
)

// OutdatedEntry describes a direct dependency that has a newer wanted or latest
// version available in the registry.
type OutdatedEntry struct {
	Name     string `json:"name"`
	Current  string `json:"current"`
	Wanted   string `json:"wanted"`
	Latest   string `json:"latest"`
	Declared string `json:"declared"`
	Type     string `json:"type"`
}

type declaredDep struct {
	name     string
	declared string
	depType  string
}

// Outdated inspects direct dependencies in package.json (dependencies,
// devDependencies, optionalDependencies, and peerDependencies) and compares
// their installed lockfile versions against the latest in-range ("wanted") and
// latest stable ("latest") registry versions.
//
// When pkgs is non-empty, only the specified packages are inspected (returning
// ErrPackageNotInManifest if any name is not declared in package.json).
// Entries where Current != Wanted || Current != Latest are returned sorted by
// Name ascending.
func (m *Manager) Outdated(ctx context.Context, startDir string, pkgs []string) ([]OutdatedEntry, error) {
	ctx, reg, _, _, conc, err := m.prepare(ctx)
	if err != nil {
		return nil, err
	}

	requested, err := parsePackageNamesOnly(pkgs, "pass package names without version ranges")
	if err != nil {
		return nil, err
	}

	projectDir, err := project.FindRoot(startDir)
	if err != nil {
		return nil, err
	}

	pkg, err := project.ReadPackageJSON(projectDir)
	if err != nil {
		return nil, err
	}

	declaredMap := collectDeclaredDepsForOutdated(pkg)
	var targets []declaredDep
	if len(requested) > 0 {
		targets = make([]declaredDep, 0, len(requested))
		for _, name := range requested {
			dep, ok := declaredMap[name]
			if !ok {
				return nil, fmt.Errorf("%q: %w", name, ErrPackageNotInManifest)
			}
			targets = append(targets, dep)
		}
	} else {
		targets = make([]declaredDep, 0, len(declaredMap))
		for _, dep := range declaredMap {
			targets = append(targets, dep)
		}
	}

	if len(targets) == 0 {
		return []OutdatedEntry{}, nil
	}

	lf, lfErr := lockfile.Read(projectDir)
	if lfErr != nil {
		if errors.Is(lfErr, lockfile.ErrNotFound) || errors.Is(lfErr, lockfile.ErrUnsupportedVersion) {
			lf = nil
		} else {
			return nil, lfErr
		}
	}

	entries := make([]OutdatedEntry, 0, len(targets))
	var mu sync.Mutex

	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(conc)

	for _, target := range targets {
		dep := target
		g.Go(func() error {
			meta, fetchErr := reg.FetchPackageMeta(gctx, dep.name)
			if fetchErr != nil {
				return fmt.Errorf("fetch metadata for %q: %w", dep.name, fetchErr)
			}

			wantedVM, wantedErr := resolver.MatchVersion(dep.declared, meta)
			if wantedErr != nil {
				return fmt.Errorf("resolve wanted version for %s@%s: %w", dep.name, dep.declared, wantedErr)
			}
			latestVM, latestErr := resolver.MatchVersion("", meta)
			if latestErr != nil {
				return fmt.Errorf("resolve latest version for %q: %w", dep.name, latestErr)
			}

			current := ""
			if lf != nil {
				current = strings.TrimSpace(lf.Root.Resolved[dep.name])
			}
			wanted := strings.TrimSpace(wantedVM.Version)
			latest := strings.TrimSpace(latestVM.Version)

			if current == wanted && current == latest {
				return nil
			}

			mu.Lock()
			entries = append(entries, OutdatedEntry{
				Name:     dep.name,
				Current:  current,
				Wanted:   wanted,
				Latest:   latest,
				Declared: dep.declared,
				Type:     dep.depType,
			})
			mu.Unlock()
			return nil
		})
	}

	if err := g.Wait(); err != nil {
		return nil, err
	}

	slices.SortFunc(entries, func(a, b OutdatedEntry) int {
		return strings.Compare(a.Name, b.Name)
	})
	return entries, nil
}

// collectDeclaredDepsForOutdated collects all declared direct dependencies in
// pkg keyed by package name. When a package appears in multiple sections,
// precedence matches dependency resolution semantics:
// optionalDependencies > dependencies > devDependencies > peerDependencies.
func collectDeclaredDepsForOutdated(pkg *project.PackageJSON) map[string]declaredDep {
	out := make(map[string]declaredDep)
	if pkg == nil {
		return out
	}

	addSection := func(deps map[string]string, depType string) {
		for name, declared := range deps {
			out[name] = declaredDep{
				name:     name,
				declared: declared,
				depType:  depType,
			}
		}
	}

	addSection(pkg.PeerDependencies, "peerDependencies")
	addSection(pkg.DevDependencies, "devDependencies")
	addSection(pkg.Dependencies, "dependencies")
	addSection(pkg.OptionalDependencies, "optionalDependencies")
	return out
}
