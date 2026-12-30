package lease

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Marble-rnd/berth/internal/tarx"
)

func reg(name string, size, mod int64) tarx.Entry {
	return tarx.Entry{Name: name, Path: "/src/" + name, Size: size, Mod: mod, Regular: true}
}

func sentNames(es []tarx.Entry) string {
	var n []string
	for _, e := range es {
		n = append(n, e.Name)
	}
	return strings.Join(n, ",")
}

func TestDeltaSendsOnlyMissingOrDifferentFiles(t *testing.T) {
	remote := map[string]remoteFile{
		"same.txt":   {Size: 10, Mod: 1000},
		"size.txt":   {Size: 10, Mod: 1000},
		"mtime.txt":  {Size: 10, Mod: 1000},
		"extra.txt":  {Size: 5, Mod: 5}, // only in the lease: ignored, never removed
		"sub/ok.txt": {Size: 3, Mod: 7},
	}
	entries := []tarx.Entry{
		{Name: "sub"}, // a folder
		reg("same.txt", 10, 1000), reg("size.txt", 11, 1000), reg("mtime.txt", 10, 1001), reg("new.txt", 1, 1),
		reg("sub/ok.txt", 3, 7), {Name: "link", Path: "/src/link"},
	}
	send, st := deltaEntries(entries, remote)
	if got := sentNames(send); got != "sub,size.txt,mtime.txt,new.txt,link" {
		t.Errorf("sent %q: the three that differ or are missing, plus the folder and the symlink", got)
	}
	if st.Files != 5 || st.Changed != 3 || st.SentFiles != 3 || st.Bytes != 10+11+10+1+3 || st.SentBytes != 11+10+1 {
		t.Errorf("stats %+v", st)
	}
}

func TestDeltaSendsNothingWhenEverythingIsThere(t *testing.T) {
	remote := map[string]remoteFile{"a": {1, 10}, "b/c": {2, 20}}
	entries := []tarx.Entry{{Name: "b"}, reg("a", 1, 10), reg("b/c", 2, 20), {Name: "link"}}
	send, st := deltaEntries(entries, remote)
	if send != nil || st.Changed != 0 || st.SentFiles != 0 || st.Files != 2 || st.Bytes != 3 {
		t.Errorf("send %v stats %+v: folders and symlinks alone are not worth a connection", send, st)
	}
}

func TestDeltaAlwaysSendsFilesMadeInMemory(t *testing.T) {
	remote := map[string]remoteFile{"marker": {Size: 4, Mod: 99}, "rewritten.json": {Size: 6, Mod: 50}}
	entries := []tarx.Entry{
		{Name: "marker", Data: []byte("data"), Size: 4, Regular: true},                                             // no source file: its time is the time of its making
		{Name: "rewritten.json", Path: "/src/p.json", Replace: []byte("{ }  \n"), Size: 6, Mod: 50, Regular: true}, // rewritten content, the source file's time
	}
	send, st := deltaEntries(entries, remote)
	if got := sentNames(send); got != "marker" {
		t.Errorf("sent %q: the in-memory file goes every time, the rewritten one is compared by size and the source's time", got)
	}
	if st.Changed != 0 || st.SentFiles != 1 {
		t.Errorf("stats %+v", st)
	}
	// the rewritten file changes size when the rewrite changes
	entries[1].Size = 9
	send, _ = deltaEntries(entries, remote)
	if got := sentNames(send); got != "marker,rewritten.json" {
		t.Errorf("sent %q", got)
	}
}

func TestDeltaOfAnEmptyLeaseSendsEverything(t *testing.T) {
	entries := []tarx.Entry{{Name: "d"}, reg("d/a", 1, 1), reg("b", 2, 2)}
	send, st := deltaEntries(entries, map[string]remoteFile{})
	if len(send) != 3 || st.Changed != 2 {
		t.Errorf("%v %+v", send, st)
	}
}

func TestParseListing(t *testing.T) {
	good := "10 1000 ./a.txt\n20 2000 ./sub dir/with space.txt\n0 5 ./ünï/cødé\n"
	for name, in := range map[string][]byte{"plain": []byte(good), "gzip": gzipBytes(t, good)} {
		m, ok := parseListing(bytes.NewReader(in))
		if !ok || len(m) != 3 || m["sub dir/with space.txt"] != (remoteFile{20, 2000}) || m["a.txt"] != (remoteFile{10, 1000}) || m["ünï/cødé"] != (remoteFile{0, 5}) {
			t.Errorf("%s: %v %v", name, m, ok)
		}
	}
	for _, bad := range []string{
		"stat: invalid option -- 'c'\n", // a stat that does not know -c
		"10 1000 a.txt\n",               // no ./
		"x 1000 ./a\n", "10 y ./a\n",    // not numbers
		"10 1000 ./one\nsecond line of a name\n", // a name with a newline in it
		"10 1000\n",
	} {
		if m, ok := parseListing(strings.NewReader(bad)); ok {
			t.Errorf("%q must not parse, got %v", bad, m)
		}
	}
	if m, ok := parseListing(strings.NewReader("")); !ok || len(m) != 0 {
		t.Errorf("an empty listing parses as empty: %v %v", m, ok)
	}
}

