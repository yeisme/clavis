package secrets

import (
	"crypto/ecdh"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	coresync "github.com/yeisme/clavis/pkg/core/sync"
)

func TestSyncKeyStoreUsesIndependentEncryptedFiles(t *testing.T) {
	dir := t.TempDir()
	store := NewSyncKeyStore(dir)
	value := "sync-test-value"
	if err := store.SaveKey(syncDeviceADKKey, value); err != nil {
		t.Fatalf("SaveKey: %v", err)
	}
	if got, err := NewSyncKeyStore(dir).ReadKey(syncDeviceADKKey); err != nil || got != value {
		t.Fatalf("ReadKey = %q, %v", got, err)
	}
	if filepath.Base(store.DataPath()) != syncSecretsFileName || filepath.Base(store.KeyPath()) != syncKeyFileName {
		t.Fatalf("sync paths = %q, %q", store.DataPath(), store.KeyPath())
	}
	if _, err := os.Stat(filepath.Join(dir, encryptedVaultFileName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("sync store created Vault data file: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, encryptedVaultKeyName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("sync store created Vault key file: %v", err)
	}
	if runtime.GOOS != "windows" {
		for _, path := range []string{store.DataPath(), store.KeyPath()} {
			info, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			if perm := info.Mode().Perm(); perm != 0o600 {
				t.Fatalf("%s mode = %04o, want 0600", filepath.Base(path), perm)
			}
		}
	}
	raw, err := os.ReadFile(store.DataPath())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), value) {
		t.Fatal("sync_secrets.enc contains plaintext secret")
	}
}

func TestMigrateSyncSecretsPreservesFingerprintAndRemovesLegacyKeys(t *testing.T) {
	dir := t.TempDir()
	legacy := NewFileStore(filepath.Join(dir, "ai-keys.toml"))
	target := NewSyncKeyStore(dir)
	values := testSyncIdentityValues(t)
	for _, key := range syncSecretKeys {
		if err := legacy.SaveKey(key, values[key]); err != nil {
			t.Fatalf("legacy SaveKey(%s): %v", key, err)
		}
	}
	if err := legacy.SaveKey("clavis.ai.test", "unrelated-test-key"); err != nil {
		t.Fatal(err)
	}
	wantFingerprint, err := syncIdentityFingerprint(values)
	if err != nil {
		t.Fatal(err)
	}
	if err := MigrateSyncSecrets(legacy, target); err != nil {
		t.Fatalf("MigrateSyncSecrets: %v", err)
	}

	gotValues, count, err := readSyncSecretSet(target)
	if err != nil || count != len(syncSecretKeys) {
		t.Fatalf("target values = %d, %v", count, err)
	}
	gotFingerprint, err := syncIdentityFingerprint(gotValues)
	if err != nil || gotFingerprint != wantFingerprint {
		t.Fatalf("fingerprint after migration = %q, %v, want %q", gotFingerprint, err, wantFingerprint)
	}
	for _, key := range syncSecretKeys {
		if _, err := legacy.ReadKey(key); !errors.Is(err, ErrSecretNotFound) {
			t.Fatalf("legacy key %s remains: %v", key, err)
		}
	}
	if got, err := legacy.ReadKey("clavis.ai.test"); err != nil || got != "unrelated-test-key" {
		t.Fatalf("unrelated legacy key = %q, %v", got, err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "ai-keys.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "clavis.sync.") {
		t.Fatalf("legacy file still contains sync keys: %s", string(raw))
	}
}

func TestMigrateSyncSecretsFailsClosedOnPartialLegacySet(t *testing.T) {
	dir := t.TempDir()
	legacy := NewFileStore(filepath.Join(dir, "ai-keys.toml"))
	target := NewSyncKeyStore(dir)
	values := testSyncIdentityValues(t)
	if err := legacy.SaveKey(syncDeviceEd25519Key, values[syncDeviceEd25519Key]); err != nil {
		t.Fatal(err)
	}
	if err := MigrateSyncSecrets(legacy, target); err == nil {
		t.Fatal("partial legacy identity unexpectedly migrated")
	}
	if _, err := target.ReadKey(syncDeviceEd25519Key); !errors.Is(err, ErrSecretNotFound) {
		t.Fatalf("partial migration created target identity: %v", err)
	}
	if got, err := legacy.ReadKey(syncDeviceEd25519Key); err != nil || got != values[syncDeviceEd25519Key] {
		t.Fatalf("partial migration changed legacy key: %q, %v", got, err)
	}
}

func TestSyncKeyStoreAlternatingInstancesRetainAllKeys(t *testing.T) {
	dir := t.TempDir()
	first := NewSyncKeyStore(dir)
	second := NewSyncKeyStore(dir)
	values := testSyncIdentityValues(t)
	for i, key := range syncSecretKeys {
		store := first
		if i%2 == 1 {
			store = second
		}
		if err := store.SaveKey(key, values[key]); err != nil {
			t.Fatalf("SaveKey(%s): %v", key, err)
		}
	}
	for _, store := range []*EncryptedVaultStore{first, second, NewSyncKeyStore(dir)} {
		for _, key := range syncSecretKeys {
			if got, err := store.ReadKey(key); err != nil || got != values[key] {
				t.Fatalf("store %p ReadKey(%s) = %q, %v", store, key, got, err)
			}
		}
	}
}

func TestSyncMigrationErrorsDoNotContainSecretValues(t *testing.T) {
	dir := t.TempDir()
	legacy := NewFileStore(filepath.Join(dir, "ai-keys.toml"))
	secret := "SYNC-TEST-SENTINEL-DO-NOT-LOG"
	for _, key := range syncSecretKeys {
		if err := legacy.SaveKey(key, secret); err != nil {
			t.Fatal(err)
		}
	}
	err := MigrateSyncSecrets(legacy, NewSyncKeyStore(dir))
	if err == nil || strings.Contains(err.Error(), secret) {
		t.Fatalf("migration error = %v, contains secret or unexpectedly succeeded", err)
	}
}

func testSyncIdentityValues(t *testing.T) map[string]string {
	t.Helper()
	_, ed, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	x, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	encode := func(value []byte) string {
		return base64.StdEncoding.EncodeToString(value)
	}
	credential := make([]byte, 32)
	adk := make([]byte, 32)
	if _, err := rand.Read(credential); err != nil {
		t.Fatal(err)
	}
	if _, err := rand.Read(adk); err != nil {
		t.Fatal(err)
	}
	return map[string]string{
		syncDeviceEd25519Key:     encode(ed),
		syncDeviceX25519Key:      encode(x.Bytes()),
		syncAccountCredentialKey: encode(credential),
		syncDeviceADKKey:         encode(adk),
	}
}

var _ coresync.SecretStore = (*EncryptedVaultStore)(nil)
