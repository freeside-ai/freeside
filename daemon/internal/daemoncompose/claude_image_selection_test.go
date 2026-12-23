package daemoncompose

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	osexec "os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

const (
	selectorRepo         = "owner/repo"
	selectorRepositoryID = int64(42)
)

var selectorBase = strings.Repeat("b", 40)

type fakeWard struct {
	mu      sync.Mutex
	tracked map[string]bool
	retired []domain.ImageRef
}

func newFakeWard(proven ...domain.ImageRef) *fakeWard {
	w := &fakeWard{tracked: map[string]bool{}}
	for _, image := range proven {
		w.tracked[string(image)] = true
	}
	return w
}

func (w *fakeWard) publish(image domain.ImageRef, proved bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.tracked[string(image)] = proved
}

func (w *fakeWard) ProvenImages() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	var images []string
	for image, published := range w.tracked {
		if published {
			images = append(images, image)
		}
	}
	slices.Sort(images)
	return images
}

func (w *fakeWard) TrackedImages() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Sorted(maps.Keys(w.tracked))
}

func (w *fakeWard) ConfigurationDigestFor(image string) domain.Digest {
	sum := sha256.Sum256([]byte(image))
	return domain.Digest("sha256:" + hex.EncodeToString(sum[:]))
}

func (w *fakeWard) RestoreConformance(image string, _ domain.BackendConformance) error {
	w.publish(domain.ImageRef(image), true)
	return nil
}

func (w *fakeWard) retire(_ context.Context, image domain.ImageRef) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	delete(w.tracked, string(image))
	w.retired = append(w.retired, image)
	return nil
}

