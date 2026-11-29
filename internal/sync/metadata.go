package sync

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	coresync "github.com/yeisme/clavis/pkg/core/sync"
	"github.com/yeisme/clavis/pkg/core/taxonomy"
)

// SyncMetadataSchemaV6 is the app metadata schema carried by the sync
// protocol. It is deliberately independent from the encrypted envelope
// protocol version. Schema v6 contains Pocket and Tag metadata only.
const SyncMetadataSchemaV6 uint16 = 6

// SchemaV6 and SyncMetadataSchemaVersion keep the schema name discoverable to
// callers that already use the shorter storage-version vocabulary.
const (
	SchemaV6                  = SyncMetadataSchemaV6
	SyncMetadataSchemaVersion = SyncMetadataSchemaV6
)

const (
	MetadataKindPocket       = "pocket"
	MetadataKindTag          = "tag"
	maxSyncMetadataBytes     = 64 * 1024
	maxSyncMetadataTextRunes = 256
)

var (
	ErrMetadataInvalid   = errors.New("sync: invalid pocket/tag metadata")
	ErrMetadataForbidden = errors.New("sync: media and vault fields are forbidden in sync metadata")
	ErrMetadataTooLarge  = errors.New("sync: metadata payload is too large")
)

// PocketTagMetadata is the only Schema v6 metadata shape accepted by the
// shared-directory transport. It contains identifiers and display metadata,
// never file paths, media bytes, OCR payloads, or secret material.
type PocketTagMetadata struct {
	SchemaVersion uint16    `json:"schemaVersion"`
	Kind          string    `json:"kind"`
	ID            string    `json:"id"`
	Name          string    `json:"name,omitempty"`
	Color         string    `json:"color,omitempty"`
	PocketID      string    `json:"pocketId,omitempty"`
	Tags          []string  `json:"tags,omitempty"`
	IsArchived    bool      `json:"isArchived,omitempty"`
	UpdatedAt     time.Time `json:"updatedAt"`
}

// PocketMetadata and TagMetadata are descriptive aliases for callers that
// prefer a kind-specific name while retaining one wire representation.
type PocketMetadata = PocketTagMetadata
type TagMetadata = PocketTagMetadata
type PocketTagSyncMetadata = PocketTagMetadata

func validatePocketTagMetadata(metadata PocketTagMetadata) (PocketTagMetadata, error) {
	if metadata.SchemaVersion == 0 {
		metadata.SchemaVersion = SyncMetadataSchemaV6
	}
	if metadata.SchemaVersion != SyncMetadataSchemaV6 {
		return PocketTagMetadata{}, fmt.Errorf("%w: schema version %d", ErrMetadataInvalid, metadata.SchemaVersion)
	}
	metadata.Kind = strings.ToLower(strings.TrimSpace(metadata.Kind))
	if metadata.Kind != MetadataKindPocket && metadata.Kind != MetadataKindTag {
		return PocketTagMetadata{}, fmt.Errorf("%w: kind %q", ErrMetadataInvalid, metadata.Kind)
	}
	metadata.ID = strings.TrimSpace(metadata.ID)
	metadata.Name = strings.TrimSpace(metadata.Name)
	metadata.Color = strings.TrimSpace(metadata.Color)
	metadata.PocketID = strings.TrimSpace(metadata.PocketID)
	if metadata.ID == "" || len([]rune(metadata.ID)) > maxSyncMetadataTextRunes {
		return PocketTagMetadata{}, fmt.Errorf("%w: id", ErrMetadataInvalid)
	}
	if len([]rune(metadata.Name)) > maxSyncMetadataTextRunes || len([]rune(metadata.Color)) > maxSyncMetadataTextRunes || len([]rune(metadata.PocketID)) > maxSyncMetadataTextRunes {
		return PocketTagMetadata{}, fmt.Errorf("%w: text field too long", ErrMetadataInvalid)
	}
	metadata.Tags = taxonomy.NormalizeTags(metadata.Tags)
	for _, tag := range metadata.Tags {
		if err := taxonomy.ValidateSafeMetadataTag(tag); err != nil {
			return PocketTagMetadata{}, fmt.Errorf("%w: %v", ErrMetadataInvalid, err)
		}
	}
	if metadata.Kind == MetadataKindPocket && metadata.PocketID != "" {
		return PocketTagMetadata{}, fmt.Errorf("%w: pocket cannot reference a pocket", ErrMetadataInvalid)
	}
	if metadata.Kind == MetadataKindTag && metadata.PocketID == "" && len(metadata.Tags) == 0 {
		return PocketTagMetadata{}, fmt.Errorf("%w: tag metadata has no tag", ErrMetadataInvalid)
	}
	if metadata.UpdatedAt.IsZero() {
		metadata.UpdatedAt = time.Now().UTC()
	} else {
		metadata.UpdatedAt = metadata.UpdatedAt.UTC()
	}
	return metadata, nil
}

