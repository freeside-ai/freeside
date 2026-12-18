package signet

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/agenttree"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/golden"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func TestSignetWireGoldens(t *testing.T) {
	t.Parallel()
	createdAt := time.Date(2026, 8, 10, 12, 34, 56, 0, time.UTC)
	acceptedAt := createdAt.Add(time.Minute)
	expiresAt := createdAt.Add(24 * time.Hour)
	runID := domain.RunID("run-569")
	taskID := domain.TaskID("task-569")
	conversationID := domain.ConversationID("conversation-569")
	intervalSeconds := int64(3600)
	taskLine, err := domain.NewTaskLine(domain.TaskLineInput{
		TaskID: taskID, Role: domain.RoleImplementer, Agent: "claude-b",
		Source: domain.TaskLineSourceRouter, SetBy: "router:" + string(taskID),
		Provenance: &domain.TaskLineProvenance{
			PolicyRevision: 2, Tier: domain.TaskLineSelectionSoonestReset, Pool: "pool-b",
			RankedBy: []domain.TaskLineRankingReading{
				{Pool: "pool-a", Window: "seven_day", ResetsAt: createdAt.Add(24 * time.Hour), ObservedAt: createdAt.Add(-time.Hour)},
				{Pool: "pool-b", Window: "seven_day", ResetsAt: createdAt.Add(48 * time.Hour), ObservedAt: createdAt.Add(-time.Hour)},
			},
			PassedOver: &domain.TaskLinePassedOverMark{
				Enrollment: "anthropic-a/claude_code", Pool: "pool-a", Window: "five_hour", Source: domain.ExhaustedMarkProviderRefusal,
				MarkedAt: createdAt.Add(-30 * time.Minute), ResetsAt: new(createdAt.Add(2 * time.Hour)),
			},
		},
	}, 1, nil, createdAt)
	if err != nil {
		t.Fatal(err)
	}

	item := domain.AttentionItem{
		ID: "item-569", ProjectID: "project-569",
		Subject: domain.Subject{Type: domain.SubjectRun, ID: "run-569", RunID: &runID, TaskID: &taskID},
		Type:    domain.AttentionSpecApproval, Priority: domain.PriorityNormal,
		Reason:            "the implementation plan awaits approval",
		RequestedDecision: []domain.Action{domain.ActionApprove, domain.ActionDiscuss},
		DecisionSurface: domain.DecisionSurfaceRef{
			Epoch: 1, Digest: domain.Digest("sha256:" + strings.Repeat("4", 64)),
		},
		PRHeadSHA: strings.Repeat("1", 40), ItemVersion: 3,
		InterruptionClass: domain.InterruptionPlannedGate,
		ConversationID:    &conversationID, CreatedAt: &createdAt, ExpiresWhen: &expiresAt,
		Status: domain.StatusOpen,
	}
	delivery := domain.AttentionDelivery{
		ItemID: item.ID, DeviceID: "device-569", Channel: "ntfy", Attempt: 1,
		SubmittedAt: createdAt, ChannelAcceptedAt: &acceptedAt,
		Status: domain.DeliveryChannelAccepted,
	}
	run := domain.Run{
		ID: runID, TaskID: taskID, ProjectID: item.ProjectID,
		SpecDigest:   domain.Digest("sha256:" + strings.Repeat("2", 64)),
		PolicyDigest: domain.Digest("sha256:" + strings.Repeat("3", 64)),
	}
	invocationID := domain.InvocationID("inv-569")
	publicationInvocationID := domain.ProductionPublicationInvocationID(runID)
	mergedAt := createdAt.Add(3 * time.Hour)
	observation := domain.RunObservation{
		RunID: runID,
		Milestones: []domain.RunMilestone{
			{
				RunID: runID, Kind: domain.MilestoneRunSubmitted,
				InvocationID: &invocationID, RecordedAt: createdAt,
			},
			{
				RunID: runID, Kind: domain.MilestonePublicationReady,
				InvocationID: &publicationInvocationID, RecordedAt: createdAt.Add(2 * time.Hour),
			},
			{
				RunID: runID, Kind: domain.MilestoneWorkUnitCompleted,
				InvocationID: &publicationInvocationID, RecordedAt: mergedAt,
			},
		},
		Invocations: []domain.InvocationObservation{{
			InvocationID: invocationID, RunID: runID,
			Status: domain.ObservedStatusCompleted, Live: false, ObservedAt: acceptedAt,
		}},
	}
	boundIssue := 724
	facts := runProjectionFacts{
		completion: &WorkUnitCompletionFacts{
			PRReference: domain.PRReference{Repo: "owner/repo", Number: 725},
			PRNumber:    725, MergeCommitSHA: strings.Repeat("5", 40),
			BoundIssue: &boundIssue, RecordedAt: mergedAt,
		},
		cost: &domain.CostSoFar{Currency: "USD", Amount: "17.5", Invocations: 1, Complete: true},
	}
	conversation := domain.Conversation{ID: conversationID, Status: domain.ConversationIdle}
	schedule := domain.Schedule{
		ID: "schedule-569", ProjectID: item.ProjectID, Kind: domain.ScheduleDoctor,
		Subject:    domain.ScheduleSubject{Type: domain.ScheduleSubjectTrustedConfig},
		Generation: 1, CreatedAt: createdAt, IntervalSeconds: &intervalSeconds,
		Status: domain.ScheduleArmed,
	}
	device := domain.Device{
		ID: "device-569", DisplayName: "Fixture iPhone",
		Status: domain.DeviceActive, PairedAt: createdAt,
		Scope: domain.DeviceScopeOperator,
	}
	revokedAt := createdAt.Add(48 * time.Hour)
	revokedDevice := domain.Device{
		ID: "device-570", DisplayName: "Fixture Mac",
		Status: domain.DeviceRevoked, PairedAt: createdAt, RevokedAt: &revokedAt,
		Scope: domain.DeviceScopeOperator,
	}
	pairingFacts := PairingFacts{
		HostDisplayName: "fixture-host.local",
		CodeExpiresAt:   createdAt.Add(10 * time.Minute),
		ConnectionMode:  domain.ConnectionLoopback,
		GrantedScope:    domain.DeviceScopeOperator,
	}
	command := domain.Command{
		CommandID: "command-569", DeviceID: device.ID, ItemID: item.ID,
		ItemVersion: item.ItemVersion, PRHeadSHA: item.PRHeadSHA,
		Action: domain.ActionApprove, Attachments: []domain.Digest{},
	}

	for name, fixture := range map[string]interface{ Validate() error }{
		"attention item": item,
		"delivery":       delivery,
		"run":            run,
		"conversation":   conversation,
		"schedule":       schedule,
		"device":         device,
		"revoked device": revokedDevice,
		"command":        command,
	} {
		if err := fixture.Validate(); err != nil {
			t.Fatalf("%s fixture: %v", name, err)
		}
	}

	timelineFacts := facts
	timelineFacts.admissions = []domain.InvocationAdmissionFacts{
		{
			InvocationID: invocationID, Kind: domain.AdmissionKindExecution,
			Role: new(domain.RoleImplementer), AdmittedAt: acceptedAt,
			AgentDigest:     new(domain.Digest("sha256:" + strings.Repeat("a", 64))),
			SelectionSource: new(domain.AgentSelectionSourceTaskLine), Harness: new(domain.HarnessClientClaudeCode),
			Model: new("claude-opus-5-5"), RequestedEffort: new(domain.EffortHigh), NativeEffort: new("high"),
			CostOwner: new("platform-team"), LineageGroup: new("anthropic"),
			CredentialMode: new(domain.CredentialSubscriptionContained), EgressProfile: new(domain.EgressProviderOnly),
			OperatingMode: new(domain.ModeUnattended), IsolationClass: new("fresh_vm_read_only_volume_handoff"),
			ExecutionHostID: new(domain.DaemonHostID),
		},
		{
			InvocationID: "review-569-1", Kind: domain.AdmissionKindReview,
			Role: new(domain.RoleReviewer), AdmittedAt: acceptedAt.Add(time.Hour),
			AgentDigest:     new(domain.Digest("sha256:" + strings.Repeat("b", 64))),
			SelectionSource: new(domain.AgentSelectionSourceLineup), Harness: new(domain.HarnessClientCodexCLI),
			Model: new("gpt-5.2-codex"), RequestedEffort: new(domain.EffortHigh), NativeEffort: new("high"),
			CostOwner: new("platform-team"), LineageGroup: new("openai"),
			Independence: []domain.IndependenceEntry{
				{WritingRole: domain.RoleImplementer, Lineage: domain.LineageDiffered},
				{WritingRole: domain.RoleRemediator, Lineage: domain.LineageUnknown},
			},
		},
	}
	timelineFacts.verifications = []RunVerificationFacts{{
		InvocationID: "verify-569-1", IsolationClass: new(domain.BackendCordonedHostProcess),
		Commands: []VerificationCommandFacts{
			{
				Ordinal: 0, Room: "project_image",
				IsolationClass: new(domain.BackendCordonedHostProcess), ExecutionHostID: new(domain.DaemonHostID),
			},
			{
				Ordinal: 1, Room: "macos_host",
				IsolationClass: new(domain.BackendCordonedHostProcess), ExecutionHostID: new(domain.DaemonHostID),
			},
		},
	}}

	cases := []struct {
		name  string
		value any
	}{
		{
			name: "bootstrap-snapshot",
			value: BootstrapSnapshot{
				SyncEpoch: "sync-epoch-569", Revision: 23,
				AttentionItems: []AttentionItemSnapshot{
					(&Service{}).itemSnapshot(item, store.Snapshot{AsOfRevision: 18, EntityVersion: 3}),
				},
				AttentionDeliveries: []AttentionDeliverySnapshot{
					deliverySnapshot(delivery, store.Snapshot{AsOfRevision: 19, EntityVersion: 1}),
				},
				Tasks: []TaskSnapshot{{AsOfRevision: 23, EntityVersion: 23, Task: Task{
					ID: taskID, ProjectID: item.ProjectID, CreatedAt: createdAt, LastActivityAt: mergedAt,
					DisplayNames: domain.DisplayNames{Project: domain.DisplayName{Text: "owner/repo", Source: domain.DisplayNameSourceName}, Task: domain.DisplayName{Text: "Improve navigation", Source: domain.DisplayNameSourceSpecification}},
					Source: &TaskSource{
						Kind: domain.SpecificationSourceWorkItemArtifact, WorkItemArtifactID: new(domain.ArtifactID("source-569")),
						WorkItemArtifactDigest: new(domain.Digest("sha256:" + strings.Repeat("f", 64))),
					},
					Lifecycle: new(domain.TaskFinished), CurrentPosition: &TaskPosition{RunID: runID},
					CampaignIDs: []domain.CampaignID{}, RunIDs: []domain.RunID{runID},
					WIP: false,
					LifecycleFacts: []TaskLifecycleFact{
						{Kind: domain.TaskLifecycleStarted, RunID: runID, RecordedAt: createdAt},
						{Kind: domain.TaskLifecycleCompleted, RunID: runID, BindingUnitID: new(domain.WorkUnitIDForRun(runID)), RecordedAt: mergedAt},
					},
					TaskLines: []TaskLine{wireTaskLine(taskLine)},
					Attachments: []domain.TaskAttachment{{
						Digest:    "sha256:2222222222222222222222222222222222222222222222222222222222222222",
						Name:      "design_handoff/screens/home.png",
						MediaType: domain.TaskAttachmentMediaPNG, ClaimedMediaType: "image/png", SizeBytes: 48213,
					}},
				}}},
				Runs: []RunSnapshot{
					runSnapshot(
						run, store.Snapshot{AsOfRevision: 20, EntityVersion: 2},
						observation, domain.ConcludeRun(observation), 23,
						&domain.DisplayNames{
							Project: domain.DisplayName{Text: "owner/repo", Source: domain.DisplayNameSourceName},
							Task:    domain.DisplayName{Text: "Improve navigation", Source: domain.DisplayNameSourceSpecification},
						},
						facts,
					),
				},
				Conversations: []ConversationSnapshot{
					conversationSnapshot(conversation, store.Snapshot{AsOfRevision: 21, EntityVersion: 4}),
				},
				Schedules: []ScheduleSnapshot{
					scheduleSnapshot(schedule, store.Snapshot{AsOfRevision: 22, EntityVersion: 1}),
				},
				UsagePools:     usagePoolsFixture(t, createdAt),
				RoutingPolicy:  routingPolicyFixture(t, createdAt),
				WorkflowPolicy: workflowPolicyFixture(t, createdAt),
				AgentCatalog:   bootstrapCatalogFixture(t, agentCatalogFixture(t), createdAt),
				Projects:       configuredProjectsFixture(),
				UnattendedOperation: UnattendedOperationSnapshot{
					Admission: domain.UnattendedAdmissionStopped,
					Stops: []UnattendedStop{
						{
							Kind:      domain.UnattendedStopOperator,
							ItemID:    new(domain.ItemID("system-health-unattended-stopped-command-980")),
							CommandID: new("command-980"),
							Since:     new(createdAt.Add(4 * time.Minute)),
						},
						{
							Kind:   domain.UnattendedStopBlockingSystemHealth,
							ItemID: new(domain.ItemID("system-health-daemon-durable-stop-22")),
							Since:  &createdAt,
						},
					},
				},
			},
		},
		{name: "server-revision", value: ServerRevision{
			SyncEpoch: "sync-epoch-569", Revision: 23,
			UnattendedOperation: UnattendedOperationSnapshot{
				Admission: domain.UnattendedAdmissionOpen, Stops: []UnattendedStop{},
			},
			LineupRevision: lineupRevision(agentCatalogFixture(t)),
			Projects:       configuredProjectsFixture(),
		}},
		{name: "run-timeline", value: runTimeline(observation, 23, acceptedAt, timelineFacts, runOutcomesFixture())},
		{name: "task-timeline", value: taskTimelineFixture(t)},
		{name: "pairing-facts", value: pairingFacts},
		{
			name: "pairing-grant",
			value: PairingGrant{
				DeviceToken: "fixture-device-token",
				Device:      deviceSnapshot(device, store.Snapshot{AsOfRevision: 24, EntityVersion: 1}),
				NtfySubscription: NtfySubscription{
					ServerURL: "https://ntfy.example.test", Topic: "fs-55555555555555555555555555555555",
				},
				Facts: pairingFacts,
			},
		},
		{
			name: "device-list",
			value: []DeviceListEntry{
				{
					AsOfRevision: 24, EntityVersion: 1, Device: device, LastSeenAt: new(createdAt.Add(24 * time.Hour)),
					NotificationsEnabled: true,
				},
				{AsOfRevision: 26, EntityVersion: 2, Device: revokedDevice},
			},
		},
		{
			name: "command-result",
			value: normalizeCommandResult(CommandResult{
				Record: command, Revision: 25,
			}),
		},
		{
			name: "task-submission-result",
			value: normalizeCommandResult(CommandResult{
				Submission: &domain.TaskSubmission{
					CommandID: "cmd-570", Origin: domain.TaskSubmissionOriginDevice, DeviceID: new(domain.DeviceID("device-569")), ProjectID: "project-569",
					SourceDigest:       domain.Digest("sha256:" + strings.Repeat("6", 64)),
					TaskID:             "task-570",
					SpecificationRunID: "run-570",
					Name:               domain.DisplayName{Text: "Add a health endpoint", Source: domain.DisplayNameSourceOperator},
				},
				Revision: 26,
			}),
		},
		{
			name: "stale-version-409",
			value: staleVersionResponse{
				Message: "stale item version",
				ReplacementItem: (&Service{}).itemSnapshot(
					item, store.Snapshot{AsOfRevision: 26, EntityVersion: 4},
				),
			},
		},
		{
			name:  "attachment-receipt",
			value: attachmentReceipt{Digest: domain.Digest("sha256:" + strings.Repeat("5", 64))},
		},
		{name: "error-response", value: errorResponse{Message: "fixture error"}},
		{name: "invocation-transcript", value: invocationTranscriptFixture(t)},
		{name: "invocation-transcript-live", value: liveInvocationTranscriptFixture(t)},
		{
			name: "invocation-transcript-withheld",
			value: InvocationTranscript{
				RunID: "run-570", InvocationID: "writer-570", Availability: InvocationTranscriptWithheld,
				Format: InvocationTranscriptClaudeStreamJSON, OperatorMessages: []domain.OperatorMessage{},
			},
		},
		{
			name: "writer-message-result",
			value: normalizeCommandResult(CommandResult{
				OperatorMessage: &operatorMessageFixtures(t)[0], Revision: 27,
			}),
		},
		{
			name:  "effect-proposal-facts-verified",
			value: effectProposalFactsFixture(domain.ClosureProvenanceVerified, domain.ClosureFlagOriginProposeSite, true, true),
		},
		{
			name:  "effect-proposal-facts-recommended",
			value: effectProposalFactsFixture(domain.ClosureProvenanceRecommended, domain.ClosureFlagOriginProposeSite, true, true),
		},
		{
			name:  "effect-proposal-facts-fallback",
			value: effectProposalFactsFixture(domain.ClosureProvenanceVerified, domain.ClosureFlagOriginDaemonFallback, false, false),
		},
		{
			name:  "effect-proposal-facts-filing",
			value: followUpFilingFactsFixture(),
		},
		{
			name:  "effect-proposal-facts-adoption",
			value: imagePolicyAdoptionFactsFixture(),
		},
		{
			name:  "effect-proposal-facts-comment",
			value: issueCommentFactsFixture(),
		},
	}
	cases = append(cases, struct {
		name  string
		value any
	}{
		name: "bootstrap-snapshot-empty",
		value: BootstrapSnapshot{
			SyncEpoch: "sync-epoch-569", Revision: 1,
			AttentionItems: []AttentionItemSnapshot{}, AttentionDeliveries: []AttentionDeliverySnapshot{},
			Runs: []RunSnapshot{}, Tasks: []TaskSnapshot{}, Conversations: []ConversationSnapshot{},
			Schedules:           []ScheduleSnapshot{},
			UnattendedOperation: UnattendedOperationSnapshot{Admission: domain.UnattendedAdmissionOpen, Stops: []UnattendedStop{}},
			UsagePools:          []UsagePoolSnapshot{},
			AgentCatalog:        bootstrapCatalogFixture(t, nil, time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)),
			WorkflowPolicy:      renderWorkflowPolicy(domain.WorkflowPolicyLayers{}, nil, 1),
			Projects:            []ConfiguredProject{},
		},
	})
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := json.MarshalIndent(tc.value, "", "  ")
			if err != nil {
				t.Fatal(err)
			}
			golden.Assert(t, tc.name, append(got, '\n'))
		})
	}
}

