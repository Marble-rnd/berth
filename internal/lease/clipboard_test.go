package lease

import (
	"bytes"
	"context"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/Marble-rnd/berth/internal/config"
)

// fakeXclip puts a fake xclip first on PATH; it records what it was given on stdin and its arguments.
func fakeXclip(t *testing.T) (textFile, argsFile string) {
	t.Helper()
	dir := t.TempDir()
	textFile, argsFile = filepath.Join(dir, "text"), filepath.Join(dir, "args")
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> '" + argsFile + "'\ncat > '" + textFile + "'\n"
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "xclip"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	return textFile, argsFile
}

func withDelegation(t *testing.T, m *Manager, yaml string) {
	t.Helper()
	cm := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: DelegationName, Namespace: testNS}, Data: map[string]string{"delegation.yaml": yaml}}
	if _, err := m.KC.CS.CoreV1().ConfigMaps(testNS).Create(context.Background(), cm, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
}

func getenvOf(vars map[string]string) func(string) string {
	return func(k string) string { return vars[k] }
}

func osc(text string) string {
	return "\x1b]52;c;" + base64.StdEncoding.EncodeToString([]byte(text)) + "\x07"
}

func TestAnInteractiveSessionCopiesWhatTheLeaseCopies(t *testing.T) {
	textFile, argsFile := fakeXclip(t)
	m := newMgr(t, nil)
	m.Getenv = getenvOf(map[string]string{"DISPLAY": ":0"})
	var terminal bytes.Buffer
	w, done := m.clipboardOut(context.Background(), &terminal)
	stream := "prompt$ " + osc("copied from the lease ✓") + "next\r\n"
	if _, err := w.Write([]byte(stream)); err != nil {
		t.Fatal(err)
	}
	done()
	if got, _ := os.ReadFile(textFile); string(got) != "copied from the lease ✓" {
		t.Fatalf("clipboard got %q", got)
	}
	// the clipboard first, then the primary selection (Shift+Insert and middle-click paste that one in VTE terminals)
	if a, _ := os.ReadFile(argsFile); string(a) != "-selection clipboard\n-selection primary\n" {
		t.Fatalf("xclip was run with %q", a)
	}
	if terminal.String() != stream {
		t.Fatalf("the terminal must still get the sequence, unchanged: %q", terminal.String())
	}
}

func TestClipboardOffLeavesTheStreamAlone(t *testing.T) {
	textFile, _ := fakeXclip(t)
	for name, tc := range map[string]struct{ env, cfg string }{
		"env":    {"off", ""},
		"config": {"", "clipboard: off\n"},
	} {
		t.Run(name, func(t *testing.T) {
			m := newMgr(t, nil)
			m.Getenv = getenvOf(map[string]string{"DISPLAY": ":0", "BERTH_CLIPBOARD": tc.env})
			if tc.cfg != "" {
				withDelegation(t, m, tc.cfg)
			}
			var terminal bytes.Buffer
			w, done := m.clipboardOut(context.Background(), &terminal)
			if w != &terminal {
				t.Fatal("off must return the writer unchanged")
			}
			_, _ = w.Write([]byte(osc("secret")))
			done()
			if _, err := os.Stat(textFile); err == nil {
				t.Fatal("the clipboard was written although it is off")
			}
		})
	}
}

func TestTheEnvironmentBeatsTheConfig(t *testing.T) {
	textFile, _ := fakeXclip(t)
	m := newMgr(t, nil)
	m.Getenv = getenvOf(map[string]string{"DISPLAY": ":0", "BERTH_CLIPBOARD": "auto"})
	withDelegation(t, m, "clipboard: off\n")
	var terminal bytes.Buffer
	w, done := m.clipboardOut(context.Background(), &terminal)
	_, _ = w.Write([]byte(osc("env wins")))
	done()
	if got, _ := os.ReadFile(textFile); string(got) != "env wins" {
		t.Fatalf("clipboard got %q", got)
	}
}

func TestAnUnknownClipboardValueWarnsAndUsesAuto(t *testing.T) {
	m := newMgr(t, nil)
	m.Getenv = getenvOf(map[string]string{"BERTH_CLIPBOARD": "maybe"})
	var terminal bytes.Buffer
	w, done := m.clipboardOut(context.Background(), &terminal)
	done()
	if w == &terminal {
		t.Fatal("an unknown value means auto, which wraps the writer")
	}
	if e := m.Err.(*bytes.Buffer).String(); !strings.Contains(e, "BERTH_CLIPBOARD") || !strings.Contains(e, "using auto") {
		t.Fatalf("warning: %q", e)
	}
}

func TestInfoSaysWhatTheClipboardWillDo(t *testing.T) {
	fakeXclip(t)
	m := newMgr(t, nil)
	m.Getenv = getenvOf(map[string]string{"DISPLAY": ":0"})
	if l := m.clipboardLine(&config.Delegation{}); l != "auto (xclip)" {
		t.Fatalf("got %q", l)
	}
	m.Getenv = getenvOf(map[string]string{"DISPLAY": ":0", "BERTH_CLIPBOARD": "off"})
	if l := m.clipboardLine(&config.Delegation{}); !strings.HasPrefix(l, "off") {
		t.Fatalf("got %q", l)
	}
	m.Getenv = getenvOf(map[string]string{"DISPLAY": ":0"})
	if l := m.clipboardLine(&config.Delegation{Clipboard: "off"}); !strings.HasPrefix(l, "off") {
		t.Fatalf("got %q", l)
	}
	// nothing to copy with: no display, not macOS, not WSL
	t.Setenv("PATH", t.TempDir())
	m.Getenv = getenvOf(nil)
	if l := m.clipboardLine(&config.Delegation{}); !strings.Contains(l, "no clipboard tool") {
		t.Fatalf("got %q", l)
	}
	if l := m.clipboardLine(&config.Delegation{Clipboard: "maybe"}); !strings.Contains(l, "not one of") {
		t.Fatalf("a bad config value must show a warning: %q", l)
	}
}
