package lease

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/Marble-rnd/berth/internal/kube"
)

// QuotaError is a refused lease start that berth explains: the person's quota is used up.
type QuotaError struct{ Msg string }

func (e *QuotaError) Error() string { return e.Msg }

// quotaText is the API server's refusal: `pods "t-16" is forbidden: exceeded quota: berth-limits, requested: limits.cpu=16,limits.memory=32Gi, used:
// limits.cpu=8,limits.memory=16Gi, limited: limits.cpu=16,limits.memory=32Gi`. The three lists name only the resources that did not fit.
var quotaText = regexp.MustCompile(`exceeded quota: ([A-Za-z0-9._-]+), requested: (.+?), used: (.+?), limited: (.+?)(?:$|\n|;)`)

// quotaFigure is one entry of a quota list: a resource and its quantity as the server wrote it.
type quotaFigure struct{ Resource, Qty string }

type quotaInfo struct{ Requested, Used, Limited []quotaFigure }

// parseQuota reads the three lists out of the refusal. ok is false when the text is not a quota refusal or does not parse, so the caller shows the
// original error.
func parseQuota(msg string) (quotaInfo, bool) {
	m := quotaText.FindStringSubmatch(msg)
	if m == nil {
		return quotaInfo{}, false
	}
	var q quotaInfo
	for i, dst := range []*[]quotaFigure{&q.Requested, &q.Used, &q.Limited} {
		for _, kv := range strings.Split(m[2+i], ",") {
			k, v, ok := strings.Cut(strings.TrimSpace(kv), "=")
			if !ok || k == "" || v == "" {
				return quotaInfo{}, false
			}
			*dst = append(*dst, quotaFigure{k, v})
		}
	}
	return q, len(q.Limited) > 0
}

// kind drops the quota's prefix: limits.cpu and requests.cpu are both "cpu".
func (f quotaFigure) kind() string {
	r := f.Resource
	r = strings.TrimPrefix(r, "limits.")
	return strings.TrimPrefix(r, "requests.")
}

// text writes a figure for a person: 16 CPU, 32Gi, 3 leases, 100Gi storage.
func (f quotaFigure) text() string {
	switch f.kind() {
	case "cpu":
		if q, err := resource.ParseQuantity(f.Qty); err == nil {
			v := q.AsApproximateFloat64()
			if v == float64(int64(v)) {
				return fmt.Sprintf("%d CPU", int64(v))
			}
			return fmt.Sprintf("%.1f CPU", v)
		}
		return f.Qty + " CPU"
	case "pods":
		if f.Qty == "1" {
			return "1 lease"
		}
		return f.Qty + " leases"
	case "memory":
		return f.Qty
	case "storage":
		return f.Qty + " storage"
	}
	return f.Qty + " " + f.kind()
}

func figures(fs []quotaFigure) []string {
	var out []string
	for _, f := range fs {
		out = append(out, f.text())
	}
	return out
}

// joinAnd writes a list as "a", "a and b" or "a, b and c".
func joinAnd(items []string) string {
	switch len(items) {
	case 0:
		return ""
	case 1:
		return items[0]
	}
	return strings.Join(items[:len(items)-1], ", ") + " and " + items[len(items)-1]
}

// leaseRef is a running lease of the person, for the sentence that says who holds the quota.
type leaseRef struct{ Name, Tier string }

func (l leaseRef) String() string {
	if l.Tier == "" {
		return l.Name
	}
	return l.Name + " (" + l.Tier + ")"
}

// quotaMessage is what a person reads instead of the API server's text.
func quotaMessage(q quotaInfo, leases []leaseRef) string {
	var names []string
	for _, l := range leases {
		names = append(names, l.String())
	}
	onlyLeases := true
	for _, f := range q.Limited {
		if f.kind() != "pods" {
			onlyLeases = false
		}
	}
	if onlyLeases { // the number of leases is the limit: no sizes to talk about
		s := fmt.Sprintf("your quota allows %s at a time", joinAnd(figures(q.Limited)))
		if len(names) > 0 {
			s += fmt.Sprintf(" and you have %d: %s", len(names), strings.Join(names, ", "))
		}
		return s + ". End a lease with berth down NAME to start another."
	}
	s := fmt.Sprintf("your quota allows %s; your leases use %s", joinAnd(figures(q.Limited)), strings.Join(figures(q.Used), ", "))
	if len(names) > 0 {
		s += ": " + strings.Join(names, ", ")
	}
	s += ". This one asks for " + strings.Join(figures(q.Requested), ", ")
	return s + ". End a lease with berth down NAME, or pick a smaller tier (berth tier ls)."
}

// createError turns the refusal to create a lease pod into plain words when it is the person's quota, and leaves any other error as it was.
func (m *Manager) createError(ctx context.Context, err error) error {
	q, ok := parseQuota(err.Error())
	if !ok {
		return fmt.Errorf("create lease: %w", err)
	}
	var leases []leaseRef
	if pods, perr := m.pods(ctx); perr == nil {
		for i := range pods {
			p := &pods[i]
			if kube.Finished(p) {
				continue
			}
			ref := leaseRef{Name: p.Name, Tier: p.Labels[LabelTier]}
			if kube.Terminating(p) {
				ref.Tier = strings.TrimSpace(ref.Tier + " ending")
			}
			leases = append(leases, ref)
		}
	}
	return &QuotaError{Msg: quotaMessage(q, leases)}
}
