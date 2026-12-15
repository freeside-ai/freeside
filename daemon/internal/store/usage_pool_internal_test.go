package store

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

var slotAt = time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)

func slotIdentity(id domain.AuthIdentityID, pool string) domain.AuthIdentity {
	return domain.AuthIdentity{
		ID: id, Provider: "claude", AuthStoreMutationLease: true, UsagePool: pool,
		Interim: domain.InterimClientFacts{
			AuthStoreVolume: "volume-" + string(id), RefreshStrategy: domain.RefreshOnDemand,
		},
	}
}

func openSlotStore(t *testing.T) *Store {
	t.Helper()
	return openTemplateStoreAt(t, filepath.Join(t.TempDir(), "slots.db"), Options{})
}

func recordSlotIdentity(t *testing.T, st *Store, identity domain.AuthIdentity, at time.Time) {
	t.Helper()
	if err := st.Write(t.Context(), func(tx *WriteTx) error {
		return tx.RecordAuthIdentity(t.Context(), identity, at)
	}); err != nil {
		t.Fatalf("record %s: %v", identity.ID, err)
	}
}

func readPool(t *testing.T, st *Store, id domain.UsagePoolID) domain.UsagePool {
	t.Helper()
	var pool domain.UsagePool
	if err := st.Read(t.Context(), func(tx *ReadTx) error {
		var err error
		pool, err = tx.GetUsagePool(t.Context(), id)
		return err
	}); err != nil {
		t.Fatalf("read pool %s: %v", id, err)
	}
	return pool
}

func setPoolLimit(t *testing.T, st *Store, id domain.UsagePoolID, limit int, at time.Time) {
	t.Helper()
	pool := readPool(t, st, id)
	pool.MaxParallelExecutions = limit
	if err := st.Write(t.Context(), func(tx *WriteTx) error {
		return tx.RecordUsagePool(t.Context(), pool, at)
	}); err != nil {
		t.Fatalf("set pool %s limit: %v", id, err)
	}
}

func TestIdentityCharacterizationTakesTheLowerLimit(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		soloLimit, poolLimit, want int
	}{
		"both unlimited":                  {domain.UnlimitedLaunches, domain.UnlimitedLaunches, domain.UnlimitedLaunches},
		"finite destination":              {domain.UnlimitedLaunches, 2, 2},
		"finite source":                   {3, domain.UnlimitedLaunches, 3},
		"identity brings the lower limit": {soloLimit: 1, poolLimit: 4, want: 1},
		"pool keeps the lower limit":      {soloLimit: 4, poolLimit: 2, want: 2},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st := openSlotStore(t)
			recordSlotIdentity(t, st, slotIdentity("auth-member", "pool-shared"), slotAt)
			setPoolLimit(t, st, "pool-shared", tc.poolLimit, slotAt.Add(time.Minute))

			solo := slotIdentity("auth-solo", "")
			recordSlotIdentity(t, st, solo, slotAt)
			if got := readPool(t, st, solo.EffectiveUsagePool()).MaxParallelExecutions; got != domain.UnlimitedLaunches {
				t.Fatalf("new identity's pool = %d, want unlimited", got)
			}
			setPoolLimit(t, st, solo.EffectiveUsagePool(), tc.soloLimit, slotAt.Add(time.Minute))

			solo.UsagePool = "pool-shared"
			recordSlotIdentity(t, st, solo, slotAt.Add(time.Hour))
			if got := readPool(t, st, "pool-shared").MaxParallelExecutions; got != tc.want {
				t.Fatalf("pool limit = %d, want %d", got, tc.want)
			}
			wantAt := slotAt.Add(time.Minute)
			if tc.want != tc.poolLimit {
				wantAt = slotAt.Add(time.Hour)
			}
			var at string
			if err := st.db.QueryRowContext(t.Context(), "SELECT recorded_at FROM usage_pools WHERE id = 'pool-shared'").Scan(&at); err != nil || at != formatTime(wantAt) {
				t.Fatalf("shared pool revision = %q, want %q, error: %v", at, formatTime(wantAt), err)
			}
		})
	}
}

