package store

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

var ErrEnrollmentNotOnPool = errors.New("enrollment is not on the usage pool")

var ErrReadingGenerationReplaced = errors.New(
	"window reading is not stamped with the collector's current enrollment generation")

const (
	recordPoolUsageObservationSQL = `
INSERT INTO pool_usage_observations
    (pool, collector, last_attempt_status, last_attempt_at, recorded_at, body, as_of_revision, entity_version)
VALUES (?, ?, ?, ?, ?, ?, ?, 1)
ON CONFLICT (pool) DO UPDATE SET
    collector           = excluded.collector,
    last_attempt_status = excluded.last_attempt_status,
    last_attempt_at     = excluded.last_attempt_at,
    recorded_at         = excluded.recorded_at,
    body                = excluded.body,
    as_of_revision      = excluded.as_of_revision,
    entity_version      = pool_usage_observations.entity_version + 1`
	getPoolUsageObservationSQL = `
SELECT body, as_of_revision, entity_version
FROM pool_usage_observations WHERE pool = ?`
	deletePoolUsageObservationSQL    = `DELETE FROM pool_usage_observations WHERE pool = ?`
	listPoolUsageObservationPoolsSQL = `SELECT pool FROM pool_usage_observations ORDER BY pool`
	clientEnrollmentRecordedAtSQL    = `SELECT recorded_at FROM client_enrollments WHERE id = ?`
)

type poolUsageObservationRecord struct {
	Observation domain.PoolUsageObservation `json:"observation"`
	RecordedAt  time.Time                   `json:"recorded_at"`
}

func (r poolUsageObservationRecord) Validate() error {
	if r.RecordedAt.IsZero() {
		return fmt.Errorf("pool usage observation %q recorded_at: %w", r.Observation.Pool, domain.ErrMissingTimestamp)
	}
	return r.Observation.Validate()
}

func (tx *WriteTx) RecordPoolUsageObservation(
	ctx context.Context, observation domain.PoolUsageObservation, recordedAt time.Time,
) error {
	fail := func(err error) error {
		return fmt.Errorf("record pool usage observation %q: %w", observation.Pool, err)
	}
	observation = observation.WithoutClearedMarks()
	record := poolUsageObservationRecord{Observation: observation, RecordedAt: recordedAt.UTC()}
	if err := record.Validate(); err != nil {
		return fail(err)
	}
	var carried []domain.WindowReading
	stored, _, err := tx.getPoolUsageObservationRecord(ctx, observation.Pool)
	switch {
	case err == nil:
		if recordedAt.Before(stored.RecordedAt) ||
			(recordedAt.Equal(stored.RecordedAt) && !reflect.DeepEqual(stored.Observation, observation)) {
			return fail(fmt.Errorf("revision stamped %s, stored revision is %s: %w",
				formatTime(recordedAt), formatTime(stored.RecordedAt), ErrStaleWrite))
		}
		carried = stored.Observation.Windows
	case !errors.Is(err, ErrNotFound):
		return fail(err)
	}
	if err := tx.requireNewReadingsCurrent(ctx, observation, carried); err != nil {
		return fail(err)
	}
	return tx.writePoolUsageObservation(ctx, record)
}

func (tx *WriteTx) writePoolUsageObservation(ctx context.Context, record poolUsageObservationRecord) error {
	observation := record.Observation
	fail := func(err error) error {
		return fmt.Errorf("record pool usage observation %q: %w", observation.Pool, err)
	}
	body, err := encode(record)
	if err != nil {
		return fail(err)
	}
	if err := tx.requireEnrollmentsOnPool(ctx, observation); err != nil {
		return fail(err)
	}
	var attemptStatus, attemptAt any
	if attempt := observation.LastAttempt; attempt != nil {
		attemptStatus, attemptAt = string(attempt.Status), formatTime(attempt.At)
	}
	if _, err := tx.tx.ExecContext(ctx, recordPoolUsageObservationSQL, observation.Pool, observation.Collector,
		attemptStatus, attemptAt, formatTime(record.RecordedAt), body, tx.asOfRevision); err != nil {
		return fail(err)
	}
	return nil
}

