package config

import (
	"fmt"
	"regexp"
	"strings"
)

// DefaultClaudeMax is the size cap of the Claude config pack (settings, skills, plugins...) when `claude: {max:}` is not set.
const DefaultClaudeMax int64 = 300 << 20

// ClaudeConfig is the `claude:` section: what `berth up --claude` brings to a lease. See docs/claude.md.
type ClaudeConfig struct {
	// Credentials says whether ~/.claude/.credentials.json is copied (a plain writable file, mode 0600). Default true. With a CLAUDE_CODE_OAUTH_TOKEN
	// delegated through env: the token is used and no file is copied.
	Credentials *bool `json:"credentials,omitempty"`
	// Config lists the names under ~/.claude that make up the config pack (globs allowed); empty is the default list (claude.DefaultConfigNames).
	Config []string `json:"config,omitempty"`
	// Max caps the config pack ("300MB"); over it the pack is skipped with a message that names its largest parts.
	Max string `json:"max,omitempty"`
	// Sessions says which of the folder's sessions go along with --claude: recent (default: the newest ones that fit under SessionsMax), all (everything,
	// whatever the size) or none.
	Sessions string `json:"sessions,omitempty"`
	// SessionsMax caps the sessions sent in recent mode ("150MB"): transcripts are big, so it is smaller than Max.
	SessionsMax string `json:"sessions_max,omitempty"`
	// Code says how the project's code reaches the lease: auto (default: git when the folder is a GitHub repository the lease can clone, else a copy), git (like
	// auto, and it says why when it cannot) or copy (always copy the files).
	Code string `json:"code,omitempty"`
	// GitDepth, when above zero, makes the lease's clone shallow (git clone --depth N) instead of a partial clone with the full history and the blobs fetched on
	// demand.
	GitDepth int `json:"git_depth,omitempty"`
	// CodePaths limits the git engine to part of a big repository: only these folders and files are checked out in the lease (git sparse-checkout) and only your
	// changes inside them are sent. Paths are relative to the repository's top level, slash separated; a folder needs no trailing slash.
	CodePaths []string `json:"code_paths,omitempty"`
	// Version is the Claude Code version installed in the lease: auto (default: the version of the claude on your laptop), latest, or X.Y.Z.
	Version string `json:"version,omitempty"`
}

// UseCredentials is Credentials with its default.
func (c ClaudeConfig) UseCredentials() bool { return c.Credentials == nil || *c.Credentials }

// MaxBytes is the pack's size cap in bytes.
func (c ClaudeConfig) MaxBytes() (int64, error) {
	if strings.TrimSpace(c.Max) == "" {
		return DefaultClaudeMax, nil
	}
	return ParseSize(c.Max)
}

// DefaultSessionsMax is the cap of the sessions copied in recent mode when `claude: {sessions_max:}` is not set.
const DefaultSessionsMax int64 = 150 << 20

// SessionModes are the values of `claude: {sessions:}` and --claude-sessions.
var SessionModes = []string{"recent", "all", "none"}

// SessionsSpec is the sessions mode with its default (recent); an unknown value is an error.
func SessionsSpec(v string) (string, error) {
	v = strings.ToLower(strings.TrimSpace(v))
	if v == "" {
		return "recent", nil
	}
	for _, m := range SessionModes {
		if v == m {
			return v, nil
		}
	}
	return "recent", fmt.Errorf("sessions %q is not recent, all or none", v)
}

// SessionsMaxBytes is the cap for recent mode in bytes.
func (c ClaudeConfig) SessionsMaxBytes() (int64, error) {
	if strings.TrimSpace(c.SessionsMax) == "" {
		return DefaultSessionsMax, nil
	}
	return ParseSize(c.SessionsMax)
}

// CheckCodePath reports why a code_paths entry cannot be used ("" when it can): it must be a relative path inside the repository.
func CheckCodePath(p string) string {
	switch {
	case strings.TrimSpace(p) == "":
		return "is empty"
	case strings.HasPrefix(p, "/") || strings.HasPrefix(p, "~"):
		return "must be relative to the repository's top level"
	case strings.ContainsAny(p, "\x00\n\\*?[]!#"):
		return "has a character that is special in a pattern (use a plain path)"
	}
	for _, seg := range strings.Split(strings.Trim(p, "/"), "/") {
		if seg == ".." || seg == "." || seg == "" {
			return "must not contain . or .. or empty parts"
		}
	}
	if strings.Trim(p, "/") == ".git" || strings.HasPrefix(strings.Trim(p, "/"), ".git/") {
		return "must not name .git"
	}
	return ""
}

// CodeModes are the values of `claude: {code:}` and --claude-code.
var CodeModes = []string{"auto", "git", "copy"}

// CodeEngine is the code mode with its default (auto); an unknown value is an error (auto is returned with it).
func CodeEngine(v string) (string, error) {
	v = strings.ToLower(strings.TrimSpace(v))
	if v == "" {
		return "auto", nil
	}
	for _, m := range CodeModes {
		if v == m {
			return v, nil
		}
	}
	return "auto", fmt.Errorf("code %q is not auto, git or copy", v)
}

var claudeVersion = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+(-[A-Za-z0-9._-]+)?$`)

// ValidClaudeVersion reports whether s is a version the installer accepts: stable, latest, or X.Y.Z (with an optional suffix).
func ValidClaudeVersion(s string) bool {
	return s == "stable" || s == "latest" || claudeVersion.MatchString(s)
}

// VersionSpec returns the version to install: "" for auto (the caller asks the laptop's claude), else a validated string.
func (c ClaudeConfig) VersionSpec() (string, error) {
	v := strings.TrimSpace(c.Version)
	if v == "" || v == "auto" {
		return "", nil
	}
	if !ValidClaudeVersion(v) {
		return "", fmt.Errorf("version %q is not auto, latest, stable or like 2.1.358", c.Version)
	}
	return v, nil
}

// ClaudeModes are the values of --claude: "full" (config, login, code and sessions) and "config" (install, config and login only: for an agent).
var ClaudeModes = []string{"full", "config"}
