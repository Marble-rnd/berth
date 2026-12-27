package lease

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestDefaultNameIsYourUserTheImageAndFourCharacters(t *testing.T) {
	re := regexp.MustCompile(`^alice-node26-[a-z0-9]{4}$`)
	for i := 0; i < 20; i++ {
		if n := DefaultName("alice", "node26"); !re.MatchString(n) || !ValidName(n) {
			t.Fatalf("DefaultName = %q", n)
		}
	}
	if DefaultName("alice", "node26") == DefaultName("alice", "node26") {
		t.Error("two default names must differ")
	}
}

func TestDefaultNameStaysAValidLeaseName(t *testing.T) {
	for _, c := range []struct{ who, image, want string }{
		{"jane.doe", "node26", "jane-doe-node26-ab12"},
		{"Jane_Doe", "Py311", "jane-doe-py311-ab12"},
		{"", "node26", "node26-ab12"},
		{"alice", "", "alice-ab12"},
		{strings.Repeat("u", 40), strings.Repeat("i", 60), strings.Repeat("u", 20) + "-" + strings.Repeat("i", 37) + "-ab12"},
		{"bob", strings.Repeat("a-", 40), "bob-" + strings.Repeat("a-", 26) + "a" + "-ab12"},
	} {
		got := defaultName(c.who, c.image, "ab12")
		if got != c.want {
			t.Errorf("defaultName(%q, %q) = %q, want %q", c.who, c.image, got, c.want)
		}
		if !ValidName(got) || len(got) > 63 {
			t.Errorf("defaultName(%q, %q) = %q is not a valid lease name", c.who, c.image, got)
		}
	}
}

func TestEnvPairs(t *testing.T) {
	env := func(k string) string { return map[string]string{"HOME_VAR": "x y"}[k] }
	got, err := EnvPairs([]string{"A=1", "B=", "HOME_VAR", "UNSET"}, env)
	if err != nil || strings.Join(got, "|") != "A=1|B=|HOME_VAR=x y" {
		t.Fatalf("%v %v", got, err)
	}
	if _, err := EnvPairs([]string{"=1"}, env); err == nil {
		t.Error("an -e with no name must be refused")
	}
}

func TestWrapCommandCarriesNoValues(t *testing.T) {
	cmd := []string{"make", "test"}
	if got := WrapCommand(cmd, "", ""); strings.Join(got, " ") != "make test" {
		t.Errorf("nothing to add leaves the command: %v", got)
	}
	got := WrapCommand(cmd, "/tmp/berth-env.abc123", "work/app")
	if got[0] != "sh" || got[3] != "_" || got[4] != "/tmp/berth-env.abc123" || got[5] != "work/app" || strings.Join(got[6:], " ") != "make test" {
		t.Errorf("wrapped: %v", got)
	}
	got = WrapCommand(nil, "", "work")
	// no command: a second berth-session with no command, which opens the lease user's own login shell (the passwd entry); the client guesses nothing
	if got[5] != "work" || strings.Join(got[6:], " ") != sessionBin || strings.Contains(strings.Join(got, " "), "bash") {
		t.Errorf("no command with a directory opens the lease user's login shell there, through berth-session: %v", got)
	}
}

func TestEnvValuesNeverReachAnArgumentList(t *testing.T) {
	pairs := []string{"TOKEN=s3cret value", "Q=it's \"x\"", "NL=a\nb$HOME`id`"}
	argv := strings.Join(WrapCommand([]string{"cmd"}, "/tmp/berth-env.x", "d"), "\x00") + stageScript + wrapScript
	for _, leak := range []string{"s3cret", "it's", "NL="} {
		if strings.Contains(argv, leak) {
			t.Errorf("%q must not be in any argument", leak)
		}
	}
	got := exportLines(pairs)
	want := "export TOKEN='s3cret value'\nexport Q='it'\\''s \"x\"'\nexport NL='a\nb$HOME`id`'\n"
	if got != want {
		t.Errorf("exportLines:\n got %q\nwant %q", got, want)
	}
}

