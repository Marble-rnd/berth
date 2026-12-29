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

const (
	idNew      = "11111111-1111-4111-8111-111111111111"
	idGrown    = "22222222-2222-4222-8222-222222222222"
	idSame     = "33333333-3333-4333-8333-333333333333"
	idShorter  = "44444444-4444-4444-8444-444444444444"
	idDiverged = "55555555-5555-4555-8555-555555555555"
	idLocal    = "66666666-6666-4666-8666-666666666666"
)

func TestMarker(t *testing.T) {
	m := NewMarker("full", "/home/vladsp/work/vinny5", "/home/runner/work/vinny5", true)
	if m.LocalKey != "-home-vladsp-work-vinny5" || m.LeaseKey != "-home-runner-work-vinny5" {
		t.Fatalf("%+v", m)
	}
	back, err := ParseMarker(m.JSON(), "/home/runner")
	if err != nil || back != m {
		t.Fatalf("round trip: %+v %v", back, err)
	}
}

// A marker comes out of a lease, which runs code nobody read: it is checked strictly, and in any case it never decides a place on the laptop.
func TestParseMarkerRefusesHostileMarkers(t *testing.T) {
	good := NewMarker("full", "/home/vladsp/work/p", "/home/runner/work/p", true)
	mutate := func(f func(*Marker)) []byte {
		m := good
		f(&m)
		return m.JSON()
	}
	for name, raw := range map[string][]byte{
		"not json":              []byte("nope"),
		"empty":                 []byte(`{}`),
		"dotdot key":            mutate(func(m *Marker) { m.LocalKey = ".." }),
		"dot key":               mutate(func(m *Marker) { m.LocalKey = "." }),
		"climbing key":          mutate(func(m *Marker) { m.LocalKey = "../../x" }),
		"absolute key":          mutate(func(m *Marker) { m.LocalKey = "/etc" }),
		"key with slash":        mutate(func(m *Marker) { m.LeaseKey = "-a/b" }),
		"key with newline":      mutate(func(m *Marker) { m.LeaseKey = "-a\nb" }),
		"key with NUL":          mutate(func(m *Marker) { m.LeaseKey = "-a\u0000b" }),
		"another project's key": mutate(func(m *Marker) { m.LocalKey = ProjectKey("/home/vladsp/work/other") }),
		"lease dir outside":     mutate(func(m *Marker) { m.LeaseDir = "/etc"; m.LeaseKey = ProjectKey("/etc") }),
		"lease dir climbs":      mutate(func(m *Marker) { m.LeaseDir = "/home/runner/../../etc"; m.LeaseKey = ProjectKey(m.LeaseDir) }),
		"relative lease dir":    mutate(func(m *Marker) { m.LeaseDir = "work/p" }),
		"bad version":           mutate(func(m *Marker) { m.Version = 2 }),
		"bad mode":              mutate(func(m *Marker) { m.Mode = "everything" }),
	} {
		if _, err := ParseMarker(raw, "/home/runner"); err == nil {
			t.Errorf("%s must be refused", name)
		}
	}
}

func TestValidSessionPath(t *testing.T) {
	ok := []string{
		idNew + ".jsonl",
		"memory/MEMORY.md", "memory/project_overview.md", "memory/sub/note-1.md",
		idNew + "/subagents/agent-abc123.jsonl", idNew + "/subagents/agent-abc123.meta.json", idNew + "/subagents/model-calls/calls.jsonl.record",
		idNew + "/tool-results/toolu_01abc.txt", idNew + "/custom-title.json", idNew + "/tool-results/a name with spaces.png",
	}
	for _, p := range ok {
		if !ValidSessionPath(p) {
			t.Errorf("%q is a Claude session path and must be accepted", p)
		}
	}
	bad := []string{
		"", ".", "..", "../x", "../../etc/passwd", "/etc/passwd", "/" + idNew + ".jsonl", idNew + ".jsonl/", "./" + idNew + ".jsonl",
		idNew + "/../../x", idNew + "/./a", idNew + "//a", "memory/../../x", "memory/..", "memory/.",
		"x.jsonl", "sessions-index.json", "notes.txt", idNew + ".jsonl.bak", "UUID.jsonl", idNew[:35] + ".jsonl", idNew + "x.jsonl",
		"other-dir/a.md", "connector-downloads/x", ".hidden/x", idNew + "/a\nb", idNew + "/a\x00b", "memory/a;b", "memory/$(x)", "memory/a`b`",
		"memory/" + strings.Repeat("a", 201), "memory\\x", "a/b/c/d/e/f/g/h/i/j",
	}
	for _, p := range bad {
		if ValidSessionPath(p) {
			t.Errorf("%q must be refused", p)
		}
	}
}

