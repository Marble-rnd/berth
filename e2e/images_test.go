//go:build e2e

package e2e

import (
	"context"
	"fmt"
	"os"
	"regexp"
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
	must(t, berth(nil, "", "up", "debian13", "--name", "img1", "--no-aws"), "up debian13")
	t.Cleanup(func() { berth(nil, "", "down", "img1") })
	l, img, cpu := pod(principal, "img1")
	if l["berth/image"] != "debian13" || l["berth/tier"] != "small" || img != debian || cpu != "1" {
		t.Errorf("debian13 in its own tier: labels %v image %s cpu %s", l, img, cpu)
	}
	r := must(t, berth(nil, "", "exec", "img1", "--", "sh", "-lc", "docker info --format '{{.ServerVersion}}' && cat /etc/os-release | grep -c '^VERSION_ID=\"13\"'"), "the overlay's docker runs in the stock image")
	contains(t, r.out, "1", "a debian 13 lease")

	// --tier picks another tier the image is vetted for
	must(t, berth(nil, "", "up", "debian13", "--name", "img2", "--tier", "small-b", "--no-aws"), "up debian13 --tier small-b")
	t.Cleanup(func() { berth(nil, "", "down", "img2") })
	if l, _, cpu := pod(principal, "img2"); l["berth/tier"] != "small-b" || cpu != "2" {
		t.Errorf("--tier small-b: labels %v cpu %s", l, cpu)
	}

	// a tier the image is not vetted for, an unknown image, a tier given as the image: refused before anything is created
	r = berth(nil, "", "up", "debian13", "--name", "bad1", "--tier", "other", "--no-aws")
	if r.code == 0 || !strings.Contains(r.err, "image debian13 is not vetted for tier other (its tiers: small, small-b)") {
		t.Errorf("a tier the image is not vetted for: %+v", r)
	}
	if r := berth(nil, "", "up", "ghost", "--name", "bad2", "--no-aws"); r.code == 0 || !strings.Contains(r.err, "unknown image ghost (images: alp, debian13)") {
		t.Errorf("an unknown image: %+v", r)
	}
	if r := berth(nil, "", "up", "small", "--name", "bad3", "--no-aws"); r.code == 0 || !strings.Contains(r.err, "unknown image small") {
		t.Errorf("the first argument is an image, not a tier: %+v", r)
	}
	if r := berth(nil, "", "up", "debian13", "oldstyle", "--no-aws"); r.code == 0 || !strings.Contains(r.err, "--name oldstyle") {
		t.Errorf("a lease name as a second argument points at --name: %+v", r)
	}
	if r := berth(nil, "", "up", "-d", "debian13", "--no-aws"); r.code == 0 || !strings.Contains(r.err, "always detached") {
		t.Errorf("-d on up: %+v", r)
	}
	// what you can see
	il := must(t, berth(nil, "", "image", "ls"), "image ls").out
	for _, w := range []string{"DEFAULT TIER", "debian13", "small,small-b", "alp", "debian:13"} {
		contains(t, il, w, "image ls")
	}
	contains(t, must(t, berth(nil, "", "image", "inspect", "debian13"), "image inspect").out, "Default tier:  small", "image inspect")
	contains(t, must(t, berth(nil, "", "tier", "ls"), "tier ls").out, "small-b", "tier ls")
	contains(t, must(t, berth(nil, "", "tier", "inspect", "small-b"), "tier inspect").out, "2 per lease", "tier inspect")
	contains(t, must(t, berth(nil, "", "info"), "info").out, "A lease ends ", "info")
	ps := must(t, berth(nil, "", "ps"), "ps").out
	for _, w := range []string{"img1", "debian13", "small", "small-b", "Running"} {
		contains(t, ps, w, "ps")
	}

	// berth up with no --name: your user, the image and four characters
	un := strings.TrimSpace(must(t, berth(nil, "", "up", "alp", "--no-aws"), "up with a default name").out)
	t.Cleanup(func() { berth(nil, "", "down", un) })
	if ok, _ := regexp.MatchString("^"+principal+"-alp-[a-z0-9]{4}$", un); !ok {
		t.Errorf("the default name: %q", un)
	}

	must(t, berth(nil, "", "down", un, "img1", "img2"), "down three leases at once (the quota is three)")

	// berth run: a new lease, one command, then the lease is gone; the exit code is the command's
	rr := berth(nil, "", "run", "--name", "once", "--no-aws", "debian13", "sh", "-c", "echo out-from-run; exit 5")
	if rr.code != 5 || !strings.Contains(rr.out, "out-from-run") {
		t.Errorf("run: exit code and output must pass through: %+v", rr)
	}
	if _, err := kc.CS.CoreV1().Pods("berth-"+principal).Get(context.Background(), "once", metav1.GetOptions{}); err == nil {
		t.Error("run must remove its lease")
	}
	// run -d: the lease name on stdout, the job's output with logs, the exit code with wait
	dn := strings.TrimSpace(must(t, berth(nil, "", "run", "-d", "--keep", "30", "--name", "detached", "--no-aws", "debian13", "sh", "-c", "echo job-output; exit 4"), "run -d").out)
	t.Cleanup(func() { berth(nil, "", "down", "detached") })
	if dn != "detached" {
		t.Errorf("run -d prints the lease name: %q", dn)
	}
	if wr := berth(nil, "", "wait", "detached"); wr.code != 4 {
		t.Errorf("wait: %d", wr.code)
	}
	contains(t, berth(nil, "", "logs", "detached").out, "job-output", "logs of run -d")
	// run --keep leaves the lease for a while
	must(t, berth(nil, "", "run", "--keep", "30", "--name", "kept", "--no-aws", "debian13", "true"), "run --keep")
	t.Cleanup(func() { berth(nil, "", "down", "kept") })
	contains(t, must(t, berth(nil, "", "ps"), "ps").out, "kept", "run --keep leaves the lease")

	// down takes several leases
	must(t, berth(nil, "", "down", "detached", "kept"), "down two leases")
	if out := must(t, berth(nil, "", "ps", "-q"), "ps -q").out; strings.Contains(out, "detached") || strings.Contains(out, "kept") {
		t.Errorf("down ended them: %s", out)
	}
	if _, err := kc.CS.CoreV1().Pods("berth-"+principal).Get(context.Background(), "bad1", metav1.GetOptions{}); err == nil {
		t.Error("a refused lease must not leave a pod")
	}

	// the class restriction: an agent may start alp only, and sees only alp
	agent := principal + "agent"
	berthAs(agent, nil, "", "tier", "ls") // creates the namespace
	ns, _ := kc.CS.CoreV1().Namespaces().Get(context.Background(), "berth-"+agent, metav1.GetOptions{})
	if ns.Labels == nil {
		ns.Labels = map[string]string{}
	}
	ns.Labels["berth/class"] = "agent"
	if _, err := kc.CS.CoreV1().Namespaces().Update(context.Background(), ns, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	contains(t, berthAs(agent, nil, "", "info").out, "class agent", "the agent's class")
	r = berthAs(agent, nil, "", "image", "ls")
	if !strings.Contains(r.out, "alp") || strings.Contains(r.out, "debian13") {
		t.Errorf("the agent's berth image ls must list alp and not debian13:\n%s", r.out)
	}
	if r2 := berthAs(agent, nil, "", "images"); r2.out != r.out {
		t.Errorf("berth images is berth image ls:\n%s\n%s", r2.out, r.out)
	}
	all := berthAs(agent, nil, "", "image", "ls", "--all").out
	contains(t, all, "debian13", "--all lists every image")
	contains(t, all, "no (not for class agent)", "--all says why")
	if r := berthAs(agent, nil, "", "up", "debian13", "--name", "a1", "--no-aws"); r.code == 0 || !strings.Contains(r.err, "image debian13 is not allowed for class 'agent' (images: alp)") {
		t.Errorf("a class-restricted image: %+v", r)
	}
	must(t, berthAs(agent, nil, "", "up", "alp", "--name", "a2", "--no-aws"), "the agent starts its own image")
	t.Cleanup(func() { berthAs(agent, nil, "", "down", "a2") })
	if l, img, _ := pod(agent, "a2"); l["berth/image"] != "alp" || l["berth/tier"] != "other" || img != alpine {
		t.Errorf("agent lease: labels %v image %s", l, img)
	}
}
