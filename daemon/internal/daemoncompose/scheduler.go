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

// Durable-scheduler composition for the production (claude) daemon: the
// §5.16 permanent trusted-config jobs. The doctor and janitor keep their
// §10 obligations — including in attended_dev — with only their cadence
// migrated off plain tickers; each keeps its synchronous startup pass
// (main.go's initial doctor run, the janitor's coverage priming in
// composeClaudeDriver) as a direct call. A handler failure stops the
// scheduler loop, which the daemon consumes as a durable in-process stop.

const (
	SchedulerSystemProjectID = domain.ProjectID("project-system")
	DoctorScheduleID         = domain.ScheduleID("schedule-doctor")
	janitorScheduleID        = domain.ScheduleID("schedule-janitor")
	imageUpkeepScheduleID    = domain.ScheduleID("schedule-image-upkeep")
)

// pullObserver and issueObserver read one bound resource's state. The
// production composition observes through the publish reconciler's
// conditional reads; the fake lane's world holds PRs that never merge and
// issues that never close.
type (
	pullObserver  func(ctx context.Context, repo string, number int) (publish.PullObservation, error)
	issueObserver func(ctx context.Context, repo string, number int) (publish.IssueObservation, error)
)

// labelIssueObserver reads the open issues carrying one initiator label,
// conditionally through the publish reconciler (ReconcileLabelIssues). The
// label-intake loop consumes it to allocate occurrences; the fake lane wires no
// label observer.
type labelIssueObserver func(ctx context.Context, repo, label string) (publish.LabelIssuesObservation, error)

// NativeReviewObserver reads one PR's native (forge-hosted) review activity —
// its submitted reviews, inline review comments, and description reactions —
// as best-effort extra evidence (plan §5.16, §7). The production composition
// observes through the publish reconciler's conditional reads; the fake lane
// wires no native reviewer.
type NativeReviewObserver func(ctx context.Context, repo string, number int) (publish.PullReviewObservation, error)

// deadlineRegistration wires a one-shot publication deadline
// (pr_checks_deadline, review_wait_threshold). The handler first rechecks
// the event's expected subject version (§5.16): a stale expectation (a later
// item write bumped the version) re-arms under a new generation with the
// corrected binding and the same nominal deadline, so the elapsed wall time
// is never postponed and the deadline fires again on the next pass against
// the current binding. A matching, still-open item
// terminates fired-and-handled with deadline_elapsed on the synced
// aggregate, and the consuming transaction appends the elapse to the item
// itself (ElapsedDeadlines, #2752) at its next version, so the ready card and
// the sync projection carry it. The record says only that the deadline
// passed. A pr_checks_deadline whose item's required check has already
// concluded, passed or failed, resolves instead and records nothing: the
// card already shows the outcome (#3598). An item with no reading, because
// the base requires no check or no read has succeeded yet, still records
// the elapse.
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
			// Concluded between fire-time validation and consumption: record
			// the proof rather than a deadline that no longer applies.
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
				// The decisive check re-runs inside the consuming transaction:
				// an operator conclusion that serialized after the handler's
				// read abandons this consumption, and the next pass records
				// the subject's conclusion instead of a stale
				// deadline_elapsed.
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
				// An open item whose task workflow episode closed (an
				// abandonment whose retirement has not landed) refuses every
				// put. The deadline still elapsed; record it on the schedule
				// alone, as before #2752, rather than fail the handler, which
				// stops the scheduler.
				if err := tx.RequireItemWorkflowOpen(ctx, item); errors.Is(err, store.ErrTaskWorkflowClosed) {
					return nil
				} else if err != nil {
					return err
				}
				deadline, ok := engine.PublicationWatchDeadline(sc.Kind)
				if !ok {
					return fmt.Errorf("deadline schedule %s kind %q has no publication deadline", sc.ID, sc.Kind)
				}
				// A redelivery after the wall clock stepped back can fire
				// before the nominal deadline, which the record forbids.
				// Redeliver once the clock passes it.
				if ev.FiredAt.Before(*sc.FireAt) {
					return scheduler.ErrStaleConsumption
				}
				// FireAt is the nominal deadline, which a re-armed generation
				// keeps, so every generation records the same armed_at.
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

// requiredCheckConcluded reports whether a pr_checks_deadline's item already
// shows its required check passed or failed, so the deadline no longer
// applies.
func requiredCheckConcluded(kind domain.ScheduleKind, item domain.AttentionItem) bool {
	return kind == domain.SchedulePRChecksDeadline && item.RequiredCheck != nil &&
		item.RequiredCheck.State != domain.RequiredCheckPending
}

