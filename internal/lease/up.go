package lease

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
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
	Image       string // the policy's image name (`berth up IMAGE`); empty when the policy names no images
	Tier, Name  string
	Home        bool
	NoAWS       bool
	AWSProfile  string // --aws-profile
	AllowStatic bool
	Sudo        bool   // --sudo: the lease user may become root inside the lease (needs the overlay, and a class the policy allows it)
	Tools       string // --tools: all, none, a,b,c or +x,-y (see config.ResolveTools); empty is the class's default tools
	Shell       string // --shell: the login shell berth exec opens (bash, zsh, sh); beats BERTH_SHELL and `shell:` in the config (config.ResolveShell)
	TTL         string // --ttl: how long the lease may live at the latest ("2h", "90m", "7200"); clamped to the policy's maximum
	Quiet       bool   // no name on stdout and no "ready" hint: the caller (berth run) says what it needs to
	// Init are the --init and --init-file flags in the order typed; they run after the config's init steps. InitRequired (--init-required) makes them
	// required. NoInit (--no-init) leaves out the config's steps only.
	Init         []InitFlag
	InitRequired bool
	NoInit       bool
	// Claude is --claude: "full" (Claude Code, login, config, the project folder's code and sessions) or "config" (Claude Code, login and config only: for an
	// agent). ClaudeDir is --claude-dir (default: the current directory). NoClaudePullback is --no-claude-pullback: sessions made in the lease stay there.
	Claude           string
	ClaudeDir        string
	ClaudeSessions   string // --claude-sessions: recent, all or none ("" = the config's, else recent)
	ClaudeCode       string // --claude-code: auto, git or copy ("" = the config's, else auto)
	NoClaudePullback bool
}

// checkSudoRequest refuses --sudo before anything is created: it needs the overlay, and a class the policy allows it for. Admission checks the same
// again on the pod, for someone who does not use this client.
func checkSudoRequest(pr *Principal, o UpOptions) error {
	if !o.Sudo {
		return nil
	}
	if pr.Policy.OverlayImage() == "" {
		return fmt.Errorf("--sudo needs the overlay: this cluster's policy has no overlay:, so its leases run images with berth baked in")
	}
	if !pr.Policy.SudoAllowed(pr.Class) {
		return fmt.Errorf("sudo is not allowed for class '%s' (see berth info)", pr.Class)
	}
	return nil
}

