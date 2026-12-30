package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/Marble-rnd/berth/internal/lease"
)

// upFlags are the flags that say what kind of lease to create: berth up and berth run share them.
func upFlags(c *cobra.Command, o *lease.UpOptions) {
	c.Flags().StringVar(&o.Name, "name", "", "the lease's name (default: your user, the image and four random characters, like alice-node26-7k2f)")
	c.Flags().StringVar(&o.Tier, "tier", "", "the tier, a size and platform (default: the image's own; it must be one the image is vetted for: berth image inspect IMAGE)")
	c.Flags().BoolVar(&o.Home, "home", false, "keep your home on a persistent volume (one --home lease at a time); default is an ephemeral home")
	c.Flags().BoolVar(&o.Sudo, "sudo", false, "let the lease user become root inside the lease (only if your class may: berth info)")
	c.Flags().StringVar(&o.Tools, "tools", "", "the tools the lease gets (berth tool ls): all, none, a,b,c (exactly these) or +x,-y (the defaults, changed); default: your class's defaults")
	c.Flags().StringVar(&o.Shell, "shell", "", "the login shell berth exec opens: bash, zsh or sh (default: shell: in your config, else bash when the lease has it, else sh)")
	c.Flags().StringVar(&o.TTL, "ttl", "", "the longest the lease may live, like 2h or 90m (clamped to the policy's maximum: berth info)")
	c.Flags().BoolVar(&o.NoAWS, "no-aws", false, "deliver no AWS credentials")
	c.Flags().StringVar(&o.AWSProfile, "aws-profile", "", "use this AWS profile (else $AWS_PROFILE)")
	c.Flags().BoolVar(&o.AllowStatic, "allow-static", false, "accept long-lived static AWS keys")
	// --init and --init-file share one list, so the steps run in the order they were typed
	c.Flags().Var(&initFlagValue{list: &o.Init}, "init", "run COMMAND in the lease when it is ready, after the init: steps of your config (repeatable; POSIX sh)")
	c.Flags().Var(&initFlagValue{list: &o.Init, file: true}, "init-file", "run the script PATH from your laptop in the lease when it is ready (repeatable; like --init)")
	c.Flags().BoolVar(&o.InitRequired, "init-required", false, "a failing --init or --init-file step stops the start (the lease is kept); default: a warning")
	c.Flags().BoolVar(&o.NoInit, "no-init", false, "leave out the init: steps of your config (--init and --init-file steps still run)")
	claudeFlags(c, o)
}

// initFlagValue collects --init (a command) and --init-file (a script path) into one list, in the order given.
type initFlagValue struct {
	list *[]lease.InitFlag
	file bool
}

func (v *initFlagValue) String() string { return "" }
func (v *initFlagValue) Type() string {
	if v.file {
		return "PATH"
	}
	return "COMMAND"
}
func (v *initFlagValue) Set(s string) error {
	if strings.TrimSpace(s) == "" {
		return errors.New("needs a value")
	}
	if v.file {
		*v.list = append(*v.list, lease.InitFlag{File: s})
	} else {
		*v.list = append(*v.list, lease.InitFlag{Run: s})
	}
	return nil
}

// dropDash removes the "--" that a person types before a command, out of habit; cobra leaves it in when flags stop at the first argument.
func dropDash(args []string) []string {
	if len(args) > 0 && args[0] == "--" {
		return args[1:]
	}
	return args
}

func (a *app) up() *cobra.Command {
	var o lease.UpOptions
	var detach bool
	c := &cobra.Command{
		Use:   "up [flags] IMAGE",
		Short: "start a lease from an image, wait until it is ready",
		Long: "Start a lease: a pod that runs IMAGE with its own Docker, and wait until it is ready. berth up is always detached: it says how long it took (`ready in 9.4s: berth exec NAME`) and returns. When its output is captured (`L=$(berth up IMAGE)`, a pipe) it prints the lease's name alone on stdout.\n" +
			"Work in it with berth exec LEASE, end it with berth down LEASE. The images and tiers you may use: berth image ls, berth tier ls.",
		Example: "  berth up node26\n  berth up node26 --tier arm-4 --name my-build\n  berth exec my-build",
		Args: func(cmd *cobra.Command, args []string) error {
			if len(args) > 1 {
				return fmt.Errorf("berth up takes one IMAGE; name the lease with --name %s", args[1])
			}
			return nil
		},
	}
	upFlags(c, &o)
	c.Flags().BoolVarP(&detach, "detach", "d", false, "")
	c.Flags().MarkHidden("detach")
	c.RunE = func(cmd *cobra.Command, args []string) error {
		if detach {
			return errors.New("berth up is always detached; drop -d")
		}
		o.Image = first(args)
		return a.run(func(ctx context.Context, m *lease.Manager) error {
			_, err := m.Up(ctx, o)
			return err
		})(cmd, args)
	}
	return c
}

