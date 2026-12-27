package config

import (
	"strings"
	"testing"
)

func TestResolveShellPrecedence(t *testing.T) {
	cases := []struct {
		flag, env, cfg, want, src string
	}{
		{"", "", "", "", ""},                            // nothing asked: the lease decides (bash when it has it, else sh)
		{"", "", "zsh", "zsh", "shell: in your config"}, // the config
		{"", "bash", "zsh", "bash", "BERTH_SHELL"},      // the environment beats the config
		{"sh", "bash", "zsh", "sh", "--shell"},          // the flag beats both
		{"", "", "sh", "sh", "shell: in your config"},   // sh is a choice like any other
	}
	for _, c := range cases {
		got, src, err := ResolveShell(c.flag, c.env, c.cfg)
		if err != nil || got != c.want || src != c.src {
			t.Errorf("ResolveShell(%q,%q,%q) = %q, %q, %v; want %q, %q", c.flag, c.env, c.cfg, got, src, err, c.want, c.src)
		}
	}
}

func TestResolveShellRefusesNamesItDoesNotKnow(t *testing.T) {
	for _, bad := range []string{"/bin/zsh", "fish", "ZSH", "zsh -l", "../x"} {
		if _, src, err := ResolveShell(bad, "", ""); err == nil || src != "--shell" || !strings.Contains(err.Error(), "bash, zsh, sh") {
			t.Errorf("--shell %q: %v (%s)", bad, err, src)
		}
	}
	// the source is named, so a person knows where to look
	if _, src, err := ResolveShell("", "", "fish"); err == nil || src != "shell: in your config" {
		t.Errorf("config: %v (%s)", err, src)
	}
	// a flag that is fine is not blocked by a bad config below it
	if got, _, err := ResolveShell("zsh", "", "fish"); err != nil || got != "zsh" {
		t.Errorf("flag over bad config: %q %v", got, err)
	}
}

func TestShellInTheDelegationConfig(t *testing.T) {
	d, err := ParseDelegation([]byte("shell: zsh\n"))
	if err != nil || d.Shell != "zsh" {
		t.Fatalf("parse: %+v %v", d, err)
	}
	if w := LintDelegation([]byte("shell: zsh\n")); len(w) != 0 {
		t.Errorf("a known shell lints clean: %v", w)
	}
	for _, bad := range []string{"shell: fish\n", "shell: /bin/zsh\n", "shell: [zsh]\n"} {
		w := strings.Join(LintDelegation([]byte(bad)), "\n")
		if !strings.Contains(w, "is not one of bash, zsh, sh") {
			t.Errorf("%q: want a warning, got %q", bad, w)
		}
	}
	// "shell:" with no value is the default, not a mistake
	if w := LintDelegation([]byte("shell:\n")); len(w) != 0 {
		t.Errorf("empty shell: %v", w)
	}
}
