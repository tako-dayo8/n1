package config_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/tako-dayo8/n1/internal/config"
)

func TestAddBinToPathInvalidConfig(t *testing.T) {
	cases := []struct {
		name string
		cfg  *config.Config
	}{
		{
			name: "nil receiver",
			cfg:  nil,
		},
		{
			name: "empty Home",
			cfg:  &config.Config{Home: ""},
		},
		{
			name: "whitespace-only Home",
			cfg:  &config.Config{Home: "   \t\n  "},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("SHELL", "/bin/bash")

			res, err := tc.cfg.AddBinToPath()
			if err == nil {
				t.Fatalf("AddBinToPath() error = nil, want non-nil error (result = %+v)", res)
			}
			if res != nil {
				t.Errorf("AddBinToPath() result = %+v, want nil on error", res)
			}

			entries, readErr := os.ReadDir(home)
			if readErr != nil {
				t.Fatalf("os.ReadDir(%q) failed: %v", home, readErr)
			}
			if len(entries) != 0 {
				t.Errorf("expected isolated HOME %q to remain untouched on error, found %d entries", home, len(entries))
			}
		})
	}
}

func TestAddBinToPathShellDetection(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix shell profile detection tests do not apply on Windows")
	}

	cases := []struct {
		name           string
		shellEnv       string
		wantShell      string
		wantProfileRel string
		wantLine       func(binDir string) string
		wantReloadHint func(profilePath string) string
	}{
		{
			name:           "bash",
			shellEnv:       "/bin/bash",
			wantShell:      "bash",
			wantProfileRel: ".bashrc",
			wantLine: func(binDir string) string {
				return fmt.Sprintf(`export PATH="%s:$PATH"`, binDir)
			},
			wantReloadHint: func(profilePath string) string {
				return "source " + profilePath
			},
		},
		{
			name:           "zsh",
			shellEnv:       "/usr/bin/zsh",
			wantShell:      "zsh",
			wantProfileRel: ".zshrc",
			wantLine: func(binDir string) string {
				return fmt.Sprintf(`export PATH="%s:$PATH"`, binDir)
			},
			wantReloadHint: func(profilePath string) string {
				return "source " + profilePath
			},
		},
		{
			name:           "fish creates parent directories",
			shellEnv:       "/usr/bin/fish",
			wantShell:      "fish",
			wantProfileRel: filepath.Join(".config", "fish", "config.fish"),
			wantLine: func(binDir string) string {
				return fmt.Sprintf(`fish_add_path "%s"`, binDir)
			},
			wantReloadHint: func(profilePath string) string {
				return "source " + profilePath
			},
		},
		{
			name:           "sh",
			shellEnv:       "/bin/sh",
			wantShell:      "sh",
			wantProfileRel: ".profile",
			wantLine: func(binDir string) string {
				return fmt.Sprintf(`export PATH="%s:$PATH"`, binDir)
			},
			wantReloadHint: func(profilePath string) string {
				return ". " + profilePath
			},
		},
		{
			name:           "empty SHELL defaults to sh",
			shellEnv:       "",
			wantShell:      "sh",
			wantProfileRel: ".profile",
			wantLine: func(binDir string) string {
				return fmt.Sprintf(`export PATH="%s:$PATH"`, binDir)
			},
			wantReloadHint: func(profilePath string) string {
				return ". " + profilePath
			},
		},
		{
			name:           "unknown SHELL defaults to sh",
			shellEnv:       "/bin/dash",
			wantShell:      "sh",
			wantProfileRel: ".profile",
			wantLine: func(binDir string) string {
				return fmt.Sprintf(`export PATH="%s:$PATH"`, binDir)
			},
			wantReloadHint: func(profilePath string) string {
				return ". " + profilePath
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("SHELL", tc.shellEnv)

			cfg := &config.Config{Home: filepath.Join(home, ".n1")}
			wantProfile := filepath.Join(home, tc.wantProfileRel)
			wantLine := tc.wantLine(cfg.BinDir())
			wantReloadHint := tc.wantReloadHint(wantProfile)

			res, err := cfg.AddBinToPath()
			if err != nil {
				t.Fatalf("AddBinToPath() unexpected error: %v", err)
			}
			if res == nil {
				t.Fatal("AddBinToPath() returned nil result")
			}

			if res.Shell != tc.wantShell {
				t.Errorf("Shell = %q, want %q", res.Shell, tc.wantShell)
			}
			if res.ProfilePath != wantProfile {
				t.Errorf("ProfilePath = %q, want %q", res.ProfilePath, wantProfile)
			}
			if res.AlreadyConfigured {
				t.Errorf("AlreadyConfigured = true, want false")
			}
			if res.Line != wantLine {
				t.Errorf("Line = %q, want %q", res.Line, wantLine)
			}
			if res.ReloadHint != wantReloadHint {
				t.Errorf("ReloadHint = %q, want %q", res.ReloadHint, wantReloadHint)
			}

			data, err := os.ReadFile(wantProfile)
			if err != nil {
				t.Fatalf("expected profile %q to be created: %v", wantProfile, err)
			}
			wantContent := "# n1\n" + wantLine + "\n"
			if string(data) != wantContent {
				t.Errorf("profile content = %q, want %q", string(data), wantContent)
			}
		})
	}
}

