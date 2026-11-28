package uiapp

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/yeisme/clavis/pkg/core/i18n"
	coresync "github.com/yeisme/clavis/pkg/core/sync"
)

// ---------------------------------------------------------------------------
// The seam between the Settings UI and the sync backend
// ---------------------------------------------------------------------------

// SyncActions is the write-side seam of the Sync settings page. The desktop
// host implements it on top of internal/sync's DirTransport; uiapp itself never
// imports internal/sync, so the UI and the backend stay independently testable.
//
// Every method may block on disk, SQLite or keystore I/O. The controller calls
// them only from background goroutines bound to the controller's lifetime (see
// syncStart) and never from a render pass. Implementations must not put secret
// material (recovery codes, keys, credentials) into returned errors.
type SyncActions interface {
	// Capabilities reports optional features. It must be cheap and non-blocking.
	Capabilities() SyncCapabilities
	// Defaults suggests initial wizard values. Best effort: it cannot fail.
	Defaults(ctx context.Context) SyncDefaults
	// Bootstrap creates the account on this device (the first device), enables
	// sync and returns the one-time recovery code. The code cannot be shown again.
	Bootstrap(ctx context.Context, req SyncSetupRequest) (recoveryCode string, err error)
	// LocalJoinRequest prepares this device to join an existing account and
	// returns the join code the authorizing device needs.
	LocalJoinRequest(ctx context.Context, req SyncSetupRequest) (SyncJoinRequest, error)
	// InspectJoinCode decodes a join code pasted on the authorizing device so
	// the person can compare the new device's fingerprint before authorizing it.
	InspectJoinCode(ctx context.Context, joinCode string) (SyncPeer, error)
	// CreatePairing authorizes the device behind joinCode and returns the
	// short-lived pairing offer to carry to it.
	CreatePairing(ctx context.Context, joinCode string) (SyncPairingOffer, error)
	// AcceptPairing completes joining on the new device. The UI leaves
	// RecoveryCode empty and verifies the code afterwards with VerifyRecoveryCode;
	// implementations may still honour a non-empty value for other callers.
	AcceptPairing(ctx context.Context, req SyncAcceptRequest) error
	// VerifyRecoveryCode checks code against this account's recovery material
	// and, when it matches, marks the recovery code confirmed (sync enabled).
	VerifyRecoveryCode(ctx context.Context, code string) error
	// RegenerateRecoveryCode replaces the recovery code and returns the new one.
	// Only called when Capabilities().RegenerateRecovery is true.
	RegenerateRecoveryCode(ctx context.Context) (recoveryCode string, err error)
	// Devices lists the devices paired to this account.
	Devices(ctx context.Context) ([]SyncDevice, error)
	// RemoveDevice revokes a paired device and rotates the account data key.
	RemoveDevice(ctx context.Context, deviceID string) error
	// SyncNow runs one synchronisation pass over the shared folder.
	SyncNow(ctx context.Context) (SyncRunSummary, error)
	// Conflicts returns the unresolved conflicts, with payloads the UI reduces
	// to safe previews and then drops.
	Conflicts(ctx context.Context) ([]SyncConflict, error)
	// ResolveConflict keeps this device's version (keepLocal) or adopts the
	// other device's. conflictID is the SyncConflict's ConflictID, or its
	// ObjectID when it has none.
	ResolveConflict(ctx context.Context, conflictID string, keepLocal bool) error
}

// SyncCapabilities lists the optional features of a SyncActions implementation.
type SyncCapabilities struct {
	// RegenerateRecovery enables the "new recovery code" flow. The backend must
	// republish the recovery record to the shared folder for it to be safe.
	RegenerateRecovery bool
}

// SyncDirSuggestion is a one-click shared-folder candidate. Label is a product
// name ("iCloud Drive"), not translated text.
type SyncDirSuggestion struct {
	Label string
	Path  string
}

// SyncDefaults are the wizard's suggested initial values.
type SyncDefaults struct {
	SyncDir       string
	Account       string
	Device        string
	SuggestedDirs []SyncDirSuggestion
}

// SyncSetupRequest is the target a device is set up (or joined) with.
type SyncSetupRequest struct {
	SyncDir string
	Account string
	Device  string
}

// SyncJoinRequest identifies this device to an authorizing device. Code is
// opaque to the UI: it is shown, copied and pasted, never parsed.
type SyncJoinRequest struct {
	Account     string
	Device      string
	Fingerprint string
	Code        string
}

// SyncPeer is a device that asked to join, as decoded from its join code.
type SyncPeer struct {
	Account     string
	Device      string
	Fingerprint string
}

// SyncPairingOffer is what the authorizing device shows after CreatePairing.
type SyncPairingOffer struct {
	PeerDevice            string
	PeerFingerprint       string
	AuthorizerFingerprint string
	ShortCode             string
	Payload               string
	ExpiresAt             time.Time
}

// SyncAcceptRequest is what the new device collects to finish joining.
type SyncAcceptRequest struct {
	Payload               string
	ShortCode             string
	AuthorizerFingerprint string
	RecoveryCode          string
}

// SyncDevice is one paired device.
type SyncDevice struct {
	ID          string
	Fingerprint string
	Self        bool
}

// SyncRunSummary is the outcome of one SyncNow pass.
type SyncRunSummary struct {
	At          time.Time
	Pulled      int
	Ingested    int
	Conflicts   int
	Diagnostics int
}

