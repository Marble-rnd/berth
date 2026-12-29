package claude

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
)

// keptGlobal are the keys of ~/.claude.json that a lease gets. It is an allow-list on purpose: the file also holds the account (oauthAccount, userID,
// machineID), caches of feature flags and org data, usage counters, tips history, and an entry with statistics for every folder you ever worked in.
// A lease needs none of that. mcpServers are your user-scope MCP servers (they can hold tokens in env: they go to your own lease, like settings.json).
var keptGlobal = []string{
	"mcpServers", "theme", "verbose", "editorMode", "preferredNotifChannel", "autoCompactEnabled", "diffTool", "showSpinnerTree",
	"lastOnboardingVersion",
}

// keptProject are the keys of a project entry that carry decisions you made for that folder. The last* statistics and session ids are dropped.
var keptProject = []string{
	"allowedTools", "enabledMcpjsonServers", "disabledMcpjsonServers", "mcpServers", "mcpContextUris",
	"hasClaudeMdExternalIncludesApproved", "hasClaudeMdExternalIncludesWarningShown",
}

// TrimmedClaudeJSON builds the ~/.claude.json a lease gets from the laptop's (raw may be empty or unreadable: the result is then the minimum). It keeps the
// allow-listed global keys, marks onboarding as completed, and holds one project entry, for the lease's project folder, with the decisions you made for
// the laptop's folder and the folder trusted, so the first start does not stop at the trust dialog. The laptop's home path inside what is kept is
// rewritten for the lease. kept lists what was taken over, for the message and the docs.
func TrimmedClaudeJSON(raw []byte, localDir, leaseDir, localHome, leaseHome string) (out []byte, kept []string, err error) {
	var src map[string]any
	if len(bytes.TrimSpace(raw)) > 0 {
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.UseNumber()
		if err := dec.Decode(&src); err != nil {
			return nil, nil, fmt.Errorf("~/.claude.json is not valid JSON: %w", err)
		}
	}
	dst := map[string]any{"hasCompletedOnboarding": true, "installMethod": "native"}
	n := 0
	for _, k := range keptGlobal {
		if v, ok := src[k]; ok {
			dst[k] = rewriteValue(v, localHome, leaseHome, &n)
			kept = append(kept, k)
		}
	}
	entry := map[string]any{}
	if projects, ok := src["projects"].(map[string]any); ok {
		if p, ok := projects[localDir].(map[string]any); ok {
			for _, k := range keptProject {
				if v, ok := p[k]; ok {
					entry[k] = rewriteValue(v, localHome, leaseHome, &n)
				}
			}
		}
	}
	entry["hasTrustDialogAccepted"] = true
	entry["hasCompletedProjectOnboarding"] = true
	if leaseDir != "" {
		dst["projects"] = map[string]any{leaseDir: entry}
	}
	sort.Strings(kept)
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(dst); err != nil {
		return nil, nil, err
	}
	return b.Bytes(), kept, nil
}
