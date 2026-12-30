//go:build e2e

package e2e

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/creack/pty"
)

// toolsPolicy is the policy of the tools tests: the overlay, the toolbox and bare Debian and Alpine images.
func toolsPolicy(tools, toolbox string) string {
	const debian, alpine = "public.ecr.aws/docker/library/debian:13", "public.ecr.aws/docker/library/alpine:3.22"
	return fmt.Sprintf(`
overlay: {image: %s}
toolbox: {image: %s}
tiers:
  small: {cpu: "1", memory: 1Gi}
images:
  debian13:  {image: %s, tier: small, tiers: [small]}
  alpine322: {image: %s, tier: small, tiers: [small]}
classes:
  human: {}
`, tools, toolbox, debian, alpine)
}

// A lease on an image without bash (a bare Alpine, --tools none): everything berth does inside a lease has to work with sh alone.
//
//	BERTH_TOOLS=berth-tools:dev-... BERTH_TOOLBOX=berth-toolbox:dev-... BERTH_CONTEXT=kind-... go test -tags e2e ./e2e/ -run TestALeaseWithoutBash -v
func TestALeaseWithoutBash(t *testing.T) {
	tools, toolbox := os.Getenv("BERTH_TOOLS"), os.Getenv("BERTH_TOOLBOX")
	if tools == "" || toolbox == "" {
		t.Skip("set BERTH_TOOLS and BERTH_TOOLBOX to images loaded into the cluster")
	}
	t.Cleanup(setPolicy(t, toolsPolicy(tools, toolbox)))
	t.Setenv("BERTH_IMAGE", "")

	must(t, berth(nil, "", "up", "alpine322", "--name", "nb1", "--tools", "none", "--no-aws"), "up alpine322 --tools none")
	t.Cleanup(func() { berth(nil, "", "down", "nb1") })
	if r := berth(nil, "", "exec", "nb1", "sh", "-c", "command -v bash"); r.code == 0 {
		t.Fatalf("this test needs a lease without bash: %+v", r)
	}
	contains(t, must(t, berth(nil, "", "ps"), "ps").out, "nb1", "ps lists the lease")

	// detached jobs: start, top, logs, wait with the job's exit code, kill
	id := strings.TrimSpace(must(t, berth(nil, "", "exec", "-d", "nb1", "sh", "-c", "echo job-out; sleep 1; exit 5"), "exec -d").out)
	if r := berth(nil, "", "wait", "nb1", id); r.code != 5 {
		t.Errorf("wait: want the job's exit code 5, got %+v", r)
	}
	contains(t, must(t, berth(nil, "", "logs", "nb1", id), "logs").out, "job-out", "logs of a finished job")
	top := must(t, berth(nil, "", "top", "nb1"), "top").out
	contains(t, top, "exited 5", "top shows the finished job")
	contains(t, top, "shells and commands open", "top counts the sessions")
	id2 := strings.TrimSpace(must(t, berth(nil, "", "exec", "-d", "nb1", "sleep", "300"), "exec -d sleep").out)
	contains(t, must(t, berth(nil, "", "top", "nb1"), "top").out, "running", "top shows a running job")
	if r := berth(nil, "", "kill", "nb1", id2); r.code != 0 {
		t.Errorf("kill: %+v", r)
	}
	if r := berth(nil, "", "wait", "nb1", id2); r.code != 143 {
		t.Errorf("a killed job exits 143: %+v", r)
	}
	if r := berth(nil, "", "logs", "nb1", "99"); r.code == 0 || !strings.Contains(r.err, "no job 99") {
		t.Errorf("logs of a job that does not exist: %+v", r)
	}
	r := must(t, berth(nil, "", "exec", "-d", "nb1", "sh", "-c", "echo 'two words' \"it's\"; pwd"), "a job with quoting")
	must(t, berth(nil, "", "wait", "nb1", strings.TrimSpace(r.out)), "wait")
	contains(t, must(t, berth(nil, "", "logs", "nb1"), "logs of the latest job").out, "two words it's", "the latest job's output")

	// cp in both directions
	dir := t.TempDir()
	src := filepath.Join(dir, "src")
	os.MkdirAll(filepath.Join(src, "sub dir"), 0o755)
	os.WriteFile(filepath.Join(src, "a.txt"), []byte("hello"), 0o640)
	os.WriteFile(filepath.Join(src, "sub dir", "b.txt"), []byte("nested"), 0o644)
	must(t, berth(nil, "", "cp", src, "nb1:work/"), "cp up")
	contains(t, must(t, berth(nil, "", "exec", "nb1", "sh", "-c", "cat work/src/a.txt work/src/'sub dir'/b.txt"), "listing").out, "hellonested", "uploaded files")
	must(t, berth(nil, "", "cp", "nb1:work/src", filepath.Join(dir, "back")), "cp down")
	if b, err := os.ReadFile(filepath.Join(dir, "back", "sub dir", "b.txt")); err != nil || string(b) != "nested" {
		t.Errorf("downloaded file: %q %v", b, err)
	}
	// from inside the directory, as in `berth cp . LEASE:path`, and with ~
	must(t, berth(nil, "", "exec", "nb1", "sh", "-c", "mkdir -p ~/dl && echo home-file > ~/dl/h.txt"), "a file in the home")
	must(t, berth(nil, "", "cp", "nb1:~/dl/h.txt", filepath.Join(dir, "h.txt")), "cp down from ~")
	if b, _ := os.ReadFile(filepath.Join(dir, "h.txt")); strings.TrimSpace(string(b)) != "home-file" {
		t.Errorf("a file from ~: %q", b)
	}
	if r := berth(nil, "", "cp", filepath.Join(dir, "src"), "nb1:/proc/nope/x"); r.code == 0 {
		t.Errorf("an impossible destination must fail: %+v", r)
	}

	// an interactive shell with no command: the banner, then sh
	cmd := exec.Command(bin, "exec", "nb1")
	cmd.Env = append(os.Environ(), "BERTH_CONTEXT="+kubeCtx, "BERTH_USER="+principal, "BERTH_GRACE=90")
	f, err := pty.Start(cmd)
	if err != nil {
		t.Skip("no pty: ", err)
	}
	defer f.Close()
	var buf bytes.Buffer
	go io.Copy(&buf, f)
	time.Sleep(4 * time.Second)
	f.Write([]byte("echo marker-$((6*7)); echo shell=$0; exit 3\n"))
	err = cmd.Wait()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	}
	out := buf.String()
	contains(t, out, "── berth lease nb1", "the banner")
	contains(t, out, "marker-42", "the shell ran the command")
	if strings.Contains(out, "not found") || strings.Contains(out, "executable file not found") {
		t.Errorf("no bash on this lease, and berth must not need it:\n%s", out)
	}
	if code != 3 {
		t.Errorf("the shell's exit code must be kept: %d\n%s", code, out)
	}
	must(t, berth(nil, "", "down", "nb1"), "down")
}

