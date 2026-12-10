package domain

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
)

func ValidateRunTransition(old, updated Run) error {
	if updated.ID != old.ID {
		return fmt.Errorf("run %s: identity would change from %s: %w", updated.ID, old.ID, ErrImmutableTransition)
	}
	if updated.TaskID != old.TaskID || updated.ProjectID != old.ProjectID || updated.SpecDigest != old.SpecDigest ||
		updated.PolicyDigest != old.PolicyDigest || updated.CampaignID != old.CampaignID ||
		updated.AttemptNumber != old.AttemptNumber || updated.AttemptReason != old.AttemptReason ||
		updated.ParentRunID != old.ParentRunID || !stagesExtend(old.Stages, updated.Stages) {
		return fmt.Errorf("run %s: fixed bindings or recorded history would change: %w", updated.ID, ErrImmutableTransition)
	}
	if old.Base != nil && (updated.Base == nil || *updated.Base != *old.Base) {
		return fmt.Errorf("run %s: recorded base would change: %w", updated.ID, ErrImmutableTransition)
	}
	return nil
}

func ValidateConversationTransition(old, updated Conversation) error {
	if updated.ID != old.ID {
		return fmt.Errorf("conversation %s: identity would change from %s: %w", updated.ID, old.ID, ErrImmutableTransition)
	}
	if len(updated.Messages) < len(old.Messages) {
		return fmt.Errorf("conversation %s: stored messages would be dropped: %w", updated.ID, ErrImmutableTransition)
	}
	same, err := jsonEqual(old.Messages, updated.Messages[:len(old.Messages)])
	if err != nil {
		return fmt.Errorf("conversation %s: %w", updated.ID, err)
	}
	if !same {
		return fmt.Errorf("conversation %s: stored messages would be rewritten: %w", updated.ID, ErrImmutableTransition)
	}
	return nil
}

func itemStatusSuccessors(status ItemStatus) []ItemStatus {
	switch status {
	case StatusOpen:
		return []ItemStatus{StatusResolved, StatusSuperseded, StatusDismissed, StatusExpired}
	case StatusResolved, StatusSuperseded, StatusDismissed, StatusExpired:
		return nil
	}
	return nil
}