func (w *fakeWard) retiredImages() []domain.ImageRef {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.retired)
}

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func newFakeClock() *fakeClock {
	return &fakeClock{now: time.Date(2026, 10, 28, 9, 0, 0, 0, time.UTC)}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

type fakeSuite struct {
	ward    *fakeWard
	started chan domain.ImageRef
	results chan error

	mu     sync.Mutex
	proved []domain.ImageRef
}

func newFakeSuite(ward *fakeWard) *fakeSuite {
	return &fakeSuite{ward: ward, started: make(chan domain.ImageRef, 1), results: make(chan error)}
}

func (s *fakeSuite) prove(ctx context.Context, image domain.ImageRef) error {
	s.mu.Lock()
	s.proved = append(s.proved, image)
	s.mu.Unlock()
	s.ward.publish(image, false)
	s.started <- image
	select {
	case err, ok := <-s.results:
		if !ok {
			return errors.New("a pass the test did not expect")
		}
		s.ward.publish(image, err == nil)
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *fakeSuite) end(err error) domain.ImageRef {
	image := <-s.started
	s.results <- err
	return image
}

func (s *fakeSuite) passes() []domain.ImageRef {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.proved)
}

func testFollower(
	t *testing.T, ward *fakeWard, prove func(context.Context, domain.ImageRef) error, now func() time.Time,
	start domain.ImageRef,
) *conformanceFollower {
	t.Helper()
	follower := newConformanceFollower(followerConfig{
		Ledger: ward, Prove: prove, Retire: ward.retire, Start: start, Now: now,
		Logger: slog.New(slog.DiscardHandler),
	})
	t.Cleanup(func() { _ = follower.Close(context.Background()) })
	return follower
}

func refuseProof(t *testing.T) func(context.Context, domain.ImageRef) error {
	return func(_ context.Context, image domain.ImageRef) error {
		t.Errorf("a conformance pass ran for %s", image)
		return errors.New("unexpected pass")
	}
}

func unproved(err error) bool {
	return errors.Is(err, engine.ErrImageNotProved) && errors.Is(err, domain.ErrAdmissionConfigurationMismatch)
}

func recordConformance(t *testing.T, st *store.Store, ward *fakeWard, image domain.ImageRef, outcome domain.ConformanceOutcome) {
	t.Helper()
	in := domain.BackendConformanceInput{
		Backend: domain.BackendFreshVMReadOnlyVolumeHandoff, Outcome: outcome,
		ConfigurationDigest: ward.ConfigurationDigestFor(string(image)), ProvedAt: time.Now().UTC(),
	}
	if outcome == domain.ConformancePassed {
		in.Capabilities = domain.NewCapabilitySnapshot(
			domain.CapDetachableWorkspace, domain.CapPostExitExport, domain.CapReadOnlyRemount,
			domain.CapNetworklessExport, domain.CapEnforcedProviderEgress)
	}
	record, err := domain.NewBackendConformance(in)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.WriteInternal(t.Context(), func(tx *store.InternalTx) error {
		_, err := tx.RecordBackendConformance(t.Context(), domain.DaemonHostID, record)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

var errProofFixture = errors.New("the egress probe failed")

func testAdapterProofOverran() error {
	return fmt.Errorf("adapter proof ran out its budget on every subscription it ran on: %w",
		&adapterProofOverranError{elapsed: adapterProofBudget, err: errors.New("container start: signal: killed")})
}

func imageRefs(images []string) []domain.ImageRef {
	refs := make([]domain.ImageRef, 0, len(images))
	for _, image := range images {
		refs = append(refs, domain.ImageRef(image))
	}
	return refs
}

func (f *conformanceFollower) pendingFor(image domain.ImageRef) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.following == image
}

func TestStartClaudeConformance(t *testing.T) {
	t.Parallel()
	const retiredImage = domain.ImageRef("ghcr.io/owner/project@sha256:dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd")
	cfg := noImageClaudeConfig(ClaudeDriverConfig{
		Repo: selectorRepo, RepositoryID: selectorRepositoryID, OperatingMode: domain.ModeUnattended,
	})
	type row struct {
		image   domain.ImageRef
		outcome domain.ConformanceOutcome
	}
	for name, tc := range map[string]struct {
		mode           domain.OperatingMode
		rows           []row
		runConformance bool
		proveErr       error
		wantProven     []domain.ImageRef
		wantOverran    bool
		wantErr        error
	}{
		"a start that runs the suite proves only the agent base": {
			rows:           []row{{retiredImage, domain.ConformancePassed}},
			runConformance: true, wantProven: []domain.ImageRef{cfg.AgentBaseImage},
		},
		"a restoring start restores the agent base": {
			rows:       []row{{cfg.AgentBaseImage, domain.ConformancePassed}, {retiredImage, domain.ConformancePassed}},
			wantProven: []domain.ImageRef{cfg.AgentBaseImage},
		},
		"a project image's proof does not start an unattended daemon": {
			rows: []row{{retiredImage, domain.ConformancePassed}}, wantErr: errBackendConformanceUnavailable,
		},
		"a failed configuration is not restored": {
			rows: []row{
				{cfg.AgentBaseImage, domain.ConformancePassed}, {cfg.AgentBaseImage, domain.ConformanceFailed},
			},
			wantErr: errBackendConformanceUnavailable,
		},
		"a retired configuration is not restored": {
			rows: []row{
				{cfg.AgentBaseImage, domain.ConformancePassed}, {cfg.AgentBaseImage, domain.ConformanceSuperseded},
			},
			wantErr: errBackendConformanceUnavailable,
		},
		"an attended start needs no proof": {mode: domain.ModeAttendedDev},
		"a start whose adapter proof ran out its budget still starts": {
			runConformance: true, proveErr: testAdapterProofOverran(),
			wantProven: []domain.ImageRef{cfg.AgentBaseImage}, wantOverran: true,
		},
		"a start whose proof failed otherwise fails": {
			runConformance: true, proveErr: errProofFixture, wantErr: errProofFixture,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
			ward := newFakeWard()
			for _, r := range tc.rows {
				recordConformance(t, st, ward, r.image, r.outcome)
			}
			cfg := cfg
			cfg.RunConformance = tc.runConformance
			if tc.mode != "" {
				cfg.OperatingMode = tc.mode
			}
			var proved []domain.ImageRef
			start, overran, err := startClaudeConformance(t.Context(), st, ward, cfg,
				func(_ context.Context, image domain.ImageRef) error {
					proved = append(proved, image)
					ward.publish(image, true)
					return tc.proveErr
				}, slog.New(slog.DiscardHandler))
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("start = %v, want %v", err, tc.wantErr)
			}
			if tc.wantErr != nil {
				return
			}
			if start != cfg.AgentBaseImage || overran != tc.wantOverran {
				t.Fatalf("start = (%s, overran %t), want (%s, overran %t)", start, overran, cfg.AgentBaseImage, tc.wantOverran)
			}
			if got := imageRefs(ward.ProvenImages()); !slices.Equal(got, tc.wantProven) {
				t.Fatalf("proven images = %v, want %v", got, tc.wantProven)
			}
			if tc.runConformance != slices.Equal(proved, []domain.ImageRef{cfg.AgentBaseImage}) {
				t.Fatalf("start proved %v, want the agent base proved only with -run-conformance", proved)
			}
		})
	}
}

func TestAStartWithTheWardOffRunsNoWardCheck(t *testing.T) {
	t.Parallel()
	const (
		oldBuild = domain.Digest("sha256:1111111111111111111111111111111111111111111111111111111111111111")
		newBuild = domain.Digest("sha256:2222222222222222222222222222222222222222222222222222222222222222")
	)
	cfg := noImageClaudeConfig(ClaudeDriverConfig{
		Repo: selectorRepo, RepositoryID: selectorRepositoryID, OperatingMode: domain.ModeUnattended,
	})
	for name, tc := range map[string]struct {
		moved          []domain.ProjectID
		runConformance bool
		drainedBy      domain.Digest
		wantImage      domain.ImageRef
		wantDrained    bool
	}{
		"off, running the checks": {
			moved: []domain.ProjectID{cfg.ProjectID}, runConformance: true, drainedBy: oldBuild,
		},
		"off, under this build's own drain": {
			moved: []domain.ProjectID{cfg.ProjectID}, runConformance: true, drainedBy: newBuild, wantDrained: true,
		},
		"off, not running the checks": {
			moved: []domain.ProjectID{cfg.ProjectID}, drainedBy: oldBuild, wantDrained: true,
		},
		"in use until the project moves": {
			runConformance: true, drainedBy: oldBuild, wantImage: cfg.AgentBaseImage,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
			if _, err := (engine.UpdateDrain{Store: st, Build: tc.drainedBy, Now: time.Now}).Request(t.Context()); err != nil {
				t.Fatal(err)
			}
			ward := newFakeWard()
			recordConformance(t, st, ward, cfg.AgentBaseImage, domain.ConformancePassed)
			prove := refuseProof(t)
			if tc.wantImage != "" {
				prove = func(_ context.Context, image domain.ImageRef) error {
					ward.publish(image, true)
					return nil
				}
			}
			lift := func(ctx context.Context) error {
				return liftUpdateDrainAtStart(ctx, engine.UpdateDrain{Store: st, Build: newBuild, Now: time.Now},
					slog.New(slog.DiscardHandler))
			}
			cfg := cfg
			cfg.RunConformance = tc.runConformance
			use := testWardUse(t, st, movedAuthorities(tc.moved...), cfg.served()...)
			use.decideOff(t.Context())
			image, overran, err := startUnlessWardOff(t.Context(), use, cfg.RunConformance, lift,
				func() (domain.ImageRef, bool, error) {
					return startClaudeConformance(t.Context(), st, ward, cfg,
						liftThenProve(lift, prove), slog.New(slog.DiscardHandler))
				})
			if err != nil || image != tc.wantImage || overran {
				t.Fatalf("start = (%q, %t, %v), want image %q and no error", image, overran, err, tc.wantImage)
			}
			var wantProven []domain.ImageRef
			if tc.wantImage != "" {
				wantProven = []domain.ImageRef{tc.wantImage}
			}
			if got := imageRefs(ward.ProvenImages()); !slices.Equal(got, wantProven) {
				t.Fatalf("proven images = %v, want %v", got, wantProven)
			}
			if err := st.Read(t.Context(), func(tx *store.ReadTx) error {
				inForce, err := tx.UpdateDrainInForce(t.Context())
				if drained := inForce != nil; drained != tc.wantDrained {
					t.Errorf("drained after the start = %t, want %t", drained, tc.wantDrained)
				}
				return err
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestStartProofLiftsAPriorBuildsDrain(t *testing.T) {
	t.Parallel()
	const (
		oldBuild = domain.Digest("sha256:1111111111111111111111111111111111111111111111111111111111111111")
		newBuild = domain.Digest("sha256:2222222222222222222222222222222222222222222222222222222222222222")
	)
	cfg := noImageClaudeConfig(ClaudeDriverConfig{
		Repo: selectorRepo, RepositoryID: selectorRepositoryID, RunConformance: true,
		OperatingMode: domain.ModeUnattended,
	})
	for name, tc := range map[string]struct {
		drainedBy  domain.Digest
		proveErr   error
		wantErr    error
		wantRan    bool
		wantDrains bool
	}{
		"a proof passes once the prior build's drain lifts": {
			drainedBy: oldBuild, wantRan: true,
		},
		"a proof that fails on its merits fails the start": {
			drainedBy: oldBuild, proveErr: errProofFixture, wantErr: errProofFixture, wantRan: true,
		},
		"a drain this build requested still refuses the proof": {
			drainedBy: newBuild, wantErr: store.ErrUpdateDrainInForce, wantDrains: true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runner, _ := newWorkRunner(t, proofPassSize.MemoryMiB*proofPassVMs)
			st := runner.store
			if _, err := (engine.UpdateDrain{Store: st, Build: tc.drainedBy, Now: time.Now}).Request(t.Context()); err != nil {
				t.Fatal(err)
			}
			ward := newFakeWard()
			ran := false
			lift := func(ctx context.Context) error {
				return liftUpdateDrainAtStart(ctx, engine.UpdateDrain{Store: st, Build: newBuild, Now: time.Now},
					slog.New(slog.DiscardHandler))
			}
			prove := liftThenProve(lift, func(ctx context.Context, image domain.ImageRef) error {
				return runner.run(ctx, domain.RestartBlockerProofPass, passWork("start-proof"), false,
					func(context.Context) error {
						ran = true
						ward.publish(image, true)
						return tc.proveErr
					})
			})
			_, _, err := startClaudeConformance(t.Context(), st, ward, cfg, prove, slog.New(slog.DiscardHandler))
			switch {
			case tc.wantErr == nil && err != nil:
				t.Fatalf("start = %v, want it to succeed", err)
			case tc.wantErr != nil && !errors.Is(err, tc.wantErr):
				t.Fatalf("start = %v, want %v", err, tc.wantErr)
			case tc.proveErr != nil && store.NewWorkClosed(err):
				t.Fatalf("start = %v, a proof that failed on its merits reads as closed to new work", err)
			}
			if ran != tc.wantRan {
				t.Fatalf("proof ran = %t, want %t", ran, tc.wantRan)
			}
			var inForce *domain.UpdateDrainTransition
			if err := st.Read(t.Context(), func(tx *store.ReadTx) error {
				var err error
				inForce, err = tx.UpdateDrainInForce(t.Context())
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if (inForce != nil) != tc.wantDrains {
				t.Fatalf("drain in force = %+v, want in force %t", inForce, tc.wantDrains)
			}
		})
	}
}

func TestConformanceFollowerBacksOffFailedPasses(t *testing.T) {
	t.Parallel()
	image := "ghcr.io/owner/project@sha256:" + domain.ImageRef(strings.Repeat("d", 64))
	other := "ghcr.io/owner/project@sha256:" + domain.ImageRef(strings.Repeat("e", 64))
	ward := newFakeWard()
	clock := newFakeClock()
	suite := newFakeSuite(ward)
	follower := testFollower(t, ward, suite.prove, clock.Now, "")
	failure := errors.New("the VM did not start")

	follower.request(image)
	suite.end(failure)
	follower.wg.Wait()
	for i, wait := range []time.Duration{
		5 * time.Minute, 10 * time.Minute, 20 * time.Minute, 40 * time.Minute, time.Hour, time.Hour,
	} {
		clock.advance(wait - time.Nanosecond)
		follower.request(image)
		if follower.pendingFor(image) {
			t.Fatalf("after %d failures a retry started before %s", i+1, wait)
		}
		clock.advance(time.Nanosecond)
		follower.request(image)
		if !follower.pendingFor(image) {
			t.Fatalf("after %d failures no retry started at %s", i+1, wait)
		}
		suite.end(failure)
		follower.wg.Wait()
	}

	follower.request(other)
	if !follower.pendingFor(other) {
		t.Fatal("another image's backoff delayed this image's pass")
	}
	suite.end(failure)
	follower.wg.Wait()

	clock.advance(time.Hour)
	follower.request(image)
	suite.end(nil)
	follower.wg.Wait()
	clock.advance(24 * time.Hour)
	before := len(suite.passes())
	follower.request(image)
	follower.wg.Wait()
	if len(suite.passes()) != before {
		t.Fatal("a proved image was proved again")
	}
	if !follower.failedFor(other) || follower.failedFor(image) {
		t.Fatal("a success cleared another image's failure, or kept its own")
	}

	clock.advance(followerRetryBackoff)
	image2 := "ghcr.io/owner/project@sha256:" + domain.ImageRef(strings.Repeat("9", 64))
	follower.request(image2)
	suite.end(failure)
	follower.wg.Wait()
	follower.request(image2)
	if follower.pendingFor(image2) {
		t.Fatalf("no backoff after a first failure")
	}
}

func TestConformanceFollowerPassSkipsAfterAScheduledProof(t *testing.T) {
	t.Parallel()
	image := "ghcr.io/owner/project@sha256:" + domain.ImageRef(strings.Repeat("d", 64))
	ward := newFakeWard(image)
	suite := newFakeSuite(ward)
	follower := testFollower(t, ward, suite.prove, time.Now, image)

	scheduled := make(chan error, 1)
	go func() { scheduled <- follower.runScheduled(t.Context()) }()
	<-suite.started
	follower.request(image)
	if !follower.pendingFor(image) {
		t.Fatal("the pass did not queue behind the scheduled pass")
	}
	suite.results <- nil
	close(suite.results)
	if err := <-scheduled; err != nil {
		t.Fatalf("scheduled pass = %v, want it to succeed", err)
	}
	follower.wg.Wait()
	if passes := suite.passes(); len(passes) != 1 {
		t.Fatalf("passes = %v, want the scheduled one only", passes)
	}
}

func TestConformanceFollowerStopsOnClose(t *testing.T) {
	t.Parallel()
	image := "ghcr.io/owner/project@sha256:" + domain.ImageRef(strings.Repeat("d", 64))
	started := make(chan struct{})
	follower := newConformanceFollower(followerConfig{
		Ledger: newFakeWard(),
		Prove: func(ctx context.Context, _ domain.ImageRef) error {
			close(started)
			<-ctx.Done()
			return ctx.Err()
		},
		Now: time.Now, Logger: slog.New(slog.DiscardHandler),
	})
	follower.request(image)
	<-started
	if err := follower.Close(t.Context()); err != nil {
		t.Fatalf("Close = %v, want the pass cancelled and awaited", err)
	}
	if follower.failedFor(image) {
		t.Fatal("the cancelled pass was remembered as a failure")
	}
	next := "ghcr.io/owner/project@sha256:" + domain.ImageRef(strings.Repeat("e", 64))
	follower.request(next)
	if follower.pendingFor(next) {
		t.Fatal("a closed follower started a pass")
	}
}

func TestConformanceFollowerRetriesAnOverranAdapterProof(t *testing.T) {
	t.Parallel()
	image := "ghcr.io/owner/project@sha256:" + domain.ImageRef(strings.Repeat("d", 64))
	other := "ghcr.io/owner/project@sha256:" + domain.ImageRef(strings.Repeat("e", 64))
	type retries struct {
		mu          sync.Mutex
		start       time.Time
		want        domain.ImageRef
		ran         []time.Duration
		results     []error
		afterProofs int
	}
	compose := func(t *testing.T, ward *fakeWard, prove func(context.Context, domain.ImageRef) error, r *retries) *conformanceFollower {
		r.start = time.Now()
		follower := newConformanceFollower(followerConfig{
			Ledger: ward, Prove: prove, Retire: ward.retire, Start: image, Now: time.Now,
			Logger: slog.New(slog.DiscardHandler),
			ProveAdapter: func(_ context.Context, got domain.ImageRef) error {
				r.mu.Lock()
				defer r.mu.Unlock()
				want := cmp.Or(r.want, image)
				if got != want {
					t.Errorf("retried the adapter proof in %s, want %s", got, want)
				}
				r.ran = append(r.ran, time.Since(r.start))
				if len(r.results) == 0 {
					return testAdapterProofOverran()
				}
				result := r.results[0]
				r.results = r.results[1:]
				return result
			},
			AfterProof: func(context.Context) {
				r.mu.Lock()
				defer r.mu.Unlock()
				r.afterProofs++
			},
		})
		t.Cleanup(func() { _ = follower.Close(context.Background()) })
		return follower
	}
	check := func(t *testing.T, r *retries, wantRan []time.Duration, wantAfterProofs int) {
		t.Helper()
		r.mu.Lock()
		defer r.mu.Unlock()
		if !slices.Equal(r.ran, wantRan) || r.afterProofs != wantAfterProofs {
			t.Fatalf("retries ran at %v with %d AfterProof calls, want %v and %d",
				r.ran, r.afterProofs, wantRan, wantAfterProofs)
		}
	}

	t.Run("an overrun backs off and stops at the bound", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			r := &retries{}
			follower := compose(t, newFakeWard(image), refuseProof(t), r)
			follower.retryAdapterProof(image, true)
			time.Sleep(24 * time.Hour)
			check(t, r, []time.Duration{5 * time.Minute, 15 * time.Minute, 35 * time.Minute}, 0)
		})
	})
	t.Run("a retry that passes ends the series", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			r := &retries{results: []error{testAdapterProofOverran(), nil}}
			follower := compose(t, newFakeWard(image), refuseProof(t), r)
			follower.retryAdapterProof(image, true)
			time.Sleep(24 * time.Hour)
			check(t, r, []time.Duration{5 * time.Minute, 15 * time.Minute}, 1)
		})
	})
	t.Run("a retry whose image lost its suite proof does not run", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			r := &retries{}
			follower := compose(t, newFakeWard(), refuseProof(t), r)
			follower.retryAdapterProof(image, true)
			time.Sleep(24 * time.Hour)
			check(t, r, nil, 0)
		})
	})
	t.Run("another pass's adapter proof overtakes a waiting retry", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			r := &retries{}
			ward := newFakeWard(image)
			follower := compose(t, ward, func(_ context.Context, proved domain.ImageRef) error {
				ward.publish(proved, true)
				return nil
			}, r)
			follower.retryAdapterProof(image, true)
			follower.request(other)
			time.Sleep(24 * time.Hour)
			check(t, r, nil, 1)
		})
	})
	t.Run("a pass after a spent series starts its own", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			r := &retries{}
			ward := newFakeWard(image)
			follower := compose(t, ward, func(_ context.Context, proved domain.ImageRef) error {
				ward.publish(proved, true)
				return testAdapterProofOverran()
			}, r)
			follower.retryAdapterProof(image, true)
			time.Sleep(time.Hour)
			r.mu.Lock()
			r.want = other
			r.mu.Unlock()
			follower.request(other)
			time.Sleep(24 * time.Hour)
			check(t, r, []time.Duration{
				5 * time.Minute, 15 * time.Minute, 35 * time.Minute,
				time.Hour + 5*time.Minute, time.Hour + 15*time.Minute, time.Hour + 35*time.Minute,
			}, 0)
		})
	})
	t.Run("a scheduled round whose adapter proof ran out of time starts a series", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			r := &retries{results: []error{nil}}
			ward := newFakeWard(image)
			follower := compose(t, ward, func(_ context.Context, proved domain.ImageRef) error {
				ward.publish(proved, true)
				return testAdapterProofOverran()
			}, r)
			if err := follower.runScheduled(t.Context()); err != nil {
				t.Fatalf("scheduled round = %v, want an adapter overrun not to fail it", err)
			}
			if follower.failedFor(image) {
				t.Fatal("the scheduled round recorded the overrun as a failed pass")
			}
			time.Sleep(24 * time.Hour)
			check(t, r, []time.Duration{5 * time.Minute}, 1)
		})
	})
	t.Run("a scheduled overrun over an exit takes the adapter-only retry", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			r := &retries{results: []error{nil}}
			ward := newFakeWard(image)
			passes := 0
			follower := compose(t, ward, func(_ context.Context, proved domain.ImageRef) error {
				passes++
				ward.publish(proved, true)
				return &adapterProofOverranError{
					elapsed: adapterProofBudget,
					err:     fmt.Errorf("container start: %w", &osexec.ExitError{}),
				}
			}, r)
			if err := follower.runScheduled(t.Context()); err != nil {
				t.Fatalf("scheduled round = %v, want an adapter overrun not to fail it", err)
			}
			if passes != 1 {
				t.Fatalf("scheduled round ran %d passes, want 1: the overrun reran the suite", passes)
			}
			time.Sleep(24 * time.Hour)
			check(t, r, []time.Duration{5 * time.Minute}, 1)
		})
	})
	t.Run("a scheduled in-pass retry's adapter proof settles", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			r := &retries{results: []error{nil}}
			ward := newFakeWard(image)
			results := []error{
				fmt.Errorf("container inspect: %w", &osexec.ExitError{}),
				testAdapterProofOverran(),
			}
			follower := compose(t, ward, func(_ context.Context, proved domain.ImageRef) error {
				if len(results) == 0 {
					t.Errorf("unexpected pass of %s", proved)
					return errors.New("unexpected pass")
				}
				err := results[0]
				results = results[1:]
				ward.publish(proved, adapterProofRetryable(err))
				return err
			}, r)
			if err := follower.runScheduled(t.Context()); err != nil {
				t.Fatalf("scheduled round = %v, want the in-pass retry's overrun not to fail it", err)
			}
			if follower.failedFor(image) {
				t.Fatal("the scheduled round left the in-pass retry's overrun recorded as a failed pass")
			}
			time.Sleep(24 * time.Hour)
			check(t, r, []time.Duration{followerRetryBackoff + 5*time.Minute}, 1)
		})
	})
	t.Run("a scheduled pass that passes ends a waiting retry", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			r := &retries{}
			ward := newFakeWard(image)
			follower := compose(t, ward, func(_ context.Context, proved domain.ImageRef) error {
				ward.publish(proved, true)
				return nil
			}, r)
			follower.retryAdapterProof(image, true)
			if err := follower.runScheduled(t.Context()); err != nil {
				t.Fatalf("scheduled round = %v, want it to pass", err)
			}
			time.Sleep(24 * time.Hour)
			check(t, r, nil, 1)
		})
	})
	t.Run("a scheduled pass refused for good leaves a waiting retry", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			r := &retries{results: []error{nil}}
			follower := compose(t, newFakeWard(image), func(context.Context, domain.ImageRef) error {
				return fmt.Errorf("reserve proof pass: %w", domain.ErrLaunchNeverFits)
			}, r)
			follower.retryAdapterProof(image, true)
			if err := follower.runScheduled(t.Context()); err != nil {
				t.Fatalf("scheduled round = %v, want a pass refused for good skipped", err)
			}
			if follower.failedFor(image) {
				t.Fatal("the scheduled round recorded a pass refused for good as a failed pass")
			}
			time.Sleep(24 * time.Hour)
			check(t, r, []time.Duration{5 * time.Minute}, 1)
		})
	})
	t.Run("Close stops a waiting retry", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			r := &retries{}
			follower := compose(t, newFakeWard(image), refuseProof(t), r)
			follower.retryAdapterProof(image, true)
			if err := follower.Close(t.Context()); err != nil {
				t.Fatalf("Close = %v, want the waiting retry stopped", err)
			}
			follower.retryAdapterProof(image, true)
			time.Sleep(24 * time.Hour)
			check(t, r, nil, 0)
		})
	})
}

