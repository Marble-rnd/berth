// Package config holds berth's two YAML formats: the per-principal delegation config and the admin policy.
package config

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
)

// Scalar is a YAML value that may be written as a number or as a string (30, "30s", 3, "64Gi").
type Scalar string

func (s *Scalar) UnmarshalJSON(b []byte) error {
	var str string
	if err := json.Unmarshal(b, &str); err == nil {
		*s = Scalar(str)
		return nil
	}
	var n float64
	if err := json.Unmarshal(b, &n); err == nil {
		*s = Scalar(strconv.FormatFloat(n, 'f', -1, 64))
		return nil
	}
	return fmt.Errorf("expected a number or a string, got %s", b)
}

func (s *Scalar) String() string {
	if s == nil {
		return ""
	}
	return string(*s)
}

var durRe = regexp.MustCompile(`^([0-9]+)([smh]?)$`)

// ParseSeconds reads "30", "30s", "5m" or "8h" as seconds.
func ParseSeconds(v string) (int, error) {
	m := durRe.FindStringSubmatch(v)
	if m == nil {
		return 0, fmt.Errorf("%q is not a duration (use 30, 30s, 5m, 8h)", v)
	}
	n, _ := strconv.Atoi(m[1])
	switch m[2] {
	case "h":
		n *= 3600
	case "m":
		n *= 60
	}
	return n, nil
}

// FormatSeconds is the inverse, for humans: 28800 -> "8h", 90 -> "90s".
func FormatSeconds(n int) string {
	switch {
	case n >= 3600 && n%3600 == 0:
		return fmt.Sprintf("%dh", n/3600)
	case n >= 60 && n%60 == 0:
		return fmt.Sprintf("%dm", n/60)
	}
	return fmt.Sprintf("%ds", n)
}
