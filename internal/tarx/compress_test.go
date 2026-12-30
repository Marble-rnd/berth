package tarx

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func gz(t testing.TB, b []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	w, _ := gzip.NewWriterLevel(&buf, GzipLevel)
	if _, err := w.Write(b); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestMaybeGunzipReadsGzipAndPlain(t *testing.T) {
	data := []byte(strings.Repeat("hello world\n", 1000))
	for name, in := range map[string][]byte{"gzip": gz(t, data), "plain": data} {
		wire := &CountWriter{}
		r, err := MaybeGunzip(bytes.NewReader(in), 0, wire)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		got, err := io.ReadAll(r)
		if err != nil || !bytes.Equal(got, data) {
			t.Fatalf("%s: got %d bytes, %v", name, len(got), err)
		}
		if wire.N() != int64(len(in)) {
			t.Fatalf("%s: wire counted %d, want %d", name, wire.N(), len(in))
		}
	}
	// an empty stream and a one byte stream are not gzip and not an error
	for _, in := range [][]byte{nil, {0x1f}} {
		r, err := MaybeGunzip(bytes.NewReader(in), 0, nil)
		if err != nil {
			t.Fatal(err)
		}
		if got, _ := io.ReadAll(r); !bytes.Equal(got, in) {
			t.Fatalf("short stream changed: %q", got)
		}
	}
}

// a gzip bomb: a few kilobytes that expand to far more than the limit must stop at the limit with ErrTooLarge, and not be read to the end
func TestGzipBombStopsAtTheLimit(t *testing.T) {
	bomb := gz(t, make([]byte, 200<<20)) // 200 MB of zeros, about 200 KB of gzip
	if len(bomb) > 1<<20 {
		t.Fatalf("the test bomb is %d bytes: not a bomb", len(bomb))
	}
	r, err := MaybeGunzip(bytes.NewReader(bomb), 1<<20, nil)
	if err != nil {
		t.Fatal(err)
	}
	n, err := io.Copy(io.Discard, r)
	if !errors.Is(err, ErrTooLarge) || n != 1<<20 {
		t.Fatalf("read %d bytes, err %v: want exactly the limit and ErrTooLarge", n, err)
	}
	// exactly at the limit is fine
	r, _ = MaybeGunzip(bytes.NewReader(gz(t, make([]byte, 4096))), 4096, nil)
	if n, err := io.Copy(io.Discard, r); err != nil || n != 4096 {
		t.Fatalf("a stream that ends at the limit: %d, %v", n, err)
	}
}

// the cp download path: a bomb inside a tar must not leave more than the limit on disk
func TestUnpackOfAGzipBombWritesNoMoreThanTheLimit(t *testing.T) {
	var tarBuf bytes.Buffer
	tw := tar.NewWriter(&tarBuf)
	const size = 100 << 20
	if err := tw.WriteHeader(&tar.Header{Name: "big.bin", Mode: 0o644, Size: size, Typeflag: tar.TypeReg}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(make([]byte, size)); err != nil {
		t.Fatal(err)
	}
	tw.Close()
	bomb := gz(t, tarBuf.Bytes())
	dir := t.TempDir()
	r, err := MaybeGunzip(bytes.NewReader(bomb), 2<<20, nil)
	if err != nil {
		t.Fatal(err)
	}
	err = Unpack(r, dir)
	if !errors.Is(err, ErrTooLarge) {
		t.Fatalf("want ErrTooLarge, got %v", err)
	}
	st, serr := os.Stat(filepath.Join(dir, "big.bin"))
	if serr != nil || st.Size() > 2<<20 {
		t.Fatalf("on disk: %v %v: nothing beyond the limit may be written", st, serr)
	}
}

func TestUnpackLimitedReadsGzip(t *testing.T) {
	var tarBuf bytes.Buffer
	tw := tar.NewWriter(&tarBuf)
	body := strings.Repeat("transcript line\n", 500)
	tw.WriteHeader(&tar.Header{Name: "a.jsonl", Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg})
	tw.Write([]byte(body))
	tw.Close()
	r, err := MaybeGunzip(bytes.NewReader(gz(t, tarBuf.Bytes())), 1<<20, nil)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if _, err := UnpackLimited(r, dir, Limits{MaxFile: 1 << 20, MaxTotal: 1 << 20}); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "a.jsonl")); string(b) != body {
		t.Fatal("content differs after gzip")
	}
}

