package config

import (
	"encoding/json"
	"fmt"
	"strings"
)

// ClipboardSetting is `clipboard:` as written in the config. YAML 1.1 reads an unquoted off as the boolean false and on as true, so a person who writes
// `clipboard: off` (as the template shows) gets a bool here: false means off, true means auto.
type ClipboardSetting string

func (c *ClipboardSetting) UnmarshalJSON(b []byte) error {
	var v any
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	switch x := v.(type) {
	case nil:
		*c = ""
	case bool:
		if x {
			*c = "auto"
		} else {
			*c = "off"
		}
	case string:
		*c = ClipboardSetting(x)
	default:
		*c = ClipboardSetting(fmt.Sprint(x)) // a number or a list: not one of the values, ResolveClipboard says so
	}
	return nil
}

// Clipboards are the values of `clipboard:` in the config and of BERTH_CLIPBOARD: auto puts text a lease copies (OSC 52) on your clipboard with a native
// tool; off leaves it to the terminal.
var Clipboards = []string{"auto", "off"}

// ResolveClipboard picks the mode: BERTH_CLIPBOARD wins over `clipboard:` in the config; nothing set means auto. A value berth does not know is not an
// error that stops a shell: the mode is auto and warn says what was wrong.
func ResolveClipboard(env, cfg string) (mode, warn string) {
	for _, c := range []struct{ v, src string }{{env, "BERTH_CLIPBOARD"}, {cfg, "clipboard: in your config"}} {
		v := strings.ToLower(strings.TrimSpace(c.v))
		if v == "" {
			continue
		}
		for _, ok := range Clipboards {
			if v == ok {
				return v, ""
			}
		}
		return "auto", fmt.Sprintf("%s: %q is not one of %s; using auto", c.src, c.v, strings.Join(Clipboards, ", "))
	}
	return "auto", ""
}
