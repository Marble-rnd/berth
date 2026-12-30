package lease

import (
	"fmt"
	"io"
	"os"
	"sort"
	"strings"

	"github.com/Marble-rnd/berth/internal/config"
	"github.com/Marble-rnd/berth/internal/tarx"
)

// PlanOptions select what berth sync --dry-run shows.
type PlanOptions struct {
	Only   string // only the entry whose dst is this ("" = all)
	Filter bool   // keep only the entries that apply to a lease of this Mode and Tier
	Mode   string
	Tier   string
	List   bool // every file, not only the summary
}

// PrintSyncPlan says, for each sync: entry, what a copy would send, without copying anything: how many files and bytes (and about how much after gzip), what the
// cap says, what .berthignore changed, the biggest parts, and with List every file. It is how a person finds what to put in .berthignore. It returns false when
// there was no entry to show.
func (m *Manager) PrintSyncPlan(w io.Writer, d *config.Delegation, o PlanOptions) bool {
	shown := false
	for _, e := range d.Sync {
		if o.Filter && !e.SyncApplies(o.Mode, o.Tier) {
			continue
		}
		dst, derr := config.SyncDst(e.Dst)
		if o.Only != "" && o.Only != e.Dst && (derr != nil || "~/"+strings.TrimPrefix(o.Only, "~/") != dst) {
			continue
		}
		shown = true
		fmt.Fprintf(w, "sync %s -> %s\n", e.Src, e.Dst)
		if derr != nil {
			fmt.Fprintf(w, "  skipped: %s\n", derr)
			continue
		}
		src := expandHome(e.Src)
		st, err := os.Stat(src)
		if err != nil {
			fmt.Fprintf(w, "  %s does not exist: nothing would be sent\n", e.Src)
			continue
		}
		limit, lerr := e.MaxBytes()
		if lerr != nil {
			limit = config.DefaultSyncMax
		}
		var item tarx.Item
		var sel *tarx.FileSet
		if st.IsDir() {
			item = tarx.Item{Src: src, Exclude: e.Exclude}
			if e.Gitignore {
				if s, err := tarx.ProjectFiles(src); err == nil && s.OK() {
					sel = s
					item.Files = s.Files
				}
			}
		} else {
			item = tarx.Item{Name: "file", Src: src}
		}
		entries, err := tarx.ListEntries([]tarx.Item{item})
		if err != nil {
			fmt.Fprintf(w, "  %v\n", err)
			continue
		}
		var files int
		var raw int64
		top := map[string]int64{}
		back := map[string]bool{}
		if sel != nil {
			for _, r := range sel.Reincluded {
				back[r] = true
			}
		}
		backTop := map[string]bool{}
		for _, en := range entries {
			if !en.Regular {
				continue
			}
			files++
			raw += en.Size
			key := bucket(en.Name)
			top[key] += en.Size
			if back[en.Name] {
				backTop[key] = true
			}
		}
		est := tarx.EstimateGzip(entries)
		line := fmt.Sprintf("  %d file%s, %s", files, plural(files), config.FormatSize(raw))
		if raw > 0 && est > 0 && est*100 < raw*95 {
			line += fmt.Sprintf(" (about %s after gzip)", config.FormatSize(est))
		}
		if raw > limit {
			line += fmt.Sprintf("; over the %s cap: the entry would be SKIPPED (add excludes or .berthignore rules, or raise max:)", config.FormatSize(limit))
		} else {
			line += fmt.Sprintf("; cap %s: fits", config.FormatSize(limit))
		}
		fmt.Fprintln(w, line)
		switch {
		case sel != nil && sel.Git && sel.Berth:
			fmt.Fprintf(w, "  .gitignore and .berthignore applied: .berthignore left out %d file%s and brought back %d\n", sel.Excluded, plural(sel.Excluded), len(sel.Reincluded))
		case sel != nil && sel.Berth:
			fmt.Fprintf(w, "  .berthignore applied (this folder is not in a git repository): it left out %d file%s and brought back %d\n", sel.Excluded, plural(sel.Excluded), len(sel.Reincluded))
		case sel != nil:
			fmt.Fprintln(w, "  .gitignore applied; no .berthignore here (create one next to it to leave more out)")
		case e.Gitignore:
			fmt.Fprintln(w, "  gitignore: true, but this is not a git repository and has no .berthignore: every file counts")
		}
		type kv struct {
			k string
			n int64
		}
		var parts []kv
		for k, n := range top {
			parts = append(parts, kv{k, n})
		}
		sort.Slice(parts, func(i, j int) bool {
			if parts[i].n != parts[j].n {
				return parts[i].n > parts[j].n
			}
			return parts[i].k < parts[j].k
		})
		if len(parts) > 0 {
			fmt.Fprintln(w, "  largest:")
			for i, p := range parts {
				if i == 10 {
					break
				}
				mark := ""
				if backTop[p.k] {
					mark = "   (has files brought back by .berthignore)"
				}
				fmt.Fprintf(w, "    %-40s %9s%s\n", p.k, config.FormatSize(p.n), mark)
			}
		}
		if sel != nil && len(sel.Reincluded) > 0 {
			shownBack := sel.Reincluded
			more := 0
			if len(shownBack) > 10 {
				shownBack, more = shownBack[:10], len(shownBack)-10
			}
			var tagged []string
			for _, r := range shownBack {
				if tarx.LooksSecret(r) {
					r += " [looks like a secret]"
				}
				tagged = append(tagged, r)
			}
			extra := ""
			if more > 0 {
				extra = fmt.Sprintf(" (and %d more)", more)
			}
			fmt.Fprintf(w, "  brought back by .berthignore: %s%s\n", strings.Join(tagged, ", "), extra)
		}
		if o.List {
			fmt.Fprintln(w, "  files:")
			for _, en := range entries {
				if !en.Regular {
					continue
				}
				mark := ""
				if back[en.Name] {
					mark = "  (brought back by .berthignore)"
				}
				fmt.Fprintf(w, "    %9s  %s%s\n", config.FormatSize(en.Size), en.Name, mark)
			}
		}
	}
	return shown
}

// bucket is the part of a path a "largest" line is about: the first two folders (or the first and the file name).
func bucket(name string) string {
	parts := strings.Split(name, "/")
	if len(parts) <= 2 {
		return name
	}
	return parts[0] + "/" + parts[1] + "/"
}
