package lease

import (
	"archive/tar"
	"bytes"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/Marble-rnd/berth/internal/claude"
	"github.com/Marble-rnd/berth/internal/config"
	"github.com/Marble-rnd/berth/internal/tarx"
)

func shOut(t *testing.T, env []string, stdin io.Reader, script string, args ...string) (string, error) {
	t.Helper()
	cmd := exec.Command("sh", append([]string{"-c", script, "_"}, args...)...)
	cmd.Env = append(os.Environ(), env...)
	cmd.Stdin = stdin
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func writeExec(t *testing.T, p, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestClaudeInstallScript(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("no bash")
	}
	home, bin := t.TempDir(), t.TempDir()
	// a fake curl that prints an "installer" which reports the arguments it got; bash is the real one
	writeExec(t, filepath.Join(bin, "curl"), "#!/bin/sh\necho 'echo \"installer got: [$*]\"'\n")
	env := []string{"HOME=" + home, "PATH=" + bin + ":" + os.Getenv("PATH")}

	// nothing installed, a version asked for: the installer gets it after --
	out, err := shOut(t, env, nil, claudeInstallScript("2.1.358"))
	if err != nil || !strings.Contains(out, "installer got: [2.1.358]") {
		t.Fatalf("pinned install: %v %q", err, out)
	}
	// nothing installed, no version: the installer gets no argument
	out, err = shOut(t, env, nil, claudeInstallScript(""))
	if err != nil || !strings.Contains(out, "installer got: []") {
		t.Fatalf("default install: %v %q", err, out)
	}
	// installed in that version: skipped, no installer run
	writeExec(t, filepath.Join(home, ".local", "bin", "claude"), "#!/bin/sh\necho '2.1.358 (Claude Code)'\n")
	out, err = shOut(t, env, nil, claudeInstallScript("2.1.358"))
	if err != nil || !strings.Contains(out, "already installed") || strings.Contains(out, "installer got") {
		t.Fatalf("same version must be skipped: %v %q", err, out)
	}
	// installed in another version, a version asked for: installed again
	out, err = shOut(t, env, nil, claudeInstallScript("2.2.0"))
	if err != nil || !strings.Contains(out, "installing 2.2.0") || !strings.Contains(out, "installer got: [2.2.0]") {
		t.Fatalf("other version must be reinstalled: %v %q", err, out)
	}
	// installed, latest asked for: left alone
	out, err = shOut(t, env, nil, claudeInstallScript("latest"))
	if err != nil || strings.Contains(out, "installer got") {
		t.Fatalf("latest with claude present must not reinstall: %v %q", err, out)
	}
	// a version string with shell in it never reaches the script
	if s := claudeInstallScript("1.2.3'; rm -rf x; '"); strings.Contains(s, "rm -rf") {
		t.Fatal("an invalid version leaked into the script")
	}
	// no curl: a clear message
	empty := t.TempDir()
	out, err = shOut(t, []string{"HOME=" + t.TempDir(), "PATH=" + empty}, nil, "PATH=/bin:/usr/bin; hash -r; "+strings.Replace(claudeInstallScript("2.1.358"), "command -v curl", "command -v nonexistent-curl", 1))
	if err == nil || !strings.Contains(out, "needs curl") {
		t.Fatalf("missing curl: %v %q", err, out)
	}
}

func TestPutScriptWritesPrivateFilesFromStdin(t *testing.T) {
	home := t.TempDir()
	env := []string{"HOME=" + home}
	if out, err := shOut(t, env, strings.NewReader("dummy-credentials"), putScript, "~/.claude/.credentials.json", "private"); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	p := filepath.Join(home, ".claude", ".credentials.json")
	st, err := os.Stat(p)
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("mode: %v %v", st, err)
	}
	if b, _ := os.ReadFile(p); string(b) != "dummy-credentials" {
		t.Fatalf("content %q", b)
	}
	// an existing world-readable file becomes private
	if err := os.WriteFile(p, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := shOut(t, env, strings.NewReader("new"), putScript, "~/.claude/.credentials.json", "private"); err != nil {
		t.Fatal(err)
	}
	if st, _ := os.Stat(p); st.Mode().Perm() != 0o600 {
		t.Fatalf("an existing file must be made private: %v", st.Mode())
	}
	// a plain file keeps the default mode
	if _, err := shOut(t, env, strings.NewReader("x"), putScript, "~/"+claude.MarkerFile, "plain"); err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(filepath.Join(home, claude.MarkerFile)); err != nil || st.Mode().Perm() == 0o600 {
		t.Fatalf("plain: %v %v", st, err)
	}
}

func TestPullScriptSendsOnlyWhatChangedSinceTheMarker(t *testing.T) {
	home := t.TempDir()
	key := "-home-runner-work-p"
	dir := filepath.Join(home, ".claude", "projects", key)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.MkdirAll(filepath.Join(dir, "sess1", "subagents"), 0o755))
	old := time.Now().Add(-time.Hour)
	for _, f := range []string{"a.jsonl", "sess1/subagents/agent.jsonl"} {
		must(os.WriteFile(filepath.Join(dir, f), []byte("old\n"), 0o644))
		must(os.Chtimes(filepath.Join(dir, f), old, old))
	}
	marker := filepath.Join(home, claude.MarkerFile)
	must(os.WriteFile(marker, []byte("{}"), 0o644))
	must(os.Chtimes(marker, time.Now().Add(-time.Minute), time.Now().Add(-time.Minute)))
	must(os.WriteFile(filepath.Join(dir, "new.jsonl"), []byte("new\n"), 0o644))
	must(os.WriteFile(filepath.Join(dir, "a.jsonl"), []byte("old\nmore\n"), 0o644)) // continued after the start: newer
	must(os.MkdirAll(filepath.Join(dir, "memory"), 0o755))
	must(os.WriteFile(filepath.Join(dir, "memory", "m.md"), []byte("m"), 0o644))

	cmd := exec.Command("sh", "-c", pullScript, "_", key)
	cmd.Env = append(os.Environ(), "HOME="+home)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("%v", err)
	}
	var names []string
	plain, gerr := tarx.MaybeGunzip(bytes.NewReader(out), 0, nil) // gzip when the host has gzip, as the lease does
	if gerr != nil {
		t.Fatal(gerr)
	}
	tr := tar.NewReader(plain)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, h.Name)
	}
	sort.Strings(names)
	if got := strings.Join(names, ","); got != "./a.jsonl,./memory/m.md,./new.jsonl" {
		t.Fatalf("pulled %s", got)
	}
	// no marker, or no folder: a valid empty archive, exit 0
	for _, h := range []string{t.TempDir()} {
		c := exec.Command("sh", "-c", pullScript, "_", key)
		c.Env = append(os.Environ(), "HOME="+h)
		o, err := c.Output()
		if err != nil {
			t.Fatalf("empty case: %v", err)
		}
		if _, err := tar.NewReader(bytes.NewReader(o)).Next(); err != io.EOF {
			t.Fatalf("want an empty archive, got err=%v", err)
		}
	}
}

