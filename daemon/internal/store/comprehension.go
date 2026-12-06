package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

const (
	upsertDeviceCapabilityContractSQL = `
INSERT INTO device_capability_contracts (device_id, digest, body, registered_at)
VALUES (?, ?, ?, ?)
ON CONFLICT (device_id) DO UPDATE SET
    digest        = excluded.digest,
    body          = excluded.body,
    registered_at = excluded.registered_at`
	selectDeviceCapabilityContractSQL = `
SELECT digest, body FROM device_capability_contracts WHERE device_id = ?`
	insertDecisionActionSurfaceSQL = `
INSERT INTO decision_action_surfaces
    (digest, device_id, item_id, item_decision_surface_digest,
     client_capability_digest, body, derived_at)
VALUES (?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (digest) DO NOTHING`
	selectDecisionActionSurfaceBodySQL = `
SELECT body FROM decision_action_surfaces WHERE digest = ?`
	insertComprehensionEventSQL = `
INSERT INTO comprehension_events
    (device_id, event_id, item_id, kind, item_decision_surface_digest,
     decision_action_surface_digest, command_id, occurred_at, sequence,
     received_at, body)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (device_id, event_id) DO NOTHING`
	selectComprehensionEventBodySQL = `
SELECT body FROM comprehension_events WHERE device_id = ? AND event_id = ?`
	insertComprehensionDefectSQL = `
INSERT INTO comprehension_defects (item_id, claim_digest, recorded_at, reason)
VALUES (?, ?, ?, ?)
ON CONFLICT (item_id, claim_digest, recorded_at) DO NOTHING`
	listComprehensionEventsSQL = `
SELECT body FROM comprehension_events
ORDER BY item_id, occurred_at, device_id, event_id`
	listDecisionActionSurfacesSQL = `
SELECT body FROM decision_action_surfaces ORDER BY digest`
	listComprehensionDefectsSQL = `
SELECT item_id, claim_digest, recorded_at, reason
FROM comprehension_defects ORDER BY item_id, claim_digest, recorded_at`
	listDecidedCommandsSQL = `
SELECT c.body,
       json_extract(ai.body, '$.type'),
       json_extract(ai.body, '$.decided_at'),
       ai.subject_run_id
FROM commands c
JOIN attention_items ai ON ai.id = c.item_id
ORDER BY c.command_id`
)

func (tx *WriteTx) PutDeviceCapabilityContract(
	ctx context.Context, contract domain.ClientCapabilityContract, registeredAt time.Time,
) error {
	body, err := encode(contract)
	if err != nil {
		return fmt.Errorf("put device capability contract %q: %w", contract.DeviceID, err)
	}
	if _, err := tx.tx.ExecContext(ctx, upsertDeviceCapabilityContractSQL,
		contract.DeviceID, contract.Digest, body, formatTime(registeredAt)); err != nil {
		return fmt.Errorf("put device capability contract %q: %w", contract.DeviceID, err)
	}
	return nil
}

func (tx *ReadTx) GetDeviceCapabilityContract(
	ctx context.Context, deviceID domain.DeviceID,
) (domain.ClientCapabilityContract, error) {
	var digest string
	var body []byte
	err := tx.tx.QueryRowContext(ctx, selectDeviceCapabilityContractSQL, deviceID).Scan(&digest, &body)
	if err != nil {
		return domain.ClientCapabilityContract{}, fmt.Errorf(
			"get device capability contract %q: %w", deviceID, notFoundOr(err))
	}
	contract, err := decode[domain.ClientCapabilityContract](body)
	if err != nil {
		return domain.ClientCapabilityContract{}, fmt.Errorf(
			"get device capability contract %q: %w", deviceID, err)
	}
	if contract.DeviceID != deviceID || string(contract.Digest) != digest {
		return domain.ClientCapabilityContract{}, fmt.Errorf(
			"get device capability contract %q: %w", deviceID, errRowInconsistent)
	}
	return contract, nil
}

