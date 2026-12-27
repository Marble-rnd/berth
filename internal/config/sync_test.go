package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseSize(t *testing.T) {
	for in, want := range map[string]int64{
		"200MB": 200 << 20, "1GB": 1 << 30, "512KB": 512 << 10, "100MiB": 100 << 20, "1.5GB": 3 << 29, " 64mb ": 64 << 20, "4096": 4096,
	} {
		got, err := ParseSize(in)
		if err != nil || got != want {
			t.Errorf("ParseSize(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "MB", "-5MB", "0", "lots", "10XB"} {
		if _, err := ParseSize(bad); err == nil {
			t.Errorf("ParseSize(%q) should fail", bad)
		}
	}
}

func TestSyncMaxDefault(t *testing.T) {
	n, err := SyncEntry{Src: "~/x", Dst: "x"}.MaxBytes()
	if err != nil || n != 100<<20 {
		t.Fatalf("default max = %d, %v", n, err)
	}
	if _, err := (SyncEntry{Max: "plenty"}).MaxBytes(); err == nil {
		t.Fatal("a bad max must be an error")
	}
}

func TestSyncDst(t *testing.T) {
	ok := map[string]string{
		".claude":                  "~/.claude",
		"~/.claude":                "~/.claude",
		"/home/runner/work/vinny5": "~/work/vinny5",
		"work/../work/./vinny5/":   "~/work/vinny5",
		"a/b/c":                    "~/a/b/c",
	}
	for in, want := range ok {
		if got, err := SyncDst(in); err != nil || got != want {
			t.Errorf("SyncDst(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "~", ".", "./", "/home/runner", "/home/runner/", "/etc", "/tmp/x", "..", "../x", "a/../../x", "~root/x", "/home/runnerx/y"} {
		if got, err := SyncDst(bad); err == nil {
			t.Errorf("SyncDst(%q) = %q, should be refused", bad, got)
		}
	}
}

func TestSyncSelectionByModeAndTier(t *testing.T) {
	e := SyncEntry{Src: "~/a", Dst: "a", Modes: []string{"home"}, Tiers: []string{"x86-4"}}
	if !e.SyncApplies("home", "x86-4") || e.SyncApplies("ephemeral", "x86-4") || e.SyncApplies("home", "arm-4") {
		t.Fatal("mode and tier filters are not applied")
	}
	if !(SyncEntry{Src: "~/a"}).SyncApplies("ephemeral", "anything") {
		t.Fatal("no filters means every lease")
	}
	if (SyncEntry{}).SyncApplies("home", "x") {
		t.Fatal("an entry without a src never applies")
	}
}

func TestSyncParsesFromYAML(t *testing.T) {
	d, err := ParseDelegation([]byte("sync:\n  - { src: ~/.claude, dst: .claude, exclude: [projects, jobs], max: 200MB, delete: true, modes: [home] }\n"))
	if err != nil || len(d.Sync) != 1 {
		t.Fatalf("%v %+v", err, d)
	}
	e := d.Sync[0]
	if e.Src != "~/.claude" || e.Dst != ".claude" || len(e.Exclude) != 2 || e.Max != "200MB" || !e.Delete || e.Modes[0] != "home" {
		t.Fatalf("%+v", e)
	}
}

func TestLintSync(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := os.MkdirAll(filepath.Join(home, "proj"), 0o755); err != nil {
		t.Fatal(err)
	}
	has := func(w []string, sub string) bool {
		for _, x := range w {
			if strings.Contains(x, sub) {
				return true
			}
		}
		return false
	}
	good := LintDelegation([]byte("sync:\n  - { src: ~/proj, dst: work/proj, exclude: [node_modules], max: 1GB }\n"))
	if len(good) != 0 {
		t.Fatalf("a good entry should lint clean: %v", good)
	}
	w := LintDelegation([]byte("sync:\n  - { src: ~/proj, dst: /etc, max: huge, extra: 1 }\n  - { dst: x }\n  - { src: ~/missing, dst: m }\n  - { src: ~/.ssh, dst: ssh }\n  - { src: ~/.aws/sso, dst: aws }\n"))
	for _, want := range []string{"unknown key 'sync.extra'", "must be below the lease's home", "max:", "has no src", "does not exist on this machine", "private keys", "delivered by berth itself"} {
		if !has(w, want) {
			t.Errorf("lint is missing %q in %v", want, w)
		}
	}
	// a folder under files: says what to use instead
	fw := LintDelegation([]byte("files:\n  - { src: ~/proj }\n"))
	if !has(fw, "files: ~/proj is a directory; use sync: for folders") {
		t.Fatalf("files: with a directory: %v", fw)
	}
	// the top-level key itself is known
	if has(LintDelegation([]byte("sync: []\n")), "unknown key") {
		t.Fatal("sync is a known key")
	}
}
