// Package kube is berth's thin layer over client-go: connection, exec, and the few object operations it needs.
package kube

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/httpstream"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	"k8s.io/client-go/tools/remotecommand"
	utilexec "k8s.io/client-go/util/exec"
)

type Client struct {
	CS      kubernetes.Interface
	Cfg     *rest.Config
	Context string // kubeconfig context; empty when running inside a cluster
}

// New connects with the kubeconfig (the named context, or the current one), or with the pod's service account when there is no
// kubeconfig and the process runs in a cluster: that is how an agent inside a pod uses berth.
func New(contextName string) (*Client, error) {
	rules := clientcmd.NewDefaultClientConfigLoadingRules()
	cc := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(rules, &clientcmd.ConfigOverrides{CurrentContext: contextName})
	raw, rawErr := cc.RawConfig()
	cfg, err := cc.ClientConfig()
	if err != nil {
		if os.Getenv("KUBERNETES_SERVICE_HOST") != "" {
			if icfg, ierr := rest.InClusterConfig(); ierr == nil {
				cs, cerr := kubernetes.NewForConfig(icfg)
				return &Client{CS: cs, Cfg: icfg}, cerr
			}
		}
		return nil, fmt.Errorf("no usable kubeconfig: %w", err)
	}
	name := contextName
	if name == "" && rawErr == nil {
		name = raw.CurrentContext
	}
	cs, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, err
	}
	return &Client{CS: cs, Cfg: cfg, Context: name}, nil
}

// IsLocal reports a kind cluster: it has no big nodes, so lease requests are kept small there.
func (c *Client) IsLocal() bool { return strings.HasPrefix(c.Context, "kind-") }

type ExecOptions struct {
	Namespace, Pod, Container string
	Command                   []string
	Stdin                     io.Reader
	Stdout, Stderr            io.Writer
	TTY                       bool
	Size                      remotecommand.TerminalSizeQueue
}

// Exec runs a command in a container and returns its exit code. err is non-nil only when the call itself failed.
func (c *Client) Exec(ctx context.Context, o ExecOptions) (int, error) {
	// the API refuses an exec that asks for none of stdin, stdout and stderr
	if o.Stdin == nil && o.Stdout == nil && o.Stderr == nil {
		o.Stdout = io.Discard
	}
	req := c.CS.CoreV1().RESTClient().Post().Resource("pods").Name(o.Pod).Namespace(o.Namespace).SubResource("exec")
	req.VersionedParams(&corev1.PodExecOptions{
		Container: o.Container, Command: o.Command,
		Stdin: o.Stdin != nil, Stdout: o.Stdout != nil, Stderr: o.Stderr != nil && !o.TTY, TTY: o.TTY,
	}, scheme.ParameterCodec)

	spdy, err := remotecommand.NewSPDYExecutor(c.Cfg, http.MethodPost, req.URL())
	if err != nil {
		return 1, err
	}
	ws, err := remotecommand.NewWebSocketExecutor(c.Cfg, http.MethodGet, req.URL().String())
	if err != nil {
		return 1, err
	}
	ex, err := remotecommand.NewFallbackExecutor(ws, spdy, httpstream.IsUpgradeFailure)
	if err != nil {
		return 1, err
	}
	so := remotecommand.StreamOptions{Stdin: o.Stdin, Stdout: o.Stdout, Tty: o.TTY, TerminalSizeQueue: o.Size}
	if !o.TTY {
		so.Stderr = o.Stderr
	}
	err = ex.StreamWithContext(ctx, so)
	var ce utilexec.CodeExitError
	if errors.As(err, &ce) {
		return ce.Code, nil
	}
	if err != nil {
		return 1, c.explainExecError(ctx, o, err)
	}
	return 0, nil
}

// EndedError is what a person sees instead of the API server's "container not found" when the pod they asked for has ended.
type EndedError struct {
	Pod, Why string
	Missing  bool // the pod is not there at all
}

func (e *EndedError) Error() string {
	if e.Missing {
		return fmt.Sprintf("there is no lease %s (a lease that ended is removed after a while, or the name is wrong): see berth ps -a", e.Pod)
	}
	return fmt.Sprintf("lease %s has ended (%s): start a new one with berth up IMAGE (berth ps -a lists the ended ones)", e.Pod, e.Why)
}

// endedWhy says why a pod cannot be entered when it has ended or is going away; "" when it looks alive.
func endedWhy(p *corev1.Pod) string {
	switch {
	case p.DeletionTimestamp != nil:
		return "it is being removed"
	case p.Status.Phase == corev1.PodSucceeded:
		return "it finished, as a lease does after its last session closes or its time runs out"
	case p.Status.Phase == corev1.PodFailed:
		if p.Status.Reason != "" {
			return "it failed: " + p.Status.Reason
		}
		return "it failed"
	}
	return ""
}

// explainExecError replaces a raw "container not found", "pod not found" or dial timeout with a plain EndedError when the pod has indeed ended or is
// gone. When the pod looks alive the original error is returned as it is.
func (c *Client) explainExecError(ctx context.Context, o ExecOptions, err error) error {
	if ctx.Err() != nil {
		return err // the person pressed Ctrl-C: not an ended lease
	}
	// any failure to reach the container can be an ended lease (container not found, or the node already gone: dial timeout), so look at the pod
	p, gerr := c.CS.CoreV1().Pods(o.Namespace).Get(ctx, o.Pod, metav1.GetOptions{})
	if ee := EndedFor(o.Pod, p, gerr); ee != nil {
		return ee
	}
	return err
}

