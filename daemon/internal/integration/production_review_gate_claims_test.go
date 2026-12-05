package integration_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func TestProductionReviewConfigurationAdoptionAtHardLimitEscalatesUnderDistinctItem(t *testing.T) {
	t.Parallel()
	p := newProductionPublicationHarnessWithPolicyKeys(t, "", []domain.PolicyKey{{
		Key: "review.hard_round_limit", Value: "1",
		Provenance: domain.KeyProvenance{
			Source: domain.ProvenanceOverride,
			Digest: submissionDigest("run-production-publication", "review-hard-round-limit"),
		},
	}})
	effective := domain.Digest("sha256:" + strings.Repeat("d", 64))
	snapshot := parkOnSupersededReviewConfiguration(t, p, effective)
	recordSupersedingReviewProfile(t, p, effective, false)
	if err := submitOnParkedConfigurationItem(
		t, p, snapshot, "adopt-config-at-hard-limit", domain.ActionAdoptReviewConfiguration,
	); err != nil {
		t.Fatalf("submit adoption: %v", err)
	}

	p.now = p.now.Add(time.Second)
	if _, err := p.reconcileLanes(); err != nil {
		t.Fatalf("adopted review at the hard limit: %v", err)
	}
	exhaustionID := domain.ItemID("production-recovered-review-exhaustion-" + string(p.runID) + "-1")
	if err := p.store.Read(p.ctx, func(tx *store.ReadTx) error {
		configuration, err := tx.GetAttentionItem(p.ctx, productionReviewItemIDForTest(p.runID, 1))
		if err != nil {
			return err
		}
		if configuration.Type != domain.AttentionReviewConfiguration {
			t.Fatalf("round-1 item = %#v, want the concluded configuration item kept", configuration)
		}
		exhaustion, err := tx.GetAttentionItem(p.ctx, exhaustionID)
		if err != nil {
			return err
		}
		if exhaustion.Status != domain.StatusOpen || exhaustion.Type != domain.AttentionReviewDiminishing {
			t.Fatalf("hard-limit escalation = %#v", exhaustion)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestProductionCleanReviewReplayClearsAnOrphanRetry(t *testing.T) {
	t.Parallel()
	p := newProductionPublicationHarness(t, "")
	p.startAndRecordExport(t)
	p.transport.FailNextPush()
	if result, err := p.reconcileLanes(); err != nil || result.ReadyItemsCreated != 0 {
		t.Fatalf("transient publishing push = %#v, %v", result, err)
	}
	if err := p.store.Write(p.ctx, func(tx *store.WriteTx) error {
		return tx.PutReviewRetry(p.ctx, domain.ReviewRetry{
			RunID: p.runID, InvocationID: engine.ProductionReviewInvocationID(p.runID, 1), Round: 1,
			BaseSHA: p.baseSHA, HeadSHA: p.replay.HeadSHA, ObservedAt: p.now.UTC(),
			Reason: "orphaned by a crash after the clean record",
		})
	}); err != nil {
		t.Fatal(err)
	}

	p.now = p.now.Add(time.Minute)
	if result, err := p.reconcileLanes(); err != nil || result.ReadyItemsCreated != 1 {
		t.Fatalf("record-replay publish = %#v, %v", result, err)
	}
	if err := p.store.Read(p.ctx, func(tx *store.ReadTx) error {
		_, err := tx.GetReviewRetry(p.ctx, p.runID)
		return err
	}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("clean replay left the orphan retry: %v", err)
	}
}

func TestProductionTerminalReviewFailureClearsThePendingRetry(t *testing.T) {
	t.Parallel()
	p := newProductionPublicationHarness(t, "")
	faults := &faultReviewSource{ReviewSource: p.reviewer, failPollAt: 1, failPollWith: &exec.ReviewSourceFailure{
		Class: domain.ReviewFailureTransient, Err: errors.New("injected transient review poll failure"),
	}}
	p.reviewSource = faults
	p.workflow = p.newEngine(t, productionCrashSeams{}, true)
	p.startAndRecordExport(t)
	if _, err := p.reconcileLanes(); err != nil {
		t.Fatalf("transient poll: %v", err)
	}
	if err := p.store.Read(p.ctx, func(tx *store.ReadTx) error {
		_, err := tx.GetReviewRetry(p.ctx, p.runID)
		return err
	}); err != nil {
		t.Fatalf("pending retry after the transient poll: %v", err)
	}

	faults.failPollAt = faults.pollCalls + 1
	faults.failPollWith = &exec.ReviewSourceFailure{
		Class: domain.ReviewFailureQuota, Err: errors.New("injected quota review poll failure"),
	}
	p.now = p.now.Add(time.Second)
	if _, err := p.reconcileLanes(); err != nil {
		t.Fatalf("terminal poll: %v", err)
	}
	if err := p.store.Read(p.ctx, func(tx *store.ReadTx) error {
		failure, err := tx.LatestReviewFailure(p.ctx, p.runID)
		if err != nil {
			return err
		}
		if failure.Class != domain.ReviewFailureQuota || failure.Round != 1 {
			t.Fatalf("terminal failure = %#v", failure)
		}
		if _, err := tx.GetReviewRetry(p.ctx, p.runID); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("terminal failure left the pending retry: %v", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestProductionParkedReviewConfigurationTickKeepsTheRevision(t *testing.T) {
	t.Parallel()
	p := newProductionPublicationHarness(t, "")
	parkOnSupersededReviewConfiguration(t, p, domain.Digest("sha256:"+strings.Repeat("d", 64)))
	first, err := p.store.ServerState(p.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if result, err := p.reconcileLanes(); err != nil || result.PublicationTasksCompleted != 0 {
		t.Fatalf("parked configuration replay = %#v, %v", result, err)
	}
	second, err := p.store.ServerState(p.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if second.Revision != first.Revision {
		t.Fatalf("second parked tick moved revision %d -> %d", first.Revision, second.Revision)
	}
}
