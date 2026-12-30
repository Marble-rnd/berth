package lease

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/Marble-rnd/berth/internal/config"
	"github.com/Marble-rnd/berth/internal/kube"
	"github.com/Marble-rnd/berth/internal/tarx"
)

// A second start of a lease with a persistent home copies the same folders again: the config pack, the code, the sessions, the sync: entries. Nearly all of it is
// there already, so berth asks the lease what the destination holds, with ONE small command that lists its files as "size mtime name", and sends only the files that
// are missing or differ in size or modification time, the check rsync's "quick check" makes. It needs nothing on the laptop or in the lease beyond `find` and `stat`
// (busybox and GNU both have them), and it is the same for files berth rewrites on the way (plugin paths in JSON): a file is compared by the size it will have in the
// archive and the modification time of the source file it comes from. Nothing is ever removed in the lease: a merge stays a merge.
//
// Only regular files are compared. When something is sent, every folder and symlink entry goes along (they weigh nothing), so structure that was deleted comes back
// with the files; when nothing differs nothing is sent at all, not even the empty folders and symlinks. A file made in memory (no source file) has no stable time and is
// always sent; the few such files are small. The mode is not compared: the lease's umask changes it on the way, so it would never match.
//
// If the listing cannot be had (the folder is not there, the lease has no find or stat, the output is odd or too big) the answer is "no delta" and the copy is the full
// one it always was: never a silent skip. BERTH_DELTA=off turns it off.

// listScript prints the regular files under the folder $1 as "size mtime ./name" lines, gzip compressed when the lease has gzip. Exit 3: the folder is not there.
const listScript = `case $1 in ""|"~") d=$HOME ;; "~/"*) d=$HOME/${1#"~/"} ;; *) d=$1 ;; esac
[ -d "$d" ] && cd "$d" || exit 3
z=cat; command -v gzip >/dev/null 2>&1 && z="gzip -1"
find . -type f -exec stat -c '%s %Y %n' {} + 2>/dev/null | $z`

// maxListing is the most compressed bytes of a listing read: beyond it the folder is too big to compare cheaply and the copy is a full one.
const maxListing = 32 << 20

// remoteFile is what the lease holds for a path: its size and its modification time in seconds.
type remoteFile struct{ Size, Mod int64 }

// parseListing reads listScript's output (gzip or plain). ok is false when any line is not "size mtime ./name": a name with a newline in it, or output from a
// stat that does not know -c: the caller then sends everything.
func parseListing(r io.Reader) (map[string]remoteFile, bool) {
	plain, err := tarx.MaybeGunzip(r, 1<<30, nil)
	if err != nil {
		return nil, false
	}
	out := map[string]remoteFile{}
	sc := bufio.NewScanner(plain)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		parts := strings.SplitN(sc.Text(), " ", 3)
		if len(parts) != 3 || !strings.HasPrefix(parts[2], "./") {
			return nil, false
		}
		size, e1 := strconv.ParseInt(parts[0], 10, 64)
		mod, e2 := strconv.ParseInt(parts[1], 10, 64)
		if e1 != nil || e2 != nil {
			return nil, false
		}
		out[strings.TrimPrefix(parts[2], "./")] = remoteFile{Size: size, Mod: mod}
	}
	if sc.Err() != nil {
		return nil, false
	}
	return out, true
}

// capBuffer is a buffer that refuses to grow past its limit.
type capBuffer struct {
	bytes.Buffer
	limit int
}

var errListingTooBig = errors.New("listing too big")

func (c *capBuffer) Write(p []byte) (int, error) {
	if c.Len()+len(p) > c.limit {
		return 0, errListingTooBig
	}
	return c.Buffer.Write(p)
}

// remoteTree lists what the lease holds under rpath. ok is false when there is no usable listing, or the folder is empty or missing: the copy is then the full one.
func (m *Manager) remoteTree(ctx context.Context, lease, rpath string) (map[string]remoteFile, bool) {
	var out capBuffer
	out.limit = maxListing
	code, err := m.KC.Exec(ctx, kube.ExecOptions{Namespace: m.NS, Pod: lease, Container: Container,
		Command: AsSetup([]string{sessionBin, "sh", "-c", listScript, "_", rpath}), Stdout: &out, Stderr: io.Discard})
	if err != nil || code != 0 {
		return nil, false
	}
	rem, ok := parseListing(&out.Buffer)
	if !ok || len(rem) == 0 {
		return nil, false
	}
	return rem, true
}

