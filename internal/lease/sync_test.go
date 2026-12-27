package lease

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Marble-rnd/berth/internal/config"
	"github.com/Marble-rnd/berth/internal/tarx"
)

func TestCapMessageNamesTheLargestParts(t *testing.T) {
	msg := capMessage("~/.claude", 1735<<20, 200<<20, map[string]int64{
		"projects": 710 << 20, "jobs": 456 << 20, "security": 283 << 20, "downloads": 175 << 20, "plugins": 83 << 20,
	})
	for _, want := range []string{"~/.claude is 1.7 GB", "over the 200 MB cap", "skipped", "Largest: projects 710 MB, jobs 456 MB, security 283 MB.", "exclude:", "max:"} {
		if !strings.Contains(msg, want) {
			t.Errorf("message lacks %q:\n%s", want, msg)
		}
	}
	if strings.Contains(msg, "downloads") {
		t.Errorf("only the three largest parts are named:\n%s", msg)
	}
	// ties are broken by name, so the message does not change between runs
	a := capMessage("x", 10, 1, map[string]int64{"b": 5, "a": 5, "c": 5})
	if !strings.Contains(a, "Largest: a 5 B, b 5 B, c 5 B.") {
		t.Errorf("ties: %s", a)
	}
}

func TestProgressLine(t *testing.T) {
	if got := ProgressLine(742<<20, 150*time.Second); got != "sent 742 MB (5 MB/s)" {
		t.Errorf("got %q", got)
	}
	if got := ProgressLine(10<<20, 500*time.Millisecond); got != "sent 10 MB" {
		t.Errorf("under a second there is no rate: %q", got)
	}
}

// clock is a time source that moves only when told.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }

func (c *clock) advance(d time.Duration) { c.mu.Lock(); c.t = c.t.Add(d); c.mu.Unlock() }

func TestProgressBehavior(t *testing.T) {
	run := func(tty, quiet bool, elapsed time.Duration, tick time.Duration) string {
		var out bytes.Buffer
		c := &clock{t: time.Unix(1000, 0)}
		p := &Progress{Out: &out, Prefix: "sync: a -> b: ", TTY: tty, Quiet: quiet, Now: c.now}
		old := progressTick
		progressTick = 5 * time.Millisecond
		defer func() { progressTick = old }()
		stop := p.Start()
		p.Write(make([]byte, 42<<20))
		c.advance(elapsed)
		time.Sleep(tick)
		stop()
		return out.String()
	}
	if got := run(false, false, time.Second, 0); got != "" {
		t.Errorf("a short copy is silent: %q", got)
	}
	got := run(false, false, 10*time.Second, 30*time.Millisecond)
	if got != "sync: a -> b: sent 42 MB (4 MB/s) in 10s\n" {
		t.Errorf("a slow copy to a file or pipe gets one plain line: %q", got)
	}
	if strings.Contains(got, "\r") {
		t.Errorf("no cursor control outside a terminal: %q", got)
	}
	if got := run(false, true, 10*time.Second, 30*time.Millisecond); got != "" {
		t.Errorf("BERTH_QUIET is silent: %q", got)
	}
	got = run(true, false, 10*time.Second, 60*time.Millisecond)
	if !strings.Contains(got, "\r\x1b[Ksync: a -> b: sent 42 MB") || !strings.HasSuffix(got, "in 10s\n") {
		t.Errorf("a terminal gets an updating line and a final one: %q", got)
	}
	if got := run(true, false, time.Second, 30*time.Millisecond); got != "" {
		t.Errorf("a short copy is silent on a terminal too: %q", got)
	}
}

func TestProgressCountsWhatIsWritten(t *testing.T) {
	p := &Progress{Out: &bytes.Buffer{}, Now: time.Now}
	var buf bytes.Buffer
	if err := tarx.PackContents(p, mustTree(t, map[string]string{"a": "12345", "d/b": "123"}), nil); err != nil {
		t.Fatal(err)
	}
	_ = buf
	if p.Bytes() < 8 {
		t.Fatalf("counted %d bytes, the files alone are 8", p.Bytes())
	}
}

func mustTree(t *testing.T, files map[string]string) string {
	t.Helper()
	d := t.TempDir()
	writeTree(t, d, files)
	return d
}

