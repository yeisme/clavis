package engine

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/yeisme/clavis/pkg/core/config"
)

// QuickJumpTarget represents a live workspace, pane, directory, worktree, or URL destination.
type QuickJumpTarget struct {
	ID       string   `json:"id"`
	Title    string   `json:"title"`
	Subtitle string   `json:"subtitle,omitempty"`
	Kind     string   `json:"kind"` // "workspace" | "agent" | "dir" | "worktree" | "url"
	Target   string   `json:"target"`
	Tags     []string `json:"tags,omitempty"`
}

func expandQuickJumpTemplate(target, queryRest string) string {
	trimmed := strings.TrimSpace(target)
	if !strings.Contains(trimmed, "{query}") {
		return trimmed
	}
	q := url.QueryEscape(strings.TrimSpace(queryRest))
	return strings.ReplaceAll(trimmed, "{query}", q)
}

func expandHomeTilde(path string) string {
	trimmed := strings.TrimSpace(path)
	if trimmed == "~" || strings.HasPrefix(trimmed, "~/") {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			if trimmed == "~" {
				return home
			}
			return filepath.Join(home, trimmed[2:])
		}
	}
	return trimmed
}

func canonicalQuickJumpTarget(kind, target string) string {
	target = strings.TrimSpace(target)
	if target == "" {
		return ""
	}
	if kind == string(config.QuickJumpDir) || kind == string(config.QuickJumpWorktree) || kind == string(config.QuickJumpWorkspace) {
		target = expandHomeTilde(target)
		if cleaned := filepath.Clean(target); cleaned != "." {
			target = cleaned
		}
	}
	if kind == string(config.QuickJumpURL) {
		if parsed, err := url.Parse(target); err == nil {
			parsed.Scheme = strings.ToLower(parsed.Scheme)
			parsed.Host = strings.ToLower(parsed.Host)
			if parsed.Path == "/" && parsed.RawQuery == "" && parsed.Fragment == "" {
				parsed.Path = ""
			}
			target = parsed.String()
		}
	}
	return strings.ToLower(kind) + ":" + target
}

func safeQuickJumpURL(target string) bool {
	parsed, err := url.Parse(strings.TrimSpace(target))
	if err != nil {
		return false
	}
	scheme := strings.ToLower(parsed.Scheme)
	return scheme == "http" || scheme == "https"
}

func quickJumpIcon(kind string) string {
	switch kind {
	case "workspace":
		return "square.3.layers.3d"
	case "agent":
		return "person.crop.rectangle"
	case "dir", "worktree":
		return "folder"
	case "url":
		return "link"
	default:
		return "terminal"
	}
}

func bookmarkAliasMatches(b config.QuickJumpBookmark, alias string) bool {
	alias = strings.ToLower(strings.TrimSpace(alias))
	if alias == "" {
		return false
	}
	for _, candidate := range append([]string{b.ID, b.Name}, b.Tags...) {
		candidate = strings.ToLower(strings.TrimSpace(candidate))
		if candidate == alias || strings.HasPrefix(candidate, alias) {
			return true
		}
	}
	return false
}

func quickJumpBaseScore(kind string) int {
	switch kind {
	case "agent":
		return 1090
	case "workspace":
		return 1060
	case "dir", "worktree":
		return 1020
	case "url":
		return 1000
	default:
		return 980
	}
}

func quickJumpTargetKey(target QuickJumpTarget) string {
	return canonicalQuickJumpTarget(target.Kind, target.Target)
}

