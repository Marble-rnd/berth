//go:build e2e

package e2e

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/Marble-rnd/berth/internal/kube"
	"github.com/Marble-rnd/berth/internal/lease"
)

// legacyOverlay turns the older tests into overlay-mode tests when BERTH_TOOLS names a berth-tools image: the lease image (BERTH_IMAGE) can then be any
// stock image, such as debian:13, with berth added at the start.
func legacyOverlay() string {
	if t := os.Getenv("BERTH_TOOLS"); t != "" {
		return "overlay: {image: " + t + "}\n"
	}
	return ""
}

// legacyPolicy is the policy the older tests run under: no images, the built-in tiers, and an agent class that may not use tiny.
var legacyPolicy = legacyOverlay() + `
defaults:
  grace: 30s
  idle: 5m
  ttl: 8h
  max_grace: 10m
  max_idle: 30m
  max_ttl: 12h
  quota: { pods: 3, cpu: 32, memory: 64Gi, storage: 100Gi }
classes:
  human: {}
  agent:
    allowed_tiers: [4cores, 16cores]
    quota: { pods: 10, cpu: 64, memory: 128Gi, storage: 50Gi }
`

// setPolicy stores a policy with `berth admin policy apply` (the cluster's admin credentials, as the tests use) and returns a function that puts back what
// was there before: the old policy, or none.
func setPolicy(t testing.TB, raw string) (restore func()) {
	t.Helper()
	kc, err := kube.New(kubeCtx)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	old, had, err := kc.ConfigMapValue(ctx, lease.PolicyNamespace, lease.PolicyName, "policy.yaml")
	if err != nil {
		t.Fatal(err)
	}
	f := filepath.Join(t.TempDir(), "policy.yaml")
	if err := os.WriteFile(f, []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}
	if r := berth(nil, "", "admin", "policy", "apply", f); r.code != 0 {
		t.Fatalf("policy apply failed: %s %s", r.out, r.err)
	}
	return func() {
		if had {
			kc.ApplyConfigMap(ctx, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: lease.PolicyName, Namespace: lease.PolicyNamespace}, Data: map[string]string{"policy.yaml": old}})
			return
		}
		if err := kc.CS.CoreV1().ConfigMaps(lease.PolicyNamespace).Delete(ctx, lease.PolicyName, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
			t.Logf("could not remove the test policy: %v", err)
		}
	}
}