func ValidateAttentionItemTransition(old, updated AttentionItem) error {
	if updated.ID != old.ID {
		return fmt.Errorf("attention item %s: identity would change from %s: %w", updated.ID, old.ID, ErrImmutableTransition)
	}
	sameSubject, err := jsonEqual(old.Subject, updated.Subject)
	if err != nil {
		return fmt.Errorf("attention item %s: %w", updated.ID, err)
	}
	if updated.ProjectID != old.ProjectID || updated.Type != old.Type || !sameSubject {
		return fmt.Errorf("attention item %s: fixed bindings would change: %w", updated.ID, ErrImmutableTransition)
	}
	if updated.ItemVersion <= old.ItemVersion {
		return fmt.Errorf("attention item %s: item_version %d does not advance stored %d: %w",
			updated.ID, updated.ItemVersion, old.ItemVersion, ErrStaleTransition)
	}
	if updated.Status != old.Status && !slices.Contains(itemStatusSuccessors(old.Status), updated.Status) {
		return fmt.Errorf("attention item %s: status %q is terminal and cannot become %q: %w",
			updated.ID, old.Status, updated.Status, ErrImmutableTransition)
	}
	if !timesEqual(updated.CreatedAt, old.CreatedAt) {
		return fmt.Errorf("attention item %s: recorded created_at would change: %w",
			updated.ID, ErrImmutableTransition)
	}
	sameReadiness, err := jsonEqual(old.Readiness, updated.Readiness)
	if err != nil {
		return fmt.Errorf("attention item %s: %w", updated.ID, err)
	}
	if !sameReadiness {
		return fmt.Errorf("attention item %s: readiness summary would change: %w",
			updated.ID, ErrImmutableTransition)
	}
	sameReadinessDetail, err := jsonEqual(old.ReadinessDetail, updated.ReadinessDetail)
	if err != nil {
		return fmt.Errorf("attention item %s: %w", updated.ID, err)
	}
	if !sameReadinessDetail {
		return fmt.Errorf("attention item %s: readiness detail would change: %w",
			updated.ID, ErrImmutableTransition)
	}
	sameYieldHistory, err := jsonEqual(old.YieldHistory, updated.YieldHistory)
	if err != nil {
		return fmt.Errorf("attention item %s: %w", updated.ID, err)
	}
	if !sameYieldHistory {
		return fmt.Errorf("attention item %s: review yield history would change: %w",
			updated.ID, ErrImmutableTransition)
	}
	if old.DecidedAt != nil && !timesEqual(updated.DecidedAt, old.DecidedAt) {
		return fmt.Errorf("attention item %s: recorded decided_at would change: %w",
			updated.ID, ErrImmutableTransition)
	}
	samePosture, err := jsonEqual(old.Posture, updated.Posture)
	if err != nil {
		return fmt.Errorf("attention item %s: %w", updated.ID, err)
	}
	if !samePosture {
		return fmt.Errorf("attention item %s: health posture would change: %w",
			updated.ID, ErrImmutableTransition)
	}
	sameSupersession, err := jsonEqual(old.BlockingSupersession, updated.BlockingSupersession)
	if err != nil {
		return fmt.Errorf("attention item %s: %w", updated.ID, err)
	}
	if !sameSupersession {
		return fmt.Errorf("attention item %s: blocking supersession would change: %w",
			updated.ID, ErrImmutableTransition)
	}
	sameReviewRecovery, err := jsonEqual(old.ReviewRecoveryBinding, updated.ReviewRecoveryBinding)
	if err != nil {
		return fmt.Errorf("attention item %s: %w", updated.ID, err)
	}
	if !sameReviewRecovery {
		return fmt.Errorf("attention item %s: review recovery binding would change: %w",
			updated.ID, ErrImmutableTransition)
	}
	if old.CodexReenrollmentRecoveryBinding != nil {
		sameReenrollment, err := jsonEqual(old.CodexReenrollmentRecoveryBinding, updated.CodexReenrollmentRecoveryBinding)
		if err != nil {
			return fmt.Errorf("attention item %s: %w", updated.ID, err)
		}
		if !sameReenrollment {
			return fmt.Errorf("attention item %s: codex re-enrollment recovery binding would change: %w",
				updated.ID, ErrImmutableTransition)
		}
	} else if updated.CodexReenrollmentRecoveryBinding != nil &&
		(old.Status != StatusOpen || updated.Status != StatusOpen || old.Type != AttentionSystemHealth) {
		return fmt.Errorf("attention item %s: codex re-enrollment recovery binding cannot be attached in this transition: %w",
			updated.ID, ErrImmutableTransition)
	}
	if !old.HostLossBinding.Equal(updated.HostLossBinding) &&
		(old.Status != StatusOpen || updated.Status != StatusOpen) {
		return fmt.Errorf("attention item %s: host loss binding would change as the item concludes: %w",
			updated.ID, ErrImmutableTransition)
	}
	sameConfigRecovery, err := jsonEqual(old.ReviewConfigurationRecovery, updated.ReviewConfigurationRecovery)
	if err != nil {
		return fmt.Errorf("attention item %s: %w", updated.ID, err)
	}
	if !sameConfigRecovery {
		return fmt.Errorf("attention item %s: review configuration recovery binding would change: %w",
			updated.ID, ErrImmutableTransition)
	}
	sameFindingAdjudication, err := jsonEqual(old.FindingAdjudication, updated.FindingAdjudication)
	if err != nil {
		return fmt.Errorf("attention item %s: %w", updated.ID, err)
	}
	if !sameFindingAdjudication {
		return fmt.Errorf("attention item %s: finding adjudication binding would change: %w",
			updated.ID, ErrImmutableTransition)
	}
	if old.BillableCostSoFar != nil {
		if updated.BillableCostSoFar == nil ||
			updated.BillableCostSoFar.Currency != old.BillableCostSoFar.Currency ||
			updated.BillableCostSoFar.Invocations < old.BillableCostSoFar.Invocations ||
			compareCanonicalDecimal(
				updated.BillableCostSoFar.Amount, old.BillableCostSoFar.Amount,
			) < 0 ||
			(old.BillableCostSoFar.Complete && !updated.BillableCostSoFar.Complete &&
				updated.BillableCostSoFar.Invocations == old.BillableCostSoFar.Invocations) {
			return fmt.Errorf("attention item %s: billable cost observations would regress: %w",
				updated.ID, ErrImmutableTransition)
		}
	}
	cardFacts := []struct {
		name       string
		oldPresent bool
		old        any
		updated    any
	}{
		{"execution_failure", old.ExecutionFailure != nil, old.ExecutionFailure, updated.ExecutionFailure},
		{"interpretation_failure", old.InterpretationFailure != nil, old.InterpretationFailure, updated.InterpretationFailure},
		{"diff_stats", old.DiffStats != nil, old.DiffStats, updated.DiffStats},
		{"blocked_on", old.BlockedOn != nil, old.BlockedOn, updated.BlockedOn},
		{"health_diagnostic", old.HealthDiagnostic != nil, old.HealthDiagnostic, updated.HealthDiagnostic},
		{"review_dispute", old.ReviewDispute != nil, old.ReviewDispute, updated.ReviewDispute},
		{"spec_revision", old.SpecRevision != nil, old.SpecRevision, updated.SpecRevision},
		{"agent_question", old.AgentQuestion != nil, old.AgentQuestion, updated.AgentQuestion},
		{"review_diminishing", old.ReviewDiminishing != nil, old.ReviewDiminishing, updated.ReviewDiminishing},
		{"alternate_agents", old.AlternateAgents != nil, old.AlternateAgents, updated.AlternateAgents},
	}
	for _, fact := range cardFacts {
		if !fact.oldPresent {
			continue
		}
		same, err := jsonEqual(fact.old, fact.updated)
		if err != nil {
			return fmt.Errorf("attention item %s %s: %w", updated.ID, fact.name, err)
		}
		if !same {
			return fmt.Errorf("attention item %s: %s would change: %w",
				updated.ID, fact.name, ErrImmutableTransition)
		}
	}
	if len(updated.ElapsedDeadlines) < len(old.ElapsedDeadlines) {
		return fmt.Errorf("attention item %s: elapsed deadlines would be dropped: %w",
			updated.ID, ErrImmutableTransition)
	}
	if len(old.ElapsedDeadlines) > 0 {
		sameElapsed, err := jsonEqual(old.ElapsedDeadlines, updated.ElapsedDeadlines[:len(old.ElapsedDeadlines)])
		if err != nil {
			return fmt.Errorf("attention item %s elapsed_deadlines: %w", updated.ID, err)
		}
		if !sameElapsed {
			return fmt.Errorf("attention item %s: elapsed deadlines would be rewritten: %w",
				updated.ID, ErrImmutableTransition)
		}
	}
	sameCheck, err := jsonEqual(old.RequiredCheck, updated.RequiredCheck)
	if err != nil {
		return fmt.Errorf("attention item %s required_check: %w", updated.ID, err)
	}
	if !sameCheck {
		if old.Status != StatusOpen {
			return fmt.Errorf("attention item %s: required check would change on a closed item: %w",
				updated.ID, ErrImmutableTransition)
		}
		if old.RequiredCheck != nil && (updated.RequiredCheck == nil ||
			updated.RequiredCheck.Reruns < old.RequiredCheck.Reruns) {
			return fmt.Errorf("attention item %s: required check reruns would decrease: %w",
				updated.ID, ErrImmutableTransition)
		}
	}
	if old.PublishBlock != nil && updated.PublishBlock == nil {
		return fmt.Errorf("attention item %s: publish_block would be removed: %w",
			updated.ID, ErrImmutableTransition)
	}
	if old.PRReference != nil {
		samePRReference, err := jsonEqual(old.PRReference, updated.PRReference)
		if err != nil {
			return fmt.Errorf("attention item %s: %w", updated.ID, err)
		}
		if !samePRReference {
			return fmt.Errorf("attention item %s: pr reference would change: %w",
				updated.ID, ErrImmutableTransition)
		}
	} else if updated.PRReference != nil &&
		(old.Type != AttentionPublishBlocked || old.Status != StatusOpen || updated.Status != StatusOpen) {
		return fmt.Errorf("attention item %s: pr reference cannot be attached in this transition: %w",
			updated.ID, ErrImmutableTransition)
	}
	if old.Status == StatusOpen && updated.Status != StatusOpen && updated.Conclusion == nil {
		return fmt.Errorf("attention item %s: status %q: %w", updated.ID, updated.Status, ErrConclusionMissing)
	}
	if old.Status != StatusOpen {
		sameConclusion, err := jsonEqual(old.Conclusion, updated.Conclusion)
		if err != nil {
			return fmt.Errorf("attention item %s: %w", updated.ID, err)
		}
		if !sameConclusion {
			return fmt.Errorf("attention item %s: recorded conclusion would change: %w",
				updated.ID, ErrImmutableTransition)
		}
	}
	return nil
}