// SyncConflict is one unresolved conflict with both sides' payloads. The
// payloads are plaintext in memory only for as long as it takes to build a
// syncPreview of each.
type SyncConflict struct {
	ObjectID      string
	ConflictID    string
	Class         coresync.DataClass
	LocalVersion  uint64
	RemoteVersion uint64
	LocalPayload  []byte
	RemotePayload []byte
}

// ---------------------------------------------------------------------------
// Per-controller UI state
// ---------------------------------------------------------------------------

type syncFlow uint8

const (
	syncFlowNone syncFlow = iota
	syncFlowNew           // first device: create the account
	syncFlowJoin          // another device: join an existing account
)

type syncStep uint8

const (
	syncStepTarget   syncStep = iota // shared folder and names
	syncStepScope                    // what will sync (new flow)
	syncStepRecovery                 // recovery code shown, waiting for the echo (new flow)
	syncStepJoinCode                 // this device's join code shown (join flow)
	syncStepAccept                   // pairing payload, codes and fingerprint (join flow)
)

type syncLaneID uint8

const (
	laneSetup syncLaneID = iota
	lanePair
	laneRecovery
	laneDevices
	laneConflicts
	laneRun
	syncLaneCount
)

// syncLane serialises one kind of background work and remembers its last error.
// gen invalidates results of work that was superseded (for example by
// SetSyncActions) while it was still running.
type syncLane struct {
	busy bool
	gen  uint64
	err  syncErrorInfo
}

const (
	syncTimeoutQuick = 10 * time.Second
	syncTimeoutSetup = 45 * time.Second
	syncTimeoutRun   = 90 * time.Second
	syncListTTL      = 20 * time.Second
)

type syncWizardState struct {
	flow syncFlow
	step syncStep

	dir, account, device string
	suggestions          []SyncDirSuggestion

	// New flow. recoveryCode is a secret: it exists only between Bootstrap
	// returning and the person confirming (or abandoning) it.
	recoveryCode  string
	echo          string
	cancelConfirm bool

	// Join flow.
	join       SyncJoinRequest
	payload    string
	shortCode  string
	authorizer string
	recoveryIn string // typed by the person; cleared with the wizard
}

func (w *syncWizardState) clearSecrets() {
	w.recoveryCode, w.echo, w.recoveryIn = "", "", ""
}

// applyDefaults fills the fields the person has not typed into yet. Names are
// sanitised here, so a backend may simply hand over the raw host name.
func (w *syncWizardState) applyDefaults(d SyncDefaults) {
	if strings.TrimSpace(w.dir) == "" {
		w.dir = d.SyncDir
	}
	if strings.TrimSpace(w.account) == "" {
		w.account = suggestSyncName(nonEmptyOr(d.Account, "clavis"))
	}
	if strings.TrimSpace(w.device) == "" {
		w.device = suggestSyncName(d.Device)
	}
	w.suggestions = append([]SyncDirSuggestion(nil), d.SuggestedDirs...)
}

type syncPairState struct {
	open  bool
	code  string
	peer  *SyncPeer
	offer *SyncPairingOffer
}

type syncRecoveryState struct {
	verify     string
	newCode    string // secret, like syncWizardState.recoveryCode
	newEcho    string
	regenAsk   bool // the "sync pauses until you confirm" warning is showing
	confirmNew bool
}

func (r *syncRecoveryState) clearSecrets() {
	r.verify, r.newCode, r.newEcho = "", "", ""
}

type syncDevicesState struct {
	loaded        bool
	items         []SyncDevice
	at            time.Time
	confirmRemove string
}

type syncConflictItem struct {
	ObjectID      string
	ConflictID    string
	Class         coresync.DataClass
	LocalVersion  uint64
	RemoteVersion uint64
	Local         syncPreview
	Remote        syncPreview
}

type syncConflictsState struct {
	loaded    bool
	items     []syncConflictItem
	at        time.Time
	confirmID string // object the keep/adopt confirmation is for
	confirmL  bool   // true: keep local; false: adopt remote
	resolving string // object being resolved right now
}

// syncUIState is everything the Sync page remembers between frames. It lives in
// controllerSubStates (never in a package global) and is wiped by Close.
type syncUIState struct {
	mu         sync.Mutex
	actions    SyncActions
	actionsGen uint64
	caps       SyncCapabilities
	home       string

	lanes     [syncLaneCount]syncLane
	wizard    syncWizardState
	pair      syncPairState
	recovery  syncRecoveryState
	devices   syncDevicesState
	conflicts syncConflictsState
	lastRun   *SyncRunSummary
	copied    map[string]time.Time // copy button key -> end of its "Copied" feedback
	notice    syncNotice           // set by a job's apply; shown by the runner once
}

// syncNotice is a page notice a job's apply func asks for, for outcomes that a
// static syncJob.notice cannot describe (for example "joined, but ...").
type syncNotice struct {
	Key  string
	Tone chipTone
}

func newSyncUIState() *syncUIState {
	home, _ := os.UserHomeDir()
	return &syncUIState{home: home}
}

// resetLocked returns the state to "nothing in progress" and invalidates every
// in-flight job. Callers hold st.mu.
func (st *syncUIState) resetLocked() {
	st.wizard.clearSecrets()
	st.recovery.clearSecrets()
	st.wizard = syncWizardState{}
	st.pair = syncPairState{}
	st.recovery = syncRecoveryState{}
	st.devices = syncDevicesState{}
	st.conflicts = syncConflictsState{}
	st.lastRun = nil
	st.copied = nil
	for i := range st.lanes {
		st.lanes[i] = syncLane{gen: st.lanes[i].gen + 1}
	}
}

