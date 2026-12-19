package store

import (
	"context"
	"database/sql"
	"errors"
	"maps"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/migrations"
)

const signInStudio = domain.ExecutionHostID("studio")

func rewindCordonAdoptions(t *testing.T, ctx context.Context, db *sql.DB) {
	t.Helper()
	execAll(t, ctx, db,
		`DROP TABLE daemon_starts`,
		`DELETE FROM schema_migrations WHERE name = '0178_daemon_starts.sql'`,
		`DROP TABLE cordon_adoptions`,
		`DELETE FROM schema_migrations WHERE name = '0177_cordon_adoptions.sql'`)
}

func rewindHostBoundSignIns(t *testing.T, ctx context.Context, db *sql.DB) {
	t.Helper()
	rewindCordonAdoptions(t, ctx, db)
	execAll(t, ctx, db,
		`DROP TABLE cli_held_sign_in_lapses`,
		`DROP TABLE cli_held_home_holds`,
		`DROP TABLE cli_held_home_leases`,
		`UPDATE client_enrollment_generations SET body = json_remove(body, '$.execution_host_id')`,
		`ALTER TABLE client_enrollment_generations DROP COLUMN execution_host_id`,
		`DELETE FROM schema_migrations WHERE name = '0176_host_bound_sign_ins.sql'`)
}

func twoHostSignIns(t *testing.T) *Store {
	t.Helper()
	s := approvedAntigravityStore(t, domain.AllAntigravityCallKinds...)
	addCapHost(t, s, signInStudio)
	signInAntigravityOn(t, s, signInStudio, 2)
	if err := recordApproval(s, 2, domain.AllAntigravityCallKinds...); err != nil {
		t.Fatalf("record approval: %v", err)
	}
	return s
}

func requireCall(
	t *testing.T, s *Store, host domain.ExecutionHostID, generation int, kind domain.AntigravityCallKind,
) error {
	t.Helper()
	return s.Read(t.Context(), func(tx *ReadTx) error {
		return tx.RequireAntigravityCallApproved(t.Context(), "enroll-1", host, generation, kind)
	})
}

func requireSignIn(t *testing.T, s *Store, host domain.ExecutionHostID, generation int) error {
	t.Helper()
	return s.Read(t.Context(), func(tx *ReadTx) error {
		return tx.RequireAntigravitySignIn(t.Context(), "enroll-1", host, generation)
	})
}

func inSignInTx(t *testing.T, s *Store, change func(context.Context, *InternalTx) error) {
	t.Helper()
	if err := s.WriteInternal(t.Context(), func(tx *InternalTx) error { return change(t.Context(), tx) }); err != nil {
		t.Fatal(err)
	}
}

