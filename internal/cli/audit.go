package cli

import (
	"errors"
	"fmt"
	"os"

	"github.com/spf13/cobra"

	"github.com/tako-dayo8/n1/internal/audit"
	"github.com/tako-dayo8/n1/internal/config"
	"github.com/tako-dayo8/n1/internal/lockfile"
	"github.com/tako-dayo8/n1/internal/pkgmgr"
	"github.com/tako-dayo8/n1/internal/project"
	"github.com/tako-dayo8/n1/internal/runner"
)

func newAuditCmd(opts Options) *cobra.Command {
	var (
		auditLevel string
		fix        bool
		force      bool
		dryRun     bool
		asJSON     bool
	)

	cmd := &cobra.Command{
		Use:   "audit",
		Short: "Scan dependencies for known security vulnerabilities",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if !fix && force {
				return errors.New("--force can only be used together with --fix")
			}
			if !fix && dryRun {
				return errors.New("--dry-run can only be used together with --fix")
			}

			level, err := audit.ParseAuditLevel(auditLevel)
			if err != nil {
				return err
			}

			cfg, err := config.Load()
			if err != nil {
				return fmt.Errorf("load config: %w", err)
			}

			workDir := opts.WorkDir
			if workDir == "" {
				workDir, err = os.Getwd()
				if err != nil {
					return fmt.Errorf("get working directory: %w", err)
				}
			}

			out := cmd.OutOrStdout()

			if fix {
				mgr := pkgmgr.NewManager(cfg)
				mgr.ProgressWriter = cmd.ErrOrStderr()

				fixReport, err := mgr.AuditFix(cmd.Context(), workDir, pkgmgr.AuditFixOptions{
					Force:      force,
					DryRun:     dryRun,
					AuditLevel: level,
				})
				if err != nil {
					return err
				}

				if asJSON {
					if err := audit.FormatFixReportJSON(out, *fixReport); err != nil {
						return err
					}
				} else if err := audit.FormatFixReportText(out, *fixReport); err != nil {
					return err
				}

				if fixReport.After.ExceedsLevel(level) {
					return &runner.ExitCodeError{Code: 1}
				}
				return nil
			}

			projectRoot, err := project.FindRoot(workDir)
			if err != nil {
				return err
			}

			lf, err := lockfile.Read(projectRoot)
			if err != nil {
				if errors.Is(err, lockfile.ErrNotFound) {
					return fmt.Errorf("%w; run \"n1 install\" first", err)
				}
				return err
			}

			report, err := audit.NewClient(cfg.Registry).Scan(cmd.Context(), lf, level)
			if err != nil {
				return err
			}

			if asJSON {
				if err := audit.FormatReportJSON(out, *report); err != nil {
					return err
				}
			} else if err := audit.FormatReportText(out, *report); err != nil {
				return err
			}

			if report.ExceedsLevel(level) {
				return &runner.ExitCodeError{Code: 1}
			}
			return nil
		},
	}

	cmd.Flags().StringVar(&auditLevel, "audit-level", string(audit.DefaultAuditLevel), "Minimum vulnerability severity that exits with code 1 (low, moderate, high, critical)")
	cmd.Flags().BoolVar(&fix, "fix", false, "Automatically fix vulnerabilities within allowed SemVer ranges")
	cmd.Flags().BoolVar(&force, "force", false, "Allow major upgrades to direct dependencies (requires --fix)")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "Show planned fixes without modifying files (requires --fix)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "Output audit report in JSON format")
	return cmd
}
