package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"os"

	"github.com/spf13/cobra"

	"github.com/tako-dayo8/n1/internal/config"
	"github.com/tako-dayo8/n1/internal/globalpkg"
	"github.com/tako-dayo8/n1/internal/pkgmgr"
)

func newOutdatedCmd(opts Options) *cobra.Command {
	var (
		global bool
		asJSON bool
	)

	cmd := &cobra.Command{
		Use:   "outdated [pkg...]",
		Short: "Check for outdated project or global packages",
		Args:  cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := config.Load()
			if err != nil {
				return fmt.Errorf("load config: %w", err)
			}

			var entries []pkgmgr.OutdatedEntry

			if global {
				mgr := globalpkg.NewManager(cfg)
				mgr.ProgressWriter = cmd.ErrOrStderr()

				globalEntries, err := mgr.Outdated(cmd.Context(), args)
				if err != nil {
					return err
				}
				entries = make([]pkgmgr.OutdatedEntry, len(globalEntries))
				for i, e := range globalEntries {
					entries[i] = pkgmgr.OutdatedEntry{
						Name:     e.Name,
						Current:  e.Current,
						Wanted:   e.Wanted,
						Latest:   e.Latest,
						Declared: e.Declared,
						Type:     e.Type,
					}
				}
			} else {
				workDir := opts.WorkDir
				if workDir == "" {
					var err error
					workDir, err = os.Getwd()
					if err != nil {
						return fmt.Errorf("get working directory: %w", err)
					}
				}

				mgr := pkgmgr.NewManager(cfg)
				mgr.ProgressWriter = cmd.ErrOrStderr()

				entries, err = mgr.Outdated(cmd.Context(), workDir, args)
				if err != nil {
					return err
				}
			}

			out := cmd.OutOrStdout()
			if asJSON {
				if entries == nil {
					entries = []pkgmgr.OutdatedEntry{}
				}
				enc := json.NewEncoder(out)
				enc.SetEscapeHTML(false)
				enc.SetIndent("", "  ")
				return enc.Encode(entries)
			}

			return writeOutdatedTable(out, entries)
		},
	}

	cmd.Flags().BoolVarP(&global, "global", "g", false, "Check globally installed packages")
	cmd.Flags().BoolVar(&asJSON, "json", false, "Output results in JSON format")
	return cmd
}

func writeOutdatedTable(out io.Writer, entries []pkgmgr.OutdatedEntry) error {
	if len(entries) == 0 {
		_, err := fmt.Fprintln(out, "All packages are up to date.")
		return err
	}

	const (
		hdrPackage = "Package"
		hdrCurrent = "Current"
		hdrWanted  = "Wanted"
		hdrLatest  = "Latest"
		hdrType    = "Type"
	)

	pkgWidth := len(hdrPackage)
	curWidth := len(hdrCurrent)
	wantWidth := len(hdrWanted)
	latestWidth := len(hdrLatest)

	currents := make([]string, len(entries))
	for i, e := range entries {
		cur := e.Current
		if cur == "" {
			cur = "(not installed)"
		}
		currents[i] = cur

		if len(e.Name) > pkgWidth {
			pkgWidth = len(e.Name)
		}
		if len(cur) > curWidth {
			curWidth = len(cur)
		}
		if len(e.Wanted) > wantWidth {
			wantWidth = len(e.Wanted)
		}
		if len(e.Latest) > latestWidth {
			latestWidth = len(e.Latest)
		}
	}

	if _, err := fmt.Fprintf(out, "%-*s  %-*s  %-*s  %-*s  %s\n",
		pkgWidth, hdrPackage,
		curWidth, hdrCurrent,
		wantWidth, hdrWanted,
		latestWidth, hdrLatest,
		hdrType,
	); err != nil {
		return err
	}

	for i, e := range entries {
		if _, err := fmt.Fprintf(out, "%-*s  %-*s  %-*s  %-*s  %s\n",
			pkgWidth, e.Name,
			curWidth, currents[i],
			wantWidth, e.Wanted,
			latestWidth, e.Latest,
			e.Type,
		); err != nil {
			return err
		}
	}

	return nil
}
