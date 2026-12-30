package lease

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/Marble-rnd/berth/internal/claude"
	"github.com/Marble-rnd/berth/internal/config"
	"github.com/Marble-rnd/berth/internal/kube"
	"github.com/Marble-rnd/berth/internal/tarx"
)

// AnnoClaude marks a lease that was started with --claude; the value is the mode ("full" or "config"), with ",nopull" appended when the sessions made in the
// lease are not brought back. It holds no path: the folder mapping is in the lease's marker file (claude.MarkerFile).
const AnnoClaude = "berth/claude"

// claudePlan is everything --claude needs, worked out before the lease is created so that a bad folder stops `berth up` before it creates anything.
type claudePlan struct {
	Mode       string // "full" or "config"
	Sessions   string // "recent", "all" or "none": which of the folder's sessions are sent (full only)
	LocalDir   string // the project folder on the laptop (full only)
	LeaseDir   string // its place in the lease (full only)
	LocalHome  string
	LeaseHome  string
	ClaudeHome string // ~/.claude on the laptop (CLAUDE_CONFIG_DIR when set)
	ClaudeJSON string // ~/.claude.json on the laptop
	Version    string // what to install: "" is the installer's default
	CodeEngine string // "auto", "git" or "copy": how the code reaches the lease (full only)
	GitDepth   int    // shallow clone depth for the git engine; 0 is a partial clone with the full history
	Pullback   bool
	Cfg        config.ClaudeConfig
}

var versionOut = regexp.MustCompile(`^([0-9]+\.[0-9]+\.[0-9]+(?:-[A-Za-z0-9._-]+)?)`)

// localClaudeVersion is the version of the claude on this machine ("2.1.358"), or "" when there is none.
func localClaudeVersion() string {
	bin, err := exec.LookPath("claude")
	if err != nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, bin, "--version").Output()
	if err != nil {
		return ""
	}
	if mm := versionOut.FindStringSubmatch(strings.TrimSpace(string(out))); mm != nil {
		return mm[1]
	}
	return ""
}

func (m *Manager) homeDir() string {
	if h := m.Getenv("HOME"); h != "" {
		return h
	}
	h, _ := os.UserHomeDir()
	return h
}

// planClaude checks the --claude flags and works out the folders. It creates nothing.
func (m *Manager) planClaude(o UpOptions, d *config.Delegation) (*claudePlan, error) {
	if o.Claude == "" {
		return nil, nil
	}
	if o.Claude != "full" && o.Claude != "config" {
		return nil, fmt.Errorf("--claude takes full (the default) or config, not %q", o.Claude)
	}
	sessions := o.ClaudeSessions
	if sessions == "" {
		sessions = d.Claude.Sessions
	}
	sessMode, serr := config.SessionsSpec(sessions)
	if serr != nil {
		if o.ClaudeSessions != "" {
			return nil, fmt.Errorf("--claude-sessions: %v", serr)
		}
		m.logf("claude: %v; using recent", serr)
	}
	code := o.ClaudeCode
	if code == "" {
		code = d.Claude.Code
	}
	engine, cerr := config.CodeEngine(code)
	if cerr != nil {
		if o.ClaudeCode != "" {
			return nil, fmt.Errorf("--claude-code: %v", cerr)
		}
		m.logf("claude: %v; using auto", cerr)
	}
	p := &claudePlan{Mode: o.Claude, Sessions: sessMode, CodeEngine: engine, GitDepth: d.Claude.GitDepth, LocalHome: m.homeDir(), LeaseHome: config.LeaseHome, Pullback: o.Claude == "full" && !o.NoClaudePullback, Cfg: d.Claude}
	if p.LocalHome == "" {
		return nil, fmt.Errorf("--claude: cannot find your home directory")
	}
	if cd := m.Getenv("CLAUDE_CONFIG_DIR"); cd != "" {
		p.ClaudeHome, p.ClaudeJSON = cd, filepath.Join(cd, ".claude.json")
	} else {
		p.ClaudeHome, p.ClaudeJSON = filepath.Join(p.LocalHome, ".claude"), filepath.Join(p.LocalHome, ".claude.json")
	}
	if o.NoClaudePullback && o.Claude == "config" {
		m.logf("claude: --no-claude-pullback has no effect with --claude=config (no sessions are copied or brought back)")
	}
	v, err := d.Claude.VersionSpec()
	if err != nil {
		m.logf("claude: %v; using auto", err)
		v = ""
	}
	if v == "" {
		v = localClaudeVersion()
	}
	if v == "stable" {
		v = "" // the installer's default
	}
	p.Version = v
	if o.Claude == "full" {
		dir := o.ClaudeDir
		if dir == "" {
			var err error
			if dir, err = os.Getwd(); err != nil {
				return nil, fmt.Errorf("--claude: %v", err)
			}
		}
		abs, err := filepath.Abs(expandHome(dir))
		if err != nil {
			return nil, fmt.Errorf("--claude-dir: %v", err)
		}
		if real, err := filepath.EvalSymlinks(abs); err == nil {
			abs = real // Claude Code keys sessions by the real path of its working directory
		}
		st, err := os.Stat(abs)
		if err != nil || !st.IsDir() {
			return nil, fmt.Errorf("--claude-dir %s is not a folder", dir)
		}
		if abs == p.LocalHome || abs == "/" {
			return nil, fmt.Errorf("--claude from %s would copy your whole home as the project: run it in a project folder, or name one with --claude-dir", abs)
		}
		p.LocalDir = abs
		work := m.Getenv("BERTH_WORKDIR")
		if work == "" {
			work = DefaultWorkDir
		}
		p.LeaseDir = path.Join(work, filepath.Base(abs))
	}
	return p, nil
}

