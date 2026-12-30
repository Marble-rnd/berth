package lease

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Marble-rnd/berth/internal/config"
)

func parseDelegation(t *testing.T, y string) *config.Delegation {
	t.Helper()
	d, err := config.ParseDelegation([]byte(y))
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func writeFile(t *testing.T, name, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func labels(steps []InitStep) string {
	var l []string
	for _, s := range steps {
		l = append(l, s.Label)
	}
	return strings.Join(l, ",")
}

func TestConfigStepsComeBeforeFlagStepsAndKeepTheOrderTyped(t *testing.T) {
	script := writeFile(t, "s.sh", "#!/bin/sh\necho from-file\n")
	d := parseDelegation(t, "init:\n  - { name: claude, run: \"echo one\" }\n  - { run: \"echo two\" }\n")
	o := UpOptions{Init: []InitFlag{{Run: "echo flag-a"}, {File: script}, {Run: "echo flag-c"}}}
	steps, warns, err := BuildInitSteps(d, "ephemeral", "x86-4", o)
	if err != nil || len(warns) != 0 {
		t.Fatalf("err %v warns %v", err, warns)
	}
	if got := labels(steps); got != "claude,init[2],init[3],init[4],init[5]" {
		t.Fatalf("labels %s", got)
	}
	if string(steps[0].Content) != "echo one\n" || steps[0].Script {
		t.Fatalf("step 1: %+v", steps[0])
	}
	if !steps[3].Script || !bytes.HasPrefix(steps[3].Content, []byte("#!/bin/sh")) {
		t.Fatalf("flag file must be a script step with its content: %+v", steps[3])
	}
	if string(steps[2].Content) != "echo flag-a\n" || string(steps[4].Content) != "echo flag-c\n" {
		t.Fatalf("flag steps out of order: %q %q", steps[2].Content, steps[4].Content)
	}
}

func TestNoInitSkipsConfigStepsOnly(t *testing.T) {
	d := parseDelegation(t, "init:\n  - { run: \"echo one\" }\n")
	steps, _, err := BuildInitSteps(d, "ephemeral", "x86-4", UpOptions{NoInit: true, Init: []InitFlag{{Run: "echo mine"}}})
	if err != nil || len(steps) != 1 || string(steps[0].Content) != "echo mine\n" {
		t.Fatalf("--no-init must leave the flag step: %+v %v", steps, err)
	}
	if steps[0].Label != "init[1]" {
		t.Fatalf("numbering starts again when config steps are skipped: %s", steps[0].Label)
	}
}

func TestInitRequiredMakesFlagStepsRequiredButNotConfigSteps(t *testing.T) {
	d := parseDelegation(t, "init:\n  - { run: \"echo cfg\" }\n  - { run: \"echo req\", required: true }\n")
	steps, _, err := BuildInitSteps(d, "ephemeral", "x86-4", UpOptions{InitRequired: true, Init: []InitFlag{{Run: "echo flag"}}})
	if err != nil {
		t.Fatal(err)
	}
	if steps[0].Required || !steps[1].Required || !steps[2].Required {
		t.Fatalf("required flags: %v %v %v", steps[0].Required, steps[1].Required, steps[2].Required)
	}
	// without the flag, a flag step is a warning step
	steps, _, _ = BuildInitSteps(nil, "ephemeral", "x86-4", UpOptions{Init: []InitFlag{{Run: "x"}}})
	if steps[0].Required {
		t.Fatal("a flag step is not required without --init-required")
	}
}

func TestStepsAreSelectedByModeAndTier(t *testing.T) {
	d := parseDelegation(t, "init:\n  - { name: a, run: x }\n  - { name: b, run: x, modes: [home] }\n  - { name: c, run: x, tiers: [arm-4] }\n  - { name: d, run: x, modes: [ephemeral], tiers: [x86-4] }\n")
	for _, tc := range []struct{ mode, tier, want string }{
		{"ephemeral", "x86-4", "a,d"}, {"home", "x86-4", "a,b"}, {"home", "arm-4", "a,b,c"}, {"ephemeral", "arm-4", "a,c"},
	} {
		steps, _, _ := BuildInitSteps(d, tc.mode, tc.tier, UpOptions{})
		if got := labels(steps); got != tc.want {
			t.Errorf("%s/%s: got %s want %s", tc.mode, tc.tier, got, tc.want)
		}
	}
}

func TestABadConfigEntryIsAWarningAndABadFlagIsAnError(t *testing.T) {
	d := parseDelegation(t, "init:\n  - { name: both, run: x, script: y }\n  - { name: gone, script: /no/such/file.sh }\n  - { name: slow, run: x, timeout: 9h }\n  - { name: fine, run: echo ok }\n")
	steps, warns, err := BuildInitSteps(d, "ephemeral", "x86-4", UpOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if labels(steps) != "fine" {
		t.Fatalf("only the valid entry runs, and its number is not taken by skipped ones: %s", labels(steps))
	}
	joined := strings.Join(warns, "\n")
	for _, w := range []string{"both: it has both run: and script:", "gone: script /no/such/file.sh does not exist", "slow: timeout"} {
		if !strings.Contains(joined, w) {
			t.Errorf("missing warning %q in:\n%s", w, joined)
		}
	}
	for name, f := range map[string]InitFlag{"missing file": {File: "/no/such/file.sh"}, "empty command": {Run: "  "}} {
		if _, _, err := BuildInitSteps(nil, "ephemeral", "x86-4", UpOptions{Init: []InitFlag{f}}); err == nil {
			t.Errorf("%s: a bad flag must be an error before anything is created", name)
		}
	}
	big := writeFile(t, "big.sh", strings.Repeat("x", maxFile+1))
	if _, _, err := BuildInitSteps(nil, "ephemeral", "x86-4", UpOptions{Init: []InitFlag{{File: big}}}); err == nil || !strings.Contains(err.Error(), "256KiB") {
		t.Fatalf("a script over 256 KiB must be refused, got %v", err)
	}
	// a config script that is too big is skipped with a warning
	d2 := parseDelegation(t, "init:\n  - { script: "+big+" }\n")
	if steps, warns, _ := BuildInitSteps(d2, "ephemeral", "x86-4", UpOptions{}); len(steps) != 0 || len(warns) != 1 {
		t.Fatalf("big config script: %v %v", steps, warns)
	}
}

func TestStepTimeoutAndCreatesAreCarried(t *testing.T) {
	d := parseDelegation(t, "init:\n  - { run: x, timeout: 90s, creates: ~/.local/bin/claude }\n  - { run: y }\n")
	steps, _, _ := BuildInitSteps(d, "ephemeral", "x86-4", UpOptions{})
	if steps[0].Timeout != 90*time.Second || steps[0].Creates != "~/.local/bin/claude" || steps[1].Timeout != config.DefaultInitTimeout {
		t.Fatalf("%+v", steps)
	}
}

func TestLineWriterPrefixesWholeLinesAndKeepsTheTail(t *testing.T) {
	var out bytes.Buffer
	var mu sync.Mutex
	tail := &tailBuf{n: 3}
	w := &lineWriter{mu: &mu, out: &out, prefix: "claude: ", tail: tail}
	for _, chunk := range []string{"one\ntw", "o\r\nthree\n", "four\nfi", "ve"} {
		if _, err := w.Write([]byte(chunk)); err != nil {
			t.Fatal(err)
		}
	}
	if out.String() != "claude: one\nclaude: two\nclaude: three\nclaude: four\n" {
		t.Fatalf("partial last line must wait: %q", out.String())
	}
	w.flush()
	if !strings.HasSuffix(out.String(), "claude: five\n") {
		t.Fatalf("flush writes the last line: %q", out.String())
	}
	if strings.Join(tail.lines, ",") != "three,four,five" {
		t.Fatalf("tail keeps the last 3: %v", tail.lines)
	}
}

func TestLineWriterQuietPrintsNothingButKeepsTheTail(t *testing.T) {
	var mu sync.Mutex
	tail := &tailBuf{n: 20}
	w := &lineWriter{mu: &mu, out: nil, prefix: "x: ", tail: tail}
	_, _ = w.Write([]byte("secret-looking output\n"))
	if len(tail.lines) != 1 {
		t.Fatalf("quiet mode must still collect lines for a failure report: %v", tail.lines)
	}
}

func TestTwoStreamsNeverInterleaveInsideALine(t *testing.T) {
	var out bytes.Buffer
	var mu sync.Mutex
	tail := &tailBuf{n: 500}
	so := &lineWriter{mu: &mu, out: &out, prefix: "p: ", tail: tail}
	se := &lineWriter{mu: &mu, out: &out, prefix: "p: ", tail: tail}
	var wg sync.WaitGroup
	for _, w := range []*lineWriter{so, se} {
		wg.Add(1)
		go func(w *lineWriter) {
			defer wg.Done()
			for i := 0; i < 100; i++ {
				_, _ = w.Write([]byte("0123456789\n"))
			}
		}(w)
	}
	wg.Wait()
	for _, l := range strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n") {
		if l != "p: 0123456789" {
			t.Fatalf("interleaved line %q", l)
		}
	}
}

func TestTailKeepsTwentyLinesForTheFailureReport(t *testing.T) {
	tail := &tailBuf{n: 20}
	for i := 1; i <= 50; i++ {
		tail.add(fmt.Sprintf("line %d", i))
	}
	if len(tail.lines) != 20 || tail.lines[0] != "line 31" || tail.lines[19] != "line 50" {
		t.Fatalf("%v", tail.lines)
	}
}

func TestInitErrorSaysTheLeaseIsKept(t *testing.T) {
	e := &InitError{Lease: "alice-x", Step: "claude", Code: 3}
	for _, want := range []string{"claude", "exit 3", "required", "kept", "berth exec alice-x", "berth down alice-x"} {
		if !strings.Contains(e.Error(), want) {
			t.Errorf("%q missing in %q", want, e.Error())
		}
	}
	if !strings.Contains((&InitError{Lease: "l", Step: "s", TimedOut: true}).Error(), "timed out") {
		t.Fatal("a timeout says so")
	}
	var target *InitError
	if !errors.As(fmt.Errorf("wrapped: %w", e), &target) {
		t.Fatal("errors.As must find it (berth run keeps the lease on it)")
	}
}

func TestInitLine(t *testing.T) {
	if initLine(&config.Delegation{}) != "" {
		t.Fatal("no steps, no line")
	}
	d := parseDelegation(t, "init:\n  - { name: claude, run: x }\n  - { run: y, required: true }\n")
	got := initLine(d)
	for _, want := range []string{"2 steps", "claude", "entry 2 (required)", "--no-init"} {
		if !strings.Contains(got, want) {
			t.Errorf("%q missing in %q", want, got)
		}
	}
	if !strings.Contains(initLine(parseDelegation(t, "init:\n  - { run: y }\n")), "1 step run") {
		t.Fatal("singular")
	}
}

// --- the scripts that run in the lease, executed here with the machine's sh (and in alpine's busybox where docker exists: see TestInitScriptsInBusybox)

func needTools(t *testing.T, names ...string) {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("lease scripts are tested on linux")
	}
	for _, n := range names {
		if _, err := exec.LookPath(n); err != nil {
			t.Skipf("no %s", n)
		}
	}
}

func sh(t *testing.T, stdin string, script string, args ...string) (string, int) {
	t.Helper()
	cmd := exec.Command("sh", append([]string{"-c", script, "_"}, args...)...)
	cmd.Stdin = strings.NewReader(stdin)
	cmd.Env = append(os.Environ(), "HOME="+t.TempDir())
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	code := 0
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return out.String(), code
}

func TestStageScriptKeepsContentOutOfArgvAndPrivate(t *testing.T) {
	needTools(t, "mktemp")
	text := "echo 'it'\"'\"'s $HOME'\nexit 7\n"
	out, code := sh(t, text, stageInitScript)
	path := strings.TrimSpace(out)
	if code != 0 || !strings.HasPrefix(path, "/tmp/berth-init.") {
		t.Fatalf("stage: %q %d", out, code)
	}
	defer os.Remove(path)
	b, err := os.ReadFile(path)
	if err != nil || string(b) != text {
		t.Fatalf("content: %q %v", b, err)
	}
	if st, _ := os.Stat(path); st.Mode().Perm() != 0o600 {
		t.Fatalf("a staged step must be private, got %v", st.Mode().Perm())
	}
}

func TestCreatesScript(t *testing.T) {
	needTools(t, "sh")
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".local", "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".local", "bin", "claude"), nil, 0o755); err != nil {
		t.Fatal(err)
	}
	run := func(path string) int {
		cmd := exec.Command("sh", "-c", createsScript, "_", path)
		cmd.Env = append(os.Environ(), "HOME="+home)
		if err := cmd.Run(); err != nil {
			var ee *exec.ExitError
			if errors.As(err, &ee) {
				return ee.ExitCode()
			}
			t.Fatal(err)
		}
		return 0
	}
	for path, want := range map[string]int{
		"~/.local/bin/claude": 0, ".local/bin/claude": 0, home + "/.local/bin/claude": 0, "~/.local": 0, "~": 0,
		"~/.local/bin/nothing": 1, "nothing": 1, "/no/such/absolute/path": 1,
	} {
		if got := run(path); got != want {
			t.Errorf("creates %q: exit %d, want %d", path, got, want)
		}
	}
}

