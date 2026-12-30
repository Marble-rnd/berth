// Package gitcode works out how a git repository on the laptop gets into a lease: the lease clones a base commit from GitHub (fast, datacenter to datacenter)
// and only the person's own work crosses the slow link. This package is the laptop side: read-only git commands that decide the base commit and list what
// differs from it. Nothing here talks to a lease.
package gitcode

import (
	"net/url"
	"regexp"
	"strings"
)

var (
	ghPath = regexp.MustCompile(`^/?([A-Za-z0-9][A-Za-z0-9._-]*)/([A-Za-z0-9._-]+?)(?:\.git)?/?$`)
	scpish = regexp.MustCompile(`^(?:[A-Za-z0-9._-]+@)?github\.com:(.+)$`)
)

// NormalizeGitHub turns the URL of a remote into https://github.com/OWNER/REPO.git and reports true when the remote is a repository on github.com. SSH,
// scp-style, git:// and https forms are accepted; credentials in the URL are dropped (the result never carries a user, password or token). Anything that is
// not github.com (GitHub Enterprise, gist.github.com, other hosts, local paths) reports false.
func NormalizeGitHub(raw string) (string, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", false
	}
	var p string
	if m := scpish.FindStringSubmatch(raw); m != nil && !strings.Contains(raw, "://") {
		p = m[1]
	} else {
		u, err := url.Parse(raw)
		if err != nil {
			return "", false
		}
		switch u.Scheme {
		case "https", "ssh", "git":
		default:
			return "", false
		}
		if !strings.EqualFold(u.Hostname(), "github.com") {
			return "", false
		}
		if u.Scheme == "ssh" && u.Port() != "" && u.Port() != "22" {
			return "", false
		}
		p = u.Path
	}
	m := ghPath.FindStringSubmatch(p)
	if m == nil {
		return "", false
	}
	owner, repo := m[1], m[2]
	if repo == "" || repo == "." || repo == ".." {
		return "", false
	}
	return "https://github.com/" + owner + "/" + repo + ".git", true
}
