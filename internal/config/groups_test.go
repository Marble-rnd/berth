package config

import (
	"fmt"
	"strings"
	"testing"
)

const groupsPolicy = `
classes:
  human: {}
  agent:
    groups: [ci-bots, bots]
  contractor:
    groups: [contractors]
`

func TestClassFromGroups(t *testing.T) {
	p, err := ParsePolicy([]byte(groupsPolicy))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		groups []string
		want   string
	}{
		{[]string{"system:authenticated"}, ""},
		{[]string{"system:authenticated", "ci-bots"}, "agent"},
		{[]string{"bots"}, "agent"},
		{[]string{"contractors", "everyone"}, "contractor"},
		{nil, ""},
	} {
		got, err := p.ClassFor(tc.groups)
		if err != nil || got != tc.want {
			t.Errorf("ClassFor(%v) = %q, %v; want %q", tc.groups, got, err, tc.want)
		}
	}
}

func TestSeveralMatchingClassesIsAnErrorNotAGuess(t *testing.T) {
	p, _ := ParsePolicy([]byte(groupsPolicy))
	_, err := p.ClassFor([]string{"ci-bots", "contractors"})
	if err == nil || !strings.Contains(err.Error(), "agent, contractor") {
		t.Fatalf("want an error naming both classes, got %v", err)
	}
}

func TestNoPolicyNoClassFromGroups(t *testing.T) {
	var p *Policy
	if c, err := p.ClassFor([]string{"x"}); c != "" || err != nil {
		t.Fatal(c, err)
	}
}

func TestLintGroups(t *testing.T) {
	w := strings.Join(LintPolicy([]byte(`
defaults:
  groups: [x]
classes:
  a: {groups: [g1, shared]}
  b: {groups: [shared]}
  c: {tiers: {tiny: {groups: [y]}}}
`)), "\n")
	for _, want := range []string{"'defaults.groups' only applies to a class", "group 'shared' is listed under classes 'a' and 'b'", "classes.c.tiers.tiny.groups"} {
		if !strings.Contains(w, want) {
			t.Errorf("missing warning %q in:\n%s", want, w)
		}
	}
	if w2 := LintPolicy([]byte(groupsPolicy)); len(w2) != 0 {
		t.Errorf("a clean policy warned: %v", w2)
	}
}

func TestLintPullSecretNames(t *testing.T) {
	if w := LintPolicy([]byte("image_pull_secrets: [berth-pull]\n")); len(w) != 0 {
		t.Errorf("a valid name warned: %v", w)
	}
	if w := LintPolicy([]byte("image_pull_secrets: [Not_Valid]\n")); len(w) != 1 {
		t.Errorf("an invalid name should warn once: %v", w)
	}
}

func TestImageComesFromTheMostSpecificScope(t *testing.T) {
	p, err := ParsePolicy([]byte(`
defaults:
  image: img/default:1
  tiers:
    16cores: {image: img/big:1}
classes:
  agent:
    image: img/agent:1
    tiers:
      16cores: {image: img/agent-big:1}
  human: {}
`))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ class, tier, want string }{
		{"human", "tiny", "img/default:1"},      // defaults
		{"human", "16cores", "img/big:1"},       // defaults.tiers
		{"agent", "tiny", "img/agent:1"},        // the class
		{"agent", "16cores", "img/agent-big:1"}, // class.tiers beats everything
		{"unknown", "tiny", "img/default:1"},    // a class the policy does not list
	} {
		if got := p.ImageFor(c.class, c.tier); got != c.want {
			t.Errorf("%s/%s: got %q, want %q", c.class, c.tier, got, c.want)
		}
	}
	want := []string{"img/agent-big:1", "img/agent:1", "img/big:1", "img/default:1"}
	if got := p.Images(); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("Images() = %v, want %v", got, want)
	}
}

func TestNoPolicyNoImage(t *testing.T) {
	var p *Policy
	if p.ImageFor("human", "tiny") != "" || len(p.Images()) != 0 {
		t.Error("no policy must name no image")
	}
}

func TestLintImage(t *testing.T) {
	if w := LintPolicy([]byte("defaults: {image: a/b:1}\nclasses: {agent: {tiers: {tiny: {image: c/d:2}}}}\n")); len(w) != 0 {
		t.Errorf("valid images warned: %v", w)
	}
	if w := LintPolicy([]byte("defaults: {image: \"\"}\n")); len(w) != 1 {
		t.Errorf("an empty image should warn once: %v", w)
	}
}

func TestTunPath(t *testing.T) {
	var none *Policy
	if none.TunHostPath() != "/dev/net/tun" {
		t.Error("no policy: the default path")
	}
	p, _ := ParsePolicy([]byte("tun_path: /var/lib/berth-dev/net/tun\n"))
	if p.TunHostPath() != "/var/lib/berth-dev/net/tun" {
		t.Errorf("got %q", p.TunHostPath())
	}
	if w := LintPolicy([]byte("tun_path: /run/x\n")); len(w) != 0 {
		t.Errorf("valid path warned: %v", w)
	}
	if w := LintPolicy([]byte("tun_path: relative/path\n")); len(w) != 1 {
		t.Errorf("a relative path should warn once: %v", w)
	}
}

func TestOverlayAndSudoInThePolicy(t *testing.T) {
	var none *Policy
	if none.OverlayImage() != "" || none.SudoAllowed("human") {
		t.Error("no policy: no overlay, no sudo")
	}
	p, err := ParsePolicy([]byte(`
overlay: {image: ghcr.io/marble-rnd/berth-tools:1.2.3}
defaults: {sudo: deny}
classes:
  human: {sudo: allow}
  agent: {}
  ci: {sudo: deny}
`))
	if err != nil {
		t.Fatal(err)
	}
	if p.OverlayImage() != "ghcr.io/marble-rnd/berth-tools:1.2.3" || p.OverlayMode() != OverlayVolume {
		t.Errorf("overlay = %q %q", p.OverlayImage(), p.OverlayMode())
	}
	for class, want := range map[string]bool{"human": true, "agent": false, "ci": false, "unknown": false} {
		if got := p.SudoAllowed(class); got != want {
			t.Errorf("SudoAllowed(%s) = %v, want %v", class, got, want)
		}
	}
	// the class beats the defaults in both directions
	q, _ := ParsePolicy([]byte("defaults: {sudo: allow}\nclasses: {agent: {sudo: deny}, human: {}}\n"))
	if !q.SudoAllowed("human") || q.SudoAllowed("agent") || !q.SudoAllowed("other") {
		t.Error("the class setting must beat the defaults")
	}
	if c, _ := ParsePolicy([]byte("overlay: {image: x, mode: copy}\n")); c.OverlayMode() != OverlayCopy {
		t.Error("mode copy")
	}
}

func TestLintOverlayAndSudo(t *testing.T) {
	if w := LintPolicy([]byte("overlay: {image: a/b:1, mode: volume}\ndefaults: {sudo: deny}\nclasses: {human: {sudo: allow}}\n")); len(w) != 0 {
		t.Errorf("valid overlay and sudo warned: %v", w)
	}
	for name, doc := range map[string]string{
		"overlay without image": "overlay: {mode: copy}\n",
		"bad mode":              "overlay: {image: a/b:1, mode: mount}\n",
		"bad sudo":              "defaults: {sudo: yes}\n",
		"sudo on a tier":        "tiers: {tiny: {cpu: '1', memory: 1Gi}}\ndefaults: {tiers: {tiny: {sudo: allow}}}\n",
	} {
		if w := LintPolicy([]byte(doc)); len(w) == 0 {
			t.Errorf("%s: expected a warning", name)
		}
	}
}
