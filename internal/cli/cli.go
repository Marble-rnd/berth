// Package cli is berth's command line: the commands, their flags, and how exit codes pass through.
package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"os/user"
	"regexp"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/Marble-rnd/berth/internal/kube"
	"github.com/Marble-rnd/berth/internal/lease"
)

// Version is set at build time.
var Version = "dev"

// ExitError carries a process exit code (for example the exit code of the command run in a lease).
type ExitError struct {
	Code int
	Msg  string
}

func (e *ExitError) Error() string { return e.Msg }

type app struct {
	contextName string
}

// remote matches "lease:path" and ":path" (a lease name is lowercase letters, digits and dashes).
var remote = regexp.MustCompile(`^([a-z0-9]([-a-z0-9]*[a-z0-9])?)?:`)

func principal() string {
	if u := os.Getenv("BERTH_USER"); u != "" {
		return u
	}
	if u := os.Getenv("USER"); u != "" {
		return u
	}
	if u, err := user.Current(); err == nil {
		return u.Username
	}
	return "unknown"
}

// checkContext decides whether berth may act on a cluster. A kind cluster is always fine. Any other cluster is fine when the person named it
// (BERTH_CONTEXT or --context): that is a choice. A cluster that is only the current kubectl context is refused, because it is easy to be
// in the wrong one (staging, production) and `berth up` creates a namespace and a pod. BERTH_ALLOW_REMOTE=1 confirms the current context.
func checkContext(ctx string, explicit, allowRemote bool) error {
	if ctx == "" || strings.HasPrefix(ctx, "kind-") || explicit || allowRemote {
		return nil
	}
	return fmt.Errorf("your current kubectl context is '%s', which is not a kind cluster. Name the cluster you mean with BERTH_CONTEXT='%s' (or --context), "+
		"or set BERTH_ALLOW_REMOTE=1 to use the current context", ctx, ctx)
}

// manager connects to the cluster.
func (a *app) manager() (*lease.Manager, error) {
	name := a.contextName
	if name == "" {
		name = os.Getenv("BERTH_CONTEXT")
	}
	allow := os.Getenv("BERTH_ALLOW_REMOTE") == "1"
	kc, err := kube.New(name)
	if err != nil {
		return nil, err
	}
	// with no name given the context in use is the kubeconfig's current one, known only after connecting; nothing is changed before this check
	if err := checkContext(kc.Context, name != "", allow); err != nil {
		return nil, err
	}
	m := lease.NewManager(kc, principal(), os.Stdout, os.Stderr)
	if err := m.Identify(context.Background(), os.Getenv("BERTH_USER") != ""); err != nil {
		return nil, err
	}
	return m, nil
}

func exit(code int) error {
	if code == 0 {
		return nil
	}
	return &ExitError{Code: code}
}

func ask(prompt string) bool {
	fmt.Fprint(os.Stderr, prompt)
	line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	line = strings.ToLower(strings.TrimSpace(line))
	return line == "" || line == "y" || line == "yes"
}

// run wires a command to a manager and a cancellable context.
func (a *app) run(fn func(ctx context.Context, m *lease.Manager) error) func(*cobra.Command, []string) error {
	return func(*cobra.Command, []string) error {
		m, err := a.manager()
		if err != nil {
			return err
		}
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
		defer stop()
		return fn(ctx, m)
	}
}

func Root() *cobra.Command {
	a := &app{}
	root := &cobra.Command{
		Use:           "berth",
		Short:         "lease an ephemeral pod from the runner image and open shells in it",
		SilenceUsage:  true,
		SilenceErrors: true,
		Version:       Version,
	}
	root.PersistentFlags().StringVar(&a.contextName, "context", "", "kubeconfig context (default: BERTH_CONTEXT or the current context)")
	root.AddCommand(a.up(), a.shell(), a.execCmd(), a.ls(), a.down(), a.refresh(), a.aws(), a.limits(),
		a.cp(), a.rsync(), a.rsh(), a.runJob(), a.jobs(), a.logs(), a.waitJob(), a.killJob(), a.configCmd(), a.secret(), a.policy(), a.provisioner())
	return root
}

// ---- leases

