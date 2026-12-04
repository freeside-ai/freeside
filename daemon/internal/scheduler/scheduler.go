package scheduler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

var ErrStaleConsumption = errors.New("scheduler: consumption is stale; redeliver")

type Consumption struct {
	Outcome  domain.ScheduleOccurrenceOutcome
	Schedule *domain.Schedule
	Commit   func(context.Context, *store.WriteTx) error
}

type Handler func(ctx context.Context, ev domain.ScheduleEvent, s domain.Schedule) (Consumption, error)

type Registration struct {
	Handle      Handler
	SubjectLive func(ctx context.Context, s domain.Schedule) (bool, error)
}

type Scheduler struct {
	store *store.Store
	mode  domain.OperatingMode
	clock func() time.Time
	kinds map[domain.ScheduleKind]Registration

	logger *slog.Logger

	mu       sync.Mutex
	inFlight map[domain.ScheduleID]struct{}
	wg       sync.WaitGroup
	errs     chan error
}

func New(
	st *store.Store,
	mode domain.OperatingMode,
	clock func() time.Time,
	kinds map[domain.ScheduleKind]Registration,
) (*Scheduler, error) {
	if st == nil || clock == nil {
		return nil, errors.New("scheduler: nil store or clock")
	}
	if len(kinds) == 0 {
		return nil, errors.New("scheduler: no registered kinds")
	}
	registered := make(map[domain.ScheduleKind]Registration, len(kinds))
	for kind, reg := range kinds {
		if reg.Handle == nil {
			return nil, fmt.Errorf("scheduler: kind %s has no handler", kind)
		}
		if kind == domain.ScheduleInstallationPoll && reg.SubjectLive == nil {
			return nil, fmt.Errorf(
				"scheduler: kind %s requires an activation-state check", kind)
		}
		registered[kind] = reg
	}
	return &Scheduler{
		store: st, mode: mode, clock: clock, kinds: registered,
		logger:   slog.New(slog.DiscardHandler),
		inFlight: map[domain.ScheduleID]struct{}{},
		errs:     make(chan error, 1),
	}, nil
}

func (s *Scheduler) SetLogger(logger *slog.Logger) {
	if logger == nil {
		return
	}
	s.logger = logger.With("subsystem", "scheduler")
}

func (s *Scheduler) RegisteredKinds() []domain.ScheduleKind {
	kinds := make([]domain.ScheduleKind, 0, len(s.kinds))
	for kind := range s.kinds {
		kinds = append(kinds, kind)
	}
	slices.Sort(kinds)
	return kinds
}

func (s *Scheduler) Arm(ctx context.Context, desired domain.Schedule, firstFireAt time.Time) error {
	return s.store.Write(ctx, func(tx *store.WriteTx) error {
		return Converge(ctx, tx, desired, firstFireAt)
	})
}

func Converge(ctx context.Context, tx *store.WriteTx, desired domain.Schedule, firstFireAt time.Time) error {
	if err := desired.Validate(); err != nil {
		return fmt.Errorf("arm schedule: %w", err)
	}
	if desired.Status != domain.ScheduleArmed {
		return fmt.Errorf("arm schedule %s: status %s", desired.ID, desired.Status)
	}
	existing, err := tx.GetSchedule(ctx, desired.ID)
	switch {
	case errors.Is(err, store.ErrNotFound):
		if err := tx.PutSchedule(ctx, desired); err != nil {
			return err
		}
		return seedTimer(ctx, tx, desired, firstFireAt)
	case err != nil:
		return err
	}
	if existing.Status == domain.ScheduleArmed && sameShape(existing, desired) {
		if !existing.Kind.OneShot() {
			if _, _, ok, err := tx.GetScheduleTimer(ctx, existing.ID); err != nil {
				return err
			} else if !ok {
				return tx.SetScheduleTimer(ctx, existing.ID, existing.Generation, firstFireAt)
			}
		}
		return nil
	}
	reArmed, err := existing.ReArmed(desired.Subject, desired.FireAt, desired.CreatedAt)
	if err != nil {
		return err
	}
	reArmed.IntervalSeconds = desired.IntervalSeconds
	reArmed.ExpiresAt = desired.ExpiresAt
	if err := reArmed.Validate(); err != nil {
		return err
	}
	if err := tx.PutSchedule(ctx, reArmed); err != nil {
		return err
	}
	if err := settlePending(ctx, &tx.InternalTx, reArmed.ID,
		domain.OutcomeStaleGeneration, desired.CreatedAt); err != nil {
		return err
	}
	return seedTimer(ctx, tx, reArmed, firstFireAt)
}

