package main

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/daemoncompose"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/scheduler"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

// The §5.16 installation-poll kind: the durable form of the onboarding
// pending-install-or-expansion poll (§10). One derivation path serves both
// compositions — the onboarding CLI, which drives the scheduler to a
// resolution, and the daemon, which registers the kind so a still-pending
// intent keeps its durable observation and its expiry gets recorded even if
// the operator never resumes. The handler only observes and resolves; it
// never promotes: promotion extends trust, and firing never extends or
// preserves authority (§5.16), so it stays an operator-driven onboarding
// act (operations.PromoteInstallation).

// installPollInterval is the durable poll cadence. The pre-1B poll ticked
// every 100ms against in-memory janitor coverage; a durable occurrence per
// tick makes that cadence absurd, and GitHub's native install flow takes
// tens of seconds, so two seconds keeps resume latency imperceptible.
const installPollInterval = 2 * time.Second

func installPollScheduleID(registrationID int64) domain.ScheduleID {
	return domain.ScheduleID(fmt.Sprintf("schedule-installation_poll-%d", registrationID))
}

func newInstallPollScheduler(
	st *store.Store,
	authority publish.InstallationAuthoritySource,
	ready daemoncompose.PendingReadySource,
) (*scheduler.Scheduler, error) {
	return scheduler.New(st, domain.ModeAttendedDev,
		func() time.Time { return time.Now().UTC() },
		map[domain.ScheduleKind]scheduler.Registration{
			domain.ScheduleInstallationPoll: daemoncompose.InstallPollRegistration(authority, ready),
		})
}

func newInstallationPollSchedule(
	registrationID, activeEpoch, durableIntentRevision int64,
	expiresAt time.Time,
) (domain.Schedule, error) {
	interval := int64(installPollInterval / time.Second)
	expiry := expiresAt.UTC()
	schedule, err := domain.NewSchedule(domain.ScheduleInput{
		ID: installPollScheduleID(registrationID), ProjectID: daemoncompose.SchedulerSystemProjectID,
		Kind: domain.ScheduleInstallationPoll,
		Subject: domain.ScheduleSubject{
			Type:           domain.ScheduleSubjectInstallationIntent,
			RegistrationID: &registrationID, ActiveEpoch: &activeEpoch,
			DurableIntentRevision: &durableIntentRevision,
		},
		CreatedAt: time.Now().UTC(), IntervalSeconds: &interval, ExpiresAt: &expiry,
	})
	if err != nil {
		return domain.Schedule{}, fmt.Errorf("arm installation poll: %w", err)
	}
	return schedule, nil
}

// armInstallationPoll converges the durable poll schedule onto the current
// pending envelope: armed at intent recording, re-armed when the envelope's
// epoch or revision moved, expiring exactly when the envelope does.
func armInstallationPoll(
	ctx context.Context,
	sched *scheduler.Scheduler,
	registrationID, activeEpoch, durableIntentRevision int64,
	expiresAt time.Time,
) error {
	schedule, err := newInstallationPollSchedule(registrationID, activeEpoch, durableIntentRevision, expiresAt)
	if err != nil {
		return err
	}
	if err := sched.Arm(ctx, schedule, time.Now().UTC()); err != nil {
		return fmt.Errorf("arm installation poll: %w", err)
	}
	return nil
}

// errInstallationPollExpired is the durable poll's expiry, which is the
// intent's own. The caller names the intent and what the janitor listed,
// because a bare deadline told the operator nothing (#3437 F13).
var errInstallationPollExpired = errors.New("the installation poll expired with the intent")

// awaitInstallationPoll drives the scheduler until the durable poll
// concludes: resolved condition_satisfied means the selected grant matched
// and onboarding proceeds; expiry is the -install-wait bound, now carried
// by the envelope itself so it holds across sessions, and returns
// errInstallationPollExpired. While the poll is
// armed, each tick runs removed, whose error ends the wait: the janitor
// may remove the installation the intent waits for, and the poll alone
// would then wait out the intent.
func awaitInstallationPoll(
	ctx context.Context,
	st *store.Store,
	sched *scheduler.Scheduler,
	id domain.ScheduleID,
	removed func(context.Context) error,
) error {
	return awaitInstallationPollLoop(ctx, st, id, sched.RunOnce, removed)
}

// awaitInstallationPollLoop watches schedule id until it resolves, expires, or
// terminates. drive runs before each status read when non-nil (the stopped-daemon
// CLI passes its local scheduler's RunOnce; an executing daemon leaves it nil
// because its own scheduler loop drives the schedule). While the schedule stays
// armed, onArmed runs on each tick and any error it returns ends the wait.
func awaitInstallationPollLoop(
	ctx context.Context,
	st *store.Store,
	id domain.ScheduleID,
	drive func(context.Context) error,
	onArmed func(context.Context) error,
) error {
	ticker := time.NewTicker(installPollInterval / 2)
	defer ticker.Stop()
	for {
		if drive != nil {
			if err := drive(ctx); err != nil {
				return err
			}
		}
		var schedule domain.Schedule
		if err := st.Read(ctx, func(tx *store.ReadTx) error {
			var err error
			schedule, err = tx.GetSchedule(ctx, id)
			return err
		}); err != nil {
			return err
		}
		switch schedule.Status {
		case domain.ScheduleArmed:
			if err := onArmed(ctx); err != nil {
				return err
			}
		case domain.ScheduleResolved:
			if schedule.Resolution.Reason == domain.ResolutionConditionSatisfied {
				return nil
			}
			return fmt.Errorf("pending installation intent disappeared (%s)",
				schedule.Resolution.Reason)
		case domain.ScheduleExpired:
			return errInstallationPollExpired
		case domain.ScheduleFired:
			return fmt.Errorf("installation poll %s terminated %s", id, schedule.Status)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

// noPendingReady arms schedules in compositions that observe no janitor (the
// Begin path records the intent and exits before any poll runs).
type noPendingReady struct{}

func (noPendingReady) PendingReady(publish.PendingInstallationEnvelope) (int64, bool) {
	return 0, false
}
