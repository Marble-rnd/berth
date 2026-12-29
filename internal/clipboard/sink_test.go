package clipboard

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func fakeEnv(goos string, vars map[string]string, tools []string, proc string) Env {
	return Env{
		Getenv: func(k string) string { return vars[k] },
		LookPath: func(p string) (string, error) {
			for _, t := range tools {
				if t == p {
					return "/fake/" + p, nil
				}
			}
			return "", os.ErrNotExist
		},
		GOOS:        goos,
		ProcVersion: func() string { return proc },
	}
}

func TestDetect(t *testing.T) {
	all := []string{"pbcopy", "wl-copy", "xclip", "xsel", "clip.exe"}
	for _, tc := range []struct {
		name  string
		env   Env
		want  string
		wantA []string
	}{
		{"mac", fakeEnv("darwin", nil, all, ""), "pbcopy", []string{"pbcopy"}},
		{"mac without pbcopy", fakeEnv("darwin", nil, nil, ""), "", nil},
		{"wayland", fakeEnv("linux", map[string]string{"WAYLAND_DISPLAY": "wayland-0", "DISPLAY": ":0"}, all, ""), "wl-copy", []string{"wl-copy"}},
		{"wayland without wl-copy falls to X", fakeEnv("linux", map[string]string{"WAYLAND_DISPLAY": "wayland-0", "DISPLAY": ":0"}, []string{"xclip"}, ""), "xclip", []string{"xclip", "-selection", "clipboard"}},
		{"x11 xclip", fakeEnv("linux", map[string]string{"DISPLAY": ":0"}, all, ""), "xclip", []string{"xclip", "-selection", "clipboard"}},
		{"x11 xsel", fakeEnv("linux", map[string]string{"DISPLAY": ":0"}, []string{"xsel"}, ""), "xsel", []string{"xsel", "--clipboard", "--input"}},
		{"x11 with no tool", fakeEnv("linux", map[string]string{"DISPLAY": ":0"}, nil, ""), "", nil},
		{"wsl", fakeEnv("linux", nil, []string{"clip.exe"}, "Linux version 5.15 (Microsoft@Microsoft.com)"), "clip.exe", []string{"clip.exe"}},
		{"wsl2 lowercase", fakeEnv("linux", nil, []string{"clip.exe"}, "Linux version 5.15.90.1-microsoft-standard-WSL2"), "clip.exe", []string{"clip.exe"}},
		{"plain linux, no display", fakeEnv("linux", nil, all, "Linux version 6.1 debian"), "", nil},
		{"clip.exe off WSL is not used", fakeEnv("linux", nil, []string{"clip.exe"}, "Linux version 6.1 debian"), "", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := Detect(tc.env)
			if tc.want == "" {
				if s != nil {
					t.Fatalf("want no sink, got %v", s)
				}
				return
			}
			if s == nil || s.Name != tc.want || strings.Join(s.Argv, " ") != strings.Join(tc.wantA, " ") {
				t.Fatalf("got %+v, want %s %v", s, tc.want, tc.wantA)
			}
		})
	}
}

