package uiapp

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/yeisme/clavis/pkg/core/agentsession"
	"github.com/yeisme/clavis/pkg/core/config"
	"github.com/yeisme/clavis/pkg/core/engine"
	"github.com/yeisme/clavis/pkg/core/host"
	"github.com/yeisme/clavis/pkg/core/i18n"
)

func useChinese(t *testing.T) {
	t.Helper()
	prev := i18n.Current()
	t.Cleanup(func() { i18n.SetLanguage(prev) })
	i18n.SetLanguage(i18n.Chinese)
}

// herdrSessions is a fixture: one workspace with a running, an approval-blocked
// and a finished agent, and a second workspace that is idle.
func herdrFixtureSessions() []agentsession.Session {
	return []agentsession.Session{
		{ID: "s-1", Provider: "codex", Title: "Coder", AgentName: "coder", PaneID: "w4:p1", WorkspaceID: "w4", WorkspaceLabel: "clavis", Workspace: "herdr-console", Status: agentsession.StatusRunning, HerdrManaged: true},
		{ID: "s-2", Provider: "claude", Title: "Reviewer", AgentName: "reviewer", PaneID: "w4:p2", WorkspaceID: "w4", WorkspaceLabel: "clavis", Workspace: "clavis", Status: agentsession.StatusWaiting, PendingReview: true, HerdrManaged: true},
		{ID: "s-3", Provider: "pi", Title: "Novelist", AgentName: "novelist", PaneID: "w9:p1", WorkspaceID: "w9", WorkspaceLabel: "novels", Workspace: "novels", Status: agentsession.StatusStopped, HerdrManaged: true},
		{ID: "s-4", Provider: "agy", Title: "Idle one", AgentName: "idle", PaneID: "w9:p2", WorkspaceID: "w9", WorkspaceLabel: "novels", Workspace: "novels", Status: agentsession.StatusWaiting, HerdrManaged: true},
	}
}

func herdrFixtureWorkspaces() []agentsession.HerdrWorkspace {
	return []agentsession.HerdrWorkspace{
		{WorkspaceID: "w4", Label: "clavis", PaneCount: 2, Focused: true, AgentStatus: "blocked"},
		{WorkspaceID: "w9", Label: "novels", PaneCount: 2, AgentStatus: "idle"},
	}
}

// The control plane's status mapping is unexported, so the UI classifies a
// workspace's raw status itself. This is the drift detector: the same raw
// statuses go through real discovery and must land in the same lane. It covers
// the vocabulary discovery has always had; the spellings added since are a
// table of the UI's own below, because a discovery older than them maps those
// to "unknown" and this test must hold on either side of that change.
func TestHerdrStatusLaneAgreesWithDiscovery(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	statuses := []string{
		"working", "running", "active", "in_progress", "busy",
		"blocked", "awaiting_human", "needs_confirmation", "approval",
		"done", "stopped", "completed", "closed", "exited",
		"idle", "waiting", "ready",
	}
	var agents []string
	for i, st := range statuses {
		agents = append(agents, fmt.Sprintf(`{"agent":"codex","agent_session":{"value":"s-%d"},"agent_status":%q,"name":"a%d","pane_id":"w1:p%d","workspace_id":"w1"}`, i, st, i, i))
	}
	cli := &mockHerdrManageCLI{
		agents:  `{"result":{"agents":[` + strings.Join(agents, ",") + `]}}`,
		workspc: `{"result":{"workspaces":[{"workspace_id":"w1","label":"ws"}]}}`,
	}
	sessions, _ := agentsession.Discover(context.Background(), agentsession.Options{HerdrExecutor: cli})
	byPane := map[string]agentsession.Session{}
	for _, s := range sessions {
		if s.HerdrManaged {
			byPane[s.PaneID] = s
		}
	}
	for i, st := range statuses {
		s, ok := byPane[fmt.Sprintf("w1:p%d", i)]
		if !ok {
			t.Fatalf("discovery lost the pane for status %q", st)
		}
		if got, want := herdrStatusLane(st), classifyAgentSessionLane(s); got != want {
			t.Errorf("status %q: the UI classifies it as %q, discovery's session lands in %q", st, got, want)
		}
	}
}

