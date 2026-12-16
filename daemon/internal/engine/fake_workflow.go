package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const feedbackStageName = "conversation_feedback"

type FakeRunSpec struct {
	RunID        domain.RunID
	ProjectID    domain.ProjectID
	SpecDigest   domain.Digest
	PolicyDigest domain.Digest
}

func (e *Engine) StartFakeRun(ctx context.Context, spec FakeRunSpec) (domain.Run, error) {
	want := domain.Run{
		ID: spec.RunID, ProjectID: spec.ProjectID,
		SpecDigest: spec.SpecDigest, PolicyDigest: spec.PolicyDigest,
		Stages: []domain.Stage{},
	}
	if err := want.Validate(); err != nil {
		return domain.Run{}, fmt.Errorf("start fake run: %w", err)
	}

	var existing domain.Run
	err := e.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		existing, err = tx.GetRun(ctx, want.ID)
		return err
	})
	switch {
	case err == nil:
		if existing.ProjectID != want.ProjectID || existing.SpecDigest != want.SpecDigest ||
			existing.PolicyDigest != want.PolicyDigest {
			return domain.Run{}, fmt.Errorf("start fake run %q: fixed bindings disagree with stored run: %w",
				want.ID, domain.ErrImmutableTransition)
		}
	case errors.Is(err, store.ErrNotFound):
		if err := e.store.Write(ctx, func(tx *store.WriteTx) error {
			if err := tx.AssignTask(ctx, &want, nil); err != nil {
				return err
			}
			return tx.PutRun(ctx, want)
		}); err != nil {
			return domain.Run{}, fmt.Errorf("start fake run %q: %w", want.ID, err)
		}
		existing = want
	case err != nil:
		return domain.Run{}, fmt.Errorf("start fake run %q: %w", want.ID, err)
	}

	names, err := displayNames(ctx, e.store, existing.ProjectID, domain.Subject{
		Type: domain.SubjectRun, ID: domain.SubjectID(existing.ID), RunID: &existing.ID,
	})
	if err != nil {
		return domain.Run{}, err
	}
	if _, err := e.ensureItem(ctx, initialItem(existing, names)); err != nil {
		return domain.Run{}, err
	}
	return existing, nil
}

type workflowRun struct {
	run      domain.Run
	gateErr  error
	approval *domain.AttentionItem
}

func (entry workflowRun) requireOpen(ctx context.Context, st *store.Store) error {
	if len(entry.run.Stages) == 0 {
		return entry.gateErr
	}
	return st.Read(ctx, func(tx *store.ReadTx) error {
		return tx.RequireRunWorkflowOpen(ctx, entry.run.ID)
	})
}

func (e *Engine) workflowRuns(ctx context.Context) ([]workflowRun, error) {
	var runs []workflowRun
	var pending []int
	err := e.store.Read(ctx, func(tx *store.ReadTx) error {
		snapshots, err := tx.ListRuns(ctx)
		if err != nil {
			return err
		}
		for _, snap := range snapshots {
			entry := workflowRun{run: snap.Value}
			if len(entry.run.Stages) == 0 {
				entry.gateErr = tx.RequireRunWorkflowOpen(ctx, entry.run.ID)
				if entry.gateErr == nil {
					pending = append(pending, len(runs))
				}
			}
			runs = append(runs, entry)
		}
		return nil
	})
	if err != nil || len(pending) == 0 {
		return runs, err
	}
	err = e.signet.ReadAttentionItems(ctx, func(get signet.AttentionItemLookup) error {
		for _, i := range pending {
			entry := &runs[i]
			marker, err := get(initialItemID(entry.run.ID))
			entry.approval, entry.gateErr = fakeRunApproval(entry.run, marker, err)
		}
		return nil
	})
	return runs, err
}

func (e *Engine) reconcileRuns(ctx context.Context) (int, error) {
	runs, err := e.workflowRuns(ctx)
	if err != nil {
		return 0, err
	}
	transitions := 0
	for _, entry := range runs {
		if err := entry.requireOpen(ctx, e.store); errors.Is(err, store.ErrTaskWorkflowClosed) {
			continue
		} else if err != nil {
			return transitions, err
		}
		approval, err := entry.fakeRunApproval(ctx, e.signet)
		if err != nil {
			return transitions, err
		}
		if approval == nil || approval.Status != domain.StatusResolved {
			continue
		}
		advanced, err := e.reconcileRun(ctx, entry.run)
		if errors.Is(err, store.ErrTaskWorkflowClosed) {
			continue
		}
		if err != nil {
			return transitions, fmt.Errorf("run %q: %w", entry.run.ID, err)
		}
		transitions += advanced
	}
	return transitions, nil
}

func (entry workflowRun) fakeRunApproval(ctx context.Context, service *signet.Service) (*domain.AttentionItem, error) {
	if len(entry.run.Stages) == 0 {
		return entry.approval, entry.gateErr
	}
	marker, err := service.GetAttentionItem(ctx, initialItemID(entry.run.ID))
	return fakeRunApproval(entry.run, marker, err)
}

func fakeRunApproval(run domain.Run, marker signet.AttentionItemSnapshot, err error) (*domain.AttentionItem, error) {
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("find workflow marker for run %q: %w", run.ID, err)
	}
	if !sameWorkflowItem(marker.Item, initialItem(run, marker.Item.DisplayNames)) {
		return nil, fmt.Errorf("workflow marker for run %q disagrees with its binding: %w",
			run.ID, domain.ErrParentKeyMismatch)
	}
	return &marker.Item, nil
}

