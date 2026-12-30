package lease

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"

	"github.com/aws/aws-sdk-go-v2/aws"
	corev1 "k8s.io/api/core/v1"

	"github.com/Marble-rnd/berth/internal/awscred"
	"github.com/Marble-rnd/berth/internal/config"
	"github.com/Marble-rnd/berth/internal/eks"
	"github.com/Marble-rnd/berth/internal/kube"
)

// KubeconfigPath is where a lease's sessions look for their kubeconfig (the pod sets KUBECONFIG to it: see overlay.go).
const KubeconfigPath = "/run/berth/gen/kube-config"

// kubeTools are the tools the generated kubeconfig uses: kubectl, and the helper that logs it in.
var kubeTools = []string{"kubectl", "eks-auth"}

// kubePutScript writes the kubeconfig the way a credential file should be written: private, and replaced in one step (a half-written file is never seen).
// $1 is the path; the content is on stdin, never in an argument.
const kubePutScript = `f=$1; d=$(dirname "$f"); mkdir -p "$d" || exit 1; umask 077
t=$(mktemp "$d/.kube-config.XXXXXX") || exit 1
cat > "$t" || { rm -f "$t"; exit 1; }
chmod 600 "$t" && mv -f "$t" "$f" || { rm -f "$t"; exit 1; }`

// kubeEntries are the clusters of the person's config that berth can use: named, with a valid region, once each.
func kubeEntries(d *config.Delegation) []config.EKS {
	var out []config.EKS
	seen := map[string]bool{}
	for _, e := range d.Kube.EKS {
		if e.Name == "" || seen[e.Name] || !eks.ValidName(e.Name) || !eks.ValidRegion(eks.Region(e.Region)) {
			continue
		}
		seen[e.Name] = true
		e.Region = eks.Region(e.Region)
		out = append(out, e)
	}
	return out
}

// kubeAddTools adds kubectl and eks-auth to the lease's tools when the config names clusters, so a person does not have to ask for them. It never fails a
// start: when the lease cannot have them, kube is skipped with a plain note. enabled says whether the kubeconfig will be delivered.
func kubeAddTools(pr *Principal, d *config.Delegation, spec string, hasAWS bool, tools, notes []string) (outTools, outNotes []string, enabled bool) {
	if len(kubeEntries(d)) == 0 {
		return tools, notes, false
	}
	p := pr.Policy
	skip := func(why string) ([]string, []string, bool) {
		return tools, append(append([]string{}, notes...), "kube: skipped: "+why), false
	}
	switch {
	case p.ToolboxImage() == "":
		return skip("this cluster has no tools, and kubectl and eks-auth come from the toolbox")
	case strings.TrimSpace(spec) == "none":
		return skip("--tools none (kubectl and eks-auth are the tools it needs)")
	case !hasAWS:
		return skip("this lease has no AWS session to log in to EKS with")
	}
	have := map[string]bool{}
	for _, t := range tools {
		have[t] = true
	}
	var added []string
	for _, t := range kubeTools {
		if !have[t] {
			added = append(added, t)
		}
	}
	if len(added) == 0 {
		return tools, notes, true
	}
	want := append(append([]string{}, tools...), added...)
	out, more, err := config.ResolveTools(strings.Join(want, ","), p.ToolsDefault(pr.Class), p.ToolsAllowed(pr.Class))
	if err != nil {
		return skip("your class may not use " + strings.Join(kubeTools, "/"))
	}
	return out, append(append([]string{}, notes...), append([]string{fmt.Sprintf("tools: %s added (kube.eks in your config needs them)", strings.Join(added, ", "))}, more...)...), true
}

// kubeFixture is the test seam of the kind cluster: BERTH_EKS_FIXTURE names a JSON file with the answers DescribeCluster would give, so the whole path
// can be tried where EKS does not exist. Like BERTH_IMAGE it is honoured only on a kind cluster.
type kubeFixture map[string]struct {
	Endpoint string `json:"endpoint"`
	CA       string `json:"ca"`
	Error    string `json:"error"` // not_found, denied, timeout or other text
}