func TestAntigravitySignInGateClosesOnlyTheHostThatLostItsSignIn(t *testing.T) {
	t.Parallel()
	later := approvalClock.Add(10 * time.Hour)
	for name, tc := range map[string]struct {
		change func(t *testing.T, s *Store)
		want   error
	}{
		"its sign-in lapsed": {
			change: func(t *testing.T, s *Store) {
				inSignInTx(t, s, func(ctx context.Context, tx *InternalTx) error {
					return tx.RecordSignInLapse(ctx,
						domain.SignInLapse{EnrollmentID: "enroll-1", Generation: 1, ObservedAt: later})
				})
			},
			want: domain.ErrNoAntigravitySignIn,
		},
		"its credential is marked": {
			change: func(t *testing.T, s *Store) {
				inSignInTx(t, s, func(ctx context.Context, tx *InternalTx) error {
					_, err := tx.RecordGenerationIntegrityMark(ctx, domain.GenerationIntegrityMark{
						EnrollmentID: "enroll-1", Ordinal: 1,
						Finding: domain.CredentialIntegrityCorruption, ObservedAt: later,
					})
					return err
				})
			},
			want: domain.ErrGenerationIntegrityMarked,
		},
		"its approval is withdrawn": {
			change: func(t *testing.T, s *Store) {
				inSignInTx(t, s, func(ctx context.Context, tx *InternalTx) error {
					ended, err := tx.EndHostAntigravityCallApproval(ctx, "enroll-1", domain.DaemonHostID, later)
					if err == nil && !ended {
						return errors.New("no live approval ended")
					}
					return err
				})
			},
			want: domain.ErrAntigravityCallNotApproved,
		},
		"a sign-in began there": {
			change: func(t *testing.T, s *Store) {
				inSignInTx(t, s, func(ctx context.Context, tx *InternalTx) error {
					_, err := tx.AcquireCLIHeldHomeLease(ctx, "enroll-1", domain.DaemonHostID, "codex-store",
						"re-sign-in", later, later.Add(time.Hour))
					return err
				})
			},
			want: domain.ErrAntigravityCallNotApproved,
		},
		"it signed in again": {
			change: func(t *testing.T, s *Store) {
				signInAntigravityOn(t, s, domain.DaemonHostID, 3)
				if err := recordApproval(s, 3, domain.AllAntigravityCallKinds...); err != nil {
					t.Fatal(err)
				}
			},
			want: domain.ErrNoAntigravitySignIn,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := twoHostSignIns(t)
			for host, generation := range map[domain.ExecutionHostID]int{domain.DaemonHostID: 1, signInStudio: 2} {
				if err := errors.Join(requireCall(t, s, host, generation, domain.AntigravityCallReview),
					requireSignIn(t, s, host, generation)); err != nil {
					t.Fatalf("%s before the change = %v", host, err)
				}
			}
			tc.change(t, s)
			for _, err := range []error{
				requireCall(t, s, domain.DaemonHostID, 1, domain.AntigravityCallReview),
				requireSignIn(t, s, domain.DaemonHostID, 1),
			} {
				if !errors.Is(err, tc.want) || !errors.Is(err, domain.ErrNoAntigravitySignIn) {
					t.Errorf("generation 1 on the daemon host = %v, want %v and ErrNoAntigravitySignIn", err, tc.want)
				}
			}
			if err := errors.Join(requireCall(t, s, signInStudio, 2, domain.AntigravityCallReview),
				requireSignIn(t, s, signInStudio, 2)); err != nil {
				t.Errorf("the other host's sign-in = %v, want it valid", err)
			}
		})
	}
}

func antigravityLaunches(t *testing.T, names ...string) *Store {
	t.Helper()
	s := cordonedCapStore(t, names...)
	recordCLIHeldFixtures(t, s)
	addCapHost(t, s, signInStudio)
	return s
}

func antigravityOffers(
	t *testing.T, name string, signedIn map[domain.ExecutionHostID]int,
) AdmissionOffers {
	t.Helper()
	var offers AdmissionOffers
	for _, host := range slices.Sorted(maps.Keys(signedIn)) {
		admission := cordonedCapAdmission(t, name, domain.BackendCordonedHostProcess, host)
		inputs, identity := agentStageInputs(t), domain.AuthIdentityID("auth-1")
		admission.StageInputs, admission.AuthIdentityID = &inputs, &identity
		admission.AgentBinding = &domain.AdmissionAgentBinding{
			AgentDigest: agentSpecDigest, LaunchDigest: agentPolicyDigest, TreatmentDigest: agentInputDigest,
			PricingRevision: "pricing-2026-01", LineupRevision: agentSpecDigest,
			EnrollmentID: "enroll-1", EnrollmentGeneration: signedIn[host], AuthStoreVolume: "codex-store",
			EffectiveEgress: []string{"antigravity.example"},
		}
		id, err := admission.ComputeID()
		if err != nil {
			t.Fatal(err)
		}
		admission.ID = id
		offers.Admissions = append(offers.Admissions, admission)
	}
	return offers
}

