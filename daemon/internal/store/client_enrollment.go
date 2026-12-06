package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

var ErrEnrollmentOrdinalSupplied = errors.New(
	"enrollment generation ordinal is store-assigned; an entry must arrive with ordinal zero")

var ErrAntigravityEnrollmentExists = errors.New(
	"an Antigravity enrollment is already recorded; this installation enrolls one Antigravity account")

var ErrEnrollmentLeaseNotHeld = errors.New(
	"enrollment generation append is not covered by the identity's live mutation lease")

var ErrEnrollmentLeaseBindingMismatch = errors.New(
	"enrollment generation append is not covered by the lease's generation binding")

var ErrEnrollmentLeaseBindingStale = errors.New(
	"enrollment generation append starts from a store state the history has moved past")

type clientEnrollmentRecord struct {
	Enrollment domain.ClientEnrollment `json:"enrollment"`
	RecordedAt time.Time               `json:"recorded_at"`
}

func (r clientEnrollmentRecord) Validate() error {
	if err := r.Enrollment.Validate(); err != nil {
		return err
	}
	if r.RecordedAt.IsZero() {
		return fmt.Errorf("client enrollment %s recorded_at: %w", r.Enrollment.ID, domain.ErrMissingTimestamp)
	}
	if r.RecordedAt.Location() != time.UTC {
		return fmt.Errorf("client enrollment %s recorded_at: %w", r.Enrollment.ID, domain.ErrTimestampNotUTC)
	}
	return nil
}

const (
	insertClientEnrollmentSQL = `
INSERT INTO client_enrollments
    (id, auth_identity_id, harness_client, route, auth_method, credential_mode,
     refresh_strategy, supports_read_only_auth_snapshot, account_binding,
     recorded_at, body)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (id) DO NOTHING`
	selectClientEnrollmentBodySQL = `
SELECT body FROM client_enrollments WHERE id = ?`
	getClientEnrollmentSQL = `
SELECT auth_identity_id, harness_client, route, auth_method, credential_mode,
       refresh_strategy, supports_read_only_auth_snapshot, account_binding,
       recorded_at, body
FROM client_enrollments WHERE id = ?`

	listClientEnrollmentIDsSQL = `
SELECT id FROM client_enrollments WHERE auth_identity_id = ? ORDER BY id`

	maxEnrollmentGenerationOrdinalSQL = `
SELECT COALESCE(MAX(ordinal), 0) FROM client_enrollment_generations WHERE enrollment_id = ?`
	insertEnrollmentGenerationSQL = `
INSERT INTO client_enrollment_generations
    (enrollment_id, ordinal, auth_store_volume, store_manifest_digest,
     lease_fence, account_binding, token_expiry, recorded_at, body)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`
	getEnrollmentGenerationSQL = `
SELECT ordinal, auth_store_volume, store_manifest_digest, lease_fence,
       account_binding, token_expiry, recorded_at, body
FROM client_enrollment_generations
WHERE enrollment_id = ? AND ordinal = ?`
	countOtherAntigravityEnrollmentsSQL = `
SELECT COUNT(*) FROM client_enrollments WHERE harness_client = ? AND id <> ?`
	latestEnrollmentGenerationSQL = `
SELECT ordinal, auth_store_volume, store_manifest_digest, lease_fence,
       account_binding, token_expiry, recorded_at, body
FROM client_enrollment_generations
WHERE enrollment_id = ? ORDER BY ordinal DESC LIMIT 1`
)

