package eks

import (
	"context"
	"errors"
	"strings"
	"testing"

	ekstypes "github.com/aws/aws-sdk-go-v2/service/eks/types"
	"github.com/aws/smithy-go"
	"sigs.k8s.io/yaml"
)

func TestKubeconfigForTwoClusters(t *testing.T) {
	b, err := Kubeconfig([]Cluster{
		{Name: "staging", Region: "", Endpoint: "https://AAA.gr7.us-east-2.eks.amazonaws.com", CA: "Q0E tcw=="},
		{Name: "prod_eu", Region: "eu-west-1", Endpoint: "https://BBB.gr7.eu-west-1.eks.amazonaws.com", CA: "Q0Ey"},
		{Name: "staging", Region: "us-west-2", Endpoint: "https://dup.example", CA: "x"}, // a name twice: the first one stays
	})
	if err != nil {
		t.Fatal(err)
	}
	var kc map[string]any
	if err := yaml.Unmarshal(b, &kc); err != nil {
		t.Fatalf("not YAML: %v\n%s", err, b)
	}
	if kc["apiVersion"] != "v1" || kc["kind"] != "Config" || kc["current-context"] != "staging" {
		t.Fatalf("header: %v", kc)
	}
	for _, k := range []string{"clusters", "contexts", "users"} {
		if n := len(kc[k].([]any)); n != 2 {
			t.Fatalf("%s: want 2 entries (the duplicate name is dropped), got %d\n%s", k, n, b)
		}
	}
	text := string(b)
	for _, want := range []string{
		"server: https://AAA.gr7.us-east-2.eks.amazonaws.com", "certificate-authority-data: Q0E tcw==", "server: https://BBB.gr7.eu-west-1.eks.amazonaws.com",
		"apiVersion: client.authentication.k8s.io/v1beta1", "command: " + HelperPath, "interactiveMode: Never", "provideClusterInfo: false",
		"name: AWS_PROFILE", "value: default", "name: AWS_EC2_METADATA_DISABLED", "- token\n", "- --region\n", "- us-east-2\n", "- eu-west-1\n", "- prod_eu\n",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("kubeconfig lacks %q:\n%s", want, text)
		}
	}
	// no credential and no token is ever written into it
	for _, bad := range []string{"token:", "SessionToken", "AccessKey", "secret", "dup.example"} {
		if strings.Contains(text, bad) {
			t.Errorf("kubeconfig must not contain %q:\n%s", bad, text)
		}
	}
	if _, err := Kubeconfig(nil); err == nil {
		t.Fatal("no cluster is an error")
	}
}

type apiErr struct{ code string }

func (e apiErr) Error() string                 { return e.code }
func (e apiErr) ErrorCode() string             { return e.code }
func (e apiErr) ErrorMessage() string          { return e.code }
func (e apiErr) ErrorFault() smithy.ErrorFault { return smithy.FaultClient }

func TestClassify(t *testing.T) {
	ctx := context.Background()
	deadline, cancel := context.WithTimeout(ctx, 0)
	defer cancel()
	for name, tc := range map[string]struct {
		err  error
		ctx  context.Context
		want Kind
	}{
		"typed not found":  {&ekstypes.ResourceNotFoundException{}, ctx, KindNotFound},
		"api not found":    {apiErr{"ResourceNotFoundException"}, ctx, KindNotFound},
		"denied":           {apiErr{"AccessDeniedException"}, ctx, KindDenied},
		"expired token":    {apiErr{"ExpiredTokenException"}, ctx, KindDenied},
		"deadline":         {context.DeadlineExceeded, ctx, KindTimeout},
		"deadline in ctx":  {errors.New("RequestCanceled: request canceled"), deadline, KindTimeout},
		"i/o timeout text": {errors.New("dial tcp 1.2.3.4:443: i/o timeout"), ctx, KindTimeout},
		"no such host":     {errors.New("lookup eks.us-east-2.amazonaws.com: no such host"), ctx, KindTimeout},
		"other":            {errors.New("boom"), ctx, KindOther},
	} {
		got := Classify(tc.ctx, tc.err)
		var e *Error
		if !errors.As(got, &e) || e.Kind != tc.want {
			t.Errorf("%s: kind = %v, want %v (%v)", name, got, tc.want, got)
		}
	}
	// already classified: unchanged
	first := &Error{KindDenied, errors.New("x")}
	if got := Classify(ctx, first); got != error(first) {
		t.Fatal("an Error is returned as it is")
	}
}

func TestNameAndRegionRules(t *testing.T) {
	for s, ok := range map[string]bool{"staging": true, "prod_eu-1": true, "A": true, "": false, "-x": false, "a b": false, "a/b": false, strings.Repeat("a", 101): false} {
		if ValidName(s) != ok {
			t.Errorf("ValidName(%q) = %v", s, !ok)
		}
	}
	for s, ok := range map[string]bool{"us-east-2": true, "eu-west-1": true, "ap-southeast-4": true, "us-gov-west-1": true, "": false, "useast2": false, "us-east": false, "US-EAST-2": false} {
		if ValidRegion(s) != ok {
			t.Errorf("ValidRegion(%q) = %v", s, !ok)
		}
	}
	if Region("") != DefaultRegion || Region("eu-west-1") != "eu-west-1" {
		t.Fatal("region default")
	}
}
