package lease

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/Marble-rnd/berth/internal/awscred"
)

func credsSecret(name, profile string, owned bool, age time.Duration) *corev1.Secret {
	s := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: testNS, CreationTimestamp: metav1.NewTime(time.Now().Add(-age)), Annotations: map[string]string{AnnoAWS: profile}},
		Data:       map[string][]byte{"aws.json": []byte(`{"old":true}`)},
	}
	if owned {
		s.OwnerReferences = []metav1.OwnerReference{{APIVersion: "v1", Kind: "Pod", Name: "l1", UID: "u1"}}
	}
	return s
}

func putSecret(t *testing.T, m *Manager, s *corev1.Secret) {
	t.Helper()
	if _, err := m.KC.CS.CoreV1().Secrets(testNS).Create(context.Background(), s, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
}

func getSecret(t *testing.T, m *Manager, name string) *corev1.Secret {
	t.Helper()
	s, err := m.KC.CS.CoreV1().Secrets(testNS).Get(context.Background(), name, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// the five-minute refresh used to replace the whole Secret: that dropped the owner reference, and the Secret (with an AWS session) outlived the lease
func TestPutCredsKeepsTheOwnerAndTheRestOfTheSecret(t *testing.T) {
	m := newMgr(t, none, pod("l1", corev1.PodRunning))
	s := credsSecret("creds-l1", "workers", true, time.Minute)
	s.Labels = map[string]string{"keep": "me"}
	putSecret(t, m, s)

	if err := m.putCreds(context.Background(), "l1", []byte(`{"new":true}`), ""); err != nil {
		t.Fatal(err)
	}
	got := getSecret(t, m, "creds-l1")
	if string(got.Data["aws.json"]) != `{"new":true}` {
		t.Fatalf("document not replaced: %q", got.Data["aws.json"])
	}
	if len(got.OwnerReferences) != 1 || got.OwnerReferences[0].Name != "l1" || got.Labels["keep"] != "me" || got.Annotations[AnnoAWS] != "workers" {
		t.Fatalf("the rest of the Secret must stay: owner=%v labels=%v annotations=%v", got.OwnerReferences, got.Labels, got.Annotations)
	}
	if err := m.putCreds(context.Background(), "l1", []byte(`{}`), "dev"); err != nil || getSecret(t, m, "creds-l1").Annotations[AnnoAWS] != "dev" {
		t.Fatalf("the profile must be recorded when given: %v", err)
	}
	if err := m.putCreds(context.Background(), "nope", []byte(`{}`), ""); err == nil {
		t.Fatal("a lease without a credentials Secret must be an error")
	}
}

func stubAWS(t *testing.T) (refreshed *[]string) {
	t.Helper()
	oldR, oldF, oldI := resolveCreds, refreshCreds, awscred.IdentifyHook
	t.Cleanup(func() { resolveCreds, refreshCreds, awscred.IdentifyHook = oldR, oldF, oldI })
	var seen []string
	exp := time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)
	resolveCreds = func(_ context.Context, o awscred.Options) (*awscred.Result, error) {
		return &awscred.Result{JSON: []byte(`{"AccessKeyId":"AKIAN","SecretAccessKey":"s","Version":1}`), From: "profile " + o.FlagProfile + " (--aws-profile)", Profile: o.FlagProfile, Expires: &exp}, nil
	}
	refreshCreds = func(_ context.Context, profile string) ([]byte, *time.Time, error) {
		seen = append(seen, profile)
		return []byte(`{"AccessKeyId":"AKIAR","SecretAccessKey":"s","Version":1}`), &exp, nil
	}
	awscred.IdentifyHook = func(context.Context, aws.Credentials) (string, string, error) {
		return "arn:aws:sts::261743656858:assumed-role/AWSReservedSSO_Developer_0123456789abcdef/me", "261743656858", nil
	}
	return &seen
}

func TestRefreshWithAProfileSwitchesTheLeaseAndKeepsItThere(t *testing.T) {
	seen := stubAWS(t)
	p := pod("l1", corev1.PodRunning)
	p.Annotations = map[string]string{AnnoAWS: "workers"}
	m := newMgr(t, none, p)
	putSecret(t, m, credsSecret("creds-l1", "workers", true, time.Minute))

	// a plain refresh reads the profile the lease has
	if err := m.RefreshWith(context.Background(), "l1", RefreshOptions{Only: RefreshAWS}); err != nil {
		t.Fatal(err)
	}
	if len(*seen) != 1 || (*seen)[0] != "workers" {
		t.Fatalf("a refresh must use the lease's profile, used %v", *seen)
	}
	if out := m.Err.(*bytes.Buffer).String(); !strings.Contains(out, "aws: refreshed profile workers, account 261743656858, role Developer, expires 2030-01-02T03:04:05Z") {
		t.Fatalf("refresh message: %q", out)
	}

	// --aws-profile switches it
	m.Err.(*bytes.Buffer).Reset()
	if err := m.RefreshWith(context.Background(), "l1", RefreshOptions{AWSProfile: "dev", Only: RefreshAWS}); err != nil {
		t.Fatal(err)
	}
	got := getSecret(t, m, "creds-l1")
	if got.Annotations[AnnoAWS] != "dev" || !strings.Contains(string(got.Data["aws.json"]), "AKIAN") || len(got.OwnerReferences) != 1 {
		t.Fatalf("the switch must replace the document, record the profile and keep the owner: %v %q %v", got.Annotations, got.Data["aws.json"], got.OwnerReferences)
	}
	if out := m.Err.(*bytes.Buffer).String(); !strings.Contains(out, "aws: switched to profile dev, account 261743656858, role Developer") {
		t.Fatalf("switch message: %q", out)
	}

	// from now on the lease is refreshed from dev, by refresh and by an open shell
	if prof := m.leaseAWSProfile(context.Background(), p); prof != "dev" {
		t.Fatalf("the lease profile is now %q, want dev", prof)
	}
	*seen = nil
	if err := m.refresh(context.Background(), "l1", "workers"); err != nil { // an open shell still holds the profile it started with
		t.Fatal(err)
	}
	if len(*seen) != 1 || (*seen)[0] != "dev" {
		t.Fatalf("the five-minute refresh must follow the switch, used %v", *seen)
	}
	if len(getSecret(t, m, "creds-l1").OwnerReferences) != 1 {
		t.Fatal("the five-minute refresh dropped the owner reference")
	}
}

func TestRefreshAWSProfileOnlyGoesWithTheAWSSession(t *testing.T) {
	stubAWS(t)
	m := newMgr(t, none, pod("l1", corev1.PodRunning))
	if err := m.RefreshWith(context.Background(), "l1", RefreshOptions{Only: RefreshFiles, AWSProfile: "dev"}); err == nil || !strings.Contains(err.Error(), "--aws-profile") {
		t.Fatalf("--only files with --aws-profile must be refused plainly: %v", err)
	}
}

func TestARefreshWithAProfileNeedsALeaseThatHasAWSCredentials(t *testing.T) {
	stubAWS(t)
	m := newMgr(t, none, pod("l1", corev1.PodRunning)) // no creds Secret
	err := m.RefreshWith(context.Background(), "l1", RefreshOptions{AWSProfile: "dev"})
	if err == nil || !strings.Contains(err.Error(), "no delegated AWS session") {
		t.Fatalf("got %v", err)
	}
}

func TestPruneOrphanSecrets(t *testing.T) {
	m := newMgr(t, none, pod("alive", corev1.PodRunning))
	old, young := 2*time.Hour, 2*time.Minute
	for _, s := range []*corev1.Secret{
		credsSecret("creds-gone-old", "workers", false, old),     // orphan, old: removed
		credsSecret("files-gone-old", "workers", false, old),     // same for the other lease Secrets
		credsSecret("env-gone-old", "workers", false, old),       //
		credsSecret("creds-gone-young", "workers", false, young), // a lease being started creates its Secrets before its pod: kept
		credsSecret("creds-owned", "workers", true, old),         // owned: Kubernetes collects it with its pod
		credsSecret("creds-alive", "workers", false, old),        // its pod exists: kept
		credsSecret(SecretsName, "", false, old),                 // the person's stored secrets: not a lease Secret
		credsSecret("other-thing", "", false, old),
	} {
		putSecret(t, m, s)
	}
	m.PruneOrphanSecrets(context.Background())

	have := map[string]bool{}
	list, _ := m.KC.CS.CoreV1().Secrets(testNS).List(context.Background(), metav1.ListOptions{})
	for _, s := range list.Items {
		have[s.Name] = true
	}
	for _, gone := range []string{"creds-gone-old", "files-gone-old", "env-gone-old"} {
		if have[gone] {
			t.Errorf("%s should have been removed", gone)
		}
	}
	for _, kept := range []string{"creds-gone-young", "creds-owned", "creds-alive", SecretsName, "other-thing"} {
		if !have[kept] {
			t.Errorf("%s must be kept", kept)
		}
	}
	if out := m.Err.(*bytes.Buffer).String(); !strings.Contains(out, "cleaned up 3 credential and settings Secrets left behind by ended leases") {
		t.Fatalf("message: %q", out)
	}
	m.Err.(*bytes.Buffer).Reset()
	m.PruneOrphanSecrets(context.Background())
	if out := m.Err.(*bytes.Buffer).String(); out != "" {
		t.Fatalf("nothing left to clean up must print nothing, got %q", out)
	}
}
