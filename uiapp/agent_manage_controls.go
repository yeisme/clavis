package uiapp

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/yeisme/clavis/pkg/core/agentsession"
	"github.com/yeisme/clavis/pkg/core/engine"
	"github.com/yeisme/clavis/pkg/core/host"
	"github.com/yeisme/clavis/pkg/core/i18n"
	runtimecoord "github.com/yeisme/clavis/pkg/core/runtime"
)

const maxAgentSessionControlStates = 64

type agentSessionControlState struct {
	renameOpen   bool
	renameDraft  string
	promptOpen   bool
	promptDraft  string
	confirmArmed bool
	// armedAt is when "Prepare Send" armed the confirmation; it expires after
	// agentConfirmTTL. sending is set from the moment a send is consumed until
	// the control plane returns, so a second send for the session is refused.
	armedAt time.Time
	sending bool
	// sentDraft is the draft the confirm button consumed for the send now in
	// flight ("" when the send did not come from the button). Text typed after
	// that is a new draft the finished send must not throw away.
	sentDraft string
	// scrollToConfirm asks the next frame that draws the armed confirmation to
	// scroll it into view once, so a confirmation that opened below the fold of
	// the preview pane is never missed.
	scrollToConfirm bool
	statusMsg       string
	statusIsErr     bool
	touchedAt       time.Time
}

func (cs *agentSessionControlState) isEmpty() bool {
	return cs == nil || (!cs.renameOpen && cs.renameDraft == "" && !cs.promptOpen && cs.promptDraft == "" && !cs.confirmArmed && !cs.sending && cs.statusMsg == "")
}

type agentManageUIState struct {
	mu              sync.Mutex
	workspaceFilter string
	// workspacesOpen shows every workspace chip; collapsed, the strip keeps
	// to agentWorkspaceChipLimit of them and a "+N" chip.
	workspacesOpen bool
	startOpen      bool
	startCLI       string
	startName      string
	// startArmed/startArmedAt are the launch's own arm-then-confirm step;
	// startArmedWS is the workspace the armed summary named ("" = none was
	// known); starting is set while `herdr agent start` runs.
	startArmed   bool
	startArmedAt time.Time
	startArmedWS string
	starting     bool
	statusMsg    string
	statusIsErr  bool
	// shownKey is the session whose controls were drawn last: a confirmation
	// does not follow the user to another session.
	shownKey string
	watching map[string]bool
	sessions map[string]*agentSessionControlState
}

func agentManageStateFor(c *AppController) *agentManageUIState {
	return c.agentManageStateForCtrl()
}

func agentSessionControlKey(session agentsession.Session) string {
	if id := strings.TrimSpace(session.PaneID); id != "" {
		return id
	}
	return strings.TrimSpace(session.ID)
}

func (c *AppController) resolveAgentControlKey(target string) string {
	target = strings.TrimSpace(target)
	if target == "" {
		return ""
	}
	sessions, _ := c.cachedAgentData()
	for _, s := range sessions {
		if strings.TrimSpace(s.PaneID) == target || strings.TrimSpace(s.ID) == target || strings.TrimSpace(s.AgentName) == target {
			if key := agentSessionControlKey(s); key != "" {
				return key
			}
		}
	}
	return target
}

func (s *agentManageUIState) sessionLocked(sessionID string, create bool) *agentSessionControlState {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return nil
	}
	if s.sessions == nil {
		if !create {
			return nil
		}
		s.sessions = make(map[string]*agentSessionControlState)
	}
	if cs, ok := s.sessions[sessionID]; ok && cs != nil {
		cs.touchedAt = time.Now()
		return cs
	}
	if !create {
		return nil
	}
	s.evictSessionsLocked()
	cs := &agentSessionControlState{touchedAt: time.Now()}
	s.sessions[sessionID] = cs
	return cs
}

func (s *agentManageUIState) evictSessionsLocked() {
	if len(s.sessions) < maxAgentSessionControlStates {
		return
	}
	for k, v := range s.sessions {
		if v.isEmpty() {
			delete(s.sessions, k)
		}
	}
	for len(s.sessions) >= maxAgentSessionControlStates {
		var oldestKey string
		var oldestTime time.Time
		first := true
		for k, v := range s.sessions {
			if v.sending {
				continue // a send in flight keeps its state until it returns
			}
			if first || v.touchedAt.Before(oldestTime) {
				oldestKey = k
				oldestTime = v.touchedAt
				first = false
			}
		}
		if oldestKey == "" {
			break
		}
		delete(s.sessions, oldestKey)
	}
}

