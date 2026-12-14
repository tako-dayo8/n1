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

			if len(pkg.Dependencies) == 0 && len(pkg.DevDependencies) == 0 && len(pkg.OptionalDependencies) == 0 {
				_, err := fmt.Fprint(out, "Dependencies:\n  (none)\n")
				return err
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
				if err := writeDependencySection(out, "OptionalDependencies:", pkg.OptionalDependencies, resolved); err != nil {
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
