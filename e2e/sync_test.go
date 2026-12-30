//go:build e2e

package e2e

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func writeFiles(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, body := range files {
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// catIn reads a file in a lease; the second value is false when it is not there.
func catIn(lease, path string) (string, bool) {
	r := berth(nil, "", "exec", lease, "cat", path)
	return strings.TrimSpace(r.out), r.code == 0
}

// Folders from the config: copied when a lease starts (excludes, the size cap, a missing source), merged and repeated by `berth sync` (rsync sends only the
// change, tar is the fallback), `delete: true` removes only with rsync, a persistent home keeps what was made in the lease, and a bare Alpine without rsync
// still works. berth cp reports a slow copy.
//
//	BERTH_TOOLS=berth-tools:dev-... BERTH_TOOLBOX=berth-toolbox:dev-... BERTH_CONTEXT=kind-... go test -tags e2e ./e2e/ -run TestSyncFolders -v
func TestSyncFolders(t *testing.T) {
	tools, toolbox := os.Getenv("BERTH_TOOLS"), os.Getenv("BERTH_TOOLBOX")
	if tools == "" || toolbox == "" {
		t.Skip("set BERTH_TOOLS and BERTH_TOOLBOX to images loaded into the cluster")
	}
	_, rsyncErr := exec.LookPath("rsync") // nil: this machine has rsync
	t.Cleanup(setPolicy(t, toolsPolicy(tools, toolbox)))
	t.Setenv("BERTH_IMAGE", "")

	src := t.TempDir()
	proj := filepath.Join(src, "proj")
	writeFiles(t, proj, map[string]string{
		"settings.json":       "v1",
		"unchanged.txt":       "same",
		"skills/a/SKILL.md":   "skill",
		"projects/big/x.bin":  "excluded",
		"node_modules/y/z.js": "excluded too",
	})
	huge := filepath.Join(src, "huge")
	writeFiles(t, huge, map[string]string{
		"a/one": strings.Repeat("x", 20<<10), "b/two": strings.Repeat("y", 10<<10), "c": "tiny",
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
	cfg := func(del bool) string {
		return fmt.Sprintf(`
sync:
  - { src: %s, dst: synced/proj, exclude: [projects, node_modules], max: 1MB, delete: %v }
  - { src: %s, dst: huge, max: 10KB }
  - { src: %s/missing, dst: nothing-here }
`, proj, del, huge, src)
	}
	setConfig(cfg(false))

	names := []string{"sy1", "sy2", "sy3"}
	t.Cleanup(func() { berth(nil, "", append([]string{"down", "-v", "-y"}, names...)...) })

	// --- a lease starts with the folders: excluded parts stay home, the oversized folder is skipped with its largest parts named, the lease starts anyway
	r := must(t, berth(nil, "", "up", "debian13", "--name", "sy1", "--no-aws"), "up with sync entries")
	for _, want := range []string{
		"sync: " + proj + " -> synced/proj (",
		"over the 10 KB cap; skipped. Largest: a 20 KB, b 10 KB, c 4 B.",
		"sync: " + src + "/missing does not exist; skipped",
	} {
		contains(t, r.err, want, "up output")
	}
	if readyAt(r.err, "sy1") < 0 {
		t.Errorf("up output has no ready line for sy1:\n%s", r.err)
	}
	if got, ok := catIn("sy1", "synced/proj/settings.json"); !ok || got != "v1" {
		t.Fatalf("settings.json in the lease: %q %v", got, ok)
	}
	if got, ok := catIn("sy1", "synced/proj/skills/a/SKILL.md"); !ok || got != "skill" {
		t.Errorf("a nested file: %q %v", got, ok)
	}
	for _, no := range []string{"synced/proj/projects", "synced/proj/node_modules", "synced/proj/proj", "huge", "nothing-here"} {
		if r := berth(nil, "", "exec", "sy1", "test", "-e", no); r.code == 0 {
			t.Errorf("%s must not exist in the lease", no)
		}
	}
	contains(t, must(t, berth(nil, "", "info"), "info").out, "synced/proj, up to 1 MB", "berth info lists the entries")

	// --- a file made in the lease, and the identity of a file that does not change
	must(t, berth(nil, "", "exec", "sy1", "sh", "-c", "echo mine > synced/proj/made-in-lease.txt"), "make a file in the lease")
	stat := func() string {
		return strings.TrimSpace(must(t, berth(nil, "", "exec", "sy1", "stat", "-c", "%i %Y", "synced/proj/unchanged.txt"), "stat").out)
	}
	before := stat()

	// --- berth sync merges: the changed file arrives, the lease's own file stays, and with rsync the unchanged file is not rewritten
	writeFiles(t, proj, map[string]string{"settings.json": "v2", "new.txt": "added"})
	r = must(t, berth(nil, "", "sync", "sy1", "--only", "synced/proj"), "berth sync --only")
	if got, _ := catIn("sy1", "synced/proj/settings.json"); got != "v2" {
		t.Errorf("settings.json after sync: %q", got)
	}
	if got, _ := catIn("sy1", "synced/proj/new.txt"); got != "added" {
		t.Errorf("new.txt after sync: %q", got)
	}
	if got, _ := catIn("sy1", "synced/proj/made-in-lease.txt"); got != "mine" {
		t.Errorf("a file made in the lease must survive a sync: %q", got)
	}
	if rsyncErr == nil {
		contains(t, r.err, "rsync: 2 changed files", "only the changes go over")
		if after := stat(); after != before {
			t.Errorf("rsync rewrote a file that did not change: %s -> %s", before, after)
		}
	}
	// the oversized and the missing entries are still said, and make the command fail
	if r := berth(nil, "", "sync", "sy1"); r.code == 0 || !strings.Contains(r.err, "over the 10 KB cap") {
		t.Errorf("a sync with a skipped entry must say so and exit non-zero: %+v", r)
	}
	// --only picks one entry by its dst; --tar copies everything again
	writeFiles(t, proj, map[string]string{"settings.json": "v3"})
	must(t, berth(nil, "", "sync", "sy1", "--only", "synced/proj", "--tar"), "sync --only --tar")
	if got, _ := catIn("sy1", "synced/proj/settings.json"); got != "v3" {
		t.Errorf("settings.json after sync --tar: %q", got)
	}
	if got, _ := catIn("sy1", "synced/proj/made-in-lease.txt"); got != "mine" {
		t.Errorf("tar sync must not remove the lease's own file: %q", got)
	}
	if r := berth(nil, "", "sync", "sy1", "--only", "nothing"); r.code == 0 || !strings.Contains(r.err, "no entry with dst nothing") {
		t.Errorf("--only with an unknown dst: %+v", r)
	}

	// --- delete: true removes the lease's own file, with rsync only
	if rsyncErr == nil {
		setConfig(cfg(true))
		must(t, berth(nil, "", "sync", "sy1", "--only", "synced/proj"), "sync with delete")
		if _, ok := catIn("sy1", "synced/proj/made-in-lease.txt"); ok {
			t.Errorf("delete: true with rsync must remove files that are not on your machine")
		}
		if got, _ := catIn("sy1", "synced/proj/settings.json"); got != "v3" {
			t.Errorf("delete: true must keep the files that are there: %q", got)
		}
	}
	setConfig(cfg(false))

	// --- a bare Alpine without rsync: tar at the start and for berth sync; delete says it needs rsync
	setConfig(cfg(true))
	r = must(t, berth(nil, "", "up", "alpine322", "--name", "sy2", "--tools", "none", "--no-aws"), "up alpine322 --tools none")
	contains(t, r.err, "delete: needs rsync", "delete without rsync is said")
	if got, ok := catIn("sy2", "synced/proj/settings.json"); !ok || got != "v3" {
		t.Fatalf("alpine without rsync: %q %v", got, ok)
	}
	writeFiles(t, proj, map[string]string{"settings.json": "v4"})
	must(t, berth(nil, "", "sync", "sy2", "--only", "synced/proj"), "sync on a lease without rsync")
	if got, _ := catIn("sy2", "synced/proj/settings.json"); got != "v4" {
		t.Errorf("tar fallback on alpine: %q", got)
	}
	setConfig(cfg(false))

	// --- a persistent home: what was made in the lease survives the next lease, and the sync merges into it
	must(t, berth(nil, "", "up", "debian13", "--name", "sy3", "--home", "--no-aws"), "up --home")
	must(t, berth(nil, "", "exec", "sy3", "sh", "-c", "echo kept > synced/proj/home-made.txt"), "make a file in the home lease")
	must(t, berth(nil, "", "down", "sy3"), "down sy3")
	writeFiles(t, proj, map[string]string{"settings.json": "v5"})
	must(t, berth(nil, "", "up", "debian13", "--name", "sy3", "--home", "--no-aws"), "up --home again")
	if got, _ := catIn("sy3", "synced/proj/home-made.txt"); got != "kept" {
		t.Errorf("a persistent home keeps what was made in it: %q", got)
	}
	if got, _ := catIn("sy3", "synced/proj/settings.json"); got != "v5" {
		t.Errorf("the sync merges the new version into the kept home: %q", got)
	}

	// --- berth cp says how it goes when it is slow (the threshold is lowered here: kind is fast)
	big := filepath.Join(src, "big.bin")
	if err := os.WriteFile(big, make([]byte, 40<<20), 0o644); err != nil {
		t.Fatal(err)
	}
	r = must(t, berth([]string{"BERTH_PROGRESS_AFTER=1ms"}, "", "cp", big, "sy1:big.bin"), "cp with progress")
	contains(t, r.err, "sent 40 MB", "cp reports a slow copy")
	if r := must(t, berth([]string{"BERTH_PROGRESS_AFTER=1ms", "BERTH_QUIET=1"}, "", "cp", big, "sy1:big2.bin"), "cp quiet"); strings.Contains(r.err, "sent") {
		t.Errorf("BERTH_QUIET silences the progress line: %q", r.err)
	}
	if r := must(t, berth(nil, "", "cp", big, "sy1:big3.bin"), "cp fast"); strings.Contains(r.err, "sent") {
		t.Errorf("a fast copy is silent: %q", r.err)
	}
	r = must(t, berth([]string{"BERTH_PROGRESS_AFTER=1ms"}, "", "cp", "sy1:big.bin", filepath.Join(t.TempDir(), "back.bin")), "cp back")
	contains(t, r.err, "sent 40 MB", "cp from the lease reports too")
}
