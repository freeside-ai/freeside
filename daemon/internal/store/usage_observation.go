package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
)

type runBillableCost struct {
	usdMicros     int64
	invocationIDs []domain.InvocationID
	present       bool
	completeUnits bool
}

func (tx *ReadTx) projectRunBillableCost(
	ctx context.Context, runID domain.RunID,
) (runBillableCost, error) {
	observations, err := queryAll(ctx, tx.tx, scanUsageObservation, listRunUsageObservationsSQL, runID)
	if err != nil {
		return runBillableCost{}, fmt.Errorf("list run usage observations %q: %w", runID, err)
	}
	totals, err := domain.ProjectRunUsage(observations)
	if err != nil {
		return runBillableCost{}, err
	}
	projection := runBillableCost{completeUnits: true}
	for _, total := range totals {
		if total.Kind != domain.UsageMeasurementBillableCost {
			continue
		}
		projection.present = true
		if total.Unit != "usd_micros" {
			projection.completeUnits = false
			continue
		}
		if total.Quantity > math.MaxInt64-projection.usdMicros {
			return runBillableCost{}, domain.ErrUsageQuantityOverflow
		}
		projection.usdMicros += total.Quantity
	}
	invocations := make(map[domain.InvocationID]struct{})
	for _, observation := range observations {
		if observation.Kind == domain.UsageMeasurementBillableCost {
			invocations[domain.InvocationID(observation.InvocationID)] = struct{}{}
		}
	}
	projection.invocationIDs = make([]domain.InvocationID, 0, len(invocations))
	for invocationID := range invocations {
		projection.invocationIDs = append(projection.invocationIDs, invocationID)
	}
	slices.Sort(projection.invocationIDs)
	return projection, nil
}

func (tx *ReadTx) BillableCostSoFar(
	ctx context.Context, runID domain.RunID,
) (*domain.CostSoFar, error) {
	projection, err := tx.projectRunBillableCost(ctx, runID)
	if err != nil {
		return nil, err
	}
	if !projection.present {
		return nil, nil
	}
	observedInvocations := make(map[domain.InvocationID]struct{})
	for _, invocationID := range projection.invocationIDs {
		observedInvocations[invocationID] = struct{}{}
	}
	admittedInvocations, err := tx.runAdmittedInvocations(ctx, runID)
	if err != nil {
		return nil, err
	}
	complete := projection.completeUnits
	for _, invocationID := range admittedInvocations {
		if _, ok := observedInvocations[invocationID]; !ok {
			complete = false
			break
		}
	}
	return &domain.CostSoFar{
		Currency: "USD", Amount: usdMicrosDecimal(projection.usdMicros),
		Invocations: len(observedInvocations), Complete: complete,
	}, nil
}

func (tx *ReadTx) InvocationUsage(
	ctx context.Context, runID domain.RunID,
) ([]domain.InvocationUsage, error) {
	observations, err := queryAll(ctx, tx.tx, scanUsageObservation, listRunUsageObservationsSQL, runID)
	if err != nil {
		return nil, fmt.Errorf("list run usage observations %q: %w", runID, err)
	}
	admitted, err := tx.runAdmittedInvocations(ctx, runID)
	if err != nil {
		return nil, err
	}
	return domain.ProjectInvocationUsage(admitted, observations)
}

func (tx *ReadTx) runAdmittedInvocations(
	ctx context.Context, runID domain.RunID,
) ([]domain.InvocationID, error) {
	var ids []domain.InvocationID
	admissions, err := tx.ListRunExecutionAdmissionRecords(ctx, runID)
	if err != nil {
		return nil, err
	}
	for _, admission := range admissions {
		ids = append(ids, admission.InvocationID)
	}
	reviews, err := tx.ListReviewRecords(ctx, runID)
	if err != nil {
		return nil, err
	}
	for _, review := range reviews {
		ids = append(ids, review.InvocationID)
	}
	failures, err := tx.ListReviewFailures(ctx, runID)
	if err != nil {
		return nil, err
	}
	for _, failure := range failures {
		ids = append(ids, failure.InvocationID)
	}
	slices.Sort(ids)
	return slices.Compact(ids), nil
}

