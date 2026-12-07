package config

import (
	"errors"
	"strings"
)

// PathSetupResult describes the result of configuring the user's shell PATH
// to include the n1 bin directory.
type PathSetupResult struct {
	Shell             string // e.g. "bash", "zsh", "fish", "sh", "windows"
	ProfilePath       string // e.g. "/home/user/.bashrc" or "HKCU\\Environment\\Path"
	AlreadyConfigured bool   // true if binDir was already configured
	Line              string // the PATH directive line added (or already present)
	ReloadHint        string // e.g. "source /home/user/.bashrc" (empty on Windows)
}

// AddBinToPath ensures the n1 bin directory is configured in the user's shell PATH.
func (c *Config) AddBinToPath() (*PathSetupResult, error) {
	if c == nil || strings.TrimSpace(c.Home) == "" {
		return nil, errors.New("config home directory is empty")
	}
	return addBinToPath(c.BinDir())
}
