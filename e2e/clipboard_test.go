//go:build e2e

package e2e

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// The clipboard bridge through the real client on a real terminal: text the lease copies with OSC 52 reaches a (fake) clipboard tool on this machine, and
// the sequence itself still reaches the terminal.
func TestClipboardBridge(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the test uses a fake xclip on a Linux PATH")
	}
	tools, toolbox := os.Getenv("BERTH_TOOLS"), os.Getenv("BERTH_TOOLBOX")
	if tools == "" || toolbox == "" {
		t.Skip("set BERTH_TOOLS and BERTH_TOOLBOX to images loaded into the cluster")
	}
	t.Cleanup(setPolicy(t, toolsPolicy(tools, toolbox)))
	t.Setenv("BERTH_IMAGE", "")
	name := "clip-lease"
	must(t, berth(nil, "", "up", "debian13", "--name", name, "--no-aws"), "up")
	t.Cleanup(func() { berth(nil, "", "down", name) })

	// a fake xclip first on PATH, and an environment in which berth picks it: no Wayland, an X display
	fakeBin := t.TempDir()
	clip := filepath.Join(t.TempDir(), "clipboard")
	script := "#!/bin/sh\ncat > '" + clip + "'\n"
	if err := os.WriteFile(filepath.Join(fakeBin, "xclip"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	withTool := []string{"PATH=" + fakeBin + ":" + os.Getenv("PATH"), "DISPLAY=:0", "WAYLAND_DISPLAY="}
	sentinel := func() { _ = os.Remove(clip) }
	wait := func(want string) bool {
		for i := 0; i < 40; i++ {
			if b, err := os.ReadFile(clip); err == nil && string(b) == want {
				return true
			}
			time.Sleep(100 * time.Millisecond)
		}
		return false
	}
	osc := func(text string) string {
		return "\x1b]52;c;" + base64.StdEncoding.EncodeToString([]byte(text)) + "\x07"
	}

	t.Run("a command with a terminal", func(t *testing.T) {
		sentinel()
		cmd := `printf '\033]52;c;%s\a' "$(printf 'héllo from the lease' | base64 -w0)"; echo done-marker`
		out, code := ptyRunEnv(t, withTool, []string{"exec", name, "sh", "-c", cmd}, nil)
		if code != 0 {
			t.Fatalf("exit %d:\n%s", code, out)
		}
		if !wait("héllo from the lease") {
			b, _ := os.ReadFile(clip)
			t.Fatalf("the clipboard tool got %q", b)
		}
		contains(t, out, osc("héllo from the lease"), "the sequence still reaches the terminal, unchanged")
		contains(t, out, "done-marker", "the rest of the output")
	})

	t.Run("an interactive shell, with its banner", func(t *testing.T) {
		sentinel()
		keys := []string{`printf '\033]52;c;%s\a' "$(printf 'copied in the shell' | base64 -w0)"` + "\r", "exit\r"}
		out, _ := ptyRunEnv(t, withTool, []string{"exec", name}, keys)
		if !wait("copied in the shell") {
			b, _ := os.ReadFile(clip)
			t.Fatalf("the clipboard tool got %q\n%s", b, out)
		}
		contains(t, out, "\x1b]52;c;", "the sequence still reaches the terminal")
	})

	t.Run("a read request is never answered or copied", func(t *testing.T) {
		sentinel()
		out, _ := ptyRunEnv(t, withTool, []string{"exec", name, "sh", "-c", `printf '\033]52;c;?\a'; echo read-sent`}, nil)
		contains(t, out, "read-sent", "the command ran")
		time.Sleep(500 * time.Millisecond)
		if b, err := os.ReadFile(clip); err == nil {
			t.Fatalf("a read request wrote to the clipboard: %q", b)
		}
	})

	t.Run("off leaves it to the terminal", func(t *testing.T) {
		sentinel()
		cmd := `printf '\033]52;c;%s\a' "$(printf 'not for the clipboard' | base64 -w0)"; echo off-done`
		out, _ := ptyRunEnv(t, append([]string{"BERTH_CLIPBOARD=off"}, withTool...), []string{"exec", name, "sh", "-c", cmd}, nil)
		contains(t, out, "off-done", "the command ran")
		contains(t, out, osc("not for the clipboard"), "the sequence is still passed through")
		time.Sleep(500 * time.Millisecond)
		if b, err := os.ReadFile(clip); err == nil {
			t.Fatalf("clipboard: off still wrote %q", b)
		}
	})

	t.Run("no clipboard tool says so once", func(t *testing.T) {
		empty := t.TempDir()
		env := []string{"PATH=" + empty, "DISPLAY=", "WAYLAND_DISPLAY="}
		cmd := `for i in 1 2 3; do printf '\033]52;c;%s\a' "$(printf 'x' | base64 -w0)"; done; echo none-done`
		out, code := ptyRunEnv(t, env, []string{"exec", name, "sh", "-c", cmd}, nil)
		if code != 0 {
			t.Fatalf("exit %d:\n%s", code, out)
		}
		contains(t, out, "none-done", "the command ran")
		if n := strings.Count(out, "no clipboard tool was found here"); n != 1 {
			t.Fatalf("the note must appear exactly once, saw %d:\n%s", n, out)
		}
	})
}
