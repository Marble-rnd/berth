//go:build e2e

package e2e

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// psStatus is the STATUS column of `berth ps -a` for a lease ("" when it is not listed).
func psStatus(name string) string {
	for _, line := range strings.Split(berth(nil, "", "ps", "-a").out, "\n") {
		f := strings.Fields(line)
		if len(f) >= 5 && f[0] == name {
			return f[4]
		}
	}
	return ""
}

// endedAfter polls until the lease is no longer Running and says how long that took from since; ok is false when it did not end within max.
func endedAfter(name string, since time.Time, max time.Duration) (d time.Duration, ok bool) {
	for time.Since(since) < max {
		if s := psStatus(name); s != "Running" {
			return time.Since(since), true
		}
		time.Sleep(500 * time.Millisecond)
	}
	return 0, false
}

// The lease timers and berth's own setup: berth opens sessions in a new lease to set it up (init steps, folders, staging) and those are not "a shell".
// Before the fix a lease whose person did not open a shell within the grace after `berth up` finished was ended under them (observed on a real cluster:
// up at 16:43:26, gone at 16:44:01, with nothing but the setup done).
//
//	BERTH_TOOLS=berth-tools:dev-... BERTH_TOOLBOX=berth-toolbox:dev-... BERTH_CONTEXT=kind-... go test -tags e2e ./e2e/ -run TestSetupIsNotAShell -v
func TestSetupIsNotAShell(t *testing.T) {
	tools, toolbox := os.Getenv("BERTH_TOOLS"), os.Getenv("BERTH_TOOLBOX")
	if tools == "" || toolbox == "" {
		t.Skip("set BERTH_TOOLS and BERTH_TOOLBOX to images loaded into the cluster")
	}
	t.Cleanup(setPolicy(t, toolsPolicy(tools, toolbox)))
	t.Setenv("BERTH_IMAGE", "")

	// grace 5 s, idle 40 s: a lease that nobody entered lives 40 s after its setup, a lease someone left lives 5 s after
	timers := []string{"BERTH_GRACE=5", "BERTH_IDLE=40"}
	const grace = 5 * time.Second

	dir := t.TempDir()
	proj := filepath.Join(dir, "proj")
	writeFiles(t, proj, map[string]string{"marker.txt": "marker-v1"})
	// berth-init looks at its sessions every 2 seconds, so a copy that is over in a fraction of a second is never seen (and never triggered the old bug):
	// the folders and the file below take a few seconds to send, like a real ~/.claude does
	big := filepath.Join(proj, "big.bin")
	if f, err := os.Create(big); err != nil { // sparse: costs no disk here, and takes a few seconds to send
		t.Fatal(err)
	} else if err := f.Truncate(700 << 20); err != nil {
		t.Fatal(err)
	} else {
		f.Close()
	}
	cfg := filepath.Join(dir, "cfg.yaml")
	if err := os.WriteFile(cfg, []byte(fmt.Sprintf("sync:\n  - { src: %s, dst: synced/proj, max: 1GB }\n", proj)), 0o644); err != nil {
		t.Fatal(err)
	}
	must(t, berth(nil, "", "config", cfg), "config")
	t.Cleanup(func() {
		empty := filepath.Join(t.TempDir(), "empty.yaml")
		_ = os.WriteFile(empty, nil, 0o644)
		berth(nil, "", "config", empty)
	})
	names := []string{"tm-init", "tm-sync", "tm-cp", "tm-user", "tm-job"} // one after another: a person has a pod quota
	t.Cleanup(func() { berth(nil, "", append([]string{"down", "-y"}, names...)...) })

	start := func(t *testing.T, name string, extra ...string) {
		t.Helper()
		args := append([]string{"up", "alpine322", "--name", name, "--tools", "none", "--no-aws"}, extra...)
		must(t, berth(timers, "", args...), "up "+name)
	}
	aliveAfter := func(t *testing.T, name string, wait time.Duration, what string) {
		t.Helper()
		time.Sleep(wait)
		if s := psStatus(name); s != "Running" {
			t.Fatalf("%s: lease %s is %q %s after setup, want Running (grace is %s, idle 40s)", what, name, s, wait, grace)
		}
	}

	// a lease that only had setup sessions is not "used": it is alive well past the grace, can still be entered, and only then has the grace
	t.Run("an init step", func(t *testing.T) {
		start(t, "tm-init", "--init", "sleep 3")
		aliveAfter(t, "tm-init", grace+9*time.Second, "init step")
		must(t, berth(timers, "", "exec", "tm-init", "true"), "the lease can still be entered")
		if d, ok := endedAfter("tm-init", time.Now(), 30*time.Second); !ok || d < 2*time.Second {
			t.Errorf("after a person's session the grace (5s) applies: ended=%v after %s", ok, d)
		}
	})
	t.Run("a folder from sync", func(t *testing.T) {
		start(t, "tm-sync")
		aliveAfter(t, "tm-sync", grace+9*time.Second, "sync")
		contains(t, must(t, berth(timers, "", "exec", "tm-sync", "cat", "synced/proj/marker.txt"), "exec").out, "marker-v1", "the synced folder arrived")
	})
	// a person's own copy, before they ever opened a shell, is not a shell either
	t.Run("berth cp", func(t *testing.T) {
		start(t, "tm-cp")
		f := filepath.Join(t.TempDir(), "f.bin")
		if err := os.WriteFile(f, make([]byte, 200<<20), 0o644); err != nil {
			t.Fatal(err)
		}
		must(t, berth(timers, "", "cp", f, "tm-cp:copied.bin"), "cp")
		aliveAfter(t, "tm-cp", grace+9*time.Second, "cp")
	})
	// a person's session still gives the grace: the lease ends about 5 s after it closes
	t.Run("a user session", func(t *testing.T) {
		start(t, "tm-user")
		must(t, berth(timers, "", "exec", "tm-user", "sleep", "2"), "exec")
		since := time.Now()
		d, ok := endedAfter("tm-user", since, 40*time.Second)
		if !ok || d > 18*time.Second {
			t.Errorf("a lease must end about the grace (5s) after the last session closed: ended=%v after %s", ok, d)
		}
	})
	// a detached job is a session of its own: unchanged by the fix
	t.Run("a job", func(t *testing.T) {
		start(t, "tm-job")
		// a finished job holds the lease for BERTH_JOB_KEEP seconds so its results can be fetched; a short one keeps this test short
		must(t, berth(append([]string{"BERTH_JOB_KEEP=2"}, timers...), "", "exec", "-d", "tm-job", "sleep", "14"), "exec -d")
		time.Sleep(10 * time.Second)
		if s := psStatus("tm-job"); s != "Running" {
			t.Fatalf("a running job keeps its lease: %q", s)
		}
		if d, ok := endedAfter("tm-job", time.Now(), 40*time.Second); !ok {
			t.Errorf("the lease must end after its job did, the keep (2s) and the grace (5s) passed: still running after %s", d)
		}
	})
}
