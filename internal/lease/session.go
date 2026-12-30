package lease

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"golang.org/x/term"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/Marble-rnd/berth/internal/kube"
	"github.com/Marble-rnd/berth/internal/tarx"
)

const sessionBin = "/opt/berth/berth-session"

// AsSetup wraps a command that runs through berth-session so the session is registered as SETUP: the lease stays alive while it runs, but it is not the
// person's first shell (berth-init: the idle time is still whole after it, and the 30 s grace does not start because of it). It is for every session
// berth opens for its own purposes (init steps, copies, the rsync transport, staging, probes). A person's own sessions (berth exec, a shell, a command, a
// job) are not wrapped. The variable is set by sh and read (and removed) by berth-session; an older berth-session in a lease image ignores it, so a new
// client with an old overlay keeps the old behaviour. sh is what every other berth script here already needs.
func AsSetup(cmd []string) []string {
	return append([]string{"sh", "-c", `BERTH_SESSION_KIND=setup exec "$@"`, "_"}, cmd...)
}

// bannerScript runs in the lease: it prints the mount map (with real sizes from df) and then becomes the session.
const bannerScript = `echo; echo "── $1"; shift
printf "  %-34s %-10s %-26s %-36s %s\n" PATH KEEPS WHAT BACKING "USED/SIZE"
for row in "$@"; do p=${row%%|*}; row=${row#*|}; k=${row%%|*}; row=${row#*|}; w=${row%%|*}; b=${row#*|}
  u=$(df -P -h "$p" 2>/dev/null | awk 'NR==2 {print $3"/"$2}')
  printf "  %-34s %-10s %-26s %-36s %s\n" "$p" "$k" "$w" "$b" "$u"; done
echo "  everything else (/, /tmp, installed tools)  ephemeral: lost with the lease"; echo
exec /opt/berth/berth-session`

var mountWhat = map[string]string{
	"home": "your home", "work": "work dir (repos)", "docker-data": "docker images/containers",
	"gen": "generated aws/kube config", "creds": "delegated AWS session", "files": "delegated files",
}

// header and mountRows describe a lease from its pod spec: what each mount is and whether it survives the lease.
func header(p *corev1.Pod) string {
	c := p.Spec.Containers[0]
	home := "ephemeral"
	if p.Labels[LabelHome] == "true" {
		home = "persistent"
	}
	return fmt.Sprintf("berth lease %s · %s (%s CPU / %s) · home: %s", p.Name, p.Labels[LabelTier], c.Resources.Limits.Cpu(), c.Resources.Limits.Memory(), home)
}

func mountRows(p *corev1.Pod) []string {
	vols := map[string]corev1.Volume{}
	for _, v := range p.Spec.Volumes {
		vols[v.Name] = v
	}
	mounts := append([]corev1.VolumeMount(nil), p.Spec.Containers[0].VolumeMounts...)
	sort.Slice(mounts, func(i, j int) bool { return mounts[i].MountPath < mounts[j].MountPath })
	var rows []string
	for _, m := range mounts {
		what, ok := mountWhat[m.Name]
		if !ok {
			continue
		}
		v := vols[m.Name]
		keeps, backing := "ephemeral", "other"
		switch {
		case v.PersistentVolumeClaim != nil:
			keeps, backing = "persistent", "PVC "+v.PersistentVolumeClaim.ClaimName
		case v.EmptyDir != nil && v.EmptyDir.Medium == corev1.StorageMediumMemory:
			backing = "memory (never on disk)"
		case v.EmptyDir != nil:
			backing = "emptyDir on node disk"
			if v.EmptyDir.SizeLimit != nil {
				backing += ", limit " + v.EmptyDir.SizeLimit.String()
			}
		case v.Secret != nil:
			backing = "Secret in memory"
		}
		rows = append(rows, strings.Join([]string{m.MountPath, keeps, what, backing}, "|"))
	}
	return rows
}

// Exec runs a command in a lease as a registered session: the lease stays alive while it runs. With no command it opens a login shell.
func (m *Manager) Exec(ctx context.Context, lease string, cmd []string, in io.Reader, out, errw io.Writer) (int, error) {
	tty := false
	var size *sizeQueue
	if f, ok := in.(*os.File); ok && term.IsTerminal(int(f.Fd())) {
		tty = true
		var closeClip func()
		out, closeClip = m.clipboardOut(ctx, out)
		defer closeClip()
		restore, err := rawMode(int(f.Fd()))
		if err == nil {
			defer restore()
		}
		size = newSizeQueue(ctx, int(f.Fd()))
	}
	o := kube.ExecOptions{Namespace: m.NS, Pod: lease, Container: Container, Command: append([]string{sessionBin}, cmd...), Stdin: in, Stdout: out, Stderr: errw, TTY: tty}
	if size != nil {
		o.Size = size
	}
	return m.KC.Exec(ctx, o)
}

