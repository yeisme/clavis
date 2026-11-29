package main

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yeisme/clavis/internal/secrets"
	internalsync "github.com/yeisme/clavis/internal/sync"
	coresync "github.com/yeisme/clavis/pkg/core/sync"
	"github.com/yeisme/clavis/uiapp"
)

// These tests drive the desktop SyncActions adapter against REAL DirTransports:
// two devices with their own private directories and keystores that share one
// folder, exactly as two Macs share an iCloud Drive folder.

var (
	syncRecoveryCodeRE = regexp.MustCompile(`^[A-Z2-7]{32}$`)
	syncShortCodeRE    = regexp.MustCompile(`^[A-Z2-7]{8}$`)
	syncFingerprintRE  = regexp.MustCompile(`^[0-9a-f]{16}$`)
)

// memSyncSecrets is a map-backed coresync.SecretStore (the store contract wants
// coresync.ErrSecretNotFound for a missing key).
type memSyncSecrets struct {
	mu sync.Mutex
	m  map[string]string
}

func newMemSyncSecrets() *memSyncSecrets { return &memSyncSecrets{m: map[string]string{}} }

func (s *memSyncSecrets) ReadKey(k string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.m[k]
	if !ok {
		return "", coresync.ErrSecretNotFound
	}
	return v, nil
}

func (s *memSyncSecrets) SaveKey(k, v string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.m[k] = v
	return nil
}

func (s *memSyncSecrets) DeleteKey(k string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.m[k]; !ok {
		return coresync.ErrSecretNotFound
	}
	delete(s.m, k)
	return nil
}

// syncTestClock is an injectable clock safe for the race detector.
type syncTestClock struct {
	mu sync.Mutex
	t  time.Time
}

// newSyncTestClock starts at the real current time. It must not be a fixed date:
// the backend verifies pairing tickets against the real wall clock as well as the
// injected one, so a ticket issued at a hard-coded "now" expires for good once real
// time passes that moment, and every pairing test would fail from then on.
func newSyncTestClock() *syncTestClock {
	return &syncTestClock{t: time.Now().UTC().Truncate(time.Second)}
}

func (c *syncTestClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *syncTestClock) Set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = t
}

// syncTestDevice is one simulated machine: an adapter plus its private folder.
type syncTestDevice struct {
	name    string
	private string
	store   coresync.SecretStore
	clock   *syncTestClock
	actions *desktopSyncActions
}

func skipSyncActionsOnWindows(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the sync store's directory checks are POSIX-only")
	}
}

// syncTestBase returns a 0700 directory under the home directory. The sync
// store refuses private directories below any group/world-writable ancestor
// (and /tmp is one on Linux), the same constraint internal/sync's TestMain works
// around.
func syncTestBase(t *testing.T) string {
	t.Helper()
	skipSyncActionsOnWindows(t)
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		t.Skipf("no home directory for the private test base: %v", err)
	}
	base, err := os.MkdirTemp(home, ".clavis-sync-actions-")
	if err != nil {
		t.Skipf("cannot create a private test base: %v", err)
	}
	if err := os.Chmod(base, 0o700); err != nil {
		t.Fatalf("chmod test base: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	return base
}

func newSyncTestDevice(t *testing.T, base, name string, store coresync.SecretStore) *syncTestDevice {
	t.Helper()
	d := &syncTestDevice{
		name:    name,
		private: filepath.Join(base, "private-"+name),
		store:   store,
		clock:   newSyncTestClock(),
	}
	d.actions = newDesktopSyncActions(d.private, store, "", d.clock.Now)
	d.actions.homeDir = func() (string, error) { return base, nil }
	d.actions.hostname = func() (string, error) { return "Test Host " + name + ".local", nil }
	t.Cleanup(func() { _ = d.actions.Close() })
	return d
}

// tx returns the device's open transport so a test can stage the data a real
// feature would upload.
func (d *syncTestDevice) tx(t *testing.T) *internalsync.DirTransport {
	t.Helper()
	if err := d.actions.acquire(context.Background()); err != nil {
		t.Fatalf("%s: acquire: %v", d.name, err)
	}
	defer d.actions.release()
	if d.actions.tx == nil {
		t.Fatalf("%s has no open transport", d.name)
	}
	return d.actions.tx
}

func wrongCode(code string) string {
	if strings.HasPrefix(code, "A") {
		return "B" + code[1:]
	}
	return "A" + code[1:]
}

func groupedLowerRecoveryCode(code string) string {
	var parts []string
	for i := 0; i < len(code); i += 4 {
		parts = append(parts, strings.ToLower(code[i:min(i+4, len(code))]))
	}
	return strings.Join(parts, "-")
}

// assertNoSecretOnDisk fails when secret appears in any regular file below roots.
func assertNoSecretOnDisk(t *testing.T, secret string, roots ...string) {
	t.Helper()
	if secret == "" {
		t.Fatal("assertNoSecretOnDisk needs a secret to look for")
	}
	for _, root := range roots {
		_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !d.Type().IsRegular() {
				return nil
			}
			raw, readErr := os.ReadFile(path)
			if readErr == nil && bytes.Contains(raw, []byte(secret)) {
				t.Errorf("recovery code found on disk in %s", filepath.Base(path))
			}
			return nil
		})
	}
}

// setUpTwoDevices bootstraps A and prepares B up to (not including) pairing.
func setUpTwoDevices(t *testing.T) (a, b *syncTestDevice, shared, recoveryCode string, join uiapp.SyncJoinRequest) {
	t.Helper()
	ctx := context.Background()
	base := syncTestBase(t)
	shared = filepath.Join(base, "shared")
	if err := os.Mkdir(shared, 0o700); err != nil {
		t.Fatal(err)
	}
	a = newSyncTestDevice(t, base, "a", newMemSyncSecrets())
	b = newSyncTestDevice(t, base, "b", newMemSyncSecrets())
	code, err := a.actions.Bootstrap(ctx, uiapp.SyncSetupRequest{SyncDir: shared, Account: "acct", Device: "dev-a"})
	if err != nil {
		t.Fatalf("A.Bootstrap: %v", err)
	}
	join, err = b.actions.LocalJoinRequest(ctx, uiapp.SyncSetupRequest{SyncDir: shared, Account: "acct", Device: "dev-b"})
	if err != nil {
		t.Fatalf("B.LocalJoinRequest: %v", err)
	}
	return a, b, shared, code, join
}