// deltaStats says what a delta check found.
type deltaStats struct {
	Files     int   // regular files in the copy
	Bytes     int64 // their bytes: what was checked
	Changed   int   // files from a source that are missing or differ in the lease
	SentFiles int   // regular files that will be sent (changed ones and the always-sent in-memory ones)
	SentBytes int64
}

// deltaEntries keeps the entries to send: the regular files that are missing in the lease or differ in size or time, and, when there is any, every other entry
// (folders, symlinks). It returns none at all when every regular file is already there.
func deltaEntries(entries []tarx.Entry, remote map[string]remoteFile) ([]tarx.Entry, deltaStats) {
	var st deltaStats
	var changed, others []tarx.Entry
	for _, e := range entries {
		if !e.Regular {
			others = append(others, e)
			continue
		}
		st.Files++
		st.Bytes += e.Size
		fromSource := e.Path != "" && e.Mod != 0
		if fromSource {
			if r, ok := remote[e.Name]; ok && r.Size == e.Size && r.Mod == e.Mod {
				continue
			}
			st.Changed++
		}
		st.SentFiles++
		st.SentBytes += e.Size
		changed = append(changed, e)
	}
	if len(changed) == 0 {
		return nil, st
	}
	// the original order: a folder before what is in it
	keep := map[string]bool{}
	for _, e := range changed {
		keep[e.Name] = true
	}
	var send []tarx.Entry
	for _, e := range entries {
		if !e.Regular || keep[e.Name] {
			send = append(send, e)
		}
	}
	return send, st
}

func (m *Manager) deltaOff() bool {
	switch strings.ToLower(strings.TrimSpace(m.Getenv("BERTH_DELTA"))) {
	case "off", "0", "false", "no":
		return true
	}
	return false
}

// entriesMeasure describes the entries for the compression and stream decisions.
func entriesMeasure(entries []tarx.Entry) tarx.Measurement {
	var meas tarx.Measurement
	for _, e := range entries {
		if e.Regular {
			meas.Files++
			meas.Bytes += e.Size
			if tarx.IsCompressedName(e.Name) {
				meas.Compressed += e.Size
			}
		}
	}
	return meas
}

// tryDelta copies items into the folder rpath of the lease sending only what the lease lacks or has different, and says so. handled is false when there was no
// usable listing (nothing is sent in that case): the caller does the full copy.
func (m *Manager) tryDelta(ctx context.Context, lease, rpath string, items []tarx.Item, prog *Progress) (handled bool, err error) {
	if m.deltaOff() {
		return false, nil
	}
	rem, ok := m.remoteTree(ctx, lease, rpath)
	if !ok {
		return false, nil
	}
	entries, lerr := tarx.ListEntries(items)
	if lerr != nil {
		return false, nil
	}
	send, st := deltaEntries(entries, rem)
	if prog != nil && !prog.Quiet {
		line := fmt.Sprintf("%s checked, %d changed", config.FormatSize(st.Bytes), st.Changed)
		if st.SentFiles > 0 {
			line += fmt.Sprintf(" (%d file%s, %s sent)", st.SentFiles, plural(st.SentFiles), config.FormatSize(st.SentBytes))
		} else {
			line += " (nothing sent)"
		}
		prog.Logf("%s%s", prog.Prefix, line)
	}
	if len(send) == 0 {
		return true, nil
	}
	if !strings.HasSuffix(rpath, "/") {
		rpath += "/"
	}
	return true, m.sendEntries(ctx, lease, rpath, send, prog)
}

// sendEntries sends the entries into the folder rpath, over several connections when there is enough to send, as one gzip tar otherwise.
func (m *Manager) sendEntries(ctx context.Context, lease, rpath string, entries []tarx.Entry, prog *Progress) error {
	meas := entriesMeasure(entries)
	compress := m.wantCompress(meas)
	if n := m.streamsFor(meas.Bytes, meas.Files); n > 1 {
		if groups := tarx.Group(entries, n); len(groups) > 1 {
			return m.uploadParallel(ctx, lease, rpath, "x", groups, compress, prog)
		}
	}
	if prog != nil {
		stop := prog.Start()
		defer stop()
	}
	warn := newCopyWarnings(m.Err, prog)
	defer warn.Close()
	pr := packStream(compress, prog, func(w io.Writer) error { return tarx.PackEntries(w, entries) })
	code, err := m.KC.Exec(ctx, kube.ExecOptions{Namespace: m.NS, Pod: lease, Container: Container,
		Command: AsSetup([]string{sessionBin, "sh", "-c", upScript, "_", rpath, "x", zflag(compress)}), Stdin: pr, Stderr: warn})
	pr.Close()
	if err != nil {
		return err
	}
	if code != 0 {
		return copyFailed(code, compress)
	}
	return nil
}
