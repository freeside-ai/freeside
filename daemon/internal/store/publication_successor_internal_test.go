package store

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/domain/domaintest"
	"github.com/freeside-ai/freeside/daemon/internal/exec/fake"
)

func TestLinkPublicationSuccessors(t *testing.T) {
	t.Parallel()
	const runID = domain.RunID("run-1")
	root := domain.ProductionReadyItemID(runID)
	feedback := func(predecessor domain.ItemID, command string) domain.PublicationSuccessor {
		return domain.PublicationSuccessor{
			Origin: domain.PublicationSuccessorFeedback, RunID: runID, CommandID: command, PredecessorItemID: predecessor,
		}
	}
	first := feedback(root, "return-1")
	second := feedback(first.ReadyItemID(), "return-2")
	reentry := domain.PublicationSuccessor{
		Origin: domain.PublicationSuccessorExternalReview, RunID: runID, PredecessorItemID: second.ReadyItemID(),
	}

	for name, tc := range map[string]struct {
		sealed []domain.PublicationSuccessor
		want   []domain.PublicationSuccessor
		err    error
	}{
		"no successor": {},
		"listed out of order": {
			sealed: []domain.PublicationSuccessor{reentry, first, second},
			want:   []domain.PublicationSuccessor{first, second, reentry},
		},
		"a second successor of the root": {
			sealed: []domain.PublicationSuccessor{first, second, feedback(root, "return-3")},
			err:    domain.ErrParentKeyMismatch,
		},
		"a second successor of a superseded item": {
			sealed: []domain.PublicationSuccessor{first, second, {
				Origin: domain.PublicationSuccessorExternalReview, RunID: runID, PredecessorItemID: first.ReadyItemID(),
			}},
			err: domain.ErrParentKeyMismatch,
		},
		"a successor the root does not reach": {
			sealed: []domain.PublicationSuccessor{first, reentry},
			err:    domain.ErrParentKeyMismatch,
		},
		"a successor of another run's root": {
			sealed: []domain.PublicationSuccessor{feedback(domain.ProductionReadyItemID("run-2"), "return-1")},
			err:    domain.ErrParentKeyMismatch,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, err := linkPublicationSuccessors(runID, tc.sealed)
			if !errors.Is(err, tc.err) || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("link = %#v, %v; want %#v, %v", got, err, tc.want, tc.err)
			}
		})
	}
}

func TestHandoffConflictReadReprovesFirstPublication(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := seedHandoffConflict(t, nil)
	if err := f.record(f.authority); err != nil {
		t.Fatal(err)
	}
	read := func() error {
		return f.st.Read(ctx, func(tx *ReadTx) error {
			_, err := tx.GetPublicationSuccessor(ctx, f.authority.RunID, f.authority.PublicationID())
			return err
		})
	}
	if err := read(); err != nil {
		t.Fatalf("first publication read: %v", err)
	}
	update := f.authority
	update.FirstPublication = false
	rewritten, err := json.Marshal(update)
	if err != nil {
		t.Fatal(err)
	}
	result, err := f.st.db.ExecContext(ctx, `UPDATE outbox SET payload = ?, payload_digest = ?
		WHERE idempotency_key = ?`, rewritten, contentaddr.Sum(rewritten), f.authority.Key())
	if err != nil {
		t.Fatal(err)
	}
	if changed, err := result.RowsAffected(); err != nil || changed != 1 {
		t.Fatalf("rewrite changed %d rows, %v", changed, err)
	}
	if err := f.st.Read(ctx, func(tx *ReadTx) error {
		sealed, err := tx.sealedPublicationSuccessor(ctx, f.authority.RunID, f.authority.PublicationID())
		if err == nil && sealed.FirstPublication {
			t.Error("rewritten record still claims the first publication")
		}
		return err
	}); err != nil {
		t.Fatalf("sealed read of the rewritten record = %v, want it consistent with its key", err)
	}
	if err := read(); !errors.Is(err, domain.ErrParentKeyMismatch) {
		t.Fatalf("read of an update over an unpublished run = %v, want ErrParentKeyMismatch", err)
	}
}

