package reviewstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/reviewjournal"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

const (
	JournalFormatName    = "freeside.review.journal"
	JournalFormatWrite   = 1
	JournalFormatReadMin = 1
	JournalFormatReadMax = 1
)

func MarshalRecord(value any) ([]byte, error) {
	body, err := json.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("marshal Codex review journal: %w", err)
	}
	return body, nil
}

func DecodeRecord[T any](body []byte) (T, error) {
	var value T
	if err := strictjson.Decode(body, &value, strictjson.TolerateInvalidUTF8, strictjson.NoLimit); err != nil {
		if errors.Is(err, strictjson.ErrTrailingData) {
			return value, errors.New("decode Codex review journal: trailing JSON value")
		}
		return value, fmt.Errorf("decode Codex review journal: %w", err)
	}
	return value, nil
}

func ClassifyMutation(err error) error {
	if errors.Is(err, store.ErrImmutableConflict) {
		return errors.Join(runnerio.ErrConformance, err)
	}
	return err
}

func VerifyBody(record store.CodexReviewOpaqueRecord) error {
	bodyDigest := contentaddr.Sum(record.Body)
	if record.BodyDigest != bodyDigest {
		return fmt.Errorf(
			"persisted body digest %q does not match %q", record.BodyDigest, bodyDigest)
	}
	return nil
}

func VerifyStateBody(record store.CodexReviewOpaqueRecord) error {
	authority := make([]byte, 0, len(record.State)+1+len(record.Body))
	authority = append(authority, record.State...)
	authority = append(authority, 0)
	authority = append(authority, record.Body...)
	bodyDigest := contentaddr.Sum(authority)
	if record.BodyDigest != bodyDigest {
		return fmt.Errorf(
			"persisted state/body digest %q does not match %q", record.BodyDigest, bodyDigest)
	}
	return nil
}

type Journal struct {
	store *store.Store
}

var _ reviewjournal.Journal = (*Journal)(nil)

func New(st *store.Store) *Journal { return &Journal{store: st} }

func (a *Journal) PutCodexReviewRequest(
	ctx context.Context, id string, request exec.ReviewRequest,
) error {
	if err := request.Validate(); err != nil {
		return err
	}
	body, err := MarshalRecord(request)
	if err != nil {
		return err
	}
	return ClassifyMutation(a.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.RecordCodexReviewRequest(ctx, id, body)
	}))
}

func (a *Journal) GetCodexReviewRequest(
	ctx context.Context, id string,
) (exec.ReviewRequest, error) {
	var record store.CodexReviewOpaqueRecord
	err := a.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		record, err = tx.GetCodexReviewRequest(ctx, id)
		return err
	})
	if errors.Is(err, store.ErrNotFound) {
		return exec.ReviewRequest{}, exec.ErrUnknownInvocation
	}
	if err != nil {
		return exec.ReviewRequest{}, err
	}
	if err := VerifyBody(record); err != nil {
		return exec.ReviewRequest{}, errors.Join(reviewjournal.ErrCodexReviewRequestRejected, err)
	}
	request, err := DecodeRecord[exec.ReviewRequest](record.Body)
	if err != nil {
		return exec.ReviewRequest{}, errors.Join(reviewjournal.ErrCodexReviewRequestRejected, err)
	}
	if err := request.Validate(); err != nil {
		return exec.ReviewRequest{}, errors.Join(reviewjournal.ErrCodexReviewRequestRejected, err)
	}
	return request, nil
}

func (a *Journal) PutCodexReviewOutcome(
	ctx context.Context, id string, outcome reviewjournal.CodexReviewSourceOutcome,
) error {
	if err := outcome.Validate(); err != nil {
		return err
	}
	if outcome.InvocationID != domain.InvocationID(id) {
		return domain.ErrParentKeyMismatch
	}
	body, err := MarshalRecord(outcome)
	if err != nil {
		return err
	}
	return ClassifyMutation(a.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.RecordCodexReviewOutcome(ctx, id, body)
	}))
}

func (a *Journal) GetCodexReviewOutcome(
	ctx context.Context, id string,
) (reviewjournal.CodexReviewSourceOutcome, bool, error) {
	var record store.CodexReviewOpaqueRecord
	err := a.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		record, err = tx.GetCodexReviewOutcome(ctx, id)
		return err
	})
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return reviewjournal.CodexReviewSourceOutcome{}, false, reviewjournal.ErrCodexReviewOutcomeNotFound
		}
		return reviewjournal.CodexReviewSourceOutcome{}, false, err
	}
	if err := VerifyStateBody(record); err != nil {
		return reviewjournal.CodexReviewSourceOutcome{}, false, errors.Join(
			reviewjournal.ErrCodexReviewOutcomeRejected, err)
	}
	outcome, err := DecodeRecord[reviewjournal.CodexReviewSourceOutcome](record.Body)
	if err != nil {
		return reviewjournal.CodexReviewSourceOutcome{}, false,
			errors.Join(reviewjournal.ErrCodexReviewOutcomeRejected, err)
	}
	if err := outcome.Validate(); err != nil {
		return reviewjournal.CodexReviewSourceOutcome{}, false,
			errors.Join(reviewjournal.ErrCodexReviewOutcomeRejected, err)
	}
	if outcome.InvocationID != domain.InvocationID(id) {
		return reviewjournal.CodexReviewSourceOutcome{}, false,
			errors.Join(reviewjournal.ErrCodexReviewOutcomeRejected, domain.ErrParentKeyMismatch)
	}
	return outcome, record.State == "ready", nil
}

func (a *Journal) MarkCodexReviewOutcomeReady(ctx context.Context, id string) error {
	return ClassifyMutation(a.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.MarkCodexReviewOutcomeReady(ctx, id)
	}))
}
