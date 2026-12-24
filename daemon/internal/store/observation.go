package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

const (
	appendRunMilestoneSQL = `INSERT INTO run_milestones
		(run_id, kind, invocation_id, terminal, outcome, reason, recorded_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT DO NOTHING`
	listRunMilestonesSQL = `SELECT run_id, kind, invocation_id, terminal,
			outcome, reason, recorded_at
		FROM run_milestones WHERE run_id = ? ORDER BY id`
	selectRunHoldCauseSQL = `SELECT reason, invocation_id,
			first_observed_at, last_observed_at
		FROM run_hold_observations WHERE run_id = ?`
	upsertInvocationObservationSQL = `INSERT INTO invocation_observations
		(invocation_id, run_id, status, live, observed_at)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT (invocation_id) DO UPDATE SET
			run_id = excluded.run_id,
			status = excluded.status,
			live = excluded.live,
			observed_at = excluded.observed_at`
	selectInvocationObservationSQL = `SELECT run_id, status, live, observed_at
		FROM invocation_observations WHERE invocation_id = ?`
	listInvocationObservationsSQL = `SELECT invocation_id, run_id, status,
			live, observed_at
		FROM invocation_observations WHERE run_id = ? ORDER BY invocation_id`
	selectRunHoldSQL = `SELECT run_id, invocation_id, reason,
			detail_check, detail_agent, detail_launch_stage, detail_launch_digest,
			detail_unserved_part, detail_unserved_enrollment,
			upkeep_pending, upkeep_refusal_id, upkeep_item_id, upkeep_task_id,
			usage_pool, quota_pool, quota_window, quota_source, quota_invocation_id,
			quota_reading_observed_at, quota_resets_at, quota_set_at, quota_alternate_agents,
			capacity_reservation_mib, capacity_reserved_mib, capacity_budget_mib, capacity_ahead,
			cordoned_launch, prerequisites, first_observed_at, last_observed_at
		FROM run_hold_observations WHERE run_id = ?`
	replaceRunHoldSQL = `INSERT INTO run_hold_observations
		(run_id, invocation_id, reason,
			detail_check, detail_agent, detail_launch_stage, detail_launch_digest,
			detail_unserved_part, detail_unserved_enrollment,
			upkeep_pending, upkeep_refusal_id, upkeep_item_id, upkeep_task_id,
			usage_pool, quota_pool, quota_window, quota_source, quota_invocation_id,
			quota_reading_observed_at, quota_resets_at, quota_set_at, quota_alternate_agents,
			capacity_reservation_mib, capacity_reserved_mib, capacity_budget_mib, capacity_ahead,
			cordoned_launch, prerequisites, first_observed_at, last_observed_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (run_id) DO UPDATE SET
			invocation_id = excluded.invocation_id,
			reason = excluded.reason,
			detail_check = excluded.detail_check,
			detail_agent = excluded.detail_agent,
			detail_launch_stage = excluded.detail_launch_stage,
			detail_launch_digest = excluded.detail_launch_digest,
			detail_unserved_part = excluded.detail_unserved_part,
			detail_unserved_enrollment = excluded.detail_unserved_enrollment,
			upkeep_pending = excluded.upkeep_pending,
			upkeep_refusal_id = excluded.upkeep_refusal_id,
			upkeep_item_id = excluded.upkeep_item_id,
			upkeep_task_id = excluded.upkeep_task_id,
			usage_pool = excluded.usage_pool,
			quota_pool = excluded.quota_pool,
			quota_window = excluded.quota_window,
			quota_source = excluded.quota_source,
			quota_invocation_id = excluded.quota_invocation_id,
			quota_reading_observed_at = excluded.quota_reading_observed_at,
			quota_resets_at = excluded.quota_resets_at,
			quota_set_at = excluded.quota_set_at,
			quota_alternate_agents = excluded.quota_alternate_agents,
			capacity_reservation_mib = excluded.capacity_reservation_mib,
			capacity_reserved_mib = excluded.capacity_reserved_mib,
			capacity_budget_mib = excluded.capacity_budget_mib,
			capacity_ahead = excluded.capacity_ahead,
			cordoned_launch = excluded.cordoned_launch,
			prerequisites = excluded.prerequisites,
			first_observed_at = excluded.first_observed_at,
			last_observed_at = excluded.last_observed_at`
	clearRunHoldSQL      = `DELETE FROM run_hold_observations WHERE run_id = ?`
	clearRunHoldCauseSQL = `DELETE FROM run_hold_observations
		WHERE run_id = ? AND reason = ?`
)

