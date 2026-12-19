package signet_test

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/domain/domaintest"
	"github.com/freeside-ai/freeside/daemon/internal/fakepublication"
	"github.com/freeside-ai/freeside/daemon/internal/publicationrecord"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

const (
	corpusRepositoryID = int64(424242)
	corpusBaseSHA      = "deadbeef"
)

type corpusFixture struct {
	store   *store.Store
	service *signet.Service
	at      time.Time
	path    string
}

func newCorpusFixture(t *testing.T, opts ...signet.Option) corpusFixture {
	t.Helper()
	path := t.TempDir() + "/corpus.db"
	s := storetest.Open(t, path, store.Options{
		AdmissionFloors: map[domain.OperatingMode]domain.CapabilitySnapshot{
			domain.ModeAttendedDev: domain.NewCapabilitySnapshot(domain.CapPostExitExport),
		},
		ApprovedCredentialModes: []domain.CredentialMode{domain.CredentialSubscriptionContained},
	})
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	at := time.Date(2026, 8, 12, 12, 0, 0, 0, time.UTC)
	readAt := at.Add(time.Hour)
	svc := signet.NewService(s, append([]signet.Option{
		signet.WithClock(func() time.Time { return readAt }),
	}, opts...)...)
	return corpusFixture{store: s, service: svc, at: at, path: path}
}

func (f corpusFixture) read(ctx context.Context, runID domain.RunID) error {
	if _, err := f.service.GetRunTimeline(ctx, runID); err != nil {
		return err
	}
	if _, err := f.service.GetRun(ctx, runID); err != nil {
		return err
	}
	if _, err := f.service.ListRuns(ctx); err != nil {
		return err
	}
	return nil
}

func (f corpusFixture) mustWrite(t *testing.T, mutate func(tx *store.WriteTx) error) {
	t.Helper()
	if err := f.store.Write(context.Background(), mutate); err != nil {
		t.Fatalf("write: %v", err)
	}
}

func (f corpusFixture) mustWriteInternal(t *testing.T, mutate func(tx *store.InternalTx) error) {
	t.Helper()
	if err := f.store.WriteInternal(context.Background(), mutate); err != nil {
		t.Fatalf("write internal: %v", err)
	}
}

func (f corpusFixture) seedPublicationReevaluationAuthority(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	profile := trustTestProfile(t, "owner/repo", corpusRepositoryID, "sha256:corpus-publication-reevaluation")
	project, err := domain.NewProject("proj-1", profile.Repo, profile.RepositoryID)
	if err != nil {
		t.Fatal(err)
	}
	f.mustWriteInternal(t, func(tx *store.InternalTx) error {
		if err := tx.RegisterProject(ctx, project); err != nil {
			return err
		}
		return tx.RecordTrustProfile(ctx, profile, f.at)
	})
}

func corpusRun(runID domain.RunID, attempts ...domain.Attempt) domain.Run {
	stage := domain.Stage{
		ID: domain.StageID("stage-" + string(runID)), RunID: runID, Name: "implementation",
		Attempts: attempts,
	}
	return domain.Run{
		ID: runID, ProjectID: "proj-1", SpecDigest: "sha256:spec", PolicyDigest: "sha256:policy",
		Stages: []domain.Stage{stage},
	}
}

func corpusAttempt(runID domain.RunID, invocation domain.InvocationID) domain.Attempt {
	return domain.Attempt{
		ID: domain.AttemptID("attempt-" + string(invocation)), StageID: domain.StageID("stage-" + string(runID)),
		Number: 1, InvocationID: invocation,
	}
}

func (f corpusFixture) seedAuthIdentity(t *testing.T) {
	t.Helper()
	f.mustWrite(t, func(tx *store.WriteTx) error {
		return tx.RecordAuthIdentity(context.Background(), domain.AuthIdentity{
			ID: "auth-1", Provider: "claude", AuthStoreMutationLease: true,
			Interim: domain.InterimClientFacts{AuthStoreVolume: "provider-cred", RefreshStrategy: domain.RefreshOnDemand},
		}, f.at)
	})
}

func (f corpusFixture) seedAdmission(
	t *testing.T, runID domain.RunID, stageID domain.StageID, attemptID domain.AttemptID, invocation domain.InvocationID,
) domain.ExecutionAdmission {
	t.Helper()
	return f.seedAdmissionWithPolicy(t, runID, stageID, attemptID, invocation, "sha256:policy")
}

func (f corpusFixture) seedAdmissionWithPolicy(
	t *testing.T, runID domain.RunID, stageID domain.StageID, attemptID domain.AttemptID,
	invocation domain.InvocationID, policyDigest domain.Digest,
) domain.ExecutionAdmission {
	t.Helper()
	input := corpusAdmissionInput(runID, stageID, attemptID, invocation, f.at)
	input.PolicyDigest = policyDigest
	admission, err := domain.NewExecutionAdmission(input)
	if err != nil {
		t.Fatalf("NewExecutionAdmission: %v", err)
	}
	f.mustWrite(t, func(tx *store.WriteTx) error {
		return tx.RecordExecutionAdmission(context.Background(), admission)
	})
	return admission
}

