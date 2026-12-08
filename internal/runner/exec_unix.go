//go:build !windows

package runner

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

func buildShellCmd(ctx context.Context, scriptCmd string, extraArgs []string) *exec.Cmd {
	fullCmd := scriptCmd
	if len(extraArgs) > 0 {
		var b strings.Builder
		b.WriteString(scriptCmd)
		for _, arg := range extraArgs {
			b.WriteByte(' ')
			b.WriteString(shellQuotePOSIX(arg))
		}
		fullCmd = b.String()
	}
	return exec.CommandContext(ctx, "sh", "-c", fullCmd)
}

func shellQuotePOSIX(arg string) string {
	return "'" + strings.ReplaceAll(arg, "'", `'\''`) + "'"
}

func findBinExecutable(binDir, name string) (string, bool) {
	if strings.TrimSpace(binDir) == "" || !isValidBinName(name) {
		return "", false
	}
	candidate := filepath.Join(binDir, name)
	info, err := os.Stat(candidate)
	if err != nil || info.IsDir() {
		return "", false
	}
	return candidate, true
}
