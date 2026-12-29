package lease

import (
	"context"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"

	"github.com/Marble-rnd/berth/internal/kube"
)

// loginShell stands in for the command when a session needs variables or a directory but the person gave no command: a second berth-session with no
// command, which opens the lease user's own login shell (the passwd entry berth-prepare wrote: the person's choice, else bash when the lease has it, else
// sh). The client no longer guesses a shell.
var loginShell = []string{sessionBin}

// wrapScript runs a command in a directory with variables: $1 is a file of `export NAME='value'` lines (empty: none), $2 the directory (empty: where
// the session starts), then the command. The file is read and removed first, so the values are never in an argument list (ps, a job's cmd file, berth top).
const wrapScript = `f=$1; d=$2; shift 2; if [ -n "$f" ]; then . "$f"; rm -f "$f"; fi; [ -z "$d" ] || cd -- "$d" || exit 127; exec "$@"`

// stageScript stores what arrives on stdin in a private file and prints its path.
const stageScript = `umask 077; f=$(mktemp /tmp/berth-env.XXXXXX) || exit 1; cat > "$f"; echo "$f"`

// envName is what a variable may be called.
var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// shellQuote quotes a value for sh: inside single quotes nothing is special, and a single quote itself is closed, escaped and reopened.
func shellQuote(v string) string { return "'" + strings.ReplaceAll(v, "'", `'\''`) + "'" }

// exportLines turns NAME=VALUE pairs into the text of a file that sh sources.
func exportLines(pairs []string) string {
	var b strings.Builder
	for _, p := range pairs {
		n, v, _ := strings.Cut(p, "=")
		b.WriteString("export " + n + "=" + shellQuote(v) + "\n")
	}
	return b.String()
}

// EnvPairs turns -e flags into NAME=VALUE pairs. A bare NAME takes its value from the caller's environment (and is left out when it is not set), as
// docker run -e does.
func EnvPairs(flags []string, getenv func(string) string) ([]string, error) {
	var out []string
	for _, f := range flags {
		name, _, hasValue := strings.Cut(f, "=")
		if !envName.MatchString(name) {
			return nil, fmt.Errorf("-e: %q is not a variable name (letters, digits and _, not starting with a digit)", name)
		}
		if hasValue {
			out = append(out, f)
		} else if v := getenv(name); v != "" {
			out = append(out, name+"="+v)
		}
	}
	return out, nil
}

// WrapCommand puts a directory and a file of variables (see stageEnv) in front of a command, for berth exec and berth run. With nothing to add the
// command is returned as it is; with no command a login shell stands in for it.
func WrapCommand(cmd []string, envFile, dir string) []string {
	if envFile == "" && dir == "" {
		return cmd
	}
	if len(cmd) == 0 {
		cmd = loginShell
	}
	return append([]string{"sh", "-c", wrapScript, "_", envFile, dir}, cmd...)
}

// stageEnv writes the variables into a private file in the lease and returns its path. They travel over stdin, never in an argument list.
func (m *Manager) stageEnv(ctx context.Context, lease string, pairs []string) (string, error) {
	var out strings.Builder
	code, err := m.KC.Exec(ctx, kube.ExecOptions{Namespace: m.NS, Pod: lease, Container: Container, Command: AsSetup([]string{sessionBin, "sh", "-c", stageScript}),
		Stdin: strings.NewReader(exportLines(pairs)), Stdout: &out, Stderr: m.Err})
	if err != nil {
		return "", err
	}
	if code != 0 {
		return "", fmt.Errorf("could not pass the environment variables to the lease (exit %d)", code)
	}
	return strings.TrimSpace(out.String()), nil
}

// wrap is WrapCommand with the variables staged first.
func (m *Manager) wrap(ctx context.Context, lease string, cmd, env []string, dir string) ([]string, error) {
	file := ""
	if len(env) > 0 {
		var err error
		if file, err = m.stageEnv(ctx, lease, env); err != nil {
			return nil, err
		}
	}
	return WrapCommand(cmd, file, dir), nil
}

// ExecOptions is berth exec: a command (or a login shell) in a lease you have.
type ExecOptions struct {
	Lease   string
	Command []string
	Env     []string // NAME=VALUE
	Dir     string   // working directory; relative to the home
	Detach  bool     // start the command as a job and return its number
	Keep    int      // with Detach: seconds to hold the lease after the job ends
}

// ExecIn runs berth exec. Detached, it prints the job's number. With no command it opens a login shell (with the mount map, and the AWS session kept
// fresh while it is open); otherwise it runs the command as a session and returns its exit code.
func (m *Manager) ExecIn(ctx context.Context, o ExecOptions, in *os.File, out, errw io.Writer) (int, error) {
	if o.Detach {
		if len(o.Command) == 0 {
			return 1, fmt.Errorf("exec -d needs a command to run")
		}
		cmd, err := m.wrap(ctx, o.Lease, o.Command, o.Env, "")
		if err != nil {
			return 1, err
		}
		id, err := m.RunJob(ctx, o.Lease, o.Dir, o.Keep, cmd)
		if err != nil {
			return 1, err
		}
		m.logf("job %s started in %s (berth logs -f %s %s)", id, o.Lease, o.Lease, id)
		fmt.Fprintln(m.Out, id)
		return 0, nil
	}
	if len(o.Command) == 0 && len(o.Env) == 0 && o.Dir == "" {
		code, err := m.Shell(ctx, o.Lease, in, out, errw)
		m.pullAfterSession(ctx, o.Lease)
		return code, err
	}
	cmd, err := m.wrap(ctx, o.Lease, o.Command, o.Env, o.Dir)
	if err != nil {
		return 1, err
	}
	code, err := m.Exec(ctx, o.Lease, cmd, in, out, errw)
	m.pullAfterSession(ctx, o.Lease)
	return code, err
}
