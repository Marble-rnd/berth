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

func TestUnpackNeverTouchesWhatSymlinksPointAt(t *testing.T) {
	// the attacks the extraction must survive: a symlink planted first, then an entry that goes through it
	chmodVictim := func(t *testing.T) (string, os.FileMode) {
		outside := t.TempDir()
		os.Chmod(outside, 0o755)
		st, _ := os.Stat(outside)
		return outside, st.Mode().Perm()
	}
	t.Run("a directory entry over a symlink does not chmod the target", func(t *testing.T) {
		outside, before := chmodVictim(t)
		err := Unpack(archive(t,
			tar.Header{Name: "evil", Typeflag: tar.TypeSymlink, Linkname: outside, Mode: 0o777},
			tar.Header{Name: "evil/", Typeflag: tar.TypeDir, Mode: 0o777},
		), t.TempDir())
		if err == nil {
			t.Log("(accepted; the outside directory must still be untouched)")
		}
		if st, _ := os.Stat(outside); st.Mode().Perm() != before {
			t.Fatalf("the directory outside was chmod'ed: %v -> %v", before, st.Mode().Perm())
		}
	})
	t.Run("a hard link through an escaping symlink is refused", func(t *testing.T) {
		outside := t.TempDir()
		secret := filepath.Join(outside, "secret.txt")
		write(t, secret, "do not read", 0o600)
		dst := t.TempDir()
		err := Unpack(archive(t,
			tar.Header{Name: "evil", Typeflag: tar.TypeSymlink, Linkname: outside, Mode: 0o777},
			tar.Header{Name: "stolen", Typeflag: tar.TypeLink, Linkname: "evil/secret.txt", Mode: 0o644},
		), dst)
		if err == nil {
			t.Fatal("a hard link that leads out of the destination must be refused")
		}
		if _, statErr := os.Lstat(filepath.Join(dst, "stolen")); statErr == nil {
			t.Fatal("the hard link was created")
		}
	})
	t.Run("a symlink may exist, but nothing is written through it", func(t *testing.T) {
		outside := t.TempDir()
		dst := t.TempDir()
		err := Unpack(archive(t,
			tar.Header{Name: "link", Typeflag: tar.TypeSymlink, Linkname: outside, Mode: 0o777},
			tar.Header{Name: "link/file.txt", Typeflag: tar.TypeReg, Mode: 0o644},
		), dst)
		if err == nil {
			t.Fatal("writing through the symlink must be refused")
		}
		if entries, _ := os.ReadDir(outside); len(entries) != 0 {
			t.Fatalf("something was written outside: %v", entries)
		}
		if l, err := os.Readlink(filepath.Join(dst, "link")); err != nil || l != outside {
			t.Fatalf("the symlink itself is a legal entry: %q %v", l, err)
		}
	})
	t.Run("an inner hard link works", func(t *testing.T) {
		dst := t.TempDir()
		var buf bytes.Buffer
		tw := tar.NewWriter(&buf)
		tw.WriteHeader(&tar.Header{Name: "a.txt", Typeflag: tar.TypeReg, Mode: 0o644, Size: 3})
		tw.Write([]byte("abc"))
		tw.WriteHeader(&tar.Header{Name: "b.txt", Typeflag: tar.TypeLink, Linkname: "a.txt", Mode: 0o644})
		tw.Close()
		if err := Unpack(&buf, dst); err != nil {
			t.Fatal(err)
		}
		if b, _ := os.ReadFile(filepath.Join(dst, "b.txt")); string(b) != "abc" {
			t.Fatalf("hard link content %q", b)
		}
	})
}

func TestPackContentsHasNoTopLevelName(t *testing.T) {
	src := filepath.Join(t.TempDir(), "proj")
	write(t, filepath.Join(src, "a.txt"), "a", 0o644)
	write(t, filepath.Join(src, "sub", "b.txt"), "b", 0o644)
	write(t, filepath.Join(src, "projects", "big.bin"), "excluded", 0o644)
	var buf bytes.Buffer
	if err := PackContents(&buf, src, []string{"projects"}); err != nil {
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
	if got != "a.txt sub/ sub/b.txt" {
		t.Fatalf("entries %q: names are relative to the folder, the folder itself and the excluded part are absent", got)
	}
}

func TestMeasureCountsWhatWouldBeSentAndWhereItIs(t *testing.T) {
	src := t.TempDir()
	write(t, filepath.Join(src, "a.txt"), "12345", 0o644)
	write(t, filepath.Join(src, "sub", "b.txt"), "1234567", 0o644)
	write(t, filepath.Join(src, "sub", "deep", "c.txt"), "123", 0o644)
	write(t, filepath.Join(src, "projects", "big.bin"), strings.Repeat("x", 1000), 0o644)
	write(t, filepath.Join(src, "sub", "node_modules", "d.js"), strings.Repeat("x", 500), 0o644)
	if err := os.Symlink("a.txt", filepath.Join(src, "link")); err != nil {
		t.Fatal(err)
	}
	m, err := Measure(src, []string{"projects", "node_modules"})
	if err != nil {
		t.Fatal(err)
	}
	if m.Bytes != 15 || m.Files != 3 {
		t.Fatalf("bytes %d files %d: the excluded parts and the symlink count for nothing", m.Bytes, m.Files)
	}
	if m.Top["sub"] != 10 || m.Top["a.txt"] != 5 || len(m.Top) != 2 {
		t.Fatalf("top %v", m.Top)
	}
	// the same exclusion rules as the pack: what Measure counts is what Pack sends
	var buf bytes.Buffer
	if err := PackContents(&buf, src, []string{"projects", "node_modules"}); err != nil {
		t.Fatal(err)
	}
	var sent int64
	tr := tar.NewReader(&buf)
	for {
		h, err := tr.Next()
		if err != nil {
			break
		}
		if h.Typeflag == tar.TypeReg {
			sent += h.Size
		}
	}
	if sent != m.Bytes {
		t.Fatalf("pack sends %d bytes, measure says %d", sent, m.Bytes)
	}
}
