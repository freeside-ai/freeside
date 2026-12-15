package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

type TrustProfileRecord struct {
	Profile    domain.AutomationTrustProfile
	RecordedAt time.Time
}

type CurrentTrustProfileInspection struct {
	Repo                string
	Profile             domain.AutomationTrustProfile
	ReconstructionError error
}

type WorkflowAuditRecord struct {
	ID    int64                `json:"id"`
	Audit domain.WorkflowAudit `json:"audit"`
}

type WorkflowAuditReview struct {
	Profile       domain.AutomationTrustProfile `json:"profile"`
	Approved      WorkflowAuditReviewSide       `json:"approved"`
	Observed      WorkflowAuditReviewSide       `json:"observed"`
	ChangedFields []string                      `json:"changed_fields"`
}

type WorkflowAuditReviewSide struct {
	Audit    WorkflowAuditRecord          `json:"audit"`
	Evidence domain.WorkflowAuditEvidence `json:"evidence"`
}

const (
	recordTrustProfileSQL = `
INSERT INTO trust_profiles (profile_digest, repo, recorded_at, body)
VALUES (?, ?, ?, ?)
ON CONFLICT (profile_digest) DO NOTHING`
	recordTrustProfileActivationSQL = `
INSERT INTO trust_profile_activations (
    repo, profile_digest, workflow_audit_digest, activated_at
)
VALUES (?, ?, ?, ?)`
	getTrustProfileSQL   = `SELECT repo, recorded_at, body FROM trust_profiles WHERE profile_digest = ?`
	listTrustProfilesSQL = `
SELECT profile_digest, repo, recorded_at, body FROM trust_profiles
WHERE repo = ? ORDER BY rowid`
	latestTrustProfileSQL = `
SELECT p.profile_digest, p.repo, p.recorded_at, p.body
FROM trust_profile_activations AS a
JOIN trust_profiles AS p
  ON p.repo = a.repo AND p.profile_digest = a.profile_digest
WHERE a.repo = ? ORDER BY a.id DESC LIMIT 1`
	inspectLatestTrustProfilesSQL = `
SELECT a.repo, a.profile_digest,
       p.profile_digest, p.repo, p.recorded_at, p.body
FROM trust_profile_activations AS a
JOIN (
    SELECT repo, MAX(id) AS activation_id
    FROM trust_profile_activations
    GROUP BY repo
) AS latest ON latest.activation_id = a.id
LEFT JOIN trust_profiles AS p
  ON p.repo = a.repo AND p.profile_digest = a.profile_digest
ORDER BY a.repo`
	latestActiveWorkflowAuditBindingSQL = `
SELECT a.profile_digest, a.workflow_audit_digest, p.repo, p.body
FROM trust_profile_activations AS a
JOIN trust_profiles AS p
  ON p.repo = a.repo AND p.profile_digest = a.profile_digest
WHERE a.repo = ? ORDER BY a.id DESC LIMIT 1`

	recordWorkflowAuditSQL = `
INSERT INTO workflow_audits (repo, audited_commit_sha, audited_ref, audited_at, workflow_audit_digest, body)
VALUES (?, ?, ?, ?, ?, ?)`
	listWorkflowAuditsSQL = `
SELECT id, repo, audited_commit_sha, audited_ref, workflow_audit_digest, body
FROM workflow_audits WHERE repo = ? ORDER BY id`
	recordWorkflowAuditEvidenceSQL = `
INSERT INTO workflow_audit_evidence (repo, workflow_audit_digest, body)
VALUES (?, ?, ?)
ON CONFLICT (repo, workflow_audit_digest) DO NOTHING`
	getWorkflowAuditEvidenceSQL = `
SELECT body FROM workflow_audit_evidence
WHERE repo = ? AND workflow_audit_digest = ?`
	pruneWorkflowAuditEvidenceSQL = `
DELETE FROM workflow_audit_evidence
WHERE repo = ? AND workflow_audit_digest <> ? AND workflow_audit_digest <> ?`
	deleteWorkflowAuditEvidenceSQL = `
DELETE FROM workflow_audit_evidence WHERE repo = ?`
	latestWorkflowAuditSQL = `
SELECT id, repo, audited_commit_sha, audited_ref, workflow_audit_digest, body
FROM workflow_audits WHERE repo = ? ORDER BY id DESC LIMIT 1`
	latestWorkflowAuditForDigestSQL = `
SELECT id, repo, audited_commit_sha, audited_ref, workflow_audit_digest, body
FROM workflow_audits
WHERE repo = ? AND workflow_audit_digest = ? ORDER BY id DESC LIMIT 1`
	listWorkflowAuditsForProfileSQL = `
SELECT id, repo, audited_commit_sha, audited_ref, workflow_audit_digest, body
FROM workflow_audits
WHERE repo = ?1 AND workflow_audit_digest = (
    SELECT workflow_audit_digest FROM trust_profile_activations
    WHERE repo = ?1 AND profile_digest = ?2 ORDER BY id DESC LIMIT 1
) ORDER BY id DESC`
	getWorkflowAuditSQL = `
SELECT id, repo, audited_commit_sha, audited_ref, workflow_audit_digest, body
FROM workflow_audits WHERE id = ?`
	recordAuthorizationSQL = `
INSERT INTO candidate_authorizations
    (id, repo, base_sha, head_sha, trust_profile_digest, invocation_id, authorizes_publication, created_at, body)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (id) DO NOTHING`
	getAuthorizationSQL = `
SELECT repo, base_sha, head_sha, trust_profile_digest, invocation_id, authorizes_publication, body
FROM candidate_authorizations WHERE id = ?`
	listAuthorizationsSQL = `
SELECT id, repo, base_sha, head_sha, trust_profile_digest, invocation_id, authorizes_publication, body
FROM candidate_authorizations WHERE repo = ? AND head_sha = ?
ORDER BY rowid`
)

