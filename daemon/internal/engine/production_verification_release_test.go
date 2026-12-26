package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/verify"
)

var errProbeRollback = errors.New("probe rollback")

type releaseFixture struct {
	w      *productionPublicationWorkflow
	task   productionPublicationTask
	budget int
	size   int
	at     time.Time
}

func newReleaseFixture(t *testing.T) *releaseFixture {
	t.Helper()
	f := newSpecificationFixture(t, false, 4)
	f.submit(t)
	runID := domain.RunID("specification-run")
	run, err := f.run(runID)
	if err != nil {
		t.Fatal(err)
	}
	size := runnerio.DefaultLaunchSize(runnerio.LaunchVerification).MemoryMiB
	rf := &releaseFixture{
		task:   productionPublicationTask{RunID: runID, ProjectID: run.ProjectID, VerificationID: "inv-verification"},
		budget: size + size/2, size: size, at: *f.now,
	}
	rf.w = &productionPublicationWorkflow{
		store: f.store, attention: f.signet, now: func() time.Time { return *f.now },
		launchBound: runnerio.LaunchBound{BudgetMiB: rf.budget, RuntimeVersion: runnerio.RuntimeNone},
	}
	reservation := domain.LaunchReservation{
		InvocationID: rf.task.verificationInvocationID(), RunID: runID,
		Kind: domain.ReservationVerification, MemoryMiB: size,
	}
	if err := f.store.Write(t.Context(), func(tx *store.WriteTx) error {
		return tx.RequireMachineCapacity(t.Context(), rf.budget, reservation, rf.at)
	}); err != nil {
		t.Fatal(err)
	}
	return rf
}

func (rf *releaseFixture) held(t *testing.T) bool {
	t.Helper()
	probe := domain.LaunchReservation{
		InvocationID: "inv-probe", RunID: rf.task.RunID, Kind: domain.ReservationVerification, MemoryMiB: rf.size,
	}
	var refused error
	err := rf.w.store.Write(t.Context(), func(tx *store.WriteTx) error {
		refused = tx.RequireMachineCapacity(t.Context(), rf.budget, probe, rf.at)
		return errProbeRollback
	})
	if !errors.Is(err, errProbeRollback) {
		t.Fatal(err)
	}
	if refused != nil && !errors.Is(refused, domain.ErrMachineCapacity) {
		t.Fatal(refused)
	}
	return refused != nil
}

func TestVerificationReleaseOutlivesACanceledPass(t *testing.T) {
	t.Parallel()
	rf := newReleaseFixture(t)
	if !rf.held(t) {
		t.Fatal("the fixture's reservation is not held")
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if err := rf.w.releaseVerification(canceled, rf.task); err != nil || rf.held(t) {
		t.Fatalf("release = %v, held = %v", err, rf.held(t))
	}
}

type (
	fakeTransport struct{ PublicationTransport }
	fakeArtifacts struct{ ArtifactStore }
)

func TestProductionPublicationPreparesVerifyScratchDir(t *testing.T) {
	t.Parallel()
	f := newSpecificationFixture(t, false, 4)
	cfg := ProductionPublicationConfig{
		WorkDir: t.TempDir(), Transport: fakeTransport{}, Publisher: &publish.Publisher{},
		Artifacts: fakeArtifacts{}, HoldOnly: true,
		NewRoom: func(domain.ProjectImage, runnerio.ContainerSize) (ProductionVerificationRoom, error) {
			return nil, errors.New("unused")
		},
		ReviewRecovery: func(context.Context) error { return nil },
	}
	if _, err := newProductionPublicationWorkflow(f.store, f.signet, cfg); err == nil {
		t.Fatal("an empty verification scratch directory was accepted")
	}
	cfg.VerifyScratchDir = t.TempDir()
	stale := filepath.Join(cfg.VerifyScratchDir, verify.ScratchPrefix+"stale")
	if err := os.Mkdir(stale, 0o700); err != nil {
		t.Fatal(err)
	}
	w, err := newProductionPublicationWorkflow(f.store, f.signet, cfg)
	if err != nil {
		t.Fatalf("named scratch directory: %v", err)
	}
	if w.verifyScratchDir != cfg.VerifyScratchDir {
		t.Errorf("workflow scratch = %q, want %q", w.verifyScratchDir, cfg.VerifyScratchDir)
	}
	if _, err := os.Stat(stale); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("stale scratch survived construction: %v", err)
	}
}

func productionVerificationClaimsWorkflow(
	t *testing.T, budgetMiB int,
) (*productionPublicationWorkflow, productionPublicationTask, specificationFixture) {
	t.Helper()
	f := newSpecificationFixture(t, false, 4)
	f.submit(t)
	runID := domain.RunID("specification-run")
	run, err := f.run(runID)
	if err != nil {
		t.Fatal(err)
	}
	w := &productionPublicationWorkflow{
		store: f.store, attention: f.signet, now: func() time.Time { return *f.now }, running: NewRunningWork(),
		launchBound: runnerio.LaunchBound{BudgetMiB: budgetMiB, RuntimeVersion: runnerio.RuntimeNone},
	}
	return w, productionPublicationTask{RunID: runID, ProjectID: run.ProjectID, VerificationID: "inv-verification"}, f
}

