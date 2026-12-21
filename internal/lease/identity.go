package lease

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"

	authv1 "k8s.io/api/authentication/v1"
	authzv1 "k8s.io/api/authorization/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/wait"
)

// AnnoSubject records whose namespace this is: the authenticated username of the person who created it. The cluster's admission policy checks it
// against the requester, and the provisioner binds exactly that subject.
const AnnoSubject = "berth/subject"

var subjectName = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,54}[a-z0-9])?$`)

// SubjectName turns an authenticated username (an email) into the part of the namespace name: the text before "@", lower case, with "." and
// "_" as "-". It must be a valid DNS label part (at most 56 characters, so that "berth-" + name stays within 63). The admission policy applies
// the same rule, so the two must stay identical.
func SubjectName(username string) (string, error) {
	local, _, ok := strings.Cut(username, "@")
	if !ok {
		return "", fmt.Errorf("username %q is not an email", username)
	}
	n := strings.NewReplacer("_", "-", ".", "-").Replace(strings.ToLower(local))
	if !subjectName.MatchString(n) {
		return "", fmt.Errorf("the part of %q before the @ cannot name a namespace: use letters, digits, '.', '_' and '-' (at most 56 characters)", username)
	}
	return n, nil
}

// Identify asks the API server who the caller is. Groups always come from it (they decide the class). When the username is an email, the
// namespace is named after it, unless the person chose a name with BERTH_USER. Anything else (an admin, a service account) keeps the name from
// BERTH_USER or the OS user, as before. A cluster that cannot answer leaves everything as it was.
func (m *Manager) Identify(ctx context.Context, userOverride bool) error {
	res, err := m.KC.CS.AuthenticationV1().SelfSubjectReviews().Create(ctx, &authv1.SelfSubjectReview{}, metav1.CreateOptions{})
	if err != nil {
		return nil
	}
	ui := res.Status.UserInfo
	m.Groups = ui.Groups
	if !strings.Contains(ui.Username, "@") {
		return nil
	}
	m.Subject = ui.Username
	if userOverride {
		return nil
	}
	n, err := SubjectName(ui.Username)
	if err != nil {
		return err
	}
	m.Who, m.NS = n, Namespace(n)
	return nil
}

// ensureNamespace makes sure the principal's namespace exists. A person who is not yet bound to it waits for the cluster's provisioner.
func (m *Manager) ensureNamespace(ctx context.Context) error {
	labels := map[string]string{LabelOwner: m.Who}
	var annos map[string]string
	if m.Subject != "" {
		annos = map[string]string{AnnoSubject: m.Subject}
	}
	if err := m.KC.EnsureNamespaceFor(ctx, m.NS, labels, annos); err != nil {
		return fmt.Errorf("namespace %s: %w", m.NS, err)
	}
	if m.Subject == "" {
		return nil
	}
	return m.waitAccess(ctx)
}

// waitAccess waits until the caller may create pods in their namespace. It is immediate when the cluster set that up already; for a new
// namespace it covers the moment before the provisioner has bound the person.
func (m *Manager) waitAccess(ctx context.Context) error {
	allowed := func() bool {
		r, err := m.KC.CS.AuthorizationV1().SelfSubjectAccessReviews().Create(ctx, &authzv1.SelfSubjectAccessReview{Spec: authzv1.SelfSubjectAccessReviewSpec{
			ResourceAttributes: &authzv1.ResourceAttributes{Namespace: m.NS, Verb: "create", Resource: "pods"}}}, metav1.CreateOptions{})
		return err == nil && r.Status.Allowed
	}
	if allowed() {
		return nil
	}
	m.logf("waiting for the cluster to set up namespace %s...", m.NS)
	err := wait.PollUntilContextTimeout(ctx, 500*time.Millisecond, 30*time.Second, true, func(context.Context) (bool, error) { return allowed(), nil })
	if err != nil {
		return fmt.Errorf("you have no access to namespace %s: the cluster's provisioner has not set it up (is it running?), or the name belongs to someone else; ask an admin", m.NS)
	}
	return nil
}
