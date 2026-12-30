//go:build e2e

// End-to-end tests: they drive the built berth binary against a real cluster (a kind cluster, see BERTH_CONTEXT) with a throwaway principal.
//
//	go build -o bin/berth ./cmd/berth && BERTH_CONTEXT=kind-berth BERTH_IMAGE=<an image with berth baked in> go test -tags e2e ./e2e/ -v -timeout 20m
//
// The tests set the cluster's policy themselves (no images for the older tests; images, tiers and the overlay for TestImagesAndTiersInOverlayMode, which needs
// BERTH_TOOLS) and put the previous policy back at the end.
package e2e

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/creack/pty"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/Marble-rnd/berth/internal/kube"
)

var (
	bin       string
	kubeCtx   string
	principal = fmt.Sprintf("e2e%04d", rand.New(rand.NewSource(time.Now().UnixNano())).Intn(10000))
)

func TestMain(m *testing.M) {
	bin = os.Getenv("BERTH_BIN")
	if bin == "" {
		bin, _ = filepath.Abs("../bin/berth")
	}
	kubeCtx = os.Getenv("BERTH_CONTEXT")
	if kubeCtx == "" {
		fmt.Fprintln(os.Stderr, "set BERTH_CONTEXT to a kind context")
		os.Exit(2)
	}
	// the older tests run under a policy of their own (no images: the image comes from BERTH_IMAGE); what was there is put back afterwards
	restore := setPolicy(nopT{}, legacyPolicy)
	code := m.Run()
	restore()
	cleanup(principal)
	cleanup(principal + "agent")
	cleanup(principal + "tagent")
	os.Exit(code)
}

// nopT lets TestMain use setPolicy, which wants a testing.TB: a failure there ends the run.
type nopT struct{ testing.TB }

func (nopT) Helper()                   {}
func (nopT) TempDir() string           { d, _ := os.MkdirTemp("", "berth-e2e"); return d }
func (nopT) Fatal(a ...any)            { fmt.Fprintln(os.Stderr, a...); os.Exit(2) }
func (nopT) Fatalf(f string, a ...any) { fmt.Fprintf(os.Stderr, f+"\n", a...); os.Exit(2) }
func (nopT) Logf(f string, a ...any)   { fmt.Fprintf(os.Stderr, f+"\n", a...) }

func cleanup(who string) {
	kc, err := kube.New(kubeCtx)
	if err == nil {
		kc.CS.CoreV1().Namespaces().Delete(context.Background(), "berth-"+who, metav1.DeleteOptions{})
	}
}

type result struct {
	out, err string
	code     int
}

// berthAs runs the binary as a principal with extra environment ("K=V") and optional stdin.
func berthAs(who string, env []string, stdin string, args ...string) result {
	cmd := exec.Command(bin, args...)
	cmd.Env = append(os.Environ(), "BERTH_CONTEXT="+kubeCtx, "BERTH_USER="+who, "BERTH_GRACE=90", "AWS_DEFAULT_PROFILE=")
	cmd.Env = append(cmd.Env, env...)
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	var o, e bytes.Buffer
	cmd.Stdout, cmd.Stderr = &o, &e
	err := cmd.Run()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		code = 127
	}
	return result{o.String(), e.String(), code}
}

func berth(env []string, stdin string, args ...string) result {
	return berthAs(principal, env, stdin, args...)
}

func must(t *testing.T, r result, what string) result {
	t.Helper()
	if r.code != 0 {
		t.Fatalf("%s failed (exit %d)\nstdout: %s\nstderr: %s", what, r.code, r.out, r.err)
	}
	return r
}

func contains(t *testing.T, got, want, what string) {
	t.Helper()
	if !strings.Contains(got, want) {
		t.Errorf("%s: want %q in:\n%s", what, want, got)
	}
}

func up(t *testing.T, name string, args ...string) {
	t.Helper()
	must(t, berth(nil, "", append([]string{"up", "--tier", "tiny", "--name", name, "--no-aws"}, args...)...), "up "+name)
	t.Cleanup(func() { berth(nil, "", "down", name) })
}

