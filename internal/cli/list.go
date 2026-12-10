package cli

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"

	"github.com/spf13/cobra"
	"github.com/tako-dayo8/n1/internal/lockfile"
	"github.com/tako-dayo8/n1/internal/project"
)

func newListCmd(opts Options) *cobra.Command {
	return &cobra.Command{
		Use:     "list",
		Aliases: []string{"ls"},
		Short:   "List project packages and resolved versions",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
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

			out := cmd.OutOrStdout()
			if len(pkg.Dependencies) == 0 && len(pkg.DevDependencies) == 0 {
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
			}

			return nil
		},
	}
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
