package lease

import (
	"bytes"
	"io"
	"strings"
	"testing"
	"time"
)

func TestHumanDuration(t *testing.T) {
	for d, want := range map[time.Duration]string{
		400 * time.Millisecond:                "0.4s",
		9400 * time.Millisecond:               "9.4s",
		10 * time.Second:                      "10s",
		56*time.Second + 400*time.Millisecond: "56s",
		72 * time.Second:                      "1m12s",
		125 * time.Second:                     "2m05s",
	} {
		if got := humanDuration(d); got != want {
			t.Errorf("humanDuration(%v) = %q, want %q", d, got, want)
		}
	}
}

func TestReadyLineSaysTheWholeTimeAndNamesTheSlowPhasesOfASlowStart(t *testing.T) {
	var p phases
	p.add("waiting for a node", 41*time.Second)
	p.add("starting the lease", 1500*time.Millisecond) // under 2 s: not named
	p.add("copying", 9*time.Second)
	p.add("init", 4*time.Second)

	if got, want := readyLine("t-16", 56*time.Second, &p), "ready in 56s (waiting for a node 41s, copying 9s, init 4s): berth exec t-16"; got != want {
		t.Errorf("slow start:\n got %q\nwant %q", got, want)
	}
	// a fast start says only the time, whatever the phases were
	if got, want := readyLine("a1", 9400*time.Millisecond, &p), "ready in 9.4s: berth exec a1"; got != want {
		t.Errorf("fast start:\n got %q\nwant %q", got, want)
	}
	// a slow start with no phase of 2 s or more has nothing to break down
	var quick phases
	quick.add("copying", time.Second)
	if got, want := readyLine("a2", 20*time.Second, &quick), "ready in 20s: berth exec a2"; got != want {
		t.Errorf("slow start without a long phase:\n got %q\nwant %q", got, want)
	}
	if got := readyLine("a3", 30*time.Second, nil); got != "ready in 30s: berth exec a3" {
		t.Errorf("nil phases: %q", got)
	}
}

func TestPhasesIgnoreNothingToReport(t *testing.T) {
	var p phases
	p.add("copying", 0)
	p.add("init", -time.Second)
	if len(p.list) != 0 {
		t.Errorf("zero and negative times are not phases: %+v", p.list)
	}
}

// The lease's name alone on stdout is for whoever captures it: on a terminal the ready line has the name, so it is not repeated.
func TestTheBareNameIsPrintedOnlyWhenStdoutIsNotATerminal(t *testing.T) {
	old := isTerminalWriter
	defer func() { isTerminalWriter = old }()
	for _, tc := range []struct {
		terminal bool
		want     string
	}{{false, "work\n"}, {true, ""}} {
		isTerminalWriter = func(io.Writer) bool { return tc.terminal }
		var out bytes.Buffer
		m := &Manager{Out: &out}
		m.printName("work")
		if out.String() != tc.want {
			t.Errorf("terminal=%v: stdout %q, want %q", tc.terminal, out.String(), tc.want)
		}
	}
}

func TestARealBufferIsNeverATerminal(t *testing.T) {
	if isTerminalWriter(&bytes.Buffer{}) || isTerminalWriter(&strings.Builder{}) {
		t.Fatal("a buffer is not a terminal")
	}
}