func invocationTranscriptFixture(t *testing.T) InvocationTranscript {
	t.Helper()
	invocation := domain.InvocationID("writer-569")
	claim := domain.AgentClaim{
		Label: transcriptClaimLabel, Artifact: "artifact-failed-transcript-writer-569",
		Digest: domain.Digest("sha256:" + strings.Repeat("6", 64)),
		Provenance: domain.Provenance{
			ProducerClass: domain.ProducerAgent, ProducerInvocationID: invocation,
			HeadBinding: domain.HeadIndependent, SensitivityClass: domain.SensitivitySensitive,
		},
		Metadata: domain.EvidenceMetadata{
			MediaType: domain.EvidenceMediaTextPlain, SizeBytes: 4096,
			CreatedAt: time.Date(2026, 11, 20, 9, 30, 0, 0, time.UTC),
			Source:    domain.EvidenceSourceClaim, Availability: domain.EvidenceAvailable,
		},
	}
	if err := claim.Validate(); err != nil {
		t.Fatalf("transcript claim fixture: %v", err)
	}
	transcript, err := transcriptClaim(invocation, []domain.AgentClaim{claim})
	if err != nil || transcript == nil {
		t.Fatalf("transcript claim fixture = %v, %v", transcript, err)
	}
	for _, availability := range AllInvocationTranscriptAvailabilities {
		if !availability.valid() {
			t.Fatalf("registered availability %q is invalid", availability)
		}
	}
	if InvocationTranscriptAvailability("").valid() {
		t.Fatal("zero availability is valid")
	}
	for _, format := range AllInvocationTranscriptFormats {
		if !format.valid() {
			t.Fatalf("registered format %q is invalid", format)
		}
	}
	if InvocationTranscriptFormat("").valid() {
		t.Fatal("zero format is valid")
	}
	for harness, want := range map[domain.HarnessClientKind][2]InvocationTranscriptFormat{
		"":                                 {InvocationTranscriptClaudeStreamJSON, InvocationTranscriptClaudeStreamJSON},
		domain.HarnessClientClaudeCode:     {InvocationTranscriptClaudeStreamJSON, InvocationTranscriptClaudeStreamJSON},
		domain.HarnessClientCodexCLI:       {InvocationTranscriptCodexJSONL, InvocationTranscriptCodexJSONL},
		domain.HarnessClientAntigravityCLI: {InvocationTranscriptACP, InvocationTranscriptAntigravityStreamJSON},
	} {
		writer, writerErr := executionTranscriptFormat(invocation, harness)
		review, reviewErr := reviewTranscriptFormat(invocation, harness)
		if writerErr != nil || reviewErr != nil || [2]InvocationTranscriptFormat{writer, review} != want {
			t.Fatalf("harness %q formats = %q, %q (%v, %v), want %q", harness, writer, review, writerErr, reviewErr, want)
		}
	}
	for _, format := range []func(domain.InvocationID, domain.HarnessClientKind) (InvocationTranscriptFormat, error){
		executionTranscriptFormat, reviewTranscriptFormat,
	} {
		if got, err := format(invocation, "gemini_cli"); !errors.Is(err, domain.ErrInvalidHarnessClientKind) {
			t.Fatalf("unknown harness format = %q, %v, want ErrInvalidHarnessClientKind", got, err)
		}
	}
	prompt := "Implement the approved work item."
	return InvocationTranscript{
		RunID: "run-569", InvocationID: invocation,
		Availability: InvocationTranscriptAvailable, Format: InvocationTranscriptClaudeStreamJSON,
		Transcript: transcript, Prompt: &prompt, OperatorMessages: []domain.OperatorMessage{},
	}
}

