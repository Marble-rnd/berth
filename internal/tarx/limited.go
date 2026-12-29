package tarx

import (
	"archive/tar"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// Limits make Unpack safe for an archive made by something that is not trusted: a lease runs whatever code a person (or an agent) put in it, and what it
// sends back is data to be checked, not to be believed.
type Limits struct {
	// MaxFile is the largest file accepted; a bigger one is an error. MaxTotal is the most bytes accepted in all.
	MaxFile, MaxTotal int64
	// Allow decides by name (slash separated, relative, cleaned) whether an entry is wanted; an entry it refuses is skipped and counted.
	Allow func(name string) bool
}

// UnpackLimited extracts the regular files of a tar stream below dir, and nothing else: no symlinks, hard links, devices or pipes (skipped), no name
// that is absolute, climbs out with ".." or fails Allow (skipped), files created new with mode 0600 and folders 0700, nothing over the Limits (an
// error). It returns the names it skipped. Every operation goes through an os.Root, so not even a symlink that already exists in dir can lead a write out.
func UnpackLimited(r io.Reader, dir string, lim Limits) (skipped []string, err error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	tr := tar.NewReader(r)
	var total int64
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return skipped, nil
		}
		if err != nil {
			return skipped, err
		}
		name := path.Clean(strings.TrimPrefix(hdr.Name, "./"))
		switch {
		case name == ".":
			continue
		case hdr.Typeflag == tar.TypeDir:
			continue // folders are made for the files that need them
		case hdr.Typeflag != tar.TypeReg:
			skipped = append(skipped, hdr.Name)
			continue
		case path.IsAbs(name) || name == ".." || strings.HasPrefix(name, "../") || strings.ContainsRune(name, 0) || strings.Contains(name, "\n"):
			skipped = append(skipped, hdr.Name)
			continue
		case lim.Allow != nil && !lim.Allow(name):
			skipped = append(skipped, hdr.Name)
			continue
		}
		if lim.MaxFile > 0 && hdr.Size > lim.MaxFile {
			return skipped, fmt.Errorf("the lease sent a file of %d bytes (%q), over the %d byte limit", hdr.Size, name, lim.MaxFile)
		}
		total += hdr.Size
		if lim.MaxTotal > 0 && total > lim.MaxTotal {
			return skipped, fmt.Errorf("the lease sent more than %d bytes", lim.MaxTotal)
		}
		rel := filepath.FromSlash(name)
		if parent := filepath.Dir(rel); parent != "." {
			if err := root.MkdirAll(parent, 0o700); err != nil {
				skipped = append(skipped, hdr.Name)
				continue
			}
		}
		f, err := root.OpenFile(rel, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o600)
		if err != nil {
			// a name that already exists in this archive, or a path through something that is not a folder: not extracted
			skipped = append(skipped, hdr.Name)
			continue
		}
		n, err := io.Copy(f, io.LimitReader(tr, hdr.Size))
		f.Close()
		if err != nil {
			return skipped, err
		}
		if n != hdr.Size {
			return skipped, io.ErrUnexpectedEOF
		}
		_ = root.Chtimes(rel, hdr.ModTime, hdr.ModTime)
	}
}
