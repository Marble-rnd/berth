//go:build e2e

package e2e

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// leaseCount counts the processes in a lease whose command line holds pattern (a sh character class keeps the probe itself out of the count).
func leaseCount(lease, pattern string) string {
	r := berth(nil, "", "exec", lease, "sh", "-c",
		`for p in /proc/[0-9]*/cmdline; do tr '\0' ' ' < $p 2>/dev/null; echo; done | grep -c '`+pattern+`'`)
	return strings.TrimSpace(r.out)
}

// Init steps: commands and scripts run inside the lease when it is ready, after the folders are in place and before "ready:".
//
//	BERTH_TOOLS=berth-tools:dev-... BERTH_TOOLBOX=berth-toolbox:dev-... BERTH_CONTEXT=kind-... go test -tags e2e ./e2e/ -run TestInitSteps -v
func TestInitSteps(t *testing.T) {
	tools, toolbox := os.Getenv("BERTH_TOOLS"), os.Getenv("BERTH_TOOLBOX")
	if tools == "" || toolbox == "" {
		t.Skip("set BERTH_TOOLS and BERTH_TOOLBOX to images loaded into the cluster")
	}
	t.Cleanup(setPolicy(t, toolsPolicy(tools, toolbox)))
	t.Setenv("BERTH_IMAGE", "")

	dir := t.TempDir()
	proj := filepath.Join(dir, "proj")
	writeFiles(t, proj, map[string]string{"marker.txt": "marker-v1"})
	shebang := filepath.Join(dir, "with-shebang.sh")
	plain := filepath.Join(dir, "plain.sh")
	writeFiles(t, dir, map[string]string{
		"with-shebang.sh": "#!/bin/sh\necho shebang-script-ran; echo \"cmdline: $(tr '\\0' ' ' < /proc/$$/cmdline)\"\n",
		"plain.sh":        "echo plain-script-ran SCRIPT-TEXT-MARKER-4f2a\necho \"cmdline: $(tr '\\0' ' ' < /proc/$$/cmdline)\"\n",
	})
	if err := os.Chmod(shebang, 0o644); err != nil { // the script need not be executable on the laptop
		t.Fatal(err)
	}

	cfgFile := filepath.Join(t.TempDir(), "cfg.yaml")
	setConfig := func(raw string) {
		t.Helper()
		if err := os.WriteFile(cfgFile, []byte(raw), 0o644); err != nil {
			t.Fatal(err)
		}
		must(t, berth(nil, "", "config", cfgFile), "config")
	}
	t.Cleanup(func() { setConfig("") })
	baseCfg := fmt.Sprintf(`
env:
  - { name: INIT_PROBE }
sync:
  - { src: %s, dst: synced/proj }
init:
  - { name: hello, run: "echo hello-from-init; echo probe=$INIT_PROBE" }
  - { name: sees-sync, run: "cat synced/proj/marker.txt" }
  - { name: tools, run: "git --version" }
  - { name: skip-me, run: "echo SHOULD-NOT-RUN", creates: /etc/os-release }
  - { name: run-me, run: "echo ran-because-missing", creates: "~/nothing-here" }
`, proj)
	setConfig(baseCfg)

	names := []string{"in1", "in2", "in3", "in4", "in5", "in6", "in7", "in8", "in9", "in10"}
	t.Cleanup(func() { berth(nil, "", append([]string{"down", "-y"}, names...)...) })
	probe := []string{"INIT_PROBE=p4rcel"}

	// --- config steps in order: after sync, before ready; env, tools PATH, creates
	r := must(t, berth(probe, "", "up", "debian13", "--name", "in1", "--no-aws"), "up with config steps")
	for _, want := range []string{
		"hello: hello-from-init", "hello: probe=p4rcel", "sees-sync: marker-v1", "tools: git version",
		"init: hello: ok (", "init: sees-sync: ok (", "init: tools: ok (",
		"init: skip-me: skipped (/etc/os-release exists)", "run-me: ran-because-missing", "init: run-me: ok (",
	} {
		contains(t, r.err, want, "config steps")
	}
	if strings.Contains(r.err, "SHOULD-NOT-RUN") {
		t.Errorf("a step whose creates path exists must be skipped:\n%s", r.err)
	}
	iSync, iHello, iRun, iReady := strings.Index(r.err, "sync: "+proj), strings.Index(r.err, "hello: hello-from-init"), strings.Index(r.err, "run-me: ran-because-missing"), strings.Index(r.err, "ready: berth exec in1")
	if !(iSync >= 0 && iSync < iHello && iHello < iRun && iRun < iReady) {
		t.Errorf("order must be sync, the steps in order, then ready (%d %d %d %d):\n%s", iSync, iHello, iRun, iReady, r.err)
	}
	contains(t, must(t, berth(nil, "", "info"), "info").out, "5 steps run in a lease when it is ready: hello, sees-sync, tools, skip-me, run-me", "berth info lists the steps")
	berth(nil, "", "down", "in1")

	// --- --no-init leaves the config steps out and keeps the flag steps; scripts with and without #!; the text of a script is never in a command line
	r = must(t, berth(probe, "", "up", "debian13", "--name", "in2", "--no-aws", "--no-init",
		"--init", "echo flag-step-one", "--init-file", shebang, "--init-file", plain), "up --no-init with flag steps")
	if strings.Contains(r.err, "hello-from-init") || strings.Contains(r.err, "init: hello") {
		t.Errorf("--no-init must skip the config steps:\n%s", r.err)
	}
	for _, want := range []string{"init[1]: flag-step-one", "init[2]: shebang-script-ran", "init[3]: plain-script-ran SCRIPT-TEXT-MARKER-4f2a",
		"init: init[1]: ok (", "init: init[2]: ok (", "init: init[3]: ok ("} {
		contains(t, r.err, want, "flag steps")
	}
	if strings.Contains(r.err, "cmdline: sh /tmp/berth-init.") == false || strings.Contains(r.err, "cmdline: sh -c") {
		t.Errorf("a step's own command line must be the staged file, never its text:\n%s", r.err)
	}
	if left := strings.TrimSpace(berth(nil, "", "exec", "in2", "sh", "-c", "ls /tmp | grep -c '^berth-init'").out); left != "0" {
		t.Errorf("staged step files and bookkeeping must be removed after the steps, found %s", left)
	}
	berth(nil, "", "down", "in2")

	// --- a failing step is a warning: the lease starts, the last lines of its output come again under the warning
	r = must(t, berth(nil, "", "up", "debian13", "--name", "in3", "--no-aws", "--no-init", "--init", "echo before-the-failure; echo reason-it-failed >&2; exit 3"), "up with a failing step")
	contains(t, r.err, "init: init[1]: failed (exit 3, ", "failure warning")
	contains(t, r.err, "): continuing", "failure warning continues")
	contains(t, r.err, "init: init[1]: last lines of its output:", "tail heading")
	contains(t, r.err, "  reason-it-failed", "tail lines")
	contains(t, r.err, "ready: berth exec in3", "the lease is ready anyway")
	must(t, berth(nil, "", "exec", "in3", "true"), "the lease is usable after a failed step")
	berth(nil, "", "down", "in3")

	// --- a required step that fails stops the start, the lease is kept, exit is non-zero
	r = berth(nil, "", "up", "debian13", "--name", "in4", "--no-aws", "--no-init", "--init", "exit 5", "--init-required")
	if r.code == 0 {
		t.Fatalf("a required failure must fail berth up:\n%s", r.err)
	}
	contains(t, r.err, "it is required, so the start stops", "required message")
	contains(t, r.err, "the lease in4 is kept: berth exec in4", "kept message")
	if strings.Contains(r.err, "ready: berth exec in4") {
		t.Errorf("ready must not be printed:\n%s", r.err)
	}
	must(t, berth(nil, "", "exec", "in4", "true"), "the kept lease can be entered")
	contains(t, must(t, berth(nil, "", "ps"), "ps").out, "in4", "the kept lease is listed")
	berth(nil, "", "down", "in4")

	// --- a step that outlives its limit is ended with everything it started (config timeout: 2s)
	setConfig(`
init:
  - { name: slow, run: "echo slow-started; sleep 53; echo SHOULD-NOT-PRINT", timeout: 2s }
`)
	start := time.Now()
	r = must(t, berth(nil, "", "up", "debian13", "--name", "in5", "--no-aws"), "up with a step that times out")
	contains(t, r.err, "init: slow: timed out after 2s: continuing", "timeout warning")
	if strings.Contains(r.err, "SHOULD-NOT-PRINT") {
		t.Errorf("the step ran past its limit:\n%s", r.err)
	}
	if took := time.Since(start); took > 3*time.Minute {
		t.Errorf("up took %s", took)
	}
	time.Sleep(2 * time.Second)
	if n := leaseCount("in5", "sleep 5[3]"); n != "0" {
		t.Errorf("the step's child process was left running in the lease (%s)", n)
	}
	berth(nil, "", "down", "in5")

	// --- berth run: init before the command, and the command's exit code is still returned
	setConfig("")
	r = berth(nil, "", "run", "--init", "echo prep-step", "--name", "in6", "--no-aws", "debian13", "sh", "-c", "echo main-command; exit 7")
	if r.code != 7 {
		t.Fatalf("berth run must return the command's exit code, got %d\n%s%s", r.code, r.out, r.err)
	}
	contains(t, r.err, "init[1]: prep-step", "init output in run")
	contains(t, r.out, "main-command", "the command's output")

	// --- BERTH_QUIET: nothing for a good step, the warning and the last lines for a bad one
	r = must(t, berth([]string{"BERTH_QUIET=1"}, "", "up", "debian13", "--name", "in7", "--no-aws", "--init", "echo loud-output"), "quiet up")
	if strings.Contains(r.err, "loud-output") || strings.Contains(r.err, "init:") {
		t.Errorf("BERTH_QUIET: a good step prints nothing:\n%s", r.err)
	}
	berth(nil, "", "down", "in7")
	r = must(t, berth([]string{"BERTH_QUIET=1"}, "", "up", "debian13", "--name", "in8", "--no-aws", "--init", "echo quiet-but-failing; exit 2"), "quiet up with a failure")
	contains(t, r.err, "init: init[1]: failed (exit 2, ", "quiet still warns")
	contains(t, r.err, "  quiet-but-failing", "quiet still shows the last lines")
	berth(nil, "", "down", "in8")

	// --- an image with no bash at all: steps run with sh, scripts too
	r = must(t, berth(nil, "", "up", "alpine322", "--tools", "none", "--name", "in9", "--no-aws", "--init", "command -v bash || echo no-bash-here; echo alpine-step-ok", "--init-file", plain), "alpine up")
	contains(t, r.err, "init[1]: no-bash-here", "no bash")
	contains(t, r.err, "init[1]: alpine-step-ok", "step on alpine")
	contains(t, r.err, "init[2]: plain-script-ran", "script on alpine")
	berth(nil, "", "down", "in9")

	// --- a long step counts as a session: a lease with a 15 s idle limit is not ended while a 35 s step runs
	r = must(t, berth([]string{"BERTH_IDLE=15", "BERTH_GRACE=10"}, "", "up", "debian13", "--name", "in10", "--no-aws", "--init", "sleep 35; echo woke-up"), "up with a long step")
	contains(t, r.err, "init[1]: woke-up", "the long step finished")
	must(t, berth(nil, "", "exec", "in10", "true"), "the lease must have survived its idle limit during the step")
	berth(nil, "", "down", "in10")

	// --- bad flags fail before anything is created
	r = berth(nil, "", "up", "debian13", "--name", "in-never", "--init-file", "/no/such/script.sh")
	if r.code == 0 {
		t.Fatalf("a missing --init-file must fail:\n%s", r.err)
	}
	contains(t, r.err, "script /no/such/script.sh does not exist", "missing script")
	if r := berth(nil, "", "exec", "in-never", "true"); r.code == 0 {
		t.Error("no lease may have been created for a bad flag")
	}
}

