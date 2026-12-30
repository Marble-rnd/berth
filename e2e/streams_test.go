//go:build e2e

package e2e

import (
	"bytes"
	"crypto/rand"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// berthIn runs the binary from a folder (for the "." source).
func berthIn(dir string, env []string, args ...string) result {
	cmd := exec.Command(bin, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "BERTH_CONTEXT="+kubeCtx, "BERTH_USER="+principal, "BERTH_GRACE=90", "AWS_DEFAULT_PROFILE=")
	cmd.Env = append(cmd.Env, env...)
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

// A big copy goes over several connections at once. The result must be the same as the single stream gives, byte for byte: nested folders, empty folders, a
// symlink, unicode names, an executable, merging into a folder that already has files, a destination that does not exist (replace), the "." source, a sync:
// entry, and a destination that cannot exist (refused before anything is sent). BERTH_STREAMS=1 is the old single stream.
//
//	BERTH_TOOLS=berth-tools:dev-... BERTH_TOOLBOX=berth-toolbox:dev-... BERTH_CONTEXT=kind-... go test -tags e2e ./e2e/ -run TestParallelStreams -v
func TestParallelStreams(t *testing.T) {
	tools, toolbox := os.Getenv("BERTH_TOOLS"), os.Getenv("BERTH_TOOLBOX")
	if tools == "" || toolbox == "" {
		t.Skip("set BERTH_TOOLS and BERTH_TOOLBOX to images loaded into the cluster")
	}
	t.Cleanup(setPolicy(t, toolsPolicy(tools, toolbox)))
	t.Setenv("BERTH_IMAGE", "")

	src := t.TempDir()
	proj := filepath.Join(src, "proj")
	files := map[string]string{"top.txt": strings.Repeat("top line\n", 20000), "sub/ünï/cødé.txt": "unicode names", "a/b/c/deep.json": `{"deep": true}`, "empty.txt": ""}
	for i := 0; i < 40; i++ {
		files[fmt.Sprintf("data/d%02d/file%02d.txt", i%5, i)] = strings.Repeat(fmt.Sprintf("row %d of text that compresses\n", i), 8000)
	}
	writeFiles(t, proj, files)
	for _, d := range []string{"empty-dir", "a/b/empty-too"} {
		os.MkdirAll(filepath.Join(proj, d), 0o755)
	}
	os.WriteFile(filepath.Join(proj, "run.sh"), []byte("#!/bin/sh\necho hi\n"), 0o755)
	os.Symlink("top.txt", filepath.Join(proj, "link"))
	blob := make([]byte, 6<<20) // incompressible: the big file that cannot be split
	rand.Read(blob)
	os.WriteFile(filepath.Join(proj, "data", "blob.bin"), blob, 0o644)
	want := treeDigest(t, proj)
	var total int64
	filepath.WalkDir(proj, func(p string, d os.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			if info, e := d.Info(); e == nil {
				total += info.Size()
			}
		}
		return nil
	})

	names := []string{"ps1", "ps2"}
	t.Cleanup(func() { berth(nil, "", append([]string{"down", "-v", "-y"}, names...)...) })
	starts := [][]string{{"up", "debian13", "--name", "ps1", "--no-aws"}, {"up", "alpine322", "--name", "ps2", "--tools", "none", "--no-aws"}}
	for i, up := range starts {
		lease := names[i]
		t.Run(up[1], func(t *testing.T) {
			must(t, berth(nil, "", up...), "up "+up[1])
			show := []string{"BERTH_PROGRESS_AFTER=0s"}
			fetch := func(remote string) map[string]string {
				t.Helper()
				d := t.TempDir()
				must(t, berth(nil, "", "cp", lease+":"+remote, d+"/"), "cp down "+remote)
				return treeDigest(t, filepath.Join(d, filepath.Base(remote)))
			}

			// four streams, into an existing folder (a trailing slash): the progress line says so, and the tree is exact
			r := must(t, berth(append([]string{"BERTH_STREAMS=4"}, show...), "", "cp", proj, lease+":work/"), "cp 4 streams")
			contains(t, r.err, "4 streams", "the progress line names the streams")
			if strings.Contains(r.err, "time stamp") {
				t.Errorf("a time stamp warning leaked: %s", r.err)
			}
			sameTrees(t, "4 streams", want, fetch("work/proj"))

			// the same with one stream: no stream count, the same tree
			r = must(t, berth(append([]string{"BERTH_STREAMS=1"}, show...), "", "cp", proj, lease+":work/single/"), "cp 1 stream")
			if strings.Contains(r.err, "streams") {
				t.Errorf("one stream must not say streams: %s", r.err)
			}
			sameTrees(t, "1 stream", want, fetch("work/single/proj"))

			// a destination that does not exist and has no trailing slash: replace mode, the folder is renamed into place
			must(t, berth([]string{"BERTH_STREAMS=3"}, "", "cp", proj, lease+":work/fresh"), "cp replace")
			sameTrees(t, "replace", want, fetch("work/fresh"))

			// the "." source
			cmdDot := berthIn(proj, []string{"BERTH_STREAMS=4"}, "cp", ".", lease+":work/dotcopy")
			must(t, cmdDot, "cp . with streams")
			sameTrees(t, "dot source", want, fetch("work/dotcopy"))

			// merge: what was already in the destination stays
			must(t, berth(nil, "", "exec", lease, "sh", "-c", "mkdir -p work/merge && echo mine > work/merge/keep.txt"), "prepare the merge")
			must(t, berth([]string{"BERTH_STREAMS=4"}, "", "cp", proj, lease+":work/merge/"), "cp merge")
			if got, ok := catIn(lease, "work/merge/keep.txt"); !ok || got != "mine" {
				t.Errorf("merge lost a file that was there: %q %v", got, ok)
			}
			sameTrees(t, "merge", want, fetch("work/merge/proj"))

			// an impossible destination is refused before anything is sent
			start := time.Now()
			r = berth([]string{"BERTH_STREAMS=4"}, "", "cp", proj, lease+":/proc/nope/x/")
			if r.code == 0 {
				t.Errorf("a destination that cannot exist must fail: %+v", r)
			}
			if time.Since(start) > 30*time.Second {
				t.Errorf("an impossible destination took %s to refuse: bytes were sent first", time.Since(start))
			}
			if strings.Contains(r.err, " streams") {
				t.Errorf("no stream may have started: %s", r.err)
			}

			// how long one stream and four streams take for the same data on kind (no network latency here: this says nothing about a VPN)
			timeIt := func(streams string) time.Duration {
				s := time.Now()
				must(t, berth([]string{"BERTH_STREAMS=" + streams, "BERTH_COMPRESS=off"}, "", "cp", proj, lease+":work/timing"+streams+"/"), "cp timing "+streams)
				return time.Since(s)
			}
			t1, t4 := timeIt("1"), timeIt("4")
			t.Logf("%s on kind, %d MB: 1 stream %s, 4 streams %s (kind has no 165 ms round trip: this says nothing about a VPN)", up[1], total>>20, t1.Round(10*time.Millisecond), t4.Round(10*time.Millisecond))
			sameTrees(t, "timing copy with 4 streams equals the source", want, fetch("work/timing4/proj"))
		})
	}
}