func seedTimer(
	ctx context.Context, tx *store.WriteTx, schedule domain.Schedule, firstFireAt time.Time,
) error {
	if schedule.Kind.OneShot() {
		return tx.DeleteScheduleTimer(ctx, schedule.ID)
	}
	return tx.SetScheduleTimer(ctx, schedule.ID, schedule.Generation, firstFireAt)
}

func sameShape(a, b domain.Schedule) bool {
	normalize := func(s domain.Schedule) domain.Schedule {
		s.Generation = 1
		s.CreatedAt = time.Time{}
		s.Status = domain.ScheduleArmed
		s.Resolution = nil
		return s
	}
	aj, errA := json.Marshal(normalize(a))
	bj, errB := json.Marshal(normalize(b))
	if errA != nil || errB != nil {
		return false
	}
	return string(aj) == string(bj)
}

func (s *Scheduler) Run(ctx context.Context, interval time.Duration) error {
	if interval <= 0 {
		return fmt.Errorf("scheduler: interval %s must be positive", interval)
	}
	s.logger.Info("scheduler started", "interval", interval, "mode", string(s.mode))
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	defer s.wg.Wait()
	for {
		if err := s.pass(ctx); err != nil {
			if ctx.Err() != nil {
				s.logger.Info("scheduler stopped during shutdown")
				return nil
			}
			s.logger.Error("scheduling pass failed", "error", err)
			return err
		}
		s.logger.Debug("scheduling pass complete")
		select {
		case <-ctx.Done():
			s.logger.Info("scheduler stopped")
			return nil
		case err := <-s.errs:
			if ctx.Err() != nil {
				s.logger.Info("scheduler stopped during shutdown")
				return nil
			}
			s.logger.Error("scheduled handler failed", "error", err)
			return err
		case <-ticker.C:
		}
	}
}

func (s *Scheduler) pass(ctx context.Context) error {
	now := s.clock().UTC()
	type pendingState struct {
		occurrence domain.ScheduleOccurrence
		schedule   domain.Schedule
		found      bool
	}
	var (
		pending []pendingState
		due     []store.DueSchedule
	)
	if err := s.store.Read(ctx, func(tx *store.ReadTx) error {
		occs, err := tx.ListPendingScheduleOccurrences(ctx)
		if err != nil {
			return err
		}
		for _, occ := range occs {
			state := pendingState{occurrence: occ}
			schedule, err := tx.GetSchedule(ctx, occ.ScheduleID)
			switch {
			case errors.Is(err, store.ErrNotFound):
			case err != nil:
				return err
			default:
				state.schedule = schedule
				state.found = true
			}
			pending = append(pending, state)
		}
		due, err = tx.ListDueSchedules(ctx, now)
		return err
	}); err != nil {
		return fmt.Errorf("scheduler pass: %w", err)
	}

	handled := map[domain.ScheduleID]bool{}
	for _, p := range pending {
		handled[p.occurrence.ScheduleID] = true
		if s.isInFlight(p.occurrence.ScheduleID) {
			continue
		}
		if !p.found {
			if err := s.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
				_, err := tx.ConsumeScheduleOccurrence(ctx,
					p.occurrence.ScheduleID, p.occurrence.Generation,
					p.occurrence.NominalFireAt, domain.OutcomeConditionNoLongerApplies, now)
				return err
			}); err != nil {
				return fmt.Errorf("scheduler pass: %w", err)
			}
			continue
		}
		if _, ok := s.kinds[p.schedule.Kind]; !ok {
			continue
		}
		if p.schedule.Generation != p.occurrence.Generation || p.schedule.Status != domain.ScheduleArmed {
			if err := s.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
				_, err := tx.ConsumeScheduleOccurrence(ctx,
					p.occurrence.ScheduleID, p.occurrence.Generation,
					p.occurrence.NominalFireAt, domain.OutcomeStaleGeneration, now)
				return err
			}); err != nil {
				return fmt.Errorf("scheduler pass: %w", err)
			}
			continue
		}
		if err := s.fire(ctx, p.schedule, &p.occurrence, now); err != nil {
			return fmt.Errorf("scheduler pass: %w", err)
		}
	}

	for _, d := range due {
		if handled[d.Schedule.ID] || s.isInFlight(d.Schedule.ID) {
			continue
		}
		if _, ok := s.kinds[d.Schedule.Kind]; !ok {
			continue
		}
		if err := s.fire(ctx, d.Schedule, nil, now); err != nil {
			return fmt.Errorf("scheduler pass: %w", err)
		}
	}
	return nil
}

