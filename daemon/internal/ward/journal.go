package ward

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

var ErrInvalidJournalRecord = errors.New("invalid handoff journal record")

var ErrJournalRecordNotFound = errors.New("handoff journal record not found")

type HandoffJournalOutcome string

const (
	HandoffCompleted HandoffJournalOutcome = "completed"
	HandoffCanceled  HandoffJournalOutcome = "canceled"
	HandoffFailed    HandoffJournalOutcome = "failed"
	HandoffLoss      HandoffJournalOutcome = "loss"
)

var AllHandoffJournalOutcomes = []HandoffJournalOutcome{
	HandoffCompleted, HandoffCanceled, HandoffFailed, HandoffLoss,
}

func (o HandoffJournalOutcome) valid() bool {
	switch o {
	case HandoffCompleted, HandoffCanceled, HandoffFailed, HandoffLoss:
		return true
	default:
		return false
	}
}

type HandoffJournalLease struct {
	AuthIdentityID domain.AuthIdentityID `json:"auth_identity_id"`
	Holder         domain.InvocationID   `json:"holder"`
	Fence          int64                 `json:"fence"`
	AcquiredAt     time.Time             `json:"acquired_at"`
	ExpiresAt      time.Time             `json:"expires_at"`
}

type HandoffJournalReadHold struct {
	AuthIdentityID domain.AuthIdentityID `json:"auth_identity_id"`
	Holder         domain.InvocationID   `json:"holder"`
	AcquiredAt     time.Time             `json:"acquired_at"`
	ExpiresAt      time.Time             `json:"expires_at"`
}

type HandoffJournalState struct {
	ConfigRootFingerprint     string `json:"config_root_fingerprint"`
	ContinuityFingerprint     string `json:"continuity_fingerprint"`
	SessionScratchFingerprint string `json:"session_scratch_fingerprint"`
	ConfigRootTarget          string `json:"config_root_target"`
	ContinuityTarget          string `json:"continuity_target"`
	SessionScratchTarget      string `json:"session_scratch_target"`
	ConfigRootReadOnly        bool   `json:"config_root_read_only"`
	ContinuityReadOnly        bool   `json:"continuity_read_only"`
	SessionScratchReadOnly    bool   `json:"session_scratch_read_only"`
	ConfigRootDigest          string `json:"config_root_digest"`
	ContinuityDigest          string `json:"continuity_digest"`
	SessionScratchDigest      string `json:"session_scratch_digest"`
	PromptFingerprint         string `json:"prompt_fingerprint,omitempty"`
	PromptDigest              string `json:"prompt_digest,omitempty"`
	InputsFingerprint         string `json:"inputs_fingerprint,omitempty"`
	InputsDigest              string `json:"inputs_digest,omitempty"`
}

func (s HandoffJournalState) validate() error {
	if (s.PromptFingerprint == "") != (s.PromptDigest == "") ||
		(s.PromptDigest != "" && !sha256HexPattern.MatchString(s.PromptDigest)) {
		return errors.New("handoff journal prompt binding is invalid")
	}
	if (s.InputsFingerprint == "") != (s.InputsDigest == "") ||
		(s.InputsDigest != "" && !sha256HexPattern.MatchString(s.InputsDigest)) {
		return errors.New("handoff journal input binding is invalid")
	}
	if s.ConfigRootFingerprint == "" || s.ContinuityFingerprint == "" ||
		s.SessionScratchFingerprint == "" {
		return errors.New("handoff journal state fingerprints are required")
	}
	if s.ConfigRootTarget != ClaudeConfigRootTarget ||
		s.ContinuityTarget != ClaudeContinuityTarget ||
		s.SessionScratchTarget != ClaudeSessionScratchTarget ||
		!s.ConfigRootReadOnly || s.ContinuityReadOnly || s.SessionScratchReadOnly {
		return errors.New("handoff journal state mount topology is invalid")
	}
	for _, digest := range []string{
		s.ConfigRootDigest, s.ContinuityDigest, s.SessionScratchDigest,
	} {
		if !sha256HexPattern.MatchString(digest) {
			return errors.New("handoff journal state manifest digest is invalid")
		}
	}
	return nil
}