func (tx *WriteTx) AppendRunMilestone(ctx context.Context, m domain.RunMilestone) error {
	if err := m.Validate(); err != nil {
		return fmt.Errorf("append run milestone: %w", err)
	}
	var invocation any
	if m.InvocationID != nil {
		invocation = string(*m.InvocationID)
	}
	var terminal any
	if m.Terminal != nil {
		terminal = string(*m.Terminal)
	}
	var outcome any
	if m.Outcome != nil {
		outcome = string(*m.Outcome)
	}
	var reason any
	if m.Reason != nil {
		reason = string(*m.Reason)
	}
	result, err := tx.tx.ExecContext(ctx, appendRunMilestoneSQL,
		m.RunID, m.Kind, invocation, terminal, outcome, reason,
		formatTime(m.RecordedAt))
	if err != nil {
		return fmt.Errorf("append run milestone %s %s: %w", m.RunID, m.Kind, err)
	}
	inserted, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("append run milestone %s %s: %w", m.RunID, m.Kind, err)
	}
	if inserted == 0 || !m.Kind.ClearsHold() {
		return nil
	}
	if err := tx.clearRunHoldAt(ctx, m.RunID, m.RecordedAt); err != nil {
		return fmt.Errorf("append run milestone %s %s: %w", m.RunID, m.Kind, err)
	}
	return nil
}

func (tx *WriteTx) RecordInvocationObservation(
	ctx context.Context, o domain.InvocationObservation,
) error {
	if err := o.Validate(); err != nil {
		return fmt.Errorf("record invocation observation: %w", err)
	}
	live := 0
	if o.Live {
		live = 1
	}
	if o.Status.Concluded() {
		var storedRun, storedStatus, storedAt string
		var storedLive int
		err := tx.tx.QueryRowContext(ctx, selectInvocationObservationSQL, o.InvocationID).
			Scan(&storedRun, &storedStatus, &storedLive, &storedAt)
		switch {
		case errors.Is(err, sql.ErrNoRows):
		case err != nil:
			return fmt.Errorf("record invocation observation %s: %w", o.InvocationID, err)
		case storedRun == string(o.RunID) && storedStatus == string(o.Status) && storedLive == live:
			if at, parseErr := parseTime(storedAt); parseErr == nil && !at.After(o.ObservedAt) {
				return nil
			}
		}
	}
	if _, err := tx.tx.ExecContext(ctx, upsertInvocationObservationSQL,
		o.InvocationID, o.RunID, o.Status, live, formatTime(o.ObservedAt)); err != nil {
		return fmt.Errorf("record invocation observation %s: %w", o.InvocationID, err)
	}
	return nil
}

