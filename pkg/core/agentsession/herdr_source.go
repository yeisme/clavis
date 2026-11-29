package agentsession

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/yeisme/clavis/pkg/core/host"
)

// HerdrClient provides read-only access to the local `herdr` daemon CLI
// (workspaces, live agent panes, and terminal output snapshots).
type HerdrClient struct {
	executor CommandExecutor
}

// NewHerdrClient creates a HerdrClient backed by the system PATH `herdr`.
func NewHerdrClient() *HerdrClient {
	return &HerdrClient{executor: osCommandExecutor{}}
}

// NewHerdrClientWithExecutor creates a HerdrClient using a custom CommandExecutor.
func NewHerdrClientWithExecutor(executor CommandExecutor) *HerdrClient {
	if executor == nil {
		executor = osCommandExecutor{}
	}
	return &HerdrClient{executor: executor}
}

func (c *HerdrClient) resolveBinary() (string, bool) {
	if c == nil || c.executor == nil {
		return "", false
	}
	path, err := c.executor.LookPath("herdr")
	if err != nil || strings.TrimSpace(path) == "" {
		return "", false
	}
	return path, true
}

// ListWorkspaces queries `herdr workspace list`.
func (c *HerdrClient) ListWorkspaces(ctx context.Context) ([]HerdrWorkspace, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	path, ok := c.resolveBinary()
	if !ok {
		return nil, fmt.Errorf("herdr binary not found")
	}
	callCtx, cancel := context.WithTimeout(ctx, 800*time.Millisecond)
	defer cancel()
	out, err := c.executor.Output(callCtx, path, "workspace", "list")
	if err != nil {
		return nil, sanitizeHerdrError(err)
	}
	return parseHerdrWorkspaces(out)
}

// ListAgents queries `herdr agent list`.
func (c *HerdrClient) ListAgents(ctx context.Context) ([]HerdrAgent, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	path, ok := c.resolveBinary()
	if !ok {
		return nil, fmt.Errorf("herdr binary not found")
	}
	callCtx, cancel := context.WithTimeout(ctx, 800*time.Millisecond)
	defer cancel()
	out, err := c.executor.Output(callCtx, path, "agent", "list")
	if err != nil {
		return nil, sanitizeHerdrError(err)
	}
	return parseHerdrAgents(out)
}

// ReadOutput reads recent unwrapped terminal output from a Herdr pane or agent
// name and returns ANSI-stripped, secret-redacted multiline Markdown-safe text.
func (c *HerdrClient) ReadOutput(ctx context.Context, target string, lines int) (string, host.OperationResult, error) {
	res := host.OperationResult{ObservedAt: time.Now()}
	if ctx == nil {
		ctx = context.Background()
	}
	if containsCLIControl(target) {
		res.State, res.Code, res.Message, res.Retryable = host.StateFailed, "invalid_target", "目标 Agent 面板标识含有控制字符", false
		return "", res, fmt.Errorf("agentsession: control character in read target")
	}
	target = strings.TrimSpace(target)
	if target == "" {
		res.State, res.Code, res.Message = host.StateFailed, "invalid_target", "缺少目标 Agent 面板"
		return "", res, fmt.Errorf("agentsession: empty read target")
	}
	if isUnsafeCLIIdentifier(target) {
		res.State, res.Code, res.Message, res.Retryable = host.StateFailed, "invalid_target", "目标 Agent 面板标识无效", false
		return "", res, fmt.Errorf("agentsession: unsafe read target")
	}
	if lines <= 0 || lines > 200 {
		lines = 60
	}
	path, ok := c.resolveBinary()
	if !ok {
		res.State, res.Code, res.Message = host.StateFailed, "herdr_unavailable", "未检测到 herdr"
		return "", res, fmt.Errorf("herdr binary not found")
	}
	callCtx, cancel := context.WithTimeout(ctx, 1200*time.Millisecond)
	defer cancel()
	out, err := c.executor.Output(callCtx, path,
		"agent", "read", target,
		"--source", "recent-unwrapped",
		"--lines", fmt.Sprintf("%d", lines),
		"--format", "text",
	)
	if err != nil {
		if callCtx.Err() == context.DeadlineExceeded {
			res.State, res.Code, res.Message, res.Retryable = host.StateUnknown, "agent_read_timeout", "读取终端输出超时，状态未知", false
			return "", res, sanitizeHerdrError(err)
		}
		res.State, res.Code, res.Message, res.Retryable = host.StateFailed, "agent_read_failed", "无法读取终端输出", true
		return "", res, sanitizeHerdrError(err)
	}
	rawText := extractHerdrReadText(out)
	// The CLI line count is intentionally separate from the UI display budget.
	// A caller may request 200 lines, while the rendered payload remains bounded
	// to the same 180-line/20 KiB contract used by every provider.
	sanitized, _ := SanitizeMultilineOutput(rawText, 180, 20<<10)
	res.State, res.Code = host.StateReady, "ok"
	return sanitized, res, nil
}