func TestHandoffConflictAuthorityReadRegatesItsBackingRecords(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for name, change := range map[string]func(handoffConflictFixture) error{
		"merge proved": func(f handoffConflictFixture) error {
			merge := domain.HandoffMerge{MergeSHA: "merge-1", VerificationProofDigest: f.proof.Digest}
			return f.st.WriteInternal(ctx, func(tx *InternalTx) error {
				return tx.ProveHandoffMerge(ctx, f.check.RunID, f.check.PublicationID, merge, handoffConflictAt)
			})
		},
		"tip audit unnamed": func(f handoffConflictFixture) error {
			_, err := f.st.db.ExecContext(ctx, `UPDATE publication_handoff_checks SET workflow_audit_id = NULL
				WHERE run_id = ? AND publication_id = ?`, f.check.RunID, f.check.PublicationID)
			return err
		},
	} {
		f := seedHandoffConflict(t, nil)
		if err := f.record(f.authority); err != nil {
			t.Fatalf("%s: seal: %v", name, err)
		}
		if err := change(f); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if err := f.st.Read(ctx, func(tx *ReadTx) error {
			if _, err := tx.sealedPublicationSuccessor(ctx, f.authority.RunID, f.authority.PublicationID()); err != nil {
				t.Errorf("%s: sealed read = %v, want the record without a gate", name, err)
			}
			_, err := tx.GetPublicationSuccessor(ctx, f.authority.RunID, f.authority.PublicationID())
			return err
		}); err == nil {
			t.Errorf("%s: the authority still read after its backing record changed", name)
		}
	}
}

func TestSealedPublicationSuccessorRefusesARecordStoredUnderAnotherKey(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := seedHandoffConflict(t, nil)
	if err := f.record(f.authority); err != nil {
		t.Fatal(err)
	}
	const moved = domain.InvocationID("publication-elsewhere")
	if _, err := f.st.db.ExecContext(ctx, `UPDATE outbox SET idempotency_key = ? WHERE idempotency_key = ?`,
		"publication-successor/"+string(f.authority.RunID)+"/"+string(moved), f.authority.Key()); err != nil {
		t.Fatal(err)
	}
	if err := f.st.Read(ctx, func(tx *ReadTx) error {
		_, err := tx.sealedPublicationSuccessor(ctx, f.authority.RunID, moved)
		return err
	}); !errors.Is(err, domain.ErrParentKeyMismatch) {
		t.Fatalf("sealed read of a moved record = %v, want ErrParentKeyMismatch", err)
	}
}

func TestExternalReviewSealStartsOnlyFromTheRunsCurrentReadyItem(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := seedExternalReview(t, externalReviewOptions{})
	if err := f.record(t, f.authority); err != nil {
		t.Fatal(err)
	}
	second := f.authority
	finding := externalFindingWithText(t, f.run.ID, reentryHead1, "P2: a second finding on the same head")
	putExternalFinding(t, f.st, finding)
	second.ExternalFindingID = finding.ID
	if err := f.gate(second); err != nil {
		t.Fatalf("gate refused a second finding over the superseded root: %v", err)
	}
	if err := f.st.Read(ctx, func(tx *ReadTx) error {
		return tx.requireCurrentExternalReviewAdmission(ctx, second)
	}); !errors.Is(err, domain.ErrParentKeyMismatch) {
		t.Fatalf("seal over a ready item the chain already moved past: %v, want ErrParentKeyMismatch", err)
	}
}

func TestCheckFailureSealStartsOnlyFromTheRunsCurrentReadyItem(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := seedCheckFailure(t, checkFailureOptions{})
	if err := f.record(t, f.authority); err != nil {
		t.Fatal(err)
	}
	second := f.authority
	second.CheckFailureDigest = recordCheckFailure(t, f.st, checkFailureRecord(f.run.ID, f.binding, reentryHead1, 7))
	if err := f.gate(second); err != nil {
		t.Fatalf("gate refused a second record over the superseded root: %v", err)
	}
	if err := f.st.Read(ctx, func(tx *ReadTx) error {
		return tx.requireCurrentCheckFailure(ctx, second)
	}); !errors.Is(err, domain.ErrParentKeyMismatch) {
		t.Fatalf("seal over a ready item the chain already moved past: %v, want ErrParentKeyMismatch", err)
	}
}

