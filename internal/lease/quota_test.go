package lease

import (
	"context"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	k8stesting "k8s.io/client-go/testing"

	"github.com/Marble-rnd/berth/internal/config"
)

// forbidQuotaWrites makes the principal unable to write quotas, as with the chart's RBAC.
func forbidQuotaWrites(m *Manager) {
	m.KC.CS.(interface {
		PrependReactor(string, string, k8stesting.ReactionFunc)
	}).PrependReactor("*", "resourcequotas",
		func(a k8stesting.Action) (bool, runtime.Object, error) {
			switch a.GetVerb() {
			case "create", "update", "patch":
				return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: "resourcequotas"}, "berth-limits", nil)
			}
			return false, nil, nil
		})
}

func TestAdminManagedQuotaIsLeftAlone(t *testing.T) {
	m := newMgr(t, nil)
	q := BuildQuota(testNS, config.QuotaValues{Pods: "3", CPU: "32", Memory: "64Gi", Storage: "100Gi"})
	if _, err := m.KC.CS.CoreV1().ResourceQuotas(testNS).Create(context.Background(), q, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	forbidQuotaWrites(m)
	if err := m.applyQuota(context.Background(), q); err != nil {
		t.Fatalf("an existing admin-managed quota must not fail the lease: %v", err)
	}
}

func TestForbiddenQuotaWithoutOneIsAnError(t *testing.T) {
	m := newMgr(t, nil)
	forbidQuotaWrites(m)
	q := BuildQuota(testNS, config.QuotaValues{Pods: "3", CPU: "32", Memory: "64Gi", Storage: "100Gi"})
	if err := m.applyQuota(context.Background(), q); !apierrors.IsForbidden(err) {
		t.Fatalf("with no quota and no right to create one, want Forbidden, got %v", err)
	}
}