// leaseTools turns --tools into the tools of the lease, against the policy and the caller's class. A cluster whose policy has no toolbox has no tools:
// asking for some is an error, asking for none (or nothing) is fine.
func leaseTools(pr *Principal, spec string) (tools, notes []string, err error) {
	p := pr.Policy
	if p.ToolboxImage() == "" {
		if s := strings.TrimSpace(spec); s != "" && s != "none" {
			return nil, nil, fmt.Errorf("--tools %s: this cluster has no tools (its policy has no toolbox: section); berth tool ls", s)
		}
		return nil, nil, nil
	}
	if p.OverlayImage() == "" || p.OverlayMode() != config.OverlayVolume {
		return nil, nil, fmt.Errorf("tools need the overlay in volume mode: the policy's toolbox: section is set without it")
	}
	return config.ResolveTools(spec, p.ToolsDefault(pr.Class), p.ToolsAllowed(pr.Class))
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

// Up creates a lease and waits until its Docker daemon is ready. It returns the lease's name. When the lease was created but did not become ready, the
// name comes back with the error, so a caller that owns the lease (berth run) can remove it.
func (m *Manager) Up(ctx context.Context, o UpOptions) (string, error) {
	name, err := m.up(ctx, o)
	if err == nil && !o.Quiet {
		m.printName(name)
	}
	return name, err
}

func (m *Manager) up(ctx context.Context, o UpOptions) (string, error) {
	start := m.now()
	var ph phases
	pr, err := m.Setup(ctx)
	if err != nil {
		return "", err
	}
	m.PruneOrphanSecrets(ctx) // credentials of ended leases that nothing will collect
	// the image and tier are the policy's: the names are checked once the policy is read
	ch, err := m.Choose(pr, o.Image, o.Tier)
	if err != nil {
		return "", err
	}
	o.Tier = ch.Tier
	tierDef := ch.TierDef
	if o.Name == "" {
		base := ch.ImageName
		if base == "" {
			base = o.Tier
		}
		o.Name = DefaultName(m.Who, base)
	}
	if !ValidName(o.Name) {
		return "", fmt.Errorf("lease name '%s' must be lowercase letters, digits and '-' (max 63)", o.Name)
	}
	if !pr.Policy.AllowedTier(pr.Class, o.Tier) {
		return "", fmt.Errorf("tier %s is not allowed for class '%s' (see berth tier ls)", o.Tier, pr.Class)
	}
	if err := checkSudoRequest(pr, o); err != nil {
		return "", err
	}
	tools, toolNotes, err := leaseTools(pr, o.Tools)
	if err != nil {
		return "", err
	}
	if o.Claude != "" {
		if tools, toolNotes, err = claudeTools(pr, tools, toolNotes); err != nil {
			return "", err
		}
	}
	if err := m.applyQuota(ctx, BuildQuota(m.NS, pr.Policy.QuotaFor(pr.Class, m.quotaDefaults()))); err != nil {
		return "", fmt.Errorf("quota: %w", err)
	}
	d, rawCfg, err := m.Delegation(ctx)
	if err != nil {
		return "", err
	}
	// clusters named under kube.eks in the config need kubectl and the token helper: they are added (with a note), never refused
	var kubeOn bool
	tools, toolNotes, kubeOn = kubeAddTools(pr, d, o.Tools, !o.NoAWS && d.AWSApplies(o.Tier), tools, toolNotes)
	shell, err := m.leaseShell(pr, o, d, tools)
	if err != nil {
		return "", err
	}
	cplan, err := m.planClaude(o, d)
	if err != nil {
		return "", err
	}
	for _, w := range config.LintDelegation([]byte(rawCfg)) {
		if strings.HasPrefix(w, "aws.profile is ignored") {
			m.logf("aws: %s", w)
		}
	}

	created := false
	// an existing lease of this name
	if p, err := m.KC.CS.CoreV1().Pods(m.NS).Get(ctx, o.Name, metav1.GetOptions{}); err == nil {
		if !kube.Finished(p) && !kube.Terminating(p) {
			return "", fmt.Errorf("lease %s already exists (%s): berth exec %s", o.Name, p.Status.Phase, o.Name)
		}
		// an ended lease, or one that is still being deleted, is replaced: wait until the name is free
		if err := m.deletePod(ctx, o.Name); err != nil {
			return "", err
		}
	}

	// a start that fails before the pod exists (quota, admission, a Ctrl-C) must not leave its Secrets behind: they hold an AWS session and nothing else would collect them
	defer func() {
		if created {
			return
		}
		bg := context.WithoutCancel(ctx)
		for _, name := range []string{"creds-" + o.Name, "env-" + o.Name, "files-" + o.Name} {
			_ = m.KC.CS.CoreV1().Secrets(m.NS).Delete(bg, name, metav1.DeleteOptions{})
		}
		_ = m.KC.CS.CoreV1().ConfigMaps(m.NS).Delete(bg, "docker-"+o.Name, metav1.DeleteOptions{})
	}()

	homeLocked := false
	defer func() {
		if homeLocked && !created {
			m.ReleaseHome(context.Background(), o.Name)
		}
	}()
	if o.Home {
		if err := m.AcquireHome(ctx, o.Name); err != nil {
			return "", err
		}
		homeLocked = true
		pvc := BuildPVC(m.NS, m.Getenv("BERTH_HOME_SIZE"), m.Getenv("BERTH_HOME_SC"), m.Getenv("BERTH_HOME_ACCESS"))
		if err := m.KC.ApplyPVC(ctx, pvc); err != nil {
			return "", fmt.Errorf("home volume: %w", err)
		}
	}

	limits, err := m.Limits(pr, d, o.Tier, o.TTL)
	if err != nil {
		return "", err
	}
	note := ""
	if pr.Policy == nil {
		note = " (no berth-policy found: built-in defaults)"
	}
	m.logf("class %s, image %s, tier %s; ends %s after your last session closes, %s after it starts if you never open one, %s at the latest%s", pr.Class, imageLabel(ch), o.Tier,
		config.FormatSeconds(limits.Grace), config.FormatSeconds(limits.Idle), config.FormatSeconds(limits.TTL), note)

	for _, n := range toolNotes {
		m.logf("%s", n)
	}
	if pr.Policy.ToolboxImage() != "" {
		if len(tools) == 0 {
			m.logf("tools: none")
		} else {
			m.logf("tools: %s", strings.Join(tools, ", "))
		}
	}
	mode := "ephemeral"
	if o.Home {
		mode = "home"
	}
	initSteps, initWarns, err := BuildInitSteps(d, mode, o.Tier, o)
	if err != nil {
		return "", err
	}
	if m.ImageEnvIgnored {
		m.logf("note: BERTH_IMAGE is ignored on this cluster; the image comes from the policy")
	}
	params := Params{
		Name: o.Name, Tier: o.Tier, ImageName: ch.ImageName, Who: m.Who, Namespace: m.NS, Image: ch.Ref,
		Home: o.Home, Local: m.KC.IsLocal(), Limits: limits, Region: d.AWS.Region,
		WorkSize: m.Getenv("BERTH_WORK_SIZE"), WorkDir: m.Getenv("BERTH_WORKDIR"), HostGateway: m.Getenv("BERTH_HOST_GATEWAY"),
		HasDelegation: rawCfg != "", FileEnv: map[string]string{}, ImagePullSecrets: pr.Policy.PullSecrets(), TunPath: pr.Policy.TunHostPath(), TierDef: tierDef,
		OverlayImage: pr.Policy.OverlayImage(), OverlayMode: pr.Policy.OverlayMode(), Sudo: o.Sudo,
		ToolboxImage: pr.Policy.ToolboxImage(), Tools: tools, Shell: shell, Claude: claudeAnnoValue(cplan),
	}

	// --- AWS credentials
	var awsDoc []byte
	awsProfile := ""
	if !o.NoAWS && d.AWSApplies(o.Tier) {
		res, err := awscred.Resolve(ctx, awscred.Options{
			FlagProfile: o.AWSProfile, AllowStatic: o.AllowStatic, Getenv: m.Getenv,
			Say: func(s string) { m.logf("aws: %s", s) },
		})
		if err != nil {
			m.logf("aws: %s", err)
			m.logf("aws: continuing without AWS credentials")
		} else {
			// the profile is recorded on the Secret too: a person can switch a running lease to another profile (berth refresh --aws-profile)
			sec := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "creds-" + o.Name, Namespace: m.NS, Annotations: map[string]string{AnnoAWS: res.Profile}}, Data: map[string][]byte{"aws.json": res.JSON}}
			if err := m.KC.ApplySecret(ctx, sec); err != nil {
				return "", fmt.Errorf("credentials secret: %w", err)
			}
			params.HasCreds, params.AWSProfile = true, res.Profile
			awsDoc, awsProfile = res.JSON, res.Profile
			exp := "unknown"
			if res.Expires != nil {
				exp = res.Expires.Format(time.RFC3339)
			}
			m.logf("aws: delivering %s%s, expires %s", res.From, identityText(awscred.Identify(ctx, res.JSON)), exp)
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
			m.logf("env: %s is in your config but has no value (export it in your shell, or: berth secret create %s); this lease will not have it", e.Name, e.Name)
		}
	}
	if len(delivering) > 0 {
		m.logf("env: delivering %s ", strings.Join(delivering, " "))
	}
	if len(shellData) > 0 {
		sec := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "env-" + o.Name, Namespace: m.NS}, Data: shellData}
		if err := m.KC.ApplySecret(ctx, sec); err != nil {
			return "", fmt.Errorf("environment secret: %w", err)
		}
	}

	// --- files: delivered read-only to /run/berth/files, never into the home
	fd := m.collectFiles(d, mode, o.Tier)
	params.FileEnv, params.Links = fd.env, fd.links
	if len(fd.data) > 0 {
		sec := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "files-" + o.Name, Namespace: m.NS}, Data: fd.data}
		if err := m.KC.ApplySecret(ctx, sec); err != nil {
			return "", fmt.Errorf("files secret: %w", err)
		}
		params.HasFiles = true
		m.logf("files: delivering %s to /run/berth/files", strings.Join(fd.names, " "))
	}

	// --- the lease itself
	if params.OverlayImage == "" { // the overlay carries the daemon's configuration itself
		if err := m.KC.ApplyConfigMap(ctx, DockerConfigMap(params)); err != nil {
			return "", fmt.Errorf("docker config: %w", err)
		}
	}
	pod, err := BuildPod(params)
	if err != nil {
		return "", err
	}
	pod, err = m.KC.CS.CoreV1().Pods(m.NS).Create(ctx, pod, metav1.CreateOptions{})
	if err != nil {
		return "", m.createError(ctx, err)
	}
	created = true
	if homeLocked {
		if err := m.OwnHomeLock(ctx, pod); err != nil {
			return o.Name, fmt.Errorf("home lock: %w", err)
		}
	}
	// what the lease needs dies with it
	for _, s := range []string{"creds-" + o.Name, "env-" + o.Name, "files-" + o.Name} {
		if err := m.KC.OwnSecret(ctx, m.NS, s, pod); err != nil {
			return o.Name, err
		}
	}
	if err := m.KC.OwnConfigMap(ctx, m.NS, "docker-"+o.Name, pod); err != nil {
		return o.Name, err
	}
	if cplan != nil {
		m.recordClaude(pod, cplan) // where the sessions come back to is kept on this machine, never read from the lease
	}

	m.logf("lease %s (%s, home: %s) in %s; waiting for dockerd...", o.Name, o.Tier, mode, m.NS)
	waitStart := m.now()
	if err := m.waitReady(ctx, o.Name); err != nil {
		if isStartError(err) {
			// a pod that cannot start would sit there holding its name and, with --home, the home lock
			if derr := m.KC.CS.CoreV1().Pods(m.NS).Delete(context.WithoutCancel(ctx), o.Name, metav1.DeleteOptions{}); derr == nil {
				m.logf("removed lease %s", o.Name)
			}
		}
		return o.Name, err
	}
	m.splitWait(ctx, o.Name, m.now().Sub(waitStart), &ph)
	m.initMessages(ctx, o.Name)
	copyStart := m.now()
	if len(d.Sync) > 0 {
		m.syncAtStart(ctx, o.Name, d, mode, o.Tier)
	}
	if cplan != nil {
		m.claudeAtStart(ctx, o.Name, cplan, d, mode, o.Tier)
	}
	ph.add("copying", m.now().Sub(copyStart))
	if kubeOn {
		kubeStart := m.now()
		if awsDoc == nil {
			m.logf("kube: skipped: this lease got no AWS session")
		} else {
			m.DeliverKube(ctx, o.Name, awsDoc, awsProfile, kubeEntries(d), false)
		}
		ph.add("kube config", m.now().Sub(kubeStart))
	}
	for _, w := range initWarns {
		m.logf("%s", w)
	}
	if len(initSteps) > 0 {
		initStart := m.now()
		err := m.runInit(ctx, o.Name, initSteps)
		ph.add("init", m.now().Sub(initStart))
		if err != nil {
			if ctx.Err() != nil && !o.Quiet { // Ctrl-C: berth up keeps the lease (berth run, which owns its lease, removes it)
				m.logf("interrupted during init: the lease %s is kept (berth exec %s; berth down %s removes it)", o.Name, o.Name, o.Name)
			}
			return o.Name, err
		}
	}
	if !o.Quiet {
		m.logf("%s", readyLine(o.Name, m.now().Sub(start), &ph))
	}
	return o.Name, nil
}

