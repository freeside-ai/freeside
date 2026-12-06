package publish

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

const IntentKindReservation = "publish.invocation_reservation"

func ReservationBackupPayloadDigests(entry store.QueueEntry) ([]domain.Digest, error) {
	if entry.Kind != IntentKindReservation {
		return nil, domain.ErrParentKeyMismatch
	}
	reservation, err := DecodeReservation(entry.Payload)
	if err != nil {
		return nil, err
	}
	key, err := reservation.Key()
	if err != nil {
		return nil, err
	}
	if entry.IdempotencyKey != key {
		return nil, domain.ErrParentKeyMismatch
	}
	return nil, nil
}

func PublicationBackupPayloadDigests(entry store.QueueEntry) ([]domain.Digest, error) {
	if entry.Kind != IntentKindPublication {
		return nil, domain.ErrParentKeyMismatch
	}
	intent, err := DecodeStoredIntent(entry)
	if err != nil {
		return nil, err
	}
	key, err := IntentKey(intent.InvocationID, IntentKindPublication)
	if err != nil {
		return nil, err
	}
	if entry.IdempotencyKey != key {
		return nil, domain.ErrParentKeyMismatch
	}
	return nil, nil
}

const reservationVersion = "freeside-publication-reservation/v1"

type Reservation struct {
	Version      string              `json:"version"`
	InvocationID domain.InvocationID `json:"invocation_id"`
	RunID        domain.RunID        `json:"run_id"`
}

func NewReservation(invocationID domain.InvocationID, runID domain.RunID) (Reservation, error) {
	r := Reservation{
		Version:      reservationVersion,
		InvocationID: invocationID,
		RunID:        runID,
	}
	if err := r.Validate(); err != nil {
		return Reservation{}, err
	}
	return r, nil
}

func (r Reservation) Validate() error {
	if r.Version != reservationVersion {
		return fmt.Errorf("reservation: version %q is not %q", r.Version, reservationVersion)
	}
	if r.InvocationID == "" {
		return errors.New("reservation: empty invocation id")
	}
	if r.RunID == "" {
		return errors.New("reservation: empty run id")
	}
	return nil
}

func (r Reservation) Encode() ([]byte, error) {
	if err := r.Validate(); err != nil {
		return nil, err
	}
	payload, err := json.Marshal(r)
	if err != nil {
		return nil, fmt.Errorf("reservation: encode: %w", err)
	}
	return payload, nil
}

func DecodeReservation(payload []byte) (Reservation, error) {
	var r Reservation
	if err := strictjson.Decode(payload, &r, strictjson.TolerateInvalidUTF8, strictjson.NoLimit); err != nil {
		if errors.Is(err, strictjson.ErrTrailingData) {
			return Reservation{}, errors.New("reservation: decode: trailing data after the reservation")
		}
		return Reservation{}, fmt.Errorf("reservation: decode: %w", err)
	}
	if err := r.Validate(); err != nil {
		return Reservation{}, err
	}
	return r, nil
}

func (r Reservation) Key() (string, error) {
	return IntentKey(r.InvocationID, IntentKindPublication)
}

func (r Reservation) Same(other Reservation) bool {
	return r == other
}

func candidateReservationClaim(c Candidate) (*Reservation, error) {
	if c.RunID == "" {
		return nil, nil
	}
	claim, err := NewReservation(c.InvocationID, c.RunID)
	if err != nil {
		return nil, err
	}
	return &claim, nil
}

type ReservationReader interface {
	GetOutbox(ctx context.Context, key string) (store.QueueEntry, error)
}

type ReservationTx interface {
	ReservationReader
	EnqueueOutbox(ctx context.Context, key, kind string, payload []byte) (store.QueueEntry, bool, error)
}

type invocationState string

const (
	invocationFree      invocationState = "free"
	invocationReserved  invocationState = "reserved"
	invocationCommitted invocationState = "committed"
)

var allInvocationStates = []invocationState{
	invocationFree, invocationReserved, invocationCommitted,
}

func (s invocationState) valid() bool {
	switch s {
	case invocationFree, invocationReserved, invocationCommitted:
		return true
	default:
		return false
	}
}

func unhandledInvocationState(s invocationState) error {
	if s.valid() {
		return fmt.Errorf("publication invocation state %q is unhandled", s)
	}
	return fmt.Errorf(
		"publication invocation state %q is not one of %v", s, allInvocationStates)
}

