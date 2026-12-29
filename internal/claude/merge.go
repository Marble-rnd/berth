package claude

import (
	"crypto/rand"
	"encoding/hex"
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
	Skipped   []string // not brought back: a name that is not a session file, or a place in the destination that could not be written safely
}

func (r MergeResult) Changed() int { return len(r.New) + len(r.Extended) + len(r.Diverged) }

// fromName is the name a diverged lease file is saved under: <id>.jsonl becomes <id>.from-<lease>.jsonl.
func fromName(rel, lease string) string {
	ext := filepath.Ext(rel)
	return strings.TrimSuffix(rel, ext) + ".from-" + lease + ext
}

// FromName is exported for the messages the caller prints.
func FromName(rel, lease string) string { return fromName(rel, lease) }

// opener opens a file for reading.
type opener func() (io.ReadCloser, int64, error)

// isPrefix reports whether the file a holds the first len(a) bytes of the file b (it may be b itself).
func isPrefix(a, b opener) (bool, error) {
	fa, sa, err := a()
	if err != nil {
		return false, err
	}
	defer fa.Close()
	fb, sb, err := b()
	if err != nil {
		return false, err
	}
	defer fb.Close()
	if sa > sb {
		return false, nil
	}
	ba, bb := make([]byte, 64<<10), make([]byte, 64<<10)
	for {
		n, err := io.ReadFull(fa, ba)
		if n > 0 {
			if _, e2 := io.ReadFull(fb, bb[:n]); e2 != nil || string(ba[:n]) != string(bb[:n]) {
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

func diskFile(p string) opener {
	return func() (io.ReadCloser, int64, error) {
		f, err := os.Open(p)
		if err != nil {
			return nil, 0, err
		}
		st, err := f.Stat()
		if err != nil {
			f.Close()
			return nil, 0, err
		}
		return f, st.Size(), nil
	}
}

func rootFile(r *os.Root, rel string) opener {
	return func() (io.ReadCloser, int64, error) {
		f, err := r.Open(rel)
		if err != nil {
			return nil, 0, err
		}
		st, err := f.Stat()
		if err != nil {
			f.Close()
			return nil, 0, err
		}
		return f, st.Size(), nil
	}
}

// writeAtomic puts the file src at rel below the root: a temporary file next to it (created new, mode 0600) and a rename, so nobody sees a half-written
// transcript. Through the Root, a symlink in the destination can never lead the write out of it.
func writeAtomic(root *os.Root, src, rel string) error {
	if parent := filepath.Dir(rel); parent != "." {
		if err := root.MkdirAll(parent, 0o700); err != nil {
			return err
		}
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	rnd := make([]byte, 6)
	if _, err := rand.Read(rnd); err != nil {
		return err
	}
	tmp := filepath.Join(filepath.Dir(rel), ".berth-pull-"+hex.EncodeToString(rnd))
	out, err := root.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		root.Remove(tmp)
		return err
	}
	if err := out.Close(); err != nil {
		root.Remove(tmp)
		return err
	}
	if err := root.Rename(tmp, rel); err != nil {
		root.Remove(tmp)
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
// Nothing in dstRoot is deleted or shortened. Only regular files below srcRoot are considered, and only those whose path is one Claude Code writes
// (ValidSessionPath); every write goes through an os.Root on dstRoot, so a symlink there cannot lead a write out of it, and a file that cannot be
// written safely is skipped, not followed.
func MergeTree(srcRoot, dstRoot, lease string) (MergeResult, error) {
	var res MergeResult
	if !ValidLeaseName(lease) {
		return res, fmt.Errorf("merging sessions: %q is not a lease name", lease)
	}
	if err := os.MkdirAll(dstRoot, 0o700); err != nil {
		return res, err
	}
	root, err := os.OpenRoot(dstRoot)
	if err != nil {
		return res, err
	}
	defer root.Close()
	err = filepath.WalkDir(srcRoot, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, rerr := filepath.Rel(srcRoot, p)
		if rerr != nil || rel == "." || strings.HasPrefix(rel, "..") {
			return nil
		}
		slash := filepath.ToSlash(rel)
		if !d.Type().IsRegular() || !ValidSessionPath(slash) {
			res.Skipped = append(res.Skipped, slash)
			return nil
		}
		ds, derr := root.Lstat(rel)
		switch {
		case os.IsNotExist(derr):
			if err := writeAtomic(root, p, rel); err != nil {
				res.Skipped = append(res.Skipped, slash)
				return nil
			}
			res.New = append(res.New, slash)
		case derr != nil:
			res.Skipped = append(res.Skipped, slash) // a parent that is a link out of the folder, or unreadable
		case !ds.Mode().IsRegular():
			res.Unchanged = append(res.Unchanged, slash) // a folder or a link where a file would go: left alone
		default:
			local, lease0 := rootFile(root, rel), diskFile(p)
			same, err := isPrefix(lease0, local) // the lease's file is the beginning of (or equal to) the local one
			if err != nil {
				res.Skipped = append(res.Skipped, slash)
				return nil
			}
			if same {
				res.Unchanged = append(res.Unchanged, slash)
				return nil
			}
			ext, err := isPrefix(local, lease0) // the local file is the beginning of the lease's: the lease's is longer
			if err != nil {
				res.Skipped = append(res.Skipped, slash)
				return nil
			}
			if ext {
				if err := writeAtomic(root, p, rel); err != nil {
					res.Skipped = append(res.Skipped, slash)
					return nil
				}
				res.Extended = append(res.Extended, slash)
				return nil
			}
			alt := fromName(rel, lease)
			if as, err := root.Lstat(alt); err == nil && as.Mode().IsRegular() {
				if same, _ := isPrefix(lease0, rootFile(root, alt)); same {
					if ext, _ := isPrefix(rootFile(root, alt), lease0); ext {
						res.Unchanged = append(res.Unchanged, slash) // saved by an earlier pull
						return nil
					}
				}
			}
			if err := writeAtomic(root, p, alt); err != nil {
				res.Skipped = append(res.Skipped, slash)
				return nil
			}
			res.Diverged = append(res.Diverged, slash)
		}
		return nil
	})
	sort.Strings(res.New)
	sort.Strings(res.Extended)
	sort.Strings(res.Diverged)
	sort.Strings(res.Skipped)
	if err != nil {
		return res, fmt.Errorf("merging sessions: %w", err)
	}
	return res, nil
}
