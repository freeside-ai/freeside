package publish

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type MintRecord struct {
	MintedAt       time.Time   `json:"minted_at"`
	RegistrationID int64       `json:"registration_id"`
	InstallationID int64       `json:"installation_id"`
	RepositoryID   int64       `json:"repository_id"`
	Repo           string      `json:"repo"`
	Requested      Permissions `json:"requested"`
	Granted        Permissions `json:"granted"`
	ExpiresAt      time.Time   `json:"expires_at"`
}

type Recorder interface {
	RecordMint(MintRecord) error
}

type InstallationMintOutcome string

const (
	InstallationMintValidated      InstallationMintOutcome = "validated"
	InstallationMintGrantRejected  InstallationMintOutcome = "grant_rejected"
	InstallationMintExpiryRejected InstallationMintOutcome = "expiry_rejected"
	InstallationMintUndecodable    InstallationMintOutcome = "undecodable"
)

var AllInstallationMintOutcomes = []InstallationMintOutcome{
	InstallationMintValidated,
	InstallationMintGrantRejected,
	InstallationMintExpiryRejected,
	InstallationMintUndecodable,
}

func (o InstallationMintOutcome) valid() bool {
	switch o {
	case InstallationMintValidated,
		InstallationMintGrantRejected,
		InstallationMintExpiryRejected,
		InstallationMintUndecodable:
		return true
	default:
		return false
	}
}

type InstallationMintRecord struct {
	MintedAt       time.Time               `json:"minted_at"`
	RegistrationID int64                   `json:"registration_id"`
	InstallationID int64                   `json:"installation_id"`
	Outcome        InstallationMintOutcome `json:"outcome"`
	Requested      Permissions             `json:"requested"`
	Granted        Permissions             `json:"granted"`
	ExpiresAt      *time.Time              `json:"expires_at,omitempty"`
}

type InstallationMintRecorder interface {
	RecordInstallationMint(InstallationMintRecord) error
}

type InstallationMintHold struct {
	InstallationID int64
	RegistrationID int64
	RequestedAt    time.Time
	HeldUntil      time.Time
}

type InstallationMintHoldStore interface {
	RecordInstallationMintHold(InstallationMintHold) error
	ReleaseInstallationMintHold(installationID int64) error
	InstallationMintHold(installationID int64) (InstallationMintHold, bool, error)
}

type StoreRecorder struct {
	store *store.Store
}

func NewStoreRecorder(s *store.Store) (*StoreRecorder, error) {
	if s == nil {
		return nil, errors.New("audit: nil store")
	}
	return &StoreRecorder{store: s}, nil
}

func (r *StoreRecorder) RecordMint(rec MintRecord) error {
	ctx := context.Background()
	err := r.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		_, err := tx.RecordMintAudit(ctx, store.MintAudit{
			MintedAt:                rec.MintedAt,
			RegistrationID:          rec.RegistrationID,
			InstallationID:          rec.InstallationID,
			RepositoryID:            rec.RepositoryID,
			Repo:                    rec.Repo,
			RequestedActions:        rec.Requested.Actions,
			RequestedAdministration: rec.Requested.Administration,
			RequestedContents:       rec.Requested.Contents,
			RequestedEnvironments:   rec.Requested.Environments,
			RequestedIssues:         rec.Requested.Issues,
			RequestedWorkflows:      rec.Requested.Workflows,
			RequestedPullRequests:   rec.Requested.PullRequests,
			RequestedMetadata:       rec.Requested.Metadata,
			GrantedActions:          rec.Granted.Actions,
			GrantedAdministration:   rec.Granted.Administration,
			GrantedContents:         rec.Granted.Contents,
			GrantedEnvironments:     rec.Granted.Environments,
			GrantedIssues:           rec.Granted.Issues,
			GrantedWorkflows:        rec.Granted.Workflows,
			GrantedPullRequests:     rec.Granted.PullRequests,
			GrantedMetadata:         rec.Granted.Metadata,
			ExpiresAt:               rec.ExpiresAt,
		})
		return err
	})
	if err != nil {
		return fmt.Errorf("audit: record mint: %w", err)
	}
	return nil
}

func (r *StoreRecorder) RecordInstallationMint(rec InstallationMintRecord) error {
	if !rec.Outcome.valid() {
		return fmt.Errorf("audit: record installation mint: invalid outcome %q", rec.Outcome)
	}
	ctx := context.Background()
	err := r.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		_, err := tx.RecordInstallationMint(ctx, store.InstallationMintAudit{
			MintedAt:                rec.MintedAt,
			RegistrationID:          rec.RegistrationID,
			InstallationID:          rec.InstallationID,
			Outcome:                 string(rec.Outcome),
			RequestedActions:        rec.Requested.Actions,
			RequestedAdministration: rec.Requested.Administration,
			RequestedContents:       rec.Requested.Contents,
			RequestedEnvironments:   rec.Requested.Environments,
			RequestedPullRequests:   rec.Requested.PullRequests,
			RequestedMetadata:       rec.Requested.Metadata,
			GrantedActions:          rec.Granted.Actions,
			GrantedAdministration:   rec.Granted.Administration,
			GrantedContents:         rec.Granted.Contents,
			GrantedEnvironments:     rec.Granted.Environments,
			GrantedPullRequests:     rec.Granted.PullRequests,
			GrantedMetadata:         rec.Granted.Metadata,
			ExpiresAt:               rec.ExpiresAt,
		})
		return err
	})
	if err != nil {
		return fmt.Errorf("audit: record installation mint: %w", err)
	}
	return nil
}

var _ InstallationMintHoldStore = (*StoreRecorder)(nil)

func (r *StoreRecorder) RecordInstallationMintHold(hold InstallationMintHold) error {
	ctx := context.Background()
	err := r.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.RecordInstallationMintHold(ctx, store.InstallationMintHold{
			InstallationID: hold.InstallationID,
			RegistrationID: hold.RegistrationID,
			RequestedAt:    hold.RequestedAt,
			HeldUntil:      hold.HeldUntil,
		})
	})
	if err != nil {
		return fmt.Errorf("audit: record installation mint hold: %w", err)
	}
	return nil
}

func (r *StoreRecorder) ReleaseInstallationMintHold(installationID int64) error {
	ctx := context.Background()
	err := r.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.ReleaseInstallationMintHold(ctx, installationID)
	})
	if err != nil {
		return fmt.Errorf("audit: release installation mint hold: %w", err)
	}
	return nil
}

func (r *StoreRecorder) InstallationMintHold(installationID int64) (InstallationMintHold, bool, error) {
	ctx := context.Background()
	var (
		row   store.InstallationMintHold
		found bool
	)
	err := r.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		row, found, err = tx.InstallationMintHold(ctx, installationID)
		return err
	})
	if err != nil {
		return InstallationMintHold{}, false, fmt.Errorf("audit: read installation mint hold: %w", err)
	}
	if !found {
		return InstallationMintHold{}, false, nil
	}
	return InstallationMintHold{
		InstallationID: row.InstallationID,
		RegistrationID: row.RegistrationID,
		RequestedAt:    row.RequestedAt,
		HeldUntil:      row.HeldUntil,
	}, true, nil
}
