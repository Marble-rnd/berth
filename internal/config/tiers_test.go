package config

import (
	"fmt"
	"strings"
	"testing"
)

const tiersPolicy = `
tiers:
  tiny:      {cpu: "1",  memory: 1Gi, node_selector: {berth/lease-node: "true"}, tolerations: [{key: berth/lease, value: "true", effect: NoSchedule}]}
  arm-tiny:  {cpu: "1",  memory: 1Gi, node_selector: {kubernetes.io/arch: arm64, berth/lease-node: "true"}, tolerations: [{key: berth/lease, operator: Equal, value: "true", effect: NoSchedule}]}
  big:       {cpu: "15", memory: 26Gi}
defaults:
  allowed_tiers: [tiny, arm-tiny]
classes:
  agent:
    allowed_tiers: [big]
`

func TestTiersAreDefinedByThePolicy(t *testing.T) {
	p, err := ParsePolicy([]byte(tiersPolicy))
	if err != nil {
		t.Fatal(err)
	}
	a, ok := p.Tier("arm-tiny")
	if !ok || a.Platform() != "arm64" || a.NodeSelector["kubernetes.io/arch"] != "arm64" || len(a.Tolerations) != 1 || a.Tolerations[0].Effect != "NoSchedule" {
		t.Fatalf("arm-tiny = %+v, %v", a, ok)
	}
	if _, ok := p.Tier("4cores"); ok {
		t.Error("a policy with a tiers: section defines the tiers: 4cores is not one of them")
	}
	if got := fmt.Sprint(p.TierNames()); got != "[arm-tiny tiny big]" {
		t.Errorf("smallest first, then by name: %s", got)
	}
}

func TestPolicyWithoutTiersKeepsTheBuiltinOnes(t *testing.T) {
	for _, p := range []*Policy{nil, {}} {
		if got := fmt.Sprint(p.TierNames()); got != "[tiny 4cores 16cores]" {
			t.Errorf("names = %s", got)
		}
		d, ok := p.Tier("4cores")
		if !ok || d.CPU != "3500m" || d.Memory != "6Gi" || len(d.NodeSelector) != 0 || len(d.Tolerations) != 0 {
			t.Errorf("4cores = %+v, %v", d, ok)
		}
		if p.DefaultTier() != "tiny" {
			t.Errorf("default = %s", p.DefaultTier())
		}
	}
}

func TestABuiltinTierKeepsItsSizeWhenThePolicyOnlyAddsPlacement(t *testing.T) {
	p, _ := ParsePolicy([]byte("tiers:\n  tiny: {node_selector: {kubernetes.io/arch: amd64}}\n"))
	d, _ := p.Tier("tiny")
	if d.CPU != "1" || d.Memory != "1Gi" || d.Platform() != "amd64" {
		t.Errorf("%+v", d)
	}
}

func TestDefaultTierIsTheSmallestWhenThereIsNoTiny(t *testing.T) {
	p, _ := ParsePolicy([]byte("tiers:\n  mid: {cpu: '4', memory: 8Gi}\n  small-arm: {cpu: '2', memory: 4Gi}\n"))
	if p.DefaultTier() != "small-arm" {
		t.Errorf("default = %s", p.DefaultTier())
	}
}

func TestAllowedTiersTakeCustomNames(t *testing.T) {
	p, _ := ParsePolicy([]byte(tiersPolicy))
	if !p.AllowedTier("human", "arm-tiny") || p.AllowedTier("human", "big") {
		t.Error("defaults.allowed_tiers is [tiny, arm-tiny]")
	}
	if !p.AllowedTier("agent", "big") || p.AllowedTier("agent", "tiny") {
		t.Error("classes.agent.allowed_tiers is [big]")
	}
}

func TestLintTiers(t *testing.T) {
	if w := LintPolicy([]byte(tiersPolicy)); len(w) != 0 {
		t.Errorf("a valid tiers policy warned: %v", w)
	}
	bad := `
tiers:
  Big_One: {cpu: "1", memory: 1Gi}
  nosize: {node_selector: {a: b}}
  badsize: {cpu: lots, memory: 1Gi}
  badtol: {cpu: "1", memory: 1Gi, tolerations: [{key: k, operator: Maybe, effect: Sometimes}, {operator: Equal}], extra: 1}
defaults:
  allowed_tiers: [ghost]
  tiers: {phantom: {ttl: 1h}}
`
	w := strings.Join(LintPolicy([]byte(bad)), "\n")
	for _, want := range []string{
		"tier name 'Big_One'", "tiers.nosize.cpu is required", "tiers.badsize.cpu 'lots' is not a quantity", "operator must be Equal or Exists",
		"effect must be NoSchedule", "key is required", "unknown key 'tiers.badtol.extra'", "unknown tier 'ghost'", "unknown tier 'phantom'",
	} {
		if !strings.Contains(w, want) {
			t.Errorf("missing warning %q in:\n%s", want, w)
		}
	}
}