func (tx *ReadTx) requireNewReadingsCurrent(
	ctx context.Context, observation domain.PoolUsageObservation, carried []domain.WindowReading,
) error {
	for _, reading := range observation.Windows {
		if slices.ContainsFunc(carried, func(stored domain.WindowReading) bool {
			return reflect.DeepEqual(stored, reading)
		}) {
			continue
		}
		if observation.LastAttempt.Status != domain.CollectionAttemptSucceeded {
			return fmt.Errorf("new reading for window %s under a %s attempt: %w",
				reading.Window, observation.LastAttempt.Status, domain.ErrSyntheticWindow)
		}
		if err := tx.requireReadingGenerationCurrent(ctx, observation.Collector, reading); err != nil {
			return err
		}
		for _, held := range carried {
			if held.Window == reading.Window && !reading.ObservedAt.After(held.ObservedAt) {
				return fmt.Errorf("window %s observed %s, stored reading is %s: %w", reading.Window,
					formatTime(reading.ObservedAt), formatTime(held.ObservedAt), ErrStaleWrite)
			}
		}
	}
	return nil
}

func (tx *ReadTx) requireReadingGenerationCurrent(
	ctx context.Context, collector domain.ClientEnrollmentID, reading domain.WindowReading,
) error {
	stamped, err := tx.GetEnrollmentGeneration(ctx, collector, reading.Generation)
	if err != nil {
		return err
	}
	current, err := tx.CurrentEnrollmentGenerationOn(ctx, collector, stamped.ExecutionHostID)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return err
	}
	if stamped.Ordinal != current.Ordinal {
		return fmt.Errorf("window %s stamped generation %d, collector %s is at %d: %w",
			reading.Window, reading.Generation, collector, current.Ordinal, ErrReadingGenerationReplaced)
	}
	return nil
}

func (tx *ReadTx) UsageSampleGeneration(
	ctx context.Context, collector domain.ClientEnrollmentID,
) (domain.EnrollmentGeneration, error) {
	fail := func(err error) (domain.EnrollmentGeneration, error) {
		return domain.EnrollmentGeneration{}, fmt.Errorf("usage sample of enrollment %q: %w", collector, err)
	}
	enrollment, err := tx.GetClientEnrollment(ctx, collector)
	if err != nil {
		return fail(err)
	}
	if !enrollment.AuthMethod.SignsInPerHost() {
		return tx.CurrentEnrollmentGeneration(ctx, collector)
	}
	hosts, err := tx.ListExecutionHosts(ctx)
	if err != nil {
		return fail(err)
	}
	slices.SortFunc(hosts, daemonHostFirst)
	for _, host := range hosts {
		if slices.ContainsFunc(host.Conditions, func(observed domain.HostObservedCondition) bool {
			return observed.Condition.ClosesEveryLaunch()
		}) {
			continue
		}
		generation, err := tx.AntigravityCallApproved(ctx, collector, host.ID, domain.AntigravityCallUsageReading)
		if errors.Is(err, domain.ErrNoAntigravitySignIn) || errors.Is(err, domain.ErrAntigravityCallNotApproved) {
			continue
		}
		if err != nil {
			return fail(err)
		}
		return generation, nil
	}
	return fail(fmt.Errorf("no open host has a sign-in approved for it: %w", ErrNotFound))
}

func daemonHostFirst(a, b domain.ExecutionHost) int {
	if a.ID == b.ID {
		return 0
	}
	if a.ID == domain.DaemonHostID {
		return -1
	}
	if b.ID == domain.DaemonHostID {
		return 1
	}
	return cmp.Compare(a.ID, b.ID)
}