func (s *Scheduler) RunOnce(ctx context.Context) error {
	if err := s.pass(ctx); err != nil {
		return err
	}
	s.wg.Wait()
	select {
	case err := <-s.errs:
		return err
	default:
		return nil
	}
}

func (s *Scheduler) fire(
	ctx context.Context,
	schedule domain.Schedule,
	redelivered *domain.ScheduleOccurrence,
	now time.Time,
) error {
	reg := s.kinds[schedule.Kind]

	if !schedule.Kind.EligibleIn(s.mode) {
		return nil
	}

	if err := s.validateFireAuthority(ctx, schedule); err != nil {
		return err
	}

	if schedule.ExpiresAt != nil && !now.Before(*schedule.ExpiresAt) {
		expired, err := schedule.Concluded(domain.ScheduleExpired, domain.ResolutionIntentExpired, now)
		if err != nil {
			return err
		}
		return s.conclude(ctx, expired, now)
	}

	live, err := s.subjectLive(ctx, reg, schedule)
	if err != nil {
		return err
	}
	if !live {
		resolved, err := schedule.Concluded(domain.ScheduleResolved, domain.ResolutionSubjectConcluded, now)
		if err != nil {
			return err
		}
		return s.conclude(ctx, resolved, now)
	}

	occ, deliverable, err := s.convergeOccurrence(ctx, schedule, redelivered, now)
	if err != nil || !deliverable {
		return err
	}

	ev, err := domain.NewScheduleEvent(schedule, occ, now)
	if err != nil {
		return err
	}
	s.markInFlight(schedule.ID)
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer s.clearInFlight(schedule.ID)
		consumption, err := reg.Handle(ctx, ev, schedule)
		if err != nil {
			s.report(fmt.Errorf("schedule %s handler: %w", schedule.ID, err))
			return
		}
		if err := s.consume(ctx, schedule, occ, consumption); err != nil {
			s.report(fmt.Errorf("schedule %s consumption: %w", schedule.ID, err))
		}
	}()
	return nil
}

func (s *Scheduler) validateFireAuthority(ctx context.Context, schedule domain.Schedule) error {
	switch schedule.Kind {
	case domain.SchedulePRChecksDeadline,
		domain.ScheduleReviewWaitThreshold:
		return s.validateResolvedPolicy(ctx, schedule)
	case domain.ScheduleInstallationPoll:
		return nil
	case domain.ScheduleDoctor, domain.ScheduleJanitor, domain.ScheduleImageUpkeep, domain.ScheduleAgentBaseBump:
		return nil
	}
	return fmt.Errorf("schedule %s: kind %q has no authority class", schedule.ID, schedule.Kind)
}

