package signet_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/exec/fake"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

type convFixture struct {
	service *signet.Service
	store   *store.Store
	blobs   *signet.BlobStore
	item    domain.AttentionItem
	dbPath  string
	blobDir string
	now     *time.Time
	close   func()
}

func newConversationFixture(t *testing.T) *convFixture {
	t.Helper()
	dir := t.TempDir()
	f := openConversationService(t, dir+"/signet.db", dir+"/blobs")

	runID := domain.RunID("run-1")
	start := *f.now
	expires := start.Add(24 * time.Hour)
	item, err := domain.NewAttentionItem(domain.AttentionItemInput{
		ID: "item-d", ProjectID: "proj-1",
		Subject: domain.Subject{Type: domain.SubjectRun, ID: "run-1", RunID: &runID},
		Type:    domain.AttentionSpecApproval, Priority: domain.PriorityNormal,
		Reason:            "the run's spec awaits approval",
		RequestedDecision: []domain.Action{domain.ActionApprove, domain.ActionDiscuss, domain.ActionStop},
		ItemVersion:       1,
		InterruptionClass: domain.InterruptionPlannedGate,
		ExpiresWhen:       &expires, Status: domain.StatusOpen,
	}, nil)
	if err != nil {
		t.Fatalf("NewAttentionItem: %v", err)
	}
	ctx := context.Background()
	if err := f.store.Write(ctx, func(tx *store.WriteTx) error { return storetest.BindSubject(ctx, tx, &item) }); err != nil {
		t.Fatal(err)
	}
	if err := f.service.PutItem(ctx, item); err != nil {
		t.Fatalf("seed item: %v", err)
	}
	device := domain.Device{
		ID: "device-1", DisplayName: "Ben's iPhone",
		Status: domain.DeviceActive, PairedAt: start,
	}
	if err := f.store.Write(ctx, func(tx *store.WriteTx) error { return tx.PutDevice(ctx, device) }); err != nil {
		t.Fatalf("seed device: %v", err)
	}
	f.item = item
	return f
}

func openConversationService(t *testing.T, dbPath, blobDir string) *convFixture {
	t.Helper()
	s := storetest.Open(t, dbPath, store.Options{})
	closed := false
	t.Cleanup(func() {
		if closed {
			return
		}
		if err := s.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
		closed = true
	})
	blobs, err := signet.NewBlobStore(blobDir)
	if err != nil {
		t.Fatalf("NewBlobStore: %v", err)
	}
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	f := &convFixture{store: s, blobs: blobs, dbPath: dbPath, blobDir: blobDir, now: &now}
	f.service = signet.NewService(s,
		signet.WithPairingKey(testPairingKey),
		signet.WithBlobStore(blobs),
		signet.WithClock(func() time.Time { return now }),
	)
	f.close = func() {
		if closed {
			return
		}
		if err := s.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
		closed = true
	}
	return f
}

func (f *convFixture) discussCommand(commandID, message string, attachments []domain.Digest, expectedVersion int64, itemVersion int) signet.ClientCommand {
	return signet.ClientCommand{
		CommandID: commandID, DeviceID: "device-1", ExpectedEntityVersion: expectedVersion,
		Payload: signet.DecisionPayload{
			ItemID: f.item.ID, Action: domain.ActionDiscuss, ItemVersion: itemVersion,
			PRHeadSHA: f.item.PRHeadSHA, ArtifactDigests: f.item.ArtifactDigests,
			Message: message, Attachments: attachments,
		},
	}
}

func (f *convFixture) revision(t *testing.T) int64 {
	t.Helper()
	state, err := f.store.ServerState(context.Background())
	if err != nil {
		t.Fatalf("ServerState: %v", err)
	}
	return state.Revision
}

func (f *convFixture) conversationSnapshot(t *testing.T, id domain.ConversationID) signet.ConversationSnapshot {
	t.Helper()
	snapshot, err := f.service.GetConversation(context.Background(), id)
	if err != nil {
		t.Fatalf("GetConversation(%s): %v", id, err)
	}
	return snapshot
}

func completeInvocation(t *testing.T, f *convFixture, driver *fake.StageDriver, id domain.InvocationID, summary string, artifacts []domain.Digest) exec.StageResult {
	t.Helper()
	ctx := context.Background()
	driver.Script(id, fake.StageScript{
		RunningInspects: 1,
		Outcome:         fake.OutcomeComplete,
		Result:          exec.StageResult{Summary: summary, Artifacts: artifacts},
	})
	dispatched, err := f.service.DispatchPendingInvocations(ctx, driver)
	if err != nil {
		t.Fatalf("DispatchPendingInvocations: %v", err)
	}
	if dispatched != 1 {
		t.Fatalf("dispatched = %d, want 1", dispatched)
	}
	for range 4 {
		status, err := driver.Inspect(ctx, id)
		if err != nil {
			t.Fatalf("Inspect: %v", err)
		}
		if status.Status == exec.StatusCompleted {
			break
		}
	}
	result, err := driver.Collect(ctx, id)
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	return result
}