func (tx *WriteTx) PutDecisionActionSurface(
	ctx context.Context, surface domain.DecisionActionSurface, derivedAt time.Time,
) (domain.DecisionActionSurface, error) {
	body, err := encode(surface)
	if err != nil {
		return domain.DecisionActionSurface{}, fmt.Errorf(
			"put decision action surface %q: %w", surface.Digest, err)
	}
	inserted, err := tx.putImmutableInserted(ctx, insertDecisionActionSurfaceSQL,
		[]any{
			surface.Digest, surface.DeviceID, surface.ItemID, surface.ItemDecisionSurfaceDigest,
			surface.ClientCapabilityDigest, body, formatTime(derivedAt),
		},
		selectDecisionActionSurfaceBodySQL, []any{surface.Digest}, body)
	if err != nil {
		return domain.DecisionActionSurface{}, fmt.Errorf(
			"put decision action surface %q: %w", surface.Digest, err)
	}
	if inserted {
		return surface, nil
	}
	return tx.GetDecisionActionSurface(ctx, surface.Digest)
}

func (tx *ReadTx) GetDecisionActionSurface(
	ctx context.Context, digest domain.Digest,
) (domain.DecisionActionSurface, error) {
	var body []byte
	err := tx.tx.QueryRowContext(ctx, selectDecisionActionSurfaceBodySQL, digest).Scan(&body)
	if err != nil {
		return domain.DecisionActionSurface{}, fmt.Errorf(
			"get decision action surface %q: %w", digest, notFoundOr(err))
	}
	surface, err := decode[domain.DecisionActionSurface](body)
	if err != nil {
		return domain.DecisionActionSurface{}, fmt.Errorf(
			"get decision action surface %q: %w", digest, err)
	}
	if surface.Digest != digest {
		return domain.DecisionActionSurface{}, fmt.Errorf(
			"get decision action surface %q: %w", digest, errRowInconsistent)
	}
	return surface, nil
}

func (tx *InternalTx) RecordComprehensionEvent(
	ctx context.Context, event domain.ComprehensionEvent,
) (domain.ComprehensionEvent, error) {
	body, err := encode(event)
	if err != nil {
		return domain.ComprehensionEvent{}, fmt.Errorf(
			"record comprehension event %q/%q: %w", event.DeviceID, event.EventID, err)
	}
	var surfaceDigest, commandID any
	if event.DecisionActionSurfaceDigest != nil {
		surfaceDigest = string(*event.DecisionActionSurfaceDigest)
	}
	if event.CommandID != "" {
		commandID = event.CommandID
	}
	if _, err := tx.tx.ExecContext(ctx, insertComprehensionEventSQL,
		event.DeviceID, event.EventID, event.ItemID, string(event.Kind),
		event.ItemDecisionSurfaceDigest, surfaceDigest, commandID,
		formatTime(event.OccurredAt), event.Sequence, formatTime(event.ReceivedAt), body,
	); err != nil {
		return domain.ComprehensionEvent{}, fmt.Errorf(
			"record comprehension event %q/%q: %w", event.DeviceID, event.EventID, err)
	}
	var storedBody []byte
	if err := tx.tx.QueryRowContext(ctx, selectComprehensionEventBodySQL,
		event.DeviceID, event.EventID).Scan(&storedBody); err != nil {
		return domain.ComprehensionEvent{}, fmt.Errorf(
			"record comprehension event %q/%q: %w", event.DeviceID, event.EventID, err)
	}
	stored, err := decode[domain.ComprehensionEvent](storedBody)
	if err != nil {
		return domain.ComprehensionEvent{}, fmt.Errorf(
			"record comprehension event %q/%q: %w", event.DeviceID, event.EventID, err)
	}
	if stored.DeviceID != event.DeviceID || stored.EventID != event.EventID {
		return domain.ComprehensionEvent{}, fmt.Errorf(
			"record comprehension event %q/%q: %w", event.DeviceID, event.EventID, errRowInconsistent)
	}
	return stored, nil
}

func (tx *InternalTx) RecordComprehensionDefect(
	ctx context.Context, defect domain.ComprehensionDefect,
) error {
	if err := defect.Validate(); err != nil {
		return fmt.Errorf("record comprehension defect %q: %w", defect.ItemID, err)
	}
	if _, err := tx.tx.ExecContext(ctx, insertComprehensionDefectSQL,
		defect.ItemID, defect.ClaimDigest, formatTime(defect.RecordedAt), defect.Reason,
	); err != nil {
		return fmt.Errorf("record comprehension defect %q: %w", defect.ItemID, err)
	}
	return nil
}