func TestConformanceFollowerScheduledRoundProvesOneImageAtATime(t *testing.T) {
	t.Parallel()
	a := "ghcr.io/owner/project@sha256:" + domain.ImageRef(strings.Repeat("a", 64))
	b := "ghcr.io/owner/project@sha256:" + domain.ImageRef(strings.Repeat("b", 64))
	ward := newFakeWard(a, b)
	var (
		mu       sync.Mutex
		running  int
		overlaps int
		proved   []domain.ImageRef
	)
	follower := testFollower(t, ward, func(_ context.Context, image domain.ImageRef) error {
		mu.Lock()
		running++
		if running > 1 {
			overlaps++
		}
		proved = append(proved, image)
		mu.Unlock()
		time.Sleep(time.Millisecond)
		mu.Lock()
		running--
		mu.Unlock()
		return nil
	}, time.Now, a)
	follower.noteSelected(b)
	follower.noteSelected(a)
	if err := follower.runScheduled(t.Context()); err != nil {
		t.Fatal(err)
	}
	if overlaps != 0 || !slices.Equal(proved, []domain.ImageRef{a, b}) {
		t.Fatalf("round proved %v with %d overlaps, want a then b, one at a time", proved, overlaps)
	}
}

func TestConformanceFollowerScheduledFailureClosesOnlyItsImage(t *testing.T) {
	t.Parallel()
	a := "ghcr.io/owner/project@sha256:" + domain.ImageRef(strings.Repeat("a", 64))
	b := "ghcr.io/owner/project@sha256:" + domain.ImageRef(strings.Repeat("b", 64))
	ward := newFakeWard(a, b)
	clock := newFakeClock()
	suite := newFakeSuite(ward)
	follower := testFollower(t, ward, suite.prove, clock.Now, a)
	follower.noteSelected(a)
	follower.noteSelected(b)

	scheduled := make(chan error, 1)
	go func() { scheduled <- follower.runScheduled(t.Context()) }()
	if image := suite.end(errors.New("the egress probe failed")); image != b {
		t.Fatalf("first re-proof = %s, want the latest image %s", image, b)
	}
	suite.end(nil)
	if err := <-scheduled; err != nil {
		t.Fatalf("round with one failed image = %v, want it to pass while %s stands", err, a)
	}
	if proven := ward.ProvenImages(); !slices.Equal(proven, []string{string(a)}) {
		t.Fatalf("proven = %v, want only %s", proven, a)
	}

	follower.noteSelected(a)
	follower.noteSelected(b)
	go func() { scheduled <- follower.runScheduled(t.Context()) }()
	suite.end(nil)
	if err := <-scheduled; err != nil {
		t.Fatal(err)
	}
	if passes := suite.passes(); !slices.Equal(passes, []domain.ImageRef{b, a, a}) {
		t.Fatalf("passes = %v, want b's re-proof held back by its backoff", passes)
	}

	clock.advance(followerRetryBackoff)
	follower.noteSelected(b)
	go func() { scheduled <- follower.runScheduled(t.Context()) }()
	suite.end(errors.New("the egress probe failed again"))
	if err := <-scheduled; err == nil {
		t.Fatal("round that left no proof succeeded, want it to fail")
	}
	if retired := ward.retiredImages(); !slices.Equal(retired, []domain.ImageRef{a}) {
		t.Fatalf("retired %v, want the unselected %s", retired, a)
	}
}

