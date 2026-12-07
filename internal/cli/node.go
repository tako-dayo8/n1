package cli

import (
	"errors"
	"fmt"
	"strings"

	"github.com/spf13/cobra"
	"github.com/tako-dayo8/n1/internal/config"
	"github.com/tako-dayo8/n1/internal/toolchain"
)

func newNodeCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "node",
		Short: "Manage Node.js runtimes",
	}

	cmd.AddCommand(
		newNodeInstallCmd(),
	)

	return cmd
}

func newNodeInstallCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "install <version>",
		Aliases: []string{"i"},
		Short:   "Download and install a Node.js version without switching",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			spec := strings.TrimSpace(args[0])
			if spec == "" {
				return errors.New("version cannot be empty")
			}

			cfg, err := config.Load()
			if err != nil {
				return fmt.Errorf("load config: %w", err)
			}

			mgr := toolchain.NewManager(cfg)
			mgr.ProgressWriter = cmd.ErrOrStderr()
			installed, err := mgr.EnsureVersion(cmd.Context(), spec)
			if err != nil {
				return err
			}

			_, err = fmt.Fprintf(cmd.OutOrStdout(), "Installed Node.js v%s at %s\n", installed.Version, installed.Dir)
			return err
		},
	}
}
