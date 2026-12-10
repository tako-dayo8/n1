package cli

import (
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"
	"github.com/tako-dayo8/n1/internal/config"
	"github.com/tako-dayo8/n1/internal/toolchain"
)

func newNodeListCmd(opts Options) *cobra.Command {
	var (
		installedOnly bool
		ltsOnly       bool
		all           bool
	)

	cmd := &cobra.Command{
		Use:     "list",
		Aliases: []string{"ls"},
		Short:   "List installed and available Node.js versions",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			workDir := opts.WorkDir
			if workDir == "" {
				var err error
				workDir, err = os.Getwd()
				if err != nil {
					return fmt.Errorf("get working directory: %w", err)
				}
			}

			cfg, err := config.Load()
			if err != nil {
				return fmt.Errorf("load config: %w", err)
			}

			mgr := toolchain.NewManager(cfg)
			res, err := mgr.List(cmd.Context(), workDir, toolchain.ListOptions{
				InstalledOnly: installedOnly,
				LTSOnly:       ltsOnly,
				All:           all,
			})
			if err != nil {
				return err
			}

			out := cmd.OutOrStdout()

			if _, err := fmt.Fprintln(out, "Installed:"); err != nil {
				return err
			}
			if len(res.Installed) == 0 {
				if _, err := fmt.Fprintln(out, "  (none)"); err != nil {
					return err
				}
			} else {
				for _, item := range res.Installed {
					var annotations []string
					if item.Active {
						annotations = append(annotations, fmt.Sprintf("active: %s", item.ActiveSource))
					}
					if item.LTS.IsLTS() {
						annotations = append(annotations, fmt.Sprintf("LTS: %s", item.LTS))
					}

					prefix := "  "
					if item.Active {
						prefix = "* "
					}

					if len(annotations) > 0 {
						if _, err := fmt.Fprintf(out, "%sv%s   (%s)\n", prefix, item.Version, strings.Join(annotations, ", ")); err != nil {
							return err
						}
					} else {
						if _, err := fmt.Fprintf(out, "%sv%s\n", prefix, item.Version); err != nil {
							return err
						}
					}
				}
			}

			if res.Active != nil && !res.Active.Installed && res.Active.Source != toolchain.SourceLatestLTS {
				if _, err := fmt.Fprintf(
					out,
					"\nActive version v%s (%s) is not installed yet. Run \"n1 node use %s\" or \"n1 node install %s\" to install it.\n",
					res.Active.Version,
					res.Active.Source,
					res.Active.Spec,
					res.Active.Spec,
				); err != nil {
					return err
				}
			}

			if !installedOnly {
				if _, err := fmt.Fprintln(out); err != nil {
					return err
				}

				if res.Offline {
					if _, err := fmt.Fprint(out, "Available:\n  (offline: unable to fetch remote versions)\n"); err != nil {
						return err
					}
				} else {
					header := "Available (latest per major):"
					if all {
						header = "Available (all):"
					}
					if _, err := fmt.Fprintln(out, header); err != nil {
						return err
					}

					if len(res.Available) == 0 {
						if _, err := fmt.Fprintln(out, "  (none)"); err != nil {
							return err
						}
					} else {
						for _, item := range res.Available {
							if item.LTS.IsLTS() {
								if _, err := fmt.Fprintf(out, "  v%s   (LTS: %s)\n", item.Version, item.LTS); err != nil {
									return err
								}
							} else {
								if _, err := fmt.Fprintf(out, "  v%s\n", item.Version); err != nil {
									return err
								}
							}
						}
					}
				}
			}

			return nil
		},
	}

	cmd.Flags().BoolVar(&installedOnly, "installed", false, "Show only locally installed versions (no network access)")
	cmd.Flags().BoolVar(&ltsOnly, "lts", false, "Filter to LTS releases only")
	cmd.Flags().BoolVar(&all, "all", false, "Show all historical patch releases instead of latest per major")

	return cmd
}
