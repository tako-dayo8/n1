package cli

import (
	"fmt"

	"github.com/spf13/cobra"
	"github.com/tako-dayo8/n1/internal/config"
)

func newSetupCmd() *cobra.Command {
	var noModifyPath bool

	cmd := &cobra.Command{
		Use:   "setup",
		Short: "Initialize n1 directories and configure PATH",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := config.Load()
			if err != nil {
				return fmt.Errorf("load config: %w", err)
			}
			if err := cfg.EnsureDirs(); err != nil {
				return fmt.Errorf("initialize n1 directories: %w", err)
			}

			out := cmd.OutOrStdout()
			binDir := cfg.BinDir()
			if _, err := fmt.Fprintf(out, "Initialized n1 home at %s\n", cfg.Home); err != nil {
				return err
			}

			if noModifyPath {
				_, err = fmt.Fprintf(
					out,
					"\nAdd the n1 bin directory to your PATH:\n\n"+
						"  bash/zsh:\n"+
						"    export PATH=\"%s:$PATH\"\n\n"+
						"  fish:\n"+
						"    fish_add_path \"%s\"\n\n"+
						"  PowerShell:\n"+
						"    $env:Path = \"%s;$env:Path\"\n",
					binDir, binDir, binDir,
				)
				return err
			}

			res, err := cfg.AddBinToPath()
			if err != nil {
				return fmt.Errorf("configure PATH: %w", err)
			}

			if res.AlreadyConfigured {
				_, err = fmt.Fprintf(out, "PATH is already configured in %s (%s)\n", res.ProfilePath, binDir)
				return err
			}

			if _, err := fmt.Fprintf(out, "Added %s to PATH in %s\n", binDir, res.ProfilePath); err != nil {
				return err
			}
			if res.ReloadHint != "" {
				_, err = fmt.Fprintf(out, "Restart your shell or run: %s\n", res.ReloadHint)
				return err
			}
			return nil
		},
	}

	cmd.Flags().BoolVar(&noModifyPath, "no-modify-path", false, "Do not automatically add the n1 bin directory to your shell PATH")
	return cmd
}
