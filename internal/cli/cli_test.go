package cli

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

const eks = "arn:aws:eks:us-east-2:752782585369:cluster/marble-workers"

func TestKindIsAlwaysAllowed(t *testing.T) {
	for _, explicit := range []bool{false, true} {
		if err := checkContext("kind-berth", explicit); err != nil {
			t.Errorf("kind (explicit=%v): %v", explicit, err)
		}
	}
}

func TestANamedClusterIsAllowed(t *testing.T) {
	if err := checkContext(eks, true); err != nil {
		t.Fatalf("a cluster the person named must be allowed: %v", err)
	}
}

func TestTheCurrentContextIsRefusedUnlessNamed(t *testing.T) {
	err := checkContext(eks, false)
	if err == nil {
		t.Fatal("an implicit, non-kind context must be refused")
	}
	for _, want := range []string{eks, "--context", "-c", "BERTH_CONTEXT"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the message must name the cluster and how to name it (%q): %v", want, err)
		}
	}
	if strings.Contains(err.Error(), "ALLOW_REMOTE") {
		t.Errorf("BERTH_ALLOW_REMOTE is gone: %v", err)
	}
}

func TestInClusterHasNoContext(t *testing.T) {
	if err := checkContext("", false); err != nil {
		t.Errorf("a pod using its service account has no context and is allowed: %v", err)
	}
}

// execute runs the command line without a cluster: the commands checked here refuse before they connect.
func execute(args ...string) (string, error) {
	root := Root()
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetArgs(args)
	err := root.Execute()
	return out.String(), err
}

func TestUpIsAlwaysDetached(t *testing.T) {
	_, err := execute("up", "-d", "node26")
	if err == nil || err.Error() != "berth up is always detached; drop -d" {
		t.Fatalf("got %v", err)
	}
	_, err = execute("up", "--detach", "node26")
	if err == nil || !strings.Contains(err.Error(), "always detached") {
		t.Fatalf("got %v", err)
	}
}

func TestUpTakesOneImageAndTheNameIsAFlag(t *testing.T) {
	_, err := execute("up", "node26", "my-build")
	if err == nil || !strings.Contains(err.Error(), "--name my-build") {
		t.Fatalf("the old positional name must point at --name: %v", err)
	}
}

func TestRunNeedsAnImageAndACommand(t *testing.T) {
	if _, err := execute("run", "node26"); err == nil {
		t.Error("berth run IMAGE with no command must be refused")
	}
}

func TestExecNeedsALease(t *testing.T) {
	if _, err := execute("exec"); err == nil {
		t.Error("berth exec with no lease must be refused")
	}
}

func TestDownNeedsALease(t *testing.T) {
	if _, err := execute("down"); err == nil {
		t.Error("berth down with no lease must be refused")
	}
}

func TestJobArgument(t *testing.T) {
	if j, err := jobArg([]string{"lease"}); err != nil || j != "last" {
		t.Errorf("no job means the latest: %q %v", j, err)
	}
	if j, err := jobArg([]string{"lease", "3"}); err != nil || j != "3" {
		t.Errorf("%q %v", j, err)
	}
	if _, err := jobArg([]string{"lease", "abc"}); err == nil {
		t.Error("a job is a number")
	}
}

func TestDropDash(t *testing.T) {
	if got := dropDash([]string{"--", "ls", "-l"}); strings.Join(got, " ") != "ls -l" {
		t.Errorf("%v", got)
	}
	if got := dropDash([]string{"ls", "--", "-l"}); strings.Join(got, " ") != "ls -- -l" {
		t.Errorf("only a leading -- goes: %v", got)
	}
}

