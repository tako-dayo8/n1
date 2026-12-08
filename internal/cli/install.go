package cli

import (
	"fmt"
	"os"

	"github.com/spf13/cobra"

	"github.com/tako-dayo8/n1/internal/config"
	"github.com/tako-dayo8/n1/internal/pkgmgr"
)

func newInstallCmd(opts Options) *cobra.Command {
	var frozenLockfile bool

	cmd := &cobra.Command{
		Use:     "install",
		Aliases: []string{"i"},
		Short:   "Install dependencies from package.json and n1.lock",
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

			mgr := pkgmgr.NewManager(cfg)
			mgr.ProgressWriter = cmd.ErrOrStderr()

			res, err := mgr.Install(cmd.Context(), workDir, frozenLockfile)
			if err != nil {
				return err
			}

			if res.FromLockfile {
				_, err = fmt.Fprintf(cmd.OutOrStdout(), "Installed %d packages (from n1.lock)\n", res.TotalPackages)
				return err
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "Installed %d packages\n", res.TotalPackages)
			return err
		},
	}

	cmd.Flags().BoolVar(&frozenLockfile, "frozen-lockfile", false, "Fail if n1.lock is missing or out of date")
	return cmd
}
