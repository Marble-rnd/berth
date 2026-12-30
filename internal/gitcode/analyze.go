package gitcode

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

// Skip is the plain reason the git engine does not apply to a folder; the caller says it in one line and copies the files instead. It is not a failure.
type Skip struct{ Reason string }

func (s *Skip) Error() string { return s.Reason }

func skipf(format string, a ...any) error { return &Skip{Reason: fmt.Sprintf(format, a...)} }

// Repo is what the git engine needs to know about the laptop's repository.
type Repo struct {
	Top     string // the repository's top level (real path); the folder given to Analyze
	Head    string // full sha of HEAD
	Branch  string // "" when HEAD is detached
	Remote  string // the remote's name
	URL     string // https://github.com/OWNER/REPO.git
	Base    string // full sha of the newest commit of HEAD's history that the remote has (as far as the remote-tracking branches know)
	BaseRef string // the remote-tracking branch that vouches for Base, for messages: origin/main
	Ahead   int    // commits between Base and HEAD (the person's unpushed commits)
	Shallow bool   // the laptop's clone is shallow (the base is still a real commit of the remote; a bundle of the unpushed commits may not be possible)
}

// Git runs git in dir with arguments (never a shell) and returns stdout. Prompts are off and the index is not locked, so looking never changes anything.
func Git(ctx context.Context, dir string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_OPTIONAL_LOCKS=0", "LC_ALL=C")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return out, fmt.Errorf("git %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}

func gitLine(ctx context.Context, dir string, args ...string) (string, error) {
	out, err := Git(ctx, dir, args...)
	return strings.TrimSpace(string(out)), err
}

func realPath(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return p
}

// Analyze looks at the repository in dir. It returns a *Skip error, with a reason, when the git engine should not be used: dir is not the repository's top
// level, a submodule or Git LFS is in use, the repository has no remote on GitHub, or no commit of HEAD's history is known to the remote.
func Analyze(ctx context.Context, dir string) (*Repo, error) {
	dir = realPath(dir)
	top, err := gitLine(ctx, dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return nil, skipf("the folder is not a git repository")
	}
	top = realPath(top)
	if top != dir {
		return nil, skipf("the folder is inside the repository %s, not its top level: run berth from the top level", top)
	}
	if _, err := os.Stat(filepath.Join(top, ".gitmodules")); err == nil {
		return nil, skipf("the repository has submodules")
	}
	if usesLFS(ctx, top) {
		return nil, skipf("the repository uses Git LFS")
	}
	r := &Repo{Top: top}
	r.Shallow = func() bool { v, _ := gitLine(ctx, top, "rev-parse", "--is-shallow-repository"); return v == "true" }()
	if r.Head, err = gitLine(ctx, top, "rev-parse", "--verify", "-q", "HEAD^{commit}"); err != nil || r.Head == "" {
		return nil, skipf("the repository has no commits yet")
	}
	r.Branch, _ = gitLine(ctx, top, "symbolic-ref", "-q", "--short", "HEAD")

	remote, url, err := pickRemote(ctx, top, r.Branch)
	if err != nil {
		return nil, err
	}
	norm, ok := NormalizeGitHub(url)
	if !ok {
		return nil, skipf("the remote %s is not on GitHub", remote)
	}
	r.Remote, r.URL = remote, norm
	if err := chooseBase(ctx, r); err != nil {
		return nil, err
	}
	return r, nil
}

// usesLFS reports whether any .gitattributes in the work tree (as git sees the tracked ones) sends files through the lfs filter.
func usesLFS(ctx context.Context, top string) bool {
	out, err := Git(ctx, top, "ls-files", "-z", "--", ".gitattributes", "*/.gitattributes")
	if err != nil {
		return false
	}
	for _, f := range splitNUL(out) {
		b, err := os.ReadFile(filepath.Join(top, filepath.FromSlash(f)))
		if err == nil && bytes.Contains(b, []byte("filter=lfs")) {
			return true
		}
	}
	return false
}

// pickRemote chooses the remote to take the base from: the branch's own, else origin, else the only remote there is.
func pickRemote(ctx context.Context, top, branch string) (name, url string, err error) {
	names, _ := gitLine(ctx, top, "remote")
	have := strings.Fields(names)
	if len(have) == 0 {
		return "", "", skipf("the repository has no remote")
	}
	cand := ""
	if branch != "" {
		if v, e := gitLine(ctx, top, "config", "--get", "branch."+branch+".remote"); e == nil && v != "" && v != "." {
			cand = v
		}
	}
	isRemote := func(n string) bool {
		for _, h := range have {
			if h == n {
				return true
			}
		}
		return false
	}
	switch {
	case cand != "" && isRemote(cand):
		name = cand
	case isRemote("origin"):
		name = "origin"
	case len(have) == 1:
		name = have[0]
	default:
		return "", "", skipf("the repository has several remotes and none is origin or the branch's own")
	}
	url, err = gitLine(ctx, top, "remote", "get-url", name)
	if err != nil || url == "" {
		return "", "", skipf("the remote %s has no URL", name)
	}
	return name, url, nil
}

func revExists(ctx context.Context, top, ref string) bool {
	_, err := Git(ctx, top, "rev-parse", "--verify", "-q", ref+"^{commit}")
	return err == nil
}

// chooseBase picks, among the remote-tracking branches that exist, the merge base with HEAD that is closest to HEAD (the fewest commits of the person's own on
// top). Candidates, in the order that breaks a tie: the branch's upstream, <remote>/<branch>, <remote>/main, <remote>/master, <remote>/HEAD. A Skip when none
// exists: the base must be something the remote has, and only remote-tracking branches say so without asking the network.
func chooseBase(ctx context.Context, r *Repo) error {
	var refs []string
	add := func(ref string) {
		for _, x := range refs {
			if x == ref {
				return
			}
		}
		if revExists(ctx, r.Top, "refs/remotes/"+ref) {
			refs = append(refs, ref)
		}
	}
	if r.Branch != "" {
		if up, err := gitLine(ctx, r.Top, "rev-parse", "--abbrev-ref", "--symbolic-full-name", r.Branch+"@{upstream}"); err == nil && strings.HasPrefix(up, r.Remote+"/") {
			add(up)
		}
		add(r.Remote + "/" + r.Branch)
	}
	add(r.Remote + "/main")
	add(r.Remote + "/master")
	add(r.Remote + "/HEAD") // usually an alias of the default branch: last, so a tie is named after the real branch
	if len(refs) == 0 {
		return skipf("no remote-tracking branch of %s is known here (run git fetch)", r.Remote)
	}
	best, bestAhead, bestRef := "", -1, ""
	for _, ref := range refs {
		mb, err := gitLine(ctx, r.Top, "merge-base", "HEAD", "refs/remotes/"+ref)
		if err != nil || mb == "" {
			continue
		}
		cnt, err := gitLine(ctx, r.Top, "rev-list", "--count", mb+"..HEAD")
		if err != nil {
			continue
		}
		n, err := strconv.Atoi(cnt)
		if err != nil {
			continue
		}
		if bestAhead < 0 || n < bestAhead {
			best, bestAhead, bestRef = mb, n, ref
		}
	}
	if best == "" {
		return skipf("HEAD shares no history with the branches of %s", r.Remote)
	}
	r.Base, r.Ahead, r.BaseRef = best, bestAhead, bestRef
	return nil
}

func splitNUL(b []byte) []string {
	var out []string
	for _, s := range bytes.Split(b, []byte{0}) {
		if len(s) > 0 {
			out = append(out, string(s))
		}
	}
	return out
}
