package lease

import (
	"bytes"
	"io"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Marble-rnd/berth/internal/tarx"
)

// The scripts that run inside a lease (cp, jobs, the banner, the session count) are POSIX sh: a bare Alpine has no bash. These tests run each of them with
// every POSIX shell this machine has (sh, dash, busybox ash) and, when docker is available, inside stock Alpine and Debian containers, which is what a lease is.

type shellRunner struct {
	name  string
	argv  []string // the shell and its -c: ["dash", "-c"]
	image string   // set for a container runner
}

const (
	alpineImage = "public.ecr.aws/docker/library/alpine:3.22"
	debianImage = "public.ecr.aws/docker/library/debian:13"
)

func dockerUsable() bool {
	return exec.Command("docker", "version", "--format", "{{.Server.Version}}").Run() == nil
}

func localShells() []shellRunner {
	var out []shellRunner
	seen := map[string]bool{}
	for _, name := range []string{"sh", "dash"} {
		if p, err := exec.LookPath(name); err == nil {
			if real, err := filepath.EvalSymlinks(p); err == nil && seen[real] {
				continue
			} else if err == nil {
				seen[real] = true
			}
			out = append(out, shellRunner{name: name, argv: []string{p, "-c"}})
		}
	}
	if p, err := exec.LookPath("busybox"); err == nil {
		out = append(out, shellRunner{name: "busybox-ash", argv: []string{p, "sh", "-c"}})
	}
	return out
}

func containerShells() []shellRunner {
	if !dockerUsable() {
		return nil
	}
	return []shellRunner{
		{name: "alpine-ash", image: alpineImage, argv: []string{"sh", "-c"}},
		{name: "debian-dash", image: debianImage, argv: []string{"sh", "-c"}},
	}
}

// run runs script with args ($1...) and stdin. dir is a directory that exists on the machine and, for a container, is mounted at the same path; home is
// the HOME of the script. It returns stdout, stderr and the exit code.
func (r shellRunner) run(t *testing.T, dir, home string, stdin io.Reader, script string, args ...string) (string, string, int) {
	t.Helper()
	var cmd *exec.Cmd
	if r.image == "" {
		full := append(append([]string{}, r.argv[1:]...), script, "_")
		cmd = exec.Command(r.argv[0], append(full, args...)...)
		cmd.Env = append(os.Environ(), "HOME="+home)
		cmd.Dir = dir
	} else {
		u, _ := user.Current()
		dargs := []string{"run", "--rm", "-i", "--user", u.Uid + ":" + u.Gid, "-v", dir + ":" + dir, "-w", dir, "-e", "HOME=" + home, r.image}
		dargs = append(dargs, r.argv...)
		dargs = append(dargs, script, "_")
		cmd = exec.Command("docker", append(dargs, args...)...)
	}
	var so, se bytes.Buffer
	cmd.Stdout, cmd.Stderr, cmd.Stdin = &so, &se, stdin
	err := cmd.Run()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatalf("%s: %v", r.name, err)
	}
	return so.String(), se.String(), code
}

func eachShell(t *testing.T, containers bool, fn func(t *testing.T, r shellRunner)) {
	t.Helper()
	runners := localShells()
	if containers {
		runners = append(runners, containerShells()...)
	}
	if len(runners) == 0 {
		t.Skip("no POSIX shell found")
	}
	for _, r := range runners {
		t.Run(r.name, func(t *testing.T) { fn(t, r) })
	}
}

func tarOf(t *testing.T, dir, name string) *bytes.Reader {
	t.Helper()
	var buf bytes.Buffer
	if err := tarx.Pack(&buf, filepath.Join(dir, name), nil); err != nil {
		t.Fatal(err)
	}
	return bytes.NewReader(buf.Bytes())
}