func (a *app) up() *cobra.Command {
	var o lease.UpOptions
	c := &cobra.Command{
		Use:   "up [IMAGE] [name]",
		Short: "create a lease from an image of the cluster's policy (see berth limits); --tier picks another size or platform the image is vetted for",
		Args:  cobra.MaximumNArgs(2),
	}
	c.Flags().StringVar(&o.Name, "name", "", "the lease name (the same as the second argument); default: IMAGE-HHMMSS")
	c.Flags().StringVar(&o.Tier, "tier", "", "the tier (size and platform); default: the image's own; must be one the image is vetted for")
	c.Flags().BoolVar(&o.Home, "home", false, "persistent per-principal home (one at a time); default is ephemeral")
	c.Flags().BoolVar(&o.NoAWS, "no-aws", false, "deliver no AWS credentials")
	c.Flags().StringVar(&o.AWSProfile, "aws-profile", "", "use this AWS profile (else $AWS_PROFILE)")
	c.Flags().BoolVar(&o.AllowStatic, "allow-static", false, "accept long-lived static AWS keys")
	c.Flags().BoolVar(&o.Sudo, "sudo", false, "let the lease user become root inside the lease (only if the policy allows sudo for your class)")
	c.RunE = func(cmd *cobra.Command, args []string) error {
		if len(args) > 0 {
			o.Image = args[0]
		}
		if len(args) > 1 {
			if o.Name != "" && o.Name != args[1] {
				return fmt.Errorf("the lease name is given twice (%q and --name %q)", args[1], o.Name)
			}
			o.Name = args[1]
		}
		return a.run(func(ctx context.Context, m *lease.Manager) error { return m.Up(ctx, o) })(cmd, args)
	}
	return c
}

func (a *app) shell() *cobra.Command {
	return &cobra.Command{
		Use: "shell [name]", Short: "open a shell; more shells attach to the same pod", Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.run(func(ctx context.Context, m *lease.Manager) error {
				name, err := m.Pick(ctx, first(args))
				if err != nil {
					return err
				}
				code, err := m.Shell(ctx, name, os.Stdin, os.Stdout, os.Stderr)
				if err != nil {
					return err
				}
				return exit(code)
			})(cmd, args)
		},
	}
}

// split separates "[lease] -- command...": what comes before the dash and what comes after.
func split(cmd *cobra.Command, args []string) (before, after []string) {
	d := cmd.ArgsLenAtDash()
	if d < 0 {
		return args, nil
	}
	return args[:d], args[d:]
}

func first(a []string) string {
	if len(a) > 0 {
		return a[0]
	}
	return ""
}

func (a *app) execCmd() *cobra.Command {
	return &cobra.Command{
		Use: "exec [name] -- cmd", Short: "run a command as a session",
		RunE: func(cmd *cobra.Command, args []string) error {
			before, command := split(cmd, args)
			return a.run(func(ctx context.Context, m *lease.Manager) error {
				name, err := m.Pick(ctx, first(before))
				if err != nil {
					return err
				}
				code, err := m.Exec(ctx, name, command, os.Stdin, os.Stdout, os.Stderr)
				if err != nil {
					return err
				}
				return exit(code)
			})(cmd, args)
		},
	}
}

func (a *app) ls() *cobra.Command {
	return &cobra.Command{Use: "ls", Short: "list your leases", Args: cobra.NoArgs,
		RunE: a.run(func(ctx context.Context, m *lease.Manager) error { return m.List(ctx) })}
}

func (a *app) down() *cobra.Command {
	return &cobra.Command{Use: "down [name]", Short: "end a lease", Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.run(func(ctx context.Context, m *lease.Manager) error { return m.Down(ctx, first(args)) })(cmd, args)
		}}
}

func (a *app) refresh() *cobra.Command {
	return &cobra.Command{Use: "refresh [name]", Short: "re-send your AWS session to a lease (automatic while a shell is open)", Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.run(func(ctx context.Context, m *lease.Manager) error {
				name, err := m.Pick(ctx, first(args))
				if err != nil {
					return err
				}
				exp, err := m.Refresh(ctx, name)
				if err != nil {
					return err
				}
				if exp != nil {
					fmt.Fprintf(os.Stderr, "refreshed, expires %s\n", exp.Format("2006-01-02T15:04:05Z07:00"))
				} else {
					fmt.Fprintln(os.Stderr, "refreshed")
				}
				return nil
			})(cmd, args)
		}}
}

