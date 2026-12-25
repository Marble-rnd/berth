package lease

import (
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"

	"github.com/Marble-rnd/berth/internal/config"
)

const toolsImage = "ghcr.io/marble-rnd/berth-tools:1.2.3"

func overlayParams(mode string, sudo bool) Params {
	p := base()
	p.Image = "docker.io/library/debian:13"
	p.OverlayImage, p.OverlayMode, p.Sudo = toolsImage, mode, sudo
	return p
}

func volumeByName(p *corev1.Pod, name string) *corev1.Volume {
	for i := range p.Spec.Volumes {
		if p.Spec.Volumes[i].Name == name {
			return &p.Spec.Volumes[i]
		}
	}
	return nil
}

func mountOf(c corev1.Container, name string) *corev1.VolumeMount {
	for i := range c.VolumeMounts {
		if c.VolumeMounts[i].Name == name {
			return &c.VolumeMounts[i]
		}
	}
	return nil
}

func TestOverlayPodShapeInBothModes(t *testing.T) {
	for _, mode := range []string{"volume", "copy"} {
		pod, err := BuildPod(overlayParams(mode, false))
		if err != nil {
			t.Fatal(err)
		}
		if got := len(pod.Spec.InitContainers); got != 2 {
			t.Fatalf("%s: init containers = %d", mode, got)
		}
		ov, prep, main := pod.Spec.InitContainers[0], pod.Spec.InitContainers[1], pod.Spec.Containers[0]
		if ov.Name != InitOverlay || ov.Image != toolsImage || strings.Join(ov.Command, " ") != strings.Join(OverlayInitCommand, " ") {
			t.Errorf("%s: first init = %s %s %v", mode, ov.Name, ov.Image, ov.Command)
		}
		if prep.Name != InitPrepare || prep.Image != "docker.io/library/debian:13" || strings.Join(prep.Command, " ") != strings.Join(OverlayPrepareCommand, " ") {
			t.Errorf("%s: second init = %s %s %v", mode, prep.Name, prep.Image, prep.Command)
		}
		for _, c := range []corev1.Container{ov, prep} {
			if c.SecurityContext == nil || *c.SecurityContext.RunAsUser != 0 {
				t.Errorf("%s: init %s must run as root: it is the only place that edits /etc and sets capabilities", mode, c.Name)
			}
		}
		if main.Image != "docker.io/library/debian:13" || strings.Join(main.Command, " ") != strings.Join(OverlayMainCommand, " ") {
			t.Errorf("%s: main = %s %v", mode, main.Image, main.Command)
		}
		if *main.SecurityContext.RunAsUser != 1001 || *main.SecurityContext.RunAsGroup != 1001 {
			t.Errorf("%s: the main container must run as uid 1001, never root", mode)
		}
		if env, _ := envOf(main, "PATH"); env.Name != "" {
			t.Errorf("%s: the image's own PATH must be kept, not set by berth", mode)
		}
		if envOf2(main, "AWS_CONFIG_FILE") != "/run/berth/gen/aws-config" || envOf2(main, "KUBECONFIG") != "/run/berth/gen/kube-config" {
			t.Errorf("%s: the delivered credentials are read from /run/berth/gen (the overlay's berth-init writes them there)", mode)
		}
		if volumeByName(pod, "docker-config") != nil {
			t.Errorf("%s: the overlay carries the daemon's configuration; no docker-config volume", mode)
		}
		for _, v := range []string{"berth", "etc-overlay", "home", "docker-data", "work", "gen", "tun"} {
			if volumeByName(pod, v) == nil {
				t.Errorf("%s: no %s volume", mode, v)
			}
		}
		for _, sub := range []string{"passwd", "group", "subuid", "subgid"} {
			found := false
			for _, m := range main.VolumeMounts {
				if m.Name == "etc-overlay" && m.SubPath == sub && m.MountPath == "/etc/"+sub {
					found = true
				}
			}
			if !found {
				t.Errorf("%s: /etc/%s is not overlaid", mode, sub)
			}
		}
		snippet := false
		for _, m := range main.VolumeMounts {
			if m.MountPath == "/etc/profile.d/zz-berth.sh" {
				snippet = m.Name == "etc-overlay" && m.SubPath == "zz-berth.sh" && m.ReadOnly
			}
		}
		if !snippet {
			t.Errorf("%s: login shells lose berth's PATH unless /etc/profile.d/zz-berth.sh is mounted read-only from etc-overlay", mode)
		}
		ro, _ := envOf(main, "BERTH_RO")
		tools := volumeByName(pod, "tools")
		if mode == "volume" {
			if tools == nil || tools.Image == nil || tools.Image.Reference != toolsImage || mountOf(main, "tools") == nil || !mountOf(main, "tools").ReadOnly {
				t.Errorf("volume mode: the bundle is a read-only image volume of %s", toolsImage)
			}
			if ro.Value != "/opt/berth-ro/bundle" {
				t.Errorf("volume mode: BERTH_RO = %q", ro.Value)
			}
		} else {
			if tools != nil || mountOf(main, "tools") != nil {
				t.Error("copy mode has no image volume")
			}
			if ro.Value != "/opt/berth" {
				t.Errorf("copy mode: BERTH_RO = %q", ro.Value)
			}
		}
		if m, _ := envOf(ov, "BERTH_MODE"); m.Value != mode {
			t.Errorf("%s: BERTH_MODE = %q", mode, m.Value)
		}
		// what the legacy pod had stays: user namespace, deadline, tun device, unconfined seccomp for the runtime
		if pod.Spec.HostUsers == nil || *pod.Spec.HostUsers || pod.Spec.ActiveDeadlineSeconds == nil || *main.SecurityContext.ProcMount != corev1.UnmaskedProcMount {
			t.Errorf("%s: user namespace, deadline and unmasked /proc", mode)
		}
	}
}