// Ctrl-C during a step: berth up keeps the lease and says so, and the step is ended in the lease.
//
//	BERTH_TOOLS=berth-tools:dev-... BERTH_TOOLBOX=berth-toolbox:dev-... BERTH_CONTEXT=kind-... go test -tags e2e ./e2e/ -run TestInitCtrlC -v
func TestInitCtrlC(t *testing.T) {
	tools, toolbox := os.Getenv("BERTH_TOOLS"), os.Getenv("BERTH_TOOLBOX")
	if tools == "" || toolbox == "" {
		t.Skip("set BERTH_TOOLS and BERTH_TOOLBOX to images loaded into the cluster")
	}
	t.Cleanup(setPolicy(t, toolsPolicy(tools, toolbox)))
	t.Setenv("BERTH_IMAGE", "")
	t.Cleanup(func() { berth(nil, "", "down", "-y", "ctrlc") })

	cmd := exec.Command(bin, "up", "debian13", "--name", "ctrlc", "--no-aws", "--no-init", "--init", "echo step-started; sleep 51; echo SHOULD-NOT-PRINT")
	cmd.Env = append(os.Environ(), "BERTH_CONTEXT="+kubeCtx, "BERTH_USER="+principal, "BERTH_GRACE=90", "AWS_DEFAULT_PROFILE=")
	pipe, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	var seen strings.Builder
	started := make(chan struct{})
	go func() {
		sc := bufio.NewScanner(pipe)
		closed := false
		for sc.Scan() {
			seen.WriteString(sc.Text() + "\n")
			if !closed && strings.Contains(sc.Text(), "init[1]: step-started") {
				closed = true
				close(started)
			}
		}
	}()
	select {
	case <-started:
	case <-time.After(4 * time.Minute):
		_ = cmd.Process.Kill()
		t.Fatalf("the step never started:\n%s", seen.String())
	}
	// the probe must see the step while it runs, or "0 left" after Ctrl-C would prove nothing
	if n := leaseCount("ctrlc", "sleep 5[1]"); n == "0" || n == "" {
		_ = cmd.Process.Kill()
		t.Fatalf("the step's sleep is not visible in the lease while it runs (count %q): the leftover check is meaningless", n)
	}
	if err := cmd.Process.Signal(syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("berth up must exit non-zero when interrupted")
		}
	case <-time.After(30 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatal("berth up did not stop on Ctrl-C")
	}
	time.Sleep(500 * time.Millisecond)
	out := seen.String()
	contains(t, out, "interrupted during init: the lease ctrlc is kept", "kept message")
	if strings.Contains(out, "ready: berth exec ctrlc") || strings.Contains(out, "SHOULD-NOT-PRINT") {
		t.Errorf("an interrupted up must not go on:\n%s", out)
	}
	must(t, berth(nil, "", "exec", "ctrlc", "true"), "the interrupted lease is kept and usable")
	time.Sleep(3 * time.Second)
	if n := leaseCount("ctrlc", "sleep 5[1]"); n != "0" {
		t.Errorf("the step must be ended in the lease after Ctrl-C (%s processes left)", n)
	}
}
