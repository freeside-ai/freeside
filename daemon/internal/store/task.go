package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func (tx *WriteTx) GetOrCreateTask(ctx context.Context, projectID domain.ProjectID, source domain.SpecificationSource) (domain.Task, error) {
	key, err := tx.taskIntakeKey(ctx, source)
	if err != nil {
		return domain.Task{}, err
	}
	return tx.getOrCreateTask(ctx, projectID, key, &source, time.Now().UTC())
}

func (tx *ReadTx) taskIntakeKey(ctx context.Context, source domain.SpecificationSource) (string, error) {
	if err := source.Validate(); err != nil {
		return "", err
	}
	switch source.Kind {
	case domain.SpecificationSourceWorkItemArtifact:
		artifact, err := tx.GetArtifact(ctx, source.WorkItemArtifactID)
		if err != nil {
			return "", err
		}
		if artifact.Type != domain.ArtifactKindSpecification {
			return "", domain.ErrParentKeyMismatch
		}
		return "source:" + string(artifact.Digest), nil
	case domain.SpecificationSourceIssueSubject:
		return fmt.Sprintf("issue:%d:%d", source.IssueSubject.RepositoryID, source.IssueSubject.IssueNumber), nil
	}
	return "", domain.ErrInvalidSpecificationSourceKind
}

const retiredIntakeKeyPrefix = "deleted:"

func retiredIntakeKey(taskID domain.TaskID, key string) string {
	return retiredIntakeKeyPrefix + string(taskID) + ":" + key
}

func parseRetiredIntakeKey(key string) (domain.TaskID, string, bool) {
	rest, retired := strings.CutPrefix(key, retiredIntakeKeyPrefix)
	if !retired {
		return "", key, false
	}
	taskID, original, _ := strings.Cut(rest, ":")
	return domain.TaskID(taskID), original, true
}

func (tx *WriteTx) getOrCreateTask(ctx context.Context, projectID domain.ProjectID, key string, source *domain.SpecificationSource, createdAt time.Time) (domain.Task, error) {
	id := domain.TaskID("task-" + rand.Text())
	result, err := tx.tx.ExecContext(ctx, `INSERT INTO task_intake_keys (project_id, intake_key, task_id)
		VALUES (?, ?, ?) ON CONFLICT (project_id, intake_key) DO NOTHING`, projectID, key, id)
	if err != nil {
		return domain.Task{}, fmt.Errorf("register task intake: %w", err)
	}
	inserted, err := result.RowsAffected()
	if err != nil {
		return domain.Task{}, err
	}
	if inserted != 0 {
		task := domain.Task{
			ID: id, ProjectID: projectID, Source: source,
			Name:      domain.DisplayName{Text: string(id), Source: domain.DisplayNameSourceIdentifier},
			CreatedAt: createdAt, CampaignIDs: []domain.CampaignID{},
		}
		body, err := encode(task)
		if err != nil {
			return domain.Task{}, err
		}
		if _, err := tx.tx.ExecContext(ctx, `INSERT INTO tasks (id, project_id, entity_version, as_of_revision, body)
			VALUES (?, ?, 1, ?, ?)`, id, projectID, tx.asOfRevision, body); err != nil {
			return domain.Task{}, err
		}
	}
	if err := tx.tx.QueryRowContext(ctx, `SELECT task_id FROM task_intake_keys WHERE project_id = ? AND intake_key = ?`, projectID, key).Scan(&id); err != nil {
		return domain.Task{}, err
	}
	return tx.GetTask(ctx, id)
}

func (tx *ReadTx) GetTask(ctx context.Context, id domain.TaskID) (domain.Task, error) {
	snapshot, err := tx.GetTaskSnapshot(ctx, id)
	return snapshot.Value, err
}

