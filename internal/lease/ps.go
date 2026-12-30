package lease

import (
	"context"
	"fmt"
	"strconv"
	"text/tabwriter"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/Marble-rnd/berth/internal/kube"
)

// leaseStatus is the state of a lease in words a person uses.
func leaseStatus(p *corev1.Pod) string {
	switch {
	case kube.Terminating(p):
		return "Ending"
	case p.Status.Phase == corev1.PodSucceeded:
		return "Completed"
	case p.Status.Phase == corev1.PodFailed:
		return "Failed"
	case p.Status.Phase == corev1.PodRunning:
		return "Running"
	}
	return "Starting"
}

// leasePlatform is the CPU architecture a lease was placed on by its tier, or "any" when the tier names none.
func leasePlatform(p *corev1.Pod) string {
	for _, k := range []string{"kubernetes.io/arch", "beta.kubernetes.io/arch"} {
		if v := p.Spec.NodeSelector[k]; v != "" {
			return v
		}
	}
	return "any"
}

// leaseEnds says when the lease must end at the latest: its start plus its ttl. It may end sooner, when it is idle.
func leaseEnds(p *corev1.Pod, now time.Time) string {
	if len(p.Spec.Containers) == 0 {
		return "-"
	}
	for _, e := range p.Spec.Containers[0].Env {
		if e.Name != "BERTH_TTL" {
			continue
		}
		ttl, err := strconv.Atoi(e.Value)
		if err != nil {
			return "-"
		}
		left := p.CreationTimestamp.Add(time.Duration(ttl) * time.Second).Sub(now)
		if left <= 0 {
			return "now"
		}
		return "in " + duration(left)
	}
	return "-"
}

func dash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// PS lists your leases. A lease that has ended shows only with all; quiet prints the names alone.
func (m *Manager) PS(ctx context.Context, all, quiet bool) error {
	pods, err := m.pods(ctx)
	if err != nil {
		return err
	}
	var shown []corev1.Pod
	for _, p := range pods {
		if all || !kube.Finished(&p) {
			shown = append(shown, p)
		}
	}
	if quiet {
		for _, p := range shown {
			fmt.Fprintln(m.Out, p.Name)
		}
		return nil
	}
	if len(shown) == 0 {
		fmt.Fprintln(m.Out, "no leases (berth up IMAGE starts one)")
		return nil
	}
	now := m.now()
	tw := tabwriter.NewWriter(m.Out, 0, 4, 3, ' ', 0)
	fmt.Fprintln(tw, "NAME\tIMAGE\tTIER\tPLATFORM\tSTATUS\tAGE\tENDS")
	for i := range shown {
		p := &shown[i]
		ends := leaseEnds(p, now)
		if kube.Finished(p) {
			ends = "-"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", p.Name, dash(p.Labels[LabelImage]), dash(p.Labels[LabelTier]), leasePlatform(p),
			leaseStatus(p), age(p.CreationTimestamp.Time), ends)
	}
	return tw.Flush()
}

// duration is a short length of time: 1h52m, 14m, 40s.
func duration(d time.Duration) string {
	d = d.Round(time.Second)
	h, mi := int(d.Hours()), int(d.Minutes())%60
	switch {
	case h > 0 && mi > 0:
		return fmt.Sprintf("%dh%dm", h, mi)
	case h > 0:
		return fmt.Sprintf("%dh", h)
	case mi > 0:
		return fmt.Sprintf("%dm", mi)
	}
	return fmt.Sprintf("%ds", int(d.Seconds()))
}

// Down ends leases. With volumes it also deletes your persistent home, after confirm says yes; when the home is held by a lease that is not being
// ended, or the person says no, nothing is ended at all.
func (m *Manager) Down(ctx context.Context, names []string, volumes bool, confirm func(prompt string) bool) error {
	if len(names) == 0 {
		return fmt.Errorf("name the lease to end (see berth ps)")
	}
	defer m.PruneOrphanSecrets(ctx) // after the pods are gone: the credentials of the leases ended now (and any left behind earlier)
	pvcs := m.KC.CS.CoreV1().PersistentVolumeClaims(m.NS)
	hasHome := false
	if volumes {
		if _, err := pvcs.Get(ctx, "home", metav1.GetOptions{}); err == nil {
			hasHome = true
		} else if !apierrors.IsNotFound(err) {
			return err
		}
		if hasHome {
			pods, err := m.pods(ctx)
			if err != nil {
				return err
			}
			ending := map[string]bool{}
			for _, n := range names {
				ending[n] = true
			}
			for i := range pods {
				p := &pods[i]
				if p.Labels[LabelHome] == "true" && !ending[p.Name] && !kube.Finished(p) && !kube.Terminating(p) {
					return fmt.Errorf("your home is in use by lease %s: end it too (berth down -v %s %s), or leave -v off", p.Name, p.Name, names[0])
				}
			}
			if confirm != nil && !confirm("this deletes your persistent home (everything under ~ of --home leases) in "+m.NS+" for good. Delete it? [y/N] ") {
				return fmt.Errorf("not confirmed: nothing was ended or deleted")
			}
		}
	}
	bg := metav1.DeletePropagationBackground
	var failed, ended []string
	for _, name := range names {
		uid := m.claudePullBeforeEnd(ctx, name) // a --claude lease hands its new sessions back before it is removed
		if err := m.KC.CS.CoreV1().Pods(m.NS).Delete(ctx, name, metav1.DeleteOptions{PropagationPolicy: &bg}); err != nil {
			if apierrors.IsNotFound(err) {
				m.logf("no lease %s (see berth ps)", name)
			} else {
				m.logf("%s: %v", name, err)
			}
			failed = append(failed, name)
			continue
		}
		m.forgetClaude(uid, name)
		fmt.Fprintln(m.Out, name)
		ended = append(ended, name)
	}
	// like docker, down returns when the leases are gone: their name and their share of the quota are free again
	for _, n := range ended {
		_ = m.waitGone(ctx, n)
	}
	if volumes {
		if !hasHome {
			m.logf("you have no persistent home to delete")
		} else {
			if err := pvcs.Delete(ctx, "home", metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
				return fmt.Errorf("delete home: %w", err)
			}
			if err := m.KC.CS.CoordinationV1().Leases(m.NS).Delete(ctx, HomeLockName, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
				return fmt.Errorf("delete home lock: %w", err)
			}
			m.logf("deleted your home")
		}
	}
	if len(failed) > 0 {
		return fmt.Errorf("could not end: %v", failed)
	}
	return nil
}