// runner runs the step runner with a staged file and returns its output and exit code.
func runner(t *testing.T, content, kind string, secs int) (out string, code int, token string) {
	t.Helper()
	path, _ := sh(t, content, stageInitScript)
	path = strings.TrimSpace(path)
	token = initToken()
	out, code = sh(t, "", initRunner, fmt.Sprint(secs), path, token, kind)
	if _, err := os.Stat(path); err == nil {
		t.Errorf("the staged file must be removed after the step: %s", path)
		_ = os.Remove(path)
	}
	if _, err := os.Stat("/tmp/berth-init-" + token + ".pg"); err == nil {
		t.Errorf("the process group file must be removed")
	}
	return out, code, token
}

func procsWith(marker string) int {
	n := 0
	ents, _ := filepath.Glob("/proc/[0-9]*/cmdline")
	for _, f := range ents {
		b, err := os.ReadFile(f)
		if err == nil && strings.Contains(strings.ReplaceAll(string(b), "\x00", " "), marker) {
			n++
		}
	}
	return n
}

func TestRunnerExitCodeOutputAndShebang(t *testing.T) {
	needTools(t, "setsid", "head", "mktemp")
	out, code, _ := runner(t, "echo hello; echo oops >&2; exit 3\n", "run", 30)
	if code != 3 || !strings.Contains(out, "hello") || !strings.Contains(out, "oops") {
		t.Fatalf("failure keeps its exit code and both streams: %d %q", code, out)
	}
	out, code, _ = runner(t, "#!/bin/sh\necho from-shebang\n", "script", 30)
	if code != 0 || !strings.Contains(out, "from-shebang") {
		t.Fatalf("shebang script: %d %q", code, out)
	}
	// without #! a script runs with sh, and an inline step is never executed directly even if it looks like a shebang line
	out, code, _ = runner(t, "echo plain-script\n", "script", 30)
	if code != 0 || !strings.Contains(out, "plain-script") {
		t.Fatalf("plain script: %d %q", code, out)
	}
	// stdin is /dev/null: a step that reads must not wait for input
	start := time.Now()
	_, code, _ = runner(t, "cat; echo done-reading\n", "run", 30)
	if code != 0 || time.Since(start) > 10*time.Second {
		t.Fatalf("a step must see an empty stdin: exit %d after %s", code, time.Since(start))
	}
}

