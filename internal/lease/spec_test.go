package lease

import (
	"io"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"

	"github.com/Marble-rnd/berth/internal/config"
	"github.com/Marble-rnd/berth/internal/kube"
)

func base() Params {
	return Params{Name: "t1", Tier: "4cores", Who: "vlad", Namespace: "berth-vlad", Image: "img:1", Limits: config.Limits{Grace: 30, Idle: 300, TTL: 28800}}
}

func volumeNames(p *corev1.Pod) map[string]bool {
	m := map[string]bool{}
	for _, v := range p.Spec.Volumes {
		m[v.Name] = true
	}
	return m
}

func envOf(c corev1.Container, name string) (corev1.EnvVar, bool) {
	for _, e := range c.Env {
		if e.Name == name {
			return e, true
		}
	}
	return corev1.EnvVar{}, false
}

func TestPodIsUnprivilegedWithAUserNamespace(t *testing.T) {
	pod, err := BuildPod(base())
	if err != nil {
		t.Fatal(err)
	}
	if pod.Spec.HostUsers == nil || *pod.Spec.HostUsers {
		t.Fatal("hostUsers must be false")
	}
	sc := pod.Spec.Containers[0].SecurityContext
	if sc.Privileged != nil && *sc.Privileged {
		t.Fatal("the lease must not be privileged")
	}
	if *sc.ProcMount != corev1.UnmaskedProcMount || sc.SeccompProfile.Type != corev1.SeccompProfileTypeUnconfined {
		t.Fatal("rootless Docker needs an unmasked /proc and unconfined seccomp")
	}
	if pod.Spec.Containers[0].Command[0] != "/opt/berth/berth-init" {
		t.Fatal("the start command is berth-init")
	}
}

func TestTTLBecomesAKubernetesDeadline(t *testing.T) {
	pod, _ := BuildPod(base())
	if got := *pod.Spec.ActiveDeadlineSeconds; got != 28800+60 {
		t.Fatalf("activeDeadlineSeconds=%d, want ttl+60", got)
	}
	for k, want := range map[string]string{"BERTH_GRACE": "30", "BERTH_IDLE": "300", "BERTH_TTL": "28800"} {
		if e, ok := envOf(pod.Spec.Containers[0], k); !ok || e.Value != want {
			t.Errorf("%s=%q want %s", k, e.Value, want)
		}
	}
}

func TestLocalClusterKeepsRequestsSmallButLimitsFull(t *testing.T) {
	p := base()
	p.Tier = "16cores"
	p.Local = true
	pod, _ := BuildPod(p)
	r := pod.Spec.Containers[0].Resources
	if r.Requests.Cpu().String() != "100m" || r.Limits.Cpu().String() != "15" || r.Limits.Memory().String() != "26Gi" {
		t.Fatalf("requests=%v limits=%v", r.Requests, r.Limits)
	}
	p.Local = false
	pod, _ = BuildPod(p)
	if pod.Spec.Containers[0].Resources.Requests.Cpu().String() != "15" {
		t.Fatal("a real cluster requests the full tier")
	}
	if _, err := BuildPod(Params{Name: "x", Tier: "huge"}); err == nil {
		t.Fatal("unknown tier must fail")
	}
}

func TestHomeIsAVolumeInBothModes(t *testing.T) {
	pod, _ := BuildPod(base())
	var home corev1.Volume
	for _, v := range pod.Spec.Volumes {
		if v.Name == "home" {
			home = v
		}
	}
	if home.EmptyDir == nil {
		t.Fatal("an ephemeral lease has an emptyDir home")
	}
	if pod.Labels[LabelHome] != "false" {
		t.Fatal("label berth/home")
	}
	p := base()
	p.Home = true
	pod, _ = BuildPod(p)
	for _, v := range pod.Spec.Volumes {
		if v.Name == "home" && (v.PersistentVolumeClaim == nil || v.PersistentVolumeClaim.ClaimName != "home") {
			t.Fatal("a --home lease mounts the claim 'home'")
		}
	}
	if pod.Labels[LabelHome] != "true" {
		t.Fatal("label berth/home")
	}
}

