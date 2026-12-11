package domain_test

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func readCompatFixture(t *testing.T, name string) []byte {
	t.Helper()
	body, err := os.ReadFile(filepath.Join("testdata", name)) //nolint:gosec // fixed test fixture names
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return body
}

func decodeStrictFixture[T any](t *testing.T, name string) T {
	t.Helper()
	body := readCompatFixture(t, name)
	var value T
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&value); err != nil {
		t.Fatalf("decode %s: %v", name, err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		t.Fatalf("decode %s: unexpected trailing content: %v", name, err)
	}
	return value
}

func checkCompat[T interface{ Validate() error }](
	verify func(*testing.T, string, T),
) func(*testing.T, string) {
	return func(t *testing.T, name string) {
		t.Helper()
		value := decodeStrictFixture[T](t, name)
		if err := value.Validate(); err != nil {
			t.Fatalf("Validate(): %v", err)
		}
		if verify != nil {
			verify(t, name, value)
		}
	}
}

func checkDecodedCompat[T interface{ Validate() error }](
	decode func([]byte) (T, error),
	verify func(*testing.T, string, T),
) func(*testing.T, string) {
	return func(t *testing.T, name string) {
		t.Helper()
		value, err := decode(readCompatFixture(t, name))
		if err != nil {
			t.Fatalf("decode %s: %v", name, err)
		}
		if err := value.Validate(); err != nil {
			t.Fatalf("Validate(): %v", err)
		}
		if verify != nil {
			verify(t, name, value)
		}
	}
}

func checkMarshalRoundTrip(t *testing.T, name string, value any) {
	t.Helper()
	marshaled, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("Marshal(%s): %v", name, err)
	}
	var want bytes.Buffer
	if err := json.Compact(&want, readCompatFixture(t, name)); err != nil {
		t.Fatalf("compact %s: %v", name, err)
	}
	if !bytes.Equal(marshaled, want.Bytes()) {
		t.Fatalf("Marshal(%s) = %s, want %s", name, marshaled, want.Bytes())
	}
}

func compactThen[T any](decode func([]byte) (T, error)) func([]byte) (T, error) {
	return func(body []byte) (T, error) {
		var compact bytes.Buffer
		if err := json.Compact(&compact, body); err != nil {
			var zero T
			return zero, err
		}
		return decode(compact.Bytes())
	}
}

func checkDigest(t *testing.T, label string, got, want domain.Digest, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("%s: %v", label, err)
	}
	if got != want {
		t.Fatalf("%s = %q, want %q", label, got, want)
	}
}