// syncViewSnapshot is a lock-free copy of the state a frame renders from.
type syncViewSnapshot struct {
	// recoveryUnsaved mirrors the persisted "recovery code not confirmed as saved"
	// flag; it is read from the controller, not from syncUIState.
	recoveryUnsaved bool
	hasActions      bool
	caps            SyncCapabilities
	home            string
	lanes           [syncLaneCount]syncLane
	wizard          syncWizardState
	pair            syncPairState
	recovery        syncRecoveryState
	devices         syncDevicesState
	conflicts       syncConflictsState
	lastRun         *SyncRunSummary
}

func (st *syncUIState) snapshot() syncViewSnapshot {
	st.mu.Lock()
	defer st.mu.Unlock()
	snap := syncViewSnapshot{
		hasActions: st.actions != nil,
		caps:       st.caps,
		home:       st.home,
		lanes:      st.lanes,
		wizard:     st.wizard,
		pair:       st.pair,
		recovery:   st.recovery,
		devices:    st.devices,
		conflicts:  st.conflicts,
	}
	snap.wizard.suggestions = append([]SyncDirSuggestion(nil), st.wizard.suggestions...)
	snap.devices.items = append([]SyncDevice(nil), st.devices.items...)
	snap.conflicts.items = append([]syncConflictItem(nil), st.conflicts.items...)
	if st.pair.peer != nil {
		peer := *st.pair.peer
		snap.pair.peer = &peer
	}
	if st.pair.offer != nil {
		offer := *st.pair.offer
		snap.pair.offer = &offer
	}
	if st.lastRun != nil {
		run := *st.lastRun
		snap.lastRun = &run
	}
	return snap
}

func (a *AppController) syncUI() *syncUIState { return a.syncUIStateFor() }

// SetSyncActions installs the host's sync backend. Passing nil restores the
// read-only page. Changing the backend drops all pending UI state, including
// any recovery code on screen.
func (a *AppController) SetSyncActions(actions SyncActions) {
	if a == nil {
		return
	}
	var caps SyncCapabilities
	if actions != nil {
		caps = actions.Capabilities()
	}
	st := a.syncUI()
	st.mu.Lock()
	st.actions = actions
	st.caps = caps
	st.actionsGen++
	st.resetLocked()
	st.mu.Unlock()
	a.requestRepaint()
}

// wipeSecrets clears every secret the Sync page holds and detaches the backend.
// It is called when the controller closes.
func (st *syncUIState) wipeSecrets() {
	st.mu.Lock()
	// Everything, not only the recovery strings: the pairing offer, the pasted
	// payload, the short code and the typed fingerprint are credentials for as long
	// as they are valid, and nothing here needs to outlive the controller.
	st.resetLocked()
	st.actions = nil
	st.actionsGen++
	st.mu.Unlock()
}

// ---------------------------------------------------------------------------
// Background job runner
// ---------------------------------------------------------------------------

// syncApply publishes a job's result into the UI state; it runs with st.mu held.
type syncApply func(st *syncUIState)

// syncJob describes one unit of background sync work.
type syncJob struct {
	lane    syncLaneID
	timeout time.Duration
	// begin runs under the state lock the moment the lane is acquired, before the
	// goroutine starts. Use it for state that must be set if, and only if, the job
	// actually starts (for example the row marked "resolving").
	begin func(st *syncUIState)
	// notice is the i18n key of the page notice shown when the job succeeds.
	notice string
	// refresh marks a mutating job: the status snapshot and the lists are
	// re-read afterwards.
	refresh bool
	work    func(ctx context.Context, act SyncActions) (syncApply, error)
}

// syncStart runs job off the UI thread. It returns false, doing nothing, when no
// backend is installed, the lane is already busy, or the controller is closed.
// A frame is requested whenever the job finishes.
func (a *AppController) syncStart(svc ui.Services, job syncJob) bool {
	if a == nil || a.isClosed() {
		return false
	}
	st := a.syncUI()
	st.mu.Lock()
	act := st.actions
	lane := &st.lanes[job.lane]
	if act == nil || lane.busy {
		st.mu.Unlock()
		return false
	}
	lane.busy = true
	lane.err = syncErrorInfo{}
	lane.gen++
	gen, actionsGen, home := lane.gen, st.actionsGen, st.home
	if job.begin != nil {
		job.begin(st)
	}
	st.mu.Unlock()

	lifeCtx := a.lifeCtx()
	go func() {
		ctx, cancel := context.WithTimeout(lifeCtx, job.timeout)
		defer cancel()
		apply, err := runSyncWork(ctx, act, job.work)

		var notice syncNotice
		st.mu.Lock()
		current := st.actionsGen == actionsGen && st.lanes[job.lane].gen == gen
		if current {
			l := &st.lanes[job.lane]
			l.busy = false
			if err != nil {
				l.err = laneSyncError(job.lane, classifySyncError(err, home))
			}
			// apply runs on failure too: a job may need to release state it set
			// before starting (for example the row marked "resolving").
			if apply != nil {
				apply(st)
			}
			notice, st.notice = st.notice, syncNotice{}
		}
		st.mu.Unlock()

		if lifeCtx.Err() != nil || a.isClosed() {
			return
		}
		if current && err == nil {
			switch {
			case notice.Key != "":
				a.setPageNotice("sync", i18n.T(notice.Key), notice.Tone)
			case job.notice != "":
				a.setPageNotice("sync", i18n.T(job.notice), chipSuccess)
			}
			if job.refresh {
				a.invalidateSyncStatus(svc)
			}
		}
		svc.Invalidate()
		a.requestRepaint()
	}()
	return true
}