func TestOptionalVolumesFollowTheirFlags(t *testing.T) {
	v := volumeNames(mustPod(t, base()))
	for _, n := range []string{"creds", "files", "delegation"} {
		if v[n] {
			t.Errorf("volume %s must not exist without its flag", n)
		}
	}
	p := base()
	p.HasCreds, p.HasFiles, p.HasDelegation = true, true, true
	v = volumeNames(mustPod(t, p))
	for _, n := range []string{"creds", "files", "delegation", "home", "docker-data", "work", "gen", "tun", "docker-config"} {
		if !v[n] {
			t.Errorf("volume %s missing", n)
		}
	}
}

func mustPod(t *testing.T, p Params) *corev1.Pod {
	t.Helper()
	pod, err := BuildPod(p)
	if err != nil {
		t.Fatal(err)
	}
	return pod
}

func TestEnvFromSecretsAndFileVariables(t *testing.T) {
	p := base()
	p.EnvRefs = []EnvRef{{Name: "GITHUB_TOKEN", Secret: "env-t1", Key: "GITHUB_TOKEN"}}
	p.FileEnv = map[string]string{"NPM_CONFIG_USERCONFIG": "npmrc"}
	pod := mustPod(t, p)
	c := pod.Spec.Containers[0]
	e, ok := envOf(c, "GITHUB_TOKEN")
	if !ok || e.ValueFrom == nil || e.ValueFrom.SecretKeyRef.Name != "env-t1" || e.Value != "" {
		t.Fatalf("a secret value must come from a secretKeyRef, never inline: %+v", e)
	}
	if e, _ := envOf(c, "NPM_CONFIG_USERCONFIG"); e.Value != "/run/berth/files/npmrc" {
		t.Fatalf("file variable: %+v", e)
	}
}

func TestLinksReachTheInitContainer(t *testing.T) {
	p := base()
	p.Links = []Link{{Path: "/home/runner/.npmrc", Target: "/run/berth/files/npmrc"}}
	pod := mustPod(t, p)
	e, _ := envOf(pod.Spec.InitContainers[0], "BERTH_LINKS")
	if e.Value != "/home/runner/.npmrc|/run/berth/files/npmrc\n" {
		t.Fatalf("BERTH_LINKS=%q", e.Value)
	}
	if !strings.Contains(pod.Spec.InitContainers[0].Command[2], "is never replaced") {
		t.Fatal("the init script must never replace a real file")
	}
}

func TestDockerConfigAndNames(t *testing.T) {
	cm := DockerConfigMap(base())
	if !strings.Contains(cm.Data["daemon.json"], `"host-gateway-ip":"10.0.2.2"`) || !strings.Contains(cm.Data["daemon.json"], `"storage-driver":"overlay2"`) {
		t.Fatal(cm.Data["daemon.json"])
	}
	if Who("Alice.Smith_X!") != "alice-smith-x" || Namespace("bt") != "berth-bt" {
		t.Fatal("who/namespace")
	}
	if !ValidName("hoho2") || ValidName("Bad_Name") || ValidName("-x") {
		t.Fatal("lease names")
	}
}

func TestQuotaAndPVC(t *testing.T) {
	qt := BuildQuota("berth-x", config.QuotaValues{Pods: "3", CPU: "32", Memory: "64Gi", Storage: "100Gi"})
	if qt.Name != "berth-limits" || qt.Spec.Hard.Pods().Value() != 3 || qt.Spec.Hard.Name(corev1.ResourceLimitsMemory, "").String() != "64Gi" {
		t.Fatalf("%v", qt.Spec.Hard)
	}
	pvc := BuildPVC("berth-x", "", "efs-sc", "ReadWriteMany")
	if pvc.Name != "home" || *pvc.Spec.StorageClassName != "efs-sc" || pvc.Spec.AccessModes[0] != corev1.ReadWriteMany {
		t.Fatalf("%+v", pvc.Spec)
	}
}