func gzipBytes(t *testing.T, s string) []byte {
	t.Helper()
	var b bytes.Buffer
	w := gzip.NewWriter(&b)
	w.Write([]byte(s))
	w.Close()
	return b.Bytes()
}

func TestCapBufferRefusesTooMuch(t *testing.T) {
	c := &capBuffer{limit: 10}
	if _, err := c.Write([]byte("12345")); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Write([]byte("678901")); err == nil {
		t.Error("a listing past the limit must be refused, so the copy is a full one")
	}
}

// the listing script, in every shell and stat berth meets: names with spaces and unicode, an empty file, a symlink, an empty folder
func TestListScript(t *testing.T) {
	eachShell(t, true, func(t *testing.T, r shellRunner) {
		root := tempDir(t)
		home := filepath.Join(root, "home")
		dest := filepath.Join(home, "work", "proj")
		writeTree(t, dest, map[string]string{"a.txt": "hello", "sub dir/with space.txt": "x", "ünï/cødé.txt": "unicode", "empty.txt": ""})
		os.MkdirAll(filepath.Join(dest, "emptydir"), 0o755)
		os.Symlink("a.txt", filepath.Join(dest, "link"))
		when := time.Unix(1_700_000_000, 0)
		os.Chtimes(filepath.Join(dest, "a.txt"), when, when)
		for _, compress := range []bool{true, false} {
			_ = compress
		}
		so, se, code := r.run(t, root, home, nil, listScript, dest+"/")
		if code != 0 {
			t.Fatalf("%s: exit %d: %s", r.name, code, se)
		}
		m, ok := parseListing(strings.NewReader(so))
		if !ok {
			t.Fatalf("%s: listing does not parse: %q", r.name, so)
		}
		if m["a.txt"] != (remoteFile{5, 1_700_000_000}) {
			t.Errorf("%s: a.txt = %+v", r.name, m["a.txt"])
		}
		for _, name := range []string{"sub dir/with space.txt", "ünï/cødé.txt", "empty.txt"} {
			if _, ok := m[name]; !ok {
				t.Errorf("%s: %q is missing from the listing %v", r.name, name, m)
			}
		}
		if _, ok := m["link"]; ok {
			t.Errorf("%s: a symlink is not a regular file", r.name)
		}
		if len(m) != 4 {
			t.Errorf("%s: %d files listed, want 4: %v", r.name, len(m), m)
		}
		// ~ form and a missing folder
		if so, _, code := r.run(t, root, home, nil, listScript, "~/work/proj"); code != 0 || !strings.Contains(string(gunzipOrSame(t, so)), "a.txt") {
			t.Errorf("%s: ~/ form exit %d", r.name, code)
		}
		if _, _, code := r.run(t, root, home, nil, listScript, filepath.Join(home, "nope")+"/"); code != 3 {
			t.Errorf("%s: a missing folder must exit 3, got %d", r.name, code)
		}
	})
}

func gunzipOrSame(t *testing.T, s string) []byte {
	t.Helper()
	r, err := tarx.MaybeGunzip(strings.NewReader(s), 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	b.ReadFrom(r)
	return b.Bytes()
}

// a listing of 20,000 files must be quick: the check is only worth it if it costs far less than the copy it saves
func TestListScriptOfTwentyThousandFilesIsFast(t *testing.T) {
	runners := localShells()
	if len(runners) == 0 {
		t.Skip("no shell")
	}
	root := tempDir(t)
	home := filepath.Join(root, "home")
	dest := filepath.Join(home, "big")
	for i := 0; i < 20000; i++ {
		p := filepath.Join(dest, fmt.Sprintf("d%03d", i%200), fmt.Sprintf("f%05d.txt", i))
		if i%200 == i/200 || i < 200 {
			os.MkdirAll(filepath.Dir(p), 0o755)
		}
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			os.MkdirAll(filepath.Dir(p), 0o755)
			os.WriteFile(p, []byte("x"), 0o644)
		}
	}
	for _, r := range runners {
		start := time.Now()
		so, se, code := r.run(t, root, home, nil, listScript, dest+"/")
		took := time.Since(start)
		if code != 0 {
			t.Fatalf("%s: exit %d: %s", r.name, code, se)
		}
		m, ok := parseListing(strings.NewReader(so))
		if !ok || len(m) != 20000 {
			t.Fatalf("%s: %d files parsed (ok %v)", r.name, len(m), ok)
		}
		t.Logf("%s: listing and parsing 20,000 files took %s (%d bytes on the wire)", r.name, took.Round(time.Millisecond), len(so))
		if took > 5*time.Second {
			t.Errorf("%s: %s is too slow for a check that should cost far less than the copy", r.name, took)
		}
	}
}
