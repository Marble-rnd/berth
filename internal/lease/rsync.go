package lease

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"

	"github.com/Marble-rnd/berth/internal/config"
	"github.com/Marble-rnd/berth/internal/tarx"
)

// RsyncHook makes rsync copy a folder when this machine and the lease both have it; nil when this machine has none. It sends only what changed and compresses
// what it sends (-z). With existingOnly (the copy a lease starts with) it takes an entry only when the destination folder is already there, that is on a lease with
// a persistent home that was synced before: a first copy is a tar stream, which can use several connections, and an update is rsync's job.
func (m *Manager) RsyncHook(existingOnly bool) SyncHook {
	rs, err := exec.LookPath("rsync")
	if err != nil {
		return nil
	}
	self, err := os.Executable()
	if err != nil {
		return nil
	}
	return func(ctx context.Context, name string, e config.SyncEntry, src, dst string) (bool, error) {
		if existingOnly {
			if _, err := m.execSetup(ctx, name, `case $1 in "~/"*) d=$HOME/${1#"~/"} ;; *) d=$1 ;; esac; [ -d "$d" ] && echo yes`, dst); err != nil {
				return false, nil // not there yet (or not readable): the tar copy makes it
			}
		}
		if !m.LeaseHas(ctx, name, "rsync") {
			return false, nil
		}
		if err := m.MkdirAll(ctx, name, dst); err != nil {
			return true, err
		}
		args := []string{"-az", "--stats", "-e", self + " rsh"}
		for _, x := range e.Exclude {
			args = append(args, "--exclude="+x)
		}
		useList := false
		if e.Gitignore {
			// only the files git and .berthignore leave in: rsync reads the list (NUL separated) from a file; a list limits what --delete may see, so delete is off
			if sel, gerr := tarx.ProjectFiles(src); gerr == nil && sel.OK() {
				f, ferr := os.CreateTemp("", "berth-files-*")
				if ferr != nil {
					return true, ferr
				}
				defer os.Remove(f.Name())
				for _, p := range sel.Files {
					f.WriteString(p)
					f.Write([]byte{0})
				}
				f.Close()
				args = append(args, "-r", "--files-from="+f.Name(), "--from0") // -a does not imply -r with a list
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
		files, size := ParseRsyncStats(out.String())
		fmt.Fprintf(m.Err, "sync: %s -> %s (rsync: %d changed file%s, %s sent)\n", e.Src, e.Dst, files, map[bool]string{true: "", false: "s"}[files == 1], config.FormatSize(size))
		return true, nil
	}
}

var (
	statsFiles = regexp.MustCompile(`(?m)^Number of regular files transferred: ([\d,]+)`)
	statsBytes = regexp.MustCompile(`(?m)^Total transferred file size: ([\d,]+)`)
)

// ParseRsyncStats reads the two numbers of rsync's --stats that say what changed: the files transferred and their size in bytes.
func ParseRsyncStats(out string) (files int, bytes int64) {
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

// reportSelection says in one line what .berthignore did to a folder's file list, and warns about files it brought back that look like secrets.
func (m *Manager) reportSelection(label string, sel *tarx.FileSet) {
	if !sel.Berth {
		return
	}
	if sel.Excluded > 0 || len(sel.Reincluded) > 0 {
		m.logf("%s: .berthignore left out %d file%s and brought back %d that git ignores", label, sel.Excluded, plural(sel.Excluded), len(sel.Reincluded))
	}
	if names, total := sel.SecretLooking(5); total > 0 {
		more := ""
		if total > len(names) {
			more = fmt.Sprintf(" (and %d more)", total-len(names))
		}
		m.logf("%s: .berthignore brings back files that look like secrets: %s%s; they go to your lease", label, strings.Join(names, ", "), more)
	}
}