func TestValidKeyAndLeaseName(t *testing.T) {
	for _, k := range []string{"-home-runner-work-p", "-", ProjectKey("/home/ünï/🚀")} {
		if !ValidKey(k) {
			t.Errorf("%q is a key", k)
		}
	}
	for _, k := range []string{"", ".", "..", "../x", "a-b", "-a/b", "-a b", "-a\nb", "-a\x00", strings.Repeat("-a", 300)} {
		if ValidKey(k) {
			t.Errorf("%q is not a key", k)
		}
	}
	for _, n := range []string{"cl1", "vladsp-debian13-s8ns", "a"} {
		if !ValidLeaseName(n) {
			t.Errorf("%q is a lease name", n)
		}
	}
	for _, n := range []string{"", "Cl1", "../x", "a/b", "a_b", "-a", "a-", strings.Repeat("a", 64)} {
		if ValidLeaseName(n) {
			t.Errorf("%q is not a lease name", n)
		}
	}
}

func TestStateIsKeptOnThisMachineAndChecked(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "cache")
	uid := "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	st := State{Version: 1, Namespace: "berth-vladsp", Lease: "cl1", PodUID: uid, Mode: "full", LocalDir: "/home/vladsp/work/p", LeaseDir: "/home/runner/work/p", Pullback: true, ClaudeHome: "/home/vladsp/.claude"}
	if err := WriteState(dir, st); err != nil {
		t.Fatal(err)
	}
	got, ok, err := ReadState(dir, "berth-vladsp", "cl1", uid)
	if err != nil || !ok || got != st {
		t.Fatalf("round trip: %+v %v %v", got, ok, err)
	}
	p, _ := statePath(dir, "berth-vladsp", "cl1", uid)
	if fi, err := os.Stat(p); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("state file mode: %v %v", fi, err)
	}
	if fi, err := os.Stat(dir); err != nil || fi.Mode().Perm() != 0o700 {
		t.Errorf("state dir mode: %v %v", fi, err)
	}
	// a new pod with the same name has another uid: no record
	if _, ok, err := ReadState(dir, "berth-vladsp", "cl1", "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"); ok || err != nil {
		t.Errorf("another pod must find nothing: %v %v", ok, err)
	}
	// names that could climb out of the folder never become a path
	for _, bad := range [][3]string{{"berth-x", "../cl1", uid}, {"berth-x", "cl1", "../../x"}, {"../x", "cl1", uid}, {"vladsp", "cl1", uid}, {"berth-x", "cl1/../y", uid}} {
		if _, _, err := ReadState(dir, bad[0], bad[1], bad[2]); err == nil {
			t.Errorf("%v must be refused", bad)
		}
	}
	// a file edited into something else is refused, not trusted
	for name, body := range map[string]string{
		"relative dir": `{"version":1,"namespace":"berth-vladsp","lease":"cl1","podUID":"` + uid + `","mode":"full","localDir":"../x","leaseDir":"/home/runner/work/p","claudeHome":"/home/vladsp/.claude"}`,
		"other lease":  `{"version":1,"namespace":"berth-vladsp","lease":"other","podUID":"` + uid + `","mode":"full","localDir":"/a","leaseDir":"/b","claudeHome":"/c"}`,
		"bad mode":     `{"version":1,"namespace":"berth-vladsp","lease":"cl1","podUID":"` + uid + `","mode":"x","localDir":"/a","leaseDir":"/b","claudeHome":"/c"}`,
		"not json":     `nope`,
	} {
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, ok, err := ReadState(dir, "berth-vladsp", "cl1", uid); ok || err == nil {
			t.Errorf("%s must be refused: ok=%v err=%v", name, ok, err)
		}
	}
	RemoveState(dir, "berth-vladsp", "cl1", uid)
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Error("RemoveState must remove the record")
	}
}

