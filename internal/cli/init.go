package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"
	"github.com/tako-dayo8/n1/internal/project"
)

func newInitCmd(opts Options) *cobra.Command {
	var yes bool

	cmd := &cobra.Command{
		Use:   "init [project-name]",
		Short: "Initialize a new package.json (optionally creating a project directory)",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			baseDir := opts.WorkDir
			if baseDir == "" {
				var err error
				baseDir, err = os.Getwd()
				if err != nil {
					return fmt.Errorf("get working directory: %w", err)
				}
			}

			targetDir := baseDir
			if len(args) == 1 {
				if strings.TrimSpace(args[0]) == "" {
					return errors.New("project name cannot be empty")
				}
				if filepath.IsAbs(args[0]) {
					targetDir = args[0]
				} else {
					targetDir = filepath.Join(baseDir, args[0])
				}
			}

			absDir, err := filepath.Abs(targetDir)
			if err != nil {
				return fmt.Errorf("resolve target directory %q: %w", targetDir, err)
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