func TestCompressibleDecision(t *testing.T) {
	for _, tc := range []struct {
		bytes, compressed int64
		want              bool
	}{
		{100, 0, true}, {100, 80, true}, {100, 81, false}, {100, 100, false}, {0, 0, true},
	} {
		if got := (Measurement{Bytes: tc.bytes, Compressed: tc.compressed}).Compressible(); got != tc.want {
			t.Errorf("%d of %d already compressed: %v, want %v", tc.compressed, tc.bytes, got, tc.want)
		}
	}
}

func TestMeasureCountsAlreadyCompressedFiles(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "a.txt"), make([]byte, 100), 0o644)
	os.WriteFile(filepath.Join(dir, "b.ZIP"), make([]byte, 400), 0o644)
	os.WriteFile(filepath.Join(dir, "c.png"), make([]byte, 50), 0o644)
	m, err := Measure(dir, nil)
	if err != nil || m.Bytes != 550 || m.Compressed != 450 || m.Compressible() {
		t.Fatalf("%+v %v", m, err)
	}
	mi, err := MeasureItems([]Item{{Src: dir}})
	if err != nil || mi.Compressed != 450 {
		t.Fatalf("items: %+v %v", mi, err)
	}
}

// BenchmarkGzipStage packs a synthetic tree of JSON, JavaScript and text (about 40 MB) and compresses the tar stream at berth's level: it reports the ratio
// and the speed of the compression stage, to compare with the 1 to 5 MB/s of the connection.
func BenchmarkGzipStage(b *testing.B) {
	dir := b.TempDir()
	for i := 0; i < 400; i++ {
		sub := filepath.Join(dir, fmt.Sprintf("pkg%03d", i%40), "lib")
		os.MkdirAll(sub, 0o755)
		var sb strings.Builder
		switch i % 3 {
		case 0: // JSON
			sb.WriteString("{\n")
			for k := 0; k < 1500; k++ {
				fmt.Fprintf(&sb, "  \"key%d_%d\": {\"name\": \"value-%d\", \"version\": \"1.%d.%d\", \"deps\": [\"a\", \"b\", \"c\"]},\n", i, k, k*7+i, k%9, k%13)
			}
			sb.WriteString("  \"end\": true\n}\n")
		case 1: // JavaScript
			for k := 0; k < 1500; k++ {
				fmt.Fprintf(&sb, "export function handler%d_%d(request, response) {\n  const value = request.params.id + %d;\n  return response.json({ ok: true, value });\n}\n", i, k, k)
			}
		default: // prose and logs
			for k := 0; k < 1500; k++ {
				fmt.Fprintf(&sb, "2026-12-29T10:%02d:%02d INFO worker-%d processed batch %d in %d ms without errors\n", k%60, k%59, i%8, k, 10+k%90)
			}
		}
		os.WriteFile(filepath.Join(sub, fmt.Sprintf("file%d.dat", i)), []byte(sb.String()), 0o644)
	}
	var raw bytes.Buffer
	if err := PackContents(&raw, dir, nil); err != nil {
		b.Fatal(err)
	}
	b.SetBytes(int64(raw.Len()))
	b.ResetTimer()
	var wire int64
	start := time.Now()
	for i := 0; i < b.N; i++ {
		cw := &CountWriter{}
		w, _ := gzip.NewWriterLevel(cw, GzipLevel)
		w.Write(raw.Bytes())
		w.Close()
		wire = cw.N()
	}
	_ = start
	b.ReportMetric(float64(raw.Len())/float64(wire), "ratio")
	b.ReportMetric(float64(raw.Len())/1e6, "raw_MB")
}
