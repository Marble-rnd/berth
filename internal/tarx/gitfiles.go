package tarx

import (
	"bytes"
	"context"
	"os/exec"
	"strings"
	"time"
)

// GitFiles lists the files of the git repository at dir that git would not ignore: tracked files and untracked ones that are not in .gitignore. Paths are
// relative to dir and slash separated. ok is false when dir is not inside a git work tree (or git is not installed): the caller then copies everything
// and says that the option had no effect.
func GitFiles(dir string) (files []string, ok bool, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if out, e := exec.CommandContext(ctx, "git", "-C", dir, "rev-parse", "--is-inside-work-tree").Output(); e != nil || strings.TrimSpace(string(out)) != "true" {
		return nil, false, nil
	}
	// --full-name is not used: paths relative to dir are what the archive needs (-C dir makes git print them that way)
	out, e := exec.CommandContext(ctx, "git", "-C", dir, "ls-files", "-z", "--cached", "--others", "--exclude-standard").Output()
	if e != nil {
		return nil, false, e
	}
	seen := map[string]bool{}
	for _, f := range bytes.Split(out, []byte{0}) {
		s := string(f)
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		files = append(files, s)
	}
	return files, true, nil
}
