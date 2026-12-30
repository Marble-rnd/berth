package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"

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
	var pushCode string
	push := &cobra.Command{
		Use:   "push [flags] [LEASE]",
		Short: "send the changes you made on your machine to a --claude lease",
		Long: "Run the code step of --claude again in a running lease: with the git engine the lease's repository is kept and only what changed since the last time is sent " +
			"(files you changed or added, files you deleted; changes you reverted are put back). Work done in the lease is never discarded: if moving the repository to your new " +
			"commit would overwrite it, nothing is changed and berth says so. With no LEASE, the only running lease.",
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.run(func(ctx context.Context, m *lease.Manager) error {
				name, err := m.Pick(ctx, first(args))
				if err != nil {
					return err
				}
				return m.ClaudePush(ctx, name, pushCode)
			})(cmd, args)
		},
	}
	push.Flags().StringVar(&pushCode, "claude-code", "", "auto, git or copy (default: claude: {code:} in your config, else auto)")
	c.AddCommand(push)
	pull.Flags().StringVar(&pullDir, "claude-dir", "", "the project folder on this machine, for a lease this machine has no record of")
	c.AddCommand(pull)
	return c
}

// gitCmd is berth git: the git side of a --claude lease. berth git fetch brings the lease's own commits and a snapshot of its uncommitted work home.
func (a *app) gitCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "git",
		Short: "bring the git work done in a --claude lease home",
	}
	fetch := &cobra.Command{
		Use:   "fetch [LEASE]",
		Short: "bring the commits and the uncommitted work of a lease's repository to your repository",
		Long: "A lease is ephemeral: what you commit or change in its repository is lost when it ends. berth git fetch puts it in your project's repository on this machine as " +
			"refs/remotes/LEASE/*: the lease's branches, the commit it is on (LEASE/lease-head), and a snapshot commit of its whole working tree on top of that commit " +
			"(LEASE/berth-wip), made without changing any branch or file in the lease. Your own branches and files are not touched. With no LEASE, the only running lease.\n" +
			"Where the refs go is the folder this machine recorded when it started the lease; what the lease sends is a git bundle, fetched with object checks on.",
		Example: "  berth git fetch\n  git log lease-name/lease-head\n  git diff main lease-name/berth-wip",
		Args:    cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.run(func(ctx context.Context, m *lease.Manager) error {
				name, err := m.Pick(ctx, first(args))
				if err != nil {
					return err
				}
				return m.GitFetch(ctx, name)
			})(cmd, args)
		},
	}
	plan := &cobra.Command{
		Use:   "plan [DIR]",
		Short: "show what the git engine would do for a project folder, without a lease",
		Long: "Show how berth up --claude would get the code of DIR (default: the current folder) into a lease: the repository, the base commit the lease would clone from " +
			"GitHub, your unpushed commits, the files that differ, and what would be removed. It reads your repository only and sends nothing. When the git engine would " +
			"not be used it says why.",
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			dir := first(args)
			if dir == "" {
				dir = "."
			}
			// the plan reads your repository; your stored settings (claude: {code, code_paths}) only refine it. With no cluster named and a kubeconfig that
			// points at a real one, it goes on with the built-in settings instead of refusing
			ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
			defer stop()
			m, err := a.manager()
			if err != nil {
				var refusal *contextRefusal
				if !errors.As(err, &refusal) {
					return err
				}
				fmt.Fprintln(cmd.ErrOrStderr(), "berth: cluster config not read (name a cluster with --context to include your settings)")
				return lease.PlanCodeOffline(ctx, dir, cmd.OutOrStdout(), cmd.ErrOrStderr())
			}
			d, _, err := m.Delegation(ctx)
			if err != nil {
				return err
			}
			return m.PlanCode(ctx, d, dir, m.Out)
		},
	}
	c.AddCommand(fetch, plan)
	return c
}
