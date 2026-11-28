package agentsession

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/yeisme/clavis/pkg/core/host"
)

// sendSecretPattern supplements sanitize.go's secretRE with PEM private-key
// blocks, additional provider token prefixes, and quoted credential assignments
// so SendPrompt never writes credentials to a terminal.
var sendSecretPattern = regexp.MustCompile(`(?i)(?:\b(?:sk-[a-z0-9_-]{8,}|gh[pous]_[a-z0-9_]{8,}|github_pat_[a-z0-9_]{8,}|glpat-[a-z0-9_-]{10,}|xox[bp]-[a-z0-9_-]{8,}|akia[0-9a-z]{12,})|(?:bearer\s+|(?:api_?key|secret_?key|access_?token|password|passwd|token)\s*[=:]\s*)["'][^\s"']+|-----begin [a-z0-9 -]*private key-----)`)

func containsSendSecret(msg string) bool {
	return secretRE.MatchString(msg) || sendSecretPattern.MatchString(msg)
}

func isUnsafeCLIValue(v string) bool {
	return strings.HasPrefix(v, "-") || strings.ContainsRune(v, '\x00')
}

func isUnsafeCLIIdentifier(v string) bool {
	return isUnsafeCLIValue(v) || strings.ContainsAny(v, "\r\n")
}

func containsCLIControl(v string) bool {
	return strings.ContainsAny(v, "\x00\r\n")
}

// SendPromptRequest carries gated parameters for `herdr agent prompt`.
type SendPromptRequest struct {
	Target    string
	Message   string
	Confirmed bool
}

// HerdrController provides controlled write & focus operations against the local
// `herdr` daemon CLI with strict confirmation, allowlist, and StateUnknown safety.
type HerdrController struct {
	executor  CommandExecutor
	probeMu   sync.Mutex
	probeAt   time.Time
	probeCaps HerdrCaps
	probeErr  error
}

// HerdrCaps describes the 0.9.x control-plane grammar exposed by the local CLI.
type HerdrCaps struct {
	Prompt    bool
	WaitUntil bool
	StartPane bool
}

const herdrProbeTTL = 30 * time.Second

type herdrIncompatibleError struct {
	detail string
}

func (e *herdrIncompatibleError) Error() string {
	if e == nil || strings.TrimSpace(e.detail) == "" {
		return "herdr_incompatible"
	}
	return "herdr_incompatible: " + e.detail
}

func newHerdrIncompatibleError(detail string) error {
	return &herdrIncompatibleError{detail: SanitizeDiagnosticText(detail)}
}

// NewHerdrController creates a HerdrController backed by executor (defaults to OS PATH).
func NewHerdrController(executor CommandExecutor) *HerdrController {
	if executor == nil {
		executor = osCommandExecutor{}
	}
	return &HerdrController{executor: executor}
}

func (c *HerdrController) resolveBinary() (string, bool) {
	if c == nil || c.executor == nil {
		return "", false
	}
	p, err := c.executor.LookPath("herdr")
	if err != nil || strings.TrimSpace(p) == "" {
		return "", false
	}
	return p, true
}

