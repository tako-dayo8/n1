package cli

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"
	"github.com/tako-dayo8/n1/internal/config"
	"github.com/tako-dayo8/n1/internal/toolchain"
)

func newUseCmd(opts Options) *cobra.Command {
	var global bool

	cmd := &cobra.Command{
		Use:   "use <version>",
		Short: "Install and switch to a Node.js version",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			spec := strings.TrimSpace(args[0])
			if spec == "" {
				return errors.New("version cannot be empty")
			}

			workDir := opts.WorkDir
			if !global && workDir == "" {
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
			mgr.ProgressWriter = cmd.ErrOrStderr()
			installed, writtenPath, err := mgr.Use(cmd.Context(), spec, workDir, global)
			if err != nil {
				return err
			}

			if global {
				_, err = fmt.Fprintf(cmd.OutOrStdout(), "Using Node.js v%s (set as global default in %s)\n", installed.Version, writtenPath)
				return err
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "Using Node.js v%s (pinned in %s)\n", installed.Version, writtenPath)
			return err
		},
	}

	cmd.Flags().BoolVarP(&global, "global", "g", false, "Set the global default Node.js version")
	return cmd
}
