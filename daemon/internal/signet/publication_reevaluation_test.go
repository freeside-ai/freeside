package signet_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/exec/fake"
	"github.com/freeside-ai/freeside/daemon/internal/fakepublication"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

func TestRerunTrustEvaluationCommitsCommandResolutionAndIntentAtomically(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t)
	seedPublicationReevaluationAuthority(t, f)
	item := publicationBlockedFixture(t, f.item)
	if err := f.service.PutItem(ctx, item); err != nil {
		t.Fatal(err)
	}
	command := f.command("cmd-rerun", domain.ActionRerunTrustEvaluation)
	command.Payload.ItemID = item.ID
	command.Payload.ItemVersion = item.ItemVersion
	command.Payload.PRHeadSHA = item.PRHeadSHA
	command.Payload.ArtifactDigests = item.ArtifactDigests

	before := f.revision(t)
	result, err := f.service.Submit(ctx, command)
	if err != nil {
		t.Fatal(err)
	}
	if result.Revision != before+1 {
		t.Fatalf("result revision = %d, want %d", result.Revision, before+1)
	}
	key := signet.PublicationReevaluationKey(*item.Subject.RunID, command.CommandID)
	if err := f.store.Read(ctx, func(tx *store.ReadTx) error {
		storedItem, err := tx.GetAttentionItem(ctx, item.ID)
		if err != nil {
			return err
		}
		if storedItem.Status != domain.StatusResolved || storedItem.DecidedAt == nil ||
			storedItem.ItemVersion != item.ItemVersion+1 {
			t.Fatalf("resolved item = status %q version %d decided %v",
				storedItem.Status, storedItem.ItemVersion, storedItem.DecidedAt)
		}
		storedCommand, err := tx.GetCommand(ctx, command.CommandID)
		if err != nil {
			return err
		}
		entry, err := tx.GetOutbox(ctx, key)
		if err != nil {
			return err
		}
		request, err := signet.DecodePublicationReevaluationRequest(entry.Payload)
		if err != nil {
			return err
		}
		if storedCommand.Action != domain.ActionRerunTrustEvaluation ||
			entry.Kind != signet.PublicationReevaluationRequestedKind ||
			request.RunID != *item.Subject.RunID || request.ItemID != item.ID ||
			request.ItemVersion != item.ItemVersion || request.CommandID != command.CommandID ||
			request.PRHeadSHA != item.PRHeadSHA || request.TrustProfileDigest == "" ||
			request.ReviewRound != 1 {
			t.Fatalf("durable reevaluation = command %#v entry %#v request %#v",
				storedCommand, entry, request)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	replayBefore := f.revision(t)
	replayed, err := f.service.Submit(ctx, command)
	if err != nil {
		t.Fatal(err)
	}
	if replayed.Revision != result.Revision || f.revision(t) != replayBefore {
		t.Fatalf("replay revision = %d store %d, want %d unchanged",
			replayed.Revision, f.revision(t), result.Revision)
	}
	second := command
	second.CommandID = "cmd-rerun-second"
	if _, err := f.service.Submit(ctx, second); err == nil {
		t.Fatal("second decision succeeded, want ClosedItemError")
	} else {
		var closed *signet.ClosedItemError
		if !errors.As(err, &closed) {
			t.Fatalf("second decision error = %v, want ClosedItemError", err)
		}
	}
}

func TestRerunTrustEvaluationPreservesFakePublicationConclusion(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t)
	item := publicationBlockedFixture(t, f.item)
	item.ID = fakepublication.BlockedItemID(*item.Subject.RunID)
	if err := f.service.PutItem(ctx, item); err != nil {
		t.Fatal(err)
	}
	command := f.command("cmd-rerun-fake", domain.ActionRerunTrustEvaluation)
	command.Payload.ItemID = item.ID
	command.Payload.ItemVersion = item.ItemVersion
	command.Payload.PRHeadSHA = item.PRHeadSHA
	command.Payload.ArtifactDigests = item.ArtifactDigests

	if _, err := f.service.Submit(ctx, command); err != nil {
		t.Fatal(err)
	}
	if err := f.store.Read(ctx, func(tx *store.ReadTx) error {
		stored, err := tx.GetAttentionItem(ctx, item.ID)
		if err != nil {
			return err
		}
		if stored.Status != domain.StatusResolved || stored.ItemVersion != item.ItemVersion+1 {
			t.Fatalf("concluded fake item = status %q version %d", stored.Status, stored.ItemVersion)
		}
		if _, err := tx.GetCommand(ctx, command.CommandID); err != nil {
			return err
		}
		if _, err := tx.GetOutbox(ctx,
			signet.PublicationReevaluationKey(*item.Subject.RunID, command.CommandID),
		); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("fake reevaluation intent = %v, want ErrNotFound", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestRerunTrustEvaluationRejectsMalformedProductionActionSet(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t)
	item := publicationBlockedFixture(t, f.item)
	item.RequestedDecision = []domain.Action{domain.ActionRerunTrustEvaluation}
	if err := f.service.PutItem(ctx, item); err != nil {
		t.Fatal(err)
	}
	command := f.command("cmd-rerun-malformed-actions", domain.ActionRerunTrustEvaluation)
	command.Payload.ItemID = item.ID
	command.Payload.ItemVersion = item.ItemVersion
	command.Payload.PRHeadSHA = item.PRHeadSHA
	command.Payload.ArtifactDigests = item.ArtifactDigests

	if _, err := f.service.Submit(ctx, command); !errors.Is(err, domain.ErrParentKeyMismatch) {
		t.Fatalf("Submit error = %v, want ErrParentKeyMismatch", err)
	}
	if err := f.store.Read(ctx, func(tx *store.ReadTx) error {
		stored, err := tx.GetAttentionItem(ctx, item.ID)
		if err != nil {
			return err
		}
		if stored.Status != domain.StatusOpen || stored.ItemVersion != item.ItemVersion {
			t.Fatalf("rejected production item = status %q version %d", stored.Status, stored.ItemVersion)
		}
		if _, err := tx.GetCommand(ctx, command.CommandID); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("rejected production command = %v, want ErrNotFound", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestRerunTrustEvaluationRollsBackOnConflictingIntent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t)
	seedPublicationReevaluationAuthority(t, f)
	item := publicationBlockedFixture(t, f.item)
	if err := f.service.PutItem(ctx, item); err != nil {
		t.Fatal(err)
	}
	command := f.command("cmd-rerun-conflict", domain.ActionRerunTrustEvaluation)
	command.Payload.ItemID = item.ID
	command.Payload.ItemVersion = item.ItemVersion
	command.Payload.PRHeadSHA = item.PRHeadSHA
	command.Payload.ArtifactDigests = item.ArtifactDigests
	key := signet.PublicationReevaluationKey(*item.Subject.RunID, command.CommandID)
	if err := f.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		_, _, err := tx.EnqueueOutbox(ctx, key, signet.PublicationReevaluationRequestedKind, []byte(`{"forged":true}`))
		return err
	}); err != nil {
		t.Fatal(err)
	}

	if _, err := f.service.Submit(ctx, command); !errors.Is(err, store.ErrImmutableConflict) {
		t.Fatalf("Submit error = %v, want ErrImmutableConflict", err)
	}
	if err := f.store.Read(ctx, func(tx *store.ReadTx) error {
		stored, err := tx.GetAttentionItem(ctx, item.ID)
		if err != nil {
			return err
		}
		if stored.Status != domain.StatusOpen || stored.ItemVersion != item.ItemVersion || stored.DecidedAt != nil {
			t.Fatalf("rolled-back item = status %q version %d decided %v",
				stored.Status, stored.ItemVersion, stored.DecidedAt)
		}
		if _, err := tx.GetCommand(ctx, command.CommandID); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("rolled-back command = %v, want ErrNotFound", err)
		}
		entry, err := tx.GetOutbox(ctx, key)
		if err != nil {
			return err
		}
		if !bytes.Equal(entry.Payload, []byte(`{"forged":true}`)) {
			t.Fatalf("conflicting intent payload = %s", entry.Payload)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestRerunTrustEvaluationReverifiesFailedCandidateUnderCurrentProfile(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t)
	profile := seedPublicationReevaluationAuthority(t, f)
	seedCandidateAuthorization(t, f, profile, domain.VerificationFailed)
	item := publicationBlockedFixture(t, f.item)
	if err := f.service.PutItem(ctx, item); err != nil {
		t.Fatal(err)
	}
	command := f.command("cmd-reverify-same-profile", domain.ActionRerunTrustEvaluation)
	command.Payload.ItemID = item.ID
	command.Payload.ItemVersion = item.ItemVersion
	command.Payload.PRHeadSHA = item.PRHeadSHA
	command.Payload.ArtifactDigests = item.ArtifactDigests

	if _, err := f.service.Submit(ctx, command); err != nil {
		t.Fatalf("Submit after a failed verdict under the current profile: %v", err)
	}
	if err := f.store.Read(ctx, func(tx *store.ReadTx) error {
		stored, err := tx.GetAttentionItem(ctx, item.ID)
		if err != nil {
			return err
		}
		if stored.Status != domain.StatusResolved || stored.ItemVersion != item.ItemVersion+1 {
			t.Fatalf("accepted item = status %q version %d", stored.Status, stored.ItemVersion)
		}
		entry, err := tx.GetOutbox(ctx,
			signet.PublicationReevaluationKey(*item.Subject.RunID, command.CommandID),
		)
		if err != nil {
			return err
		}
		request, err := signet.DecodePublicationReevaluationRequest(entry.Payload)
		if err != nil {
			return err
		}
		if request.TrustProfileDigest != profile.ProfileDigest {
			t.Fatalf("pinned reevaluation profile = %q, want the unchanged %q",
				request.TrustProfileDigest, profile.ProfileDigest)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestRerunTrustEvaluationRefusesAfterConfirmedStopBeforeCleanup(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t)
	profile := seedPublicationReevaluationAuthority(t, f)
	seedCandidateAuthorization(t, f, profile, domain.VerificationFailed)
	item := publicationBlockedFixture(t, f.item)
	item.Reason = domain.PublicationBlockVerification
	if err := f.service.PutItem(ctx, item); err != nil {
		t.Fatal(err)
	}
	command := f.command("cmd-reverify-stopped", domain.ActionRerunTrustEvaluation)
	command.Payload.ItemID = item.ID
	command.Payload.ItemVersion = item.ItemVersion
	command.Payload.PRHeadSHA = item.PRHeadSHA
	command.Payload.ArtifactDigests = item.ArtifactDigests
	confirmStopWithoutCleanup(t, f, *item.Subject.RunID)
	before := f.revision(t)

	if _, err := f.service.Submit(ctx, command); !errors.Is(err, signet.ErrTaskStopped) {
		t.Fatalf("Submit on a stopped task's open card = %v, want ErrTaskStopped", err)
	}
	if got := f.revision(t); got != before {
		t.Fatalf("refused decision moved revision %d -> %d", before, got)
	}
	if err := f.store.Read(ctx, func(tx *store.ReadTx) error {
		stored, err := tx.GetAttentionItem(ctx, item.ID)
		if err != nil {
			return err
		}
		if stored.Status != domain.StatusOpen || stored.ItemVersion != item.ItemVersion || stored.DecidedAt != nil {
			t.Fatalf("refused item = status %q version %d decided %v",
				stored.Status, stored.ItemVersion, stored.DecidedAt)
		}
		if _, err := tx.GetCommand(ctx, command.CommandID); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("refused command = %v, want ErrNotFound", err)
		}
		if _, err := tx.GetOutbox(ctx,
			signet.PublicationReevaluationKey(*item.Subject.RunID, command.CommandID),
		); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("refused reevaluation intent = %v, want ErrNotFound", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestStoppedTaskVerifyAgainAnswers400ThenItsExpiry409(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t)
	profile := seedPublicationReevaluationAuthority(t, f)
	seedCandidateAuthorization(t, f, profile, domain.VerificationFailed)
	item := publicationBlockedFixture(t, f.item)
	item.Reason = domain.PublicationBlockVerification
	if err := f.service.PutItem(ctx, item); err != nil {
		t.Fatal(err)
	}
	payload := func(commandID string) *bytes.Reader {
		return bytes.NewReader(mustJSON(map[string]any{
			"command_id": commandID, "device_id": "device-1", "expected_entity_version": 1,
			"expected_bindings": map[string]string{},
			"payload": map[string]any{
				"item_id": item.ID, "action": domain.ActionRerunTrustEvaluation, "item_version": item.ItemVersion,
				"pr_head_sha": item.PRHeadSHA, "artifact_digests": []string{},
			},
		}))
	}
	confirmStopWithoutCleanup(t, f, *item.Subject.RunID)
	handler := signet.NewHTTPHandler(f.service, testAuthorizer)
	before := f.revision(t)

	pending := authenticatedRequest(t, handler, http.MethodPost, "/commands", payload("verify-again-pending"))
	var refusal map[string]any
	if err := json.Unmarshal(pending.Body.Bytes(), &refusal); err != nil {
		t.Fatalf("decode %q: %v", pending.Body.String(), err)
	}
	if message, _ := refusal["message"].(string); pending.Code != http.StatusBadRequest || len(refusal) != 1 ||
		!strings.Contains(message, signet.ErrTaskStopped.Error()) {
		t.Fatalf("Verify Again before cleanup = %d %s, want 400 naming the stopped task",
			pending.Code, pending.Body.String())
	}
	if got := f.revision(t); got != before {
		t.Fatalf("refused Verify Again moved revision %d -> %d", before, got)
	}

	var run domain.Run
	if err := f.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		run, err = tx.GetRun(ctx, *item.Subject.RunID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.store.Write(ctx, func(tx *store.WriteTx) error {
		retired, err := engine.RetireStoppedTaskItems(ctx, tx, run.TaskID)
		if err == nil && !slices.Contains(retired, item.ID) {
			t.Fatalf("retired %v, want the open Verify Again card among them", retired)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}

	expired := authenticatedRequest(t, handler, http.MethodPost, "/commands", payload("verify-again-expired"))
	var conflict struct {
		ReplacementItem signet.AttentionItemSnapshot `json:"replacement_item"`
	}
	if err := json.Unmarshal(expired.Body.Bytes(), &conflict); err != nil {
		t.Fatalf("decode %q: %v", expired.Body.String(), err)
	}
	replacement := conflict.ReplacementItem.Item
	if expired.Code != http.StatusConflict || replacement.Status != domain.StatusExpired ||
		replacement.Conclusion == nil || replacement.Conclusion.Reason != "This task was stopped." ||
		replacement.Reason != domain.PublicationBlockVerification {
		t.Fatalf("cached Verify Again after expiry = %d %s, want 409 with the expired card",
			expired.Code, expired.Body.String())
	}
	if err := f.store.Read(ctx, func(tx *store.ReadTx) error {
		for _, id := range []string{"verify-again-pending", "verify-again-expired"} {
			if _, err := tx.GetCommand(ctx, id); !errors.Is(err, store.ErrNotFound) {
				t.Fatalf("refused command %s = %v, want ErrNotFound", id, err)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func confirmStopWithoutCleanup(t *testing.T, f fixture, runID domain.RunID) {
	t.Helper()
	run := fixtureRun(t, f, runID)
	stopFixtureTask(t, f, run.TaskID, run.ProjectID, domain.TaskCancellationConfirmed)
}

func fixtureRun(t *testing.T, f fixture, runID domain.RunID) domain.Run {
	t.Helper()
	var run domain.Run
	if err := f.store.Read(context.Background(), func(tx *store.ReadTx) error {
		var err error
		run, err = tx.GetRun(context.Background(), runID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return run
}

func stopFixtureTask(t *testing.T, f fixture, taskID domain.TaskID, projectID domain.ProjectID, state domain.TaskCancellationState) {
	t.Helper()
	ctx := context.Background()
	serverState, err := f.store.ServerState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var stop domain.TaskCancellation
	if err := f.store.Write(ctx, func(tx *store.WriteTx) error {
		receipt, _, err := tx.StopTask(ctx, domain.StopTaskRequest{
			CommandID: "stop-" + string(taskID), DeviceID: f.device.ID, TaskID: taskID, ProjectID: projectID,
			ExpectedSyncEpoch: serverState.SyncEpoch, ExpectedEntityVersion: serverState.Revision,
		}, f.now.Add(time.Second))
		stop = receipt.Cancellation
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if state == domain.TaskCancellationRequested {
		return
	}
	if err := f.store.Write(ctx, func(tx *store.WriteTx) error {
		_, err := tx.AcknowledgeTaskCancellation(ctx, domain.TaskCancellationAcknowledgement{
			ID: "ack-" + stop.RequestID, RequestID: stop.RequestID, TargetDigest: stop.TargetDigest,
			State: state, EvidenceDigest: stop.TargetDigest, RecordedAt: f.now.Add(2 * time.Second),
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestStopRefusalLeavesOtherDecisionsAlone(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		stop func(t *testing.T, f fixture, item domain.AttentionItem) domain.AttentionItem
	}{
		{name: "stop requested", stop: func(t *testing.T, f fixture, item domain.AttentionItem) domain.AttentionItem {
			run := fixtureRun(t, f, *item.Subject.RunID)
			stopFixtureTask(t, f, run.TaskID, run.ProjectID, domain.TaskCancellationRequested)
			return item
		}},
		{name: "stop failed", stop: func(t *testing.T, f fixture, item domain.AttentionItem) domain.AttentionItem {
			run := fixtureRun(t, f, *item.Subject.RunID)
			stopFixtureTask(t, f, run.TaskID, run.ProjectID, domain.TaskCancellationFailed)
			return item
		}},
		{name: "another task stopped", stop: func(t *testing.T, f fixture, item domain.AttentionItem) domain.AttentionItem {
			other := domain.RunID("run-other-task")
			bound := item
			bound.Subject = domain.Subject{Type: domain.SubjectRun, ID: domain.SubjectID(other), RunID: &other}
			if err := f.store.Write(context.Background(), func(tx *store.WriteTx) error {
				return storetest.BindSubject(context.Background(), tx, &bound)
			}); err != nil {
				t.Fatal(err)
			}
			stopFixtureTask(t, f, *bound.Subject.TaskID, bound.ProjectID, domain.TaskCancellationConfirmed)
			return item
		}},
		{name: "run outside the target", stop: func(t *testing.T, f fixture, item domain.AttentionItem) domain.AttentionItem {
			ctx := context.Background()
			run := fixtureRun(t, f, *item.Subject.RunID)
			stopFixtureTask(t, f, run.TaskID, run.ProjectID, domain.TaskCancellationConfirmed)
			late := domain.RunID("run-after-stop")
			if err := f.store.Write(ctx, func(tx *store.WriteTx) error {
				return tx.PutRun(ctx, domain.Run{
					ID: late, TaskID: run.TaskID, ProjectID: run.ProjectID,
					SpecDigest: "sha256:spec", PolicyDigest: "sha256:policy", Stages: []domain.Stage{},
				})
			}); err != nil {
				t.Fatal(err)
			}
			moved := item
			moved.ID = domain.ProductionBlockedItemID(late)
			moved.Subject = domain.Subject{Type: domain.SubjectRun, ID: domain.SubjectID(late), RunID: &late}
			if err := f.service.PutItem(ctx, moved); err != nil {
				t.Fatal(err)
			}
			return moved
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			f := newFixture(t)
			profile := seedPublicationReevaluationAuthority(t, f)
			seedCandidateAuthorization(t, f, profile, domain.VerificationFailed)
			item := publicationBlockedFixture(t, f.item)
			if err := f.service.PutItem(ctx, item); err != nil {
				t.Fatal(err)
			}
			item = tc.stop(t, f, item)
			command := f.command("cmd-reverify-"+string(item.ID), domain.ActionRerunTrustEvaluation)
			command.Payload.ItemID = item.ID
			command.Payload.PRHeadSHA = item.PRHeadSHA
			if _, err := f.service.Submit(ctx, command); err != nil {
				t.Fatalf("Submit = %v, want the decision accepted", err)
			}
		})
	}
}

func TestConfirmedStopKeepsAcceptedDecisionReplay(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t)
	profile := seedPublicationReevaluationAuthority(t, f)
	seedCandidateAuthorization(t, f, profile, domain.VerificationFailed)
	item := publicationBlockedFixture(t, f.item)
	if err := f.service.PutItem(ctx, item); err != nil {
		t.Fatal(err)
	}
	command := f.command("cmd-reverify-before-stop", domain.ActionRerunTrustEvaluation)
	command.Payload.ItemID = item.ID
	command.Payload.PRHeadSHA = item.PRHeadSHA
	accepted, err := f.service.Submit(ctx, command)
	if err != nil {
		t.Fatal(err)
	}
	confirmStopWithoutCleanup(t, f, *item.Subject.RunID)
	before := f.revision(t)

	replayed, err := f.service.Submit(ctx, command)
	if err != nil || !reflect.DeepEqual(replayed, accepted) {
		t.Fatalf("exact replay after Stop = %+v, %v; want the accepted %+v", replayed, err, accepted)
	}
	changed := command
	changed.Payload.Message = "changed after the Stop"
	if _, err := f.service.Submit(ctx, changed); err == nil || errors.Is(err, signet.ErrTaskStopped) {
		t.Fatalf("changed replay after Stop = %v, want the replay rejection", err)
	}
	if got := f.revision(t); got != before {
		t.Fatalf("replays moved revision %d -> %d", before, got)
	}
}

func TestRerunTrustEvaluationRefusesPassedCandidateUntilProfileRevised(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t)
	profile := seedPublicationReevaluationAuthority(t, f)
	seedCandidateAuthorization(t, f, profile, domain.VerificationPassed)
	item := publicationBlockedFixture(t, f.item)
	if err := f.service.PutItem(ctx, item); err != nil {
		t.Fatal(err)
	}
	command := f.command("cmd-rerun-same-profile", domain.ActionRerunTrustEvaluation)
	command.Payload.ItemID = item.ID
	command.Payload.ItemVersion = item.ItemVersion
	command.Payload.PRHeadSHA = item.PRHeadSHA
	command.Payload.ArtifactDigests = item.ArtifactDigests
	before := f.revision(t)

	if _, err := f.service.Submit(ctx, command); !errors.Is(err, signet.ErrRerunNeedsRevisedTrustProfile) {
		t.Fatalf("Submit error = %v, want ErrRerunNeedsRevisedTrustProfile", err)
	}
	if got := f.revision(t); got != before {
		t.Fatalf("rejected reevaluation moved revision %d -> %d", before, got)
	}
	if err := f.store.Read(ctx, func(tx *store.ReadTx) error {
		stored, err := tx.GetAttentionItem(ctx, item.ID)
		if err != nil {
			return err
		}
		if stored.Status != domain.StatusOpen || stored.ItemVersion != item.ItemVersion || stored.DecidedAt != nil {
			t.Fatalf("rejected item = status %q version %d decided %v",
				stored.Status, stored.ItemVersion, stored.DecidedAt)
		}
		if _, err := tx.GetCommand(ctx, command.CommandID); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("rejected command = %v, want ErrNotFound", err)
		}
		if _, err := tx.GetOutbox(ctx,
			signet.PublicationReevaluationKey(*item.Subject.RunID, command.CommandID),
		); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("rejected intent = %v, want ErrNotFound", err)
		}
		latest, err := tx.LatestTrustProfile(ctx, profile.Repo)
		if err != nil {
			return err
		}
		if latest.ProfileDigest != profile.ProfileDigest {
			t.Fatalf("latest profile = %q, want %q", latest.ProfileDigest, profile.ProfileDigest)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	revised := configRecoveryTestProfile(t, "sha256:publication-reevaluation-review-revised")
	if revised.ProfileDigest == profile.ProfileDigest {
		t.Fatal("revised profile unexpectedly has the original digest")
	}
	revisedAt := f.now.Add(time.Minute)
	*f.now = revisedAt
	if err := f.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.RecordTrustProfile(ctx, revised, revisedAt)
	}); err != nil {
		t.Fatal(err)
	}
	review, err := domain.NewReviewRecord(domain.ReviewRecord{
		InvocationID: "publication-reevaluation-review-1", RunID: *item.Subject.RunID, Round: 1,
		Admission:           fake.RecordAdmission(domain.RoleReviewer, *item.Subject.RunID, "publication-reevaluation-review-1"),
		ConfigurationDigest: domain.Digest("sha256:" + strings.Repeat("c", 64)),
		InstructionDigest:   domain.Digest("sha256:" + strings.Repeat("d", 64)),
		BaseSHA:             "beefcafe", HeadSHA: item.PRHeadSHA,
		CompletedAt:        revisedAt,
		CompletionEvidence: domain.Digest("sha256:" + strings.Repeat("e", 64)),
		Outcome:            domain.ReviewClean,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.Write(ctx, func(tx *store.WriteTx) error {
		if err := tx.PutRun(ctx, domain.Run{
			ID: *item.Subject.RunID, ProjectID: item.ProjectID,
			SpecDigest: "sha256:spec", PolicyDigest: "sha256:policy",
		}); err != nil {
			return err
		}
		return tx.PutReviewRecord(ctx, review, nil)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.Submit(ctx, command); err != nil {
		t.Fatalf("Submit after profile revision: %v", err)
	}
	if err := f.store.Read(ctx, func(tx *store.ReadTx) error {
		stored, err := tx.GetAttentionItem(ctx, item.ID)
		if err != nil {
			return err
		}
		if stored.Status != domain.StatusResolved || stored.ItemVersion != item.ItemVersion+1 {
			t.Fatalf("accepted item = status %q version %d", stored.Status, stored.ItemVersion)
		}
		entry, err := tx.GetOutbox(ctx,
			signet.PublicationReevaluationKey(*item.Subject.RunID, command.CommandID),
		)
		if err != nil {
			return err
		}
		request, err := signet.DecodePublicationReevaluationRequest(entry.Payload)
		if err != nil {
			return err
		}
		if request.TrustProfileDigest != revised.ProfileDigest || request.ReviewRound != 2 {
			t.Fatalf("pinned reevaluation = profile %q round %d, want %q round 2",
				request.TrustProfileDigest, request.ReviewRound, revised.ProfileDigest)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func seedPublicationReevaluationAuthority(t *testing.T, f fixture) domain.AutomationTrustProfile {
	t.Helper()
	ctx := context.Background()
	profile := configRecoveryTestProfile(t, "sha256:publication-reevaluation-review")
	project, err := domain.NewProject(f.item.ProjectID, profile.Repo, profile.RepositoryID)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		if err := tx.RegisterProject(ctx, project); err != nil {
			return err
		}
		return tx.RecordTrustProfile(ctx, profile, *f.now)
	}); err != nil {
		t.Fatal(err)
	}
	return profile
}

func seedCandidateAuthorization(
	t *testing.T, f fixture, profile domain.AutomationTrustProfile, outcome domain.VerificationOutcome,
) {
	t.Helper()
	ctx := context.Background()
	authorization, err := domain.NewCandidateAuthorization(domain.CandidateAuthorizationInput{
		Repo: profile.Repo, BaseSHA: "beefcafe", HeadSHA: f.item.PRHeadSHA,
		ImportResultDigest:       "sha256:publication-reevaluation-import",
		VerificationRecipeDigest: "sha256:publication-reevaluation-recipe",
		EvidenceSnapshotDigest:   "sha256:publication-reevaluation-evidence",
		VerificationOutcome:      outcome,
		TrustProfileDigest:       profile.ProfileDigest,
		InvocationID:             "publication-reevaluation-original",
		CreatedAt:                f.now.Add(-time.Minute),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.RecordCandidateAuthorization(ctx, authorization)
	}); err != nil {
		t.Fatal(err)
	}
}

func publicationBlockedFixture(t *testing.T, base domain.AttentionItem) domain.AttentionItem {
	t.Helper()
	runID := domain.RunID("run-1")
	item, err := domain.NewAttentionItem(domain.AttentionItemInput{
		ID: domain.ProductionBlockedItemID(runID), ProjectID: base.ProjectID,
		Subject: domain.Subject{Type: domain.SubjectRun, ID: domain.SubjectID(runID), RunID: &runID},
		Type:    domain.AttentionPublishBlocked, Priority: domain.PriorityHigh,
		Reason: domain.PublicationBlockTrust,
		RequestedDecision: []domain.Action{
			domain.ActionRerunTrustEvaluation, domain.ActionInspectTrustFailure, domain.ActionStop,
		},
		PRHeadSHA: base.PRHeadSHA, ItemVersion: 1,
		InterruptionClass: domain.InterruptionExceptional, Status: domain.StatusOpen,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return item
}

func TestPublicationReevaluationIdentityRoundTrips(t *testing.T) {
	t.Parallel()
	runID := domain.RunID("run/with/reevaluation/segments")
	commandID := "command/with/slash"
	key := signet.PublicationReevaluationKey(runID, commandID)
	gotRunID, gotCommandID, ok := signet.PublicationReevaluationCoordinates(key)
	if !ok || gotRunID != runID || gotCommandID != commandID {
		t.Fatalf("key round trip = %q, %q, %v", gotRunID, gotCommandID, ok)
	}
	itemID := signet.ReevaluatedBlockedItemID(runID, commandID)
	gotRunID, gotCommandID, ok = signet.ReevaluatedBlockedItemCoordinates(itemID)
	if !ok || gotRunID != runID || gotCommandID != commandID {
		t.Fatalf("item round trip = %q, %q, %v", gotRunID, gotCommandID, ok)
	}
	for _, malformed := range []struct {
		name string
		key  string
		item domain.ItemID
	}{
		{
			name: "noncanonical trailing bits",
			key:  "production-reevaluation/cnVuLTF/command",
			item: "production-publish-blocked-reevaluation/cnVuLTF/command",
		},
		{
			name: "ignored newline",
			key:  "production-reevaluation/cnVuLTE\n/command",
			item: "production-publish-blocked-reevaluation/cnVuLTE\n/command",
		},
	} {
		t.Run(malformed.name, func(t *testing.T) {
			if _, _, ok := signet.PublicationReevaluationCoordinates(malformed.key); ok {
				t.Fatalf("malformed key %q accepted", malformed.key)
			}
			if _, _, ok := signet.ReevaluatedBlockedItemCoordinates(malformed.item); ok {
				t.Fatalf("malformed item %q accepted", malformed.item)
			}
		})
	}
	payload, err := json.Marshal(signet.PublicationReevaluationRequest{
		RunID: runID, ItemID: itemID, ItemVersion: 1, CommandID: commandID, PRHeadSHA: "cafebabe",
		TrustProfileDigest: "sha256:profile", ReviewRound: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := signet.DecodePublicationReevaluationRequest(append(payload, 'x')); err == nil {
		t.Fatal("trailing payload accepted")
	}
	entry := store.QueueEntry{
		IdempotencyKey: key,
		Kind:           signet.PublicationReevaluationRequestedKind,
		Payload:        payload,
	}
	if digests, err := signet.PublicationReevaluationBackupPayloadDigests(entry); err != nil || len(digests) != 0 {
		t.Fatalf("backup payload digests = %v, %v", digests, err)
	}
	entry.IdempotencyKey = signet.PublicationReevaluationKey("foreign-run", commandID)
	if _, err := signet.PublicationReevaluationBackupPayloadDigests(entry); !errors.Is(err, domain.ErrParentKeyMismatch) {
		t.Fatalf("retargeted backup payload error = %v, want ErrParentKeyMismatch", err)
	}
	entry.IdempotencyKey = key
	entry.Kind = "foreign-kind"
	if _, err := signet.PublicationReevaluationBackupPayloadDigests(entry); !errors.Is(err, domain.ErrParentKeyMismatch) {
		t.Fatalf("foreign-kind backup payload error = %v, want ErrParentKeyMismatch", err)
	}
	completion := signet.PublicationReevaluationCompletion{
		RunID: runID, CommandID: commandID, IntentKey: key,
		Outcome: signet.PublicationReevaluationPublished, PRHeadSHA: "cafebabe",
		EvidenceItemID: itemID, EvidenceItemVersion: 2,
		TerminalInvocationID: signet.PublicationReevaluationTerminalInvocationID(commandID),
	}
	completionPayload, err := signet.EncodePublicationReevaluationCompletion(completion)
	if err != nil {
		t.Fatal(err)
	}
	completionEntry := store.QueueEntry{
		IdempotencyKey: signet.PublicationReevaluationCompletionKey(commandID),
		Kind:           signet.PublicationReevaluationCompletedKind, Payload: completionPayload,
		Status: "dispatched",
	}
	if digests, err := signet.PublicationReevaluationCompletionBackupPayloadDigests(completionEntry); err != nil || len(digests) != 0 {
		t.Fatalf("completion backup payload digests = %v, %v", digests, err)
	}
	completionEntry.Status = "pending"
	if _, err := signet.PublicationReevaluationCompletionBackupPayloadDigests(completionEntry); !errors.Is(err, domain.ErrParentKeyMismatch) {
		t.Fatalf("pending completion backup error = %v, want ErrParentKeyMismatch", err)
	}
	retargeted := completion
	retargeted.TerminalInvocationID = "inv-original-production-terminal"
	retargetedPayload, err := json.Marshal(retargeted)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := signet.DecodePublicationReevaluationCompletion(retargetedPayload); !errors.Is(err, domain.ErrParentKeyMismatch) {
		t.Fatalf("retargeted terminal error = %v, want ErrParentKeyMismatch", err)
	}
}

func TestPublicationReevaluationCompletionCodecRefusesIncompleteAndUnknownFields(t *testing.T) {
	t.Parallel()
	commandID := "command-1"
	complete := signet.PublicationReevaluationCompletion{
		RunID: "run-1", CommandID: commandID, IntentKey: signet.PublicationReevaluationKey("run-1", commandID),
		Outcome: signet.PublicationReevaluationPublished, PRHeadSHA: "cafebabe",
		EvidenceItemID: signet.ReevaluatedBlockedItemID("run-1", commandID), EvidenceItemVersion: 2,
		TerminalInvocationID: signet.PublicationReevaluationTerminalInvocationID(commandID),
	}
	incomplete := complete
	incomplete.EvidenceItemID = ""
	if _, err := signet.EncodePublicationReevaluationCompletion(incomplete); !errors.Is(err, domain.ErrParentKeyMismatch) {
		t.Fatalf("encode incomplete completion = %v, want ErrParentKeyMismatch", err)
	}
	payload, err := signet.EncodePublicationReevaluationCompletion(complete)
	if err != nil {
		t.Fatal(err)
	}
	withUnknown := append(bytes.TrimSuffix(payload, []byte("}")), []byte(`,"unknown":true}`)...)
	if _, err := signet.DecodePublicationReevaluationCompletion(withUnknown); !errors.Is(err, domain.ErrParentKeyMismatch) {
		t.Fatalf("decode with an unknown field = %v, want ErrParentKeyMismatch", err)
	}
}

func TestReevaluatedBlockedItemIDGivesEachAttemptItsOwnItem(t *testing.T) {
	t.Parallel()
	runID := domain.RunID("run-1")
	first := signet.ReevaluatedBlockedItemID(runID, "command-1")
	second := signet.ReevaluatedBlockedItemID(runID, "command-2")
	if first == second || first == domain.ProductionBlockedItemID(runID) || second == domain.ProductionBlockedItemID(runID) {
		t.Fatalf("item IDs %q and %q share a namespace with each other or the run's blocked item", first, second)
	}
	for itemID, want := range map[domain.ItemID]string{first: "command-1", second: "command-2"} {
		if gotRunID, gotCommandID, ok := signet.ReevaluatedBlockedItemCoordinates(itemID); !ok || gotRunID != runID || gotCommandID != want {
			t.Fatalf("coordinates of %q = %q, %q, %v; want %q, %q", itemID, gotRunID, gotCommandID, ok, runID, want)
		}
	}
}

const reevaluationRequestMembers = `"run_id":"run-a","item_id":"item-a","item_version":1,"command_id":"cmd-a",` +
	`"pr_head_sha":"cafebabe","trust_profile_digest":"sha256:profile","review_round":1`

func TestDecodePublicationReevaluationRequestRefusesUnknownAndDuplicateMembers(t *testing.T) {
	t.Parallel()
	if _, err := signet.DecodePublicationReevaluationRequest([]byte(`{` + reevaluationRequestMembers + `}`)); err != nil {
		t.Fatalf("well-formed request refused: %v", err)
	}
	for name, payload := range map[string]string{
		"unknown member":   `{` + reevaluationRequestMembers + `,"approved":true}`,
		"duplicate member": `{` + reevaluationRequestMembers + `,"run_id":"run-b"}`,
	} {
		if _, err := signet.DecodePublicationReevaluationRequest([]byte(payload)); !errors.Is(err, domain.ErrParentKeyMismatch) {
			t.Errorf("%s: error = %v, want ErrParentKeyMismatch", name, err)
		}
	}
}
