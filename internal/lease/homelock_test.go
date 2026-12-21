package lease

import (
	"bytes"
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/Marble-rnd/berth/internal/kube"
)

const testNS = "berth-ann"

func newMgr(t *testing.T, sessions func(string) int, objs ...*corev1.Pod) *Manager {
	t.Helper()
	cs := fake.NewClientset()
	for _, p := range objs {
		if _, err := cs.CoreV1().Pods(testNS).Create(context.Background(), p, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	return &Manager{
		KC: &kube.Client{CS: cs}, Who: "ann", NS: testNS,
		Getenv: func(string) string { return "" }, Out: &bytes.Buffer{}, Err: &bytes.Buffer{},
		SessionCount: func(_ context.Context, l string) int { return sessions(l) },
	}
}

func pod(name string, phase corev1.PodPhase) *corev1.Pod {
	return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: testNS}, Status: corev1.PodStatus{Phase: phase}}
}

func holder(t *testing.T, m *Manager) string {
	t.Helper()
	l, err := m.KC.CS.CoordinationV1().Leases(testNS).Get(context.Background(), HomeLockName, metav1.GetOptions{})
	if err != nil {
		return ""
	}
	return *l.Spec.HolderIdentity
}

func none(string) int { return 0 }

func TestHomeLockFreshAndReentrant(t *testing.T) {
	m := newMgr(t, none)
	ctx := context.Background()
	if err := m.AcquireHome(ctx, "a"); err != nil || holder(t, m) != "a" {
		t.Fatalf("first take: err=%v holder=%q", err, holder(t, m))
	}
	if err := m.AcquireHome(ctx, "a"); err != nil {
		t.Fatalf("the same lease coming back must succeed: %v", err)
	}
}

func TestHomeLockRefusesBusyHolder(t *testing.T) {
	m := newMgr(t, func(string) int { return 2 }, pod("a", corev1.PodRunning))
	ctx := context.Background()
	if err := m.AcquireHome(ctx, "a"); err != nil {
		t.Fatal(err)
	}
	err := m.AcquireHome(ctx, "b")
	if err == nil || !strings.Contains(err.Error(), "still in use") {
		t.Fatalf("want a refusal for a busy holder, got %v", err)
	}
	if holder(t, m) != "a" {
		t.Fatalf("the lock must stay with a, got %q", holder(t, m))
	}
	if _, err := m.KC.CS.CoreV1().Pods(testNS).Get(ctx, "a", metav1.GetOptions{}); err != nil {
		t.Fatalf("a busy lease must not be ended: %v", err)
	}
}

func TestHomeLockEndsIdleHolder(t *testing.T) {
	m := newMgr(t, none, pod("a", corev1.PodRunning))
	ctx := context.Background()
	if err := m.AcquireHome(ctx, "a"); err != nil {
		t.Fatal(err)
	}
	if err := m.AcquireHome(ctx, "b"); err != nil {
		t.Fatalf("an idle holder must give way: %v", err)
	}
	if holder(t, m) != "b" {
		t.Fatalf("lock should be b's, got %q", holder(t, m))
	}
	if _, err := m.KC.CS.CoreV1().Pods(testNS).Get(ctx, "a", metav1.GetOptions{}); err == nil {
		t.Fatal("the idle lease should have been ended")
	}
}

func TestHomeLockTakesOverFromEndedOrMissingHolder(t *testing.T) {
	for name, objs := range map[string][]*corev1.Pod{
		"finished": {pod("a", corev1.PodSucceeded)},
		"gone":     nil,
	} {
		t.Run(name, func(t *testing.T) {
			now := time.Now()
			m := newMgr(t, func(string) int { return 9 }, objs...) // sessions must not matter for an ended holder
			m.Now = func() time.Time { return now }
			ctx := context.Background()
			if err := m.AcquireHome(ctx, "a"); err != nil {
				t.Fatal(err)
			}
			now = now.Add(startingGrace + time.Second) // past the start-up grace
			if err := m.AcquireHome(ctx, "b"); err != nil {
				t.Fatalf("a stale lock must be reclaimed: %v", err)
			}
			if holder(t, m) != "b" {
				t.Fatalf("lock should be b's, got %q", holder(t, m))
			}
		})
	}
}

func TestHomeLockRespectsAClientThatIsStillStarting(t *testing.T) {
	now := time.Now()
	m := newMgr(t, none) // holder "a" has the lock but its pod does not exist yet
	m.Now = func() time.Time { return now }
	ctx := context.Background()
	if err := m.AcquireHome(ctx, "a"); err != nil {
		t.Fatal(err)
	}
	now = now.Add(10 * time.Second)
	if err := m.AcquireHome(ctx, "b"); err == nil || !strings.Contains(err.Error(), "being started") {
		t.Fatalf("want 'being started', got %v", err)
	}
}

func TestHomeLockOwnedByPodIsNotTreatedAsStarting(t *testing.T) {
	// once the pod owns the lock, a missing pod means the lock is only waiting for garbage collection
	m := newMgr(t, none, pod("a", corev1.PodRunning))
	ctx := context.Background()
	if err := m.AcquireHome(ctx, "a"); err != nil {
		t.Fatal(err)
	}
	p, _ := m.KC.CS.CoreV1().Pods(testNS).Get(ctx, "a", metav1.GetOptions{})
	if err := m.OwnHomeLock(ctx, p); err != nil {
		t.Fatal(err)
	}
	_ = m.KC.CS.CoreV1().Pods(testNS).Delete(ctx, "a", metav1.DeleteOptions{})
	if err := m.AcquireHome(ctx, "b"); err != nil {
		t.Fatalf("lock of a deleted pod must be reclaimable at once: %v", err)
	}
}

func TestHomeLockRaceHasOneWinner(t *testing.T) {
	m := newMgr(t, func(string) int { return 1 })
	ctx := context.Background()
	const n = 12
	var wg sync.WaitGroup
	var mu sync.Mutex
	wins := 0
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			name := string(rune('a' + i))
			if m.AcquireHome(ctx, name) == nil {
				mu.Lock()
				wins++
				mu.Unlock()
			}
		}(i)
	}
	wg.Wait()
	if wins != 1 {
		t.Fatalf("exactly one client may take the lock, %d did", wins)
	}
}

func TestReleaseHomeOnlyReleasesOwnLock(t *testing.T) {
	m := newMgr(t, none)
	ctx := context.Background()
	_ = m.AcquireHome(ctx, "a")
	m.ReleaseHome(ctx, "b")
	if holder(t, m) != "a" {
		t.Fatal("b must not release a's lock")
	}
	m.ReleaseHome(ctx, "a")
	if holder(t, m) != "" {
		t.Fatal("a's lock should be gone")
	}
}
