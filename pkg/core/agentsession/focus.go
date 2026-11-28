package agentsession

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/yeisme/clavis/pkg/core/host"
)

// Focuser can bring an agent session to the front.
type Focuser interface {
	Name() string
	Available(ctx context.Context) (bool, error)
	Focus(ctx context.Context, sessionID string) (host.OperationResult, error)
}

// PaneFocuser is an optional extension of Focuser for backends (such as Herdr)
// that already know the exact target pane ID and can focus it directly.
type PaneFocuser interface {
	FocusPane(ctx context.Context, paneID string) (host.OperationResult, error)
}

// CommandExecutor is the small process seam used by HerdrFocuser. Tests can
// provide a fake; production uses exec.LookPath and exec.CommandContext.
type CommandExecutor interface {
	LookPath(file string) (string, error)
	Output(ctx context.Context, path string, args ...string) ([]byte, error)
}

// NewCommandExecutor returns the standard OS process CommandExecutor.
func NewCommandExecutor() CommandExecutor { return osCommandExecutor{} }

type osCommandExecutor struct{}

func (osCommandExecutor) LookPath(file string) (string, error) { return exec.LookPath(file) }
func (osCommandExecutor) Output(ctx context.Context, path string, args ...string) ([]byte, error) {
	return exec.CommandContext(ctx, path, args...).Output()
}

// HerdrFocuser discovers herdr capability from the installed binary and its
// machine-readable agent list. It never treats binary presence alone as
// evidence that focus is supported.
type HerdrFocuser struct {
	executor CommandExecutor
}

func NewHerdrFocuser() *HerdrFocuser { return &HerdrFocuser{executor: osCommandExecutor{}} }
func NewHerdrFocuserWithExecutor(executor CommandExecutor) *HerdrFocuser {
	if executor == nil {
		executor = osCommandExecutor{}
	}
	return &HerdrFocuser{executor: executor}
}
func (h *HerdrFocuser) Name() string { return "herdr" }

func (h *HerdrFocuser) Available(ctx context.Context) (bool, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if h == nil || h.executor == nil {
		return false, nil
	}
	path, err := h.executor.LookPath("herdr")
	if err != nil || strings.TrimSpace(path) == "" {
		return false, nil
	}
	probeCtx, cancel := context.WithTimeout(ctx, 800*time.Millisecond)
	defer cancel()
	output, err := h.executor.Output(probeCtx, path, "agent", "list")
	if err != nil {
		return false, nil
	}
	if _, err := parseHerdrAgents(output); err != nil {
		return false, nil
	}
	return true, nil
}

func (h *HerdrFocuser) Focus(ctx context.Context, sessionID string) (host.OperationResult, error) {
	result := host.OperationResult{ObservedAt: time.Now()}
	if ctx == nil {
		ctx = context.Background()
	}
	if containsCLIControl(sessionID) || isUnsafeCLIIdentifier(strings.TrimSpace(sessionID)) {
		result.State, result.Code, result.Message, result.Retryable = host.StateFailed, "invalid_session", "无法聚焦该会话", false
		return result, errors.New("agentsession: unsafe session id")
	}
	if strings.TrimSpace(sessionID) == "" {
		result.State, result.Code, result.Message, result.Retryable = host.StateFailed, "invalid_session", "无法聚焦该会话", false
		return result, errors.New("agentsession: empty session id")
	}
	path, err := h.executor.LookPath("herdr")
	if err != nil || strings.TrimSpace(path) == "" {
		result.State, result.Code, result.Message, result.Retryable = host.StateFailed, "herdr_unavailable", "未检测到 herdr", false
		return result, nil
	}
	listCtx, cancel := context.WithTimeout(ctx, 800*time.Millisecond)
	output, err := h.executor.Output(listCtx, path, "agent", "list")
	cancel()
	if err != nil {
		result.State, result.Code, result.Message, result.Retryable = host.StateFailed, "agent_list_failed", "herdr 会话列表不可用", true
		return result, nil
	}
	agents, err := parseHerdrAgents(output)
	if err != nil {
		result.State, result.Code, result.Message, result.Retryable = host.StateFailed, "agent_list_invalid", "herdr 会话列表不可解析", false
		return result, nil
	}
	// Match the session identifier exactly, never as a substring.
	//
	// Substring matching sent the user to the wrong terminal: asking for
	// `session-abc` also matched `/tmp/session-abc-longer.jsonl`, focused that pane, and
	// reported "已跳转到该会话" — a false success, which is worse than an honest miss
	// because the user believes they are looking at the right window.
	//
	// herdr reports the session file, whose base name is either the bare id
	// (`<id>.jsonl`) or `<timestamp>_<id>.jsonl`, so the id matches when the base name
	// equals it or ends with `_<id>`. Anything else is a different session.
	var exact []HerdrAgent
	for _, agent := range agents {
		if sessionFileMatchesID(agent.AgentSession.Value, sessionID) {
			exact = append(exact, agent)
		}
	}
	switch len(exact) {
	case 0:
		result.State, result.Code, result.Message, result.Retryable = host.StateUnknown, "session_not_found", "未找到该会话的面板", false
		return result, nil
	case 1:
		// exactly one candidate — safe to focus
	default:
		// Two panes claim the same session id (e.g. the same session opened twice).
		// Picking one at random is how the wrong window gets focused, so refuse and
		// say so; the caller can fall back to copying the id.
		result.State, result.Code, result.Message, result.Retryable = host.StateUnknown, "session_ambiguous", "该会话在多个面板中打开，无法确定要跳转哪一个", false
		return result, nil
	}
	return h.focusResolvedPane(ctx, path, exact[0].PaneID)
}

