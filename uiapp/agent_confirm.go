package uiapp

import (
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/egoist/mygo/ui"
	"github.com/yeisme/clavis/pkg/core/agentsession"
	"github.com/yeisme/clavis/pkg/core/host"
	"github.com/yeisme/clavis/pkg/core/i18n"
)

// The confirmation steps of the Agent controls.
//
// "Prepare Send" arms a confirmation; "Confirm Send" consumes it. The consume
// is one atomic step under the state lock — check that it is still armed and
// unexpired, disarm it, mark the send in flight — and only then does the click
// start a goroutine. A second click finds nothing armed. The UI used to leave
// the button armed until the CLI returned, so a double click started a second
// `herdr agent prompt`; spec §4.6 forbids duplicate delivery, and a terminal
// cannot take a prompt back.

// agentSendArmed reports whether cs holds an armed, unexpired send confirmation.
func agentSendArmed(cs *agentSessionControlState, now time.Time) bool {
	return cs != nil && cs.confirmArmed && agentConfirmRemaining(cs.armedAt, now) > 0
}

// armAgentSend arms "Confirm Send" for the session. A draft is required, and
// nothing arms while a send for the session is still in flight.
func (c *AppController) armAgentSend(sessionKey string) bool {
	st := agentManageStateFor(c)
	st.mu.Lock()
	cs := st.sessionLocked(sessionKey, true)
	if cs == nil || cs.sending || strings.TrimSpace(cs.promptDraft) == "" {
		st.mu.Unlock()
		return false
	}
	cs.confirmArmed = true
	cs.armedAt = agentClock()
	cs.scrollToConfirm = true
	st.mu.Unlock()
	// Repaint at expiry so an unanswered confirmation disappears by itself.
	c.expireAgentConfirmsAfterTTL()
	c.triggerAgentManageRepaint()
	return true
}

// consumeAgentSend turns a click on "Confirm Send" into the draft to send, once.
// It reports false when the confirmation is gone (already consumed, expired,
// the draft edited, the session switched) or a send is already in flight.
func (c *AppController) consumeAgentSend(sessionKey string) (draft string, ok bool) {
	st := agentManageStateFor(c)
	st.mu.Lock()
	defer st.mu.Unlock()
	cs := st.sessionLocked(sessionKey, false)
	if cs == nil || cs.sending || !agentSendArmed(cs, agentClock()) {
		return "", false
	}
	cs.confirmArmed = false
	cs.armedAt = time.Time{}
	cs.sending = true
	cs.sentDraft = cs.promptDraft
	return cs.promptDraft, true
}

// beginAgentSend marks a send for the session as in flight; false when one
// already is. SendHerdrPrompt calls it, so every caller is guarded, not only
// the confirm button.
func (c *AppController) beginAgentSend(sessionKey string) bool {
	st := agentManageStateFor(c)
	st.mu.Lock()
	defer st.mu.Unlock()
	cs := st.sessionLocked(sessionKey, true)
	if cs == nil || cs.sending {
		return false
	}
	cs.sending = true
	return true
}

func (c *AppController) endAgentSend(sessionKey string) {
	st := agentManageStateFor(c)
	st.mu.Lock()
	if cs := st.sessionLocked(sessionKey, false); cs != nil {
		cs.sending = false
		st.pruneIfEmptyLocked(sessionKey)
	}
	st.mu.Unlock()
	c.triggerAgentManageRepaint()
}

// disarmAgentConfirms cancels every armed send and the armed launch (Esc, and
// whenever the confirmations are no longer what the user is looking at). It
// reports whether it cancelled a LIVE confirmation, so Esc only falls through
// to "leave" when there was none. A confirmation that has already expired is
// cleared too, but it does not count: Esc must not be swallowed by a card the
// user already saw disappear.
func (c *AppController) disarmAgentConfirms() bool {
	st := agentManageStateFor(c)
	now := agentClock()
	st.mu.Lock()
	cancelled := false
	for key, cs := range st.sessions {
		if cs == nil || !cs.confirmArmed {
			continue
		}
		if agentSendArmed(cs, now) {
			cancelled = true
		}
		cs.confirmArmed = false
		cs.armedAt = time.Time{}
		st.pruneIfEmptyLocked(key)
	}
	if st.startArmed {
		if agentConfirmRemaining(st.startArmedAt, now) > 0 {
			cancelled = true
		}
		st.startArmed = false
		st.startArmedAt = time.Time{}
		st.startArmedWS = ""
	}
	st.mu.Unlock()
	if cancelled {
		c.triggerAgentManageRepaint()
	}
	return cancelled
}

