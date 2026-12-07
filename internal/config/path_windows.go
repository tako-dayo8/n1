//go:build windows

package config

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

const windowsUserPathProfile = `HKCU\Environment\Path`

func addBinToPath(binDir string) (*PathSetupResult, error) {
	currentPath, err := getWindowsUserPath()
	if err != nil {
		return nil, err
	}

	if windowsPathContains(currentPath, binDir) {
		return &PathSetupResult{
			Shell:             "windows",
			ProfilePath:       windowsUserPathProfile,
			AlreadyConfigured: true,
			Line:              binDir,
		}, nil
	}

	newPath := binDir
	trimmedCurrent := strings.Trim(currentPath, ";")
	if trimmedCurrent != "" {
		newPath = binDir + ";" + trimmedCurrent
	}

	if err := setWindowsUserPath(newPath); err != nil {
		return nil, err
	}

	return &PathSetupResult{
		Shell:             "windows",
		ProfilePath:       windowsUserPathProfile,
		AlreadyConfigured: false,
		Line:              binDir,
	}, nil
}

func getWindowsUserPath() (string, error) {
	cmd := exec.Command(
		"powershell",
		"-NoProfile",
		"-NonInteractive",
		"-Command",
		"[Environment]::GetEnvironmentVariable('Path', 'User')",
	)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("read Windows user PATH: %w (%s)", err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimRight(stdout.String(), "\r\n"), nil
}

func setWindowsUserPath(newPath string) error {
	const envVarName = "N1_SETUP_USER_PATH"
	cmd := exec.Command(
		"powershell",
		"-NoProfile",
		"-NonInteractive",
		"-Command",
		"[Environment]::SetEnvironmentVariable('Path', $env:"+envVarName+", 'User')",
	)
	cmd.Env = envWithOverride(os.Environ(), envVarName, newPath)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("update Windows user PATH: %w (%s)", err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

func envWithOverride(base []string, key, value string) []string {
	prefix := strings.ToLower(key) + "="
	env := make([]string, 0, len(base)+1)
	for _, kv := range base {
		if len(kv) >= len(prefix) && strings.ToLower(kv[:len(prefix)]) == prefix {
			continue
		}
		env = append(env, kv)
	}
	return append(env, key+"="+value)
}

func windowsPathContains(pathValue, binDir string) bool {
	target := normalizeWindowsPathEntry(binDir)
	if target == "" {
		return false
	}
	for _, entry := range strings.Split(pathValue, ";") {
		if normalizeWindowsPathEntry(entry) == target {
			return true
		}
	}
	return false
}

func normalizeWindowsPathEntry(p string) string {
	p = strings.TrimSpace(p)
	p = strings.Trim(p, `"`)
	p = strings.TrimRight(p, `\/`)
	return strings.ToLower(p)
}