// claudeInstallScript installs Claude Code with the official installer. version is "" for the installer's default; it is validated by the caller. The
// step is skipped when claude is already there in that version.
func claudeInstallScript(version string) string {
	if version != "" && !config.ValidClaudeVersion(version) {
		version = "" // never put anything but a version into the script
	}
	return `want='` + version + `'
bin="$HOME/.local/bin/claude"
if [ -x "$bin" ]; then
  have=$("$bin" --version 2>/dev/null | cut -d' ' -f1)
  if [ -z "$want" ] || [ "$want" = latest ] || [ "$want" = stable ] || [ "$have" = "$want" ]; then echo "claude $have is already installed"; exit 0; fi
  echo "claude $have is installed; installing $want"
fi
command -v bash >/dev/null 2>&1 || { echo "claude: the installer needs bash in the lease (berth up --tools +bash)" >&2; exit 1; }
command -v curl >/dev/null 2>&1 || { echo "claude: the installer needs curl in the lease (berth up --tools +curl)" >&2; exit 1; }
curl -fsSL https://claude.ai/install.sh | bash -s -- ${want:+"$want"}
`
}

// putScript writes stdin to a file in the lease: $1 is the path ("~/x" or absolute), $2 is "private" for mode 0600. The content never appears in an
// argument list.
const putScript = `case $1 in "~/"*) f=$HOME/${1#"~/"} ;; *) f=$1 ;; esac
mkdir -p "$(dirname "$f")" || exit 1
if [ "$2" = private ]; then umask 077; fi
cat > "$f" || exit 1
if [ "$2" = private ]; then chmod 600 "$f"; fi`

// putFile writes data to a file in the lease. private makes it readable by the lease user only (0600).
func (m *Manager) putFile(ctx context.Context, lease, leasePath string, data []byte, private bool) error {
	mode := "plain"
	if private {
		mode = "private"
	}
	code, err := m.KC.Exec(ctx, kube.ExecOptions{Namespace: m.NS, Pod: lease, Container: Container,
		Command: AsSetup([]string{sessionBin, "sh", "-c", putScript, "_", leasePath, mode}), Stdin: bytes.NewReader(data), Stdout: io.Discard, Stderr: m.Err})
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("cannot write %s in the lease (exit %d)", leasePath, code)
	}
	return nil
}

// copyItems unpacks the items into the directory rpath of the lease ("~/.claude/"): a merge, like a sync with contents. prog may be nil.
func (m *Manager) copyItems(ctx context.Context, lease, rpath string, items []tarx.Item, prog *Progress) error {
	if !strings.HasSuffix(rpath, "/") {
		rpath += "/"
	}
	// the destination already holds most of it (a persistent home): only what differs is sent
	if handled, err := m.tryDelta(ctx, lease, rpath, items, prog); handled {
		return err
	}
	meas, _ := tarx.MeasureItems(items)
	compress := m.wantCompress(meas)
	if n := m.streamsFor(meas.Bytes, meas.Files); n > 1 {
		if entries, err := tarx.ListEntries(items); err == nil {
			if groups := tarx.Group(entries, n); len(groups) > 1 {
				return m.uploadParallel(ctx, lease, rpath, "x", groups, compress, prog)
			}
		}
	}
	if prog != nil {
		stop := prog.Start()
		defer stop()
	}
	warn := newCopyWarnings(m.Err, prog)
	defer warn.Close()
	pr := packStream(compress, prog, func(w io.Writer) error { return tarx.PackItems(w, items) })
	code, err := m.KC.Exec(ctx, kube.ExecOptions{Namespace: m.NS, Pod: lease, Container: Container,
		Command: AsSetup([]string{sessionBin, "sh", "-c", upScript, "_", rpath, "x", zflag(compress)}), Stdin: pr, Stderr: warn})
	pr.Close()
	if err != nil {
		return err
	}
	if code != 0 {
		return copyFailed(code, compress)
	}
	return nil
}

