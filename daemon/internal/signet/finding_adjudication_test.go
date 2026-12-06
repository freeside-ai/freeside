package signet_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec/fake"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

func seedFindingAdjudicationItem(t *testing.T, f fixture) domain.AttentionItem {
	t.Helper()
	ctx := context.Background()
	runID := domain.RunID("run-finding-adjudication")
	findingIDs := []domain.FindingID{"finding-a", "finding-b"}
	findings := make([]domain.Finding, 0, len(findingIDs))
	entries := make([]domain.FindingAdjudicationEntry, 0, len(findingIDs))
	for _, findingID := range findingIDs {
		findings = append(findings, domain.Finding{
			ID: findingID, RunID: runID, Source: "codex_local",
			Location: &domain.FindingLocation{Path: "daemon/" + string(findingID) + ".go", StartLine: 1, EndLine: 1},
			Message:  "finding " + string(findingID), RawText: "finding " + string(findingID), CreatedAt: *f.now,
		})
		entry, err := domain.NewModelAdjudicationEntry(
			findingID, domain.GoalContradictory, nil, domain.RouteDecline,
			domain.ConfidenceHigh, "the finding contradicts the approved work unit",
			nil, []string{"AGENTS.md"}, []string{"the work contract is current"}, nil, nil,
		)
		if err != nil {
			t.Fatalf("new entry: %v", err)
		}
		entries = append(entries, entry)
	}
	digest := func(component string) domain.Digest {
		return domain.Digest("sha256:" + strings.Repeat(component, 64))
	}
	specDigest := digest("a")
	policyDigest := digest("b")
	instructionDigest := digest("c")
	record, err := domain.NewReviewRecord(domain.ReviewRecord{
		InvocationID: "review-finding-adjudication-1", RunID: runID, Round: 1,
		Admission:           fake.RecordAdmission(domain.RoleReviewer, runID, "review-finding-adjudication-1"),
		ConfigurationDigest: digest("d"), InstructionDigest: instructionDigest,
		BaseSHA: "base", HeadSHA: "head", CompletedAt: *f.now,
		CompletionEvidence: digest("e"), Outcome: domain.ReviewFindings,
		FindingIDs: findingIDs,
	})
	if err != nil {
		t.Fatalf("new review record: %v", err)
	}
	artifact, err := domain.NewFindingAdjudication(
		runID, 1, specDigest, instructionDigest, policyDigest, entries, "",
		*f.now)
	if err != nil {
		t.Fatalf("new adjudication: %v", err)
	}
	if err := f.store.Write(ctx, func(tx *store.WriteTx) error {
		if err := tx.PutRun(ctx, domain.Run{
			ID: runID, ProjectID: "proj-1", SpecDigest: specDigest, PolicyDigest: policyDigest,
		}); err != nil {
			return err
		}
		if err := tx.PutReviewRecord(ctx, record, findings); err != nil {
			return err
		}
		return tx.PutFindingAdjudication(ctx, artifact)
	}); err != nil {
		t.Fatalf("seed adjudication authority: %v", err)
	}

	findingsByID := make(map[domain.FindingID]domain.Finding, len(findings))
	for _, finding := range findings {
		findingsByID[finding.ID] = finding
	}
	proposals := make([]domain.FindingAdjudicationProposal, 0, len(entries))
	for _, entry := range entries {
		finding := findingsByID[entry.FindingID]
		proposals = append(proposals, domain.FindingAdjudicationProposal{
			FindingID:        entry.FindingID,
			FindingMessage:   domain.NormalizeFindingMessage(finding.Message),
			FindingLocation:  finding.Location,
			Producer:         entry.Producer,
			GoalRelationship: entry.GoalRelationship, Compatibility: entry.Compatibility,
			Route: entry.Route, Rationale: entry.Rationale, Evidence: slices.Clone(entry.Evidence),
			CitedRules: entry.CitedRules, Assumptions: entry.Assumptions,
			OpenQuestions: entry.OpenQuestions, Confidence: entry.Confidence,
			OfferedAlternatives: slices.Clone(entry.OfferedAlternatives),
		})
	}
	item, err := domain.NewAttentionItem(domain.AttentionItemInput{
		ID: "finding-adjudication-item", ProjectID: "proj-1",
		Subject: domain.Subject{Type: domain.SubjectRun, ID: domain.SubjectID(runID), RunID: &runID},
		Type:    domain.AttentionFindingAdjudication, Priority: domain.PriorityHigh,
		Reason: "choose a route for the review findings",
		RequestedDecision: []domain.Action{
			domain.ActionAcceptRecommendedRoute, domain.ActionChooseAlternativeRoute,
			domain.ActionDiscuss, domain.ActionStop,
		},
		FindingAdjudication: &domain.FindingAdjudicationBinding{
			RunID: runID, Round: 1, AdjudicationDigest: artifact.Digest, Proposals: proposals,
		},
		PRHeadSHA: "head", ItemVersion: 1,
		InterruptionClass: domain.InterruptionPlannedGate, Status: domain.StatusOpen,
	}, nil)
	if err != nil {
		t.Fatalf("new item: %v", err)
	}
	if err := f.store.Write(ctx, func(tx *store.WriteTx) error { return storetest.BindSubject(ctx, tx, &item) }); err != nil {
		t.Fatal(err)
	}
	if err := f.service.PutItem(ctx, item); err != nil {
		t.Fatalf("put item: %v", err)
	}
	return item
}