func corpusAdmissionInput(
	runID domain.RunID, stageID domain.StageID, attemptID domain.AttemptID, invocation domain.InvocationID,
	at time.Time,
) domain.ExecutionAdmissionInput {
	identityID := domain.AuthIdentityID("auth-1")
	return domain.ExecutionAdmissionInput{
		InvocationID: invocation, RunID: runID, StageID: stageID, AttemptID: attemptID,
		Backend:        "fresh_vm_read_only_volume_handoff",
		Capabilities:   domain.NewCapabilitySnapshot(domain.CapPostExitExport),
		OperatingMode:  domain.ModeAttendedDev,
		CredentialMode: domain.CredentialSubscriptionContained,
		EgressProfile:  domain.EgressProviderOnly,
		ImageRef:       new(domain.ImageRef("ghcr.io/freeside-ai/agent@sha256:" + strings.Repeat("ab", 32))),
		SpecDigest:     "sha256:spec", PolicyDigest: "sha256:policy", InputDigest: "sha256:input",
		Base: domain.BaseRevision{
			Repo: "owner/repo", RepositoryID: corpusRepositoryID, BaseRef: "refs/heads/main", BaseSHA: corpusBaseSHA,
		},
		Workspace: "ws-1", AuthIdentityID: &identityID,
		AdmittedAt: at,
	}
}

func (f corpusFixture) seedExport(t *testing.T, admission domain.ExecutionAdmission) {
	t.Helper()
	export, err := domain.NewExecutionExport(domain.ExecutionExportInput{
		InvocationID: admission.InvocationID, AdmissionID: admission.ID,
		ObservedBaseSHA: admission.Base.BaseSHA, HeadSHA: "cafebabe",
		ManifestDigest: "sha256:manifest", RecordedAt: admission.AdmittedAt.Add(time.Hour),
	})
	if err != nil {
		t.Fatalf("NewExecutionExport: %v", err)
	}
	f.mustWrite(t, func(tx *store.WriteTx) error {
		return tx.RecordExecutionExportRecord(context.Background(), export)
	})
}

func (f corpusFixture) seedOutcome(
	t *testing.T, admission domain.ExecutionAdmission, status domain.ExecutionOutcomeStatus,
) {
	t.Helper()
	summary := "attempt did not converge"
	if status == domain.ExecutionOutcomeLost {
		summary = ""
	}
	f.mustWrite(t, func(tx *store.WriteTx) error {
		return tx.RecordExecutionOutcome(context.Background(), domain.ExecutionOutcome{
			InvocationID: admission.InvocationID, AdmissionID: admission.ID,
			Status: status, Summary: summary,
			Cause:      domain.CanonicalFailureCause(status, ""),
			RecordedAt: admission.AdmittedAt.Add(time.Hour),
		})
	})
}

func (f corpusFixture) appendMilestone(t *testing.T, milestone domain.RunMilestone) {
	t.Helper()
	f.mustWrite(t, func(tx *store.WriteTx) error {
		return tx.AppendRunMilestone(context.Background(), milestone)
	})
}

func (f corpusFixture) observe(t *testing.T, observation domain.InvocationObservation) {
	t.Helper()
	f.mustWrite(t, func(tx *store.WriteTx) error {
		return tx.RecordInvocationObservation(context.Background(), observation)
	})
}

func (f corpusFixture) seedItem(t *testing.T, item domain.AttentionItem) {
	t.Helper()
	f.mustWrite(t, func(tx *store.WriteTx) error {
		return tx.PutAttentionItem(context.Background(), item)
	})
}

func ptr[T any](v T) *T { return &v }

func jsonMarshal(v any) ([]byte, error) { return json.Marshal(v) }

func productionIntentPayload(invocation domain.InvocationID, runID domain.RunID, stageID domain.StageID) []byte {
	return []byte(fmt.Sprintf(`{"invocation_id":%q,"run_id":%q,"stage_id":%q}`, invocation, runID, stageID))
}

func corpusStageID(runID domain.RunID) domain.StageID {
	return domain.StageID("stage-" + string(runID))
}

func publicationInvocation(runID domain.RunID) domain.InvocationID {
	return domain.InvocationID("publish-production-" + string(runID))
}

func (f corpusFixture) readyItem(runID domain.RunID) (domain.AttentionItem, error) {
	return domain.NewAttentionItem(domain.AttentionItemInput{
		ID: domain.ProductionReadyItemID(runID), ProjectID: "proj-1",
		Subject: domain.Subject{Type: domain.SubjectRun, ID: domain.SubjectID(runID), RunID: &runID},
		Type:    domain.AttentionReadyForFinalReview, Priority: domain.PriorityNormal,
		Reason:            "checks are green and the diff is ready",
		RequestedDecision: []domain.Action{domain.ActionOpenPR, domain.ActionStop, domain.ActionDismiss},
		PRHeadSHA:         "cafebabe", PRReference: &domain.PRReference{Repo: "owner/repo", Number: 123},
		ItemVersion: 1, InterruptionClass: domain.InterruptionPlannedGate, Status: domain.StatusOpen,
	}, nil)
}

var corpusPublicationIdentity = domain.Digest("sha256:" + strings.Repeat("a", 64))