// The spellings of herdr's status the UI reads on its own: case and padding, "-"
// for "_", and the "needs a human" family a workspace may report. A workspace
// that says it needs a human is urgent however it is spelled.
func TestHerdrStatusLaneReadsEverySpellingOfNeedsAHuman(t *testing.T) {
	for raw, want := range map[string]agentLaneKind{
		" WORKING ": agentLaneRunning, "In-Progress": agentLaneRunning,
		"Blocked": agentLaneApproval, "awaiting-human": agentLaneApproval, "needs-confirmation": agentLaneApproval,
		"needs_human": agentLaneApproval, "NEEDS-HUMAN": agentLaneApproval, "pending_review": agentLaneApproval,
		"pending-review": agentLaneApproval, "review": agentLaneApproval,
		"done": agentLaneDone, "Exited": agentLaneDone, "idle": agentLaneWaiting,
		"": agentLaneAll, "mystery": agentLaneAll,
	} {
		if got := herdrStatusLane(raw); got != want {
			t.Errorf("herdrStatusLane(%q) = %q, want %q", raw, got, want)
		}
	}
	// A workspace with no discovered sessions is judged by its own status — and a
	// "needs a human" one floats to the top of Quick Jump.
	ws := []agentsession.HerdrWorkspace{
		{WorkspaceID: "w1", Label: "calm", AgentStatus: "idle"},
		{WorkspaceID: "w2", Label: "stuck", AgentStatus: "needs-human"},
	}
	targets := buildQuickJumpTargets(ws, nil)
	if len(targets) != 2 || targets[0].ID != "ws:w2" {
		t.Fatalf("a workspace that needs a human must lead Quick Jump: %+v", targets)
	}
}

// Discovery used to set PendingReview and AwaitingHuman together for a Herdr pane.
// A pane flagged awaiting_human on its own must still read as awaiting review in
// every lane count, badge and Quick Jump row; other providers are not touched.
func TestNormalizeHerdrSessionsKeepsAwaitingHumanAndReviewTogether(t *testing.T) {
	in := []agentsession.Session{
		{ID: "a", HerdrManaged: true, AwaitingHuman: true, Status: agentsession.StatusWaiting},
		{ID: "b", HerdrManaged: true, AwaitingHuman: true, PendingReview: true, Status: agentsession.StatusWaiting},
		{ID: "c", HerdrManaged: true, Status: agentsession.StatusRunning},
		{ID: "d", Provider: "codex", AwaitingHuman: true, Status: agentsession.StatusWaiting}, // not a Herdr pane
	}
	out := normalizeHerdrSessions(in)
	want := map[string]agentLaneKind{"a": agentLaneApproval, "b": agentLaneApproval, "c": agentLaneRunning, "d": agentLaneWaiting}
	for _, s := range out {
		if got := classifyAgentSessionLane(s); got != want[s.ID] {
			t.Errorf("session %s lands in %q, want %q", s.ID, got, want[s.ID])
		}
	}
	// And the whole UI agrees with the counts: the workspace shows the approvals.
	for i := range out {
		out[i].WorkspaceID = "w1"
	}
	if sum := summarizeHerdrWorkspace(agentsession.HerdrWorkspace{WorkspaceID: "w1"}, out); sum.Approval != 2 {
		t.Fatalf("after normalization both flagged panes are approvals: %+v", sum)
	}
}

// A pane whose status discovery could not map is not "waiting": nobody knows
// what it is doing, and the UI must not say it is idle.
func TestAPaneOfUnknownStatusIsShownAsUnknownNotWaiting(t *testing.T) {
	useEnglish(t)
	s := agentsession.Session{ID: "s-9", Provider: "codex", Title: "Odd", PaneID: "w1:p9", WorkspaceID: "w1", WorkspaceLabel: "ws", HerdrManaged: true, Status: agentsession.StatusUnknown}
	if got := agentSessionStatusText(s); got != "? Unknown" {
		t.Fatalf("status text = %q", got)
	}
	tg, ok := quickJumpAgentTarget(s)
	if !ok || !strings.HasPrefix(tg.Subtitle, "? Unknown · ") || strings.Contains(tg.Subtitle, "Waiting") {
		t.Fatalf("Quick Jump row = %+v", tg)
	}
	if !containsFold(tg.Tags, "unknown") || containsFold(tg.Tags, "waiting") {
		t.Fatalf("an unknown pane answers to %v, want \"unknown\" and not \"waiting\"", tg.Tags)
	}
	// Known statuses keep their words; an awaiting pane is not "unknown".
	for _, known := range []agentsession.Session{
		{HerdrManaged: true, Status: agentsession.StatusWaiting},
		{HerdrManaged: true, Status: agentsession.StatusUnknown, PendingReview: true},
		{Provider: "codex", Status: agentsession.StatusUnknown}, // not a Herdr pane: not this surface's business
	} {
		if agentStatusUnknown(known) {
			t.Errorf("%+v read as unknown", known)
		}
	}
}

