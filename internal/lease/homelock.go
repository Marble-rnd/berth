package lease

import (
	"context"
	"fmt"
	"time"

	coordv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/Marble-rnd/berth/internal/kube"
)

// HomeLockName is the coordination.k8s.io Lease that makes "one --home lease at a time" a guarantee. Creating an object is atomic in the API
// server, so two clients that start at the same moment cannot both win; a check followed by an action could not promise that.
const HomeLockName = "berth-home-lock"

// startingGrace is how long a lock whose pod does not exist yet is believed: its client is between taking the lock and creating the pod.
const startingGrace = 2 * time.Minute

func (m *Manager) now() time.Time {
	if m.Now != nil {
		return m.Now()
	}
	return time.Now()
}

func lockObject(ns, holder string, at time.Time) *coordv1.Lease {
	t := metav1.NewMicroTime(at)
	h := holder
	secs := int32(startingGrace.Seconds())
	return &coordv1.Lease{
		ObjectMeta: metav1.ObjectMeta{Name: HomeLockName, Namespace: ns},
		Spec:       coordv1.LeaseSpec{HolderIdentity: &h, AcquireTime: &t, RenewTime: &t, LeaseDurationSeconds: &secs},
	}
}

func (m *Manager) sessions(ctx context.Context, name string) int {
	if m.SessionCount != nil {
		return m.SessionCount(ctx, name)
	}
	return m.LiveSessions(ctx, name)
}

// AcquireHome takes the home lock for a lease. When someone else holds it:
//   - the holder pod ended, or is gone, or is being deleted: the lock is stale and is taken over;
//   - the holder pod is running with nobody attached: it was only waiting out its grace period, so it is ended and the lock taken over;
//   - the holder pod is in use, or its client is still creating it: the request is refused.
func (m *Manager) AcquireHome(ctx context.Context, lease string) error {
	api := m.KC.CS.CoordinationV1().Leases(m.NS)
	for attempt := 0; attempt < 5; attempt++ {
		cur, err := api.Get(ctx, HomeLockName, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			if _, err := api.Create(ctx, lockObject(m.NS, lease, m.now()), metav1.CreateOptions{}); err == nil {
				return nil
			} else if !apierrors.IsAlreadyExists(err) {
				return fmt.Errorf("home lock: %w", err)
			}
			continue // someone else created it between our Get and Create: look at theirs
		}
		if err != nil {
			return fmt.Errorf("home lock: %w", err)
		}
		holder := ""
		if cur.Spec.HolderIdentity != nil {
			holder = *cur.Spec.HolderIdentity
		}
		if holder == lease {
			return nil // the same lease name coming back
		}
		pod, perr := m.KC.CS.CoreV1().Pods(m.NS).Get(ctx, holder, metav1.GetOptions{})
		switch {
		case apierrors.IsNotFound(perr):
			// the pod never existed (its client is still starting it) or it is gone (the lock is waiting to be collected)
			if len(cur.OwnerReferences) == 0 && cur.Spec.RenewTime != nil && m.now().Sub(cur.Spec.RenewTime.Time) < startingGrace {
				return fmt.Errorf("another --home lease (%s) is being started; try again in a moment", holder)
			}
		case perr != nil:
			return fmt.Errorf("home lock: %w", perr)
		case kube.Finished(pod) || kube.Terminating(pod):
		default:
			if n := m.sessions(ctx, holder); n > 0 {
				return fmt.Errorf("your --home lease %s is still in use (%d session or job); close it, or end it with: berth down %s", holder, n, holder)
			}
			m.logf("ending your idle --home lease %s (no sessions) so this one can use the home", holder)
			if err := m.deletePod(ctx, holder); err != nil {
				return err
			}
		}
		// take it over: the update carries the resource version we read, so it fails if anyone else changed the lock in the meantime
		next := cur.DeepCopy()
		next.OwnerReferences = nil // it belonged to the old pod
		t := metav1.NewMicroTime(m.now())
		next.Spec.HolderIdentity, next.Spec.AcquireTime, next.Spec.RenewTime = &lease, &t, &t
		if _, err := api.Update(ctx, next, metav1.UpdateOptions{}); err == nil {
			return nil
		} else if !apierrors.IsConflict(err) && !apierrors.IsNotFound(err) {
			return fmt.Errorf("home lock: %w", err)
		}
	}
	return fmt.Errorf("could not take the home lock: it kept changing")
}

// OwnHomeLock makes the pod the owner of the lock, so the lock is collected when the lease ends.
func (m *Manager) OwnHomeLock(ctx context.Context, pod *corev1.Pod) error {
	api := m.KC.CS.CoordinationV1().Leases(m.NS)
	cur, err := api.Get(ctx, HomeLockName, metav1.GetOptions{})
	if err != nil {
		return err
	}
	if cur.Spec.HolderIdentity == nil || *cur.Spec.HolderIdentity != pod.Name {
		return nil // not ours any more
	}
	cur.OwnerReferences = kube.OwnedBy(pod)
	_, err = api.Update(ctx, cur, metav1.UpdateOptions{})
	return err
}

// ReleaseHome gives the lock back when the lease it was taken for could not be created.
func (m *Manager) ReleaseHome(ctx context.Context, lease string) {
	api := m.KC.CS.CoordinationV1().Leases(m.NS)
	cur, err := api.Get(ctx, HomeLockName, metav1.GetOptions{})
	if err == nil && cur.Spec.HolderIdentity != nil && *cur.Spec.HolderIdentity == lease {
		_ = api.Delete(ctx, HomeLockName, metav1.DeleteOptions{})
	}
}
