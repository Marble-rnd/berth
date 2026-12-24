// Package provisioner sets up what a person needs in a namespace they created for themselves: the right to use it, and a starting quota.
//
// berth has no server in the request path. A person creates "berth-<name>" with the annotation berth/subject set to their username; the cluster's
// admission policy only lets that through when the name and the annotation match the requester. This controller then binds exactly that subject.
// It trusts the annotation only after checking it against the namespace name again, so a mistake in admission cannot bind someone to another
// person's namespace.
package provisioner

import (
	"context"
	"fmt"
	"reflect"
	"time"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/cache"
	"k8s.io/client-go/util/workqueue"

	"github.com/Marble-rnd/berth/internal/config"
	"github.com/Marble-rnd/berth/internal/lease"
)

const (
	// UserRoleBinding is the RoleBinding created in each namespace; it points at the cluster's ClusterRole UserRole.
	UserRoleBinding = "berth-user"
	DefaultUserRole = "berth-user"
	// PullSyncRole is the ClusterRole that lets the provisioner write the pull secrets, bound in each berth namespace and not cluster-wide.
	PullSyncRole    = "berth-pull-sync"
	PullSyncBinding = "berth-pull-sync"
)

type Provisioner struct {
	CS       kubernetes.Interface
	UserRole string // ClusterRole bound in each namespace
	Self     string // the provisioner's own user name; set so it can give itself the right to write pull secrets in a namespace
	Logf     func(string, ...any)
}

func (p *Provisioner) logf(f string, a ...any) {
	if p.Logf != nil {
		p.Logf(f, a...)
	}
}

func (p *Provisioner) role() string {
	if p.UserRole != "" {
		return p.UserRole
	}
	return DefaultUserRole
}

// Reconcile brings one namespace to the state it should be in. It is idempotent and does nothing for a namespace it did not create the
// binding for: one without a subject (chart-managed, or made by an admin).
func (p *Provisioner) Reconcile(ctx context.Context, name string) error {
	ns, err := p.CS.CoreV1().Namespaces().Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil // gone; what it owned is collected with it
	}
	if err != nil {
		return err
	}
	if ns.DeletionTimestamp != nil {
		return nil
	}
	who := ns.Labels[lease.LabelOwner]
	// Pull secrets go to every berth namespace, chart-managed or self-service, but only to one whose name matches its owner label, so a
	// label put on some other namespace does not make it receive the credential.
	var pullErr error
	if who != "" && lease.Namespace(who) == ns.Name {
		pullErr = p.syncPullSecrets(ctx, ns.Name)
	}
	subject := ns.Annotations[lease.AnnoSubject]
	if subject == "" {
		return pullErr
	}
	if want, err := lease.SubjectName(subject); err != nil || want != who || lease.Namespace(who) != ns.Name {
		p.logf("refusing %s: subject %q does not own a namespace of that name", ns.Name, subject)
		return nil
	}
	owner := []metav1.OwnerReference{{APIVersion: "v1", Kind: "Namespace", Name: ns.Name, UID: ns.UID}}
	if err := p.ensureRoleBinding(ctx, ns.Name, subject); err != nil {
		return fmt.Errorf("rolebinding in %s: %w", ns.Name, err)
	}
	if err := p.ensureReadOwnNamespace(ctx, ns.Name, subject, owner); err != nil {
		return fmt.Errorf("namespace access for %s: %w", ns.Name, err)
	}
	if err := p.ensureQuota(ctx, ns.Name); err != nil {
		return fmt.Errorf("quota in %s: %w", ns.Name, err)
	}
	p.logf("provisioned %s for %s", ns.Name, subject)
	return pullErr // the person gets their access either way; a missing credential is retried
}

