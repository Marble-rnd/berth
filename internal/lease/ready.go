package lease

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"golang.org/x/term"
	corev1 "k8s.io/api/core/v1"
)

// breakdownAfter is how long a whole start must take before the ready line says where the time went; breakdownPhase is the shortest phase it names.
const (
	breakdownAfter = 15 * time.Second
	breakdownPhase = 2 * time.Second
)

// phase is one stretch of `berth up`: what it was doing and for how long.
type phase struct {
	Name string
	D    time.Duration
}

// phases collects the stretches of one start, in order. The zero value is ready to use.
type phases struct{ list []phase }

func (p *phases) add(name string, d time.Duration) {
	if d > 0 {
		p.list = append(p.list, phase{name, d})
	}
}

// humanDuration is how the ready line writes a time: 9.4s, 56s, 1m12s.
func humanDuration(d time.Duration) string {
	switch {
	case d < 10*time.Second:
		return fmt.Sprintf("%.1fs", d.Seconds())
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Round(time.Second).Seconds()))
	}
	d = d.Round(time.Second)
	return fmt.Sprintf("%dm%02ds", int(d.Minutes()), int(d.Seconds())%60)
}

// wholeSeconds writes a phase's time without a decimal: 9s, 41s, 1m12s.
func wholeSeconds(d time.Duration) string {
	if d < time.Minute {
		return fmt.Sprintf("%ds", int(d.Round(time.Second).Seconds()))
	}
	return humanDuration(d)
}

// readyLine is the last line of `berth up`: the whole time, where it went when the start was slow, and how to get in.
func readyLine(name string, total time.Duration, p *phases) string {
	line := "ready in " + humanDuration(total)
	if total >= breakdownAfter && p != nil {
		var parts []string
		for _, ph := range p.list {
			if ph.D >= breakdownPhase {
				parts = append(parts, ph.Name+" "+wholeSeconds(ph.D))
			}
		}
		if len(parts) > 0 {
			line += " (" + strings.Join(parts, ", ") + ")"
		}
	}
	return line + ": berth exec " + name
}

// isTerminalWriter says whether w is a person's terminal. It is a variable so a test can stand in for one.
var isTerminalWriter = func(w io.Writer) bool {
	f, ok := w.(*os.File)
	return ok && term.IsTerminal(int(f.Fd()))
}

// printName writes the lease's name for a caller that captures it: `L=$(berth up ...)`, a pipe, a file. On a terminal the ready line already says it, and a
// second bare line is noise.
func (m *Manager) printName(name string) {
	if isTerminalWriter(m.Out) {
		return
	}
	fmt.Fprintln(m.Out, name)
}

// splitWait divides the time a lease took to become ready into waiting for a node (from creating the pod until the scheduler placed it) and the rest
// (pulling images, starting Docker). When the pod cannot be read, all of it is "starting the lease".
func (m *Manager) splitWait(ctx context.Context, name string, total time.Duration, p *phases) {
	var node time.Duration
	if pod, err := m.KC.CS.CoreV1().Pods(m.NS).Get(ctx, name, metav1.GetOptions{}); err == nil {
		node = scheduledAfter(pod)
	}
	if node > total {
		node = total
	}
	p.add("waiting for a node", node)
	p.add("starting the lease", total-node)
}

// scheduledAfter is how long after its creation the pod was placed on a node (the pod's own timestamps have whole seconds), or 0 when unknown.
func scheduledAfter(pod *corev1.Pod) time.Duration {
	for _, c := range pod.Status.Conditions {
		if c.Type == corev1.PodScheduled && c.Status == corev1.ConditionTrue && !c.LastTransitionTime.IsZero() {
			if d := c.LastTransitionTime.Sub(pod.CreationTimestamp.Time); d > 0 {
				return d
			}
		}
	}
	return 0
}