func ValidateAttentionItemTimingUpdate(old, updated AttentionItem) error {
	if updated.ItemVersion != old.ItemVersion {
		return fmt.Errorf("attention item %s: timing update would move item_version %d to %d: %w",
			updated.ID, old.ItemVersion, updated.ItemVersion, ErrStaleTransition)
	}
	updated.Timing = old.Timing
	same, err := jsonEqual(old, updated)
	if err != nil {
		return fmt.Errorf("attention item %s: %w", updated.ID, err)
	}
	if !same {
		return fmt.Errorf("attention item %s: timing update would change more than timing: %w",
			updated.ID, ErrImmutableTransition)
	}
	return nil
}

func compareCanonicalDecimal(left, right string) int {
	leftWhole, leftFraction, _ := strings.Cut(left, ".")
	rightWhole, rightFraction, _ := strings.Cut(right, ".")
	if len(leftWhole) != len(rightWhole) {
		if len(leftWhole) < len(rightWhole) {
			return -1
		}
		return 1
	}
	if compared := strings.Compare(leftWhole, rightWhole); compared != 0 {
		return compared
	}
	width := max(len(leftFraction), len(rightFraction))
	for i := range width {
		leftDigit, rightDigit := byte('0'), byte('0')
		if i < len(leftFraction) {
			leftDigit = leftFraction[i]
		}
		if i < len(rightFraction) {
			rightDigit = rightFraction[i]
		}
		if leftDigit < rightDigit {
			return -1
		}
		if leftDigit > rightDigit {
			return 1
		}
	}
	return 0
}

