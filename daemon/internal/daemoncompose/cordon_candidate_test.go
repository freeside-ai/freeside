package daemoncompose

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

func candidateProverFixture(t *testing.T) (*cordonCandidateProver, ClaudeDriverConfig, cordon.Account) {
	t.Helper()
	backendConfig, account, state := cordonFixture(t)
	cfg := ClaudeDriverConfig{StateDir: state, Cordon: backendConfig}
	config, _, err := daemonCordonConfig(cfg, account)
	if err != nil {
		t.Fatal(err)
	}
	backend, err := cordon.New(config, refusingSeeder{})
	if err != nil {
		t.Fatal(err)
	}
	st := openPauseStore(t)
	live := &CordonAdapterProof{
		Store: st, StateDir: state, Logger: slog.New(slog.DiscardHandler),
		Hosts: []CordonProofHost{
			{ID: domain.DaemonHostID, Launcher: backend, Configuration: backend.ConfigurationDigest},
			{ID: "mini-a", Configuration: func() domain.Digest { return adoptionConfig }},
		},
		Reviewer: backend,
	}
	return &cordonCandidateProver{
		live: live, serving: &ComposedCordon{Backend: backend}, desktop: newHostDesktop(st, domain.DaemonHostID),
		home: account.Home, stateDir: state,
	}, cfg, account
}

func provesEverything(t *testing.T, launch cordonedLaunchProof) domain.LaunchCapabilitySet {
	t.Helper()
	adapter, err := launch.proof.adapter()
	if err != nil {
		t.Fatal(err)
	}
	return launch.proof.provable(adapter)
}

func TestACandidatesProofStaysApartFromTheLiveOne(t *testing.T) {
	t.Parallel()
	prover, _, _ := candidateProverFixture(t)
	candidate := prover.adapterProof(prover.serving.Backend)
	if len(candidate.Hosts) != 1 || candidate.Hosts[0].ID != domain.DaemonHostID || candidate.StateDir == prover.live.StateDir {
		t.Fatalf("candidate proves on %+v in %s, want only this host in its own directory", candidate.Hosts, candidate.StateDir)
	}
	launches, live := candidate.launchProofs(t.Context()), prover.live.launchProofs(t.Context())
	if len(launches) == 0 || len(launches) != len(live) {
		t.Fatalf("candidate proves %d launches, the live proof %d", len(launches), len(live))
	}
	for i, launch := range launches {
		stands := func(proof AdapterProof) bool {
			t.Helper()
			stands, err := adapterProofStands(t.Context(), prover.live.Store, proof)
			if err != nil {
				t.Fatal(err)
			}
			return stands
		}
		record := func(proof AdapterProof, failed error) {
			t.Helper()
			if err := RecordObservedAdapterConformance(t.Context(), prover.live.Store, proof,
				provesEverything(t, launch), failed, pauseEpoch); err != nil {
				t.Fatal(err)
			}
		}
		record(live[i].proof, nil)
		if stands(launch.proof) {
			t.Errorf("the live %s proof stood in for the candidate's", launch.launch())
		}
		record(launch.proof, errors.New("the candidate fell short"))
		if !stands(live[i].proof) {
			t.Errorf("a failed candidate ended the live %s proof", launch.launch())
		}
		record(live[i].proof, errors.New("the live launch fell short"))
		record(launch.proof, nil)
		if stands(live[i].proof) || !stands(launch.proof) {
			t.Errorf("a proved candidate repaired the live %s proof", launch.launch())
		}
	}
}

func TestACandidateIsConfiguredWithOnlyItsOwnPinChanged(t *testing.T) {
	t.Parallel()
	_, cfg, account := candidateProverFixture(t)
	cfg.Cordon.StallLimit, cfg.Cordon.EndGrace = cordon.DefaultStallLimit, cordon.DefaultEndGrace
	cfg.Cordon.EndProofTimeout = cordon.DefaultEndProofTimeout
	settings := domain.CordonSettings{
		AgentCLI: cfg.Cordon.AgentCLI, AgentCLISHA256: cfg.Cordon.AgentCLISHA256, Projects: cfg.Cordon.Projects,
		ProtectedRoots: cfg.Cordon.ProtectedRoots,
	}
	digest := func(settings domain.CordonSettings) domain.Digest {
		t.Helper()
		backend, _, err := composeCandidateCordon(cfg, account, refusingSeeder{}, settings, &candidateSuiteRecorder{})
		if err != nil {
			t.Fatal(err)
		}
		return backend.ConfigurationDigest()
	}
	config, _, err := daemonCordonConfig(cfg, account)
	if err != nil {
		t.Fatal(err)
	}
	serving, err := cordon.New(config, refusingSeeder{})
	if err != nil {
		t.Fatal(err)
	}
	if digest(settings) != serving.ConfigurationDigest() {
		t.Error("the serving pins configure another cordon as a candidate")
	}
	moved := settings.WithPin(domain.AgentVendorClaude, domain.CordonPin{Path: settings.AgentCLI, SHA256: strings.Repeat("b", 64)})
	if digest(moved) == serving.ConfigurationDigest() {
		t.Error("another build has the serving cordon's configuration")
	}
}

