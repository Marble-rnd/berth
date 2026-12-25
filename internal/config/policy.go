package config

import (
	"fmt"
	"sort"
	"strings"

	"sigs.k8s.io/yaml"
)

// Policy is the admin-owned limits per principal class and tier (ConfigMap berth-system/berth-policy).
// Precedence, most specific first: classes.C.tiers.T > classes.C > defaults.tiers.T > defaults.
type Policy struct {
	Defaults Scope            `json:"defaults,omitempty"`
	Classes  map[string]Scope `json:"classes,omitempty"`
	// Tiers defines the tiers: size, image and where the pod may run. Without it the built-in tiny, 4cores and 16cores apply, with no placement.
	// (Scope.Tiers, under defaults and classes, is something else: per-tier overrides of the timers and quota.)
	Tiers map[string]TierDef `json:"tiers,omitempty"`
	// Overlay, when present, makes a lease run the person's own image with berth's tools added at start (see docs/overlay.md). Without it a lease
	// needs an image with berth baked in (the older shape).
	Overlay *Overlay `json:"overlay,omitempty"`
	// TunPath is where on the node the /dev/net/tun device is mounted from. The default is /dev/net/tun. On a real node /dev is devtmpfs, which cannot
	// be idmapped, so a user-namespace pod cannot mount from it. The device has to sit on a filesystem that supports idmapped mounts and is not mounted
	// nodev (so not /run, and not /dev): the node's root disk, for example /var/lib/berth-dev/net/tun, made by the chart's tunDevice DaemonSet.
	TunPath string `json:"tun_path,omitempty"`
	// ImagePullSecrets names Secrets that lease pods use to pull their image from a private registry. Each lives in berth-system; the
	// provisioner copies it into every berth namespace, and the client adds it to the pod.
	ImagePullSecrets []string `json:"image_pull_secrets,omitempty"`
}

// DefaultTunPath is the host path of the tun device when the policy names none.
const DefaultTunPath = "/dev/net/tun"

// TunHostPath is the host path the lease mounts the tun device from.
func (p *Policy) TunHostPath() string {
	if p == nil || p.TunPath == "" {
		return DefaultTunPath
	}
	return p.TunPath
}

// Overlay names the berth-tools image and how its files reach the pod.
type Overlay struct {
	Image string `json:"image,omitempty"`
	Mode  string `json:"mode,omitempty"` // "volume" (default): a read-only image volume; "copy": copied into an emptyDir
}

const (
	OverlayVolume = "volume"
	OverlayCopy   = "copy"
)

// OverlayImage is the berth-tools image when the policy turns the overlay on, empty otherwise.
func (p *Policy) OverlayImage() string {
	if p == nil || p.Overlay == nil {
		return ""
	}
	return p.Overlay.Image
}

// OverlayMode is how the overlay reaches the pod: "volume" unless the policy says "copy".
func (p *Policy) OverlayMode() string {
	if p == nil || p.Overlay == nil || p.Overlay.Mode != OverlayCopy {
		return OverlayVolume
	}
	return OverlayCopy
}

// SudoAllowed says whether a lease of this class may ask for sudo. The class's own setting wins over defaults; the default is no.
func (p *Policy) SudoAllowed(class string) bool {
	if p == nil {
		return false
	}
	if c, ok := p.Classes[class]; ok && c.Sudo != "" {
		return c.Sudo == "allow"
	}
	return p.Defaults.Sudo == "allow"
}

// PullSecrets is the list of pull secret names, none when there is no policy.
func (p *Policy) PullSecrets() []string {
	if p == nil {
		return nil
	}
	return p.ImagePullSecrets
}

