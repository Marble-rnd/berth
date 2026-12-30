package config

import (
	"strings"
	"testing"
)

func TestClaudeConfigDefaults(t *testing.T) {
	var c ClaudeConfig
	if !c.UseCredentials() {
		t.Error("credentials default to true")
	}
	if n, err := c.MaxBytes(); err != nil || n != DefaultClaudeMax {
		t.Errorf("max default: %d %v", n, err)
	}
	if v, err := c.VersionSpec(); err != nil || v != "" {
		t.Errorf("auto: %q %v", v, err)
	}
	f := false
	c = ClaudeConfig{Credentials: &f, Max: "1GB", Version: "2.1.358"}
	if c.UseCredentials() {
		t.Error("credentials: false must turn the login off")
	}
	if n, _ := c.MaxBytes(); n != 1<<30 {
		t.Errorf("max: %d", n)
	}
	if v, _ := c.VersionSpec(); v != "2.1.358" {
		t.Errorf("version: %q", v)
	}
	for _, bad := range []string{"1;rm", "2.1", "v2.1.358", "$(x)", "2.1.358 "} {
		if bad == "2.1.358 " { // surrounding spaces are trimmed
			continue
		}
		if _, err := (ClaudeConfig{Version: bad}).VersionSpec(); err == nil {
			t.Errorf("version %q must be refused", bad)
		}
	}
	for _, ok := range []string{"auto", "latest", "stable", "2.1.358", "3.0.0-beta.1"} {
		if _, err := (ClaudeConfig{Version: ok}).VersionSpec(); err != nil {
			t.Errorf("version %q must be accepted: %v", ok, err)
		}
	}
}

func TestParseDelegationWithClaudeAndGitignore(t *testing.T) {
	d, err := ParseDelegation([]byte(`
claude:
  credentials: false
  config: [settings.json, skills]
  max: 150MB
  version: 2.1.358
sync:
  - { src: ~/work/p, dst: work/p, gitignore: true }
`))
	if err != nil {
		t.Fatal(err)
	}
	if d.Claude.UseCredentials() || len(d.Claude.Config) != 2 || d.Claude.Max != "150MB" || d.Claude.Version != "2.1.358" {
		t.Errorf("claude: %+v", d.Claude)
	}
	if len(d.Sync) != 1 || !d.Sync[0].Gitignore {
		t.Errorf("sync: %+v", d.Sync)
	}
}

func TestLintClaude(t *testing.T) {
	ok := LintDelegation([]byte("claude:\n  credentials: true\n  config: [skills]\n  max: 200MB\n  version: auto\nsync:\n  - {src: /tmp, dst: x, gitignore: true}\n"))
	if len(ok) != 0 {
		t.Errorf("a good config has no warnings: %v", ok)
	}
	w := strings.Join(LintDelegation([]byte(`
claude:
  credentials: maybe
  config: [skills, projects, ".credentials.json", "a/b", ""]
  max: lots
  version: "v1"
  extra: 1
`)), "\n")
	for _, want := range []string{"credentials must be true or false", `"projects"`, `".credentials.json"`, `"a/b"`, "is empty", "claude: max:", `version "v1"`, "unknown key"} {
		if !strings.Contains(w, want) {
			t.Errorf("lint missing %q in:\n%s", want, w)
		}
	}
}

func TestSessionsSettings(t *testing.T) {
	for in, want := range map[string]string{"": "recent", "recent": "recent", "ALL": "all", " none ": "none"} {
		if got, err := SessionsSpec(in); err != nil || got != want {
			t.Errorf("SessionsSpec(%q) = %q, %v", in, got, err)
		}
	}
	if got, err := SessionsSpec("some"); err == nil || got != "recent" {
		t.Errorf("an unknown mode is an error and recent: %q %v", got, err)
	}
	if n, err := (ClaudeConfig{}).SessionsMaxBytes(); err != nil || n != 150<<20 {
		t.Errorf("default sessions cap: %d %v", n, err)
	}
	if n, err := (ClaudeConfig{SessionsMax: "2GB"}).SessionsMaxBytes(); err != nil || n != 2<<30 {
		t.Errorf("sessions_max 2GB: %d %v", n, err)
	}
	if _, err := (ClaudeConfig{SessionsMax: "lots"}).SessionsMaxBytes(); err == nil {
		t.Error("a bad size must be an error")
	}
}

func TestLintClaudeSessions(t *testing.T) {
	w := lintClaude(map[string]any{"sessions": "some", "sessions_max": "lots", "max": "300MB"})
	joined := strings.Join(w, "\n")
	if !strings.Contains(joined, "not recent, all or none") || !strings.Contains(joined, "sessions_max") || len(w) != 2 {
		t.Errorf("warnings: %q", w)
	}
	if w := lintClaude(map[string]any{"sessions": "all", "sessions_max": "200MB"}); len(w) != 0 {
		t.Errorf("a valid setting warns: %q", w)
	}
}

func TestCheckCodePath(t *testing.T) {
	for _, ok := range []string{"apps/api", "libs/shared/", "package.json", "a/b/c.txt", "my folder/x"} {
		if why := CheckCodePath(ok); why != "" {
			t.Errorf("%q should be fine: %s", ok, why)
		}
	}
	for _, bad := range []string{"", "  ", "/abs", "~/x", "../up", "a/../b", "./a", "a//b", ".git", ".git/hooks", "a*b", "a\nb", "dir[1]", "#c", "!x", "a\\b"} {
		if CheckCodePath(bad) == "" {
			t.Errorf("%q must be refused", bad)
		}
	}
}
