//go:build e2e

package e2e

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/Marble-rnd/berth/internal/kube"
)

// TestImagesAndTiersInOverlayMode drives the real client against a policy with images and tiers as separate objects, in overlay mode: stock images
// plus the berth-tools bundle. It needs BERTH_TOOLS (a berth-tools image the kind nodes have: `kind load docker-image`).
//
//	BERTH_TOOLS=berth-tools:dev-... BERTH_CONTEXT=kind-... go test -tags e2e ./e2e/ -run TestImagesAndTiersInOverlayMode -v
func TestImagesAndTiersInOverlayMode(t *testing.T) {
	tools := os.Getenv("BERTH_TOOLS")
	if tools == "" {
		t.Skip("set BERTH_TOOLS to a berth-tools image loaded into the cluster")
	}
	const debian, alpine = "public.ecr.aws/docker/library/debian:13", "public.ecr.aws/docker/library/alpine:3.22"
	restore := setPolicy(t, fmt.Sprintf(`
overlay: {image: %s}
tiers:
  small:   {cpu: "1", memory: 1Gi}
  small-b: {cpu: "2", memory: 2Gi}
  other:   {cpu: "1", memory: 1Gi}
images:
  debian13: {image: %s, tier: small, tiers: [small, small-b]}
  alp:      {image: %s, tier: other, tiers: [other]}
classes:
  human: {}
  agent: {allowed_images: [alp]}
`, tools, debian, alpine))
	t.Cleanup(restore)
	t.Setenv("BERTH_IMAGE", "") // the policy's references, not an override
	kc, _ := kube.New(kubeCtx)
	pod := func(who, name string) (labels map[string]string, image, cpu string) {
		p, err := kc.CS.CoreV1().Pods("berth-"+who).Get(context.Background(), name, metav1.GetOptions{})
		if err != nil {
			t.Fatalf("pod %s: %v", name, err)
		}
		return p.Labels, p.Spec.Containers[0].Image, p.Spec.Containers[0].Resources.Limits.Cpu().String()
	}

	// the image alone: its own tier
	must(t, berth(nil, "", "up", "debian13", "img1", "--no-aws"), "up debian13")
	t.Cleanup(func() { berth(nil, "", "down", "img1") })
	l, img, cpu := pod(principal, "img1")
	if l["berth/image"] != "debian13" || l["berth/tier"] != "small" || img != debian || cpu != "1" {
		t.Errorf("debian13 in its own tier: labels %v image %s cpu %s", l, img, cpu)
	}
	r := must(t, berth(nil, "", "exec", "img1", "--", "sh", "-lc", "docker info --format '{{.ServerVersion}}' && cat /etc/os-release | grep -c '^VERSION_ID=\"13\"'"), "the overlay's docker runs in the stock image")
	contains(t, r.out, "1", "a debian 13 lease")

	// --tier picks another tier the image is vetted for
	must(t, berth(nil, "", "up", "debian13", "img2", "--tier", "small-b", "--no-aws"), "up debian13 --tier small-b")
	t.Cleanup(func() { berth(nil, "", "down", "img2") })
	if l, _, cpu := pod(principal, "img2"); l["berth/tier"] != "small-b" || cpu != "2" {
		t.Errorf("--tier small-b: labels %v cpu %s", l, cpu)
	}

	// a tier the image is not vetted for, an unknown image, a tier given as the image: refused before anything is created
	r = berth(nil, "", "up", "debian13", "bad1", "--tier", "other", "--no-aws")
	if r.code == 0 || !strings.Contains(r.err, "image debian13 is not vetted for tier other (its tiers: small, small-b)") {
		t.Errorf("a tier the image is not vetted for: %+v", r)
	}
	if r := berth(nil, "", "up", "ghost", "bad2", "--no-aws"); r.code == 0 || !strings.Contains(r.err, "unknown image ghost (images: alp, debian13)") {
		t.Errorf("an unknown image: %+v", r)
	}
	if r := berth(nil, "", "up", "small", "bad3", "--no-aws"); r.code == 0 || !strings.Contains(r.err, "unknown image small") {
		t.Errorf("the first argument is an image, not a tier: %+v", r)
	}
	if _, err := kc.CS.CoreV1().Pods("berth-"+principal).Get(context.Background(), "bad1", metav1.GetOptions{}); err == nil {
		t.Error("a refused lease must not leave a pod")
	}

	// the class restriction: an agent may start alp only, and sees only alp
	agent := principal + "agent"
	berthAs(agent, nil, "", "limits") // creates the namespace
	ns, _ := kc.CS.CoreV1().Namespaces().Get(context.Background(), "berth-"+agent, metav1.GetOptions{})
	if ns.Labels == nil {
		ns.Labels = map[string]string{}
	}
	ns.Labels["berth/class"] = "agent"
	if _, err := kc.CS.CoreV1().Namespaces().Update(context.Background(), ns, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	r = berthAs(agent, nil, "", "limits")
	contains(t, r.out, "class agent", "the agent's class")
	if !strings.Contains(r.out, "alp") || strings.Contains(r.out, "debian13") {
		t.Errorf("the agent's berth limits must list alp and not debian13:\n%s", r.out)
	}
	contains(t, berthAs(agent, nil, "", "limits", "--all").out, "debian13", "--all lists every image")
	if r := berthAs(agent, nil, "", "up", "debian13", "a1", "--no-aws"); r.code == 0 || !strings.Contains(r.err, "image debian13 is not allowed for class 'agent' (images: alp)") {
		t.Errorf("a class-restricted image: %+v", r)
	}
	must(t, berthAs(agent, nil, "", "up", "alp", "a2", "--no-aws"), "the agent starts its own image")
	t.Cleanup(func() { berthAs(agent, nil, "", "down", "a2") })
	if l, img, _ := pod(agent, "a2"); l["berth/image"] != "alp" || l["berth/tier"] != "other" || img != alpine {
		t.Errorf("agent lease: labels %v image %s", l, img)
	}
}