func (tx *InternalTx) RecordTrustProfile(ctx context.Context, profile domain.AutomationTrustProfile, recordedAt time.Time) error {
	body, err := encode(profile)
	if err != nil {
		return fmt.Errorf("record trust profile %q: %w", profile.Repo, err)
	}
	if recordedAt.IsZero() {
		return fmt.Errorf("record trust profile %q: zero recorded_at", profile.Repo)
	}
	res, err := tx.tx.ExecContext(ctx, recordTrustProfileSQL,
		profile.ProfileDigest, profile.Repo, formatTime(recordedAt.UTC()), body)
	if err != nil {
		return fmt.Errorf("record trust profile %q: %w", profile.Repo, err)
	}
	inserted, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("record trust profile %q: %w", profile.Repo, err)
	}
	if inserted == 0 {
		var existing string
		if err := tx.tx.QueryRowContext(ctx,
			`SELECT body FROM trust_profiles WHERE profile_digest = ?`,
			profile.ProfileDigest).Scan(&existing); err != nil {
			return fmt.Errorf("record trust profile %q: %w", profile.Repo, err)
		}
		if existing != body {
			return fmt.Errorf("record trust profile %q: %w", profile.Repo, ErrImmutableConflict)
		}
		return nil
	}
	if err := tx.recordTrustProfileActivation(ctx, profile, recordedAt); err != nil {
		return fmt.Errorf("record trust profile %q: %w", profile.Repo, err)
	}
	return nil
}

func (tx *InternalTx) RecordInactiveTrustProfile(
	ctx context.Context,
	profile domain.AutomationTrustProfile,
	recordedAt time.Time,
) error {
	body, err := encode(profile)
	if err != nil {
		return fmt.Errorf("record inactive trust profile %q: %w", profile.Repo, err)
	}
	if recordedAt.IsZero() {
		return fmt.Errorf("record inactive trust profile %q: zero recorded_at", profile.Repo)
	}
	res, err := tx.tx.ExecContext(ctx, recordTrustProfileSQL,
		profile.ProfileDigest, profile.Repo, formatTime(recordedAt.UTC()), body)
	if err != nil {
		return fmt.Errorf("record inactive trust profile %q: %w", profile.Repo, err)
	}
	inserted, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("record inactive trust profile %q: %w", profile.Repo, err)
	}
	if inserted != 0 {
		return nil
	}
	var existing string
	if err := tx.tx.QueryRowContext(ctx,
		`SELECT body FROM trust_profiles WHERE profile_digest = ?`,
		profile.ProfileDigest).Scan(&existing); err != nil {
		return fmt.Errorf("record inactive trust profile %q: %w", profile.Repo, err)
	}
	if existing != body {
		return fmt.Errorf("record inactive trust profile %q: %w",
			profile.Repo, ErrImmutableConflict)
	}
	return nil
}