func TestExportLinesSurviveTheShell(t *testing.T) {
	vals := []string{"plain", "with space", "it's", "\"dq\"", "multi\nline", "$HOME `id` $(id) \\ *", ""}
	var pairs []string
	for i, v := range vals {
		pairs = append(pairs, fmt.Sprintf("V%d=%s", i, v))
	}
	script := exportLines(pairs)
	for i := range vals {
		script += fmt.Sprintf("printf %%s \"$V%d\" > out%d\n", i, i)
	}
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "env.sh"), []byte(script), 0o600)
	c := exec.Command("sh", "-c", ". ./env.sh")
	c.Dir = dir
	if out, err := c.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	for i, v := range vals {
		b, _ := os.ReadFile(filepath.Join(dir, fmt.Sprintf("out%d", i)))
		if string(b) != v {
			t.Errorf("value %d: got %q want %q", i, b, v)
		}
	}
}

func TestWrapScriptSourcesAndRemovesTheFile(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "env")
	os.WriteFile(f, []byte(exportLines([]string{"A=1 2"})), 0o600)
	out, err := exec.Command("sh", "-c", wrapScript, "_", f, dir, "sh", "-c", "echo $A").CombinedOutput()
	if err != nil || string(out) != "1 2\n" {
		t.Fatalf("%v %q", err, out)
	}
	if _, err := os.Stat(f); err == nil {
		t.Error("the env file must be removed once sourced")
	}
	os.WriteFile(f, []byte(exportLines([]string{"A=1"})), 0o600)
	if err := exec.Command("sh", "-c", wrapScript, "_", f, dir, "/no/such/command").Run(); err == nil {
		t.Error("a command that cannot start fails")
	}
	if _, err := os.Stat(f); err == nil {
		t.Error("the env file must be removed also when the command fails to start")
	}
}

func TestEnvPairsRejectsBadNames(t *testing.T) {
	for _, bad := range []string{"1A=x", "A-B=x", "A B=x", "=x", "A;rm=x"} {
		if _, err := EnvPairs([]string{bad}, func(string) string { return "" }); err == nil {
			t.Errorf("%q must be refused", bad)
		}
	}
}

func lease(name, image, tier, arch string, phase corev1.PodPhase, age time.Duration, ttl string) *corev1.Pod {
	p := pod(name, phase)
	p.Labels = map[string]string{LabelLease: name, LabelTier: tier, LabelHome: "false"}
	if image != "" {
		p.Labels[LabelImage] = image
	}
	p.CreationTimestamp = metav1.NewTime(time.Now().Add(-age))
	p.Spec.NodeSelector = map[string]string{}
	if arch != "" {
		p.Spec.NodeSelector["kubernetes.io/arch"] = arch
	}
	p.Spec.Containers = []corev1.Container{{Name: "main", Env: []corev1.EnvVar{{Name: "BERTH_TTL", Value: ttl}}}}
	return p
}

func TestPS(t *testing.T) {
	m := newMgr(t, nil,
		lease("alice-node26-ab12", "node26", "x86-4", "amd64", corev1.PodRunning, 30*time.Minute, "7200"),
		lease("alice-py-cd34", "py311", "arm-4", "arm64", corev1.PodPending, 5*time.Second, "7200"),
		lease("old", "node26", "x86-4", "amd64", corev1.PodSucceeded, 3*time.Hour, "7200"),
	)
	out := m.Out.(*bytes.Buffer)
	if err := m.PS(context.Background(), false, false); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	for _, want := range []string{"NAME", "IMAGE", "TIER", "PLATFORM", "STATUS", "AGE", "ENDS", "alice-node26-ab12", "node26", "x86-4", "amd64", "Running", "in 1h", "alice-py-cd34", "arm64", "Starting"} {
		if !strings.Contains(got, want) {
			t.Errorf("berth ps lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "old") || strings.Contains(got, "Completed") {
		t.Errorf("a lease that has ended shows only with -a:\n%s", got)
	}
	out.Reset()
	_ = m.PS(context.Background(), true, false)
	if !strings.Contains(out.String(), "Completed") {
		t.Errorf("-a shows the ended lease:\n%s", out.String())
	}
	out.Reset()
	_ = m.PS(context.Background(), false, true)
	if out.String() != "alice-node26-ab12\nalice-py-cd34\n" {
		t.Errorf("-q prints the names alone, oldest first: %q", out.String())
	}
}

func TestPSWithNoLeases(t *testing.T) {
	m := newMgr(t, nil)
	_ = m.PS(context.Background(), false, false)
	if !strings.Contains(m.Out.(*bytes.Buffer).String(), "no leases") {
		t.Errorf("%q", m.Out.(*bytes.Buffer).String())
	}
}

func homeVolume(t *testing.T, m *Manager) {
	t.Helper()
	if _, err := m.KC.CS.CoreV1().PersistentVolumeClaims(testNS).Create(context.Background(),
		&corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: "home", Namespace: testNS},
			Spec: corev1.PersistentVolumeClaimSpec{Resources: corev1.VolumeResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("1Gi")}}}}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
}

