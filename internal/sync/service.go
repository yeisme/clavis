package sync

import (
	"context"
	"crypto/ed25519"
	"errors"
	"time"

	"github.com/yeisme/clavis/pkg/core/host"
	coresync "github.com/yeisme/clavis/pkg/core/sync"
)

var ErrSyncServiceNil = errors.New("sync: service is not configured")

// SyncService is the GUI-facing facade over a single DirTransport. The
// transport owns the serialization lock, so every mutating method here is
// safe to call from UI actions while StatusSnapshot and list methods return
// detached values suitable for lock-free rendering.
type SyncService struct {
	transport *DirTransport
}

// NewSyncService validates and wraps a directory transport.
func NewSyncService(transport *DirTransport) (*SyncService, error) {
	if transport == nil {
		return nil, ErrSyncServiceNil
	}
	return &SyncService{transport: transport}, nil
}

// WrapSyncService is a convenience constructor for callers that already
// validated the transport and prefer a nil-safe facade value.
func WrapSyncService(transport *DirTransport) *SyncService {
	if transport == nil {
		return nil
	}
	return &SyncService{transport: transport}
}

func (s *SyncService) valid() error {
	if s == nil || s.transport == nil {
		return ErrSyncServiceNil
	}
	return nil
}

// BootstrapAccount initializes the local account and returns the recovery
// code exactly once to the caller together with the device fingerprint.
func (s *SyncService) BootstrapAccount(ctx context.Context) (BootstrapResult, error) {
	if err := s.valid(); err != nil {
		return BootstrapResult{}, err
	}
	return s.transport.BootstrapAccountWithFingerprint(ctx)
}

func (s *SyncService) CreatePairingBundle(ctx context.Context, peerDevice string, peerEdPub ed25519.PublicKey, peerXPub []byte, now time.Time) (coresync.PairingBundle, error) {
	if err := s.valid(); err != nil {
		return coresync.PairingBundle{}, err
	}
	return s.transport.CreatePairingBundle(ctx, peerDevice, peerEdPub, peerXPub, now)
}

func (s *SyncService) AcceptPairingTicket(ctx context.Context, ticket coresync.PairingTicket, shortCode, authorizerFingerprint, recoveryCode string, now time.Time) error {
	if err := s.valid(); err != nil {
		return err
	}
	return s.transport.AcceptPairingTicket(ctx, ticket, shortCode, authorizerFingerprint, recoveryCode, now)
}

// RescueWithRecoveryCode joins a brand-new local replica when no paired
// device is available to issue a one-time pairing ticket.
func (s *SyncService) RescueWithRecoveryCode(ctx context.Context, recoveryCode string) error {
	if err := s.valid(); err != nil {
		return err
	}
	return s.transport.RescueWithRecoveryCode(ctx, recoveryCode)
}

// UploadPocketTagMetadata publishes one validated Schema v6 metadata record.
func (s *SyncService) UploadPocketTagMetadata(ctx context.Context, objectID string, version uint64, metadata PocketTagMetadata) error {
	if err := s.valid(); err != nil {
		return err
	}
	return s.transport.UploadPocketTagMetadata(ctx, objectID, version, metadata)
}

func (s *SyncService) ListDevices(contexts ...context.Context) ([]DeviceInfo, error) {
	if err := s.valid(); err != nil {
		return nil, err
	}
	return s.transport.ListDevices(contexts...)
}

func (s *SyncService) RemoveDevice(ctx context.Context, deviceID string) error {
	if err := s.valid(); err != nil {
		return err
	}
	return s.transport.RemoveDevice(ctx, deviceID)
}

// ListConflicts returns a detached copy of the local conflict entries. It is
// intentionally separate from StatusSnapshot because payloads are useful for
// an explicit user resolution but are never status or audit material.
func (s *SyncService) ListConflicts(_ ...context.Context) []coresync.ConflictEntry {
	if s == nil || s.transport == nil {
		return nil
	}
	return s.transport.ListConflicts()
}

func (s *SyncService) AuditSnapshot() []coresync.AuditEvent {
	if s == nil || s.transport == nil {
		return nil
	}
	return s.transport.AuditSnapshot()
}

func (s *SyncService) ResolveConflict(ctx context.Context, objectID string, keepLocal bool) error {
	if err := s.valid(); err != nil {
		return err
	}
	return s.transport.ResolveConflict(ctx, objectID, keepLocal)
}

func (s *SyncService) SetAllowedClasses(ctx context.Context, classes []coresync.DataClass) error {
	if err := s.valid(); err != nil {
		return err
	}
	return s.transport.SetAllowedClasses(ctx, classes)
}

func (s *SyncService) SetSyncPlan(ctx context.Context, plan coresync.SyncPlan) error {
	if err := s.valid(); err != nil {
		return err
	}
	return s.transport.SetSyncPlan(ctx, plan)
}

func (s *SyncService) SetClassEnabled(ctx context.Context, class coresync.DataClass, enabled bool) error {
	if err := s.valid(); err != nil {
		return err
	}
	return s.transport.SetClassEnabled(ctx, class, enabled)
}

func (s *SyncService) SyncOnce(ctx context.Context) (DirSyncReport, error) {
	if err := s.valid(); err != nil {
		return DirSyncReport{}, err
	}
	return s.transport.SyncOnce(ctx)
}

func (s *SyncService) StatusSnapshot(ctx context.Context) (coresync.StatusSnapshot, host.OperationResult, error) {
	if err := s.valid(); err != nil {
		return coresync.StatusSnapshot{AllowedClasses: coresync.Phase1SyncPlan().AllowedClasses()}, host.OperationResult{State: host.StateUnknown, Code: "state_unavailable", ObservedAt: time.Now().UTC()}, err
	}
	return s.transport.StatusSnapshot(ctx)
}

func (s *SyncService) Plan() coresync.SyncPlan {
	if s == nil || s.transport == nil {
		return coresync.SyncPlan{}
	}
	return s.transport.Plan()
}

func (s *SyncService) DeviceFingerprint() string {
	if s == nil || s.transport == nil {
		return ""
	}
	return s.transport.DeviceFingerprint()
}

func (s *SyncService) SyncPlan() coresync.SyncPlan { return s.Plan() }

func (s *SyncService) Close() error {
	if s == nil || s.transport == nil {
		return nil
	}
	return s.transport.Close()
}
