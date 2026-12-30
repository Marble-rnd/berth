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
	return m.RefreshWith(ctx, lease, RefreshOptions{Only: only})
}

// RefreshOptions are the choices of berth refresh. AWSProfile switches the lease to another profile (it implies the AWS session): a lease keeps being
// refreshed from the profile it was switched to, also by an open shell.
type RefreshOptions struct {
	Only       string
	AWSProfile string
}

// RefreshWith is Refresh with options.
func (m *Manager) RefreshWith(ctx context.Context, lease string, o RefreshOptions) error {
	only := o.Only
	if o.AWSProfile != "" && only != "" && only != RefreshAWS {
		return fmt.Errorf("--aws-profile goes with the AWS session: use it without --only, or with --only aws")
	}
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
		if err := m.refreshAWS(ctx, lease, m.leaseAWSProfile(ctx, pod), o.AWSProfile, only == RefreshAWS || o.AWSProfile != ""); err != nil {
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

// refreshAWS re-sends the AWS session. A lease that has none is skipped quietly, unless the person asked for exactly this (asked). With override, the
// lease is switched to that profile; the Secret records it, so later refreshes (and an open shell's five-minute refresh) use it.
func (m *Manager) refreshAWS(ctx context.Context, lease, profile, override string, asked bool) error {
	if _, err := m.KC.CS.CoreV1().Secrets(m.NS).Get(ctx, "creds-"+lease, metav1.GetOptions{}); apierrors.IsNotFound(err) {
		if asked {
			return fmt.Errorf("aws: this lease has no delegated AWS session (a lease that started without one cannot get one later)")
		}
		return nil
	} else if err != nil {
		return err
	}
	var (
		b    []byte
		exp  *time.Time
		verb = "refreshed"
		use  = profile
	)
	if override != "" {
		res, err := resolveCreds(ctx, awscred.Options{FlagProfile: override, Getenv: m.Getenv, Say: func(s string) { m.logf("aws: %s", s) }})
		if err != nil {
			return fmt.Errorf("aws: %w", err)
		}
		b, exp, use, verb = res.JSON, res.Expires, res.Profile, "switched to"
	} else {
		var err error
		if b, exp, err = refreshCreds(ctx, profile); err != nil {
			return fmt.Errorf("aws: %w", err)
		}
	}
	if err := m.putCreds(ctx, lease, b, use); err != nil {
		return err
	}
	m.logf("%s", refreshedMsg(verb, use, awscred.Identify(ctx, b), exp))
	return nil
}

// refreshedMsg: "aws: refreshed profile dev, account 261743656858, role Developer, expires ...".
func refreshedMsg(verb, profile string, id awscred.Identity, exp *time.Time) string {
	msg := "aws: " + verb
	if profile != "" {
		msg += " profile " + profile + identityText(id)
	}
	if exp != nil {
		return msg + ", expires " + exp.Format("2006-01-02T15:04:05Z07:00")
	}
	return msg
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
