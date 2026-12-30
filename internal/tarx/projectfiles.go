package tarx

import (
	"bytes"
	"context"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// FileSet is the files of a folder that berth copies when it honours ignore files: what git would not ignore (tracked and untracked-not-ignored), adjusted by
// the .berthignore files that apply (more excluded, and files that .gitignore ignores brought back by "!" rules).
type FileSet struct {
	// Files are the paths to copy, relative to the folder, slash separated, sorted.
	Files []string
	// Git says the folder is inside a git work tree. Berth says at least one .berthignore with a rule applied. When neither, the caller copies everything.
	Git, Berth bool
	// Reincluded are the files that came back through a "!" rule although git ignores them (sorted).
	Reincluded []string
	// Excluded is how many files git would copy that .berthignore leaves out.
	Excluded int
}

// OK reports whether the set is a real selection (git or .berthignore decided), not "every file".
func (f *FileSet) OK() bool { return f.Git || f.Berth }

// ProjectFiles lists the files of dir to copy, honouring .gitignore (through git) and .berthignore (in the folder, in the folders below it and in the folders
// above it up to the git top level). .berthignore has the syntax and the semantics of .gitignore and is applied after it: its rules win in a folder that has
// both. In a folder that is not a git work tree .berthignore works on its own.
func ProjectFiles(dir string) (*FileSet, error) {
	return projectFiles(dir, IgnoreFileName)
}

func projectFiles(dir, ignoreName string) (*FileSet, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	res := &FileSet{}

	top := ""
	if out, e := exec.CommandContext(ctx, "git", "-C", dir, "rev-parse", "--is-inside-work-tree", "--show-toplevel").Output(); e == nil {
		lines := strings.Split(strings.TrimSpace(string(out)), "\n")
		if len(lines) == 2 && lines[0] == "true" {
			res.Git = true
			if real, err := filepath.EvalSymlinks(lines[1]); err == nil {
				top = real
			} else {
				top = lines[1]
			}
		}
	}
	realDir := dir
	if r, err := filepath.EvalSymlinks(dir); err == nil {
		realDir = r
	}
	root := realDir
	if res.Git {
		root = top
	}
	set, err := NewIgnoreSet(realDir, root, ignoreName)
	if err != nil {
		return nil, err
	}

	var candidates []string
	if res.Git {
		// tracked files and untracked ones that .gitignore does not ignore
		out, e := exec.CommandContext(ctx, "git", "-C", dir, "ls-files", "-z", "--cached", "--others", "--exclude-standard").Output()
		if e != nil {
			return nil, e
		}
		candidates = splitNUL(out)
	} else {
		// no git: every file, folders an ignore file excludes are not entered
		set.LoadFolder("")
		err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				if os.IsPermission(err) {
					if d != nil && d.IsDir() {
						return filepath.SkipDir
					}
					return nil
				}
				return err
			}
			rel, _ := filepath.Rel(dir, p)
			rel = filepath.ToSlash(rel)
			if rel == "." {
				return nil
			}
			if d.IsDir() {
				set.LoadFolder(rel)
				if dec, inc := set.Verdict(rel, true); dec && !inc {
					return filepath.SkipDir
				}
				return nil
			}
			if d.Type().IsRegular() || d.Type()&fs.ModeSymlink != 0 {
				candidates = append(candidates, rel)
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}

	loadAbove := func(rel string) {
		for d := path.Dir(rel); d != "." && d != "/"; d = path.Dir(d) {
			set.LoadFolder(d)
		}
	}
	set.LoadFolder("")
	for _, c := range candidates {
		loadAbove(c)
	}
	res.Berth = set.HasRules()

	keep := map[string]bool{}
	for _, c := range candidates {
		if dec, inc := set.Verdict(c, false); dec && !inc {
			res.Excluded++
			continue
		}
		keep[c] = true
	}

	// files that git ignores and a "!" rule brings back
	if res.Git && set.HasNegation() {
		out, e := exec.CommandContext(ctx, "git", "-C", dir, "ls-files", "-z", "--others", "--ignored", "--exclude-standard", "--directory").Output()
		if e == nil {
			for _, ig := range splitNUL(out) {
				if strings.HasSuffix(ig, "/") {
					folder := strings.TrimSuffix(ig, "/")
					set.LoadFolder(folder)
					if dec, inc := set.Verdict(folder, true); !(dec && inc) {
						continue // a folder git ignores stays out unless a rule brings the folder itself back
					}
					_ = filepath.WalkDir(filepath.Join(dir, filepath.FromSlash(folder)), func(p string, d fs.DirEntry, err error) error {
						if err != nil {
							return nil
						}
						rel, _ := filepath.Rel(dir, p)
						rel = filepath.ToSlash(rel)
						if d.IsDir() {
							set.LoadFolder(rel)
							if dec, inc := set.Verdict(rel, true); dec && !inc {
								return filepath.SkipDir
							}
							return nil
						}
						if !d.Type().IsRegular() && d.Type()&fs.ModeSymlink == 0 {
							return nil
						}
						if dec, inc := set.Verdict(rel, false); dec && !inc {
							return nil
						}
						if !keep[rel] {
							keep[rel] = true
							res.Reincluded = append(res.Reincluded, rel)
						}
						return nil
					})
					continue
				}
				loadAbove(ig)
				if dec, inc := set.Verdict(ig, false); dec && inc && !keep[ig] {
					keep[ig] = true
					res.Reincluded = append(res.Reincluded, ig)
				}
			}
		}
	}

	for f := range keep {
		res.Files = append(res.Files, f)
	}
	sort.Strings(res.Files)
	sort.Strings(res.Reincluded)
	if res.Files == nil {
		res.Files = []string{}
	}
	return res, nil
}

func splitNUL(b []byte) []string {
	var out []string
	seen := map[string]bool{}
	for _, f := range bytes.Split(b, []byte{0}) {
		s := string(f)
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

// SecretLooking returns the re-included files whose names look like secrets (see LooksSecret), at most limit of them, and how many there are in all.
func (f *FileSet) SecretLooking(limit int) (names []string, total int) {
	for _, r := range f.Reincluded {
		if LooksSecret(r) {
			total++
			if len(names) < limit {
				names = append(names, r)
			}
		}
	}
	return names, total
}