func TestRunnerTimeoutEndsTheWholeProcessGroup(t *testing.T) {
	needTools(t, "setsid", "head", "mktemp", "sleep")
	marker := fmt.Sprintf("sleep 6%d", 1+time.Now().UnixNano()%7) // a sleep nobody else has
	start := time.Now()
	out, code, _ := runner(t, "echo started; "+marker+"; echo should-not-print\n", "run", 2)
	took := time.Since(start)
	if code != 124 {
		t.Fatalf("a timeout exits 124, got %d (%q)", code, out)
	}
	if took > 10*time.Second {
		t.Fatalf("the step must end at its limit, not run on: %s", took)
	}
	if strings.Contains(out, "should-not-print") {
		t.Fatalf("the step ran past its limit: %q", out)
	}
	time.Sleep(500 * time.Millisecond)
	if n := procsWith(strings.ReplaceAll(marker, "sleep ", "sleep [") + "]"); n != 0 && procsWithExact(marker) != 0 {
		t.Fatalf("the child of the step was left running (%d)", n)
	}
}

// procsWithExact counts processes whose command line is exactly the marker (so the test's own command line, which holds it only inside a script, is not counted).
func procsWithExact(marker string) int {
	n := 0
	ents, _ := filepath.Glob("/proc/[0-9]*/cmdline")
	for _, f := range ents {
		b, err := os.ReadFile(f)
		if err == nil && strings.TrimSpace(strings.ReplaceAll(string(b), "\x00", " ")) == marker {
			n++
		}
	}
	return n
}