func (tx *WriteTx) RecordWindowRefusalMark(
	ctx context.Context, pool domain.UsagePoolID, mark domain.RefusalMark, recordedAt time.Time,
) error {
	fail := func(err error) error {
		return fmt.Errorf("record window refusal mark on %q: %w", pool, err)
	}
	if recordedAt.IsZero() {
		return fail(domain.ErrMissingTimestamp)
	}
	record := poolUsageObservationRecord{RecordedAt: recordedAt.UTC()}
	stored, _, err := tx.getPoolUsageObservationRecord(ctx, pool)
	switch {
	case err == nil:
		record.Observation = stored.Observation
		if stored.RecordedAt.After(record.RecordedAt) {
			record.RecordedAt = stored.RecordedAt
		}
	case errors.Is(err, ErrNotFound):
		collector, err := tx.DefaultPoolCollector(ctx, pool)
		if err != nil {
			return fail(err)
		}
		record.Observation = domain.PoolUsageObservation{Pool: pool, Collector: collector}
	default:
		return fail(err)
	}
	record.Observation = record.Observation.WithRefusalMark(mark)
	return tx.writePoolUsageObservation(ctx, record)
}

func (tx *WriteTx) deletePoolUsageObservation(ctx context.Context, pool domain.UsagePoolID) error {
	if _, err := tx.tx.ExecContext(ctx, deletePoolUsageObservationSQL, pool); err != nil {
		return fmt.Errorf("delete pool usage observation %q: %w", pool, err)
	}
	return nil
}

func (tx *ReadTx) DefaultPoolCollector(
	ctx context.Context, pool domain.UsagePoolID,
) (domain.ClientEnrollmentID, error) {
	fail := func(err error) (domain.ClientEnrollmentID, error) {
		return "", fmt.Errorf("default collector of %q: %w", pool, err)
	}
	identities, err := tx.ListAuthIdentities(ctx)
	if err != nil {
		return fail(err)
	}
	var (
		first   domain.ClientEnrollmentID
		firstAt time.Time
	)
	for _, identity := range identities {
		if identity.EffectiveUsagePool() != pool {
			continue
		}
		enrollments, err := tx.ListClientEnrollments(ctx, identity.ID)
		if err != nil {
			return fail(err)
		}
		for _, enrollment := range enrollments {
			var column string
			if err := tx.tx.QueryRowContext(ctx, clientEnrollmentRecordedAtSQL, enrollment.ID).Scan(&column); err != nil {
				return fail(err)
			}
			recordedAt, err := parseTime(column)
			if err != nil {
				return fail(err)
			}
			if first == "" || recordedAt.Before(firstAt) ||
				(recordedAt.Equal(firstAt) && enrollment.ID < first) {
				first, firstAt = enrollment.ID, recordedAt
			}
		}
	}
	if first == "" {
		return fail(ErrNotFound)
	}
	return first, nil
}

func (tx *ReadTx) GetPoolUsageObservation(
	ctx context.Context, pool domain.UsagePoolID,
) (domain.PoolUsageObservation, error) {
	snapshotted, err := tx.GetPoolUsageObservationSnapshot(ctx, pool)
	return snapshotted.Value, err
}

func (tx *ReadTx) GetPoolUsageObservationSnapshot(
	ctx context.Context, pool domain.UsagePoolID,
) (Snapshotted[domain.PoolUsageObservation], error) {
	record, snapshot, err := tx.getPoolUsageObservationRecord(ctx, pool)
	if err != nil {
		return Snapshotted[domain.PoolUsageObservation]{}, err
	}
	observation := record.Observation
	err = tx.requireEnrollmentsOnPool(ctx, observation)
	for i := 0; err == nil && i < len(observation.Windows); i++ {
		_, err = tx.GetEnrollmentGeneration(ctx, observation.Collector, observation.Windows[i].Generation)
	}
	if errors.Is(err, ErrNotFound) {
		err = errRowInconsistent
	}
	if err != nil {
		return Snapshotted[domain.PoolUsageObservation]{}, fmt.Errorf("get pool usage observation %q: %w", pool, err)
	}
	return Snapshotted[domain.PoolUsageObservation]{Value: observation, Snapshot: snapshot}, nil
}

