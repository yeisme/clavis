package uiapp

import (
	"fmt"
	"sync"
	"time"

	"github.com/yeisme/clavis/pkg/core/i18n"
)

// TimerSnapshot describes an active countdown or Pomodoro focus timer.
type TimerSnapshot struct {
	Active    bool          `json:"active"`
	Label     string        `json:"label,omitempty"`
	Remaining time.Duration `json:"remaining"`
	EndsAt    time.Time     `json:"endsAt,omitzero"`
}

type activeTimerState struct {
	mu     sync.Mutex
	active bool
	label  string
	endsAt time.Time
	gen    uint64
	timer  *time.Timer
}

// StartCountdownTimer starts an in-process countdown bound cleanly to controller lifetime.
func (c *AppController) StartCountdownTimer(label string, dur time.Duration) {
	if c == nil || dur <= 0 {
		return
	}
	if label == "" {
		label = "Timer"
	}
	c.timerMgr.mu.Lock()
	if c.timerMgr.timer != nil {
		c.timerMgr.timer.Stop()
	}
	c.timerMgr.gen++
	gen := c.timerMgr.gen
	endsAt := time.Now().Add(dur)
	c.timerMgr.active = true
	c.timerMgr.label = label
	c.timerMgr.endsAt = endsAt
	c.timerMgr.timer = time.AfterFunc(dur, func() {
		c.timerMgr.mu.Lock()
		stale := c.timerMgr.gen != gen || !c.timerMgr.active
		if !stale {
			c.timerMgr.active = false
			c.timerMgr.timer = nil
		}
		c.timerMgr.mu.Unlock()
		if !stale {
			c.ShowToastOrHUD(i18n.Tf("timer.finished", label))
			c.triggerRepaint()
		}
	})
	c.timerMgr.mu.Unlock()

	c.ShowToastOrHUD(i18n.Tf("timer.started", label, dur.String()))
	c.triggerRepaint()
}

// StartPomodoro starts a Pomodoro focus countdown (default 25m work / 5m break metadata).
func (c *AppController) StartPomodoro(workMin, breakMin int) {
	if workMin <= 0 {
		workMin = 25
	}
	if breakMin <= 0 {
		breakMin = 5
	}
	label := fmt.Sprintf("Pomodoro %d/%d", workMin, breakMin)
	c.StartCountdownTimer(label, time.Duration(workMin)*time.Minute)
}

// StopActiveTimer cancels any running countdown timer cleanly.
func (c *AppController) StopActiveTimer() bool {
	if c == nil {
		return false
	}
	c.timerMgr.mu.Lock()
	wasActive := c.timerMgr.active
	if c.timerMgr.timer != nil {
		c.timerMgr.timer.Stop()
		c.timerMgr.timer = nil
	}
	c.timerMgr.active = false
	c.timerMgr.gen++
	c.timerMgr.mu.Unlock()
	if wasActive {
		c.ShowToastOrHUD(i18n.T("timer.stopped"))
		c.triggerRepaint()
	}
	return wasActive
}

// ActiveTimerSnapshot reports the remaining time and label of the active countdown.
func (c *AppController) ActiveTimerSnapshot() TimerSnapshot {
	if c == nil {
		return TimerSnapshot{}
	}
	c.timerMgr.mu.Lock()
	defer c.timerMgr.mu.Unlock()
	if !c.timerMgr.active {
		return TimerSnapshot{}
	}
	rem := time.Until(c.timerMgr.endsAt)
	if rem < 0 {
		rem = 0
	}
	return TimerSnapshot{
		Active:    true,
		Label:     c.timerMgr.label,
		Remaining: rem,
		EndsAt:    c.timerMgr.endsAt,
	}
}
