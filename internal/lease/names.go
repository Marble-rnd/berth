package lease

import (
	"crypto/rand"
	"strings"
)

const suffixAlphabet = "abcdefghijklmnopqrstuvwxyz0123456789"

// randomSuffix gives n random lower-case letters and digits.
func randomSuffix(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		for i := range b {
			b[i] = byte(i * 7)
		}
	}
	for i := range b {
		b[i] = suffixAlphabet[int(b[i])%len(suffixAlphabet)]
	}
	return string(b)
}

// DefaultName is the name of a lease that was not named: your user, the image and four random characters, like vladsp-node26-7k2f. It is a valid
// lease name (a DNS label, at most 63 characters): a long user or image name is cut, never the random part.
func DefaultName(who, image string) string { return defaultName(who, image, randomSuffix(4)) }

func defaultName(who, image, suffix string) string {
	const maxLen = 63
	who, image = cleanLabel(who), cleanLabel(image)
	if len(who) > 20 {
		who = strings.TrimRight(who[:20], "-")
	}
	room := maxLen - len(suffix) - 1 // the dash before the suffix
	if who != "" {
		room -= len(who) + 1
	}
	if len(image) > room {
		image = strings.TrimRight(image[:room], "-")
	}
	var parts []string
	for _, p := range []string{who, image, suffix} {
		if p != "" {
			parts = append(parts, p)
		}
	}
	return strings.Join(parts, "-")
}

// cleanLabel keeps what a DNS label may hold: lower case letters, digits and single inner dashes.
func cleanLabel(s string) string {
	s = notName.ReplaceAllString(strings.ToLower(strings.NewReplacer("_", "-", ".", "-").Replace(s)), "")
	for strings.Contains(s, "--") {
		s = strings.ReplaceAll(s, "--", "-")
	}
	return strings.Trim(s, "-")
}
