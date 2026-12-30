// Package eks builds the kubeconfig a lease gets for the EKS clusters named under `kube: eks:` in the person's config. It runs on the laptop, where berth has
// the AWS session: it asks EKS for each cluster's address and certificate authority (DescribeCluster), and writes a kubeconfig whose login step is the
// aws-iam-authenticator tool of the toolbox (it signs a token with the lease's own AWS credentials). No credential, and no token, is ever written into the
// kubeconfig. Nothing here needs the aws CLI in the lease.
package eks

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awseks "github.com/aws/aws-sdk-go-v2/service/eks"
	ekstypes "github.com/aws/aws-sdk-go-v2/service/eks/types"
	"github.com/aws/smithy-go"
	"sigs.k8s.io/yaml"
)

// DefaultRegion is used when an entry names none (the same default berth always had for kube.eks).
const DefaultRegion = "us-east-2"

// HelperPath is where the toolbox mounts the token helper in a lease (the tool eks-auth holds aws-iam-authenticator).
const HelperPath = "/opt/berth-tools/eks-auth/bin/aws-iam-authenticator"

// LookupTimeout bounds one DescribeCluster call.
const LookupTimeout = 10 * time.Second

// Cluster is what a kubeconfig needs to know about a cluster.
type Cluster struct {
	Name     string
	Region   string
	Endpoint string
	CA       string // base64 of the PEM certificate authority, as EKS returns it
	ARN      string
}

// Failure kinds, for the message a person reads.
type Kind int

const (
	KindOther Kind = iota
	KindNotFound
	KindDenied
	KindTimeout
)

// Error is a lookup failure with its kind.
type Error struct {
	Kind Kind
	Err  error
}

func (e *Error) Error() string { return e.Err.Error() }
func (e *Error) Unwrap() error { return e.Err }

// Describe looks one cluster up. Tests (and the kind test seam) replace it; it never returns a cluster without an endpoint and a certificate authority.
var Describe = func(ctx context.Context, creds aws.Credentials, region, name string) (*Cluster, error) {
	client := awseks.New(awseks.Options{
		Region:      region,
		Credentials: aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) { return creds, nil }),
	})
	out, err := client.DescribeCluster(ctx, &awseks.DescribeClusterInput{Name: aws.String(name)})
	if err != nil {
		return nil, Classify(ctx, err)
	}
	c := out.Cluster
	if c == nil || aws.ToString(c.Endpoint) == "" || c.CertificateAuthority == nil || aws.ToString(c.CertificateAuthority.Data) == "" {
		return nil, &Error{KindOther, errors.New("EKS did not return an endpoint and a certificate authority for the cluster (is it still being created?)")}
	}
	return &Cluster{Name: name, Region: region, Endpoint: aws.ToString(c.Endpoint), CA: aws.ToString(c.CertificateAuthority.Data), ARN: aws.ToString(c.Arn)}, nil
}

// Classify sorts an SDK error into the kinds berth explains in its own words.
func Classify(ctx context.Context, err error) error {
	var e *Error
	if errors.As(err, &e) {
		return err
	}
	var nf *ekstypes.ResourceNotFoundException
	if errors.As(err, &nf) {
		return &Error{KindNotFound, err}
	}
	var api smithy.APIError
	if errors.As(err, &api) {
		switch api.ErrorCode() {
		case "ResourceNotFoundException":
			return &Error{KindNotFound, err}
		case "AccessDeniedException", "AccessDenied", "UnauthorizedOperation", "UnrecognizedClientException", "ExpiredToken", "ExpiredTokenException":
			return &Error{KindDenied, err}
		}
	}
	if errors.Is(err, context.DeadlineExceeded) || ctx.Err() == context.DeadlineExceeded || strings.Contains(err.Error(), "context deadline exceeded") ||
		strings.Contains(err.Error(), "i/o timeout") || strings.Contains(err.Error(), "no such host") || strings.Contains(err.Error(), "connection refused") {
		return &Error{KindTimeout, err}
	}
	return &Error{KindOther, err}
}

