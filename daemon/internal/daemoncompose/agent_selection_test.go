package daemoncompose

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/agentbaseline"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

func testObservedClaudeCapabilities() domain.LaunchCapabilitySet {
	return domain.NewLaunchCapabilitySet(domain.LaunchCapReadTools, domain.LaunchCapMutationTools,
		domain.LaunchCapInstructionDelivery, domain.LaunchCapStructuredOutput, domain.LaunchCapContextSeverance, domain.LaunchCapRouteStoreContract)
}

func TestAdapterProofPastItsBudgetSaysSo(t *testing.T) {
	t.Parallel()
	errKilled := errors.New("launch: signal: killed")
	t.Run("budget ended", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			started := time.Now()
			ctx, cancel := context.WithTimeoutCause(t.Context(), adapterProofBudget, errAdapterProofBudget)
			defer cancel()
			<-ctx.Done()
			err := adapterProofBudgetError(ctx, started, errKilled)
			if !errors.Is(err, errKilled) {
				t.Fatalf("error %v lost the launch's error", err)
			}
			if !strings.HasPrefix(fmt.Sprint(err), "adapter proof ran 3m0s and passed its 3m0s budget; ") ||
				!strings.Contains(fmt.Sprint(err), "the daemon retries the proof after a backoff") {
				t.Fatalf("error %q does not say the proof ran past its budget", err)
			}
			if !adapterProofRetryable(err) || errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("error %v is not an overrun with the deadline kept out of its chain", err)
			}
			if joined := errors.Join(err, errors.New("release the reservation")); adapterProofRetryable(joined) {
				t.Fatalf("error %v reads as an overrun alone", joined)
			}
		})
	})
	t.Run("failed in time", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithTimeoutCause(t.Context(), adapterProofBudget, errAdapterProofBudget)
		defer cancel()
		err := adapterProofBudgetError(ctx, time.Now(), errKilled)
		if !errors.Is(err, errKilled) || err.Error() != errKilled.Error() || adapterProofRetryable(err) {
			t.Fatalf("error %v, want the launch's error unchanged", err)
		}
	})
}

