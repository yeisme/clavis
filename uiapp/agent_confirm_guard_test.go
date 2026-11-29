package uiapp

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/yeisme/clavis/pkg/core/agentsession"
	"github.com/yeisme/clavis/pkg/core/clipboard"
	"github.com/yeisme/clavis/pkg/core/config"
	"github.com/yeisme/clavis/pkg/core/engine"
	"github.com/yeisme/clavis/pkg/core/host"
	"github.com/yeisme/clavis/pkg/core/i18n"
)

func herdrUsageForUITest(section string) string {
	_, source, _, ok := runtime.Caller(0)
	if !ok {
		return ""
	}
	data, err := os.ReadFile(filepath.Join(filepath.Dir(source), "..", "pkg", "core", "agentsession", "testdata", "herdr-0.9.5-usage.txt"))
	if err != nil {
		return ""
	}
	marker := "### " + section
	start := strings.Index(string(data), marker)
	if start < 0 {
		return ""
	}
	start = strings.IndexByte(string(data[start:]), '\n') + start + 1
	rest := string(data[start:])
	if end := strings.Index(rest, "\n### "); end >= 0 {
		rest = rest[:end]
	}
	return strings.TrimSpace(rest)
}

// blockingSendCLI is a Herdr CLI whose `agent prompt` blocks until released, so a
// test can observe what a second click does while the first prompt is in flight.
type blockingSendCLI struct {
	mu          sync.Mutex
	calls       []string
	promptCalls int
	release     chan struct{}
	agents      string
	workspc     string
}

func newBlockingSendCLI() *blockingSendCLI {
	return &blockingSendCLI{
		release: make(chan struct{}),
		workspc: `{"result":{"workspaces":[{"workspace_id":"w4","label":"clavis","number":4}]}}`,
		agents:  `{"result":{"agents":[{"agent":"codex","agent_session":{"value":"s-1"},"agent_status":"working","name":"coder","pane_id":"w4:p1","workspace_id":"w4"}]}}`,
	}
}

func (b *blockingSendCLI) LookPath(string) (string, error) { return "/fake/herdr", nil }