// leaseTilde writes a path under the lease home the way the scripts take it: ~/x.
func leaseTilde(abs string) string {
	if rest, ok := strings.CutPrefix(abs, config.LeaseHome+"/"); ok {
		return "~/" + rest
	}
	return abs
}

// claudeAtStart does the built-in steps of --claude in a lease that has just become ready: the installer, the login, the config pack, the code and the
// sessions. Each problem is a warning: the lease is there, and a person can finish by hand. It runs after sync: and before the init: steps.
func (m *Manager) claudeAtStart(ctx context.Context, lease string, p *claudePlan, d *config.Delegation, mode, tier string) {
	quiet := m.Getenv("BERTH_QUIET") != ""
	var parts []string

	// The marker comes first: its modification time is the lease's start for the pull-back (find -newer; busybox compares whole seconds), so everything made
	// in the lease after this point counts as new.
	markerWritten := time.Now()
	if p.Mode == "full" {
		mk := claude.NewMarker(p.Mode, p.LocalDir, p.LeaseDir, p.Pullback)
		if err := m.putFile(ctx, lease, "~/"+claude.MarkerFile, mk.JSON(), false); err != nil {
			m.logf("claude: cannot record the project in the lease (%v): sessions will not come back by themselves", err)
		}
		defer func() {
			// a session continued within the same second as the marker would not be "newer": hand the lease over at least two seconds after it
			if wait := 2*time.Second - time.Since(markerWritten); wait > 0 {
				select {
				case <-time.After(wait):
				case <-ctx.Done():
				}
			}
		}()
	}

	// 1. Claude Code itself, by the official installer
	st := InitStep{Label: "claude", Content: []byte(claudeInstallScript(p.Version)), Timeout: 10 * time.Minute}
	if err := m.runInit(ctx, lease, []InitStep{st}); err != nil {
		m.logf("claude: the install step did not finish: %v", err)
	}

	// 2. the login
	m.claudeCredentials(ctx, lease, p, d)

	// 3. the config pack and ~/.claude.json
	if sz, ok := m.claudeConfigPack(ctx, lease, p, quiet); ok {
		parts = append(parts, "config "+config.FormatSize(sz))
	}
	if err := m.claudeJSONFile(ctx, lease, p); err != nil {
		m.logf("claude: ~/.claude.json: %v", err)
	}

	// 4. code and sessions: the project folder, in full mode
	if p.Mode == "full" {
		if st, err := os.Stat(filepath.Join(p.ClaudeHome, "projects", claude.ProjectKey(p.LocalDir))); err != nil || !st.IsDir() {
			parts = append(parts, "no sessions yet for this folder")
		} else if n, sz, ok := m.claudeSessions(ctx, lease, p, quiet); ok {
			parts = append(parts, fmt.Sprintf("%d session%s (%s)", n, plural(n), config.FormatSize(sz)))
		}
		if sz, ok := m.claudeCode(ctx, lease, p, quiet); ok {
			parts = append(parts, fmt.Sprintf("code %s -> %s", config.FormatSize(sz), strings.TrimPrefix(leaseTilde(p.LeaseDir), "~/")))
		}
	}
	if len(parts) > 0 {
		m.logf("claude: %s", strings.Join(parts, ", "))
	}
	if p.Mode == "full" && p.Pullback {
		m.logf("claude: sessions made in the lease come back to %s when your last shell closes (berth claude pull LEASE does it by hand)", filepath.Join("~", strings.TrimPrefix(p.ClaudeHome, p.LocalHome+"/"), "projects"))
	}
}

// claudeCredentials copies the login as a plain, private, writable file, unless a token is delegated through env: or the person turned it off.
func (m *Manager) claudeCredentials(ctx context.Context, lease string, p *claudePlan, d *config.Delegation) {
	for _, e := range d.Env {
		if e.Name == "CLAUDE_CODE_OAUTH_TOKEN" {
			m.logf("claude: logged in with CLAUDE_CODE_OAUTH_TOKEN from your env: config")
			return
		}
	}
	if !p.Cfg.UseCredentials() {
		m.logf("claude: not logged in (claude: {credentials: false}): run claude and /login in the lease")
		return
	}
	src := filepath.Join(p.ClaudeHome, ".credentials.json")
	b, err := os.ReadFile(src)
	if err != nil {
		m.logf("claude: no %s on this machine (on a Mac the login is in the Keychain): not logged in. Run claude setup-token, then berth secret create CLAUDE_CODE_OAUTH_TOKEN and add it under env:", strings.Replace(src, p.LocalHome, "~", 1))
		return
	}
	if err := m.putFile(ctx, lease, "~/.claude/.credentials.json", b, true); err != nil {
		m.logf("claude: login not copied: %v", err)
		return
	}
	m.logf("claude: logged in with your credentials (claude: {credentials: false} to skip)")
}