func TestSubmitFindingAdjudicationAcceptAndReplay(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t)
	item := seedFindingAdjudicationItem(t, f)
	command := commandOn(item, "command-accept-recommended", domain.ActionAcceptRecommendedRoute)
	result, err := f.service.Submit(ctx, command)
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	if result.Record.Action != domain.ActionAcceptRecommendedRoute || result.Record.Message != "" ||
		len(result.Record.Attachments) != 0 {
		t.Fatalf("record = %+v, want content-free accepted recommendation", result.Record)
	}
	decided, _ := f.itemSnapshotFor(t, item.ID)
	if decided.Status != domain.StatusResolved || decided.DecidedAt == nil {
		t.Fatalf("decided item = status %q at %v", decided.Status, decided.DecidedAt)
	}
	replay, err := f.service.Submit(ctx, command)
	if err != nil || replay.Revision != result.Revision {
		t.Fatalf("replay = %+v, %v; want revision %d", replay, err, result.Revision)
	}
}

func TestSubmitFindingAdjudicationRejectsUnofferedChoice(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t)
	item := seedFindingAdjudicationItem(t, f)
	before := f.revision(t)
	command := commandOn(item, "command-unoffered-alternative", domain.ActionChooseAlternativeRoute)
	command.Payload.AlternativeChoices = []signet.AlternativeChoice{{
		FindingID: "finding-a", Route: domain.RouteDefer,
	}}
	if _, err := f.service.Submit(ctx, command); !errors.Is(err, signet.ErrAlternativeNotOffered) {
		t.Fatalf("Submit = %v, want ErrAlternativeNotOffered", err)
	}
	if after := f.revision(t); after != before {
		t.Fatalf("rejected choice moved revision %d -> %d", before, after)
	}
}

func TestSubmitFindingAdjudicationRejectsRawRowForgedOffer(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t)
	item := seedFindingAdjudicationItem(t, f)
	before := f.revision(t)

	item.FindingAdjudication.Proposals[0].Route = domain.RouteDispute
	item.FindingAdjudication.Proposals[0].OfferedAlternatives = []domain.OfferedAlternative{{
		Route: domain.RouteDecline, Consequence: "record the finding as declined instead",
	}}
	body, err := json.Marshal(item)
	if err != nil {
		t.Fatalf("marshal forged item: %v", err)
	}
	db, err := sql.Open("sqlite", f.dbPath)
	if err != nil {
		t.Fatalf("open raw database: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.ExecContext(ctx, `UPDATE attention_items SET body = ? WHERE id = ?`, string(body), item.ID); err != nil {
		t.Fatalf("forge item body: %v", err)
	}

	command := commandOn(item, "command-forged-offer", domain.ActionChooseAlternativeRoute)
	command.Payload.AlternativeChoices = []signet.AlternativeChoice{{
		FindingID: "finding-a", Route: domain.RouteDecline,
	}}
	if _, err := f.service.Submit(ctx, command); !errors.Is(err, domain.ErrParentKeyMismatch) {
		t.Fatalf("Submit = %v, want ErrParentKeyMismatch", err)
	}
	if after := f.revision(t); after != before {
		t.Fatalf("forged choice moved revision %d -> %d", before, after)
	}
}

func (f fixture) itemSnapshotFor(t *testing.T, itemID domain.ItemID) (domain.AttentionItem, store.Snapshot) {
	t.Helper()
	var item domain.AttentionItem
	var snapshot store.Snapshot
	if err := f.store.Read(context.Background(), func(tx *store.ReadTx) error {
		var err error
		item, snapshot, err = tx.GetAttentionItemSnapshot(context.Background(), itemID)
		return err
	}); err != nil {
		t.Fatalf("GetAttentionItemSnapshot: %v", err)
	}
	return item, snapshot
}
