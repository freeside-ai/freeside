package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

const (
	insertWorkUnitDeclarationSQL = `INSERT INTO work_unit_declarations
		(unit_id, run_id, project_id, body, declared_at)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT DO NOTHING`
	selectWorkUnitDeclarationBodySQL = `SELECT body
		FROM work_unit_declarations WHERE unit_id = ?`
	getWorkUnitDeclarationByRunSQL = `SELECT body
		FROM work_unit_declarations WHERE run_id = ?`
	getWorkUnitDeclarationSQL = `SELECT body
		FROM work_unit_declarations WHERE unit_id = ?`
	insertWorkUnitPRBindingSQL = `INSERT INTO work_unit_pr_bindings
		(unit_id, repository_id, pr_number, body, recorded_at)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT DO NOTHING`
	selectWorkUnitPRBindingBodySQL = `SELECT body
		FROM work_unit_pr_bindings WHERE unit_id = ?`
	getWorkUnitPRBindingSQL = `SELECT unit_id, repository_id, pr_number, body, recorded_at
		FROM work_unit_pr_bindings WHERE unit_id = ?`
	insertPullMergeFactSQL = `INSERT INTO pull_merge_facts
		(repository_id, pr_number, body, observed_at)
		VALUES (?, ?, ?, ?)`
	latestPullMergeFactSQL = `SELECT repository_id, pr_number, body, observed_at
		FROM pull_merge_facts WHERE repository_id = ? AND pr_number = ?
		ORDER BY id DESC LIMIT 1`
	listPullMergeFactsSQL = `SELECT repository_id, pr_number, body, observed_at
		FROM pull_merge_facts WHERE repository_id = ? AND pr_number = ?
		ORDER BY id`
	insertIssueStateFactSQL = `INSERT INTO issue_state_facts
		(repository_id, issue_number, body, observed_at)
		VALUES (?, ?, ?, ?)`
	latestIssueStateFactSQL = `SELECT body
		FROM issue_state_facts WHERE repository_id = ? AND issue_number = ?
		ORDER BY id DESC LIMIT 1`
	listIssueStateFactsSQL = `SELECT body
		FROM issue_state_facts WHERE repository_id = ? AND issue_number = ?
		ORDER BY id`
	insertWorkUnitCompletionSQL = `INSERT INTO work_unit_completions
		(unit_id, body, recorded_at)
		VALUES (?, ?, ?)
		ON CONFLICT DO NOTHING`
	selectWorkUnitCompletionBodySQL = `SELECT body
		FROM work_unit_completions WHERE unit_id = ?`
	getWorkUnitCompletionSQL = `SELECT unit_id, body
		FROM work_unit_completions WHERE unit_id = ?`
	listWorkUnitCompletionsSQL = `SELECT unit_id, body
		FROM work_unit_completions ORDER BY recorded_at, unit_id`
	completedUnitsForIssueSQL = `SELECT c.unit_id
		FROM work_unit_completions c
		JOIN work_unit_pr_bindings b ON b.unit_id = c.unit_id
		JOIN work_unit_declarations d ON d.unit_id = c.unit_id
		JOIN runs r ON r.id = d.run_id
		LEFT JOIN tasks t ON t.id = r.task_id
		WHERE b.repository_id = ?1 AND (
			json_extract(d.body, '$.bound_issue') = ?2
			OR (json_extract(t.body, '$.source.issue_subject.repository_id') = ?1
				AND json_extract(t.body, '$.source.issue_subject.issue_number') = ?2)
			OR (json_extract(t.body, '$.submitted_issue.repository_id') = ?1
				AND json_extract(t.body, '$.submitted_issue.issue_number') = ?2))
		ORDER BY c.unit_id`
	insertWorkUnitRebaseProofSQL = `INSERT INTO work_unit_rebase_proofs
		(unit_id, proven_head_sha, body, recorded_at)
		VALUES (?, ?, ?, ?)
		ON CONFLICT DO NOTHING`
	selectWorkUnitRebaseProofBodySQL = `SELECT body
		FROM work_unit_rebase_proofs WHERE unit_id = ? AND proven_head_sha = ?`
	getWorkUnitRebaseProofSQL = `SELECT unit_id, proven_head_sha, body, recorded_at
		FROM work_unit_rebase_proofs WHERE unit_id = ? AND proven_head_sha = ?`
	listWorkUnitRebaseProofsSQL = `SELECT unit_id, proven_head_sha, body, recorded_at
		FROM work_unit_rebase_proofs WHERE unit_id = ? ORDER BY rowid`
)