func (e *Engine) reconcileRun(ctx context.Context, run domain.Run) (int, error) {
	names, err := displayNames(ctx, e.store, run.ProjectID, runSubject(run))
	if err != nil {
		return 0, err
	}
	feedbackCreated, err := e.ensureItem(ctx, feedbackItem(run, names))
	if err != nil {
		return 0, err
	}
	stageAdded, err := e.ensureFeedbackStage(ctx, run.ID)
	return boolCount(feedbackCreated) + boolCount(stageAdded), err
}

func (e *Engine) ensureItem(ctx context.Context, want domain.AttentionItem) (bool, error) {
	existing, err := e.signet.GetAttentionItem(ctx, want.ID)
	switch {
	case err == nil:
		if !sameWorkflowItem(existing.Item, want) {
			return false, fmt.Errorf("attention item %q disagrees with workflow binding: %w",
				want.ID, domain.ErrImmutableTransition)
		}
		return false, nil
	case errors.Is(err, store.ErrNotFound):
		createdAt := time.Now().UTC()
		want.CreatedAt = &createdAt
		if err := e.signet.PutItem(ctx, want); err != nil {
			return false, fmt.Errorf("create attention item %q: %w", want.ID, err)
		}
		return true, nil
	default:
		return false, err
	}
}

func (e *Engine) ensureFeedbackStage(ctx context.Context, runID domain.RunID) (bool, error) {
	added := false
	err := e.store.Write(ctx, func(tx *store.WriteTx) error {
		run, err := tx.GetRun(ctx, runID)
		if err != nil {
			return err
		}
		for _, stage := range run.Stages {
			if stage.ID != feedbackStageID(runID) {
				continue
			}
			if stage.Name != feedbackStageName {
				return fmt.Errorf("feedback stage %q has name %q: %w",
					stage.ID, stage.Name, domain.ErrImmutableTransition)
			}
			return errReplay
		}
		run.Stages = append(run.Stages, domain.Stage{
			ID: feedbackStageID(runID), RunID: runID,
			Name: feedbackStageName, Attempts: []domain.Attempt{},
		})
		if err := tx.PutRun(ctx, run); err != nil {
			return err
		}
		added = true
		return nil
	})
	if errors.Is(err, errReplay) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("ensure feedback stage for run %q: %w", runID, err)
	}
	return added, nil
}

func runSubject(run domain.Run) domain.Subject {
	return domain.Subject{Type: domain.SubjectRun, ID: domain.SubjectID(run.ID), RunID: &run.ID, TaskID: &run.TaskID}
}

func initialItem(run domain.Run, displayNames *domain.DisplayNames) domain.AttentionItem {
	runID := run.ID
	item, err := domain.NewAttentionItem(domain.AttentionItemInput{
		ID: initialItemID(run.ID), ProjectID: run.ProjectID,
		Subject: domain.Subject{Type: domain.SubjectRun, ID: domain.SubjectID(run.ID), RunID: &runID},
		Type:    domain.AttentionSpecApproval, Priority: domain.PriorityNormal,
		Reason:            "Approve the fake run before conversation feedback.",
		RequestedDecision: []domain.Action{domain.ActionApprove},
		DisplayNames:      displayNames,
		ItemVersion:       1, InterruptionClass: domain.InterruptionPlannedGate,
		CreatedAt: nil,
		Status:    domain.StatusOpen,
	}, nil)
	if err != nil {
		panic(fmt.Sprintf("engine initial item invariant: %v", err))
	}
	return item
}

func feedbackItem(run domain.Run, displayNames *domain.DisplayNames) domain.AttentionItem {
	runID := run.ID
	item, err := domain.NewAttentionItem(domain.AttentionItemInput{
		ID: feedbackItemID(run.ID), ProjectID: run.ProjectID,
		Subject: domain.Subject{Type: domain.SubjectRun, ID: domain.SubjectID(run.ID), RunID: &runID},
		Type:    domain.AttentionSpecApproval, Priority: domain.PriorityNormal,
		Reason:            "Discuss the approved fake run with the agent.",
		RequestedDecision: []domain.Action{domain.ActionDiscuss},
		DisplayNames:      displayNames,
		ItemVersion:       1, InterruptionClass: domain.InterruptionPlannedGate,
		CreatedAt: nil,
		Status:    domain.StatusOpen,
	}, nil)
	if err != nil {
		panic(fmt.Sprintf("engine feedback item invariant: %v", err))
	}
	return item
}

func initialItemID(runID domain.RunID) domain.ItemID {
	return domain.ItemID("approval-" + string(runID))
}

func feedbackItemID(runID domain.RunID) domain.ItemID {
	return domain.ItemID("feedback-" + string(runID))
}

func feedbackStageID(runID domain.RunID) domain.StageID {
	return domain.StageID("feedback-" + string(runID))
}

func sameWorkflowItem(got, want domain.AttentionItem) bool {
	return got.ID == want.ID && got.ProjectID == want.ProjectID &&
		got.Subject.Type == want.Subject.Type && got.Subject.ID == want.Subject.ID &&
		sameRunID(got.Subject.RunID, want.Subject.RunID) && got.Type == want.Type &&
		got.Priority == want.Priority && got.Reason == want.Reason &&
		slices.Equal(got.RequestedDecision, want.RequestedDecision) &&
		len(got.EvidenceSnapshot) == 0 && len(got.AgentClaims) == 0 &&
		len(got.ArtifactDigests) == 0 && got.PRHeadSHA == "" &&
		got.CommitPlanNotice == nil && got.InterruptionClass == want.InterruptionClass &&
		got.ExpiresWhen == nil
}

func sameRunID(a, b *domain.RunID) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}
