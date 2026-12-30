package lease

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// The scheduler's words for an unscheduled lease are for cluster operators ("0/10 nodes are available: 2 node(s) had untolerated taint(s) ..."). What a person
// needs to know is a few causes, in plain words: no node with enough free CPU yet (a new one is being started), the home volume ties the lease to one zone,
// the lease pool has hit its CPU limit, or no instance type of the pool can hold the tier. Taints and selectors are how berth keeps leases on their own
// nodes: always noise.

// schedFacts is everything read about one unscheduled lease.
type schedFacts struct {
	Message string   // the PodScheduled condition's message (kube-scheduler)
	Events  []string // messages of the events on the pod (kube-scheduler and Karpenter)
	CPU     string   // the lease's CPU request, "16"
	Memory  string   // the lease's memory request, "32Gi"
	Zone    string   // the zone of the home volume's disk, when it could be read
	HasHome bool     // the lease has a home volume
	// the lease pool Karpenter says is at its limit, and what could be read of it (empty when the person's RBAC does not allow it)
	LimitPool         string
	PoolUsed, PoolMax string
}

var (
	reVolumeAffinity = regexp.MustCompile(`(?i)PersistentVolume's node affinity|volume node affinity conflict`)
	reNoCPU          = regexp.MustCompile(`(?i)Insufficient cpu`)
	reNoMemory       = regexp.MustCompile(`(?i)Insufficient memory`)
	// Karpenter: `... all available instance types exceed limits for nodepool: "leases-amd64"` (the quotes and the colon vary between versions)
	reLimit = regexp.MustCompile(`(?i)exceed(?:s|ed)? (?:the )?limits? (?:for|of|on) node ?pool:? *"?([A-Za-z0-9][A-Za-z0-9._-]*)"?`)
	// Karpenter: `no instance type satisfied resources {"cpu":"16"} and requirements ...` / `no instance type met all requirements`
	reNoFit = regexp.MustCompile(`(?i)no instance types? (?:satisfied|met|has|have|can)|did not find (?:a )?(?:compatible )?instance type`)
	// Karpenter: reason Nominated, `Pod should schedule on: nodeclaim/leases-amd64-x7k2p`
	reLaunching = regexp.MustCompile(`(?i)should schedule on:? *(?:nodeclaim|node)/|nominated`)
)

// causes the note can name; the cause key changes when the explanation does, so berth says it again then (and not when only a number moved)
type schedCause int

const (
	causeUnknown schedCause = iota
	causeLaunching
	causeLimit
	causeNoFit
)

// classify reads the facts and says in plain words what the lease is waiting for. The key names the situation, without the numbers in it.
func classify(f schedFacts) (note, key, why string) {
	all := f.Message + "\n" + strings.Join(f.Events, "\n")
	cause := causeUnknown
	switch {
	case reLimit.MatchString(all):
		cause = causeLimit
	case reNoFit.MatchString(all):
		cause = causeNoFit
	case reLaunching.MatchString(all):
		cause = causeLaunching
	}
	pv := f.HasHome && reVolumeAffinity.MatchString(f.Message)
	needCPU, needMem := reNoCPU.MatchString(f.Message), reNoMemory.MatchString(f.Message)

	var qual []string
	if pv {
		if f.Zone != "" {
			qual = append(qual, "in zone "+f.Zone+" (your home volume lives there)")
		} else {
			qual = append(qual, "in the zone of your home volume")
		}
	}
	switch {
	case needCPU && needMem && f.CPU != "" && f.Memory != "":
		qual = append(qual, "with "+f.CPU+" CPU and "+f.Memory+" free")
	case needCPU && f.CPU != "":
		qual = append(qual, "with "+f.CPU+" CPU free")
	case needMem && f.Memory != "":
		qual = append(qual, "with "+f.Memory+" free")
	}
	need := "a node"
	if len(qual) > 0 {
		need += " " + strings.Join(qual, " ")
	}

	keyParts := []string{fmt.Sprint(cause)}
	if pv {
		keyParts = append(keyParts, "pv")
	}
	if needCPU {
		keyParts = append(keyParts, "cpu")
	}
	if needMem {
		keyParts = append(keyParts, "mem")
	}
	key = strings.Join(keyParts, "/")

	switch cause {
	case causeLimit:
		pool := "the lease pool"
		if f.LimitPool != "" {
			pool = "the lease pool " + f.LimitPool
		}
		numbers := ""
		if f.PoolUsed != "" && f.PoolMax != "" {
			numbers = " (" + f.PoolUsed + " of " + f.PoolMax + " vCPU in use)"
		}
		why = pool + " is at its CPU limit" + numbers + ", so no new node can start"
		return "waiting for " + need + ": " + why + "; it goes on when other leases end or idle nodes are removed (if this lasts, ask the cluster owner to raise the limit)", key, why
	case causeNoFit:
		size := "this tier"
		if f.CPU != "" {
			size = f.CPU + " CPU"
		}
		why = "no node type of the lease pool can hold " + size
		return "waiting for " + need + ": " + why + "; ask the cluster owner (berth tier ls shows the sizes)", key, why
	case causeLaunching:
		why = "a new node is being started for this lease"
		return "waiting for " + need + ": " + why + " (usually about a minute)", key, why
	}
	if len(qual) == 0 {
		why = "a new node is being started for this lease"
		return "waiting for a node: " + why + " (usually about a minute)", key, why
	}
	why = "a node with room is not there yet"
	return "waiting for " + need + ": " + why + " (berth asks the cluster for one)", key, why
}