// claudeConfigPack copies settings, skills, plugins and the rest of the config pack. It returns the bytes sent.
func (m *Manager) claudeConfigPack(ctx context.Context, lease string, p *claudePlan, quiet bool) (int64, bool) {
	items, err := claude.ConfigItems(claude.PackOptions{ClaudeHome: p.ClaudeHome, LocalHome: p.LocalHome, LeaseHome: p.LeaseHome, Names: p.Cfg.Config})
	if err != nil {
		m.logf("claude: %v; the config pack was not copied", err)
		return 0, false
	}
	if len(items) == 0 {
		m.logf("claude: nothing to copy from %s", strings.Replace(p.ClaudeHome, p.LocalHome, "~", 1))
		return 0, false
	}
	meas, err := tarx.MeasureItems(items)
	if err != nil {
		m.logf("claude: config pack: %v; not copied", err)
		return 0, false
	}
	limit, err := p.Cfg.MaxBytes()
	if err != nil {
		m.logf("claude: max: %v; using %s", err, config.FormatSize(config.DefaultClaudeMax))
		limit = config.DefaultClaudeMax
	}
	if meas.Bytes > limit {
		m.logf("%s", strings.Replace(capMessage("the Claude config pack", meas.Bytes, limit, meas.Top), "sync: ", "claude: ", 1))
		return 0, false
	}
	prog := NewProgress(m.Err, "claude: config: ", quiet)
	if err := m.copyItems(ctx, lease, "~/.claude/", items, prog); err != nil {
		m.logf("claude: config pack: %v", err)
		return 0, false
	}
	return meas.Bytes, true
}

// claudeJSONFile writes the trimmed ~/.claude.json: the project trusted, onboarding done, your MCP servers, none of the account or the caches.
func (m *Manager) claudeJSONFile(ctx context.Context, lease string, p *claudePlan) error {
	raw, err := os.ReadFile(p.ClaudeJSON)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	out, _, err := claude.TrimmedClaudeJSON(raw, p.LocalDir, p.LeaseDir, p.LocalHome, p.LeaseHome)
	if err != nil {
		return err
	}
	return m.putFile(ctx, lease, "~/.claude.json", out, true)
}

// codeExcludes are what a folder that is not a git repository leaves behind: it has no .gitignore to say what is not code.
var codeExcludes = []string{"node_modules", ".DS_Store"}

// claudeCode copies the project folder to its place in the lease: the files git does not ignore, plus .git when it fits, so git works in the lease. A folder
// that is not a git repository is copied whole except node_modules.
func (m *Manager) claudeCode(ctx context.Context, lease string, p *claudePlan, quiet bool) (int64, bool) {
	if p.CodeEngine != "copy" {
		done, reason := m.claudeCodeGit(ctx, lease, p, quiet)
		if done {
			return 0, false // the git engine printed its own account of what it did
		}
		m.logf("%s", codeEngineNote(p.CodeEngine, reason))
	}
	limit, _ := p.Cfg.MaxBytes()
	if limit == 0 {
		limit = config.DefaultClaudeMax
	}
	sel, err := tarx.ProjectFiles(p.LocalDir)
	if err != nil {
		m.logf("claude: code: git: %v; copying without it", err)
		sel = &tarx.FileSet{}
	}
	isGit, files := sel.Git, sel.Files
	items := []tarx.Item{{Name: "", Src: p.LocalDir}}
	if sel.OK() {
		if files == nil {
			files = []string{} // a repository with no files: send none, not everything
		}
		items[0].Files = files
		items[0].Exclude = []string{".DS_Store"}
		m.reportSelection("claude: code", sel)
	} else {
		items[0].Exclude = codeExcludes
		m.logf("claude: %s is not a git repository: everything except node_modules is copied", p.LocalDir)
	}
	meas, err := tarx.MeasureItems(items)
	if err != nil {
		m.logf("claude: code: %v; not copied", err)
		return 0, false
	}
	if meas.Bytes > limit {
		m.logf("%s", strings.Replace(capMessage(strings.Replace(p.LocalDir, p.LocalHome, "~", 1), meas.Bytes, limit, meas.Top), "sync: ", "claude: code: ", 1))
		return 0, false
	}
	if isGit {
		gitDir := filepath.Join(p.LocalDir, ".git")
		if st, err := os.Lstat(gitDir); err == nil && st.IsDir() {
			gm, _ := tarx.MeasureItems([]tarx.Item{{Name: ".git", Src: gitDir}})
			if meas.Bytes+gm.Bytes <= limit {
				items = append(items, tarx.Item{Name: ".git", Src: gitDir})
				meas.Bytes += gm.Bytes
			} else {
				m.logf("claude: code: .git (%s) is left out: with it the code would pass the %s cap (claude: {max: ...}); git does not work in the lease copy", config.FormatSize(gm.Bytes), config.FormatSize(limit))
			}
		}
	}
	prog := NewProgress(m.Err, "claude: code: ", quiet)
	if err := m.copyItems(ctx, lease, leaseTilde(p.LeaseDir)+"/", items, prog); err != nil {
		m.logf("claude: code: %v", err)
		return 0, false
	}
	return meas.Bytes, true
}