func (a *app) runCmd() *cobra.Command {
	var o lease.RunOptions
	var env []string
	c := &cobra.Command{
		Use:   "run [flags] IMAGE COMMAND [ARG...]",
		Short: "start a new lease, run one command in it, and remove the lease",
		Long: "Start a new lease from IMAGE, run COMMAND in it as a session, stream its output, and exit with its exit code. Then the lease is removed.\n" +
			"With --keep SECONDS the lease stays that long afterwards. With -d the command runs as a job: berth run -d prints the lease's name and returns; " +
			"read the output with berth logs LEASE. Flags go before IMAGE.",
		Example: "  berth run node26 node --version\n  berth run -d --name nightly node26 npm test\n  berth logs -f nightly",
		Args:    cobra.MinimumNArgs(2),
	}
	upFlags(c, &o.Up)
	c.Flags().SetInterspersed(false)
	c.Flags().BoolVarP(&o.Detach, "detach", "d", false, "run the command as a job and return; the lease ends after the job plus --keep")
	c.Flags().IntVar(&o.Keep, "keep", -1, "seconds to hold the lease after the command ends (default: remove it at once; with -d: BERTH_JOB_KEEP or 120)")
	c.Flags().StringArrayVarP(&env, "env", "e", nil, "set an environment variable for the command: NAME=VALUE, or NAME to take it from your environment")
	c.Flags().StringVarP(&o.Dir, "workdir", "w", "", "directory to run in, relative to the lease's home")
	c.RunE = func(cmd *cobra.Command, args []string) error {
		pairs, err := lease.EnvPairs(env, os.Getenv)
		if err != nil {
			return err
		}
		o.Env, o.Up.Image, o.Command = pairs, args[0], dropDash(args[1:])
		if o.Keep < 0 {
			o.Keep = 0
			if o.Detach {
				o.Keep = envInt("BERTH_JOB_KEEP", 120)
			}
		}
		return a.run(func(ctx context.Context, m *lease.Manager) error {
			code, err := m.RunNew(ctx, o, os.Stdin, os.Stdout, os.Stderr)
			if err != nil {
				return err
			}
			return exit(code)
		})(cmd, args)
	}
	return c
}

func (a *app) execCmd() *cobra.Command {
	var o lease.ExecOptions
	var env []string
	c := &cobra.Command{
		Use:   "exec [flags] LEASE [COMMAND [ARG...]]",
		Short: "run a command in a lease; with no command, open a shell",
		Long: "Run COMMAND in a lease you have, as a session: the lease stays alive while it runs, and the exit code is the command's. With no COMMAND it opens a " +
			"login shell; more shells attach to the same lease.\n" +
			"With -d the command runs as a job that outlives your terminal: berth exec -d prints the job's number. See it with berth top LEASE, read it with " +
			"berth logs LEASE JOB, wait for it with berth wait LEASE JOB. Flags go before LEASE.",
		Example: "  berth exec my-build\n  berth exec my-build make test\n  berth exec -d -w work/app my-build make test",
		Args:    cobra.MinimumNArgs(1),
	}
	c.Flags().SetInterspersed(false)
	c.Flags().BoolVarP(&o.Detach, "detach", "d", false, "run the command as a job and print its number; the lease stays alive while it runs")
	c.Flags().StringArrayVarP(&env, "env", "e", nil, "set an environment variable for the command: NAME=VALUE, or NAME to take it from your environment")
	c.Flags().StringVarP(&o.Dir, "workdir", "w", "", "directory to run in, relative to the lease's home")
	c.Flags().IntVar(&o.Keep, "keep", envInt("BERTH_JOB_KEEP", 120), "with -d: seconds to hold the lease after the job ends")
	c.RunE = func(cmd *cobra.Command, args []string) error {
		pairs, err := lease.EnvPairs(env, os.Getenv)
		if err != nil {
			return err
		}
		o.Lease, o.Command, o.Env = args[0], dropDash(args[1:]), pairs
		return a.run(func(ctx context.Context, m *lease.Manager) error {
			code, err := m.ExecIn(ctx, o, os.Stdin, os.Stdout, os.Stderr)
			if err != nil {
				return err
			}
			return exit(code)
		})(cmd, args)
	}
	return c
}