// $HOME/.local/bin is on PATH in every way of running something in a lease, before it exists and once it does: where `uv tool install`, pipx and
// `pip install --user` put commands.
func TestTheLocalBinIsOnThePath(t *testing.T) {
	tools, toolbox := os.Getenv("BERTH_TOOLS"), os.Getenv("BERTH_TOOLBOX")
	if tools == "" || toolbox == "" {
		t.Skip("set BERTH_TOOLS and BERTH_TOOLBOX to images loaded into the cluster")
	}
	t.Cleanup(setPolicy(t, toolsPolicy(tools, toolbox)))
	t.Setenv("BERTH_IMAGE", "")
	drop := `mkdir -p "$HOME/.local/bin" && printf '#!/bin/sh\necho hi-from-local-bin\n' > "$HOME/.local/bin/hello-lb" && chmod +x "$HOME/.local/bin/hello-lb"`
	for _, img := range []string{"debian13", "alpine322"} {
		t.Run(img, func(t *testing.T) {
			name := "lb-" + img
			must(t, berth(nil, "", "up", img, "--name", name, "--no-aws"), "up "+img)
			t.Cleanup(func() { berth(nil, "", "down", name) })
			// the directory is on PATH before it exists, once
			contains(t, must(t, berth(nil, "", "exec", name, "sh", "-c", `echo "$PATH"`), "PATH").out, "/.local/bin", "berth exec: PATH has .local/bin")
			if r := berth(nil, "", "exec", name, "hello-lb"); r.code == 0 {
				t.Fatalf("hello-lb must not exist yet: %+v", r)
			}
			must(t, berth(nil, "", "exec", name, "sh", "-c", drop), "drop a command into ~/.local/bin")
			// found after the fact: exec, login shells, a detached job
			contains(t, must(t, berth(nil, "", "exec", name, "hello-lb"), "exec hello-lb").out, "hi-from-local-bin", "berth exec CMD")
			contains(t, must(t, berth(nil, "", "exec", name, "sh", "-lc", "hello-lb"), "sh -l").out, "hi-from-local-bin", "an sh login shell")
			contains(t, must(t, berth(nil, "", "exec", name, "bash", "-lc", "hello-lb"), "bash -l").out, "hi-from-local-bin", "a bash login shell (the tool)")
			contains(t, must(t, berth(nil, "", "exec", name, "zsh", "-lc", "hello-lb"), "zsh -l").out, "hi-from-local-bin", "a zsh login shell (the tool)")
			id := strings.TrimSpace(must(t, berth(nil, "", "exec", "-d", name, "hello-lb"), "exec -d").out)
			must(t, berth(nil, "", "wait", name, id), "wait")
			contains(t, must(t, berth(nil, "", "logs", name, id), "logs").out, "hi-from-local-bin", "a detached job")
			// once on PATH, in a login shell too (the profile snippet and berth-session both run)
			for _, sh := range [][]string{{"sh", "-lc"}, {"bash", "-lc"}, {"zsh", "-lc"}} {
				out := must(t, berth(nil, "", "exec", name, sh[0], sh[1], `echo "$PATH" | tr : '\n' | grep -c '/\.local/bin$'`), sh[0]+" PATH").out
				if strings.TrimSpace(out) != "1" {
					t.Errorf("%s: .local/bin is on PATH %q times, want once", sh[0], strings.TrimSpace(out))
				}
			}
			// the tool's own tools come first, then ~/.local/bin, before the image's PATH
			order := must(t, berth(nil, "", "exec", name, "sh", "-lc", `case ":$PATH:" in *":/opt/berth-tools/git/bin:"*":$HOME/.local/bin:"*) echo order-ok;; *) echo "$PATH";; esac`), "PATH order")
			contains(t, order.out, "order-ok", "tools, then ~/.local/bin")
			// berth run: a new lease where the directory does not exist at the start
			r := must(t, berth(nil, "", "run", "--no-aws", img, "sh", "-c", drop+` && hello-lb`), "berth run")
			contains(t, r.out, "hi-from-local-bin", "berth run finds a command dropped into ~/.local/bin")
		})
	}
	// `uv tool install` puts the command there (uv is a default tool)
	name := "lb-uv"
	must(t, berth(nil, "", "up", "debian13", "--name", name, "--no-aws"), "up for uv tool")
	t.Cleanup(func() { berth(nil, "", "down", name) })
	must(t, berth(nil, "", "exec", name, "uv", "tool", "install", "--quiet", "cowsay"), "uv tool install cowsay")
	contains(t, must(t, berth(nil, "", "exec", name, "cowsay", "-t", "berth"), "the installed command").out, "berth", "a command installed by uv tool install is found")
	contains(t, must(t, berth(nil, "", "exec", name, "sh", "-lc", "cowsay -t berth"), "login").out, "berth", "and in a login shell")
}