func (tx *InternalTx) RecordWorkUnitDeclaration(ctx context.Context, d domain.WorkUnitDeclaration) error {
	body, err := encode(d)
	if err != nil {
		return fmt.Errorf("put work unit declaration: %w", err)
	}
	if err := tx.putImmutable(ctx, insertWorkUnitDeclarationSQL,
		[]any{d.ID, d.RunID, d.ProjectID, body, formatTime(d.DeclaredAt)},
		selectWorkUnitDeclarationBodySQL, []any{d.ID}, body); err != nil {
		return fmt.Errorf("put work unit declaration %s: %w", d.ID, err)
	}
	return nil
}

func (tx *ReadTx) scanWorkUnitDeclaration(sc scanner) (domain.WorkUnitDeclaration, error) {
	var body []byte
	if err := sc.Scan(&body); err != nil {
		return domain.WorkUnitDeclaration{}, err
	}
	return decode[domain.WorkUnitDeclaration](body)
}

var ErrDeclarationUnsupported = errors.New(
	"stored work-unit declaration is not supported by its run and resolved policy")

func (tx *ReadTx) GetWorkUnitDeclarationByRun(ctx context.Context, runID domain.RunID) (domain.WorkUnitDeclaration, error) {
	d, err := tx.scanWorkUnitDeclaration(tx.tx.QueryRowContext(ctx, getWorkUnitDeclarationByRunSQL, runID))
	if err != nil {
		return domain.WorkUnitDeclaration{}, fmt.Errorf("get work unit declaration for run %s: %w", runID, notFoundOr(err))
	}
	if err := tx.regateWorkUnitDeclaration(ctx, d); err != nil {
		return domain.WorkUnitDeclaration{}, fmt.Errorf("get work unit declaration for run %s: %w", runID, err)
	}
	return d, nil
}

func (tx *ReadTx) GetWorkUnitDeclaration(ctx context.Context, unitID domain.WorkUnitID) (domain.WorkUnitDeclaration, error) {
	d, err := tx.scanWorkUnitDeclaration(tx.tx.QueryRowContext(ctx, getWorkUnitDeclarationSQL, unitID))
	if err != nil {
		return domain.WorkUnitDeclaration{}, fmt.Errorf("get work unit declaration %s: %w", unitID, notFoundOr(err))
	}
	if err := tx.regateWorkUnitDeclaration(ctx, d); err != nil {
		return domain.WorkUnitDeclaration{}, fmt.Errorf("get work unit declaration %s: %w", unitID, err)
	}
	return d, nil
}

func (tx *ReadTx) regateWorkUnitDeclaration(ctx context.Context, d domain.WorkUnitDeclaration) error {
	run, err := tx.GetRun(ctx, d.RunID)
	if errors.Is(err, ErrNotFound) {
		return ErrDeclarationUnsupported
	}
	if err != nil {
		return err
	}
	if run.ProjectID != d.ProjectID {
		return ErrDeclarationUnsupported
	}
	policy, err := tx.GetResolvedPolicy(ctx, d.RunID)
	if errors.Is(err, ErrNotFound) {
		return ErrDeclarationUnsupported
	}
	if err != nil {
		return err
	}
	if !slices.Equal(d.DeclaredPaths, domain.CanonicalDeclaredPaths(policy)) {
		return ErrDeclarationUnsupported
	}
	return nil
}