func TestAddBinToPathIdempotency(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix shell profile idempotency tests do not apply on Windows")
	}

	t.Run("calling AddBinToPath twice leaves profile unchanged", func(t *testing.T) {
		shells := []struct {
			name     string
			shellEnv string
		}{
			{name: "bash", shellEnv: "/bin/bash"},
			{name: "zsh", shellEnv: "/usr/bin/zsh"},
			{name: "fish", shellEnv: "/usr/bin/fish"},
			{name: "sh", shellEnv: "/bin/sh"},
		}

		for _, sc := range shells {
			t.Run(sc.name, func(t *testing.T) {
				home := t.TempDir()
				t.Setenv("HOME", home)
				t.Setenv("SHELL", sc.shellEnv)

				cfg := &config.Config{Home: filepath.Join(home, ".n1")}

				first, err := cfg.AddBinToPath()
				if err != nil {
					t.Fatalf("first AddBinToPath() failed: %v", err)
				}
				if first.AlreadyConfigured {
					t.Fatalf("first AddBinToPath() AlreadyConfigured = true, want false")
				}

				afterFirst, err := os.ReadFile(first.ProfilePath)
				if err != nil {
					t.Fatalf("os.ReadFile(%q) after first call failed: %v", first.ProfilePath, err)
				}

				second, err := cfg.AddBinToPath()
				if err != nil {
					t.Fatalf("second AddBinToPath() failed: %v", err)
				}
				if !second.AlreadyConfigured {
					t.Errorf("second AddBinToPath() AlreadyConfigured = false, want true")
				}
				if second.Shell != first.Shell {
					t.Errorf("second Shell = %q, want %q", second.Shell, first.Shell)
				}
				if second.ProfilePath != first.ProfilePath {
					t.Errorf("second ProfilePath = %q, want %q", second.ProfilePath, first.ProfilePath)
				}
				if second.Line != first.Line {
					t.Errorf("second Line = %q, want %q", second.Line, first.Line)
				}
				if second.ReloadHint != first.ReloadHint {
					t.Errorf("second ReloadHint = %q, want %q", second.ReloadHint, first.ReloadHint)
				}

				afterSecond, err := os.ReadFile(first.ProfilePath)
				if err != nil {
					t.Fatalf("os.ReadFile(%q) after second call failed: %v", first.ProfilePath, err)
				}
				if string(afterSecond) != string(afterFirst) {
					t.Errorf("profile modified on second call:\ngot:  %q\nwant: %q", string(afterSecond), string(afterFirst))
				}
			})
		}
	})

	t.Run("commented-out line does not count as already configured", func(t *testing.T) {
		cases := []struct {
			name        string
			shellEnv    string
			profileRel  string
			initialLine func(binDir string) string
			wantLine    func(binDir string) string
		}{
			{
				name:       "bash commented export",
				shellEnv:   "/bin/bash",
				profileRel: ".bashrc",
				initialLine: func(binDir string) string {
					return fmt.Sprintf("# export PATH=\"%s:$PATH\"\n  # export PATH=\"%s:$PATH\"\n", binDir, binDir)
				},
				wantLine: func(binDir string) string {
					return fmt.Sprintf(`export PATH="%s:$PATH"`, binDir)
				},
			},
			{
				name:       "fish commented fish_add_path",
				shellEnv:   "/usr/bin/fish",
				profileRel: filepath.Join(".config", "fish", "config.fish"),
				initialLine: func(binDir string) string {
					return fmt.Sprintf("# fish_add_path \"%s\"\n", binDir)
				},
				wantLine: func(binDir string) string {
					return fmt.Sprintf(`fish_add_path "%s"`, binDir)
				},
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				home := t.TempDir()
				t.Setenv("HOME", home)
				t.Setenv("SHELL", tc.shellEnv)

				cfg := &config.Config{Home: filepath.Join(home, ".n1")}
				profilePath := filepath.Join(home, tc.profileRel)
				if err := os.MkdirAll(filepath.Dir(profilePath), 0o755); err != nil {
					t.Fatalf("os.MkdirAll failed: %v", err)
				}

				initial := tc.initialLine(cfg.BinDir())
				if err := os.WriteFile(profilePath, []byte(initial), 0o644); err != nil {
					t.Fatalf("os.WriteFile(%q) failed: %v", profilePath, err)
				}

				res, err := cfg.AddBinToPath()
				if err != nil {
					t.Fatalf("AddBinToPath() failed: %v", err)
				}
				if res.AlreadyConfigured {
					t.Fatalf("AlreadyConfigured = true for commented-out line, want false")
				}

				gotBytes, err := os.ReadFile(profilePath)
				if err != nil {
					t.Fatalf("os.ReadFile(%q) failed: %v", profilePath, err)
				}
				wantContent := initial + "# n1\n" + tc.wantLine(cfg.BinDir()) + "\n"
				if string(gotBytes) != wantContent {
					t.Errorf("profile content = %q, want %q", string(gotBytes), wantContent)
				}

				// Subsequent call must now detect the newly appended active line.
				res2, err := cfg.AddBinToPath()
				if err != nil {
					t.Fatalf("second AddBinToPath() failed: %v", err)
				}
				if !res2.AlreadyConfigured {
					t.Errorf("second AddBinToPath() AlreadyConfigured = false, want true")
				}
			})
		}
	})

	t.Run("existing active PATH entry counts as already configured", func(t *testing.T) {
		cases := []struct {
			name       string
			shellEnv   string
			profileRel string
			content    func(binDir string) string
		}{
			{
				name:       "bash PATH suffix",
				shellEnv:   "/bin/bash",
				profileRel: ".bashrc",
				content: func(binDir string) string {
					return fmt.Sprintf("export PATH=\"$PATH:%s\"\n", binDir)
				},
			},
			{
				name:       "bash PATH with trailing slash",
				shellEnv:   "/bin/bash",
				profileRel: ".bashrc",
				content: func(binDir string) string {
					return fmt.Sprintf("export PATH=\"%s/:$PATH\"\n", binDir)
				},
			},
			{
				name:       "sh unquoted PATH assignment",
				shellEnv:   "/bin/sh",
				profileRel: ".profile",
				content: func(binDir string) string {
					return fmt.Sprintf("PATH=%s:$PATH\nexport PATH\n", binDir)
				},
			},
			{
				name:       "fish unquoted fish_add_path",
				shellEnv:   "/usr/bin/fish",
				profileRel: filepath.Join(".config", "fish", "config.fish"),
				content: func(binDir string) string {
					return fmt.Sprintf("fish_add_path %s\n", binDir)
				},
			},
			{
				name:       "fish set -gx PATH",
				shellEnv:   "/usr/bin/fish",
				profileRel: filepath.Join(".config", "fish", "config.fish"),
				content: func(binDir string) string {
					return fmt.Sprintf("set -gx PATH %s $PATH\n", binDir)
				},
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				home := t.TempDir()
				t.Setenv("HOME", home)
				t.Setenv("SHELL", tc.shellEnv)

				cfg := &config.Config{Home: filepath.Join(home, ".n1")}
				profilePath := filepath.Join(home, tc.profileRel)
				if err := os.MkdirAll(filepath.Dir(profilePath), 0o755); err != nil {
					t.Fatalf("os.MkdirAll failed: %v", err)
				}

				initial := tc.content(cfg.BinDir())
				if err := os.WriteFile(profilePath, []byte(initial), 0o644); err != nil {
					t.Fatalf("os.WriteFile(%q) failed: %v", profilePath, err)
				}

				res, err := cfg.AddBinToPath()
				if err != nil {
					t.Fatalf("AddBinToPath() failed: %v", err)
				}
				if !res.AlreadyConfigured {
					t.Errorf("AlreadyConfigured = false, want true for existing active PATH entry %q", initial)
				}

				after, err := os.ReadFile(profilePath)
				if err != nil {
					t.Fatalf("os.ReadFile(%q) failed: %v", profilePath, err)
				}
				if string(after) != initial {
					t.Errorf("profile modified when already configured:\ngot:  %q\nwant: %q", string(after), initial)
				}
			})
		}
	})

	t.Run("similar path prefix in PATH does not count as already configured", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("HOME", home)
		t.Setenv("SHELL", "/bin/bash")

		cfg := &config.Config{Home: filepath.Join(home, ".n1")}
		profilePath := filepath.Join(home, ".bashrc")
		initial := fmt.Sprintf("export PATH=\"%s-extra:$PATH\"\n", cfg.BinDir())
		if err := os.WriteFile(profilePath, []byte(initial), 0o644); err != nil {
			t.Fatalf("os.WriteFile(%q) failed: %v", profilePath, err)
		}

		res, err := cfg.AddBinToPath()
		if err != nil {
			t.Fatalf("AddBinToPath() failed: %v", err)
		}
		if res.AlreadyConfigured {
			t.Fatalf("AlreadyConfigured = true for different prefix %q, want false", initial)
		}

		after, err := os.ReadFile(profilePath)
		if err != nil {
			t.Fatalf("os.ReadFile(%q) failed: %v", profilePath, err)
		}
		want := initial + fmt.Sprintf("# n1\nexport PATH=\"%s:$PATH\"\n", cfg.BinDir())
		if string(after) != want {
			t.Errorf("profile content = %q, want %q", string(after), want)
		}
	})
}

