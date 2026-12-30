package lease

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Marble-rnd/berth/internal/tarx"
)

// the upload script reads the stream as gzip when it is told ("z") and as plain tar otherwise, in every shell and tar that berth meets (dash, busybox ash)
func TestUploadScriptReadsGzipAndPlain(t *testing.T) {
	eachShell(t, true, func(t *testing.T, r shellRunner) {
		for _, compress := range []bool{true, false} {
			root := tempDir(t)
			src := filepath.Join(root, "src", "proj")
			writeTree(t, src, map[string]string{
				"a.txt":         strings.Repeat("alpha\n", 500),
				"sub/b.json":    `{"k": "v"}`,
				"sub/empty.txt": "",
				"ünï/cødé.txt":  "unicode name",
			})
			home := filepath.Join(root, "home")
			os.MkdirAll(home, 0o755)
			pr := packStream(compress, nil, func(w io.Writer) error { return tarx.PackContents(w, src, nil) })
			dst := filepath.Join(home, "work", "proj") + "/"
			_, se, code := r.run(t, root, home, pr, upScript, dst, "proj", zflag(compress))
			if code != 0 {
				t.Fatalf("%s compress=%v: exit %d: %s", r.name, compress, code, se)
			}
			for name, body := range map[string]string{"a.txt": strings.Repeat("alpha\n", 500), "sub/b.json": `{"k": "v"}`, "sub/empty.txt": "", "ünï/cødé.txt": "unicode name"} {
				if got := readFile(t, filepath.Join(home, "work", "proj", name)); got != body {
					t.Errorf("%s compress=%v: %s = %q", r.name, compress, name, got)
				}
			}
			if strings.Contains(se, "time stamp") {
				t.Errorf("%s: a warning leaked: %s", r.name, se)
			}
		}
	})
}

// the single-folder form (no trailing slash, destination missing) moves the unpacked folder into place: the gzip flag must work there too
func TestUploadScriptGzipMovesAFolderIntoPlace(t *testing.T) {
	eachShell(t, true, func(t *testing.T, r shellRunner) {
		root := tempDir(t)
		writeTree(t, filepath.Join(root, "src", "proj"), map[string]string{"x.txt": "x"})
		home := filepath.Join(root, "home")
		os.MkdirAll(home, 0o755)
		pr := packStream(true, nil, func(w io.Writer) error { return tarx.Pack(w, filepath.Join(root, "src", "proj"), nil) })
		_, se, code := r.run(t, root, home, pr, upScript, filepath.Join(home, "deep", "er", "proj"), "proj", "z")
		if code != 0 || readFile(t, filepath.Join(home, "deep", "er", "proj", "x.txt")) != "x" {
			t.Fatalf("%s: exit %d: %s", r.name, code, se)
		}
	})
}

func TestPackStreamRoundTrip(t *testing.T) {
	dir := tempDir(t)
	writeTree(t, dir, map[string]string{"a/one.txt": strings.Repeat("one ", 5000), "two.json": "{}"})
	os.Symlink("two.json", filepath.Join(dir, "link"))
	os.WriteFile(filepath.Join(dir, "run.sh"), []byte("#!/bin/sh\n"), 0o755)
	for _, compress := range []bool{true, false} {
		prog := &Progress{Out: io.Discard, Now: time.Now}
		pr := packStream(compress, prog, func(w io.Writer) error { return tarx.PackContents(w, dir, nil) })
		r, err := tarx.MaybeGunzip(pr, 0, nil)
		if err != nil {
			t.Fatal(err)
		}
		out := tempDir(t)
		if err := tarx.Unpack(r, out); err != nil {
			t.Fatalf("compress=%v: %v", compress, err)
		}
		if got := readFile(t, filepath.Join(out, "a", "one.txt")); got != strings.Repeat("one ", 5000) {
			t.Errorf("compress=%v: content differs", compress)
		}
		if l, err := os.Readlink(filepath.Join(out, "link")); err != nil || l != "two.json" {
			t.Errorf("compress=%v: symlink %q %v", compress, l, err)
		}
		if st, err := os.Stat(filepath.Join(out, "run.sh")); err != nil || st.Mode().Perm() != 0o755 {
			t.Errorf("compress=%v: mode %v %v", compress, st, err)
		}
		raw := prog.Bytes()
		if raw < 20000 {
			t.Errorf("compress=%v: progress counted %d tar bytes", compress, raw)
		}
		if compress {
			if w := prog.wireLocked(); w <= 0 || w >= raw/2 {
				t.Errorf("wire %d of %d: repetitive text should be well under half", w, raw)
			}
		} else if prog.wireLocked() != 0 {
			t.Errorf("an uncompressed stream has no separate wire count")
		}
	}
}

