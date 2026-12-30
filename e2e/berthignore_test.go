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

// .berthignore: the syntax of .gitignore, applied after it, in the folder, below it and above it; "!" rules bring back what .gitignore ignores; the start copy and
// `berth sync --dry-run` / `--list` agree; a lease with a persistent home is updated with rsync the second time; a bare Alpine without rsync gets the same files with tar.
//
//	BERTH_TOOLS=berth-tools:dev-... BERTH_TOOLBOX=berth-toolbox:dev-... BERTH_CONTEXT=kind-... go test -tags e2e ./e2e/ -run TestBerthignore -v
func TestBerthignore(t *testing.T) {
	tools, toolbox := os.Getenv("BERTH_TOOLS"), os.Getenv("BERTH_TOOLBOX")
	if tools == "" || toolbox == "" {
		t.Skip("set BERTH_TOOLS and BERTH_TOOLBOX to images loaded into the cluster")
	}
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	t.Cleanup(setPolicy(t, toolsPolicy(tools, toolbox)))
	t.Setenv("BERTH_IMAGE", "")

	src, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	proj := filepath.Join(src, "proj")
	writeFiles(t, proj, map[string]string{
		".gitignore":       "node_modules/\n.env*\ndist/\n*.log\n",
		".berthignore":     "# what a lease does not need\ndocs/\n*.mp4\n!.env.local\n!dist/\n",
		"sub/.berthignore": "big.dat\n",
		"a.go":             "package a", "keep.txt": "keep",
		"docs/guide.md": "guide", "docs/img.png": "png", "media/clip.mp4": "video",
		".env": "secret", ".env.local": "local", "dist/app.js": "js", "node_modules/x/i.js": "ignored", "debug.log": "log",
		"sub/big.dat": "big", "sub/ok.txt": "ok",
	})
	for _, args := range [][]string{{"init", "-q"}, {"add", "a.go", "media/clip.mp4", "docs/guide.md"}, {"-c", "user.email=t@t", "-c", "user.name=t", "commit", "-q", "-m", "c"}} {
		c := exec.Command("git", args...)
		c.Dir = proj
		if out, err := c.CombinedOutput(); err != nil {
			t.Skipf("git not usable: %v %s", err, out)
		}
	}
	wantFiles := ".berthignore .env.local .gitignore a.go dist/app.js keep.txt sub/.berthignore sub/ok.txt"

	cfgFile := filepath.Join(t.TempDir(), "cfg.yaml")
	setConfig := func(raw string) {
		t.Helper()
		if err := os.WriteFile(cfgFile, []byte(raw), 0o644); err != nil {
			t.Fatal(err)
		}
		must(t, berth(nil, "", "config", cfgFile), "config")
	}
	t.Cleanup(func() { setConfig("") })
	setConfig(fmt.Sprintf("sync:\n  - { src: %s, dst: synced/proj, gitignore: true, max: 10MB }\n", proj))

	names := []string{"bi1", "bi2", "bi3"}
	t.Cleanup(func() { berth(nil, "", append([]string{"down", "-v", "-y"}, names...)...) })
	listFiles := func(lease string) string {
		t.Helper()
		out := must(t, berth(nil, "", "exec", lease, "sh", "-c", "cd synced/proj && find . -type f | sed 's|^./||' | sort | tr '\\n' ' '"), "list files").out
		return strings.TrimSpace(out)
	}

	// --- the start copy: exactly the expected files, and what .berthignore did is said
	r := must(t, berth(nil, "", "up", "debian13", "--name", "bi1", "--no-aws"), "up with .berthignore")
	if got := listFiles("bi1"); got != wantFiles {
		t.Errorf("files in the lease:\n got %q\nwant %q", got, wantFiles)
	}
	contains(t, r.err, ".berthignore left out 4 files and brought back 2 that git ignores", "what .berthignore did")
	contains(t, r.err, "look like secrets: .env.local", "the secrets warning names the file")

	// --- the dry run says the same without a lease being asked
	d := must(t, berth(nil, "", "sync", "--dry-run"), "sync --dry-run").out
	for _, want := range []string{"sync " + proj + " -> synced/proj", "8 files", "cap 10 MB: fits", ".gitignore and .berthignore applied: .berthignore left out 4 files and brought back 2", ".env.local [looks like a secret]", "largest:"} {
		contains(t, d, want, "dry run")
	}
	if strings.Contains(d, "files:\n") {
		t.Errorf("--dry-run alone must not list every file:\n%s", d)
	}
	l := must(t, berth(nil, "", "sync", "--list"), "sync --list").out
	for _, want := range []string{"  files:", "sub/ok.txt", "dist/app.js  (brought back by .berthignore)", ".env.local  (brought back by .berthignore)"} {
		contains(t, l, want, "list")
	}
	for _, not := range []string{"docs/guide.md", "media/clip.mp4", "node_modules", "debug.log", "sub/big.dat", "docs/img.png"} {
		if strings.Contains(l, not) {
			t.Errorf("--list shows %s, which .berthignore or .gitignore leaves out:\n%s", not, l)
		}
	}
	// nothing was changed by looking
	if got := listFiles("bi1"); got != wantFiles {
		t.Errorf("--dry-run changed the lease: %q", got)
	}
	// a lease named: the entries that apply to it
	contains(t, must(t, berth(nil, "", "sync", "--dry-run", "bi1"), "dry run for a lease").out, "synced/proj", "dry run with a lease")

	// --- an over-the-cap entry is reported by the dry run as skipped
	setConfig(fmt.Sprintf("sync:\n  - { src: %s, dst: synced/proj, gitignore: true, max: 5B }\n", proj))
	contains(t, must(t, berth(nil, "", "sync", "--dry-run"), "dry run over the cap").out, "over the 5 B cap: the entry would be SKIPPED", "cap")
	setConfig(fmt.Sprintf("sync:\n  - { src: %s, dst: synced/proj, gitignore: true, max: 10MB }\n", proj))

	// --- a persistent home: the second start updates with rsync (only what changed)
	must(t, berth(nil, "", "down", "bi1"), "down bi1")
	must(t, berth(nil, "", "up", "debian13", "--name", "bi2", "--home", "--no-aws"), "up --home")
	if got := listFiles("bi2"); got != wantFiles {
		t.Errorf("first start with a home: %q", got)
	}
	must(t, berth(nil, "", "down", "bi2"), "down bi2")
	writeFiles(t, proj, map[string]string{"keep.txt": "keep v2", "sub/ok.txt": "ok v2"})
	r = must(t, berth(nil, "", "up", "debian13", "--name", "bi2", "--home", "--no-aws"), "up --home again")
	contains(t, r.err, "(rsync: 2 changed files", "the second start with the same home is an rsync update")
	if got, _ := catIn("bi2", "synced/proj/keep.txt"); got != "keep v2" {
		t.Errorf("rsync update: %q", got)
	}
	if got := listFiles("bi2"); got != wantFiles {
		t.Errorf("after the rsync update: %q", got)
	}
	must(t, berth(nil, "", "down", "bi2"), "down bi2 again")

	// --- a bare Alpine has no rsync: the same files arrive with tar
	must(t, berth(nil, "", "up", "alpine322", "--name", "bi3", "--tools", "none", "--no-aws"), "up alpine")
	if got := listFiles("bi3"); got != wantFiles {
		t.Errorf("alpine files:\n got %q\nwant %q", got, wantFiles)
	}
}
