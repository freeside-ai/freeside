package daemoncompose

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/scheduler"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const (
	SchedulerSystemProjectID = domain.ProjectID("project-system")
	DoctorScheduleID         = domain.ScheduleID("schedule-doctor")
	janitorScheduleID        = domain.ScheduleID("schedule-janitor")
	imageUpkeepScheduleID    = domain.ScheduleID("schedule-image-upkeep")
)

type (
	pullObserver  func(ctx context.Context, repo string, number int) (publish.PullObservation, error)
	issueObserver func(ctx context.Context, repo string, number int) (publish.IssueObservation, error)
)

type labelIssueObserver func(ctx context.Context, repo, label string) (publish.LabelIssuesObservation, error)

type NativeReviewObserver func(ctx context.Context, repo string, number int) (publish.PullReviewObservation, error)

func deadlineRegistration(st *store.Store) scheduler.Registration {
	return scheduler.Registration{Handle: func(
		ctx context.Context, ev domain.ScheduleEvent, sc domain.Schedule,
	) (scheduler.Consumption, error) {
		current, consumption, err := recheckItemSubject(ctx, st, ev, sc)
		if err != nil || consumption != nil {
			if consumption != nil {
				return *consumption, err
			}
			return scheduler.Consumption{}, err
		}
		if current.Status != domain.StatusOpen {
			resolved, err := sc.Concluded(
				domain.ScheduleResolved, domain.ResolutionSubjectConcluded, ev.FiredAt)
			if err != nil {
				return scheduler.Consumption{}, err
			}
			return scheduler.Consumption{
				Outcome: domain.OutcomeConditionNoLongerApplies, Schedule: &resolved,
			}, nil
		}
		if requiredCheckConcluded(sc.Kind, current) {
			resolved, err := sc.Concluded(
				domain.ScheduleResolved, domain.ResolutionConditionSatisfied, ev.FiredAt)
			if err != nil {
				return scheduler.Consumption{}, err
			}
			return scheduler.Consumption{
				Outcome: domain.OutcomeConditionNoLongerApplies, Schedule: &resolved,
			}, nil
		}
		fired, err := sc.Concluded(domain.ScheduleFired, domain.ResolutionDeadlineElapsed, ev.FiredAt)
		if err != nil {
			return scheduler.Consumption{}, err
		}
		return scheduler.Consumption{
			Outcome: domain.OutcomeHandled, Schedule: &fired,
			Commit: func(ctx context.Context, tx *store.WriteTx) error {
				item, err := tx.GetAttentionItem(ctx, *sc.Subject.ItemID)
				if errors.Is(err, store.ErrNotFound) {
					return scheduler.ErrStaleConsumption
				}
				if err != nil {
					return err
				}
				if item.Status != domain.StatusOpen || item.ItemVersion != *ev.Subject.ItemVersion {
					return scheduler.ErrStaleConsumption
				}
				if err := tx.RequireItemWorkflowOpen(ctx, item); errors.Is(err, store.ErrTaskWorkflowClosed) {
					return nil
				} else if err != nil {
					return err
				}
				deadline, ok := engine.PublicationWatchDeadline(sc.Kind)
				if !ok {
					return fmt.Errorf("deadline schedule %s kind %q has no publication deadline", sc.ID, sc.Kind)
				}
				if ev.FiredAt.Before(*sc.FireAt) {
					return scheduler.ErrStaleConsumption
				}
				item.ElapsedDeadlines = append(slices.Clone(item.ElapsedDeadlines), domain.ElapsedDeadline{
					Kind:            sc.Kind,
					ArmedAt:         sc.FireAt.Add(-deadline).UTC(),
					DeadlineSeconds: int64(deadline / time.Second),
					ElapsedAt:       ev.FiredAt.UTC(),
				})
				item.ItemVersion++
				return tx.PutAttentionItem(ctx, item)
			},
		}, nil
	}}
}

func requiredCheckConcluded(kind domain.ScheduleKind, item domain.AttentionItem) bool {
	return kind == domain.SchedulePRChecksDeadline && item.RequiredCheck != nil &&
		item.RequiredCheck.State != domain.RequiredCheckPending
}

func recheckItemSubject(
	ctx context.Context, st *store.Store, ev domain.ScheduleEvent, sc domain.Schedule,
) (domain.AttentionItem, *scheduler.Consumption, error) {
	var current domain.AttentionItem
	err := st.Read(ctx, func(tx *store.ReadTx) error {
		var readErr error
		current, readErr = tx.GetAttentionItem(ctx, *sc.Subject.ItemID)
		return readErr
	})
	if errors.Is(err, store.ErrNotFound) {
		resolved, err := sc.Concluded(
			domain.ScheduleResolved, domain.ResolutionSubjectConcluded, ev.FiredAt)
		if err != nil {
			return domain.AttentionItem{}, nil, err
		}
		return domain.AttentionItem{}, &scheduler.Consumption{
			Outcome: domain.OutcomeConditionNoLongerApplies, Schedule: &resolved,
		}, nil
	}
	if err != nil {
		return domain.AttentionItem{}, nil, err
	}
	if current.ItemVersion != *ev.Subject.ItemVersion {
		version := current.ItemVersion
		subject := sc.Subject
		subject.ItemVersion = &version
		reArmed, err := sc.ReArmed(subject, sc.FireAt, ev.FiredAt)
		if err != nil {
			return domain.AttentionItem{}, nil, err
		}
		return domain.AttentionItem{}, &scheduler.Consumption{
			Outcome: domain.OutcomeReArmed, Schedule: &reArmed,
		}, nil
	}
	return current, nil, nil
}

