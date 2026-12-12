package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

const (
	listOpenLaunchReservationsSQL = `
SELECT invocation_id, run_id, kind, memory_mib, overhead_mib
FROM launch_reservations WHERE released_at IS NULL`
	getLaunchReservationSQL = `
SELECT run_id, kind, memory_mib, overhead_mib FROM launch_reservations WHERE invocation_id = ?`
	getOpenDaemonReservationSQL = `
SELECT kind, memory_mib, overhead_mib, reserved_at
FROM launch_reservations WHERE invocation_id = ? AND run_id IS NULL AND released_at IS NULL`
	putLaunchReservationSQL = `
INSERT INTO launch_reservations (invocation_id, run_id, kind, memory_mib, overhead_mib, reserved_at)
VALUES (?, ?, ?, ?, ?, ?)
ON CONFLICT (invocation_id) DO UPDATE SET
    overhead_mib = excluded.overhead_mib,
    reserved_at = CASE WHEN released_at IS NULL THEN reserved_at ELSE excluded.reserved_at END,
    released_at = NULL`
	releaseLaunchReservationSQL = `
UPDATE launch_reservations SET released_at = ? WHERE invocation_id = ? AND released_at IS NULL`
	releaseTaskVerificationReservationsSQL = `
UPDATE launch_reservations SET released_at = ?1
WHERE kind = 'verification' AND released_at IS NULL
  AND run_id IN (SELECT id FROM runs WHERE task_id = ?2)`
	recordLaunchWaitSQL = `
INSERT INTO launch_waits (invocation_id, run_id, task_created_at, waiting_since, refused_at, resource)
VALUES (?1, ?2, ?3, ?4, ?4, ?5)
ON CONFLICT (invocation_id) DO UPDATE SET refused_at = excluded.refused_at, resource = excluded.resource`
	deleteLaunchWaitSQL = `DELETE FROM launch_waits WHERE invocation_id = ?`
	launchWaitSQL       = `SELECT refused_at, resource FROM launch_waits WHERE invocation_id = ?`
	listLaunchWaitsSQL  = `
SELECT invocation_id, run_id, task_created_at, waiting_since, refused_at, kept_at, resource FROM launch_waits`
	keepLaunchWaitSQL         = `UPDATE launch_waits SET kept_at = ? WHERE invocation_id = ?`
	recordDaemonLaunchWaitSQL = `
INSERT INTO launch_waits (invocation_id, run_id, task_created_at, waiting_since, refused_at, resource)
VALUES (?1, NULL, NULL, ?2, ?2, 'memory')
ON CONFLICT (invocation_id) DO UPDATE SET refused_at = excluded.refused_at
WHERE launch_waits.run_id IS NULL`
	daemonLaunchWaitSinceSQL  = `SELECT waiting_since FROM launch_waits WHERE invocation_id = ? AND run_id IS NULL`
	clearDaemonLaunchWaitsSQL = `DELETE FROM launch_waits WHERE run_id IS NULL`
)

const (
	LaunchWaitRefresh = time.Minute
	launchWaitLease   = 5 * LaunchWaitRefresh
)

