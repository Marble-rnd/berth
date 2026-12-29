package claude

import (
	"bytes"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// MergeResult says what MergeTree did, by path relative to the destination.
type MergeResult struct {
	New       []string // did not exist here: copied
	Extended  []string // the local file is the beginning of the lease's: replaced by the longer one
	Diverged  []string // both changed: the local file is kept and the lease's is saved next to it as <name>.from-<lease>.<ext>
	Unchanged []string // the same, or the lease's is the shorter one: nothing to do
}

func (r MergeResult) Changed() int { return len(r.New) + len(r.Extended) + len(r.Diverged) }

// fromName is the name a diverged lease file is saved under: <id>.jsonl becomes <id>.from-<lease>.jsonl.
func fromName(rel, lease string) string {
	ext := filepath.Ext(rel)
	return strings.TrimSuffix(rel, ext) + ".from-" + lease + ext
}

// isPrefixOf reports whether the file a holds the first len(a) bytes of the file b (and is not b itself).
func isPrefixOf(a, b string) (bool, error) {
	fa, err := os.Open(a)
	if err != nil {
		return false, err
	}
	defer fa.Close()
	fb, err := os.Open(b)
	if err != nil {
		return false, err
	}
	defer fb.Close()
	sa, err := fa.Stat()
	if err != nil {
		return false, err
	}
	sb, err := fb.Stat()
	if err != nil {
		return false, err
	}
	if sa.Size() > sb.Size() {
		return false, nil
	}
	ba, bb := make([]byte, 64<<10), make([]byte, 64<<10)
	for {
		n, err := io.ReadFull(fa, ba)
		if n > 0 {
			if _, e2 := io.ReadFull(fb, bb[:n]); e2 != nil || !bytes.Equal(ba[:n], bb[:n]) {
				return false, nil
			}
		}
		if err == io.EOF || err == io.ErrUnexpectedEOF {
			return true, nil
		}
		if err != nil {
			return false, err
		}
	}
}

// copyAtomic writes src to dst through a temporary file in dst's folder and a rename, so a reader (or another lease pulling at the same time) never sees a
// half-written file.
func copyAtomic(src, dst string, mode fs.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp, err := os.CreateTemp(filepath.Dir(dst), ".berth-pull-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	if _, err := io.Copy(tmp, in); err != nil {
		tmp.Close()
		os.Remove(name)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(name)
		return err
	}
	if err := os.Chmod(name, mode.Perm()|0o600); err != nil {
		os.Remove(name)
		return err
	}
	if err := os.Rename(name, dst); err != nil {
		os.Remove(name)
		return err
	}
	return nil
}

// MergeTree brings the files below srcRoot (the sessions pulled out of a lease) into dstRoot (the project's folder under ~/.claude/projects on the laptop)
// by these rules, which only ever add or lengthen:
//   - a file that is not in dstRoot is copied;
//   - a file in dstRoot that is the beginning of the lease's (transcripts only grow) is replaced by the longer one;
//   - a file that is the same, or longer than the lease's, is left alone;
//   - a file that differs in another way is kept, and the lease's version is saved as <name>.from-<lease>.<ext>.
//
// Nothing in dstRoot is deleted or shortened. Only regular files below srcRoot are considered; names that climb out of it are skipped.
func MergeTree(srcRoot, dstRoot, lease string) (MergeResult, error) {
	var res MergeResult
	err := filepath.WalkDir(srcRoot, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.Type().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(srcRoot, p)
		if err != nil || rel == "." || strings.HasPrefix(rel, "..") {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		dst := filepath.Join(dstRoot, rel)
		ds, derr := os.Lstat(dst)
		switch {
		case os.IsNotExist(derr):
			if err := copyAtomic(p, dst, info.Mode()); err != nil {
				return err
			}
			res.New = append(res.New, rel)
		case derr != nil:
			return derr
		case !ds.Mode().IsRegular():
			res.Unchanged = append(res.Unchanged, rel) // a folder or link where a file would go: leave it
		default:
			same, err := isPrefixOf(p, dst) // the lease's file is the beginning of (or equal to) the local one
			if err != nil {
				return err
			}
			if same {
				res.Unchanged = append(res.Unchanged, rel)
				return nil
			}
			ext, err := isPrefixOf(dst, p) // the local file is the beginning of the lease's: the lease's is longer
			if err != nil {
				return err
			}
			if ext {
				if err := copyAtomic(p, dst, ds.Mode()); err != nil {
					return err
				}
				res.Extended = append(res.Extended, rel)
				return nil
			}
			alt := filepath.Join(dstRoot, fromName(rel, lease))
			if as, err := os.Lstat(alt); err == nil && as.Mode().IsRegular() {
				if same, _ := isPrefixOf(p, alt); same {
					if ext, _ := isPrefixOf(alt, p); ext {
						res.Unchanged = append(res.Unchanged, rel)
						return nil
					}
				}
			}
			if err := copyAtomic(p, alt, info.Mode()); err != nil {
				return err
			}
			res.Diverged = append(res.Diverged, rel)
		}
		return nil
	})
	sort.Strings(res.New)
	sort.Strings(res.Extended)
	sort.Strings(res.Diverged)
	if err != nil {
		return res, fmt.Errorf("merging sessions: %w", err)
	}
	return res, nil
}
