package config

import (
	"fmt"
	"strings"
	"time"
)

// DefaultInitTimeout and MaxInitTimeout bound one init step: a step that hangs must never hold `berth up` for ever.
const (
	DefaultInitTimeout = 10 * time.Minute
	MaxInitTimeout     = 2 * time.Hour
)

// InitEntry is one init step: a command (or a script from your laptop) run inside the lease, as the lease user, after the lease is ready and its files and
// folders are in place. A failing step is a warning unless Required. The text of Run is stored in your config in the cluster: never put a secret in it
// (read it from a delegated env variable instead).
type InitEntry struct {
	Name   string `json:"name,omitempty"`   // label in messages; default init[N]
	Run    string `json:"run,omitempty"`    // a command line for sh -c (POSIX sh: a lease image may have no bash)
	Script string `json:"script,omitempty"` // a file on your laptop (up to 256 KiB), sent to the lease when it starts and never stored in the cluster
	// Creates is a path in the lease (~ is its home; a relative path is relative to the home): when it exists the step is skipped. It makes a step
	// that sets something up once (an installer) cheap on a lease whose home persists.
	Creates  string   `json:"creates,omitempty"`
	Required bool     `json:"required,omitempty"` // a failure stops the start (the lease is kept so you can look)
	Timeout  *Scalar  `json:"timeout,omitempty"`  // 30s, 5m, 1h; default 10m, at most 2h
	Modes    []string `json:"modes,omitempty"`
	Tiers    []string `json:"tiers,omitempty"`
}

// InitApplies reports whether the step goes to a lease of this mode and tier.
func (e InitEntry) InitApplies(mode, tier string) bool { return Applies(e.Modes, e.Tiers, mode, tier) }

// TimeoutDuration is the step's time limit.
func (e InitEntry) TimeoutDuration() (time.Duration, error) {
	return ParseInitTimeout(e.Timeout.String())
}

// ParseInitTimeout reads "30", "30s", "5m" or "2h" as a step's time limit; empty is the default. Zero and more than two hours are refused.
func ParseInitTimeout(v string) (time.Duration, error) {
	if strings.TrimSpace(v) == "" {
		return DefaultInitTimeout, nil
	}
	secs, err := ParseSeconds(strings.TrimSpace(v))
	if err != nil {
		return 0, fmt.Errorf("timeout %q is not like 30s, 5m or 1h", v)
	}
	d := time.Duration(secs) * time.Second
	switch {
	case d <= 0:
		return 0, fmt.Errorf("timeout %q must be more than zero", v)
	case d > MaxInitTimeout:
		return 0, fmt.Errorf("timeout %q is over the longest allowed, %s", v, MaxInitTimeout)
	}
	return d, nil
}

// Check says what is wrong with the entry itself (not with the machine it runs on): exactly one of run and script, a usable timeout, a creates that is
// not empty. An entry that fails the check is skipped.
func (e InitEntry) Check() error {
	switch {
	case strings.TrimSpace(e.Run) == "" && strings.TrimSpace(e.Script) == "":
		return fmt.Errorf("it has neither run: nor script:")
	case strings.TrimSpace(e.Run) != "" && strings.TrimSpace(e.Script) != "":
		return fmt.Errorf("it has both run: and script: (use one)")
	}
	if _, err := e.TimeoutDuration(); err != nil {
		return err
	}
	if strings.ContainsAny(e.Creates, "\x00\n") {
		return fmt.Errorf("creates: is not a path")
	}
	return nil
}
