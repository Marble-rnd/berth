package lease

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Marble-rnd/berth/internal/tarx"
)

func TestRunStreamsFirstFailureCancelsTheRestAndIsTheError(t *testing.T) {
	boom := errors.New("stream 2 failed")
	var cancelled atomic.Int32
	err := runStreams(context.Background(), 4, func(ctx context.Context, i int) error {
		if i == 2 {
			return boom
		}
		select {
		case <-ctx.Done():
			cancelled.Add(1)
			return ctx.Err()
		case <-time.After(10 * time.Second):
			return nil
		}
	})
	if err != boom {
		t.Fatalf("the first failure must be the error, got %v", err)
	}
	if cancelled.Load() != 3 {
		t.Errorf("the other three streams must be cancelled, %d were", cancelled.Load())
	}
}

func TestRunStreamsAllSucceed(t *testing.T) {
	var ran atomic.Int32
	if err := runStreams(context.Background(), 6, func(ctx context.Context, i int) error { ran.Add(1); return nil }); err != nil || ran.Load() != 6 {
		t.Fatalf("%v, %d ran", err, ran.Load())
	}
	// a parent that is already cancelled gives its error, not success
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := runStreams(ctx, 2, func(ctx context.Context, i int) error { return ctx.Err() }); !errors.Is(err, context.Canceled) {
		t.Errorf("a cancelled copy is not a successful one: %v", err)
	}
}

func TestStreamCountDecisions(t *testing.T) {
	env := func(v string) *Manager {
		return &Manager{Getenv: func(k string) string { return map[bool]string{true: v}[k == "BERTH_STREAMS"] }}
	}
	for _, tc := range []struct {
		env          string
		bytes        int64
		files, want  int
		wantRequests int
	}{
		{"", 100 << 20, 500, 4, 4},
		{"", 3 << 20, 500, 1, 4}, // under 4 MB: one stream
		{"", 100 << 20, 1, 1, 4}, // one file cannot be split
		{"", 100 << 20, 3, 3, 4}, // never more streams than files
		{"1", 100 << 20, 500, 1, 1},
		{"8", 100 << 20, 500, 8, 8},
		{"20", 100 << 20, 500, 8, 8},
		{"0", 100 << 20, 500, 4, 4},
		{"many", 100 << 20, 500, 4, 4},
		{" 2 ", 100 << 20, 500, 2, 2},
	} {
		m := env(tc.env)
		if got := m.requestedStreams(); got != tc.wantRequests {
			t.Errorf("BERTH_STREAMS=%q requests %d, want %d", tc.env, got, tc.wantRequests)
		}
		if got := m.streamsFor(tc.bytes, tc.files); got != tc.want {
			t.Errorf("BERTH_STREAMS=%q, %d bytes in %d files: %d streams, want %d", tc.env, tc.bytes, tc.files, got, tc.want)
		}
	}
}

func TestParsePrep(t *testing.T) {
	for in, want := range map[string]upTarget{
		"merge /home/runner/work/proj/\n":                   {Dir: "/home/runner/work/proj/"},
		"replace /tmp/tmp.abc /home/runner/some dir/proj\n": {Dir: "/tmp/tmp.abc", Replace: true, Dest: "/home/runner/some dir/proj"},
	} {
		if got, err := parsePrep(in); err != nil || got != want {
			t.Errorf("%q: %+v %v", in, got, err)
		}
	}
	for _, bad := range []string{"", "nonsense", "replace onlyonefield", "merge"} {
		if _, err := parsePrep(bad); err == nil {
			t.Errorf("%q must be refused", bad)
		}
	}
}

