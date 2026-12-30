package cli

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/spf13/cobra"

	"github.com/Marble-rnd/berth/internal/lease"
)

// claudeFlags are the flags of berth up and berth run that bring Claude Code to the lease.
func claudeFlags(c *cobra.Command, o *lease.UpOptions) {
	c.Flags().StringVar(&o.Claude, "claude", "", "install Claude Code in the lease, log it in, copy your Claude config; with no value also the current folder's code and its sessions (--claude=config: only install, login and config, for an agent)")
	c.Flags().Lookup("claude").NoOptDefVal = "full"
	c.Flags().StringVar(&o.ClaudeDir, "claude-dir", "", "the project folder for --claude (default: the current directory)")
	c.Flags().StringVar(&o.ClaudeSessions, "claude-sessions", "", "with --claude: which of the folder's sessions to send: recent (default: the newest that fit under claude: {sessions_max}), all, or none")
	c.Flags().StringVar(&o.ClaudeCode, "claude-code", "", "with --claude: how the code gets there: auto (default: the lease clones the base commit from GitHub and only your own work is sent, else the files are copied), git, or copy")
	c.Flags().BoolVar(&o.NoClaudePullback, "no-claude-pullback", false, "with --claude: leave the sessions made in the lease there (default: they come back to your machine when your last shell closes)")
}

// claudeCmd is berth claude: open Claude Code in a lease, in its project folder, and bring the sessions back.
func (a *app) claudeCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "claude [LEASE] [-- ARGS...]",
		Short: "open Claude Code in a lease, in its project folder",
		Long: "Open Claude Code in a lease started with berth up IMAGE --claude, in that lease's copy of your project folder, as a session: the lease stays alive while it runs. " +
			"With no LEASE, the only running lease. Arguments after -- go to claude (berth claude my-lease -- --resume).\n" +
			"When the last shell of a --claude lease closes, the sessions made in it come back to your machine; berth claude pull does that by hand.",
		Example: "  berth up debian13 --claude\n  berth claude -- --resume\n  berth claude pull",
		RunE: func(cmd *cobra.Command, args []string) error {
			var name string
			var rest []string
			if i := cmd.ArgsLenAtDash(); i >= 0 {
				if i > 1 {
					return errors.New("berth claude takes one LEASE before --")
				}
				if i == 1 {
					name = args[0]
				}
				rest = args[i:]
			} else {
				if len(args) > 1 {
					return fmt.Errorf("berth claude takes one LEASE; arguments for claude go after --")
				}
				name = first(args)
			}
			return a.run(func(ctx context.Context, m *lease.Manager) error {
				lease, err := m.Pick(ctx, name)
				if err != nil {
					return err
				}
				code, err := m.ClaudeRun(ctx, lease, rest, os.Stdin, os.Stdout, os.Stderr)
				if err != nil {
					return err
				}
				return exit(code)
			})(cmd, args)
		},
	}
	var pullDir string
	pull := &cobra.Command{
		Use:   "pull [flags] [LEASE]",
		Short: "bring the sessions made in a --claude lease back to your machine",
		Long: "Copy the Claude sessions made in a lease started with --claude back into your machine's ~/.claude/projects folder for the project. It only ever adds or " +
			"lengthens: a session you continued in the lease replaces your shorter copy; one that changed in both places is kept as yours and the lease's is saved next to it as " +
			"ID.from-LEASE.jsonl. Nothing on your machine is deleted. With no LEASE, the only running lease.\n" +
			"Where sessions go is the project folder this machine recorded when it started the lease. For a lease started elsewhere, name the folder with --claude-dir.",
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.run(func(ctx context.Context, m *lease.Manager) error {
				name, err := m.Pick(ctx, first(args))
				if err != nil {
					return err
				}
				return m.ClaudePull(ctx, name, true, pullDir)
			})(cmd, args)
		},
	}
	pull.Flags().StringVar(&pullDir, "claude-dir", "", "the project folder on this machine, for a lease this machine has no record of")
	c.AddCommand(pull)
	return c
}