func TestAHostThatCantProveNeverCountsAgainstTheBuild(t *testing.T) {
	prover, cfg, account := candidateProverFixture(t)
	cli, err := os.ReadFile(cfg.Cordon.AgentCLI)
	if err != nil {
		t.Fatal(err)
	}
	settings := domain.CordonSettings{
		AgentCLI: cfg.Cordon.AgentCLI, AgentCLISHA256: fmt.Sprintf("%x", sha256.Sum256(cli)), Projects: cfg.Cordon.Projects,
		ProtectedRoots: cfg.Cordon.ProtectedRoots,
	}
	cfg.Cordon.StallLimit, cfg.Cordon.EndGrace = cordon.DefaultStallLimit, cordon.DefaultEndGrace
	cfg.Cordon.EndProofTimeout = cordon.DefaultEndProofTimeout
	_, suite, err := composeCandidateCordon(cfg, account, refusingSeeder{}, settings, &candidateSuiteRecorder{})
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("GH_TOKEN", "placeholder")
	var refusal *cordon.ConformanceFailure
	if err := suite.HostRefusal(); !errors.As(err, &refusal) ||
		!slices.Contains([]string{cordon.CheckApprovals, "daemon environment"}, refusal.Check) {
		t.Fatalf("a credential in the daemon's environment = %v, want a refusal about the host", err)
	}
	var failure *cordonAdoptionFailure
	if err := prover.proveSuite(t.Context(), suite); !errors.As(err, &failure) ||
		failure.reason != domain.CordonAdoptionProofUnavailable ||
		!strings.Contains(err.Error(), "the host isn't ready to prove a build: "+refusal.Error()) {
		t.Errorf("a host that refuses with %q = %v, want %s", refusal, err, domain.CordonAdoptionProofUnavailable)
	}
}

func TestARestartedSwitchNeedsFreshProofOnThisHost(t *testing.T) {
	t.Parallel()
	passed, failed := domain.ConformancePassed, domain.ConformanceFailed
	for name, tc := range map[string]struct {
		suite     domain.ConformanceOutcome
		provedAt  time.Time
		host      domain.ExecutionHostID
		short     time.Time
		confirmed bool
		reason    domain.CordonAdoptionReason
		unbound   bool
	}{
		"proved here since the start":      {suite: passed, host: domain.DaemonHostID, confirmed: true},
		"proved here before the start":     {suite: passed, provedAt: pauseEpoch.Add(-time.Hour), host: domain.DaemonHostID},
		"the host's pass failed":           {suite: failed, host: domain.DaemonHostID, reason: domain.CordonAdoptionConformanceFailed},
		"a launch fell short":              {suite: passed, host: domain.DaemonHostID, short: pauseEpoch, reason: domain.CordonAdoptionLaunchProofFailed},
		"a launch hasn't proved yet":       {suite: passed, host: domain.DaemonHostID, short: pauseEpoch.Add(-time.Hour)},
		"launches proved on a remote host": {suite: passed, host: "mini-a", reason: domain.CordonAdoptionProofUnavailable, unbound: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			prover, _, _ := candidateProverFixture(t)
			prover.live.Selection = func(context.Context) (*engine.AgentSelection, error) {
				return nil, errors.New("no agents here")
			}
			digest := prover.serving.ConfigurationDigest()
			if tc.provedAt.IsZero() {
				tc.provedAt = pauseEpoch
			}
			input := domain.BackendConformanceInput{
				Backend: domain.BackendCordonedHostProcess, Outcome: tc.suite, ConfigurationDigest: digest, ProvedAt: tc.provedAt,
			}
			if tc.suite == passed {
				input.Capabilities, _ = domain.ProvableCapabilities(domain.BackendCordonedHostProcess)
			}
			record, err := domain.NewBackendConformance(input)
			if err != nil {
				t.Fatal(err)
			}
			if err := (StoreConformanceRecorder{Store: prover.live.Store, Host: domain.DaemonHostID}).
				RecordBackendConformance(t.Context(), record); err != nil {
				t.Fatal(err)
			}
			for i, launch := range prover.live.launchProofs(t.Context()) {
				var fell error
				at := pauseEpoch
				if !tc.short.IsZero() && i == 0 {
					fell, at = errors.New("fell short"), tc.short
				}
				if err := RecordObservedAdapterConformance(t.Context(), prover.live.Store, launch.proof,
					provesEverything(t, launch), fell, at); err != nil {
					t.Fatal(err)
				}
				prover.live.recordObservation(launch.key(), tc.host, digest, digest)
				prover.live.recordStandingBinding(t.Context(), launch)
			}
			confirmed, err := prover.confirm(t.Context(), pauseEpoch)
			var failure *cordonAdoptionFailure
			if errors.As(err, &failure); confirmed != tc.confirmed || (failure != nil) != (tc.reason != "") ||
				failure != nil && failure.reason != tc.reason {
				t.Errorf("confirm = %t, %v; want %t and reason %q", confirmed, err, tc.confirmed, tc.reason)
			}
			unbound, err := prover.unconfirmed(t.Context())
			want := 0
			if tc.unbound {
				want = len(prover.live.launchProofs(t.Context()))
			}
			if err != nil || len(unbound) != want {
				t.Errorf("%d standing proofs aren't this build's (%v), want %d", len(unbound), err, want)
			}
		})
	}
}

