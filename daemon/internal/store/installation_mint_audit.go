package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

type InstallationMintAudit struct {
	ID                      int64
	MintedAt                time.Time
	RegistrationID          int64
	InstallationID          int64
	Outcome                 string
	RequestedActions        string
	RequestedAdministration string
	RequestedContents       string
	RequestedEnvironments   string
	RequestedPullRequests   string
	RequestedMetadata       string
	GrantedActions          string
	GrantedAdministration   string
	GrantedContents         string
	GrantedEnvironments     string
	GrantedPullRequests     string
	GrantedMetadata         string
	ExpiresAt               *time.Time
}

const (
	recordInstallationMintAuditSQL = `
INSERT INTO publish_installation_mint_audits (
    minted_at, registration_id, installation_id, outcome,
    requested_contents, requested_pull_requests, requested_metadata,
    granted_contents, granted_pull_requests, granted_metadata,
    requested_actions, requested_administration, requested_environments,
    granted_actions, granted_administration, granted_environments,
    expires_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
	listInstallationMintAuditsSQL = `
SELECT id, minted_at, registration_id, installation_id, outcome,
    requested_contents, requested_pull_requests, requested_metadata,
    granted_contents, granted_pull_requests, granted_metadata,
    requested_actions, requested_administration, requested_environments,
    granted_actions, granted_administration, granted_environments,
    expires_at
FROM publish_installation_mint_audits ORDER BY id`
)

func (tx *InternalTx) RecordInstallationMint(ctx context.Context, rec InstallationMintAudit) (InstallationMintAudit, error) {
	if rec.RegistrationID <= 0 {
		return InstallationMintAudit{}, fmt.Errorf(
			"record installation mint audit: registration id %d is not positive", rec.RegistrationID)
	}
	if rec.InstallationID <= 0 {
		return InstallationMintAudit{}, fmt.Errorf(
			"record installation mint audit: installation id %d is not positive", rec.InstallationID)
	}
	if rec.Outcome == "" {
		return InstallationMintAudit{}, errors.New("record installation mint audit: empty outcome")
	}
	if rec.MintedAt.IsZero() {
		return InstallationMintAudit{}, errors.New("record installation mint audit: zero mint time")
	}
	if rec.ExpiresAt != nil && rec.ExpiresAt.IsZero() {
		return InstallationMintAudit{}, errors.New("record installation mint audit: present but zero expiry time")
	}
	rec.MintedAt = rec.MintedAt.UTC()
	var expiresAt any
	if rec.ExpiresAt != nil {
		utc := rec.ExpiresAt.UTC()
		rec.ExpiresAt = &utc
		expiresAt = formatTime(utc)
	}
	res, err := tx.tx.ExecContext(ctx, recordInstallationMintAuditSQL,
		formatTime(rec.MintedAt), rec.RegistrationID, rec.InstallationID, rec.Outcome,
		rec.RequestedContents, rec.RequestedPullRequests, rec.RequestedMetadata,
		rec.GrantedContents, rec.GrantedPullRequests, rec.GrantedMetadata,
		rec.RequestedActions, rec.RequestedAdministration, rec.RequestedEnvironments,
		rec.GrantedActions, rec.GrantedAdministration, rec.GrantedEnvironments,
		expiresAt)
	if err != nil {
		return InstallationMintAudit{}, fmt.Errorf("record installation mint audit: %w", err)
	}
	rec.ID, err = res.LastInsertId()
	if err != nil {
		return InstallationMintAudit{}, fmt.Errorf("record installation mint audit: %w", err)
	}
	return rec, nil
}

func (tx *ReadTx) ListInstallationMintAudits(ctx context.Context) ([]InstallationMintAudit, error) {
	rows, err := tx.tx.QueryContext(ctx, listInstallationMintAuditsSQL)
	if err != nil {
		return nil, fmt.Errorf("list installation mint audits: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var audits []InstallationMintAudit
	for rows.Next() {
		var (
			rec       InstallationMintAudit
			mintedAt  string
			expiresAt sql.NullString
		)
		if err := rows.Scan(&rec.ID, &mintedAt, &rec.RegistrationID, &rec.InstallationID, &rec.Outcome,
			&rec.RequestedContents, &rec.RequestedPullRequests, &rec.RequestedMetadata,
			&rec.GrantedContents, &rec.GrantedPullRequests, &rec.GrantedMetadata,
			&rec.RequestedActions, &rec.RequestedAdministration, &rec.RequestedEnvironments,
			&rec.GrantedActions, &rec.GrantedAdministration, &rec.GrantedEnvironments,
			&expiresAt); err != nil {
			return nil, fmt.Errorf("list installation mint audits: %w", err)
		}
		rec.MintedAt, err = parseTime(mintedAt)
		if err != nil {
			return nil, fmt.Errorf("list installation mint audits: stored minted_at invalid: %w", err)
		}
		if expiresAt.Valid {
			parsed, err := parseTime(expiresAt.String)
			if err != nil {
				return nil, fmt.Errorf("list installation mint audits: stored expires_at invalid: %w", err)
			}
			rec.ExpiresAt = &parsed
		}
		audits = append(audits, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list installation mint audits: %w", err)
	}
	return audits, nil
}