// BuildQuickJumpItems aggregates live Herdr workspaces/agents, configured quickjump.toml
// bookmarks (dirs, worktrees, URL templates), and listening ports under `#` / `＃`.
func BuildQuickJumpItems(state State, cfg config.ClavisConfig, rest string) []OmniboxItem {
	filterQuery := strings.TrimSpace(rest)
	tokens := strings.Fields(filterQuery)
	var candidates []OmniboxItem
	seen := make(map[string]int)

	add := func(item OmniboxItem) {
		if item.QuickJump == nil || strings.TrimSpace(item.QuickJump.Target) == "" {
			return
		}
		key := quickJumpTargetKey(*item.QuickJump)
		if key == "" {
			return
		}
		if previous, ok := seen[key]; ok {
			if item.Score > candidates[previous].Score || (candidates[previous].Subtitle == "" && item.Subtitle != "") {
				candidates[previous] = item
			}
			return
		}
		seen[key] = len(candidates)
		candidates = append(candidates, item)
	}

	// Live Herdr workspace and pane rows are already synced into State by the
	// console controller. Tags keep focused/active metadata searchable.
	for _, qt := range state.QuickJumpTargets {
		kind := strings.ToLower(strings.TrimSpace(qt.Kind))
		if kind == "" {
			kind = "agent"
		}
		qt.Kind = kind
		qt.Target = strings.TrimSpace(qt.Target)
		if qt.Target == "" {
			continue
		}
		keywords := append([]string{"jump", kind, qt.Target, qt.Title, qt.Subtitle}, qt.Tags...)
		base := quickJumpBaseScore(kind)
		for _, tag := range qt.Tags {
			if strings.EqualFold(strings.TrimSpace(tag), "focused") || strings.EqualFold(strings.TrimSpace(tag), "active") {
				base += 35
			}
		}
		copyTarget := qt
		add(OmniboxItem{
			ID:        "qj:" + firstNonEmptyQuickJumpID(qt.ID, kind+":"+qt.Target),
			Title:     firstNonEmptyQuickJumpID(qt.Title, qt.Target),
			Subtitle:  qt.Subtitle,
			KeyHint:   kind,
			Icon:      quickJumpIcon(kind),
			Keywords:  keywords,
			Kind:      ItemQuickJump,
			QuickJump: &copyTarget,
			Score:     base,
		})
	}

	// quickjump.toml bookmarks. A template bookmark treats its first query
	// token as the bookmark alias and URL-escapes only the trailing query.
	for _, b := range cfg.QuickJump.Bookmarks {
		kind := strings.ToLower(strings.TrimSpace(string(b.Kind)))
		if kind == "" {
			kind = string(config.QuickJumpDir)
		}
		if kind == string(config.QuickJumpURL) && !safeQuickJumpURL(strings.ReplaceAll(strings.TrimSpace(b.Target), "{query}", "query")) {
			continue
		}
		resolvedTarget := strings.TrimSpace(b.Target)
		scoreQuery := filterQuery
		if strings.Contains(resolvedTarget, "{query}") {
			queryRest := filterQuery
			if len(tokens) > 0 && bookmarkAliasMatches(b, tokens[0]) {
				queryRest = strings.Join(tokens[1:], " ")
				scoreQuery = tokens[0]
			}
			resolvedTarget = expandQuickJumpTemplate(resolvedTarget, queryRest)
		}
		if kind != string(config.QuickJumpURL) {
			resolvedTarget = expandHomeTilde(resolvedTarget)
		}
		if resolvedTarget == "" {
			continue
		}
		keywords := append([]string{b.ID, b.Name, b.Target, resolvedTarget, string(b.Kind), scoreQuery}, b.Tags...)
		base := quickJumpBaseScore(kind) - 20
		if b.Favorite {
			base += 140
		}
		qt := QuickJumpTarget{
			ID:       "bm:" + b.ID,
			Title:    firstNonEmptyQuickJumpID(b.Name, b.ID),
			Subtitle: resolvedTarget,
			Kind:     kind,
			Target:   resolvedTarget,
			Tags:     append([]string(nil), b.Tags...),
		}
		add(OmniboxItem{
			ID:        "qj:bm:" + firstNonEmptyQuickJumpID(b.ID, b.Name),
			Title:     qt.Title,
			Subtitle:  resolvedTarget,
			KeyHint:   b.Hotkey,
			Icon:      quickJumpIcon(kind),
			Keywords:  keywords,
			Kind:      ItemQuickJump,
			QuickJump: &qt,
			Score:     base,
		})
	}

	// Listening ports. Collapse duplicate observations by port and retain the
	// row with the most descriptive process/command.
	ports := make(map[int]PortEntry)
	for _, port := range state.ListeningPorts {
		if port.Port <= 0 || port.Port > 65535 {
			continue
		}
		if current, ok := ports[port.Port]; !ok || portEntryRichness(port) > portEntryRichness(current) {
			ports[port.Port] = port
		}
	}
	portNumbers := make([]int, 0, len(ports))
	for port := range ports {
		portNumbers = append(portNumbers, port)
	}
	sort.Ints(portNumbers)
	for _, number := range portNumbers {
		port := ports[number]
		portStr := fmt.Sprintf("%d", port.Port)
		target := fmt.Sprintf("http://127.0.0.1:%d", port.Port)
		process := firstNonEmptyQuickJumpID(port.Process, "listener")
		qt := QuickJumpTarget{
			ID:       "port:" + portStr,
			Title:    fmt.Sprintf("Port :%d · %s", port.Port, process),
			Subtitle: port.Command,
			Kind:     string(config.QuickJumpURL),
			Target:   target,
		}
		portSubtitle := target
		if strings.TrimSpace(port.Command) != "" {
			portSubtitle += " · " + strings.TrimSpace(port.Command)
		}
		add(OmniboxItem{
			ID:          "qj:port:" + portStr,
			Title:       qt.Title,
			Subtitle:    portSubtitle,
			Icon:        "bolt",
			Keywords:    []string{"port", portStr, port.Process, port.Command},
			Kind:        ItemQuickJump,
			QuickJump:   &qt,
			Port:        port.Port,
			PortPID:     port.PID,
			PortProcess: port.Process,
			Score:       980,
		})
	}

	if filterQuery == "" {
		sort.SliceStable(candidates, func(i, j int) bool {
			if candidates[i].Score != candidates[j].Score {
				return candidates[i].Score > candidates[j].Score
			}
			if strings.ToLower(candidates[i].Title) != strings.ToLower(candidates[j].Title) {
				return strings.ToLower(candidates[i].Title) < strings.ToLower(candidates[j].Title)
			}
			return candidates[i].ID < candidates[j].ID
		})
		return candidates
	}

	ranked := scoreCandidatesWithFrecency(candidates, filterQuery, state.FrecencyScores)
	if len(ranked) == 0 && len(tokens) > 1 {
		ranked = scoreCandidatesWithFrecency(candidates, tokens[0], state.FrecencyScores)
	}
	return ranked
}

func firstNonEmptyQuickJumpID(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

func portEntryRichness(port PortEntry) int {
	score := 0
	if strings.TrimSpace(port.Process) != "" {
		score += 2
	}
	if strings.TrimSpace(port.Command) != "" {
		score++
	}
	if port.PID > 0 {
		score++
	}
	return score
}