func TestDesktopSyncActionsTwoDeviceLifecycle(t *testing.T) {
	ctx := context.Background()
	base := syncTestBase(t)
	shared := filepath.Join(base, "shared")
	if err := os.Mkdir(shared, 0o700); err != nil {
		t.Fatal(err)
	}
	a := newSyncTestDevice(t, base, "a", newMemSyncSecrets())
	b := newSyncTestDevice(t, base, "b", newMemSyncSecrets())

	// The desktop opens its own read-only status handle on the same state file
	// before any adapter call; the adapter's transport must coexist with it.
	statusStore, err := internalsync.OpenSQLiteStateStore(ctx, filepath.Join(a.private, syncStateFile))
	if err != nil {
		t.Fatalf("open status state store: %v", err)
	}
	t.Cleanup(func() { _ = statusStore.Close() })
	readStatus := internalsync.NewDirStatusReader(statusStore, "")
	if snap, _, err := readStatus(ctx); err != nil || snap.LoggedIn {
		t.Fatalf("status before setup = %+v, %v; want not configured", snap, err)
	}

	// 1. A creates the account and receives the one-time recovery code.
	reqA := uiapp.SyncSetupRequest{SyncDir: shared, Account: "acct", Device: "dev-a"}
	code, err := a.actions.Bootstrap(ctx, reqA)
	if err != nil {
		t.Fatalf("A.Bootstrap: %v", err)
	}
	if !syncRecoveryCodeRE.MatchString(code) {
		t.Fatalf("recovery code has unexpected shape (len %d)", len(code))
	}
	if _, err := a.actions.Bootstrap(ctx, reqA); !errors.Is(err, uiapp.ErrSyncAlreadyConfigured) {
		t.Fatalf("second Bootstrap err = %v, want %v", err, uiapp.ErrSyncAlreadyConfigured)
	}
	snap, _, err := readStatus(ctx)
	if err != nil || !snap.LoggedIn || !snap.RecoveryReady || snap.Devices != 1 || snap.SyncDir != shared {
		t.Fatalf("status after Bootstrap = %+v, %v; want configured, recovery ready, 1 device in the shared dir", snap, err)
	}
	devices, err := a.actions.Devices(ctx)
	if err != nil || len(devices) != 1 || !devices[0].Self || devices[0].ID != "dev-a" || !syncFingerprintRE.MatchString(devices[0].Fingerprint) {
		t.Fatalf("A.Devices after Bootstrap = %+v, %v", devices, err)
	}
	fingerprintA := devices[0].Fingerprint

	// 2. B prepares to join. Producing the join code must not create databases or
	// touch the shared folder: the device has not joined anything yet.
	reqB := uiapp.SyncSetupRequest{SyncDir: shared, Account: "acct", Device: "dev-b"}
	join, err := b.actions.LocalJoinRequest(ctx, reqB)
	if err != nil {
		t.Fatalf("B.LocalJoinRequest: %v", err)
	}
	if !syncFingerprintRE.MatchString(join.Fingerprint) || join.Account != "acct" || join.Device != "dev-b" || join.Code == "" {
		t.Fatalf("join request = %+v", join)
	}
	for _, p := range []string{filepath.Join(b.private, syncStateFile), filepath.Join(b.private, "sync", "coordinator.db"), filepath.Join(shared, "control", "devices", "dev-b.pub.json")} {
		if _, err := os.Stat(p); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("LocalJoinRequest left %s behind (stat err %v)", filepath.Base(p), err)
		}
	}
	if _, err := b.actions.Devices(ctx); !errors.Is(err, uiapp.ErrSyncNotConfigured) {
		t.Fatalf("B.Devices before joining err = %v, want ErrSyncNotConfigured", err)
	}

	// 3. A reviews B's join code: the fingerprint it shows must be B's own.
	peer, err := a.actions.InspectJoinCode(ctx, join.Code)
	if err != nil {
		t.Fatalf("A.InspectJoinCode: %v", err)
	}
	if peer.Fingerprint != join.Fingerprint || peer.Device != "dev-b" || peer.Account != "acct" {
		t.Fatalf("peer = %+v, want B's own fingerprint %s", peer, join.Fingerprint)
	}
	// Pasting through a chat app may wrap the code over several lines.
	wrapped := join.Code[:20] + "\n  " + join.Code[20:] + "\n"
	if peer2, err := a.actions.InspectJoinCode(ctx, wrapped); err != nil || peer2 != peer {
		t.Fatalf("InspectJoinCode(wrapped) = %+v, %v", peer2, err)
	}
	_, edOther, _ := ed25519.GenerateKey(rand.Reader)
	xOther := make([]byte, 32)
	_, _ = rand.Read(xOther)
	for name, tc := range map[string]struct {
		code string
		want error
	}{
		"empty":            {"", uiapp.ErrSyncJoinCodeInvalid},
		"not base64":       {"!!not base64!!", uiapp.ErrSyncJoinCodeInvalid},
		"truncated":        {join.Code[:len(join.Code)/2], uiapp.ErrSyncJoinCodeInvalid},
		"oversized":        {strings.Repeat("A", syncJoinCodeMaxBytes+1), uiapp.ErrSyncJoinCodeInvalid},
		"other account":    {mustJoinCode(t, "other-acct", "dev-x", edOther, xOther), uiapp.ErrSyncAccountMismatch},
		"this device name": {mustJoinCode(t, "acct", "dev-a", edOther, xOther), uiapp.ErrSyncJoinCodeInvalid},
	} {
		if _, err := a.actions.InspectJoinCode(ctx, tc.code); !errors.Is(err, tc.want) {
			t.Errorf("InspectJoinCode(%s) err = %v, want %v", name, err, tc.want)
		}
	}

	// 4. A authorizes B.
	offer, err := a.actions.CreatePairing(ctx, join.Code)
	if err != nil {
		t.Fatalf("A.CreatePairing: %v", err)
	}
	if offer.PeerDevice != "dev-b" || offer.PeerFingerprint != join.Fingerprint || offer.AuthorizerFingerprint != fingerprintA ||
		!syncShortCodeRE.MatchString(offer.ShortCode) || !offer.ExpiresAt.Equal(a.clock.Now().Add(coresync.PairingCodeTTL)) ||
		!strings.Contains(offer.Payload, offer.ShortCode) {
		t.Fatalf("offer = %+v", offer)
	}

	// 5. Every wrong input fails with its own error and leaves B untouched, so
	// the same offer can still be used afterwards.
	b.clock.Set(a.clock.Now().Add(time.Second))
	accept := uiapp.SyncAcceptRequest{Payload: offer.Payload, ShortCode: offer.ShortCode, AuthorizerFingerprint: fingerprintA}
	for name, tc := range map[string]struct {
		mutate func(*uiapp.SyncAcceptRequest)
		clock  time.Time
		want   error
	}{
		"wrong short code":  {mutate: func(r *uiapp.SyncAcceptRequest) { r.ShortCode = wrongCode(offer.ShortCode) }, want: coresync.ErrPairingFingerprint},
		"wrong fingerprint": {mutate: func(r *uiapp.SyncAcceptRequest) { r.AuthorizerFingerprint = join.Fingerprint }, want: coresync.ErrPairingFingerprint},
		"garbage payload":   {mutate: func(r *uiapp.SyncAcceptRequest) { r.Payload = "not json" }, want: uiapp.ErrSyncPayloadInvalid},
		"empty payload":     {mutate: func(r *uiapp.SyncAcceptRequest) { r.Payload = "  " }, want: uiapp.ErrSyncPayloadInvalid},
		"expired offer":     {mutate: func(*uiapp.SyncAcceptRequest) {}, clock: offer.ExpiresAt.Add(time.Second), want: coresync.ErrPairingCodeExpired},
	} {
		req := accept
		tc.mutate(&req)
		if !tc.clock.IsZero() {
			b.clock.Set(tc.clock)
		}
		if err := b.actions.AcceptPairing(ctx, req); !errors.Is(err, tc.want) {
			t.Errorf("AcceptPairing(%s) err = %v, want %v", name, err, tc.want)
		}
		b.clock.Set(a.clock.Now().Add(time.Second))
		if _, err := b.actions.Devices(ctx); !errors.Is(err, uiapp.ErrSyncNotConfigured) {
			t.Fatalf("a failed AcceptPairing(%s) left B configured (Devices err %v)", name, err)
		}
	}

	// 6. B joins, typing the codes the way people do: lower case, grouped.
	accept.ShortCode = strings.ToLower(offer.ShortCode[:4] + "-" + offer.ShortCode[4:])
	accept.AuthorizerFingerprint = strings.ToUpper(fingerprintA[:8] + " " + fingerprintA[8:])
	accept.RecoveryCode = groupedLowerRecoveryCode(code)
	if err := b.actions.AcceptPairing(ctx, accept); err != nil {
		t.Fatalf("B.AcceptPairing: %v", err)
	}
	if err := b.actions.AcceptPairing(ctx, accept); !errors.Is(err, uiapp.ErrSyncAlreadyConfigured) {
		t.Fatalf("second AcceptPairing err = %v, want %v", err, uiapp.ErrSyncAlreadyConfigured)
	}
	// Re-verifying an already confirmed code is harmless; a wrong one is refused
	// without echoing either code.
	if err := b.actions.VerifyRecoveryCode(ctx, code); err != nil {
		t.Fatalf("B.VerifyRecoveryCode(right) = %v", err)
	}
	err = b.actions.VerifyRecoveryCode(ctx, wrongCode(code))
	if !errors.Is(err, uiapp.ErrSyncRecoveryMismatch) || strings.Contains(err.Error(), code) || strings.Contains(err.Error(), wrongCode(code)) {
		t.Fatalf("B.VerifyRecoveryCode(wrong) err = %v, want a bare ErrSyncRecoveryMismatch", err)
	}

	// 7. Both devices see each other, and each sees itself exactly once.
	for _, d := range []*syncTestDevice{a, b} {
		if _, err := d.actions.SyncNow(ctx); err != nil {
			t.Fatalf("%s.SyncNow after pairing: %v", d.name, err)
		}
	}
	for _, tc := range []struct {
		d        *syncTestDevice
		self     string
		fpOfSelf string
	}{{a, "dev-a", fingerprintA}, {b, "dev-b", join.Fingerprint}} {
		devs, err := tc.d.actions.Devices(ctx)
		if err != nil || len(devs) != 2 || !devs[0].Self || devs[0].ID != tc.self || devs[1].Self {
			t.Fatalf("%s.Devices = %+v, %v; want self first and one peer", tc.d.name, devs, err)
		}
		if devs[0].Fingerprint != tc.fpOfSelf {
			t.Fatalf("%s sees its own fingerprint as %s, want %s", tc.d.name, devs[0].Fingerprint, tc.fpOfSelf)
		}
	}
	devsA, _ := a.actions.Devices(ctx)
	devsB, _ := b.actions.Devices(ctx)
	if devsA[1].ID != "dev-b" || devsA[1].Fingerprint != join.Fingerprint || devsB[1].ID != "dev-a" || devsB[1].Fingerprint != fingerprintA {
		t.Fatalf("peer fingerprints disagree: A sees %+v, B sees %+v", devsA[1], devsB[1])
	}
	if snap, _, err := readStatus(ctx); err != nil || snap.Devices != 2 || !snap.RecoveryReady {
		t.Fatalf("status after pairing = %+v, %v; want 2 devices", snap, err)
	}

	// 8. Real conflicts, resolved both ways.
	txA, txB := a.tx(t), b.tx(t)
	mustUpload := func(tx *internalsync.DirTransport, class coresync.DataClass, obj string, version uint64, payload string) {
		t.Helper()
		if err := tx.Upload(ctx, class, obj, version, []byte(payload)); err != nil {
			t.Fatalf("upload %s v%d: %v", obj, version, err)
		}
	}
	syncBoth := func() (sa, sb uiapp.SyncRunSummary) {
		t.Helper()
		var err error
		if sa, err = a.actions.SyncNow(ctx); err != nil {
			t.Fatalf("A.SyncNow: %v", err)
		}
		if sb, err = b.actions.SyncNow(ctx); err != nil {
			t.Fatalf("B.SyncNow: %v", err)
		}
		return sa, sb
	}
	makeConflict := func(class coresync.DataClass, obj, localPayload, remotePayload string) {
		t.Helper()
		mustUpload(txA, class, obj, 1, "v1")
		if _, sb := syncBoth(); sb.Conflicts != 0 {
			t.Fatalf("unexpected conflict while fast-forwarding %s", obj)
		}
		mustUpload(txB, class, obj, 2, "v2-from-b")
		if sa, err := a.actions.SyncNow(ctx); err != nil || sa.Conflicts != 0 || sa.Pulled != 1 {
			t.Fatalf("A fast-forward of %s = %+v, %v", obj, sa, err)
		}
		if err := txA.StageLocalEdit(class, obj, []byte(localPayload)); err != nil {
			t.Fatalf("stage local edit: %v", err)
		}
		mustUpload(txB, class, obj, 3, remotePayload)
		if sa, err := a.actions.SyncNow(ctx); err != nil || sa.Conflicts != 1 {
			t.Fatalf("A sync of %s = %+v, %v; want exactly one conflict", obj, sa, err)
		}
	}

	if conflicts, err := a.actions.Conflicts(ctx); err != nil || len(conflicts) != 0 {
		t.Fatalf("conflicts before any edit = %+v, %v", conflicts, err)
	}
	makeConflict(coresync.LearningData, "user-lexicon", "local-lexicon", "remote-lexicon")
	conflicts, err := a.actions.Conflicts(ctx)
	if err != nil || len(conflicts) != 1 {
		t.Fatalf("A.Conflicts = %+v, %v", conflicts, err)
	}
	c := conflicts[0]
	if c.ObjectID != "user-lexicon" || c.ConflictID == "" || c.Class != coresync.LearningData ||
		string(c.LocalPayload) != "local-lexicon" || string(c.RemotePayload) != "remote-lexicon" || c.RemoteVersion != 3 || c.LocalVersion == 0 {
		t.Fatalf("conflict = %+v", c)
	}
	if err := a.actions.ResolveConflict(ctx, "no-such-object", true); !errors.Is(err, coresync.ErrConflictNotFound) {
		t.Fatalf("ResolveConflict(unknown) err = %v, want %v", err, coresync.ErrConflictNotFound)
	}
	// Keep this device's version: it wins everywhere.
	if err := a.actions.ResolveConflict(ctx, "user-lexicon", true); err != nil {
		t.Fatalf("ResolveConflict(keep local): %v", err)
	}
	if left, _ := a.actions.Conflicts(ctx); len(left) != 0 {
		t.Fatalf("conflicts left after resolving: %+v", left)
	}
	if _, err := b.actions.SyncNow(ctx); err != nil {
		t.Fatalf("B.SyncNow after resolution: %v", err)
	}
	if got, ok := txB.Client().LocalObject("user-lexicon"); !ok || string(got.Payload) != "local-lexicon" {
		t.Fatalf("B did not adopt A's resolved version: %+v ok=%v", got, ok)
	}
	// Adopt the other device's version.
	makeConflict(coresync.InputMethod, "ime-prefs", "local-ime", "remote-ime")
	if err := a.actions.ResolveConflict(ctx, "ime-prefs", false); err != nil {
		t.Fatalf("ResolveConflict(adopt remote): %v", err)
	}
	if got, ok := txA.Client().LocalObject("ime-prefs"); !ok || string(got.Payload) != "remote-ime" || got.Dirty {
		t.Fatalf("A did not adopt the remote version cleanly: %+v ok=%v", got, ok)
	}
	if left, _ := a.actions.Conflicts(ctx); len(left) != 0 {
		t.Fatalf("conflicts left after adopting remote: %+v", left)
	}

	// 9. Revoking B: a device cannot revoke itself, and B is locked out after.
	if err := a.actions.RemoveDevice(ctx, "dev-a"); !errors.Is(err, coresync.ErrStoreInvalidArgument) {
		t.Fatalf("RemoveDevice(self) err = %v, want %v", err, coresync.ErrStoreInvalidArgument)
	}
	if err := a.actions.RemoveDevice(ctx, "dev-b"); err != nil {
		t.Fatalf("RemoveDevice(dev-b): %v", err)
	}
	if devs, err := a.actions.Devices(ctx); err != nil || len(devs) != 1 || devs[0].ID != "dev-a" {
		t.Fatalf("A.Devices after revoking B = %+v, %v", devs, err)
	}
	if _, err := b.actions.SyncNow(ctx); !errors.Is(err, coresync.ErrStoreDeviceRevoked) && !errors.Is(err, coresync.ErrStoreDeviceMissing) {
		t.Fatalf("revoked B.SyncNow err = %v, want revoked or missing", err)
	}

	// The recovery code is shown once and must never be written anywhere.
	assertNoSecretOnDisk(t, code, a.private, b.private, shared)
}