func operatorMessageFixtures(t *testing.T) []domain.OperatorMessage {
	t.Helper()
	recordedAt := time.Date(2026, 11, 26, 17, 0, 0, 0, time.UTC)
	notTaken := domain.OperatorMessageRefusalNotTaken
	var out []domain.OperatorMessage
	for i, step := range []struct {
		text    string
		refusal *domain.OperatorMessageRefusal
	}{
		{"The failing test is in the lexer, not the parser.", nil},
		{"Also run the fuzz corpus before you finish.", &notTaken},
	} {
		at := recordedAt.Add(time.Duration(i) * time.Minute)
		m, err := domain.NewOperatorMessage(domain.OperatorMessageRequest{
			CommandID: fmt.Sprintf("cmd-message-%d", i+1), Sender: "device:device-569",
			RunID: "run-570", InvocationID: "writer-570", Text: step.text,
		}, int64(i+1), at)
		if err != nil {
			t.Fatal(err)
		}
		if m, err = m.Settle(step.refusal, at.Add(2*time.Second)); err != nil {
			t.Fatal(err)
		}
		out = append(out, m)
	}
	return out
}

func liveInvocationTranscriptFixture(t *testing.T) InvocationTranscript {
	t.Helper()
	prompt := "Implement the approved work item."
	return InvocationTranscript{
		RunID: "run-570", InvocationID: "writer-570", Availability: InvocationTranscriptLive,
		Format: InvocationTranscriptClaudeStreamJSON,
		Live: &LiveTranscript{
			Start: 4096, End: 4160,
			Records:           []byte("{\"type\":\"assistant\"}\n{\"type\":\"user\"}\n"),
			UnreadableRecords: 1,
		},
		Prompt:           &prompt,
		OperatorMessages: operatorMessageFixtures(t),
	}
}

