package cli

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/Marble-rnd/berth/internal/kube"
	"github.com/Marble-rnd/berth/internal/provisioner"
)

// provisioner is the one command that is not for a person: it runs in the cluster (the Helm chart deploys it) with its own service account.
func (a *app) provisioner() *cobra.Command {
	var role string
	var resync time.Duration
	c := &cobra.Command{
		Use:   "provisioner",
		Short: "run in the cluster: set up the namespaces people create for themselves (used by the Helm chart)",
		Args:  cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			kc, err := kube.New(a.contextName)
			if err != nil {
				return err
			}
			ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			p := &provisioner.Provisioner{CS: kc.CS, UserRole: role, Logf: func(f string, v ...any) { fmt.Fprintf(os.Stderr, f+"\n", v...) }}
			return p.Run(ctx, resync)
		},
	}
	c.Flags().StringVar(&role, "user-role", provisioner.DefaultUserRole, "ClusterRole to bind in each namespace")
	c.Flags().DurationVar(&resync, "resync", 10*time.Minute, "how often every namespace is checked again (repairs deleted bindings)")
	return c
}
