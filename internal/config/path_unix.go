//go:build !windows

package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

func addBinToPath(binDir string) (*PathSetupResult, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, fmt.Errorf("resolve user home directory: %w", err)
	}

	shell, profilePath, line, escapedBinDir, reloadHint := resolveUnixShellProfile(home, binDir, os.Getenv("SHELL"))

	perm := os.FileMode(0o644)
	var existing []byte

	info, statErr := os.Stat(profilePath)
	switch {
	case statErr == nil:
		data, err := os.ReadFile(profilePath)
		if err != nil {
			return nil, fmt.Errorf("read shell profile %s: %w", profilePath, err)
		}
		if isProfileConfigured(string(data), line, binDir, escapedBinDir) {
			return &PathSetupResult{
				Shell:             shell,
				ProfilePath:       profilePath,
				AlreadyConfigured: true,
				Line:              line,
				ReloadHint:        reloadHint,
			}, nil
		}
		existing = data
		perm = info.Mode().Perm()
	case errors.Is(statErr, os.ErrNotExist):
		if err := os.MkdirAll(filepath.Dir(profilePath), 0o755); err != nil {
			return nil, fmt.Errorf("create profile directory for %s: %w", profilePath, err)
		}
	default:
		return nil, fmt.Errorf("stat shell profile %s: %w", profilePath, statErr)
	}

	var b strings.Builder
	if len(existing) > 0 && existing[len(existing)-1] != '\n' {
		b.WriteByte('\n')
	}
	b.WriteString("# n1\n")
	b.WriteString(line)
	b.WriteByte('\n')

	f, err := os.OpenFile(profilePath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, perm)
	if err != nil {
		return nil, fmt.Errorf("open shell profile %s: %w", profilePath, err)
	}
	if _, err := f.WriteString(b.String()); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("write shell profile %s: %w", profilePath, err)
	}
	if err := f.Close(); err != nil {
		return nil, fmt.Errorf("close shell profile %s: %w", profilePath, err)
	}

	return &PathSetupResult{
		Shell:             shell,
		ProfilePath:       profilePath,
		AlreadyConfigured: false,
		Line:              line,
		ReloadHint:        reloadHint,
	}, nil
}

func resolveUnixShellProfile(home, binDir, shellEnv string) (shell, profilePath, line, escapedBinDir, reloadHint string) {
	rawShell := strings.TrimSpace(shellEnv)
	var detected string
	if rawShell != "" {
		detected = strings.ToLower(filepath.Base(rawShell))
	}

	switch detected {
	case "zsh":
		shell = "zsh"
		profilePath = filepath.Join(home, ".zshrc")
		escapedBinDir = escapeDoubleQuotedPOSIX(binDir)
		line = fmt.Sprintf(`export PATH="%s:$PATH"`, escapedBinDir)
		reloadHint = fmt.Sprintf("source %s", profilePath)
	case "bash":
		shell = "bash"
		profilePath = filepath.Join(home, ".bashrc")
		if runtime.GOOS == "darwin" {
			bashProfile := filepath.Join(home, ".bash_profile")
			if fileExists(bashProfile) && !fileExists(profilePath) {
				profilePath = bashProfile
			}
		}
		escapedBinDir = escapeDoubleQuotedPOSIX(binDir)
		line = fmt.Sprintf(`export PATH="%s:$PATH"`, escapedBinDir)
		reloadHint = fmt.Sprintf("source %s", profilePath)
	case "fish":
		shell = "fish"
		profilePath = filepath.Join(home, ".config", "fish", "config.fish")
		escapedBinDir = escapeDoubleQuotedFish(binDir)
		line = fmt.Sprintf(`fish_add_path "%s"`, escapedBinDir)
		reloadHint = fmt.Sprintf("source %s", profilePath)
	default:
		shell = "sh"
		profilePath = filepath.Join(home, ".profile")
		escapedBinDir = escapeDoubleQuotedPOSIX(binDir)
		line = fmt.Sprintf(`export PATH="%s:$PATH"`, escapedBinDir)
		reloadHint = fmt.Sprintf(". %s", profilePath)
	}
	return shell, profilePath, line, escapedBinDir, reloadHint
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func escapeDoubleQuotedPOSIX(s string) string {
	r := strings.NewReplacer(
		`\`, `\\`,
		`"`, `\"`,
		`$`, `\$`,
		"`", "\\`",
	)
	return r.Replace(s)
}

func escapeDoubleQuotedFish(s string) string {
	r := strings.NewReplacer(
		`\`, `\\`,
		`"`, `\"`,
		`$`, `\$`,
	)
	return r.Replace(s)
}

func isProfileConfigured(content, expectedLine, binDir, escapedBinDir string) bool {
	for _, rawLine := range strings.Split(content, "\n") {
		trimmed := strings.TrimSpace(rawLine)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if trimmed == expectedLine {
			return true
		}
		if (strings.Contains(trimmed, "PATH") || strings.Contains(trimmed, "fish_add_path")) &&
			(containsPathToken(trimmed, binDir) || (escapedBinDir != binDir && containsPathToken(trimmed, escapedBinDir))) {
			return true
		}
	}
	return false
}

func containsPathToken(line, target string) bool {
	if target == "" {
		return false
	}
	cleanTarget := strings.TrimRight(target, "/")
	if cleanTarget == "" {
		cleanTarget = target
	}
	start := 0
	for {
		idx := strings.Index(line[start:], cleanTarget)
		if idx < 0 {
			return false
		}
		absIdx := start + idx
		endIdx := absIdx + len(cleanTarget)
		if endIdx < len(line) && line[endIdx] == '/' {
			endIdx++
		}
		beforeOK := absIdx == 0 || isPathTokenBoundaryBefore(line[absIdx-1])
		afterOK := endIdx == len(line) || isPathTokenBoundaryAfter(line[endIdx])
		if beforeOK && afterOK {
			return true
		}
		start = absIdx + 1
	}
}

func isPathTokenBoundaryBefore(b byte) bool {
	switch b {
	case ' ', '\t', '"', '\'', '=', ':', '(':
		return true
	default:
		return false
	}
}

func isPathTokenBoundaryAfter(b byte) bool {
	switch b {
	case ' ', '\t', '"', '\'', ':', ';', '#', ')':
		return true
	default:
		return false
	}
}
