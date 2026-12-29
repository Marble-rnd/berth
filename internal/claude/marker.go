package claude

import (
	"encoding/json"
	"fmt"
	"path"
	"strings"
)

// MarkerFile is where a lease started with --claude records what it is, relative to the lease's home. It holds paths and modes, nothing secret.
//
// It lives in the lease, which runs code that is not trusted, so it is a hint and nothing more: it tells `berth claude` which folder of the lease to open
// claude in, and its mtime marks when the lease started. It never decides anything on the laptop: where sessions come back to is in State, kept on the
// laptop.
const MarkerFile = ".berth-claude.json"

// Marker says which folder of the lease is the Claude project.
type Marker struct {
	Version  int    `json:"version"`
	Mode     string `json:"mode"`     // "full" or "config"
	LocalDir string `json:"localDir"` // the folder on the laptop (informational)
	LeaseDir string `json:"leaseDir"` // the project folder in the lease
	LocalKey string `json:"localKey"`
	LeaseKey string `json:"leaseKey"`
	Pullback bool   `json:"pullback"`
}

// NewMarker builds the marker for a project folder and the folder it has in the lease.
func NewMarker(mode, localDir, leaseDir string, pullback bool) Marker {
	return Marker{Version: 1, Mode: mode, LocalDir: localDir, LeaseDir: leaseDir, LocalKey: ProjectKey(localDir), LeaseKey: ProjectKey(leaseDir), Pullback: pullback}
}

func (m Marker) JSON() []byte {
	b, _ := json.MarshalIndent(m, "", "  ")
	return append(b, '\n')
}

// ParseMarker reads a marker that came out of a lease, strictly: the keys must have the alphabet of a project key, equal the key of the folder next to them
// (recomputed here), and the lease folder must be an absolute clean path below leaseHome. Anything else is refused.
func ParseMarker(b []byte, leaseHome string) (Marker, error) {
	var m Marker
	if err := json.Unmarshal(b, &m); err != nil {
		return m, fmt.Errorf("%s: %w", MarkerFile, err)
	}
	bad := func(why string) (Marker, error) {
		return Marker{}, fmt.Errorf("%s: %s: not a berth marker this client trusts", MarkerFile, why)
	}
	switch {
	case m.Version != 1:
		return bad("version")
	case m.Mode != "full" && m.Mode != "config":
		return bad("mode")
	case !ValidKey(m.LocalKey) || !ValidKey(m.LeaseKey):
		return bad("key")
	case strings.ContainsAny(m.LeaseDir+m.LocalDir, "\x00\n\r"):
		return bad("path")
	case m.Mode == "full" && (!path.IsAbs(m.LeaseDir) || path.Clean(m.LeaseDir) != m.LeaseDir || !strings.HasPrefix(m.LeaseDir, strings.TrimRight(leaseHome, "/")+"/")):
		return bad("lease folder")
	case m.Mode == "full" && (m.LeaseKey != ProjectKey(m.LeaseDir) || m.LocalKey != ProjectKey(m.LocalDir)):
		return bad("key does not match its folder")
	}
	return m, nil
}