type sanitizedHerdrError struct {
	cause   error
	message string
}

func (e sanitizedHerdrError) Error() string { return e.message }
func (e sanitizedHerdrError) Unwrap() error { return e.cause }

func sanitizeHerdrError(err error) error {
	if err == nil {
		return nil
	}
	return sanitizedHerdrError{cause: err, message: SanitizeDiagnosticText(err.Error())}
}

func extractHerdrReadText(data []byte) string {
	trimmed := strings.TrimSpace(string(data))
	if strings.HasPrefix(trimmed, "{") {
		var env struct {
			Text    string `json:"text"`
			Content string `json:"content"`
			Output  string `json:"output"`
			Result  struct {
				Text    string `json:"text"`
				Content string `json:"content"`
				Output  string `json:"output"`
			} `json:"result"`
		}
		if json.Unmarshal([]byte(trimmed), &env) == nil {
			for _, candidate := range []string{env.Result.Text, env.Result.Content, env.Result.Output, env.Text, env.Content, env.Output} {
				if strings.TrimSpace(candidate) != "" {
					return candidate
				}
			}
		}
	}
	return string(data)
}

func shouldDiscoverHerdr(opts Options) bool {
	return opts.HerdrExecutor != nil
}

func discoverHerdr(ctx context.Context, opts Options) ([]Session, []Diagnostic) {
	if ctx == nil {
		ctx = context.Background()
	}
	budget := opts.ProviderTimeout
	if budget <= 0 || budget > 500*time.Millisecond {
		budget = 500 * time.Millisecond
	}
	discoverCtx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	ctx = discoverCtx
	client := NewHerdrClientWithExecutor(opts.HerdrExecutor)
	if _, ok := client.resolveBinary(); !ok {
		return nil, nil
	}
	// Workspace and pane discovery are independent daemon reads. Run them in
	// parallel so the aggregate stays within the caller's 500 ms provider
	// budget instead of spending that budget serially on two CLI calls.
	type workspaceResult struct {
		items []HerdrWorkspace
		err   error
	}
	agentCh := make(chan struct {
		items []HerdrAgent
		err   error
	}, 1)
	workspaceCh := make(chan workspaceResult, 1)
	go func() {
		items, err := client.ListAgents(ctx)
		agentCh <- struct {
			items []HerdrAgent
			err   error
		}{items, err}
	}()
	go func() {
		items, err := client.ListWorkspaces(ctx)
		workspaceCh <- workspaceResult{items: items, err: err}
	}()

	var agents []HerdrAgent
	var agentErr error
	var workspaces []HerdrWorkspace
	var workspaceErr error
	agentReceived := false
	workspaceReceived := false
	for !agentReceived {
		select {
		case result := <-agentCh:
			agents, agentErr = result.items, result.err
			agentReceived = true
		case result := <-workspaceCh:
			workspaces, workspaceErr = result.items, result.err
			workspaceReceived = true
		case <-ctx.Done():
			// Prefer an already completed agent read over the shared deadline.
			// Workspace metadata is best-effort, so a slow workspace command must
			// not discard useful Agent rows that arrived within the budget.
			select {
			case result := <-agentCh:
				agents, agentErr = result.items, result.err
				agentReceived = true
			default:
				return nil, []Diagnostic{{Provider: "herdr", Code: "timeout", Message: "herdr daemon discovery timed out"}}
			}
		}
	}
	if agentErr != nil {
		code := "unavailable"
		if ctx.Err() == context.DeadlineExceeded || errors.Is(agentErr, context.DeadlineExceeded) {
			code = "timeout"
		}
		return nil, []Diagnostic{{Provider: "herdr", Code: code, Message: "herdr daemon unreachable or list failed"}}
	}
	if !workspaceReceived {
		select {
		case result := <-workspaceCh:
			workspaces, workspaceErr = result.items, result.err
			workspaceReceived = true
		case <-ctx.Done():
			workspaceErr = context.DeadlineExceeded
		}
	}
	wsLabels := make(map[string]string, len(workspaces))
	workspaceByID := make(map[string]HerdrWorkspace, len(workspaces))
	for _, ws := range workspaces {
		id := strings.TrimSpace(ws.WorkspaceID)
		if id == "" {
			continue
		}
		workspaceByID[id] = ws
		if label := herdrWorkspaceLabel(ws); label != "" {
			wsLabels[id] = label
		}
	}
	var diagnostics []Diagnostic
	// Workspace metadata is best-effort. Agent panes remain useful when a
	// daemon revision does not expose workspace listing or it is shutting down,
	// while the partial failure remains visible to the aggregate caller.
	if workspaceErr != nil {
		code := "unavailable"
		if ctx.Err() == context.DeadlineExceeded || errors.Is(workspaceErr, context.DeadlineExceeded) {
			code = "timeout"
		}
		diagnostics = append(diagnostics, Diagnostic{Provider: "herdr.workspace", Code: code, Message: "herdr workspace metadata unavailable"})
	}

	now := time.Now()
	if opts.Now != nil {
		now = opts.Now()
	}
	out := make([]Session, 0, len(agents))
	for _, a := range agents {
		if ws, ok := workspaceByID[strings.TrimSpace(a.WorkspaceID)]; ok {
			if a.AgentStatus == "" {
				a.AgentStatus = ws.AgentStatus
			}
			a.PendingReview = a.PendingReview || ws.PendingReview
			a.AwaitingHuman = a.AwaitingHuman || ws.AwaitingHuman
			if a.WorkspaceLabel == "" {
				a.WorkspaceLabel = herdrWorkspaceLabel(ws)
			}
			if a.WorkspacePath == "" {
				a.WorkspacePath = firstNonEmpty(ws.Path, ws.CWD)
			}
			if a.WorkspaceNumber == 0 {
				a.WorkspaceNumber = ws.Number
			}
			if a.PaneCount == 0 {
				a.PaneCount = ws.PaneCount
			}
			if a.TabCount == 0 {
				a.TabCount = ws.TabCount
			}
			if a.ActiveTabID == "" {
				a.ActiveTabID = ws.ActiveTabID
			}
		}
		out = append(out, sessionFromHerdrAgent(a, wsLabels, now))
	}
	return out, diagnostics
}