func (tx *WriteTx) RecordRunHold(ctx context.Context, h domain.RunHoldObservation) error {
	if err := h.Validate(); err != nil {
		return fmt.Errorf("record run hold: %w", err)
	}
	stored := endedRunHold{runID: h.RunID}
	err := tx.tx.QueryRowContext(ctx, selectRunHoldCauseSQL, h.RunID).
		Scan(&stored.reason, &stored.invocation, &stored.first, &stored.last)
	switch {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return fmt.Errorf("record run hold %s: %w", h.RunID, err)
	case stored.reason == string(h.Reason) &&
		stored.invocation.Valid == (h.InvocationID != nil) &&
		(!stored.invocation.Valid || stored.invocation.String == string(*h.InvocationID)):
		if firstAt, parseErr := parseTime(stored.first); parseErr == nil &&
			!h.LastObservedAt.Before(firstAt) {
			h.FirstObservedAt = firstAt
		}
	default:
		if err := tx.recordRunHoldSpan(ctx, stored, h.FirstObservedAt); err != nil {
			return fmt.Errorf("record run hold: %w", err)
		}
	}
	var invocation, check, agent, launchStage, launchDigest, unservedPart, unservedEnrollment any
	if h.InvocationID != nil {
		invocation = string(*h.InvocationID)
	}
	if d := h.Detail; d != nil {
		check = string(d.Check)
		if d.Agent != nil {
			agent = *d.Agent
		}
		if d.LaunchStage != nil {
			launchStage, launchDigest = string(*d.LaunchStage), string(*d.LaunchDigest)
		}
		if u := d.Unserved; u != nil {
			unservedPart = string(u.Part)
			if u.EnrollmentID != nil {
				unservedEnrollment = string(*u.EnrollmentID)
			}
		}
	}
	var pending, refusal, item, task any
	if u := h.ImageUpkeep; u != nil {
		pending = string(u.Pending)
		if u.RefusalRecordID != nil {
			refusal = string(*u.RefusalRecordID)
		}
		if u.ProposalItemID != nil {
			item = string(*u.ProposalItemID)
		}
		if u.MaintenanceTaskID != nil {
			task = string(*u.MaintenanceTaskID)
		}
	}
	var usagePool any
	if h.UsagePool != nil {
		usagePool = string(*h.UsagePool)
	}
	var quotaPool, quotaWindow, quotaSource, quotaInvocation, quotaReadingAt, quotaResetsAt, quotaSetAt any
	var quotaAlternates any
	if q := h.QuotaWindow; q != nil {
		quotaPool, quotaWindow, quotaSource = string(q.Pool), q.Window, string(q.Source)
		quotaSetAt = formatTime(q.SetAt)
		if q.AlternateAgents != nil {
			body, err := json.Marshal(q.AlternateAgents)
			if err != nil {
				return fmt.Errorf("record run hold %s alternate agents: %w", h.RunID, err)
			}
			quotaAlternates = string(body)
		}
		if q.InvocationID != nil {
			quotaInvocation = string(*q.InvocationID)
		}
		if q.ReadingObservedAt != nil {
			quotaReadingAt = formatTime(*q.ReadingObservedAt)
		}
		if q.ResetsAt != nil {
			quotaResetsAt = formatTime(*q.ResetsAt)
		}
	}
	var capacityReservation, capacityReserved, capacityBudget, capacityAhead any
	if c := h.MachineCapacity; c != nil {
		capacityReservation, capacityReserved = c.ReservationMiB, c.ReservedMiB
		capacityBudget, capacityAhead = c.BudgetMiB, c.Ahead
	}
	var cordonedLaunch any
	if c := h.CordonedLaunch; c != nil {
		body, err := json.Marshal(c)
		if err != nil {
			return fmt.Errorf("record run hold %s cordoned launch: %w", h.RunID, err)
		}
		cordonedLaunch = string(body)
	}
	var prerequisites any
	if p := h.Prerequisites; p != nil {
		body, err := json.Marshal(p)
		if err != nil {
			return fmt.Errorf("record run hold %s prerequisites: %w", h.RunID, err)
		}
		prerequisites = string(body)
	}
	if _, err := tx.tx.ExecContext(ctx, replaceRunHoldSQL,
		h.RunID, invocation, h.Reason, check, agent, launchStage, launchDigest, unservedPart, unservedEnrollment,
		pending, refusal, item, task, usagePool,
		quotaPool, quotaWindow, quotaSource, quotaInvocation, quotaReadingAt, quotaResetsAt, quotaSetAt, quotaAlternates,
		capacityReservation, capacityReserved, capacityBudget, capacityAhead, cordonedLaunch, prerequisites,
		formatTime(h.FirstObservedAt), formatTime(h.LastObservedAt)); err != nil {
		return fmt.Errorf("record run hold %s: %w", h.RunID, err)
	}
	return nil
}

