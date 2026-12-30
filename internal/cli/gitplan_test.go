package cli

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// a kubeconfig whose current context is a real (non-kind) cluster that nothing listens on: the plan must not try to reach it
func realClusterKubeconfig(t *testing.T) {
	t.Helper()
	cfg := filepath.Join(t.TempDir(), "config")
	body := `apiVersion: v1
kind: Config
current-context: ` + eks + `
clusters:
- name: ` + eks + `
  cluster: {server: "https://127.0.0.1:1"}
contexts:
- name: ` + eks + `
  context: {cluster: ` + eks + `, user: u}
users:
- name: u
  user: {token: not-a-real-token}
`
	if err := os.WriteFile(cfg, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KUBECONFIG", cfg)
	t.Setenv("BERTH_CONTEXT", "")
}

func gitRepo(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	dir := t.TempDir()
	for _, args := range [][]string{{"init", "-q"}, {"-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "--allow-empty", "-m", "first"}} {
		c := exec.Command("git", args...)
		c.Dir = dir
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	return dir
}

func TestGitPlanWorksWhenTheKubeconfigPointsAtAClusterThatWasNotNamed(t *testing.T) {
	realClusterKubeconfig(t)
	repo := gitRepo(t)
	out, err := execute("git", "plan", repo)
	if err != nil {
		t.Fatalf("git plan must not need a cluster: %v\n%s", err, out)
	}
	for _, want := range []string{"cluster config not read (name a cluster with --context to include your settings)", "folder:", "engine:      auto"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "not a kind cluster") {
		t.Errorf("the refusal must not show:\n%s", out)
	}
}

// commands that act on the cluster still refuse, whatever git plan does
func TestOtherCommandsStillRefuseAnUnnamedRealCluster(t *testing.T) {
	realClusterKubeconfig(t)
	out, err := execute("ps")
	if err == nil || !strings.Contains(err.Error(), "not a kind cluster") {
		t.Errorf("berth ps must refuse: %v\n%s", err, out)
	}
}
