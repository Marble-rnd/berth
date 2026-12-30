package lease

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/term"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/Marble-rnd/berth/internal/config"
	"github.com/Marble-rnd/berth/internal/kube"
	"github.com/Marble-rnd/berth/internal/tarx"
)

// progressAfter is how long a copy runs before it says anything: short copies stay silent.
const progressAfter = 2 * time.Second

// progressTick is how often a terminal line is redrawn (a variable so a test need not wait seconds).
var progressTick = time.Second

// Progress counts the bytes of a copy and reports them when the copy is slow: one updating line on a terminal, one plain line at the end when stderr is a
// file or a pipe. It is an io.Writer: whatever is written to it is counted.
type Progress struct {
	Out    io.Writer
	Prefix string // "sync: ~/.claude -> .claude: "; empty for a plain berth cp
	TTY    bool
	Quiet  bool // BERTH_QUIET: say nothing
	Now    func() time.Time
	// After is how long a copy runs before it says anything (progressAfter; BERTH_PROGRESS_AFTER, a duration, overrides it: for tests of the real client).
	After time.Duration

	n       atomic.Int64
	start   time.Time
	printed bool
	mu      sync.Mutex          // the output: a line from the progress ticker and one from a warning never mix
	wires   []*tarx.CountWriter // the bytes that really crossed the connections, when the streams are compressed (one per stream)
	streams int                 // how many connections the copy uses; more than one is said in the line
}

// NewProgress reports to out; it knows whether out is a terminal.
func NewProgress(out io.Writer, prefix string, quiet bool) *Progress {
	tty := false
	if f, ok := out.(*os.File); ok {
		tty = term.IsTerminal(int(f.Fd()))
	}
	after := progressAfter
	if d, err := time.ParseDuration(os.Getenv("BERTH_PROGRESS_AFTER")); err == nil && d >= 0 {
		after = d
	}
	return &Progress{Out: out, Prefix: prefix, TTY: tty, Quiet: quiet, Now: time.Now, After: after}
}

func (p *Progress) Write(b []byte) (int, error) { p.n.Add(int64(len(b))); return len(b), nil }

// Bytes is what has been counted so far.
func (p *Progress) Bytes() int64 { return p.n.Load() }

// setWire says a stream is compressed and where its compressed bytes are counted; each stream of a split copy adds its own.
func (p *Progress) setWire(w *tarx.CountWriter) {
	p.mu.Lock()
	p.wires = append(p.wires, w)
	p.mu.Unlock()
}

// setStreams says the copy runs on n connections at once.
func (p *Progress) setStreams(n int) {
	p.mu.Lock()
	p.streams = n
	p.mu.Unlock()
}

// wireLocked is the compressed byte count; the caller holds p.mu.
func (p *Progress) wireLocked() int64 {
	var n int64
	for _, w := range p.wires {
		n += w.N()
	}
	return n
}

// text is the progress line: the aggregate of every stream. The caller holds p.mu.
func (p *Progress) text(d time.Duration) string {
	return ProgressText(p.Bytes(), p.wireLocked(), d, p.streams)
}

// Logf writes a whole line to the output, after clearing the updating progress line when there is one, so a message never lands in the middle of it.
func (p *Progress) Logf(format string, args ...any) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.TTY && p.printed {
		fmt.Fprint(p.Out, "\r\x1b[K")
		p.printed = false
	}
	fmt.Fprintf(p.Out, format+"\n", args...)
}

// ProgressLineWire is ProgressLine for a compressed stream: n bytes of content went over the connection as wire bytes. It reads
// "sent 742 MB (1.9 MB/s on the wire, 2.4x smaller)"; when compression gained nothing it is the plain line.
func ProgressLineWire(n, wire int64, d time.Duration) string { return ProgressText(n, wire, d, 1) }

// ProgressText is the whole progress line of a copy that runs on streams connections (1: one): the content sent, the speed on the wire, how much smaller
// compression made it, and how many connections carried it, for example "sent 742 MB (4.1 MB/s on the wire, 2.4x smaller, 4 streams)". wire is 0 for a copy
// that is not compressed.
func ProgressText(n, wire int64, d time.Duration, streams int) string {
	var notes []string
	compressed := wire > 0 && wire*100 < n*95
	switch {
	case compressed && d >= time.Second:
		notes = append(notes, fmt.Sprintf("%s/s on the wire", config.FormatSize(int64(float64(wire)/d.Seconds()))))
	case !compressed && d >= time.Second:
		notes = append(notes, fmt.Sprintf("%s/s", config.FormatSize(int64(float64(n)/d.Seconds()))))
	}
	if compressed {
		notes = append(notes, fmt.Sprintf("%.1fx smaller", float64(n)/float64(wire)))
	}
	if streams > 1 {
		notes = append(notes, fmt.Sprintf("%d streams", streams))
	}
	line := "sent " + config.FormatSize(n)
	if len(notes) > 0 {
		line += " (" + strings.Join(notes, ", ") + ")"
	}
	return line
}

