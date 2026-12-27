package config

import "fmt"

// Shells are the login shells a person can choose by name. The lease finds the program: in the image first (/bin, /usr/bin, /usr/local/bin), then in the
// toolbox when the lease has that tool. A name, never a path.
var Shells = []string{"bash", "zsh", "sh"}

// ValidShell reports whether name is one of Shells.
func ValidShell(name string) bool {
	for _, s := range Shells {
		if s == name {
			return true
		}
	}
	return false
}

// ResolveShell picks the shell a lease asks for: the flag (--shell) wins, then BERTH_SHELL, then `shell:` in the config; empty means the default (bash
// when the lease has it, else sh), which the lease decides. An unknown name is an error, from whichever source it came.
func ResolveShell(flag, env, cfg string) (name, source string, err error) {
	for _, c := range []struct{ v, src string }{{flag, "--shell"}, {env, "BERTH_SHELL"}, {cfg, "shell: in your config"}} {
		if c.v == "" {
			continue
		}
		if !ValidShell(c.v) {
			return "", c.src, fmt.Errorf("%s: %q is not a shell berth knows (choose one of: %s)", c.src, c.v, joinNames(Shells))
		}
		return c.v, c.src, nil
	}
	return "", "", nil
}

func joinNames(l []string) string {
	out := ""
	for i, s := range l {
		if i > 0 {
			out += ", "
		}
		out += s
	}
	return out
}