// ptyRun runs the berth binary on a pseudo-terminal, types the keys one by one and returns what it drew and the exit code.
// ansiCodes matches the colour and cursor codes a full-screen program draws with, so its screen can be read as words.
var ansiCodes = regexp.MustCompile(`\x1b\[[0-9;?]*[a-zA-Z]|\x1b\(B|\x1b[=>]`)

func ptyRun(t *testing.T, args []string, keys []string) (string, int) {
	t.Helper()
	return ptyRunEnv(t, nil, args, keys)
}

// ptyRunEnv is ptyRun with more environment variables (they come last, so they win).
func ptyRunEnv(t *testing.T, env []string, args []string, keys []string) (string, int) {
	t.Helper()
	cmd := exec.Command(bin, args...)
	cmd.Env = append(append(os.Environ(), "BERTH_CONTEXT="+kubeCtx, "BERTH_USER="+principal, "BERTH_GRACE=90", "TERM=xterm-256color"), env...)
	f, err := pty.Start(cmd)
	if err != nil {
		t.Skip("no pty: ", err)
	}
	defer f.Close()
	var buf bytes.Buffer
	go io.Copy(&buf, f)
	time.Sleep(3 * time.Second)
	for _, k := range keys {
		f.Write([]byte(k))
		time.Sleep(700 * time.Millisecond)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err = <-done:
	case <-time.After(40 * time.Second):
		cmd.Process.Kill()
		t.Errorf("%v did not end: %s", args, buf.String())
		return buf.String(), 124
	}
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	}
	return buf.String(), code
}