// Probe validates the installed Herdr status and agent command grammar. The
// result is cached briefly because control methods can be called repeatedly by
// the Agent surface, while the probe itself never runs from a render frame.
func (c *HerdrController) Probe(ctx context.Context) (HerdrCaps, error) {
	if c == nil {
		return HerdrCaps{}, newHerdrIncompatibleError("nil controller")
	}
	if ctx == nil {
		ctx = context.Background()
	}

	c.probeMu.Lock()
	defer c.probeMu.Unlock()
	if !c.probeAt.IsZero() && time.Since(c.probeAt) < herdrProbeTTL {
		return c.probeCaps, c.probeErr
	}
	path, ok := c.resolveBinary()
	if !ok {
		return c.cacheProbe(HerdrCaps{}, fmt.Errorf("herdr binary not found"))
	}

	status, err := c.probeOutput(ctx, path, "status")
	if err != nil {
		return c.cacheProbe(HerdrCaps{}, err)
	}
	if !herdrStatusCompatible(status) {
		return c.cacheProbe(HerdrCaps{}, newHerdrIncompatibleError("herdr status is incompatible"))
	}
	agentHelp, err := c.probeOutput(ctx, path, "agent", "--help")
	if err != nil {
		return c.cacheProbe(HerdrCaps{}, err)
	}
	promptHelp, err := c.probeOutput(ctx, path, "agent", "prompt", "--help")
	if err != nil {
		return c.cacheProbe(HerdrCaps{}, err)
	}
	waitHelp, err := c.probeOutput(ctx, path, "agent", "wait", "--help")
	if err != nil {
		return c.cacheProbe(HerdrCaps{}, err)
	}
	startHelp, err := c.probeOutput(ctx, path, "agent", "start", "--help")
	if err != nil {
		return c.cacheProbe(HerdrCaps{}, err)
	}

	caps := HerdrCaps{
		Prompt:    strings.Contains(string(agentHelp), "prompt") && strings.Contains(string(promptHelp), "Usage: herdr agent prompt"),
		WaitUntil: strings.Contains(string(agentHelp), "wait") && strings.Contains(string(waitHelp), "--until") && strings.Contains(string(waitHelp), "--timeout <MS>"),
		StartPane: strings.Contains(string(agentHelp), "start") && strings.Contains(string(startHelp), "--pane") && strings.Contains(string(startHelp), "--kind"),
	}
	if !caps.Prompt || !caps.WaitUntil || !caps.StartPane {
		return c.cacheProbe(caps, newHerdrIncompatibleError("required agent control capability is missing"))
	}
	return c.cacheProbe(caps, nil)
}

func (c *HerdrController) cacheProbe(caps HerdrCaps, err error) (HerdrCaps, error) {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return caps, err
	}
	c.probeCaps = caps
	c.probeErr = err
	c.probeAt = time.Now()
	return caps, err
}

func (c *HerdrController) probeOutput(ctx context.Context, path string, args ...string) ([]byte, error) {
	callCtx, cancel := context.WithTimeout(ctx, 1200*time.Millisecond)
	defer cancel()
	out, err := c.executor.Output(callCtx, path, args...)
	if err != nil {
		if callCtx.Err() != nil {
			return nil, callCtx.Err()
		}
		return nil, sanitizeHerdrError(err)
	}
	return out, nil
}

func herdrStatusCompatible(data []byte) bool {
	status := strings.ToLower(string(data))
	return strings.Contains(status, "version:") &&
		strings.Contains(status, "status: running") &&
		!strings.Contains(status, "endpoint_compatible: no") &&
		!strings.Contains(status, "private_protocol_compatible: no")
}

func herdrExitCode(err error) (int, bool) {
	if err == nil {
		return 0, false
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode(), true
	}
	type exitCoder interface{ ExitCode() int }
	var coded exitCoder
	if errors.As(err, &coded) {
		return coded.ExitCode(), true
	}
	return 0, false
}