func TestLifecycleAndExitCodes(t *testing.T) {
	up(t, "life")
	r := must(t, berth(nil, "", "exec", "life", "--", "bash", "-lc", "echo user=$(id -un) uid=$(id -u); docker run --rm alpine echo docker-ok 2>&1 | tail -1"), "exec")
	contains(t, r.out, "user=runner uid=1001", "user")
	contains(t, r.out, "docker-ok", "unprivileged docker")
	if r := berth(nil, "", "exec", "life", "--", "bash", "-c", "exit 7"); r.code != 7 {
		t.Errorf("exit code must pass through: got %d", r.code)
	}
	contains(t, must(t, berth(nil, "", "ps"), "ps").out, "life", "ps")
	if q := must(t, berth(nil, "", "ps", "-q"), "ps -q").out; !strings.Contains(q, "life\n") || strings.Contains(q, "NAME") {
		t.Errorf("ps -q prints the names alone: %q", q)
	}
	// hostUsers false and not privileged: the pod says so
	kc, _ := kube.New(kubeCtx)
	p, err := kc.CS.CoreV1().Pods("berth-"+principal).Get(context.Background(), "life", metav1.GetOptions{})
	if err != nil || p.Spec.HostUsers == nil || *p.Spec.HostUsers {
		t.Fatalf("hostUsers must be false: %v", err)
	}
	// a second lease with the same name is refused while the first runs
	if r := berth(nil, "", "up", "--tier", "tiny", "--name", "life", "--no-aws"); r.code == 0 || !strings.Contains(r.err, "already exists") {
		t.Errorf("duplicate lease: %+v", r)
	}
	if r := berth(nil, "", "up", "--tier", "tiny", "--name", "Bad_Name", "--no-aws"); r.code == 0 || !strings.Contains(r.err, "lowercase") {
		t.Errorf("bad name: %+v", r)
	}
}

// a fake AWS profile whose credentials expire: the SDK runs the credential_process
func fakeAWS(t *testing.T) []string {
	t.Helper()
	dir := t.TempDir()
	emit := filepath.Join(dir, "emit.sh")
	os.WriteFile(emit, []byte("#!/bin/sh\nexp=$(date -u -d '+1 hour' +%Y-%m-%dT%H:%M:%SZ 2>/dev/null || date -u -v+1H +%Y-%m-%dT%H:%M:%SZ)\nprintf '{\"Version\":1,\"AccessKeyId\":\"AKIAIOSFODNN7EXAMPLE\",\"SecretAccessKey\":\"wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY\",\"SessionToken\":\"fake-token\",\"Expiration\":\"%s\"}' \"$exp\"\n"), 0o755)
	cfg := filepath.Join(dir, "config")
	os.WriteFile(cfg, []byte(fmt.Sprintf("[profile fake]\ncredential_process = %s\nregion = us-east-2\n[profile static]\naws_access_key_id = AKIAIOSFODNN7EXAMPLE\naws_secret_access_key = wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY\n", emit)), 0o644)
	return []string{"AWS_CONFIG_FILE=" + cfg, "AWS_PROFILE=", "AWS_ACCESS_KEY_ID=", "AWS_SECRET_ACCESS_KEY=", "AWS_SESSION_TOKEN="}
}

func TestInfoShowsWhichCredentialsALeaseGets(t *testing.T) {
	env := fakeAWS(t)
	r := berth(env, "", "info", "--aws-profile", "fake")
	contains(t, r.out, "Credentials: a lease would get profile fake (--aws-profile)", "flag")
	contains(t, r.out, "class ", "info says your class")
	contains(t, r.out, "A lease ends ", "info says when a lease ends")
	r = berth(append(env, "AWS_PROFILE=fake"), "", "info")
	contains(t, r.out, "profile fake ($AWS_PROFILE)", "AWS_PROFILE")
	r = berth(append(env, "AWS_PROFILE=static"), "", "info")
	if !strings.Contains(r.err, "long-lived static keys") || !strings.Contains(r.out, "would get no AWS credentials") {
		t.Errorf("a static profile must be refused: %+v", r)
	}
	r = berth(append(env, "AWS_PROFILE=static"), "", "info", "--allow-static")
	contains(t, r.out, "profile static", "allow-static")
	r = berth(append(env, "AWS_ACCESS_KEY_ID=AKIAENV", "AWS_SECRET_ACCESS_KEY=x"), "", "info")
	if !strings.Contains(r.err, "long-lived key") || !strings.Contains(r.out, "would get no AWS credentials") {
		t.Errorf("static env keys must be refused: %+v", r)
	}
	r = berth(append(env, "AWS_ACCESS_KEY_ID=ASIAENV", "AWS_SECRET_ACCESS_KEY=x", "AWS_SESSION_TOKEN=t"), "", "info")
	contains(t, r.err+r.out, "cannot be refreshed", "temporary env keys")
}