func TestSummarizeHerdrWorkspaceCountsLanes(t *testing.T) {
	sessions := append(herdrFixtureSessions(),
		agentsession.Session{ID: "local", Provider: "codex", WorkspaceID: "w4", Status: agentsession.StatusRunning}, // not Herdr-managed: not a pane of the workspace
	)
	ws := herdrFixtureWorkspaces()
	w4 := summarizeHerdrWorkspace(ws[0], sessions)
	if w4.Running != 1 || w4.Approval != 1 || w4.Waiting != 0 || w4.Done != 0 || w4.Panes != 2 || w4.Lane != agentLaneApproval || !w4.Focused {
		t.Errorf("w4 summary = %+v", w4)
	}
	w9 := summarizeHerdrWorkspace(ws[1], sessions)
	if w9.Done != 1 || w9.Waiting != 1 || w9.Lane != agentLaneWaiting || w9.Focused {
		t.Errorf("w9 summary = %+v (the most urgent lane of an idle and a done agent is waiting)", w9)
	}

	// A workspace with no sessions known falls back to its own aggregate status.
	bare := summarizeHerdrWorkspace(agentsession.HerdrWorkspace{WorkspaceID: "w7", PaneCount: 3, AgentStatus: "working"}, nil)
	if bare.Lane != agentLaneRunning || bare.Panes != 3 || bare.Running != 0 {
		t.Errorf("bare workspace summary = %+v", bare)
	}
	// An unnamed workspace never swallows sessions that have no workspace either.
	empty := summarizeHerdrWorkspace(agentsession.HerdrWorkspace{}, []agentsession.Session{{HerdrManaged: true, Status: agentsession.StatusRunning}})
	if empty.Running != 0 || empty.Panes != 0 {
		t.Errorf("a workspace without an id claimed sessions: %+v", empty)
	}
}

func TestWorkspaceSummaryTextEnglishAndChinese(t *testing.T) {
	useEnglish(t)
	for _, tc := range []struct {
		name string
		sum  herdrWorkspaceSummary
		want string
	}{
		{"urgent first, then size and focus", herdrWorkspaceSummary{Approval: 1, Running: 2, Panes: 3, Focused: true}, "▲ 1 awaiting approval · ● 2 running · 3 panes · focused"},
		{"idle", herdrWorkspaceSummary{Waiting: 1, Panes: 1}, "○ 1 waiting · 1 pane"},
		{"only finished", herdrWorkspaceSummary{Done: 2, Panes: 2}, "✓ 2 done · 2 panes"},
		{"no sessions: the workspace's own status", herdrWorkspaceSummary{Lane: agentLaneDone, Panes: 2}, "✓ Done · 2 panes"},
		{"nothing to say", herdrWorkspaceSummary{}, ""},
	} {
		if got := workspaceSummaryText(tc.sum); got != tc.want {
			t.Errorf("EN %s: %q, want %q", tc.name, got, tc.want)
		}
	}
	useChinese(t)
	if got, want := workspaceSummaryText(herdrWorkspaceSummary{Approval: 1, Panes: 3, Focused: true}), "▲ 1 待审批 · 3 个面板 · 当前聚焦"; got != want {
		t.Errorf("ZH summary = %q, want %q", got, want)
	}
}