func TestConformanceFollowerScheduledRetriesARuntimeCommandFailure(t *testing.T) {
	t.Parallel()
	image := "ghcr.io/owner/project@sha256:" + domain.ImageRef(strings.Repeat("a", 64))
	runtimeFailure := fmt.Errorf("conformance: credential seed did not stop: %w",
		fmt.Errorf("container inspect: %w", &osexec.ExitError{}))
	regression := &runnerio.ConformanceFailure{
		Backend: runnerio.BackendName, Check: runnerio.CheckCredentialContainment,
		Reason: "credential seed did not stop", Err: &osexec.ExitError{},
	}
	for name, tc := range map[string]struct {
		results    []error
		wantPasses int
		wantWait   time.Duration
		wantMarked bool
		wantProven bool
	}{
		"retry passes": {
			results: []error{runtimeFailure, nil}, wantPasses: 2, wantWait: followerRetryBackoff, wantProven: true,
		},
		"retry fails the same way": {
			results: []error{runtimeFailure, runtimeFailure}, wantPasses: 2, wantWait: followerRetryBackoff,
			wantMarked: true,
		},
		"conformance regression": {results: []error{regression}, wantPasses: 1},
		"exit joined with a failed conformance write": {
			results: []error{errors.Join(runtimeFailure,
				errors.New("record backend conformance: database is locked"))},
			wantPasses: 1,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				ward := newFakeWard(image)
				passes := 0
				follower := testFollower(t, ward, func(_ context.Context, proved domain.ImageRef) error {
					if passes == len(tc.results) {
						t.Errorf("unexpected pass %d of %s", passes+1, proved)
						return errors.New("unexpected pass")
					}
					err := tc.results[passes]
					passes++
					ward.publish(proved, err == nil)
					return err
				}, time.Now, image)
				follower.noteSelected(image)

				began := time.Now()
				err := follower.runScheduled(t.Context())
				if waited := time.Since(began); waited != tc.wantWait {
					t.Errorf("round waited %v, want %v", waited, tc.wantWait)
				}
				if passes != tc.wantPasses {
					t.Errorf("round ran %d passes, want %d", passes, tc.wantPasses)
				}
				if proven := slices.Contains(ward.ProvenImages(), string(image)); proven != tc.wantProven {
					t.Errorf("image proven = %t, want %t", proven, tc.wantProven)
				}
				if (err == nil) != tc.wantProven {
					t.Fatalf("round = %v, want an error only when the image is left unproven", err)
				}
				var marked *reproveRuntimeFailure
				if errors.As(err, &marked) != tc.wantMarked {
					t.Fatalf("round = %v, want marked as a runtime-command failure: %t", err, tc.wantMarked)
				}
			})
		})
	}
}

