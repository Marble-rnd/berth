package lease

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/Marble-rnd/berth/internal/claude"
	"github.com/Marble-rnd/berth/internal/config"
	"github.com/Marble-rnd/berth/internal/tarx"
)

// sessionInfo is one session of a project folder: its transcript <id>.jsonl and its <id>/ folder (subagent transcripts, big tool outputs), with their size
// and the time the transcript was last written.
type sessionInfo struct {
	ID    string
	Bytes int64
	Mod   time.Time
	Items []string // names in the project folder: "<id>.jsonl" and "<id>"
}

// folderSessions lists the sessions in a project folder, and the other entries (memory/ and what else Claude Code keeps there), which always go along.
func folderSessions(src string) (sessions []sessionInfo, extras []string, extraBytes int64, err error) {
	ents, err := os.ReadDir(src)
	if err != nil {
		return nil, nil, 0, err
	}
	byID := map[string]*sessionInfo{}
	for _, e := range ents {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".jsonl") {
			id := strings.TrimSuffix(e.Name(), ".jsonl")
			info, err := e.Info()
			if err != nil {
				continue
			}
			byID[id] = &sessionInfo{ID: id, Bytes: info.Size(), Mod: info.ModTime(), Items: []string{e.Name()}}
		}
	}
	for _, e := range ents {
		name := e.Name()
		if !e.IsDir() && strings.HasSuffix(name, ".jsonl") {
			continue
		}
		size := func() int64 {
			meas, _ := tarx.MeasureItems([]tarx.Item{{Name: name, Src: filepath.Join(src, name)}})
			return meas.Bytes
		}
		if s, ok := byID[name]; ok && e.IsDir() { // <id>/ belongs to its transcript
			s.Bytes += size()
			s.Items = append(s.Items, name)
			continue
		}
		extras = append(extras, name)
		extraBytes += size()
	}
	for _, s := range byID {
		sessions = append(sessions, *s)
	}
	// newest first; the id breaks a tie so the order does not change between runs
	sort.Slice(sessions, func(i, j int) bool {
		if !sessions[i].Mod.Equal(sessions[j].Mod) {
			return sessions[i].Mod.After(sessions[j].Mod)
		}
		return sessions[i].ID < sessions[j].ID
	})
	return sessions, extras, extraBytes, nil
}

// pickNewest takes sessions (newest first) from the top while they fit under cap (what is left after the always-sent extras); the first one that does not fit
// stops it, so what goes is the newest stretch and never a newer one skipped for an older small one.
func pickNewest(sessions []sessionInfo, cap int64) (take, left []sessionInfo) {
	var total int64
	for i, s := range sessions {
		if total+s.Bytes > cap {
			return sessions[:i], sessions[i:]
		}
		total += s.Bytes
	}
	return sessions, nil
}

func sumBytes(ss []sessionInfo) (n int64) {
	for _, s := range ss {
		n += s.Bytes
	}
	return n
}

func shortID(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

// largestSessions describes the n biggest sessions: size, id and date.
func largestSessions(ss []sessionInfo, n int) string {
	c := append([]sessionInfo(nil), ss...)
	sort.Slice(c, func(i, j int) bool { return c[i].Bytes > c[j].Bytes })
	var parts []string
	for i, s := range c {
		if i == n {
			break
		}
		parts = append(parts, fmt.Sprintf("%s %s (%s)", shortID(s.ID), config.FormatSize(s.Bytes), s.Mod.Format("2006-01-02")))
	}
	return strings.Join(parts, ", ")
}

// claudeSessions copies the transcripts of the project folder under the key of its place in the lease: all of them, or the newest that fit under the sessions
// cap. It returns the number of sessions and the bytes sent, and ok when something was copied.
func (m *Manager) claudeSessions(ctx context.Context, lease string, p *claudePlan, quiet bool) (n int, size int64, ok bool) {
	src := filepath.Join(p.ClaudeHome, "projects", claude.ProjectKey(p.LocalDir))
	if st, err := os.Stat(src); err != nil || !st.IsDir() {
		return 0, 0, false
	}
	if p.Sessions == "none" {
		if !quiet {
			m.logf("claude: sessions: not sent (sessions: none)")
		}
		return 0, 0, false
	}
	sessions, extras, extraBytes, err := folderSessions(src)
	if err != nil {
		m.logf("claude: sessions: %v; not copied", err)
		return 0, 0, false
	}
	if len(sessions) == 0 && len(extras) == 0 {
		return 0, 0, false
	}
	cap, err := p.Cfg.SessionsMaxBytes()
	if err != nil {
		m.logf("claude: sessions_max: %v; using %s", err, config.FormatSize(config.DefaultSessionsMax))
		cap = config.DefaultSessionsMax
	}
	take, left := sessions, []sessionInfo(nil)
	if p.Sessions == "all" {
		if all := sumBytes(sessions) + extraBytes; all > cap {
			m.logf("claude: sessions: sending all %d (%s): sessions: all ignores the %s cap (claude: {sessions_max: ...})", len(sessions), config.FormatSize(all), config.FormatSize(cap))
		}
	} else {
		budget := cap - extraBytes
		if budget < 0 {
			budget = 0
		}
		take, left = pickNewest(sessions, budget)
	}
	if len(take) == 0 && len(sessions) > 0 {
		m.logf("claude: sessions: none sent: the newest of this folder's %d is %s, over the %s cap. Largest: %s. Raise claude: {sessions_max: ...} or send them all with --claude-sessions all",
			len(sessions), config.FormatSize(sessions[0].Bytes), config.FormatSize(cap), largestSessions(sessions, 3))
		return 0, 0, false
	}
	key := claude.ProjectKey(p.LeaseDir)
	var items []tarx.Item
	for _, s := range take {
		for _, it := range s.Items {
			items = append(items, tarx.Item{Name: key + "/" + it, Src: filepath.Join(src, it)})
		}
	}
	for _, e := range extras {
		items = append(items, tarx.Item{Name: key + "/" + e, Src: filepath.Join(src, e)})
	}
	meas, err := tarx.MeasureItems(items)
	if err != nil {
		m.logf("claude: sessions: %v; not copied", err)
		return 0, 0, false
	}
	if len(left) > 0 {
		m.logf("claude: sessions: sent the %d newest of %d (%s); %d older one%s (%s) stay%s on your laptop; raise claude: {sessions_max: ...} or send them all with --claude-sessions all",
			len(take), len(sessions), config.FormatSize(sumBytes(take)), len(left), plural(len(left)), config.FormatSize(sumBytes(left)), map[bool]string{true: "s", false: ""}[len(left) == 1])
	}
	prog := NewProgress(m.Err, "claude: sessions: ", quiet)
	if err := m.copyItems(ctx, lease, "~/.claude/projects/", items, prog); err != nil {
		m.logf("claude: sessions: %v", err)
		return 0, 0, false
	}
	return len(take), meas.Bytes, true
}