func TestWorkDirIsConfigurableAndStaysUnderHome(t *testing.T) {
	mountPath := func(p *corev1.Pod) string {
		for _, m := range p.Spec.Containers[0].VolumeMounts {
			if m.Name == "work" {
				return m.MountPath
			}
		}
		return ""
	}
	pod := mustPod(t, base())
	if mountPath(pod) != DefaultWorkDir {
		t.Fatalf("default work dir: %q", mountPath(pod))
	}
	p := base()
	p.WorkDir = "/home/runner/work/projects"
	pod = mustPod(t, p)
	if mountPath(pod) != "/home/runner/work/projects" {
		t.Fatalf("custom work dir: %q", mountPath(pod))
	}
	if e, _ := envOf(pod.Spec.InitContainers[0], "BERTH_WORKDIR"); e.Value != "/home/runner/work/projects" {
		t.Fatalf("the init step must prepare the same directory: %q", e.Value)
	}
	p.WorkDir = "/work"
	if _, err := BuildPod(p); err == nil {
		t.Fatal("a work directory outside /home/runner must be refused: the init step only prepares paths below it")
	}
}

func TestPodPullsWithThePolicysSecrets(t *testing.T) {
	pod, err := BuildPod(base())
	if err != nil {
		t.Fatal(err)
	}
	if len(pod.Spec.ImagePullSecrets) != 0 {
		t.Fatalf("no pull secret unless the policy lists one: %v", pod.Spec.ImagePullSecrets)
	}
	p := base()
	p.ImagePullSecrets = []string{"berth-pull"}
	pod, err = BuildPod(p)
	if err != nil {
		t.Fatal(err)
	}
	if len(pod.Spec.ImagePullSecrets) != 1 || pod.Spec.ImagePullSecrets[0].Name != "berth-pull" {
		t.Fatalf("imagePullSecrets = %v", pod.Spec.ImagePullSecrets)
	}
}

func TestImageIsTheClustersChoice(t *testing.T) {
	pol, err := config.ParsePolicy([]byte("defaults: {image: reg/policy:1}\nclasses: {agent: {image: reg/agent:1}}\n"))
	if err != nil {
		t.Fatal(err)
	}
	human := &Principal{Class: "human", Policy: pol}
	agent := &Principal{Class: "agent", Policy: pol}

	// a remote cluster: the person's BERTH_IMAGE is not used, and the person is told
	t.Setenv("BERTH_IMAGE", "docker.io/anything")
	m := NewManager(&kube.Client{Context: "arn:aws:eks:us-east-2:1:cluster/x"}, "u", io.Discard, io.Discard)
	if m.Image != "" || !m.ImageEnvIgnored {
		t.Fatalf("remote: Image=%q ignored=%v", m.Image, m.ImageEnvIgnored)
	}
	if img, err := m.ImageFor(human, "tiny"); err != nil || img != "reg/policy:1" {
		t.Errorf("human: %q, %v", img, err)
	}
	if img, _ := m.ImageFor(agent, "tiny"); img != "reg/agent:1" {
		t.Errorf("agent: %q", img)
	}

	// kind: the override tries an image that is not in a policy yet
	k := NewManager(&kube.Client{Context: "kind-berth"}, "u", io.Discard, io.Discard)
	if img, _ := k.ImageFor(human, "tiny"); img != "docker.io/anything" {
		t.Errorf("kind: %q", img)
	}

	// no image anywhere: an error that says where to set it, never a guessed default
	t.Setenv("BERTH_IMAGE", "")
	r := NewManager(&kube.Client{Context: "arn:aws:eks:us-east-2:1:cluster/x"}, "u", io.Discard, io.Discard)
	if _, err := r.ImageFor(&Principal{Class: "human"}, "tiny"); err == nil || !strings.Contains(err.Error(), "image:") {
		t.Errorf("a policy without an image must say so: %v", err)
	}
}