func TestPlacementPassesOverTheHostThatLostItsSignIn(t *testing.T) {
	t.Parallel()
	s := antigravityLaunches(t, "1-a", "2-b")
	signInAntigravityOn(t, s, domain.DaemonHostID, 1)
	signInAntigravityOn(t, s, signInStudio, 2)
	for generation := 1; generation <= 2; generation++ {
		if err := recordApproval(s, generation, domain.AntigravityCallProofLaunch); err != nil {
			t.Fatal(err)
		}
	}
	signedIn := map[domain.ExecutionHostID]int{domain.DaemonHostID: 1, signInStudio: 2}
	endSignIn := func(host domain.ExecutionHostID) {
		t.Helper()
		inSignInTx(t, s, func(ctx context.Context, tx *InternalTx) error {
			return tx.RecordSignInLapse(ctx, domain.SignInLapse{
				EnrollmentID: "enroll-1", Generation: signedIn[host], ObservedAt: cordonedCapAt,
			})
		})
	}
	endSignIn(domain.DaemonHostID)
	wantPlaced(t, s, antigravityOffers(t, "1-a", signedIn), signInStudio)
	endSignIn(signInStudio)
	_, err := placeCordoned(t, s, antigravityOffers(t, "2-b", signedIn))
	wantCordonedCapRefusal(t, err, "signed in nowhere", domain.CordonedLaunchHold{Hosts: []domain.CordonedLaunchHost{
		closedHost(domain.DaemonHostID, domain.ExecutionHostNoAntigravitySignIn),
		closedHost(signInStudio, domain.ExecutionHostNoAntigravitySignIn),
	}})
	if !errors.Is(err, ErrUncordonedUnplaced) {
		t.Errorf("signed in nowhere = %v, want a wait that blocks no launch behind it", err)
	}
	if err := s.Read(t.Context(), func(tx *ReadTx) error {
		_, err := tx.GetExecutionAdmission(t.Context(), "inv-1-a")
		return err
	}); err != nil {
		t.Errorf("the launch admitted before its sign-in lapsed = %v, want it still readable", err)
	}
}

func TestAdmissionRefusesTheSignInOfAnotherHost(t *testing.T) {
	t.Parallel()
	s := antigravityLaunches(t, "1-a")
	signInAntigravityOn(t, s, signInStudio, 1)
	if err := recordApproval(s, 1, domain.AllAntigravityCallKinds...); err != nil {
		t.Fatal(err)
	}
	onDaemon := antigravityOffers(t, "1-a", map[domain.ExecutionHostID]int{domain.DaemonHostID: 1}).Admissions[0]
	if err := admitCordonedCap(t, s, onDaemon); !errors.Is(err, domain.ErrAdmissionDerivationMismatch) {
		t.Fatalf("admit on the daemon's host with studio's sign-in = %v, want ErrAdmissionDerivationMismatch", err)
	}
}

