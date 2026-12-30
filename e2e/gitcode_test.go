//go:build e2e

package e2e

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

const gcRepo = "https://github.com/Marble-rnd/berth.git"

func gcRun(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// gcClone makes the laptop side: a clone of the public repository, with its HEAD a few commits behind the remote's (so HEAD is a commit GitHub has) and the
// remote-tracking branches that say so.
func gcClone(t *testing.T) string {
	t.Helper()
	ls := exec.Command("git", "ls-remote", gcRepo, "HEAD")
	ls.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	done := make(chan error, 1)
	go func() { done <- ls.Run() }()
	select {
	case err := <-done:
		if err != nil {
			t.Skipf("cannot reach GitHub from this machine: %v", err)
		}
	case <-time.After(30 * time.Second):
		_ = ls.Process.Kill()
		t.Skip("GitHub does not answer from this machine")
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "berth")
	if out, err := exec.Command("git", "clone", "-q", gcRepo, dir).CombinedOutput(); err != nil {
		t.Skipf("clone failed: %v %s", err, out)
	}
	gcRun(t, dir, "reset", "-q", "--hard", "origin/main~2")
	return dir
}

// gcWanted lists the files git would copy (tracked and untracked-not-ignored) that exist, relative, sorted.
func gcWanted(t *testing.T, dir string) []string {
	t.Helper()
	out := gcRun(t, dir, "ls-files", "-z", "--cached", "--others", "--exclude-standard")
	var files []string
	for _, f := range strings.Split(out, "\x00") {
		if f == "" {
			continue
		}
		if fi, err := os.Lstat(filepath.Join(dir, f)); err == nil && !fi.IsDir() {
			files = append(files, f)
		}
	}
	sort.Strings(files)
	return files
}

func gcHashes(t *testing.T, dir string, files []string) map[string]string {
	t.Helper()
	m := map[string]string{}
	for _, f := range files {
		p := filepath.Join(dir, f)
		fi, err := os.Lstat(p)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			tgt, _ := os.Readlink(p)
			m[f] = "link:" + tgt
			continue
		}
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(b)
		m[f] = hex.EncodeToString(sum[:])
	}
	return m
}

// gcLease reads the lease's work tree (without .git) as path -> sha256.
func gcLease(t *testing.T, lease, dir string) map[string]string {
	t.Helper()
	script := `cd ` + dir + ` && find . -path ./.git -prune -o -type f -exec sha256sum {} + ; find . -path ./.git -prune -o -type l -print | while read -r l; do printf 'link:%s  %s\n' "$(readlink "$l")" "$l"; done`
	r := must(t, berth(nil, "", "exec", lease, "sh", "-c", script), "list the lease tree")
	m := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(r.out), "\n") {
		if line == "" {
			continue
		}
		i := strings.Index(line, "  ")
		if i < 0 {
			continue
		}
		m[strings.TrimPrefix(line[i+2:], "./")] = line[:i]
	}
	return m
}

func gcDiff(want, got map[string]string) string {
	var msgs []string
	for k, v := range want {
		switch g, ok := got[k]; {
		case !ok:
			msgs = append(msgs, "missing in the lease: "+k)
		case g != v:
			msgs = append(msgs, "differs: "+k)
		}
	}
	for k := range got {
		if _, ok := want[k]; !ok {
			msgs = append(msgs, "extra in the lease: "+k)
		}
	}
	sort.Strings(msgs)
	if len(msgs) > 12 {
		msgs = append(msgs[:12], fmt.Sprintf("... and %d more", len(msgs)-12))
	}
	return strings.Join(msgs, "\n")
}

// gcStatusPaths is the set of paths `git status` calls changed, renames split into a delete and an add so both sides can be compared.
func gcStatusPaths(out string) []string {
	var paths []string
	for _, rec := range strings.Split(out, "\x00") {
		if len(rec) > 3 {
			paths = append(paths, rec[3:])
		}
	}
	sort.Strings(paths)
	return paths
}

