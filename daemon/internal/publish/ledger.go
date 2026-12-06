package publish

import (
	"context"
	"fmt"
	"reflect"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/publicationrecord"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const (
	IntentKindPublication = publicationrecord.IntentKindPublication
	IntentFormatCurrent   = publicationrecord.IntentFormatCurrent
)

type IntentLedger interface {
	Record(ctx context.Context, key, kind string, payload []byte, claim *Reservation) (prior []byte, recorded bool, err error)
}

type Intent = publicationrecord.Intent

func intentForCandidate(
	c Candidate,
	identity Identity,
	producingInvocationID domain.InvocationID,
) (Intent, error) {
	if c.AuthorizationID == nil {
		return Intent{}, fmt.Errorf("candidate carries no authorization binding: %w", ErrUnauthorizedPublication)
	}
	branch, err := resolveBranch(identity, c)
	if err != nil {
		return Intent{}, err
	}
	intent := Intent{
		FormatVersion:         publicationrecord.IntentFormatCurrent,
		Identity:              identity.Digest(),
		InvocationID:          c.InvocationID,
		Repo:                  c.Repo,
		BaseRef:               c.BaseRef,
		Branch:                branch,
		SourceHeadSHA:         c.HeadSHA,
		AuthorizationID:       *c.AuthorizationID,
		ProducingInvocationID: producingInvocationID,
	}
	if c.DispositionHistory != nil {
		digest, err := c.DispositionHistory.digest()
		if err != nil {
			return Intent{}, fmt.Errorf("digest disposition history: %w", err)
		}
		intent.DispositionHistoryDigest = digest
	}
	if producingInvocationID != "" {
		intent.ReservationRunID = c.RunID
	}
	if c.Successor != nil {
		intent.FormatVersion = publicationrecord.IntentFormatSuccessor
		copy := *c.Successor
		intent.Successor = &copy
	}
	if err := intent.Validate(); err != nil {
		return Intent{}, err
	}
	return intent, nil
}

func ValidateIntentDispositionHistory(intent Intent, c Candidate) error {
	if c.DispositionHistory == nil {
		if intent.DispositionHistoryDigest != "" {
			return fmt.Errorf("intent has disposition history but candidate does not: %w", ErrPublicationConflict)
		}
		return nil
	}
	digest, err := c.DispositionHistory.digest()
	if err != nil {
		return err
	}
	if intent.DispositionHistoryDigest != digest {
		return fmt.Errorf("intent disposition history changed: %w", ErrPublicationConflict)
	}
	return nil
}

func intentsCompatible(committed, proposed Intent) bool {
	return reflect.DeepEqual(committed, proposed)
}

func DecodeIntent(payload []byte) (Intent, error) {
	return publicationrecord.DecodeIntent(payload)
}

func DecodeStoredIntent(entry store.QueueEntry) (Intent, error) {
	intent, err := DecodeIntent(entry.Payload)
	if err != nil {
		return Intent{}, err
	}
	if intent.FormatVersion != entry.PayloadVersion {
		return Intent{}, fmt.Errorf(
			"intent payload format %d disagrees with outbox format %d: %w",
			intent.FormatVersion, entry.PayloadVersion, domain.ErrParentKeyMismatch,
		)
	}
	return intent, nil
}

func IntentKey(invocationID domain.InvocationID, kind string) (string, error) {
	return publicationrecord.IntentKey(invocationID, kind)
}