// --- bringing sessions back
//
// Where sessions come back to is decided on this machine only. The lease runs code nobody here has read, so nothing it says (its marker file, the names in
// what it sends) may pick a place on the laptop: the project folder is recorded locally when the lease starts (claude.State), the key is recomputed from
// it with claude.ProjectKey, the archive from the lease is unpacked with tarx.UnpackLimited (regular files only, names checked against the shapes Claude Code
// writes, size caps), and the merge writes through an os.Root.

const (
	pullMaxFile  = 256 << 20 // the largest transcript accepted from a lease
	pullMaxTotal = 1 << 30   // the most accepted in one pull
)

var pullMu sync.Mutex // two pulls in this process never merge into the same folder at once; files are written atomically either way

// stateDir is where this machine keeps what it knows about --claude leases.
func (m *Manager) stateDir() string {
	base := m.Getenv("XDG_CACHE_HOME")
	if base == "" {
		home := m.homeDir()
		if runtime.GOOS == "darwin" {
			base = filepath.Join(home, "Library", "Caches")
		} else {
			base = filepath.Join(home, ".cache")
		}
	}
	return filepath.Join(base, "berth", "claude")
}

// recordClaude keeps the project folder of a new --claude lease on this machine. A failure is a warning: the lease works, but its sessions will not come back by
// themselves.
func (m *Manager) recordClaude(pod *corev1.Pod, p *claudePlan) {
	st := claude.State{Version: 1, Namespace: m.NS, Lease: pod.Name, PodUID: string(pod.UID), Mode: p.Mode, LocalDir: p.LocalDir, LeaseDir: p.LeaseDir, Pullback: p.Pullback, ClaudeHome: p.ClaudeHome}
	if p.Mode == "config" {
		st.LocalDir = ""
	}
	if err := claude.WriteState(m.stateDir(), st); err != nil {
		m.logf("claude: this machine could not record where the sessions of %s belong (%v): they will not come back by themselves", pod.Name, err)
	}
}

func (m *Manager) forgetClaude(uid string, lease string) {
	if uid != "" {
		claude.RemoveState(m.stateDir(), m.NS, lease, uid)
	}
}

const readMarkerScript = `cat "$HOME/` + claude.MarkerFile + `" 2>/dev/null`

// pullScript prints, as a tar stream, the files of the project's session folder that are newer than the marker (the lease's start): the sessions made or
// continued in the lease. An empty stream when there are none. $1 is the folder's key, computed here from the project's folder in the lease.
const pullScript = `d="$HOME/.claude/projects/$1"; m="$HOME/` + claude.MarkerFile + `"
empty() { dd if=/dev/zero bs=1024 count=1 2>/dev/null; }  # two zero blocks: a valid empty archive (busybox tar refuses to make one)
[ -d "$d" ] && [ -f "$m" ] || { empty; exit 0; }
cd "$d" || exit 1
l=$(mktemp) || exit 1
find . -type f -newer "$m" > "$l"
z=; command -v gzip >/dev/null 2>&1 && z=z
if [ -s "$l" ]; then tar -c${z}f - -T "$l"; else empty; fi
r=$?; rm -f "$l"; exit $r`

// leaseMarker reads the lease's marker and checks it strictly. It says which folder of the lease is the project, nothing more. ok is false when the lease was
// not started with --claude (no marker) or the marker is not one this client trusts.
func (m *Manager) leaseMarker(ctx context.Context, lease string) (mk claude.Marker, ok bool, err error) {
	var out bytes.Buffer
	code, err := m.KC.Exec(ctx, kube.ExecOptions{Namespace: m.NS, Pod: lease, Container: Container,
		Command: AsSetup([]string{sessionBin, "sh", "-c", readMarkerScript}), Stdout: &out, Stderr: io.Discard})
	if err != nil {
		return mk, false, err
	}
	if code != 0 || len(bytes.TrimSpace(out.Bytes())) == 0 {
		return mk, false, nil
	}
	mk, err = claude.ParseMarker(out.Bytes(), config.LeaseHome)
	return mk, err == nil, nil
}

