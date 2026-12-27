package cli

import (
	"context"

	"github.com/spf13/cobra"

	"github.com/Marble-rnd/berth/internal/lease"
)

func (a *app) imageLs() *cobra.Command {
	var all, wide bool
	c := &cobra.Command{Use: "ls [flags]", Short: "list the images you may start", Args: cobra.NoArgs,
		Long: "List the images you may start. DEFAULT TIER is what berth up IMAGE takes; TIERS are the ones the image is vetted for (--tier picks one).\n" +
			"IMAGE is shortened; --wide shows the whole reference. --all also lists the images you may not use, and why."}
	c.Flags().BoolVar(&all, "all", false, "also list the images and tiers you may not use, with the reason")
	c.Flags().BoolVar(&wide, "wide", false, "show the whole image reference")
	c.RunE = a.run(func(ctx context.Context, m *lease.Manager) error { return m.ImageList(ctx, all, wide) })
	return c
}

func (a *app) image() *cobra.Command {
	c := group("image", "list and inspect the images you may start")
	c.AddCommand(a.imageLs(),
		&cobra.Command{Use: "inspect IMAGE", Short: "everything about one image", Args: cobra.ExactArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				return a.run(func(ctx context.Context, m *lease.Manager) error { return m.ImageInspect(ctx, args[0]) })(cmd, args)
			}})
	return c
}

// images is berth image ls, spelled shorter.
func (a *app) images() *cobra.Command {
	c := a.imageLs()
	c.Use = "images [flags]"
	c.Short = "list the images you may start (the same as berth image ls)"
	return c
}

func (a *app) tier() *cobra.Command {
	var all, wide bool
	ls := &cobra.Command{Use: "ls [flags]", Short: "list the tiers you may use", Args: cobra.NoArgs,
		Long: "List the tiers you may use: a tier is a size (CPU and MEMORY per lease) on a platform. An image is vetted for some tiers: berth image ls."}
	ls.Flags().BoolVar(&all, "all", false, "also list the tiers you may not use")
	ls.Flags().BoolVar(&wide, "wide", false, "show where the tier's leases are placed")
	ls.RunE = a.run(func(ctx context.Context, m *lease.Manager) error { return m.TierList(ctx, all, wide) })
	c := group("tier", "list and inspect the tiers: size and platform")
	c.AddCommand(ls,
		&cobra.Command{Use: "inspect TIER", Short: "everything about one tier", Args: cobra.ExactArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				return a.run(func(ctx context.Context, m *lease.Manager) error { return m.TierInspect(ctx, args[0]) })(cmd, args)
			}})
	return c
}

func (a *app) tool() *cobra.Command {
	c := group("tool", "list and inspect the tools a lease can have: git, curl, nvm, uv and more")
	c.AddCommand(&cobra.Command{Use: "ls", Short: "list the tools and which of them you get", Args: cobra.NoArgs,
		Long: "List the tools of the toolbox: what each is, its version, whether a lease gets it by default, and whether your class may ask for it.\n" +
			"Choose them when you start a lease: berth up IMAGE --tools all | none | git,uv | +gh,-nvm.",
		RunE: a.run(func(ctx context.Context, m *lease.Manager) error { return m.ToolList(ctx) })},
		&cobra.Command{Use: "inspect TOOL", Short: "everything about one tool", Args: cobra.ExactArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				return a.run(func(ctx context.Context, m *lease.Manager) error { return m.ToolInspect(ctx, args[0]) })(cmd, args)
			}})
	return c
}

func (a *app) info() *cobra.Command {
	var profile string
	var static bool
	c := &cobra.Command{Use: "info [flags]", Short: "what applies to you: your class, sudo, when a lease ends, which credentials it gets", Args: cobra.NoArgs,
		Long: "Show what applies to you: your class, whether sudo is allowed, when a lease ends, which AWS credentials a lease would get (never the values), and " +
			"where the policy comes from. What you may start: berth image ls and berth tier ls."}
	c.Flags().StringVar(&profile, "aws-profile", "", "check this AWS profile (else $AWS_PROFILE)")
	c.Flags().BoolVar(&static, "allow-static", false, "accept long-lived static AWS keys")
	c.RunE = a.run(func(ctx context.Context, m *lease.Manager) error { return m.Info(ctx, profile, static) })
	return c
}
