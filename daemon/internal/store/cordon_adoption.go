package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

var ErrCordonAdoptionInForce = fmt.Errorf("a proven vendor CLI update is switching in: %w", ErrUpdateDrainInForce)

var ErrCordonAdoptionMoved = errors.New("the cordon adoption changed since it was read")

const (
	cordonAdoptionColumns = `id, vendor, proposed_path, proposed_sha256, policy_revision, daemon_build,
    source_revision, prior_path, prior_sha256, state, reason, detail, prior_version, proposed_version,
    configuration_digest, proved_at, activated_revision, restored_revision, tries, proof_failures,
    retry_at, created_at, updated_at`
	insertCordonAdoptionSQL = `
INSERT INTO cordon_adoptions (vendor, proposed_path, proposed_sha256, policy_revision, daemon_build,
    source_revision, prior_path, prior_sha256, state, reason, detail, prior_version, proposed_version,
    configuration_digest, proved_at, activated_revision, restored_revision, tries, proof_failures,
    retry_at, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
	moveCordonAdoptionSQL = `
UPDATE cordon_adoptions SET source_revision = ?, prior_path = ?, prior_sha256 = ?, state = ?, reason = ?,
    detail = ?, prior_version = ?, proposed_version = ?, configuration_digest = ?, proved_at = ?,
    activated_revision = ?, restored_revision = ?, tries = ?, proof_failures = ?, retry_at = ?, updated_at = ?
WHERE id = ? AND state = ? AND updated_at = ?`
)

func (tx *ReadTx) CordonAdoptions(ctx context.Context) ([]domain.CordonAdoption, error) {
	adoptions, err := queryAll(ctx, tx.tx, scanCordonAdoption,
		`SELECT `+cordonAdoptionColumns+` FROM cordon_adoptions ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("cordon adoptions: %w", err)
	}
	return adoptions, nil
}

func (tx *ReadTx) ActiveCordonAdoption(ctx context.Context) (domain.CordonAdoption, bool, error) {
	return tx.oneCordonAdoption(ctx, `state IN ('proving', 'draining', 'committed', 'restoring')`)
}

func (tx *ReadTx) CordonAdoptionFor(
	ctx context.Context, c domain.CordonAdoptionCandidate,
) (domain.CordonAdoption, bool, error) {
	return tx.oneCordonAdoption(ctx,
		`vendor = ? AND proposed_path = ? AND proposed_sha256 = ? AND policy_revision = ? AND daemon_build = ?`,
		c.Vendor, c.ProposedPath, c.ProposedSHA256, c.PolicyRevision, c.DaemonBuild)
}

func (tx *ReadTx) oneCordonAdoption(
	ctx context.Context, where string, args ...any,
) (domain.CordonAdoption, bool, error) {
	adoption, err := scanCordonAdoption(tx.tx.QueryRowContext(ctx,
		`SELECT `+cordonAdoptionColumns+` FROM cordon_adoptions WHERE `+where, args...))
	if errors.Is(err, sql.ErrNoRows) {
		return domain.CordonAdoption{}, false, nil
	}
	if err != nil {
		return domain.CordonAdoption{}, false, fmt.Errorf("cordon adoption: %w", err)
	}
	return adoption, true, nil
}

func (tx *ReadTx) CordonVersionFloor(
	ctx context.Context, vendor domain.AgentVendor,
) (floor domain.CLIVersion, found bool, err error) {
	adoptions, err := tx.CordonAdoptions(ctx)
	if err != nil {
		return domain.CLIVersion{}, false, err
	}
	for _, a := range adoptions {
		if a.Vendor == vendor && a.State == domain.CordonAdoptionServing &&
			(!found || a.ProposedVersion.Compare(floor) > 0) {
			floor, found = *a.ProposedVersion, true
		}
	}
	return floor, found, nil
}

func (tx *ReadTx) CordonAdoptionPolicy(ctx context.Context) (domain.CordonAdoptionPolicy, bool, error) {
	revisions, err := tx.InstanceSettingsRevisions(ctx)
	if err != nil {
		return domain.CordonAdoptionPolicy{}, false, err
	}
	adoptions, err := tx.CordonAdoptions(ctx)
	if err != nil {
		return domain.CordonAdoptionPolicy{}, false, err
	}
	adopted := map[int]bool{}
	for _, a := range adoptions {
		adopted[a.ActivatedRevision], adopted[a.RestoredRevision] = true, true
	}
	policy, found, err := domain.ResolveCordonAdoptionPolicy(revisions, adopted)
	if err != nil {
		return domain.CordonAdoptionPolicy{}, false, fmt.Errorf("cordon adoption policy: %w", err)
	}
	return policy, found, nil
}

func (tx *WriteTx) AddCordonAdoption(ctx context.Context, a domain.CordonAdoption) (domain.CordonAdoption, error) {
	if err := a.Validate(); err != nil {
		return domain.CordonAdoption{}, fmt.Errorf("add cordon adoption: %w", err)
	}
	result, err := tx.tx.ExecContext(ctx, insertCordonAdoptionSQL, a.Vendor, a.ProposedPath, a.ProposedSHA256,
		a.PolicyRevision, a.DaemonBuild, a.SourceRevision, a.Prior.Path, a.Prior.SHA256, a.State, a.Reason, a.Detail,
		versionColumn(a.PriorVersion), versionColumn(a.ProposedVersion), textColumn(string(a.ConfigurationDigest)),
		formatTimePtr(a.ProvedAt), revisionColumn(a.ActivatedRevision), revisionColumn(a.RestoredRevision),
		a.Tries, a.ProofFailures, formatTimePtr(a.RetryAt), formatTime(a.CreatedAt), formatTime(a.UpdatedAt))
	if err != nil {
		return domain.CordonAdoption{}, fmt.Errorf("add cordon adoption: %w", err)
	}
	if a.ID, err = result.LastInsertId(); err != nil {
		return domain.CordonAdoption{}, fmt.Errorf("add cordon adoption: %w", err)
	}
	return a, nil
}