func TestDiscussRecoverySingleAcceptedResult(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newConversationFixture(t)
	driverDir := t.TempDir()

	result, err := f.service.Submit(ctx, f.discussCommand("cmd-d1", "why does the retry back off twice?", nil, 1, 1))
	if err != nil {
		t.Fatalf("Submit(discuss): %v", err)
	}
	if result.Record.Action != domain.ActionDiscuss {
		t.Fatalf("recorded action = %q", result.Record.Action)
	}

	f.close()
	f2 := openConversationService(t, f.dbPath, f.blobDir)
	f2.item = f.item
	driver, err := fake.NewStageDriverAt(driverDir)
	if err != nil {
		t.Fatalf("NewStageDriverAt: %v", err)
	}

	invocationID := domain.InvocationID("inv-cmd-d1")
	collected := completeInvocation(t, f2, driver, invocationID, "the backoff doubles by design", nil)
	if collected.Status != exec.StatusCompleted {
		t.Fatalf("collected status = %q", collected.Status)
	}

	dispatched, err := f2.service.DispatchPendingInvocations(ctx, driver)
	if err != nil {
		t.Fatalf("second dispatch: %v", err)
	}
	if dispatched != 0 {
		t.Fatalf("second dispatch = %d intents, want 0", dispatched)
	}
	if err := driver.Start(ctx, invocationID, exec.StartSpec{}); !errors.Is(err, exec.ErrDuplicateStart) {
		t.Fatalf("duplicate Start = %v, want ErrDuplicateStart", err)
	}

	if err := f2.service.AcceptAgentCompletion(ctx, invocationID, signet.AgentReply{Body: collected.Summary}); err != nil {
		t.Fatalf("AcceptAgentCompletion: %v", err)
	}
	afterAccept := f2.revision(t)
	if err := f2.service.AcceptAgentCompletion(ctx, invocationID, signet.AgentReply{Body: collected.Summary}); err != nil {
		t.Fatalf("duplicate AcceptAgentCompletion: %v", err)
	}
	if again := f2.revision(t); again != afterAccept {
		t.Fatalf("duplicate acceptance moved the revision %d → %d", afterAccept, again)
	}

	snapshot := f2.conversationSnapshot(t, "conv-item-d")
	if len(snapshot.Conversation.Messages) != 2 {
		t.Fatalf("messages = %d, want 2 (one user turn, one accepted agent result)", len(snapshot.Conversation.Messages))
	}
	if snapshot.Conversation.Status != domain.ConversationIdle {
		t.Fatalf("conversation status = %q, want idle", snapshot.Conversation.Status)
	}
	if err := f2.store.Read(ctx, func(tx *store.ReadTx) error {
		if err := signet.AuthenticateAgentCompletion(
			ctx, tx, invocationID, signet.AgentReply{Body: collected.Summary},
		); err != nil {
			return fmt.Errorf("authenticate accepted completion: %w", err)
		}
		if err := signet.AuthenticateAgentCompletion(
			ctx, tx, invocationID, signet.AgentReply{Body: "forged reply"},
		); !errors.Is(err, domain.ErrParentKeyMismatch) {
			return fmt.Errorf("authenticate forged completion = %w, want ErrParentKeyMismatch", err)
		}
		item, err := tx.GetAttentionItem(ctx, f.item.ID)
		if err != nil {
			return err
		}
		if item.ItemVersion != 3 {
			t.Errorf("item version = %d, want 3 (discuss supersede + completion replacement)", item.ItemVersion)
		}
		if item.Status != domain.StatusOpen {
			t.Errorf("item status = %q, want open", item.Status)
		}
		if item.DecidedAt != nil {
			t.Errorf("discuss stamped decided_at %v, want nil: discussing is not deciding (#171)", item.DecidedAt)
		}
		return nil
	}); err != nil {
		t.Fatalf("read item: %v", err)
	}
}

func TestAgentResponseRetrievedByBothClients(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newConversationFixture(t)

	blob := []byte("agent-diagram-bytes")
	digest := domain.Digest("sha256:" + hex.EncodeToString(sha256sum(blob)))
	if _, err := f.blobs.Put(digest, bytes.NewReader(blob)); err != nil {
		t.Fatalf("Put blob: %v", err)
	}

	if _, err := f.service.Submit(ctx, f.discussCommand("cmd-d1", "please explain the failure", nil, 1, 1)); err != nil {
		t.Fatalf("Submit(discuss): %v", err)
	}
	driver := fake.NewStageDriver()
	collected := completeInvocation(t, f, driver, "inv-cmd-d1", "the fixture clock was frozen", []domain.Digest{digest})
	if err := f.service.AcceptAgentCompletion(ctx, "inv-cmd-d1", signet.AgentReply{Body: collected.Summary, Attachments: collected.Artifacts}); err != nil {
		t.Fatalf("AcceptAgentCompletion: %v", err)
	}

	if err := f.store.Write(ctx, func(tx *store.WriteTx) error {
		return tx.PutDevice(ctx, domain.Device{
			ID: "device-2", DisplayName: "Ben's Mac",
			Status: domain.DeviceActive, PairedAt: *f.now,
		})
	}); err != nil {
		t.Fatalf("seed device-2: %v", err)
	}
	handler := signet.NewHTTPHandler(f.service, headerDeviceAuthorizer)

	read := func(device string) []byte {
		req := httptest.NewRequest(http.MethodGet, "/conversations/conv-item-d", nil)
		req.Header.Set("X-Test-Device", device)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET conversation as %s = %d: %s", device, rec.Code, rec.Body.String())
		}
		return rec.Body.Bytes()
	}
	first := read("device-1")
	second := read("device-2")
	if !bytes.Equal(first, second) {
		t.Fatalf("devices read different threads:\n%s\n%s", first, second)
	}
	snapshot := f.conversationSnapshot(t, "conv-item-d")
	if got := len(snapshot.Conversation.Messages); got != 2 {
		t.Fatalf("messages = %d, want 2", got)
	}
	for want, m := range snapshot.Conversation.Messages {
		if m.Sequence != want+1 {
			t.Fatalf("message %d sequence = %d, want %d", want, m.Sequence, want+1)
		}
	}
	if got := snapshot.Conversation.Messages[1].Attachments; len(got) != 1 || got[0] != digest {
		t.Fatalf("agent message attachments = %v, want [%s]", got, digest)
	}
}