type Scope struct {
	Grace        *Scalar          `json:"grace,omitempty"`
	Idle         *Scalar          `json:"idle,omitempty"`
	TTL          *Scalar          `json:"ttl,omitempty"`
	MaxGrace     *Scalar          `json:"max_grace,omitempty"`
	MaxIdle      *Scalar          `json:"max_idle,omitempty"`
	MaxTTL       *Scalar          `json:"max_ttl,omitempty"`
	AllowedTiers []string         `json:"allowed_tiers,omitempty"`
	Quota        *Quota           `json:"quota,omitempty"`
	Tiers        map[string]Scope `json:"tiers,omitempty"`
	// Image is the lease image. Like the timers it is looked up from the most specific scope: classes.C.tiers.T, classes.C, defaults.tiers.T, defaults.
	Image string `json:"image,omitempty"`
	// Sudo (defaults and classes, not tiers): "allow" lets a lease of this class ask for sudo (`berth up --sudo`); anything else, and the default, is "deny".
	Sudo string `json:"sudo,omitempty"`
	// Groups (classes only): the identity-provider groups whose members are of this class.
	Groups []string `json:"groups,omitempty"`
}

type Quota struct {
	Pods    *Scalar `json:"pods,omitempty"`
	CPU     *Scalar `json:"cpu,omitempty"`
	Memory  *Scalar `json:"memory,omitempty"`
	Storage *Scalar `json:"storage,omitempty"`
}

// Limits are the resolved timers of one lease, in seconds.
type Limits struct {
	Grace, Idle, TTL          int
	MaxGrace, MaxIdle, MaxTTL int
}

// Ask is what the principal requested (seconds); nil means "the default".
type Ask struct{ Grace, Idle, TTL *int }

// Built-in values, used when there is no policy or the policy does not set a field.
var builtin = map[string][2]int{ // default, max
	"grace": {30, 600},
	"idle":  {300, 3600},
	"ttl":   {28800, 86400},
}

func ParsePolicy(raw []byte) (*Policy, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	p := &Policy{}
	if err := yaml.Unmarshal(raw, p); err != nil {
		return nil, fmt.Errorf("policy: %w", err)
	}
	return p, nil
}

func (p *Policy) scopes(class, tier string) []Scope {
	if p == nil {
		return nil
	}
	var out []Scope
	if c, ok := p.Classes[class]; ok {
		if t, ok := c.Tiers[tier]; ok {
			out = append(out, t)
		}
		out = append(out, c)
	}
	if t, ok := p.Defaults.Tiers[tier]; ok {
		out = append(out, t)
	}
	return append(out, p.Defaults)
}

// ImageFor is the lease image for a class and tier: the tier's own image first, since the tier is bound to it, then the most specific scope that
// names one. Empty when the policy names none.
func (p *Policy) ImageFor(class, tier string) string {
	if d, ok := p.Tier(tier); ok && d.Image != "" {
		return d.Image
	}
	for _, s := range p.scopes(class, tier) {
		if s.Image != "" {
			return s.Image
		}
	}
	return ""
}