func (a *app) aws() *cobra.Command {
	var profile string
	var static bool
	c := &cobra.Command{Use: "aws", Short: "show which AWS credentials a lease would get (no values)", Args: cobra.NoArgs}
	c.Flags().StringVar(&profile, "aws-profile", "", "use this AWS profile (else $AWS_PROFILE)")
	c.Flags().BoolVar(&static, "allow-static", false, "accept long-lived static AWS keys")
	c.RunE = func(cmd *cobra.Command, args []string) error {
		return a.run(func(ctx context.Context, m *lease.Manager) error {
			if err := m.AWSPreview(ctx, profile, static); err != nil {
				return &ExitError{Code: 1}
			}
			return nil
		})(cmd, args)
	}
	return c
}

func (a *app) limits() *cobra.Command {
	var all bool
	c := &cobra.Command{Use: "limits", Short: "what applies to you: your class, the images you may start, the tiers, when a lease ends", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.run(func(ctx context.Context, m *lease.Manager) error { return m.ShowLimits(ctx, all) })(cmd, args)
		}}
	c.Flags().BoolVar(&all, "all", false, "also list the images your class may not use")
	return c
}

// ---- copying

func (a *app) cp() *cobra.Command {
	var excludes []string
	var recursive bool
	c := &cobra.Command{
		Use:   "cp [-x PATTERN] SRC DST",
		Short: "scp-style copy (always recursive); the remote side is LEASE:PATH or :PATH",
		Args:  cobra.ExactArgs(2),
	}
	c.Flags().StringArrayVarP(&excludes, "exclude", "x", nil, "exclude files matching PATTERN (like tar --exclude)")
	c.Flags().BoolVarP(&recursive, "recursive", "r", false, "accepted and ignored: directories always copy recursively")
	c.Flags().BoolP("R", "R", false, "same as -r")
	c.Flags().MarkHidden("R")
	c.RunE = func(cmd *cobra.Command, args []string) error {
		src, dst := args[0], args[1]
		sr, dr := remote.MatchString(src), remote.MatchString(dst)
		if sr == dr {
			return errors.New("exactly one side must be on a lease (LEASE:PATH or :PATH)")
		}
		return a.run(func(ctx context.Context, m *lease.Manager) error {
			if dr {
				name, path, _ := strings.Cut(dst, ":")
				l, err := m.Pick(ctx, name)
				if err != nil {
					return err
				}
				return m.CopyTo(ctx, l, src, path, excludes)
			}
			name, path, _ := strings.Cut(src, ":")
			l, err := m.Pick(ctx, name)
			if err != nil {
				return err
			}
			return m.CopyFrom(ctx, l, path, dst, excludes)
		})(cmd, args)
	}
	return c
}

// rsync is real rsync with a lease as the remote side; every rsync flag and the trailing-slash rule work as rsync documents them.
func (a *app) rsync() *cobra.Command {
	return &cobra.Command{
		Use: "rsync [rsync args]", Short: "real rsync to/from a lease: berth rsync -a --delete ./repo/ LEASE:work/repo/",
		DisableFlagParsing: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			rs, err := exec.LookPath("rsync")
			if err != nil {
				return errors.New("rsync is not installed locally")
			}
			// the context flag is not parsed here: it is read from BERTH_CONTEXT
			m, err := a.manager()
			if err != nil {
				return err
			}
			ctx := context.Background()
			rewritten := make([]string, 0, len(args))
			for _, arg := range args {
				if !strings.HasPrefix(arg, "-") && remote.MatchString(arg) {
					name, path, _ := strings.Cut(arg, ":")
					l, err := m.Pick(ctx, name)
					if err != nil {
						return err
					}
					arg = l + ":" + path
				}
				rewritten = append(rewritten, arg)
			}
			self, err := os.Executable()
			if err != nil {
				return err
			}
			c := exec.Command(rs, append([]string{"-e", self + " rsh"}, rewritten...)...)
			c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stdout, os.Stderr
			c.Env = append(os.Environ(), "BERTH_CONTEXT="+m.KC.Context, "BERTH_USER="+m.Who)
			var ee *exec.ExitError
			if err := c.Run(); errors.As(err, &ee) {
				return exit(ee.ExitCode())
			} else if err != nil {
				return err
			}
			return nil
		},
	}
}