// claudeAnno is the lease's berth/claude annotation: the mode, and whether sessions come back by themselves.
func claudeAnno(p *corev1.Pod) (mode string, pullback bool) {
	v := p.Annotations[AnnoClaude]
	if v == "" {
		return "", false
	}
	mode, rest, _ := strings.Cut(v, ",")
	return mode, rest != "nopull"
}

// pullTarget works out where a lease's sessions come back to, from what this machine recorded (or, when it recorded nothing, from a folder the person
// names). ok is false, with a message, when there is no safe answer.
func (m *Manager) pullTarget(pod *corev1.Pod, dirOverride string) (st claude.State, why string, ok bool) {
	st, found, err := claude.ReadState(m.stateDir(), m.NS, pod.Name, string(pod.UID))
	if err != nil {
		return st, fmt.Sprintf("the record this machine keeps for lease %s cannot be used: %v", pod.Name, err), false
	}
	if found {
		if dirOverride != "" {
			return st, "", true // the record is what counts; --claude-dir is for leases this machine knows nothing about
		}
		return st, "", true
	}
	if dirOverride == "" {
		return st, fmt.Sprintf("this machine has no record of where the sessions of lease %s belong (it was started by another machine, or before berth kept that record): name the project folder with berth claude pull %s --claude-dir DIR", pod.Name, pod.Name), false
	}
	abs, err := filepath.Abs(expandHome(dirOverride))
	if err != nil {
		return st, err.Error(), false
	}
	if real, err := filepath.EvalSymlinks(abs); err == nil {
		abs = real
	}
	if fi, err := os.Stat(abs); err != nil || !fi.IsDir() {
		return st, fmt.Sprintf("--claude-dir %s is not a folder", dirOverride), false
	}
	work := m.Getenv("BERTH_WORKDIR")
	if work == "" {
		work = DefaultWorkDir
	}
	claudeHome := filepath.Join(m.homeDir(), ".claude")
	if cd := m.Getenv("CLAUDE_CONFIG_DIR"); cd != "" {
		claudeHome = cd
	}
	return claude.State{Version: 1, Namespace: m.NS, Lease: pod.Name, PodUID: string(pod.UID), Mode: "full", LocalDir: abs, LeaseDir: path.Join(work, filepath.Base(abs)), Pullback: true, ClaudeHome: claudeHome}, "", true
}

// ClaudePush runs the code step of --claude again in a running lease started with --claude: after you changed things on your laptop, only the new changes are
// sent (the lease's repository is kept, never wiped; see claudeCodeGit). codeOverride is --claude-code ("" = the config's).
func (m *Manager) ClaudePush(ctx context.Context, lease, codeOverride string) error {
	pod, err := m.KC.CS.CoreV1().Pods(m.NS).Get(ctx, lease, metav1.GetOptions{})
	if ee := kube.EndedFor(lease, pod, err); ee != nil {
		return ee
	}
	if err != nil {
		return err
	}
	mode, _ := claudeAnno(pod)
	switch mode {
	case "":
		return fmt.Errorf("lease %s was not started with --claude: there is no project folder to push", lease)
	case "full":
	default:
		return fmt.Errorf("lease %s was started with --claude=config: it holds no project code", lease)
	}
	st, why, ok := m.pullTarget(pod, "")
	if !ok {
		return fmt.Errorf("%s", strings.Replace(why, "berth claude pull "+pod.Name+" --claude-dir DIR", "start it again from this machine", 1))
	}
	d, _, err := m.Delegation(ctx)
	if err != nil {
		return err
	}
	code := codeOverride
	if code == "" {
		code = d.Claude.Code
	}
	engine, cerr := config.CodeEngine(code)
	if cerr != nil {
		if codeOverride != "" {
			return fmt.Errorf("--claude-code: %v", cerr)
		}
		m.logf("claude: %v; using auto", cerr)
	}
	if fi, err := os.Stat(st.LocalDir); err != nil || !fi.IsDir() {
		return fmt.Errorf("the project folder %s is not there any more", st.LocalDir)
	}
	p := &claudePlan{Mode: "full", LocalDir: st.LocalDir, LeaseDir: st.LeaseDir, LocalHome: m.homeDir(), LeaseHome: config.LeaseHome, CodeEngine: engine, GitDepth: d.Claude.GitDepth, Cfg: d.Claude}
	m.claudeCode(ctx, lease, p, m.Getenv("BERTH_QUIET") != "")
	return nil
}

