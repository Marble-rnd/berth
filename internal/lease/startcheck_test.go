package lease

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func pending(name string) *corev1.Pod {
	p := pod(name, corev1.PodPending)
	p.CreationTimestamp = metav1.NewTime(time.Now().Add(-time.Minute))
	return p
}

func TestImagePullFailureIsNamed(t *testing.T) {
	p := pending("l1")
	p.Status.InitContainerStatuses = []corev1.ContainerStatus{{Name: "init-home", State: corev1.ContainerState{
		Waiting: &corev1.ContainerStateWaiting{Reason: "ImagePullBackOff", Message: "Back-off pulling image \"spike/dev-runner:2\""}}}}
	got := newMgr(t, nil).findStartProblem(context.Background(), p, time.Now())
	if got == nil || !strings.Contains(got.Detail, "ImagePullBackOff") || !strings.Contains(got.Detail, "spike/dev-runner:2") {
		t.Fatalf("got %+v", got)
	}
}

func TestPlainPullingIsNotAProblem(t *testing.T) {
	p := pending("l1")
	p.Status.InitContainerStatuses = []corev1.ContainerStatus{{Name: "init-home", State: corev1.ContainerState{
		Waiting: &corev1.ContainerStateWaiting{Reason: "PodInitializing"}}}}
	if got := newMgr(t, nil).findStartProblem(context.Background(), p, time.Now()); got != nil {
		t.Fatalf("a pod that is only starting was reported: %+v", got)
	}
}

func TestUnschedulableIsNamed(t *testing.T) {
	p := pending("l1")
	p.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: "Unschedulable", Message: "0/2 nodes are available:\ninsufficient cpu"}}
	got := newMgr(t, nil).findStartProblem(context.Background(), p, time.Now())
	if got == nil || !strings.Contains(got.Detail, "insufficient cpu") || strings.Contains(got.Detail, "\n") {
		t.Fatalf("got %+v", got)
	}
}

func TestSandboxFailureComesFromEvents(t *testing.T) {
	m := newMgr(t, nil, pending("l1"))
	ev := &corev1.Event{
		ObjectMeta:     metav1.ObjectMeta{Name: "e1", Namespace: testNS},
		InvolvedObject: corev1.ObjectReference{Kind: "Pod", Name: "l1", Namespace: testNS},
		Type:           corev1.EventTypeWarning, Reason: "FailedCreatePodSandBox",
		Message: `error mounting "sysfs" to rootfs at "/sys": operation not permitted`,
	}
	if _, err := m.KC.CS.CoreV1().Events(testNS).Create(context.Background(), ev, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	// an unrelated pod's warning must not count
	other := ev.DeepCopy()
	other.Name, other.InvolvedObject.Name, other.Message = "e2", "someone-else", "not ours"
	if _, err := m.KC.CS.CoreV1().Events(testNS).Create(context.Background(), other, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	p, _ := m.KC.CS.CoreV1().Pods(testNS).Get(context.Background(), "l1", metav1.GetOptions{})
	got := m.findStartProblem(context.Background(), p, time.Now())
	if got == nil || !strings.Contains(got.Detail, "sysfs") || strings.Contains(got.Detail, "not ours") {
		t.Fatalf("got %+v", got)
	}
}

func TestNewPodGetsTimeBeforeItsEventsCount(t *testing.T) {
	m := newMgr(t, nil)
	p := pending("l1")
	p.CreationTimestamp = metav1.NewTime(time.Now())
	ev := &corev1.Event{
		ObjectMeta:     metav1.ObjectMeta{Name: "e1", Namespace: testNS},
		InvolvedObject: corev1.ObjectReference{Name: "l1"}, Type: corev1.EventTypeWarning, Reason: "FailedCreatePodSandBox", Message: "x",
	}
	if _, err := m.KC.CS.CoreV1().Events(testNS).Create(context.Background(), ev, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if got := m.findStartProblem(context.Background(), p, time.Now()); got != nil {
		t.Fatalf("reported a pod that is seconds old: %+v", got)
	}
}

func TestStartErrorText(t *testing.T) {
	e := &StartError{Detail: "container init-home: ImagePullBackOff", Waited: 45 * time.Second}
	if !strings.Contains(e.Error(), "cannot start (waited 45s)") || !strings.Contains(e.Error(), "ImagePullBackOff") {
		t.Fatal(e.Error())
	}
	if !isStartError(errors.Join(errors.New("x"), e)) {
		t.Fatal("a wrapped StartError was not recognised")
	}
}

func TestWaitReadyFailsFastOnAStuckPod(t *testing.T) {
	old := startGrace
	startGrace = time.Millisecond
	defer func() { startGrace = old }()
	p := pending("l1")
	p.Status.InitContainerStatuses = []corev1.ContainerStatus{{Name: "init-home", State: corev1.ContainerState{
		Waiting: &corev1.ContainerStateWaiting{Reason: "ImagePullBackOff", Message: "pull access denied"}}}}
	m := newMgr(t, nil, p)
	start := time.Now()
	err := m.waitReady(context.Background(), "l1")
	if !isStartError(err) || !strings.Contains(err.Error(), "ImagePullBackOff") {
		t.Fatalf("err = %v", err)
	}
	if time.Since(start) > 10*time.Second {
		t.Fatalf("took %s; it should not wait out the %s timeout", time.Since(start), readyTimeout)
	}
}

func TestAnUnschedulablePodWaitsForTheAutoscaler(t *testing.T) {
	// a pod no node has room for is the normal first state with Karpenter: it must not be given up on after startGrace
	oldG, oldS := startGrace, scheduleGrace
	startGrace, scheduleGrace = time.Millisecond, time.Hour
	defer func() { startGrace, scheduleGrace = oldG, oldS }()
	p := pending("l1")
	p.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: "Unschedulable", Message: "0/3 nodes are available: 1 Insufficient cpu"}}
	m := newMgr(t, nil, p)
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	err := m.waitReady(ctx, "l1")
	if isStartError(err) {
		t.Fatalf("gave up on an unschedulable pod after the short grace: %v", err)
	}
}

func TestUnschedulableForTooLongIsAnError(t *testing.T) {
	oldS := scheduleGrace
	scheduleGrace = time.Millisecond
	defer func() { scheduleGrace = oldS }()
	p := pending("l1")
	p.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: "Unschedulable", Message: "0/3 nodes are available: 1 Insufficient cpu"}}
	m := newMgr(t, nil, p)
	err := m.waitReady(context.Background(), "l1")
	if !isStartError(err) || !strings.Contains(err.Error(), "Insufficient cpu") {
		t.Fatalf("err = %v", err)
	}
}

