package secrets

import (
	"crypto/ecdh"
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"

	coresync "github.com/yeisme/clavis/pkg/core/sync"
)

const (
	syncSecretsFileName = "sync_secrets.enc"
	syncKeyFileName     = "sync.key"

	syncDeviceEd25519Key     = "clavis.sync.device.ed25519"
	syncDeviceX25519Key      = "clavis.sync.device.x25519"
	syncAccountCredentialKey = "clavis.sync.account.credential"
	syncDeviceADKKey         = "clavis.sync.adk.v1"
)

var syncSecretKeys = []string{
	syncDeviceEd25519Key,
	syncDeviceX25519Key,
	syncAccountCredentialKey,
	syncDeviceADKKey,
}

// NewSyncKeyStore returns the independent encrypted store used by sync device
// identity and ADK material. It deliberately has no Vault keychain fallback.
func NewSyncKeyStore(dir string) *EncryptedVaultStore {
	return NewEncryptedVaultStoreWithFiles(dir, syncSecretsFileName, syncKeyFileName)
}

var _ coresync.SecretStore = (*EncryptedVaultStore)(nil)

// MigrateSyncSecrets moves a complete legacy sync identity out of ai-keys.toml
// before the sync core is allowed to call LoadOrCreateDeviceIdentity. Missing
// legacy keys mean a clean first run. Any partial legacy or target set fails
// closed so a new device identity can never replace an existing one.
func MigrateSyncSecrets(legacy *FileStore, target coresync.SecretStore) error {
	if legacy == nil || target == nil {
		return errors.New("sync keystore: legacy and target stores are required")
	}
	legacyValues, legacyCount, err := readSyncSecretSet(legacy)
	if err != nil {
		return fmt.Errorf("sync keystore: read legacy identity: %w", err)
	}
	targetValues, targetCount, err := readSyncSecretSet(target)
	if err != nil {
		return fmt.Errorf("sync keystore: read encrypted identity: %w", err)
	}

	switch {
	case legacyCount == 0 && targetCount == 0:
		return nil
	case legacyCount == 0 && targetCount == len(syncSecretKeys):
		if _, err := syncIdentityFingerprint(targetValues); err != nil {
			return fmt.Errorf("sync keystore: encrypted identity is invalid: %w", err)
		}
		return nil
	case legacyCount == 0:
		return fmt.Errorf("sync keystore: encrypted identity is incomplete (%d of %d keys)", targetCount, len(syncSecretKeys))
	case legacyCount != len(syncSecretKeys):
		return fmt.Errorf("sync keystore: legacy identity is incomplete (%d of %d keys)", legacyCount, len(syncSecretKeys))
	}

	legacyFingerprint, err := syncIdentityFingerprint(legacyValues)
	if err != nil {
		return fmt.Errorf("sync keystore: legacy identity is invalid: %w", err)
	}
	targetCreated := false
	if targetCount == len(syncSecretKeys) {
		targetFingerprint, targetErr := syncIdentityFingerprint(targetValues)
		if targetErr != nil {
			return fmt.Errorf("sync keystore: encrypted identity is invalid: %w", targetErr)
		}
		if targetFingerprint != legacyFingerprint {
			return errors.New("sync keystore: legacy and encrypted device identities differ")
		}
		for _, key := range syncSecretKeys {
			if targetValues[key] != legacyValues[key] {
				return errors.New("sync keystore: legacy and encrypted identity records differ")
			}
		}
	} else if targetCount != 0 {
		return fmt.Errorf("sync keystore: encrypted identity is incomplete (%d of %d keys)", targetCount, len(syncSecretKeys))
	} else {
		if err := saveSyncSecretSet(target, legacyValues); err != nil {
			cleanupSyncSecretSet(target)
			return fmt.Errorf("sync keystore: write encrypted identity: %w", err)
		}
		targetCreated = true
		targetValues, targetCount, err = readSyncSecretSet(target)
		if err != nil || targetCount != len(syncSecretKeys) {
			cleanupSyncSecretSet(target)
			if err != nil {
				return fmt.Errorf("sync keystore: verify encrypted identity: %w", err)
			}
			return errors.New("sync keystore: encrypted identity is incomplete after write")
		}
		targetFingerprint, targetErr := syncIdentityFingerprint(targetValues)
		if targetErr != nil || targetFingerprint != legacyFingerprint {
			cleanupSyncSecretSet(target)
			if targetErr != nil {
				return fmt.Errorf("sync keystore: verify encrypted device identity: %w", targetErr)
			}
			return errors.New("sync keystore: device fingerprint changed during migration")
		}
	}

	deleted := make([]string, 0, len(syncSecretKeys))
	for _, key := range syncSecretKeys {
		if err := legacy.DeleteKey(key); err != nil {
			for _, restored := range deleted {
				_ = legacy.SaveKey(restored, legacyValues[restored])
			}
			if targetCreated {
				for _, targetKey := range syncSecretKeys {
					_ = target.DeleteKey(targetKey)
				}
			}
			return fmt.Errorf("sync keystore: remove legacy identity: %w", err)
		}
		deleted = append(deleted, key)
	}
	return nil
}

func readSyncSecretSet(store coresync.SecretStore) (map[string]string, int, error) {
	values := make(map[string]string, len(syncSecretKeys))
	for _, key := range syncSecretKeys {
		value, err := store.ReadKey(key)
		if err != nil {
			if isMissingSyncSecret(err) {
				continue
			}
			return nil, 0, err
		}
		if strings.TrimSpace(value) == "" {
			return nil, 0, errors.New("empty sync identity value")
		}
		values[key] = value
	}
	return values, len(values), nil
}

func saveSyncSecretSet(store coresync.SecretStore, values map[string]string) error {
	for _, key := range syncSecretKeys {
		if err := store.SaveKey(key, values[key]); err != nil {
			return err
		}
	}
	return nil
}

func cleanupSyncSecretSet(store coresync.SecretStore) {
	for _, key := range syncSecretKeys {
		_ = store.DeleteKey(key)
	}
}

func isMissingSyncSecret(err error) bool {
	return errors.Is(err, ErrSecretNotFound) || errors.Is(err, coresync.ErrSecretNotFound)
}

func syncIdentityFingerprint(values map[string]string) (string, error) {
	ed, err := decodeSyncIdentityValue(syncDeviceEd25519Key, values[syncDeviceEd25519Key], ed25519.PrivateKeySize)
	if err != nil {
		return "", err
	}
	if _, err := decodeSyncIdentityValue(syncDeviceX25519Key, values[syncDeviceX25519Key], 32); err != nil {
		return "", err
	}
	if _, err := decodeSyncIdentityValue(syncAccountCredentialKey, values[syncAccountCredentialKey], 32); err != nil {
		return "", err
	}
	if _, err := decodeSyncIdentityValue(syncDeviceADKKey, values[syncDeviceADKKey], 32); err != nil {
		return "", err
	}
	publicKey, ok := ed25519.PrivateKey(ed).Public().(ed25519.PublicKey)
	if !ok {
		return "", errors.New("invalid Ed25519 private key")
	}
	return coresync.PairingFingerprint(publicKey), nil
}

func decodeSyncIdentityValue(name, value string, size int) ([]byte, error) {
	decoded, err := base64.StdEncoding.DecodeString(value)
	if err != nil || len(decoded) != size {
		return nil, fmt.Errorf("invalid %s", name)
	}
	if name == syncDeviceX25519Key {
		if _, err := ecdh.X25519().NewPrivateKey(decoded); err != nil {
			return nil, fmt.Errorf("invalid %s", name)
		}
	}
	return decoded, nil
}