func (m *Manager) describeCluster(ctx context.Context, creds aws.Credentials, region, name string) (*eks.Cluster, error) {
	if f := m.Getenv("BERTH_EKS_FIXTURE"); f != "" && m.KC != nil && m.KC.IsLocal() {
		b, err := os.ReadFile(f)
		if err != nil {
			return nil, &eks.Error{Kind: eks.KindOther, Err: fmt.Errorf("BERTH_EKS_FIXTURE: %w", err)}
		}
		var fx kubeFixture
		if err := json.Unmarshal(b, &fx); err != nil {
			return nil, &eks.Error{Kind: eks.KindOther, Err: fmt.Errorf("BERTH_EKS_FIXTURE: %w", err)}
		}
		e, ok := fx[name]
		switch {
		case !ok || e.Error == "not_found":
			return nil, &eks.Error{Kind: eks.KindNotFound, Err: errors.New("ResourceNotFoundException")}
		case e.Error == "denied":
			return nil, &eks.Error{Kind: eks.KindDenied, Err: errors.New("AccessDeniedException")}
		case e.Error == "timeout":
			return nil, &eks.Error{Kind: eks.KindTimeout, Err: errors.New("context deadline exceeded")}
		case e.Error != "":
			return nil, &eks.Error{Kind: eks.KindOther, Err: errors.New(e.Error)}
		}
		return &eks.Cluster{Name: name, Region: region, Endpoint: e.Endpoint, CA: e.CA}, nil
	}
	return eks.Describe(ctx, creds, region, name)
}

// kubeFailure is the plain sentence for a failed lookup. id is the identity of the credentials (it may be empty).
func kubeFailure(name, region, profile string, id awscred.Identity, err error) string {
	var e *eks.Error
	kind := eks.KindOther
	if errors.As(err, &e) {
		kind = e.Kind
	}
	switch kind {
	case eks.KindNotFound:
		where := "in region " + region
		if id.Account != "" {
			where = "in account " + id.Account + ", region " + region
		}
		runs := ""
		if profile != "" {
			runs = "the lease runs as profile " + profile + "; "
		}
		return fmt.Sprintf("kube: %s: no cluster of that name %s (%sthe cluster may belong to another account: berth up --aws-profile PROFILE, or berth refresh --aws-profile PROFILE)", name, where, runs)
	case eks.KindDenied:
		who := ""
		switch {
		case profile != "" && id.Role != "":
			who = fmt.Sprintf(" for profile %s (role %s)", profile, id.Role)
		case profile != "":
			who = " for profile " + profile
		}
		return fmt.Sprintf("kube: %s: this AWS session may not look the cluster up (eks:DescribeCluster is denied%s): use a profile or role that can, berth refresh --aws-profile PROFILE", name, who)
	case eks.KindTimeout:
		return fmt.Sprintf("kube: %s: EKS in %s did not answer within %s: try again with berth refresh --only kube", name, region, eks.LookupTimeout)
	}
	return fmt.Sprintf("kube: %s: %s", name, oneLine(err.Error()))
}

