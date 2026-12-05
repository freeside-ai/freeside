package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/domain/domaintest"
	"github.com/freeside-ai/freeside/daemon/internal/exec/fake"
	"github.com/freeside-ai/freeside/daemon/internal/export"
)

func TestPutAttentionItemRegatesRestoredSpecRevision(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTemplateStoreAt(t, t.TempDir()+"/spec-revision.db", Options{})

	item, priorItem, command, artifacts := internalSpecRevisionFixture(t)
	if err := recordInternalSpecApprovalTerminal(ctx, st, priorItem, 1); err != nil {
		t.Fatalf("record initial specification terminal: %v", err)
	}
	if err := recordInternalSpecRevisionTerminal(ctx, st, item); err != nil {
		t.Fatalf("record spec revision terminal: %v", err)
	}
	if err := st.Write(ctx, func(tx *WriteTx) error {
		for _, artifact := range artifacts {
			if err := tx.PutArtifact(ctx, artifact); err != nil {
				return err
			}
		}
		if err := putTestAttentionItem(ctx, tx, &priorItem); err != nil {
			return err
		}
		if err := tx.PutCommand(ctx, command); err != nil {
			return err
		}
		return putTestAttentionItem(ctx, tx, &item)
	}); err != nil {
		t.Fatalf("seed revision: %v", err)
	}
	if _, err := st.db.ExecContext(ctx, `
		UPDATE attention_items
		SET body = json_set(body, '$.spec_revision.diff.lines_added', 9)
		WHERE id = ?`, item.ID); err != nil {
		t.Fatal(err)
	}

	updated := item
	updated.ItemVersion++
	updated.Status = domain.StatusSuperseded
	updated.SpecRevision = nil
	updated = domaintest.MustConclude(updated)
	err := st.Write(ctx, func(tx *WriteTx) error { return putTestAttentionItem(ctx, tx, &updated) })
	if !errors.Is(err, domain.ErrParentKeyMismatch) {
		t.Fatalf("update carrying restored forged revision = %v, want ErrParentKeyMismatch", err)
	}
}

func TestPutAttentionItemRestoresValidSpecRevision(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTemplateStoreAt(t, t.TempDir()+"/spec-revision.db", Options{})

	item, priorItem, command, artifacts := internalSpecRevisionFixture(t)
	if err := recordInternalSpecApprovalTerminal(ctx, st, priorItem, 1); err != nil {
		t.Fatal(err)
	}
	if err := recordInternalSpecRevisionTerminal(ctx, st, item); err != nil {
		t.Fatal(err)
	}
	if err := st.Write(ctx, func(tx *WriteTx) error {
		for _, artifact := range artifacts {
			if err := tx.PutArtifact(ctx, artifact); err != nil {
				return err
			}
		}
		if err := putTestAttentionItem(ctx, tx, &priorItem); err != nil {
			return err
		}
		if err := tx.PutCommand(ctx, command); err != nil {
			return err
		}
		return putTestAttentionItem(ctx, tx, &item)
	}); err != nil {
		t.Fatalf("seed revision: %v", err)
	}

	updated := item
	updated.ItemVersion++
	updated.Status = domain.StatusSuperseded
	updated.SpecRevision = nil
	updated = domaintest.MustConclude(updated)
	if err := st.Write(ctx, func(tx *WriteTx) error { return putTestAttentionItem(ctx, tx, &updated) }); err != nil {
		t.Fatalf("update carrying restored revision: %v", err)
	}
}