func hasPVC(m *Manager) bool {
	_, err := m.KC.CS.CoreV1().PersistentVolumeClaims(testNS).Get(context.Background(), "home", metav1.GetOptions{})
	return !apierrors.IsNotFound(err)
}

func hasPod(m *Manager, name string) bool {
	_, err := m.KC.CS.CoreV1().Pods(testNS).Get(context.Background(), name, metav1.GetOptions{})
	return !apierrors.IsNotFound(err)
}

func TestDownEndsSeveralLeases(t *testing.T) {
	m := newMgr(t, nil, lease("a", "x", "t", "", corev1.PodRunning, time.Minute, "60"), lease("b", "x", "t", "", corev1.PodRunning, time.Minute, "60"), lease("c", "x", "t", "", corev1.PodRunning, time.Minute, "60"))
	if err := m.Down(context.Background(), []string{"a", "b"}, false, nil); err != nil {
		t.Fatal(err)
	}
	if hasPod(m, "a") || hasPod(m, "b") || !hasPod(m, "c") {
		t.Error("down a b ends those two and leaves c")
	}
	if got := m.Out.(*bytes.Buffer).String(); got != "a\nb\n" {
		t.Errorf("down prints the names it ended: %q", got)
	}
	if err := m.Down(context.Background(), []string{"nope"}, false, nil); err == nil {
		t.Error("an unknown lease is an error")
	}
}

func TestDownVolumesAsksFirst(t *testing.T) {
	m := newMgr(t, nil, lease("h1", "x", "t", "", corev1.PodRunning, time.Minute, "60"))
	homeVolume(t, m)
	var asked string
	no := func(p string) bool { asked = p; return false }
	if err := m.Down(context.Background(), []string{"h1"}, true, no); err == nil || !strings.Contains(err.Error(), "nothing was ended") {
		t.Fatalf("a refusal must stop everything: %v", err)
	}
	if !strings.Contains(asked, "persistent home") || !hasPod(m, "h1") || !hasPVC(m) {
		t.Errorf("after no: asked=%q pod=%v pvc=%v", asked, hasPod(m, "h1"), hasPVC(m))
	}
	yes := func(string) bool { return true }
	if err := m.Down(context.Background(), []string{"h1"}, true, yes); err != nil {
		t.Fatal(err)
	}
	if hasPod(m, "h1") || hasPVC(m) {
		t.Errorf("after yes both are gone: pod=%v pvc=%v", hasPod(m, "h1"), hasPVC(m))
	}
}

func TestDownWithoutVolumesKeepsTheHome(t *testing.T) {
	m := newMgr(t, nil, lease("h1", "x", "t", "", corev1.PodRunning, time.Minute, "60"))
	homeVolume(t, m)
	if err := m.Down(context.Background(), []string{"h1"}, false, nil); err != nil {
		t.Fatal(err)
	}
	if !hasPVC(m) {
		t.Error("berth down alone keeps your home")
	}
}

func TestDownVolumesRefusesWhileAnotherLeaseHoldsTheHome(t *testing.T) {
	other := lease("h2", "x", "t", "", corev1.PodRunning, time.Minute, "60")
	other.Labels[LabelHome] = "true"
	m := newMgr(t, nil, lease("h1", "x", "t", "", corev1.PodRunning, time.Minute, "60"), other)
	homeVolume(t, m)
	err := m.Down(context.Background(), []string{"h1"}, true, func(string) bool { return true })
	if err == nil || !strings.Contains(err.Error(), "h2") || !hasPod(m, "h1") || !hasPVC(m) {
		t.Fatalf("down -v must refuse and delete nothing while h2 uses the home: %v", err)
	}
}