// An empty "#" must open on what needs the user.
func TestBuildQuickJumpTargetsPutsApprovalFirst(t *testing.T) {
	useEnglish(t)
	targets := buildQuickJumpTargets(herdrFixtureWorkspaces(), herdrFixtureSessions())
	var ids []string
	for _, tg := range targets {
		ids = append(ids, tg.ID)
	}
	// Urgent: the agent that needs answering, then its workspace. The rest keep the
	// established order (workspaces, then agents), agents by running > waiting > done.
	want := []string{"pane:w4:p2", "ws:w4", "ws:w9", "pane:w4:p1", "pane:w9:p2", "pane:w9:p1"}
	if strings.Join(ids, " ") != strings.Join(want, " ") {
		t.Fatalf("order = %v, want %v", ids, want)
	}
	// The order is stable: the same input gives the same list.
	again := buildQuickJumpTargets(herdrFixtureWorkspaces(), herdrFixtureSessions())
	for i := range targets {
		if again[i].ID != targets[i].ID {
			t.Fatalf("an unchanged discovery reordered Quick Jump at %d: %s vs %s", i, again[i].ID, targets[i].ID)
		}
	}
	if len(buildQuickJumpTargets(nil, nil)) != 0 {
		t.Fatal("nothing discovered, nothing to jump to")
	}
}

func TestQuickJumpTargetsCarryStatusWhereAndSearchWords(t *testing.T) {
	useEnglish(t)
	byID := map[string]engine.QuickJumpTarget{}
	for _, tg := range buildQuickJumpTargets(herdrFixtureWorkspaces(), herdrFixtureSessions()) {
		byID[tg.ID] = tg
	}
	agent := byID["pane:w4:p2"]
	if agent.Kind != "agent" || agent.Target != "w4:p2" || agent.Title != "Reviewer · w4:p2" {
		t.Errorf("approval agent target = %+v", agent)
	}
	if want := "▲ Awaiting approval · Claude · clavis"; agent.Subtitle != want {
		t.Errorf("approval agent subtitle = %q, want %q", agent.Subtitle, want)
	}
	// The worktree is shown when it adds to the workspace label, and only then.
	if got := byID["pane:w4:p1"].Subtitle; got != "● Running · Codex · clavis › herdr-console" {
		t.Errorf("running agent subtitle = %q", got)
	}
	ws := byID["ws:w4"]
	if ws.Title != "clavis · w4" || ws.Kind != "workspace" || ws.Target != "w4" {
		t.Errorf("workspace target = %+v", ws)
	}
	if want := "▲ 1 awaiting approval · ● 1 running · 2 panes · focused"; ws.Subtitle != want {
		t.Errorf("workspace subtitle = %q, want %q", ws.Subtitle, want)
	}
	// "#approval" finds them: the status is a search word, not only a glyph.
	for _, id := range []string{"pane:w4:p2", "ws:w4"} {
		if !containsFold(byID[id].Tags, "approval") {
			t.Errorf("%s tags %v do not answer to \"approval\"", id, byID[id].Tags)
		}
	}
	if containsFold(byID["pane:w9:p1"].Tags, "approval") {
		t.Errorf("a finished agent answers to \"approval\": %v", byID["pane:w9:p1"].Tags)
	}
	for _, tg := range byID {
		for _, tag := range tg.Tags {
			if strings.TrimSpace(tag) == "" {
				t.Errorf("%s has an empty search tag: %q", tg.ID, tg.Tags)
			}
		}
		if hasHanRune(tg.Title + tg.Subtitle + strings.Join(tg.Tags, " ")) {
			t.Errorf("English UI target %s contains Chinese: %+v", tg.ID, tg)
		}
	}
}

func containsFold(list []string, want string) bool {
	for _, s := range list {
		if strings.EqualFold(s, want) {
			return true
		}
	}
	return false
}

func TestQuickJumpTargetsAreLocalizedInChinese(t *testing.T) {
	useChinese(t)
	byID := map[string]engine.QuickJumpTarget{}
	for _, tg := range buildQuickJumpTargets(herdrFixtureWorkspaces(), herdrFixtureSessions()) {
		byID[tg.ID] = tg
	}
	if got := byID["pane:w4:p2"].Subtitle; got != "▲ 待审批 · Claude · clavis" {
		t.Errorf("zh approval subtitle = %q", got)
	}
	// "#approval" and "#待审批" both find it, whichever language the UI is in.
	for _, word := range []string{"待审批", "approval"} {
		if !containsFold(byID["pane:w4:p2"].Tags, word) {
			t.Errorf("zh tags %v do not answer to %q", byID["pane:w4:p2"].Tags, word)
		}
	}
	state := engine.State{QuickJumpTargets: buildQuickJumpTargets(herdrFixtureWorkspaces(), herdrFixtureSessions())}
	for _, query := range []string{"approval", "待审批"} {
		found := false
		for _, it := range engine.BuildQuickJumpItems(state, config.ClavisConfig{}, query) {
			if it.QuickJump != nil && it.QuickJump.ID == "pane:w4:p2" {
				found = true
			}
		}
		if !found {
			t.Errorf("#%s does not find the agent that needs approval in the Chinese UI", query)
		}
	}
}