func (tx *WriteTx) ClearRunHold(ctx context.Context, runID domain.RunID) error {
	return tx.clearRunHoldAt(ctx, runID, time.Now().UTC())
}

func (tx *WriteTx) clearRunHoldAt(ctx context.Context, runID domain.RunID, clearedAt time.Time) error {
	if runID == "" {
		return fmt.Errorf("clear run hold: %w", domain.ErrEmptyID)
	}
	if err := tx.recordEndedRunHolds(ctx, clearedAt, selectEndingRunHoldSQL, runID); err != nil {
		return fmt.Errorf("clear run hold: %w", err)
	}
	if _, err := tx.tx.ExecContext(ctx, clearRunHoldSQL, runID); err != nil {
		return fmt.Errorf("clear run hold %s: %w", runID, err)
	}
	return nil
}

func (tx *WriteTx) ClearRunHoldCause(
	ctx context.Context, runID domain.RunID, reason domain.RunHoldReason,
) error {
	if runID == "" {
		return fmt.Errorf("clear run hold cause: %w", domain.ErrEmptyID)
	}
	if !slices.Contains(domain.AllRunHoldReasons, reason) {
		return fmt.Errorf("clear run hold cause %s: reason %q: %w",
			runID, reason, domain.ErrInvalidRunHoldReason)
	}
	if err := tx.recordEndedRunHolds(ctx, time.Now().UTC(),
		selectEndingRunHoldOfReasonSQL, runID, reason); err != nil {
		return fmt.Errorf("clear run hold cause: %w", err)
	}
	if _, err := tx.tx.ExecContext(ctx, clearRunHoldCauseSQL, runID, reason); err != nil {
		return fmt.Errorf("clear run hold cause %s: %w", runID, err)
	}
	return nil
}

func (tx *ReadTx) ListRunMilestones(
	ctx context.Context, runID domain.RunID,
) ([]domain.RunMilestone, error) {
	if runID == "" {
		return nil, fmt.Errorf("list run milestones: %w", domain.ErrEmptyID)
	}
	milestones, err := queryAll(ctx, tx.tx, func(row scanner) (domain.RunMilestone, error) {
		var (
			storedRun, kind, recordedAt          string
			invocation, terminal, outcome, cause sql.NullString
		)
		if err := row.Scan(&storedRun, &kind, &invocation, &terminal,
			&outcome, &cause, &recordedAt); err != nil {
			return domain.RunMilestone{}, err
		}
		at, err := parseTime(recordedAt)
		if err != nil {
			return domain.RunMilestone{}, fmt.Errorf("recorded_at %q: %w", recordedAt, err)
		}
		m := domain.RunMilestone{
			RunID:      domain.RunID(storedRun),
			Kind:       domain.RunMilestoneKind(kind),
			RecordedAt: at,
		}
		if invocation.Valid {
			id := domain.InvocationID(invocation.String)
			m.InvocationID = &id
		}
		if terminal.Valid {
			status := domain.ObservedInvocationStatus(terminal.String)
			m.Terminal = &status
		}
		if outcome.Valid {
			status := domain.ExecutionOutcomeStatus(outcome.String)
			m.Outcome = &status
		}
		if cause.Valid {
			reason := domain.RunHoldReason(cause.String)
			m.Reason = &reason
		}
		if err := m.Validate(); err != nil {
			return domain.RunMilestone{}, err
		}
		if m.RunID != runID {
			return domain.RunMilestone{}, fmt.Errorf("row names run %q: %w",
				m.RunID, domain.ErrParentKeyMismatch)
		}
		return m, nil
	}, listRunMilestonesSQL, runID)
	if err != nil {
		return nil, fmt.Errorf("list run milestones %s: %w", runID, err)
	}
	return milestones, nil
}

