package lease

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// RunOptions is berth run: a new lease, one command, then the lease goes.
type RunOptions struct {
	Up      UpOptions
	Command []string
	Env     []string // NAME=VALUE
	Dir     string
	Detach  bool // start the command as job 1 and return; the lease ends after the job plus Keep
	Keep    int  // seconds to hold the lease after the command ends (0 removes it at once; with Detach the job's grace)
}

// RunNew creates a lease, runs the command in it and returns its exit code. Without Detach the output streams to the caller and the lease is removed
// afterwards (unless Keep holds it); with Detach the lease name is printed and the call returns once the job has started.
func (m *Manager) RunNew(ctx context.Context, o RunOptions, in *os.File, out, errw io.Writer) (int, error) {
	if len(o.Command) == 0 {
		return 1, fmt.Errorf("berth run needs a command after the image")
	}
	o.Up.Quiet = true
	name, err := m.Up(ctx, o.Up)
	if err != nil {
		// it was created but never became ready: do not leave it behind. A required init step that failed is the exception: the lease is kept for the
		// person to look at (the error says so)
		var ie *InitError
		if name != "" && !errors.As(err, &ie) {
			m.removeLease(context.WithoutCancel(ctx), name)
		}
		return 1, err
	}
	if o.Dir == "" && o.Up.Claude == "full" { // run the command in the lease's copy of the project folder, as a person would after cd
		if mk, ok, merr := m.leaseMarker(ctx, name); merr == nil && ok {
			o.Dir = strings.TrimPrefix(leaseTilde(mk.LeaseDir), "~/")
		}
	}
	if o.Detach {
		cmd, err := m.wrap(ctx, name, o.Command, o.Env, "")
		if err == nil {
			var id string
			if id, err = m.RunJob(ctx, name, o.Dir, o.Keep, cmd); err == nil {
				m.logf("job %s started in %s (berth logs -f %s)", id, name, name)
				fmt.Fprintln(m.Out, name)
				return 0, nil
			}
		}
		if err != nil {
			m.removeLease(context.WithoutCancel(ctx), name)
			return 1, err
		}
	}
	cmd, err := m.wrap(ctx, name, o.Command, o.Env, o.Dir)
	if err != nil {
		m.removeLease(context.WithoutCancel(ctx), name)
		return 1, err
	}
	code, err := m.Exec(ctx, name, cmd, in, out, errw)
	bg := context.WithoutCancel(ctx)
	m.claudePullBeforeEnd(bg, name) // sessions made by the command come back before the lease goes (or is held)
	if o.Keep > 0 && err == nil {
		// a detached sleep is a session, so the lease stays alive that long
		if _, herr := m.RunJob(bg, name, "", 0, []string{"sleep", strconv.Itoa(o.Keep)}); herr == nil {
			m.logf("lease %s stays for %ds (berth exec %s; berth down %s ends it now)", name, o.Keep, name, name)
			return code, err
		}
	}
	m.removeLease(bg, name)
	return code, err
}

// removeLease deletes a lease and waits until it is gone. It says nothing when the lease is already gone.
func (m *Manager) removeLease(ctx context.Context, name string) {
	bg := metav1.DeletePropagationBackground
	if err := m.KC.CS.CoreV1().Pods(m.NS).Delete(ctx, name, metav1.DeleteOptions{PropagationPolicy: &bg}); err != nil && !apierrors.IsNotFound(err) {
		m.logf("could not remove lease %s: %v (berth down %s)", name, err, name)
		return
	}
	_ = m.waitGone(ctx, name)
}
