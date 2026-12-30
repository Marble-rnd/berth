package tarx

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
)

func gitRepo(t *testing.T, files map[string]string, track ...string) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for name, body := range files {
		p := filepath.Join(dir, name)
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	run := func(args ...string) {
		t.Helper()
		c := exec.Command("git", append([]string{"-C", dir, "-c", "user.email=t@t", "-c", "user.name=t", "-c", "core.excludesfile=/dev/null"}, args...)...)
		if out, err := c.CombinedOutput(); err != nil {
			t.Skipf("git not usable: %v %s", err, out)
		}
	}
	run("init", "-q")
	if len(track) > 0 {
		run(append([]string{"add", "-f"}, track...)...)
		run("commit", "-q", "-m", "c")
	}
	return dir
}

func sel(t *testing.T, dir string) *FileSet {
	t.Helper()
	s, err := ProjectFiles(dir)
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(s.Files)
	return s
}

func TestBerthignoreExcludesTrackedAndUntrackedFiles(t *testing.T) {
	dir := gitRepo(t, map[string]string{
		".gitignore": "*.log\n", ".berthignore": "docs/\n*.mp4\n# a comment\n",
		"a.go": "a", "docs/guide.md": "g", "docs/img/x.png": "x", "media/clip.mp4": "v", "keep.txt": "k", "debug.log": "l",
	}, ".gitignore", ".berthignore", "a.go", "docs/guide.md", "media/clip.mp4")
	s := sel(t, dir)
	want := []string{".berthignore", ".gitignore", "a.go", "keep.txt"}
	if !reflect.DeepEqual(s.Files, want) || !s.Git || !s.Berth {
		t.Errorf("files %v (git %v, berth %v), want %v", s.Files, s.Git, s.Berth, want)
	}
	if s.Excluded != 3 { // docs/guide.md (tracked), docs/img/x.png (untracked) and media/clip.mp4 (tracked): the files git would send that .berthignore leaves out
		t.Errorf("excluded = %d, want 3", s.Excluded)
	}
	if len(s.Reincluded) != 0 {
		t.Errorf("nothing was brought back: %v", s.Reincluded)
	}
}

func TestBerthignoreBringsBackWhatGitIgnores(t *testing.T) {
	dir := gitRepo(t, map[string]string{
		".gitignore":   ".env*\ndist/\n*.log\nbuild/*\n",
		".berthignore": "!.env.local\n!dist/\n!keep.log\n!build/ok.txt\n",
		"a.go":         "a", ".env": "secret", ".env.local": "local", "dist/app.js": "js", "dist/sub/m.js": "m", "keep.log": "k", "other.log": "o",
		"build/ok.txt": "ok", "build/no.txt": "no",
	}, ".gitignore", ".berthignore", "a.go")
	s := sel(t, dir)
	want := []string{".berthignore", ".env.local", ".gitignore", "a.go", "build/ok.txt", "dist/app.js", "dist/sub/m.js", "keep.log"}
	if !reflect.DeepEqual(s.Files, want) {
		t.Errorf("files %v, want %v", s.Files, want)
	}
	wantRe := []string{".env.local", "build/ok.txt", "dist/app.js", "dist/sub/m.js", "keep.log"}
	if !reflect.DeepEqual(s.Reincluded, wantRe) {
		t.Errorf("reincluded %v, want %v", s.Reincluded, wantRe)
	}
	names, total := s.SecretLooking(5)
	if total != 1 || !reflect.DeepEqual(names, []string{".env.local"}) {
		t.Errorf("secret-looking: %v of %d", names, total)
	}
	if _, total := (&FileSet{Reincluded: []string{"a.pem", "k/id_rsa", "x.key", "creds/credentials.json", ".env", ".env.prod", "ok.txt"}}).SecretLooking(3); total != 6 {
		t.Errorf("secret names: %d of 6", total)
	}
}