func writeTree(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, body := range files {
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func readFile(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		return "<" + err.Error() + ">"
	}
	return string(b)
}

// tempDir is a directory a container can mount: under the test's temp directory, which exists on the machine.
func tempDir(t *testing.T) string {
	t.Helper()
	d := t.TempDir()
	if err := os.Chmod(d, 0o755); err != nil {
		t.Fatal(err)
	}
	return d
}

func TestUploadScript(t *testing.T) {
	eachShell(t, true, func(t *testing.T, r shellRunner) {
		root := tempDir(t)
		src := filepath.Join(root, "src")
		writeTree(t, src, map[string]string{"proj/a.txt": "A", "proj/sub/b.txt": "B", "one.txt": "1"})
		home := filepath.Join(root, "home")
		os.MkdirAll(home, 0o755)

		up := func(dst, srcName string) (string, int) {
			_, se, code := r.run(t, root, home, tarOf(t, src, srcName), upScript, dst, srcName)
			return se, code
		}
		// a destination that does not exist yet (and neither do its parents): the folder becomes the destination
		if se, code := up(filepath.Join(root, "new", "deep", "proj"), "proj"); code != 0 {
			t.Fatalf("new destination: exit %d: %s", code, se)
		}
		if got := readFile(t, filepath.Join(root, "new", "deep", "proj", "sub", "b.txt")); got != "B" {
			t.Errorf("new destination: %q", got)
		}
		// a destination that exists as a directory: the folder goes inside it
		os.MkdirAll(filepath.Join(root, "existing"), 0o755)
		if se, code := up(filepath.Join(root, "existing"), "proj"); code != 0 {
			t.Fatalf("existing directory: exit %d: %s", code, se)
		}
		if got := readFile(t, filepath.Join(root, "existing", "proj", "a.txt")); got != "A" {
			t.Errorf("existing directory: %q", got)
		}
		// a trailing slash means "into this directory", made if missing
		if se, code := up(filepath.Join(root, "slash")+"/", "proj"); code != 0 {
			t.Fatalf("trailing slash: exit %d: %s", code, se)
		}
		if got := readFile(t, filepath.Join(root, "slash", "proj", "a.txt")); got != "A" {
			t.Errorf("trailing slash: %q", got)
		}
		// a file to a new name
		if se, code := up(filepath.Join(root, "renamed.txt"), "one.txt"); code != 0 {
			t.Fatalf("file: exit %d: %s", code, se)
		}
		if got := readFile(t, filepath.Join(root, "renamed.txt")); got != "1" {
			t.Errorf("file to a new name: %q", got)
		}
		// replacing what is there
		if se, code := up(filepath.Join(root, "new", "deep", "proj"), "proj"); code != 0 {
			t.Fatalf("replace: exit %d: %s", code, se)
		}
		// ~ is the home: ~/x, ~ itself, and nothing at all
		if se, code := up("~/in-home/proj", "proj"); code != 0 {
			t.Fatalf("~/path: exit %d: %s", code, se)
		}
		if got := readFile(t, filepath.Join(home, "in-home", "proj", "a.txt")); got != "A" {
			t.Errorf("~/path: %q", got)
		}
		for _, dst := range []string{"~", "", "~/"} {
			if se, code := up(dst, "proj"); code != 0 {
				t.Fatalf("destination %q: exit %d: %s", dst, code, se)
			}
			if got := readFile(t, filepath.Join(home, "proj", "a.txt")); got != "A" {
				t.Errorf("destination %q: %q", dst, got)
			}
		}
	})
}

// berth cp . LEASE:path: the source "." must be sent under the folder's real name (CopyTo resolves it with filepath.Abs before packing).
func TestUploadOfTheCurrentDirectory(t *testing.T) {
	eachShell(t, true, func(t *testing.T, r shellRunner) {
		root := tempDir(t)
		proj := filepath.Join(root, "src", "proj")
		writeTree(t, proj, map[string]string{"sub/a.txt": "x"})
		t.Chdir(proj)
		abs, err := filepath.Abs(".")
		if err != nil || filepath.Base(abs) != "proj" {
			t.Fatalf("Abs(.) = %q, %v", abs, err)
		}
		var buf bytes.Buffer
		if err := tarx.Pack(&buf, abs, nil); err != nil {
			t.Fatal(err)
		}
		dst := filepath.Join(root, "work", "proj")
		if _, se, code := r.run(t, root, root, bytes.NewReader(buf.Bytes()), upScript, dst, filepath.Base(abs)); code != 0 {
			t.Fatalf("upload of . failed: exit %d: %s", code, se)
		}
		if got := readFile(t, filepath.Join(dst, "sub", "a.txt")); got != "x" {
			t.Errorf("file missing after copying the current directory: %q", got)
		}
		// and the unresolved form is what failed for the user: base "." cannot be moved
		var raw bytes.Buffer
		if err := tarx.Pack(&raw, ".", nil); err != nil {
			t.Fatal(err)
		}
		if _, _, code := r.run(t, root, root, bytes.NewReader(raw.Bytes()), upScript, filepath.Join(root, "w2", "proj"), "."); code == 0 {
			t.Error("expected the old behaviour (base .) to fail, which is why CopyTo resolves the path")
		}
	})
}

func TestUploadToAnImpossibleDestinationFailsBeforeReadingAnything(t *testing.T) {
	eachShell(t, false, func(t *testing.T, r shellRunner) {
		// a regular file where a directory is needed: mkdir -p cannot succeed, whoever runs this
		root := tempDir(t)
		blocker := filepath.Join(root, "file")
		writeTree(t, root, map[string]string{"file": ""})
		// stdin that would block for a long time if the script waited for the stream
		pr, pw, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		defer pw.Close()
		done := make(chan int, 1)
		go func() {
			_, _, code := r.run(t, root, root, pr, upScript, filepath.Join(blocker, "x", "proj"), "proj")
			done <- code
		}()
		select {
		case code := <-done:
			if code == 0 {
				t.Fatal("expected a failure")
			}
		case <-time.After(15 * time.Second):
			t.Fatal("the script waited for the upload before failing")
		}
	})
}

func TestDownloadScript(t *testing.T) {
	eachShell(t, true, func(t *testing.T, r shellRunner) {
		root := tempDir(t)
		home := filepath.Join(root, "home")
		writeTree(t, home, map[string]string{"work/proj/a.txt": "A", "work/proj/skip/c.txt": "C", "top.txt": "T"})
		listing := func(args ...string) (string, string, int) {
			so, se, code := r.run(t, root, home, nil, downScript, args...)
			tl := exec.Command("tar", "-tf", "-")
			plain, gerr := tarx.MaybeGunzip(strings.NewReader(so), 0, nil) // the script sends gzip when the shell's image has gzip, plain tar otherwise
			if gerr != nil {
				t.Fatal(gerr)
			}
			tl.Stdin = plain
			names, _ := tl.Output()
			return string(names), se, code
		}
		if names, se, code := listing(filepath.Join(home, "work", "proj")); code != 0 || !strings.Contains(names, "proj/a.txt") {
			t.Errorf("absolute path: exit %d names %q: %s", code, names, se)
		}
		if names, se, code := listing(filepath.Join(home, "work", "proj") + "/"); code != 0 || !strings.Contains(names, "proj/sub") && !strings.Contains(names, "proj/a.txt") {
			t.Errorf("trailing slash: exit %d names %q: %s", code, names, se)
		}
		if names, se, code := listing("~/work/proj"); code != 0 || !strings.Contains(names, "proj/a.txt") {
			t.Errorf("~/path: exit %d names %q: %s", code, names, se)
		}
		if names, se, code := listing("~/top.txt"); code != 0 || !strings.Contains(names, "top.txt") {
			t.Errorf("a file: exit %d names %q: %s", code, names, se)
		}
		if names, se, code := listing(filepath.Join(home, "work", "proj"), "--exclude", "skip"); code != 0 || strings.Contains(names, "c.txt") || !strings.Contains(names, "a.txt") {
			t.Errorf("--exclude: exit %d names %q: %s", code, names, se)
		}
		if _, se, code := listing("~/nope"); code != 3 || !strings.Contains(se, "no such file on the lease") {
			t.Errorf("a missing file: exit %d: %s", code, se)
		}
	})
}

// The banner printed before an interactive shell, and the session count: both ran under bash and must run under any sh.
func TestBannerAndSessionCountScripts(t *testing.T) {
	eachShell(t, true, func(t *testing.T, r shellRunner) {
		root := tempDir(t)
		so, _, _ := r.run(t, root, root, nil, bannerScript, "lease x (class human)", "/home/runner|keeps|your home|volume home|", root+"|ephemeral|work dir|emptyDir|")
		for _, want := range []string{"── lease x (class human)", "PATH", "KEEPS", "/home/runner", "your home", "ephemeral", "work dir", "everything else"} {
			if !strings.Contains(so, want) {
				t.Errorf("banner lacks %q:\n%s", want, so)
			}
		}
		// the size column for a path that exists is "used/size" (df -P -h): something with a slash
		found := false
		for _, line := range strings.Split(so, "\n") {
			if strings.Contains(line, "work dir") && strings.Contains(line, "/") && strings.Count(line, "/") >= 1 {
				found = true
			}
		}
		if !found {
			t.Errorf("banner has no size for an existing path:\n%s", so)
		}
		so, _, code := r.run(t, root, root, nil, countSessions)
		if code != 0 || strings.TrimSpace(so) != "0" {
			t.Errorf("session count: %q exit %d", so, code)
		}
	})
}
