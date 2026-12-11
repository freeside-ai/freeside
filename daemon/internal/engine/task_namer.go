package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/importer"
	"github.com/freeside-ai/freeside/daemon/internal/inference"
	"github.com/freeside-ai/freeside/daemon/internal/specify"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const taskNameQueueCapacity = 32

const maxTaskNameRunes = 60

var errInvalidOperatorName = errors.New("operator task name")

func operatorTaskName(raw string) (string, error) {
	name := strings.TrimSpace(raw)
	switch {
	case name == "":
		return "", fmt.Errorf("%w is blank", errInvalidOperatorName)
	case !utf8.ValidString(name):
		return "", fmt.Errorf("%w is not valid UTF-8", errInvalidOperatorName)
	case strings.ContainsAny(name, "\r\n"):
		return "", fmt.Errorf("%w is multiline", errInvalidOperatorName)
	case utf8.RuneCountInString(name) > maxTaskNameRunes:
		return "", fmt.Errorf("%w is longer than %d characters", errInvalidOperatorName, maxTaskNameRunes)
	case importer.ContainsSecret([]byte(name)):
		return "", fmt.Errorf("%w contains a credential", errInvalidOperatorName)
	}
	return name, nil
}

const taskNamerPurpose = "Name the task from the issue's requested outcome"

func (e *Engine) enqueueTaskName(run domain.Run) {
	e.taskNamesMu.Lock()
	defer e.taskNamesMu.Unlock()
	if _, active := e.taskNamesActive[run.TaskID]; active {
		return
	}
	if e.taskNamesOutstanding[run.ProjectID] < taskNameQueueCapacity {
		select {
		case e.taskNames <- run:
			e.taskNamesActive[run.TaskID] = struct{}{}
			e.taskNamesOutstanding[run.ProjectID]++
			delete(e.taskNamesFullWarned, run.ProjectID)
			return
		default:
		}
	}
	if _, warned := e.taskNamesFullWarned[run.ProjectID]; !warned {
		e.logger.Warn("task naming queue full", "project_id", run.ProjectID, "task_id", run.TaskID)
		e.taskNamesFullWarned[run.ProjectID] = struct{}{}
	}
}

func (e *Engine) runTaskNames(ctx context.Context) {
	var lanes sync.WaitGroup
	defer lanes.Wait()
	projectLanes := make(map[domain.ProjectID]chan domain.Run)
	for ctx.Err() == nil {
		select {
		case <-ctx.Done():
			return
		case run := <-e.taskNames:
			lane, ok := projectLanes[run.ProjectID]
			if !ok {
				lane = make(chan domain.Run, taskNameQueueCapacity)
				projectLanes[run.ProjectID] = lane
				lanes.Go(func() { e.runProjectTaskNames(ctx, lane) })
			}
			select {
			case <-ctx.Done():
				return
			case lane <- run:
			}
		}
	}
}

func (e *Engine) runProjectTaskNames(ctx context.Context, lane <-chan domain.Run) {
	for ctx.Err() == nil {
		select {
		case <-ctx.Done():
			return
		case run := <-lane:
			e.nameQueuedTask(ctx, run)
		}
	}
}

func (e *Engine) nameQueuedTask(ctx context.Context, run domain.Run) {
	if err := e.nameTaskIfUnnamed(ctx, run); err != nil {
		e.logger.Warn("task naming unavailable", "task_id", run.TaskID, "error", err)
	}
	e.taskNamesMu.Lock()
	defer e.taskNamesMu.Unlock()
	delete(e.taskNamesActive, run.TaskID)
	if e.taskNamesOutstanding[run.ProjectID]--; e.taskNamesOutstanding[run.ProjectID] == 0 {
		delete(e.taskNamesOutstanding, run.ProjectID)
	}
}

func taskHeadingName(body []byte) (string, string) {
	title, failure := fallbackSpecificationTitle(body)
	count := 0
	for offset := range title {
		if count == maxTaskNameRunes {
			title = title[:offset]
			break
		}
		count++
	}
	return strings.TrimSpace(title), failure
}

