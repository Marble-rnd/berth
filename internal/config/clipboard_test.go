package config

import (
	"strings"
	"testing"
)

func TestResolveClipboard(t *testing.T) {
	for _, tc := range []struct{ env, cfg, mode, warn string }{
		{"", "", "auto", ""},
		{"", "auto", "auto", ""},
		{"", "off", "off", ""},
		{"off", "", "off", ""},
		{"OFF", "", "off", ""},
		{"auto", "off", "auto", ""}, // the environment wins
		{"off", "auto", "off", ""},
		{" off ", "", "off", ""},
		{"maybe", "off", "auto", "BERTH_CLIPBOARD"},
		{"", "yes", "auto", "clipboard: in your config"},
	} {
		mode, warn := ResolveClipboard(tc.env, tc.cfg)
		if mode != tc.mode || (tc.warn == "") != (warn == "") || !strings.Contains(warn, tc.warn) {
			t.Errorf("env %q cfg %q: got %q %q, want %q %q", tc.env, tc.cfg, mode, warn, tc.mode, tc.warn)
		}
	}
}

func TestLintClipboard(t *testing.T) {
	for _, ok := range []string{"clipboard: auto\n", "clipboard: off\n", "clipboard: \"off\"\n", "clipboard: false\n", "clipboard: true\n", "clipboard: AUTO\n", "aws: {}\n"} {
		for _, w := range LintDelegation([]byte(ok)) {
			if strings.Contains(w, "clipboard") {
				t.Errorf("%q: unexpected warning %q", ok, w)
			}
		}
	}
	for _, bad := range []string{"clipboard: maybe\n", "clipboard: 7\n", "clipboard: \"\"\n", "clipboard: [auto]\n"} {
		found := false
		for _, w := range LintDelegation([]byte(bad)) {
			if strings.Contains(w, "clipboard") && strings.Contains(w, "auto, off") {
				found = true
			}
		}
		if !found {
			t.Errorf("%q: no warning", bad)
		}
	}
	for _, w := range LintDelegation([]byte("clipboard: off\n")) {
		if strings.Contains(w, "unknown key") {
			t.Errorf("clipboard must be a known key: %q", w)
		}
	}
}

// YAML 1.1 reads an unquoted off as false: the config must still load, and mean off
func TestUnquotedOffIsOff(t *testing.T) {
	for in, want := range map[string]string{
		"clipboard: off\n": "off", "clipboard: false\n": "off", "clipboard: \"off\"\n": "off",
		"clipboard: auto\n": "auto", "clipboard: true\n": "auto", "clipboard:\n": "", "aws: {}\n": "",
	} {
		d, err := ParseDelegation([]byte(in))
		if err != nil {
			t.Fatalf("%q: %v", in, err)
		}
		if string(d.Clipboard) != want {
			t.Errorf("%q: got %q, want %q", in, d.Clipboard, want)
		}
		if mode, _ := ResolveClipboard("", string(d.Clipboard)); want == "off" && mode != "off" {
			t.Errorf("%q: mode %q", in, mode)
		}
	}
}
