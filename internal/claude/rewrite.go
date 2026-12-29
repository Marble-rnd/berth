package claude

import (
	"bytes"
	"encoding/json"
	"strings"
)

// isPathChar says whether c can be part of a file name; a match of the home path must not touch one on either side (/home/vladsp-old, /mnt/home/vladsp).
func isPathChar(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '.' || c == '-' || c == '/'
}

// ReplacePath replaces every occurrence of the path local in s with lease, where local stands on its own: not glued to other path characters before it, and
// followed by "/" or by something that is not a path character (a space, a quote, the end).
func ReplacePath(s, local, lease string) (string, int) {
	local = strings.TrimRight(local, "/")
	if local == "" || local == lease || !strings.Contains(s, local) {
		return s, 0
	}
	var b strings.Builder
	n, i := 0, 0
	for {
		j := strings.Index(s[i:], local)
		if j < 0 {
			b.WriteString(s[i:])
			break
		}
		j += i
		end := j + len(local)
		beforeOK := j == 0 || !isPathChar(s[j-1])
		afterOK := end == len(s) || s[end] == '/' || !isPathChar(s[end])
		b.WriteString(s[i:j])
		if beforeOK && afterOK {
			b.WriteString(lease)
			n++
		} else {
			b.WriteString(local)
		}
		i = end
	}
	return b.String(), n
}

// RewriteHome replaces the laptop's home path with the lease's in every string value of a JSON document (settings.json hooks and status lines,
// installed_plugins.json, known_marketplaces.json). It returns the document as it was, byte for byte, when nothing needed changing, and the number of
// strings changed. Keys are left alone.
func RewriteHome(data []byte, local, lease string) ([]byte, int, error) {
	if !bytes.Contains(data, []byte(strings.TrimRight(local, "/"))) {
		return data, 0, nil
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return data, 0, err
	}
	n := 0
	v = rewriteValue(v, local, lease, &n)
	if n == 0 {
		return data, 0, nil
	}
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return data, 0, err
	}
	return out.Bytes(), n, nil
}

func rewriteValue(v any, local, lease string, n *int) any {
	switch t := v.(type) {
	case string:
		s, k := ReplacePath(t, local, lease)
		*n += k
		return s
	case []any:
		for i := range t {
			t[i] = rewriteValue(t[i], local, lease, n)
		}
		return t
	case map[string]any:
		for k := range t {
			t[k] = rewriteValue(t[k], local, lease, n)
		}
		return t
	}
	return v
}
