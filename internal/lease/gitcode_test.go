package lease

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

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
	var eb bytes.Buffer
	cmd.Stderr = &eb
	err := cmd.Run()
	code = 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(logf)
	return code, string(b), eb.String()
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
		// a repeat against the same folder moves it on without cloning again
		if code, _, stderr := runPrepare(t, nil, url, d, second, depth); code != 0 {
			t.Fatalf("depth %q: repeat exit %d: %s", depth, code, stderr)
		}
		if head := gitOK(t, d, "rev-parse", "HEAD"); head != second {
			t.Errorf("depth %q: after the repeat at %s, want %s", depth, head, second)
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
