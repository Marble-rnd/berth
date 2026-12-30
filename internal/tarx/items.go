package tarx

import (
	"archive/tar"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
)

// Item is one thing that goes into an archive built by PackItems: a file or folder from disk under a name of its own, or a file made of bytes in memory.
// It is how berth builds the Claude pack: settings from ~/.claude, with the JSON files that hold the laptop's home path rewritten on the way out.
type Item struct {
	// Name is the item's name in the archive: slash separated, relative, no "..". For a directory Src an empty Name puts its contents at the top.
	Name string
	// Src is a file or directory on disk. Empty when Data is set.
	Src string
	// Data is the content of a file made in memory (Src empty). Mode is its permission bits (0o644 when zero).
	Data []byte
	Mode fs.FileMode
	// Exclude are patterns for a directory Src, like tar --exclude.
	Exclude []string
	// Replace maps a path inside a directory Src (slash separated) to the content to send in place of that file's own.
	Replace map[string][]byte
	// Files, when not nil, limits a directory Src to these paths (relative to Src, slash separated); Exclude still applies. A listed path that is
	// missing or is a directory is skipped.
	Files []string
}

func cleanName(n string) (string, error) {
	if n == "" {
		return "", nil
	}
	c := path.Clean(strings.TrimPrefix(n, "/"))
	if c == ".." || strings.HasPrefix(c, "../") || c == "." {
		return "", fmt.Errorf("bad archive name %q", n)
	}
	return c, nil
}

func join(prefix, rel string) string {
	switch {
	case prefix == "":
		return rel
	case rel == "" || rel == ".":
		return prefix
	}
	return prefix + "/" + rel
}

func writeData(tw *tar.Writer, name string, data []byte, mode fs.FileMode, mod time.Time) error {
	if mode == 0 {
		mode = 0o644
	}
	hdr := &tar.Header{Name: name, Mode: int64(mode.Perm()), Size: int64(len(data)), ModTime: mod, Typeflag: tar.TypeReg, Format: tar.FormatPAX}
	if err := tw.WriteHeader(hdr); err != nil {
		return err
	}
	_, err := tw.Write(data)
	return err
}

// writeFS writes the file, directory or symlink at p under name. Sockets, devices and pipes are skipped.
func writeFS(tw *tar.Writer, p, name string, replace []byte) error {
	info, err := os.Lstat(p)
	if err != nil {
		return err
	}
	mode := info.Mode()
	if !(mode.IsRegular() || mode.IsDir() || mode&fs.ModeSymlink != 0) {
		return nil
	}
	if replace != nil && mode.IsRegular() {
		return writeData(tw, name, replace, mode, info.ModTime())
	}
	link := ""
	if mode&fs.ModeSymlink != 0 {
		if link, err = os.Readlink(p); err != nil {
			return err
		}
	}
	hdr, err := tar.FileInfoHeader(info, link)
	if err != nil {
		return err
	}
	hdr.Name = name
	hdr.Format = tar.FormatPAX
	if mode.IsDir() {
		hdr.Name += "/"
	}
	hdr.Uid, hdr.Gid, hdr.Uname, hdr.Gname = 0, 0, "", ""
	if err := tw.WriteHeader(hdr); err != nil {
		return err
	}
	if !mode.IsRegular() {
		return nil
	}
	f, err := os.Open(p)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = io.Copy(tw, f)
	return err
}

// walkItem calls fn for every path an item contributes: the archive name, the path on disk and the replacement content (nil: the file's own).
func walkItem(it Item, fn func(name, p string, replace []byte, d fs.DirEntry) error) error {
	base, err := cleanName(it.Name)
	if err != nil {
		return err
	}
	if it.Src == "" {
		return fn(base, "", it.Data, nil)
	}
	src := filepath.Clean(it.Src)
	st, err := os.Lstat(src)
	if err != nil {
		return err
	}
	if !st.IsDir() {
		if base == "" {
			return fmt.Errorf("item for file %s needs a name", it.Src)
		}
		return fn(base, src, it.Replace[""], fs.FileInfoToDirEntry(st))
	}
	if it.Files != nil {
		for _, rel := range it.Files {
			rel = path.Clean(filepath.ToSlash(rel))
			if rel == "." || rel == ".." || strings.HasPrefix(rel, "../") || path.IsAbs(rel) || excluded(rel, it.Exclude) {
				continue
			}
			p := filepath.Join(src, filepath.FromSlash(rel))
			info, err := os.Lstat(p)
			if err != nil || info.IsDir() {
				continue // deleted since git listed it, or a submodule
			}
			if err := fn(join(base, rel), p, it.Replace[rel], fs.FileInfoToDirEntry(info)); err != nil {
				return err
			}
		}
		return nil
	}
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if os.IsPermission(err) {
				if d != nil && d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			return err
		}
		rel, _ := filepath.Rel(src, p)
		rel = filepath.ToSlash(rel)
		if rel == "." {
			if base == "" {
				return nil
			}
			return fn(base, p, nil, d)
		}
		if excluded(rel, it.Exclude) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		return fn(join(base, rel), p, it.Replace[rel], d)
	})
}

// PackItems writes the items as one tar stream, in order.
func PackItems(w io.Writer, items []Item) error {
	tw := tar.NewWriter(w)
	for _, it := range items {
		err := walkItem(it, func(name, p string, replace []byte, d fs.DirEntry) error {
			if p == "" { // Data
				return writeData(tw, name, it.Data, it.Mode, time.Now())
			}
			return writeFS(tw, p, name, replace)
		})
		if err != nil {
			return err
		}
	}
	return tw.Close()
}

// MeasureItems counts what PackItems would send: bytes of file content (replacements as they will be sent), files, and the bytes per top-level name.
func MeasureItems(items []Item) (Measurement, error) {
	m := Measurement{Top: map[string]int64{}}
	for _, it := range items {
		err := walkItem(it, func(name, p string, replace []byte, d fs.DirEntry) error {
			var n int64
			switch {
			case p == "":
				n = int64(len(it.Data))
			case replace != nil:
				n = int64(len(replace))
			case d != nil && d.Type().IsRegular():
				info, err := d.Info()
				if err != nil {
					return nil
				}
				n = info.Size()
			default:
				return nil
			}
			m.Bytes += n
			m.Files++
			if isCompressed(name) {
				m.Compressed += n
			}
			top, _, _ := strings.Cut(name, "/")
			m.Top[top] += n
			return nil
		})
		if err != nil {
			return m, err
		}
	}
	return m, nil
}
