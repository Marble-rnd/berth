package kube

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

func pod(name string, phase corev1.PodPhase, deleting bool) *corev1.Pod {
	p := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "ns"}, Status: corev1.PodStatus{Phase: phase}}
	if deleting {
		now := metav1.NewTime(time.Now())
		p.DeletionTimestamp = &now
	}
	return p
}

func TestARawContainerNotFoundBecomesAnEndedLease(t *testing.T) {
	raw := errors.New(`unable to upgrade streaming request: websocket: bad handshake (500 Internal Server Error): container not found ("main")`)
	o := ExecOptions{Namespace: "ns", Pod: "l1"}

	for name, tc := range map[string]struct {
		pods    []*corev1.Pod
		ended   bool
		wantSub string
	}{
		"finished":    {[]*corev1.Pod{pod("l1", corev1.PodSucceeded, false)}, true, "it finished"},
		"failed":      {[]*corev1.Pod{pod("l1", corev1.PodFailed, false)}, true, "it failed"},
		"terminating": {[]*corev1.Pod{pod("l1", corev1.PodRunning, true)}, true, "being removed"},
		"gone":        {nil, true, "there is no lease l1"},
		"alive":       {[]*corev1.Pod{pod("l1", corev1.PodRunning, false)}, false, ""},
	} {
		t.Run(name, func(t *testing.T) {
			cs := fake.NewSimpleClientset()
			for _, p := range tc.pods {
				if _, err := cs.CoreV1().Pods("ns").Create(context.Background(), p, metav1.CreateOptions{}); err != nil {
					t.Fatal(err)
				}
			}
			got := (&Client{CS: cs}).explainExecError(context.Background(), o, raw)
			var ee *EndedError
			if tc.ended {
				if !errors.As(got, &ee) {
					t.Fatalf("want an EndedError, got %v", got)
				}
				if !strings.Contains(got.Error(), tc.wantSub) || strings.Contains(got.Error(), "container not found") || (!ee.Missing && !strings.Contains(got.Error(), "lease l1 has ended")) {
					t.Fatalf("message not plain: %q", got)
				}
			} else if errors.As(got, &ee) || got != raw {
				t.Fatalf("a running pod must keep the original error, got %v", got)
			}
		})
	}
}

// the node of an ended lease is often already gone: the API server then times out dialing it
func TestADialTimeoutToAnEndedLeasesNodeIsAnEndedLease(t *testing.T) {
	dial := errors.New("unable to upgrade streaming request: error dialing backend: dial tcp 10.0.0.1:10250: i/o timeout")
	cs := fake.NewSimpleClientset(pod("l1", corev1.PodSucceeded, false))
	got := (&Client{CS: cs}).explainExecError(context.Background(), ExecOptions{Namespace: "ns", Pod: "l1"}, dial)
	var ee *EndedError
	if !errors.As(got, &ee) || strings.Contains(got.Error(), "dial") {
		t.Fatalf("want a plain ended-lease message, got %v", got)
	}
}

func TestAnErrorOnALivePodIsKeptAndCtrlCIsNotAnEndedLease(t *testing.T) {
	other := errors.New("dial tcp: i/o timeout")
	cs := fake.NewSimpleClientset(pod("l1", corev1.PodRunning, false))
	if got := (&Client{CS: cs}).explainExecError(context.Background(), ExecOptions{Namespace: "ns", Pod: "l1"}, other); got != other {
		t.Fatalf("a running pod keeps the original error, got %v", got)
	}
	ended := fake.NewSimpleClientset(pod("l1", corev1.PodSucceeded, false))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	cancelled := errors.New("context canceled")
	if got := (&Client{CS: ended}).explainExecError(ctx, ExecOptions{Namespace: "ns", Pod: "l1"}, cancelled); got != cancelled {
		t.Fatalf("Ctrl-C must not be explained as an ended lease, got %v", got)
	}
}
