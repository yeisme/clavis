package uiapp

import (
	"fmt"
	"sort"
	"strings"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/yeisme/clavis/pkg/core/agentsession"
	"github.com/yeisme/clavis/pkg/core/engine"
	"github.com/yeisme/clavis/pkg/core/host"
	"github.com/yeisme/clavis/pkg/core/i18n"
)

// Herdr status for the Agent tab, the Console Agents page and Quick Jump (#).
//
// Everything here is a pure function of data the discovery layer already
// returned (agentsession.Session, agentsession.HerdrWorkspace) and of the
// stable result codes of the gated control plane. The backend stays untouched:
// engine.QuickJumpTarget has no status field, so a row's status is composed
// into its title, subtitle and tags and into the order of the list. Every
// string that came from `herdr` passes through SanitizeDiagnosticText before
// it is shown.

// ----------------------------------------------------------------- clock --

var agentClockFn atomic.Pointer[func() time.Time]

// agentClock is the Agent controls' notion of now; tests replace it so that
// confirmation TTLs are decided without sleeping.
func agentClock() time.Time {
	if fn := agentClockFn.Load(); fn != nil {
		return (*fn)()
	}
	return time.Now()
}

// setAgentClockForTest swaps the Agent clock and returns the restore func.
func setAgentClockForTest(fn func() time.Time) func() {
	prev := agentClockFn.Load()
	agentClockFn.Store(&fn)
	return func() { agentClockFn.Store(prev) }
}

// agentConfirmTTL is how long "Confirm Send" / "Confirm launch" stays armed.
// A prompt that was armed and then forgotten must not be one click from a
// terminal minutes later.
const agentConfirmTTL = 12 * time.Second

// agentConfirmRemaining is what is left of a confirmation armed at armedAt.
func agentConfirmRemaining(armedAt, now time.Time) time.Duration {
	if armedAt.IsZero() {
		return 0
	}
	return max(agentConfirmTTL-now.Sub(armedAt), 0)
}

// --------------------------------------------------------------- statuses --

// herdrStatusLane classifies a raw `agent_status` of herdr into a lane. It
// mirrors the mapping of the discovery layer (spec §2.4) for the one place the
// UI sees a raw status: a workspace's aggregate status. Like discovery it reads
// "-" as "_" ("in-progress" is "in_progress"), and it is deliberately a
// superset of the statuses discovery maps to "needs a human": a workspace that
// says it needs one is urgent whichever spelling herdr used.
func herdrStatusLane(raw string) agentLaneKind {
	switch strings.ReplaceAll(strings.ToLower(strings.TrimSpace(raw)), "-", "_") {
	case "blocked", "awaiting_human", "needs_confirmation", "needs_human", "approval", "pending_review", "review":
		return agentLaneApproval
	case "working", "running", "active", "in_progress", "busy":
		return agentLaneRunning
	case "done", "stopped", "completed", "closed", "exited":
		return agentLaneDone
	case "idle", "waiting", "ready":
		return agentLaneWaiting
	}
	return agentLaneAll // unknown: no status to show
}

// agentStatusUnknown reports a Herdr pane whose status discovery could not map.
// It is not "waiting": nobody knows what it is doing, and the UI must not say so.
func agentStatusUnknown(s agentsession.Session) bool {
	return s.HerdrManaged && s.Status == agentsession.StatusUnknown && !s.PendingReview
}

// agentSessionStatusText is the status glyph and word of a session: its lane's,
// or "? Unknown" for a pane whose status is not known.
func agentSessionStatusText(s agentsession.Session) string {
	if agentStatusUnknown(s) {
		return i18n.T("agent.status.unknown")
	}
	return agentLaneStatusText(classifyAgentSessionLane(s))
}

// normalizeHerdrSessions keeps the invariant the Agent surfaces rely on: a Herdr
// pane that says it awaits a human is awaiting review. Discovery used to set
// both flags from the one status, so they never differed; a pane flagged
// awaiting_human on its own would otherwise read as merely "waiting" in every
// lane count, badge and Quick Jump row. The slice is the caller's own.
func normalizeHerdrSessions(sessions []agentsession.Session) []agentsession.Session {
	for i := range sessions {
		if sessions[i].HerdrManaged && sessions[i].AwaitingHuman && !sessions[i].PendingReview {
			sessions[i].PendingReview = true
		}
	}
	return sessions
}

// agentLaneRank orders lanes by how much they need the user: approval first.
func agentLaneRank(l agentLaneKind) int {
	switch l {
	case agentLaneApproval:
		return 0
	case agentLaneRunning:
		return 1
	case agentLaneWaiting:
		return 2
	case agentLaneDone:
		return 3
	}
	return 4
}