func TestIdentityCharacterizationTakesTheLowerCallLimit(t *testing.T) {
	t.Parallel()
	setCalls := func(t *testing.T, st *Store, id domain.UsagePoolID, calls int, at time.Time) {
		t.Helper()
		pool := readPool(t, st, id)
		pool.MaxCallsPerSite = calls
		if err := st.Write(t.Context(), func(tx *WriteTx) error {
			return tx.RecordUsagePool(t.Context(), pool, at)
		}); err != nil {
			t.Fatalf("set pool %s call limit: %v", id, err)
		}
	}
	for name, tc := range map[string]struct {
		soloCalls, poolCalls, want int
	}{
		"identity brings the lower call limit": {soloCalls: 1, poolCalls: 3, want: 1},
		"pool keeps the lower call limit":      {soloCalls: 4, poolCalls: 2, want: 2},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st := openSlotStore(t)
			recordSlotIdentity(t, st, slotIdentity("auth-member", "pool-shared"), slotAt)
			setCalls(t, st, "pool-shared", tc.poolCalls, slotAt.Add(time.Minute))

			solo := slotIdentity("auth-solo", "")
			recordSlotIdentity(t, st, solo, slotAt)
			if got := readPool(t, st, solo.EffectiveUsagePool()).MaxCallsPerSite; got != 1 {
				t.Fatalf("new identity's pool call limit = %d, want 1", got)
			}
			setCalls(t, st, solo.EffectiveUsagePool(), tc.soloCalls, slotAt.Add(time.Minute))

			solo.UsagePool = "pool-shared"
			recordSlotIdentity(t, st, solo, slotAt.Add(time.Hour))
			got := readPool(t, st, "pool-shared")
			if got.MaxCallsPerSite != tc.want || got.MaxParallelExecutions != domain.UnlimitedLaunches {
				t.Fatalf("pool = %#v, want %d calls per site and the launch limit unchanged", got, tc.want)
			}
		})
	}
}