func (tx *ReadTx) ListInvocationObservations(
	ctx context.Context, runID domain.RunID,
) ([]domain.InvocationObservation, error) {
	if runID == "" {
		return nil, fmt.Errorf("list invocation observations: %w", domain.ErrEmptyID)
	}
	observations, err := queryAll(ctx, tx.tx, func(row scanner) (domain.InvocationObservation, error) {
		o, err := scanInvocationObservation(row)
		if err != nil {
			return domain.InvocationObservation{}, err
		}
		if o.RunID != runID {
			return domain.InvocationObservation{}, fmt.Errorf("row names run %q: %w",
				o.RunID, domain.ErrParentKeyMismatch)
		}
		return o, nil
	}, listInvocationObservationsSQL, runID)
	if err != nil {
		return nil, fmt.Errorf("list invocation observations %s: %w", runID, err)
	}
	return observations, nil
}

func scanInvocationObservation(row scanner) (domain.InvocationObservation, error) {
	var (
		invocation, run, status, observedAt string
		live                                int
	)
	if err := row.Scan(&invocation, &run, &status, &live, &observedAt); err != nil {
		return domain.InvocationObservation{}, err
	}
	at, err := parseTime(observedAt)
	if err != nil {
		return domain.InvocationObservation{},
			fmt.Errorf("observation %s observed_at %q: %w", invocation, observedAt, err)
	}
	o := domain.InvocationObservation{
		InvocationID: domain.InvocationID(invocation),
		RunID:        domain.RunID(run),
		Status:       domain.ObservedInvocationStatus(status),
		Live:         live != 0,
		ObservedAt:   at,
	}
	if err := o.Validate(); err != nil {
		return domain.InvocationObservation{}, err
	}
	return o, nil
}

const retiredAttendedMarkCheck = "agent_attended_mark"