func TestDelegation(t *testing.T) {
	dir := t.TempDir()
	npmrc := filepath.Join(dir, "npmrc.fake")
	os.WriteFile(npmrc, []byte("registry=https://r.example.test/\n//r.example.test/:_authToken=fake-0000\n"), 0o600)
	big := filepath.Join(dir, "big.bin")
	os.WriteFile(big, make([]byte, 300000), 0o644)
	cfg := filepath.Join(dir, "cfg.yaml")
	os.WriteFile(cfg, []byte(fmt.Sprintf("aws: { region: us-east-2 }\nenv:\n  - { name: FAKE_TOKEN }\n  - { name: STORED_ONLY }\nfiles:\n  - { src: %s, name: npmrc, env: NPM_CONFIG_USERCONFIG, link: ~/.npmrc }\n  - { src: %s }\n", npmrc, big)), 0o644)
	r := must(t, berth(nil, "", "config", cfg), "config")
	contains(t, r.err, "config stored", "config")
	must(t, berth(nil, "stored-value", "secret", "create", "STORED_ONLY"), "secret create")

	env := append(fakeAWS(t), "FAKE_TOKEN=shell-value-123")
	r = must(t, berth(env, "", "up", "--tier", "4cores", "--name", "deleg", "--aws-profile", "fake"), "up with delegation")
	t.Cleanup(func() { berth(nil, "", "down", "deleg") })
	contains(t, r.err, "aws: delivering profile fake (--aws-profile), expires", "aws")
	contains(t, r.err, "env: delivering FAKE_TOKEN(shell) STORED_ONLY(stored)", "env")
	contains(t, r.err, "larger than 256KiB; skipping", "size limit")
	r = must(t, berth(nil, "", "exec", "deleg", "--", "bash", "-lc",
		`echo "FAKE=$FAKE_TOKEN STORED=$STORED_ONLY"; echo "KEY=$(aws configure export-credentials --format process | jq -r .AccessKeyId)"; echo "NPM=$NPM_CONFIG_USERCONFIG"; echo "LINK=$(readlink ~/.npmrc)"; echo "HOMEHIT=$(grep -rl fake-0000 ~ 2>/dev/null | wc -l)"`), "exec")
	contains(t, r.out, "FAKE=shell-value-123 STORED=stored-value", "env values")
	contains(t, r.out, "KEY=AKIAIOSFODNN7EXAMPLE", "aws credentials in the lease")
	contains(t, r.out, "NPM=/run/berth/files/npmrc", "file variable")
	contains(t, r.out, "LINK=/run/berth/files/npmrc", "link")
	contains(t, r.out, "HOMEHIT=0", "the token must not be written into the home")
	// refresh while running, and the credentials Secret belongs to the pod
	contains(t, must(t, berth(env, "", "refresh", "deleg"), "refresh").err, "aws: refreshed profile fake", "refresh")
	kc, _ := kube.New(kubeCtx)
	s, err := kc.CS.CoreV1().Secrets("berth-"+principal).Get(context.Background(), "creds-deleg", metav1.GetOptions{})
	if err != nil || len(s.OwnerReferences) != 1 || s.OwnerReferences[0].Kind != "Pod" {
		t.Errorf("the credentials Secret must be owned by the pod: %v %+v", err, s)
	}
	// secrets: names only, delete
	contains(t, must(t, berth(nil, "", "secret", "ls"), "secret ls").out, "STORED_ONLY", "secret ls")
	must(t, berth(nil, "", "secret", "rm", "STORED_ONLY"), "secret rm")
	if r := berth(nil, "", "secret", "rm", "STORED_ONLY"); r.code == 0 {
		t.Error("removing a missing secret must fail")
	}
}

