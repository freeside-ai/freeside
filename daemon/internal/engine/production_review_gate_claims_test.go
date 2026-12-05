package engine

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/exec/fake"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
)

type productionReviewGateClaimsAbortSource struct {
	exec.ReviewSource
	err error
}

func (s productionReviewGateClaimsAbortSource) AbortRecoveredReview(context.Context, domain.InvocationID) error {
	return s.err
}

func TestReviewRetryDelayDoublesAndCapsAtRoundNine(t *testing.T) {
	t.Parallel()
	for round, want := range map[int]time.Duration{
		1: time.Second, 2: 2 * time.Second, 9: 256 * time.Second, 10: 256 * time.Second, 40: 256 * time.Second,
	} {
		if got := reviewRetryDelay(round); got != want {
			t.Errorf("reviewRetryDelay(%d) = %v, want %v", round, got, want)
		}
	}
}

func TestAbortRecoveredReviewOfAnUnknownInvocationIsDone(t *testing.T) {
	t.Parallel()
	w := &productionPublicationWorkflow{reviewSource: productionReviewGateClaimsAbortSource{
		err: exec.ErrUnknownInvocation,
	}}
	if err := w.abortRecoveredReview(t.Context(), "review-unknown"); err != nil {
		t.Fatalf("abort of an unknown invocation = %v, want nothing to end", err)
	}
}