// DeliverKube makes the kubeconfig of the configured clusters and puts it in the lease. creds is the credential document the lease has (the one it was
// given at start, or the current one at refresh). It says one line per cluster and never fails the caller: the number of clusters that work is returned.
// On a refresh, a cluster that could not be reached for a passing reason (a timeout) leaves the kubeconfig as it was, so a working context is not lost.
func (m *Manager) DeliverKube(ctx context.Context, lease string, creds []byte, profile string, entries []config.EKS, refresh bool) int {
	if len(entries) == 0 {
		return 0
	}
	c, err := awscred.CredentialsFromDoc(creds)
	if err != nil {
		m.logf("kube: skipped: %v", err)
		return 0
	}
	type result struct {
		cl  *eks.Cluster
		err error
	}
	res := make([]result, len(entries))
	var wg sync.WaitGroup
	for i, e := range entries {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cctx, cancel := context.WithTimeout(ctx, eks.LookupTimeout)
			defer cancel()
			cl, err := m.describeCluster(cctx, c, e.Region, e.Name)
			res[i] = result{cl, err}
		}()
	}
	wg.Wait()

	var id awscred.Identity
	var identified bool
	var good []eks.Cluster
	transient := false
	for i, r := range res {
		e := entries[i]
		if r.err == nil {
			good = append(good, *r.cl)
			m.logf("%s", r.cl.Line())
			continue
		}
		var ee *eks.Error
		if errors.As(r.err, &ee) && ee.Kind == eks.KindTimeout {
			transient = true
		}
		if !identified && (!errors.As(r.err, &ee) || ee.Kind == eks.KindNotFound || ee.Kind == eks.KindDenied) {
			id, identified = awscred.Identify(ctx, creds), true // one question to STS, only to name the account in a message
		}
		m.logf("%s", kubeFailure(e.Name, e.Region, profile, id, r.err))
	}
	if len(good) == 0 {
		return 0
	}
	if refresh && transient {
		m.logf("kube: left the kubeconfig as it was (a cluster could not be reached just now); berth refresh --only kube tries again")
		return len(good)
	}
	b, err := eks.Kubeconfig(good)
	if err != nil {
		m.logf("kube: %v", err)
		return 0
	}
	if err := kubePush(ctx, m, lease, b); err != nil {
		m.logf("kube: could not write the kubeconfig in the lease: %v", err)
		return 0
	}
	return len(good)
}

// kubePush is the push of the finished kubeconfig; the tests replace it.
var kubePush = func(ctx context.Context, m *Manager, lease string, data []byte) error {
	return m.putKubeconfig(ctx, lease, data)
}

// kubePutCommand is the command that writes the kubeconfig in a lease: a setup session (the lease's timers do not count it as a shell), the script, the
// path. The content is not in it: it goes over stdin.
func kubePutCommand() []string {
	return AsSetup([]string{sessionBin, "sh", "-c", kubePutScript, "_", KubeconfigPath})
}

// putKubeconfig writes the kubeconfig into the lease as a setup session: private, replaced atomically, content on stdin.
func (m *Manager) putKubeconfig(ctx context.Context, lease string, data []byte) error {
	var errBuf bytes.Buffer
	code, err := m.KC.Exec(ctx, kube.ExecOptions{Namespace: m.NS, Pod: lease, Container: Container,
		Command: kubePutCommand(), Stdin: bytes.NewReader(data), Stdout: io.Discard, Stderr: &errBuf})
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("exit %d: %s", code, oneLine(errBuf.String()))
	}
	return nil
}

// leaseHasTools says whether the pod has been given all of these tools (its berth/tools annotation lists them).
func leaseHasTools(pod *corev1.Pod, want ...string) bool {
	have := map[string]bool{}
	for _, t := range strings.Split(pod.Annotations[AnnoTools], ",") {
		have[t] = true
	}
	for _, t := range want {
		if !have[t] {
			return false
		}
	}
	return true
}

// printKubeInfo is the Kube line of berth info: the clusters of the config and what a lease started now would do with them.
func (m *Manager) printKubeInfo(pr *Principal, d *config.Delegation, hasAWS bool) {
	entries := kubeEntries(d)
	if len(entries) == 0 {
		return
	}
	var names []string
	for _, e := range entries {
		names = append(names, fmt.Sprintf("%s (%s)", e.Name, e.Region))
	}
	tools, notes, _ := leaseTools(pr, "")
	_, notes, on := kubeAddTools(pr, d, "", hasAWS, tools, notes)
	if !on {
		why := "not delivered"
		for _, n := range notes {
			if rest, ok := strings.CutPrefix(n, "kube: skipped: "); ok {
				why = "not delivered: " + rest
			}
		}
		fmt.Fprintf(m.Out, "Kube:        %s; %s\n", strings.Join(names, ", "), why)
		return
	}
	fmt.Fprintf(m.Out, "Kube:        %s: a lease gets kubectl and eks-auth, and the kubeconfig is made at start and by berth refresh\n", strings.Join(names, ", "))
}