func TestDownVolumesWithNoHome(t *testing.T) {
	m := newMgr(t, nil, lease("a", "x", "t", "", corev1.PodRunning, time.Minute, "60"))
	if err := m.Down(context.Background(), []string{"a"}, true, func(string) bool { t.Error("nothing to ask about"); return false }); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(m.Err.(*bytes.Buffer).String(), "no persistent home") {
		t.Errorf("%q", m.Err.(*bytes.Buffer).String())
	}
}

// ---- image ls, tier ls, info

const showPolicy = `
overlay: {image: "reg/tools@sha256:0123456789abcdef0123456789abcdef", mode: volume}
tiers:
  x86-4: {cpu: "4", memory: 8Gi, node_selector: {kubernetes.io/arch: amd64, berth/lease-node: "true"}, tolerations: [{key: berth/lease, value: "true", effect: NoSchedule}]}
  arm-4: {cpu: "4", memory: 8Gi, node_selector: {kubernetes.io/arch: arm64}}
  x86-16: {cpu: "16", memory: 32Gi}
images:
  node26: {image: "public.ecr.aws/docker/library/node:26-trixie@sha256:92161bd46fb90ae229ff170d73c37f231bb152f52d2264b72b8ac5d00c760f21", tier: x86-4, tiers: [x86-4, arm-4]}
  secret: {image: "reg/secret:1", tier: x86-4, tiers: [x86-4, x86-16]}
defaults: {ttl: 2h, max_ttl: 8h}
classes:
  human: {sudo: allow}
  agent: {allowed_images: [node26], allowed_tiers: [x86-4]}
`

func showManager(t *testing.T) *Manager {
	t.Helper()
	m := newMgr(t, nil)
	if _, err := m.KC.CS.CoreV1().ConfigMaps(PolicyNamespace).Create(context.Background(), &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: PolicyName, Namespace: PolicyNamespace}, Data: map[string]string{"policy.yaml": showPolicy}}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	return m
}

func agent(m *Manager) {
	m.KC.CS.CoreV1().Namespaces().Create(context.Background(), &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: testNS, Labels: map[string]string{LabelClass: "agent", LabelOwner: "ann"}}}, metav1.CreateOptions{})
}