func TestCopyAndRsync(t *testing.T) {
	up(t, "copy")
	dir := t.TempDir()
	src := filepath.Join(dir, "src")
	os.MkdirAll(filepath.Join(src, "sub dir"), 0o755)
	os.MkdirAll(filepath.Join(src, ".git"), 0o755)
	os.WriteFile(filepath.Join(src, "a.txt"), []byte("hello"), 0o750)
	os.WriteFile(filepath.Join(src, "sub dir", "b.txt"), []byte("nested"), 0o644)
	os.WriteFile(filepath.Join(src, ".git", "HEAD"), []byte("junk"), 0o644)
	os.Symlink("a.txt", filepath.Join(src, "link"))

	must(t, berth(nil, "", "cp", "-x", ".git", src, "copy:work/"), "upload")
	r := must(t, berth(nil, "", "exec", "copy", "--", "bash", "-c", `cd ~/work/src && find . | sort | tr '\n' ' '; echo; stat -c 'mode %a' a.txt; echo "link->$(readlink link)"`), "listing")
	contains(t, r.out, "./a.txt ./link ./sub dir ./sub dir/b.txt", "uploaded tree (no .git)")
	if strings.Contains(r.out, ".git") {
		t.Errorf(".git must be excluded: %s", r.out)
	}
	contains(t, r.out, "mode 750", "permissions")
	contains(t, r.out, "link->a.txt", "symlink")

	out := filepath.Join(dir, "out")
	must(t, berth(nil, "", "cp", "copy:work/src", out), "download (renamed)")
	if b, _ := os.ReadFile(filepath.Join(out, "sub dir", "b.txt")); string(b) != "nested" {
		t.Errorf("download content: %q", b)
	}
	if l, _ := os.Readlink(filepath.Join(out, "link")); l != "a.txt" {
		t.Errorf("symlink after download: %q", l)
	}
	if r := berth(nil, "", "cp", "copy:nope", dir+"/"); r.code == 0 || !strings.Contains(r.err, "no such file on the lease") {
		t.Errorf("missing remote file: %+v", r)
	}
	if r := berth(nil, "", "cp", "a", "b"); r.code == 0 {
		t.Error("both sides local must fail")
	}
	// -r is accepted
	must(t, berth(nil, "", "cp", "-r", filepath.Join(src, "a.txt"), "copy:up/one.txt"), "cp -r")

	if _, err := exec.LookPath("rsync"); err != nil {
		t.Skip("rsync not installed locally")
	}
	os.WriteFile(filepath.Join(src, "a.txt"), []byte("changed"), 0o750)
	r = must(t, berth(nil, "", "rsync", "-ai", "--exclude", ".git", src+"/", "copy:work/src/"), "rsync")
	contains(t, r.out, "a.txt", "rsync sends the changed file")
	if strings.Contains(r.out, "b.txt") {
		t.Errorf("rsync must send only the changed file: %s", r.out)
	}
	r = must(t, berth(nil, "", "exec", "copy", "--", "cat", "work/src/a.txt"), "cat")
	contains(t, r.out, "changed", "rsync result")
}

