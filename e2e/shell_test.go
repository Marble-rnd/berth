//go:build e2e

package e2e

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// shellOf opens the lease with `berth exec LEASE` (no command) on a pty and returns the base name of $0 of the shell that came up, and the whole screen.
func shellOf(t *testing.T, lease string) (string, string) {
	t.Helper()
	out, code := ptyRun(t, []string{"exec", lease}, []string{"echo ZERO=${0##*/}\r", "exit 0\r"})
	if code != 0 {
		t.Errorf("berth exec %s exited %d:\n%s", lease, code, out)
	}
	m := regexp.MustCompile(`ZERO=([A-Za-z0-9_.-]+)`).FindAllStringSubmatch(out, -1)
	if len(m) == 0 {
		t.Fatalf("no shell answered in %s:\n%s", lease, out)
	}
	return m[len(m)-1][1], out
}

func passwdShell(t *testing.T, lease string) string {
	t.Helper()
	line := must(t, berth(nil, "", "exec", lease, "sh", "-c", "grep '^runner:' /etc/passwd"), "passwd of "+lease).out
	f := strings.Split(strings.TrimSpace(line), ":")
	return f[len(f)-1]
}

// The login shell: `berth exec LEASE` with no command opens the lease user's passwd shell. Default bash when the lease has it, else sh; the config's shell:,
// BERTH_SHELL and berth up --shell choose another (the flag wins); a shell the lease does not have falls back to the default, with a note.
//
//	BERTH_TOOLS=berth-tools:dev-... BERTH_TOOLBOX=berth-toolbox:dev-... BERTH_CONTEXT=kind-... go test -tags e2e ./e2e/ -run TestShellChoice -v
func TestShellChoice(t *testing.T) {
	tools, toolbox := os.Getenv("BERTH_TOOLS"), os.Getenv("BERTH_TOOLBOX")
	if tools == "" || toolbox == "" {
		t.Skip("set BERTH_TOOLS and BERTH_TOOLBOX to images loaded into the cluster")
	}
	t.Cleanup(setPolicy(t, toolsPolicy(tools, toolbox)))
	t.Setenv("BERTH_IMAGE", "")
	cfgFile := filepath.Join(t.TempDir(), "cfg.yaml")
	setConfig := func(raw string) {
		t.Helper()
		if err := os.WriteFile(cfgFile, []byte(raw), 0o644); err != nil {
			t.Fatal(err)
		}
		must(t, berth(nil, "", "config", cfgFile), "config "+raw)
	}
	t.Cleanup(func() { setConfig("") })
	setConfig("")

	// nothing chosen: bash when the lease has it (the default tools bring one), else sh
	must(t, berth(nil, "", "up", "debian13", "--name", "sh-def", "--no-aws"), "up debian13")
	t.Cleanup(func() { berth(nil, "", "down", "sh-def", "sh-none", "sh-cfg", "sh-flag", "sh-gone", "sh-env") })
	if got, _ := shellOf(t, "sh-def"); got != "bash" {
		t.Errorf("default shell on debian13 = %s, want bash", got)
	}
	if got := passwdShell(t, "sh-def"); got != "/bin/bash" {
		t.Errorf("passwd shell on debian13 = %s, want /bin/bash (the image has one: it comes before the toolbox's)", got)
	}
	must(t, berth(nil, "", "up", "alpine322", "--name", "sh-none", "--tools", "none", "--no-aws"), "up alpine322 --tools none")
	if got, _ := shellOf(t, "sh-none"); got != "sh" {
		t.Errorf("default shell on a bare alpine = %s, want sh", got)
	}
	if got := passwdShell(t, "sh-none"); got != "/bin/sh" {
		t.Errorf("passwd shell on a bare alpine = %s", got)
	}
	contains(t, must(t, berth(nil, "", "info"), "info").out, "Shell:       bash when the lease has it, else sh", "info says the default")
	// the policy's quota is three pods: end each lease when its checks are done
	must(t, berth(nil, "", "down", "sh-def", "sh-none"), "down the first two")

	// shell: zsh in the config: a login zsh from the toolbox, with the tools on PATH
	setConfig("shell: zsh\n")
	contains(t, must(t, berth(nil, "", "info"), "info").out, "zsh, from shell: in your config", "info follows the config")
	must(t, berth(nil, "", "up", "debian13", "--name", "sh-cfg", "--no-aws"), "up with shell: zsh")
	if got, out := shellOf(t, "sh-cfg"); got != "zsh" {
		t.Errorf("shell: zsh gave %s:\n%s", got, out)
	}
	if got := passwdShell(t, "sh-cfg"); got != "/opt/berth-tools/zsh/bin/zsh" {
		t.Errorf("passwd shell = %s, want the toolbox's zsh", got)
	}
	out, _ := ptyRun(t, []string{"exec", "sh-cfg"}, []string{"command -v git\r", "exit 0\r"})
	contains(t, out, "/opt/berth-tools/git/bin/git", "the tools are on PATH in the zsh login shell")
	for _, bad := range []string{"newuser", "new-user", "Z Shell configuration function"} {
		if strings.Contains(out, bad) {
			t.Errorf("zsh's first-run wizard on the screen (%q):\n%s", bad, out)
		}
	}

	must(t, berth(nil, "", "down", "sh-cfg"), "down sh-cfg")

	// the flag beats the config; BERTH_SHELL sits between them
	must(t, berth(nil, "", "up", "debian13", "--name", "sh-flag", "--shell", "sh", "--no-aws"), "up --shell sh")
	if got, _ := shellOf(t, "sh-flag"); got != "sh" {
		t.Errorf("--shell sh over shell: zsh gave %s", got)
	}
	must(t, berth(nil, "", "down", "sh-flag"), "down sh-flag")
	must(t, berth([]string{"BERTH_SHELL=bash"}, "", "up", "debian13", "--name", "sh-env", "--no-aws"), "up with BERTH_SHELL")
	if got, _ := shellOf(t, "sh-env"); got != "bash" {
		t.Errorf("BERTH_SHELL=bash over shell: zsh gave %s", got)
	}
	must(t, berth(nil, "", "down", "sh-env"), "down sh-env")

	// a shell the lease does not have: berth up says what to expect, and the shell says it was not honored
	r := must(t, berth(nil, "", "up", "alpine322", "--name", "sh-gone", "--tools", "git", "--shell", "zsh", "--no-aws"), "up alpine322 --tools git --shell zsh")
	contains(t, r.err, "--tools +zsh", "berth up notes where zsh would come from")
	got, out := shellOf(t, "sh-gone")
	if got != "sh" {
		t.Errorf("zsh unavailable: the lease should fall back to sh, got %s", got)
	}
	contains(t, out, "the shell zsh you asked for is not in this lease's image or tools", "the shell says it fell back")

	// names, not paths; and a config that names nothing real is a warning, not a failure
	bad := berth(nil, "", "up", "debian13", "--name", "sh-bad", "--shell", "fish", "--no-aws")
	if bad.code == 0 || !strings.Contains(bad.err, "is not a shell berth knows") {
		t.Errorf("--shell fish must be refused with a message: %+v", bad)
	}
	setConfig("shell: fish\n")
	contains(t, berth(nil, "", "config", "check").err, "is not one of bash, zsh, sh", "config check warns")
}
