package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"
	"github.com/tako-dayo8/n1/internal/project"
)

func newInitCmd(opts Options) *cobra.Command {
	var yes bool

	cmd := &cobra.Command{
		Use:   "init",
		Short: "Initialize a new package.json in the current directory",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			workDir := opts.WorkDir
			if workDir == "" {
				var err error
				workDir, err = os.Getwd()
				if err != nil {
					return fmt.Errorf("get working directory: %w", err)
				}
			}

			absDir, err := filepath.Abs(workDir)
			if err != nil {
				return fmt.Errorf("resolve working directory %q: %w", workDir, err)
			}
			absDir = filepath.Clean(absDir)
			pkgPath := filepath.Join(absDir, project.PackageJSONFile)

			pkg, err := project.Init(absDir)
			if err != nil {
				if errors.Is(err, project.ErrAlreadyExists) {
					return fmt.Errorf("cannot initialize %s: %w", pkgPath, err)
				}
				return fmt.Errorf("initialize project in %s: %w", absDir, err)
			}

			_, err = fmt.Fprintf(cmd.OutOrStdout(), "Created %s (name: %s)\n", pkgPath, pkg.Name)
			return err
		},
	}

	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "Use default values without prompting")
	return cmd
}