func (tx *InternalTx) ActivateTrustProfile(ctx context.Context, repo string, digest domain.Digest, activatedAt time.Time) error {
	if repo == "" || digest == "" {
		return fmt.Errorf("activate trust profile: empty repo or digest")
	}
	if activatedAt.IsZero() {
		return fmt.Errorf("activate trust profile %q: zero activated_at", repo)
	}
	profile, err := tx.GetTrustProfile(ctx, digest)
	if err != nil {
		return fmt.Errorf("activate trust profile %q: %w", repo, err)
	}
	if profile.Repo != repo {
		return fmt.Errorf("activate trust profile %q: digest belongs to %q", repo, profile.Repo)
	}
	if err := tx.recordTrustProfileActivation(ctx, profile, activatedAt); err != nil {
		return fmt.Errorf("activate trust profile %q: %w", repo, err)
	}
	return nil
}

func (tx *InternalTx) recordTrustProfileActivation(
	ctx context.Context, profile domain.AutomationTrustProfile, activatedAt time.Time,
) error {
	if err := tx.requireRetainedProfileEvidence(ctx, profile); err != nil {
		return err
	}
	_, err := tx.tx.ExecContext(ctx, recordTrustProfileActivationSQL,
		profile.Repo, profile.ProfileDigest, profile.WorkflowAuditDigest,
		formatTime(activatedAt.UTC()))
	if err != nil {
		return err
	}
	return tx.pruneWorkflowAuditEvidence(ctx, profile.Repo, profile.WorkflowAuditDigest)
}

func (tx *InternalTx) requireRetainedProfileEvidence(
	ctx context.Context, profile domain.AutomationTrustProfile,
) error {
	audits, err := tx.ListWorkflowAudits(ctx, profile.Repo)
	if err != nil {
		return fmt.Errorf("check workflow audit evidence for profile %q: %w", profile.Repo, err)
	}
	hasAudit := false
	for _, rec := range audits {
		if rec.Audit.WorkflowAuditDigest == profile.WorkflowAuditDigest {
			hasAudit = true
			break
		}
	}
	if !hasAudit {
		return nil
	}
	if _, err := tx.workflowAuditEvidence(ctx, profile.Repo, profile.WorkflowAuditDigest); err != nil {
		return fmt.Errorf("load workflow audit evidence for profile %q: %w", profile.Repo, err)
	}
	return nil
}

type trustProfileRow struct {
	digest     domain.Digest
	repo       string
	recordedAt string
	body       []byte
}

func scanTrustProfileRow(sc scanner, wantDigest domain.Digest) (trustProfileRow, error) {
	var (
		digest     = wantDigest
		repo       string
		recordedAt string
		body       []byte
	)
	dest := []any{&repo, &recordedAt, &body}
	if wantDigest == "" {
		dest = append([]any{&digest}, dest...)
	}
	if err := sc.Scan(dest...); err != nil {
		return trustProfileRow{}, err
	}
	return trustProfileRow{digest: digest, repo: repo, recordedAt: recordedAt, body: body}, nil
}

func reconstructTrustProfile(row trustProfileRow) (TrustProfileRecord, error) {
	profile, err := decode[domain.AutomationTrustProfile](row.body)
	if err != nil {
		return TrustProfileRecord{}, err
	}
	if profile.ProfileDigest != row.digest || profile.Repo != row.repo {
		return TrustProfileRecord{}, errRowInconsistent
	}
	at, err := parseTime(row.recordedAt)
	if err != nil {
		return TrustProfileRecord{}, fmt.Errorf("stored recorded_at invalid: %w", err)
	}
	return TrustProfileRecord{Profile: profile, RecordedAt: at}, nil
}

func scanTrustProfile(sc scanner, wantDigest domain.Digest) (TrustProfileRecord, error) {
	row, err := scanTrustProfileRow(sc, wantDigest)
	if err != nil {
		return TrustProfileRecord{}, err
	}
	return reconstructTrustProfile(row)
}

var ErrTrustProfileUnreadable = errors.New("stored trust profile does not reconstruct under this build")