// FocusPane brings a known Herdr pane ID directly to the front without fuzzy
// matching.
func (h *HerdrFocuser) FocusPane(ctx context.Context, paneID string) (host.OperationResult, error) {
	result := host.OperationResult{ObservedAt: time.Now()}
	if ctx == nil {
		ctx = context.Background()
	}
	paneID = strings.TrimSpace(paneID)
	if containsCLIControl(paneID) || isUnsafeCLIIdentifier(paneID) {
		result.State, result.Code, result.Message, result.Retryable = host.StateFailed, "invalid_target", "无法聚焦该面板", false
		return result, errors.New("agentsession: unsafe pane id")
	}
	if paneID == "" {
		result.State, result.Code, result.Message, result.Retryable = host.StateUnknown, "pane_missing", "未找到该会话的面板", false
		return result, nil
	}
	if h == nil || h.executor == nil {
		result.State, result.Code, result.Message, result.Retryable = host.StateFailed, "herdr_unavailable", "未检测到 herdr", false
		return result, nil
	}
	path, err := h.executor.LookPath("herdr")
	if err != nil || strings.TrimSpace(path) == "" {
		result.State, result.Code, result.Message, result.Retryable = host.StateFailed, "herdr_unavailable", "未检测到 herdr", false
		return result, nil
	}
	return h.focusResolvedPane(ctx, path, paneID)
}

func (h *HerdrFocuser) focusResolvedPane(ctx context.Context, herdrPath, paneID string) (host.OperationResult, error) {
	result := host.OperationResult{ObservedAt: time.Now()}
	if containsCLIControl(paneID) || isUnsafeCLIIdentifier(strings.TrimSpace(paneID)) {
		result.State, result.Code, result.Message, result.Retryable = host.StateFailed, "invalid_target", "无法聚焦该面板", false
		return result, errors.New("agentsession: unsafe pane id")
	}
	if strings.TrimSpace(paneID) == "" {
		result.State, result.Code, result.Message, result.Retryable = host.StateUnknown, "pane_missing", "未找到该会话的面板", false
		return result, nil
	}
	focusCtx, focusCancel := context.WithTimeout(ctx, 3*time.Second)
	_, focusErr := h.executor.Output(focusCtx, herdrPath, "agent", "focus", paneID)
	focusCancel()
	if focusErr != nil {
		result.State, result.Code, result.Message, result.Retryable = host.StateFailed, "focus_failed", "无法聚焦该会话", true
		return result, nil
	}
	result.State, result.Code, result.Message, result.Retryable = host.StateReady, "focused", "已跳转到该会话", false
	return result, nil
}

// HerdrAgent describes one agent pane returned by `herdr agent list`.
type HerdrAgent struct {
	Agent            string `json:"agent"`
	DisplayAgent     string `json:"display_agent"`
	Name             string `json:"name"`
	AgentStatus      string `json:"agent_status"`
	StatusReason     string `json:"status_reason,omitempty"`
	PaneID           string `json:"pane_id"`
	TabID            string `json:"tab_id"`
	WorkspaceID      string `json:"workspace_id"`
	WorkspaceLabel   string `json:"workspace_label,omitempty"`
	WorkspacePath    string `json:"workspace_path,omitempty"`
	WorkspaceNumber  int    `json:"workspace_number,omitempty"`
	PaneCount        int    `json:"pane_count,omitempty"`
	TabCount         int    `json:"tab_count,omitempty"`
	ActiveTabID      string `json:"active_tab_id,omitempty"`
	CWD              string `json:"cwd"`
	ForegroundCWD    string `json:"foreground_cwd"`
	TerminalTitle    string `json:"terminal_title_stripped"`
	PaneTitle        string `json:"pane_title,omitempty"`
	Focused          bool   `json:"focused"`
	InteractiveReady bool   `json:"interactive_ready"`
	StateChangeSeq   int64  `json:"state_change_seq"`
	CurrentAction    string `json:"current_action,omitempty"`
	ResultLine       string `json:"result_line,omitempty"`
	LastMessage      string `json:"last_message,omitempty"`
	LastActivity     string `json:"last_activity_at,omitempty"`
	UpdatedAt        string `json:"updated_at,omitempty"`
	PendingReview    bool   `json:"pending_review,omitempty"`
	AwaitingHuman    bool   `json:"awaiting_human,omitempty"`
	AgentSession     struct {
		Agent  string `json:"agent"`
		Kind   string `json:"kind"`
		Source string `json:"source"`
		Value  string `json:"value"`
	} `json:"agent_session"`
}