func rawURLBase64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return raw
}

func mustJoinCode(t *testing.T, account, device string, priv ed25519.PrivateKey, x []byte) string {
	t.Helper()
	code, err := encodeSyncJoinCode(account, device, priv, x)
	if err != nil {
		t.Fatalf("encodeSyncJoinCode: %v", err)
	}
	return code
}

func TestDesktopSyncActionsMistypedRecoveryCodeOnJoinKeepsDeviceConsistent(t *testing.T) {
	ctx := context.Background()
	a, b, _, code, join := setUpTwoDevices(t)
	offer, err := a.actions.CreatePairing(ctx, join.Code)
	if err != nil {
		t.Fatalf("A.CreatePairing: %v", err)
	}
	b.clock.Set(a.clock.Now().Add(time.Second))
	typed := wrongCode(code)
	err = b.actions.AcceptPairing(ctx, uiapp.SyncAcceptRequest{
		Payload: offer.Payload, ShortCode: offer.ShortCode, AuthorizerFingerprint: offer.AuthorizerFingerprint, RecoveryCode: typed,
	})
	if !errors.Is(err, uiapp.ErrSyncRecoveryMismatch) || strings.Contains(err.Error(), code) || strings.Contains(err.Error(), typed) {
		t.Fatalf("AcceptPairing(wrong recovery) err = %v, want a bare ErrSyncRecoveryMismatch", err)
	}

	// The pairing ticket is single-use, so the device did join; the adapter must
	// leave it joined, visible to the status card, with the recovery code
	// pending, rather than half-joined and invisible.
	if _, ready, meta, exists, err := internalsync.InspectStateFileReadOnly(ctx, filepath.Join(b.private, syncStateFile)); err != nil ||
		!exists || meta.AccountID != "acct" || meta.DeviceID != "dev-b" || ready {
		t.Fatalf("persisted state after mistyped code = %+v ready=%v exists=%v err=%v; want joined with recovery pending", meta, ready, exists, err)
	}
	if devs, err := b.actions.Devices(ctx); err != nil || len(devs) != 2 {
		t.Fatalf("B.Devices after mistyped code = %+v, %v", devs, err)
	}
	if err := b.actions.AcceptPairing(ctx, uiapp.SyncAcceptRequest{Payload: offer.Payload, ShortCode: offer.ShortCode, AuthorizerFingerprint: offer.AuthorizerFingerprint}); !errors.Is(err, uiapp.ErrSyncAlreadyConfigured) {
		t.Fatalf("retrying AcceptPairing err = %v, want %v (the ticket is spent)", err, uiapp.ErrSyncAlreadyConfigured)
	}

	// The recovery card finishes the job.
	if err := b.actions.VerifyRecoveryCode(ctx, typed); !errors.Is(err, uiapp.ErrSyncRecoveryMismatch) {
		t.Fatalf("VerifyRecoveryCode(wrong) err = %v", err)
	}
	if err := b.actions.VerifyRecoveryCode(ctx, code); err != nil {
		t.Fatalf("VerifyRecoveryCode(right): %v", err)
	}
	if _, ready, _, _, err := internalsync.InspectStateFileReadOnly(ctx, filepath.Join(b.private, syncStateFile)); err != nil || !ready {
		t.Fatalf("recovery still pending after the right code: ready=%v err=%v", ready, err)
	}
}