// ProgressLine is "sent 742 MB (5 MB/s)".
func ProgressLine(n int64, d time.Duration) string {
	rate := ""
	if d >= time.Second {
		rate = fmt.Sprintf(" (%s/s)", config.FormatSize(int64(float64(n)/d.Seconds())))
	}
	return "sent " + config.FormatSize(n) + rate
}

// Start begins timing and, on a terminal, updating the line once a second after progressAfter. The returned function ends it: it prints the final line when
// the copy was slow, and clears the updating line on a terminal.
func (p *Progress) Start() (stop func()) {
	if p.Now == nil {
		p.Now = time.Now
	}
	if p.After == 0 && os.Getenv("BERTH_PROGRESS_AFTER") == "" {
		p.After = progressAfter
	}
	p.start = p.Now()
	done := make(chan struct{})
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		t := time.NewTicker(progressTick)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-t.C:
				if p.Quiet || !p.TTY {
					continue
				}
				if d := p.Now().Sub(p.start); d >= p.After {
					p.mu.Lock()
					fmt.Fprintf(p.Out, "\r\x1b[K%s%s", p.Prefix, p.text(d))
					p.printed = true
					p.mu.Unlock()
				}
			}
		}
	}()
	return func() {
		close(done)
		<-finished
		d := p.Now().Sub(p.start)
		if p.Quiet {
			return
		}
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.printed {
			fmt.Fprint(p.Out, "\r\x1b[K")
			p.printed = false
		}
		if d >= p.After {
			fmt.Fprintf(p.Out, "%s%s in %s\n", p.Prefix, p.text(d), d.Round(time.Second))
		}
	}
}

// CopyOptions refine CopyToWith.
type CopyOptions struct {
	Excludes []string
	// Contents: src is a directory whose contents land directly in rpath (a directory, created if missing). Files already there are overwritten when
	// the archive has them, and nothing else is removed: a merge. Without it the directory is copied as rpath itself and replaces what was there.
	Contents bool
	// Progress, when set, counts the bytes sent and reports a slow copy.
	Progress *Progress
	// Files, when not nil (with Contents), limits the copy to these paths below src (relative, slash separated): the files git does not ignore.
	Files []string
}

// CopyToWith is CopyTo with options.
func (m *Manager) CopyToWith(ctx context.Context, lease, src, rpath string, o CopyOptions) error {
	if _, err := os.Lstat(src); err != nil {
		return fmt.Errorf("%s: no such file", src)
	}
	// "." and ".." have no name of their own: the archive and the lease-side move need the real folder name
	src, err := filepath.Abs(src)
	if err != nil {
		return err
	}
	if o.Contents {
		if st, err := os.Stat(src); err != nil || !st.IsDir() {
			return fmt.Errorf("%s is not a directory", src)
		}
		if !strings.HasSuffix(rpath, "/") {
			rpath += "/"
		}
	}
	// a folder merged into a destination that already holds most of it (a persistent home): only what differs is sent
	if o.Contents && o.Progress != nil {
		item := tarx.Item{Src: src, Exclude: o.Excludes}
		if o.Files != nil {
			item.Files = o.Files
		}
		if handled, err := m.tryDelta(ctx, lease, rpath, []tarx.Item{item}, o.Progress); handled {
			return err
		}
	}
	meas := measureCopy(src, o)
	compress := m.wantCompress(meas)
	// a big folder goes over several connections at once (see parallel.go); a file, a small folder or BERTH_STREAMS=1 is the one stream there always was
	if st, err := os.Stat(src); err == nil && st.IsDir() {
		if n := m.streamsFor(meas.Bytes, meas.Files); n > 1 {
			var item tarx.Item
			switch {
			case o.Contents && o.Files != nil:
				item = tarx.Item{Src: src, Files: o.Files, Exclude: o.Excludes}
			case o.Contents:
				item = tarx.Item{Src: src, Exclude: o.Excludes}
			default:
				item = tarx.Item{Name: filepath.Base(src), Src: src, Exclude: o.Excludes}
			}
			if entries, err := tarx.ListEntries([]tarx.Item{item}); err == nil {
				if groups := tarx.Group(entries, n); len(groups) > 1 {
					return m.uploadParallel(ctx, lease, rpath, filepath.Base(filepath.Clean(src)), groups, compress, o.Progress)
				}
			}
		}
	}
	if o.Progress != nil {
		stop := o.Progress.Start()
		defer stop()
	}
	warn := newCopyWarnings(m.Err, o.Progress)
	defer warn.Close()
	pr := packStream(compress, o.Progress, func(w io.Writer) error {
		switch {
		case o.Contents && o.Files != nil:
			return tarx.PackItems(w, []tarx.Item{{Src: src, Files: o.Files, Exclude: o.Excludes}})
		case o.Contents:
			return tarx.PackContents(w, src, o.Excludes)
		}
		return tarx.Pack(w, src, o.Excludes)
	})
	code, err := m.KC.Exec(ctx, kube.ExecOptions{
		Namespace: m.NS, Pod: lease, Container: Container,
		Command: AsSetup([]string{sessionBin, "sh", "-c", upScript, "_", rpath, filepath.Base(filepath.Clean(src)), zflag(compress)}),
		Stdin:   pr, Stderr: warn,
	})
	pr.Close()
	if err != nil {
		return err
	}
	if code != 0 {
		return copyFailed(code, compress)
	}
	return nil
}