// HerdrWorkspace describes one workspace returned by `herdr workspace list`.
type HerdrWorkspace struct {
	WorkspaceID   string   `json:"workspace_id"`
	Label         string   `json:"label"`
	Name          string   `json:"name,omitempty"`
	Path          string   `json:"path,omitempty"`
	CWD           string   `json:"cwd,omitempty"`
	Number        int      `json:"number"`
	AgentStatus   string   `json:"agent_status"`
	CurrentAction string   `json:"current_action,omitempty"`
	PendingReview bool     `json:"pending_review,omitempty"`
	AwaitingHuman bool     `json:"awaiting_human,omitempty"`
	Focused       bool     `json:"focused"`
	PaneCount     int      `json:"pane_count"`
	TabCount      int      `json:"tab_count"`
	ActiveTabID   string   `json:"active_tab_id"`
	ActivePaneID  string   `json:"active_pane_id,omitempty"`
	PaneIDs       []string `json:"pane_ids,omitempty"`
}

func parseHerdrAgents(data []byte) ([]HerdrAgent, error) {
	var envelope struct {
		Agents []json.RawMessage `json:"agents"`
		Data   []json.RawMessage `json:"data"`
		Result struct {
			Agents []json.RawMessage `json:"agents"`
			Data   []json.RawMessage `json:"data"`
		} `json:"result"`
	}
	var rawList []json.RawMessage
	if err := json.Unmarshal(data, &rawList); err == nil && rawList != nil {
		return decodeHerdrAgents(rawList)
	}
	if err := json.Unmarshal(data, &envelope); err != nil {
		return nil, fmt.Errorf("herdr agent list: %w", err)
	}
	if envelope.Result.Agents != nil {
		return decodeHerdrAgents(envelope.Result.Agents)
	}
	if envelope.Result.Data != nil {
		return decodeHerdrAgents(envelope.Result.Data)
	}
	if envelope.Agents != nil {
		return decodeHerdrAgents(envelope.Agents)
	}
	if envelope.Data != nil {
		return decodeHerdrAgents(envelope.Data)
	}
	return nil, errors.New("herdr agent list: missing agents")
}

func decodeHerdrAgents(rawList []json.RawMessage) ([]HerdrAgent, error) {
	items := make([]HerdrAgent, 0, len(rawList))
	for _, raw := range rawList {
		var agent HerdrAgent
		if err := json.Unmarshal(raw, &agent); err != nil {
			return nil, fmt.Errorf("herdr agent list item: %w", err)
		}
		var fields map[string]json.RawMessage
		if json.Unmarshal(raw, &fields) == nil {
			normalizeHerdrAgent(&agent, fields)
		}
		items = append(items, agent)
	}
	return items, nil
}

func normalizeHerdrAgent(agent *HerdrAgent, fields map[string]json.RawMessage) {
	if agent.AgentStatus == "" {
		agent.AgentStatus = rawString(fields, "status", "state", "agent_state")
	}
	if agent.CurrentAction == "" {
		agent.CurrentAction = rawString(fields, "currentAction", "active_action", "activeAction")
	}
	if agent.ResultLine == "" {
		agent.ResultLine = rawString(fields, "result", "resultLine", "last_result", "summary")
	}
	if agent.LastMessage == "" {
		agent.LastMessage = rawString(fields, "lastMessage", "message", "output_summary")
	}
	if agent.LastActivity == "" {
		agent.LastActivity = rawString(fields, "updatedAt", "lastActivityAt", "last_activity")
	}
	if agent.WorkspaceLabel == "" {
		agent.WorkspaceLabel = rawString(fields, "workspace_name", "workspaceLabel")
	}
	if agent.WorkspacePath == "" {
		agent.WorkspacePath = rawString(fields, "workspacePath", "workspace_cwd")
	}
	if agent.PaneTitle == "" {
		agent.PaneTitle = rawString(fields, "pane_title_stripped", "title")
	}
	agent.PendingReview = agent.PendingReview || rawBool(fields, "pendingReview", "needs_review", "needs_confirmation")
	agent.AwaitingHuman = agent.AwaitingHuman || rawBool(fields, "awaitingHuman", "needs_human", "awaiting_input")
	if rawSession, ok := fields["session"]; ok && strings.TrimSpace(agent.AgentSession.Value) == "" {
		var session struct {
			Agent  string `json:"agent"`
			Kind   string `json:"kind"`
			Source string `json:"source"`
			Value  string `json:"value"`
		}
		if json.Unmarshal(rawSession, &session) == nil {
			agent.AgentSession.Agent = firstNonEmpty(agent.AgentSession.Agent, session.Agent)
			agent.AgentSession.Kind = firstNonEmpty(agent.AgentSession.Kind, session.Kind)
			agent.AgentSession.Source = firstNonEmpty(agent.AgentSession.Source, session.Source)
			agent.AgentSession.Value = firstNonEmpty(agent.AgentSession.Value, session.Value)
		}
	}
}

