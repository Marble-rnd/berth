package lease

import (
	"io"
	"strings"
	"testing"

	"github.com/Marble-rnd/berth/internal/config"
	"github.com/Marble-rnd/berth/internal/kube"
)

const chooseTiers = `
tiers:
  x86-4: {cpu: "4", memory: 8Gi, node_selector: {kubernetes.io/arch: amd64, berth/lease-node: "true"}, tolerations: [{key: berth/lease, value: "true", effect: NoSchedule}]}
  arm-4: {cpu: "4", memory: 8Gi, node_selector: {kubernetes.io/arch: arm64, berth/lease-node: "true"}, tolerations: [{key: berth/lease, value: "true", effect: NoSchedule}]}
  x86-16: {cpu: "16", memory: 32Gi}
images:
  node26: {image: "reg/node:26@sha256:aaa", tier: x86-4, tiers: [x86-4, arm-4]}
  py311:  {image: "reg/python:3.11", tier: arm-4, tiers: [x86-4, arm-4, x86-16]}
  secret: {image: "reg/secret:1", tier: x86-4, tiers: [x86-4]}
classes:
  agent: {allowed_images: [py311], allowed_tiers: [x86-4]}
  human: {}
`

func chooseManager(t *testing.T, ctx string, env string) *Manager {
	t.Helper()
	t.Setenv("BERTH_IMAGE", env)
	return NewManager(&kube.Client{Context: ctx}, "u", io.Discard, io.Discard)
}

func principal(t *testing.T, class, policy string) *Principal {
	t.Helper()
	p, err := config.ParsePolicy([]byte(policy))
	if err != nil {
		t.Fatal(err)
	}
	return &Principal{Class: class, Policy: p}
}

func TestChooseTakesTheImagesReferenceAndDefaultTier(t *testing.T) {
	m := chooseManager(t, "arn:aws:eks:us-east-2:1:cluster/x", "")
	c, err := m.Choose(principal(t, "human", chooseTiers), "node26", "")
	if err != nil || c.ImageName != "node26" || c.Ref != "reg/node:26@sha256:aaa" || c.Tier != "x86-4" || c.TierDef.Platform() != "amd64" {
		t.Fatalf("%+v, %v", c, err)
	}
	c, err = m.Choose(principal(t, "human", chooseTiers), "py311", "")
	if err != nil || c.Tier != "arm-4" || c.TierDef.Platform() != "arm64" {
		t.Fatalf("py311 default: %+v, %v", c, err)
	}
}

func TestChooseTierFlag(t *testing.T) {
	m := chooseManager(t, "arn:aws:eks:us-east-2:1:cluster/x", "")
	pr := principal(t, "human", chooseTiers)
	if c, err := m.Choose(pr, "node26", "arm-4"); err != nil || c.Tier != "arm-4" || c.Ref != "reg/node:26@sha256:aaa" {
		t.Errorf("a vetted tier: %+v, %v", c, err)
	}
	_, err := m.Choose(pr, "node26", "x86-16")
	if err == nil || !strings.Contains(err.Error(), "not vetted for tier x86-16") || !strings.Contains(err.Error(), "x86-4, arm-4") {
		t.Errorf("a tier the image is not vetted for: %v", err)
	}
	if _, err := m.Choose(pr, "node26", "ghost"); err == nil || !strings.Contains(err.Error(), "not vetted") {
		t.Errorf("a tier that does not exist is not vetted either: %v", err)
	}
}

func TestChooseRefusesUnknownMissingAndForbiddenImages(t *testing.T) {
	m := chooseManager(t, "arn:aws:eks:us-east-2:1:cluster/x", "")
	if _, err := m.Choose(principal(t, "human", chooseTiers), "", ""); err == nil || !strings.Contains(err.Error(), "name an image") || !strings.Contains(err.Error(), "node26, py311, secret") {
		t.Errorf("no image: %v", err)
	}
	if _, err := m.Choose(principal(t, "human", chooseTiers), "ghost", ""); err == nil || !strings.Contains(err.Error(), "unknown image ghost") || !strings.Contains(err.Error(), "node26") {
		t.Errorf("unknown image: %v", err)
	}
	// the class restriction: an agent may only start py311, and the message lists only what it may
	pr := principal(t, "agent", chooseTiers)
	_, err := m.Choose(pr, "node26", "")
	if err == nil || !strings.Contains(err.Error(), "image node26 is not allowed for class 'agent'") || !strings.Contains(err.Error(), "(images: py311)") {
		t.Errorf("class-restricted image: %v", err)
	}
	if c, err := m.Choose(pr, "py311", "x86-4"); err != nil || c.Tier != "x86-4" {
		t.Errorf("allowed image: %+v, %v", c, err)
	}
}

