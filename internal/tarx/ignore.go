package tarx

import (
	"bufio"
	"bytes"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
)

// IgnoreFileName is the file that says what berth leaves out of (or brings back into) a folder it copies, in the syntax and with the semantics of .gitignore.
const IgnoreFileName = ".berthignore"

// maxIgnoreFile is the largest ignore file read; a bigger one is ignored with its content (it is not a hand-written list).
const maxIgnoreFile = 1 << 20

// rule is one line of an ignore file.
type rule struct {
	re      *regexp.Regexp
	neg     bool
	dirOnly bool
}

// ignoreFile is the parsed rules of one file, which applies to the paths below dir (slash separated, relative to the root; "" is the root itself).
type ignoreFile struct {
	dir   string
	rules []rule
}

// parseRules reads gitignore syntax: comments, blank lines, trailing spaces (unless escaped), "!" negation, a trailing "/" for folders only, a "/" at the
// start or in the middle to anchor the pattern to the file's folder, "*", "?", "[...]", "**" and "\" escapes.
func parseRules(r io.Reader) []rule {
	var rules []rule
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), maxIgnoreFile)
	first := true
	for sc.Scan() {
		line := sc.Text()
		if first {
			line = strings.TrimPrefix(line, "\ufeff")
			first = false
		}
		line = strings.TrimSuffix(line, "\r")
		// trailing spaces are dropped unless a backslash quotes the last one
		for strings.HasSuffix(line, " ") && !strings.HasSuffix(line, "\\ ") {
			line = line[:len(line)-1]
		}
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		var rl rule
		if strings.HasPrefix(line, "!") {
			rl.neg = true
			line = line[1:]
		}
		if strings.HasSuffix(line, "/") {
			rl.dirOnly = true
			line = strings.TrimRight(line, "/")
		}
		if line == "" {
			continue
		}
		anchored := strings.Contains(line, "/")
		line = strings.TrimPrefix(line, "/")
		if line == "" {
			continue
		}
		body, ok := globToRegexp(line)
		if !ok {
			continue // an unterminated "[": git's wildmatch fails the pattern, so it matches nothing
		}
		expr := "^" + body + "$"
		if !anchored {
			expr = "^(?:.*/)?" + body + "$"
		}
		re, err := regexp.Compile(expr)
		if err != nil {
			continue // a pattern git would reject too
		}
		rl.re = re
		rules = append(rules, rl)
	}
	return rules
}

// globToRegexp translates a gitignore glob (already without "!", a leading and a trailing "/") to a regular expression body over slash separated paths.
func globToRegexp(p string) (string, bool) {
	var b strings.Builder
	i := 0
	for i < len(p) {
		c := p[i]
		switch c {
		case '*':
			if i+1 < len(p) && p[i+1] == '*' {
				atStart := i == 0 || p[i-1] == '/'
				j := i
				for j < len(p) && p[j] == '*' {
					j++
				}
				atEnd := j == len(p)
				switch {
				case atStart && j < len(p) && p[j] == '/':
					b.WriteString("(?:.*/)?") // "**/": any number of folders, also none
					i = j + 1
					continue
				case atStart && atEnd:
					b.WriteString(".*") // "a/**": everything below a
					i = j
					continue
				}
				b.WriteString("[^/]*") // "a**b": two stars next to other characters are one
				i = j
				continue
			}
			b.WriteString("[^/]*")
			i++
		case '?':
			b.WriteString("[^/]")
			i++
		case '[':
			cls, n := parseClass(p[i:])
			if n == 0 {
				return "", false
			}
			b.WriteString(cls)
			i += n
		case '\\':
			if i+1 < len(p) {
				b.WriteString(regexp.QuoteMeta(string(p[i+1])))
				i += 2
				continue
			}
			b.WriteString(`\\`)
			i++
		default:
			b.WriteString(regexp.QuoteMeta(string(c)))
			i++
		}
	}
	return b.String(), true
}

