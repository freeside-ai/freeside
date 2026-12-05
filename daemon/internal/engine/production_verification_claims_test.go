package engine

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/importer"
	"github.com/freeside-ai/freeside/daemon/internal/projectimage"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/verify"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
)

func TestHostRefusedVerificationEvidenceConvergesOnReplay(t *testing.T) {
	t.Parallel()
	admitted := rebuildTestImage(t, nil)
	recordedAt := time.Date(2026, 11, 28, 11, 0, 0, 0, time.UTC)
	binding := productionBinding{image: admitted, export: domain.ExecutionExport{RecordedAt: recordedAt}}
	task := productionPublicationTask{RunID: "run-host-refused", VerificationID: "inv-verification"}
	unavailable := &hostVerificationUnavailable{refusal: errors.New("no executor admitted")}
	approved := map[domain.Digest]bool{admitted.RecipeDigest: true}
	first, err := hostVerificationRefusedVerification(task, binding, strings.Repeat("c", 40), unavailable, approved)
	if err != nil {
		t.Fatal(err)
	}
	replay, err := hostVerificationRefusedVerification(task, binding, strings.Repeat("c", 40), unavailable, approved)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(first, replay) {
		t.Fatalf("a replayed host refusal differs:\n%+v\n%+v", first.Evidence[0].Artifact, replay.Evidence[0].Artifact)
	}
	if got := first.Evidence[0].Artifact.Metadata.CreatedAt; !got.Equal(recordedAt) {
		t.Fatalf("evidence created at %s, want the export's %s", got, recordedAt)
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
		launchBound: ward.LaunchBound{BudgetMiB: budgetMiB, RuntimeVersion: ward.RuntimeNone},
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
	size := ward.DefaultLaunchSize(ward.LaunchVerification).MemoryMiB
	w, task, _ := productionVerificationClaimsWorkflow(t, 2*size)
	binding := productionBinding{recipeBinding: &domain.RecipeBinding{CommitSHA: strings.Repeat("a", 40)}}
	end, err := w.reserveVerification(t.Context(), task, binding)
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
	end, err := w.reserveVerification(t.Context(), task, productionBinding{})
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

func TestUnprovenRebuildContainerKeepsTheVerificationReservation(t *testing.T) {
	t.Parallel()
	for name, bound := range map[string]bool{"bound": true, "unbound": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rf := newReleaseFixture(t, bound)
			roomErr := fmt.Errorf("builder vm: %w", projectimage.ErrContainerAbsenceUnproven)
			if err := rf.release(t, roomErr); err != nil || !rf.held(t) {
				t.Fatalf("unproven builder: release = %v, held = %v", err, rf.held(t))
			}
		})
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
	binding := productionBinding{recipeBinding: &domain.RecipeBinding{CommitSHA: commit}}
	_, err := w.verificationRooms(t.Context(), productionPublicationTask{}, binding, nil,
		[]byte("not a recipe"), nil, commit)
	if !errors.Is(err, verify.ErrRecipeInvalid) || !strings.Contains(err.Error(), commit) {
		t.Fatalf("no-image unparsable recipe = %v, want the parse refusal at the binding commit", err)
	}
}

func TestSlotVerificationThatNeverWaitedCommitsNoWrite(t *testing.T) {
	t.Parallel()
	w, task, _ := productionVerificationClaimsWorkflow(t, 0)
	changed := w.store.RevisionChanged()
	if err := w.settleOtherChecks(t.Context(), task, ""); err != nil {
		t.Fatal(err)
	}
	select {
	case <-changed:
		t.Fatal("a slot verification that never waited committed a write")
	default:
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

func productionVerificationClaimsFirstCycle(f reentryImageFixture, base string) productionBinding {
	binding := f.binding()
	binding.admission.Base.BaseSHA = base
	return binding
}

func TestFirstCycleAdmittedImageTheGateNowRefusesIsAParentKeyMismatch(t *testing.T) {
	t.Parallel()
	f := newReentryImageFixture(t)
	_, refusal, err := f.lane.bindFirstCycleImage(t.Context(), productionPublicationTask{},
		productionVerificationClaimsFirstCycle(f, f.base), importer.Result{CommitSHA: f.merge}, f.repo.dir)
	if !errors.Is(err, domain.ErrParentKeyMismatch) || !errors.Is(err, domain.ErrProjectImageIncompatible) || refusal != nil {
		t.Fatalf("refused admitted image = %v, %v; want a parent-key mismatch, not a hold or refusal", refusal, err)
	}
}

func TestFirstCycleBoundRebuiltImageTheGateNowRefusesIsAParentKeyMismatch(t *testing.T) {
	t.Parallel()
	f := newReentryImageFixture(t)
	binding := productionVerificationClaimsFirstCycle(f, f.admitted.CommitSHA)
	binding.rebuilt = &f.served
	binding.resolvedPolicy.Keys = []domain.PolicyKey{{Key: domain.RegistrySetPolicyKey, Value: `["registry.npmjs.org"]`}}
	f.lane.preparationDigest = domain.Digest("sha256:" + strings.Repeat("6", 64))
	_, refusal, err := f.lane.bindFirstCycleImage(t.Context(), productionPublicationTask{},
		binding, importer.Result{CommitSHA: f.base}, f.repo.dir)
	if !errors.Is(err, domain.ErrParentKeyMismatch) || !errors.Is(err, domain.ErrProjectImageIncompatible) || refusal != nil {
		t.Fatalf("refused bound rebuilt image = %v, %v; want a parent-key mismatch", refusal, err)
	}
}
