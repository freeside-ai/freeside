package signet_test

import (
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func confirmTeardown(t *testing.T, s *store.Store, requestID string) {
	t.Helper()
	if err := s.Write(t.Context(), func(tx *store.WriteTx) error {
		cancellation, err := tx.GetTaskCancellation(t.Context(), requestID)
		if err != nil {
			return err
		}
		_, err = tx.AcknowledgeTaskCancellation(t.Context(), domain.TaskCancellationAcknowledgement{
			ID: "ack-teardown", RequestID: requestID, TargetDigest: cancellation.TargetDigest,
			State: domain.TaskCancellationConfirmed, EvidenceDigest: domain.Digest("sha256:" + strings.Repeat("6", 64)),
			RecordedAt: time.Now().UTC(),
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func commitDeletion(t *testing.T, s *store.Store, id domain.TaskID, project domain.ProjectID) {
	t.Helper()
	state, err := s.ServerState(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var receipt domain.DeleteTaskReceipt
	if err := s.Write(t.Context(), func(tx *store.WriteTx) error {
		var err error
		receipt, _, err = tx.DeleteTask(t.Context(), domain.DeleteTaskRequest{
			CommandID: "delete-" + string(id), DeviceID: "device-1", TaskID: id, ProjectID: project,
			ExpectedSyncEpoch: state.SyncEpoch, ExpectedEntityVersion: state.Revision,
		}, time.Now().UTC())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if receipt.CancellationRequestID != nil {
		confirmTeardown(t, s, *receipt.CancellationRequestID)
	}
}

func TestCommandsNamingADeletedTaskAreNotFound(t *testing.T) {
	t.Parallel()
	svc, s, id := newOperatorService(t, signet.WithTaskLineChanger(engineTaskLineChanger), withOperatorCatalog,
		signet.WithParkedTaskMover(fakeParkedTaskMover))
	commitDeletion(t, s, id, "project-1")
	before := serverRevision(t, s)
	for _, command := range []signet.ClientCommand{
		lineCommand("line", id, new("codex-primary")), moveCommand("move", id, "move-claude/claude_code"),
	} {
		if _, err := svc.Submit(t.Context(), command); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("%s on a deleted task = %v, want ErrNotFound", command.Kind, err)
		}
	}
	if after := serverRevision(t, s); after != before {
		t.Fatalf("refused commands moved the revision %d to %d", before, after)
	}
}

type ownedEntities struct {
	proposalDecisionFixture
	service *signet.Service
	handler http.Handler
	taskID  domain.TaskID
	card    domain.AttentionItem
}

func newOwnedEntities(t *testing.T) ownedEntities {
	t.Helper()
	ctx := t.Context()
	f := newProposalDecisionFixture(t)
	seedSyncResources(t, f.fixture)
	seedWriterPrerequisites(t, f.store)
	seedCordonedWriter(t, f.store, "run-owned", "writer-owned")
	var run domain.Run
	if err := f.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		run, err = tx.GetRun(ctx, "run-owned")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	conversation := domain.Conversation{ID: "conv-owned", Status: domain.ConversationIdle}
	card, err := domain.NewAttentionItem(domain.AttentionItemInput{
		ID: "item-owned", ProjectID: run.ProjectID,
		Subject: domain.Subject{Type: domain.SubjectRun, ID: domain.SubjectID(run.ID), RunID: &run.ID, TaskID: &run.TaskID},
		Type:    domain.AttentionReadyForFinalReview, Priority: domain.PriorityNormal, Reason: "ready for review",
		RequestedDecision: []domain.Action{domain.ActionOpenPR, domain.ActionDismiss}, PRHeadSHA: "cafebabe",
		PRReference: &domain.PRReference{Repo: "owner/repo", Number: 7}, ItemVersion: 1,
		InterruptionClass: domain.InterruptionPlannedGate, Status: domain.StatusOpen, ConversationID: &conversation.ID,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.Write(ctx, func(tx *store.WriteTx) error {
		names, err := tx.DisplayNamesFor(ctx, card.ProjectID, card.Subject)
		if err != nil {
			return err
		}
		card.DisplayNames = names
		if err := tx.PutConversation(ctx, conversation); err != nil {
			return err
		}
		if err := tx.PutAttentionItem(ctx, card); err != nil {
			return err
		}
		if err := tx.PutAttentionDelivery(ctx, domain.AttentionDelivery{
			ItemID: card.ID, DeviceID: "device-1", Channel: "ntfy", Attempt: 1,
			SubmittedAt: *f.now, Status: domain.DeliverySubmitted,
		}); err != nil {
			return err
		}
		for id, item := range map[domain.ScheduleID]domain.AttentionItem{"schedule-owned": card, "schedule-other": f.fixture.item} {
			schedule, err := domain.NewSchedule(domain.ScheduleInput{
				ID: id, ProjectID: item.ProjectID, Kind: domain.SchedulePRChecksDeadline,
				Subject: domain.ScheduleSubject{
					Type: domain.ScheduleSubjectAttentionItem, ItemID: &item.ID, ItemVersion: &item.ItemVersion,
				},
				RunID: item.Subject.RunID, PolicyDigest: new(domain.Digest("sha256:policy")),
				CreatedAt: *f.now, FireAt: new(f.now.Add(time.Minute)),
			})
			if err != nil {
				return err
			}
			if err := tx.PutSchedule(ctx, schedule); err != nil {
				return err
			}
		}
		return tx.PutReviewRequest(ctx, domain.ReviewRequestRecord{
			InvocationID: "review-owned", RunID: run.ID, Round: 1,
			BaseSHA: strings.Repeat("a", 40), HeadSHA: strings.Repeat("b", 40), RequestedAt: *f.now,
		})
	}); err != nil {
		t.Fatal(err)
	}
	live := signet.LiveTranscriptReader(&stubLive{
		availability: signet.InvocationTranscriptLive, live: &signet.LiveTranscript{Records: []byte("{}\n"), End: 3},
	})
	service := signet.NewService(f.store, signet.WithBlobStore(f.blobs),
		signet.WithClock(func() time.Time { return *f.now }),
		signet.WithWriterMessages(func() signet.WriterMessageSender { return &fakeWriterSender{} }),
		signet.WithLiveTranscripts(func() signet.LiveTranscriptReader { return live }))
	return ownedEntities{
		proposalDecisionFixture: f, service: service, handler: signet.NewHTTPHandler(service, testAuthorizer),
		taskID: run.TaskID, card: card,
	}
}

func snapshotIDs[T any, ID ~string](values []T, id func(T) ID) []string {
	ids := make([]string, len(values))
	for i, value := range values {
		ids[i] = string(id(value))
	}
	slices.Sort(ids)
	return ids
}

func (f ownedEntities) listed(t *testing.T) map[string][]string {
	t.Helper()
	ctx := t.Context()
	bootstrap, err := f.service.Bootstrap(ctx)
	if err != nil {
		t.Fatal(err)
	}
	items, err := f.service.ListAttentionItems(ctx)
	if err != nil {
		t.Fatal(err)
	}
	runs, err := f.service.ListRuns(ctx)
	if err != nil {
		t.Fatal(err)
	}
	schedules, err := f.service.ListSchedules(ctx)
	if err != nil {
		t.Fatal(err)
	}
	itemID := func(s signet.AttentionItemSnapshot) domain.ItemID { return s.Item.ID }
	runID := func(s signet.RunSnapshot) domain.RunID { return s.Run.ID }
	scheduleID := func(s signet.ScheduleSnapshot) domain.ScheduleID { return s.Schedule.ID }
	return map[string][]string{
		"bootstrap tasks": snapshotIDs(bootstrap.Tasks, func(s signet.TaskSnapshot) domain.TaskID { return s.Task.ID }),
		"bootstrap items": snapshotIDs(bootstrap.AttentionItems, itemID),
		"bootstrap deliveries": snapshotIDs(bootstrap.AttentionDeliveries,
			func(s signet.AttentionDeliverySnapshot) domain.ItemID { return s.Delivery.ItemID }),
		"bootstrap runs": snapshotIDs(bootstrap.Runs, runID),
		"bootstrap conversations": snapshotIDs(bootstrap.Conversations,
			func(s signet.ConversationSnapshot) domain.ConversationID { return s.Conversation.ID }),
		"bootstrap schedules": snapshotIDs(bootstrap.Schedules, scheduleID),
		"items":               snapshotIDs(items, itemID),
		"runs":                snapshotIDs(runs, runID),
		"schedules":           snapshotIDs(schedules, scheduleID),
	}
}

func TestEveryReadHidesADeletedTaskAndWhatItOwns(t *testing.T) {
	t.Parallel()
	f := newOwnedEntities(t)
	const item, run = "/attention/items/item-owned", "/runs/run-owned"
	reads := []string{
		item, item + "/deliveries", run, run + "/timeline", run + "/review/1/evidence",
		run + "/invocations/writer-owned/transcript", "/tasks/" + string(f.taskID) + "/timeline", "/conversations/conv-owned",
	}
	status := func(path string) int {
		return authenticatedRequest(t, f.handler, http.MethodGet, path, nil).Code
	}
	for _, path := range reads {
		if code := status(path); code != http.StatusOK {
			t.Fatalf("GET %s before the deletion = %d, want 200", path, code)
		}
	}
	registerAndDerive(t, fixture{service: f.service, item: f.card}, "device-1", f.card.RequestedDecision)
	owned := map[string]string{
		"bootstrap tasks": string(f.taskID), "bootstrap items": "item-owned", "bootstrap deliveries": "item-owned",
		"bootstrap runs": "run-owned", "bootstrap conversations": "conv-owned", "bootstrap schedules": "schedule-owned",
		"items": "item-owned", "runs": "run-owned", "schedules": "schedule-owned",
	}
	before := f.listed(t)
	commitDeletion(t, f.store, f.taskID, "proj-1")
	after := f.listed(t)
	for list, id := range owned {
		if !slices.Contains(before[list], id) {
			t.Errorf("%s before the deletion = %v, want %s in it", list, before[list], id)
		}
		want := slices.DeleteFunc(slices.Clone(before[list]), func(listed string) bool { return listed == id })
		if len(want) == 0 || !slices.Equal(after[list], want) {
			t.Errorf("%s after the deletion = %v, want the other tasks' %v", list, after[list], want)
		}
	}
	for _, path := range reads {
		if code := status(path); code != http.StatusNotFound {
			t.Errorf("GET %s after the deletion = %d, want 404", path, code)
		}
	}
	if _, err := f.service.DeriveActionSurface(t.Context(), "device-1", f.card.ID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("action surface of a deleted task's item = %v, want ErrNotFound", err)
	}
	if _, err := f.service.RecordDeliveryOpened(t.Context(), f.card.ID, "device-1", "ntfy", 1); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("opened report on a deleted task's item = %v, want ErrNotFound", err)
	}
	revision := f.revision(t)
	for _, command := range []signet.ClientCommand{
		commandOn(f.card, "decide-owned", domain.ActionDismiss),
		writerMessageCommand("message-owned", "run-owned", "writer-owned", "hello"),
	} {
		if _, err := f.service.Submit(t.Context(), command); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("%s on what a deleted task owns = %v, want ErrNotFound", command.CommandID, err)
		}
	}
	if now := f.revision(t); now != revision {
		t.Errorf("refused commands moved the revision %d to %d", revision, now)
	}
}

func TestProposalFactsOfADeletedTaskAreNotFound(t *testing.T) {
	t.Parallel()
	f := newOwnedEntities(t)
	filing := newFilingFixture(t)
	for path, owner := range map[string]struct {
		ownedEntities
		item domain.AttentionItem
		run  domain.RunID
	}{
		"task-proposal": {f, f.item, f.policy.RunID},
		"effect-proposal": {ownedEntities{
			proposalDecisionFixture: proposalDecisionFixture{fixture: filing.fixture}, service: filing.service,
			handler: signet.NewHTTPHandler(filing.service, testAuthorizer),
		}, filing.item, "filing-policy-run"},
	} {
		target := "/attention/items/" + url.PathEscape(string(owner.item.ID)) + "/" + path
		if r := authenticatedRequest(t, owner.handler, http.MethodGet, target, nil); r.Code != http.StatusOK {
			t.Fatalf("%s before the deletion = %d %s, want 200", path, r.Code, r.Body.String())
		}
		run, err := owner.service.GetRun(t.Context(), owner.run)
		if err != nil {
			t.Fatal(err)
		}
		commitDeletion(t, owner.store, run.Run.TaskID, "proj-1")
		if r := authenticatedRequest(t, owner.handler, http.MethodGet, target, nil); r.Code != http.StatusNotFound {
			t.Errorf("%s after the deletion = %d %s, want 404", path, r.Code, r.Body.String())
		}
	}
}
