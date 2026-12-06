package publish

import (
	"context"
	"errors"
	"fmt"
	"reflect"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/publicationrecord"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const IntentKindOutcome = publicationrecord.IntentKindOutcome

type Outcome = publicationrecord.Outcome

func DecodeOutcome(payload []byte) (Outcome, error) {
	return publicationrecord.DecodeOutcome(payload)
}

type OutcomeVerifier func(context.Context, Candidate, Identity, Outcome) error

func OutcomeKey(id Identity) string {
	return publicationrecord.OutcomeKey(id.Digest())
}

func LoadOutcome(
	ctx context.Context,
	st *store.Store,
	candidate Candidate,
	approvedRecipes map[domain.Digest]bool,
	verify OutcomeVerifier,
) (Outcome, bool, error) {
	if st == nil {
		return Outcome{}, false, errors.New("load publication outcome: nil store")
	}
	if verify == nil {
		return Outcome{}, false, errors.New("load publication outcome: nil live verifier")
	}
	identityInput, err := gatedCandidateIdentityInput(candidate, approvedRecipes)
	if err != nil {
		return Outcome{}, false, fmt.Errorf(
			"load publication outcome: evidence gate: %w", err,
		)
	}
	id, err := DeriveIdentity(identityInput)
	if err != nil {
		return Outcome{}, false, fmt.Errorf("load publication outcome: identity: %w", err)
	}
	branch, err := resolveBranch(id, candidate)
	if err != nil {
		return Outcome{}, false, err
	}
	key := OutcomeKey(id)
	var entry store.QueueEntry
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		entry, err = tx.GetInbox(ctx, key)
		return err
	}); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return Outcome{}, false, nil
		}
		return Outcome{}, false, err
	}
	if entry.IdempotencyKey != key || entry.Kind != IntentKindOutcome {
		return Outcome{}, false, fmt.Errorf(
			"publication outcome %q has kind %q", key, entry.Kind,
		)
	}
	outcome, err := DecodeOutcome(entry.Payload)
	if err != nil {
		return Outcome{}, false, fmt.Errorf("publication outcome %q: %w", key, err)
	}
	if outcome.Identity != id.Digest() {
		return Outcome{}, false, fmt.Errorf(
			"publication outcome %q carries identity %s", key, outcome.Identity,
		)
	}
	if outcome.Repo != candidate.Repo ||
		outcome.BaseRef != candidate.BaseRef ||
		outcome.HeadSHA != candidate.HeadSHA {
		return Outcome{}, false, fmt.Errorf(
			"publication outcome %q coordinates disagree with candidate",
			key,
		)
	}
	if outcome.Branch != branch || !reflect.DeepEqual(outcome.Successor, candidate.Successor) {
		return Outcome{}, false, fmt.Errorf("outcome branch %q differs from candidate branch %q: %w", outcome.Branch, branch, ErrPublicationConflict)
	}
	if err := verify(ctx, candidate, id, outcome); err != nil {
		return Outcome{}, false, fmt.Errorf(
			"publication outcome %q verification: %w", key, err,
		)
	}
	return outcome, true, nil
}