func TestDesktopSyncActionsJoinWithoutRecoveryCodeLeavesItPending(t *testing.T) {
	ctx := context.Background()
	a, b, _, code, join := setUpTwoDevices(t)
	offer, err := a.actions.CreatePairing(ctx, join.Code)
	if err != nil {
		t.Fatalf("A.CreatePairing: %v", err)
	}
	b.clock.Set(a.clock.Now().Add(time.Second))
	if err := b.actions.AcceptPairing(ctx, uiapp.SyncAcceptRequest{Payload: offer.Payload, ShortCode: offer.ShortCode, AuthorizerFingerprint: offer.AuthorizerFingerprint}); err != nil {
		t.Fatalf("AcceptPairing without a recovery code: %v", err)
	}
	if _, ready, _, exists, err := internalsync.InspectStateFileReadOnly(ctx, filepath.Join(b.private, syncStateFile)); err != nil || !exists || ready {
		t.Fatalf("state after joining without a code: ready=%v exists=%v err=%v; want joined, recovery pending", ready, exists, err)
	}

	// A device may be joined while its recovery code is unavailable. The
	// pending recovery material must survive a process restart so the correct
	// code can still verify the device later.
	if err := b.actions.Close(); err != nil {
		t.Fatalf("Close before pending-recovery restart: %v", err)
	}
	restartedPending := newDesktopSyncActions(b.private, b.store, "", b.clock.Now)
	t.Cleanup(func() { _ = restartedPending.Close() })
	if err := restartedPending.VerifyRecoveryCode(ctx, code); err != nil {
		t.Fatalf("VerifyRecoveryCode after pending-recovery restart: %v", err)
	}
	if _, ready, _, _, err := internalsync.InspectStateFileReadOnly(ctx, filepath.Join(b.private, syncStateFile)); err != nil || !ready {
		t.Fatalf("recovery not confirmed after verify: ready=%v err=%v", ready, err)
	}
	if err := restartedPending.Close(); err != nil {
		t.Fatalf("Close after pending-recovery verify: %v", err)
	}

	// A joined device survives a restart: same private folder and keystore, a new
	// adapter, no wizard.
	restarted := newDesktopSyncActions(b.private, b.store, "", nil)
	t.Cleanup(func() { _ = restarted.Close() })
	if devs, err := restarted.Devices(ctx); err != nil || len(devs) != 2 || !devs[0].Self || devs[0].ID != "dev-b" {
		t.Fatalf("Devices after restarting a joined device = %+v, %v", devs, err)
	}
	if _, err := restarted.SyncNow(ctx); err != nil {
		t.Fatalf("SyncNow after restarting a joined device: %v", err)
	}
}

func TestDesktopSyncActionsRestartRecoversConfiguredDevice(t *testing.T) {
	ctx := context.Background()
	base := syncTestBase(t)
	shared := filepath.Join(base, "shared")
	if err := os.Mkdir(shared, 0o700); err != nil {
		t.Fatal(err)
	}
	keys := filepath.Join(base, "keys", "ai-keys.toml")
	if err := os.MkdirAll(filepath.Dir(keys), 0o700); err != nil {
		t.Fatal(err)
	}

	first := newSyncTestDevice(t, base, "a", secrets.NewFileStore(keys))
	code, err := first.actions.Bootstrap(ctx, uiapp.SyncSetupRequest{SyncDir: shared, Account: "acct", Device: "dev-a"})
	if err != nil {
		t.Fatalf("Bootstrap with the file store: %v", err)
	}
	if err := first.actions.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := first.actions.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	if _, err := first.actions.Devices(ctx); !errors.Is(err, errSyncActionsClosed) {
		t.Fatalf("Devices after Close err = %v, want %v", err, errSyncActionsClosed)
	}

	// A new process: fresh adapter and a fresh file store on the same files.
	second := newDesktopSyncActions(first.private, secrets.NewFileStore(keys), filepath.Join(base, "unused"), nil)
	t.Cleanup(func() { _ = second.Close() })
	devs, err := second.Devices(ctx)
	if err != nil || len(devs) != 1 || devs[0].ID != "dev-a" || !devs[0].Self {
		t.Fatalf("Devices after restart = %+v, %v; want the configured device without re-running the wizard", devs, err)
	}
	// The identity the file store hands back after a restart must be the key the
	// device registered, or the device would silently become a different one.
	identity, err := coresync.LoadOrCreateDeviceIdentity(secrets.NewFileStore(keys))
	if err != nil {
		t.Fatalf("reload device identity: %v", err)
	}
	if got := coresync.PairingFingerprint(identity.Ed25519Private.Public().(ed25519.PublicKey)); got != devs[0].Fingerprint {
		t.Fatalf("keystore identity %s differs from the registered device key %s: the file store lost or replaced the identity", got, devs[0].Fingerprint)
	}
	if _, err := second.SyncNow(ctx); err != nil {
		t.Fatalf("SyncNow after restart: %v", err)
	}
	if err := second.VerifyRecoveryCode(ctx, code); err != nil {
		t.Fatalf("VerifyRecoveryCode after restart: %v", err)
	}
	if d := second.Defaults(ctx); d.Account != "acct" || d.Device != "dev-a" || d.SyncDir != shared {
		t.Fatalf("Defaults after restart = %+v; want the persisted account, device and folder", d)
	}

	if runtime.GOOS != "windows" {
		if info, err := os.Stat(keys); err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("identity file mode = %v, err %v; want 0600", info.Mode().Perm(), err)
		}
	}
	assertNoSecretOnDisk(t, code, base)

	// An install that never set sync up reports exactly that, everywhere.
	empty := newDesktopSyncActions(filepath.Join(base, "empty-private"), newMemSyncSecrets(), "", nil)
	t.Cleanup(func() { _ = empty.Close() })
	notConfigured := map[string]func() error{
		"Devices":            func() error { _, err := empty.Devices(ctx); return err },
		"SyncNow":            func() error { _, err := empty.SyncNow(ctx); return err },
		"Conflicts":          func() error { _, err := empty.Conflicts(ctx); return err },
		"ResolveConflict":    func() error { return empty.ResolveConflict(ctx, "x", true) },
		"RemoveDevice":       func() error { return empty.RemoveDevice(ctx, "dev-x") },
		"VerifyRecoveryCode": func() error { return empty.VerifyRecoveryCode(ctx, code) },
		"InspectJoinCode":    func() error { _, err := empty.InspectJoinCode(ctx, "x"); return err },
		"CreatePairing":      func() error { _, err := empty.CreatePairing(ctx, "x"); return err },
		"AcceptPairing":      func() error { return empty.AcceptPairing(ctx, uiapp.SyncAcceptRequest{Payload: "{}"}) },
	}
	for name, call := range notConfigured {
		if err := call(); !errors.Is(err, uiapp.ErrSyncNotConfigured) {
			t.Errorf("%s on an unconfigured install err = %v, want ErrSyncNotConfigured", name, err)
		}
	}
}

func TestDesktopSyncActionsRestartMissingSharedDirFailsWithoutCreating(t *testing.T) {
	ctx := context.Background()
	base := syncTestBase(t)
	shared := filepath.Join(base, "shared")
	if err := os.Mkdir(shared, 0o700); err != nil {
		t.Fatal(err)
	}
	dev := newSyncTestDevice(t, base, "a", newMemSyncSecrets())
	if _, err := dev.actions.Bootstrap(ctx, uiapp.SyncSetupRequest{SyncDir: shared, Account: "acct", Device: "dev-a"}); err != nil {
		t.Fatalf("Bootstrap: %v", err)
	}
	if err := dev.actions.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := os.RemoveAll(shared); err != nil {
		t.Fatalf("remove shared directory: %v", err)
	}
	restarted := newDesktopSyncActions(dev.private, dev.store, "", nil)
	t.Cleanup(func() { _ = restarted.Close() })
	if _, err := restarted.Devices(ctx); !errors.Is(err, uiapp.ErrSyncDirInvalid) {
		t.Fatalf("Devices after removing shared directory = %v, want ErrSyncDirInvalid", err)
	}
	if _, err := os.Stat(shared); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("missing shared directory was recreated, stat err = %v", err)
	}
}

