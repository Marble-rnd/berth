package config

import (
	"strings"
	"testing"
	"time"
)

func TestInitEntriesParse(t *testing.T) {
	d, err := ParseDelegation([]byte(`
init:
  - { name: claude, run: "curl -fsSL https://claude.ai/install.sh | bash", creates: ~/.local/bin/claude }
  - { run: "cd work/vinny5 && npm ci", timeout: 15m, required: true, modes: [home], tiers: [x86-4] }
  - { script: ~/bin/lease-init.sh, timeout: 90 }
`))
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Init) != 3 {
		t.Fatalf("want 3 entries, got %d", len(d.Init))
	}
	if e := d.Init[0]; e.Name != "claude" || e.Creates != "~/.local/bin/claude" || e.Required {
		t.Fatalf("entry 1: %+v", e)
	}
	if got, err := d.Init[0].TimeoutDuration(); err != nil || got != DefaultInitTimeout {
		t.Fatalf("no timeout means the default %s, got %s %v", DefaultInitTimeout, got, err)
	}
	if got, err := d.Init[1].TimeoutDuration(); err != nil || got != 15*time.Minute || !d.Init[1].Required {
		t.Fatalf("entry 2 timeout: %s %v", got, err)
	}
	if got, err := d.Init[2].TimeoutDuration(); err != nil || got != 90*time.Second {
		t.Fatalf("a bare number is seconds: %s %v", got, err)
	}
	for i, e := range d.Init {
		if err := e.Check(); err != nil {
			t.Fatalf("entry %d should be valid: %v", i+1, err)
		}
	}
}

func TestInitEntryCheck(t *testing.T) {
	two := Scalar("3h")
	zero := Scalar("0")
	junk := Scalar("soon")
	for name, tc := range map[string]struct {
		e    InitEntry
		want string // substring of the error; "" is valid
	}{
		"run only":             {InitEntry{Run: "echo hi"}, ""},
		"script only":          {InitEntry{Script: "~/x.sh"}, ""},
		"neither":              {InitEntry{Name: "x"}, "neither run: nor script:"},
		"blank run":            {InitEntry{Run: "   "}, "neither run: nor script:"},
		"both":                 {InitEntry{Run: "echo", Script: "x.sh"}, "both run: and script:"},
		"timeout too big":      {InitEntry{Run: "echo", Timeout: &two}, "longest allowed"},
		"timeout zero":         {InitEntry{Run: "echo", Timeout: &zero}, "more than zero"},
		"timeout junk":         {InitEntry{Run: "echo", Timeout: &junk}, "not like 30s"},
		"creates with newline": {InitEntry{Run: "echo", Creates: "a\nb"}, "not a path"},
	} {
		err := tc.e.Check()
		switch {
		case tc.want == "" && err != nil:
			t.Errorf("%s: unexpected error %v", name, err)
		case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
			t.Errorf("%s: want error with %q, got %v", name, tc.want, err)
		}
	}
}

func TestParseInitTimeout(t *testing.T) {
	for in, want := range map[string]time.Duration{
		"": DefaultInitTimeout, "30": 30 * time.Second, "30s": 30 * time.Second, "5m": 5 * time.Minute, "2h": MaxInitTimeout, " 1h ": time.Hour,
	} {
		if got, err := ParseInitTimeout(in); err != nil || got != want {
			t.Errorf("%q: got %s %v, want %s", in, got, err, want)
		}
	}
	for _, bad := range []string{"0", "0s", "121m", "3h", "-5m", "1h30m", "abc"} {
		if _, err := ParseInitTimeout(bad); err == nil {
			t.Errorf("%q should be refused", bad)
		}
	}
}

func TestInitStepsApplyByModeAndTier(t *testing.T) {
	e := InitEntry{Run: "x", Modes: []string{"home"}, Tiers: []string{"x86-4"}}
	if !e.InitApplies("home", "x86-4") || e.InitApplies("ephemeral", "x86-4") || e.InitApplies("home", "arm-4") {
		t.Fatal("filters not applied")
	}
	if !(InitEntry{Run: "x"}).InitApplies("ephemeral", "anything") {
		t.Fatal("no filters means every lease")
	}
}

func TestLintInit(t *testing.T) {
	has := func(w []string, sub string) bool {
		for _, x := range w {
			if strings.Contains(x, sub) {
				return true
			}
		}
		return false
	}
	good := LintDelegation([]byte("init:\n  - { name: a, run: \"echo hi\", creates: ~/.x, timeout: 5m, required: true, modes: [home], tiers: [x86-4] }\n"))
	if len(good) != 0 {
		t.Fatalf("a good init entry must lint clean, got %v", good)
	}
	for name, tc := range map[string]struct{ yaml, want string }{
		"neither":         {"init:\n  - { name: a }\n", "neither run: nor script:"},
		"both":            {"init:\n  - { run: x, script: ~/x.sh }\n", "both run: and script:"},
		"unknown key":     {"init:\n  - { run: x, retries: 3 }\n", "unknown key 'init.retries'"},
		"bad timeout":     {"init:\n  - { run: x, timeout: soon }\n", "not like 30s"},
		"timeout too big": {"init:\n  - { run: x, timeout: 3h }\n", "longest allowed"},
		"empty creates":   {"init:\n  - { run: x, creates: \"\" }\n", "creates: is empty"},
		"missing script":  {"init:\n  - { script: /no/such/script.sh }\n", "does not exist on this machine"},
		"required string": {"init:\n  - { run: x, required: yes please }\n", "required must be true or false"},
		"bad tier":        {"init:\n  - { run: x, tiers: [X86_4] }\n", "tier 'X86_4'"},
		"bad mode":        {"init:\n  - { run: x, modes: [sometimes] }\n", "unknown mode"},
	} {
		if w := LintDelegation([]byte(tc.yaml)); !has(w, tc.want) {
			t.Errorf("%s: want a warning with %q, got %v", name, tc.want, w)
		}
	}
	// init is a known top-level key
	if w := LintDelegation([]byte("init: []\n")); has(w, "unknown key 'init'") {
		t.Fatalf("init must be a known key: %v", w)
	}
}