func classifyInvocation(
	ctx context.Context,
	reader ReservationReader,
	claim Reservation,
) (invocationState, store.QueueEntry, error) {
	if err := claim.Validate(); err != nil {
		return "", store.QueueEntry{}, err
	}
	key, err := claim.Key()
	if err != nil {
		return "", store.QueueEntry{}, err
	}
	entry, err := reader.GetOutbox(ctx, key)
	if errors.Is(err, store.ErrNotFound) {
		return invocationFree, store.QueueEntry{}, nil
	}
	if err != nil {
		return "", store.QueueEntry{}, fmt.Errorf("read publication invocation %q: %w", key, err)
	}
	if entry.IdempotencyKey != key {
		return "", store.QueueEntry{}, fmt.Errorf(
			"publication invocation %q read back key %q: %w",
			key, entry.IdempotencyKey, domain.ErrParentKeyMismatch,
		)
	}
	if entry.Quarantined() {
		return "", store.QueueEntry{}, fmt.Errorf(
			"publication invocation %q is quarantined: %w", key, ErrUnauthorizedPublication,
		)
	}
	switch entry.Kind {
	case IntentKindReservation:
		held, err := DecodeReservation(entry.Payload)
		if err != nil {
			return "", store.QueueEntry{}, fmt.Errorf(
				"publication invocation %q: %w: %w", key, err, domain.ErrParentKeyMismatch,
			)
		}
		if !held.Same(claim) {
			return "", store.QueueEntry{}, fmt.Errorf(
				"publication invocation %q is reserved by run %q: %w",
				key, held.RunID, ErrInvocationReserved,
			)
		}
		return invocationReserved, entry, nil
	case IntentKindPublication:
		intent, err := DecodeStoredIntent(entry)
		if err != nil {
			return "", store.QueueEntry{}, fmt.Errorf(
				"publication invocation %q: %w: %w", key, err, domain.ErrParentKeyMismatch,
			)
		}
		if intent.InvocationID != claim.InvocationID {
			return "", store.QueueEntry{}, fmt.Errorf(
				"publication intent %q names invocation %q: %w",
				key, intent.InvocationID, domain.ErrParentKeyMismatch,
			)
		}
		return invocationCommitted, entry, nil
	}
	return "", store.QueueEntry{}, fmt.Errorf(
		"publication invocation %q holds kind %q: %w",
		key, entry.Kind, domain.ErrParentKeyMismatch,
	)
}

func CheckInvocationAvailable(ctx context.Context, reader ReservationReader, claim Reservation) error {
	state, _, err := classifyInvocation(ctx, reader, claim)
	if err != nil {
		return err
	}
	switch state {
	case invocationFree, invocationReserved:
		return nil
	case invocationCommitted:
		key, keyErr := claim.Key()
		if keyErr != nil {
			return keyErr
		}
		return fmt.Errorf(
			"publication invocation %q already has a publisher intent: %w",
			key, domain.ErrParentKeyMismatch,
		)
	}
	return unhandledInvocationState(state)
}

func ClaimInvocation(ctx context.Context, tx ReservationTx, claim Reservation) error {
	state, _, err := classifyInvocation(ctx, tx, claim)
	if err != nil {
		return err
	}
	switch state {
	case invocationReserved, invocationCommitted:
		return nil
	case invocationFree:
		return insertReservation(ctx, tx, claim)
	}
	return unhandledInvocationState(state)
}

func insertReservation(ctx context.Context, tx ReservationTx, claim Reservation) error {
	key, err := claim.Key()
	if err != nil {
		return err
	}
	payload, err := claim.Encode()
	if err != nil {
		return err
	}
	entry, _, err := tx.EnqueueOutbox(ctx, key, IntentKindReservation, payload)
	if err != nil {
		return fmt.Errorf("reserve publication invocation %q: %w", key, err)
	}
	if entry.IdempotencyKey != key || entry.Kind != IntentKindReservation ||
		!bytes.Equal(entry.Payload, payload) {
		return fmt.Errorf(
			"publication invocation %q holds kind %q after reserving: %w",
			key, entry.Kind, ErrInvocationReserved,
		)
	}
	return nil
}