func claudeMgr(t *testing.T, env map[string]string) *Manager {
	t.Helper()
	m := newMgr(t, nil)
	m.Getenv = func(k string) string { return env[k] }
	return m
}

func TestPlanClaude(t *testing.T) {
	home := t.TempDir()
	proj := filepath.Join(home, "work", "vinny5")
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	m := claudeMgr(t, map[string]string{"HOME": home})
	d := &config.Delegation{}

	if p, err := m.planClaude(UpOptions{}, d); p != nil || err != nil {
		t.Fatalf("no --claude: no plan: %v %v", p, err)
	}
	if _, err := m.planClaude(UpOptions{Claude: "yes"}, d); err == nil || !strings.Contains(err.Error(), "full") {
		t.Fatalf("bad mode: %v", err)
	}
	p, err := m.planClaude(UpOptions{Claude: "full", ClaudeDir: proj}, d)
	if err != nil {
		t.Fatal(err)
	}
	real, _ := filepath.EvalSymlinks(proj)
	if p.LocalDir != real || p.LeaseDir != "/home/runner/work/vinny5" || !p.Pullback || p.Mode != "full" {
		t.Fatalf("plan: %+v", p)
	}
	if p.ClaudeHome != filepath.Join(home, ".claude") || p.ClaudeJSON != filepath.Join(home, ".claude.json") {
		t.Fatalf("claude paths: %+v", p)
	}
	// the work dir follows BERTH_WORKDIR; --no-claude-pullback turns pull-back off; the version comes from the config
	m = claudeMgr(t, map[string]string{"HOME": home, "BERTH_WORKDIR": "/home/runner/w2", "CLAUDE_CONFIG_DIR": filepath.Join(home, "cc")})
	d = &config.Delegation{Claude: config.ClaudeConfig{Version: "2.0.1"}}
	p, err = m.planClaude(UpOptions{Claude: "full", ClaudeDir: proj, NoClaudePullback: true}, d)
	if err != nil || p.LeaseDir != "/home/runner/w2/vinny5" || p.Pullback || p.Version != "2.0.1" || p.ClaudeHome != filepath.Join(home, "cc") || p.ClaudeJSON != filepath.Join(home, "cc", ".claude.json") {
		t.Fatalf("plan: %+v %v", p, err)
	}
	// agent mode has no folder and no pull-back
	p, err = m.planClaude(UpOptions{Claude: "config"}, d)
	if err != nil || p.LocalDir != "" || p.Pullback {
		t.Fatalf("config mode: %+v %v", p, err)
	}
	// refused: not a folder, and the home itself
	if _, err := m.planClaude(UpOptions{Claude: "full", ClaudeDir: filepath.Join(home, "nope")}, d); err == nil {
		t.Fatal("a missing folder must be refused")
	}
	if _, err := m.planClaude(UpOptions{Claude: "full", ClaudeDir: home}, d); err == nil || !strings.Contains(err.Error(), "whole home") {
		t.Fatalf("the home as project must be refused: %v", err)
	}
	// an invalid version in the config is a note and auto is used (nothing that could reach the install script)
	d = &config.Delegation{Claude: config.ClaudeConfig{Version: "1;reboot"}}
	p, err = m.planClaude(UpOptions{Claude: "config"}, d)
	if err != nil || strings.Contains(p.Version, ";") {
		t.Fatalf("bad version: %+v %v", p, err)
	}
}

