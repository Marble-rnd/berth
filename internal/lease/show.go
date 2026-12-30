package lease

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/Marble-rnd/berth/internal/awscred"
	"github.com/Marble-rnd/berth/internal/config"
)

// ShortImage trims an image reference for a table: the public mirrors of Docker's official images lose their registry prefix, and a digest is cut to
// its first seven hex digits.
func ShortImage(ref string) string {
	for _, prefix := range []string{"public.ecr.aws/docker/library/", "docker.io/library/", "index.docker.io/library/"} {
		ref = strings.TrimPrefix(ref, prefix)
	}
	if i := strings.Index(ref, "@sha256:"); i >= 0 && len(ref) > i+8+7 {
		ref = ref[:i+8+7] + "…"
	}
	return ref
}

// platformOf is a tier's platform for a person: the architecture it runs on, or "any".
func platformOf(def config.TierDef) string {
	if p := def.Platform(); p != "" {
		return p
	}
	return "any"
}

// platformsOf lists the platforms of the given tiers, each once, in order.
func platformsOf(p *config.Policy, tiers []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, t := range tiers {
		def, _ := p.Tier(t)
		if pl := platformOf(def); !seen[pl] {
			seen[pl] = true
			out = append(out, pl)
		}
	}
	return out
}

func (m *Manager) table(w io.Writer) *tabwriter.Writer {
	return tabwriter.NewWriter(w, 0, 4, 3, ' ', 0)
}

// tiersFor are the tiers of an image that a class may use.
func tiersFor(p *config.Policy, class string, tiers []string) []string {
	var out []string
	for _, t := range tiers {
		if p.AllowedTier(class, t) {
			out = append(out, t)
		}
	}
	return out
}

// imageBlock says why a class cannot start an image, or "" when it can.
func imageBlock(p *config.Policy, class, name string) string {
	def, _ := p.Image(name)
	switch {
	case !p.AllowedImage(class, name):
		return fmt.Sprintf("not for class %s", class)
	case len(tiersFor(p, class, def.Tiers)) == 0:
		return fmt.Sprintf("no tier of it is allowed for class %s", class)
	}
	return ""
}