func rawMode(fd int) (func(), error) {
	old, err := term.MakeRaw(fd)
	if err != nil {
		return func() {}, err
	}
	return func() { _ = term.Restore(fd, old) }, nil
}

// Shell opens an interactive shell: the mount map first, then a session. While it is open, a delegated AWS session is kept fresh.
func (m *Manager) Shell(ctx context.Context, lease string, in *os.File, out, errw io.Writer) (int, error) {
	pod, err := m.KC.CS.CoreV1().Pods(m.NS).Get(ctx, lease, metav1.GetOptions{})
	if ee := kube.EndedFor(lease, pod, err); ee != nil {
		return 1, ee
	}
	if err != nil {
		return 1, err
	}
	rctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if hasCreds(pod) && pod.Annotations[AnnoAWS] != "" {
		go m.keepFresh(rctx, lease, pod.Annotations[AnnoAWS]) // the profile is read again at every tick (berth refresh --aws-profile can change it)
	}

	cmd := []string{}
	if m.Getenv("BERTH_QUIET") == "" {
		// the banner script is the session's command: it ends by running the real session
		tty := term.IsTerminal(int(in.Fd()))
		var size *sizeQueue
		if tty {
			var closeClip func()
			out, closeClip = m.clipboardOut(ctx, out)
			defer closeClip()
			if restore, err := rawMode(int(in.Fd())); err == nil {
				defer restore()
			}
			size = newSizeQueue(rctx, int(in.Fd()))
		}
		args := append([]string{"sh", "-c", bannerScript, "_", header(pod)}, mountRows(pod)...)
		o := kube.ExecOptions{Namespace: m.NS, Pod: lease, Container: Container, Command: args, Stdin: in, Stdout: out, Stderr: errw, TTY: tty}
		if size != nil {
			o.Size = size
		}
		code, err := m.KC.Exec(rctx, o)
		m.afterShell(ctx, lease, pod)
		return code, err
	}
	code, err := m.Exec(rctx, lease, cmd, in, out, errw)
	m.afterShell(ctx, lease, pod)
	return code, err
}

func hasCreds(p *corev1.Pod) bool {
	for _, v := range p.Spec.Volumes {
		if v.Name == "creds" {
			return true
		}
	}
	return false
}

func (m *Manager) afterShell(ctx context.Context, lease string, pod *corev1.Pod) {
	if m.LiveSessions(ctx, lease) != 0 {
		return
	}
	grace := "30"
	for _, e := range pod.Spec.Containers[0].Env {
		if e.Name == "BERTH_GRACE" {
			grace = e.Value
		}
	}
	m.logf("lease %s has no sessions left: it ends in %ss unless you reattach (berth exec %s); end it now with: berth down %s", lease, grace, lease, lease)
}

func (m *Manager) keepFresh(ctx context.Context, lease, profile string) {
	t := time.NewTicker(5 * time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			_ = m.refresh(ctx, lease, profile)
		}
	}
}

func (m *Manager) refresh(ctx context.Context, lease, profile string) error {
	// the profile recorded on the Secret wins over the one the shell was opened with: the person may have switched the lease since
	if s, err := m.KC.CS.CoreV1().Secrets(m.NS).Get(ctx, "creds-"+lease, metav1.GetOptions{}); err == nil && s.Annotations[AnnoAWS] != "" {
		profile = s.Annotations[AnnoAWS]
	}
	b, _, err := refreshCreds(ctx, profile)
	if err != nil {
		return err
	}
	return m.putCreds(ctx, lease, b, "")
}