// rsh is the transport rsync calls: berth rsh HOST CMD... runs CMD in the lease HOST as a registered session.
func (a *app) rsh() *cobra.Command {
	return &cobra.Command{
		Use: "rsh HOST CMD...", Hidden: true, DisableFlagParsing: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			for len(args) > 0 && strings.HasPrefix(args[0], "-") { // ignore -l user
				if args[0] == "-l" && len(args) > 1 {
					args = args[1:]
				}
				args = args[1:]
			}
			if len(args) < 2 {
				return errors.New("usage: berth rsh HOST CMD...")
			}
			return a.run(func(ctx context.Context, m *lease.Manager) error {
				code, err := m.KC.Exec(ctx, kube.ExecOptions{Namespace: m.NS, Pod: args[0], Container: lease.Container,
					Command: append([]string{"/opt/berth/berth-session"}, args[1:]...), Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr})
				if err != nil {
					return err
				}
				return exit(code)
			})(cmd, args)
		},
	}
}

// ---- detached jobs

func jobArgs(args []string) (lease, job string, err error) {
	switch len(args) {
	case 1:
		job = args[0]
	case 2:
		lease, job = args[0], args[1]
	default:
		return "", "", errors.New("usage: [LEASE] JOB")
	}
	if _, e := strconv.Atoi(job); e != nil {
		return "", "", fmt.Errorf("job must be a number, got '%s'", job)
	}
	return lease, job, nil
}

func (a *app) runJob() *cobra.Command {
	var cdir string
	var keep int
	c := &cobra.Command{Use: "run [LEASE] [-C DIR] [--keep S] -- CMD", Short: "start a detached job; prints its number. The lease stays alive while it runs"}
	c.Flags().StringVarP(&cdir, "cd", "C", "", "directory in the lease, relative to its home")
	c.Flags().IntVar(&keep, "keep", envInt("BERTH_JOB_KEEP", 120), "seconds to hold the lease after the job ends")
	c.RunE = func(cmd *cobra.Command, args []string) error {
		before, command := split(cmd, args)
		if len(command) == 0 {
			return errors.New("usage: berth run [LEASE] [-C DIR] [--keep SECS] -- COMMAND [ARGS...]")
		}
		return a.run(func(ctx context.Context, m *lease.Manager) error {
			l, err := m.Pick(ctx, first(before))
			if err != nil {
				return err
			}
			id, err := m.RunJob(ctx, l, cdir, keep, command)
			if err != nil {
				return err
			}
			fmt.Fprintf(os.Stderr, "job %s started in %s (berth logs -f %s %s)\n", id, l, l, id)
			fmt.Println(id)
			return nil
		})(cmd, args)
	}
	return c
}

func envInt(k string, def int) int {
	if n, err := strconv.Atoi(os.Getenv(k)); err == nil {
		return n
	}
	return def
}

func (a *app) jobs() *cobra.Command {
	return &cobra.Command{Use: "jobs [LEASE]", Short: "list the jobs of a lease", Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.run(func(ctx context.Context, m *lease.Manager) error {
				l, err := m.Pick(ctx, first(args))
				if err != nil {
					return err
				}
				return m.Jobs(ctx, l)
			})(cmd, args)
		}}
}

func (a *app) logs() *cobra.Command {
	var follow bool
	c := &cobra.Command{Use: "logs [-f] [LEASE] JOB", Short: "a job's output; -f follows it and exits with the job's code", Args: cobra.RangeArgs(1, 2)}
	c.Flags().BoolVarP(&follow, "follow", "f", false, "follow until the job ends")
	c.RunE = func(cmd *cobra.Command, args []string) error {
		l, job, err := jobArgs(args)
		if err != nil {
			return err
		}
		return a.run(func(ctx context.Context, m *lease.Manager) error {
			name, err := m.Pick(ctx, l)
			if err != nil {
				return err
			}
			code, err := m.Logs(ctx, name, job, follow)
			if err != nil {
				return err
			}
			return exit(code)
		})(cmd, args)
	}
	return c
}

func (a *app) waitJob() *cobra.Command {
	return &cobra.Command{Use: "wait [LEASE] JOB", Short: "block until a job ends and exit with its code", Args: cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			l, job, err := jobArgs(args)
			if err != nil {
				return err
			}
			return a.run(func(ctx context.Context, m *lease.Manager) error {
				name, err := m.Pick(ctx, l)
				if err != nil {
					return err
				}
				code, err := m.WaitJob(ctx, name, job)
				if err != nil {
					return err
				}
				return exit(code)
			})(cmd, args)
		}}
}