func TestConformanceFollowerScheduledRoundKeepsTheStartsImage(t *testing.T) {
	t.Parallel()
	a := "ghcr.io/owner/project@sha256:" + domain.ImageRef(strings.Repeat("a", 64))
	b := "ghcr.io/owner/project@sha256:" + domain.ImageRef(strings.Repeat("b", 64))
	ward := newFakeWard(a, b)
	var proved []domain.ImageRef
	follower := testFollower(t, ward, func(_ context.Context, image domain.ImageRef) error {
		proved = append(proved, image)
		return nil
	}, newFakeClock().Now, a)

	if err := follower.runScheduled(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(proved, []domain.ImageRef{a}) || !slices.Equal(ward.retiredImages(), []domain.ImageRef{b}) {
		t.Fatalf("proved %v and retired %v, want the start's image %s kept and re-proved", proved, ward.retiredImages(), a)
	}
}

func TestConformanceFollowerRetiresUnusedProofs(t *testing.T) {
	t.Parallel()
	a := "ghcr.io/owner/project@sha256:" + domain.ImageRef(strings.Repeat("a", 64))
	b := "ghcr.io/owner/project@sha256:" + domain.ImageRef(strings.Repeat("b", 64))
	c := "ghcr.io/owner/project@sha256:" + domain.ImageRef(strings.Repeat("c", 64))
	failed := "ghcr.io/owner/project@sha256:" + domain.ImageRef(strings.Repeat("f", 64))
	ward := newFakeWard(a, b, c)
	clock := newFakeClock()
	suite := newFakeSuite(ward)
	follower := testFollower(t, ward, suite.prove, clock.Now, a)
	follower.request(failed)
	suite.end(errors.New("the VM did not start"))
	follower.wg.Wait()
	follower.noteSelected(b)

	scheduled := make(chan error, 1)
	go func() { scheduled <- follower.runScheduled(t.Context()) }()
	if image := suite.end(nil); image != b {
		t.Fatalf("re-proved %s, want the selected %s", image, b)
	}
	if err := <-scheduled; err != nil {
		t.Fatal(err)
	}
	if retired := ward.retiredImages(); !slices.Equal(retired, []domain.ImageRef{a, c, failed}) {
		t.Fatalf("retired %v, want every image no attempt selected", retired)
	}
	if follower.failedFor(failed) {
		t.Fatal("retiring an image kept its failure")
	}

	go func() { scheduled <- follower.runScheduled(t.Context()) }()
	if image := suite.end(nil); image != b {
		t.Fatalf("re-proved %s, want the most recently selected %s", image, b)
	}
	if err := <-scheduled; err != nil {
		t.Fatal(err)
	}
	if retired := ward.retiredImages(); len(retired) != 3 {
		t.Fatalf("retired %v, want the most recently selected image kept", retired)
	}
}

func TestConformanceFollowerRunsNoWardCheckOnceTheWardIsOff(t *testing.T) {
	t.Parallel()
	a := "ghcr.io/owner/project@sha256:" + domain.ImageRef(strings.Repeat("a", 64))
	b := "ghcr.io/owner/project@sha256:" + domain.ImageRef(strings.Repeat("b", 64))
	project := ServedProject{ProjectID: "project-gadgets", RecipeBinding: &domain.RecipeBinding{}}
	for name, startedOff := range map[string]bool{"found off by a scheduled pass": false, "off since the start": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
			use := testWardUse(t, st, movedAuthorities(project.ProjectID), project)
			ward, start := newFakeWard(a, b), a
			if startedOff {
				use.decideOff(t.Context())
				ward, start = newFakeWard(), ""
			}
			synctest.Test(t, func(t *testing.T) {
				var held, rechecks atomic.Int32
				failRetire := !startedOff
				follower := newConformanceFollower(followerConfig{
					Ledger: ward, Prove: refuseProof(t), ProveAdapter: refuseProof(t), Ward: use, Start: start,
					Retire: func(ctx context.Context, image domain.ImageRef) error {
						if image == b && failRetire {
							failRetire = false
							ward.publish(image, false)
							return errProofFixture
						}
						return ward.retire(ctx, image)
					},
					ProveHeld: func(context.Context) (bool, error) {
						held.Add(1)
						return false, nil
					},
					AfterProof: func(context.Context) { rechecks.Add(1) },
					Now:        time.Now, Logger: slog.New(slog.DiscardHandler),
				})
				defer func() { _ = follower.Close(context.Background()) }()
				follower.retryAdapterProof(start, !startedOff)

				err := follower.runScheduled(t.Context())
				if startedOff && err != nil || !startedOff && !errors.Is(err, errProofFixture) {
					t.Fatalf("scheduled pass = %v, want only a failed retirement reported", err)
				}
				if err := follower.runScheduled(t.Context()); err != nil {
					t.Fatalf("next scheduled pass = %v, want the failed retirement retried", err)
				}
				if tracked := ward.TrackedImages(); len(tracked) != 0 {
					t.Fatalf("tracked %v, want every proof retired", tracked)
				}
				if held.Load() != 2 || rechecks.Load() != 2 {
					t.Fatalf("cordoned proof runs = %d and rechecks = %d, want one of each per pass", held.Load(), rechecks.Load())
				}

				for _, image := range []domain.ImageRef{a, b} {
					if err := follower.use(image); !unproved(err) {
						t.Fatalf("start on %s = %v, want it held as unproved", image, err)
					}
				}
				follower.retryAdapterProof(a, true)
				time.Sleep(24 * time.Hour)
				synctest.Wait()
				if held.Load() != 3 {
					t.Fatalf("cordoned proof runs after a pending retry = %d, want the retry to run only the cordoned proof", held.Load())
				}
				if err := follower.runScheduled(t.Context()); err != nil {
					t.Fatalf("scheduled pass after held starts = %v", err)
				}
			})
		})
	}
}

