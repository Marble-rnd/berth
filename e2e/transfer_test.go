//go:build e2e

package e2e

import (
	"crypto/rand"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

// treeDigest describes a folder: for each path its kind, mode and content (or link target), so two trees can be compared exactly.
func treeDigest(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		if rel == "." {
			return nil
		}
		info, err := os.Lstat(p)
		if err != nil {
			return err
		}
		switch {
		case info.Mode()&os.ModeSymlink != 0:
			l, _ := os.Readlink(p)
			out[rel] = "link->" + l
		case info.IsDir():
			out[rel] = "dir"
		default:
			b, _ := os.ReadFile(p)
			out[rel] = fmt.Sprintf("file %o %d %x", info.Mode().Perm(), len(b), b[:min(len(b), 64)])
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func sameTrees(t *testing.T, what string, a, b map[string]string) {
	t.Helper()
	var keys []string
	for k := range a {
		keys = append(keys, k)
	}
	for k := range b {
		if _, ok := a[k]; !ok {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	for _, k := range keys {
		if a[k] != b[k] {
			t.Errorf("%s: %s differs: %q vs %q", what, k, a[k], b[k])
		}
	}
}

// Transfers are gzip compressed and the lease reads them with its own tar: busybox on a bare Alpine, GNU tar on Debian. A tree with text, unicode names, an
// empty file, an executable, a symlink and a file whose time is in the future goes up and comes back byte for byte; the progress line says "smaller" for text
// and not for a folder of mostly mp4; BERTH_COMPRESS=off sends plain tar; the lease's tar does not warn about the future time stamp.
//
//	BERTH_TOOLS=berth-tools:dev-... BERTH_TOOLBOX=berth-toolbox:dev-... BERTH_CONTEXT=kind-... go test -tags e2e ./e2e/ -run TestTransfersAreCompressed -v
func TestTransfersAreCompressed(t *testing.T) {
	tools, toolbox := os.Getenv("BERTH_TOOLS"), os.Getenv("BERTH_TOOLBOX")
	if tools == "" || toolbox == "" {
		t.Skip("set BERTH_TOOLS and BERTH_TOOLBOX to images loaded into the cluster")
	}
	t.Cleanup(setPolicy(t, toolsPolicy(tools, toolbox)))
	t.Setenv("BERTH_IMAGE", "")

	src := t.TempDir()
	proj := filepath.Join(src, "proj")
	writeFiles(t, proj, map[string]string{
		"big.txt":          strings.Repeat("a line of text that compresses very well\n", 60000), // about 2.4 MB
		"sub/ünï/cødé.txt": "unicode names",
		"sub/empty.txt":    "",
		"data.json":        `{"k": [1, 2, 3]}`,
	})
	os.WriteFile(filepath.Join(proj, "run.sh"), []byte("#!/bin/sh\necho hi\n"), 0o755)
	os.Symlink("data.json", filepath.Join(proj, "link"))
	future := time.Now().Add(2 * time.Hour)
	os.Chtimes(filepath.Join(proj, "data.json"), future, future)
	media := filepath.Join(src, "media")
	os.MkdirAll(media, 0o755)
	mp4 := make([]byte, 3<<20)
	rand.Read(mp4)
	os.WriteFile(filepath.Join(media, "clip.mp4"), mp4, 0o644)
	os.WriteFile(filepath.Join(media, "notes.txt"), []byte("notes"), 0o644)

	names := []string{"tr1", "tr2"}
	t.Cleanup(func() { berth(nil, "", append([]string{"down", "-v", "-y"}, names...)...) })
	starts := [][]string{{"up", "debian13", "--name", "tr1", "--no-aws"}, {"up", "alpine322", "--name", "tr2", "--tools", "none", "--no-aws"}}
	for i, up := range starts {
		lease := names[i]
		t.Run(up[1], func(t *testing.T) {
			must(t, berth(nil, "", up...), "up "+up[1])
			show := []string{"BERTH_PROGRESS_AFTER=0s"}

			// text goes up compressed and arrives exactly
			r := must(t, berth(show, "", "cp", proj, lease+":work/"), "cp up")
			contains(t, r.err, "smaller", "the progress line says the stream was compressed")
			if strings.Contains(r.err, "time stamp") {
				t.Errorf("the lease's tar warned about the future time stamp: %s", r.err)
			}
			down := t.TempDir()
			must(t, berth(show, "", "cp", lease+":work/proj", down+"/"), "cp down")
			sameTrees(t, "round trip", treeDigest(t, proj), treeDigest(t, filepath.Join(down, "proj")))
			if r := berth(nil, "", "exec", lease, "sh", "-c", "test -x work/proj/run.sh && test -L work/proj/link && test -s work/proj/big.txt && test ! -s work/proj/sub/empty.txt"); r.code != 0 {
				t.Errorf("mode, symlink or empty file wrong in the lease: %s", r.err)
			}

			// BERTH_COMPRESS=off: plain tar, same result
			r = must(t, berth(append([]string{"BERTH_COMPRESS=off"}, show...), "", "cp", proj, lease+":work/plain"), "cp up, compression off")
			if strings.Contains(r.err, "smaller") {
				t.Errorf("BERTH_COMPRESS=off must send plain tar: %s", r.err)
			}
			down2 := t.TempDir()
			must(t, berth(nil, "", "cp", lease+":work/plain", down2+"/"), "cp down plain")
			sameTrees(t, "plain round trip", treeDigest(t, proj), treeDigest(t, filepath.Join(down2, "plain")))

			// a folder that is mostly mp4 is not compressed
			r = must(t, berth(show, "", "cp", media, lease+":work/"), "cp media")
			if strings.Contains(r.err, "smaller") {
				t.Errorf("a folder of mostly mp4 must go as it is: %s", r.err)
			}
			if got, ok := catIn(lease, "work/media/notes.txt"); !ok || got != "notes" {
				t.Errorf("notes.txt: %q %v", got, ok)
			}
		})
	}
}
