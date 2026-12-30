//go:build e2e

package e2e

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Marble-rnd/berth/internal/claude"
)

// berth up --claude with more sessions than the cap sends the NEWEST ones that fit under claude: {sessions_max} and says so in plain words; sessions: all sends
// everything (and says the cap is ignored); sessions: none sends none; when not even the newest fits, nothing is sent and the largest sessions are named.
//
//	BERTH_TOOLS=berth-tools:dev-... BERTH_TOOLBOX=berth-toolbox:dev-... BERTH_CONTEXT=kind-... go test -tags e2e ./e2e/ -run TestClaudeSessionsWithinTheCap -v
func TestClaudeSessionsWithinTheCap(t *testing.T) {
	tools, toolbox := os.Getenv("BERTH_TOOLS"), os.Getenv("BERTH_TOOLBOX")
	if tools == "" || toolbox == "" {
		t.Skip("set BERTH_TOOLS and BERTH_TOOLBOX to images loaded into the cluster")
	}
	t.Cleanup(setPolicy(t, toolsPolicy(tools, toolbox)))
	t.Setenv("BERTH_IMAGE", "")

	home, err := os.MkdirTemp("", "berth-sess-")
	if err != nil {
		t.Fatal(err)
	}
	if home, err = filepath.EvalSymlinks(home); err != nil {
		t.Fatal(err)
	}
	proj := filepath.Join(home, "work", "proj")
	key := claude.ProjectKey(proj)
	leaseKey := claude.ProjectKey("/home/runner/work/proj")
	folder := filepath.Join(home, ".claude", "projects", key)
	ids := []string{"aaaaaaaa-1111-4111-8111-aaaaaaaaaaaa", "bbbbbbbb-2222-4222-8222-bbbbbbbbbbbb", "cccccccc-3333-4333-8333-cccccccccccc", "dddddddd-4444-4444-8444-dddddddddddd", "eeeeeeee-5555-4555-8555-eeeeeeeeeeee"}
	writeFiles(t, filepath.Join(home, ".claude"), map[string]string{"settings.json": "{}", ".credentials.json": `{"claudeAiOauth":{"accessToken":"` + dummyToken + `"}}`})
	writeFiles(t, proj, map[string]string{"a.txt": "code"})
	for i, id := range ids { // ids[0] is the newest; each session is exactly 2 MB
		writeFiles(t, folder, map[string]string{id + ".jsonl": strings.Repeat("0123456789abcdef", 128<<10)})
		when := time.Now().Add(-time.Duration(i+1) * time.Hour)
		os.Chtimes(filepath.Join(folder, id+".jsonl"), when, when)
	}
	env := []string{"HOME=" + home, "XDG_CACHE_HOME=" + filepath.Join(home, ".cache")}
	version := localClaudeVersion()

	cfgFile := filepath.Join(t.TempDir(), "cfg.yaml")
	setConfig := func(raw string) {
		t.Helper()
		if err := os.WriteFile(cfgFile, []byte(raw), 0o644); err != nil {
			t.Fatal(err)
		}
		must(t, berth(nil, "", "config", cfgFile), "config")
	}
	t.Cleanup(func() { setConfig("") })
	names := []string{"sc0", "sc1", "sc2", "sc3"}
	t.Cleanup(func() { berth(nil, "", append([]string{"down", "-y"}, names...)...) })
	held := func(lease string) []string {
		out := must(t, berth(nil, "", "exec", lease, "sh", "-c", "cd ~/.claude/projects/"+leaseKey+" 2>/dev/null && ls *.jsonl 2>/dev/null; true"), "ls sessions").out
		return strings.Fields(out)
	}
	cfg := func(extra string) string {
		return fmt.Sprintf("claude:\n  version: %s\n  config: [settings.json]\n%s", version, extra)
	}

	// --- nothing fits: even the newest session (2 MB) is over a 1 MB cap
	setConfig(cfg("  sessions_max: 1MB\n"))
	r := must(t, berth(env, "", "up", "debian13", "--name", "sc0", "--no-aws", "--claude", "--claude-dir", proj), "up, nothing fits")
	contains(t, r.err, "claude: sessions: none sent: the newest of this folder's 5 is 2 MB, over the 1 MB cap. Largest: ", "nothing fits")
	contains(t, r.err, "--claude-sessions all", "the way out is named")
	if got := held("sc0"); len(got) != 0 {
		t.Errorf("sc0 must hold no sessions: %v", got)
	}

	// --- recent: 5 MB holds the two newest (4 MB); the third would make 6 MB
	setConfig(cfg("  sessions_max: 5MB\n"))
	r = must(t, berth(env, "", "up", "debian13", "--name", "sc1", "--no-aws", "--claude", "--claude-dir", proj), "up, recent")
	contains(t, r.err, "claude: sessions: sent the 2 newest of 5 (4 MB); 3 older ones (6 MB) stay on your laptop", "recent message")
	if strings.Contains(r.err, "of this folder is") {
		t.Errorf("the old confusing message came back: %s", r.err)
	}
	if got := held("sc1"); strings.Join(got, " ") != ids[0]+".jsonl "+ids[1]+".jsonl" {
		t.Errorf("sc1 must hold exactly the two newest sessions, got %v", got)
	}

	// --- all: the cap is ignored, with a warning
	r = must(t, berth(env, "", "up", "debian13", "--name", "sc2", "--no-aws", "--claude", "--claude-dir", proj, "--claude-sessions", "all"), "up, all")
	contains(t, r.err, "sending all 5", "all message")
	contains(t, r.err, "sessions: all ignores the 5 MB cap", "all warns about the cap")
	if got := held("sc2"); len(got) != 5 {
		t.Errorf("sc2 must hold all five: %v", got)
	}

	// the quota is three pods: end the first three before the next
	must(t, berth(nil, "", "down", "-y", "sc0", "sc1", "sc2"), "down the first leases")

	// --- none (from the config)
	setConfig(cfg("  sessions: none\n"))
	r = must(t, berth(env, "", "up", "debian13", "--name", "sc3", "--no-aws", "--claude", "--claude-dir", proj), "up, none")
	contains(t, r.err, "claude: sessions: not sent (sessions: none)", "none message")
	if got := held("sc3"); len(got) != 0 {
		t.Errorf("sc3 must hold no sessions: %v", got)
	}
	// a wrong flag value stops before anything is created
	if r := berth(env, "", "up", "debian13", "--name", "sc4", "--no-aws", "--claude", "--claude-dir", proj, "--claude-sessions", "some"); r.code == 0 || !strings.Contains(r.err, "not recent, all or none") {
		t.Errorf("a bad --claude-sessions: %+v", r)
	}
}