func TestJobs(t *testing.T) {
	up(t, "jobs")
	r := must(t, berth(nil, "", "exec", "-d", "jobs", "bash", "-c", "echo hello; sleep 2; echo done; exit 7"), "exec -d")
	id := strings.TrimSpace(r.out)
	if id != "1" {
		t.Fatalf("job number %q", id)
	}
	top := must(t, berth(nil, "", "top", "jobs"), "top").out
	contains(t, top, "JOB", "top header")
	contains(t, top, "running", "top lists the running job")
	lr := berth(nil, "", "logs", "-f", "jobs", id)
	contains(t, lr.out, "hello", "logs -f")
	contains(t, lr.out, "done", "logs -f")
	if lr.code != 7 {
		t.Errorf("logs -f must exit with the job's code: %d", lr.code)
	}
	if wr := berth(nil, "", "wait", "jobs", id); wr.code != 7 {
		t.Errorf("wait exit code: %d", wr.code)
	}
	if wr := berth(nil, "", "wait", "jobs"); wr.code != 7 {
		t.Errorf("wait with no job takes the latest: %d", wr.code)
	}
	contains(t, must(t, berth(nil, "", "top", "jobs"), "top").out, "exited 7", "finished job")
	contains(t, must(t, berth(nil, "", "logs", "jobs"), "logs").out, "hello", "logs with no job takes the latest")
	if tail := must(t, berth(nil, "", "logs", "--tail", "1", "jobs", id), "logs --tail").out; strings.TrimSpace(tail) != "done" {
		t.Errorf("--tail 1: %q", tail)
	}
	// kill
	k := strings.TrimSpace(must(t, berth(nil, "", "exec", "-d", "jobs", "sleep", "300"), "exec -d sleep").out)
	must(t, berth(nil, "", "kill", "jobs", k), "kill")
	contains(t, must(t, berth(nil, "", "top", "jobs"), "top").out, "exited 143", "killed job")
	// -w, -e and a missing command
	c := strings.TrimSpace(must(t, berth(nil, "", "exec", "-d", "-w", "work", "-e", "JOBVAR=jv", "jobs", "sh", "-c", "pwd; echo $JOBVAR"), "exec -d -w").out)
	berth(nil, "", "wait", "jobs", c)
	out := berth(nil, "", "logs", "jobs", c).out
	contains(t, out, "/home/runner/work", "-w directory")
	contains(t, out, "jv", "-e variable")
	nc := strings.TrimSpace(must(t, berth(nil, "", "exec", "-d", "jobs", "nosuchcmd"), "exec -d bad").out)
	if wr := berth(nil, "", "wait", "jobs", nc); wr.code != 127 {
		t.Errorf("command not found must be 127: %d", wr.code)
	}
	if r := berth(nil, "", "logs", "jobs", "abc"); r.code == 0 {
		t.Error("a non-numeric job must fail")
	}
	if r := berth(nil, "", "wait", "jobs", "99"); r.code == 0 {
		t.Error("a job that does not exist must fail")
	}
}

func TestExecDirectoryAndEnvironment(t *testing.T) {
	up(t, "wd")
	r := must(t, berth(nil, "", "exec", "-w", "/tmp", "-e", "ONE=1", "-e", "TWO", "wd", "sh", "-c", "pwd; echo one=$ONE two=$TWO"), "exec -w -e")
	r2 := berth([]string{"TWO=from-laptop"}, "", "exec", "-w", "/tmp", "-e", "ONE=1", "-e", "TWO", "wd", "sh", "-c", "pwd; echo one=$ONE two=$TWO")
	contains(t, r.out, "/tmp", "-w")
	contains(t, r.out, "one=1 two=", "-e NAME=VALUE")
	contains(t, r2.out, "two=from-laptop", "-e NAME takes the value from your environment")
	if r := berth(nil, "", "exec", "-w", "/no/such/dir", "wd", "true"); r.code == 0 {
		t.Error("a directory that does not exist must fail")
	}
	if r := berth(nil, "", "exec", "-e", "bad-name=1", "wd", "true"); r.code == 0 {
		t.Error("a bad variable name must fail")
	}
}