// upScript and downScript are POSIX sh (no [[ ]], no ${x/y/z}, no arrays): they run as `sh -c` in any image. $1 is the path on the lease: a leading ~ is the
// home, a trailing / says "into this directory".
const upScript = `case $1 in ""|"~") d=$HOME/ ;; "~/"*) d=$HOME/${1#"~/"} ;; *) d=$1 ;; esac; base=$2
z=; [ "$3" = z ] && z=z          # the stream is gzip (berth compresses what it sends)
w=; tar --version 2>&1 | grep -q GNU && w=--warning=no-timestamp   # GNU tar: no warning for files whose time is ahead of this clock (busybox does not say it)
if [ -d "$d" ] || case $1 in */) true ;; *) false ;; esac; then mkdir -p "$d" && exec tar $w -x${z}f - -C "$d" --no-same-owner
else mkdir -p "$(dirname "$d")" || exit 1  # a destination that cannot exist is found before the upload, not after it
t=$(mktemp -d); tar $w -x${z}f - -C "$t" --no-same-owner && rm -rf "$d" && mv "$t/$base" "$d"; r=$?; rm -rf "$t"; exit $r; fi`

const downScript = `case $1 in "~") p=$HOME ;; "~/"*) p=$HOME/${1#"~/"} ;; *) p=$1 ;; esac
[ -e "$p" ] || { echo "berth cp: $1: no such file on the lease" >&2; tar -cf - -T /dev/null; exit 3; }
shift; p=${p%/}
z=; command -v gzip >/dev/null 2>&1 && z=z   # compress what is sent back (the client reads gzip and plain tar alike)
exec tar -C "$(dirname "$p")" "$@" -c${z}f - "$(basename "$p")"`

// CopyTo copies a local file or directory into a lease. The local side is packed in Go; the lease unpacks with its own tar.
func (m *Manager) CopyTo(ctx context.Context, lease, src, rpath string, excludes []string) error {
	return m.CopyToWith(ctx, lease, src, rpath, CopyOptions{Excludes: excludes})
}

// CopyFrom copies a file or directory out of a lease. The lease packs with its tar; the local side unpacks in Go, strictly.
func (m *Manager) CopyFrom(ctx context.Context, lease, rpath, dst string, excludes []string) error {
	return m.CopyFromWith(ctx, lease, rpath, dst, excludes, nil)
}

// CopyFromWith is CopyFrom that counts the bytes received in prog (which may be nil) and reports a slow copy.
func (m *Manager) CopyFromWith(ctx context.Context, lease, rpath, dst string, excludes []string, prog *Progress) error {
	dstIsDir := strings.HasSuffix(dst, "/")
	if st, err := os.Stat(dst); err == nil && st.IsDir() {
		dstIsDir = true
	}
	into := dst
	var tmp string
	if !dstIsDir {
		var err error
		if tmp, err = os.MkdirTemp(filepath.Dir(dst), ".berth-cp-"); err != nil {
			if err2 := os.MkdirAll(filepath.Dir(dst), 0o755); err2 != nil {
				return err2
			}
			if tmp, err = os.MkdirTemp(filepath.Dir(dst), ".berth-cp-"); err != nil {
				return err
			}
		}
		defer os.RemoveAll(tmp)
		into = tmp
	}
	args := []string{sessionBin, "sh", "-c", downScript, "_", rpath}
	for _, e := range excludes {
		args = append(args, "--exclude", e)
	}
	pr, pw := io.Pipe()
	done := make(chan error, 1)
	wire := &tarx.CountWriter{}
	go func() {
		// the lease sends gzip when it can; the unpacked size is capped, so a few kilobytes of gzip never fill this disk
		r, err := tarx.MaybeGunzip(pr, maxDownloadBytes, wire)
		if err == nil {
			if prog != nil {
				prog.setWire(wire)
				r = io.TeeReader(r, prog)
			}
			err = tarx.Unpack(r, into)
		}
		io.Copy(io.Discard, pr)
		done <- err
	}()
	if prog != nil {
		defer prog.Start()()
	}
	warn := newCopyWarnings(m.Err, prog)
	defer warn.Close()
	code, err := m.KC.Exec(ctx, kube.ExecOptions{Namespace: m.NS, Pod: lease, Container: Container, Command: AsSetup(args), Stdout: pw, Stderr: warn})
	pw.Close()
	uerr := <-done
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("copy failed (exit %d)", code)
	}
	if uerr != nil {
		return uerr
	}
	if !dstIsDir {
		base := filepath.Base(strings.TrimRight(rpath, "/"))
		if err := os.RemoveAll(dst); err != nil {
			return err
		}
		return os.Rename(filepath.Join(tmp, base), dst)
	}
	return nil
}

func atoi(s string) int { n, _ := strconv.Atoi(strings.TrimSpace(s)); return n }
