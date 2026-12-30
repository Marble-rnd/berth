package lease

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/Marble-rnd/berth/internal/claude"
	"github.com/Marble-rnd/berth/internal/config"
	"github.com/Marble-rnd/berth/internal/gitcode"
	"github.com/Marble-rnd/berth/internal/kube"
	"github.com/Marble-rnd/berth/internal/tarx"
)

// The git engine: the lease gets the base commit of the person's branch from GitHub (the lease has the internet, datacenter to datacenter), and only what is
// the person's own crosses the slow link: files that differ from the base (committed after it, changed, new) and the removal of files that are gone. See
// docs/claude.md.

// Exit codes of gitPrepareScript, turned into plain reasons by prepareReason.
const (
	gitNoGit       = 90
	gitCloneFailed = 91
	gitBaseMissing = 92
	gitDirNotEmpty = 93
	gitCheckoutBad = 94
	gitWouldLose   = 95 // moving an existing folder to another commit would overwrite changes made in the lease
	gitBundleBad   = 96
)

// gitPrepareScript makes the lease's repository folder hold the base commit, checked out detached. $1 is the https URL, $2 the folder, $3 the base sha, $4 a
// depth ("" for a partial clone: all the history, file contents fetched on demand). The token (GITHUB_TOKEN or GH_TOKEN of the lease's environment) is turned
// into a credential helper that reads the variable when git asks, so it is never in an argument list or in a file; the helper is also written into the
// repository's config (without the token) so later fetches in the lease work.
const gitPrepareScript = `command -v git >/dev/null 2>&1 || exit 90
export GIT_TERMINAL_PROMPT=0
helper='!f() { test "$1" = get && { echo username=x-access-token; echo "password=${GITHUB_TOKEN:-$GH_TOKEN}"; }; }; f'
auth=
if [ -n "${GITHUB_TOKEN:-${GH_TOKEN:-}}" ]; then
  auth=1
  export GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=credential.https://github.com.helper "GIT_CONFIG_VALUE_0=$helper"
fi
url=$1; d=$2; base=$3; depth=$4
shift 4
fresh=
if [ -d "$d/.git" ]; then
  cd "$d" || exit 91
  echo "berth-git: existing"
else
  if [ -e "$d" ] && [ -n "$(ls -A "$d" 2>/dev/null)" ]; then exit 93; fi
  mkdir -p "$(dirname "$d")" || exit 91
  if [ -n "$depth" ]; then
    git clone -q --depth "$depth" --no-checkout --no-tags "$url" "$d" || exit 91
  else
    git clone -q --filter=blob:none --no-checkout --no-tags "$url" "$d" || exit 91
  fi
  cd "$d" || exit 91
  fresh=1
fi
if [ -n "$auth" ]; then git config --local credential.https://github.com.helper "$helper"; fi
if ! git cat-file -e "$base^{commit}" 2>/dev/null; then
  if [ -n "$depth" ]; then git fetch -q --no-tags --depth "$depth" origin "$base" || exit 92
  else git fetch -q --no-tags origin "$base" || exit 92; fi
fi
if [ $# -gt 0 ]; then git sparse-checkout set --no-cone -- "$@" >/dev/null 2>&1 || exit 94; fi
if [ -n "$fresh" ]; then git checkout -q -f --detach "$base" || exit 94; fi
`

// gitBundleScript takes a git bundle on stdin (the person's unpushed commits on top of the base, which the lease has) and makes the commit $2 available as
// refs/berth/head. $1 is the repository's folder.
const gitBundleScript = `cd "$1" || exit 91
f=$(mktemp) || exit 96
cat > "$f"
git fetch -q "$f" "HEAD:refs/berth/head" >/dev/null 2>&1 || { rm -f "$f"; exit 96; }
rm -f "$f"
git cat-file -e "$2^{commit}" 2>/dev/null || exit 96
`

