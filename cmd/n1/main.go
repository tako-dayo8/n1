package main

import (
	"context"
	"os"

	"github.com/tako-dayo8/n1/internal/cli"
	"github.com/tako-dayo8/n1/internal/shim"
)

func main() {
	var argv0 string
	var args []string
	if len(os.Args) > 0 {
		argv0 = os.Args[0]
		args = os.Args[1:]
	}

	switch shim.DetectMode(argv0) {
	case shim.ModeNode:
		os.Exit(shim.RunNodeShim(context.Background(), args, "", os.Stderr, shim.ExecBinary))
	case shim.ModeNPM:
		os.Exit(shim.RunBundledCLIShim(context.Background(), "npm", args, "", os.Stderr, shim.ExecBinary))
	case shim.ModeNPX:
		os.Exit(shim.RunBundledCLIShim(context.Background(), "npx", args, "", os.Stderr, shim.ExecBinary))
	case shim.ModeN1X:
		os.Exit(cli.ExecuteArgs(append([]string{"x"}, args...)))
	default:
		os.Exit(cli.Execute())
	}
}
