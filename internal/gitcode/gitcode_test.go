package gitcode

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func need(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
}

func run(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false", "-c", "protocol.file.allow=always"}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func write(t *testing.T, dir, rel, content string) {
	t.Helper()
	p := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// fixture: a bare "remote", a work clone of it whose origin URL is then rewritten to a GitHub address (the remote-tracking branches stay).
type fixture struct{ top, bare string }

func newFixture(t *testing.T, githubURL string) fixture {
	t.Helper()
	need(t)
	root := t.TempDir()
	seed := filepath.Join(root, "seed")
	if err := os.MkdirAll(seed, 0o755); err != nil {
		t.Fatal(err)
	}
	run(t, seed, "init", "-q", "-b", "main")
	write(t, seed, "README.md", "hello\n")
	write(t, seed, "src/a.txt", "a\n")
	write(t, seed, "src/b.txt", "b\n")
	run(t, seed, "add", "-A")
	run(t, seed, "commit", "-q", "-m", "one")
	write(t, seed, "src/c.txt", "c\n")
	run(t, seed, "add", "-A")
	run(t, seed, "commit", "-q", "-m", "two")
	bare := filepath.Join(root, "remote.git")
	run(t, root, "clone", "-q", "--bare", seed, bare)
	top := filepath.Join(root, "work")
	run(t, root, "clone", "-q", bare, top)
	if githubURL != "" {
		run(t, top, "remote", "set-url", "origin", githubURL)
	}
	return fixture{top: realPath(top), bare: bare}
}

func TestNormalizeGitHub(t *testing.T) {
	const want = "https://github.com/Marble-rnd/berth.git"
	for _, in := range []string{
		"https://github.com/Marble-rnd/berth",
		"https://github.com/Marble-rnd/berth.git",
		"https://github.com/Marble-rnd/berth/",
		"git@github.com:Marble-rnd/berth.git",
		"git@github.com:Marble-rnd/berth",
		"ssh://git@github.com/Marble-rnd/berth.git",
		"git://github.com/Marble-rnd/berth.git",
		"https://x-access-token:SECRET@github.com/Marble-rnd/berth.git", // credentials are dropped
		"https://user:pw@github.com/Marble-rnd/berth",
		"  https://GitHub.com/Marble-rnd/berth.git \n",
	} {
		got, ok := NormalizeGitHub(in)
		if !ok || got != want {
			t.Errorf("%q -> %q, %v; want %q", in, got, ok, want)
		}
		if strings.Contains(got, "SECRET") || strings.Contains(got, "pw") || strings.Contains(got, "@") {
			t.Errorf("credentials leaked into %q", got)
		}
	}
	for _, in := range []string{
		"", "   ", "/srv/git/berth.git", "file:///srv/berth.git", "https://gitlab.com/o/r.git", "https://github.example.com/o/r.git", "git@gitlab.com:o/r.git",
		"https://gist.github.com/o/r", "https://github.com/onlyowner", "https://github.com/o/r/extra", "ssh://git@github.com:2222/o/r.git", "http://github.com/o/r.git",
		"https://github.com/o/..", "https://github.com//r", "https://github.com/-o/r", "git@github.com:o", "github.com/o/r",
	} {
		if got, ok := NormalizeGitHub(in); ok {
			t.Errorf("%q must not be accepted, got %q", in, got)
		}
	}
}

func TestAnalyzeCleanTreeAtAPushedCommit(t *testing.T) {
	f := newFixture(t, "git@github.com:o/r.git")
	r, err := Analyze(context.Background(), f.top)
	if err != nil {
		t.Fatal(err)
	}
	head := run(t, f.top, "rev-parse", "HEAD")
	if r.Base != head || r.Head != head || r.Ahead != 0 || r.Branch != "main" || r.Remote != "origin" || r.URL != "https://github.com/o/r.git" || r.BaseRef != "origin/main" {
		t.Fatalf("%+v", r)
	}
}

func TestAnalyzeUnpushedCommitsKeepTheBaseAtTheRemote(t *testing.T) {
	f := newFixture(t, "https://github.com/o/r.git")
	pushed := run(t, f.top, "rev-parse", "HEAD")
	write(t, f.top, "new.txt", "x\n")
	run(t, f.top, "add", "-A")
	run(t, f.top, "commit", "-q", "-m", "mine 1")
	write(t, f.top, "new2.txt", "y\n")
	run(t, f.top, "add", "-A")
	run(t, f.top, "commit", "-q", "-m", "mine 2")
	r, err := Analyze(context.Background(), f.top)
	if err != nil {
		t.Fatal(err)
	}
	if r.Base != pushed || r.Ahead != 2 {
		t.Fatalf("base %s ahead %d, want %s 2", r.Base, r.Ahead, pushed)
	}
}

func TestAnalyzeFeatureBranchNotOnTheRemoteUsesTheMergeBase(t *testing.T) {
	f := newFixture(t, "https://github.com/o/r.git")
	pushed := run(t, f.top, "rev-parse", "HEAD")
	run(t, f.top, "switch", "-q", "-c", "feature/x")
	write(t, f.top, "x.txt", "x\n")
	run(t, f.top, "add", "-A")
	run(t, f.top, "commit", "-q", "-m", "feature")
	r, err := Analyze(context.Background(), f.top)
	if err != nil {
		t.Fatal(err)
	}
	if r.Base != pushed || r.Ahead != 1 || r.Branch != "feature/x" || r.BaseRef != "origin/main" {
		t.Fatalf("%+v", r)
	}
}

func TestAnalyzeDetachedHead(t *testing.T) {
	f := newFixture(t, "https://github.com/o/r.git")
	pushed := run(t, f.top, "rev-parse", "HEAD")
	run(t, f.top, "checkout", "-q", "--detach")
	write(t, f.top, "d.txt", "x\n")
	run(t, f.top, "add", "-A")
	run(t, f.top, "commit", "-q", "-m", "detached work")
	r, err := Analyze(context.Background(), f.top)
	if err != nil {
		t.Fatal(err)
	}
	if r.Branch != "" || r.Base != pushed || r.Ahead != 1 {
		t.Fatalf("%+v", r)
	}
}

func TestAnalyzePicksTheClosestBase(t *testing.T) {
	f := newFixture(t, "https://github.com/o/r.git")
	// the remote's main moves on and our branch is rebuilt on a newer remote branch "release": the nearer of the two merge bases wins
	run(t, f.top, "switch", "-q", "-c", "work")
	write(t, f.top, "w1.txt", "1\n")
	run(t, f.top, "add", "-A")
	run(t, f.top, "commit", "-q", "-m", "w1")
	near := run(t, f.top, "rev-parse", "HEAD")
	// pretend the remote has this commit on a branch named master (a candidate), after main
	run(t, f.top, "update-ref", "refs/remotes/origin/master", near)
	write(t, f.top, "w2.txt", "2\n")
	run(t, f.top, "add", "-A")
	run(t, f.top, "commit", "-q", "-m", "w2")
	r, err := Analyze(context.Background(), f.top)
	if err != nil {
		t.Fatal(err)
	}
	if r.Base != near || r.Ahead != 1 || r.BaseRef != "origin/master" {
		t.Fatalf("%+v, want base %s from origin/master", r, near)
	}
}

func skipReason(t *testing.T, err error) string {
	t.Helper()
	var s *Skip
	if err == nil {
		t.Fatal("expected a skip")
	}
	if !asSkip(err, &s) {
		t.Fatalf("not a Skip: %v", err)
	}
	return s.Reason
}

func asSkip(err error, out **Skip) bool {
	s, ok := err.(*Skip)
	if ok {
		*out = s
	}
	return ok
}

func TestAnalyzeFallbacks(t *testing.T) {
	ctx := context.Background()
	t.Run("not a repository", func(t *testing.T) {
		need(t)
		_, err := Analyze(ctx, t.TempDir())
		if !strings.Contains(skipReason(t, err), "not a git repository") {
			t.Fatal(err)
		}
	})
	t.Run("no remote", func(t *testing.T) {
		f := newFixture(t, "")
		run(t, f.top, "remote", "remove", "origin")
		if r := skipReason(t, errOf(Analyze(ctx, f.top))); !strings.Contains(r, "no remote") {
			t.Fatal(r)
		}
	})
	t.Run("not github", func(t *testing.T) {
		f := newFixture(t, "https://gitlab.com/o/r.git")
		if r := skipReason(t, errOf(Analyze(ctx, f.top))); !strings.Contains(r, "not on GitHub") {
			t.Fatal(r)
		}
	})
	t.Run("a local path remote is not github", func(t *testing.T) {
		f := newFixture(t, "")
		if r := skipReason(t, errOf(Analyze(ctx, f.top))); !strings.Contains(r, "not on GitHub") {
			t.Fatal(r)
		}
	})
	t.Run("subfolder of a repository", func(t *testing.T) {
		f := newFixture(t, "https://github.com/o/r.git")
		if r := skipReason(t, errOf(Analyze(ctx, filepath.Join(f.top, "src")))); !strings.Contains(r, "top level") {
			t.Fatal(r)
		}
	})
	t.Run("submodules", func(t *testing.T) {
		f := newFixture(t, "https://github.com/o/r.git")
		write(t, f.top, ".gitmodules", "[submodule \"x\"]\n\tpath = x\n\turl = https://github.com/o/x.git\n")
		if r := skipReason(t, errOf(Analyze(ctx, f.top))); !strings.Contains(r, "submodules") {
			t.Fatal(r)
		}
	})
	t.Run("lfs", func(t *testing.T) {
		f := newFixture(t, "https://github.com/o/r.git")
		write(t, f.top, ".gitattributes", "*.bin filter=lfs diff=lfs merge=lfs -text\n")
		run(t, f.top, "add", ".gitattributes")
		if r := skipReason(t, errOf(Analyze(ctx, f.top))); !strings.Contains(r, "LFS") {
			t.Fatal(r)
		}
	})
	t.Run("no remote-tracking branches", func(t *testing.T) {
		f := newFixture(t, "https://github.com/o/r.git")
		for _, ref := range strings.Fields(run(t, f.top, "for-each-ref", "--format=%(refname)", "refs/remotes")) {
			run(t, f.top, "update-ref", "-d", ref)
		}
		if r := skipReason(t, errOf(Analyze(ctx, f.top))); !strings.Contains(r, "git fetch") {
			t.Fatal(r)
		}
	})
	t.Run("no commits", func(t *testing.T) {
		need(t)
		d := t.TempDir()
		run(t, d, "init", "-q")
		if r := skipReason(t, errOf(Analyze(ctx, d))); !strings.Contains(r, "no commits") {
			t.Fatal(r)
		}
	})
}

func errOf(_ *Repo, err error) error { return err }

func TestAnalyzeWorksInALinkedWorktree(t *testing.T) {
	f := newFixture(t, "https://github.com/o/r.git")
	wt := filepath.Join(t.TempDir(), "wt")
	run(t, f.top, "worktree", "add", "-q", "-b", "other", wt)
	r, err := Analyze(context.Background(), wt)
	if err != nil {
		t.Fatal(err)
	}
	if r.Top != realPath(wt) || r.Branch != "other" || r.Ahead != 0 {
		t.Fatalf("%+v", r)
	}
}

func TestComputeDelta(t *testing.T) {
	f := newFixture(t, "https://github.com/o/r.git")
	base := run(t, f.top, "rev-parse", "HEAD")

	write(t, f.top, "src/a.txt", "changed\n")                            // modified, unstaged
	write(t, f.top, "src/b.txt", "changed too\n")                        // modified, staged
	run(t, f.top, "add", "src/b.txt")                                    //
	write(t, f.top, "untracked.txt", "u\n")                              // untracked
	write(t, f.top, "weird name with spaces.txt", "s\n")                 // odd names
	write(t, f.top, "naïve/ünï.txt", "u\n")                              //
	write(t, f.top, "line\nbreak.txt", "n\n")                            //
	write(t, f.top, "staged-new.txt", "n\n")                             // added to the index only
	run(t, f.top, "add", "staged-new.txt")                               //
	if err := os.Remove(filepath.Join(f.top, "src/c.txt")); err != nil { // deleted
		t.Fatal(err)
	}
	run(t, f.top, "mv", "README.md", "README.rst") // renamed: a delete and an add
	write(t, f.top, "committed.txt", "c\n")        // committed after the base
	run(t, f.top, "add", "committed.txt")
	run(t, f.top, "commit", "-q", "-m", "after base")
	write(t, f.top, "ignored.log", "log\n") // ignored by .gitignore and not wanted
	write(t, f.top, ".gitignore", "*.log\n")
	write(t, f.top, "kept.log", "k\n") // ignored by git, brought back by .berthignore

	all := run(t, f.top, "ls-files", "-z", "--cached", "--others", "--exclude-standard")
	var want []string
	for _, p := range strings.Split(all, "\x00") {
		if p != "" && p != "src/b.txt" {
			want = append(want, p)
		}
	}
	// src/b.txt is tracked and present but "excluded by .berthignore": it must be Hidden. kept.log is re-included.
	want = append(want, "kept.log")

	d, err := ComputeDelta(context.Background(), f.top, base, want, []string{"kept.log"})
	if err != nil {
		t.Fatal(err)
	}
	wantSend := []string{".gitignore", "committed.txt", "kept.log", "line\nbreak.txt", "naïve/ünï.txt", "README.rst", "src/a.txt", "staged-new.txt", "untracked.txt", "weird name with spaces.txt"}
	if !sameSet(d.Send, wantSend) {
		t.Errorf("send = %q\nwant   %q", d.Send, wantSend)
	}
	if !reflect.DeepEqual(d.Gone, []string{"README.md", "src/c.txt"}) {
		t.Errorf("gone = %q", d.Gone)
	}
	if !reflect.DeepEqual(d.Hidden, []string{"src/b.txt"}) {
		t.Errorf("hidden = %q", d.Hidden)
	}
}

func sameSet(a, b []string) bool {
	x, y := append([]string(nil), a...), append([]string(nil), b...)
	sortStrings(x)
	sortStrings(y)
	return reflect.DeepEqual(x, y)
}

func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}

