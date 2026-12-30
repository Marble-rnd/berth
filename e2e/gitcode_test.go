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

// gcStatusLocal is `git status` of a folder on the laptop, NUL separated and untrimmed (the first record may start with a space).
func gcStatusLocal(t *testing.T, dir string) string {
	t.Helper()
	out, err := exec.Command("git", "-C", dir, "status", "--porcelain", "-z", "--no-renames").Output()
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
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

// gcSetup prepares the common ground of the git engine tests: the policy, a synthetic home, a config with no login, and helpers to start and end --claude
// leases on the laptop repository. env is the environment berth must run with for commands that need the same home (berth claude push).
func gcSetup(t *testing.T) (env []string, start func(name, image, dir string, extra ...string) result, finish func(name string)) {
	t.Helper()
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
	env = []string{"HOME=" + home, "XDG_CACHE_HOME=" + filepath.Join(home, ".cache")}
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
	start = func(name, image, dir string, extra ...string) result {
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
	finish = func(name string) { berth(nil, "", "down", "-y", name) }
	return env, start, finish
}

// The git engine: --claude gets the project's code from GitHub in the lease and sends only the person's own work. The laptop side is a clone of the public
// berth repository; every check compares the lease's tree, file by file with sha256, to the laptop's.
//
//	BERTH_TOOLS=berth-tools:dev-... BERTH_TOOLBOX=berth-toolbox:dev-... BERTH_CONTEXT=kind-... go test -tags e2e ./e2e/ -run TestGitEngine -v
func TestGitEngine(t *testing.T) {
	_, start, finish := gcSetup(t)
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
	contains(t, r.err, "your changes:", "dirty: what was sent")
	contains(t, r.err, "deleted file", "dirty: what was removed")
	if d := gcDiff(gcHashes(t, repo, gcWanted(t, repo)), gcLease(t, "gc2", leaseDir)); d != "" {
		t.Errorf("dirty tree differs from the lease:\n%s", d)
	}
	local := gcStatusPaths(gcStatusLocal(t, repo))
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

// History and repeat runs of the git engine: unpushed commits arrive as a bundle (the lease's history is yours), a detached HEAD, a branch GitHub does not have, a
// shallow clone and a linked worktree work, and berth claude push sends only what changed since the last time without ever discarding work done in the lease.
func TestGitEngineHistoryAndRepeat(t *testing.T) {
	env, start, finish := gcSetup(t)
	repo := gcClone(t)
	leaseDir := "~/work/berth"
	inLeaseGit := func(lease, dir, args string) string {
		t.Helper()
		return strings.TrimSpace(must(t, berth(nil, "", "exec", lease, "sh", "-c", "cd "+dir+" && git "+args), "git "+args).out)
	}
	sameTree := func(lease, dir, local string, what string) {
		t.Helper()
		if d := gcDiff(gcHashes(t, local, gcWanted(t, local)), gcLease(t, lease, dir)); d != "" {
			t.Errorf("%s: the lease's tree differs from the laptop's:\n%s", what, d)
		}
	}
	statusPaths := func(lease, dir string) string {
		t.Helper()
		return strings.Join(gcStatusPaths(must(t, berth(nil, "", "exec", lease, "sh", "-c", "cd "+dir+" && git status --porcelain -z --no-renames"), "lease status").out), "|")
	}
	appendTo := func(dir, rel, extra string) {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(dir, rel))
		if err != nil {
			t.Fatal(err)
		}
		writeFiles(t, dir, map[string]string{rel: string(b) + extra})
	}

	// --- 4. two commits GitHub does not have, plus an unstaged edit
	appendTo(repo, "README.md", "\ncommit one\n")
	gcRun(t, repo, "commit", "-q", "-am", "e2e one")
	writeFiles(t, repo, map[string]string{"added.txt": "added in commit two\n"})
	gcRun(t, repo, "add", "added.txt")
	gcRun(t, repo, "commit", "-q", "-m", "e2e two")
	appendTo(repo, "CONTRIBUTING.md", "\nunstaged edit\n")
	r := start("gm1", "debian13", repo)
	contains(t, r.err, "2 unpushed commits", "bundle: the commits")
	contains(t, r.err, "as a bundle", "bundle: how they travel")
	if got := inLeaseGit("gm1", leaseDir, "log --format=%s -2"); got != "e2e two\ne2e one" {
		t.Errorf("the lease's history is not yours:\n%s", got)
	}
	if got, want := inLeaseGit("gm1", leaseDir, "rev-parse HEAD"), gcRun(t, repo, "rev-parse", "HEAD"); got != want {
		t.Errorf("the lease is at %s, the laptop at %s", got, want)
	}
	if got := inLeaseGit("gm1", leaseDir, "symbolic-ref --short HEAD"); got != "main" {
		t.Errorf("the lease is on %q, the laptop on main", got)
	}
	if got := inLeaseGit("gm1", leaseDir, "rev-parse --abbrev-ref main@{upstream}"); got != "origin/main" {
		t.Errorf("upstream %q", got)
	}
	sameTree("gm1", leaseDir, repo, "unpushed commits")
	if want := strings.Join(gcStatusPaths(gcStatusLocal(t, repo)), "|"); statusPaths("gm1", leaseDir) != want {
		t.Errorf("git status paths differ: lease %q, laptop %q", statusPaths("gm1", leaseDir), want)
	}

	// --- 14. repeat runs against the same lease (berth claude push)
	push := func() result {
		t.Helper()
		r := must(t, berth(env, "", "claude", "push", "gm1"), "claude push")
		for _, l := range strings.Split(r.err, "\n") {
			if strings.Contains(l, "claude: code") {
				t.Logf("push: %s", l)
			}
		}
		return r
	}
	appendTo(repo, "README.md", "\nsecond local edit\n")
	r = push()
	contains(t, r.err, "already has the repository", "push: no new clone")
	if strings.Contains(r.err, "(origin/main) from GitHub in") {
		t.Errorf("a repeat must not clone again:\n%s", r.err)
	}
	sameTree("gm1", leaseDir, repo, "after the first push")
	// a change you reverted locally is put back in the lease
	gcRun(t, repo, "checkout", "CONTRIBUTING.md")
	r = push()
	contains(t, r.err, "put back in the lease", "push: reverted change")
	sameTree("gm1", leaseDir, repo, "after reverting")
	if strings.Contains(statusPaths("gm1", leaseDir), "CONTRIBUTING.md") {
		t.Errorf("the reverted file must be clean in the lease: %s", statusPaths("gm1", leaseDir))
	}
	// work done in the lease on files you did not touch survives a push
	must(t, berth(nil, "", "exec", "gm1", "sh", "-c", "cd "+leaseDir+" && echo 'lease note' > lease-note.txt && echo '# lease edit' >> Dockerfile"), "lease work")
	push()
	if out := strings.TrimSpace(must(t, berth(nil, "", "exec", "gm1", "sh", "-c", "cd "+leaseDir+" && cat lease-note.txt && tail -1 Dockerfile"), "read lease work").out); out != "lease note\n# lease edit" {
		t.Errorf("work done in the lease was lost: %q", out)
	}
	// the laptop commits a file the lease also made: moving the lease would overwrite it, so nothing moves
	must(t, berth(nil, "", "exec", "gm1", "sh", "-c", "cd "+leaseDir+" && echo LEASE > clash.txt"), "lease clash file")
	writeFiles(t, repo, map[string]string{"clash.txt": "from the laptop\n"})
	gcRun(t, repo, "add", "clash.txt")
	gcRun(t, repo, "commit", "-q", "-m", "e2e three")
	before := inLeaseGit("gm1", leaseDir, "rev-parse HEAD")
	r = push()
	contains(t, r.err, "changes of its own that moving it", "push: the clash is refused")
	if out := strings.TrimSpace(must(t, berth(nil, "", "exec", "gm1", "sh", "-c", "cat "+leaseDir+"/clash.txt"), "clash").out); out != "LEASE" {
		t.Errorf("the lease's own file was overwritten: %q", out)
	}
	if after := inLeaseGit("gm1", leaseDir, "rev-parse HEAD"); after != before {
		t.Errorf("the lease must not move on a clash: %s -> %s", before, after)
	}
	// once the lease's file is out of the way the push goes through
	must(t, berth(nil, "", "exec", "gm1", "sh", "-c", "rm -f "+leaseDir+"/clash.txt"), "remove the lease clash file")
	push()
	if got, want := inLeaseGit("gm1", leaseDir, "rev-parse HEAD"), gcRun(t, repo, "rev-parse", "HEAD"); got != want {
		t.Errorf("after the clash was cleared the lease is at %s, the laptop at %s", got, want)
	}
	finish("gm1")

	// --- 5. a detached HEAD with a commit of its own
	gcRun(t, repo, "checkout", "-q", "--detach")
	writeFiles(t, repo, map[string]string{"detached.txt": "d\n"})
	gcRun(t, repo, "add", "detached.txt")
	gcRun(t, repo, "commit", "-q", "-m", "detached work")
	r = start("gm2", "debian13", repo)
	contains(t, r.err, "as a bundle", "detached")
	if rr := berth(nil, "", "exec", "gm2", "sh", "-c", "cd "+leaseDir+" && git symbolic-ref -q HEAD"); rr.code == 0 {
		t.Errorf("the lease's HEAD must be detached, it is on %s", strings.TrimSpace(rr.out))
	}
	if got, want := inLeaseGit("gm2", leaseDir, "rev-parse HEAD"), gcRun(t, repo, "rev-parse", "HEAD"); got != want {
		t.Errorf("detached: the lease is at %s, the laptop at %s", got, want)
	}
	sameTree("gm2", leaseDir, repo, "detached")
	finish("gm2")

	// --- 6. a feature branch that GitHub does not have
	gcRun(t, repo, "switch", "-q", "-c", "feature/x")
	writeFiles(t, repo, map[string]string{"feature.txt": "f\n"})
	gcRun(t, repo, "add", "feature.txt")
	gcRun(t, repo, "commit", "-q", "-m", "feature work")
	start("gm3", "debian13", repo)
	if got := inLeaseGit("gm3", leaseDir, "symbolic-ref --short HEAD"); got != "feature/x" {
		t.Errorf("the lease is on %q, the laptop on feature/x", got)
	}
	if rr := berth(nil, "", "exec", "gm3", "sh", "-c", "cd "+leaseDir+" && git rev-parse --abbrev-ref feature/x@{upstream}"); rr.code == 0 {
		t.Errorf("a branch GitHub does not have has no upstream, got %s", strings.TrimSpace(rr.out))
	}
	if got, want := inLeaseGit("gm3", leaseDir, "rev-parse HEAD"), gcRun(t, repo, "rev-parse", "HEAD"); got != want {
		t.Errorf("feature: the lease is at %s, the laptop at %s", got, want)
	}
	sameTree("gm3", leaseDir, repo, "feature branch")
	finish("gm3")

	// --- 11. a shallow clone (depth 1) with an edit
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	shallow := filepath.Join(root, "berth")
	if out, err := exec.Command("git", "clone", "-q", "--depth", "1", gcRepo, shallow).CombinedOutput(); err != nil {
		t.Skipf("shallow clone failed: %v %s", err, out)
	}
	appendTo(shallow, "README.md", "\nedit in a shallow clone\n")
	r = start("gm4", "debian13", shallow)
	contains(t, r.err, "from GitHub in", "shallow")
	sameTree("gm4", leaseDir, shallow, "shallow clone")
	if got, want := inLeaseGit("gm4", leaseDir, "rev-parse HEAD"), gcRun(t, shallow, "rev-parse", "HEAD"); got != want {
		t.Errorf("shallow: the lease is at %s, the laptop at %s", got, want)
	}
	finish("gm4")

	// --- 12. a linked worktree
	wt := filepath.Join(root, "wt")
	gcRun(t, shallow, "worktree", "add", "-q", "-b", "wt-branch", wt)
	appendTo(wt, "README.md", "\nedit in a worktree\n")
	start("gm5", "debian13", wt)
	sameTree("gm5", "~/work/wt", wt, "worktree")
	if got := inLeaseGit("gm5", "~/work/wt", "symbolic-ref --short HEAD"); got != "wt-branch" {
		t.Errorf("the lease is on %q, the worktree on wt-branch", got)
	}
	finish("gm5")
}

// The safety net and berth git fetch: the lease is ephemeral, so what is committed or changed in its repository is reported when a session ends and can be brought
// home as refs without touching anything on either side. code_paths checks out part of the repository only.
func TestGitEngineSafetyNetFetchAndCodePaths(t *testing.T) {
	env, start, finish := gcSetup(t)
	repo := gcClone(t)
	leaseDir := "~/work/berth"
	inLease := func(lease, script string) string {
		t.Helper()
		return strings.TrimSpace(must(t, berth(nil, "", "exec", lease, "sh", "-c", script), script).out)
	}

	// --- 16. work done in the lease
	start("gs1", "debian13", repo)
	inLease("gs1", "cd "+leaseDir+" && echo 'made in the lease' > lease-made.txt && git add lease-made.txt && git -c user.name=t -c user.email=t@example.com commit -q -m 'made in the lease'")
	inLease("gs1", "cd "+leaseDir+" && echo 'scratch work' > scratch.txt && echo '# edited in the lease' >> README.md")
	headBefore := gcRun(t, repo, "rev-parse", "HEAD")
	statusBefore := gcStatusLocal(t, repo)

	r := must(t, berth(env, "", "exec", "gs1", "true"), "a session that ends")
	contains(t, r.err, "lease gs1 holds 1 commit and 2 changed files", "the safety net warning")
	contains(t, r.err, "berth git fetch gs1", "the way home")
	contains(t, r.err, "scratch.txt", "it names the files")
	if strings.Contains(r.err, "a.txt") {
		t.Errorf("berth's own files are not the lease's work:\n%s", r.err)
	}

	r = must(t, berth(env, "", "git", "fetch", "gs1"), "berth git fetch")
	contains(t, r.err, "brought home from lease gs1", "fetch: the result")
	if got := gcRun(t, repo, "log", "-1", "--format=%s", "refs/remotes/gs1/lease-head"); got != "made in the lease" {
		t.Errorf("lease-head: %q", got)
	}
	if got := gcRun(t, repo, "show", "refs/remotes/gs1/berth-wip:scratch.txt"); got != "scratch work" {
		t.Errorf("the snapshot lacks the uncommitted file: %q", got)
	}
	if got := gcRun(t, repo, "show", "refs/remotes/gs1/berth-wip:lease-made.txt"); got != "made in the lease" {
		t.Errorf("the snapshot lacks the committed file: %q", got)
	}
	// nothing of yours changed
	if got := gcRun(t, repo, "rev-parse", "HEAD"); got != headBefore {
		t.Errorf("your HEAD moved: %s -> %s", headBefore, got)
	}
	if got := gcStatusLocal(t, repo); got != statusBefore {
		t.Errorf("your working tree changed:\n%q\n%q", statusBefore, got)
	}
	// and nothing of the lease's: its files and branches are as they were
	if got := inLease("gs1", "cd "+leaseDir+" && git status --porcelain | sort | tr '\\n' ' '"); !strings.Contains(got, "scratch.txt") || !strings.Contains(got, "README.md") {
		t.Errorf("the lease's own changes must still be there: %q", got)
	}
	// a lease that holds nothing new says so; berth down warns first
	finish("gs1")
	start("gs2", "debian13", repo)
	r = must(t, berth(env, "", "exec", "gs2", "true"), "a clean lease")
	if strings.Contains(r.err, "holds") {
		t.Errorf("a lease with no work of its own must not warn:\n%s", r.err)
	}
	r = must(t, berth(env, "", "git", "fetch", "gs2"), "fetch from a clean lease")
	contains(t, r.err, "holds nothing that your machine does not have", "fetch: nothing new")
	inLease("gs2", "cd "+leaseDir+" && echo precious > precious.txt")
	r = must(t, berth(env, "", "down", "-y", "gs2"), "down")
	contains(t, r.err, "berth git fetch gs2", "berth down warns about work that would be lost")

	// --- a lease that was not set up by --claude has nothing to fetch
	leasesPlain := "gs3"
	must(t, berth(nil, "", "up", "debian13", "--name", leasesPlain, "--no-aws"), "plain up")
	t.Cleanup(func() { berth(nil, "", "down", "-y", leasesPlain) })
	if rr := berth(env, "", "git", "fetch", leasesPlain); rr.code == 0 || !strings.Contains(rr.err, "was not started with --claude") {
		t.Errorf("a plain lease has no repository: %+v", rr)
	}
	finish(leasesPlain)

	// --- code_paths: only part of the repository is checked out, and only changes inside it are sent
	cfg := filepath.Join(t.TempDir(), "paths.yaml")
	if err := os.WriteFile(cfg, []byte("claude:\n  credentials: false\n  version: "+localClaudeVersion()+"\n  code_paths: [cmd, go.mod]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	must(t, berth(nil, "", "config", cfg), "config with code_paths")
	appendTo := func(rel, extra string) {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(repo, rel))
		if err != nil {
			t.Fatal(err)
		}
		writeFiles(t, repo, map[string]string{rel: string(b) + extra})
	}
	appendTo("go.mod", "\n// edit inside the paths\n")
	appendTo("README.md", "\nedit outside the paths\n")
	r = start("gs4", "debian13", repo)
	contains(t, r.err, "only cmd, go.mod checked out", "code_paths: the summary")
	got := gcLease(t, "gs4", leaseDir)
	if _, ok := got["go.mod"]; !ok {
		t.Error("go.mod is a code path and must be in the lease")
	}
	for k := range got {
		if !strings.HasPrefix(k, "cmd/") && k != "go.mod" {
			t.Errorf("%s is outside the code paths and must not be in the lease", k)
		}
	}
	if len(got) < 2 {
		t.Errorf("cmd/ must be checked out: %v", got)
	}
	if want := gcHashes(t, repo, []string{"go.mod"})["go.mod"]; got["go.mod"] != want {
		t.Error("the edit inside the paths must be sent")
	}
	if st := inLease("gs4", "cd "+leaseDir+" && git status --porcelain"); strings.Contains(st, "README.md") || strings.Contains(st, "internal/") {
		t.Errorf("files outside the code paths must not show up in the lease's status:\n%s", st)
	}
	finish("gs4")
}