func (s *agentManageUIState) pruneIfEmptyLocked(sessionID string) {
	if cs := s.sessions[sessionID]; cs != nil && cs.isEmpty() {
		delete(s.sessions, sessionID)
	}
}

func (c *AppController) agentWorkspaceFilter() string {
	st := agentManageStateFor(c)
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.workspaceFilter
}

func (c *AppController) SetAgentWorkspaceFilter(wsID string) {
	c.disarmAgentStart()
	st := agentManageStateFor(c)
	st.mu.Lock()
	if st.workspaceFilter == wsID {
		st.workspaceFilter = ""
	} else {
		st.workspaceFilter = wsID
	}
	st.mu.Unlock()
	c.mu.Lock()
	c.uiState.agentSelected = 0
	c.mu.Unlock()
}

// FilterAgentItemsByWorkspace filters visible TabAgent items by workspaceID.
func FilterAgentItemsByWorkspace(items []engine.OmniboxItem, sessions []agentsession.Session, wsID string) []engine.OmniboxItem {
	wsID = strings.TrimSpace(wsID)
	if wsID == "" {
		return items
	}
	filtered := make([]engine.OmniboxItem, 0, len(items))
	for _, item := range items {
		if session, ok := agentSessionForItem(item, sessions); ok {
			if session.WorkspaceID == wsID || strings.EqualFold(session.WorkspaceLabel, wsID) {
				filtered = append(filtered, item)
			}
			continue
		}
		if strings.HasPrefix(item.UtilityValue, "agent-command:") || item.UtilityValue == "agent-refresh-status" {
			filtered = append(filtered, item)
		}
	}
	return filtered
}

func (c *AppController) triggerAgentManageRepaint() {
	c.mu.Lock()
	repaint := c.OnRepaint
	c.mu.Unlock()
	if repaint != nil {
		repaint()
	}
}

func (c *AppController) setAgentManageStatus(msg string, isErr bool) {
	st := agentManageStateFor(c)
	st.mu.Lock()
	st.statusMsg = msg
	st.statusIsErr = isErr
	st.mu.Unlock()
	c.triggerAgentManageRepaint()
}

func (c *AppController) setAgentSessionStatus(target, msg string, isErr bool) {
	key := c.resolveAgentControlKey(target)
	if key == "" {
		c.setAgentManageStatus(msg, isErr)
		return
	}
	st := agentManageStateFor(c)
	st.mu.Lock()
	cs := st.sessionLocked(key, true)
	cs.statusMsg = msg
	cs.statusIsErr = isErr
	st.pruneIfEmptyLocked(key)
	st.mu.Unlock()
	c.triggerAgentManageRepaint()
}

// FocusHerdrWorkspace focuses a Herdr workspace synchronously or async.
func (c *AppController) FocusHerdrWorkspace(workspaceID string) (host.OperationResult, error) {
	ctx, cancel := context.WithTimeout(c.lifeCtx(), 2*time.Second)
	defer cancel()
	hc := agentsession.NewHerdrController(c.currentHerdrExecutor())
	res, err := hc.FocusWorkspace(ctx, workspaceID)
	if err != nil {
		msg := agentControlMessage(res, err)
		c.setAgentManageStatus(msg, true)
		c.ShowToastOrHUD(msg)
		return res, err
	}
	c.setAgentManageStatus(pickLang(i18n.IsChinese(), "已切换工作区 "+workspaceID, "Focused workspace "+workspaceID), false)
	return res, nil
}

// RenameHerdrAgent renames an agent pane and refreshes discovery.
func (c *AppController) RenameHerdrAgent(target, newName string) (host.OperationResult, error) {
	ctx, cancel := context.WithTimeout(c.lifeCtx(), 2*time.Second)
	defer cancel()
	key := c.resolveAgentControlKey(target)
	hc := agentsession.NewHerdrController(c.currentHerdrExecutor())
	res, err := hc.RenameAgent(ctx, target, newName)
	if err != nil {
		c.setAgentSessionStatus(key, agentControlMessage(res, err), true)
		return res, err
	}
	st := agentManageStateFor(c)
	st.mu.Lock()
	if cs := st.sessionLocked(key, false); cs != nil {
		cs.renameOpen = false
		cs.renameDraft = ""
		st.pruneIfEmptyLocked(key)
	}
	st.mu.Unlock()
	c.setAgentSessionStatus(key, pickLang(i18n.IsChinese(), "已重命名为 "+newName, "Renamed to "+newName), false)
	c.AgentRefresh()
	return res, nil
}