// recheckItemSubject is the consuming handler's §5.16 expectation recheck
// for attention-item subjects, shared by both deadline kinds:
// a vanished item resolves with recorded proof, and a moved item version
// re-arms with the corrected binding (the deadline keeps its nominal fire
// instant, so the re-armed generation is due immediately). A nil
// consumption with a nil error means the expectation held and the caller
// proceeds with the current item.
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

// PublicationWatchRegistrations is the shared registration set for the two
// §5.16 publication deadline kinds, identical in both daemon compositions.
// Work-unit completion after a merge is the active-resource reconciler's
// (§5.18), not a schedule's.
func PublicationWatchRegistrations(st *store.Store) map[domain.ScheduleKind]scheduler.Registration {
	return map[domain.ScheduleKind]scheduler.Registration{
		domain.SchedulePRChecksDeadline:    deadlineRegistration(st),
		domain.ScheduleReviewWaitThreshold: deadlineRegistration(st),
	}
}

// NewFakeScheduler runs the publication watch kinds for the walking-skeleton
// composition, keeping fake-lane parity with the production wiring.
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
			// Each pass starts usage collection without waiting for it (plan
			// §10). A collection failure shows only as its pool's refresh
			// status, so it stays out of the consumption: a failed doctor
			// pass stops the daemon, unless its failure is transient (a
			// runtime-command re-prove failure among them), which retries
			// at the next fire.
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
			// A failed pass decided nothing and changed nothing, and work
			// still runs in the configured image, so the failure is logged
			// and the next fire retries; it does not stop the daemon as a
			// doctor or janitor failure does. What a person must fix is
			// recorded as a host fault, which files an item. One
			// repository's failure never skips another's pass.
			if err := upkeeps.runScheduled(ctx, upkeepLogger); err != nil {
				if ctx.Err() != nil {
					return scheduler.Consumption{}, err
				}
				return scheduler.Consumption{Outcome: domain.OutcomeObserveFailed}, nil
			}
			return failures.consumption(domain.ScheduleImageUpkeep, nil)
		}},
	}
	// The bump kind registers even when this start composed no bump (no
	// manual project, or no project image), because a schedule an earlier start armed persists
	// and still fires; that fire opens nothing.
	bumps := wiring.agentBaseBumps
	kinds[domain.ScheduleAgentBaseBump] = scheduler.Registration{Handle: func(
		ctx context.Context, event domain.ScheduleEvent, _ domain.Schedule,
	) (scheduler.Consumption, error) {
		if len(bumps) == 0 {
			upkeepLogger.Info("agent base bump: this start composed no bump; opened no task")
			return failures.consumption(domain.ScheduleAgentBaseBump, nil)
		}
		// As with upkeep, a failed fire is logged and the next retries;
		// nothing was opened, and the pin stays where it is.
		if err := bumps.handle(ctx, event); err != nil {
			if ctx.Err() != nil {
				return scheduler.Consumption{}, err
			}
			upkeepLogger.Warn("scheduled agent base bump failed", "error", err)
			return scheduler.Consumption{Outcome: domain.OutcomeObserveFailed}, nil
		}
		return failures.consumption(domain.ScheduleAgentBaseBump, nil)
	}}
	// The installation-poll kind registers with the daemon too: a pending
	// intent recorded by the onboarding CLI keeps its durable observation
	// (and its expiry gets recorded) even when the operator never resumes.
	kinds[domain.ScheduleInstallationPoll] = InstallPollRegistration(wiring.authority, wiring.janitor)
	for kind, reg := range PublicationWatchRegistrations(st) {
		kinds[kind] = reg
	}
	return scheduler.New(st, cfg.Claude.OperatingMode, now, kinds)
}

// armTrustedConfigJobs converges the doctor and janitor schedules onto the
// current configuration. An unchanged schedule keeps its durable clock, so
// a restart preserves cadence (a missed fire coalesces with a recorded gap
// rather than resetting); a reconfigured interval re-arms under the next
// generation.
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
		// Upkeep's start pass runs beside startup rather than before it, and
		// its scheduled pass is the retry for a host fault, at the doctor's
		// cadence.
		{imageUpkeepScheduleID, domain.ScheduleImageUpkeep, cfg.DoctorInterval},
	}
	// The bump is armed only where its handler is registered. Whether a fire
	// opens a task is read at the fire (agentBaseBump.handle), so a setting
	// change takes effect without a restart.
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
		// The startup obligation already ran synchronously, so a fresh
		// schedule's first fire is one interval out; an existing schedule
		// keeps its own clock.
		if err := sched.Arm(ctx, schedule, now.Add(job.interval)); err != nil {
			return fmt.Errorf("arm %s: %w", job.id, err)
		}
	}
	return nil
}
