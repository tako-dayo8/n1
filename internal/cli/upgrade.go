package cli

import (
	"errors"
	"fmt"
	"strings"

	"github.com/Masterminds/semver/v3"
	"github.com/spf13/cobra"

	"github.com/tako-dayo8/n1/internal/config"
	"github.com/tako-dayo8/n1/internal/selfupdate"
)

func newUpgradeCmd(opts Options) *cobra.Command {
	var checkOnly bool

	cmd := &cobra.Command{
		Use:   "upgrade [version]",
		Short: "Upgrade n1 to the latest or a specified release",
		Args:  cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) > 1 {
				return errors.New("expected at most one version argument (usage: n1 upgrade [version] [--check])")
			}

			var targetVersion string
			if len(args) == 1 {
				targetVersion = strings.TrimSpace(args[0])
				if targetVersion == "" {
					return errors.New("version cannot be empty (usage: n1 upgrade [version] [--check])")
				}
			}

			currentVersion := opts.Version
			if currentVersion == "" {
				currentVersion = Version
			}

			cfg, err := config.Load()
			if err != nil {
				return fmt.Errorf("load config: %w", err)
			}

			mgr := selfupdate.NewManager(cfg)
			mgr.ProgressWriter = cmd.ErrOrStderr()

			res, err := mgr.Upgrade(cmd.Context(), selfupdate.Options{
				CurrentVersion: currentVersion,
				TargetVersion:  targetVersion,
				ExecutablePath: opts.ExecutablePath,
				CheckOnly:      checkOnly,
				SyncShims:      true,
			})
			if err != nil {
				return err
			}

			out := cmd.OutOrStdout()
			if res.AlreadyLatest {
				_, err = fmt.Fprintf(out, "n1 is already up to date (v%s)\n", res.CurrentVersion)
				return err
			}
			if res.CheckOnly {
				if isOlderVersion(res.TargetVersion, res.CurrentVersion) {
					_, err = fmt.Fprintf(out, "Target version: v%s (current: v%s)\n", res.TargetVersion, res.CurrentVersion)
					return err
				}
				_, err = fmt.Fprintf(out, "Update available: v%s -> v%s\n", res.CurrentVersion, res.TargetVersion)
				return err
			}
			if res.Upgraded {
				_, err = fmt.Fprintf(out, "Upgraded n1 from v%s to v%s (%s)\n", res.CurrentVersion, res.TargetVersion, res.ExecutablePath)
				return err
			}

			return nil
		},
	}

	cmd.Flags().BoolVar(&checkOnly, "check", false, "Check for updates without downloading or replacing n1")
	return cmd
}

func isOlderVersion(target, current string) bool {
	targetVer, err := semver.NewVersion(target)
	if err != nil {
		return false
	}
	currentVer, err := semver.NewVersion(current)
	if err != nil {
		return false
	}
	return targetVer.LessThan(currentVer)
}
