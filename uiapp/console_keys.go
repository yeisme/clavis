package uiapp

import "github.com/egoist/mygo/ui"

// handleHubKey is the key policy while a hub surface (Stats or Manage) covers
// the Omnibox. The hub replaces the list the user was on, but that list is
// still there underneath — and every Omnibox chord used to keep acting on it:
// with the Manage hub open over the Agent tab, ⌘↵ copied the hidden row's
// session ID, focused its pane and closed the Capsule, and over Clipboard,
// ⌘⌫ deleted a hidden entry. A chord must never act on something the user
// cannot see, so under a hub the list-bound chords are inert.
//
// It returns (handled, pass):
//   - pass: continue into the Omnibox's own handling. Only the chords that
//     mean the same thing under a hub: ⌘1–⌘9 (tabs, and the hubs themselves),
//     ⌘R, ⌘I and, over the Stats hub, the horizontal tab chords.
//   - handled: the hub consumed the key (the Console's tab chords).
//   - neither: the key is not the Omnibox's under a hub. It is left unhandled,
//     so Tab keeps moving focus, Enter activates the focused button and the
//     arrows scroll — the keyboard path through the hub for assistive users.
func (a *AppController) handleHubKey(hub CapsuleHubSurface, key ui.Key, mods ui.Modifiers) (handled, pass bool) {
	if hub == HubSurfaceManage {
		// ⇧Tab, ⌘←/→ and ⌥1–5 drive the tab strip the user can see. The ⌥1–5
		// would otherwise run rows 1–5 of the list hidden underneath.
		if next, ok := consoleChordTab(a.ConsoleTab(), key, mods, ui.Alt); ok {
			a.SetConsoleTab(next)
			return true, false
		}
	}
	if isPrimaryMod(mods) {
		switch key {
		case ui.Key1, ui.Key2, ui.Key3, ui.Key4, ui.Key5, ui.Key6, ui.Key7, ui.Key8, ui.Key9,
			ui.KeyR, ui.KeyI, ui.KeyLeft, ui.KeyRight:
			return false, true
		}
	}
	if key == ui.KeyTab && mods == ui.Shift {
		return false, true
	}
	return false, false
}
