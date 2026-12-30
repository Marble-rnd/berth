//go:build e2e

package e2e

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/Marble-rnd/berth/internal/kube"
)

// TestToolsInOverlayMode starts real leases through the client with the toolbox: bare Debian and Alpine images, tools mounted one by one, nvm and uv on by
// default, --tools in all its forms, a class that may not have every tool. It needs BERTH_TOOLS (berth-tools) and BERTH_TOOLBOX (berth-toolbox), both loaded
// into the cluster's nodes (`kind load docker-image`).
//
//	BERTH_TOOLS=berth-tools:dev-... BERTH_TOOLBOX=berth-toolbox:dev-... BERTH_CONTEXT=kind-... go test -tags e2e ./e2e/ -run TestToolsInOverlayMode -v
func TestToolsInOverlayMode(t *testing.T) {
	tools, toolbox := os.Getenv("BERTH_TOOLS"), os.Getenv("BERTH_TOOLBOX")
	if tools == "" || toolbox == "" {
		t.Skip("set BERTH_TOOLS and BERTH_TOOLBOX to images loaded into the cluster")
	}
	const debian, alpine = "public.ecr.aws/docker/library/debian:13", "public.ecr.aws/docker/library/alpine:3.22"
	restore := setPolicy(t, fmt.Sprintf(`
overlay: {image: %s}
toolbox: {image: %s}
tiers:
  small: {cpu: "1", memory: 1Gi}
images:
  debian13:  {image: %s, tier: small, tiers: [small]}
  alpine322: {image: %s, tier: small, tiers: [small]}
classes:
  human: {}
  agent: {tools: {allowed: [git, curl], default: [git]}}
`, tools, toolbox, debian, alpine))
	t.Cleanup(restore)
	t.Setenv("BERTH_IMAGE", "")
	kc, _ := kube.New(kubeCtx)
	annotation := func(who, name string) string {
		p, err := kc.CS.CoreV1().Pods("berth-"+who).Get(context.Background(), name, metav1.GetOptions{})
		if err != nil {
			t.Fatalf("pod %s: %v", name, err)
		}
		return p.Annotations["berth/tools"]
	}

	// the defaults: nvm and uv are on, with git, curl, ssh, rsync, jq, yq, the shells bash and zsh, and the editors micro, nano and vim
	up := must(t, berth(nil, "", "up", "debian13", "--name", "tl1", "--no-aws"), "up debian13 with the default tools")
	t.Cleanup(func() { berth(nil, "", "down", "tl1") })
	contains(t, up.err, "tools: bash, curl, git, htop, jq, micro, nano, nvm, rsync, ssh, uv, vim, yq, zsh", "up says which tools the lease has")
	if got := annotation(principal, "tl1"); got != "bash,curl,git,htop,jq,micro,nano,nvm,rsync,ssh,uv,vim,yq,zsh" {
		t.Errorf("berth/tools = %q", got)
	}
	r := must(t, berth(nil, "", "exec", "tl1", "git", "--version"), "berth exec git")
	contains(t, r.out, "git version 2.", "git from the toolbox, in a Debian that has none")
	contains(t, must(t, berth(nil, "", "exec", "tl1", "sh", "-c", "for c in git curl ssh rsync jq yq nvm uv bash zsh micro nano vim vi htop; do command -v $c; done | wc -l"), "all default tools resolve").out, "15", "every default tool on PATH")
	if r := berth(nil, "", "exec", "tl1", "sh", "-c", "command -v kubectl && command -v gh"); r.code == 0 {
		t.Errorf("tools that were not asked for must not be there: %+v", r)
	}
	// git over https needs a CA bundle, which a bare Debian lacks
	must(t, berth(nil, "", "exec", "tl1", "sh", "-c", "git clone -q --depth 1 https://github.com/Marble-rnd/berth /tmp/r && test -f /tmp/r/go.mod"), "git clone over https")
	// nvm: install through exec, then node and npm are found by later commands
	must(t, berth(nil, "", "exec", "tl1", "nvm", "install", "--lts"), "berth exec LEASE nvm install --lts")
	contains(t, must(t, berth(nil, "", "exec", "tl1", "node", "-v"), "berth exec node -v after nvm install").out, "v", "node -v")
	must(t, berth(nil, "", "exec", "tl1", "npm", "-v"), "npm -v")
	if out := must(t, berth(nil, "", "exec", "-d", "tl1", "sh", "-c", "node -e 'console.log(6*7)'"), "a detached job finds node too").out; strings.TrimSpace(out) == "" {
		t.Errorf("exec -d prints the job id: %q", out)
	}
	must(t, berth(nil, "", "wait", "tl1"), "the job ends")
	contains(t, berth(nil, "", "logs", "tl1").out, "42", "the job ran node from nvm")
	// uv: a Python in the home, a venv, a package
	must(t, berth(nil, "", "exec", "tl1", "sh", "-c", "cd /tmp && uv python install 3.12 -q && uv venv -q --python 3.12 v && uv pip install -q --python v/bin/python six && v/bin/python -c 'import six'"), "uv python, venv, pip")
	// berth cp to a lease with rsync (the tool is there): berth rsync works
	must(t, berth(nil, "", "exec", "tl1", "rsync", "--version"), "rsync")

	// --tools: exact list, none, all, and changes to the defaults; Alpine is musl and takes the same tools
	must(t, berth(nil, "", "up", "alpine322", "--name", "tl2", "--tools", "git,uv", "--no-aws"), "up alpine322 --tools git,uv")
	t.Cleanup(func() { berth(nil, "", "down", "tl2") })
	if got := annotation(principal, "tl2"); got != "git,uv" {
		t.Errorf("--tools git,uv: %q", got)
	}
	contains(t, must(t, berth(nil, "", "exec", "tl2", "git", "--version"), "git on alpine").out, "git version", "git on musl")
	contains(t, must(t, berth(nil, "", "exec", "tl2", "uv", "--version"), "uv on alpine").out, "uv 0", "uv on musl")
	if r := berth(nil, "", "exec", "tl2", "sh", "-c", "command -v curl"); r.code == 0 {
		t.Errorf("--tools git,uv leaves curl out: %+v", r)
	}
	must(t, berth(nil, "", "up", "debian13", "--name", "tl3", "--tools", "none", "--no-aws"), "up --tools none")
	t.Cleanup(func() { berth(nil, "", "down", "tl3") })
	if got := annotation(principal, "tl3"); got != "" {
		t.Errorf("--tools none: %q", got)
	}
	if r := berth(nil, "", "exec", "tl3", "sh", "-c", "ls /opt/berth-tools 2>&1; command -v git"); r.code == 0 {
		t.Errorf("--tools none: no tools, no mounts: %+v", r)
	}
	must(t, berth(nil, "", "down", "tl2", "tl3"), "down")
	must(t, berth(nil, "", "up", "debian13", "--name", "tl4", "--tools", "+kubectl,-nvm,-uv", "--no-aws"), "up --tools +kubectl,-nvm,-uv")
	t.Cleanup(func() { berth(nil, "", "down", "tl4") })
	if got := annotation(principal, "tl4"); got != "bash,curl,git,htop,jq,kubectl,micro,nano,rsync,ssh,vim,yq,zsh" {
		t.Errorf("+kubectl,-nvm,-uv: %q", got)
	}
	contains(t, must(t, berth(nil, "", "exec", "tl4", "kubectl", "version", "--client"), "kubectl").out, "Client Version", "kubectl")
	// nvm brings curl with it
	r2 := must(t, berth(nil, "", "up", "alpine322", "--name", "tl5", "--tools", "nvm", "--no-aws"), "up --tools nvm")
	t.Cleanup(func() { berth(nil, "", "down", "tl5") })
	contains(t, r2.err, "tools: curl added (nvm needs it)", "nvm needs curl")
	if got := annotation(principal, "tl5"); got != "curl,nvm" {
		t.Errorf("--tools nvm: %q", got)
	}
	// Alpine: nvm installs the musl build of Node, and node runs there
	must(t, berth(nil, "", "exec", "tl5", "nvm", "install", "--lts"), "nvm install --lts on alpine")
	contains(t, must(t, berth(nil, "", "exec", "tl5", "node", "-v"), "node -v on alpine").out, "v", "node on musl")

	// refusals before anything is created
	for _, c := range []struct{ args, want string }{
		{"--tools=git,emacs", `unknown tool "emacs"`},
		{"--tools=git,+uv", "mixes a list"},
		{"--tools=", ""}, // empty is the defaults: no error, so this one is skipped below
	} {
		if c.want == "" {
			continue
		}
		if r := berth(nil, "", "up", "debian13", "--name", "bad", c.args, "--no-aws"); r.code == 0 || !strings.Contains(r.err, c.want) {
			t.Errorf("up %s: %+v", c.args, r)
		}
	}
	// tool ls, inspect, info
	tl := must(t, berth(nil, "", "tool", "ls"), "tool ls").out
	for _, w := range []string{"NAME", "VERSION", "RUNS ON", "glibc, musl", "nvm", "on", "kubectl", "no"} {
		contains(t, tl, w, "tool ls")
	}
	contains(t, must(t, berth(nil, "", "tool", "inspect", "nvm"), "tool inspect").out, "Needs:         curl", "tool inspect nvm")
	contains(t, must(t, berth(nil, "", "info"), "info").out, "Tools:       bash, curl, git, htop, jq, micro, nano, nvm, rsync, ssh, uv, vim, yq, zsh by default", "info lists the default tools")

	// a class with fewer tools: an agent gets git by default, may ask for curl, and is refused the rest
	agent := principal + "tagent"
	berthAs(agent, nil, "", "tier", "ls")
	ns, _ := kc.CS.CoreV1().Namespaces().Get(context.Background(), "berth-"+agent, metav1.GetOptions{})
	if ns.Labels == nil {
		ns.Labels = map[string]string{}
	}
	ns.Labels["berth/class"] = "agent"
	if _, err := kc.CS.CoreV1().Namespaces().Update(context.Background(), ns, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if r := berthAs(agent, nil, "", "up", "debian13", "--name", "ta1", "--tools", "git,uv", "--no-aws"); r.code == 0 || !strings.Contains(r.err, "tool uv is not allowed for your class (allowed: curl, git") {
		t.Errorf("an agent asking for uv: %+v", r)
	}
	must(t, berthAs(agent, nil, "", "up", "debian13", "--name", "ta2", "--no-aws"), "the agent's default tools")
	t.Cleanup(func() { berthAs(agent, nil, "", "down", "ta2") })
	if got := annotation(agent, "ta2"); got != "git" {
		t.Errorf("the agent's default tools: %q", got)
	}
	contains(t, berthAs(agent, nil, "", "tool", "ls").out, "yes", "the agent's tool ls")
	contains(t, berthAs(agent, nil, "", "tool", "inspect", "uv").out, "In your lease: not for class agent", "tool inspect for a tool the class may not have")
}
