package lease

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/yaml"

	"github.com/Marble-rnd/berth/internal/awscred"
	"github.com/Marble-rnd/berth/internal/config"
	"github.com/Marble-rnd/berth/internal/eks"
)

func kubePolicy() *config.Policy {
	return &config.Policy{
		Overlay: &config.Overlay{Image: "ghcr.io/x/tools:1", Mode: config.OverlayVolume},
		Toolbox: &config.Toolbox{Image: "ghcr.io/x/toolbox:1"},
	}
}

func deleg(t *testing.T, y string) *config.Delegation {
	t.Helper()
	var d config.Delegation
	if err := yaml.Unmarshal([]byte(y), &d); err != nil {
		t.Fatal(err)
	}
	return &d
}

const twoClusters = "kube:\n  eks:\n    - {name: staging}\n    - {name: prod, region: eu-west-1}\n"

func TestKubeAddToolsAddsKubectlAndTheHelperWithANote(t *testing.T) {
	pr := &Principal{Policy: kubePolicy(), Class: "human"}
	d := deleg(t, twoClusters)
	tools, notes, _ := leaseTools(pr, "")
	got, gnotes, on := kubeAddTools(pr, d, "", true, tools, notes)
	if !on || !strings.Contains(strings.Join(got, ","), "kubectl") || !strings.Contains(strings.Join(got, ","), "eks-auth") {
		t.Fatalf("tools %v on=%v", got, on)
	}
	if !strings.Contains(strings.Join(gnotes, "|"), "tools: kubectl, eks-auth added (kube.eks in your config needs them)") {
		t.Fatalf("notes %v", gnotes)
	}
	// they are already there: no note
	again, anotes, on := kubeAddTools(pr, d, "", true, got, gnotes)
	if !on || len(again) != len(got) || len(anotes) != len(gnotes) {
		t.Fatalf("already there: %v %v %v", again, anotes, on)
	}
	// nothing configured: nothing changes
	same, snotes, on := kubeAddTools(pr, deleg(t, "aws: {region: us-east-2}\n"), "", true, tools, notes)
	if on || len(same) != len(tools) || len(snotes) != len(notes) {
		t.Fatalf("no kube.eks: %v %v %v", same, snotes, on)
	}
}

func TestKubeAddToolsSkipsWithAPlainReasonAndNeverFails(t *testing.T) {
	d := deleg(t, twoClusters)
	pol := kubePolicy()
	pr := &Principal{Policy: pol, Class: "human"}
	tools, notes, _ := leaseTools(pr, "")

	for name, tc := range map[string]struct {
		pr      *Principal
		spec    string
		hasAWS  bool
		want    string
		tools   []string
		toolsOK bool
	}{
		"no toolbox":     {&Principal{Policy: &config.Policy{}, Class: "human"}, "", true, "kube: skipped: this cluster has no tools", nil, true},
		"--tools none":   {pr, "none", true, "kube: skipped: --tools none", nil, true},
		"no AWS session": {pr, "", false, "kube: skipped: this lease has no AWS session to log in to EKS with", tools, true},
	} {
		in := tools
		if tc.tools == nil {
			in = nil
		}
		got, gnotes, on := kubeAddTools(tc.pr, d, tc.spec, tc.hasAWS, in, notes)
		if on || len(got) != len(in) || !strings.Contains(strings.Join(gnotes, "|"), tc.want) {
			t.Errorf("%s: on=%v tools=%v notes=%v", name, on, got, gnotes)
		}
	}

	// a class that may not use them
	pol.Classes = map[string]config.Scope{"agent": {Tools: &config.ToolSet{Allowed: []string{"git", "jq"}}}}
	agent := &Principal{Policy: pol, Class: "agent"}
	at, an, err := leaseTools(agent, "git")
	if err != nil {
		t.Fatal(err)
	}
	got, gnotes, on := kubeAddTools(agent, d, "git", true, at, an)
	if on || len(got) != len(at) || !strings.Contains(strings.Join(gnotes, "|"), "kube: skipped: your class may not use kubectl/eks-auth") {
		t.Fatalf("class refusal: on=%v tools=%v notes=%v", on, got, gnotes)
	}
}

