package credential_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/claudetoken"
	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/credential"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

func probeDigest(seed string) domain.Digest {
	return domain.Digest(contentaddr.Sum([]byte(seed)))
}

type probeRig struct {
	t          *testing.T
	st         *store.Store
	adapters   *enrollmentAdapters
	clock      time.Time
	setupToken map[string]func() (runnerio.SetupTokenIntegrity, error)
	codex      map[string]func() (credential.CodexStoreIntegrity, error)
	observed   []string
}

func newProbeRig(t *testing.T) *probeRig {
	t.Helper()
	st, adapters := openEnrollmentStore(t)
	return &probeRig{
		t: t, st: st, adapters: adapters, clock: enrollmentTestAt.Add(time.Hour),
		setupToken: map[string]func() (runnerio.SetupTokenIntegrity, error){},
		codex:      map[string]func() (credential.CodexStoreIntegrity, error){},
	}
}

func (r *probeRig) probe() credential.IntegrityProbe {
	return credential.IntegrityProbe{
		Store: r.st,
		ObserveSetupToken: func(_ context.Context, volume string) (runnerio.SetupTokenIntegrity, error) {
			r.observed = append(r.observed, volume)
			answer, ok := r.setupToken[volume]
			if !ok {
				r.t.Fatalf("unexpected setup-token observation of %q", volume)
			}
			return answer()
		},
		ObserveCodexStore: func(path string) (credential.CodexStoreIntegrity, error) {
			r.observed = append(r.observed, path)
			answer, ok := r.codex[path]
			if !ok {
				r.t.Fatalf("unexpected Codex observation of %q", path)
			}
			return answer()
		},
		Now: func() time.Time { return r.clock },
	}
}

func (r *probeRig) run() map[domain.ClientEnrollmentID]credential.IntegrityProbeResult {
	r.t.Helper()
	results, err := r.probe().Run(context.Background())
	if err != nil {
		r.t.Fatalf("probe pass = %v", err)
	}
	byEnrollment := map[domain.ClientEnrollmentID]credential.IntegrityProbeResult{}
	for _, result := range results {
		if _, dup := byEnrollment[result.EnrollmentID]; dup {
			r.t.Fatalf("enrollment %s reported twice", result.EnrollmentID)
		}
		byEnrollment[result.EnrollmentID] = result
	}
	return byEnrollment
}

func (r *probeRig) enrollClaude(id domain.AuthIdentityID, recorded domain.Digest) domain.ClientEnrollmentID {
	r.t.Helper()
	identity, bootstrap := claudeEnrollmentFixture(id, "acct-"+string(id))
	volume := string(id) + "-auth"
	identity.Interim.AuthStoreVolume = volume
	bootstrap.Binding.AuthStoreVolume = volume
	bootstrap.Binding.StoreManifestDigest = &recorded
	r.bootstrap(identity, bootstrap, nil)
	return bootstrap.Enrollment.ID
}

func (r *probeRig) enrollCodex(id domain.AuthIdentityID, path string, recorded domain.Digest) domain.ClientEnrollmentID {
	r.t.Helper()
	enrollmentID := domain.ClientEnrollmentID(string(id) + "/codex_cli")
	account := "acct-" + string(id)
	identity := domain.AuthIdentity{
		ID: id, Provider: "openai", AccountBinding: account, AuthStoreMutationLease: true,
		Enabled: true, CostOwner: "operator",
		Interim: domain.InterimClientFacts{
			AuthStoreVolume: path, RefreshStrategy: domain.RefreshOnDemand, SupportsReadOnlyAuthSnapshot: true,
		},
	}
	expiry := enrollmentTestAt.Add(24 * time.Hour)
	r.bootstrap(identity, runnerio.EnrollmentBootstrap{
		Enrollment: domain.ClientEnrollment{
			ID: enrollmentID, AuthIdentityID: id, HarnessClient: domain.HarnessClientCodexCLI,
			Route: "openai-subscription", AuthMethod: domain.AuthMethodOAuth,
			CredentialMode:  domain.CredentialSubscriptionContained,
			RefreshStrategy: domain.RefreshOnDemand, SupportsReadOnlyAuthSnapshot: true,
			AccountBinding: account,
		},
		Binding: domain.LeaseGenerationBinding{
			EnrollmentID: enrollmentID, AuthStoreVolume: path, StoreManifestDigest: new(recorded),
		},
	}, &expiry)
	return enrollmentID
}

func (r *probeRig) bootstrap(identity domain.AuthIdentity, bootstrap runnerio.EnrollmentBootstrap, expiry *time.Time) {
	r.t.Helper()
	ctx := context.Background()
	holder := domain.InvocationID("enroll-" + string(identity.ID))
	lease, err := r.adapters.Claude.Begin(ctx, identity, bootstrap, holder, enrollmentTestAt, enrollmentTestAt.Add(time.Minute))
	if err != nil {
		r.t.Fatal(err)
	}
	if _, err := r.adapters.Claude.AppendGeneration(ctx, domain.EnrollmentGeneration{
		EnrollmentID: bootstrap.Enrollment.ID, AuthStoreVolume: bootstrap.Binding.AuthStoreVolume,
		StoreManifestDigest: bootstrap.Binding.StoreManifestDigest, LeaseFence: lease.Fence,
		AccountBinding: identity.AccountBinding, TokenExpiry: expiry, RecordedAt: enrollmentTestAt,
	}, enrollmentTestAt); err != nil {
		r.t.Fatal(err)
	}
	if err := r.adapters.Leaser.Release(ctx, identity.ID, holder, lease.Fence, enrollmentTestAt); err != nil {
		r.t.Fatal(err)
	}
}

