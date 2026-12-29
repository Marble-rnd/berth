package claude

import (
	"encoding/json"
	"fmt"
	"path/filepath"
)

// MarkerFile is where a lease started with --claude records what it is, relative to the lease's home. It holds paths and modes, nothing secret.
const MarkerFile = ".berth-claude.json"

// Marker says which laptop folder a lease's Claude project belongs to, so the sessions made in the lease can be brought back to the right place even when
// `berth exec` runs in another folder or the lease was started on another day.
type Marker struct {
	Version  int    `json:"version"`
	Mode     string `json:"mode"`     // "full" or "config"
	LocalDir string `json:"localDir"` // the folder on the laptop
	LeaseDir string `json:"leaseDir"` // the project folder in the lease
	LocalKey string `json:"localKey"`
	LeaseKey string `json:"leaseKey"`
	Pullback bool   `json:"pullback"` // sessions are brought back when the last shell closes
}

// NewMarker builds the marker for a project folder and the folder it has in the lease.
func NewMarker(mode, localDir, leaseDir string, pullback bool) Marker {
	return Marker{Version: 1, Mode: mode, LocalDir: localDir, LeaseDir: leaseDir, LocalKey: ProjectKey(localDir), LeaseKey: ProjectKey(leaseDir), Pullback: pullback}
}

func (m Marker) JSON() []byte {
	b, _ := json.MarshalIndent(m, "", "  ")
	return append(b, '\n')
}

func ParseMarker(b []byte) (Marker, error) {
	var m Marker
	if err := json.Unmarshal(b, &m); err != nil {
		return m, fmt.Errorf("%s: %w", MarkerFile, err)
	}
	if m.Version != 1 || m.LocalDir == "" || m.LeaseKey == "" || filepath.Base(m.LeaseKey) != m.LeaseKey || filepath.Base(m.LocalKey) != m.LocalKey {
		return m, fmt.Errorf("%s: not a berth marker this client understands", MarkerFile)
	}
	return m, nil
}
