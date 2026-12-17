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

var ErrGenerationPerHost = errors.New(
	"this enrollment signs in per host, so it has no one current generation")

var ErrHomeLeasePerHost = errors.New(
	"this identity signs in per host, so only a host's home lease or hold covers its credential")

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
     lease_fence, account_binding, token_expiry, recorded_at, execution_host_id, body)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
	getEnrollmentGenerationSQL = `
SELECT ordinal, auth_store_volume, store_manifest_digest, lease_fence,
       account_binding, token_expiry, recorded_at, execution_host_id, body
FROM client_enrollment_generations
WHERE enrollment_id = ? AND ordinal = ?`
	countOtherAntigravityEnrollmentsSQL = `
SELECT COUNT(*) FROM client_enrollments WHERE harness_client = ? AND id <> ?`
	latestEnrollmentGenerationSQL = `
SELECT ordinal, auth_store_volume, store_manifest_digest, lease_fence,
       account_binding, token_expiry, recorded_at, execution_host_id, body
FROM client_enrollment_generations
WHERE enrollment_id = ? ORDER BY ordinal DESC LIMIT 1`
	latestHostlessGenerationSQL = `
SELECT ordinal, auth_store_volume, store_manifest_digest, lease_fence,
       account_binding, token_expiry, recorded_at, execution_host_id, body
FROM client_enrollment_generations
WHERE enrollment_id = ? AND execution_host_id IS NULL ORDER BY ordinal DESC LIMIT 1`
	maxHostGenerationOrdinalSQL = `
SELECT COALESCE(MAX(ordinal), 0) FROM client_enrollment_generations
WHERE enrollment_id = ? AND execution_host_id = ?`
	currentHostGenerationOrdinalsSQL = `
SELECT MAX(ordinal) FROM client_enrollment_generations
WHERE enrollment_id = ? AND execution_host_id IS NOT NULL
GROUP BY execution_host_id ORDER BY execution_host_id`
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
	if enrollment.AuthMethod.SignsInPerHost() {
		err = tx.requireHostSignInLease(ctx, entry, now)
	} else {
		err = tx.requireIdentityGenerationLease(ctx, enrollment, entry, now)
	}
	if err != nil {
		return fail(err)
	}
	var latest int
	if err := tx.tx.QueryRowContext(ctx, maxEnrollmentGenerationOrdinalSQL, entry.EnrollmentID).
		Scan(&latest); err != nil {
		return fail(err)
	}
	stamped := entry
	stamped.Ordinal = latest + 1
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
		formatTimePtr(stamped.TokenExpiry), formatTime(stamped.RecordedAt),
		nullableString(string(stamped.ExecutionHostID)), body); err != nil {
		return fail(err)
	}
	return stamped, nil
}

func (tx *ReadTx) requireHostSignInLease(
	ctx context.Context, entry domain.EnrollmentGeneration, now time.Time,
) error {
	lease, err := tx.GetCLIHeldHomeLease(ctx, entry.EnrollmentID, entry.ExecutionHostID)
	if errors.Is(err, ErrNotFound) {
		return fmt.Errorf("no sign-in holds host %q: %w", entry.ExecutionHostID, ErrEnrollmentLeaseNotHeld)
	}
	if err != nil {
		return err
	}
	if !lease.HeldAt(now) || lease.Fence != entry.LeaseFence {
		return fmt.Errorf("lease fence %d on host %q, entry fence %d: %w",
			lease.Fence, entry.ExecutionHostID, entry.LeaseFence, ErrEnrollmentLeaseNotHeld)
	}
	if lease.AuthStoreVolume != entry.AuthStoreVolume {
		return ErrEnrollmentLeaseBindingMismatch
	}
	current, err := tx.hostGenerationOrdinal(ctx, entry.EnrollmentID, entry.ExecutionHostID)
	if err != nil {
		return err
	}
	if lease.Generation != current {
		return fmt.Errorf("the sign-in began at generation %d, host %q is at %d: %w",
			lease.Generation, entry.ExecutionHostID, current, ErrEnrollmentLeaseBindingStale)
	}
	return nil
}

