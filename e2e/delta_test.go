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

// A second start of a lease with a persistent home sends only what differs: the lease lists its destination (one small command: size and time of each file), berth compares
// it with what it is about to send and sends the files that are missing or differ. Nothing is removed in the lease, a deleted file comes back, and the result is the same tree
// a full copy gives. It needs no rsync (the lease below has none).
//
//	BERTH_TOOLS=berth-tools:dev-... BERTH_TOOLBOX=berth-toolbox:dev-... BERTH_CONTEXT=kind-... go test -tags e2e ./e2e/ -run TestDeltaCopies -v
func TestDeltaCopies(t *testing.T) {
	tools, toolbox := os.Getenv("BERTH_TOOLS"), os.Getenv("BERTH_TOOLBOX")
	if tools == "" || toolbox == "" {
		t.Skip("set BERTH_TOOLS and BERTH_TOOLBOX to images loaded into the cluster")
	}
	t.Cleanup(setPolicy(t, toolsPolicy(tools, toolbox)))
	t.Setenv("BERTH_IMAGE", "")

	src := t.TempDir()
	proj := filepath.Join(src, "proj")
	files := map[string]string{"top.txt": strings.Repeat("top\n", 5000), "sub/ünï/cødé.txt": "unicode", "a/b/deep.json": `{"d": 1}`, "empty.txt": "", "with space.txt": "spaces"}
	for i := 0; i < 30; i++ {
		files[fmt.Sprintf("data/f%02d.txt", i)] = strings.Repeat(fmt.Sprintf("row %d\n", i), 3000)
	}
	writeFiles(t, proj, files)
	os.MkdirAll(filepath.Join(proj, "empty-dir"), 0o755)
	os.Symlink("top.txt", filepath.Join(proj, "link"))
	old := time.Now().Add(-48 * time.Hour)
	filepath.WalkDir(proj, func(p string, d os.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			os.Chtimes(p, old, old)
		}
		return nil
	})

	cfgFile := filepath.Join(t.TempDir(), "cfg.yaml")
	setConfig := func(raw string) {
		t.Helper()
		if err := os.WriteFile(cfgFile, []byte(raw), 0o644); err != nil {
			t.Fatal(err)
		}
		must(t, berth(nil, "", "config", cfgFile), "config")
	}
	t.Cleanup(func() { setConfig("") })
	setConfig(fmt.Sprintf("sync:\n  - { src: %s, dst: synced/proj, max: 20MB }\n", proj))

	for _, image := range [][]string{{"debian13", "--tools=-rsync"}, {"alpine322", "--tools=none"}} {
		lease := "dl-" + image[0][:3]
		t.Run(image[0], func(t *testing.T) {
			t.Cleanup(func() { berth(nil, "", "down", "-v", "-y", lease) })
			up := func(env ...string) result {
				t.Helper()
				return must(t, berth(env, "", append([]string{"up", image[0], "--name", lease, "--home", "--no-aws"}, image[1:]...)...), "up "+image[0])
			}
			inode := func(p string) string {
				return strings.TrimSpace(must(t, berth(nil, "", "exec", lease, "stat", "-c", "%i %s %Y", p), "stat "+p).out)
			}
			sameAsSource := func(what string) {
				t.Helper()
				d := t.TempDir()
				must(t, berth(nil, "", "cp", lease+":synced/proj", d+"/"), "cp down")
				sameTrees(t, what, treeDigest(t, proj), treeDigest(t, filepath.Join(d, "proj")))
			}

			// the first start: nothing there, so the full copy it always was
			r := up()
			if strings.Contains(r.err, "checked") {
				t.Errorf("an empty destination is a full copy, not a delta: %s", r.err)
			}
			sameAsSource("first start")
			before := inode("synced/proj/top.txt")
			must(t, berth(nil, "", "down", lease), "down")

			// the second start: nothing changed, nothing is sent
			r = up()
			contains(t, r.err, "checked, 0 changed (nothing sent)", "the second start sends nothing")
			if got := inode("synced/proj/top.txt"); got != before {
				t.Errorf("an unchanged file was rewritten: %s -> %s", before, got)
			}
			sameAsSource("second start")
			must(t, berth(nil, "", "down", lease), "down")

			// one file changed, one added: only those go
			writeFiles(t, proj, map[string]string{"data/f07.txt": "changed content\n", "new.txt": "new"})
			r = up()
			contains(t, r.err, "checked, 2 changed (2 files", "only the changed and the new file are sent")
			sameAsSource("after a change")
			must(t, berth(nil, "", "down", lease), "down")

			// a file deleted in the lease comes back; a file made in the lease stays (a merge)
			must(t, berth(nil, "", "up", image[0], "--name", lease, "--home", "--no-aws"), "up to prepare") // keeps the same home: leave it running for the edit
			must(t, berth(nil, "", "exec", lease, "sh", "-c", "rm synced/proj/data/f03.txt && echo mine > synced/proj/made-in-lease.txt"), "edit in the lease")
			must(t, berth(nil, "", "down", lease), "down")
			r = up()
			contains(t, r.err, "checked, 1 changed (1 file", "a deleted file is sent again")
			if got, _ := catIn(lease, "synced/proj/made-in-lease.txt"); got != "mine" {
				t.Errorf("a file made in the lease must stay: %q", got)
			}
			if got, ok := catIn(lease, "synced/proj/data/f03.txt"); !ok || !strings.HasPrefix(got, "row 3") {
				t.Errorf("the deleted file did not come back: %q %v", got, ok)
			}
			must(t, berth(nil, "", "exec", lease, "rm", "synced/proj/made-in-lease.txt"), "remove my file")
			sameAsSource("after the repair")
			must(t, berth(nil, "", "down", lease), "down")

			// BERTH_DELTA=off: the old full copy
			r = up("BERTH_DELTA=off")
			if strings.Contains(r.err, "checked") {
				t.Errorf("BERTH_DELTA=off must send everything without a check: %s", r.err)
			}
			sameAsSource("full copy again")
		})
	}
}

