package lease

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/Marble-rnd/berth/internal/config"
	"github.com/Marble-rnd/berth/internal/kube"
)

// InitFlag is one --init (Run) or --init-file (File) from the command line. They are kept in the order they were typed.
type InitFlag struct{ Run, File string }

// InitStep is one step ready to run: where it came from, what it runs and its limits.
type InitStep struct {
	Label    string // "claude" or "init[2]"
	Creates  string // a path in the lease; the step is skipped when it exists
	Content  []byte // the text sh runs: a command line, or a script file's content
	Script   bool   // Content is a script file (run directly when it starts with #!), not an inline command
	Required bool
	Timeout  time.Duration
}

// InitError is returned by Up when a required step failed. The lease is kept so the person can look.
type InitError struct {
	Lease, Step string
	Code        int
	TimedOut    bool
}

func (e *InitError) Error() string {
	why := fmt.Sprintf("failed (exit %d)", e.Code)
	if e.TimedOut {
		why = "timed out"
	}
	return fmt.Sprintf("init step %s %s and is required: the lease %s was kept (berth exec %s to look; berth down %s removes it)", e.Step, why, e.Lease, e.Lease, e.Lease)
}

// BuildInitSteps turns the config's init entries (for a lease of this mode and tier) and the command line's flags into the steps to run, config first and then
// the flags in the order typed. A config entry with a problem is a warning and is left out; a problem in a flag is an error, so a typo stops `berth up`
// before it creates anything.
func BuildInitSteps(d *config.Delegation, mode, tier string, o UpOptions) (steps []InitStep, warns []string, err error) {
	n := 0
	label := func(name string) string {
		n++
		if name != "" {
			return name
		}
		return fmt.Sprintf("init[%d]", n)
	}
	if !o.NoInit && d != nil {
		for i, e := range d.Init {
			if !e.InitApplies(mode, tier) {
				continue
			}
			name := e.Name
			if name == "" {
				name = fmt.Sprintf("init entry %d", i+1)
			}
			if cerr := e.Check(); cerr != nil {
				warns = append(warns, fmt.Sprintf("init: %s: %v; skipped", name, cerr))
				continue
			}
			timeout, _ := e.TimeoutDuration()
			st := InitStep{Label: label(e.Name), Creates: strings.TrimSpace(e.Creates), Required: e.Required, Timeout: timeout}
			if strings.TrimSpace(e.Script) != "" {
				b, rerr := readInitScript(e.Script)
				if rerr != nil {
					warns = append(warns, fmt.Sprintf("init: %s: %v; skipped", name, rerr))
					n--
					continue
				}
				st.Content, st.Script = b, true
			} else {
				st.Content = []byte(strings.TrimSpace(e.Run) + "\n")
			}
			steps = append(steps, st)
		}
	}
	for _, f := range o.Init {
		st := InitStep{Label: label(""), Required: o.InitRequired, Timeout: config.DefaultInitTimeout}
		switch {
		case f.File != "":
			b, rerr := readInitScript(f.File)
			if rerr != nil {
				return nil, warns, fmt.Errorf("--init-file: %v", rerr)
			}
			st.Content, st.Script = b, true
		case strings.TrimSpace(f.Run) != "":
			st.Content = []byte(strings.TrimSpace(f.Run) + "\n")
		default:
			return nil, warns, fmt.Errorf("--init needs a command")
		}
		steps = append(steps, st)
	}
	return steps, warns, nil
}

// readInitScript reads a script from the laptop: a file of at most 256 KiB.
func readInitScript(path string) ([]byte, error) {
	p := expandHome(strings.TrimSpace(path))
	st, err := os.Stat(p)
	switch {
	case err != nil:
		return nil, fmt.Errorf("script %s does not exist", path)
	case st.IsDir() || !st.Mode().IsRegular():
		return nil, fmt.Errorf("script %s is not a file", path)
	case st.Size() > maxFile:
		return nil, fmt.Errorf("script %s is larger than 256KiB", path)
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return nil, fmt.Errorf("script %s: %v", path, err)
	}
	return b, nil
}

// stageInitScript stores what arrives on stdin in a private file (mode 0600, then 0700 for a script that starts with #!) and prints its path. The text of
// a step never goes into an argument list.
const stageInitScript = `umask 077; f=$(mktemp /tmp/berth-init.XXXXXX) || exit 1; cat > "$f"; echo "$f"`

