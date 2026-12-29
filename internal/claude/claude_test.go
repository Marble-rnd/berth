package claude

import (
	"archive/tar"
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/Marble-rnd/berth/internal/tarx"
)

func TestProjectKey(t *testing.T) {
	for in, want := range map[string]string{
		"/home/vladsp/work/flare/kubeman":    "-home-vladsp-work-flare-kubeman",
		"/home/vladsp/work/flare/kubeman/":   "-home-vladsp-work-flare-kubeman",
		"/home/runner/work/vinny5":           "-home-runner-work-vinny5",
		"/home/vladsp/.claude/jobs/7b7f/tmp": "-home-vladsp--claude-jobs-7b7f-tmp",
		"/tmp/a_b.c-d e":                     "-tmp-a-b-c-d-e",
		"/home/ünï/x":                        "-home--n--x",
		"/home/me/🚀":                         "-home-me---",
		"/":                                  "-",
	} {
		if got := ProjectKey(in); got != want {
			t.Errorf("ProjectKey(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestReplacePath(t *testing.T) {
	for _, tc := range []struct {
		in, want string
		n        int
	}{
		{"/home/vladsp/.claude/plugins/x", "/home/runner/.claude/plugins/x", 1},
		{"bash /home/vladsp/.claude/hook.sh --dir=/home/vladsp", "bash /home/runner/.claude/hook.sh --dir=/home/runner", 2},
		{"/home/vladsp", "/home/runner", 1},
		{"/home/vladsp-old/x", "/home/vladsp-old/x", 0}, // glued to a name character after it
		{"/mnt/home/vladsp/x", "/mnt/home/vladsp/x", 0}, // glued to a path before it
		{"/home/vladsp/a /home/vladsp/b", "/home/runner/a /home/runner/b", 2},
		{"nothing here", "nothing here", 0},
	} {
		got, n := ReplacePath(tc.in, "/home/vladsp", "/home/runner")
		if got != tc.want || n != tc.n {
			t.Errorf("ReplacePath(%q) = %q, %d; want %q, %d", tc.in, got, n, tc.want, tc.n)
		}
	}
}

func TestRewriteHomeJSON(t *testing.T) {
	in := `{"plugins":{"a@m":[{"installPath":"/home/vladsp/.claude/plugins/cache/m/a/1.0","version":"1.0","big":12345678901234567890}]},"note":"keep /var/x"}`
	out, n, err := RewriteHome([]byte(in), "/home/vladsp", "/home/runner")
	if err != nil || n != 1 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	var v map[string]any
	if err := json.Unmarshal(out, &v); err != nil {
		t.Fatalf("output is not JSON: %v", err)
	}
	if !strings.Contains(string(out), `"/home/runner/.claude/plugins/cache/m/a/1.0"`) || strings.Contains(string(out), "vladsp") {
		t.Fatalf("not rewritten: %s", out)
	}
	if !strings.Contains(string(out), "12345678901234567890") { // numbers survive exactly
		t.Fatalf("a big number was mangled: %s", out)
	}
	// nothing to change: the document comes back byte for byte
	same, n, err := RewriteHome([]byte(`{ "a" :  "/var/x" }`), "/home/vladsp", "/home/runner")
	if err != nil || n != 0 || string(same) != `{ "a" :  "/var/x" }` {
		t.Fatalf("untouched document changed: %q %d %v", same, n, err)
	}
	// not JSON, with the path in it: an error, and the caller keeps the original
	if _, _, err := RewriteHome([]byte("/home/vladsp not json"), "/home/vladsp", "/home/runner"); err == nil {
		t.Fatal("want an error for non-JSON")
	}
}

func TestTrimmedClaudeJSON(t *testing.T) {
	raw := `{
	  "numStartups": 400, "userID": "secret-user", "machineID": "m", "oauthAccount": {"emailAddress": "a@b"},
	  "cachedFeatureFlags": {"x": true}, "theme": "dark", "hasCompletedOnboarding": false,
	  "mcpServers": {"gh": {"command": "/home/vladsp/bin/mcp-gh", "env": {"TOKEN": "t"}}},
	  "projects": {
	    "/home/vladsp/work/vinny5": {"allowedTools": ["Bash(git:*)"], "hasTrustDialogAccepted": false, "lastCost": 4.2, "lastSessionId": "abc",
	       "enabledMcpjsonServers": ["x"], "mcpServers": {}},
	    "/home/vladsp/work/other": {"allowedTools": ["Edit"], "hasTrustDialogAccepted": true}
	  }
	}`
	out, kept, err := TrimmedClaudeJSON([]byte(raw), "/home/vladsp/work/vinny5", "/home/runner/work/vinny5", "/home/vladsp", "/home/runner")
	if err != nil {
		t.Fatal(err)
	}
	var v map[string]any
	if err := json.Unmarshal(out, &v); err != nil {
		t.Fatal(err)
	}
	for _, gone := range []string{"userID", "machineID", "oauthAccount", "cachedFeatureFlags", "numStartups"} {
		if _, ok := v[gone]; ok {
			t.Errorf("%s must not reach the lease", gone)
		}
	}
	if v["theme"] != "dark" || v["hasCompletedOnboarding"] != true {
		t.Errorf("theme/onboarding wrong: %v %v", v["theme"], v["hasCompletedOnboarding"])
	}
	if !strings.Contains(string(out), "/home/runner/bin/mcp-gh") {
		t.Errorf("mcp server path not rewritten: %s", out)
	}
	proj := v["projects"].(map[string]any)
	if len(proj) != 1 {
		t.Fatalf("exactly one project expected, got %v", proj)
	}
	e := proj["/home/runner/work/vinny5"].(map[string]any)
	if e["hasTrustDialogAccepted"] != true || e["hasCompletedProjectOnboarding"] != true {
		t.Errorf("project must be trusted: %v", e)
	}
	if _, ok := e["lastCost"]; ok {
		t.Errorf("statistics must be dropped")
	}
	if len(e["allowedTools"].([]any)) != 1 || e["allowedTools"].([]any)[0] != "Bash(git:*)" {
		t.Errorf("allowedTools lost: %v", e["allowedTools"])
	}
	sort.Strings(kept)
	if strings.Join(kept, ",") != "mcpServers,theme" {
		t.Errorf("kept = %v", kept)
	}
	// no file at all, or an empty one: the minimum, still trusted
	for _, in := range []string{"", "  "} {
		out, _, err := TrimmedClaudeJSON([]byte(in), "/a", "/home/runner/work/a", "/home/vladsp", "/home/runner")
		if err != nil || !strings.Contains(string(out), `"hasTrustDialogAccepted": true`) {
			t.Fatalf("minimum: %v %s", err, out)
		}
	}
	if _, _, err := TrimmedClaudeJSON([]byte("{nope"), "/a", "/b", "/h", "/r"); err == nil {
		t.Fatal("invalid JSON must be an error")
	}
}

func write(t *testing.T, p, s string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
}

// archive packs the items and returns name -> content.
func archive(t *testing.T, items []tarx.Item) map[string]string {
	t.Helper()
	var b bytes.Buffer
	if err := tarx.PackItems(&b, items); err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	tr := tar.NewReader(&b)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		if h.Typeflag == tar.TypeReg {
			c, _ := io.ReadAll(tr)
			out[h.Name] = string(c)
		}
	}
}

func TestConfigItemsSelectAndRewrite(t *testing.T) {
	home := t.TempDir()
	ch := filepath.Join(home, ".claude")
	write(t, filepath.Join(ch, "settings.json"), `{"hooks":{"cmd":"/home/vladsp/.claude/h.sh"}}`)
	write(t, filepath.Join(ch, "CLAUDE.md"), "# mine /home/vladsp stays text")
	write(t, filepath.Join(ch, "skills", "s1", "SKILL.md"), "skill")
	write(t, filepath.Join(ch, "skills", "s1", ".git", "config"), "git metadata")
	write(t, filepath.Join(ch, "plugins", "installed_plugins.json"), `{"p":{"installPath":"/home/vladsp/.claude/plugins/cache/p"}}`)
	write(t, filepath.Join(ch, "plugins", "plugin-directory-cache-v2.json"), strings.Repeat("x", 100))
	write(t, filepath.Join(ch, "plugins", "cache", "p", "package.json"), `{"name":"p"}`)
	write(t, filepath.Join(ch, "plugins", "marketplaces", "m", ".git", "HEAD"), "ref")
	write(t, filepath.Join(ch, "statusline-x.sh"), "#!/bin/sh")
	// things a lease must not get by default
	write(t, filepath.Join(ch, ".credentials.json"), `{"secret":"x"}`)
	write(t, filepath.Join(ch, "projects", "-k", "a.jsonl"), "{}")
	write(t, filepath.Join(ch, "history.jsonl"), "{}")
	write(t, filepath.Join(ch, "cache", "c"), "c")

	items, err := ConfigItems(PackOptions{ClaudeHome: ch, LocalHome: "/home/vladsp", LeaseHome: "/home/runner"})
	if err != nil {
		t.Fatal(err)
	}
	got := archive(t, items)
	for _, want := range []string{"settings.json", "CLAUDE.md", "skills/s1/SKILL.md", "plugins/installed_plugins.json", "plugins/cache/p/package.json", "statusline-x.sh"} {
		if _, ok := got[want]; !ok {
			t.Errorf("missing %s in %v", want, keys(got))
		}
	}
	for _, bad := range []string{".credentials.json", "projects/-k/a.jsonl", "history.jsonl", "cache/c", "skills/s1/.git/config", "plugins/marketplaces/m/.git/HEAD", "plugins/plugin-directory-cache-v2.json"} {
		if _, ok := got[bad]; ok {
			t.Errorf("%s must not be sent", bad)
		}
	}
	if !strings.Contains(got["settings.json"], "/home/runner/.claude/h.sh") || strings.Contains(got["settings.json"], "vladsp") {
		t.Errorf("settings.json not rewritten: %s", got["settings.json"])
	}
	if !strings.Contains(got["plugins/installed_plugins.json"], "/home/runner/.claude/plugins/cache/p") {
		t.Errorf("installed_plugins.json not rewritten: %s", got["plugins/installed_plugins.json"])
	}
	if got["CLAUDE.md"] != "# mine /home/vladsp stays text" { // only JSON is rewritten
		t.Errorf("CLAUDE.md must be sent as it is: %q", got["CLAUDE.md"])
	}
	// the measured size is the size that is sent
	m, err := tarx.MeasureItems(items)
	if err != nil {
		t.Fatal(err)
	}
	var sum int64
	for _, c := range got {
		sum += int64(len(c))
	}
	if m.Bytes != sum || m.Files != len(got) {
		t.Errorf("measure %d bytes/%d files, archive has %d/%d", m.Bytes, m.Files, sum, len(got))
	}
}

func TestConfigItemsRefuseTheLoginAndProjects(t *testing.T) {
	for _, n := range []string{".credentials.json", "projects", "a/b", "..", ""} {
		if CheckConfigName(n) == "" {
			t.Errorf("%q must be refused", n)
		}
	}
	if _, err := ConfigItems(PackOptions{ClaudeHome: t.TempDir(), Names: []string{"projects"}}); err == nil {
		t.Error("ConfigItems must refuse projects")
	}
	if CheckConfigName("statusline*.sh") != "" || CheckConfigName("skills") != "" {
		t.Error("ordinary names are fine")
	}
}

func TestConfigItemsFollowALinkedSkill(t *testing.T) {
	home := t.TempDir()
	repo := filepath.Join(home, "code", "my-skill")
	write(t, filepath.Join(repo, "SKILL.md"), "linked skill")
	ch := filepath.Join(home, ".claude")
	if err := os.MkdirAll(filepath.Join(ch, "skills"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(repo, filepath.Join(ch, "skills", "my-skill")); err != nil {
		t.Skip("no symlinks")
	}
	items, err := ConfigItems(PackOptions{ClaudeHome: ch, LocalHome: home, LeaseHome: "/home/runner", Names: []string{"skills"}})
	if err != nil {
		t.Fatal(err)
	}
	if got := archive(t, items); got["skills/my-skill/SKILL.md"] != "linked skill" {
		t.Errorf("a linked skill's content must be sent: %v", keys(got))
	}
}

func keys(m map[string]string) []string {
	var k []string
	for n := range m {
		k = append(k, n)
	}
	sort.Strings(k)
	return k
}

func TestMarker(t *testing.T) {
	m := NewMarker("full", "/home/vladsp/work/vinny5", "/home/runner/work/vinny5", true)
	if m.LocalKey != "-home-vladsp-work-vinny5" || m.LeaseKey != "-home-runner-work-vinny5" {
		t.Fatalf("%+v", m)
	}
	back, err := ParseMarker(m.JSON())
	if err != nil || back != m {
		t.Fatalf("round trip: %+v %v", back, err)
	}
	for _, bad := range []string{`{}`, `{"version":1,"localDir":"/a","leaseKey":"../x","localKey":"k"}`, `nope`} {
		if _, err := ParseMarker([]byte(bad)); err == nil {
			t.Errorf("%s must be refused", bad)
		}
	}
}

func TestMergeTreeRules(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	// lease side
	write(t, filepath.Join(src, "new.jsonl"), "n1\n")
	write(t, filepath.Join(src, "grown.jsonl"), "a\nb\nc\n")
	write(t, filepath.Join(src, "same.jsonl"), "s\n")
	write(t, filepath.Join(src, "shorter.jsonl"), "x\n")
	write(t, filepath.Join(src, "diverged.jsonl"), "lease\n")
	write(t, filepath.Join(src, "sub", "agent-1.jsonl"), "sub\n")
	write(t, filepath.Join(src, "memory", "m.md"), "from lease")
	// local side
	write(t, filepath.Join(dst, "grown.jsonl"), "a\nb\n")
	write(t, filepath.Join(dst, "same.jsonl"), "s\n")
	write(t, filepath.Join(dst, "shorter.jsonl"), "x\ny\n")
	write(t, filepath.Join(dst, "diverged.jsonl"), "local\n")
	write(t, filepath.Join(dst, "only-local.jsonl"), "keep me\n")
	write(t, filepath.Join(dst, "memory", "m.md"), "local memory")

	res, err := MergeTree(src, dst, "lease1")
	if err != nil {
		t.Fatal(err)
	}
	read := func(p string) string { b, _ := os.ReadFile(filepath.Join(dst, p)); return string(b) }
	if read("new.jsonl") != "n1\n" || read("sub/agent-1.jsonl") != "sub\n" {
		t.Error("new files must be copied, including in subfolders")
	}
	if read("grown.jsonl") != "a\nb\nc\n" {
		t.Errorf("a file that the lease extended must be replaced: %q", read("grown.jsonl"))
	}
	if read("shorter.jsonl") != "x\ny\n" || read("same.jsonl") != "s\n" {
		t.Error("a local file that is longer or equal must stay")
	}
	if read("diverged.jsonl") != "local\n" || read("diverged.from-lease1.jsonl") != "lease\n" {
		t.Errorf("diverged: local kept %q, lease saved %q", read("diverged.jsonl"), read("diverged.from-lease1.jsonl"))
	}
	if read("memory/m.md") != "local memory" || read("memory/m.from-lease1.md") != "from lease" {
		t.Error("diverged non-jsonl files follow the same rule")
	}
	if read("only-local.jsonl") != "keep me\n" {
		t.Error("nothing local may be deleted")
	}
	if len(res.New) != 2 || len(res.Extended) != 1 || len(res.Diverged) != 2 || res.Changed() != 5 {
		t.Errorf("result: %+v", res)
	}
	// a second pull of the same lease changes nothing and does not pile up copies
	again, err := MergeTree(src, dst, "lease1")
	if err != nil || again.Changed() != 0 {
		t.Fatalf("second pull must be a no-op: %+v %v", again, err)
	}
	// leftovers of the atomic copy must not stay
	ents, _ := os.ReadDir(dst)
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), ".berth-pull-") {
			t.Errorf("temporary file left behind: %s", e.Name())
		}
	}
}
