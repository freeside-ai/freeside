package store

import (
	"context"
	"errors"
	"fmt"
	"time"
)

type MintAudit struct {
	ID                      int64
	MintedAt                time.Time
	RegistrationID          int64
	InstallationID          int64
	RepositoryID            int64
	Repo                    string
	RequestedActions        string
	RequestedAdministration string
	RequestedContents       string
	RequestedEnvironments   string
	RequestedPullRequests   string
	RequestedMetadata       string
	RequestedIssues         string
	RequestedWorkflows      string
	GrantedActions          string
	GrantedAdministration   string
	GrantedContents         string
	GrantedEnvironments     string
	GrantedPullRequests     string
	GrantedMetadata         string
	GrantedIssues           string
	GrantedWorkflows        string
	ExpiresAt               time.Time
}

const (
	recordMintAuditSQL = `
INSERT INTO publish_mint_audits (
    minted_at, registration_id, installation_id, repository_id, repo,
    requested_contents, requested_pull_requests, requested_metadata,
    granted_contents, granted_pull_requests, granted_metadata,
    requested_actions, requested_administration, requested_environments,
    granted_actions, granted_administration, granted_environments,
    requested_issues, granted_issues,
    requested_workflows, granted_workflows,
    expires_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
	listMintAuditsSQL = `
SELECT id, minted_at, registration_id, installation_id, repository_id, repo,
    requested_contents, requested_pull_requests, requested_metadata,
    granted_contents, granted_pull_requests, granted_metadata,
    requested_actions, requested_administration, requested_environments,
    granted_actions, granted_administration, granted_environments,
    requested_issues, granted_issues,
    requested_workflows, granted_workflows,
    expires_at
FROM publish_mint_audits ORDER BY id`
)

func (tx *InternalTx) RecordMintAudit(ctx context.Context, rec MintAudit) (MintAudit, error) {
	if rec.Repo == "" {
		return MintAudit{}, errors.New("record mint audit: empty repo")
	}
	if rec.RegistrationID <= 0 {
		return MintAudit{}, fmt.Errorf("record mint audit %q: registration id %d is not positive",
			rec.Repo, rec.RegistrationID)
	}
	if rec.InstallationID <= 0 {
		return MintAudit{}, fmt.Errorf("record mint audit %q: installation id %d is not positive",
			rec.Repo, rec.InstallationID)
	}
	if rec.RepositoryID <= 0 {
		return MintAudit{}, fmt.Errorf("record mint audit %q: repository id %d is not positive",
			rec.Repo, rec.RepositoryID)
	}
	if rec.MintedAt.IsZero() || rec.ExpiresAt.IsZero() {
		return MintAudit{}, fmt.Errorf("record mint audit %q: zero mint or expiry time", rec.Repo)
	}
	rec.MintedAt = rec.MintedAt.UTC()
	rec.ExpiresAt = rec.ExpiresAt.UTC()
	res, err := tx.tx.ExecContext(ctx, recordMintAuditSQL,
		formatTime(rec.MintedAt), rec.RegistrationID, rec.InstallationID, rec.RepositoryID, rec.Repo,
		rec.RequestedContents, rec.RequestedPullRequests, rec.RequestedMetadata,
		rec.GrantedContents, rec.GrantedPullRequests, rec.GrantedMetadata,
		rec.RequestedActions, rec.RequestedAdministration, rec.RequestedEnvironments,
		rec.GrantedActions, rec.GrantedAdministration, rec.GrantedEnvironments,
		rec.RequestedIssues, rec.GrantedIssues,
		rec.RequestedWorkflows, rec.GrantedWorkflows,
		formatTime(rec.ExpiresAt))
	if err != nil {
		return MintAudit{}, fmt.Errorf("record mint audit %q: %w", rec.Repo, err)
	}
	rec.ID, err = res.LastInsertId()
	if err != nil {
		return MintAudit{}, fmt.Errorf("record mint audit %q: %w", rec.Repo, err)
	}
	return rec, nil
}

func (tx *ReadTx) ListMintAudits(ctx context.Context) ([]MintAudit, error) {
	rows, err := tx.tx.QueryContext(ctx, listMintAuditsSQL)
	if err != nil {
		return nil, fmt.Errorf("list mint audits: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var audits []MintAudit
	for rows.Next() {
		var (
			rec       MintAudit
			mintedAt  string
			expiresAt string
		)
		if err := rows.Scan(&rec.ID, &mintedAt, &rec.RegistrationID, &rec.InstallationID, &rec.RepositoryID, &rec.Repo,
			&rec.RequestedContents, &rec.RequestedPullRequests, &rec.RequestedMetadata,
			&rec.GrantedContents, &rec.GrantedPullRequests, &rec.GrantedMetadata,
			&rec.RequestedActions, &rec.RequestedAdministration, &rec.RequestedEnvironments,
			&rec.GrantedActions, &rec.GrantedAdministration, &rec.GrantedEnvironments,
			&rec.RequestedIssues, &rec.GrantedIssues,
			&rec.RequestedWorkflows, &rec.GrantedWorkflows,
			&expiresAt); err != nil {
			return nil, fmt.Errorf("list mint audits: %w", err)
		}
		rec.MintedAt, err = parseTime(mintedAt)
		if err != nil {
			return nil, fmt.Errorf("list mint audits: stored minted_at invalid: %w", err)
		}
		rec.ExpiresAt, err = parseTime(expiresAt)
		if err != nil {
			return nil, fmt.Errorf("list mint audits: stored expires_at invalid: %w", err)
		}
		audits = append(audits, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list mint audits: %w", err)
	}
	return audits, nil
}