func TestDesktopSyncActionsRejectsUnusableTargets(t *testing.T) {
	ctx := context.Background()
	base := syncTestBase(t)
	dev := newSyncTestDevice(t, base, "a", newMemSyncSecrets())
	shared := filepath.Join(base, "shared")

	file := filepath.Join(base, "a-file")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	real := filepath.Join(base, "real-dir")
	if err := os.Mkdir(real, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "link-dir")
	if err := os.Symlink(real, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	for name, dir := range map[string]string{
		"empty":                "",
		"blank":                "   ",
		"relative":             "relative/dir",
		"control character":    shared + "\x00evil",
		"newline":              shared + "\nevil",
		"private data itself":  dev.private,
		"parent of private":    base,
		"coordinator store":    filepath.Join(dev.private, "sync"),
		"inside the store dir": filepath.Join(dev.private, "sync", "nested"),
		"a regular file":       file,
		"a symlink":            link,
	} {
		_, err := dev.actions.Bootstrap(ctx, uiapp.SyncSetupRequest{SyncDir: dir, Account: "acct", Device: "dev-a"})
		if !errors.Is(err, uiapp.ErrSyncDirInvalid) {
			t.Errorf("Bootstrap(dir=%s) err = %v, want ErrSyncDirInvalid", name, err)
		}
	}
	// Names the backend would reject surface as invalid arguments, before any I/O.
	for name, req := range map[string]uiapp.SyncSetupRequest{
		"traversal device": {SyncDir: shared, Account: "acct", Device: "../x"},
		"dot device":       {SyncDir: shared, Account: "acct", Device: ".hidden"},
		"space device":     {SyncDir: shared, Account: "acct", Device: "my mac"},
		"empty account":    {SyncDir: shared, Account: "", Device: "dev-a"},
		"long account":     {SyncDir: shared, Account: strings.Repeat("a", syncNameMaxLen+1), Device: "dev-a"},
	} {
		if _, err := dev.actions.Bootstrap(ctx, req); !errors.Is(err, coresync.ErrStoreInvalidArgument) {
			t.Errorf("Bootstrap(%s) err = %v, want ErrStoreInvalidArgument", name, err)
		}
	}
	// Nothing above may have created the shared folder or a database.
	if _, err := os.Stat(shared); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a rejected Bootstrap created the shared folder (stat err %v)", err)
	}

	// Joining never creates the folder: it has to exist already.
	if _, err := dev.actions.LocalJoinRequest(ctx, uiapp.SyncSetupRequest{SyncDir: shared, Account: "acct", Device: "dev-b"}); !errors.Is(err, uiapp.ErrSyncDirInvalid) {
		t.Errorf("LocalJoinRequest(missing folder) err = %v, want ErrSyncDirInvalid", err)
	}
	if _, err := os.Stat(shared); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("LocalJoinRequest created the shared folder (stat err %v)", err)
	}

	// A read-only folder is caught before the account is registered, because a
	// half-finished Bootstrap cannot be retried.
	if os.Geteuid() != 0 {
		readonly := filepath.Join(base, "readonly")
		if err := os.Mkdir(readonly, 0o500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(readonly, 0o700) })
		if _, err := dev.actions.Bootstrap(ctx, uiapp.SyncSetupRequest{SyncDir: readonly, Account: "acct", Device: "dev-a"}); !errors.Is(err, uiapp.ErrSyncDirInvalid) {
			t.Errorf("Bootstrap(read-only folder) err = %v, want ErrSyncDirInvalid", err)
		}
		if _, err := dev.actions.Devices(ctx); !errors.Is(err, uiapp.ErrSyncNotConfigured) {
			t.Errorf("a refused Bootstrap left the device configured (Devices err %v)", err)
		}
	}

	// "~" is the user's home, and only at the start.
	got, err := dev.actions.normalizeTarget(uiapp.SyncSetupRequest{SyncDir: "~/Cloud/Clavis Sync", Account: "acct", Device: "dev-a"})
	if err != nil || got.dir != filepath.Join(base, "Cloud", "Clavis Sync") {
		t.Errorf("normalizeTarget(~) = %+v, %v", got, err)
	}
	if _, err := dev.actions.normalizeTarget(uiapp.SyncSetupRequest{SyncDir: "foo/~/bar", Account: "acct", Device: "dev-a"}); !errors.Is(err, uiapp.ErrSyncDirInvalid) {
		t.Errorf("normalizeTarget(foo/~/bar) err = %v, want ErrSyncDirInvalid", err)
	}
	// The default folder lives next to the private databases, never inside them.
	if _, err := dev.actions.normalizeTarget(uiapp.SyncSetupRequest{SyncDir: filepath.Join(dev.private, "sync-dir"), Account: "acct", Device: "dev-a"}); err != nil {
		t.Errorf("<private>/sync-dir must be a valid shared folder: %v", err)
	}
}

