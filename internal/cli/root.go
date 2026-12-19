package cli

import (
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/spf13/cobra"

	"github.com/tako-dayo8/n1/internal/runner"
)

// Version is the CLI version string, overridable at build time via -ldflags.
var Version = "0.1.0-dev"

// Options configures I/O streams, working directory, version, and executable
// path for the root command.
type Options struct {
	Stdout         io.Writer
	Stderr         io.Writer
	Stdin          io.Reader
	WorkDir        string
	Version        string
	ExecutablePath string
}

// NewRootCmd constructs the root n1 Cobra command with all subcommands registered.
func NewRootCmd(opts Options) *cobra.Command {
	version := opts.Version
	if version == "" {
		version = Version
	}

	stdout := opts.Stdout
	if stdout == nil {
		stdout = os.Stdout
	}
	stderr := opts.Stderr
	if stderr == nil {
		stderr = os.Stderr
	}
	stdin := opts.Stdin
	if stdin == nil {
		stdin = os.Stdin
	}

	rootCmd := &cobra.Command{
		Use:           "n1",
		Short:         "All-in-one Node.js runtime and package manager",
		Version:       version,
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	rootCmd.SetOut(stdout)
	rootCmd.SetErr(stderr)
	rootCmd.SetIn(stdin)

	rootCmd.AddCommand(
		newSetupCmd(opts),
		newUpgradeCmd(opts),
		newInitCmd(opts),
		newListCmd(opts),
		newNodeCmd(opts),
		newAddCmd(opts),
		newInstallCmd(opts),
		newRemoveCmd(opts),
		newUpdateCmd(opts),
		newOutdatedCmd(opts),
		newAuditCmd(opts),
		newCacheCmd(opts),
		newDoctorCmd(opts),
		newRunCmd(opts),
		newXCmd(opts),
	)

	return rootCmd
}

// ExecuteArgs runs the root n1 CLI command with default OS stdio streams and
// explicit arguments (or os.Args[1:] when args is nil), returning 0 on success
// or a non-zero exit code on error.
func ExecuteArgs(args []string) int {
	cmd := NewRootCmd(Options{})
	if args != nil {
		cmd.SetArgs(args)
	}
	if err := cmd.Execute(); err != nil {
		var exitErr *runner.ExitCodeError
		if errors.As(err, &exitErr) && exitErr != nil {
			return exitErr.Code
		}
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		return 1
	}
	return 0
}

// Execute runs the root n1 CLI command with default OS stdio streams and
// returns 0 on success or a non-zero exit code on error.
func Execute() int {
	return ExecuteArgs(nil)
}