func (f corpusFixture) seedReadyBinding(
	t *testing.T, runID domain.RunID, producing, publication domain.InvocationID,
) {
	t.Helper()
	ctx := context.Background()
	identity := corpusPublicationIdentity
	intent := publicationrecord.Intent{
		FormatVersion: publicationrecord.IntentFormatCurrent,
		Identity:      identity, InvocationID: publication,
		Branch: publicationrecord.BranchName(identity),
		Repo:   "owner/repo", BaseRef: "refs/heads/main", SourceHeadSHA: "cafebabe",
		AuthorizationID:       domain.Digest("sha256:" + strings.Repeat("c", 64)),
		ProducingInvocationID: producing, ReservationRunID: runID,
	}
	intentPayload, err := intent.Encode()
	if err != nil {
		t.Fatalf("encode publication intent: %v", err)
	}
	outcome := publicationrecord.Outcome{
		Identity: identity, Repo: "owner/repo", BaseRef: "refs/heads/main", HeadSHA: "cafebabe",
		Branch: publicationrecord.BranchName(identity), PRNumber: 123, EvidenceEligible: true,
	}
	outcomePayload, err := jsonMarshal(outcome)
	if err != nil {
		t.Fatalf("encode publication outcome: %v", err)
	}
	intentKey := "publish/" + string(publication) + "/publish.publication"
	f.mustWrite(t, func(tx *store.WriteTx) error {
		if _, _, err := tx.EnqueueOutbox(ctx, intentKey, "publish.publication", intentPayload); err != nil {
			return err
		}
		if err := tx.MarkOutboxDispatched(ctx, intentKey); err != nil {
			return err
		}
		if _, _, err := tx.RecordInbox(ctx, "publish.outcome/"+string(identity), "publish.outcome", outcomePayload); err != nil {
			return err
		}
		return tx.RecordReadyItemPRBinding(ctx, domain.ReadyItemPRBinding{
			ItemID: domain.ProductionReadyItemID(runID), RunID: runID,
			ProducingInvocationID:   producing,
			PublicationInvocationID: publication,
			PublicationIdentity:     identity,
			Repo:                    "owner/repo", RepositoryID: corpusRepositoryID, PRNumber: 123,
			BaseRef: "refs/heads/main", HeadSHA: "cafebabe", RecordedAt: f.at.Add(time.Hour),
		})
	})
}

func blockedItem(runID domain.RunID, reason string, actions []domain.Action) (domain.AttentionItem, error) {
	return domain.NewAttentionItem(domain.AttentionItemInput{
		ID: domain.ProductionBlockedItemID(runID), ProjectID: "proj-1",
		Subject: domain.Subject{Type: domain.SubjectRun, ID: domain.SubjectID(runID), RunID: &runID},
		Type:    domain.AttentionPublishBlocked, Priority: domain.PriorityHigh,
		Reason:            reason,
		RequestedDecision: actions,
		ItemVersion:       1, InterruptionClass: domain.InterruptionExceptional, Status: domain.StatusOpen,
	}, nil)
}