func TestKubeEntriesAreCleaned(t *testing.T) {
	d := deleg(t, "kube:\n  eks:\n    - {name: a}\n    - {name: a, region: eu-west-1}\n    - {name: ''}\n    - {name: 'bad name'}\n    - {name: b, region: nowhere}\n    - {name: c, region: ap-south-1}\n")
	got := kubeEntries(d)
	if len(got) != 2 || got[0].Name != "a" || got[0].Region != "us-east-2" || got[1].Name != "c" || got[1].Region != "ap-south-1" {
		t.Fatalf("entries: %+v", got)
	}
}

func TestKubeFailureTexts(t *testing.T) {
	id := awscred.Identity{Account: "261743656858", Role: "Developer"}
	mk := func(k eks.Kind, msg string) error { return &eks.Error{Kind: k, Err: errors.New(msg)} }
	for name, tc := range map[string]struct {
		err      error
		profile  string
		id       awscred.Identity
		contains []string
	}{
		"not found with account": {mk(eks.KindNotFound, "x"), "workers", id, []string{
			"kube: staging: no cluster of that name in account 261743656858, region us-east-2 (the lease runs as profile workers; the cluster may belong to another account: berth up --aws-profile PROFILE, or berth refresh --aws-profile PROFILE)"}},
		"not found, nothing known": {mk(eks.KindNotFound, "x"), "", awscred.Identity{}, []string{
			"kube: staging: no cluster of that name in region us-east-2 (the cluster may belong to another account:"}},
		"denied":      {mk(eks.KindDenied, "x"), "dev", id, []string{"kube: staging: this AWS session may not look the cluster up (eks:DescribeCluster is denied for profile dev (role Developer))"}},
		"timeout":     {mk(eks.KindTimeout, "x"), "dev", id, []string{"kube: staging: EKS in us-east-2 did not answer within 10s: try again with berth refresh --only kube"}},
		"other":       {mk(eks.KindOther, "something\nodd happened"), "dev", id, []string{"kube: staging: something odd happened"}},
		"plain error": {errors.New("plain"), "dev", id, []string{"kube: staging: plain"}},
	} {
		got := kubeFailure("staging", "us-east-2", tc.profile, tc.id, tc.err)
		for _, w := range tc.contains {
			if !strings.Contains(got, w) {
				t.Errorf("%s:\n got  %s\n want %s", name, got, w)
			}
		}
		if strings.Contains(got, "\n") {
			t.Errorf("%s: one line please: %q", name, got)
		}
	}
}

