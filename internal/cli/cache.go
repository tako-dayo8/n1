package cli

import (
	"encoding/json"
	"fmt"

	"github.com/spf13/cobra"

	"github.com/tako-dayo8/n1/internal/cachemgr"
	"github.com/tako-dayo8/n1/internal/config"
)

func newCacheCmd(_ Options) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "cache",
		Short: "Inspect and clean n1 cache directories",
	}

	cmd.AddCommand(
		newCacheDirCmd(),
		newCacheStatusCmd(),
		newCacheCleanCmd(),
	)

	return cmd
}

func newCacheDirCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "dir",
		Short: "Print the n1 cache directory path",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := config.Load()
			if err != nil {
				return fmt.Errorf("load config: %w", err)
			}

			dir, err := cachemgr.NewManager(cfg).Dir()
			if err != nil {
				return err
			}

			_, err = fmt.Fprintln(cmd.OutOrStdout(), dir)
			return err
		},
	}
}

func newCacheStatusCmd() *cobra.Command {
	var asJSON bool

	cmd := &cobra.Command{
		Use:   "status",
		Short: "Show disk usage for each cache area",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := config.Load()
			if err != nil {
				return fmt.Errorf("load config: %w", err)
			}

			report, err := cachemgr.NewManager(cfg).Status()
			if err != nil {
				return err
			}

			out := cmd.OutOrStdout()
			if asJSON {
				if report.Areas == nil {
					report.Areas = []cachemgr.AreaStatus{}
				}
				enc := json.NewEncoder(out)
				enc.SetEscapeHTML(false)
				enc.SetIndent("", "  ")
				return enc.Encode(report)
			}

			_, err = fmt.Fprint(out, cachemgr.FormatStatusText(report))
			return err
		},
	}

	cmd.Flags().BoolVar(&asJSON, "json", false, "Output cache status in JSON format")
	return cmd
}

func newCacheCleanCmd() *cobra.Command {
	var dryRun bool

	cmd := &cobra.Command{
		Use:   "clean [target...]",
		Short: "Remove cached files from one or all cache areas",
		Args:  cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			targets, err := cachemgr.ParseTargets(args)
			if err != nil {
				return err
			}

			cfg, err := config.Load()
			if err != nil {
				return fmt.Errorf("load config: %w", err)
			}

			report, err := cachemgr.NewManager(cfg).Clean(targets, dryRun)
			if err != nil {
				return err
			}

			_, err = fmt.Fprint(cmd.OutOrStdout(), cachemgr.FormatCleanText(report))
			return err
		},
	}

	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "Show what would be removed without deleting files")
	return cmd
}