func (tx *ReadTx) GetTaskByIntakeKey(ctx context.Context, projectID domain.ProjectID, key string) (domain.Task, error) {
	var id domain.TaskID
	if err := tx.tx.QueryRowContext(ctx,
		`SELECT task_id FROM task_intake_keys WHERE project_id = ? AND intake_key = ?`, projectID, key).Scan(&id); err != nil {
		return domain.Task{}, notFoundOr(err)
	}
	return tx.GetTask(ctx, id)
}

func (tx *ReadTx) GetTaskSnapshot(ctx context.Context, id domain.TaskID) (Snapshotted[domain.Task], error) {
	if tx.taskReads != nil {
		if cached, found := tx.taskReads[id]; found {
			if err := ctx.Err(); err != nil {
				return Snapshotted[domain.Task]{}, err
			}
			cached.Value = cloneTask(cached.Value)
			return cached, nil
		}
	}
	snapshot, err := tx.readTaskSnapshot(ctx, id)
	if err == nil && tx.taskReads != nil {
		cached := snapshot
		cached.Value = cloneTask(snapshot.Value)
		tx.taskReads[id] = cached
	}
	return snapshot, err
}

func cloneTask(task domain.Task) domain.Task {
	if task.Source != nil {
		source := *task.Source
		if source.IssueSubject != nil {
			issue := *source.IssueSubject
			source.IssueSubject = &issue
		}
		task.Source = &source
	}
	if task.SubmittedIssue != nil {
		issue := *task.SubmittedIssue
		task.SubmittedIssue = &issue
	}
	task.CampaignIDs = slices.Clone(task.CampaignIDs)
	if task.LifecycleFacts != nil {
		facts := slices.Clone(task.LifecycleFacts)
		for i := range facts {
			if facts[i].CampaignID != nil {
				campaign := *facts[i].CampaignID
				facts[i].CampaignID = &campaign
			}
			if facts[i].BindingUnitID != nil {
				unit := *facts[i].BindingUnitID
				facts[i].BindingUnitID = &unit
			}
		}
		task.LifecycleFacts = facts
	}
	if task.Cancellation != nil {
		cancellation := *task.Cancellation
		if cancellation.ClosedPRMerged != nil {
			merged := *cancellation.ClosedPRMerged
			cancellation.ClosedPRMerged = &merged
		}
		if cancellation.Target.Runs != nil {
			runs := slices.Clone(cancellation.Target.Runs)
			for i := range runs {
				if runs[i].CampaignID != nil {
					campaign := *runs[i].CampaignID
					runs[i].CampaignID = &campaign
				}
			}
			cancellation.Target.Runs = runs
		}
		if cancellation.Acknowledgement != nil {
			ack := *cancellation.Acknowledgement
			cancellation.Acknowledgement = &ack
		}
		task.Cancellation = &cancellation
	}
	return task
}