type HandoffJournalInstructions struct {
	CompositionVersion       string `json:"composition_version"`
	HostDigest               string `json:"host_digest"`
	RepositoryManifestDigest string `json:"repository_manifest_digest"`
	BundleDigest             string `json:"bundle_digest"`
}

func (i HandoffJournalInstructions) validate() error {
	if i.CompositionVersion != instructionCompositionVersion {
		return errors.New("handoff journal instruction composition version is invalid")
	}
	if i.HostDigest != instructionSourceAbsent &&
		!sha256HexPattern.MatchString(i.HostDigest) {
		return errors.New("handoff journal host-instruction digest is invalid")
	}
	if !sha256HexPattern.MatchString(i.RepositoryManifestDigest) ||
		!sha256HexPattern.MatchString(i.BundleDigest) {
		return errors.New("handoff journal instruction bundle digest is invalid")
	}
	return nil
}

type HandoffJournalRecord struct {
	RunID                      string                      `json:"run_id"`
	OwnershipToken             string                      `json:"ownership_token"`
	SpecDigest                 string                      `json:"spec_digest"`
	ObservedBaseSHA            string                      `json:"observed_base_sha"`
	CredentialPreDigest        string                      `json:"credential_pre_digest"`
	WriterComplete             bool                        `json:"writer_complete"`
	CancellationRequested      bool                        `json:"cancellation_requested"`
	WriterFailureStatus        *int                        `json:"writer_failure_status"`
	WriterMemoryLimitKill      bool                        `json:"writer_memory_limit_kill,omitempty"`
	FailureEvidenceDigest      string                      `json:"failure_evidence_digest,omitempty"`
	FailureEvidenceUnavailable bool                        `json:"failure_evidence_unavailable,omitempty"`
	State                      *HandoffJournalState        `json:"state"`
	Instructions               *HandoffJournalInstructions `json:"instructions"`
	Lease                      *HandoffJournalLease        `json:"lease"`
	ReadHold                   *HandoffJournalReadHold     `json:"read_hold,omitempty"`
	ExportDir                  string                      `json:"export_dir"`
	Outcome                    *HandoffJournalOutcome      `json:"outcome"`
	OpenedAt                   time.Time                   `json:"opened_at"`
}

var ownershipTokenPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)