// gitCheckoutScript puts the lease's folder at commit $2: on the branch $3 (named like the person's, with its upstream set when the remote has it) or detached
// when $3 is empty. $4 is "force" for a folder that was just cloned (nothing in it to lose) and "safe" for one that was there before: then git moves only when
// no change of the lease's own would be overwritten, so work done in the lease is never thrown away (exit 95 when it would be).
const gitCheckoutScript = `cd "$1" || exit 91
cur=$(git rev-parse HEAD 2>/dev/null || true)
curb=$(git symbolic-ref -q --short HEAD 2>/dev/null || true)
if [ "$cur" = "$2" ] && [ "$curb" = "$3" ]; then exit 0; fi
f=; [ "$4" = force ] && f=-f
if [ -n "$3" ]; then git checkout -q $f -B "$3" "$2" || exit 95
else git checkout -q $f --detach "$2" || exit 95; fi
if [ -n "$3" ] && git rev-parse -q --verify "refs/remotes/origin/$3" >/dev/null 2>&1; then git branch -q --set-upstream-to="origin/$3" "$3" >/dev/null 2>&1; fi
exit 0
`

// gitRestoreScript puts back paths that an earlier run changed and this one no longer does (you reverted the change, or restored the file): $1 is the folder,
// $2 the commit, $3 "tracked" (the commit has the file: it is checked out again, with skip-worktree cleared) or "untracked" (it does not: it is removed). The
// paths come NUL separated on stdin.
const gitRestoreScript = `cd "$1" || exit 1
l=$(mktemp) || exit 1
cat > "$l"
if [ "$3" = tracked ]; then
  xargs -0 git update-index --no-skip-worktree -- < "$l" >/dev/null 2>&1
  xargs -0 git checkout -q "$2" -- < "$l"; r=$?
else
  xargs -0 rm -f -- < "$l"; r=$?
fi
rm -f "$l"; exit $r`

// gitManifestScript reads ($2 = read) or writes ($2 = write, NUL separated paths on stdin) the list of paths berth changed in the lease's repository: what the
// next run must put back if the laptop no longer differs there. It lives inside .git, so git never sees it.
const gitManifestScript = `f="$1/.git/berth-managed"
if [ "$2" = read ]; then cat "$f" 2>/dev/null; exit 0; fi
if [ "$2" = base ]; then printf '%s\n' "$3" > "$1/.git/berth-base"; exit 0; fi
cat > "$f"`

// gitApplyScript removes files from the lease's tree: $1 is the folder, $2 is "gone" (files deleted on the laptop) or "hidden" (files a .berthignore rule keeps
// out of the lease: they are also marked skip-worktree so git in the lease does not call them deleted). The paths come NUL separated on stdin.
const gitApplyScript = `cd "$1" || exit 1
l=$(mktemp) || exit 1
cat > "$l"
if [ "$2" = hidden ]; then xargs -0 git update-index --skip-worktree -- < "$l" || { rm -f "$l"; exit 1; }; fi
xargs -0 rm -f -- < "$l"; r=$?; rm -f "$l"; exit $r`

// gitSafetyScript says what the lease's repository holds that exists nowhere else: commits that are on no remote-tracking branch and are not the commit berth put
// there, and changed paths that berth did not write. $1 is the folder. Output: "commits N", "changes M" and up to three "e PATH" lines; nothing when berth did not
// set the repository up.
const gitSafetyScript = `cd "$1" 2>/dev/null || exit 0
[ -f .git/berth-base ] || exit 0
t=$(cat .git/berth-base); git cat-file -e "$t^{commit}" 2>/dev/null || exit 0
n=$(git rev-list --count --branches --not --remotes "$t" 2>/dev/null || echo 0)
m=$(mktemp) || exit 0
tr '\0' '\n' < .git/berth-managed > "$m" 2>/dev/null || : > "$m"
l=$(mktemp) || exit 0
git status --porcelain -z --no-renames 2>/dev/null | tr '\0' '\n' | cut -c4- | grep -v '^$' | grep -vxF -f "$m" > "$l"
echo "commits $n"; echo "changes $(wc -l < "$l" | tr -d ' ')"
head -3 "$l" | sed 's/^/e /'
rm -f "$m" "$l"`