func TestTunDeviceHostPathFollowsThePolicy(t *testing.T) {
	hostPath := func(p Params) string {
		pod, err := BuildPod(p)
		if err != nil {
			t.Fatal(err)
		}
		for _, v := range pod.Spec.Volumes {
			if v.Name == "tun" {
				return v.HostPath.Path
			}
		}
		t.Fatal("no tun volume")
		return ""
	}
	if got := hostPath(base()); got != "/dev/net/tun" {
		t.Errorf("default = %q", got)
	}
	p := base()
	p.TunPath = "/var/lib/berth-dev/net/tun"
	if got := hostPath(p); got != "/var/lib/berth-dev/net/tun" {
		t.Errorf("policy path = %q", got)
	}
	// inside the pod the device is always where Docker expects it
	pod, _ := BuildPod(p)
	for _, m := range pod.Spec.Containers[0].VolumeMounts {
		if m.Name == "tun" && m.MountPath != "/dev/net/tun" {
			t.Errorf("mounted at %q", m.MountPath)
		}
	}
}

func TestThePodTakesItsSizeAndPlacementFromTheTier(t *testing.T) {
	p := base()
	p.Tier = "arm-tiny"
	p.TierDef = config.TierDef{CPU: "2", Memory: "3Gi",
		NodeSelector: map[string]string{"kubernetes.io/arch": "arm64", "berth/lease-node": "true"},
		Tolerations:  []config.Toleration{{Key: "berth/lease", Value: "true", Effect: "NoSchedule"}, {Key: "dedicated", Operator: "Exists"}}}
	pod, err := BuildPod(p)
	if err != nil {
		t.Fatal(err)
	}
	if pod.Spec.NodeSelector["kubernetes.io/arch"] != "arm64" || pod.Spec.NodeSelector["berth/lease-node"] != "true" {
		t.Errorf("nodeSelector = %v", pod.Spec.NodeSelector)
	}
	tol := pod.Spec.Tolerations
	if len(tol) != 2 || tol[0].Operator != corev1.TolerationOpEqual || tol[0].Effect != corev1.TaintEffectNoSchedule || tol[1].Operator != corev1.TolerationOpExists {
		t.Errorf("tolerations = %+v", tol)
	}
	lim := pod.Spec.Containers[0].Resources.Limits
	if lim.Cpu().String() != "2" || lim.Memory().String() != "3Gi" {
		t.Errorf("the tier's own size must be the limit: %v", lim)
	}
}

func TestATierWithoutPlacementAddsNone(t *testing.T) {
	pod, err := BuildPod(base()) // the built-in tier of that name, as before tiers were policy data
	if err != nil {
		t.Fatal(err)
	}
	if len(pod.Spec.NodeSelector) != 0 || len(pod.Spec.Tolerations) != 0 {
		t.Errorf("selector %v tolerations %v", pod.Spec.NodeSelector, pod.Spec.Tolerations)
	}
	p := base()
	p.Tier = "nonexistent"
	if _, err := BuildPod(p); err == nil {
		t.Error("an unknown tier without a definition must be refused")
	}
}

func TestImageIsBoundToTheTier(t *testing.T) {
	pol, err := config.ParsePolicy([]byte("tiers:\n  tiny: {image: reg/tiny:1}\n  arm-tiny: {cpu: '1', memory: 1Gi, image: reg/tiny-arm:1}\ndefaults: {image: reg/default:1}\n"))
	if err != nil {
		t.Fatal(err)
	}
	pr := &Principal{Class: "human", Policy: pol}
	t.Setenv("BERTH_IMAGE", "")
	m := NewManager(&kube.Client{Context: "arn:aws:eks:us-east-2:1:cluster/x"}, "u", io.Discard, io.Discard)
	for tier, want := range map[string]string{"tiny": "reg/tiny:1", "arm-tiny": "reg/tiny-arm:1"} {
		if got, err := m.ImageFor(pr, tier); err != nil || got != want {
			t.Errorf("%s: %q, %v", tier, got, err)
		}
	}
}
