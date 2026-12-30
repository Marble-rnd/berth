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

const toolboxImage = "ghcr.io/marble-rnd/berth-toolbox:1.2.3"

func TestToolsAreMountedOneByOneFromTheToolbox(t *testing.T) {
	p := overlayParams("volume", false)
	p.ToolboxImage, p.Tools = toolboxImage, []string{"git", "nvm", "uv"}
	pod, err := BuildPod(p)
	if err != nil {
		t.Fatal(err)
	}
	v := volumeByName(pod, "toolbox")
	if v == nil || v.Image == nil || v.Image.Reference != toolboxImage {
		t.Fatalf("the toolbox is an image volume of the toolbox image: %+v", v)
	}
	main := pod.Spec.Containers[0]
	var got []string
	for _, m := range main.VolumeMounts {
		if m.Name != "toolbox" {
			continue
		}
		name := strings.TrimPrefix(m.MountPath, "/opt/berth-tools/")
		if m.SubPath != "tools/"+name || !m.ReadOnly || name == m.MountPath {
			t.Errorf("tool mount %+v: want /opt/berth-tools/NAME from subPath tools/NAME, read-only", m)
		}
		got = append(got, name)
	}
	if strings.Join(got, ",") != "git,nvm,uv" {
		t.Errorf("mounted tools = %v", got)
	}
	if pod.Annotations[AnnoTools] != "git,nvm,uv" {
		t.Errorf("annotation %q", pod.Annotations[AnnoTools])
	}
	// only the main container sees the tools: the init containers run before them and need none
	for _, ic := range pod.Spec.InitContainers {
		if mountOf(ic, "toolbox") != nil {
			t.Errorf("init container %s must not mount the toolbox", ic.Name)
		}
	}
}

func TestNoToolsNoToolbox(t *testing.T) {
	p := overlayParams("volume", false)
	p.ToolboxImage = toolboxImage // configured, but this lease asked for none
	pod, err := BuildPod(p)
	if err != nil {
		t.Fatal(err)
	}
	if volumeByName(pod, "toolbox") != nil || mountOf(pod.Spec.Containers[0], "toolbox") != nil {
		t.Error("a lease with no tools has no toolbox volume and no tool mounts")
	}
	if _, ok := pod.Annotations[AnnoTools]; ok {
		t.Error("no tools: no annotation")
	}
}

func TestToolsNeedTheOverlayInVolumeModeAndAToolbox(t *testing.T) {
	p := overlayParams("copy", false)
	p.ToolboxImage, p.Tools = toolboxImage, []string{"git"}
	if _, err := BuildPod(p); err == nil || !strings.Contains(err.Error(), "volume mode") {
		t.Errorf("copy mode: %v", err)
	}
	p = overlayParams("volume", false)
	p.Tools = []string{"git"}
	if _, err := BuildPod(p); err == nil || !strings.Contains(err.Error(), "no toolbox image") {
		t.Errorf("no toolbox image: %v", err)
	}
	p.ToolboxImage, p.Tools = toolboxImage, []string{"../etc"}
	if _, err := BuildPod(p); err == nil {
		t.Error("a tool name is checked before it becomes a path")
	}
}

func TestLeaseToolsFollowTheClassAndThePolicy(t *testing.T) {
	pol, err := config.ParsePolicy([]byte(`
overlay: {image: o:1}
toolbox: {image: t:1}
classes:
  agent: {tools: {allowed: [git, curl], default: [git]}}
`))
	if err != nil {
		t.Fatal(err)
	}
	human, agent := &Principal{Class: "human", Policy: pol}, &Principal{Class: "agent", Policy: pol}
	if got, _, err := leaseTools(human, ""); err != nil || strings.Join(got, ",") != "bash,curl,git,htop,jq,micro,nano,nvm,rsync,ssh,uv,vim,yq,zsh" {
		t.Errorf("human default: %v %v", got, err)
	}
	if got, _, err := leaseTools(agent, ""); err != nil || strings.Join(got, ",") != "git" {
		t.Errorf("agent default: %v %v", got, err)
	}
	if _, _, err := leaseTools(agent, "git,uv"); err == nil || !strings.Contains(err.Error(), "not allowed for your class") {
		t.Errorf("agent asks uv: %v", err)
	}
	if got, _, err := leaseTools(human, "none"); err != nil || len(got) != 0 {
		t.Errorf("none: %v %v", got, err)
	}
	// a cluster with no toolbox: nothing to ask for, and a clear message when you do
	plain := &Principal{Class: "human", Policy: mustPolicy(t, "overlay: {image: o:1}\n")}
	if got, _, err := leaseTools(plain, ""); err != nil || got != nil {
		t.Errorf("no toolbox, no ask: %v %v", got, err)
	}
	if _, _, err := leaseTools(plain, "git"); err == nil || !strings.Contains(err.Error(), "no tools") {
		t.Errorf("no toolbox, tools asked: %v", err)
	}
	if got, _, err := leaseTools(&Principal{Class: "human"}, "none"); err != nil || got != nil {
		t.Errorf("no policy at all, none: %v %v", got, err)
	}
}