// SendHerdrPrompt sends a gated prompt to target (`confirmed == true` required).
// A second send for the same session while one is in flight is refused, so no
// caller — the confirm button or anything else — can deliver a prompt twice.
//
// confirmed is the CALLER's attestation that the user confirmed exactly this
// text for exactly this target moments ago. The Agent controls earn it through
// consumeAgentSend (armed, unexpired, consumed once); a new caller must do the
// same, because nothing in here can check it.
func (c *AppController) SendHerdrPrompt(target, message string, confirmed bool) (host.OperationResult, error) {
	key := c.resolveAgentControlKey(target)
	// A blank target has no session to guard; the control plane refuses it
	// (invalid_send_request) before any command runs, and the refusal is what
	// the caller should read — not "a send is already in progress".
	if key != "" && !c.beginAgentSend(key) {
		res := agentOpInProgress("send_in_progress")
		c.setAgentSessionStatus(key, agentControlMessage(res, nil), true)
		return res, errAgentOpInProgress
	}
	return c.runHerdrPromptSend(key, target, message, confirmed)
}

// runHerdrPromptSend runs a prompt whose in-flight mark is already set, and
// clears it when the control plane returns.
func (c *AppController) runHerdrPromptSend(key, target, message string, confirmed bool) (host.OperationResult, error) {
	defer c.endAgentSend(key)
	ctx, cancel := context.WithTimeout(c.lifeCtx(), 3*time.Second)
	defer cancel()
	hc := agentsession.NewHerdrController(c.currentHerdrExecutor())
	res, err := hc.SendPrompt(ctx, agentsession.SendPromptRequest{
		Target:    target,
		Message:   message,
		Confirmed: confirmed,
	})
	unknown := res.State == host.StateUnknown
	st := agentManageStateFor(c)
	st.mu.Lock()
	if cs := st.sessionLocked(key, false); cs != nil {
		cs.confirmArmed = false
		cs.armedAt = time.Time{}
		sent := cs.sentDraft
		cs.sentDraft = ""
		if (err == nil || unknown) && (sent == "" || cs.promptDraft == sent) {
			// Delivered, or delivery cannot be ruled out: either way the draft
			// is spent. Keeping it armed-able after an unknown outcome would
			// invite exactly the duplicate delivery the plane refuses to retry.
			// Text typed while a confirmed send was on its way is a different
			// draft: it stays, and so does the composer it was typed into.
			cs.promptOpen = false
			cs.promptDraft = ""
		} else if res.State == host.StateFailed {
			// A known rejection, including a Herdr CLI contract mismatch or a
			// leading-dash prompt, never spends the user's draft.
			cs.promptOpen = true
			if cs.promptDraft == "" {
				cs.promptDraft = sent
			}
		}
		st.pruneIfEmptyLocked(key)
	}
	st.mu.Unlock()

	if err != nil {
		c.setAgentSessionStatus(key, agentControlMessage(res, err), true)
		if unknown {
			c.ForceRefreshAgentOutput(target) // let the user see what the pane did
		}
		return res, err
	}
	c.setAgentSessionStatus(key, pickLang(i18n.IsChinese(), "指令已发送至终端", "Prompt delivered"), false)
	c.ForceRefreshAgentOutput(target)
	return res, nil
}

// StartHerdrAgent starts an allowlisted AI CLI inside a Herdr workspace.
func (c *AppController) StartHerdrAgent(workspace, cli, name string) (host.OperationResult, error) {
	if !c.beginAgentStart() {
		res := agentOpInProgress("start_in_progress")
		c.setAgentManageStatus(agentControlMessage(res, nil), true)
		return res, errAgentOpInProgress
	}
	defer c.endAgentStart()
	ctx, cancel := context.WithTimeout(c.lifeCtx(), 4*time.Second)
	defer cancel()
	hc := agentsession.NewHerdrController(c.currentHerdrExecutor())
	res, err := hc.StartAgent(ctx, workspace, cli, name)
	c.finishAgentStart(res, err, cli)
	return res, err
}

