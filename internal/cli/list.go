package cli

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"

	"github.com/spf13/cobra"
	"github.com/tako-dayo8/n1/internal/config"
	"github.com/tako-dayo8/n1/internal/globalpkg"
	"github.com/tako-dayo8/n1/internal/lockfile"
	"github.com/tako-dayo8/n1/internal/platform"
	"github.com/tako-dayo8/n1/internal/project"
)

func newListCmd(opts Options) *cobra.Command {
	var global bool

	cmd := &cobra.Command{
		Use:     "list",
		Aliases: []string{"ls"},
		Short:   "List project or global packages",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			out := cmd.OutOrStdout()

			if global {
				cfg, err := config.Load()
				if err != nil {
					return fmt.Errorf("load config: %w", err)
				}

				entries, err := globalpkg.NewManager(cfg).List()
				if err != nil {
					return err
				}

				return writeGlobalPackageList(out, entries)
			}

			projectRoot, err := project.FindRoot(opts.WorkDir)
			if err != nil {
				return err
			}

			pkg, err := project.ReadPackageJSON(projectRoot)
			if err != nil {
				return err
			}

			var resolved map[string]string
			lf, err := lockfile.Read(projectRoot)
			if err != nil {
				if !errors.Is(err, lockfile.ErrNotFound) {
					return err
				}
			} else if lf != nil {
				resolved = lf.Root.Resolved
			}

			if len(pkg.Dependencies) == 0 && len(pkg.DevDependencies) == 0 &&
				len(pkg.OptionalDependencies) == 0 && len(pkg.PeerDependencies) == 0 {
				_, err := fmt.Fprint(out, "Dependencies:\n  (none)\n")
				return err
			}

			var optResolved map[string]string
			if len(pkg.OptionalDependencies) > 0 {
				optResolved, err = filterOptionalResolvedForHost(pkg.OptionalDependencies, lf)
				if err != nil {
					return err
				}
			}

			wroteSection := false
			if len(pkg.Dependencies) > 0 {
				if err := writeDependencySection(out, "Dependencies:", pkg.Dependencies, resolved); err != nil {
					return err
				}
				wroteSection = true
			}

			if len(pkg.DevDependencies) > 0 {
				if wroteSection {
					if _, err := fmt.Fprintln(out); err != nil {
						return err
					}
				}
				if err := writeDependencySection(out, "DevDependencies:", pkg.DevDependencies, resolved); err != nil {
					return err
				}
				wroteSection = true
			}

			if len(pkg.OptionalDependencies) > 0 {
				if wroteSection {
					if _, err := fmt.Fprintln(out); err != nil {
						return err
					}
				}
				if err := writeDependencySection(out, "OptionalDependencies:", pkg.OptionalDependencies, optResolved); err != nil {
					return err
				}
				wroteSection = true
			}

			if len(pkg.PeerDependencies) > 0 {
				if wroteSection {
					if _, err := fmt.Fprintln(out); err != nil {
						return err
					}
				}
				if err := writePeerDependencySection(out, "PeerDependencies:", pkg.PeerDependencies, pkg.PeerDependenciesMeta, resolved); err != nil {
					return err
				}
			}

			return nil
		},
	}

	cmd.Flags().BoolVarP(&global, "global", "g", false, "List globally installed packages")
	return cmd
}

func writeGlobalPackageList(out io.Writer, entries []globalpkg.InstalledEntry) error {
	if _, err := fmt.Fprintln(out, "Global packages:"); err != nil {
		return err
	}
	if len(entries) == 0 {
		_, err := fmt.Fprintln(out, "  (none)")
		return err
	}

	labels := make([]string, len(entries))
	maxLabelLen := 0
	for i, entry := range entries {
		labels[i] = fmt.Sprintf("%s@%s", entry.Name, entry.Version)
		if len(entry.Bins) > 0 && len(labels[i]) > maxLabelLen {
			maxLabelLen = len(labels[i])
		}
	}

	for i, entry := range entries {
		if len(entry.Bins) > 0 {
			pad := strings.Repeat(" ", maxLabelLen-len(labels[i])+3)
			if _, err := fmt.Fprintf(out, "  %s%s(bins: %s)\n", labels[i], pad, strings.Join(entry.Bins, ", ")); err != nil {
				return err
			}
			continue
		}
		if _, err := fmt.Fprintf(out, "  %s\n", labels[i]); err != nil {
			return err
		}
	}

	return nil
}

func filterOptionalResolvedForHost(optDeps map[string]string, lf *lockfile.Lockfile) (map[string]string, error) {
	if lf == nil || len(lf.Root.Resolved) == 0 {
		return nil, nil
	}
	if len(lf.Packages) == 0 {
		return lf.Root.Resolved, nil
	}

	host, err := platform.Detect()
	if err != nil {
		return nil, err
	}

	pkgMap := lf.PackageMap()
	filtered := make(map[string]string, len(optDeps))
	for name := range optDeps {
		ver, ok := lf.Root.Resolved[name]
		if !ok || ver == "" {
			continue
		}
		if p, exists := pkgMap[lockfile.PackageKey(name, ver)]; exists && !host.Matches(p.OS, p.CPU, p.Libc) {
			continue
		}
		filtered[name] = ver
	}
	return filtered, nil
}

func writeDependencySection(out io.Writer, title string, deps, resolved map[string]string) error {
	if _, err := fmt.Fprintln(out, title); err != nil {
		return err
	}

	for _, name := range slices.Sorted(maps.Keys(deps)) {
		spec := deps[name]
		if ver, ok := resolved[name]; ok && ver != "" {
			if _, err := fmt.Fprintf(out, "  %s %s -> %s\n", name, spec, ver); err != nil {
				return err
			}
			continue
		}
		if _, err := fmt.Fprintf(out, "  %s %s (not installed)\n", name, spec); err != nil {
			return err
		}
	}

	return nil
}

func writePeerDependencySection(
	out io.Writer,
	title string,
	deps map[string]string,
	meta map[string]project.PeerDepMeta,
	resolved map[string]string,
) error {
	if _, err := fmt.Fprintln(out, title); err != nil {
		return err
	}

	for _, name := range slices.Sorted(maps.Keys(deps)) {
		spec := deps[name]
		optNote := ""
		if meta[name].Optional {
			optNote = " (optional)"
		}
		if ver, ok := resolved[name]; ok && ver != "" {
			if _, err := fmt.Fprintf(out, "  %s %s -> %s%s\n", name, spec, ver, optNote); err != nil {
				return err
			}
			continue
		}
		if _, err := fmt.Fprintf(out, "  %s %s (not installed)%s\n", name, spec, optNote); err != nil {
			return err
		}
	}

	return nil
}