func PublicationWatchRegistrations(st *store.Store) map[domain.ScheduleKind]scheduler.Registration {
	return map[domain.ScheduleKind]scheduler.Registration{
		domain.SchedulePRChecksDeadline:    deadlineRegistration(st),
		domain.ScheduleReviewWaitThreshold: deadlineRegistration(st),
	}
}

func NewFakeScheduler(st *store.Store) (*scheduler.Scheduler, error) {
	return scheduler.New(st, domain.ModeAttendedDev,
		func() time.Time { return time.Now().UTC() },
		PublicationWatchRegistrations(st))
}

func newClaudeScheduler(
	st *store.Store,
	cfg ClaudeStartupConfig,
	wiring *ClaudeComposition,
	runDoctor func(context.Context) error,
	collectUsage func(context.Context) error,
	upkeeps imageUpkeeps,
) (*scheduler.Scheduler, error) {
	now := func() time.Time { return time.Now().UTC() }
	failures := newScheduledFailureTracker(now, cfg.Logger)
	upkeepLogger := cfg.Logger
	if upkeepLogger == nil {
		upkeepLogger = slog.New(slog.DiscardHandler)
	}
	kinds := map[domain.ScheduleKind]scheduler.Registration{
		domain.ScheduleDoctor: {Handle: func(
			ctx context.Context, _ domain.ScheduleEvent, _ domain.Schedule,
		) (scheduler.Consumption, error) {
			err := runScheduledDoctorPass(ctx, wiring.runConformance, runDoctor)
			if err != nil {
				err = fmt.Errorf("scheduled doctor pass: %w", err)
			}
			if collectErr := collectUsage(ctx); collectErr != nil && ctx.Err() == nil {
				upkeepLogger.Warn("scheduled usage collection did not start", "error", collectErr)
			}
			return failures.consumption(domain.ScheduleDoctor, err)
		}},
		domain.ScheduleJanitor: {Handle: func(
			ctx context.Context, _ domain.ScheduleEvent, _ domain.Schedule,
		) (scheduler.Consumption, error) {
			err := wiring.janitor.RunScheduledPass(ctx)
			if err == nil {
				err = janitorRegistrationFailures(wiring.janitor.RegistrationFaults())
			}
			if err != nil {
				err = fmt.Errorf("installation janitor: %w", err)
			}
			return failures.consumption(domain.ScheduleJanitor, err)
		}},
		domain.ScheduleImageUpkeep: {Handle: func(
			ctx context.Context, _ domain.ScheduleEvent, _ domain.Schedule,
		) (scheduler.Consumption, error) {
			if err := upkeeps.runScheduled(ctx, upkeepLogger); err != nil {
				if ctx.Err() != nil {
					return scheduler.Consumption{}, err
				}
				return scheduler.Consumption{Outcome: domain.OutcomeObserveFailed}, nil
			}
			return failures.consumption(domain.ScheduleImageUpkeep, nil)
		}},
	}
	bumps := wiring.agentBaseBumps
	kinds[domain.ScheduleAgentBaseBump] = scheduler.Registration{Handle: func(
		ctx context.Context, event domain.ScheduleEvent, _ domain.Schedule,
	) (scheduler.Consumption, error) {
		if len(bumps) == 0 {
			upkeepLogger.Info("agent base bump: this start composed no bump; opened no task")
			return failures.consumption(domain.ScheduleAgentBaseBump, nil)
		}
		if err := bumps.handle(ctx, event); err != nil {
			if ctx.Err() != nil {
				return scheduler.Consumption{}, err
			}
			upkeepLogger.Warn("scheduled agent base bump failed", "error", err)
			return scheduler.Consumption{Outcome: domain.OutcomeObserveFailed}, nil
		}
		return failures.consumption(domain.ScheduleAgentBaseBump, nil)
	}}
	kinds[domain.ScheduleInstallationPoll] = InstallPollRegistration(wiring.authority, wiring.janitor)
	for kind, reg := range PublicationWatchRegistrations(st) {
		kinds[kind] = reg
	}
	return scheduler.New(st, cfg.Claude.OperatingMode, now, kinds)
}

func armTrustedConfigJobs(
	ctx context.Context, sched *scheduler.Scheduler, cfg ClaudeStartupConfig, wiring *ClaudeComposition,
) error {
	now := time.Now().UTC()
	type trustedJob struct {
		id       domain.ScheduleID
		kind     domain.ScheduleKind
		interval time.Duration
	}
	jobs := []trustedJob{
		{DoctorScheduleID, domain.ScheduleDoctor, cfg.DoctorInterval},
		{janitorScheduleID, domain.ScheduleJanitor, defaultJanitorInterval},
		{imageUpkeepScheduleID, domain.ScheduleImageUpkeep, cfg.DoctorInterval},
	}
	if wiring != nil && len(wiring.agentBaseBumps) != 0 {
		jobs = append(jobs, trustedJob{agentBaseBumpScheduleID, domain.ScheduleAgentBaseBump, agentBaseBumpInterval})
	}
	for _, job := range jobs {
		seconds := int64(job.interval / time.Second)
		schedule, err := domain.NewSchedule(domain.ScheduleInput{
			ID: job.id, ProjectID: SchedulerSystemProjectID, Kind: job.kind,
			Subject:   domain.ScheduleSubject{Type: domain.ScheduleSubjectTrustedConfig},
			CreatedAt: now, IntervalSeconds: &seconds,
		})
		if err != nil {
			return fmt.Errorf("arm %s: %w", job.id, err)
		}
		if err := sched.Arm(ctx, schedule, now.Add(job.interval)); err != nil {
			return fmt.Errorf("arm %s: %w", job.id, err)
		}
	}
	return nil
}