// gitSnapshotScript makes a bundle of what the lease's repository holds that the laptop does not have: its branches, the commit it is on, and a snapshot commit of
// the whole working tree (made with a temporary index, so no branch and no file of the lease changes) as refs/berth/wip. $1 is the folder, $2 the lease's name. The
// bundle goes to stdout; exit 97 when berth did not set the repository up, 98 when there is nothing new.
const gitSnapshotScript = `cd "$1" || exit 91
t=$(cat .git/berth-base 2>/dev/null) || exit 97
export GIT_AUTHOR_NAME=berth GIT_AUTHOR_EMAIL=berth@localhost GIT_COMMITTER_NAME=berth GIT_COMMITTER_EMAIL=berth@localhost
idx=$(mktemp) || exit 91
cp .git/index "$idx" 2>/dev/null
GIT_INDEX_FILE=$idx git add -A >/dev/null 2>&1
tree=$(GIT_INDEX_FILE=$idx git write-tree 2>/dev/null); rm -f "$idx"
wip=
if [ -n "$tree" ] && [ "$tree" != "$(git rev-parse 'HEAD^{tree}')" ]; then
  c=$(git commit-tree "$tree" -p HEAD -m "berth: snapshot of the work in lease $2 that was not committed") && git update-ref refs/berth/wip "$c" && wip=refs/berth/wip
else
  git update-ref -d refs/berth/wip >/dev/null 2>&1
fi
git bundle create - HEAD --branches $wip --not "$t" --remotes 2>/dev/null || exit 98`

// prepareReason says in plain words why the lease could not get the base commit.
func prepareReason(code int, repo *gitcode.Repo, stderr string) string {
	short := repo.Base
	if len(short) > 7 {
		short = short[:7]
	}
	last := lastLine(stderr)
	switch code {
	case gitNoGit:
		return "the lease has no git (start it with --tools +git)"
	case gitCloneFailed:
		why := "the lease could not clone " + strings.TrimSuffix(repo.URL, ".git") + " (a private repository needs a token: add GITHUB_TOKEN under env: in berth config)"
		if last != "" {
			why += ": " + last
		}
		return why
	case gitBaseMissing:
		return fmt.Sprintf("GitHub does not have commit %s of %s (push your branch, or it was force-pushed away)", short, repo.BaseRef)
	case gitDirNotEmpty:
		return "the lease's project folder already has files in it"
	case gitCheckoutBad:
		return "the lease could not check out " + short
	}
	if last != "" {
		return fmt.Sprintf("the lease's git step failed (exit %d): %s", code, last)
	}
	return fmt.Sprintf("the lease's git step failed (exit %d)", code)
}

func lastLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	l := strings.TrimSpace(lines[len(lines)-1])
	if len(l) > 200 {
		l = l[:200] + "..."
	}
	return l
}

func shortSHA(s string) string {
	if len(s) > 7 {
		return s[:7]
	}
	return s
}

