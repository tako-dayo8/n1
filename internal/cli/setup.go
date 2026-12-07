package cli

import (
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"
	"github.com/tako-dayo8/n1/internal/config"
	"github.com/tako-dayo8/n1/internal/shim"
)

func newSetupCmd(opts Options) *cobra.Command {
	var noModifyPath bool

	cmd := &cobra.Command{
		Use:   "setup",
		Short: "Initialize n1 directories, install shims, and configure PATH",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := config.Load()
			if err != nil {
				return fmt.Errorf("load config: %w", err)
			}
			if err := cfg.EnsureDirs(); err != nil {
				return fmt.Errorf("initialize n1 directories: %w", err)
			}

			exePath := strings.TrimSpace(opts.ExecutablePath)
			if exePath == "" {
				exePath, err = os.Executable()
				if err != nil {
					return fmt.Errorf("resolve executable path: %w", err)
				}
			}

			binDir := cfg.BinDir()
			shims, err := shim.InstallShims(binDir, exePath)
			if err != nil {
				return fmt.Errorf("install shims: %w", err)
			}

			shimNames := make([]string, 0, len(shims))
			for _, s := range shims {
				shimNames = append(shimNames, s.Name)
			}

			out := cmd.OutOrStdout()
			if _, err := fmt.Fprintf(out, "Initialized n1 home at %s\n", cfg.Home); err != nil {
				return err
			}
			if _, err := fmt.Fprintf(out, "Installed shims in %s: %s\n", binDir, strings.Join(shimNames, ", ")); err != nil {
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
