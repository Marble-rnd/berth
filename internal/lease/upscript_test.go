package lease

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// runUp runs the lease-side upload script on this machine with the given tar stream on stdin.
func runUp(t *testing.T, stdin *bytes.Reader, dst, base string) (string, error) {
	t.Helper()
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("no bash")
	}
	cmd := exec.Command("bash", "-c", upScript, "_", dst, base)
	cmd.Stdin = stdin
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func tarOf(t *testing.T, dir, name string) *bytes.Reader {
	t.Helper()
	out, err := exec.Command("tar", "-C", dir, "-cf", "-", name).Output()
	if err != nil {
		t.Fatal(err)
	}
	return bytes.NewReader(out)
}

func TestUploadCreatesTheMissingDestination(t *testing.T) {
	src := t.TempDir()
	if err := os.MkdirAll(filepath.Join(src, "proj"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "proj", "a.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(t.TempDir(), "deep", "er", "proj")
	if out, err := runUp(t, tarOf(t, src, "proj"), dst, "proj"); err != nil {
		t.Fatalf("upload failed: %v\n%s", err, out)
	}
	if b, err := os.ReadFile(filepath.Join(dst, "a.txt")); err != nil || string(b) != "x" {
		t.Fatalf("file not in the new destination: %v %q", err, b)
	}
}

func TestUploadToAnImpossibleDestinationFailsBeforeReadingAnything(t *testing.T) {
	// a regular file where a directory is needed: mkdir -p cannot succeed, whoever runs this
	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	// stdin that would block for a long time if the script waited for the stream
	cmd := exec.Command("bash", "-c", upScript, "_", filepath.Join(blocker, "x", "proj"), "proj")
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer pw.Close()
	cmd.Stdin = pr
	done := make(chan error, 1)
	go func() { done <- cmd.Run() }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("expected a failure")
		}
	case <-time.After(10 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatal("the script waited for the upload before failing")
	}
}