func (s *Scheduler) validateResolvedPolicy(ctx context.Context, schedule domain.Schedule) error {
	return s.store.Read(ctx, func(tx *store.ReadTx) error {
		item, err := tx.GetAttentionItem(ctx, *schedule.Subject.ItemID)
		if err != nil {
			return fmt.Errorf("schedule %s resolved-policy item: %w", schedule.ID, err)
		}
		if item.ProjectID != schedule.ProjectID {
			return fmt.Errorf("schedule %s project %s binds item %s of project %s",
				schedule.ID, schedule.ProjectID, item.ID, item.ProjectID)
		}
		if item.Subject.Type != domain.SubjectRun || item.Subject.RunID == nil ||
			item.Subject.ID != domain.SubjectID(*item.Subject.RunID) {
			return fmt.Errorf("schedule %s item %s does not identify one exact run",
				schedule.ID, item.ID)
		}
		if *item.Subject.RunID != *schedule.RunID {
			return fmt.Errorf("schedule %s run %s binds item %s retargeted to run %s",
				schedule.ID, *schedule.RunID, item.ID, *item.Subject.RunID)
		}
		run, err := tx.GetRun(ctx, *item.Subject.RunID)
		if err != nil {
			return fmt.Errorf("schedule %s resolved-policy run %s: %w",
				schedule.ID, *item.Subject.RunID, err)
		}
		if run.ProjectID != schedule.ProjectID {
			return fmt.Errorf("schedule %s project %s binds run %s of project %s",
				schedule.ID, schedule.ProjectID, run.ID, run.ProjectID)
		}
		policy, err := tx.GetResolvedPolicy(ctx, run.ID)
		if err != nil {
			return fmt.Errorf("schedule %s resolved policy for run %s: %w",
				schedule.ID, run.ID, err)
		}
		if policy.RunID != run.ID || policy.Digest != run.PolicyDigest ||
			run.PolicyDigest != *schedule.PolicyDigest {
			return fmt.Errorf(
				"schedule %s run %s policy binding mismatch: run digest %q, policy run %s digest %q",
				schedule.ID, run.ID, run.PolicyDigest, policy.RunID, policy.Digest)
		}
		return nil
	})
}

func (s *Scheduler) convergeOccurrence(
	ctx context.Context,
	schedule domain.Schedule,
	redelivered *domain.ScheduleOccurrence,
	now time.Time,
) (domain.ScheduleOccurrence, bool, error) {
	nominal, gap, next, live, err := s.latestNominal(ctx, schedule, redelivered, now)
	if err != nil || !live {
		return domain.ScheduleOccurrence{}, false, err
	}
	if redelivered != nil && redelivered.NominalFireAt.Equal(nominal) {
		return *redelivered, true, nil
	}
	occ := domain.ScheduleOccurrence{
		ScheduleID: schedule.ID, Generation: schedule.Generation,
		NominalFireAt: nominal, Status: domain.OccurrencePending,
		Gap: gap, CreatedAt: now,
	}
	deliverable := true
	if err := s.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		if next != nil {
			timerGeneration, timerNext, ok, err := tx.GetScheduleTimer(ctx, schedule.ID)
			if err != nil {
				return err
			}
			if !ok || timerGeneration != schedule.Generation || timerNext.After(now) {
				deliverable = false
				return nil
			}
		}
		if redelivered != nil {
			if _, err := tx.ConsumeScheduleOccurrence(ctx,
				redelivered.ScheduleID, redelivered.Generation,
				redelivered.NominalFireAt, domain.OutcomeCoalesced, now); err != nil {
				return err
			}
		}
		created, err := tx.CreatePendingScheduleOccurrence(ctx, occ)
		if err != nil {
			return err
		}
		if !created {
			existing, err := tx.GetScheduleOccurrence(ctx, occ.ScheduleID, occ.Generation, occ.NominalFireAt)
			if err != nil {
				return err
			}
			if existing.Status != domain.OccurrencePending {
				deliverable = false
				return nil
			}
			occ = existing
		}
		if next != nil {
			return tx.SetScheduleTimer(ctx, schedule.ID, schedule.Generation, *next)
		}
		return nil
	}); err != nil {
		return domain.ScheduleOccurrence{}, false, err
	}
	return occ, deliverable, nil
}

