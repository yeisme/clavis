package engine

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/yeisme/clavis/pkg/core/config"
)

func TestSysUtilitiesCronDiffContrastQRTimerAndPortGuard(t *testing.T) {
	now := time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)

	// 1. Diff utility
	diffItems := EvaluateUtilities("diff alpha beta || alpha gamma", now)
	if len(diffItems) != 1 || !strings.Contains(diffItems[0].UtilityValue, "[-beta][+gamma]") {
		t.Fatalf("unexpected diff utility items: %+v", diffItems)
	}

	// 2. Contrast utility
	cItems := EvaluateUtilities("contrast #000000 #ffffff", now)
	if len(cItems) != 1 || !strings.Contains(cItems[0].Title, "21.00:1") || !strings.Contains(cItems[0].Title, "AAA") {
		t.Fatalf("unexpected contrast utility items: %+v", cItems)
	}

	// 3. Cron utility (*/15 * * * *)
	cronItems := EvaluateUtilities("cron */15 * * * *", now)
	if len(cronItems) != 1 || !strings.Contains(cronItems[0].Title, "10:15") || strings.Count(cronItems[0].UtilityValue, "\n") != 4 {
		t.Fatalf("unexpected cron utility items: %+v", cronItems)
	}

	// 4. QR & Timer / Pomodoro items
	qrItems := EvaluateUtilities("qr https://clavis.app", now)
	if len(qrItems) != 1 || qrItems[0].UtilityValue != "https://clavis.app" {
		t.Fatalf("unexpected qr utility items: %+v", qrItems)
	}
	timerItems := EvaluateUtilities("timer 15m", now)
	if len(timerItems) != 1 || timerItems[0].UtilityValue != "15m0s" {
		t.Fatalf("unexpected timer utility items: %+v", timerItems)
	}
	pomoItems := EvaluateUtilities("pomo 30 5", now)
	if len(pomoItems) != 1 || pomoItems[0].UtilityValue != "30m/5m" {
		t.Fatalf("unexpected pomo utility items: %+v", pomoItems)
	}

	// 5. Port kill guard refuses PID 1 and os.Getpid().
	sm := NewStateMachine(config.DefaultConfig())
	_ = sm.Handle(Event{
		Type: EventSetListeningPorts,
		ListeningPorts: []PortEntry{
			{Port: 80, PID: 1, Process: "init"},
			{Port: 9999, PID: os.Getpid(), Process: "self"},
		},
	})
	_ = sm.Handle(Event{Type: EventOpenOmnibox, Tab: config.TabActions, Query: ">init"})
	effs := sm.Handle(Event{Type: EventConfirmSelection})
	st := sm.State()
	if st.Phase != PhaseHUD || !strings.Contains(st.HUDMessage, "protected PID") || len(effs) != 1 || effs[0].Type != EffectPresentCapsule {
		t.Fatalf("expected protected PID HUD refusal, state=%+v effs=%+v", st, effs)
	}
}
