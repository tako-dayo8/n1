package cli

import (
	"errors"
	"fmt"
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
