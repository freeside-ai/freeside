package scheduler_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/domain/domaintest"
	"github.com/freeside-ai/freeside/daemon/internal/scheduler"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

func ptr[T any](v T) *T { return &v }

func openStore(t *testing.T) *store.Store {
	t.Helper()
	return openStoreAt(t, filepath.Join(t.TempDir(), "store.db"))
}

func openStoreAt(t *testing.T, path string) *store.Store {
	t.Helper()
	return storetest.Open(t, path, store.Options{})
}

type clock struct{ now atomic.Value }

func newClock(start time.Time) *clock {
	c := &clock{}
	c.now.Store(start.UTC())
	return c
}
func (c *clock) Now() time.Time    { return c.now.Load().(time.Time) }
func (c *clock) Set(now time.Time) { c.now.Store(now.UTC()) }

var epoch = time.Date(2026, 2, 3, 4, 0, 0, 0, time.UTC)

func testResolvedPolicy(runID domain.RunID) domain.ResolvedPolicy {
	policy, err := domain.NewResolvedPolicy(runID, []domain.PolicyKey{{
		Key: "driver", Value: "claude",
		Provenance: domain.KeyProvenance{
			Source: domain.ProvenanceOverride, Digest: "sha256:scheduler-test-policy",
		},
	}})
	if err != nil {
		panic(err)
	}
	return policy
}

