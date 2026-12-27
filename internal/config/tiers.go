package config

import (
	"fmt"
	"regexp"
	"sort"

	"k8s.io/apimachinery/pkg/api/resource"
)

// TierDef is one tier of the policy: size and placement. A tier names its size (the container limits) and where the pod may run (node_selector and
// tolerations, which also decide the platform), so a person cannot put a lease on nodes it was not made for. A tier has no image: images are a
// separate object (see ImageDef), each listing the tiers it is vetted for.
type TierDef struct {
	CPU          Scalar            `json:"cpu,omitempty"`    // a number or a quantity: 1, "3500m"
	Memory       Scalar            `json:"memory,omitempty"` // a quantity: 6Gi
	NodeSelector map[string]string `json:"node_selector,omitempty"`
	Tolerations  []Toleration      `json:"tolerations,omitempty"`
}

// Toleration is a Kubernetes toleration, with the same field names.
type Toleration struct {
	Key      string `json:"key,omitempty"`
	Operator string `json:"operator,omitempty"` // Equal (the default) or Exists
	Value    string `json:"value,omitempty"`
	Effect   string `json:"effect,omitempty"` // NoSchedule, PreferNoSchedule or NoExecute; empty matches every effect
}

// Platform is the CPU architecture the tier runs on: the arch its node_selector names (kubernetes.io/arch, or the older beta label), else "".
func (t TierDef) Platform() string {
	for _, k := range []string{"kubernetes.io/arch", "beta.kubernetes.io/arch"} {
		if v := t.NodeSelector[k]; v != "" {
			return v
		}
	}
	return ""
}

// BuiltinTiers are the tiers of a policy that defines none (and of a cluster with no policy). They match the GitHub runner scale sets.
var BuiltinTiers = map[string]TierDef{
	"tiny":    {CPU: "1", Memory: "1Gi"},
	"4cores":  {CPU: "3500m", Memory: "6Gi"},
	"16cores": {CPU: "15", Memory: "26Gi"},
}

// TierName is what a tier may be called.
var TierName = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?$`)

// Tier gives the definition of a tier. A policy with a tiers: section defines them all; a field left out of a tier that is also a built-in one takes
// the built-in value, so `tiers: {tiny: {node_selector: ...}}` keeps the size. Without a tiers: section the built-in tiers apply.
func (p *Policy) Tier(name string) (TierDef, bool) {
	if p == nil || len(p.Tiers) == 0 {
		d, ok := BuiltinTiers[name]
		return d, ok
	}
	d, ok := p.Tiers[name]
	if !ok {
		return TierDef{}, false
	}
	if b, builtin := BuiltinTiers[name]; builtin {
		if d.CPU == "" {
			d.CPU = b.CPU
		}
		if d.Memory == "" {
			d.Memory = b.Memory
		}
	}
	return d, true
}

// TierNames lists the tiers, smallest first (by CPU, then memory, then name), so `berth tier ls` reads the same way every time.
func (p *Policy) TierNames() []string {
	var names []string
	if p == nil || len(p.Tiers) == 0 {
		for n := range BuiltinTiers {
			names = append(names, n)
		}
	} else {
		for n := range p.Tiers {
			names = append(names, n)
		}
	}
	size := func(n string) (int64, int64) {
		d, _ := p.Tier(n)
		c, _ := resource.ParseQuantity(string(d.CPU))
		m, _ := resource.ParseQuantity(string(d.Memory))
		return c.MilliValue(), m.Value()
	}
	sort.Slice(names, func(i, j int) bool {
		ci, mi := size(names[i])
		cj, mj := size(names[j])
		if ci != cj {
			return ci < cj
		}
		if mi != mj {
			return mi < mj
		}
		return names[i] < names[j]
	})
	return names
}

// DefaultTier is the tier `berth up` takes when none is named: tiny when the policy has it, else the smallest.
func (p *Policy) DefaultTier() string {
	if _, ok := p.Tier("tiny"); ok {
		return "tiny"
	}
	if n := p.TierNames(); len(n) > 0 {
		return n[0]
	}
	return "tiny"
}

// lintTiers returns warnings about the tiers: section.
func lintTiers(tiers map[string]any) []string {
	var w []string
	for _, name := range sortedKeys(tiers) {
		path := "tiers." + name
		if !TierName.MatchString(name) {
			w = append(w, fmt.Sprintf("tier name '%s' must be lower case letters, digits and '-'", name))
		}
		t := asMap(tiers[name])
		w = append(w, unknownKeys(t, path, "cpu", "memory", "image", "node_selector", "tolerations")...) // image: removed, says so below
		for _, k := range []string{"cpu", "memory"} {
			v, ok := t[k]
			if !ok {
				if _, builtin := BuiltinTiers[name]; !builtin {
					w = append(w, fmt.Sprintf("%s.%s is required: a tier that is not built in has no default size", path, k))
				}
				continue
			}
			s := fmt.Sprint(v)
			if q, err := resource.ParseQuantity(s); err != nil || q.Sign() <= 0 {
				w = append(w, fmt.Sprintf("%s.%s '%s' is not a quantity (use 1, 3500m, 6Gi)", path, k, s))
			}
		}
		if _, ok := t["image"]; ok {
			w = append(w, path+".image was removed: a tier is size and placement only. Define the image under images: (images.NAME.image) and list this tier in its tiers:")
		}
		for k, v := range asMap(t["node_selector"]) {
			if _, ok := v.(string); !ok {
				w = append(w, fmt.Sprintf("%s.node_selector.%s must be a string", path, k))
			}
		}
		for i, raw := range asList(t["tolerations"]) {
			m := asMap(raw)
			where := fmt.Sprintf("%s.tolerations[%d]", path, i)
			w = append(w, unknownKeys(m, where, "key", "operator", "value", "effect")...)
			op, _ := m["operator"].(string)
			if op != "" && op != "Equal" && op != "Exists" {
				w = append(w, where+".operator must be Equal or Exists")
			}
			if eff, _ := m["effect"].(string); eff != "" && eff != "NoSchedule" && eff != "PreferNoSchedule" && eff != "NoExecute" {
				w = append(w, where+".effect must be NoSchedule, PreferNoSchedule or NoExecute")
			}
			if key, _ := m["key"].(string); key == "" && op != "Exists" {
				w = append(w, where+".key is required unless the operator is Exists")
			}
			if val, _ := m["value"].(string); val != "" && op == "Exists" {
				w = append(w, where+".value must be empty when the operator is Exists")
			}
		}
	}
	return w
}

// BuiltinTierNames lists the built-in tiers, smallest first.
func BuiltinTierNames() []string { return (*Policy)(nil).TierNames() }