func issueTaskName(title string) (string, bool) {
	if !utf8.ValidString(title) || importer.ContainsSecret([]byte(title)) {
		return "", false
	}
	for line := range strings.Lines(title) {
		name := strings.TrimSpace(line)
		if name == "" {
			continue
		}
		if runes := []rune(name); len(runes) > maxTaskNameRunes {
			name = strings.TrimSpace(string(runes[:maxTaskNameRunes]))
		}
		return name, true
	}
	return "", false
}

func (e *Engine) nameTaskIfUnnamed(ctx context.Context, run domain.Run) error {
	if e.specification == nil {
		return nil
	}
	ctx, finish, err := e.beginTaskWork(ctx, run)
	if workflowAdvancementFenced(err) {
		return nil
	}
	if err != nil {
		return err
	}
	defer finish()
	var task domain.Task
	if err := e.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		task, err = tx.GetTask(ctx, run.TaskID)
		return err
	}); err != nil {
		return err
	}
	invocation := domain.InvocationID("task-namer-" + string(task.ID))
	if issue := task.Issue(); issue != nil &&
		task.Name.Source != domain.DisplayNameSourceOperator && task.Name.Source != domain.DisplayNameSourceIssue {
		named, err := e.nameTaskFromIssue(ctx, run, task.ID, *issue, invocation)
		if named {
			return nil
		}
		if err != nil && (task.Source.Kind == domain.SpecificationSourceIssueSubject ||
			!errors.Is(err, errTaskSourceUnavailable)) {
			return err
		}
	}
	if !e.inference.SupportsSite(inference.TaskNamerSiteID) ||
		task.Name.Source != domain.DisplayNameSourceIdentifier || task.Source == nil {
		return nil
	}
	source, err := e.readTaskSource(ctx, run, task, invocation, taskNamerPurpose)
	if err != nil {
		return err
	}
	input := inference.TaskNamerInput{
		Project: string(run.ProjectID), RootLineage: string(run.ID), SourceKind: string(task.Source.Kind),
		Repository: source.Repository, IssueNumber: source.IssueNumber,
		SourceText: source.Text, IssueTitle: source.IssueTitle, IssueBody: source.IssueBody,
	}
	truncateForSite(inference.TaskNamerSite(inference.Budget{}).MaxInputBytes,
		&input.IssueTitle, &input.SourceText, &input.IssueBody)
	if err := e.claimRunDispatch(ctx, run.ID); err != nil {
		if workflowAdvancementFenced(err) {
			return nil
		}
		return err
	}
	name, fallback, err := e.inference.NameTask(ctx, input)
	if err != nil || fallback {
		return err
	}
	err = e.store.Write(ctx, func(tx *store.WriteTx) error {
		current, err := tx.GetTask(ctx, task.ID)
		if err != nil || current.Name.Source != domain.DisplayNameSourceIdentifier {
			return err
		}
		return tx.SetTaskName(ctx, task.ID, domain.DisplayName{Text: name, Source: domain.DisplayNameSourceAgent})
	})
	if errors.Is(err, domain.ErrImmutableTransition) {
		return nil
	}
	return err
}

func (e *Engine) nameTaskFromIssue(
	ctx context.Context, run domain.Run, taskID domain.TaskID, issue domain.IssueSubjectRef, invocation domain.InvocationID,
) (bool, error) {
	source, err := e.readIssueSource(ctx, run, issue, invocation, taskNamerPurpose)
	if err != nil {
		return false, err
	}
	name, ok := issueTaskName(source.IssueTitle)
	if !ok {
		return false, nil
	}
	err = e.store.Write(ctx, func(tx *store.WriteTx) error {
		return tx.SetTaskName(ctx, taskID, domain.DisplayName{Text: name, Source: domain.DisplayNameSourceIssue})
	})
	return err == nil, err
}