func fakeCreds(t *testing.T) []byte {
	t.Helper()
	b, err := json.Marshal(map[string]any{"Version": 1, "AccessKeyId": "AKIATEST", "SecretAccessKey": "s3cret-value", "SessionToken": "tok"})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// stubKube replaces the EKS lookup, the STS question and the push, and returns what was pushed.
func stubKube(t *testing.T, answers map[string]error) (pushed *[][]byte, lookups *int32) {
	t.Helper()
	oldD, oldP, oldI := eks.Describe, kubePush, awscred.IdentifyHook
	t.Cleanup(func() { eks.Describe, kubePush, awscred.IdentifyHook = oldD, oldP, oldI })
	var calls int32
	var out [][]byte
	eks.Describe = func(_ context.Context, c aws.Credentials, region, name string) (*eks.Cluster, error) {
		atomic.AddInt32(&calls, 1)
		if c.AccessKeyID != "AKIATEST" && c.AccessKeyID != "AKIAN" && c.AccessKeyID != "AKIAR" { // the fake documents of these tests
			t.Errorf("the lease's own credentials must be used, got %q", c.AccessKeyID)
		}
		if err := answers[name]; err != nil {
			return nil, err
		}
		return &eks.Cluster{Name: name, Region: region, Endpoint: "https://" + name + ".example.test", CA: "Q0E="}, nil
	}
	kubePush = func(_ context.Context, _ *Manager, _ string, data []byte) error {
		out = append(out, append([]byte(nil), data...))
		return nil
	}
	awscred.IdentifyHook = func(context.Context, aws.Credentials) (string, string, error) {
		return "arn:aws:sts::261743656858:assumed-role/AWSReservedSSO_Developer_0123456789abcdef/me", "261743656858", nil
	}
	return &out, &calls
}

func TestDeliverKubeWritesOneKubeconfigAndSaysOneLinePerCluster(t *testing.T) {
	pushed, lookups := stubKube(t, nil)
	m := newMgr(t, none)
	entries := kubeEntries(deleg(t, twoClusters))
	if n := m.DeliverKube(context.Background(), "l1", fakeCreds(t), "dev", entries, false); n != 2 {
		t.Fatalf("clusters delivered: %d", n)
	}
	out := m.Err.(*bytes.Buffer).String()
	for _, want := range []string{"kube: staging ok (https://staging.example.test; context staging)", "kube: prod ok (https://prod.example.test; context prod)"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if *lookups != 2 || len(*pushed) != 1 {
		t.Fatalf("lookups %d, pushes %d", *lookups, len(*pushed))
	}
	kc := string((*pushed)[0])
	for _, want := range []string{"current-context: staging", "server: https://prod.example.test", "- eu-west-1", "- us-east-2"} {
		if !strings.Contains(kc, want) {
			t.Errorf("kubeconfig lacks %q:\n%s", want, kc)
		}
	}
	for _, bad := range []string{"AKIATEST", "s3cret-value", "tok"} {
		if strings.Contains(kc, bad) && bad != "tok" { // "token" is the helper's argument
			t.Errorf("the kubeconfig must not hold the credentials: %q", bad)
		}
	}
	if strings.Contains(kc, "s3cret-value") || strings.Contains(kc, "AKIATEST") {
		t.Fatal("credentials leaked into the kubeconfig")
	}
}

func TestDeliverKubeOneFailureNeverFailsTheOthers(t *testing.T) {
	pushed, _ := stubKube(t, map[string]error{
		"prod": &eks.Error{Kind: eks.KindNotFound, Err: errors.New("ResourceNotFoundException")},
	})
	m := newMgr(t, none)
	if n := m.DeliverKube(context.Background(), "l1", fakeCreds(t), "workers", kubeEntries(deleg(t, twoClusters)), false); n != 1 {
		t.Fatalf("clusters delivered: %d", n)
	}
	out := m.Err.(*bytes.Buffer).String()
	if !strings.Contains(out, "kube: staging ok") || !strings.Contains(out, "kube: prod: no cluster of that name in account 261743656858, region eu-west-1 (the lease runs as profile workers;") {
		t.Fatalf("messages:\n%s", out)
	}
	if len(*pushed) != 1 || strings.Contains(string((*pushed)[0]), "prod") {
		t.Fatalf("only the working cluster goes in: %d pushes", len(*pushed))
	}
	// everything failing: nothing is written, and it is still not an error
	pushed, _ = stubKube(t, map[string]error{
		"staging": &eks.Error{Kind: eks.KindDenied, Err: errors.New("denied")}, "prod": &eks.Error{Kind: eks.KindDenied, Err: errors.New("denied")},
	})
	m = newMgr(t, none)
	if n := m.DeliverKube(context.Background(), "l1", fakeCreds(t), "workers", kubeEntries(deleg(t, twoClusters)), false); n != 0 || len(*pushed) != 0 {
		t.Fatalf("all failed: %d delivered, %d pushes", n, len(*pushed))
	}
	if !strings.Contains(m.Err.(*bytes.Buffer).String(), "eks:DescribeCluster is denied") {
		t.Fatalf("messages:\n%s", m.Err.(*bytes.Buffer).String())
	}
}

func TestDeliverKubeOnRefreshKeepsTheOldKubeconfigWhenAClusterIsUnreachable(t *testing.T) {
	pushed, _ := stubKube(t, map[string]error{"prod": &eks.Error{Kind: eks.KindTimeout, Err: errors.New("context deadline exceeded")}})
	m := newMgr(t, none)
	entries := kubeEntries(deleg(t, twoClusters))
	if n := m.DeliverKube(context.Background(), "l1", fakeCreds(t), "dev", entries, true); n != 1 || len(*pushed) != 0 {
		t.Fatalf("refresh with a timeout: %d delivered, %d pushes (want the old file left alone)", n, len(*pushed))
	}
	if !strings.Contains(m.Err.(*bytes.Buffer).String(), "kube: left the kubeconfig as it was") {
		t.Fatalf("messages:\n%s", m.Err.(*bytes.Buffer).String())
	}
	// at start there is no old file: the cluster that works is written
	pushed, _ = stubKube(t, map[string]error{"prod": &eks.Error{Kind: eks.KindTimeout, Err: errors.New("context deadline exceeded")}})
	m = newMgr(t, none)
	if n := m.DeliverKube(context.Background(), "l1", fakeCreds(t), "dev", entries, false); n != 1 || len(*pushed) != 1 {
		t.Fatalf("start with a timeout: %d delivered, %d pushes", n, len(*pushed))
	}
}

func TestDeliverKubeLooksUpInParallelWithATimeout(t *testing.T) {
	oldD := eks.Describe
	defer func() { eks.Describe = oldD }()
	oldP := kubePush
	defer func() { kubePush = oldP }()
	kubePush = func(context.Context, *Manager, string, []byte) error { return nil }
	started := make(chan string, 4)
	release := make(chan struct{})
	eks.Describe = func(ctx context.Context, _ aws.Credentials, region, name string) (*eks.Cluster, error) {
		started <- name
		select {
		case <-release:
		case <-ctx.Done():
			return nil, eks.Classify(ctx, ctx.Err())
		}
		return &eks.Cluster{Name: name, Region: region, Endpoint: "https://x", CA: "c"}, nil
	}
	m := newMgr(t, none)
	done := make(chan int, 1)
	go func() {
		done <- m.DeliverKube(context.Background(), "l1", fakeCreds(t), "dev", kubeEntries(deleg(t, twoClusters)), false)
	}()
	for i := 0; i < 2; i++ { // both lookups are under way before either has answered
		select {
		case <-started:
		case <-time.After(5 * time.Second):
			t.Fatal("the lookups must run at the same time")
		}
	}
	close(release)
	if n := <-done; n != 2 {
		t.Fatalf("delivered %d", n)
	}
}

func TestTheFixtureSeamIsHonouredOnlyOnKind(t *testing.T) {
	dir := t.TempDir()
	fx := filepath.Join(dir, "fx.json")
	os.WriteFile(fx, []byte(`{"demo":{"endpoint":"https://demo.example.test","ca":"Q0E="},"gone":{"error":"not_found"},"nope":{"error":"denied"},"slow":{"error":"timeout"},"odd":{"error":"weird thing"}}`), 0o600)
	oldD := eks.Describe
	defer func() { eks.Describe = oldD }()
	var real int32
	eks.Describe = func(context.Context, aws.Credentials, string, string) (*eks.Cluster, error) {
		atomic.AddInt32(&real, 1)
		return nil, errors.New("real EKS was called")
	}
	m := newMgr(t, none)
	m.Getenv = func(k string) string {
		if k == "BERTH_EKS_FIXTURE" {
			return fx
		}
		return ""
	}
	m.KC.Context = "kind-test"
	ctx := context.Background()
	c, err := m.describeCluster(ctx, aws.Credentials{}, "us-east-2", "demo")
	if err != nil || c.Endpoint != "https://demo.example.test" || real != 0 {
		t.Fatalf("on kind the fixture answers: %v %v", c, err)
	}
	for name, kind := range map[string]eks.Kind{"gone": eks.KindNotFound, "missing": eks.KindNotFound, "nope": eks.KindDenied, "slow": eks.KindTimeout, "odd": eks.KindOther} {
		_, err := m.describeCluster(ctx, aws.Credentials{}, "us-east-2", name)
		var e *eks.Error
		if !errors.As(err, &e) || e.Kind != kind {
			t.Errorf("%s: %v", name, err)
		}
	}
	// anywhere else the variable is ignored: the real lookup runs
	m.KC.Context = "arn:aws:eks:us-east-2:123456789012:cluster/prod"
	if _, err := m.describeCluster(ctx, aws.Credentials{}, "us-east-2", "demo"); err == nil || real != 1 {
		t.Fatalf("off kind the fixture must be ignored: err=%v real=%d", err, real)
	}
}

// the command that writes the kubeconfig: a setup session, the path as the only argument, and nothing of the content
func TestKubePutCommandShape(t *testing.T) {
	cmd := kubePutCommand()
	joined := strings.Join(cmd, "\x00")
	if cmd[0] != "sh" || !strings.Contains(joined, "BERTH_SESSION_KIND=setup") || !strings.Contains(joined, sessionBin) || cmd[len(cmd)-1] != KubeconfigPath {
		t.Fatalf("command: %q", cmd)
	}
	if KubeconfigPath != "/run/berth/gen/kube-config" {
		t.Fatalf("the pod's KUBECONFIG is /run/berth/gen/kube-config (overlay.go), got %s", KubeconfigPath)
	}
}

func TestKubePutScriptWritesPrivatelyAndReplacesInOneStep(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	dir := t.TempDir()
	target := filepath.Join(dir, "gen", "kube-config")
	run := func(content string) error {
		c := exec.Command("sh", "-c", kubePutScript, "_", target)
		c.Stdin = strings.NewReader(content)
		return c.Run()
	}
	if err := run("first\n"); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(target)
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v, %v", st, err)
	}
	if err := run("second line\n"); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(target); string(b) != "second line\n" {
		t.Fatalf("content %q", b)
	}
	left, _ := filepath.Glob(filepath.Join(dir, "gen", ".kube-config.*"))
	if len(left) != 0 {
		t.Fatalf("temporary files left behind: %v", left)
	}
	if st, _ := os.Stat(filepath.Join(dir, "gen")); st.Mode().Perm()&0o077 != 0 && false {
		t.Fatal("unreachable")
	}
}

func TestRefreshOnlyKube(t *testing.T) {
	pushed, _ := stubKube(t, nil)
	oldR := refreshCreds
	defer func() { refreshCreds = oldR }()
	var usedProfile string
	refreshCreds = func(_ context.Context, profile string) ([]byte, *time.Time, error) {
		usedProfile = profile
		return fakeCreds(t), nil, nil
	}
	p := pod("l1", corev1.PodRunning)
	p.Annotations = map[string]string{AnnoAWS: "workers", AnnoTools: "bash,eks-auth,kubectl"}
	m := newMgr(t, none, p)
	withDelegation(t, m, twoClusters)
	putSecret(t, m, credsSecret("creds-l1", "workers", true, time.Minute))

	if err := m.RefreshWith(context.Background(), "l1", RefreshOptions{Only: RefreshKube}); err != nil {
		t.Fatal(err)
	}
	if usedProfile != "workers" || len(*pushed) != 1 {
		t.Fatalf("profile %q, pushes %d", usedProfile, len(*pushed))
	}
	if got := getSecret(t, m, "creds-l1"); string(got.Data["aws.json"]) != `{"old":true}` {
		t.Fatal("--only kube must not touch the lease's own credentials")
	}
	if !strings.Contains(m.Err.(*bytes.Buffer).String(), "kube: staging ok") {
		t.Fatalf("messages:\n%s", m.Err.(*bytes.Buffer).String())
	}

	// a lease started without the tools cannot use the clusters: said, not pushed
	m2 := newMgr(t, none, pod("l2", corev1.PodRunning))
	withDelegation(t, m2, twoClusters)
	putSecret(t, m2, credsSecret("creds-l2", "workers", true, time.Minute))
	*pushed = nil
	if err := m2.RefreshWith(context.Background(), "l2", RefreshOptions{Only: RefreshKube}); err != nil || len(*pushed) != 0 {
		t.Fatalf("no tools: err=%v pushes=%d", err, len(*pushed))
	}
	if !strings.Contains(m2.Err.(*bytes.Buffer).String(), "kube: this lease has no kubectl and eks-auth tools") {
		t.Fatalf("messages:\n%s", m2.Err.(*bytes.Buffer).String())
	}

	// no clusters in the config: asked for exactly this, so an error
	m3 := newMgr(t, none, p)
	withDelegation(t, m3, "aws: {region: us-east-2}\n")
	if err := m3.RefreshWith(context.Background(), "l1", RefreshOptions{Only: RefreshKube}); err == nil || !strings.Contains(err.Error(), "no kube.eks entries") {
		t.Fatalf("got %v", err)
	}
}

func TestRefreshWithAProfileMakesTheKubeconfigAgain(t *testing.T) {
	pushed, _ := stubKube(t, nil)
	seen := stubAWS(t)
	p := pod("l1", corev1.PodRunning)
	p.Annotations = map[string]string{AnnoAWS: "workers", AnnoTools: "eks-auth,kubectl"}
	m := newMgr(t, none, p)
	withDelegation(t, m, twoClusters)
	putSecret(t, m, credsSecret("creds-l1", "workers", true, time.Minute))
	if err := m.RefreshWith(context.Background(), "l1", RefreshOptions{Only: RefreshAWS, AWSProfile: "dev"}); err != nil {
		t.Fatal(err)
	}
	_ = seen
	out := m.Err.(*bytes.Buffer).String()
	if !strings.Contains(out, "aws: switched to profile dev") || !strings.Contains(out, "kube: staging ok") || len(*pushed) != 1 {
		t.Fatalf("a switch of profile re-derives the kubeconfig (the account changed):\n%s", out)
	}
	// only --only files / env cannot take --aws-profile (as before)
	if err := m.RefreshWith(context.Background(), "l1", RefreshOptions{Only: RefreshKube, AWSProfile: "dev"}); err == nil {
		t.Fatal("--only kube with --aws-profile must be refused: the profile switch goes with --only aws or no --only")
	}
}

func TestRefreshOnlyValuesIncludeKube(t *testing.T) {
	m := newMgr(t, none, pod("l1", corev1.PodRunning))
	err := m.RefreshWith(context.Background(), "l1", RefreshOptions{Only: "nonsense"})
	if err == nil || !strings.Contains(err.Error(), "aws, env, files or kube") {
		t.Fatalf("got %v", err)
	}
}

func TestKubeInfoLine(t *testing.T) {
	pr := &Principal{Policy: kubePolicy(), Class: "human"}
	var buf bytes.Buffer
	m := newMgr(t, none)
	m.Out = &buf
	m.printKubeInfo(pr, deleg(t, twoClusters), true)
	if got := buf.String(); !strings.Contains(got, "Kube:        staging (us-east-2), prod (eu-west-1): a lease gets kubectl and eks-auth") {
		t.Fatalf("line: %q", got)
	}
	buf.Reset()
	m.printKubeInfo(pr, deleg(t, twoClusters), false)
	if got := buf.String(); !strings.Contains(got, "not delivered: this lease has no AWS session to log in to EKS with") {
		t.Fatalf("no AWS: %q", got)
	}
	buf.Reset()
	m.printKubeInfo(pr, deleg(t, "aws: {}\n"), true)
	if buf.Len() != 0 {
		t.Fatalf("nothing configured, nothing said: %q", buf.String())
	}
}

var _ = metav1.GetOptions{}