func TestExternalReviewGateAdmitsOnlyASupersededPredecessor(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, status := range []domain.ItemStatus{domain.StatusResolved, domain.StatusDismissed, domain.StatusExpired} {
		t.Run(string(status), func(t *testing.T) {
			f := seedExternalReview(t, externalReviewOptions{leaveOpen: true})
			if err := f.st.Write(ctx, func(tx *WriteTx) error {
				item, err := tx.GetAttentionItem(ctx, f.item.ID)
				if err != nil {
					return err
				}
				item.Status = status
				item.ItemVersion++
				item = domaintest.MustConclude(item)
				return tx.PutAttentionItem(ctx, item)
			}); err != nil {
				t.Fatal(err)
			}
			if err := f.gate(f.authority); !errors.Is(err, domain.ErrParentKeyMismatch) {
				t.Fatalf("gate error = %v, want ErrParentKeyMismatch", err)
			}
		})
	}
}

func TestHandBackPullFactMatchesOnlyTheBoundRepositoryName(t *testing.T) {
	t.Parallel()
	f := seedHandBack(t, handBackOptions{})
	fact := f.openPullFact(handBackHead, 10)
	if !handBackPullFact(fact, f.binding, handBackHead) {
		t.Fatal("the bound pull request's open fact did not match")
	}
	fact.Repo = "o/renamed"
	if handBackPullFact(fact, f.binding, handBackHead) {
		t.Fatal("a fact naming another repository matched")
	}
}

func TestHandBackGateRefusesAnotherRunsReviewOrAFindingItCannotAdmit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, tc := range []struct {
		name   string
		mutate func(handBackFixture, *domain.PublicationSuccessor)
	}{
		{"prior review of another run", func(f handBackFixture, _ *domain.PublicationSuccessor) {
			replaceReviews(t, f.st, putOtherRun(t, f.st, f.run), 1, reentryBase1, reentryHead1)
		}},
		{"comment of another run", func(f handBackFixture, s *domain.PublicationSuccessor) {
			other := conversationFinding(t, putOtherRun(t, f.st, f.run), handBackHead, 2, "Handed back on another run")
			putExternalFinding(t, f.st, other)
			s.ExternalFindingID = other.ID
		}},
		{"native finding", func(f handBackFixture, s *domain.PublicationSuccessor) {
			native := domain.Finding{
				ID: "find-native", RunID: f.run.ID, Source: "codex_github", Message: "m", RawText: "r", CreatedAt: reentryAt,
			}
			if err := f.st.Write(ctx, func(tx *WriteTx) error { return tx.PutFinding(ctx, native) }); err != nil {
				t.Fatal(err)
			}
			s.ExternalFindingID = native.ID
		}},
		{"unknown finding", func(_ handBackFixture, s *domain.PublicationSuccessor) {
			s.ExternalFindingID = "find-unknown"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := seedHandBack(t, handBackOptions{})
			if err := f.gate(f.authority); err != nil {
				t.Fatalf("true authority refused: %v", err)
			}
			forged := f.authority
			tc.mutate(f, &forged)
			if err := f.gate(forged); !errors.Is(err, domain.ErrParentKeyMismatch) {
				t.Fatalf("gate error = %v, want ErrParentKeyMismatch", err)
			}
		})
	}
}