func (tx *WriteTx) RequireMachineCapacity(
	ctx context.Context, budgetMiB int, reservation domain.LaunchReservation, at time.Time,
) error {
	if err := reservation.Validate(); err != nil {
		return fmt.Errorf("reserve launch memory: %w", err)
	}
	if budgetMiB < 1 {
		return fmt.Errorf("reserve launch %q memory: budget %d MiB: %w",
			reservation.InvocationID, budgetMiB, domain.ErrNonPositive)
	}
	reserved, holders, err := tx.reservedMemory(ctx, at)
	if err != nil {
		return fmt.Errorf("reserve launch %q memory: %w", reservation.InvocationID, err)
	}
	stored, err := tx.requireReservationUnchanged(ctx, reservation)
	if err != nil {
		return err
	}
	held := slices.Contains(holders, reservation.InvocationID)
	if held {
		reservation = stored
	}
	if !held {
		if reservation.TotalMiB() > budgetMiB {
			return &domain.LaunchNeverFitsError{
				SizeMiB: reservation.MemoryMiB, OverheadMiB: reservation.OverheadMiB, BudgetMiB: budgetMiB,
			}
		}
		self, err := tx.selfWait(ctx, reservation, at)
		if err != nil {
			return fmt.Errorf("reserve launch %q memory: %w", reservation.InvocationID, err)
		}
		waiting, err := tx.liveLaunchWaits(ctx, LaunchWaitMemory, self, holders, at)
		if err != nil {
			return fmt.Errorf("reserve launch %q memory: %w", reservation.InvocationID, err)
		}
		ahead := waitsAhead(waiting, self)
		if ahead > 0 || reserved+reservation.TotalMiB() > budgetMiB {
			return &domain.MachineCapacityError{Hold: domain.MachineCapacityHold{
				ReservationMiB: reservation.TotalMiB(), ReservedMiB: reserved,
				BudgetMiB: budgetMiB, Ahead: ahead,
			}}
		}
	}
	if err := tx.putLaunchReservation(ctx, reservation, at); err != nil {
		return err
	}
	if _, err := tx.tx.ExecContext(ctx, deleteLaunchWaitSQL, reservation.InvocationID); err != nil {
		return fmt.Errorf("end launch %q wait: %w", reservation.InvocationID, err)
	}
	return nil
}

func (tx *WriteTx) putLaunchReservation(ctx context.Context, r domain.LaunchReservation, at time.Time) error {
	if _, err := tx.tx.ExecContext(ctx, putLaunchReservationSQL,
		r.InvocationID, nullableRun(r.RunID), r.Kind, r.MemoryMiB, r.OverheadMiB, formatTime(at)); err != nil {
		return fmt.Errorf("reserve launch %q memory: %w", r.InvocationID, err)
	}
	return nil
}

type MemoryReservation struct {
	BudgetMiB   int
	Reservation domain.LaunchReservation
	At          time.Time
}

func (tx *WriteTx) RequireExecutionMemory(
	ctx context.Context, admission domain.ExecutionAdmission, memory *MemoryReservation,
) error {
	if memory == nil || admission.AuthIdentityID == nil {
		return nil
	}
	if memory.Reservation.InvocationID != admission.InvocationID || memory.Reservation.RunID != admission.RunID ||
		memory.Reservation.Kind != domain.ReservationExecution {
		return fmt.Errorf("reserve launch %q memory for admission %q of run %q: %w",
			memory.Reservation.InvocationID, admission.InvocationID, admission.RunID, domain.ErrParentKeyMismatch)
	}
	return tx.RequireMachineCapacity(ctx, memory.BudgetMiB, memory.Reservation, memory.At)
}

func (tx *WriteTx) requireReservationUnchanged(
	ctx context.Context, reservation domain.LaunchReservation,
) (domain.LaunchReservation, error) {
	stored, found, err := tx.getLaunchReservation(ctx, reservation.InvocationID)
	if err != nil || !found {
		return domain.LaunchReservation{}, err
	}
	asked := reservation
	asked.OverheadMiB = stored.OverheadMiB
	if stored != asked {
		return domain.LaunchReservation{}, fmt.Errorf("reserve launch %q memory: stored %+v, asked %+v: %w",
			reservation.InvocationID, stored, reservation, ErrImmutableConflict)
	}
	return stored, nil
}

func (tx *ReadTx) getLaunchReservation(
	ctx context.Context, id domain.InvocationID,
) (domain.LaunchReservation, bool, error) {
	r := domain.LaunchReservation{InvocationID: id}
	var run sql.NullString
	err := tx.tx.QueryRowContext(ctx, getLaunchReservationSQL, id).
		Scan(&run, &r.Kind, &r.MemoryMiB, &r.OverheadMiB)
	r.RunID = domain.RunID(run.String)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.LaunchReservation{}, false, nil
	}
	if err != nil {
		return domain.LaunchReservation{}, false, fmt.Errorf("get launch reservation %q: %w", id, err)
	}
	if err := r.Validate(); err != nil {
		return domain.LaunchReservation{}, false, fmt.Errorf("get launch reservation %q: %w", id, err)
	}
	return r, true, nil
}