func effectProposalFactsFixture(
	provenance domain.ClosureProvenance, origin domain.ClosureFlagOrigin, resolves, withSupersedes bool,
) EffectProposalFactsSnapshot {
	snapshot := EffectProposalFactsSnapshot{
		AsOfRevision: 27, EntityVersion: 5, ItemVersion: 2,
		ProposalDigest: domain.Digest("sha256:" + strings.Repeat("7", 64)),
		EffectKind:     domain.EffectSourceIssueClosure,
		SourceIssueClosure: &SourceIssueClosureFacts{
			Target:     domain.IssueSubjectRef{Repo: "owner/repo", RepositoryID: 123, IssueNumber: 724},
			Resolves:   resolves,
			Provenance: provenance,
			Origin:     origin,
			Merge: ProspectiveMergeFacts{
				PublicationIdentity: domain.Digest("sha256:" + strings.Repeat("9", 64)),
				CandidateHeadSHA:    strings.Repeat("a", 40),
				BaseRef:             "main",
				BaseSHA:             strings.Repeat("b", 40),
			},
		},
	}
	if withSupersedes {
		snapshot.Supersedes = &EffectProposalRevisionFacts{
			ProposalDigest:     domain.Digest("sha256:" + strings.Repeat("8", 64)),
			SourceIssueClosure: &EffectProposalRevisionClosureFacts{Resolves: false},
		}
	}
	return snapshot
}

func followUpFilingFactsFixture() EffectProposalFactsSnapshot {
	milestone := "1B"
	return EffectProposalFactsSnapshot{
		AsOfRevision: 27, EntityVersion: 5, ItemVersion: 1,
		ProposalDigest: domain.Digest("sha256:" + strings.Repeat("7", 64)),
		EffectKind:     domain.EffectFollowUpFiling,
		FollowUpFiling: &FollowUpFilingFacts{
			Repository: domain.FollowUpFilingRepository{Repo: "owner/repo", RepositoryID: 123},
			Labels:     []string{"deferral", "lane:spine"},
			Milestone:  &milestone,
			Title: domain.ScreenedIssueText{
				Text:    "Bound the retry budget in the sync client",
				Ruleset: domain.IssueTextRulesetGitHubIssue1, Verdict: domain.ScreeningVerdictPassed,
			},
			Body: domain.ScreenedIssueText{
				Text:    "The sync client retries without a budget.\n\nDeferred from review round 2.",
				Ruleset: domain.IssueTextRulesetGitHubIssue1, Verdict: domain.ScreeningVerdictPassed,
			},
			Source: domain.FollowUpFilingSource{
				FindingID:          "finding-1",
				AdjudicationDigest: domain.Digest("sha256:" + strings.Repeat("c", 64)),
				Kind:               domain.FollowUpSourceDeferredDisposition,
			},
		},
	}
}