func (r HandoffJournalRecord) Validate() error {
	if r.FailureEvidenceDigest != "" || r.FailureEvidenceUnavailable {
		if r.WriterFailureStatus == nil || (r.FailureEvidenceDigest != "" &&
			(r.FailureEvidenceUnavailable || !contentaddr.Valid(r.FailureEvidenceDigest))) {
			return fmt.Errorf("%w: invalid failure evidence disposition", ErrInvalidJournalRecord)
		}
	}
	if !runIDPattern.MatchString(r.RunID) {
		return fmt.Errorf("%w: journal record run id does not match %s", ErrInvalidJournalRecord, runIDPattern)
	}
	if !ownershipTokenPattern.MatchString(r.OwnershipToken) {
		return fmt.Errorf("%w: journal record ownership token is not a 16-byte lowercase hex value", ErrInvalidJournalRecord)
	}
	if !sha256HexPattern.MatchString(r.SpecDigest) {
		return fmt.Errorf("%w: journal record spec digest is not a sha256 hex value", ErrInvalidJournalRecord)
	}
	if r.ObservedBaseSHA != "" && !commitSHAPattern.MatchString(r.ObservedBaseSHA) {
		return fmt.Errorf("%w: journal record observed base is not a full lowercase commit SHA", ErrInvalidJournalRecord)
	}
	if r.CredentialPreDigest != "" && !sha256HexPattern.MatchString(r.CredentialPreDigest) {
		return fmt.Errorf("%w: journal record credential pre-digest is not a sha256 hex value", ErrInvalidJournalRecord)
	}
	if r.WriterFailureStatus != nil {
		if *r.WriterFailureStatus < 1 || *r.WriterFailureStatus > 255 {
			return fmt.Errorf("%w: writer failure status %d is outside 1..255",
				ErrInvalidJournalRecord, *r.WriterFailureStatus)
		}
		if r.WriterComplete {
			return fmt.Errorf("%w: writer cannot be both complete and failed",
				ErrInvalidJournalRecord)
		}
	}
	if r.State != nil {
		if err := r.State.validate(); err != nil {
			return fmt.Errorf("%w: %w", ErrInvalidJournalRecord, err)
		}
	}
	if r.Instructions != nil {
		if err := r.Instructions.validate(); err != nil {
			return fmt.Errorf("%w: %w", ErrInvalidJournalRecord, err)
		}
	}
	if r.Outcome != nil && *r.Outcome == HandoffCanceled && !r.CancellationRequested {
		return fmt.Errorf("%w: canceled record carries no cancellation intent",
			ErrInvalidJournalRecord)
	}
	if r.Outcome != nil && r.CancellationRequested && *r.Outcome != HandoffCanceled {
		return fmt.Errorf("%w: cancellation intent closed as %q",
			ErrInvalidJournalRecord, *r.Outcome)
	}
	if r.Lease != nil {
		if r.Lease.AuthIdentityID == "" || r.Lease.Holder == "" {
			return fmt.Errorf("%w: journal record lease does not name an identity and holder", ErrInvalidJournalRecord)
		}
		if r.Lease.Fence < 1 {
			return fmt.Errorf("%w: journal record lease fence %d is not positive", ErrInvalidJournalRecord, r.Lease.Fence)
		}
		if r.Lease.AcquiredAt.IsZero() || r.Lease.ExpiresAt.IsZero() {
			return fmt.Errorf("%w: journal record lease window is missing", ErrInvalidJournalRecord)
		}
		if !r.Lease.ExpiresAt.After(r.Lease.AcquiredAt) {
			return fmt.Errorf("%w: journal record lease window expires at %s, not after its acquisition %s",
				ErrInvalidJournalRecord, r.Lease.ExpiresAt, r.Lease.AcquiredAt)
		}
	}
	if r.ReadHold != nil {
		if r.Lease != nil {
			return fmt.Errorf("%w: journal record carries both a lease and a read hold", ErrInvalidJournalRecord)
		}
		if r.ReadHold.AuthIdentityID == "" || r.ReadHold.Holder == "" {
			return fmt.Errorf("%w: journal record read hold does not name an identity and holder", ErrInvalidJournalRecord)
		}
		if r.ReadHold.AcquiredAt.IsZero() || !r.ReadHold.ExpiresAt.After(r.ReadHold.AcquiredAt) {
			return fmt.Errorf("%w: journal record read hold window is invalid", ErrInvalidJournalRecord)
		}
	}
	if r.ExportDir != "" && !filepath.IsAbs(r.ExportDir) {
		return fmt.Errorf("%w: journal record export dir is not an absolute path", ErrInvalidJournalRecord)
	}
	if r.Outcome != nil && !r.Outcome.valid() {
		return fmt.Errorf("%w: journal record outcome %q is not one of %v", ErrInvalidJournalRecord, *r.Outcome, AllHandoffJournalOutcomes)
	}
	if r.OpenedAt.IsZero() {
		return fmt.Errorf("%w: journal record opened_at is missing", ErrInvalidJournalRecord)
	}
	return nil
}

type HandoffJournal interface {
	Begin(ctx context.Context, rec HandoffJournalRecord) error
	Get(ctx context.Context, runID string) (HandoffJournalRecord, error)
	MarkSeedObserved(ctx context.Context, runID, observedBaseSHA string) error
	MarkCredentialObserved(ctx context.Context, runID, preDigest string) error
	MarkStatePrepared(ctx context.Context, runID string, state HandoffJournalState) error
	MarkInstructionsPrepared(
		ctx context.Context,
		runID string,
		instructions HandoffJournalInstructions,
	) error
	MarkWriterComplete(ctx context.Context, runID string) error
	MarkCancellationRequested(ctx context.Context, runID string) error
	MarkWriterMemoryLimitKill(ctx context.Context, runID string) error
	MarkWriterFailed(ctx context.Context, runID string, status int) error
	MarkFailureEvidence(ctx context.Context, runID, digest string, unavailable bool) error
	MarkExportMaterialized(ctx context.Context, runID, exportDir string) error
	Close(ctx context.Context, runID string, outcome HandoffJournalOutcome) error
}