func (f corpusFixture) resolvePublicationBlockByRerun(
	t *testing.T, item domain.AttentionItem, commandID string,
) {
	t.Helper()
	ctx := context.Background()
	f.seedItem(t, item)
	deviceID := domain.DeviceID("device-" + commandID)
	f.mustWrite(t, func(tx *store.WriteTx) error {
		return tx.PutDevice(ctx, domain.Device{
			ID: deviceID, DisplayName: "Corpus reevaluation device",
			Status: domain.DeviceActive, PairedAt: f.at,
			Scope: domain.DeviceScopeOperator,
		})
	})
	if _, err := f.service.Submit(ctx, signet.ClientCommand{
		CommandID: commandID, DeviceID: deviceID, ExpectedEntityVersion: 1,
		Payload: signet.DecisionPayload{
			ItemID: item.ID, ItemVersion: item.ItemVersion, PRHeadSHA: item.PRHeadSHA,
			ArtifactDigests: item.ArtifactDigests, Action: domain.ActionRerunTrustEvaluation,
		},
	}); err != nil {
		t.Fatalf("resolve block by rerun: %v", err)
	}
	var request signet.PublicationReevaluationRequest
	requestFound := false
	if err := f.store.Read(ctx, func(tx *store.ReadTx) error {
		entry, err := tx.GetOutbox(ctx, signet.PublicationReevaluationKey(*item.Subject.RunID, commandID))
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		request, err = signet.DecodePublicationReevaluationRequest(entry.Payload)
		requestFound = err == nil
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if !requestFound {
		return
	}
	profile, err := f.storeProfile(ctx, request.TrustProfileDigest)
	if err != nil {
		t.Fatal(err)
	}
	authorization, err := domain.NewCandidateAuthorization(domain.CandidateAuthorizationInput{
		Repo: profile.Repo, BaseSHA: corpusBaseSHA, HeadSHA: item.PRHeadSHA,
		ImportResultDigest:       domain.Digest("sha256:" + strings.Repeat("1", 64)),
		VerificationRecipeDigest: domain.Digest("sha256:" + strings.Repeat("2", 64)),
		EvidenceSnapshotDigest:   domain.Digest("sha256:" + strings.Repeat("3", 64)),
		VerificationOutcome:      domain.VerificationPassed,
		TrustProfileDigest:       request.TrustProfileDigest,
		InvocationID:             domain.InvocationID("reevaluation-checkpoint-" + commandID),
		CreatedAt:                f.at.Add(time.Minute),
	})
	if err != nil {
		t.Fatal(err)
	}
	f.mustWriteInternal(t, func(tx *store.InternalTx) error {
		return tx.RecordCandidateAuthorization(ctx, authorization)
	})
}

func (f corpusFixture) seedPublicationReevaluationCompletion(
	t *testing.T, runID domain.RunID, commandID string,
	outcome signet.PublicationReevaluationOutcome, evidenceItemID domain.ItemID,
) {
	t.Helper()
	f.seedPublicationReevaluationCompletionWithTerminal(t, runID, commandID, outcome, evidenceItemID, "completed", "")
}

func (f corpusFixture) seedPublicationReevaluationCompletionWithTerminal(
	t *testing.T, runID domain.RunID, commandID string,
	outcome signet.PublicationReevaluationOutcome, evidenceItemID domain.ItemID,
	terminalStatus, terminalHeadSHA string,
) {
	t.Helper()
	ctx := context.Background()
	var item domain.AttentionItem
	if err := f.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		item, err = tx.GetAttentionItemRecord(ctx, evidenceItemID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	terminalID := signet.PublicationReevaluationTerminalInvocationID(commandID)
	completion := signet.PublicationReevaluationCompletion{
		RunID: runID, CommandID: commandID,
		IntentKey: signet.PublicationReevaluationKey(runID, commandID), Outcome: outcome,
		PRHeadSHA: item.PRHeadSHA, EvidenceItemID: item.ID,
		EvidenceItemVersion: item.ItemVersion, TerminalInvocationID: terminalID,
	}
	completionPayload, err := signet.EncodePublicationReevaluationCompletion(completion)
	if err != nil {
		t.Fatal(err)
	}
	terminalPayload, err := json.Marshal(struct {
		InvocationID domain.InvocationID `json:"invocation_id"`
		RunID        domain.RunID        `json:"run_id"`
		StageID      domain.StageID      `json:"stage_id"`
		Status       string              `json:"status"`
		HeadSHA      string              `json:"head_sha,omitempty"`
		Artifacts    []domain.Digest     `json:"artifacts,omitempty"`
		Summary      string              `json:"summary,omitempty"`
	}{terminalID, runID, corpusStageID(runID), terminalStatus, cmp.Or(terminalHeadSHA, item.PRHeadSHA), nil, ""})
	if err != nil {
		t.Fatal(err)
	}
	f.mustWrite(t, func(tx *store.WriteTx) error {
		if err := tx.MarkOutboxDispatched(ctx, completion.IntentKey); err != nil {
			return err
		}
		if _, _, err := tx.RecordInbox(ctx, string(terminalID), "production_stage_terminal", terminalPayload); err != nil {
			return err
		}
		_, _, err := tx.RecordDispatchedOutbox(ctx,
			signet.PublicationReevaluationCompletionKey(commandID),
			signet.PublicationReevaluationCompletedKind, completionPayload)
		return err
	})
}

func (f corpusFixture) storeProfile(
	ctx context.Context, digest domain.Digest,
) (domain.AutomationTrustProfile, error) {
	var profile domain.AutomationTrustProfile
	err := f.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		profile, err = tx.GetTrustProfile(ctx, digest)
		return err
	})
	return profile, err
}

func TestRunObservationCorpusValidBaselines(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("run_submitted", func(t *testing.T) {
		f := newCorpusFixture(t)
		runID := domain.RunID("run-submitted")
		invocation := domain.InvocationID("inv-submitted")
		f.mustWrite(t, func(tx *store.WriteTx) error { return tx.PutRun(ctx, corpusRun(runID)) })
		f.mustWriteInternal(t, func(tx *store.InternalTx) error {
			_, _, err := tx.EnqueueOutbox(ctx, string(invocation), string(domain.ProductionInvocationRequestedKind),
				productionIntentPayload(invocation, runID, corpusStageID(runID)))
			return err
		})
		f.appendMilestone(t, domain.RunMilestone{
			RunID: runID, Kind: domain.MilestoneRunSubmitted, InvocationID: &invocation, RecordedAt: f.at,
		})
		if err := f.read(ctx, runID); err != nil {
			t.Fatalf("valid run_submitted baseline: %v", err)
		}
	})

	t.Run("publication_blocked_legacy_stopped", func(t *testing.T) {
		f := newCorpusFixture(t)
		runID := domain.RunID("run-blocked-legacy-stopped")
		attemptInvocation := domain.InvocationID("inv-blocked-legacy-stopped-attempt")
		f.mustWrite(t, func(tx *store.WriteTx) error {
			return tx.PutRun(ctx, corpusRun(runID, corpusAttempt(runID, attemptInvocation)))
		})
		item, err := blockedItem(runID, domain.PublicationBlockTrust,
			[]domain.Action{domain.ActionInspectTrustFailure, domain.ActionStop})
		if err != nil {
			t.Fatal(err)
		}
		item.PRHeadSHA = "cafebabe"
		f.seedItem(t, item)
		deviceID := domain.DeviceID("device-blocked-legacy-stopped")
		f.mustWrite(t, func(tx *store.WriteTx) error {
			return tx.PutDevice(ctx, domain.Device{
				ID: deviceID, DisplayName: "Corpus legacy stop device",
				Status: domain.DeviceActive, PairedAt: f.at,
				Scope: domain.DeviceScopeOperator,
			})
		})
		if _, err := f.service.Submit(ctx, signet.ClientCommand{
			CommandID: "cmd-blocked-legacy-stopped", DeviceID: deviceID,
			ExpectedEntityVersion: int64(item.ItemVersion),
			Payload: signet.DecisionPayload{
				ItemID: item.ID, ItemVersion: item.ItemVersion, PRHeadSHA: item.PRHeadSHA,
				ArtifactDigests: item.ArtifactDigests, Action: domain.ActionStop,
			},
		}); err != nil {
			t.Fatal(err)
		}
		f.appendMilestone(t, domain.RunMilestone{
			RunID: runID, Kind: domain.MilestonePublicationBlocked,
			InvocationID: ptr(publicationInvocation(runID)), Reason: ptr(domain.HoldTrustBlocked),
			RecordedAt: f.at.Add(3 * time.Hour),
		})
		if err := f.read(ctx, runID); err != nil {
			t.Fatalf("valid stopped legacy publication block: %v", err)
		}
		snapshot, err := f.service.GetRun(ctx, runID)
		if err != nil {
			t.Fatal(err)
		}
		if snapshot.Run.Outcome != domain.RunOutcomeBlocked {
			t.Fatalf("stopped legacy block outcome = %q, want blocked", snapshot.Run.Outcome)
		}
	})

	for _, tc := range []struct {
		name    string
		type_   domain.AttentionType
		actions []domain.Action
	}{
		{
			name: "review_dispute", type_: domain.AttentionReviewDispute,
			actions: []domain.Action{
				domain.ActionDiscuss, domain.ActionStop,
			},
		},
	} {
		t.Run("publication_reevaluation_"+tc.name, func(t *testing.T) {
			f := newCorpusFixture(t)
			f.seedPublicationReevaluationAuthority(t)
			runID := domain.RunID("run-reevaluation-" + tc.name)
			attempt := domain.InvocationID("inv-reevaluation-" + tc.name)
			f.mustWrite(t, func(tx *store.WriteTx) error {
				return tx.PutRun(ctx, corpusRun(runID, corpusAttempt(runID, attempt)))
			})
			blocked, err := blockedItem(runID, domain.PublicationBlockTrust, []domain.Action{
				domain.ActionRerunTrustEvaluation, domain.ActionInspectTrustFailure, domain.ActionStop,
			})
			if err != nil {
				t.Fatal(err)
			}
			blocked.PRHeadSHA = "cafebabe"
			commandID := "cmd-reevaluation-" + tc.name
			f.resolvePublicationBlockByRerun(t, blocked, commandID)
			itemRound := 1
			item, err := domain.NewAttentionItem(domain.AttentionItemInput{
				ID:        domain.ItemID(fmt.Sprintf("production-review-%s-%d", runID, itemRound)),
				ProjectID: "proj-1",
				Subject: domain.Subject{
					Type: domain.SubjectRun, ID: domain.SubjectID(runID), RunID: &runID,
				},
				Type: tc.type_, Priority: domain.PriorityNormal,
				Reason: "Review requires operator attention.", RequestedDecision: tc.actions,
				PRHeadSHA: blocked.PRHeadSHA, ItemVersion: 1,
				InterruptionClass: domain.InterruptionPlannedGate, Status: domain.StatusOpen,
			}, nil)
			if err != nil {
				t.Fatal(err)
			}
			f.seedItem(t, item)
			f.seedPublicationReevaluationCompletion(t, runID, commandID,
				signet.PublicationReevaluationReviewEscalated, blocked.ID)
			f.appendMilestone(t, domain.RunMilestone{
				RunID: runID, Kind: domain.MilestonePublicationBlocked,
				InvocationID: ptr(publicationInvocation(runID)), Reason: ptr(domain.HoldTrustBlocked),
				RecordedAt: f.at.Add(3 * time.Hour),
			})
			err = f.read(ctx, runID)
			if err != nil {
				t.Fatalf("valid reevaluation %s escalation: %v", tc.name, err)
			}
			snapshot, err := f.service.GetRun(ctx, runID)
			if err != nil {
				t.Fatal(err)
			}
			if snapshot.Run.Outcome != domain.RunOutcomeBlocked {
				t.Fatalf("reevaluation %s outcome = %q, want blocked",
					tc.name, snapshot.Run.Outcome)
			}
		})
	}

	t.Run("publication_blocked_reevaluated_identity", func(t *testing.T) {
		f := newCorpusFixture(t)
		f.seedPublicationReevaluationAuthority(t)
		runID := domain.RunID("run-blocked-reevaluated")
		attemptInvocation := domain.InvocationID("inv-blocked-reevaluated-attempt")
		f.mustWrite(t, func(tx *store.WriteTx) error {
			return tx.PutRun(ctx, corpusRun(runID, corpusAttempt(runID, attemptInvocation)))
		})
		carrier, err := blockedItem(runID, domain.PublicationBlockTrust, []domain.Action{
			domain.ActionRerunTrustEvaluation, domain.ActionInspectTrustFailure, domain.ActionStop,
		})
		if err != nil {
			t.Fatal(err)
		}
		carrier.PRHeadSHA = "cafebabe"
		commandID := "cmd-reevaluated-identity"
		f.resolvePublicationBlockByRerun(t, carrier, commandID)
		reevaluated, err := blockedItem(runID, domain.PublicationBlockTrust, []domain.Action{
			domain.ActionRerunTrustEvaluation, domain.ActionInspectTrustFailure, domain.ActionStop,
		})
		if err != nil {
			t.Fatal(err)
		}
		reevaluated.ID = signet.ReevaluatedBlockedItemID(runID, commandID)
		reevaluated.PRHeadSHA = carrier.PRHeadSHA
		f.seedItem(t, reevaluated)
		f.seedPublicationReevaluationCompletion(t, runID, commandID,
			signet.PublicationReevaluationBlocked, carrier.ID)
		f.appendMilestone(t, domain.RunMilestone{
			RunID: runID, Kind: domain.MilestonePublicationBlocked,
			InvocationID: ptr(signet.PublicationReevaluationBlockedMilestoneInvocationID(runID, commandID)),
			Reason:       ptr(domain.HoldTrustBlocked),
			RecordedAt:   f.at.Add(3 * time.Hour),
		})
		if err := f.read(ctx, runID); err != nil {
			t.Fatalf("valid reevaluated publication block: %v", err)
		}
		f.appendMilestone(t, domain.RunMilestone{
			RunID: runID, Kind: domain.MilestonePublicationBlocked,
			InvocationID: ptr(signet.PublicationReevaluationBlockedMilestoneInvocationID(runID, "cmd-unknown")),
			Reason:       ptr(domain.HoldTrustBlocked),
			RecordedAt:   f.at.Add(4 * time.Hour),
		})
		assertFailClosed(t, "publication_blocked/reevaluation command", f.read(ctx, runID))
	})

	t.Run("publication_ready_after_resolved_block", func(t *testing.T) {
		f := newCorpusFixture(t)
		f.seedPublicationReevaluationAuthority(t)
		f.seedAuthIdentity(t)
		runID := domain.RunID("run-ready-after-blocked")
		attempt := domain.InvocationID("inv-ready-after-blocked")
		f.mustWrite(t, func(tx *store.WriteTx) error {
			return tx.PutRun(ctx, corpusRun(runID, corpusAttempt(runID, attempt)))
		})
		producing := f.seedAdmission(t, runID, corpusStageID(runID), corpusAttempt(runID, attempt).ID, attempt)
		f.seedExport(t, producing)
		blocked, err := blockedItem(runID, domain.PublicationBlockTrust, []domain.Action{
			domain.ActionRerunTrustEvaluation, domain.ActionInspectTrustFailure, domain.ActionStop,
		})
		if err != nil {
			t.Fatal(err)
		}
		blocked.PRHeadSHA = "cafebabe"
		commandID := "cmd-ready-after-blocked"
		f.resolvePublicationBlockByRerun(t, blocked, commandID)
		f.mustWrite(t, func(tx *store.WriteTx) error {
			return tx.MarkOutboxDispatched(ctx, signet.PublicationReevaluationKey(runID, commandID))
		})
		ready, err := f.readyItem(runID)
		if err != nil {
			t.Fatal(err)
		}
		f.seedItem(t, ready)
		f.seedPublicationReevaluationCompletion(t, runID, commandID,
			signet.PublicationReevaluationPublished, blocked.ID)
		f.seedReadyBinding(t, runID, attempt, publicationInvocation(runID))
		f.appendMilestone(t, domain.RunMilestone{
			RunID: runID, Kind: domain.MilestonePublicationBlocked,
			InvocationID: ptr(publicationInvocation(runID)), Reason: ptr(domain.HoldTrustBlocked),
			RecordedAt: f.at.Add(3 * time.Hour),
		})
		f.appendMilestone(t, domain.RunMilestone{
			RunID: runID, Kind: domain.MilestonePublicationReady,
			InvocationID: ptr(publicationInvocation(runID)), RecordedAt: f.at.Add(4 * time.Hour),
		})
		if err := f.read(ctx, runID); err != nil {
			t.Fatalf("valid ready after resolved block: %v", err)
		}
		snapshot, err := f.service.GetRun(ctx, runID)
		if err != nil {
			t.Fatal(err)
		}
		if snapshot.Run.Outcome != domain.RunOutcomePublished {
			t.Fatalf("ready-after-blocked GetRun outcome = %q, want published",
				snapshot.Run.Outcome)
		}
		runs, err := f.service.ListRuns(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(runs) != 1 || runs[0].Run.ID != runID ||
			runs[0].Run.Outcome != domain.RunOutcomePublished {
			t.Fatalf("ready-after-blocked ListRuns = %#v, want one published run", runs)
		}
	})
}

func assertFailClosed(t *testing.T, name string, err error) {
	t.Helper()
	if err == nil {
		t.Fatalf("forge %q authenticated; want fail-closed", name)
	}
	if !errors.Is(err, domain.ErrParentKeyMismatch) && !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("forge %q failed with %v; want ErrParentKeyMismatch or ErrNotFound", name, err)
	}
}

type forgeCase struct {
	name  string
	build func(t *testing.T, f corpusFixture) domain.RunID
}

func TestRunObservationCorpusForges(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cases := []forgeCase{
		{"observation/reevaluated_identity_from_fake_carrier", func(t *testing.T, f corpusFixture) domain.RunID {
			runID := domain.RunID("run-fake-rerun-carrier")
			attempt := domain.InvocationID("inv-fake-rerun-carrier")
			f.mustWrite(t, func(tx *store.WriteTx) error {
				return tx.PutRun(ctx, corpusRun(runID, corpusAttempt(runID, attempt)))
			})
			carrier, err := blockedItem(runID, domain.PublicationBlockTrust, []domain.Action{
				domain.ActionRerunTrustEvaluation, domain.ActionInspectTrustFailure, domain.ActionStop,
			})
			if err != nil {
				t.Fatal(err)
			}
			carrier.ID = fakepublication.BlockedItemID(runID)
			carrier.PRHeadSHA = "cafebabe"
			commandID := "cmd-fake-rerun-carrier"
			f.resolvePublicationBlockByRerun(t, carrier, commandID)
			reevaluated, err := blockedItem(runID, domain.PublicationBlockTrust, []domain.Action{
				domain.ActionRerunTrustEvaluation, domain.ActionInspectTrustFailure, domain.ActionStop,
			})
			if err != nil {
				t.Fatal(err)
			}
			reevaluated.ID = signet.ReevaluatedBlockedItemID(runID, commandID)
			reevaluated.PRHeadSHA = carrier.PRHeadSHA
			f.seedItem(t, reevaluated)
			f.appendMilestone(t, domain.RunMilestone{
				RunID: runID, Kind: domain.MilestonePublicationBlocked,
				InvocationID: ptr(publicationInvocation(runID)), Reason: ptr(domain.HoldTrustBlocked),
				RecordedAt: f.at.Add(3 * time.Hour),
			})
			return runID
		}},
		{"observation/multiple_open_definitive_blocks", func(t *testing.T, f corpusFixture) domain.RunID {
			runID := domain.RunID("run-multiple-open-blocks")
			attempt := domain.InvocationID("inv-multiple-open-blocks")
			f.mustWrite(t, func(tx *store.WriteTx) error {
				return tx.PutRun(ctx, corpusRun(runID, corpusAttempt(runID, attempt)))
			})
			carrier, err := blockedItem(runID, domain.PublicationBlockTrust, []domain.Action{
				domain.ActionRerunTrustEvaluation, domain.ActionInspectTrustFailure, domain.ActionStop,
			})
			if err != nil {
				t.Fatal(err)
			}
			carrier.PRHeadSHA = "cafebabe"
			f.seedItem(t, carrier)
			newCommand := func(suffix string) domain.Command {
				command, err := domain.NewCommand(domain.CommandInput{
					CommandID: "cmd-multiple-open-blocks-" + suffix,
					DeviceID:  domain.DeviceID("device-" + suffix),
					ItemID:    carrier.ID, ItemVersion: carrier.ItemVersion,
					PRHeadSHA: carrier.PRHeadSHA, ArtifactDigests: carrier.ArtifactDigests,
					Action: domain.ActionRerunTrustEvaluation,
				})
				if err != nil {
					t.Fatal(err)
				}
				return command
			}
			firstCommand := newCommand("first")
			secondCommand := newCommand("second")
			resolved := carrier
			resolved.Status = domain.StatusResolved
			resolved.ItemVersion++
			resolved, err = resolved.WithDecidedAt(f.at)
			if err != nil {
				t.Fatal(err)
			}
			f.mustWrite(t, func(tx *store.WriteTx) error {
				if err := tx.PutCommand(ctx, firstCommand); err != nil {
					return err
				}
				if err := tx.PutCommand(ctx, secondCommand); err != nil {
					return err
				}
				resolved = domaintest.MustConclude(resolved)
				return tx.PutAttentionItem(ctx, resolved)
			})
			first, err := blockedItem(runID, domain.PublicationBlockTrust, []domain.Action{
				domain.ActionRerunTrustEvaluation, domain.ActionInspectTrustFailure, domain.ActionStop,
			})
			if err != nil {
				t.Fatal(err)
			}
			first.PRHeadSHA = "cafebabe"
			first.ID = signet.ReevaluatedBlockedItemID(runID, firstCommand.CommandID)
			f.seedItem(t, first)
			second := first
			second.ID = signet.ReevaluatedBlockedItemID(runID, secondCommand.CommandID)
			f.seedItem(t, second)
			f.appendMilestone(t, domain.RunMilestone{
				RunID: runID, Kind: domain.MilestonePublicationBlocked,
				InvocationID: ptr(publicationInvocation(runID)), Reason: ptr(domain.HoldTrustBlocked),
				RecordedAt: f.at.Add(3 * time.Hour),
			})
			return runID
		}},
		{"observation/resolved_block_appended_after_ready", func(t *testing.T, f corpusFixture) domain.RunID {
			f.seedPublicationReevaluationAuthority(t)
			f.seedAuthIdentity(t)
			runID := domain.RunID("run-resolved-block-after-ready")
			attempt := domain.InvocationID("inv-resolved-block-after-ready")
			f.mustWrite(t, func(tx *store.WriteTx) error {
				return tx.PutRun(ctx, corpusRun(runID, corpusAttempt(runID, attempt)))
			})
			producing := f.seedAdmission(t, runID, corpusStageID(runID), corpusAttempt(runID, attempt).ID, attempt)
			f.seedExport(t, producing)
			blocked, err := blockedItem(runID, domain.PublicationBlockTrust, []domain.Action{
				domain.ActionRerunTrustEvaluation, domain.ActionInspectTrustFailure, domain.ActionStop,
			})
			if err != nil {
				t.Fatal(err)
			}
			blocked.PRHeadSHA = "cafebabe"
			f.resolvePublicationBlockByRerun(t, blocked, "cmd-resolved-block-after-ready")
			ready, err := f.readyItem(runID)
			if err != nil {
				t.Fatal(err)
			}
			f.seedItem(t, ready)
			f.seedReadyBinding(t, runID, attempt, publicationInvocation(runID))
			f.appendMilestone(t, domain.RunMilestone{
				RunID: runID, Kind: domain.MilestonePublicationReady,
				InvocationID: ptr(publicationInvocation(runID)), RecordedAt: f.at.Add(3 * time.Hour),
			})
			f.appendMilestone(t, domain.RunMilestone{
				RunID: runID, Kind: domain.MilestonePublicationBlocked,
				InvocationID: ptr(publicationInvocation(runID)), Reason: ptr(domain.HoldTrustBlocked),
				RecordedAt: f.at.Add(4 * time.Hour),
			})
			return runID
		}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newCorpusFixture(t)
			runID := tc.build(t, f)
			assertFailClosed(t, tc.name, f.read(ctx, runID))
		})
	}
}