func (tx *WriteTx) reservedMemory(ctx context.Context, at time.Time) (int, []domain.InvocationID, error) {
	open, err := tx.openLaunchReservations(ctx)
	if err != nil {
		return 0, nil, err
	}
	executions, err := tx.executionSlotsHeld(ctx, "")
	if err != nil {
		return 0, nil, err
	}
	journals, err := queryIDs[domain.InvocationID](ctx, &tx.ReadTx, listOpenHandoffHoldersSQL)
	if err != nil {
		return 0, nil, fmt.Errorf("list open handoffs: %w", err)
	}
	total := 0
	var holders []domain.InvocationID
	for _, r := range open {
		held, ended := true, false
		switch r.Kind {
		case domain.ReservationExecution:
			held = slices.Contains(executions, r.InvocationID)
			if !held {
				terminal, err := tx.executionTerminal(ctx, r.InvocationID)
				if err != nil {
					return 0, nil, err
				}
				ended = terminal && !slices.Contains(journals, r.InvocationID)
			}
		case domain.ReservationReview:
			held, err = tx.reviewSlotHeld(ctx, r.InvocationID)
			if err != nil {
				return 0, nil, err
			}
			ended = !held
		case domain.ReservationVerification, domain.ReservationImageBuild, domain.ReservationImageRegistry,
			domain.ReservationProofPass, domain.ReservationProbe:
		}
		if ended {
			if _, err := tx.tx.ExecContext(ctx, releaseLaunchReservationSQL, formatTime(at), r.InvocationID); err != nil {
				return 0, nil, fmt.Errorf("release ended launch %q: %w", r.InvocationID, err)
			}
		}
		if !held {
			continue
		}
		total += r.TotalMiB()
		holders = append(holders, r.InvocationID)
	}
	return total, holders, nil
}

func (tx *ReadTx) openLaunchReservations(ctx context.Context) ([]domain.LaunchReservation, error) {
	return tx.queryLaunchReservations(ctx, listOpenLaunchReservationsSQL)
}

func (tx *ReadTx) ListOpenVerificationReservations(ctx context.Context) ([]domain.LaunchReservation, error) {
	return tx.queryLaunchReservations(ctx,
		listOpenLaunchReservationsSQL+` AND kind = 'verification' ORDER BY invocation_id`)
}

func (tx *ReadTx) ListOpenDaemonReservations(ctx context.Context) ([]domain.LaunchReservation, error) {
	return tx.queryLaunchReservations(ctx,
		listOpenLaunchReservationsSQL+` AND run_id IS NULL ORDER BY invocation_id`)
}

func (tx *ReadTx) GetOpenDaemonReservation(
	ctx context.Context, id domain.InvocationID,
) (domain.LaunchReservation, time.Time, bool, error) {
	r := domain.LaunchReservation{InvocationID: id}
	var reservedAt string
	err := tx.tx.QueryRowContext(ctx, getOpenDaemonReservationSQL, id).
		Scan(&r.Kind, &r.MemoryMiB, &r.OverheadMiB, &reservedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.LaunchReservation{}, time.Time{}, false, nil
	}
	if err != nil {
		return domain.LaunchReservation{}, time.Time{}, false, fmt.Errorf("get open daemon reservation %q: %w", id, err)
	}
	if err := r.Validate(); err != nil {
		return domain.LaunchReservation{}, time.Time{}, false, fmt.Errorf("get open daemon reservation %q: %w", id, err)
	}
	at, err := parseTime(reservedAt)
	if err != nil {
		return domain.LaunchReservation{}, time.Time{}, false, fmt.Errorf("get open daemon reservation %q reserved_at: %w", id, err)
	}
	return r, at, true, nil
}

