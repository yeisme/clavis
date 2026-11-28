package sync

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/yeisme/clavis/pkg/core/host"
	coresync "github.com/yeisme/clavis/pkg/core/sync"
)

func TestSyncServiceLifecycleAndSafeSnapshots(t *testing.T) {
	ctx := context.Background()
	shared := filepath.Join(t.TempDir(), "shared")
	if err := os.Mkdir(shared, 0o700); err != nil {
		t.Fatal(err)
	}
	privateA := filepath.Join(t.TempDir(), "a")
	secretA := newMemorySecretStore()
	secretB := newMemorySecretStore()

	txA, err := OpenDirTransport(ctx, DirTransportOptions{
		SyncDir: shared, PrivateDir: privateA, AccountID: "acct-service", DeviceID: "device-a", SecretStore: secretA,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer txA.Close()
	txB, err := OpenDirTransport(ctx, DirTransportOptions{
		SyncDir: shared, PrivateDir: filepath.Join(t.TempDir(), "b"), AccountID: "acct-service", DeviceID: "device-b", SecretStore: secretB,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer txB.Close()

	serviceA, err := NewSyncService(txA)
	if err != nil {
		t.Fatal(err)
	}
	serviceB, err := NewSyncService(txB)
	if err != nil {
		t.Fatal(err)
	}

	boot, err := serviceA.BootstrapAccount(ctx)
	if err != nil {
		t.Fatalf("bootstrap: %v", err)
	}
	if boot.RecoveryCode == "" || boot.DeviceFingerprint == "" || boot.DeviceID != "device-a" {
		t.Fatalf("bootstrap result missing metadata: %+v", boot)
	}

	now := time.Now().UTC()
	bundle, err := serviceA.CreatePairingBundle(ctx, "device-b", txB.DevicePublicKey(), txB.X25519PublicKey(), now)
	if err != nil {
		t.Fatalf("create pairing bundle: %v", err)
	}
	if err := serviceB.AcceptPairingTicket(ctx, bundle.Ticket, bundle.ShortCode, coresync.PairingFingerprint(txA.DevicePublicKey()), boot.RecoveryCode, now.Add(time.Second)); err != nil {
		t.Fatalf("accept pairing ticket: %v", err)
	}

	devices, err := serviceA.ListDevices(ctx)
	if err != nil || len(devices) != 2 {
		t.Fatalf("devices=%+v err=%v", devices, err)
	}
	if devices[0].Fingerprint == "" || devices[1].Fingerprint == "" {
		t.Fatalf("device fingerprint missing: %+v", devices)
	}

	if err := txA.Upload(ctx, coresync.LearningData, "snippet", 1, []byte("base")); err != nil {
		t.Fatal(err)
	}
	if _, err := serviceB.SyncOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if err := txA.StageLocalEdit(coresync.LearningData, "snippet", []byte("local")); err != nil {
		t.Fatal(err)
	}
	if err := txB.Upload(ctx, coresync.LearningData, "snippet", 2, []byte("remote")); err != nil {
		t.Fatal(err)
	}
	if _, err := serviceA.SyncOnce(ctx); err != nil {
		t.Fatal(err)
	}
	conflicts := serviceA.ListConflicts()
	if len(conflicts) != 1 || string(conflicts[0].LocalPayload) != "local" || string(conflicts[0].RemotePayload) != "remote" {
		t.Fatalf("conflicts=%+v", conflicts)
	}
	if err := serviceA.ResolveConflict(ctx, "snippet", true); err != nil {
		t.Fatalf("resolve conflict: %v", err)
	}
	if got := serviceA.ListConflicts(); len(got) != 0 {
		t.Fatalf("conflicts remain: %+v", got)
	}

	if err := serviceA.SetAllowedClasses(ctx, []coresync.DataClass{coresync.InputMethod, coresync.LearningData, coresync.Snippets}); err != nil {
		t.Fatalf("set allowlist: %v", err)
	}
	if got := txA.Plan().AllowedClasses(); len(got) != 3 || got[2] != coresync.Snippets {
		t.Fatalf("allowlist=%v", got)
	}

	if err := serviceA.RemoveDevice(ctx, "device-b"); err != nil {
		t.Fatalf("remove device: %v", err)
	}
	devices, err = serviceA.ListDevices(ctx)
	if err != nil || len(devices) != 1 || !devices[0].Current {
		t.Fatalf("devices after revoke=%+v err=%v", devices, err)
	}
	if _, err := serviceB.SyncOnce(ctx); !errors.Is(err, coresync.ErrStoreDeviceRevoked) {
		t.Fatalf("revoked sync err=%v", err)
	}

	snapshot, result, err := serviceA.StatusSnapshot(ctx)
	if err != nil || result.State != host.StateReady || snapshot.DeviceFingerprint != boot.DeviceFingerprint {
		t.Fatalf("snapshot=%+v result=%+v err=%v", snapshot, result, err)
	}
	encoded, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{boot.RecoveryCode, "base", "local", "remote"} {
		if secret != "" && bytes.Contains(encoded, []byte(secret)) {
			t.Fatalf("status snapshot leaked sensitive value %q: %s", secret, encoded)
		}
	}
	audit, err := json.Marshal(serviceA.AuditSnapshot())
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{boot.RecoveryCode, "base", "local", "remote"} {
		if secret != "" && bytes.Contains(audit, []byte(secret)) {
			t.Fatalf("audit snapshot leaked sensitive value %q: %s", secret, audit)
		}
	}

	if err := txA.Close(); err != nil {
		t.Fatal(err)
	}
	txA, err = OpenDirTransport(ctx, DirTransportOptions{
		SyncDir: shared, PrivateDir: privateA, AccountID: "acct-service", DeviceID: "device-a", SecretStore: secretA,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer txA.Close()
	serviceA, err = NewSyncService(txA)
	if err != nil {
		t.Fatal(err)
	}
	if got := txA.Plan().AllowedClasses(); len(got) != 3 || got[2] != coresync.Snippets {
		t.Fatalf("persisted allowlist=%v", got)
	}
	if err := serviceA.SetAllowedClasses(ctx, []coresync.DataClass{}); err != nil {
		t.Fatalf("clear allowlist: %v", err)
	}
	if err := txA.Close(); err != nil {
		t.Fatal(err)
	}
	txA, err = OpenDirTransport(ctx, DirTransportOptions{
		SyncDir: shared, PrivateDir: privateA, AccountID: "acct-service", DeviceID: "device-a", SecretStore: secretA,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer txA.Close()
	if got := txA.Plan().AllowedClasses(); len(got) != 0 {
		t.Fatalf("empty allowlist was not persisted: %v", got)
	}
}