// parseClass reads a "[...]" class at the start of s and returns its regular expression and the bytes it used; 0 when there is no closing "]".
func parseClass(s string) (string, int) {
	i := 1
	neg := false
	if i < len(s) && (s[i] == '!' || s[i] == '^') {
		neg = true
		i++
	}
	var body strings.Builder
	start := i
	for i < len(s) {
		c := s[i]
		switch {
		case c == ']' && i > start:
			cls := body.String()
			if neg {
				return "[^/" + cls + "]", i + 1
			}
			return "[" + cls + "]", i + 1
		case c == '[' && i+1 < len(s) && s[i+1] == ':':
			if end := strings.Index(s[i:], ":]"); end > 0 {
				body.WriteString(s[i : i+end+2])
				i += end + 2
				continue
			}
			body.WriteString(`\[`)
			i++
		case c == '\\' && i+1 < len(s):
			body.WriteString(regexp.QuoteMeta(string(s[i+1])))
			i += 2
		case c == '[' || c == '^' && i != start:
			body.WriteString(`\` + string(c))
			i++
		default:
			body.WriteByte(c)
			i++
		}
	}
	return "", 0
}

// match is the verdict of this file's rules for a path below its folder (rel: slash separated, relative to the file's folder): the last rule that matches
// wins. decided is false when no rule matches.
func (f *ignoreFile) match(rel string, isDir bool) (decided, ignored bool) {
	for i := len(f.rules) - 1; i >= 0; i-- {
		r := f.rules[i]
		if r.dirOnly && !isDir {
			continue
		}
		if r.re.MatchString(rel) {
			return true, !r.neg
		}
	}
	return false, false
}

// IgnoreSet holds the ignore files that apply to a folder: the ones in the folder and below it, and the ones in the folders above it up to a root (the git
// top level of a repository, else the folder itself). Paths given to it are relative to the folder.
type IgnoreSet struct {
	name   string
	root   string // absolute
	prefix string // the folder's path below root, slash separated ("" when it is the root)
	files  map[string]*ignoreFile
	any    bool // some ignore file has a rule
	neg    bool // some rule is a "!" rule
}

// NewIgnoreSet makes the set for folder base. root is the top of the tree whose ignore files count (an ancestor of base, or base itself). name is the file
// name; berth uses IgnoreFileName, a test can use ".gitignore" to compare with git.
func NewIgnoreSet(base, root, name string) (*IgnoreSet, error) {
	base, err := filepath.Abs(base)
	if err != nil {
		return nil, err
	}
	root, err = filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	rel, err := filepath.Rel(root, base)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		root, rel = base, "."
	}
	s := &IgnoreSet{name: name, root: root, files: map[string]*ignoreFile{}}
	if rel != "." {
		s.prefix = filepath.ToSlash(rel)
	}
	// the files above base (between root and base) apply to everything in it
	if s.prefix != "" {
		parts := strings.Split(s.prefix, "/")
		for i := 0; i < len(parts); i++ {
			s.load(strings.Join(parts[:i], "/"))
		}
	}
	return s, nil
}

// load reads the ignore file of a folder (path below root; "" is the root) once.
func (s *IgnoreSet) load(dir string) *ignoreFile {
	if f, ok := s.files[dir]; ok {
		return f
	}
	var f *ignoreFile
	p := filepath.Join(s.root, filepath.FromSlash(dir), s.name)
	if st, err := os.Lstat(p); err == nil && st.Mode().IsRegular() && st.Size() <= maxIgnoreFile {
		if b, err := os.ReadFile(p); err == nil {
			if rules := parseRules(bytes.NewReader(b)); len(rules) > 0 {
				f = &ignoreFile{dir: dir, rules: rules}
				s.any = true
				for _, r := range rules {
					if r.neg {
						s.neg = true
					}
				}
			}
		}
	}
	s.files[dir] = f
	return f
}

// LoadFolder reads the ignore file of a folder below base ("" is base itself); call it for every folder that holds files before asking for verdicts.
func (s *IgnoreSet) LoadFolder(rel string) {
	s.load(join(s.prefix, rel))
}

// HasRules reports whether any ignore file read so far has a rule; HasNegation whether one has a "!" rule.
func (s *IgnoreSet) HasRules() bool    { return s.any }
func (s *IgnoreSet) HasNegation() bool { return s.neg }

// leaf is the verdict of the files that apply to one path (root relative): deeper files override shallower ones, and within a file the last rule wins.
func (s *IgnoreSet) leaf(p string, isDir bool) (decided, ignored bool) {
	// the folders from the root down to the path's own folder
	dirs := []string{""}
	if i := strings.LastIndexByte(p, '/'); i >= 0 {
		parts := strings.Split(p[:i], "/")
		for k := 1; k <= len(parts); k++ {
			dirs = append(dirs, strings.Join(parts[:k], "/"))
		}
	}
	for k := len(dirs) - 1; k >= 0; k-- {
		f := s.files[dirs[k]]
		if f == nil {
			continue
		}
		rel := p
		if f.dir != "" {
			rel = strings.TrimPrefix(p, f.dir+"/")
		}
		if d, ig := f.match(rel, isDir); d {
			return true, ig
		}
	}
	return false, false
}

// Verdict says what the ignore files decide for a path below base (slash separated): decided false when they say nothing (git's own verdict stands),
// otherwise included tells whether the path goes along. A folder that is excluded excludes everything in it, as in git; a folder an ignore file brings
// back (a "!" rule) brings back what is in it, except what a rule excludes.
func (s *IgnoreSet) Verdict(rel string, isDir bool) (decided, included bool) {
	full := join(s.prefix, rel)
	// the path's own folders, shallowest first; the first excluded one decides
	state := false // some folder above was brought back
	parts := strings.Split(full, "/")
	for k := 1; k < len(parts); k++ {
		dir := strings.Join(parts[:k], "/")
		d, ig := s.leaf(dir, true)
		switch {
		case d && ig:
			return true, false
		case d:
			state = true
		}
	}
	d, ig := s.leaf(full, isDir)
	switch {
	case d:
		return true, !ig
	case state:
		return true, true
	}
	return false, false
}

// Ignored is the same question the way git asks it: is the path left out? (Used to compare with `git check-ignore`.)
func (s *IgnoreSet) Ignored(rel string, isDir bool) bool {
	d, inc := s.Verdict(rel, isDir)
	return d && !inc
}

// secretish matches names of files that usually hold secrets; a "!" rule that brings one back gets a warning.
var secretish = regexp.MustCompile(`(?i)(^|/)(\.env(\..*)?|.*\.pem|.*\.key|id_(rsa|dsa|ecdsa|ed25519)(\..*)?|.*\.p12|.*\.pfx|credentials[^/]*)$`)

// LooksSecret reports whether a file name looks like one that holds a secret.
func LooksSecret(name string) bool { return secretish.MatchString(path.Clean(name)) }