// -e values must not be visible in the process list, in a job's cmd file, or in berth top.
func TestEnvValuesStayOutOfProcessListsAndJobFiles(t *testing.T) {
	up(t, "sec")
	// a foreground command that looks at the process list while it runs
	r := must(t, berth(nil, "", "exec", "-e", "SECRET=topsecret-value-77", "sec", "sh", "-c", `echo seen=$SECRET; ps -eo args 2>/dev/null | grep -c "[t]opsecret-value-77"; true`), "exec -e")
	contains(t, r.out, "seen=topsecret-value-77", "the command gets the value")
	if !strings.Contains(r.out, "\n0\n") && !strings.HasSuffix(strings.TrimSpace(r.out), "0") {
		t.Errorf("the value is in the process list:\n%s", r.out)
	}
	// a detached job: its cmd file and berth top must not hold it
	id := strings.TrimSpace(must(t, berth(nil, "", "exec", "-d", "-e", "SECRET=topsecret-value-77", "sec", "sh", "-c", "sleep 20"), "exec -d -e").out)
	top := must(t, berth(nil, "", "top", "sec"), "top").out
	if strings.Contains(top, "topsecret-value-77") {
		t.Errorf("berth top shows the value:\n%s", top)
	}
	r = must(t, berth(nil, "", "exec", "sec", "sh", "-c", "cat /tmp/berth-jobs/"+id+`/cmd; ps -eo args | grep -c "[t]opsecret-value-77"; ls /tmp/berth-env.* 2>&1 | head -1`), "inspect")
	if strings.Contains(r.out, "topsecret-value-77") {
		t.Errorf("the job's cmd file holds the value:\n%s", r.out)
	}
	contains(t, r.out, "0\n", "no process has the value in its arguments")
	contains(t, r.out, "No such file", "the staged env file is gone once the command started")
	berth(nil, "", "kill", "sec", id)
}

func TestAJobKeepsTheLeaseAlive(t *testing.T) {
	// a very short grace: once no shell is attached, only the running job can keep this lease up
	must(t, berth([]string{"BERTH_GRACE=5"}, "", "up", "--tier", "tiny", "--name", "alive", "--no-aws"), "up with grace 5s")
	t.Cleanup(func() { berth(nil, "", "down", "alive") })
	must(t, berth(nil, "", "exec", "-d", "alive", "sleep", "14"), "exec -d")
	time.Sleep(11 * time.Second)
	if r := berth(nil, "", "ps"); !strings.Contains(r.out, "alive") || !strings.Contains(r.out, "Running") {
		t.Fatalf("the lease must still run while its job does: %s", r.out)
	}
}

func TestHomeRule(t *testing.T) {
	must(t, berth(nil, "", "up", "--tier", "tiny", "--name", "h1", "--home", "--no-aws"), "up --home")
	t.Cleanup(func() { berth(nil, "", "down", "h1"); berth(nil, "", "down", "h2") })
	must(t, berth(nil, "", "exec", "h1", "--", "bash", "-c", "echo kept > ~/n.txt"), "write")
	// h1 has no sessions: the next --home lease ends it and carries on
	r := must(t, berth(nil, "", "up", "--tier", "tiny", "--name", "h2", "--home", "--no-aws"), "second --home")
	contains(t, r.err, "ending idle lease h1", "idle home lease")
	contains(t, must(t, berth(nil, "", "exec", "h2", "--", "cat", "n.txt"), "cat").out, "kept", "home persists")
	// h2 is busy: a third is refused
	done := make(chan struct{})
	go func() { berth(nil, "", "exec", "h2", "--", "sleep", "20"); close(done) }()
	time.Sleep(3 * time.Second)
	if r := berth(nil, "", "up", "--tier", "tiny", "--name", "h3", "--home", "--no-aws"); r.code == 0 || !strings.Contains(r.err, "still in use") {
		t.Errorf("a busy home lease must refuse a second one: %+v", r)
	}
	<-done
	// down -v asks before it deletes the home, and a "no" ends nothing
	if r := berth(nil, "", "down", "-v", "h2"); r.code == 0 || !strings.Contains(r.err, "nothing was ended") || !strings.Contains(r.err, "persistent home") {
		t.Errorf("down -v with no answer must refuse: %+v", r)
	}
	contains(t, must(t, berth(nil, "", "ps", "-q"), "ps -q").out, "h2", "h2 is still there after a refused down -v")
	if r := berth(nil, "", "down", "-v", "-y", "h2"); r.code != 0 {
		t.Fatalf("down -v -y: %+v", r)
	}
	kc, _ := kube.New(kubeCtx)
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := kc.CS.CoreV1().PersistentVolumeClaims("berth-"+principal).Get(context.Background(), "home", metav1.GetOptions{}); err != nil {
			return
		}
		time.Sleep(2 * time.Second)
	}
	t.Error("down -v must delete the home volume")
}