// Images lists every image the policy names, once each, so an admission policy can allow exactly those.
func (p *Policy) Images() []string {
	if p == nil {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	add := func(s Scope) {
		if s.Image != "" && !seen[s.Image] {
			seen[s.Image] = true
			out = append(out, s.Image)
		}
		for _, t := range s.Tiers {
			if t.Image != "" && !seen[t.Image] {
				seen[t.Image] = true
				out = append(out, t.Image)
			}
		}
	}
	add(p.Defaults)
	for _, c := range p.Classes {
		add(c)
	}
	for _, t := range p.Tiers {
		if t.Image != "" && !seen[t.Image] {
			seen[t.Image] = true
			out = append(out, t.Image)
		}
	}
	sort.Strings(out)
	return out
}

func first(scopes []Scope, get func(Scope) *Scalar) (string, bool) {
	for _, s := range scopes {
		if v := get(s); v != nil && *v != "" {
			return string(*v), true
		}
	}
	return "", false
}

func seconds(scopes []Scope, get func(Scope) *Scalar, fallback int) (int, error) {
	v, ok := first(scopes, get)
	if !ok {
		return fallback, nil
	}
	return ParseSeconds(v)
}

// Resolve gives the timers for a class and tier. A request above the maximum is clamped, and a note says so.
func (p *Policy) Resolve(class, tier string, ask Ask) (Limits, []string, error) {
	sc := p.scopes(class, tier)
	var l Limits
	var notes []string
	type field struct {
		name     string
		def, max func(Scope) *Scalar
		ask      *int
		out, mx  *int
	}
	fields := []field{
		{"grace", func(s Scope) *Scalar { return s.Grace }, func(s Scope) *Scalar { return s.MaxGrace }, ask.Grace, &l.Grace, &l.MaxGrace},
		{"idle", func(s Scope) *Scalar { return s.Idle }, func(s Scope) *Scalar { return s.MaxIdle }, ask.Idle, &l.Idle, &l.MaxIdle},
		{"ttl", func(s Scope) *Scalar { return s.TTL }, func(s Scope) *Scalar { return s.MaxTTL }, ask.TTL, &l.TTL, &l.MaxTTL},
	}
	for _, f := range fields {
		def, err := seconds(sc, f.def, builtin[f.name][0])
		if err != nil {
			return l, nil, fmt.Errorf("policy %s: %w", f.name, err)
		}
		max, err := seconds(sc, f.max, builtin[f.name][1])
		if err != nil {
			return l, nil, fmt.Errorf("policy max_%s: %w", f.name, err)
		}
		val := def
		if f.ask != nil {
			val = *f.ask
			if val > max {
				notes = append(notes, fmt.Sprintf("limit: %s=%s is above the max %s for %s/%s; using %s",
					f.name, FormatSeconds(val), FormatSeconds(max), class, tier, FormatSeconds(max)))
				val = max
			}
		}
		if val > max {
			val = max
		}
		*f.out, *f.mx = val, max
	}
	return l, notes, nil
}

// AllowedTier: a class may be limited to some tiers (classes.C.allowed_tiers, else defaults.allowed_tiers). No list means all.
func (p *Policy) AllowedTier(class, tier string) bool {
	if p == nil {
		return true
	}
	list := p.Defaults.AllowedTiers
	if c, ok := p.Classes[class]; ok && len(c.AllowedTiers) > 0 {
		list = c.AllowedTiers
	}
	return len(list) == 0 || contains(list, tier)
}

// QuotaValues for a principal's namespace; a field the policy leaves out takes the given default.
type QuotaValues struct{ Pods, CPU, Memory, Storage string }

func (p *Policy) QuotaFor(class string, def QuotaValues) QuotaValues {
	out := def
	if p == nil {
		return out
	}
	pick := func(get func(*Quota) *Scalar, dst *string) {
		if c, ok := p.Classes[class]; ok && c.Quota != nil {
			if v := get(c.Quota); v != nil && *v != "" {
				*dst = string(*v)
				return
			}
		}
		if p.Defaults.Quota != nil {
			if v := get(p.Defaults.Quota); v != nil && *v != "" {
				*dst = string(*v)
			}
		}
	}
	pick(func(q *Quota) *Scalar { return q.Pods }, &out.Pods)
	pick(func(q *Quota) *Scalar { return q.CPU }, &out.CPU)
	pick(func(q *Quota) *Scalar { return q.Memory }, &out.Memory)
	pick(func(q *Quota) *Scalar { return q.Storage }, &out.Storage)
	return out
}

// ClassFor picks a class from the groups the cluster says the caller belongs to. It returns "" when no class lists any of them, and an error
// when two or more do: the admin must say which wins, by not listing a group in two classes.
func (p *Policy) ClassFor(groups []string) (string, error) {
	if p == nil {
		return "", nil
	}
	var hit []string
	for name, c := range p.Classes {
		for _, g := range c.Groups {
			if contains(groups, g) {
				hit = append(hit, name)
				break
			}
		}
	}
	sort.Strings(hit)
	switch len(hit) {
	case 0:
		return "", nil
	case 1:
		return hit[0], nil
	}
	return "", fmt.Errorf("your groups match several classes (%s); an admin must list each group under one class only", strings.Join(hit, ", "))
}