func issueCommentFactsFixture() EffectProposalFactsSnapshot {
	return EffectProposalFactsSnapshot{
		AsOfRevision: 27, EntityVersion: 5, ItemVersion: 1,
		ProposalDigest: domain.Digest("sha256:" + strings.Repeat("7", 64)),
		EffectKind:     domain.EffectIssueComment,
		IssueComment: &IssueCommentFacts{
			Repository:  domain.FollowUpFilingRepository{Repo: "owner/repo", RepositoryID: 123},
			IssueNumber: 41,
			Body: domain.ScreenedIssueText{
				Text:    "A review finding matches this issue.\n\nThe sync client retries without a budget.",
				Ruleset: domain.IssueTextRulesetGitHubIssue1, Verdict: domain.ScreeningVerdictPassed,
			},
			Source: domain.IssueCommentSource{
				FindingID:          "finding-1",
				AdjudicationDigest: domain.Digest("sha256:" + strings.Repeat("c", 64)),
				SearchDigest:       domain.Digest("sha256:" + strings.Repeat("e", 64)),
			},
		},
	}
}

func imagePolicyAdoptionFactsFixture() EffectProposalFactsSnapshot {
	recipe := domain.Digest("sha256:" + strings.Repeat("d", 64))
	return EffectProposalFactsSnapshot{
		AsOfRevision: 27, EntityVersion: 5, ItemVersion: 1,
		ProposalDigest: domain.Digest("sha256:" + strings.Repeat("7", 64)),
		EffectKind:     domain.EffectImagePolicyAdoption,
		ImagePolicyAdoption: &ImagePolicyAdoptionFacts{
			Repository:          domain.FollowUpFilingRepository{Repo: "owner/repo", RepositoryID: 123},
			RefusalRecordID:     domain.Digest("sha256:" + strings.Repeat("e", 64)),
			RecipeDigest:        &recipe,
			RegistryAuthorities: []string{"registry.example.com"},
			SwiftManifests: &SwiftManifestAdoptionFacts{
				PackageDir: "app", ChangedManifests: []string{"app/Package.swift"},
				PackageSwiftSHA256:    strings.Repeat("a", 64),
				PackageResolvedSHA256: strings.Repeat("b", 64),
			},
		},
	}
}

func bootstrapCatalogFixture(t *testing.T, tree *AgentCatalog, at time.Time) AgentCatalog {
	t.Helper()
	catalog := AgentCatalog{Lineup: []AgentCatalogLineupLine{}}
	if tree != nil {
		catalog = *tree
	}
	discovered := domain.DiscoveredModelCatalog{
		EnrollmentID: "anthropic-a/claude_code", HarnessBuild: "claude-code 2.1.0", ObservedAt: at,
		Models: []domain.DiscoveredModel{
			{
				ID: "opus", ResolvedModel: new("claude-opus-5-5"), DisplayName: "Opus",
				EffortLevels: []string{"low", "medium", "high", "xhigh", "max"},
			},
			{ID: "haiku", ResolvedModel: nil, DisplayName: "Haiku", EffortLevels: []string{}},
		},
	}
	if err := discovered.Validate(); err != nil {
		t.Fatal(err)
	}
	catalog.Enrollments = []AgentCatalogEnrollment{
		{
			EnrollmentID: discovered.EnrollmentID, HarnessClient: domain.HarnessClientClaudeCode,
			Discovery: &AgentCatalogDiscovery{
				HarnessBuild: discovered.HarnessBuild, ObservedAt: discovered.ObservedAt, Models: discovered.Models,
			},
		},
		{EnrollmentID: "anthropic-b/claude_code", HarnessClient: domain.HarnessClientClaudeCode, Discovery: nil},
	}
	return catalog
}

