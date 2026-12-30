package lease

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/Marble-rnd/berth/internal/config"
	"github.com/Marble-rnd/berth/internal/gitcode"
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
if [ -d "$d/.git" ]; then
  cd "$d" || exit 91
else
  if [ -e "$d" ] && [ -n "$(ls -A "$d" 2>/dev/null)" ]; then exit 93; fi
  mkdir -p "$(dirname "$d")" || exit 91
  if [ -n "$depth" ]; then
    git clone -q --depth "$depth" --no-checkout --no-tags "$url" "$d" || exit 91
  else
    git clone -q --filter=blob:none --no-checkout --no-tags "$url" "$d" || exit 91
  fi
  cd "$d" || exit 91
fi
if [ -n "$auth" ]; then git config --local credential.https://github.com.helper "$helper"; fi
if ! git cat-file -e "$base^{commit}" 2>/dev/null; then
  if [ -n "$depth" ]; then git fetch -q --no-tags --depth "$depth" origin "$base" || exit 92
  else git fetch -q --no-tags origin "$base" || exit 92; fi
fi
git checkout -q -f --detach "$base" || exit 94
`

// gitApplyScript removes files from the lease's tree: $1 is the folder, $2 is "gone" (files deleted on the laptop) or "hidden" (files a .berthignore rule keeps
// out of the lease: they are also marked skip-worktree so git in the lease does not call them deleted). The paths come NUL separated on stdin.
const gitApplyScript = `cd "$1" || exit 1
l=$(mktemp) || exit 1
cat > "$l"
if [ "$2" = hidden ]; then xargs -0 git update-index --skip-worktree -- < "$l" || { rm -f "$l"; exit 1; }; fi
xargs -0 rm -f -- < "$l"; r=$?; rm -f "$l"; exit $r`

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
	actx, cancel = context.WithTimeout(ctx, 2*time.Minute)
	delta, err := gitcode.ComputeDelta(actx, repo.Top, repo.Base, sel.Files, sel.Reincluded)
	cancel()
	if err != nil {
		return false, "git could not compare your tree with the base: " + lastLine(err.Error())
	}

	limit, _ := p.Cfg.MaxBytes()
	if limit == 0 {
		limit = config.DefaultClaudeMax
	}
	items := []tarx.Item{{Name: "", Src: repo.Top, Files: delta.Send, Exclude: []string{".DS_Store"}}}
	var meas tarx.Measurement
	if len(delta.Send) > 0 {
		if meas, err = tarx.MeasureItems(items); err != nil {
			return false, "cannot measure the changed files: " + err.Error()
		}
	}

	leaseDir := p.LeaseDir
	depth := ""
	if p.GitDepth > 0 {
		depth = fmt.Sprint(p.GitDepth)
	}
	m.logf("claude: code: base %s (%s): getting it from GitHub in the lease...", shortSHA(repo.Base), repo.BaseRef)
	start := time.Now()
	var out, errb bytes.Buffer
	code, err := m.leaseExec(ctx, lease, []string{"sh", "-c", gitPrepareScript, "_", repo.URL, leaseDir, repo.Base, depth}, nil, &out, &errb)
	if err != nil {
		return false, "the lease could not run git: " + err.Error()
	}
	if code != 0 {
		return false, prepareReason(code, repo, errb.String())
	}
	cloned := time.Since(start).Round(time.Second)

	var parts []string
	parts = append(parts, fmt.Sprintf("base %s (%s) from GitHub in %s", shortSHA(repo.Base), repo.BaseRef, cloned))
	if repo.Ahead > 0 {
		parts = append(parts, fmt.Sprintf("your %d unpushed commit%s are included in the files below", repo.Ahead, plural(repo.Ahead)))
	}
	m.reportSelection("claude: code", sel)

	if len(delta.Send) > 0 {
		if meas.Bytes > limit {
			m.logf("%s", strings.Replace(capMessage("your changes on top of "+shortSHA(repo.Base), meas.Bytes, limit, meas.Top), "sync: ", "claude: code: ", 1))
			m.logf("claude: code: the lease has the base commit only; your changes are not there")
			return true, ""
		}
		t0 := time.Now()
		prog := NewProgress(m.Err, "claude: code: ", quiet)
		if err := m.copyItems(ctx, lease, leaseTilde(leaseDir)+"/", items, prog); err != nil {
			m.logf("claude: code: base is there, but sending your changes failed: %v", err)
			return true, ""
		}
		parts = append(parts, fmt.Sprintf("%d changed file%s (%s) sent in %s", len(delta.Send), plural(len(delta.Send)), config.FormatSize(meas.Bytes), time.Since(t0).Round(time.Second)))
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
	if len(delta.Send)+len(delta.Gone)+len(delta.Hidden) == 0 {
		parts = append(parts, "nothing to send: your tree is at "+repo.BaseRef)
	}
	m.logf("claude: code: %s -> %s", strings.Join(parts, "; "), strings.TrimPrefix(leaseTilde(leaseDir), "~/"))
	return true, ""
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