func TestHandoffConflictGateRegatesItsReviewOnEveryRead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	gate := func(f handoffConflictFixture, authority domain.PublicationSuccessor) error {
		return f.st.Read(ctx, func(tx *ReadTx) error { return tx.validatePublicationSuccessor(ctx, authority) })
	}
	for _, tc := range []struct {
		name   string
		mutate func(*testing.T, handoffConflictFixture, *domain.PublicationSuccessor)
	}{
		{"head reviewed but not the one the check sealed", func(t *testing.T, f handoffConflictFixture, s *domain.PublicationSuccessor) {
			replaceReviews(t, f.st, f.check.RunID, 1, f.check.EvidenceBaseSHA, "head-2")
			s.Reentry.HeadSHA = "head-2"
		}},
		{"check's head reviewed on another head", func(t *testing.T, f handoffConflictFixture, _ *domain.PublicationSuccessor) {
			replaceReviews(t, f.st, f.check.RunID, 1, f.check.EvidenceBaseSHA, "head-2")
		}},
		{"prior review of another run", func(t *testing.T, f handoffConflictFixture, _ *domain.PublicationSuccessor) {
			var run domain.Run
			if err := f.st.Read(ctx, func(tx *ReadTx) (err error) {
				run, err = tx.GetRun(ctx, f.check.RunID)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			replaceReviews(t, f.st, putOtherRun(t, f.st, run), 1, f.check.EvidenceBaseSHA, f.check.HeadSHA)
		}},
		{"round past the one after the review", func(_ *testing.T, _ handoffConflictFixture, s *domain.PublicationSuccessor) {
			s.ReviewRound++
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := seedHandoffConflict(t, nil)
			if err := gate(f, f.authority); err != nil {
				t.Fatalf("true authority refused: %v", err)
			}
			forged := f.authority
			reentry := *forged.Reentry
			forged.Reentry = &reentry
			tc.mutate(t, f, &forged)
			if err := gate(f, forged); !errors.Is(err, domain.ErrParentKeyMismatch) {
				t.Fatalf("gate error = %v, want ErrParentKeyMismatch", err)
			}
		})
	}
}

func TestCheckFailureGateRefusesAReviewRecordOrHeadOutsideThePublishedBinding(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		mutate func(checkFailureFixture, *domain.PublicationSuccessor)
	}{
		{"prior review of another run", func(f checkFailureFixture, _ *domain.PublicationSuccessor) {
			replaceReviews(t, f.st, putOtherRun(t, f.st, f.run), 1, reentryBase1, reentryHead1)
		}},
		{"prior review of another head", func(f checkFailureFixture, _ *domain.PublicationSuccessor) {
			replaceReviews(t, f.st, f.run.ID, 1, reentryBase1, reentryHead2)
		}},
		{"record naming another repository", func(f checkFailureFixture, s *domain.PublicationSuccessor) {
			renamed := f.binding
			renamed.Repo = "o/renamed"
			s.CheckFailureDigest = recordCheckFailure(t, f.st, checkFailureRecord(f.run.ID, renamed, reentryHead1, 6))
		}},
		{"head the binding does not carry", func(f checkFailureFixture, s *domain.PublicationSuccessor) {
			replaceReviews(t, f.st, f.run.ID, 1, reentryBase1, reentryHead2)
			appendPullFact(t, f.st, openPullFactOn(f.binding, reentryHead2, 20))
			s.Reentry.HeadSHA = reentryHead2
			s.CheckFailureDigest = recordCheckFailure(t, f.st, checkFailureRecord(f.run.ID, f.binding, reentryHead2, 6))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := seedCheckFailure(t, checkFailureOptions{})
			if err := f.gate(f.authority); err != nil {
				t.Fatalf("true authority refused: %v", err)
			}
			forged := f.authority
			reentry := *forged.Reentry
			forged.Reentry = &reentry
			tc.mutate(f, &forged)
			if err := f.gate(forged); !errors.Is(err, domain.ErrParentKeyMismatch) {
				t.Fatalf("gate error = %v, want ErrParentKeyMismatch", err)
			}
		})
	}
}

func TestReworkCycleEndingNamesEachItemAPersonMustAnswer(t *testing.T) {
	t.Parallel()
	for _, ending := range []domain.AttentionType{
		domain.AttentionPublishBlocked, domain.AttentionReviewDispute, domain.AttentionReviewDiminishing,
	} {
		if !ReworkCycleEnding(domain.AttentionItem{Type: ending}) {
			t.Errorf("%s is not an ending", ending)
		}
	}
}

func replaceReviews(t *testing.T, st *Store, runID domain.RunID, round int, base, head string) {
	t.Helper()
	if _, err := st.db.ExecContext(context.Background(), `DELETE FROM review_records`); err != nil {
		t.Fatal(err)
	}
	putReentryReview(t, st, runID, round, base, head)
}

func putOtherRun(t *testing.T, st *Store, run domain.Run) domain.RunID {
	t.Helper()
	ctx := context.Background()
	other := run
	other.ID, other.Stages = "run-other", nil
	if err := st.Write(ctx, func(tx *WriteTx) error { return tx.PutRun(ctx, other) }); err != nil {
		t.Fatal(err)
	}
	return other.ID
}

func TestReentryGateRefusesAPriorReviewOfAnotherRun(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := seedReentry(t, domain.ReadinessInvalidationBaseAdvanced, reentryOptions{})
	gate := func() error {
		return f.st.Read(ctx, func(tx *ReadTx) error { return tx.validatePublicationSuccessor(ctx, f.authority) })
	}
	if err := gate(); err != nil {
		t.Fatalf("true authority refused: %v", err)
	}
	replaceReviews(t, f.st, putOtherRun(t, f.st, f.run), 1, reentryBase1, reentryHead1)
	if err := gate(); !errors.Is(err, domain.ErrParentKeyMismatch) {
		t.Fatalf("gate error = %v, want ErrParentKeyMismatch", err)
	}
}

