package clipboard

import (
	"bytes"
	"encoding/base64"
	"strings"
	"testing"
)

func seq(sel, text, term string) string {
	return "\x1b]52;" + sel + ";" + base64.StdEncoding.EncodeToString([]byte(text)) + term
}

// run feeds the stream cut at the given offsets and returns what was copied and what was forwarded.
func run(t *testing.T, stream string, cuts ...int) (copied []string, forwarded string) {
	t.Helper()
	var out bytes.Buffer
	s := NewScanner(func(b []byte) { copied = append(copied, string(b)) })
	w := &Writer{W: &out, S: s}
	prev := 0
	for _, c := range append(cuts, len(stream)) {
		if c > len(stream) {
			c = len(stream)
		}
		if c < prev {
			continue
		}
		if _, err := w.Write([]byte(stream[prev:c])); err != nil {
			t.Fatal(err)
		}
		prev = c
	}
	return copied, out.String()
}

func eq(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestScannerTable(t *testing.T) {
	big := strings.Repeat("A", MaxSequence+10)
	for _, tc := range []struct {
		name   string
		stream string
		want   []string
	}{
		{"BEL terminator", "before" + seq("c", "hello", "\x07") + "after", []string{"hello"}},
		{"ST terminator", "x" + seq("c", "hello", "\x1b\\") + "y", []string{"hello"}},
		{"primary selection", seq("p", "primary", "\x07"), []string{"primary"}},
		{"several selections", seq("cp", "both", "\x07"), []string{"both"}},
		{"empty selection", seq("", "nosel", "\x07"), []string{"nosel"}},
		{"cut buffer digit", seq("0", "cut", "\x07"), []string{"cut"}},
		{"two in one stream", seq("c", "one", "\x07") + "mid" + seq("c", "two", "\x1b\\"), []string{"one", "two"}},
		{"multi-byte UTF-8", seq("c", "héllo wörld ✓ 日本語 🚀", "\x07"), []string{"héllo wörld ✓ 日本語 🚀"}},
		{"newlines and tabs kept", seq("c", "a\nb\tc\r\nd", "\x07"), []string{"a\nb\tc\r\nd"}},
		{"unpadded base64", "\x1b]52;c;aGk\x07", []string{"hi"}},
		{"read request is never acted on", "\x1b]52;c;?\x07", nil},
		{"read request with ST", "\x1b]52;c;?\x1b\\", nil},
		{"empty payload does not clear", "\x1b]52;c;\x07", nil},
		{"invalid base64 ignored", "\x1b]52;c;!!!notbase64!!!\x07", nil},
		{"bad selection ignored", "\x1b]52;zz;" + base64.StdEncoding.EncodeToString([]byte("x")) + "\x07", nil},
		{"other OSC untouched", "\x1b]0;title\x07\x1b]8;;http://x\x1b\\link\x1b]8;;\x1b\\", nil},
		{"OSC 520 is not 52", "\x1b]520;c;" + base64.StdEncoding.EncodeToString([]byte("x")) + "\x07", nil},
		{"CSI untouched", "\x1b[31mred\x1b[0m\x1b[?1049h", nil},
		{"truncated at the end", "abc\x1b]52;c;" + base64.StdEncoding.EncodeToString([]byte("lost")), nil},
		{"truncated then a real one", "\x1b]52;c;aGVsbG8" + seq("c", "real", "\x07"), []string{"real"}},
		{"cancelled by CAN", "\x1b]52;c;aGVsbG8\x18rest", nil},
		{"ESC inside payload restarts", "\x1b]52;c;aGVs\x1b[31m" + seq("c", "ok", "\x07"), []string{"ok"}},
		{"over the cap is not copied", "\x1b]52;c;" + big + "\x07" + seq("c", "after", "\x07"), []string{"after"}},
		{"binary garbage", "\x00\x01\x1b\x1b\x1b]\x1b]5\x1b]52\x1b]52;\x1b]52;c\xff\xfe\x07plain", nil},
		{"OSC 52 works after a closed DCS string", "\x1bPq#0;2;0;0;0\x1b\\" + seq("c", "after dcs", "\x07"), []string{"after dcs"}},
		{"OSC 52 works after the tmux wrapper closes", "\x1bPtmux;\x1b\x1b]52;c;" + base64.StdEncoding.EncodeToString([]byte("wrapped")) + "\x07\x1b\\" + seq("c", "plain", "\x07"), []string{"plain"}},
		{"CAN ends a string", "\x1bPtmux;\x18" + seq("c", "after can", "\x07"), []string{"after can"}},
		{"tmux passthrough is not unwrapped", "\x1bPtmux;\x1b\x1b]52;c;" + base64.StdEncoding.EncodeToString([]byte("wrapped")) + "\x07\x1b\\", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// whole, in one read
			got, fwd := run(t, tc.stream)
			if !eq(got, tc.want) {
				t.Fatalf("copied %q, want %q", got, tc.want)
			}
			if fwd != tc.stream {
				t.Fatalf("the stream was changed")
			}
			// one byte at a time
			var cuts []int
			for i := 1; i < len(tc.stream); i++ {
				cuts = append(cuts, i)
			}
			if len(tc.stream) < 5000 { // the over-the-cap case is only run whole and in a few cuts below
				got, fwd = run(t, tc.stream, cuts...)
				if !eq(got, tc.want) || fwd != tc.stream {
					t.Fatalf("byte-wise: copied %q, want %q, forwarded equal %v", got, tc.want, fwd == tc.stream)
				}
				// every possible single split
				for i := 0; i <= len(tc.stream); i++ {
					got, fwd = run(t, tc.stream, i)
					if !eq(got, tc.want) || fwd != tc.stream {
						t.Fatalf("split at %d: copied %q, want %q, forwarded equal %v", i, got, tc.want, fwd == tc.stream)
					}
				}
			} else {
				got, fwd = run(t, tc.stream, 3, 100, 70000, len(tc.stream)-2)
				if !eq(got, tc.want) || fwd != tc.stream {
					t.Fatalf("cut: copied %q, want %q", got, tc.want)
				}
			}
		})
	}
}