func (tx *InternalTx) RecordWorkUnitPRBinding(ctx context.Context, b domain.WorkUnitPRBinding) error {
	body, err := encode(b)
	if err != nil {
		return fmt.Errorf("put work unit pr binding: %w", err)
	}
	if err := tx.putImmutable(ctx, insertWorkUnitPRBindingSQL,
		[]any{b.UnitID, b.RepositoryID, b.PRNumber, body, formatTime(b.RecordedAt)},
		selectWorkUnitPRBindingBodySQL, []any{b.UnitID}, body); err != nil {
		return fmt.Errorf("put work unit pr binding %s: %w", b.UnitID, err)
	}
	return nil
}

func (tx *ReadTx) scanWorkUnitPRBinding(sc scanner) (domain.WorkUnitPRBinding, error) {
	var (
		unitID, recordedAt     string
		repositoryID, prNumber int64
		body                   []byte
	)
	if err := sc.Scan(&unitID, &repositoryID, &prNumber, &body, &recordedAt); err != nil {
		return domain.WorkUnitPRBinding{}, err
	}
	b, err := decode[domain.WorkUnitPRBinding](body)
	if err != nil {
		return domain.WorkUnitPRBinding{}, err
	}
	if b.UnitID != domain.WorkUnitID(unitID) || b.RepositoryID != repositoryID ||
		int64(b.PRNumber) != prNumber || formatTime(b.RecordedAt) != recordedAt {
		return domain.WorkUnitPRBinding{}, errRowInconsistent
	}
	return b, nil
}

func (tx *ReadTx) GetWorkUnitPRBinding(ctx context.Context, unitID domain.WorkUnitID) (domain.WorkUnitPRBinding, error) {
	b, err := tx.scanWorkUnitPRBinding(tx.tx.QueryRowContext(ctx, getWorkUnitPRBindingSQL, unitID))
	if err != nil {
		return domain.WorkUnitPRBinding{}, fmt.Errorf("get work unit pr binding %s: %w", unitID, notFoundOr(err))
	}
	return b, nil
}

func (tx *InternalTx) AppendPullMergeFact(ctx context.Context, f domain.PullMergeFact) (bool, error) {
	body, err := encode(f)
	if err != nil {
		return false, fmt.Errorf("append pull merge fact: %w", err)
	}
	latest, err := tx.scanPullMergeFact(tx.tx.QueryRowContext(ctx, latestPullMergeFactSQL, f.RepositoryID, f.PRNumber))
	switch {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return false, fmt.Errorf("append pull merge fact %s#%d: %w", f.Repo, f.PRNumber, err)
	default:
		if !f.MaterialChangeFrom(latest) {
			return false, nil
		}
	}
	if _, err := tx.tx.ExecContext(ctx, insertPullMergeFactSQL,
		f.RepositoryID, f.PRNumber, body, formatTime(f.ObservedAt)); err != nil {
		return false, fmt.Errorf("append pull merge fact %s#%d: %w", f.Repo, f.PRNumber, err)
	}
	return true, nil
}

func (tx *ReadTx) scanPullMergeFact(sc scanner) (domain.PullMergeFact, error) {
	var (
		repositoryID, prNumber int64
		observedAt             string
		body                   []byte
	)
	if err := sc.Scan(&repositoryID, &prNumber, &body, &observedAt); err != nil {
		return domain.PullMergeFact{}, err
	}
	f, err := decode[domain.PullMergeFact](body)
	if err != nil {
		return domain.PullMergeFact{}, err
	}
	if f.RepositoryID != repositoryID || int64(f.PRNumber) != prNumber ||
		formatTime(f.ObservedAt) != observedAt {
		return domain.PullMergeFact{}, errRowInconsistent
	}
	return f, nil
}

func (tx *ReadTx) LatestPullMergeFact(ctx context.Context, repositoryID int64, prNumber int) (domain.PullMergeFact, error) {
	f, err := tx.scanPullMergeFact(tx.tx.QueryRowContext(ctx, latestPullMergeFactSQL, repositoryID, prNumber))
	if err != nil {
		return domain.PullMergeFact{}, fmt.Errorf("latest pull merge fact %d#%d: %w", repositoryID, prNumber, notFoundOr(err))
	}
	return f, nil
}