func TestProgressTextAggregatesStreams(t *testing.T) {
	for _, tc := range []struct {
		n, wire int64
		d       time.Duration
		streams int
		want    string
	}{
		{742 << 20, 309 << 20, 150 * time.Second, 4, "sent 742 MB (2 MB/s on the wire, 2.4x smaller, 4 streams)"},
		{742 << 20, 0, 150 * time.Second, 4, "sent 742 MB (5 MB/s, 4 streams)"},
		{742 << 20, 0, 150 * time.Second, 1, "sent 742 MB (5 MB/s)"},
		{10 << 20, 0, 0, 0, "sent 10 MB"},
		{10 << 20, 0, 500 * time.Millisecond, 3, "sent 10 MB (3 streams)"},
	} {
		if got := ProgressText(tc.n, tc.wire, tc.d, tc.streams); got != tc.want {
			t.Errorf("ProgressText(%d, %d, %s, %d) = %q, want %q", tc.n, tc.wire, tc.d, tc.streams, got, tc.want)
		}
	}
	// two streams add their wire bytes
	p := &Progress{Out: io.Discard, Now: time.Now}
	a, b := &tarx.CountWriter{}, &tarx.CountWriter{}
	p.setWire(a)
	p.setWire(b)
	a.Write(make([]byte, 100))
	b.Write(make([]byte, 50))
	if p.wireLocked() != 150 {
		t.Errorf("wire = %d, want 150", p.wireLocked())
	}
}

