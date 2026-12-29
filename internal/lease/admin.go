package lease

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"sort"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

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

func (m *Manager) SecretCreate(ctx context.Context, name, value string) error {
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

func (m *Manager) SecretRemove(ctx context.Context, name string) error {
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
# The AWS credentials themselves are chosen per lease, not here: berth up --aws-profile NAME, or AWS_PROFILE (see: berth info).
aws:
  # source: none         # your AWS session is delivered by default; "none" turns AWS delivery off
  # region: us-east-2
  # tiers: [4cores, 16cores]   # which tiers get AWS credentials (default: all)
# kube:
#   eks:                 # kubeconfig for these clusters is prepared in the lease (needs AWS credentials)
#     - { name: staging, region: us-east-2 }
# env:                   # variables to pass into leases: the NAME is an allow-list; the value comes from your shell
#                        # (export NAME=...) or, if unset there, from ` + "`berth secret create NAME`" + `. from: auto (default) | shell | secret
#   - { name: NPM_TOKEN, modes: [ephemeral, home], tiers: [4cores, 16cores] }
# files:                 # laptop files delivered read-only to /run/berth/files (memory, never the home); env points at the copy
#   - { src: ~/.npmrc, env: NPM_CONFIG_USERCONFIG, link: ~/.npmrc }   # link: also symlink it into the lease's home (for tools that ignore env)
# sync:                  # laptop FOLDERS copied into a lease when it starts (and again by berth sync); never stored in the cluster
#   - { src: ~/.claude, dst: .claude, exclude: [projects, jobs, downloads, todos, statsig, shell-snapshots], max: 200MB }   # dst is below the lease's home; over max the folder is skipped, not copied
#   - { src: ~/work/vinny5, dst: work/vinny5, gitignore: true }   # gitignore: only the files git does not ignore (no node_modules, dist ...)
# init:                  # commands run INSIDE a lease when it is ready (after files and sync, as the lease user; POSIX sh). A failing step is a warning unless required: true.
#   - { name: claude, run: "curl -fsSL https://claude.ai/install.sh | bash", creates: ~/.local/bin/claude }   # creates: skip the step when this path exists in the lease
#   - { run: "cd work/vinny5 && npm ci", timeout: 15m, required: false, modes: [ephemeral, home] }            # timeout: default 10m, at most 2h
#   - { script: ~/bin/lease-init.sh }                                                                          # a script from your laptop (up to 256 KiB, never stored in the cluster)
#                        # run: is stored in your config in the cluster: never put a secret in it; read delegated env variables instead
# claude:                # berth up IMAGE --claude: Claude Code in the lease, logged in, with your config, this folder's code and its sessions (see docs/claude.md)
#   credentials: true    # copy ~/.claude/.credentials.json (plain, mode 0600); false: log in inside the lease. A CLAUDE_CODE_OAUTH_TOKEN under env: is used instead
#   max: 300MB           # cap for the config pack, the code and the sessions, each; over it that part is skipped with a message
#   version: auto        # auto: the version of the claude on your machine; latest; or 2.1.358
#   # config: [settings.json, CLAUDE.md, skills, agents, commands, rules, keybindings.json, "statusline*.sh", plugins]   # the default list; names under ~/.claude
# clipboard: auto        # text a lease copies (OSC 52, e.g. from Claude Code or vim) is put on your clipboard by berth too (wl-copy, xclip, pbcopy, clip.exe); off: leave it to your terminal
# shell: zsh             # the shell berth exec opens: bash, zsh or sh (default: bash when the lease has it, else sh). berth up --shell NAME for one lease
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