func (a *app) ps() *cobra.Command {
	var all, quiet bool
	c := &cobra.Command{
		Use: "ps [flags]", Short: "list your leases", Args: cobra.NoArgs,
		Long: "List your leases. ENDS is when a lease must end at the latest; it ends sooner when nobody uses it. Leases that have ended show with -a.",
	}
	c.Flags().BoolVarP(&all, "all", "a", false, "also show leases that have ended")
	c.Flags().BoolVarP(&quiet, "quiet", "q", false, "print only the names")
	c.RunE = a.run(func(ctx context.Context, m *lease.Manager) error { return m.PS(ctx, all, quiet) })
	return c
}

func (a *app) down() *cobra.Command {
	var volumes, yes bool
	c := &cobra.Command{
		Use: "down [flags] LEASE...", Short: "end leases", Args: cobra.MinimumNArgs(1),
		Long: "End one or more leases now. A lease also ends by itself, when nobody uses it (see berth info).\n" +
			"With -v your persistent home (the volume berth up --home keeps) is deleted too, after you confirm.",
	}
	c.Flags().BoolVarP(&volumes, "volumes", "v", false, "also delete your persistent home (asks first)")
	c.Flags().BoolVarP(&yes, "yes", "y", false, "do not ask before deleting your home")
	c.RunE = func(cmd *cobra.Command, args []string) error {
		return a.run(func(ctx context.Context, m *lease.Manager) error {
			var conf func(string) bool = confirm
			if yes {
				conf = func(string) bool { return true }
			}
			return m.Down(ctx, args, volumes, conf)
		})(cmd, args)
	}
	return c
}

func (a *app) refresh() *cobra.Command {
	var only, awsProfile string
	c := &cobra.Command{
		Use: "refresh [flags] [LEASE]", Short: "send a running lease your AWS session and delegated files again", Args: cobra.MaximumNArgs(1),
		Long: "Send a running lease what your config delegates, again: your AWS session (it is also kept fresh while a shell is open), your delegated files and the\n" +
			"kubeconfig of the clusters under kube.eks in your config (a cluster you added is picked up here).\n" +
			"The AWS session is read again from the profile the lease uses (berth info and the line printed at start say which, and which account it is). " +
			"With --aws-profile NAME the lease is switched to that profile and stays on it.\n" +
			"Environment variables are fixed when a lease starts, so they cannot be sent again. With no LEASE, the only running lease.",
		Example: "  berth refresh\n  berth refresh --only aws\n  berth refresh --only kube\n  berth refresh test1 --aws-profile dev",
	}
	c.Flags().StringVar(&only, "only", "", "send only one thing: "+strings.Join([]string{lease.RefreshAWS, lease.RefreshEnv, lease.RefreshFiles, lease.RefreshKube}, ", "))
	c.Flags().StringVar(&awsProfile, "aws-profile", "", "switch the lease to this AWS profile (it must be logged in: aws sso login --profile NAME)")
	c.RunE = func(cmd *cobra.Command, args []string) error {
		return a.run(func(ctx context.Context, m *lease.Manager) error {
			name, err := m.Pick(ctx, first(args))
			if err != nil {
				return err
			}
			return m.RefreshWith(ctx, name, lease.RefreshOptions{Only: only, AWSProfile: awsProfile})
		})(cmd, args)
	}
	return c
}
