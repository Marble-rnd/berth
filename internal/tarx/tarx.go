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
	src = filepath.Clean(src)
	parent, base := filepath.Dir(src), filepath.Base(src)
	tw := tar.NewWriter(w)
	err := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(parent, p)
		rel = filepath.ToSlash(rel)
		if rel != base && excluded(strings.TrimPrefix(rel, base+"/"), patterns) {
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

// within reports whether p is dir or below it.
func within(dir, p string) bool {
	rel, err := filepath.Rel(dir, p)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// Unpack extracts a tar stream below dir. It refuses names that are absolute or climb out with "..", and refuses to write through a symlink
// that leads outside dir: the stream comes from a machine we do not control.
func Unpack(r io.Reader, dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	root, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return err
	}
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
		target := filepath.Join(root, filepath.FromSlash(name))
		if !within(root, target) {
			return fmt.Errorf("refusing archive entry %q", hdr.Name)
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		realParent, err := filepath.EvalSymlinks(filepath.Dir(target))
		if err != nil || !within(root, realParent) {
			return fmt.Errorf("refusing to write %q through a symlink that leaves the destination", hdr.Name)
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
			os.Chmod(target, fs.FileMode(hdr.Mode).Perm()|0o700)
		case tar.TypeReg:
			os.RemoveAll(target)
			f, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, fs.FileMode(hdr.Mode).Perm()|0o600)
			if err != nil {
				return err
			}
			if _, err := io.Copy(f, tr); err != nil {
				f.Close()
				return err
			}
			if err := f.Close(); err != nil {
				return err
			}
			os.Chmod(target, fs.FileMode(hdr.Mode).Perm())
			os.Chtimes(target, hdr.ModTime, hdr.ModTime)
		case tar.TypeSymlink:
			os.RemoveAll(target)
			if err := os.Symlink(hdr.Linkname, target); err != nil {
				return err
			}
		case tar.TypeLink:
			// hard links inside the archive: link to the already extracted file
			os.RemoveAll(target)
			src := filepath.Join(root, filepath.FromSlash(path.Clean(hdr.Linkname)))
			if within(root, src) {
				_ = os.Link(src, target)
			}
		}
	}
}
