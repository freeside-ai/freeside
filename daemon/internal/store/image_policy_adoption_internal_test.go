package store

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

const (
	adoptingRepositoryID = 4242
	otherRepositoryID    = 4343
	adoptingProjectID    = domain.ProjectID("project-adopt")
	otherProjectID       = domain.ProjectID("project-other")
)

var (
	adoptionAt    = time.Date(2026, 10, 27, 9, 0, 0, 0, time.UTC)
	adoptedRecipe = domain.Digest("sha256:" + strings.Repeat("7a", 32))
	adoptedHosts  = []string{"proxy.golang.org", "registry.npmjs.org"}
)

type adoptionFixture struct {
	s       *Store
	refusal domain.ImageUpkeepRefusal
}

func newAdoptionFixture(t *testing.T) adoptionFixture {
	t.Helper()
	ctx := context.Background()
	s := openTemplateStoreAt(t, filepath.Join(t.TempDir(), "store.db"), Options{})
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	for _, project := range []struct {
		id   domain.ProjectID
		repo string
		rid  int64
	}{{adoptingProjectID, "owner/adopt", adoptingRepositoryID}, {otherProjectID, "owner/other", otherRepositoryID}} {
		p, err := domain.NewProject(project.id, project.repo, project.rid)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.WriteInternal(ctx, func(tx *InternalTx) error { return tx.RegisterProject(ctx, p) }); err != nil {
			t.Fatal(err)
		}
	}
	fx := adoptionFixture{s: s}
	fx.refusal = fx.recordRefusal(t, adoptingRepositoryID, domain.ImageUpkeepRefusalPolicy,
		domain.RebuildRefusalRecipeChanged, domain.RebuildRefusalUndeclaredAuthority)
	return fx
}