// long enough for a cold start on an autoscaled cluster: a node is launched, joins, and then pulls a multi-gigabyte image
const readyTimeout = 10 * time.Minute

// waitReady waits until the lease's Docker daemon answers. A pod that cannot start (image will not pull, no sandbox,
// no node) is reported as a *StartError once the same problem has lasted its grace (startGrace, or scheduleGrace when no node has room yet), instead of waiting it out.
func (m *Manager) waitReady(ctx context.Context, name string) error {
	var problem *startProblem
	var since time.Time
	var notedKey string
	var noted, detailed bool
	phase := corev1.PodPending
	err := wait.PollUntilContextTimeout(ctx, time.Second, readyTimeout, true, func(ctx context.Context) (bool, error) {
		p, err := m.KC.CS.CoreV1().Pods(m.NS).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		phase = p.Status.Phase
		if kube.Finished(p) {
			return false, fmt.Errorf("the lease ended (%s):\n%s", p.Status.Phase, m.logTail(ctx, name, Container, 5))
		}
		if p.Status.Phase != corev1.PodRunning {
			now := time.Now()
			pr := m.findStartProblem(ctx, p, now)
			if pr == nil {
				problem = nil
				return false, nil
			}
			if problem == nil || problem.Key != pr.Key {
				since = now
				noted, detailed = false, false
				notedKey = ""
			}
			problem = pr
			grace := pr.Grace
			if grace == 0 {
				grace = startGrace
			}
			// say what it is waiting for once, so a slow start is not silent (a node being added can take minutes)
			// (and again when what it waits for changes: a node that was being started, then a pool at its limit)
			if now.Sub(since) >= 5*time.Second && (!noted || (pr.NoteKey != "" && pr.NoteKey != notedKey)) {
				if pr.Note != "" {
					m.logf("%s", pr.Note)
				} else {
					m.logf("waiting: %s", pr.Detail)
				}
				noted, notedKey = true, pr.NoteKey
			}
			// a normal wait that is taking long: now the scheduler's own words are useful
			if pr.Note != "" && !detailed && now.Sub(since) >= 3*time.Minute {
				m.logf("still waiting (%s)", pr.Detail)
				detailed = true
			}
			if now.Sub(since) >= grace {
				detail := pr.Detail
				if pr.Why != "" {
					detail = pr.Why + "; the scheduler said: " + pr.Detail
				}
				return false, &StartError{Detail: detail, Waited: now.Sub(p.CreationTimestamp.Time)}
			}
			return false, nil
		}
		problem = nil
		code, err := m.KC.Exec(ctx, kube.ExecOptions{Namespace: m.NS, Pod: name, Container: Container, Command: []string{"test", "-e", "/tmp/berth-ready"}})
		return err == nil && code == 0, nil
	})
	if err != nil && ctx.Err() == nil && !isStartError(err) && wait.Interrupted(err) {
		msg := fmt.Sprintf("timed out after %s waiting for the lease (pod is %s)", readyTimeout, phase)
		if problem != nil {
			msg += ": " + problem.Detail
		}
		return &StartError{Detail: msg}
	}
	return err
}

