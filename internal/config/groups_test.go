package config

import (
	"strings"
	"testing"
)

const groupsPolicy = `
classes:
  human: {}
  agent:
    groups: [ci-bots, bots]
  contractor:
    groups: [contractors]
`

func TestClassFromGroups(t *testing.T) {
	p, err := ParsePolicy([]byte(groupsPolicy))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		groups []string
		want   string
	}{
		{[]string{"system:authenticated"}, ""},
		{[]string{"system:authenticated", "ci-bots"}, "agent"},
		{[]string{"bots"}, "agent"},
		{[]string{"contractors", "everyone"}, "contractor"},
		{nil, ""},
	} {
		got, err := p.ClassFor(tc.groups)
		if err != nil || got != tc.want {
			t.Errorf("ClassFor(%v) = %q, %v; want %q", tc.groups, got, err, tc.want)
		}
	}
}

func TestSeveralMatchingClassesIsAnErrorNotAGuess(t *testing.T) {
	p, _ := ParsePolicy([]byte(groupsPolicy))
	_, err := p.ClassFor([]string{"ci-bots", "contractors"})
	if err == nil || !strings.Contains(err.Error(), "agent, contractor") {
		t.Fatalf("want an error naming both classes, got %v", err)
	}
}

func TestNoPolicyNoClassFromGroups(t *testing.T) {
	var p *Policy
	if c, err := p.ClassFor([]string{"x"}); c != "" || err != nil {
		t.Fatal(c, err)
	}
}

func TestLintGroups(t *testing.T) {
	w := strings.Join(LintPolicy([]byte(`
defaults:
  groups: [x]
classes:
  a: {groups: [g1, shared]}
  b: {groups: [shared]}
  c: {tiers: {tiny: {groups: [y]}}}
`)), "\n")
	for _, want := range []string{"'defaults.groups' only applies to a class", "group 'shared' is listed under classes 'a' and 'b'", "classes.c.tiers.tiny.groups"} {
		if !strings.Contains(w, want) {
			t.Errorf("missing warning %q in:\n%s", want, w)
		}
	}
	if w2 := LintPolicy([]byte(groupsPolicy)); len(w2) != 0 {
		t.Errorf("a clean policy warned: %v", w2)
	}
}

func TestLintPullSecretNames(t *testing.T) {
	if w := LintPolicy([]byte("image_pull_secrets: [berth-pull]\n")); len(w) != 0 {
		t.Errorf("a valid name warned: %v", w)
	}
	if w := LintPolicy([]byte("image_pull_secrets: [Not_Valid]\n")); len(w) != 1 {
		t.Errorf("an invalid name should warn once: %v", w)
	}
}
