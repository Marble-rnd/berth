//go:build e2e

package e2e

import (
	"context"
	"os"
	"strings"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/Marble-rnd/berth/internal/kube"
)

// The ready line says how long the start took and the lease's name goes to stdout only when it is captured; a quota that is used up is explained in plain
// words, naming the leases that hold it.
//
//	BERTH_TOOLS=berth-tools:dev-... BERTH_TOOLBOX=berth-toolbox:dev-... BERTH_CONTEXT=kind-... go test -tags e2e ./e2e/ -run TestReadyLineAndQuotaMessage -v
func TestReadyLineAndQuotaMessage(t *testing.T) {
	tools, toolbox := os.Getenv("BERTH_TOOLS"), os.Getenv("BERTH_TOOLBOX")
	if tools == "" || toolbox == "" {
		t.Skip("set BERTH_TOOLS and BERTH_TOOLBOX to images loaded into the cluster")
	}
	t.Cleanup(setPolicy(t, toolsPolicy(tools, toolbox)+"\ndefaults:\n  quota: {pods: 1, cpu: 1, memory: 1Gi}\n"))
	t.Setenv("BERTH_IMAGE", "")

	r := must(t, berth(nil, "", "up", "alpine322", "--name", "rl1", "--tools", "none", "--no-aws"), "up")
	t.Cleanup(func() { berth(nil, "", "down", "rl1") })
	if readyAt(r.err, "rl1") < 0 || !strings.Contains(r.err, "ready in ") {
		t.Errorf("no ready line with the time:\n%s", r.err)
	}
	if strings.Contains(r.err, "ready: berth exec") {
		t.Errorf("the old ready line is gone:\n%s", r.err)
	}
	// the harness captures stdout (a pipe, not a terminal): the name alone is there for a script
	if got := strings.TrimSpace(r.out); got != "rl1" || strings.Count(r.out, "\n") != 1 {
		t.Errorf("stdout of a captured berth up must be the lease name alone, got %q", r.out)
	}

	// one lease is all the quota allows: the second start says so in plain words
	r = berth(fakeAWS(t), "", "up", "alpine322", "--name", "rl2", "--tools", "none", "--aws-profile", "fake")
	if r.code == 0 {
		t.Fatalf("the second lease must be refused:\n%s", r.err)
	}
	// a start that fails before its pod exists must not leave its credentials Secret behind (it holds an AWS session and nothing would collect it)
	kc, err := kube.New(kubeCtx)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"creds-rl2", "env-rl2", "files-rl2"} {
		if _, err := kc.CS.CoreV1().Secrets("berth-"+principal).Get(context.Background(), name, metav1.GetOptions{}); !apierrors.IsNotFound(err) {
			t.Errorf("Secret %s must be gone after a refused start, got err=%v", name, err)
		}
	}
	for _, want := range []string{"your quota allows", "rl1 (small)", "berth down NAME"} {
		contains(t, r.err, want, "quota message")
	}
	for _, bad := range []string{"exceeded quota", "limits.cpu", "berth-limits", "forbidden"} {
		if strings.Contains(r.err, bad) {
			t.Errorf("the API server's words %q must not show:\n%s", bad, r.err)
		}
	}
}