func headerDeviceAuthorizer(r *http.Request) (domain.DeviceID, bool) {
	device := r.Header.Get("X-Test-Device")
	if device == "" {
		return "", false
	}
	return domain.DeviceID(device), true
}

func sha256sum(b []byte) []byte {
	sum := sha256.Sum256(b)
	return sum[:]
}

func TestConcurrentDiscussSingleWinner(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newConversationFixture(t)

	if _, err := f.service.Submit(ctx, f.discussCommand("cmd-c1", "first question", nil, 1, 1)); err != nil {
		t.Fatalf("Submit(first discuss): %v", err)
	}

	loser := f.discussCommand("cmd-c2", "second question", nil, 1, 1)
	loser.DeviceID = "device-2"
	if err := f.store.Write(ctx, func(tx *store.WriteTx) error {
		return tx.PutDevice(ctx, domain.Device{
			ID: "device-2", DisplayName: "Ben's Mac",
			Status: domain.DeviceActive, PairedAt: *f.now,
		})
	}); err != nil {
		t.Fatalf("seed device-2: %v", err)
	}
	beforeLoser := f.revision(t)
	_, err := f.service.Submit(ctx, loser)
	var stale *signet.StaleVersionError
	if !errors.As(err, &stale) {
		t.Fatalf("second discuss error = %v, want StaleVersionError", err)
	}
	if stale.Replacement.ItemVersion != 2 {
		t.Fatalf("replacement version = %d, want 2", stale.Replacement.ItemVersion)
	}
	if stale.Replacement.ConversationID == nil {
		t.Fatal("replacement carries no conversation binding")
	}
	if after := f.revision(t); after != beforeLoser {
		t.Fatalf("losing discuss moved the revision %d → %d", beforeLoser, after)
	}

	snapshot := f.conversationSnapshot(t, "conv-item-d")
	if got := len(snapshot.Conversation.Messages); got != 1 {
		t.Fatalf("messages = %d, want 1 (single winner)", got)
	}
	if err := f.store.Read(ctx, func(tx *store.ReadTx) error {
		if _, err := tx.GetAgentInvocation(ctx, "inv-cmd-c2"); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("loser invocation persisted: %v", err)
		}
		if _, err := tx.GetCommand(ctx, "cmd-c2"); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("loser command persisted: %v", err)
		}
		pending, err := tx.ListPendingOutbox(ctx, "agent_invocation_requested")
		if err != nil {
			return err
		}
		if len(pending) != 1 {
			t.Errorf("pending intents = %d, want 1", len(pending))
		}
		return nil
	}); err != nil {
		t.Fatalf("read: %v", err)
	}
}

func TestRetriedAttachmentAndMessageConverge(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newConversationFixture(t)
	handler := signet.NewHTTPHandler(f.service, headerDeviceAuthorizer)

	blob := []byte("screenshot-bytes")
	digest := "sha256:" + hex.EncodeToString(sha256sum(blob))

	put := func(path string, body []byte) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPut, path, bytes.NewReader(body))
		req.Header.Set("X-Test-Device", "device-1")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}
	blobCount := func() int {
		entries, err := os.ReadDir(f.blobDir)
		if err != nil {
			t.Fatalf("ReadDir: %v", err)
		}
		count := 0
		for _, e := range entries {
			if !strings.HasPrefix(e.Name(), "tmp-") {
				count++
			}
		}
		return count
	}

	if rec := put("/attachments/"+digest, blob); rec.Code != http.StatusCreated {
		t.Fatalf("first PUT = %d: %s", rec.Code, rec.Body.String())
	}
	retried := put("/attachments/"+digest, blob)
	if retried.Code != http.StatusOK {
		t.Fatalf("retried PUT = %d: %s", retried.Code, retried.Body.String())
	}
	if want := fmt.Sprintf("{\"digest\":%q}\n", digest); retried.Body.String() != want {
		t.Fatalf("retried receipt = %q, want %q", retried.Body.String(), want)
	}
	if got := blobCount(); got != 1 {
		t.Fatalf("stored blobs = %d, want 1 (retry converged)", got)
	}
	if rec := put("/attachments/"+digest, []byte("different bytes")); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("mismatched PUT = %d, want 422", rec.Code)
	}
	if got := blobCount(); got != 1 {
		t.Fatalf("stored blobs after mismatch = %d, want 1", got)
	}

	command := f.discussCommand("cmd-a1", "see the attached screenshot", []domain.Digest{domain.Digest(digest)}, 1, 1)
	first, err := f.service.Submit(ctx, command)
	if err != nil {
		t.Fatalf("Submit(discuss): %v", err)
	}
	afterFirst := f.revision(t)
	replayed, err := f.service.Submit(ctx, command)
	if err != nil {
		t.Fatalf("Submit(replay): %v", err)
	}
	if marshal(t, replayed) != marshal(t, first) {
		t.Fatalf("replay result differs:\n%s\n%s", marshal(t, replayed), marshal(t, first))
	}
	if after := f.revision(t); after != afterFirst {
		t.Fatalf("replay moved the revision %d → %d", afterFirst, after)
	}
	snapshot := f.conversationSnapshot(t, "conv-item-d")
	if got := len(snapshot.Conversation.Messages); got != 1 {
		t.Fatalf("messages = %d, want 1 (retry converged)", got)
	}
	if got := snapshot.Conversation.Messages[0].Attachments; len(got) != 1 || got[0] != domain.Digest(digest) {
		t.Fatalf("message attachments = %v, want [%s]", got, digest)
	}
}