var (
	nameRe   = regexp.MustCompile(`^[0-9A-Za-z][A-Za-z0-9_-]{0,99}$`)
	regionRe = regexp.MustCompile(`^[a-z]{2}(-[a-z]+)+-[0-9]$`)
)

// ValidName and ValidRegion say whether an entry of kube.eks can be used (an EKS cluster name is 1 to 100 letters, digits, hyphens and underscores).
func ValidName(s string) bool   { return nameRe.MatchString(s) }
func ValidRegion(s string) bool { return regionRe.MatchString(s) }

// Region returns the entry's region or the default.
func Region(r string) string {
	if r == "" {
		return DefaultRegion
	}
	return r
}

type kcluster struct {
	Server string `json:"server"`
	CA     string `json:"certificate-authority-data"`
}
type kctx struct {
	Cluster string `json:"cluster"`
	User    string `json:"user"`
}
type kenv struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}
type kexec struct {
	APIVersion         string   `json:"apiVersion"`
	Command            string   `json:"command"`
	Args               []string `json:"args"`
	Env                []kenv   `json:"env"`
	InteractiveMode    string   `json:"interactiveMode"`
	ProvideClusterInfo bool     `json:"provideClusterInfo"`
}
type kuser struct {
	Exec kexec `json:"exec"`
}
type config struct {
	APIVersion     string         `json:"apiVersion"`
	Kind           string         `json:"kind"`
	CurrentContext string         `json:"current-context"`
	Preferences    map[string]any `json:"preferences"`
	Clusters       []namedCluster `json:"clusters"`
	Contexts       []namedContext `json:"contexts"`
	Users          []namedUser    `json:"users"`
}
type namedCluster struct {
	Name    string   `json:"name"`
	Cluster kcluster `json:"cluster"`
}
type namedContext struct {
	Name    string `json:"name"`
	Context kctx   `json:"context"`
}
type namedUser struct {
	Name string `json:"name"`
	User kuser  `json:"user"`
}

// Kubeconfig writes the kubeconfig for the clusters (the first one is the current context). The login of each user is the token helper with the cluster's
// name and region. The helper reads the lease's AWS credentials from the generated config (AWS_PROFILE=default there); the metadata service is switched off
// so a failure does not wait on it. The name of a cluster is the name of its cluster, context and user.
func Kubeconfig(clusters []Cluster) ([]byte, error) {
	if len(clusters) == 0 {
		return nil, errors.New("no cluster to write a kubeconfig for")
	}
	c := config{APIVersion: "v1", Kind: "Config", CurrentContext: clusters[0].Name, Preferences: map[string]any{}}
	seen := map[string]bool{}
	for _, cl := range clusters {
		if seen[cl.Name] {
			continue
		}
		seen[cl.Name] = true
		c.Clusters = append(c.Clusters, namedCluster{Name: cl.Name, Cluster: kcluster{Server: cl.Endpoint, CA: cl.CA}})
		c.Contexts = append(c.Contexts, namedContext{Name: cl.Name, Context: kctx{Cluster: cl.Name, User: cl.Name}})
		c.Users = append(c.Users, namedUser{Name: cl.Name, User: kuser{Exec: kexec{
			APIVersion:         "client.authentication.k8s.io/v1beta1",
			Command:            HelperPath,
			Args:               []string{"token", "-i", cl.Name, "--region", Region(cl.Region)},
			Env:                []kenv{{"AWS_PROFILE", "default"}, {"AWS_EC2_METADATA_DISABLED", "true"}},
			InteractiveMode:    "Never",
			ProvideClusterInfo: false,
		}}})
	}
	return yaml.Marshal(c)
}

// Line formats the success line.
func (c *Cluster) Line() string {
	return fmt.Sprintf("kube: %s ok (%s; context %s)", c.Name, c.Endpoint, c.Name)
}
