package lease

import (
	"context"
	"fmt"
	"io"
	"os"
	"sort"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/wait"

	"github.com/Marble-rnd/berth/internal/config"
	"github.com/Marble-rnd/berth/internal/kube"
)

// Manager does everything for one principal in one cluster.
type Manager struct {
	KC  *kube.Client
	Who string
	// Subject is the authenticated username when it is an email, and Groups come from the API server (see Identify).
	Subject string
	Groups  []string
	NS      string
	// Image overrides the policy's image; only set on a kind cluster (BERTH_IMAGE). ImageEnvIgnored says BERTH_IMAGE was set and not used.
	Image           string
	ImageEnvIgnored bool
	Getenv          func(string) string
	Out             io.Writer // data a command prints for its caller
	Err             io.Writer // messages for the person

	// SessionCount and Now exist so tests can stand in for a running lease and for the clock
	SessionCount func(ctx context.Context, lease string) int
	Now          func() time.Time
}

func NewManager(kc *kube.Client, user string, out, errw io.Writer) *Manager {
	who := Who(user)
	// The image is the cluster owner's choice, in the policy (image:). A person cannot pick one, except on a kind cluster, where BERTH_IMAGE tries
	// an image that is not in a policy yet. Elsewhere the variable is ignored (see Up), and admission would refuse an image outside the policy anyway.
	env := os.Getenv("BERTH_IMAGE")
	img := ""
	if kc.IsLocal() {
		img = env
	}
	return &Manager{KC: kc, Who: who, NS: Namespace(who), Image: img, ImageEnvIgnored: env != "" && !kc.IsLocal(), Getenv: os.Getenv, Out: out, Err: errw}
}

func (m *Manager) logf(format string, a ...any) { fmt.Fprintf(m.Err, format+"\n", a...) }

func (m *Manager) env(key, def string) string {
	if v := m.Getenv(key); v != "" {
		return v
	}
	return def
}

// Principal is what the cluster says about the person: their class and the policy that applies.
type Principal struct {
	Class  string
	Policy *config.Policy
	Raw    string // the stored policy text, empty when there is none
}

// Setup makes sure the principal's namespace exists, and reads the policy and their class.
func (m *Manager) Setup(ctx context.Context) (*Principal, error) {
	if err := m.ensureNamespace(ctx); err != nil {
		return nil, err
	}
	p := &Principal{}
	raw, ok, err := m.KC.ConfigMapValue(ctx, PolicyNamespace, PolicyName, "policy.yaml")
	if err != nil {
		return nil, err
	}
	if ok {
		if p.Policy, err = config.ParsePolicy([]byte(raw)); err != nil {
			return nil, err
		}
		p.Raw = raw
	}
	// the class: what the person's groups say, then the namespace label an admin set, then human. The admission policy decides the same way.
	if p.Class, err = p.Policy.ClassFor(m.Groups); err != nil {
		return nil, err
	}
	if p.Class == "" {
		p.Class = m.KC.NamespaceLabel(ctx, m.NS, LabelClass)
	}
	if p.Class == "" {
		p.Class = "human"
	}
	return p, nil
}

// Delegation reads the principal's stored delegation config (empty when there is none).
func (m *Manager) Delegation(ctx context.Context) (*config.Delegation, string, error) {
	raw, _, err := m.KC.ConfigMapValue(ctx, m.NS, DelegationName, "delegation.yaml")
	if err != nil {
		return nil, "", err
	}
	d, err := config.ParseDelegation([]byte(raw))
	return d, raw, err
}

// ImageFor is the image a lease of this tier runs: the override on a kind cluster, otherwise the policy's. There is no built-in default, so a
// cluster whose owner has not named an image says so, and nothing runs something nobody chose.
func (m *Manager) ImageFor(pr *Principal, tier string) (string, error) {
	if m.Image != "" {
		return m.Image, nil
	}
	if img := pr.Policy.ImageFor(pr.Class, tier); img != "" {
		return img, nil
	}
	return "", fmt.Errorf("the policy names no image for class %s, tier %s: an admin sets image: in %s/%s (defaults.image, or per class or tier)",
		pr.Class, tier, PolicyNamespace, PolicyName)
}

// BuiltinQuota is a principal's quota when neither the policy nor the environment says otherwise.
var BuiltinQuota = config.QuotaValues{Pods: "3", CPU: "32", Memory: "64Gi", Storage: "100Gi"}

func (m *Manager) quotaDefaults() config.QuotaValues {
	return config.QuotaValues{
		Pods: m.env("BERTH_MAX_PODS", BuiltinQuota.Pods), CPU: m.env("BERTH_MAX_CPU", BuiltinQuota.CPU),
		Memory: m.env("BERTH_MAX_MEM", BuiltinQuota.Memory), Storage: m.env("BERTH_MAX_STORAGE", BuiltinQuota.Storage),
	}
}

