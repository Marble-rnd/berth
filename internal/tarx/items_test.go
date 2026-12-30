package tarx

import (
	"archive/tar"
	"bytes"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

func put(t *testing.T, p, s string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(s), 0o640); err != nil {
		t.Fatal(err)
	}
}

func names(t *testing.T, items []Item) (map[string]string, map[string]int64) {
	t.Helper()
	var b bytes.Buffer
	if err := PackItems(&b, items); err != nil {
		t.Fatal(err)
	}
	files, modes := map[string]string{}, map[string]int64{}
	tr := tar.NewReader(&b)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return files, modes
		}
		if err != nil {
			t.Fatal(err)
		}
		if h.Typeflag == tar.TypeReg {
			c, _ := io.ReadAll(tr)
			files[h.Name], modes[h.Name] = string(c), h.Mode
		}
	}
}

func TestPackItemsDirFileDataReplaceAndFiles(t *testing.T) {
	d := t.TempDir()
	put(t, filepath.Join(d, "dir", "a.txt"), "A")
	put(t, filepath.Join(d, "dir", "sub", "b.json"), "old")
	put(t, filepath.Join(d, "dir", "skip", "c"), "C")
	put(t, filepath.Join(d, "one.txt"), "ONE")
	put(t, filepath.Join(d, "repo", "tracked.go"), "T")
	put(t, filepath.Join(d, "repo", "ignored.log"), "I")

	got, modes := names(t, []Item{
		{Name: "top", Src: filepath.Join(d, "dir"), Exclude: []string{"skip"}, Replace: map[string][]byte{"sub/b.json": []byte("new content")}},
		{Name: "single/one.txt", Src: filepath.Join(d, "one.txt")},
		{Name: "made/token", Data: []byte("secret"), Mode: 0o600},
		{Name: "code", Src: filepath.Join(d, "repo"), Files: []string{"tracked.go", "gone.go", "../escape"}},
		{Name: "", Src: filepath.Join(d, "dir"), Exclude: []string{"skip", "sub"}}, // contents at the top
	})
	want := map[string]string{
		"top/a.txt": "A", "top/sub/b.json": "new content", "single/one.txt": "ONE", "made/token": "secret", "code/tracked.go": "T", "a.txt": "A",
	}
	if len(got) != len(want) {
		t.Fatalf("got %v", got)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %q, want %q", k, got[k], v)
		}
	}
	if modes["made/token"] != 0o600 {
		t.Errorf("mode of made file = %o", modes["made/token"])
	}
	if _, ok := got["top/skip/c"]; ok {
		t.Error("excluded folder was sent")
	}
	m, err := MeasureItems([]Item{{Name: "made/token", Data: []byte("secret")}, {Name: "top", Src: filepath.Join(d, "dir"), Exclude: []string{"skip"}, Replace: map[string][]byte{"sub/b.json": []byte("new content")}}})
	if err != nil || m.Bytes != int64(len("secret")+1+len("new content")) || m.Files != 3 {
		t.Fatalf("measure: %+v %v", m, err)
	}
}

func TestPackItemsRefusesNamesThatClimb(t *testing.T) {
	var b bytes.Buffer
	if err := PackItems(&b, []Item{{Name: "../x", Data: []byte("x")}}); err == nil {
		t.Fatal("a name that climbs out must be refused")
	}
}

func TestProjectFilesHonoursGitignore(t *testing.T) {
	d := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		if out, err := runIn(d, "git", args...); err != nil {
			t.Skipf("git not usable: %v %s", err, out)
		}
	}
	run("init", "-q")
	put(t, filepath.Join(d, ".gitignore"), "node_modules/\n*.log\n")
	put(t, filepath.Join(d, "src", "main.go"), "m")
	put(t, filepath.Join(d, "node_modules", "x", "i.js"), "i")
	put(t, filepath.Join(d, "debug.log"), "l")
	put(t, filepath.Join(d, "new.txt"), "untracked but not ignored")
	sel, err := ProjectFiles(d)
	if err != nil || !sel.OK() || !sel.Git || sel.Berth {
		t.Fatalf("%+v err=%v", sel, err)
	}
	files := append([]string(nil), sel.Files...)
	sort.Strings(files)
	if strings.Join(files, ",") != ".gitignore,new.txt,src/main.go" {
		t.Fatalf("files = %v", files)
	}
	sel, err = ProjectFiles(t.TempDir())
	if sel.OK() || err != nil {
		t.Fatalf("a folder outside git and with no .berthignore is not a selection: %+v err=%v", sel, err)
	}
}
