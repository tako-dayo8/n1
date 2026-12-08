//go:build windows

package runner

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
)

func buildShellCmd(ctx context.Context, scriptCmd string, extraArgs []string) *exec.Cmd {
	fullCmd := scriptCmd
	if len(extraArgs) > 0 {
		var b strings.Builder
		b.WriteString(scriptCmd)
		for _, arg := range extraArgs {
			b.WriteByte(' ')
			b.WriteString(quoteWindowsArg(arg))
		}
		fullCmd = b.String()
	}

	comspec := strings.TrimSpace(os.Getenv("COMSPEC"))
	if comspec == "" {
		comspec = "cmd.exe"
	}

	cmd := exec.CommandContext(ctx, comspec)
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CmdLine: `cmd /d /s /c "` + fullCmd + `"`,
	}
	return cmd
}

func quoteWindowsArg(arg string) string {
	if arg == "" {
		return `""`
	}
	if !strings.ContainsAny(arg, " \t\n\v\"&|<>()^%") {
		return arg
	}

	var b strings.Builder
	b.WriteByte('"')
	backslashes := 0
	for i := 0; i < len(arg); i++ {
		switch arg[i] {
		case '\\':
			backslashes++
		case '"':
			for j := 0; j < backslashes*2+1; j++ {
				b.WriteByte('\\')
			}
			backslashes = 0
			b.WriteByte('"')
		default:
			for j := 0; j < backslashes; j++ {
				b.WriteByte('\\')
			}
			backslashes = 0
			b.WriteByte(arg[i])
		}
	}
	for j := 0; j < backslashes*2; j++ {
		b.WriteByte('\\')
	}
	b.WriteByte('"')
	return b.String()
}

func findBinExecutable(binDir, name string) (string, bool) {
	if strings.TrimSpace(binDir) == "" || !isValidBinName(name) {
		return "", false
	}
	candidates := []string{
		filepath.Join(binDir, name+".cmd"),
		filepath.Join(binDir, name+".exe"),
		filepath.Join(binDir, name),
	}
	for _, candidate := range candidates {
		info, err := os.Stat(candidate)
		if err == nil && !info.IsDir() {
			return candidate, true
		}
	}
	return "", false
}
