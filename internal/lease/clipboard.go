package lease

import (
	"context"
	"fmt"
	"io"
	"os"

	"github.com/Marble-rnd/berth/internal/clipboard"
	"github.com/Marble-rnd/berth/internal/config"
)

func procVersion() string {
	b, err := os.ReadFile("/proc/version")
	if err != nil {
		return ""
	}
	return string(b)
}

func (m *Manager) clipboardEnv() clipboard.Env {
	return clipboard.DefaultEnv(m.Getenv, procVersion)
}

// clipboardOut wraps the terminal output of an interactive session so that text the lease copies with OSC 52 also reaches the local clipboard. The
// bytes still go to the terminal unchanged. BERTH_CLIPBOARD wins over `clipboard:` in the config; off returns out as it is. Call it before the
// terminal goes into raw mode: a warning is printed here. The returned function ends the copier (it lets a copy in progress finish).
func (m *Manager) clipboardOut(ctx context.Context, out io.Writer) (io.Writer, func()) {
	noop := func() {}
	envv, cfgv := m.Getenv("BERTH_CLIPBOARD"), ""
	if envv == "" {
		if d, _, err := m.Delegation(ctx); err == nil && d != nil {
			cfgv = string(d.Clipboard)
		}
	}
	mode, warn := config.ResolveClipboard(envv, cfgv)
	if warn != "" {
		fmt.Fprintf(m.Err, "berth: %s\n", warn)
	}
	if mode == "off" {
		return out, noop
	}
	// the terminal is in raw mode while the session runs: a line needs its own carriage return
	note := func(msg string) { fmt.Fprintf(m.Err, "\rberth: %s\r\n", msg) }
	cp := clipboard.NewCopier(clipboard.Detect(m.clipboardEnv()), note)
	return &clipboard.Writer{W: out, S: clipboard.NewScanner(cp.Copy)}, cp.Close
}

// clipboardLine is what `berth info` says about the clipboard bridge.
func (m *Manager) clipboardLine(d *config.Delegation) string {
	mode, warn := config.ResolveClipboard(m.Getenv("BERTH_CLIPBOARD"), string(d.Clipboard))
	line := mode
	switch {
	case mode == "off":
		line = "off (a lease's copy requests are left to your terminal)"
	default:
		if s := clipboard.Detect(m.clipboardEnv()); s != nil {
			line = "auto (" + s.Name + ")"
		} else {
			line = "auto (no clipboard tool found here: install wl-clipboard or xclip; your terminal may still handle the copy itself)"
		}
	}
	if warn != "" {
		line += "; " + warn
	}
	return line
}