// fakeTool writes a script that copies its stdin into out (and sleeps first if asked), and puts it first on PATH.
func fakeTool(t *testing.T, name, out string, sleep string) {
	t.Helper()
	dir := t.TempDir()
	script := "#!/bin/sh\n" + sleep + "cat > '" + out + "'\n"
	if err := os.WriteFile(filepath.Join(dir, name), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
}

func TestCopierPutsTheTextOnTheClipboard(t *testing.T) {
	out := filepath.Join(t.TempDir(), "clip")
	fakeTool(t, "fakeclip", out, "")
	c := NewCopier(&Sink{Name: "fakeclip", Argv: []string{"fakeclip"}}, nil)
	c.Copy([]byte("héllo\nsecond line"))
	c.Close()
	b, err := os.ReadFile(out)
	if err != nil || string(b) != "héllo\nsecond line" {
		t.Fatalf("clipboard got %q, %v", b, err)
	}
}

// On Linux the text goes to the primary selection as well (Shift+Insert and middle-click paste it in VTE terminals).
func TestLinuxSinksAlsoSetThePrimarySelection(t *testing.T) {
	all := []string{"wl-copy", "xclip", "xsel"}
	for _, tc := range []struct {
		name string
		env  Env
		want string
	}{
		{"wayland", fakeEnv("linux", map[string]string{"WAYLAND_DISPLAY": "wayland-0"}, all, ""), "wl-copy --primary"},
		{"xclip", fakeEnv("linux", map[string]string{"DISPLAY": ":0"}, []string{"xclip"}, ""), "xclip -selection primary"},
		{"xsel", fakeEnv("linux", map[string]string{"DISPLAY": ":0"}, []string{"xsel"}, ""), "xsel --primary --input"},
	} {
		s := Detect(tc.env)
		if s == nil || len(s.Extra) != 1 || strings.Join(s.Extra[0], " ") != tc.want {
			t.Fatalf("%s: extra = %+v, want %q", tc.name, s, tc.want)
		}
	}
	for _, e := range []Env{fakeEnv("darwin", nil, []string{"pbcopy"}, ""), fakeEnv("linux", nil, []string{"clip.exe"}, "Linux microsoft")} {
		if s := Detect(e); s == nil || len(s.Extra) != 0 {
			t.Fatalf("a single-clipboard platform must have no extra run: %+v", s)
		}
	}
}

func TestEachRunOfASinkGetsTheText(t *testing.T) {
	dir := t.TempDir()
	out1, out2 := filepath.Join(dir, "one"), filepath.Join(dir, "two")
	fakeTool(t, "fakeclip", out1, "")
	fakeTool(t, "fakeprimary", out2, "")
	c := NewCopier(&Sink{Name: "fakeclip", Argv: []string{"fakeclip"}, Extra: [][]string{{"fakeprimary"}}}, nil)
	c.Copy([]byte("both"))
	c.Close()
	for _, f := range []string{out1, out2} {
		if b, err := os.ReadFile(f); err != nil || string(b) != "both" {
			t.Fatalf("%s got %q, %v", f, b, err)
		}
	}
}

func TestACopyNeverBlocksTheStream(t *testing.T) {
	out := filepath.Join(t.TempDir(), "clip")
	fakeTool(t, "slowclip", out, "sleep 5\n")
	c := NewCopier(&Sink{Name: "slowclip", Argv: []string{"slowclip"}}, nil)
	c.timeout = 300 * time.Millisecond

	var fwd strings.Builder
	w := &Writer{W: &fwd, S: NewScanner(c.Copy)}
	start := time.Now()
	for i := 0; i < 50; i++ {
		if _, err := w.Write([]byte(seq("c", "text", "\x07") + "more output\n")); err != nil {
			t.Fatal(err)
		}
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("50 copy requests held the stream for %v", d)
	}
	if strings.Count(fwd.String(), "more output") != 50 {
		t.Fatal("output lost")
	}
	closed := make(chan struct{})
	go func() { c.Close(); close(closed) }()
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("Close did not return: the tool's timeout is not applied")
	}
}

func TestOnlyTheNewestWaitingRequestIsKept(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "log")
	// the first call is slow, so the next ones queue up while it runs
	toolDir := t.TempDir()
	script := "#!/bin/sh\nt=$(cat)\nprintf '%s\\n' \"$t\" >> '" + log + "'\nsleep 0.3\n"
	if err := os.WriteFile(filepath.Join(toolDir, "logclip"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", toolDir+":"+os.Getenv("PATH"))
	c := NewCopier(&Sink{Name: "logclip", Argv: []string{"logclip"}}, nil)
	c.Copy([]byte("first"))
	time.Sleep(100 * time.Millisecond) // first is running now
	c.Copy([]byte("second"))
	c.Copy([]byte("third"))
	c.Copy([]byte("fourth"))
	c.Close()
	b, _ := os.ReadFile(log)
	got := strings.Fields(string(b))
	if len(got) != 2 || got[0] != "first" || got[1] != "fourth" {
		t.Fatalf("copies run: %v (want first, then only the newest waiting one)", got)
	}
}

func TestNoToolSaysSoOnce(t *testing.T) {
	resetNoteForTest()
	var mu sync.Mutex
	var notes []string
	c := NewCopier(nil, func(s string) { mu.Lock(); notes = append(notes, s); mu.Unlock() })
	for i := 0; i < 5; i++ {
		c.Copy([]byte("x"))
	}
	c.Close()
	// a second session in the same process stays quiet
	c2 := NewCopier(nil, func(s string) { mu.Lock(); notes = append(notes, s); mu.Unlock() })
	c2.Copy([]byte("y"))
	c2.Close()
	if len(notes) != 1 || notes[0] != NoToolNote {
		t.Fatalf("notes: %q", notes)
	}
	if strings.Contains(notes[0], "x") && strings.Contains(notes[0], "copied x") {
		t.Fatal("the text must never be in a message")
	}
}

func TestCopyAfterCloseIsIgnored(t *testing.T) {
	c := NewCopier(&Sink{Name: "true", Argv: []string{"true"}}, nil)
	c.Close()
	c.Copy([]byte("late")) // must not panic
	c.Close()
}

// resetNoteForTest lets a test see the once-per-process note again.
func resetNoteForTest() { noteOnce = sync.Once{} }
