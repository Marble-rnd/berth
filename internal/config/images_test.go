package config

import (
	"fmt"
	"os"
	"strings"
	"testing"
)

const imagesPolicy = `
tiers:
  x86-4: {cpu: "4", memory: 8Gi, node_selector: {kubernetes.io/arch: amd64, berth/lease-node: "true"}, tolerations: [{key: berth/lease, value: "true", effect: NoSchedule}]}
  arm-4: {cpu: "4", memory: 8Gi, node_selector: {kubernetes.io/arch: arm64, berth/lease-node: "true"}, tolerations: [{key: berth/lease, value: "true", effect: NoSchedule}]}
  x86-16: {cpu: "16", memory: 32Gi, node_selector: {kubernetes.io/arch: amd64}}
images:
  node26:  {image: "public.ecr.aws/docker/library/node:26-trixie@sha256:92161bd46fb90ae229ff170d73c37f231bb152f52d2264b72b8ac5d00c760f21", tier: x86-4, tiers: [x86-4, arm-4]}
  py311:   {image: "docker.io/library/python:3.11", tier: arm-4, tiers: [x86-4, arm-4, x86-16]}
  secret1: {image: "reg/secret:1", tier: x86-4, tiers: [x86-4]}
defaults:
  allowed_images: [node26, py311]
classes:
  agent:
    allowed_images: [py311]
    allowed_tiers: [x86-4, arm-4]
  admin:
    allowed_images: [node26, py311, secret1]
  human: {}
`

func TestImagesAreSeparateFromTiers(t *testing.T) {
	p, err := ParsePolicy([]byte(imagesPolicy))
	if err != nil {
		t.Fatal(err)
	}
	if !p.HasImages() || fmt.Sprint(p.ImageNames()) != "[node26 py311 secret1]" {
		t.Fatalf("images = %v", p.ImageNames())
	}
	d, ok := p.Image("py311")
	if !ok || d.Tier != "arm-4" || fmt.Sprint(d.Tiers) != "[x86-4 arm-4 x86-16]" {
		t.Fatalf("py311 = %+v, %v", d, ok)
	}
	if _, ok := p.Image("ghost"); ok {
		t.Error("unknown image found")
	}
	var none *Policy
	if none.HasImages() || len(none.ImageNames()) != 0 {
		t.Error("no policy names no image")
	}
}

func TestChooseTierTakesTheImagesDefaultOrAVettedOne(t *testing.T) {
	p, _ := ParsePolicy([]byte(imagesPolicy))
	d, _ := p.Image("node26")
	if got, err := d.ChooseTier("node26", ""); err != nil || got != "x86-4" {
		t.Errorf("default: %q, %v", got, err)
	}
	if got, err := d.ChooseTier("node26", "arm-4"); err != nil || got != "arm-4" {
		t.Errorf("vetted: %q, %v", got, err)
	}
	_, err := d.ChooseTier("node26", "x86-16")
	if err == nil || !strings.Contains(err.Error(), "not vetted for tier x86-16") || !strings.Contains(err.Error(), "x86-4, arm-4") {
		t.Errorf("a tier the image is not vetted for must be refused and the vetted ones listed: %v", err)
	}
}

func TestAllowedImagesPerClass(t *testing.T) {
	p, _ := ParsePolicy([]byte(imagesPolicy))
	for _, c := range []struct {
		class, image string
		want         bool
	}{
		{"human", "node26", true}, {"human", "secret1", false}, // defaults.allowed_images
		{"agent", "node26", false}, {"agent", "py311", true}, // the class list replaces the default
		{"admin", "secret1", true},
		{"nobody", "node26", true}, {"nobody", "secret1", false}, // a class the policy does not list takes the defaults
	} {
		if got := p.AllowedImage(c.class, c.image); got != c.want {
			t.Errorf("%s/%s = %v, want %v", c.class, c.image, got, c.want)
		}
	}
	if got := fmt.Sprint(p.ImageNamesFor("agent")); got != "[py311]" {
		t.Errorf("agent images = %s", got)
	}
	open, _ := ParsePolicy([]byte("images: {a: {image: x, tier: tiny, tiers: [tiny]}}\n"))
	if !open.AllowedImage("human", "a") {
		t.Error("no allowed_images list means every image")
	}
}

