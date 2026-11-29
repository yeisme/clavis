package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	internalsync "github.com/yeisme/clavis/internal/sync"
	coresync "github.com/yeisme/clavis/pkg/core/sync"
	"github.com/yeisme/clavis/uiapp"
)

// This file is the desktop host's implementation of uiapp.SyncActions. It owns
// no protocol logic: every operation is delegated to internal/sync's
// DirTransport (shared-folder ciphertext sync). What it adds is host glue:
// remembering which account/device/folder this install uses, opening the
// transport lazily, decoding the join code and pairing payload the person
// carries between two devices, and turning backend failures into the error
// vocabulary uiapp understands.

const (
	// syncJoinCodeVersion 2 adds the signature that binds the X25519 key to the
	// Ed25519 key whose fingerprint people compare (see signedBytes).
	syncJoinCodeVersion  = 2
	syncJoinCodeMaxBytes = 4096
	syncPayloadMaxBytes  = 16384
	syncNameMaxLen       = 64
	// syncCloseWait bounds how long Close waits for in-flight work at shutdown.
	syncCloseWait = 3 * time.Second
	// syncBootstrapBudget bounds BootstrapAccount once it has started (see Bootstrap).
	syncBootstrapBudget = 2 * time.Minute
	// syncSuggestedDirName is the folder created inside a suggested cloud folder.
	syncSuggestedDirName = "Clavis Sync"
	// syncStateFile is the per-device state database DirTransport keeps in its
	// private directory; initDesktopSyncStatus reads the same file.
	syncStateFile = "sync-state.db"
)

var errSyncActionsClosed = errors.New("sync actions: closed")

var _ uiapp.SyncActions = (*desktopSyncActions)(nil)

// syncTarget identifies the shared folder, account and device a transport is
// opened for.
type syncTarget struct {
	dir, account, device string
}

// desktopSyncActions drives one DirTransport on behalf of the Settings page.
//
// All state is guarded by sem, a one-slot semaphore rather than a mutex so that
// a caller waiting behind a long SyncOnce gives up when its own context ends.
type desktopSyncActions struct {
	privateDir string
	secrets    coresync.SecretStore
	defaultDir string
	now        func() time.Time
	homeDir    func() (string, error)
	hostname   func() (string, error)

	sem    chan struct{}
	closed atomic.Bool

	// testBeforeBootstrapRun, when set, runs just before BootstrapAccount starts.
	// Tests use it to end the caller's context at the worst possible moment.
	testBeforeBootstrapRun func()

	// Guarded by sem.
	tx         *internalsync.DirTransport
	txTarget   syncTarget
	configured *syncTarget // set once a device is set up or joined, or recovered from persisted state
	pending    *syncTarget // target of a join in progress: LocalJoinRequest .. AcceptPairing
}

// newDesktopSyncActions builds the adapter. privateDir must be the directory
// that holds sync-state.db for this install (the one initDesktopSyncStatus
// reads), so the status card reflects what the adapter does. store holds the
// device identity; it must be the 0600 file store, not the keychain. now may be
// nil.
func newDesktopSyncActions(privateDir string, store coresync.SecretStore, defaultSyncDir string, now func() time.Time) *desktopSyncActions {
	if now == nil {
		now = func() time.Time { return time.Now().UTC() }
	}
	return &desktopSyncActions{
		privateDir: privateDir,
		secrets:    store,
		defaultDir: defaultSyncDir,
		now:        now,
		homeDir:    os.UserHomeDir,
		hostname:   os.Hostname,
		sem:        make(chan struct{}, 1),
	}
}

// defaultDesktopSyncDir returns only an explicit operator-provided folder.
// Clavis never invents a local shared directory beside its private data.
func defaultDesktopSyncDir(userDataDir string) string {
	_ = userDataDir
	if dir := strings.TrimSpace(os.Getenv("CLAVIS_SYNC_DIR")); dir != "" {
		return dir
	}
	return ""
}

// Close releases the transport. It waits briefly for in-flight work and makes
// every later call fail with errSyncActionsClosed. It is safe to call twice.
func (a *desktopSyncActions) Close() error {
	if a == nil {
		return nil
	}
	a.closed.Store(true)
	timer := time.NewTimer(syncCloseWait)
	defer timer.Stop()
	select {
	case a.sem <- struct{}{}:
		defer func() { <-a.sem }()
	case <-timer.C:
		return errors.New("sync actions: close timed out waiting for in-flight work")
	}
	a.configured, a.pending = nil, nil
	return a.closeTxLocked()
}