func (tx *ReadTx) GetTrustProfile(ctx context.Context, digest domain.Digest) (domain.AutomationTrustProfile, error) {
	row, err := scanTrustProfileRow(tx.tx.QueryRowContext(ctx, getTrustProfileSQL, digest), digest)
	if err != nil {
		return domain.AutomationTrustProfile{}, fmt.Errorf("get trust profile %q: %w", digest, notFoundOr(err))
	}
	rec, err := reconstructTrustProfile(row)
	if err != nil {
		return domain.AutomationTrustProfile{}, fmt.Errorf("get trust profile %q: %w",
			digest, errors.Join(ErrTrustProfileUnreadable, err))
	}
	return rec.Profile, nil
}

func (tx *ReadTx) LatestTrustProfile(ctx context.Context, repo string) (domain.AutomationTrustProfile, error) {
	row, err := scanTrustProfileRow(tx.tx.QueryRowContext(ctx, latestTrustProfileSQL, repo), "")
	if err != nil {
		return domain.AutomationTrustProfile{}, fmt.Errorf("latest trust profile %q: %w", repo, notFoundOr(err))
	}
	rec, err := reconstructTrustProfile(row)
	if err != nil {
		return domain.AutomationTrustProfile{}, fmt.Errorf("latest trust profile %q: %w",
			repo, errors.Join(ErrTrustProfileUnreadable, err))
	}
	return rec.Profile, nil
}

