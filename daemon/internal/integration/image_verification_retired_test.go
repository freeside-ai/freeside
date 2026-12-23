package integration_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const imageProjectFix = "freesided onboard <owner/name> -no-image"

func (p *productionPublicationHarness) retireWard(t *testing.T) {
	t.Helper()
	p.restartDurableState(t)
	p.wardRetired = true
	p.workflow = p.newEngine(t, productionCrashSeams{}, true)
	p.room.reads, p.room.runs, p.room.sizes = 0, 0, nil
}

func (p *productionPublicationHarness) assertNoRoomAndNoRetry(t *testing.T) {
	t.Helper()
	for range 2 {
		p.now = p.now.Add(time.Hour)
		if result, err := p.reconcileLanes(); err != nil || result != (engine.ReconcileResult{}) {
			t.Fatalf("pass after the refusal = %#v, %v; want nothing left to do", result, err)
		}
	}
	if p.room.reads != 0 || p.room.runs != 0 || len(p.room.sizes) != 0 {
		t.Fatalf("a refused verification built %d rooms, read %d recipes, ran %d commands",
			len(p.room.sizes), p.room.reads, p.room.runs)
	}
}

func (p *productionPublicationHarness) failedVerifications(t *testing.T) int {
	t.Helper()
	failures := 0
	for _, milestone := range observeProductionRun(t, p.store, p.runID).Milestones {
		if milestone.Kind == domain.MilestoneVerificationFailed {
			failures++
		}
	}
	return failures
}

func TestImageBoundFirstCycleRecordsOneRefusedVerification(t *testing.T) {
	t.Parallel()
	p := newProductionPublicationHarness(t, "")
	p.startAndRecordExport(t)
	p.retireWard(t)
	result, err := p.reconcileLanes()
	if err != nil || result.BlockedItemsCreated != 1 || result.ReadyItemsCreated != 0 ||
		result.PublicationTasksCompleted != 1 {
		t.Fatalf("refused cycle = %#v, %v", result, err)
	}
	p.assertNoRoomAndNoRetry(t)
	blocked, text := p.blockedEvidenceText(t, domain.ProductionBlockedItemID(p.runID))
	if blocked.PublishBlock == nil || blocked.PublishBlock.TrustRule == nil ||
		*blocked.PublishBlock.TrustRule != domain.TrustRuleVerificationFailed {
		t.Fatalf("blocked item = %#v, want a failed verification", blocked)
	}
	for _, want := range []string{"Verification refused: ", string(p.image.ImageRef), "retired", p.replay.HeadSHA, imageProjectFix} {
		if !strings.Contains(text, want) {
			t.Errorf("evidence does not name %q:\n%s", want, text)
		}
	}
	if failures := p.failedVerifications(t); failures != 1 {
		t.Fatalf("recorded %d failed verifications over three passes, want one", failures)
	}
	if refs, prs := p.forge.Counts(); refs != 0 || prs != 0 {
		t.Fatalf("a refused verification published %d refs, %d PRs", refs, prs)
	}
}

func TestImageBoundReentryStopsBeforeItVerifies(t *testing.T) {
	t.Parallel()
	p := newProductionPublicationHarness(t, "")
	p.publishReady(t)
	pushed := p.pushToPullRequest(t, "FOLLOWUP.md", "pushed after readiness\n")
	if _, started := p.invalidateReady(t, domain.ReadinessInvalidation{
		Reason: domain.ReadinessInvalidationHeadChanged, Bound: p.replay.HeadSHA, Observed: pushed,
	}); !started {
		t.Fatal("a head change started no re-entry")
	}
	refs, prs := p.forge.Counts()
	p.retireWard(t)
	result, err := p.reconcileLanes()
	if err != nil || result.BlockedItemsCreated != 1 || result.ReadyItemsCreated != 0 {
		t.Fatalf("refused re-entry = %#v, %v", result, err)
	}
	p.assertNoRoomAndNoRetry(t)
	stop := p.reentryStopItem(t)
	for _, want := range []string{pushed, string(p.image.ImageRef), "retired", imageProjectFix} {
		if !strings.Contains(stop.Reason, want) {
			t.Errorf("stop reason does not name %q: %s", want, stop.Reason)
		}
	}
	if gotRefs, gotPRs := p.forge.Counts(); gotRefs != refs || gotPRs != prs {
		t.Fatalf("a refused re-entry changed the forge: %d refs, %d PRs, want %d and %d", gotRefs, gotPRs, refs, prs)
	}
}

func TestImageBoundHandoffPublishesNothing(t *testing.T) {
	t.Parallel()
	p := newProductionPublicationHarness(t, "")
	p.startAndRecordExport(t)
	tip, _ := p.advanceBaseBeforePublication(t, "UPSTREAM.md", "upstream change\n")
	p.failHandoffVerification(t, func(room *productionRoom) { room.runErr = errors.New("room lost") })
	if _, err := p.reconcileLanes(); err != nil {
		t.Fatal(err)
	}
	if p.room.runs != 2 {
		t.Fatalf("ran %d verifications, want the candidate's and the handoff's lost one", p.room.runs)
	}
	p.room.runErr = nil
	p.retireWard(t)
	p.now = p.now.Add(time.Hour)
	result, err := p.reconcileLanes()
	if err != nil || result.BlockedItemsCreated != 1 || result.ReadyItemsCreated != 0 {
		t.Fatalf("refused handoff = %#v, %v", result, err)
	}
	p.assertNoRoomAndNoRetry(t)
	text := p.assertHandoffStopEvidence(t, tip, "Verification refused: ")
	for _, want := range []string{string(p.image.ImageRef), "retired", "nothing was published", imageProjectFix} {
		if !strings.Contains(text, want) {
			t.Errorf("evidence does not name %q:\n%s", want, text)
		}
	}
}

