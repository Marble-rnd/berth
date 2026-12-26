package lease

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strings"
	"text/tabwriter"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/Marble-rnd/berth/internal/awscred"
	"github.com/Marble-rnd/berth/internal/config"
)

// ---- stored secrets: Secret berth-secrets, delivered as environment variables named in the config

func (m *Manager) secretsObject(ctx context.Context, create bool) (*corev1.Secret, error) {
	s, err := m.KC.CS.CoreV1().Secrets(m.NS).Get(ctx, SecretsName, metav1.GetOptions{})
	if apierrors.IsNotFound(err) && create {
		if err := m.ensureNamespace(ctx); err != nil {
			return nil, err
		}
		return m.KC.CS.CoreV1().Secrets(m.NS).Create(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: SecretsName, Namespace: m.NS}}, metav1.CreateOptions{})
	}
	return s, err
}

func (m *Manager) SecretSet(ctx context.Context, name, value string) error {
	s, err := m.secretsObject(ctx, true)
	if err != nil {
		return err
	}
	if s.Data == nil {
		s.Data = map[string][]byte{}
	}
	s.Data[name] = []byte(value)
	_, err = m.KC.CS.CoreV1().Secrets(m.NS).Update(ctx, s, metav1.UpdateOptions{})
	return err
}

func (m *Manager) SecretDelete(ctx context.Context, name string) error {
	s, err := m.secretsObject(ctx, false)
	if err != nil {
		return fmt.Errorf("no stored secret %s", name)
	}
	if _, ok := s.Data[name]; !ok {
		return fmt.Errorf("no stored secret %s", name)
	}
	delete(s.Data, name)
	_, err = m.KC.CS.CoreV1().Secrets(m.NS).Update(ctx, s, metav1.UpdateOptions{})
	return err
}

// SecretNames lists names only: values are never shown.
func (m *Manager) SecretNames(ctx context.Context) ([]string, error) {
	s, err := m.secretsObject(ctx, false)
	if apierrors.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []string
	for k := range s.Data {
		out = append(out, k)
	}
	sort.Strings(out)
	return out, nil
}

// ---- the principal's delegation config

func (m *Manager) ConfigShow(ctx context.Context) (string, error) {
	_, raw, err := m.Delegation(ctx)
	return raw, err
}

// ConfigStore validates the YAML, prints lint warnings (the config is stored either way) and stores it.
func (m *Manager) ConfigStore(ctx context.Context, raw []byte) error {
	if _, err := config.ParseDelegation(raw); err != nil {
		return err
	}
	for _, w := range config.LintDelegation(raw) {
		m.logf("config: %s", w)
	}
	if err := m.ensureNamespace(ctx); err != nil {
		return err
	}
	if err := m.KC.ApplyConfigMap(ctx, &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: DelegationName, Namespace: m.NS},
		Data:       map[string]string{"delegation.yaml": string(raw)},
	}); err != nil {
		return err
	}
	m.logf("config stored in %s", m.NS)
	return nil
}

func (m *Manager) ConfigCheck(ctx context.Context) error {
	raw, err := m.ConfigShow(ctx)
	if err != nil {
		return err
	}
	for _, w := range config.LintDelegation([]byte(raw)) {
		m.logf("config: %s", w)
	}
	m.logf("checked")
	return nil
}

const configTemplate = `# berth delegation config: what your leases receive. Applies to leases started after you save.
# The AWS credentials themselves are chosen per lease, not here: berth up --aws-profile NAME, or AWS_PROFILE (see: berth aws).
aws:
  # source: none         # your AWS session is delivered by default; "none" turns AWS delivery off
  # region: us-east-2
  # tiers: [4cores, 16cores]   # which tiers get AWS credentials (default: all)
# kube:
#   eks:                 # kubeconfig for these clusters is prepared in the lease (needs AWS credentials)
#     - { name: staging, region: us-east-2 }
# env:                   # variables to pass into leases: the NAME is an allow-list; the value comes from your shell
#                        # (export NAME=...) or, if unset there, from ` + "`berth secret set NAME`" + `. from: auto (default) | shell | secret
#   - { name: NPM_TOKEN, modes: [ephemeral, home], tiers: [4cores, 16cores] }
# files:                 # laptop files delivered read-only to /run/berth/files (memory, never the home); env points at the copy
#   - { src: ~/.npmrc, env: NPM_CONFIG_USERCONFIG, link: ~/.npmrc }   # link: also symlink it into the lease's home (for tools that ignore env)
`

