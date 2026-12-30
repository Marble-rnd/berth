package lease

import (
	"context"
	"fmt"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/Marble-rnd/berth/internal/awscred"
)

// seams for the tests: the SDK resolves profiles from the person's AWS configuration
var (
	resolveCreds = awscred.Resolve
	refreshCreds = awscred.Refresh
)

// identityText is ", account 261743656858, role Developer" after a profile in a message, or "" when AWS would not say.
func identityText(id awscred.Identity) string {
	if s := id.String(); s != "" {
		return ", " + s
	}
	return ""
}

// leaseAWSProfile is the profile a running lease is kept fresh from: the one recorded on its credentials Secret (berth refresh --aws-profile changes
// it), else the one the pod started with.
func (m *Manager) leaseAWSProfile(ctx context.Context, pod *corev1.Pod) string {
	if s, err := m.KC.CS.CoreV1().Secrets(m.NS).Get(ctx, "creds-"+pod.Name, metav1.GetOptions{}); err == nil {
		if p := s.Annotations[AnnoAWS]; p != "" {
			return p
		}
	}
	return pod.Annotations[AnnoAWS]
}

// putCreds replaces the credential document of a lease and, when profile is not empty, the profile recorded with it. It reads the Secret and updates
// that object, so everything else on it stays: above all the owner reference to the pod. Replacing the Secret as a new object would drop the owner,
// and the Secret (with its AWS session) would then outlive the lease.
func (m *Manager) putCreds(ctx context.Context, lease string, doc []byte, profile string) error {
	api := m.KC.CS.CoreV1().Secrets(m.NS)
	s, err := api.Get(ctx, "creds-"+lease, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return fmt.Errorf("lease %s has no credentials Secret", lease)
	}
	if err != nil {
		return err
	}
	s.Data = map[string][]byte{"aws.json": doc}
	if profile != "" {
		if s.Annotations == nil {
			s.Annotations = map[string]string{}
		}
		s.Annotations[AnnoAWS] = profile
	}
	_, err = api.Update(ctx, s, metav1.UpdateOptions{})
	return err
}

// orphanAge is how old a lease's Secret must be before it counts as left behind: a lease being started creates its Secrets before its pod.
const orphanAge = 15 * time.Minute

var leaseSecretPrefixes = []string{"creds-", "files-", "env-"}

// PruneOrphanSecrets deletes the credentials, files and environment Secrets of leases that no longer exist and that nothing will collect: Secrets with
// no owner, no pod of that name, and older than 15 minutes. (Secrets owned by their pod are collected by Kubernetes when the pod goes.) A version of berth
// that replaced the credentials Secret every five minutes while a shell was open dropped that owner, so Secrets with live AWS sessions could stay behind.
// It says what it did in one line and never fails the command that called it.
func (m *Manager) PruneOrphanSecrets(ctx context.Context) {
	secrets, err := m.KC.CS.CoreV1().Secrets(m.NS).List(ctx, metav1.ListOptions{})
	if err != nil {
		return
	}
	pods, err := m.KC.CS.CoreV1().Pods(m.NS).List(ctx, metav1.ListOptions{})
	if err != nil {
		return
	}
	live := map[string]bool{}
	for i := range pods.Items {
		live[pods.Items[i].Name] = true
	}
	now := m.now()
	var gone []string
	for i := range secrets.Items {
		s := &secrets.Items[i]
		lease := ""
		for _, pre := range leaseSecretPrefixes {
			if rest, ok := strings.CutPrefix(s.Name, pre); ok {
				lease = rest
				break
			}
		}
		if lease == "" || len(s.OwnerReferences) > 0 || live[lease] || now.Sub(s.CreationTimestamp.Time) < orphanAge {
			continue
		}
		if err := m.KC.CS.CoreV1().Secrets(m.NS).Delete(ctx, s.Name, metav1.DeleteOptions{}); err == nil {
			gone = append(gone, s.Name)
		}
	}
	if len(gone) > 0 {
		m.logf("cleaned up %d credential and settings Secrets left behind by ended leases", len(gone))
	}
}