func (r *probeRig) appendGeneration(
	identity domain.AuthIdentityID, enrollment domain.ClientEnrollmentID, digest domain.Digest, at time.Time,
) error {
	ctx := context.Background()
	return r.st.WriteInternal(ctx, func(tx *store.InternalTx) error {
		current, err := tx.CurrentEnrollmentGeneration(ctx, enrollment)
		if err != nil {
			return err
		}
		holder := domain.InvocationID("re-enroll-" + string(identity))
		lease, err := tx.AcquireAuthStoreMutationLeaseBound(ctx, identity, holder, &domain.LeaseGenerationBinding{
			EnrollmentID: enrollment, AuthStoreVolume: current.AuthStoreVolume,
			StoreManifestDigest: current.StoreManifestDigest, Generation: current.Ordinal,
		}, at, at.Add(time.Minute))
		if err != nil {
			return err
		}
		if _, err := tx.AppendEnrollmentGeneration(ctx, domain.EnrollmentGeneration{
			EnrollmentID: enrollment, AuthStoreVolume: current.AuthStoreVolume,
			StoreManifestDigest: new(digest), LeaseFence: lease.Fence,
			AccountBinding: current.AccountBinding, TokenExpiry: current.TokenExpiry, RecordedAt: at,
		}, at); err != nil {
			return err
		}
		return tx.ReleaseAuthStoreMutationLease(ctx, identity, holder, lease.Fence, at)
	})
}

func (r *probeRig) marks(enrollment domain.ClientEnrollmentID, ordinal int) []domain.GenerationIntegrityMark {
	r.t.Helper()
	ctx := context.Background()
	var marks []domain.GenerationIntegrityMark
	if err := r.st.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		marks, err = tx.GenerationIntegrityMarks(ctx, enrollment, ordinal)
		return err
	}); err != nil {
		r.t.Fatal(err)
	}
	return marks
}

func findingsOf(marks []domain.GenerationIntegrityMark) []domain.CredentialIntegrityFinding {
	var findings []domain.CredentialIntegrityFinding
	for _, mark := range marks {
		findings = append(findings, mark.Finding)
	}
	return findings
}

func sameFindings(got []domain.GenerationIntegrityMark, want ...domain.CredentialIntegrityFinding) bool {
	findings := findingsOf(got)
	if len(findings) != len(want) {
		return false
	}
	for i := range want {
		if findings[i] != want[i] {
			return false
		}
	}
	return true
}

func TestIntegrityProbeLeavesIntactStoresUnmarked(t *testing.T) {
	t.Parallel()
	r := newProbeRig(t)
	tokenHash, tree := probeDigest("token bytes"), probeDigest("volume tree")
	added := r.enrollClaude("claude-added", tokenHash)
	adopted := r.enrollClaude("claude-adopted", tree)
	refreshed := r.enrollCodex("codex-main", "/codex/auth.json", probeDigest("before the refresh"))
	intact := func() (runnerio.SetupTokenIntegrity, error) {
		return runnerio.SetupTokenIntegrity{TokenDigest: tokenHash, TreeDigest: tree}, nil
	}
	r.setupToken["claude-added-auth"] = intact
	r.setupToken["claude-adopted-auth"] = intact
	r.codex["/codex/auth.json"] = func() (credential.CodexStoreIntegrity, error) {
		return credential.CodexStoreIntegrity{ContentDigest: probeDigest("after the refresh")}, nil
	}

	results := r.run()
	for _, id := range []domain.ClientEnrollmentID{added, adopted} {
		result := results[id]
		if result.Skipped != "" || !result.CorruptionChecked || len(result.Marks) != 0 || result.Ordinal != 1 {
			t.Errorf("%s = %+v, want checked, compared, and unmarked", id, result)
		}
		if marks := r.marks(id, 1); len(marks) != 0 {
			t.Errorf("%s carries marks %+v on an unchanged store", id, marks)
		}
	}
	codex := results[refreshed]
	if codex.Skipped != "" || codex.CorruptionChecked || len(codex.Marks) != 0 {
		t.Errorf("refreshed Codex store = %+v, want checked for length only and unmarked", codex)
	}
	if marks := r.marks(refreshed, 1); len(marks) != 0 {
		t.Errorf("refreshed Codex store carries marks %+v", marks)
	}
}

func TestIntegrityProbeMarksEachFinding(t *testing.T) {
	t.Parallel()
	r := newProbeRig(t)
	tokenHash, tree := probeDigest("token bytes"), probeDigest("volume tree")
	short := r.enrollClaude("claude-short", tokenHash)
	changed := r.enrollClaude("claude-changed", tree)
	cutOff := r.enrollCodex("codex-main", "/codex/auth.json", probeDigest("auth.json"))
	r.setupToken["claude-short-auth"] = func() (runnerio.SetupTokenIntegrity, error) {
		return runnerio.SetupTokenIntegrity{TokenDigest: tokenHash, TreeDigest: tree, Truncated: true}, nil
	}
	r.setupToken["claude-changed-auth"] = func() (runnerio.SetupTokenIntegrity, error) {
		return runnerio.SetupTokenIntegrity{
			TokenDigest: probeDigest("other bytes"), TreeDigest: probeDigest("other tree"),
		}, nil
	}
	r.codex["/codex/auth.json"] = func() (credential.CodexStoreIntegrity, error) {
		return credential.CodexStoreIntegrity{ContentDigest: probeDigest("auth.js"), Truncated: true}, nil
	}

	firstPass := r.clock
	results := r.run()
	want := map[domain.ClientEnrollmentID]domain.CredentialIntegrityFinding{
		short:   domain.CredentialIntegrityTruncation,
		changed: domain.CredentialIntegrityCorruption,
		cutOff:  domain.CredentialIntegrityTruncation,
	}
	for id, finding := range want {
		if result := results[id]; result.Skipped != "" || !sameFindings(result.Marks, finding) {
			t.Errorf("%s = %+v, want one %s mark", id, result, finding)
		}
		if marks := r.marks(id, 1); !sameFindings(marks, finding) || !marks[0].ObservedAt.Equal(firstPass) {
			t.Errorf("%s stored marks = %+v, want one %s mark observed at the pass", id, marks, finding)
		}
	}
	if results[cutOff].CorruptionChecked {
		t.Error("a refreshed store reported its corruption check as run")
	}

	r.clock = r.clock.Add(time.Hour)
	for id, finding := range want {
		result := r.run()[id]
		if !sameFindings(result.Marks, finding) || !result.Marks[0].ObservedAt.Equal(firstPass) {
			t.Errorf("%s repeat pass = %+v, want the first observation's mark", id, result)
		}
	}
}

