package cli

import "github.com/spf13/cobra"

func newRunCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "run [script] [args...]",
		Short: "Run a script defined in package.json",
		RunE: func(_ *cobra.Command, _ []string) error {
			return notImplementedErr("run", 5)
		},
	}
	cmd.Flags().SetInterspersed(false)
	return cmd
}

func newXCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "x <pkg>[@<version>] [args...]",
		Short: "Execute a package binary (equivalent to n1x)",
		RunE: func(_ *cobra.Command, _ []string) error {
			return notImplementedErr("x", 5)
		},
	}
	cmd.Flags().SetInterspersed(false)
	return cmd
}
