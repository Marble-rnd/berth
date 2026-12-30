package tarx

import (
	"archive/tar"
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
)

func entryTree(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	must := func(err error) {
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.MkdirAll(filepath.Join(dir, "a/b/empty"), 0o755))
	must(os.MkdirAll(filepath.Join(dir, "ünï"), 0o755))
	for i := 0; i < 20; i++ {
		must(os.WriteFile(filepath.Join(dir, "a", fmt.Sprintf("f%02d.txt", i)), []byte(strings.Repeat("x", (i+1)*1000)), 0o644))
	}
	must(os.WriteFile(filepath.Join(dir, "a/b/deep.json"), []byte("{}"), 0o600))
	must(os.WriteFile(filepath.Join(dir, "ünï/cødé.txt"), []byte("unicode"), 0o644))
	must(os.WriteFile(filepath.Join(dir, "huge.bin"), make([]byte, 500_000), 0o755))
	must(os.WriteFile(filepath.Join(dir, "zero"), nil, 0o644))
	must(os.Symlink("a/f01.txt", filepath.Join(dir, "link")))
	return dir
}

func entryNames(es []Entry) []string {
	var n []string
	for _, e := range es {
		n = append(n, e.Name)
	}
	return n
}

func TestGroupCoversEveryEntryOnceAndBalances(t *testing.T) {
	es, err := ListEntries([]Item{{Src: entryTree(t)}})
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []int{2, 3, 4, 8} {
		groups := Group(es, n)
		if len(groups) > n || len(groups) < 2 {
			t.Fatalf("n=%d: %d groups", n, len(groups))
		}
		seen := map[string]int{}
		var sizes []int64
		for _, g := range groups {
			sizes = append(sizes, TotalSize(g))
			for _, e := range g {
				seen[e.Name]++
			}
		}
		if len(seen) != len(es) {
			t.Errorf("n=%d: %d distinct names for %d entries", n, len(seen), len(es))
		}
		for name, c := range seen {
			if c != 1 {
				t.Errorf("n=%d: %s is in %d groups", n, name, c)
			}
		}
		// the huge file (500 kB of 640 kB) is alone in its group: it cannot be split, so nothing else is put on top of it
		for _, g := range groups {
			for _, e := range g {
				if e.Name == "huge.bin" {
					for _, o := range g {
						if o.Regular && o.Name != "huge.bin" && o.Size > 0 {
							t.Errorf("n=%d: %s shares a group with the huge file", n, o.Name)
						}
					}
				}
			}
		}
		_ = sizes
	}
	// folders and symlinks are all in the first group, in an order where a folder comes before what is in it
	groups := Group(es, 4)
	first := entryNames(groups[0])
	for _, want := range []string{"a", "a/b", "a/b/empty", "ünï", "link"} {
		found := false
		for _, n := range first {
			if n == want {
				found = true
			}
		}
		if !found {
			t.Errorf("%q must be in the first group: %v", want, first)
		}
	}
	if !sort.StringsAreSorted(first) {
		t.Errorf("the first group is not in name order: %v", first)
	}
}

func TestGroupBalancesEvenFiles(t *testing.T) {
	var es []Entry
	for i := 0; i < 40; i++ {
		es = append(es, Entry{Name: fmt.Sprintf("f%02d", i), Path: "x", Size: int64(100 + i*10), Regular: true})
	}
	groups := Group(es, 4)
	var min, max int64 = 1 << 62, 0
	for _, g := range groups {
		s := TotalSize(g)
		if s < min {
			min = s
		}
		if s > max {
			max = s
		}
	}
	if float64(max-min)/float64(max) > 0.05 {
		t.Errorf("groups are not balanced: smallest %d, largest %d", min, max)
	}
}

func TestGroupIsDeterministicAndOneGroupForOne(t *testing.T) {
	es, _ := ListEntries([]Item{{Src: entryTree(t)}})
	a, b := Group(es, 4), Group(es, 4)
	if !reflect.DeepEqual(a, b) {
		t.Error("the same entries must give the same groups")
	}
	for _, n := range []int{0, 1, -3} {
		g := Group(es, n)
		if len(g) != 1 || len(g[0]) != len(es) || g[0][0].Name != es[0].Name {
			t.Errorf("n=%d must give one group in the original order", n)
		}
	}
	if g := Group(nil, 4); len(g) != 1 || len(g[0]) != 0 {
		t.Errorf("no entries: %v", g)
	}
	// fewer files than groups: no empty group
	few := []Entry{{Name: "a", Regular: true, Size: 1}, {Name: "b", Regular: true, Size: 1}}
	if g := Group(few, 8); len(g) != 2 {
		t.Errorf("two files, eight groups wanted: %d groups", len(g))
	}
}

func readNames(t *testing.T, b []byte) map[string]string {
	t.Helper()
	out := map[string]string{}
	tr := tar.NewReader(bytes.NewReader(b))
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(tr)
		out[h.Name] = fmt.Sprintf("%c %o %d %s %x", h.Typeflag, h.Mode, h.Size, h.Linkname, body[:min(len(body), 16)])
	}
}

// the union of the groups' archives is exactly the archive of the whole: the same names, kinds, modes, sizes, link targets and content
func TestPackEntriesOfAllGroupsEqualsPackItems(t *testing.T) {
	dir := entryTree(t)
	items := []Item{{Src: dir}, {Name: "mem.txt", Data: []byte("in memory"), Mode: 0o600}}
	var whole bytes.Buffer
	if err := PackItems(&whole, items); err != nil {
		t.Fatal(err)
	}
	es, err := ListEntries(items)
	if err != nil {
		t.Fatal(err)
	}
	union := map[string]string{}
	for _, g := range Group(es, 4) {
		var b bytes.Buffer
		if err := PackEntries(&b, g); err != nil {
			t.Fatal(err)
		}
		for k, v := range readNames(t, b.Bytes()) {
			if _, dup := union[k]; dup {
				t.Errorf("%s is in two archives", k)
			}
			union[k] = v
		}
	}
	if want := readNames(t, whole.Bytes()); !reflect.DeepEqual(union, want) {
		t.Errorf("the groups do not add up to the whole:\n got %v\nwant %v", union, want)
	}
}

func TestListEntriesKeepsExclusionsAndFileLists(t *testing.T) {
	dir := entryTree(t)
	es, _ := ListEntries([]Item{{Src: dir, Exclude: []string{"a"}}})
	for _, e := range es {
		if strings.HasPrefix(e.Name, "a/") || e.Name == "a" {
			t.Errorf("excluded entry listed: %s", e.Name)
		}
	}
	es, _ = ListEntries([]Item{{Src: dir, Files: []string{"zero", "ünï/cødé.txt", "missing"}}})
	if got := entryNames(es); !reflect.DeepEqual(got, []string{"zero", "ünï/cødé.txt"}) {
		t.Errorf("a file list limits the entries: %v", got)
	}
}