type taskSource struct {
	Text        string
	Repository  string
	IssueNumber string
	IssueTitle  string
	IssueBody   string
	IssueLabels []string
}

var errTaskSourceUnavailable = errors.New("task source unavailable")

func (e *Engine) readTaskSource(
	ctx context.Context, run domain.Run, task domain.Task, invocation domain.InvocationID, purpose string,
) (taskSource, error) {
	var source taskSource
	if task.Source == nil {
		return source, nil
	}
	switch task.Source.Kind {
	case domain.SpecificationSourceWorkItemArtifact:
		var artifact domain.Artifact
		if err := e.store.Read(ctx, func(tx *store.ReadTx) error {
			var err error
			artifact, err = tx.GetArtifact(ctx, task.Source.WorkItemArtifactID)
			return err
		}); err != nil {
			return taskSource{}, err
		}
		body, err := readBoundedArtifactBlob(e.specification.blobs, artifact.Digest, exec.ProductionMaxInputBytes)
		if err != nil {
			return taskSource{}, fmt.Errorf("%w: %w", errTaskSourceUnavailable, err)
		}
		source.Text = string(body)
	case domain.SpecificationSourceIssueSubject:
		return e.readIssueSource(ctx, run, *task.Source.IssueSubject, invocation, purpose)
	}
	return source, nil
}

func (e *Engine) readIssueSource(
	ctx context.Context, run domain.Run, issue domain.IssueSubjectRef, invocation domain.InvocationID, purpose string,
) (taskSource, error) {
	var resolved domain.ResolvedPolicy
	var scope specify.ManagedRepository
	if err := e.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		if resolved, err = tx.GetResolvedPolicy(ctx, run.ID); err != nil {
			return err
		}
		scope, err = researchScope(ctx, tx, run.ProjectID)
		return err
	}); err != nil {
		return taskSource{}, err
	}
	settings, err := specify.ParsePolicy(resolved)
	if err != nil {
		return taskSource{}, err
	}
	source := taskSource{Repository: issue.Repo, IssueNumber: strconv.Itoa(issue.IssueNumber)}
	artifact, err := e.specification.fetcher.Fetch(ctx, invocation, 1,
		specify.FetchRequest{
			URL:     fmt.Sprintf("https://api.github.com/repositories/%d/issues/%d", issue.RepositoryID, issue.IssueNumber),
			Purpose: purpose,
		}, scope, settings.ResearchAllowlist, settings.ResearchMaxBytes)
	if err != nil {
		return taskSource{}, fmt.Errorf("%w: %w", errTaskSourceUnavailable, err)
	}
	body, err := readBoundedArtifactBlob(e.specification.blobs, artifact.Artifact.Digest, exec.ProductionMaxInputBytes)
	if err != nil {
		return taskSource{}, fmt.Errorf("%w: %w", errTaskSourceUnavailable, err)
	}
	evidence, err := specify.DecodeResearchEvidence(body)
	if err != nil {
		return taskSource{}, fmt.Errorf("%w: %w", errTaskSourceUnavailable, err)
	}
	var content struct {
		Title  string `json:"title"`
		Body   string `json:"body"`
		Labels []struct {
			Name string `json:"name"`
		} `json:"labels"`
	}
	if err := json.Unmarshal([]byte(evidence.Body), &content); err != nil {
		return taskSource{}, fmt.Errorf("%w: decode issue research: %w", errTaskSourceUnavailable, err)
	}
	source.IssueTitle, source.IssueBody = content.Title, content.Body
	for _, label := range content.Labels {
		source.IssueLabels = append(source.IssueLabels, label.Name)
	}
	return source, nil
}

func truncateForSite(maxInputBytes int, fields ...*string) {
	remaining := maxInputBytes/6 - 1024
	for _, field := range fields {
		if len(*field) > remaining {
			end := remaining
			for end > 0 && !utf8.RuneStart((*field)[end]) {
				end--
			}
			*field = (*field)[:end]
		}
		remaining -= len(*field)
	}
}
