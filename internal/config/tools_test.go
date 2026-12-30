package config

import (
	"bufio"
	"os"
	"reflect"
	"strings"
	"testing"
)

func TestResolveToolsSpecs(t *testing.T) {
	all := sortedCopy(ToolNames())
	defaults := sortedCopy(DefaultTools)
	cases := []struct {
		spec string
		want []string
	}{
		{"", defaults},
		{"all", all},
		{"none", nil},
		{"git,uv", []string{"git", "uv"}},
		{"uv, git ,uv", []string{"git", "uv"}},
		{"+gh,-nvm", sortedCopy(append(without(defaults, "nvm"), "gh"))},
		{"-nvm", without(defaults, "nvm")},
		{"+kubectl", sortedCopy(append(append([]string(nil), defaults...), "kubectl"))},
	}
	for _, c := range cases {
		got, _, err := ResolveTools(c.spec, defaults, all)
		if err != nil {
			t.Fatalf("%q: %v", c.spec, err)
		}
		if len(got) == 0 && len(c.want) == 0 {
			continue
		}
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("%q: got %v, want %v", c.spec, got, c.want)
		}
	}
}

func without(list []string, drop string) []string {
	var out []string
	for _, x := range list {
		if x != drop {
			out = append(out, x)
		}
	}
	return out
}

func TestResolveToolsRefusals(t *testing.T) {
	all := sortedCopy(ToolNames())
	restricted := []string{"curl", "git"}
	for spec, want := range map[string]string{
		"git,emacs":    `unknown tool "emacs"`,
		"+emacs":       `unknown tool "emacs"`,
		"git,+gh":      "mixes a list",
		",":            "names no tool",
		"aws":          `unknown tool "aws"`,
		"-":            "unknown tool",
		"all-of-them":  "unknown tool",
		"git,,":        "", // empty items are ignored: this is just git
		" git , curl ": "",
	} {
		_, _, err := ResolveTools(spec, DefaultTools, all)
		switch {
		case want == "" && err != nil:
			t.Errorf("%q: unexpected error %v", spec, err)
		case want != "" && (err == nil || !strings.Contains(err.Error(), want)):
			t.Errorf("%q: error %v, want it to contain %q", spec, err, want)
		}
	}
	// a class that may only have git and curl
	if _, _, err := ResolveTools("git,uv", []string{"git"}, restricted); err == nil || !strings.Contains(err.Error(), "tool uv is not allowed for your class (allowed: curl, git") {
		t.Errorf("a tool outside the class's list must be refused with the list: %v", err)
	}
	if _, _, err := ResolveTools("+uv", []string{"git"}, restricted); err == nil || !strings.Contains(err.Error(), "not allowed") {
		t.Errorf("+uv outside the class's list must be refused: %v", err)
	}
	if got, _, err := ResolveTools("all", []string{"git"}, restricted); err != nil || !reflect.DeepEqual(got, []string{"curl", "git"}) {
		t.Errorf("all is what the class may ask for: %v %v", got, err)
	}
	// removing a tool the class may not have is harmless
	if got, _, err := ResolveTools("-uv", []string{"git"}, restricted); err != nil || !reflect.DeepEqual(got, []string{"git"}) {
		t.Errorf("-uv: %v %v", got, err)
	}
}

func TestToolsRequireWhatTheyNeed(t *testing.T) {
	all := sortedCopy(ToolNames())
	got, notes, err := ResolveTools("nvm", DefaultTools, all)
	if err != nil || !reflect.DeepEqual(got, []string{"curl", "nvm"}) || len(notes) != 1 || !strings.Contains(notes[0], "curl added (nvm needs it)") {
		t.Fatalf("nvm brings curl: %v %v %v", got, notes, err)
	}
	if got, notes, err := ResolveTools("nvm,curl", DefaultTools, all); err != nil || len(notes) != 0 || len(got) != 2 {
		t.Fatalf("no note when curl is already there: %v %v %v", got, notes, err)
	}
	// a class that may have nvm but not curl cannot have a working nvm
	if _, _, err := ResolveTools("nvm", nil, []string{"nvm"}); err == nil || !strings.Contains(err.Error(), "needs curl") {
		t.Fatalf("nvm without an allowed curl must be refused: %v", err)
	}
}

func TestToolsPolicyPrecedence(t *testing.T) {
	p, err := ParsePolicy([]byte(`
toolbox: {image: ghcr.io/x/berth-toolbox:1}
defaults:
  tools: {allowed: [git, curl, uv, jq], default: [git, uv]}
classes:
  agents:
    tools: {allowed: [git], default: [git]}
  humans:
    tools: {default: [jq]}
  other: {}
`))
	if err != nil {
		t.Fatal(err)
	}
	if p.ToolboxImage() != "ghcr.io/x/berth-toolbox:1" {
		t.Fatalf("toolbox image %q", p.ToolboxImage())
	}
	check := func(class string, allowed, def []string) {
		t.Helper()
		if got := p.ToolsAllowed(class); !reflect.DeepEqual(got, allowed) {
			t.Errorf("%s allowed: got %v want %v", class, got, allowed)
		}
		if got := p.ToolsDefault(class); !reflect.DeepEqual(got, def) {
			t.Errorf("%s default: got %v want %v", class, got, def)
		}
	}
	check("agents", []string{"git"}, []string{"git"})                          // the class wins
	check("humans", []string{"curl", "git", "jq", "uv"}, []string{"jq"})       // allowed from defaults, default from the class
	check("other", []string{"curl", "git", "jq", "uv"}, []string{"git", "uv"}) // all from defaults
	check("unlisted", []string{"curl", "git", "jq", "uv"}, []string{"git", "uv"})
	var none *Policy
	if got := none.ToolsDefault("x"); !reflect.DeepEqual(got, sortedCopy(DefaultTools)) {
		t.Errorf("no policy: %v", got)
	}
	if none.ToolboxImage() != "" {
		t.Error("no policy has no toolbox")
	}
	// a default the class may not ask for is dropped, not given
	p2, _ := ParsePolicy([]byte(`defaults: {tools: {allowed: [git], default: [git, uv]}}`))
	if got := p2.ToolsDefault("human"); !reflect.DeepEqual(got, []string{"git"}) {
		t.Errorf("default outside allowed: %v", got)
	}
}

