package tarx

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// each case is a set of ignore files (path -> content) and the paths asked about: a name ending in "/" is a folder, anything else a file. The matcher must say what
// `git check-ignore` says for every path: that is what "the same syntax and semantics as .gitignore" means.
type ignoreCase struct {
	name  string
	files map[string]string
	paths []string
}

func ic(name, rules string, paths ...string) ignoreCase {
	return ignoreCase{name: name, files: map[string]string{".gitignore": rules}, paths: paths}
}

var ignoreCorpus = []ignoreCase{
	ic("star extension", "*.log\n", "a.log", "sub/b.log", "a.txt", "sub/deeper/c.log"),
	ic("anchored folder", "/build\n", "build/", "build/x.txt", "sub/build/", "sub/build/y.txt"),
	ic("folder only", "build/\n", "build/", "build/x.txt", "sub/build/", "sub/build/z/w.txt", "other.txt"),
	ic("file named like a folder pattern", "build/\n", "build", "src/build"),
	ic("plain name at any depth", "foo\n", "foo", "a/foo", "a/foo/b.txt", "a/foobar", "a/b/foo/"),
	ic("slash in the middle anchors", "a/b\n", "a/b", "x/a/b", "a/b/c", "a/bc"),
	ic("leading slash with path", "/a/b\n", "a/b", "x/a/b", "a/b/c"),
	ic("leading double star", "**/foo\n", "foo", "a/foo", "a/b/foo", "a/foo/x", "a/foobar"),
	ic("trailing double star", "a/**\n", "a/x", "a/b/c", "a/", "b/a/x"),
	ic("middle double star", "a/**/b\n", "a/b", "a/x/b", "a/x/y/b", "a/x/y/c", "ab"),
	ic("negation re-includes a file", "*.log\n!keep.log\n", "keep.log", "x.log", "sub/keep.log", "sub/y.log"),
	ic("cannot re-include inside an excluded folder", "build/\n!build/keep.txt\n", "build/keep.txt", "build/other.txt"),
	ic("re-include under a star", "build/*\n!build/keep.txt\n", "build/keep.txt", "build/other.txt", "build/sub/deep.txt"),
	ic("comment line", "#comment\nfoo\n", "#comment", "foo", "comment"),
	ic("escaped hash", "\\#foo\n", "#foo", "foo"),
	ic("escaped bang", "\\!foo\n", "!foo", "foo"),
	ic("trailing spaces are dropped", "foo   \n", "foo", "foo ", "bar"),
	ic("escaped trailing space", "foo\\ \n", "foo ", "foo"),
	ic("question mark", "?.txt\n", "a.txt", "ab.txt", ".txt", "x/b.txt"),
	ic("class", "[abc].txt\n", "a.txt", "d.txt", "ab.txt"),
	ic("negated class", "[!abc].txt\n", "a.txt", "d.txt", "z.txt"),
	ic("range", "[a-c]*.go\n", "a.go", "bfoo.go", "d.go", "x/cat.go"),
	ic("class in an extension", "*.[oa]\n", "x.o", "x.a", "x.c", "lib/y.o"),
	ic("question mark does not match a slash", "a?b\n", "axb", "a/b", "a-b"),
	ic("everything but one", "/*\n!/foo\n", "foo", "bar", "foo/x.txt", "bar/y.txt"),
	ic("folder with a star pattern", "docs/*.md\n", "docs/a.md", "docs/sub/b.md", "other/docs/a.md"),
	ic("star bang star", "*\n!*/\n!*.go\n", "a.go", "sub/b.go", "sub/c.txt", "c.txt", "sub/deep/d.go"),
	ic("double star between", "foo/**/bar\n", "foo/bar", "foo/a/bar", "foo/a/b/bar", "bar", "foo/a/baz"),
	ic("double star prefix and path", "**/foo/bar\n", "x/foo/bar", "foo/bar", "foo/baz", "a/b/foo/bar"),
	ic("two stars inside a name", "a**b\n", "ab", "axxb", "a/b", "xaxb"),
	ic("escaped star", "\\*literal\n", "*literal", "xliteral"),
	ic("posix class", "[[:digit:]].txt\n", "1.txt", "a.txt", "12.txt"),
	ic("case sensitive", "*.TXT\n", "a.TXT", "a.txt"),
	ic("only blank lines", "\n\n   \n", "a.txt", "b/"),
	ic("deep folder", "node_modules\n", "node_modules/", "a/node_modules/x/y.js", "node_modules.txt"),
	ic("lone negation", "!foo\n", "foo", "bar"),
	ic("last rule wins, folder", "foo/\n!foo/\n", "foo/", "foo/x.txt"),
	ic("last rule wins, order reversed", "!a.txt\na.txt\n", "a.txt", "b.txt"),
	ic("star slash name is anchored", "*/foo\n", "a/foo", "foo", "a/b/foo"),
	ic("nested folder pattern", "foo/bar/\n", "foo/bar/", "foo/bar/x", "foo/baz/", "x/foo/bar/"),
	ic("dotenv family", ".env*\n!.env.example\n", ".env", ".env.local", ".env.example", "x/.env", "x/.env.example"),
	ic("everything under a folder, keep one", "abc/**\n!abc/keep\n", "abc/keep", "abc/other", "abc/sub/x"),
	ic("slash star slash", "/**/foo\n", "foo", "a/foo", "a/b/foo", "a/foobar"),
	ic("crlf", "*.log\r\n!keep.log\r\n", "x.log", "keep.log", "a.txt"),
	ic("unmatched bracket is literal", "[abc\n", "[abc", "a", "abc"),
	ic("star only", "*\n", "a", "b/", "b/c"),
	ic("dir pattern does not hide a same named file", "tmp/\n", "tmp", "x/tmp"),
	{name: "nested ignore files", files: map[string]string{".gitignore": "*.log\n", "sub/.gitignore": "!keep.log\n*.tmp\n", "sub/deep/.gitignore": "keep.log\n"},
		paths: []string{"a.log", "sub/a.log", "sub/keep.log", "sub/x.tmp", "sub/deep/keep.log", "sub/deep/other.log", "x.tmp", "other/keep.log"}},
	{name: "nested anchored pattern", files: map[string]string{"sub/.gitignore": "/only-here\nbuild/\n"}, paths: []string{"only-here", "sub/only-here", "sub/x/only-here", "sub/build/", "sub/y/build/", "build/"}},
}

