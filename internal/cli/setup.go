package cli

import (
	"fmt"

	"github.com/spf13/cobra"
	"github.com/tako-dayo8/n1/internal/config"
)

func newSetupCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "setup",
		Short: "Initialize n1 directories and display PATH setup instructions",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := config.Load()
			if err != nil {
				return fmt.Errorf("load config: %w", err)
			}
			if err := cfg.EnsureDirs(); err != nil {
				return fmt.Errorf("initialize n1 directories: %w", err)
			}

			binDir := cfg.BinDir()
			_, err = fmt.Fprintf(
				cmd.OutOrStdout(),
				"Initialized n1 home at %s\n\n"+
					"Add the n1 bin directory to your PATH:\n\n"+
					"  bash/zsh:\n"+
					"    export PATH=\"%s:$PATH\"\n\n"+
					"  fish:\n"+
					"    fish_add_path \"%s\"\n\n"+
					"  PowerShell:\n"+
					"    $env:Path = \"%s;$env:Path\"\n",
				cfg.Home, binDir, binDir, binDir,
			)
			return err
		},
	}
}