// The git engine: --claude gets the project's code from GitHub in the lease and sends only the person's own work. The laptop side is a clone of the public
// berth repository; every check compares the lease's tree, file by file with sha256, to the laptop's.
//
//	BERTH_TOOLS=berth-tools:dev-... BERTH_TOOLBOX=berth-toolbox:dev-... BERTH_CONTEXT=kind-... go test -tags e2e ./e2e/ -run TestGitEngine -v
func TestGitEngine(t *testing.T) {
	tools, toolbox := os.Getenv("BERTH_TOOLS"), os.Getenv("BERTH_TOOLBOX")
	if tools == "" || toolbox == "" {
		t.Skip("set BERTH_TOOLS and BERTH_TOOLBOX to images loaded into the cluster")
	}
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	t.Cleanup(setPolicy(t, toolsPolicy(tools, toolbox)))
	t.Setenv("BERTH_IMAGE", "")

	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	writeFiles(t, home, map[string]string{".claude/settings.json": `{"theme":"dark"}`})
	env := []string{"HOME=" + home, "XDG_CACHE_HOME=" + filepath.Join(home, ".cache")}
	version := localClaudeVersion()
	cfg := filepath.Join(t.TempDir(), "cfg.yaml")
	setConfig := func(raw string) {
		t.Helper()
		if err := os.WriteFile(cfg, []byte(raw), 0o644); err != nil {
			t.Fatal(err)
		}
		must(t, berth(nil, "", "config", cfg), "config")
	}
	t.Cleanup(func() { setConfig("") })
	setConfig("claude:\n  credentials: false\n  version: " + version + "\n")

	var leases []string
	t.Cleanup(func() { berth(nil, "", append([]string{"down", "-y"}, leases...)...) })
	start := func(name, image, dir string, extra ...string) result {
		t.Helper()
		leases = append(leases, name)
		args := append([]string{"up", image, "--name", name, "--no-aws", "--claude", "--claude-dir", dir, "--claude-sessions", "none"}, extra...)
		r := must(t, berth(env, "", args...), "up "+name)
		for _, l := range strings.Split(r.err, "\n") {
			if strings.Contains(l, "claude: code") {
				t.Logf("%s: %s", name, l)
			}
		}
		return r
	}
	finish := func(name string) { berth(nil, "", "down", "-y", name) }

	repo := gcClone(t)
	leaseDir := "~/work/berth"

	// --- 1. a clean tree at a commit GitHub has: nothing is sent, the lease's tree is the laptop's
	r := start("gc1", "debian13", repo)
	contains(t, r.err, "from GitHub in", "clean: the base comes from GitHub")
	contains(t, r.err, "nothing to send", "clean: nothing crosses the link")
	if strings.Contains(r.err, "git engine skipped") {
		t.Fatalf("the git engine must apply to a GitHub clone:\n%s", r.err)
	}
	if d := gcDiff(gcHashes(t, repo, gcWanted(t, repo)), gcLease(t, "gc1", leaseDir)); d != "" {
		t.Errorf("clean tree differs from the lease:\n%s", d)
	}
	if head := strings.TrimSpace(must(t, berth(nil, "", "exec", "gc1", "sh", "-c", "cd "+leaseDir+" && git rev-parse HEAD"), "lease HEAD").out); head != gcRun(t, repo, "rev-parse", "HEAD") {
		t.Errorf("the lease is at %s, the laptop at %s", head, gcRun(t, repo, "rev-parse", "HEAD"))
	}
	finish("gc1")

	// --- 2 and 3. changed, new, deleted, renamed, staged and unstaged files, odd names
	write := func(rel, body string) {
		t.Helper()
		writeFiles(t, repo, map[string]string{rel: body})
	}
	appendTo := func(rel, extra string) {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(repo, rel))
		if err != nil {
			t.Fatal(err)
		}
		write(rel, string(b)+extra)
	}
	appendTo("README.md", "\nunstaged edit\n")
	appendTo("Makefile", "\n# staged edit\n")
	gcRun(t, repo, "add", "Makefile")
	appendTo("CONTRIBUTING.md", "\nsecond unstaged edit\n")
	write("new dir/odd name ünï.txt", "untracked with an odd name\n")
	write("fresh.txt", "untracked\n")
	if err := os.Remove(filepath.Join(repo, "LICENSE")); err != nil {
		t.Fatal(err)
	}
	gcRun(t, repo, "mv", "CHANGELOG.md", "CHANGELOG.old.md")
	r = start("gc2", "debian13", repo)
	contains(t, r.err, "changed files", "dirty: what was sent")
	contains(t, r.err, "deleted file", "dirty: what was removed")
	if d := gcDiff(gcHashes(t, repo, gcWanted(t, repo)), gcLease(t, "gc2", leaseDir)); d != "" {
		t.Errorf("dirty tree differs from the lease:\n%s", d)
	}
	local := gcStatusPaths(gcRun(t, repo, "status", "--porcelain", "-z", "--no-renames"))
	inLease := gcStatusPaths(must(t, berth(nil, "", "exec", "gc2", "sh", "-c", "cd "+leaseDir+" && git status --porcelain -z --no-renames"), "lease status").out)
	if strings.Join(local, "|") != strings.Join(inLease, "|") {
		t.Errorf("git status paths differ\nlaptop: %q\nlease:  %q", local, inLease)
	}
	finish("gc2")

	// --- 7. .berthignore: excludes a tracked folder, brings back a file git ignores; ignored folders stay out
	writeFiles(t, repo, map[string]string{
		".berthignore":        "docs/\n!keep.log\n",
		"keep.log":            "wanted although git ignores it\n",
		"skip.log":            "ignored\n",
		"node_modules/x/y.js": "ignored\n",
	})
	if err := os.WriteFile(filepath.Join(repo, ".git", "info", "exclude"), []byte("*.log\nnode_modules/\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	r = start("gc3", "debian13", repo)
	contains(t, r.err, ".berthignore", "berthignore: the selection is reported")
	got := gcLease(t, "gc3", leaseDir)
	for _, want := range []string{"keep.log", ".berthignore", "README.md"} {
		if _, ok := got[want]; !ok {
			t.Errorf("%s must be in the lease", want)
		}
	}
	for k := range got {
		if k == "skip.log" || strings.HasPrefix(k, "node_modules/") || strings.HasPrefix(k, "docs/") {
			t.Errorf("%s must not be in the lease", k)
		}
	}
	st := must(t, berth(nil, "", "exec", "gc3", "sh", "-c", "cd "+leaseDir+" && git status --porcelain"), "lease status").out
	if strings.Contains(st, "docs/") {
		t.Errorf("files left out by .berthignore must not show as deleted in the lease:\n%s", st)
	}
	finish("gc3")

	// --- 8. fallbacks, each with its reason; the lease always starts and has the files
	check := func(name, image, dir, reason string, extra ...string) {
		t.Helper()
		r := start(name, image, dir, extra...)
		contains(t, r.err, "git engine skipped ("+reason, name+": the reason")
		contains(t, r.err, "copying the files", name+": the fallback")
		if out := strings.TrimSpace(must(t, berth(nil, "", "exec", name, "sh", "-c", "ls ~/work/"+filepath.Base(dir)+"/README.md"), "ls").out); !strings.HasSuffix(out, "README.md") {
			t.Errorf("%s: the files must be copied: %q", name, out)
		}
		finish(name)
	}
	// a repository without a remote
	local1, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	plain := filepath.Join(local1, "plain")
	writeFiles(t, plain, map[string]string{"README.md": "plain\n"})
	gcRun(t, plain, "init", "-q")
	gcRun(t, plain, "add", "-A")
	gcRun(t, plain, "commit", "-q", "-m", "c")
	check("gc4", "debian13", plain, "the repository has no remote")
	// a remote that is not on GitHub
	gcRun(t, plain, "remote", "add", "origin", "https://gitlab.com/o/r.git")
	check("gc5", "debian13", plain, "the remote origin is not on GitHub")
	// submodules
	writeFiles(t, repo, map[string]string{".gitmodules": "[submodule \"x\"]\n\tpath = x\n\turl = https://github.com/o/x.git\n"})
	check("gc6", "debian13", repo, "the repository has submodules")
	if err := os.Remove(filepath.Join(repo, ".gitmodules")); err != nil {
		t.Fatal(err)
	}
	// the lease cannot clone (the repository does not exist): a warning and a copy
	gcRun(t, repo, "remote", "set-url", "origin", "https://github.com/Marble-rnd/berth-no-such-repository.git")
	r = start("gc7", "debian13", repo)
	contains(t, r.err, "git engine skipped (the lease could not clone", "gc7: clone failure")
	contains(t, r.err, "copying the files", "gc7: the fallback")
	if out := strings.TrimSpace(must(t, berth(nil, "", "exec", "gc7", "sh", "-c", "ls ~/work/berth/README.md"), "ls").out); !strings.HasSuffix(out, "README.md") {
		t.Errorf("gc7: the files must be copied: %q", out)
	}
	finish("gc7")
	gcRun(t, repo, "remote", "set-url", "origin", gcRepo)
	// an ssh-style GitHub address still uses the engine (the lease clones it over https)
	gcRun(t, repo, "remote", "set-url", "origin", "git@github.com:Marble-rnd/berth.git")
	r = start("gc8", "debian13", repo)
	contains(t, r.err, "from GitHub in", "gc8: an ssh-style origin")
	finish("gc8")
	gcRun(t, repo, "remote", "set-url", "origin", gcRepo)
	// a lease without git (--tools none) falls back
	check("gc9", "alpine322", repo, "the lease has no git", "--tools", "none")
}
