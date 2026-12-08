package cli

import (
	"fmt"
	"os"

	"github.com/spf13/cobra"

	"github.com/tako-dayo8/n1/internal/config"
	"github.com/tako-dayo8/n1/internal/runner"
)

func newXCmd(opts Options) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "x <pkg>[@<version>] [args...]",
		Short: "Execute a package binary (equivalent to n1x)",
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

			r := runner.New(cfg)
			r.Stdout = cmd.OutOrStdout()
			r.Stderr = cmd.ErrOrStderr()
			r.Stdin = cmd.InOrStdin()

			return r.RunX(cmd.Context(), workDir, args[0], args[1:])
		},
	}
	cmd.Flags().SetInterspersed(false)
	return cmd
}
