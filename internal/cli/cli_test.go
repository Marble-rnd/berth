package cli

import (
	"strings"
	"testing"
)

const eks = "arn:aws:eks:us-east-2:752782585369:cluster/marble-workers"

func TestKindIsAlwaysAllowed(t *testing.T) {
	for _, explicit := range []bool{false, true} {
		if err := checkContext("kind-berth", explicit, false); err != nil {
			t.Errorf("kind (explicit=%v): %v", explicit, err)
		}
	}
}

func TestANamedClusterIsAllowed(t *testing.T) {
	if err := checkContext(eks, true, false); err != nil {
		t.Fatalf("a cluster the person named must be allowed: %v", err)
	}
}

func TestTheCurrentContextIsRefusedUnlessConfirmed(t *testing.T) {
	err := checkContext(eks, false, false)
	if err == nil {
		t.Fatal("an implicit, non-kind context must be refused")
	}
	if !strings.Contains(err.Error(), eks) || !strings.Contains(err.Error(), "BERTH_CONTEXT") {
		t.Errorf("the message must name the cluster and how to confirm it: %v", err)
	}
	if err := checkContext(eks, false, true); err != nil {
		t.Errorf("BERTH_ALLOW_REMOTE=1 confirms the current context: %v", err)
	}
}

func TestInClusterHasNoContext(t *testing.T) {
	if err := checkContext("", false, false); err != nil {
		t.Errorf("a pod using its service account has no context and is allowed: %v", err)
	}
}