// policy is the stored policy, nil when there is none.
func (p *Provisioner) policy(ctx context.Context) (*config.Policy, error) {
	cm, err := p.CS.CoreV1().ConfigMaps(lease.PolicyNamespace).Get(ctx, lease.PolicyName, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	pol, err := config.ParsePolicy([]byte(cm.Data["policy.yaml"]))
	if err != nil {
		return nil, fmt.Errorf("the stored policy does not parse: %w", err)
	}
	return pol, nil
}

// syncPullSecrets copies each Secret the policy lists under image_pull_secrets from berth-system into the namespace, so lease pods can pull a
// private image. It keeps them equal to the source, which is how a rotated credential reaches every namespace at the next resync.
func (p *Provisioner) syncPullSecrets(ctx context.Context, ns string) error {
	pol, err := p.policy(ctx)
	if err != nil {
		return err
	}
	names := pol.PullSecrets()
	if len(names) == 0 {
		return nil
	}
	if err := p.ensurePullAccess(ctx, ns); err != nil {
		return fmt.Errorf("pull secret access in %s: %w", ns, err)
	}
	dst := p.CS.CoreV1().Secrets(ns)
	for _, name := range names {
		src, err := p.CS.CoreV1().Secrets(lease.PolicyNamespace).Get(ctx, name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			return fmt.Errorf("pull secret %s/%s does not exist yet", lease.PolicyNamespace, name)
		}
		if err != nil {
			return err
		}
		want := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns, Labels: map[string]string{"app.kubernetes.io/managed-by": "berth-provisioner"}},
			Type:       src.Type,
			Data:       src.Data,
		}
		have, err := dst.Get(ctx, name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			if _, err = dst.Create(ctx, want, metav1.CreateOptions{}); err != nil {
				return fmt.Errorf("copy %s to %s: %w", name, ns, err)
			}
			continue
		}
		if err != nil {
			return err
		}
		if have.Type != want.Type { // a Secret's type cannot be changed in place
			if err := dst.Delete(ctx, name, metav1.DeleteOptions{}); err != nil {
				return err
			}
			if _, err = dst.Create(ctx, want, metav1.CreateOptions{}); err != nil {
				return fmt.Errorf("copy %s to %s: %w", name, ns, err)
			}
			continue
		}
		if !reflect.DeepEqual(have.Data, want.Data) || have.Labels["app.kubernetes.io/managed-by"] != "berth-provisioner" {
			have.Data = want.Data
			if have.Labels == nil {
				have.Labels = map[string]string{}
			}
			have.Labels["app.kubernetes.io/managed-by"] = "berth-provisioner"
			if _, err = dst.Update(ctx, have, metav1.UpdateOptions{}); err != nil {
				return fmt.Errorf("update %s in %s: %w", name, ns, err)
			}
		}
	}
	return nil
}

// ensurePullAccess lets the provisioner write Secrets in this namespace only. Without Self (tests, or a run that could not learn its own name)
// it does nothing and the writes use whatever rights the provisioner already has.
func (p *Provisioner) ensurePullAccess(ctx context.Context, ns string) error {
	if p.Self == "" {
		return nil
	}
	want := &rbacv1.RoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: PullSyncBinding, Namespace: ns, Labels: map[string]string{"app.kubernetes.io/managed-by": "berth-provisioner"}},
		RoleRef:    rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: PullSyncRole},
		Subjects:   []rbacv1.Subject{userSubject(p.Self)},
	}
	api := p.CS.RbacV1().RoleBindings(ns)
	have, err := api.Get(ctx, want.Name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		_, err = api.Create(ctx, want, metav1.CreateOptions{})
		return err
	}
	if err != nil {
		return err
	}
	if have.RoleRef != want.RoleRef || !reflect.DeepEqual(have.Subjects, want.Subjects) {
		if err := api.Delete(ctx, want.Name, metav1.DeleteOptions{}); err != nil {
			return err
		}
		_, err = api.Create(ctx, want, metav1.CreateOptions{})
	}
	return err
}

func userSubject(name string) rbacv1.Subject {
	return rbacv1.Subject{Kind: rbacv1.UserKind, APIGroup: rbacv1.GroupName, Name: name}
}

func (p *Provisioner) ensureRoleBinding(ctx context.Context, ns, subject string) error {
	want := &rbacv1.RoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: UserRoleBinding, Namespace: ns, Labels: map[string]string{"app.kubernetes.io/managed-by": "berth-provisioner"}},
		RoleRef:    rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: p.role()},
		Subjects:   []rbacv1.Subject{userSubject(subject)},
	}
	api := p.CS.RbacV1().RoleBindings(ns)
	have, err := api.Get(ctx, want.Name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		_, err = api.Create(ctx, want, metav1.CreateOptions{})
		return err
	}
	if err != nil {
		return err
	}
	if have.RoleRef != want.RoleRef { // a roleRef cannot be changed in place
		if err := api.Delete(ctx, want.Name, metav1.DeleteOptions{}); err != nil {
			return err
		}
		_, err = api.Create(ctx, want, metav1.CreateOptions{})
		return err
	}
	if !reflect.DeepEqual(have.Subjects, want.Subjects) {
		have.Subjects = want.Subjects
		_, err = api.Update(ctx, have, metav1.UpdateOptions{})
	}
	return err
}