func productionVerificationClaimsOpenReservations(t *testing.T, st *store.Store) []domain.LaunchReservation {
	t.Helper()
	var open []domain.LaunchReservation
	if err := st.Read(t.Context(), func(tx *store.ReadTx) error {
		var err error
		open, err = tx.ListOpenVerificationReservations(t.Context())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return open
}

func TestNoImageVerificationReservesNoMemoryUnderABudget(t *testing.T) {
	t.Parallel()
	size := runnerio.DefaultLaunchSize(runnerio.LaunchVerification).MemoryMiB
	w, task, _ := productionVerificationClaimsWorkflow(t, 2*size)
	binding := productionBinding{recipeBinding: &domain.RecipeBinding{CommitSHA: strings.Repeat("a", 40)}}
	_, end, err := w.reserveVerification(t.Context(), task, binding)
	if err != nil {
		t.Fatal(err)
	}
	end()
	if open := productionVerificationClaimsOpenReservations(t, w.store); len(open) != 0 {
		t.Fatalf("a no-image job reserved %+v, want no reservation", open)
	}
}

func TestUnbudgetedVerificationLeavesAMachineCapacityHoldInPlace(t *testing.T) {
	t.Parallel()
	w, task, f := productionVerificationClaimsWorkflow(t, 0)
	at := f.now.UTC()
	if err := w.store.Write(t.Context(), func(tx *store.WriteTx) error {
		return tx.RecordRunHold(t.Context(), domain.RunHoldObservation{
			RunID: task.RunID, Reason: domain.HoldMachineCapacity, FirstObservedAt: at, LastObservedAt: at,
			MachineCapacity: &domain.MachineCapacityHold{ReservationMiB: 2048, ReservedMiB: 2048, BudgetMiB: 3072},
		})
	}); err != nil {
		t.Fatal(err)
	}
	_, end, err := w.reserveVerification(t.Context(), task, productionBinding{})
	if err != nil {
		t.Fatal(err)
	}
	end()
	if hold := storedRunHold(t, w.store, task.RunID); hold == nil || hold.Reason != domain.HoldMachineCapacity {
		t.Fatalf("hold after an unbudgeted reserve = %+v, want the machine_capacity hold untouched", hold)
	}
	if open := productionVerificationClaimsOpenReservations(t, w.store); len(open) != 0 {
		t.Fatalf("an unbudgeted job reserved %+v", open)
	}
}

type productionVerificationClaimsDroppingStore struct{}

func (productionVerificationClaimsDroppingStore) Put(domain.Digest, io.Reader) (bool, error) {
	return true, nil
}

func (productionVerificationClaimsDroppingStore) Open(domain.Digest) (io.ReadCloser, error) {
	return nil, fs.ErrNotExist
}

func TestNoImageUnparsableRecipeIsRefusedByItsOwnParse(t *testing.T) {
	t.Parallel()
	w := &productionPublicationWorkflow{}
	commit := strings.Repeat("a", 40)
	binding := productionBinding{
		recipeBinding: &domain.RecipeBinding{CommitSHA: strings.Repeat("b", 40)},
		admission:     domain.ExecutionAdmission{Base: domain.BaseRevision{BaseSHA: commit}},
	}
	_, err := w.verificationRooms(t.Context(), productionPublicationTask{}, binding, nil,
		[]byte("not a recipe"), nil, commit)
	if !errors.Is(err, verify.ErrRecipeInvalid) || !strings.Contains(err.Error(), commit) {
		t.Fatalf("no-image unparsable recipe = %v, want the parse refusal at the cycle base commit", err)
	}
}

func TestVerificationEvidenceTheStoreLostIsRefusedBeforeTheCheckpoint(t *testing.T) {
	t.Parallel()
	content := []byte("evidence body")
	digest := domain.Digest(contentaddr.Sum(content))
	w := &productionPublicationWorkflow{artifacts: productionVerificationClaimsDroppingStore{}}
	_, err := w.storeVerificationEvidence([]verify.Evidence{{
		Artifact: domain.Artifact{ID: "artifact-lost", Digest: digest}, Content: content,
	}})
	if !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("store evidence the store dropped = %v, want the read-back to refuse it", err)
	}
}

func TestReentryHistoryRefusalStopsWithTheRefusalLine(t *testing.T) {
	t.Parallel()
	task := productionPublicationTask{HeadSHA: strings.Repeat("d", 40)}
	base := strings.Repeat("e", 40)
	refused := &selfCheckHistoryRefused{argv0: "git-log-check"}
	reason, stops := reentryHistoryRefusedReason(task, base, fmt.Errorf("verify: %w", refused))
	if !stops || !strings.Contains(reason, selfCheckHistoryRefusedLine(refused)) ||
		!strings.Contains(reason, task.HeadSHA) || !strings.Contains(reason, base) {
		t.Fatalf("reentry history refusal = %q, %t; want a stop naming the refusal line, head, and base", reason, stops)
	}
	if reason, stops := reentryHistoryRefusedReason(task, base, errors.New("room failed")); stops || reason != "" {
		t.Fatalf("another error = %q, %t; want no stop", reason, stops)
	}
}

func TestStoreVerificationEvidenceRefusesToNameBytesTheStoreDoesNotHold(t *testing.T) {
	t.Parallel()
	body := []byte("verifier report")
	evidence := []verify.Evidence{{
		Artifact: domain.Artifact{ID: "report", Digest: domain.Digest(contentaddr.Sum(body))},
		Content:  body,
	}}
	w := &productionPublicationWorkflow{artifacts: publicationCoreDroppingArtifactStore{}}
	if artifacts, err := w.storeVerificationEvidence(evidence); err == nil {
		t.Fatalf("storeVerificationEvidence() = %v, nil; want a refusal before the checkpoint names the report", artifacts)
	}
}

type publicationCoreDroppingArtifactStore struct{}

func (publicationCoreDroppingArtifactStore) Put(domain.Digest, io.Reader) (bool, error) {
	return true, nil
}

func (publicationCoreDroppingArtifactStore) Open(domain.Digest) (io.ReadCloser, error) {
	return nil, os.ErrNotExist
}