// createsScript succeeds when the path (~ is the home; a relative path is relative to it) exists.
const createsScript = `p=$1; case $p in "~") p=$HOME ;; "~/"*) p=$HOME/${p#"~/"} ;; /*) ;; *) p=$HOME/$p ;; esac; [ -e "$p" ]`

// initRunner runs one staged step: $1 seconds, $2 the file, $3 a token, $4 "script" or "run". The step gets its own session and process group (setsid),
// stdin from /dev/null, and a watchdog that ends the whole group after the time limit (TERM, then KILL 3 seconds later); the exit code of a timeout is
// 124. The file is removed afterwards. The step runs inside berth-session as a setup session: the lease is not ended while it runs, and it is not the person's first shell. kill takes
// "--" in dash but not in busybox, so it is tried both ways.
const initRunner = `secs=$1; f=$2; tok=$3; kind=$4
cd "$HOME" 2>/dev/null || cd /
pg=/tmp/berth-init-$tok.pg; flag=/tmp/berth-init-$tok.timeout
rm -f "$flag"
( exec </dev/null
  if [ "$kind" = script ] && [ "$(head -c 2 "$f")" = "#!" ]; then chmod 700 "$f"; exec setsid "$f"; fi
  exec setsid sh "$f" ) &
pid=$!
echo "$pid" > "$pg"
( exec setsid sh -c 'sleep "$1"; : > "$2"; kill -s TERM -- "-$3" 2>/dev/null || kill -s TERM "-$3" 2>/dev/null; sleep 3; kill -s KILL -- "-$3" 2>/dev/null || kill -s KILL "-$3" 2>/dev/null' _ "$secs" "$flag" "$pid" ) &
wd=$!
wait "$pid"; rc=$?
kill -s TERM -- "-$wd" 2>/dev/null || kill -s TERM "-$wd" 2>/dev/null
rm -f "$f" "$pg"
if [ -e "$flag" ]; then rm -f "$flag"; exit 124; fi
exit "$rc"`

// initKillScript ends a step whose token is $1 (a Ctrl-C on the client): its process group id is in /tmp/berth-init-TOKEN.pg.
const initKillScript = `p=$(cat "/tmp/berth-init-$1.pg" 2>/dev/null) || exit 0; kill -s TERM -- "-$p" 2>/dev/null || kill -s TERM "-$p" 2>/dev/null; exit 0`

// lineWriter writes whole lines with a prefix, one line at a time under a lock shared with the other stream, and keeps the last lines for a failure report.
type lineWriter struct {
	mu     *sync.Mutex
	out    io.Writer // nil: keep the lines but print nothing (BERTH_QUIET)
	prefix string
	tail   *tailBuf
	part   []byte
}

func (w *lineWriter) Write(b []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.part = append(w.part, b...)
	for {
		i := bytes.IndexByte(w.part, '\n')
		if i < 0 {
			break
		}
		w.line(strings.TrimRight(string(w.part[:i]), "\r"))
		w.part = w.part[i+1:]
	}
	return len(b), nil
}

func (w *lineWriter) line(s string) {
	w.tail.add(s)
	if w.out != nil {
		fmt.Fprintf(w.out, "%s%s\n", w.prefix, s)
	}
}

// flush writes a last line that had no newline.
func (w *lineWriter) flush() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.part) > 0 {
		w.line(strings.TrimRight(string(w.part), "\r"))
		w.part = nil
	}
}

// tailBuf is the last n lines of a step's output (stdout and stderr together, in the order they arrived).
type tailBuf struct {
	n     int
	lines []string
}

func (t *tailBuf) add(s string) {
	t.lines = append(t.lines, s)
	if len(t.lines) > t.n {
		t.lines = t.lines[len(t.lines)-t.n:]
	}
}

// initToken is a short random id for the files a step uses in the lease.
func initToken() string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// runInit runs the steps in order, one at a time. A failing step is a warning, unless it is required: then the start stops with an *InitError. Ctrl-C (or
// the caller's context ending) stops at once with the context's error; the step that was running is told to end.
func (m *Manager) runInit(ctx context.Context, lease string, steps []InitStep) error {
	quiet := m.Getenv("BERTH_QUIET") != ""
	for _, st := range steps {
		if err := ctx.Err(); err != nil {
			return err
		}
		if st.Creates != "" {
			if code, err := m.leaseExec(ctx, lease, []string{"sh", "-c", createsScript, "_", st.Creates}, nil, io.Discard, io.Discard); err == nil && code == 0 {
				if !quiet {
					m.logf("init: %s: skipped (%s exists)", st.Label, st.Creates)
				}
				continue
			}
		}
		started := time.Now()
		code, timedOut, err := m.runInitStep(ctx, lease, st, quiet)
		took := time.Since(started).Round(time.Second)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err == nil && code == 0 && !timedOut {
			if !quiet {
				m.logf("init: %s: ok (%s)", st.Label, took)
			}
			continue
		}
		return m.initFailed(lease, st, code, timedOut, err, took)
	}
	return nil
}

