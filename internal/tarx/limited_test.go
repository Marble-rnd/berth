package tarx

import (
	"archive/tar"
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type ent struct {
	name, body, link string
	typ              byte
}

func mk(t *testing.T, ents ...ent) *bytes.Reader {
	t.Helper()
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	for _, e := range ents {
		typ := e.typ
		if typ == 0 {
			typ = tar.TypeReg
		}
		h := &tar.Header{Name: e.name, Typeflag: typ, Mode: 0o4777, Linkname: e.link}
		if typ == tar.TypeReg {
			h.Size = int64(len(e.body))
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if typ == tar.TypeReg {
			tw.Write([]byte(e.body))
		}
	}
	tw.Close()
	return bytes.NewReader(b.Bytes())
}

func tree(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			rel, _ := filepath.Rel(dir, p)
			out = append(out, rel)
		}
		return nil
	})
	return out
}

func TestUnpackLimitedWritesOnlyRegularAllowedFilesInside(t *testing.T) {
	base := t.TempDir()
	dir := filepath.Join(base, "in")
	outside := filepath.Join(base, "outside")
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	allow := func(n string) bool { return strings.HasSuffix(n, ".jsonl") || strings.HasPrefix(n, "memory/") }
	skipped, err := UnpackLimited(mk(t,
		ent{name: "good.jsonl", body: "ok"},
		ent{name: "./dot-slash.jsonl", body: "ok2"},
		ent{name: "memory/", typ: tar.TypeDir},
		ent{name: "memory/note.md", body: "m"},
		ent{name: "../escape.jsonl", body: "no"},
		ent{name: "a/../../escape2.jsonl", body: "no"},
		ent{name: "/abs.jsonl", body: "no"},
		ent{name: "memory/../../escape3.jsonl", body: "no"},
		ent{name: "link.jsonl", typ: tar.TypeSymlink, link: outside},
		ent{name: "hard.jsonl", typ: tar.TypeLink, link: "good.jsonl"},
		ent{name: "dev.jsonl", typ: tar.TypeChar},
		ent{name: "fifo.jsonl", typ: tar.TypeFifo},
		ent{name: "notes.txt", body: "not allowed"},
		ent{name: "new\nline.jsonl", body: "no"},
		ent{name: "good.jsonl", body: "second copy"}, // a name that already exists in the archive
	), dir, Limits{Allow: allow})
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Join(tree(t, dir), ",")
	if got != "dot-slash.jsonl,good.jsonl,memory/note.md" {
		t.Fatalf("extracted %s", got)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "good.jsonl")); string(b) != "ok" {
		t.Errorf("a repeated name must not overwrite the first: %q", b)
	}
	if ents, _ := os.ReadDir(outside); len(ents) != 0 {
		t.Errorf("something was written outside: %v", ents)
	}
	if _, err := os.Stat(filepath.Join(base, "escape.jsonl")); err == nil {
		t.Error("a ../ entry escaped")
	}
	if len(skipped) < 9 {
		t.Errorf("hostile entries must be counted as skipped: %v", skipped)
	}
	// private modes, whatever the archive asked for (setuid bits included)
	if fi, err := os.Stat(filepath.Join(dir, "good.jsonl")); err != nil || fi.Mode() != 0o600 {
		t.Errorf("file mode: %v %v", fi.Mode(), err)
	}
	if fi, err := os.Stat(filepath.Join(dir, "memory")); err != nil || fi.Mode().Perm() != 0o700 {
		t.Errorf("folder mode: %v %v", fi.Mode(), err)
	}
}

func TestUnpackLimitedWillNotWriteThroughALinkInTheDestination(t *testing.T) {
	base := t.TempDir()
	dir := filepath.Join(base, "in")
	outside := filepath.Join(base, "outside")
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "memory")); err != nil {
		t.Skip("no symlinks")
	}
	skipped, err := UnpackLimited(mk(t, ent{name: "memory/evil.md", body: "x"}, ent{name: "ok.jsonl", body: "y"}), dir, Limits{})
	if err != nil {
		t.Fatal(err)
	}
	if ents, _ := os.ReadDir(outside); len(ents) != 0 {
		t.Fatalf("wrote through a link: %v", ents)
	}
	if len(skipped) != 1 {
		t.Errorf("skipped = %v", skipped)
	}
	if _, err := os.Stat(filepath.Join(dir, "ok.jsonl")); err != nil {
		t.Errorf("the good file must still arrive: %v", err)
	}
}

func TestUnpackLimitedCaps(t *testing.T) {
	_, err := UnpackLimited(mk(t, ent{name: "big.jsonl", body: strings.Repeat("x", 100)}), t.TempDir(), Limits{MaxFile: 50})
	if err == nil || !strings.Contains(err.Error(), "limit") {
		t.Errorf("a file over the cap must be an error: %v", err)
	}
	_, err = UnpackLimited(mk(t, ent{name: "a.jsonl", body: strings.Repeat("x", 40)}, ent{name: "b.jsonl", body: strings.Repeat("x", 40)}), t.TempDir(), Limits{MaxTotal: 70})
	if err == nil || !strings.Contains(err.Error(), "more than") {
		t.Errorf("the total cap must be an error: %v", err)
	}
	if _, err := UnpackLimited(mk(t, ent{name: "a.jsonl", body: strings.Repeat("x", 40)}), t.TempDir(), Limits{MaxFile: 50, MaxTotal: 50}); err != nil {
		t.Errorf("under the caps is fine: %v", err)
	}
	// a truncated stream is an error, not a half file taken as whole
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	tw.WriteHeader(&tar.Header{Name: "t.jsonl", Typeflag: tar.TypeReg, Mode: 0o600, Size: 1000})
	tw.Write([]byte("short"))
	if _, err := UnpackLimited(bytes.NewReader(b.Bytes()), t.TempDir(), Limits{}); err == nil {
		t.Error("a truncated archive must be an error")
	}
}