// claudeCodeGit gets the project's code into the lease with git. done is true when the lease's folder now matches the laptop's (including "nothing to send");
// otherwise reason says why the git engine does not apply, and the caller copies the files. Any problem of the engine is a reason, never an error.
//
// It is safe to run again against a lease that already has the repository (berth claude push): the folder is never wiped, git moves it to the new commit only when no
// change made in the lease would be lost, and the paths an earlier run changed that the laptop no longer differs on are put back.
func (m *Manager) claudeCodeGit(ctx context.Context, lease string, p *claudePlan, quiet bool) (done bool, reason string) {
	actx, cancel := context.WithTimeout(ctx, 60*time.Second)
	repo, err := gitcode.Analyze(actx, p.LocalDir)
	cancel()
	if err != nil {
		if s, ok := err.(*gitcode.Skip); ok {
			return false, s.Reason
		}
		return false, err.Error()
	}
	sel, err := tarx.ProjectFiles(p.LocalDir)
	if err != nil || !sel.Git {
		if err == nil {
			err = fmt.Errorf("the folder is not a git work tree")
		}
		return false, err.Error()
	}
	limit, _ := p.Cfg.MaxBytes()
	if limit == 0 {
		limit = config.DefaultClaudeMax
	}

	leaseDir := p.LeaseDir
	depth := ""
	if p.GitDepth > 0 {
		depth = fmt.Sprint(p.GitDepth)
	}
	m.logf("claude: code: base %s (%s): getting it in the lease...", shortSHA(repo.Base), repo.BaseRef)
	start := time.Now()
	var out, errb bytes.Buffer
	scope := validCodePaths(m, p.Cfg.CodePaths)
	prepArgs := []string{"sh", "-c", gitPrepareScript, "_", repo.URL, leaseDir, repo.Base, depth}
	for _, sp := range scope {
		prepArgs = append(prepArgs, "/"+sp)
	}
	code, err := m.leaseExec(ctx, lease, prepArgs, nil, &out, &errb)
	if err != nil {
		return false, "the lease could not run git: " + err.Error()
	}
	if code != 0 {
		return false, prepareReason(code, repo, errb.String())
	}
	existing := strings.Contains(out.String(), "berth-git: existing")
	took := time.Since(start).Round(time.Second)

	var parts []string
	if existing {
		parts = append(parts, fmt.Sprintf("the lease already has the repository (base %s checked in %s)", shortSHA(repo.Base), took))
	} else {
		parts = append(parts, fmt.Sprintf("base %s (%s) from GitHub in %s", shortSHA(repo.Base), repo.BaseRef, took))
	}

	// Your unpushed commits travel as a git bundle, so the lease's history is yours; if that cannot be done they travel as files below.
	target, branch := repo.Base, ""
	switch {
	case repo.Ahead == 0:
		branch = repo.Branch
	default:
		bctx, bcancel := context.WithTimeout(ctx, 2*time.Minute)
		bundle, berr := gitcode.Bundle(bctx, repo.Top, repo.Base, repo.Head, limit)
		bcancel()
		switch {
		case berr != nil:
			m.logf("claude: code: your %d unpushed commit%s could not be sent as a bundle (%s): they are sent as files", repo.Ahead, plural(repo.Ahead), shortWhy(berr))
		default:
			var berrb bytes.Buffer
			bcode, xerr := m.leaseExec(ctx, lease, []string{"sh", "-c", gitBundleScript, "_", leaseDir, repo.Head}, bytes.NewReader(bundle), nil, &berrb)
			if xerr != nil || bcode != 0 {
				m.logf("claude: code: the lease could not take your %d unpushed commit%s as a bundle (%s): they are sent as files", repo.Ahead, plural(repo.Ahead), shortWhy(xerr, bcode, berrb.String()))
			} else {
				target, branch = repo.Head, repo.Branch
				parts = append(parts, fmt.Sprintf("%d unpushed commit%s (%s) as a bundle", repo.Ahead, plural(repo.Ahead), config.FormatSize(int64(len(bundle)))))
			}
		}
	}
	mode := "force"
	if existing {
		mode = "safe"
	}
	var cerrb bytes.Buffer
	ccode, cerr := m.leaseExec(ctx, lease, []string{"sh", "-c", gitCheckoutScript, "_", leaseDir, target, branch, mode}, nil, nil, &cerrb)
	switch {
	case cerr != nil:
		return false, "the lease could not run git: " + cerr.Error()
	case ccode == gitWouldLose:
		m.logf("claude: code: the lease's copy has changes of its own that moving it to %s would overwrite: nothing was changed there. Commit or discard them in the lease (berth exec %s), or end the lease and start a new one", shortSHA(target), lease)
		return true, ""
	case ccode != 0:
		return false, prepareReason(gitCheckoutBad, repo, cerrb.String())
	}

	// what berth put in the lease, for the safety net at the end of a session (see codeSafetyNet)
	m.leaseExec(ctx, lease, []string{"sh", "-c", gitManifestScript, "_", leaseDir, "base", target}, nil, nil, nil)
	if len(scope) > 0 {
		parts = append(parts, fmt.Sprintf("only %s checked out", strings.Join(scope, ", ")))
	}

	// what the laptop's tree differs on, compared with what the lease now has checked out
	actx, cancel = context.WithTimeout(ctx, 2*time.Minute)
	delta, err := gitcode.ComputeDeltaScoped(actx, repo.Top, target, sel.Files, sel.Reincluded, scope)
	cancel()
	if err != nil {
		return true, ""
	}
	m.reportSelection("claude: code", sel)

	// paths an earlier run changed and this one does not: put them back as the lease's commit has them
	managed := append(append(append([]string{}, delta.Send...), delta.Gone...), delta.Hidden...)
	if existing {
		m.restoreReleased(ctx, lease, leaseDir, repo, target, managed)
	}

	items := []tarx.Item{{Name: "", Src: repo.Top, Files: delta.Send, Exclude: []string{".DS_Store"}}}
	if len(delta.Send) > 0 {
		meas, merr := tarx.MeasureItems(items)
		if merr != nil {
			m.logf("claude: code: cannot measure the changed files: %v", merr)
			return true, ""
		}
		if meas.Bytes > limit {
			m.logf("%s", strings.Replace(capMessage("your changes on top of "+shortSHA(target), meas.Bytes, limit, meas.Top), "sync: ", "claude: code: ", 1))
			m.logf("claude: code: the lease has %s; your changes are not there", shortSHA(target))
			return true, ""
		}
		t0 := time.Now()
		prog := NewProgress(m.Err, "claude: code: ", quiet)
		if err := m.copyItems(ctx, lease, leaseTilde(leaseDir)+"/", items, prog); err != nil {
			m.logf("claude: code: the lease has %s, but sending your changes failed: %v", shortSHA(target), err)
			return true, ""
		}
		parts = append(parts, fmt.Sprintf("your changes: %d file%s (%s), checked and sent in %s", len(delta.Send), plural(len(delta.Send)), config.FormatSize(meas.Bytes), time.Since(t0).Round(time.Second)))
	}
	for _, g := range []struct {
		kind  string
		paths []string
		word  string
	}{{"gone", delta.Gone, "deleted"}, {"hidden", delta.Hidden, "left out by .berthignore"}} {
		if len(g.paths) == 0 {
			continue
		}
		if err := m.applyRemovals(ctx, lease, leaseDir, g.kind, g.paths); err != nil {
			m.logf("claude: code: could not remove %d file%s (%s) in the lease: %v", len(g.paths), plural(len(g.paths)), g.word, err)
			continue
		}
		parts = append(parts, fmt.Sprintf("%d %s file%s removed", len(g.paths), g.word, plural(len(g.paths))))
	}
	m.writeManaged(ctx, lease, leaseDir, managed)
	if len(delta.Send)+len(delta.Gone)+len(delta.Hidden) == 0 {
		where := repo.BaseRef
		if target == repo.Head && repo.Ahead > 0 {
			where = "your last commit"
		}
		parts = append(parts, "nothing to send: your tree is at "+where)
	}
	m.logf("claude: code: %s -> %s", strings.Join(parts, "; "), strings.TrimPrefix(leaseTilde(leaseDir), "~/"))
	return true, ""
}