// unscheduledNote gathers the facts for a lease that is not placed yet and classifies them. The reads (events, volume, pool) are repeated at most every few
// seconds per lease: the wait loop asks once a second.
func (m *Manager) unscheduledNote(ctx context.Context, p *corev1.Pod, message string) (note, key, why string) {
	const every = 5 * time.Second
	m.noteMu.Lock()
	c, ok := m.noteCache[p.Name]
	m.noteMu.Unlock()
	if ok && c.msg == message && time.Since(c.at) < every {
		return c.note, c.key, c.why
	}
	f := schedFacts{Message: message}
	if len(p.Spec.Containers) > 0 {
		r := p.Spec.Containers[0].Resources.Requests
		if q := r.Cpu(); q != nil && !q.IsZero() {
			f.CPU = q.String()
		}
		if q := r.Memory(); q != nil && !q.IsZero() {
			f.Memory = q.String()
		}
	}
	if evs, err := m.KC.CS.CoreV1().Events(m.NS).List(ctx, metav1.ListOptions{FieldSelector: "involvedObject.name=" + p.Name}); err == nil {
		sort.Slice(evs.Items, func(i, j int) bool { return evs.Items[i].LastTimestamp.Before(&evs.Items[j].LastTimestamp) })
		for _, e := range evs.Items {
			if e.InvolvedObject.Name == p.Name && e.Message != "" {
				f.Events = append(f.Events, e.Message)
			}
		}
		if len(f.Events) > 12 { // the latest say what is true now
			f.Events = f.Events[len(f.Events)-12:]
		}
	}
	for _, v := range p.Spec.Volumes {
		if v.PersistentVolumeClaim != nil {
			f.HasHome = true
			f.Zone = m.volumeZone(ctx, v.PersistentVolumeClaim.ClaimName)
		}
	}
	if mt := reLimit.FindStringSubmatch(strings.Join(f.Events, "\n") + "\n" + message); mt != nil {
		f.LimitPool = mt[1]
		f.PoolUsed, f.PoolMax, _ = m.poolUsage(ctx, mt[1])
	}
	note, key, why = classify(f)
	m.noteMu.Lock()
	if m.noteCache == nil {
		m.noteCache = map[string]cachedNote{}
	}
	m.noteCache[p.Name] = cachedNote{at: time.Now(), msg: message, note: note, key: key, why: why}
	m.noteMu.Unlock()
	return note, key, why
}

type cachedNote struct {
	at             time.Time
	msg            string
	note, key, why string
}

// notes is the memory of unscheduledNote; it sits in Manager as noteMu and noteCache.
type notes struct {
	noteMu    sync.Mutex
	noteCache map[string]cachedNote
}

// volumeZone is the availability zone an EBS disk (the home volume) lives in: the zone in its PersistentVolume's node affinity. It is "" when the person
// may not read volumes (they are cluster-wide) or the volume has no zone.
func (m *Manager) volumeZone(ctx context.Context, claim string) string {
	pvc, err := m.KC.CS.CoreV1().PersistentVolumeClaims(m.NS).Get(ctx, claim, metav1.GetOptions{})
	if err != nil || pvc.Spec.VolumeName == "" {
		return ""
	}
	pv, err := m.KC.CS.CoreV1().PersistentVolumes().Get(ctx, pvc.Spec.VolumeName, metav1.GetOptions{})
	if err != nil || pv.Spec.NodeAffinity == nil || pv.Spec.NodeAffinity.Required == nil {
		return ""
	}
	zone := ""
	for _, t := range pv.Spec.NodeAffinity.Required.NodeSelectorTerms {
		for _, e := range t.MatchExpressions {
			if len(e.Values) > 0 && strings.Contains(e.Key, "zone") {
				return e.Values[0]
			}
			if zone == "" && len(e.Values) > 0 {
				zone = e.Values[0]
			}
		}
	}
	return zone
}

// poolUsage reads how many vCPU a Karpenter node pool uses and may use. ok is false when it cannot be read (no permission, no such pool): the note then
// says it without numbers. Tests stand in for the cluster with PoolUsage.
func (m *Manager) poolUsage(ctx context.Context, pool string) (used, limit string, ok bool) {
	if m.PoolUsage != nil {
		return m.PoolUsage(ctx, pool)
	}
	defer func() {
		if recover() != nil { // a client without discovery (tests with a fake clientset)
			used, limit, ok = "", "", false
		}
	}()
	rc := m.KC.CS.Discovery().RESTClient()
	if rc == nil {
		return "", "", false
	}
	raw, err := rc.Get().AbsPath("/apis/karpenter.sh/v1/nodepools/" + pool).DoRaw(ctx)
	if err != nil {
		return "", "", false
	}
	var np struct {
		Spec   struct{ Limits map[string]string }
		Status struct{ Resources map[string]string }
	}
	if json.Unmarshal(raw, &np) != nil {
		return "", "", false
	}
	used, limit = np.Status.Resources["cpu"], np.Spec.Limits["cpu"]
	return used, limit, used != "" && limit != ""
}