func TestPolicyClassesAndTTL(t *testing.T) {
	agent := principal + "agent"
	berthAs(agent, nil, "", "tier", "ls") // creates the namespace
	kc, _ := kube.New(kubeCtx)
	ns, _ := kc.CS.CoreV1().Namespaces().Get(context.Background(), "berth-"+agent, metav1.GetOptions{})
	ns.Labels["berth/class"] = "agent"
	if _, err := kc.CS.CoreV1().Namespaces().Update(context.Background(), ns, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	r := berthAs(agent, nil, "", "info")
	contains(t, r.out, "class agent", "class")
	contains(t, berthAs(agent, nil, "", "tier", "ls", "--all").out, "no (not for class agent)", "tiny is not allowed for agents")
	if r := berthAs(agent, nil, "", "up", "--tier", "tiny", "--name", "x", "--no-aws"); r.code == 0 || !strings.Contains(r.err, "not allowed for class 'agent'") {
		t.Errorf("agents must be refused the tiny tier: %+v", r)
	}
	// a request above the maximum is clamped with a note
	r = berth([]string{"BERTH_TTL=20h"}, "", "up", "--tier", "tiny", "--name", "clamp", "--no-aws")
	t.Cleanup(func() { berth(nil, "", "down", "clamp") })
	contains(t, r.err, "above the max 12h", "clamp note")
	contains(t, r.err, "12h at the latest", "clamped value")
	berth(nil, "", "down", "clamp")
	// the TTL ends a lease and is also the pod's activeDeadlineSeconds
	time.Sleep(4 * time.Second)
	must(t, berth([]string{"BERTH_TTL=20s"}, "", "up", "--tier", "tiny", "--name", "ttl", "--no-aws"), "up ttl")
	p, _ := kc.CS.CoreV1().Pods("berth-"+principal).Get(context.Background(), "ttl", metav1.GetOptions{})
	if p.Spec.ActiveDeadlineSeconds == nil || *p.Spec.ActiveDeadlineSeconds != 80 {
		t.Errorf("activeDeadlineSeconds: %v", p.Spec.ActiveDeadlineSeconds)
	}
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		if q, err := kc.CS.CoreV1().Pods("berth-"+principal).Get(context.Background(), "ttl", metav1.GetOptions{}); err == nil && q.Status.Phase != "Running" {
			return
		}
		time.Sleep(2 * time.Second)
	}
	t.Error("the TTL must end the lease")
}

func TestConfigAndPolicyCommands(t *testing.T) {
	dir := t.TempDir()
	messy := filepath.Join(dir, "messy.yaml")
	os.WriteFile(messy, []byte("aws: { source: sso, profile: dev, tiers: [tiny, Big_Tier] }\nextra: 1\nenv:\n  - { name: AWS_ACCESS_KEY_ID }\n"), 0o644)
	r := must(t, berth(nil, "", "config", messy), "messy config is stored with warnings")
	for _, w := range []string{"unknown key 'extra'", "aws.profile is ignored", "tier 'Big_Tier' must be lower case letters", "managed by berth"} {
		contains(t, r.err, w, "lint")
	}
	if r := berth(nil, "", "config", filepath.Join(dir, "nope.yaml")); r.code == 0 {
		t.Error("a missing file must fail")
	}
	os.WriteFile(filepath.Join(dir, "bad.yaml"), []byte("a: [x\n"), 0o644)
	if r := berth(nil, "", "config", filepath.Join(dir, "bad.yaml")); r.code == 0 {
		t.Error("invalid YAML must be refused")
	}
	contains(t, berth(nil, "", "config", "show").out, "extra: 1", "show")
	contains(t, berth(nil, "", "config", "check").err, "checked", "check")
	// edit with an editor that appends a line
	ed := filepath.Join(dir, "ed.sh")
	os.WriteFile(ed, []byte("#!/bin/sh\necho '# edited' >> \"$1\"\n"), 0o755)
	contains(t, berth([]string{"VISUAL=" + ed}, "", "config", "edit").err, "config stored", "edit")
	contains(t, berth([]string{"VISUAL=true"}, "", "config", "edit").err, "no changes", "no-op edit")
	contains(t, berth(nil, "", "admin", "policy", "check").err, "checked", "policy check")
}