// agentLaneStatusText is the status glyph and word of a lane ("▲ Awaiting
// approval"). The glyph is part of the text, so a status is never colour alone.
func agentLaneStatusText(l agentLaneKind) string {
	switch l {
	case agentLaneApproval:
		return i18n.T("agent.status.approval")
	case agentLaneRunning:
		return i18n.T("agent.status.running")
	case agentLaneDone:
		return i18n.T("agent.status.done")
	case agentLaneWaiting:
		return i18n.T("agent.status.waiting")
	}
	return ""
}

// agentLaneKeywords are the words a lane answers to in a search, so that
// "#approval" finds the agents that need the user in either language: the
// English words always (they are the programmatic vocabulary), and the words of
// the current language when it is another one.
func agentLaneKeywords(l agentLaneKind) []string {
	var key string
	switch l {
	case agentLaneApproval:
		key = "agent.kw.approval"
	case agentLaneRunning:
		key = "agent.kw.running"
	case agentLaneDone:
		key = "agent.kw.done"
	case agentLaneWaiting:
		key = "agent.kw.waiting"
	default:
		return nil
	}
	return laneKeywordWords(key)
}

// agentUnknownKeywords are the words a pane of unknown status answers to.
func agentUnknownKeywords() []string { return laneKeywordWords("agent.kw.unknown") }

func laneKeywordWords(key string) []string {
	words := strings.Fields(i18n.TIn(i18n.English, key))
	if i18n.Current() != i18n.English {
		words = append(words, strings.Fields(i18n.T(key))...)
	}
	return words
}

// agentWorktreeLabel is the name of the directory a Herdr pane works in (the
// worktree) when it adds to the workspace label, e.g. the "herdr-console" of
// workspace "clavis". Discovery already reduces the cwd to its base name; it is
// reduced again and sanitized here because it is shown, never trusted.
func agentWorktreeLabel(s agentsession.Session) string {
	wt := safeAgentWorkspaceLabel(agentsession.Session{Workspace: s.Workspace})
	if wt == "" || strings.EqualFold(wt, strings.TrimSpace(s.WorkspaceLabel)) {
		return ""
	}
	return wt
}

// agentWhere is "workspace" or "workspace › worktree": where an agent lives.
func agentWhere(s agentsession.Session) string {
	where := safeAgentWorkspaceLabel(s)
	if wt := agentWorktreeLabel(s); wt != "" && wt != where {
		if where == "" {
			return wt
		}
		return where + " › " + wt
	}
	return where
}

// ------------------------------------------------------------- workspaces --

// herdrWorkspaceSummary is one Herdr workspace with what runs in it.
type herdrWorkspaceSummary struct {
	Workspace agentsession.HerdrWorkspace
	Panes     int
	Running   int
	Approval  int
	Waiting   int
	Done      int
	Focused   bool
	// Lane is the workspace's most urgent lane: that of its sessions when it has
	// any, else the lane of its own aggregate status (agentLaneAll when unknown).
	Lane agentLaneKind
}

// summarizeHerdrWorkspace counts the Herdr-managed sessions of ws by lane.
func summarizeHerdrWorkspace(ws agentsession.HerdrWorkspace, sessions []agentsession.Session) herdrWorkspaceSummary {
	sum := herdrWorkspaceSummary{Workspace: ws, Focused: ws.Focused, Lane: agentLaneAll}
	id := strings.TrimSpace(ws.WorkspaceID)
	managed := 0
	for _, s := range sessions {
		if !s.HerdrManaged || strings.TrimSpace(s.WorkspaceID) != id || id == "" {
			continue
		}
		managed++
		lane := classifyAgentSessionLane(s)
		switch lane {
		case agentLaneApproval:
			sum.Approval++
		case agentLaneRunning:
			sum.Running++
		case agentLaneDone:
			sum.Done++
		default:
			sum.Waiting++
		}
		if sum.Lane == agentLaneAll || agentLaneRank(lane) < agentLaneRank(sum.Lane) {
			sum.Lane = lane
		}
	}
	sum.Panes = max(ws.PaneCount, managed)
	if managed == 0 {
		sum.Lane = herdrStatusLane(ws.AgentStatus)
	}
	return sum
}