func TestOneAccountsLimitCoversItsLaunchesOnEveryHost(t *testing.T) {
	t.Parallel()
	s := antigravityLaunches(t, "1-a", "2-b", "3-c")
	two := 2
	if err := s.Write(t.Context(), func(tx *WriteTx) error {
		_, err := tx.SetUsagePoolLimits(t.Context(), "pool-1", &two, nil, cordonedCapAt)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	signInAntigravityOn(t, s, domain.DaemonHostID, 1)
	signInAntigravityOn(t, s, signInStudio, 2)
	for generation := 1; generation <= 2; generation++ {
		if err := recordApproval(s, generation, domain.AllAntigravityCallKinds...); err != nil {
			t.Fatal(err)
		}
	}
	signedIn := map[domain.ExecutionHostID]int{domain.DaemonHostID: 1, signInStudio: 2}
	wantPlaced(t, s, antigravityOffers(t, "1-a", signedIn), domain.DaemonHostID)
	wantPlaced(t, s, antigravityOffers(t, "2-b", signedIn), signInStudio)
	var exhausted *domain.UsagePoolExhaustedError
	if _, err := placeCordoned(t, s, antigravityOffers(t, "3-c", signedIn)); !errors.As(err, &exhausted) ||
		exhausted.Active != 2 || exhausted.Limit != 2 {
		t.Fatalf("third launch on the account = %v, want its two-place pool exhausted", err)
	}
}

func TestUsageSampleUsesOneEligibleHost(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := twoHostSignIns(t)
	addCapHost(t, s, "attic")
	signInAntigravityOn(t, s, "attic", 3)
	if err := recordApproval(s, 3, domain.AntigravityCallReview); err != nil {
		t.Fatal(err)
	}
	sampled := func() (generation int) {
		t.Helper()
		if err := s.Read(ctx, func(tx *ReadTx) error {
			current, err := tx.UsageSampleGeneration(ctx, "enroll-1")
			generation = current.Ordinal
			return err
		}); err != nil && !errors.Is(err, ErrNotFound) {
			t.Fatal(err)
		}
		return generation
	}
	requireSampled := func(when string, want int) {
		t.Helper()
		if got := sampled(); got != want {
			t.Fatalf("%s: sampled under generation %d, want %d", when, got, want)
		}
	}
	requireSampled("the daemon's host is eligible", 1)
	setCapHostCondition(t, s, domain.DaemonHostID, domain.ExecutionHostMemoryPressure)
	requireSampled("the daemon's host is short of memory", 1)
	inSignInTx(t, s, func(ctx context.Context, tx *InternalTx) error {
		return tx.RecordSignInLapse(ctx, domain.SignInLapse{EnrollmentID: "enroll-1", Generation: 1, ObservedAt: cordonedCapAt})
	})
	requireSampled("attic is approved for reviews alone", 2)
	signInAntigravityOn(t, s, "attic", 4)
	if err := recordApproval(s, 4, domain.AntigravityCallUsageReading); err != nil {
		t.Fatal(err)
	}
	requireSampled("attic has the lowest id", 4)
	setCapHostCondition(t, s, "attic", domain.ExecutionHostUnreachable)
	requireSampled("attic is away", 2)
	setCapHostCondition(t, s, signInStudio, domain.ExecutionHostLost)
	requireSampled("no host is open", 0)
}

func TestUsageReadingNeedsTheCurrentSignInOfItsOwnHost(t *testing.T) {
	t.Parallel()
	s := twoHostSignIns(t)
	record := func(generation int, at time.Time) error {
		reading := collectorReading("five_hour", generation)
		reading.ObservedAt = at
		return writeObservation(s, t, collectedObservation(reading), at)
	}
	if err := record(1, observationAt); err != nil {
		t.Fatalf("a reading under the daemon host's sign-in, not the account's latest: %v", err)
	}
	signInAntigravityOn(t, s, signInStudio, 3)
	if err := record(2, observationAt.Add(time.Hour)); !errors.Is(err, ErrReadingGenerationReplaced) {
		t.Fatalf("a reading under studio's old sign-in = %v, want ErrReadingGenerationReplaced", err)
	}
	if err := record(3, observationAt.Add(time.Hour)); err != nil {
		t.Fatalf("a reading under studio's new sign-in: %v", err)
	}
}

func TestAntigravityCallGateRefusesAnotherHostsGenerationAndAnotherKind(t *testing.T) {
	t.Parallel()
	s := approvedAntigravityStore(t, domain.AntigravityCallReview)
	addCapHost(t, s, signInStudio)
	if err := requireSignIn(t, s, signInStudio, 1); !errors.Is(err, domain.ErrNoAntigravitySignIn) {
		t.Errorf("a host that never signed in = %v, want ErrNoAntigravitySignIn", err)
	}
	signInAntigravityOn(t, s, signInStudio, 2)
	if err := recordApproval(s, 2, domain.AntigravityCallReview); err != nil {
		t.Fatal(err)
	}
	for _, err := range []error{
		requireCall(t, s, signInStudio, 1, domain.AntigravityCallReview), requireSignIn(t, s, signInStudio, 1),
		requireCall(t, s, domain.DaemonHostID, 2, domain.AntigravityCallReview), requireSignIn(t, s, domain.DaemonHostID, 2),
	} {
		if !errors.Is(err, domain.ErrNoAntigravitySignIn) {
			t.Errorf("one host's generation on the other = %v, want ErrNoAntigravitySignIn", err)
		}
	}
	if err := requireCall(t, s, signInStudio, 2, domain.AntigravityCallModelList); !errors.Is(
		err, domain.ErrAntigravityCallNotApproved) {
		t.Errorf("an unapproved kind = %v, want ErrAntigravityCallNotApproved", err)
	}
	if err := s.Read(t.Context(), func(tx *ReadTx) error {
		_, err := tx.CurrentEnrollmentGeneration(t.Context(), "enroll-1")
		return err
	}); !errors.Is(err, ErrGenerationPerHost) {
		t.Errorf("enrollment-wide current generation = %v, want ErrGenerationPerHost", err)
	}
}

func TestAntigravityHomeRefusesTheIdentityWideLeaseAndHold(t *testing.T) {
	t.Parallel()
	s := approvedAntigravityStore(t, domain.AntigravityCallReview)
	at := approvalClock.Add(10 * time.Hour)
	for name, acquire := range map[string]func(context.Context, *InternalTx) error{
		"lease": func(ctx context.Context, tx *InternalTx) error {
			_, err := tx.AcquireAuthStoreMutationLease(ctx, "auth-1", "inv", at, at.Add(time.Minute))
			return err
		},
		"hold": func(ctx context.Context, tx *InternalTx) error {
			_, err := tx.AcquireAuthStoreReadHold(ctx, "auth-1", "inv", at, at.Add(time.Minute))
			return err
		},
	} {
		if err := s.WriteInternal(t.Context(), func(tx *InternalTx) error {
			return acquire(t.Context(), tx)
		}); !errors.Is(err, ErrHomeLeasePerHost) {
			t.Errorf("identity-wide %s = %v, want ErrHomeLeasePerHost", name, err)
		}
	}
}

func TestAnOpenHomeHoldRefusesASignInUntilItIsReleasedAcrossRestarts(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "store.db")
	open := func() *Store {
		t.Helper()
		s, err := Open(t.Context(), path, Options{})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	openTemplateStoreAt(t, path, Options{})
	s := open()
	recordCLIHeldFixtures(t, s)
	addCapHost(t, s, signInStudio)
	signInAntigravityOn(t, s, domain.DaemonHostID, 1)
	signInAntigravityOn(t, s, signInStudio, 2)
	start := approvalClock.Add(10 * time.Hour)
	signIn := func(s *Store, host domain.ExecutionHostID, at time.Time) (domain.CLIHeldHomeLease, error) {
		var lease domain.CLIHeldHomeLease
		err := s.WriteInternal(t.Context(), func(tx *InternalTx) error {
			var err error
			lease, err = tx.AcquireCLIHeldHomeLease(
				t.Context(), "enroll-1", host, "codex-store", "re-sign-in", at, at.Add(time.Hour))
			return err
		})
		return lease, err
	}
	read := func(s *Store, holder domain.InvocationID, at time.Time) error {
		return s.WriteInternal(t.Context(), func(tx *InternalTx) error {
			_, err := tx.AcquireCLIHeldHomeHold(
				t.Context(), "enroll-1", domain.DaemonHostID, 1, holder, at, nil)
			return err
		})
	}
	for _, holder := range []domain.InvocationID{"run-1", "run-2"} {
		if err := read(s, holder, start); err != nil {
			t.Fatalf("two readers share the home: %s = %v", holder, err)
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	s = open()
	yearsLater := start.AddDate(5, 0, 0)
	for _, holder := range []domain.InvocationID{"run-1", "run-2"} {
		_, err := signIn(s, domain.DaemonHostID, yearsLater)
		var held *HomeReadHeldError
		if !errors.As(err, &held) || held.Holder != holder || held.ExpiresAt != nil {
			t.Fatalf("sign-in over %s's open hold = %v, want its HomeReadHeldError", holder, err)
		}
		inSignInTx(t, s, func(ctx context.Context, tx *InternalTx) error {
			return tx.ReleaseCLIHeldHomeHold(ctx, "enroll-1", domain.DaemonHostID, holder, start, yearsLater)
		})
	}
	if _, err := signIn(s, signInStudio, yearsLater); err != nil {
		t.Fatalf("sign-in on the host nobody reads = %v", err)
	}
	lease, err := signIn(s, domain.DaemonHostID, yearsLater)
	if err != nil {
		t.Fatalf("sign-in once every hold is released = %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	s = open()
	defer func() { _ = s.Close() }()
	var signingIn *HomeLeaseHeldError
	if err := read(s, "run-3", yearsLater.Add(time.Minute)); !errors.As(err, &signingIn) {
		t.Fatalf("reader during a sign-in = %v, want HomeLeaseHeldError", err)
	}
	inSignInTx(t, s, func(ctx context.Context, tx *InternalTx) error {
		return tx.ReleaseCLIHeldHomeLease(
			ctx, "enroll-1", domain.DaemonHostID, lease.Holder, lease.Fence, yearsLater.Add(2*time.Minute))
	})
	if err := read(s, "run-3", yearsLater.Add(3*time.Minute)); err != nil {
		t.Fatalf("reader once the sign-in ended = %v", err)
	}
}

func TestSignInBeforeHostsMigratesReadableAndCurrentNowhere(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := antigravityLaunches(t, "1-a")
	signInAntigravity(t, s, 1)
	if err := recordApproval(s, 1, domain.AllAntigravityCallKinds...); err != nil {
		t.Fatal(err)
	}
	admitted := antigravityOffers(t, "1-a", map[domain.ExecutionHostID]int{domain.DaemonHostID: 1})
	wantPlaced(t, s, admitted, domain.DaemonHostID)
	rewindHostBoundSignIns(t, ctx, s.db)
	if err := migrate(ctx, s.db, migrations.FS); err != nil {
		t.Fatal(err)
	}
	assertAtHead(t, s.db)
	if report, err := s.DecodeStoredRows(ctx); err != nil || len(report.Failed) != 0 {
		t.Fatalf("stored rows after the migration = %+v, %v", report, err)
	}
	if err := s.Read(ctx, func(tx *ReadTx) error {
		generation, err := tx.GetEnrollmentGeneration(ctx, "enroll-1", 1)
		if err != nil {
			return err
		}
		if generation.ExecutionHostID != "" {
			t.Errorf("migrated generation names host %q", generation.ExecutionHostID)
		}
		admission, err := tx.GetExecutionAdmission(ctx, "inv-1-a")
		if err != nil {
			return err
		}
		if err := tx.RequireHostSignIn(ctx, admission); !errors.Is(err, domain.ErrNoAntigravitySignIn) {
			t.Errorf("recovering a launch admitted before hosts = %v, want ErrNoAntigravitySignIn", err)
		}
		current, err := tx.CurrentEnrollmentGenerations(ctx, "enroll-1")
		if err != nil {
			return err
		}
		if len(current) != 0 {
			t.Errorf("migrated sign-in is current on %+v", current)
		}
		approval, err := tx.GetAntigravityCallApproval(ctx, "enroll-1", 1)
		if err == nil && approval.WithdrawnAt != nil {
			t.Errorf("the migration withdrew the approval at %s", approval.WithdrawnAt)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := requireCall(t, s, domain.DaemonHostID, 1, domain.AntigravityCallReview); !errors.Is(
		err, domain.ErrNoAntigravitySignIn) {
		t.Fatalf("legacy approval at the gate = %v, want ErrNoAntigravitySignIn", err)
	}
	if err := recordApproval(s, 1, domain.AntigravityCallReview); !errors.Is(err, domain.ErrAntigravityCallApprovalInvalid) {
		t.Fatalf("approving the legacy sign-in = %v, want ErrAntigravityCallApprovalInvalid", err)
	}
	signInAntigravityOn(t, s, domain.DaemonHostID, 2)
	if err := recordApproval(s, 2, domain.AntigravityCallReview); err != nil {
		t.Fatal(err)
	}
	if err := requireCall(t, s, domain.DaemonHostID, 2, domain.AntigravityCallReview); err != nil {
		t.Fatalf("gate after signing in again = %v", err)
	}
}

func TestRemovingAHostEndsItsApprovalButNotDuringASignIn(t *testing.T) {
	t.Parallel()
	s := twoHostSignIns(t)
	now := approvalClock.Add(2*time.Hour + 30*time.Minute)
	remove := func(at time.Time) error {
		return s.Write(t.Context(), func(tx *WriteTx) error {
			return tx.RemoveExecutionHost(t.Context(), signInStudio, at)
		})
	}
	var lease domain.CLIHeldHomeLease
	inSignInTx(t, s, func(ctx context.Context, tx *InternalTx) error {
		var err error
		lease, err = tx.AcquireCLIHeldHomeLease(
			ctx, "enroll-1", signInStudio, "studio-store", "re-sign-in", now, now.Add(time.Hour))
		return err
	})
	if err := remove(now.Add(time.Minute)); !errors.Is(err, ErrLeaseHeld) {
		t.Fatalf("remove a host during a sign-in = %v, want ErrLeaseHeld", err)
	}
	now = now.Add(2 * time.Minute)
	inSignInTx(t, s, func(ctx context.Context, tx *InternalTx) error {
		return tx.ReleaseCLIHeldHomeLease(ctx, "enroll-1", signInStudio, "re-sign-in", lease.Fence, now)
	})
	signInAntigravityOn(t, s, signInStudio, 3)
	if err := recordApproval(s, 3, domain.AllAntigravityCallKinds...); err != nil {
		t.Fatal(err)
	}
	now = approvalClock.Add(4 * time.Hour)
	inSignInTx(t, s, func(ctx context.Context, tx *InternalTx) error {
		_, err := tx.AcquireCLIHeldHomeHold(ctx, "enroll-1", signInStudio, 3, "ended-run", now, nil)
		return err
	})
	if err := remove(now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := s.Read(t.Context(), func(tx *ReadTx) error {
		generation, err := tx.GetEnrollmentGeneration(t.Context(), "enroll-1", 3)
		if err != nil {
			return err
		}
		if generation.ExecutionHostID != signInStudio {
			t.Errorf("the removed host's sign-in names %q, want %q", generation.ExecutionHostID, signInStudio)
		}
		approval, err := tx.GetAntigravityCallApproval(t.Context(), "enroll-1", 3)
		if err != nil {
			return err
		}
		if approval.WithdrawnAt == nil {
			t.Error("the removed host's approval is still live")
		}
		hold, err := tx.GetCLIHeldHomeHold(t.Context(), "enroll-1", signInStudio, "ended-run")
		if err != nil {
			return err
		}
		if hold.ReleasedAt == nil {
			t.Error("the removed host's hold is still open")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := requireCall(t, s, domain.DaemonHostID, 1, domain.AntigravityCallReview); err != nil {
		t.Errorf("the other host's approval after a removal: %v", err)
	}
}

func TestRestartReadinessCountsASignInInProgress(t *testing.T) {
	t.Parallel()
	s := twoHostSignIns(t)
	at := approvalClock.Add(10 * time.Hour)
	inSignInTx(t, s, func(ctx context.Context, tx *InternalTx) error {
		if err := tx.RecordUpdateDrainTransition(ctx, domain.UpdateDrainTransition{
			State:      domain.UpdateDrainDraining,
			Build:      "sha256:2222222222222222222222222222222222222222222222222222222222222222",
			OccurredAt: at,
		}); err != nil {
			return err
		}
		_, err := tx.AcquireCLIHeldHomeLease(
			ctx, "enroll-1", signInStudio, "codex-store", "re-sign-in", at, at.Add(time.Hour))
		return err
	})
	if err := s.Read(t.Context(), func(tx *ReadTx) error {
		report, err := tx.RestartReadinessReport(t.Context(), at.Add(time.Minute), nil, false)
		want := InvocationBlocker(domain.RestartBlockerCredentialLease, "re-sign-in")
		if err == nil && (report.Readiness.Ready || len(report.Details) != 1 || report.Details[0] != want) {
			t.Errorf("readiness during a sign-in = %+v, want blocked by %+v", report, want)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}
