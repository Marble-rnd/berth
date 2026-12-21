package provisioner

import (
	"context"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/Marble-rnd/berth/internal/lease"
)

var ctx = context.Background()

func nsFor(name, who, subject string) *corev1.Namespace {
	n := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: name, UID: types.UID("uid-" + name),
		Labels: map[string]string{lease.LabelOwner: who}, Annotations: map[string]string{}}}
	if subject != "" {
		n.Annotations[lease.AnnoSubject] = subject
	}
	return n
}

func setup(t *testing.T, objs ...*corev1.Namespace) (*Provisioner, *fake.Clientset) {
	t.Helper()
	cs := fake.NewClientset()
	for _, o := range objs {
		if _, err := cs.CoreV1().Namespaces().Create(ctx, o, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	return &Provisioner{CS: cs, Logf: t.Logf}, cs
}

func TestProvisionsANamespaceItsOwnerCreated(t *testing.T) {
	p, cs := setup(t, nsFor("berth-jane", "jane", "jane@example.com"))
	if err := p.Reconcile(ctx, "berth-jane"); err != nil {
		t.Fatal(err)
	}
	rb, err := cs.RbacV1().RoleBindings("berth-jane").Get(ctx, UserRoleBinding, metav1.GetOptions{})
	if err != nil || rb.RoleRef.Name != DefaultUserRole || len(rb.Subjects) != 1 || rb.Subjects[0].Name != "jane@example.com" || rb.Subjects[0].Kind != "User" {
		t.Fatalf("rolebinding = %+v, %v", rb, err)
	}
	cr, err := cs.RbacV1().ClusterRoles().Get(ctx, "berth-namespace-jane", metav1.GetOptions{})
	if err != nil || cr.Rules[0].ResourceNames[0] != "berth-jane" || cr.Rules[0].Verbs[0] != "get" || len(cr.Rules[0].ResourceNames) != 1 {
		t.Fatalf("clusterrole = %+v, %v", cr, err)
	}
	if len(cr.OwnerReferences) != 1 || cr.OwnerReferences[0].UID != "uid-berth-jane" {
		t.Errorf("the cluster-scoped role must be owned by the namespace so it is collected: %+v", cr.OwnerReferences)
	}
	if _, err := cs.RbacV1().ClusterRoleBindings().Get(ctx, "berth-namespace-jane", metav1.GetOptions{}); err != nil {
		t.Error(err)
	}
	q, err := cs.CoreV1().ResourceQuotas("berth-jane").Get(ctx, lease.QuotaName, metav1.GetOptions{})
	if err != nil || q.Spec.Hard.Pods().Value() != 3 {
		t.Fatalf("starting quota = %+v, %v", q, err)
	}
}

func TestQuotaStartsFromThePolicysHumanClass(t *testing.T) {
	p, cs := setup(t, nsFor("berth-jane", "jane", "jane@example.com"))
	if _, err := cs.CoreV1().ConfigMaps(lease.PolicyNamespace).Create(ctx, &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: lease.PolicyName, Namespace: lease.PolicyNamespace},
		Data:       map[string]string{"policy.yaml": "defaults: {quota: {pods: 5}}\nclasses: {human: {quota: {cpu: 8}}}\n"}}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := p.Reconcile(ctx, "berth-jane"); err != nil {
		t.Fatal(err)
	}
	q, _ := cs.CoreV1().ResourceQuotas("berth-jane").Get(ctx, lease.QuotaName, metav1.GetOptions{})
	if q.Spec.Hard.Pods().Value() != 5 || q.Spec.Hard[corev1.ResourceLimitsCPU] != resource.MustParse("8") {
		t.Fatalf("quota = %v", q.Spec.Hard)
	}
}

func TestNeverOverwritesAnExistingQuota(t *testing.T) {
	p, cs := setup(t, nsFor("berth-jane", "jane", "jane@example.com"))
	existing := lease.BuildQuota("berth-jane", lease.BuiltinQuota)
	existing.Spec.Hard[corev1.ResourcePods] = resource.MustParse("42")
	if _, err := cs.CoreV1().ResourceQuotas("berth-jane").Create(ctx, existing, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := p.Reconcile(ctx, "berth-jane"); err != nil {
		t.Fatal(err)
	}
	q, _ := cs.CoreV1().ResourceQuotas("berth-jane").Get(ctx, lease.QuotaName, metav1.GetOptions{})
	if q.Spec.Hard.Pods().Value() != 42 {
		t.Fatalf("the client's or admin's quota was replaced: %v", q.Spec.Hard)
	}
}

func TestRefusesASubjectThatDoesNotOwnTheName(t *testing.T) {
	for name, n := range map[string]*corev1.Namespace{
		"the name belongs to someone else": nsFor("berth-bob", "bob", "jane@example.com"),
		"the owner label is someone else":  nsFor("berth-jane", "bob", "jane@example.com"),
		"the subject is not an email":      nsFor("berth-jane", "jane", "system:serviceaccount:x:jane"),
		"the name is not berth-<owner>":    nsFor("jane", "jane", "jane@example.com"),
	} {
		t.Run(name, func(t *testing.T) {
			p, cs := setup(t, n)
			if err := p.Reconcile(ctx, n.Name); err != nil {
				t.Fatal(err)
			}
			if rbs, _ := cs.RbacV1().RoleBindings(n.Name).List(ctx, metav1.ListOptions{}); len(rbs.Items) != 0 {
				t.Fatalf("bound %v", rbs.Items[0].Subjects)
			}
			if crb, _ := cs.RbacV1().ClusterRoleBindings().List(ctx, metav1.ListOptions{}); len(crb.Items) != 0 {
				t.Fatal("created a cluster binding")
			}
		})
	}
}

func TestIgnoresNamespacesWithoutASubject(t *testing.T) {
	p, cs := setup(t, nsFor("berth-ann", "ann", ""))
	if err := p.Reconcile(ctx, "berth-ann"); err != nil {
		t.Fatal(err)
	}
	if rbs, _ := cs.RbacV1().RoleBindings("berth-ann").List(ctx, metav1.ListOptions{}); len(rbs.Items) != 0 {
		t.Fatal("touched a chart-managed namespace")
	}
}

func TestRepairsATamperedBindingAndIsIdempotent(t *testing.T) {
	p, cs := setup(t, nsFor("berth-jane", "jane", "jane@example.com"))
	for i := 0; i < 2; i++ {
		if err := p.Reconcile(ctx, "berth-jane"); err != nil {
			t.Fatal(err)
		}
	}
	rb, _ := cs.RbacV1().RoleBindings("berth-jane").Get(ctx, UserRoleBinding, metav1.GetOptions{})
	rb.Subjects = append(rb.Subjects, userSubject("mallory@example.com"))
	if _, err := cs.RbacV1().RoleBindings("berth-jane").Update(ctx, rb, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := p.Reconcile(ctx, "berth-jane"); err != nil {
		t.Fatal(err)
	}
	rb, _ = cs.RbacV1().RoleBindings("berth-jane").Get(ctx, UserRoleBinding, metav1.GetOptions{})
	if len(rb.Subjects) != 1 || rb.Subjects[0].Name != "jane@example.com" {
		t.Fatalf("subjects = %+v", rb.Subjects)
	}
}

func TestAGoneNamespaceIsNotAnError(t *testing.T) {
	p, _ := setup(t)
	if err := p.Reconcile(ctx, "berth-nobody"); err != nil {
		t.Fatal(err)
	}
}

func TestRunProvisionsNamespacesAsTheyAppear(t *testing.T) {
	p, cs := setup(t)
	c, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- p.Run(c, time.Hour) }()
	time.Sleep(300 * time.Millisecond)
	if _, err := cs.CoreV1().Namespaces().Create(ctx, nsFor("berth-jane", "jane", "jane@example.com"), metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := cs.RbacV1().RoleBindings("berth-jane").Get(ctx, UserRoleBinding, metav1.GetOptions{}); err == nil {
			break
		} else if !apierrors.IsNotFound(err) || time.Now().After(deadline) {
			t.Fatalf("not provisioned: %v", err)
		}
		time.Sleep(50 * time.Millisecond)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not stop when its context ended")
	}
}
