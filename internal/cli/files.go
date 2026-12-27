package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"

	"github.com/spf13/cobra"

	"github.com/Marble-rnd/berth/internal/kube"
	"github.com/Marble-rnd/berth/internal/lease"
)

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
			probed := map[string]bool{}
			for _, arg := range args {
				if !strings.HasPrefix(arg, "-") && remote.MatchString(arg) {
					name, path, _ := strings.Cut(arg, ":")
					l, err := m.Pick(ctx, name)
					if err != nil {
						return err
					}
					arg = l + ":" + path
					if !probed[l] {
						probed[l] = true
						// rsync runs on both sides; a stock image often has none, and its own message ("rsync: not found", "connection unexpectedly closed") says little
						code, err := m.KC.Exec(ctx, kube.ExecOptions{Namespace: m.NS, Pod: l, Container: lease.Container,
							Command: []string{"/opt/berth/berth-session", "sh", "-c", "command -v rsync >/dev/null"}, Stdout: io.Discard, Stderr: io.Discard})
						if err == nil && code != 0 {
							return fmt.Errorf("rsync is not installed in lease %s (its image does not have it, and it was started without the rsync tool).\n"+
								"  berth cp DIR %s:PATH   copies without it (always recursive)\n"+
								"  berth up IMAGE --tools +rsync   starts a lease that has it (berth tool ls shows what your cluster offers)\n"+
								"  or, in this lease: start it with --sudo and run: berth exec %s sudo apt-get install -y rsync   (apk add rsync on alpine)", l, l, l)
						}
					}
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