func mustPolicy(t *testing.T, raw string) *config.Policy {
	t.Helper()
	p, err := config.ParsePolicy([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestShellChoiceReachesBerthPrepareAndTheAnnotation(t *testing.T) {
	p := overlayParams("volume", false)
	p.ToolboxImage, p.Tools, p.Shell = toolboxImage, []string{"git", "zsh"}, "zsh"
	pod, err := BuildPod(p)
	if err != nil {
		t.Fatal(err)
	}
	if pod.Annotations[AnnoShell] != "zsh" {
		t.Errorf("annotation %q", pod.Annotations[AnnoShell])
	}
	env := map[string]string{}
	for _, e := range pod.Spec.InitContainers[1].Env {
		if e.ValueFrom != nil {
			t.Errorf("berth-prepare env %s must be a literal", e.Name)
		}
		env[e.Name] = e.Value
	}
	if env["BERTH_SHELL"] != "zsh" || env["BERTH_TOOLS"] != "git,zsh" {
		t.Errorf("berth-prepare env %v", env)
	}
	// berth-overlay (the first init container) and the main container get none of it
	for _, c := range append([]corev1.Container{pod.Spec.InitContainers[0]}, pod.Spec.Containers...) {
		for _, e := range c.Env {
			if e.Name == "BERTH_SHELL" || e.Name == "BERTH_TOOLS" {
				t.Errorf("%s must not carry %s", c.Name, e.Name)
			}
		}
	}
}

func TestNoShellChoiceMeansNoAnnotationAndNoShellEnv(t *testing.T) {
	p := overlayParams("volume", false)
	pod, err := BuildPod(p)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := pod.Annotations[AnnoShell]; ok {
		t.Error("no choice, no annotation")
	}
	for _, e := range pod.Spec.InitContainers[1].Env {
		if e.Name == "BERTH_SHELL" || e.Name == "BERTH_TOOLS" {
			t.Errorf("unexpected %s", e.Name)
		}
	}
}

func TestShellNameIsCheckedBeforeAPodIsBuilt(t *testing.T) {
	p := overlayParams("volume", false)
	p.Shell = "/bin/zsh"
	if _, err := BuildPod(p); err == nil || !strings.Contains(err.Error(), "must be one of bash, zsh, sh") {
		t.Errorf("a path is not a shell name: %v", err)
	}
}

func TestLeaseShellDecisions(t *testing.T) {
	var notes strings.Builder
	m := &Manager{Out: &notes, Err: &notes, Getenv: func(string) string { return "" }}
	withOverlay := &Principal{Class: "human", Policy: mustPolicy(t, "overlay: {image: o:1}\ntoolbox: {image: t:1}\n")}
	noOverlay := &Principal{Class: "human", Policy: mustPolicy(t, "tiers: {a: {cpu: '1', memory: 1Gi}}\n")}
	cfg := func(s string) *config.Delegation { return &config.Delegation{Shell: s} }

	// nothing asked: the lease decides, and nothing is said
	if got, err := m.leaseShell(withOverlay, UpOptions{}, cfg(""), nil); err != nil || got != "" || notes.Len() != 0 {
		t.Errorf("default: %q %v %q", got, err, notes.String())
	}
	// the flag beats the config; a tool-provided shell asked for with the tool on says nothing
	if got, err := m.leaseShell(withOverlay, UpOptions{Shell: "sh"}, cfg("zsh"), []string{"zsh"}); err != nil || got != "sh" || notes.Len() != 0 {
		t.Errorf("flag over config: %q %v %q", got, err, notes.String())
	}
	if got, err := m.leaseShell(withOverlay, UpOptions{}, cfg("zsh"), []string{"zsh"}); err != nil || got != "zsh" || notes.Len() != 0 {
		t.Errorf("config zsh with the tool: %q %v %q", got, err, notes.String())
	}
	// zsh asked, the lease has no zsh tool: allowed (the image may have it), with a note about --tools
	notes.Reset()
	if got, err := m.leaseShell(withOverlay, UpOptions{}, cfg("zsh"), []string{"git"}); err != nil || got != "zsh" || !strings.Contains(notes.String(), "--tools +zsh") {
		t.Errorf("zsh without the tool: %q %v %q", got, err, notes.String())
	}
	// a bad flag is an error; a bad config value is only a note, and the default is used
	notes.Reset()
	if _, err := m.leaseShell(withOverlay, UpOptions{Shell: "fish"}, cfg(""), nil); err == nil {
		t.Error("--shell fish must be refused")
	}
	if got, err := m.leaseShell(withOverlay, UpOptions{}, cfg("fish"), nil); err != nil || got != "" || !strings.Contains(notes.String(), "using the default shell") {
		t.Errorf("bad config: %q %v %q", got, err, notes.String())
	}
	// no overlay: the flag is refused (it cannot work), the config is a note
	notes.Reset()
	if _, err := m.leaseShell(noOverlay, UpOptions{Shell: "zsh"}, cfg(""), nil); err == nil || !strings.Contains(err.Error(), "needs the overlay") {
		t.Errorf("no overlay, flag: %v", err)
	}
	if got, err := m.leaseShell(noOverlay, UpOptions{}, cfg("zsh"), nil); err != nil || got != "" || !strings.Contains(notes.String(), "no overlay") {
		t.Errorf("no overlay, config: %q %v %q", got, err, notes.String())
	}
}
