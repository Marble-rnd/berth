package lease

import (
	"os/exec"
	"strings"
	"testing"
)

// The job scripts keep their state under /tmp/berth-jobs and /tmp/berth-sessions in the lease, so they run in a container, where that is the container's own
// /tmp: one docker run drives start, top, logs, wait and kill the way berth does (each as its own `sh -c SCRIPT _ ARGS`), on an image without bash (Alpine)
// and with dash (Debian: it has bash, but the scripts do not use it).
func TestJobScriptsRunWithoutBash(t *testing.T) {
	if !dockerUsable() {
		t.Skip("docker is not available")
	}
	driver := `export HOME=/tmp/h; mkdir -p /tmp/berth-sessions $HOME/sub
run() { sh -c "$RUN" _ "$@"; }
n=$(run 30 "" sh -c 'echo out-line; echo err-line >&2; exit 3'); echo "job=$n"
sh -c "$WAIT" _ "$n"; echo "wait=$?"
echo "--- logs"; sh -c "$LOGS" _ "$n" cat all; sh -c "$LOGS" _ last cat 1; sh -c "$LOGS" _ "$n" follow all; echo "follow=$?"
echo "--- cmd file"; cat /tmp/berth-jobs/$n/cmd
n2=$(run 30 "" echo "two words" 'it'"'"'s' '$HOME'); echo "job2=$n2"; sh -c "$WAIT" _ "$n2"; echo "--- cmd file 2"; cat /tmp/berth-jobs/$n2/cmd; cat /tmp/berth-jobs/$n2/out
n3=$(run 0 sub pwd); sh -c "$WAIT" _ "$n3"; echo "--- relative dir"; cat /tmp/berth-jobs/$n3/out
n4=$(run 0 /nonexistent true); sh -c "$WAIT" _ "$n4"; echo "badcwd=$?"; cat /tmp/berth-jobs/$n4/out
n5=$(run 60 "" sleep 60); echo "job5=$n5"
echo "--- top while running"; sh -c "$TOP" _
sh -c "$KILL" _ "$n5"; echo "kill=$?"; sh -c "$WAIT" _ "$n5"; echo "waitkilled=$?"
sh -c "$KILL" _ "$n5"; echo "killagain=$?"
echo "--- top after"; sh -c "$TOP" _
sh -c "$WAIT" _ 99; echo "nojob=$?"
sh -c "$LOGS" _ last cat all >/dev/null; echo "last=$?"`
	for _, image := range []string{alpineImage, debianImage} {
		t.Run(strings.TrimPrefix(image, "public.ecr.aws/docker/library/"), func(t *testing.T) {
			cmd := exec.Command("docker", "run", "--rm", "-e", "RUN="+runScript, "-e", "WAIT="+waitScript, "-e", "LOGS="+logsScript, "-e", "TOP="+topScript,
				"-e", "KILL="+killScript, image, "sh", "-c", driver)
			b, err := cmd.CombinedOutput()
			out := string(b)
			if err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			for _, want := range []string{
				"job=1", "wait=3",
				"out-line", "err-line", "follow=3",
				"job2=2", "'two words'", `'it'\''s'`, "'$HOME'", // quoted for display, and the arguments arrived as they were
				"two words it's $HOME",
				"/tmp/h/sub", // a relative directory is under the home
				"badcwd=127", "berth: cannot cd to /nonexistent",
				"job5=5", "JOB  STATUS", "running", "sleep 60",
				"kill=0", "waitkilled=143", "killagain=0", "exited 143",
				"nojob=4", "last=0",
			} {
				if !strings.Contains(out, want) {
					t.Errorf("missing %q in the output:\n%s", want, out)
				}
			}
			if strings.Contains(out, "not found") {
				t.Errorf("something the scripts need is missing in the image:\n%s", out)
			}
		})
	}
}