func (tx *ReadTx) queryLaunchReservations(ctx context.Context, query string) ([]domain.LaunchReservation, error) {
	open, err := queryAll(ctx, tx.tx, func(row scanner) (domain.LaunchReservation, error) {
		var (
			r   domain.LaunchReservation
			run sql.NullString
		)
		if err := row.Scan(&r.InvocationID, &run, &r.Kind, &r.MemoryMiB, &r.OverheadMiB); err != nil {
			return domain.LaunchReservation{}, err
		}
		r.RunID = domain.RunID(run.String)
		if err := r.Validate(); err != nil {
			return domain.LaunchReservation{}, err
		}
		return r, nil
	}, query)
	if err != nil {
		return nil, fmt.Errorf("list launch reservations: %w", err)
	}
	return open, nil
}

type LaunchWaitResource string

const (
	LaunchWaitMemory         LaunchWaitResource = "memory"
	LaunchWaitCordonedLaunch LaunchWaitResource = "cordoned_launch"
)

var ErrInvalidLaunchWaitResource = errors.New("invalid launch wait resource")

var AllLaunchWaitResources = []LaunchWaitResource{LaunchWaitMemory, LaunchWaitCordonedLaunch}

func (r LaunchWaitResource) valid() bool {
	switch r {
	case LaunchWaitMemory, LaunchWaitCordonedLaunch:
		return true
	default:
		return false
	}
}

type launchWait struct {
	invocation    domain.InvocationID
	resource      LaunchWaitResource
	run           domain.RunID
	taskCreatedAt time.Time
	waitingSince  time.Time
	refusedAt     time.Time
	keptAt        time.Time
}

func (w launchWait) refreshedAt() time.Time {
	if w.keptAt.After(w.refusedAt) {
		return w.keptAt
	}
	return w.refusedAt
}

func (w launchWait) daemon() bool { return w.run == "" }

func (w launchWait) before(other launchWait) bool {
	if w.daemon() != other.daemon() {
		return w.daemon()
	}
	first, second := w.taskCreatedAt, other.taskCreatedAt
	if w.daemon() {
		first, second = w.waitingSince, other.waitingSince
	}
	if c := first.Compare(second); c != 0 {
		return c < 0
	}
	return w.invocation < other.invocation
}

func waitsAhead(waiting []launchWait, self launchWait) int {
	ahead := 0
	for _, wait := range waiting {
		if wait.before(self) {
			ahead++
		}
	}
	return ahead
}

func (tx *WriteTx) liveLaunchWaits(
	ctx context.Context, resource LaunchWaitResource, self launchWait, holders []domain.InvocationID, at time.Time,
) ([]launchWait, error) {
	waits, err := tx.listLaunchWaits(ctx)
	if err != nil {
		return nil, err
	}
	var waiting []launchWait
	for _, wait := range waits {
		if wait.resource != resource || wait.invocation == self.invocation {
			continue
		}
		live := !slices.Contains(holders, wait.invocation) && at.Sub(wait.refreshedAt()) < launchWaitLease
		if live && !wait.daemon() {
			if live, err = tx.reviewRunCanLaunch(ctx, wait.run); err != nil {
				return nil, err
			}
		}
		if !live {
			if _, err := tx.tx.ExecContext(ctx, deleteLaunchWaitSQL, wait.invocation); err != nil {
				return nil, fmt.Errorf("drop ended launch wait %q: %w", wait.invocation, err)
			}
			continue
		}
		waiting = append(waiting, wait)
	}
	return waiting, nil
}