func TestShellWithATerminal(t *testing.T) {
	up(t, "tty")
	cmd := exec.Command(bin, "exec", "tty")
	cmd.Env = append(os.Environ(), "BERTH_CONTEXT="+kubeCtx, "BERTH_USER="+principal, "BERTH_GRACE=90")
	f, err := pty.Start(cmd)
	if err != nil {
		t.Skip("no pty: ", err)
	}
	defer f.Close()
	var buf bytes.Buffer
	go io.Copy(&buf, f)
	time.Sleep(4 * time.Second)
	f.Write([]byte("echo marker-$((6*7)); exit 3\n"))
	err = cmd.Wait()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	}
	out := buf.String()
	contains(t, out, "── berth lease tty", "the banner")
	contains(t, out, "/run/berth/gen", "the mount map")
	contains(t, out, "marker-42", "the shell ran the command")
	if code != 3 {
		t.Errorf("the shell's exit code must be kept: %d\n%s", code, out)
	}
	contains(t, out, "has no sessions left", "the exit message")
	if strings.Contains(out, "command terminated with exit code") {
		t.Error("no kubectl-style noise")
	}
}

// A cluster that is only the current kubectl context is refused unless it is kind; a cluster the person names is theirs to use.
func TestNonKindContextIsRefusedUnlessNamed(t *testing.T) {
	kc := filepath.Join(t.TempDir(), "kubeconfig")
	cfg := "apiVersion: v1\nkind: Config\ncurrent-context: arn:aws:eks:us-east-2:1:cluster/production\n" +
		"clusters: [{name: c, cluster: {server: \"https://127.0.0.1:1\"}}]\nusers: [{name: u, user: {token: x}}]\n" +
		"contexts: [{name: arn:aws:eks:us-east-2:1:cluster/production, context: {cluster: c, user: u}}]\n"
	if err := os.WriteFile(kc, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	run := func(env []string, args ...string) string {
		cmd := exec.Command(bin, append(append([]string{}, args...), "ps")...)
		cmd.Env = append(os.Environ(), append([]string{"KUBECONFIG=" + kc, "BERTH_CONTEXT="}, env...)...)
		out, _ := cmd.CombinedOutput()
		return string(out)
	}
	prod := "arn:aws:eks:us-east-2:1:cluster/production"
	if out := run(nil); !strings.Contains(out, "not a kind cluster") || !strings.Contains(out, "--context") || !strings.Contains(out, "BERTH_CONTEXT") {
		t.Errorf("an implicit non-kind context must be refused, naming it and how to name one: %s", out)
	}
	if out := run([]string{"BERTH_CONTEXT=" + prod}); strings.Contains(out, "not a kind cluster") {
		t.Errorf("a context named in BERTH_CONTEXT must get past the check: %s", out)
	}
	if out := run(nil, "--context", prod); strings.Contains(out, "not a kind cluster") {
		t.Errorf("a context named with --context must get past the check: %s", out)
	}
	if out := run(nil, "-c", prod); strings.Contains(out, "not a kind cluster") {
		t.Errorf("a context named with -c must get past the check: %s", out)
	}
	if out := run([]string{"BERTH_ALLOW_REMOTE=1"}); !strings.Contains(out, "not a kind cluster") {
		t.Errorf("BERTH_ALLOW_REMOTE is gone and must not confirm anything: %s", out)
	}
}

// readyAt is where the ready line of lease name starts in berth up's messages (-1 when there is none). The line is `ready in 9.4s: berth exec NAME`, and
// after a slow start `ready in 56s (waiting for a node 41s, copying 9s): berth exec NAME`.
func readyAt(msgs, name string) int {
	re := regexp.MustCompile(`ready in [0-9.]+(?:s|m[0-9]{2}s)(?: \([^)\n]*\))?: berth exec ` + regexp.QuoteMeta(name) + `\b`)
	if loc := re.FindStringIndex(msgs); loc != nil {
		return loc[0]
	}
	return -1
}
