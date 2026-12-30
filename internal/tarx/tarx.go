// Package tarx packs and unpacks tar streams in Go, so copying to and from a lease does not depend on the local tar (GNU or BSD).
package tarx

import (
	"archive/tar"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// excluded reports whether a slash path matches one of the patterns, like tar --exclude: a pattern may match the whole path or any single
// element of it (so ".git" excludes src/.git and everything below).
func excluded(rel string, patterns []string) bool {
	parts := strings.Split(rel, "/")
	for _, p := range patterns {
		if ok, _ := path.Match(p, rel); ok {
			return true
		}
		for _, part := range parts {
			if ok, _ := path.Match(p, part); ok {
				return true
			}
		}
	}
	return false
}

// Pack writes src (a file, a directory or a symlink) as a tar stream whose entries are named after src's base name.
func Pack(w io.Writer, src string, patterns []string) error {
	return pack(w, src, patterns, false)
}

// PackContents writes the directory src as a tar stream whose entries are named relative to src, with no top-level name of their own: unpacked into a
// directory, the contents of src land directly in it (the merge that a folder sync needs).
func PackContents(w io.Writer, src string, patterns []string) error {
	return pack(w, src, patterns, true)
}

func pack(w io.Writer, src string, patterns []string, contents bool) error {
	src = filepath.Clean(src)
	parent, base := filepath.Dir(src), filepath.Base(src)
	if contents {
		parent, base = src, ""
	}
	tw := tar.NewWriter(w)
	err := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(parent, p)
		rel = filepath.ToSlash(rel)
		if contents && rel == "." {
			return nil // the directory itself is the destination
		}
		if contents {
			if excluded(rel, patterns) {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
		} else if rel != base && excluded(strings.TrimPrefix(rel, base+"/"), patterns) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		mode := info.Mode()
		if !(mode.IsRegular() || mode.IsDir() || mode&fs.ModeSymlink != 0) {
			return nil // sockets, devices and pipes are not copied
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
		hdr.Name = rel
		// PAX keeps sub-second times; the default format rounds to the nearest second, which makes a copy look changed to rsync and make
		hdr.Format = tar.FormatPAX
		if mode.IsDir() {
			hdr.Name += "/"
		}
		hdr.Uid, hdr.Gid, hdr.Uname, hdr.Gname = 0, 0, "", ""
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		if mode.IsRegular() {
			f, err := os.Open(p)
			if err != nil {
				return err
			}
			defer f.Close()
			_, err = io.Copy(tw, f)
			return err
		}
		return nil
	})
	if err != nil {
		return err
	}
	return tw.Close()
}

// Unpack extracts a tar stream below dir. The stream comes from a machine we do not control, so every operation goes through an os.Root: the
// kernel-checked guarantee that nothing is created, changed or removed outside dir, whatever symlinks and ".." the archive uses. Names that are
// absolute or climb out with ".." are refused outright.
func Unpack(r io.Reader, dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	tr := tar.NewReader(r)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		name := path.Clean(strings.TrimPrefix(hdr.Name, "./"))
		if name == "." {
			continue
		}
		if path.IsAbs(name) || name == ".." || strings.HasPrefix(name, "../") {
			return fmt.Errorf("refusing archive entry %q", hdr.Name)
		}
		rel := filepath.FromSlash(name)
		refuse := func(err error) error { return fmt.Errorf("refusing archive entry %q: %w", hdr.Name, err) }
		if parent := filepath.Dir(rel); parent != "." {
			if err := root.MkdirAll(parent, 0o755); err != nil {
				return refuse(err)
			}
		}
		perm := fs.FileMode(hdr.Mode).Perm()
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := root.MkdirAll(rel, 0o755); err != nil {
				return refuse(err)
			}
			if err := root.Chmod(rel, perm|0o700); err != nil {
				return refuse(err)
			}
		case tar.TypeReg:
			if err := root.RemoveAll(rel); err != nil {
				return refuse(err)
			}
			f, err := root.OpenFile(rel, os.O_CREATE|os.O_WRONLY|os.O_EXCL, perm|0o600)
			if err != nil {
				return refuse(err)
			}
			if _, err := io.Copy(f, tr); err != nil {
				f.Close()
				return err
			}
			if err := f.Close(); err != nil {
				return err
			}
			if err := root.Chmod(rel, perm); err != nil {
				return refuse(err)
			}
			_ = root.Chtimes(rel, hdr.ModTime, hdr.ModTime)
		case tar.TypeSymlink:
			// the link itself may point anywhere; what the Root refuses is any later operation that goes through it out of dir
			if err := root.RemoveAll(rel); err != nil {
				return refuse(err)
			}
			if err := root.Symlink(hdr.Linkname, rel); err != nil {
				return refuse(err)
			}
		case tar.TypeLink:
			// a hard link to something already extracted; one that leads out of dir is refused by the Root and skipped
			if err := root.RemoveAll(rel); err != nil {
				return refuse(err)
			}
			target := path.Clean(strings.TrimPrefix(hdr.Linkname, "./"))
			if path.IsAbs(target) || target == ".." || strings.HasPrefix(target, "../") {
				return fmt.Errorf("refusing archive entry %q: hard link to %q", hdr.Name, hdr.Linkname)
			}
			if err := root.Link(filepath.FromSlash(target), rel); err != nil {
				return refuse(err)
			}
		}
	}
}

// Measurement is what a copy of a directory would send: the bytes of its regular files, how many files, and the bytes under each top-level entry.
type Measurement struct {
	Bytes int64
	Files int
	Top   map[string]int64
	// Compressed is how many of Bytes are in files that are already compressed (.zip, .png, .mp4 ...): see Compressible.
	Compressed int64
}

// Measure walks src with the same exclusion rules as PackContents and adds up what would be sent.
func Measure(src string, patterns []string) (Measurement, error) {
	src = filepath.Clean(src)
	m := Measurement{Top: map[string]int64{}}
	err := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrPermission) { // an unreadable entry is reported when the copy reaches it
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
			return nil
		}
		if excluded(rel, patterns) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		m.Bytes += info.Size()
		m.Files++
		if isCompressed(rel) {
			m.Compressed += info.Size()
		}
		top, _, _ := strings.Cut(rel, "/")
		m.Top[top] += info.Size()
		return nil
	})
	return m, err
}