// validCodePaths is the config's code_paths without the entries that cannot be used (each is said once).
func validCodePaths(m *Manager, in []string) []string {
	var out []string
	for _, c := range in {
		if why := config.CheckCodePath(c); why != "" {
			m.logf("claude: code_paths: %q %s: left out", c, why)
			continue
		}
		out = append(out, strings.Trim(c, "/"))
	}
	return out
}

// codeSafetyNet says, when a session in a --claude lease ends, what the lease's repository holds that exists nowhere else: commits that are on no remote-tracking
// branch and are not the ones berth put there, and changed files berth did not write. The lease is ephemeral: nothing here is kept after it ends. It only warns; it
// never deletes the lease.
func (m *Manager) codeSafetyNet(ctx context.Context, lease string, pod *corev1.Pod) {
	mode, _ := claudeAnno(pod)
	if mode != "full" {
		return
	}
	st, ok, err := claude.ReadState(m.stateDir(), m.NS, lease, string(pod.UID))
	if err != nil || !ok || st.LeaseDir == "" {
		return
	}
	var out bytes.Buffer
	code, err := m.leaseExec(ctx, lease, []string{"sh", "-c", gitSafetyScript, "_", st.LeaseDir}, nil, &out, nil)
	if err != nil || code != 0 {
		return
	}
	commits, changes := 0, 0
	var names []string
	for _, l := range strings.Split(out.String(), "\n") {
		switch {
		case strings.HasPrefix(l, "commits "):
			fmt.Sscan(strings.TrimPrefix(l, "commits "), &commits)
		case strings.HasPrefix(l, "changes "):
			fmt.Sscan(strings.TrimPrefix(l, "changes "), &changes)
		case strings.HasPrefix(l, "e "):
			names = append(names, strings.TrimPrefix(l, "e "))
		}
	}
	if commits == 0 && changes == 0 {
		return
	}
	var what []string
	if commits > 0 {
		what = append(what, fmt.Sprintf("%d commit%s", commits, plural(commits)))
	}
	if changes > 0 {
		w := fmt.Sprintf("%d changed file%s", changes, plural(changes))
		if len(names) > 0 {
			w += " (" + strings.Join(names, ", ")
			if changes > len(names) {
				w += ", ..."
			}
			w += ")"
		}
		what = append(what, w)
	}
	m.logf("claude: code: lease %s holds %s that are only there (not on GitHub, not on your machine) and are lost when it ends: berth git fetch %s brings them home", lease, strings.Join(what, " and "), lease)
}

