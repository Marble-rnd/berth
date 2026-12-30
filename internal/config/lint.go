package config

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"k8s.io/apimachinery/pkg/util/validation"
	"sigs.k8s.io/yaml"

	"github.com/Marble-rnd/berth/internal/claude"
	"github.com/Marble-rnd/berth/internal/eks"
)

var varName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func asMap(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

func asList(v any) []any {
	l, _ := v.([]any)
	return l
}

func sortedKeys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// unknownKeys warns about keys not in allowed, with a path prefix ("aws" -> "aws.retries").
func unknownKeys(m map[string]any, prefix string, allowed ...string) []string {
	var w []string
	for _, k := range sortedKeys(m) {
		if !contains(allowed, k) {
			path := k
			if prefix != "" {
				path = prefix + "." + k
			}
			w = append(w, fmt.Sprintf("unknown key '%s' (ignored)", path))
		}
	}
	return w
}

func strList(v any) []string {
	var out []string
	for _, x := range asList(v) {
		if s, ok := x.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func checkNames(w *[]string, list []string, valid []string, what string) {
	for _, x := range list {
		if !contains(valid, x) {
			*w = append(*w, fmt.Sprintf("unknown %s '%s' (%ss: %s)", what, x, what, strings.Join(valid, ", ")))
		}
	}
}

// checkTierNames is for a person's own config, which cannot see the policy: it checks the spelling only. Whether the tier exists is the policy's
// business, and `berth up` says so.
func checkTierNames(w *[]string, list []string) {
	for _, x := range list {
		if !TierName.MatchString(x) {
			*w = append(*w, fmt.Sprintf("tier '%s' must be lower case letters, digits and '-'", x))
		}
	}
}

var reservedEnv = regexp.MustCompile(`^(PATH|HOME|USER|LOGNAME|DOCKER_HOST|KUBECONFIG|XDG_RUNTIME_DIR|BERTH_.*|AWS_.*)$`)

// LintDelegation returns warnings only: the config is stored either way.
func LintDelegation(raw []byte) []string {
	var top map[string]any
	if err := yaml.Unmarshal(raw, &top); err != nil {
		return []string{"not valid YAML: " + err.Error()}
	}
	var w []string
	w = append(w, unknownKeys(top, "", "aws", "kube", "env", "lease", "files", "sync", "init", "claude", "shell", "clipboard")...)
	if sh := top["shell"]; sh != nil { // "shell:" with no value is the default, not a mistake
		if name, isStr := sh.(string); !isStr || (name != "" && !ValidShell(name)) {
			w = append(w, fmt.Sprintf("shell '%v' is not one of %s (a name, not a path); the lease falls back to its default shell", sh, strings.Join(Shells, ", ")))
		}
	}
	if cb := top["clipboard"]; cb != nil {
		// an unquoted off is the boolean false in YAML 1.1 and means off; true means auto
		v, isStr := cb.(string)
		if _, isBool := cb.(bool); !isBool && (!isStr || v == "" || !slices.Contains(Clipboards, strings.ToLower(v))) {
			w = append(w, fmt.Sprintf("clipboard '%v' is not one of %s; auto is used", cb, strings.Join(Clipboards, ", ")))
		}
	}
	w = append(w, unknownKeys(asMap(top["lease"]), "lease", "grace", "idle", "ttl")...)

	aws := asMap(top["aws"])
	for _, k := range sortedKeys(aws) {
		switch k {
		case "source", "region", "tiers":
		case "profile":
			w = append(w, "aws.profile is ignored: choose it per lease with berth up --aws-profile NAME or AWS_PROFILE")
		default:
			w = append(w, fmt.Sprintf("unknown key 'aws.%s' (ignored)", k))
		}
	}
	if s, _ := aws["source"].(string); s != "" && s != "none" {
		w = append(w, fmt.Sprintf("aws.source '%s' has no effect: omit it, or use 'none' to turn AWS delivery off", s))
	}
	checkTierNames(&w, strList(aws["tiers"]))

	kube := asMap(top["kube"])
	w = append(w, unknownKeys(kube, "kube", "eks")...)
	eksSeen := map[string]bool{}
	for _, e := range asList(kube["eks"]) {
		m := asMap(e)
		w = append(w, unknownKeys(m, "kube.eks", "name", "region")...)
		name, _ := m["name"].(string)
		switch {
		case m["name"] == nil || name == "":
			w = append(w, "a kube.eks entry has no name (ignored)")
		case !eks.ValidName(name):
			w = append(w, fmt.Sprintf("kube.eks: '%s' is not an EKS cluster name (letters, digits, hyphens and underscores; ignored)", name))
		case eksSeen[name]:
			w = append(w, fmt.Sprintf("kube.eks: '%s' is listed twice (the first entry is used)", name))
		}
		if name != "" {
			eksSeen[name] = true
		}
		if r, _ := m["region"].(string); r != "" && !eks.ValidRegion(r) {
			w = append(w, fmt.Sprintf("kube.eks: %s: '%s' is not an AWS region name like us-east-2 (the entry is ignored)", name, r))
		}
	}

	for _, e := range asList(top["env"]) {
		m := asMap(e)
		w = append(w, unknownKeys(m, "env", "name", "modes", "tiers", "from")...)
		name, _ := m["name"].(string)
		if name == "" {
			w = append(w, "an env entry has no name (ignored)")
		} else {
			if !varName.MatchString(name) {
				w = append(w, fmt.Sprintf("env name '%s' is not a valid variable name", name))
			}
			if reservedEnv.MatchString(name) {
				w = append(w, fmt.Sprintf("env name '%s' is managed by berth and would clash", name))
			}
		}
		checkTierNames(&w, strList(m["tiers"]))
		checkNames(&w, strList(m["modes"]), Modes, "mode")
		if f, _ := m["from"].(string); f != "" && f != "auto" && f != "shell" && f != "secret" {
			w = append(w, fmt.Sprintf("unknown from '%s' (auto, shell, secret)", f))
		}
	}

	for _, e := range asList(top["files"]) {
		m := asMap(e)
		w = append(w, unknownKeys(m, "files", "src", "name", "env", "link", "modes", "tiers")...)
		src, _ := m["src"].(string)
		if src == "" {
			w = append(w, "a files entry has no src (ignored)")
		}
		for _, bad := range []string{"/.aws", "/.kube"} {
			if strings.HasPrefix(src, "~"+bad) || strings.Contains(src, bad+"/") {
				w = append(w, fmt.Sprintf("files: %s: AWS and kube access is delivered by berth itself (see berth info, kube.eks)", src))
			}
		}
		if strings.HasPrefix(src, "~/.ssh") || strings.Contains(src, "/.ssh/") {
			w = append(w, fmt.Sprintf("files: %s: private keys in a lease are risky; prefer ssh-agent forwarding or deploy keys", src))
		}
		if link, _ := m["link"].(string); link != "" && !strings.HasPrefix(link, "~/") && !strings.HasPrefix(link, "/home/runner/") {
			w = append(w, fmt.Sprintf("files link '%s' must be under ~/ (skipped)", link))
		}
		if ev, _ := m["env"].(string); ev != "" && !varName.MatchString(ev) {
			w = append(w, fmt.Sprintf("files env name '%s' is not a valid variable name", ev))
		}
		checkTierNames(&w, strList(m["tiers"]))
		checkNames(&w, strList(m["modes"]), Modes, "mode")
		if src != "" {
			if st, err := os.Stat(expandTilde(src)); err == nil && st.IsDir() {
				w = append(w, fmt.Sprintf("files: %s is a directory; use sync: for folders (files: are single small files)", src))
			}
		}
	}

	for i, e := range asList(top["sync"]) {
		m := asMap(e)
		w = append(w, unknownKeys(m, "sync", "src", "dst", "exclude", "max", "delete", "gitignore", "modes", "tiers")...)
		src, _ := m["src"].(string)
		if src == "" {
			w = append(w, fmt.Sprintf("sync entry %d has no src (ignored)", i+1))
		} else {
			if why := SensitiveSyncSource(src); why != "" {
				w = append(w, fmt.Sprintf("sync: %s: %s", src, why))
			}
			if _, err := os.Stat(expandTilde(src)); err != nil {
				w = append(w, fmt.Sprintf("sync: %s does not exist on this machine (skipped until it does)", src))
			}
		}
		dst, _ := m["dst"].(string)
		if _, err := SyncDst(dst); err != nil {
			w = append(w, fmt.Sprintf("sync entry %d: %s (the entry is skipped)", i+1, err))
		}
		if mx, ok := m["max"]; ok && mx != nil {
			if _, err := ParseSize(fmt.Sprint(mx)); err != nil {
				w = append(w, fmt.Sprintf("sync %s: max: %s (the default %s applies)", src, err, FormatSize(DefaultSyncMax)))
			}
		}
		checkTierNames(&w, strList(m["tiers"]))
		checkNames(&w, strList(m["modes"]), Modes, "mode")
	}

	for i, e := range asList(top["init"]) {
		m := asMap(e)
		w = append(w, unknownKeys(m, "init", "name", "run", "script", "creates", "required", "timeout", "modes", "tiers")...)
		run, _ := m["run"].(string)
		script, _ := m["script"].(string)
		label := fmt.Sprintf("init entry %d", i+1)
		if n, _ := m["name"].(string); n != "" {
			label = fmt.Sprintf("init %s", n)
		}
		switch {
		case strings.TrimSpace(run) == "" && strings.TrimSpace(script) == "":
			w = append(w, fmt.Sprintf("%s has neither run: nor script: (the step is skipped)", label))
		case strings.TrimSpace(run) != "" && strings.TrimSpace(script) != "":
			w = append(w, fmt.Sprintf("%s has both run: and script: (use one; the step is skipped)", label))
		}
		if script != "" {
			if st, err := os.Stat(expandTilde(script)); err != nil {
				w = append(w, fmt.Sprintf("%s: script %s does not exist on this machine (the step is skipped until it does)", label, script))
			} else if st.IsDir() || st.Size() > 256*1024 {
				w = append(w, fmt.Sprintf("%s: script %s must be a file of at most 256 KiB (the step is skipped)", label, script))
			}
		}
		if v, present := m["creates"]; present {
			if c, _ := v.(string); strings.TrimSpace(c) == "" {
				w = append(w, fmt.Sprintf("%s: creates: is empty (it would never skip the step); name a path in the lease, like ~/.local/bin/claude", label))
			}
		}
		if t, ok := m["timeout"]; ok && t != nil {
			if _, err := ParseInitTimeout(fmt.Sprint(t)); err != nil {
				w = append(w, fmt.Sprintf("%s: %s (the default %s applies)", label, err, DefaultInitTimeout))
			}
		}
		if r, ok := m["required"]; ok {
			if _, isBool := r.(bool); !isBool {
				w = append(w, fmt.Sprintf("%s: required must be true or false", label))
			}
		}
		checkTierNames(&w, strList(m["tiers"]))
		checkNames(&w, strList(m["modes"]), Modes, "mode")
	}
	w = append(w, lintClaude(asMap(top["claude"]))...)
	return w
}

func lintClaude(m map[string]any) []string {
	if m == nil {
		return nil
	}
	w := unknownKeys(m, "claude", "credentials", "config", "max", "sessions", "sessions_max", "version", "code", "git_depth", "code_paths")
	if v, ok := m["credentials"]; ok && v != nil {
		if _, isBool := v.(bool); !isBool {
			w = append(w, "claude: credentials must be true or false")
		}
	}
	for _, n := range strList(m["config"]) {
		if why := claude.CheckConfigName(n); why != "" {
			w = append(w, fmt.Sprintf("claude: config: %q %s (left out)", n, why))
		}
	}
	if mx, ok := m["max"]; ok && mx != nil {
		if _, err := ParseSize(fmt.Sprint(mx)); err != nil {
			w = append(w, fmt.Sprintf("claude: max: %s (the default %s applies)", err, FormatSize(DefaultClaudeMax)))
		}
	}
	if v, ok := m["sessions"]; ok && v != nil {
		if _, err := SessionsSpec(fmt.Sprint(v)); err != nil {
			w = append(w, fmt.Sprintf("claude: %s (recent is used)", err))
		}
	}
	if mx, ok := m["sessions_max"]; ok && mx != nil {
		if _, err := ParseSize(fmt.Sprint(mx)); err != nil {
			w = append(w, fmt.Sprintf("claude: sessions_max: %s (the default %s applies)", err, FormatSize(DefaultSessionsMax)))
		}
	}
	if v, ok := m["code"]; ok && v != nil {
		if _, err := CodeEngine(fmt.Sprint(v)); err != nil {
			w = append(w, fmt.Sprintf("claude: %s (auto is used)", err))
		}
	}
	for _, cp := range strList(m["code_paths"]) {
		if why := CheckCodePath(cp); why != "" {
			w = append(w, fmt.Sprintf("claude: code_paths: %q %s (left out)", cp, why))
		}
	}
	if v, ok := m["git_depth"]; ok && v != nil {
		if n, isNum := asNumber(v); !isNum || n < 1 || n != float64(int(n)) {
			w = append(w, "claude: git_depth must be a whole number of commits, 1 or more (leave it out for the full history)")
		}
	}
	if v, ok := m["version"]; ok && v != nil {
		if s := fmt.Sprint(v); s != "auto" && !ValidClaudeVersion(s) {
			w = append(w, fmt.Sprintf("claude: version %q is not auto, latest, stable or like 2.1.358 (auto is used)", s))
		}
	}
	return w
}

func expandTilde(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") {
		if h, err := os.UserHomeDir(); err == nil {
			return filepath.Join(h, strings.TrimPrefix(p, "~"))
		}
	}
	return p
}

// LintPolicy returns warnings only.
func LintPolicy(raw []byte) []string {
	var top map[string]any
	if err := yaml.Unmarshal(raw, &top); err != nil {
		return []string{"not valid YAML: " + err.Error()}
	}
	var w []string
	w = append(w, unknownKeys(top, "", "defaults", "classes", "image_pull_secrets", "tun_path", "tiers", "images", "overlay", "toolbox")...)
	if ov, ok := top["overlay"]; ok {
		om := asMap(ov)
		w = append(w, unknownKeys(om, "overlay", "image", "mode")...)
		if s, _ := om["image"].(string); s == "" {
			w = append(w, "overlay.image must be the berth-tools image reference when overlay is set")
		}
		if m, ok := om["mode"].(string); ok && m != OverlayVolume && m != OverlayCopy {
			w = append(w, fmt.Sprintf("overlay.mode %q must be volume or copy", m))
		}
	}
	if tb, ok := top["toolbox"]; ok {
		tm := asMap(tb)
		w = append(w, unknownKeys(tm, "toolbox", "image")...)
		if s, _ := tm["image"].(string); s == "" {
			w = append(w, "toolbox.image must be the berth-toolbox image reference when toolbox is set")
		}
		om := asMap(top["overlay"])
		switch {
		case top["overlay"] == nil:
			w = append(w, "toolbox: tools are mounted into an overlay lease: the policy needs an overlay: section")
		case om["mode"] == OverlayCopy:
			w = append(w, "toolbox: tools are image volumes: overlay.mode must be volume, not copy")
		}
	}
	known := BuiltinTierNames()
	if tm := asMap(top["tiers"]); len(tm) > 0 {
		w = append(w, lintTiers(tm)...)
		known = sortedKeys(tm)
	}
	if im := asMap(top["images"]); len(im) > 0 {
		w = append(w, lintImages(im, known)...)
		if len(asMap(top["tiers"])) == 0 {
			w = append(w, "images: needs a tiers: section of its own: a policy with images defines its tiers (size and placement)")
		}
	}
	imageNames := sortedKeys(asMap(top["images"]))
	if tp, ok := top["tun_path"]; ok {
		if s, _ := tp.(string); !strings.HasPrefix(s, "/") {
			w = append(w, "tun_path must be an absolute path on the node")
		}
	}
	for _, v := range asList(top["image_pull_secrets"]) {
		n, _ := v.(string)
		if errs := validation.IsDNS1123Subdomain(n); len(errs) > 0 {
			w = append(w, fmt.Sprintf("image_pull_secrets: %q is not a valid Secret name: %s", n, errs[0]))
		}
	}
	var scope func(m map[string]any, path string)
	scope = func(m map[string]any, path string) {
		for _, k := range sortedKeys(m) {
			switch k {
			case "grace", "idle", "ttl", "max_grace", "max_idle", "max_ttl":
				switch v := m[k].(type) {
				case string:
					if _, err := ParseSeconds(v); err != nil {
						w = append(w, fmt.Sprintf("%s.%s '%s' is not a duration (use 30, 30s, 5m, 8h)", path, k, v))
					}
				case float64:
				default:
					w = append(w, fmt.Sprintf("%s.%s is not a duration", path, k))
				}
			case "sudo":
				if s, _ := m[k].(string); s != "allow" && s != "deny" {
					w = append(w, fmt.Sprintf("%s.sudo must be allow or deny", path))
				}
				if strings.Contains(path, ".tiers.") {
					w = append(w, fmt.Sprintf("%s.sudo: sudo is per class (and defaults), not per tier", path))
				}
			case "image":
				w = append(w, fmt.Sprintf("%s.image was removed: define the image under images: (images.NAME.image) and name it with `berth up NAME`", path))
			case "tools":
				if strings.Contains(path, ".tiers.") {
					w = append(w, fmt.Sprintf("%s.tools: tools are allowed per class (and defaults), not per tier", path))
				} else {
					w = append(w, lintToolSet(asMap(m[k]), path+".tools")...)
					if top["toolbox"] == nil {
						w = append(w, fmt.Sprintf("%s.tools has no effect without a toolbox: section", path))
					}
				}
			case "allowed_images":
				if strings.Contains(path, ".tiers.") {
					w = append(w, fmt.Sprintf("%s.allowed_images: images are allowed per class (and defaults), not per tier", path))
				}
				checkNames(&w, strList(m[k]), imageNames, "image")
			case "allowed_tiers":
				checkNames(&w, strList(m[k]), known, "tier")
			case "groups":
				if !strings.HasPrefix(path, "classes.") || strings.Count(path, ".") != 1 {
					w = append(w, fmt.Sprintf("'%s.groups' only applies to a class (classes.NAME.groups)", path))
				}
			case "quota":
				w = append(w, unknownKeys(asMap(m[k]), path+".quota", "pods", "cpu", "memory", "storage")...)
			case "tiers":
				tm := asMap(m[k])
				for _, t := range sortedKeys(tm) {
					if !contains(known, t) {
						w = append(w, fmt.Sprintf("unknown tier '%s' under %s (tiers: %s)", t, path, strings.Join(known, ", ")))
					}
					scope(asMap(tm[t]), fmt.Sprintf("%s.tiers.%s", path, t))
				}
			default:
				w = append(w, fmt.Sprintf("unknown key '%s.%s' (ignored)", path, k))
			}
		}
	}
	scope(asMap(top["defaults"]), "defaults")
	classes := asMap(top["classes"])
	owner := map[string]string{}
	for _, c := range sortedKeys(classes) {
		scope(asMap(classes[c]), "classes."+c)
		for _, g := range strList(asMap(classes[c])["groups"]) {
			if o, dup := owner[g]; dup && o != c {
				w = append(w, fmt.Sprintf("group '%s' is listed under classes '%s' and '%s': members would get an error, not a class", g, o, c))
			}
			owner[g] = c
		}
	}
	return w
}

// asNumber reads a YAML/JSON number as a float.
func asNumber(v any) (float64, bool) {
	switch n := v.(type) {
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case float64:
		return n, true
	}
	return 0, false
}
