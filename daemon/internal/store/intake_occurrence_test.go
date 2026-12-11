package store_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const (
	intakeRepo   = "owner/repo"
	intakeRepoID = int64(84958515)
	intakeIssue  = 7
	intakeLabel  = "freeside"
)

var intakeStoreTS = time.Date(2026, 8, 11, 12, 0, 0, 0, time.UTC)

const intakePolicyArtifactID = domain.ArtifactID("policy-art-1")

func putIntakePolicyArtifact(t *testing.T, ctx context.Context, tx *store.WriteTx, digest domain.Digest) {
	t.Helper()
	artifact, err := domain.NewArtifact(domain.ArtifactInput{
		ID: intakePolicyArtifactID, Type: domain.ArtifactKindPolicy, Digest: digest,
		Provenance: domain.Provenance{
			ProducerClass: domain.ProducerDaemon, ProducerInvocationID: "inv-intake-policy",
			HeadBinding: domain.HeadIndependent, SensitivityClass: domain.SensitivityNormal,
		},
		Metadata: runMeta(),
	}, nil)
	if err != nil {
		t.Fatalf("build policy artifact: %v", err)
	}
	if err := tx.PutArtifact(ctx, artifact); err != nil {
		t.Fatalf("put policy artifact: %v", err)
	}
}

func putIntakeProposalPolicy(t *testing.T, ctx context.Context, tx *store.WriteTx, policy domain.ResolvedPolicy) {
	t.Helper()
	if err := tx.PutRun(ctx, domain.Run{
		ID: policy.RunID, ProjectID: "project-1", SpecDigest: "sha256:spec", PolicyDigest: policy.Digest,
	}); err != nil {
		t.Fatalf("put run: %v", err)
	}
	project, err := domain.NewProject("project-1", intakeRepo, intakeRepoID)
	if err != nil {
		t.Fatalf("build project: %v", err)
	}
	if err := tx.RegisterProject(ctx, project); err != nil {
		t.Fatalf("register project: %v", err)
	}
	if err := tx.PutResolvedPolicy(ctx, policy); err != nil {
		t.Fatalf("put resolved policy: %v", err)
	}
	putIntakePolicyArtifact(t, ctx, tx, policy.Digest)
}

