package lease

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/utils/ptr"

	"github.com/Marble-rnd/berth/internal/awscred"
	"github.com/Marble-rnd/berth/internal/config"
	"github.com/Marble-rnd/berth/internal/kube"
)

type UpOptions struct {
	Tier, Name  string
	Home        bool
	NoAWS       bool
	AWSProfile  string // --aws-profile
	AllowStatic bool
}

const maxFile = 256 * 1024

func expandHome(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") {
		if h, err := os.UserHomeDir(); err == nil {
			return filepath.Join(h, strings.TrimPrefix(p, "~"))
		}
	}
	return p
}

func inLeaseHome(p string) string {
	if strings.HasPrefix(p, "~/") {
		return "/home/runner/" + strings.TrimPrefix(p, "~/")
	}
	return p
}

type shellValue struct{ name, value string }

// Up creates a lease and waits until its Docker daemon is ready.
func (m *Manager) Up(ctx context.Context, o UpOptions) error {
	if o.Tier == "" {
		o.Tier = "tiny"
	}
	if _, ok := Tiers[o.Tier]; !ok {
		return fmt.Errorf("unknown tier %s (tiers: tiny, 4cores, 16cores)", o.Tier)
	}
	if o.Name == "" {
		o.Name = fmt.Sprintf("%s-%s", o.Tier, time.Now().Format("150405"))
	}
	if !ValidName(o.Name) {
		return fmt.Errorf("lease name '%s' must be lowercase letters, digits and '-' (max 63)", o.Name)
	}

	pr, err := m.Setup(ctx)
	if err != nil {
		return err
	}
	if !pr.Policy.AllowedTier(pr.Class, o.Tier) {
		return fmt.Errorf("tier %s is not allowed for class '%s' (see berth limits)", o.Tier, pr.Class)
	}
	if err := m.KC.ApplyQuota(ctx, BuildQuota(m.NS, pr.Policy.QuotaFor(pr.Class, m.quotaDefaults()))); err != nil {
		return fmt.Errorf("quota: %w", err)
	}
	d, rawCfg, err := m.Delegation(ctx)
	if err != nil {
		return err
	}
	for _, w := range config.LintDelegation([]byte(rawCfg)) {
		if strings.HasPrefix(w, "aws.profile is ignored") {
			m.logf("aws: %s", w)
		}
	}

	// an existing lease of this name
	if p, err := m.KC.CS.CoreV1().Pods(m.NS).Get(ctx, o.Name, metav1.GetOptions{}); err == nil {
		if !kube.Finished(p) && !kube.Terminating(p) {
			return fmt.Errorf("lease %s already exists (%s): berth shell %s", o.Name, p.Status.Phase, o.Name)
		}
		// an ended lease, or one that is still being deleted, is replaced: wait until the name is free
		if err := m.deletePod(ctx, o.Name); err != nil {
			return err
		}
	}

	if o.Home {
		if err := m.freeHome(ctx); err != nil {
			return err
		}
		pvc := BuildPVC(m.NS, m.Getenv("BERTH_HOME_SIZE"), m.Getenv("BERTH_HOME_SC"), m.Getenv("BERTH_HOME_ACCESS"))
		if err := m.KC.ApplyPVC(ctx, pvc); err != nil {
			return fmt.Errorf("home volume: %w", err)
		}
	}

	limits, err := m.Limits(pr, d, o.Tier)
	if err != nil {
		return err
	}
	note := ""
	if pr.Policy == nil {
		note = " (no berth-policy found: built-in defaults)"
	}
	m.logf("limits: class=%s tier=%s grace=%s idle=%s ttl=%s%s", pr.Class, o.Tier,
		config.FormatSeconds(limits.Grace), config.FormatSeconds(limits.Idle), config.FormatSeconds(limits.TTL), note)

	mode := "ephemeral"
	if o.Home {
		mode = "home"
	}
	params := Params{
		Name: o.Name, Tier: o.Tier, Who: m.Who, Namespace: m.NS, Image: m.Image,
		Home: o.Home, Local: m.KC.IsLocal(), Limits: limits, Region: d.AWS.Region,
		WorkSize: m.Getenv("BERTH_WORK_SIZE"), WorkDir: m.Getenv("BERTH_WORKDIR"), HostGateway: m.Getenv("BERTH_HOST_GATEWAY"),
		HasDelegation: rawCfg != "", FileEnv: map[string]string{},
	}

	// --- AWS credentials
	if !o.NoAWS && d.AWSApplies(o.Tier) {
		res, err := awscred.Resolve(ctx, awscred.Options{
			FlagProfile: o.AWSProfile, AllowStatic: o.AllowStatic, Getenv: m.Getenv,
			Say: func(s string) { m.logf("aws: %s", s) },
		})
		if err != nil {
			m.logf("aws: %s", err)
			m.logf("aws: continuing without AWS credentials")
		} else {
			sec := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "creds-" + o.Name, Namespace: m.NS}, Data: map[string][]byte{"aws.json": res.JSON}}
			if err := m.KC.ApplySecret(ctx, sec); err != nil {
				return fmt.Errorf("credentials secret: %w", err)
			}
			params.HasCreds, params.AWSProfile = true, res.Profile
			exp := "unknown"
			if res.Expires != nil {
				exp = res.Expires.Format(time.RFC3339)
			}
			m.logf("aws: delivering %s, expires %s", res.From, exp)
		}
	}

	// --- environment variables: the name is an allow-list entry; the value comes from the shell or from a stored secret
	stored := map[string]bool{}
	if s, err := m.KC.CS.CoreV1().Secrets(m.NS).Get(ctx, SecretsName, metav1.GetOptions{}); err == nil {
		for k := range s.Data {
			stored[k] = true
		}
	}
	shellData := map[string][]byte{}
	var delivering []string
	for _, e := range d.Env {
		if e.Name == "" || !config.Applies(e.Modes, e.Tiers, mode, o.Tier) {
			continue
		}
		v := m.Getenv(e.Name)
		switch {
		case e.From != "secret" && v != "":
			shellData[e.Name] = []byte(v)
			params.EnvRefs = append(params.EnvRefs, EnvRef{Name: e.Name, Secret: "env-" + o.Name, Key: e.Name})
			delivering = append(delivering, e.Name+"(shell)")
		case e.From != "shell" && stored[e.Name]:
			params.EnvRefs = append(params.EnvRefs, EnvRef{Name: e.Name, Secret: SecretsName, Key: e.Name})
			delivering = append(delivering, e.Name+"(stored)")
		default:
			m.logf("env: %s is in your config but has no value (export it in your shell, or: berth secret set %s); this lease will not have it", e.Name, e.Name)
		}
	}
	if len(delivering) > 0 {
		m.logf("env: delivering %s ", strings.Join(delivering, " "))
	}
	if len(shellData) > 0 {
		sec := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "env-" + o.Name, Namespace: m.NS}, Data: shellData}
		if err := m.KC.ApplySecret(ctx, sec); err != nil {
			return fmt.Errorf("environment secret: %w", err)
		}
	}

	// --- files: delivered read-only to /run/berth/files, never into the home
	fileData := map[string][]byte{}
	var fnames []string
	for _, f := range d.Files {
		if f.Src == "" || !config.Applies(f.Modes, f.Tiers, mode, o.Tier) {
			continue
		}
		src := expandHome(f.Src)
		st, err := os.Stat(src)
		if err != nil || !st.Mode().IsRegular() {
			m.logf("files: %s does not exist; skipping", src)
			continue
		}
		if st.Size() > maxFile {
			m.logf("files: %s is larger than 256KiB; skipping", src)
			continue
		}
		name := f.Name
		if name == "" {
			name = strings.TrimPrefix(filepath.Base(src), ".")
		}
		if _, dup := fileData[name]; dup {
			m.logf("files: two entries map to the name '%s'; skipping %s", name, src)
			continue
		}
		b, err := os.ReadFile(src)
		if err != nil {
			m.logf("files: %s: %v; skipping", src, err)
			continue
		}
		fileData[name] = b
		fnames = append(fnames, name)
		if f.Env != "" {
			params.FileEnv[f.Env] = name
		}
		if f.Link != "" {
			link := inLeaseHome(f.Link)
			if strings.HasPrefix(link, "/home/runner/") && len(link) > len("/home/runner/") {
				params.Links = append(params.Links, Link{Path: link, Target: "/run/berth/files/" + name})
			} else {
				m.logf("files: link '%s' must be under ~/ (skipped)", f.Link)
			}
		}
	}
	if len(fileData) > 0 {
		sort.Strings(fnames)
		sec := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "files-" + o.Name, Namespace: m.NS}, Data: fileData}
		if err := m.KC.ApplySecret(ctx, sec); err != nil {
			return fmt.Errorf("files secret: %w", err)
		}
		params.HasFiles = true
		m.logf("files: delivering %s to /run/berth/files", strings.Join(fnames, " "))
	}

	// --- the lease itself
	if err := m.KC.ApplyConfigMap(ctx, DockerConfigMap(params)); err != nil {
		return fmt.Errorf("docker config: %w", err)
	}
	pod, err := BuildPod(params)
	if err != nil {
		return err
	}
	pod, err = m.KC.CS.CoreV1().Pods(m.NS).Create(ctx, pod, metav1.CreateOptions{})
	if err != nil {
		return fmt.Errorf("create lease: %w", err)
	}
	// what the lease needs dies with it
	for _, s := range []string{"creds-" + o.Name, "env-" + o.Name, "files-" + o.Name} {
		if err := m.KC.OwnSecret(ctx, m.NS, s, pod); err != nil {
			return err
		}
	}
	if err := m.KC.OwnConfigMap(ctx, m.NS, "docker-"+o.Name, pod); err != nil {
		return err
	}

	m.logf("lease %s (%s, home: %s) in %s; waiting for dockerd...", o.Name, o.Tier, mode, m.NS)
	if err := m.waitReady(ctx, o.Name); err != nil {
		return err
	}
	m.initMessages(ctx, o.Name)
	m.logf("ready: berth shell %s", o.Name)
	return nil
}