func usagePoolsFixture(t *testing.T, at time.Time) []UsagePoolSnapshot {
	t.Helper()
	now := at.Add(10 * time.Minute)
	const refreshAge = 30 * time.Minute
	enrollment := func(id domain.ClientEnrollmentID, identity domain.AuthIdentityID, client domain.HarnessClientKind) domain.ClientEnrollment {
		return domain.ClientEnrollment{ID: id, AuthIdentityID: identity, HarnessClient: client}
	}
	exhausted := domain.WindowReading{
		Window: "seven_day_opus", EnrollmentID: "enroll-a", Generation: 2, Status: domain.WindowStatusExhausted,
		UsedPercent: new(100), ResetsAt: new(at.Add(72 * time.Hour)), Length: new(7 * 24 * time.Hour), ObservedAt: at,
	}
	claudeA := domain.PoolUsageObservation{
		Pool: "claude-a", Plan: new("max"), Collector: "enroll-a",
		LastAttempt: &domain.CollectionAttempt{Status: domain.CollectionAttemptSucceeded, At: at},
		Enrollments: []domain.EnrollmentAvailability{
			{EnrollmentID: "enroll-a", Answer: domain.AvailabilitySupported, ObservedAt: at},
		},
		ModelWindows: []domain.ModelWindow{{RouteModelID: "claude-opus", Window: "seven_day_opus"}},
		Windows: []domain.WindowReading{
			{
				Window: "five_hour", EnrollmentID: "enroll-a", Generation: 2, Status: domain.WindowStatusAllowed,
				UsedPercent: new(40), ResetsAt: new(at.Add(3 * time.Hour)), Length: new(5 * time.Hour), ObservedAt: at,
			},
			exhausted,
		},
		RefusalMarks: []domain.RefusalMark{{
			Window: "seven_day_opus", InvocationID: "inv-refused",
			ResetsAt: new(at.Add(96 * time.Hour)), SetAt: at.Add(-time.Hour),
		}},
	}
	claudeC := domain.PoolUsageObservation{
		Pool: "claude-c", Collector: "enroll-c",
		LastAttempt: &domain.CollectionAttempt{Status: domain.CollectionAttemptFailed, At: at, Detail: "usage endpoint timed out"},
		Enrollments: []domain.EnrollmentAvailability{
			{EnrollmentID: "enroll-c", Answer: domain.AvailabilityFailed, ObservedAt: at},
		},
		ModelWindows: []domain.ModelWindow{},
		Windows: []domain.WindowReading{{
			Window: "tokens", EnrollmentID: "enroll-c", Generation: 1, Status: domain.WindowStatusAllowed,
			Quantity: new(int64(120000)), Unit: new("tokens"), ObservedAt: at.Add(-2 * time.Hour),
		}},
	}
	codexB := domain.PoolUsageObservation{
		Pool: "codex-b", Collector: "enroll-b",
		LastAttempt: &domain.CollectionAttempt{
			Status: domain.CollectionAttemptUnsupported, At: at, Detail: "credential exposes no usage",
		},
		Enrollments: []domain.EnrollmentAvailability{
			{EnrollmentID: "enroll-b", Answer: domain.AvailabilityUnsupported, ObservedAt: at},
		},
	}
	for _, observation := range []domain.PoolUsageObservation{claudeA, claudeC, codexB} {
		if err := observation.Validate(); err != nil {
			t.Fatalf("fixture %s: %v", observation.Pool, err)
		}
	}
	pools := []usagePoolInput{
		{
			pool:       domain.UsagePool{ID: "claude-a", Provider: "anthropic", MaxParallelExecutions: 2, MaxCallsPerSite: 1},
			identities: []domain.AuthIdentityID{"auth-a", "auth-a2", "auth-no-enrollment"},
			record:     &store.Snapshotted[domain.PoolUsageObservation]{Value: claudeA, Snapshot: store.Snapshot{AsOfRevision: 17, EntityVersion: 4}},
			enrollments: []domain.ClientEnrollment{
				enrollment("enroll-a", "auth-a", domain.HarnessClientClaudeCode),
				enrollment("enroll-a2", "auth-a2", domain.HarnessClientClaudeCode),
			},
		},
		{
			pool:        domain.UsagePool{ID: "claude-c", Provider: "anthropic", MaxParallelExecutions: 1, MaxCallsPerSite: 1},
			identities:  []domain.AuthIdentityID{"auth-c"},
			record:      &store.Snapshotted[domain.PoolUsageObservation]{Value: claudeC, Snapshot: store.Snapshot{AsOfRevision: 15, EntityVersion: 3}},
			enrollments: []domain.ClientEnrollment{enrollment("enroll-c", "auth-c", domain.HarnessClientClaudeCode)},
		},
		{
			pool:        domain.UsagePool{ID: "codex-b", Provider: "openai", MaxParallelExecutions: 1, MaxCallsPerSite: 1},
			identities:  []domain.AuthIdentityID{"auth-b"},
			record:      &store.Snapshotted[domain.PoolUsageObservation]{Value: codexB, Snapshot: store.Snapshot{AsOfRevision: 16, EntityVersion: 1}},
			enrollments: []domain.ClientEnrollment{enrollment("enroll-b", "auth-b", domain.HarnessClientCodexCLI)},
		},
		{pool: domain.UsagePool{ID: "spare", Provider: "anthropic", MaxParallelExecutions: domain.UnlimitedLaunches, MaxCallsPerSite: 1}},
	}
	snapshots := make([]UsagePoolSnapshot, 0, len(pools))
	for _, pool := range pools {
		snapshots = append(snapshots, projectUsagePool(pool, 23, refreshAge))
	}
	if marks := snapshots[0].Pool.RecordedExhaustedMarks; len(marks) != 2 ||
		marks[0].Source != domain.ExhaustedMarkProviderRefusal || marks[1].Source != domain.ExhaustedMarkUsageReading {
		t.Fatalf("claude-a recorded exhausted marks = %+v, want provider_refusal then usage_reading", marks)
	}
	if staleAt := snapshots[1].Pool.Windows[0].StaleAt; staleAt == nil || !staleAt.Before(now) {
		t.Fatalf("claude-c stale_at = %v, want before %s", staleAt, now)
	}
	if windows := snapshots[2].Pool.Windows; len(windows) != 0 {
		t.Fatalf("codex-b windows = %+v, want none", windows)
	}
	return snapshots
}

func workflowPolicyFixture(t *testing.T, at time.Time) WorkflowPolicySnapshot {
	t.Helper()
	project := domain.ProjectID("project-569")
	var revisions []domain.WorkflowPolicyRevision
	for i, in := range []domain.WorkflowPolicyInput{
		{Scope: domain.WorkflowPolicyScopeGeneral, Key: domain.WorkflowGateSourceIssueClosure, Value: new("true"), SetBy: "device:device-569"},
		{Scope: domain.WorkflowPolicyScopeProject, ProjectID: &project, Key: domain.WorkflowFollowUpMaxPerDay, Value: new("3"), SetBy: "device:device-569"},
	} {
		revision, err := domain.NewWorkflowPolicyRevision(in, i+1, at)
		if err != nil {
			t.Fatal(err)
		}
		revisions = append(revisions, revision)
	}
	layers, err := domain.NewWorkflowPolicyLayers(revisions)
	if err != nil {
		t.Fatal(err)
	}
	return renderWorkflowPolicy(layers, []domain.ProjectID{project}, 24)
}

func routingPolicyFixture(t *testing.T, at time.Time) *RoutingPolicySnapshot {
	t.Helper()
	policy, err := domain.NewRoutingPolicy(domain.RoutingPolicyInput{
		Roles: []domain.RoutingPolicyRole{
			{Role: domain.RoleReviewer, Enrollments: []domain.ClientEnrollmentID{"anthropic-b/claude_code"}},
			{Role: domain.RoleImplementer, Enrollments: []domain.ClientEnrollmentID{
				"anthropic-b/claude_code", "anthropic-a/claude_code",
			}},
		},
		Source: domain.RoutingPolicySourceClientSet, SetBy: "device:device-569",
		LineupRevision: "sha256:cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc",
	}, 2, at)
	if err != nil {
		t.Fatal(err)
	}
	return &RoutingPolicySnapshot{
		AsOfRevision: 23, EntityVersion: 2, Policy: renderRoutingPolicy(policy),
	}
}

