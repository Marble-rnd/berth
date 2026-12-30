package lease

import (
	"context"
	"fmt"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// startGrace is how long one start problem must last before `up` gives up. Short problems fix themselves: an image
// pull that fails once and is retried, a node that the autoscaler is still adding.
var startGrace = 30 * time.Second

// scheduleGrace is how long a pod may stay unschedulable. It is much longer because "no node has room" is the normal first state on a cluster
// with an autoscaler: Karpenter has to launch an instance, which joins, and then pulls the image. Without one the pod waits until readyTimeout
// and the error names the scheduler's reason.
var scheduleGrace = 4 * time.Minute

// StartError says why a lease pod cannot start.
type StartError struct {
	Detail string
	Waited time.Duration
}

func (e *StartError) Error() string {
	if e.Waited == 0 {
		return "the lease cannot start: " + e.Detail
	}
	return fmt.Sprintf("the lease cannot start (waited %s): %s", e.Waited.Round(time.Second), e.Detail)
}

// startProblem is one reason a pod is not starting. Key stays the same while the problem is the same (event messages
// carry changing ids, so they cannot be compared); Detail is what the user reads.
type startProblem struct {
	Key, Detail string
	// Note is what a person reads while it waits, in plain words, for a wait that is normal: a node being added, a node getting ready. Detail is the
	// raw reason (the scheduler's own message), shown only if the wait drags on or `up` gives up. Empty Note: Detail is shown.
	Note string
	// NoteKey names the situation the Note describes (without the numbers in it): the note is said again when it changes. Empty: it never changes.
	NoteKey string
	// Why is the cause in a few plain words, for the error when the wait is given up; empty when there is no better wording than Detail.
	Why   string
	Grace time.Duration // how long this problem may last before `up` gives up; zero is startGrace
}

// stuckWaiting are the waiting reasons that no amount of waiting will fix, or that a retry loop keeps repeating.
var stuckWaiting = map[string]bool{
	"ErrImagePull": true, "ImagePullBackOff": true, "InvalidImageName": true, "ErrImageNeverPull": true,
	"CreateContainerConfigError": true, "CreateContainerError": true, "RunContainerError": true,
}

// findStartProblem looks at a pod that is not running yet and names what holds it back, or returns nil.
func (m *Manager) findStartProblem(ctx context.Context, p *corev1.Pod, now time.Time) *startProblem {
	statuses := append(append([]corev1.ContainerStatus{}, p.Status.InitContainerStatuses...), p.Status.ContainerStatuses...)
	for _, cs := range statuses {
		if w := cs.State.Waiting; w != nil && stuckWaiting[w.Reason] {
			return &startProblem{Key: cs.Name + "/" + w.Reason, Detail: fmt.Sprintf("container %s: %s: %s", cs.Name, w.Reason, oneLine(w.Message))}
		}
	}
	for _, c := range p.Status.Conditions {
		if c.Type == corev1.PodScheduled && c.Status == corev1.ConditionFalse {
			note, key, why := m.unscheduledNote(ctx, p, c.Message)
			return &startProblem{Key: "unscheduled/" + c.Reason, Grace: scheduleGrace, Note: note, NoteKey: key, Why: why,
				Detail: fmt.Sprintf("not scheduled: %s: %s", c.Reason, oneLine(c.Message))}
		}
	}
	// the node could not build the pod's sandbox (runtime or kernel trouble); the pod itself shows only Init:0/1
	if now.Sub(p.CreationTimestamp.Time) < 10*time.Second {
		return nil
	}
	evs, err := m.KC.CS.CoreV1().Events(m.NS).List(ctx, metav1.ListOptions{FieldSelector: "involvedObject.name=" + p.Name})
	if err != nil {
		return nil
	}
	var last *corev1.Event
	for i := range evs.Items {
		e := &evs.Items[i]
		if e.InvolvedObject.Name != p.Name || e.Type != corev1.EventTypeWarning {
			continue
		}
		if e.Reason == "FailedCreatePodSandBox" || e.Reason == "FailedMount" || e.Reason == "FailedAttachVolume" {
			if last == nil || e.LastTimestamp.After(last.LastTimestamp.Time) {
				last = e
			}
		}
	}
	if last != nil {
		sp := &startProblem{Key: "event/" + last.Reason, Detail: fmt.Sprintf("%s: %s", last.Reason, oneLine(last.Message))}
		// On a node the autoscaler has just added, the tun device is made by the chart's DaemonSet a few seconds after the node joins; until then the
		// hostPath check fails and kubelet retries with a growing delay. That is the same kind of wait as "no node yet".
		if last.Reason == "FailedMount" && strings.Contains(last.Message, "hostPath type check failed") {
			sp.Grace = scheduleGrace
			sp.Note = "getting the new node ready (a few more seconds)"
		}
		// The same on a new node for a persistent home: the volume cannot attach until the node's storage driver (EBS CSI) has registered itself.
		if last.Reason == "FailedAttachVolume" && strings.Contains(last.Message, "does not contain driver") {
			sp.Grace = scheduleGrace
			sp.Note = "getting the new node ready: its storage driver is starting (a few more seconds)"
		}
		return sp
	}
	return nil
}

// oneLine keeps a runtime message readable: no newlines, and not longer than a terminal line wraps well.
func oneLine(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 400 {
		s = s[:400] + "..."
	}
	return s
}