func TestDesktopSyncActionsDefaultsSuggestExistingCloudFoldersOnly(t *testing.T) {
	base := syncTestBase(t)
	dev := newSyncTestDevice(t, base, "a", newMemSyncSecrets())
	t.Setenv("CLAVIS_SYNC_DIR", "")

	got := dev.actions.Defaults(context.Background())
	if got.Account != "clavis" || got.Device != "Test Host a.local" || got.SyncDir != "" || len(got.SuggestedDirs) != 0 {
		t.Fatalf("Defaults with no cloud folders = %+v", got)
	}

	for _, d := range []string{filepath.Join(base, "Library", "Mobile Documents", "com~apple~CloudDocs"), filepath.Join(base, "Dropbox")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	got = dev.actions.Defaults(context.Background())
	want := []uiapp.SyncDirSuggestion{
		{Label: "iCloud Drive", Path: filepath.Join(base, "Library", "Mobile Documents", "com~apple~CloudDocs", "Clavis Sync")},
		{Label: "Dropbox", Path: filepath.Join(base, "Dropbox", "Clavis Sync")},
	}
	if len(got.SuggestedDirs) != len(want) || got.SuggestedDirs[0] != want[0] || got.SuggestedDirs[1] != want[1] {
		t.Fatalf("SuggestedDirs = %+v, want %+v", got.SuggestedDirs, want)
	}
	for _, s := range got.SuggestedDirs {
		if s.Label == "" || !filepath.IsAbs(s.Path) {
			t.Fatalf("suggestion needs a label and an absolute path: %+v", s)
		}
	}

	if got := defaultDesktopSyncDir(base); got != "" {
		t.Fatalf("defaultDesktopSyncDir = %q", got)
	}
	if got := defaultDesktopSyncDir(""); got != "" {
		t.Fatalf("defaultDesktopSyncDir(empty) = %q, want empty", got)
	}
	t.Setenv("CLAVIS_SYNC_DIR", filepath.Join(base, "from-env"))
	if got := defaultDesktopSyncDir(base); got != filepath.Join(base, "from-env") {
		t.Fatalf("defaultDesktopSyncDir with CLAVIS_SYNC_DIR = %q", got)
	}
}

func TestDesktopSyncActionsJoinCodeAndPayloadCodecsAreStrict(t *testing.T) {
	ed, edPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	x := make([]byte, 32)
	_, _ = rand.Read(x)

	code := mustJoinCode(t, "acct", "dev-b", edPriv, x)
	got, err := decodeSyncJoinCode(code)
	if err != nil || got.A != "acct" || got.D != "dev-b" || !bytes.Equal(got.E, ed) || !bytes.Equal(got.X, x) {
		t.Fatalf("round trip = %+v, %v", got, err)
	}
	// Padding and stray whitespace from a chat client are tolerated.
	if _, err := decodeSyncJoinCode("  " + code[:10] + "\r\n" + code[10:] + "==  "); err != nil {
		t.Fatalf("decode with whitespace and padding: %v", err)
	}

	encode := func(v any) string {
		t.Helper()
		return rawURLBase64(mustJSON(t, v))
	}
	// signed returns a payload with a valid signature over exactly its fields, so
	// each case below fails for the one reason it names and not for a bad signature.
	signed := func(p syncJoinCodePayload) syncJoinCodePayload {
		p.S = ed25519.Sign(edPriv, p.signedBytes())
		return p
	}
	good := signed(syncJoinCodePayload{V: syncJoinCodeVersion, A: "acct", D: "dev-b", E: ed, X: x})
	v := syncJoinCodeVersion
	for name, c := range map[string]string{
		"old unsigned version": encode(signed(syncJoinCodePayload{V: 1, A: "acct", D: "dev-b", E: ed, X: x})),
		"future version":       encode(signed(syncJoinCodePayload{V: v + 1, A: "acct", D: "dev-b", E: ed, X: x})),
		"no version":           encode(signed(syncJoinCodePayload{A: "acct", D: "dev-b", E: ed, X: x})),
		"short ed25519":        encode(signed(syncJoinCodePayload{V: v, A: "acct", D: "dev-b", E: ed[:31], X: x})),
		"short x25519":         encode(signed(syncJoinCodePayload{V: v, A: "acct", D: "dev-b", E: ed, X: x[:31]})),
		"long x25519":          encode(signed(syncJoinCodePayload{V: v, A: "acct", D: "dev-b", E: ed, X: append(append([]byte(nil), x...), 0)})),
		"bad device name":      encode(signed(syncJoinCodePayload{V: v, A: "acct", D: "../dev", E: ed, X: x})),
		"bad account":          encode(signed(syncJoinCodePayload{V: v, A: "", D: "dev-b", E: ed, X: x})),
		"missing signature":    encode(syncJoinCodePayload{V: v, A: "acct", D: "dev-b", E: ed, X: x}),
		"short signature":      encode(syncJoinCodePayload{V: v, A: "acct", D: "dev-b", E: ed, X: x, S: good.S[:63]}),
		"unknown field":        encode(map[string]any{"v": v, "a": "acct", "d": "dev-b", "e": ed, "x": x, "s": good.S, "extra": true}),
		"trailing data":        rawURLBase64(append(mustJSON(t, good), []byte(`{"v":1}`)...)),
		"not json":             rawURLBase64([]byte("hello")),
	} {
		if _, err := decodeSyncJoinCode(c); !errors.Is(err, uiapp.ErrSyncJoinCodeInvalid) {
			t.Errorf("decodeSyncJoinCode(%s) err = %v, want ErrSyncJoinCodeInvalid", name, err)
		}
	}

	if _, err := decodeSyncTicket(`{"account":"a"} {"account":"b"}`); !errors.Is(err, uiapp.ErrSyncPayloadInvalid) {
		t.Errorf("decodeSyncTicket(trailing data) err = %v", err)
	}
	if _, err := decodeSyncTicket(strings.Repeat(" ", 3) + strings.Repeat("a", syncPayloadMaxBytes+1)); !errors.Is(err, uiapp.ErrSyncPayloadInvalid) {
		t.Errorf("decodeSyncTicket(oversized) err = %v", err)
	}
	if _, err := decodeSyncTicket(`{"account":"a","device":"d"}`); err != nil {
		t.Errorf("decodeSyncTicket(well-formed JSON) err = %v; signature checks belong to the backend", err)
	}
}

// Regression for the join-code key-substitution attack: the fingerprint people
// compare covers only the Ed25519 key, so every other field must be bound to it by
// the signature. Each tamper below keeps the genuine Ed25519 key (and so the
// genuine fingerprint) and must still be refused by both review and authorization.
func TestDesktopSyncActionsJoinCodeTamperingIsRefused(t *testing.T) {
	ctx := context.Background()
	a, _, shared, _, join := setUpTwoDevices(t)

	raw, err := base64.RawURLEncoding.DecodeString(join.Code)
	if err != nil {
		t.Fatal(err)
	}
	var genuine syncJoinCodePayload
	if err := json.Unmarshal(raw, &genuine); err != nil {
		t.Fatal(err)
	}
	if genuine.V != syncJoinCodeVersion || len(genuine.S) != ed25519.SignatureSize {
		t.Fatalf("a freshly issued join code must be a signed v%d code, got v%d with %d signature bytes", syncJoinCodeVersion, genuine.V, len(genuine.S))
	}
	// The untouched code works: the tamper cases below are refused for the tamper.
	if _, err := a.actions.InspectJoinCode(ctx, join.Code); err != nil {
		t.Fatalf("genuine join code refused: %v", err)
	}

	attackerX, _ := ecdh.X25519().GenerateKey(rand.Reader)
	_, attackerPriv, _ := ed25519.GenerateKey(rand.Reader)
	attackerPub := attackerPriv.Public().(ed25519.PublicKey)
	swap := func(mutate func(p *syncJoinCodePayload)) string {
		p := genuine
		p.E, p.X, p.S = append([]byte(nil), genuine.E...), append([]byte(nil), genuine.X...), append([]byte(nil), genuine.S...)
		mutate(&p)
		return rawURLBase64(mustJSON(t, p))
	}
	for name, tampered := range map[string]string{
		"x25519 swapped, genuine signature kept": swap(func(p *syncJoinCodePayload) { p.X = attackerX.PublicKey().Bytes() }),
		"device renamed":                         swap(func(p *syncJoinCodePayload) { p.D = "dev-evil" }),
		"account renamed":                        swap(func(p *syncJoinCodePayload) { p.A = "other-acct" }),
		"signature stripped":                     swap(func(p *syncJoinCodePayload) { p.S = nil }),
		"signature zeroed":                       swap(func(p *syncJoinCodePayload) { p.S = make([]byte, ed25519.SignatureSize) }),
		"ed25519 swapped, genuine signature":     swap(func(p *syncJoinCodePayload) { p.E = attackerPub }),
		"attacker re-signs under the genuine E": swap(func(p *syncJoinCodePayload) {
			p.X = attackerX.PublicKey().Bytes()
			p.S = ed25519.Sign(attackerPriv, p.signedBytes())
		}),
	} {
		if _, err := a.actions.InspectJoinCode(ctx, tampered); !errors.Is(err, uiapp.ErrSyncJoinCodeInvalid) && !errors.Is(err, uiapp.ErrSyncAccountMismatch) {
			t.Errorf("InspectJoinCode(%s) err = %v, want the code refused", name, err)
		}
		if _, err := a.actions.CreatePairing(ctx, tampered); err == nil {
			t.Errorf("CreatePairing(%s) succeeded: a ticket wrapping the account key was issued for a tampered join code", name)
		}
	}

	// No ticket was written for any of the refused codes.
	if tickets, _ := filepath.Glob(filepath.Join(shared, "control", "tickets", "*.json")); len(tickets) != 0 {
		t.Errorf("%d pairing ticket(s) published for refused codes", len(tickets))
	}

	// An attacker who is a legitimate holder of their own key can of course mint a
	// valid code for themselves; that is the fingerprint comparison's job, not the
	// signature's. What the signature guarantees is that X and E belong together.
	own := mustJoinCode(t, "acct", "dev-evil", attackerPriv, attackerX.PublicKey().Bytes())
	peer, err := a.actions.InspectJoinCode(ctx, own)
	if err != nil {
		t.Fatalf("a self-consistent signed code must decode: %v", err)
	}
	if peer.Fingerprint == join.Fingerprint {
		t.Fatal("a different Ed25519 key must show a different fingerprint")
	}
}

func TestDesktopSyncActionsHonoursContextAndClose(t *testing.T) {
	skipSyncActionsOnWindows(t)
	base := t.TempDir()
	dev := newDesktopSyncActions(filepath.Join(base, "private"), newMemSyncSecrets(), "", nil)

	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	calls := map[string]func(ctx context.Context) error{
		"Bootstrap": func(ctx context.Context) error { _, err := dev.Bootstrap(ctx, uiapp.SyncSetupRequest{}); return err },
		"LocalJoinRequest": func(ctx context.Context) error {
			_, err := dev.LocalJoinRequest(ctx, uiapp.SyncSetupRequest{})
			return err
		},
		"InspectJoinCode":    func(ctx context.Context) error { _, err := dev.InspectJoinCode(ctx, ""); return err },
		"CreatePairing":      func(ctx context.Context) error { _, err := dev.CreatePairing(ctx, ""); return err },
		"AcceptPairing":      func(ctx context.Context) error { return dev.AcceptPairing(ctx, uiapp.SyncAcceptRequest{}) },
		"VerifyRecoveryCode": func(ctx context.Context) error { return dev.VerifyRecoveryCode(ctx, "") },
		"Devices":            func(ctx context.Context) error { _, err := dev.Devices(ctx); return err },
		"RemoveDevice":       func(ctx context.Context) error { return dev.RemoveDevice(ctx, "x") },
		"SyncNow":            func(ctx context.Context) error { _, err := dev.SyncNow(ctx); return err },
		"Conflicts":          func(ctx context.Context) error { _, err := dev.Conflicts(ctx); return err },
		"ResolveConflict":    func(ctx context.Context) error { return dev.ResolveConflict(ctx, "x", true) },
	}
	for name, call := range calls {
		if err := call(cancelled); !errors.Is(err, context.Canceled) {
			t.Errorf("%s with a cancelled context err = %v, want context.Canceled", name, err)
		}
	}
	if _, err := dev.RegenerateRecoveryCode(context.Background()); !errors.Is(err, uiapp.ErrSyncUnsupported) {
		t.Errorf("RegenerateRecoveryCode err = %v, want ErrSyncUnsupported", err)
	}
	if dev.Capabilities().RegenerateRecovery {
		t.Error("Capabilities().RegenerateRecovery = true; DirTransport cannot republish the recovery record")
	}

	// A caller queued behind a long operation gives up when its own deadline passes.
	if err := dev.acquire(context.Background()); err != nil {
		t.Fatal(err)
	}
	waiting, stop := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer stop()
	start := time.Now()
	if _, err := dev.Devices(waiting); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Devices while the adapter is busy err = %v, want context.DeadlineExceeded", err)
	}
	if time.Since(start) > 2*time.Second {
		t.Errorf("a queued call took %v to give up", time.Since(start))
	}
	dev.release()

	// After Close every call fails fast, including ones that were never started.
	if err := dev.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	for name, call := range calls {
		if err := call(context.Background()); !errors.Is(err, errSyncActionsClosed) {
			t.Errorf("%s after Close err = %v, want errSyncActionsClosed", name, err)
		}
	}
}

// TestDesktopSyncActionsStatusReaderCoexistsWithSyncRuns covers the desktop's
// real shape: the status card polls sync-state.db through its own SQLite handle
// while the adapter's DirTransport writes the same file through another.
func TestDesktopSyncActionsStatusReaderCoexistsWithSyncRuns(t *testing.T) {
	ctx := context.Background()
	base := syncTestBase(t)
	dev := newSyncTestDevice(t, base, "a", newMemSyncSecrets())
	if err := os.Mkdir(filepath.Join(base, "shared"), 0o700); err != nil {
		t.Fatal(err)
	}
	statusStore, err := internalsync.OpenSQLiteStateStore(ctx, filepath.Join(dev.private, syncStateFile))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = statusStore.Close() })
	readStatus := internalsync.NewDirStatusReader(statusStore, "")

	if _, err := dev.actions.Bootstrap(ctx, uiapp.SyncSetupRequest{SyncDir: filepath.Join(base, "shared"), Account: "acct", Device: "dev-a"}); err != nil {
		t.Fatalf("Bootstrap: %v", err)
	}

	stop := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		var firstErr error
		for {
			select {
			case <-stop:
				done <- firstErr
				return
			default:
			}
			snap, _, err := readStatus(ctx)
			if err == nil && !snap.LoggedIn {
				err = errors.New("status reader lost the configured account")
			}
			if err != nil && firstErr == nil {
				firstErr = err
			}
		}
	}()
	for i := 0; i < 40; i++ {
		if _, err := dev.actions.SyncNow(ctx); err != nil {
			close(stop)
			<-done
			t.Fatalf("SyncNow #%d while the status card polls: %v", i, err)
		}
		if i%10 == 0 {
			if _, err := dev.actions.Devices(ctx); err != nil {
				close(stop)
				<-done
				t.Fatalf("Devices while the status card polls: %v", err)
			}
		}
	}
	close(stop)
	if err := <-done; err != nil {
		t.Fatalf("status reader failed while sync runs wrote the same file: %v", err)
	}
}