// MarshalPocketTagMetadata validates and serializes the small metadata record.
func MarshalPocketTagMetadata(metadata PocketTagMetadata) ([]byte, error) {
	metadata, err := validatePocketTagMetadata(metadata)
	if err != nil {
		return nil, err
	}
	raw, err := json.Marshal(metadata)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrMetadataInvalid, err)
	}
	if len(raw) > maxSyncMetadataBytes {
		return nil, ErrMetadataTooLarge
	}
	return raw, nil
}

// ParsePocketTagMetadata accepts only the Schema v6 shape and rejects unknown
// fields that would turn the metadata channel into a media or secret tunnel.
func ParsePocketTagMetadata(raw []byte) (PocketTagMetadata, error) {
	if len(raw) > maxSyncMetadataBytes {
		return PocketTagMetadata{}, ErrMetadataTooLarge
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return PocketTagMetadata{}, fmt.Errorf("%w: %v", ErrMetadataInvalid, err)
	}
	for key := range fields {
		switch strings.ToLower(strings.TrimSpace(key)) {
		case "schemaversion", "kind", "id", "name", "color", "pocketid", "tags", "isarchived", "updatedat":
			continue
		case "path", "file", "data", "content", "filepath", "file_path", "thumbpath", "thumb_path", "mime", "width", "height", "durationms", "duration_ms", "bytesize", "byte_size", "mediabytes", "media_bytes", "ocrtext", "ocr_text", "ciphertext", "password", "secret", "secretref", "secret_ref", "vault", "keymanager", "key_manager":
			return PocketTagMetadata{}, ErrMetadataForbidden
		default:
			return PocketTagMetadata{}, fmt.Errorf("%w: unknown field %q", ErrMetadataInvalid, key)
		}
	}
	var metadata PocketTagMetadata
	if err := json.Unmarshal(raw, &metadata); err != nil {
		return PocketTagMetadata{}, fmt.Errorf("%w: %v", ErrMetadataInvalid, err)
	}
	return validatePocketTagMetadata(metadata)
}

// UploadPocketTagMetadata encrypts and publishes a Schema v6 metadata record.
// ConfigBaseline remains an explicit allowlist choice, so metadata cannot
// silently broaden a user's sync scope.
func (t *DirTransport) UploadPocketTagMetadata(ctx context.Context, objectID string, version uint64, metadata PocketTagMetadata) error {
	raw, err := MarshalPocketTagMetadata(metadata)
	if err != nil {
		return err
	}
	return t.UploadMetadata(ctx, objectID, version, raw)
}

// UploadMetadata is the generic validated Schema v6 metadata entry point.
func (t *DirTransport) UploadMetadata(ctx context.Context, objectID string, version uint64, raw []byte) error {
	if _, err := ParsePocketTagMetadata(raw); err != nil {
		return err
	}
	return t.Upload(ctx, coresync.ConfigBaseline, objectID, version, bytes.Clone(raw))
}