func TestIntegrityProbeConfirmsCorruptionBeforeMarking(t *testing.T) {
	t.Parallel()
	type observation = func() (runnerio.SetupTokenIntegrity, error)
	recorded := probeDigest("volume tree")
	seen := func(tree string, truncated bool) observation {
		return func() (runnerio.SetupTokenIntegrity, error) {
			return runnerio.SetupTokenIntegrity{
				TokenDigest: probeDigest("token bytes"), TreeDigest: probeDigest(tree), Truncated: truncated,
			}, nil
		}
	}
	failure := func() (runnerio.SetupTokenIntegrity, error) {
		return runnerio.SetupTokenIntegrity{}, errors.New("observer failed")
	}
	absent := func() (runnerio.SetupTokenIntegrity, error) {
		return runnerio.SetupTokenIntegrity{}, runnerio.ErrCredentialStoreAbsent
	}
	const truncation, corruption = domain.CredentialIntegrityTruncation, domain.CredentialIntegrityCorruption
	cases := []struct {
		name         string
		observations []observation
		skipped      credential.IntegritySkipReason
		unconfirmed  bool
		marks        []domain.CredentialIntegrityFinding
	}{
		{
			name:         "intact store",
			observations: []observation{seen("volume tree", false)},
		},
		{
			name:         "truncated store with a matching digest",
			observations: []observation{seen("volume tree", true)},
			marks:        []domain.CredentialIntegrityFinding{truncation},
		},
		{
			name:         "one incomplete observation",
			observations: []observation{seen("partial tree", false), seen("volume tree", false)},
			unconfirmed:  true,
		},
		{
			name:         "two different incomplete observations",
			observations: []observation{seen("partial tree", false), seen("another partial tree", false)},
			unconfirmed:  true,
		},
		{
			name:         "truncated store, one incomplete observation",
			observations: []observation{seen("partial tree", true), seen("volume tree", true)},
			unconfirmed:  true,
			marks:        []domain.CredentialIntegrityFinding{truncation},
		},
		{
			name:         "length verdicts disagree",
			observations: []observation{seen("other tree", true), seen("other tree", false)},
			skipped:      credential.IntegritySkipObservationUnstable,
		},
		{
			name:         "second observation fails",
			observations: []observation{seen("other tree", true), failure},
			skipped:      credential.IntegritySkipObservationFailed,
		},
		{
			name:         "store gone by the second observation",
			observations: []observation{seen("other tree", true), absent},
			skipped:      credential.IntegritySkipStoreAbsent,
		},
		{
			name:         "reproduced change",
			observations: []observation{seen("other tree", false), seen("other tree", false)},
			marks:        []domain.CredentialIntegrityFinding{corruption},
		},
		{
			name:         "reproduced change on a truncated store",
			observations: []observation{seen("other tree", true), seen("other tree", true)},
			marks:        []domain.CredentialIntegrityFinding{truncation, corruption},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := newProbeRig(t)
			id := r.enrollClaude("claude-main", recorded)
			calls := 0
			r.setupToken["claude-main-auth"] = func() (runnerio.SetupTokenIntegrity, error) {
				if calls >= len(tc.observations) {
					t.Fatalf("observation %d, want at most %d", calls+1, len(tc.observations))
				}
				calls++
				return tc.observations[calls-1]()
			}
			result := r.run()[id]
			if calls != len(tc.observations) {
				t.Errorf("observed %d times, want %d", calls, len(tc.observations))
			}
			if result.Skipped != tc.skipped || result.CorruptionUnconfirmed != tc.unconfirmed {
				t.Errorf("skipped = %q (%v), corruption unconfirmed = %t, want %q and %t",
					result.Skipped, result.Err, result.CorruptionUnconfirmed, tc.skipped, tc.unconfirmed)
			}
			if result.CorruptionChecked != (tc.skipped == "" && !tc.unconfirmed) {
				t.Errorf("corruption checked = %t on %+v", result.CorruptionChecked, result)
			}
			stored, want := findingsOf(r.marks(id, 1)), slices.Clone(tc.marks)
			slices.Sort(stored)
			slices.Sort(want)
			if !slices.Equal(stored, want) || !sameFindings(result.Marks, tc.marks...) {
				t.Errorf("stored marks = %v, reported %+v, want %v", stored, result.Marks, tc.marks)
			}
		})
	}
}

func TestIntegrityProbeMarksBothFindingsOnOneGeneration(t *testing.T) {
	t.Parallel()
	r := newProbeRig(t)
	id := r.enrollClaude("claude-main", probeDigest("token bytes"))
	r.setupToken["claude-main-auth"] = func() (runnerio.SetupTokenIntegrity, error) {
		return runnerio.SetupTokenIntegrity{
			TokenDigest: probeDigest("tok"), TreeDigest: probeDigest("other tree"), Truncated: true,
		}, nil
	}
	r.run()
	if marks := r.marks(id, 1); !sameFindings(marks,
		domain.CredentialIntegrityCorruption, domain.CredentialIntegrityTruncation) {
		t.Errorf("marks = %+v, want corruption and truncation", marks)
	}
}

