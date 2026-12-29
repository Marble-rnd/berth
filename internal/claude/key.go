// Package claude is what berth needs to know about Claude Code's files to bring a session to a lease and back: where the sessions of a folder live, how
// the laptop's paths are rewritten for the lease, what a lease gets of ~/.claude and ~/.claude.json, and how transcripts that come back are merged.
// It does no network and starts no process; the lease package drives it.
package claude

import (
	"path/filepath"
	"strings"
)

// ProjectKey is the name of the folder under ~/.claude/projects that holds the sessions of a working directory: the absolute path with every character that
// is not an ASCII letter or digit replaced by "-". Claude Code does this per UTF-16 unit, so a character outside the Basic Multilingual Plane (an emoji)
// becomes two dashes. /home/vladsp/work/flare/kubeman is -home-vladsp-work-flare-kubeman.
func ProjectKey(dir string) string {
	d := filepath.Clean(dir)
	var b strings.Builder
	for _, r := range d {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			b.WriteRune(r)
		case r >= 0x10000:
			b.WriteString("--")
		default:
			b.WriteByte('-')
		}
	}
	return b.String()
}