func (tx *ReadTx) ListPullMergeFacts(ctx context.Context, repositoryID int64, prNumber int) ([]domain.PullMergeFact, error) {
	rows, err := tx.tx.QueryContext(ctx, listPullMergeFactsSQL, repositoryID, prNumber)
	if err != nil {
		return nil, fmt.Errorf("list pull merge facts %d#%d: %w", repositoryID, prNumber, err)
	}
	defer func() { _ = rows.Close() }()
	var facts []domain.PullMergeFact
	for rows.Next() {
		f, err := tx.scanPullMergeFact(rows)
		if err != nil {
			return nil, fmt.Errorf("list pull merge facts %d#%d: %w", repositoryID, prNumber, err)
		}
		facts = append(facts, f)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list pull merge facts %d#%d: %w", repositoryID, prNumber, err)
	}
	return facts, nil
}

func (tx *InternalTx) AppendIssueStateFact(ctx context.Context, f domain.IssueStateFact) (bool, error) {
	return tx.RefreshIssueStateFact(ctx, f, time.Time{})
}

func (tx *InternalTx) RefreshIssueStateFact(
	ctx context.Context, f domain.IssueStateFact, notBefore time.Time,
) (bool, error) {
	body, err := encode(f)
	if err != nil {
		return false, fmt.Errorf("append issue state fact: %w", err)
	}
	latest, err := tx.scanIssueStateFact(tx.tx.QueryRowContext(ctx, latestIssueStateFactSQL, f.RepositoryID, f.IssueNumber))
	switch {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return false, fmt.Errorf("append issue state fact %s#%d: %w", f.Repo, f.IssueNumber, err)
	default:
		if !f.MaterialChangeFrom(latest) && !latest.ObservedAt.Before(notBefore) {
			return false, nil
		}
	}
	if _, err := tx.tx.ExecContext(ctx, insertIssueStateFactSQL,
		f.RepositoryID, f.IssueNumber, body, formatTime(f.ObservedAt)); err != nil {
		return false, fmt.Errorf("append issue state fact %s#%d: %w", f.Repo, f.IssueNumber, err)
	}
	return true, nil
}

func (tx *ReadTx) scanIssueStateFact(sc scanner) (domain.IssueStateFact, error) {
	var body []byte
	if err := sc.Scan(&body); err != nil {
		return domain.IssueStateFact{}, err
	}
	return decode[domain.IssueStateFact](body)
}

func (tx *ReadTx) LatestIssueStateFact(ctx context.Context, repositoryID int64, issueNumber int) (domain.IssueStateFact, error) {
	f, err := tx.scanIssueStateFact(tx.tx.QueryRowContext(ctx, latestIssueStateFactSQL, repositoryID, issueNumber))
	if err != nil {
		return domain.IssueStateFact{}, fmt.Errorf("latest issue state fact %d#%d: %w", repositoryID, issueNumber, notFoundOr(err))
	}
	return f, nil
}

func (tx *ReadTx) ListIssueStateFacts(ctx context.Context, repositoryID int64, issueNumber int) ([]domain.IssueStateFact, error) {
	rows, err := tx.tx.QueryContext(ctx, listIssueStateFactsSQL, repositoryID, issueNumber)
	if err != nil {
		return nil, fmt.Errorf("list issue state facts %d#%d: %w", repositoryID, issueNumber, err)
	}
	defer func() { _ = rows.Close() }()
	var facts []domain.IssueStateFact
	for rows.Next() {
		f, err := tx.scanIssueStateFact(rows)
		if err != nil {
			return nil, fmt.Errorf("list issue state facts %d#%d: %w", repositoryID, issueNumber, err)
		}
		facts = append(facts, f)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list issue state facts %d#%d: %w", repositoryID, issueNumber, err)
	}
	return facts, nil
}