// shortWhy is a short, plain reason for a failed helper step.
func shortWhy(args ...any) string {
	var err error
	code := 0
	tail := ""
	for _, a := range args {
		switch v := a.(type) {
		case error:
			err = v
		case int:
			code = v
		case string:
			tail = lastLine(v)
		}
	}
	switch {
	case err == gitcode.ErrBundleTooBig:
		return "they are bigger than the limit"
	case err != nil:
		return lastLine(err.Error())
	case tail != "":
		return fmt.Sprintf("exit %d: %s", code, tail)
	}
	return fmt.Sprintf("exit %d", code)
}

// restoreReleased puts back the paths an earlier run recorded in the lease's manifest that this run no longer touches.
func (m *Manager) restoreReleased(ctx context.Context, lease, dir string, repo *gitcode.Repo, target string, now []string) {
	var out bytes.Buffer
	code, err := m.leaseExec(ctx, lease, []string{"sh", "-c", gitManifestScript, "_", dir, "read"}, nil, &out, nil)
	if err != nil || code != 0 || out.Len() == 0 {
		return
	}
	keep := make(map[string]bool, len(now))
	for _, p := range now {
		keep[p] = true
	}
	actx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	tracked, err := gitcode.TreeFiles(actx, repo.Top, target)
	if err != nil {
		return
	}
	var back, away []string
	for _, p := range strings.Split(out.String(), "\x00") {
		if p == "" || keep[p] {
			continue
		}
		if tracked[p] {
			back = append(back, p)
		} else {
			away = append(away, p)
		}
	}
	for _, g := range []struct {
		kind  string
		paths []string
	}{{"tracked", back}, {"untracked", away}} {
		if len(g.paths) == 0 {
			continue
		}
		var in bytes.Buffer
		for _, p := range g.paths {
			in.WriteString(p)
			in.WriteByte(0)
		}
		var eb bytes.Buffer
		if c, e := m.leaseExec(ctx, lease, []string{"sh", "-c", gitRestoreScript, "_", dir, target, g.kind}, &in, nil, &eb); e != nil || c != 0 {
			m.logf("claude: code: could not put %d earlier change%s back in the lease (%s)", len(g.paths), plural(len(g.paths)), shortWhy(e, c, eb.String()))
		}
	}
	if n := len(back) + len(away); n > 0 {
		m.logf("claude: code: %d file%s you changed before and no longer differ from the base were put back in the lease", n, plural(n))
	}
}

// writeManaged records the paths this run changed, for the next run.
func (m *Manager) writeManaged(ctx context.Context, lease, dir string, paths []string) {
	var in bytes.Buffer
	for _, p := range paths {
		in.WriteString(p)
		in.WriteByte(0)
	}
	m.leaseExec(ctx, lease, []string{"sh", "-c", gitManifestScript, "_", dir, "write"}, &in, nil, nil)
}

// applyRemovals deletes paths (relative to the repository) in the lease's folder; kind is "gone" or "hidden" (see gitApplyScript).
func (m *Manager) applyRemovals(ctx context.Context, lease, dir, kind string, paths []string) error {
	var in bytes.Buffer
	for _, p := range paths {
		in.WriteString(p)
		in.WriteByte(0)
	}
	var errb bytes.Buffer
	code, err := m.leaseExec(ctx, lease, []string{"sh", "-c", gitApplyScript, "_", dir, kind}, &in, nil, &errb)
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("exit %d: %s", code, lastLine(errb.String()))
	}
	return nil
}

// codeEngineNote is the one line a fallback prints.
func codeEngineNote(engine, reason string) string {
	if engine == "git" {
		return fmt.Sprintf("claude: code: --claude-code git is not possible here (%s): copying the files", reason)
	}
	return fmt.Sprintf("claude: code: git engine skipped (%s): copying the files", reason)
}

// --- bringing the lease's own git work home

const (
	fetchMaxBundle = 1 << 30 // the most accepted from a lease in one fetch
	gitNothingNew  = 98
	gitNoBase      = 97
)

var leaseRefName = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)

// limitedWriter stops accepting bytes at a limit, so a lease cannot fill the disk.
type limitedWriter struct {
	w      io.Writer
	left   int64
	tooBig bool
}

func (l *limitedWriter) Write(p []byte) (int, error) {
	if int64(len(p)) > l.left {
		l.tooBig = true
		return 0, fmt.Errorf("the lease sent more than %s", config.FormatSize(fetchMaxBundle))
	}
	l.left -= int64(len(p))
	return l.w.Write(p)
}

