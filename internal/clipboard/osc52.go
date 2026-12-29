// Package clipboard puts text a lease copies (with the OSC 52 escape sequence) on the local clipboard.
//
// A program in a lease (Claude Code, vim, tmux) copies with ESC ] 52 ; SELECTION ; BASE64 (BEL | ESC \). That works only if the terminal acts on the
// sequence: terminals built on VTE (GNOME Terminal, ddterm) do not, and iTerm2 asks first. berth sees the same bytes on their way to the terminal,
// so it can do the copy itself with a native tool. Nothing here changes the stream: every byte is forwarded at once and in order, the scanner only
// watches a copy of it.
package clipboard

import (
	"encoding/base64"
	"io"
	"strings"
)

const (
	esc = 0x1b
	bel = 0x07
	can = 0x18
	sub = 0x1a

	// MaxSequence is the longest payload (the base64 text) the scanner collects; a longer sequence is let through and not copied.
	MaxSequence = 1 << 20
	// MaxText is the most decoded text that is put on the clipboard.
	MaxText = 512 << 10
)

type state int

const (
	sNormal  state = iota
	sEsc           // after ESC
	sOSC           // after ESC ], reading the command number
	sSel           // in OSC 52, reading the selection up to ;
	sData          // in OSC 52, reading the payload
	sDataEsc       // ESC inside the payload: ST (ESC \) ends it
	sSkip          // inside another OSC, or an OSC 52 that is not used: until its end
	sSkipEsc       // ESC inside a skipped OSC
	sStr           // inside a DCS, APC, PM or SOS string (tmux's passthrough is one): not looked into, until ST
	sStrEsc        // ESC inside such a string: ESC \ ends it, ESC ESC is an escaped ESC
)

// Scanner finds OSC 52 write requests in a byte stream, however the stream is cut into reads.
type Scanner struct {
	// OnCopy gets the decoded text of every usable request. It runs in the goroutine that feeds the scanner: it must not block.
	OnCopy func(text []byte)

	st        state
	num, sel  []byte
	data      []byte
	maxSeq    int
	maxText   int
	requested int // requests seen, usable or not (tests)
}

// NewScanner returns a scanner with the default caps.
func NewScanner(onCopy func([]byte)) *Scanner {
	return &Scanner{OnCopy: onCopy, maxSeq: MaxSequence, maxText: MaxText}
}

// Feed looks at the next bytes of the stream.
func (s *Scanner) Feed(p []byte) {
	for i := 0; i < len(p); i++ {
		c := p[i]
		switch s.st {
		case sNormal:
			// skip to the next ESC quickly: almost all output has none
			j := indexByte(p[i:], esc)
			if j < 0 {
				return
			}
			i += j
			s.st = sEsc
		case sEsc:
			switch c {
			case ']':
				s.st = sOSC
				s.num = s.num[:0]
			case esc:
				// ESC ESC: the second one may start a sequence
			case 'P', '_', '^', 'X':
				s.st = sStr // DCS, APC, PM, SOS: the whole string is somebody else's (tmux passthrough wraps an inner OSC 52 in one); never unwrapped
			default:
				s.st = sNormal
			}
		case sOSC:
			switch {
			case c >= '0' && c <= '9':
				if len(s.num) >= 3 {
					s.st = sSkip
				} else {
					s.num = append(s.num, c)
				}
			case c == ';':
				if string(s.num) == "52" {
					s.st = sSel
					s.sel = s.sel[:0]
				} else {
					s.st = sSkip
				}
			case c == bel, c == can, c == sub:
				s.st = sNormal
			case c == esc:
				s.st = sSkipEsc
			default:
				s.st = sSkip
			}
		case sSel:
			switch {
			case c == ';':
				s.st = sData
				s.data = s.data[:0]
			case isSelection(c) && len(s.sel) < 8:
				s.sel = append(s.sel, c)
			case c == bel, c == can, c == sub:
				s.st = sNormal
			case c == esc:
				s.st = sSkipEsc
			default:
				s.st = sSkip
			}
		case sData:
			switch c {
			case bel:
				s.finish()
			case esc:
				s.st = sDataEsc
			case can, sub:
				s.st = sNormal
				s.data = s.data[:0]
			default:
				if len(s.data) >= s.maxSeq {
					s.data = s.data[:0]
					s.st = sSkip // too long: let it through, copy nothing
				} else {
					s.data = append(s.data, c)
				}
			}
		case sDataEsc:
			if c == '\\' {
				s.finish()
			} else {
				// ESC that does not end the payload: the request is broken; this byte starts over
				s.data = s.data[:0]
				s.st = sEsc
				i--
			}
		case sSkip:
			switch c {
			case bel, can, sub:
				s.st = sNormal
			case esc:
				s.st = sSkipEsc
			}
		case sSkipEsc:
			if c == '\\' {
				s.st = sNormal
			} else {
				s.st = sEsc
				i--
			}
		case sStr:
			switch c {
			case esc:
				s.st = sStrEsc
			case can, sub:
				s.st = sNormal
			}
		case sStrEsc:
			switch c {
			case '\\':
				s.st = sNormal
			case esc: // an escaped ESC inside the string
				s.st = sStr
			default:
				s.st = sStr
			}
		}
	}
}

func indexByte(p []byte, b byte) int {
	for i, c := range p {
		if c == b {
			return i
		}
	}
	return -1
}

func isSelection(c byte) bool { return strings.IndexByte("cpqs01234567", c) >= 0 }

// finish ends a request. A read request ("?") is never answered: berth only writes, and leaves a read to the terminal. Empty or broken payloads are
// ignored; they never clear the clipboard.
func (s *Scanner) finish() {
	s.st = sNormal
	s.requested++
	payload := s.data
	s.data = s.data[:0]
	if len(payload) == 0 || (len(payload) == 1 && payload[0] == '?') {
		return
	}
	if len(payload)/4*3 > s.maxText+3 {
		return
	}
	text, err := base64.StdEncoding.DecodeString(string(payload))
	if err != nil {
		text, err = base64.RawStdEncoding.DecodeString(strings.TrimRight(string(payload), "="))
		if err != nil {
			return
		}
	}
	if len(text) == 0 || len(text) > s.maxText {
		return
	}
	if s.OnCopy != nil {
		s.OnCopy(text)
	}
}

// Writer forwards everything to W unchanged and at once, and shows a copy of it to the scanner.
type Writer struct {
	W io.Writer
	S *Scanner
}

func (w *Writer) Write(p []byte) (int, error) {
	n, err := w.W.Write(p)
	w.S.Feed(p[:n])
	return n, err
}