// the same for the --claude pack, code and sessions: a second `up --claude --home` re-sends almost nothing.
func TestDeltaOfTheClaudePack(t *testing.T) {
	tools, toolbox := os.Getenv("BERTH_TOOLS"), os.Getenv("BERTH_TOOLBOX")
	if tools == "" || toolbox == "" {
		t.Skip("set BERTH_TOOLS and BERTH_TOOLBOX to images loaded into the cluster")
	}
	t.Cleanup(setPolicy(t, toolsPolicy(tools, toolbox)))
	t.Setenv("BERTH_IMAGE", "")

	home, err := os.MkdirTemp("", "berth-delta-")
	if err != nil {
		t.Fatal(err)
	}
	if home, err = filepath.EvalSymlinks(home); err != nil {
		t.Fatal(err)
	}
	proj := filepath.Join(home, "work", "proj")
	key := claude.ProjectKey(proj)
	ch := filepath.Join(home, ".claude")
	writeFiles(t, ch, map[string]string{
		"settings.json": `{"theme":"dark","hook":"` + home + `/.claude/h.sh"}`, "CLAUDE.md": "# mine", "skills/s/SKILL.md": "skill",
		"plugins/installed_plugins.json": `{"plugins":{"p":[{"installPath":"` + home + `/.claude/plugins/cache/p"}]}}`, "plugins/cache/p/x.txt": "plugin",
		".credentials.json": `{"claudeAiOauth":{"accessToken":"` + dummyToken + `"}}`,
		"projects/" + key + "/aaaaaaaa-1111-4111-8111-aaaaaaaaaaaa.jsonl": strings.Repeat("line\n", 4000),
		"projects/" + key + "/bbbbbbbb-2222-4222-8222-bbbbbbbbbbbb.jsonl": strings.Repeat("other\n", 4000),
	})
	writeFiles(t, home, map[string]string{".claude.json": `{"theme":"light"}`})
	writeFiles(t, proj, map[string]string{"a.go": "package a", "b/c.go": "package c", "README.md": strings.Repeat("readme\n", 2000)})
	// the lease's default code folder (/home/runner/work) is a volume of its own that every lease gets empty, even with --home; BERTH_WORKDIR puts the code on the persistent
	// home, which is what makes a second start cheap
	env := []string{"HOME=" + home, "XDG_CACHE_HOME=" + filepath.Join(home, ".cache"), "BERTH_WORKDIR=/home/runner/code"}
	cfgFile := filepath.Join(t.TempDir(), "cfg.yaml")
	must(t, func() result {
		os.WriteFile(cfgFile, []byte("claude:\n  version: "+localClaudeVersion()+"\n"), 0o644)
		return berth(nil, "", "config", cfgFile)
	}(), "config")
	t.Cleanup(func() { os.WriteFile(cfgFile, []byte(""), 0o644); berth(nil, "", "config", cfgFile) })

	t.Cleanup(func() { berth(nil, "", "down", "-v", "-y", "dc1") })
	up := func() result {
		t.Helper()
		return must(t, berth(env, "", "up", "debian13", "--name", "dc1", "--home", "--no-aws", "--claude", "--claude-dir", proj), "up --claude --home")
	}
	r := up()
	if strings.Contains(r.err, "claude: code: ") && strings.Contains(r.err, "claude: code: ") && strings.Contains(r.err, "0 changed") {
		t.Errorf("the first start sends everything: %s", r.err)
	}
	must(t, berth(nil, "", "down", "dc1"), "down")

	r = up()
	for _, want := range []string{"claude: config: ", "claude: sessions: "} {
		contains(t, r.err, want, "second start")
	}
	for _, line := range strings.Split(r.err, "\n") {
		if strings.Contains(line, " checked, ") && !strings.Contains(line, " 0 changed") {
			t.Errorf("nothing changed, yet: %s", line)
		}
	}
	contains(t, r.err, "claude: config: 196 B checked, 0 changed (nothing sent)", "the pack is not sent again")
	contains(t, r.err, "claude: sessions: 43 KB checked, 0 changed (nothing sent)", "the sessions are not sent again")
	// the code is NOT part of this: /home/runner/work is a volume of its own that every lease gets empty, even with --home, so the code is always a full copy
	if strings.Contains(r.err, "claude: code: ") && strings.Contains(r.err, "claude: code: 14 KB checked") {
		t.Errorf("the code folder is on the per-lease work volume: there is nothing to compare with")
	}
	must(t, berth(nil, "", "down", "dc1"), "down")

	// a session that grew: only that file goes
	writeFiles(t, filepath.Join(ch, "projects", key), map[string]string{"aaaaaaaa-1111-4111-8111-aaaaaaaaaaaa.jsonl": strings.Repeat("line\n", 4000) + "one more turn\n"})
	r = up()
	contains(t, r.err, "claude: sessions: 43 KB checked, 1 changed (1 file", "only the session that grew is sent")
	contains(t, r.err, "claude: config: 196 B checked, 0 changed (nothing sent)", "the pack is still not sent again")
}