// acquire takes the semaphore, giving up when ctx ends or the adapter closes.
func (a *desktopSyncActions) acquire(ctx context.Context) error {
	if a.closed.Load() {
		return errSyncActionsClosed
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case a.sem <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	if a.closed.Load() {
		<-a.sem
		return errSyncActionsClosed
	}
	return nil
}

func (a *desktopSyncActions) release() { <-a.sem }

func (a *desktopSyncActions) closeTxLocked() error {
	tx := a.tx
	a.tx, a.txTarget = nil, syncTarget{}
	if tx == nil {
		return nil
	}
	return tx.Close()
}

// openLocked returns the transport for t, opening it (and closing one opened for
// another target) when needed.
func (a *desktopSyncActions) openLocked(ctx context.Context, t syncTarget) (*internalsync.DirTransport, error) {
	if a.tx != nil && a.txTarget == t {
		return a.tx, nil
	}
	_ = a.closeTxLocked()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	tx, err := internalsync.OpenDirTransport(ctx, internalsync.DirTransportOptions{
		SyncDir:     t.dir,
		PrivateDir:  a.privateDir,
		AccountID:   t.account,
		DeviceID:    t.device,
		SecretStore: a.secrets,
	})
	if err != nil {
		if strings.Contains(err.Error(), "unsafe sync dir") {
			return nil, syncDirError("not a real folder")
		}
		return nil, err
	}
	a.tx, a.txTarget = tx, t
	return tx, nil
}

// persistedLocked reads the account, device and folder this install was set up
// with from the state database. ok is false when nothing is configured yet.
func (a *desktopSyncActions) persistedLocked(ctx context.Context) (t syncTarget, ok bool, err error) {
	_, _, meta, exists, err := internalsync.InspectStateFileReadOnly(ctx, filepath.Join(a.privateDir, syncStateFile))
	if err != nil {
		return syncTarget{}, false, err
	}
	account, device := strings.TrimSpace(meta.AccountID), strings.TrimSpace(meta.DeviceID)
	if !exists || account == "" || device == "" {
		return syncTarget{}, false, nil
	}
	dir := strings.TrimSpace(meta.SyncDir)
	if dir == "" {
		dir = a.defaultDir
	}
	return syncTarget{dir: dir, account: account, device: device}, true, nil
}

// configuredTxLocked returns the transport of the configured account, or
// uiapp.ErrSyncNotConfigured when this install has none.
func (a *desktopSyncActions) configuredTxLocked(ctx context.Context) (*internalsync.DirTransport, syncTarget, error) {
	t := a.configured
	if t == nil {
		persisted, ok, err := a.persistedLocked(ctx)
		if err != nil {
			return nil, syncTarget{}, err
		}
		if !ok {
			return nil, syncTarget{}, uiapp.ErrSyncNotConfigured
		}
		t = &persisted
		a.configured = t
	}
	tx, err := a.openLocked(ctx, *t)
	if err != nil {
		return nil, syncTarget{}, err
	}
	return tx, *t, nil
}

// refuseIfConfiguredLocked stops a second account from being created on top of
// an existing one.
func (a *desktopSyncActions) refuseIfConfiguredLocked(ctx context.Context) error {
	if a.configured != nil {
		return uiapp.ErrSyncAlreadyConfigured
	}
	_, ok, err := a.persistedLocked(ctx)
	if err != nil {
		return err
	}
	if ok {
		return uiapp.ErrSyncAlreadyConfigured
	}
	return nil
}

// ---------------------------------------------------------------------------
// uiapp.SyncActions
// ---------------------------------------------------------------------------

// Capabilities reports no optional features: DirTransport cannot republish the
// recovery record after PrepareRecoveryCode, so a regenerated code would not
// reach the shared folder.
func (a *desktopSyncActions) Capabilities() uiapp.SyncCapabilities {
	return uiapp.SyncCapabilities{}
}

func (a *desktopSyncActions) Defaults(ctx context.Context) uiapp.SyncDefaults {
	d := uiapp.SyncDefaults{SyncDir: a.defaultDir, Account: "clavis"}
	if host, err := a.hostname(); err == nil {
		d.Device = strings.TrimSpace(host)
	}
	if home, err := a.homeDir(); err == nil && home != "" {
		d.SuggestedDirs = suggestSyncDirs(home)
	}
	if err := a.acquire(ctx); err != nil {
		return d
	}
	defer a.release()
	if t, ok, err := a.persistedLocked(ctx); err == nil && ok {
		d.SyncDir, d.Account, d.Device = t.dir, t.account, t.device
	}
	return d
}

// suggestSyncDirs lists cloud-synced parents that exist under home, each with a
// "Clavis Sync" folder to create in it.
func suggestSyncDirs(home string) []uiapp.SyncDirSuggestion {
	candidates := []struct{ label, parent string }{
		{"iCloud Drive", filepath.Join(home, "Library", "Mobile Documents", "com~apple~CloudDocs")},
		{"Dropbox", filepath.Join(home, "Dropbox")},
		{"Dropbox", filepath.Join(home, "Library", "CloudStorage", "Dropbox")},
		{"OneDrive", filepath.Join(home, "OneDrive")},
	}
	var out []uiapp.SyncDirSuggestion
	seen := map[string]bool{}
	for _, c := range candidates {
		if seen[c.label] {
			continue
		}
		if info, err := os.Stat(c.parent); err == nil && info.IsDir() {
			seen[c.label] = true
			out = append(out, uiapp.SyncDirSuggestion{Label: c.label, Path: filepath.Join(c.parent, syncSuggestedDirName)})
		}
	}
	return out
}

func (a *desktopSyncActions) Bootstrap(ctx context.Context, req uiapp.SyncSetupRequest) (string, error) {
	if err := a.acquire(ctx); err != nil {
		return "", err
	}
	defer a.release()
	t, err := a.normalizeTarget(req)
	if err != nil {
		return "", err
	}
	if err := a.refuseIfConfiguredLocked(ctx); err != nil {
		return "", err
	}
	// A folder carries one account: its envelope paths do not name the account, so a
	// second account set up in it would interleave two unrelated key sets that
	// neither could read. The usual way to get here is choosing "Set up" on the
	// second device instead of "Join".
	if folderHostsAccount(t.dir) {
		return "", uiapp.ErrSyncFolderInUse
	}
	tx, err := a.openLocked(ctx, t)
	if err != nil {
		return "", err
	}
	// BootstrapAccount is not atomic. It registers the account and marks the
	// recovery code confirmed before it publishes anything, and it returns the code
	// only at the very end. If it fails part-way the code is gone, a retry reports
	// "account exists", and the device is stuck. So rule out the avoidable causes of
	// a part-way failure first:
	//   - a folder that cannot be written (probed here), and
	//   - a context that ends while it runs (the UI's job timeout, or the window
	//     closing): it is cut loose from cancellation below and given its own,
	//     generous deadline, so once it starts it runs to completion.
	if err := probeWritable(t.dir); err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err // nothing has been changed yet
	}
	runCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), syncBootstrapBudget)
	defer cancel()
	if a.testBeforeBootstrapRun != nil {
		a.testBeforeBootstrapRun()
	}
	code, err := tx.BootstrapAccount(runCtx)
	if err != nil {
		return "", err
	}
	a.configured, a.pending = &t, nil
	return code, nil
}