func TestKillScriptEndsAStepByToken(t *testing.T) {
	needTools(t, "setsid", "head", "mktemp", "sleep")
	path, _ := sh(t, "sleep 59\n", stageInitScript)
	path = strings.TrimSpace(path)
	tok := initToken()
	cmd := exec.Command("sh", "-c", initRunner, "_", "120", path, tok, "run")
	cmd.Env = append(os.Environ(), "HOME="+t.TempDir())
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	for i := 0; i < 50 && procsWithExact("sleep 59") == 0; i++ {
		time.Sleep(100 * time.Millisecond)
	}
	if procsWithExact("sleep 59") == 0 {
		t.Fatal("the step did not start")
	}
	out, code := sh(t, "", initKillScript, tok)
	if code != 0 {
		t.Fatalf("kill script: %d %q", code, out)
	}
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatal("the runner did not end after the kill script")
	}
	if procsWithExact("sleep 59") != 0 {
		t.Fatal("the step's process was left running")
	}
	// an unknown token is not an error: the step may have ended already
	if _, code := sh(t, "", initKillScript, "nosuchtoken"); code != 0 {
		t.Fatalf("an unknown token must be ignored, got %d", code)
	}
}

// the same scripts in alpine's busybox (ash, busybox kill/setsid/head): the places a lease image has no bash and a different kill
func TestInitScriptsInBusybox(t *testing.T) {
	needTools(t, "docker")
	if out, err := exec.Command("docker", "image", "inspect", "alpine:3.22").CombinedOutput(); err != nil {
		t.Skipf("alpine:3.22 is not available locally: %s", strings.TrimSpace(string(out)))
	}
	dir := t.TempDir()
	for name, content := range map[string]string{
		"stage.sh":  stageInitScript,
		"runner.sh": initRunner,
		"slow.txt":  "echo started; sleep 57; echo should-not-print\n",
		"fail.txt":  "echo ok; exit 4\n",
		"drive.sh": `HOME=/tmp; export HOME
f=$(sh /t/stage.sh < /t/slow.txt)
s=$(date +%s); sh /t/runner.sh 2 "$f" tok1 run; echo "rc=$? after $(( $(date +%s)-s ))s"
sleep 1; n=0
for p in /proc/[0-9]*/cmdline; do case $(tr '\0' ' ' < $p 2>/dev/null) in 'sleep 57 ') n=$((n+1)) ;; esac; done
echo "leftover=$n"
g=$(sh /t/stage.sh < /t/fail.txt)
sh /t/runner.sh 30 "$g" tok2 run; echo "rc=$?"
[ -e "$g" ] && echo STILL-THERE
sh -c "$(cat /t/creates.sh)" _ "~/nope" || echo "creates-missing=$?"
`,
		"creates.sh": createsScript,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	out, err := exec.Command("docker", "run", "--rm", "-v", dir+":/t:ro", "alpine:3.22", "sh", "/t/drive.sh").CombinedOutput()
	got := string(out)
	if err != nil {
		t.Fatalf("docker: %v\n%s", err, got)
	}
	for _, want := range []string{"leftover=0", "ok", "rc=4", "creates-missing=1"} {
		if !strings.Contains(got, want) {
			t.Errorf("busybox: %q missing in:\n%s", want, got)
		}
	}
	// the 2 second limit is measured in whole seconds in a container: a loaded machine can see 3 (never less than 2)
	if !strings.Contains(got, "rc=124 after 2s") && !strings.Contains(got, "rc=124 after 3s") {
		t.Errorf("busybox: the step was not stopped at its limit:\n%s", got)
	}
	if strings.Contains(got, "should-not-print") || strings.Contains(got, "STILL-THERE") {
		t.Errorf("busybox: step ran past its limit or its file was left:\n%s", got)
	}
}
