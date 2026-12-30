package tarx

import (
	"bufio"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"
	"sync/atomic"
)

// GzipLevel is the level of every stream berth compresses: level 1 is the fast one (well over 50 MB/s in Go), far above what the connection to a lease
// carries, and it takes most of the size out of text, JSON and source.
const GzipLevel = gzip.BestSpeed

// CompressedExts are file types that are already compressed: gzip makes them no smaller, so a copy dominated by them is sent as it is.
var CompressedExts = map[string]bool{
	".gz": true, ".tgz": true, ".zip": true, ".xz": true, ".zst": true, ".bz2": true, ".7z": true, ".rar": true, ".lz4": true, ".br": true,
	".jar": true, ".war": true, ".whl": true, ".apk": true, ".deb": true, ".rpm": true, ".dmg": true, ".iso": true,
	".png": true, ".jpg": true, ".jpeg": true, ".gif": true, ".webp": true, ".avif": true, ".heic": true,
	".mp4": true, ".mov": true, ".mkv": true, ".webm": true, ".avi": true, ".mp3": true, ".m4a": true, ".aac": true, ".ogg": true, ".flac": true,
	".woff": true, ".woff2": true, ".pdf": true,
}

// isCompressed reports whether a file name is one of the already compressed types.
func isCompressed(name string) bool {
	return CompressedExts[strings.ToLower(path.Ext(name))]
}

// IsCompressedName reports whether a file name is one of the already compressed types.
func IsCompressedName(name string) bool { return isCompressed(name) }

// Compressible says whether gzip is worth it for what a Measurement describes: not when more than 80% of the bytes are already compressed files.
func (m Measurement) Compressible() bool { return m.Compressed*5 <= m.Bytes*4 }

// CountWriter counts the bytes written through it.
type CountWriter struct {
	W io.Writer // may be nil: only count
	n atomic.Int64
}

func (c *CountWriter) Write(b []byte) (int, error) {
	n := len(b)
	if c.W != nil {
		var err error
		n, err = c.W.Write(b)
		c.n.Add(int64(n))
		return n, err
	}
	c.n.Add(int64(n))
	return n, nil
}

// N is the number of bytes written so far.
func (c *CountWriter) N() int64 { return c.n.Load() }

// ErrTooLarge is returned when a stream, after decompression, is longer than the limit it was read under.
var ErrTooLarge = errors.New("the stream is longer than the limit")

// LimitReader reads at most max bytes of r and then fails with ErrTooLarge (not io.EOF: an unbounded stream must not look like a short one). max <= 0 is no limit.
func LimitReader(r io.Reader, max int64) io.Reader {
	if max <= 0 {
		return r
	}
	return &limitReader{r: r, left: max, max: max}
}

type limitReader struct {
	r         io.Reader
	left, max int64
}

func (l *limitReader) Read(p []byte) (int, error) {
	if l.left <= 0 {
		// one more byte tells a stream that ended exactly at the limit from one that goes on
		var one [1]byte
		n, err := l.r.Read(one[:])
		if n > 0 {
			return 0, fmt.Errorf("%w (%d bytes)", ErrTooLarge, l.max)
		}
		return 0, err
	}
	if int64(len(p)) > l.left {
		p = p[:l.left]
	}
	n, err := l.r.Read(p)
	l.left -= int64(n)
	return n, err
}

// MaybeGunzip returns a reader of the tar stream in r, decompressed when it is gzip and as it is when it is not (a lease whose tar cannot compress sends
// plain tar: the two are told apart by the gzip magic). max limits the DECOMPRESSED bytes read, so a few kilobytes of gzip can never become gigabytes on this
// machine: past max the reader fails with ErrTooLarge. max <= 0 is no limit. wire, when not nil, counts the bytes as they came (compressed).
func MaybeGunzip(r io.Reader, max int64, wire *CountWriter) (io.Reader, error) {
	if wire != nil {
		r = io.TeeReader(r, wire)
	}
	br := bufio.NewReaderSize(r, 64<<10)
	magic, err := br.Peek(2)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	if len(magic) == 2 && magic[0] == 0x1f && magic[1] == 0x8b {
		gz, err := gzip.NewReader(br)
		if err != nil {
			return nil, err
		}
		return LimitReader(gz, max), nil
	}
	return LimitReader(br, max), nil
}