// ConfigEdit opens the config in $VISUAL or $EDITOR, validates it, and stores it. An invalid edit is offered again; nothing is stored if you stop.
func (m *Manager) ConfigEdit(ctx context.Context, ask func(string) bool) error {
	current, err := m.ConfigShow(ctx)
	if err != nil {
		return err
	}
	if current == "" {
		current = configTemplate
	}
	f, err := os.CreateTemp("", "berth-*.yaml")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	f.WriteString(current)
	f.Close()
	editor := m.Getenv("VISUAL")
	if editor == "" {
		editor = m.Getenv("EDITOR")
	}
	if editor == "" {
		editor = "vi"
	}
	for {
		cmd := exec.CommandContext(ctx, "sh", "-c", editor+` "$1"`, "sh", f.Name())
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("editor: %w", err)
		}
		b, err := os.ReadFile(f.Name())
		if err != nil {
			return err
		}
		if string(b) == current {
			m.logf("no changes")
			return nil
		}
		if _, perr := config.ParseDelegation(b); perr != nil {
			m.logf("invalid YAML: %v", perr)
			if ask != nil && ask("edit again? [Y/n] ") {
				continue
			}
			m.logf("discarded")
			return nil
		}
		return m.ConfigStore(ctx, b)
	}
}

// ---- admin policy

func (m *Manager) PolicyShow(ctx context.Context) (string, error) {
	raw, _, err := m.KC.ConfigMapValue(ctx, PolicyNamespace, PolicyName, "policy.yaml")
	return raw, err
}

func (m *Manager) PolicyCheck(ctx context.Context) error {
	raw, err := m.PolicyShow(ctx)
	if err != nil {
		return err
	}
	for _, w := range config.LintPolicy([]byte(raw)) {
		m.logf("policy: %s", w)
	}
	m.logf("checked")
	return nil
}

// PolicyApply stores the policy. It needs rights on the berth-system namespace: an admin does this.
func (m *Manager) PolicyApply(ctx context.Context, raw []byte) error {
	if _, err := config.ParsePolicy(raw); err != nil {
		return err
	}
	for _, w := range config.LintPolicy(raw) {
		m.logf("policy: %s", w)
	}
	if err := m.KC.EnsureNamespace(ctx, PolicyNamespace, nil); err != nil {
		return err
	}
	if err := m.KC.ApplyConfigMap(ctx, &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: PolicyName, Namespace: PolicyNamespace},
		Data:       map[string]string{"policy.yaml": string(raw)},
	}); err != nil {
		return err
	}
	m.logf("policy stored")
	return nil
}