func sessionFromHerdrAgent(a HerdrAgent, wsLabels map[string]string, now time.Time) Session {
	provider := strings.ToLower(strings.TrimSpace(a.Agent))
	if provider == "" {
		provider = strings.ToLower(strings.TrimSpace(a.AgentSession.Agent))
	}
	if provider == "" {
		provider = "herdr"
	}

	id := extractHerdrSessionID(a.AgentSession.Value, a.PaneID)
	cwd := strings.TrimSpace(a.ForegroundCWD)
	if cwd == "" {
		cwd = strings.TrimSpace(a.CWD)
	}
	workspaceID := strings.TrimSpace(a.WorkspaceID)
	wsBase := basename(cwd)
	wsLabel := strings.TrimSpace(a.WorkspaceLabel)
	if wsLabel == "" {
		wsLabel = wsLabels[workspaceID]
	}
	if wsLabel == "" {
		wsLabel = wsBase
	}

	title := herdrAgentTitle(a, wsLabel, provider)
	status, pendingByStatus := mapHerdrAgentStatus(a.AgentStatus)
	pendingReview := a.PendingReview || pendingByStatus
	awaitingHuman := a.AwaitingHuman || pendingByStatus
	if pendingReview || awaitingHuman {
		status = StatusWaiting
	}
	currentAction := sanitizeMessage(firstNonEmpty(a.CurrentAction, a.StatusReason))
	resultLine := sanitizeMessage(a.ResultLine)
	lastMessage := sanitizeMessage(a.LastMessage)
	if resultLine == "" {
		resultLine = lastMessage
	}
	if status == StatusRunning {
		currentAction = "Active in " + firstNonEmpty(wsLabel, a.PaneID, "workspace")
	} else if pendingReview || awaitingHuman {
		currentAction = "Waiting for confirmation in " + firstNonEmpty(a.PaneID, wsLabel)
	}
	lastActivity := parseHerdrTime(firstNonEmpty(a.LastActivity, a.UpdatedAt))
	if lastActivity.IsZero() {
		lastActivity = now
	}
	workspacePath := strings.TrimSpace(a.WorkspacePath)
	if workspacePath == "" {
		workspacePath = cwd
	}
	agentSessionSource := strings.TrimSpace(a.AgentSession.Source)
	if agentSessionSource == "" {
		agentSessionSource = "herdr"
	}

	return Session{
		ID:               id,
		Provider:         provider,
		Title:            sanitizeMessage(title),
		Status:           status,
		LastActivityAt:   lastActivity,
		LastMessage:      lastMessage,
		PendingReview:    pendingReview,
		AwaitingHuman:    awaitingHuman,
		CurrentAction:    sanitizeMessage(currentAction),
		ResultLine:       resultLine,
		Workspace:        wsBase,
		WorkspaceID:      workspaceID,
		WorkspaceLabel:   sanitizeMessage(wsLabel),
		WorkspacePath:    SanitizeDiagnosticText(workspacePath),
		WorkspaceNumber:  a.WorkspaceNumber,
		PaneCount:        a.PaneCount,
		TabCount:         a.TabCount,
		ActiveTabID:      strings.TrimSpace(a.ActiveTabID),
		PaneID:           strings.TrimSpace(a.PaneID),
		TabID:            strings.TrimSpace(a.TabID),
		AgentName:        sanitizeMessage(a.Name),
		DisplayAgent:     sanitizeMessage(a.DisplayAgent),
		PaneTitle:        sanitizeMessage(firstNonEmpty(a.PaneTitle, a.TerminalTitle)),
		AgentStatus:      strings.ToLower(strings.TrimSpace(a.AgentStatus)),
		StateChangeSeq:   a.StateChangeSeq,
		AgentSessionKind: strings.TrimSpace(a.AgentSession.Kind),
		AgentSessionSrc:  agentSessionSource,
		InteractiveReady: a.InteractiveReady,
		Focused:          a.Focused,
		HerdrManaged:     true,
		TargetRef:        strings.TrimSpace(a.PaneID),
		Source:           "herdr:" + firstNonEmpty(a.PaneID, id),
		ObservedAt:       now,
	}
}