// The Sync page identifies a conflict by its ConflictID, so that is what reaches
// ResolveConflict in production. Resolving by it must publish the winning version
// exactly as resolving by ObjectID does: the other device ends up with it, and a
// failure leaves the conflict listed instead of silently dropping it.
func TestDesktopSyncActionsResolveByConflictIDPublishesToOtherDevices(t *testing.T) {
	for _, tc := range []struct {
		name      string
		keepLocal bool
		want      string
	}{
		{"keep this device's version", true, "local-lexicon"},
		{"use the other device's version", false, "remote-lexicon"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			a, b, _, code, join := setUpTwoDevices(t)
			offer, err := a.actions.CreatePairing(ctx, join.Code)
			if err != nil {
				t.Fatalf("CreatePairing: %v", err)
			}
			b.clock.Set(a.clock.Now().Add(time.Second))
			if err := b.actions.AcceptPairing(ctx, uiapp.SyncAcceptRequest{Payload: offer.Payload, ShortCode: offer.ShortCode, AuthorizerFingerprint: offer.AuthorizerFingerprint, RecoveryCode: code}); err != nil {
				t.Fatalf("AcceptPairing: %v", err)
			}
			for _, d := range []*syncTestDevice{a, b} {
				if _, err := d.actions.SyncNow(ctx); err != nil {
					t.Fatalf("SyncNow: %v", err)
				}
			}
			txA, txB := a.tx(t), b.tx(t)
			upload := func(tx *internalsync.DirTransport, version uint64, payload string) {
				t.Helper()
				if err := tx.Upload(ctx, coresync.LearningData, "user-lexicon", version, []byte(payload)); err != nil {
					t.Fatalf("upload v%d: %v", version, err)
				}
			}
			upload(txA, 1, "v1")
			_, _ = a.actions.SyncNow(ctx)
			_, _ = b.actions.SyncNow(ctx)
			upload(txB, 2, "v2-from-b")
			_, _ = a.actions.SyncNow(ctx)
			if err := txA.StageLocalEdit(coresync.LearningData, "user-lexicon", []byte("local-lexicon")); err != nil {
				t.Fatal(err)
			}
			upload(txB, 3, "remote-lexicon")
			if s, err := a.actions.SyncNow(ctx); err != nil || s.Conflicts != 1 {
				t.Fatalf("want exactly one conflict on A, got %+v (err %v)", s, err)
			}

			conflicts, err := a.actions.Conflicts(ctx)
			if err != nil || len(conflicts) != 1 {
				t.Fatalf("Conflicts = %d, %v", len(conflicts), err)
			}
			c := conflicts[0]
			if c.ConflictID == "" || c.ConflictID == c.ObjectID {
				t.Fatalf("this test must exercise a distinct ConflictID, got %q for object %q", c.ConflictID, c.ObjectID)
			}

			// An id that matches nothing leaves the conflict alone.
			if err := a.actions.ResolveConflict(ctx, c.ConflictID+"-nope", tc.keepLocal); !errors.Is(err, coresync.ErrConflictNotFound) {
				t.Fatalf("ResolveConflict(unknown id) err = %v, want ErrConflictNotFound", err)
			}
			if left, _ := a.actions.Conflicts(ctx); len(left) != 1 {
				t.Fatalf("an unknown id must not resolve or drop the conflict, %d left", len(left))
			}

			if err := a.actions.ResolveConflict(ctx, c.ConflictID, tc.keepLocal); err != nil {
				t.Fatalf("ResolveConflict(by ConflictID): %v", err)
			}
			if left, _ := a.actions.Conflicts(ctx); len(left) != 0 {
				t.Fatalf("%d conflict(s) left after resolving", len(left))
			}
			// Let both devices converge, then both must hold the chosen version.
			for range 2 {
				for _, d := range []*syncTestDevice{a, b} {
					if _, err := d.actions.SyncNow(ctx); err != nil {
						t.Fatalf("SyncNow after resolution: %v", err)
					}
				}
			}
			for name, tx := range map[string]*internalsync.DirTransport{"A": txA, "B": txB} {
				got, ok := tx.Client().LocalObject("user-lexicon")
				if !ok || string(got.Payload) != tc.want {
					t.Errorf("device %s holds %q after resolving (%s), want %q", name, got.Payload, tc.name, tc.want)
				}
			}
		})
	}
}

// Guards the fake clock against going back to a fixed date (see newSyncTestClock).
func TestSyncTestClockTracksRealTime(t *testing.T) {
	if d := time.Since(newSyncTestClock().Now()); d < -time.Second || d > 5*time.Second {
		t.Fatalf("the test clock must start at the real current time, it is %v away", d)
	}
}

// syncTestEnvelopes returns the encrypted envelopes written for object under the
// shared folder's learning-data class.
func syncTestEnvelopes(t *testing.T, shared, object string) []coresync.EncryptedEnvelope {
	t.Helper()
	dir := filepath.Join(shared, "envelopes", string(coresync.LearningData))
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read envelopes: %v", err)
	}
	var out []coresync.EncryptedEnvelope
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), object+".") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatalf("read %s: %v", e.Name(), err)
		}
		env, err := coresync.ParseEncryptedEnvelope(raw)
		if err != nil {
			t.Fatalf("parse %s: %v", e.Name(), err)
		}
		out = append(out, env)
	}
	if len(out) == 0 {
		t.Fatalf("no envelope written for %q", object)
	}
	return out
}

// pairSecondDevice pairs b to a through the adapter the way the GUI does:
// AcceptPairing without the recovery code, then VerifyRecoveryCode.
func pairSecondDevice(t *testing.T, a, b *syncTestDevice, shared, device, code string) {
	t.Helper()
	ctx := context.Background()
	join, err := b.actions.LocalJoinRequest(ctx, uiapp.SyncSetupRequest{SyncDir: shared, Account: "acct", Device: device})
	if err != nil {
		t.Fatalf("%s LocalJoinRequest: %v", device, err)
	}
	offer, err := a.actions.CreatePairing(ctx, join.Code)
	if err != nil {
		t.Fatalf("CreatePairing for %s: %v", device, err)
	}
	b.clock.Set(a.clock.Now().Add(time.Second))
	if err := b.actions.AcceptPairing(ctx, uiapp.SyncAcceptRequest{Payload: offer.Payload, ShortCode: offer.ShortCode, AuthorizerFingerprint: offer.AuthorizerFingerprint}); err != nil {
		t.Fatalf("%s AcceptPairing: %v", device, err)
	}
	if err := b.actions.VerifyRecoveryCode(ctx, code); err != nil {
		t.Fatalf("%s VerifyRecoveryCode: %v", device, err)
	}
}

