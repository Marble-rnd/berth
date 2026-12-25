package config

import (
	"strings"
	"testing"
)

const examplePolicy = `
defaults:
  grace: 30s
  idle: 5m
  ttl: 8h
  max_grace: 10m
  max_idle: 30m
  max_ttl: 12h
  quota: { pods: 3, cpu: 32, memory: 64Gi, storage: 100Gi }
  tiers:
    16cores: { ttl: 4h, max_ttl: 8h }
classes:
  human: {}
  agent:
    grace: 10s
    idle: 1m
    ttl: 1h
    max_ttl: 2h
    allowed_tiers: [4cores, 16cores]
    quota: { pods: 10, cpu: 64 }
    tiers:
      16cores: { ttl: 30m, max_ttl: 1h }
`

func mustPolicy(t *testing.T) *Policy {
	t.Helper()
	p, err := ParsePolicy([]byte(examplePolicy))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestResolvePrecedence(t *testing.T) {
	p := mustPolicy(t)
	cases := []struct {
		class, tier string
		ttl, maxTTL int
		grace       int
	}{
		{"human", "tiny", 8 * 3600, 12 * 3600, 30},         // defaults
		{"human", "16cores", 4 * 3600, 8 * 3600, 30},       // defaults.tiers
		{"agent", "4cores", 3600, 2 * 3600, 10},            // class
		{"agent", "16cores", 1800, 3600, 10},               // class.tiers beats class
		{"unknown-class", "tiny", 8 * 3600, 12 * 3600, 30}, // falls back to defaults
	}
	for _, c := range cases {
		l, _, err := p.Resolve(c.class, c.tier, Ask{})
		if err != nil {
			t.Fatal(err)
		}
		if l.TTL != c.ttl || l.MaxTTL != c.maxTTL || l.Grace != c.grace {
			t.Errorf("%s/%s: ttl=%d max=%d grace=%d, want ttl=%d max=%d grace=%d", c.class, c.tier, l.TTL, l.MaxTTL, l.Grace, c.ttl, c.maxTTL, c.grace)
		}
	}
}

func TestResolveClampsAsks(t *testing.T) {
	p := mustPolicy(t)
	twenty := 20 * 3600
	l, notes, err := p.Resolve("human", "tiny", Ask{TTL: &twenty})
	if err != nil || l.TTL != 12*3600 || len(notes) != 1 || !strings.Contains(notes[0], "above the max 12h") {
		t.Fatalf("ttl=%d notes=%v err=%v", l.TTL, notes, err)
	}
	five := 5
	l, notes, _ = p.Resolve("agent", "4cores", Ask{Grace: &five})
	if l.Grace != 5 || len(notes) != 0 {
		t.Fatalf("a lower ask must be honoured: grace=%d notes=%v", l.Grace, notes)
	}
}

func TestNoPolicyUsesBuiltins(t *testing.T) {
	var p *Policy
	l, _, err := p.Resolve("human", "tiny", Ask{})
	if err != nil || l.Grace != 30 || l.Idle != 300 || l.TTL != 28800 || l.MaxTTL != 86400 {
		t.Fatalf("%+v %v", l, err)
	}
	if !p.AllowedTier("agent", "tiny") {
		t.Fatal("no policy allows every tier")
	}
}

func TestAllowedTierAndQuota(t *testing.T) {
	p := mustPolicy(t)
	if p.AllowedTier("agent", "tiny") || !p.AllowedTier("agent", "4cores") || !p.AllowedTier("human", "tiny") {
		t.Fatal("allowed tiers")
	}
	q := p.QuotaFor("agent", QuotaValues{Pods: "3", CPU: "32", Memory: "64Gi", Storage: "100Gi"})
	if q.Pods != "10" || q.CPU != "64" || q.Memory != "64Gi" || q.Storage != "100Gi" {
		t.Fatalf("agent quota merges class over defaults: %+v", q)
	}
}

func TestDurations(t *testing.T) {
	for in, want := range map[string]int{"30": 30, "30s": 30, "5m": 300, "8h": 28800} {
		if got, err := ParseSeconds(in); err != nil || got != want {
			t.Errorf("%s: %d %v", in, got, err)
		}
	}
	if _, err := ParseSeconds("soon"); err == nil {
		t.Error("expected an error")
	}
	if FormatSeconds(28800) != "8h" || FormatSeconds(300) != "5m" || FormatSeconds(90) != "90s" {
		t.Error("format")
	}
}

func TestLintDelegation(t *testing.T) {
	messy := `
aws:
  source: sso
  profile: dev
  tiers: [tiny, Big_Tier]
  retries: 3
kube:
  eks:
    - { name: staging, regoin: us-east-2 }
    - { region: us-east-2 }
env:
  - { name: NPM_TOKEN, modes: [ephemeral, always], tiers: [4cores] }
  - { name: AWS_ACCESS_KEY_ID }
  - { name: 9BAD }
  - { modes: [home] }
files:
  - { src: ~/.aws/credentials }
  - { src: /tmp/x, link: /etc/outside }
extra: 1
`
	got := strings.Join(LintDelegation([]byte(messy)), "\n")
	for _, want := range []string{
		"unknown key 'extra'", "aws.profile is ignored", "unknown key 'aws.retries'", "aws.source 'sso' has no effect",
		"tier 'Big_Tier' must be lower case letters, digits and '-'", "unknown key 'kube.eks.regoin'", "a kube.eks entry has no name", "unknown mode 'always'",
		"env name 'AWS_ACCESS_KEY_ID' is managed by berth", "env name '9BAD' is not a valid", "an env entry has no name",
		"AWS and kube access is delivered by berth itself", "must be under ~/",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing warning %q in:\n%s", want, got)
		}
	}
	good := "aws: { region: us-east-2 }\nenv:\n  - { name: GITHUB_TOKEN }\nfiles:\n  - { src: ~/.npmrc, env: NPM_CONFIG_USERCONFIG, link: ~/.npmrc }\n"
	if w := LintDelegation([]byte(good)); len(w) != 0 {
		t.Errorf("a good config must lint clean: %v", w)
	}
}

func TestLintPolicy(t *testing.T) {
	if w := LintPolicy([]byte(examplePolicy)); len(w) != 0 {
		t.Errorf("the example policy must lint clean: %v", w)
	}
	got := strings.Join(LintPolicy([]byte("defaults: { ttl: soon, bogus: 1, quota: { gpus: 2 } }\nclasses: { agent: { tiers: { huge: {} }, allowed_tiers: [nope] } }\nx: 1\n")), "\n")
	for _, want := range []string{"unknown key 'x'", "defaults.ttl 'soon' is not a duration", "unknown key 'defaults.bogus'", "unknown key 'defaults.quota.gpus'", "unknown tier 'huge'", "unknown tier 'nope'"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
}

func TestApplies(t *testing.T) {
	if !Applies(nil, nil, "home", "tiny") || Applies([]string{"home"}, nil, "ephemeral", "tiny") || Applies(nil, []string{"16cores"}, "home", "tiny") {
		t.Fatal("filters")
	}
	d := &Delegation{AWS: AWS{Tiers: []string{"4cores"}}}
	if d.AWSApplies("tiny") || !d.AWSApplies("4cores") || (&Delegation{AWS: AWS{Source: "none"}}).AWSApplies("tiny") {
		t.Fatal("aws tiers")
	}
}