func runOutcomesFixture() RunOutcomes {
	repository := &domain.FollowUpFilingRepository{Repo: "freeside-ai/freeside", RepositoryID: 4242}
	refused := domain.FollowUpFilingRefusalRetryBoundSpent
	capped := domain.FollowUpFilingRefusalPreconditionFailed
	post := func(kind domain.EffectKind, finding string, state RunOutcomePostState) RunOutcomePost {
		return RunOutcomePost{
			EffectKind: kind, FindingID: new(domain.FindingID(finding)), State: state, Repository: repository,
		}
	}
	filed := post(domain.EffectFollowUpFiling, "finding-1", RunOutcomeCompleted)
	filed.IssueNumber = new(3201)
	posted := post(domain.EffectIssueComment, "finding-2", RunOutcomeCompleted)
	posted.IssueNumber, posted.CommentID = new(3188), new(int64(6866052816))
	cappedFiling := post(domain.EffectFollowUpFiling, "finding-3", RunOutcomeCapped)
	cappedFiling.RefusalReason = &capped
	cappedFiling.Notice = &RunOutcomeNotice{
		Code:   "follow_up_filing_capped",
		Reason: "Follow-up issue for proposal instance pi-3 was not filed: the run already filed 3 issues and comments, the follow_up_filing.max_per_run cap. No issue was created, and this proposal will not be retried.",
	}
	refusedComment := post(domain.EffectIssueComment, "finding-4", RunOutcomeRefused)
	refusedComment.IssueNumber, refusedComment.RefusalReason = new(3190), &refused
	ambiguous := post(domain.EffectFollowUpFiling, "finding-5", RunOutcomeAmbiguous)
	return RunOutcomes{
		Posts: []RunOutcomePost{
			filed, posted, cappedFiling, refusedComment, ambiguous,
			post(domain.EffectFollowUpFiling, "finding-6", RunOutcomePending),
			post(domain.EffectFollowUpFiling, "finding-7", RunOutcomeCardDeclined),
			post(domain.EffectFollowUpFiling, "finding-8", RunOutcomeWithdrawn),
			{EffectKind: domain.EffectIssueComment, State: RunOutcomeUnreadable},
		},
		Findings: []RunOutcomeFinding{
			{
				FindingID: "finding-9", Disposition: domain.ReviewDispositionDeclined, Round: 2,
				Message: "The retry loop has no upper bound.", Reason: "The caller already bounds retries.",
			},
			{
				FindingID: "finding-10", Disposition: domain.ReviewDispositionDeferred, Round: 1, External: true,
				Message: "Rename the helper for clarity.", Reason: "Out of scope for this change.",
			},
		},
		Complete: false,
	}
}

func configuredProjectsFixture() []ConfiguredProject {
	return []ConfiguredProject{
		{
			ProjectID:   "project-569",
			DisplayName: domain.DisplayName{Text: "owner/repo", Source: domain.DisplayNameSourceName},
			Repo:        new("owner/repo"),
		},
		{
			ProjectID:   "project-empty",
			DisplayName: domain.DisplayName{Text: "project-empty", Source: domain.DisplayNameSourceIdentifier},
		},
	}
}

const catalogFixtureRevision domain.Digest = "sha256:cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"

func catalogFixtureTree(t *testing.T) agenttree.Tree {
	t.Helper()
	route := domain.RouteFragment{
		EncodingVersion: domain.AgentFragmentEncodingVersion,
		ServiceOperator: "anthropic", Protocol: "anthropic_messages",
		InferenceAuthorities: []string{"api.anthropic.com"},
		BillingMode:          "subscription", FallbackPolicy: "fail_closed",
		TermsBasisDate: "2026-08-22",
	}
	route.Digest = fixtureDigest(t)(route.ComputeDigest())
	adapter := domain.AdapterFragment{
		EncodingVersion: domain.AgentFragmentEncodingVersion,
		AdapterBuild:    "claude_code_v1@build-3", HarnessBuild: "claude-code 2.1.0",
		ClientKind: domain.HarnessClientClaudeCode, Vendor: domain.AgentVendorClaude,
		LaunchCapabilities: domain.NewLaunchCapabilitySet(
			domain.LaunchCapReadTools, domain.LaunchCapInstructionDelivery,
			domain.LaunchCapStructuredOutput, domain.LaunchCapRouteStoreContract,
		),
		SendableEfforts: []domain.EffortLevel{domain.EffortHigh, domain.EffortMax},
	}
	adapter.Digest = fixtureDigest(t)(adapter.ComputeDigest())
	tree := agenttree.Tree{
		Routes:   []agenttree.Route{{Name: "anthropic-oauth", Fragment: route}},
		Adapters: []agenttree.Adapter{{Name: "claude_code_v1", Fragment: adapter}},
	}
	line := func(role domain.RoleName, enrollment, model string, effort domain.EffortLevel) agenttree.LineupLine {
		return agenttree.LineupLine{Key: string(role), Selection: domain.LineupSelection{
			Names:      domain.AgentSelectionNames{Enrollment: enrollment, Model: model, Effort: string(effort)},
			PromptName: string(role), PromptDigest: domain.Digest("sha256:" + strings.Repeat("d", 64)),
		}}
	}
	tree.Lineup = []agenttree.LineupLine{
		line(domain.RoleReviewer, "anthropic-b/claude_code", "claude-preview", domain.EffortHarnessDefault),
		line(domain.RoleImplementer, "anthropic-a/claude_code", "claude-opus-5-5", domain.EffortHigh),
	}
	return tree
}

func agentCatalogFixture(t *testing.T) *AgentCatalog {
	t.Helper()
	catalog, err := AgentCatalogOf(catalogFixtureTree(t), catalogFixtureRevision)
	if err != nil {
		t.Fatal(err)
	}
	return &catalog
}

func fixtureDigest(t *testing.T) func(domain.Digest, error) domain.Digest {
	t.Helper()
	return func(digest domain.Digest, err error) domain.Digest {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return digest
	}
}