func (tx *ReadTx) readTaskSnapshot(ctx context.Context, id domain.TaskID) (Snapshotted[domain.Task], error) {
	var projectID domain.ProjectID
	var body []byte
	var snapshot Snapshot
	if err := tx.tx.QueryRowContext(ctx, `SELECT project_id, entity_version, as_of_revision, body FROM tasks WHERE id = ?`, id).
		Scan(&projectID, &snapshot.EntityVersion, &snapshot.AsOfRevision, &body); err != nil {
		return Snapshotted[domain.Task]{}, notFoundOr(err)
	}
	task, err := decode[domain.Task](body)
	if err != nil {
		return Snapshotted[domain.Task]{}, err
	}
	if task.ID != id || task.ProjectID != projectID || snapshot.EntityVersion < 1 || snapshot.AsOfRevision < 1 {
		return Snapshotted[domain.Task]{}, errRowInconsistent
	}
	var key string
	if err := tx.tx.QueryRowContext(ctx, `SELECT intake_key FROM task_intake_keys WHERE task_id = ? AND project_id = ?`, id, projectID).Scan(&key); err != nil {
		return Snapshotted[domain.Task]{}, notFoundOr(err)
	}
	if retiredFor, original, retired := parseRetiredIntakeKey(key); retired {
		if err := tx.requireTaskDeletionForRetiredKey(ctx, id, retiredFor); err != nil {
			return Snapshotted[domain.Task]{}, err
		}
		key = original
	}
	if task.Source != nil {
		want, err := tx.taskIntakeKey(ctx, *task.Source)
		if err != nil {
			return Snapshotted[domain.Task]{}, err
		}
		if identity, manual := strings.CutPrefix(key, "submission:"); manual {
			submission, err := tx.GetManualSubmission(ctx, identity)
			if err != nil {
				return Snapshotted[domain.Task]{}, err
			}
			if submission.ProjectID != projectID || task.Source.Kind != domain.SpecificationSourceWorkItemArtifact ||
				submission.SourceArtifactID != task.Source.WorkItemArtifactID || want != "source:"+string(submission.SourceDigest) {
				return Snapshotted[domain.Task]{}, errRowInconsistent
			}
		} else if key != want {
			return Snapshotted[domain.Task]{}, errRowInconsistent
		}
	} else if strings.HasPrefix(key, "submission:") {
		return Snapshotted[domain.Task]{}, errRowInconsistent
	}
	facts, err := tx.taskLifecycleFacts(ctx, id)
	if err != nil {
		return Snapshotted[domain.Task]{}, err
	}
	task.LifecycleFacts = facts
	task.Cancellation, err = tx.currentTaskCancellation(ctx, id)
	if err != nil {
		return Snapshotted[domain.Task]{}, err
	}
	if err := task.Validate(); err != nil {
		return Snapshotted[domain.Task]{}, err
	}
	return Snapshotted[domain.Task]{Value: task, Snapshot: snapshot}, nil
}

