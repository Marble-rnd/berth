package tarx

import (
	"archive/tar"
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func write(t *testing.T, p, content string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}

func TestRoundTripKeepsContentModeSymlinkAndSpaces(t *testing.T) {
	src := filepath.Join(t.TempDir(), "src")
	write(t, filepath.Join(src, "a.txt"), "hello", 0o750)
	write(t, filepath.Join(src, "sub dir", "b.txt"), "nested", 0o644)
	if err := os.Symlink("a.txt", filepath.Join(src, "link")); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := Pack(&buf, src, nil); err != nil {
		t.Fatal(err)
	}
	dst := t.TempDir()
	if err := Unpack(&buf, dst); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(dst, "src", "sub dir", "b.txt"))
	if string(b) != "nested" {
		t.Fatalf("content %q", b)
	}
	if st, _ := os.Stat(filepath.Join(dst, "src", "a.txt")); st.Mode().Perm() != 0o750 {
		t.Fatalf("mode %v", st.Mode())
	}
	if l, err := os.Readlink(filepath.Join(dst, "src", "link")); err != nil || l != "a.txt" {
		t.Fatalf("symlink %q %v", l, err)
	}
}

func TestExcludeLikeTar(t *testing.T) {
	src := filepath.Join(t.TempDir(), "repo")
	write(t, filepath.Join(src, "a.txt"), "x", 0o644)
	write(t, filepath.Join(src, ".git", "HEAD"), "junk", 0o644)
	write(t, filepath.Join(src, "pkg", "node_modules", "m.js"), "m", 0o644)
	write(t, filepath.Join(src, "pkg", "keep.js"), "k", 0o644)
	write(t, filepath.Join(src, "debug.log"), "l", 0o644)
	var buf bytes.Buffer
	if err := Pack(&buf, src, []string{".git", "node_modules", "*.log"}); err != nil {
		t.Fatal(err)
	}
	var names []string
	tr := tar.NewReader(&buf)
	for {
		h, err := tr.Next()
		if err != nil {
			break
		}
		names = append(names, h.Name)
	}
	got := strings.Join(names, " ")
	for _, bad := range []string{".git", "node_modules", "debug.log"} {
		if strings.Contains(got, bad) {
			t.Errorf("%s must be excluded: %s", bad, got)
		}
	}
	for _, good := range []string{"repo/a.txt", "repo/pkg/keep.js"} {
		if !strings.Contains(got, good) {
			t.Errorf("%s missing: %s", good, got)
		}
	}
}

func archive(t *testing.T, entries ...tar.Header) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, h := range entries {
		h := h
		h.Size = int64(len("x"))
		if h.Typeflag != tar.TypeReg {
			h.Size = 0
		}
		if err := tw.WriteHeader(&h); err != nil {
			t.Fatal(err)
		}
		if h.Typeflag == tar.TypeReg {
			tw.Write([]byte("x"))
		}
	}
	tw.Close()
	return &buf
}

func TestUnpackRefusesHostileArchives(t *testing.T) {
	for _, name := range []string{"../escape.txt", "/etc/passwd", "a/../../escape.txt"} {
		dst := t.TempDir()
		err := Unpack(archive(t, tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0o644}), dst)
		if err == nil {
			t.Errorf("entry %q must be refused", name)
		}
	}
	// a symlink that points out of the destination, then a file written through it
	dst := t.TempDir()
	outside := t.TempDir()
	err := Unpack(archive(t,
		tar.Header{Name: "evil", Typeflag: tar.TypeSymlink, Linkname: outside, Mode: 0o777},
		tar.Header{Name: "evil/owned.txt", Typeflag: tar.TypeReg, Mode: 0o644},
	), dst)
	if err == nil {
		t.Fatal("writing through an escaping symlink must be refused")
	}
	if _, statErr := os.Stat(filepath.Join(outside, "owned.txt")); statErr == nil {
		t.Fatal("a file was written outside the destination")
	}
}

func TestPackSingleFile(t *testing.T) {
	f := filepath.Join(t.TempDir(), "single.txt")
	write(t, f, "one", 0o600)
	var buf bytes.Buffer
	if err := Pack(&buf, f, nil); err != nil {
		t.Fatal(err)
	}
	dst := t.TempDir()
	if err := Unpack(&buf, dst); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dst, "single.txt")); string(b) != "one" {
		t.Fatal("single file")
	}
}

func TestTimestampsKeepTheirFractionalSeconds(t *testing.T) {
	f := filepath.Join(t.TempDir(), "t.txt")
	write(t, f, "x", 0o644)
	// a fraction of .75 would be rounded up to the next second by the default tar format
	mt := time.Date(2026, 12, 17, 12, 0, 0, 750_000_000, time.UTC)
	if err := os.Chtimes(f, mt, mt); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := Pack(&buf, f, nil); err != nil {
		t.Fatal(err)
	}
	dst := t.TempDir()
	if err := Unpack(&buf, dst); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(filepath.Join(dst, "t.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if !st.ModTime().Equal(mt) {
		t.Fatalf("mtime %v, want %v: a copy must not look changed", st.ModTime(), mt)
	}
}
