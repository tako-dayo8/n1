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

func newNodeCmd(opts Options) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "node",
		Short: "Manage Node.js runtimes",
	}

	cmd.AddCommand(
		newNodeUseCmd(opts),
		newNodeListCmd(opts),
		newNodeInstallCmd(),
		newNodeUninstallCmd(opts),
	)

	return cmd
}

func newNodeInstallCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "install <version...>",
		Aliases: []string{"i"},
		Short:   "Download and install one or more Node.js versions without switching",
		Args:    cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 0 {
				return errors.New(`missing Node.js version (usage: n1 node install <version...>, e.g. "n1 node install 22 lts")`)
			}

			specs := make([]string, 0, len(args))
			seenSpecs := make(map[string]bool, len(args))
			for _, arg := range args {
				spec := strings.TrimSpace(arg)
				if spec == "" {
					return errors.New("version cannot be empty")
				}
				if seenSpecs[spec] {
					continue
				}
				seenSpecs[spec] = true
				specs = append(specs, spec)
			}

			cfg, err := config.Load()
			if err != nil {
				return fmt.Errorf("load config: %w", err)
			}

			mgr := toolchain.NewManager(cfg)
			mgr.ProgressWriter = cmd.ErrOrStderr()

			seenVersions := make(map[string]bool, len(specs))
			for _, spec := range specs {
				installed, err := mgr.EnsureVersion(cmd.Context(), spec)
				if err != nil {
					return fmt.Errorf("install Node.js %q: %w", spec, err)
				}
				if !seenVersions[installed.Version] {
					seenVersions[installed.Version] = true
					if _, err := fmt.Fprintf(cmd.OutOrStdout(), "Installed Node.js v%s at %s\n", installed.Version, installed.Dir); err != nil {
						return err
					}
				}
			}

			return nil
		},
	}
}

func newNodeUninstallCmd(opts Options) *cobra.Command {
	var force bool

	cmd := &cobra.Command{
		Use:     "uninstall <version...>",
		Aliases: []string{"rm", "remove"},
		Short:   "Uninstall one or more locally installed Node.js versions",
		Args:    cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 0 {
				return errors.New(`missing Node.js version (usage: n1 node uninstall <version...>, e.g. "n1 node uninstall 22")`)
			}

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

			mgr := toolchain.NewManager(cfg)
			res, err := mgr.Uninstall(args, toolchain.UninstallOptions{
				WorkDir: workDir,
				Force:   force,
			})
			if err != nil {
				return err
			}

			out := cmd.OutOrStdout()
			for _, item := range res.Removed {
				if _, err := fmt.Fprintf(out, "Uninstalled Node.js v%s\n", item.Version); err != nil {
					return err
				}
			}

			if res.RemovedDefault {
				if _, err := fmt.Fprintf(
					cmd.ErrOrStderr(),
					"Warning: removed global default Node.js v%s; run \"n1 node use -g <version>\" to set a new default\n",
					res.DefaultVersion,
				); err != nil {
					return err
				}
			}

			return nil
		},
	}

	cmd.Flags().BoolVarP(&force, "force", "f", false, "Force uninstall even if the version is active or global default")
	return cmd
}