func (tx *WriteTx) MoveCordonAdoption(ctx context.Context, from, to domain.CordonAdoption) error {
	if err := to.Validate(); err != nil {
		return fmt.Errorf("move cordon adoption: %w", err)
	}
	result, err := tx.tx.ExecContext(ctx, moveCordonAdoptionSQL, to.SourceRevision, to.Prior.Path, to.Prior.SHA256,
		to.State, to.Reason, to.Detail, versionColumn(to.PriorVersion), versionColumn(to.ProposedVersion),
		textColumn(string(to.ConfigurationDigest)), formatTimePtr(to.ProvedAt), revisionColumn(to.ActivatedRevision),
		revisionColumn(to.RestoredRevision), to.Tries, to.ProofFailures, formatTimePtr(to.RetryAt),
		formatTime(to.UpdatedAt), from.ID, from.State, formatTime(from.UpdatedAt))
	if err != nil {
		return fmt.Errorf("move cordon adoption: %w", err)
	}
	moved, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("move cordon adoption: %w", err)
	}
	if moved != 1 {
		return fmt.Errorf("move cordon adoption %d from %s: %w", from.ID, from.State, ErrCordonAdoptionMoved)
	}
	if !from.State.HoldsNewWork() || to.State.HoldsNewWork() {
		return nil
	}
	return tx.clearCordonAdoptionHolds(ctx)
}

func (tx *WriteTx) clearCordonAdoptionHolds(ctx context.Context) error {
	drain, err := tx.UpdateDrainInForce(ctx)
	if err != nil || drain != nil {
		return err
	}
	return tx.ClearUpdateDrainHolds(ctx)
}

func (tx *WriteTx) SupersedeCordonAdoption(ctx context.Context, at time.Time) error {
	active, found, err := tx.ActiveCordonAdoption(ctx)
	if err != nil || !found {
		return err
	}
	if at.Before(active.UpdatedAt) {
		at = active.UpdatedAt
	}
	next, err := active.Move(domain.CordonAdoptionSuperseded, domain.CordonAdoptionSettingsChanged,
		"the owner refreshed the pins", at)
	if err != nil {
		return err
	}
	return tx.MoveCordonAdoption(ctx, active, next)
}

func versionColumn(v *domain.CLIVersion) any {
	if v == nil {
		return nil
	}
	return v.String()
}

func textColumn(text string) any {
	if text == "" {
		return nil
	}
	return text
}

func revisionColumn(revision int) any {
	if revision == 0 {
		return nil
	}
	return revision
}

func scanCordonAdoption(row scanner) (domain.CordonAdoption, error) {
	var (
		a                              domain.CordonAdoption
		priorVersion, proposedVersion  sql.NullString
		configuration, proved, retry   sql.NullString
		activated, restored            sql.NullInt64
		createdAt, updatedAt           string
		vendor, build, state, reasoned string
	)
	if err := row.Scan(&a.ID, &vendor, &a.ProposedPath, &a.ProposedSHA256, &a.PolicyRevision, &build,
		&a.SourceRevision, &a.Prior.Path, &a.Prior.SHA256, &state, &reasoned, &a.Detail, &priorVersion,
		&proposedVersion, &configuration, &proved, &activated, &restored, &a.Tries, &a.ProofFailures,
		&retry, &createdAt, &updatedAt); err != nil {
		return domain.CordonAdoption{}, err
	}
	a.Vendor, a.DaemonBuild, a.State = domain.AgentVendor(vendor), domain.Digest(build), domain.CordonAdoptionState(state)
	a.Reason, a.ConfigurationDigest = domain.CordonAdoptionReason(reasoned), domain.Digest(configuration.String)
	a.ActivatedRevision, a.RestoredRevision = int(activated.Int64), int(restored.Int64)
	for _, version := range []struct {
		column sql.NullString
		field  **domain.CLIVersion
	}{{priorVersion, &a.PriorVersion}, {proposedVersion, &a.ProposedVersion}} {
		if !version.column.Valid {
			continue
		}
		parsed, err := domain.ParseCLIVersion(version.column.String)
		if err != nil {
			return domain.CordonAdoption{}, err
		}
		*version.field = &parsed
	}
	for _, instant := range []struct {
		column sql.NullString
		field  **time.Time
	}{{proved, &a.ProvedAt}, {retry, &a.RetryAt}} {
		if !instant.column.Valid {
			continue
		}
		parsed, err := parseTime(instant.column.String)
		if err != nil {
			return domain.CordonAdoption{}, err
		}
		*instant.field = &parsed
	}
	var err error
	if a.CreatedAt, err = parseTime(createdAt); err != nil {
		return domain.CordonAdoption{}, err
	}
	if a.UpdatedAt, err = parseTime(updatedAt); err != nil {
		return domain.CordonAdoption{}, err
	}
	return a, a.Validate()
}