func usdMicrosDecimal(micros int64) string {
	whole, fraction := micros/1_000_000, micros%1_000_000
	if fraction == 0 {
		return fmt.Sprintf("%d", whole)
	}
	fractionText := strings.TrimRight(fmt.Sprintf("%06d", fraction), "0")
	return fmt.Sprintf("%d.%s", whole, fractionText)
}

const (
	appendUsageObservationSQL = `INSERT INTO usage_observations
		(invocation_id, run_id, agent_digest, launch_digest, treatment_digest,
		 pricing_revision, source, kind, metric, unit, quantity, sequence, observed_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT DO NOTHING`
	selectUsageObservationContentSQL = `SELECT unit, quantity, observed_at
		FROM usage_observations
		WHERE invocation_id = ? AND source = ? AND kind = ? AND metric = ? AND sequence = ?`
	listRunUsageObservationsSQL = `SELECT invocation_id, run_id, agent_digest,
		launch_digest, treatment_digest, pricing_revision, source, kind, metric,
		unit, quantity, sequence, observed_at
		FROM usage_observations WHERE run_id = ?
		ORDER BY invocation_id, source, kind, metric, sequence`
	listUsageObservationsByTreatmentSQL = `SELECT invocation_id, run_id,
		agent_digest, launch_digest, treatment_digest, pricing_revision, source,
		kind, metric, unit, quantity, sequence, observed_at
		FROM usage_observations
		ORDER BY invocation_id, source, kind, metric, sequence`
)

func (tx *WriteTx) AppendUsageObservations(
	ctx context.Context,
	invocationID domain.InvocationID,
	measurements []exec.UsageMeasurement,
) (int, error) {
	if len(measurements) == 0 {
		return 0, nil
	}
	runID, binding, found, err := tx.usageAttribution(ctx, invocationID)
	if err != nil {
		return 0, fmt.Errorf("append usage observations %q: %w", invocationID, err)
	}
	if !found {
		return 0, nil
	}

	inserted := 0
	for i, measurement := range measurements {
		if err := measurement.Validate(); err != nil {
			return 0, fmt.Errorf("append usage observations %q measurement %d: %w",
				invocationID, i, err)
		}
		observation := domain.UsageObservation{
			InvocationID:    string(invocationID),
			RunID:           string(runID),
			AgentDigest:     binding.AgentDigest,
			LaunchDigest:    binding.LaunchDigest,
			TreatmentDigest: binding.TreatmentDigest,
			PricingRevision: observationPricingRevision(binding),
			Source:          measurement.Source,
			Kind:            measurement.Kind,
			Metric:          measurement.Metric,
			Unit:            measurement.Unit,
			Quantity:        measurement.Quantity,
			Sequence:        measurement.Sequence,
			ObservedAt:      measurement.ObservedAt,
		}
		if err := observation.Validate(); err != nil {
			return 0, fmt.Errorf("append usage observations %q measurement %d: %w",
				invocationID, i, err)
		}
		result, err := tx.tx.ExecContext(ctx, appendUsageObservationSQL,
			observation.InvocationID, observation.RunID, observation.AgentDigest,
			observation.LaunchDigest, observation.TreatmentDigest,
			observation.PricingRevision, observation.Source, observation.Kind,
			observation.Metric, observation.Unit, observation.Quantity,
			observation.Sequence, formatTime(observation.ObservedAt))
		if err != nil {
			return 0, fmt.Errorf("append usage observation %q %s/%s/%s/%d: %w",
				invocationID, observation.Source, observation.Kind,
				observation.Metric, observation.Sequence, err)
		}
		changed, err := result.RowsAffected()
		if err != nil {
			return 0, fmt.Errorf("append usage observation %q %s/%s/%s/%d: %w",
				invocationID, observation.Source, observation.Kind,
				observation.Metric, observation.Sequence, err)
		}
		if changed == 1 {
			inserted++
			continue
		}
		if err := tx.requireMatchingUsageObservation(ctx, observation); err != nil {
			return 0, err
		}
	}
	return inserted, nil
}