func TestAMissingTunDeviceOnAFreshNodeIsWaitedOutAndOtherMountErrorsAreNot(t *testing.T) {
	oldG, oldS := startGrace, scheduleGrace
	startGrace, scheduleGrace = time.Millisecond, time.Hour
	defer func() { startGrace, scheduleGrace = oldG, oldS }()
	var problemAs func(reason, msg string) *startProblem
	problem := func(msg string) *startProblem { return problemAs("FailedMount", msg) }
	problemAs = func(reason, msg string) *startProblem {
		m := newMgr(t, nil)
		p := pending("l1")
		p.CreationTimestamp = metav1.NewTime(time.Now().Add(-time.Minute))
		ev := &corev1.Event{
			ObjectMeta:     metav1.ObjectMeta{Name: "e1", Namespace: testNS},
			InvolvedObject: corev1.ObjectReference{Name: "l1"}, Type: corev1.EventTypeWarning, Reason: reason, Message: msg,
		}
		if _, err := m.KC.CS.CoreV1().Events(testNS).Create(context.Background(), ev, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
		return m.findStartProblem(context.Background(), p, time.Now())
	}
	pr := problem(`MountVolume.SetUp failed for volume "tun" : hostPath type check failed, /var/lib/berth-dev/net/tun is not a character device`)
	if pr == nil || pr.Grace != scheduleGrace {
		t.Fatalf("the missing tun device should get the long grace: %+v", pr)
	}
	pr3 := problemAs("FailedAttachVolume", `AttachVolume.Attach failed for volume "pvc-1" : CSINode ip-10-0-0-1.ec2.internal does not contain driver ebs.csi.aws.com`)
	if pr3 == nil || pr3.Grace != scheduleGrace || pr3.Note == "" || strings.Contains(pr3.Note, "CSINode") {
		t.Fatalf("a storage driver that has not registered yet is a normal wait with a plain note: %+v", pr3)
	}
	pr4 := problemAs("FailedAttachVolume", `AttachVolume.Attach failed for volume "pvc-1" : rpc error: volume not found`)
	if pr4 == nil || pr4.Grace != 0 || pr4.Note != "" {
		t.Fatalf("another attach error must keep the short grace and the raw text: %+v", pr4)
	}
	pr2 := problem(`MountVolume.SetUp failed for volume "creds" : secret "creds-l1" not found`)
	if pr2 == nil || pr2.Grace != 0 {
		t.Fatalf("another mount error must keep the short grace: %+v", pr2)
	}
}

func TestNormalWaitsHaveAPlainNoteAndKeepTheRawReason(t *testing.T) {
	// "no node has room yet" is the normal first state with an autoscaler: a person reads a plain sentence, the scheduler's text stays in Detail
	p := pending("l1")
	p.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: "Unschedulable", Message: "0/3 nodes are available: 1 node(s) didn't match Pod's node affinity/selector"}}
	m := newMgr(t, nil, p)
	pr := m.findStartProblem(context.Background(), p, time.Now())
	if pr == nil || pr.Note == "" || !strings.Contains(pr.Note, "node") || strings.Contains(pr.Note, "affinity") || strings.Contains(pr.Note, "0/3") {
		t.Fatalf("the note must be plain words: %+v", pr)
	}
	if !strings.Contains(pr.Detail, "0/3 nodes are available") {
		t.Errorf("the raw reason must stay in Detail: %q", pr.Detail)
	}
	// a real problem has no note: the person is shown the reason
	bad := pending("l2")
	bad.Status.InitContainerStatuses = []corev1.ContainerStatus{{Name: "init-home", State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ImagePullBackOff", Message: "pull access denied"}}}}
	if got := newMgr(t, nil, bad).findStartProblem(context.Background(), bad, time.Now()); got == nil || got.Note != "" {
		t.Fatalf("an image pull failure must show its reason, not a note: %+v", got)
	}
}
