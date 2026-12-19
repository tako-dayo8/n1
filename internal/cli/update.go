package cli

import (
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/tako-dayo8/n1/internal/config"
	"github.com/tako-dayo8/n1/internal/globalpkg"
	"github.com/tako-dayo8/n1/internal/pkgmgr"
)

func newUpdateCmd(opts Options) *cobra.Command {
	var (
		latest bool
		global bool
	)

	cmd := &cobra.Command{
		Use:   "update [pkg...]",
		Short: "Update project or global packages",
		Args:  cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := config.Load()
			if err != nil {
				return fmt.Errorf("load config: %w", err)
			}

			out := cmd.OutOrStdout()

			if global {
				mgr := globalpkg.NewManager(cfg)
				mgr.ProgressWriter = cmd.ErrOrStderr()

				res, err := mgr.Update(cmd.Context(), args)
				if err != nil {
					return err
				}

				return writeGlobalUpdateResult(out, args, res)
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

			res, err := mgr.Update(cmd.Context(), workDir, args, latest)
			if err != nil {
				return err
			}

			return writeProjectUpdateResult(out, res)
		},
	}

	cmd.Flags().BoolVar(&latest, "latest", false, "Update packages to their latest stable versions (updating package.json ranges)")
	cmd.Flags().BoolVarP(&global, "global", "g", false, "Update globally installed packages")
	return cmd
}

func writeProjectUpdateResult(out io.Writer, res *pkgmgr.UpdateResult) error {
	if res == nil || len(res.Changes) == 0 {
		_, err := fmt.Fprintln(out, "All dependencies are up to date.")
		return err
	}

	if _, err := fmt.Fprintf(out, "Updated %d %s in %s:\n",
		len(res.Changes),
		pluralizeWord(len(res.Changes), "package", "packages"),
		res.ProjectDir,
	); err != nil {
		return err
	}

	maxNameLen := 0
	for _, ch := range res.Changes {
		if len(ch.Name) > maxNameLen {
			maxNameLen = len(ch.Name)
		}
	}

	for _, ch := range res.Changes {
		fromVer := ch.From
		if fromVer == "" {
			fromVer = "(not installed)"
		}
		toVer := ch.To
		if toVer == "" {
			toVer = "(removed)"
		}
		rangeSuffix := ""
		if ch.OldRange != "" && ch.NewRange != "" && ch.OldRange != ch.NewRange {
			rangeSuffix = fmt.Sprintf(" (package.json: %s -> %s)", ch.OldRange, ch.NewRange)
		}
		if _, err := fmt.Fprintf(out, "  %-*s  %s -> %s%s\n", maxNameLen, ch.Name, fromVer, toVer, rangeSuffix); err != nil {
			return err
		}
	}

	return nil
}

func writeGlobalUpdateResult(out io.Writer, args []string, res *globalpkg.UpdateResult) error {
	if res == nil || (len(res.Updated) == 0 && len(res.UpToDate) == 0 && len(args) == 0) {
		_, err := fmt.Fprintln(out, "No global packages installed.")
		return err
	}

	if len(res.Updated) == 0 {
		_, err := fmt.Fprintln(out, "All global packages are up to date.")
		return err
	}

	if _, err := fmt.Fprintf(out, "Updated %d global %s:\n",
		len(res.Updated),
		pluralizeWord(len(res.Updated), "package", "packages"),
	); err != nil {
		return err
	}

	maxNameLen := 0
	for _, ch := range res.Updated {
		if len(ch.Name) > maxNameLen {
			maxNameLen = len(ch.Name)
		}
	}

	for _, ch := range res.Updated {
		binsSuffix := ""
		if len(ch.Bins) > 0 {
			binsSuffix = fmt.Sprintf(" (bins: %s)", strings.Join(ch.Bins, ", "))
		}
		if ch.From != "" {
			if _, err := fmt.Fprintf(out, "  %-*s  %s -> %s%s\n", maxNameLen, ch.Name, ch.From, ch.To, binsSuffix); err != nil {
				return err
			}
			continue
		}
		if _, err := fmt.Fprintf(out, "  %-*s  %s%s\n", maxNameLen, ch.Name, ch.To, binsSuffix); err != nil {
			return err
		}
	}

	return nil
}

func pluralizeWord(n int, singular, plural string) string {
	if n == 1 {
		return singular
	}
	return plural
}