func (a *app) killJob() *cobra.Command {
	return &cobra.Command{Use: "kill [LEASE] JOB", Short: "stop a job", Args: cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			l, job, err := jobArgs(args)
			if err != nil {
				return err
			}
			return a.run(func(ctx context.Context, m *lease.Manager) error {
				name, err := m.Pick(ctx, l)
				if err != nil {
					return err
				}
				code, err := m.KillJob(ctx, name, job)
				if err != nil {
					return err
				}
				return exit(code)
			})(cmd, args)
		}}
}

// ---- config, secrets, policy

func (a *app) configCmd() *cobra.Command {
	return &cobra.Command{
		Use: "config show|edit|check|FILE", Short: "your delegation config: credentials, env, files", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.run(func(ctx context.Context, m *lease.Manager) error {
				switch args[0] {
				case "show":
					raw, err := m.ConfigShow(ctx)
					if raw == "" && err == nil {
						fmt.Fprintf(os.Stderr, "(no config stored in %s)\n", m.NS)
					}
					fmt.Print(raw)
					return err
				case "edit":
					return m.ConfigEdit(ctx, ask)
				case "check":
					return m.ConfigCheck(ctx)
				}
				b, err := os.ReadFile(args[0])
				if err != nil {
					return err
				}
				return m.ConfigStore(ctx, b)
			})(cmd, args)
		}}
}

func (a *app) secret() *cobra.Command {
	root := &cobra.Command{Use: "secret", Short: "stored secrets, delivered as env vars named in the config"}
	root.AddCommand(
		&cobra.Command{Use: "set NAME", Short: "store a value (from stdin, or prompted)", Args: cobra.ExactArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				return a.run(func(ctx context.Context, m *lease.Manager) error {
					v, err := readSecret(args[0])
					if err != nil {
						return err
					}
					if err := m.SecretSet(ctx, args[0], v); err != nil {
						return err
					}
					fmt.Fprintf(os.Stderr, "stored %s (delivered per your berth config)\n", args[0])
					return nil
				})(cmd, args)
			}},
		&cobra.Command{Use: "delete NAME", Aliases: []string{"rm"}, Short: "remove a stored secret", Args: cobra.ExactArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				return a.run(func(ctx context.Context, m *lease.Manager) error {
					if err := m.SecretDelete(ctx, args[0]); err != nil {
						return err
					}
					fmt.Fprintf(os.Stderr, "deleted %s (running leases keep what they started with)\n", args[0])
					return nil
				})(cmd, args)
			}},
		&cobra.Command{Use: "ls", Aliases: []string{"list"}, Short: "list the names of your stored secrets", Args: cobra.NoArgs,
			RunE: a.run(func(ctx context.Context, m *lease.Manager) error {
				names, err := m.SecretNames(ctx)
				for _, n := range names {
					fmt.Println(n)
				}
				return err
			})},
	)
	return root
}

func (a *app) policy() *cobra.Command {
	root := &cobra.Command{Use: "policy", Short: "admin: limits per principal class and tier"}
	root.AddCommand(
		&cobra.Command{Use: "show", Short: "print the stored policy", Args: cobra.NoArgs, RunE: a.run(func(ctx context.Context, m *lease.Manager) error {
			raw, err := m.PolicyShow(ctx)
			if raw == "" && err == nil {
				fmt.Fprintln(os.Stderr, "(no policy)")
			}
			fmt.Print(raw)
			return err
		})},
		&cobra.Command{Use: "check", Short: "lint the stored policy", Args: cobra.NoArgs, RunE: a.run(func(ctx context.Context, m *lease.Manager) error { return m.PolicyCheck(ctx) })},
		&cobra.Command{Use: "apply FILE", Short: "store a policy (admin)", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
			return a.run(func(ctx context.Context, m *lease.Manager) error {
				b, err := os.ReadFile(args[0])
				if err != nil {
					return err
				}
				return m.PolicyApply(ctx, b)
			})(cmd, args)
		}},
	)
	return root
}

// readSecret takes the value from stdin when it is piped, or asks for it with the echo off.
func readSecret(name string) (string, error) {
	if fi, err := os.Stdin.Stat(); err == nil && fi.Mode()&os.ModeCharDevice == 0 {
		b, err := io.ReadAll(os.Stdin)
		return strings.TrimRight(string(b), "\n"), err
	}
	fmt.Fprintf(os.Stderr, "value for %s: ", name)
	b, err := readPassword()
	fmt.Fprintln(os.Stderr)
	return string(b), err
}
