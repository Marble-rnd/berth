package lease

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"
)

// loginShell is what runs when a lease is entered with no command: bash when the image has it, else sh, both as login shells.
var loginShell = []string{"sh", "-c", `if command -v bash >/dev/null 2>&1; then exec bash -l; else exec sh -l; fi`}

// wrapScript runs a command in a directory with extra variables: $1 is the directory (empty: where the session starts), then NAME=VALUE pairs, then
// the command.
const wrapScript = `d=$1; shift; [ -z "$d" ] || cd -- "$d" || exit 127; exec env "$@"`

// EnvPairs turns -e flags into NAME=VALUE pairs. A bare NAME takes its value from the caller's environment (and is left out when it is not set), as
// docker run -e does.
func EnvPairs(flags []string, getenv func(string) string) ([]string, error) {
	var out []string
	for _, f := range flags {
		name, _, hasValue := strings.Cut(f, "=")
		if name == "" {
			return nil, fmt.Errorf("-e %q: the variable needs a name (NAME=VALUE)", f)
		}
		if hasValue {
			out = append(out, f)
		} else if v := getenv(name); v != "" {
			out = append(out, name+"="+v)
		}
	}
	return out, nil
}

// WrapCommand puts variables and a directory in front of a command, for berth exec and berth run. With nothing to add the command is returned as it
// is; with no command a login shell stands in for it.
func WrapCommand(cmd, env []string, dir string) []string {
	if len(env) == 0 && dir == "" {
		return cmd
	}
	if len(cmd) == 0 {
		cmd = loginShell
	}
	out := []string{"sh", "-c", wrapScript, "_", dir}
	out = append(out, env...)
	return append(out, cmd...)
}

// withEnv puts variables in front of a detached job's command (its directory is the job's own).
func withEnv(cmd, env []string) []string {
	if len(env) == 0 {
		return cmd
	}
	return append(append([]string{"env"}, env...), cmd...)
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
		id, err := m.RunJob(ctx, o.Lease, o.Dir, o.Keep, withEnv(o.Command, o.Env))
		if err != nil {
			return 1, err
		}
		m.logf("job %s started in %s (berth logs -f %s %s)", id, o.Lease, o.Lease, id)
		fmt.Fprintln(m.Out, id)
		return 0, nil
	}
	if len(o.Command) == 0 && len(o.Env) == 0 && o.Dir == "" {
		return m.Shell(ctx, o.Lease, in, out, errw)
	}
	return m.Exec(ctx, o.Lease, WrapCommand(o.Command, o.Env, o.Dir), in, out, errw)
}
