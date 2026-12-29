package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/Marble-rnd/berth/internal/config"
	"github.com/Marble-rnd/berth/internal/lease"
	"github.com/Marble-rnd/berth/internal/tarx"
)

// sync copies the config's sync: folders into a running lease again. A lease that has just started already has them; this is for the changes since.
func (a *app) sync() *cobra.Command {
	var only string
	var tarOnly bool
	c := &cobra.Command{
		Use: "sync [flags] [LEASE]", Short: "copy the folders your config syncs into a running lease again", Args: cobra.MaximumNArgs(1),
		Long: "Copy the folders your config lists under sync: into a running lease again, for what changed on your machine since it started (berth up already copies them " +
			"when a lease starts). With rsync on both sides only the changes go over; otherwise the folder is copied again with tar. Nothing is removed in the lease " +
			"unless the entry says delete: true and rsync does the copy. With no LEASE, the only running lease.",
	}
	c.Flags().StringVar(&only, "only", "", "sync only the entry with this dst (for example .claude)")
	c.Flags().BoolVar(&tarOnly, "tar", false, "copy everything again with tar, without rsync")
	c.RunE = func(cmd *cobra.Command, args []string) error {
		return a.run(func(ctx context.Context, m *lease.Manager) error {
			name, err := m.Pick(ctx, first(args))
			if err != nil {
				return err
			}
			mode, tier, err := m.LeaseKind(ctx, name)
			if err != nil {
				return err
			}
			d, _, err := m.Delegation(ctx)
			if err != nil {
				return err
			}
			if len(d.Sync) == 0 {
				return errors.New("your config has no sync: entries (berth config edit; see docs/config.md)")
			}
			var hook lease.SyncHook
			if !tarOnly {
				hook = rsyncHook(m)
			}
			problems := m.SyncEntries(ctx, name, d, mode, tier, lease.SyncOptions{Only: only, Hook: hook})
			for _, p := range problems {
				fmt.Fprintln(m.Err, p)
			}
			if len(problems) > 0 {
				return exit(1)
			}
			return nil
		})(cmd, args)
	}
	return c
}

// rsyncHook makes rsync copy a folder when this machine and the lease both have it; nil when this machine has none.
func rsyncHook(m *lease.Manager) lease.SyncHook {
	rs, err := exec.LookPath("rsync")
	if err != nil {
		return nil
	}
	self, err := os.Executable()
	if err != nil {
		return nil
	}
	return func(ctx context.Context, name string, e config.SyncEntry, src, dst string) (bool, error) {
		if !m.LeaseHas(ctx, name, "rsync") {
			return false, nil
		}
		if err := m.MkdirAll(ctx, name, dst); err != nil {
			return true, err
		}
		args := []string{"-a", "--stats", "-e", self + " rsh"}
		for _, x := range e.Exclude {
			args = append(args, "--exclude="+x)
		}
		useList := false
		if e.Gitignore {
			// only the files git does not ignore: rsync reads the list (NUL separated) from a file; a list limits what --delete may see, so delete is off
			if gf, ok, gerr := tarx.GitFiles(src); gerr == nil && ok {
				f, ferr := os.CreateTemp("", "berth-files-*")
				if ferr != nil {
					return true, ferr
				}
				defer os.Remove(f.Name())
				for _, p := range gf {
					f.WriteString(p)
					f.Write([]byte{0})
				}
				f.Close()
				args = append(args, "--files-from="+f.Name(), "--from0")
				useList = true
			}
		}
		if e.Delete && !useList {
			args = append(args, "--delete")
		} else if e.Delete {
			fmt.Fprintf(m.Err, "sync: %s: delete: does not apply with gitignore: nothing was removed\n", e.Src)
		}
		args = append(args, strings.TrimRight(src, "/")+"/", name+":"+strings.TrimPrefix(dst, "~/")+"/")
		c := exec.CommandContext(ctx, rs, args...)
		var out bytes.Buffer
		c.Stdout, c.Stderr = &out, m.Err
		c.Env = append(os.Environ(), "BERTH_CONTEXT="+m.KC.Context, "BERTH_USER="+m.Who)
		if err := c.Run(); err != nil {
			return true, fmt.Errorf("rsync: %w", err)
		}
		files, size := parseRsyncStats(out.String())
		fmt.Fprintf(m.Err, "sync: %s -> %s (rsync: %d changed file%s, %s sent)\n", e.Src, e.Dst, files, map[bool]string{true: "", false: "s"}[files == 1], config.FormatSize(size))
		return true, nil
	}
}

var (
	statsFiles = regexp.MustCompile(`(?m)^Number of regular files transferred: ([\d,]+)`)
	statsBytes = regexp.MustCompile(`(?m)^Total transferred file size: ([\d,]+)`)
)

// parseRsyncStats reads the two numbers of rsync's --stats that say what changed: the files transferred and their size in bytes.
func parseRsyncStats(out string) (files int, bytes int64) {
	num := func(re *regexp.Regexp) int64 {
		m := re.FindStringSubmatch(out)
		if m == nil {
			return 0
		}
		n, _ := strconv.ParseInt(strings.ReplaceAll(m[1], ",", ""), 10, 64)
		return n
	}
	return int(num(statsFiles)), num(statsBytes)
}