func TestClaudeAnnotation(t *testing.T) {
	for _, tc := range []struct {
		plan *claudePlan
		anno string
		mode string
		pull bool
	}{
		{nil, "", "", false},
		{&claudePlan{Mode: "full", Pullback: true}, "full", "full", true},
		{&claudePlan{Mode: "full", Pullback: false}, "full,nopull", "full", false},
		{&claudePlan{Mode: "config"}, "config", "config", true},
	} {
		got := claudeAnnoValue(tc.plan)
		if got != tc.anno {
			t.Errorf("anno = %q, want %q", got, tc.anno)
		}
		pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{AnnoClaude: got}}}
		if mode, pull := claudeAnno(pod); mode != tc.mode || (tc.mode != "" && pull != tc.pull) {
			t.Errorf("claudeAnno(%q) = %q, %v", got, mode, pull)
		}
	}
}

func TestClaudeToolsAreAddedForTheInstaller(t *testing.T) {
	pol := &config.Policy{
		Overlay: &config.Overlay{Image: "ghcr.io/x/tools:1", Mode: config.OverlayVolume},
		Toolbox: &config.Toolbox{Image: "ghcr.io/x/toolbox:1"},
	}
	pr := &Principal{Policy: pol, Class: "human"}
	tools, notes, err := leaseTools(pr, "none")
	if err != nil {
		t.Fatal(err)
	}
	tools, notes, err = claudeTools(pr, tools, notes)
	if err != nil || strings.Join(tools, ",") != "bash,curl" {
		t.Fatalf("tools = %v, %v", tools, err)
	}
	if len(notes) == 0 || !strings.Contains(strings.Join(notes, " "), "--claude needs") {
		t.Fatalf("notes = %v", notes)
	}
	// already there: no note
	tools, notes, _ = leaseTools(pr, "")
	if t2, n2, err := claudeTools(pr, tools, notes); err != nil || len(n2) != len(notes) || len(t2) != len(tools) {
		t.Fatalf("defaults already have bash and curl: %v %v %v", t2, n2, err)
	}
	// a class that may not have bash: an error that says so
	pol.Classes = map[string]config.Scope{"agent": {Tools: &config.ToolSet{Allowed: []string{"git", "jq"}}}}
	agent := &Principal{Policy: pol, Class: "agent"}
	atools, anotes, err := leaseTools(agent, "git")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := claudeTools(agent, atools, anotes); err == nil || !strings.Contains(err.Error(), "--claude needs") {
		t.Fatalf("want an error when the class may not have bash: %v", err)
	}
	// no toolbox: nothing to add, the lease has what its image has
	plain := &Principal{Policy: &config.Policy{}, Class: "human"}
	if t3, _, err := claudeTools(plain, nil, nil); err != nil || len(t3) != 0 {
		t.Fatalf("no toolbox: %v %v", t3, err)
	}
}