func TestIntakeOccurrenceLatchAndTransitions(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openStore(t, store.Options{})

	err := st.Write(ctx, func(tx *store.WriteTx) error {
		first, allocated, err := tx.AllocateNextIntakeOccurrence(ctx, intakeRepo, intakeRepoID, intakeIssue, intakeLabel, intakeStoreTS)
		if err != nil || !allocated || first.Ordinal != 1 || first.State != domain.IntakeOccurrencePresent {
			return errors.New("first allocation is not a present ordinal 1")
		}
		same, allocated, err := tx.AllocateNextIntakeOccurrence(ctx, intakeRepo, intakeRepoID, intakeIssue, intakeLabel, intakeStoreTS)
		if err != nil || allocated || same.Ordinal != 1 {
			return errors.New("present label allocated a new ordinal")
		}
		if _, err := tx.RecordIntakeObservation(ctx, intakeRepoID, intakeIssue, intakeLabel, 1, domain.IntakeOccurrencePresent, intakeStoreTS); err != nil {
			return err
		}
		absent, err := tx.RecordIntakeObservation(ctx, intakeRepoID, intakeIssue, intakeLabel, 1, domain.IntakeOccurrenceAbsent, intakeStoreTS)
		if err != nil || absent.State != domain.IntakeOccurrenceAbsent {
			return errors.New("observation to absent failed")
		}
		if _, err := tx.RecordIntakeObservation(ctx, intakeRepoID, intakeIssue, intakeLabel, 1, domain.IntakeOccurrencePresent, intakeStoreTS); !errors.Is(err, store.ErrImmutableConflict) {
			return errors.New("absent -> present was not refused")
		}
		next, allocated, err := tx.AllocateNextIntakeOccurrence(ctx, intakeRepo, intakeRepoID, intakeIssue, intakeLabel, intakeStoreTS)
		if err != nil || !allocated || next.Ordinal != 2 || next.State != domain.IntakeOccurrencePresent {
			return errors.New("reappearing label did not allocate ordinal 2")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func mintAndAllocateIntakeProposal(
	t *testing.T, ctx context.Context, tx *store.WriteTx,
	occurrence domain.IntakeOccurrence, proposal domain.EffectProposal,
) domain.ProposalInstanceID {
	t.Helper()
	if _, err := tx.MintIntakeDeclaration(ctx, occurrence.RepositoryID, occurrence.IssueNumber,
		occurrence.Label, occurrence.Ordinal, proposal.ResolvedPolicyRunID); err != nil {
		t.Fatalf("mint intake declaration: %v", err)
	}
	instance, inserted, err := tx.AllocateProposalInstance(ctx, occurrence.ProposalAdmissionKey(), "batch-1", proposal, intakeStoreTS)
	if err != nil || !inserted {
		t.Fatalf("allocate proposal under occurrence key: %v inserted=%v", err, inserted)
	}
	return instance.ID
}

func TestIntakeAdmissionBindingAndReGate(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openStore(t, store.Options{})
	policy, proposal, _ := proposalFixture(t)

	err := st.Write(ctx, func(tx *store.WriteTx) error {
		putIntakeProposalPolicy(t, ctx, tx, policy)
		occurrence, _, err := tx.AllocateNextIntakeOccurrence(ctx, intakeRepo, intakeRepoID, intakeIssue, intakeLabel, intakeStoreTS)
		if err != nil {
			return err
		}
		instanceID := mintAndAllocateIntakeProposal(t, ctx, tx, occurrence, proposal)
		if _, err := tx.BindIntakeAdmission(ctx, intakeRepoID, intakeIssue, intakeLabel, 1, instanceID, intakePolicyArtifactID); err != nil {
			return err
		}
		if _, err := tx.BindIntakeAdmission(ctx, intakeRepoID, intakeIssue, intakeLabel, 1, instanceID, intakePolicyArtifactID); err != nil {
			return errors.New("admission replay did not converge")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		got, err := tx.GetIntakeOccurrence(ctx, intakeRepoID, intakeIssue, intakeLabel, 1)
		if err != nil {
			return err
		}
		if got.Admission == nil || got.Admission.Subject.Source.Kind != domain.SpecificationSourceIssueSubject {
			return errors.New("reconstructed occurrence lost its admission")
		}
		ref := got.Admission.Subject.Source.IssueSubject
		if ref == nil || ref.RepositoryID != intakeRepoID || ref.IssueNumber != intakeIssue {
			return errors.New("minted subject does not name the occurrence's issue")
		}
		if got.Admission.Subject.WorkUnitID != domain.WorkUnitIDForRun(policy.RunID) {
			return errors.New("minted subject work unit is not the proposal's run")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestIntakeAdmissionRejectsForeignProposal(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openStore(t, store.Options{})
	policy, proposal, _ := proposalFixture(t)

	err := st.Write(ctx, func(tx *store.WriteTx) error {
		if err := putProposalPolicy(t, ctx, tx, policy); err != nil {
			return err
		}
		occurrence, _, err := tx.AllocateNextIntakeOccurrence(ctx, intakeRepo, intakeRepoID, intakeIssue, intakeLabel, intakeStoreTS)
		if err != nil {
			return err
		}
		if _, _, err := tx.AllocateProposalInstance(ctx, occurrence.ProposalAdmissionKey(), "batch-1", proposal, intakeStoreTS); err != nil {
			return err
		}
		foreign := occurrence
		foreign.Ordinal = 99
		foreignInstance, _, err := tx.AllocateProposalInstance(ctx, foreign.ProposalAdmissionKey(), "batch-1", proposal, intakeStoreTS)
		if err != nil {
			return err
		}
		if _, bindErr := tx.BindIntakeAdmission(ctx, intakeRepoID, intakeIssue, intakeLabel, 1, foreignInstance.ID, intakePolicyArtifactID); !errors.Is(bindErr, store.ErrIntakeAdmissionInconsistent) {
			return fmt.Errorf("foreign binding not rejected at write, got %w", bindErr)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestIntakeAdmissionAuthenticatesPolicyArtifact(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name              string
		want              error
		policyArtifactID  domain.ArtifactID
		seedWrongArtifact bool
	}{
		{"missing policy artifact", store.ErrNotFound, "art-missing", false},
		{"policy artifact of a foreign digest", store.ErrIntakeAdmissionInconsistent, "art-wrong-digest", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			st := openStore(t, store.Options{})
			policy, proposal, _ := proposalFixture(t)
			err := st.Write(ctx, func(tx *store.WriteTx) error {
				putIntakeProposalPolicy(t, ctx, tx, policy)
				if tc.seedWrongArtifact {
					wrong, err := domain.NewArtifact(domain.ArtifactInput{
						ID: tc.policyArtifactID, Type: domain.ArtifactKindPolicy,
						Digest: domain.Digest(contentaddr.Sum([]byte("foreign-policy"))),
						Provenance: domain.Provenance{
							ProducerClass: domain.ProducerDaemon, ProducerInvocationID: "inv-wrong",
							HeadBinding: domain.HeadIndependent, SensitivityClass: domain.SensitivityNormal,
						},
						Metadata: runMeta(),
					}, nil)
					if err != nil {
						return err
					}
					if err := tx.PutArtifact(ctx, wrong); err != nil {
						return err
					}
				}
				occurrence, _, err := tx.AllocateNextIntakeOccurrence(ctx, intakeRepo, intakeRepoID, intakeIssue, intakeLabel, intakeStoreTS)
				if err != nil {
					return err
				}
				instanceID := mintAndAllocateIntakeProposal(t, ctx, tx, occurrence, proposal)
				if _, bindErr := tx.BindIntakeAdmission(ctx, intakeRepoID, intakeIssue, intakeLabel, 1, instanceID, tc.policyArtifactID); !errors.Is(bindErr, tc.want) {
					return fmt.Errorf("bind not rejected as expected, got %w", bindErr)
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestIntakeRefusalRequiresAdmission(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openStore(t, store.Options{})
	err := st.Write(ctx, func(tx *store.WriteTx) error {
		if _, _, err := tx.AllocateNextIntakeOccurrence(ctx, intakeRepo, intakeRepoID, intakeIssue, intakeLabel, intakeStoreTS); err != nil {
			return err
		}
		_, err := tx.RecordIntakeRefusal(ctx, intakeRepoID, intakeIssue, intakeLabel, 1,
			domain.IntakeRefusalWIPCapExhausted, intakeStoreTS)
		if !errors.Is(err, store.ErrImmutableConflict) {
			return fmt.Errorf("refusal on unadmitted occurrence: want ErrImmutableConflict, got %w", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func bindAdmittedOccurrence(
	t *testing.T, ctx context.Context, tx *store.WriteTx,
	policy domain.ResolvedPolicy, proposal domain.EffectProposal, decided bool,
) domain.ProposalInstanceID {
	t.Helper()
	putIntakeProposalPolicy(t, ctx, tx, policy)
	occurrence, _, err := tx.AllocateNextIntakeOccurrence(ctx, intakeRepo, intakeRepoID, intakeIssue, intakeLabel, intakeStoreTS)
	if err != nil {
		t.Fatalf("allocate occurrence: %v", err)
	}
	if _, err := tx.MintIntakeDeclaration(ctx, intakeRepoID, intakeIssue, intakeLabel, 1, proposal.ResolvedPolicyRunID); err != nil {
		t.Fatalf("mint intake declaration: %v", err)
	}
	instance, _, err := tx.AllocateProposalInstance(ctx, occurrence.ProposalAdmissionKey(), "batch-1", proposal, intakeStoreTS)
	if err != nil {
		t.Fatalf("allocate proposal instance: %v", err)
	}
	artifact, err := instance.EvidenceArtifact()
	if err != nil {
		t.Fatalf("evidence artifact: %v", err)
	}
	item, err := domain.NewAttentionItem(domain.AttentionItemInput{
		ID: domain.ItemID(instance.ID), ProjectID: "project-1",
		Subject: domain.Subject{Type: domain.SubjectProposalBatch, ID: "batch-1"},
		Type:    domain.AttentionTaskProposal, Priority: domain.PriorityNormal,
		Reason:            "start the accepted work",
		RequestedDecision: []domain.Action{domain.ActionStart, domain.ActionStartWithChanges, domain.ActionDecline, domain.ActionSnooze},
		EvidenceSnapshot:  []domain.Artifact{artifact}, ItemVersion: 1,
		InterruptionClass: domain.InterruptionPlannedGate, Status: domain.StatusOpen,
	}, map[domain.Digest]bool{domain.EffectProposalRecipeDigest: true})
	if err != nil {
		t.Fatalf("build attention item: %v", err)
	}
	if decided {
		item, err = item.WithDecidedAt(intakeStoreTS)
		if err != nil {
			t.Fatalf("stamp decided: %v", err)
		}
	}
	if err := tx.PutAttentionItem(ctx, item); err != nil {
		t.Fatalf("put attention item: %v", err)
	}
	if err := tx.BindProposalItem(ctx, domain.ItemID(instance.ID), instance.ID, proposal.Digest, nil); err != nil {
		t.Fatalf("bind proposal item: %v", err)
	}
	if _, err := tx.BindIntakeAdmission(ctx, intakeRepoID, intakeIssue, intakeLabel, 1, instance.ID, intakePolicyArtifactID); err != nil {
		t.Fatalf("bind admission: %v", err)
	}
	return instance.ID
}

func TestAuthenticateStartDecision(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openStore(t, store.Options{})
	policy, proposal, _ := proposalFixture(t)
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		instanceID := bindAdmittedOccurrence(t, ctx, tx, policy, proposal, false)
		if ok, err := tx.AuthenticateStartDecision(ctx, instanceID, proposal.Digest); err != nil {
			return err
		} else if ok {
			return errors.New("no decision must not authenticate a start")
		}
		item, err := tx.GetAttentionItem(ctx, domain.ItemID(instanceID))
		if err != nil {
			return err
		}
		command, err := domain.NewCommand(domain.CommandInput{
			CommandID: "start-cmd", DeviceID: "device-1", ItemID: item.ID,
			ItemVersion: item.ItemVersion, ArtifactDigests: item.ArtifactDigests, Action: domain.ActionStart,
		})
		if err != nil {
			return err
		}
		if err := tx.PutCommand(ctx, command); err != nil {
			return err
		}
		digest := proposal.Digest
		if err := tx.RecordProposalDecision(ctx, instanceID, "start-cmd", domain.ActionStart, &digest, intakeStoreTS); err != nil {
			return err
		}
		if ok, err := tx.AuthenticateStartDecision(ctx, instanceID, proposal.Digest); err != nil {
			return err
		} else if !ok {
			return errors.New("a genuine digest-bound start decision was not authenticated")
		}
		foreign := domain.Digest("sha256:" + strings.Repeat("f", 64))
		if ok, err := tx.AuthenticateStartDecision(ctx, instanceID, foreign); err != nil {
			return err
		} else if ok {
			return errors.New("a foreign digest must not authenticate a start")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestIntakeSupersedeRecordsOnlyOpenProposal(t *testing.T) {
	t.Parallel()
	run := func(t *testing.T, decided bool, wantRecorded bool) {
		ctx := context.Background()
		st := openStore(t, store.Options{})
		policy, proposal, _ := proposalFixture(t)
		err := st.Write(ctx, func(tx *store.WriteTx) error {
			instanceID := bindAdmittedOccurrence(t, ctx, tx, policy, proposal, decided)
			got, err := tx.SupersedeIntakeProposal(ctx, intakeRepoID, intakeIssue, intakeLabel, 1,
				domain.IntakeSupersededLabelRemoved, domain.IntakeOccurrenceAbsent, intakeStoreTS)
			if err != nil {
				return err
			}
			if got.State != domain.IntakeOccurrenceAbsent {
				return errors.New("occurrence did not leave present")
			}
			if recorded := got.Supersession != nil; recorded != wantRecorded {
				return fmt.Errorf("supersession recorded = %v, want %v", recorded, wantRecorded)
			}
			gotItem, err := tx.GetAttentionItem(ctx, domain.ItemID(instanceID))
			if err != nil {
				return err
			}
			if wantRecorded && gotItem.Status != domain.StatusSuperseded {
				return fmt.Errorf("open item was not superseded: %s", gotItem.Status)
			}
			if !wantRecorded && gotItem.Status != domain.StatusOpen {
				return fmt.Errorf("decided item changed to %s", gotItem.Status)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	t.Run("open proposal is superseded and recorded", func(t *testing.T) {
		run(t, false, true)
	})
	t.Run("decided proposal is left, no supersession", func(t *testing.T) {
		run(t, true, false)
	})
}

func TestIntakeSupersedeReasonMatchesState(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		reason   domain.IntakeSupersessionReason
		newState domain.IntakeOccurrenceState
	}{
		{"label removed to closed", domain.IntakeSupersededLabelRemoved, domain.IntakeOccurrenceClosed},
		{"issue closed to absent", domain.IntakeSupersededIssueClosed, domain.IntakeOccurrenceAbsent},
		{"label removed to released", domain.IntakeSupersededLabelRemoved, domain.IntakeOccurrenceReleased},
		{"issue closed to released", domain.IntakeSupersededIssueClosed, domain.IntakeOccurrenceReleased},
		{"task deleted to absent", domain.IntakeSupersededTaskDeleted, domain.IntakeOccurrenceAbsent},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			st := openStore(t, store.Options{})
			policy, proposal, _ := proposalFixture(t)
			err := st.Write(ctx, func(tx *store.WriteTx) error {
				bindAdmittedOccurrence(t, ctx, tx, policy, proposal, false)
				_, supErr := tx.SupersedeIntakeProposal(ctx, intakeRepoID, intakeIssue, intakeLabel, 1,
					tc.reason, tc.newState, intakeStoreTS)
				if !errors.Is(supErr, store.ErrImmutableConflict) {
					return fmt.Errorf("mismatched reason/state not refused, got %w", supErr)
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestIntakeObservationOpenProposalMustSupersede(t *testing.T) {
	t.Parallel()
	run := func(t *testing.T, decided bool, wantRefused bool) {
		ctx := context.Background()
		st := openStore(t, store.Options{})
		policy, proposal, _ := proposalFixture(t)
		err := st.Write(ctx, func(tx *store.WriteTx) error {
			bindAdmittedOccurrence(t, ctx, tx, policy, proposal, decided)
			_, obsErr := tx.RecordIntakeObservation(ctx, intakeRepoID, intakeIssue, intakeLabel, 1,
				domain.IntakeOccurrenceAbsent, intakeStoreTS)
			if wantRefused {
				if !errors.Is(obsErr, store.ErrImmutableConflict) {
					return fmt.Errorf("bare departure with an open proposal not refused, got %w", obsErr)
				}
				return nil
			}
			if obsErr != nil {
				return fmt.Errorf("departure with a decided proposal refused: %w", obsErr)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	t.Run("open proposal blocks a bare departure", func(t *testing.T) {
		run(t, false, true)
	})
	t.Run("decided proposal allows departure", func(t *testing.T) {
		run(t, true, false)
	})
}

func TestIntakeRefusalRequiresOpenProposal(t *testing.T) {
	t.Parallel()
	t.Run("open proposal accepts the refusal", func(t *testing.T) {
		ctx := context.Background()
		st := openStore(t, store.Options{})
		policy, proposal, _ := proposalFixture(t)
		err := st.Write(ctx, func(tx *store.WriteTx) error {
			bindAdmittedOccurrence(t, ctx, tx, policy, proposal, false)
			got, err := tx.RecordIntakeRefusal(ctx, intakeRepoID, intakeIssue, intakeLabel, 1,
				domain.IntakeRefusalWIPCapExhausted, intakeStoreTS)
			if err != nil {
				return err
			}
			if got.Refusal == nil || got.Refusal.Reason != domain.IntakeRefusalWIPCapExhausted {
				return errors.New("refusal not recorded on an open proposal")
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	})
	t.Run("decided proposal rejects the refusal", func(t *testing.T) {
		ctx := context.Background()
		st := openStore(t, store.Options{})
		policy, proposal, _ := proposalFixture(t)
		err := st.Write(ctx, func(tx *store.WriteTx) error {
			bindAdmittedOccurrence(t, ctx, tx, policy, proposal, true)
			_, refErr := tx.RecordIntakeRefusal(ctx, intakeRepoID, intakeIssue, intakeLabel, 1,
				domain.IntakeRefusalModeNotAuthorized, intakeStoreTS)
			if !errors.Is(refErr, store.ErrImmutableConflict) {
				return fmt.Errorf("refusal on a decided proposal not refused, got %w", refErr)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	})
}

func TestIntakeLatchAllowsReallocationAfterSupersession(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openStore(t, store.Options{})
	policy, proposal, _ := proposalFixture(t)
	err := st.Write(ctx, func(tx *store.WriteTx) error {
		bindAdmittedOccurrence(t, ctx, tx, policy, proposal, false)
		if _, err := tx.SupersedeIntakeProposal(ctx, intakeRepoID, intakeIssue, intakeLabel, 1,
			domain.IntakeSupersededLabelRemoved, domain.IntakeOccurrenceAbsent, intakeStoreTS); err != nil {
			return err
		}
		next, allocated, err := tx.AllocateNextIntakeOccurrence(ctx, intakeRepo, intakeRepoID, intakeIssue, intakeLabel, intakeStoreTS)
		if err != nil {
			return err
		}
		if !allocated || next.Ordinal != 2 || next.State != domain.IntakeOccurrencePresent {
			return fmt.Errorf("reallocation after supersession: allocated=%v ordinal=%d state=%s",
				allocated, next.Ordinal, next.State)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestIntakeTransitionRestampsRecordedAt(t *testing.T) {
	t.Parallel()
	later := intakeStoreTS.Add(3 * time.Hour)

	t.Run("observation", func(t *testing.T) {
		ctx := context.Background()
		st := openStore(t, store.Options{})
		err := st.Write(ctx, func(tx *store.WriteTx) error {
			if _, _, err := tx.AllocateNextIntakeOccurrence(ctx, intakeRepo, intakeRepoID, intakeIssue, intakeLabel, intakeStoreTS); err != nil {
				return err
			}
			got, err := tx.RecordIntakeObservation(ctx, intakeRepoID, intakeIssue, intakeLabel, 1,
				domain.IntakeOccurrenceAbsent, later)
			if err != nil {
				return err
			}
			if !got.RecordedAt.Equal(later) {
				return fmt.Errorf("observation RecordedAt = %s, want %s", got.RecordedAt, later)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	})

	t.Run("supersession", func(t *testing.T) {
		ctx := context.Background()
		st := openStore(t, store.Options{})
		policy, proposal, _ := proposalFixture(t)
		err := st.Write(ctx, func(tx *store.WriteTx) error {
			bindAdmittedOccurrence(t, ctx, tx, policy, proposal, false)
			got, err := tx.SupersedeIntakeProposal(ctx, intakeRepoID, intakeIssue, intakeLabel, 1,
				domain.IntakeSupersededLabelRemoved, domain.IntakeOccurrenceAbsent, later)
			if err != nil {
				return err
			}
			if !got.RecordedAt.Equal(later) {
				return fmt.Errorf("supersession RecordedAt = %s, want %s", got.RecordedAt, later)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	})
}

func TestIntakeAdmissionRefusesForeignIssueDeclaration(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openStore(t, store.Options{})
	policy, _, _ := proposalFixture(t)
	err := st.Write(ctx, func(tx *store.WriteTx) error {
		putIntakeProposalPolicy(t, ctx, tx, policy)
		foreignIssue := intakeIssue + 1
		declaration, err := domain.NewWorkUnitDeclaration(domain.WorkUnitDeclarationInput{
			CompletionCriterion: domain.CompletionBoundPRMerged,
			BoundIssue:          &foreignIssue,
			DeclaredPaths:       domain.CanonicalDeclaredPaths(policy),
		}, policy.RunID, "project-1", intakeStoreTS)
		if err != nil {
			return err
		}
		if err := tx.RecordWorkUnitDeclaration(ctx, declaration); err != nil {
			return err
		}

		if _, _, err := tx.AllocateNextIntakeOccurrence(ctx, intakeRepo, intakeRepoID, intakeIssue, intakeLabel, intakeStoreTS); err != nil {
			return err
		}
		if _, mintErr := tx.MintIntakeDeclaration(ctx, intakeRepoID, intakeIssue, intakeLabel, 1, policy.RunID); !errors.Is(mintErr, store.ErrImmutableConflict) {
			return fmt.Errorf("foreign-issue declaration not refused, got %w", mintErr)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestIntakeDeclarationReplayConverges(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openStore(t, store.Options{})
	policy, _, _ := proposalFixture(t)
	err := st.Write(ctx, func(tx *store.WriteTx) error {
		putIntakeProposalPolicy(t, ctx, tx, policy)
		if _, _, err := tx.AllocateNextIntakeOccurrence(ctx, intakeRepo, intakeRepoID, intakeIssue, intakeLabel, intakeStoreTS); err != nil {
			return err
		}
		first, err := tx.MintIntakeDeclaration(ctx, intakeRepoID, intakeIssue, intakeLabel, 1, policy.RunID)
		if err != nil {
			return err
		}
		second, err := tx.MintIntakeDeclaration(ctx, intakeRepoID, intakeIssue, intakeLabel, 1, policy.RunID)
		if err != nil {
			return fmt.Errorf("mint replay did not converge: %w", err)
		}
		if !first.DeclaredAt.Equal(second.DeclaredAt) || first.DeclaredAt.Equal(time.Time{}) {
			return fmt.Errorf("declaration instant not stable across replay: %s vs %s", first.DeclaredAt, second.DeclaredAt)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestIntakeMintRefusesCrossRepositoryProject(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openStore(t, store.Options{})
	policy, _, _ := proposalFixture(t)

	err := st.Write(ctx, func(tx *store.WriteTx) error {
		if err := tx.PutRun(ctx, domain.Run{
			ID: policy.RunID, ProjectID: "project-cross", SpecDigest: "sha256:spec", PolicyDigest: policy.Digest,
		}); err != nil {
			return err
		}
		if err := tx.PutResolvedPolicy(ctx, policy); err != nil {
			return err
		}
		if err := tx.RegisterProject(ctx, mustProject(t, "project-cross", "other/repo", intakeRepoID+1)); err != nil {
			return err
		}
		if _, _, err := tx.AllocateNextIntakeOccurrence(ctx, intakeRepo, intakeRepoID, intakeIssue, intakeLabel, intakeStoreTS); err != nil {
			return err
		}
		if _, err := tx.MintIntakeDeclaration(ctx, intakeRepoID, intakeIssue, intakeLabel, 1, policy.RunID); !errors.Is(err, store.ErrIntakeProjectRepositoryMismatch) {
			return fmt.Errorf("cross-repository project not refused, got %w", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestIntakeMintRefusesUnregisteredProject(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openStore(t, store.Options{})
	policy, _, _ := proposalFixture(t)

	err := st.Write(ctx, func(tx *store.WriteTx) error {
		if err := tx.PutRun(ctx, domain.Run{
			ID: policy.RunID, ProjectID: "project-unregistered", SpecDigest: "sha256:spec", PolicyDigest: policy.Digest,
		}); err != nil {
			return err
		}
		if err := tx.PutResolvedPolicy(ctx, policy); err != nil {
			return err
		}
		if _, _, err := tx.AllocateNextIntakeOccurrence(ctx, intakeRepo, intakeRepoID, intakeIssue, intakeLabel, intakeStoreTS); err != nil {
			return err
		}
		if _, err := tx.MintIntakeDeclaration(ctx, intakeRepoID, intakeIssue, intakeLabel, 1, policy.RunID); !errors.Is(err, store.ErrNotFound) {
			return fmt.Errorf("unregistered project not refused, got %w", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