func (tx *InternalTx) RecordWorkUnitCompletion(ctx context.Context, c domain.WorkUnitCompletion) error {
	declaration, err := tx.GetWorkUnitDeclaration(ctx, c.UnitID)
	if err == nil {
		if err := tx.requireRunEpisodeOpen(ctx, declaration.RunID); err != nil {
			return err
		}
	} else if !errors.Is(err, ErrNotFound) {
		return err
	}
	body, err := encode(c)
	if err != nil {
		return fmt.Errorf("put work unit completion: %w", err)
	}
	supported, err := tx.completionSupported(ctx, c)
	if err != nil {
		return err
	}
	if !supported {
		stored, err := tx.existingBody(ctx, selectWorkUnitCompletionBodySQL, c.UnitID)
		if err != nil {
			return err
		}
		if stored != nil && string(stored) != body {
			return ErrImmutableConflict
		}
		return ErrCompletionUnsupported
	}
	if err := tx.putImmutable(ctx, insertWorkUnitCompletionSQL,
		[]any{c.UnitID, body, formatTime(c.RecordedAt)},
		selectWorkUnitCompletionBodySQL, []any{c.UnitID}, body); err != nil {
		return fmt.Errorf("put work unit completion %s: %w", c.UnitID, err)
	}
	return nil
}

func (tx *ReadTx) scanWorkUnitCompletion(sc scanner) (domain.WorkUnitCompletion, error) {
	_, c, err := tx.scanIdentifiedWorkUnitCompletion(sc)
	return c, err
}

func (tx *ReadTx) scanIdentifiedWorkUnitCompletion(
	sc scanner,
) (domain.WorkUnitID, domain.WorkUnitCompletion, error) {
	var (
		unitID string
		body   []byte
	)
	if err := sc.Scan(&unitID, &body); err != nil {
		return "", domain.WorkUnitCompletion{}, err
	}
	c, err := decode[domain.WorkUnitCompletion](body)
	if err != nil {
		return domain.WorkUnitID(unitID), domain.WorkUnitCompletion{},
			fmt.Errorf("%w: %w", errRowInconsistent, err)
	}
	return domain.WorkUnitID(unitID), c, nil
}

func IsRowVerdict(err error) bool {
	if err == nil {
		return false
	}
	return errors.Is(err, ErrNotFound) || errors.Is(err, ErrDeclarationUnsupported) ||
		errors.Is(err, ErrCompletionUnsupported) || errors.Is(err, errRowInconsistent) ||
		errors.Is(err, domain.ErrParentKeyMismatch)
}

var ErrCompletionUnsupported = errors.New(
	"stored completion is not supported by the recorded declaration, binding, and facts")

func (tx *ReadTx) GetWorkUnitCompletion(ctx context.Context, unitID domain.WorkUnitID) (domain.WorkUnitCompletion, error) {
	c, err := tx.scanWorkUnitCompletion(tx.tx.QueryRowContext(ctx, getWorkUnitCompletionSQL, unitID))
	if err != nil {
		return domain.WorkUnitCompletion{}, fmt.Errorf("get work unit completion %s: %w", unitID, notFoundOr(err))
	}
	supported, err := tx.completionSupported(ctx, c)
	if err != nil {
		return domain.WorkUnitCompletion{}, fmt.Errorf("get work unit completion %s: %w", unitID, err)
	}
	if !supported {
		return domain.WorkUnitCompletion{}, fmt.Errorf("get work unit completion %s: %w", unitID, ErrCompletionUnsupported)
	}
	return c, nil
}