// workspaceSummaryText is the status line of a workspace: its urgent lane
// first, then its size and focus, e.g. "▲ 1 awaiting approval · ● 2 running ·
// 3 panes · focused".
func workspaceSummaryText(sum herdrWorkspaceSummary) string {
	var parts []string
	if sum.Approval > 0 {
		parts = append(parts, i18n.Tf("agent.ws.n_approval", sum.Approval))
	}
	if sum.Running > 0 {
		parts = append(parts, i18n.Tf("agent.ws.n_running", sum.Running))
	}
	if sum.Approval == 0 && sum.Running == 0 {
		switch {
		case sum.Waiting > 0:
			parts = append(parts, i18n.Tf("agent.ws.n_waiting", sum.Waiting))
		case sum.Done > 0:
			parts = append(parts, i18n.Tf("agent.ws.n_done", sum.Done))
		case sum.Lane != agentLaneAll:
			parts = append(parts, agentLaneStatusText(sum.Lane))
		}
	}
	switch {
	case sum.Panes == 1:
		parts = append(parts, i18n.T("agent.ws.pane_one"))
	case sum.Panes > 1:
		parts = append(parts, i18n.Tf("agent.ws.panes", sum.Panes))
	}
	if sum.Focused {
		parts = append(parts, i18n.T("agent.ws.focused"))
	}
	return strings.Join(parts, " · ")
}

// ------------------------------------------------------------ quick jump --

func quickJumpWorkspaceTarget(sum herdrWorkspaceSummary) (engine.QuickJumpTarget, bool) {
	id := strings.TrimSpace(sum.Workspace.WorkspaceID)
	if id == "" {
		return engine.QuickJumpTarget{}, false
	}
	label := agentsession.SanitizeDiagnosticText(strings.TrimSpace(sum.Workspace.Label))
	title := id
	if label != "" && label != id {
		title = label + " · " + id
	}
	subtitle := workspaceSummaryText(sum)
	if subtitle == "" {
		subtitle = i18n.T("agent.qj.workspace")
	}
	tags := compactStrings(append([]string{id, label, "herdr"}, agentLaneKeywords(sum.Lane)...))
	return engine.QuickJumpTarget{
		ID:       "ws:" + id,
		Title:    title,
		Subtitle: subtitle,
		Kind:     "workspace",
		Target:   id,
		Tags:     tags,
	}, true
}

func quickJumpAgentTarget(s agentsession.Session) (engine.QuickJumpTarget, bool) {
	pane := strings.TrimSpace(s.PaneID)
	if !s.HerdrManaged || pane == "" {
		return engine.QuickJumpTarget{}, false
	}
	lane := classifyAgentSessionLane(s)
	parts := []string{agentSessionStatusText(s), agentProviderLabel(s.Provider), agentWhere(s)}
	subtitle := joinNonEmptyStrings(parts, " · ")
	keywords := agentLaneKeywords(lane)
	if agentStatusUnknown(s) {
		keywords = agentUnknownKeywords()
	}
	title := agentsession.SanitizeDiagnosticText(strings.TrimSpace(s.Title))
	if title == "" {
		title = nonEmptyOr(s.AgentName, pane)
	}
	// Search tags are never shown, but they are still built from what herdr said:
	// the worktree is its base name, and names pass through the sanitizer.
	tags := compactStrings(append([]string{
		pane, s.WorkspaceID, agentsession.SanitizeDiagnosticText(s.WorkspaceLabel), agentWorktreeLabel(s),
		s.Provider, agentsession.SanitizeDiagnosticText(s.AgentName),
	}, keywords...))
	return engine.QuickJumpTarget{
		ID:       "pane:" + pane,
		Title:    fmt.Sprintf("%s · %s", title, pane),
		Subtitle: subtitle,
		Kind:     "agent",
		Target:   pane,
		Tags:     tags,
	}, true
}

// compactStrings drops blank entries: an empty search tag would match anything.
func compactStrings(in []string) []string {
	out := in[:0:0]
	for _, v := range in {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	return out
}

func joinNonEmptyStrings(parts []string, sep string) string {
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return strings.Join(out, sep)
}

type rankedQuickJump struct {
	target engine.QuickJumpTarget
	urgent bool // awaiting approval: floats to the top of the list
	lane   int
	order  int
}

// buildQuickJumpTargets composes the live Herdr rows of Quick Jump. Rows that
// need the user (awaiting approval) come first, so an empty "#" opens on them;
// the rest keep the established order — workspaces, then agents — with running
// before idle before done inside each group. The sort is stable.
func buildQuickJumpTargets(workspaces []agentsession.HerdrWorkspace, sessions []agentsession.Session) []engine.QuickJumpTarget {
	ranked := make([]rankedQuickJump, 0, len(workspaces)+len(sessions))
	for _, ws := range workspaces {
		sum := summarizeHerdrWorkspace(ws, sessions)
		if t, ok := quickJumpWorkspaceTarget(sum); ok {
			ranked = append(ranked, rankedQuickJump{t, sum.Approval > 0 || sum.Lane == agentLaneApproval, agentLaneRank(sum.Lane), len(ranked)})
		}
	}
	for _, s := range sessions {
		if t, ok := quickJumpAgentTarget(s); ok {
			lane := classifyAgentSessionLane(s)
			ranked = append(ranked, rankedQuickJump{t, lane == agentLaneApproval, agentLaneRank(lane), len(ranked)})
		}
	}
	sort.SliceStable(ranked, func(i, j int) bool {
		if ranked[i].urgent != ranked[j].urgent {
			return ranked[i].urgent
		}
		if ranked[i].urgent {
			// Among the urgent, agents (the panes to answer) lead their workspaces.
			if ki, kj := ranked[i].target.Kind == "agent", ranked[j].target.Kind == "agent"; ki != kj {
				return ki
			}
			return ranked[i].order < ranked[j].order
		}
		if ranked[i].target.Kind != ranked[j].target.Kind {
			return ranked[i].target.Kind == "workspace"
		}
		return ranked[i].lane < ranked[j].lane
	})
	out := make([]engine.QuickJumpTarget, len(ranked))
	for i, r := range ranked {
		out[i] = r.target
	}
	return out
}

// ----------------------------------------------------- control messages --

func hasHanRune(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Han, r) {
			return true
		}
	}
	return false
}

