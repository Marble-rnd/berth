package config

import (
	"fmt"

	"sigs.k8s.io/yaml"
)

// The tiers, modes and sources a delegation config may name.
var (
	Modes = []string{"ephemeral", "home"}
)

// Delegation is what a principal's leases receive: credentials, environment variables, files. Stored in the ConfigMap berth-delegation.
type Delegation struct {
	AWS   AWS         `json:"aws,omitempty"`
	Kube  Kube        `json:"kube,omitempty"`
	Env   []EnvEntry  `json:"env,omitempty"`
	Files []FileEntry `json:"files,omitempty"`
	// Sync lists laptop folders copied into the lease when it starts (and again by `berth sync`). Files is for single small files.
	Sync []SyncEntry `json:"sync,omitempty"`
	// Init lists commands and scripts run inside the lease when it is ready, after the folders are in place (see InitEntry).
	Init []InitEntry `json:"init,omitempty"`
	// Claude says what `berth up --claude` brings to a lease: login, config pack, version (see ClaudeConfig).
	Claude ClaudeConfig `json:"claude,omitempty"`
	Lease  LeaseAsk     `json:"lease,omitempty"`
	// Shell is the login shell `berth exec LEASE` opens, by name (bash, zsh, sh). Empty: bash when the lease has it, else sh. See ResolveShell.
	Shell string `json:"shell,omitempty"`
	// Clipboard is auto (default) or off: whether text a lease copies with OSC 52 is also put on your clipboard by berth. See ResolveClipboard.
	Clipboard ClipboardSetting `json:"clipboard,omitempty"`
}

type AWS struct {
	Source string   `json:"source,omitempty"` // "none" turns AWS delivery off
	Region string   `json:"region,omitempty"`
	Tiers  []string `json:"tiers,omitempty"`
}

type Kube struct {
	EKS []EKS `json:"eks,omitempty"`
}

type EKS struct {
	Name   string `json:"name"`
	Region string `json:"region,omitempty"`
}

// EnvEntry: the Name is an allow-list entry. The value comes from the shell (From auto|shell) or a stored secret (From auto|secret).
type EnvEntry struct {
	Name  string   `json:"name"`
	Modes []string `json:"modes,omitempty"`
	Tiers []string `json:"tiers,omitempty"`
	From  string   `json:"from,omitempty"`
}

// FileEntry: a laptop file delivered read-only to /run/berth/files, optionally pointed at by an env var and linked into the home.
type FileEntry struct {
	Src   string   `json:"src"`
	Name  string   `json:"name,omitempty"`
	Env   string   `json:"env,omitempty"`
	Link  string   `json:"link,omitempty"`
	Modes []string `json:"modes,omitempty"`
	Tiers []string `json:"tiers,omitempty"`
}

// LeaseAsk: a principal may ask for less than the policy maximum, never more.
type LeaseAsk struct {
	Grace *Scalar `json:"grace,omitempty"`
	Idle  *Scalar `json:"idle,omitempty"`
	TTL   *Scalar `json:"ttl,omitempty"`
}

func ParseDelegation(raw []byte) (*Delegation, error) {
	d := &Delegation{}
	if len(raw) == 0 {
		return d, nil
	}
	if err := yaml.Unmarshal(raw, d); err != nil {
		return nil, fmt.Errorf("delegation config: %w", err)
	}
	return d, nil
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

// Applies reports whether an entry with these filters is delivered to a lease of this tier and mode. Empty filters mean everything.
func Applies(modes, tiers []string, mode, tier string) bool {
	if len(modes) > 0 && !contains(modes, mode) {
		return false
	}
	if len(tiers) > 0 && !contains(tiers, tier) {
		return false
	}
	return true
}

// AWSApplies: AWS credentials go to the tiers the config lists (all by default) unless the source is "none".
func (d *Delegation) AWSApplies(tier string) bool {
	if d.AWS.Source == "none" {
		return false
	}
	return len(d.AWS.Tiers) == 0 || contains(d.AWS.Tiers, tier)
}