// finishAgentStart reports the outcome of a launch. A launch that timed out is
// UNKNOWN, not failed: `herdr agent start` may well have spawned the agent, so
// the draft of the launch is spent, the pane list is refreshed so an agent that
// did start shows up, and the sentence says to check before launching again
// (spec §4.6: an ambiguous outcome is never retried by the UI).
func (c *AppController) finishAgentStart(res host.OperationResult, err error, cli string) {
	if err != nil {
		c.setAgentManageStatus(agentControlMessage(res, err), true)
		if res.State == host.StateUnknown {
			c.AgentRefresh()
		}
		return
	}
	st := agentManageStateFor(c)
	st.mu.Lock()
	st.startOpen = false
	st.startName = ""
	st.mu.Unlock()
	c.setAgentManageStatus(pickLang(i18n.IsChinese(), "已启动 "+cli, "Started "+cli), false)
	c.AgentRefresh()
}

// WatchHerdrAgentCompletion starts a background wait for idle completion and notifies via HUD.
func (c *AppController) WatchHerdrAgentCompletion(target, title string) {
	target = strings.TrimSpace(target)
	if target == "" {
		return
	}
	st := agentManageStateFor(c)
	st.mu.Lock()
	if st.watching[target] {
		st.mu.Unlock()
		return
	}
	st.watching[target] = true
	st.mu.Unlock()

	lbl := nonEmptyOr(strings.TrimSpace(title), target)
	regCtx, done := c.ensureRuntime().Begin(runtimecoord.AgentWait, "Agent wait "+lbl)
	exec := c.currentHerdrExecutor()
	go func() {
		defer done()
		defer func() {
			st.mu.Lock()
			delete(st.watching, target)
			st.mu.Unlock()
		}()
		ctx, cancel := context.WithTimeout(regCtx, 60*time.Second)
		defer cancel()
		res, err := agentsession.NewHerdrController(exec).WaitState(ctx, target, "idle", 45*time.Second)
		if err != nil {
			if regCtx.Err() != nil || errors.Is(err, context.Canceled) {
				return
			}
			c.ShowToastOrHUD(agentControlMessage(res, err))
			return
		}
		if regCtx.Err() != nil {
			return
		}
		c.ShowToastOrHUD(pickLang(i18n.IsChinese(), "Agent "+lbl+" 已完成当前回合", "Agent "+lbl+" finished turn"))
		c.AgentRefresh()
		c.ForceRefreshAgentOutput(target)
	}()
}

