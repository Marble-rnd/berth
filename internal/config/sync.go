package config

import (
	"fmt"
	"path"
	"strconv"
	"strings"
)

// LeaseHome is the home directory of the lease user. A sync destination is a place below it.
const LeaseHome = "/home/runner"

// DefaultSyncMax is the size cap of a sync entry that sets no max: a folder over it is skipped, not copied.
const DefaultSyncMax int64 = 100 << 20

// SyncEntry is a laptop folder (or one larger file) that is copied into a lease when it starts and again on `berth sync`.
// The copy goes through the Kubernetes API connection into the person's own lease; it is never stored in the cluster.
type SyncEntry struct {
	Src     string   `json:"src"`
	Dst     string   `json:"dst"`
	Exclude []string `json:"exclude,omitempty"`
	// Max is the size cap ("200MB", "1GB"); empty means DefaultSyncMax. A folder over it is skipped with a message that names its largest parts.
	Max string `json:"max,omitempty"`
	// Delete makes `berth sync` (with rsync) remove files in the lease that are no longer on the laptop. Off by default: berth never removes a file
	// a person made in the lease.
	Delete bool `json:"delete,omitempty"`
	// Gitignore sends only the files git would not ignore (tracked files and untracked ones that are not in .gitignore) when src is a git work tree:
	// node_modules, dist and the like stay home without a list of excludes. exclude: still applies. Ignored when src is not in a git repository.
	Gitignore bool     `json:"gitignore,omitempty"`
	Modes     []string `json:"modes,omitempty"`
	Tiers     []string `json:"tiers,omitempty"`
}

// MaxBytes is the entry's size cap in bytes.
func (e SyncEntry) MaxBytes() (int64, error) {
	if strings.TrimSpace(e.Max) == "" {
		return DefaultSyncMax, nil
	}
	return ParseSize(e.Max)
}

// ParseSize reads "200MB", "1.5GB", "512KB", "100MiB" or a plain number of bytes. KB, MB and GB are binary (1024), like du -m and the sizes berth prints.
func ParseSize(s string) (int64, error) {
	t := strings.ToUpper(strings.TrimSpace(s))
	t = strings.TrimSuffix(t, "B")
	t = strings.TrimSuffix(t, "I") // KiB, MiB, GiB
	mult := int64(1)
	if t != "" {
		switch t[len(t)-1] {
		case 'K':
			mult, t = 1<<10, t[:len(t)-1]
		case 'M':
			mult, t = 1<<20, t[:len(t)-1]
		case 'G':
			mult, t = 1<<30, t[:len(t)-1]
		}
	}
	f, err := strconv.ParseFloat(strings.TrimSpace(t), 64)
	if err != nil || f <= 0 {
		return 0, fmt.Errorf("size %q is not like 200MB, 1GB or 512KB", s)
	}
	return int64(f * float64(mult)), nil
}

// FormatSize prints a byte count the way messages do: MB, or KB/GB when that reads better.
func FormatSize(n int64) string {
	switch {
	case n >= 10<<30:
		return fmt.Sprintf("%.0f GB", float64(n)/(1<<30))
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.0f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.0f KB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d B", n)
}

// SyncDst checks a destination and returns it as the lease-side path berth uses: "~/rest". A destination is relative to the lease home, or absolute below
// /home/runner. The home itself, "..", and anything outside the home are refused.
func SyncDst(dst string) (string, error) {
	d := strings.TrimSpace(dst)
	if d == "" {
		return "", fmt.Errorf("dst is empty")
	}
	switch {
	case d == "~" || d == "." || d == "./" || d == LeaseHome || d == LeaseHome+"/":
		return "", fmt.Errorf("dst %q is the lease's home itself; name a folder below it", dst)
	case strings.HasPrefix(d, "~/"):
		d = strings.TrimPrefix(d, "~/")
	case strings.HasPrefix(d, LeaseHome+"/"):
		d = strings.TrimPrefix(d, LeaseHome+"/")
	case strings.HasPrefix(d, "/"), strings.HasPrefix(d, "~"):
		return "", fmt.Errorf("dst %q must be below the lease's home (%s): a relative path, ~/path, or %s/path", dst, LeaseHome, LeaseHome)
	}
	d = path.Clean(d)
	if d == "." || d == ".." || strings.HasPrefix(d, "../") {
		return "", fmt.Errorf("dst %q must stay below the lease's home", dst)
	}
	return "~/" + d, nil
}

// SyncApplies reports whether the entry goes to a lease of this mode and tier.
func (e SyncEntry) SyncApplies(mode, tier string) bool {
	return e.Src != "" && Applies(e.Modes, e.Tiers, mode, tier)
}

// SensitiveSyncSource says why a source folder deserves a warning, or "".
func SensitiveSyncSource(src string) string {
	for _, bad := range []string{".ssh", ".aws", ".kube", ".gnupg"} {
		if strings.HasPrefix(src, "~/"+bad) || strings.Contains(src, "/"+bad+"/") || strings.HasSuffix(src, "/"+bad) {
			switch bad {
			case ".aws", ".kube":
				return "AWS and kube access is delivered by berth itself (see berth info, kube.eks)"
			default:
				return "private keys in a lease are risky; prefer ssh-agent forwarding or deploy keys"
			}
		}
	}
	return ""
}
