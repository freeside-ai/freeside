package store

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestProposalInstanceReconstructionRejectsTampering(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTemplateStoreAt(t, filepath.Join(t.TempDir(), "store.db"), Options{})
	policy, err := domain.NewResolvedPolicy("proposal-policy-run", []domain.PolicyKey{{
		Key: "paths", Value: "daemon/", Provenance: domain.KeyProvenance{
			Source: domain.ProvenanceOverride,
			Digest: domain.Digest("sha256:" + strings.Repeat("a", 64)),
		},
	}})
	if err != nil {
		t.Fatal(err)
	}
	handles := []domain.OpaqueSubjectHandle{domain.OpaqueSubjectHandle(domain.WorkUnitIDForRun(policy.RunID))}
	proposal, err := domain.NewEffectProposal(domain.EffectTaskProposal, domain.TaskProposalParameters{
		SubjectHandle: handles[0], Intent: domain.TaskProposalIntentImplement,
		ExpectedCostUnits: 10, Scope: domain.TaskProposalScope{ComponentCount: 1, DeclaredPathCount: 1},
	}, policy)
	if err != nil {
		t.Fatal(err)
	}
	var instance domain.ProposalInstance
	if err := st.Write(ctx, func(tx *WriteTx) error {
		if err := tx.PutRun(ctx, domain.Run{
			ID: policy.RunID, ProjectID: "project-1", SpecDigest: "sha256:spec", PolicyDigest: policy.Digest,
		}); err != nil {
			return err
		}
		if err := tx.PutResolvedPolicy(ctx, policy); err != nil {
			return err
		}
		declaration, err := domain.NewWorkUnitDeclaration(domain.WorkUnitDeclarationInput{
			CompletionCriterion: domain.CompletionBoundPRMerged,
			DeclaredPaths:       domain.CanonicalDeclaredPaths(policy),
		}, policy.RunID, "project-1", time.Date(2026, 8, 11, 11, 0, 0, 0, time.UTC))
		if err != nil {
			return err
		}
		if err := tx.RecordWorkUnitDeclaration(ctx, declaration); err != nil {
			return err
		}
		instance, _, err = tx.AllocateProposalInstance(ctx,
			domain.ProposalAdmissionKey{Source: domain.ProposalSourceUpstreamEvent, UpstreamEventID: "event-1"},
			"batch-1", proposal, time.Date(2026, 8, 11, 12, 0, 0, 0, time.UTC))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	mismatched, err := domain.NewEffectProposal(domain.EffectTaskProposal, domain.TaskProposalParameters{
		SubjectHandle: handles[0], Intent: domain.TaskProposalIntentImplement,
		ExpectedCostUnits: 10, Scope: domain.TaskProposalScope{ComponentCount: 1, DeclaredPathCount: 2},
	}, policy)
	if err != nil {
		t.Fatal(err)
	}
	err = st.Write(ctx, func(tx *WriteTx) error {
		_, _, err := tx.AllocateProposalInstance(ctx,
			domain.ProposalAdmissionKey{Source: domain.ProposalSourceUpstreamEvent, UpstreamEventID: "event-scope-mismatch"},
			"batch-1", mismatched, time.Date(2026, 8, 11, 12, 0, 0, 0, time.UTC))
		return err
	})
	if !errors.Is(err, domain.ErrEffectProposalInconsistent) {
		t.Fatalf("direct allocation scope mismatch error = %v, want ErrEffectProposalInconsistent", err)
	}

	for _, tc := range []struct {
		name   string
		mutate string
		want   error
	}{
		{"column body mismatch", `UPDATE effect_proposal_instances SET content_digest = 'sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb' WHERE instance_id = ?`, errRowInconsistent},
		{"unknown body field", `UPDATE effect_proposal_instances SET body = json_set(body, '$.unknown', true) WHERE instance_id = ?`, nil},
		{"forged trusted digest", `UPDATE effect_proposal_instances SET body = json_set(body, '$.proposal.digest', 'sha256:cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc') WHERE instance_id = ?`, domain.ErrEffectProposalDigestMismatch},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := st.db.ExecContext(ctx, tc.mutate, instance.ID); err != nil {
				t.Fatal(err)
			}
			err := st.Read(ctx, func(tx *ReadTx) error {
				_, err := tx.GetProposalInstance(ctx, instance.ID)
				return err
			})
			if err == nil || (tc.want != nil && !errors.Is(err, tc.want)) {
				t.Fatalf("read error = %v, want %v", err, tc.want)
			}
			err = st.Read(ctx, func(tx *ReadTx) error {
				_, err := tx.ListProposalEvidence(ctx)
				return err
			})
			if err == nil || (tc.want != nil && !errors.Is(err, tc.want)) {
				t.Fatalf("evidence list error = %v, want %v", err, tc.want)
			}
			key, _ := instance.Admission.String()
			body, _ := marshalProposalInstance(instance)
			if _, restoreErr := st.db.ExecContext(ctx, `UPDATE effect_proposal_instances SET
				admission_key = ?, proposal_batch_id = ?, effect_kind = ?, content_digest = ?,
				resolved_policy_run_id = ?, resolved_policy_digest = ?, subject_handle = ?,
				created_at = ?, body = ? WHERE instance_id = ?`,
				key, instance.ProposalBatchID, instance.Proposal.Kind, instance.Proposal.Digest,
				instance.Proposal.ResolvedPolicyRunID, instance.Proposal.ResolvedPolicyDigest,
				instance.Proposal.TaskProposal.SubjectHandle, formatTime(instance.CreatedAt), string(body), instance.ID); restoreErr != nil {
				t.Fatal(restoreErr)
			}
		})
	}

	t.Run("coordinated initial scope tamper", func(t *testing.T) {
		tamperedInstance := instance
		tamperedInstance.Proposal = mismatched
		body, err := marshalProposalInstance(tamperedInstance)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.db.ExecContext(ctx, `UPDATE effect_proposal_instances SET
			content_digest = ?, body = ? WHERE instance_id = ?`, mismatched.Digest, string(body), instance.ID); err != nil {
			t.Fatal(err)
		}
		err = st.Read(ctx, func(tx *ReadTx) error {
			_, err := tx.GetProposalInstance(ctx, instance.ID)
			return err
		})
		if !errors.Is(err, domain.ErrEffectProposalInconsistent) {
			t.Fatalf("tampered initial proposal error = %v, want ErrEffectProposalInconsistent", err)
		}
		artifact, err := tamperedInstance.EvidenceArtifact()
		if err != nil {
			t.Fatal(err)
		}
		err = st.Read(ctx, func(tx *ReadTx) error {
			return tx.gateEffectProposalArtifact(ctx, artifact)
		})
		if !errors.Is(err, domain.ErrEffectProposalInconsistent) {
			t.Fatalf("tampered initial carrier error = %v, want ErrEffectProposalInconsistent", err)
		}
		body, err = marshalProposalInstance(instance)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.db.ExecContext(ctx, `UPDATE effect_proposal_instances SET
			content_digest = ?, body = ? WHERE instance_id = ?`, proposal.Digest, string(body), instance.ID); err != nil {
			t.Fatal(err)
		}
	})

	historical, err := domain.NewResolvedPolicy("historical-policy-run", policy.Keys)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Write(ctx, func(tx *WriteTx) error {
		if err := tx.PutRun(ctx, domain.Run{
			ID: historical.RunID, ProjectID: "project-1",
			SpecDigest: "sha256:historical-spec", PolicyDigest: historical.Digest,
		}); err != nil {
			return err
		}
		return tx.PutResolvedPolicy(ctx, historical)
	}); err != nil {
		t.Fatal(err)
	}
	staleProposal, err := domain.NewEffectProposal(domain.EffectTaskProposal, *instance.Proposal.TaskProposal, historical)
	if err != nil {
		t.Fatal(err)
	}
	staleInstance := instance
	staleInstance.Proposal = staleProposal
	body, err := marshalProposalInstance(staleInstance)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.ExecContext(ctx, `UPDATE effect_proposal_instances SET
		content_digest = ?, resolved_policy_run_id = ?, resolved_policy_digest = ?, body = ?
		WHERE instance_id = ?`, staleProposal.Digest, staleProposal.ResolvedPolicyRunID,
		staleProposal.ResolvedPolicyDigest, string(body), instance.ID); err != nil {
		t.Fatal(err)
	}
	err = st.Read(ctx, func(tx *ReadTx) error {
		_, err := tx.GetProposalInstance(ctx, instance.ID)
		return err
	})
	if !errors.Is(err, domain.ErrProposalPolicyMismatch) {
		t.Fatalf("historical proposal policy error = %v, want ErrProposalPolicyMismatch", err)
	}
	staleArtifact, err := staleInstance.EvidenceArtifact()
	if err != nil {
		t.Fatal(err)
	}
	err = st.Read(ctx, func(tx *ReadTx) error {
		return tx.gateEffectProposalArtifact(ctx, staleArtifact)
	})
	if !errors.Is(err, domain.ErrProposalPolicyMismatch) {
		t.Fatalf("historical proposal carrier error = %v, want ErrProposalPolicyMismatch", err)
	}
}

