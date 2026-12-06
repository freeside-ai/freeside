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

var errInstallationPollExpired = errors.New("the installation poll expired with the intent")

func awaitInstallationPoll(
	ctx context.Context,
	st *store.Store,
	sched *scheduler.Scheduler,
	id domain.ScheduleID,
	removed func(context.Context) error,
) error {
	return awaitInstallationPollLoop(ctx, st, id, sched.RunOnce, removed)
}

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

type noPendingReady struct{}

func (noPendingReady) PendingReady(publish.PendingInstallationEnvelope) (int64, bool) {
	return 0, false
}