func (tx *WriteTx) RecordClientEnrollment(
	ctx context.Context, enrollment domain.ClientEnrollment, recordedAt time.Time,
) error {
	if recordedAt.IsZero() {
		return fmt.Errorf("record client enrollment %q: zero recorded_at", enrollment.ID)
	}
	identity, err := tx.GetAuthIdentity(ctx, enrollment.AuthIdentityID)
	if err != nil {
		return fmt.Errorf("record client enrollment %q: %w", enrollment.ID, err)
	}
	if err := domain.ValidateEnrollmentIdentityBinding(identity, enrollment); err != nil {
		return fmt.Errorf("record client enrollment %q: %w", enrollment.ID, err)
	}
	if enrollment.HarnessClient == domain.HarnessClientAntigravityCLI {
		var others int
		if err := tx.tx.QueryRowContext(ctx, countOtherAntigravityEnrollmentsSQL,
			domain.HarnessClientAntigravityCLI, enrollment.ID).Scan(&others); err != nil {
			return fmt.Errorf("record client enrollment %q: count Antigravity enrollments: %w", enrollment.ID, err)
		}
		if others > 0 {
			return fmt.Errorf("record client enrollment %q: %w", enrollment.ID, ErrAntigravityEnrollmentExists)
		}
	}
	body, err := encode(clientEnrollmentRecord{Enrollment: enrollment, RecordedAt: recordedAt.UTC()})
	if err != nil {
		return fmt.Errorf("record client enrollment %q: %w", enrollment.ID, err)
	}
	if err := tx.putImmutable(ctx, insertClientEnrollmentSQL,
		[]any{
			enrollment.ID, enrollment.AuthIdentityID, enrollment.HarnessClient,
			enrollment.Route, enrollment.AuthMethod, enrollment.CredentialMode,
			enrollment.RefreshStrategy, enrollment.SupportsReadOnlyAuthSnapshot,
			enrollment.AccountBinding, formatTime(recordedAt), body,
		},
		selectClientEnrollmentBodySQL, []any{enrollment.ID}, body); err != nil {
		return fmt.Errorf("record client enrollment %q: %w", enrollment.ID, err)
	}
	return nil
}

func (tx *ReadTx) GetClientEnrollment(
	ctx context.Context, id domain.ClientEnrollmentID,
) (domain.ClientEnrollment, error) {
	var (
		identityID     string
		harnessClient  string
		route          string
		authMethod     string
		credentialMode string
		refresh        string
		snapshots      bool
		accountBinding string
		recordedAt     string
		body           []byte
	)
	err := tx.tx.QueryRowContext(ctx, getClientEnrollmentSQL, id).
		Scan(&identityID, &harnessClient, &route, &authMethod, &credentialMode,
			&refresh, &snapshots, &accountBinding, &recordedAt, &body)
	if err != nil {
		return domain.ClientEnrollment{}, fmt.Errorf("get client enrollment %q: %w", id, notFoundOr(err))
	}
	record, err := decode[clientEnrollmentRecord](body)
	if err != nil {
		return domain.ClientEnrollment{}, fmt.Errorf("get client enrollment %q: %w", id, err)
	}
	enrollment := record.Enrollment
	if enrollment.ID != id ||
		string(enrollment.AuthIdentityID) != identityID ||
		string(enrollment.HarnessClient) != harnessClient ||
		enrollment.Route != route ||
		string(enrollment.AuthMethod) != authMethod ||
		string(enrollment.CredentialMode) != credentialMode ||
		string(enrollment.RefreshStrategy) != refresh ||
		enrollment.SupportsReadOnlyAuthSnapshot != snapshots ||
		enrollment.AccountBinding != accountBinding ||
		!timeColumnEqual(recordedAt, record.RecordedAt) {
		return domain.ClientEnrollment{}, fmt.Errorf("get client enrollment %q: %w", id, errRowInconsistent)
	}
	identity, err := tx.GetAuthIdentity(ctx, enrollment.AuthIdentityID)
	if err != nil {
		return domain.ClientEnrollment{}, fmt.Errorf("get client enrollment %q: %w", id, err)
	}
	if err := domain.ValidateEnrollmentIdentityBinding(identity, enrollment); err != nil {
		return domain.ClientEnrollment{}, fmt.Errorf("get client enrollment %q: %w", id, err)
	}
	return enrollment, nil
}

