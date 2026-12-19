package cli

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/tako-dayo8/n1/internal/config"
	"github.com/tako-dayo8/n1/internal/doctor"
	"github.com/tako-dayo8/n1/internal/runner"
)

func newDoctorCmd(opts Options) *cobra.Command {
	var (
		fix    bool
		online bool
		asJSON bool
	)

	cmd := &cobra.Command{
		Use:   "doctor",
		Short: "Diagnose the n1 environment and optionally repair safe issues",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := config.Load()
			if err != nil {
				return fmt.Errorf("load config: %w", err)
			}

			version := opts.Version
			if version == "" {
				version = Version
			}

			report, err := doctor.NewRunner(cfg).Run(cmd.Context(), doctor.Options{
				Fix:            fix,
				Online:         online,
				WorkDir:        opts.WorkDir,
				Version:        version,
				ExecutablePath: opts.ExecutablePath,
			})
			if err != nil {
				return err
			}

			out := cmd.OutOrStdout()
			if asJSON {
				if err := doctor.FormatJSON(out, *report); err != nil {
					return err
				}
			} else if err := doctor.FormatText(out, *report); err != nil {
				return err
			}

			if report.HasFailures() {
				return &runner.ExitCodeError{Code: 1}
			}
			return nil
		},
	}

	cmd.Flags().BoolVar(&fix, "fix", false, "Automatically repair safe issues")
	cmd.Flags().BoolVar(&online, "online", false, "Check network connectivity to Node.js mirror and npm registry")
	cmd.Flags().BoolVar(&asJSON, "json", false, "Output diagnostic report in JSON format")
	return cmd
}
