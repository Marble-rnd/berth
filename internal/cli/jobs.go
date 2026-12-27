package cli

import (
	"context"
	"fmt"
	"os"
	"strconv"

	"github.com/spf13/cobra"

	"github.com/Marble-rnd/berth/internal/lease"
)

// jobArg is the job a command works on: the number given, or the lease's latest job when none is.
func jobArg(args []string) (string, error) {
	if len(args) < 2 {
		return lease.JobLatest, nil
	}
	if _, err := strconv.Atoi(args[1]); err != nil {
		return "", fmt.Errorf("JOB must be a number (berth top %s lists them), got '%s'", args[0], args[1])
	}
	return args[1], nil
}

func envInt(k string, def int) int {
	if n, err := strconv.Atoi(os.Getenv(k)); err == nil {
		return n
	}
	return def
}

func (a *app) top() *cobra.Command {
	return &cobra.Command{Use: "top LEASE", Short: "list the jobs of a lease and how many shells are open", Args: cobra.ExactArgs(1),
		Long: "List the jobs started with berth exec -d or berth run -d in a lease: number, status, age and command. A job ends with its command; the lease is held for it.",
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.run(func(ctx context.Context, m *lease.Manager) error { return m.Top(ctx, args[0]) })(cmd, args)
		}}
}

func (a *app) logs() *cobra.Command {
	var follow bool
	var tail int
	c := &cobra.Command{Use: "logs [flags] LEASE [JOB]", Short: "a job's output; with -f, follow it", Args: cobra.RangeArgs(1, 2),
		Long: "Print the output of a job of a lease: JOB is the number berth exec -d printed (default: the latest job). With -f it follows the output until the job ends and exits with the job's exit code."}
	c.Flags().BoolVarP(&follow, "follow", "f", false, "follow the output until the job ends")
	c.Flags().IntVar(&tail, "tail", 0, "show only the last N lines (default: all)")
	c.RunE = func(cmd *cobra.Command, args []string) error {
		job, err := jobArg(args)
		if err != nil {
			return err
		}
		return a.run(func(ctx context.Context, m *lease.Manager) error {
			code, err := m.Logs(ctx, args[0], job, follow, tail)
			if err != nil {
				return err
			}
			return exit(code)
		})(cmd, args)
	}
	return c
}

func (a *app) waitJob() *cobra.Command {
	return &cobra.Command{Use: "wait LEASE [JOB]", Short: "block until a job ends, then exit with its exit code", Args: cobra.RangeArgs(1, 2),
		Long: "Wait for a job of a lease to end and exit with its exit code. JOB is the number berth exec -d printed (default: the latest job).",
		RunE: func(cmd *cobra.Command, args []string) error {
			job, err := jobArg(args)
			if err != nil {
				return err
			}
			return a.run(func(ctx context.Context, m *lease.Manager) error {
				code, err := m.WaitJob(ctx, args[0], job)
				if err != nil {
					return err
				}
				return exit(code)
			})(cmd, args)
		}}
}

func (a *app) killJob() *cobra.Command {
	return &cobra.Command{Use: "kill LEASE [JOB]", Short: "stop a job", Args: cobra.RangeArgs(1, 2),
		Long: "Stop a job of a lease. JOB is the number berth exec -d printed (default: the latest job).",
		RunE: func(cmd *cobra.Command, args []string) error {
			job, err := jobArg(args)
			if err != nil {
				return err
			}
			return a.run(func(ctx context.Context, m *lease.Manager) error {
				code, err := m.KillJob(ctx, args[0], job)
				if err != nil {
					return err
				}
				return exit(code)
			})(cmd, args)
		}}
}