func ValidateAttentionDeliveryTransition(old, updated AttentionDelivery) error {
	if updated.ItemID != old.ItemID || updated.DeviceID != old.DeviceID ||
		updated.Channel != old.Channel || updated.Attempt != old.Attempt {
		return fmt.Errorf("delivery %s/%s/%s/%d: identity would change from %s/%s/%s/%d: %w",
			updated.ItemID, updated.DeviceID, updated.Channel, updated.Attempt,
			old.ItemID, old.DeviceID, old.Channel, old.Attempt, ErrImmutableTransition)
	}
	if deliveryRank(updated.Status) <= deliveryRank(old.Status) {
		return fmt.Errorf("delivery %s/%s/%s/%d: delivery_status %q does not advance stored %q: %w",
			updated.ItemID, updated.DeviceID, updated.Channel, updated.Attempt, updated.Status, old.Status, ErrStaleTransition)
	}
	if !updated.SubmittedAt.Equal(old.SubmittedAt) ||
		(old.ChannelAcceptedAt != nil && !timesEqual(updated.ChannelAcceptedAt, old.ChannelAcceptedAt)) ||
		(old.OpenedAt != nil && !timesEqual(updated.OpenedAt, old.OpenedAt)) {
		return fmt.Errorf("delivery %s/%s/%s/%d: recorded receipts would change: %w",
			updated.ItemID, updated.DeviceID, updated.Channel, updated.Attempt, ErrImmutableTransition)
	}
	return nil
}

func deviceStatusSuccessors(status DeviceStatus) []DeviceStatus {
	switch status {
	case DeviceActive:
		return []DeviceStatus{DeviceRevoked}
	case DeviceRevoked:
		return nil
	}
	return nil
}

func ValidateDeviceTransition(old, updated Device) error {
	if updated.ID != old.ID {
		return fmt.Errorf("device %s: identity would change from %s: %w", updated.ID, old.ID, ErrImmutableTransition)
	}
	if !updated.PairedAt.Equal(old.PairedAt) {
		return fmt.Errorf("device %s: paired_at would change: %w", updated.ID, ErrImmutableTransition)
	}
	if updated.Scope != old.Scope {
		return fmt.Errorf("device %s: scope would change from %q: %w", updated.ID, old.Scope, ErrImmutableTransition)
	}
	if updated.Status != old.Status && !slices.Contains(deviceStatusSuccessors(old.Status), updated.Status) {
		return fmt.Errorf("device %s: status %q is terminal and cannot become %q: %w",
			updated.ID, old.Status, updated.Status, ErrImmutableTransition)
	}
	if old.RevokedAt != nil && !timesEqual(updated.RevokedAt, old.RevokedAt) {
		return fmt.Errorf("device %s: recorded revoked_at would change: %w", updated.ID, ErrImmutableTransition)
	}
	return nil
}