func TestLintTools(t *testing.T) {
	has := func(raw, want string) {
		t.Helper()
		for _, w := range LintPolicy([]byte(raw)) {
			if strings.Contains(w, want) {
				return
			}
		}
		t.Errorf("no warning containing %q for:\n%s\ngot: %v", want, raw, LintPolicy([]byte(raw)))
	}
	hasNone := func(raw string) {
		t.Helper()
		for _, w := range LintPolicy([]byte(raw)) {
			t.Errorf("unexpected warning %q for:\n%s", w, raw)
		}
	}
	good := "overlay: {image: o:1}\ntoolbox: {image: t:1}\n"
	hasNone(good + "defaults: {tools: {allowed: [git, uv], default: [git]}}\nclasses: {a: {tools: {default: [uv]}}}\n")
	has("toolbox: {image: t:1}\n", "needs an overlay: section")
	has("overlay: {image: o:1, mode: copy}\ntoolbox: {image: t:1}\n", "overlay.mode must be volume")
	has("overlay: {image: o:1}\ntoolbox: {}\n", "toolbox.image must be")
	has("overlay: {image: o:1}\ntoolbox: {image: t:1, mode: x}\n", "unknown key 'toolbox.mode'")
	has(good+"defaults: {tools: {allowed: [git, emacs]}}\n", "unknown tool 'emacs'")
	has(good+"defaults: {tools: {default: [aws]}}\n", "unknown tool 'aws'")
	has(good+"defaults: {tools: {allowed: [git], default: [git, uv]}}\n", "defaults.tools.default lists 'uv', which is not in defaults.tools.allowed")
	has(good+"defaults: {tools: {alowed: [git]}}\n", "unknown key 'defaults.tools.alowed'")
	has("overlay: {image: o:1}\ndefaults: {tools: {allowed: [git]}}\n", "has no effect without a toolbox: section")
	has(good+"tiers: {x: {cpu: '1', memory: 1Gi}}\ndefaults: {tiers: {x: {tools: {allowed: [git]}}}}\n", "tools are allowed per class (and defaults), not per tier")
}

// The catalogue's versions are the ones the toolbox image is built from: toolbox/versions.env is the source, and this keeps the Go side honest.
func TestToolVersionsMatchTheToolbox(t *testing.T) {
	f, err := os.Open("../../toolbox/versions.env")
	if err != nil {
		t.Skip("toolbox/versions.env not found")
	}
	defer f.Close()
	env := map[string]string{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if k, v, ok := strings.Cut(line, "="); ok {
			env[k] = v
		}
	}
	apk := func(key string) string { // 2.49.1-r0 -> 2.49.1 ; 10.0_p1-r12 -> 10.0p1
		v, _, _ := strings.Cut(env[key], "-r")
		return strings.Replace(v, "_p", "p", 1)
	}
	plain := func(key string) string { return strings.TrimPrefix(env[key], "v") }
	want := map[string]string{
		"git": apk("GIT_APK"), "curl": apk("CURL_APK"), "ssh": apk("OPENSSH_APK"), "rsync": apk("RSYNC_APK"),
		"bash": apk("BASH_APK"), "zsh": apk("ZSH_APK"), "nano": apk("NANO_APK"), "vim": apk("VIM_APK"), "htop": apk("HTOP_APK"), "micro": plain("MICRO_VERSION"),
		"jq": plain("JQ_VERSION"), "yq": plain("YQ_VERSION"), "nvm": plain("NVM_VERSION"), "uv": plain("UV_VERSION"),
		"gh": plain("GH_VERSION"), "kubectl": plain("KUBECTL_VERSION"), "eks-auth": plain("EKSAUTH_VERSION"),
	}
	for _, tool := range Tools {
		if want[tool.Name] == "" {
			t.Errorf("toolbox/versions.env has no version for tool %s", tool.Name)
		} else if tool.Version != want[tool.Name] {
			t.Errorf("tool %s: catalogue says %s, toolbox/versions.env says %s", tool.Name, tool.Version, want[tool.Name])
		}
	}
	for _, n := range DefaultTools {
		if _, ok := Tool(n); !ok {
			t.Errorf("default tool %s is not in the catalogue", n)
		}
	}
}

// The chart validates tool names against its own list (berth.toolNames in _helpers.tpl): it has to be the catalogue.
func TestChartKnowsTheSameTools(t *testing.T) {
	raw, err := os.ReadFile("../../charts/berth/templates/_helpers.tpl")
	if err != nil {
		t.Skip("chart not found")
	}
	s := string(raw)
	i := strings.Index(s, `define "berth.toolNames"`)
	if i < 0 {
		t.Fatal("berth.toolNames is missing from the chart helpers")
	}
	line := s[i:]
	line = line[strings.Index(line, "list "):]
	line = line[:strings.Index(line, "|")]
	var chart []string
	for _, f := range strings.Fields(line)[1:] {
		chart = append(chart, strings.Trim(f, `"`))
	}
	if !reflect.DeepEqual(sortedCopy(chart), sortedCopy(ToolNames())) {
		t.Errorf("the chart's tools %v differ from the client's catalogue %v", sortedCopy(chart), sortedCopy(ToolNames()))
	}
}