// copyFailed is the error of a lease-side copy that exited with a code; when the stream was compressed it says how to rule that out.
func copyFailed(code int, compressed bool) error {
	if compressed {
		return fmt.Errorf("copy failed (exit %d; if the lease's tar cannot read gzip, try BERTH_COMPRESS=off)", code)
	}
	return fmt.Errorf("copy failed (exit %d)", code)
}

// LeaseHas reports whether a command is on the lease's PATH as a session sees it.
func (m *Manager) LeaseHas(ctx context.Context, lease, command string) bool {
	code, err := m.KC.Exec(ctx, kube.ExecOptions{Namespace: m.NS, Pod: lease, Container: Container,
		Command: AsSetup([]string{sessionBin, "sh", "-c", `command -v "$1" >/dev/null 2>&1`, "_", command}), Stdout: io.Discard, Stderr: io.Discard})
	return err == nil && code == 0
}

// MkdirAll makes a directory on the lease; path is "~/x/y" as config.SyncDst returns it.
func (m *Manager) MkdirAll(ctx context.Context, lease, path string) error {
	code, err := m.KC.Exec(ctx, kube.ExecOptions{Namespace: m.NS, Pod: lease, Container: Container,
		Command: AsSetup([]string{sessionBin, "sh", "-c", `d=$HOME/${1#"~/"}; mkdir -p "$d"`, "_", path}), Stdout: io.Discard, Stderr: m.Err})
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("cannot create %s on the lease (exit %d)", path, code)
	}
	return nil
}

// LeaseKind is the mode (ephemeral or home) and tier of a running lease, which decide which config entries apply to it.
func (m *Manager) LeaseKind(ctx context.Context, lease string) (mode, tier string, err error) {
	pod, err := m.KC.CS.CoreV1().Pods(m.NS).Get(ctx, lease, metav1.GetOptions{})
	if err != nil {
		return "", "", fmt.Errorf("no lease %s (see berth ps)", lease)
	}
	mode = "ephemeral"
	if pod.Labels[LabelHome] == "true" {
		mode = "home"
	}
	return mode, pod.Labels[LabelTier], nil
}

// capMessage is what a person reads when a folder is over its cap: how big it is and which top-level parts are the biggest, so the next step is clear.
func capMessage(src string, total, max int64, top map[string]int64) string {
	type kv struct {
		name string
		n    int64
	}
	var parts []kv
	for k, v := range top {
		parts = append(parts, kv{k, v})
	}
	sort.Slice(parts, func(i, j int) bool {
		if parts[i].n != parts[j].n {
			return parts[i].n > parts[j].n
		}
		return parts[i].name < parts[j].name
	})
	var big []string
	for i, p := range parts {
		if i == 3 {
			break
		}
		big = append(big, fmt.Sprintf("%s %s", p.name, config.FormatSize(p.n)))
	}
	msg := fmt.Sprintf("sync: %s is %s, over the %s cap; skipped.", src, config.FormatSize(total), config.FormatSize(max))
	if len(big) > 0 {
		msg += " Largest: " + strings.Join(big, ", ") + "."
	}
	return msg + " Add the big parts to exclude:, or raise max:"
}

// SyncHook lets a caller (the CLI, which can run rsync) take over one entry. It returns false when it did not handle it: the entry is then copied with tar.
type SyncHook func(ctx context.Context, lease string, e config.SyncEntry, src, dst string) (handled bool, err error)

// SyncOptions select and shape a sync.
type SyncOptions struct {
	Only string   // sync only the entry whose dst is this ("" = all)
	Hook SyncHook // nil: tar for everything
}