func (s *Scheduler) latestNominal(
	ctx context.Context,
	schedule domain.Schedule,
	redelivered *domain.ScheduleOccurrence,
	now time.Time,
) (nominal time.Time, gap *domain.ScheduleFireGap, next *time.Time, live bool, err error) {
	if schedule.Kind.OneShot() {
		return *schedule.FireAt, cloneGap(redelivered), nil, true, nil
	}
	interval := time.Duration(*schedule.IntervalSeconds) * time.Second
	var base time.Time
	if redelivered != nil {
		base = redelivered.NominalFireAt
	} else {
		timerGeneration, timerNext, ok, err := s.readTimer(ctx, schedule.ID)
		if err != nil {
			return time.Time{}, nil, nil, false, err
		}
		if !ok {
			return time.Time{}, nil, nil, false, fmt.Errorf(
				"schedule %s: recurring schedule has no timer", schedule.ID)
		}
		if timerGeneration != schedule.Generation || timerNext.After(now) {
			return time.Time{}, nil, nil, false, nil
		}
		base = timerNext
	}
	missed := int64(0)
	if now.Sub(base) >= interval {
		missed = int64(now.Sub(base) / interval)
	}
	nominal = base.Add(time.Duration(missed) * interval)
	gap = cloneGap(redelivered)
	if missed > 0 {
		earliest := base
		if gap != nil {
			earliest = gap.EarliestMissedAt
			missed += gap.MissedOccurrences
		}
		gap = &domain.ScheduleFireGap{MissedOccurrences: missed, EarliestMissedAt: earliest}
	}
	advanced := nominal.Add(interval)
	return nominal, gap, &advanced, true, nil
}

func cloneGap(occ *domain.ScheduleOccurrence) *domain.ScheduleFireGap {
	if occ == nil || occ.Gap == nil {
		return nil
	}
	gap := *occ.Gap
	return &gap
}

func (s *Scheduler) readTimer(
	ctx context.Context, id domain.ScheduleID,
) (generation int64, next time.Time, ok bool, err error) {
	err = s.store.Read(ctx, func(tx *store.ReadTx) error {
		var readErr error
		generation, next, ok, readErr = tx.GetScheduleTimer(ctx, id)
		return readErr
	})
	return generation, next, ok, err
}

func (s *Scheduler) consume(
	ctx context.Context,
	schedule domain.Schedule,
	occ domain.ScheduleOccurrence,
	c Consumption,
) error {
	if schedule.Kind.OneShot() {
		if c.Schedule == nil || (!c.Schedule.Status.Terminal() && c.Schedule.Generation == schedule.Generation) {
			return errors.New("one-shot consumption must conclude or re-arm its schedule")
		}
	}
	now := s.clock().UTC()
	apply := func(tx *store.WriteTx) error {
		current, err := tx.GetSchedule(ctx, schedule.ID)
		if errors.Is(err, store.ErrNotFound) {
			_, err := tx.ConsumeScheduleOccurrence(ctx,
				occ.ScheduleID, occ.Generation, occ.NominalFireAt,
				domain.OutcomeConditionNoLongerApplies, now)
			return err
		}
		if err != nil {
			return err
		}
		if current.Generation != schedule.Generation || current.Status != domain.ScheduleArmed {
			_, err := tx.ConsumeScheduleOccurrence(ctx,
				occ.ScheduleID, occ.Generation, occ.NominalFireAt,
				domain.OutcomeStaleGeneration, now)
			return err
		}
		consumed, err := tx.ConsumeScheduleOccurrence(ctx,
			occ.ScheduleID, occ.Generation, occ.NominalFireAt, c.Outcome, now)
		if err != nil {
			return err
		}
		if !consumed {
			return nil
		}
		if c.Schedule != nil {
			if err := tx.PutSchedule(ctx, *c.Schedule); err != nil {
				return err
			}
			switch {
			case c.Schedule.Status.Terminal():
				if err := tx.DeleteScheduleTimer(ctx, c.Schedule.ID); err != nil {
					return err
				}
				if err := settlePending(ctx, &tx.InternalTx, c.Schedule.ID,
					domain.OutcomeConditionNoLongerApplies, now); err != nil {
					return err
				}
			case c.Schedule.Generation != schedule.Generation:
				if err := settlePending(ctx, &tx.InternalTx, c.Schedule.ID,
					domain.OutcomeStaleGeneration, now); err != nil {
					return err
				}
				if !c.Schedule.Kind.OneShot() {
					interval := time.Duration(*c.Schedule.IntervalSeconds) * time.Second
					if err := tx.SetScheduleTimer(ctx, c.Schedule.ID,
						c.Schedule.Generation, c.Schedule.CreatedAt.Add(interval)); err != nil {
						return err
					}
				}
			}
		}
		if c.Commit != nil {
			return c.Commit(ctx, tx)
		}
		return nil
	}
	if c.Schedule == nil && c.Commit == nil {
		return s.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
			_, err := tx.ConsumeScheduleOccurrence(ctx,
				occ.ScheduleID, occ.Generation, occ.NominalFireAt, c.Outcome, now)
			return err
		})
	}
	if err := s.store.Write(ctx, apply); err != nil {
		if errors.Is(err, ErrStaleConsumption) {
			return nil
		}
		return err
	}
	return nil
}