func rawString(fields map[string]json.RawMessage, keys ...string) string {
	for _, key := range keys {
		if raw, ok := fields[key]; ok {
			var value string
			if json.Unmarshal(raw, &value) == nil && strings.TrimSpace(value) != "" {
				return strings.TrimSpace(value)
			}
		}
	}
	return ""
}

func rawBool(fields map[string]json.RawMessage, keys ...string) bool {
	for _, key := range keys {
		if raw, ok := fields[key]; ok {
			var value bool
			if json.Unmarshal(raw, &value) == nil && value {
				return true
			}
			var text string
			if json.Unmarshal(raw, &text) == nil && strings.EqualFold(strings.TrimSpace(text), "true") {
				return true
			}
		}
	}
	return false
}

func parseHerdrWorkspaces(data []byte) ([]HerdrWorkspace, error) {
	var rawList []json.RawMessage
	if err := json.Unmarshal(data, &rawList); err == nil && rawList != nil {
		return decodeHerdrWorkspaces(rawList)
	}
	var envelope struct {
		Workspaces []json.RawMessage `json:"workspaces"`
		Data       []json.RawMessage `json:"data"`
		Result     struct {
			Workspaces []json.RawMessage `json:"workspaces"`
			Data       []json.RawMessage `json:"data"`
		} `json:"result"`
	}
	if err := json.Unmarshal(data, &envelope); err != nil {
		return nil, fmt.Errorf("herdr workspace list: %w", err)
	}
	if envelope.Result.Workspaces != nil {
		return decodeHerdrWorkspaces(envelope.Result.Workspaces)
	}
	if envelope.Result.Data != nil {
		return decodeHerdrWorkspaces(envelope.Result.Data)
	}
	if envelope.Workspaces != nil {
		return decodeHerdrWorkspaces(envelope.Workspaces)
	}
	if envelope.Data != nil {
		return decodeHerdrWorkspaces(envelope.Data)
	}
	return nil, errors.New("herdr workspace list: missing workspaces")
}

func decodeHerdrWorkspaces(rawList []json.RawMessage) ([]HerdrWorkspace, error) {
	items := make([]HerdrWorkspace, 0, len(rawList))
	for _, raw := range rawList {
		var workspace HerdrWorkspace
		if err := json.Unmarshal(raw, &workspace); err != nil {
			return nil, fmt.Errorf("herdr workspace list item: %w", err)
		}
		var fields map[string]json.RawMessage
		if json.Unmarshal(raw, &fields) == nil {
			if workspace.WorkspaceID == "" {
				workspace.WorkspaceID = firstNonEmpty(rawString(fields, "id", "workspaceId"), workspace.WorkspaceID)
			}
			if workspace.Label == "" {
				workspace.Label = rawString(fields, "workspace_name", "workspaceLabel")
			}
			if workspace.Path == "" {
				workspace.Path = rawString(fields, "workspace_path", "workspacePath")
			}
			if workspace.CWD == "" {
				workspace.CWD = rawString(fields, "working_directory", "workspace_cwd")
			}
			if workspace.AgentStatus == "" {
				workspace.AgentStatus = rawString(fields, "status", "state")
			}
			workspace.PendingReview = workspace.PendingReview || rawBool(fields, "pendingReview", "needs_review")
			workspace.AwaitingHuman = workspace.AwaitingHuman || rawBool(fields, "awaitingHuman", "needs_human")
		}
		items = append(items, workspace)
	}
	return items, nil
}

// sessionFileMatchesID reports whether the herdr session file belongs to id exactly.
// Substring matching is deliberately rejected: it turned `session-abc` into a match for
// `session-abc-longer` and focused the wrong pane.
func sessionFileMatchesID(value, id string) bool {
	id = strings.TrimSpace(id)
	if id == "" {
		return false
	}
	base := filepath.Base(strings.TrimSpace(value))
	base = strings.TrimSuffix(base, ".jsonl")
	if base == id {
		return true
	}
	return strings.HasSuffix(base, "_"+id)
}