// the three scripts together, in every shell: prep says where to unpack, several streams unpack into the same folder, a replace is committed at the end
func TestParallelUploadScripts(t *testing.T) {
	eachShell(t, true, func(t *testing.T, r shellRunner) {
		root := tempDir(t)
		src := filepath.Join(root, "src", "proj")
		writeTree(t, src, map[string]string{"a.txt": strings.Repeat("a", 5000), "sub/b.txt": "b", "sub/deeper/c.txt": strings.Repeat("c", 3000), "ünï/d.txt": "d", "e.txt": ""})
		os.MkdirAll(filepath.Join(src, "empty"), 0o755)
		os.Symlink("a.txt", filepath.Join(src, "link"))
		home := filepath.Join(root, "home")
		os.MkdirAll(home, 0o755)

		es, err := tarx.ListEntries([]tarx.Item{{Src: src}})
		if err != nil {
			t.Fatal(err)
		}
		groups := tarx.Group(es, 3)
		if len(groups) < 2 {
			t.Fatalf("want several groups, got %d", len(groups))
		}
		extract := func(dir string, compress bool) {
			t.Helper()
			for _, g := range groups {
				pr := packStream(compress, nil, func(w io.Writer) error { return tarx.PackEntries(w, g) })
				_, se, code := r.run(t, root, home, pr, extractScript, dir, zflag(compress))
				if code != 0 {
					t.Fatalf("%s: extract exit %d: %s", r.name, code, se)
				}
			}
		}
		check := func(base string) {
			t.Helper()
			for name, body := range map[string]string{"a.txt": strings.Repeat("a", 5000), "sub/b.txt": "b", "sub/deeper/c.txt": strings.Repeat("c", 3000), "ünï/d.txt": "d", "e.txt": ""} {
				if got := readFile(t, filepath.Join(base, name)); got != body {
					t.Errorf("%s: %s = %.20q", r.name, name, got)
				}
			}
			if st, err := os.Stat(filepath.Join(base, "empty")); err != nil || !st.IsDir() {
				t.Errorf("%s: the empty folder is missing: %v", r.name, err)
			}
			if l, err := os.Readlink(filepath.Join(base, "link")); err != nil || l != "a.txt" {
				t.Errorf("%s: symlink %q %v", r.name, l, err)
			}
		}

		// merge into a destination that does not exist yet (trailing slash): made, then filled by every stream, gzip and plain
		for _, compress := range []bool{true, false} {
			dst := filepath.Join(home, "work", fmt.Sprintf("m%v", compress)) + "/"
			out, se, code := r.run(t, root, home, nil, prepScript, dst, "proj")
			if code != 0 {
				t.Fatalf("%s: prep exit %d: %s", r.name, code, se)
			}
			tgt, err := parsePrep(out)
			if err != nil || tgt.Replace {
				t.Fatalf("%s: prep said %q: %+v %v", r.name, out, tgt, err)
			}
			extract(tgt.Dir, compress)
			check(tgt.Dir)
		}

		// merge keeps what was already there
		pre := filepath.Join(home, "existing")
		writeTree(t, pre, map[string]string{"mine.txt": "mine"})
		out, _, code := r.run(t, root, home, nil, prepScript, pre+"/", "proj")
		if code != 0 {
			t.Fatalf("%s: prep over an existing folder exit %d", r.name, code)
		}
		tgt, _ := parsePrep(out)
		extract(tgt.Dir, true)
		if readFile(t, filepath.Join(pre, "mine.txt")) != "mine" {
			t.Errorf("%s: a file that was already there was lost", r.name)
		}
		check(pre)

		if r.image != "" {
			return // each container run is a new container with its own /tmp: the scratch folder of a replace would not be there; the e2e test covers it in real leases
		}

		// replace: no trailing slash and no folder there: unpacked into a scratch folder and moved into place at the end
		dest := filepath.Join(home, "x", "y", "proj")
		out, se, code := r.run(t, root, home, nil, prepScript, dest, "proj")
		if code != 0 {
			t.Fatalf("%s: prep exit %d: %s", r.name, code, se)
		}
		tgt, err = parsePrep(out)
		if err != nil || !tgt.Replace || tgt.Dest != dest {
			t.Fatalf("%s: prep said %q: %+v %v", r.name, out, tgt, err)
		}
		if _, err := os.Stat(dest); err == nil {
			t.Fatalf("%s: the destination must not exist before the commit", r.name)
		}
		// the archive's top folder is "proj": the entries are named under it
		esTop, _ := tarx.ListEntries([]tarx.Item{{Name: "proj", Src: src}})
		groups = tarx.Group(esTop, 3)
		extract(tgt.Dir, true)
		if _, _, code := r.run(t, root, home, nil, commitScript, tgt.Dir, dest, "proj"); code != 0 {
			t.Fatalf("%s: commit exit %d", r.name, code)
		}
		check(dest)
		if _, err := os.Stat(tgt.Dir); err == nil {
			t.Errorf("%s: the scratch folder must be gone", r.name)
		}
		// an abort removes the scratch folder
		out, _, _ = r.run(t, root, home, nil, prepScript, filepath.Join(home, "z", "q"), "q")
		tg, _ := parsePrep(out)
		if _, _, code := r.run(t, root, home, nil, abortScript, tg.Dir); code != 0 {
			t.Errorf("%s: abort exit %d", r.name, code)
		}
		if _, err := os.Stat(tg.Dir); err == nil {
			t.Errorf("%s: abort left the scratch folder", r.name)
		}
	})
}

// a destination that cannot exist is refused by the prep step, before any byte is sent
func TestParallelPrepRefusesAnImpossibleDestination(t *testing.T) {
	eachShell(t, false, func(t *testing.T, r shellRunner) {
		root := tempDir(t)
		blocker := filepath.Join(root, "file")
		os.WriteFile(blocker, nil, 0o644)
		_, se, code := r.run(t, root, root, nil, prepScript, filepath.Join(blocker, "x", "proj")+"/", "proj")
		if code == 0 {
			t.Errorf("%s: an impossible destination must fail: %s", r.name, se)
		}
	})
}

// the streams of a copy see the lease through setup sessions only: every exec of the parallel path is wrapped (the call-site audit in setupsession_test.go
// also covers it, this checks the commands built here)
func TestParallelScriptsAreShellCommands(t *testing.T) {
	for name, s := range map[string]string{"prep": prepScript, "extract": extractScript, "commit": commitScript, "abort": abortScript} {
		if bytes.Contains([]byte(s), []byte("bash")) || strings.Contains(s, "[[") {
			t.Errorf("%s script is not POSIX sh", name)
		}
	}
}