func TestIntegrityProbeNeverMarksAnUnobservedStore(t *testing.T) {
	t.Parallel()
	damaged := func() (runnerio.SetupTokenIntegrity, error) {
		return runnerio.SetupTokenIntegrity{
			TokenDigest: probeDigest("other bytes"), TreeDigest: probeDigest("other tree"), Truncated: true,
		}, nil
	}
	recorded := probeDigest("token bytes")
	const (
		identity = domain.AuthIdentityID("claude-main")
		volume   = "claude-main-auth"
	)

	t.Run("observation error", func(t *testing.T) {
		r := newProbeRig(t)
		id := r.enrollClaude(identity, recorded)
		cause := errors.New("runtime unavailable")
		r.setupToken[volume] = func() (runnerio.SetupTokenIntegrity, error) { return runnerio.SetupTokenIntegrity{}, cause }
		result := r.run()[id]
		if result.Skipped != credential.IntegritySkipObservationFailed || !errors.Is(result.Err, cause) {
			t.Errorf("result = %+v, want an observation_failed skip carrying its cause", result)
		}
		if marks := r.marks(id, 1); len(marks) != 0 {
			t.Errorf("an unobserved store was marked: %+v", marks)
		}
	})

	t.Run("absent store", func(t *testing.T) {
		r := newProbeRig(t)
		id := r.enrollClaude(identity, recorded)
		r.setupToken[volume] = func() (runnerio.SetupTokenIntegrity, error) {
			return runnerio.SetupTokenIntegrity{}, runnerio.ErrCredentialStoreAbsent
		}
		if result := r.run()[id]; result.Skipped != credential.IntegritySkipStoreAbsent || len(result.Marks) != 0 {
			t.Errorf("result = %+v, want a store_absent skip", result)
		}
		if marks := r.marks(id, 1); len(marks) != 0 {
			t.Errorf("an absent store was marked: %+v", marks)
		}
	})

	t.Run("live mutation lease", func(t *testing.T) {
		r := newProbeRig(t)
		id := r.enrollClaude(identity, recorded)
		r.setupToken[volume] = damaged
		ctx := context.Background()
		lease, err := r.adapters.Leaser.Acquire(ctx, identity, "refresh-in-flight", r.clock, r.clock.Add(time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		result := r.run()[id]
		if result.Skipped != credential.IntegritySkipMutationLeaseLive || len(r.observed) != 0 {
			t.Errorf("result = %+v after %d observations, want a mutation_lease_live skip and no read",
				result, len(r.observed))
		}
		current, err := r.adapters.Leaser.Get(ctx, identity)
		if err != nil || current.Holder != lease.Holder || current.Fence != lease.Fence || !current.HeldAt(r.clock) {
			t.Errorf("mutation lease after the pass = %+v, %v; want the mutator's own", current, err)
		}
		if marks := r.marks(id, 1); len(marks) != 0 {
			t.Errorf("a store under a live mutation lease was marked: %+v", marks)
		}
	})

	t.Run("read hold ended during the observation", func(t *testing.T) {
		r := newProbeRig(t)
		id := r.enrollClaude(identity, recorded)
		r.setupToken[volume] = func() (runnerio.SetupTokenIntegrity, error) {
			r.clock = r.clock.Add(credential.DefaultIntegrityProbeHold)
			return damaged()
		}
		if result := r.run()[id]; result.Skipped != credential.IntegritySkipReadHoldEnded {
			t.Errorf("result = %+v, want a read_hold_ended skip", result)
		}
		if marks := r.marks(id, 1); len(marks) != 0 {
			t.Errorf("an observation that outlived its hold marked: %+v", marks)
		}
	})

	t.Run("generation changed during the observation", func(t *testing.T) {
		r := newProbeRig(t)
		id := r.enrollClaude(identity, recorded)
		r.setupToken[volume] = func() (runnerio.SetupTokenIntegrity, error) {
			ahead := r.clock.Add(2 * credential.DefaultIntegrityProbeHold)
			if err := r.appendGeneration(identity, id, probeDigest("re-enrolled"), ahead); err != nil {
				t.Fatal(err)
			}
			return damaged()
		}
		result := r.run()[id]
		if result.Skipped != credential.IntegritySkipGenerationChanged || result.Ordinal != 1 {
			t.Errorf("result = %+v, want a generation_changed skip of generation 1", result)
		}
		for ordinal := 1; ordinal <= 2; ordinal++ {
			if marks := r.marks(id, ordinal); len(marks) != 0 {
				t.Errorf("generation %d was marked from a superseded observation: %+v", ordinal, marks)
			}
		}
	})

	t.Run("one unobservable store does not stop the pass", func(t *testing.T) {
		r := newProbeRig(t)
		broken := r.enrollClaude("claude-a", recorded)
		checked := r.enrollClaude("claude-b", recorded)
		r.setupToken["claude-a-auth"] = func() (runnerio.SetupTokenIntegrity, error) {
			return runnerio.SetupTokenIntegrity{}, errors.New("runtime unavailable")
		}
		r.setupToken["claude-b-auth"] = damaged
		results := r.run()
		if results[broken].Skipped != credential.IntegritySkipObservationFailed {
			t.Errorf("unobservable store = %+v, want a skip", results[broken])
		}
		if results[checked].Skipped != "" || len(results[checked].Marks) != 2 {
			t.Errorf("the store after it = %+v, want it checked and marked", results[checked])
		}
	})
}

func TestIntegrityProbeReadsOnlyUnderTheReadHold(t *testing.T) {
	t.Parallel()
	r := newProbeRig(t)
	const identity = domain.AuthIdentityID("claude-main")
	recorded := probeDigest("token bytes")
	r.enrollClaude(identity, recorded)
	ctx := context.Background()
	acquireMutation := func() error {
		_, err := r.adapters.Leaser.Acquire(ctx, identity, "mutator", r.clock, r.clock.Add(time.Minute))
		return err
	}
	r.setupToken["claude-main-auth"] = func() (runnerio.SetupTokenIntegrity, error) {
		var held *store.ReadHeldError
		if err := acquireMutation(); !errors.As(err, &held) {
			t.Errorf("a mutation started during the observation: %v", err)
		}
		if lease, err := r.adapters.Leaser.Get(ctx, identity); err != nil || lease.HeldAt(r.clock) {
			t.Errorf("mutation lease during the observation = %+v, %v; want none live", lease, err)
		}
		return runnerio.SetupTokenIntegrity{TokenDigest: recorded}, nil
	}
	r.run()
	if len(r.observed) != 1 {
		t.Fatalf("observations = %v, want exactly one", r.observed)
	}
	if err := acquireMutation(); err != nil {
		t.Errorf("a mutation cannot start after the pass, so the hold was not released: %v", err)
	}
}

func TestIntegrityProbeSkipsAnEnrollmentWithNoGeneration(t *testing.T) {
	t.Parallel()
	r := newProbeRig(t)
	identity, bootstrap := claudeEnrollmentFixture("claude-main", "acct-claude-main")
	ctx := context.Background()
	lease, err := r.adapters.Claude.Begin(ctx, identity, bootstrap, "enroll", enrollmentTestAt, enrollmentTestAt.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if err := r.adapters.Leaser.Release(ctx, identity.ID, "enroll", lease.Fence, enrollmentTestAt); err != nil {
		t.Fatal(err)
	}
	if results := r.run(); len(results) != 0 || len(r.observed) != 0 {
		t.Errorf("results = %+v after %d observations, want neither", results, len(r.observed))
	}
}

func TestIntegrityProbeCancelsAnObserverThatOutlivesTheHold(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newProbeRig(t)
		id := r.enrollClaude("claude-main", probeDigest("token bytes"))
		probe := r.probe()
		probe.HoldDuration = 30 * time.Second
		start := time.Now()
		probe.Now = func() time.Time { return r.clock.Add(time.Since(start)) }
		probe.ObserveSetupToken = func(ctx context.Context, _ string) (runnerio.SetupTokenIntegrity, error) {
			<-ctx.Done()
			return runnerio.SetupTokenIntegrity{}, ctx.Err()
		}
		results, err := probe.Run(context.Background())
		if err != nil || len(results) != 1 {
			t.Fatalf("pass = %+v, %v", results, err)
		}
		if results[0].Skipped != credential.IntegritySkipObservationFailed ||
			!errors.Is(results[0].Err, context.DeadlineExceeded) {
			t.Errorf("result = %+v, want the observation cancelled at the deadline", results[0])
		}
		if waited := time.Since(start); waited != 30*time.Second {
			t.Errorf("the observer ran %s, want it cancelled at the 30s hold window", waited)
		}
		if marks := r.marks(id, 1); len(marks) != 0 {
			t.Errorf("a cancelled observation marked: %+v", marks)
		}
	})
}

func TestIntegrityProbeRequiresItsDependencies(t *testing.T) {
	t.Parallel()
	r := newProbeRig(t)
	probe := r.probe()
	probe.ObserveCodexStore = nil
	if _, err := probe.Run(context.Background()); err == nil {
		t.Error("a probe with no Codex observation ran")
	}
	probe = r.probe()
	probe.HoldDuration = -time.Second
	if _, err := probe.Run(context.Background()); err == nil {
		t.Error("a probe with a negative hold ran")
	}
}

func TestIntegrityProbeChecksAntigravitySignIn(t *testing.T) {
	t.Parallel()
	const (
		identity = domain.AuthIdentityID("agy-main")
		volume   = "agy-main-home"
	)
	inconclusive := errors.New("sign-in check inconclusive")
	cause := errors.New("runtime unavailable")
	tests := []struct {
		name          string
		hook          func() (credential.AntigravitySignIn, error)
		wantSkip      credential.IntegritySkipReason
		wantErr       error
		wantChecked   bool
		wantSignedOut bool
	}{
		{name: "check off", wantSkip: credential.IntegritySkipSignInCheckOff},
		{
			name:        "signed in",
			hook:        func() (credential.AntigravitySignIn, error) { return credential.AntigravitySignedIn, nil },
			wantChecked: true,
		},
		{
			name:        "signed out",
			hook:        func() (credential.AntigravitySignIn, error) { return credential.AntigravitySignedOut, nil },
			wantChecked: true, wantSignedOut: true,
		},
		{
			name:     "inconclusive",
			hook:     func() (credential.AntigravitySignIn, error) { return "", inconclusive },
			wantSkip: credential.IntegritySkipObservationFailed, wantErr: inconclusive,
		},
		{
			name:     "check error",
			hook:     func() (credential.AntigravitySignIn, error) { return "", cause },
			wantSkip: credential.IntegritySkipObservationFailed, wantErr: cause,
		},
		{
			name:     "zero answer",
			hook:     func() (credential.AntigravitySignIn, error) { return "", nil },
			wantSkip: credential.IntegritySkipObservationFailed,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := newProbeRig(t)
			id := r.enrollAntigravity(identity, volume)
			probe := r.probe()
			if tt.hook != nil {
				probe.CheckAntigravitySignIn = func(_ context.Context, got string) (credential.AntigravitySignIn, error) {
					r.observed = append(r.observed, got)
					return tt.hook()
				}
			}
			results, err := probe.Run(context.Background())
			if err != nil {
				t.Fatalf("probe pass = %v", err)
			}
			if len(results) != 1 || results[0].EnrollmentID != id {
				t.Fatalf("results = %+v, want one for %s", results, id)
			}
			result := results[0]
			if result.Skipped != tt.wantSkip || result.SignInChecked != tt.wantChecked ||
				result.SignedOut != tt.wantSignedOut || len(result.Marks) != 0 {
				t.Errorf("result = %+v, want skip %q, checked %v, signed out %v, no marks",
					result, tt.wantSkip, tt.wantChecked, tt.wantSignedOut)
			}
			lapse, lapseErr := r.signInLapse(id, 1)
			if recorded := lapseErr == nil; recorded != tt.wantSignedOut ||
				(recorded && !lapse.ObservedAt.Equal(r.clock)) || (!recorded && !errors.Is(lapseErr, store.ErrNotFound)) {
				t.Errorf("lapse = %+v, %v, want recorded %v", lapse, lapseErr, tt.wantSignedOut)
			}
			if tt.wantErr != nil && !errors.Is(result.Err, tt.wantErr) {
				t.Errorf("result error = %v, want %v", result.Err, tt.wantErr)
			}
			if tt.hook != nil && !slices.Equal(r.observed, []string{volume}) {
				t.Errorf("checked %v, want only the home %q", r.observed, volume)
			}
		})
	}

	t.Run("live sign-in lease", func(t *testing.T) {
		r := newProbeRig(t)
		id := r.enrollAntigravity(identity, volume)
		if err := r.st.WriteInternal(context.Background(), func(tx *store.InternalTx) error {
			_, err := tx.AcquireCLIHeldHomeLease(context.Background(), id, domain.DaemonHostID, volume,
				"re-sign-in", r.clock, r.clock.Add(time.Minute))
			return err
		}); err != nil {
			t.Fatal(err)
		}
		probe := r.probe()
		probe.CheckAntigravitySignIn = func(context.Context, string) (credential.AntigravitySignIn, error) {
			t.Error("the sign-in check ran during a sign-in")
			return credential.AntigravitySignedIn, nil
		}
		results, err := probe.Run(context.Background())
		if err != nil {
			t.Fatalf("probe pass = %v", err)
		}
		if len(results) != 1 || results[0].EnrollmentID != id ||
			results[0].Skipped != credential.IntegritySkipMutationLeaseLive {
			t.Errorf("results = %+v, want a mutation_lease_live skip", results)
		}
	})

	t.Run("another host's sign-in", func(t *testing.T) {
		r := newProbeRig(t)
		id := r.enrollAntigravity(identity, volume)
		const other = domain.ExecutionHostID("studio")
		account := "runner"
		if err := r.st.Write(context.Background(), func(tx *store.WriteTx) error {
			return tx.AddExecutionHost(context.Background(), domain.ExecutionHost{
				ID: other, Name: "Studio", RunAccount: domain.HostRunAccount{Name: &account},
				Reach:      &domain.HostReach{Address: "studio.local", HostKey: "ssh-ed25519 AAAAstudio"},
				Conditions: []domain.HostObservedCondition{},
			})
		}); err != nil {
			t.Fatal(err)
		}
		storetest.SignInAntigravity(t, r.st, id, other, "studio-home", r.clock, domain.AntigravityCallReview)
		probe := r.probe()
		probe.CheckAntigravitySignIn = func(_ context.Context, got string) (credential.AntigravitySignIn, error) {
			r.observed = append(r.observed, got)
			return credential.AntigravitySignedOut, nil
		}
		results, err := probe.Run(context.Background())
		if err != nil || len(results) != 2 {
			t.Fatalf("pass = %+v, %v, want one result per host", results, err)
		}
		if got := results[0]; got.ExecutionHostID != domain.DaemonHostID || !got.SignedOut {
			t.Errorf("daemon host result = %+v, want signed out", got)
		}
		if got := results[1]; got.ExecutionHostID != other || got.Ordinal != 2 ||
			got.Skipped != credential.IntegritySkipOtherHost || got.SignInChecked {
			t.Errorf("studio result = %+v, want an other_host skip", got)
		}
		if !slices.Equal(r.observed, []string{volume}) {
			t.Errorf("checked %v, want only the daemon host's home", r.observed)
		}
		if _, err := r.signInLapse(id, 2); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("studio's lapse = %v, want ErrNotFound", err)
		}
	})
}

