//go:build e2e

package e2e

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/Marble-rnd/berth/internal/claude"
)

const dummyToken = "DUMMY-ACCESS-TOKEN-5c1e"

// localClaudeVersion is the version of the claude on the machine running the test; the test pins that version in the lease so the check is exact. When there
// is no claude here a released version is used.
func localClaudeVersion() string {
	if out, err := exec.Command("claude", "--version").Output(); err == nil {
		if m := regexp.MustCompile(`^([0-9]+\.[0-9]+\.[0-9]+)`).FindStringSubmatch(strings.TrimSpace(string(out))); m != nil {
			return m[1]
		}
	}
	return "2.1.358"
}

// readLocal reads a file below the synthetic home; "" when it is not there.
func readLocal(p string) string {
	b, err := os.ReadFile(p)
	if err != nil {
		return ""
	}
	return string(b)
}

// Claude Code in a lease: berth up --claude installs it, logs it in, copies the config, the project's code and its sessions, and brings new sessions back.
// Nothing here logs in to a real Claude: the credentials are a dummy, and claude is only started with --version.
//
//	BERTH_TOOLS=berth-tools:dev-... BERTH_TOOLBOX=berth-toolbox:dev-... BERTH_CONTEXT=kind-... go test -tags e2e ./e2e/ -run TestClaudeInALease -v
func TestClaudeInALease(t *testing.T) {
	tools, toolbox := os.Getenv("BERTH_TOOLS"), os.Getenv("BERTH_TOOLBOX")
	if tools == "" || toolbox == "" {
		t.Skip("set BERTH_TOOLS and BERTH_TOOLBOX to images loaded into the cluster")
	}
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	t.Cleanup(setPolicy(t, toolsPolicy(tools, toolbox)))
	t.Setenv("BERTH_IMAGE", "")

	// --- a synthetic laptop: a home with ~/.claude, ~/.claude.json and a git project folder
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ch := filepath.Join(home, ".claude")
	proj := filepath.Join(home, "work", "proj")
	key := claude.ProjectKey(proj)
	leaseKey := claude.ProjectKey("/home/runner/work/proj")
	sessions := filepath.Join(ch, "projects", key)
	version := localClaudeVersion()

	writeFiles(t, ch, map[string]string{
		"settings.json":                  `{"theme":"dark","hooks":{"cmd":"` + home + `/.claude/hook.sh"}}`,
		"CLAUDE.md":                      "# my instructions",
		"skills/s1/SKILL.md":             "skill one",
		"plugins/installed_plugins.json": `{"version":2,"plugins":{"p@m":[{"installPath":"` + home + `/.claude/plugins/cache/p"}]}}`,
		"plugins/cache/p/plugin.txt":     "plugin content",
		"history.jsonl":                  "private history",
		"cache/c.txt":                    "cache",
		".credentials.json":              `{"claudeAiOauth":{"accessToken":"` + dummyToken + `"}}`,
		"projects/" + key + "/aaaaaaaa-1111-4111-8111-aaaaaaaaaaaa.jsonl":       "line1\nline2\n",
		"projects/" + key + "/bbbbbbbb-2222-4222-8222-bbbbbbbbbbbb.jsonl":       "s2 original\n",
		"projects/" + key + "/aaaaaaaa-1111-4111-8111-aaaaaaaaaaaa/sub/a.jsonl": "subagent\n",
		"projects/" + key + "/memory/m.md":                                      "memory note",
		"projects/-some-other-project/x.jsonl":                                  "other project",
	})
	writeFiles(t, home, map[string]string{
		".claude.json": `{"userID":"u-secret","oauthAccount":{"emailAddress":"a@b"},"theme":"light","cachedFeatureFlags":{"a":true},
		  "mcpServers":{"gh":{"command":"` + home + `/bin/mcp-gh"}},
		  "projects":{"` + proj + `":{"allowedTools":["Bash(git:*)"],"lastCost":3.2},"/elsewhere":{"allowedTools":["Edit"]}}}`,
	})
	writeFiles(t, proj, map[string]string{
		".gitignore": "node_modules/\n*.log\n",
		"a.go":       "package a",
		"new.txt":    "untracked but not ignored",
	})
	writeFiles(t, proj, map[string]string{"node_modules/x/i.js": "ignored", "debug.log": "ignored"})
	for _, args := range [][]string{{"init", "-q"}, {"add", ".gitignore", "a.go"}, {"-c", "user.email=t@t", "-c", "user.name=t", "commit", "-q", "-m", "c"}} {
		c := exec.Command("git", args...)
		c.Dir = proj
		if out, err := c.CombinedOutput(); err != nil {
			t.Skipf("git not usable: %v %s", err, out)
		}
	}
	env := []string{"HOME=" + home, "XDG_CACHE_HOME=" + filepath.Join(home, ".cache")}

	cfgFile := filepath.Join(t.TempDir(), "cfg.yaml")
	setConfig := func(raw string) {
		t.Helper()
		if err := os.WriteFile(cfgFile, []byte(raw), 0o644); err != nil {
			t.Fatal(err)
		}
		must(t, berth(nil, "", "config", cfgFile), "config")
	}
	t.Cleanup(func() { setConfig("") })
	setConfig("claude:\n  version: " + version + "\n")

	names := []string{"cl1", "cl2", "cl3", "cl4"}
	t.Cleanup(func() { berth(nil, "", append([]string{"down", "-y"}, names...)...) })
	inLease := func(lease, script string) string {
		t.Helper()
		return strings.TrimSpace(must(t, berth(nil, "", "exec", lease, "sh", "-c", script), "exec "+script).out)
	}

	// --- a bad folder stops before anything is created
	if r := berth(env, "", "up", "debian13", "--name", "cl0", "--no-aws", "--claude", "--claude-dir", filepath.Join(home, "nope")); r.code == 0 {
		t.Fatalf("a missing --claude-dir must fail: %+v", r)
	} else if !strings.Contains(r.err, "is not a folder") {
		t.Errorf("message: %s", r.err)
	}
	if strings.Contains(must(t, berth(nil, "", "ps", "-a"), "ps").out, "cl0") {
		t.Error("nothing may be created for a bad --claude-dir")
	}

	// --- cl1: full, on debian13 (pull-back on)
	r := must(t, berth(env, "", "up", "debian13", "--name", "cl1", "--no-aws", "--claude", "--claude-dir", proj), "up --claude")
	for _, want := range []string{"claude: logged in with your credentials", "claude: config ", "2 sessions", "code ", "-> work/proj", "come back to"} {
		contains(t, r.err, want, "up --claude messages")
	}
	if readyAt(r.err, "cl1") < 0 {
		t.Errorf("up --claude has no ready line for cl1:\n%s", r.err)
	}
	if strings.Contains(r.err+r.out, dummyToken) {
		t.Errorf("the credentials must never be printed:\n%s", r.err)
	}
	// claude is installed in the pinned version and starts
	contains(t, inLease("cl1", "claude --version"), version, "claude --version in the lease")
	// the config pack: rewritten for the lease, nothing private
	settings := inLease("cl1", "cat ~/.claude/settings.json")
	if !strings.Contains(settings, "/home/runner/.claude/hook.sh") || strings.Contains(settings, home) {
		t.Errorf("settings.json must have the lease's home path: %s", settings)
	}
	if got := inLease("cl1", "cat ~/.claude/CLAUDE.md ~/.claude/skills/s1/SKILL.md ~/.claude/plugins/cache/p/plugin.txt"); !strings.Contains(got, "# my instructions") || !strings.Contains(got, "skill one") || !strings.Contains(got, "plugin content") {
		t.Errorf("config pack content: %s", got)
	}
	plug := inLease("cl1", "cat ~/.claude/plugins/installed_plugins.json")
	if !strings.Contains(plug, "/home/runner/.claude/plugins/cache/p") || strings.Contains(plug, home) {
		t.Errorf("installed_plugins.json not rewritten: %s", plug)
	}
	if got := inLease("cl1", "ls ~/.claude/history.jsonl ~/.claude/cache 2>&1 | grep -c 'No such file'"); got != "2" {
		t.Errorf("history and cache must not be copied (missing count %s)", got)
	}
	// ~/.claude.json: trimmed, the lease's project trusted
	cj := inLease("cl1", "cat ~/.claude.json")
	for _, want := range []string{`"hasTrustDialogAccepted": true`, `"/home/runner/work/proj"`, `"/home/runner/bin/mcp-gh"`, `"Bash(git:*)"`, `"theme": "light"`} {
		contains(t, cj, want, ".claude.json")
	}
	for _, bad := range []string{"u-secret", "a@b", "cachedFeatureFlags", "/elsewhere", "lastCost", home} {
		if strings.Contains(cj, bad) {
			t.Errorf(".claude.json must not contain %q:\n%s", bad, cj)
		}
	}
	// the login: a private plain copy, and its content is in no process argument list in the lease
	if got := inLease("cl1", "stat -c %a ~/.claude/.credentials.json; cat ~/.claude/.credentials.json"); !strings.HasPrefix(got, "600\n") || !strings.Contains(got, dummyToken) {
		t.Errorf("credentials file: %q", got)
	}
	if got := inLease("cl1", `for p in /proc/[0-9]*/cmdline; do tr '\0' ' ' < $p 2>/dev/null; echo; done | grep -c 'DUMMY-ACCESS-TOKE[N]' || true`); got != "0" {
		t.Errorf("the credentials appeared in %s process command lines", got)
	}
	// the code: git's view of the folder, with .git
	code := inLease("cl1", "cd ~/work/proj && ls -A | tr '\\n' ' '; echo; git status --short | wc -l; ls node_modules debug.log 2>&1 | grep -c 'No such file'")
	for _, want := range []string{"a.go", ".gitignore", "new.txt", ".git"} {
		contains(t, code, want, "code in the lease")
	}
	if strings.Contains(strings.SplitN(code, "\n", 2)[0], "node_modules") || strings.Contains(strings.SplitN(code, "\n", 2)[0], "debug.log") {
		t.Errorf("ignored files must not be copied: %s", code)
	}
	// the sessions, under the lease's key, without the other project's
	ls := inLease("cl1", "cd ~/.claude/projects && ls; cd ./"+leaseKey+" && find . -type f | sort | tr '\\n' ' '")
	for _, want := range []string{leaseKey, "./aaaaaaaa-1111-4111-8111-aaaaaaaaaaaa.jsonl", "./bbbbbbbb-2222-4222-8222-bbbbbbbbbbbb.jsonl", "./aaaaaaaa-1111-4111-8111-aaaaaaaaaaaa/sub/a.jsonl", "./memory/m.md"} {
		contains(t, ls, want, "sessions in the lease")
	}
	if strings.Contains(ls, "-some-other-project") {
		t.Errorf("only this folder's sessions may be copied: %s", ls)
	}
	// the marker says where the sessions belong
	contains(t, inLease("cl1", "cat ~/.berth-claude.json"), key, "marker has the laptop's key")
	contains(t, must(t, berth(nil, "", "info"), "info").out, "berth up IMAGE --claude: your login is copied", "berth info")

	// --- berth claude: runs claude in the project folder (claude is swapped for a probe in the lease, so what is checked is where and how it is started)
	inLease("cl1", `mv ~/.local/bin/claude ~/.local/bin/claude.real; printf '#!/bin/sh\npwd; echo "args: $*"\n' > ~/.local/bin/claude; chmod +x ~/.local/bin/claude`)
	r = must(t, berth(env, "", "claude", "cl1", "--", "--resume", "abc"), "berth claude")
	contains(t, r.out, "/home/runner/work/proj", "berth claude starts in the project folder")
	contains(t, r.out, "args: --resume abc", "berth claude passes its arguments")
	inLease("cl1", `mv ~/.local/bin/claude.real ~/.local/bin/claude`)

	// --- pull-back when the last session closes: a new session, a continued one, a new memory file
	r = must(t, berth(env, "", "exec", "cl1", "sh", "-c",
		"cd ~/.claude/projects/"+leaseKey+" && echo new-session > cccccccc-3333-4333-8333-cccccccccccc.jsonl && echo line3 >> aaaaaaaa-1111-4111-8111-aaaaaaaaaaaa.jsonl && echo n > memory/n.md"), "exec that makes sessions")
	contains(t, r.err, "claude: brought back 3 files from cl1", "pull-back message")
	if got := readLocal(filepath.Join(sessions, "cccccccc-3333-4333-8333-cccccccccccc.jsonl")); got != "new-session\n" {
		t.Errorf("a new session must come back, got %q", got)
	}
	if got := readLocal(filepath.Join(sessions, "aaaaaaaa-1111-4111-8111-aaaaaaaaaaaa.jsonl")); got != "line1\nline2\nline3\n" {
		t.Errorf("a continued session must replace the shorter local one, got %q", got)
	}
	if got := readLocal(filepath.Join(sessions, "memory", "n.md")); got != "n\n" {
		t.Errorf("a new memory file must come back, got %q", got)
	}
	if got := readLocal(filepath.Join(sessions, "bbbbbbbb-2222-4222-8222-bbbbbbbbbbbb.jsonl")); got != "s2 original\n" {
		t.Errorf("an untouched session stays as it was, got %q", got)
	}
	// diverged: both sides changed s2; yours is kept, the lease's is saved next to it; nothing local is deleted
	writeFiles(t, sessions, map[string]string{"bbbbbbbb-2222-4222-8222-bbbbbbbbbbbb.jsonl": "s2 original\nlocal change\n", "only-local.jsonl": "keep me\n"})
	inLease("cl1", "cd ~/.claude/projects/"+leaseKey+" && printf 'lease rewrote this\\n' > bbbbbbbb-2222-4222-8222-bbbbbbbbbbbb.jsonl")
	r = must(t, berth(env, "", "claude", "pull", "cl1"), "berth claude pull")
	contains(t, r.err, "bbbbbbbb-2222-4222-8222-bbbbbbbbbbbb.jsonl changed here and in the lease", "diverged message")
	if got := readLocal(filepath.Join(sessions, "bbbbbbbb-2222-4222-8222-bbbbbbbbbbbb.jsonl")); got != "s2 original\nlocal change\n" {
		t.Errorf("the local file must be kept, got %q", got)
	}
	if got := readLocal(filepath.Join(sessions, "bbbbbbbb-2222-4222-8222-bbbbbbbbbbbb.from-cl1.jsonl")); got != "lease rewrote this\n" {
		t.Errorf("the lease's version must be saved next to it, got %q", got)
	}
	if readLocal(filepath.Join(sessions, "only-local.jsonl")) != "keep me\n" {
		t.Error("nothing local may be deleted")
	}
	// a second pull has nothing new
	contains(t, must(t, berth(env, "", "claude", "pull", "cl1"), "second pull").err, "no new sessions in cl1", "idempotent pull")

	// --- cl2: a bare alpine (no bash, no tools) with --no-claude-pullback: bash and curl come with --claude, sessions stay until pulled by hand
	r = must(t, berth(env, "", "up", "alpine322", "--name", "cl2", "--no-aws", "--tools", "none", "--claude", "--claude-dir", proj, "--no-claude-pullback"), "up cl2")
	contains(t, r.err, "tools: bash, curl added (--claude needs them)", "implied tools")
	contains(t, inLease("cl2", "claude --version"), version, "claude --version on alpine")
	contains(t, inLease("cl2", "ls ~/work/proj"), "a.go", "code on alpine")
	before := readLocal(filepath.Join(sessions, "aaaaaaaa-1111-4111-8111-aaaaaaaaaaaa.jsonl"))
	must(t, berth(env, "", "exec", "cl2", "sh", "-c", "echo from-cl2 >> ~/.claude/projects/"+leaseKey+"/aaaaaaaa-1111-4111-8111-aaaaaaaaaaaa.jsonl"), "exec on cl2")
	if readLocal(filepath.Join(sessions, "aaaaaaaa-1111-4111-8111-aaaaaaaaaaaa.jsonl")) != before {
		t.Error("--no-claude-pullback: nothing may come back by itself")
	}
	r = must(t, berth(env, "", "claude", "pull", "cl2"), "pull by hand")
	contains(t, r.err, "brought back", "manual pull")
	if got := readLocal(filepath.Join(sessions, "aaaaaaaa-1111-4111-8111-aaaaaaaaaaaa.jsonl")); !strings.HasSuffix(got, "line3\nfrom-cl2\n") {
		t.Errorf("the manual pull must bring the session back, got %q", got)
	}

	// --- cl3: --claude=config copies no code and no sessions, and has nothing to pull
	r = must(t, berth(env, "", "up", "debian13", "--name", "cl3", "--no-aws", "--claude=config"), "up --claude=config")
	contains(t, r.err, "claude: logged in with your credentials", "agent mode logs in")
	contains(t, inLease("cl3", "claude --version"), version, "claude in agent mode")
	if got := inLease("cl3", "ls ~/work/proj ~/.claude/projects 2>&1 | grep -c 'No such file'"); got != "2" {
		t.Errorf("config mode must copy no code and no sessions (missing count %s)", got)
	}
	if cj := inLease("cl3", "cat ~/.claude.json"); strings.Contains(cj, "projects") || !strings.Contains(cj, "hasCompletedOnboarding") {
		t.Errorf("config mode .claude.json: %s", cj)
	}
	if r := berth(env, "", "claude", "pull", "cl3"); r.code == 0 || !strings.Contains(r.err, "--claude=config") {
		t.Errorf("pull on a config lease must say so: %+v", r)
	}
	if r := berth(env, "", "claude", "pull", "cl4-none"); r.code == 0 {
		t.Errorf("pull on a missing lease must fail: %+v", r)
	}

	must(t, berth(env, "", "down", "cl3"), "down cl3 (the kind quota is three pods)")

	// --- berth run --claude: the command runs in the project folder; sessions it makes come back before the lease is removed
	r = must(t, berth(env, "", "run", "--claude", "--claude-dir", proj, "--name", "cl4", "debian13", "sh", "-c",
		"pwd; echo from-run >> ~/.claude/projects/"+leaseKey+"/aaaaaaaa-1111-4111-8111-aaaaaaaaaaaa.jsonl"), "run --claude")
	contains(t, r.out, "/home/runner/work/proj", "run starts in the project folder")
	if got := readLocal(filepath.Join(sessions, "aaaaaaaa-1111-4111-8111-aaaaaaaaaaaa.jsonl")); !strings.HasSuffix(got, "from-run\n") {
		t.Errorf("sessions made by berth run must come back before the lease goes, got %q", got)
	}
	if strings.Contains(must(t, berth(nil, "", "ps"), "ps").out, "cl4") {
		t.Error("berth run must remove its lease")
	}

	// --- a lease is not trusted: it tampers with its marker and sends names that are not sessions, and nothing local changes except the right project folder
	projectsDir := filepath.Join(ch, "projects")
	listProjects := func() string {
		ents, _ := os.ReadDir(projectsDir)
		var n []string
		for _, e := range ents {
			n = append(n, e.Name())
		}
		return strings.Join(n, ",")
	}
	projectsBefore := listProjects()
	canary := filepath.Join(home, "canary")
	writeFiles(t, canary, map[string]string{"keep.txt": "untouched"})
	inLease("cl1", `printf '{"version":1,"mode":"full","localDir":"`+canary+`","localKey":"..","leaseDir":"/home/runner/work/proj","leaseKey":"../../x","pullback":true}' > ~/.berth-claude.json`)
	inLease("cl1", "cd ~/.claude/projects/"+leaseKey+` && echo after-tamper >> aaaaaaaa-1111-4111-8111-aaaaaaaaaaaa.jsonl && echo x > 'weird;name.jsonl' && echo y > notes.txt && mkdir -p memory/deep && echo z > memory/deep/ok.md`)
	r = must(t, berth(env, "", "exec", "cl1", "true"), "exec after the marker was tampered with")
	contains(t, r.err, "did not look like Claude sessions", "names that are not sessions are reported")
	// the session comes back to the right folder: continued in place, or (other leases continued the same session here meanwhile, so the two diverged)
	// saved next to the local one as <id>.from-cl1.jsonl
	if got := readLocal(filepath.Join(sessions, "aaaaaaaa-1111-4111-8111-aaaaaaaaaaaa.jsonl")) +
		readLocal(filepath.Join(sessions, "aaaaaaaa-1111-4111-8111-aaaaaaaaaaaa.from-cl1.jsonl")); !strings.Contains(got, "after-tamper\n") {
		t.Errorf("the session must still come back to the right folder, got %q", got)
	}
	if got := readLocal(filepath.Join(sessions, "memory", "deep", "ok.md")); got != "z\n" {
		t.Errorf("a normal nested memory file must come back, got %q", got)
	}
	for _, bad := range []string{"weird;name.jsonl", "notes.txt"} {
		if _, err := os.Stat(filepath.Join(sessions, bad)); err == nil {
			t.Errorf("%s is not a session file and must not be brought back", bad)
		}
	}
	if after := listProjects(); after != projectsBefore {
		t.Errorf("the lease's marker must not create or pick another project folder: before %q, after %q", projectsBefore, after)
	}
	if got := readLocal(filepath.Join(canary, "keep.txt")); got != "untouched" {
		t.Errorf("the folder the marker named changed: %q", got)
	}
	if ents, _ := os.ReadDir(canary); len(ents) != 1 {
		t.Errorf("something was written into the folder the marker named: %v", ents)
	}
	if _, err := os.Stat(filepath.Join(ch, "x")); err == nil {
		t.Error("the climbing key wrote outside the projects folder")
	}

	// --- berth down hands back what is left (this machine has the record), and an ended lease says so plainly
	must(t, berth(nil, "", "exec", "cl1", "sh", "-c", "echo last >> ~/.claude/projects/"+leaseKey+"/cccccccc-3333-4333-8333-cccccccccccc.jsonl"), "last edit (from a client with no record: nothing comes back)")
	if strings.Contains(readLocal(filepath.Join(sessions, "cccccccc-3333-4333-8333-cccccccccccc.jsonl")), "last") {
		t.Error("a client that has no record of the lease must not bring sessions back by itself")
	}
	r = must(t, berth(env, "", "down", "cl1"), "down")
	contains(t, r.err, "brought back", "berth down brings sessions back")
	if got := readLocal(filepath.Join(sessions, "cccccccc-3333-4333-8333-cccccccccccc.jsonl")); !strings.HasSuffix(got, "last\n") {
		t.Errorf("berth down must hand back the last session before the lease goes, got %q", got)
	}
	if r := berth(env, "", "claude", "pull", "cl1"); r.code == 0 || !strings.Contains(r.err, "there is no lease cl1") {
		t.Errorf("pull after down: %+v", r)
	}
	// the record of an ended lease is forgotten
	if ents, _ := os.ReadDir(filepath.Join(home, ".cache", "berth", "claude")); len(ents) != 1 { // only cl2 is still up; cl1, cl3 and cl4 are gone
		var n []string
		for _, e := range ents {
			n = append(n, e.Name())
		}
		t.Errorf("records of ended leases must be removed, left: %v", n)
	}
}
