package lease

import (
	"context"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// applyQuota writes the principal's quota. When the cluster manages it (the Helm chart creates the quota and gives the principal no right to
// write it), an existing quota is left alone: the admin's value stands. Without one, the Forbidden error is returned.
func (m *Manager) applyQuota(ctx context.Context, q *corev1.ResourceQuota) error {
	err := m.KC.ApplyQuota(ctx, q)
	if err == nil || !apierrors.IsForbidden(err) {
		return err
	}
	if _, gerr := m.KC.CS.CoreV1().ResourceQuotas(m.NS).Get(ctx, q.Name, metav1.GetOptions{}); gerr == nil {
		return nil
	}
	return err
}