// The folder sync is a merge: the archive's files are written, files that are only in the lease stay, and an excluded folder never goes over.
func TestSyncContentsMergeIntoAnExistingFolder(t *testing.T) {
	src := mustTree(t, map[string]string{
		"settings.json":        "new",
		"skills/a/SKILL.md":    "skill",
		"projects/big/x.jsonl": "excluded",
		"node_modules/y/z.js":  "excluded too",
	})
	var buf bytes.Buffer
	if err := tarx.PackContents(&buf, src, []string{"projects", "node_modules"}); err != nil {
		t.Fatal(err)
	}
	eachShell(t, true, func(t *testing.T, r shellRunner) {
		root := tempDir(t)
		home := filepath.Join(root, "home")
		writeTree(t, home, map[string]string{".claude/settings.json": "old", ".claude/mine.txt": "made in the lease", ".claude/skills/b/SKILL.md": "mine"})
		if _, se, code := r.run(t, root, home, bytes.NewReader(buf.Bytes()), upScript, "~/.claude/", "src"); code != 0 {
			t.Fatalf("exit %d: %s", code, se)
		}
		for rel, want := range map[string]string{
			".claude/settings.json":     "new",
			".claude/mine.txt":          "made in the lease",
			".claude/skills/a/SKILL.md": "skill",
			".claude/skills/b/SKILL.md": "mine",
		} {
			if got := readFile(t, filepath.Join(home, rel)); got != want {
				t.Errorf("%s = %q, want %q", rel, got, want)
			}
		}
		for _, no := range []string{".claude/projects", ".claude/node_modules", ".claude/src"} {
			if _, err := os.Stat(filepath.Join(home, no)); err == nil {
				t.Errorf("%s must not exist: it was excluded, or the top-level name leaked into the destination", no)
			}
		}
		// a destination that does not exist yet is created
		if _, se, code := r.run(t, root, home, bytes.NewReader(buf.Bytes()), upScript, "~/work/deeper/vinny5/", "src"); code != 0 {
			t.Fatalf("new destination: exit %d: %s", code, se)
		}
		if got := readFile(t, filepath.Join(home, "work/deeper/vinny5/settings.json")); got != "new" {
			t.Errorf("new destination: %q", got)
		}
	})
}

func TestSyncEntriesSkipWithoutFailingTheRest(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	writeTree(t, filepath.Join(home, "big"), map[string]string{"a/one": strings.Repeat("x", 3000), "b/two": strings.Repeat("y", 1000), "keep": "z"})
	var errBuf bytes.Buffer
	m := newMgr(t, nil)
	m.Err = &errBuf
	d := &config.Delegation{Sync: []config.SyncEntry{
		{Src: "~/big", Dst: "big", Max: "2KB", Exclude: []string{"b"}}, // 3001 bytes > 2KB: skipped, names a
		{Src: "~/missing", Dst: "missing"},                             // does not exist
		{Src: "~/big", Dst: "/etc"},                                    // bad destination
		{Src: "~/big", Dst: "other", Modes: []string{"home"}},          // not for an ephemeral lease
	}}
	problems := m.SyncEntries(context.Background(), "l1", d, "ephemeral", "x86-4", SyncOptions{})
	if len(problems) != 3 {
		t.Fatalf("problems: %q", problems)
	}
	joined := strings.Join(problems, "\n")
	if !strings.Contains(joined, "over the 2 KB cap") || !strings.Contains(joined, "Largest: a 3 KB") {
		t.Errorf("cap message: %s", joined)
	}
	if !strings.Contains(joined, "~/missing does not exist; skipped") || !strings.Contains(joined, "below the lease's home") {
		t.Errorf("other problems: %s", joined)
	}
	// --only names an entry by its dst, and an unknown one is said plainly
	only := m.SyncEntries(context.Background(), "l1", d, "ephemeral", "x86-4", SyncOptions{Only: "nothing"})
	if len(only) != 1 || !strings.Contains(only[0], "no entry with dst nothing applies") {
		t.Errorf("only: %q", only)
	}
	one := m.SyncEntries(context.Background(), "l1", d, "ephemeral", "x86-4", SyncOptions{Only: "missing"})
	if len(one) != 1 || !strings.Contains(one[0], "~/missing") {
		t.Errorf("--only picks just that entry: %q", one)
	}
}
