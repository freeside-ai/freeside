package publish

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type labelBoundary struct {
	ready         domain.ReadyItemPRBinding
	added         time.Time
	event         string
	approved      bool
	removed, race bool
	status        int
	requests      []string
}

func (*labelBoundary) Token(context.Context, string) (InstallationToken, error) {
	return InstallationToken{Token: Secret("label-fixture-token")}, nil
}

func (b *labelBoundary) RoundTrip(req *http.Request) (*http.Response, error) {
	b.requests = append(b.requests, req.Method+" "+req.URL.EscapedPath())
	w := httptest.NewRecorder()
	at := b.added.UTC().Format(time.RFC3339)
	labels := `{"name":"needs rework"}`
	if b.removed {
		labels = ""
	}
	switch req.URL.Path {
	case "/repos/owner/repo/pulls/450":
		extra := ""
		if b.approved {
			extra = `,{"name":"approved"}`
		}
		repo := fmt.Sprintf(`{"id":%d,"full_name":"owner/repo","owner":{"id":7}}`, b.ready.RepositoryID)
		_, _ = fmt.Fprintf(w, `{"number":450,"node_id":"PR","draft":false,"merged":false,"state":"open","updated_at":"%s","base":{"repo":%s,"ref":"main"},"head":{"repo":%s,"ref":"fix","sha":"%s"},"labels":[%s]}`, at, repo, repo, b.ready.HeadSHA, labels+extra)
	case "/graphql":
		node := func(id, kind string) string {
			return fmt.Sprintf(`{"id":"%s","createdAt":"%s","__typename":"%s","label":{"name":"needs rework"},"labelable":{"id":"PR"}}`, id, at, kind)
		}
		nodes := []string{node("applied", "LabeledEvent")}
		if b.event != "applied" {
			nodes = append(nodes, node("gone", "UnlabeledEvent"), node(b.event, "LabeledEvent"))
		}
		if b.removed {
			nodes = append(nodes, node("removed", "UnlabeledEvent"))
		}
		_, _ = fmt.Fprintf(w, `{"data":{"repository":{"databaseId":%d,"pullRequest":{"id":"PR","state":"OPEN","updatedAt":"%s","headRefOid":"%s","baseRefName":"main","headRefName":"fix","timelineItems":{"totalCount":%d,"pageInfo":{"hasNextPage":false},"nodes":[%s]}}}}}`, b.ready.RepositoryID, at, b.ready.HeadSHA, len(nodes), strings.Join(nodes, ","))
	default:
		b.removed = b.status == http.StatusOK || b.status == http.StatusNotFound
		if b.race {
			b.event = "replacement"
		}
		w.WriteHeader(b.status)
	}
	return w.Result(), nil
}

func newLabelHarness(t *testing.T, status int) (replyBindingFixture, *labelBoundary, *HandBackLabelRemover) {
	t.Helper()
	f := seedReplyBinding(t, "feat/test-labels", strings.Repeat("1", 40), strings.Repeat("a", 40))
	b := &labelBoundary{event: "applied", status: status, ready: f.binding, added: f.binding.RecordedAt.Add(-time.Minute)}
	r, err := NewHandBackLabelRemover(f.st, b, &http.Client{Transport: b}, "https://api.example.test",
		func(context.Context, *store.ReadTx, domain.ProjectID) (string, error) { return "needs rework", nil })
	if err != nil {
		t.Fatal(err)
	}
	return f, b, r
}

func removalRecorded(t *testing.T, f replyBindingFixture) bool {
	t.Helper()
	var recorded bool
	if err := f.st.Read(context.Background(), func(tx *store.ReadTx) error {
		entry, err := tx.GetOutbox(context.Background(), HandBackLabelRemovalKey(f.binding.ItemID))
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		recorded = true
		_, err = HandBackLabelBackupPayloadDigests(entry)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return recorded
}

func (r *HandBackLabelRemover) removeFor(ctx context.Context, ready domain.ReadyItemPRBinding, label, eventID string) error {
	key := HandBackLabelRemovalKey(ready.ItemID)
	var slot store.RepairSlot
	if err := r.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		var err error
		slot, err = tx.BeginLabelRemoval(ctx, ready, key)
		return err
	}); err != nil {
		return err
	}
	return r.finishRemoval(ctx, ready, label, eventID, slot)
}