func (s *Scheduler) conclude(ctx context.Context, concluded domain.Schedule, now time.Time) error {
	return s.store.Write(ctx, func(tx *store.WriteTx) error {
		current, err := tx.GetSchedule(ctx, concluded.ID)
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		if current.Generation != concluded.Generation || current.Status != domain.ScheduleArmed {
			return nil
		}
		if err := tx.PutSchedule(ctx, concluded); err != nil {
			return err
		}
		if err := tx.DeleteScheduleTimer(ctx, concluded.ID); err != nil {
			return err
		}
		return settlePending(ctx, &tx.InternalTx, concluded.ID,
			domain.OutcomeConditionNoLongerApplies, now)
	})
}

func settlePending(
	ctx context.Context, tx *store.InternalTx, id domain.ScheduleID,
	outcome domain.ScheduleOccurrenceOutcome, now time.Time,
) error {
	pending, err := tx.ListPendingScheduleOccurrences(ctx)
	if err != nil {
		return err
	}
	for _, occ := range pending {
		if occ.ScheduleID != id {
			continue
		}
		if _, err := tx.ConsumeScheduleOccurrence(ctx,
			occ.ScheduleID, occ.Generation, occ.NominalFireAt, outcome, now.UTC()); err != nil {
			return err
		}
	}
	return nil
}

func (s *Scheduler) subjectLive(
	ctx context.Context, reg Registration, schedule domain.Schedule,
) (bool, error) {
	if reg.SubjectLive != nil {
		return reg.SubjectLive(ctx, schedule)
	}
	switch schedule.Subject.Type {
	case domain.ScheduleSubjectTrustedConfig:
		return true, nil
	case domain.ScheduleSubjectAttentionItem:
		var item domain.AttentionItem
		err := s.store.Read(ctx, func(tx *store.ReadTx) error {
			var readErr error
			item, readErr = tx.GetAttentionItem(ctx, *schedule.Subject.ItemID)
			return readErr
		})
		if errors.Is(err, store.ErrNotFound) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if item.ProjectID != schedule.ProjectID {
			return false, fmt.Errorf("schedule %s project %s binds item %s of project %s",
				schedule.ID, schedule.ProjectID, item.ID, item.ProjectID)
		}
		return item.Status == domain.StatusOpen, nil
	case domain.ScheduleSubjectInstallationIntent:
		return false, fmt.Errorf(
			"schedule %s: installation_intent subject requires a registered activation check",
			schedule.ID)
	}
	return false, fmt.Errorf("schedule %s: subject type %q", schedule.ID, schedule.Subject.Type)
}

func (s *Scheduler) isInFlight(id domain.ScheduleID) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.inFlight[id]
	return ok
}

func (s *Scheduler) markInFlight(id domain.ScheduleID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.inFlight[id] = struct{}{}
}

func (s *Scheduler) clearInFlight(id domain.ScheduleID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.inFlight, id)
}

func (s *Scheduler) report(err error) {
	select {
	case s.errs <- err:
	default:
	}
}