func TestMeasureCopyAndCompressionDecision(t *testing.T) {
	m := &Manager{Getenv: func(k string) string { return "" }}
	text := tempDir(t)
	writeTree(t, text, map[string]string{"a.txt": strings.Repeat("x", 1000)})
	if !m.wantCompress(measureCopy(text, CopyOptions{})) {
		t.Error("text is compressed")
	}
	media := tempDir(t)
	os.WriteFile(filepath.Join(media, "v.mp4"), make([]byte, 5000), 0o644)
	os.WriteFile(filepath.Join(media, "n.txt"), make([]byte, 100), 0o644)
	if m.wantCompress(measureCopy(media, CopyOptions{})) {
		t.Error("a folder that is 98% mp4 is sent as it is")
	}
	if m.wantCompress(measureCopy(filepath.Join(media, "v.mp4"), CopyOptions{})) {
		t.Error("a single already-compressed file is sent as it is")
	}
	off := &Manager{Getenv: func(k string) string {
		if k == "BERTH_COMPRESS" {
			return "off"
		}
		return ""
	}}
	if off.wantCompress(measureCopy(text, CopyOptions{})) {
		t.Error("BERTH_COMPRESS=off must win")
	}
	for _, v := range []string{"0", "false", "NO", " off "} {
		mm := &Manager{Getenv: func(k string) string { return map[bool]string{true: v}[k == "BERTH_COMPRESS"] }}
		if !mm.compressOff() {
			t.Errorf("BERTH_COMPRESS=%q should turn compression off", v)
		}
	}
}

func TestProgressLineWire(t *testing.T) {
	for _, tc := range []struct {
		n, wire int64
		d       time.Duration
		want    string
	}{
		{742 << 20, 309 << 20, 150 * time.Second, "sent 742 MB (2 MB/s on the wire, 2.4x smaller)"},
		{742 << 20, 0, 150 * time.Second, "sent 742 MB (5 MB/s)"},       // not compressed
		{100 << 20, 99 << 20, 20 * time.Second, "sent 100 MB (5 MB/s)"}, // compression gained nothing: the plain line
		{40 << 20, 10 << 20, 500 * time.Millisecond, "sent 40 MB (4.0x smaller)"},
	} {
		if got := ProgressLineWire(tc.n, tc.wire, tc.d); got != tc.want {
			t.Errorf("ProgressLineWire(%d, %d, %s) = %q, want %q", tc.n, tc.wire, tc.d, got, tc.want)
		}
	}
}