func herdrErrorOutput(err error) []byte {
	if err == nil {
		return nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && len(exitErr.Stderr) > 0 {
		return exitErr.Stderr
	}
	type stderrProvider interface{ Stderr() []byte }
	var provider stderrProvider
	if errors.As(err, &provider) {
		return provider.Stderr()
	}
	return []byte(err.Error())
}

func herdrServerErrorCode(err error) string {
	data := herdrErrorOutput(err)
	if len(data) == 0 {
		return ""
	}
	var envelope struct {
		Code  string `json:"code"`
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if json.Unmarshal(data, &envelope) == nil {
		if code := strings.TrimSpace(envelope.Error.Code); code != "" {
			return code
		}
		if code := strings.TrimSpace(envelope.Code); code != "" {
			return code
		}
	}
	match := regexp.MustCompile(`(?i)"code"\s*:\s*"([a-z0-9_-]+)"`).FindSubmatch(data)
	if len(match) == 2 {
		return string(match[1])
	}
	return ""
}

func classifyHerdrCommandError(err error) (code string, unknown bool) {
	if exitCode, ok := herdrExitCode(err); ok && exitCode == 2 {
		return "herdr_cli_contract", false
	}
	if serverCode := herdrServerErrorCode(err); serverCode != "" {
		switch serverCode {
		case "timeout", "agent_prompt_stalled":
			return serverCode, true
		default:
			return serverCode, false
		}
	}
	if exitCode, ok := herdrExitCode(err); ok && exitCode != 2 {
		return "herdr_server_error", false
	}
	return "herdr_cli_contract", false
}

func herdrContractMessage() string {
	return "Herdr CLI contract is incompatible; upgrade Herdr"
}

// FocusPane switches focus directly to paneID via `herdr agent focus <paneID>`.
func (c *HerdrController) FocusPane(ctx context.Context, paneID string) (host.OperationResult, error) {
	if c == nil {
		res := host.OperationResult{ObservedAt: time.Now(), State: host.StateFailed, Code: "herdr_unavailable", Message: "未检测到 herdr"}
		return res, fmt.Errorf("agentsession: nil herdr controller")
	}
	return NewHerdrClientWithExecutor(c.executor).FocusPane(ctx, paneID)
}

// FocusPane focuses a pane via HerdrClient cleanly.
func (c *HerdrClient) FocusPane(ctx context.Context, paneID string) (host.OperationResult, error) {
	res := host.OperationResult{ObservedAt: time.Now()}
	if containsCLIControl(paneID) {
		res.State, res.Code, res.Message, res.Retryable = host.StateFailed, "invalid_target", "目标面板 ID 含有控制字符", false
		return res, fmt.Errorf("agentsession: control character in pane id")
	}
	paneID = strings.TrimSpace(paneID)
	if paneID == "" {
		res.State, res.Code, res.Message = host.StateFailed, "invalid_target", "缺少目标面板 ID"
		return res, fmt.Errorf("agentsession: empty pane id")
	}
	if isUnsafeCLIIdentifier(paneID) {
		res.State, res.Code, res.Message = host.StateFailed, "invalid_target", "目标面板 ID 不能以 - 开头"
		return res, fmt.Errorf("agentsession: unsafe pane id")
	}
	path, ok := c.resolveBinary()
	if !ok {
		res.State, res.Code, res.Message = host.StateFailed, "herdr_unavailable", "未检测到 herdr"
		return res, fmt.Errorf("herdr binary not found")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	callCtx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()
	if _, err := c.executor.Output(callCtx, path, "agent", "focus", paneID); err != nil {
		if callCtx.Err() == context.DeadlineExceeded {
			res.State, res.Code, res.Message, res.Retryable = host.StateUnknown, "focus_timeout", "切换焦点超时，状态未知", false
			return res, sanitizeHerdrError(err)
		}
		res.State, res.Code, res.Message, res.Retryable = host.StateFailed, "focus_failed", SanitizeDiagnosticText(err.Error()), true
		return res, sanitizeHerdrError(err)
	}
	res.State, res.Code = host.StateReady, "ok"
	return res, nil
}

// FocusWorkspace switches Herdr workspace via `herdr workspace focus <workspaceID>`.
func (c *HerdrController) FocusWorkspace(ctx context.Context, workspaceID string) (host.OperationResult, error) {
	res := host.OperationResult{ObservedAt: time.Now()}
	if containsCLIControl(workspaceID) {
		res.State, res.Code, res.Message, res.Retryable = host.StateFailed, "invalid_workspace", "工作区 ID 含有控制字符", false
		return res, fmt.Errorf("agentsession: control character in workspace id")
	}
	workspaceID = strings.TrimSpace(workspaceID)
	if workspaceID == "" {
		res.State, res.Code, res.Message = host.StateFailed, "invalid_workspace", "缺少目标工作区 ID"
		return res, fmt.Errorf("agentsession: empty workspace id")
	}
	if isUnsafeCLIIdentifier(workspaceID) {
		res.State, res.Code, res.Message = host.StateFailed, "invalid_workspace", "工作区 ID 不能以 - 开头"
		return res, fmt.Errorf("agentsession: unsafe workspace id")
	}
	path, ok := c.resolveBinary()
	if !ok {
		res.State, res.Code, res.Message = host.StateFailed, "herdr_unavailable", "未检测到 herdr"
		return res, fmt.Errorf("herdr binary not found")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	callCtx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()
	if _, err := c.executor.Output(callCtx, path, "workspace", "focus", workspaceID); err != nil {
		if callCtx.Err() == context.DeadlineExceeded {
			res.State, res.Code, res.Message, res.Retryable = host.StateUnknown, "workspace_focus_timeout", "切换工作区超时", false
			return res, sanitizeHerdrError(err)
		}
		res.State, res.Code, res.Message, res.Retryable = host.StateFailed, "workspace_focus_failed", SanitizeDiagnosticText(err.Error()), true
		return res, sanitizeHerdrError(err)
	}
	res.State, res.Code = host.StateReady, "ok"
	return res, nil
}

// RenameAgent sets the Herdr agent name (`herdr agent rename <target> <newName>`).
func (c *HerdrController) RenameAgent(ctx context.Context, target, newName string) (host.OperationResult, error) {
	res := host.OperationResult{ObservedAt: time.Now()}
	if containsCLIControl(target) {
		res.State, res.Code, res.Message, res.Retryable = host.StateFailed, "invalid_target", "目标面板 ID 含有控制字符", false
		return res, fmt.Errorf("agentsession: control character in rename target")
	}
	target = strings.TrimSpace(target)
	cleanName := strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(newName, "\n", " "), "\r", " "))
	if target == "" || cleanName == "" || len([]rune(cleanName)) > 40 {
		res.State, res.Code, res.Message = host.StateFailed, "invalid_name", "名称无效（需 1-40 字符）"
		return res, fmt.Errorf("agentsession: invalid target or name")
	}
	if isUnsafeCLIIdentifier(target) {
		res.State, res.Code, res.Message = host.StateFailed, "invalid_target", "目标面板 ID 不能以 - 开头"
		return res, fmt.Errorf("agentsession: unsafe rename target")
	}
	if isUnsafeCLIValue(cleanName) {
		res.State, res.Code, res.Message = host.StateFailed, "invalid_name", "名称不能以 - 开头"
		return res, fmt.Errorf("agentsession: unsafe agent name")
	}
	path, ok := c.resolveBinary()
	if !ok {
		res.State, res.Code, res.Message = host.StateFailed, "herdr_unavailable", "未检测到 herdr"
		return res, fmt.Errorf("herdr binary not found")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	callCtx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()
	if _, err := c.executor.Output(callCtx, path, "agent", "rename", target, cleanName); err != nil {
		if callCtx.Err() == context.DeadlineExceeded {
			res.State, res.Code, res.Message, res.Retryable = host.StateUnknown, "rename_timeout", "重命名超时，请刷新确认", false
			return res, sanitizeHerdrError(err)
		}
		res.State, res.Code, res.Message, res.Retryable = host.StateFailed, "rename_failed", SanitizeDiagnosticText(err.Error()), true
		return res, sanitizeHerdrError(err)
	}
	res.State, res.Code = host.StateReady, "ok"
	return res, nil
}

// SendPrompt dispatches `herdr agent prompt <target> <text>` strictly after:
//  1. Explicit user confirmation (req.Confirmed == true),
//  2. Secret-prefix inspection blocking accidental credential leaks into terminals,
//  3. Live target existence re-check against `herdr agent list`,
//  4. Returning StateUnknown (Retryable=false) on ambiguous timeouts so duplicates never happen.
func (c *HerdrController) SendPrompt(ctx context.Context, req SendPromptRequest) (host.OperationResult, error) {
	res := host.OperationResult{ObservedAt: time.Now()}
	if !req.Confirmed {
		res.State, res.Code, res.Message, res.Retryable = host.StateFailed, "confirmation_required", "需要明确点击确认才能向 Agent 发送指令", false
		return res, fmt.Errorf("agentsession: send prompt requires explicit confirmation")
	}
	target := strings.TrimSpace(req.Target)
	if containsCLIControl(req.Target) {
		res.State, res.Code, res.Message, res.Retryable = host.StateFailed, "invalid_target", "目标面板 ID 含有控制字符", false
		return res, fmt.Errorf("agentsession: control character in send target")
	}
	msg := strings.TrimSpace(req.Message)
	if target == "" || msg == "" || strings.ContainsRune(msg, '\x00') {
		res.State, res.Code, res.Message = host.StateFailed, "invalid_send_request", "目标面板或指令内容为空"
		return res, fmt.Errorf("agentsession: empty target or message")
	}
	if isUnsafeCLIIdentifier(target) {
		res.State, res.Code, res.Message, res.Retryable = host.StateFailed, "invalid_target", "目标面板 ID 不能以 - 开头", false
		return res, fmt.Errorf("agentsession: unsafe send target")
	}
	if containsSendSecret(msg) {
		res.State, res.Code, res.Message, res.Retryable = host.StateFailed, "secret_blocked", "检测到疑似密钥或令牌前缀，已阻止向终端明文发送", false
		return res, fmt.Errorf("agentsession: blocked secret-like token in prompt")
	}
	if strings.HasPrefix(msg, "-") {
		res.State, res.Code, res.Message, res.Retryable = host.StateFailed, "prompt_leading_dash", "Herdr 0.9.5 不接受以 - 开头的 prompt 文本", false
		return res, fmt.Errorf("agentsession: herdr prompt text cannot start with dash")
	}
	path, ok := c.resolveBinary()
	if !ok {
		res.State, res.Code, res.Message = host.StateFailed, "herdr_unavailable", "未检测到 herdr"
		return res, fmt.Errorf("herdr binary not found")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	caps, probeErr := c.Probe(ctx)
	if probeErr != nil {
		if errors.Is(probeErr, context.DeadlineExceeded) || ctx.Err() != nil {
			res.State, res.Code, res.Message, res.Retryable = host.StateUnknown, "prompt_timeout", "Herdr capability probe timed out", false
		} else {
			res.State, res.Code, res.Message, res.Retryable = host.StateFailed, "herdr_incompatible", herdrContractMessage(), false
		}
		return res, probeErr
	}
	if !caps.Prompt {
		res.State, res.Code, res.Message, res.Retryable = host.StateFailed, "herdr_incompatible", herdrContractMessage(), false
		return res, newHerdrIncompatibleError("prompt capability missing")
	}

	// Re-validate live target before executing write action.
	agents, err := NewHerdrClientWithExecutor(c.executor).ListAgents(ctx)
	if err != nil {
		res.State, res.Code, res.Message, res.Retryable = host.StateFailed, "target_verify_failed", "无法实时核对目标 Agent", true
		return res, sanitizeHerdrError(err)
	}
	found := false
	for _, a := range agents {
		if a.PaneID == target || a.Name == target || a.AgentSession.Value == target {
			found = true
			break
		}
	}
	if !found {
		res.State, res.Code, res.Message, res.Retryable = host.StateFailed, "target_not_found", "目标 Agent 面板已不存在或已退出", false
		return res, fmt.Errorf("agentsession: target not found in live herdr agents")
	}

	callCtx, cancel := context.WithTimeout(ctx, 2500*time.Millisecond)
	defer cancel()
	if _, err := c.executor.Output(callCtx, path, "agent", "prompt", target, msg); err != nil {
		if callCtx.Err() != nil {
			res.State, res.Code, res.Message, res.Retryable = host.StateUnknown, "prompt_timeout", "指令投递超时，状态未知", false
			return res, sanitizeHerdrError(err)
		}
		code, unknown := classifyHerdrCommandError(err)
		if unknown {
			res.State, res.Code, res.Message, res.Retryable = host.StateUnknown, code, "Herdr prompt 状态未知，请刷新确认", false
			return res, sanitizeHerdrError(err)
		}
		if code == "herdr_cli_contract" {
			res.State, res.Code, res.Message, res.Retryable = host.StateFailed, code, herdrContractMessage(), false
			return res, sanitizeHerdrError(err)
		}
		res.State, res.Code, res.Message, res.Retryable = host.StateFailed, code, SanitizeDiagnosticText(err.Error()), false
		return res, sanitizeHerdrError(err)
	}
	res.State, res.Code = host.StateReady, "sent"
	return res, nil
}

// StartAgent is intentionally disabled in Clavis 1.0. Herdr 0.9.5 requires a
// pre-existing interactive pane, so launch remains a two-step 1.1 operation.
func (c *HerdrController) StartAgent(ctx context.Context, workspace, agentCLI, name string) (host.OperationResult, error) {
	res := host.OperationResult{ObservedAt: time.Now()}
	res.State, res.Code, res.Message, res.Retryable = host.StateFailed, "herdr_start_requires_pane", "Herdr start requires an existing interactive pane", false
	return res, fmt.Errorf("agentsession: herdr start requires an existing pane")
}

// WaitState waits via `herdr agent wait <target> --until <state> --timeout <ms>`
// for completion/idle notifications.
func (c *HerdrController) WaitState(ctx context.Context, target, state string, timeout time.Duration) (host.OperationResult, error) {
	res := host.OperationResult{ObservedAt: time.Now()}
	if containsCLIControl(target) {
		res.State, res.Code, res.Message = host.StateFailed, "invalid_target", "监听目标含有控制字符"
		return res, fmt.Errorf("agentsession: control character in wait target")
	}
	target = strings.TrimSpace(target)
	if target == "" {
		res.State, res.Code, res.Message = host.StateFailed, "invalid_target", "缺少监听目标"
		return res, fmt.Errorf("agentsession: empty wait target")
	}
	if isUnsafeCLIIdentifier(target) {
		res.State, res.Code, res.Message = host.StateFailed, "invalid_target", "监听目标不能以 - 开头"
		return res, fmt.Errorf("agentsession: unsafe wait target")
	}
	if containsCLIControl(state) {
		res.State, res.Code, res.Message = host.StateFailed, "invalid_state", "等待状态含有控制字符"
		return res, fmt.Errorf("agentsession: control character in wait state")
	}
	state = strings.TrimSpace(state)
	if state == "" {
		state = "idle"
	}
	if isUnsafeCLIIdentifier(state) {
		res.State, res.Code, res.Message = host.StateFailed, "invalid_state", "等待状态不能以 - 开头"
		return res, fmt.Errorf("agentsession: unsafe wait state")
	}
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	path, ok := c.resolveBinary()
	if !ok {
		res.State, res.Code, res.Message = host.StateFailed, "herdr_unavailable", "未检测到 herdr"
		return res, fmt.Errorf("herdr binary not found")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	caps, probeErr := c.Probe(ctx)
	if probeErr != nil {
		if errors.Is(probeErr, context.DeadlineExceeded) || ctx.Err() != nil {
			res.State, res.Code, res.Message, res.Retryable = host.StateUnknown, "wait_timeout", "Herdr capability probe timed out", false
		} else {
			res.State, res.Code, res.Message, res.Retryable = host.StateFailed, "herdr_incompatible", herdrContractMessage(), false
		}
		return res, probeErr
	}
	if !caps.WaitUntil {
		res.State, res.Code, res.Message, res.Retryable = host.StateFailed, "herdr_incompatible", herdrContractMessage(), false
		return res, newHerdrIncompatibleError("wait --until capability missing")
	}
	callCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	timeoutMS := timeout.Milliseconds()
	if timeoutMS <= 0 {
		timeoutMS = 1
	}
	if _, err := c.executor.Output(callCtx, path, "agent", "wait", target, "--until", state, "--timeout", fmt.Sprintf("%d", timeoutMS)); err != nil {
		if callCtx.Err() != nil {
			res.State, res.Code, res.Message, res.Retryable = host.StateUnknown, "wait_timeout", "等待状态超时", false
			return res, sanitizeHerdrError(err)
		}
		code, unknown := classifyHerdrCommandError(err)
		if unknown {
			res.State, res.Code, res.Message, res.Retryable = host.StateUnknown, code, "Herdr wait 状态未知，请刷新确认", false
			return res, sanitizeHerdrError(err)
		}
		if code == "herdr_cli_contract" {
			res.State, res.Code, res.Message, res.Retryable = host.StateFailed, code, herdrContractMessage(), false
			return res, sanitizeHerdrError(err)
		}
		res.State, res.Code, res.Message, res.Retryable = host.StateFailed, code, SanitizeDiagnosticText(err.Error()), false
		return res, sanitizeHerdrError(err)
	}
	res.State, res.Code = host.StateReady, "matched"
	return res, nil
}