// Everything that came from `herdr` is shown only after sanitizing, and a
// workspace's raw agent_status is never printed.
func TestQuickJumpTargetsSanitizeWhatHerdrReturned(t *testing.T) {
	useEnglish(t)
	sessions := []agentsession.Session{{
		ID: "s-1", Provider: "codex", PaneID: "w1:p1", WorkspaceID: "w1", HerdrManaged: true, Status: agentsession.StatusRunning,
		Title:          "fix /Users/alice/src/app and sk-abcdefghijklmnop",
		WorkspaceLabel: "proj",
		Workspace:      "/Users/alice/src/worktrees/feature-x",
	}}
	workspaces := []agentsession.HerdrWorkspace{{WorkspaceID: "w1", Label: "proj /Users/alice/x", AgentStatus: "working <script>alert(1)</script>"}}
	for _, tg := range buildQuickJumpTargets(workspaces, sessions) {
		all := tg.Title + "|" + tg.Subtitle + "|" + strings.Join(tg.Tags, "|")
		for _, leak := range []string{"/Users/alice", "sk-abcdefghijklmnop", "<script>"} {
			if strings.Contains(all, leak) {
				t.Errorf("%s leaks %q: title=%q subtitle=%q tags=%q", tg.ID, leak, tg.Title, tg.Subtitle, tg.Tags)
			}
		}
		if tg.Kind == "agent" && !strings.Contains(tg.Subtitle, "feature-x") {
			t.Errorf("the worktree's base name is the part of the path worth showing: %q", tg.Subtitle)
		}
	}
}

// The whole chain: the composed rows go through the engine's `#` search. What
// the engine decides (the row order for an empty query) is not asserted here —
// buildQuickJumpTargets' own order is pinned by TestBuildQuickJumpTargetsPutsApprovalFirst.
// What the UI owns is asserted: every Herdr row survives, each carries its
// status, and "#approval" finds the rows that need the user and only those.
//
// Integration note: the engine ranks live Herdr rows with one Score. If it
// breaks ties alphabetically for an empty query, the approval-first order that
// buildQuickJumpTargets emits does not reach the list; honoring input order for
// equal scores (or a per-target priority) would carry it through.
func TestQuickJumpHashFindsHerdrRowsByStatus(t *testing.T) {
	useEnglish(t)
	targets := buildQuickJumpTargets(herdrFixtureWorkspaces(), herdrFixtureSessions())
	state := engine.State{QuickJumpTargets: targets}

	live := map[string]engine.OmniboxItem{}
	for _, it := range engine.BuildQuickJumpItems(state, config.ClavisConfig{}, "") {
		if it.QuickJump != nil && (it.QuickJump.Kind == "agent" || it.QuickJump.Kind == "workspace") {
			live[it.QuickJump.ID] = it
		}
	}
	if len(live) != len(targets) {
		t.Fatalf("# lists %d of the %d Herdr rows", len(live), len(targets))
	}
	for id, it := range live {
		if want := targetsByID(targets)[id].Subtitle; want == "" || !strings.Contains(it.Subtitle, want) {
			t.Errorf("%s: the row shows subtitle %q, want it to carry the status %q", id, it.Subtitle, want)
		}
	}

	found := map[string]bool{}
	for _, it := range engine.BuildQuickJumpItems(state, config.ClavisConfig{}, "approval") {
		if it.QuickJump != nil {
			found[it.QuickJump.ID] = true
		}
	}
	if !found["pane:w4:p2"] || !found["ws:w4"] {
		t.Fatalf("#approval must find the agent that needs approval and its workspace; found %v", found)
	}
	for _, id := range []string{"pane:w9:p1", "pane:w4:p1", "ws:w9"} {
		if found[id] {
			t.Errorf("#approval found %s, which needs no approval", id)
		}
	}
}