func TestChooseBerthImageOverridesTheReferenceOnKindOnly(t *testing.T) {
	pr := principal(t, "human", chooseTiers)
	k := chooseManager(t, "kind-berth", "local/dev:1")
	c, err := k.Choose(pr, "node26", "arm-4")
	if err != nil || c.Ref != "local/dev:1" || c.ImageName != "node26" || c.Tier != "arm-4" {
		t.Errorf("kind: the override replaces the reference only, name and tier still apply: %+v, %v", c, err)
	}
	if _, err := k.Choose(pr, "node26", "x86-16"); err == nil {
		t.Error("kind: the tier is still checked against the image")
	}
	if _, err := k.Choose(pr, "ghost", ""); err == nil {
		t.Error("kind: the image name is still checked")
	}
	r := chooseManager(t, "arn:aws:eks:us-east-2:1:cluster/x", "local/dev:1")
	if r.Image != "" || !r.ImageEnvIgnored {
		t.Fatalf("remote: Image=%q ignored=%v", r.Image, r.ImageEnvIgnored)
	}
	if c, err := r.Choose(pr, "node26", ""); err != nil || c.Ref != "reg/node:26@sha256:aaa" {
		t.Errorf("remote: %+v, %v", c, err)
	}
}

func TestChooseWithoutImagesInThePolicy(t *testing.T) {
	// legacy shape: no images, the tier is the only choice and the reference comes from BERTH_IMAGE on a local cluster
	k := chooseManager(t, "kind-berth", "local/dev:1")
	for _, pr := range []*Principal{{Class: "human"}, principal(t, "human", "defaults: {ttl: 1h}\n")} {
		c, err := k.Choose(pr, "", "")
		if err != nil || c.Tier != "tiny" || c.Ref != "local/dev:1" || c.ImageName != "" {
			t.Errorf("%+v, %v", c, err)
		}
		if c, err := k.Choose(pr, "", "4cores"); err != nil || c.Tier != "4cores" {
			t.Errorf("--tier names a built-in tier: %+v, %v", c, err)
		}
		if _, err := k.Choose(pr, "", "ghost"); err == nil || !strings.Contains(err.Error(), "unknown tier ghost") {
			t.Errorf("unknown tier: %v", err)
		}
		if _, err := k.Choose(pr, "debian13", ""); err == nil || !strings.Contains(err.Error(), "names no images") {
			t.Errorf("an image name against a policy with no images: %v", err)
		}
	}
	r := chooseManager(t, "arn:aws:eks:us-east-2:1:cluster/x", "")
	if _, err := r.Choose(principal(t, "human", "defaults: {ttl: 1h}\n"), "", ""); err == nil || !strings.Contains(err.Error(), "images:") {
		t.Errorf("no image anywhere must say where to set it: %v", err)
	}
}

func TestPodCarriesTheImageAndTierLabels(t *testing.T) {
	p := base()
	p.Tier, p.ImageName = "arm-4", "node26"
	p.TierDef = config.TierDef{CPU: "4", Memory: "8Gi", NodeSelector: map[string]string{"kubernetes.io/arch": "arm64"},
		Tolerations: []config.Toleration{{Key: "berth/lease", Value: "true", Effect: "NoSchedule"}}}
	pod, err := BuildPod(p)
	if err != nil {
		t.Fatal(err)
	}
	if pod.Labels[LabelImage] != "node26" || pod.Labels[LabelTier] != "arm-4" {
		t.Errorf("labels = %v", pod.Labels)
	}
	// the container runs the image's reference; size and placement are the tier's
	c := pod.Spec.Containers[0]
	if c.Image != "img:1" || c.Resources.Limits.Cpu().String() != "4" || c.Resources.Limits.Memory().String() != "8Gi" ||
		pod.Spec.NodeSelector["kubernetes.io/arch"] != "arm64" || len(pod.Spec.Tolerations) != 1 || pod.Spec.Tolerations[0].Key != "berth/lease" {
		t.Errorf("image %s limits %v selector %v tolerations %v", c.Image, c.Resources.Limits, pod.Spec.NodeSelector, pod.Spec.Tolerations)
	}
	p.ImageName = ""
	pod, _ = BuildPod(p)
	if _, ok := pod.Labels[LabelImage]; ok {
		t.Errorf("a lease with no policy image has no berth/image label: %v", pod.Labels)
	}
}