func TestRemovedCommandsSayWhatReplacedThem(t *testing.T) {
	for args, want := range map[string]string{
		"shell":         "berth exec LEASE",
		"ls":            "berth ps",
		"rm":            "berth down",
		"limits":        "berth image ls",
		"aws":           "berth info",
		"jobs":          "berth top LEASE",
		"policy":        "berth admin policy",
		"secret set":    "berth secret create",
		"secret delete": "berth secret rm",
	} {
		_, err := execute(strings.Fields(args)...)
		if err == nil {
			t.Errorf("berth %s must not exist", args)
			continue
		}
		if h := Hint(err); !strings.Contains(h, want) {
			t.Errorf("berth %s: hint %q lacks %q (error: %v)", args, h, want, err)
		}
	}
	if h := Hint(errors.New("something else")); h != "" {
		t.Errorf("no hint for other errors: %q", h)
	}
}

func TestTheNewCommandSet(t *testing.T) {
	root := Root()
	have := map[string]bool{}
	for _, c := range root.Commands() {
		have[c.Name()] = !c.Hidden
	}
	for _, name := range []string{"up", "run", "exec", "ps", "down", "refresh", "top", "logs", "wait", "kill", "cp", "rsync", "image", "images", "tier", "info",
		"config", "secret", "admin", "version"} {
		if !have[name] {
			t.Errorf("berth %s must exist and be listed", name)
		}
	}
	for _, name := range []string{"shell", "ls", "rm", "limits", "aws", "jobs", "policy", "login"} {
		if _, ok := have[name]; ok {
			t.Errorf("berth %s must be gone", name)
		}
	}
	if visible, ok := have["provisioner"]; !ok || visible {
		t.Errorf("provisioner stays, hidden from help (present=%v visible=%v)", ok, visible)
	}
	if f := root.PersistentFlags().Lookup("context"); f == nil || f.Shorthand != "c" {
		t.Error("--context has the short form -c")
	}
}

func TestVersionCommand(t *testing.T) {
	out, err := execute("version")
	if err != nil || !strings.HasPrefix(out, "berth ") {
		t.Errorf("%q %v", out, err)
	}
}

func TestParseRsyncStats(t *testing.T) {
	out := "Number of files: 1,203 (reg: 1,100, dir: 103)\nNumber of created files: 0\nNumber of regular files transferred: 3\nTotal file size: 5,242,880 bytes\nTotal transferred file size: 1,234 bytes\n"
	if f, b := parseRsyncStats(out); f != 3 || b != 1234 {
		t.Fatalf("files %d bytes %d", f, b)
	}
	if f, b := parseRsyncStats("nothing useful"); f != 0 || b != 0 {
		t.Fatalf("no stats means zero: %d %d", f, b)
	}
}

func TestClaudeFlagsOnUp(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"debian13"}, ""},
		{[]string{"--claude", "debian13"}, "full"},
		{[]string{"--claude=full", "debian13"}, "full"},
		{[]string{"--claude=config", "debian13"}, "config"},
	} {
		a := &app{}
		c := a.up()
		if err := c.ParseFlags(tc.args); err != nil {
			t.Fatalf("%v: %v", tc.args, err)
		}
		got, _ := c.Flags().GetString("claude")
		if got != tc.want {
			t.Errorf("%v: --claude = %q, want %q", tc.args, got, tc.want)
		}
	}
	// a space before the value is a separate argument, as for any flag with an optional value: --claude config is --claude and the argument "config"
	c := (&app{}).up()
	if err := c.ParseFlags([]string{"--claude", "config"}); err != nil {
		t.Fatal(err)
	}
	if got, _ := c.Flags().GetString("claude"); got != "full" || len(c.Flags().Args()) != 1 || c.Flags().Args()[0] != "config" {
		t.Errorf("--claude config: flag %q args %v", got, c.Flags().Args())
	}
	for _, name := range []string{"claude-dir", "no-claude-pullback"} {
		if c.Flags().Lookup(name) == nil {
			t.Errorf("berth up has no --%s", name)
		}
	}
	if (&app{}).runCmd().Flags().Lookup("claude") == nil {
		t.Error("berth run has no --claude")
	}
}

func TestClaudeCommandHasPull(t *testing.T) {
	c := (&app{}).claudeCmd()
	var found bool
	for _, sub := range c.Commands() {
		if sub.Name() == "pull" {
			found = true
		}
	}
	if !found {
		t.Fatal("berth claude pull is missing")
	}
}
