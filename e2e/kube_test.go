//go:build e2e

package e2e

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// kube: eks: in the config. EKS cannot be called from kind, so BERTH_EKS_FIXTURE (honoured on a kind cluster only) holds the answers DescribeCluster would
// give. Everything else is real: the tools added for it, the kubeconfig pushed into the lease, kubectl reading it, and the token helper signing with the
// lease's own fake credentials.
//
//	BERTH_TOOLS=berth-tools:dev-... BERTH_TOOLBOX=berth-toolbox:dev-... BERTH_CONTEXT=kind-... go test -tags e2e ./e2e/ -run TestKubeEKS -v
func TestKubeEKS(t *testing.T) {
	tools, toolbox := os.Getenv("BERTH_TOOLS"), os.Getenv("BERTH_TOOLBOX")
	if tools == "" || toolbox == "" {
		t.Skip("set BERTH_TOOLS and BERTH_TOOLBOX to images loaded into the cluster")
	}
	t.Cleanup(setPolicy(t, toolsPolicy(tools, toolbox)))
	t.Setenv("BERTH_IMAGE", "")

	dir := t.TempDir()
	fx := filepath.Join(dir, "fixture.json")
	writeFixture := func(raw string) {
		t.Helper()
		if err := os.WriteFile(fx, []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// "ZmFrZS1jYQ==" is base64 of "fake-ca"; "gone" is not in the fixture (a cluster that is not there), "nope" is denied, "slow" times out
	writeFixture(`{"demo":{"endpoint":"https://demo.example.test","ca":"ZmFrZS1jYQ=="},"second":{"endpoint":"https://second.example.test","ca":"ZmFrZS1jYQ=="},"nope":{"error":"denied"},"slow":{"error":"timeout"}}`)

	cfgFile := filepath.Join(dir, "cfg.yaml")
	setConfig := func(raw string) {
		t.Helper()
		if err := os.WriteFile(cfgFile, []byte(raw), 0o644); err != nil {
			t.Fatal(err)
		}
		must(t, berth(nil, "", "config", cfgFile), "config")
	}
	t.Cleanup(func() { setConfig("") })
	setConfig("kube:\n  eks:\n    - {name: demo, region: us-east-2}\n")

	env := append(fakeAWS(t), "BERTH_EKS_FIXTURE="+fx)
	names := []string{"kb1", "kb2", "kb3", "kb4"}
	t.Cleanup(func() { berth(nil, "", append([]string{"down", "-y"}, names...)...) })

	// --- start: the tools are added with a note, the cluster is looked up, the kubeconfig is in the lease
	r := must(t, berth(env, "", "up", "debian13", "--name", "kb1", "--aws-profile", "fake"), "up with kube.eks")
	contains(t, r.err, "tools: kubectl, eks-auth added (kube.eks in your config needs them)", "tools note")
	contains(t, r.err, "kube: demo ok (https://demo.example.test; context demo)", "cluster line")
	if i, j := strings.Index(r.err, "kube: demo ok"), strings.Index(r.err, "ready in "); i < 0 || j < 0 || i > j {
		t.Errorf("the kubeconfig is made before the ready line:\n%s", r.err)
	}
	ex := func(lease string, script string) result {
		return berth(nil, "", "exec", lease, "sh", "-c", script)
	}
	out := must(t, ex("kb1", "kubectl config get-contexts -o name"), "contexts").out
	if strings.TrimSpace(out) != "demo" {
		t.Errorf("contexts: %q", out)
	}
	view := must(t, ex("kb1", "kubectl config view --minify -o jsonpath='{.clusters[0].cluster.server}|{.users[0].user.exec.command}|{.users[0].user.exec.args}|{.users[0].user.exec.apiVersion}'"), "view").out
	contains(t, view, "https://demo.example.test|/opt/berth-tools/eks-auth/bin/aws-iam-authenticator|[\"token\",\"-i\",\"demo\",\"--region\",\"us-east-2\"]|client.authentication.k8s.io/v1beta1", "kubeconfig")
	st := must(t, ex("kb1", "stat -c '%a' /run/berth/gen/kube-config; ls /run/berth/gen | grep -c 'kube-config.'; echo \"$KUBECONFIG\""), "file mode").out
	contains(t, st, "600\n0\n/run/berth/gen/kube-config", "private file, no temp file left, KUBECONFIG points at it")
	if strings.Contains(must(t, ex("kb1", "cat /run/berth/gen/kube-config"), "cat").out, "k8s-aws-v1") {
		t.Error("a token must never be written into the kubeconfig")
	}

	// --- the helper signs with the lease's own credentials (offline): exactly what kubectl runs, with the env of the exec block
	tok := must(t, ex("kb1", "AWS_PROFILE=default AWS_EC2_METADATA_DISABLED=true aws-iam-authenticator token -i demo --region us-east-2"), "token").out
	contains(t, tok, "ExecCredential", "an ExecCredential")
	contains(t, tok, "k8s-aws-v1.", "an EKS token")
	// and kubectl really calls it: the connection to the fake server fails, but not on the login
	kc := ex("kb1", "kubectl --request-timeout=5s get ns 2>&1")
	if strings.Contains(kc.out+kc.err, "getting credentials") || strings.Contains(kc.out+kc.err, "exec plugin") {
		t.Errorf("kubectl could not log in with the helper:\n%s%s", kc.out, kc.err)
	}

	// --- a cluster that fails never fails the start; the plain sentence is printed; the one that works is there
	setConfig("kube:\n  eks:\n    - {name: demo}\n    - {name: gone, region: eu-west-1}\n    - {name: nope}\n    - {name: slow}\n")
	r = must(t, berth(env, "", "up", "debian13", "--name", "kb2", "--aws-profile", "fake"), "up with failing clusters")
	contains(t, r.err, "kube: demo ok", "the working one")
	contains(t, r.err, "kube: gone: no cluster of that name", "not found")
	contains(t, r.err, "region eu-west-1 (the lease runs as profile fake; the cluster may belong to another account: berth up --aws-profile PROFILE, or berth refresh --aws-profile PROFILE)", "not found, with the way out")
	contains(t, r.err, "kube: nope: this AWS session may not look the cluster up (eks:DescribeCluster is denied for profile fake", "denied")
	contains(t, r.err, "kube: slow: EKS in us-east-2 did not answer within 10s: try again with berth refresh --only kube", "timeout")
	if got := strings.TrimSpace(must(t, ex("kb2", "kubectl config get-contexts -o name"), "contexts of kb2").out); got != "demo" {
		t.Errorf("kb2 contexts: %q", got)
	}

	// --- a cluster added to the config is picked up by refresh; --only kube works; the lease's tools decide
	setConfig("kube:\n  eks:\n    - {name: demo}\n    - {name: second}\n")
	r = must(t, berth(env, "", "refresh", "kb1"), "refresh")
	contains(t, r.err, "kube: second ok (https://second.example.test; context second)", "the new cluster")
	contains(t, r.err, "aws: refreshed profile fake", "the AWS session as before")
	if got := strings.Fields(must(t, ex("kb1", "kubectl config get-contexts -o name"), "contexts after refresh").out); strings.Join(got, ",") != "demo,second" {
		t.Errorf("contexts after refresh: %v", got)
	}
	setConfig("kube:\n  eks:\n    - {name: second}\n")
	r = must(t, berth(env, "", "refresh", "kb1", "--only", "kube"), "refresh --only kube")
	contains(t, r.err, "kube: second ok", "only kube")
	if strings.Contains(r.err, "aws:") || strings.Contains(r.err, "files:") {
		t.Errorf("--only kube touches nothing else:\n%s", r.err)
	}
	if got := strings.TrimSpace(must(t, ex("kb1", "kubectl config get-contexts -o name"), "contexts after --only kube").out); got != "second" {
		t.Errorf("a cluster removed from the config leaves the kubeconfig: %q", got)
	}
	r = berth(env, "", "refresh", "kb1", "--only", "files", "--aws-profile", "fake")
	if r.code == 0 || !strings.Contains(r.err, "--aws-profile") {
		t.Errorf("--aws-profile with --only files must be refused:\n%+v", r)
	}

	// --- --tools none is respected: kube is skipped with a plain note, the lease starts
	r = must(t, berth(env, "", "up", "debian13", "--name", "kb3", "--tools", "none", "--aws-profile", "fake"), "up --tools none")
	contains(t, r.err, "kube: skipped: --tools none", "none")

	// --- no clusters in the config: nothing is said, no tools are added (a kind cluster allows three leases: end two first)
	must(t, berth(nil, "", "down", "kb2", "kb3"), "down kb2 kb3")
	setConfig("")
	r = must(t, berth(env, "", "up", "debian13", "--name", "kb4", "--aws-profile", "fake"), "up without kube.eks")
	if strings.Contains(r.err, "kube:") || strings.Contains(r.err, "eks-auth") {
		t.Errorf("no kube.eks, no kube lines:\n%s", r.err)
	}
	r = berth(env, "", "refresh", "kb4", "--only", "kube")
	if r.code == 0 || !strings.Contains(r.err, "no kube.eks entries") {
		t.Errorf("--only kube without clusters in the config is an error:\n%+v", r)
	}
}
