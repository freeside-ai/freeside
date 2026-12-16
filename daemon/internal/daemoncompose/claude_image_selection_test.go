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
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/projectimage"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

const (
	selectorRepo         = "owner/repo"
	selectorRepositoryID = int64(42)
)

var selectorBase = strings.Repeat("b", 40)

var selectorRevision = domain.BaseRevision{
	Repo: selectorRepo, RepositoryID: selectorRepositoryID, BaseRef: "main", BaseSHA: selectorBase,
}

func selectorImage(t *testing.T, commit, manifest, fill string) domain.ProjectImage {
	t.Helper()
	image, err := domain.NewProjectImage(domain.ProjectImageInput{
		Repository: selectorRepo, RepositoryID: selectorRepositoryID, CommitSHA: commit,
		RecipeDigest:       domain.Digest("sha256:" + strings.Repeat("1", 64)),
		PreparationCommand: []string{projectimage.PreparationPath},
		BaseImageRef:       domain.ImageRef("ghcr.io/owner/base@sha256:" + strings.Repeat("c", 64)),
		ImageRef:           domain.ImageRef("ghcr.io/owner/project@sha256:" + strings.Repeat(fill, 64)),
		Environment: &domain.ProjectImageEnvironment{
			PackageJSONSHA256: strings.Repeat(manifest, 64), PackageLockSHA256: strings.Repeat(manifest, 64),
			PreparationDigest: projectimage.PreparationDigest(),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return image
}

func selectorStore(t *testing.T, images ...domain.ProjectImage) *store.Store {
	t.Helper()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	seedSelectorImages(t, st, images...)
	return st
}

func seedSelectorImages(t *testing.T, st *store.Store, images ...domain.ProjectImage) {
	t.Helper()
	if err := st.WriteInternal(t.Context(), func(tx *store.InternalTx) error {
		for _, image := range images {
			if err := tx.RecordProjectImage(t.Context(), image); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := seedAdmittedImagePointer(t.Context(), st, images[0], time.Now().UTC(), slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}
}

var selectorTips = map[int64]domain.BaseRevision{selectorRepositoryID: selectorRevision}

func selectorSeeds(image domain.ProjectImage) map[int64]domain.ImageRef {
	return map[int64]domain.ImageRef{selectorRepositoryID: image.ImageRef}
}

func selectorBaseInputs(manifest string, failure error) *baseInputsMemo {
	return newBaseInputsMemo(func(_ context.Context, _ int64, baseSHA string, _ domain.ProjectImageInputLayout) (domain.ProjectImageBaseInputs, error) {
		if failure != nil {
			return domain.ProjectImageBaseInputs{}, failure
		}
		return domain.ProjectImageBaseInputs{
			CommitSHA:         baseSHA,
			PackageJSONSHA256: strings.Repeat(manifest, 64), PackageLockSHA256: strings.Repeat(manifest, 64),
		}, nil
	}, slog.New(slog.DiscardHandler))
}

func selectAfterFetch(
	t *testing.T, selector *claudeImageSelector, invocationID domain.InvocationID, base domain.BaseRevision,
	repair *domain.ImageUpkeepRefusal,
) (domain.ImageRef, error) {
	t.Helper()
	for range 4 {
		image, err := selector.selectImage(t.Context(), invocationID, base, repair)
		if !errors.Is(err, engine.ErrBaseInputsPending) {
			return image, err
		}
		selector.base.fetches.Wait()
	}
	t.Fatal("selection still pending after its fetches finished")
	return "", nil
}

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

func TestStartClaudeConformance(t *testing.T) {
	t.Parallel()
	pointed := selectorImage(t, strings.Repeat("a", 40), "2", "d")
	rebuilt := selectorImage(t, selectorBase, "5", "e")
	stale := selectorImage(t, strings.Repeat("c", 40), "9", "f")
	type row struct {
		image   domain.ImageRef
		outcome domain.ConformanceOutcome
	}
	for name, tc := range map[string]struct {
		images         []domain.ProjectImage
		manifest       string
		rows           []row
		runConformance bool
		proveErr       error
		wantStart      domain.ImageRef
		wantProven     []domain.ImageRef
		wantOverran    bool
		wantErr        error
	}{
		"an unserved base starts on the pointed-to image": {
			images: []domain.ProjectImage{pointed, stale}, manifest: "5", runConformance: true,
			wantStart: pointed.ImageRef, wantProven: []domain.ImageRef{pointed.ImageRef},
		},
		"a recorded image that serves the base": {
			images: []domain.ProjectImage{pointed, rebuilt}, manifest: "5", runConformance: true,
			wantStart: rebuilt.ImageRef, wantProven: []domain.ImageRef{rebuilt.ImageRef},
		},
		"a restoring start restores every passed configuration": {
			images: []domain.ProjectImage{pointed, stale}, manifest: "2",
			rows:      []row{{stale.ImageRef, domain.ConformancePassed}, {pointed.ImageRef, domain.ConformancePassed}},
			wantStart: pointed.ImageRef, wantProven: []domain.ImageRef{pointed.ImageRef, stale.ImageRef},
		},
		"a start that runs the suite proves the selected image beside the restored ones": {
			images: []domain.ProjectImage{pointed, stale}, manifest: "2", runConformance: true,
			rows:      []row{{stale.ImageRef, domain.ConformancePassed}},
			wantStart: pointed.ImageRef, wantProven: []domain.ImageRef{pointed.ImageRef, stale.ImageRef},
		},
		"a failed or retired configuration is not restored": {
			images: []domain.ProjectImage{pointed, stale}, manifest: "2",
			rows: []row{
				{pointed.ImageRef, domain.ConformancePassed},
				{pointed.ImageRef, domain.ConformanceFailed},
				{stale.ImageRef, domain.ConformancePassed},
				{stale.ImageRef, domain.ConformanceSuperseded},
			},
			wantErr: errBackendConformanceUnavailable,
		},
		"an unattended start with no proof fails": {
			images: []domain.ProjectImage{pointed}, manifest: "2", wantErr: errBackendConformanceUnavailable,
		},
		"a start whose adapter proof ran out its budget still starts": {
			images: []domain.ProjectImage{pointed}, manifest: "2", runConformance: true,
			proveErr:  testAdapterProofOverran(),
			wantStart: pointed.ImageRef, wantProven: []domain.ImageRef{pointed.ImageRef}, wantOverran: true,
		},
		"a start whose proof failed otherwise fails": {
			images: []domain.ProjectImage{pointed}, manifest: "2", runConformance: true,
			proveErr: errProofFixture, wantErr: errProofFixture,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st := selectorStore(t, tc.images...)
			ward := newFakeWard()
			for _, r := range tc.rows {
				recordConformance(t, st, ward, r.image, r.outcome)
			}
			var proved []domain.ImageRef
			start, overran, _, err := startClaudeConformance(t.Context(), st, ward, ClaudeDriverConfig{
				Repo: selectorRepo, RepositoryID: selectorRepositoryID, RunConformance: tc.runConformance,
				OperatingMode: domain.ModeUnattended,
			}, selectorTips, selectorBaseInputs(tc.manifest, nil), selectorSeeds(tc.images[0]),
				func(_ context.Context, image domain.ImageRef) error {
					proved = append(proved, image)
					ward.publish(image, true)
					return tc.proveErr
				}, slog.New(slog.DiscardHandler))
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("start = %v, want %v", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("start = %v, want it to succeed", err)
			}
			if start != tc.wantStart || overran != tc.wantOverran {
				t.Fatalf("start = (%s, overran %t), want (%s, overran %t)", start, overran, tc.wantStart, tc.wantOverran)
			}
			if got := imageRefs(ward.ProvenImages()); !slices.Equal(got, tc.wantProven) {
				t.Fatalf("proven images = %v, want %v", got, tc.wantProven)
			}
			if wantProved := tc.runConformance; wantProved != (len(proved) == 1 && proved[0] == tc.wantStart) {
				t.Fatalf("start proved %v, want %v proved only with -run-conformance", proved, tc.wantStart)
			}
		})
	}

	t.Run("a base the start cannot read fails it", func(t *testing.T) {
		t.Parallel()
		st := selectorStore(t, pointed)
		failure := errors.New("fetch failed")
		_, _, _, err := startClaudeConformance(t.Context(), st, newFakeWard(), ClaudeDriverConfig{
			Repo: selectorRepo, RepositoryID: selectorRepositoryID, RunConformance: true,
			OperatingMode: domain.ModeUnattended,
		}, selectorTips, selectorBaseInputs("2", failure), selectorSeeds(pointed), refuseProof(t),
			slog.New(slog.DiscardHandler))
		if !errors.Is(err, failure) || !errors.Is(err, exec.ErrInputUnavailable) {
			t.Fatalf("start = %v, want the read failure as input_unavailable", err)
		}
	})

	t.Run("a project with no image proves only its agent base", func(t *testing.T) {
		t.Parallel()
		cfg := noImageClaudeConfig(ClaudeDriverConfig{
			Repo: selectorRepo, RepositoryID: selectorRepositoryID, OperatingMode: domain.ModeUnattended,
		})
		st := selectorStore(t, pointed, stale)
		ward := newFakeWard()
		start := func(runConformance bool, prove func(context.Context, domain.ImageRef) error) (domain.ImageRef, error) {
			cfg.RunConformance = runConformance
			image, _, _, err := startClaudeConformance(t.Context(), st, ward, cfg, selectorTips,
				selectorBaseInputs("2", errors.New("the start read the base")), nil, prove, slog.New(slog.DiscardHandler))
			return image, err
		}
		recordConformance(t, st, ward, pointed.ImageRef, domain.ConformancePassed)
		if _, err := start(false, refuseProof(t)); !errors.Is(err, errBackendConformanceUnavailable) {
			t.Fatalf("start with only a project image's proof = %v, want errBackendConformanceUnavailable", err)
		}
		if got := ward.ProvenImages(); len(got) != 0 {
			t.Fatalf("start restored %v, want nothing", got)
		}
		image, err := start(true, func(_ context.Context, image domain.ImageRef) error {
			ward.publish(image, true)
			return nil
		})
		if err != nil || image != cfg.AgentBaseImage {
			t.Fatalf("start = (%s, %v), want the agent base", image, err)
		}
		ward = newFakeWard()
		recordConformance(t, st, ward, cfg.AgentBaseImage, domain.ConformancePassed)
		if image, err = start(false, refuseProof(t)); err != nil || image != cfg.AgentBaseImage {
			t.Fatalf("restoring start = (%s, %v), want the agent base", image, err)
		}
		if got := imageRefs(ward.ProvenImages()); !slices.Equal(got, []domain.ImageRef{cfg.AgentBaseImage}) {
			t.Fatalf("restored proofs = %v, want only the agent base's", got)
		}
	})

	t.Run("an attended start restores only its configured image", func(t *testing.T) {
		t.Parallel()
		st := selectorStore(t, pointed, stale)
		ward := newFakeWard()
		recordConformance(t, st, ward, stale.ImageRef, domain.ConformancePassed)
		cfg := ClaudeDriverConfig{
			Repo: selectorRepo, RepositoryID: selectorRepositoryID, OperatingMode: domain.ModeAttendedDev,
			AgentImage: pointed.ImageRef,
		}
		start, _, _, err := startClaudeConformance(t.Context(), st, ward, cfg, selectorTips,
			selectorBaseInputs("2", nil), selectorSeeds(pointed), refuseProof(t), slog.New(slog.DiscardHandler))
		if err != nil || start != pointed.ImageRef || len(ward.ProvenImages()) != 0 {
			t.Fatalf("attended start = (%s, %v) with proofs %v, want the configured image and no proof",
				start, err, ward.ProvenImages())
		}
		recordConformance(t, st, ward, pointed.ImageRef, domain.ConformancePassed)
		if _, _, _, err := startClaudeConformance(t.Context(), st, ward, cfg, selectorTips,
			selectorBaseInputs("2", nil), selectorSeeds(pointed), refuseProof(t), slog.New(slog.DiscardHandler)); err != nil {
			t.Fatal(err)
		}
		if got := imageRefs(ward.ProvenImages()); !slices.Equal(got, []domain.ImageRef{pointed.ImageRef}) {
			t.Fatalf("attended proofs = %v, want only the configured image's", got)
		}
	})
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
			image, overran, leftOut, err := startUnlessWardOff(t.Context(), use, cfg.RunConformance, lift,
				func() (domain.ImageRef, bool, []LeftOutProject, error) {
					return startClaudeConformance(t.Context(), st, ward, cfg, selectorTips, selectorBaseInputs("2", nil), nil,
						liftThenProve(lift, prove), slog.New(slog.DiscardHandler))
				})
			if err != nil || image != tc.wantImage || overran || len(leftOut) != 0 {
				t.Fatalf("start = (%q, %t, %v, %v), want image %q and no error", image, overran, leftOut, err, tc.wantImage)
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
	pointed := selectorImage(t, strings.Repeat("a", 40), "2", "d")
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
			seedSelectorImages(t, st, pointed)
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
			_, _, _, err := startClaudeConformance(t.Context(), st, ward, ClaudeDriverConfig{
				Repo: selectorRepo, RepositoryID: selectorRepositoryID, RunConformance: true,
				OperatingMode: domain.ModeUnattended,
			}, selectorTips, selectorBaseInputs("2", nil), selectorSeeds(pointed), prove,
				slog.New(slog.DiscardHandler))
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

func TestClaudeImageSelectorHoldsAnUnservedBase(t *testing.T) {
	t.Parallel()
	pointed := selectorImage(t, strings.Repeat("a", 40), "2", "d")
	st := selectorStore(t, pointed)
	ward := newFakeWard(pointed.ImageRef)
	follower := testFollower(t, ward, refuseProof(t), time.Now, pointed.ImageRef)
	selector := &claudeImageSelector{
		store:   st,
		backend: ward, base: selectorBaseInputs("5", nil), follower: follower,
	}

	if _, err := selectAfterFetch(t, selector, "", selectorRevision, nil); !errors.Is(err, engine.ErrProjectImageUnserved) {
		t.Fatalf("select before upkeep is bound = %v, want unserved", err)
	}
	var pending *domain.ImageUpkeepHold
	lookupErr := error(nil)
	var asked int64
	selector.bindImageUpkeep(func(_ context.Context, repositoryID int64) (*domain.ImageUpkeepHold, error) {
		asked = repositoryID
		return pending, lookupErr
	})

	pending = &domain.ImageUpkeepHold{Pending: domain.ImageUpkeepPendingRebuild}
	var upkeep *engine.ImageUpkeepPendingError
	if _, err := selectAfterFetch(t, selector, "", selectorRevision, nil); !errors.As(err, &upkeep) ||
		upkeep.Hold.Pending != domain.ImageUpkeepPendingRebuild {
		t.Fatalf("select with a rebuild pending = %v, want an image_upkeep_pending rebuild", err)
	}
	if asked != selectorRepositoryID {
		t.Fatalf("asked repository %d's upkeep, want the attempt's %d", asked, selectorRepositoryID)
	}
	pending = nil
	if _, err := selectAfterFetch(t, selector, "", selectorRevision, nil); !errors.Is(err, engine.ErrProjectImageUnserved) {
		t.Fatalf("select with nothing pending = %v, want unserved", err)
	}
	lookupErr = errors.New("tip read failed")
	if _, err := selectAfterFetch(t, selector, "", selectorRevision, nil); !errors.Is(err, lookupErr) ||
		errors.Is(err, engine.ErrProjectImageUnserved) || errors.Is(err, engine.ErrImageUpkeepPending) {
		t.Fatalf("select with a failed lookup = %v, want the failure itself", err)
	}
}

func TestClaudeImageSelectorProvesTheSelectedImage(t *testing.T) {
	t.Parallel()
	pointed := selectorImage(t, strings.Repeat("a", 40), "2", "d")
	stale := selectorImage(t, strings.Repeat("c", 40), "9", "f")
	st := selectorStore(t, pointed, stale)
	ward := newFakeWard(stale.ImageRef)
	suite := newFakeSuite(ward)
	follower := testFollower(t, ward, suite.prove, time.Now, stale.ImageRef)
	selector := &claudeImageSelector{
		store:   st,
		backend: ward, base: selectorBaseInputs("2", nil), follower: follower,
	}

	if _, err := selectAfterFetch(t, selector, "", selectorRevision, nil); !unproved(err) {
		t.Fatalf("select with only another image proved = %v, want the image held as unproved", err)
	}
	image := <-suite.started
	if image != pointed.ImageRef {
		t.Fatalf("the follower proved %s, want the selected %s", image, pointed.ImageRef)
	}
	if _, err := selectAfterFetch(t, selector, "", selectorRevision, nil); !unproved(err) {
		t.Fatalf("select during the pass = %v, want the image held as unproved", err)
	}
	if follower.passMu.TryLock() {
		t.Fatal("a scheduled pass could start beside the follower's")
	}
	suite.results <- nil
	follower.wg.Wait()
	got, err := selectAfterFetch(t, selector, "", selectorRevision, nil)
	if err != nil || got != pointed.ImageRef {
		t.Fatalf("select after the pass = (%s, %v), want %s", got, err, pointed.ImageRef)
	}
	if passes := suite.passes(); len(passes) != 1 {
		t.Fatalf("passes = %v, want one", passes)
	}
	if proven := imageRefs(ward.ProvenImages()); !slices.Contains(proven, stale.ImageRef) {
		t.Fatalf("proven images = %v, want the other image's proof to stand", proven)
	}
}

func TestClaudeImageSelectorRunsARepairOnItsRefusalsImage(t *testing.T) {
	t.Parallel()
	pointed := selectorImage(t, strings.Repeat("a", 40), "2", "d")
	other := selectorImage(t, strings.Repeat("c", 40), "9", "f")
	st := selectorStore(t, pointed, other)
	ward := newFakeWard(other.ImageRef)
	passed := make(chan struct{})
	follower := testFollower(t, ward, func(_ context.Context, image domain.ImageRef) error {
		ward.publish(image, true)
		close(passed)
		return nil
	}, time.Now, other.ImageRef)
	selector := &claudeImageSelector{
		store:   st,
		backend: ward, base: selectorBaseInputs("5", nil), follower: follower,
	}
	task := domain.TaskID("task-repair")
	selector.bindImageUpkeep(func(context.Context, int64) (*domain.ImageUpkeepHold, error) {
		return &domain.ImageUpkeepHold{Pending: domain.ImageUpkeepPendingMaintenanceTask, MaintenanceTaskID: &task}, nil
	})
	if _, err := selectAfterFetch(t, selector, "", selectorRevision, nil); !errors.Is(err, engine.ErrImageUpkeepPending) {
		t.Fatalf("an ordinary attempt = %v, want it held on the maintenance task", err)
	}
	refusal := &domain.ImageUpkeepRefusal{ID: domain.Digest("sha256:" + strings.Repeat("7", 64)), MeasuredFromImageID: pointed.ID}

	if _, err := selectAfterFetch(t, selector, "", selectorRevision, refusal); !errors.Is(err, engine.ErrImageNotProved) {
		t.Fatalf("repair with only another image proved = %v, want it held as unproved", err)
	}
	<-passed
	if err := follower.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	got, err := selectAfterFetch(t, selector, "", selectorRevision, refusal)
	if err != nil || got != pointed.ImageRef {
		t.Fatalf("repair = (%s, %v), want the pointed-to image %s", got, err, pointed.ImageRef)
	}

	moved := *refusal
	moved.MeasuredFromImageID = other.ID
	if _, err := selectAfterFetch(t, selector, "", selectorRevision, &moved); !errors.Is(err, engine.ErrProjectImageUnserved) ||
		errors.Is(err, engine.ErrImageUpkeepPending) {
		t.Fatalf("repair after the pointer moved = %v, want unserved", err)
	}
}

func TestClaudeImageSelectorRetriesAFailedPass(t *testing.T) {
	t.Parallel()
	pointed := selectorImage(t, strings.Repeat("a", 40), "2", "d")
	stale := selectorImage(t, strings.Repeat("c", 40), "9", "f")
	st := selectorStore(t, pointed, stale)
	ward := newFakeWard(stale.ImageRef)
	clock := newFakeClock()
	suite := newFakeSuite(ward)
	follower := testFollower(t, ward, suite.prove, clock.Now, stale.ImageRef)
	selector := &claudeImageSelector{
		store:   st,
		backend: ward, base: selectorBaseInputs("2", nil), follower: follower,
	}

	if _, err := selectAfterFetch(t, selector, "", selectorRevision, nil); !unproved(err) {
		t.Fatalf("select with only another image proved = %v, want the image held as unproved", err)
	}
	suite.end(errors.New("the VM did not start"))
	follower.wg.Wait()

	clock.advance(followerRetryBackoff - time.Nanosecond)
	if _, err := selectAfterFetch(t, selector, "", selectorRevision, nil); !unproved(err) {
		t.Fatalf("select after the failed pass = %v, want the image held as having no published proof", err)
	}
	if follower.pendingFor(pointed.ImageRef) {
		t.Fatal("the failed pass was retried before its backoff")
	}
	clock.advance(time.Nanosecond)
	if _, err := selectAfterFetch(t, selector, "", selectorRevision, nil); !unproved(err) {
		t.Fatalf("select after the backoff = %v, want the image held as unproved", err)
	}
	if !follower.pendingFor(pointed.ImageRef) {
		t.Fatal("the failed pass was not retried after its backoff")
	}
	suite.end(nil)
	follower.wg.Wait()

	got, err := selectAfterFetch(t, selector, "", selectorRevision, nil)
	if err != nil || got != pointed.ImageRef {
		t.Fatalf("select after the retry = (%s, %v), want %s", got, err, pointed.ImageRef)
	}
	if passes := suite.passes(); len(passes) != 2 {
		t.Fatalf("passes = %v, want two", passes)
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

func TestClaudeImageSelectorHoldsAfterAFailedScheduledPass(t *testing.T) {
	t.Parallel()
	pointed := selectorImage(t, strings.Repeat("a", 40), "2", "d")
	st := selectorStore(t, pointed)
	ward := newFakeWard(pointed.ImageRef)
	clock := newFakeClock()
	suite := newFakeSuite(ward)
	follower := testFollower(t, ward, suite.prove, clock.Now, pointed.ImageRef)
	selector := &claudeImageSelector{
		store:   st,
		backend: ward, base: selectorBaseInputs("2", nil), follower: follower,
	}

	if got, err := selectAfterFetch(t, selector, "", selectorRevision, nil); err != nil || got != pointed.ImageRef {
		t.Fatalf("select under the proof = (%s, %v), want %s", got, err, pointed.ImageRef)
	}
	scheduled := make(chan error, 1)
	go func() { scheduled <- follower.runScheduled(t.Context()) }()
	suite.end(errors.New("the egress probe failed"))
	if err := <-scheduled; err == nil {
		t.Fatal("scheduled pass succeeded, want it to fail")
	}
	if _, err := selectAfterFetch(t, selector, "", selectorRevision, nil); !unproved(err) {
		t.Fatalf("select after the failed scheduled pass = %v, want the image held as unproved", err)
	}
	if follower.pendingFor(pointed.ImageRef) {
		t.Fatal("a follower pass started before the failed image's backoff")
	}
	clock.advance(followerRetryBackoff)
	if _, err := selectAfterFetch(t, selector, "", selectorRevision, nil); !unproved(err) {
		t.Fatalf("select after the backoff = %v, want the image held as unproved", err)
	}
	if image := suite.end(nil); image != pointed.ImageRef {
		t.Fatalf("retried %s, want %s", image, pointed.ImageRef)
	}
	follower.wg.Wait()
	if passes := suite.passes(); len(passes) != 2 {
		t.Fatalf("passes = %v, want the scheduled one and the retry", passes)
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

func TestClaudeImageSelectorAdmitsAProvenImageWhileAnotherProves(t *testing.T) {
	t.Parallel()
	olderBase, newerBase := strings.Repeat("a", 40), strings.Repeat("e", 40)
	older := selectorImage(t, olderBase, "2", "d")
	rebuilt := selectorImage(t, newerBase, "7", "8")
	st := selectorStore(t, older, rebuilt)
	inputs := &countedBaseInputs{
		manifests: map[string]string{olderBase: "2", newerBase: "7"},
		reads:     map[string]int{},
	}
	at := func(sha string) domain.BaseRevision {
		base := selectorRevision
		base.BaseSHA = sha
		return base
	}

	t.Run("blocked pass", func(t *testing.T) {
		t.Parallel()
		ward := newFakeWard(rebuilt.ImageRef)
		suite := newFakeSuite(ward)
		follower := testFollower(t, ward, suite.prove, time.Now, rebuilt.ImageRef)
		selector := &claudeImageSelector{
			store:   st,
			backend: ward, base: newBaseInputsMemo(inputs.observe, slog.New(slog.DiscardHandler)), follower: follower,
		}
		if _, err := selectAfterFetch(t, selector, "", at(olderBase), nil); !unproved(err) {
			t.Fatalf("select the unproved image = %v, want it held", err)
		}
		if image := <-suite.started; image != older.ImageRef {
			t.Fatalf("pass on %s, want %s", image, older.ImageRef)
		}
		got, err := selectAfterFetch(t, selector, "", at(newerBase), nil)
		if err != nil || got != rebuilt.ImageRef {
			t.Fatalf("select the proven image while another's pass is blocked = (%s, %v), want %s",
				got, err, rebuilt.ImageRef)
		}
		suite.results <- nil
	})

	t.Run("alternating", func(t *testing.T) {
		t.Parallel()
		ward := newFakeWard(older.ImageRef, rebuilt.ImageRef)
		follower := testFollower(t, ward, refuseProof(t), time.Now, rebuilt.ImageRef)
		selector := &claudeImageSelector{
			store:   st,
			backend: ward, base: newBaseInputsMemo(inputs.observe, slog.New(slog.DiscardHandler)), follower: follower,
		}
		for range 3 {
			for _, want := range []domain.ProjectImage{older, rebuilt} {
				got, err := selectAfterFetch(t, selector, "", at(want.CommitSHA), nil)
				if err != nil || got != want.ImageRef {
					t.Fatalf("select = (%s, %v), want %s", got, err, want.ImageRef)
				}
			}
		}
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

func TestClaudeImageSelectorProvesARetiredImageAgain(t *testing.T) {
	t.Parallel()
	olderBase, newerBase := strings.Repeat("a", 40), strings.Repeat("e", 40)
	older := selectorImage(t, olderBase, "2", "d")
	rebuilt := selectorImage(t, newerBase, "7", "8")
	st := selectorStore(t, older, rebuilt)
	inputs := &countedBaseInputs{
		manifests: map[string]string{olderBase: "2", newerBase: "7"},
		reads:     map[string]int{},
	}
	at := func(sha string) domain.BaseRevision {
		base := selectorRevision
		base.BaseSHA = sha
		return base
	}
	ward := newFakeWard(older.ImageRef, rebuilt.ImageRef)
	suite := newFakeSuite(ward)
	follower := testFollower(t, ward, suite.prove, time.Now, rebuilt.ImageRef)
	selector := &claudeImageSelector{
		store:   st,
		backend: ward, base: newBaseInputsMemo(inputs.observe, slog.New(slog.DiscardHandler)), follower: follower,
	}
	if _, err := selectAfterFetch(t, selector, "", at(newerBase), nil); err != nil {
		t.Fatal(err)
	}
	scheduled := make(chan error, 1)
	go func() { scheduled <- follower.runScheduled(t.Context()) }()
	suite.end(nil)
	if err := <-scheduled; err != nil {
		t.Fatal(err)
	}
	if retired := ward.retiredImages(); !slices.Equal(retired, []domain.ImageRef{older.ImageRef}) {
		t.Fatalf("retired %v, want the unselected image", retired)
	}
	if _, err := selectAfterFetch(t, selector, "", at(olderBase), nil); !unproved(err) {
		t.Fatalf("select the retired image = %v, want it held as unproved", err)
	}
	if image := suite.end(nil); image != older.ImageRef {
		t.Fatalf("proved %s, want the retired image %s", image, older.ImageRef)
	}
	follower.wg.Wait()
	if got, err := selectAfterFetch(t, selector, "", at(olderBase), nil); err != nil || got != older.ImageRef {
		t.Fatalf("select after the new proof = (%s, %v), want %s", got, err, older.ImageRef)
	}
}

type countedBaseInputs struct {
	mu        sync.Mutex
	manifests map[string]string
	reads     map[string]int
}

func (c *countedBaseInputs) observe(
	_ context.Context, _ int64, baseSHA string, _ domain.ProjectImageInputLayout,
) (domain.ProjectImageBaseInputs, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reads[baseSHA]++
	manifest, ok := c.manifests[baseSHA]
	if !ok {
		return domain.ProjectImageBaseInputs{}, fmt.Errorf("base %s absent: %w", baseSHA, exec.ErrInputUnavailable)
	}
	return domain.ProjectImageBaseInputs{
		CommitSHA:         baseSHA,
		PackageJSONSHA256: strings.Repeat(manifest, 64), PackageLockSHA256: strings.Repeat(manifest, 64),
	}, nil
}

func (c *countedBaseInputs) readsOf(baseSHA string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.reads[baseSHA]
}

func TestClaudeImageSelectorSelectsAtEachRunsBase(t *testing.T) {
	t.Parallel()
	olderBase, newerBase := strings.Repeat("a", 40), strings.Repeat("e", 40)
	older := selectorImage(t, olderBase, "2", "d")
	rebuilt := selectorImage(t, newerBase, "7", "8")
	st := selectorStore(t, older, rebuilt)
	inputs := &countedBaseInputs{
		manifests: map[string]string{olderBase: "2", newerBase: "7"},
		reads:     map[string]int{},
	}
	ward := newFakeWard(rebuilt.ImageRef)
	var (
		mu     sync.Mutex
		proved []domain.ImageRef
	)
	follower := testFollower(t, ward, func(_ context.Context, image domain.ImageRef) error {
		mu.Lock()
		defer mu.Unlock()
		proved = append(proved, image)
		return nil
	}, time.Now, rebuilt.ImageRef)
	selector := &claudeImageSelector{
		store:   st,
		backend: ward, base: newBaseInputsMemo(inputs.observe, slog.New(slog.DiscardHandler)), follower: follower,
	}
	at := func(sha string) domain.BaseRevision {
		base := selectorRevision
		base.BaseSHA = sha
		return base
	}

	for range 2 {
		got, err := selectAfterFetch(t, selector, "", at(newerBase), nil)
		if err != nil || got != rebuilt.ImageRef {
			t.Fatalf("select at the new run's base = (%s, %v), want %s", got, err, rebuilt.ImageRef)
		}
	}
	if _, err := selectAfterFetch(t, selector, "", at(olderBase), nil); !unproved(err) {
		t.Fatalf("select at the older run's base = %v, want its own image held as unproved", err)
	}
	if err := follower.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(proved, []domain.ImageRef{older.ImageRef}) {
		t.Fatalf("proved %v, want the older run's image %s", proved, older.ImageRef)
	}
	if inputs.readsOf(newerBase) != 1 || inputs.readsOf(olderBase) != 1 {
		t.Fatalf("reads = %v, want each base read once", inputs.reads)
	}
}

func TestBaseInputsMemoIsBounded(t *testing.T) {
	t.Parallel()
	layout := domain.ProjectImageInputLayout{Toolchain: domain.ProjectToolchainNPM}
	inputs := &countedBaseInputs{manifests: map[string]string{}, reads: map[string]int{}}
	quiet := strings.Repeat("a", 40)
	inputs.manifests[quiet] = "2"
	commit := func(i int) string { return fmt.Sprintf("%040x", i+1) }
	for i := range baseInputsMemoBases + 1 {
		inputs.manifests[commit(i)] = "2"
	}
	memo := newBaseInputsMemo(inputs.observe, slog.New(slog.DiscardHandler))
	readIn := func(repositoryID int64, sha string) {
		t.Helper()
		got, err := memo.read(t.Context(), repositoryID, sha, layout)
		if err != nil || got.CommitSHA != sha {
			t.Fatalf("read %s in repository %d = (%+v, %v), want its inputs", sha, repositoryID, got, err)
		}
	}
	read := func(sha string) { readIn(selectorRepositoryID, sha) }

	readIn(selectorRepositoryID+1, quiet)
	for i := range baseInputsMemoBases {
		read(commit(i))
		read(commit(i))
	}
	read(commit(0))
	if len(memo.bases[selectorRepositoryID]) != baseInputsMemoBases || inputs.readsOf(commit(0)) != 1 {
		t.Fatalf("memo holds %d bases after %d first reads of the oldest, want %d bases and one read",
			len(memo.bases[selectorRepositoryID]), inputs.readsOf(commit(0)), baseInputsMemoBases)
	}
	read(commit(baseInputsMemoBases))
	if len(memo.bases[selectorRepositoryID]) != baseInputsMemoBases || len(memo.inputs) != baseInputsMemoBases+1 {
		t.Fatalf("memo holds %d bases and %d entries, want %d and %d",
			len(memo.bases[selectorRepositoryID]), len(memo.inputs), baseInputsMemoBases, baseInputsMemoBases+1)
	}
	readIn(selectorRepositoryID+1, quiet)
	if got := inputs.readsOf(quiet); got != 1 {
		t.Fatalf("quiet repository's base read %d times, want once: a busy repository forgot it", got)
	}
	read(commit(0))
	if inputs.readsOf(commit(0)) != 2 || inputs.readsOf(commit(1)) != 1 {
		t.Fatalf("reads = %v, want the forgotten oldest base read again and no other", inputs.reads)
	}

	absent := strings.Repeat("f", 40)
	for range 2 {
		if _, err := memo.read(t.Context(), selectorRepositoryID, absent, layout); !errors.Is(err, exec.ErrInputUnavailable) {
			t.Fatalf("read of an absent base = %v, want ErrInputUnavailable", err)
		}
	}
	if inputs.readsOf(absent) != 2 {
		t.Fatalf("absent base read %d times, want a failed read retried", inputs.readsOf(absent))
	}
}

type stallingBaseInputs struct {
	inputs  *countedBaseInputs
	started chan struct{}
	release chan struct{}
	ended   chan error
}

func newStallingBaseInputs(manifests map[string]string) *stallingBaseInputs {
	return &stallingBaseInputs{
		inputs:  &countedBaseInputs{manifests: manifests, reads: map[string]int{}},
		started: make(chan struct{}, 4), release: make(chan struct{}), ended: make(chan error, 4),
	}
}

func (s *stallingBaseInputs) observe(
	ctx context.Context, repositoryID int64, baseSHA string, layout domain.ProjectImageInputLayout,
) (domain.ProjectImageBaseInputs, error) {
	inputs, err := s.inputs.observe(ctx, repositoryID, baseSHA, layout)
	s.started <- struct{}{}
	select {
	case <-s.release:
	case <-ctx.Done():
		inputs, err = domain.ProjectImageBaseInputs{}, fmt.Errorf("fetch base %s: %w", baseSHA, ctx.Err())
	}
	s.ended <- err
	return inputs, err
}

func closeAtCleanup(t *testing.T, memo *baseInputsMemo) *baseInputsMemo {
	t.Helper()
	t.Cleanup(func() { _ = memo.Close(context.Background()) })
	return memo
}

func TestClaudeImageSelectorFetchesTheBaseOutsideTheSelection(t *testing.T) {
	t.Parallel()
	pointed := selectorImage(t, strings.Repeat("a", 40), "2", "d")
	st := selectorStore(t, pointed)
	ward := newFakeWard(pointed.ImageRef)
	follower := testFollower(t, ward, refuseProof(t), time.Now, pointed.ImageRef)
	stall := newStallingBaseInputs(map[string]string{selectorBase: "2"})
	selector := &claudeImageSelector{
		store: st, backend: ward, follower: follower,
		base: closeAtCleanup(t, newBaseInputsMemo(stall.observe, slog.New(slog.DiscardHandler))),
	}
	selectWithin := func() (domain.ImageRef, error) {
		t.Helper()
		type result struct {
			image domain.ImageRef
			err   error
		}
		done := make(chan result, 1)
		go func() {
			image, err := selector.selectImage(t.Context(), "", selectorRevision, nil)
			done <- result{image, err}
		}()
		select {
		case got := <-done:
			return got.image, got.err
		case <-time.After(10 * time.Second):
			t.Fatal("the selection waited on the stalled fetch")
			return "", nil
		}
	}
	pending := func(err error) bool {
		return errors.Is(err, engine.ErrBaseInputsPending) && !errors.Is(err, exec.ErrInputUnavailable)
	}

	if _, err := selectWithin(); !pending(err) {
		t.Fatalf("select while the base is unread = %v, want pending and not input_unavailable", err)
	}
	<-stall.started
	if _, err := selectWithin(); !pending(err) {
		t.Fatalf("select while the fetch stalls = %v, want pending", err)
	}
	if reads := stall.inputs.readsOf(selectorBase); reads != 1 {
		t.Fatalf("base fetched %d times while stalled, want one fetch", reads)
	}
	close(stall.release)
	selector.base.fetches.Wait()
	for range 2 {
		if got, err := selectWithin(); err != nil || got != pointed.ImageRef {
			t.Fatalf("select after the fetch = (%s, %v), want %s", got, err, pointed.ImageRef)
		}
	}
	if reads := stall.inputs.readsOf(selectorBase); reads != 1 {
		t.Fatalf("base fetched %d times, want later selections served from the memo", reads)
	}
}

func TestClaudeImageSelectorBacksOffAFailedFetch(t *testing.T) {
	t.Parallel()
	pointed := selectorImage(t, strings.Repeat("a", 40), "2", "d")
	st := selectorStore(t, pointed)
	ward := newFakeWard(pointed.ImageRef)
	follower := testFollower(t, ward, refuseProof(t), time.Now, pointed.ImageRef)
	var (
		mu       sync.Mutex
		fetches  int
		fetchErr = errors.New("fetch refused")
	)
	memo := closeAtCleanup(t, newBaseInputsMemo(func(
		context.Context, int64, string, domain.ProjectImageInputLayout,
	) (domain.ProjectImageBaseInputs, error) {
		mu.Lock()
		defer mu.Unlock()
		fetches++
		return domain.ProjectImageBaseInputs{}, fetchErr
	}, slog.New(slog.DiscardHandler)))
	now := time.Date(2026, 11, 16, 12, 0, 0, 0, time.UTC)
	memo.now = func() time.Time { return now }
	selector := &claudeImageSelector{
		store: st, backend: ward, follower: follower,
		base: memo,
	}
	selectAt := func() error {
		t.Helper()
		_, err := selector.selectImage(t.Context(), "", selectorRevision, nil)
		return err
	}
	fetchCount := func() int {
		mu.Lock()
		defer mu.Unlock()
		return fetches
	}

	if err := selectAt(); !errors.Is(err, engine.ErrBaseInputsPending) {
		t.Fatalf("first select = %v, want pending", err)
	}
	memo.fetches.Wait()
	for _, elapsed := range []time.Duration{0, baseFetchRetryBackoff - time.Nanosecond} {
		now = now.Add(elapsed)
		err := selectAt()
		if !errors.Is(err, fetchErr) || !errors.Is(err, exec.ErrInputUnavailable) || errors.Is(err, engine.ErrBaseInputsPending) {
			t.Fatalf("select %s after the failure = %v, want the failure as input_unavailable", elapsed, err)
		}
	}
	if got := fetchCount(); got != 1 {
		t.Fatalf("fetched %d times within the backoff, want 1", got)
	}

	fetchErr = fmt.Errorf("checkout names another repository: %w", domain.ErrRepositoryIdentityMismatch)
	now = now.Add(time.Nanosecond)
	if err := selectAt(); !errors.Is(err, engine.ErrBaseInputsPending) {
		t.Fatalf("select once the backoff passed = %v, want a new fetch pending", err)
	}
	memo.fetches.Wait()
	if err := selectAt(); !errors.Is(err, domain.ErrRepositoryIdentityMismatch) {
		t.Fatalf("select after a mismatched fetch = %v, want the identity mismatch", err)
	}
	if got := fetchCount(); got != 2 {
		t.Fatalf("fetched %d times, want one retry after the backoff", got)
	}

	now = now.Add(baseFetchRetryBackoff)
	other := selectorRevision
	other.BaseSHA = strings.Repeat("c", 40)
	if _, err := selector.selectImage(t.Context(), "", other, nil); !errors.Is(err, engine.ErrBaseInputsPending) {
		t.Fatalf("select at another base = %v, want pending", err)
	}
	memo.fetches.Wait()
	memo.mu.Lock()
	failed := slices.Collect(maps.Keys(memo.failures))
	memo.mu.Unlock()
	if len(failed) != 1 || failed[0].baseSHA != other.BaseSHA {
		t.Fatalf("failures = %v, want only the newest base's", failed)
	}
}

func TestBaseInputsMemoDeadlineIsNotABaseOffItsBranch(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		layout := domain.ProjectImageInputLayout{Toolchain: domain.ProjectToolchainNPM}
		memo := newBaseInputsMemo(func(
			ctx context.Context, _ int64, _ string, _ domain.ProjectImageInputLayout,
		) (domain.ProjectImageBaseInputs, error) {
			<-ctx.Done()
			return domain.ProjectImageBaseInputs{}, fmt.Errorf("base is not on remote branch: %w: %w",
				publish.ErrRemoteMissingBase, errors.New("signal: killed"))
		}, slog.New(slog.DiscardHandler))
		defer func() { _ = memo.Close(context.Background()) }()

		if _, err := memo.lookup(selectorRepositoryID, selectorBase, layout); !errors.Is(err, engine.ErrBaseInputsPending) {
			t.Fatalf("lookup = %v, want pending", err)
		}
		memo.fetches.Wait()
		_, err := memo.lookup(selectorRepositoryID, selectorBase, layout)
		if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, publish.ErrRemoteMissingBase) {
			t.Fatalf("lookup after the deadline = %v, want the deadline and not a base off its branch", err)
		}
	})
}

func TestClaudeImageSelectorReportsABaseOffItsBranch(t *testing.T) {
	t.Parallel()
	pointed := selectorImage(t, strings.Repeat("a", 40), "2", "d")
	st := selectorStore(t, pointed)
	ward := newFakeWard(pointed.ImageRef)
	follower := testFollower(t, ward, refuseProof(t), time.Now, pointed.ImageRef)
	fetchErr := fmt.Errorf("base is not on remote branch: %w: %w",
		publish.ErrRemoteMissingBase, errors.New("git: fatal: remote said something"))
	memo := closeAtCleanup(t, newBaseInputsMemo(func(
		context.Context, int64, string, domain.ProjectImageInputLayout,
	) (domain.ProjectImageBaseInputs, error) {
		return domain.ProjectImageBaseInputs{}, fetchErr
	}, slog.New(slog.DiscardHandler)))
	now := time.Date(2026, 11, 16, 12, 0, 0, 0, time.UTC)
	memo.now = func() time.Time { return now }
	selector := &claudeImageSelector{
		store: st, backend: ward, follower: follower,
		base: memo,
	}

	if _, err := selector.selectImage(t.Context(), "", selectorRevision, nil); !errors.Is(err, engine.ErrBaseInputsPending) {
		t.Fatalf("first select = %v, want pending", err)
	}
	memo.fetches.Wait()
	for _, elapsed := range []time.Duration{0, baseFetchRetryBackoff - time.Nanosecond} {
		now = now.Add(elapsed)
		_, err := selector.selectImage(t.Context(), "", selectorRevision, nil)
		if !errors.Is(err, engine.ErrRunBaseLeftBranch) || errors.Is(err, exec.ErrInputUnavailable) ||
			errors.Is(err, publish.ErrRemoteMissingBase) {
			t.Fatalf("select %s after the fetch = %v, want only the base-left-branch refusal", elapsed, err)
		}
		if !strings.Contains(err.Error(), selectorRevision.BaseSHA) || strings.Contains(err.Error(), "git:") {
			t.Fatalf("select error = %q, want the base named and the transport's text left out", err)
		}
	}
}

func TestBaseInputsMemoFetchDeadline(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		layout := domain.ProjectImageInputLayout{Toolchain: domain.ProjectToolchainNPM}
		stall := newStallingBaseInputs(map[string]string{selectorBase: "2"})
		memo := newBaseInputsMemo(stall.observe, slog.New(slog.DiscardHandler))
		defer func() { _ = memo.Close(context.Background()) }()
		start := time.Now()

		if _, err := memo.lookup(selectorRepositoryID, selectorBase, layout); !errors.Is(err, engine.ErrBaseInputsPending) {
			t.Fatalf("lookup = %v, want pending", err)
		}
		memo.fetches.Wait()
		if elapsed := time.Since(start); elapsed != baseFetchTimeout {
			t.Fatalf("the fetch ended after %s, want its %s deadline", elapsed, baseFetchTimeout)
		}
		if _, err := memo.lookup(selectorRepositoryID, selectorBase, layout); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("lookup after the deadline = %v, want the deadline served", err)
		}
		if reads := stall.inputs.readsOf(selectorBase); reads != 1 {
			t.Fatalf("base fetched %d times, want the failure served without a new fetch", reads)
		}
	})
}

func TestBaseInputsMemoCloseJoinsItsFetch(t *testing.T) {
	t.Parallel()
	layout := domain.ProjectImageInputLayout{Toolchain: domain.ProjectToolchainNPM}
	stall := newStallingBaseInputs(map[string]string{selectorBase: "2"})
	memo := newBaseInputsMemo(stall.observe, slog.New(slog.DiscardHandler))
	if _, err := memo.lookup(selectorRepositoryID, selectorBase, layout); !errors.Is(err, engine.ErrBaseInputsPending) {
		t.Fatalf("lookup = %v, want pending", err)
	}
	<-stall.started
	if err := memo.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-stall.ended:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("the fetch ended with %v, want it canceled", err)
		}
	default:
		t.Fatal("Close returned before the fetch did")
	}
	memo.mu.Lock()
	stored, failed := len(memo.inputs), len(memo.failures)
	memo.mu.Unlock()
	if stored != 0 || failed != 0 {
		t.Fatalf("memo holds %d inputs and %d failures after Close, want a canceled fetch to store nothing", stored, failed)
	}
	if _, err := memo.lookup(selectorRepositoryID, selectorBase, layout); !errors.Is(err, engine.ErrBaseInputsPending) {
		t.Fatalf("lookup after Close = %v, want pending", err)
	}
	memo.fetches.Wait()
	if reads := stall.inputs.readsOf(selectorBase); reads != 1 {
		t.Fatalf("base fetched %d times, want no fetch started after Close", reads)
	}

	restarted := closeAtCleanup(t, newBaseInputsMemo(stall.observe, slog.New(slog.DiscardHandler)))
	if _, err := restarted.lookup(selectorRepositoryID, selectorBase, layout); !errors.Is(err, engine.ErrBaseInputsPending) {
		t.Fatalf("lookup after a restart = %v, want a new fetch pending", err)
	}
	<-stall.started
	if reads := stall.inputs.readsOf(selectorBase); reads != 2 {
		t.Fatalf("base fetched %d times, want it fetched again after the restart", reads)
	}
}

func TestAHostProofRecoveryRetriesHeldCordonedProofsAfterTheirRetriesRanOut(t *testing.T) {
	t.Parallel()
	image := "ghcr.io/owner/project@sha256:" + domain.ImageRef(strings.Repeat("a", 64))
	synctest.Test(t, func(t *testing.T) {
		var held, rechecks atomic.Int32
		results := []error{testAdapterProofOverran(), testAdapterProofOverran(), nil}
		ward := newFakeWard()
		follower := newConformanceFollower(followerConfig{
			Ledger: ward, Retire: ward.retire, Prove: refuseProof(t), Start: image, Now: time.Now,
			Logger: slog.New(slog.DiscardHandler),
			ProveAdapter: func(context.Context, domain.ImageRef) error {
				t.Error("a host recovery re-proved the image's adapter")
				return nil
			},
			ProveHeld: func(context.Context) (bool, error) {
				n := held.Add(1)
				if int(n) > len(results) {
					return false, nil
				}
				return true, results[n-1]
			},
			AfterProof: func(context.Context) { rechecks.Add(1) },
		})
		t.Cleanup(func() { _ = follower.Close(context.Background()) })
		follower.mu.Lock()
		follower.retries = adapterProofRetries + 1
		follower.mu.Unlock()

		follower.afterHostProof()
		time.Sleep(24 * time.Hour)
		synctest.Wait()
		if held.Load() != 3 || rechecks.Load() != 2 {
			t.Fatalf("held proof runs = %d, writer-role rechecks = %d; want the recovery to retry held proofs until they pass",
				held.Load(), rechecks.Load())
		}
	})
}