func internalSpecRevisionFixture(
	t *testing.T,
) (domain.AttentionItem, domain.AttentionItem, domain.Command, []domain.Artifact) {
	t.Helper()
	priorProvenance := domain.Provenance{
		ProducerClass: domain.ProducerAgent, ProducerInvocationID: "inv-specify-run-1-1",
		HeadBinding: domain.HeadIndependent, SensitivityClass: domain.SensitivityNormal,
	}
	currentProvenance := priorProvenance
	currentProvenance.ProducerInvocationID = "inv-specify-run-1-2"
	priorBody := "# Specification\n\nKeep the request valid."
	currentBody := "# Specification\n\nKeep the request valid and bound it to 1 MiB."
	summaryText := domain.ClaimText{
		MediaType: domain.MediaTypeTextMarkdown, Content: "Bound the request body to 1 MiB.",
	}
	artifact := func(id domain.ArtifactID, kind domain.ArtifactKind, body string, p domain.Provenance) domain.Artifact {
		t.Helper()
		value, err := domain.NewArtifact(domain.ArtifactInput{
			ID: id, Type: kind, Digest: domain.Digest(contentaddr.Sum([]byte(body))), Provenance: p,
			Metadata: runMeta(),
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
	prior := artifact("spec-implementation-run-1", domain.ArtifactKindSpecification, priorBody, priorProvenance)
	current := artifact("spec-implementation-run-2", domain.ArtifactKindSpecification, currentBody, currentProvenance)
	commentBody := "Bound the request body."
	feedbackProvenance := domain.Provenance{
		ProducerClass: domain.ProducerDaemon, ProducerInvocationID: "inv-specify-run-1-1",
		HeadBinding: domain.HeadIndependent, SensitivityClass: domain.SensitivityNormal,
	}
	feedback := artifact("spec-feedback-revise-spec", domain.ArtifactKindResearch, commentBody, feedbackProvenance)
	addressals := []domain.SpecAddressalClaim{{CommentID: "revise-spec", Response: "Added a 1 MiB bound."}}
	addressalsBody, err := json.Marshal(addressals)
	if err != nil {
		t.Fatal(err)
	}
	addressalsArtifact := artifact(
		"spec-addressals-implementation-run-2", domain.ArtifactKindSpecification,
		string(addressalsBody), currentProvenance,
	)
	runID := domain.RunID("run-1")
	at := time.Date(2026, 8, 29, 20, 0, 0, 0, time.UTC)
	priorItem, err := domain.NewAttentionItem(domain.AttentionItemInput{
		ID: "spec-approval-implementation-run-1", ProjectID: "proj-1",
		Subject: domain.Subject{Type: domain.SubjectRun, ID: "run-1", RunID: &runID},
		Type:    domain.AttentionSpecApproval, Priority: domain.PriorityNormal,
		Reason: "the first specification is ready",
		RequestedDecision: []domain.Action{
			domain.ActionApprove, domain.ActionRequestChanges, domain.ActionDiscuss, domain.ActionStop,
		},
		AgentClaims: []domain.AgentClaim{{
			Label: "Specification", Artifact: prior.ID, Digest: prior.Digest, Provenance: prior.Provenance,
			Text:     &domain.ClaimText{MediaType: domain.MediaTypeTextMarkdown, Content: priorBody},
			Metadata: claimTextMeta(domain.ClaimText{MediaType: domain.MediaTypeTextMarkdown, Content: priorBody}),
		}},
		ItemVersion: 1, InterruptionClass: domain.InterruptionPlannedGate,
		CreatedAt: &at, Status: domain.StatusOpen,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	command, err := domain.NewCommand(domain.CommandInput{
		CommandID: "revise-spec", DeviceID: "device-1", ItemID: priorItem.ID,
		ItemVersion: priorItem.ItemVersion, ArtifactDigests: priorItem.ArtifactDigests,
		Action: domain.ActionRequestChanges, Message: commentBody,
	})
	if err != nil {
		t.Fatal(err)
	}
	item, err := domain.NewAttentionItem(domain.AttentionItemInput{
		ID: "spec-approval-implementation-run-2", ProjectID: "proj-1",
		Subject: domain.Subject{Type: domain.SubjectRun, ID: "run-1", RunID: &runID},
		Type:    domain.AttentionSpecApproval, Priority: domain.PriorityNormal,
		Reason: "a revised specification is ready", RequestedDecision: []domain.Action{domain.ActionApprove},
		AgentClaims: []domain.AgentClaim{
			{
				Label: "Specification", Artifact: current.ID, Digest: current.Digest,
				Provenance: current.Provenance,
				Text:       &domain.ClaimText{MediaType: domain.MediaTypeTextMarkdown, Content: currentBody},
				Metadata:   claimTextMeta(domain.ClaimText{MediaType: domain.MediaTypeTextMarkdown, Content: currentBody}),
			},
			{
				Label: summaryEvidenceLabel, Artifact: "spec-summary-implementation-run-2",
				Digest: summaryText.ComputeDigest(), Provenance: currentProvenance, Text: &summaryText,
				Metadata: claimTextMeta(summaryText),
			},
			{
				Label: "Addressals", Artifact: addressalsArtifact.ID,
				Digest: addressalsArtifact.Digest, Provenance: currentProvenance,
				Metadata: claimMeta(domain.EvidenceMediaImagePNG),
			},
		},
		SpecRevision: &domain.SpecRevisionFacts{
			Iteration: 2, PriorItemID: priorItem.ID,
			PriorSpecArtifactID: prior.ID, PriorSpecDigest: prior.Digest,
			Diff: domain.DeriveSpecDiff(priorBody, currentBody),
			PriorComments: []domain.SpecRevisionComment{{
				CommentID: "revise-spec", ArtifactID: feedback.ID, Digest: feedback.Digest,
				RaisedOnItemID: priorItem.ID, Iteration: 1, Body: commentBody,
			}},
			ClaimedAddressals: addressals, AddressalsDigest: addressalsArtifact.Digest,
		},
		ItemVersion: 1, InterruptionClass: domain.InterruptionPlannedGate,
		CreatedAt: &at, Status: domain.StatusOpen,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return item, priorItem, command, []domain.Artifact{prior, current, feedback, addressalsArtifact}
}

func recordInternalSpecRevisionTerminal(
	ctx context.Context,
	st *Store,
	item domain.AttentionItem,
) error {
	if item.SpecRevision == nil {
		return domain.ErrParentKeyMismatch
	}
	return recordInternalSpecApprovalTerminal(ctx, st, item, item.SpecRevision.Iteration)
}

func recordInternalSpecApprovalTerminal(
	ctx context.Context,
	st *Store,
	item domain.AttentionItem,
	iteration int,
) error {
	if err := st.Write(ctx, func(tx *WriteTx) error { return bindTestSubject(ctx, tx, &item) }); err != nil {
		return err
	}
	var specification *domain.AgentClaim
	var summaryDigest *domain.Digest
	for index := range item.AgentClaims {
		switch item.AgentClaims[index].Label {
		case "Specification":
			specification = &item.AgentClaims[index]
		case summaryEvidenceLabel:
			summaryDigest = &item.AgentClaims[index].Digest
		}
	}
	if specification == nil {
		return domain.ErrParentKeyMismatch
	}
	terminal := blockedWaitSpecificationTerminal{
		InvocationID: specification.Provenance.ProducerInvocationID,
		Iteration:    iteration, Status: "completed",
		ResearchArtifactIDs: []domain.ArtifactID{}, SpecArtifactID: &specification.Artifact,
		ApprovalItemID: &item.ID, SummaryDigest: summaryDigest,
	}
	body, err := json.Marshal(terminal)
	if err != nil {
		return err
	}
	return st.WriteInternal(ctx, func(tx *InternalTx) error {
		_, _, err := tx.RecordInbox(
			ctx, string(terminal.InvocationID), blockedWaitSpecificationTerminalKind, body,
		)
		return err
	})
}

func TestAttentionItemReadAuthenticatesReviewDisputeBinding(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTemplateStoreAt(t, t.TempDir()+"/card-facts.db", Options{})

	at := time.Date(2026, 8, 29, 20, 0, 0, 0, time.UTC)
	run := domain.Run{
		ID: "run-card-facts", ProjectID: "project-1",
		SpecDigest: "sha256:spec", PolicyDigest: "sha256:policy",
	}
	finding := domain.Finding{
		ID: "finding-1", RunID: run.ID, Source: "codex_local",
		Location: &domain.FindingLocation{Path: "daemon/review.go", StartLine: 1, EndLine: 1},
		Message:  "finding one", RawText: "finding one", CreatedAt: at,
	}
	record, err := domain.NewReviewRecord(domain.ReviewRecord{
		InvocationID: "review-card-facts", RunID: run.ID, Round: 2,
		Admission:           fake.RecordAdmission(domain.RoleReviewer, run.ID, "review-card-facts"),
		ConfigurationDigest: domain.Digest("sha256:" + strings.Repeat("c", 64)),
		InstructionDigest:   domain.Digest("sha256:" + strings.Repeat("d", 64)),
		BaseSHA:             "base", HeadSHA: "head", CompletedAt: at,
		CompletionEvidence: domain.Digest("sha256:" + strings.Repeat("e", 64)),
		Outcome:            domain.ReviewFindings, FindingIDs: []domain.FindingID{finding.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	runID := run.ID
	item, err := domain.NewAttentionItem(domain.AttentionItemInput{
		ID: "item-card-facts", ProjectID: run.ProjectID,
		Subject: domain.Subject{Type: domain.SubjectRun, ID: domain.SubjectID(run.ID), RunID: &runID},
		Type:    domain.AttentionReviewDispute, Priority: domain.PriorityHigh,
		Reason: "a review finding is disputed", RequestedDecision: []domain.Action{domain.ActionDiscuss},
		ReviewDispute: &domain.ReviewDisputeBinding{
			RunID: run.ID, Round: record.Round, FindingIDs: []domain.FindingID{finding.ID},
			CompletionEvidence: record.CompletionEvidence,
		},
		ItemVersion: 1, InterruptionClass: domain.InterruptionExceptional,
		CreatedAt: &at, Status: domain.StatusOpen,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Write(ctx, func(tx *WriteTx) error {
		if err := tx.PutRun(ctx, run); err != nil {
			return err
		}
		if err := tx.PutReviewRecord(ctx, record, []domain.Finding{finding}); err != nil {
			return err
		}
		return putTestAttentionItem(ctx, tx, &item)
	}); err != nil {
		t.Fatalf("seed item: %v", err)
	}
	var originalBody string
	if err := st.db.QueryRowContext(ctx,
		`SELECT body FROM attention_items WHERE id = ?`, item.ID).Scan(&originalBody); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name  string
		path  string
		value any
	}{
		{"invented round", "$.review_dispute.round", 3},
		{"invented finding set", "$.review_dispute.finding_ids[0]", "finding-invented"},
		{"invented completion evidence", "$.review_dispute.completion_evidence", "sha256:" + strings.Repeat("f", 64)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := st.db.ExecContext(ctx,
				`UPDATE attention_items SET body = json_set(?, ?, ?) WHERE id = ?`,
				originalBody, tc.path, tc.value, item.ID); err != nil {
				t.Fatal(err)
			}
			reads := []struct {
				name string
				read func(*ReadTx) error
			}{
				{"snapshot", func(tx *ReadTx) error {
					_, _, err := tx.GetAttentionItemSnapshot(ctx, item.ID)
					return err
				}},
				{"history", func(tx *ReadTx) error {
					_, err := tx.GetAttentionItemRecord(ctx, item.ID)
					return err
				}},
			}
			for _, read := range reads {
				err := st.Read(ctx, read.read)
				if !errors.Is(err, domain.ErrParentKeyMismatch) {
					t.Fatalf("%s read = %v, want ErrParentKeyMismatch", read.name, err)
				}
			}
		})
	}
}

func TestAttentionItemReadAuthenticatesBlockedWait(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTemplateStoreAt(t, t.TempDir()+"/blocked-card-fact.db", Options{})

	at := time.Date(2026, 8, 29, 20, 0, 0, 0, time.UTC)
	invocationID := domain.InvocationID("inv-specify-run-blocked-card-fact-1")
	run := domain.Run{
		ID: "run-blocked-card-fact", ProjectID: "project-1",
		SpecDigest: "sha256:spec", PolicyDigest: "sha256:policy",
	}
	runID := run.ID
	specification, err := domain.NewArtifact(domain.ArtifactInput{
		ID: "spec-implementation-run-1", Type: domain.ArtifactKindSpecification,
		Digest: "sha256:specification",
		Provenance: domain.Provenance{
			ProducerClass: domain.ProducerAgent, ProducerInvocationID: invocationID,
			HeadBinding: domain.HeadIndependent, SensitivityClass: domain.SensitivityNormal,
		},
		Metadata: runMeta(),
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	approval, err := domain.NewAttentionItem(domain.AttentionItemInput{
		ID: "spec-approval-implementation-run-1", ProjectID: run.ProjectID,
		Subject: domain.Subject{Type: domain.SubjectRun, ID: domain.SubjectID(run.ID), RunID: &runID},
		Type:    domain.AttentionSpecApproval, Priority: domain.PriorityNormal,
		Reason: "approve the specification", RequestedDecision: []domain.Action{domain.ActionApprove},
		AgentClaims: []domain.AgentClaim{{
			Label: "Specification", Artifact: specification.ID, Digest: specification.Digest,
			Provenance: specification.Provenance,
			Metadata:   claimMeta(domain.EvidenceMediaImagePNG),
		}},
		ItemVersion: 1, InterruptionClass: domain.InterruptionPlannedGate,
		CreatedAt: &at, Status: domain.StatusOpen,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	approvalID := approval.ID
	blocked, err := domain.NewAttentionItem(domain.AttentionItemInput{
		ID: "item-blocked-card-fact", ProjectID: run.ProjectID,
		Subject: domain.Subject{Type: domain.SubjectRun, ID: domain.SubjectID(run.ID), RunID: &runID},
		Type:    domain.AttentionBlocked, Priority: domain.PriorityNormal,
		Reason: "waiting for specification approval", RequestedDecision: []domain.Action{},
		BlockedOn: &domain.BlockedWait{
			Kind: domain.BlockedWaitSpecApproval, Since: at, ItemID: &approvalID,
		},
		ItemVersion: 1, InterruptionClass: domain.InterruptionPlannedGate,
		CreatedAt: &at, Status: domain.StatusSuperseded,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	terminalBody := []byte(`{"invocation_id":"inv-specify-run-blocked-card-fact-1","iteration":1,"status":"completed","research_artifact_ids":[],"spec_artifact_id":"spec-implementation-run-1","approval_item_id":"spec-approval-implementation-run-1"}`)
	if err := st.WriteInternal(ctx, func(tx *InternalTx) error {
		_, _, err := tx.RecordInbox(
			ctx, string(invocationID), blockedWaitSpecificationTerminalKind, terminalBody,
		)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.Write(ctx, func(tx *WriteTx) error {
		if err := tx.PutRun(ctx, run); err != nil {
			return err
		}
		if err := tx.PutArtifact(ctx, specification); err != nil {
			return err
		}
		if err := putTestAttentionItem(ctx, tx, &approval); err != nil {
			return err
		}
		blocked = domaintest.MustConclude(blocked)
		return putTestAttentionItem(ctx, tx, &blocked)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.ExecContext(ctx,
		`UPDATE inbox SET created_at = ? WHERE idempotency_key = ?`,
		formatTime(at), invocationID,
	); err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.ExecContext(ctx,
		`UPDATE attention_items SET body = json_set(body, '$.created_at', NULL) WHERE id = ?`,
		approval.ID,
	); err != nil {
		t.Fatal(err)
	}
	if err := st.Read(ctx, func(tx *ReadTx) error {
		_, err := tx.GetAttentionItem(ctx, blocked.ID)
		return err
	}); err != nil {
		t.Fatalf("legacy approval wait read = %v", err)
	}
	var legacyApprovalBody string
	if err := st.db.QueryRowContext(ctx,
		`SELECT body FROM attention_items WHERE id = ?`, approval.ID,
	).Scan(&legacyApprovalBody); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		mutate func() error
	}{
		{
			name: "wrong terminal kind",
			mutate: func() error {
				_, err := st.db.ExecContext(ctx,
					`UPDATE inbox SET kind = 'other_terminal' WHERE idempotency_key = ?`,
					invocationID,
				)
				return err
			},
		},
		{
			name: "wrong terminal payload",
			mutate: func() error {
				_, err := st.db.ExecContext(ctx,
					`UPDATE inbox SET payload = ? WHERE idempotency_key = ?`,
					[]byte("{}"), invocationID,
				)
				return err
			},
		},
		{
			name: "summary digest on legacy approval",
			mutate: func() error {
				payload := []byte(strings.TrimSuffix(string(terminalBody), "}") +
					`,"summary_digest":"sha256:` + strings.Repeat("a", 64) + `"}`)
				_, err := st.db.ExecContext(ctx,
					`UPDATE inbox SET payload = ? WHERE idempotency_key = ?`,
					payload, invocationID,
				)
				return err
			},
		},
		{
			name: "substituted specification artifact",
			mutate: func() error {
				substitute := specification
				substitute.ID = "spec-implementation-run-substitute-1"
				if err := st.Write(ctx, func(tx *WriteTx) error {
					return tx.PutArtifact(ctx, substitute)
				}); err != nil {
					return err
				}
				_, err := st.db.ExecContext(ctx,
					`UPDATE attention_items SET body = json_set(body, '$.agent_claims[0].artifact_id', ?) WHERE id = ?`,
					substitute.ID, approval.ID,
				)
				return err
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := st.db.ExecContext(ctx,
				`UPDATE inbox SET kind = ?, payload = ? WHERE idempotency_key = ?`,
				blockedWaitSpecificationTerminalKind, terminalBody, invocationID,
			); err != nil {
				t.Fatal(err)
			}
			if _, err := st.db.ExecContext(ctx,
				`UPDATE attention_items SET body = ? WHERE id = ?`,
				legacyApprovalBody, approval.ID,
			); err != nil {
				t.Fatal(err)
			}
			if err := tc.mutate(); err != nil {
				t.Fatal(err)
			}
			err := st.Read(ctx, func(tx *ReadTx) error {
				_, err := tx.GetAttentionItem(ctx, blocked.ID)
				return err
			})
			if !errors.Is(err, domain.ErrParentKeyMismatch) {
				t.Fatalf("read = %v, want ErrParentKeyMismatch", err)
			}
		})
	}
	if _, err := st.db.ExecContext(ctx,
		`UPDATE inbox SET kind = ?, payload = ? WHERE idempotency_key = ?`,
		blockedWaitSpecificationTerminalKind, terminalBody, invocationID,
	); err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.ExecContext(ctx,
		`UPDATE attention_items SET body = ? WHERE id = ?`, legacyApprovalBody, approval.ID,
	); err != nil {
		t.Fatal(err)
	}
	assertAttentionItemFactReadGate(t, st, blocked.ID,
		attentionItemFactMutation{"$.blocked_on.item_id", string(blocked.ID)},
		attentionItemFactMutation{"$.blocked_on.since", at.Add(-time.Hour).Format(time.RFC3339Nano)},
	)
	successor := blocked
	successor.ItemVersion++
	successor.BlockedOn = nil
	err = st.Write(ctx, func(tx *WriteTx) error { return putTestAttentionItem(ctx, tx, &successor) })
	if !errors.Is(err, domain.ErrParentKeyMismatch) {
		t.Fatalf("restored blocked wait put = %v, want ErrParentKeyMismatch", err)
	}
}

// TestStoreRefusesOpenBlockedItem pins the retirement at the store boundary
// (#1925): neither a new open blocked item nor a reopened closed one can be
// written, and a row reopened behind the store's back does not load.
func TestStoreRefusesOpenBlockedItem(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTemplateStoreAt(t, t.TempDir()+"/refuse-open-blocked.db", Options{})
	id := plantClosedBlockedWait(t, ctx, st, "refused")

	var closed domain.AttentionItem
	if err := st.Read(ctx, func(tx *ReadTx) error {
		var err error
		closed, err = tx.GetAttentionItem(ctx, id)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	before := readBlockedRow(t, ctx, st.db, id)
	beforeCount := attentionItemCount(t, ctx, st.db)

	reopened := closed
	reopened.Status = domain.StatusOpen
	reopened.ItemVersion++
	fresh := closed
	fresh.ID = "blocked-fresh"
	fresh.Status = domain.StatusOpen
	for name, item := range map[string]domain.AttentionItem{"reopened": reopened, "new": fresh} {
		err := st.Write(ctx, func(tx *WriteTx) error { return tx.PutAttentionItem(ctx, item) })
		if !errors.Is(err, domain.ErrRetiredItemTypeOpen) {
			t.Fatalf("put %s open blocked item = %v, want ErrRetiredItemTypeOpen", name, err)
		}
	}
	if after := readBlockedRow(t, ctx, st.db, id); after != before {
		t.Fatalf("refused write changed the row:\n got %+v\nwant %+v", after, before)
	}
	if got := attentionItemCount(t, ctx, st.db); got != beforeCount {
		t.Fatalf("attention item count = %d, want %d (no open item stored)", got, beforeCount)
	}

	if _, err := st.db.ExecContext(ctx, `UPDATE attention_items
		SET status = 'open', body = json_set(body, '$.status', 'open') WHERE id = ?`, id); err != nil {
		t.Fatal(err)
	}
	err := st.Read(ctx, func(tx *ReadTx) error {
		_, err := tx.GetAttentionItem(ctx, id)
		return err
	})
	if !errors.Is(err, domain.ErrRetiredItemTypeOpen) {
		t.Fatalf("read of a reopened row = %v, want ErrRetiredItemTypeOpen", err)
	}
}

func TestBlockedWaitTerminalSummaryMatchesApproval(t *testing.T) {
	t.Parallel()
	invocationID := domain.InvocationID("inv-specify-specification-run-1")
	provenance := domain.Provenance{
		ProducerClass: domain.ProducerAgent, ProducerInvocationID: invocationID,
		HeadBinding: domain.HeadIndependent, SensitivityClass: domain.SensitivityNormal,
	}
	specification, err := domain.NewArtifact(domain.ArtifactInput{
		ID: "spec-implementation-run-1", Type: domain.ArtifactKindSpecification,
		Digest: "sha256:specification", Provenance: provenance,
		Metadata: runMeta(),
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	summaryText := domain.ClaimText{
		MediaType: domain.MediaTypeTextMarkdown, Content: "Approved summary.",
	}
	summaryDigest := summaryText.ComputeDigest()
	approval := domain.AttentionItem{AgentClaims: []domain.AgentClaim{
		{
			Label: "Specification", Artifact: specification.ID,
			Digest: specification.Digest, Provenance: provenance,
			Metadata: claimMeta(domain.EvidenceMediaImagePNG),
		},
		{
			Label: export.SummaryEvidenceLabel, Artifact: "spec-summary-implementation-run-1",
			Digest: summaryDigest, Provenance: provenance, Text: &summaryText,
			Metadata: claimTextMeta(summaryText),
		},
	}}
	terminal := blockedWaitSpecificationTerminal{SummaryDigest: &summaryDigest}
	if !blockedWaitTerminalSummaryMatches(terminal, approval, specification) {
		t.Fatal("canonical summary binding rejected")
	}
	approval.AgentClaims[1].Artifact = "spec-summary-foreign-1"
	if blockedWaitTerminalSummaryMatches(terminal, approval, specification) {
		t.Fatal("foreign summary artifact accepted")
	}
}

func TestBlockedWaitTerminalIdentityMatchesApproval(t *testing.T) {
	t.Parallel()
	specificationRun := domain.RunID("specification-run")
	approval := domain.AttentionItem{
		ID: "spec-approval-implementation-run-1",
		Subject: domain.Subject{
			Type: domain.SubjectRun, ID: domain.SubjectID(specificationRun),
			RunID: &specificationRun,
		},
	}
	terminal := blockedWaitSpecificationTerminal{
		InvocationID: "inv-specify-specification-run-1", Iteration: 1,
	}
	specification := domain.Artifact{ID: "spec-implementation-run-1"}
	if !blockedWaitTerminalIdentityMatches(terminal, approval, specification) {
		t.Fatal("canonical terminal identity rejected")
	}

	for _, tc := range []struct {
		name          string
		specification domain.ItemID
		approval      domain.ItemID
	}{
		{
			name:          "empty implementation run",
			specification: "spec--1", approval: "spec-approval--1",
		},
		{
			name:          "same specification and implementation run",
			specification: "spec-specification-run-1",
			approval:      "spec-approval-specification-run-1",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			approval := approval
			approval.ID = tc.approval
			specification := specification
			specification.ID = domain.ArtifactID(tc.specification)
			if blockedWaitTerminalIdentityMatches(terminal, approval, specification) {
				t.Fatal("inauthentic terminal identity accepted")
			}
		})
	}
}

func TestAttentionItemReadAuthenticatesExecutionFailure(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, admission := seedAdmission(t, nil)
	if _, err := st.db.ExecContext(ctx,
		`UPDATE runs SET body = json_set(body, '$.stages[0].name', 'implement') WHERE id = ?`,
		admission.RunID); err != nil {
		t.Fatal(err)
	}
	outcome := domain.ExecutionOutcome{
		InvocationID: admission.InvocationID, AdmissionID: admission.ID,
		Status: domain.ExecutionOutcomeFailed, Summary: "implementation failed",
		Cause:      domain.FailureCauseUnknown,
		RecordedAt: admission.AdmittedAt.Add(time.Minute),
	}
	if err := st.Write(ctx, func(tx *WriteTx) error {
		return tx.RecordExecutionOutcome(ctx, outcome)
	}); err != nil {
		t.Fatal(err)
	}
	runID := admission.RunID
	at := outcome.RecordedAt
	item, err := domain.NewAttentionItem(domain.AttentionItemInput{
		ID: "item-execution-card-fact", ProjectID: "proj-1",
		Subject: domain.Subject{Type: domain.SubjectRun, ID: domain.SubjectID(runID), RunID: &runID},
		Type:    domain.AttentionExecutionFailure, Priority: domain.PriorityUrgent,
		Reason: "implementation failed", RequestedDecision: []domain.Action{domain.ActionRetry},
		ExecutionFailure: &domain.ExecutionFailureFacts{
			Outcome: outcome.Status, Cause: outcome.Cause, Stage: domain.StageNameImplementation,
			InvocationID: admission.InvocationID,
		},
		ItemVersion: 1, InterruptionClass: domain.InterruptionExceptional,
		CreatedAt: &at, Status: domain.StatusOpen,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Write(ctx, func(tx *WriteTx) error {
		return putTestAttentionItem(ctx, tx, &item)
	}); err != nil {
		t.Fatal(err)
	}
	assertAttentionItemFactReadGate(t, st, item.ID,
		attentionItemFactMutation{"$.execution_failure.invocation_id", "inv-invented"},
		attentionItemFactMutation{"$.execution_failure.cause", "quota"})
}

// TestAttentionItemReadAuthenticatesFailureDiagnosis (#3440): the card's
// handoff check must be the outcome's, and its export rejection findings the
// projection of the stored rejection, so a row edited to show other evidence
// fails closed on read.
func TestAttentionItemReadAuthenticatesFailureDiagnosis(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for name, tc := range map[string]struct {
		outcome   func(domain.ExecutionAdmission) domain.ExecutionOutcome
		rejection bool
		mutation  attentionItemFactMutation
	}{
		"handoff check": {
			outcome: func(admission domain.ExecutionAdmission) domain.ExecutionOutcome {
				return domain.ExecutionOutcome{
					InvocationID: admission.InvocationID, AdmissionID: admission.ID,
					Status: domain.ExecutionOutcomeLost, RecordedAt: admission.AdmittedAt.Add(time.Minute),
					CheckFailure: &domain.HandoffCheckFailure{
						Check: domain.WardCheckExportVerification, Evidence: "over the entry cap", ContentEvidence: true,
					},
				}
			},
			mutation: attentionItemFactMutation{"$.execution_failure.handoff_check.evidence", "a retry will pass"},
		},
		"export rejection": {
			outcome: func(admission domain.ExecutionAdmission) domain.ExecutionOutcome {
				return domain.ExecutionOutcome{
					InvocationID: admission.InvocationID, AdmissionID: admission.ID,
					Status: domain.ExecutionOutcomeFailed, Summary: "export rejected",
					Cause: domain.FailureCauseExportRejected, RecordedAt: admission.AdmittedAt.Add(time.Minute),
				}
			},
			rejection: true,
			mutation:  attentionItemFactMutation{"$.execution_failure.export_rejection.findings[0].path", "other.txt"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st, admission := seedAdmission(t, nil)
			if _, err := st.db.ExecContext(ctx,
				`UPDATE runs SET body = json_set(body, '$.stages[0].name', 'implement') WHERE id = ?`,
				admission.RunID); err != nil {
				t.Fatal(err)
			}
			outcome := tc.outcome(admission)
			facts := &domain.ExecutionFailureFacts{
				Outcome: outcome.Status, Cause: outcome.Cause, Stage: domain.StageNameImplementation,
				InvocationID: admission.InvocationID, CheckFailure: outcome.CheckFailure,
				RetryOutlook: domain.DecideRetryOutlook(domain.StageNameImplementation, outcome.Status, outcome.Cause, outcome.CheckFailure),
			}
			if err := st.Write(ctx, func(tx *WriteTx) error {
				if err := tx.RecordExecutionOutcome(ctx, outcome); err != nil {
					return err
				}
				if !tc.rejection {
					return nil
				}
				rejection := domain.ExportRejection{
					InvocationID: admission.InvocationID, AdmissionID: admission.ID,
					Findings:      []domain.ExportRejectionFinding{{Kind: "secret", Path: "config.yaml"}},
					TotalFindings: 3, RecordedAt: outcome.RecordedAt,
				}
				projected := domain.NewExportRejectionFacts(rejection)
				facts.ExportRejection = &projected
				return tx.RecordExportRejection(ctx, rejection)
			}); err != nil {
				t.Fatal(err)
			}
			runID := admission.RunID
			at := outcome.RecordedAt
			item, err := domain.NewAttentionItem(domain.AttentionItemInput{
				ID: "item-failure-diagnosis", ProjectID: "proj-1",
				Subject: domain.Subject{Type: domain.SubjectRun, ID: domain.SubjectID(runID), RunID: &runID},
				Type:    domain.AttentionExecutionFailure, Priority: domain.PriorityUrgent,
				Reason: "implementation failed", RequestedDecision: []domain.Action{domain.ActionDiscuss},
				ExecutionFailure: facts, ItemVersion: 1, InterruptionClass: domain.InterruptionExceptional,
				CreatedAt: &at, Status: domain.StatusOpen,
			}, nil)
			if err != nil {
				t.Fatal(err)
			}
			if err := st.Write(ctx, func(tx *WriteTx) error {
				return putTestAttentionItem(ctx, tx, &item)
			}); err != nil {
				t.Fatal(err)
			}
			assertAttentionItemFactReadGate(t, st, item.ID, tc.mutation)
		})
	}
}

// TestAttentionItemReadAuthenticatesInterpretationFailure: a stored
// interpretation fact is re-gated against the export and the admission on
// every read, so a row edited to name another invocation or stage fails
// closed.
func TestAttentionItemReadAuthenticatesInterpretationFailure(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, admission := seedAdmission(t, nil)
	if _, err := st.db.ExecContext(ctx,
		`UPDATE runs SET body = json_set(body, '$.stages[0].name', 'specification') WHERE id = ?`,
		admission.RunID); err != nil {
		t.Fatal(err)
	}
	export, err := domain.NewExecutionExport(domain.ExecutionExportInput{
		InvocationID: admission.InvocationID, AdmissionID: admission.ID,
		ObservedBaseSHA: admission.Base.BaseSHA, HeadSHA: "cafebabe",
		ManifestDigest: "sha256:manifest", RecordedAt: admission.AdmittedAt.Add(time.Minute),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Write(ctx, func(tx *WriteTx) error {
		return tx.RecordExecutionExport(ctx, export)
	}); err != nil {
		t.Fatal(err)
	}
	runID := admission.RunID
	at := export.RecordedAt
	item, err := domain.NewAttentionItem(domain.AttentionItemInput{
		ID: "item-interpretation-card-fact", ProjectID: "proj-1",
		Subject: domain.Subject{Type: domain.SubjectRun, ID: domain.SubjectID(runID), RunID: &runID},
		Type:    domain.AttentionExecutionFailure, Priority: domain.PriorityUrgent,
		Reason: "research fetch failed", RequestedDecision: []domain.Action{domain.ActionDiscuss, domain.ActionStop},
		InterpretationFailure: &domain.InterpretationFailureFacts{
			Cause: domain.InterpretationFailureResearchFetchFailed, Stage: domain.StageNameSpecification,
			InvocationID: admission.InvocationID,
		},
		ItemVersion: 1, InterruptionClass: domain.InterruptionExceptional,
		CreatedAt: &at, Status: domain.StatusOpen,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Write(ctx, func(tx *WriteTx) error {
		return putTestAttentionItem(ctx, tx, &item)
	}); err != nil {
		t.Fatal(err)
	}
	assertAttentionItemFactReadGate(t, st, item.ID,
		attentionItemFactMutation{"$.interpretation_failure.invocation_id", "inv-invented"},
		attentionItemFactMutation{"$.interpretation_failure.stage", "implementation"})
}

// TestAttentionItemReadsCauselessExecutionFailure covers a failed item stored
// before its facts carried a cause (#2210): the body has no cause, and the
// item reads back with cause unknown, matching its outcome, and a replayed
// put of the item as built today converges on the stored row.
func TestAttentionItemReadsCauselessExecutionFailure(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, admission := seedAdmission(t, nil)
	if _, err := st.db.ExecContext(ctx,
		`UPDATE runs SET body = json_set(body, '$.stages[0].name', 'implement') WHERE id = ?`,
		admission.RunID); err != nil {
		t.Fatal(err)
	}
	insertRawOutcome(t, ctx, st, admission, "unknown", causelessFailedBody(t, admission))
	runID := admission.RunID
	at := admission.AdmittedAt.Add(time.Hour)
	item, err := domain.NewAttentionItem(domain.AttentionItemInput{
		ID: "item-causeless-execution-failure", ProjectID: "proj-1",
		Subject: domain.Subject{Type: domain.SubjectRun, ID: domain.SubjectID(runID), RunID: &runID},
		Type:    domain.AttentionExecutionFailure, Priority: domain.PriorityUrgent,
		Reason: "implementation failed", RequestedDecision: []domain.Action{domain.ActionRetry},
		ExecutionFailure: &domain.ExecutionFailureFacts{
			Outcome: domain.ExecutionOutcomeFailed, Cause: domain.FailureCauseUnknown,
			Stage: domain.StageNameImplementation, InvocationID: admission.InvocationID,
		},
		ItemVersion: 1, InterruptionClass: domain.InterruptionExceptional,
		CreatedAt: &at, Status: domain.StatusOpen,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Write(ctx, func(tx *WriteTx) error {
		return putTestAttentionItem(ctx, tx, &item)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.ExecContext(ctx,
		`UPDATE attention_items SET body = json_remove(body, '$.execution_failure.cause') WHERE id = ?`,
		item.ID); err != nil {
		t.Fatal(err)
	}
	var stored string
	if err := st.db.QueryRowContext(ctx,
		`SELECT body FROM attention_items WHERE id = ?`, item.ID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(stored, `"cause"`) {
		t.Fatalf("seeded body still carries a cause: %s", stored)
	}

	if err := st.Read(ctx, func(tx *ReadTx) error {
		for name, read := range map[string]func() (domain.AttentionItem, error){
			"current": func() (domain.AttentionItem, error) { return tx.GetAttentionItem(ctx, item.ID) },
			"record":  func() (domain.AttentionItem, error) { return tx.GetAttentionItemRecord(ctx, item.ID) },
		} {
			got, err := read()
			if err != nil {
				return fmt.Errorf("%s read: %w", name, err)
			}
			if got.ExecutionFailure == nil || got.ExecutionFailure.Cause != domain.FailureCauseUnknown {
				t.Errorf("%s read facts = %#v, want cause unknown", name, got.ExecutionFailure)
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("read causeless item: %v", err)
	}
	if err := st.Write(ctx, func(tx *WriteTx) error {
		return tx.PutAttentionItem(ctx, item)
	}); err != nil {
		t.Fatalf("replayed put against the causeless row: %v", err)
	}
}

func TestAttentionItemSuccessorReauthenticatesRestoredExecutionFailure(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, admission := seedAdmission(t, nil)
	if _, err := st.db.ExecContext(ctx,
		`UPDATE runs SET body = json_set(body, '$.stages[0].name', 'implement') WHERE id = ?`,
		admission.RunID); err != nil {
		t.Fatal(err)
	}
	outcome := domain.ExecutionOutcome{
		InvocationID: admission.InvocationID, AdmissionID: admission.ID,
		Status: domain.ExecutionOutcomeFailed, Summary: "implementation failed",
		Cause:      domain.FailureCauseUnknown,
		RecordedAt: admission.AdmittedAt.Add(time.Minute),
	}
	if err := st.Write(ctx, func(tx *WriteTx) error {
		return tx.RecordExecutionOutcome(ctx, outcome)
	}); err != nil {
		t.Fatal(err)
	}
	runID := admission.RunID
	at := outcome.RecordedAt
	item, err := domain.NewAttentionItem(domain.AttentionItemInput{
		ID: "item-restored-execution-card-fact", ProjectID: "proj-1",
		Subject: domain.Subject{Type: domain.SubjectRun, ID: domain.SubjectID(runID), RunID: &runID},
		Type:    domain.AttentionExecutionFailure, Priority: domain.PriorityUrgent,
		Reason: "implementation failed", RequestedDecision: []domain.Action{domain.ActionRetry},
		ExecutionFailure: &domain.ExecutionFailureFacts{
			Outcome: outcome.Status, Cause: outcome.Cause, Stage: domain.StageNameImplementation,
			InvocationID: admission.InvocationID,
		},
		ItemVersion: 1, InterruptionClass: domain.InterruptionExceptional,
		CreatedAt: &at, Status: domain.StatusOpen,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Write(ctx, func(tx *WriteTx) error {
		return putTestAttentionItem(ctx, tx, &item)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.ExecContext(ctx,
		`UPDATE attention_items SET body = json_set(body, '$.execution_failure.invocation_id', 'inv-invented') WHERE id = ?`,
		item.ID); err != nil {
		t.Fatal(err)
	}
	successor := item
	successor.ItemVersion++
	successor.ExecutionFailure = nil
	err = st.Write(ctx, func(tx *WriteTx) error { return putTestAttentionItem(ctx, tx, &successor) })
	if !errors.Is(err, domain.ErrParentKeyMismatch) {
		t.Fatalf("restored execution failure put = %v, want ErrParentKeyMismatch", err)
	}
}

func TestCostCompletenessEnumerationsRejectCopiedRunIDTamper(t *testing.T) {
	t.Parallel()
	t.Run("execution admission", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		st, admission := seedAdmission(t, nil)
		otherRun := domain.Run{
			ID: "run-invented", ProjectID: "proj-1",
			SpecDigest: "sha256:spec", PolicyDigest: "sha256:policy",
		}
		if err := st.Write(ctx, func(tx *WriteTx) error { return tx.PutRun(ctx, otherRun) }); err != nil {
			t.Fatal(err)
		}
		if _, err := st.db.ExecContext(ctx,
			`UPDATE execution_admissions SET run_id = 'run-invented' WHERE invocation_id = ?`,
			admission.InvocationID); err != nil {
			t.Fatal(err)
		}
		err := st.Read(ctx, func(tx *ReadTx) error {
			_, err := tx.ListRunExecutionAdmissionRecords(ctx, admission.RunID)
			return err
		})
		if !errors.Is(err, errRowInconsistent) {
			t.Fatalf("admission enumeration = %v, want errRowInconsistent", err)
		}
	})

	t.Run("review failure", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		st := openTemplateStoreAt(t, t.TempDir()+"/review-failure-card-fact.db", Options{})
		run := domain.Run{
			ID: "run-review-failure-card-fact", ProjectID: "project-1",
			SpecDigest: "sha256:spec", PolicyDigest: "sha256:policy",
		}
		otherRun := domain.Run{
			ID: "run-invented", ProjectID: run.ProjectID,
			SpecDigest: run.SpecDigest, PolicyDigest: run.PolicyDigest,
		}
		failure := domain.ReviewFailure{
			InvocationID: "review-failure-card-fact", RunID: run.ID, Round: 1,
			BaseSHA: "base", HeadSHA: "head", Class: domain.ReviewFailureConfiguration,
			Reason:     "configuration refused",
			ObservedAt: time.Date(2026, 8, 30, 12, 0, 0, 0, time.UTC),
		}
		if err := st.Write(ctx, func(tx *WriteTx) error {
			if err := tx.PutRun(ctx, run); err != nil {
				return err
			}
			if err := tx.PutRun(ctx, otherRun); err != nil {
				return err
			}
			return tx.PutReviewFailure(ctx, failure)
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := st.db.ExecContext(ctx,
			`UPDATE review_failures SET run_id = 'run-invented' WHERE invocation_id = ?`,
			failure.InvocationID); err != nil {
			t.Fatal(err)
		}
		err := st.Read(ctx, func(tx *ReadTx) error {
			_, err := tx.ListReviewFailures(ctx, run.ID)
			return err
		})
		if !errors.Is(err, errRowInconsistent) {
			t.Fatalf("review-failure enumeration = %v, want errRowInconsistent", err)
		}
	})
}

type attentionItemFactMutation struct {
	path  string
	value any
}

func assertAttentionItemFactReadGate(
	t *testing.T, st *Store, itemID domain.ItemID, mutations ...attentionItemFactMutation,
) {
	t.Helper()
	ctx := context.Background()
	var originalBody string
	if err := st.db.QueryRowContext(ctx,
		`SELECT body FROM attention_items WHERE id = ?`, itemID).Scan(&originalBody); err != nil {
		t.Fatal(err)
	}
	for _, mutation := range mutations {
		if _, err := st.db.ExecContext(ctx,
			`UPDATE attention_items SET body = json_set(?, ?, ?) WHERE id = ?`,
			originalBody, mutation.path, mutation.value, itemID); err != nil {
			t.Fatal(err)
		}
		reads := []struct {
			name string
			read func(*ReadTx) error
		}{
			{"snapshot", func(tx *ReadTx) error {
				_, _, err := tx.GetAttentionItemSnapshot(ctx, itemID)
				return err
			}},
			{"history", func(tx *ReadTx) error {
				_, err := tx.GetAttentionItemRecord(ctx, itemID)
				return err
			}},
		}
		for _, read := range reads {
			err := st.Read(ctx, read.read)
			if !errors.Is(err, domain.ErrParentKeyMismatch) {
				t.Fatalf("%s %s read = %v, want ErrParentKeyMismatch",
					mutation.path, read.name, err)
			}
		}
	}
}

func TestPutAttentionItemRefusesASpecRevisionWhosePriorLacksExactlyOneFewerComment(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTemplateStoreAt(t, t.TempDir()+"/spec-revision-chain.db", Options{})

	first := internalSpecStage(t, 1, nil, nil)
	firstComment, firstCommand, firstFeedback := internalSpecComment(t, "revise-first", first, 1)
	second := internalSpecStage(t, 2, &first, []domain.SpecRevisionComment{firstComment})
	secondComment, secondCommand, secondFeedback := internalSpecComment(t, "revise-second", second, 2)
	skipping := internalSpecStage(t, 3, &first, []domain.SpecRevisionComment{firstComment})
	skippingComment, skippingCommand, skippingFeedback := internalSpecComment(t, "revise-skipping", skipping, 3)
	forged := internalSpecStage(t, 4, &skipping, []domain.SpecRevisionComment{
		firstComment, secondComment, skippingComment,
	})

	for iteration, stage := range []internalSpecChainStage{first, second, skipping, forged} {
		if err := recordInternalSpecApprovalTerminal(ctx, st, stage.item, iteration+1); err != nil {
			t.Fatalf("record iteration %d terminal: %v", iteration+1, err)
		}
	}
	if err := st.Write(ctx, func(tx *WriteTx) error {
		artifacts := []domain.Artifact{firstFeedback, secondFeedback, skippingFeedback}
		for _, stage := range []internalSpecChainStage{first, second, skipping, forged} {
			artifacts = append(artifacts, stage.artifacts...)
		}
		for _, artifact := range artifacts {
			if err := tx.PutArtifact(ctx, artifact); err != nil {
				return err
			}
		}
		for _, step := range []struct {
			stage   internalSpecChainStage
			command domain.Command
		}{
			{first, firstCommand}, {second, secondCommand}, {skipping, skippingCommand},
		} {
			if err := putTestAttentionItem(ctx, tx, &step.stage.item); err != nil {
				return err
			}
			if err := tx.PutCommand(ctx, step.command); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed chain: %v", err)
	}

	err := st.Write(ctx, func(tx *WriteTx) error { return putTestAttentionItem(ctx, tx, &forged.item) })
	if !errors.Is(err, domain.ErrParentKeyMismatch) {
		t.Fatalf("revision whose prior has two fewer comments = %v, want ErrParentKeyMismatch", err)
	}
}

type internalSpecChainStage struct {
	item      domain.AttentionItem
	spec      domain.Artifact
	body      string
	artifacts []domain.Artifact
}

func internalSpecStage(
	t *testing.T,
	iteration int,
	prior *internalSpecChainStage,
	comments []domain.SpecRevisionComment,
) internalSpecChainStage {
	t.Helper()
	provenance := domain.Provenance{
		ProducerClass: domain.ProducerAgent, ProducerInvocationID: domain.SpecificationInvocationID("run-1", iteration),
		HeadBinding: domain.HeadIndependent, SensitivityClass: domain.SensitivityNormal,
	}
	artifact := func(id domain.ArtifactID, body string) domain.Artifact {
		t.Helper()
		value, err := domain.NewArtifact(domain.ArtifactInput{
			ID: id, Type: domain.ArtifactKindSpecification, Digest: domain.Digest(contentaddr.Sum([]byte(body))),
			Provenance: provenance, Metadata: runMeta(),
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
	body := fmt.Sprintf("# Specification\n\nIteration %d of the request bound.", iteration)
	spec := artifact(domain.ArtifactID(fmt.Sprintf("spec-implementation-run-%d", iteration)), body)
	specText := domain.ClaimText{MediaType: domain.MediaTypeTextMarkdown, Content: body}
	stage := internalSpecChainStage{spec: spec, body: body, artifacts: []domain.Artifact{spec}}
	runID := domain.RunID("run-1")
	at := time.Date(2026, 8, 29, 20, iteration, 0, 0, time.UTC)
	input := domain.AttentionItemInput{
		ID: domain.SpecificationApprovalItemID("implementation-run", iteration), ProjectID: "proj-1",
		Subject: domain.Subject{Type: domain.SubjectRun, ID: "run-1", RunID: &runID},
		Type:    domain.AttentionSpecApproval, Priority: domain.PriorityNormal,
		Reason: fmt.Sprintf("specification iteration %d is ready", iteration),
		RequestedDecision: []domain.Action{
			domain.ActionApprove, domain.ActionRequestChanges, domain.ActionDiscuss, domain.ActionStop,
		},
		AgentClaims: []domain.AgentClaim{{
			Label: "Specification", Artifact: spec.ID, Digest: spec.Digest, Provenance: provenance,
			Text: &specText, Metadata: claimTextMeta(specText),
		}},
		ItemVersion: 1, InterruptionClass: domain.InterruptionPlannedGate,
		CreatedAt: &at, Status: domain.StatusOpen,
	}
	if prior != nil {
		addressals := make([]domain.SpecAddressalClaim, 0, len(comments))
		for _, comment := range comments {
			addressals = append(addressals, domain.SpecAddressalClaim{CommentID: comment.CommentID, Response: "Addressed."})
		}
		addressalsBody, err := json.Marshal(addressals)
		if err != nil {
			t.Fatal(err)
		}
		addressalsArtifact := artifact(
			domain.ArtifactID(fmt.Sprintf("spec-addressals-implementation-run-%d", iteration)), string(addressalsBody),
		)
		summary := domain.ClaimText{
			MediaType: domain.MediaTypeTextMarkdown, Content: fmt.Sprintf("Revised for iteration %d.", iteration),
		}
		input.AgentClaims = append(input.AgentClaims,
			domain.AgentClaim{
				Label: summaryEvidenceLabel, Artifact: domain.ArtifactID(fmt.Sprintf("spec-summary-implementation-run-%d", iteration)),
				Digest: summary.ComputeDigest(), Provenance: provenance, Text: &summary, Metadata: claimTextMeta(summary),
			},
			domain.AgentClaim{
				Label: "Addressals", Artifact: addressalsArtifact.ID, Digest: addressalsArtifact.Digest,
				Provenance: provenance, Metadata: claimMeta(domain.EvidenceMediaImagePNG),
			},
		)
		input.SpecRevision = &domain.SpecRevisionFacts{
			Iteration: iteration, PriorItemID: prior.item.ID,
			PriorSpecArtifactID: prior.spec.ID, PriorSpecDigest: prior.spec.Digest,
			Diff:          domain.DeriveSpecDiff(prior.body, body),
			PriorComments: comments, ClaimedAddressals: addressals, AddressalsDigest: addressalsArtifact.Digest,
		}
		stage.artifacts = append(stage.artifacts, addressalsArtifact)
	}
	item, err := domain.NewAttentionItem(input, nil)
	if err != nil {
		t.Fatal(err)
	}
	stage.item = item
	return stage
}

func internalSpecComment(
	t *testing.T,
	commandID string,
	on internalSpecChainStage,
	iteration int,
) (domain.SpecRevisionComment, domain.Command, domain.Artifact) {
	t.Helper()
	body := "Address " + commandID + "."
	feedback, err := domain.NewArtifact(domain.ArtifactInput{
		ID: domain.SpecificationFeedbackArtifactID(commandID), Type: domain.ArtifactKindResearch,
		Digest: domain.Digest(contentaddr.Sum([]byte(body))),
		Provenance: domain.Provenance{
			ProducerClass: domain.ProducerDaemon, ProducerInvocationID: domain.SpecificationInvocationID("run-1", iteration),
			HeadBinding: domain.HeadIndependent, SensitivityClass: domain.SensitivityNormal,
		},
		Metadata: runMeta(),
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	command, err := domain.NewCommand(domain.CommandInput{
		CommandID: commandID, DeviceID: "device-1", ItemID: on.item.ID,
		ItemVersion: on.item.ItemVersion, ArtifactDigests: on.item.ArtifactDigests,
		Action: domain.ActionRequestChanges, Message: body,
	})
	if err != nil {
		t.Fatal(err)
	}
	comment := domain.SpecRevisionComment{
		CommentID: commandID, ArtifactID: feedback.ID, Digest: feedback.Digest,
		RaisedOnItemID: on.item.ID, Iteration: iteration, Body: body,
	}
	return comment, command, feedback
}