func (tx *ReadTx) getPoolUsageObservationRecord(
	ctx context.Context, pool domain.UsagePoolID,
) (poolUsageObservationRecord, Snapshot, error) {
	var (
		body     []byte
		snapshot Snapshot
	)
	err := tx.tx.QueryRowContext(ctx, getPoolUsageObservationSQL, pool).
		Scan(&body, &snapshot.AsOfRevision, &snapshot.EntityVersion)
	if err != nil {
		return poolUsageObservationRecord{}, Snapshot{}, fmt.Errorf("get pool usage observation %q: %w", pool, notFoundOr(err))
	}
	record, err := decode[poolUsageObservationRecord](body)
	if err != nil {
		return poolUsageObservationRecord{}, Snapshot{}, fmt.Errorf("get pool usage observation %q: %w", pool, err)
	}
	if snapshot.AsOfRevision < 1 || snapshot.EntityVersion < 1 {
		return poolUsageObservationRecord{}, Snapshot{}, fmt.Errorf("get pool usage observation %q: %w", pool, errRowInconsistent)
	}
	return record, snapshot, nil
}

func (tx *ReadTx) ListPoolUsageObservations(ctx context.Context) ([]domain.PoolUsageObservation, error) {
	snapshots, err := tx.ListPoolUsageObservationSnapshots(ctx)
	if err != nil {
		return nil, err
	}
	observations := make([]domain.PoolUsageObservation, 0, len(snapshots))
	for _, snapshotted := range snapshots {
		observations = append(observations, snapshotted.Value)
	}
	return observations, nil
}

func (tx *ReadTx) ListPoolUsageObservationSnapshots(
	ctx context.Context,
) ([]Snapshotted[domain.PoolUsageObservation], error) {
	pools, err := queryIDs[domain.UsagePoolID](ctx, tx, listPoolUsageObservationPoolsSQL)
	if err != nil {
		return nil, fmt.Errorf("list pool usage observations: %w", err)
	}
	snapshots := make([]Snapshotted[domain.PoolUsageObservation], 0, len(pools))
	for _, pool := range pools {
		snapshotted, err := tx.GetPoolUsageObservationSnapshot(ctx, pool)
		if err != nil {
			return nil, fmt.Errorf("list pool usage observations: %w", err)
		}
		snapshots = append(snapshots, snapshotted)
	}
	return snapshots, nil
}

func (tx *ReadTx) RequireEnrollmentOnPool(
	ctx context.Context, pool domain.UsagePoolID, id domain.ClientEnrollmentID,
) error {
	return tx.requireEnrollmentsOnPool(ctx, domain.PoolUsageObservation{Pool: pool, Collector: id})
}

func (tx *ReadTx) requireEnrollmentsOnPool(ctx context.Context, observation domain.PoolUsageObservation) error {
	named := []domain.ClientEnrollmentID{observation.Collector}
	for _, availability := range observation.Enrollments {
		named = append(named, availability.EnrollmentID)
	}
	for _, id := range named {
		enrollment, err := tx.GetClientEnrollment(ctx, id)
		if err != nil {
			return err
		}
		identity, err := tx.GetAuthIdentity(ctx, enrollment.AuthIdentityID)
		if err != nil {
			return err
		}
		if identity.EffectiveUsagePool() != observation.Pool {
			return fmt.Errorf("enrollment %s meters pool %s, record is pool %s: %w",
				id, identity.EffectiveUsagePool(), observation.Pool, ErrEnrollmentNotOnPool)
		}
	}
	return nil
}

func decodePoolUsageObservationRows(ctx context.Context, s *Store) error {
	return s.Read(ctx, func(tx *ReadTx) error {
		return discard(tx.ListPoolUsageObservationSnapshots(ctx))
	})
}