func TestHandBackLabelRemoval(t *testing.T) {
	t.Parallel()
	for _, status := range []int{http.StatusOK, http.StatusNotFound} {
		f, b, r := newLabelHarness(t, status)
		if err := r.removeFor(context.Background(), f.binding, "needs rework", "applied"); err != nil {
			t.Fatalf("status %d: %v", status, err)
		}
		if len(b.requests) != 5 || b.requests[3] != b.requests[0] || b.requests[4] != b.requests[1] || b.requests[0] != "GET /repos/owner/repo/pulls/450" || b.requests[1] != "POST /graphql" || b.requests[2] != "DELETE /repos/owner/repo/issues/450/labels/needs%20rework" {
			t.Fatalf("status %d: requests = %q", status, b.requests)
		}
		if !removalRecorded(t, f) {
			t.Fatalf("status %d: removal not recorded", status)
		}
	}
}

func TestHandBackLabelRemovalHoldsAnInterveningSwap(t *testing.T) {
	t.Parallel()
	f, b, r := newLabelHarness(t, http.StatusOK)
	b.race = true
	for range 2 {
		if err := r.removeFor(t.Context(), f.binding, "needs rework", "applied"); err == nil || removalRecorded(t, f) {
			t.Fatal("a deletion of the replacement was treated as success")
		}
	}
	if len(b.requests) != 7 {
		t.Fatalf("retried DELETE: %q", b.requests)
	}
}

func TestHandBackLabelRemovalWaitsOutApproval(t *testing.T) {
	t.Parallel()
	f, b, r := newLabelHarness(t, http.StatusOK)
	b.approved = true
	if err := r.removeFor(t.Context(), f.binding, "needs rework", "applied"); err == nil || removalRecorded(t, f) || len(b.requests) != 2 {
		t.Fatalf("conflicting approval: %v, requests %q", err, b.requests)
	}
	b.approved = false
	if err := r.removeFor(t.Context(), f.binding, "needs rework", "applied"); err != nil || !removalRecorded(t, f) || len(b.requests) != 7 || !strings.HasPrefix(b.requests[4], "DELETE ") {
		t.Fatalf("after withdrawal: %v, requests %q", err, b.requests)
	}
}

func TestHandBackLabelRemovalRefused(t *testing.T) {
	t.Parallel()
	f, b, r := newLabelHarness(t, http.StatusForbidden)
	if err := r.removeFor(context.Background(), f.binding, "needs rework", "applied"); err == nil {
		t.Fatal("a refused removal succeeded")
	}
	if len(b.requests) != 3 || !strings.HasPrefix(b.requests[2], "DELETE ") || removalRecorded(t, f) {
		t.Fatalf("requests = %q, recorded = %t", b.requests, removalRecorded(t, f))
	}
}