func (tx *WriteTx) selfWait(
	ctx context.Context, reservation domain.LaunchReservation, at time.Time,
) (launchWait, error) {
	self := launchWait{invocation: reservation.InvocationID, resource: LaunchWaitMemory, run: reservation.RunID}
	if reservation.Kind.ForRun() {
		createdAt, err := tx.runTaskCreatedAt(ctx, reservation.RunID)
		self.taskCreatedAt = createdAt
		return self, err
	}
	var since string
	err := tx.tx.QueryRowContext(ctx, daemonLaunchWaitSinceSQL, reservation.InvocationID).Scan(&since)
	if errors.Is(err, sql.ErrNoRows) {
		self.waitingSince = at
		return self, nil
	}
	if err != nil {
		return launchWait{}, fmt.Errorf("launch %q wait: %w", reservation.InvocationID, err)
	}
	if self.waitingSince, err = parseTime(since); err != nil {
		return launchWait{}, fmt.Errorf("launch wait %q waiting_since: %w", reservation.InvocationID, err)
	}
	return self, nil
}

func (tx *ReadTx) listLaunchWaits(ctx context.Context) ([]launchWait, error) {
	waits, err := queryAll(ctx, tx.tx, func(row scanner) (launchWait, error) {
		var (
			wait                    launchWait
			run, createdAt, keptAt  sql.NullString
			waitingSince, refusedAt string
			err                     error
		)
		if err := row.Scan(
			&wait.invocation, &run, &createdAt, &waitingSince, &refusedAt, &keptAt, &wait.resource,
		); err != nil {
			return launchWait{}, err
		}
		if !wait.resource.valid() {
			return launchWait{}, fmt.Errorf("launch wait %q resource %q: %w",
				wait.invocation, wait.resource, ErrInvalidLaunchWaitResource)
		}
		wait.run = domain.RunID(run.String)
		if createdAt.Valid {
			if wait.taskCreatedAt, err = parseTime(createdAt.String); err != nil {
				return launchWait{}, fmt.Errorf("launch wait %q task_created_at: %w", wait.invocation, err)
			}
		}
		if wait.waitingSince, err = parseTime(waitingSince); err != nil {
			return launchWait{}, fmt.Errorf("launch wait %q waiting_since: %w", wait.invocation, err)
		}
		if wait.refusedAt, err = parseTime(refusedAt); err != nil {
			return launchWait{}, fmt.Errorf("launch wait %q refused_at: %w", wait.invocation, err)
		}
		if keptAt.Valid {
			if wait.keptAt, err = parseTime(keptAt.String); err != nil {
				return launchWait{}, fmt.Errorf("launch wait %q kept_at: %w", wait.invocation, err)
			}
		}
		return wait, nil
	}, listLaunchWaitsSQL)
	if err != nil {
		return nil, fmt.Errorf("list launch waits: %w", err)
	}
	return waits, nil
}

func (tx *ReadTx) runTaskCreatedAt(ctx context.Context, runID domain.RunID) (time.Time, error) {
	run, err := tx.GetRun(ctx, runID)
	if err != nil {
		return time.Time{}, err
	}
	if run.TaskID == "" {
		return time.Time{}, fmt.Errorf("run %q has no task to order its launch by: %w", runID, ErrNotFound)
	}
	task, err := tx.GetTask(ctx, run.TaskID)
	if err != nil {
		return time.Time{}, err
	}
	return task.CreatedAt, nil
}

func (tx *WriteTx) RecordLaunchWait(
	ctx context.Context, invocation domain.InvocationID, runID domain.RunID, resource LaunchWaitResource, at time.Time,
) error {
	if !resource.valid() {
		return fmt.Errorf("record launch %q wait on %q: %w", invocation, resource, ErrInvalidLaunchWaitResource)
	}
	createdAt, err := tx.runTaskCreatedAt(ctx, runID)
	if err != nil {
		return fmt.Errorf("record launch %q wait: %w", invocation, err)
	}
	if _, err := tx.tx.ExecContext(ctx, recordLaunchWaitSQL,
		invocation, runID, formatTime(createdAt), formatTime(at), resource); err != nil {
		return fmt.Errorf("record launch %q wait: %w", invocation, err)
	}
	return nil
}

func (tx *WriteTx) RecordDaemonLaunchWait(ctx context.Context, invocation domain.InvocationID, at time.Time) error {
	if invocation == "" {
		return fmt.Errorf("record daemon launch wait: %w", domain.ErrEmptyID)
	}
	if _, err := tx.tx.ExecContext(ctx, recordDaemonLaunchWaitSQL, invocation, formatTime(at)); err != nil {
		return fmt.Errorf("record daemon launch %q wait: %w", invocation, err)
	}
	return nil
}