func (tx *ReadTx) requireIdentityGenerationLease(
	ctx context.Context, enrollment domain.ClientEnrollment, entry domain.EnrollmentGeneration, now time.Time,
) error {
	lease, err := tx.GetAuthStoreMutationLease(ctx, enrollment.AuthIdentityID)
	if err != nil {
		return err
	}
	if !lease.HeldAt(now) || lease.Fence != entry.LeaseFence {
		return fmt.Errorf("lease fence %d, entry fence %d: %w",
			lease.Fence, entry.LeaseFence, ErrEnrollmentLeaseNotHeld)
	}
	binding := lease.GenerationBinding
	if binding == nil ||
		binding.EnrollmentID != entry.EnrollmentID ||
		binding.AuthStoreVolume != entry.AuthStoreVolume {
		return ErrEnrollmentLeaseBindingMismatch
	}
	if (binding.StoreManifestDigest != nil) != enrollment.AuthMethod.StoreDigested() {
		return fmt.Errorf("binding manifest %s under auth method %q: %w",
			digestOrNone(binding.StoreManifestDigest), enrollment.AuthMethod, ErrEnrollmentLeaseBindingMismatch)
	}
	var current int
	if err := tx.tx.QueryRowContext(ctx, maxEnrollmentGenerationOrdinalSQL, entry.EnrollmentID).
		Scan(&current); err != nil {
		return err
	}
	if binding.Generation != current {
		return fmt.Errorf("binding generation %d, store at %d: %w",
			binding.Generation, current, ErrEnrollmentLeaseBindingStale)
	}
	if current > 0 {
		row := tx.tx.QueryRowContext(ctx, getEnrollmentGenerationSQL, entry.EnrollmentID, current)
		base, err := tx.scanEnrollmentGeneration(row, enrollment, current)
		if err != nil {
			return err
		}
		if !optionalDigestEqual(binding.StoreManifestDigest, base.StoreManifestDigest) {
			return fmt.Errorf("binding manifest %s, current generation manifest %s: %w",
				digestOrNone(binding.StoreManifestDigest), digestOrNone(base.StoreManifestDigest),
				ErrEnrollmentLeaseBindingStale)
		}
	}
	return nil
}

func (tx *ReadTx) CurrentEnrollmentGeneration(
	ctx context.Context, id domain.ClientEnrollmentID,
) (domain.EnrollmentGeneration, error) {
	enrollment, err := tx.GetClientEnrollment(ctx, id)
	if err != nil {
		return domain.EnrollmentGeneration{}, fmt.Errorf("current enrollment generation %q: %w", id, err)
	}
	if enrollment.AuthMethod.SignsInPerHost() {
		return domain.EnrollmentGeneration{}, fmt.Errorf("current enrollment generation %q: %w", id, ErrGenerationPerHost)
	}
	row := tx.tx.QueryRowContext(ctx, latestEnrollmentGenerationSQL, id)
	entry, err := tx.scanEnrollmentGeneration(row, enrollment, 0)
	if err != nil {
		return domain.EnrollmentGeneration{}, fmt.Errorf("current enrollment generation %q: %w", id, err)
	}
	return entry, nil
}

func (tx *ReadTx) CurrentEnrollmentGenerationOn(
	ctx context.Context, id domain.ClientEnrollmentID, host domain.ExecutionHostID,
) (domain.EnrollmentGeneration, error) {
	fail := func(err error) (domain.EnrollmentGeneration, error) {
		return domain.EnrollmentGeneration{}, fmt.Errorf("current enrollment generation %q on host %q: %w", id, host, err)
	}
	enrollment, err := tx.GetClientEnrollment(ctx, id)
	if err != nil {
		return fail(err)
	}
	if !enrollment.AuthMethod.SignsInPerHost() {
		return tx.CurrentEnrollmentGeneration(ctx, id)
	}
	ordinal, err := tx.hostGenerationOrdinal(ctx, id, host)
	if err != nil {
		return fail(err)
	}
	if ordinal == 0 {
		return fail(ErrNotFound)
	}
	return tx.GetEnrollmentGeneration(ctx, id, ordinal)
}