func (r *probeRig) signInLapse(id domain.ClientEnrollmentID, generation int) (domain.SignInLapse, error) {
	r.t.Helper()
	ctx := context.Background()
	var lapse domain.SignInLapse
	err := r.st.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		lapse, err = tx.GetSignInLapse(ctx, id, generation)
		return err
	})
	return lapse, err
}

func TestIntegrityProbeDiscardsASignInAnswerNoLongerUnderItsHold(t *testing.T) {
	t.Parallel()
	const (
		identity = domain.AuthIdentityID("agy-main")
		volume   = "agy-main-home"
	)
	for name, tc := range map[string]struct {
		during func(*probeRig, domain.ClientEnrollmentID)
		want   credential.IntegritySkipReason
	}{
		"hold ended": {
			during: func(r *probeRig, _ domain.ClientEnrollmentID) {
				r.clock = r.clock.Add(credential.DefaultIntegrityProbeHold)
			},
			want: credential.IntegritySkipReadHoldEnded,
		},
		"generation changed": {
			during: func(r *probeRig, id domain.ClientEnrollmentID) {
				storetest.SignInAntigravity(
					t, r.st, id, domain.DaemonHostID, volume, r.clock.Add(2*credential.DefaultIntegrityProbeHold))
			},
			want: credential.IntegritySkipGenerationChanged,
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newProbeRig(t)
			id := r.enrollAntigravity(identity, volume)
			probe := r.probe()
			probe.CheckAntigravitySignIn = func(context.Context, string) (credential.AntigravitySignIn, error) {
				tc.during(r, id)
				return credential.AntigravitySignedOut, nil
			}
			results, err := probe.Run(context.Background())
			if err != nil || len(results) != 1 {
				t.Fatalf("pass = %+v, %v", results, err)
			}
			if got := results[0]; got.Skipped != tc.want || got.SignInChecked || got.SignedOut {
				t.Errorf("result = %+v, want a %s skip with no answer", got, tc.want)
			}
			for _, generation := range []int{1, 2} {
				if _, err := r.signInLapse(id, generation); !errors.Is(err, store.ErrNotFound) {
					t.Errorf("a discarded answer recorded a lapse on generation %d: %v", generation, err)
				}
			}
		})
	}
}

