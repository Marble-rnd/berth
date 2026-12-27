package cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/Marble-rnd/berth/internal/lease"
)

func (a *app) configCmd() *cobra.Command {
	return &cobra.Command{
		Use: "config show|edit|check|FILE", Short: "your delegation config: what a lease receives (AWS, env, files)", Args: cobra.ExactArgs(1),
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
	root := group("secret", "stored secrets, delivered as env vars named in your config")
	root.AddCommand(
		&cobra.Command{Use: "create NAME", Short: "store a value (from stdin, or prompted)", Args: cobra.ExactArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				return a.run(func(ctx context.Context, m *lease.Manager) error {
					v, err := readSecret(args[0])
					if err != nil {
						return err
					}
					if err := m.SecretCreate(ctx, args[0], v); err != nil {
						return err
					}
					fmt.Fprintf(os.Stderr, "stored %s (delivered per your berth config)\n", args[0])
					return nil
				})(cmd, args)
			}},
		&cobra.Command{Use: "rm NAME", Short: "remove a stored secret", Args: cobra.ExactArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				return a.run(func(ctx context.Context, m *lease.Manager) error {
					if err := m.SecretRemove(ctx, args[0]); err != nil {
						return err
					}
					fmt.Fprintf(os.Stderr, "deleted %s (running leases keep what they started with)\n", args[0])
					return nil
				})(cmd, args)
			}},
		&cobra.Command{Use: "ls", Short: "list the names of your stored secrets", Args: cobra.NoArgs,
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

func (a *app) admin() *cobra.Command {
	policy := group("policy", "the policy: images, tiers and limits per class")
	policy.AddCommand(
		&cobra.Command{Use: "show", Short: "print the stored policy", Args: cobra.NoArgs, RunE: a.run(func(ctx context.Context, m *lease.Manager) error {
			raw, err := m.PolicyShow(ctx)
			if raw == "" && err == nil {
				fmt.Fprintln(os.Stderr, "(no policy)")
			}
			fmt.Print(raw)
			return err
		})},
		&cobra.Command{Use: "check", Short: "lint the stored policy", Args: cobra.NoArgs, RunE: a.run(func(ctx context.Context, m *lease.Manager) error { return m.PolicyCheck(ctx) })},
		&cobra.Command{Use: "apply FILE", Short: "store a policy", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
			return a.run(func(ctx context.Context, m *lease.Manager) error {
				b, err := os.ReadFile(args[0])
				if err != nil {
					return err
				}
				return m.PolicyApply(ctx, b)
			})(cmd, args)
		}},
	)
	root := group("admin", "for the cluster's admin: the policy")
	root.AddCommand(policy)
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