func TestConversationStatusChangeReachesCaughtUpClient(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newConversationFixture(t)

	if _, err := f.service.Submit(ctx, f.discussCommand("cmd-d1", "thinking out loud", nil, 1, 1)); err != nil {
		t.Fatalf("Submit(discuss): %v", err)
	}

	cached := f.conversationSnapshot(t, "conv-item-d")
	if cached.Conversation.Status != domain.ConversationAwaitingAgent {
		t.Fatalf("cached status = %q, want awaiting_agent", cached.Conversation.Status)
	}
	cachedRevision := f.revision(t)

	driver := fake.NewStageDriver()
	collected := completeInvocation(t, f, driver, "inv-cmd-d1", "resolved", nil)
	if err := f.service.AcceptAgentCompletion(ctx, "inv-cmd-d1", signet.AgentReply{Body: collected.Summary}); err != nil {
		t.Fatalf("AcceptAgentCompletion: %v", err)
	}

	if after := f.revision(t); after <= cachedRevision {
		t.Fatalf("revision did not advance past %d", cachedRevision)
	}
	refetched := f.conversationSnapshot(t, "conv-item-d")
	if refetched.Conversation.Status != domain.ConversationIdle {
		t.Fatalf("refetched status = %q, want idle", refetched.Conversation.Status)
	}
	if refetched.EntityVersion <= cached.EntityVersion {
		t.Fatalf("entity_version did not advance (%d → %d)", cached.EntityVersion, refetched.EntityVersion)
	}
}

func TestDiscussRejectedWhileAgentReplyPending(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newConversationFixture(t)

	if _, err := f.service.Submit(ctx, f.discussCommand("cmd-d1", "first question", nil, 1, 1)); err != nil {
		t.Fatalf("Submit(first discuss): %v", err)
	}

	followUp := f.discussCommand("cmd-d2", "second thought", nil, 2, 2)
	before := f.revision(t)
	_, err := f.service.Submit(ctx, followUp)
	var pending *signet.AgentPendingError
	if !errors.As(err, &pending) {
		t.Fatalf("mid-turn discuss error = %v, want AgentPendingError", err)
	}
	if !errors.Is(err, signet.ErrAgentReplyPending) {
		t.Fatalf("errors.Is(ErrAgentReplyPending) = false for %v", err)
	}
	if after := f.revision(t); after != before {
		t.Fatalf("mid-turn discuss moved the revision %d → %d", before, after)
	}
	snapshot := f.conversationSnapshot(t, "conv-item-d")
	if got := len(snapshot.Conversation.Messages); got != 1 {
		t.Fatalf("messages = %d, want 1 (no mid-turn append)", got)
	}
	if err := f.store.Read(ctx, func(tx *store.ReadTx) error {
		if _, err := tx.GetCommand(ctx, "cmd-d2"); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("mid-turn command persisted: %v", err)
		}
		return nil
	}); err != nil {
		t.Fatalf("read: %v", err)
	}

	driver := fake.NewStageDriver()
	collected := completeInvocation(t, f, driver, "inv-cmd-d1", "answered", nil)
	if err := f.service.AcceptAgentCompletion(ctx, "inv-cmd-d1", signet.AgentReply{Body: collected.Summary}); err != nil {
		t.Fatalf("AcceptAgentCompletion: %v", err)
	}
	retried := f.discussCommand("cmd-d3", "second thought", nil, 3, 3)
	if _, err := f.service.Submit(ctx, retried); err != nil {
		t.Fatalf("post-reply discuss rejected: %v", err)
	}
}