// folderHostsAccount reports whether dir already holds a sync account: the first
// device publishes control/devices/<device>.pub.json when it sets the account up.
func folderHostsAccount(dir string) bool {
	entries, err := os.ReadDir(filepath.Join(dir, "control", "devices"))
	if err != nil {
		return false
	}
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".pub.json") {
			return true
		}
	}
	return false
}

func (a *desktopSyncActions) LocalJoinRequest(ctx context.Context, req uiapp.SyncSetupRequest) (uiapp.SyncJoinRequest, error) {
	if err := a.acquire(ctx); err != nil {
		return uiapp.SyncJoinRequest{}, err
	}
	defer a.release()
	t, err := a.normalizeTarget(req)
	if err != nil {
		return uiapp.SyncJoinRequest{}, err
	}
	if err := a.refuseIfConfiguredLocked(ctx); err != nil {
		return uiapp.SyncJoinRequest{}, err
	}
	// The folder must already hold the first device's data, so unlike the set-up
	// flow it is never created here.
	if err := requireExistingDir(t.dir); err != nil {
		return uiapp.SyncJoinRequest{}, err
	}
	// The join code only needs this device's public keys. Reading them from the
	// identity store (the same one DirTransport uses) avoids opening databases or
	// creating the shared folder before the device has actually joined.
	identity, err := coresync.LoadOrCreateDeviceIdentity(a.secrets)
	if err != nil {
		return uiapp.SyncJoinRequest{}, fmt.Errorf("sync: device identity unavailable: %w", err)
	}
	edPub, ok := identity.Ed25519Private.Public().(ed25519.PublicKey)
	if !ok || identity.X25519Private == nil {
		return uiapp.SyncJoinRequest{}, errors.New("sync: device identity is incomplete")
	}
	code, err := encodeSyncJoinCode(t.account, t.device, identity.Ed25519Private, identity.X25519Private.PublicKey().Bytes())
	if err != nil {
		return uiapp.SyncJoinRequest{}, err
	}
	a.pending = &t
	return uiapp.SyncJoinRequest{
		Account:     t.account,
		Device:      t.device,
		Fingerprint: coresync.PairingFingerprint(edPub),
		Code:        code,
	}, nil
}

