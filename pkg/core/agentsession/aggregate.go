package agentsession

import (
	"sort"
	"strings"
)

func mergeSessions(items []Session) []Session {
	if len(items) <= 1 {
		return items
	}
	// Keep live Herdr rows first so a pane wins over a stale file snapshot.
	// Index every stable identity we have. Some providers use a session ID,
	// while Herdr's pane identity is the only durable key during startup.
	identityIdx := make(map[string]int, len(items)*2)
	out := make([]Session, 0, len(items))
	for _, s := range items {
		if !s.HerdrManaged {
			continue
		}
		if primary := sessionPrimaryKey(s); primary != "" {
			if existing, ok := identityIdx[primary]; ok {
				out[existing] = mergeSessionRows(out[existing], s)
				continue
			}
		}
		idx := len(out)
		for _, key := range sessionIdentityKeys(s) {
			if key != "" {
				identityIdx[key] = idx
			}
		}
		out = append(out, s)
	}
	for _, s := range items {
		if s.HerdrManaged {
			continue
		}
		idx, ok := firstSessionIdentityIndex(identityIdx, s)
		if ok {
			out[idx] = mergeSessionRows(out[idx], s)
			continue
		}
		out = append(out, s)
	}
	return out
}

func sessionPrimaryKey(s Session) string {
	if key := strings.TrimSpace(s.PaneID); key != "" {
		return "pane:" + strings.ToLower(key)
	}
	if key := strings.TrimSpace(s.ID); key != "" {
		return "id:" + key
	}
	return ""
}

func sessionIdentityKeys(s Session) []string {
	keys := make([]string, 0, 4)
	if id := strings.TrimSpace(s.ID); id != "" {
		keys = append(keys, "id:"+id)
	}
	if pane := strings.TrimSpace(s.PaneID); pane != "" {
		keys = append(keys, "pane:"+strings.ToLower(pane))
	}
	if target := strings.TrimSpace(s.TargetRef); target != "" {
		keys = append(keys, "target:"+strings.ToLower(target))
	}
	if source := strings.TrimSpace(s.Source); source != "" && strings.HasPrefix(strings.ToLower(source), "herdr:") {
		keys = append(keys, "source:"+strings.ToLower(source))
	}
	return keys
}

func firstSessionIdentityIndex(index map[string]int, s Session) (int, bool) {
	for _, key := range sessionIdentityKeys(s) {
		if idx, ok := index[key]; ok {
			return idx, true
		}
	}
	return 0, false
}

func mergeSessionRows(live, local Session) Session {
	merged := live
	if merged.LastMessage == "" {
		merged.LastMessage = local.LastMessage
	}
	if merged.ResultLine == "" {
		merged.ResultLine = local.ResultLine
	}
	if merged.CurrentAction == "" {
		merged.CurrentAction = local.CurrentAction
	}
	if merged.Title == "" || merged.Title == merged.AgentName || merged.Title == merged.Provider {
		if local.Title != "" {
			merged.Title = local.Title
		}
	}
	if merged.Workspace == "" {
		merged.Workspace = local.Workspace
	}
	if merged.WorkspaceLabel == "" {
		merged.WorkspaceLabel = local.WorkspaceLabel
	}
	if merged.WorkspacePath == "" {
		merged.WorkspacePath = local.WorkspacePath
	}
	if merged.PaneTitle == "" {
		merged.PaneTitle = local.PaneTitle
	}
	if merged.AgentName == "" {
		merged.AgentName = local.AgentName
	}
	if merged.DisplayAgent == "" {
		merged.DisplayAgent = local.DisplayAgent
	}
	if merged.AgentStatus == "" {
		merged.AgentStatus = local.AgentStatus
	}
	if merged.WorkspaceNumber == 0 {
		merged.WorkspaceNumber = local.WorkspaceNumber
	}
	if merged.PaneCount == 0 {
		merged.PaneCount = local.PaneCount
	}
	if merged.TabCount == 0 {
		merged.TabCount = local.TabCount
	}
	if merged.ActiveTabID == "" {
		merged.ActiveTabID = local.ActiveTabID
	}
	if merged.StateChangeSeq == 0 {
		merged.StateChangeSeq = local.StateChangeSeq
	}
	if merged.AgentSessionKind == "" {
		merged.AgentSessionKind = local.AgentSessionKind
	}
	if merged.AgentSessionSrc == "" {
		merged.AgentSessionSrc = local.AgentSessionSrc
	}
	if merged.LastActivityAt.IsZero() || local.LastActivityAt.After(merged.LastActivityAt) {
		merged.LastActivityAt = local.LastActivityAt
	}
	merged.PendingReview = merged.PendingReview || local.PendingReview
	merged.AwaitingHuman = merged.AwaitingHuman || local.AwaitingHuman
	if merged.Status == StatusUnknown && local.Status != StatusUnknown {
		merged.Status = local.Status
	}
	return merged
}

func sessionSortRank(s Session) int {
	if s.PendingReview || s.AwaitingHuman {
		return 0
	}
	if s.Status == StatusRunning {
		return 1
	}
	if s.Focused {
		return 2
	}
	if s.HerdrManaged && s.Status == StatusWaiting {
		return 3
	}
	if s.Status == StatusWaiting {
		return 4
	}
	return 5
}

func sortSessions(items []Session) []Session {
	sort.SliceStable(items, func(i, j int) bool {
		ri, rj := sessionSortRank(items[i]), sessionSortRank(items[j])
		if ri != rj {
			return ri < rj
		}
		if !items[i].LastActivityAt.Equal(items[j].LastActivityAt) {
			return items[i].LastActivityAt.After(items[j].LastActivityAt)
		}
		if items[i].Provider != items[j].Provider {
			return items[i].Provider < items[j].Provider
		}
		if items[i].ID != items[j].ID {
			return items[i].ID < items[j].ID
		}
		return strings.ToLower(items[i].Title) < strings.ToLower(items[j].Title)
	})
	return items
}