func TestTierPlatformComesFromTheNodeSelector(t *testing.T) {
	p, _ := ParsePolicy([]byte(imagesPolicy))
	for tier, want := range map[string]string{"x86-4": "amd64", "arm-4": "arm64", "x86-16": "amd64"} {
		if d, _ := p.Tier(tier); d.Platform() != want {
			t.Errorf("%s platform = %q, want %q", tier, d.Platform(), want)
		}
	}
	if d, _ := (*Policy)(nil).Tier("tiny"); d.Platform() != "" {
		t.Error("a tier with no node selector has no platform")
	}
}

func TestLintImagesAcceptsAGoodPolicy(t *testing.T) {
	if w := LintPolicy([]byte(imagesPolicy)); len(w) != 0 {
		t.Errorf("a valid policy warned: %v", w)
	}
}

func TestLintImagesWarnsOnEveryMistake(t *testing.T) {
	for name, c := range map[string]struct{ policy, want string }{
		"removed: scope image":         {"defaults: {image: a/b:1}\n", "defaults.image was removed"},
		"removed: class image":         {"classes: {agent: {image: a/b:1}}\n", "classes.agent.image was removed"},
		"removed: class tier image":    {"classes: {agent: {tiers: {tiny: {image: a/b:1}}}}\n", "classes.agent.tiers.tiny.image was removed"},
		"removed: defaults tier image": {"defaults: {tiers: {tiny: {image: a/b:1}}}\n", "defaults.tiers.tiny.image was removed"},
		"removed: tier image":          {"tiers: {big: {cpu: '1', memory: 1Gi, image: a/b:1}}\n", "tiers.big.image was removed"},
		"default tier not in list":     {"tiers: {a: {cpu: '1', memory: 1Gi}, b: {cpu: '1', memory: 1Gi}}\nimages: {x: {image: r/x:1, tier: a, tiers: [b]}}\n", "images.x.tier 'a' is not in images.x.tiers"},
		"unknown tier in an image":     {"tiers: {a: {cpu: '1', memory: 1Gi}}\nimages: {x: {image: r/x:1, tier: a, tiers: [a, ghost]}}\n", "unknown tier 'ghost'"},
		"no default tier":              {"tiers: {a: {cpu: '1', memory: 1Gi}}\nimages: {x: {image: r/x:1, tiers: [a]}}\n", "images.x.tier is required"},
		"no tiers list":                {"tiers: {a: {cpu: '1', memory: 1Gi}}\nimages: {x: {image: r/x:1, tier: a}}\n", "images.x.tiers must list"},
		"no reference":                 {"tiers: {a: {cpu: '1', memory: 1Gi}}\nimages: {x: {tier: a, tiers: [a]}}\n", "images.x.image must be an image reference"},
		"bad image name":               {"tiers: {a: {cpu: '1', memory: 1Gi}}\nimages: {Big_X: {image: r/x:1, tier: a, tiers: [a]}}\n", "image name 'Big_X'"},
		"unknown image key":            {"tiers: {a: {cpu: '1', memory: 1Gi}}\nimages: {x: {image: r/x:1, tier: a, tiers: [a], platform: arm64}}\n", "unknown key 'images.x.platform'"},
		"unknown tier in allowed":      {"tiers: {a: {cpu: '1', memory: 1Gi}}\ndefaults: {allowed_tiers: [ghost]}\n", "unknown tier 'ghost'"},
		"unknown image in allowed":     {"tiers: {a: {cpu: '1', memory: 1Gi}}\nimages: {x: {image: r/x:1, tier: a, tiers: [a]}}\nclasses: {agent: {allowed_images: [ghost]}}\n", "unknown image 'ghost'"},
		"allowed_images per tier":      {"tiers: {a: {cpu: '1', memory: 1Gi}}\nimages: {x: {image: r/x:1, tier: a, tiers: [a]}}\ndefaults: {tiers: {a: {allowed_images: [x]}}}\n", "not per tier"},
		"images need their own tiers":  {"images: {x: {image: r/x:1, tier: tiny, tiers: [tiny]}}\n", "images: needs a tiers: section"},
	} {
		if w := strings.Join(LintPolicy([]byte(c.policy)), "\n"); !strings.Contains(w, c.want) {
			t.Errorf("%s: want a warning containing %q, got:\n%s", name, c.want, w)
		}
	}
}

func TestTheExamplePolicyIsClean(t *testing.T) {
	raw, err := os.ReadFile("../../examples/policy.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if w := LintPolicy(raw); len(w) != 0 {
		t.Errorf("examples/policy.yaml warns: %v", w)
	}
	p, err := ParsePolicy(raw)
	if err != nil || !p.HasImages() || p.AllowedImage("agent", "debian13") {
		t.Errorf("the example must show images and a class that is limited to some: %v", err)
	}
}