// The editors and htop on a real terminal through berth exec: type, save, quit, and the file in the lease holds the text (nano, vim, vi, micro); htop draws and quits on q. On a bare Debian and a bare Alpine.
func TestEditorsOnAPty(t *testing.T) {
	tools, toolbox := os.Getenv("BERTH_TOOLS"), os.Getenv("BERTH_TOOLBOX")
	if tools == "" || toolbox == "" {
		t.Skip("set BERTH_TOOLS and BERTH_TOOLBOX to images loaded into the cluster")
	}
	t.Cleanup(setPolicy(t, toolsPolicy(tools, toolbox)))
	t.Setenv("BERTH_IMAGE", "")
	for _, img := range []string{"debian13", "alpine322"} {
		t.Run(img, func(t *testing.T) {
			name := "ed-" + img
			must(t, berth(nil, "", "up", img, "--name", name, "--no-aws"), "up "+img)
			t.Cleanup(func() { berth(nil, "", "down", name) })
			for _, c := range []struct {
				cmd  []string
				keys []string
			}{
				{[]string{"nano", "e-nano.txt"}, []string{"typed-in-nano", "\x0f", "\r", "\x18"}},
				{[]string{"vim", "e-vim.txt"}, []string{"ityped-in-vim", "\x1b", ":wq\r"}},
				{[]string{"vi", "e-vi.txt"}, []string{"ityped-in-vi", "\x1b", ":wq\r"}},
				{[]string{"micro", "e-micro.txt"}, []string{"typed-in-micro", "\x13", "\x11"}},
			} {
				out, code := ptyRun(t, append([]string{"exec", name}, c.cmd...), c.keys)
				if code != 0 {
					t.Errorf("%v exited %d:\n%s", c.cmd, code, out)
				}
				if strings.Contains(strings.ToLower(out), "error opening terminal") || strings.Contains(strings.ToLower(out), "unknown terminal") {
					t.Errorf("%v: a terminal complaint:\n%s", c.cmd, out)
				}
				got := must(t, berth(nil, "", "exec", name, "cat", c.cmd[1]), "cat "+c.cmd[1]).out
				contains(t, got, "typed-in-"+strings.TrimSuffix(strings.TrimPrefix(c.cmd[1], "e-"), ".txt"), c.cmd[0]+" saved the text")
			}
			// htop on a pty: it draws its screen (the PID and CPU columns), lists the lease's own processes, and quits on q with exit code 0
			hout, hcode := ptyRun(t, []string{"exec", name, "htop"}, []string{"q"})
			if hcode != 0 {
				t.Errorf("htop exited %d:\n%s", hcode, hout)
			}
			screen := ansiCodes.ReplaceAllString(hout, "")
			for _, want := range []string{"PID", "USER", "CPU%", "Command", "Tasks:"} {
				contains(t, screen, want, "htop's screen")
			}
			if strings.Contains(strings.ToLower(hout), "error opening terminal") || strings.Contains(strings.ToLower(hout), "unknown terminal") {
				t.Errorf("htop: a terminal complaint:\n%s", hout)
			}
			// and the shells on a pty: bash and zsh, a login shell each, as `berth exec LEASE bash -l` starts them
			for _, sh := range []string{"bash", "zsh"} {
				out, code := ptyRun(t, []string{"exec", name, sh, "-l"}, []string{"echo " + sh + "-$((6*7))\r", "exit 4\r"})
				contains(t, out, sh+"-42", sh+" ran the command")
				if code != 4 {
					t.Errorf("%s -l: the exit code must be kept: %d\n%s", sh, code, out)
				}
				for _, bad := range []string{"newuser", "new-user", "Z Shell configuration function", "can't find terminal", "unknown terminal"} {
					if strings.Contains(out, bad) {
						t.Errorf("%s -l: %q on the screen:\n%s", sh, bad, out)
					}
				}
			}
		})
	}
}