func (tx *ReadTx) ListClientEnrollments(
	ctx context.Context, identity domain.AuthIdentityID,
) ([]domain.ClientEnrollment, error) {
	ids, err := queryIDs[domain.ClientEnrollmentID](ctx, tx, listClientEnrollmentIDsSQL, identity)
	if err != nil {
		return nil, fmt.Errorf("list client enrollments for %q: %w", identity, err)
	}
	enrollments := make([]domain.ClientEnrollment, 0, len(ids))
	for _, id := range ids {
		enrollment, err := tx.GetClientEnrollment(ctx, id)
		if err != nil {
			return nil, fmt.Errorf("list client enrollments for %q: %w", identity, err)
		}
		enrollments = append(enrollments, enrollment)
	}
	return enrollments, nil
}

func (tx *InternalTx) AppendEnrollmentGeneration(
	ctx context.Context, entry domain.EnrollmentGeneration, now time.Time,
) (domain.EnrollmentGeneration, error) {
	fail := func(err error) (domain.EnrollmentGeneration, error) {
		return domain.EnrollmentGeneration{}, fmt.Errorf(
			"append enrollment generation %q: %w", entry.EnrollmentID, err)
	}
	if entry.Ordinal != 0 {
		return fail(fmt.Errorf("ordinal %d: %w", entry.Ordinal, ErrEnrollmentOrdinalSupplied))
	}
	enrollment, err := tx.GetClientEnrollment(ctx, entry.EnrollmentID)
	if err != nil {
		return fail(err)
	}
	lease, err := tx.GetAuthStoreMutationLease(ctx, enrollment.AuthIdentityID)
	if err != nil {
		return fail(err)
	}
	if !lease.HeldAt(now) || lease.Fence != entry.LeaseFence {
		return fail(fmt.Errorf("lease fence %d, entry fence %d: %w",
			lease.Fence, entry.LeaseFence, ErrEnrollmentLeaseNotHeld))
	}
	binding := lease.GenerationBinding
	if binding == nil ||
		binding.EnrollmentID != entry.EnrollmentID ||
		binding.AuthStoreVolume != entry.AuthStoreVolume {
		return fail(ErrEnrollmentLeaseBindingMismatch)
	}
	if (binding.StoreManifestDigest != nil) != enrollment.AuthMethod.StoreDigested() {
		return fail(fmt.Errorf("binding manifest %s under auth method %q: %w",
			digestOrNone(binding.StoreManifestDigest), enrollment.AuthMethod, ErrEnrollmentLeaseBindingMismatch))
	}
	var current int
	if err := tx.tx.QueryRowContext(ctx, maxEnrollmentGenerationOrdinalSQL, entry.EnrollmentID).
		Scan(&current); err != nil {
		return fail(err)
	}
	if binding.Generation != current {
		return fail(fmt.Errorf("binding generation %d, store at %d: %w",
			binding.Generation, current, ErrEnrollmentLeaseBindingStale))
	}
	if current > 0 {
		row := tx.tx.QueryRowContext(ctx, getEnrollmentGenerationSQL, entry.EnrollmentID, current)
		base, err := tx.scanEnrollmentGeneration(row, enrollment, current)
		if err != nil {
			return fail(err)
		}
		if !optionalDigestEqual(binding.StoreManifestDigest, base.StoreManifestDigest) {
			return fail(fmt.Errorf("binding manifest %s, current generation manifest %s: %w",
				digestOrNone(binding.StoreManifestDigest), digestOrNone(base.StoreManifestDigest),
				ErrEnrollmentLeaseBindingStale))
		}
	}
	stamped := entry
	stamped.Ordinal = current + 1
	if err := domain.ValidateEnrollmentGenerationBinding(enrollment, stamped); err != nil {
		return fail(err)
	}
	body, err := encode(stamped)
	if err != nil {
		return fail(err)
	}
	if _, err := tx.tx.ExecContext(ctx, insertEnrollmentGenerationSQL,
		stamped.EnrollmentID, stamped.Ordinal, stamped.AuthStoreVolume,
		nullableDigest(stamped.StoreManifestDigest), stamped.LeaseFence, stamped.AccountBinding,
		formatTimePtr(stamped.TokenExpiry), formatTime(stamped.RecordedAt), body); err != nil {
		return fail(err)
	}
	return stamped, nil
}