// ask reads what the principal requested: BERTH_GRACE/IDLE/TTL win over the config's lease: section.
func (m *Manager) ask(d *config.Delegation) (config.Ask, error) {
	var a config.Ask
	for _, f := range []struct {
		env  string
		cfg  *config.Scalar
		dest **int
	}{{"BERTH_GRACE", d.Lease.Grace, &a.Grace}, {"BERTH_IDLE", d.Lease.Idle, &a.Idle}, {"BERTH_TTL", d.Lease.TTL, &a.TTL}} {
		v := m.Getenv(f.env)
		if v == "" && f.cfg != nil {
			v = string(*f.cfg)
		}
		if v == "" {
			continue
		}
		n, err := config.ParseSeconds(v)
		if err != nil {
			return a, fmt.Errorf("%s: %w", f.env, err)
		}
		*f.dest = &n
	}
	return a, nil
}

// Limits resolves the timers for a tier, clamping a request to the policy maximum.
func (m *Manager) Limits(p *Principal, d *config.Delegation, tier string) (config.Limits, error) {
	a, err := m.ask(d)
	if err != nil {
		return config.Limits{}, err
	}
	l, notes, err := p.Policy.Resolve(p.Class, tier, a)
	for _, n := range notes {
		m.logf("%s", n)
	}
	return l, err
}

func (m *Manager) pods(ctx context.Context) ([]corev1.Pod, error) {
	l, err := m.KC.CS.CoreV1().Pods(m.NS).List(ctx, metav1.ListOptions{LabelSelector: LabelLease})
	if err != nil {
		return nil, err
	}
	sort.Slice(l.Items, func(i, j int) bool { return l.Items[i].CreationTimestamp.Before(&l.Items[j].CreationTimestamp) })
	return l.Items, nil
}

// Pick names the lease to use: the given one, or the only running one.
func (m *Manager) Pick(ctx context.Context, name string) (string, error) {
	if name != "" {
		return name, nil
	}
	pods, err := m.pods(ctx)
	if err != nil {
		return "", err
	}
	var live []string
	for i := range pods {
		if !kube.Finished(&pods[i]) && !kube.Terminating(&pods[i]) {
			live = append(live, pods[i].Name)
		}
	}
	switch len(live) {
	case 1:
		return live[0], nil
	case 0:
		return "", fmt.Errorf("no running lease (berth ls)")
	}
	return "", fmt.Errorf("several running leases: name one (berth ls)")
}

func age(t time.Time) string {
	d := time.Since(t).Round(time.Second)
	switch {
	case d >= 24*time.Hour:
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	case d >= time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	case d >= time.Minute:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	}
	return fmt.Sprintf("%ds", int(d.Seconds()))
}

func (m *Manager) List(ctx context.Context) error {
	pods, err := m.pods(ctx)
	if err != nil {
		return err
	}
	if len(pods) == 0 {
		fmt.Fprintln(m.Out, "no leases")
		return nil
	}
	tw := tabwriter.NewWriter(m.Out, 0, 4, 3, ' ', 0)
	fmt.Fprintln(tw, "NAME\tSTATUS\tAGE\tTIER\tHOME")
	for _, p := range pods {
		status := string(p.Status.Phase)
		if p.Status.Phase == corev1.PodSucceeded {
			status = "Completed"
		}
		if kube.Terminating(&p) {
			status = "Terminating"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", p.Name, status, age(p.CreationTimestamp.Time), p.Labels[LabelTier], p.Labels[LabelHome])
	}
	return tw.Flush()
}

func (m *Manager) Down(ctx context.Context, name string) error {
	name, err := m.Pick(ctx, name)
	if err != nil {
		return err
	}
	bg := metav1.DeletePropagationBackground
	if err := m.KC.CS.CoreV1().Pods(m.NS).Delete(ctx, name, metav1.DeleteOptions{PropagationPolicy: &bg}); err != nil {
		return err
	}
	fmt.Fprintf(m.Out, "pod %q deleted\n", name)
	return nil
}

const countSessions = `n=0; for f in /tmp/berth-sessions/*; do [ -e "$f" ] && kill -0 "$(basename "$f")" 2>/dev/null && n=$((n+1)); done; echo $n`

// LiveSessions counts the shells, execs and running jobs of a lease. It answers 1 when it cannot ask, so a lease is never ended by mistake.
func (m *Manager) LiveSessions(ctx context.Context, name string) int {
	var out strings.Builder
	code, err := m.KC.Exec(ctx, kube.ExecOptions{Namespace: m.NS, Pod: name, Container: Container, Command: []string{"bash", "-c", countSessions}, Stdout: &out})
	if err != nil || code != 0 {
		return 1
	}
	n, err := strconv.Atoi(strings.TrimSpace(out.String()))
	if err != nil {
		return 1
	}
	return n
}

func (m *Manager) waitGone(ctx context.Context, name string) error {
	return wait.PollUntilContextTimeout(ctx, time.Second, 90*time.Second, true, func(ctx context.Context) (bool, error) {
		_, err := m.KC.CS.CoreV1().Pods(m.NS).Get(ctx, name, metav1.GetOptions{})
		return apierrors.IsNotFound(err), nil
	})
}

func (m *Manager) deletePod(ctx context.Context, name string) error {
	if err := m.KC.CS.CoreV1().Pods(m.NS).Delete(ctx, name, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
		return err
	}
	return m.waitGone(ctx, name)
}
