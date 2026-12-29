package claude

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// State is what this machine remembers about a --claude lease, and the only source of where its sessions are brought back to. It is written when the lease
// is started and kept on the laptop (under the user's cache folder), never in the lease: the lease runs code that is not trusted, so nothing it says may
// decide a place on this machine.
type State struct {
	Version   int    `json:"version"`
	Namespace string `json:"namespace"`
	Lease     string `json:"lease"`
	PodUID    string `json:"podUID"`
	Mode      string `json:"mode"`     // "full" or "config"
	LocalDir  string `json:"localDir"` // the project folder on this machine (absolute, clean)
	LeaseDir  string `json:"leaseDir"` // its place in the lease
	Pullback  bool   `json:"pullback"`
	// ClaudeHome is the ~/.claude (CLAUDE_CONFIG_DIR) the lease was set up from; sessions come back into its projects folder.
	ClaudeHome string `json:"claudeHome"`
}

// statePath is the file for one pod: namespace, lease name and pod UID, so a new lease that reuses a name never reads an old lease's state. The names are
// checked first: nothing but a lease name, a berth namespace and a uid ever goes into a file name.
func statePath(dir, ns, lease, uid string) (string, error) {
	if !strings.HasPrefix(ns, "berth-") || !ValidLeaseName(strings.TrimPrefix(ns, "berth-")) {
		return "", fmt.Errorf("namespace %q is not a name berth makes", ns)
	}
	if !ValidLeaseName(lease) {
		return "", fmt.Errorf("lease name %q is not a lease name", lease)
	}
	if !uuidRe.MatchString(uid) {
		return "", fmt.Errorf("pod uid %q is not a uid", uid)
	}
	return filepath.Join(dir, ns+"__"+lease+"__"+uid+".json"), nil
}

func (s State) check() error {
	switch {
	case s.Version != 1:
		return fmt.Errorf("version %d is not understood", s.Version)
	case s.Mode != "full" && s.Mode != "config":
		return fmt.Errorf("mode %q is not full or config", s.Mode)
	case !filepath.IsAbs(s.LocalDir) && s.Mode == "full", filepath.Clean(s.LocalDir) != s.LocalDir && s.Mode == "full":
		return fmt.Errorf("local folder %q is not an absolute, clean path", s.LocalDir)
	case !filepath.IsAbs(s.ClaudeHome) || filepath.Clean(s.ClaudeHome) != s.ClaudeHome:
		return fmt.Errorf("claude home %q is not an absolute, clean path", s.ClaudeHome)
	}
	return nil
}

// WriteState records a lease's state under dir, atomically and readable by this user only. Records of leases from more than a month ago are removed.
func WriteState(dir string, s State) error {
	p, err := statePath(dir, s.Namespace, s.Lease, s.PodUID)
	if err != nil {
		return err
	}
	if err := s.check(); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	rnd := make([]byte, 6)
	if _, err := rand.Read(rnd); err != nil {
		return err
	}
	tmp := filepath.Join(dir, ".state-"+hex.EncodeToString(rnd))
	if err := os.WriteFile(tmp, append(b, '\n'), 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, p); err != nil {
		os.Remove(tmp)
		return err
	}
	pruneState(dir, 30*24*time.Hour)
	return nil
}

func pruneState(dir string, age time.Duration) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range ents {
		if info, err := e.Info(); err == nil && info.Mode().IsRegular() && strings.HasSuffix(e.Name(), ".json") && time.Since(info.ModTime()) > age {
			os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}

// ReadState reads the state of one pod. ok is false when this machine has none (the lease was started somewhere else, or before berth kept it). A file
// whose contents do not match the pod it is named for is an error.
func ReadState(dir, ns, lease, uid string) (s State, ok bool, err error) {
	p, err := statePath(dir, ns, lease, uid)
	if err != nil {
		return s, false, err
	}
	b, err := os.ReadFile(p)
	if os.IsNotExist(err) {
		return s, false, nil
	}
	if err != nil {
		return s, false, err
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return s, false, fmt.Errorf("%s: %w", p, err)
	}
	if s.Namespace != ns || s.Lease != lease || s.PodUID != uid {
		return s, false, fmt.Errorf("%s does not belong to this lease", p)
	}
	if err := s.check(); err != nil {
		return s, false, fmt.Errorf("%s: %w", p, err)
	}
	return s, true, nil
}

// RemoveState deletes a lease's record, quietly.
func RemoveState(dir, ns, lease, uid string) {
	if p, err := statePath(dir, ns, lease, uid); err == nil {
		os.Remove(p)
	}
}