// EndedFor turns the result of a pod lookup into an EndedError when the pod is missing, finished or going away; nil when it looks alive or the lookup
// failed for another reason.
func EndedFor(name string, p *corev1.Pod, getErr error) error {
	if apierrors.IsNotFound(getErr) {
		return &EndedError{Pod: name, Why: "it does not exist", Missing: true}
	}
	if getErr == nil && p != nil {
		if why := endedWhy(p); why != "" {
			return &EndedError{Pod: name, Why: why}
		}
	}
	return nil
}

func (c *Client) EnsureNamespace(ctx context.Context, name string, labels map[string]string) error {
	return c.EnsureNamespaceFor(ctx, name, labels, nil)
}

// EnsureNamespaceFor creates the namespace when it does not exist yet. A Get that is Forbidden does not mean "missing": a person who may create
// their own namespace but not read it (before the cluster has bound them) gets Forbidden for both a missing and an existing one, so try to create
// and let AlreadyExists say it is there.
func (c *Client) EnsureNamespaceFor(ctx context.Context, name string, labels, annotations map[string]string) error {
	_, err := c.CS.CoreV1().Namespaces().Get(ctx, name, metav1.GetOptions{})
	if err == nil {
		return nil
	}
	if !apierrors.IsNotFound(err) && !apierrors.IsForbidden(err) {
		return err
	}
	_, cerr := c.CS.CoreV1().Namespaces().Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: name, Labels: labels, Annotations: annotations}}, metav1.CreateOptions{})
	if apierrors.IsAlreadyExists(cerr) {
		return nil
	}
	return cerr
}

// NamespaceLabel reads a label of a namespace; "" when the namespace or the label does not exist.
func (c *Client) NamespaceLabel(ctx context.Context, ns, key string) string {
	n, err := c.CS.CoreV1().Namespaces().Get(ctx, ns, metav1.GetOptions{})
	if err != nil {
		return ""
	}
	return n.Labels[key]
}

// ConfigMapValue returns one key of a ConfigMap; ok is false when the ConfigMap or the key does not exist.
func (c *Client) ConfigMapValue(ctx context.Context, ns, name, key string) (string, bool, error) {
	cm, err := c.CS.CoreV1().ConfigMaps(ns).Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	v, ok := cm.Data[key]
	return v, ok, nil
}

func (c *Client) ApplyConfigMap(ctx context.Context, cm *corev1.ConfigMap) error {
	api := c.CS.CoreV1().ConfigMaps(cm.Namespace)
	_, err := api.Create(ctx, cm, metav1.CreateOptions{})
	if apierrors.IsAlreadyExists(err) {
		_, err = api.Update(ctx, cm, metav1.UpdateOptions{})
	}
	return err
}

func (c *Client) ApplySecret(ctx context.Context, s *corev1.Secret) error {
	api := c.CS.CoreV1().Secrets(s.Namespace)
	_, err := api.Create(ctx, s, metav1.CreateOptions{})
	if apierrors.IsAlreadyExists(err) {
		_, err = api.Update(ctx, s, metav1.UpdateOptions{})
	}
	return err
}

func (c *Client) ApplyQuota(ctx context.Context, q *corev1.ResourceQuota) error {
	api := c.CS.CoreV1().ResourceQuotas(q.Namespace)
	_, err := api.Create(ctx, q, metav1.CreateOptions{})
	if apierrors.IsAlreadyExists(err) {
		_, err = api.Update(ctx, q, metav1.UpdateOptions{})
	}
	return err
}

func (c *Client) ApplyPVC(ctx context.Context, p *corev1.PersistentVolumeClaim) error {
	_, err := c.CS.CoreV1().PersistentVolumeClaims(p.Namespace).Create(ctx, p, metav1.CreateOptions{})
	if apierrors.IsAlreadyExists(err) {
		return nil // a claim is never changed: it holds the home
	}
	return err
}

// OwnedBy makes the pod the owner of an object, so the object is garbage-collected with the lease.
func OwnedBy(pod *corev1.Pod) []metav1.OwnerReference {
	return []metav1.OwnerReference{{APIVersion: "v1", Kind: "Pod", Name: pod.Name, UID: pod.UID}}
}

func (c *Client) OwnSecret(ctx context.Context, ns, name string, pod *corev1.Pod) error {
	patch := []byte(fmt.Sprintf(`{"metadata":{"ownerReferences":[{"apiVersion":"v1","kind":"Pod","name":%q,"uid":%q}]}}`, pod.Name, pod.UID))
	_, err := c.CS.CoreV1().Secrets(ns).Patch(ctx, name, types.MergePatchType, patch, metav1.PatchOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	return err
}

func (c *Client) OwnConfigMap(ctx context.Context, ns, name string, pod *corev1.Pod) error {
	patch := []byte(fmt.Sprintf(`{"metadata":{"ownerReferences":[{"apiVersion":"v1","kind":"Pod","name":%q,"uid":%q}]}}`, pod.Name, pod.UID))
	_, err := c.CS.CoreV1().ConfigMaps(ns).Patch(ctx, name, types.MergePatchType, patch, metav1.PatchOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	return err
}

// Terminating reports a pod that is being deleted: it still says Running for a few seconds, but it is gone for every purpose here.
func Terminating(p *corev1.Pod) bool { return p.DeletionTimestamp != nil }

// Finished reports whether a pod has ended (Succeeded or Failed).
func Finished(p *corev1.Pod) bool {
	return p.Status.Phase == corev1.PodSucceeded || p.Status.Phase == corev1.PodFailed
}
