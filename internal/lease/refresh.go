package lease

import (
	"context"
	"fmt"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/Marble-rnd/berth/internal/awscred"
)

// What berth refresh can send again.
const (
	RefreshAWS   = "aws"
	RefreshEnv   = "env"
	RefreshFiles = "files"
)

// Refresh sends a running lease what your config delegates, again: your AWS session (the profile the lease started with is read anew) and your
// delegated files (the lease sees the new content within about a minute). Environment variables cannot be changed in a running lease: they are fixed
// when it starts, so only is "env" refused, and with no only a note says that they were left as they are. only is "", "aws", "env" or "files".
func (m *Manager) Refresh(ctx context.Context, lease, only string) error {
	switch only {
	case "", RefreshAWS, RefreshEnv, RefreshFiles:
	default:
		return fmt.Errorf("--only takes aws, env or files, not %q", only)
	}
	pod, err := m.KC.CS.CoreV1().Pods(m.NS).Get(ctx, lease, metav1.GetOptions{})
	if err != nil {
		if apierrors.IsNotFound(err) {
			return fmt.Errorf("no lease %s (see berth ps)", lease)
		}
		return err
	}
	if only == RefreshEnv {
		return fmt.Errorf("environment variables are fixed when a lease starts, so they cannot be re-sent: start a new lease (berth down %s; berth up ...)", lease)
	}
	var problems []string
	if only == "" || only == RefreshAWS {
		if err := m.refreshAWS(ctx, lease, pod.Annotations[AnnoAWS], only == RefreshAWS); err != nil {
			problems = append(problems, err.Error())
		}
	}
	if only == "" || only == RefreshFiles {
		mode := "ephemeral"
		if pod.Labels[LabelHome] == "true" {
			mode = "home"
		}
		if err := m.refreshFiles(ctx, lease, mode, pod.Labels[LabelTier], only == RefreshFiles); err != nil {
			problems = append(problems, err.Error())
		}
	}
	if only == "" {
		if d, _, err := m.Delegation(ctx); err == nil && len(d.Env) > 0 {
			m.logf("env: variables are fixed when a lease starts, so they were not re-sent (start a new lease to change them)")
		}
	}
	if len(problems) > 0 {
		return fmt.Errorf("%s", strings.Join(problems, "; "))
	}
	return nil
}

// refreshAWS re-sends the AWS session. A lease that has none is skipped quietly, unless the person asked for exactly this (asked).
func (m *Manager) refreshAWS(ctx context.Context, lease, profile string, asked bool) error {
	s, err := m.KC.CS.CoreV1().Secrets(m.NS).Get(ctx, "creds-"+lease, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		if asked {
			return fmt.Errorf("aws: this lease has no delegated AWS session")
		}
		return nil
	}
	if err != nil {
		return err
	}
	b, exp, err := awscred.Refresh(ctx, profile)
	if err != nil {
		return fmt.Errorf("aws: %w", err)
	}
	// keep the owner reference: update only the data
	s.Data = map[string][]byte{"aws.json": b}
	if _, err := m.KC.CS.CoreV1().Secrets(m.NS).Update(ctx, s, metav1.UpdateOptions{}); err != nil {
		return err
	}
	m.logf("%s", refreshedMsg(exp))
	return nil
}

func refreshedMsg(exp *time.Time) string {
	if exp != nil {
		return "aws: refreshed, expires " + exp.Format("2006-01-02T15:04:05Z07:00")
	}
	return "aws: refreshed"
}

// refreshFiles reads your delegated files again and replaces what the lease has under /run/berth/files. A lease that started without files cannot get
// them later (the volume is part of the pod): that is said, not guessed.
func (m *Manager) refreshFiles(ctx context.Context, lease, mode, tier string, asked bool) error {
	d, _, err := m.Delegation(ctx)
	if err != nil {
		return err
	}
	fd := m.collectFiles(d, mode, tier)
	s, err := m.KC.CS.CoreV1().Secrets(m.NS).Get(ctx, "files-"+lease, metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
		if len(fd.data) > 0 {
			m.logf("files: this lease started without delegated files, so it cannot get them now (start a new lease)")
		} else if asked {
			return fmt.Errorf("files: your config delegates no files to this lease")
		}
		return nil
	case err != nil:
		return err
	}
	if len(fd.data) == 0 {
		return fmt.Errorf("files: none of your delegated files can be read now; the lease keeps what it has")
	}
	s.Data = fd.data
	if _, err := m.KC.CS.CoreV1().Secrets(m.NS).Update(ctx, s, metav1.UpdateOptions{}); err != nil {
		return err
	}
	m.logf("files: refreshed %s (the lease sees them within about a minute)", strings.Join(fd.names, " "))
	return nil
}