func (a *AppController) renderAgentWorkspaceStrip(c *ui.Context, theme *ui.Theme) {
	workspaces := a.cachedAgentWorkspaces()
	sessions, _ := a.cachedAgentData()
	zh := i18n.IsChinese()
	st := agentManageStateFor(a)
	st.mu.Lock()
	activeWS := st.workspaceFilter
	wsOpen := st.workspacesOpen
	startOpen := st.startOpen
	startCLI := st.startCLI
	startName := st.startName
	startArmed := st.startArmed && agentConfirmRemaining(st.startArmedAt, agentClock()) > 0
	armedWS := st.startArmedWS
	starting := st.starting
	wsStatusMsg := st.statusMsg
	wsStatusErr := st.statusIsErr
	st.mu.Unlock()

	if len(workspaces) == 0 && !startOpen && wsStatusMsg == "" {
		return
	}

	ui.Column(c).Key("agent-workspace-strip").FillWidth().Gap(space4).Children(func() {
		ui.Row(c).FillWidth().Wrap().Gap(space4).AlignItems(ui.Center).Children(func() {
			shown, hidden := visibleAgentWorkspaces(workspaces, activeWS, wsOpen)
			for _, ws := range shown {
				wCopy := ws
				selected := activeWS == wCopy.WorkspaceID
				lbl := agentWorkspaceChipLabel(wCopy)
				sum := summarizeHerdrWorkspace(wCopy, sessions)
				summary := workspaceSummaryText(sum)
				b := ui.ButtonBase(c).Key("agent-ws:"+wCopy.WorkspaceID).Label(joinNonEmptyStrings([]string{lbl, summary}, ", ")).Tooltip(summary).Padding(space2, space6).Radius(radiusChip).FocusRing(false)
				if selected {
					b.Background(theme.Accent.Alpha(alphaSubtle)).Border(space1, theme.Accent.Alpha(alphaHalf))
				} else {
					b.Background(tileFill(theme)).Border(space1, hairline(theme))
				}
				fg := secondaryInk(theme)
				if selected {
					fg = accentInk(theme, surfaceBase(theme))
				}
				b.Children(func() {
					ui.Row(c).Gap(space4).AlignItems(ui.Center).Children(func() {
						// The shape says what the colour says: ▲ needs approval, ● is running.
						switch sum.Lane {
						case agentLaneApproval:
							renderSemanticIcon(c, "exclamationmark.triangle", typeMicro, kitStateWarningColor(theme))
						case agentLaneRunning:
							kitStatusDot(c, kitStateLoadingColor(theme), false)
						}
						ui.Text(c, lbl).FontSize(typeMicro).FontWeight(600).TextColor(fg).SingleLine()
						if sum.Panes > 0 {
							ui.Text(c, strconv.Itoa(sum.Panes)).FontSize(typeMicro).FontFeatures("tnum").TextColor(secondaryInk(theme)).SingleLine()
						}
					})
				})
				if b.Clicked() {
					a.SetAgentWorkspaceFilter(wCopy.WorkspaceID)
				}
			}
			// The rest of a long workspace list folds behind one "+N" chip
			// (and "−" folds it back), so the strip stays a strip instead
			// of a cloud that pushes the sessions out of view.
			if hidden > 0 || wsOpen && len(workspaces) > agentWorkspaceChipLimit {
				more := "+" + strconv.Itoa(hidden)
				if wsOpen {
					more = "−"
				}
				mb := ui.ButtonBase(c).Key("agent-ws-more").Label(more).Padding(space2, space6).Radius(radiusChip).
					Background(tileFill(theme)).Border(space1, hairline(theme)).FocusRing(false)
				mb.Children(func() {
					ui.Text(c, more).FontSize(typeMicro).FontWeight(600).FontFeatures("tnum").TextColor(secondaryInk(theme)).SingleLine()
				})
				if mb.Clicked() {
					st.mu.Lock()
					st.workspacesOpen = !st.workspacesOpen
					st.mu.Unlock()
				}
			}

			ui.Spacer(c)

			startLbl := pickLang(zh, "+ 启动", "+ Start")
			if startOpen {
				startLbl = pickLang(zh, "收起", "Close")
			}
			sb := ui.ButtonBase(c).Key("agent-start-toggle").Label(startLbl).Padding(space2, space6).
				Radius(radiusChip).Background(tileFill(theme)).Border(space1, hairline(theme)).FocusRing(false)
			sb.Children(func() {
				ui.Text(c, startLbl).FontSize(typeMicro).FontWeight(600).TextColor(secondaryInk(theme)).SingleLine()
			})
			if sb.Clicked() {
				st.mu.Lock()
				st.startOpen = !st.startOpen
				st.mu.Unlock()
			}
		})

		if startOpen {
			kitCard(c, theme, cardInset, func() {
				ui.Column(c).FillWidth().Padding(space6, space8).Gap(space4).Children(func() {
					ui.Row(c).FillWidth().Gap(space4).AlignItems(ui.Center).Children(func() {
						ui.Text(c, "CLI:").FontSize(typeMicro).FontWeight(600).TextColor(theme.TextMuted).SingleLine()
						for _, cli := range []string{"codex", "claude", "pi", "agy"} {
							cliOpt := cli
							active := startCLI == cliOpt
							b := ui.ButtonBase(c).Key("agent-cli-"+cliOpt).Label(cliOpt).Padding(space2, space6).Radius(radius4).FocusRing(false)
							if active {
								b.Background(theme.Accent.Alpha(alphaSubtle)).Border(space1, theme.Accent.Alpha(alphaHalf))
							} else {
								b.Background(theme.Surface).Border(space1, hairline(theme))
							}
							fg := secondaryInk(theme)
							if active {
								fg = accentInk(theme, surfaceBase(theme))
							}
							b.Children(func() {
								ui.Text(c, cliOpt).FontSize(typeMicro).FontWeight(600).TextColor(fg).SingleLine()
							})
							if b.Clicked() {
								a.disarmAgentStart()
								st.mu.Lock()
								st.startCLI = cliOpt
								st.mu.Unlock()
							}
						}
					})
					ui.Row(c).FillWidth().Gap(space6).AlignItems(ui.Center).Children(func() {
						nmIn := ui.TextInput(c.Key("agent-start-name"), &startName).
							Placeholder(pickLang(zh, "可选名称 (例: fe-helper)", "Optional name")).Grow(1)
						if nmIn.Changed() {
							a.disarmAgentStart()
							st.mu.Lock()
							st.startName = startName
							st.mu.Unlock()
						}
						goLbl := pickLang(zh, "启动 Agent", "Launch")
						wsTarget := activeWS
						if wsTarget == "" && len(workspaces) > 0 {
							wsTarget = workspaces[0].WorkspaceID
						}
						switch {
						case starting:
							ui.Button(c, i18n.T("agent.start.running")).Key("agent-start-launch").Padding(space2, space8).Disabled(true)
						case startArmed:
							// Launching spawns a process: it takes the same arm-then-confirm step as a
							// prompt. The summary names the workspace that was ARMED, and the confirm
							// click launches there — the list may have been reordered since.
							ui.Text(c, agentLaunchSummary(startCLI, startName, workspaces, armedWS)).Key("agent-start-summary").FontSize(typeMicro).FontWeight(600).TextColor(theme.Text).Wrap().Grow(1).MinWidth(0)
							if ui.Button(c, i18n.T("agent.confirm.cancel")).Key("agent-start-cancel").Padding(space2, space8).Clicked() {
								a.disarmAgentStart()
							}
							if ui.PrimaryButton(c, i18n.T("agent.start.confirm_btn")).Key("agent-start-confirm").Padding(space2, space10).Clicked() {
								if cli, name, ws, ok := a.consumeAgentStart(); ok {
									go a.StartHerdrAgent(ws, cli, name)
								}
							}
						default:
							if ui.Button(c, goLbl).Key("agent-start-launch").Label(goLbl).Padding(space2, space8).Clicked() {
								a.armAgentStart(wsTarget)
							}
						}
					})
				})
			})
		}
		if wsStatusMsg != "" {
			if wsStatusErr {
				kitWarningBanner(c, theme, wsStatusMsg)
			} else {
				ui.Text(c, wsStatusMsg).FontSize(typeMicro).TextColor(theme.TextMuted).Wrap()
			}
		}
	})
}

