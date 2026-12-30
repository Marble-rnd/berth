package lease

import (
	"context"
	"fmt"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/Marble-rnd/berth/internal/awscred"
)

// What berth refresh can send again.
const (
	RefreshAWS   = "aws"
	RefreshEnv   = "env"
	RefreshFiles = "files"
	RefreshKube  = "kube"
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
	case "", RefreshAWS, RefreshEnv, RefreshFiles, RefreshKube:
	default:
		return fmt.Errorf("--only takes aws, env, files or kube, not %q", only)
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
	var awsDoc []byte
	awsProfile := m.leaseAWSProfile(ctx, pod)
	if only == "" || only == RefreshAWS {
		doc, prof, err := m.refreshAWS(ctx, lease, awsProfile, o.AWSProfile, only == RefreshAWS || o.AWSProfile != "")
		if err != nil {
			problems = append(problems, err.Error())
		} else if doc != nil {
			awsDoc, awsProfile = doc, prof
		}
	}
	// the kubeconfig depends on the AWS account: a switch of profile makes it again too
	if only == "" || only == RefreshKube || (only == RefreshAWS && o.AWSProfile != "") {
		if err := m.refreshKube(ctx, pod, lease, awsDoc, awsProfile, only == RefreshKube); err != nil {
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

// refreshAWS re-sends the AWS session and returns the document it sent with its profile (the kubeconfig is made from them). A lease that has none is
// skipped quietly (nil document), unless the person asked for exactly this (asked). With override, the lease is switched to that profile; the Secret
// records it, so later refreshes (and an open shell's five-minute refresh) use it.
func (m *Manager) refreshAWS(ctx context.Context, lease, profile, override string, asked bool) ([]byte, string, error) {
	if _, err := m.KC.CS.CoreV1().Secrets(m.NS).Get(ctx, "creds-"+lease, metav1.GetOptions{}); apierrors.IsNotFound(err) {
		if asked {
			return nil, "", fmt.Errorf("aws: this lease has no delegated AWS session (a lease that started without one cannot get one later)")
		}
		return nil, "", nil
	} else if err != nil {
		return nil, "", err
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
			return nil, "", fmt.Errorf("aws: %w", err)
		}
		b, exp, use, verb = res.JSON, res.Expires, res.Profile, "switched to"
	} else {
		var err error
		if b, exp, err = refreshCreds(ctx, profile); err != nil {
			return nil, "", fmt.Errorf("aws: %w", err)
		}
	}
	if err := m.putCreds(ctx, lease, b, use); err != nil {
		return nil, "", err
	}
	m.logf("%s", refreshedMsg(verb, use, awscred.Identify(ctx, b), exp))
	return b, use, nil
}

// refreshKube makes the kubeconfig of the clusters in the config again and puts it in the lease. awsDoc is the credential document just sent (nil when
// only the kubeconfig was asked for: then the lease's profile is read once more, in memory, and the lease's own credentials are not touched).
func (m *Manager) refreshKube(ctx context.Context, pod *corev1.Pod, lease string, awsDoc []byte, profile string, asked bool) error {
	d, _, err := m.Delegation(ctx)
	if err != nil {
		return err
	}
	entries := kubeEntries(d)
	if len(entries) == 0 {
		if asked {
			return fmt.Errorf("kube: your config has no kube.eks entries (berth config edit)")
		}
		return nil
	}
	if !leaseHasTools(pod, kubeTools...) {
		m.logf("kube: this lease has no %s tools, which a lease gets when it starts (berth up lists them): start a new lease to use the clusters of your config", strings.Join(kubeTools, " and "))
		return nil
	}
	if awsDoc == nil {
		var err error
		if awsDoc, _, err = refreshCreds(ctx, profile); err != nil {
			m.logf("kube: not made: the AWS session of this lease could not be read (%v)", err)
			return nil
		}
	}
	m.DeliverKube(ctx, lease, awsDoc, profile, entries, true)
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