func (tx *ReadTx) CurrentEnrollmentGeneration(
	ctx context.Context, id domain.ClientEnrollmentID,
) (domain.EnrollmentGeneration, error) {
	enrollment, err := tx.GetClientEnrollment(ctx, id)
	if err != nil {
		return domain.EnrollmentGeneration{}, fmt.Errorf("current enrollment generation %q: %w", id, err)
	}
	row := tx.tx.QueryRowContext(ctx, latestEnrollmentGenerationSQL, id)
	entry, err := tx.scanEnrollmentGeneration(row, enrollment, 0)
	if err != nil {
		return domain.EnrollmentGeneration{}, fmt.Errorf("current enrollment generation %q: %w", id, err)
	}
	return entry, nil
}

func (tx *ReadTx) GetEnrollmentGeneration(
	ctx context.Context, id domain.ClientEnrollmentID, ordinal int,
) (domain.EnrollmentGeneration, error) {
	enrollment, err := tx.GetClientEnrollment(ctx, id)
	if err != nil {
		return domain.EnrollmentGeneration{}, fmt.Errorf("get enrollment generation %q/%d: %w", id, ordinal, err)
	}
	row := tx.tx.QueryRowContext(ctx, getEnrollmentGenerationSQL, id, ordinal)
	entry, err := tx.scanEnrollmentGeneration(row, enrollment, ordinal)
	if err != nil {
		return domain.EnrollmentGeneration{}, fmt.Errorf("get enrollment generation %q/%d: %w", id, ordinal, err)
	}
	return entry, nil
}

func (tx *ReadTx) scanEnrollmentGeneration(
	row scanner, enrollment domain.ClientEnrollment, wantOrdinal int,
) (domain.EnrollmentGeneration, error) {
	var (
		ordinal        int
		volume         string
		manifestDigest sql.NullString
		fence          int64
		accountBinding string
		expiry         sql.NullString
		recordedAt     string
		body           []byte
	)
	err := row.Scan(&ordinal, &volume, &manifestDigest, &fence, &accountBinding,
		&expiry, &recordedAt, &body)
	if err != nil {
		return domain.EnrollmentGeneration{}, notFoundOr(err)
	}
	entry, err := decode[domain.EnrollmentGeneration](body)
	if err != nil {
		return domain.EnrollmentGeneration{}, err
	}
	if entry.EnrollmentID != enrollment.ID ||
		entry.Ordinal != ordinal ||
		(wantOrdinal != 0 && entry.Ordinal != wantOrdinal) ||
		entry.Ordinal < 1 ||
		entry.AuthStoreVolume != volume ||
		!optionalDigestColumnEqual(manifestDigest, entry.StoreManifestDigest) ||
		entry.LeaseFence != fence ||
		entry.AccountBinding != accountBinding ||
		!optionalTimeColumnEqual(expiry, entry.TokenExpiry) ||
		!timeColumnEqual(recordedAt, entry.RecordedAt) {
		return domain.EnrollmentGeneration{}, errRowInconsistent
	}
	if err := domain.ValidateEnrollmentGenerationBinding(enrollment, entry); err != nil {
		return domain.EnrollmentGeneration{}, err
	}
	return entry, nil
}

func nullableDigest(d *domain.Digest) any {
	if d == nil {
		return nil
	}
	return string(*d)
}

func optionalDigestColumnEqual(column sql.NullString, d *domain.Digest) bool {
	return column.Valid == (d != nil) && (!column.Valid || column.String == string(*d))
}

func digestOrNone(d *domain.Digest) string {
	if d == nil {
		return "none"
	}
	return string(*d)
}