func (tx *ReadTx) InspectLatestTrustProfiles(ctx context.Context) ([]CurrentTrustProfileInspection, error) {
	rows, err := tx.tx.QueryContext(ctx, inspectLatestTrustProfilesSQL)
	if err != nil {
		return nil, fmt.Errorf("inspect latest trust profiles: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var inspections []CurrentTrustProfileInspection
	for rows.Next() {
		var (
			activationRepo   string
			activationDigest string
			profileDigest    sql.NullString
			profileRepo      sql.NullString
			recordedAt       sql.NullString
			body             []byte
		)
		if err := rows.Scan(
			&activationRepo, &activationDigest,
			&profileDigest, &profileRepo, &recordedAt, &body,
		); err != nil {
			return nil, fmt.Errorf("inspect latest trust profiles: %w", err)
		}
		var (
			rec               TrustProfileRecord
			reconstructionErr error
		)
		if !profileDigest.Valid || !profileRepo.Valid || !recordedAt.Valid || body == nil {
			reconstructionErr = errRowInconsistent
		} else {
			row := trustProfileRow{
				digest: domain.Digest(profileDigest.String), repo: profileRepo.String,
				recordedAt: recordedAt.String, body: body,
			}
			if activationRepo != row.repo || activationDigest != string(row.digest) {
				reconstructionErr = errRowInconsistent
			} else {
				rec, reconstructionErr = reconstructTrustProfile(row)
			}
		}
		inspections = append(inspections, CurrentTrustProfileInspection{
			Repo: activationRepo, Profile: rec.Profile, ReconstructionError: reconstructionErr,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("inspect latest trust profiles: %w", err)
	}
	return inspections, nil
}

func (tx *ReadTx) RequireReviewConfigurationApproved(
	ctx context.Context, effective domain.Digest,
) error {
	if effective == "" {
		return fmt.Errorf("empty effective review configuration: %w",
			domain.ErrReviewConfigurationUnapproved)
	}
	inspections, err := tx.InspectLatestTrustProfiles(ctx)
	if err != nil {
		return err
	}
	for _, inspection := range inspections {
		if inspection.ReconstructionError != nil {
			return fmt.Errorf("current trust profile for %q is unreadable: %w",
				inspection.Repo,
				errors.Join(domain.ErrReviewConfigurationUnapproved, inspection.ReconstructionError),
			)
		}
		pinned := inspection.Profile.Review.ConfigDigest
		if pinned != effective {
			return fmt.Errorf(
				"current trust profile for %q pins %s; daemon effective is %s: %w",
				inspection.Repo, pinned, effective,
				domain.ErrReviewConfigurationUnapproved,
			)
		}
	}
	return nil
}

func (tx *ReadTx) ListTrustProfiles(ctx context.Context, repo string) ([]TrustProfileRecord, error) {
	rows, err := tx.tx.QueryContext(ctx, listTrustProfilesSQL, repo)
	if err != nil {
		return nil, fmt.Errorf("list trust profiles %q: %w", repo, err)
	}
	defer func() { _ = rows.Close() }()
	var recs []TrustProfileRecord
	for rows.Next() {
		rec, err := scanTrustProfile(rows, "")
		if err != nil {
			return nil, fmt.Errorf("list trust profiles %q: %w", repo, err)
		}
		recs = append(recs, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list trust profiles %q: %w", repo, err)
	}
	return recs, nil
}

func (tx *InternalTx) RecordWorkflowAudit(ctx context.Context, audit domain.WorkflowAudit) (WorkflowAuditRecord, error) {
	if audit.Evidence == nil {
		return WorkflowAuditRecord{}, fmt.Errorf(
			"record workflow audit %q: %w", audit.Repo, domain.ErrWorkflowAuditEvidenceInvalid,
		)
	}
	body, err := encode(audit)
	if err != nil {
		return WorkflowAuditRecord{}, fmt.Errorf("record workflow audit %q: %w", audit.Repo, err)
	}
	evidenceBody := audit.Evidence.Bytes()
	res, err := tx.tx.ExecContext(
		ctx, recordWorkflowAuditEvidenceSQL, audit.Repo, audit.WorkflowAuditDigest, evidenceBody,
	)
	if err != nil {
		return WorkflowAuditRecord{}, fmt.Errorf("record workflow audit evidence %q: %w", audit.Repo, err)
	}
	inserted, err := res.RowsAffected()
	if err != nil {
		return WorkflowAuditRecord{}, fmt.Errorf("record workflow audit evidence %q: %w", audit.Repo, err)
	}
	if inserted == 0 {
		var existing []byte
		if err := tx.tx.QueryRowContext(
			ctx, getWorkflowAuditEvidenceSQL, audit.Repo, audit.WorkflowAuditDigest,
		).Scan(&existing); err != nil {
			return WorkflowAuditRecord{}, fmt.Errorf("record workflow audit evidence %q: %w", audit.Repo, err)
		}
		if !bytes.Equal(existing, evidenceBody) {
			return WorkflowAuditRecord{}, fmt.Errorf(
				"record workflow audit evidence %q: %w", audit.Repo, ErrImmutableConflict,
			)
		}
	}
	res, err = tx.tx.ExecContext(ctx, recordWorkflowAuditSQL,
		audit.Repo, audit.AuditedCommitSHA, nullableString(audit.AuditedRef),
		formatTime(audit.AuditedAt.UTC()), audit.WorkflowAuditDigest, body)
	if err != nil {
		return WorkflowAuditRecord{}, fmt.Errorf("record workflow audit %q: %w", audit.Repo, err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return WorkflowAuditRecord{}, fmt.Errorf("record workflow audit %q: %w", audit.Repo, err)
	}
	if err := tx.pruneWorkflowAuditEvidence(ctx, audit.Repo, ""); err != nil {
		return WorkflowAuditRecord{}, err
	}
	return WorkflowAuditRecord{ID: id, Audit: audit}, nil
}

func (tx *InternalTx) pruneWorkflowAuditEvidence(
	ctx context.Context, repo string, approved domain.Digest,
) error {
	if approved == "" {
		var authenticated bool
		var err error
		approved, authenticated, err = tx.authenticatedActiveWorkflowAuditDigest(ctx, repo)
		if err != nil {
			return err
		}
		if !authenticated {
			return nil
		}
	}
	observed := domain.Digest("")
	latest, err := tx.scanWorkflowAuditRecord(ctx, latestWorkflowAuditSQL, repo)
	switch {
	case err == nil:
		observed = latest.Audit.WorkflowAuditDigest
	case errors.Is(err, ErrNotFound):
	default:
		return fmt.Errorf("prune workflow audit evidence %q latest audit: %w", repo, err)
	}
	if _, err := tx.tx.ExecContext(ctx, pruneWorkflowAuditEvidenceSQL, repo, observed, approved); err != nil {
		return fmt.Errorf("prune workflow audit evidence %q: %w", repo, err)
	}
	return nil
}

func (tx *InternalTx) authenticatedActiveWorkflowAuditDigest(
	ctx context.Context, repo string,
) (domain.Digest, bool, error) {
	var (
		profileDigest domain.Digest
		auditDigest   domain.Digest
		storedRepo    string
		body          []byte
	)
	err := tx.tx.QueryRowContext(ctx, latestActiveWorkflowAuditBindingSQL, repo).Scan(
		&profileDigest, &auditDigest, &storedRepo, &body,
	)
	switch {
	case err == nil:
	case errors.Is(notFoundOr(err), ErrNotFound):
		return "", false, nil
	default:
		return "", false, fmt.Errorf("prune workflow audit evidence %q active profile: %w", repo, err)
	}
	profile, err := decode[domain.AutomationTrustProfile](body)
	if err != nil {
		return "", false, nil
	}
	if storedRepo != repo ||
		profile.Repo != repo ||
		profile.ProfileDigest != profileDigest ||
		profile.WorkflowAuditDigest != auditDigest {
		return "", false, nil
	}
	return auditDigest, true, nil
}

func (tx *InternalTx) DeleteWorkflowAuditEvidence(ctx context.Context, repo string) error {
	if repo == "" {
		return fmt.Errorf("delete workflow audit evidence: empty repo")
	}
	if _, err := tx.tx.ExecContext(ctx, deleteWorkflowAuditEvidenceSQL, repo); err != nil {
		return fmt.Errorf("delete workflow audit evidence %q: %w", repo, err)
	}
	return nil
}

func (tx *ReadTx) ListWorkflowAudits(ctx context.Context, repo string) ([]WorkflowAuditRecord, error) {
	rows, err := tx.tx.QueryContext(ctx, listWorkflowAuditsSQL, repo)
	if err != nil {
		return nil, fmt.Errorf("list workflow audits %q: %w", repo, err)
	}
	defer func() { _ = rows.Close() }()
	var recs []WorkflowAuditRecord
	for rows.Next() {
		rec, err := scanWorkflowAuditRow(rows)
		if err != nil {
			return nil, fmt.Errorf("list workflow audits %q: %w", repo, err)
		}
		recs = append(recs, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list workflow audits %q: %w", repo, err)
	}
	return recs, nil
}

func (tx *ReadTx) PullRequestChecks(
	ctx context.Context, repo string, profile domain.Digest,
) (*bool, error) {
	rows, err := tx.tx.QueryContext(ctx, listWorkflowAuditsForProfileSQL, repo, profile)
	if err != nil {
		return nil, fmt.Errorf("pull request checks %q: %w", repo, err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		rec, err := scanWorkflowAuditRow(rows)
		if err != nil {
			return nil, fmt.Errorf("pull request checks %q: %w", repo, err)
		}
		if rec.Audit.PullRequestChecks != nil {
			return rec.Audit.PullRequestChecks, nil
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("pull request checks %q: %w", repo, err)
	}
	return nil, nil
}

func (tx *ReadTx) WorkflowAuditReview(ctx context.Context, repo string) (WorkflowAuditReview, error) {
	profile, err := tx.LatestTrustProfile(ctx, repo)
	if err != nil {
		return WorkflowAuditReview{}, fmt.Errorf("workflow audit review %q: %w", repo, err)
	}
	return tx.workflowAuditReviewForProfile(ctx, profile)
}

func (tx *ReadTx) WorkflowAuditReviewForProfile(
	ctx context.Context, profile domain.AutomationTrustProfile,
) (WorkflowAuditReview, error) {
	if err := profile.Validate(); err != nil {
		return WorkflowAuditReview{}, fmt.Errorf(
			"workflow audit review proposed profile %q: %w", profile.Repo, err,
		)
	}
	return tx.workflowAuditReviewForProfile(ctx, profile)
}

func (tx *ReadTx) workflowAuditReviewForProfile(
	ctx context.Context, profile domain.AutomationTrustProfile,
) (WorkflowAuditReview, error) {
	repo := profile.Repo
	approved, err := tx.scanWorkflowAuditRecord(
		ctx, latestWorkflowAuditForDigestSQL, repo, profile.WorkflowAuditDigest,
	)
	if err != nil {
		return WorkflowAuditReview{}, fmt.Errorf("workflow audit review %q approved audit: %w", repo, err)
	}
	observed, err := tx.scanWorkflowAuditRecord(ctx, latestWorkflowAuditSQL, repo)
	if err != nil {
		return WorkflowAuditReview{}, fmt.Errorf("workflow audit review %q observed audit: %w", repo, err)
	}
	approvedEvidence, err := tx.workflowAuditEvidence(ctx, repo, profile.WorkflowAuditDigest)
	if err != nil {
		return WorkflowAuditReview{}, fmt.Errorf("workflow audit review %q approved evidence: %w", repo, err)
	}
	observedEvidence, err := tx.workflowAuditEvidence(ctx, repo, observed.Audit.WorkflowAuditDigest)
	if err != nil {
		return WorkflowAuditReview{}, fmt.Errorf("workflow audit review %q observed evidence: %w", repo, err)
	}
	changed, err := workflowAuditEvidenceChangedFields(approvedEvidence, observedEvidence)
	if err != nil {
		return WorkflowAuditReview{}, fmt.Errorf("workflow audit review %q compare evidence: %w", repo, err)
	}
	return WorkflowAuditReview{
		Profile: profile,
		Approved: WorkflowAuditReviewSide{
			Audit: approved, Evidence: approvedEvidence,
		},
		Observed: WorkflowAuditReviewSide{
			Audit: observed, Evidence: observedEvidence,
		},
		ChangedFields: changed,
	}, nil
}

func (tx *ReadTx) GetWorkflowAudit(ctx context.Context, id int64) (WorkflowAuditRecord, error) {
	rec, err := tx.scanWorkflowAuditRecord(ctx, getWorkflowAuditSQL, id)
	if err != nil {
		return WorkflowAuditRecord{}, fmt.Errorf("get workflow audit %d: %w", id, err)
	}
	return rec, nil
}

func (tx *ReadTx) scanWorkflowAuditRecord(
	ctx context.Context, query string, args ...any,
) (WorkflowAuditRecord, error) {
	rec, err := scanWorkflowAuditRow(tx.tx.QueryRowContext(ctx, query, args...))
	return rec, notFoundOr(err)
}

func scanWorkflowAuditRow(row interface{ Scan(...any) error }) (WorkflowAuditRecord, error) {
	var (
		rec         WorkflowAuditRecord
		rowRepo     string
		commitSHA   string
		ref         sql.NullString
		auditDigest string
		body        []byte
	)
	if err := row.Scan(&rec.ID, &rowRepo, &commitSHA, &ref, &auditDigest, &body); err != nil {
		return WorkflowAuditRecord{}, err
	}
	audit, err := decode[domain.WorkflowAudit](body)
	if err != nil {
		return WorkflowAuditRecord{}, err
	}
	if audit.Repo != rowRepo || audit.AuditedCommitSHA != commitSHA ||
		audit.AuditedRef != ref.String ||
		audit.WorkflowAuditDigest != domain.Digest(auditDigest) {
		return WorkflowAuditRecord{}, errRowInconsistent
	}
	rec.Audit = audit
	return rec, nil
}

func (tx *ReadTx) workflowAuditEvidence(
	ctx context.Context, repo string, digest domain.Digest,
) (domain.WorkflowAuditEvidence, error) {
	var body []byte
	if err := tx.tx.QueryRowContext(ctx, getWorkflowAuditEvidenceSQL, repo, digest).Scan(&body); err != nil {
		return domain.WorkflowAuditEvidence{}, notFoundOr(err)
	}
	evidence, err := domain.NewWorkflowAuditEvidence(body)
	if err != nil {
		return domain.WorkflowAuditEvidence{}, err
	}
	if err := evidence.ValidateBinding(repo, digest); err != nil {
		return domain.WorkflowAuditEvidence{}, err
	}
	return evidence, nil
}

func workflowAuditEvidenceChangedFields(
	approved, observed domain.WorkflowAuditEvidence,
) ([]string, error) {
	var approvedFields, observedFields map[string]json.RawMessage
	if err := json.Unmarshal(approved.Bytes(), &approvedFields); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(observed.Bytes(), &observedFields); err != nil {
		return nil, err
	}
	fieldSet := make(map[string]struct{}, len(approvedFields)+len(observedFields))
	for field := range approvedFields {
		fieldSet[field] = struct{}{}
	}
	for field := range observedFields {
		fieldSet[field] = struct{}{}
	}
	changed := make([]string, 0, len(fieldSet))
	for field := range fieldSet {
		if !bytes.Equal(approvedFields[field], observedFields[field]) {
			changed = append(changed, field)
		}
	}
	sort.Strings(changed)
	return changed, nil
}

func (tx *InternalTx) RecordCandidateAuthorization(ctx context.Context, a domain.CandidateAuthorization) error {
	body, err := encode(a)
	if err != nil {
		return fmt.Errorf("record candidate authorization %q: %w", a.ID, err)
	}
	const selectBodySQL = `SELECT body FROM candidate_authorizations WHERE id = ?`
	existing, err := tx.existingBody(ctx, selectBodySQL, a.ID)
	if err != nil {
		return fmt.Errorf("record candidate authorization %q: %w", a.ID, err)
	}
	if existing == nil {
		if err := tx.admitAuthorizationAttempt(ctx, a); err != nil {
			return fmt.Errorf("record candidate authorization %q: %w", a.ID, err)
		}
	}
	if err := tx.putImmutable(ctx, recordAuthorizationSQL,
		[]any{
			a.ID, a.Repo, a.BaseSHA, a.HeadSHA, a.TrustProfileDigest, a.InvocationID,
			a.AuthorizesPublication, formatTime(a.CreatedAt.UTC()), body,
		},
		selectBodySQL, []any{a.ID}, body); err != nil {
		return fmt.Errorf("record candidate authorization %q: %w", a.ID, err)
	}
	return nil
}

func (tx *InternalTx) admitAuthorizationAttempt(ctx context.Context, a domain.CandidateAuthorization) error {
	earlier, err := tx.ListCandidateAuthorizations(ctx, a.Repo, a.HeadSHA)
	if err != nil {
		return err
	}
	for _, prior := range earlier {
		if prior.TrustProfileDigest != a.TrustProfileDigest {
			continue
		}
		if prior.AuthorizesPublication {
			return fmt.Errorf("%s@%s already passed under trust profile %q: %w",
				a.Repo, a.HeadSHA, a.TrustProfileDigest, ErrImmutableConflict)
		}
		if !domain.IsReevaluationVerificationInvocation(a.InvocationID) {
			return fmt.Errorf("%s@%s already evaluated under trust profile %q and %q is no reevaluation: %w",
				a.Repo, a.HeadSHA, a.TrustProfileDigest, a.InvocationID, ErrImmutableConflict)
		}
	}
	return nil
}

func scanAuthorization(sc scanner, wantID domain.Digest) (domain.CandidateAuthorization, error) {
	var (
		id                    = wantID
		repo                  string
		baseSHA               string
		headSHA               string
		profileDigest         string
		invocationID          string
		authorizesPublication bool
		body                  []byte
	)
	dest := []any{&repo, &baseSHA, &headSHA, &profileDigest, &invocationID, &authorizesPublication, &body}
	if wantID == "" {
		dest = append([]any{&id}, dest...)
	}
	if err := sc.Scan(dest...); err != nil {
		return domain.CandidateAuthorization{}, err
	}
	a, err := decode[domain.CandidateAuthorization](body)
	if err != nil {
		return domain.CandidateAuthorization{}, err
	}
	if a.ID != id || a.Repo != repo || a.BaseSHA != baseSHA || a.HeadSHA != headSHA ||
		a.TrustProfileDigest != domain.Digest(profileDigest) ||
		a.InvocationID != domain.InvocationID(invocationID) || a.AuthorizesPublication != authorizesPublication {
		return domain.CandidateAuthorization{}, errRowInconsistent
	}
	return a, nil
}

func (tx *ReadTx) GetCandidateAuthorization(ctx context.Context, id domain.Digest) (domain.CandidateAuthorization, error) {
	row := tx.tx.QueryRowContext(ctx, getAuthorizationSQL, id)
	a, err := scanAuthorization(row, id)
	if err != nil {
		return domain.CandidateAuthorization{}, fmt.Errorf("get candidate authorization %q: %w", id, notFoundOr(err))
	}
	return a, nil
}

func (tx *ReadTx) ListCandidateAuthorizations(ctx context.Context, repo, headSHA string) ([]domain.CandidateAuthorization, error) {
	rows, err := tx.tx.QueryContext(ctx, listAuthorizationsSQL, repo, headSHA)
	if err != nil {
		return nil, fmt.Errorf("list candidate authorizations %q %q: %w", repo, headSHA, err)
	}
	defer func() { _ = rows.Close() }()
	var out []domain.CandidateAuthorization
	for rows.Next() {
		a, err := scanAuthorization(rows, "")
		if err != nil {
			return nil, fmt.Errorf("list candidate authorizations %q %q: %w", repo, headSHA, err)
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list candidate authorizations %q %q: %w", repo, headSHA, err)
	}
	return out, nil
}
