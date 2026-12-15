package cli

import (
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/tako-dayo8/n1/internal/config"
	"github.com/tako-dayo8/n1/internal/globalpkg"
	"github.com/tako-dayo8/n1/internal/pkgmgr"
)

func newRemoveCmd(opts Options) *cobra.Command {
	var global bool

	cmd := &cobra.Command{
		Use:     "remove <pkg...>",
		Aliases: []string{"rm"},
		Short:   "Remove packages from package.json or global packages",
		Args:    cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := config.Load()
			if err != nil {
				return fmt.Errorf("load config: %w", err)
			}

			if global {
				mgr := globalpkg.NewManager(cfg)
				mgr.ProgressWriter = cmd.ErrOrStderr()

				res, err := mgr.Remove(cmd.Context(), args)
				if err != nil {
					return err
				}

				if len(res.RemovedBins) > 0 {
					_, err = fmt.Fprintf(
						cmd.OutOrStdout(),
						"Removed globally: %s (bins removed: %s)\n",
						strings.Join(res.Removed, ", "),
						strings.Join(res.RemovedBins, ", "),
					)
					return err
				}
				_, err = fmt.Fprintf(cmd.OutOrStdout(), "Removed globally: %s\n", strings.Join(res.Removed, ", "))
				return err
			}

			workDir := opts.WorkDir
			if workDir == "" {
				var err error
				workDir, err = os.Getwd()
				if err != nil {
					return fmt.Errorf("get working directory: %w", err)
				}
			}

			mgr := pkgmgr.NewManager(cfg)
			mgr.ProgressWriter = cmd.ErrOrStderr()

			res, err := mgr.Remove(cmd.Context(), workDir, args)
			if err != nil {
				return err
			}

			_, err = fmt.Fprintf(cmd.OutOrStdout(), "Removed %s (%d packages remaining)\n", strings.Join(res.Removed, ", "), res.TotalPackages)
			return err
		},
	}

	cmd.Flags().BoolVarP(&global, "global", "g", false, "Remove globally installed packages")
	return cmd
}