type DecidedCommand struct {
	Command      domain.Command
	ItemType     domain.AttentionType
	DecidedAt    time.Time
	SubjectRunID domain.RunID
}

type ComprehensionReadTx struct {
	tx *sql.Tx
}

func (s *Store) ReadComprehension(ctx context.Context, fn func(*ComprehensionReadTx) error) error {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return fmt.Errorf("begin comprehension read: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := fn(&ComprehensionReadTx{tx: tx}); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit comprehension read: %w", err)
	}
	return nil
}

func (tx *ComprehensionReadTx) ListComprehensionEvents(ctx context.Context) ([]domain.ComprehensionEvent, error) {
	events, err := queryAll(ctx, tx.tx, func(row scanner) (domain.ComprehensionEvent, error) {
		var body []byte
		if err := row.Scan(&body); err != nil {
			return domain.ComprehensionEvent{}, err
		}
		return decode[domain.ComprehensionEvent](body)
	}, listComprehensionEventsSQL)
	if err != nil {
		return nil, fmt.Errorf("list comprehension events: %w", err)
	}
	return events, nil
}

func (tx *ComprehensionReadTx) ListDecisionActionSurfaces(ctx context.Context) ([]domain.DecisionActionSurface, error) {
	surfaces, err := queryAll(ctx, tx.tx, func(row scanner) (domain.DecisionActionSurface, error) {
		var body []byte
		if err := row.Scan(&body); err != nil {
			return domain.DecisionActionSurface{}, err
		}
		return decode[domain.DecisionActionSurface](body)
	}, listDecisionActionSurfacesSQL)
	if err != nil {
		return nil, fmt.Errorf("list decision action surfaces: %w", err)
	}
	return surfaces, nil
}

func (tx *ComprehensionReadTx) ListComprehensionDefects(ctx context.Context) ([]domain.ComprehensionDefect, error) {
	defects, err := queryAll(ctx, tx.tx, func(row scanner) (domain.ComprehensionDefect, error) {
		var itemID, claimDigest, recordedAt, reason string
		if err := row.Scan(&itemID, &claimDigest, &recordedAt, &reason); err != nil {
			return domain.ComprehensionDefect{}, err
		}
		parsed, err := parseTime(recordedAt)
		if err != nil {
			return domain.ComprehensionDefect{}, err
		}
		defect := domain.ComprehensionDefect{
			ItemID: domain.ItemID(itemID), ClaimDigest: domain.Digest(claimDigest),
			RecordedAt: parsed, Reason: reason,
		}
		if err := defect.Validate(); err != nil {
			return domain.ComprehensionDefect{}, err
		}
		return defect, nil
	}, listComprehensionDefectsSQL)
	if err != nil {
		return nil, fmt.Errorf("list comprehension defects: %w", err)
	}
	return defects, nil
}

func (tx *ComprehensionReadTx) ListDecidedCommands(ctx context.Context) ([]DecidedCommand, error) {
	decided, err := queryAll(ctx, tx.tx, func(s scanner) (DecidedCommand, error) {
		var (
			body       []byte
			itemType   string
			decidedAt  sql.NullString
			subjectRun sql.NullString
		)
		if err := s.Scan(&body, &itemType, &decidedAt, &subjectRun); err != nil {
			return DecidedCommand{}, err
		}
		command, _, _, err := decodeStoredCommand(body)
		if err != nil {
			return DecidedCommand{}, err
		}
		row := DecidedCommand{
			Command:      command,
			ItemType:     domain.AttentionType(itemType),
			SubjectRunID: domain.RunID(subjectRun.String),
		}
		if decidedAt.Valid && decidedAt.String != "" {
			parsed, err := parseTime(decidedAt.String)
			if err != nil {
				return DecidedCommand{}, err
			}
			row.DecidedAt = parsed
		}
		return row, nil
	}, listDecidedCommandsSQL)
	if err != nil {
		return nil, fmt.Errorf("list decided commands: %w", err)
	}
	return decided, nil
}

func decodeComprehensionRows(ctx context.Context, s *Store) error {
	return s.ReadComprehension(ctx, func(tx *ComprehensionReadTx) error {
		if err := discard(tx.ListComprehensionEvents(ctx)); err != nil {
			return err
		}
		return discard(tx.ListComprehensionDefects(ctx))
	})
}
