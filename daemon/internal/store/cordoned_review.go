package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

type CordonedReviewProof struct {
	OperatingMode       domain.OperatingMode
	ConfigurationDigest domain.Digest
	Capabilities        domain.CapabilitySnapshot
}

const (
	listCordonedReviewAdmissionsSQL = `SELECT invocation_id FROM review_admissions WHERE runner_class = ?`
	codexReviewRequestExistsSQL     = `SELECT EXISTS (SELECT 1 FROM codex_review_requests WHERE invocation_id = ?)`
)

func (tx *WriteTx) RequireCordonedReviewPlace(
	ctx context.Context, admission domain.ReviewAdmission, proof CordonedReviewProof,
) error {
	if !admission.Cordoned() {
		return nil
	}
	choice, err := tx.chooseLaunchHost(ctx, hostCandidates{
		invocation: admission.InvocationID, run: admission.RunID,
		class: domain.BackendCordonedHostProcess, admittedAt: admission.AdmittedAt,
		hosts: []domain.ExecutionHostID{admission.Host()},
		proof: func(host domain.ExecutionHostID) error {
			return tx.requireCordonedReviewConformant(ctx, admission.InvocationID, host, proof)
		},
	})
	if err != nil {
		return fmt.Errorf("place cordoned review %q: %w", admission.InvocationID, err)
	}
	if choice.host == "" {
		return fmt.Errorf("cordoned review %q: host %q has no current %s proof: %w",
			admission.InvocationID, admission.Host(), domain.BackendCordonedHostProcess, ErrBackendNotConformant)
	}
	if choice.refusal != nil {
		return choice.refusal
	}
	if _, err := tx.tx.ExecContext(ctx, deleteLaunchWaitSQL, admission.InvocationID); err != nil {
		return fmt.Errorf("end cordoned review %q wait: %w", admission.InvocationID, err)
	}
	return nil
}

func (tx *ReadTx) requireCordonedReviewConformant(
	ctx context.Context, id domain.InvocationID, host domain.ExecutionHostID, proof CordonedReviewProof,
) error {
	return tx.requireCordonedClassConformant(ctx, fmt.Sprintf("cordoned review %q", id), host, proof)
}

func (tx *ReadTx) RequireCordonedClassConformant(
	ctx context.Context, host domain.ExecutionHostID, proof CordonedReviewProof,
) error {
	label := fmt.Sprintf("the %s class on host %q", domain.BackendCordonedHostProcess, host)
	if proof.OperatingMode != domain.ModeUnattended {
		return fmt.Errorf("%s: the daemon runs %s, and only an unattended daemon's proof counts: %w",
			label, proof.OperatingMode, ErrBackendNotConformant)
	}
	return tx.requireCordonedClassConformant(ctx, label, host, proof)
}

func (tx *ReadTx) requireCordonedClassConformant(
	ctx context.Context, label string, host domain.ExecutionHostID, proof CordonedReviewProof,
) error {
	if proof.OperatingMode != domain.ModeUnattended {
		return nil
	}
	if proof.ConfigurationDigest == "" {
		return fmt.Errorf("%s names no configuration: %w", label, domain.ErrAdmissionConfigurationMismatch)
	}
	return tx.requireConformantDeclaration(ctx, conformanceSubject{
		label:            label,
		host:             host,
		class:            domain.BackendCordonedHostProcess,
		digest:           proof.ConfigurationDigest,
		capabilities:     proof.Capabilities,
		perConfiguration: true,
	}, backendConformanceMint)
}

func (tx *ReadTx) runningCordonedReviews(ctx context.Context) ([]runningCordonedLaunch, error) {
	ids, err := queryIDs[domain.InvocationID](ctx, tx, listCordonedReviewAdmissionsSQL,
		domain.BackendCordonedHostProcess)
	if err != nil {
		return nil, fmt.Errorf("list cordoned review admissions: %w", err)
	}
	var running []runningCordonedLaunch
	review, err := tx.ActiveJudgmentReview(ctx)
	if err != nil {
		return nil, err
	}
	if review.ID != "" {
		running = append(running, runningCordonedLaunch{invocation: review.ID, host: domain.DaemonHostID, places: 1})
	}
	for _, id := range ids {
		held, err := tx.reviewSlotHeld(ctx, id)
		if err != nil {
			return nil, err
		}
		if !held {
			continue
		}
		admission, err := tx.GetReviewAdmission(ctx, id)
		if err != nil {
			return nil, fmt.Errorf("review admission %q: %w", id, err)
		}
		running = append(running, runningCordonedLaunch{invocation: id, host: admission.Host(), places: 1})
	}
	return running, nil
}

func (tx *ReadTx) cordonedReviewRequested(ctx context.Context, id domain.InvocationID) (bool, error) {
	admission, err := tx.GetReviewAdmission(ctx, id)
	if errors.Is(err, ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("review admission %q: %w", id, err)
	}
	if !admission.Cordoned() {
		return false, nil
	}
	var requested bool
	if err := tx.tx.QueryRowContext(ctx, codexReviewRequestExistsSQL, id).Scan(&requested); err != nil {
		return false, fmt.Errorf("cordoned review %q request: %w", id, err)
	}
	return requested, nil
}
