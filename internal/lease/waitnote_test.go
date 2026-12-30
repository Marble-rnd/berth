package lease

import (
	"context"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// what the scheduler said for the lease of a person with a home volume, asking for 16 CPU, on marble-workers
const schedHomeBig = `0/10 nodes are available: 1 node(s) didn't match PersistentVolume's node affinity, 2 node(s) had untolerated taint(s), 3 Insufficient cpu, 4 node(s) didn't match Pod's node affinity/selector. preemption: 0/10 nodes are available: 10 Preemption is not helpful for scheduling.`

// the events Karpenter puts on a pod (written the way its messages read; the exact text differs between versions, which is why the matching is tolerant)
const (
	evNominated = `Pod should schedule on: nodeclaim/leases-amd64-k7k8x`
	evLimit     = `Failed to schedule pod, incompatible with nodepool "leases-arm64", daemonset overhead={"cpu":"410m"}, no instance type satisfied resources; incompatible with nodepool "leases-amd64", daemonset overhead={"cpu":"410m"}, all available instance types exceed limits for nodepool: "leases-amd64"`
	evNoFit     = `Failed to schedule pod, incompatible with nodepool "leases-amd64", daemonset overhead={"cpu":"410m"}, no instance type satisfied resources {"cpu":"64","pods":"1"} and requirements berth/lease-node In [true], kubernetes.io/arch In [amd64]`
)

func noise(t *testing.T, s string) {
	t.Helper()
	for _, bad := range []string{"taint", "affinity", "selector", "toler", "0/10", "preemption"} {
		if strings.Contains(strings.ToLower(s), bad) {
			t.Errorf("the note must not mention %q: %q", bad, s)
		}
	}
}

func TestNoteForAHomeVolumeAndNotEnoughCPUWhileANodeIsLaunching(t *testing.T) {
	note, _, _ := classify(schedFacts{Message: schedHomeBig, Events: []string{evNominated}, CPU: "16", Zone: "us-east-2c", HasHome: true})
	want := "waiting for a node in zone us-east-2c (your home volume lives there) with 16 CPU free: a new node is being started for this lease (usually about a minute)"
	if note != want {
		t.Errorf("\n got %q\nwant %q", note, want)
	}
	noise(t, note)
}

func TestNoteWhenTheHomeVolumesZoneCannotBeRead(t *testing.T) {
	note, _, _ := classify(schedFacts{Message: schedHomeBig, CPU: "16", HasHome: true})
	if !strings.Contains(note, "in the zone of your home volume") || !strings.Contains(note, "with 16 CPU free") {
		t.Errorf("%q", note)
	}
	noise(t, note)
}

func TestNoteWhenThePoolIsAtItsLimit(t *testing.T) {
	note, key, why := classify(schedFacts{Message: schedHomeBig, Events: []string{evLimit}, CPU: "16", Zone: "us-east-2c", HasHome: true,
		LimitPool: "leases-amd64", PoolUsed: "80", PoolMax: "96"})
	for _, want := range []string{"in zone us-east-2c", "with 16 CPU free", "the lease pool leases-amd64 is at its CPU limit (80 of 96 vCPU in use), so no new node can start", "ask the cluster owner to raise the limit"} {
		if !strings.Contains(note, want) {
			t.Errorf("note lacks %q:\n%s", want, note)
		}
	}
	noise(t, note)
	if !strings.Contains(why, "at its CPU limit (80 of 96 vCPU in use)") {
		t.Errorf("why: %q", why)
	}
	// the numbers move, the situation does not: the note is not said again for that
	_, key2, _ := classify(schedFacts{Message: schedHomeBig, Events: []string{evLimit}, CPU: "16", Zone: "us-east-2c", HasHome: true,
		LimitPool: "leases-amd64", PoolUsed: "48", PoolMax: "96"})
	if key != key2 {
		t.Errorf("the key must not depend on the numbers: %q vs %q", key, key2)
	}
}

func TestNoteWhenThePoolIsAtItsLimitAndThePersonMayNotReadIt(t *testing.T) {
	note, _, _ := classify(schedFacts{Message: schedHomeBig, Events: []string{evLimit}, CPU: "16", LimitPool: "leases-amd64"})
	if !strings.Contains(note, "is at its CPU limit, so no new node can start") || strings.Contains(note, "vCPU in use") {
		t.Errorf("without numbers: %q", note)
	}
}

func TestNoteWhenNoNodeTypeCanHoldTheTier(t *testing.T) {
	note, _, _ := classify(schedFacts{Message: "0/4 nodes are available: 4 Insufficient cpu.", Events: []string{evNoFit}, CPU: "64"})
	if !strings.Contains(note, "no node type of the lease pool can hold 64 CPU") || !strings.Contains(note, "berth tier ls") {
		t.Errorf("%q", note)
	}
}

func TestPlainWaitKeepsTheUsualFriendlyNote(t *testing.T) {
	note, _, _ := classify(schedFacts{Message: "0/3 nodes are available: 3 node(s) had untolerated taint(s). preemption: 0/3 nodes are available: 3 Preemption is not helpful for scheduling."})
	if note != "waiting for a node: a new node is being started for this lease (usually about a minute)" {
		t.Errorf("%q", note)
	}
	noise(t, note)
}

func TestNoteForNotEnoughCPUWithNoEventsYet(t *testing.T) {
	note, _, _ := classify(schedFacts{Message: "0/5 nodes are available: 5 Insufficient cpu.", CPU: "8"})
	if note != "waiting for a node with 8 CPU free: a node with room is not there yet (berth asks the cluster for one)" {
		t.Errorf("%q", note)
	}
}

func TestNoteForNotEnoughMemoryAndCPU(t *testing.T) {
	note, _, _ := classify(schedFacts{Message: "0/5 nodes are available: 2 Insufficient cpu, 3 Insufficient memory.", CPU: "16", Memory: "32Gi"})
	if !strings.Contains(note, "with 16 CPU and 32Gi free") {
		t.Errorf("%q", note)
	}
}

func TestADifferentCauseIsADifferentKey(t *testing.T) {
	_, a, _ := classify(schedFacts{Message: schedHomeBig, Events: []string{evNominated}, HasHome: true, CPU: "16"})
	_, b, _ := classify(schedFacts{Message: schedHomeBig, Events: []string{evLimit}, HasHome: true, CPU: "16", LimitPool: "leases-amd64"})
	if a == b {
		t.Errorf("launching and at-the-limit must differ: %q", a)
	}
}

// the whole path on a fake cluster: the pod's volume claim, the volume's zone, the events on the pod, the pool's numbers
func TestUnscheduledNoteReadsTheClusterForTheZoneEventsAndPool(t *testing.T) {
	ctx := context.Background()
	p := pod("big", corev1.PodPending)
	p.Spec.Containers = []corev1.Container{{Name: "main", Resources: corev1.ResourceRequirements{Requests: corev1.ResourceList{
		corev1.ResourceCPU: resource.MustParse("16"), corev1.ResourceMemory: resource.MustParse("32Gi")}}}}
	p.Spec.Volumes = []corev1.Volume{{Name: "home", VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: "home"}}}}
	m := newMgr(t, nil)
	cs := m.KC.CS
	if _, err := cs.CoreV1().PersistentVolumeClaims(testNS).Create(ctx, &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{Name: "home", Namespace: testNS}, Spec: corev1.PersistentVolumeClaimSpec{VolumeName: "pvc-1"}}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := cs.CoreV1().PersistentVolumes().Create(ctx, &corev1.PersistentVolume{ObjectMeta: metav1.ObjectMeta{Name: "pvc-1"},
		Spec: corev1.PersistentVolumeSpec{NodeAffinity: &corev1.VolumeNodeAffinity{Required: &corev1.NodeSelector{NodeSelectorTerms: []corev1.NodeSelectorTerm{{
			MatchExpressions: []corev1.NodeSelectorRequirement{{Key: "topology.ebs.csi.aws.com/zone", Operator: corev1.NodeSelectorOpIn, Values: []string{"us-east-2c"}}}}}}}}}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := cs.CoreV1().Events(testNS).Create(ctx, &corev1.Event{ObjectMeta: metav1.ObjectMeta{Name: "e1", Namespace: testNS},
		InvolvedObject: corev1.ObjectReference{Name: "big"}, Type: corev1.EventTypeWarning, Reason: "FailedScheduling", Message: evLimit}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	m.PoolUsage = func(_ context.Context, pool string) (string, string, bool) {
		if pool != "leases-amd64" {
			t.Errorf("pool %q", pool)
		}
		return "80", "96", true
	}
	note, _, _ := m.unscheduledNote(ctx, p, schedHomeBig)
	for _, want := range []string{"in zone us-east-2c (your home volume lives there)", "with 16 CPU free", "(80 of 96 vCPU in use)"} {
		if !strings.Contains(note, want) {
			t.Errorf("note lacks %q:\n%s", want, note)
		}
	}
	noise(t, note)

	// the second ask within a few seconds is answered from memory: the pool is not read again
	m.PoolUsage = func(context.Context, string) (string, string, bool) {
		t.Error("read again within five seconds")
		return "", "", false
	}
	if again, _, _ := m.unscheduledNote(ctx, p, schedHomeBig); again != note {
		t.Errorf("remembered note differs:\n%s\n%s", again, note)
	}
}

// the start check puts the plain note on the problem, keeps the scheduler's text as Detail, and gives the plain cause for the error on giving up
func TestStartProblemForAnUnscheduledLeaseHasAPlainNoteAndTheRawDetail(t *testing.T) {
	p := pending("l1")
	p.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: "Unschedulable", Message: schedHomeBig}}
	m := newMgr(t, nil)
	pr := m.findStartProblem(context.Background(), p, p.CreationTimestamp.Time.Add(time.Minute))
	if pr == nil || pr.Note == "" || pr.Why == "" || pr.NoteKey == "" {
		t.Fatalf("problem: %+v", pr)
	}
	noise(t, pr.Note)
	if !strings.Contains(pr.Detail, "didn't match PersistentVolume's node affinity") {
		t.Errorf("the raw text stays in Detail: %q", pr.Detail)
	}
}