// ImageList prints the images you may start (berth image ls). all adds the others, with the reason. wide shows the whole image reference.
func (m *Manager) ImageList(ctx context.Context, all, wide bool) error {
	pr, err := m.Setup(ctx)
	if err != nil {
		return err
	}
	p := pr.Policy
	if !p.HasImages() {
		fmt.Fprintln(m.Out, "The policy names no images: a lease takes its image from BERTH_IMAGE (local clusters only).")
		return nil
	}
	tw := m.table(m.Out)
	head := "NAME\tDEFAULT TIER\tTIERS\tPLATFORMS\t"
	if all {
		head += "ALLOWED\t"
	}
	fmt.Fprintln(tw, head+"IMAGE")
	shown := 0
	for _, n := range p.ImageNames() {
		block := imageBlock(p, pr.Class, n)
		if block != "" && !all {
			continue
		}
		def, _ := p.Image(n)
		tiers := def.Tiers
		if !all {
			tiers = tiersFor(p, pr.Class, tiers)
		}
		ref := def.Image
		if !wide {
			ref = ShortImage(ref)
		}
		row := fmt.Sprintf("%s\t%s\t%s\t%s\t", n, def.Tier, strings.Join(tiers, ","), strings.Join(platformsOf(p, tiers), ","))
		if all {
			if block == "" {
				row += "yes\t"
			} else {
				row += "no (" + block + ")\t"
			}
		}
		fmt.Fprintln(tw, row+ref)
		shown++
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	if shown == 0 {
		m.logf("no image is allowed for your class (%s); berth image ls --all lists them all", pr.Class)
	}
	return nil
}

// ImageInspect prints everything about one image.
func (m *Manager) ImageInspect(ctx context.Context, name string) error {
	pr, err := m.Setup(ctx)
	if err != nil {
		return err
	}
	p := pr.Policy
	def, ok := p.Image(name)
	if !ok {
		return fmt.Errorf("unknown image %s (images: %s)", name, strings.Join(p.ImageNames(), ", "))
	}
	fmt.Fprintf(m.Out, "Name:          %s\nImage:         %s\nDefault tier:  %s\n", name, def.Image, def.Tier)
	if block := imageBlock(p, pr.Class, name); block == "" {
		fmt.Fprintf(m.Out, "You may start: yes (class %s)\n", pr.Class)
	} else {
		fmt.Fprintf(m.Out, "You may start: no (%s)\n", block)
	}
	fmt.Fprintln(m.Out, "Tiers it is vetted for:")
	tw := m.table(m.Out)
	fmt.Fprintln(tw, "  NAME\tPLATFORM\tCPU\tMEMORY\tYOU MAY USE")
	for _, t := range def.Tiers {
		td, _ := p.Tier(t)
		use := "yes"
		if !p.AllowedTier(pr.Class, t) {
			use = "no"
		}
		fmt.Fprintf(tw, "  %s\t%s\t%s\t%s\t%s\n", t, platformOf(td), td.CPU, td.Memory, use)
	}
	return tw.Flush()
}

// ToolList prints the tools of the toolbox (berth tool ls): what is in it, whether a lease gets it by default, and whether your class may ask for it.
func (m *Manager) ToolList(ctx context.Context) error {
	pr, err := m.Setup(ctx)
	if err != nil {
		return err
	}
	p := pr.Policy
	if p.ToolboxImage() == "" {
		fmt.Fprintln(m.Out, "This cluster has no tools: its policy has no toolbox: section. A lease has what its image has.")
		return nil
	}
	allowed, def := p.ToolsAllowed(pr.Class), p.ToolsDefault(pr.Class)
	tw := m.table(m.Out)
	fmt.Fprintln(tw, "NAME\tVERSION\tRUNS ON\tDEFAULT\tYOU MAY ASK\tWHAT")
	for _, t := range config.Tools {
		d, a := "no", "no"
		if contains(def, t.Name) {
			d = "on"
		}
		if contains(allowed, t.Name) {
			a = "yes"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", t.Name, t.Version, config.ToolsLibc, d, a, t.Description)
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	fmt.Fprintln(m.Out, "\nberth up IMAGE --tools SPEC:  all | none | a,b,c (exactly these) | +x,-y (the defaults, changed).   Toolbox: "+ShortImage(p.ToolboxImage()))
	return nil
}

// ToolInspect prints everything about one tool.
func (m *Manager) ToolInspect(ctx context.Context, name string) error {
	pr, err := m.Setup(ctx)
	if err != nil {
		return err
	}
	p := pr.Policy
	t, ok := config.Tool(name)
	if !ok {
		return fmt.Errorf("unknown tool %s (tools: %s)", name, strings.Join(config.ToolNames(), ", "))
	}
	fmt.Fprintf(m.Out, "Name:          %s\nVersion:       %s\nWhat:          %s\nRuns on:       %s images (any distribution)\nMounted at:    %s/%s (read-only)\n",
		t.Name, t.Version, t.Description, config.ToolsLibc, ToolsRoot, t.Name)
	if len(t.Requires) > 0 {
		fmt.Fprintf(m.Out, "Needs:         %s (added with it)\n", strings.Join(t.Requires, ", "))
	}
	if p.ToolboxImage() == "" {
		fmt.Fprintln(m.Out, "On this cluster: no (the policy has no toolbox: section)")
		return nil
	}
	state := "off unless you ask (--tools +" + name + ")"
	if contains(p.ToolsDefault(pr.Class), name) {
		state = "on (--tools -" + name + " leaves it out)"
	}
	if !contains(p.ToolsAllowed(pr.Class), name) {
		state = "not for class " + pr.Class
	}
	fmt.Fprintf(m.Out, "In your lease: %s\n", state)
	return nil
}

// placement describes where a tier's pods may run, for berth tier ls --wide and inspect.
func placement(def config.TierDef) string {
	var parts []string
	for _, k := range sortedKeys(def.NodeSelector) {
		parts = append(parts, k+"="+def.NodeSelector[k])
	}
	for _, t := range def.Tolerations {
		s := "tolerates " + t.Key
		if t.Value != "" {
			s += "=" + t.Value
		}
		if t.Effect != "" {
			s += ":" + t.Effect
		}
		parts = append(parts, s)
	}
	if len(parts) == 0 {
		return "any node"
	}
	return strings.Join(parts, ", ")
}

func sortedKeys(m map[string]string) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j] < out[j-1]; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}

// TierList prints the tiers you may use (berth tier ls). all adds the others.
func (m *Manager) TierList(ctx context.Context, all, wide bool) error {
	pr, err := m.Setup(ctx)
	if err != nil {
		return err
	}
	p := pr.Policy
	tw := m.table(m.Out)
	head := "NAME\tPLATFORM\tCPU\tMEMORY"
	if all {
		head += "\tALLOWED"
	}
	if wide {
		head += "\tPLACEMENT"
	}
	fmt.Fprintln(tw, head)
	for _, t := range p.TierNames() {
		ok := p.AllowedTier(pr.Class, t)
		if !ok && !all {
			continue
		}
		def, _ := p.Tier(t)
		row := fmt.Sprintf("%s\t%s\t%s\t%s", t, platformOf(def), def.CPU, def.Memory)
		if all {
			if ok {
				row += "\tyes"
			} else {
				row += "\tno (not for class " + pr.Class + ")"
			}
		}
		if wide {
			row += "\t" + placement(def)
		}
		fmt.Fprintln(tw, row)
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	fmt.Fprintln(m.Out, "\nCPU and MEMORY are per lease: a lease cannot use more.")
	return nil
}

// TierInspect prints everything about one tier.
func (m *Manager) TierInspect(ctx context.Context, name string) error {
	pr, err := m.Setup(ctx)
	if err != nil {
		return err
	}
	p := pr.Policy
	def, ok := p.Tier(name)
	if !ok {
		return fmt.Errorf("unknown tier %s (tiers: %s)", name, strings.Join(p.TierNames(), ", "))
	}
	fmt.Fprintf(m.Out, "Name:          %s\nPlatform:      %s\nCPU:           %s per lease\nMemory:        %s per lease\nPlacement:     %s\n",
		name, platformOf(def), def.CPU, def.Memory, placement(def))
	if p.AllowedTier(pr.Class, name) {
		fmt.Fprintf(m.Out, "You may use:   yes (class %s)\n", pr.Class)
	} else {
		fmt.Fprintf(m.Out, "You may use:   no (not for class %s)\n", pr.Class)
	}
	var images []string
	for _, n := range p.ImageNames() {
		if d, _ := p.Image(n); contains(d.Tiers, name) {
			images = append(images, n)
		}
	}
	if len(images) > 0 {
		fmt.Fprintf(m.Out, "Images vetted on it: %s\n", strings.Join(images, ", "))
	}
	return nil
}

func contains(list []string, v string) bool {
	for _, s := range list {
		if s == v {
			return true
		}
	}
	return false
}

// Info prints what applies to you: who and what class you are, whether sudo is allowed, how a lease ends, which credentials a lease would get (no
// values), and where the policy comes from.
func (m *Manager) Info(ctx context.Context, profile string, allowStatic bool) error {
	pr, err := m.Setup(ctx)
	if err != nil {
		return err
	}
	d, _, err := m.Delegation(ctx)
	if err != nil {
		return err
	}
	p := pr.Policy
	src := "none: built-in defaults"
	if p != nil {
		src = PolicyNamespace + "/" + PolicyName
	}
	fmt.Fprintf(m.Out, "You:         %s, class %s (namespace %s)\n", m.Who, pr.Class, m.NS)
	if p.OverlayImage() != "" {
		sudo := "not allowed"
		if p.SudoAllowed(pr.Class) {
			sudo = "allowed (berth up --sudo)"
		}
		fmt.Fprintf(m.Out, "Sudo:        %s\n", sudo)
		fmt.Fprintf(m.Out, "Overlay:     %s (%s)\n", ShortImage(p.OverlayImage()), p.OverlayMode())
	} else {
		fmt.Fprintln(m.Out, "Sudo:        not available (the policy has no overlay)")
	}
	if p.ToolboxImage() != "" {
		allowed := "all of them"
		if a := p.ToolsAllowed(pr.Class); len(a) < len(config.Tools) {
			allowed = strings.Join(a, ", ")
		}
		fmt.Fprintf(m.Out, "Tools:       %s by default (berth up --tools to change); you may ask for %s: berth tool ls\n", strings.Join(p.ToolsDefault(pr.Class), ", "), allowed)
	}
	if p.OverlayImage() != "" {
		fmt.Fprintf(m.Out, "Shell:       %s\n", m.shellLine(p, pr.Class, d))
	}
	fmt.Fprintf(m.Out, "Clipboard:   %s\n", m.clipboardLine(d))
	fmt.Fprintf(m.Out, "Claude:      %s\n", claudeLine(d))
	for i, e := range d.Sync {
		label := ""
		if i == 0 {
			label = "Sync:"
		}
		dst, derr := config.SyncDst(e.Dst)
		limit, merr := e.MaxBytes()
		switch {
		case derr != nil:
			fmt.Fprintf(m.Out, "%-12s %s: %v (skipped)\n", label, e.Src, derr)
		case merr != nil:
			fmt.Fprintf(m.Out, "%-12s %s -> %s (max: %v; the default %s applies)\n", label, e.Src, strings.TrimPrefix(dst, "~/"), merr, config.FormatSize(config.DefaultSyncMax))
		default:
			fmt.Fprintf(m.Out, "%-12s %s -> %s, up to %s, copied when a lease starts and by berth sync\n", label, e.Src, strings.TrimPrefix(dst, "~/"), config.FormatSize(limit))
		}
	}
	if line := initLine(d); line != "" {
		fmt.Fprintf(m.Out, "Init:        %s\n", line)
	}
	fmt.Fprintf(m.Out, "Policy:      %s\n", src)
	a, err := m.ask(d)
	if err != nil {
		return err
	}
	l, _, err := p.Resolve(pr.Class, p.DefaultTier(), a)
	if err != nil {
		return err
	}
	fmt.Fprintf(m.Out, "A lease ends %s after your last shell closes, %s after it starts if you never open one, and %s at the latest (you can ask for up to %s).\n",
		config.FormatSeconds(l.Grace), config.FormatSeconds(l.Idle), config.FormatSeconds(l.TTL), config.FormatSeconds(l.MaxTTL))
	res, err := awscred.Resolve(ctx, awscred.Options{FlagProfile: profile, AllowStatic: allowStatic, Getenv: m.Getenv, Say: func(s string) { m.logf("aws: %s", s) }})
	if err != nil {
		m.logf("aws: %s", err)
		fmt.Fprintln(m.Out, "Credentials: a lease would get no AWS credentials")
		m.printKubeInfo(pr, d, false)
		return nil
	}
	exp := "unknown"
	if res.Expires != nil {
		exp = res.Expires.Format("2006-01-02T15:04:05Z07:00")
	}
	fmt.Fprintf(m.Out, "Credentials: a lease would get %s%s; expires %s\n", res.From, identityText(awscred.Identify(ctx, res.JSON)), exp)
	m.printKubeInfo(pr, d, true)
	return nil
}

// shellLine says which login shell `berth exec LEASE` opens in a lease started now, from BERTH_SHELL and the config (berth up --shell beats both).
func (m *Manager) shellLine(p *config.Policy, class string, d *config.Delegation) string {
	name, src, err := config.ResolveShell("", m.Getenv("BERTH_SHELL"), d.Shell)
	if err != nil {
		return fmt.Sprintf("the default (bash when the lease has it, else sh): %v", err)
	}
	change := "berth up --shell NAME for one lease, or shell: in berth config for all"
	if name == "" {
		return "bash when the lease has it, else sh (" + change + ")"
	}
	line := fmt.Sprintf("%s, from %s (%s)", name, src, change)
	if name != "sh" && p.ToolboxImage() != "" && !slices.Contains(p.ToolsDefault(class), name) {
		line += fmt.Sprintf("; it is not one of your default tools, so the image must have it or add --tools +%s, else you get sh", name)
	}
	return line
}

// initLine says in one line which init steps the config has: how many, and their names (a step without a name is init entry N).
func initLine(d *config.Delegation) string {
	if d == nil || len(d.Init) == 0 {
		return ""
	}
	var names []string
	for i, e := range d.Init {
		n := e.Name
		if n == "" {
			n = fmt.Sprintf("entry %d", i+1)
		}
		if e.Required {
			n += " (required)"
		}
		names = append(names, n)
	}
	s := ""
	if len(d.Init) != 1 {
		s = "s"
	}
	return fmt.Sprintf("%d step%s run in a lease when it is ready: %s (berth up --no-init skips them)", len(d.Init), s, strings.Join(names, ", "))
}

// claudeLine says what berth up --claude would bring, from the config.
func claudeLine(d *config.Delegation) string {
	c := d.Claude
	login := "your login is copied"
	switch {
	case !c.UseCredentials():
		login = "no login copied (claude: {credentials: false})"
	}
	for _, e := range d.Env {
		if e.Name == "CLAUDE_CODE_OAUTH_TOKEN" {
			login = "logged in by CLAUDE_CODE_OAUTH_TOKEN from env:"
		}
	}
	limit, err := c.MaxBytes()
	if err != nil {
		limit = config.DefaultClaudeMax
	}
	ver := "auto (the version of your claude)"
	if v, err := c.VersionSpec(); err == nil && v != "" {
		ver = v
	}
	engine, _ := config.CodeEngine(c.Code)
	return fmt.Sprintf("berth up IMAGE --claude: %s, config pack up to %s, version %s, code by %s (%s)", login, config.FormatSize(limit), ver, engine, githubTokenNote(d))
}

// githubTokenNote says whether the lease gets a GitHub token, which is what lets the git engine clone a private repository.
func githubTokenNote(d *config.Delegation) string {
	for _, e := range d.Env {
		if e.Name == "GITHUB_TOKEN" || e.Name == "GH_TOKEN" {
			return e.Name + " is delegated: private GitHub repositories can be cloned in the lease"
		}
	}
	return "no GITHUB_TOKEN under env:, so only public GitHub repositories can be cloned in the lease"
}