// initFailed reports a step that did not succeed: a warning (the start goes on), or an *InitError for a required step.
func (m *Manager) initFailed(lease string, st InitStep, code int, timedOut bool, err error, took time.Duration) error {
	var why string
	switch {
	case timedOut:
		why = fmt.Sprintf("timed out after %s", st.Timeout)
	case err != nil:
		why = fmt.Sprintf("could not run (%v)", err)
	default:
		why = fmt.Sprintf("failed (exit %d, %s)", code, took)
	}
	if st.Required {
		m.logf("init: %s: %s; it is required, so the start stops", st.Label, why)
		m.logf("init: the lease %s is kept: berth exec %s to look around, berth down %s to remove it", lease, lease, lease)
		return &InitError{Lease: lease, Step: st.Label, Code: code, TimedOut: timedOut}
	}
	m.logf("init: %s: %s: continuing", st.Label, why)
	return nil
}

// runInitStep stages the step in the lease and runs it, streaming its output. It returns the step's exit code and whether the time limit ended it.
func (m *Manager) runInitStep(ctx context.Context, lease string, st InitStep, quiet bool) (code int, timedOut bool, err error) {
	var path bytes.Buffer
	c, err := m.leaseExec(ctx, lease, []string{"sh", "-c", stageInitScript}, bytes.NewReader(st.Content), &path, m.Err)
	if err != nil {
		return 1, false, err
	}
	if c != 0 {
		return 1, false, fmt.Errorf("could not stage the step in the lease (exit %d)", c)
	}
	file := strings.TrimSpace(path.String())
	tok := initToken()
	kind := "run"
	if st.Script {
		kind = "script"
	}

	var mu sync.Mutex
	tail := &tailBuf{n: 20}
	var out io.Writer
	if !quiet {
		out = m.Err
	}
	prefix := st.Label + ": "
	so := &lineWriter{mu: &mu, out: out, prefix: prefix, tail: tail}
	se := &lineWriter{mu: &mu, out: out, prefix: prefix, tail: tail}

	// the step has its time limit inside the lease; the client waits a little longer than that, so a lease that vanished cannot hold `berth up` for ever
	rctx, cancel := context.WithTimeout(ctx, st.Timeout+20*time.Second)
	defer cancel()
	secs := fmt.Sprintf("%d", int(st.Timeout.Seconds()))
	code, err = m.leaseExec(rctx, lease, []string{"sh", "-c", initRunner, "_", secs, file, tok, kind}, nil, so, se)
	so.flush()
	se.flush()
	if ctx.Err() != nil { // Ctrl-C: tell the lease to end the step
		bg, stop := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer stop()
		_, _ = m.leaseExec(bg, lease, []string{"sh", "-c", initKillScript, "_", tok}, nil, io.Discard, io.Discard)
		return code, false, ctx.Err()
	}
	if rctx.Err() != nil && err != nil {
		err = fmt.Errorf("gave up waiting for the step's end: %v", rctx.Err())
	}
	timedOut = err == nil && code == 124
	if (code != 0 || err != nil) && len(tail.lines) > 0 {
		m.logf("init: %s: last lines of its output:", st.Label)
		for _, l := range tail.lines {
			m.logf("  %s", l)
		}
	}
	return code, timedOut, err
}

// leaseExec runs a command in the lease through berth-session, which puts the tools, ~/.local/bin and the delegated environment in place. It is a SETUP session (AsSetup): it keeps the lease alive while it runs, but does not count as the person's first shell.
func (m *Manager) leaseExec(ctx context.Context, lease string, cmd []string, in io.Reader, out, errw io.Writer) (int, error) {
	o := kube.ExecOptions{Namespace: m.NS, Pod: lease, Container: Container, Command: AsSetup(append([]string{sessionBin}, cmd...)), Stdin: in, Stdout: out, Stderr: errw}
	return m.KC.Exec(ctx, o)
}