func isStartError(err error) bool {
	var se *StartError
	return errors.As(err, &se)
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

// imageLabel is the image name for messages, or "-" when the policy names no images.
func imageLabel(ch Choice) string {
	if ch.ImageName == "" {
		return "-"
	}
	return ch.ImageName
}

// fileDelivery is what the config's files: section turns into on this machine: the contents by name, the names in order, the variables that point
// at them and the links into the lease's home.
type fileDelivery struct {
	data  map[string][]byte
	names []string
	env   map[string]string
	links []Link
}

// collectFiles reads the laptop files your config delegates to a lease of this mode and tier. A file that is missing, too large or unreadable is
// skipped with a message.
func (m *Manager) collectFiles(d *config.Delegation, mode, tier string) fileDelivery {
	fd := fileDelivery{data: map[string][]byte{}, env: map[string]string{}}
	for _, f := range d.Files {
		if f.Src == "" || !config.Applies(f.Modes, f.Tiers, mode, tier) {
			continue
		}
		src := expandHome(f.Src)
		st, err := os.Stat(src)
		if err == nil && st.IsDir() {
			m.logf("files: %s is a directory; use sync: for folders (files: are single small files); skipping", f.Src)
			continue
		}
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
		if _, dup := fd.data[name]; dup {
			m.logf("files: two entries map to the name '%s'; skipping %s", name, src)
			continue
		}
		b, err := os.ReadFile(src)
		if err != nil {
			m.logf("files: %s: %v; skipping", src, err)
			continue
		}
		fd.data[name] = b
		fd.names = append(fd.names, name)
		if f.Env != "" {
			fd.env[f.Env] = name
		}
		if f.Link != "" {
			link := inLeaseHome(f.Link)
			if strings.HasPrefix(link, "/home/runner/") && len(link) > len("/home/runner/") {
				fd.links = append(fd.links, Link{Path: link, Target: "/run/berth/files/" + name})
			} else {
				m.logf("files: link '%s' must be under ~/ (skipped)", f.Link)
			}
		}
	}
	sort.Strings(fd.names)
	return fd
}

// leaseShell decides the login shell a lease is asked for (the flag, BERTH_SHELL, then `shell:` in the config) and says what the person should know
// before the lease exists. A name berth does not know is an error when it came from the flag or the environment, and only a note when it is in the
// stored config (which is stored whatever it says). The lease itself finds the program and falls back to sh, with a note in the shell, when it is not there.
func (m *Manager) leaseShell(pr *Principal, o UpOptions, d *config.Delegation, tools []string) (string, error) {
	name, src, err := config.ResolveShell(o.Shell, m.Getenv("BERTH_SHELL"), d.Shell)
	if err != nil {
		if src == "--shell" || src == "BERTH_SHELL" {
			return "", err
		}
		m.logf("note: %s; using the default shell", err)
		return "", nil
	}
	if name == "" {
		return "", nil
	}
	if pr.Policy.OverlayImage() == "" {
		if src == "--shell" {
			return "", fmt.Errorf("--shell needs the overlay: this cluster's policy has no overlay:, so its leases run images with berth baked in")
		}
		m.logf("note: %s asks for the shell %s; this cluster's leases cannot choose one (no overlay), so the image's own is used", src, name)
		return "", nil
	}
	if name != "sh" && !slices.Contains(tools, name) {
		m.logf("note: shell %s comes from the image or from the tool of that name (this lease has no %s tool: --tools +%s); if the image has none, you get sh and the shell says so", name, name, name)
	}
	return name, nil
}

// claudeTools adds the tools the Claude installer needs (bash and curl) to the lease's tools, with a note, when the cluster has a toolbox. Without a
// toolbox the lease has what its image has, and the install step says what is missing.
func claudeTools(pr *Principal, tools, notes []string) ([]string, []string, error) {
	p := pr.Policy
	if p.ToolboxImage() == "" {
		return tools, notes, nil
	}
	have := map[string]bool{}
	for _, t := range tools {
		have[t] = true
	}
	var added []string
	for _, t := range []string{"bash", "curl"} {
		if !have[t] {
			added = append(added, t)
		}
	}
	if len(added) == 0 {
		return tools, notes, nil
	}
	want := append(append([]string{}, tools...), added...)
	out, more, err := config.ResolveTools(strings.Join(want, ","), p.ToolsDefault(pr.Class), p.ToolsAllowed(pr.Class))
	if err != nil {
		return nil, nil, fmt.Errorf("--claude needs the tools %s: %w", strings.Join(added, " and "), err)
	}
	return out, append(append([]string{}, notes...), append([]string{fmt.Sprintf("tools: %s added (--claude needs them)", strings.Join(added, ", "))}, more...)...), nil
}

// claudeAnnoValue is the berth/claude annotation: the mode, ",nopull" when sessions are not brought back by themselves.
func claudeAnnoValue(p *claudePlan) string {
	if p == nil {
		return ""
	}
	if p.Mode == "full" && !p.Pullback {
		return p.Mode + ",nopull"
	}
	return p.Mode
}
