package tarx

import (
	"archive/tar"
	"compress/gzip"
	"io"
	"io/fs"
	"os"
	"sort"
	"time"
)

// Entry is one thing in an archive: a file, a folder or a symlink from disk under the name it has in the archive, or a file made of bytes in memory. It is what
// a copy over several connections splits up: the entries of the items are listed once, divided into groups, and each group is packed as a tar of its own.
type Entry struct {
	Name    string      // the name in the archive (slash separated, relative)
	Path    string      // the file on disk; empty for an in-memory file
	Data    []byte      // the content of an in-memory file (Path empty)
	Mode    fs.FileMode // the permission bits of an in-memory file (0o644 when zero)
	Replace []byte      // content sent in place of the file's own (Path set)
	Size    int64       // the bytes of content: what the entry weighs when groups are balanced
	Regular bool        // a regular file (not a folder, a symlink or an in-memory file with no size)
	// Mod is the modification time, in seconds, that the entry carries in the archive: the source file's own (also for a file whose content is replaced), so a second
	// copy can tell an unchanged file by size and time. 0 for a file made in memory, which has the time of its making and is always sent again.
	Mod int64
}

// ListEntries lists what PackItems would write, in the same order and with the same exclusions.
func ListEntries(items []Item) ([]Entry, error) {
	var out []Entry
	for _, it := range items {
		err := walkItem(it, func(name, p string, replace []byte, d fs.DirEntry) error {
			if p == "" { // an in-memory file
				out = append(out, Entry{Name: name, Data: it.Data, Mode: it.Mode, Size: int64(len(it.Data)), Regular: true})
				return nil
			}
			e := Entry{Name: name, Path: p, Replace: replace}
			switch {
			case replace != nil:
				e.Size, e.Regular = int64(len(replace)), true
				if d != nil {
					if info, err := d.Info(); err == nil {
						e.Mod = info.ModTime().Unix()
					}
				}
			case d != nil && d.Type().IsRegular():
				if info, err := d.Info(); err == nil {
					e.Size, e.Regular, e.Mod = info.Size(), true, info.ModTime().Unix()
				}
			}
			out = append(out, e)
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

// PackEntries writes the entries as one tar stream, with the same headers PackItems writes.
func PackEntries(w io.Writer, entries []Entry) error {
	tw := tar.NewWriter(w)
	for _, e := range entries {
		var err error
		if e.Path == "" {
			err = writeData(tw, e.Name, e.Data, e.Mode, time.Now())
		} else {
			err = writeFS(tw, e.Path, e.Name, e.Replace)
		}
		if err != nil {
			return err
		}
	}
	return tw.Close()
}

// TotalSize is the bytes of content in the entries.
func TotalSize(entries []Entry) (n int64) {
	for _, e := range entries {
		n += e.Size
	}
	return n
}

// Group divides the entries into at most n groups of about the same size, so that each can travel on its own connection. It is deterministic (the same entries
// give the same groups) and every entry lands in exactly one group. Folders, symlinks and the other things that are not regular files go to the first group,
// which is why that group is listed first; the regular files are placed largest first into the group that has the least so far, so one huge file is alone in
// its group and the rest share the other groups. A group that ends up empty is dropped. n <= 1 gives one group with everything, in the original order.
func Group(entries []Entry, n int) [][]Entry {
	if n <= 1 || len(entries) == 0 {
		return [][]Entry{entries}
	}
	groups := make([][]Entry, n)
	sizes := make([]int64, n)
	var files []Entry
	for _, e := range entries {
		if e.Regular {
			files = append(files, e)
		} else {
			groups[0] = append(groups[0], e)
		}
	}
	sort.SliceStable(files, func(i, j int) bool {
		if files[i].Size != files[j].Size {
			return files[i].Size > files[j].Size
		}
		return files[i].Name < files[j].Name
	})
	for _, f := range files {
		k := 0
		for i := 1; i < n; i++ {
			if sizes[i] < sizes[k] {
				k = i
			}
		}
		groups[k] = append(groups[k], f)
		sizes[k] += f.Size
	}
	var out [][]Entry
	for _, g := range groups {
		if len(g) == 0 {
			continue
		}
		// a folder entry before the files in it, files in name order: the order a single tar would have had within the group
		sort.SliceStable(g, func(i, j int) bool { return g[i].Name < g[j].Name })
		out = append(out, g)
	}
	return out
}

// EstimateGzip estimates what the regular files among the entries would weigh after gzip, by compressing the start of up to 64 of them (spread evenly over the
// list, at most 256 KiB each) and applying that ratio to the whole: cheap, and good enough to tell "10 MB" from "40 MB".
func EstimateGzip(entries []Entry) int64 {
	var files []Entry
	var total int64
	for _, e := range entries {
		if e.Regular && e.Size > 0 && e.Path != "" {
			files = append(files, e)
			total += e.Size
		}
	}
	if total == 0 {
		return 0
	}
	step := len(files)/64 + 1
	var raw, comp int64
	buf := make([]byte, 256<<10)
	for i := 0; i < len(files); i += step {
		f, err := os.Open(files[i].Path)
		if err != nil {
			continue
		}
		n, _ := io.ReadFull(f, buf)
		f.Close()
		if n == 0 {
			continue
		}
		cw := &CountWriter{}
		gz, _ := gzip.NewWriterLevel(cw, GzipLevel)
		gz.Write(buf[:n])
		gz.Close()
		raw += int64(n)
		comp += cw.N()
	}
	if raw == 0 {
		return total
	}
	return int64(float64(total) * float64(comp) / float64(raw))
}