func TestComputeDeltaOfACleanTreeIsEmpty(t *testing.T) {
	f := newFixture(t, "https://github.com/o/r.git")
	base := run(t, f.top, "rev-parse", "HEAD")
	all := run(t, f.top, "ls-files", "-z")
	var want []string
	for _, p := range strings.Split(all, "\x00") {
		if p != "" {
			want = append(want, p)
		}
	}
	d, err := ComputeDelta(context.Background(), f.top, base, want, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Send)+len(d.Gone)+len(d.Hidden) != 0 {
		t.Fatalf("a clean tree at the base sends nothing: %+v", d)
	}
}

func TestBundleCarriesTheUnpushedCommits(t *testing.T) {
	f := newFixture(t, "https://github.com/o/r.git")
	base := run(t, f.top, "rev-parse", "HEAD")
	write(t, f.top, "m1.txt", "1\n")
	run(t, f.top, "add", "-A")
	run(t, f.top, "commit", "-q", "-m", "m1")
	write(t, f.top, "m2.txt", "2\n")
	run(t, f.top, "add", "-A")
	run(t, f.top, "commit", "-q", "-m", "m2")
	head := run(t, f.top, "rev-parse", "HEAD")
	b, err := Bundle(context.Background(), f.top, base, head, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	// a receiver that has only the base can take it
	recv := filepath.Join(t.TempDir(), "recv")
	run(t, filepath.Dir(recv), "clone", "-q", "--no-checkout", f.bare, recv)
	bf := filepath.Join(t.TempDir(), "x.bundle")
	if err := os.WriteFile(bf, b, 0o644); err != nil {
		t.Fatal(err)
	}
	run(t, recv, "checkout", "-q", "--detach", base)
	run(t, recv, "fetch", "-q", bf, "HEAD:refs/berth/head")
	if got := run(t, recv, "rev-parse", "refs/berth/head"); got != head {
		t.Fatalf("fetched %s, want %s", got, head)
	}
	if _, err := Bundle(context.Background(), f.top, base, head, 64); err != ErrBundleTooBig {
		t.Fatalf("a bundle over the limit must say so, got %v", err)
	}
}

func TestShallowCloneAtAPushedCommitWorks(t *testing.T) {
	need(t)
	f := newFixture(t, "")
	root := t.TempDir()
	sh := filepath.Join(root, "shallow")
	run(t, root, "clone", "-q", "--depth", "1", "file://"+f.bare, sh)
	run(t, sh, "remote", "set-url", "origin", "https://github.com/o/r.git")
	r, err := Analyze(context.Background(), realPath(sh))
	if err != nil {
		t.Fatal(err)
	}
	if !r.Shallow || r.Ahead != 0 || r.Base != r.Head {
		t.Fatalf("%+v", r)
	}
}

func TestShallowCloneWithUnpushedCommits(t *testing.T) {
	need(t)
	f := newFixture(t, "")
	root := t.TempDir()
	sh := filepath.Join(root, "shallow")
	run(t, root, "clone", "-q", "--depth", "1", "file://"+f.bare, sh)
	run(t, sh, "remote", "set-url", "origin", "https://github.com/o/r.git")
	pushed := run(t, sh, "rev-parse", "HEAD")
	write(t, sh, "mine.txt", "m\n")
	run(t, sh, "add", "-A")
	run(t, sh, "commit", "-q", "-m", "mine")
	r, err := Analyze(context.Background(), realPath(sh))
	if err != nil {
		t.Fatal(err)
	}
	if r.Base != pushed || r.Ahead != 1 || !r.Shallow {
		t.Fatalf("%+v", r)
	}
	// whether git can bundle from a shallow clone depends on its version: the caller falls back to sending files when it cannot
	if b, err := Bundle(context.Background(), r.Top, r.Base, r.Head, 1<<20); err == nil && len(b) == 0 {
		t.Fatal("an empty bundle without an error")
	}
}

func TestInScopeAndScopedDelta(t *testing.T) {
	if !InScope(nil, "anything/at/all") {
		t.Error("an empty scope is the whole repository")
	}
	scope := []string{"apps/api", "libs/shared/", "package.json"}
	for p, want := range map[string]bool{
		"apps/api/main.go": true, "apps/api": true, "libs/shared/x/y.ts": true, "package.json": true,
		"apps/apix/main.go": false, "apps/web/a.ts": false, "libs/other/z": false, "package.json.bak": false,
	} {
		if got := InScope(scope, p); got != want {
			t.Errorf("InScope(%q) = %v, want %v", p, got, want)
		}
	}
	f := newFixture(t, "https://github.com/o/r.git")
	base := run(t, f.top, "rev-parse", "HEAD")
	write(t, f.top, "src/a.txt", "changed\n")
	write(t, f.top, "README.md", "outside the scope\n")
	if err := os.Remove(filepath.Join(f.top, "src/c.txt")); err != nil {
		t.Fatal(err)
	}
	var want []string
	for _, p := range strings.Split(run(t, f.top, "ls-files", "-z", "--cached", "--others", "--exclude-standard"), "\x00") {
		if p != "" {
			want = append(want, p)
		}
	}
	d, err := ComputeDeltaScoped(context.Background(), f.top, base, want, nil, []string{"src"})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(d.Send, []string{"src/a.txt"}) || !reflect.DeepEqual(d.Gone, []string{"src/c.txt"}) || len(d.Hidden) != 0 {
		t.Errorf("only src is looked at: %+v", d)
	}
}
