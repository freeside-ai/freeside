package publish

import (
	"bytes"
	"context"
	"errors"
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/publicationrecord"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

var errPublicationIntentCorrupt = errors.New("outbox intent payload disagrees with its idempotency key")

var errPublicationIntentDiverged = errors.New("resolved candidate does not match the recorded intent")

var errPublicationOutcomeConflict = errors.New("outcome inbox key holds a different record")

type RecoveryCandidate struct {
	Candidate             Candidate
	ProducingInvocationID domain.InvocationID
	ApprovedRecipes       map[domain.Digest]bool
	PublishHead           func(context.Context, GatedHead) error
}

type CandidateResolver interface {
	Resolve(ctx context.Context, intent Intent) (RecoveryCandidate, error)
}

func DrainPendingPublications(ctx context.Context, s *store.Store, p *Publisher, resolve CandidateResolver) (int, error) {
	return drainPendingPublications(ctx, s, p, resolve, "")
}

func DrainPublicationIntent(
	ctx context.Context,
	s *store.Store,
	p *Publisher,
	resolve CandidateResolver,
	invocationID domain.InvocationID,
) (int, error) {
	key, err := IntentKey(invocationID, IntentKindPublication)
	if err != nil {
		return 0, fmt.Errorf("drain publication: %w", err)
	}
	return drainPendingPublications(ctx, s, p, resolve, key)
}

func finalizePublicationResult(
	ctx context.Context,
	s *store.Store,
	candidate Candidate,
	result Result,
	producingInvocationID domain.InvocationID,
) error {
	identity, err := deriveCandidateIdentity(candidate)
	if err != nil {
		return fmt.Errorf("derive candidate identity: %w", err)
	}
	expected, err := intentForCandidate(
		candidate, identity, producingInvocationID,
	)
	if err != nil {
		return err
	}
	key, err := IntentKey(candidate.InvocationID, IntentKindPublication)
	if err != nil {
		return err
	}
	return finalizePublicationEntry(ctx, s, key, expected, result)
}

func drainPendingPublications(
	ctx context.Context,
	s *store.Store,
	p *Publisher,
	resolve CandidateResolver,
	targetKey string,
) (int, error) {
	var pending []store.QueueEntry
	err := s.Read(ctx, func(tx *store.ReadTx) error {
		entries, err := tx.ListPendingOutbox(ctx, IntentKindPublication)
		if err != nil {
			return err
		}
		pending = entries
		return nil
	})
	if err != nil {
		return 0, fmt.Errorf("drain publications: %w", err)
	}

	dispatched := 0
	for _, entry := range pending {
		if targetKey != "" && entry.IdempotencyKey != targetKey {
			continue
		}
		intent, err := DecodeStoredIntent(entry)
		if err != nil {
			return dispatched, fmt.Errorf("drain publications: intent %q payload: %w", entry.IdempotencyKey, err)
		}
		key, err := IntentKey(intent.InvocationID, IntentKindPublication)
		if err != nil {
			return dispatched, fmt.Errorf("drain publications: intent %q: %w", entry.IdempotencyKey, err)
		}
		if key != entry.IdempotencyKey {
			return dispatched, fmt.Errorf("drain publications: intent %q payload names invocation %q: %w",
				entry.IdempotencyKey, intent.InvocationID, errPublicationIntentCorrupt)
		}

		recovered, err := resolve.Resolve(ctx, intent)
		if err != nil {
			return dispatched, fmt.Errorf("drain publications: resolve %q: %w", entry.IdempotencyKey, err)
		}
		cand := recovered.Candidate

		if cand.InvocationID != intent.InvocationID {
			return dispatched, fmt.Errorf("drain publications: intent %q resolved to invocation %q: %w",
				entry.IdempotencyKey, cand.InvocationID, errPublicationIntentDiverged)
		}
		derived, err := deriveCandidateIdentity(cand)
		if err != nil {
			return dispatched, fmt.Errorf("drain publications: intent %q resolved candidate: %w", entry.IdempotencyKey, err)
		}
		if derived.Digest() != intent.Identity {
			return dispatched, fmt.Errorf("drain publications: intent %q resolved to identity %s: %w",
				entry.IdempotencyKey, derived.Digest(), errPublicationIntentDiverged)
		}
		if err := ValidateIntentBranch(intent, cand, derived); err != nil {
			return dispatched, err
		}
		if cand.AuthorizationID == nil || *cand.AuthorizationID != intent.AuthorizationID {
			return dispatched, fmt.Errorf("drain publications: intent %q committed authorization %s, resolved candidate carries %s: %w",
				entry.IdempotencyKey, intent.AuthorizationID, derefDigest(cand.AuthorizationID), errPublicationIntentDiverged)
		}
		if recovered.ProducingInvocationID != intent.ProducingInvocationID {
			return dispatched, fmt.Errorf(
				"drain publications: intent %q committed producing invocation %q, resolved candidate carries %q: %w",
				entry.IdempotencyKey, intent.ProducingInvocationID,
				recovered.ProducingInvocationID, errPublicationIntentDiverged,
			)
		}
		if intent.ReservationRunID != "" && cand.RunID != intent.ReservationRunID {
			return dispatched, fmt.Errorf(
				"drain publications: intent %q committed reserving run %q, resolved candidate carries %q: %w",
				entry.IdempotencyKey, intent.ReservationRunID,
				cand.RunID, errPublicationIntentDiverged,
			)
		}
		if recovered.PublishHead == nil {
			return dispatched, fmt.Errorf(
				"drain publications: resolve %q returned no head transport",
				entry.IdempotencyKey,
			)
		}

		var result Result
		if intent.ProducingInvocationID == "" {
			result, err = p.PublishAfterGate(
				ctx, cand, recovered.ApprovedRecipes, recovered.PublishHead,
			)
		} else {
			source := intent.ProducingInvocationID
			result, err = p.publish(
				ctx, cand, recovered.ApprovedRecipes,
				recovered.PublishHead, &source,
			)
		}
		if err != nil {
			return dispatched, fmt.Errorf("drain publications: publish %q: %w", entry.IdempotencyKey, err)
		}

		if err := finalizePublicationEntry(
			ctx, s, entry.IdempotencyKey, intent, result,
		); err != nil {
			return dispatched, fmt.Errorf("drain publications: finalize %q: %w", entry.IdempotencyKey, err)
		}
		dispatched++
	}
	return dispatched, nil
}

func finalizePublicationEntry(
	ctx context.Context,
	s *store.Store,
	key string,
	intent Intent,
	result Result,
) error {
	if result.Identity.Digest() != intent.Identity || result.Branch != publicationrecord.ExpectedBranch(intent) {
		return fmt.Errorf("publication intent %q disagrees with returned result: %w",
			key, errPublicationIntentDiverged)
	}
	outcome := Outcome{
		Identity:         result.Identity.Digest(),
		Repo:             intent.Repo,
		BaseRef:          intent.BaseRef,
		HeadSHA:          intent.SourceHeadSHA,
		Branch:           result.Branch,
		PRNumber:         result.PRNumber,
		EvidenceEligible: true,
		Successor:        intent.Successor,
	}
	payload, err := outcome.Encode()
	if err != nil {
		return fmt.Errorf("outcome %q: %w", key, err)
	}

	outcomeKey := OutcomeKey(result.Identity)
	return s.WriteInternal(ctx, func(tx *store.InternalTx) error {
		entry, err := tx.GetOutbox(ctx, key)
		if err != nil {
			return fmt.Errorf("read publication intent %q: %w", key, err)
		}
		if entry.IdempotencyKey != key || entry.Kind != IntentKindPublication {
			return fmt.Errorf("publication intent %q has kind %q: %w",
				key, entry.Kind, errPublicationIntentCorrupt)
		}
		if entry.Quarantined() {
			return fmt.Errorf("publication intent %q is quarantined: %w",
				key, errPublicationIntentDiverged)
		}
		committed, err := DecodeStoredIntent(entry)
		if err != nil {
			return fmt.Errorf("publication intent %q payload: %w", key, err)
		}
		if !intentsCompatible(committed, intent) {
			return fmt.Errorf("publication intent %q changed before finalization: %w",
				key, errPublicationIntentDiverged)
		}
		if err := tx.MarkOutboxDispatched(ctx, key); err != nil {
			return err
		}
		existing, _, err := tx.RecordInbox(ctx, outcomeKey, IntentKindOutcome, payload)
		if err != nil {
			return err
		}
		if existing.IdempotencyKey != outcomeKey ||
			existing.Kind != IntentKindOutcome ||
			!bytes.Equal(existing.Payload, payload) {
			return fmt.Errorf("outcome key %s: %w", outcomeKey, errPublicationOutcomeConflict)
		}
		return nil
	})
}

func derefDigest(d *domain.Digest) domain.Digest {
	if d == nil {
		return "none"
	}
	return *d
}

func deriveCandidateIdentity(c Candidate) (Identity, error) {
	digests := make([]domain.Digest, len(c.Artifacts))
	for i, a := range c.Artifacts {
		digests[i] = a.Digest
	}
	return DeriveIdentity(IdentityInput{
		Repo:            c.Repo,
		BaseRef:         c.BaseRef,
		SourceHeadSHA:   c.HeadSHA,
		ArtifactDigests: digests,
		RecipeDigest:    c.RecipeDigest,
	})
}