// ClaudePull brings the sessions made in a --claude lease back into the project's folder on the laptop, by the merge rules of claude.MergeTree: it only
// ever adds or lengthens. force is the by-hand `berth claude pull`: it works when pull-back is off for the lease, says why when there is nothing to do, and
// takes dirOverride (--claude-dir) for a lease this machine has no record of.
func (m *Manager) ClaudePull(ctx context.Context, lease string, force bool, dirOverride string) error {
	pod, err := m.KC.CS.CoreV1().Pods(m.NS).Get(ctx, lease, metav1.GetOptions{})
	if ee := kube.EndedFor(lease, pod, err); ee != nil {
		return ee
	}
	if err != nil {
		return err
	}
	mode, pullback := claudeAnno(pod)
	switch {
	case mode == "":
		if force {
			return fmt.Errorf("lease %s was not started with --claude: there are no sessions to bring back", lease)
		}
		return nil
	case mode != "full":
		if force {
			return fmt.Errorf("lease %s was started with --claude=config: it holds no project sessions", lease)
		}
		return nil
	case !pullback && !force:
		return nil
	}
	st, why, ok := m.pullTarget(pod, dirOverride)
	if !ok {
		if force {
			return fmt.Errorf("%s", why)
		}
		return nil // a lease from another machine: nothing to say every time a shell closes
	}
	return m.pullInto(ctx, lease, st)
}

func (m *Manager) pullInto(ctx context.Context, lease string, st claude.State) error {
	pullMu.Lock()
	defer pullMu.Unlock()
	if st.Mode != "full" || st.LocalDir == "" || st.LeaseDir == "" {
		return fmt.Errorf("lease %s has no project folder to bring sessions back for", lease)
	}
	// both keys are worked out here from the two folders; nothing the lease says decides them
	leaseKey, localKey := claude.ProjectKey(st.LeaseDir), claude.ProjectKey(st.LocalDir)
	dst := filepath.Join(st.ClaudeHome, "projects", localKey)
	tmp, err := os.MkdirTemp("", "berth-pull-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)

	pr, pw := io.Pipe()
	type unpacked struct {
		skipped []string
		err     error
	}
	done := make(chan unpacked, 1)
	go func() {
		// the lease sends gzip when it can; what is read is capped AFTER decompression, a little above the largest total the file sizes may add up to
		r, err := tarx.MaybeGunzip(pr, pullMaxTotal+pullMaxTotal/4+(64<<20), nil)
		var sk []string
		if err == nil {
			sk, err = tarx.UnpackLimited(r, tmp, tarx.Limits{MaxFile: pullMaxFile, MaxTotal: pullMaxTotal, Allow: claude.ValidSessionPath})
		}
		io.Copy(io.Discard, pr) // let the lease finish writing whatever is left
		done <- unpacked{sk, err}
	}()
	code, err := m.KC.Exec(ctx, kube.ExecOptions{Namespace: m.NS, Pod: lease, Container: Container,
		Command: AsSetup([]string{sessionBin, "sh", "-c", pullScript, "_", leaseKey}), Stdout: pw, Stderr: m.Err})
	pw.Close()
	u := <-done
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("could not read the sessions in the lease (exit %d)", code)
	}
	if u.err != nil {
		return fmt.Errorf("sessions from the lease: %w", u.err)
	}
	res, err := claude.MergeTree(tmp, dst, lease)
	if err != nil {
		return err
	}
	res.Skipped = append(res.Skipped, u.skipped...)
	m.reportPull(st, dst, lease, res)
	return nil
}

func (m *Manager) reportPull(st claude.State, dst, lease string, res claude.MergeResult) {
	if n := len(res.Skipped); n > 0 {
		m.logf("claude: %d file%s from %s did not look like Claude sessions and %s not brought back", n, plural(n), lease, map[bool]string{true: "was", false: "were"}[n == 1])
	}
	if res.Changed() == 0 {
		if m.Getenv("BERTH_QUIET") == "" {
			m.logf("claude: no new sessions in %s to bring back", lease)
		}
		return
	}
	where := strings.Replace(dst, m.homeDir(), "~", 1)
	var bits []string
	if n := len(res.New); n > 0 {
		bits = append(bits, fmt.Sprintf("%d new", n))
	}
	if n := len(res.Extended); n > 0 {
		bits = append(bits, fmt.Sprintf("%d continued", n))
	}
	total := len(res.New) + len(res.Extended) + len(res.Diverged)
	m.logf("claude: brought back %d file%s from %s to %s (%s)", total, plural(total), lease, where, strings.Join(bits, ", "))
	for _, f := range res.Diverged {
		m.logf("claude: %s changed here and in the lease: yours is kept, the lease's is saved as %s", f, claude.FromName(f, lease))
	}
}