// sweepExpiredAgentConfirms clears confirmations whose TTL has run out, so an
// expired one never lingers in state (it could not be consumed anyway).
func (c *AppController) sweepExpiredAgentConfirms() {
	st := agentManageStateFor(c)
	now := agentClock()
	st.mu.Lock()
	for key, cs := range st.sessions {
		if cs != nil && cs.confirmArmed && !agentSendArmed(cs, now) {
			cs.confirmArmed = false
			cs.armedAt = time.Time{}
			st.pruneIfEmptyLocked(key)
		}
	}
	if st.startArmed && agentConfirmRemaining(st.startArmedAt, now) == 0 {
		st.startArmed = false
		st.startArmedAt = time.Time{}
		st.startArmedWS = ""
	}
	st.mu.Unlock()
}

// expireAgentConfirmsAfterTTL repaints the controls when a confirmation armed
// now runs out, so an unanswered card disappears from an otherwise idle surface.
func (c *AppController) expireAgentConfirmsAfterTTL() {
	time.AfterFunc(agentConfirmTTL, func() {
		if c.isClosed() {
			return
		}
		c.sweepExpiredAgentConfirms()
		c.triggerAgentManageRepaint()
	})
}

// noteAgentSessionShown records which session the controls are drawn for. A
// confirmation belongs to what the user was looking at (spec §4.1): when the
// controls move to another session, every armed send is dropped, so coming
// back to the first one finds Prepare Send again, never a still-live Confirm.
func (c *AppController) noteAgentSessionShown(sessionKey string) {
	st := agentManageStateFor(c)
	st.mu.Lock()
	moved := st.shownKey != "" && st.shownKey != sessionKey
	st.shownKey = sessionKey
	if moved {
		for key, cs := range st.sessions {
			if cs != nil && cs.confirmArmed {
				cs.confirmArmed = false
				cs.armedAt = time.Time{}
				st.pruneIfEmptyLocked(key)
			}
		}
	}
	st.mu.Unlock()
}

// armAgentStart arms "Confirm launch" for the workspace the summary names.
// Launching spawns a process, so it takes the same arm-then-confirm step as a
// prompt. The workspace is recorded WITH the arm: the confirmation consumes
// exactly (cli, name, workspace) as the user read them, not whatever the
// workspace list looks like when the click lands.
func (c *AppController) armAgentStart(workspaceID string) {
	st := agentManageStateFor(c)
	st.mu.Lock()
	if st.starting || strings.TrimSpace(st.startCLI) == "" {
		st.mu.Unlock()
		return
	}
	st.startArmed = true
	st.startArmedAt = agentClock()
	st.startArmedWS = strings.TrimSpace(workspaceID)
	st.mu.Unlock()
	c.expireAgentConfirmsAfterTTL()
	c.triggerAgentManageRepaint()
}

// disarmAgentStart drops an armed launch: its inputs changed, so what the user
// confirmed is no longer what would run.
func (c *AppController) disarmAgentStart() {
	st := agentManageStateFor(c)
	st.mu.Lock()
	st.startArmed = false
	st.startArmedAt = time.Time{}
	st.startArmedWS = ""
	st.mu.Unlock()
}

// consumeAgentStart is the launch counterpart of consumeAgentSend. It returns
// the workspace that was armed, which may differ from the first workspace the
// list shows now.
func (c *AppController) consumeAgentStart() (cli, name, workspaceID string, ok bool) {
	st := agentManageStateFor(c)
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.starting || !st.startArmed || agentConfirmRemaining(st.startArmedAt, agentClock()) == 0 {
		return "", "", "", false
	}
	st.startArmed = false
	st.startArmedAt = time.Time{}
	ws := st.startArmedWS
	st.startArmedWS = ""
	return st.startCLI, st.startName, ws, true
}

func (c *AppController) beginAgentStart() bool {
	st := agentManageStateFor(c)
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.starting {
		return false
	}
	st.starting = true
	return true
}

func (c *AppController) endAgentStart() {
	st := agentManageStateFor(c)
	st.mu.Lock()
	st.starting = false
	st.mu.Unlock()
	c.triggerAgentManageRepaint()
}

var errAgentOpInProgress = errors.New("agent operation already in progress")

// agentOpInProgress is the result of a gated operation refused because the
// same one is already running.
func agentOpInProgress(code string) host.OperationResult {
	return host.OperationResult{State: host.StateFailed, Code: code, ObservedAt: time.Now(), Retryable: false}
}