// agentResultDetail is the part of a control result worth showing after the
// localized sentence: the sanitized CLI error. The control plane's own fixed
// messages are Chinese; they are dropped outside the Chinese UI rather than
// leaked into it.
func agentResultDetail(res host.OperationResult, err error) string {
	detail := strings.TrimSpace(res.Message)
	if detail == "" && err != nil {
		detail = strings.TrimSpace(err.Error())
	}
	detail = agentsession.SanitizeDiagnosticText(detail)
	if !i18n.IsChinese() && hasHanRune(detail) {
		return ""
	}
	return detail
}

// agentControlMessage is the sentence the Agent controls show for the outcome
// of a gated operation. It is chosen by the result's stable Code, so the
// English UI reads English; unknown codes fall back to the sanitized detail.
func agentControlMessage(res host.OperationResult, err error) string {
	withDetail := func(key string) string {
		if detail := agentResultDetail(res, err); detail != "" {
			return i18n.Tf(key+"_detail", detail)
		}
		return i18n.T(key)
	}
	switch res.Code {
	case "confirmation_required":
		return i18n.T("agent.ctl.confirmation_required")
	case "secret_blocked":
		return i18n.T("agent.ctl.secret_blocked")
	case "target_not_found":
		return i18n.T("agent.ctl.target_not_found")
	case "target_verify_failed":
		return i18n.T("agent.ctl.target_verify_failed")
	case "send_outcome_unknown":
		return i18n.T("agent.ctl.send_outcome_unknown")
	case "send_in_progress":
		return i18n.T("agent.ctl.send_in_progress")
	case "invalid_send_request":
		return i18n.T("agent.ctl.invalid_send_request")
	case "invalid_target", "invalid_workspace", "invalid_state", "pane_missing":
		return i18n.T("agent.ctl.invalid_target")
	case "invalid_name":
		return i18n.T("agent.ctl.invalid_name")
	case "herdr_unavailable":
		return i18n.T("agent.ctl.herdr_unavailable")
	case "focus_timeout", "workspace_focus_timeout":
		return i18n.T("agent.ctl.focus_timeout")
	case "rename_timeout":
		return i18n.T("agent.ctl.rename_timeout")
	case "wait_timeout":
		return i18n.T("agent.ctl.wait_timeout")
	case "agent_start_timeout":
		return i18n.T("agent.ctl.start_timeout")
	case "disallowed_agent_cli":
		return i18n.T("agent.ctl.disallowed_agent_cli")
	case "start_in_progress":
		return i18n.T("agent.ctl.start_in_progress")
	case "session_not_found", "session_ambiguous":
		return i18n.T("agent.ctl.session_not_found")
	case "focus_failed", "workspace_focus_failed":
		return withDetail("agent.ctl.focus_failed")
	case "rename_failed":
		return withDetail("agent.ctl.rename_failed")
	case "agent_start_failed":
		return withDetail("agent.ctl.start_failed")
	case "wait_failed":
		return withDetail("agent.ctl.wait_failed")
	case "agent_read_failed":
		return i18n.T("agent.ctl.read_failed")
	}
	if res.State == host.StateUnknown {
		// Whatever the code, an operation that may or may not have happened is
		// never reported as "failed": a failure invites the retry the control
		// plane refuses to make for the user (spec §4.6).
		return i18n.T("agent.ctl.unknown_outcome")
	}
	if detail := agentResultDetail(res, err); detail != "" {
		return i18n.Tf("agent.ctl.failed_detail", detail)
	}
	return i18n.T("agent.ctl.failed")
}
