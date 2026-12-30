package config

import (
	"fmt"
	"sort"
	"strings"
)

// ToolDef is one tool of the toolbox (docs/toolbox.md): a directory in the berth-toolbox image that a lease can have mounted at /opt/berth-tools/NAME.
// The catalogue below is what the client knows; the image holds the same names (toolbox/versions.env has the versions, and a test keeps them equal).
type ToolDef struct {
	Name        string
	Description string
	Version     string   // what is in the image this release of berth goes with
	Requires    []string // tools this one needs to be useful: they are added with it
}

// Libc says what every tool of the toolbox runs on: the programs that need libraries bring their own musl loader, the rest are static.
const ToolsLibc = "glibc, musl"

// Tools is the catalogue, in the order `berth tool ls` shows it.
var Tools = []ToolDef{
	{Name: "git", Description: "git, with HTTPS and SSH transport", Version: "2.49.1"},
	{Name: "curl", Description: "curl", Version: "8.14.1"},
	{Name: "ssh", Description: "OpenSSH client: ssh, scp, sftp, ssh-keygen, ssh-add, ssh-agent, ssh-keyscan", Version: "10.0p1"},
	{Name: "rsync", Description: "rsync (also what berth rsync needs inside the lease)", Version: "3.5.2"},
	{Name: "jq", Description: "jq, a JSON processor", Version: "1.8.2"},
	{Name: "yq", Description: "yq, a YAML processor (mikefarah/yq)", Version: "4.55.1"},
	{Name: "nvm", Description: "nvm: install and switch Node.js versions (in your home; node, npm and npx are found by every command after nvm install)", Version: "0.42.0", Requires: []string{"curl"}},
	{Name: "uv", Description: "uv and uvx: Python versions, virtual environments and packages (in your home)", Version: "0.14.0"},
	{Name: "bash", Description: "bash, the shell: berth exec LEASE bash -l (an interactive berth exec opens bash when the lease has it)", Version: "5.2.37"},
	{Name: "zsh", Description: "zsh, with its modules and functions: berth exec LEASE zsh -l (no new-user questions on a home without ~/.zshrc)", Version: "5.9"},
	{Name: "micro", Description: "micro, a small editor with familiar keys (Ctrl-S saves, Ctrl-Q quits)", Version: "2.0.15"},
	{Name: "nano", Description: "nano, with syntax colours", Version: "8.4"},
	{Name: "vim", Description: "vim, with its runtime files and syntax colours; also vi, view and ex", Version: "9.1.1566"},
	{Name: "htop", Description: "htop, an interactive process viewer (it shows the processes of your lease)", Version: "3.4.1"},
	{Name: "gh", Description: "GitHub CLI", Version: "2.108.0"},
	{Name: "kubectl", Description: "kubectl", Version: "1.38.0"},
	{Name: "eks-auth", Description: "token helper for EKS clusters (aws-iam-authenticator): makes kubectl log in with the lease's AWS session", Version: "0.7.25"},
}

// DefaultTools are on in a lease that does not ask for others, unless the policy changes it (tools.default).
var DefaultTools = []string{"git", "curl", "ssh", "rsync", "jq", "yq", "nvm", "uv", "bash", "zsh", "micro", "nano", "vim", "htop"}

// ToolName is what a tool may be called (the names are fixed by the image, so this only guards against junk in a policy).
var ToolName = TierName

// ToolNames lists the catalogue's names in order.
func ToolNames() []string {
	out := make([]string, 0, len(Tools))
	for _, t := range Tools {
		out = append(out, t.Name)
	}
	return out
}

// Tool gives a catalogue entry.
func Tool(name string) (ToolDef, bool) {
	for _, t := range Tools {
		if t.Name == name {
			return t, true
		}
	}
	return ToolDef{}, false
}

// Toolbox names the berth-toolbox image. A policy with a toolbox: section lets leases mount tools from it (needs the overlay, in volume mode).
type Toolbox struct {
	Image string `json:"image,omitempty"`
}

// ToolSet is the tools block of a scope (defaults or a class): what may be asked for, and what a lease gets when it asks for nothing.
type ToolSet struct {
	Allowed []string `json:"allowed,omitempty"`
	Default []string `json:"default,omitempty"`
}

// ToolboxImage is the berth-toolbox image when the policy turns tools on, empty otherwise.
func (p *Policy) ToolboxImage() string {
	if p == nil || p.Toolbox == nil {
		return ""
	}
	return p.Toolbox.Image
}

// ToolsAllowed are the tools a class may ask for: classes.C.tools.allowed, else defaults.tools.allowed, else all of them.
func (p *Policy) ToolsAllowed(class string) []string {
	if p != nil {
		if c, ok := p.Classes[class]; ok && c.Tools != nil && len(c.Tools.Allowed) > 0 {
			return sortedCopy(c.Tools.Allowed)
		}
		if p.Defaults.Tools != nil && len(p.Defaults.Tools.Allowed) > 0 {
			return sortedCopy(p.Defaults.Tools.Allowed)
		}
	}
	return sortedCopy(ToolNames())
}

