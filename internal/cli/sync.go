package cli

import (
	"context"
	"errors"
	"fmt"

	"github.com/spf13/cobra"

	"github.com/Marble-rnd/berth/internal/lease"
)

// sync copies the config's sync: folders into a running lease again. A lease that has just started already has them; this is for the changes since.
func (a *app) sync() *cobra.Command {
	var only string
	var tarOnly, dry, list bool
	c := &cobra.Command{
		Use: "sync [flags] [LEASE]", Short: "copy the folders your config syncs into a running lease again (--dry-run: show what would go)", Args: cobra.MaximumNArgs(1),
		Long: "Copy the folders your config lists under sync: into a running lease again, for what changed on your machine since it started (berth up already copies them " +
			"when a lease starts). With rsync on both sides only the changes go over; otherwise the folder is copied again with tar. Nothing is removed in the lease " +
			"unless the entry says delete: true and rsync does the copy. With no LEASE, the only running lease.",
	}
	c.Flags().StringVar(&only, "only", "", "sync only the entry with this dst (for example .claude)")
	c.Flags().BoolVar(&dry, "dry-run", false, "show what each entry would send (files, size, what .berthignore changed, the largest parts) without copying; with a LEASE only the entries that apply to it")
	c.Flags().BoolVar(&list, "list", false, "like --dry-run, and list every file that would be sent")
	c.Flags().BoolVar(&tarOnly, "tar", false, "copy everything again with tar, without rsync")
	c.RunE = func(cmd *cobra.Command, args []string) error {
		return a.run(func(ctx context.Context, m *lease.Manager) error {
			if dry || list {
				d, _, err := m.Delegation(ctx)
				if err != nil {
					return err
				}
				if len(d.Sync) == 0 {
					return errors.New("your config has no sync: entries (berth config edit; see docs/config.md)")
				}
				po := lease.PlanOptions{Only: only, List: list}
				if len(args) > 0 { // a lease was named: show what would go to that one
					mode, tier, err := m.LeaseKind(ctx, args[0])
					if err != nil {
						return err
					}
					po.Filter, po.Mode, po.Tier = true, mode, tier
				}
				if !m.PrintSyncPlan(m.Out, d, po) {
					return errors.New("no sync entry matches")
				}
				return nil
			}
			name, err := m.Pick(ctx, first(args))
			if err != nil {
				return err
			}
			mode, tier, err := m.LeaseKind(ctx, name)
			if err != nil {
				return err
			}
			d, _, err := m.Delegation(ctx)
			if err != nil {
				return err
			}
			if len(d.Sync) == 0 {
				return errors.New("your config has no sync: entries (berth config edit; see docs/config.md)")
			}
			var hook lease.SyncHook
			if !tarOnly {
				hook = m.RsyncHook(false)
			}
			problems := m.SyncEntries(ctx, name, d, mode, tier, lease.SyncOptions{Only: only, Hook: hook})
			for _, p := range problems {
				fmt.Fprintln(m.Err, p)
			}
			if len(problems) > 0 {
				return exit(1)
			}
			return nil
		})(cmd, args)
	}
	return c
}

// parseRsyncStats is lease.ParseRsyncStats (kept here for the CLI tests).
func parseRsyncStats(out string) (files int, bytes int64) { return lease.ParseRsyncStats(out) }
