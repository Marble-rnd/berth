package lease

import (
	"context"
	"errors"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
)

// the refusals below are the API server's own texts, as seen on marble-workers
const (
	quotaCPUMem  = `pods "t-16" is forbidden: exceeded quota: berth-limits, requested: limits.cpu=16,limits.memory=32Gi, used: limits.cpu=16,limits.memory=32Gi, limited: limits.cpu=16,limits.memory=32Gi`
	quotaPods    = `pods "hot3" is forbidden: exceeded quota: berth-limits, requested: pods=1, used: pods=3, limited: pods=3`
	quotaCPUOnly = `pods "big" is forbidden: exceeded quota: berth-limits, requested: limits.cpu=8, used: limits.cpu=12, limited: limits.cpu=16`
)

func TestQuotaMessageForCPUAndMemory(t *testing.T) {
	q, ok := parseQuota(quotaCPUMem)
	if !ok {
		t.Fatal("did not parse")
	}
	got := quotaMessage(q, []leaseRef{{"t-16", "x86-16"}})
	want := "your quota allows 16 CPU and 32Gi; your leases use 16 CPU, 32Gi: t-16 (x86-16). This one asks for 16 CPU, 32Gi. End a lease with berth down NAME, or pick a smaller tier (berth tier ls)."
	if got != want {
		t.Errorf("\n got %q\nwant %q", got, want)
	}
}

func TestQuotaMessageForTheNumberOfLeases(t *testing.T) {
	q, ok := parseQuota(quotaPods)
	if !ok {
		t.Fatal("did not parse")
	}
	got := quotaMessage(q, []leaseRef{{"a", "x86-4"}, {"b", "x86-8"}, {"c", ""}})
	want := "your quota allows 3 leases at a time and you have 3: a (x86-4), b (x86-8), c. End a lease with berth down NAME to start another."
	if got != want {
		t.Errorf("\n got %q\nwant %q", got, want)
	}
}

func TestQuotaMessageForOneResourceAndNoNamedLeases(t *testing.T) {
	q, ok := parseQuota(quotaCPUOnly)
	if !ok {
		t.Fatal("did not parse")
	}
	got := quotaMessage(q, nil)
	want := "your quota allows 16 CPU; your leases use 12 CPU. This one asks for 8 CPU. End a lease with berth down NAME, or pick a smaller tier (berth tier ls)."
	if got != want {
		t.Errorf("\n got %q\nwant %q", got, want)
	}
}

func TestQuotaParseIsCarefulWithOtherErrors(t *testing.T) {
	for _, s := range []string{
		"",
		`pods "x" is forbidden: User "u" cannot create resource "pods"`,
		`pods "x" is forbidden: exceeded quota: berth-limits, requested: , used: pods=3, limited: pods=3`,
		`pods "x" is forbidden: exceeded quota: berth-limits, requested: pods, used: pods=3, limited: pods=3`,
	} {
		if _, ok := parseQuota(s); ok {
			t.Errorf("should not parse: %q", s)
		}
	}
}

func TestCreateErrorListsTheRunningLeasesAndKeepsOtherErrors(t *testing.T) {
	mk := func(name, tier string, phase corev1.PodPhase) *corev1.Pod {
		p := pod(name, phase)
		p.Labels = map[string]string{LabelLease: "true", LabelTier: tier}
		return p
	}
	m := newMgr(t, nil, mk("t-16", "x86-16", corev1.PodRunning), mk("old", "x86-4", corev1.PodSucceeded))
	err := m.createError(context.Background(), errors.New(quotaCPUMem))
	var qe *QuotaError
	if !errors.As(err, &qe) {
		t.Fatalf("want a QuotaError, got %v", err)
	}
	if !strings.Contains(err.Error(), "t-16 (x86-16)") || strings.Contains(err.Error(), "old") {
		t.Errorf("only running leases are listed: %q", err)
	}
	if strings.Contains(err.Error(), "exceeded quota") || strings.Contains(err.Error(), "limits.cpu") {
		t.Errorf("the API server's words must be gone: %q", err)
	}

	other := errors.New(`pods "x" is forbidden: violates PodSecurity`)
	got := m.createError(context.Background(), other)
	if !errors.Is(got, other) || !strings.HasPrefix(got.Error(), "create lease: ") {
		t.Errorf("another error keeps its text and its wrapper: %v", got)
	}
}
