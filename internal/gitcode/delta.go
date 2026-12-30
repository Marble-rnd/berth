package gitcode

import (
	"context"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Delta is the person's own work on top of the base commit: what has to cross the slow link to make the lease's tree match the laptop's.
type Delta struct {
	// Send are the files (slash separated, relative to the top level) that exist here, are wanted in the lease, and differ from the base: changed, added
	// (committed after the base, staged or untracked) and files a .berthignore "!" rule brings back although git ignores them.
	Send []string
	// Gone are files of the base that no longer exist here (deleted, or renamed away): they are removed from the lease's tree.
	Gone []string
	// Hidden are files of the base that exist here but are not wanted in the lease (a .berthignore rule excludes them): they are removed from the lease's
	// tree and marked skip-worktree there, so git in the lease does not call them deleted.
	Hidden []string
}

// ComputeDelta compares the working tree with the base commit. want is the set of files the lease should have (tarx.FileSet.Files: what git would copy,
// adjusted by .berthignore); reincluded are files git ignores that .berthignore brings back. The staged state is not reproduced: only the tree.
func ComputeDelta(ctx context.Context, top, base string, want, reincluded []string) (*Delta, error) {
	return ComputeDeltaScoped(ctx, top, base, want, reincluded, nil)
}

// InScope reports whether the path (slash separated, relative to the top level) is inside one of the scope entries (a folder, or a file). An empty scope is the
// whole repository.
func InScope(scope []string, p string) bool {
	if len(scope) == 0 {
		return true
	}
	for _, s := range scope {
		s = strings.Trim(s, "/")
		if p == s || strings.HasPrefix(p, s+"/") {
			return true
		}
	}
	return false
}

// ComputeDeltaScoped is ComputeDelta for part of the repository: only paths inside scope (see InScope) are looked at, so a lease that has only that part checked
// out is not asked to remove or send anything outside it.
func ComputeDeltaScoped(ctx context.Context, top, base string, want, reincluded, scope []string) (*Delta, error) {
	wantSet := make(map[string]bool, len(want))
	for _, w := range want {
		if InScope(scope, w) {
			wantSet[w] = true
		}
	}
	// tracked files that differ from the base: modified, added since, deleted (git diff BASE compares the commit with the working tree)
	diff, err := Git(ctx, top, "diff", "-z", "--name-only", "--no-renames", "--no-ext-diff", base, "--")
	if err != nil {
		return nil, err
	}
	// untracked files that .gitignore does not ignore
	untracked, err := Git(ctx, top, "ls-files", "-z", "--others", "--exclude-standard")
	if err != nil {
		return nil, err
	}
	tree, err := Git(ctx, top, "ls-tree", "-r", "-z", "--name-only", base)
	if err != nil {
		return nil, err
	}

	d := &Delta{}
	seen := map[string]bool{}
	consider := func(p string) {
		if seen[p] {
			return
		}
		seen[p] = true
		if !wantSet[p] {
			return
		}
		if fi, err := os.Lstat(filepath.Join(top, filepath.FromSlash(p))); err == nil && (fi.Mode().IsRegular() || fi.Mode()&os.ModeSymlink != 0) {
			d.Send = append(d.Send, p)
		}
	}
	for _, p := range splitNUL(diff) {
		consider(p)
	}
	for _, p := range splitNUL(untracked) {
		consider(p)
	}
	for _, p := range reincluded {
		consider(p)
	}
	for _, p := range splitNUL(tree) {
		if !InScope(scope, p) {
			continue
		}
		_, err := os.Lstat(filepath.Join(top, filepath.FromSlash(p)))
		switch {
		case err != nil && os.IsNotExist(err):
			d.Gone = append(d.Gone, p)
		case err == nil && !wantSet[p]:
			d.Hidden = append(d.Hidden, p)
		}
	}
	sort.Strings(d.Send)
	sort.Strings(d.Gone)
	sort.Strings(d.Hidden)
	return d, nil
}

// TreeFiles lists the files (slash separated paths) of the commit rev as a set.
func TreeFiles(ctx context.Context, top, rev string) (map[string]bool, error) {
	out, err := Git(ctx, top, "ls-tree", "-r", "-z", "--name-only", rev)
	if err != nil {
		return nil, err
	}
	m := map[string]bool{}
	for _, p := range splitNUL(out) {
		m[p] = true
	}
	return m, nil
}
