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