func (tx *ReadTx) taskLifecycleFacts(ctx context.Context, id domain.TaskID) ([]domain.TaskLifecycleFact, error) {
	rows, err := tx.tx.QueryContext(ctx, `SELECT ordinal, kind, run_id, campaign_id, binding_unit_id, source_id, recorded_at
		FROM task_lifecycle_facts WHERE task_id = ? ORDER BY ordinal`, id)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	facts := []domain.TaskLifecycleFact{}
	for rows.Next() {
		var f domain.TaskLifecycleFact
		var campaign, binding sql.NullString
		var recordedAt string
		if err := rows.Scan(&f.Ordinal, &f.Kind, &f.RunID, &campaign, &binding, &f.SourceID, &recordedAt); err != nil {
			return nil, err
		}
		if campaign.Valid {
			c := domain.CampaignID(campaign.String)
			f.CampaignID = &c
		}
		if binding.Valid {
			b := domain.WorkUnitID(binding.String)
			f.BindingUnitID = &b
		}
		t, err := parseTime(recordedAt)
		if err != nil {
			return nil, err
		}
		f.RecordedAt = t
		facts = append(facts, f)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(facts) > 0 {
		if err := tx.regateTaskLifecycleFacts(ctx, id, facts); err != nil {
			return nil, err
		}
		ids, err := tx.TaskRunIDs(ctx, id)
		if err != nil {
			return nil, err
		}
		for i := range facts {
			if facts[i].Kind == domain.TaskLifecycleOperatorCompleted {
				facts[i].EpisodeOrdinal = operatorCompletedStart(facts[:i], facts[i]).Ordinal
				continue
			}
			if facts[i].Kind != domain.TaskLifecycleCompleted {
				continue
			}
			resultIndex := slices.Index(ids, facts[i].RunID)
			facts[i].EpisodeOrdinal = -1
			for _, start := range facts[:i] {
				migrationPair := start.SourceID == "migration:start" && facts[i].SourceID == "migration:complete"
				if start.Kind == domain.TaskLifecycleStarted && (migrationPair || slices.Index(ids, start.RunID) <= resultIndex) {
					facts[i].EpisodeOrdinal = start.Ordinal
				}
			}
		}
	}
	return facts, nil
}

func (tx *ReadTx) regateTaskLifecycleFacts(ctx context.Context, id domain.TaskID, facts []domain.TaskLifecycleFact) error {
	rows, err := tx.tx.QueryContext(ctx, `SELECT tr.run_id, r.campaign_id
		FROM task_runs tr JOIN runs r ON r.id = tr.run_id WHERE tr.task_id = ?`, id)
	if err != nil {
		return err
	}
	runCampaigns := map[domain.RunID]sql.NullString{}
	for rows.Next() {
		var runID domain.RunID
		var campaign sql.NullString
		if err := rows.Scan(&runID, &campaign); err != nil {
			_ = rows.Close()
			return err
		}
		runCampaigns[runID] = campaign
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	for i, f := range facts {
		runCampaign, ok := runCampaigns[f.RunID]
		if !ok {
			return errRowInconsistent
		}
		switch f.Kind {
		case domain.TaskLifecycleStarted, domain.TaskLifecycleCompleted, domain.TaskLifecycleOperatorCompleted:
			runHasCampaign := runCampaign.Valid && runCampaign.String != ""
			factHasCampaign := f.CampaignID != nil
			if runHasCampaign != factHasCampaign ||
				(factHasCampaign && runCampaign.String != string(*f.CampaignID)) {
				return errRowInconsistent
			}
		case domain.TaskLifecycleAbandoned:
		}
		if f.Kind == domain.TaskLifecycleOperatorCompleted {
			if err := tx.regateOperatorCompletion(ctx, id, facts[:i], f); err != nil {
				return err
			}
			continue
		}
		if f.Kind != domain.TaskLifecycleCompleted {
			continue
		}
		if f.BindingUnitID == nil {
			return errRowInconsistent
		}
		var found int
		err := tx.tx.QueryRowContext(ctx, `SELECT 1 FROM work_unit_completions c
			JOIN work_unit_declarations d ON d.unit_id = c.unit_id
			WHERE c.unit_id = ? AND d.run_id = ?`, string(*f.BindingUnitID), string(f.RunID)).Scan(&found)
		if errors.Is(err, sql.ErrNoRows) {
			return errRowInconsistent
		}
		if err != nil {
			return err
		}
	}
	return nil
}

var errUnbackedOperatorCompletion = errors.New("operator completion lacks its start or complete command")

func (tx *ReadTx) regateOperatorCompletion(ctx context.Context, id domain.TaskID, earlier []domain.TaskLifecycleFact, fact domain.TaskLifecycleFact) error {
	start := operatorCompletedStart(earlier, fact)
	if start.Kind != domain.TaskLifecycleStarted || start.RunID != fact.RunID ||
		(start.CampaignID == nil) != (fact.CampaignID == nil) ||
		(start.CampaignID != nil && *start.CampaignID != *fact.CampaignID) {
		return errUnbackedOperatorCompletion
	}
	var found int
	err := tx.tx.QueryRowContext(ctx, `SELECT 1 FROM task_complete_commands
		WHERE task_id = ? AND start_ordinal = ? LIMIT 1`, id, start.Ordinal).Scan(&found)
	if errors.Is(err, sql.ErrNoRows) {
		return errUnbackedOperatorCompletion
	}
	return err
}

func operatorCompletedStart(earlier []domain.TaskLifecycleFact, fact domain.TaskLifecycleFact) domain.TaskLifecycleFact {
	for _, start := range earlier {
		if start.Kind == domain.TaskLifecycleStarted && domain.OperatorCompleteSourceID(start) == fact.SourceID {
			return start
		}
	}
	return domain.TaskLifecycleFact{}
}

func (tx *WriteTx) RecordTaskLifecycleFact(ctx context.Context, taskID domain.TaskID, fact domain.TaskLifecycleFact) error {
	check := fact
	check.Ordinal = 1
	if err := check.Validate(); err != nil {
		return fmt.Errorf("record task lifecycle fact: %w", err)
	}
	if fact.Kind == domain.TaskLifecycleStarted {
		if err := tx.captureClosedWorkflowMembership(ctx); err != nil {
			return err
		}
	}
	result, err := tx.tx.ExecContext(ctx, `INSERT INTO task_lifecycle_facts
		(task_id, ordinal, kind, run_id, campaign_id, binding_unit_id, source_id, recorded_at)
		SELECT ?, COALESCE(MAX(ordinal), 0) + 1, ?, ?, ?, ?, ?, ?
		FROM task_lifecycle_facts WHERE task_id = ?
		ON CONFLICT (task_id, source_id) DO NOTHING`,
		taskID, fact.Kind, fact.RunID, nullableCampaign(fact.CampaignID), nullableBinding(fact.BindingUnitID),
		fact.SourceID, formatTime(fact.RecordedAt), taskID)
	if err != nil {
		return fmt.Errorf("record task lifecycle fact: %w", err)
	}
	inserted, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if inserted == 0 {
		return nil
	}
	if _, err := tx.tx.ExecContext(ctx, `UPDATE tasks SET entity_version = entity_version + 1, as_of_revision = ? WHERE id = ?`, tx.asOfRevision, taskID); err != nil {
		return fmt.Errorf("advance task after lifecycle fact: %w", err)
	}
	return nil
}

var (
	ErrTaskAdmissionRequired  = errors.New("terminal task requires explicit WIP admission")
	ErrTaskCancellationFenced = errors.New("task cancellation fences further starts")
	ErrTaskWIPCapExhausted    = errors.New("task WIP cap exhausted")
)

func (tx *WriteTx) RecordTaskStart(ctx context.Context, runID domain.RunID, recordedAt time.Time) error {
	return tx.recordTaskStart(ctx, runID, recordedAt, false, 0)
}

func (tx *WriteTx) AdmitTaskStart(ctx context.Context, runID domain.RunID, recordedAt time.Time, wipCap int) error {
	if wipCap < 1 {
		return ErrTaskAdmissionRequired
	}
	return tx.recordTaskStart(ctx, runID, recordedAt, true, wipCap)
}

func (tx *WriteTx) RecordTaskStartAfterRelease(ctx context.Context, runID domain.RunID, recordedAt time.Time) error {
	run, err := tx.GetRun(ctx, runID)
	if err != nil {
		return err
	}
	if run.TaskID == "" {
		return nil
	}
	task, err := tx.GetTask(ctx, run.TaskID)
	if err != nil {
		return err
	}
	if err := tx.RequireTaskNotDeleted(ctx, task.ID); err != nil {
		return err
	}
	if task.Cancellation != nil {
		return ErrTaskCancellationFenced
	}
	if taskOperatorCompleted(task) {
		return fmt.Errorf("operator completed task: %w", ErrTaskCancellationFenced)
	}
	if err := tx.RequireRunWorkflowOpen(ctx, runID); err != nil {
		return err
	}
	if domain.TaskWIP(task) {
		return nil
	}
	start := task.CurrentStart()
	if start == nil || start.RunID != runID {
		return ErrTaskAdmissionRequired
	}
	var release *domain.TaskLifecycleFact
	abandoned := false
	for _, fact := range task.LifecycleFacts {
		if fact.Ordinal <= start.Ordinal {
			continue
		}
		switch fact.SourceID {
		case domain.AbandonSourceID(*start):
			abandoned = true
		case releaseSourceID(*start):
			if fact.Kind == domain.TaskLifecycleAbandoned && fact.RunID == runID {
				release = &fact
			}
		}
	}
	if release == nil || abandoned {
		return ErrTaskAdmissionRequired
	}
	var campaign *domain.CampaignID
	if run.CampaignID != "" {
		c := run.CampaignID
		campaign = &c
	}
	return tx.RecordTaskLifecycleFact(ctx, run.TaskID, domain.TaskLifecycleFact{
		Kind: domain.TaskLifecycleStarted, RunID: run.ID, CampaignID: campaign,
		SourceID:   "start:" + string(run.ID) + ":after:" + strconv.Itoa(release.Ordinal),
		RecordedAt: recordedAt.UTC(),
	})
}

func (tx *WriteTx) recordTaskStart(ctx context.Context, runID domain.RunID, recordedAt time.Time, admission bool, wipCap int) error {
	run, err := tx.GetRun(ctx, runID)
	if err != nil {
		return err
	}
	if run.TaskID == "" {
		return nil
	}
	task, err := tx.GetTask(ctx, run.TaskID)
	if err != nil {
		return err
	}
	if err := tx.RequireTaskNotDeleted(ctx, task.ID); err != nil {
		return err
	}
	if task.Cancellation != nil {
		return ErrTaskCancellationFenced
	}
	if taskOperatorCompleted(task) {
		return fmt.Errorf("operator completed task: %w", ErrTaskCancellationFenced)
	}
	if !admission {
		if err := tx.RequireRunWorkflowOpen(ctx, runID); err != nil {
			return err
		}
	}
	if domain.TaskWIP(task) {
		return nil
	}
	if task.CurrentStart() != nil && !admission {
		return ErrTaskAdmissionRequired
	}
	if admission {
		others, err := tx.CountProjectWIPTasks(ctx, task.ProjectID, task.ID)
		if err != nil {
			return err
		}
		if others >= wipCap {
			return ErrTaskWIPCapExhausted
		}
		for _, fact := range task.LifecycleFacts {
			if fact.Kind == domain.TaskLifecycleStarted && fact.RunID == runID {
				return ErrTaskAdmissionRequired
			}
		}
	}
	var campaign *domain.CampaignID
	if run.CampaignID != "" {
		c := run.CampaignID
		campaign = &c
	}
	return tx.RecordTaskLifecycleFact(ctx, run.TaskID, domain.TaskLifecycleFact{
		Kind: domain.TaskLifecycleStarted, RunID: run.ID, CampaignID: campaign,
		SourceID: "start:" + string(run.ID), RecordedAt: recordedAt.UTC(),
	})
}

func (tx *ReadTx) CountProjectWIPTasks(ctx context.Context, projectID domain.ProjectID, exclude domain.TaskID) (int, error) {
	tasks, err := tx.ListTasks(ctx)
	if err != nil {
		return 0, err
	}
	count := 0
	for _, snapshot := range tasks {
		task := snapshot.Value
		if task.ProjectID != projectID || task.ID == exclude || !domain.TaskWIP(task) {
			continue
		}
		waits, err := tx.awaitsPrerequisites(ctx, task)
		if err != nil {
			return 0, err
		}
		if !waits {
			count++
		}
	}
	return count, nil
}

func (tx *ReadTx) awaitsPrerequisites(ctx context.Context, task domain.Task) (bool, error) {
	start := task.CurrentStart()
	if start == nil {
		return false, nil
	}
	hold, held, err := tx.GetRunHold(ctx, start.RunID)
	if err != nil {
		return false, err
	}
	return held && hold.Reason == domain.HoldPrerequisitesUnmerged, nil
}

func (tx *WriteTx) RecordTaskCompletion(ctx context.Context, runID domain.RunID, unitID domain.WorkUnitID, recordedAt time.Time) error {
	if err := tx.requireRunEpisodeOpen(ctx, runID); err != nil {
		return err
	}
	run, err := tx.GetRun(ctx, runID)
	if err != nil {
		return err
	}
	if run.TaskID == "" {
		return nil
	}
	var campaign *domain.CampaignID
	if run.CampaignID != "" {
		c := run.CampaignID
		campaign = &c
	}
	binding := unitID
	return tx.RecordTaskLifecycleFact(ctx, run.TaskID, domain.TaskLifecycleFact{
		Kind: domain.TaskLifecycleCompleted, RunID: run.ID, CampaignID: campaign,
		BindingUnitID: &binding, SourceID: "complete:" + string(unitID), RecordedAt: recordedAt.UTC(),
	})
}

func (tx *WriteTx) AbandonTask(ctx context.Context, taskID domain.TaskID, recordedAt time.Time) (bool, error) {
	return tx.endTaskStart(ctx, taskID, recordedAt, domain.AbandonSourceID)
}

func (tx *WriteTx) ReleaseTaskStart(ctx context.Context, taskID domain.TaskID, recordedAt time.Time) (bool, error) {
	task, err := tx.GetTask(ctx, taskID)
	if err != nil {
		return false, err
	}
	completing, err := tx.TaskCompletionPending(ctx, task)
	if err != nil {
		return false, err
	}
	deleting, err := tx.TaskDeletionPending(ctx, task)
	if err != nil {
		return false, err
	}
	if completing || deleting {
		return false, nil
	}
	return tx.endTaskStart(ctx, taskID, recordedAt, releaseSourceID)
}

func (tx *WriteTx) endTaskStart(ctx context.Context, taskID domain.TaskID, recordedAt time.Time, sourceID func(domain.TaskLifecycleFact) string) (bool, error) {
	task, err := tx.GetTask(ctx, taskID)
	if err != nil {
		return false, err
	}
	start := task.CurrentStart()
	if start == nil {
		return false, nil
	}
	held := domain.TaskWIP(task)
	fact := domain.TaskLifecycleFact{
		Kind: domain.TaskLifecycleAbandoned, RunID: start.RunID,
		SourceID: sourceID(*start), RecordedAt: recordedAt.UTC(),
	}
	if err := tx.RecordTaskLifecycleFact(ctx, taskID, fact); err != nil {
		return false, err
	}
	return held, nil
}

func releaseSourceID(start domain.TaskLifecycleFact) string {
	return "release:" + start.SourceID
}

func (tx *ReadTx) tableExists(ctx context.Context, name string) (bool, error) {
	var found string
	err := tx.tx.QueryRowContext(ctx, `SELECT name FROM sqlite_master WHERE type = 'table' AND name = ?`, name).Scan(&found)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

func nullableCampaign(c *domain.CampaignID) any {
	if c == nil {
		return nil
	}
	return string(*c)
}

func nullableBinding(b *domain.WorkUnitID) any {
	if b == nil {
		return nil
	}
	return string(*b)
}

func (tx *ReadTx) ListTasks(ctx context.Context) ([]Snapshotted[domain.Task], error) {
	rows, err := tx.tx.QueryContext(ctx, `SELECT id FROM tasks ORDER BY id`)
	if err != nil {
		return nil, err
	}
	var ids []domain.TaskID
	for rows.Next() {
		var id domain.TaskID
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	out := make([]Snapshotted[domain.Task], 0, len(ids))
	for _, id := range ids {
		task, err := tx.GetTaskSnapshot(ctx, id)
		if err != nil {
			return nil, err
		}
		out = append(out, task)
	}
	return out, nil
}

func (tx *WriteTx) AssignTask(ctx context.Context, run *domain.Run, source *domain.SpecificationSource) error {
	if run.TaskID == "" {
		err := tx.tx.QueryRowContext(ctx, `SELECT task_id FROM runs WHERE id = ?`, run.ID).Scan(&run.TaskID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
	}
	expected, sourceDigest, err := tx.campaignTask(ctx, *run)
	if err != nil {
		return err
	}
	if expected != "" {
		if run.TaskID != "" && run.TaskID != expected {
			return domain.ErrParentKeyMismatch
		}
		run.TaskID = expected
	}
	if run.TaskID == "" && source == nil && sourceDigest != "" {
		task, err := tx.getOrCreateTask(ctx, run.ProjectID, "source:"+string(sourceDigest), nil, time.Now().UTC())
		if err != nil {
			return err
		}
		run.TaskID = task.ID
	}
	if run.TaskID == "" {
		var task domain.Task
		var err error
		if source != nil {
			task, err = tx.GetOrCreateTask(ctx, run.ProjectID, *source)
		} else {
			task, err = tx.getOrCreateTask(ctx, run.ProjectID, "orphan:"+string(run.ID), nil, time.Now().UTC())
		}
		if err != nil {
			return err
		}
		run.TaskID = task.ID
	}
	task, err := tx.GetTask(ctx, run.TaskID)
	if err != nil {
		return err
	}
	if task.ProjectID != run.ProjectID {
		return domain.ErrParentKeyMismatch
	}
	return nil
}

func (tx *WriteTx) recordTaskRun(ctx context.Context, run domain.Run) error {
	result, err := tx.tx.ExecContext(ctx, `INSERT INTO task_runs (task_id, ordinal, run_id)
		SELECT ?, COALESCE(MAX(ordinal), 0) + 1, ? FROM task_runs WHERE task_id = ?
		ON CONFLICT (run_id) DO NOTHING`, run.TaskID, run.ID, run.TaskID)
	if err != nil {
		return err
	}
	added, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if added != 0 {
		if err := tx.RequireTaskNotDeleted(ctx, run.TaskID); err != nil {
			return fmt.Errorf("add run %q: %w", run.ID, err)
		}
	}
	task, err := tx.GetTask(ctx, run.TaskID)
	if err != nil {
		return err
	}
	if run.CampaignID != "" && !slices.Contains(task.CampaignIDs, run.CampaignID) {
		task.CampaignIDs = append(task.CampaignIDs, run.CampaignID)
	}
	return tx.updateTask(ctx, task)
}

func (tx *WriteTx) updateTask(ctx context.Context, task domain.Task) error {
	task.LifecycleFacts = nil
	task.Cancellation = nil
	body, err := encode(task)
	if err != nil {
		return err
	}
	_, err = tx.tx.ExecContext(ctx, `UPDATE tasks SET body = ?, entity_version = entity_version + 1, as_of_revision = ? WHERE id = ?`, body, tx.asOfRevision, task.ID)
	return err
}

func (tx *WriteTx) SetTaskName(ctx context.Context, id domain.TaskID, name domain.DisplayName) error {
	task, err := tx.GetTask(ctx, id)
	if err != nil {
		return err
	}
	switch {
	case task.Name == name,
		task.Name.Source == domain.DisplayNameSourceOperator,
		task.Name.Source == domain.DisplayNameSourceIssue,
		task.Name.Source == domain.DisplayNameSourceSpecification && name.Source != domain.DisplayNameSourceIssue:
		return nil
	}
	if name.Source == domain.DisplayNameSourceIdentifier {
		return domain.ErrImmutableTransition
	}
	task.Name = name
	if err := tx.updateTask(ctx, task); err != nil {
		return err
	}
	_, err = tx.tx.ExecContext(ctx, `UPDATE attention_items
		SET entity_version = entity_version + 1, as_of_revision = ?
		WHERE subject_task_id = ?`, tx.asOfRevision, id)
	return err
}

func (tx *WriteTx) SetTaskSubmittedIssue(ctx context.Context, id domain.TaskID, issue domain.IssueSubjectRef) error {
	task, err := tx.GetTask(ctx, id)
	if err != nil || task.SubmittedIssue != nil {
		return err
	}
	task.SubmittedIssue = &issue
	if err := task.Validate(); err != nil {
		return err
	}
	return tx.updateTask(ctx, task)
}

func (tx *ReadTx) TaskRunIDs(ctx context.Context, id domain.TaskID) ([]domain.RunID, error) {
	rows, err := tx.tx.QueryContext(ctx, `SELECT run_id FROM task_runs WHERE task_id = ? ORDER BY ordinal`, id)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	ids := []domain.RunID{}
	for rows.Next() {
		var runID domain.RunID
		if err := rows.Scan(&runID); err != nil {
			return nil, err
		}
		ids = append(ids, runID)
	}
	return ids, rows.Err()
}
