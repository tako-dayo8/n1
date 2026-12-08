package cli

import (
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/tako-dayo8/n1/internal/config"
	"github.com/tako-dayo8/n1/internal/pkgmgr"
)

func newAddCmd(opts Options) *cobra.Command {
	var saveDev bool

	cmd := &cobra.Command{
		Use:   "add <pkg...>",
		Short: "Add packages to package.json and install them",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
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
	return cmd
}