func TestAddBinToPathFormattingAndFileSafety(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix shell profile formatting and safety tests do not apply on Windows")
	}

	t.Run("existing rc without trailing newline gets newline separator", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("HOME", home)
		t.Setenv("SHELL", "/bin/bash")

		cfg := &config.Config{Home: filepath.Join(home, ".n1")}
		profilePath := filepath.Join(home, ".bashrc")
		initial := `export EDITOR="vim"`
		if err := os.WriteFile(profilePath, []byte(initial), 0o644); err != nil {
			t.Fatalf("os.WriteFile(%q) failed: %v", profilePath, err)
		}

		res, err := cfg.AddBinToPath()
		if err != nil {
			t.Fatalf("AddBinToPath() failed: %v", err)
		}
		if res.AlreadyConfigured {
			t.Fatalf("AlreadyConfigured = true, want false")
		}

		got, err := os.ReadFile(profilePath)
		if err != nil {
			t.Fatalf("os.ReadFile(%q) failed: %v", profilePath, err)
		}
		want := initial + "\n# n1\n" + fmt.Sprintf(`export PATH="%s:$PATH"`, cfg.BinDir()) + "\n"
		if string(got) != want {
			t.Errorf("profile content = %q, want %q", string(got), want)
		}
	})

	t.Run("existing rc with trailing newline appends cleanly", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("HOME", home)
		t.Setenv("SHELL", "/usr/bin/zsh")

		cfg := &config.Config{Home: filepath.Join(home, ".n1")}
		profilePath := filepath.Join(home, ".zshrc")
		initial := "export EDITOR=\"vim\"\n"
		if err := os.WriteFile(profilePath, []byte(initial), 0o644); err != nil {
			t.Fatalf("os.WriteFile(%q) failed: %v", profilePath, err)
		}

		res, err := cfg.AddBinToPath()
		if err != nil {
			t.Fatalf("AddBinToPath() failed: %v", err)
		}
		if res.AlreadyConfigured {
			t.Fatalf("AlreadyConfigured = true, want false")
		}

		got, err := os.ReadFile(profilePath)
		if err != nil {
			t.Fatalf("os.ReadFile(%q) failed: %v", profilePath, err)
		}
		want := initial + "# n1\n" + fmt.Sprintf(`export PATH="%s:$PATH"`, cfg.BinDir()) + "\n"
		if string(got) != want {
			t.Errorf("profile content = %q, want %q", string(got), want)
		}
	})

	t.Run("preserves existing rc file permissions", func(t *testing.T) {
		modes := []os.FileMode{0o600, 0o640}
		for _, wantMode := range modes {
			t.Run(fmt.Sprintf("%04o", wantMode), func(t *testing.T) {
				home := t.TempDir()
				t.Setenv("HOME", home)
				t.Setenv("SHELL", "/bin/bash")

				cfg := &config.Config{Home: filepath.Join(home, ".n1")}
				profilePath := filepath.Join(home, ".bashrc")
				if err := os.WriteFile(profilePath, []byte("# private rc\n"), wantMode); err != nil {
					t.Fatalf("os.WriteFile(%q) failed: %v", profilePath, err)
				}
				if err := os.Chmod(profilePath, wantMode); err != nil {
					t.Fatalf("os.Chmod(%q, %04o) failed: %v", profilePath, wantMode, err)
				}

				if _, err := cfg.AddBinToPath(); err != nil {
					t.Fatalf("AddBinToPath() failed: %v", err)
				}

				info, err := os.Stat(profilePath)
				if err != nil {
					t.Fatalf("os.Stat(%q) failed: %v", profilePath, err)
				}
				if gotMode := info.Mode().Perm(); gotMode != wantMode {
					t.Errorf("file permission = %04o, want %04o", gotMode, wantMode)
				}
			})
		}
	})

	t.Run("binDir with spaces and special characters is safely quoted in POSIX shells", func(t *testing.T) {
		cases := []struct {
			name    string
			dirName string
		}{
			{name: "spaces", dirName: "my n1 home"},
			{name: "dollar variable", dirName: "n1$HOME_literal"},
			{name: "double quotes", dirName: `n1"quoted"home`},
			{name: "backtick and backslash", dirName: "n1`echo_oops`\\home"},
			{name: "combined special chars", dirName: `dir with space $VAR "q" \`},
		}

		shPath, shErr := exec.LookPath("sh")

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				home := t.TempDir()
				t.Setenv("HOME", home)
				t.Setenv("SHELL", "/bin/sh")

				cfg := &config.Config{Home: filepath.Join(home, tc.dirName)}

				first, err := cfg.AddBinToPath()
				if err != nil {
					t.Fatalf("first AddBinToPath() failed: %v", err)
				}
				if first.AlreadyConfigured {
					t.Fatalf("first AddBinToPath() AlreadyConfigured = true, want false")
				}

				afterFirst, err := os.ReadFile(first.ProfilePath)
				if err != nil {
					t.Fatalf("os.ReadFile(%q) failed: %v", first.ProfilePath, err)
				}

				// Second call must remain idempotent even with escaped characters.
				second, err := cfg.AddBinToPath()
				if err != nil {
					t.Fatalf("second AddBinToPath() failed: %v", err)
				}
				if !second.AlreadyConfigured {
					t.Errorf("second AddBinToPath() AlreadyConfigured = false, want true")
				}
				afterSecond, err := os.ReadFile(first.ProfilePath)
				if err != nil {
					t.Fatalf("os.ReadFile(%q) after second call failed: %v", first.ProfilePath, err)
				}
				if string(afterSecond) != string(afterFirst) {
					t.Errorf("profile changed on second call:\ngot:  %q\nwant: %q", string(afterSecond), string(afterFirst))
				}

				// Evaluate the generated profile in a real POSIX shell to verify
				// PATH receives the exact uncorrupted binDir without expansion or syntax errors.
				if shErr == nil {
					cmd := exec.Command(shPath, "-c", `. "$1" && printf '%s' "$PATH"`, "_", first.ProfilePath)
					cmd.Env = []string{
						"PATH=/usr/bin:/bin",
						"HOME=" + home,
						"VAR=SHOULD_NOT_EXPAND",
					}
					out, err := cmd.CombinedOutput()
					if err != nil {
						t.Fatalf("sourcing generated profile %q in sh failed: %v\nprofile:\n%s\noutput:\n%s", first.ProfilePath, err, string(afterFirst), string(out))
					}
					parts := strings.Split(string(out), ":")
					if len(parts) == 0 || parts[0] != cfg.BinDir() {
						t.Errorf("evaluated PATH[0] = %q, want exact BinDir %q (full PATH=%q, profile=%q)", parts[0], cfg.BinDir(), string(out), string(afterFirst))
					}
				}
			})
		}
	})

	t.Run("binDir with spaces and special characters is safely handled in fish", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("HOME", home)
		t.Setenv("SHELL", "/usr/bin/fish")

		cfg := &config.Config{Home: filepath.Join(home, `my $HOME "n1" \dir`)}

		first, err := cfg.AddBinToPath()
		if err != nil {
			t.Fatalf("first AddBinToPath() failed: %v", err)
		}
		if first.AlreadyConfigured {
			t.Fatalf("first AddBinToPath() AlreadyConfigured = true, want false")
		}

		// Expect backslash, double-quote, and dollar signs to be escaped inside fish double quotes.
		wantEscaped := strings.NewReplacer(`\`, `\\`, `"`, `\"`, `$`, `\$`).Replace(cfg.BinDir())
		wantLine := fmt.Sprintf(`fish_add_path "%s"`, wantEscaped)
		if first.Line != wantLine {
			t.Errorf("Line = %q, want %q", first.Line, wantLine)
		}

		afterFirst, err := os.ReadFile(first.ProfilePath)
		if err != nil {
			t.Fatalf("os.ReadFile(%q) failed: %v", first.ProfilePath, err)
		}
		if string(afterFirst) != "# n1\n"+wantLine+"\n" {
			t.Errorf("config.fish content = %q, want %q", string(afterFirst), "# n1\n"+wantLine+"\n")
		}

		second, err := cfg.AddBinToPath()
		if err != nil {
			t.Fatalf("second AddBinToPath() failed: %v", err)
		}
		if !second.AlreadyConfigured {
			t.Errorf("second AddBinToPath() AlreadyConfigured = false, want true")
		}
		afterSecond, err := os.ReadFile(first.ProfilePath)
		if err != nil {
			t.Fatalf("os.ReadFile(%q) after second call failed: %v", first.ProfilePath, err)
		}
		if string(afterSecond) != string(afterFirst) {
			t.Errorf("config.fish changed on second call:\ngot:  %q\nwant: %q", string(afterSecond), string(afterFirst))
		}
	})

	t.Run("returns error when profile parent or target is blocked", func(t *testing.T) {
		t.Run("regular file blocks fish parent directory", func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("SHELL", "/usr/bin/fish")

			blocker := filepath.Join(home, ".config")
			if err := os.WriteFile(blocker, []byte("not-a-dir"), 0o644); err != nil {
				t.Fatalf("os.WriteFile(%q) failed: %v", blocker, err)
			}

			cfg := &config.Config{Home: filepath.Join(home, ".n1")}
			res, err := cfg.AddBinToPath()
			if err == nil {
				t.Fatalf("AddBinToPath() error = nil, want non-nil error (result = %+v)", res)
			}
			if res != nil {
				t.Errorf("AddBinToPath() result = %+v, want nil on error", res)
			}

			data, readErr := os.ReadFile(blocker)
			if readErr != nil {
				t.Fatalf("blocker file lost: %v", readErr)
			}
			if string(data) != "not-a-dir" {
				t.Errorf("blocker content = %q, want %q", string(data), "not-a-dir")
			}
		})

		t.Run("directory blocks bashrc file", func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("SHELL", "/bin/bash")

			if err := os.MkdirAll(filepath.Join(home, ".bashrc"), 0o755); err != nil {
				t.Fatalf("os.MkdirAll failed: %v", err)
			}

			cfg := &config.Config{Home: filepath.Join(home, ".n1")}
			res, err := cfg.AddBinToPath()
			if err == nil {
				t.Fatalf("AddBinToPath() error = nil, want non-nil error (result = %+v)", res)
			}
			if res != nil {
				t.Errorf("AddBinToPath() result = %+v, want nil on error", res)
			}
		})
	})
}
