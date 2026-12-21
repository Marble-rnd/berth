package lease

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	authv1 "k8s.io/api/authentication/v1"
	authzv1 "k8s.io/api/authorization/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	k8stesting "k8s.io/client-go/testing"
)

func TestSubjectName(t *testing.T) {
	for in, want := range map[string]string{
		"jane@example.com":     "jane",
		"Jane.Doe@Example.com": "jane-doe",
		"jane_doe@example.com": "jane-doe",
		"a@b":                  "a",
		"j2-x@example.com":     "j2-x",
	} {
		if got, err := SubjectName(in); err != nil || got != want {
			t.Errorf("SubjectName(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{"kubernetes-admin", "system:serviceaccount:ci:bot", "jane+x@example.com", "-jane@example.com", "jane-@example.com", "@example.com", "ünï@example.com", strings.Repeat("a", 57) + "@example.com"} {
		if got, err := SubjectName(bad); err == nil {
			t.Errorf("SubjectName(%q) = %q, want an error", bad, got)
		}
	}
	if got, err := SubjectName(strings.Repeat("a", 56) + "@example.com"); err != nil || len(Namespace(got)) != 62 {
		t.Errorf("56 characters is the longest name that fits: %q %v", got, err)
	}
}

func whoami(m *Manager, user string, groups ...string) {
	m.KC.CS.(interface {
		PrependReactor(string, string, k8stesting.ReactionFunc)
	}).PrependReactor("create", "selfsubjectreviews",
		func(k8stesting.Action) (bool, runtime.Object, error) {
			return true, &authv1.SelfSubjectReview{Status: authv1.SelfSubjectReviewStatus{UserInfo: authv1.UserInfo{Username: user, Groups: groups}}}, nil
		})
}

func TestIdentifyNamesTheNamespaceAfterAnEmail(t *testing.T) {
	m := newMgr(t, nil)
	whoami(m, "Jane.Doe@example.com", "berth-users", "system:authenticated")
	if err := m.Identify(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if m.Who != "jane-doe" || m.NS != "berth-jane-doe" || m.Subject != "Jane.Doe@example.com" || len(m.Groups) != 2 {
		t.Fatalf("got who=%q ns=%q subject=%q groups=%v", m.Who, m.NS, m.Subject, m.Groups)
	}
}

func TestBerthUserStillWinsButTheSubjectIsKept(t *testing.T) {
	m := newMgr(t, nil)
	before := m.NS
	whoami(m, "jane@example.com")
	if err := m.Identify(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	if m.NS != before || m.Subject != "jane@example.com" {
		t.Fatalf("ns=%q subject=%q", m.NS, m.Subject)
	}
}

func TestAdminsAndServiceAccountsKeepTheirName(t *testing.T) {
	for _, u := range []string{"kubernetes-admin", "system:serviceaccount:ci:bot"} {
		m := newMgr(t, nil)
		before := m.NS
		whoami(m, u, "system:masters")
		if err := m.Identify(context.Background(), false); err != nil {
			t.Fatal(err)
		}
		if m.NS != before || m.Subject != "" || len(m.Groups) != 1 {
			t.Errorf("%s: ns=%q subject=%q groups=%v", u, m.NS, m.Subject, m.Groups)
		}
	}
}

func TestAnEmailThatCannotNameANamespaceIsRefused(t *testing.T) {
	m := newMgr(t, nil)
	whoami(m, "jane+test@example.com")
	if err := m.Identify(context.Background(), false); err == nil || !strings.Contains(err.Error(), "cannot name a namespace") {
		t.Fatalf("got %v", err)
	}
}

func TestAClusterThatCannotAnswerLeavesTheNameAlone(t *testing.T) {
	m := newMgr(t, nil)
	before := m.NS
	m.KC.CS.(interface {
		PrependReactor(string, string, k8stesting.ReactionFunc)
	}).PrependReactor("create", "selfsubjectreviews",
		func(k8stesting.Action) (bool, runtime.Object, error) {
			return true, nil, apierrors.NewNotFound(schema.GroupResource{Resource: "selfsubjectreviews"}, "")
		})
	if err := m.Identify(context.Background(), false); err != nil || m.NS != before || m.Subject != "" {
		t.Fatalf("err=%v ns=%q subject=%q", err, m.NS, m.Subject)
	}
}

// the person may create a namespace but not read it until the provisioner has bound them
func TestNewNamespaceCarriesTheSubjectAndWaitsForTheProvisioner(t *testing.T) {
	m := newMgr(t, nil)
	m.Subject, m.Who, m.NS = "jane@example.com", "jane", "berth-jane"
	cs := m.KC.CS.(interface {
		PrependReactor(string, string, k8stesting.ReactionFunc)
	})
	cs.PrependReactor("get", "namespaces", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: "namespaces"}, "berth-jane", nil)
	})
	var calls atomic.Int32
	cs.PrependReactor("create", "selfsubjectaccessreviews", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, &authzv1.SelfSubjectAccessReview{Status: authzv1.SubjectAccessReviewStatus{Allowed: calls.Add(1) > 2}}, nil
	})
	start := time.Now()
	if err := m.ensureNamespace(context.Background()); err != nil {
		t.Fatal(err)
	}
	if calls.Load() < 3 || time.Since(start) < 500*time.Millisecond {
		t.Fatalf("it did not wait for access: %d checks in %s", calls.Load(), time.Since(start))
	}
	list, err := m.KC.CS.CoreV1().Namespaces().List(context.Background(), metav1.ListOptions{}) // Get is forbidden in this test
	if err != nil || len(list.Items) != 1 {
		t.Fatalf("namespaces: %v %v", list, err)
	}
	if ns := list.Items[0]; ns.Name != "berth-jane" || ns.Annotations[AnnoSubject] != "jane@example.com" || ns.Labels[LabelOwner] != "jane" {
		t.Fatalf("namespace = %+v", ns)
	}
}
