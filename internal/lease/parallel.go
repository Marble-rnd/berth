package lease

import (
	"context"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"

	"github.com/Marble-rnd/berth/internal/kube"
	"github.com/Marble-rnd/berth/internal/tarx"
)

// One exec connection to a lease carries about 0.8 MB/s over a VPN, whatever the line speed (a window of 128 KB over a 165 ms round trip), and connections add up:
// four of them carry about four times as much. So a big copy is split into groups of files of about the same size and each group travels as a tar of its own on
// its own connection, all unpacking into the same folder.

const (
	// defaultStreams is how many connections a big copy uses; BERTH_STREAMS=1..8 changes it, and 1 is the single stream there always was.
	defaultStreams = 4
	maxStreams     = 8
	// parallelMin is the payload under which one stream is used: starting several connections costs more than it saves.
	parallelMin = 4 << 20
)

// requestedStreams is BERTH_STREAMS as a number from 1 to 8 (anything else is the default).
func (m *Manager) requestedStreams() int {
	n, err := strconv.Atoi(strings.TrimSpace(m.Getenv("BERTH_STREAMS")))
	if err != nil || n < 1 {
		return defaultStreams
	}
	if n > maxStreams {
		return maxStreams
	}
	return n
}

// streamsFor decides how many connections a copy of this size and number of files uses.
func (m *Manager) streamsFor(bytes int64, files int) int {
	n := m.requestedStreams()
	if bytes < parallelMin || files < 2 {
		return 1
	}
	if n > files {
		n = files
	}
	return n
}

// runStreams runs n streams at once. The first one to fail cancels the others, and its error is the one returned: a copy that lost a stream is a failed copy.
func runStreams(ctx context.Context, n int, run func(ctx context.Context, i int) error) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var (
		wg    sync.WaitGroup
		mu    sync.Mutex
		first error
	)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if err := run(ctx, i); err != nil {
				mu.Lock()
				if first == nil {
					first = err
					cancel()
				}
				mu.Unlock()
			}
		}(i)
	}
	wg.Wait()
	return first
}

// The three steps of an upload that is split over several connections. prepUpload says where the streams unpack and fails, before any byte is sent, when the
// destination cannot exist; extractScript is one stream's tar; commitScript moves a replaced folder into place at the end.
//
// $1 is the path in the lease (a leading ~ is the home, a trailing / means "into this folder"), $2 the name of the top folder in the archive. It prints
// "merge DIR" (unpack into DIR, which now exists) or "replace TMP DEST" (unpack into TMP, then commitScript moves TMP/name to DEST).
const prepScript = `case $1 in ""|"~") d=$HOME/ ;; "~/"*) d=$HOME/${1#"~/"} ;; *) d=$1 ;; esac
if [ -d "$d" ] || case $1 in */) true ;; *) false ;; esac; then mkdir -p "$d" || exit 1; echo "merge $d"
else mkdir -p "$(dirname "$d")" || exit 1; t=$(mktemp -d) || exit 1; echo "replace $t $d"; fi`

// extractScript unpacks one stream into the folder $1; $2 is "z" for gzip.
const extractScript = `z=; [ "$2" = z ] && z=z
w=; tar --version 2>&1 | grep -q GNU && w=--warning=no-timestamp
exec tar $w -x${z}f - -C "$1" --no-same-owner`

// commitScript puts the unpacked folder $1/$3 in place at $2, replacing what was there, and removes the scratch folder.
const commitScript = `t=$1; d=$2; base=$3
rm -rf "$d" && mv "$t/$base" "$d"; r=$?; rm -rf "$t"; exit $r`

// abortScript removes the scratch folder $1 of a replace that failed.
const abortScript = `rm -rf "$1"`

// upTarget is what prepUpload found: where the streams unpack and, for a replace, what to do at the end.
type upTarget struct {
	Dir     string // the folder every stream unpacks into
	Replace bool
	Dest    string // replace only: the final path
}

func parsePrep(out string) (upTarget, error) {
	line := strings.TrimSpace(strings.SplitN(out, "\n", 2)[0])
	switch {
	case strings.HasPrefix(line, "merge "):
		return upTarget{Dir: strings.TrimPrefix(line, "merge ")}, nil
	case strings.HasPrefix(line, "replace "):
		parts := strings.SplitN(strings.TrimPrefix(line, "replace "), " ", 2)
		if len(parts) == 2 && parts[0] != "" && parts[1] != "" {
			return upTarget{Dir: parts[0], Replace: true, Dest: parts[1]}, nil
		}
	}
	return upTarget{}, fmt.Errorf("the lease answered %q when asked where to unpack", line)
}

// execSetup runs a script as a setup session in the lease and returns its stdout.
func (m *Manager) execSetup(ctx context.Context, lease, script string, args ...string) (string, error) {
	var out strings.Builder
	cmd := append([]string{sessionBin, "sh", "-c", script, "_"}, args...)
	code, err := m.KC.Exec(ctx, kube.ExecOptions{Namespace: m.NS, Pod: lease, Container: Container, Command: AsSetup(cmd), Stdout: &out, Stderr: m.Err})
	if err != nil {
		return "", err
	}
	if code != 0 {
		return "", fmt.Errorf("cannot create the destination in the lease (exit %d)", code)
	}
	return out.String(), nil
}

// uploadParallel sends the groups of entries to rpath on the lease, one connection per group. The destination is made (or refused) once, up front.
func (m *Manager) uploadParallel(ctx context.Context, lease, rpath, base string, groups [][]tarx.Entry, compress bool, prog *Progress) error {
	out, err := m.execSetup(ctx, lease, prepScript, rpath, base)
	if err != nil {
		return err
	}
	tgt, err := parsePrep(out)
	if err != nil {
		return err
	}
	if prog != nil {
		prog.setStreams(len(groups))
		stop := prog.Start()
		defer stop()
	}
	warn := newCopyWarnings(m.Err, prog)
	defer warn.Close()
	err = runStreams(ctx, len(groups), func(ctx context.Context, i int) error {
		pr := packStream(compress, prog, func(w io.Writer) error { return tarx.PackEntries(w, groups[i]) })
		defer pr.Close()
		code, err := m.KC.Exec(ctx, kube.ExecOptions{Namespace: m.NS, Pod: lease, Container: Container,
			Command: AsSetup([]string{sessionBin, "sh", "-c", extractScript, "_", tgt.Dir, zflag(compress)}), Stdin: pr, Stderr: warn})
		if err != nil {
			return err
		}
		if code != 0 {
			return copyFailed(code, compress)
		}
		return nil
	})
	if tgt.Replace {
		// the scratch folder is removed whatever happened; the move happens only when every stream finished
		cctx := context.WithoutCancel(ctx)
		if err != nil {
			_, _ = m.execSetup(cctx, lease, abortScript, tgt.Dir)
			return err
		}
		if _, cerr := m.execSetup(cctx, lease, commitScript, tgt.Dir, tgt.Dest, base); cerr != nil {
			return cerr
		}
	}
	return err
}