func (tx *InternalTx) usageAttribution(
	ctx context.Context, invocationID domain.InvocationID,
) (domain.RunID, domain.AdmissionAgentBinding, bool, error) {
	execution, err := tx.GetExecutionAdmissionRecord(ctx, invocationID)
	if err == nil {
		if execution.AgentBinding == nil {
			return "", domain.AdmissionAgentBinding{}, false, nil
		}
		return execution.RunID, *execution.AgentBinding, true, nil
	}
	if !errors.Is(err, ErrNotFound) {
		return "", domain.AdmissionAgentBinding{}, false, err
	}
	review, err := tx.GetReviewAdmission(ctx, invocationID)
	if errors.Is(err, ErrNotFound) {
		return "", domain.AdmissionAgentBinding{}, false, nil
	}
	if err != nil {
		return "", domain.AdmissionAgentBinding{}, false, err
	}
	return review.RunID, review.AgentBinding, true, nil
}

func (tx *InternalTx) requireMatchingUsageObservation(
	ctx context.Context, observation domain.UsageObservation,
) error {
	var unit, observedAt string
	var quantity int64
	err := tx.tx.QueryRowContext(ctx, selectUsageObservationContentSQL,
		observation.InvocationID, observation.Source, observation.Kind,
		observation.Metric, observation.Sequence).Scan(&unit, &quantity, &observedAt)
	if err != nil {
		return fmt.Errorf("read existing usage observation %q %s/%s/%s/%d: %w",
			observation.InvocationID, observation.Source, observation.Kind,
			observation.Metric, observation.Sequence, err)
	}
	if unit != observation.Unit || quantity != observation.Quantity ||
		observedAt != formatTime(observation.ObservedAt) {
		return fmt.Errorf("append usage observation %q %s/%s/%s/%d: %w",
			observation.InvocationID, observation.Source, observation.Kind,
			observation.Metric, observation.Sequence, domain.ErrUsageObservationConflict)
	}
	return nil
}

type UsageReadTx struct {
	tx *sql.Tx
}

func (tx *UsageReadTx) ListRunUsageObservations(
	ctx context.Context, runID domain.RunID,
) ([]domain.UsageObservation, error) {
	observations, err := queryAll(ctx, tx.tx, scanUsageObservation, listRunUsageObservationsSQL, runID)
	if err != nil {
		return nil, fmt.Errorf("list run usage observations %q: %w", runID, err)
	}
	return observations, nil
}

func (tx *UsageReadTx) ListUsageObservationsByTreatment(
	ctx context.Context,
) ([]domain.UsageObservation, error) {
	observations, err := queryAll(ctx, tx.tx, scanUsageObservation, listUsageObservationsByTreatmentSQL)
	if err != nil {
		return nil, fmt.Errorf("list usage observations by treatment: %w", err)
	}
	return observations, nil
}

func scanUsageObservation(row scanner) (domain.UsageObservation, error) {
	var observation domain.UsageObservation
	var observedAt string
	if err := row.Scan(
		&observation.InvocationID, &observation.RunID,
		&observation.AgentDigest, &observation.LaunchDigest,
		&observation.TreatmentDigest, &observation.PricingRevision,
		&observation.Source, &observation.Kind, &observation.Metric,
		&observation.Unit, &observation.Quantity, &observation.Sequence,
		&observedAt,
	); err != nil {
		return domain.UsageObservation{}, err
	}
	parsed, err := parseTime(observedAt)
	if err != nil {
		return domain.UsageObservation{}, err
	}
	observation.ObservedAt = parsed
	if err := observation.Validate(); err != nil {
		return domain.UsageObservation{}, err
	}
	return observation, nil
}

const unpricedRevision = "none"

func observationPricingRevision(binding domain.AdmissionAgentBinding) string {
	if binding.PricingRevision == "" {
		return unpricedRevision
	}
	return binding.PricingRevision
}

func decodeUsageObservationRows(ctx context.Context, s *Store) error {
	var runs []rowKey
	if err := s.Read(ctx, func(tx *ReadTx) error {
		var err error
		runs, err = tx.storedKeys(ctx, `SELECT DISTINCT run_id FROM usage_observations`, "s")
		return err
	}); err != nil {
		return err
	}
	return s.ReadUsage(ctx, func(tx *UsageReadTx) error {
		for _, run := range runs {
			if err := discard(tx.ListRunUsageObservations(ctx, domain.RunID(run.s[0]))); err != nil {
				return err
			}
		}
		return nil
	})
}