func (fx adoptionFixture) recordRefusal(
	t *testing.T, repositoryID int64, class domain.ImageUpkeepRefusalClass, clauses ...domain.RebuildRefusal,
) domain.ImageUpkeepRefusal {
	t.Helper()
	ctx := context.Background()
	repo := "owner/adopt"
	if repositoryID == otherRepositoryID {
		repo = "owner/other"
	}
	findings := make([]domain.ImageUpkeepClauseFinding, 0, len(clauses))
	for _, clause := range clauses {
		findings = append(findings, domain.ImageUpkeepClauseFinding{Clause: clause, Detail: string(clause)})
	}
	refusal, err := domain.NewImageUpkeepRefusal(domain.ImageUpkeepRefusalInput{
		RepositoryID: repositoryID, Repository: repo,
		Harness: domain.HarnessClientClaudeCode, TipSHA: strings.Repeat("e", 40),
		MeasuredFromImageID: domain.Digest("sha256:" + strings.Repeat("ab", 32)),
		Class:               class, Findings: findings, RecordedAt: adoptionAt.Add(-time.Hour),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := fx.s.WriteInternal(ctx, func(tx *InternalTx) error {
		_, err := tx.RecordImageUpkeepRefusal(ctx, refusal)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return refusal
}

func (fx adoptionFixture) params() domain.ImagePolicyAdoptionParameters {
	recipe := adoptedRecipe
	return domain.ImagePolicyAdoptionParameters{
		ProjectID: adoptingProjectID, RefusalRecordID: fx.refusal.ID,
		RecipeDigest: &recipe, RegistryAuthorities: slices.Clone(adoptedHosts),
	}
}

func (fx adoptionFixture) admit(
	t *testing.T, params domain.ImagePolicyAdoptionParameters,
) (domain.ProposalInstance, bool, error) {
	t.Helper()
	return fx.admitUnder(t, domain.ProposalAdmissionKey{
		Source: domain.ProposalSourceUpkeepRefusal, RefusalRecordID: params.RefusalRecordID,
	}, params)
}

func (fx adoptionFixture) admitUnder(
	t *testing.T, key domain.ProposalAdmissionKey, params domain.ImagePolicyAdoptionParameters,
) (domain.ProposalInstance, bool, error) {
	t.Helper()
	ctx := context.Background()
	proposal, err := domain.NewImagePolicyAdoptionProposal(params)
	if err != nil {
		t.Fatal(err)
	}
	var (
		instance domain.ProposalInstance
		created  bool
	)
	err = fx.s.Write(ctx, func(tx *WriteTx) error {
		var err error
		instance, created, err = tx.AllocateProposalInstance(ctx, key, "batch-adoption", proposal, adoptionAt)
		return err
	})
	return instance, created, err
}

func (fx adoptionFixture) decide(t *testing.T, instance domain.ProposalInstance, action domain.Action) {
	t.Helper()
	fx.decideIn(t, instance, action, adoptingProjectID)
}

func (fx adoptionFixture) decideIn(
	t *testing.T, instance domain.ProposalInstance, action domain.Action, project domain.ProjectID,
) {
	t.Helper()
	ctx := context.Background()
	if err := fx.s.Write(ctx, func(tx *WriteTx) error {
		artifact, err := instance.EvidenceArtifact()
		if err != nil {
			return err
		}
		if err := tx.PutArtifact(ctx, artifact); err != nil {
			return err
		}
		item, err := domain.NewAttentionItem(domain.AttentionItemInput{
			ID: domain.ItemID(string(instance.ID) + "/effect"), ProjectID: project,
			Subject: domain.Subject{Type: domain.SubjectProposalBatch, ID: domain.SubjectID(instance.ProposalBatchID)},
			Type:    domain.AttentionEffectProposal, Priority: domain.PriorityNormal,
			Reason:            "Decide whether to adopt the image policy",
			RequestedDecision: []domain.Action{domain.ActionApprove, domain.ActionDecline},
			EvidenceSnapshot:  []domain.Artifact{artifact}, ItemVersion: 1,
			InterruptionClass: domain.InterruptionPlannedGate, Status: domain.StatusOpen,
		}, map[domain.Digest]bool{domain.EffectProposalRecipeDigest: true})
		if err != nil {
			return err
		}
		if err := tx.PutAttentionItem(ctx, item); err != nil {
			return err
		}
		if err := tx.BindProposalItem(ctx, item.ID, instance.ID, instance.Proposal.Digest, nil); err != nil {
			return err
		}
		command, err := domain.NewCommand(domain.CommandInput{
			CommandID: "command-" + string(action), DeviceID: "device-1",
			ItemID: item.ID, ItemVersion: item.ItemVersion,
			ArtifactDigests: item.ArtifactDigests, Action: action,
		})
		if err != nil {
			return err
		}
		if err := tx.PutCommand(ctx, command); err != nil {
			return err
		}
		var selected *domain.Digest
		if action != domain.ActionDecline {
			selected = &instance.Proposal.Digest
		}
		return tx.RecordProposalDecision(ctx, instance.ID, command.CommandID, action, selected, adoptionAt.Add(time.Hour))
	}); err != nil {
		t.Fatalf("decide %s: %v", action, err)
	}
}

func (fx adoptionFixture) record(
	t *testing.T, instanceID domain.ProposalInstanceID, at time.Time,
) (domain.ImagePolicyAdoption, error) {
	t.Helper()
	ctx := context.Background()
	var adoption domain.ImagePolicyAdoption
	err := fx.s.Write(ctx, func(tx *WriteTx) error {
		var err error
		adoption, err = tx.RecordImagePolicyAdoption(ctx, instanceID, at)
		return err
	})
	return adoption, err
}

func (fx adoptionFixture) adopt(t *testing.T) domain.ImagePolicyAdoption {
	t.Helper()
	instance, _, err := fx.admit(t, fx.params())
	if err != nil {
		t.Fatal(err)
	}
	fx.decide(t, instance, domain.ActionApprove)
	adoption, err := fx.record(t, instance.ID, adoptionAt.Add(2*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	return adoption
}

func TestImagePolicyAdoptionCardRecordsAdoption(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fx := newAdoptionFixture(t)

	instance, created, err := fx.admit(t, fx.params())
	if err != nil || !created {
		t.Fatalf("admit = created %v, %v", created, err)
	}
	if again, created, err := fx.admit(t, fx.params()); err != nil || created || again.ID != instance.ID {
		t.Fatalf("second admission = %q created %v, %v; want %q converged", again.ID, created, err, instance.ID)
	}
	if err := fx.s.Read(ctx, func(tx *ReadTx) error {
		stored, err := tx.GetProposalInstance(ctx, instance.ID)
		if err != nil {
			return err
		}
		if stored.Proposal.ResolvedPolicyRunID != "" || stored.Proposal.ResolvedPolicyDigest != "" ||
			stored.Proposal.Digest != instance.Proposal.Digest {
			t.Errorf("stored card = %+v", stored.Proposal)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.record(t, instance.ID, adoptionAt); !errors.Is(err, domain.ErrTransitionCommandMismatch) {
		t.Fatalf("record before a decision = %v, want ErrTransitionCommandMismatch", err)
	}

	fx.decide(t, instance, domain.ActionApprove)
	adoption, err := fx.record(t, instance.ID, adoptionAt.Add(2*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if adoption.RepositoryID != adoptingRepositoryID || adoption.Repository != "owner/adopt" ||
		adoption.RefusalRecordID != fx.refusal.ID || adoption.RecipeDigest == nil ||
		*adoption.RecipeDigest != adoptedRecipe || !slices.Equal(adoption.RegistryAuthorities, adoptedHosts) {
		t.Fatalf("adoption = %+v", adoption)
	}
	again, err := fx.record(t, instance.ID, adoptionAt.Add(3*time.Hour))
	if err != nil || again.ID != adoption.ID || !again.RecordedAt.Equal(adoption.RecordedAt) {
		t.Fatalf("second record = %+v, %v; want the first", again, err)
	}

	if err := fx.s.Read(ctx, func(tx *ReadTx) error {
		for _, tc := range []struct {
			repositoryID int64
			adopted      bool
		}{{adoptingRepositoryID, true}, {otherRepositoryID, false}} {
			list, err := tx.ListImagePolicyAdoptions(ctx, tc.repositoryID)
			if err != nil {
				return err
			}
			hosts, err := tx.AdoptedRegistryHosts(ctx, tc.repositoryID)
			if err != nil {
				return err
			}
			recipes, err := tx.EffectiveApprovedRecipes(ctx, tc.repositoryID)
			if err != nil {
				return err
			}
			if (len(list) == 1) != tc.adopted || slices.Equal(hosts, adoptedHosts) != tc.adopted ||
				recipes[adoptedRecipe] != tc.adopted {
				t.Errorf("repository %d: adoptions %d, hosts %v, recipe adopted %v; want adopted %v",
					tc.repositoryID, len(list), hosts, recipes[adoptedRecipe], tc.adopted)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestImagePolicyAdoptionDeclinedCardRecordsNothing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fx := newAdoptionFixture(t)
	instance, _, err := fx.admit(t, fx.params())
	if err != nil {
		t.Fatal(err)
	}
	fx.decide(t, instance, domain.ActionDecline)
	if _, err := fx.record(t, instance.ID, adoptionAt); !errors.Is(err, domain.ErrTransitionCommandMismatch) {
		t.Fatalf("record after decline = %v, want ErrTransitionCommandMismatch", err)
	}
	if err := fx.s.Read(ctx, func(tx *ReadTx) error {
		list, err := tx.ListImagePolicyAdoptions(ctx, adoptingRepositoryID)
		if len(list) != 0 {
			t.Errorf("declined card left adoptions %+v", list)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestImagePolicyAdoptionAdmissionRefusesUnbackedCard(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		params func(t *testing.T, fx adoptionFixture) domain.ImagePolicyAdoptionParameters
	}{
		{"repair-class refusal", func(t *testing.T, fx adoptionFixture) domain.ImagePolicyAdoptionParameters {
			p := fx.params()
			p.RefusalRecordID = fx.recordRefusal(t, adoptingRepositoryID, domain.ImageUpkeepRefusalRepair,
				domain.RebuildRefusalRecipeChanged, domain.RebuildRefusalUndeclaredAuthority).ID
			return p
		}},
		{"another repository's refusal", func(t *testing.T, fx adoptionFixture) domain.ImagePolicyAdoptionParameters {
			p := fx.params()
			p.RefusalRecordID = fx.recordRefusal(t, otherRepositoryID, domain.ImageUpkeepRefusalPolicy,
				domain.RebuildRefusalRecipeChanged, domain.RebuildRefusalUndeclaredAuthority).ID
			return p
		}},
		{"missing refusal", func(_ *testing.T, fx adoptionFixture) domain.ImagePolicyAdoptionParameters {
			p := fx.params()
			p.RefusalRecordID = domain.Digest("sha256:" + strings.Repeat("0f", 32))
			return p
		}},
		{"missing project", func(_ *testing.T, fx adoptionFixture) domain.ImagePolicyAdoptionParameters {
			p := fx.params()
			p.ProjectID = "project-missing"
			return p
		}},
		{"recipe without recipe_changed", func(t *testing.T, fx adoptionFixture) domain.ImagePolicyAdoptionParameters {
			p := fx.params()
			p.RefusalRecordID = fx.recordRefusal(t, adoptingRepositoryID, domain.ImageUpkeepRefusalPolicy,
				domain.RebuildRefusalUndeclaredAuthority).ID
			return p
		}},
		{"hosts without an authority finding", func(t *testing.T, fx adoptionFixture) domain.ImagePolicyAdoptionParameters {
			p := fx.params()
			p.RefusalRecordID = fx.recordRefusal(t, adoptingRepositoryID, domain.ImageUpkeepRefusalPolicy,
				domain.RebuildRefusalRecipeChanged).ID
			return p
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fx := newAdoptionFixture(t)
			if _, _, err := fx.admit(t, tc.params(t, fx)); !errors.Is(err, domain.ErrImagePolicyAdoptionUnbacked) {
				t.Fatalf("admit = %v, want ErrImagePolicyAdoptionUnbacked", err)
			}
		})
	}
}

func TestImagePolicyAdoptionAdmissionKeyNamesItsRefusal(t *testing.T) {
	t.Parallel()
	fx := newAdoptionFixture(t)
	other := fx.recordRefusal(t, adoptingRepositoryID, domain.ImageUpkeepRefusalPolicy,
		domain.RebuildRefusalRecipeChanged)
	for name, key := range map[string]domain.ProposalAdmissionKey{
		"client command":  {Source: domain.ProposalSourceClientCommand, SubmissionCommandID: "command-adopt"},
		"another refusal": {Source: domain.ProposalSourceUpkeepRefusal, RefusalRecordID: other.ID},
	} {
		if _, _, err := fx.admitUnder(t, key, fx.params()); !errors.Is(err, domain.ErrEffectProposalInconsistent) {
			t.Errorf("admit under %s = %v, want ErrEffectProposalInconsistent", name, err)
		}
	}
	filing := domain.EffectProposal{Kind: domain.EffectFollowUpFiling}
	if err := gateAdmissionSource(domain.ProposalAdmissionKey{
		Source: domain.ProposalSourceUpkeepRefusal, RefusalRecordID: fx.refusal.ID,
	}, filing); !errors.Is(err, domain.ErrEffectProposalInconsistent) {
		t.Errorf("filing under upkeep_refusal = %v, want ErrEffectProposalInconsistent", err)
	}
}

func TestImagePolicyAdoptionNeedsItsOwnItem(t *testing.T) {
	t.Parallel()
	fx := newAdoptionFixture(t)
	instance, _, err := fx.admit(t, fx.params())
	if err != nil {
		t.Fatal(err)
	}
	fx.decideIn(t, instance, domain.ActionApprove, otherProjectID)
	if _, err := fx.record(t, instance.ID, adoptionAt); !errors.Is(err, domain.ErrTransitionCommandMismatch) {
		t.Fatalf("record through another project's item = %v, want ErrTransitionCommandMismatch", err)
	}
}

func TestImagePolicyAdoptionReadFailsClosed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	effective := func(fx adoptionFixture) error {
		return fx.s.Read(ctx, func(tx *ReadTx) error {
			_, err := tx.EffectiveApprovedRecipes(ctx, adoptingRepositoryID)
			return err
		})
	}

	t.Run("declined card", func(t *testing.T) {
		t.Parallel()
		fx := newAdoptionFixture(t)
		instance, _, err := fx.admit(t, fx.params())
		if err != nil {
			t.Fatal(err)
		}
		fx.decide(t, instance, domain.ActionDecline)
		project, err := domain.NewProject(adoptingProjectID, "owner/adopt", adoptingRepositoryID)
		if err != nil {
			t.Fatal(err)
		}
		forged, err := domain.NewImagePolicyAdoption(instance, project, adoptionAt)
		if err != nil {
			t.Fatal(err)
		}
		body, err := encode(forged)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fx.s.db.ExecContext(ctx, recordImagePolicyAdoptionSQL, forged.ID, forged.RepositoryID,
			forged.ProposalInstanceID, forged.RefusalRecordID, formatTime(forged.RecordedAt), body); err != nil {
			t.Fatal(err)
		}
		if err := effective(fx); !errors.Is(err, domain.ErrTransitionCommandMismatch) {
			t.Fatalf("effective set over a forged adoption = %v, want ErrTransitionCommandMismatch", err)
		}
	})

	t.Run("unbacked card", func(t *testing.T) {
		t.Parallel()
		fx := newAdoptionFixture(t)
		params := fx.params()
		params.RefusalRecordID = fx.recordRefusal(t, adoptingRepositoryID, domain.ImageUpkeepRefusalRepair,
			domain.RebuildRefusalRecipeChanged, domain.RebuildRefusalUndeclaredAuthority).ID
		proposal, err := domain.NewImagePolicyAdoptionProposal(params)
		if err != nil {
			t.Fatal(err)
		}
		forged := domain.ProposalInstance{
			ID: "proposal-forged", ProposalBatchID: "batch-adoption", Proposal: proposal, CreatedAt: adoptionAt,
			Admission: domain.ProposalAdmissionKey{
				Source: domain.ProposalSourceUpkeepRefusal, RefusalRecordID: params.RefusalRecordID,
			},
		}
		key, err := forged.Admission.String()
		if err != nil {
			t.Fatal(err)
		}
		body, err := encode(forged)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fx.s.db.ExecContext(ctx, `INSERT INTO effect_proposal_instances
			(instance_id, admission_key, proposal_batch_id, effect_kind, content_digest,
			 resolved_policy_run_id, resolved_policy_digest, subject_handle, created_at, body)
			VALUES (?, ?, ?, ?, ?, NULL, NULL, ?, ?, ?)`,
			forged.ID, key, forged.ProposalBatchID, proposal.Kind, proposal.Digest,
			domain.OpaqueSubjectHandle(params.ProjectID), formatTime(adoptionAt), body); err != nil {
			t.Fatal(err)
		}
		if err := fx.s.Read(ctx, func(tx *ReadTx) error {
			_, err := tx.GetProposalInstance(ctx, forged.ID)
			return err
		}); !errors.Is(err, domain.ErrImagePolicyAdoptionUnbacked) {
			t.Fatalf("read of a stored unbacked card = %v, want ErrImagePolicyAdoptionUnbacked", err)
		}
	})

	t.Run("column disagrees with body", func(t *testing.T) {
		t.Parallel()
		fx := newAdoptionFixture(t)
		adoption := fx.adopt(t)
		if _, err := fx.s.db.ExecContext(ctx, `UPDATE image_policy_adoptions SET repository_id = ? WHERE id = ?`,
			otherRepositoryID, adoption.ID); err != nil {
			t.Fatal(err)
		}
		if err := effective(fx); !errors.Is(err, errRowInconsistent) {
			t.Fatalf("effective set over a rewritten row = %v, want errRowInconsistent", err)
		}
	})
}

func adoptedEvidence(t *testing.T) domain.Artifact {
	t.Helper()
	recipe := adoptedRecipe
	artifact, err := domain.NewArtifact(domain.ArtifactInput{
		ID: "art-adopted", Type: domain.ArtifactKindVerifyLog, Digest: "sha256:adopted-log",
		Provenance: domain.Provenance{
			ProducerClass: domain.ProducerVerifier, ProducerInvocationID: "inv-adopted",
			HeadBinding: domain.HeadBound, SourceHeadSHA: "cafebabe",
			VerificationRecipeDigest: &recipe, SensitivityClass: domain.SensitivityNormal,
		},
		Metadata: runMeta(),
	}, map[domain.Digest]bool{adoptedRecipe: true})
	if err != nil {
		t.Fatal(err)
	}
	return artifact
}

func evidenceItem(t *testing.T, project domain.ProjectID, artifact domain.Artifact) domain.AttentionItem {
	t.Helper()
	item, err := domain.NewAttentionItem(domain.AttentionItemInput{
		ID: domain.ItemID("item-evidence-" + string(project)), ProjectID: project,
		Subject: domain.Subject{Type: domain.SubjectProposalBatch, ID: "batch-evidence"},
		Type:    domain.AttentionEffectProposal, Priority: domain.PriorityNormal,
		Reason:            "Evidence under an adopted recipe",
		RequestedDecision: []domain.Action{domain.ActionApprove, domain.ActionDecline},
		EvidenceSnapshot:  []domain.Artifact{artifact}, ItemVersion: 1,
		InterruptionClass: domain.InterruptionPlannedGate, Status: domain.StatusOpen,
	}, map[domain.Digest]bool{adoptedRecipe: true})
	if err != nil {
		t.Fatal(err)
	}
	return item
}

func TestImagePolicyAdoptionWidensItsRepositoryEvidence(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fx := newAdoptionFixture(t)
	artifact := adoptedEvidence(t)
	put := func() error {
		return fx.s.Write(ctx, func(tx *WriteTx) error { return tx.PutArtifact(ctx, artifact) })
	}
	if err := put(); !errors.Is(err, domain.ErrPublishEligibleInconsistent) {
		t.Fatalf("PutArtifact before adoption = %v, want ErrPublishEligibleInconsistent", err)
	}

	fx.adopt(t)
	if err := put(); err != nil {
		t.Fatalf("PutArtifact after adoption: %v", err)
	}
	read := func(tx *ReadTx) error {
		_, err := tx.GetArtifact(ctx, artifact.ID)
		return err
	}
	if err := fx.s.Read(ctx, read); err != nil {
		t.Fatalf("GetArtifact after adoption: %v", err)
	}

	adopting := evidenceItem(t, adoptingProjectID, artifact)
	if err := fx.s.Write(ctx, func(tx *WriteTx) error { return tx.PutAttentionItem(ctx, adopting) }); err != nil {
		t.Fatalf("item in the adopting repository: %v", err)
	}
	if err := fx.s.Read(ctx, func(tx *ReadTx) error {
		_, err := tx.GetAttentionItem(ctx, adopting.ID)
		return err
	}); err != nil {
		t.Fatalf("read the adopting repository's item: %v", err)
	}
	other := evidenceItem(t, otherProjectID, artifact)
	if err := fx.s.Write(ctx, func(tx *WriteTx) error {
		return tx.PutAttentionItem(ctx, other)
	}); !errors.Is(err, domain.ErrUnapprovedRecipe) {
		t.Fatalf("item in another repository = %v, want ErrUnapprovedRecipe", err)
	}

	closure, err := checkpointArtifactDigests(ctx, fx.s.db, fx.s.approvedRecipes, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(closure.digests, artifact.Digest) {
		t.Fatalf("backup closure %v omits the adopted artifact", closure.digests)
	}

	if err := fx.s.ReadWithRecipeScope(ctx, nil, read); !errors.Is(err, domain.ErrPublishEligibleInconsistent) {
		t.Fatalf("empty scope = %v, want ErrPublishEligibleInconsistent", err)
	}
	if err := fx.s.ReadWithRecipeScope(ctx, []domain.Digest{adoptedRecipe}, read); err != nil {
		t.Fatalf("scope naming the adopted recipe: %v", err)
	}
}

func TestAdoptedRecipeDoesNotApproveAnItemWhoseProjectHasNoAuthorityRow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fx := newAdoptionFixture(t)
	fx.adopt(t)
	artifact := adoptedEvidence(t)
	if err := fx.s.Write(ctx, func(tx *WriteTx) error { return tx.PutArtifact(ctx, artifact) }); err != nil {
		t.Fatalf("PutArtifact after adoption: %v", err)
	}
	unregistered := evidenceItem(t, "project-unregistered", artifact)
	if err := fx.s.Write(ctx, func(tx *WriteTx) error {
		return tx.PutAttentionItem(ctx, unregistered)
	}); !errors.Is(err, domain.ErrUnapprovedRecipe) {
		t.Fatalf("item whose project has no authority row = %v, want ErrUnapprovedRecipe", err)
	}
}

func TestCheckProofUnderARecipeAdoptedInAnyRepositoryPersists(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fx := newAdoptionFixture(t)
	sets, err := resolveTrustedRequirementSets(fx.s.verificationFloorRegistryGeneration, readinessFixtureSets())
	if err != nil {
		t.Fatal(err)
	}
	fx.s.requirementSets = sets
	_, resolution, _, _, _ := storeReadinessFixture(t)
	proof, err := domain.NewCheckProof(resolution, "head", nil, adoptedRecipe)
	if err != nil {
		t.Fatal(err)
	}
	record := func() error {
		return fx.s.WriteInternal(ctx, func(tx *InternalTx) error {
			if err := tx.RecordRequirementResolution(ctx, resolution); err != nil {
				return err
			}
			return tx.RecordCheckProof(ctx, proof)
		})
	}
	if err := record(); !errors.Is(err, domain.ErrUnapprovedRecipe) {
		t.Fatalf("proof before adoption = %v, want ErrUnapprovedRecipe", err)
	}
	fx.adopt(t)
	if err := record(); err != nil {
		t.Fatalf("proof after adoption: %v", err)
	}
}

func TestNoAdoptionLeavesRecipeSetUnchanged(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fx := newAdoptionFixture(t)
	if err := fx.s.Read(ctx, func(tx *ReadTx) error {
		recipes, err := tx.EffectiveApprovedRecipes(ctx, adoptingRepositoryID)
		if err != nil {
			return err
		}
		stored, err := tx.storeRecipeSet(ctx)
		if err != nil {
			return err
		}
		operator := map[domain.Digest]bool{domain.EffectProposalRecipeDigest: true}
		if !maps.Equal(recipes, operator) || !maps.Equal(stored, operator) {
			t.Errorf("effective %v, store %v; want the operator's set %v", recipes, stored, operator)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestImagePolicyAdoptionRepeatKeepsTheFirstRecordAcrossAProjectRename(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fx := newAdoptionFixture(t)
	first := fx.adopt(t)
	renamed, err := domain.NewProject(adoptingProjectID, "owner/renamed", adoptingRepositoryID)
	if err != nil {
		t.Fatal(err)
	}
	if err := fx.s.WriteInternal(ctx, func(tx *InternalTx) error { return tx.RegisterProject(ctx, renamed) }); err != nil {
		t.Fatal(err)
	}
	again, err := fx.record(t, first.ProposalInstanceID, adoptionAt.Add(5*time.Hour))
	if err != nil || again.ID != first.ID || again.Repository != "owner/adopt" || !again.RecordedAt.Equal(first.RecordedAt) {
		t.Fatalf("record after the rename = %+v, %v; want the first record %+v", again, err, first)
	}
}

func TestImagePolicyAdoptionRowWithOtherFactsThanItsCardFailsClosed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	otherRecipe := domain.Digest("sha256:" + strings.Repeat("7b", 32))
	for name, forge := range map[string]func(adoptionFixture, *domain.ImagePolicyAdoption){
		"other project": func(_ adoptionFixture, a *domain.ImagePolicyAdoption) { a.ProjectID = otherProjectID },
		"other refusal": func(fx adoptionFixture, a *domain.ImagePolicyAdoption) {
			a.RefusalRecordID = fx.recordRefusal(t, adoptingRepositoryID, domain.ImageUpkeepRefusalPolicy,
				domain.RebuildRefusalRecipeChanged).ID
		},
		"other recipe": func(_ adoptionFixture, a *domain.ImagePolicyAdoption) { a.RecipeDigest = &otherRecipe },
		"other hosts": func(_ adoptionFixture, a *domain.ImagePolicyAdoption) {
			a.RegistryAuthorities = []string{"registry.npmjs.org"}
		},
		"other repository": func(_ adoptionFixture, a *domain.ImagePolicyAdoption) {
			a.RepositoryID, a.Repository = otherRepositoryID, "owner/other"
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fx := newAdoptionFixture(t)
			adoption := fx.adopt(t)
			forge(fx, &adoption)
			id, err := adoption.ComputeID()
			if err != nil {
				t.Fatal(err)
			}
			adoption.ID = id
			body, err := encode(adoption)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := fx.s.db.ExecContext(ctx, `DELETE FROM image_policy_adoptions`); err != nil {
				t.Fatal(err)
			}
			if _, err := fx.s.db.ExecContext(ctx, recordImagePolicyAdoptionSQL,
				adoption.ID, adoption.RepositoryID, adoption.ProposalInstanceID, adoption.RefusalRecordID,
				formatTime(adoption.RecordedAt), body); err != nil {
				t.Fatal(err)
			}
			if _, err := fx.record(t, adoption.ProposalInstanceID, adoptionAt.Add(5*time.Hour)); !errors.Is(err, errRowInconsistent) {
				t.Fatalf("record over a row with other facts = %v, want errRowInconsistent", err)
			}
		})
	}
}

func TestImagePolicyAdoptionWriteRefreshesTheTransactionsRecipeSet(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fx := newAdoptionFixture(t)
	instance, _, err := fx.admit(t, fx.params())
	if err != nil {
		t.Fatal(err)
	}
	fx.decide(t, instance, domain.ActionApprove)
	if err := fx.s.Write(ctx, func(tx *WriteTx) error {
		before, err := tx.EffectiveApprovedRecipes(ctx, adoptingRepositoryID)
		if err != nil {
			return err
		}
		if _, err := tx.RecordImagePolicyAdoption(ctx, instance.ID, adoptionAt.Add(2*time.Hour)); err != nil {
			return err
		}
		after, err := tx.EffectiveApprovedRecipes(ctx, adoptingRepositoryID)
		if err != nil {
			return err
		}
		if before[adoptedRecipe] || !after[adoptedRecipe] {
			t.Errorf("adopted recipe in the set before %t, after %t; want only after", before[adoptedRecipe], after[adoptedRecipe])
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestImagePolicyAdoptionNeedsItsOwnBatchAndDigest(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for name, mis := range map[string]struct {
		batch    domain.SubjectID
		evidence func(adoptionFixture) (domain.Artifact, error)
	}{
		"another batch": {batch: "batch-elsewhere"},
		"another card's digest": {evidence: func(fx adoptionFixture) (domain.Artifact, error) {
			params := fx.params()
			params.RefusalRecordID = fx.recordRefusal(t, adoptingRepositoryID, domain.ImageUpkeepRefusalPolicy,
				domain.RebuildRefusalRecipeChanged).ID
			params.RegistryAuthorities = []string{}
			other, _, err := fx.admit(t, params)
			if err != nil {
				return domain.Artifact{}, err
			}
			return other.EvidenceArtifact()
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fx := newAdoptionFixture(t)
			instance, _, err := fx.admit(t, fx.params())
			if err != nil {
				t.Fatal(err)
			}
			batch := domain.SubjectID(instance.ProposalBatchID)
			if mis.batch != "" {
				batch = mis.batch
			}
			artifact, err := instance.EvidenceArtifact()
			if mis.evidence != nil {
				artifact, err = mis.evidence(fx)
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := fx.s.Write(ctx, func(tx *WriteTx) error {
				if err := tx.PutArtifact(ctx, artifact); err != nil {
					return err
				}
				item, err := domain.NewAttentionItem(domain.AttentionItemInput{
					ID: domain.ItemID(string(instance.ID) + "/effect"), ProjectID: adoptingProjectID,
					Subject: domain.Subject{Type: domain.SubjectProposalBatch, ID: batch},
					Type:    domain.AttentionEffectProposal, Priority: domain.PriorityNormal,
					Reason:            "Decide whether to adopt the image policy",
					RequestedDecision: []domain.Action{domain.ActionApprove, domain.ActionDecline},
					EvidenceSnapshot:  []domain.Artifact{artifact}, ItemVersion: 1,
					InterruptionClass: domain.InterruptionPlannedGate, Status: domain.StatusOpen,
				}, map[domain.Digest]bool{domain.EffectProposalRecipeDigest: true})
				if err != nil {
					return err
				}
				if err := tx.PutAttentionItem(ctx, item); err != nil {
					return err
				}
				if err := tx.BindProposalItem(ctx, item.ID, instance.ID, artifact.Digest, nil); err != nil {
					return err
				}
				command, err := domain.NewCommand(domain.CommandInput{
					CommandID: "command-approve", DeviceID: "device-1",
					ItemID: item.ID, ItemVersion: item.ItemVersion,
					ArtifactDigests: item.ArtifactDigests, Action: domain.ActionApprove,
				})
				if err != nil {
					return err
				}
				if err := tx.PutCommand(ctx, command); err != nil {
					return err
				}
				return tx.RecordProposalDecision(ctx, instance.ID, command.CommandID, domain.ActionApprove,
					&artifact.Digest, adoptionAt.Add(time.Hour))
			}); err != nil {
				t.Fatalf("approve through a mis-bound item: %v", err)
			}
			if _, err := fx.record(t, instance.ID, adoptionAt.Add(2*time.Hour)); !errors.Is(err, domain.ErrTransitionCommandMismatch) {
				t.Fatalf("record through a mis-bound item = %v, want ErrTransitionCommandMismatch", err)
			}
		})
	}
}

func TestDatabaseWithoutTheAdoptionTableHasNoAdoptions(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fx := newAdoptionFixture(t)
	if _, err := fx.s.db.ExecContext(ctx, `DROP TABLE image_policy_adoptions`); err != nil {
		t.Fatal(err)
	}
	if err := fx.s.Read(ctx, func(tx *ReadTx) error {
		recipes, err := tx.EffectiveApprovedRecipes(ctx, adoptingRepositoryID)
		if err != nil {
			return err
		}
		operator := map[domain.Digest]bool{domain.EffectProposalRecipeDigest: true}
		if !maps.Equal(recipes, operator) {
			t.Errorf("effective %v, want the operator's set %v", recipes, operator)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestProposalForItemRegatesTheCardAgainstCurrentRows(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fx := newAdoptionFixture(t)
	instance, _, err := fx.admit(t, fx.params())
	if err != nil {
		t.Fatal(err)
	}
	itemID := domain.ItemID(string(instance.ID) + "/effect")
	if err := fx.s.Write(ctx, func(tx *WriteTx) error {
		artifact, err := instance.EvidenceArtifact()
		if err != nil {
			return err
		}
		if err := tx.PutArtifact(ctx, artifact); err != nil {
			return err
		}
		item, err := domain.NewAttentionItem(domain.AttentionItemInput{
			ID: itemID, ProjectID: adoptingProjectID,
			Subject: domain.Subject{Type: domain.SubjectProposalBatch, ID: domain.SubjectID(instance.ProposalBatchID)},
			Type:    domain.AttentionEffectProposal, Priority: domain.PriorityNormal,
			Reason:            "Decide whether to adopt the image policy",
			RequestedDecision: []domain.Action{domain.ActionApprove, domain.ActionDecline},
			EvidenceSnapshot:  []domain.Artifact{artifact}, ItemVersion: 1,
			InterruptionClass: domain.InterruptionPlannedGate, Status: domain.StatusOpen,
		}, map[domain.Digest]bool{domain.EffectProposalRecipeDigest: true})
		if err != nil {
			return err
		}
		if err := tx.PutAttentionItem(ctx, item); err != nil {
			return err
		}
		return tx.BindProposalItem(ctx, item.ID, instance.ID, instance.Proposal.Digest, nil)
	}); err != nil {
		t.Fatal(err)
	}
	read := func() error {
		return fx.s.Read(ctx, func(tx *ReadTx) error {
			_, _, err := tx.ProposalForItem(ctx, itemID)
			return err
		})
	}
	if err := read(); err != nil {
		t.Fatalf("ProposalForItem over a backed card: %v", err)
	}
	if _, err := fx.s.db.ExecContext(ctx, `DELETE FROM image_upkeep_refusals WHERE id = ?`, fx.refusal.ID); err != nil {
		t.Fatal(err)
	}
	if err := read(); !errors.Is(err, domain.ErrImagePolicyAdoptionUnbacked) {
		t.Fatalf("ProposalForItem once the refusal is gone = %v, want ErrImagePolicyAdoptionUnbacked", err)
	}
}

func TestEffectiveApprovedRecipesHandsTheCallerACopyOfTheFullBase(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fx := newAdoptionFixture(t)
	projectRecipe := domain.Digest("sha256:" + strings.Repeat("5b", 32))
	value, err := json.Marshal(projectRecipe)
	if err != nil {
		t.Fatal(err)
	}
	if err := fx.s.Write(ctx, func(tx *WriteTx) error {
		_, err := tx.AppendProjectSettingsRevision(ctx, domain.ProjectSettingsInput{
			ProjectID: otherProjectID, Section: domain.ProjectSectionApprovedRecipe,
			Value: value, SetBy: "cli:operator",
		}, adoptionAt)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	want := map[domain.Digest]bool{domain.EffectProposalRecipeDigest: true, projectRecipe: true}
	stray := domain.Digest("sha256:" + strings.Repeat("99", 32))
	if err := fx.s.Read(ctx, func(tx *ReadTx) error {
		first, err := tx.EffectiveApprovedRecipes(ctx, adoptingRepositoryID)
		if err != nil {
			return err
		}
		if !maps.Equal(first, want) {
			t.Fatalf("effective recipes = %v, want the operator's and every stored project's %v", first, want)
		}
		first[stray] = true
		delete(first, domain.EffectProposalRecipeDigest)
		again, err := tx.EffectiveApprovedRecipes(ctx, adoptingRepositoryID)
		if err != nil {
			return err
		}
		stored, err := tx.storeRecipeSet(ctx)
		if err != nil {
			return err
		}
		if !maps.Equal(again, want) || !maps.Equal(stored, want) {
			t.Fatalf("after the caller changed its map: effective %v, store %v; want %v", again, stored, want)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func (fx adoptionFixture) approveAs(t *testing.T, instance domain.ProposalInstance, commandID string) {
	t.Helper()
	ctx := context.Background()
	if err := fx.s.Write(ctx, func(tx *WriteTx) error {
		artifact, err := instance.EvidenceArtifact()
		if err != nil {
			return err
		}
		if err := tx.PutArtifact(ctx, artifact); err != nil {
			return err
		}
		item, err := domain.NewAttentionItem(domain.AttentionItemInput{
			ID: domain.ItemID(string(instance.ID) + "/effect"), ProjectID: adoptingProjectID,
			Subject: domain.Subject{Type: domain.SubjectProposalBatch, ID: domain.SubjectID(instance.ProposalBatchID)},
			Type:    domain.AttentionEffectProposal, Priority: domain.PriorityNormal,
			Reason:            "Decide whether to adopt the image policy",
			RequestedDecision: []domain.Action{domain.ActionApprove, domain.ActionDecline},
			EvidenceSnapshot:  []domain.Artifact{artifact}, ItemVersion: 1,
			InterruptionClass: domain.InterruptionPlannedGate, Status: domain.StatusOpen,
		}, map[domain.Digest]bool{domain.EffectProposalRecipeDigest: true})
		if err != nil {
			return err
		}
		if err := tx.PutAttentionItem(ctx, item); err != nil {
			return err
		}
		if err := tx.BindProposalItem(ctx, item.ID, instance.ID, instance.Proposal.Digest, nil); err != nil {
			return err
		}
		command, err := domain.NewCommand(domain.CommandInput{
			CommandID: commandID, DeviceID: "device-1",
			ItemID: item.ID, ItemVersion: item.ItemVersion,
			ArtifactDigests: item.ArtifactDigests, Action: domain.ActionApprove,
		})
		if err != nil {
			return err
		}
		if err := tx.PutCommand(ctx, command); err != nil {
			return err
		}
		return tx.RecordProposalDecision(ctx, instance.ID, command.CommandID, domain.ActionApprove,
			&instance.Proposal.Digest, adoptionAt.Add(time.Hour))
	}); err != nil {
		t.Fatalf("approve %s: %v", instance.ID, err)
	}
}

func (fx adoptionFixture) adoptHosts(
	t *testing.T, refusal domain.ImageUpkeepRefusal, hosts []string, commandID string, at time.Time,
) domain.ImagePolicyAdoption {
	t.Helper()
	params := fx.params()
	params.RefusalRecordID, params.RecipeDigest, params.RegistryAuthorities = refusal.ID, nil, hosts
	instance, _, err := fx.admit(t, params)
	if err != nil {
		t.Fatal(err)
	}
	fx.approveAs(t, instance, commandID)
	adoption, err := fx.record(t, instance.ID, at)
	if err != nil {
		t.Fatal(err)
	}
	return adoption
}

func TestRecordImagePolicyAdoptionRegatesAnApprovedCardAgainstCurrentRows(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fx := newAdoptionFixture(t)
	instance, _, err := fx.admit(t, fx.params())
	if err != nil {
		t.Fatal(err)
	}
	fx.decide(t, instance, domain.ActionApprove)
	if _, err := fx.s.db.ExecContext(ctx, `DELETE FROM image_upkeep_refusals WHERE id = ?`, fx.refusal.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.record(t, instance.ID, adoptionAt.Add(2*time.Hour)); !errors.Is(err, domain.ErrImagePolicyAdoptionUnbacked) {
		t.Fatalf("record of an approved card whose refusal is gone = %v, want ErrImagePolicyAdoptionUnbacked", err)
	}
}

func TestImagePolicyAdoptionsListInRecordedOrderAndMergeTheirHosts(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fx := newAdoptionFixture(t)
	second := fx.recordRefusal(t, adoptingRepositoryID, domain.ImageUpkeepRefusalPolicy,
		domain.RebuildRefusalUndeclaredAuthority)
	first := fx.adoptHosts(t, second, []string{"b.example.com", "d.example.com"},
		"command-first", adoptionAt.Add(2*time.Hour))
	later := fx.adoptHosts(t, fx.refusal, []string{"a.example.com", "b.example.com"},
		"command-later", adoptionAt.Add(3*time.Hour))
	if err := fx.s.Read(ctx, func(tx *ReadTx) error {
		list, err := tx.ListImagePolicyAdoptions(ctx, adoptingRepositoryID)
		if err != nil {
			return err
		}
		ids := make([]domain.Digest, 0, len(list))
		for _, adoption := range list {
			ids = append(ids, adoption.ID)
		}
		if !slices.Equal(ids, []domain.Digest{first.ID, later.ID}) {
			t.Errorf("adoptions = %v, want %v in recorded order", ids, []domain.Digest{first.ID, later.ID})
		}
		hosts, err := tx.AdoptedRegistryHosts(ctx, adoptingRepositoryID)
		if err != nil {
			return err
		}
		if want := []string{"a.example.com", "b.example.com", "d.example.com"}; !slices.Equal(hosts, want) {
			t.Errorf("adopted hosts = %v, want %v", hosts, want)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestImagePolicyAdoptionRowFailsClosedWhenAnyColumnOrItsBodyIsRewritten(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for name, rewrite := range map[string]func(t *testing.T, fx adoptionFixture, adoption domain.ImagePolicyAdoption){
		"id": func(t *testing.T, fx adoptionFixture, adoption domain.ImagePolicyAdoption) {
			fx.exec(t, `UPDATE image_policy_adoptions SET id = ? WHERE id = ?`, "adoption-rewritten", adoption.ID)
		},
		"instance_id": func(t *testing.T, fx adoptionFixture, adoption domain.ImagePolicyAdoption) {
			params := fx.params()
			params.RefusalRecordID = fx.recordRefusal(t, adoptingRepositoryID, domain.ImageUpkeepRefusalPolicy,
				domain.RebuildRefusalRecipeChanged, domain.RebuildRefusalUndeclaredAuthority,
				domain.RebuildRefusalUnpinnedSource).ID
			other, _, err := fx.admit(t, params)
			if err != nil {
				t.Fatal(err)
			}
			fx.exec(t, `UPDATE image_policy_adoptions SET instance_id = ? WHERE id = ?`, other.ID, adoption.ID)
		},
		"refusal_id": func(t *testing.T, fx adoptionFixture, adoption domain.ImagePolicyAdoption) {
			other := fx.recordRefusal(t, adoptingRepositoryID, domain.ImageUpkeepRefusalPolicy,
				domain.RebuildRefusalRecipeChanged)
			fx.exec(t, `UPDATE image_policy_adoptions SET refusal_id = ? WHERE id = ?`, other.ID, adoption.ID)
		},
		"recorded_at": func(t *testing.T, fx adoptionFixture, adoption domain.ImagePolicyAdoption) {
			fx.exec(t, `UPDATE image_policy_adoptions SET recorded_at = ? WHERE id = ?`,
				formatTime(adoption.RecordedAt.Add(time.Minute)), adoption.ID)
		},
		"body under its old id": func(t *testing.T, fx adoptionFixture, adoption domain.ImagePolicyAdoption) {
			adoption.Repository = "owner/renamed"
			body, err := json.Marshal(adoption)
			if err != nil {
				t.Fatal(err)
			}
			fx.exec(t, `UPDATE image_policy_adoptions SET body = ? WHERE id = ?`, string(body), adoption.ID)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fx := newAdoptionFixture(t)
			rewrite(t, fx, fx.adopt(t))
			if err := fx.s.Read(ctx, func(tx *ReadTx) error {
				_, err := tx.EffectiveApprovedRecipes(ctx, adoptingRepositoryID)
				return err
			}); !errors.Is(err, errRowInconsistent) {
				t.Fatalf("effective set over a rewritten %s = %v, want errRowInconsistent", name, err)
			}
		})
	}
}

func (fx adoptionFixture) exec(t *testing.T, query string, args ...any) {
	t.Helper()
	if _, err := fx.s.db.ExecContext(context.Background(), query, args...); err != nil {
		t.Fatal(err)
	}
}