func TestIntegrityProbeReleasesItsHoldWhenTheCallerCancels(t *testing.T) {
	t.Parallel()
	r := newProbeRig(t)
	r.enrollClaude("claude-main", probeDigest("token bytes"))
	ctx, cancel := context.WithCancel(context.Background())
	r.setupToken["claude-main-auth"] = func() (runnerio.SetupTokenIntegrity, error) {
		cancel()
		return runnerio.SetupTokenIntegrity{TokenDigest: probeDigest("token bytes")}, nil
	}
	if _, err := r.probe().Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
		t.Fatalf("pass = %v", err)
	}
	if _, err := r.adapters.Leaser.Acquire(
		context.Background(), "claude-main", "mutator", r.clock, r.clock.Add(time.Minute),
	); err != nil {
		t.Errorf("a cancelled pass kept its hold: %v", err)
	}
}

func TestIntegrityProbePassesOnOneIdentityEachTakeTheirOwnHold(t *testing.T) {
	t.Parallel()
	r := newProbeRig(t)
	tokenHash := probeDigest("token bytes")
	id := r.enrollClaude("claude-main", tokenHash)
	intact := func() (runnerio.SetupTokenIntegrity, error) {
		return runnerio.SetupTokenIntegrity{TokenDigest: tokenHash}, nil
	}
	nested := false
	r.setupToken["claude-main-auth"] = func() (runnerio.SetupTokenIntegrity, error) {
		if !nested {
			nested = true
			if result := r.run()[id]; result.Skipped != "" || !result.CorruptionChecked {
				t.Errorf("a pass beside another = %+v, want it checked", result)
			}
		}
		return intact()
	}
	if result := r.run()[id]; result.Skipped != "" || !result.CorruptionChecked {
		t.Errorf("a pass whose neighbour finished first = %+v, want it checked", result)
	}
}