func (tx *ReadTx) ListWorkUnitCompletions(ctx context.Context) ([]domain.WorkUnitCompletion, []domain.WorkUnitID, error) {
	rows, err := tx.tx.QueryContext(ctx, listWorkUnitCompletionsSQL)
	if err != nil {
		return nil, nil, fmt.Errorf("list work unit completions: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var (
		supported   []domain.WorkUnitCompletion
		unsupported []domain.WorkUnitID
	)
	for rows.Next() {
		unitID, c, err := tx.scanIdentifiedWorkUnitCompletion(rows)
		if IsRowVerdict(err) {
			unsupported = append(unsupported, unitID)
			continue
		}
		if err != nil {
			return nil, nil, fmt.Errorf("list work unit completions: %w", err)
		}
		ok, err := tx.completionSupported(ctx, c)
		if IsRowVerdict(err) {
			unsupported = append(unsupported, c.UnitID)
			continue
		}
		if err != nil {
			return nil, nil, fmt.Errorf("list work unit completions %s: %w", c.UnitID, err)
		}
		if !ok {
			unsupported = append(unsupported, c.UnitID)
			continue
		}
		supported = append(supported, c)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("list work unit completions: %w", err)
	}
	return supported, unsupported, nil
}

func (tx *ReadTx) completionSupported(ctx context.Context, c domain.WorkUnitCompletion) (bool, error) {
	declaration, err := tx.GetWorkUnitDeclaration(ctx, c.UnitID)
	if IsRowVerdict(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	binding, err := tx.EffectiveWorkUnitPRBinding(ctx, c.UnitID)
	if IsRowVerdict(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	pulls, err := tx.ListPullMergeFacts(ctx, binding.RepositoryID, binding.PRNumber)
	if IsRowVerdict(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var issues []domain.IssueStateFact
	if declaration.BoundIssue != nil {
		issues, err = tx.ListIssueStateFacts(ctx, binding.RepositoryID, *declaration.BoundIssue)
		if IsRowVerdict(err) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
	}
	for _, pull := range pulls {
		if !pull.Merged || pull.MergeCommitSHA != c.MergeCommitSHA {
			continue
		}
		effective, _, err := tx.bindingForPull(ctx, binding, pull)
		if err != nil {
			return false, err
		}
		if derived, ok := domain.EvaluateWorkUnitCompletion(declaration, effective, pull, nil); ok && derived.Equal(c) {
			return true, nil
		}
		for i := range issues {
			if derived, ok := domain.EvaluateWorkUnitCompletion(declaration, effective, pull, &issues[i]); ok && derived.Equal(c) {
				return true, nil
			}
		}
	}
	return false, nil
}

func (tx *ReadTx) UnmergedPrerequisites(
	ctx context.Context, repositoryID int64, issues []int, observedSince time.Time,
) ([]domain.UnmergedPrerequisite, error) {
	var unmerged []domain.UnmergedPrerequisite
	for _, number := range issues {
		fact, err := tx.LatestIssueStateFact(ctx, repositoryID, number)
		if err != nil && !errors.Is(err, ErrNotFound) {
			return nil, fmt.Errorf("unmerged prerequisites: %w", err)
		}
		closed := err == nil && fact.State == domain.IssueClosed && !fact.ObservedAt.Before(observedSince)
		if closed && fact.ClosedByCommitSHA != "" {
			continue
		}
		merged, err := tx.issueWorkUnitMerged(ctx, repositoryID, number)
		if err != nil {
			return nil, fmt.Errorf("unmerged prerequisites %d#%d: %w", repositoryID, number, err)
		}
		if !merged {
			unmerged = append(unmerged, domain.UnmergedPrerequisite{IssueNumber: number, ClosedUnmerged: closed})
		}
	}
	return unmerged, nil
}

func (tx *ReadTx) issueWorkUnitMerged(ctx context.Context, repositoryID int64, issueNumber int) (bool, error) {
	units, err := tx.completedUnitsForIssue(ctx, repositoryID, issueNumber)
	if err != nil {
		return false, err
	}
	for _, unit := range units {
		_, err := tx.GetWorkUnitCompletion(ctx, unit)
		if err == nil {
			return true, nil
		}
		if !IsRowVerdict(err) {
			return false, err
		}
	}
	return false, nil
}

func (tx *ReadTx) completedUnitsForIssue(
	ctx context.Context, repositoryID int64, issueNumber int,
) ([]domain.WorkUnitID, error) {
	rows, err := tx.tx.QueryContext(ctx, completedUnitsForIssueSQL, repositoryID, issueNumber)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var units []domain.WorkUnitID
	for rows.Next() {
		var unit domain.WorkUnitID
		if err := rows.Scan(&unit); err != nil {
			return nil, err
		}
		units = append(units, unit)
	}
	return units, rows.Err()
}

func (tx *InternalTx) RecordWorkUnitRebaseProof(ctx context.Context, p domain.WorkUnitRebaseProof) error {
	binding, err := tx.GetWorkUnitPRBinding(ctx, p.UnitID)
	if err != nil {
		return fmt.Errorf("put work unit rebase proof: %w", err)
	}
	if binding.RepositoryID != p.RepositoryID || binding.PRNumber != p.PRNumber {
		return fmt.Errorf("put work unit rebase proof %s names %d#%d, the unit is bound to %d#%d: %w",
			p.UnitID, p.RepositoryID, p.PRNumber, binding.RepositoryID, binding.PRNumber,
			domain.ErrParentKeyMismatch)
	}
	body, err := encode(p)
	if err != nil {
		return fmt.Errorf("put work unit rebase proof: %w", err)
	}
	if err := tx.putImmutable(ctx, insertWorkUnitRebaseProofSQL,
		[]any{p.UnitID, p.ProvenHeadSHA, body, formatTime(p.RecordedAt)},
		selectWorkUnitRebaseProofBodySQL, []any{p.UnitID, p.ProvenHeadSHA}, body); err != nil {
		return fmt.Errorf("put work unit rebase proof %s at %s: %w", p.UnitID, p.ProvenHeadSHA, err)
	}
	return nil
}

func (tx *ReadTx) scanWorkUnitRebaseProof(sc scanner) (domain.WorkUnitRebaseProof, error) {
	var (
		unitID, provenHead, recordedAt string
		body                           []byte
	)
	if err := sc.Scan(&unitID, &provenHead, &body, &recordedAt); err != nil {
		return domain.WorkUnitRebaseProof{}, err
	}
	p, err := decode[domain.WorkUnitRebaseProof](body)
	if err != nil {
		return domain.WorkUnitRebaseProof{}, fmt.Errorf("%w: %w", errRowInconsistent, err)
	}
	if p.UnitID != domain.WorkUnitID(unitID) || p.ProvenHeadSHA != provenHead ||
		formatTime(p.RecordedAt) != recordedAt {
		return domain.WorkUnitRebaseProof{}, errRowInconsistent
	}
	return p, nil
}

func (tx *ReadTx) GetWorkUnitRebaseProof(
	ctx context.Context, unitID domain.WorkUnitID, headSHA string,
) (domain.WorkUnitRebaseProof, error) {
	p, err := tx.scanWorkUnitRebaseProof(tx.tx.QueryRowContext(ctx, getWorkUnitRebaseProofSQL, unitID, headSHA))
	if err != nil {
		return domain.WorkUnitRebaseProof{}, fmt.Errorf("get work unit rebase proof %s at %s: %w",
			unitID, headSHA, notFoundOr(err))
	}
	return p, nil
}

func (tx *ReadTx) ListWorkUnitRebaseProofs(
	ctx context.Context, unitID domain.WorkUnitID,
) ([]domain.WorkUnitRebaseProof, error) {
	rows, err := tx.tx.QueryContext(ctx, listWorkUnitRebaseProofsSQL, unitID)
	if err != nil {
		return nil, fmt.Errorf("list work unit rebase proofs %s: %w", unitID, err)
	}
	defer func() { _ = rows.Close() }()
	var proofs []domain.WorkUnitRebaseProof
	for rows.Next() {
		p, err := tx.scanWorkUnitRebaseProof(rows)
		if err != nil {
			return nil, fmt.Errorf("list work unit rebase proofs %s: %w", unitID, err)
		}
		proofs = append(proofs, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list work unit rebase proofs %s: %w", unitID, err)
	}
	return proofs, nil
}