func (tx *WriteTx) ClearDaemonLaunchWaits(ctx context.Context) error {
	if _, err := tx.tx.ExecContext(ctx, clearDaemonLaunchWaitsSQL); err != nil {
		return fmt.Errorf("clear daemon launch waits: %w", err)
	}
	return nil
}

func (tx *InternalTx) KeepLaunchWaits(ctx context.Context, since, at time.Time) error {
	waits, err := tx.listLaunchWaits(ctx)
	if err != nil {
		return fmt.Errorf("keep launch waits: %w", err)
	}
	pursuedSince := since.Add(-launchWaitLease)
	for _, wait := range waits {
		if wait.daemon() || wait.refusedAt.Before(pursuedSince) || at.Sub(wait.refreshedAt()) >= launchWaitLease {
			continue
		}
		if _, err := tx.tx.ExecContext(ctx, keepLaunchWaitSQL, formatTime(at), wait.invocation); err != nil {
			return fmt.Errorf("keep launch %q wait: %w", wait.invocation, err)
		}
	}
	return nil
}

func (tx *ReadTx) LaunchWaiting(ctx context.Context, invocation domain.InvocationID) (bool, error) {
	_, waiting, err := tx.LaunchWaitRefusedAt(ctx, invocation)
	return waiting, err
}

func (tx *ReadTx) LaunchWaitRefusedAt(
	ctx context.Context, invocation domain.InvocationID,
) (time.Time, bool, error) {
	at, _, waiting, err := tx.LaunchWait(ctx, invocation)
	return at, waiting, err
}

func (tx *ReadTx) LaunchWait(
	ctx context.Context, invocation domain.InvocationID,
) (time.Time, LaunchWaitResource, bool, error) {
	var (
		refusedAt string
		resource  LaunchWaitResource
	)
	err := tx.tx.QueryRowContext(ctx, launchWaitSQL, invocation).Scan(&refusedAt, &resource)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, "", false, nil
	}
	if err != nil {
		return time.Time{}, "", false, fmt.Errorf("launch %q wait: %w", invocation, err)
	}
	if !resource.valid() {
		return time.Time{}, "", false, fmt.Errorf("launch %q wait resource %q: %w",
			invocation, resource, ErrInvalidLaunchWaitResource)
	}
	at, err := parseTime(refusedAt)
	if err != nil {
		return time.Time{}, "", false, fmt.Errorf("launch %q wait refused_at: %w", invocation, err)
	}
	return at, resource, true, nil
}

func (tx *WriteTx) LeaveLaunchWait(ctx context.Context, invocation domain.InvocationID) error {
	if _, err := tx.tx.ExecContext(ctx, deleteLaunchWaitSQL, invocation); err != nil {
		return fmt.Errorf("leave launch %q wait: %w", invocation, err)
	}
	return nil
}

func (tx *WriteTx) ReleaseVerificationReservation(
	ctx context.Context, invocation domain.InvocationID, at time.Time,
) error {
	if _, err := tx.tx.ExecContext(ctx,
		releaseLaunchReservationSQL+` AND kind = 'verification'`, formatTime(at), invocation); err != nil {
		return fmt.Errorf("release verification %q reservation: %w", invocation, err)
	}
	return nil
}

func (tx *WriteTx) ReleaseDaemonReservation(ctx context.Context, invocation domain.InvocationID, at time.Time) error {
	if _, err := tx.tx.ExecContext(ctx,
		releaseLaunchReservationSQL+` AND run_id IS NULL`, formatTime(at), invocation); err != nil {
		return fmt.Errorf("release daemon reservation %q: %w", invocation, err)
	}
	return nil
}

func nullableRun(run domain.RunID) any {
	if run == "" {
		return nil
	}
	return string(run)
}