func TestRecordReviewRequestAdoptsAPreMigrationCodexRequest(t *testing.T) {
	t.Parallel()
	e, run, attempt := usageEngineFixture(t, true)
	st := e.store
	id := attempt.InvocationID
	first := time.Date(2026, 10, 20, 15, 0, 0, 0, time.UTC)
	request := exec.ReviewRequest{
		RunID: run.ID, Round: 1, Repo: "owner/repo", RepositoryID: 1, BaseRef: "main",
		BaseSHA: strings.Repeat("a", 40), HeadSHA: strings.Repeat("b", 40), RequestedAt: first,
	}
	body, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	damaged := domain.InvocationID("review-damaged-journal")
	if err := st.WriteInternal(t.Context(), func(tx *store.InternalTx) error {
		if err := tx.RecordCodexReviewRequest(t.Context(), string(id), body); err != nil {
			return err
		}
		return tx.RecordCodexReviewRequest(t.Context(), string(damaged), []byte(`{"retained":"request"}`))
	}); err != nil {
		t.Fatal(err)
	}
	w := &productionPublicationWorkflow{store: st}
	replayed := request
	replayed.RequestedAt = first.Add(time.Hour)
	if err := w.recordReviewRequest(t.Context(), id, replayed); err != nil {
		t.Fatal(err)
	}
	var recorded domain.ReviewRequestRecord
	if err := st.Read(t.Context(), func(tx *store.ReadTx) error {
		var err error
		recorded, err = tx.GetReviewRequest(t.Context(), id)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if !recorded.RequestedAt.Equal(first) {
		t.Fatalf("recorded request at %v, want the journal's first attempt %v", recorded.RequestedAt, first)
	}

	broken := request
	broken.Round = 2
	if err := w.recordReviewRequest(t.Context(), damaged, broken); err == nil {
		t.Fatal("a damaged provider journal row was treated as a new request")
	}
	if err := st.Read(t.Context(), func(tx *store.ReadTx) error {
		_, err := tx.GetReviewRequest(t.Context(), damaged)
		return err
	}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("damaged journal recorded a request: %v", err)
	}
}

func TestEnsureReviewAdmissionRefusesAResolverAnswerForAnotherInvocation(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	runID := domain.RunID("run-review-resolver")
	run := domain.Run{ID: runID, ProjectID: "project-shadow", SpecDigest: shadowTestDigest("3"), PolicyDigest: shadowTestDigest("2")}
	if err := st.Write(ctx, func(tx *store.WriteTx) error { return tx.PutRun(ctx, run) }); err != nil {
		t.Fatal(err)
	}
	recordFakeReviewIdentities(t, st)
	asked := ProductionReviewInvocationID(runID, 1)
	other := ProductionReviewInvocationID(runID, 2)
	w := &productionPublicationWorkflow{
		store: st,
		reviewAdmitter: func(
			ctx context.Context, role domain.RoleName, runID domain.RunID, _ domain.InvocationID, at time.Time,
		) (domain.ReviewAdmission, error) {
			return fake.AdmitReview(ctx, role, runID, other, at)
		},
		now: func() time.Time { return time.Date(2026, 11, 3, 10, 0, 0, 0, time.UTC) },
	}
	if _, err := w.ensureReviewAdmission(ctx, domain.RoleReviewer, runID, asked); !errors.Is(err, domain.ErrParentKeyMismatch) {
		t.Fatalf("admission resolved for another invocation = %v, want a refused mismatch", err)
	}
	for _, id := range []domain.InvocationID{asked, other} {
		if _, found, err := w.storedReviewAdmission(ctx, domain.RoleReviewer, runID, id); err != nil || found {
			t.Fatalf("stored admission for %s = %t, %v; want none", id, found, err)
		}
	}
}

func TestReviewAdmissionRetiresAMemoryNoticeARecordedBudgetRaisedWithNoStartupBudget(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newSpecificationFixture(t, false, 4)
	f.submit(t)
	runID := domain.RunID("specification-run")
	run, err := f.run(runID)
	if err != nil {
		t.Fatal(err)
	}
	recordFakeReviewIdentities(t, f.store)
	w := &productionPublicationWorkflow{
		store: f.store, attention: f.signet, reviewAdmitter: fake.AdmitReview,
		now:              func() time.Time { return *f.now },
		reviewRetryAfter: make(map[domain.RunID]time.Time),
		launchBound:      ward.LaunchBound{RuntimeVersion: ward.RuntimeNone},
	}
	id := ProductionReviewInvocationID(runID, 1)
	size := ward.DefaultLaunchSize(ward.LaunchReview).MemoryMiB
	recordBudget(t, f.store, size-1)
	_, err = w.ensureReviewAdmission(ctx, domain.RoleReviewer, runID, id)
	if !launchMemoryRefusal(err) {
		t.Fatalf("admission under a recorded budget below the review = %v, want a refusal for good", err)
	}
	if err := noticeLaunchMemoryRefusal(ctx, f.store, f.signet, &w.holdPace, runID, id, run.ProjectID, err); err != nil {
		t.Fatal(err)
	}
	if item, found := memoryNotice(t, f.store, runID); !found || item.Status != domain.StatusOpen {
		t.Fatalf("notice = %#v, %v; want it open", item, found)
	}
	recordBudget(t, f.store, 4*size)
	_, _, _, _ = w.requestReviewRound(ctx,
		productionPublicationTask{RunID: runID, ProjectID: run.ProjectID, HeadSHA: strings.Repeat("b", 40)},
		productionBinding{}, productionVerificationCheckpoint{}, exec.ReviewInstructionBinding{}, 1)
	if item, _ := memoryNotice(t, f.store, runID); item.Status == domain.StatusOpen {
		t.Fatal("an admitted review left the notice a recorded budget raised open under an unbudgeted startup bound")
	}
}

func productionReviewGateClaimsClaim(label string, invocation domain.InvocationID) domain.AgentClaim {
	return domain.AgentClaim{
		Label: label, Artifact: domain.ArtifactID("artifact-" + label),
		Digest: domain.Digest(contentaddr.Sum([]byte(label))),
		Provenance: domain.Provenance{
			ProducerClass:        domain.ProducerAgent,
			ProducerInvocationID: invocation, HeadBinding: domain.HeadIndependent,
			SensitivityClass: domain.SensitivityNormal,
		},
		Metadata: domain.EvidenceMetadata{
			MediaType: domain.EvidenceMediaTextPlain, SizeBytes: int64(len(label)),
			CreatedAt: time.Date(2026, 1, 2, 5, 0, 0, 0, time.UTC),
			Source:    domain.EvidenceSourceClaim, Availability: domain.EvidenceAvailable,
		},
	}
}

func TestOpenDisputeWithStaleClaimsAdvancesItsWholeSurfaceUnderOneVersion(t *testing.T) {
	t.Parallel()
	f := newFindingAdjudicationFixture(t, domain.FindingSeverityP1, nil, "low", "high")
	ctx, st, w, task, record := f.ctx, f.store, f.workflow, f.task, f.record
	id := productionReviewItemID(task.RunID, record.Round)
	actions := []domain.Action{domain.ActionDiscuss, domain.ActionStop}
	first := productionReviewGateClaimsClaim("first-claim", record.InvocationID)
	second := productionReviewGateClaimsClaim("second-claim", record.InvocationID)
	if err := w.putReviewAttentionWithActionsAndID(ctx, task, record, "first reason",
		domain.AttentionReviewDispute, id, actions, []domain.AgentClaim{first}); err != nil {
		t.Fatal(err)
	}
	read := func() domain.AttentionItem {
		var item domain.AttentionItem
		if err := st.Read(ctx, func(tx *store.ReadTx) error {
			var err error
			item, err = tx.GetAttentionItem(ctx, id)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return item
	}
	before := read()
	if err := w.putReviewAttentionWithActionsAndID(ctx, task, record, "second reason",
		domain.AttentionReviewDiminishing, id, actions, []domain.AgentClaim{second}); err != nil {
		t.Fatal(err)
	}
	after := read()
	if after.ItemVersion != before.ItemVersion+1 || after.Type != domain.AttentionReviewDispute ||
		after.Reason != "second reason" || len(after.AgentClaims) != 1 || after.AgentClaims[0].Label != second.Label ||
		after.CreatedAt == nil || before.CreatedAt == nil || !after.CreatedAt.Equal(*before.CreatedAt) {
		t.Fatalf("repaired dispute = %#v, want the reason and claims advanced under one new version, routing kept", after)
	}
}

func TestUnpinnedAdmissionConfigurationFailureEscalatesInsteadOfParking(t *testing.T) {
	t.Parallel()
	f := newFindingAdjudicationFixture(t, domain.FindingSeverityP1, nil, "low", "high")
	ctx, st, w, task, record := f.ctx, f.store, f.workflow, f.task, f.record
	failure := domain.ReviewFailure{
		InvocationID: "review-configuration-failure", RunID: record.RunID, Round: record.Round + 1,
		BaseSHA: record.BaseSHA, HeadSHA: record.HeadSHA, Class: domain.ReviewFailureConfiguration,
		Reason: "configuration no longer approved", ObservedAt: time.Date(2026, 1, 2, 5, 0, 0, 0, time.UTC),
	}
	if err := st.Write(ctx, func(tx *store.WriteTx) error { return tx.PutReviewFailure(ctx, failure) }); err != nil {
		t.Fatal(err)
	}
	state, err := w.parkReviewConfiguration(ctx, task, productionBinding{}, failure)
	if err != nil || state != productionReviewEscalated {
		t.Fatalf("unpinned configuration failure = %v, %v; want escalated", state, err)
	}
	var item domain.AttentionItem
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		item, err = tx.GetAttentionItem(ctx, productionReviewItemID(task.RunID, failure.Round))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if item.Type != domain.AttentionReviewDispute || item.ReviewConfigurationRecovery != nil {
		t.Fatalf("unpinned configuration failure item = %#v, want the terminalizing dispute with no recovery binding", item)
	}
}