func TestProposalLedgerRejectsMismatchedCommandAuthority(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTemplateStoreAt(t, filepath.Join(t.TempDir(), "store.db"), Options{})
	policy, err := domain.NewResolvedPolicy("proposal-policy-run", []domain.PolicyKey{{
		Key: "paths", Value: "daemon/", Provenance: domain.KeyProvenance{
			Source: domain.ProvenanceOverride,
			Digest: domain.Digest("sha256:" + strings.Repeat("a", 64)),
		},
	}})
	if err != nil {
		t.Fatal(err)
	}
	handles := []domain.OpaqueSubjectHandle{domain.OpaqueSubjectHandle(domain.WorkUnitIDForRun(policy.RunID))}
	proposal, err := domain.NewEffectProposal(domain.EffectTaskProposal, domain.TaskProposalParameters{
		SubjectHandle: handles[0], Intent: domain.TaskProposalIntentImplement,
		ExpectedCostUnits: 10, Scope: domain.TaskProposalScope{ComponentCount: 1, DeclaredPathCount: 1},
	}, policy)
	if err != nil {
		t.Fatal(err)
	}
	revised, err := domain.NewEffectProposal(domain.EffectTaskProposal, domain.TaskProposalParameters{
		SubjectHandle: handles[0], Intent: domain.TaskProposalIntentImplement,
		ExpectedCostUnits: 20, Scope: domain.TaskProposalScope{ComponentCount: 1, DeclaredPathCount: 1},
	}, policy)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 8, 11, 12, 0, 0, 0, time.UTC)
	var instance domain.ProposalInstance
	var item domain.AttentionItem
	err = st.Write(ctx, func(tx *WriteTx) error {
		if err := tx.PutRun(ctx, domain.Run{
			ID: policy.RunID, ProjectID: "project-1", SpecDigest: "sha256:spec", PolicyDigest: policy.Digest,
		}); err != nil {
			return err
		}
		if err := tx.PutResolvedPolicy(ctx, policy); err != nil {
			return err
		}
		declaration, err := domain.NewWorkUnitDeclaration(domain.WorkUnitDeclarationInput{
			CompletionCriterion: domain.CompletionBoundPRMerged,
			DeclaredPaths:       domain.CanonicalDeclaredPaths(policy),
		}, policy.RunID, "project-1", at.Add(-time.Hour))
		if err != nil {
			return err
		}
		if err := tx.RecordWorkUnitDeclaration(ctx, declaration); err != nil {
			return err
		}
		instance, _, err = tx.AllocateProposalInstance(ctx,
			domain.ProposalAdmissionKey{Source: domain.ProposalSourceUpstreamEvent, UpstreamEventID: "event-1"},
			"batch-1", proposal, at)
		if err != nil {
			return err
		}
		recipe := domain.EffectProposalRecipeDigest
		forged, err := domain.NewArtifact(domain.ArtifactInput{
			ID: "effect-proposal/forged", Type: domain.ArtifactKindEvidence, Digest: proposal.Digest,
			Provenance: domain.Provenance{
				ProducerClass:        domain.ProducerDaemon,
				ProducerInvocationID: domain.InvocationID("effect-proposal/" + string(instance.ID)),
				HeadBinding:          domain.HeadIndependent, VerificationRecipeDigest: &recipe,
				SensitivityClass: domain.SensitivityNormal,
			},
			Metadata: runMeta(),
		}, map[domain.Digest]bool{recipe: true})
		if err != nil {
			return err
		}
		if err := tx.PutArtifact(ctx, forged); !errors.Is(err, domain.ErrEffectProposalInconsistent) {
			t.Fatalf("forged proposal carrier error = %v, want ErrEffectProposalInconsistent", err)
		}
		artifact, err := instance.EvidenceArtifact()
		if err != nil {
			return err
		}
		if err := tx.PutArtifact(ctx, artifact); err != nil {
			return err
		}
		item, err = domain.NewAttentionItem(domain.AttentionItemInput{
			ID: domain.ItemID(instance.ID), ProjectID: "project-1",
			Subject: domain.Subject{Type: domain.SubjectProposalBatch, ID: "batch-1"},
			Type:    domain.AttentionTaskProposal, Priority: domain.PriorityNormal,
			Reason: "start the accepted work", RequestedDecision: []domain.Action{
				domain.ActionStart, domain.ActionStartWithChanges, domain.ActionDecline, domain.ActionSnooze,
			},
			EvidenceSnapshot: []domain.Artifact{artifact}, ItemVersion: 1,
			InterruptionClass: domain.InterruptionPlannedGate, Status: domain.StatusOpen,
		}, map[domain.Digest]bool{domain.EffectProposalRecipeDigest: true})
		if err != nil {
			return err
		}
		if err := tx.PutAttentionItem(ctx, item); err != nil {
			return err
		}
		if err := tx.BindProposalItem(ctx, item.ID, instance.ID, proposal.Digest, nil); err != nil {
			return err
		}
		command, err := domain.NewCommand(domain.CommandInput{
			CommandID: "command-start", DeviceID: "device-1", ItemID: item.ID,
			ItemVersion: item.ItemVersion, ArtifactDigests: item.ArtifactDigests, Action: domain.ActionStart,
		})
		if err != nil {
			return err
		}
		if err := tx.PutCommand(ctx, command); err != nil {
			return err
		}
		wrongDigest := revised.Digest
		for name, attempt := range map[string]func() error{
			"decision action": func() error {
				return tx.RecordProposalDecision(ctx, instance.ID, command.CommandID, domain.ActionDecline, nil, at)
			},
			"decision digest": func() error {
				return tx.RecordProposalDecision(ctx, instance.ID, command.CommandID, domain.ActionStart, &wrongDigest, at)
			},
			"revision action": func() error {
				return tx.PutProposalRevision(ctx, instance, proposal, revised, command.CommandID, at)
			},
			"snooze action": func() error {
				return tx.RecordProposalSnooze(ctx, instance.ID, command.CommandID, at.Add(time.Hour), at)
			},
		} {
			if err := attempt(); !errors.Is(err, domain.ErrTransitionCommandMismatch) {
				t.Fatalf("%s error = %v, want ErrTransitionCommandMismatch", name, err)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Read(ctx, func(tx *ReadTx) error {
		var err error
		item, err = tx.GetAttentionItem(ctx, item.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	err = st.Write(ctx, func(tx *WriteTx) error {
		command, err := domain.NewCommand(domain.CommandInput{
			CommandID: "command-revision", DeviceID: "device-1", ItemID: item.ID,
			ItemVersion: item.ItemVersion, ArtifactDigests: item.ArtifactDigests,
			Action: domain.ActionStartWithChanges,
			Message: `{"intent":"implement_subject","expected_cost_units":20,` +
				`"scope":{"component_count":1,"declared_path_count":1,"touches_control_plane":false}}`,
		})
		if err != nil {
			return err
		}
		if err := tx.PutCommand(ctx, command); err != nil {
			return err
		}
		return tx.PutProposalRevision(ctx, instance, proposal, revised, command.CommandID, at)
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Run("evidence list carries the instance and its authenticated revision", func(t *testing.T) {
		var evidence []domain.ProposalInstance
		if err := st.Read(ctx, func(tx *ReadTx) error {
			var err error
			evidence, err = tx.ListProposalEvidence(ctx)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if len(evidence) != 2 || evidence[0].ID != instance.ID || evidence[1].ID != instance.ID ||
			evidence[0].Proposal.Digest != proposal.Digest || evidence[1].Proposal.Digest != revised.Digest {
			t.Fatalf("evidence = %#v, want the instance then its revision", evidence)
		}
		if _, err := st.db.ExecContext(ctx, `UPDATE effect_proposal_revisions SET supersedes_digest = ?
			WHERE command_id = 'command-revision'`, revised.Digest); err != nil {
			t.Fatal(err)
		}
		err := st.Read(ctx, func(tx *ReadTx) error {
			_, err := tx.ListProposalEvidence(ctx)
			return err
		})
		if !errors.Is(err, errRowInconsistent) {
			t.Fatalf("evidence list over a tampered revision error = %v, want row inconsistency", err)
		}
		if _, err := st.db.ExecContext(ctx, `UPDATE effect_proposal_revisions SET supersedes_digest = ?
			WHERE command_id = 'command-revision'`, proposal.Digest); err != nil {
			t.Fatal(err)
		}
	})
	revisionInstance := instance
	revisionInstance.Proposal = revised
	revisionArtifact, err := revisionInstance.EvidenceArtifact()
	if err != nil {
		t.Fatal(err)
	}
	t.Run("revision authentication does not recurse through authoring item evidence", func(t *testing.T) {
		rebound := item
		rebound.EvidenceSnapshot = []domain.Artifact{revisionArtifact}
		rebound.ArtifactDigests = []domain.Digest{revisionArtifact.Digest}
		reboundBody, err := encode(rebound)
		if err != nil {
			t.Fatal(err)
		}
		originalBody, err := encode(item)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.db.ExecContext(ctx, `UPDATE attention_items SET body = ? WHERE id = ?`, reboundBody, item.ID); err != nil {
			t.Fatal(err)
		}
		err = st.Read(ctx, func(tx *ReadTx) error {
			return tx.gateEffectProposalArtifact(ctx, revisionArtifact)
		})
		if !errors.Is(err, errRowInconsistent) {
			t.Fatalf("revision rebound through authoring item error = %v, want row inconsistency", err)
		}
		if _, err := st.db.ExecContext(ctx, `UPDATE attention_items SET body = ? WHERE id = ?`, originalBody, item.ID); err != nil {
			t.Fatal(err)
		}
	})
	substitutedPrior, err := domain.NewEffectProposal(domain.EffectTaskProposal, domain.TaskProposalParameters{
		SubjectHandle: handles[0], Intent: domain.TaskProposalIntentImplement,
		ExpectedCostUnits: 15, Scope: domain.TaskProposalScope{ComponentCount: 1, DeclaredPathCount: 1},
	}, policy)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.ExecContext(ctx, `UPDATE effect_proposal_items SET content_digest = ? WHERE item_id = ?`,
		substitutedPrior.Digest, item.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.ExecContext(ctx, `UPDATE effect_proposal_revisions SET supersedes_digest = ?
		WHERE command_id = 'command-revision'`, substitutedPrior.Digest); err != nil {
		t.Fatal(err)
	}
	substitutedInstance := instance
	substitutedInstance.Proposal = substitutedPrior
	err = st.Read(ctx, func(tx *ReadTx) error {
		_, _, err := tx.authenticatedProposalRevision(ctx, substitutedInstance, revised.Digest)
		return err
	})
	if !errors.Is(err, errRowInconsistent) {
		t.Fatalf("revision with substituted prior error = %v, want row inconsistency", err)
	}
	if _, err := st.db.ExecContext(ctx, `UPDATE effect_proposal_items SET content_digest = ? WHERE item_id = ?`,
		proposal.Digest, item.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.ExecContext(ctx, `UPDATE effect_proposal_revisions SET supersedes_digest = ?
		WHERE command_id = 'command-revision'`, proposal.Digest); err != nil {
		t.Fatal(err)
	}
	historical, err := domain.NewResolvedPolicy("historical-proposal-policy-run", policy.Keys)
	if err != nil {
		t.Fatal(err)
	}
	historicalRevision, err := domain.NewEffectProposal(
		domain.EffectTaskProposal, *revised.TaskProposal, historical)
	if err != nil {
		t.Fatal(err)
	}
	historicalBody, err := historicalRevision.Encode()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.ExecContext(ctx, `UPDATE effect_proposal_revisions
		SET content_digest = ?, body = ? WHERE command_id = 'command-revision'`,
		historicalRevision.Digest, string(historicalBody)); err != nil {
		t.Fatal(err)
	}
	historicalRevisionInstance := instance
	historicalRevisionInstance.Proposal = historicalRevision
	historicalRevisionArtifact, err := historicalRevisionInstance.EvidenceArtifact()
	if err != nil {
		t.Fatal(err)
	}
	err = st.Read(ctx, func(tx *ReadTx) error {
		return tx.gateEffectProposalArtifact(ctx, historicalRevisionArtifact)
	})
	if !errors.Is(err, errRowInconsistent) {
		t.Fatalf("historical revision carrier error = %v, want row inconsistency", err)
	}
	currentRevisionInstance := instance
	currentRevisionInstance.Proposal = revised
	currentRevisionArtifact, err := currentRevisionInstance.EvidenceArtifact()
	if err != nil {
		t.Fatal(err)
	}
	currentRevisionBody, err := revised.Encode()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.ExecContext(ctx, `UPDATE effect_proposal_revisions
		SET content_digest = ?, body = ?, command_id = 'command-start'
		WHERE command_id = 'command-revision'`, revised.Digest, string(currentRevisionBody)); err != nil {
		t.Fatal(err)
	}
	err = st.Read(ctx, func(tx *ReadTx) error {
		return tx.gateEffectProposalArtifact(ctx, currentRevisionArtifact)
	})
	if !errors.Is(err, errRowInconsistent) {
		t.Fatalf("unauthorized current-policy revision carrier error = %v, want row inconsistency", err)
	}

	until := at.Add(time.Hour)
	err = st.Write(ctx, func(tx *WriteTx) error {
		command, err := domain.NewCommand(domain.CommandInput{
			CommandID: "command-snooze", DeviceID: "device-1", ItemID: item.ID,
			ItemVersion: item.ItemVersion, ArtifactDigests: item.ArtifactDigests,
			Action: domain.ActionSnooze, Message: formatTime(until),
		})
		if err != nil {
			return err
		}
		if err := tx.PutCommand(ctx, command); err != nil {
			return err
		}
		if err := tx.RecordProposalSnooze(ctx, instance.ID, command.CommandID, until, at); err != nil {
			return err
		}
		next := item
		next.ItemVersion++
		return tx.PutAttentionItem(ctx, next)
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		mutate string
		args   []any
	}{
		{"command action binding", `UPDATE effect_proposal_snoozes SET command_id = 'command-start' WHERE command_id = 'command-snooze'`, nil},
		{"command message binding", `UPDATE effect_proposal_snoozes SET snooze_until = ? WHERE command_id = 'command-snooze'`, []any{formatTime(until.Add(time.Hour))}},
		{"timing order", `UPDATE effect_proposal_snoozes SET created_at = snooze_until WHERE command_id = 'command-snooze'`, nil},
		{"premature release", `UPDATE effect_proposal_snoozes SET released_at = ? WHERE command_id = 'command-snooze'`, []any{formatTime(at)}},
		{"future release", `UPDATE effect_proposal_snoozes SET released_at = ? WHERE command_id = 'command-snooze'`, []any{formatTime(until.Add(time.Hour))}},
	} {
		t.Run("snooze "+tc.name, func(t *testing.T) {
			if _, err := st.db.ExecContext(ctx, tc.mutate, tc.args...); err != nil {
				t.Fatal(err)
			}
			err := st.Read(ctx, func(tx *ReadTx) error {
				if _, err := tx.ProposalSnoozed(ctx, item.ID, at.Add(time.Minute)); err != nil {
					return err
				}
				_, err := tx.ProposalSnoozeReleasePending(ctx, at.Add(time.Minute))
				return err
			})
			if !errors.Is(err, errRowInconsistent) {
				t.Fatalf("tampered snooze error = %v, want row inconsistency", err)
			}
			if _, err := st.db.ExecContext(ctx, `UPDATE effect_proposal_snoozes SET
				command_id = 'command-snooze', snooze_until = ?, created_at = ?, released_at = NULL`,
				formatTime(until), formatTime(at)); err != nil {
				t.Fatal(err)
			}
		})
	}

	t.Run("snooze item binding digest", func(t *testing.T) {
		if _, err := st.db.ExecContext(ctx, `UPDATE effect_proposal_items SET content_digest = ? WHERE item_id = ?`,
			revised.Digest, item.ID); err != nil {
			t.Fatal(err)
		}
		err := st.Read(ctx, func(tx *ReadTx) error {
			_, err := tx.ProposalSnoozed(ctx, item.ID, at.Add(time.Minute))
			return err
		})
		if !errors.Is(err, errRowInconsistent) {
			t.Fatalf("tampered snooze item binding error = %v, want row inconsistency", err)
		}
		if _, err := st.db.ExecContext(ctx, `UPDATE effect_proposal_items SET content_digest = ? WHERE item_id = ?`,
			proposal.Digest, item.ID); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("snooze item version transition", func(t *testing.T) {
		if _, err := st.db.ExecContext(ctx, `UPDATE attention_items SET body = json_set(body, '$.item_version', 1) WHERE id = ?`,
			item.ID); err != nil {
			t.Fatal(err)
		}
		err := st.Read(ctx, func(tx *ReadTx) error {
			_, err := tx.ProposalSnoozed(ctx, item.ID, at.Add(time.Minute))
			return err
		})
		if !errors.Is(err, errRowInconsistent) {
			t.Fatalf("missing snooze item transition error = %v, want row inconsistency", err)
		}
		if _, err := st.db.ExecContext(ctx, `UPDATE attention_items SET body = json_set(body, '$.item_version', 2) WHERE id = ?`,
			item.ID); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("snooze command item pr head", func(t *testing.T) {
		rollback := errors.New("rollback pr-head tamper")
		err := st.Write(ctx, func(tx *WriteTx) error {
			current, err := tx.GetAttentionItem(ctx, item.ID)
			if err != nil {
				return err
			}
			current.ItemVersion++
			current.PRHeadSHA = "forged"
			if err := tx.PutAttentionItem(ctx, current); err != nil {
				return err
			}
			if _, err := tx.ProposalSnoozed(ctx, item.ID, at.Add(time.Minute)); !errors.Is(err, errRowInconsistent) {
				t.Fatalf("tampered snooze command item error = %v, want row inconsistency", err)
			}
			return rollback
		})
		if !errors.Is(err, rollback) {
			t.Fatalf("rollback error = %v", err)
		}
	})

	err = st.Write(ctx, func(tx *WriteTx) error {
		current, err := tx.GetAttentionItem(ctx, item.ID)
		if err != nil {
			return err
		}
		command, err := domain.NewCommand(domain.CommandInput{
			CommandID: "command-delayed-snooze", DeviceID: "device-1", ItemID: item.ID,
			ItemVersion: current.ItemVersion, PRHeadSHA: current.PRHeadSHA,
			ArtifactDigests: current.ArtifactDigests, Action: domain.ActionSnooze,
			Message: formatTime(until.Add(2 * time.Hour)),
		})
		if err != nil {
			return err
		}
		if err := tx.PutCommand(ctx, command); err != nil {
			return err
		}
		next := current
		next.ItemVersion++
		if err := tx.PutAttentionItem(ctx, next); err != nil {
			return err
		}
		err = tx.RecordProposalSnooze(ctx, instance.ID, command.CommandID, until.Add(2*time.Hour), at)
		if !errors.Is(err, domain.ErrTransitionCommandMismatch) {
			t.Fatalf("delayed snooze error = %v, want ErrTransitionCommandMismatch", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestClosureApprovalRejectsCorruptedDeclineRow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTemplateStoreAt(t, filepath.Join(t.TempDir(), "store.db"), Options{})

	policy, err := domain.NewResolvedPolicy("closure-approval-policy-run", []domain.PolicyKey{{
		Key: "paths", Value: "daemon/", Provenance: domain.KeyProvenance{
			Source: domain.ProvenanceOverride, Digest: domain.Digest("sha256:" + strings.Repeat("a", 64)),
		},
	}})
	if err != nil {
		t.Fatal(err)
	}
	handle := domain.OpaqueSubjectHandle(domain.WorkUnitIDForRun(policy.RunID))
	const repo, issue = "owner/repo", 7
	const repoID = int64(123)
	proposedTarget := domain.IssueSubjectRef{Repo: repo, RepositoryID: repoID, IssueNumber: issue}
	source := domain.SpecificationSource{
		Kind: domain.SpecificationSourceIssueSubject, IssueSubject: &proposedTarget,
	}
	proposal, err := domain.NewEffectProposal(domain.EffectSourceIssueClosure, domain.SourceIssueClosureInput{
		SubjectHandle:  handle,
		Source:         domain.ClosableSource{Present: true, Provenance: domain.ClosureProvenanceVerified, Repo: repo, RepositoryID: repoID, IssueNumber: issue},
		ProposedTarget: proposedTarget,
		Origin:         domain.ClosureFlagOriginProposeSite,
		Resolves:       true,
	}, policy)
	if err != nil {
		t.Fatal(err)
	}

	at := time.Date(2026, 8, 11, 12, 0, 0, 0, time.UTC)
	merge := domain.ProspectiveMerge{
		PublicationIdentity: domain.Digest("sha256:" + strings.Repeat("b", 64)),
		CandidateHeadSHA:    "head-aaa",
		BaseRef:             "main",
		BaseSHA:             "base-000",
	}
	var instance domain.ProposalInstance
	var item domain.AttentionItem
	err = st.Write(ctx, func(tx *WriteTx) error {
		if err := tx.RegisterProject(ctx, domain.Project{ID: "proj-1", Repo: repo, RepositoryID: repoID}); err != nil {
			return err
		}
		task, err := tx.GetOrCreateTask(ctx, "proj-1", source)
		if err != nil {
			return err
		}
		if err := tx.PutRun(ctx, domain.Run{
			ID: policy.RunID, ProjectID: "proj-1", TaskID: task.ID,
			SpecDigest: "sha256:spec", PolicyDigest: policy.Digest, Stages: []domain.Stage{},
		}); err != nil {
			return err
		}
		if err := tx.PutResolvedPolicy(ctx, policy); err != nil {
			return err
		}
		declaration, err := domain.NewWorkUnitDeclaration(domain.WorkUnitDeclarationInput{
			CompletionCriterion: domain.CompletionBoundPRMerged,
			DeclaredPaths:       domain.CanonicalDeclaredPaths(policy),
		}, policy.RunID, "proj-1", at.Add(-time.Hour))
		if err != nil {
			return err
		}
		if err := tx.RecordWorkUnitDeclaration(ctx, declaration); err != nil {
			return err
		}
		instance, _, err = tx.AllocateProposalInstance(ctx,
			domain.ProposalAdmissionKey{Source: domain.ProposalSourceUpstreamEvent, UpstreamEventID: "closure-event"},
			"batch-closure", proposal, at)
		if err != nil {
			return err
		}
		artifact, err := instance.EvidenceArtifact()
		if err != nil {
			return err
		}
		if err := tx.PutArtifact(ctx, artifact); err != nil {
			return err
		}
		item, err = domain.NewAttentionItem(domain.AttentionItemInput{
			ID:        domain.ItemID(string(instance.ID) + "/effect"),
			ProjectID: "proj-1",
			Subject:   domain.Subject{Type: domain.SubjectProposalBatch, ID: domain.SubjectID(instance.ProposalBatchID)},
			Type:      domain.AttentionEffectProposal, Priority: domain.PriorityNormal,
			Reason: "Decide the proposed effect on the source issue",
			RequestedDecision: []domain.Action{
				domain.ActionApprove, domain.ActionApproveWithChanges,
				domain.ActionDecline, domain.ActionSnooze,
			},
			EvidenceSnapshot: []domain.Artifact{artifact}, ItemVersion: 1,
			InterruptionClass: domain.InterruptionPlannedGate, Status: domain.StatusOpen,
			PRHeadSHA: merge.CandidateHeadSHA,
		}, map[domain.Digest]bool{domain.EffectProposalRecipeDigest: true})
		if err != nil {
			return err
		}
		if err := tx.PutAttentionItem(ctx, item); err != nil {
			return err
		}
		if err := tx.BindProposalItem(ctx, item.ID, instance.ID, proposal.Digest, &merge); err != nil {
			return err
		}
		command, err := domain.NewCommand(domain.CommandInput{
			CommandID: "command-decline", DeviceID: "device-1", ItemID: item.ID,
			ItemVersion: item.ItemVersion, PRHeadSHA: item.PRHeadSHA,
			ArtifactDigests: item.ArtifactDigests, Action: domain.ActionDecline,
		})
		if err != nil {
			return err
		}
		if err := tx.PutCommand(ctx, command); err != nil {
			return err
		}
		return tx.RecordProposalDecision(ctx, instance.ID, command.CommandID, domain.ActionDecline, nil, at)
	})
	if err != nil {
		t.Fatal(err)
	}

	if approval := closureApproval(t, ctx, st, instance.ID); approval != nil {
		t.Fatalf("declined instance yielded an approval: %+v", approval)
	}

	if _, err := st.db.ExecContext(ctx,
		`UPDATE effect_proposal_decisions SET action = 'approve', selected_digest = ? WHERE instance_id = ?`,
		proposal.Digest, instance.ID); err != nil {
		t.Fatal(err)
	}
	err = st.Read(ctx, func(tx *ReadTx) error {
		_, err := tx.ClosureApprovalForInstance(ctx, instance.ID)
		return err
	})
	if !errors.Is(err, errRowInconsistent) {
		t.Fatalf("corrupted decline-to-approve row error = %v, want row inconsistency", err)
	}
}

func closureApproval(t *testing.T, ctx context.Context, st *Store, instanceID domain.ProposalInstanceID) *domain.ClosureApproval {
	t.Helper()
	var approval *domain.ClosureApproval
	if err := st.Read(ctx, func(tx *ReadTx) error {
		var err error
		approval, err = tx.ClosureApprovalForInstance(ctx, instanceID)
		return err
	}); err != nil {
		t.Fatalf("ClosureApprovalForInstance: %v", err)
	}
	return approval
}

func TestDecidedEffectItemForInstance(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTemplateStoreAt(t, filepath.Join(t.TempDir(), "store.db"), Options{})
	source := domain.SpecificationSource{
		Kind:         domain.SpecificationSourceIssueSubject,
		IssueSubject: &domain.IssueSubjectRef{Repo: "owner/repo", RepositoryID: 123, IssueNumber: 42},
	}
	policy, handle := closureScaffold(t, ctx, st, "project-a", &source)
	proposal, err := domain.NewEffectProposal(domain.EffectSourceIssueClosure, domain.SourceIssueClosureInput{
		SubjectHandle: handle,
		Source: domain.ClosableSource{
			Present: true, Provenance: domain.ClosureProvenanceVerified, Repo: "owner/repo", RepositoryID: 123, IssueNumber: 42,
		},
		Origin: domain.ClosureFlagOriginProposeSite, Resolves: true,
	}, policy)
	if err != nil {
		t.Fatal(err)
	}
	merge := domain.ProspectiveMerge{
		PublicationIdentity: domain.Digest("sha256:" + strings.Repeat("9", 64)),
		CandidateHeadSHA:    strings.Repeat("1", 40), BaseRef: "main", BaseSHA: strings.Repeat("b", 40),
	}
	decidedInstance := allocateClosure(t, ctx, st, proposal, "event-1")
	decidedCard := openClosureCard(t, ctx, st, "project-a", decidedInstance, merge)
	otherCard := openClosureCard(t, ctx, st, "project-a", allocateClosure(t, ctx, st, proposal, "event-2"), merge)

	decided := func() (domain.AttentionItem, bool, error) {
		t.Helper()
		var item domain.AttentionItem
		var found bool
		err := st.Read(ctx, func(tx *ReadTx) error {
			var err error
			item, found, err = tx.DecidedEffectItemForInstance(ctx, decidedInstance.ID)
			return err
		})
		return item, found, err
	}
	if _, found, err := decided(); err != nil || found {
		t.Fatalf("before a decision: found %v err %v, want not found", found, err)
	}

	at := time.Date(2026, 8, 11, 12, 0, 0, 0, time.UTC)
	putCommand := func(tx *WriteTx, id string, item domain.AttentionItem) error {
		command, err := domain.NewCommand(domain.CommandInput{
			CommandID: id, DeviceID: "device-1", ItemID: item.ID,
			ItemVersion: item.ItemVersion, PRHeadSHA: item.PRHeadSHA,
			ArtifactDigests: item.ArtifactDigests, Action: domain.ActionDecline,
		})
		if err != nil {
			return err
		}
		return tx.PutCommand(ctx, command)
	}
	if err := st.Write(ctx, func(tx *WriteTx) error {
		if err := putCommand(tx, "command-decline", decidedCard); err != nil {
			return err
		}
		if err := putCommand(tx, "command-other", otherCard); err != nil {
			return err
		}
		return tx.RecordProposalDecision(ctx, decidedInstance.ID, "command-decline", domain.ActionDecline, nil, at)
	}); err != nil {
		t.Fatal(err)
	}
	item, found, err := decided()
	if err != nil || !found || item.ID != decidedCard.ID {
		t.Fatalf("after a decision: item %q found %v err %v, want %q", item.ID, found, err, decidedCard.ID)
	}

	if _, err := st.db.ExecContext(ctx,
		`UPDATE effect_proposal_decisions SET command_id = 'command-other' WHERE instance_id = ?`,
		decidedInstance.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := decided(); !errors.Is(err, errRowInconsistent) {
		t.Fatalf("decision naming another instance's item: err %v, want row inconsistency", err)
	}
}

func TestProposalCardReads(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTemplateStoreAt(t, filepath.Join(t.TempDir(), "store.db"), Options{})
	closureFor := func(projectID domain.ProjectID) (domain.OpaqueSubjectHandle, domain.EffectProposal) {
		source := domain.SpecificationSource{
			Kind:         domain.SpecificationSourceIssueSubject,
			IssueSubject: &domain.IssueSubjectRef{Repo: "owner/repo", RepositoryID: 123, IssueNumber: 42},
		}
		policy, handle := closureScaffold(t, ctx, st, projectID, &source)
		proposal, err := domain.NewEffectProposal(domain.EffectSourceIssueClosure, domain.SourceIssueClosureInput{
			SubjectHandle: handle,
			Source: domain.ClosableSource{
				Present: true, Provenance: domain.ClosureProvenanceVerified, Repo: "owner/repo", RepositoryID: 123, IssueNumber: 42,
			},
			Origin: domain.ClosureFlagOriginProposeSite, Resolves: true,
		}, policy)
		if err != nil {
			t.Fatal(err)
		}
		return handle, proposal
	}
	merge := domain.ProspectiveMerge{
		PublicationIdentity: domain.Digest("sha256:" + strings.Repeat("9", 64)),
		CandidateHeadSHA:    strings.Repeat("1", 40), BaseRef: "main", BaseSHA: strings.Repeat("b", 40),
	}
	handle, proposal := closureFor("project-a")
	decidedInstance := allocateClosure(t, ctx, st, proposal, "event-1")
	decidedCard := openClosureCard(t, ctx, st, "project-a", decidedInstance, merge)
	openCard := openClosureCard(t, ctx, st, "project-a", allocateClosure(t, ctx, st, proposal, "event-2"), merge)
	_, otherProposal := closureFor("project-b")
	openClosureCard(t, ctx, st, "project-b", allocateClosure(t, ctx, st, otherProposal, "event-3"), merge)

	read := func(f func(tx *ReadTx) error) error {
		t.Helper()
		return st.Read(ctx, f)
	}
	var ids, taskIDs []domain.ItemID
	if err := read(func(tx *ReadTx) error {
		var err error
		if ids, err = tx.ProposalItemIDsForSubject(ctx, handle, domain.EffectSourceIssueClosure); err != nil {
			return err
		}
		taskIDs, err = tx.ProposalItemIDsForSubject(ctx, handle, domain.EffectTaskProposal)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	want := []domain.ItemID{decidedCard.ID, openCard.ID}
	slices.Sort(want)
	if !slices.Equal(ids, want) || taskIDs == nil || len(taskIDs) != 0 {
		t.Fatalf("closure ids = %v, want %v; task-proposal ids = %#v, want empty", ids, want, taskIDs)
	}

	decision := func() (*ProposalDecision, error) {
		t.Helper()
		var decision *ProposalDecision
		err := read(func(tx *ReadTx) error {
			var err error
			decision, err = tx.ProposalDecisionForInstance(ctx, decidedInstance.ID)
			return err
		})
		return decision, err
	}
	if got, err := decision(); err != nil || got != nil {
		t.Fatalf("before a decision: %+v, %v", got, err)
	}
	at := time.Date(2026, 8, 11, 12, 30, 0, 0, time.UTC)
	putCommand := func(tx *WriteTx, id string, item domain.AttentionItem, action domain.Action) error {
		command, err := domain.NewCommand(domain.CommandInput{
			CommandID: id, DeviceID: "device-1", ItemID: item.ID, ItemVersion: item.ItemVersion,
			PRHeadSHA: item.PRHeadSHA, ArtifactDigests: item.ArtifactDigests, Action: action,
		})
		if err != nil {
			return err
		}
		return tx.PutCommand(ctx, command)
	}
	if err := st.Write(ctx, func(tx *WriteTx) error {
		if err := putCommand(tx, "command-decline", decidedCard, domain.ActionDecline); err != nil {
			return err
		}
		if err := putCommand(tx, "command-approve", decidedCard, domain.ActionApprove); err != nil {
			return err
		}
		if err := putCommand(tx, "command-other", openCard, domain.ActionDecline); err != nil {
			return err
		}
		return tx.RecordProposalDecision(ctx, decidedInstance.ID, "command-decline", domain.ActionDecline, nil, at)
	}); err != nil {
		t.Fatal(err)
	}
	got, err := decision()
	if err != nil || got == nil || got.CommandID != "command-decline" || got.Action != domain.ActionDecline ||
		got.SelectedDigest != nil || !got.DecidedAt.Equal(at) {
		t.Fatalf("decision = %+v, %v", got, err)
	}

	const restore = `UPDATE effect_proposal_decisions SET command_id = 'command-decline', action = 'decline',
		selected_digest = NULL WHERE instance_id = ?`
	for _, tc := range []struct{ name, corrupt string }{
		{
			"another instance's command",
			`UPDATE effect_proposal_decisions SET command_id = 'command-other' WHERE instance_id = ?`,
		},
		{
			"an action the command did not send",
			`UPDATE effect_proposal_decisions SET action = 'approve', selected_digest = 'sha256:x' WHERE instance_id = ?`,
		},
		{
			"an approval of a digest the card does not bind",
			`UPDATE effect_proposal_decisions SET command_id = 'command-approve', action = 'approve',
				selected_digest = 'sha256:x' WHERE instance_id = ?`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			exec := func(statement string) {
				t.Helper()
				if _, err := st.db.ExecContext(ctx, statement, decidedInstance.ID); err != nil {
					t.Fatal(err)
				}
			}
			exec(tc.corrupt)
			defer exec(restore)
			if _, err := decision(); !errors.Is(err, errRowInconsistent) {
				t.Fatalf("err = %v, want row inconsistency", err)
			}
		})
	}
}

func TestProposalTaskRefusesAnEffectCard(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fx := newAdoptionFixture(t)
	instance, _, err := fx.admit(t, fx.params())
	if err != nil {
		t.Fatal(err)
	}
	fx.decide(t, instance, domain.ActionApprove)
	if err := fx.s.Read(ctx, func(tx *ReadTx) error {
		_, err := tx.ProposalTask(ctx, domain.ItemID(string(instance.ID)+"/effect"))
		if !errors.Is(err, domain.ErrParentKeyMismatch) {
			t.Fatalf("adoption card: error = %v, want ErrParentKeyMismatch", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestDecisionActionBelongsToItsEffectKind(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		action  domain.Action
		kind    domain.EffectKind
		refused bool
	}{
		{domain.ActionStart, domain.EffectTaskProposal, false},
		{domain.ActionStartWithChanges, domain.EffectSourceIssueClosure, true},
		{domain.ActionApprove, domain.EffectSourceIssueClosure, false},
		{domain.ActionApprove, domain.EffectFollowUpFiling, false},
		{domain.ActionApprove, domain.EffectImagePolicyAdoption, false},
		{domain.ActionApprove, domain.EffectIssueComment, false},
		{domain.ActionApprove, domain.EffectTaskProposal, true},
		{domain.ActionApproveWithChanges, domain.EffectSourceIssueClosure, false},
		{domain.ActionApproveWithChanges, domain.EffectFollowUpFiling, true},
		{domain.ActionDecline, domain.EffectImagePolicyAdoption, false},
		{domain.ActionSnooze, domain.EffectTaskProposal, true},
	} {
		err := gateDecisionActionKind(tc.action, tc.kind)
		if tc.refused != errors.Is(err, domain.ErrTransitionCommandMismatch) || !tc.refused && err != nil {
			t.Errorf("%s on %s = %v, refused want %v", tc.action, tc.kind, err, tc.refused)
		}
	}
}

func TestDecisionSelectionBindsWhatTheActionDecides(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTemplateStoreAt(t, filepath.Join(t.TempDir(), "store.db"), Options{})
	bound := domain.Digest("sha256:" + strings.Repeat("a", 64))
	other := domain.Digest("sha256:" + strings.Repeat("b", 64))
	for _, tc := range []struct {
		name     string
		action   domain.Action
		selected *domain.Digest
		refused  bool
	}{
		{"approve binds the rendered digest", domain.ActionApprove, &bound, false},
		{"start of another digest", domain.ActionStart, &other, true},
		{"approve with nothing selected", domain.ActionApprove, nil, true},
		{"decline binds nothing", domain.ActionDecline, nil, false},
		{"decline with a selection", domain.ActionDecline, &bound, true},
		{"revision with nothing selected", domain.ActionStartWithChanges, nil, true},
		{"revision no command authored", domain.ActionApproveWithChanges, &other, true},
		{"snooze is no decision", domain.ActionSnooze, nil, true},
	} {
		err := st.Read(ctx, func(tx *ReadTx) error {
			return tx.checkDecisionSelection(ctx, "instance-1", "command-1", tc.action, tc.selected, bound)
		})
		if tc.refused != errors.Is(err, domain.ErrTransitionCommandMismatch) || !tc.refused && err != nil {
			t.Errorf("%s = %v, refused want %v", tc.name, err, tc.refused)
		}
	}
}

func TestOnlyTaskAndClosureProposalsHaveRevisions(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTemplateStoreAt(t, filepath.Join(t.TempDir(), "store.db"), Options{})
	for _, kind := range []domain.EffectKind{
		domain.EffectFollowUpFiling, domain.EffectIssueComment, domain.EffectImagePolicyAdoption,
	} {
		err := st.Read(ctx, func(tx *ReadTx) error {
			_, err := tx.expectedRevision(ctx, domain.EffectProposal{Kind: kind},
				domain.WorkUnitDeclaration{}, domain.ResolvedPolicy{}, `{}`)
			return err
		})
		if !errors.Is(err, domain.ErrTransitionCommandMismatch) {
			t.Errorf("revision of a %s = %v, want ErrTransitionCommandMismatch", kind, err)
		}
	}
}

func TestRevisionDeltaMustBeCanonicalJSON(t *testing.T) {
	t.Parallel()
	type delta struct {
		Resolves bool `json:"resolves"`
	}
	var into delta
	if err := decodeCanonicalRevision(`{"resolves":true}`, &into); err != nil || !into.Resolves {
		t.Fatalf("canonical delta = %v, %+v", err, into)
	}
	for _, message := range []string{
		`{ "resolves": true }`,
		`{"resolves":true,"resolves":true}`,
		`{"resolves":true,"target":7}`,
		`{"resolves":"true"}`,
	} {
		if err := decodeCanonicalRevision(message, &delta{}); !errors.Is(err, errRowInconsistent) {
			t.Errorf("delta %s = %v, want row inconsistency", message, err)
		}
	}
}

func TestProspectiveMergeColumnsAreAllOrNothing(t *testing.T) {
	t.Parallel()
	set := func(v string) sql.NullString { return sql.NullString{String: v, Valid: true} }
	identity := set("sha256:" + strings.Repeat("9", 64))
	head, ref, base := set(strings.Repeat("a", 40)), set("main"), set(strings.Repeat("b", 40))
	if merge, err := scanProspectiveMerge(sql.NullString{}, sql.NullString{}, sql.NullString{}, sql.NullString{}); merge != nil || err != nil {
		t.Fatalf("no merge columns = %+v, %v, want none", merge, err)
	}
	merge, err := scanProspectiveMerge(identity, head, ref, base)
	if err != nil || merge == nil || merge.BaseRef != "main" || merge.CandidateHeadSHA != head.String {
		t.Fatalf("full merge columns = %+v, %v", merge, err)
	}
	for name, columns := range map[string][4]sql.NullString{
		"partial row":  {identity, head, {}, {}},
		"blank column": {identity, head, set(""), base},
	} {
		if merge, err := scanProspectiveMerge(columns[0], columns[1], columns[2], columns[3]); !errors.Is(err, errRowInconsistent) {
			t.Errorf("%s = %+v, %v, want row inconsistency", name, merge, err)
		}
	}
}

type taskCardFixture struct {
	st       *Store
	policy   domain.ResolvedPolicy
	handle   domain.OpaqueSubjectHandle
	proposal domain.EffectProposal
	instance domain.ProposalInstance
	item     domain.AttentionItem
	at       time.Time
}

func seedTaskCard(t *testing.T) taskCardFixture {
	t.Helper()
	ctx := context.Background()
	f := taskCardFixture{
		st: openTemplateStoreAt(t, filepath.Join(t.TempDir(), "store.db"), Options{}),
		at: time.Date(2026, 8, 11, 12, 0, 0, 0, time.UTC),
	}
	var err error
	f.policy, err = domain.NewResolvedPolicy("task-card-run", []domain.PolicyKey{{
		Key: "paths", Value: "daemon/", Provenance: domain.KeyProvenance{
			Source: domain.ProvenanceOverride, Digest: domain.Digest("sha256:" + strings.Repeat("a", 64)),
		},
	}})
	if err != nil {
		t.Fatal(err)
	}
	f.handle = domain.OpaqueSubjectHandle(domain.WorkUnitIDForRun(f.policy.RunID))
	f.proposal = f.taskProposal(t, 1)
	if err := f.st.Write(ctx, func(tx *WriteTx) error {
		if err := tx.PutRun(ctx, domain.Run{
			ID: f.policy.RunID, ProjectID: "project-1", SpecDigest: "sha256:spec", PolicyDigest: f.policy.Digest,
		}); err != nil {
			return err
		}
		if err := tx.PutResolvedPolicy(ctx, f.policy); err != nil {
			return err
		}
		declaration, err := domain.NewWorkUnitDeclaration(domain.WorkUnitDeclarationInput{
			CompletionCriterion: domain.CompletionBoundPRMerged,
			DeclaredPaths:       domain.CanonicalDeclaredPaths(f.policy),
		}, f.policy.RunID, "project-1", f.at.Add(-time.Hour))
		if err != nil {
			return err
		}
		if err := tx.RecordWorkUnitDeclaration(ctx, declaration); err != nil {
			return err
		}
		f.instance, _, err = tx.AllocateProposalInstance(ctx,
			domain.ProposalAdmissionKey{Source: domain.ProposalSourceUpstreamEvent, UpstreamEventID: "event-1"},
			"batch-1", f.proposal, f.at)
		if err != nil {
			return err
		}
		artifact, err := f.instance.EvidenceArtifact()
		if err != nil {
			return err
		}
		if err := tx.PutArtifact(ctx, artifact); err != nil {
			return err
		}
		f.item, err = domain.NewAttentionItem(domain.AttentionItemInput{
			ID: domain.ItemID(f.instance.ID), ProjectID: "project-1",
			Subject: domain.Subject{Type: domain.SubjectProposalBatch, ID: "batch-1"},
			Type:    domain.AttentionTaskProposal, Priority: domain.PriorityNormal,
			Reason: "start the accepted work", RequestedDecision: []domain.Action{
				domain.ActionStart, domain.ActionStartWithChanges, domain.ActionDecline, domain.ActionSnooze,
			},
			EvidenceSnapshot: []domain.Artifact{artifact}, ItemVersion: 1,
			InterruptionClass: domain.InterruptionPlannedGate, Status: domain.StatusOpen,
		}, map[domain.Digest]bool{domain.EffectProposalRecipeDigest: true})
		if err != nil {
			return err
		}
		if err := tx.PutAttentionItem(ctx, f.item); err != nil {
			return err
		}
		return tx.BindProposalItem(ctx, f.item.ID, f.instance.ID, f.proposal.Digest, nil)
	}); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f taskCardFixture) taskProposal(t *testing.T, declaredPaths int) domain.EffectProposal {
	t.Helper()
	proposal, err := domain.NewEffectProposal(domain.EffectTaskProposal, domain.TaskProposalParameters{
		SubjectHandle: f.handle, Intent: domain.TaskProposalIntentImplement,
		ExpectedCostUnits: 10 * declaredPaths, Scope: domain.TaskProposalScope{ComponentCount: 1, DeclaredPathCount: declaredPaths},
	}, f.policy)
	if err != nil {
		t.Fatal(err)
	}
	return proposal
}

func TestBindProposalItemKeepsItsFirstAnchor(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := seedTaskCard(t)
	merge := domain.ProspectiveMerge{
		PublicationIdentity: domain.Digest("sha256:" + strings.Repeat("9", 64)),
		CandidateHeadSHA:    strings.Repeat("a", 40), BaseRef: "main", BaseSHA: strings.Repeat("b", 40),
	}
	err := f.st.Write(ctx, func(tx *WriteTx) error {
		if err := tx.BindProposalItem(ctx, f.item.ID, f.instance.ID, f.proposal.Digest, nil); err != nil {
			t.Errorf("repeat bind = %v, want a no-op", err)
		}
		if err := tx.BindProposalItem(ctx, f.item.ID, f.instance.ID, f.proposal.Digest, &merge); !errors.Is(err, errRowInconsistent) {
			t.Errorf("task card bound with a merge = %v, want row inconsistency", err)
		}
		if err := tx.BindProposalItem(ctx, f.item.ID, "instance-other", f.proposal.Digest, nil); !errors.Is(err, ErrImmutableConflict) {
			t.Errorf("rebind to another instance = %v, want ErrImmutableConflict", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestProposalRevisionIsGatedAsAnAdmission(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := seedTaskCard(t)
	outOfScope := f.taskProposal(t, 2)
	err := f.st.Write(ctx, func(tx *WriteTx) error {
		command, err := domain.NewCommand(domain.CommandInput{
			CommandID: "command-revision", DeviceID: "device-1", ItemID: f.item.ID,
			ItemVersion: f.item.ItemVersion, ArtifactDigests: f.item.ArtifactDigests,
			Action: domain.ActionStartWithChanges,
			Message: `{"intent":"implement_subject","expected_cost_units":20,` +
				`"scope":{"component_count":1,"declared_path_count":2,"touches_control_plane":false}}`,
		})
		if err != nil {
			return err
		}
		if err := tx.PutCommand(ctx, command); err != nil {
			return err
		}
		return tx.PutProposalRevision(ctx, f.instance, f.proposal, outOfScope, command.CommandID, f.at)
	})
	if !errors.Is(err, domain.ErrEffectProposalInconsistent) {
		t.Fatalf("revision outside the declared scope = %v, want ErrEffectProposalInconsistent", err)
	}
}

func TestListProposalBatchReGatesEveryRow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := seedTaskCard(t)
	historical, err := domain.NewResolvedPolicy("historical-policy-run", f.policy.Keys)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.st.Write(ctx, func(tx *WriteTx) error {
		if err := tx.PutRun(ctx, domain.Run{
			ID: historical.RunID, ProjectID: "project-1",
			SpecDigest: "sha256:historical-spec", PolicyDigest: historical.Digest,
		}); err != nil {
			return err
		}
		return tx.PutResolvedPolicy(ctx, historical)
	}); err != nil {
		t.Fatal(err)
	}
	stale := f.instance
	if stale.Proposal, err = domain.NewEffectProposal(domain.EffectTaskProposal, *f.proposal.TaskProposal, historical); err != nil {
		t.Fatal(err)
	}
	body, err := marshalProposalInstance(stale)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.st.db.ExecContext(ctx, `UPDATE effect_proposal_instances SET
		content_digest = ?, resolved_policy_run_id = ?, resolved_policy_digest = ?, body = ?
		WHERE instance_id = ?`, stale.Proposal.Digest, stale.Proposal.ResolvedPolicyRunID,
		stale.Proposal.ResolvedPolicyDigest, string(body), f.instance.ID); err != nil {
		t.Fatal(err)
	}
	err = f.st.Read(ctx, func(tx *ReadTx) error {
		_, err := tx.ListProposalBatch(ctx, "batch-1")
		return err
	})
	if !errors.Is(err, domain.ErrProposalPolicyMismatch) {
		t.Fatalf("batch holding a proposal of another policy = %v, want ErrProposalPolicyMismatch", err)
	}
}

func TestOpenEffectItemForInstanceRefusesTwoOpenCards(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := seedTaskCard(t)
	openCard := func(id domain.ItemID) {
		t.Helper()
		item := f.item
		item.ID, item.Type = id, domain.AttentionEffectProposal
		item.RequestedDecision = []domain.Action{domain.ActionApprove, domain.ActionDecline, domain.ActionSnooze}
		if err := f.st.Write(ctx, func(tx *WriteTx) error { return tx.PutAttentionItem(ctx, item) }); err != nil {
			t.Fatal(err)
		}
		if _, err := f.st.db.ExecContext(ctx, `INSERT INTO effect_proposal_items (item_id, instance_id, content_digest)
			VALUES (?, ?, ?)`, id, f.instance.ID, "sha256:"+strings.Repeat(string(id[len(id)-1]), 64)); err != nil {
			t.Fatal(err)
		}
	}
	open := func() (domain.AttentionItem, bool, error) {
		var item domain.AttentionItem
		var found bool
		err := f.st.Read(ctx, func(tx *ReadTx) error {
			var err error
			item, _, found, err = tx.OpenEffectItemForInstance(ctx, f.instance.ID)
			return err
		})
		return item, found, err
	}
	openCard("effect-card-1")
	if item, found, err := open(); err != nil || !found || item.ID != "effect-card-1" {
		t.Fatalf("one open card = %q, %v, %v", item.ID, found, err)
	}
	openCard("effect-card-2")
	if _, _, err := open(); !errors.Is(err, errRowInconsistent) {
		t.Fatalf("two open cards = %v, want row inconsistency", err)
	}
}

func TestClosureApprovalRefusesATamperedSelectedDigest(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := seedClosurePolicyFixture(t, ctx, domain.ClosureFlagOriginProposeSite, true)
	f.seedDeclineCommand(t, ctx)
	itemID := domain.ItemID(string(f.instance.ID) + "/effect")
	if err := f.st.Write(ctx, func(tx *WriteTx) error {
		item, err := tx.GetAttentionItem(ctx, itemID)
		if err != nil {
			return err
		}
		command, err := domain.NewCommand(domain.CommandInput{
			CommandID: "command-approve", DeviceID: "device-1", ItemID: item.ID,
			ItemVersion: item.ItemVersion, PRHeadSHA: item.PRHeadSHA,
			ArtifactDigests: item.ArtifactDigests, Action: domain.ActionApprove,
		})
		if err != nil {
			return err
		}
		if err := tx.PutCommand(ctx, command); err != nil {
			return err
		}
		return tx.RecordProposalDecision(ctx, f.instance.ID, command.CommandID, domain.ActionApprove, &f.proposal.Digest, f.at)
	}); err != nil {
		t.Fatal(err)
	}
	if approval, err := f.reconstruct(t, ctx); err != nil || approval == nil || approval.ProposalDigest != f.proposal.Digest {
		t.Fatalf("approval = %+v, %v", approval, err)
	}
	if _, err := f.st.db.ExecContext(ctx, `UPDATE effect_proposal_decisions SET selected_digest = ? WHERE instance_id = ?`,
		"sha256:"+strings.Repeat("c", 64), f.instance.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.reconstruct(t, ctx); !errors.Is(err, errRowInconsistent) {
		t.Fatalf("approval of a digest the item never rendered = %v, want row inconsistency", err)
	}
}

func TestProposalRevisionNeedsItsCommandPersistedFirst(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := seedTaskCard(t)
	revised, err := domain.NewEffectProposal(domain.EffectTaskProposal, domain.TaskProposalParameters{
		SubjectHandle: f.handle, Intent: domain.TaskProposalIntentImplement,
		ExpectedCostUnits: 20, Scope: domain.TaskProposalScope{ComponentCount: 1, DeclaredPathCount: 1},
	}, f.policy)
	if err != nil {
		t.Fatal(err)
	}
	err = f.st.Write(ctx, func(tx *WriteTx) error {
		return tx.PutProposalRevision(ctx, f.instance, f.proposal, revised, "command-revision", f.at)
	})
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("revision before its command = %v, want ErrNotFound", err)
	}
	err = f.st.Write(ctx, func(tx *WriteTx) error {
		command, err := domain.NewCommand(domain.CommandInput{
			CommandID: "command-revision", DeviceID: "device-1", ItemID: f.item.ID,
			ItemVersion: f.item.ItemVersion, ArtifactDigests: f.item.ArtifactDigests,
			Action: domain.ActionStartWithChanges,
			Message: `{"intent":"implement_subject","expected_cost_units":20,` +
				`"scope":{"component_count":1,"declared_path_count":1,"touches_control_plane":false}}`,
		})
		if err != nil {
			return err
		}
		if err := tx.PutCommand(ctx, command); err != nil {
			return err
		}
		return tx.PutProposalRevision(ctx, f.instance, f.proposal, revised, command.CommandID, f.at)
	})
	if err != nil {
		t.Fatalf("revision after its command = %v", err)
	}
}

func TestProposalSnoozeUntilIsNilForANeverSnoozedItem(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := seedTaskCard(t)
	snoozeUntil := func() *time.Time {
		t.Helper()
		var until *time.Time
		if err := f.st.Read(ctx, func(tx *ReadTx) error {
			var err error
			until, err = tx.ProposalSnoozeUntil(ctx, f.item.ID)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return until
	}
	if until := snoozeUntil(); until != nil {
		t.Fatalf("never-snoozed item until = %v, want nil", until)
	}
	until := f.at.Add(time.Hour)
	if err := f.st.Write(ctx, func(tx *WriteTx) error {
		command, err := domain.NewCommand(domain.CommandInput{
			CommandID: "command-snooze", DeviceID: "device-1", ItemID: f.item.ID,
			ItemVersion: f.item.ItemVersion, ArtifactDigests: f.item.ArtifactDigests,
			Action: domain.ActionSnooze, Message: formatTime(until),
		})
		if err != nil {
			return err
		}
		if err := tx.PutCommand(ctx, command); err != nil {
			return err
		}
		if err := tx.RecordProposalSnooze(ctx, f.instance.ID, command.CommandID, until, f.at); err != nil {
			return err
		}
		next := f.item
		next.ItemVersion++
		return tx.PutAttentionItem(ctx, next)
	}); err != nil {
		t.Fatal(err)
	}
	if got := snoozeUntil(); got == nil || !got.Equal(until) {
		t.Fatalf("snoozed item until = %v, want %v", got, until)
	}
}

func TestOnlyAClosureCardBindsAProspectiveMerge(t *testing.T) {
	t.Parallel()
	head := strings.Repeat("a", 40)
	merge := &domain.ProspectiveMerge{
		PublicationIdentity: domain.Digest("sha256:" + strings.Repeat("9", 64)),
		CandidateHeadSHA:    head, BaseRef: "main", BaseSHA: strings.Repeat("b", 40),
	}
	item := domain.AttentionItem{PRHeadSHA: head}
	for _, tc := range []struct {
		kind    domain.EffectKind
		merge   *domain.ProspectiveMerge
		refused bool
	}{
		{domain.EffectTaskProposal, nil, true},
		{domain.EffectSourceIssueClosure, merge, false},
		{domain.EffectSourceIssueClosure, nil, true},
		{domain.EffectFollowUpFiling, nil, false},
		{domain.EffectFollowUpFiling, merge, true},
		{domain.EffectIssueComment, nil, false},
		{domain.EffectIssueComment, merge, true},
		{domain.EffectImagePolicyAdoption, nil, false},
		{domain.EffectImagePolicyAdoption, merge, true},
	} {
		err := gateEffectProposalItemMerge(tc.kind, item, tc.merge)
		if tc.refused != errors.Is(err, errRowInconsistent) || !tc.refused && err != nil {
			t.Errorf("%s with merge %v = %v, refused want %v", tc.kind, tc.merge != nil, err, tc.refused)
		}
	}
}

func TestClosureApprovalIsNilWithNeitherRecorder(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := seedClosurePolicyFixture(t, ctx, domain.ClosureFlagOriginProposeSite, true)
	if approval, err := f.reconstruct(t, ctx); err != nil || approval != nil {
		t.Fatalf("undecided closure approval = %+v, %v, want none", approval, err)
	}
}

func TestRecommendedClosureKeepsTheClientsIssueAndRefusesAnotherRepository(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTemplateStoreAt(t, filepath.Join(t.TempDir(), "store.db"), Options{})
	policy, handle := closureScaffold(t, ctx, st, "project-recommended", nil)
	recommended, err := domain.NewEffectProposal(domain.EffectSourceIssueClosure, domain.SourceIssueClosureInput{
		SubjectHandle: handle,
		Source: domain.ClosableSource{
			Present: true, Provenance: domain.ClosureProvenanceRecommended, Repo: "owner/repo", RepositoryID: 123,
		},
		ProposedTarget: domain.IssueSubjectRef{Repo: "owner/repo", RepositoryID: 123, IssueNumber: 9},
		Origin:         domain.ClosureFlagOriginProposeSite, Resolves: true,
	}, policy)
	if err != nil {
		t.Fatal(err)
	}
	instance := allocateClosure(t, ctx, st, recommended, "event-recommended")
	read := func() (domain.ProposalInstance, error) {
		var got domain.ProposalInstance
		err := st.Read(ctx, func(tx *ReadTx) error {
			var err error
			got, err = tx.GetProposalInstance(ctx, instance.ID)
			return err
		})
		return got, err
	}
	got, err := read()
	if err != nil {
		t.Fatal(err)
	}
	if target := got.Proposal.ClosureProposal.Target; target.IssueNumber != 9 || target.RepositoryID != 123 {
		t.Fatalf("recommended target = %+v, want the client's issue 9 in repository 123", target)
	}

	elsewhere := recommended
	params := *recommended.ClosureProposal
	params.Target = domain.IssueSubjectRef{Repo: "owner/other", RepositoryID: 456, IssueNumber: 9}
	elsewhere.ClosureProposal = &params
	if elsewhere.Digest, err = elsewhere.ComputeDigest(); err != nil {
		t.Fatal(err)
	}
	tampered := instance
	tampered.Proposal = elsewhere
	body, err := marshalProposalInstance(tampered)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.ExecContext(ctx, `UPDATE effect_proposal_instances SET content_digest = ?, body = ?
		WHERE instance_id = ?`, elsewhere.Digest, string(body), instance.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := read(); !errors.Is(err, domain.ErrClosureTargetMismatch) {
		t.Fatalf("recommended target in another repository = %v, want ErrClosureTargetMismatch", err)
	}
}

func TestProposalSnoozeReleasesOnceAtExpiry(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := seedTaskCard(t)
	until := f.at.Add(time.Hour)
	if err := f.st.Write(ctx, func(tx *WriteTx) error {
		command, err := domain.NewCommand(domain.CommandInput{
			CommandID: "command-snooze", DeviceID: "device-1", ItemID: f.item.ID,
			ItemVersion: f.item.ItemVersion, ArtifactDigests: f.item.ArtifactDigests,
			Action: domain.ActionSnooze, Message: formatTime(until),
		})
		if err != nil {
			return err
		}
		if err := tx.PutCommand(ctx, command); err != nil {
			return err
		}
		if err := tx.RecordProposalSnooze(ctx, f.instance.ID, command.CommandID, until, f.at); err != nil {
			return err
		}
		next := f.item
		next.ItemVersion++
		return tx.PutAttentionItem(ctx, next)
	}); err != nil {
		t.Fatal(err)
	}
	pending := func(now time.Time) bool {
		t.Helper()
		var got bool
		if err := f.st.Read(ctx, func(tx *ReadTx) error {
			var err error
			got, err = tx.ProposalSnoozeReleasePending(ctx, now)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return got
	}
	release := func(now time.Time) bool {
		t.Helper()
		var released bool
		if err := f.st.Write(ctx, func(tx *WriteTx) error {
			var err error
			released, err = tx.ReleaseExpiredProposalSnoozes(ctx, now)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return released
	}
	version := func() int {
		t.Helper()
		var item domain.AttentionItem
		if err := f.st.Read(ctx, func(tx *ReadTx) error {
			var err error
			item, err = tx.GetAttentionItem(ctx, f.item.ID)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return item.ItemVersion
	}

	if pending(until.Add(-time.Minute)) {
		t.Fatal("release pending before the snooze expired")
	}
	if !pending(until) {
		t.Fatal("release not pending at the snooze's expiry")
	}
	snoozedVersion := version()
	if !release(until) {
		t.Fatal("expired snooze not released")
	}
	if got := version(); got != snoozedVersion+1 {
		t.Fatalf("item version after release = %d, want %d", got, snoozedVersion+1)
	}
	if pending(until.Add(time.Minute)) {
		t.Fatal("release still pending after the version transition")
	}
	if release(until.Add(time.Minute)) {
		t.Fatal("a released snooze released again")
	}
	if got := version(); got != snoozedVersion+1 {
		t.Fatalf("item version after a repeat pass = %d, want %d", got, snoozedVersion+1)
	}
	t.Run("released snooze reads as not snoozed before its release time", func(t *testing.T) {
		var snoozed bool
		err := f.st.Read(ctx, func(tx *ReadTx) error {
			var err error
			snoozed, err = tx.ProposalSnoozed(ctx, f.item.ID, until.Add(-time.Minute))
			return err
		})
		if err != nil {
			t.Fatalf("snoozed read before the recorded release = %v, want nil", err)
		}
		if snoozed {
			t.Fatal("snoozed read before the recorded release = true, want false")
		}
	})

	if _, err := f.st.db.ExecContext(ctx, `UPDATE effect_proposal_snoozes SET snooze_until = ? WHERE command_id = 'command-snooze'`,
		formatTime(until.Add(time.Hour))); err != nil {
		t.Fatal(err)
	}
	if pending(until.Add(2 * time.Minute)) {
		t.Fatal("release pending for an instance whose latest snooze is released")
	}
	err := f.st.Read(ctx, func(tx *ReadTx) error {
		_, err := tx.ProposalSnoozed(ctx, f.item.ID, until.Add(2*time.Minute))
		return err
	})
	if !errors.Is(err, errRowInconsistent) {
		t.Fatalf("snoozed read over a tampered released snooze = %v, want row inconsistency", err)
	}
}

func TestRevisionAuthoredByAnotherActionIsRefusedOnRead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTemplateStoreAt(t, filepath.Join(t.TempDir(), "store.db"), Options{})
	policy, err := domain.NewResolvedPolicy("proposal-policy-run", []domain.PolicyKey{{
		Key: "paths", Value: "daemon/", Provenance: domain.KeyProvenance{
			Source: domain.ProvenanceOverride,
			Digest: domain.Digest("sha256:" + strings.Repeat("a", 64)),
		},
	}})
	if err != nil {
		t.Fatal(err)
	}
	handle := domain.OpaqueSubjectHandle(domain.WorkUnitIDForRun(policy.RunID))
	proposal, err := domain.NewEffectProposal(domain.EffectTaskProposal, domain.TaskProposalParameters{
		SubjectHandle: handle, Intent: domain.TaskProposalIntentImplement,
		ExpectedCostUnits: 10, Scope: domain.TaskProposalScope{ComponentCount: 1, DeclaredPathCount: 1},
	}, policy)
	if err != nil {
		t.Fatal(err)
	}
	revised, err := domain.NewEffectProposal(domain.EffectTaskProposal, domain.TaskProposalParameters{
		SubjectHandle: handle, Intent: domain.TaskProposalIntentImplement,
		ExpectedCostUnits: 20, Scope: domain.TaskProposalScope{ComponentCount: 1, DeclaredPathCount: 1},
	}, policy)
	if err != nil {
		t.Fatal(err)
	}
	const revisionMessage = `{"intent":"implement_subject","expected_cost_units":20,` +
		`"scope":{"component_count":1,"declared_path_count":1,"touches_control_plane":false}}`
	at := time.Date(2026, 8, 11, 12, 0, 0, 0, time.UTC)
	var instance domain.ProposalInstance
	err = st.Write(ctx, func(tx *WriteTx) error {
		if err := tx.PutRun(ctx, domain.Run{
			ID: policy.RunID, ProjectID: "project-1", SpecDigest: "sha256:spec", PolicyDigest: policy.Digest,
		}); err != nil {
			return err
		}
		if err := tx.PutResolvedPolicy(ctx, policy); err != nil {
			return err
		}
		declaration, err := domain.NewWorkUnitDeclaration(domain.WorkUnitDeclarationInput{
			CompletionCriterion: domain.CompletionBoundPRMerged,
			DeclaredPaths:       domain.CanonicalDeclaredPaths(policy),
		}, policy.RunID, "project-1", at.Add(-time.Hour))
		if err != nil {
			return err
		}
		if err := tx.RecordWorkUnitDeclaration(ctx, declaration); err != nil {
			return err
		}
		instance, _, err = tx.AllocateProposalInstance(ctx,
			domain.ProposalAdmissionKey{Source: domain.ProposalSourceUpstreamEvent, UpstreamEventID: "event-1"},
			"batch-1", proposal, at)
		if err != nil {
			return err
		}
		artifact, err := instance.EvidenceArtifact()
		if err != nil {
			return err
		}
		if err := tx.PutArtifact(ctx, artifact); err != nil {
			return err
		}
		item, err := domain.NewAttentionItem(domain.AttentionItemInput{
			ID: domain.ItemID(instance.ID), ProjectID: "project-1",
			Subject: domain.Subject{Type: domain.SubjectProposalBatch, ID: "batch-1"},
			Type:    domain.AttentionTaskProposal, Priority: domain.PriorityNormal,
			Reason: "start the accepted work", RequestedDecision: []domain.Action{
				domain.ActionStart, domain.ActionStartWithChanges, domain.ActionDecline, domain.ActionSnooze,
			},
			EvidenceSnapshot: []domain.Artifact{artifact}, ItemVersion: 1,
			InterruptionClass: domain.InterruptionPlannedGate, Status: domain.StatusOpen,
		}, map[domain.Digest]bool{domain.EffectProposalRecipeDigest: true})
		if err != nil {
			return err
		}
		if err := tx.PutAttentionItem(ctx, item); err != nil {
			return err
		}
		if err := tx.BindProposalItem(ctx, item.ID, instance.ID, proposal.Digest, nil); err != nil {
			return err
		}
		for _, input := range []domain.CommandInput{
			{CommandID: "command-revision", Action: domain.ActionStartWithChanges},
			{CommandID: "command-wrong-action", Action: domain.ActionStart},
		} {
			input.DeviceID, input.ItemID, input.ItemVersion = "device-1", item.ID, item.ItemVersion
			input.ArtifactDigests, input.Message = item.ArtifactDigests, revisionMessage
			command, err := domain.NewCommand(input)
			if err != nil {
				return err
			}
			if err := tx.PutCommand(ctx, command); err != nil {
				return err
			}
		}
		return tx.PutProposalRevision(ctx, instance, proposal, revised, "command-revision", at)
	})
	if err != nil {
		t.Fatal(err)
	}
	readRevision := func() error {
		return st.Read(ctx, func(tx *ReadTx) error {
			current, prior, err := tx.authenticatedProposalRevision(ctx, instance, revised.Digest)
			if err == nil && (current.Digest != revised.Digest || prior.Digest != proposal.Digest) {
				t.Fatalf("revision = %s over %s, want %s over %s", current.Digest, prior.Digest, revised.Digest, proposal.Digest)
			}
			return err
		})
	}
	if err := readRevision(); err != nil {
		t.Fatalf("revision authored by start_with_changes error = %v, want it read", err)
	}
	if _, err := st.db.ExecContext(ctx, `UPDATE effect_proposal_revisions SET command_id = 'command-wrong-action'
		WHERE command_id = 'command-revision'`); err != nil {
		t.Fatal(err)
	}
	if err := readRevision(); !errors.Is(err, errRowInconsistent) {
		t.Fatalf("revision authored by start with the revision payload error = %v, want row inconsistency", err)
	}
}

func TestRebindingAClosureCardToAnotherMergeConflicts(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := seedClosurePolicyFixture(t, ctx, domain.ClosureFlagOriginProposeSite, true)
	f.seedDeclineCommand(t, ctx)
	itemID := domain.ItemID(string(f.instance.ID) + "/effect")
	moved := f.merge
	moved.BaseSHA = "base-001"
	if err := f.st.Write(ctx, func(tx *WriteTx) error {
		if err := tx.BindProposalItem(ctx, itemID, f.instance.ID, f.proposal.Digest, &f.merge); err != nil {
			t.Errorf("repeat bind with the same merge = %v, want a no-op", err)
		}
		if err := tx.BindProposalItem(ctx, itemID, f.instance.ID, f.proposal.Digest, &moved); !errors.Is(err, ErrImmutableConflict) {
			t.Errorf("rebind to another merge = %v, want ErrImmutableConflict", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestEffectRegistryDispatchRefusesAnUnregisteredKind(t *testing.T) {
	t.Parallel()
	const unregistered = domain.EffectKind("unregistered")
	if _, err := ProposalSubjectHandle(domain.EffectProposal{Kind: unregistered}); !errors.Is(err, domain.ErrInvalidEffectKind) {
		t.Errorf("ProposalSubjectHandle = %v, want ErrInvalidEffectKind", err)
	}
	if err := gateEffectProposalItemMerge(unregistered, domain.AttentionItem{}, nil); !errors.Is(err, domain.ErrInvalidEffectKind) {
		t.Errorf("gateEffectProposalItemMerge = %v, want ErrInvalidEffectKind", err)
	}
	if _, err := revisionActionForKind(unregistered); !errors.Is(err, domain.ErrInvalidEffectKind) {
		t.Errorf("revisionActionForKind = %v, want ErrInvalidEffectKind", err)
	}
	if _, err := followUpSourceRoute("unregistered"); !errors.Is(err, domain.ErrEffectProposalInconsistent) {
		t.Errorf("followUpSourceRoute = %v, want ErrEffectProposalInconsistent", err)
	}
}

func TestProposalSnoozeReadsFollowTheLatestOfTwoSnoozes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := seedTaskCard(t)
	snooze := func(commandID string, until, at time.Time) {
		t.Helper()
		if err := f.st.Write(ctx, func(tx *WriteTx) error {
			item, err := tx.GetAttentionItem(ctx, f.item.ID)
			if err != nil {
				return err
			}
			command, err := domain.NewCommand(domain.CommandInput{
				CommandID: commandID, DeviceID: "device-1", ItemID: item.ID,
				ItemVersion: item.ItemVersion, ArtifactDigests: item.ArtifactDigests,
				Action: domain.ActionSnooze, Message: formatTime(until),
			})
			if err != nil {
				return err
			}
			if err := tx.PutCommand(ctx, command); err != nil {
				return err
			}
			if err := tx.RecordProposalSnooze(ctx, f.instance.ID, command.CommandID, until, at); err != nil {
				return err
			}
			item.ItemVersion++
			return tx.PutAttentionItem(ctx, item)
		}); err != nil {
			t.Fatal(err)
		}
	}
	firstUntil := f.at.Add(time.Hour)
	snooze("command-snooze-1", firstUntil, f.at)
	releaseAt := firstUntil.Add(time.Minute)
	if err := f.st.Write(ctx, func(tx *WriteTx) error {
		released, err := tx.ReleaseExpiredProposalSnoozes(ctx, releaseAt)
		if err == nil && !released {
			err = errors.New("first snooze not released")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	secondUntil := releaseAt.Add(time.Hour)
	snooze("command-snooze-2", secondUntil, releaseAt)

	between := releaseAt.Add(time.Minute)
	var until *time.Time
	var snoozed bool
	if err := f.st.Read(ctx, func(tx *ReadTx) error {
		var err error
		if until, err = tx.ProposalSnoozeUntil(ctx, f.item.ID); err != nil {
			return err
		}
		snoozed, err = tx.ProposalSnoozed(ctx, f.item.ID, between)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if until == nil || !until.Equal(secondUntil) {
		t.Fatalf("until = %v, want the second snooze's %v", until, secondUntil)
	}
	if !snoozed {
		t.Fatalf("snoozed at %v = false, want true under the second snooze", between)
	}

	if _, err := f.st.db.ExecContext(ctx, `UPDATE effect_proposal_snoozes SET snooze_until = ? WHERE command_id = 'command-snooze-1'`,
		formatTime(firstUntil.Add(time.Hour))); err != nil {
		t.Fatal(err)
	}
	if err := f.st.Read(ctx, func(tx *ReadTx) error {
		_, err := tx.ProposalSnoozeReleasePending(ctx, secondUntil)
		return err
	}); !errors.Is(err, errRowInconsistent) {
		t.Fatalf("pending scan over a tampered earlier snooze = %v, want row inconsistency", err)
	}
	if err := f.st.Write(ctx, func(tx *WriteTx) error {
		_, err := tx.ReleaseExpiredProposalSnoozes(ctx, secondUntil)
		return err
	}); !errors.Is(err, errRowInconsistent) {
		t.Fatalf("release pass over a tampered earlier snooze = %v, want row inconsistency", err)
	}
}

func TestHumanClosureApprovalCarriesTheDecidedItemsMerge(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := seedClosurePolicyFixture(t, ctx, domain.ClosureFlagOriginProposeSite, true)
	f.seedDeclineCommand(t, ctx)
	itemID := domain.ItemID(string(f.instance.ID) + "/effect")
	if err := f.st.Write(ctx, func(tx *WriteTx) error {
		item, err := tx.GetAttentionItem(ctx, itemID)
		if err != nil {
			return err
		}
		command, err := domain.NewCommand(domain.CommandInput{
			CommandID: "command-approve", DeviceID: "device-1", ItemID: item.ID,
			ItemVersion: item.ItemVersion, PRHeadSHA: item.PRHeadSHA,
			ArtifactDigests: item.ArtifactDigests, Action: domain.ActionApprove,
		})
		if err != nil {
			return err
		}
		if err := tx.PutCommand(ctx, command); err != nil {
			return err
		}
		return tx.RecordProposalDecision(ctx, f.instance.ID, command.CommandID, domain.ActionApprove, &f.proposal.Digest, f.at)
	}); err != nil {
		t.Fatal(err)
	}
	want := domain.ClosureApproval{
		ProposalDigest:      f.proposal.Digest,
		PublicationIdentity: f.merge.PublicationIdentity,
		CandidateHeadSHA:    f.merge.CandidateHeadSHA,
		BaseRef:             f.merge.BaseRef,
		BaseSHA:             f.merge.BaseSHA,
		Actor:               domain.ClosureApprovalActorHuman,
	}
	if approval, err := f.reconstruct(t, ctx); err != nil || approval == nil || *approval != want {
		t.Fatalf("approval = %+v, %v, want %+v", approval, err, want)
	}
	if _, err := f.recordPolicyApproval(t, ctx, f.merge); !errors.Is(err, ErrClosureApprovalActorConflict) {
		t.Fatalf("policy write after a human approve = %v, want ErrClosureApprovalActorConflict", err)
	}
}