func TestRunCompletionOverAnAcceptedRerunSurvivesItsRecipeRevocation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	recipe := domain.Digest("sha256:recipe-revoked-later")
	approved := map[domain.Digest]bool{recipe: true}
	path := t.TempDir() + "/corpus.db"
	open := func(recipes map[domain.Digest]bool) corpusFixture {
		s := storetest.Open(t, path, store.Options{
			AdmissionFloors: map[domain.OperatingMode]domain.CapabilitySnapshot{
				domain.ModeAttendedDev: domain.NewCapabilitySnapshot(domain.CapPostExitExport),
			},
			ApprovedCredentialModes: []domain.CredentialMode{domain.CredentialSubscriptionContained},
			ApprovedRecipes:         recipes,
		})
		at := time.Date(2026, 8, 12, 12, 0, 0, 0, time.UTC)
		readAt := at.Add(time.Hour)
		return corpusFixture{
			store: s, at: at, path: path,
			service: signet.NewService(s, signet.WithClock(func() time.Time { return readAt })),
		}
	}
	f := open(approved)
	f.seedPublicationReevaluationAuthority(t)
	f.seedAuthIdentity(t)
	runID := domain.RunID("run-rerun-recipe-revoked")
	policy := f.seedPublishedRun(t, runID, "inv-rerun-recipe-revoked")
	evidence, err := domain.NewArtifact(domain.ArtifactInput{
		ID: "art-revoked-later", Type: domain.ArtifactKindVerifyLog, Digest: "sha256:log",
		Provenance: domain.Provenance{
			ProducerClass: domain.ProducerVerifier, ProducerInvocationID: "inv-verify",
			HeadBinding: domain.HeadBound, SourceHeadSHA: "cafebabe",
			VerificationRecipeDigest: &recipe, SensitivityClass: domain.SensitivityNormal,
		},
		Metadata: domain.EvidenceMetadata{
			MediaType: domain.EvidenceMediaApplicationJSON, SizeBytes: 1, CreatedAt: f.at,
			Source: domain.EvidenceSourceRun, Availability: domain.EvidenceAvailable,
		},
	}, approved)
	if err != nil {
		t.Fatal(err)
	}
	blocked, err := domain.NewAttentionItem(domain.AttentionItemInput{
		ID: domain.ProductionBlockedItemID(runID), ProjectID: "proj-1",
		Subject: domain.Subject{Type: domain.SubjectRun, ID: domain.SubjectID(runID), RunID: &runID},
		Type:    domain.AttentionPublishBlocked, Priority: domain.PriorityHigh,
		Reason: domain.PublicationBlockTrust,
		RequestedDecision: []domain.Action{
			domain.ActionRerunTrustEvaluation, domain.ActionInspectTrustFailure, domain.ActionStop,
		},
		EvidenceSnapshot: []domain.Artifact{evidence}, PRHeadSHA: "cafebabe",
		ItemVersion: 1, InterruptionClass: domain.InterruptionExceptional, Status: domain.StatusOpen,
	}, approved)
	if err != nil {
		t.Fatal(err)
	}
	commandID := "cmd-rerun-recipe-revoked"
	f.resolvePublicationBlockByRerun(t, blocked, commandID)
	f.mustWrite(t, func(tx *store.WriteTx) error {
		return tx.MarkOutboxDispatched(ctx, signet.PublicationReevaluationKey(runID, commandID))
	})
	f.seedPublicationReevaluationCompletion(t, runID, commandID,
		signet.PublicationReevaluationPublished, blocked.ID)
	completion := f.seedCompletionRecords(t, runID, policy)
	f.appendMilestone(t, domain.RunMilestone{
		RunID: runID, Kind: domain.MilestonePublicationBlocked,
		InvocationID: ptr(publicationInvocation(runID)), Reason: ptr(domain.HoldTrustBlocked),
		RecordedAt: f.at.Add(2 * time.Hour),
	})
	f.appendPublicationReady(t, runID)
	f.appendWorkUnitCompleted(t, runID, completion.RecordedAt)
	if snapshot, err := f.service.GetRun(ctx, runID); err != nil || snapshot.Run.Outcome != domain.RunOutcomeCompleted {
		t.Fatalf("completion under the approved recipe = %+v, %v; want completed", snapshot.Run, err)
	}
	if err := f.store.Close(); err != nil {
		t.Fatal(err)
	}
	revoked := open(nil)
	if err := revoked.store.Read(ctx, func(tx *store.ReadTx) error {
		_, err := tx.GetAttentionItem(ctx, blocked.ID)
		return err
	}); !errors.Is(err, domain.ErrUnapprovedRecipe) {
		t.Fatalf("current-tier read after revocation = %v, want ErrUnapprovedRecipe", err)
	}
	var conclusion domain.RunConclusion
	err = revoked.store.Read(ctx, func(tx *store.ReadTx) error {
		run, err := tx.GetRun(ctx, runID)
		if err != nil {
			return err
		}
		observation, err := tx.ObserveRun(ctx, runID)
		if err != nil {
			return err
		}
		conclusion, err = signet.AuthenticatedRunConclusion(ctx, tx, run, observation, true)
		return err
	})
	if err != nil || conclusion.Outcome != domain.RunOutcomeCompleted {
		t.Fatalf("conclusion after the recipe is revoked = %+v, %v; want completed", conclusion, err)
	}
}