// agentHiddenRune reports a character that would reach the agent's terminal
// without being visible in a plain text preview: control characters (Esc, CR,
// BEL, …) other than newline and tab, and invisible formatting characters
// (zero-width, bidi overrides, "tag" characters, line/paragraph separators).
func agentHiddenRune(r rune) bool {
	if r == '\n' || r == '\t' {
		return false
	}
	return unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp)
}

// agentPromptPreview is the prompt as the confirmation shows it: what will be
// typed, with every hidden character spelled out as [U+XXXX] (and counted), cut
// at maxRunes so a long paste cannot push the confirm button off the screen.
// Surrounding blanks are not shown. hidden counts the WHOLE draft, shown or not.
func agentPromptPreview(draft string, maxRunes int) (preview string, hidden int) {
	for _, r := range draft {
		if agentHiddenRune(r) {
			hidden++
		}
	}
	var b strings.Builder
	shown, started := 0, false
	cut := false
	for i, r := range draft {
		tok := string(r)
		switch {
		case agentHiddenRune(r):
			tok = fmt.Sprintf("[U+%04X]", r)
		case !started && unicode.IsSpace(r):
			continue
		}
		started = true
		n := utf8.RuneCountInString(tok)
		if shown+n > maxRunes {
			cut = strings.TrimSpace(draft[i:]) != ""
			break
		}
		b.WriteString(tok)
		shown += n
	}
	out := strings.TrimRightFunc(b.String(), unicode.IsSpace)
	if cut {
		out += "…"
	}
	return out, hidden
}

// agentSendWarning is what the user should know about the target's live state
// before the text lands in its terminal; empty when the state needs no remark.
func agentSendWarning(s agentsession.Session) string {
	if agentStatusUnknown(s) {
		return i18n.T("agent.confirm.warn.unknown")
	}
	switch classifyAgentSessionLane(s) {
	case agentLaneApproval:
		return i18n.T("agent.confirm.warn.approval")
	case agentLaneRunning:
		return i18n.T("agent.confirm.warn.running")
	case agentLaneDone:
		return i18n.T("agent.confirm.warn.done")
	}
	return ""
}

const agentPromptPreviewRunes = 240

// renderAgentSendSummary is the confirmation card shown once "Prepare Send"
// has armed: where the text goes, what state that agent is in right now, and
// the exact text. The state line reads the cached discovery, and the control
// plane re-verifies the live target again immediately before it sends.
func (a *AppController) renderAgentSendSummary(c *ui.Context, theme *ui.Theme, session agentsession.Session, draft string) {
	lane := classifyAgentSessionLane(session)
	title := agentsession.SanitizeDiagnosticText(nonEmptyOr(session.Title, session.PaneID))
	preview, hidden := agentPromptPreview(draft, agentPromptPreviewRunes)
	ui.Column(c).Key("agent-send-summary:" + agentSessionControlKey(session)).Label("agent-send-summary").FillWidth().Gap(space4).Children(func() {
		ui.Text(c, i18n.Tf("agent.confirm.title", title)).FontSize(typeMeta).FontWeight(600).TextColor(theme.Text).Wrap()
		meta := joinNonEmptyStrings([]string{agentSessionStatusText(session), strings.TrimSpace(session.PaneID), agentWhere(session)}, " · ")
		ui.Text(c, meta).FontSize(typeMicro).TextColor(secondaryInk(theme)).Wrap()
		if warn := agentSendWarning(session); warn != "" {
			if lane == agentLaneApproval || agentStatusUnknown(session) {
				kitWarningBanner(c, theme, warn)
			} else {
				ui.Text(c, warn).FontSize(typeMicro).TextColor(secondaryInk(theme)).Wrap()
			}
		}
		if hidden > 0 {
			// What the user cannot see can still be typed into a terminal.
			kitWarningBanner(c, theme, i18n.Tf("agent.confirm.hidden", hidden))
		}
		kitInsetWell(c, theme, func() {
			ui.Text(c, i18n.T("agent.confirm.preview")).FontSize(typeMicro).FontWeight(600).TextColor(theme.TextMuted).SingleLine()
			ui.Text(c, preview).Key("agent-send-preview").Font("monospace").FontSize(typeMicro).TextColor(theme.Text).Wrap()
		})
		ui.Text(c, i18n.Tf("agent.confirm.expires", int(agentConfirmTTL/time.Second))).FontSize(typeMicro).FontFeatures("tnum").TextColor(theme.TextMuted).Wrap()
	})
}