// freeHome enforces one --home lease at a time: an old one that nobody is attached to is only waiting out its grace period, so it is ended.
func (m *Manager) freeHome(ctx context.Context) error {
	pods, err := m.pods(ctx)
	if err != nil {
		return err
	}
	for i := range pods {
		p := &pods[i]
		if p.Labels[LabelHome] != "true" || kube.Finished(p) || kube.Terminating(p) {
			continue
		}
		if n := m.LiveSessions(ctx, p.Name); n > 0 {
			return fmt.Errorf("your --home lease %s is still in use (%d session or job); close it, or end it with: berth down %s", p.Name, n, p.Name)
		}
		m.logf("ending idle lease %s (no sessions, waiting out its grace period)", p.Name)
		if err := m.deletePod(ctx, p.Name); err != nil {
			return err
		}
	}
	return nil
}

func (m *Manager) waitReady(ctx context.Context, name string) error {
	return wait.PollUntilContextTimeout(ctx, time.Second, 5*time.Minute, true, func(ctx context.Context) (bool, error) {
		p, err := m.KC.CS.CoreV1().Pods(m.NS).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		if kube.Finished(p) {
			return false, fmt.Errorf("the lease ended (%s):\n%s", p.Status.Phase, m.logTail(ctx, name, Container, 5))
		}
		if p.Status.Phase != corev1.PodRunning {
			return false, nil
		}
		code, err := m.KC.Exec(ctx, kube.ExecOptions{Namespace: m.NS, Pod: name, Container: Container, Command: []string{"test", "-e", "/tmp/berth-ready"}})
		return err == nil && code == 0, nil
	})
}

func (m *Manager) logTail(ctx context.Context, name, container string, lines int64) string {
	b, err := m.KC.CS.CoreV1().Pods(m.NS).GetLogs(name, &corev1.PodLogOptions{Container: container, TailLines: ptr.To(lines * 4)}).DoRaw(ctx)
	if err != nil {
		return ""
	}
	var keep []string
	for _, l := range strings.Split(strings.TrimRight(string(b), "\n"), "\n") {
		if !strings.HasPrefix(l, "+") {
			keep = append(keep, l)
		}
	}
	if int64(len(keep)) > lines {
		keep = keep[int64(len(keep))-lines:]
	}
	return strings.Join(keep, "\n")
}

// initMessages prints what the init step said about the home (for example a real file that was not replaced by a link).
func (m *Manager) initMessages(ctx context.Context, name string) {
	for _, l := range strings.Split(m.logTail(ctx, name, "init-home", 20), "\n") {
		if strings.HasPrefix(l, "berth:") {
			m.logf("%s", l)
		}
	}
}
