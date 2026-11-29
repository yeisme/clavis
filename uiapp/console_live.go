package uiapp

import (
	"sync"
	"time"

	"github.com/yeisme/clavis/internal/storage"
	"github.com/yeisme/clavis/internal/telemetry"
)

// The Console used to refresh from inside a frame: a render older than three
// seconds started a refresh, the refresh repainted once, and then nothing asked
// for another until the user touched the window again. "Live" was a snapshot
// that went stale under the user's eyes.
//
// It is now a visibility heartbeat. Every frame of a Console surface records
// that it was drawn and makes sure one timer is armed. The timer fires, finds
// the surface was drawn within the last two periods, and refreshes; the
// refresh repaints; the repaint draws a frame that arms the next timer. A
// Console that stops being drawn (the Capsule hid, the hub closed, the pop-out
// window was dismissed) simply stops producing frames, so the loop dies on its
// own: no visibility plumbing, no goroutine that outlives the surface.

var (
	consolePollMu   sync.RWMutex
	consolePollFast = 2 * time.Second // Overview and Perf & DB: the live readings
	consolePollIdle = 5 * time.Second // Tasks, Agents, Logs: nothing moves faster
)

// consoleVisibleWindow is how recently a Console frame must have been drawn for
// the surface to count as visible: two periods, and half a period of slack so
// that one slow frame does not read as a hidden surface.
func consoleVisibleWindow(every time.Duration) time.Duration { return every * 5 / 2 }

// consolePollEvery is the refresh period of a visible Console on tab.
func consolePollEvery(tab ConsoleTab) time.Duration {
	consolePollMu.RLock()
	defer consolePollMu.RUnlock()
	switch tab {
	case ConsoleTabOverview, ConsoleTabPerfDB:
		return consolePollFast
	}
	return consolePollIdle
}

// setConsolePollForTest swaps the poll periods and returns the restore func.
func setConsolePollForTest(fast, idle time.Duration) func() {
	consolePollMu.Lock()
	prevFast, prevIdle := consolePollFast, consolePollIdle
	consolePollFast, consolePollIdle = fast, idle
	consolePollMu.Unlock()
	return func() {
		consolePollMu.Lock()
		consolePollFast, consolePollIdle = prevFast, prevIdle
		consolePollMu.Unlock()
	}
}

// ensureConsoleRefresh is called by every frame of a Console surface. It
// records the frame, refreshes when the data is older than one period and arms
// the heartbeat timer when none is pending.
func (c *AppController) ensureConsoleRefresh() {
	if c == nil || c.isClosed() {
		return
	}
	every := consolePollEvery(c.ConsoleTab())
	now := consoleClock()
	c.console.mu.Lock()
	c.console.lastRenderAt = now
	snap := c.console.snap
	should := !snap.Loading && (!snap.Loaded || now.Sub(snap.LoadedAt) >= every)
	arm := !c.console.pollArmed
	if arm {
		c.console.pollArmed = true
	}
	c.console.mu.Unlock()
	if should {
		c.RefreshConsoleAsync()
	}
	if arm {
		c.armConsolePoll(every)
	}
}

func (c *AppController) armConsolePoll(every time.Duration) {
	t := time.AfterFunc(every, func() { c.consolePollTick(every) })
	c.console.mu.Lock()
	if c.console.pollTimer != nil {
		c.console.pollTimer.Stop()
	}
	c.console.pollTimer = t
	c.console.mu.Unlock()
}

// consolePollTick refreshes when the Console was drawn within the last two
// periods, and otherwise lets the heartbeat lapse until a frame revives it.
func (c *AppController) consolePollTick(every time.Duration) {
	if c == nil || c.isClosed() {
		return
	}
	c.console.mu.Lock()
	c.console.pollArmed = false
	c.console.pollTimer = nil
	visible := consoleClock().Sub(c.console.lastRenderAt) <= consoleVisibleWindow(every)
	c.console.mu.Unlock()
	if visible {
		c.RefreshConsoleAsync()
	}
}

// stopConsoleTimers stops the heartbeat and the confirmation-expiry timers (Close).
func (c *AppController) stopConsoleTimers() {
	if c == nil {
		return
	}
	c.console.mu.Lock()
	if c.console.pollTimer != nil {
		c.console.pollTimer.Stop()
		c.console.pollTimer = nil
	}
	c.console.pollArmed = false
	c.clearConsoleConfirmLocked()
	c.console.mu.Unlock()
}

// consoleSampleFrom reduces one refresh to the scalars the live history keeps.
// The daemon's own health scalars stand in when no telemetry collector is wired.
func consoleSampleFrom(at time.Time, tel telemetry.TelemetrySnapshot, daemon ConsoleDaemonHealth, db *storage.DBStatsSnapshot) ConsoleSample {
	s := ConsoleSample{
		At:           at,
		AllocMB:      tel.Runtime.AllocMB,
		HeapGoalMB:   tel.Runtime.HeapGoalMB,
		Goroutines:   tel.Runtime.NumGoroutine,
		GCPauseP99Us: tel.Runtime.GCPauseP99Us,
	}
	if s.AllocMB == 0 && daemon.AllocMB > 0 {
		s.AllocMB, s.HeapGoalMB = daemon.AllocMB, daemon.HeapGoalMB
		s.Goroutines, s.GCPauseP99Us = daemon.NumGoroutine, daemon.GCPauseP99Us
	}
	if db != nil {
		s.DBReads, s.DBWrites, s.WALBytes = db.TotalReads, db.TotalWrites, db.WALSizeBytes
	}
	if wp := tel.WorkPool; wp != nil {
		for _, l := range wp.Lanes {
			s.LaneQueued += l.Queued
			s.LaneInFlight += l.InFlight
			s.LaneDropped += l.Dropped
		}
	}
	return s
}

// consoleFreshness is how current the numbers on screen are.
type consoleFreshness uint8

const (
	consoleWaiting    consoleFreshness = iota // no sample yet
	consoleRefreshing                         // first sample is on its way
	consoleLive                               // a sample no older than consoleStaleAfter
	consoleStale                              // the refresh loop stopped delivering
)

// consoleFreshnessOf classifies the snapshot and returns the age of its sample.
func consoleFreshnessOf(snap ConsoleSnapshot, now time.Time) (consoleFreshness, time.Duration) {
	if !snap.Loaded {
		if snap.Loading {
			return consoleRefreshing, 0
		}
		return consoleWaiting, 0
	}
	age := max(now.Sub(snap.LoadedAt), 0)
	if age > consoleStaleAfter {
		return consoleStale, age
	}
	return consoleLive, age
}