func TestSuccessorProducerRefusesARemediationRequestedForAnotherCycle(t *testing.T) {
	t.Parallel()
	f, review := seedCleanExternalCycle(t)
	artifact := f.adjudication(t, externalCycleRound,
		map[domain.FindingID]domain.AdjudicationRoute{f.finding.ID: domain.RouteRemediate})
	if err := f.putAdjudication(t, artifact); err != nil {
		t.Fatal(err)
	}
	producer := seedCycleRemediationProducer(t, f.externalReviewFixture, review, artifact,
		[]domain.FindingID{f.finding.ID}, func(request *domain.RemediationInvocationIntent) {
			request.SuccessorPublicationID = "inv-publish-another-cycle"
		})
	if err := f.authenticateProducer(t, producer.id); !errors.Is(err, domain.ErrParentKeyMismatch) {
		t.Fatalf("producer for another cycle = %v, want ErrParentKeyMismatch", err)
	}
}

func TestHandoffConflictTargetLeasesAgainstTheAdoptedHeadNotItsOwn(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := seedHandBack(t, handBackOptions{})
	if err := f.record(t, f.authority); err != nil {
		t.Fatal(err)
	}
	check := domain.HandoffCheck{
		RunID: f.run.ID, PublicationID: f.authority.PublicationID(),
		HeadSHA: reentryHead2, EvidenceBaseSHA: reentryBase1, TipSHA: reentryBase3,
		WorkflowAuditID: recordHandoffAudit(t, f.st, f.admission.Base.Repo, f.admission.Base.BaseRef, reentryBase3),
	}
	if err := f.st.WriteInternal(ctx, func(tx *InternalTx) error {
		return tx.SealHandoffTip(ctx, check, handoffConflictAt)
	}); err != nil {
		t.Fatal(err)
	}
	prior := putReentryReview(t, f.st, f.run.ID, 2, reentryBase1, reentryHead2)
	conflict := domain.PublicationSuccessor{
		Version: domain.PublicationHandoffConflictVersion, Origin: domain.PublicationSuccessorHandoffConflict,
		RunID: f.run.ID, PredecessorItemID: f.authority.ReadyItemID(),
		PriorReviewInvocationID: prior.InvocationID, ReviewRound: 3,
		Reentry:              &domain.PublicationSuccessorReentry{BaseSHA: reentryBase3, HeadSHA: reentryHead2},
		HandoffConflictCause: domain.HandoffConflictTextual,
	}
	if err := f.record(t, conflict); err != nil {
		t.Fatal(err)
	}
	if err := f.st.Read(ctx, func(tx *ReadTx) error {
		target, err := tx.PublicationSuccessorTarget(ctx, f.run.ID, conflict.PublicationID())
		if err != nil {
			return err
		}
		if target.HeadSHA != handBackHead {
			t.Fatalf("conflict target head = %s, want the adopted %s", target.HeadSHA, handBackHead)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestHandBackHeadBeforeStopsAtTheCyclesPublishedFix(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := seedHandBack(t, handBackOptions{})
	item, binding := publishCheckFailureCycle(t, checkFailureFixture{externalReviewFixture: f.externalReviewFixture}, reentryHead2)
	if binding.HeadSHA != reentryHead2 {
		t.Fatalf("published head = %s, want %s", binding.HeadSHA, reentryHead2)
	}
	if err := f.st.Read(ctx, func(tx *ReadTx) error {
		adopted, err := tx.handBackBefore(ctx, f.run.ID, item.ID)
		if err != nil {
			return err
		}
		if adopted.HandsBack() {
			t.Fatalf("head before the published fix = %s, want none", adopted.Reentry.HeadSHA)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestPublicationReadPathKeepsChainsWhoseKeysConcatenateAlikeApart(t *testing.T) {
	t.Parallel()
	chain := func(keys ...string) string {
		t.Helper()
		ctx := context.Background()
		for _, key := range keys {
			var err error
			if ctx, err = publicationReadContext(ctx, key); err != nil {
				t.Fatal(err)
			}
		}
		return publicationReadPath(ctx)
	}
	if a, b := chain("y", "x:"), chain(":y", "x"); a == b {
		t.Fatalf("two ancestries share the read path %q", a)
	}
}

type continuationFixture struct {
	readyBindingFixture
	intent domain.PublicationContinuationIntent
}

func (f continuationFixture) authenticate() error {
	ctx := context.Background()
	return f.st.Read(ctx, func(tx *ReadTx) error {
		return tx.AuthenticatePublicationContinuation(ctx, f.intent)
	})
}

func (f continuationFixture) decide(t *testing.T, commandID string, action domain.Action, input domain.AttentionItemInput) domain.AttentionItem {
	t.Helper()
	ctx := context.Background()
	runID := f.run.ID
	input.ProjectID, input.PRHeadSHA = f.run.ProjectID, reentryHead1
	input.Subject = domain.Subject{Type: domain.SubjectRun, ID: domain.SubjectID(runID), RunID: &runID}
	input.Priority, input.InterruptionClass = domain.PriorityHigh, domain.InterruptionExceptional
	input.ItemVersion, input.Status = 1, domain.StatusOpen
	item, err := domain.NewAttentionItem(input, nil)
	if err != nil {
		t.Fatal(err)
	}
	command, err := domain.NewCommand(domain.CommandInput{
		CommandID: commandID, DeviceID: "device-continuation", ItemID: item.ID,
		ItemVersion: item.ItemVersion, PRHeadSHA: item.PRHeadSHA,
		ArtifactDigests: item.ArtifactDigests, Action: action,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.st.Write(ctx, func(tx *WriteTx) error {
		if err := putTestAttentionItem(ctx, tx, &item); err != nil {
			return err
		}
		if err := tx.PutCommand(ctx, command); err != nil {
			return err
		}
		item, err = item.WithDecidedAt(reentryAt.Add(time.Hour))
		if err != nil {
			return err
		}
		item.Status = domain.StatusResolved
		item.ItemVersion++
		item = domaintest.MustConclude(item)
		return tx.PutAttentionItem(ctx, item)
	}); err != nil {
		t.Fatal(err)
	}
	return item
}

func seedApprovedContinuation(t *testing.T) continuationFixture {
	t.Helper()
	ctx := context.Background()
	f := continuationFixture{readyBindingFixture: seedReadyItemBinding(t, "feat/meaningful-task", reentryBase1, reentryHead1)}
	runID := f.run.ID
	const rerunID, approveID = "rerun-trust", "approve-continuation"
	finding := domain.Finding{
		ID: "finding-continuation", RunID: runID, Source: "codex_local", Severity: domain.FindingSeverityP1,
		Message: "Fix the candidate.", RawText: "Fix the candidate.", CreatedAt: reentryAt,
	}
	reviewID := domain.InvocationID("review-continuation")
	review, err := domain.NewReviewRecord(domain.ReviewRecord{
		InvocationID: reviewID, RunID: runID, Round: 1,
		Admission:           fake.RecordAdmission(domain.RoleReviewer, runID, reviewID),
		ConfigurationDigest: domain.Digest("sha256:" + strings.Repeat("c", 64)),
		InstructionDigest:   domain.Digest("sha256:" + strings.Repeat("d", 64)),
		BaseSHA:             reentryBase1, HeadSHA: reentryHead1, CompletedAt: reentryAt,
		CompletionEvidence: domain.Digest("sha256:" + strings.Repeat("e", 64)),
		Outcome:            domain.ReviewFindings, FindingIDs: []domain.FindingID{finding.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	entry, err := domain.NewEngineAdjudicationEntry(finding.ID, domain.GoalRequired, new(domain.CompatibilityAllowed),
		domain.RouteRemediate, "inside the declared paths", nil, nil, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	adjudication, err := domain.NewFindingAdjudication(runID, review.Round, f.run.SpecDigest, review.InstructionDigest,
		f.run.PolicyDigest, []domain.FindingAdjudicationEntry{entry}, "", reentryAt)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.st.Write(ctx, func(tx *WriteTx) error {
		if err := tx.PutReviewRecord(ctx, review, []domain.Finding{finding}); err != nil {
			return err
		}
		return tx.PutFindingAdjudication(ctx, adjudication)
	}); err != nil {
		t.Fatal(err)
	}
	blocked := f.decide(t, rerunID, domain.ActionRerunTrustEvaluation, domain.AttentionItemInput{
		ID: domain.ProductionBlockedItemID(runID), Type: domain.AttentionPublishBlocked,
		Reason: domain.PublicationBlockVerification,
		RequestedDecision: []domain.Action{
			domain.ActionRerunTrustEvaluation, domain.ActionInspectTrustFailure, domain.ActionStop,
		},
	})
	f.decide(t, approveID, domain.ActionApprove, domain.AttentionItemInput{
		ID: domain.PublicationContinuationItemPrefix + rerunID, Type: domain.AttentionReviewDispute,
		Reason: "The rechecked publication needs code changes.",
		RequestedDecision: []domain.Action{
			domain.ActionApprove, domain.ActionDiscuss, domain.ActionStop,
		},
		ReviewDispute: &domain.ReviewDisputeBinding{
			RunID: runID, Round: review.Round, FindingIDs: review.FindingIDs,
			CompletionEvidence: review.CompletionEvidence,
		},
	})

	requestKey := "production-reevaluation/" + base64.RawURLEncoding.EncodeToString([]byte(runID)) + "/" + rerunID
	terminalID := domain.InvocationID("production-reevaluation-terminal/" + rerunID)
	encode := func(value any) []byte {
		t.Helper()
		body, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		return body
	}
	request := encode(domain.PublicationReevaluationRequest{
		RunID: runID, ItemID: blocked.ID, ItemVersion: blocked.ItemVersion - 1, CommandID: rerunID,
		PRHeadSHA: reentryHead1, TrustProfileDigest: domain.Digest("sha256:" + strings.Repeat("b", 64)), ReviewRound: review.Round,
	})
	completion := encode(domain.PublicationReevaluationCompletion{
		RunID: runID, CommandID: rerunID, IntentKey: requestKey,
		Outcome: domain.PublicationReevaluationReviewEscalated, PRHeadSHA: reentryHead1,
		EvidenceItemID: blocked.ID, EvidenceItemVersion: blocked.ItemVersion, TerminalInvocationID: terminalID,
	})
	terminal := encode(map[string]string{
		"invocation_id": string(terminalID), "run_id": string(runID), "stage_id": "stage-ready-anchor",
		"status": "completed", "head_sha": reentryHead1,
	})
	source := []byte(`{"version":"source-task"}`)
	sourceKey := "production-publication/" + string(runID)
	if err := f.st.WriteInternal(ctx, func(tx *InternalTx) error {
		if _, _, err := tx.EnqueueOutbox(ctx, sourceKey, "production_publication_requested", source); err != nil {
			return err
		}
		if _, _, err := tx.EnqueueOutbox(ctx, requestKey, "production_publication_reevaluation_requested", request); err != nil {
			return err
		}
		if err := tx.MarkOutboxDispatched(ctx, requestKey); err != nil {
			return err
		}
		completionKey := "production-reevaluation-completed/" + rerunID
		if _, _, err := tx.EnqueueOutbox(ctx, completionKey, "production_publication_reevaluation_completed", completion); err != nil {
			return err
		}
		if err := tx.MarkOutboxDispatched(ctx, completionKey); err != nil {
			return err
		}
		_, _, err := tx.RecordInbox(ctx, string(terminalID), "production_stage_terminal", terminal)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	f.intent = domain.PublicationContinuationIntent{
		Version: domain.PublicationContinuationIntentVersion,
		Successor: domain.PublicationSuccessor{
			Version: domain.PublicationContinuationVersion, Origin: domain.PublicationSuccessorRemediation,
			RunID: runID, CommandID: approveID, ReevaluationCommandID: rerunID,
			PredecessorItemID: f.item.ID, PriorReviewInvocationID: review.InvocationID, ReviewRound: review.Round + 1,
		},
		SourceTaskKey: sourceKey, SourceTaskDigest: domain.Digest(contentaddr.Sum(source)),
		AdjudicationDigest: adjudication.Digest,
	}
	return f
}

func (f continuationFixture) finishSourceTask(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	if err := f.st.WriteInternal(ctx, func(tx *InternalTx) error {
		return tx.MarkOutboxDispatched(ctx, f.intent.SourceTaskKey)
	}); err != nil {
		t.Fatal(err)
	}
}

func TestPublicationContinuationRequiresAFinishedSourceTask(t *testing.T) {
	t.Parallel()
	f := seedApprovedContinuation(t)
	if err := f.authenticate(); !errors.Is(err, domain.ErrParentKeyMismatch) {
		t.Fatalf("continuation over an unfinished source task = %v, want ErrParentKeyMismatch", err)
	}
	f.finishSourceTask(t)
	if err := f.authenticate(); err != nil {
		t.Fatalf("continuation over a finished source task refused: %v", err)
	}
}