func TestImageListShortensAndFilters(t *testing.T) {
	m := showManager(t)
	if err := m.ImageList(context.Background(), false, false); err != nil {
		t.Fatal(err)
	}
	got := m.Out.(*bytes.Buffer).String()
	for _, want := range []string{"NAME", "DEFAULT TIER", "TIERS", "PLATFORMS", "IMAGE", "node26", "x86-4,arm-4", "amd64,arm64", "node:26-trixie@sha256:92161bd…"} {
		if !strings.Contains(got, want) {
			t.Errorf("image ls lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "public.ecr.aws") || strings.Contains(got, "ALLOWED") {
		t.Errorf("the reference is shortened and ALLOWED shows only with --all:\n%s", got)
	}
	m.Out.(*bytes.Buffer).Reset()
	_ = m.ImageList(context.Background(), false, true)
	if !strings.Contains(m.Out.(*bytes.Buffer).String(), "public.ecr.aws/docker/library/node:26-trixie@sha256:92161bd") {
		t.Errorf("--wide shows the whole reference:\n%s", m.Out.(*bytes.Buffer).String())
	}
}

func TestImageListHidesWhatYourClassMayNotStart(t *testing.T) {
	m := showManager(t)
	agent(m)
	if err := m.ImageList(context.Background(), false, false); err != nil {
		t.Fatal(err)
	}
	got := m.Out.(*bytes.Buffer).String()
	if !strings.Contains(got, "node26") || strings.Contains(got, "secret") {
		t.Errorf("an agent sees node26 and not secret:\n%s", got)
	}
	if strings.Contains(got, "arm-4") {
		t.Errorf("an agent sees only the tiers its class may use:\n%s", got)
	}
	m.Out.(*bytes.Buffer).Reset()
	_ = m.ImageList(context.Background(), true, false)
	got = m.Out.(*bytes.Buffer).String()
	if !strings.Contains(got, "ALLOWED") || !strings.Contains(got, "no (not for class agent)") || !strings.Contains(got, "arm-4") {
		t.Errorf("--all lists the rest, with the reason:\n%s", got)
	}
}

func TestImageInspect(t *testing.T) {
	m := showManager(t)
	if err := m.ImageInspect(context.Background(), "node26"); err != nil {
		t.Fatal(err)
	}
	got := m.Out.(*bytes.Buffer).String()
	for _, want := range []string{"Name:", "node26", "public.ecr.aws/docker/library/node:26-trixie@sha256:92161bd", "Default tier:  x86-4", "You may start: yes (class human)", "arm-4", "arm64", "8Gi"} {
		if !strings.Contains(got, want) {
			t.Errorf("image inspect lacks %q:\n%s", want, got)
		}
	}
	if err := m.ImageInspect(context.Background(), "ghost"); err == nil || !strings.Contains(err.Error(), "unknown image ghost (images: node26, secret)") {
		t.Errorf("%v", err)
	}
}

func TestTierListAndInspect(t *testing.T) {
	m := showManager(t)
	if err := m.TierList(context.Background(), false, false); err != nil {
		t.Fatal(err)
	}
	got := m.Out.(*bytes.Buffer).String()
	for _, want := range []string{"NAME", "PLATFORM", "CPU", "MEMORY", "x86-4", "arm64", "any", "x86-16", "a lease cannot use more"} {
		if !strings.Contains(got, want) {
			t.Errorf("tier ls lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "PLACEMENT") || strings.Contains(got, "berth/lease") {
		t.Errorf("placement shows only with --wide:\n%s", got)
	}
	m.Out.(*bytes.Buffer).Reset()
	_ = m.TierList(context.Background(), false, true)
	if got := m.Out.(*bytes.Buffer).String(); !strings.Contains(got, "PLACEMENT") || !strings.Contains(got, "kubernetes.io/arch=amd64") || !strings.Contains(got, "tolerates berth/lease=true:NoSchedule") {
		t.Errorf("--wide:\n%s", got)
	}
	m.Out.(*bytes.Buffer).Reset()
	if err := m.TierInspect(context.Background(), "x86-4"); err != nil {
		t.Fatal(err)
	}
	if got := m.Out.(*bytes.Buffer).String(); !strings.Contains(got, "4 per lease") || !strings.Contains(got, "Images vetted on it: node26, secret") {
		t.Errorf("tier inspect:\n%s", got)
	}
	if err := m.TierInspect(context.Background(), "ghost"); err == nil || !strings.Contains(err.Error(), "unknown tier ghost") {
		t.Errorf("%v", err)
	}
}

func TestInfoSaysYouAndHowALeaseEnds(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, k := range []string{"AWS_PROFILE", "AWS_ACCESS_KEY_ID", "AWS_CONFIG_FILE", "AWS_SHARED_CREDENTIALS_FILE"} {
		t.Setenv(k, "")
	}
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
	m := showManager(t)
	if err := m.Info(context.Background(), "", false); err != nil {
		t.Fatal(err)
	}
	got := m.Out.(*bytes.Buffer).String()
	for _, want := range []string{"You:", "class human", "Sudo:        allowed (berth up --sudo)", "Overlay:", "Policy:      berth-system/berth-policy",
		"A lease ends 30s after your last shell closes, 5m after it starts if you never open one, and 2h at the latest (you can ask for up to 8h).", "Credentials:"} {
		if !strings.Contains(got, want) {
			t.Errorf("info lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(strings.ToLower(got), "principal") {
		t.Errorf("say you, not principal:\n%s", got)
	}
}

func TestShortImage(t *testing.T) {
	for in, want := range map[string]string{
		"public.ecr.aws/docker/library/node:26-trixie@sha256:92161bd52fb90ae229ff": "node:26-trixie@sha256:92161bd…",
		"docker.io/library/alpine:3.20":                                            "alpine:3.20",
		"ghcr.io/org/app:1.2":                                                      "ghcr.io/org/app:1.2",
		"reg/x@sha256:abc":                                                         "reg/x@sha256:abc",
	} {
		if got := ShortImage(in); got != want {
			t.Errorf("ShortImage(%q) = %q, want %q", in, got, want)
		}
	}
}

// ---- tool ls, tool inspect, info with tools

const toolPolicy = `
overlay: {image: "reg/tools:1", mode: volume}
toolbox: {image: "reg/toolbox@sha256:0123456789abcdef0123456789abcdef"}
tiers: {x86-4: {cpu: "4", memory: 8Gi}}
images: {debian13: {image: "reg/debian:13", tier: x86-4, tiers: [x86-4]}}
classes:
  human: {}
  agent: {tools: {allowed: [git, curl], default: [git]}}
`

func toolsManager(t *testing.T, policy string) *Manager {
	t.Helper()
	m := newMgr(t, nil)
	if _, err := m.KC.CS.CoreV1().ConfigMaps(PolicyNamespace).Create(context.Background(), &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: PolicyName, Namespace: PolicyNamespace}, Data: map[string]string{"policy.yaml": policy}}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestToolListShowsDefaultsAndWhatYourClassMayAsk(t *testing.T) {
	m := toolsManager(t, toolPolicy)
	if err := m.ToolList(context.Background()); err != nil {
		t.Fatal(err)
	}
	got := m.Out.(*bytes.Buffer).String()
	for _, want := range []string{"NAME", "VERSION", "RUNS ON", "DEFAULT", "YOU MAY ASK", "glibc, musl", "nvm", "0.42.0", "kubectl", "--tools SPEC", "reg/toolbox@sha256:0123456…"} {
		if !strings.Contains(got, want) {
			t.Errorf("tool ls lacks %q:\n%s", want, got)
		}
	}
	for _, line := range strings.Split(got, "\n") {
		f := strings.Fields(line)
		switch {
		case len(f) > 4 && f[0] == "nvm" && (f[4] != "on" || f[5] != "yes"):
			t.Errorf("nvm is on by default and allowed for a human: %q", line)
		case len(f) > 4 && f[0] == "kubectl" && (f[4] != "no" || f[5] != "yes"):
			t.Errorf("kubectl is off by default but allowed: %q", line)
		}
	}

	m = toolsManager(t, toolPolicy)
	agent(m) // the agent class: git and curl only, git by default (before the first call, which creates the namespace)
	if err := m.ToolList(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(m.Out.(*bytes.Buffer).String(), "\n") {
		f := strings.Fields(line)
		if len(f) < 6 {
			continue
		}
		switch f[0] {
		case "git":
			if f[4] != "on" || f[5] != "yes" {
				t.Errorf("git is the agent's default: %q", line)
			}
		case "curl":
			if f[4] != "no" || f[5] != "yes" {
				t.Errorf("curl is allowed but not on for an agent: %q", line)
			}
		case "uv", "nvm":
			if f[4] != "no" || f[5] != "no" {
				t.Errorf("%s is neither on nor allowed for an agent: %q", f[0], line)
			}
		}
	}
}

func TestToolListOnAClusterWithoutAToolbox(t *testing.T) {
	m := toolsManager(t, "overlay: {image: reg/tools:1}\ntiers: {x86-4: {cpu: '4', memory: 8Gi}}\nimages: {d: {image: reg/d:1, tier: x86-4, tiers: [x86-4]}}\n")
	if err := m.ToolList(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := m.Out.(*bytes.Buffer).String(); !strings.Contains(got, "no tools") || strings.Contains(got, "NAME") {
		t.Errorf("no toolbox, no table:\n%s", got)
	}
}

func TestToolInspect(t *testing.T) {
	m := toolsManager(t, toolPolicy)
	if err := m.ToolInspect(context.Background(), "nvm"); err != nil {
		t.Fatal(err)
	}
	got := m.Out.(*bytes.Buffer).String()
	for _, want := range []string{"Name:          nvm", "Version:       0.42.0", "Needs:         curl (added with it)", "/opt/berth-tools/nvm", "In your lease: on (--tools -nvm leaves it out)"} {
		if !strings.Contains(got, want) {
			t.Errorf("tool inspect nvm lacks %q:\n%s", want, got)
		}
	}
	if err := m.ToolInspect(context.Background(), "emacs"); err == nil || !strings.Contains(err.Error(), "unknown tool emacs (tools: git, curl") {
		t.Errorf("unknown tool: %v", err)
	}
	m = toolsManager(t, toolPolicy)
	agent(m)
	_ = m.ToolInspect(context.Background(), "uv")
	if !strings.Contains(m.Out.(*bytes.Buffer).String(), "In your lease: not for class agent") {
		t.Errorf("an agent may not ask for uv:\n%s", m.Out.(*bytes.Buffer).String())
	}
}
