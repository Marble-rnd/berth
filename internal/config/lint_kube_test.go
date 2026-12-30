package config

import (
	"strings"
	"testing"
)

func TestLintKubeEKS(t *testing.T) {
	good := LintDelegation([]byte("kube:\n  eks:\n    - {name: staging}\n    - {name: prod_eu, region: eu-west-1}\n"))
	for _, w := range good {
		if strings.Contains(w, "kube") {
			t.Errorf("a good kube.eks gave a warning: %s", w)
		}
	}
	bad := strings.Join(LintDelegation([]byte(`kube:
  eks:
    - {name: staging}
    - {name: staging, region: eu-west-1}
    - {name: "bad name"}
    - {name: ok, region: mars}
    - {region: us-east-2}
    - {name: typo, regoin: us-east-2}
`)), "\n")
	for _, want := range []string{
		"kube.eks: 'staging' is listed twice (the first entry is used)",
		"kube.eks: 'bad name' is not an EKS cluster name",
		"kube.eks: ok: 'mars' is not an AWS region name like us-east-2",
		"a kube.eks entry has no name (ignored)",
		"regoin",
	} {
		if !strings.Contains(bad, want) {
			t.Errorf("missing warning %q in:\n%s", want, bad)
		}
	}
}