// peerFromCodeLocked decodes a join code for the authorizing device and rejects
// codes that belong to another account or clash with a device already paired.
func (a *desktopSyncActions) peerFromCodeLocked(ctx context.Context, joinCode string) (*internalsync.DirTransport, syncTarget, syncJoinCodePayload, error) {
	tx, t, err := a.configuredTxLocked(ctx)
	if err != nil {
		return nil, syncTarget{}, syncJoinCodePayload{}, err
	}
	peer, err := decodeSyncJoinCode(joinCode)
	if err != nil {
		return nil, syncTarget{}, syncJoinCodePayload{}, err
	}
	if peer.A != t.account {
		return nil, syncTarget{}, syncJoinCodePayload{}, uiapp.ErrSyncAccountMismatch
	}
	if peer.D == t.device {
		return nil, syncTarget{}, syncJoinCodePayload{}, fmt.Errorf("%w: that device name is already used by this device", uiapp.ErrSyncJoinCodeInvalid)
	}
	if known, err := tx.Store().DevicePublicKey(t.account, peer.D); err == nil && !bytes.Equal(known, peer.E) {
		return nil, syncTarget{}, syncJoinCodePayload{}, fmt.Errorf("%w: that device name is already used by another device", uiapp.ErrSyncJoinCodeInvalid)
	}
	return tx, t, peer, nil
}

func (a *desktopSyncActions) InspectJoinCode(ctx context.Context, joinCode string) (uiapp.SyncPeer, error) {
	if err := a.acquire(ctx); err != nil {
		return uiapp.SyncPeer{}, err
	}
	defer a.release()
	_, _, peer, err := a.peerFromCodeLocked(ctx, joinCode)
	if err != nil {
		return uiapp.SyncPeer{}, err
	}
	return uiapp.SyncPeer{Account: peer.A, Device: peer.D, Fingerprint: coresync.PairingFingerprint(ed25519.PublicKey(peer.E))}, nil
}

func (a *desktopSyncActions) CreatePairing(ctx context.Context, joinCode string) (uiapp.SyncPairingOffer, error) {
	if err := a.acquire(ctx); err != nil {
		return uiapp.SyncPairingOffer{}, err
	}
	defer a.release()
	tx, _, peer, err := a.peerFromCodeLocked(ctx, joinCode)
	if err != nil {
		return uiapp.SyncPairingOffer{}, err
	}
	bundle, err := tx.CreatePairingBundle(ctx, peer.D, ed25519.PublicKey(peer.E), peer.X, a.now())
	if err != nil {
		return uiapp.SyncPairingOffer{}, err
	}
	return uiapp.SyncPairingOffer{
		PeerDevice:            peer.D,
		PeerFingerprint:       bundle.Fingerprint,
		AuthorizerFingerprint: coresync.PairingFingerprint(tx.DevicePublicKey()),
		ShortCode:             bundle.ShortCode,
		Payload:               bundle.QRCode,
		ExpiresAt:             bundle.ExpiresAt,
	}, nil
}

func (a *desktopSyncActions) AcceptPairing(ctx context.Context, req uiapp.SyncAcceptRequest) error {
	if err := a.acquire(ctx); err != nil {
		return err
	}
	defer a.release()
	if a.pending == nil {
		if a.configured != nil {
			// The pairing ticket is single-use: a second attempt after a successful
			// join would only report "code already used".
			return uiapp.ErrSyncAlreadyConfigured
		}
		return uiapp.ErrSyncNotConfigured
	}
	t := *a.pending
	ticket, err := decodeSyncTicket(req.Payload)
	if err != nil {
		return err
	}
	if err := requireExistingDir(t.dir); err != nil {
		return err
	}
	tx, err := a.openLocked(ctx, t)
	if err != nil {
		return err
	}
	// Joining is done without the recovery code on purpose. AcceptPairingTicket
	// only persists the device's status after a successful recovery confirmation,
	// yet the device is already paired by then; a mistyped code would leave a
	// paired device the status card cannot see. Confirming separately keeps the
	// join and its persisted status consistent and lets the code be verified
	// later from the recovery card.
	if err := tx.AcceptPairingTicket(ctx, ticket, canonicalBase32(req.ShortCode), canonicalFingerprint(req.AuthorizerFingerprint), "", a.now()); err != nil {
		return err
	}
	a.configured, a.pending = &t, nil
	if code := canonicalBase32(req.RecoveryCode); code != "" {
		return confirmRecovery(tx, code)
	}
	return nil
}