func TestStoredDecodeCompatibility(t *testing.T) {
	t.Parallel()
	type registrySetWrapper struct {
		PolicyKey   string             `json:"policy_key"`
		PolicyValue string             `json:"policy_value"`
		RegistrySet domain.RegistrySet `json:"registry_set"`
		Digest      domain.Digest      `json:"digest"`
	}
	checkEffectProposal := checkDecodedCompat(domain.DecodeEffectProposal, func(t *testing.T, _ string, v domain.EffectProposal) {
		got, err := v.ComputeDigest()
		checkDigest(t, "ComputeDigest", got, v.Digest, err)
	})
	checkAlternateAgentRetry := checkCompat(func(t *testing.T, _ string, v domain.AlternateAgentRetry) {
		got, err := v.ComputeID()
		checkDigest(t, "ComputeID", got, v.ID, err)
	})
	checkDuplicateSearch := checkDecodedCompat(domain.DecodeDuplicateSearch, func(t *testing.T, _ string, v domain.DuplicateSearch) {
		got, err := v.ComputeDigest()
		checkDigest(t, "ComputeDigest", got, v.Digest, err)
	})
	checkExecutionAdmission := checkCompat(func(t *testing.T, _ string, v domain.ExecutionAdmission) {
		got, err := v.ComputeID()
		checkDigest(t, "ComputeID", got, v.ID, err)
	})
	checkPublicationAuthoring := checkDecodedCompat(domain.DecodePublicationAuthoring, func(t *testing.T, _ string, v domain.PublicationAuthoring) {
		if v.EncodingVersion != 1 {
			t.Fatalf("EncodingVersion = %d, want 1", v.EncodingVersion)
		}
		got, err := v.ComputeDigest()
		checkDigest(t, "ComputeDigest", got, v.Digest, err)
	})
	checkProjectImage := checkCompat(func(t *testing.T, _ string, v domain.ProjectImage) {
		if v.Environment != nil {
			if envDigest, err := v.Environment.Digest(); err != nil || envDigest == "" {
				t.Fatalf("Environment.Digest() = %q, %v", envDigest, err)
			}
		}
		got, err := v.ComputeID()
		checkDigest(t, "ComputeID", got, v.ID, err)
	})
	checkStageInputSnapshot := checkCompat(func(t *testing.T, _ string, v domain.StageInputSnapshot) {
		got, err := v.ComputeID()
		checkDigest(t, "ComputeID", got, v.ID, err)
	})
	checkTaskLine := checkCompat(func(t *testing.T, name string, v domain.TaskLine) {
		got, err := v.ComputeID()
		checkDigest(t, "ComputeID", got, v.ID, err)
		checkMarshalRoundTrip(t, name, v)
	})
	checkTaskLineChange := checkCompat(func(t *testing.T, name string, v domain.TaskLineChange) {
		got, err := v.ComputeID()
		checkDigest(t, "ComputeID", got, v.ID, err)
		checkMarshalRoundTrip(t, name, v)
	})
	checkTrustProfile := checkCompat(func(t *testing.T, _ string, v domain.AutomationTrustProfile) {
		got, err := v.ComputeDigest()
		checkDigest(t, "ComputeDigest", got, v.ProfileDigest, err)
	})
	checkPublicationSuccessor := checkDecodedCompat(compactThen(domain.DecodePublicationSuccessor), func(t *testing.T, name string, v domain.PublicationSuccessor) {
		checkMarshalRoundTrip(t, name, v)
	})
	checkAttentionItemRoundTrip := checkCompat(func(t *testing.T, name string, v domain.AttentionItem) {
		checkMarshalRoundTrip(t, name, v)
	})
	checkTaskCancellation := checkCompat(func(t *testing.T, _ string, v domain.TaskCancellation) {
		checkDigest(t, "Target.Digest", v.Target.Digest(v.SyncEpoch), v.TargetDigest, nil)
	})
	checkCandidateAuthorization := checkCompat(func(t *testing.T, _ string, v domain.CandidateAuthorization) {
		got, err := v.ComputeID()
		checkDigest(t, "ComputeID", got, v.ID, err)
	})
	checkDriftAudit := checkDecodedCompat(domain.DecodeDriftAudit, func(t *testing.T, _ string, v domain.DriftAudit) {
		got, err := v.ComputeDigest()
		checkDigest(t, "ComputeDigest", got, v.Digest, err)
	})
	checkOperatorFeedbackIntent := checkDecodedCompat(compactThen(domain.DecodeOperatorFeedbackInvocationIntent), func(t *testing.T, name string, v domain.OperatorFeedbackInvocationIntent) {
		checkMarshalRoundTrip(t, name, v)
	})
	checkImageUpkeepRefusal := checkCompat(func(t *testing.T, _ string, v domain.ImageUpkeepRefusal) {
		got, err := v.ComputeID()
		checkDigest(t, "ComputeID", got, v.ID, err)
	})

	cases := []struct {
		fixture string
		run     func(*testing.T, string)
	}{
		{
			fixture: "adapter_conformance.golden",
			run: checkCompat(func(t *testing.T, name string, v domain.AdapterConformance) {
				if v.RunnerClass != domain.BackendCordonedHostProcess || v.Launch == nil {
					t.Fatalf("record = %+v, want a cordoned record that names its launch", v)
				}
				checkMarshalRoundTrip(t, name, v)
			}),
		},
		{
			fixture: "admitted_agent_base.golden",
			run: checkCompat(func(t *testing.T, _ string, v domain.AdmittedAgentBase) {
				got, err := v.ComputeID()
				checkDigest(t, "ComputeID", got, v.ID, err)
			}),
		},
		{
			fixture: "route_fragment.golden",
			run: checkDecodedCompat(domain.DecodeRouteFragment, func(t *testing.T, _ string, v domain.RouteFragment) {
				got, err := v.ComputeDigest()
				checkDigest(t, "ComputeDigest", got, v.Digest, err)
			}),
		},
		{
			fixture: "adapter_fragment.golden",
			run: checkDecodedCompat(domain.DecodeAdapterFragment, func(t *testing.T, _ string, v domain.AdapterFragment) {
				got, err := v.ComputeDigest()
				checkDigest(t, "ComputeDigest", got, v.Digest, err)
			}),
		},
		{
			fixture: "agent_selection.golden",
			run: checkCompat(func(t *testing.T, _ string, v domain.AgentSelection) {
				got, err := v.ComputeDigest()
				checkDigest(t, "ComputeDigest", got, v.Digest, err)
			}),
		},
		{fixture: "alternate_agent_retry.golden", run: checkAlternateAgentRetry},
		{fixture: "alternate_agent_retry_parked_move.golden", run: checkAlternateAgentRetry},
		{fixture: "alternate_agent_retry_v1.golden", run: checkAlternateAgentRetry},
		{fixture: "alternate_agent_retry_parked_move_v1.golden", run: checkAlternateAgentRetry},
		{
			fixture: "agent_claim_text.golden",
			run: checkCompat(func(t *testing.T, _ string, v domain.AgentClaim) {
				if v.Text == nil {
					t.Fatal("Text is nil")
				}
				checkDigest(t, "Text.ComputeDigest", v.Text.ComputeDigest(), v.Digest, nil)
			}),
		},
		{
			fixture: "attention_item_agent_question.golden",
			run: checkCompat(func(t *testing.T, _ string, v domain.AttentionItem) {
				if v.AgentQuestion == nil {
					t.Fatal("AgentQuestion is nil")
				}
				got, err := v.AgentQuestion.ComputeDigest()
				checkDigest(t, "AgentQuestion.ComputeDigest", got, v.AgentClaims[0].Digest, err)
			}),
		},
		{fixture: "attention_item.golden", run: checkAttentionItemRoundTrip},
		{fixture: "attention_item_finding_adjudication.golden", run: checkAttentionItemRoundTrip},
		{fixture: "attention_item_execution_failure_alternate_agents.golden", run: checkAttentionItemRoundTrip},
		{fixture: "attention_item_execution_failure_admitted.golden", run: checkAttentionItemRoundTrip},
		{fixture: "attention_item_superseded.golden", run: checkAttentionItemRoundTrip},
		{fixture: "attention_item_host_loss.golden", run: checkAttentionItemRoundTrip},
		{fixture: "attention_item_conclusion_adjudicated.golden", run: checkAttentionItemRoundTrip},
		{fixture: "attention_item_codex_reenrollment.golden", run: checkAttentionItemRoundTrip},
		{fixture: "attention_item_review_configuration.golden", run: checkAttentionItemRoundTrip},
		{fixture: "attention_item_review_recovery.golden", run: checkAttentionItemRoundTrip},
		{fixture: "attention_item_required_check.golden", run: checkAttentionItemRoundTrip},
		{fixture: "attention_item_conclusion_superseded.golden", run: checkAttentionItemRoundTrip},
		{fixture: "attention_item_review_diminishing_drift_converged.golden", run: checkAttentionItemRoundTrip},
		{fixture: "attention_item_readiness_degraded.golden", run: checkAttentionItemRoundTrip},
		{
			fixture: "attention_item_spec_revision.golden",
			run: checkCompat(func(t *testing.T, _ string, v domain.AttentionItem) {
				if v.SpecRevision == nil {
					t.Fatal("SpecRevision is nil")
				}
				if v.SpecRevision.AddressalsDigest == "" {
					t.Fatal("SpecRevision.AddressalsDigest is empty")
				}
			}),
		},
		{fixture: "candidate_authorization.golden", run: checkCandidateAuthorization},
		{fixture: "candidate_authorization_blocked.golden", run: checkCandidateAuthorization},
		{
			fixture: "capability_manifest.golden",
			run: checkDecodedCompat(domain.DecodeCapabilityManifest, func(t *testing.T, _ string, v domain.CapabilityManifest) {
				got, err := v.ComputeDigest()
				checkDigest(t, "ComputeDigest", got, v.Digest, err)
			}),
		},
		{
			fixture: "client_capability_contract.golden",
			run: checkCompat(func(t *testing.T, _ string, v domain.ClientCapabilityContract) {
				got, err := v.ComputeDigest()
				checkDigest(t, "ComputeDigest", got, v.Digest, err)
			}),
		},
		{
			fixture: "conversation.golden",
			run: checkCompat(func(t *testing.T, name string, v domain.Conversation) {
				if _, _, err := v.PrefixContent(len(v.Messages)); err != nil {
					t.Fatalf("PrefixContent: %v", err)
				}
				checkMarshalRoundTrip(t, name, v)
			}),
		},
		{
			fixture: "decision_action_surface.golden",
			run: checkCompat(func(t *testing.T, _ string, v domain.DecisionActionSurface) {
				got, err := v.ComputeDigest()
				checkDigest(t, "ComputeDigest", got, v.Digest, err)
			}),
		},
		{
			fixture: "decision_surface.golden",
			run: checkCompat(func(t *testing.T, _ string, v domain.DecisionSurface) {
				got, err := v.ComputeDigest()
				checkDigest(t, "ComputeDigest", got, v.Digest, err)
			}),
		},
		{fixture: "drift_audit_converged.golden", run: checkDriftAudit},
		{fixture: "drift_audit_over_hardened.golden", run: checkDriftAudit},
		{fixture: "duplicate_search_new.golden", run: checkDuplicateSearch},
		{fixture: "duplicate_search_empty.golden", run: checkDuplicateSearch},
		{fixture: "effect_proposal.golden", run: checkEffectProposal},
		{fixture: "effect_proposal_closure_fallback.golden", run: checkEffectProposal},
		{fixture: "effect_proposal_closure_verified.golden", run: checkEffectProposal},
		{fixture: "effect_proposal_filing_deferred.golden", run: checkEffectProposal},
		{fixture: "effect_proposal_filing_kind.golden", run: checkEffectProposal},
		{fixture: "effect_proposal_filing_separate_work.golden", run: checkEffectProposal},
		{fixture: "effect_proposal_image_policy_adoption.golden", run: checkEffectProposal},
		{fixture: "effect_proposal_issue_comment.golden", run: checkEffectProposal},
		{fixture: "execution_admission_v1.golden", run: checkExecutionAdmission},
		{fixture: "execution_admission.golden", run: checkExecutionAdmission},
		{fixture: "execution_admission_waived.golden", run: checkExecutionAdmission},
		{fixture: "execution_admission_task_line.golden", run: checkExecutionAdmission},
		{fixture: "execution_admission_task_line_pre_selection.golden", run: checkExecutionAdmission},
		{fixture: "execution_admission_capability_manifest.golden", run: checkExecutionAdmission},
		{fixture: "execution_admission_no_hydration.golden", run: checkExecutionAdmission},
		{fixture: "execution_admission_settings_revisions.golden", run: checkExecutionAdmission},
		{fixture: "execution_admission_recipe_binding.golden", run: checkExecutionAdmission},
		{fixture: "execution_admission_execution_host.golden", run: checkExecutionAdmission},
		{fixture: "execution_admission_uncordoned.golden", run: checkExecutionAdmission},
		{fixture: "execution_admission_execution_mode.golden", run: checkExecutionAdmission},
		{fixture: "execution_admission_recorded_facts.golden", run: checkExecutionAdmission},
		{fixture: "execution_admission_cli_held.golden", run: checkExecutionAdmission},
		{
			fixture: "finding_external.golden",
			run: checkCompat(func(t *testing.T, _ string, v domain.Finding) {
				if v.External == nil {
					t.Fatal("External is nil")
				}
			}),
		},
		{
			fixture: "finding_adjudication.golden",
			run: checkDecodedCompat(domain.DecodeFindingAdjudication, func(t *testing.T, name string, v domain.FindingAdjudication) {
				if v.DecisionSurfaceDigest != "" {
					t.Fatalf("DecisionSurfaceDigest = %q, want empty", v.DecisionSurfaceDigest)
				}
				got, err := v.ComputeDigest()
				checkDigest(t, "ComputeDigest", got, v.Digest, err)
				checkMarshalRoundTrip(t, name, v)
			}),
		},
		{
			fixture: "finding_adjudication_successor.golden",
			run: checkDecodedCompat(domain.DecodeFindingAdjudication, func(t *testing.T, name string, v domain.FindingAdjudication) {
				if v.DecisionSurfaceDigest != "" {
					t.Fatalf("DecisionSurfaceDigest = %q, want empty", v.DecisionSurfaceDigest)
				}
				got, err := v.ComputeDigest()
				checkDigest(t, "ComputeDigest", got, v.Digest, err)
				checkMarshalRoundTrip(t, name, v)
			}),
		},
		{
			fixture: "finding_adjudication_committed.golden",
			run: checkDecodedCompat(domain.DecodeFindingAdjudication, func(t *testing.T, name string, v domain.FindingAdjudication) {
				if v.DecisionSurfaceDigest == "" {
					t.Fatal("DecisionSurfaceDigest is empty")
				}
				got, err := v.ComputeDigest()
				checkDigest(t, "ComputeDigest", got, v.Digest, err)
				checkMarshalRoundTrip(t, name, v)
			}),
		},
		{
			fixture: "finding_adjudication_successor_committed.golden",
			run: checkDecodedCompat(domain.DecodeFindingAdjudication, func(t *testing.T, name string, v domain.FindingAdjudication) {
				if v.PredecessorDigest == nil || v.DecisionSurfaceDigest == "" {
					t.Fatalf("PredecessorDigest = %v, DecisionSurfaceDigest = %q, want both set", v.PredecessorDigest, v.DecisionSurfaceDigest)
				}
				got, err := v.ComputeDigest()
				checkDigest(t, "ComputeDigest", got, v.Digest, err)
				checkMarshalRoundTrip(t, name, v)
			}),
		},
		{
			fixture: "finding_adjudication_human.golden",
			run: checkDecodedCompat(domain.DecodeFindingAdjudication, func(t *testing.T, name string, v domain.FindingAdjudication) {
				if v.Decision == nil {
					t.Fatal("Decision is nil")
				}
				got, err := v.ComputeDigest()
				checkDigest(t, "ComputeDigest", got, v.Digest, err)
				checkMarshalRoundTrip(t, name, v)
			}),
		},
		{
			fixture: "finding_adjudication_entry_model_demoted.golden",
			run: checkCompat(func(t *testing.T, name string, v domain.FindingAdjudicationEntry) {
				if v.ProposedRoute == nil {
					t.Fatal("ProposedRoute is nil")
				}
				checkMarshalRoundTrip(t, name, v)
			}),
		},
		{
			fixture: "intake_occurrence_admitted.golden",
			run: checkCompat(func(t *testing.T, name string, v domain.IntakeOccurrence) {
				if v.Admission == nil || v.Admission.AdmissionKey != v.ProposalAdmissionKey() {
					t.Fatalf("Admission = %+v, want key %+v", v.Admission, v.ProposalAdmissionKey())
				}
				checkMarshalRoundTrip(t, name, v)
			}),
		},
		{
			fixture: "intake_occurrence_released.golden",
			run: checkCompat(func(t *testing.T, name string, v domain.IntakeOccurrence) {
				if v.State != domain.IntakeOccurrenceReleased || v.Supersession == nil ||
					v.Supersession.Reason != domain.IntakeSupersededTaskDeleted {
					t.Fatalf("occurrence = %+v, want released with a task_deleted supersession", v)
				}
				checkMarshalRoundTrip(t, name, v)
			}),
		},
		{
			fixture: "image_policy_adoption.golden",
			run: checkCompat(func(t *testing.T, _ string, v domain.ImagePolicyAdoption) {
				got, err := v.ComputeID()
				checkDigest(t, "ComputeID", got, v.ID, err)
			}),
		},
		{fixture: "image_upkeep_refusal.golden", run: checkImageUpkeepRefusal},
		{fixture: "image_upkeep_refusal_host_fault.golden", run: checkImageUpkeepRefusal},
		{
			fixture: "launch_spec.golden",
			run: checkDecodedCompat(domain.DecodeLaunchSpec, func(t *testing.T, _ string, v domain.LaunchSpec) {
				got, err := v.ComputeDigest()
				checkDigest(t, "ComputeDigest", got, v.Digest, err)
			}),
		},
		{
			fixture: "call_launch.golden",
			run: checkCompat(func(t *testing.T, _ string, v domain.CallLaunch) {
				got, err := v.ComputeDigest()
				checkDigest(t, "ComputeDigest", got, v.Digest, err)
			}),
		},
		{
			fixture: "resolved_policy.golden",
			run: checkCompat(func(t *testing.T, _ string, v domain.ResolvedPolicy) {
				got, err := v.ComputeDigest()
				checkDigest(t, "ComputeDigest", got, v.Digest, err)
			}),
		},
		{fixture: "project_image.golden", run: checkProjectImage},
		{fixture: "project_image_environment.golden", run: checkProjectImage},
		{fixture: "project_image_go_environment.golden", run: checkProjectImage},
		{fixture: "project_image_swift_environment.golden", run: checkProjectImage},
		{fixture: "project_image_go_swift_environment.golden", run: checkProjectImage},
		{fixture: "publication_authoring.golden", run: checkPublicationAuthoring},
		{fixture: "publication_authoring_with_notes.golden", run: checkPublicationAuthoring},
		{
			fixture: "requirement_resolution.golden",
			run:     checkCompat[domain.RequirementResolution](nil),
		},
		{
			fixture: "check_proof.golden",
			run:     checkCompat[domain.CheckProof](nil),
		},
		{
			fixture: "check_proof_prospective_merge.golden",
			run: checkCompat(func(t *testing.T, _ string, v domain.CheckProof) {
				if v.MergeSHA == "" {
					t.Fatal("MergeSHA is empty")
				}
			}),
		},
		{
			fixture: "waiver_lifecycle_event.golden",
			run:     checkCompat[domain.WaiverLifecycleEvent](nil),
		},
		{
			fixture: "recommendation_source_record.golden",
			run: checkCompat(func(t *testing.T, _ string, v domain.RecommendationSourceRecord) {
				got, err := v.ComputeDigest()
				checkDigest(t, "ComputeDigest", got, v.Digest, err)
			}),
		},
		{
			fixture: "shadow_review_configuration_approval.golden",
			run: checkCompat(func(t *testing.T, _ string, v domain.ShadowReviewConfigurationApproval) {
				got, err := v.ComputeDigest()
				checkDigest(t, "ComputeDigest", got, v.ApprovalDigest, err)
			}),
		},
		{fixture: "stage_input_snapshot_v1.golden", run: checkStageInputSnapshot},
		{fixture: "stage_input_snapshot.golden", run: checkStageInputSnapshot},
		{fixture: "stage_input_snapshot_attachments.golden", run: checkStageInputSnapshot},
		{fixture: "task_cancellation_requested.golden", run: checkTaskCancellation},
		{fixture: "task_cancellation_confirmed.golden", run: checkTaskCancellation},
		{fixture: "task_line.golden", run: checkTaskLine},
		{fixture: "task_line_router_drain_first_v1.golden", run: checkTaskLine},
		{fixture: "task_line_router_policy_order_v1.golden", run: checkTaskLine},
		{fixture: "task_line_router_soonest_reset_v1.golden", run: checkTaskLine},
		{fixture: "task_line_alternate_agent_move_v1.golden", run: checkTaskLine},
		{fixture: "task_line_cleared_v1.golden", run: checkTaskLine},
		{fixture: "task_line_v2.golden", run: checkTaskLine},
		{fixture: "task_line_router_policy_order.golden", run: checkTaskLine},
		{fixture: "task_line_cleared.golden", run: checkTaskLine},
		{fixture: "task_line_change.golden", run: checkTaskLineChange},
		{fixture: "task_line_change_clear.golden", run: checkTaskLineChange},
		{fixture: "task_line_change_v2.golden", run: checkTaskLineChange},
		{fixture: "task_line_change_v2_clear.golden", run: checkTaskLineChange},
		{fixture: "trust_profile.golden", run: checkTrustProfile},
		{fixture: "trust_profile_issue_comment_workflows.golden", run: checkTrustProfile},
		{fixture: "trust_profile_issue_workflows.golden", run: checkTrustProfile},
		{fixture: "trust_profile_external_reviewers.golden", run: checkTrustProfile},
		{
			fixture: "agent_invocation.golden",
			run: checkCompat(func(t *testing.T, _ string, v domain.AgentInvocation) {
				got, err := v.ComputeInputDigest()
				checkDigest(t, "ComputeInputDigest", got,
					"sha256:a7a21811f1f445c0a12e0e355927b49b04789945e321774a71bb84906e52a098", err)
			}),
		},
		{
			fixture: "agent_invocation_artifact_bound.golden",
			run: checkCompat(func(t *testing.T, _ string, v domain.AgentInvocation) {
				got, err := v.ComputeInputDigest()
				checkDigest(t, "ComputeInputDigest", got,
					"sha256:282999beb29d7400d2fe1c1e2602bbb2ac2e293b66bd1ba275463ae1491ed03d", err)
			}),
		},
		{
			fixture: "registry_set.golden",
			run: func(t *testing.T, name string) {
				wrapper := decodeStrictFixture[registrySetWrapper](t, name)
				if err := wrapper.RegistrySet.Validate(); err != nil {
					t.Fatalf("RegistrySet.Validate(): %v", err)
				}
				got, err := wrapper.RegistrySet.Digest()
				checkDigest(t, "RegistrySet.Digest", got, wrapper.Digest, err)
			},
		},
		{
			fixture: "required-check-failure-v1.golden",
			run: func(t *testing.T, name string) {
				var compact bytes.Buffer
				if err := json.Compact(&compact, readCompatFixture(t, name)); err != nil {
					t.Fatalf("compact %s: %v", name, err)
				}
				v, err := domain.DecodeRequiredCheckFailure(compact.Bytes())
				if err != nil {
					t.Fatalf("DecodeRequiredCheckFailure(%s): %v", name, err)
				}
				if err := v.Validate(); err != nil {
					t.Fatalf("Validate(): %v", err)
				}
				_, got, err := v.Encode()
				checkDigest(t, "Encode", got,
					"sha256:9cf8dec0dcd9f9a6d07a1486d8a68fc87d3c94be558c18763af87a036d0ef48c", err)
			},
		},
		{fixture: "publication-successor-v1.golden", run: checkPublicationSuccessor},
		{fixture: "publication-successor-v2.golden", run: checkPublicationSuccessor},
		{fixture: "publication-successor-v3.golden", run: checkPublicationSuccessor},
		{fixture: "publication-successor-v4.golden", run: checkPublicationSuccessor},
		{fixture: "publication-successor-v7.golden", run: checkPublicationSuccessor},
		{fixture: "publication-successor-v8.golden", run: checkPublicationSuccessor},
		{fixture: "publication-successor-v9.golden", run: checkPublicationSuccessor},
		{fixture: "operator_feedback_invocation_intent.golden", run: checkOperatorFeedbackIntent},
		{fixture: "operator_feedback_invocation_intent_with_heads.golden", run: checkOperatorFeedbackIntent},
		{
			fixture: "blocked_outcome.golden",
			run: checkDecodedCompat(compactThen(domain.DecodeBlockedOutcome), func(t *testing.T, name string, v domain.BlockedOutcome) {
				checkMarshalRoundTrip(t, name, v)
			}),
		},
		{
			fixture: "scope_conflict.golden",
			run: checkDecodedCompat(compactThen(domain.DecodeScopeConflict), func(t *testing.T, name string, v domain.ScopeConflict) {
				checkMarshalRoundTrip(t, name, v)
			}),
		},
		{
			fixture: "workflow_policy_revision_general.golden",
			run: checkCompat(func(t *testing.T, _ string, v domain.WorkflowPolicyRevision) {
				checkDigest(t, "Digest", v.Digest(),
					"sha256:4e2c267e64f2603c3b859b9fd09ab694a0b9be3c553c8e2e998468074044dd7e", nil)
			}),
		},
		{
			fixture: "workflow_policy_revision_project_clear.golden",
			run: checkCompat(func(t *testing.T, _ string, v domain.WorkflowPolicyRevision) {
				checkDigest(t, "Digest", v.Digest(),
					"sha256:da9c2a381cc2e47d5210e19e32a489c36275aa1ad41d2acef9d6ca6f628461da", nil)
			}),
		},
	}

	for _, tc := range cases {
		t.Run(tc.fixture, func(t *testing.T) {
			t.Parallel()
			tc.run(t, tc.fixture)
		})
	}
}