func (p *productionPublicationHarness) recordRebuiltImage(t *testing.T) domain.ProjectImage {
	t.Helper()
	rebuilt, err := domain.NewProjectImage(domain.ProjectImageInput{
		Repository: p.image.Repository, RepositoryID: p.image.RepositoryID,
		CommitSHA: p.replay.HeadSHA, RecipeDigest: p.image.RecipeDigest,
		PreparationCommand: []string{"/usr/local/bin/freeside-project-prepare"},
		BaseImageRef:       p.image.BaseImageRef,
		ImageRef:           domain.ImageRef("ghcr.io/freeside-ai/project@sha256:" + strings.Repeat("3", 64)),
		Environment:        p.bakedEnvironment(),
	})
	if err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(map[string]string{
		"version": "1", "run_id": string(p.runID), "verified_sha": p.replay.HeadSHA,
		"admitted_image": string(p.image.ID), "project_image": string(rebuilt.ID),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.store.WriteInternal(p.ctx, func(tx *store.InternalTx) error {
		if err := tx.RecordProjectImage(p.ctx, rebuilt); err != nil {
			return err
		}
		_, _, err := tx.RecordInbox(p.ctx, "production-rebuild-image/"+string(p.runID)+"/"+p.replay.HeadSHA,
			"production_rebuild_image", payload)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	p.rebuiltImages = map[domain.Digest]bool{rebuilt.ID: true}
	return rebuilt
}

func TestACheckpointNamingARebuiltImageAuthenticatesFromItsRecord(t *testing.T) {
	t.Parallel()
	crash := productionCrashSeams{afterVerification: func() error { return errors.New("injected process loss") }}

	t.Run("the record it was verified under", func(t *testing.T) {
		t.Parallel()
		p := newProductionPublicationHarness(t, "")
		p.startAndRecordExport(t)
		rebuilt := p.recordRebuiltImage(t)
		p.workflow = p.newEngine(t, crash, true)
		if _, err := p.reconcileLanes(); err == nil {
			t.Fatal("the crash seam after verification did not interrupt the cycle")
		}
		if got := p.verificationCheckpointImage(t); got != rebuilt.ID {
			t.Fatalf("checkpoint names image %s, want the recorded %s", got, rebuilt.ID)
		}
		p.restartDurableState(t)
		p.workflow = p.newEngine(t, productionCrashSeams{}, true)
		runs := p.room.runs
		if result, err := p.reconcileLanes(); err != nil || result.ReadyItemsCreated != 1 {
			t.Fatalf("resumed cycle = %#v, %v", result, err)
		}
		if p.room.runs != runs {
			t.Fatalf("the resumed cycle verified again: %d more runs", p.room.runs-runs)
		}
	})

	t.Run("a record that disagrees with it", func(t *testing.T) {
		t.Parallel()
		p := newProductionPublicationHarness(t, "")
		p.startAndRecordExport(t)
		p.workflow = p.newEngine(t, crash, true)
		if _, err := p.reconcileLanes(); err == nil {
			t.Fatal("the crash seam after verification did not interrupt the cycle")
		}
		p.restartDurableState(t)
		p.recordRebuiltImage(t)
		p.workflow = p.newEngine(t, productionCrashSeams{}, true)
		if result, err := p.reconcileLanes(); !errors.Is(err, domain.ErrParentKeyMismatch) || result.ReadyItemsCreated != 0 {
			t.Fatalf("a checkpoint its record contradicts = %#v, %v; want it refused", result, err)
		}
	})
}

func TestImageCheckRefusesBeforeAnUnreadableAdmittedProfileBlocks(t *testing.T) {
	t.Parallel()
	p := newProductionPublicationHarness(t, "")
	p.startAndRecordExport(t)
	staleAdmittedTrustProfile(t, p)
	if err := p.store.WriteInternal(p.ctx, func(tx *store.InternalTx) error {
		_, _, err := tx.RecordInbox(p.ctx, "production-rebuild-image/"+string(p.runID)+"/"+p.replay.HeadSHA,
			"production_rebuild_intent", []byte(`{}`))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	p.workflow = p.newEngine(t, productionCrashSeams{}, true)
	result, err := p.reconcileLanes()
	if !errors.Is(err, domain.ErrParentKeyMismatch) || result.BlockedItemsCreated != 0 {
		t.Fatalf("a forged rebuild row beside an unreadable profile = %#v, %v; want the image refusal, not a trust block",
			result, err)
	}
	if _, err := p.attention.GetAttentionItem(p.ctx, domain.ProductionBlockedItemID(p.runID)); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("blocked item = %v, want none", err)
	}
}

func (p *productionPublicationHarness) verificationCheckpointImage(t *testing.T) domain.Digest {
	t.Helper()
	var payload []byte
	if err := p.store.Read(p.ctx, func(tx *store.ReadTx) error {
		entry, err := tx.GetInbox(p.ctx, "production-verification/"+string(p.runID)+"/"+p.replay.HeadSHA)
		payload = entry.Payload
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var checkpoint struct {
		ProjectImage domain.Digest `json:"project_image"`
	}
	if err := json.Unmarshal(payload, &checkpoint); err != nil {
		t.Fatal(err)
	}
	return checkpoint.ProjectImage
}