func (a *desktopSyncActions) VerifyRecoveryCode(ctx context.Context, code string) error {
	if err := a.acquire(ctx); err != nil {
		return err
	}
	defer a.release()
	tx, _, err := a.configuredTxLocked(ctx)
	if err != nil {
		return err
	}
	if err := tx.RefreshRecoveryMaterial(ctx); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// ConfirmRecoveryCode stores the confirmation through the client's state
	// store, which is the file the status card reads; nothing else needs
	// refreshing.
	return confirmRecovery(tx, canonicalBase32(code))
}

// confirmRecovery checks code against the account's recovery record and, when it
// matches, confirms it (which also enables sync on this device).
//
// ConfirmRecoveryCode installs the account data key (ADK) stored in the recovery
// record as the client's current key. That record is written once, at set-up, and
// removing a device rotates the ADK without republishing it, so after a rotation
// the record still holds the OLD key. Left alone the client would keep encrypting
// with the old key under the new key's id: the device that was just removed could
// read everything written afterwards, while this device could not read its own
// uploads. RefreshADK reads the current key back from the key wrapped for this
// device and reinstalls it, which undoes that. The root cause — the core neither
// republishing the record on rotation nor refusing to downgrade the key — belongs
// to the backend; this keeps the host from tripping over it.
func confirmRecovery(tx *internalsync.DirTransport, code string) error {
	client := tx.Client()
	version, _ := coresync.ADKVersion(client.ADKKeyID())
	rotated := version > 1
	if err := client.ConfirmRecoveryCode(code); err != nil {
		return mapRecoveryError(err)
	}
	if err := client.RefreshADK(); err != nil && rotated {
		// The current key could not be restored: do not report success for a client
		// that now encrypts with a superseded key.
		return fmt.Errorf("sync: restore the account key after verifying the recovery code: %w", err)
	}
	return nil
}

func (a *desktopSyncActions) RegenerateRecoveryCode(context.Context) (string, error) {
	return "", uiapp.ErrSyncUnsupported
}