func TestAnAntigravityProofNeverDecidesAClaudeOrCodexUpdate(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		outcome   error
		recorded  bool
		host      domain.ExecutionHostID
		unapprove bool
		withdrawn bool
	}{
		"it hasn't proved":             {},
		"it fell short on this build":  {recorded: true, outcome: errors.New("fell short"), host: domain.DaemonHostID},
		"it proved on another host":    {recorded: true, host: "mini-a", withdrawn: true},
		"it proved on this host build": {recorded: true, host: domain.DaemonHostID},
		"it proved on another host, and the next sign-in approves only reviews": {
			recorded: true, host: "mini-a", unapprove: true, withdrawn: true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			prover, _, _ := candidateProverFixture(t)
			prover.live.Reviewer = &fakeReviewCordonView{cordon: &fakeReviewCordon{}}
			prover.live.Antigravity = newAntigravityReviews(prover.live.Store, func() time.Time { return time.Now().UTC() })
			prover.live.ProveAntigravity = true
			seedAntigravityEnrollment(t, prover.live.Store, antigravityTestIdentity, antigravityTestEnrollment,
				time.Now().UTC().Add(-time.Hour), domain.AntigravityCallProofLaunch)
			isAntigravity := func(launch cordonedLaunchProof) bool { return launch.vendor == domain.AgentVendorAntigravity }
			live := prover.live.launchProofs(t.Context())
			if !slices.ContainsFunc(live, isAntigravity) {
				t.Fatal("the live proof doesn't run the approved Antigravity launch")
			}
			if slices.ContainsFunc(prover.adapterProof(prover.serving.Backend).launchProofs(t.Context()), isAntigravity) {
				t.Error("a candidate spends a proof on Antigravity")
			}

			digest := prover.serving.ConfigurationDigest()
			capabilities, _ := domain.ProvableCapabilities(domain.BackendCordonedHostProcess)
			suite, err := domain.NewBackendConformance(domain.BackendConformanceInput{
				Backend: domain.BackendCordonedHostProcess, Outcome: domain.ConformancePassed,
				ConfigurationDigest: digest, ProvedAt: pauseEpoch, Capabilities: capabilities,
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := (StoreConformanceRecorder{Store: prover.live.Store, Host: domain.DaemonHostID}).
				RecordBackendConformance(t.Context(), suite); err != nil {
				t.Fatal(err)
			}
			for _, launch := range live {
				host, outcome := domain.DaemonHostID, error(nil)
				if isAntigravity(launch) {
					if !tc.recorded {
						continue
					}
					host, outcome = tc.host, tc.outcome
				}
				if err := RecordObservedAdapterConformance(t.Context(), prover.live.Store, launch.proof,
					provesEverything(t, launch), outcome, pauseEpoch); err != nil {
					t.Fatal(err)
				}
				prover.live.recordObservation(launch.key(), host, digest, digest)
				prover.live.recordStandingBinding(t.Context(), launch)
			}
			if tc.unapprove {
				storetest.SignInAntigravity(t, prover.live.Store, antigravityTestEnrollment, domain.DaemonHostID,
					cordon.NewAntigravityHome().Locator(), time.Now().UTC(), domain.AntigravityCallReview)
				if slices.ContainsFunc(prover.live.launchProofs(t.Context()), isAntigravity) {
					t.Fatal("the live proof runs an unapproved Antigravity launch")
				}
			}

			if confirmed, err := prover.confirm(t.Context(), pauseEpoch); !confirmed || err != nil {
				t.Errorf("confirm = %t, %v; want the update kept", confirmed, err)
			}
			unbound, err := prover.unconfirmed(t.Context())
			if withdrawn := slices.ContainsFunc(unbound, isAntigravity); err != nil || withdrawn != tc.withdrawn {
				t.Errorf("an unserved update withdraws the Antigravity proof = %t, %v; want %t", withdrawn, err, tc.withdrawn)
			}
		})
	}
}

func TestASettlingUpdateRaisesNoProofCard(t *testing.T) {
	t.Parallel()
	h := committedHost(t)
	trouble := testTrouble(h.store)
	setHostCondition(t, h.store, domain.DaemonHostID, domain.ExecutionHostProofNotCurrent, true)
	if err := trouble.converge(t.Context()); err != nil {
		t.Fatal(err)
	}
	h.requireNoCards()
	h.write(func(tx *store.WriteTx) error { return tx.SupersedeCordonAdoption(t.Context(), h.now.Add(-time.Minute)) })
	h.requireEnd(domain.CordonAdoptionSuperseded, domain.CordonAdoptionSettingsChanged)
	if err := trouble.converge(t.Context()); err != nil {
		t.Fatal(err)
	}
	if items := troubleItems(t, h.store); len(items) != 1 {
		t.Errorf("%d cards once the update ended, want one", len(items))
	}
}
