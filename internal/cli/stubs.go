package cli

import "github.com/spf13/cobra"

func newUseCmd() *cobra.Command {
	var global bool

	cmd := &cobra.Command{
		Use:   "use <version>",
		Short: "Install and switch to a Node.js version",
		RunE: func(_ *cobra.Command, _ []string) error {
			return notImplementedErr("use", 2)
		},
	}
	cmd.Flags().BoolVarP(&global, "global", "g", false, "Set the global default Node.js version")
	return cmd
}

func newListCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "list",
		Aliases: []string{"ls"},
		Short:   "List installed Node.js versions",
		RunE: func(_ *cobra.Command, _ []string) error {
			return notImplementedErr("list", 2)
		},
	}
}

func newAddCmd() *cobra.Command {
	var saveDev bool

	cmd := &cobra.Command{
		Use:   "add <pkg...>",
		Short: "Add packages to package.json and install them",
		RunE: func(_ *cobra.Command, _ []string) error {
			return notImplementedErr("add", 4)
		},
	}
	cmd.Flags().BoolVarP(&saveDev, "save-dev", "D", false, "Add packages to devDependencies")
	return cmd
}

func newInstallCmd() *cobra.Command {
	var frozenLockfile bool

	cmd := &cobra.Command{
		Use:     "install",
		Aliases: []string{"i"},
		Short:   "Install dependencies from package.json and n1.lock",
		RunE: func(_ *cobra.Command, _ []string) error {
			return notImplementedErr("install", 4)
		},
	}
	cmd.Flags().BoolVar(&frozenLockfile, "frozen-lockfile", false, "Fail if n1.lock is missing or out of date")
	return cmd
}

func newRemoveCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "remove <pkg...>",
		Aliases: []string{"rm"},
		Short:   "Remove packages from package.json and node_modules",
		RunE: func(_ *cobra.Command, _ []string) error {
			return notImplementedErr("remove", 4)
		},
	}
}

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