// SyncEntries copies the config's sync entries that apply to a lease of this mode and tier into the lease, and returns what went wrong: one entry never
// stops the others, and the caller decides whether a problem fails the command (berth sync does; starting a lease does not).
func (m *Manager) SyncEntries(ctx context.Context, lease string, d *config.Delegation, mode, tier string, o SyncOptions) []string {
	var problems []string
	matched := false
	for _, e := range d.Sync {
		if !e.SyncApplies(mode, tier) {
			continue
		}
		dst, err := config.SyncDst(e.Dst)
		if o.Only != "" && o.Only != e.Dst && (err != nil || "~/"+strings.TrimPrefix(o.Only, "~/") != dst) {
			continue // not the entry that was asked for: its problems are not this command's business
		}
		if err != nil {
			problems = append(problems, fmt.Sprintf("sync: %s: %s; skipped", e.Src, err))
			continue
		}
		matched = true
		if err := m.syncOne(ctx, lease, e, dst, o); err != nil {
			problems = append(problems, err.Error())
		}
	}
	if o.Only != "" && !matched {
		problems = append(problems, fmt.Sprintf("sync: no entry with dst %s applies to this lease (see berth config show)", o.Only))
	}
	return problems
}

func (m *Manager) syncOne(ctx context.Context, lease string, e config.SyncEntry, dst string, o SyncOptions) error {
	src := expandHome(e.Src)
	st, err := os.Stat(src)
	if err != nil {
		return fmt.Errorf("sync: %s does not exist; skipped", e.Src)
	}
	limit, err := e.MaxBytes()
	if err != nil {
		m.logf("sync: %s: max: %s; using %s", e.Src, err, config.FormatSize(config.DefaultSyncMax))
		limit = config.DefaultSyncMax
	}
	var bytes int64
	var files int
	var gitFiles []string
	if st.IsDir() {
		var meas tarx.Measurement
		var err error
		if e.Gitignore {
			sel, gerr := tarx.ProjectFiles(src)
			if gerr == nil && sel.OK() {
				gitFiles = sel.Files
				m.reportSelection("sync: "+e.Src, sel)
			} else {
				m.logf("sync: %s: gitignore: is not a git work tree and has no .berthignore (or git failed): every file is copied", e.Src)
			}
		}
		if gitFiles != nil {
			meas, err = tarx.MeasureItems([]tarx.Item{{Src: src, Files: gitFiles, Exclude: e.Exclude}})
		} else {
			meas, err = tarx.Measure(src, e.Exclude)
		}
		if err != nil {
			return fmt.Errorf("sync: %s: %v; skipped", e.Src, err)
		}
		if meas.Bytes > limit {
			return fmt.Errorf("%s", capMessage(e.Src, meas.Bytes, limit, meas.Top))
		}
		bytes, files = meas.Bytes, meas.Files
	} else {
		if !st.Mode().IsRegular() {
			return fmt.Errorf("sync: %s is not a file or a folder; skipped", e.Src)
		}
		if st.Size() > limit {
			return fmt.Errorf("%s", capMessage(e.Src, st.Size(), limit, nil))
		}
		bytes, files = st.Size(), 1
	}
	label := fmt.Sprintf("sync: %s -> %s: ", e.Src, e.Dst)
	if o.Hook != nil && st.IsDir() {
		if handled, err := o.Hook(ctx, lease, e, src, dst); handled || err != nil {
			if err != nil {
				return fmt.Errorf("sync: %s: %v", e.Src, err)
			}
			return nil
		}
	}
	if e.Delete {
		m.logf("sync: %s: delete: needs rsync (here or in the lease there is none): nothing was removed", e.Src)
	}
	prog := NewProgress(m.Err, label, m.Getenv("BERTH_QUIET") != "")
	opt := CopyOptions{Excludes: e.Exclude, Progress: prog, Files: gitFiles}
	rpath := dst
	if st.IsDir() {
		opt.Contents = true
	}
	if err := m.CopyToWith(ctx, lease, src, rpath, opt); err != nil {
		return fmt.Errorf("sync: %s: %v", e.Src, err)
	}
	if m.Getenv("BERTH_QUIET") == "" {
		m.logf("sync: %s -> %s (%s, %d file%s)", e.Src, e.Dst, config.FormatSize(bytes), files, plural(files))
	}
	return nil
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

// syncAtStart copies the sync entries into a lease that has just become ready. Problems are warnings: the lease is already there.
func (m *Manager) syncAtStart(ctx context.Context, lease string, d *config.Delegation, mode, tier string) {
	for _, p := range m.SyncEntries(ctx, lease, d, mode, tier, SyncOptions{}) {
		m.logf("%s", p)
	}
}