// ToolsDefault are the tools a lease of the class gets with no --tools: classes.C.tools.default, else defaults.tools.default, else DefaultTools; the ones
// the class may not ask for are dropped (lint warns about such a policy, and the lease still starts).
func (p *Policy) ToolsDefault(class string) []string {
	list := DefaultTools
	if p != nil {
		if p.Defaults.Tools != nil && p.Defaults.Tools.Default != nil {
			list = p.Defaults.Tools.Default
		}
		if c, ok := p.Classes[class]; ok && c.Tools != nil && c.Tools.Default != nil {
			list = c.Tools.Default
		}
	}
	allowed := p.ToolsAllowed(class)
	var out []string
	for _, t := range list {
		if contains(allowed, t) {
			out = append(out, t)
		}
	}
	return sortedCopy(out)
}

func sortedCopy(in []string) []string {
	out := append([]string(nil), in...)
	sort.Strings(out)
	return out
}

// ResolveTools turns what a person typed after --tools into the tools of the lease.
//
//	""         the defaults
//	all        every tool the class may ask for
//	none       no tools
//	a,b,c      exactly these
//	+x,-y      the defaults, with x added and y taken away
//
// A tool that does not exist, or that the class may not ask for, is an error that lists the valid ones. A tool another one needs is added with it (a note
// says so). The result is sorted and has no duplicates.
func ResolveTools(spec string, defaults, allowed []string) (tools []string, notes []string, err error) {
	spec = strings.TrimSpace(spec)
	var want []string
	switch spec {
	case "":
		want = defaults
	case "all":
		want = allowed
	case "none":
		want = nil
	default:
		items := splitList(spec)
		if len(items) == 0 {
			return nil, nil, fmt.Errorf("--tools %q names no tool (use all, none, a list like git,uv, or changes to the defaults like +gh,-nvm)", spec)
		}
		rel, abs := 0, 0
		for _, it := range items {
			if strings.HasPrefix(it, "+") || strings.HasPrefix(it, "-") {
				rel++
			} else {
				abs++
			}
		}
		if rel > 0 && abs > 0 {
			return nil, nil, fmt.Errorf("--tools %q mixes a list with changes to the defaults: use either git,uv or +gh,-nvm", spec)
		}
		if abs > 0 {
			want = items
		} else {
			set := map[string]bool{}
			for _, d := range defaults {
				set[d] = true
			}
			for _, it := range items {
				n := strings.TrimLeft(it, "+-")
				if err := checkTool(n, allowed, it[0] == '+'); err != nil {
					return nil, nil, err
				}
				set[n] = it[0] == '+'
			}
			for n, on := range set {
				if on {
					want = append(want, n)
				}
			}
		}
	}
	chosen := map[string]bool{}
	for _, n := range want {
		if err := checkTool(n, allowed, true); err != nil {
			return nil, nil, err
		}
		chosen[n] = true
	}
	// what a tool needs comes with it
	for _, n := range sortedCopy(keysOf(chosen)) {
		d, _ := Tool(n)
		for _, r := range d.Requires {
			if !chosen[r] {
				if !contains(allowed, r) {
					return nil, nil, fmt.Errorf("tool %s needs %s, which is not allowed for your class (allowed: %s)", n, r, strings.Join(allowed, ", "))
				}
				chosen[r] = true
				notes = append(notes, fmt.Sprintf("tools: %s added (%s needs it)", r, n))
			}
		}
	}
	return sortedCopy(keysOf(chosen)), notes, nil
}

func keysOf(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

func splitList(s string) []string {
	var out []string
	for _, f := range strings.Split(s, ",") {
		if f = strings.TrimSpace(f); f != "" {
			out = append(out, f)
		}
	}
	return out
}

// checkTool refuses a name that is not in the catalogue, and (when it is being added) one the class may not ask for.
func checkTool(name string, allowed []string, adding bool) error {
	if _, ok := Tool(name); !ok {
		return fmt.Errorf("unknown tool %q (tools: %s; berth tool ls)", name, strings.Join(ToolNames(), ", "))
	}
	if adding && !contains(allowed, name) {
		return fmt.Errorf("tool %s is not allowed for your class (allowed: %s; berth tool ls)", name, strings.Join(allowed, ", "))
	}
	return nil
}

// lintToolSet warns about a tools block at path (a scope: defaults or classes.NAME).
func lintToolSet(m map[string]any, path string) []string {
	var w []string
	w = append(w, unknownKeys(m, path, "allowed", "default")...)
	names := ToolNames()
	checkNames(&w, strList(m["allowed"]), names, "tool")
	checkNames(&w, strList(m["default"]), names, "tool")
	if a := strList(m["allowed"]); len(a) > 0 {
		for _, d := range strList(m["default"]) {
			if !contains(a, d) {
				w = append(w, fmt.Sprintf("%s.default lists '%s', which is not in %s.allowed: a lease of this class does not get it", path, d, path))
			}
		}
	}
	return w
}
