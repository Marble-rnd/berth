package lease

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Marble-rnd/berth/internal/config"
	"github.com/Marble-rnd/berth/internal/gitcode"
)

func needGitSh(t *testing.T) {
	t.Helper()
	for _, b := range []string{"git", "sh"} {
		if _, err := exec.LookPath(b); err != nil {
			t.Skip("no " + b)
		}
	}
}

func gitOK(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// bareWithTwoCommits serves two commits from a bare repository that a file:// URL can clone.
func bareWithTwoCommits(t *testing.T) (url, first, second string) {
	t.Helper()
	root := t.TempDir()
	seed := filepath.Join(root, "seed")
	if err := os.MkdirAll(seed, 0o755); err != nil {
		t.Fatal(err)
	}
	gitOK(t, seed, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(seed, "a.txt"), []byte("one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitOK(t, seed, "add", "-A")
	gitOK(t, seed, "commit", "-q", "-m", "one")
	first = gitOK(t, seed, "rev-parse", "HEAD")
	if err := os.WriteFile(filepath.Join(seed, "b.txt"), []byte("two\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitOK(t, seed, "add", "-A")
	gitOK(t, seed, "commit", "-q", "-m", "two")
	second = gitOK(t, seed, "rev-parse", "HEAD")
	bare := filepath.Join(root, "remote.git")
	gitOK(t, root, "clone", "-q", "--bare", seed, bare)
	gitOK(t, bare, "config", "uploadpack.allowFilter", "true")
	return "file://" + bare, first, second
}

// runPrepare runs gitPrepareScript the way the lease does (sh -c SCRIPT _ url dir base depth), with a recording git first on PATH. It returns the exit code,
// the log of git's argument lists and stderr.
func runPrepare(t *testing.T, env []string, url, dir, base, depth string) (code int, argvLog, stderr string) {
	code, argvLog, _, stderr = runPrepare4(t, env, url, dir, base, depth)
	return
}

func runPrepareOut(t *testing.T, env []string, url, dir, base, depth string) (code int, stdout, stderr string) {
	code, _, stdout, stderr = runPrepare4(t, env, url, dir, base, depth)
	return
}

func runPrepare4(t *testing.T, env []string, url, dir, base, depth string) (code int, argvLog, stdout, stderr string) {
	t.Helper()
	bin := t.TempDir()
	logf := filepath.Join(t.TempDir(), "argv.log")
	realGit, _ := exec.LookPath("git")
	wrapper := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> '" + logf + "'\nexec '" + realGit + "' \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(wrapper), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", "-c", gitPrepareScript, "_", url, dir, base, depth)
	cmd.Env = append(append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null", "PATH="+bin+":"+os.Getenv("PATH"), "GITHUB_TOKEN=", "GH_TOKEN="), env...)
	var eb, ob bytes.Buffer
	cmd.Stderr, cmd.Stdout = &eb, &ob
	err := cmd.Run()
	code = 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(logf)
	return code, string(b), ob.String(), eb.String()
}

func TestPrepareClonesTheBaseAndChecksItOut(t *testing.T) {
	needGitSh(t)
	url, first, second := bareWithTwoCommits(t)
	dir := filepath.Join(t.TempDir(), "work", "repo")
	for _, depth := range []string{"", "1"} {
		d := dir + depth
		code, _, stderr := runPrepare(t, nil, url, d, first, depth)
		if code != 0 {
			t.Fatalf("depth %q: exit %d: %s", depth, code, stderr)
		}
		if head := gitOK(t, d, "rev-parse", "HEAD"); head != first {
			t.Errorf("depth %q: at %s, want %s", depth, head, first)
		}
		if _, err := os.Stat(filepath.Join(d, "b.txt")); err == nil {
			t.Errorf("depth %q: b.txt belongs to the second commit only", depth)
		}
		// a repeat against the same folder does not clone again and does not move it: it only makes sure the commit is there; moving is the checkout step's job
		code, out, stderr := runPrepareOut(t, nil, url, d, second, depth)
		if code != 0 {
			t.Fatalf("depth %q: repeat exit %d: %s", depth, code, stderr)
		}
		if !strings.Contains(out, "berth-git: existing") {
			t.Errorf("depth %q: a repeat must say the repository was there: %q", depth, out)
		}
		if head := gitOK(t, d, "rev-parse", "HEAD"); head != first {
			t.Errorf("depth %q: a repeat must not move HEAD, at %s", depth, head)
		}
		if err := exec.Command("git", "-C", d, "cat-file", "-e", second+"^{commit}").Run(); err != nil {
			t.Errorf("depth %q: the new base must have been fetched", depth)
		}
		if code, out := shRun(t, gitCheckoutScript, nil, d, second, "", "safe"); code != 0 {
			t.Fatalf("depth %q: checkout exit %d: %s", depth, code, out)
		}
		if _, err := os.Stat(filepath.Join(d, "b.txt")); err != nil {
			t.Errorf("depth %q: b.txt must be there at the second commit", depth)
		}
	}
}

func TestPrepareExitCodes(t *testing.T) {
	needGitSh(t)
	url, first, _ := bareWithTwoCommits(t)
	t.Run("clone failure", func(t *testing.T) {
		code, _, _ := runPrepare(t, nil, "file://"+filepath.Join(t.TempDir(), "nope.git"), filepath.Join(t.TempDir(), "d"), first, "")
		if code != gitCloneFailed {
			t.Fatalf("exit %d, want %d", code, gitCloneFailed)
		}
	})
	t.Run("base not on the remote", func(t *testing.T) {
		code, _, _ := runPrepare(t, nil, url, filepath.Join(t.TempDir(), "d"), strings.Repeat("a", 40), "")
		if code != gitBaseMissing {
			t.Fatalf("exit %d, want %d", code, gitBaseMissing)
		}
	})
	t.Run("folder with other files in it", func(t *testing.T) {
		d := filepath.Join(t.TempDir(), "d")
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, "mine.txt"), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		code, _, _ := runPrepare(t, nil, url, d, first, "")
		if code != gitDirNotEmpty {
			t.Fatalf("exit %d, want %d", code, gitDirNotEmpty)
		}
		if _, err := os.Stat(filepath.Join(d, "mine.txt")); err != nil {
			t.Error("a folder that holds other files must be left alone")
		}
	})
	t.Run("an empty existing folder is fine", func(t *testing.T) {
		d := filepath.Join(t.TempDir(), "d")
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		if code, _, stderr := runPrepare(t, nil, url, d, first, ""); code != 0 {
			t.Fatalf("exit %d: %s", code, stderr)
		}
	})
}

// The token comes from the lease's environment and is handed to git only through its environment and a credential helper that reads the variable when git
// asks. It must be in no argument list and in no file.
func TestPrepareNeverPutsTheTokenInArgumentsOrFiles(t *testing.T) {
	needGitSh(t)
	const token = "ghp_SUPERSECRETTOKEN0123456789"
	url, first, _ := bareWithTwoCommits(t)
	dir := filepath.Join(t.TempDir(), "repo")
	code, argv, stderr := runPrepare(t, []string{"GITHUB_TOKEN=" + token}, url, dir, first, "")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	if strings.Contains(argv, token) || strings.Contains(stderr, token) {
		t.Fatalf("the token showed up in git's arguments or output:\n%s\n%s", argv, stderr)
	}
	if strings.Contains(gitPrepareScript, token) {
		t.Fatal("the token is in the script text")
	}
	cfg, err := os.ReadFile(filepath.Join(dir, ".git", "config"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(cfg), token) {
		t.Fatalf("the token was written to the repository config:\n%s", cfg)
	}
	// what is stored is the helper, which reads the variable at use
	if !strings.Contains(string(cfg), "GITHUB_TOKEN") || !strings.Contains(string(cfg), "credential") {
		t.Errorf("the credential helper should be in the config for later fetches:\n%s", cfg)
	}
	// GH_TOKEN works as well
	dir2 := filepath.Join(t.TempDir(), "repo2")
	if code, argv, _ := runPrepare(t, []string{"GH_TOKEN=" + token}, url, dir2, first, ""); code != 0 || strings.Contains(argv, token) {
		t.Fatalf("GH_TOKEN: exit %d, argv leaked: %v", code, strings.Contains(argv, token))
	}
	// without a token no helper is configured (a public repository must be cloned anonymously)
	dir3 := filepath.Join(t.TempDir(), "repo3")
	if code, _, _ := runPrepare(t, nil, url, dir3, first, ""); code != 0 {
		t.Fatalf("no token: exit %d", code)
	}
	cfg3, _ := os.ReadFile(filepath.Join(dir3, ".git", "config"))
	if strings.Contains(string(cfg3), "credential") {
		t.Errorf("no credential helper may be set without a token:\n%s", cfg3)
	}
}

func TestApplyRemovals(t *testing.T) {
	needGitSh(t)
	_, _, _ = bareWithTwoCommits(t)
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	if err := os.MkdirAll(filepath.Join(repo, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	gitOK(t, repo, "init", "-q")
	for _, f := range []string{"keep.txt", "gone.txt", "docs/a.md", "odd name\tä.txt"} {
		if err := os.WriteFile(filepath.Join(repo, f), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	gitOK(t, repo, "add", "-A")
	gitOK(t, repo, "commit", "-q", "-m", "c")

	run := func(kind string, paths ...string) {
		t.Helper()
		var in bytes.Buffer
		for _, p := range paths {
			in.WriteString(p)
			in.WriteByte(0)
		}
		cmd := exec.Command("sh", "-c", gitApplyScript, "_", repo, kind)
		cmd.Stdin = &in
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s: %v\n%s", kind, err, out)
		}
	}
	run("gone", "gone.txt", "odd name\tä.txt")
	run("hidden", "docs/a.md")
	for _, f := range []string{"gone.txt", "odd name\tä.txt", "docs/a.md"} {
		if _, err := os.Stat(filepath.Join(repo, f)); err == nil {
			t.Errorf("%q must be removed", f)
		}
	}
	if _, err := os.Stat(filepath.Join(repo, "keep.txt")); err != nil {
		t.Error("keep.txt must stay")
	}
	st := gitOK(t, repo, "status", "--porcelain")
	if strings.Contains(st, "docs/a.md") {
		t.Errorf("a hidden file must not show as deleted:\n%s", st)
	}
	if !strings.Contains(st, "gone.txt") {
		t.Errorf("a file deleted on the laptop shows as deleted in the lease, like it does there:\n%s", st)
	}
}

func TestPrepareReasonsArePlain(t *testing.T) {
	r := &gitcode.Repo{URL: "https://github.com/o/r.git", Base: strings.Repeat("a", 40), BaseRef: "origin/main"}
	for code, want := range map[int]string{
		gitNoGit:       "no git",
		gitCloneFailed: "could not clone https://github.com/o/r",
		gitBaseMissing: "GitHub does not have commit aaaaaaa",
		gitDirNotEmpty: "already has files",
		gitCheckoutBad: "check out aaaaaaa",
		7:              "exit 7",
	} {
		if got := prepareReason(code, r, "fatal: something\n"); !strings.Contains(got, want) {
			t.Errorf("exit %d: %q lacks %q", code, got, want)
		}
	}
	if got := prepareReason(gitCloneFailed, r, "remote: Repository not found.\nfatal: repository not found"); !strings.Contains(got, "GITHUB_TOKEN") || !strings.Contains(got, "repository not found") {
		t.Errorf("a clone failure says how to fix a private repo and what git said: %q", got)
	}
	if n := codeEngineNote("auto", "x"); n != "claude: code: git engine skipped (x): copying the files" {
		t.Errorf("%q", n)
	}
	if n := codeEngineNote("git", "x"); !strings.Contains(n, "not possible here (x)") {
		t.Errorf("%q", n)
	}
}

func shRun(t *testing.T, script string, stdin []byte, args ...string) (int, string) {
	t.Helper()
	cmd := exec.Command("sh", append([]string{"-c", script, "_"}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	if ee, ok := err.(*exec.ExitError); ok {
		return ee.ExitCode(), out.String()
	} else if err != nil {
		t.Fatal(err)
	}
	return 0, out.String()
}

// cloneAt clones the fixture's bare remote into a fresh folder, checked out at rev.
func cloneAt(t *testing.T, url, rev string) string {
	t.Helper()
	d := filepath.Join(t.TempDir(), "lease")
	gitOK(t, filepath.Dir(d), "clone", "-q", "--no-checkout", url, d)
	gitOK(t, d, "checkout", "-q", "--detach", rev)
	return d
}

func TestCheckoutScript(t *testing.T) {
	needGitSh(t)
	url, first, second := bareWithTwoCommits(t)

	t.Run("a branch named like yours, with its upstream", func(t *testing.T) {
		d := cloneAt(t, url, first)
		if code, out := shRun(t, gitCheckoutScript, nil, d, second, "main", "safe"); code != 0 {
			t.Fatalf("exit %d: %s", code, out)
		}
		if b := gitOK(t, d, "symbolic-ref", "--short", "HEAD"); b != "main" {
			t.Errorf("on %q", b)
		}
		if h := gitOK(t, d, "rev-parse", "HEAD"); h != second {
			t.Errorf("at %s", h)
		}
		if up := gitOK(t, d, "rev-parse", "--abbrev-ref", "main@{upstream}"); up != "origin/main" {
			t.Errorf("upstream %q", up)
		}
	})
	t.Run("a branch that the remote does not have has no upstream", func(t *testing.T) {
		d := cloneAt(t, url, first)
		if code, out := shRun(t, gitCheckoutScript, nil, d, second, "feature/x", "safe"); code != 0 {
			t.Fatalf("exit %d: %s", code, out)
		}
		if b := gitOK(t, d, "symbolic-ref", "--short", "HEAD"); b != "feature/x" {
			t.Errorf("on %q", b)
		}
	})
	t.Run("detached", func(t *testing.T) {
		d := cloneAt(t, url, first)
		if code, out := shRun(t, gitCheckoutScript, nil, d, second, "", "safe"); code != 0 {
			t.Fatalf("exit %d: %s", code, out)
		}
		if err := exec.Command("git", "-C", d, "symbolic-ref", "-q", "HEAD").Run(); err == nil {
			t.Error("HEAD must be detached")
		}
	})
	t.Run("already there is a no-op", func(t *testing.T) {
		d := cloneAt(t, url, first)
		if code, _ := shRun(t, gitCheckoutScript, nil, d, first, "", "safe"); code != 0 {
			t.Fatal(code)
		}
	})
	t.Run("work done in the lease is never thrown away", func(t *testing.T) {
		d := cloneAt(t, url, first)
		// the second commit adds b.txt; make a b.txt of the lease's own, and edit a.txt the second commit does not touch
		if err := os.WriteFile(filepath.Join(d, "b.txt"), []byte("MY OWN WORK\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, "a.txt"), []byte("my edit\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		code, _ := shRun(t, gitCheckoutScript, nil, d, second, "", "safe")
		if code != gitWouldLose {
			t.Fatalf("exit %d, want %d (an untracked b.txt would be overwritten)", code, gitWouldLose)
		}
		if b, _ := os.ReadFile(filepath.Join(d, "b.txt")); string(b) != "MY OWN WORK\n" {
			t.Errorf("the lease's work was lost: %q", b)
		}
		if h := gitOK(t, d, "rev-parse", "HEAD"); h != first {
			t.Errorf("HEAD must not move: %s", h)
		}
		// force is for a folder that was just cloned: nothing to lose
		if code, out := shRun(t, gitCheckoutScript, nil, d, second, "", "force"); code != 0 {
			t.Fatalf("force: exit %d: %s", code, out)
		}
	})
	t.Run("edits that do not clash are carried over", func(t *testing.T) {
		d := cloneAt(t, url, first)
		if err := os.WriteFile(filepath.Join(d, "a.txt"), []byte("my edit\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if code, out := shRun(t, gitCheckoutScript, nil, d, second, "", "safe"); code != 0 {
			t.Fatalf("exit %d: %s", code, out)
		}
		if b, _ := os.ReadFile(filepath.Join(d, "a.txt")); string(b) != "my edit\n" {
			t.Errorf("an edit that does not clash must survive the move: %q", b)
		}
	})
}

func TestBundleScriptTakesUnpushedCommits(t *testing.T) {
	needGitSh(t)
	url, first, _ := bareWithTwoCommits(t)
	// the laptop: two commits on top of first
	laptop := cloneAt(t, url, first)
	for i, name := range []string{"m1.txt", "m2.txt"} {
		if err := os.WriteFile(filepath.Join(laptop, name), []byte(name), 0o644); err != nil {
			t.Fatal(err)
		}
		gitOK(t, laptop, "add", "-A")
		gitOK(t, laptop, "commit", "-q", "-m", "mine "+string(rune('1'+i)))
	}
	head := gitOK(t, laptop, "rev-parse", "HEAD")
	b, err := gitcode.Bundle(t.Context(), laptop, first, head, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	// the lease: a clone at the base
	lease := cloneAt(t, url, first)
	if code, out := shRun(t, gitBundleScript, b, lease, head); code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	if got := gitOK(t, lease, "rev-parse", "refs/berth/head"); got != head {
		t.Fatalf("got %s", got)
	}
	if code, out := shRun(t, gitCheckoutScript, nil, lease, head, "work", "safe"); code != 0 {
		t.Fatalf("checkout: exit %d: %s", code, out)
	}
	if got := gitOK(t, lease, "log", "--format=%s", first+"..HEAD"); got != "mine 2\nmine 1" {
		t.Errorf("history in the lease: %q", got)
	}
	// garbage is refused
	if code, _ := shRun(t, gitBundleScript, []byte("not a bundle"), lease, head); code != gitBundleBad {
		t.Errorf("exit %d, want %d", code, gitBundleBad)
	}
}

func TestRestoreAndManifestScripts(t *testing.T) {
	needGitSh(t)
	url, first, _ := bareWithTwoCommits(t)
	d := cloneAt(t, url, first)
	// the manifest round trip, NUL separated, odd names included
	paths := []string{"a.txt", "odd name\tä.txt", "new/dir/x"}
	var w bytes.Buffer
	for _, p := range paths {
		w.WriteString(p)
		w.WriteByte(0)
	}
	if code, out := shRun(t, gitManifestScript, w.Bytes(), d, "write"); code != 0 {
		t.Fatalf("write: %d %s", code, out)
	}
	if code, got := shRun(t, gitManifestScript, nil, d, "read"); code != 0 || got != w.String() {
		t.Fatalf("read: %d %q", code, got)
	}
	if code, got := shRun(t, gitManifestScript, nil, filepath.Join(t.TempDir(), "none"), "read"); code != 0 || got != "" {
		t.Fatalf("a missing manifest reads as nothing: %d %q", code, got)
	}
	// a tracked file changed in the lease comes back as the commit has it; an untracked one goes
	if err := os.WriteFile(filepath.Join(d, "a.txt"), []byte("changed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(d, "stray.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitOK(t, d, "update-index", "--skip-worktree", "a.txt")
	if code, out := shRun(t, gitRestoreScript, []byte("a.txt\x00"), d, first, "tracked"); code != 0 {
		t.Fatalf("tracked: %d %s", code, out)
	}
	if b, _ := os.ReadFile(filepath.Join(d, "a.txt")); string(b) != "one\n" {
		t.Errorf("a.txt = %q, want the commit's", b)
	}
	if code, out := shRun(t, gitRestoreScript, []byte("stray.txt\x00"), d, first, "untracked"); code != 0 {
		t.Fatalf("untracked: %d %s", code, out)
	}
	if _, err := os.Stat(filepath.Join(d, "stray.txt")); err == nil {
		t.Error("stray.txt must be removed")
	}
	if st := gitOK(t, d, "status", "--porcelain"); st != "" {
		t.Errorf("the tree is clean again, got %q", st)
	}
}

// shSplit is shRun with stdout and stderr kept apart (a bundle is binary on stdout).
func shSplit(t *testing.T, script string, args ...string) (code int, stdout []byte, stderr string) {
	t.Helper()
	cmd := exec.Command("sh", append([]string{"-c", script, "_"}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
	var o, e bytes.Buffer
	cmd.Stdout, cmd.Stderr = &o, &e
	err := cmd.Run()
	if ee, ok := err.(*exec.ExitError); ok {
		return ee.ExitCode(), o.Bytes(), e.String()
	} else if err != nil {
		t.Fatal(err)
	}
	return 0, o.Bytes(), e.String()
}

// leaseAsBerthLeftIt is a clone at first that has the markers berth writes: the commit it put there and the paths it managed.
func leaseAsBerthLeftIt(t *testing.T, url, first string, managed ...string) string {
	t.Helper()
	d := cloneAt(t, url, first)
	gitOK(t, d, "checkout", "-q", "-B", "main", first)
	if err := os.WriteFile(filepath.Join(d, ".git", "berth-base"), []byte(first+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var w bytes.Buffer
	for _, p := range managed {
		w.WriteString(p)
		w.WriteByte(0)
	}
	if err := os.WriteFile(filepath.Join(d, ".git", "berth-managed"), w.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	return d
}

func TestSafetyScriptCountsOnlyWhatIsTheLeasesOwn(t *testing.T) {
	needGitSh(t)
	url, first, _ := bareWithTwoCommits(t)
	d := leaseAsBerthLeftIt(t, url, first, "a.txt")
	// a lease where berth wrote a.txt and nothing else happened: silent about everything
	if err := os.WriteFile(filepath.Join(d, "a.txt"), []byte("sent by berth\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, out := shRun(t, gitSafetyScript, nil, d)
	if code != 0 || !strings.Contains(out, "commits 0") || !strings.Contains(out, "changes 0") {
		t.Fatalf("%d %q", code, out)
	}
	// the person's own work in the lease: a new file, a changed tracked file berth did not touch, and a commit
	if err := os.WriteFile(filepath.Join(d, "mine.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(d, "odd name.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitOK(t, d, "add", "mine.txt")
	gitOK(t, d, "commit", "-q", "-m", "lease commit")
	if err := os.WriteFile(filepath.Join(d, "b.txt"), []byte("not tracked at first"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, out = shRun(t, gitSafetyScript, nil, d)
	if code != 0 || !strings.Contains(out, "commits 1") || !strings.Contains(out, "changes 2") || !strings.Contains(out, "e odd name.txt") || !strings.Contains(out, "e b.txt") {
		t.Fatalf("%d %q", code, out)
	}
	if strings.Contains(out, "a.txt") {
		t.Errorf("a path berth wrote is not the lease's own work: %q", out)
	}
	// a lease berth did not set up says nothing
	if code, out := shRun(t, gitSafetyScript, nil, t.TempDir()); code != 0 || out != "" {
		t.Errorf("%d %q", code, out)
	}
}

func TestSnapshotScriptBundlesTheLeasesWorkWithoutChangingIt(t *testing.T) {
	needGitSh(t)
	url, first, second := bareWithTwoCommits(t)
	d := leaseAsBerthLeftIt(t, url, first)

	// nothing new: exit 98
	if code, _, _ := shSplit(t, gitSnapshotScript, d, "L1"); code != gitNothingNew {
		t.Fatalf("exit %d, want %d", code, gitNothingNew)
	}
	// no repository set up by berth: exit 97
	if code, _, _ := shSplit(t, gitSnapshotScript, cloneAt(t, url, first), "L1"); code != gitNoBase {
		t.Fatalf("exit %d, want %d", code, gitNoBase)
	}

	// work: a commit on a branch, a tracked file changed, an untracked file
	if err := os.WriteFile(filepath.Join(d, "lease.txt"), []byte("committed in the lease\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitOK(t, d, "add", "lease.txt")
	gitOK(t, d, "commit", "-q", "-m", "committed in the lease")
	if err := os.WriteFile(filepath.Join(d, "a.txt"), []byte("edited, not committed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(d, "scratch.txt"), []byte("untracked\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitOK(t, d, "add", "a.txt") // staged: the snapshot must not disturb the index either
	statusBefore := gitOK(t, d, "status", "--porcelain")
	headBefore := gitOK(t, d, "rev-parse", "HEAD")
	refsBefore := gitOK(t, d, "for-each-ref", "--format=%(refname)")

	code, bundle, stderr := shSplit(t, gitSnapshotScript, d, "L1")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	if got := gitOK(t, d, "status", "--porcelain"); got != statusBefore {
		t.Errorf("the lease's working tree and index must not change:\n%s\nvs\n%s", statusBefore, got)
	}
	if got := gitOK(t, d, "rev-parse", "HEAD"); got != headBefore {
		t.Errorf("HEAD moved")
	}
	after := gitOK(t, d, "for-each-ref", "--format=%(refname)")
	if after != refsBefore+"\nrefs/berth/wip" && after != "refs/berth/wip\n"+refsBefore && !strings.Contains(after, "refs/berth/wip") {
		t.Errorf("only refs/berth/wip may be added in the lease: %q -> %q", refsBefore, after)
	}

	// the laptop: a clone that has the first commit; fetch the bundle into a namespace of its own
	laptop := cloneAt(t, url, second)
	gitOK(t, laptop, "checkout", "-q", "--detach", first)
	bf := filepath.Join(t.TempDir(), "x.bundle")
	if err := os.WriteFile(bf, bundle, 0o600); err != nil {
		t.Fatal(err)
	}
	gitOK(t, laptop, "-c", "fetch.fsckObjects=true", "fetch", "--no-tags", "-q", bf,
		"+refs/heads/*:refs/remotes/L1/*", "+refs/berth/wip:refs/remotes/L1/berth-wip", "+HEAD:refs/remotes/L1/lease-head")
	if got := gitOK(t, laptop, "log", "--format=%s", "-1", "refs/remotes/L1/lease-head"); got != "committed in the lease" {
		t.Errorf("lease-head: %q", got)
	}
	if got := gitOK(t, laptop, "show", "refs/remotes/L1/berth-wip:a.txt"); got != "edited, not committed" {
		t.Errorf("the snapshot has the tracked edit: %q", got)
	}
	if got := gitOK(t, laptop, "show", "refs/remotes/L1/berth-wip:scratch.txt"); got != "untracked" {
		t.Errorf("the snapshot has the untracked file: %q", got)
	}
	if got := gitOK(t, laptop, "show", "refs/remotes/L1/berth-wip:lease.txt"); got != "committed in the lease" {
		t.Errorf("the snapshot has the committed file: %q", got)
	}
	if got := gitOK(t, laptop, "rev-parse", "--abbrev-ref", "HEAD"); got != "HEAD" {
		t.Errorf("your own branches must not be touched, HEAD is %q", got)
	}
	// a second run with nothing uncommitted drops the old snapshot
	gitOK(t, d, "reset", "-q", "--hard")
	gitOK(t, d, "clean", "-q", "-fd")
	if code, _, _ := shSplit(t, gitSnapshotScript, d, "L1"); code != 0 {
		t.Errorf("the lease commit is still new: exit %d", code)
	}
	if err := exec.Command("git", "-C", d, "rev-parse", "-q", "--verify", "refs/berth/wip").Run(); err == nil {
		t.Error("a clean tree has no snapshot: the old one must be dropped")
	}
}

func TestPrepareChecksOutOnlyTheCodePaths(t *testing.T) {
	needGitSh(t)
	url, _, second := bareWithTwoCommits(t)
	d := filepath.Join(t.TempDir(), "sparse")
	cmd := exec.Command("sh", "-c", gitPrepareScript, "_", url, d, second, "", "/b.txt")
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if _, err := os.Stat(filepath.Join(d, "b.txt")); err != nil {
		t.Error("b.txt is in the code paths and must be checked out")
	}
	if _, err := os.Stat(filepath.Join(d, "a.txt")); err == nil {
		t.Error("a.txt is outside the code paths and must not be checked out")
	}
	if st := gitOK(t, d, "status", "--porcelain"); st != "" {
		t.Errorf("files outside the code paths do not show as deleted: %q", st)
	}
}

func TestPlanCodeSaysWhatTheEngineWouldDo(t *testing.T) {
	needGitSh(t)
	url, first, _ := bareWithTwoCommits(t)
	repo := filepath.Join(t.TempDir(), "proj")
	gitOK(t, filepath.Dir(repo), "clone", "-q", url, repo)
	gitOK(t, repo, "remote", "set-url", "origin", "git@github.com:o/r.git")
	_ = first
	if err := os.WriteFile(filepath.Join(repo, "c.txt"), []byte("committed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitOK(t, repo, "add", "-A")
	gitOK(t, repo, "commit", "-q", "-m", "mine")
	if err := os.WriteFile(filepath.Join(repo, "wip.txt"), []byte("not committed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(repo, "a.txt")); err != nil {
		t.Fatal(err)
	}
	m := newMgr(t, nil)
	var out bytes.Buffer
	if err := m.PlanCode(t.Context(), &config.Delegation{}, repo, &out); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	for _, want := range []string{"repository:  https://github.com/o/r", "base:", "origin/main", "1 unpushed commit, a bundle of", "your changes: 1 file", "wip.txt", "removed:     1 file", "engine:      auto"} {
		if !strings.Contains(got, want) {
			t.Errorf("the plan lacks %q:\n%s", want, got)
		}
	}
	// a folder the engine does not apply to says why and what happens instead
	plain := t.TempDir()
	out.Reset()
	if err := m.PlanCode(t.Context(), &config.Delegation{}, plain, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "not used: the folder is not a git repository") || !strings.Contains(out.String(), "copied instead") {
		t.Errorf("%s", out.String())
	}
	// the config can say copy
	out.Reset()
	if err := m.PlanCode(t.Context(), &config.Delegation{Claude: config.ClaudeConfig{Code: "copy"}}, repo, &out); err != nil || !strings.Contains(out.String(), "as the config says") {
		t.Errorf("%v %s", err, out.String())
	}
	if err := m.PlanCode(t.Context(), &config.Delegation{}, filepath.Join(plain, "nope"), &out); err == nil {
		t.Error("a missing folder is an error")
	}
}