func (a *AppController) renderAgentManageControls(c *ui.Context, theme *ui.Theme, session agentsession.Session) {
	if !session.HerdrManaged || strings.TrimSpace(session.PaneID) == "" {
		return
	}
	zh := i18n.IsChinese()
	target := strings.TrimSpace(session.PaneID)
	sessionKey := agentSessionControlKey(session)
	a.noteAgentSessionShown(sessionKey)
	st := agentManageStateFor(a)
	st.mu.Lock()
	var (
		renameOpen    bool
		renameDraft   string
		promptOpen    bool
		promptDraft   string
		confirmArmed  bool
		revealConfirm bool
		sending       bool
		statusMsg     string
		statusErr     bool
	)
	if cs := st.sessionLocked(sessionKey, false); cs != nil {
		renameOpen = cs.renameOpen
		renameDraft = cs.renameDraft
		promptOpen = cs.promptOpen
		promptDraft = cs.promptDraft
		confirmArmed = agentSendArmed(cs, agentClock())
		if cs.confirmArmed && !confirmArmed {
			cs.confirmArmed = false // the confirmation expired unanswered
		}
		if confirmArmed && cs.scrollToConfirm {
			cs.scrollToConfirm = false
			revealConfirm = true
		}
		sending = cs.sending
		statusMsg = cs.statusMsg
		statusErr = cs.statusIsErr
	}
	watching := st.watching[target]
	st.mu.Unlock()

	ui.Column(c).Key("agent-manage-controls:" + sessionKey).FillWidth().Gap(space4).Children(func() {
		ui.Row(c).FillWidth().Wrap().Gap(space4).AlignItems(ui.Center).Children(func() {
			actionBtn := func(key, label string, active bool, fn func()) {
				b := ui.ButtonBase(c).Key(key+":"+sessionKey).Label(label).Padding(space2, space6).Radius(radius4).FocusRing(false)
				if active {
					b.Background(theme.Accent.Alpha(alphaSubtle)).Border(space1, theme.Accent.Alpha(alphaHalf))
				} else {
					b.Background(tileFill(theme)).Border(space1, hairline(theme))
				}
				fg := secondaryInk(theme)
				if active {
					fg = accentInk(theme, surfaceBase(theme))
				}
				b.Children(func() {
					ui.Text(c, label).FontSize(typeMicro).FontWeight(600).TextColor(fg).SingleLine()
				})
				if b.Clicked() {
					fn()
				}
			}

			if session.WorkspaceID != "" {
				actionBtn("agent-focus-ws", pickLang(zh, "切工作区", "Focus WS"), false, func() {
					go a.FocusHerdrWorkspace(session.WorkspaceID)
				})
			}
			actionBtn("agent-rename-toggle", pickLang(zh, "重命名", "Rename"), renameOpen, func() {
				st.mu.Lock()
				cs := st.sessionLocked(sessionKey, true)
				cs.renameOpen = !cs.renameOpen
				if cs.renameOpen && cs.renameDraft == "" {
					cs.renameDraft = nonEmptyOr(session.AgentName, session.Title)
				}
				st.pruneIfEmptyLocked(sessionKey)
				st.mu.Unlock()
			})
			watchLbl := pickLang(zh, "完成后提醒", "Watch Done")
			if watching {
				watchLbl = pickLang(zh, "监听中…", "Watching…")
			}
			actionBtn("agent-watch-done", watchLbl, watching, func() {
				a.WatchHerdrAgentCompletion(target, session.Title)
			})
			actionBtn("agent-send-toggle", pickLang(zh, "发送指令", "Send Prompt"), promptOpen, func() {
				st.mu.Lock()
				cs := st.sessionLocked(sessionKey, true)
				cs.promptOpen = !cs.promptOpen
				cs.confirmArmed = false
				cs.armedAt = time.Time{}
				st.pruneIfEmptyLocked(sessionKey)
				st.mu.Unlock()
			})
		})

		if statusMsg != "" {
			if statusErr {
				kitWarningBanner(c, theme, statusMsg)
			} else {
				ui.Text(c, statusMsg).FontSize(typeMicro).TextColor(theme.TextMuted).Wrap()
			}
		}

		if renameOpen {
			ui.Row(c).FillWidth().Gap(space4).AlignItems(ui.Center).Children(func() {
				in := ui.TextInput(c.Key("agent-rename-input:"+sessionKey), &renameDraft).
					Placeholder(pickLang(zh, "输入新名称", "New agent name")).Grow(1)
				if in.Changed() {
					st.mu.Lock()
					cs := st.sessionLocked(sessionKey, true)
					cs.renameDraft = renameDraft
					st.mu.Unlock()
				}
				applyLbl := pickLang(zh, "应用", "Apply")
				if ui.Button(c, applyLbl).Key("agent-rename-apply:"+sessionKey).Label(applyLbl).Padding(space2, space8).Clicked() {
					go a.RenameHerdrAgent(target, renameDraft)
				}
			})
		}

		if promptOpen {
			kitCard(c, theme, cardInset, func() {
				ui.Column(c).FillWidth().Padding(space6, space8).Gap(space4).Children(func() {
					ui.Row(c).FillWidth().Wrap().Gap(space4).Children(func() {
						for _, preset := range []string{"继续并修复", "总结当前改动", "仅只读检查测试"} {
							pCopy := preset
							pb := ui.ButtonBase(c).Key("agent-preset-"+pCopy+":"+sessionKey).Label(pCopy).Padding(space2, space6).Radius(radius4).
								Background(theme.Surface).Border(space1, hairline(theme)).FocusRing(false)
							pb.Children(func() {
								ui.Text(c, pCopy).FontSize(typeMicro).TextColor(secondaryInk(theme)).SingleLine()
							})
							if pb.Clicked() {
								st.mu.Lock()
								cs := st.sessionLocked(sessionKey, true)
								cs.promptDraft = pCopy
								cs.confirmArmed = false
								cs.armedAt = time.Time{}
								st.mu.Unlock()
							}
						}
					})
					in := ui.TextInput(c.Key("agent-prompt-input:"+sessionKey), &promptDraft).
						Placeholder(pickLang(zh, "输入终端指令（需二次确认）", "Prompt text (requires confirmation)")).FillWidth()
					if in.Changed() {
						st.mu.Lock()
						cs := st.sessionLocked(sessionKey, true)
						cs.promptDraft = promptDraft
						cs.confirmArmed = false
						cs.armedAt = time.Time{}
						st.mu.Unlock()
					}
					if confirmArmed {
						a.renderAgentSendSummary(c, theme, session, promptDraft)
					}
					ui.Row(c).FillWidth().Gap(space6).AlignItems(ui.Center).Children(func() {
						ui.Text(c, pickLang(zh, "目标: "+target, "Target: "+target)).FontSize(typeMicro).TextColor(theme.TextMuted).SingleLine().Grow(1)
						switch {
						case sending:
							// The send was consumed and is on its way: nothing to click twice.
							sendingLbl := i18n.T("agent.confirm.sending")
							ui.Button(c, sendingLbl).Key("agent-send-sending:"+sessionKey).Label(sendingLbl).Padding(space2, space8).Disabled(true)
						case !confirmArmed:
							armLbl := pickLang(zh, "准备发送", "Prepare Send")
							if ui.Button(c, armLbl).Key("agent-send-arm:"+sessionKey).Label(armLbl).Padding(space2, space8).Clicked() {
								a.armAgentSend(sessionKey)
							}
						default:
							cancelLbl := i18n.T("agent.confirm.cancel")
							if ui.Button(c, cancelLbl).Key("agent-send-cancel:"+sessionKey).Label(cancelLbl).Padding(space2, space8).Clicked() {
								st.mu.Lock()
								if cs := st.sessionLocked(sessionKey, false); cs != nil {
									cs.confirmArmed = false
									cs.armedAt = time.Time{}
								}
								st.mu.Unlock()
							}
							confirmLbl := pickLang(zh, "确认发送到终端", "Confirm Send")
							confirmBtn := ui.PrimaryButton(c, confirmLbl).Key("agent-send-confirm:"+sessionKey).Label(confirmLbl).Padding(space2, space10)
							if revealConfirm {
								confirmBtn.ScrollIntoView()
							}
							if confirmBtn.Clicked() {
								// Consume the armed confirmation before anything else: the
								// click that finds it gone (a double click) sends nothing.
								if draft, ok := a.consumeAgentSend(sessionKey); ok {
									go a.runHerdrPromptSend(sessionKey, target, draft, true)
								}
							}
						}
					})
				})
			})
		}
	})
}