func (a *desktopSyncActions) Devices(ctx context.Context) ([]uiapp.SyncDevice, error) {
	if err := a.acquire(ctx); err != nil {
		return nil, err
	}
	defer a.release()
	tx, t, err := a.configuredTxLocked(ctx)
	if err != nil {
		return nil, err
	}
	ids, err := tx.Store().ListActiveDevices(t.account)
	if err != nil {
		return nil, err
	}
	out := make([]uiapp.SyncDevice, 0, len(ids))
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		d := uiapp.SyncDevice{ID: id, Self: id == t.device}
		if pub, err := tx.Store().DevicePublicKey(t.account, id); err == nil {
			d.Fingerprint = coresync.PairingFingerprint(pub)
		}
		out = append(out, d)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Self != out[j].Self {
			return out[i].Self
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

func (a *desktopSyncActions) RemoveDevice(ctx context.Context, deviceID string) error {
	if err := a.acquire(ctx); err != nil {
		return err
	}
	defer a.release()
	tx, t, err := a.configuredTxLocked(ctx)
	if err != nil {
		return err
	}
	deviceID = strings.TrimSpace(deviceID)
	if deviceID == "" {
		return fmt.Errorf("%w: device id is required", coresync.ErrStoreInvalidArgument)
	}
	if deviceID == t.device {
		return fmt.Errorf("%w: a device cannot revoke itself", coresync.ErrStoreInvalidArgument)
	}
	return tx.RemoveDevice(ctx, deviceID)
}

func (a *desktopSyncActions) SyncNow(ctx context.Context) (uiapp.SyncRunSummary, error) {
	if err := a.acquire(ctx); err != nil {
		return uiapp.SyncRunSummary{}, err
	}
	defer a.release()
	tx, _, err := a.configuredTxLocked(ctx)
	if err != nil {
		return uiapp.SyncRunSummary{}, err
	}
	report, err := tx.SyncOnce(ctx)
	if err != nil {
		return uiapp.SyncRunSummary{}, err
	}
	return uiapp.SyncRunSummary{
		At:          a.now(),
		Pulled:      report.PulledCount,
		Ingested:    report.IngestedEnvelopes + report.IngestedTombstones,
		Conflicts:   report.ConflictCount,
		Diagnostics: len(report.Diagnostics),
	}, nil
}

func (a *desktopSyncActions) Conflicts(ctx context.Context) ([]uiapp.SyncConflict, error) {
	if err := a.acquire(ctx); err != nil {
		return nil, err
	}
	defer a.release()
	tx, _, err := a.configuredTxLocked(ctx)
	if err != nil {
		return nil, err
	}
	entries := tx.Client().Conflicts()
	out := make([]uiapp.SyncConflict, 0, len(entries))
	for _, e := range entries {
		c := uiapp.SyncConflict{
			ObjectID:      e.ObjectID,
			ConflictID:    e.ConflictID,
			LocalVersion:  e.LocalVersion,
			RemoteVersion: e.RemoteVersion,
			LocalPayload:  e.LocalPayload,
			RemotePayload: e.RemotePayload,
		}
		if local, ok := tx.Client().LocalObject(e.ObjectID); ok {
			c.Class = local.Class
		}
		out = append(out, c)
	}
	return out, nil
}

// ResolveConflict resolves the conflict the UI identified by conflictID, which is
// the conflict's ConflictID or, when it has none, its ObjectID.
//
// DirTransport.ResolveConflict wants the ObjectID: after the core has resolved it,
// it looks the winning envelope up by that id to publish it to the shared folder.
// Handing it a ConflictID makes the core resolve the conflict and drop it, then
// fail the lookup — so a "keep this device's version" never reaches the other
// devices and the conflict is gone from the list. The id is therefore translated
// here, from the conflict list the same transport reports.
func (a *desktopSyncActions) ResolveConflict(ctx context.Context, conflictID string, keepLocal bool) error {
	if err := a.acquire(ctx); err != nil {
		return err
	}
	defer a.release()
	tx, _, err := a.configuredTxLocked(ctx)
	if err != nil {
		return err
	}
	objectID := ""
	for _, e := range tx.Client().Conflicts() {
		if e.ConflictID == conflictID || e.ObjectID == conflictID {
			objectID = e.ObjectID
			break
		}
	}
	if objectID == "" {
		return coresync.ErrConflictNotFound
	}
	return tx.ResolveConflict(ctx, objectID, keepLocal)
}

// ---------------------------------------------------------------------------
// Input handling
// ---------------------------------------------------------------------------

// normalizeTarget validates what the wizard collected and expands "~". The name
// rule matches internal/sync's safePathSegment, which the backend applies to
// device ids.
func (a *desktopSyncActions) normalizeTarget(req uiapp.SyncSetupRequest) (syncTarget, error) {
	dir, err := a.resolveDir(req.SyncDir)
	if err != nil {
		return syncTarget{}, err
	}
	account, device := strings.TrimSpace(req.Account), strings.TrimSpace(req.Device)
	if !validSyncName(account) {
		return syncTarget{}, fmt.Errorf("%w: account name", coresync.ErrStoreInvalidArgument)
	}
	if !validSyncName(device) {
		return syncTarget{}, fmt.Errorf("%w: device name", coresync.ErrStoreInvalidArgument)
	}
	if overlapsPrivateData(dir, a.privateDir) {
		return syncTarget{}, syncDirError("overlaps the app's private data")
	}
	return syncTarget{dir: dir, account: account, device: device}, nil
}

// resolveDir accepts an absolute path or one starting with "~".
func (a *desktopSyncActions) resolveDir(raw string) (string, error) {
	p := strings.TrimSpace(raw)
	if p == "" {
		return "", syncDirError("no folder chosen")
	}
	if strings.ContainsAny(p, "\x00\r\n") {
		return "", syncDirError("invalid characters")
	}
	if p == "~" || strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`) {
		home, err := a.homeDir()
		if err != nil || strings.TrimSpace(home) == "" {
			return "", syncDirError("home folder unknown")
		}
		p = filepath.Join(home, strings.TrimLeft(p[1:], `/\`))
	}
	if !filepath.IsAbs(p) {
		return "", syncDirError("not an absolute path")
	}
	return filepath.Clean(p), nil
}

// overlapsPrivateData reports whether syncDir would contain, or sit inside, the
// private SQLite stores. Live database files must never reach the shared folder.
func overlapsPrivateData(syncDir, privateDir string) bool {
	if strings.TrimSpace(privateDir) == "" {
		return false
	}
	within := func(child, parent string) bool {
		rel, err := filepath.Rel(parent, child)
		return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
	}
	// Compare where the paths really point, not how they were typed: through a
	// symlink, or in a different letter case on a case-insensitive volume, the same
	// folder would otherwise look unrelated and the live database files could end up
	// in the shared folder.
	shared, private := canonicalSyncPath(syncDir), canonicalSyncPath(privateDir)
	return within(private, shared) || within(shared, filepath.Join(private, "sync"))
}

// canonicalSyncPath resolves symlinks in the longest part of p that exists (the
// rest is a folder yet to be created) and, on platforms whose default file systems
// ignore case, lower-cases the result. A case-sensitive volume can therefore be
// refused where it need not be — a harmless over-refusal.
func canonicalSyncPath(p string) string {
	p = filepath.Clean(p)
	existing, rest := p, ""
	for {
		if resolved, err := filepath.EvalSymlinks(existing); err == nil {
			p = filepath.Join(resolved, rest)
			break
		}
		parent := filepath.Dir(existing)
		if parent == existing {
			break
		}
		rest = filepath.Join(filepath.Base(existing), rest)
		existing = parent
	}
	if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
		p = strings.ToLower(p)
	}
	return p
}

func syncDirError(reason string) error {
	return fmt.Errorf("%w: %s", uiapp.ErrSyncDirInvalid, reason)
}

// dirReason names why a folder check failed without echoing the path.
func dirReason(err error) string {
	switch {
	case errors.Is(err, fs.ErrPermission):
		return "permission denied"
	case errors.Is(err, fs.ErrNotExist):
		return "folder not found"
	}
	return "folder is not usable"
}

// requireExistingDir checks that dir is a real directory (not a symlink or a
// file) without creating it.
func requireExistingDir(dir string) error {
	info, err := os.Lstat(dir)
	if err != nil {
		return syncDirError(dirReason(err))
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return syncDirError("not a real folder")
	}
	return nil
}

// probeWritable proves dir accepts new files by creating and removing one. A
// dot-prefixed name keeps a leftover from being mistaken for sync data.
func probeWritable(dir string) error {
	f, err := os.CreateTemp(dir, ".clavis-write-probe-*")
	if err != nil {
		return syncDirError(dirReason(err))
	}
	name := f.Name()
	closeErr := f.Close()
	removeErr := os.Remove(name)
	if closeErr != nil || removeErr != nil {
		return syncDirError("folder is not usable")
	}
	return nil
}

func validSyncName(s string) bool {
	if s == "" || len(s) > syncNameMaxLen || strings.HasPrefix(s, ".") || strings.Contains(s, "..") {
		return false
	}
	for _, r := range s {
		ok := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') ||
			r == '.' || r == '_' || r == '-' || r == '@'
		if !ok {
			return false
		}
	}
	return true
}

// canonicalBase32 undoes the formatting people add to codes (case, spaces,
// hyphens) so it compares equal to the backend's upper-case form.
func canonicalBase32(s string) string {
	var b strings.Builder
	for _, r := range strings.ToUpper(s) {
		switch r {
		case ' ', '\t', '\r', '\n', '-', '_':
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// canonicalFingerprint is the lower-case, separator-free form PairingFingerprint
// produces.
func canonicalFingerprint(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		switch r {
		case ' ', '\t', '\r', '\n', ':', '-', '_':
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// mapRecoveryError turns the backend's plain "recovery code does not match"
// error into the sentinel uiapp renders. Other errors pass through unchanged.
func mapRecoveryError(err error) error {
	if err != nil && strings.Contains(strings.ToLower(err.Error()), "recovery code does not match") {
		return uiapp.ErrSyncRecoveryMismatch
	}
	return err
}

// ---------------------------------------------------------------------------
// Join code and pairing payload
// ---------------------------------------------------------------------------

// syncJoinCodePayload is the content of a join code: who is asking to join and
// the two public keys the authorizing device needs. The code carries no secret.
type syncJoinCodePayload struct {
	V int    `json:"v"`
	A string `json:"a"`
	D string `json:"d"`
	E []byte `json:"e"`
	X []byte `json:"x"`
	S []byte `json:"s"`
}

// syncJoinCodeDomain separates join-code signatures from every other use of
// device Ed25519 keys (pairing tickets, envelopes, tombstones).
const syncJoinCodeDomain = "clavis.sync.join-code.v2\x00"

// signedBytes is what S signs: the domain, then every other field, each prefixed
// with its length so no two different payloads share an encoding.
//
// It exists because the fingerprint people compare is derived from E alone, yet
// the authorizing device wraps the account data key to X. Without S, anyone able
// to edit the join code in transit could swap X for their own key and still show
// the genuine fingerprint on both screens, then read the wrapped key out of the
// pairing ticket. S proves X came from the holder of E's private key.
func (p syncJoinCodePayload) signedBytes() []byte {
	out := []byte(syncJoinCodeDomain)
	field := func(b []byte) {
		out = append(out, byte(len(b)>>24), byte(len(b)>>16), byte(len(b)>>8), byte(len(b)))
		out = append(out, b...)
	}
	field([]byte{byte(p.V)})
	field([]byte(p.A))
	field([]byte(p.D))
	field(p.E)
	field(p.X)
	return out
}

func syncJoinCodeError(reason string) error {
	return fmt.Errorf("%w: %s", uiapp.ErrSyncJoinCodeInvalid, reason)
}

// encodeSyncJoinCode builds a signed join code. priv is the device's Ed25519
// private key: its public half is the E field and signs the rest.
func encodeSyncJoinCode(account, device string, priv ed25519.PrivateKey, xPub []byte) (string, error) {
	if len(priv) != ed25519.PrivateKeySize {
		return "", errors.New("sync: device signing key is unavailable")
	}
	pub, ok := priv.Public().(ed25519.PublicKey)
	if !ok {
		return "", errors.New("sync: device signing key is unavailable")
	}
	p := syncJoinCodePayload{V: syncJoinCodeVersion, A: account, D: device, E: pub, X: xPub}
	p.S = ed25519.Sign(priv, p.signedBytes())
	raw, err := json.Marshal(p)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

// decodeSyncJoinCode parses a join code strictly: bounded size, known version,
// exact key lengths, valid names, a valid signature over all of it, nothing
// after the JSON value.
func decodeSyncJoinCode(code string) (syncJoinCodePayload, error) {
	compact := strings.Join(strings.Fields(code), "")
	compact = strings.TrimRight(compact, "=")
	if compact == "" {
		return syncJoinCodePayload{}, syncJoinCodeError("empty")
	}
	if len(compact) > syncJoinCodeMaxBytes {
		return syncJoinCodePayload{}, syncJoinCodeError("too long")
	}
	raw, err := base64.RawURLEncoding.DecodeString(compact)
	if err != nil {
		return syncJoinCodePayload{}, syncJoinCodeError("not base64")
	}
	var p syncJoinCodePayload
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		return syncJoinCodePayload{}, syncJoinCodeError("not a join code")
	}
	var extra json.RawMessage
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return syncJoinCodePayload{}, syncJoinCodeError("trailing data")
	}
	switch {
	case p.V != syncJoinCodeVersion:
		return syncJoinCodePayload{}, syncJoinCodeError("unsupported version")
	case len(p.E) != ed25519.PublicKeySize || len(p.X) != 32:
		return syncJoinCodePayload{}, syncJoinCodeError("bad key length")
	case !validSyncName(p.A) || !validSyncName(p.D):
		return syncJoinCodePayload{}, syncJoinCodeError("bad name")
	case len(p.S) != ed25519.SignatureSize || !ed25519.Verify(ed25519.PublicKey(p.E), p.signedBytes(), p.S):
		return syncJoinCodePayload{}, syncJoinCodeError("bad signature")
	}
	return p, nil
}

// decodeSyncTicket parses the pairing payload (a signed PairingTicket as JSON).
// The signature itself is verified by the backend.
func decodeSyncTicket(payload string) (coresync.PairingTicket, error) {
	p := strings.TrimSpace(payload)
	if p == "" || len(p) > syncPayloadMaxBytes {
		return coresync.PairingTicket{}, uiapp.ErrSyncPayloadInvalid
	}
	var ticket coresync.PairingTicket
	dec := json.NewDecoder(strings.NewReader(p))
	if err := dec.Decode(&ticket); err != nil {
		return coresync.PairingTicket{}, uiapp.ErrSyncPayloadInvalid
	}
	var extra json.RawMessage
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return coresync.PairingTicket{}, uiapp.ErrSyncPayloadInvalid
	}
	return ticket, nil
}