func TestCompletionRedeliveryConvergesBeforeAttachmentChecks(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newConversationFixture(t)

	if _, err := f.service.Submit(ctx, f.discussCommand("cmd-d1", "question", nil, 1, 1)); err != nil {
		t.Fatalf("Submit(discuss): %v", err)
	}
	driver := fake.NewStageDriver()
	collected := completeInvocation(t, f, driver, "inv-cmd-d1", "answer", nil)
	if err := f.service.AcceptAgentCompletion(ctx, "inv-cmd-d1", signet.AgentReply{Body: collected.Summary}); err != nil {
		t.Fatalf("AcceptAgentCompletion: %v", err)
	}
	before := f.revision(t)

	redelivered := signet.AgentReply{Body: collected.Summary, Attachments: []domain.Digest{domain.Digest("sha256:" + strings.Repeat("11", 32))}}
	if err := f.service.AcceptAgentCompletion(ctx, "inv-cmd-d1", redelivered); err != nil {
		t.Fatalf("redelivered completion = %v, want converging no-op", err)
	}
	if after := f.revision(t); after != before {
		t.Fatalf("redelivery moved the revision %d → %d", before, after)
	}

	if _, err := f.service.Submit(ctx, f.discussCommand("cmd-d2", "again", nil, 3, 3)); err != nil {
		t.Fatalf("Submit(second discuss): %v", err)
	}
	fresh := signet.AgentReply{Body: "x", Attachments: []domain.Digest{domain.Digest("sha256:" + strings.Repeat("22", 32))}}
	if err := f.service.AcceptAgentCompletion(ctx, "inv-cmd-d2", fresh); !errors.Is(err, signet.ErrAttachmentNotStored) {
		t.Fatalf("new completion with missing attachment = %v, want ErrAttachmentNotStored", err)
	}
	snapshot := f.conversationSnapshot(t, "conv-item-d")
	if got := len(snapshot.Conversation.Messages); got != 3 {
		t.Fatalf("messages = %d, want 3 (failed acceptance appended nothing)", got)
	}
}

func TestCompletionPreCommitGateRollsBack(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newConversationFixture(t)

	if _, err := f.service.Submit(ctx, f.discussCommand("cmd-d1", "question", nil, 1, 1)); err != nil {
		t.Fatalf("Submit(discuss): %v", err)
	}
	driver := fake.NewStageDriver()
	collected := completeInvocation(t, f, driver, "inv-cmd-d1", "answer", nil)
	before := f.revision(t)
	gateRefusal := errors.New("profile retired")
	err := f.service.AcceptAgentCompletion(
		ctx,
		"inv-cmd-d1",
		signet.AgentReply{Body: collected.Summary},
		signet.WithPreCommitGate(func(context.Context, *store.ReadTx) error { return gateRefusal }),
	)
	if !errors.Is(err, gateRefusal) {
		t.Fatalf("refused completion = %v, want gate refusal", err)
	}
	if after := f.revision(t); after != before {
		t.Fatalf("refused completion moved the revision %d → %d", before, after)
	}
	snapshot := f.conversationSnapshot(t, "conv-item-d")
	if got := len(snapshot.Conversation.Messages); got != 1 {
		t.Fatalf("refused completion left %d messages, want the user turn alone", got)
	}
	if err := f.store.Read(ctx, func(tx *store.ReadTx) error {
		if _, err := tx.GetInbox(ctx, "inv-cmd-d1"); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("refused completion inbox = %v, want %v", err, store.ErrNotFound)
		}
		item, err := tx.GetAttentionItem(ctx, f.item.ID)
		if err != nil {
			return err
		}
		if item.ItemVersion != 2 {
			t.Errorf("refused completion item version = %d, want 2", item.ItemVersion)
		}
		return nil
	}); err != nil {
		t.Fatalf("read refused state: %v", err)
	}

	if err := f.service.AcceptAgentCompletion(
		ctx,
		"inv-cmd-d1",
		signet.AgentReply{Body: collected.Summary},
		signet.WithPreCommitGate(func(context.Context, *store.ReadTx) error { return nil }),
	); err != nil {
		t.Fatalf("retry after gate recovery: %v", err)
	}
	if got := len(f.conversationSnapshot(t, "conv-item-d").Conversation.Messages); got != 2 {
		t.Fatalf("retried completion left %d messages, want user and agent turns", got)
	}
}

func TestCompletionDedupPrecedesPreCommitGate(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newConversationFixture(t)

	if _, err := f.service.Submit(ctx, f.discussCommand("cmd-d1", "question", nil, 1, 1)); err != nil {
		t.Fatalf("Submit(discuss): %v", err)
	}
	driver := fake.NewStageDriver()
	collected := completeInvocation(t, f, driver, "inv-cmd-d1", "answer", nil)
	reply := signet.AgentReply{Body: collected.Summary}
	if err := f.service.AcceptAgentCompletion(ctx, "inv-cmd-d1", reply); err != nil {
		t.Fatalf("AcceptAgentCompletion: %v", err)
	}
	before := f.revision(t)
	gateCalls := 0
	err := f.service.AcceptAgentCompletion(
		ctx,
		"inv-cmd-d1",
		reply,
		signet.WithPreCommitGate(func(context.Context, *store.ReadTx) error {
			gateCalls++
			return errors.New("profile retired")
		}),
	)
	if err != nil {
		t.Fatalf("redelivery after policy drift = %v, want converging no-op", err)
	}
	if gateCalls != 0 {
		t.Fatalf("redelivery called the gate %d times, want 0", gateCalls)
	}
	if after := f.revision(t); after != before {
		t.Fatalf("redelivery moved the revision %d → %d", before, after)
	}
}

