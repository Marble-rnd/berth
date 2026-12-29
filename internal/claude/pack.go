package claude

import (
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/Marble-rnd/berth/internal/tarx"
)

// DefaultConfigNames are the top-level names under ~/.claude that a lease gets by default: your settings, instructions, skills, agents, commands, rules,
// keybindings, status line scripts and plugins. Not the sessions (those move with --claude on their own), not history, caches, daemon state or downloads.
func DefaultConfigNames() []string {
	return []string{"settings.json", "CLAUDE.md", "skills", "agents", "commands", "rules", "keybindings.json", "statusline*.sh", "plugins"}
}

// neverConfig are names the config list may not name: the login has its own setting (claude.credentials) and the sessions their own step.
var neverConfig = map[string]string{
	".credentials.json": "the login is copied by claude: {credentials: true}",
	"projects":          "sessions are copied by --claude on their own (and only for the project folder)",
}

// CheckConfigName says why a name in `claude: {config: [...]}` is not acceptable, or "".
func CheckConfigName(n string) string {
	switch {
	case strings.TrimSpace(n) == "":
		return "is empty"
	case strings.ContainsAny(n, `/\`) || n == "." || n == "..":
		return "must be a name directly under ~/.claude, with no path"
	}
	if why, bad := neverConfig[n]; bad {
		return why
	}
	return ""
}

// PackOptions say what to take from the laptop's ~/.claude.
type PackOptions struct {
	ClaudeHome string   // ~/.claude on the laptop
	LocalHome  string   // the laptop's home: /home/vladsp
	LeaseHome  string   // the lease's home: /home/runner
	Names      []string // names or globs under ClaudeHome; DefaultConfigNames when empty
}

// pluginExcludes are parts of ~/.claude/plugins a lease does not need: git metadata of the marketplace clones (large, and nothing reads it) and the
// catalog caches (several MB, fetched again by Claude Code).
var pluginExcludes = []string{".git", "plugin-catalog-cache.json", "plugin-directory-cache*.json"}

// ConfigItems builds the archive items for the config pack: every match of Names under ClaudeHome, with the laptop's home path rewritten for the lease in
// the JSON files that hold it (settings.json, installed_plugins.json, known_marketplaces.json, any other JSON under 1 MiB). The rewriting happens here, on
// the laptop, so the lease only unpacks.
func ConfigItems(o PackOptions) ([]tarx.Item, error) {
	names := o.Names
	if len(names) == 0 {
		names = DefaultConfigNames()
	}
	var matches []string
	seen := map[string]bool{}
	for _, n := range names {
		if why := CheckConfigName(n); why != "" {
			return nil, fmt.Errorf("claude config %q: %s", n, why)
		}
		ms, err := filepath.Glob(filepath.Join(o.ClaudeHome, n))
		if err != nil {
			return nil, fmt.Errorf("claude config %q: %v", n, err)
		}
		sort.Strings(ms)
		for _, m := range ms {
			if !seen[m] {
				seen[m] = true
				matches = append(matches, m)
			}
		}
	}
	var items []tarx.Item
	for _, m := range matches {
		base := filepath.Base(m)
		real, err := filepath.EvalSymlinks(m) // a skills folder that is a link to a repo elsewhere is the repo's content in the lease
		if err != nil {
			continue
		}
		st, err := os.Stat(real)
		if err != nil {
			continue
		}
		var excl []string
		if base == "plugins" {
			excl = append(excl, pluginExcludes...)
		} else {
			excl = append(excl, ".git")
		}
		excl = append(excl, ".DS_Store")
		it := tarx.Item{Name: base, Src: real, Exclude: excl}
		if st.IsDir() {
			repl, err := rewriteTree(real, excl, o.LocalHome, o.LeaseHome)
			if err != nil {
				return nil, err
			}
			it.Replace = repl
			items = append(items, it)
			items = append(items, linkedChildren(real, base, excl, o)...)
			continue
		}
		if strings.HasSuffix(base, ".json") {
			if b, err := os.ReadFile(real); err == nil && st.Size() <= maxRewrite {
				if nb, n, err := RewriteHome(b, o.LocalHome, o.LeaseHome); err == nil && n > 0 {
					it.Replace = map[string][]byte{"": nb}
				}
			}
		}
		items = append(items, it)
	}
	return items, nil
}

// maxRewrite is the largest JSON file looked at for the laptop's home path: configuration files, not data.
const maxRewrite = 1 << 20

// rewriteTree finds the small JSON files below dir that contain the laptop's home path and returns their rewritten content by relative path.
func rewriteTree(dir string, excl []string, local, lease string) (map[string][]byte, error) {
	var repl map[string][]byte
	skip := map[string]bool{}
	for _, e := range excl {
		skip[e] = true
	}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if os.IsPermission(err) {
				if d != nil && d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			return err
		}
		if d.IsDir() {
			if p != dir && skip[d.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() || !strings.HasSuffix(d.Name(), ".json") {
			return nil
		}
		if ok, _ := path.Match("plugin-directory-cache*.json", d.Name()); ok && filepath.Base(dir) == "plugins" {
			return nil
		}
		info, err := d.Info()
		if err != nil || info.Size() > maxRewrite {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return nil
		}
		nb, n, err := RewriteHome(b, local, lease)
		if err != nil || n == 0 {
			return nil // not JSON, or nothing to change
		}
		rel, _ := filepath.Rel(dir, p)
		if repl == nil {
			repl = map[string][]byte{}
		}
		repl[filepath.ToSlash(rel)] = nb
		return nil
	})
	return repl, err
}

// linkedChildren handles the one case worth the trouble: a direct child of a config folder (a skill, an agent) that is a symlink. Walking does not follow
// links, and a link to /home/vladsp/code/my-skill would dangle in the lease, so the target's content is sent under the child's name.
func linkedChildren(dir, base string, excl []string, o PackOptions) []tarx.Item {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []tarx.Item
	for _, e := range ents {
		if e.Type()&fs.ModeSymlink == 0 {
			continue
		}
		p := filepath.Join(dir, e.Name())
		real, err := filepath.EvalSymlinks(p)
		if err != nil {
			continue
		}
		st, err := os.Stat(real)
		if err != nil || !(st.IsDir() || st.Mode().IsRegular()) {
			continue
		}
		it := tarx.Item{Name: base + "/" + e.Name(), Src: real, Exclude: excl}
		if st.IsDir() {
			it.Replace, _ = rewriteTree(real, excl, o.LocalHome, o.LeaseHome)
		}
		out = append(out, it)
	}
	return out
}
