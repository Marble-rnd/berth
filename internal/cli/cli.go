// Package cli is berth's command line: the commands, their flags, and how exit codes pass through.
package cli

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/signal"
	"os/user"
	"regexp"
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

// checkContext decides whether berth may act on a cluster. A cluster you named (--context, or BERTH_CONTEXT) is always fine: that is a choice. With
// none named, the current context of your kubeconfig is used only when it is a kind cluster. Any other cluster that is only the current context is
// refused, because it is easy to be in the wrong one (staging, production) and `berth up` creates a namespace and a pod.
// contextRefusal is the refusal to act on a cluster nobody named: the kubeconfig's current context is not a kind cluster. Commands that only need local state
// (berth git plan) catch it and go on without a cluster.
type contextRefusal struct{ msg string }

func (e *contextRefusal) Error() string { return e.msg }

func checkContext(ctx string, explicit bool) error {
	if ctx == "" || strings.HasPrefix(ctx, "kind-") || explicit {
		return nil
	}
	return &contextRefusal{fmt.Sprintf("your current kubectl context is '%s', which is not a kind cluster. Name the cluster you mean with --context '%s' (or -c), or set BERTH_CONTEXT='%s'", ctx, ctx, ctx)}
}

// manager connects to the cluster.
func (a *app) manager() (*lease.Manager, error) {
	name := a.contextName
	if name == "" {
		name = os.Getenv("BERTH_CONTEXT")
	}
	kc, err := kube.New(name)
	if err != nil {
		return nil, err
	}
	// with no name given the context in use is the kubeconfig's current one, known only after connecting; nothing is changed before this check
	if err := checkContext(kc.Context, name != ""); err != nil {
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

// ask puts a question that a bare Enter answers yes.
func ask(prompt string) bool {
	fmt.Fprint(os.Stderr, prompt)
	line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	line = strings.ToLower(strings.TrimSpace(line))
	return line == "" || line == "y" || line == "yes"
}

// confirm puts a question for something that cannot be undone: only an explicit yes counts, and no answer is a no.
func confirm(prompt string) bool {
	fmt.Fprint(os.Stderr, prompt)
	line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	line = strings.ToLower(strings.TrimSpace(line))
	return line == "y" || line == "yes"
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

const (
	groupLeases   = "leases"
	groupJobs     = "jobs"
	groupFiles    = "files"
	groupInspect  = "inspect"
	groupSettings = "settings"
	groupAdmin    = "admin"
)

func Root() *cobra.Command {
	a := &app{}
	root := &cobra.Command{
		Use:           "berth",
		Short:         "lease a throwaway pod with its own Docker on Kubernetes, and work in it",
		Long:          "berth leases a throwaway pod with its own Docker on Kubernetes. Start one with `berth up IMAGE`, work in it with `berth exec LEASE`, end it with `berth down LEASE`.",
		SilenceUsage:  true,
		SilenceErrors: true,
		Version:       Version,
	}
	root.PersistentFlags().StringVarP(&a.contextName, "context", "c", "", "kubeconfig context to use (default: BERTH_CONTEXT, or the current context if it is a kind cluster)")
	root.AddGroup(
		&cobra.Group{ID: groupLeases, Title: "Leases:"},
		&cobra.Group{ID: groupJobs, Title: "Commands that outlive your shell:"},
		&cobra.Group{ID: groupFiles, Title: "Files:"},
		&cobra.Group{ID: groupInspect, Title: "What you can use:"},
		&cobra.Group{ID: groupSettings, Title: "Your settings:"},
		&cobra.Group{ID: groupAdmin, Title: "Admin:"},
	)
	add := func(group string, cmds ...*cobra.Command) {
		for _, c := range cmds {
			c.GroupID = group
			root.AddCommand(c)
		}
	}
	add(groupLeases, a.up(), a.runCmd(), a.execCmd(), a.claudeCmd(), a.gitCmd(), a.ps(), a.down(), a.refresh())
	add(groupJobs, a.top(), a.logs(), a.waitJob(), a.killJob())
	add(groupFiles, a.cp(), a.rsync(), a.sync())
	add(groupInspect, a.image(), a.images(), a.tier(), a.tool(), a.info())
	add(groupSettings, a.configCmd(), a.secret())
	add(groupAdmin, a.admin())
	root.AddCommand(a.rsh(), a.provisioner(), a.versionCmd())
	return root
}

// group makes a command that only holds subcommands. Run with an argument it is not, it says so the way cobra does for the root, instead of
// printing help.
func group(use, short string) *cobra.Command {
	return &cobra.Command{
		Use: use, Short: short,
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) > 0 {
				return fmt.Errorf("unknown command %q for %q", args[0], cmd.CommandPath())
			}
			return cmd.Help()
		},
	}
}

func (a *app) versionCmd() *cobra.Command {
	return &cobra.Command{Use: "version", Short: "print berth's version", Args: cobra.NoArgs,
		Run: func(cmd *cobra.Command, _ []string) { fmt.Fprintln(cmd.OutOrStdout(), "berth", Version) }}
}

// removed names the commands of the old command line and what replaced them, so that a person who types one is told, not just refused.
var removed = map[string]string{
	"shell":         "berth exec LEASE opens a shell in a lease",
	"ls":            "berth ps lists your leases",
	"rm":            "berth down LEASE ends a lease (berth down -v also deletes your home)",
	"limits":        "berth info shows your class and when a lease ends; berth image ls and berth tier ls show what you can start",
	"aws":           "berth info shows which AWS credentials a lease would get",
	"jobs":          "berth top LEASE lists the jobs of a lease",
	"policy":        "berth admin policy show|check|apply",
	"secret set":    "berth secret create NAME",
	"secret list":   "berth secret ls",
	"secret delete": "berth secret rm NAME",
}

var unknownCmd = regexp.MustCompile(`^unknown command "([^"]+)" for "berth( [a-z]+)?"`)

// Hint is a line to print after an error: for a command of the old command line, what to use now.
func Hint(err error) string {
	m := unknownCmd.FindStringSubmatch(err.Error())
	if m == nil {
		return ""
	}
	key := m[1]
	if p := strings.TrimSpace(m[2]); p != "" {
		key = p + " " + m[1]
	}
	if h, ok := removed[key]; ok {
		return "berth " + key + " was removed: " + h
	}
	return ""
}

func first(a []string) string {
	if len(a) > 0 {
		return a[0]
	}
	return ""
}