func TestHandBackLabelRemovalResumesItsReservation(t *testing.T) {
	t.Parallel()
	f, b, r := newLabelHarness(t, http.StatusServiceUnavailable)
	if err := r.removeFor(t.Context(), f.binding, "needs rework", "applied"); err == nil {
		t.Fatal("unconfirmed deletion")
	}
	if err := f.st.WriteInternal(t.Context(), func(tx *store.InternalTx) error {
		if _, err := tx.BeginLabelRemoval(t.Context(), f.binding, "another-removal"); err == nil {
			t.Fatal("competing removal admitted")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	b.event = "replacement"
	if err := r.removeFor(t.Context(), f.binding, "needs rework", "applied"); err != nil || !removalRecorded(t, f) {
		t.Fatalf("retry failed: %v", err)
	}
	if len(b.requests) != 5 || b.requests[4] != "POST /graphql" {
		t.Fatal("retry removed a later label")
	}
}

func TestHandBackLabelRemovalPreservesReplacementBeforeFirstPass(t *testing.T) {
	t.Parallel()
	f, b, r := newLabelHarness(t, http.StatusOK)
	b.event = "replacement"
	if err := r.removeFor(t.Context(), f.binding, "needs rework", "applied"); err != nil || !removalRecorded(t, f) || len(b.requests) != 2 || b.requests[1] != "POST /graphql" {
		t.Fatalf("requests %v: %v", b.requests, err)
	}
}

func TestHandBackLabelPassRetiresAnObsoleteReservation(t *testing.T) {
	t.Parallel()
	f, b, r := newLabelHarness(t, http.StatusServiceUnavailable)
	if err := r.removeFor(t.Context(), f.binding, "needs rework", "applied"); err == nil {
		t.Fatal("unconfirmed removal")
	}
	if err := r.Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := f.st.Read(t.Context(), func(tx *store.ReadTx) error {
		pending, err := tx.ExternalRemovalPending(t.Context(), f.binding.RunID)
		if pending || len(b.requests) != 3 {
			t.Fatalf("obsolete removal pending=%v requests=%v", pending, b.requests)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestHandBackLabelPassSkipsRootReadyItem(t *testing.T) {
	t.Parallel()
	_, b, r := newLabelHarness(t, http.StatusOK)
	if err := r.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(b.requests) != 0 {
		t.Fatalf("requests = %q", b.requests)
	}
}

func TestHandBackLabelBackupRefusesAnotherKindKeyOrRepositoryAndCarriesNoDigests(t *testing.T) {
	t.Parallel()
	record := func(kind, key, repo string) store.QueueEntry {
		payload, err := json.Marshal(handBackLabelRemoval{ItemID: "item-1", RunID: "run-1", Repo: repo, PRNumber: 7})
		if err != nil {
			t.Fatal(err)
		}
		return store.QueueEntry{Kind: kind, IdempotencyKey: key, Payload: payload}
	}
	digests, err := HandBackLabelBackupPayloadDigests(record(HandBackLabelRemovalKind, HandBackLabelRemovalKey("item-1"), "owner/repo"))
	if err != nil || len(digests) != 0 {
		t.Fatalf("valid removal record: digests %v, %v, want none", digests, err)
	}
	for name, entry := range map[string]store.QueueEntry{
		"another kind":       record(ExternalReplyIntentKind, HandBackLabelRemovalKey("item-1"), "owner/repo"),
		"another item's key": record(HandBackLabelRemovalKind, HandBackLabelRemovalKey("item-2"), "owner/repo"),
		"invalid repository": record(HandBackLabelRemovalKind, HandBackLabelRemovalKey("item-1"), "owner"),
	} {
		if _, err := HandBackLabelBackupPayloadDigests(entry); err == nil {
			t.Errorf("%s: backup accepted the removal record", name)
		}
	}
}

func TestHandBackLabelPassReportsOnlyFixedText(t *testing.T) {
	t.Parallel()
	f, _, r := newLabelHarness(t, http.StatusOK)
	if err := f.st.Close(); err != nil {
		t.Fatal(err)
	}
	if err := r.Pass(context.Background()); err == nil || err.Error() != "hand-back label: pass failed; retry on next sweep" {
		t.Fatalf("Pass error = %v, want the fixed pass-failure text", err)
	}
}

func TestHandBackLabelRunKeepsTickingPastAPassStuckInItsReport(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f, _, r := newLabelHarness(t, http.StatusOK)
		if err := f.st.Close(); err != nil {
			t.Fatal(err)
		}
		var reports atomic.Int32
		release := make(chan struct{})
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() {
			done <- r.Run(ctx, time.Minute, func(error) {
				reports.Add(1)
				<-release
			})
		}()
		synctest.Wait()
		synctest.Sleep(3 * time.Minute)
		synctest.Wait()
		got := reports.Load()
		cancel()
		close(release)
		synctest.Wait()
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if got < 3 {
			t.Fatalf("failed passes reported over three intervals with the first stuck = %d, want each tick's pass to run and report", got)
		}
	})
}