func targetsByID(targets []engine.QuickJumpTarget) map[string]engine.QuickJumpTarget {
	out := make(map[string]engine.QuickJumpTarget, len(targets))
	for _, tg := range targets {
		out[tg.ID] = tg
	}
	return out
}

func TestAgentControlMessageIsLocalizedByCode(t *testing.T) {
	codes := []string{
		"confirmation_required", "secret_blocked", "target_not_found", "target_verify_failed", "send_outcome_unknown",
		"send_in_progress", "invalid_send_request", "invalid_target", "invalid_workspace", "invalid_state", "invalid_name", "pane_missing",
		"herdr_unavailable", "focus_timeout", "workspace_focus_timeout", "rename_timeout", "wait_timeout", "disallowed_agent_cli",
		"start_in_progress", "session_not_found", "session_ambiguous", "focus_failed", "workspace_focus_failed", "rename_failed",
		"agent_start_failed", "agent_start_timeout", "wait_failed", "agent_read_failed", "a_code_nobody_knows",
	}
	// The backend's fixed messages are Chinese whatever the UI language is.
	backend := host.OperationResult{State: host.StateFailed, Message: "需要明确点击确认才能向 Agent 发送指令"}
	for _, code := range codes {
		res := backend
		res.Code = code
		useEnglish(t)
		en := agentControlMessage(res, errors.New("boom"))
		if strings.TrimSpace(en) == "" || hasHanRune(en) {
			t.Errorf("EN %s: %q must be non-empty English", code, en)
		}
		useChinese(t)
		zh := agentControlMessage(res, errors.New("boom"))
		if !hasHanRune(zh) {
			t.Errorf("ZH %s: %q must be Chinese", code, zh)
		}
	}
}

func TestAgentControlMessageDetail(t *testing.T) {
	useEnglish(t)
	// An English CLI error is shown after the sentence, sanitized.
	res := host.OperationResult{Code: "focus_failed", Message: "exit status 1: no such pane /Users/alice/.herdr/x sk-abcdefghijklmnop"}
	got := agentControlMessage(res, nil)
	if !strings.HasPrefix(got, "Could not focus the pane: ") || strings.Contains(got, "/Users/alice") || strings.Contains(got, "sk-abcdefghijklmnop") {
		t.Errorf("detail = %q: want the sentence, then the CLI error with the path and token redacted", got)
	}
	// A Chinese detail is not shown to an English reader; the sentence stands alone.
	res = host.OperationResult{Code: "focus_failed", Message: "无法聚焦该会话"}
	if got := agentControlMessage(res, nil); got != "Could not focus the pane." {
		t.Errorf("Chinese detail in the English UI: %q", got)
	}
	// An unknown code with Chinese text is generic in English, never the Chinese text.
	if got := agentControlMessage(host.OperationResult{Code: "weird", Message: "出错了"}, nil); got != "The action failed." {
		t.Errorf("unknown code, Chinese message, English UI: %q", got)
	}
	// An unknown code with an English message passes it on, sanitized.
	if got := agentControlMessage(host.OperationResult{Code: "weird", Message: "boom at /Users/alice/x"}, nil); strings.Contains(got, "/Users/alice") || !strings.HasPrefix(got, "The action failed: boom") {
		t.Errorf("unknown code, English message: %q", got)
	}
	useChinese(t)
	if got := agentControlMessage(host.OperationResult{Code: "focus_failed", Message: "无法聚焦该会话"}, nil); got != "无法聚焦该面板：无法聚焦该会话" {
		t.Errorf("Chinese detail in the Chinese UI: %q", got)
	}
}

func TestAgentWhereShowsTheWorktreeOnlyWhenItAdds(t *testing.T) {
	for _, tc := range []struct {
		name string
		s    agentsession.Session
		want string
	}{
		{"worktree differs from the workspace label", agentsession.Session{WorkspaceLabel: "clavis", Workspace: "herdr-console"}, "clavis › herdr-console"},
		{"same name, any case", agentsession.Session{WorkspaceLabel: "Clavis", Workspace: "clavis"}, "Clavis"},
		{"no label: the directory name stands in", agentsession.Session{Workspace: "/Users/alice/work/tree"}, "tree"},
		{"nothing known", agentsession.Session{}, ""},
	} {
		if got := agentWhere(tc.s); got != tc.want {
			t.Errorf("%s: agentWhere = %q, want %q", tc.name, got, tc.want)
		}
	}
}