func (b *Backend) AuthenticateReleasedExport(ctx context.Context, runID, exportDir string) error {
	if b == nil || !b.initialized {
		return fmt.Errorf("%w: backend is not initialized", ErrInvalidConfig)
	}
	if b.cfg.Journal == nil {
		return fmt.Errorf("%w: handoff journal is required to authenticate released export",
			ErrInvalidJournalRecord)
	}
	rec, err := b.cfg.Journal.Get(ctx, runID)
	if err != nil {
		return fmt.Errorf("authenticate released export for %q: %w", runID, err)
	}
	if err := rec.Validate(); err != nil {
		return fmt.Errorf("authenticate released export for %q: %w", runID, err)
	}
	if rec.RunID != runID || rec.Outcome == nil || *rec.Outcome != HandoffCompleted ||
		rec.ExportDir == "" || rec.ExportDir != exportDir {
		return fmt.Errorf(
			"%w: released export for %q does not match its closed completed journal record",
			ErrInvalidJournalRecord, runID)
	}
	return nil
}

func (b *Backend) HandoffStarted(ctx context.Context, runID string) (bool, error) {
	if b == nil || !b.initialized {
		return false, fmt.Errorf("%w: backend is not initialized", ErrInvalidConfig)
	}
	if b.cfg.Journal == nil {
		return false, fmt.Errorf("%w: handoff journal is required", ErrInvalidConfig)
	}
	rec, err := b.cfg.Journal.Get(ctx, runID)
	switch {
	case errors.Is(err, ErrJournalRecordNotFound):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("inspect handoff journal for %q: %w", runID, err)
	}
	if err := rec.Validate(); err != nil {
		return false, err
	}
	if rec.RunID != runID {
		return false, fmt.Errorf("%w: journal returned record for run %q, asked for %q",
			ErrInvalidJournalRecord, rec.RunID, runID)
	}
	return true, nil
}

func (b *Backend) HandoffQuiescent(ctx context.Context, runID string) error {
	if b == nil || !b.initialized || b.cfg.Journal == nil {
		return ErrInvalidConfig
	}
	record, err := b.cfg.Journal.Get(ctx, runID)
	if err != nil {
		return err
	}
	if err := record.Validate(); err != nil {
		return err
	}
	if record.RunID != runID || record.Outcome == nil {
		return fmt.Errorf("%w: handoff has no closed teardown record", ErrInvalidJournalRecord)
	}
	return b.auditRunAbsent(ctx, Label{Key: ownershipLabelKey, Value: record.OwnershipToken})
}

func (b *Backend) RequestCancellation(ctx context.Context, runID string) error {
	if b == nil || !b.initialized {
		return fmt.Errorf("%w: backend is not initialized", ErrInvalidConfig)
	}
	if b.cfg.Journal == nil {
		return fmt.Errorf("%w: handoff journal is required", ErrInvalidConfig)
	}
	if err := b.cfg.Journal.MarkCancellationRequested(ctx, runID); err != nil {
		rec, readErr := b.cfg.Journal.Get(ctx, runID)
		if readErr == nil && rec.RunID == runID && rec.Validate() == nil && rec.CancellationRequested {
			return nil
		}
		return fmt.Errorf("request cancellation for %q: %w", runID, errors.Join(err, readErr))
	}
	return nil
}

type LeasedHandoffOpener interface {
	BeginLeased(
		ctx context.Context,
		rec HandoffJournalRecord,
		claim AuthStoreLeaseClaim,
		now, expiresAt time.Time,
	) (domain.AuthStoreMutationLease, error)
}

type ReadHeldHandoffOpener interface {
	BeginReadHeld(
		ctx context.Context,
		rec HandoffJournalRecord,
		claim AuthStoreLeaseClaim,
		now, expiresAt time.Time,
	) (domain.AuthStoreReadHold, error)
}

func specDigest(hs HandoffSpec) (string, error) {
	data, err := json.Marshal(hs)
	if err != nil {
		return "", fmt.Errorf("digest handoff spec: %w", err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}