func (b *blockingSendCLI) Output(ctx context.Context, _ string, args ...string) ([]byte, error) {
	joined := strings.Join(args, " ")
	b.mu.Lock()
	b.calls = append(b.calls, joined)
	b.mu.Unlock()
	switch {
	case len(args) >= 2 && args[0] == "agent" && args[1] == "list":
		return []byte(b.agents), nil
	case len(args) >= 2 && args[0] == "workspace" && args[1] == "list":
		return []byte(b.workspc), nil
	case len(args) == 1 && args[0] == "status":
		return []byte("status: running\nversion: 0.9.5\nendpoint_compatible: yes\n"), nil
	case len(args) == 2 && args[0] == "agent" && args[1] == "--help":
		return []byte(herdrUsageForUITest("herdr agent --help")), nil
	case len(args) == 3 && args[0] == "agent" && args[1] == "prompt" && args[2] == "--help":
		return []byte(herdrUsageForUITest("herdr agent prompt --help")), nil
	case len(args) == 3 && args[0] == "agent" && args[1] == "wait" && args[2] == "--help":
		return []byte(herdrUsageForUITest("herdr agent wait --help")), nil
	case len(args) == 3 && args[0] == "agent" && args[1] == "start" && args[2] == "--help":
		return []byte(herdrUsageForUITest("herdr agent start --help")), nil
	case len(args) >= 2 && args[0] == "agent" && args[1] == "prompt":
		b.mu.Lock()
		b.promptCalls++
		b.mu.Unlock()
		select {
		case <-b.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return []byte("{}"), nil
}

func (b *blockingSendCLI) sends() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.promptCalls
}

func (b *blockingSendCLI) callCount(prefix string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := 0
	for _, c := range b.calls {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

// waitAgentStartupSettled waits for the agent discovery every controller starts
// in the background. In a cold process it takes ~1.5 s even against an instant
// mock CLI, and a discovery that lands after a test installed its fixtures
// replaces them; so a test waits for it here, with a deadline generous enough
// for a loaded machine (the happy path returns as soon as it is done).
func waitAgentStartupSettled(t *testing.T, ctrl *AppController) {
	t.Helper()
	waitUntil(t, 30*time.Second, func() bool {
		r := ctrl.agentRecordedOperationResult()
		return !ctrl.agentRefreshing() && r.State != "" && r.State != host.StateRefreshing
	}, "the startup agent discovery should settle")
}

func newHerdrControllerForTest(t *testing.T, cli agentsession.CommandExecutor) *AppController {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	cfgStore := config.NewConfigStore(t.TempDir())
	if _, err := cfgStore.LoadOrInitialize(); err != nil {
		t.Fatal(err)
	}
	ctrl := NewAppController(Options{
		ConfigStore:     cfgStore,
		ClipboardStore:  clipboard.NewMemoryStore(clipboard.NewPrivacyFilter()),
		HerdrExecutor:   cli,
		ClipboardWriter: func(string) {},
	})
	t.Cleanup(ctrl.Close)
	waitAgentStartupSettled(t, ctrl)
	return ctrl
}

func agentSessionForGuardTest(status agentsession.Status, pendingReview bool) agentsession.Session {
	return agentsession.Session{
		ID: "s-1", Provider: "codex", Title: "Coder", AgentName: "coder",
		PaneID: "w4:p1", WorkspaceID: "w4", WorkspaceLabel: "clavis",
		Status: status, PendingReview: pendingReview, LastActivityAt: time.Now(), HerdrManaged: true,
	}
}

// openAgentPromptForTest renders the Agent tab on one session with its prompt
// composer open and a draft typed, and returns the tester.
func openAgentPromptForTest(t *testing.T, ctrl *AppController, s agentsession.Session, draft string) *ui.Tester {
	t.Helper()
	settleAgentTabForTest(t, ctrl, []agentsession.Session{s}, nil, host.OperationResult{State: host.StateReady, ObservedAt: time.Now()})
	st := agentManageStateFor(ctrl)
	st.mu.Lock()
	cs := st.sessionLocked(agentSessionControlKey(s), true)
	cs.promptOpen = true
	cs.promptDraft = draft
	st.mu.Unlock()
	w, h := PreferredCapsuleSize(engine.PhaseOmnibox, ctrl.Config().Main.Appearance)
	tt := ui.NewTester(ctrl.CapsuleView, w, h)
	tt.Frame()
	return tt
}

// Two quick clicks on "Confirm Send" must deliver the prompt once. The UI used
// to keep the confirm button armed until the CLI returned, so a double click
// started a second `herdr agent prompt` (spec §4.6 forbids duplicate delivery).
func TestAgentConfirmSendDoubleClickDeliversOnce(t *testing.T) {
	prev := i18n.Current()
	defer i18n.SetLanguage(prev)
	i18n.SetLanguage(i18n.English)

	cli := newBlockingSendCLI()
	ctrl := newHerdrControllerForTest(t, cli)
	tt := openAgentPromptForTest(t, ctrl, agentSessionForGuardTest(agentsession.StatusWaiting, false), "continue")

	if err := tt.Click("Prepare Send"); err != nil {
		t.Fatalf("Prepare Send: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Confirm Send"); err != nil {
		t.Fatalf("first Confirm Send: %v", err)
	}
	tt.Frame()
	// After the first click the control is gone: a second click has nowhere to land.
	if err := tt.Click("Confirm Send"); err == nil {
		t.Fatal("Confirm Send is still on screen after it was clicked: a second click would find it")
	}
	tt.Frame()

	waitUntil(t, 2*time.Second, func() bool { return cli.sends() >= 1 }, "first send reaches the CLI")
	time.Sleep(150 * time.Millisecond) // give a duplicate goroutine time to arrive
	close(cli.release)
	if got := cli.sends(); got != 1 {
		t.Fatalf("double-clicking Confirm Send ran `agent prompt` %d times, want exactly 1", got)
	}
}

// The backend (pkg/core/agentsession) returns hard-coded Chinese messages. The
// English UI must show English: the control surface maps the stable result
// Code to a localized string instead of echoing Message.
func TestAgentControlStatusIsLocalizedByCode(t *testing.T) {
	prev := i18n.Current()
	defer i18n.SetLanguage(prev)

	cli := newBlockingSendCLI()
	ctrl := newHerdrControllerForTest(t, cli)
	waitUntil(t, 3*time.Second, func() bool { return len(ctrl.cachedAgentWorkspaces()) > 0 }, "workspace cached")

	for _, lang := range []i18n.Language{i18n.English, i18n.Chinese} {
		i18n.SetLanguage(lang)
		if _, err := ctrl.SendHerdrPrompt("w4:p1", "continue", false); err == nil {
			t.Fatal("unconfirmed send must fail")
		}
		st := agentManageStateFor(ctrl)
		st.mu.Lock()
		cs := st.sessionLocked("w4:p1", false)
		var msg string
		if cs != nil {
			msg = cs.statusMsg
		}
		st.mu.Unlock()
		if strings.TrimSpace(msg) == "" {
			t.Fatalf("lang=%v: expected a visible status message after a rejected send", lang)
		}
		if lang == i18n.English && hasHanRune(msg) {
			t.Fatalf("English UI leaked the backend's Chinese message: %q", msg)
		}
		if lang == i18n.Chinese && !hasHanRune(msg) {
			t.Fatalf("Chinese UI should localize the rejection, got %q", msg)
		}
	}
}

// ------------------------------------------------------------------ TTL --

func fakeAgentClock(t *testing.T) (advance func(time.Duration)) {
	t.Helper()
	var mu sync.Mutex
	cur := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	t.Cleanup(setAgentClockForTest(func() time.Time { mu.Lock(); defer mu.Unlock(); return cur }))
	return func(d time.Duration) { mu.Lock(); cur = cur.Add(d); mu.Unlock() }
}

// Armed intent that nobody acts on must not wait for a stray click: "Confirm
// Send" is only there for agentConfirmTTL.
func TestAgentConfirmSendExpiresWithTheTTL(t *testing.T) {
	useEnglish(t)
	advance := fakeAgentClock(t)
	cli := newBlockingSendCLI()
	ctrl := newHerdrControllerForTest(t, cli)
	s := agentSessionForGuardTest(agentsession.StatusWaiting, false)
	tt := openAgentPromptForTest(t, ctrl, s, "continue")

	if err := tt.Click("Prepare Send"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if _, ok := tt.Find("Confirm Send"); !ok {
		t.Fatal("Prepare Send did not arm the confirmation")
	}
	advance(agentConfirmTTL - time.Second)
	tt.Frame()
	if _, ok := tt.Find("Confirm Send"); !ok {
		t.Fatal("the confirmation must still be armed a second before its TTL")
	}
	advance(2 * time.Second)
	tt.Frame()
	if _, ok := tt.Find("Confirm Send"); ok {
		t.Fatal("an unanswered confirmation outlived its TTL")
	}
	if _, ok := tt.Find("Prepare Send"); !ok {
		t.Fatalf("after expiry the controls must offer Prepare Send again; texts=%v", tt.Texts())
	}
	if draft, ok := ctrl.consumeAgentSend(agentSessionControlKey(s)); ok {
		t.Fatalf("an expired confirmation was consumable (draft %q)", draft)
	}
	if n := cli.sends(); n != 0 {
		t.Fatalf("an expired confirmation sent %d prompts", n)
	}
}

func TestAgentConfirmIsDisarmedByEveryEditThatChangesWhatWasConfirmed(t *testing.T) {
	useEnglish(t)
	fakeAgentClock(t)
	cli := newBlockingSendCLI()
	ctrl := newHerdrControllerForTest(t, cli)
	s := agentSessionForGuardTest(agentsession.StatusWaiting, false)
	key := agentSessionControlKey(s)
	tt := openAgentPromptForTest(t, ctrl, s, "continue")
	if !ctrl.armAgentSend(key) {
		t.Fatal("arm failed")
	}
	tt.Frame()

	// A preset replaces the draft: what was armed is not what would be sent.
	if err := tt.Click("总结当前改动"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if _, ok := tt.Find("Confirm Send"); ok {
		t.Fatal("choosing a preset left the old confirmation armed")
	}
	// Arming needs a draft: nothing to confirm, nothing arms.
	st := agentManageStateFor(ctrl)
	st.mu.Lock()
	st.sessionLocked(key, true).promptDraft = "   "
	st.mu.Unlock()
	if ctrl.armAgentSend(key) {
		t.Fatal("a blank draft armed a confirmation")
	}
}

// ---------------------------------------------------------------- summary --

func TestAgentSendSummaryShowsTargetStateAndTheExactText(t *testing.T) {
	useEnglish(t)
	fakeAgentClock(t)
	cli := newBlockingSendCLI()
	ctrl := newHerdrControllerForTest(t, cli)
	tt := openAgentPromptForTest(t, ctrl, agentSessionForGuardTest(agentsession.StatusWaiting, true), "continue and fix")
	if err := tt.Click("Prepare Send"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	for _, want := range []string{
		"Send to Coder",
		"▲ Awaiting approval · w4:p1 · clavis",
		"This agent is awaiting approval — your text will be typed at its prompt.",
		"Text to send",
		"continue and fix",
		"Cancels itself after 12s · Esc cancels",
	} {
		if !tt.HasText(want) {
			t.Errorf("the confirmation does not show %q; texts=%v", want, tt.Texts())
		}
	}
	// A running agent gets a different remark, and no approval banner.
	ctrl2 := newHerdrControllerForTest(t, newBlockingSendCLI())
	tt2 := openAgentPromptForTest(t, ctrl2, agentSessionForGuardTest(agentsession.StatusRunning, false), "ok")
	if err := tt2.Click("Prepare Send"); err != nil {
		t.Fatal(err)
	}
	tt2.Frame()
	if !tt2.HasText("This agent is mid-turn — the text queues in its terminal input.") || tt2.HasText("awaiting approval — your text") {
		t.Errorf("running agent's confirmation remark wrong; texts=%v", tt2.Texts())
	}
}

func TestAgentPromptPreviewCutsLongTextAndKeepsShortTextExact(t *testing.T) {
	if got, hidden := agentPromptPreview("  keep me exact  ", 240); got != "keep me exact" || hidden != 0 {
		t.Fatalf("short text = %q (hidden %d)", got, hidden)
	}
	if got, _ := agentPromptPreview("line one\n\tline two", 240); got != "line one\n\tline two" {
		t.Fatalf("newlines and tabs are text, not hidden characters: %q", got)
	}
	long := strings.Repeat("字", 300)
	got, _ := agentPromptPreview(long, 240)
	if want := strings.Repeat("字", 240) + "…"; got != want {
		t.Fatalf("a long paste must be cut on rune boundaries at 240 + an ellipsis; got %d runes", len([]rune(got)))
	}
	// Exactly at the limit nothing is cut, and a tail of blanks is not "more text".
	if got, _ := agentPromptPreview(strings.Repeat("a", 240)+"   ", 240); got != strings.Repeat("a", 240) {
		t.Fatalf("a tail of blanks must not add an ellipsis: %d runes", len([]rune(got)))
	}
}

// What the user cannot see can still be typed into a terminal: an Esc sequence,
// a carriage return that overwrites the line, a zero-width space, a bidi
// override that reorders what is read. The confirmation spells each of them out
// and says how many there are.
func TestAgentPromptPreviewSpellsOutHiddenCharacters(t *testing.T) {
	text := "echo hi\x1b[201~ rm\rok\u200bgo\u202eend\U000E0041x"
	got, hidden := agentPromptPreview(text, 240)
	for _, token := range []string{"[U+001B]", "[U+000D]", "[U+200B]", "[U+202E]", "[U+E0041]"} {
		if !strings.Contains(got, token) {
			t.Errorf("the preview does not spell out %s: %q", token, got)
		}
	}
	if hidden != 5 {
		t.Errorf("hidden = %d, want 5", hidden)
	}
	for _, r := range got {
		if agentHiddenRune(r) {
			t.Errorf("the preview still contains an invisible character U+%04X: %q", r, got)
		}
	}
	// Ordinary text, in any script, has nothing to declare.
	if _, hidden := agentPromptPreview("继续并修复 — ok · 😀 \u00a0x", 240); hidden != 0 {
		t.Errorf("ordinary text reported %d hidden characters", hidden)
	}
	// The count covers the whole draft, even the part the preview cuts off.
	long := strings.Repeat("a", 300) + "\x1b"
	if _, hidden := agentPromptPreview(long, 50); hidden != 1 {
		t.Errorf("a control character past the cut must still be counted; hidden = %d", hidden)
	}
}

// -------------------------------------------------------------- in flight --

func TestSendHerdrPromptRefusesASecondSendWhileOneIsInFlight(t *testing.T) {
	useEnglish(t)
	cli := newBlockingSendCLI()
	ctrl := newHerdrControllerForTest(t, cli)
	done := make(chan error, 1)
	go func() {
		_, err := ctrl.SendHerdrPrompt("w4:p1", "one", true)
		done <- err
	}()
	waitUntil(t, 3*time.Second, func() bool { return cli.sends() == 1 }, "the first send reaches the CLI")

	res, err := ctrl.SendHerdrPrompt("w4:p1", "two", true)
	if err == nil || res.Code != "send_in_progress" {
		t.Fatalf("a second send while one is in flight: res=%+v err=%v, want a send_in_progress refusal", res, err)
	}
	if n := cli.sends(); n != 1 {
		t.Fatalf("the refused send reached the CLI: %d sends", n)
	}
	st := agentManageStateFor(ctrl)
	st.mu.Lock()
	msg := ""
	if cs := st.sessionLocked("w4:p1", false); cs != nil {
		msg = cs.statusMsg
	}
	st.mu.Unlock()
	if msg != "A send to this agent is already in progress." {
		t.Fatalf("the refusal is not explained to the user: %q", msg)
	}

	close(cli.release)
	if err := <-done; err != nil {
		t.Fatalf("the first send failed: %v", err)
	}
	if _, err := ctrl.SendHerdrPrompt("w4:p1", "three", true); err != nil {
		t.Fatalf("once the first send returned, a new send must be possible: %v", err)
	}
	if n := cli.sends(); n != 2 {
		t.Fatalf("sends = %d, want 2 (one, three)", n)
	}
}

// A known Herdr contract failure is never retried and keeps the user's draft.
func TestSendHerdrPromptContractFailureKeepsTheDraft(t *testing.T) {
	useEnglish(t)
	cli := &mockHerdrManageCLI{
		workspc:   `{"result":{"workspaces":[{"workspace_id":"w4","label":"clavis"}]}}`,
		agents:    `{"result":{"agents":[{"agent":"codex","agent_session":{"value":"s-1"},"agent_status":"working","name":"coder","pane_id":"w4:p1","workspace_id":"w4"}]}}`,
		promptErr: errors.New("eof"),
	}
	ctrl := newHerdrControllerForTest(t, cli)
	waitUntil(t, 3*time.Second, func() bool { s, _ := ctrl.cachedAgentData(); return len(s) > 0 }, "session discovered")
	st := agentManageStateFor(ctrl)
	st.mu.Lock()
	cs := st.sessionLocked("w4:p1", true)
	cs.promptOpen, cs.promptDraft, cs.confirmArmed, cs.armedAt = true, "do it", true, agentClock()
	st.mu.Unlock()

	res, err := ctrl.SendHerdrPrompt("w4:p1", "do it", true)
	if err == nil || res.State != host.StateFailed || res.Code != "herdr_cli_contract" || res.Retryable {
		t.Fatalf("a contract failure must be failed and non-retryable: res=%+v err=%v", res, err)
	}
	st.mu.Lock()
	cs = st.sessionLocked("w4:p1", false)
	var open bool
	var draft, msg string
	var armed, errFlag bool
	if cs != nil {
		open, draft, armed, msg, errFlag = cs.promptOpen, cs.promptDraft, cs.confirmArmed, cs.statusMsg, cs.statusIsErr
	}
	st.mu.Unlock()
	if !open || draft != "do it" || armed {
		t.Fatalf("the known failure did not preserve the draft: open=%v draft=%q armed=%v", open, draft, armed)
	}
	if !strings.Contains(msg, "Herdr CLI contract") || !errFlag {
		t.Fatalf("status = %q (error=%v), want the contract warning", msg, errFlag)
	}
	sends := func() (n int, reads bool) {
		cli.mu.Lock()
		defer cli.mu.Unlock()
		for _, c := range cli.calls {
			if strings.HasPrefix(c, "agent prompt w4:p1") {
				n++
			}
			if strings.HasPrefix(c, "agent read") {
				reads = true
			}
		}
		return n, reads
	}
	if n, _ := sends(); n != 1 {
		t.Fatalf("`agent prompt` ran %d times after a contract failure, want exactly 1", n)
	}
}

// -------------------------------------------------------------------- Esc --

func TestEscCancelsAnArmedSendBeforeAnythingElse(t *testing.T) {
	useEnglish(t)
	fakeAgentClock(t)
	cli := newBlockingSendCLI()
	ctrl := newHerdrControllerForTest(t, cli)
	tt := openAgentPromptForTest(t, ctrl, agentSessionForGuardTest(agentsession.StatusWaiting, false), "continue")
	if err := tt.Click("Prepare Send"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if _, ok := tt.Find("Confirm Send"); !ok {
		t.Fatal("not armed")
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if _, ok := tt.Find("Confirm Send"); ok {
		t.Fatal("Esc left the send armed")
	}
	if st := ctrl.State(); st.Phase != engine.PhaseOmnibox || st.OmniboxTab != config.TabAgent {
		t.Fatalf("the first Esc must only cancel the confirmation; phase=%q tab=%q", st.Phase, st.OmniboxTab)
	}
	if n := cli.sends(); n != 0 {
		t.Fatalf("Esc sent a prompt: %d", n)
	}
}

// ------------------------------------------------------------------ launch --

func launchCLIForTest() *mockHerdrManageCLI {
	return &mockHerdrManageCLI{
		workspc: `{"result":{"workspaces":[{"workspace_id":"w4","label":"clavis","number":4}]}}`,
		agents:  `{"result":{"agents":[{"agent":"codex","agent_session":{"value":"s-1"},"agent_status":"working","name":"coder","pane_id":"w4:p1","workspace_id":"w4"}]}}`,
	}
}

func startCalls(cli *mockHerdrManageCLI) []string {
	cli.mu.Lock()
	defer cli.mu.Unlock()
	var out []string
	for _, c := range cli.calls {
		if strings.HasPrefix(c, "agent start") {
			out = append(out, c)
		}
	}
	return out
}

// Launching spawns a process. It takes the same arm-then-confirm step as a
// prompt, and a double click on the confirmation starts one agent, not two.
func TestStartAgentTakesAnArmThenConfirmStepAndIsGuarded(t *testing.T) {
	useEnglish(t)
	fakeAgentClock(t)
	cli := launchCLIForTest()
	ctrl := newHerdrControllerForTest(t, cli)
	waitUntil(t, 3*time.Second, func() bool { return len(ctrl.cachedAgentWorkspaces()) > 0 }, "workspace cached")
	settleAgentTabForTest(t, ctrl, []agentsession.Session{agentSessionForGuardTest(agentsession.StatusRunning, false)}, nil, host.OperationResult{State: host.StateReady, ObservedAt: time.Now()})
	w, h := PreferredCapsuleSize(engine.PhaseOmnibox, ctrl.Config().Main.Appearance)
	tt := ui.NewTester(ctrl.CapsuleView, w, h)
	tt.Frame()

	if err := tt.Click("+ Start"); err != nil {
		t.Fatalf("+ Start: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Launch"); err != nil {
		t.Fatalf("Launch: %v", err)
	}
	tt.Frame()
	if n := len(startCalls(cli)); n != 0 {
		t.Fatalf("Launch started an agent without a confirmation (%d starts)", n)
	}
	if !tt.HasText("Start codex in clavis?") {
		t.Fatalf("the launch confirmation does not say what will run and where; texts=%v", tt.Texts())
	}

	if err := tt.Click("Confirm launch"); err != nil {
		t.Fatalf("Confirm launch: %v", err)
	}
	tt.Frame()
	_ = tt.Click("Confirm launch") // the double click: the confirmation is spent
	waitUntil(t, 3*time.Second, func() bool {
		st := agentManageStateFor(ctrl)
		st.mu.Lock()
		defer st.mu.Unlock()
		return strings.Contains(st.statusMsg, "Herdr start requires")
	}, "the disabled launch reports the pane requirement")
	if calls := startCalls(cli); len(calls) != 0 {
		t.Fatalf("disabled launch reached the CLI: %v", calls)
	}
}

func TestStartAgentConfirmationIsDroppedWhenItsInputsChange(t *testing.T) {
	useEnglish(t)
	fakeAgentClock(t)
	cli := launchCLIForTest()
	ctrl := newHerdrControllerForTest(t, cli)
	waitUntil(t, 3*time.Second, func() bool { return len(ctrl.cachedAgentWorkspaces()) > 0 }, "workspace cached")
	settleAgentTabForTest(t, ctrl, []agentsession.Session{agentSessionForGuardTest(agentsession.StatusRunning, false)}, nil, host.OperationResult{State: host.StateReady, ObservedAt: time.Now()})
	w, h := PreferredCapsuleSize(engine.PhaseOmnibox, ctrl.Config().Main.Appearance)
	tt := ui.NewTester(ctrl.CapsuleView, w, h)
	tt.Frame()
	if err := tt.Click("+ Start"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if err := tt.Click("Launch"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !tt.HasText("Start codex in clavis?") {
		t.Fatal("not armed")
	}
	// Picking another CLI changes what would run: the old confirmation must not stand.
	if err := tt.Click("claude"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if tt.HasText("Start codex in clavis?") || tt.HasText("Confirm launch") {
		t.Fatalf("choosing another CLI left the launch armed; texts=%v", tt.Texts())
	}
	if _, ok := tt.Find("Launch"); !ok {
		t.Fatal("Launch must be offered again")
	}
	if n := len(startCalls(cli)); n != 0 {
		t.Fatalf("nothing was confirmed, yet %d agents started", n)
	}
}

func TestStartHerdrAgentRefusesASecondLaunchInFlight(t *testing.T) {
	useEnglish(t)
	cli := launchCLIForTest()
	ctrl := newHerdrControllerForTest(t, cli)
	if !ctrl.beginAgentStart() {
		t.Fatal("first begin must succeed")
	}
	res, err := ctrl.StartHerdrAgent("w4", "codex", "x")
	if err == nil || res.Code != "start_in_progress" {
		t.Fatalf("a launch while one is in flight: res=%+v err=%v", res, err)
	}
	if n := len(startCalls(cli)); n != 0 {
		t.Fatalf("the refused launch reached the CLI: %d", n)
	}
	ctrl.endAgentStart()
	if res, err := ctrl.StartHerdrAgent("w4", "codex", "x"); err == nil || res.Code != "herdr_start_requires_pane" {
		t.Fatalf("after the first launch ended, the pane requirement must remain: res=%+v err=%v", res, err)
	}
}

// ------------------------------------------------------------------- chips --

func TestWorkspaceChipsShowStatusCountAndAnAccessibleSummary(t *testing.T) {
	useEnglish(t)
	cli := launchCLIForTest()
	ctrl := newHerdrControllerForTest(t, cli)
	sessions := herdrFixtureSessions()
	settleAgentTabForTest(t, ctrl, sessions, nil, host.OperationResult{State: host.StateReady, ObservedAt: time.Now()})
	ctrl.agentMu.Lock()
	ctrl.agentWorkspaces = herdrFixtureWorkspaces()
	ctrl.agentMu.Unlock()
	w, h := PreferredCapsuleSize(engine.PhaseOmnibox, ctrl.Config().Main.Appearance)
	tt := ui.NewTester(ctrl.CapsuleView, w, h)
	tt.Frame()

	for _, name := range []string{
		"clavis, ▲ 1 awaiting approval · ● 1 running · 2 panes · focused",
		"novels, ○ 1 waiting · 2 panes",
	} {
		if _, ok := tt.AccessByRole(ui.RoleButton, name); !ok {
			t.Errorf("no workspace chip is named %q; texts=%v", name, tt.Texts())
		}
	}
}

// ------------------------------------------------------ the guards, bare --
//
// These drive the guard functions directly, with the clock in the test's hand
// and no frame in between. A guard that a render happens to enforce first is
// not pinned by a test that renders; these are.

func armedSendForTest(t *testing.T) (*AppController, string, func(time.Duration)) {
	t.Helper()
	useEnglish(t)
	advance := fakeAgentClock(t)
	ctrl := newHerdrControllerForTest(t, newBlockingSendCLI())
	const key = "w4:p1"
	st := agentManageStateFor(ctrl)
	st.mu.Lock()
	cs := st.sessionLocked(key, true)
	cs.promptOpen, cs.promptDraft = true, "continue"
	st.mu.Unlock()
	if !ctrl.armAgentSend(key) {
		t.Fatal("arming a send that has a draft failed")
	}
	return ctrl, key, advance
}

func TestConsumeAgentSendRefusesAnExpiredConfirmationWithoutAnyFrame(t *testing.T) {
	ctrl, key, advance := armedSendForTest(t)
	advance(agentConfirmTTL - time.Second)
	if _, ok := ctrl.consumeAgentSend(key); !ok {
		t.Fatal("a confirmation a second before its TTL must still be consumable")
	}
	// Armed again, then left to expire with nothing drawing the card in between:
	// the consume itself must refuse, not rely on a render to have disarmed it.
	ctrl.endAgentSend(key)
	if !ctrl.armAgentSend(key) {
		t.Fatal("re-arming failed")
	}
	advance(agentConfirmTTL + time.Millisecond)
	if draft, ok := ctrl.consumeAgentSend(key); ok {
		t.Fatalf("an expired confirmation was consumed (draft %q)", draft)
	}
}

func TestConsumeAgentSendIsOnceAndHoldsTheInFlightMark(t *testing.T) {
	ctrl, key, _ := armedSendForTest(t)
	if draft, ok := ctrl.consumeAgentSend(key); !ok || draft != "continue" {
		t.Fatalf("the first consume = (%q, %v), want (continue, true)", draft, ok)
	}
	if _, ok := ctrl.consumeAgentSend(key); ok {
		t.Fatal("one confirmation was consumed twice")
	}
	// The confirmed send is on its way. Nothing else may start a send for the
	// session meanwhile — the consume is what holds the in-flight mark on the
	// button path — and nothing may arm a new confirmation to chase it.
	if ctrl.beginAgentSend(key) {
		t.Fatal("a second send could begin while the confirmed one is in flight")
	}
	if ctrl.armAgentSend(key) {
		t.Fatal("a confirmation was armed while a send was in flight")
	}
	ctrl.endAgentSend(key)
	if !ctrl.armAgentSend(key) {
		t.Fatal("once the send returned, the session must be armable again")
	}
}

func TestConsumeAgentSendIsAtomicUnderContention(t *testing.T) {
	ctrl, key, _ := armedSendForTest(t)
	const clicks = 32
	var won atomic.Int32
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < clicks; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			if _, ok := ctrl.consumeAgentSend(key); ok {
				won.Add(1)
			}
		}()
	}
	close(start)
	wg.Wait()
	if got := won.Load(); got != 1 {
		t.Fatalf("%d of %d simultaneous clicks consumed the one confirmation, want exactly 1", got, clicks)
	}
}

func armedLaunchForTest(t *testing.T, workspaceID string) (*AppController, func(time.Duration)) {
	t.Helper()
	useEnglish(t)
	advance := fakeAgentClock(t)
	ctrl := newHerdrControllerForTest(t, launchCLIForTest())
	st := agentManageStateFor(ctrl)
	st.mu.Lock()
	st.startCLI, st.startName = "codex", "fe"
	st.mu.Unlock()
	ctrl.armAgentStart(workspaceID)
	return ctrl, advance
}

func TestConsumeAgentStartRefusesAnExpiredConfirmationWithoutAnyFrame(t *testing.T) {
	ctrl, advance := armedLaunchForTest(t, "w4")
	advance(agentConfirmTTL + time.Millisecond)
	if cli, _, ws, ok := ctrl.consumeAgentStart(); ok {
		t.Fatalf("an expired launch confirmation was consumed (%s in %s)", cli, ws)
	}
}

func TestConsumeAgentStartReturnsWhatWasArmedExactlyOnce(t *testing.T) {
	ctrl, _ := armedLaunchForTest(t, "w4")
	cli, name, ws, ok := ctrl.consumeAgentStart()
	if !ok || cli != "codex" || name != "fe" || ws != "w4" {
		t.Fatalf("consume = (%q, %q, %q, %v), want (codex, fe, w4, true)", cli, name, ws, ok)
	}
	if _, _, _, ok := ctrl.consumeAgentStart(); ok {
		t.Fatal("one launch confirmation was consumed twice")
	}
	// A launch in flight blocks arming a second one.
	if !ctrl.beginAgentStart() {
		t.Fatal("begin failed")
	}
	ctrl.armAgentStart("w4")
	if _, _, _, ok := ctrl.consumeAgentStart(); ok {
		t.Fatal("a launch confirmation was consumable while a launch was in flight")
	}
}

// What the user confirmed is what runs. The summary names the workspace that
// was armed, and the click launches THERE, even if the workspace list has been
// reordered since (a refresh, a rename, ⌘R): the first workspace of the list is
// only the default for the arming click, never for the confirming one.
func TestStartAgentIsBoundToTheWorkspaceThatWasArmed(t *testing.T) {
	useEnglish(t)
	fakeAgentClock(t)
	cli := launchCLIForTest()
	cli.workspc = `{"result":{"workspaces":[{"workspace_id":"w4","label":"clavis","number":4},{"workspace_id":"w9","label":"novels","number":9}]}}`
	ctrl := newHerdrControllerForTest(t, cli)
	settleAgentTabForTest(t, ctrl, []agentsession.Session{agentSessionForGuardTest(agentsession.StatusRunning, false)}, nil, host.OperationResult{State: host.StateReady, ObservedAt: time.Now()})
	w4 := agentsession.HerdrWorkspace{WorkspaceID: "w4", Label: "clavis", PaneCount: 1}
	w9 := agentsession.HerdrWorkspace{WorkspaceID: "w9", Label: "novels", PaneCount: 1}
	setWorkspaces := func(ws ...agentsession.HerdrWorkspace) {
		ctrl.agentMu.Lock()
		ctrl.agentWorkspaces = ws
		ctrl.agentMu.Unlock()
	}
	setWorkspaces(w4, w9)
	w, h := PreferredCapsuleSize(engine.PhaseOmnibox, ctrl.Config().Main.Appearance)
	tt := ui.NewTester(ctrl.CapsuleView, w, h)
	tt.Frame()
	if err := tt.Click("+ Start"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if err := tt.Click("Launch"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !tt.HasText("Start codex in clavis?") {
		t.Fatalf("the launch is not armed for the first workspace; texts=%v", tt.Texts())
	}

	setWorkspaces(w9, w4) // a refresh puts another workspace first
	tt.Frame()
	if !tt.HasText("Start codex in clavis?") || tt.HasText("Start codex in novels?") {
		t.Fatalf("the confirmation changed its workspace under the user's eyes; texts=%v", tt.Texts())
	}
	if err := tt.Click("Confirm launch"); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 3*time.Second, func() bool {
		st := agentManageStateFor(ctrl)
		st.mu.Lock()
		defer st.mu.Unlock()
		return strings.Contains(st.statusMsg, "Herdr start requires")
	}, "the disabled launch reports the pane requirement")
	if calls := startCalls(cli); len(calls) != 0 {
		t.Fatalf("disabled launch reached the CLI: %v", calls)
	}
}

func TestStartAgentSummaryNamesTheAgentAndHandlesNoWorkspace(t *testing.T) {
	useEnglish(t)
	zero := agentLaunchSummary("codex", "", nil, "")
	if zero != "Start codex with no workspace selected?" {
		t.Errorf("no workspace known: %q", zero)
	}
	ws := []agentsession.HerdrWorkspace{{WorkspaceID: "w4", Label: "clavis"}}
	if got := agentLaunchSummary("claude", "fe-helper", ws, "w4"); got != "Start claude in clavis? · Name: fe-helper" {
		t.Errorf("named launch: %q", got)
	}
	if got := agentLaunchSummary("claude", "", ws, "w9"); got != "Start claude in w9?" {
		t.Errorf("a workspace missing from the list falls back to its id: %q", got)
	}
	// What herdr said about a workspace is sanitized before it is shown.
	leaky := []agentsession.HerdrWorkspace{{WorkspaceID: "w1", Label: "proj /Users/alice/x sk-abcdefghijklmnop"}}
	if got := agentLaunchSummary("pi", "", leaky, "w1"); strings.Contains(got, "/Users/alice") || strings.Contains(got, "sk-abcdefghijklmnop") {
		t.Errorf("the summary leaks what herdr reported: %q", got)
	}
}

// A launch that timed out may well have started the agent. It is UNKNOWN, not
// failed: the UI says so, refreshes so that an agent that did start shows up,
// and does not invite the user to blindly launch a second one (spec §4.6).
func TestALaunchWithAnUnknownOutcomeIsNotReportedAsAFailure(t *testing.T) {
	useEnglish(t)
	cli := launchCLIForTest()
	ctrl := newHerdrControllerForTest(t, cli)
	listCalls := func() int {
		cli.mu.Lock()
		defer cli.mu.Unlock()
		n := 0
		for _, c := range cli.calls {
			if strings.HasPrefix(c, "agent list") {
				n++
			}
		}
		return n
	}
	before := listCalls()
	ctrl.finishAgentStart(host.OperationResult{State: host.StateUnknown, Code: "agent_start_timeout", Message: "启动 Agent 超时，状态未知"}, errors.New("context deadline exceeded"), "codex")

	st := agentManageStateFor(ctrl)
	st.mu.Lock()
	msg, isErr := st.statusMsg, st.statusIsErr
	st.mu.Unlock()
	if want := "Launch timed out — the agent may have started. Refresh and check before launching again."; msg != want || !isErr {
		t.Fatalf("status = %q (warning=%v), want %q as a warning", msg, isErr, want)
	}
	waitUntil(t, 5*time.Second, func() bool { return listCalls() > before }, "an unknown launch refreshes the pane list")

	// Whatever the code, an unknown outcome is never reported as a plain failure.
	got := agentControlMessage(host.OperationResult{State: host.StateUnknown, Code: "a_code_added_later", Message: "出错了"}, errors.New("boom"))
	if got != "The outcome is unknown — refresh to check before trying again." {
		t.Errorf("an unknown outcome under an unlisted code = %q", got)
	}
	if failed := agentControlMessage(host.OperationResult{State: host.StateFailed, Code: "a_code_added_later"}, nil); failed != "The action failed." {
		t.Errorf("a failed operation under an unlisted code = %q", failed)
	}
}

// ------------------------------------------------------------- Esc & expiry --

// Esc cancels what the user can see. A confirmation that already ran out is
// gone from the screen; it must not swallow the Esc that was meant to clear the
// search box.
func TestEscIsNotSwallowedByAConfirmationThatAlreadyExpired(t *testing.T) {
	useEnglish(t)
	advance := fakeAgentClock(t)
	ctrl := newHerdrControllerForTest(t, launchCLIForTest())
	settleAgentTabForTest(t, ctrl, []agentsession.Session{agentSessionForGuardTest(agentsession.StatusRunning, false)}, nil, host.OperationResult{State: host.StateReady, ObservedAt: time.Now()})
	w, h := PreferredCapsuleSize(engine.PhaseOmnibox, ctrl.Config().Main.Appearance)
	tt := ui.NewTester(ctrl.CapsuleView, w, h)
	tt.Frame()
	if err := tt.Click("+ Start"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if err := tt.Click("Launch"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !tt.HasText("Confirm launch") {
		t.Fatal("the launch is not armed")
	}
	advance(agentConfirmTTL + time.Second)
	tt.Frame()
	if tt.HasText("Confirm launch") {
		t.Fatal("the launch confirmation outlived its TTL on screen")
	}
	ctrl.Dispatch(engine.Event{Type: engine.EventUpdateQuery, Query: "coder"})
	tt.Frame()
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if q := ctrl.State().OmniboxQuery; q != "" {
		t.Fatalf("Esc was swallowed by an expired confirmation: the query is still %q", q)
	}
}

func TestDisarmReportsOnlyLiveConfirmationsAndClearsExpiredOnes(t *testing.T) {
	ctrl, key, advance := armedSendForTest(t)
	st := agentManageStateFor(ctrl)
	if !ctrl.disarmAgentConfirms() {
		t.Fatal("cancelling a live confirmation must say so")
	}
	if !ctrl.armAgentSend(key) {
		t.Fatal("re-arm failed")
	}
	ctrl.armAgentStart("w4")
	advance(agentConfirmTTL + time.Second)
	// A send that ran out while its card was off screen, and a launch that ran out.
	if ctrl.disarmAgentConfirms() {
		t.Fatal("expired confirmations were reported as cancelled: they would swallow Esc")
	}
	st.mu.Lock()
	cs := st.sessionLocked(key, false)
	armedSend := cs != nil && cs.confirmArmed
	armedLaunch := st.startArmed
	st.mu.Unlock()
	if armedSend || armedLaunch {
		t.Fatalf("expired confirmations were left in state: send=%v launch=%v", armedSend, armedLaunch)
	}
}

// -------------------------------------- what the confirmation is bound to --

func agentTabWithTwoSessions(t *testing.T, ctrl *AppController) *ui.Tester {
	t.Helper()
	now := time.Now()
	a := agentSessionForGuardTest(agentsession.StatusRunning, false) // w4:p1, listed first
	b := agentsession.Session{ID: "s-2", Provider: "claude", Title: "Reviewer B", AgentName: "reviewer-b", PaneID: "w4:p2", WorkspaceID: "w4", WorkspaceLabel: "clavis", Status: agentsession.StatusWaiting, LastActivityAt: now.Add(-time.Minute), HerdrManaged: true}
	settleAgentTabForTest(t, ctrl, []agentsession.Session{a, b}, nil, host.OperationResult{State: host.StateReady, ObservedAt: now})
	st := agentManageStateFor(ctrl)
	st.mu.Lock()
	cs := st.sessionLocked("w4:p1", true)
	cs.promptOpen, cs.promptDraft = true, "continue"
	st.mu.Unlock()
	w, h := PreferredCapsuleSize(engine.PhaseOmnibox, ctrl.Config().Main.Appearance)
	tt := ui.NewTester(ctrl.CapsuleView, w, h)
	tt.Frame()
	return tt
}

// clickPromptInput puts the keyboard focus in the prompt field.
func clickPromptInput(t *testing.T, tt *ui.Tester) {
	t.Helper()
	for _, info := range tt.AccessAll() {
		if info.Role == ui.RoleTextField && info.Placeholder == "Prompt text (requires confirmation)" {
			tt.ClickAt(info.Bounds.X+info.Bounds.W/2, info.Bounds.Y+info.Bounds.H/2)
			return
		}
	}
	t.Fatalf("the prompt field is not on screen; texts=%v", tt.Texts())
}

// A confirmation belongs to the exact text, target and surface the user saw
// (spec §4.1). Anything that changes one of them drops it: the user comes back
// to "Prepare Send", never to a still-live "Confirm Send".
func TestAgentConfirmIsDroppedByEveryActionThatChangesWhatWasConfirmed(t *testing.T) {
	for _, tc := range []struct {
		name string
		act  func(t *testing.T, ctrl *AppController, tt *ui.Tester)
	}{
		{"typing in the prompt", func(t *testing.T, _ *AppController, tt *ui.Tester) {
			clickPromptInput(t, tt)
			tt.Type("!")
		}},
		{"choosing a preset", func(t *testing.T, _ *AppController, tt *ui.Tester) {
			if err := tt.Click("总结当前改动"); err != nil {
				t.Fatal(err)
			}
		}},
		{"closing the composer", func(t *testing.T, _ *AppController, tt *ui.Tester) {
			if err := tt.Click("Send Prompt"); err != nil {
				t.Fatal(err)
			}
		}},
		{"switching to another session and back", func(t *testing.T, ctrl *AppController, tt *ui.Tester) {
			for _, idx := range []int{1, 0} {
				ctrl.mu.Lock()
				ctrl.uiState.agentSelected = idx
				ctrl.mu.Unlock()
				tt.Frame()
			}
		}},
		{"leaving the Agent tab and coming back", func(t *testing.T, ctrl *AppController, tt *ui.Tester) {
			ctrl.Dispatch(engine.Event{Type: engine.EventSwitchTab, Tab: config.TabActions})
			tt.Frame()
			ctrl.Dispatch(engine.Event{Type: engine.EventSwitchTab, Tab: config.TabAgent})
			tt.Frame()
		}},
		{"opening a hub over it", func(t *testing.T, ctrl *AppController, tt *ui.Tester) {
			ctrl.SetHubSurface(HubSurfaceStats)
			tt.Frame()
			ctrl.CloseHubSurface()
			tt.Frame()
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			useEnglish(t)
			cli := newBlockingSendCLI()
			ctrl := newHerdrControllerForTest(t, cli)
			tt := agentTabWithTwoSessions(t, ctrl)
			if err := tt.Click("Prepare Send"); err != nil {
				t.Fatal(err)
			}
			tt.Frame()
			if !tt.HasText("Confirm Send") {
				t.Fatalf("the send did not arm; texts=%v", tt.Texts())
			}

			tc.act(t, ctrl, tt)
			tt.Frame()

			if tt.HasText("Confirm Send") {
				t.Fatalf("a confirmation survived %s; texts=%v", tc.name, tt.Texts())
			}
			if draft, ok := ctrl.consumeAgentSend("w4:p1"); ok {
				t.Fatalf("a confirmation was still consumable after %s (draft %q)", tc.name, draft)
			}
			if n := cli.sends(); n != 0 {
				t.Fatalf("%d prompts were sent", n)
			}
		})
	}
}

// The "Confirm Send" button appears under the user's pointer/keyboard right
// after they arm. Neither Enter nor a held Enter nor Space may reach it.
func TestEnterNeverConfirmsAFreshlyArmedSend(t *testing.T) {
	useEnglish(t)
	cli := newBlockingSendCLI()
	ctrl := newHerdrControllerForTest(t, cli)
	tt := openAgentPromptForTest(t, ctrl, agentSessionForGuardTest(agentsession.StatusWaiting, false), "continue")
	if err := tt.Click("Prepare Send"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !tt.HasText("Confirm Send") {
		t.Fatal("not armed")
	}
	tt.Key(0, ui.KeyEnter)
	for i := 0; i < 6; i++ {
		tt.KeyRepeat(0, ui.KeyEnter) // a held Enter
	}
	tt.Key(0, ui.KeySpace)
	tt.Frame()
	time.Sleep(100 * time.Millisecond)
	if n := cli.sends(); n != 0 {
		t.Fatalf("the keyboard confirmed a send without a click on Confirm Send (%d sends)", n)
	}
}

// ------------------------------------------------------------ small guards --

func TestSendHerdrPromptWithABlankTargetIsRefusedAsInvalid(t *testing.T) {
	useEnglish(t)
	cli := newBlockingSendCLI()
	ctrl := newHerdrControllerForTest(t, cli)
	res, err := ctrl.SendHerdrPrompt("  ", "continue", true)
	if err == nil || res.Code != "invalid_send_request" {
		t.Fatalf("a blank target: res=%+v err=%v, want an invalid_send_request refusal", res, err)
	}
	if errors.Is(err, errAgentOpInProgress) {
		t.Fatal("a blank target was reported as a send already in progress")
	}
	if n := cli.sends(); n != 0 {
		t.Fatalf("a blank target reached the CLI: %d sends", n)
	}
}

// Text typed while a send is on its way is a new draft, not the spent one.
func TestTextTypedWhileASendIsInFlightIsKept(t *testing.T) {
	useEnglish(t)
	cli := newBlockingSendCLI()
	ctrl := newHerdrControllerForTest(t, cli)
	st := agentManageStateFor(ctrl)
	st.mu.Lock()
	cs := st.sessionLocked("w4:p1", true)
	cs.promptOpen, cs.promptDraft = true, "first"
	st.mu.Unlock()
	if !ctrl.armAgentSend("w4:p1") {
		t.Fatal("arm failed")
	}
	draft, ok := ctrl.consumeAgentSend("w4:p1")
	if !ok {
		t.Fatal("consume failed")
	}
	done := make(chan struct{})
	go func() {
		_, _ = ctrl.runHerdrPromptSend("w4:p1", "w4:p1", draft, true)
		close(done)
	}()
	waitUntil(t, 5*time.Second, func() bool { return cli.sends() == 1 }, "the send reaches the CLI")
	st.mu.Lock()
	st.sessionLocked("w4:p1", false).promptDraft = "second thought"
	st.mu.Unlock()
	close(cli.release)
	<-done

	st.mu.Lock()
	cs = st.sessionLocked("w4:p1", false)
	var open bool
	var kept string
	if cs != nil {
		open, kept = cs.promptOpen, cs.promptDraft
	}
	st.mu.Unlock()
	if kept != "second thought" || !open {
		t.Fatalf("what was typed during the send was thrown away: open=%v draft=%q", open, kept)
	}
}

// What `herdr workspace list` says about a workspace is drawn on a chip and read
// out as its accessible name: it is sanitized like every other string from herdr.
func TestWorkspaceChipsSanitizeWhatHerdrReported(t *testing.T) {
	useEnglish(t)
	ctrl := newHerdrControllerForTest(t, launchCLIForTest())
	settleAgentTabForTest(t, ctrl, []agentsession.Session{agentSessionForGuardTest(agentsession.StatusRunning, false)}, nil, host.OperationResult{State: host.StateReady, ObservedAt: time.Now()})
	ctrl.agentMu.Lock()
	ctrl.agentWorkspaces = []agentsession.HerdrWorkspace{{WorkspaceID: "w1", Label: "proj /Users/alice/src sk-abcdefghijklmnop", PaneCount: 1, AgentStatus: "working"}}
	ctrl.agentMu.Unlock()
	w, h := PreferredCapsuleSize(engine.PhaseOmnibox, ctrl.Config().Main.Appearance)
	tt := ui.NewTester(ctrl.CapsuleView, w, h)
	tt.Frame()
	if !tt.HasText("proj") {
		t.Fatalf("the workspace chip is not drawn; texts=%v", tt.Texts())
	}
	leaks := func(s string) bool {
		return strings.Contains(s, "/Users/alice") || strings.Contains(s, "sk-abcdefghijklmnop")
	}
	for _, text := range tt.Texts() {
		if leaks(text) {
			t.Errorf("a drawn text leaks what herdr reported: %q", text)
		}
	}
	for _, info := range tt.AccessAll() {
		if leaks(info.Name) || leaks(info.Description) || leaks(info.Value) {
			t.Errorf("an accessibility node leaks what herdr reported: name=%q description=%q", info.Name, info.Description)
		}
	}
}

// --------------------------------------------------------- hidden characters --

// Whatever reaches the draft — typed or pasted — the confirmation shows it: every
// hidden or control character in the draft is spelled out, and a warning says
// how many there are. (Whether the text field keeps such characters on paste is
// the toolkit's business; the confirmation must be right either way.)
func TestPastedHiddenCharactersAreSpelledOutInTheConfirmation(t *testing.T) {
	useEnglish(t)
	ctrl := newHerdrControllerForTest(t, newBlockingSendCLI())
	tt := openAgentPromptForTest(t, ctrl, agentSessionForGuardTest(agentsession.StatusWaiting, false), "go")
	clickPromptInput(t, tt)
	tt.SetClipboard("a\x1b[201~b‮c​d")
	tt.Command("paste")
	tt.Frame()

	st := agentManageStateFor(ctrl)
	st.mu.Lock()
	draft := st.sessionLocked("w4:p1", false).promptDraft
	st.mu.Unlock()
	want := 0
	for _, r := range draft {
		if agentHiddenRune(r) {
			want++
		}
	}
	t.Logf("the draft after the paste holds %d hidden characters: %q", want, draft)

	if err := tt.Click("Prepare Send"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	joined := strings.Join(tt.Texts(), "\n")
	for _, r := range draft {
		if agentHiddenRune(r) {
			if token := fmt.Sprintf("[U+%04X]", r); !strings.Contains(joined, token) {
				t.Errorf("the confirmation does not spell out %s; texts=%v", token, tt.Texts())
			}
		}
	}
	for _, text := range tt.Texts() {
		for _, r := range text {
			if agentHiddenRune(r) {
				t.Errorf("the confirmation draws an invisible character U+%04X in %q", r, text)
			}
		}
	}
	warned := false
	for _, text := range tt.Texts() {
		if strings.Contains(text, "hidden or control characters") {
			warned = true
		}
	}
	if (want > 0) != warned {
		t.Fatalf("hidden characters in the draft: %d, warning shown: %v; texts=%v", want, warned, tt.Texts())
	}
}

// ------------------------------------------------------------ unknown status --

func TestAgentSendConfirmationSaysWhenTheAgentsStateIsUnknown(t *testing.T) {
	useEnglish(t)
	s := agentSessionForGuardTest(agentsession.StatusUnknown, false)
	ctrl := newHerdrControllerForTest(t, newBlockingSendCLI())
	tt := openAgentPromptForTest(t, ctrl, s, "continue")
	if err := tt.Click("Prepare Send"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	for _, want := range []string{
		"? Unknown · w4:p1 · clavis",
		"This agent's state is unknown — the text goes to whatever is in the pane.",
	} {
		if !tt.HasText(want) {
			t.Errorf("the confirmation does not show %q; texts=%v", want, tt.Texts())
		}
	}
	if tt.HasText("○ Waiting") {
		t.Errorf("a pane nobody knows the state of is shown as Waiting; texts=%v", tt.Texts())
	}
}