// a warning from the lease's tar must never land in the middle of the updating progress line, and harmless ones are counted instead of printed
func TestCopyWarningsClearTheProgressLineAndCountTheHarmlessOnes(t *testing.T) {
	var out bytes.Buffer
	prog := &Progress{Out: &out, Prefix: "claude: config: ", TTY: true, Now: time.Now}
	prog.printed = true // a progress line is on the screen
	w := newCopyWarnings(&out, prog)
	w.Write([]byte("tar: skills/a/b.md: time stamp 2026-12-29 10:00:00 is 6813 s in the future\n"))
	w.Write([]byte("tar: skills/a/c.md: time stamp 2026-12-29 10:00:00 is 6813.5 s in the fu"))
	w.Write([]byte("ture\ntar: real/problem: Cannot open: Permission denied\ntar: real/problem: Cannot open: Permission denied\n"))
	w.Write([]byte("tar: partial line without newline"))
	w.Close()
	got := out.String()
	if !strings.HasPrefix(got, "\r\x1b[K") {
		t.Errorf("the progress line was not cleared first: %q", got)
	}
	if strings.Count(got, "Permission denied") != 2 { // once when it came, once in the "and 1 more time" summary
		t.Errorf("a repeated warning must be printed once plus a count: %q", got)
	}
	if !strings.Contains(got, "claude: config: 2 files had a time stamp in the future (harmless") {
		t.Errorf("the harmless warnings should be summarised: %q", got)
	}
	if strings.Contains(got, "time stamp 2026") {
		t.Errorf("a time stamp warning leaked: %q", got)
	}
	if !strings.Contains(got, "tar: partial line without newline") || !strings.Contains(got, "(and 1 more time)") {
		t.Errorf("last line or the count is missing: %q", got)
	}
}

func TestPickNewestSessions(t *testing.T) {
	now := time.Now()
	mk := func(id string, mb int64, ageH int) sessionInfo {
		return sessionInfo{ID: id, Bytes: mb << 20, Mod: now.Add(-time.Duration(ageH) * time.Hour)}
	}
	ss := []sessionInfo{mk("new", 40, 1), mk("mid", 50, 2), mk("big", 100, 3), mk("small-old", 1, 4)}
	take, left := pickNewest(ss, 150<<20)
	if len(take) != 2 || take[0].ID != "new" || take[1].ID != "mid" || len(left) != 2 {
		t.Errorf("take %v left %v: the newest stretch that fits, stopping at the first that does not", take, left)
	}
	if take, left := pickNewest(ss, 10<<20); len(take) != 0 || len(left) != 4 {
		t.Errorf("nothing fits: %v %v", take, left)
	}
	if take, left := pickNewest(ss, 500<<20); len(take) != 4 || len(left) != 0 {
		t.Errorf("all fit: %v %v", take, left)
	}
	if got := largestSessions(ss, 2); !strings.HasPrefix(got, "big 100 MB") || !strings.Contains(got, "mid 50 MB") {
		t.Errorf("largest: %q", got)
	}
}

func TestFolderSessionsGroupsTheTranscriptWithItsFolder(t *testing.T) {
	dir := tempDir(t)
	id1, id2 := "11111111-1111-1111-1111-111111111111", "22222222-2222-2222-2222-222222222222"
	writeTree(t, dir, map[string]string{
		id1 + ".jsonl":                   strings.Repeat("a", 1000),
		id1 + "/subagents/agent-1.jsonl": strings.Repeat("b", 500),
		id2 + ".jsonl":                   strings.Repeat("c", 300),
		"memory/MEMORY.md":               "notes",
		"stray.txt":                      "x",
	})
	old := time.Now().Add(-48 * time.Hour)
	os.Chtimes(filepath.Join(dir, id1+".jsonl"), old, old)
	ss, extras, extraBytes, err := folderSessions(dir)
	if err != nil || len(ss) != 2 {
		t.Fatalf("%v %v", ss, err)
	}
	if ss[0].ID != id2 || ss[1].ID != id1 {
		t.Errorf("newest first: %s %s", ss[0].ID, ss[1].ID)
	}
	if ss[1].Bytes != 1500 || len(ss[1].Items) != 2 {
		t.Errorf("a session is its transcript and its folder: %+v", ss[1])
	}
	if len(extras) != 2 || extraBytes != int64(len("notes")+len("x")) {
		t.Errorf("extras %v (%d bytes)", extras, extraBytes)
	}
}
