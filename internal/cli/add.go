package cli

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/tako-dayo8/n1/internal/config"
	"github.com/tako-dayo8/n1/internal/globalpkg"
	"github.com/tako-dayo8/n1/internal/pkgmgr"
)

func newAddCmd(opts Options) *cobra.Command {
	var (
		saveDev bool
		global  bool
	)

	cmd := &cobra.Command{
		Use:   "add <pkg...>",
		Short: "Add packages to package.json or install them globally",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if global && saveDev {
				return errors.New("cannot use --global (-g) and --save-dev (-D) together")
			}

			cfg, err := config.Load()
			if err != nil {
				return fmt.Errorf("load config: %w", err)
			}

			if global {
				mgr := globalpkg.NewManager(cfg)
				mgr.ProgressWriter = cmd.ErrOrStderr()

				res, err := mgr.Add(cmd.Context(), args)
				if err != nil {
					return err
				}

				out := cmd.OutOrStdout()
				for _, entry := range res.Installed {
					if len(entry.Bins) > 0 {
						if _, err := fmt.Fprintf(out, "Installed globally: %s@%s (bins: %s)\n", entry.Name, entry.Version, strings.Join(entry.Bins, ", ")); err != nil {
							return err
						}
						continue
					}
					if _, err := fmt.Fprintf(out, "Installed globally: %s@%s\n", entry.Name, entry.Version); err != nil {
						return err
					}
				}
				return nil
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

			res, err := mgr.Add(cmd.Context(), workDir, args, saveDev)
			if err != nil {
				return err
			}

			names := make([]string, 0, len(res.Added))
			for name := range res.Added {
				names = append(names, name)
			}
			slices.Sort(names)

			entries := make([]string, 0, len(names))
			for _, name := range names {
				entries = append(entries, fmt.Sprintf("%s@%s", name, res.Added[name]))
			}

			_, err = fmt.Fprintf(cmd.OutOrStdout(), "Added %s (%d packages)\n", strings.Join(entries, ", "), res.TotalPackages)
			return err
		},
	}

	cmd.Flags().BoolVarP(&saveDev, "save-dev", "D", false, "Add packages to devDependencies")
	cmd.Flags().BoolVarP(&global, "global", "g", false, "Install packages globally")
	return cmd
}
