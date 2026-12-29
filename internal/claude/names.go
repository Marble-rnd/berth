package claude

import (
	"path"
	"regexp"
	"strings"
)

// What a lease may send back. A lease runs code nobody here has read, so what it returns is checked against the shapes Claude Code really writes, found by
// looking at real project folders: <uuid>.jsonl transcripts at the top, a <uuid>/ folder per session (subagents, tool results), memory/, and nothing else.
// A file is brought back only when its whole path fits.
var (
	uuidRe       = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	transcriptRe = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}\.jsonl$`)
	// every folder and file name below a session folder or memory/: letters, digits, dot, underscore, dash and space
	componentRe = regexp.MustCompile(`^[A-Za-z0-9._ -]{1,200}$`)
	keyRe       = regexp.MustCompile(`^-[A-Za-z0-9-]*$`)
	leaseNameRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
)

// maxDepth is how deep below the project folder a returned file may be.
const maxDepth = 8

// ValidSessionPath says whether a path (relative to a project's session folder, slash separated) is one that may be brought back from a lease.
func ValidSessionPath(rel string) bool {
	if rel == "" || strings.HasPrefix(rel, "/") || strings.ContainsAny(rel, "\x00\n\r\\") || path.Clean(rel) != rel {
		return false
	}
	parts := strings.Split(rel, "/")
	if len(parts) > maxDepth {
		return false
	}
	if len(parts) == 1 {
		return transcriptRe.MatchString(parts[0])
	}
	if parts[0] != "memory" && !uuidRe.MatchString(parts[0]) {
		return false
	}
	for _, p := range parts[1:] {
		if p == "." || p == ".." || !componentRe.MatchString(p) {
			return false
		}
	}
	return true
}

// ValidKey says whether s is a project key (what ProjectKey makes): a dash, then letters, digits and dashes. It cannot be ".." or hold a slash.
func ValidKey(s string) bool { return keyRe.MatchString(s) && len(s) <= 400 }

// ValidLeaseName says whether s is a lease name (a DNS label), the only form that goes into a file name berth makes.
func ValidLeaseName(s string) bool { return leaseNameRe.MatchString(s) }