// ensureReadOwnNamespace lets the person read their own namespace by name (the client checks it exists). The objects belong to the Namespace, so
// they go away with it.
func (p *Provisioner) ensureReadOwnNamespace(ctx context.Context, ns, subject string, owner []metav1.OwnerReference) error {
	name := "berth-namespace-" + ns[len("berth-"):]
	role := &rbacv1.ClusterRole{
		ObjectMeta: metav1.ObjectMeta{Name: name, OwnerReferences: owner, Labels: map[string]string{"app.kubernetes.io/managed-by": "berth-provisioner"}},
		Rules:      []rbacv1.PolicyRule{{APIGroups: []string{""}, Resources: []string{"namespaces"}, ResourceNames: []string{ns}, Verbs: []string{"get"}}},
	}
	crs := p.CS.RbacV1().ClusterRoles()
	if have, err := crs.Get(ctx, name, metav1.GetOptions{}); apierrors.IsNotFound(err) {
		if _, err := crs.Create(ctx, role, metav1.CreateOptions{}); err != nil {
			return err
		}
	} else if err != nil {
		return err
	} else if !reflect.DeepEqual(have.Rules, role.Rules) {
		have.Rules = role.Rules
		if _, err := crs.Update(ctx, have, metav1.UpdateOptions{}); err != nil {
			return err
		}
	}
	binding := &rbacv1.ClusterRoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: name, OwnerReferences: owner, Labels: map[string]string{"app.kubernetes.io/managed-by": "berth-provisioner"}},
		RoleRef:    rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: name},
		Subjects:   []rbacv1.Subject{userSubject(subject)},
	}
	crbs := p.CS.RbacV1().ClusterRoleBindings()
	have, err := crbs.Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		_, err = crbs.Create(ctx, binding, metav1.CreateOptions{})
		return err
	}
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(have.Subjects, binding.Subjects) {
		have.Subjects = binding.Subjects
		_, err = crbs.Update(ctx, have, metav1.UpdateOptions{})
	}
	return err
}

// ensureQuota gives a new namespace a starting quota from the policy, so there is a limit before the person's first `berth up`. It never
// overwrites one that exists: from then on the client sets it, within what admission allows for the person's class.
func (p *Provisioner) ensureQuota(ctx context.Context, ns string) error {
	api := p.CS.CoreV1().ResourceQuotas(ns)
	if _, err := api.Get(ctx, lease.QuotaName, metav1.GetOptions{}); err == nil {
		return nil
	} else if !apierrors.IsNotFound(err) {
		return err
	}
	pol, err := p.policy(ctx)
	if err != nil {
		return err
	}
	_, err = api.Create(ctx, lease.BuildQuota(ns, pol.QuotaFor("human", lease.BuiltinQuota)), metav1.CreateOptions{})
	if apierrors.IsAlreadyExists(err) {
		return nil
	}
	return err
}

// Run watches the berth namespaces until ctx ends. Every resync re-checks all of them, which repairs a deleted binding.
func (p *Provisioner) Run(ctx context.Context, resync time.Duration) error {
	factory := informers.NewSharedInformerFactoryWithOptions(p.CS, resync, informers.WithTweakListOptions(func(o *metav1.ListOptions) {
		o.LabelSelector = lease.LabelOwner
	}))
	inf := factory.Core().V1().Namespaces().Informer()
	q := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[string]())
	defer q.ShutDown()
	enqueue := func(obj any) {
		if ns, ok := obj.(*corev1.Namespace); ok {
			q.Add(ns.Name)
		}
	}
	if _, err := inf.AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc:    enqueue,
		UpdateFunc: func(_, n any) { enqueue(n) },
	}); err != nil {
		return err
	}
	factory.Start(ctx.Done())
	if !cache.WaitForCacheSync(ctx.Done(), inf.HasSynced) {
		return fmt.Errorf("the namespace cache did not sync")
	}
	p.logf("watching berth namespaces")
	go func() { <-ctx.Done(); q.ShutDown() }()
	for {
		name, quit := q.Get()
		if quit {
			return nil
		}
		if err := p.Reconcile(ctx, name); err != nil {
			p.logf("%s: %v (will retry)", name, err)
			q.AddRateLimited(name)
		} else {
			q.Forget(name)
		}
		q.Done(name)
	}
}