func (tx *ReadTx) GetRunHold(
	ctx context.Context, runID domain.RunID,
) (domain.RunHoldObservation, bool, error) {
	if runID == "" {
		return domain.RunHoldObservation{}, false, fmt.Errorf("get run hold: %w", domain.ErrEmptyID)
	}
	var (
		storedRun, reason, first, last                string
		invocation, check, agent, stage, launchDigest sql.NullString
		unservedPart, unservedEnrollment              sql.NullString
		pending, refusal, item, task, usagePool       sql.NullString
		quotaPool, quotaWindow, quotaSource           sql.NullString
		quotaInvocation, quotaReadingAt               sql.NullString
		quotaResetsAt, quotaSetAt, quotaAlternates    sql.NullString
		cordonedLaunch, prerequisites                 sql.NullString
		capacityReservation, capacityReserved         sql.NullInt64
		capacityBudget, capacityAhead                 sql.NullInt64
	)
	err := tx.tx.QueryRowContext(ctx, selectRunHoldSQL, runID).
		Scan(&storedRun, &invocation, &reason, &check, &agent, &stage, &launchDigest,
			&unservedPart, &unservedEnrollment,
			&pending, &refusal, &item, &task, &usagePool,
			&quotaPool, &quotaWindow, &quotaSource, &quotaInvocation, &quotaReadingAt, &quotaResetsAt, &quotaSetAt,
			&quotaAlternates,
			&capacityReservation, &capacityReserved, &capacityBudget, &capacityAhead,
			&cordonedLaunch, &prerequisites, &first, &last)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return domain.RunHoldObservation{}, false, nil
	case err != nil:
		return domain.RunHoldObservation{}, false, fmt.Errorf("get run hold %s: %w", runID, err)
	}
	firstAt, err := parseTime(first)
	if err != nil {
		return domain.RunHoldObservation{}, false,
			fmt.Errorf("get run hold %s first_observed_at %q: %w", runID, first, err)
	}
	lastAt, err := parseTime(last)
	if err != nil {
		return domain.RunHoldObservation{}, false,
			fmt.Errorf("get run hold %s last_observed_at %q: %w", runID, last, err)
	}
	h := domain.RunHoldObservation{
		RunID:           domain.RunID(storedRun),
		Reason:          domain.RunHoldReason(reason),
		FirstObservedAt: firstAt,
		LastObservedAt:  lastAt,
	}
	if invocation.Valid {
		id := domain.InvocationID(invocation.String)
		h.InvocationID = &id
	}
	switch {
	case check.Valid && check.String == retiredAttendedMarkCheck:
	case check.Valid:
		h.Detail = &domain.AdmissionRefusal{Check: domain.AdmissionCheck(check.String)}
		if agent.Valid {
			h.Detail.Agent = &agent.String
		}
		if stage.Valid {
			s := domain.StageName(stage.String)
			h.Detail.LaunchStage = &s
		}
		if launchDigest.Valid {
			d := domain.Digest(launchDigest.String)
			h.Detail.LaunchDigest = &d
		}
		switch {
		case unservedPart.Valid:
			h.Detail.Unserved = &domain.AdmissionUnserved{Part: domain.AgentSelectionPart(unservedPart.String)}
			if unservedEnrollment.Valid {
				id := domain.ClientEnrollmentID(unservedEnrollment.String)
				h.Detail.Unserved.EnrollmentID = &id
			}
		case unservedEnrollment.Valid:
			return domain.RunHoldObservation{}, false,
				fmt.Errorf("get run hold %s: unserved enrollment without its part: %w", runID, domain.ErrHoldDetailMismatch)
		}
	case agent.Valid || stage.Valid || launchDigest.Valid || unservedPart.Valid || unservedEnrollment.Valid:
		return domain.RunHoldObservation{}, false,
			fmt.Errorf("get run hold %s: detail without a check: %w", runID, domain.ErrHoldDetailMismatch)
	}
	switch {
	case pending.Valid:
		h.ImageUpkeep = &domain.ImageUpkeepHold{Pending: domain.ImageUpkeepPending(pending.String)}
		if refusal.Valid {
			id := domain.Digest(refusal.String)
			h.ImageUpkeep.RefusalRecordID = &id
		}
		if item.Valid {
			id := domain.ItemID(item.String)
			h.ImageUpkeep.ProposalItemID = &id
		}
		if task.Valid {
			id := domain.TaskID(task.String)
			h.ImageUpkeep.MaintenanceTaskID = &id
		}
	case refusal.Valid || item.Valid || task.Valid:
		return domain.RunHoldObservation{}, false,
			fmt.Errorf("get run hold %s: upkeep reference without a pending kind: %w",
				runID, domain.ErrHoldDetailMismatch)
	}
	if usagePool.Valid {
		pool := domain.UsagePoolID(usagePool.String)
		h.UsagePool = &pool
	}
	quota, err := readQuotaWindowHold(quotaPool, quotaWindow, quotaSource, quotaInvocation,
		quotaReadingAt, quotaResetsAt, quotaSetAt, quotaAlternates)
	if err != nil {
		return domain.RunHoldObservation{}, false, fmt.Errorf("get run hold %s: %w", runID, err)
	}
	h.QuotaWindow = quota
	capacity, err := readMachineCapacityHold(capacityReservation, capacityReserved, capacityBudget, capacityAhead)
	if err != nil {
		return domain.RunHoldObservation{}, false, fmt.Errorf("get run hold %s: %w", runID, err)
	}
	h.MachineCapacity = capacity
	if cordonedLaunch.Valid {
		h.CordonedLaunch = new(domain.CordonedLaunchHold)
		if err := json.Unmarshal([]byte(cordonedLaunch.String), h.CordonedLaunch); err != nil {
			return domain.RunHoldObservation{}, false,
				fmt.Errorf("get run hold %s cordoned_launch: %w", runID, errRowInconsistent)
		}
	}
	if prerequisites.Valid {
		h.Prerequisites = new(domain.PrerequisiteHold)
		if err := json.Unmarshal([]byte(prerequisites.String), h.Prerequisites); err != nil {
			return domain.RunHoldObservation{}, false,
				fmt.Errorf("get run hold %s prerequisites: %w", runID, err)
		}
	}
	if err := h.Validate(); err != nil {
		return domain.RunHoldObservation{}, false, fmt.Errorf("get run hold %s: %w", runID, err)
	}
	if h.RunID != runID {
		return domain.RunHoldObservation{}, false,
			fmt.Errorf("get run hold %s: row names run %q: %w", runID, h.RunID, domain.ErrParentKeyMismatch)
	}
	return h, true, nil
}