func TestIntegrityProbeChecksMatchingHostEntryWithoutVolumeObservation(t *testing.T) {
	t.Parallel()
	tokenBytes := []byte(readSentinelToken)
	tokenHash := domain.Digest(contentaddr.Sum(tokenBytes))
	tree := probeDigest("volume tree")
	for name, recorded := range map[string]domain.Digest{"auth add": tokenHash, "auth adopt": tree} {
		t.Run(name, func(t *testing.T) {
			r := newProbeRig(t)
			id := r.enrollClaude("claude-main", recorded)
			hostTokens, err := claudetoken.Open(filepath.Join(t.TempDir(), "claude-tokens"))
			if err != nil {
				t.Fatal(err)
			}
			if err := hostTokens.Write("claude-main-auth", tokenBytes, []domain.Digest{tokenHash, tree}); err != nil {
				t.Fatal(err)
			}
			probe := r.probe()
			probe.HostTokens = hostTokens
			results, err := probe.Run(context.Background())
			if err != nil || len(results) != 1 {
				t.Fatalf("probe pass = %+v, %v", results, err)
			}
			if result := results[0]; result.EnrollmentID != id || result.Skipped != "" ||
				!result.CorruptionChecked || len(result.Marks) != 0 {
				t.Errorf("result = %+v, want checked and unmarked", result)
			}
			if len(r.observed) != 0 {
				t.Errorf("volume observations = %v, want none when host entry matches", r.observed)
			}
		})
	}
}

func TestIntegrityProbeFallsBackToVolumeForNonMatchingAndDamagedHostEntries(t *testing.T) {
	t.Parallel()
	tokenBytes := []byte(readSentinelToken)
	tokenHash := domain.Digest(contentaddr.Sum(tokenBytes))
	tree := probeDigest("volume tree")
	staleBytes := []byte("sk-ant-" + "oat-STALE-PROBE-0123456789abcdefghijklmnopqrstuv")

	for _, tc := range []struct {
		name    string
		prepare func(t *testing.T, dir string, hostTokens *claudetoken.Store)
	}{
		{
			name: "not matching",
			prepare: func(t *testing.T, _ string, hostTokens *claudetoken.Store) {
				if err := hostTokens.Write("claude-main-auth", staleBytes, []domain.Digest{probeDigest("other tree")}); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "damaged",
			prepare: func(t *testing.T, dir string, hostTokens *claudetoken.Store) {
				if err := hostTokens.Write("claude-main-auth", tokenBytes, []domain.Digest{tree}); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "claude-main-auth.token"), staleBytes, 0o600); err != nil {
					t.Fatal(err)
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newProbeRig(t)
			id := r.enrollClaude("claude-main", tokenHash)
			r.setupToken["claude-main-auth"] = func() (runnerio.SetupTokenIntegrity, error) {
				return runnerio.SetupTokenIntegrity{TokenDigest: tokenHash, TreeDigest: tree}, nil
			}
			dir := filepath.Join(t.TempDir(), "claude-tokens")
			hostTokens, err := claudetoken.Open(dir)
			if err != nil {
				t.Fatal(err)
			}
			tc.prepare(t, dir, hostTokens)

			probe := r.probe()
			probe.HostTokens = hostTokens
			results, err := probe.Run(context.Background())
			if err != nil || len(results) != 1 {
				t.Fatalf("probe pass = %+v, %v", results, err)
			}
			if result := results[0]; result.EnrollmentID != id || result.Skipped != "" ||
				!result.CorruptionChecked || len(result.Marks) != 0 {
				t.Errorf("result = %+v, want checked via volume and unmarked", result)
			}
			if !slices.Equal(r.observed, []string{"claude-main-auth"}) {
				t.Errorf("observed = %v, want volume fallback", r.observed)
			}
			if entry, err := hostTokens.Read("claude-main-auth"); err == nil && entry.Matches(tokenHash) {
				t.Error("integrity probe wrote to the host store")
			}
		})
	}
}