func ValidatePairingCodeTransition(old, updated PairingCode) error {
	if updated.CodeHash != old.CodeHash {
		return fmt.Errorf("pairing code %s: identity would change from %s: %w",
			updated.CodeHash, old.CodeHash, ErrImmutableTransition)
	}
	if !updated.CreatedAt.Equal(old.CreatedAt) || !updated.ExpiresAt.Equal(old.ExpiresAt) {
		return fmt.Errorf("pairing code %s: validity window would change: %w", updated.CodeHash, ErrImmutableTransition)
	}
	if updated.Scope != old.Scope {
		return fmt.Errorf("pairing code %s: scope would change from %q: %w", updated.CodeHash, old.Scope, ErrImmutableTransition)
	}
	if old.ConsumedAt != nil {
		sameDevice := old.DeviceID != nil && updated.DeviceID != nil && *updated.DeviceID == *old.DeviceID
		if !timesEqual(updated.ConsumedAt, old.ConsumedAt) || !sameDevice {
			return fmt.Errorf("pairing code %s: recorded consumption would change: %w", updated.CodeHash, ErrImmutableTransition)
		}
	}
	return nil
}

func stagesExtend(old, updated []Stage) bool {
	if len(updated) < len(old) {
		return false
	}
	for i, os := range old {
		ns := updated[i]
		if ns.ID != os.ID || ns.RunID != os.RunID || ns.Name != os.Name {
			return false
		}
		if len(ns.Attempts) < len(os.Attempts) {
			return false
		}
		for j, oa := range os.Attempts {
			if !sameAttempt(ns.Attempts[j], oa) {
				return false
			}
		}
	}
	return true
}

func jsonEqual(a, b any) (bool, error) {
	ab, err := json.Marshal(a)
	if err != nil {
		return false, err
	}
	bb, err := json.Marshal(b)
	if err != nil {
		return false, err
	}
	return string(ab) == string(bb), nil
}

func deliveryRank(status DeliveryStatus) int {
	switch status {
	case DeliverySubmitted:
		return 1
	case DeliveryChannelAccepted:
		return 2
	case DeliveryOpened:
		return 3
	}
	return 0
}

func timesEqual(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.Equal(*b)
}

func ValidateDecisionSurfaceTransition(old, updated DecisionSurface) error {
	if err := updated.Validate(); err != nil {
		return err
	}
	if updated.ItemID != old.ItemID {
		return fmt.Errorf("decision surface %s: item would change from %s: %w",
			updated.ItemID, old.ItemID, ErrImmutableTransition)
	}
	same, err := jsonEqual(decisionSurfaceFields(old), decisionSurfaceFields(updated))
	if err != nil {
		return fmt.Errorf("decision surface %s: %w", updated.ItemID, err)
	}
	switch {
	case updated.Epoch < old.Epoch:
		return fmt.Errorf("decision surface %s: epoch %d regresses stored %d: %w",
			updated.ItemID, updated.Epoch, old.Epoch, ErrStaleTransition)
	case updated.Epoch == old.Epoch && !same:
		return fmt.Errorf("decision surface %s: surface changed without advancing epoch %d: %w",
			updated.ItemID, old.Epoch, ErrStaleTransition)
	case updated.Epoch == old.Epoch+1 && same:
		return fmt.Errorf("decision surface %s: epoch %d advances with no surface change: %w",
			updated.ItemID, updated.Epoch, ErrDecisionSurfaceEpoch)
	case updated.Epoch > old.Epoch+1:
		return fmt.Errorf("decision surface %s: epoch %d skips stored %d: %w",
			updated.ItemID, updated.Epoch, old.Epoch, ErrDecisionSurfaceEpoch)
	}
	return nil
}

func decisionSurfaceFields(s DecisionSurface) DecisionSurface {
	s.Epoch = 0
	s.Digest = ""
	s.RequestedDecision = canonicalActions(s.RequestedDecision)
	s.PresentedArtifactDigests = canonicalDigests(s.PresentedArtifactDigests)
	return s
}