func TestIgnoreMatcherAgreesWithGit(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	if len(ignoreCorpus) < 40 {
		t.Fatalf("the corpus has %d cases, want at least 40", len(ignoreCorpus))
	}
	for _, tc := range ignoreCorpus {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			run := func(args ...string) []byte {
				c := exec.Command("git", append([]string{"-C", dir, "-c", "core.ignorecase=false"}, args...)...)
				out, err := c.CombinedOutput()
				if err != nil {
					t.Fatalf("git %v: %v\n%s", args, err, out)
				}
				return out
			}
			run("init", "-q")
			run("config", "core.ignorecase", "false")
			run("config", "core.excludesfile", "/dev/null")
			for name, content := range tc.files {
				p := filepath.Join(dir, name)
				os.MkdirAll(filepath.Dir(p), 0o755)
				if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			for _, p := range tc.paths {
				full := filepath.Join(dir, strings.TrimSuffix(p, "/"))
				if strings.HasSuffix(p, "/") {
					os.MkdirAll(full, 0o755)
					continue
				}
				os.MkdirAll(filepath.Dir(full), 0o755)
				if _, err := os.Lstat(full); err != nil {
					os.WriteFile(full, []byte("x"), 0o644)
				}
			}
			cmd := exec.Command("git", "-C", dir, "check-ignore", "--no-index", "-z", "--stdin")
			var asked []string // git is asked about folders without the trailing slash (it looks at the disk); the slash is only this test's marker
			for _, p := range tc.paths {
				asked = append(asked, strings.TrimSuffix(p, "/"))
			}
			cmd.Stdin = strings.NewReader(strings.Join(asked, "\x00") + "\x00")
			var out bytes.Buffer
			cmd.Stdout = &out
			_ = cmd.Run() // exit 1 means "nothing is ignored"
			gitIgnored := map[string]bool{}
			for _, p := range splitNUL(out.Bytes()) {
				gitIgnored[p] = true
			}

			set, err := NewIgnoreSet(dir, dir, ".gitignore")
			if err != nil {
				t.Fatal(err)
			}
			set.LoadFolder("")
			for name := range tc.files {
				if d := filepath.ToSlash(filepath.Dir(name)); d != "." {
					set.LoadFolder(d)
				}
			}
			for _, p := range tc.paths {
				for d := filepath.ToSlash(filepath.Dir(strings.TrimSuffix(p, "/"))); d != "." && d != "/"; d = filepath.ToSlash(filepath.Dir(d)) {
					set.LoadFolder(d)
				}
			}
			var wrong []string
			for _, p := range tc.paths {
				mine := set.Ignored(strings.TrimSuffix(p, "/"), strings.HasSuffix(p, "/"))
				if mine != gitIgnored[strings.TrimSuffix(p, "/")] {
					wrong = append(wrong, p)
				}
			}
			sort.Strings(wrong)
			if len(wrong) > 0 {
				t.Errorf("rules %q: git and berth disagree on %v (git ignores: %v)", tc.files, wrong, sortedKeys(gitIgnored))
			}
		})
	}
}

func sortedKeys(m map[string]bool) []string {
	var k []string
	for s := range m {
		k = append(k, s)
	}
	sort.Strings(k)
	return k
}