// After a device is removed the account key is rotated. Verifying the recovery
// code afterwards — on a remaining device, or on a device that joins later and
// must confirm it to enable sync — must not put the old key back: that would make
// the removed device able to read everything written from then on.
func TestDesktopSyncActionsVerifyingRecoveryAfterRemovalKeepsTheRotatedKey(t *testing.T) {
	ctx := context.Background()
	a, b, shared, code, join := setUpTwoDevices(t)
	offer, err := a.actions.CreatePairing(ctx, join.Code)
	if err != nil {
		t.Fatalf("CreatePairing: %v", err)
	}
	b.clock.Set(a.clock.Now().Add(time.Second))
	if err := b.actions.AcceptPairing(ctx, uiapp.SyncAcceptRequest{Payload: offer.Payload, ShortCode: offer.ShortCode, AuthorizerFingerprint: offer.AuthorizerFingerprint}); err != nil {
		t.Fatalf("B AcceptPairing: %v", err)
	}
	if err := b.actions.VerifyRecoveryCode(ctx, code); err != nil {
		t.Fatalf("B VerifyRecoveryCode: %v", err)
	}
	for _, d := range []*syncTestDevice{a, b} {
		if _, err := d.actions.SyncNow(ctx); err != nil {
			t.Fatalf("SyncNow: %v", err)
		}
	}
	txA, txB := a.tx(t), b.tx(t)
	if err := a.actions.RemoveDevice(ctx, "dev-b"); err != nil {
		t.Fatalf("RemoveDevice: %v", err)
	}
	rotatedID := txA.Client().ADKKeyID()
	if v, _ := coresync.ADKVersion(rotatedID); v < 2 {
		t.Fatalf("removing a device must rotate the key, A is still on %q", rotatedID)
	}
	readableByRemovedB := func(object string) bool {
		t.Helper()
		for _, env := range syncTestEnvelopes(t, shared, object) {
			if _, err := txB.Client().DecryptVerifiedEnvelope(env, txA.DevicePublicKey()); err == nil {
				return true
			}
		}
		return false
	}
	upload := func(tx *internalsync.DirTransport, object, payload string) {
		t.Helper()
		if err := tx.Upload(ctx, coresync.LearningData, object, 1, []byte(payload)); err != nil {
			t.Fatalf("upload %s: %v", object, err)
		}
	}

	// Control: right after the rotation the removed device cannot read new data.
	upload(txA, "after-removal", "written after removing B")
	if readableByRemovedB("after-removal") {
		t.Fatal("precondition: a removed device must not read data written after the rotation")
	}

	// 1. "Verify" on the remaining device.
	if err := a.actions.VerifyRecoveryCode(ctx, code); err != nil {
		t.Fatalf("A VerifyRecoveryCode: %v", err)
	}
	if got := txA.Client().ADKKeyID(); got != rotatedID {
		t.Fatalf("verifying changed A's key id from %q to %q", rotatedID, got)
	}
	upload(txA, "after-verify", "written after verifying the code")
	if readableByRemovedB("after-verify") {
		t.Fatal("A's uploads after Verify are readable by the removed device: the old account key was reinstalled")
	}
	for _, env := range syncTestEnvelopes(t, shared, "after-verify") {
		if pt, err := txA.Client().DecryptVerifiedEnvelope(env, txA.DevicePublicKey()); err != nil || string(pt) != "written after verifying the code" {
			t.Fatalf("A cannot read its own upload after Verify: %q, %v", pt, err)
		}
	}

	// 2. A device that joins after the removal confirms the recovery code too.
	c := newSyncTestDevice(t, filepath.Dir(shared), "c", newMemSyncSecrets())
	pairSecondDevice(t, a, c, shared, "dev-c", code)
	txC := c.tx(t)
	upload(txC, "from-c", "written by C after joining")
	if readableByRemovedB("from-c") {
		t.Fatal("C's uploads are readable by the removed device: C reinstalled the old account key when confirming the recovery code")
	}
	for _, env := range syncTestEnvelopes(t, shared, "from-c") {
		if pt, err := txA.Client().DecryptVerifiedEnvelope(env, txC.DevicePublicKey()); err != nil || string(pt) != "written by C after joining" {
			t.Fatalf("A cannot read C's upload: %q, %v", pt, err)
		}
	}
	// And the remaining devices keep syncing without authentication failures.
	for _, d := range []*syncTestDevice{a, c, a} {
		if _, err := d.actions.SyncNow(ctx); err != nil {
			t.Fatalf("SyncNow after verification: %v", err)
		}
	}
}

// Choosing "Set up" on the second device, pointed at the folder the first device
// already set up, would put a second account into it. It must be refused before
// anything is written.
func TestDesktopSyncActionsSetUpInAFolderThatAlreadyHoldsAnAccountIsRefused(t *testing.T) {
	ctx := context.Background()
	a, b, shared, _, _ := setUpTwoDevices(t)
	_ = a
	before := listTree(t, shared)

	_, err := b.actions.Bootstrap(ctx, uiapp.SyncSetupRequest{SyncDir: shared, Account: "acct", Device: "dev-b"})
	if !errors.Is(err, uiapp.ErrSyncFolderInUse) {
		t.Fatalf("Bootstrap into a folder that already holds an account: err = %v, want ErrSyncFolderInUse", err)
	}
	// A different account name does not help: the folder carries one account.
	if _, err := b.actions.Bootstrap(ctx, uiapp.SyncSetupRequest{SyncDir: shared, Account: "other", Device: "dev-b"}); !errors.Is(err, uiapp.ErrSyncFolderInUse) {
		t.Fatalf("Bootstrap with another account name: err = %v, want ErrSyncFolderInUse", err)
	}
	if after := listTree(t, shared); !equalStrings(before, after) {
		t.Fatalf("a refused Bootstrap changed the shared folder:\nbefore %v\nafter  %v", before, after)
	}
	// The refusal leaves the device free to join, which is what it should have done.
	if _, err := b.actions.LocalJoinRequest(ctx, uiapp.SyncSetupRequest{SyncDir: shared, Account: "acct", Device: "dev-b"}); err != nil {
		t.Fatalf("joining after the refusal: %v", err)
	}
}

func listTree(t *testing.T, root string) []string {
	t.Helper()
	var out []string
	_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err == nil {
			rel, _ := filepath.Rel(root, p)
			out = append(out, rel)
		}
		return nil
	})
	sort.Strings(out)
	return out
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// A folder that overlaps the private databases must be recognised however the
// path is written: through a symlink, or in another letter case on a volume that
// ignores case. Otherwise live SQLite files would be uploaded by the cloud client.
func TestOverlapsPrivateDataSeesThroughSymlinksAndCase(t *testing.T) {
	skipSyncActionsOnWindows(t)
	base := syncTestBase(t)
	private := filepath.Join(base, "private")
	if err := os.MkdirAll(filepath.Join(private, "sync"), 0o700); err != nil {
		t.Fatal(err)
	}
	elsewhere := filepath.Join(base, "cloud")
	if err := os.MkdirAll(elsewhere, 0o700); err != nil {
		t.Fatal(err)
	}

	if overlapsPrivateData(elsewhere, private) {
		t.Fatal("an unrelated folder must not be refused")
	}
	if !overlapsPrivateData(filepath.Join(private, "sync", "x"), private) || !overlapsPrivateData(base, private) {
		t.Fatal("a folder inside the coordinator directory, or one containing the private directory, must be refused")
	}

	// The private directory reached through a symlink.
	link := filepath.Join(base, "alias")
	if err := os.Symlink(private, link); err != nil {
		t.Skipf("cannot create a symlink here: %v", err)
	}
	if !overlapsPrivateData(filepath.Join(link, "sync", "inbox"), private) {
		t.Error("a folder reached through a symlink to the private directory must be refused")
	}
	// ...and a parent that is itself a link to the folder that contains it.
	loop := filepath.Join(elsewhere, "to-base")
	if err := os.Symlink(base, loop); err == nil && !overlapsPrivateData(loop, private) {
		t.Error("a link to a folder that contains the private directory must be refused")
	}

	if runtime.GOOS == "darwin" {
		upper := filepath.Join(base, "PRIVATE", "sync", "inbox")
		if !overlapsPrivateData(upper, private) {
			t.Error("on a case-insensitive volume a differently-cased path to the private directory must be refused")
		}
	}
}

// BootstrapAccount is not atomic: it confirms the recovery code before it
// publishes anything and returns the code only at the end, so cancelling it
// part-way strands the device with no code and an account it cannot recreate. The
// caller's context (the UI's job timeout, the window closing) must therefore not
// reach it once it has started.
func TestDesktopSyncActionsBootstrapIsNotCutShortByItsContext(t *testing.T) {
	base := syncTestBase(t)
	dev := newSyncTestDevice(t, base, "a", newMemSyncSecrets())
	shared := filepath.Join(base, "shared")
	if err := os.Mkdir(shared, 0o700); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// The caller gives up exactly as the backend call is about to start.
	dev.actions.testBeforeBootstrapRun = cancel

	code, err := dev.actions.Bootstrap(ctx, uiapp.SyncSetupRequest{SyncDir: shared, Account: "acct", Device: "dev-a"})
	if err != nil {
		t.Fatalf("Bootstrap was cut short by its caller's context after it had started: %v", err)
	}
	if !syncRecoveryCodeRE.MatchString(code) {
		t.Fatalf("recovery code has unexpected shape (len %d)", len(code))
	}
	if ctx.Err() == nil {
		t.Fatal("the test hook did not cancel the context")
	}
	// The device is completely set up: the persisted state names the account and
	// device and has the recovery code confirmed, and it is usable from a fresh call.
	_, recoveryReady, meta, exists, err := internalsync.InspectStateFileReadOnly(context.Background(), filepath.Join(dev.private, "sync-state.db"))
	if err != nil || !exists || meta.AccountID != "acct" || meta.DeviceID != "dev-a" || !recoveryReady {
		t.Fatalf("persisted state after a cancelled-caller Bootstrap = exists %v, %+v, recoveryReady %v, err %v", exists, meta, recoveryReady, err)
	}
	if devs, err := dev.actions.Devices(context.Background()); err != nil || len(devs) != 1 || !devs[0].Self {
		t.Fatalf("Devices after Bootstrap = %+v, %v", devs, err)
	}

	// A context that is already over before the backend starts changes nothing.
	dev2 := newSyncTestDevice(t, base, "b", newMemSyncSecrets())
	over, stop := context.WithCancel(context.Background())
	stop()
	if _, err := dev2.actions.Bootstrap(over, uiapp.SyncSetupRequest{SyncDir: filepath.Join(base, "shared-2"), Account: "acct", Device: "dev-b"}); err == nil {
		t.Fatal("Bootstrap with an already-cancelled context must fail")
	}
	if _, _, meta, _, _ := internalsync.InspectStateFileReadOnly(context.Background(), filepath.Join(dev2.private, "sync-state.db")); meta.AccountID != "" {
		t.Fatalf("a Bootstrap refused up front left state behind: %+v", meta)
	}
}
