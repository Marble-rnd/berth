package lease

import (
	"compress/gzip"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"sync"

	"github.com/Marble-rnd/berth/internal/tarx"
)

// Transfers between this machine and a lease go through the Kubernetes exec connection, which carries 1 to 5 MB/s. Text, JSON and source compress 2 to 10 times,
// so every tar stream berth sends or receives is gzip level 1 (well over 50 MB/s in Go: the connection stays the limit), unless the files are mostly already
// compressed or BERTH_COMPRESS=off.

// maxDownloadBytes is the most a berth cp from a lease unpacks, after decompression: a stream from a lease is data to be checked, and a few kilobytes of gzip
// must never become the disk of this machine.
const maxDownloadBytes = 64 << 30

// compressOff says whether compression was turned off with BERTH_COMPRESS=off (or 0, false, no).
func (m *Manager) compressOff() bool {
	switch strings.ToLower(strings.TrimSpace(m.Getenv("BERTH_COMPRESS"))) {
	case "off", "0", "false", "no":
		return true
	}
	return false
}

// wantCompress decides for a copy described by meas: yes, unless it is turned off or most of the bytes are already compressed files.
func (m *Manager) wantCompress(meas tarx.Measurement) bool {
	return !m.compressOff() && meas.Compressible()
}

// measureCopy measures what CopyToWith is about to send, for the compression decision only (the caller's size cap works on its own measurement).
func measureCopy(src string, o CopyOptions) tarx.Measurement {
	st, err := os.Stat(src)
	if err != nil {
		return tarx.Measurement{}
	}
	if !st.IsDir() {
		meas := tarx.Measurement{Bytes: st.Size(), Files: 1}
		if tarx.IsCompressedName(src) {
			meas.Compressed = st.Size()
		}
		return meas
	}
	var meas tarx.Measurement
	if o.Contents && o.Files != nil {
		meas, _ = tarx.MeasureItems([]tarx.Item{{Src: src, Files: o.Files, Exclude: o.Excludes}})
	} else {
		meas, _ = tarx.Measure(src, o.Excludes)
	}
	return meas
}

// packStream starts pack in the background and returns the reader the lease's stdin reads: the tar stream, gzip compressed when compress is set. prog (may be
// nil) counts the tar bytes (what the person sees) and, when compressing, the bytes that really go over the connection.
func packStream(compress bool, prog *Progress, pack func(w io.Writer) error) *io.PipeReader {
	pr, pw := io.Pipe()
	go func() {
		var sink io.Writer = pw
		var gz *gzip.Writer
		if compress {
			wire := &tarx.CountWriter{W: pw}
			if prog != nil {
				prog.setWire(wire)
			}
			gz, _ = gzip.NewWriterLevel(wire, tarx.GzipLevel)
			sink = gz
		}
		if prog != nil {
			sink = io.MultiWriter(sink, prog)
		}
		err := pack(sink)
		if gz != nil {
			if cerr := gz.Close(); err == nil {
				err = cerr
			}
		}
		pw.CloseWithError(err)
	}()
	return pr
}

// zflag is the third argument of the upload script: "z" when the stream is gzip.
func zflag(compress bool) string {
	if compress {
		return "z"
	}
	return ""
}

// futureStamp is what GNU tar says for a file whose modification time is ahead of the lease's clock: harmless (a clock difference, or a file from a tool that
// writes times in the future), and printed once per file in the middle of the progress line.
var futureStamp = regexp.MustCompile(`time stamp .* is [0-9.]+ s in the future`)

// copyWarnings is the stderr of a lease-side copy step. It writes whole lines only, after clearing the progress line (so a warning never lands in the middle
// of it), prints a distinct warning once, and says at the end how many times the harmless ones came.
type copyWarnings struct {
	prog   *Progress
	out    io.Writer
	prefix string

	mu     sync.Mutex
	part   []byte
	seen   map[string]int
	order  []string
	future int
}

// newCopyWarnings makes the stderr writer of a copy: prog may be nil (a plain copy with no progress line).
func newCopyWarnings(out io.Writer, prog *Progress) *copyWarnings {
	w := &copyWarnings{prog: prog, out: out, seen: map[string]int{}}
	if prog != nil {
		w.prefix = prog.Prefix
	}
	return w
}

func (w *copyWarnings) Write(b []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.part = append(w.part, b...)
	for {
		i := strings.IndexByte(string(w.part), '\n')
		if i < 0 {
			break
		}
		w.line(strings.TrimRight(string(w.part[:i]), "\r"))
		w.part = w.part[i+1:]
	}
	return len(b), nil
}

func (w *copyWarnings) say(format string, args ...any) {
	if w.prog != nil {
		w.prog.Logf(format, args...)
		return
	}
	fmt.Fprintf(w.out, format+"\n", args...)
}

func (w *copyWarnings) line(s string) {
	if strings.TrimSpace(s) == "" {
		return
	}
	if futureStamp.MatchString(s) {
		w.future++
		return
	}
	w.seen[s]++
	if w.seen[s] == 1 {
		w.order = append(w.order, s)
		w.say("%s%s", w.prefix, s)
	}
}

// Close writes a last line that had no newline and then the summary of what was left out.
func (w *copyWarnings) Close() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.part) > 0 {
		w.line(strings.TrimRight(string(w.part), "\r"))
		w.part = nil
	}
	if w.future > 0 {
		w.say("%s%d file%s had a time stamp in the future (harmless: the clock of the lease and this machine differ)", w.prefix, w.future, plural(w.future))
	}
	for _, s := range w.order {
		if n := w.seen[s]; n > 1 {
			w.say("%s%s (and %d more time%s)", w.prefix, s, n-1, plural(n-1))
		}
	}
}