// laneSyncError words a classified error for the screen it appears on. On the
// pairing panel "device revoked" and "not paired" describe the device being added,
// not this one, and must not read as if this device had a problem.
func laneSyncError(lane syncLaneID, info syncErrorInfo) syncErrorInfo {
	if lane != lanePair {
		return info
	}
	switch info.Key {
	case "settings.sync.err.device_revoked":
		info.Key = "settings.sync.err.peer_revoked"
	case "settings.sync.err.device_not_paired":
		info.Key = "settings.sync.err.peer_not_paired"
	}
	return info
}

// errSyncInternal replaces a panic inside a backend call. The panic value is
// dropped on purpose: it could carry secrets.
var errSyncInternal = errors.New("sync ui: the backend call failed unexpectedly")

// runSyncWork runs work and turns a panic into an error. A bug in the host's
// adapter must not take down the whole launcher, and must not leave the lane
// busy forever.
func runSyncWork(ctx context.Context, act SyncActions, work func(context.Context, SyncActions) (syncApply, error)) (apply syncApply, err error) {
	defer func() {
		if recover() != nil {
			apply, err = nil, errSyncInternal
		}
	}()
	return work(ctx, act)
}

// invalidateSyncStatus marks the cached status snapshot stale and re-reads it,
// so the status card reflects a mutation without waiting out the cache TTL. The
// previous value stays on screen meanwhile; the page never flickers to a
// loading state.
func (a *AppController) invalidateSyncStatus(svc ui.Services) {
	if a == nil {
		return
	}
	entry := a.syncStatusCache()
	entry.mu.Lock()
	entry.invalidations++
	entry.fetchedAt = time.Time{}
	entry.mu.Unlock()
	a.forceRefreshSyncStatus(svc)
}

// ---------------------------------------------------------------------------
// Wizard operations
// ---------------------------------------------------------------------------

// syncWizardOpen starts the set-up (flow new) or join (flow join) wizard and
// loads the suggested defaults in the background.
func (a *AppController) syncWizardOpen(svc ui.Services, flow syncFlow) {
	st := a.syncUI()
	st.mu.Lock()
	st.wizard.clearSecrets()
	st.wizard = syncWizardState{flow: flow, step: syncStepTarget}
	st.lanes[laneSetup].err = syncErrorInfo{}
	st.mu.Unlock()
	a.syncStart(svc, syncJob{lane: laneSetup, timeout: syncTimeoutQuick, work: func(ctx context.Context, act SyncActions) (syncApply, error) {
		defaults := act.Defaults(ctx)
		return func(st *syncUIState) {
			if st.wizard.flow == flow {
				st.wizard.applyDefaults(defaults)
			}
		}, nil
	}})
	a.requestRepaint()
}

// syncWizardCancel closes the wizard and wipes its secrets. It refuses while a
// setup call is in flight (its result would otherwise arrive with nowhere to go),
// and while a recovery code is on screen it first asks for confirmation.
func (a *AppController) syncWizardCancel(force bool) bool {
	st := a.syncUI()
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.lanes[laneSetup].busy {
		return false
	}
	if !force && st.wizard.step == syncStepRecovery && st.wizard.recoveryCode != "" {
		st.wizard.cancelConfirm = true
		return false
	}
	st.wizard.clearSecrets()
	st.wizard = syncWizardState{}
	st.lanes[laneSetup].err = syncErrorInfo{}
	return true
}

func (a *AppController) syncWizardKeepEditing() {
	st := a.syncUI()
	st.mu.Lock()
	st.wizard.cancelConfirm = false
	st.mu.Unlock()
}

// syncWizardBack steps back one screen where that is safe. It never leaves the
// recovery step: once the account exists the code must be confirmed or cancelled.
func (a *AppController) syncWizardBack() {
	st := a.syncUI()
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.lanes[laneSetup].busy {
		return
	}
	switch w := &st.wizard; w.step {
	case syncStepScope:
		w.step = syncStepTarget
	case syncStepJoinCode:
		w.step = syncStepTarget
	case syncStepAccept:
		w.step = syncStepJoinCode
	}
	st.lanes[laneSetup].err = syncErrorInfo{}
}

// syncWizardSetField stores one wizard text field. Secrets and long pasted
// values are length-capped here as well as in the widgets.
func (a *AppController) syncWizardSetField(field string, value string) {
	st := a.syncUI()
	st.mu.Lock()
	defer st.mu.Unlock()
	w := &st.wizard
	switch field {
	case "dir":
		w.dir = capRunes(value, syncPathMaxLen)
	case "account":
		w.account = capRunes(value, syncNameMaxLen)
	case "device":
		w.device = capRunes(value, syncNameMaxLen)
	case "echo":
		w.echo = capRunes(value, syncRecoveryCodeLen*2)
	case "payload":
		w.payload = capRunes(value, syncPayloadMax)
	case "short_code":
		w.shortCode = capRunes(value, syncShortCodeLen*2)
	case "authorizer":
		w.authorizer = capRunes(value, syncFingerprintLen*2)
	case "recovery_in":
		w.recoveryIn = capRunes(value, syncRecoveryCodeLen*2)
	}
}