func envOf2(c corev1.Container, name string) string {
	e, _ := envOf(c, name)
	return e.Value
}

func TestOverlaySudoIsAskedNotAssumed(t *testing.T) {
	off, _ := BuildPod(overlayParams("volume", false))
	if envOf2(off.Spec.InitContainers[0], "BERTH_SUDO") != "0" {
		t.Error("sudo off: BERTH_SUDO must be 0")
	}
	if _, ok := off.Annotations[AnnoSudo]; ok {
		t.Error("sudo off: no berth/sudo annotation")
	}
	on, _ := BuildPod(overlayParams("volume", true))
	if envOf2(on.Spec.InitContainers[0], "BERTH_SUDO") != "1" || on.Annotations[AnnoSudo] != "true" {
		t.Error("sudo on: BERTH_SUDO=1 and the berth/sudo annotation, which admission checks against the class")
	}
	if envOf2(on.Spec.Containers[0], "BERTH_SUDO") != "" {
		t.Error("the main container never sees BERTH_SUDO")
	}
}

func TestOverlayPodKeepsWhatALeaseHas(t *testing.T) {
	p := overlayParams("volume", false)
	p.HasCreds, p.HasFiles, p.HasDelegation = true, true, true
	p.Links = []Link{{Path: "/home/runner/.aws/config", Target: "/run/berth/files/aws"}}
	p.WorkDir = "/home/runner/src"
	p.Home = true
	p.TunPath = "/var/lib/berth-dev/net/tun"
	p.ImagePullSecrets = []string{"berth-pull"}
	p.TierDef = config.TierDef{CPU: "2", Memory: "4Gi", NodeSelector: map[string]string{"kubernetes.io/arch": "arm64"},
		Tolerations: []config.Toleration{{Key: "berth/lease", Operator: "Equal", Value: "true", Effect: "NoSchedule"}}}
	pod, err := BuildPod(p)
	if err != nil {
		t.Fatal(err)
	}
	main, prep := pod.Spec.Containers[0], pod.Spec.InitContainers[1]
	for _, v := range []string{"creds", "files", "delegation"} {
		if volumeByName(pod, v) == nil || mountOf(main, v) == nil {
			t.Errorf("%s is not delivered", v)
		}
	}
	if w := mountOf(main, "work"); w == nil || w.MountPath != "/home/runner/src" {
		t.Errorf("work mount = %+v", w)
	}
	if h := volumeByName(pod, "home"); h.PersistentVolumeClaim == nil || h.PersistentVolumeClaim.ClaimName != "home" {
		t.Error("--home is the persistent claim")
	}
	if v := volumeByName(pod, "tun"); v.HostPath.Path != "/var/lib/berth-dev/net/tun" {
		t.Errorf("tun path = %q", v.HostPath.Path)
	}
	if !strings.Contains(envOf2(prep, "BERTH_LINKS"), "/home/runner/.aws/config|/run/berth/files/aws") || envOf2(prep, "BERTH_WORKDIR") != "/home/runner/src" {
		t.Error("berth-prepare gets the links and the work directory (it replaces the legacy init-home step)")
	}
	if mountOf(prep, "work") == nil || mountOf(prep, "work").MountPath != "/home/runner/src" {
		t.Error("berth-prepare must see the work volume to own the directories on the way to it")
	}
	if len(pod.Spec.ImagePullSecrets) != 1 || pod.Spec.NodeSelector["kubernetes.io/arch"] != "arm64" || len(pod.Spec.Tolerations) != 1 {
		t.Error("pull secrets and the tier's placement stay")
	}
	if main.Resources.Limits.Cpu().String() != "2" || main.Resources.Limits.Memory().String() != "4Gi" {
		t.Errorf("limits = %v", main.Resources.Limits)
	}
}

func TestOverlayModeIsValidated(t *testing.T) {
	if _, err := BuildPod(overlayParams("mount", false)); err == nil {
		t.Error("an unknown mode must be refused")
	}
	if pod, err := BuildPod(overlayParams("", false)); err != nil || volumeByName(pod, "tools") == nil {
		t.Errorf("an empty mode is volume: %v", err)
	}
	// no overlay: the older shape, unchanged
	legacy, err := BuildPod(base())
	if err != nil || len(legacy.Spec.InitContainers) != 1 || legacy.Spec.InitContainers[0].Name != "init-home" || volumeByName(legacy, "docker-config") == nil {
		t.Errorf("without an overlay the pod is the baked-in shape: %v", err)
	}
}

func TestSudoRequestIsCheckedBeforeAnythingIsCreated(t *testing.T) {
	pol, _ := config.ParsePolicy([]byte("overlay: {image: " + toolsImage + "}\nclasses: {human: {sudo: allow}, agent: {}}\n"))
	human := &Principal{Class: "human", Policy: pol}
	agent := &Principal{Class: "agent", Policy: pol}
	if err := checkSudoRequest(human, UpOptions{Sudo: true}); err != nil {
		t.Errorf("a class that allows sudo: %v", err)
	}
	if err := checkSudoRequest(agent, UpOptions{Sudo: true}); err == nil || !strings.Contains(err.Error(), "'agent'") {
		t.Errorf("a class without sudo must be refused, naming the class: %v", err)
	}
	if err := checkSudoRequest(agent, UpOptions{}); err != nil {
		t.Errorf("no --sudo, nothing to refuse: %v", err)
	}
	legacy := &Principal{Class: "human", Policy: nil}
	if err := checkSudoRequest(legacy, UpOptions{Sudo: true}); err == nil || !strings.Contains(err.Error(), "overlay") {
		t.Errorf("--sudo without the overlay: %v", err)
	}
}