// pullAfterSession brings sessions back when the lease is a --claude lease with pull-back on and the session that just closed was the last one. Problems are
// warnings: the session itself is over and its exit code stands.
func (m *Manager) pullAfterSession(ctx context.Context, lease string) {
	// the person may have pressed Ctrl-C to leave the session: the pull still has to run
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Minute)
	defer cancel()
	pod, err := m.KC.CS.CoreV1().Pods(m.NS).Get(ctx, lease, metav1.GetOptions{})
	if err != nil || kube.Finished(pod) || kube.Terminating(pod) {
		return
	}
	mode, pullback := claudeAnno(pod)
	if mode != "full" {
		return
	}
	if n, err := m.sessionCount(ctx, lease); err == nil && n > 0 {
		return // another shell is still open: the last one to close brings the sessions back
	}
	m.codeSafetyNet(ctx, lease, pod)
	if !pullback {
		return
	}
	if err := m.ClaudePull(ctx, lease, false, ""); err != nil {
		m.logf("claude: sessions were not brought back: %v (berth claude pull %s tries again)", err, lease)
	}
}

// sessionCount is the number of sessions (shells, commands and jobs) open in a lease. A pull-back runs after the session it follows has closed, so it
// counts the others only.
func (m *Manager) sessionCount(ctx context.Context, lease string) (int, error) {
	var out bytes.Buffer
	code, err := m.KC.Exec(ctx, kube.ExecOptions{Namespace: m.NS, Pod: lease, Container: Container,
		Command: []string{"sh", "-c", countSessions}, Stdout: &out})
	if err != nil {
		return 0, err
	}
	if code != 0 {
		return 0, fmt.Errorf("exit %d", code)
	}
	var n int
	_, err = fmt.Sscan(strings.TrimSpace(out.String()), &n)
	return n, err
}

// claudePullBeforeEnd is the pull-back of berth down and berth run: for a live --claude lease, before it is removed. It is quiet for every other lease, and
// returns the pod's uid so the caller can forget the record once the lease is gone ("" for a lease that is not a --claude lease).
func (m *Manager) claudePullBeforeEnd(ctx context.Context, lease string) (uid string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Minute)
	defer cancel()
	pod, err := m.KC.CS.CoreV1().Pods(m.NS).Get(ctx, lease, metav1.GetOptions{})
	if err != nil || apierrors.IsNotFound(err) || kube.Finished(pod) || kube.Terminating(pod) {
		return ""
	}
	mode, pullback := claudeAnno(pod)
	if mode == "" {
		return ""
	}
	if mode == "full" {
		m.codeSafetyNet(ctx, lease, pod)
	}
	if mode == "full" && pullback {
		if err := m.ClaudePull(ctx, lease, false, ""); err != nil {
			m.logf("claude: sessions were not brought back before the lease ended: %v", err)
		}
	}
	return string(pod.UID)
}

// claudeProjectDir is the project folder of a --claude lease, relative to the lease's home ("work/proj"), or "". The record on this machine is used when
// there is one; otherwise the lease's marker, checked strictly (it only names a folder to open claude in, in the person's own lease).
func (m *Manager) claudeProjectDir(ctx context.Context, lease string) string {
	if pod, err := m.KC.CS.CoreV1().Pods(m.NS).Get(ctx, lease, metav1.GetOptions{}); err == nil {
		if st, ok, err := claude.ReadState(m.stateDir(), m.NS, lease, string(pod.UID)); err == nil && ok && st.Mode == "full" {
			return strings.TrimPrefix(leaseTilde(st.LeaseDir), "~/")
		}
	}
	if mk, ok, err := m.leaseMarker(ctx, lease); err == nil && ok && mk.Mode == "full" {
		return strings.TrimPrefix(leaseTilde(mk.LeaseDir), "~/")
	}
	return ""
}

// ClaudeRun opens claude in the lease's project folder: berth claude [LEASE] [-- ARGS]. With no project (a lease not started with --claude) it runs in the
// home. in/out/errw are the terminal.
func (m *Manager) ClaudeRun(ctx context.Context, lease string, args []string, in *os.File, out, errw io.Writer) (int, error) {
	if !m.LeaseHas(ctx, lease, "claude") {
		return 1, fmt.Errorf("claude is not installed in lease %s: start one with berth up IMAGE --claude (or run the official installer there)", lease)
	}
	return m.ExecIn(ctx, ExecOptions{Lease: lease, Command: append([]string{"claude"}, args...), Dir: m.claudeProjectDir(ctx, lease)}, in, out, errw)
}
