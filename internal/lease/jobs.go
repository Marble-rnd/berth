package lease

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/Marble-rnd/berth/internal/kube"
)

// Every script here is POSIX sh and runs as `sh -c` in the lease: an image does not have to have bash (a bare Alpine has none).
// Detached jobs. State lives in /tmp/berth-jobs/N inside the lease (cmd, pid, out, rc, start). A running job is a registered session, so the
// lease stays alive for it (within the TTL); keep holds the lease for a while after the job ends so results can be fetched.
const runScript = `keep=$1; cdir=$2; shift 2
mkdir -p /tmp/berth-jobs; n=$(( $(cat /tmp/berth-jobs/.n 2>/dev/null || echo 0) + 1 )); echo $n > /tmp/berth-jobs/.n
d=/tmp/berth-jobs/$n; mkdir -p "$d"; date +%s > "$d/start"
# the command as it is shown by berth top: arguments with anything unusual in them are single-quoted (POSIX sh has no printf %q)
q() { case $1 in ''|*[!A-Za-z0-9_@%+=:,./-]*) printf "'%s' " "$(printf %s "$1" | sed "s/'/'\\\\''/g")" ;; *) printf '%s ' "$1" ;; esac; }
{ for a in "$@"; do q "$a"; done; echo; } > "$d/cmd"
setsid sh -c 'd=$1; keep=$2; cdir=$3; shift 3
  echo $$ > "$d/pid"; touch "/tmp/berth-sessions/$$"; trap "rm -f /tmp/berth-sessions/$$" EXIT
  case $cdir in /*) t=$cdir;; *) t=$HOME/$cdir;; esac; cd "$t" 2>/dev/null || { echo "berth: cannot cd to $cdir" > "$d/out"; echo 127 > "$d/rc"; exit; }
  "$@" > "$d/out" 2>&1 < /dev/null; echo $? > "$d/rc"; sleep "$keep"' berth-job "$d" "$keep" "$cdir" "$@" > /dev/null 2>&1 < /dev/null &
for _ in $(seq 50); do [ -e "$d/pid" ] && break; sleep 0.1; done; echo $n`

// jobSel picks the job a script works on: the number it was given, or the latest one when it was given "last". It sets d to the job's directory
// and j to its number, and exits 4 when there is no such job.
const jobSel = `j=$1; if [ "$j" = last ]; then j=$(ls /tmp/berth-jobs 2>/dev/null | grep -E '^[0-9]+$' | sort -n | tail -1); fi
[ -n "$j" ] && [ -d "/tmp/berth-jobs/$j" ] || { if [ "$1" = last ]; then echo "berth: this lease has no jobs" >&2; else echo "berth: no job $1" >&2; fi; exit 4; }
d=/tmp/berth-jobs/$j
`

const topScript = `printf "%-4s %-11s %-7s %s\n" JOB STATUS AGE COMMAND; running=0
for d in $(ls -d /tmp/berth-jobs/[0-9]* 2>/dev/null | sort -V); do id=${d##*/}; pid=$(cat "$d/pid" 2>/dev/null)
  if [ -e "$d/rc" ]; then st="exited $(cat "$d/rc")"; elif [ -n "$pid" ] && kill -0 "$pid" 2>/dev/null; then st=running; running=$((running+1)); else st=lost; fi
  printf "%-4s %-11s %-7s %s\n" "$id" "$st" "$(( $(date +%s) - $(cat "$d/start") ))s" "$(cat "$d/cmd")"; done
n=0; for f in /tmp/berth-sessions/*; do [ -e "$f" ] && kill -0 "$(basename "$f")" 2>/dev/null && n=$((n+1)); done
shells=$((n-running)); [ $shells -ge 0 ] || shells=0
echo; echo "shells and commands open: $shells"`

const logsScript = jobSel + `# $2 is cat or follow; $3 is how many lines from the end, or all
if [ "$2" != follow ]; then if [ "$3" = all ]; then cat "$d/out"; else tail -n "$3" "$d/out"; fi; exit 0; fi
if [ "$3" = all ]; then tn=+1; else tn=$3; fi
tail -n "$tn" -f "$d/out" & t=$!; while [ ! -e "$d/rc" ]; do sleep 0.5; done; sleep 0.5; kill $t 2>/dev/null; exit "$(cat "$d/rc")"`

const waitScript = jobSel + `pid=$(cat "$d/pid" 2>/dev/null)
while [ ! -e "$d/rc" ]; do kill -0 "$pid" 2>/dev/null || { echo "berth: job $j was lost" >&2; exit 125; }; sleep 1; done; exit "$(cat "$d/rc")"`

const killScript = jobSel + `[ -e "$d/rc" ] && { echo "job $j already finished" >&2; exit 0; }
pid=$(cat "$d/pid"); kill -TERM "-$pid" 2>/dev/null; sleep 3; kill -KILL "-$pid" 2>/dev/null; [ -e "$d/rc" ] || echo 143 > "$d/rc"; echo "job $j killed" >&2`

func (m *Manager) script(ctx context.Context, lease, script string, args ...string) (int, error) {
	cmd := append([]string{sessionBin, "sh", "-c", script, "_"}, args...)
	return m.KC.Exec(ctx, kube.ExecOptions{Namespace: m.NS, Pod: lease, Container: Container, Command: cmd, Stdout: m.Out, Stderr: m.Err})
}

// JobLatest names the newest job of a lease where a job number goes.
const JobLatest = "last"

// RunJob starts a command detached and returns its number. dir is where it runs: a path relative to the home, or an absolute one.
func (m *Manager) RunJob(ctx context.Context, lease, dir string, keep int, command []string) (string, error) {
	if len(command) == 0 {
		return "", fmt.Errorf("no command")
	}
	var out strings.Builder
	args := append([]string{strconv.Itoa(keep), dir}, command...)
	cmd := append([]string{sessionBin, "sh", "-c", runScript, "_"}, args...)
	code, err := m.KC.Exec(ctx, kube.ExecOptions{Namespace: m.NS, Pod: lease, Container: Container, Command: cmd, Stdout: &out, Stderr: m.Err})
	if err != nil {
		return "", err
	}
	if code != 0 {
		return "", fmt.Errorf("could not start the job (exit %d)", code)
	}
	return strings.TrimSpace(out.String()), nil
}

// Top lists the jobs of a lease and says how many shells and commands are open in it.
func (m *Manager) Top(ctx context.Context, lease string) error {
	code, err := m.script(ctx, lease, topScript)
	if err == nil && code != 0 {
		err = fmt.Errorf("exit %d", code)
	}
	return err
}

// Logs prints a job's output: all of it, or the last tail lines (tail <= 0 means all). Following ends when the job does, with the job's exit code.
func (m *Manager) Logs(ctx context.Context, lease, job string, follow bool, tail int) (int, error) {
	mode, n := "cat", "all"
	if follow {
		mode = "follow"
	}
	if tail > 0 {
		n = strconv.Itoa(tail)
	}
	return m.script(ctx, lease, logsScript, job, mode, n)
}

// WaitJob blocks until the job ends and returns its exit code.
func (m *Manager) WaitJob(ctx context.Context, lease, job string) (int, error) {
	return m.script(ctx, lease, waitScript, job)
}

func (m *Manager) KillJob(ctx context.Context, lease, job string) (int, error) {
	return m.script(ctx, lease, killScript, job)
}
