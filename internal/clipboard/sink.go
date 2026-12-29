package clipboard

import (
	"bytes"
	"context"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"time"
)

// Sink is a program that puts its standard input on the clipboard.
type Sink struct {
	Name string   // for people: wl-copy
	Argv []string // Argv[0] is the program (found on PATH), no shell involved
	// Extra are further runs for the same text: on Linux the PRIMARY selection too, because VTE terminals (GNOME Terminal, ddterm) paste the
	// clipboard with Ctrl+Shift+V but the primary selection with Shift+Insert and a middle click. macOS and clip.exe have only one clipboard.
	Extra [][]string
}

// Env is what Detect needs from the machine; tests give their own.
type Env struct {
	Getenv      func(string) string
	LookPath    func(string) (string, error)
	GOOS        string
	ProcVersion func() string // contents of /proc/version; "" if unreadable
}

// DefaultEnv is the real machine.
func DefaultEnv(getenv func(string) string, procVersion func() string) Env {
	return Env{Getenv: getenv, LookPath: exec.LookPath, GOOS: runtime.GOOS, ProcVersion: procVersion}
}

// Detect picks the clipboard tool of this machine, or returns nil. Order: macOS pbcopy; Wayland wl-copy; X11 xclip, then xsel; WSL clip.exe.
func Detect(e Env) *Sink {
	have := func(prog string) bool { _, err := e.LookPath(prog); return err == nil }
	if e.GOOS == "darwin" {
		if have("pbcopy") {
			return &Sink{Name: "pbcopy", Argv: []string{"pbcopy"}}
		}
		return nil
	}
	if e.Getenv("WAYLAND_DISPLAY") != "" && have("wl-copy") {
		return &Sink{Name: "wl-copy", Argv: []string{"wl-copy"}, Extra: [][]string{{"wl-copy", "--primary"}}}
	}
	if e.Getenv("DISPLAY") != "" {
		if have("xclip") {
			return &Sink{Name: "xclip", Argv: []string{"xclip", "-selection", "clipboard"}, Extra: [][]string{{"xclip", "-selection", "primary"}}}
		}
		if have("xsel") {
			return &Sink{Name: "xsel", Argv: []string{"xsel", "--clipboard", "--input"}, Extra: [][]string{{"xsel", "--primary", "--input"}}}
		}
	}
	if e.GOOS == "linux" && e.ProcVersion != nil && strings.Contains(strings.ToLower(e.ProcVersion()), "microsoft") && have("clip.exe") {
		return &Sink{Name: "clip.exe", Argv: []string{"clip.exe"}}
	}
	return nil
}

// NoToolNote is said once per process when a lease copies and there is nothing to copy with.
const NoToolNote = "the lease copied text, and no clipboard tool was found here (install wl-clipboard or xclip)"

var noteOnce sync.Once

// Copier runs the sink for each request, one at a time and off the output path: a slow or stuck tool never holds up the terminal. While one copy
// runs, only the newest waiting request is kept.
type Copier struct {
	sink    *Sink
	note    func(string)
	timeout time.Duration

	mu     sync.Mutex
	closed bool
	ch     chan []byte
	done   chan struct{}
}

// NewCopier starts a copier. sink may be nil (then the first request says so once, through note). note may be nil.
func NewCopier(sink *Sink, note func(string)) *Copier {
	c := &Copier{sink: sink, note: note, timeout: 2 * time.Second, ch: make(chan []byte, 1), done: make(chan struct{})}
	go c.run()
	return c
}

// Copy asks for text to be put on the clipboard. It never blocks.
func (c *Copier) Copy(text []byte) {
	if c.sink == nil {
		if c.note != nil {
			noteOnce.Do(func() { c.note(NoToolNote) })
		}
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return
	}
	for {
		select {
		case c.ch <- text:
			return
		default:
			select { // full: drop the older request
			case <-c.ch:
			default:
			}
		}
	}
}

func (c *Copier) run() {
	defer close(c.done)
	for text := range c.ch {
		for _, argv := range append([][]string{c.sink.Argv}, c.sink.Extra...) {
			ctx, cancel := context.WithTimeout(context.Background(), c.timeout)
			cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
			cmd.Stdin = bytes.NewReader(text)
			_ = cmd.Run() // a failing tool is not worth interrupting a session for; the text is never logged
			cancel()
		}
	}
}

// Close lets a running copy finish (at most the timeout) and stops the copier.
func (c *Copier) Close() {
	c.mu.Lock()
	if !c.closed {
		c.closed = true
		close(c.ch)
	}
	c.mu.Unlock()
	<-c.done
}
