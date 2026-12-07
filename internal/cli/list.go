package cli

import (
	"fmt"
	"os"

	"github.com/spf13/cobra"
	"github.com/tako-dayo8/n1/internal/config"
	"github.com/tako-dayo8/n1/internal/toolchain"
)

func newListCmd(opts Options) *cobra.Command {
	return &cobra.Command{
		Use:     "list",
		Aliases: []string{"ls"},
		Short:   "List installed Node.js versions",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			workDir := opts.WorkDir
			if workDir == "" {
				var err error
				workDir, err = os.Getwd()
				if err != nil {
					return fmt.Errorf("get working directory: %w", err)
				}
			}

			cfg, err := config.Load()
			if err != nil {
				return fmt.Errorf("load config: %w", err)
			}

			mgr := toolchain.NewManager(cfg)
			installed, err := mgr.ListInstalled()
			if err != nil {
				return err
			}

			active, activeErr := mgr.ResolveActive(cmd.Context(), workDir)
			if activeErr != nil {
				active = nil
			}

			out := cmd.OutOrStdout()
			if len(installed) == 0 {
				if _, err := fmt.Fprintln(out, `No Node.js versions installed. Run "n1 use <version>" to install one.`); err != nil {
					return err
				}
			} else {
				for _, item := range installed {
					if active != nil && item.Version == active.Version {
						if _, err := fmt.Fprintf(out, "* v%s (active: %s)\n", item.Version, active.Source); err != nil {
							return err
						}
					} else {
						if _, err := fmt.Fprintf(out, "  v%s\n", item.Version); err != nil {
							return err
						}
					}
				}
			}

			if active != nil && !active.Installed && active.Source != toolchain.SourceLatestLTS {
				if _, err := fmt.Fprintf(out, "\nActive version v%s (%s) is not installed yet. Run \"n1 use %s\" to install it.\n", active.Version, active.Source, active.Spec); err != nil {
					return err
				}
			}

			return nil
		},
	}
}