// agentWorkspaceChipLimit is how many workspace chips the collapsed strip
// shows before folding the rest behind "+N".
const agentWorkspaceChipLimit = 6

// visibleAgentWorkspaces picks the chips the strip shows: all of them when
// open, else the first agentWorkspaceChipLimit — always including the active
// filter, so the chosen workspace never hides behind "+N" — and how many
// stay folded.
func visibleAgentWorkspaces(all []agentsession.HerdrWorkspace, active string, open bool) ([]agentsession.HerdrWorkspace, int) {
	if open || len(all) <= agentWorkspaceChipLimit {
		return all, 0
	}
	shown := append([]agentsession.HerdrWorkspace(nil), all[:agentWorkspaceChipLimit]...)
	if active != "" {
		inShown := false
		for _, ws := range shown {
			if ws.WorkspaceID == active {
				inShown = true
				break
			}
		}
		if !inShown {
			for _, ws := range all[agentWorkspaceChipLimit:] {
				if ws.WorkspaceID == active {
					shown[len(shown)-1] = ws
					break
				}
			}
		}
	}
	return shown, len(all) - len(shown)
}

// agentWorkspaceChipLabel is the name a workspace goes by in the UI: what herdr
// reported, sanitized, because it is drawn and read out by assistive tech.
func agentWorkspaceChipLabel(ws agentsession.HerdrWorkspace) string {
	return agentsession.SanitizeDiagnosticText(nonEmptyOr(strings.TrimSpace(ws.Label), strings.TrimSpace(ws.WorkspaceID)))
}

// agentWorkspaceLabelFor is the label of workspace id for a confirmation line,
// falling back to the (sanitized) id itself.
func agentWorkspaceLabelFor(workspaces []agentsession.HerdrWorkspace, id string) string {
	for _, ws := range workspaces {
		if ws.WorkspaceID == id {
			return agentWorkspaceChipLabel(ws)
		}
	}
	return agentsession.SanitizeDiagnosticText(strings.TrimSpace(id))
}

// agentLaunchSummary is the sentence of the launch confirmation: what will run,
// where, and under which name. wsID is the workspace that was armed; "" means
// none was known, and the launch then names no workspace at all.
func agentLaunchSummary(cli, name string, workspaces []agentsession.HerdrWorkspace, wsID string) string {
	var text string
	if strings.TrimSpace(wsID) == "" {
		text = i18n.Tf("agent.start.confirm_default", cli)
	} else {
		text = i18n.Tf("agent.start.confirm", cli, agentWorkspaceLabelFor(workspaces, wsID))
	}
	if name = strings.TrimSpace(name); name != "" {
		text += " · " + i18n.Tf("agent.start.name", agentsession.SanitizeDiagnosticText(name))
	}
	return text
}