func taskTimelineFixture(t *testing.T) TaskTimeline {
	t.Helper()
	task, inputs := taskTimelineFixtureInputs()
	if err := task.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, input := range inputs {
		if err := input.run.Validate(); err != nil {
			t.Fatal(err)
		}
		if err := input.observation.Validate(); err != nil {
			t.Fatal(err)
		}
	}
	lines := taskTimelineFixtureLines(t, task)
	triage := &domain.TaskTriage{
		TaskID: task.ID, Outcome: domain.TriageOutcomeAnswered, Tier: new(domain.TriageTierEscalated),
		Reason: new("Changes the API schema and its generated clients."), Escalated: true,
		RecordedAt: task.CreatedAt.Add(80 * time.Minute),
	}
	if err := triage.Validate(); err != nil {
		t.Fatal(err)
	}
	timeline, err := taskTimeline(task, lines, triage, inputs, 42, task.CreatedAt.Add(8*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	return timeline
}

func taskTimelineFixtureLines(t *testing.T, task domain.Task) []domain.TaskLine {
	t.Helper()
	routed, err := domain.NewTaskLine(domain.TaskLineInput{
		TaskID: task.ID, Role: domain.RoleImplementer, Agent: "claude-b",
		Source: domain.TaskLineSourceRouter, SetBy: "router:" + string(task.ID),
		Provenance: &domain.TaskLineProvenance{
			PolicyRevision: 2, Tier: domain.TaskLineSelectionSoonestReset, Pool: "pool-b",
			RankedBy: []domain.TaskLineRankingReading{
				{Pool: "pool-a", Window: "seven_day", ResetsAt: task.CreatedAt.Add(24 * time.Hour), ObservedAt: task.CreatedAt.Add(-time.Hour)},
				{Pool: "pool-b", Window: "seven_day", ResetsAt: task.CreatedAt.Add(48 * time.Hour), ObservedAt: task.CreatedAt.Add(-time.Hour)},
			},
			PassedOver: &domain.TaskLinePassedOverMark{
				Enrollment: "claude-a/claude_code", Pool: "pool-a", Window: "five_hour", Source: domain.ExhaustedMarkProviderRefusal,
				MarkedAt: task.CreatedAt.Add(-30 * time.Minute), ResetsAt: new(task.CreatedAt.Add(2 * time.Hour)),
			},
		},
	}, 1, nil, task.CreatedAt.Add(90*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	operator, err := domain.NewTaskLine(domain.TaskLineInput{
		TaskID: task.ID, Role: domain.RoleReviewer, Agent: "codex",
		Source: domain.TaskLineSourceSubmitTask, SetBy: "cmd-submit-1",
	}, 1, nil, task.CreatedAt)
	if err != nil {
		t.Fatal(err)
	}
	return []domain.TaskLine{routed, operator}
}

func taskTimelineFixtureInputs() (domain.Task, []taskTimelineInput) {
	at := time.Date(2026, 9, 12, 10, 0, 0, 0, time.UTC)
	task := domain.Task{
		ID: "task-1", ProjectID: "project-1", CreatedAt: at,
		Name:        domain.DisplayName{Text: "Improve navigation", Source: domain.DisplayNameSourceSpecification},
		CampaignIDs: []domain.CampaignID{"campaign-1", "campaign-2"},
	}
	inputs := []taskTimelineInput{}
	for _, seed := range []struct {
		run      domain.RunID
		campaign domain.CampaignID
		spec     domain.RunID
		impl     domain.RunID
		digest   domain.Digest
		number   int
		hour     int
	}{
		{"run-spec-1", "campaign-1", "run-spec-1", "run-impl-1", "sha256:spec-1", 1, 1},
		{"run-impl-1", "campaign-1", "run-spec-1", "run-impl-1", "sha256:spec-1", 1, 2},
		{"run-retry-1", "campaign-1", "run-spec-1", "run-retry-1", "sha256:spec-1", 2, 3},
		{"run-spec-2", "campaign-2", "run-spec-2", "run-impl-2", "sha256:spec-2", 1, 5},
		{"run-impl-2", "campaign-2", "run-spec-2", "run-impl-2", "sha256:spec-2", 1, 6},
	} {
		inv := domain.InvocationID("inv-" + seed.run)
		input := taskTimelineInput{
			run: domain.Run{
				ID: seed.run, TaskID: task.ID, ProjectID: task.ProjectID,
				CampaignID: seed.campaign, AttemptNumber: seed.number,
				SpecDigest: seed.digest, PolicyDigest: "sha256:policy", Stages: []domain.Stage{},
			},
			attempt: &domain.ProductionAttempt{
				CampaignID: seed.campaign, AttemptNumber: seed.number,
				SpecificationRunID: seed.spec, ImplementationRunID: seed.impl, ApprovedSpecDigest: seed.digest,
			},
			observation: domain.RunObservation{
				RunID: seed.run, Milestones: []domain.RunMilestone{{
					RunID: seed.run, Kind: domain.MilestoneRunSubmitted, InvocationID: &inv,
					RecordedAt: at.Add(time.Duration(seed.hour) * time.Hour),
				}},
			},
		}
		if seed.run == seed.spec {
			input.facts.supersededBy = &seed.impl
		}
		if seed.run == "run-impl-1" {
			retryID := domain.RunID("run-retry-1")
			input.facts.supersededBy = &retryID
		}
		if seed.number == 2 {
			input.run.ParentRunID = "run-impl-1"
			input.run.AttemptReason = "Retry after the provider outage"
			input.prBinding = &domain.WorkUnitPRBinding{Repo: "owner/repo", PRNumber: 73, RecordedAt: at.Add(210 * time.Minute)}
			input.facts.completion = &WorkUnitCompletionFacts{
				PRReference: domain.PRReference{Repo: "owner/repo", Number: 73},
				PRNumber:    73, MergeCommitSHA: strings.Repeat("a", 40), RecordedAt: at.Add(4 * time.Hour),
			}
			verify, reverify := domain.InvocationID("verify-"+seed.run), domain.InvocationID("verify-reentry-"+seed.run)
			failed := domain.ExecutionOutcomeFailed
			input.observation.Milestones = append(input.observation.Milestones,
				domain.RunMilestone{RunID: seed.run, Kind: domain.MilestoneInvocationAdmitted, InvocationID: &inv, RecordedAt: at.Add(181 * time.Minute)},
				domain.RunMilestone{RunID: seed.run, Kind: domain.MilestoneExecutionExportRecorded, InvocationID: &inv, RecordedAt: at.Add(200 * time.Minute)},
				domain.RunMilestone{RunID: seed.run, Kind: domain.MilestoneVerificationStarted, InvocationID: &verify, RecordedAt: at.Add(201 * time.Minute)},
				domain.RunMilestone{RunID: seed.run, Kind: domain.MilestoneVerificationPassed, InvocationID: &verify, RecordedAt: at.Add(205 * time.Minute)},
				domain.RunMilestone{RunID: seed.run, Kind: domain.MilestonePublicationReady, InvocationID: &inv, RecordedAt: input.prBinding.RecordedAt},
				domain.RunMilestone{RunID: seed.run, Kind: domain.MilestoneVerificationStarted, InvocationID: &reverify, RecordedAt: at.Add(226 * time.Minute)},
				domain.RunMilestone{RunID: seed.run, Kind: domain.MilestoneExecutionOutcomeRecorded, InvocationID: &reverify, Outcome: &failed, RecordedAt: at.Add(228 * time.Minute)},
				domain.RunMilestone{RunID: seed.run, Kind: domain.MilestoneVerificationFailed, InvocationID: &reverify, RecordedAt: at.Add(230 * time.Minute)},
				domain.RunMilestone{RunID: seed.run, Kind: domain.MilestoneWorkUnitCompleted, InvocationID: &inv, RecordedAt: input.facts.completion.RecordedAt})
			input.externalReentries = []taskTimelineExternalReentry{{
				successor: domain.PublicationSuccessor{RunID: seed.run, PredecessorItemID: "ready-run-retry-1", ReviewRound: 2},
				predecessor: domain.AttentionItem{ID: "ready-run-retry-1", Conclusion: &domain.Conclusion{
					Cause: domain.ConcludedBySupersession, ConcludedAt: at.Add(225 * time.Minute),
				}},
				pr: domain.PRReference{Repo: "owner/repo", Number: 73},
				finding: domain.Finding{ID: "finding-external-1", RunID: seed.run, External: &domain.ExternalFindingProvenance{
					ReviewerLogin: "octocat", HeadSHA: strings.Repeat("b", 40),
				}},
			}}
		}
		inputs = append(inputs, input)
	}
	return task, inputs
}