func TestIntegrityProbeJudgesTheHostEntryAloneWhenTheVolumeIsAbsent(t *testing.T) {
	t.Parallel()
	const volume = "claude-main-auth"
	tokenBytes := []byte(readSentinelToken)
	recorded := domain.Digest(contentaddr.Sum(tokenBytes))
	write := func(t *testing.T, dir string, token []byte) {
		t.Helper()
		hostTokens, err := claudetoken.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		if err := hostTokens.Write(volume, token, nil); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name    string
		prepare func(t *testing.T, dir string)
		skipped credential.IntegritySkipReason
		corrupt bool
	}{
		{name: "damaged", corrupt: true, prepare: func(t *testing.T, dir string) {
			write(t, dir, tokenBytes)
			if err := os.WriteFile(filepath.Join(dir, volume+".token"), []byte("other bytes"), 0o600); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "not matching", corrupt: true, prepare: func(t *testing.T, dir string) {
			write(t, dir, []byte("sk-ant-"+"oat-STALE-PROBE-0123456789abcdefghijklmnopqrstuv"))
		}},
		{name: "absent", skipped: credential.IntegritySkipStoreAbsent, prepare: func(*testing.T, string) {}},
		{name: "unreadable", skipped: credential.IntegritySkipObservationFailed, prepare: func(t *testing.T, dir string) {
			write(t, dir, tokenBytes)
			if err := os.Chmod(filepath.Join(dir, volume+".token"), 0o644); err != nil { //nolint:gosec // the store must refuse this mode
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newProbeRig(t)
			id := r.enrollClaude("claude-main", recorded)
			r.setupToken[volume] = func() (runnerio.SetupTokenIntegrity, error) {
				return runnerio.SetupTokenIntegrity{}, runnerio.ErrCredentialStoreAbsent
			}
			dir := filepath.Join(t.TempDir(), "claude-tokens")
			tc.prepare(t, dir)
			hostTokens, err := claudetoken.OpenReadOnly(dir)
			if err != nil {
				t.Fatal(err)
			}
			probe := r.probe()
			probe.HostTokens = hostTokens
			results, err := probe.Run(context.Background())
			if err != nil || len(results) != 1 {
				t.Fatalf("probe pass = %+v, %v", results, err)
			}
			var want []domain.CredentialIntegrityFinding
			if tc.corrupt {
				want = []domain.CredentialIntegrityFinding{domain.CredentialIntegrityCorruption}
			}
			if results[0].Skipped != tc.skipped || !sameFindings(r.marks(id, 1), want...) {
				t.Errorf("result = %+v, want skip %q and corruption %v", results[0], tc.skipped, tc.corrupt)
			}
		})
	}
}

func (r *probeRig) enrollAntigravity(id domain.AuthIdentityID, volume string) domain.ClientEnrollmentID {
	r.t.Helper()
	identity, bootstrap := antigravityEnrollmentFixture(id, volume)
	ctx := context.Background()
	if err := r.st.Write(ctx, func(tx *store.WriteTx) error {
		if err := tx.RecordAuthIdentity(ctx, identity, enrollmentTestAt); err != nil {
			return err
		}
		return tx.RecordClientEnrollment(ctx, bootstrap.Enrollment, enrollmentTestAt)
	}); err != nil {
		r.t.Fatal(err)
	}
	storetest.SignInAntigravity(r.t, r.st, bootstrap.Enrollment.ID, domain.DaemonHostID, volume, enrollmentTestAt)
	return bootstrap.Enrollment.ID
}

func antigravityEnrollmentFixture(id domain.AuthIdentityID, volume string) (domain.AuthIdentity, runnerio.EnrollmentBootstrap) {
	enrollmentID := domain.ClientEnrollmentID(string(id) + "/antigravity_cli")
	account := "acct-" + string(id)
	return domain.AuthIdentity{
		ID: id, Provider: domain.AuthProviderGoogle, AccountBinding: account,
		AuthStoreMutationLease: true, Enabled: true, CostOwner: "operator",
	}, runnerio.EnrollmentBootstrap{
		Enrollment: domain.ClientEnrollment{
			ID: enrollmentID, AuthIdentityID: id, HarnessClient: domain.HarnessClientAntigravityCLI,
			Route: "google_antigravity", AuthMethod: domain.AuthMethodCLIHeld,
			CredentialMode:  domain.CredentialSubscriptionContained,
			RefreshStrategy: domain.RefreshExternal, SupportsReadOnlyAuthSnapshot: true,
			AccountBinding: account,
		},
		Binding: domain.LeaseGenerationBinding{EnrollmentID: enrollmentID, AuthStoreVolume: volume},
	}
}
