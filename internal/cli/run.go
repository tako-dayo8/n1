package cli

import (
	"fmt"
	"os"
	"slices"

	"github.com/spf13/cobra"

	"github.com/tako-dayo8/n1/internal/config"
	"github.com/tako-dayo8/n1/internal/runner"
)

func newRunCmd(opts Options) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "run [script] [args...]",
		Short: "Run a script defined in package.json",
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

			if len(args) == 0 {
				_, scripts, err := r.ListScripts(workDir)
				if err != nil {
					return err
				}
				if len(scripts) == 0 {
					_, err = fmt.Fprintln(cmd.OutOrStdout(), "No scripts defined in package.json.")
					return err
				}

				names := make([]string, 0, len(scripts))
				for name := range scripts {
					names = append(names, name)
				}
				slices.Sort(names)

				if _, err := fmt.Fprintln(cmd.OutOrStdout(), "Available scripts:"); err != nil {
					return err
				}
				for _, name := range names {
					if _, err := fmt.Fprintf(cmd.OutOrStdout(), "  %s: %s\n", name, scripts[name]); err != nil {
						return err
					}
				}
				return nil
			}

			extraArgs := args[1:]
			if len(extraArgs) > 0 && extraArgs[0] == "--" {
				extraArgs = extraArgs[1:]
			}

			return r.RunScript(cmd.Context(), workDir, args[0], extraArgs)
		},
	}
	cmd.Flags().SetInterspersed(false)
	return cmd
}