// the forwarded bytes are the input, whatever the input is
func TestForwardedBytesAreTheInput(t *testing.T) {
	var in bytes.Buffer
	for i := 0; i < 3000; i++ {
		in.WriteByte(byte(i * 31 % 256))
		if i%97 == 0 {
			in.WriteString(seq("c", "x", "\x07"))
		}
		if i%211 == 0 {
			in.WriteString("\x1b]52;c;")
		}
	}
	for _, chunk := range []int{1, 2, 3, 7, 64, 1000, 100000} {
		var out bytes.Buffer
		w := &Writer{W: &out, S: NewScanner(func([]byte) {})}
		b := in.Bytes()
		for len(b) > 0 {
			n := chunk
			if n > len(b) {
				n = len(b)
			}
			if _, err := w.Write(b[:n]); err != nil {
				t.Fatal(err)
			}
			b = b[n:]
		}
		if !bytes.Equal(out.Bytes(), in.Bytes()) {
			t.Fatalf("chunk %d: output differs from input", chunk)
		}
	}
}

func TestTextOverTheCapIsNotCopied(t *testing.T) {
	text := strings.Repeat("x", MaxText+1)
	got, fwd := run(t, seq("c", text, "\x07"))
	if len(got) != 0 {
		t.Fatalf("text over the cap was copied")
	}
	if !strings.HasSuffix(fwd, "\x07") {
		t.Fatal("not forwarded")
	}
	ok := strings.Repeat("y", MaxText)
	got, _ = run(t, seq("c", ok, "\x07"))
	if len(got) != 1 || len(got[0]) != MaxText {
		t.Fatalf("text at the cap was not copied (%d requests)", len(got))
	}
}

func TestWriterReportsWhatTheTargetTook(t *testing.T) {
	var copied []string
	s := NewScanner(func(b []byte) { copied = append(copied, string(b)) })
	w := &Writer{W: shortWriter{max: 5}, S: s}
	stream := []byte(seq("c", "hello", "\x07"))
	n, err := w.Write(stream)
	if err != nil || n != 5 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	if len(copied) != 0 {
		t.Fatal("the scanner saw bytes the target did not take")
	}
}

type shortWriter struct{ max int }

func (s shortWriter) Write(p []byte) (int, error) {
	if len(p) > s.max {
		return s.max, nil
	}
	return len(p), nil
}
