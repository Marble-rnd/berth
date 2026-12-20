package lease

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/Marble-rnd/berth/internal/kube"
)

// Detached jobs. State lives in /tmp/berth-jobs/N inside the lease (cmd, pid, out, rc, start). A running job is a registered session, so the
// lease stays alive for it (within the TTL); keep holds the lease for a while after the job ends so results can be fetched.
const runScript = `keep=$1; cdir=$2; shift 2
mkdir -p /tmp/berth-jobs; n=$(( $(cat /tmp/berth-jobs/.n 2>/dev/null || echo 0) + 1 )); echo $n > /tmp/berth-jobs/.n
d=/tmp/berth-jobs/$n; mkdir -p "$d"; { printf "%q " "$@"; echo; } > "$d/cmd"; date +%s > "$d/start"
setsid bash -c 'd=$1; keep=$2; cdir=$3; shift 3
  echo $$ > "$d/pid"; touch "/tmp/berth-sessions/$$"; trap "rm -f /tmp/berth-sessions/$$" EXIT
  cd "$HOME/$cdir" 2>/dev/null || { echo "berth: cannot cd to $cdir" > "$d/out"; echo 127 > "$d/rc"; exit; }
  "$@" > "$d/out" 2>&1 < /dev/null; echo $? > "$d/rc"; sleep "$keep"' berth-job "$d" "$keep" "$cdir" "$@" > /dev/null 2>&1 < /dev/null &
for _ in $(seq 50); do [ -e "$d/pid" ] && break; sleep 0.1; done; echo $n`

const jobsScript = `for d in $(ls -d /tmp/berth-jobs/[0-9]* 2>/dev/null | sort -V); do id=${d##*/}; pid=$(cat "$d/pid" 2>/dev/null)
  if [ -e "$d/rc" ]; then st="exited $(cat "$d/rc")"; elif [ -n "$pid" ] && kill -0 "$pid" 2>/dev/null; then st=running; else st=lost; fi
  printf "%-4s %-11s %-7s %s\n" "$id" "$st" "$(( $(date +%s) - $(cat "$d/start") ))s" "$(cat "$d/cmd")"; done`

const logsScript = `d=/tmp/berth-jobs/$1; [ -d "$d" ] || { echo "berth: no job $1" >&2; exit 4; }
if [ "$2" != follow ]; then cat "$d/out"; exit 0; fi
tail -n +1 -f "$d/out" & t=$!; while [ ! -e "$d/rc" ]; do sleep 0.5; done; sleep 0.5; kill $t 2>/dev/null; exit "$(cat "$d/rc")"`

const waitScript = `d=/tmp/berth-jobs/$1; [ -d "$d" ] || { echo "berth: no job $1" >&2; exit 4; }; pid=$(cat "$d/pid" 2>/dev/null)
while [ ! -e "$d/rc" ]; do kill -0 "$pid" 2>/dev/null || { echo "berth: job $1 was lost" >&2; exit 125; }; sleep 1; done; exit "$(cat "$d/rc")"`

const killScript = `d=/tmp/berth-jobs/$1; [ -d "$d" ] || { echo "berth: no job $1" >&2; exit 4; }; [ -e "$d/rc" ] && { echo "job $1 already finished" >&2; exit 0; }
pid=$(cat "$d/pid"); kill -TERM -- "-$pid" 2>/dev/null; sleep 3; kill -KILL -- "-$pid" 2>/dev/null; [ -e "$d/rc" ] || echo 143 > "$d/rc"; echo "job $1 killed" >&2`

func (m *Manager) script(ctx context.Context, lease, script string, args ...string) (int, error) {
	cmd := append([]string{sessionBin, "bash", "-c", script, "_"}, args...)
	return m.KC.Exec(ctx, kube.ExecOptions{Namespace: m.NS, Pod: lease, Container: Container, Command: cmd, Stdout: m.Out, Stderr: m.Err})
}

// RunJob starts a command detached and returns its number.
func (m *Manager) RunJob(ctx context.Context, lease, cdir string, keep int, command []string) (string, error) {
	if len(command) == 0 {
		return "", fmt.Errorf("no command")
	}
	var out strings.Builder
	args := append([]string{strconv.Itoa(keep), cdir}, command...)
	cmd := append([]string{sessionBin, "bash", "-c", runScript, "_"}, args...)
	code, err := m.KC.Exec(ctx, kube.ExecOptions{Namespace: m.NS, Pod: lease, Container: Container, Command: cmd, Stdout: &out, Stderr: m.Err})
	if err != nil {
		return "", err
	}
	if code != 0 {
		return "", fmt.Errorf("could not start the job (exit %d)", code)
	}
	return strings.TrimSpace(out.String()), nil
}

func (m *Manager) Jobs(ctx context.Context, lease string) error {
	code, err := m.script(ctx, lease, jobsScript)
	if err == nil && code != 0 {
		err = fmt.Errorf("exit %d", code)
	}
	return err
}

// Logs prints a job's output. Following ends when the job does, with the job's exit code.
func (m *Manager) Logs(ctx context.Context, lease, job string, follow bool) (int, error) {
	mode := "cat"
	if follow {
		mode = "follow"
	}
	return m.script(ctx, lease, logsScript, job, mode)
}

// WaitJob blocks until the job ends and returns its exit code.
func (m *Manager) WaitJob(ctx context.Context, lease, job string) (int, error) {
	return m.script(ctx, lease, waitScript, job)
}

func (m *Manager) KillJob(ctx context.Context, lease, job string) (int, error) {
	return m.script(ctx, lease, killScript, job)
}