func TestConformanceFollowerStartAsksForItsImagesProof(t *testing.T) {
	t.Parallel()
	retired := "ghcr.io/owner/project@sha256:" + domain.ImageRef(strings.Repeat("a", 64))
	proven := "ghcr.io/owner/project@sha256:" + domain.ImageRef(strings.Repeat("b", 64))
	ward := newFakeWard(proven)
	suite := newFakeSuite(ward)
	follower := testFollower(t, ward, suite.prove, time.Now, proven)

	if err := follower.use(proven); err != nil {
		t.Fatalf("start on a proven image = %v", err)
	}
	follower.wg.Wait()
	if err := follower.use(retired); !unproved(err) {
		t.Fatalf("start on an unproven image = %v, want it held as unproved", err)
	}
	if image := suite.end(nil); image != retired {
		t.Fatalf("start proved %s, want its image %s", image, retired)
	}
	follower.wg.Wait()
	if passes := suite.passes(); len(passes) != 1 {
		t.Fatalf("passes = %v, want only the unproven image's", passes)
	}
	scheduled := make(chan error, 1)
	go func() { scheduled <- follower.runScheduled(t.Context()) }()
	for range 2 {
		suite.end(nil)
	}
	if err := <-scheduled; err != nil {
		t.Fatal(err)
	}
	if retiredImages := ward.retiredImages(); len(retiredImages) != 0 {
		t.Fatalf("retired %v, want both started images kept", retiredImages)
	}
}
