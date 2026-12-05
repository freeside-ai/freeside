package engine

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
	"github.com/freeside-ai/freeside/daemon/internal/verify"
)

func TestReentryStopOffersNoTrustReevaluation(t *testing.T) {
	t.Parallel()
	if slices.Contains(reentryStopActions, domain.ActionRerunTrustEvaluation) {
		t.Fatalf("re-entry stop actions = %v, want no trust re-evaluation", reentryStopActions)
	}
}

func TestQuotedWithinRepairsASplitCharacter(t *testing.T) {
	t.Parallel()
	got, err := strconv.Unquote(quotedWithin("abécd", 3))
	if err != nil {
		t.Fatal(err)
	}
	if !utf8.ValidString(got) || got != "ab..." {
		t.Fatalf("quotedWithin cut = %q, want the split character dropped", got)
	}
}

func TestReentryCheckpointLoaderRefusesAnotherEvaluatedCommit(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	successor := reentrySuccessorForTest(
		productionReadyItemID("run-reentry"), domain.ReadinessInvalidationBaseAdvanced)
	task := newReentryTask("project-reentry", successor)
	binding := productionBinding{image: domain.ProjectImage{ID: "sha256:image", RecipeDigest: "sha256:recipe"}}
	binding.admission.Base.BaseSHA = successor.Reentry.BaseSHA
	binding.evaluatedSHA = strings.Repeat("9", 40)
	raw, err := json.MarshalIndent(verify.Report{
		HeadSHA: task.HeadSHA, BaseSHA: successor.Reentry.BaseSHA, EvaluatedSHA: binding.evaluatedSHA,
		RecipeDigest: binding.image.RecipeDigest, Outcome: verify.OutcomePassed,
	}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	raw = append(raw, '\n')
	artifacts := []domain.Artifact{{
		Type: domain.ArtifactKindVerificationReport, Digest: domain.Digest(contentaddr.Sum(raw)),
		Provenance: domain.Provenance{ProducerInvocationID: task.verificationInvocationID()},
	}}
	evidence, err := domain.ComputeEvidenceSnapshotDigest(artifacts)
	if err != nil {
		t.Fatal(err)
	}
	recorded := productionReentryCheckpoint{
		Version: productionReentryCheckpointVersion, TaskKey: task.intentKey(),
		BaseSHA: successor.Reentry.BaseSHA, HeadSHA: task.HeadSHA, EvaluatedSHA: strings.Repeat("8", 40),
		ProjectImage: "sha256:image", TreeSHA: strings.Repeat("7", 40),
		Outcome: domain.VerificationPassed, RecipeDigest: "sha256:recipe",
		EvidenceSnapshotDigest: evidence, Artifacts: artifacts,
	}
	payload, err := json.Marshal(recorded)
	if err != nil {
		t.Fatal(err)
	}
	st := storetest.Open(t, filepath.Join(t.TempDir(), "store.db"), store.Options{})
	if err := st.WriteInternal(ctx, func(tx *store.InternalTx) error {
		_, _, err := tx.RecordInbox(ctx, task.reentryCheckpointKey(), productionReentryCheckpointKind, payload)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	w := &productionPublicationWorkflow{store: st, artifacts: &findingAdjudicationArtifactStore{
		bodies: map[domain.Digest][]byte{artifacts[0].Digest: raw},
	}}
	if _, found, err := w.loadReentryCheckpoint(ctx, task.reentryCheckpointKey(), task, binding); found ||
		!errors.Is(err, domain.ErrParentKeyMismatch) {
		t.Fatalf("checkpoint of another evaluated commit = (%t, %v), want a refused contradiction", found, err)
	}
}

func TestOriginalCheckpointLoaderRefusesAReentryKindBeforeDecoding(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	successor := reentrySuccessorForTest(
		productionReadyItemID("run-reentry"), domain.ReadinessInvalidationBaseAdvanced)
	task := newReentryTask("project-reentry", successor)
	st := storetest.Open(t, filepath.Join(t.TempDir(), "store.db"), store.Options{})
	if err := st.WriteInternal(ctx, func(tx *store.InternalTx) error {
		_, _, err := tx.RecordInbox(ctx, task.verificationCheckpointKey(), productionReentryCheckpointKind, []byte(`{}`))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	w := &productionPublicationWorkflow{store: st}
	_, found, err := w.loadCheckpoint(ctx, task, productionBinding{})
	if found || !errors.Is(err, domain.ErrParentKeyMismatch) || err.Error() != domain.ErrParentKeyMismatch.Error() {
		t.Fatalf("original loader on a re-entry row = (%t, %v), want the kind refused before decoding", found, err)
	}
}

func TestReentryHeadCycleTakesNoBaseServingFallback(t *testing.T) {
	t.Parallel()
	f := newReentryImageFixture(t)
	binding := f.binding()
	binding.admission.Base.BaseSHA = f.base
	task := productionPublicationTask{RunID: "reentry-run", HeadSHA: f.merge}
	bound, err := f.lane.bindReentryImage(t.Context(), task, binding, f.repo.dir, f.merge)
	if !errors.Is(err, domain.ErrProjectImageIncompatible) || bound.rebuilt != nil {
		t.Fatalf("head-verifying bind = (%v, %v), want the admitted image refused with no fallback", bound.rebuilt, err)
	}
}

func TestReentryUnreadableManifestIsServedByNoImage(t *testing.T) {
	t.Parallel()
	f := newReentryImageFixture(t)
	manifest := filepath.Join(f.repo.dir, "package.json")
	if err := os.Remove(manifest); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("package-lock.json", manifest); err != nil {
		t.Fatal(err)
	}
	linked := f.repo.commit(map[string]string{})
	bound, found, err := f.lane.bindBaseServingImage(t.Context(), f.binding(), f.repo.dir, linked, f.merge)
	if err != nil || found || bound.rebuilt != nil {
		t.Fatalf("bind at an unreadable manifest = (%v, %t, %v), want nothing served and no error", bound.rebuilt, found, err)
	}
}