func openItem(t *testing.T, st *store.Store, id domain.ItemID, project domain.ProjectID) domain.AttentionItem {
	t.Helper()
	runID := domain.RunID("run-" + string(id))
	policy := testResolvedPolicy(runID)
	item, err := domain.NewAttentionItem(domain.AttentionItemInput{
		ID: id, ProjectID: project,
		Subject: domain.Subject{Type: domain.SubjectRun, ID: domain.SubjectID(runID), RunID: &runID},
		Type:    domain.AttentionSystemHealth, Priority: domain.PriorityNormal,
		Reason:            "scheduler test subject",
		RequestedDecision: []domain.Action{domain.ActionAcknowledge},
		ItemVersion:       1, InterruptionClass: domain.InterruptionExceptional,
		Posture: ptr(domain.HealthPostureBlocking),
		Status:  domain.StatusOpen,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Write(context.Background(), func(tx *store.WriteTx) error {
		ctx := context.Background()
		if err := tx.PutRun(ctx, domain.Run{
			ID: runID, ProjectID: project,
			SpecDigest: "sha256:scheduler-test-spec", PolicyDigest: policy.Digest,
		}); err != nil {
			return err
		}
		if err := tx.PutResolvedPolicy(ctx, policy); err != nil {
			return err
		}
		return tx.PutAttentionItem(ctx, item)
	}); err != nil {
		t.Fatal(err)
	}
	return item
}

func deadlineSchedule(item domain.AttentionItem, fireAt time.Time) domain.Schedule {
	policy := testResolvedPolicy(*item.Subject.RunID)
	s, err := domain.NewSchedule(domain.ScheduleInput{
		ID: domain.ScheduleID("schedule-pr_checks_deadline-" + string(item.ID)), ProjectID: item.ProjectID,
		Kind: domain.SchedulePRChecksDeadline,
		Subject: domain.ScheduleSubject{
			Type:   domain.ScheduleSubjectAttentionItem,
			ItemID: ptr(item.ID), ItemVersion: ptr(item.ItemVersion),
		},
		RunID: item.Subject.RunID, PolicyDigest: &policy.Digest,
		CreatedAt: epoch, FireAt: ptr(fireAt),
	})
	if err != nil {
		panic(err)
	}
	return s
}

func janitorSchedule(intervalSeconds int64) domain.Schedule {
	s, err := domain.NewSchedule(domain.ScheduleInput{
		ID: "schedule-janitor", ProjectID: "project-system",
		Kind:      domain.ScheduleJanitor,
		Subject:   domain.ScheduleSubject{Type: domain.ScheduleSubjectTrustedConfig},
		CreatedAt: epoch, IntervalSeconds: ptr(intervalSeconds),
	})
	if err != nil {
		panic(err)
	}
	return s
}

func newScheduler(
	t *testing.T, st *store.Store, c *clock, mode domain.OperatingMode,
	kinds map[domain.ScheduleKind]scheduler.Registration,
) *scheduler.Scheduler {
	t.Helper()
	s, err := scheduler.New(st, mode, c.Now, kinds)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func readSchedule(t *testing.T, st *store.Store, id domain.ScheduleID) domain.Schedule {
	t.Helper()
	var got domain.Schedule
	if err := st.Read(context.Background(), func(tx *store.ReadTx) error {
		var err error
		got, err = tx.GetSchedule(context.Background(), id)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return got
}

func readOccurrence(
	t *testing.T, st *store.Store, id domain.ScheduleID, generation int64, nominal time.Time,
) domain.ScheduleOccurrence {
	t.Helper()
	var got domain.ScheduleOccurrence
	if err := st.Read(context.Background(), func(tx *store.ReadTx) error {
		var err error
		got, err = tx.GetScheduleOccurrence(context.Background(), id, generation, nominal)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return got
}

func TestOneShotFiresAndTerminates(t *testing.T) {
	for _, mode := range domain.AllOperatingModes {
		t.Run(string(mode), func(t *testing.T) {
			ctx := context.Background()
			st := openStore(t)
			c := newClock(epoch)
			item := openItem(t, st, "item-1", "project-1")
			sched := deadlineSchedule(item, epoch.Add(30*time.Minute))

			var events []domain.ScheduleEvent
			s := newScheduler(t, st, c, mode, map[domain.ScheduleKind]scheduler.Registration{
				domain.SchedulePRChecksDeadline: {Handle: func(
					_ context.Context, ev domain.ScheduleEvent, sc domain.Schedule,
				) (scheduler.Consumption, error) {
					events = append(events, ev)
					fired, err := sc.Concluded(domain.ScheduleFired, domain.ResolutionDeadlineElapsed, ev.FiredAt)
					if err != nil {
						return scheduler.Consumption{}, err
					}
					return scheduler.Consumption{Outcome: domain.OutcomeHandled, Schedule: &fired}, nil
				}},
			})
			if err := s.Arm(ctx, sched, *sched.FireAt); err != nil {
				t.Fatal(err)
			}

			if err := s.RunOnce(ctx); err != nil {
				t.Fatal(err)
			}
			if len(events) != 0 {
				t.Fatalf("fired early: %+v", events)
			}

			c.Set(epoch.Add(31 * time.Minute))
			if err := s.RunOnce(ctx); err != nil {
				t.Fatal(err)
			}
			if len(events) != 1 {
				t.Fatalf("events = %+v", events)
			}
			ev := events[0]
			if ev.Generation != 1 || *ev.Subject.ItemVersion != item.ItemVersion ||
				!ev.NominalFireAt.Equal(*sched.FireAt) {
				t.Fatalf("event = %+v", ev)
			}
			got := readSchedule(t, st, sched.ID)
			if got.Status != domain.ScheduleFired || got.Resolution == nil ||
				got.Resolution.Reason != domain.ResolutionDeadlineElapsed {
				t.Fatalf("schedule = %+v", got)
			}
			occ := readOccurrence(t, st, sched.ID, 1, *sched.FireAt)
			if occ.Status != domain.OccurrenceConsumed || *occ.Outcome != domain.OutcomeHandled {
				t.Fatalf("occurrence = %+v", occ)
			}

			c.Set(epoch.Add(2 * time.Hour))
			if err := s.RunOnce(ctx); err != nil {
				t.Fatal(err)
			}
			if len(events) != 1 {
				t.Fatalf("terminal refire: %+v", events)
			}
		})
	}
}

func TestRecurringCoalescesMissedFires(t *testing.T) {
	ctx := context.Background()
	st := openStore(t)
	c := newClock(epoch)
	sched := janitorSchedule(30)

	var events []domain.ScheduleEvent
	s := newScheduler(t, st, c, domain.ModeAttendedDev, map[domain.ScheduleKind]scheduler.Registration{
		domain.ScheduleJanitor: {Handle: func(
			_ context.Context, ev domain.ScheduleEvent, _ domain.Schedule,
		) (scheduler.Consumption, error) {
			events = append(events, ev)
			return scheduler.Consumption{Outcome: domain.OutcomeHandled}, nil
		}},
	})
	if err := s.Arm(ctx, sched, epoch.Add(30*time.Second)); err != nil {
		t.Fatal(err)
	}

	c.Set(epoch.Add(330 * time.Second))
	if err := s.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 {
		t.Fatalf("events = %+v", events)
	}
	ev := events[0]
	wantNominal := epoch.Add(330 * time.Second)
	if !ev.NominalFireAt.Equal(wantNominal) {
		t.Fatalf("nominal = %s, want %s", ev.NominalFireAt, wantNominal)
	}
	if ev.Gap == nil || ev.Gap.MissedOccurrences != 10 ||
		!ev.Gap.EarliestMissedAt.Equal(epoch.Add(30*time.Second)) {
		t.Fatalf("gap = %+v", ev.Gap)
	}

	c.Set(wantNominal.Add(30 * time.Second))
	if err := s.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if len(events) != 2 || events[1].Gap != nil ||
		!events[1].NominalFireAt.Equal(wantNominal.Add(30*time.Second)) {
		t.Fatalf("second fire = %+v", events[len(events)-1])
	}
}

func TestPendingOccurrenceRedelivers(t *testing.T) {
	ctx := context.Background()
	st := openStore(t)
	c := newClock(epoch.Add(time.Hour))
	item := openItem(t, st, "item-1", "project-1")
	sched := deadlineSchedule(item, epoch.Add(30*time.Minute))

	handlerErr := errors.New("boom")
	fail := true
	var delivered []domain.ScheduleEvent
	handle := func(_ context.Context, ev domain.ScheduleEvent, sc domain.Schedule) (scheduler.Consumption, error) {
		if fail {
			return scheduler.Consumption{}, handlerErr
		}
		delivered = append(delivered, ev)
		fired, err := sc.Concluded(domain.ScheduleFired, domain.ResolutionDeadlineElapsed, ev.FiredAt)
		if err != nil {
			return scheduler.Consumption{}, err
		}
		return scheduler.Consumption{Outcome: domain.OutcomeHandled, Schedule: &fired}, nil
	}
	s := newScheduler(t, st, c, domain.ModeUnattended, map[domain.ScheduleKind]scheduler.Registration{
		domain.SchedulePRChecksDeadline: {Handle: handle},
	})
	if err := s.Arm(ctx, sched, *sched.FireAt); err != nil {
		t.Fatal(err)
	}

	if err := s.RunOnce(ctx); !errors.Is(err, handlerErr) {
		t.Fatalf("RunOnce = %v", err)
	}
	occ := readOccurrence(t, st, sched.ID, 1, *sched.FireAt)
	if occ.Status != domain.OccurrencePending {
		t.Fatalf("occurrence after failure = %+v", occ)
	}

	fail = false
	s2 := newScheduler(t, st, c, domain.ModeUnattended, map[domain.ScheduleKind]scheduler.Registration{
		domain.SchedulePRChecksDeadline: {Handle: handle},
	})
	if err := s2.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if len(delivered) != 1 || !delivered[0].NominalFireAt.Equal(*sched.FireAt) {
		t.Fatalf("delivered = %+v", delivered)
	}
	if got := readSchedule(t, st, sched.ID); got.Status != domain.ScheduleFired {
		t.Fatalf("schedule = %+v", got)
	}
}

func TestStaleEventReArms(t *testing.T) {
	ctx := context.Background()
	st := openStore(t)
	c := newClock(epoch.Add(31 * time.Minute))
	item := openItem(t, st, "item-1", "project-1")
	sched := deadlineSchedule(item, epoch.Add(30*time.Minute))

	moved := item
	moved.ItemVersion = 2
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		return tx.PutAttentionItem(ctx, moved)
	}); err != nil {
		t.Fatal(err)
	}

	var generations []int64
	s := newScheduler(t, st, c, domain.ModeUnattended, map[domain.ScheduleKind]scheduler.Registration{
		domain.SchedulePRChecksDeadline: {Handle: func(
			_ context.Context, ev domain.ScheduleEvent, sc domain.Schedule,
		) (scheduler.Consumption, error) {
			generations = append(generations, ev.Generation)
			var current domain.AttentionItem
			if err := st.Read(ctx, func(tx *store.ReadTx) error {
				var err error
				current, err = tx.GetAttentionItem(ctx, *ev.Subject.ItemID)
				return err
			}); err != nil {
				return scheduler.Consumption{}, err
			}
			if current.ItemVersion != *ev.Subject.ItemVersion {
				subject := sc.Subject
				subject.ItemVersion = ptr(current.ItemVersion)
				reArmed, err := sc.ReArmed(subject, ptr(ev.FiredAt.Add(30*time.Minute)), ev.FiredAt)
				if err != nil {
					return scheduler.Consumption{}, err
				}
				return scheduler.Consumption{Outcome: domain.OutcomeReArmed, Schedule: &reArmed}, nil
			}
			fired, err := sc.Concluded(domain.ScheduleFired, domain.ResolutionDeadlineElapsed, ev.FiredAt)
			if err != nil {
				return scheduler.Consumption{}, err
			}
			return scheduler.Consumption{Outcome: domain.OutcomeHandled, Schedule: &fired}, nil
		}},
	})
	if err := s.Arm(ctx, sched, *sched.FireAt); err != nil {
		t.Fatal(err)
	}
	if err := s.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	occ := readOccurrence(t, st, sched.ID, 1, *sched.FireAt)
	if occ.Status != domain.OccurrenceConsumed || *occ.Outcome != domain.OutcomeReArmed {
		t.Fatalf("stale occurrence = %+v", occ)
	}
	got := readSchedule(t, st, sched.ID)
	if got.Generation != 2 || got.Status != domain.ScheduleArmed || *got.Subject.ItemVersion != 2 {
		t.Fatalf("re-armed = %+v", got)
	}

	c.Set(got.FireAt.Add(time.Minute))
	if err := s.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if len(generations) != 2 || generations[1] != 2 {
		t.Fatalf("generations = %v", generations)
	}
	if got := readSchedule(t, st, sched.ID); got.Status != domain.ScheduleFired {
		t.Fatalf("final = %+v", got)
	}
}

func TestExpiryTerminatesBeforeEventConstruction(t *testing.T) {
	ctx := context.Background()
	st := openStore(t)
	c := newClock(epoch)
	poll, err := domain.NewSchedule(domain.ScheduleInput{
		ID: "schedule-installation_poll-4385298", ProjectID: "project-system",
		Kind: domain.ScheduleInstallationPoll,
		Subject: domain.ScheduleSubject{
			Type:           domain.ScheduleSubjectInstallationIntent,
			RegistrationID: ptr(int64(4385298)), ActiveEpoch: ptr(int64(1)),
			DurableIntentRevision: ptr(int64(2)),
		},
		CreatedAt: epoch, IntervalSeconds: ptr(int64(2)),
		ExpiresAt: ptr(epoch.Add(10 * time.Minute)),
	})
	if err != nil {
		t.Fatal(err)
	}
	fired := 0
	s := newScheduler(t, st, c, domain.ModeAttendedDev, map[domain.ScheduleKind]scheduler.Registration{
		domain.ScheduleInstallationPoll: {
			Handle: func(context.Context, domain.ScheduleEvent, domain.Schedule) (scheduler.Consumption, error) {
				fired++
				return scheduler.Consumption{Outcome: domain.OutcomeHandled}, nil
			},
			SubjectLive: func(context.Context, domain.Schedule) (bool, error) { return true, nil },
		},
	})
	if err := s.Arm(ctx, poll, epoch.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	c.Set(epoch.Add(11 * time.Minute))
	if err := s.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if fired != 0 {
		t.Fatalf("expired schedule fired %d times", fired)
	}
	got := readSchedule(t, st, poll.ID)
	if got.Status != domain.ScheduleExpired || got.Resolution.Reason != domain.ResolutionIntentExpired {
		t.Fatalf("schedule = %+v", got)
	}
}

func TestSubjectConclusionRecordsProof(t *testing.T) {
	ctx := context.Background()
	st := openStore(t)
	c := newClock(epoch.Add(time.Hour))
	item := openItem(t, st, "item-1", "project-1")
	sched := deadlineSchedule(item, epoch.Add(30*time.Minute))
	fired := 0
	s := newScheduler(t, st, c, domain.ModeUnattended, map[domain.ScheduleKind]scheduler.Registration{
		domain.SchedulePRChecksDeadline: {Handle: func(
			context.Context, domain.ScheduleEvent, domain.Schedule,
		) (scheduler.Consumption, error) {
			fired++
			return scheduler.Consumption{Outcome: domain.OutcomeHandled}, nil
		}},
	})
	if err := s.Arm(ctx, sched, *sched.FireAt); err != nil {
		t.Fatal(err)
	}

	resolved := item
	resolved.ItemVersion = 2
	resolved.Status = domain.StatusResolved
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		resolved = domaintest.MustConclude(resolved)
		return tx.PutAttentionItem(ctx, resolved)
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if fired != 0 {
		t.Fatalf("concluded subject fired %d times", fired)
	}
	got := readSchedule(t, st, sched.ID)
	if got.Status != domain.ScheduleResolved || got.Resolution.Reason != domain.ResolutionSubjectConcluded {
		t.Fatalf("schedule = %+v", got)
	}
}

func TestArmConvergence(t *testing.T) {
	ctx := context.Background()
	st := openStore(t)
	c := newClock(epoch)
	sched := janitorSchedule(30)
	s := newScheduler(t, st, c, domain.ModeAttendedDev, map[domain.ScheduleKind]scheduler.Registration{
		domain.ScheduleJanitor: {Handle: func(
			context.Context, domain.ScheduleEvent, domain.Schedule,
		) (scheduler.Consumption, error) {
			return scheduler.Consumption{Outcome: domain.OutcomeHandled}, nil
		}},
	})
	if err := s.Arm(ctx, sched, epoch.Add(30*time.Second)); err != nil {
		t.Fatal(err)
	}

	restarted := janitorSchedule(30)
	restarted.CreatedAt = epoch.Add(time.Hour)
	if err := s.Arm(ctx, restarted, epoch.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if got := readSchedule(t, st, sched.ID); got.Generation != 1 || !got.CreatedAt.Equal(epoch) {
		t.Fatalf("unchanged re-arm = %+v", got)
	}

	widened := janitorSchedule(60)
	widened.CreatedAt = epoch.Add(2 * time.Hour)
	if err := s.Arm(ctx, widened, epoch.Add(2*time.Hour+time.Minute)); err != nil {
		t.Fatal(err)
	}
	got := readSchedule(t, st, sched.ID)
	if got.Generation != 2 || *got.IntervalSeconds != 60 {
		t.Fatalf("reconfigured = %+v", got)
	}
}

func TestNewRequiresActivationCheckForInstallationPoll(t *testing.T) {
	_, err := scheduler.New(openStore(t), domain.ModeAttendedDev, newClock(epoch).Now,
		map[domain.ScheduleKind]scheduler.Registration{
			domain.ScheduleInstallationPoll: {Handle: func(
				context.Context, domain.ScheduleEvent, domain.Schedule,
			) (scheduler.Consumption, error) {
				return scheduler.Consumption{Outcome: domain.OutcomeHandled}, nil
			}},
		})
	if err == nil || !strings.Contains(err.Error(), "requires an activation-state check") {
		t.Fatalf("New = %v, want the activation-state refusal", err)
	}
}

func TestResolvedPolicyValidatedBeforeEventConstruction(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*testing.T, *store.Store, *sql.DB, domain.AttentionItem)
	}{
		{
			name: "item-run-mismatched",
			mutate: func(t *testing.T, _ *store.Store, db *sql.DB, item domain.AttentionItem) {
				t.Helper()
				item.Subject.ID = "run-other"
				body, err := json.Marshal(item)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := db.Exec(`UPDATE attention_items SET body = ? WHERE id = ?`, string(body), item.ID); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "cross-run",
			mutate: func(t *testing.T, st *store.Store, db *sql.DB, item domain.AttentionItem) {
				t.Helper()
				var policy domain.ResolvedPolicy
				if err := st.Read(context.Background(), func(tx *store.ReadTx) error {
					var err error
					policy, err = tx.GetResolvedPolicy(context.Background(), *item.Subject.RunID)
					return err
				}); err != nil {
					t.Fatal(err)
				}
				policy.RunID = "run-other"
				body, err := json.Marshal(policy)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := db.Exec(`UPDATE resolved_policies SET body = ? WHERE run_id = ?`, string(body), *item.Subject.RunID); err != nil {
					t.Fatal(err)
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			path := filepath.Join(t.TempDir(), "store.db")
			st := openStoreAt(t, path)
			item := openItem(t, st, "item-1", "project-1")
			sched := deadlineSchedule(item, epoch)
			db, err := sql.Open("sqlite", path)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Close() })
			tc.mutate(t, st, db, item)

			s := newScheduler(t, st, newClock(epoch), domain.ModeUnattended, map[domain.ScheduleKind]scheduler.Registration{
				domain.SchedulePRChecksDeadline: {Handle: func(context.Context, domain.ScheduleEvent, domain.Schedule) (scheduler.Consumption, error) {
					return scheduler.Consumption{Outcome: domain.OutcomeHandled}, nil
				}},
			})
			if err := s.Arm(ctx, sched, *sched.FireAt); err != nil {
				t.Fatal(err)
			}
			if err := s.RunOnce(ctx); err == nil {
				t.Fatal("RunOnce succeeded under invalid policy authority")
			}
		})
	}
}
