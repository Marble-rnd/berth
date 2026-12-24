package provisioner

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/Marble-rnd/berth/internal/lease"
)

func withPull(t *testing.T, cs *fake.Clientset, token string) {
	t.Helper()
	apply := func(create func() error, update func() error) {
		if err := create(); err != nil {
			if err := update(); err != nil {
				t.Fatal(err)
			}
		}
	}
	cm := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: lease.PolicyName, Namespace: lease.PolicyNamespace},
		Data: map[string]string{"policy.yaml": "image_pull_secrets: [berth-pull]\n"}}
	apply(func() error {
		_, err := cs.CoreV1().ConfigMaps(lease.PolicyNamespace).Create(ctx, cm, metav1.CreateOptions{})
		return err
	},
		func() error {
			_, err := cs.CoreV1().ConfigMaps(lease.PolicyNamespace).Update(ctx, cm, metav1.UpdateOptions{})
			return err
		})
	sec := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "berth-pull", Namespace: lease.PolicyNamespace}, Type: corev1.SecretTypeDockerConfigJson,
		Data: map[string][]byte{corev1.DockerConfigJsonKey: []byte(token)}}
	apply(func() error {
		_, err := cs.CoreV1().Secrets(lease.PolicyNamespace).Create(ctx, sec, metav1.CreateOptions{})
		return err
	},
		func() error {
			_, err := cs.CoreV1().Secrets(lease.PolicyNamespace).Update(ctx, sec, metav1.UpdateOptions{})
			return err
		})
}

func copied(t *testing.T, cs *fake.Clientset, ns string) string {
	t.Helper()
	s, err := cs.CoreV1().Secrets(ns).Get(ctx, "berth-pull", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("%s: %v", ns, err)
	}
	if s.Type != corev1.SecretTypeDockerConfigJson {
		t.Errorf("type = %s", s.Type)
	}
	return string(s.Data[corev1.DockerConfigJsonKey])
}

func TestPullSecretIsCopiedToEveryBerthNamespace(t *testing.T) {
	// one self-service namespace (has a subject) and one the chart made (no subject)
	p, cs := setup(t, nsFor("berth-jane", "jane", "jane@example.com"), nsFor("berth-ann", "ann", ""))
	withPull(t, cs, `{"auths":{}}`)
	for _, n := range []string{"berth-jane", "berth-ann"} {
		if err := p.Reconcile(ctx, n); err != nil {
			t.Fatal(err)
		}
		if got := copied(t, cs, n); got != `{"auths":{}}` {
			t.Errorf("%s: got %q", n, got)
		}
	}
}

func TestPullSecretFollowsRotation(t *testing.T) {
	p, cs := setup(t, nsFor("berth-ann", "ann", ""))
	withPull(t, cs, "old")
	if err := p.Reconcile(ctx, "berth-ann"); err != nil {
		t.Fatal(err)
	}
	withPull(t, cs, "new")
	if err := p.Reconcile(ctx, "berth-ann"); err != nil {
		t.Fatal(err)
	}
	if got := copied(t, cs, "berth-ann"); got != "new" {
		t.Errorf("a rotated credential must reach the namespace; got %q", got)
	}
}

func TestPullSecretNotGivenToAMislabelledNamespace(t *testing.T) {
	// the label says owner "ann" but the namespace is not berth-ann: it must not receive the credential
	p, cs := setup(t, nsFor("payments", "ann", ""))
	withPull(t, cs, "secret")
	if err := p.Reconcile(ctx, "payments"); err != nil {
		t.Fatal(err)
	}
	if _, err := cs.CoreV1().Secrets("payments").Get(ctx, "berth-pull", metav1.GetOptions{}); err == nil {
		t.Fatal("a namespace that is not berth-<owner> received the pull secret")
	}
}

func TestMissingSourceIsRetriedButDoesNotBlockAccess(t *testing.T) {
	p, cs := setup(t, nsFor("berth-jane", "jane", "jane@example.com"))
	cm := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: lease.PolicyName, Namespace: lease.PolicyNamespace},
		Data: map[string]string{"policy.yaml": "image_pull_secrets: [berth-pull]\n"}}
	if _, err := cs.CoreV1().ConfigMaps(lease.PolicyNamespace).Create(ctx, cm, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := p.Reconcile(ctx, "berth-jane"); err == nil {
		t.Fatal("a missing source secret must be an error, so the namespace is retried")
	}
	if _, err := cs.RbacV1().RoleBindings("berth-jane").Get(ctx, UserRoleBinding, metav1.GetOptions{}); err != nil {
		t.Error("the person must still get access while the credential is missing:", err)
	}
}

func TestNoPullSecretsInThePolicyMeansNothingCopied(t *testing.T) {
	p, cs := setup(t, nsFor("berth-ann", "ann", ""))
	if err := p.Reconcile(ctx, "berth-ann"); err != nil {
		t.Fatal(err)
	}
	l, _ := cs.CoreV1().Secrets("berth-ann").List(ctx, metav1.ListOptions{})
	if len(l.Items) != 0 {
		t.Errorf("secrets = %d", len(l.Items))
	}
}

func TestProvisionerGivesItselfWriteAccessInOneNamespaceOnly(t *testing.T) {
	p, cs := setup(t, nsFor("berth-ann", "ann", ""))
	p.Self = "system:serviceaccount:berth-system:berth-provisioner"
	withPull(t, cs, "x")
	if err := p.Reconcile(ctx, "berth-ann"); err != nil {
		t.Fatal(err)
	}
	rb, err := cs.RbacV1().RoleBindings("berth-ann").Get(ctx, PullSyncBinding, metav1.GetOptions{})
	if err != nil || rb.RoleRef.Name != PullSyncRole || rb.Subjects[0].Name != p.Self {
		t.Fatalf("binding = %+v, %v", rb, err)
	}
}