func (tx *ReadTx) CurrentEnrollmentGenerations(
	ctx context.Context, id domain.ClientEnrollmentID,
) ([]domain.EnrollmentGeneration, error) {
	fail := func(err error) ([]domain.EnrollmentGeneration, error) {
		return nil, fmt.Errorf("current enrollment generations %q: %w", id, err)
	}
	enrollment, err := tx.GetClientEnrollment(ctx, id)
	if err != nil {
		return fail(err)
	}
	if !enrollment.AuthMethod.SignsInPerHost() {
		current, err := tx.CurrentEnrollmentGeneration(ctx, id)
		if errors.Is(err, ErrNotFound) {
			return nil, nil
		}
		if err != nil {
			return fail(err)
		}
		return []domain.EnrollmentGeneration{current}, nil
	}
	ordinals, err := tx.currentHostGenerationOrdinals(ctx, id)
	if err != nil {
		return fail(err)
	}
	generations := make([]domain.EnrollmentGeneration, 0, len(ordinals))
	for _, ordinal := range ordinals {
		generation, err := tx.GetEnrollmentGeneration(ctx, id, ordinal)
		if err != nil {
			return fail(err)
		}
		generations = append(generations, generation)
	}
	return generations, nil
}

func (tx *ReadTx) EnrollmentHasGeneration(ctx context.Context, id domain.ClientEnrollmentID) (bool, error) {
	var latest int
	if err := tx.tx.QueryRowContext(ctx, maxEnrollmentGenerationOrdinalSQL, id).Scan(&latest); err != nil {
		return false, fmt.Errorf("enrollment %q generations: %w", id, err)
	}
	return latest > 0, nil
}

func (tx *ReadTx) LatestHostlessSignIn(
	ctx context.Context, id domain.ClientEnrollmentID,
) (domain.EnrollmentGeneration, error) {
	fail := func(err error) (domain.EnrollmentGeneration, error) {
		return domain.EnrollmentGeneration{}, fmt.Errorf("latest hostless sign-in %q: %w", id, err)
	}
	enrollment, err := tx.GetClientEnrollment(ctx, id)
	if err != nil {
		return fail(err)
	}
	if !enrollment.AuthMethod.SignsInPerHost() {
		return fail(fmt.Errorf("auth method %q signs in on no host: %w", enrollment.AuthMethod, domain.ErrEnrollmentPairing))
	}
	entry, err := tx.scanEnrollmentGeneration(
		tx.tx.QueryRowContext(ctx, latestHostlessGenerationSQL, id), enrollment, 0)
	if err != nil {
		return fail(err)
	}
	return entry, nil
}

func (tx *ReadTx) currentHostGenerationOrdinals(ctx context.Context, id domain.ClientEnrollmentID) ([]int, error) {
	rows, err := tx.tx.QueryContext(ctx, currentHostGenerationOrdinalsSQL, id)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var ordinals []int
	for rows.Next() {
		var ordinal int
		if err := rows.Scan(&ordinal); err != nil {
			return nil, err
		}
		ordinals = append(ordinals, ordinal)
	}
	return ordinals, rows.Err()
}

func (tx *ReadTx) hostGenerationOrdinal(
	ctx context.Context, id domain.ClientEnrollmentID, host domain.ExecutionHostID,
) (int, error) {
	var ordinal int
	err := tx.tx.QueryRowContext(ctx, maxHostGenerationOrdinalSQL, id, host).Scan(&ordinal)
	return ordinal, err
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
		host           sql.NullString
		body           []byte
	)
	err := row.Scan(&ordinal, &volume, &manifestDigest, &fence, &accountBinding,
		&expiry, &recordedAt, &host, &body)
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
		host.String != string(entry.ExecutionHostID) ||
		!timeColumnEqual(recordedAt, entry.RecordedAt) {
		return domain.EnrollmentGeneration{}, errRowInconsistent
	}
	if err := domain.ValidateStoredEnrollmentGenerationBinding(enrollment, entry); err != nil {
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