func TestClaudeInfoLine(t *testing.T) {
	tr := true
	fl := false
	if got := claudeLine(&config.Delegation{}); !strings.Contains(got, "your login is copied") || !strings.Contains(got, "300 MB") || !strings.Contains(got, "auto") {
		t.Fatalf("default: %s", got)
	}
	_ = tr
	if got := claudeLine(&config.Delegation{Claude: config.ClaudeConfig{Credentials: &fl, Max: "1GB", Version: "2.1.358"}}); !strings.Contains(got, "no login copied") || !strings.Contains(got, "1.0 GB") || !strings.Contains(got, "2.1.358") {
		t.Fatalf("custom: %s", got)
	}
	if got := claudeLine(&config.Delegation{Env: []config.EnvEntry{{Name: "CLAUDE_CODE_OAUTH_TOKEN"}}}); !strings.Contains(got, "CLAUDE_CODE_OAUTH_TOKEN") {
		t.Fatalf("token: %s", got)
	}
}

// Where sessions come back to is this machine's record, never something read from the lease.
func TestPullTargetUsesOnlyThisMachinesRecord(t *testing.T) {
	cache, home := t.TempDir(), t.TempDir()
	proj := filepath.Join(home, "work", "p")
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	real, _ := filepath.EvalSymlinks(proj)
	m := claudeMgr(t, map[string]string{"HOME": home, "XDG_CACHE_HOME": cache})
	uid := "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "cl1", Namespace: testNS, UID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"}}
	_ = uid

	// no record, no folder named: refused with the way out
	if _, why, ok := m.pullTarget(pod, ""); ok || !strings.Contains(why, "no record") || !strings.Contains(why, "--claude-dir") {
		t.Fatalf("without a record: %q %v", why, ok)
	}
	// no record, a folder named: the key is worked out here
	st, why, ok := m.pullTarget(pod, proj)
	if !ok || st.LocalDir != real || st.LeaseDir != "/home/runner/work/p" || st.ClaudeHome != filepath.Join(home, ".claude") {
		t.Fatalf("with --claude-dir: %+v %q %v", st, why, ok)
	}
	if _, why, ok := m.pullTarget(pod, filepath.Join(home, "missing")); ok || !strings.Contains(why, "not a folder") {
		t.Fatalf("a folder that is not there: %q %v", why, ok)
	}
	// a record: it is what counts, even when another folder is named
	m.recordClaude(pod, &claudePlan{Mode: "full", LocalDir: real, LeaseDir: "/home/runner/work/p", Pullback: true, ClaudeHome: filepath.Join(home, ".claude")})
	if _, err := os.Stat(filepath.Join(cache, "berth", "claude", testNS+"__cl1__"+string(pod.UID)+".json")); err != nil {
		t.Fatalf("the record must be written under the cache folder: %v", err)
	}
	other := filepath.Join(home, "other")
	if err := os.MkdirAll(other, 0o755); err != nil {
		t.Fatal(err)
	}
	st, _, ok = m.pullTarget(pod, other)
	if !ok || st.LocalDir != real {
		t.Fatalf("the record must win over --claude-dir: %+v", st)
	}
	// another pod with the same name (a new lease) has another uid: no record again
	pod2 := pod.DeepCopy()
	pod2.UID = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
	if _, _, ok := m.pullTarget(pod2, ""); ok {
		t.Fatal("a new pod must not inherit an old pod's record")
	}
	m.forgetClaude(string(pod.UID), "cl1")
	if _, _, ok := m.pullTarget(pod, ""); ok {
		t.Fatal("a forgotten record must be gone")
	}
}