// ShowLimits prints what applies to this principal: the images its class may start, the tiers, and when a lease ends. all adds the images the class
// may not use.
func (m *Manager) ShowLimits(ctx context.Context, all bool) error {
	pr, err := m.Setup(ctx)
	if err != nil {
		return err
	}
	d, _, err := m.Delegation(ctx)
	if err != nil {
		return err
	}
	p := pr.Policy
	src := "none (built-in defaults)"
	if p != nil {
		src = PolicyNamespace + "/" + PolicyName
	}
	fmt.Fprintf(m.Out, "principal %s · class %s · policy: %s\n", m.Who, pr.Class, src)
	if img := p.OverlayImage(); img != "" {
		sudo := "not allowed"
		if p.SudoAllowed(pr.Class) {
			sudo = "allowed (berth up --sudo)"
		}
		fmt.Fprintf(m.Out, "  overlay: %s (%s) · sudo: %s\n", img, p.OverlayMode(), sudo)
	}
	tw := tabwriter.NewWriter(m.Out, 0, 4, 3, ' ', 0)
	if p.HasImages() {
		fmt.Fprintln(m.Out, "\nIMAGES (berth up IMAGE [--tier TIER])")
		head := "  NAME\tTIER\tTIERS\tPLATFORMS\t"
		if all {
			head += "ALLOWED\t"
		}
		fmt.Fprintln(tw, head+"IMAGE")
		for _, n := range p.ImageNames() {
			if !all && !p.AllowedImage(pr.Class, n) {
				continue
			}
			def, _ := p.Image(n)
			row := fmt.Sprintf("  %s\t%s\t%s\t%s\t", n, def.Tier, strings.Join(def.Tiers, ","), strings.Join(platformsOf(p, def.Tiers), ","))
			if all {
				if p.AllowedImage(pr.Class, n) {
					row += "yes\t"
				} else {
					row += "NO\t"
				}
			}
			fmt.Fprintln(tw, row+ShortImage(def.Image))
		}
		if err := tw.Flush(); err != nil {
			return err
		}
	}
	fmt.Fprintln(m.Out, "\nTIERS (size and platform)")
	fmt.Fprintln(tw, "  NAME\tPLATFORM\tCPU\tMEMORY\tALLOWED")
	for _, t := range p.TierNames() {
		def, _ := p.Tier(t)
		allowed := "yes"
		if !p.AllowedTier(pr.Class, t) {
			allowed = "NO"
		}
		plat := def.Platform()
		if plat == "" {
			plat = "any"
		}
		fmt.Fprintf(tw, "  %s\t%s\t%s\t%s\t%s\n", t, plat, def.CPU, def.Memory, allowed)
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	a, err := m.ask(d)
	if err != nil {
		return err
	}
	l, _, err := p.Resolve(pr.Class, p.DefaultTier(), a)
	if err != nil {
		return err
	}
	fmt.Fprintf(m.Out, "\nA lease ends %s after your last shell closes, %s after it starts if you never open one, and %s after it starts at the latest (up to %s).\n",
		config.FormatSeconds(l.Grace), config.FormatSeconds(l.Idle), config.FormatSeconds(l.TTL), config.FormatSeconds(l.MaxTTL))
	if !p.HasImages() {
		fmt.Fprintln(m.Out, "The policy names no images: leases take the image from BERTH_IMAGE (local clusters only).")
	}
	return nil
}

// platformsOf lists the platforms of the given tiers, each once, in order; a tier with no arch in its node selector counts as "any".
func platformsOf(p *config.Policy, tiers []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, t := range tiers {
		def, _ := p.Tier(t)
		pl := def.Platform()
		if pl == "" {
			pl = "any"
		}
		if !seen[pl] {
			seen[pl] = true
			out = append(out, pl)
		}
	}
	return out
}

// ShortImage trims an image reference for a table: the registry host stays, a digest is cut to its first 12 hex digits.
func ShortImage(ref string) string {
	if i := strings.Index(ref, "@sha256:"); i >= 0 && len(ref) > i+8+12 {
		return ref[:i+8+12] + "…"
	}
	return ref
}

// AWSPreview says which credentials a lease would get, without printing them.
func (m *Manager) AWSPreview(ctx context.Context, profile string, allowStatic bool) error {
	res, err := awscred.Resolve(ctx, awscred.Options{FlagProfile: profile, AllowStatic: allowStatic, Getenv: m.Getenv, Say: func(s string) { m.logf("aws: %s", s) }})
	if err != nil {
		m.logf("aws: %s", err)
		fmt.Fprintln(m.Out, "would deliver: nothing")
		return fmt.Errorf("nothing to deliver")
	}
	exp := "unknown"
	if res.Expires != nil {
		exp = res.Expires.Format("2006-01-02T15:04:05Z07:00")
	}
	fmt.Fprintf(m.Out, "would deliver: %s; expires %s\n", res.From, exp)
	return nil
}

var _ = strings.TrimSpace