// GitFetch brings the git work of a --claude lease's repository home: its branches and commits, and a snapshot commit of its working tree (uncommitted work, made
// without touching the lease's branches or files), into the project's repository on this machine as refs/remotes/LEASE/*. Nothing in the lease changes and nothing
// of your own on this machine does: only new refs are written. Where it goes is decided here (the folder this machine recorded for the lease), never by the lease;
// what the lease sends is a git bundle, fetched with fsck on and only into that namespace.
func (m *Manager) GitFetch(ctx context.Context, lease string) error {
	pod, err := m.KC.CS.CoreV1().Pods(m.NS).Get(ctx, lease, metav1.GetOptions{})
	if ee := kube.EndedFor(lease, pod, err); ee != nil {
		return ee
	}
	if err != nil {
		return err
	}
	if mode, _ := claudeAnno(pod); mode != "full" {
		return fmt.Errorf("lease %s was not started with --claude (full): it has no project repository to fetch from", lease)
	}
	st, why, ok := m.pullTarget(pod, "")
	if !ok {
		return fmt.Errorf("%s", strings.Replace(why, "berth claude pull "+pod.Name+" --claude-dir DIR", "berth git fetch cannot tell where it belongs", 1))
	}
	if !leaseRefName.MatchString(pod.Name) {
		return fmt.Errorf("lease name %q cannot be used as a git ref name", pod.Name)
	}
	top, gerr := gitcode.Git(ctx, st.LocalDir, "rev-parse", "--show-toplevel")
	if gerr != nil {
		return fmt.Errorf("%s is not a git repository on this machine", st.LocalDir)
	}
	local := strings.TrimSpace(string(top))

	tmp, err := os.MkdirTemp("", "berth-gitfetch-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	bundle := filepath.Join(tmp, "lease.bundle")
	f, err := os.OpenFile(bundle, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	lw := &limitedWriter{w: f, left: fetchMaxBundle}
	var eb bytes.Buffer
	code, err := m.leaseExec(ctx, lease, []string{"sh", "-c", gitSnapshotScript, "_", st.LeaseDir, pod.Name}, nil, lw, &eb)
	f.Close()
	switch {
	case err != nil && lw.tooBig:
		return err
	case err != nil:
		return err
	case code == gitNoBase:
		return fmt.Errorf("lease %s has no repository that berth set up", lease)
	case code == gitNothingNew:
		m.logf("claude: git: lease %s holds nothing that your machine does not have", lease)
		return nil
	case code != 0:
		return fmt.Errorf("the lease could not make the bundle (exit %d): %s", code, lastLine(eb.String()))
	}
	ns := "refs/remotes/" + pod.Name + "/"
	fetch := exec.CommandContext(ctx, "git", "-C", local, "-c", "fetch.fsckObjects=true", "-c", "transfer.fsckObjects=true", "fetch", "--no-tags", "--quiet", bundle,
		"+refs/heads/*:"+ns+"*", "+refs/berth/wip:"+ns+"berth-wip", "+HEAD:"+ns+"lease-head")
	fetch.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	if out, ferr := fetch.CombinedOutput(); ferr != nil {
		return fmt.Errorf("git could not take the bundle from the lease: %v: %s", ferr, lastLine(string(out)))
	}
	refs, _ := gitcode.Git(ctx, local, "for-each-ref", "--format=%(refname:short)", ns)
	var names []string
	for _, r := range strings.Fields(string(refs)) {
		names = append(names, r)
	}
	m.logf("claude: git: brought home from lease %s: %s (in %s). See them with git log %s...; the snapshot of uncommitted work, if any, is %s",
		lease, strings.Join(names, ", "), local, pod.Name+"/lease-head", pod.Name+"/berth-wip")
	return nil
}

// PlanCode prints what the git engine would do for the project folder dir: the repository, the base the lease would clone from GitHub, the commits that would
// travel as a bundle, the files that differ, and what would be removed. It reads the laptop's repository only; no lease is involved and nothing is sent.
// PlanCodeOffline is PlanCode with the built-in settings and no cluster: for a person whose kubeconfig points at a cluster they did not name.
func PlanCodeOffline(ctx context.Context, dir string, w, errw io.Writer) error {
	m := &Manager{Out: w, Err: errw, Getenv: os.Getenv}
	return m.PlanCode(ctx, &config.Delegation{}, dir, w)
}

func (m *Manager) PlanCode(ctx context.Context, d *config.Delegation, dir string, w io.Writer) error {
	abs, err := filepath.Abs(expandHome(dir))
	if err != nil {
		return err
	}
	if real, e := filepath.EvalSymlinks(abs); e == nil {
		abs = real
	}
	if fi, e := os.Stat(abs); e != nil || !fi.IsDir() {
		return fmt.Errorf("%s is not a folder", dir)
	}
	limit, _ := d.Claude.MaxBytes()
	if limit == 0 {
		limit = config.DefaultClaudeMax
	}
	engine, _ := config.CodeEngine(d.Claude.Code)
	fmt.Fprintf(w, "folder:      %s\n", abs)
	fmt.Fprintf(w, "engine:      %s (claude: {code: ...} or --claude-code)\n", engine)
	if engine == "copy" {
		fmt.Fprintln(w, "the files would be copied, as the config says; try berth sync --dry-run for the file set")
		return nil
	}
	repo, err := gitcode.Analyze(ctx, abs)
	if err != nil {
		if s, ok := err.(*gitcode.Skip); ok {
			fmt.Fprintf(w, "git engine:  not used: %s\nthe files would be copied instead\n", s.Reason)
			return nil
		}
		return err
	}
	sel, err := tarx.ProjectFiles(abs)
	if err != nil {
		return err
	}
	scope := validCodePaths(m, d.Claude.CodePaths)
	fmt.Fprintf(w, "repository:  %s\n", strings.TrimSuffix(repo.URL, ".git"))
	branch := repo.Branch
	if branch == "" {
		branch = "(detached HEAD)"
	}
	fmt.Fprintf(w, "your HEAD:   %s on %s\n", shortSHA(repo.Head), branch)
	fmt.Fprintf(w, "base:        %s (%s): the lease clones the repository from GitHub and checks this out\n", shortSHA(repo.Base), repo.BaseRef)
	target := repo.Base
	if repo.Ahead > 0 {
		if b, berr := gitcode.Bundle(ctx, repo.Top, repo.Base, repo.Head, limit); berr == nil {
			fmt.Fprintf(w, "commits:     %d unpushed commit%s, a bundle of %s\n", repo.Ahead, plural(repo.Ahead), config.FormatSize(int64(len(b))))
			target = repo.Head
		} else {
			fmt.Fprintf(w, "commits:     %d unpushed commit%s; no bundle (%s): their changes would go as files\n", repo.Ahead, plural(repo.Ahead), shortWhy(berr))
		}
	} else {
		fmt.Fprintf(w, "commits:     none: your HEAD is on GitHub\n")
	}
	if len(scope) > 0 {
		fmt.Fprintf(w, "paths:       only %s would be checked out\n", strings.Join(scope, ", "))
	}
	delta, err := gitcode.ComputeDeltaScoped(ctx, repo.Top, target, sel.Files, sel.Reincluded, scope)
	if err != nil {
		return err
	}
	var total int64
	type sized struct {
		name string
		n    int64
	}
	var big []sized
	for _, f := range delta.Send {
		if fi, e := os.Lstat(filepath.Join(repo.Top, filepath.FromSlash(f))); e == nil {
			total += fi.Size()
			big = append(big, sized{f, fi.Size()})
		}
	}
	sort.Slice(big, func(i, j int) bool { return big[i].n > big[j].n })
	fmt.Fprintf(w, "your changes: %d file%s, %s to send", len(delta.Send), plural(len(delta.Send)), config.FormatSize(total))
	if total > limit {
		fmt.Fprintf(w, " (over the %s cap: they would NOT be sent; claude: {max: ...})", config.FormatSize(limit))
	}
	fmt.Fprintln(w)
	for i, b := range big {
		if i == 5 {
			break
		}
		fmt.Fprintf(w, "             %s  %s\n", config.FormatSize(b.n), b.name)
	}
	if n := len(delta.Gone); n > 0 {
		fmt.Fprintf(w, "removed:     %d file%s deleted or renamed away on your side\n", n, plural(n))
	}
	if n := len(delta.Hidden); n > 0 {
		fmt.Fprintf(w, "left out:    %d file%s that .berthignore keeps out of the lease\n", n, plural(n))
	}
	if len(delta.Send)+len(delta.Gone)+len(delta.Hidden) == 0 {
		fmt.Fprintln(w, "nothing to send beyond the base")
	}
	return nil
}