func capRunes(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

// syncWizardTargetIssues validates the wizard's target fields for display.
func syncWizardTargetIssues(w syncWizardState) (dir, account, device syncInputIssue) {
	return validateSyncDirInput(w.dir), validateSyncName(strings.TrimSpace(w.account)), validateSyncName(strings.TrimSpace(w.device))
}

func (w syncWizardState) request() SyncSetupRequest {
	return SyncSetupRequest{
		SyncDir: strings.TrimSpace(w.dir),
		Account: strings.TrimSpace(w.account),
		Device:  strings.TrimSpace(w.device),
	}
}

// syncWizardSubmitTarget leaves the target screen: to the scope screen for a new
// account, or — after preparing this device's join code — to the join-code
// screen when joining.
func (a *AppController) syncWizardSubmitTarget(svc ui.Services) {
	st := a.syncUI()
	st.mu.Lock()
	w := st.wizard
	st.mu.Unlock()
	if w.step != syncStepTarget {
		return
	}
	if d, ac, dv := syncWizardTargetIssues(w); d != syncInputOK || ac != syncInputOK || dv != syncInputOK {
		return
	}
	switch w.flow {
	case syncFlowNew:
		st.mu.Lock()
		st.wizard.step = syncStepScope
		st.lanes[laneSetup].err = syncErrorInfo{}
		st.mu.Unlock()
		a.requestRepaint()
	case syncFlowJoin:
		req := w.request()
		a.syncStart(svc, syncJob{lane: laneSetup, timeout: syncTimeoutSetup, work: func(ctx context.Context, act SyncActions) (syncApply, error) {
			join, err := act.LocalJoinRequest(ctx, req)
			if err != nil {
				return nil, err
			}
			return func(st *syncUIState) {
				if st.wizard.flow == syncFlowJoin {
					st.wizard.join = join
					st.wizard.step = syncStepJoinCode
				}
			}, nil
		}})
	}
}

// syncWizardToAccept moves from the join-code screen to the accept form.
func (a *AppController) syncWizardToAccept() {
	st := a.syncUI()
	st.mu.Lock()
	if st.wizard.flow == syncFlowJoin && st.wizard.step == syncStepJoinCode {
		st.wizard.step = syncStepAccept
	}
	st.mu.Unlock()
	a.requestRepaint()
}

// syncWizardBootstrap creates the account on this device and moves to the
// recovery screen with the one-time code.
func (a *AppController) syncWizardBootstrap(svc ui.Services) {
	st := a.syncUI()
	st.mu.Lock()
	w := st.wizard
	st.mu.Unlock()
	if w.flow != syncFlowNew || w.step != syncStepScope {
		return
	}
	req := w.request()
	a.syncStart(svc, syncJob{lane: laneSetup, timeout: syncTimeoutSetup, refresh: true, work: func(ctx context.Context, act SyncActions) (syncApply, error) {
		code, err := act.Bootstrap(ctx, req)
		if err != nil {
			return nil, err
		}
		// The code can be shown only now. Record, durably and before anything else
		// can go wrong, that nobody has confirmed saving it: if the app quits or
		// crashes with the code on screen, the Recovery card still says so.
		a.setSyncRecoveryUnsaved(true)
		return func(st *syncUIState) {
			st.wizard.recoveryCode = code
			st.wizard.echo = ""
			st.wizard.step = syncStepRecovery
			st.wizard.flow = syncFlowNew
		}, nil
	}})
}

// syncWizardEchoMatches reports whether the typed echo equals the shown code.
func syncWizardEchoMatches(w syncWizardState) bool {
	return w.step == syncStepRecovery && syncRecoveryCodesMatch(w.recoveryCode, w.echo)
}

// syncWizardFinishNew completes set-up once the person has typed the recovery
// code back correctly. It wipes the code and closes the wizard.
func (a *AppController) syncWizardFinishNew(svc ui.Services) bool {
	st := a.syncUI()
	st.mu.Lock()
	ok := st.wizard.flow == syncFlowNew && syncWizardEchoMatches(st.wizard)
	if ok {
		st.wizard.clearSecrets()
		st.wizard = syncWizardState{}
	}
	st.mu.Unlock()
	if !ok {
		return false
	}
	a.setSyncRecoveryUnsaved(false)
	a.setPageNotice("sync", i18n.T("settings.sync.notice.setup_done"), chipSuccess)
	a.invalidateSyncStatus(svc)
	a.requestRepaint()
	return true
}

// syncAcceptIssues validates the join form. A blank recovery code is allowed:
// the device then joins with sync paused until the code is verified.
func syncAcceptIssues(w syncWizardState) (payload, short, fingerprint, recovery syncInputIssue) {
	p := strings.TrimSpace(w.payload)
	switch {
	case p == "":
		payload = syncInputEmpty
	case len(p) > syncPayloadMax:
		payload = syncInputTooLong
	}
	short = validateSyncShortCode(w.shortCode)
	fingerprint = validateSyncFingerprint(w.authorizer)
	if normalizeSyncCode(w.recoveryIn) != "" {
		recovery = validateSyncRecoveryCode(w.recoveryIn)
	}
	return
}

// syncJoinAccept finishes joining with the pairing payload from the authorizing
// device. The person types the short code and the authorizer's fingerprint
// themselves; that comparison between two screens is what authenticates it.
func (a *AppController) syncJoinAccept(svc ui.Services) {
	st := a.syncUI()
	st.mu.Lock()
	w := st.wizard
	st.mu.Unlock()
	if w.flow != syncFlowJoin || w.step != syncStepAccept {
		return
	}
	if p, s, f, r := syncAcceptIssues(w); p != syncInputOK || s != syncInputOK || f != syncInputOK || r != syncInputOK {
		return
	}
	// The recovery code is verified in a second call, not handed to AcceptPairing:
	// the backend finishes pairing before it checks the code, so a mistyped code
	// would fail the call after the device had already joined, and retrying the
	// same (now used) pairing code could never succeed. Pairing first and
	// verifying after leaves a joined device with a clear "verify" state instead.
	req := SyncAcceptRequest{
		Payload:               strings.TrimSpace(w.payload),
		ShortCode:             normalizeSyncCode(w.shortCode),
		AuthorizerFingerprint: normalizeSyncFingerprint(w.authorizer),
	}
	recovery := normalizeSyncCode(w.recoveryIn)
	a.syncStart(svc, syncJob{lane: laneSetup, timeout: syncTimeoutSetup, refresh: true, notice: "settings.sync.notice.joined", work: func(ctx context.Context, act SyncActions) (syncApply, error) {
		if err := act.AcceptPairing(ctx, req); err != nil {
			return nil, err
		}
		var verifyErr error
		if recovery != "" {
			verifyErr = act.VerifyRecoveryCode(ctx, recovery)
		}
		return func(st *syncUIState) {
			st.wizard.clearSecrets()
			st.wizard = syncWizardState{}
			switch {
			case verifyErr == nil:
			case classifySyncError(verifyErr, "").Key == "settings.sync.err.recovery_mismatch":
				st.notice = syncNotice{Key: "settings.sync.notice.joined_unverified", Tone: chipWarning}
			default:
				// A timeout or a closed backend says nothing about the code itself.
				st.notice = syncNotice{Key: "settings.sync.notice.joined_verify_failed", Tone: chipWarning}
			}
		}, nil
	}})
}

// ---------------------------------------------------------------------------
// Pairing (authorizing device)
// ---------------------------------------------------------------------------

func (a *AppController) syncPairOpen() {
	st := a.syncUI()
	st.mu.Lock()
	st.pair = syncPairState{open: true}
	st.lanes[lanePair].err = syncErrorInfo{}
	st.mu.Unlock()
	a.requestRepaint()
}

func (a *AppController) syncPairClose() {
	st := a.syncUI()
	st.mu.Lock()
	if !st.lanes[lanePair].busy {
		st.pair = syncPairState{}
		st.lanes[lanePair].err = syncErrorInfo{}
	}
	st.mu.Unlock()
	a.requestRepaint()
}

// syncPairSetCode stores the pasted join code. Any change forgets the reviewed
// peer and the offer: they belonged to the previous code.
func (a *AppController) syncPairSetCode(code string) {
	st := a.syncUI()
	st.mu.Lock()
	code = capRunes(code, syncJoinCodeMax)
	if st.pair.code != code {
		st.pair.code = code
		st.pair.peer = nil
		st.pair.offer = nil
		st.lanes[lanePair].err = syncErrorInfo{}
	}
	st.mu.Unlock()
}

func (a *AppController) syncPairInspect(svc ui.Services) {
	st := a.syncUI()
	st.mu.Lock()
	code := strings.TrimSpace(st.pair.code)
	st.mu.Unlock()
	if code == "" {
		return
	}
	a.syncStart(svc, syncJob{lane: lanePair, timeout: syncTimeoutQuick, work: func(ctx context.Context, act SyncActions) (syncApply, error) {
		peer, err := act.InspectJoinCode(ctx, code)
		if err != nil {
			return nil, err
		}
		return func(st *syncUIState) {
			if strings.TrimSpace(st.pair.code) == code {
				st.pair.peer = &peer
				st.pair.offer = nil
			}
		}, nil
	}})
}

// syncPairGenerate authorizes the reviewed device and produces the short-lived
// pairing offer. It requires a peer that was inspected for the current code.
func (a *AppController) syncPairGenerate(svc ui.Services) {
	st := a.syncUI()
	st.mu.Lock()
	code := strings.TrimSpace(st.pair.code)
	reviewed := st.pair.peer != nil
	st.mu.Unlock()
	if code == "" || !reviewed {
		return
	}
	a.syncStart(svc, syncJob{lane: lanePair, timeout: syncTimeoutSetup, refresh: true, work: func(ctx context.Context, act SyncActions) (syncApply, error) {
		offer, err := act.CreatePairing(ctx, code)
		if err != nil {
			return nil, err
		}
		return func(st *syncUIState) {
			if strings.TrimSpace(st.pair.code) == code {
				st.pair.offer = &offer
			}
			// The backend registers the new device the moment the offer is made, so
			// it already belongs to the account: show it in the list now.
			st.devices.loaded = false
		}, nil
	}})
}

// ---------------------------------------------------------------------------
// Recovery code
// ---------------------------------------------------------------------------

func (a *AppController) syncRecoverySetField(field, value string) {
	st := a.syncUI()
	st.mu.Lock()
	defer st.mu.Unlock()
	switch field {
	case "verify":
		st.recovery.verify = capRunes(value, syncRecoveryCodeLen*2)
	case "new_echo":
		st.recovery.newEcho = capRunes(value, syncRecoveryCodeLen*2)
	}
}

// syncRecoveryVerify checks the typed code against the account's recovery
// material; success also confirms the recovery code and resumes sync.
func (a *AppController) syncRecoveryVerify(svc ui.Services) {
	st := a.syncUI()
	st.mu.Lock()
	typed := st.recovery.verify
	st.mu.Unlock()
	if validateSyncRecoveryCode(typed) != syncInputOK {
		return
	}
	code := normalizeSyncCode(typed)
	a.syncStart(svc, syncJob{lane: laneRecovery, timeout: syncTimeoutQuick, refresh: true, notice: "settings.sync.notice.recovery_verified", work: func(ctx context.Context, act SyncActions) (syncApply, error) {
		if err := act.VerifyRecoveryCode(ctx, code); err != nil {
			return nil, err
		}
		// Typing the right code proves the person has it.
		a.setSyncRecoveryUnsaved(false)
		return func(st *syncUIState) { st.recovery.verify = "" }, nil
	}})
}

func (a *AppController) syncRecoveryAskRegenerate(ask bool) {
	st := a.syncUI()
	st.mu.Lock()
	if st.caps.RegenerateRecovery && st.recovery.newCode == "" {
		st.recovery.regenAsk = ask
	}
	st.mu.Unlock()
	a.requestRepaint()
}

// syncRecoveryRegenerate replaces the recovery code. The new code is held until
// the person types it back, because the backend pauses sync until it is confirmed.
func (a *AppController) syncRecoveryRegenerate(svc ui.Services) {
	st := a.syncUI()
	st.mu.Lock()
	allowed := st.caps.RegenerateRecovery && st.recovery.newCode == ""
	st.mu.Unlock()
	if !allowed {
		return
	}
	a.syncStart(svc, syncJob{lane: laneRecovery, timeout: syncTimeoutSetup, refresh: true, work: func(ctx context.Context, act SyncActions) (syncApply, error) {
		code, err := act.RegenerateRecoveryCode(ctx)
		if err != nil {
			return nil, err
		}
		a.setSyncRecoveryUnsaved(true)
		return func(st *syncUIState) {
			st.recovery.regenAsk = false
			st.recovery.newCode = code
			st.recovery.newEcho = ""
		}, nil
	}})
}

// syncRecoveryConfirmNew confirms a regenerated code once it was typed back.
func (a *AppController) syncRecoveryConfirmNew(svc ui.Services) {
	st := a.syncUI()
	st.mu.Lock()
	code := st.recovery.newCode
	ok := syncRecoveryCodesMatch(code, st.recovery.newEcho)
	st.mu.Unlock()
	if !ok {
		return
	}
	a.syncStart(svc, syncJob{lane: laneRecovery, timeout: syncTimeoutQuick, refresh: true, notice: "settings.sync.notice.recovery_regenerated", work: func(ctx context.Context, act SyncActions) (syncApply, error) {
		if err := act.VerifyRecoveryCode(ctx, code); err != nil {
			return nil, err
		}
		a.setSyncRecoveryUnsaved(false)
		return func(st *syncUIState) { st.recovery.clearSecrets() }, nil
	}})
}

// ---------------------------------------------------------------------------
// Devices
// ---------------------------------------------------------------------------

// syncEnsureLists loads the device and conflict lists on first use and again
// once they are older than syncListTTL. It is cheap enough to call every frame.
func (a *AppController) syncEnsureLists(svc ui.Services) {
	st := a.syncUI()
	now := time.Now()
	st.mu.Lock()
	needDevices := st.actions != nil && !st.lanes[laneDevices].busy && st.lanes[laneDevices].err.Key == "" &&
		(!st.devices.loaded || now.Sub(st.devices.at) >= syncListTTL)
	needConflicts := st.actions != nil && !st.lanes[laneConflicts].busy && st.lanes[laneConflicts].err.Key == "" &&
		(!st.conflicts.loaded || now.Sub(st.conflicts.at) >= syncListTTL)
	st.mu.Unlock()
	if needDevices {
		a.syncLoadDevices(svc)
	}
	if needConflicts {
		a.syncLoadConflicts(svc)
	}
}

func (a *AppController) syncLoadDevices(svc ui.Services) {
	a.syncStart(svc, syncJob{lane: laneDevices, timeout: syncTimeoutQuick, work: func(ctx context.Context, act SyncActions) (syncApply, error) {
		items, err := act.Devices(ctx)
		if err != nil {
			return nil, err
		}
		return func(st *syncUIState) {
			st.devices.items = items
			st.devices.loaded = true
			st.devices.at = time.Now()
		}, nil
	}})
}

// syncRefreshLists forgets what was loaded and the errors from loading it, so
// the next frame fetches both lists again.
func (a *AppController) syncRefreshLists() {
	st := a.syncUI()
	st.mu.Lock()
	st.devices.loaded, st.conflicts.loaded = false, false
	st.lanes[laneDevices].err, st.lanes[laneConflicts].err = syncErrorInfo{}, syncErrorInfo{}
	st.mu.Unlock()
	a.requestRepaint()
}

func (a *AppController) syncAskRemoveDevice(id string) {
	st := a.syncUI()
	st.mu.Lock()
	st.devices.confirmRemove = id
	st.mu.Unlock()
	a.requestRepaint()
}

// syncRemoveDevice revokes id. This device itself cannot be removed from here.
func (a *AppController) syncRemoveDevice(svc ui.Services, id string) {
	st := a.syncUI()
	st.mu.Lock()
	var self bool
	for _, d := range st.devices.items {
		if d.ID == id {
			self = d.Self
		}
	}
	st.mu.Unlock()
	if id == "" || self {
		return
	}
	a.syncStart(svc, syncJob{lane: laneDevices, timeout: syncTimeoutSetup, refresh: true, notice: "settings.sync.notice.device_removed", work: func(ctx context.Context, act SyncActions) (syncApply, error) {
		if err := act.RemoveDevice(ctx, id); err != nil {
			return nil, err
		}
		return func(st *syncUIState) {
			st.devices.confirmRemove = ""
			st.devices.loaded = false
		}, nil
	}})
}

// ---------------------------------------------------------------------------
// Conflicts and sync runs
// ---------------------------------------------------------------------------

func (a *AppController) syncLoadConflicts(svc ui.Services) {
	a.syncStart(svc, syncJob{lane: laneConflicts, timeout: syncTimeoutQuick, work: func(ctx context.Context, act SyncActions) (syncApply, error) {
		raw, err := act.Conflicts(ctx)
		if err != nil {
			return nil, err
		}
		items := make([]syncConflictItem, 0, len(raw))
		for _, c := range raw {
			items = append(items, syncConflictItem{
				ObjectID:      c.ObjectID,
				ConflictID:    c.ConflictID,
				Class:         c.Class,
				LocalVersion:  c.LocalVersion,
				RemoteVersion: c.RemoteVersion,
				Local:         syncPayloadPreview(c.Class, c.LocalPayload),
				Remote:        syncPayloadPreview(c.Class, c.RemotePayload),
			})
		}
		return func(st *syncUIState) {
			st.conflicts.items = items
			st.conflicts.loaded = true
			st.conflicts.at = time.Now()
			if st.conflicts.confirmID != "" && !syncHasConflict(items, st.conflicts.confirmID) {
				st.conflicts.confirmID = ""
			}
		}, nil
	}})
}

func syncHasConflict(items []syncConflictItem, id string) bool {
	for _, it := range items {
		if it.ObjectID == id || it.ConflictID == id {
			return true
		}
	}
	return false
}

func (a *AppController) syncAskResolve(objectID string, keepLocal bool) {
	st := a.syncUI()
	st.mu.Lock()
	st.conflicts.confirmID, st.conflicts.confirmL = objectID, keepLocal
	st.mu.Unlock()
	a.requestRepaint()
}

func (a *AppController) syncCancelResolve() {
	st := a.syncUI()
	st.mu.Lock()
	st.conflicts.confirmID = ""
	st.mu.Unlock()
	a.requestRepaint()
}

// syncResolveConflict applies the confirmed choice for one conflict, then
// reloads the list so a resolved conflict disappears.
func (a *AppController) syncResolveConflict(svc ui.Services, objectID string, keepLocal bool) {
	if objectID == "" {
		return
	}
	// The row is marked "resolving" by begin, under the lane lock, so it is marked
	// if and only if this job really started. Marking it first and unmarking when
	// the start is refused (the lane busy with something else) would also wipe the
	// marker of a resolution that is genuinely in flight.
	a.syncStart(svc, syncJob{
		lane: laneConflicts, timeout: syncTimeoutSetup, refresh: true, notice: "settings.sync.notice.conflict_resolved",
		begin: func(st *syncUIState) { st.conflicts.resolving = objectID },
		work: func(ctx context.Context, act SyncActions) (syncApply, error) {
			if err := act.ResolveConflict(ctx, objectID, keepLocal); err != nil {
				return func(st *syncUIState) { st.conflicts.resolving = "" }, err
			}
			return func(st *syncUIState) {
				st.conflicts.resolving = ""
				st.conflicts.confirmID = ""
				st.conflicts.loaded = false
			}, nil
		},
	})
}

// syncRunNow performs one synchronisation pass and refreshes everything shown.
func (a *AppController) syncRunNow(svc ui.Services) {
	a.syncStart(svc, syncJob{lane: laneRun, timeout: syncTimeoutRun, refresh: true, work: func(ctx context.Context, act SyncActions) (syncApply, error) {
		summary, err := act.SyncNow(ctx)
		if err != nil {
			return nil, err
		}
		return func(st *syncUIState) {
			st.lastRun = &summary
			st.devices.loaded = false
			st.conflicts.loaded = false
		}, nil
	}})
}

// ---------------------------------------------------------------------------
// "Recovery code not confirmed as saved"
// ---------------------------------------------------------------------------

// syncRecoveryUnsaved reports whether a recovery code was shown and never
// confirmed as saved. The flag lives in ui-state.json, so it survives a restart:
// the code itself cannot be shown again, and nothing else may let the person
// believe it is safe.
func (a *AppController) syncRecoveryUnsaved() bool {
	if a == nil {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.loadUIStateLocked()
	return a.uiPersist.state.SyncRecoveryUnsaved
}

// setSyncRecoveryUnsaved records the flag and writes it to disk immediately,
// bypassing the debounce used for the dragged dividers: it must already be on
// disk by the time the code appears.
func (a *AppController) setSyncRecoveryUnsaved(unsaved bool) {
	if a == nil {
		return
	}
	a.mu.Lock()
	a.loadUIStateLocked()
	changed := a.uiPersist.state.SyncRecoveryUnsaved != unsaved
	a.uiPersist.state.SyncRecoveryUnsaved = unsaved
	if changed {
		a.uiPersist.dirty = true
	}
	a.mu.Unlock()
	if changed {
		a.saveUIState()
		a.requestRepaint()
	}
}

// syncDismissRecoveryUnsaved is the "I've saved it" answer for a person who kept
// the code without typing it back (for example by copying it into a password manager).
func (a *AppController) syncDismissRecoveryUnsaved() {
	a.setSyncRecoveryUnsaved(false)
}

// syncPageDirty is true while a recovery code is on screen: closing the window
// then loses it for good, which is exactly what the "unsaved changes" mark means.
func (a *AppController) syncPageDirty() bool {
	st := a.syncUI()
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.wizard.recoveryCode != "" || st.recovery.newCode != ""
}