func TestAdapterConformanceRunFailuresAndOtherAdapters(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	adapter, err := agentbaseline.ClaudeWardAdapter()
	if err != nil {
		t.Fatal(err)
	}
	for kind, runErr := range map[string]error{
		"launch error": errors.New("launch failed"),
		"timeout":      &adapterProofOverranError{elapsed: adapterProofBudget, err: errors.New("signal: killed")},
	} {
		t.Run(kind, func(t *testing.T) {
			if err := recordTestClaudeAdapterConformance(t.Context(), st, time.Now()); err != nil {
				t.Fatal(err)
			}
			err := proveAdapterOnCandidates(t.Context(), st, slog.New(slog.DiscardHandler), WardAdapterProof, []engine.RoleAgent{{Adapter: adapter}}, noRecheck, func(engine.RoleAgent) (domain.LaunchCapabilitySet, error) {
				return testObservedClaudeCapabilities(), runErr
			})
			if overran := kind == "timeout"; adapterProofRetryable(err) != overran || (!overran && err != nil) {
				t.Fatalf("proof = %v, want an overrun only for a timeout", err)
			}
			if err := st.Read(t.Context(), func(tx *store.ReadTx) error {
				record, _, err := tx.LatestAdapterConformance(t.Context(), adapter.Digest, domain.BackendFreshVMReadOnlyVolumeHandoff, nil)
				if err == nil && (record.Outcome != domain.ConformanceFailed || record.ProvedCapabilities != nil) {
					t.Fatalf("incomplete run retained proof: %+v", record)
				}
				return err
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
	codex, err := agentbaseline.CodexReviewAdapter()
	if err != nil {
		t.Fatal(err)
	}
	if err := proveAdapterOnCandidates(t.Context(), st, slog.New(slog.DiscardHandler), WardAdapterProof, []engine.RoleAgent{{Adapter: codex}}, noRecheck, func(engine.RoleAgent) (domain.LaunchCapabilitySet, error) {
		t.Fatal("launched another adapter")
		return nil, nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.Read(t.Context(), func(tx *store.ReadTx) error {
		_, found, err := tx.LatestAdapterConformance(t.Context(), codex.Digest, domain.BackendFreshVMReadOnlyVolumeHandoff, nil)
		if found {
			t.Fatal("non-Claude adapter got a record")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestAdapterProofRetriesOnlyAnOverrunEverywhere(t *testing.T) {
	t.Parallel()
	adapter, err := agentbaseline.ClaudeWardAdapter()
	if err != nil {
		t.Fatal(err)
	}
	overran := &adapterProofOverranError{elapsed: adapterProofBudget, err: errors.New("signal: killed")}
	type result struct {
		seen domain.LaunchCapabilitySet
		err  error
	}
	for name, tc := range map[string]struct {
		results     []result
		wantOverran bool
	}{
		"every subscription overran": {results: []result{{err: overran}, {err: overran}}, wantOverran: true},
		"one overran, one saw too little": {
			results: []result{{err: overran}, {seen: domain.NewLaunchCapabilitySet(domain.LaunchCapReadTools)}},
		},
		"one failed, one overran": {results: []result{{err: errors.New("handoff failed")}, {err: overran}}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
			if err := recordTestClaudeAdapterConformance(t.Context(), st, time.Now()); err != nil {
				t.Fatal(err)
			}
			candidates := make([]engine.RoleAgent, len(tc.results))
			for i := range candidates {
				candidates[i] = engine.RoleAgent{Adapter: adapter}
			}
			next := 0
			err := proveAdapterOnCandidates(t.Context(), st, slog.New(slog.DiscardHandler), WardAdapterProof, candidates, noRecheck, func(engine.RoleAgent) (domain.LaunchCapabilitySet, error) {
				r := tc.results[next]
				next++
				return r.seen, r.err
			})
			if adapterProofRetryable(err) != tc.wantOverran || (!tc.wantOverran && err != nil) {
				t.Fatalf("proof = %v, want overran %t", err, tc.wantOverran)
			}
			if err := st.Read(t.Context(), func(tx *store.ReadTx) error {
				record, _, err := tx.LatestAdapterConformance(t.Context(), adapter.Digest, domain.BackendFreshVMReadOnlyVolumeHandoff, nil)
				if err == nil && record.Outcome != domain.ConformanceFailed {
					t.Fatalf("record = %+v, want the failure to revoke the earlier pass", record)
				}
				return err
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func noRecheck(engine.RoleAgent) error { return nil }

func TestAdapterProofSkipsOnlyAnExpiringCredentialFreesideDoesNotRefresh(t *testing.T) {
	t.Parallel()
	adapter, err := agentbaseline.ClaudeWardAdapter()
	if err != nil {
		t.Fatal(err)
	}
	oauth := func(id domain.ClientEnrollmentID, refresh domain.RefreshStrategy, expiresIn time.Duration) engine.RoleAgent {
		agent := engine.RoleAgent{Adapter: adapter}
		agent.Enrollment.ID, agent.Generation.EnrollmentID = id, id
		agent.Enrollment.AuthMethod, agent.Enrollment.RefreshStrategy = domain.AuthMethodOAuth, refresh
		agent.Generation.StoreManifestDigest = new(domain.Digest("sha256:" + strings.Repeat("a", 64)))
		agent.Generation.TokenExpiry = new(time.Now().Add(expiresIn))
		return agent
	}
	expiring := oauth("claude-expiring/claude_code", domain.RefreshExternal, adapterProofBudget/2)
	healthy := oauth("claude-healthy/claude_code", domain.RefreshExternal, 2*adapterProofBudget)
	refreshed := oauth("claude-refreshed/claude_code", domain.RefreshOnDemand, -time.Hour)
	for name, tc := range map[string]struct {
		candidates []engine.RoleAgent
		launched   []domain.ClientEnrollmentID
	}{
		"next subscription": {candidates: []engine.RoleAgent{expiring, healthy}, launched: []domain.ClientEnrollmentID{healthy.Enrollment.ID}},
		"no other":          {candidates: []engine.RoleAgent{expiring}},
		"refreshed on demand": {
			candidates: []engine.RoleAgent{refreshed, healthy}, launched: []domain.ClientEnrollmentID{refreshed.Enrollment.ID},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
			var launched []domain.ClientEnrollmentID
			if err := proveAdapterOnCandidates(t.Context(), st, slog.New(slog.DiscardHandler), WardAdapterProof, tc.candidates, noRecheck, func(agent engine.RoleAgent) (domain.LaunchCapabilitySet, error) {
				launched = append(launched, agent.Enrollment.ID)
				return testObservedClaudeCapabilities(), nil
			}); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(launched, tc.launched) {
				t.Fatalf("launched %v, want %v", launched, tc.launched)
			}
			if err := st.Read(t.Context(), func(tx *store.ReadTx) error {
				_, found, err := tx.LatestAdapterConformance(t.Context(), adapter.Digest, domain.BackendFreshVMReadOnlyVolumeHandoff, nil)
				if found != (tc.launched != nil) {
					t.Fatalf("record found = %t after launching %v", found, launched)
				}
				return err
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestAFailedCordonedProofIsRecordedWhenTheNextSubscriptionCannotLaunch(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	adapter, err := agentbaseline.ClaudeWardAdapter()
	if err != nil {
		t.Fatal(err)
	}
	if err := RecordObservedAdapterConformance(t.Context(), st, cordonedWriterProof,
		cordonedWriterProof.provable(adapter), nil, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if stands, err := adapterProofStands(t.Context(), st, cordonedWriterProof); err != nil || !stands {
		t.Fatalf("earlier cordoned pass stands = %t, %v; want it standing", stands, err)
	}
	first, second := engine.RoleAgent{Adapter: adapter}, engine.RoleAgent{Adapter: adapter}
	first.Enrollment.ID, second.Enrollment.ID = "claude-first/claude_code", "claude-second/claude_code"
	first.Generation.EnrollmentID, second.Generation.EnrollmentID = first.Enrollment.ID, second.Enrollment.ID
	unlaunched := &cordonProofRetryError{errors.New("no host could launch it")}
	err = proveAdapterOnCandidates(t.Context(), st, slog.New(slog.DiscardHandler), cordonedWriterProof, []engine.RoleAgent{first, second}, noRecheck,
		func(agent engine.RoleAgent) (domain.LaunchCapabilitySet, error) {
			if agent.Enrollment.ID == first.Enrollment.ID {
				return nil, errors.New("the launch exited 1")
			}
			return nil, unlaunched
		})
	if !errors.Is(err, unlaunched) || !adapterProofRetryable(err) {
		t.Fatalf("proof = %v, want the retryable unlaunched error", err)
	}
	if stands, err := adapterProofStands(t.Context(), st, cordonedWriterProof); err != nil || stands {
		t.Fatalf("cordoned pass stands = %t, %v after a subscription failed the proof; want the failure recorded", stands, err)
	}
}

func TestAdapterRecoveryPendingStopsTheProof(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	adapter, err := agentbaseline.ClaudeWardAdapter()
	if err != nil {
		t.Fatal(err)
	}
	if err := recordTestClaudeAdapterConformance(t.Context(), st, time.Now()); err != nil {
		t.Fatal(err)
	}
	first, second := engine.RoleAgent{Adapter: adapter}, engine.RoleAgent{Adapter: adapter}
	first.Enrollment.ID, second.Enrollment.ID = "claude-first/claude_code", "claude-second/claude_code"
	first.Generation.EnrollmentID, second.Generation.EnrollmentID = first.Enrollment.ID, second.Enrollment.ID
	var launched []domain.ClientEnrollmentID
	pending := &adapterRecoveryPending{errors.New("runtime still present")}
	err = proveAdapterOnCandidates(t.Context(), st, slog.New(slog.DiscardHandler), WardAdapterProof, []engine.RoleAgent{first, second}, noRecheck, func(agent engine.RoleAgent) (domain.LaunchCapabilitySet, error) {
		launched = append(launched, agent.Enrollment.ID)
		return nil, pending
	})
	if !errors.Is(err, pending) {
		t.Fatalf("recovery pending = %v, want it returned", err)
	}
	if !slices.Equal(launched, []domain.ClientEnrollmentID{first.Enrollment.ID}) {
		t.Fatalf("launched %v, want only the first candidate", launched)
	}
	if err := st.Read(t.Context(), func(tx *store.ReadTx) error {
		record, _, err := tx.LatestAdapterConformance(t.Context(), adapter.Digest, domain.BackendFreshVMReadOnlyVolumeHandoff, nil)
		if err == nil && record.Outcome != domain.ConformanceFailed {
			t.Fatalf("recovery pending recorded %+v, want failed", record)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func recordTestClaudeAdapterConformance(ctx context.Context, st *store.Store, at time.Time) error {
	return RecordObservedAdapterConformance(ctx, st, WardAdapterProof, testObservedClaudeCapabilities(), nil, at)
}

func TestRecordObservedAdapterConformance(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	provedAt := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	observed := slices.DeleteFunc(testObservedClaudeCapabilities(), func(c domain.LaunchCapability) bool { return c == domain.LaunchCapMutationTools })
	observed = append(observed, domain.LaunchCapAuxiliaryInferenceControl)
	if err := RecordObservedAdapterConformance(t.Context(), st, WardAdapterProof, observed, nil, provedAt); err != nil {
		t.Fatal(err)
	}
	adapters, err := agentbaseline.Adapters()
	if err != nil {
		t.Fatal(err)
	}
	implementation, err := agentbaseline.Launch(domain.StageNameImplementation)
	if err != nil {
		t.Fatal(err)
	}
	for _, adapter := range adapters {
		var record domain.AdapterConformance
		var found bool
		if err := st.Read(t.Context(), func(tx *store.ReadTx) error {
			var err error
			record, found, err = tx.LatestAdapterConformance(t.Context(), adapter.Digest, domain.BackendFreshVMReadOnlyVolumeHandoff, nil)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if adapter.AdapterBuild != agentbaseline.ClaudeWardAdapterBuild {
			if found {
				t.Fatalf("review adapter %s got a record", adapter.AdapterBuild)
			}
			continue
		}
		if !found || record.Outcome != domain.ConformancePassed || record.ProvedCapabilities.Has(domain.LaunchCapMutationTools) || record.ProvedCapabilities.Has(domain.LaunchCapAuxiliaryInferenceControl) {
			t.Fatalf("unobserved or undeclared capability recorded: %+v", record)
		}
		if err := domain.ValidateAdapterLaunchCoverage(record, adapter.Digest, domain.BackendFreshVMReadOnlyVolumeHandoff, implementation); !errors.Is(err, domain.ErrLaunchCapabilityUnproved) {
			t.Fatalf("writer coverage = %v", err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if err := RecordObservedAdapterConformance(ctx, st, WardAdapterProof, testObservedClaudeCapabilities(), context.DeadlineExceeded, provedAt); err != nil {
			t.Fatal(err)
		}
		if err := st.Read(t.Context(), func(tx *store.ReadTx) error {
			latest, _, err := tx.LatestAdapterConformance(t.Context(), adapter.Digest, domain.BackendFreshVMReadOnlyVolumeHandoff, nil)
			if err == nil && (latest.Generation <= record.Generation || latest.Outcome != domain.ConformanceFailed || latest.ProvedCapabilities != nil) {
				t.Fatalf("failed run did not supersede prior proof: %+v", latest)
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestAdapterProofBudgetCauseIsADeadline(t *testing.T) {
	t.Parallel()
	if !errors.Is(errAdapterProofBudget, context.DeadlineExceeded) {
		t.Fatalf("budget cause %v is not a deadline, so a caller returning context.Cause changes class", errAdapterProofBudget)
	}
}

func TestAdapterProofReturnsARecheckFailureWithoutLaunching(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	adapter, err := agentbaseline.ClaudeWardAdapter()
	if err != nil {
		t.Fatal(err)
	}
	storeFailure := errors.New("database is locked")
	err = proveAdapterOnCandidates(t.Context(), st, slog.New(slog.DiscardHandler), WardAdapterProof, []engine.RoleAgent{{Adapter: adapter}, {Adapter: adapter}},
		func(engine.RoleAgent) error { return storeFailure },
		func(engine.RoleAgent) (domain.LaunchCapabilitySet, error) {
			t.Fatal("launched a candidate whose recheck failed")
			return nil, nil
		})
	if !errors.Is(err, storeFailure) {
		t.Fatalf("proof = %v, want the recheck failure", err)
	}
}

func TestAdapterProofLaunchesNothingOnceCanceled(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	adapter, err := agentbaseline.ClaudeWardAdapter()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := proveAdapterOnCandidates(ctx, st, slog.New(slog.DiscardHandler), WardAdapterProof, []engine.RoleAgent{{Adapter: adapter}}, noRecheck,
		func(engine.RoleAgent) (domain.LaunchCapabilitySet, error) {
			t.Fatal("launched a candidate after cancellation")
			return nil, nil
		}); err != nil {
		t.Fatal(err)
	}
}

func TestAnAdapterProofHoldsOnlyTheLaunchesItsRowFailsToCover(t *testing.T) {
	t.Parallel()
	review := domain.NewLaunchCapabilitySet(domain.LaunchCapReadTools, domain.LaunchCapInstructionDelivery,
		domain.LaunchCapStructuredOutput, domain.LaunchCapContextSeverance)
	writer := domain.NewLaunchCapabilitySet(append(slices.Clone(review), domain.LaunchCapMutationTools)...)
	without := func(set domain.LaunchCapabilitySet, drop domain.LaunchCapability) domain.LaunchCapabilitySet {
		return slices.DeleteFunc(slices.Clone(set), func(c domain.LaunchCapability) bool { return c == drop })
	}
	for name, tc := range map[string]struct {
		proof      AdapterProof
		seen       []domain.LaunchCapabilitySet
		wantStands bool
		wantHeld   string
	}{
		"a complete review without mutation": {proof: cordonedReviewProof, seen: []domain.LaunchCapabilitySet{review}, wantStands: true},
		"a review without severance": {
			proof: cordonedReviewProof, seen: []domain.LaunchCapabilitySet{without(review, domain.LaunchCapContextSeverance)},
			wantHeld: "held_launches=[review]",
		},
		"a complete Codex review": {proof: cordonedCodexReviewProof.proof, seen: []domain.LaunchCapabilitySet{review}, wantStands: true},
		"a Codex review whose finding omits the file": {
			proof: cordonedCodexReviewProof.proof, seen: []domain.LaunchCapabilitySet{without(review, domain.LaunchCapReadTools)},
			wantHeld: "held_launches=[review]",
		},
		"a writer without mutation": {
			proof: cordonedWriterProof, seen: []domain.LaunchCapabilitySet{without(writer, domain.LaunchCapMutationTools)},
			wantHeld: "held_launches=[implementation]",
		},
		"a short subscription before a passing one": {
			proof: cordonedReviewProof, seen: []domain.LaunchCapabilitySet{without(review, domain.LaunchCapReadTools), review},
			wantStands: true,
		},
		"a class-wide Ward proof without mutation": {
			proof:    WardAdapterProof,
			seen:     []domain.LaunchCapabilitySet{without(testObservedClaudeCapabilities(), domain.LaunchCapMutationTools)},
			wantHeld: `held_launches="[implementation specification]"`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
			adapter, err := tc.proof.adapter()
			if err != nil {
				t.Fatal(err)
			}
			candidates := make([]engine.RoleAgent, len(tc.seen))
			for i := range candidates {
				candidates[i] = engine.RoleAgent{Adapter: adapter}
				candidates[i].Enrollment.ID = domain.ClientEnrollmentID(fmt.Sprintf("agent-%d/client", i))
				candidates[i].Generation.EnrollmentID = candidates[i].Enrollment.ID
			}
			var logs strings.Builder
			logger := tc.proof.scopedLogger(slog.New(slog.NewTextHandler(&logs, nil)), adapter)
			next := 0
			if err := proveAdapterOnCandidates(t.Context(), st, logger, tc.proof, candidates, noRecheck,
				func(engine.RoleAgent) (domain.LaunchCapabilitySet, error) {
					next++
					return tc.seen[next-1], nil
				}); err != nil {
				t.Fatal(err)
			}
			if stands, err := adapterProofStands(t.Context(), st, tc.proof); err != nil || stands != tc.wantStands {
				t.Fatalf("proof stands = %t, %v, want %t", stands, err, tc.wantStands)
			}
			held := strings.Contains(logs.String(), "admission of the launch it proves held")
			if held != (tc.wantHeld != "") || !strings.Contains(logs.String(), tc.wantHeld) {
				t.Fatalf("logs claim a hold %t, want %q:\n%s", held, tc.wantHeld, logs.String())
			}
			scope := fmt.Sprintf("runner_class=%s launch=%s vendor=%s", tc.proof.Class, tc.proof.launchName(), adapter.Vendor)
			for line := range strings.Lines(logs.String()) {
				if !strings.Contains(line, scope) {
					t.Fatalf("log record %q doesn't name %q", line, scope)
				}
			}
		})
	}
}