func TestBerthignoreWinsInTheSameFolderAndDeeperFilesWin(t *testing.T) {
	dir := gitRepo(t, map[string]string{
		".gitignore":            "*.tmp\nsecret.txt\n",
		".berthignore":          "*.out\n!a.tmp\n",
		"sub/.berthignore":      "!x.out\nb.tmp\n",
		"sub/deep/.berthignore": "x.out\n",
		"a.tmp":                 "1", "b.tmp": "2", "r.out": "3", "secret.txt": "s",
		"sub/a.tmp": "4", "sub/b.tmp": "5", "sub/x.out": "6", "sub/r.out": "7",
		"sub/deep/x.out": "8", "sub/deep/y.out": "9",
	}, ".gitignore", ".berthignore", "sub/.berthignore", "sub/deep/.berthignore")
	s := sel(t, dir)
	want := []string{".berthignore", ".gitignore", "a.tmp", "sub/.berthignore", "sub/a.tmp", "sub/deep/.berthignore", "sub/x.out"}
	// a.tmp: .gitignore ignores *.tmp, .berthignore (same folder, applied after) brings it back; sub/b.tmp: sub's file excludes it; sub/x.out: sub's "!x.out" beats the
	// root "*.out"; sub/deep/x.out: the deeper file excludes it again; b.tmp stays ignored (nothing brings it back); secret.txt stays ignored
	if !reflect.DeepEqual(s.Files, want) {
		t.Errorf("files %v, want %v", s.Files, want)
	}
}

func TestBerthignoreInAnAncestorFolderApplies(t *testing.T) {
	dir := gitRepo(t, map[string]string{
		".berthignore": "*.big\n", "pkg/.berthignore": "pkg-only.txt\n",
		"pkg/a.go": "a", "pkg/x.big": "x", "pkg/pkg-only.txt": "p", "other/y.big": "y", "pkg/inner/z.big": "z", "pkg/inner/ok.go": "ok",
	}, ".berthignore", "pkg/.berthignore", "pkg/a.go", "pkg/x.big", "other/y.big")
	s := sel(t, filepath.Join(dir, "pkg")) // copying a subfolder of the repository: the root's file and its own both count
	want := []string{".berthignore", "a.go", "inner/ok.go"}
	if !reflect.DeepEqual(s.Files, want) || !s.Git || !s.Berth {
		t.Errorf("files %v, want %v", s.Files, want)
	}
}

func TestBerthignoreWorksOutsideGit(t *testing.T) {
	dir := t.TempDir()
	for name, body := range map[string]string{".berthignore": "node_modules/\n*.tmp\n!keep.tmp\n", "a.txt": "a", "node_modules/x/i.js": "i", "b.tmp": "b", "keep.tmp": "k", "sub/c.txt": "c", "sub/node_modules/y.js": "y"} {
		p := filepath.Join(dir, name)
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte(body), 0o644)
	}
	s := sel(t, dir)
	want := []string{".berthignore", "a.txt", "keep.tmp", "sub/c.txt"}
	if !reflect.DeepEqual(s.Files, want) || s.Git || !s.Berth || !s.OK() {
		t.Errorf("files %v git=%v berth=%v, want %v", s.Files, s.Git, s.Berth, want)
	}
	// no git and no .berthignore: not a selection, the caller copies everything
	plain := t.TempDir()
	os.WriteFile(filepath.Join(plain, "a.txt"), []byte("a"), 0o644)
	if p := sel(t, plain); p.OK() {
		t.Errorf("a plain folder is not a selection: %+v", p)
	}
}

func TestBerthignoreEmptyOrCommentsOnlyChangesNothing(t *testing.T) {
	dir := gitRepo(t, map[string]string{".berthignore": "# nothing\n\n   \n", "a.go": "a", "b.go": "b"}, ".berthignore", "a.go")
	s := sel(t, dir)
	if !reflect.DeepEqual(s.Files, []string{".berthignore", "a.go", "b.go"}) || s.Berth || s.Excluded != 0 {
		t.Errorf("%+v", s)
	}
}

// a symlinked checkout path (macOS /var vs /private/var): the same files, not an error
func TestProjectFilesThroughASymlinkedPath(t *testing.T) {
	dir := gitRepo(t, map[string]string{".berthignore": "x.txt\n", "a.go": "a", "x.txt": "x"}, "a.go")
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(dir, link); err != nil {
		t.Skip("no symlinks")
	}
	s := sel(t, link)
	if strings.Join(s.Files, ",") != ".berthignore,a.go" {
		t.Errorf("files %v", s.Files)
	}
}