func TestNewIdentityJoinsAPoolWithoutChangingIt(t *testing.T) {
	t.Parallel()
	st := openSlotStore(t)
	recordSlotIdentity(t, st, slotIdentity("auth-member", "pool-shared"), slotAt)
	setPoolLimit(t, st, "pool-shared", 3, slotAt.Add(time.Minute))
	later := slotIdentity("auth-later", "pool-shared")
	recordSlotIdentity(t, st, later, slotAt.Add(time.Hour))
	later.Enabled = true
	recordSlotIdentity(t, st, later, slotAt.Add(2*time.Hour))
	solo := slotIdentity("auth-solo", "")
	recordSlotIdentity(t, st, solo, slotAt)
	if err := st.Write(t.Context(), func(tx *WriteTx) error {
		_, err := tx.SetUsagePoolLimits(t.Context(), solo.EffectiveUsagePool(), new(3), new(4), slotAt.Add(time.Minute))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	solo.UsagePool = "new-pool"
	recordSlotIdentity(t, st, solo, slotAt.Add(time.Hour))
	if got := readPool(t, st, "new-pool"); got.MaxParallelExecutions != 3 || got.MaxCallsPerSite != 4 {
		t.Fatalf("inherited limits: %+v", got)
	}
	var at string
	if err := st.db.QueryRowContext(t.Context(), "SELECT recorded_at FROM usage_pools WHERE id = 'pool-shared'").Scan(&at); err != nil || at != formatTime(slotAt.Add(time.Minute)) {
		t.Fatalf("shared pool revision: %s, %v", at, err)
	}
	if got := readPool(t, st, "pool-shared").MaxParallelExecutions; got != 3 {
		t.Fatalf("pool limit = %d, want it unchanged", got)
	}
}

func TestIdentityCannotJoinAnotherProvidersPool(t *testing.T) {
	t.Parallel()
	st := openSlotStore(t)
	recordSlotIdentity(t, st, slotIdentity("auth-member", "pool-shared"), slotAt)
	other := slotIdentity("auth-other", "pool-shared")
	other.Provider = "openai"
	err := st.Write(t.Context(), func(tx *WriteTx) error {
		return tx.RecordAuthIdentity(t.Context(), other, slotAt)
	})
	if !errors.Is(err, domain.ErrImmutableTransition) {
		t.Fatalf("cross-provider join = %v, want %v", err, domain.ErrImmutableTransition)
	}
	if err := st.Read(t.Context(), func(tx *ReadTx) error {
		_, err := tx.GetAuthIdentity(t.Context(), other.ID)
		return err
	}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("refused identity read = %v, want it rolled back", err)
	}
}

func TestUsagePoolRevisionsOnlyMoveForward(t *testing.T) {
	t.Parallel()
	st := openSlotStore(t)
	identity := slotIdentity("auth-1", "pool-shared")
	recordSlotIdentity(t, st, identity, slotAt)
	setPoolLimit(t, st, "pool-shared", 2, slotAt.Add(time.Hour))
	pool := readPool(t, st, "pool-shared")

	stale, conflicting := pool, pool
	stale.MaxParallelExecutions = 8
	conflicting.MaxParallelExecutions = 8
	for name, write := range map[string]func(*WriteTx) error{
		"older revision":    func(tx *WriteTx) error { return tx.RecordUsagePool(t.Context(), stale, slotAt.Add(time.Minute)) },
		"same instant, new": func(tx *WriteTx) error { return tx.RecordUsagePool(t.Context(), conflicting, slotAt.Add(time.Hour)) },
	} {
		if err := st.Write(t.Context(), write); !errors.Is(err, ErrStaleWrite) {
			t.Errorf("%s = %v, want %v", name, err, ErrStaleWrite)
		}
	}
	if err := st.Write(t.Context(), func(tx *WriteTx) error {
		return tx.RecordUsagePool(t.Context(), pool, slotAt.Add(time.Hour))
	}); err != nil {
		t.Fatalf("idempotent replay: %v", err)
	}
	moved := pool
	moved.Provider = "openai"
	if err := st.Write(t.Context(), func(tx *WriteTx) error {
		return tx.RecordUsagePool(t.Context(), moved, slotAt.Add(2*time.Hour))
	}); !errors.Is(err, ErrImmutableConflict) {
		t.Fatalf("provider change = %v, want %v", err, ErrImmutableConflict)
	}
}

func TestUsagePoolCountRefusesDivergentIndexedIdentity(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, admission := seedAdmission(t, nil)
	if err := s.Write(ctx, func(tx *WriteTx) error {
		if err := tx.RecordAuthIdentity(ctx, slotIdentity("auth-2", ""), admission.AdmittedAt); err != nil {
			return err
		}
		if _, _, err := tx.EnqueueOutbox(ctx, string(admission.InvocationID),
			string(domain.AgentInvocationRequestedKind), []byte("{}")); err != nil {
			return err
		}
		return tx.MarkOutboxDispatched(ctx, string(admission.InvocationID))
	}); err != nil {
		t.Fatal(err)
	}
	count := func(pool domain.UsagePoolID) (int, error) {
		var got int
		err := s.Read(ctx, func(tx *ReadTx) error {
			var err error
			got, err = tx.ActiveUsagePoolSlotCount(ctx, pool)
			return err
		})
		return got, err
	}
	if got, err := count("identity:auth-1"); err != nil || got != 1 {
		t.Fatalf("count = %d, %v, want the dispatched admission", got, err)
	}
	if _, err := s.db.ExecContext(ctx,
		`UPDATE execution_admissions SET auth_identity_id = 'auth-2' WHERE invocation_id = ?`,
		admission.InvocationID); err != nil {
		t.Fatal(err)
	}
	for _, pool := range []domain.UsagePoolID{"identity:auth-1", "identity:auth-2"} {
		if _, err := count(pool); !errors.Is(err, ErrRowInconsistent) {
			t.Errorf("count on %s = %v, want %v", pool, err, ErrRowInconsistent)
		}
	}
	err := s.Read(ctx, func(tx *ReadTx) error {
		next := admission
		next.InvocationID = "inv-next"
		return tx.RequireUsagePoolCapacity(ctx, next)
	})
	if !errors.Is(err, ErrRowInconsistent) {
		t.Fatalf("gate = %v, want it to fail closed with %v", err, ErrRowInconsistent)
	}
}

func reviewSlotFixture(t *testing.T) (*Store, domain.ReviewAdmission) {
	t.Helper()
	ctx := t.Context()
	st := openSlotStore(t)
	_, runID := seedOriginTestTarget(t, ctx, st)
	recordSlotIdentity(t, st, slotIdentity("auth-1", ""), slotAt)
	admission := storedReviewAdmission(t, domain.RoleReviewer)
	admission.RunID = runID
	admission, err := domain.NewReviewAdmission(admission)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Write(ctx, func(tx *WriteTx) error {
		return tx.PutReviewAdmission(ctx, admission)
	}); err != nil {
		t.Fatal(err)
	}
	return st, admission
}

func reviewIntentBody(id domain.InvocationID, state string) []byte {
	return []byte(fmt.Sprintf(`{"run_id":%q,"state":%q}`, id, state))
}

func openReviewIntent(ctx context.Context, tx *WriteTx, id domain.InvocationID) error {
	return tx.BeginCodexReviewIntent(ctx, string(id), "preparing", reviewIntentBody(id, "preparing"))
}

func closeReviewIntent(ctx context.Context, tx *WriteTx, id domain.InvocationID) error {
	return tx.UpdateCodexReviewIntent(ctx, string(id), "preparing", "closed",
		reviewIntentBody(id, "preparing"), reviewIntentBody(id, "closed"))
}

func openAndCloseReviewIntent(ctx context.Context, tx *WriteTx, id domain.InvocationID) error {
	if err := openReviewIntent(ctx, tx, id); err != nil {
		return err
	}
	return closeReviewIntent(ctx, tx, id)
}

func collectReviewOutcome(ctx context.Context, tx *WriteTx, id domain.InvocationID) error {
	if err := tx.RecordCodexReviewRequest(ctx, string(id), []byte(`{}`)); err != nil {
		return err
	}
	return tx.RecordCodexReviewOutcome(ctx, string(id),
		[]byte(fmt.Sprintf(`{"invocation_id":%q,"status":"canceled"}`, id)))
}

func stopReviewSlotTask(ctx context.Context, tx *WriteTx) error {
	run, err := tx.GetRun(ctx, "run-origin-1")
	if err != nil {
		return err
	}
	state, err := tx.ServerState(ctx)
	if err != nil {
		return err
	}
	_, _, err = tx.StopTask(ctx, domain.StopTaskRequest{
		CommandID: "stop", DeviceID: "device", TaskID: run.TaskID, ProjectID: run.ProjectID,
		ExpectedSyncEpoch: state.SyncEpoch, ExpectedEntityVersion: state.Revision,
	}, slotAt)
	return err
}

func TestReviewSlotRelease(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		arrange func(context.Context, *WriteTx, domain.InvocationID) error
		want    int
	}{
		"admitted, nothing launched yet": {
			func(context.Context, *WriteTx, domain.InvocationID) error { return nil }, 1,
		},
		"released before a launch": {
			func(ctx context.Context, tx *WriteTx, id domain.InvocationID) error {
				return tx.ReleaseReviewSlot(ctx, id, slotAt)
			}, 0,
		},
		"open launch": {openReviewIntent, 1},
		"a release does not outrank the ward": {
			func(ctx context.Context, tx *WriteTx, id domain.InvocationID) error {
				if err := openReviewIntent(ctx, tx, id); err != nil {
					return err
				}
				return tx.ReleaseReviewSlot(ctx, id, slotAt)
			}, 1,
		},
		"cancelled, outcome written, containers not proved absent": {
			func(ctx context.Context, tx *WriteTx, id domain.InvocationID) error {
				if err := openReviewIntent(ctx, tx, id); err != nil {
					return err
				}
				return collectReviewOutcome(ctx, tx, id)
			}, 1,
		},
		"cancelled, ready proves the containers absent": {
			func(ctx context.Context, tx *WriteTx, id domain.InvocationID) error {
				if err := openReviewIntent(ctx, tx, id); err != nil {
					return err
				}
				if err := collectReviewOutcome(ctx, tx, id); err != nil {
					return err
				}
				return tx.MarkCodexReviewOutcomeReady(ctx, string(id))
			}, 0,
		},
		"closed intent, no outcome, retry pending": {openAndCloseReviewIntent, 1},
		"closed intent, no outcome, review failed": {
			func(ctx context.Context, tx *WriteTx, id domain.InvocationID) error {
				if err := openAndCloseReviewIntent(ctx, tx, id); err != nil {
					return err
				}
				return tx.PutReviewFailure(ctx, domain.ReviewFailure{
					InvocationID: id, RunID: "run-origin-1", Round: 1, BaseSHA: "base", HeadSHA: "head",
					Class: domain.ReviewFailureTransient, Reason: "retries spent", ObservedAt: slotAt,
				})
			}, 0,
		},
		"closed intent, no outcome, released": {
			func(ctx context.Context, tx *WriteTx, id domain.InvocationID) error {
				if err := openAndCloseReviewIntent(ctx, tx, id); err != nil {
					return err
				}
				return tx.ReleaseReviewSlot(ctx, id, slotAt)
			}, 0,
		},
		"closed intent, no outcome, task cancelled": {
			func(ctx context.Context, tx *WriteTx, id domain.InvocationID) error {
				if err := openAndCloseReviewIntent(ctx, tx, id); err != nil {
					return err
				}
				return stopReviewSlotTask(ctx, tx)
			}, 0,
		},
		"historic outcome left collected behind a closed intent": {
			func(ctx context.Context, tx *WriteTx, id domain.InvocationID) error {
				if err := openReviewIntent(ctx, tx, id); err != nil {
					return err
				}
				if err := collectReviewOutcome(ctx, tx, id); err != nil {
					return err
				}
				return closeReviewIntent(ctx, tx, id)
			}, 0,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			st, admission := reviewSlotFixture(t)
			if err := st.Write(ctx, func(tx *WriteTx) error {
				return tc.arrange(ctx, tx, admission.InvocationID)
			}); err != nil {
				t.Fatal(err)
			}
			if err := st.Read(ctx, func(tx *ReadTx) error {
				got, err := tx.ActiveUsagePoolSlotCount(ctx, "identity:auth-1")
				if err == nil && got != tc.want {
					t.Errorf("active = %d, want %d", got, tc.want)
				}
				return err
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestReviewSlotProofIsAuthenticated(t *testing.T) {
	t.Parallel()
	const finished = domain.InvocationID("finished-review")
	copyRow := func(table, key string) string {
		return fmt.Sprintf(`UPDATE %[1]s SET (state, body_digest, body) = (
			SELECT state, body_digest, body FROM %[1]s WHERE %[2]s = '%[3]s'
		) WHERE %[2]s = 'review-1'`, table, key, finished)
	}
	for name, tc := range map[string]struct {
		arrange func(context.Context, *WriteTx, domain.InvocationID) error
		rewrite string
	}{
		"intent state": {openReviewIntent, `UPDATE codex_review_intents SET state = 'closed'`},
		"outcome state": {
			func(ctx context.Context, tx *WriteTx, id domain.InvocationID) error {
				if err := openReviewIntent(ctx, tx, id); err != nil {
					return err
				}
				return collectReviewOutcome(ctx, tx, id)
			},
			`UPDATE codex_review_outcomes SET state = 'ready'`,
		},
		"intent copied from a finished review": {
			openReviewIntent, copyRow("codex_review_intents", "run_id"),
		},
		"outcome copied from a finished review": {
			func(ctx context.Context, tx *WriteTx, id domain.InvocationID) error {
				if err := openReviewIntent(ctx, tx, id); err != nil {
					return err
				}
				return collectReviewOutcome(ctx, tx, id)
			},
			copyRow("codex_review_outcomes", "invocation_id"),
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			st, admission := reviewSlotFixture(t)
			if err := st.Write(ctx, func(tx *WriteTx) error {
				if err := tc.arrange(ctx, tx, admission.InvocationID); err != nil {
					return err
				}
				if err := openAndCloseReviewIntent(ctx, tx, finished); err != nil {
					return err
				}
				if err := collectReviewOutcome(ctx, tx, finished); err != nil {
					return err
				}
				return tx.MarkCodexReviewOutcomeReady(ctx, string(finished))
			}); err != nil {
				t.Fatal(err)
			}
			if _, err := st.db.ExecContext(ctx, tc.rewrite); err != nil {
				t.Fatal(err)
			}
			if err := st.Read(ctx, func(tx *ReadTx) error {
				_, err := tx.ActiveUsagePoolSlotCount(ctx, "identity:auth-1")
				return err
			}); !errors.Is(err, ErrRowInconsistent) {
				t.Fatalf("count = %v, want %v", err, ErrRowInconsistent)
			}
		})
	}
}

func TestReviewGateExcludesItsOwnAdmission(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, admission := reviewSlotFixture(t)
	setPoolLimit(t, st, "identity:auth-1", 1, slotAt.Add(time.Millisecond))
	other := admission
	other.InvocationID = "review-2"
	if err := st.Read(ctx, func(tx *ReadTx) error {
		if err := tx.RequireReviewUsagePoolCapacity(ctx, admission); err != nil {
			t.Errorf("replay of the holder = %v", err)
		}
		err := tx.RequireReviewUsagePoolCapacity(ctx, other)
		var exhausted *domain.UsagePoolExhaustedError
		if !errors.As(err, &exhausted) || exhausted.Pool != "identity:auth-1" ||
			!errors.Is(err, domain.ErrUsagePoolExhausted) {
			t.Errorf("second review = %v, want the pool named", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	execution := domain.ExecutionAdmission{InvocationID: "execution", AuthIdentityID: &admission.AuthIdentityID}
	for step, tc := range []struct{ limit, active int }{
		{2, 1}, {domain.UnlimitedLaunches, 1}, {1, 2},
	} {
		limit := tc.limit
		if err := st.Write(ctx, func(tx *WriteTx) error {
			if tc.active == 2 {
				if err := tx.RequireReviewUsagePoolCapacity(ctx, other); err != nil {
					return err
				}
				if err := tx.PutReviewAdmission(ctx, other); err != nil {
					return err
				}
			}
			_, err := tx.SetUsagePoolLimits(ctx, "identity:auth-1", &limit, nil, slotAt.Add(time.Duration(step+1)*time.Second))
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if err := st.Read(ctx, func(tx *ReadTx) error {
			count, err := tx.ActiveUsagePoolSlotCount(ctx, "identity:auth-1")
			if err != nil || count != tc.active {
				t.Fatalf("held slots %d: %v", count, err)
			}
			err = tx.RequireUsagePoolCapacity(ctx, execution)
			if (limit != 1 && err != nil) || (limit == 1 && !errors.Is(err, domain.ErrUsagePoolExhausted)) {
				t.Fatalf("launch at limit %d: %v", limit, err)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.Write(ctx, func(tx *WriteTx) error {
		if err := tx.ReleaseReviewSlot(ctx, other.InvocationID, slotAt.Add(time.Minute)); err != nil {
			return err
		}
		if err := tx.RequireUsagePoolCapacity(ctx, execution); !errors.Is(err, domain.ErrUsagePoolExhausted) {
			t.Fatalf("execution at the lowered limit: %v", err)
		}
		if err := tx.ReleaseReviewSlot(ctx, admission.InvocationID, slotAt.Add(time.Minute)); err != nil {
			return err
		}
		return tx.RequireUsagePoolCapacity(ctx, execution)
	}); err != nil {
		t.Fatal(err)
	}
}

func TestRunHoldRoundTripsItsUsagePool(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s, admission := seedAdmission(t, nil)
	pool := domain.UsagePoolID("pool-shared")
	read := func() (domain.RunHoldObservation, error) {
		var hold domain.RunHoldObservation
		err := s.Read(ctx, func(tx *ReadTx) error {
			var err error
			hold, _, err = tx.GetRunHold(ctx, admission.RunID)
			return err
		})
		return hold, err
	}
	write := func(reason domain.RunHoldReason, usagePool *domain.UsagePoolID) {
		t.Helper()
		if err := s.Write(ctx, func(tx *WriteTx) error {
			return tx.RecordRunHold(ctx, domain.RunHoldObservation{
				RunID: admission.RunID, Reason: reason, UsagePool: usagePool,
				FirstObservedAt: slotAt, LastObservedAt: slotAt,
			})
		}); err != nil {
			t.Fatal(err)
		}
	}

	write(domain.HoldUsagePoolExhausted, &pool)
	hold, err := read()
	if err != nil || hold.UsagePool == nil || *hold.UsagePool != pool {
		t.Fatalf("pool hold = %#v, %v", hold, err)
	}
	write(domain.HoldIdentityParallelism, nil)
	hold, err = read()
	if err != nil || hold.Reason != domain.HoldIdentityParallelism || hold.UsagePool != nil {
		t.Fatalf("stored identity hold = %#v, %v, want it readable with no pool", hold, err)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE run_hold_observations SET usage_pool = 'pool-shared'`); err != nil {
		t.Fatal(err)
	}
	if _, err := read(); !errors.Is(err, domain.ErrHoldDetailMismatch) {
		t.Fatalf("pool beside another reason = %v, want %v", err, domain.ErrHoldDetailMismatch)
	}
}

func TestReviewSlotReleasesWhenTheRunsWorkflowCloses(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, admission := reviewSlotFixture(t)
	active := func() int {
		t.Helper()
		var got int
		if err := st.Read(ctx, func(tx *ReadTx) error {
			var err error
			got, err = tx.ActiveUsagePoolSlotCount(ctx, "identity:auth-1")
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return got
	}
	var taskID domain.TaskID
	if err := st.Write(ctx, func(tx *WriteTx) error {
		if err := openAndCloseReviewIntent(ctx, tx, admission.InvocationID); err != nil {
			return err
		}
		run, err := tx.GetRun(ctx, admission.RunID)
		if err != nil {
			return err
		}
		taskID = run.TaskID
		if err := tx.RecordTaskStart(ctx, admission.RunID, slotAt); err != nil {
			return err
		}
		_, err = tx.AbandonTask(ctx, taskID, slotAt)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if got := active(); got != 1 {
		t.Fatalf("abandoned, workflow open: active = %d, want 1", got)
	}
	if err := st.Write(ctx, func(tx *WriteTx) error {
		_, _, err := tx.CloseTaskWorkflow(ctx, taskID, 1, slotAt)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if got := active(); got != 0 {
		t.Fatalf("workflow closed: active = %d, want 0", got)
	}
}