func TestCompletionGateSerializesWithTrustProfileActivation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newConversationFixture(t)
	profile1 := completionTrustProfile(t, "sha256:review-config-1")
	profile2 := completionTrustProfile(t, "sha256:review-config-2")
	if err := f.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.RecordTrustProfile(ctx, profile1, *f.now)
	}); err != nil {
		t.Fatalf("record profile 1: %v", err)
	}

	if _, err := f.service.Submit(ctx, f.discussCommand("cmd-d1", "question", nil, 1, 1)); err != nil {
		t.Fatalf("Submit(discuss): %v", err)
	}
	driver := fake.NewStageDriver()
	collected := completeInvocation(t, f, driver, "inv-cmd-d1", "answer", nil)
	gateRead := make(chan domain.Digest, 1)
	releaseGate := make(chan struct{})
	defer func() {
		select {
		case <-releaseGate:
		default:
			close(releaseGate)
		}
	}()
	acceptDone := make(chan error, 1)
	go func() {
		acceptDone <- f.service.AcceptAgentCompletion(
			ctx,
			"inv-cmd-d1",
			signet.AgentReply{Body: collected.Summary},
			signet.WithPreCommitGate(func(ctx context.Context, tx *store.ReadTx) error {
				if _, err := tx.GetInbox(ctx, "inv-cmd-d1"); err != nil {
					return fmt.Errorf("gate cannot see provisional inbox row: %w", err)
				}
				profile, err := tx.LatestTrustProfile(ctx, profile1.Repo)
				if err != nil {
					return err
				}
				gateRead <- profile.ProfileDigest
				<-releaseGate
				return nil
			}),
		)
	}()

	select {
	case got := <-gateRead:
		if got != profile1.ProfileDigest {
			t.Fatalf("gate read profile %q, want %q", got, profile1.ProfileDigest)
		}
	case err := <-acceptDone:
		t.Fatalf("acceptance ended before reaching the gate barrier: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("acceptance did not reach the pre-commit gate")
	}
	activationStarted := make(chan struct{})
	activationDone := make(chan error, 1)
	go func() {
		close(activationStarted)
		activationDone <- f.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
			return tx.RecordTrustProfile(ctx, profile2, f.now.Add(time.Minute))
		})
	}()
	<-activationStarted
	select {
	case err := <-activationDone:
		t.Fatalf("profile activation completed while acceptance held its transaction: %v", err)
	case <-time.After(100 * time.Millisecond):
	}

	close(releaseGate)
	select {
	case err := <-acceptDone:
		if err != nil {
			t.Fatalf("AcceptAgentCompletion: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("acceptance did not commit after releasing the gate")
	}
	select {
	case err := <-activationDone:
		if err != nil {
			t.Fatalf("activate profile 2: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("profile activation did not proceed after acceptance committed")
	}
	if err := f.store.Read(ctx, func(tx *store.ReadTx) error {
		current, err := tx.LatestTrustProfile(ctx, profile1.Repo)
		if err != nil {
			return err
		}
		if current.ProfileDigest != profile2.ProfileDigest {
			t.Errorf("current profile = %q, want %q", current.ProfileDigest, profile2.ProfileDigest)
		}
		return nil
	}); err != nil {
		t.Fatalf("read current profile: %v", err)
	}
}

func completionTrustProfile(t *testing.T, reviewConfig domain.Digest) domain.AutomationTrustProfile {
	t.Helper()
	profile, err := domain.NewAutomationTrustProfile(domain.AutomationTrustProfileInput{
		Repo: "freeside-ai/candidate-repo", RepositoryID: 424242,
		PRExecution:                domain.PRExecutionAuditedSameRepo,
		CandidateAutomationChanges: domain.AutomationChangesBlocked,
		PRGitHubTokenPermissions:   domain.TokenPermissionsReadOnly,
		CommitPlan:                 domain.CommitPlanSingleCommit,
		MessageRuleset:             domain.MessageRulesetGitHub1,
		WorkflowAuditDigest:        "sha256:workflow-audit",
		Review: domain.ReviewSettings{
			Mode: domain.ReviewFreesideInvoked, ConfigDigest: reviewConfig,
		},
	})
	if err != nil {
		t.Fatalf("NewAutomationTrustProfile: %v", err)
	}
	return profile
}

func TestCompletionAfterTerminalDecisionAppendsWithoutReplacement(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newConversationFixture(t)

	if _, err := f.service.Submit(ctx, f.discussCommand("cmd-d1", "question", nil, 1, 1)); err != nil {
		t.Fatalf("Submit(discuss): %v", err)
	}
	stop := f.discussCommand("cmd-stop", "", nil, 2, 2)
	stop.Payload.Action = domain.ActionStop
	stop.Payload.Message = ""
	if _, err := f.service.Submit(ctx, stop); err != nil {
		t.Fatalf("Submit(stop): %v", err)
	}

	driver := fake.NewStageDriver()
	collected := completeInvocation(t, f, driver, "inv-cmd-d1", "late answer", nil)
	if err := f.service.AcceptAgentCompletion(ctx, "inv-cmd-d1", signet.AgentReply{Body: collected.Summary}); err != nil {
		t.Fatalf("AcceptAgentCompletion: %v", err)
	}

	snapshot := f.conversationSnapshot(t, "conv-item-d")
	if got := len(snapshot.Conversation.Messages); got != 2 {
		t.Fatalf("messages = %d, want 2 (late reply still recorded)", got)
	}
	if snapshot.Conversation.Status != domain.ConversationIdle {
		t.Fatalf("conversation status = %q, want idle", snapshot.Conversation.Status)
	}
	if err := f.store.Read(ctx, func(tx *store.ReadTx) error {
		item, err := tx.GetAttentionItem(ctx, f.item.ID)
		if err != nil {
			return err
		}
		if item.Status != domain.StatusResolved {
			t.Errorf("item status = %q, want resolved (terminal decision is final)", item.Status)
		}
		if item.ItemVersion != 3 {
			t.Errorf("item version = %d, want 3 (no replacement past the terminal decision)", item.ItemVersion)
		}
		return nil
	}); err != nil {
		t.Fatalf("read item: %v", err)
	}
}

func TestMessageNamespacesDisjoint(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newConversationFixture(t)

	if _, err := f.service.Submit(ctx, f.discussCommand("X", "first", nil, 1, 1)); err != nil {
		t.Fatalf("Submit(discuss X): %v", err)
	}
	driver := fake.NewStageDriver()
	collected := completeInvocation(t, f, driver, "inv-X", "reply", nil)
	if err := f.service.AcceptAgentCompletion(ctx, "inv-X", signet.AgentReply{Body: collected.Summary}); err != nil {
		t.Fatalf("AcceptAgentCompletion: %v", err)
	}

	if _, err := f.service.Submit(ctx, f.discussCommand("inv-X", "follow-up", nil, 3, 3)); err != nil {
		t.Fatalf("Submit(discuss inv-X): %v", err)
	}
	snapshot := f.conversationSnapshot(t, "conv-item-d")
	if got := len(snapshot.Conversation.Messages); got != 3 {
		t.Fatalf("messages = %d, want 3", got)
	}
	seen := map[domain.MessageID]bool{}
	for _, m := range snapshot.Conversation.Messages {
		if seen[m.ID] {
			t.Fatalf("duplicate message id %q", m.ID)
		}
		seen[m.ID] = true
	}
}

func TestDiscussRejectsOverlongCommandIDBeforeCommit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newConversationFixture(t)
	before := f.revision(t)
	commandID := strings.Repeat("c", signet.MaxDiscussCommandIDBytes+1)

	_, err := f.service.Submit(ctx, f.discussCommand(commandID, "explain this", nil, 1, 1))
	if !errors.Is(err, domain.ErrClaimTextTooLarge) {
		t.Fatalf("Submit overlong discuss command id = %v, want ErrClaimTextTooLarge", err)
	}
	if after := f.revision(t); after != before {
		t.Fatalf("rejected discuss moved revision %d -> %d", before, after)
	}
	if err := f.store.Read(ctx, func(tx *store.ReadTx) error {
		_, err := tx.GetCommand(ctx, commandID)
		return err
	}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("GetCommand after rejection = %v, want ErrNotFound", err)
	}
}

func TestReconstructAgentCompletionRejectsMisplacedMessage(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newConversationFixture(t)
	conversationID := domain.ConversationID("conv-misplaced")
	invocationID := domain.InvocationID("inv-misplaced")
	conversation := domain.Conversation{ID: conversationID, Status: domain.ConversationIdle}
	user, err := domain.NewMessage("msg-user-misplaced", conversationID,
		domain.AuthorUser, "question", nil, (*f.now).UTC())
	if err != nil {
		t.Fatal(err)
	}
	conversation, _ = conversation.Append(user)
	intervening, err := domain.NewMessage("msg-user-intervening", conversationID,
		domain.AuthorUser, "unrelated", nil, (*f.now).UTC())
	if err != nil {
		t.Fatal(err)
	}
	conversation, _ = conversation.Append(intervening)
	agent, err := domain.NewMessage("msg-agent-inv-misplaced", conversationID,
		domain.AuthorAgent, "answer", nil, (*f.now).UTC())
	if err != nil {
		t.Fatal(err)
	}
	conversation, _ = conversation.Append(agent)
	invocation, err := domain.NewAgentInvocation(invocationID, nil, &conversationID, 1)
	if err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(map[string]any{
		"invocation_id": invocationID,
		"body":          "answer",
		"attachments":   []domain.Digest{},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.Write(ctx, func(tx *store.WriteTx) error {
		if err := tx.PutConversation(ctx, conversation); err != nil {
			return err
		}
		if err := tx.PutAgentInvocation(ctx, invocation); err != nil {
			return err
		}
		_, _, err := tx.RecordInbox(ctx, string(invocationID), "agent_completion", payload)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.store.Read(ctx, func(tx *store.ReadTx) error {
		_, err := signet.ReconstructAgentCompletion(ctx, tx, invocationID)
		return err
	}); !errors.Is(err, domain.ErrParentKeyMismatch) {
		t.Fatalf("ReconstructAgentCompletion = %v, want ErrParentKeyMismatch", err)
	}
}

func TestDispatchRejectsCorruptIntent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newConversationFixture(t)

	if err := f.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		_, _, err := tx.EnqueueOutbox(ctx, "inv-corrupt", "agent_invocation_requested",
			[]byte(`{"invocation_id":"inv-other","conversation_id":"conv-x","item_id":"item-d","item_version":2}`))
		return err
	}); err != nil {
		t.Fatalf("seed corrupt intent: %v", err)
	}

	driver := fake.NewStageDriver()
	if _, err := f.service.DispatchPendingInvocations(ctx, driver); err == nil {
		t.Fatal("corrupt intent dispatched, want error")
	}
	if _, err := driver.Inspect(ctx, "inv-other"); !errors.Is(err, exec.ErrUnknownInvocation) {
		t.Fatalf("foreign id reached the driver: %v", err)
	}
	if err := f.store.Read(ctx, func(tx *store.ReadTx) error {
		pending, err := tx.ListPendingOutbox(ctx, "agent_invocation_requested")
		if err != nil {
			return err
		}
		if len(pending) != 1 || pending[0].IdempotencyKey != "inv-corrupt" {
			t.Errorf("pending = %v, want the corrupt row still pending", pending)
		}
		return nil
	}); err != nil {
		t.Fatalf("read: %v", err)
	}
}

func TestHTTPDiscussCommand(t *testing.T) {
	t.Parallel()
	f := newConversationFixture(t)
	handler := signet.NewHTTPHandler(f.service, headerDeviceAuthorizer)

	post := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/commands", strings.NewReader(body))
		req.Header.Set("X-Test-Device", "device-1")
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}
	payload := func(commandID, action, extra string) string {
		return fmt.Sprintf(`{
			"command_id": %q, "device_id": "device-1",
			"expected_entity_version": 1, "expected_bindings": {},
			"payload": {"item_id": "item-d", "action": %q, "item_version": 1,
				"pr_head_sha": "", "artifact_digests": []%s}
		}`, commandID, action, extra)
	}

	if rec := post(payload("cmd-h1", "discuss", `, "message": "over the wire"`)); rec.Code != http.StatusOK {
		t.Fatalf("discuss over HTTP = %d: %s", rec.Code, rec.Body.String())
	}
	var result struct {
		Record struct {
			Message     string          `json:"message"`
			Attachments []domain.Digest `json:"attachments"`
		} `json:"record"`
	}
	rec := post(payload("cmd-h1", "discuss", `, "message": "over the wire"`))
	if rec.Code != http.StatusOK {
		t.Fatalf("replayed discuss over HTTP = %d: %s", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
		t.Fatalf("decode result: %v", err)
	}
	if result.Record.Message != "over the wire" {
		t.Fatalf("recorded message = %q", result.Record.Message)
	}
	if result.Record.Attachments == nil || len(result.Record.Attachments) != 0 {
		t.Fatalf("recorded attachments = %v, want []", result.Record.Attachments)
	}

	if rec := post(payload("cmd-h2", "discuss", "")); rec.Code != http.StatusBadRequest {
		t.Fatalf("messageless discuss = %d, want 400: %s", rec.Code, rec.Body.String())
	}
	if rec := post(payload("cmd-h3", "stop", `, "message": "stray"`)); rec.Code != http.StatusBadRequest {
		t.Fatalf("stop with message = %d, want 400: %s", rec.Code, rec.Body.String())
	}
	if rec := post(payload("cmd-h4", "discuss", `, "message": "x", "attachments": ["sha256:`+strings.Repeat("00", 32)+`"]`)); rec.Code != http.StatusBadRequest {
		t.Fatalf("discuss with unstored attachment = %d, want 400: %s", rec.Code, rec.Body.String())
	}
	if rec := post(payload("cmd-h5", "discuss", `, "message": "x", "attachments": ["sha256:NOT-HEX"]`)); rec.Code != http.StatusBadRequest {
		t.Fatalf("discuss with malformed digest = %d, want 400: %s", rec.Code, rec.Body.String())
	}
}

func TestBlobStoreRejectsMalformedDigests(t *testing.T) {
	t.Parallel()
	f := newConversationFixture(t)
	valid := strings.Repeat("ab", 32)
	cases := []string{
		"",
		"sha256:",
		"sha256:" + valid[:62],
		"sha256:" + valid + "ff",
		"sha256:" + strings.ToUpper(valid),
		"SHA256:" + valid,
		"sha512:" + valid,
		valid,
		"sha256:" + valid[:60] + "/../x",
		"sha256:" + valid[:63] + "É",
		"sha256: " + valid[:63],
		"sha256:" + valid[:63] + " ",
		"sha256:" + valid[:63] + "\n",
	}
	for _, digest := range cases {
		if _, err := f.blobs.Put(domain.Digest(digest), strings.NewReader("x")); !errors.Is(err, signet.ErrInvalidDigest) {
			t.Errorf("Put(%q) = %v, want ErrInvalidDigest", digest, err)
		}
		if _, err := f.blobs.Has(domain.Digest(digest)); !errors.Is(err, signet.ErrInvalidDigest) {
			t.Errorf("Has(%q) = %v, want ErrInvalidDigest", digest, err)
		}
		if _, err := f.blobs.Open(domain.Digest(digest)); !errors.Is(err, signet.ErrInvalidDigest) {
			t.Errorf("Open(%q) = %v, want ErrInvalidDigest", digest, err)
		}
	}
	entries, err := os.ReadDir(f.blobDir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), "tmp-") {
			t.Errorf("malformed digest created %q", e.Name())
		}
	}
}