func TestMergeTreeRules(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	// lease side
	write(t, filepath.Join(src, idNew+".jsonl"), "n1\n")
	write(t, filepath.Join(src, idGrown+".jsonl"), "a\nb\nc\n")
	write(t, filepath.Join(src, idSame+".jsonl"), "s\n")
	write(t, filepath.Join(src, idShorter+".jsonl"), "x\n")
	write(t, filepath.Join(src, idDiverged+".jsonl"), "lease\n")
	write(t, filepath.Join(src, idGrown, "subagents", "agent-1.jsonl"), "sub\n")
	write(t, filepath.Join(src, "memory", "m.md"), "from lease")
	// local side
	write(t, filepath.Join(dst, idGrown+".jsonl"), "a\nb\n")
	write(t, filepath.Join(dst, idSame+".jsonl"), "s\n")
	write(t, filepath.Join(dst, idShorter+".jsonl"), "x\ny\n")
	write(t, filepath.Join(dst, idDiverged+".jsonl"), "local\n")
	write(t, filepath.Join(dst, idLocal+".jsonl"), "keep me\n")
	write(t, filepath.Join(dst, "memory", "m.md"), "local memory")

	res, err := MergeTree(src, dst, "lease1")
	if err != nil {
		t.Fatal(err)
	}
	read := func(p string) string { b, _ := os.ReadFile(filepath.Join(dst, p)); return string(b) }
	if read(idNew+".jsonl") != "n1\n" || read(idGrown+"/subagents/agent-1.jsonl") != "sub\n" {
		t.Error("new files must be copied, including in subfolders")
	}
	if read(idGrown+".jsonl") != "a\nb\nc\n" {
		t.Errorf("a file that the lease extended must be replaced: %q", read(idGrown+".jsonl"))
	}
	if read(idShorter+".jsonl") != "x\ny\n" || read(idSame+".jsonl") != "s\n" {
		t.Error("a local file that is longer or equal must stay")
	}
	if read(idDiverged+".jsonl") != "local\n" || read(idDiverged+".from-lease1.jsonl") != "lease\n" {
		t.Errorf("diverged: local kept %q, lease saved %q", read(idDiverged+".jsonl"), read(idDiverged+".from-lease1.jsonl"))
	}
	if read("memory/m.md") != "local memory" || read("memory/m.from-lease1.md") != "from lease" {
		t.Error("diverged non-jsonl files follow the same rule")
	}
	if read(idLocal+".jsonl") != "keep me\n" {
		t.Error("nothing local may be deleted")
	}
	if len(res.New) != 2 || len(res.Extended) != 1 || len(res.Diverged) != 2 || res.Changed() != 5 || len(res.Skipped) != 0 {
		t.Errorf("result: %+v", res)
	}
	// new files are private
	if fi, err := os.Stat(filepath.Join(dst, idNew+".jsonl")); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("a file brought back must be 0600: %v %v", fi, err)
	}
	// a second pull of the same lease changes nothing and does not pile up copies
	again, err := MergeTree(src, dst, "lease1")
	if err != nil || again.Changed() != 0 {
		t.Fatalf("second pull must be a no-op: %+v %v", again, err)
	}
	ents, _ := os.ReadDir(dst)
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), ".berth-pull-") {
			t.Errorf("temporary file left behind: %s", e.Name())
		}
	}
}

// Whatever a lease puts in its archive, MergeTree writes only below the project's folder, only names Claude Code writes, and follows no link.
func TestMergeTreeStaysInsideItsFolder(t *testing.T) {
	base := t.TempDir()
	dst := filepath.Join(base, "projects", "-key")
	outside := filepath.Join(base, "outside")
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(outside, "canary.txt"), "untouched")
	write(t, filepath.Join(dst, idLocal+".jsonl"), "local\n")
	// the local folder has a link out: memory -> outside, and a transcript that is a link
	if err := os.Symlink(outside, filepath.Join(dst, "memory")); err != nil {
		t.Skip("no symlinks")
	}
	if err := os.Symlink(filepath.Join(outside, "canary.txt"), filepath.Join(dst, idDiverged+".jsonl")); err != nil {
		t.Fatal(err)
	}

	src := t.TempDir()
	write(t, filepath.Join(src, "memory", "evil.md"), "through the link?")         // lands in memory/, which is a link out of the folder
	write(t, filepath.Join(src, idDiverged+".jsonl"), "to a linked transcript?\n") // the local name is a link
	write(t, filepath.Join(src, "notes.txt"), "not a session file")
	write(t, filepath.Join(src, "sessions-index.json"), "{}")
	write(t, filepath.Join(src, "weird;name.jsonl"), "x")
	write(t, filepath.Join(src, idNew+".jsonl"), "legit\n")
	if err := os.Symlink("/etc/passwd", filepath.Join(src, idGrown+".jsonl")); err != nil {
		t.Fatal(err)
	}
	res, err := MergeTree(src, dst, "cl1")
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(outside, "canary.txt")); string(b) != "untouched" {
		t.Errorf("a file outside the project folder was changed: %q", b)
	}
	if ents, _ := os.ReadDir(outside); len(ents) != 1 {
		t.Errorf("something was written outside the project folder: %v", ents)
	}
	if got, _ := os.ReadFile(filepath.Join(dst, idNew+".jsonl")); string(got) != "legit\n" {
		t.Errorf("the good file must still arrive: %q", got)
	}
	for _, bad := range []string{"notes.txt", "sessions-index.json", "weird;name.jsonl", idGrown + ".jsonl"} {
		if _, err := os.Lstat(filepath.Join(dst, bad)); err == nil {
			t.Errorf("%s must not be brought back", bad)
		}
	}
	if len(res.Skipped) < 5 {
		t.Errorf("the refused files must be counted as skipped: %+v", res)
	}
	if _, err := MergeTree(src, dst, "../evil"); err == nil {
		t.Error("a lease name that is not a lease name must be refused")
	}
}