func readQuotaWindowHold(
	pool, window, source, invocation, readingAt, resetsAt, setAt, alternates sql.NullString,
) (*domain.QuotaWindowHold, error) {
	if !pool.Valid {
		if window.Valid || source.Valid || invocation.Valid || readingAt.Valid || resetsAt.Valid || setAt.Valid ||
			alternates.Valid {
			return nil, fmt.Errorf("quota window column without a pool: %w", domain.ErrHoldDetailMismatch)
		}
		return nil, nil
	}
	hold := &domain.QuotaWindowHold{
		Pool: domain.UsagePoolID(pool.String),
		ExhaustedMark: domain.ExhaustedMark{
			Window: window.String, Source: domain.ExhaustedMarkSource(source.String),
		},
	}
	if invocation.Valid {
		hold.InvocationID = new(domain.InvocationID(invocation.String))
	}
	for _, column := range []struct {
		name  string
		value sql.NullString
		into  **time.Time
	}{
		{"quota_reading_observed_at", readingAt, &hold.ReadingObservedAt},
		{"quota_resets_at", resetsAt, &hold.ResetsAt},
	} {
		if !column.value.Valid {
			continue
		}
		at, err := parseTime(column.value.String)
		if err != nil {
			return nil, fmt.Errorf("%s %q: %w", column.name, column.value.String, err)
		}
		*column.into = &at
	}
	if setAt.Valid {
		at, err := parseTime(setAt.String)
		if err != nil {
			return nil, fmt.Errorf("quota_set_at %q: %w", setAt.String, err)
		}
		hold.SetAt = at
	}
	if alternates.Valid {
		if err := json.Unmarshal([]byte(alternates.String), &hold.AlternateAgents); err != nil {
			return nil, fmt.Errorf("quota_alternate_agents: %w", errRowInconsistent)
		}
	}
	return hold, nil
}

func readMachineCapacityHold(reservation, reserved, budget, ahead sql.NullInt64) (*domain.MachineCapacityHold, error) {
	columns := []sql.NullInt64{reservation, reserved, budget, ahead}
	present := 0
	for _, column := range columns {
		if column.Valid {
			present++
		}
	}
	switch present {
	case 0:
		return nil, nil
	case len(columns):
		return &domain.MachineCapacityHold{
			ReservationMiB: int(reservation.Int64), ReservedMiB: int(reserved.Int64),
			BudgetMiB: int(budget.Int64), Ahead: int(ahead.Int64),
		}, nil
	}
	return nil, fmt.Errorf("machine capacity columns partly present: %w", domain.ErrHoldDetailMismatch)
}

func (tx *ReadTx) ObserveRun(
	ctx context.Context, runID domain.RunID,
) (domain.RunObservation, error) {
	milestones, err := tx.ListRunMilestones(ctx, runID)
	if err != nil {
		return domain.RunObservation{}, fmt.Errorf("observe run: %w", err)
	}
	hold, found, err := tx.GetRunHold(ctx, runID)
	if err != nil {
		return domain.RunObservation{}, fmt.Errorf("observe run: %w", err)
	}
	observations, err := tx.ListInvocationObservations(ctx, runID)
	if err != nil {
		return domain.RunObservation{}, fmt.Errorf("observe run: %w", err)
	}
	observation := domain.RunObservation{
		RunID:       runID,
		Milestones:  milestones,
		Invocations: observations,
	}
	if found {
		observation.Hold = &hold
	}
	if err := observation.Validate(); err != nil {
		return domain.RunObservation{}, fmt.Errorf("observe run %s: %w", runID, err)
	}
	return observation, nil
}