func herdrWorkspaceLabel(ws HerdrWorkspace) string {
	return strings.TrimSpace(firstNonEmpty(ws.Label, ws.Name, basename(firstNonEmpty(ws.Path, ws.CWD)), ws.WorkspaceID))
}

func parseHerdrTime(raw string) time.Time {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}
	}
	if parsed, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return parsed
	}
	if unix, err := time.Parse("2006-01-02 15:04:05Z07:00", raw); err == nil {
		return unix
	}
	if number, err := strconv.ParseInt(raw, 10, 64); err == nil {
		if number > 1_000_000_000_000 {
			return time.UnixMilli(number)
		}
		if number > 0 {
			return time.Unix(number, 0)
		}
	}
	return time.Time{}
}

func extractHerdrSessionID(rawVal, paneID string) string {
	val := strings.TrimSpace(rawVal)
	if val != "" {
		if strings.HasSuffix(val, ".jsonl") || strings.ContainsAny(val, `/\`) {
			base := strings.TrimSuffix(filepath.Base(val), ".jsonl")
			if idx := strings.LastIndexByte(base, '_'); idx >= 0 && idx+1 < len(base) {
				return base[idx+1:]
			}
			if base != "" {
				return base
			}
		}
		return val
	}
	if strings.TrimSpace(paneID) != "" {
		return "pane-" + strings.TrimSpace(paneID)
	}
	return ""
}

func herdrAgentTitle(a HerdrAgent, wsLabel, provider string) string {
	if name := strings.TrimSpace(a.Name); name != "" {
		return name
	}
	if disp := strings.TrimSpace(a.DisplayAgent); disp != "" {
		// Strip leading "<provider> · " prefix when redundant.
		prefix := provider + " · "
		if strings.HasPrefix(strings.ToLower(disp), strings.ToLower(prefix)) {
			if rest := strings.TrimSpace(disp[len(prefix):]); rest != "" && !strings.HasPrefix(rest, provider+" ") {
				return rest
			}
		}
		if disp != provider {
			return disp
		}
	}
	if term := strings.TrimSpace(a.TerminalTitle); term != "" && !strings.EqualFold(term, provider) {
		return term
	}
	if wsLabel != "" {
		return wsLabel + " · " + provider
	}
	return provider
}

func mapHerdrAgentStatus(raw string) (Status, bool) {
	raw = strings.ToLower(strings.TrimSpace(raw))
	raw = strings.ReplaceAll(raw, "-", "_")
	raw = strings.ReplaceAll(raw, " ", "_")
	switch raw {
	case "working", "running", "active", "in_progress", "busy":
		return StatusRunning, false
	case "blocked", "awaiting_human", "needs_confirmation", "needs_human", "approval", "pending_review", "review":
		return StatusWaiting, true
	case "done", "stopped", "completed", "closed", "exited":
		return StatusStopped, false
	case "idle", "waiting", "ready":
		return StatusWaiting, false
	default:
		return StatusUnknown, false
	}
}
