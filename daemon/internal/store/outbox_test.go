package store_test

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func TestQueueRejectsEmptyIdentity(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openStore(t, store.Options{})
	cases := []struct {
		name string
		key  string
		kind string
	}{
		{"empty key", "", "AgentInvocationRequested"},
		{"empty kind", "cmd-1", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := s.WriteInternal(ctx, func(tx *store.InternalTx) error {
				if _, _, err := tx.EnqueueOutbox(ctx, tc.key, tc.kind, nil); err == nil {
					t.Error("EnqueueOutbox accepted an empty identity, want error")
				}
				if _, _, err := tx.RecordInbox(ctx, tc.key, tc.kind, nil); err == nil {
					t.Error("RecordInbox accepted an empty identity, want error")
				}
				return nil
			})
			if err != nil {
				t.Fatalf("WriteInternal: %v", err)
			}
		})
	}
}

func TestQueueIdempotency(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cases := []struct {
		name   string
		record func(tx *store.InternalTx, key, kind string, payload []byte) (store.QueueEntry, bool, error)
	}{
		{"outbox", func(tx *store.InternalTx, key, kind string, payload []byte) (store.QueueEntry, bool, error) {
			return tx.EnqueueOutbox(ctx, key, kind, payload)
		}},
		{"inbox", func(tx *store.InternalTx, key, kind string, payload []byte) (store.QueueEntry, bool, error) {
			return tx.RecordInbox(ctx, key, kind, payload)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := openStore(t, store.Options{})

			var first store.QueueEntry
			err := s.WriteInternal(ctx, func(tx *store.InternalTx) error {
				var inserted bool
				var err error
				first, inserted, err = tc.record(tx, "cmd-1", "AgentInvocationRequested", []byte(`{"n":1}`))
				if err != nil {
					return err
				}
				if !inserted {
					t.Error("first insert reported inserted=false")
				}
				return nil
			})
			if err != nil {
				t.Fatalf("first insert: %v", err)
			}

			var second store.QueueEntry
			err = s.WriteInternal(ctx, func(tx *store.InternalTx) error {
				var inserted bool
				var err error
				second, inserted, err = tc.record(tx, "cmd-1", "AgentInvocationRequested", []byte(`{"n":2}`))
				if err != nil {
					return err
				}
				if inserted {
					t.Error("duplicate insert reported inserted=true")
				}
				return nil
			})
			if err != nil {
				t.Fatalf("duplicate insert: %v", err)
			}
			if second.ID != first.ID {
				t.Fatalf("duplicate returned row %d, want original %d", second.ID, first.ID)
			}
			if !bytes.Equal(second.Payload, first.Payload) {
				t.Fatalf("duplicate returned payload %s, want original %s", second.Payload, first.Payload)
			}
			if !second.CreatedAt.Equal(first.CreatedAt) {
				t.Fatalf("duplicate returned created_at %v, want original %v", second.CreatedAt, first.CreatedAt)
			}
			if second.Status != "pending" {
				t.Fatalf("status = %q, want pending", second.Status)
			}

			err = s.WriteInternal(ctx, func(tx *store.InternalTx) error {
				third, inserted, err := tc.record(tx, "cmd-2", "AgentInvocationRequested", nil)
				if err != nil {
					return err
				}
				if !inserted {
					t.Error("distinct key reported inserted=false")
				}
				if third.ID == first.ID {
					t.Errorf("distinct key returned row %d, want a new row", third.ID)
				}
				return nil
			})
			if err != nil {
				t.Fatalf("distinct key insert: %v", err)
			}
		})
	}
}

func TestListPendingOutbox(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openStore(t, store.Options{})

	err := s.WriteInternal(ctx, func(tx *store.InternalTx) error {
		for _, row := range []struct{ key, kind string }{
			{"inv-1", "agent_invocation_requested"},
			{"inv-2", "agent_invocation_requested"},
			{"pub-1", "publication_requested"},
		} {
			if _, _, err := tx.EnqueueOutbox(ctx, row.key, row.kind, nil); err != nil {
				return err
			}
		}
		if _, _, err := tx.RecordInbox(ctx, "inbox-key", "kind", []byte("result")); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		t.Fatalf("seed: %v", err)
	}

	assertPending := func(t *testing.T, want ...string) {
		t.Helper()
		err := s.Read(ctx, func(tx *store.ReadTx) error {
			entries, err := tx.ListPendingOutbox(ctx, "agent_invocation_requested")
			if err != nil {
				return err
			}
			var got []string
			for _, e := range entries {
				got = append(got, e.IdempotencyKey)
			}
			if len(got) != len(want) {
				t.Fatalf("pending keys = %v, want %v", got, want)
			}
			for i := range want {
				if got[i] != want[i] {
					t.Fatalf("pending keys = %v, want %v", got, want)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatalf("read: %v", err)
		}
	}

	assertPending(t, "inv-1", "inv-2")
	if err := s.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.MarkOutboxDispatching(ctx, "inv-1")
	}); err != nil {
		t.Fatalf("reserve dispatch: %v", err)
	}
	assertPending(t, "inv-1", "inv-2")

	if err := s.Read(ctx, func(tx *store.ReadTx) error {
		if _, err := tx.ListPendingOutbox(ctx, ""); err == nil {
			t.Error("ListPendingOutbox accepted an empty kind, want error")
		}
		return nil
	}); err != nil {
		t.Fatalf("read: %v", err)
	}

	err = s.WriteInternal(ctx, func(tx *store.InternalTx) error {
		if err := tx.MarkOutboxDispatched(ctx, "inv-1"); err != nil {
			return err
		}
		if err := tx.MarkOutboxDispatched(ctx, "inv-1"); err != nil {
			return err
		}
		if err := tx.MarkOutboxDispatched(ctx, "inv-missing"); err != nil {
			return err
		}
		if err := tx.MarkOutboxDispatched(ctx, ""); err == nil {
			t.Error("MarkOutboxDispatched accepted an empty key, want error")
		}
		return nil
	})
	if err != nil {
		t.Fatalf("mark dispatched: %v", err)
	}
	assertPending(t, "inv-2")
	if err := s.Read(ctx, func(tx *store.ReadTx) error {
		dispatched, err := tx.ListDispatchedOutbox(ctx, "agent_invocation_requested")
		if err != nil {
			return err
		}
		if len(dispatched) != 1 || dispatched[0].IdempotencyKey != "inv-1" {
			t.Fatalf("dispatched entries = %+v, want inv-1", dispatched)
		}
		if _, err := tx.ListDispatchedOutbox(ctx, ""); err == nil {
			t.Fatal("ListDispatchedOutbox accepted an empty kind")
		}
		entry, err := tx.GetOutbox(ctx, "inv-1")
		if err != nil {
			return err
		}
		if entry.IdempotencyKey != "inv-1" || !entry.Dispatched() {
			t.Fatalf("dispatched entry = %+v", entry)
		}
		if _, err := tx.GetOutbox(ctx, "missing"); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("missing outbox error = %v, want ErrNotFound", err)
		}
		if _, err := tx.GetOutbox(ctx, ""); err == nil {
			t.Fatal("GetOutbox accepted an empty key")
		}
		inbox, err := tx.GetInbox(ctx, "inbox-key")
		if err != nil {
			return err
		}
		if inbox.IdempotencyKey != "inbox-key" || inbox.Kind != "kind" {
			t.Fatalf("inbox entry = %+v", inbox)
		}
		if _, err := tx.GetInbox(ctx, "missing"); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("missing inbox error = %v, want ErrNotFound", err)
		}
		if _, err := tx.GetInbox(ctx, ""); err == nil {
			t.Fatal("GetInbox accepted an empty key")
		}
		return nil
	}); err != nil {
		t.Fatalf("get dispatched outbox: %v", err)
	}
}

func TestMarkOutboxDispatchedInvisibleToSync(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openStore(t, store.Options{})

	err := s.WriteInternal(ctx, func(tx *store.InternalTx) error {
		_, _, err := tx.EnqueueOutbox(ctx, "inv-1", "agent_invocation_requested", nil)
		return err
	})
	if err != nil {
		t.Fatalf("seed: %v", err)
	}
	before, err := s.ServerState(ctx)
	if err != nil {
		t.Fatalf("server state: %v", err)
	}
	err = s.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.MarkOutboxDispatched(ctx, "inv-1")
	})
	if err != nil {
		t.Fatalf("mark dispatched: %v", err)
	}
	after, err := s.ServerState(ctx)
	if err != nil {
		t.Fatalf("server state: %v", err)
	}
	if after.Revision != before.Revision {
		t.Fatalf("revision moved %d -> %d; dispatch bookkeeping must be invisible to sync", before.Revision, after.Revision)
	}
}

func TestRecordDispatchedOutboxIsWriteOnceVisibleAndNeverPending(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openStore(t, store.Options{})
	before, err := s.ServerState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	payload := []byte(`{"outcome":"published"}`)
	if err := s.Write(ctx, func(tx *store.WriteTx) error {
		entry, inserted, err := tx.RecordDispatchedOutbox(ctx, "completion/cmd-1", "completion", payload)
		if err != nil {
			return err
		}
		if !inserted || !entry.Dispatched() {
			t.Fatalf("completion entry = %+v, inserted %t", entry, inserted)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	after, err := s.ServerState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if after.Revision != before.Revision+1 {
		t.Fatalf("revision = %d, want %d", after.Revision, before.Revision+1)
	}
	if err := s.Read(ctx, func(tx *store.ReadTx) error {
		pending, err := tx.ListPendingOutbox(ctx, "completion")
		if err != nil {
			return err
		}
		if len(pending) != 0 {
			t.Fatalf("completion entered pending scan: %+v", pending)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.Write(ctx, func(tx *store.WriteTx) error {
		entry, inserted, err := tx.RecordDispatchedOutbox(ctx, "completion/cmd-1", "completion", payload)
		if err != nil {
			return err
		}
		if inserted || !entry.Dispatched() {
			t.Fatalf("replay entry = %+v, inserted %t", entry, inserted)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestPromoteOutboxRefinesPendingRowInPlace(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openStore(t, store.Options{})
	placeholder := []byte(`{"reserved":true}`)
	final := []byte(`{"intent":true}`)

	var before store.QueueEntry
	if err := s.WriteInternal(ctx, func(tx *store.InternalTx) error {
		var err error
		before, _, err = tx.EnqueueOutbox(ctx, "key-1", "reservation", placeholder)
		return err
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}

	var after store.QueueEntry
	var promoted bool
	if err := s.WriteInternal(ctx, func(tx *store.InternalTx) error {
		var err error
		after, promoted, err = tx.PromoteOutbox(ctx, "key-1", "reservation", "intent", placeholder, final)
		return err
	}); err != nil {
		t.Fatalf("PromoteOutbox: %v", err)
	}
	if !promoted {
		t.Error("promoted = false, want true")
	}
	if after.ID != before.ID || !after.CreatedAt.Equal(before.CreatedAt) {
		t.Errorf("promotion moved the row: id %d -> %d, created_at %v -> %v",
			before.ID, after.ID, before.CreatedAt, after.CreatedAt)
	}
	if after.Kind != "intent" || !bytes.Equal(after.Payload, final) {
		t.Errorf("promoted row = kind %q payload %q, want kind \"intent\" payload %q",
			after.Kind, after.Payload, final)
	}
	if after.Dispatched() || after.Quarantined() {
		t.Errorf("promoted row status = %q, want pending so recovery still scans it", after.Status)
	}

	var pending []store.QueueEntry
	if err := s.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		pending, err = tx.ListPendingOutbox(ctx, "intent")
		return err
	}); err != nil {
		t.Fatalf("list pending: %v", err)
	}
	if len(pending) != 1 || pending[0].IdempotencyKey != "key-1" {
		t.Fatalf("pending under the final kind = %+v, want the promoted row", pending)
	}
}

func TestPromoteOutboxRefusesRowThatMoved(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	placeholder := []byte(`{"reserved":true}`)
	final := []byte(`{"intent":true}`)
	cases := []struct {
		name          string
		seedKind      string
		seedPayload   []byte
		dispatch      bool
		fromKind      string
		expectPayload []byte
	}{
		{"wrong from kind", "other", placeholder, false, "reservation", placeholder},
		{"changed payload", "reservation", []byte(`{"reserved":false}`), false, "reservation", placeholder},
		{"already dispatched", "reservation", placeholder, true, "reservation", placeholder},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := openStore(t, store.Options{})
			if err := s.WriteInternal(ctx, func(tx *store.InternalTx) error {
				if _, _, err := tx.EnqueueOutbox(ctx, "key-1", tc.seedKind, tc.seedPayload); err != nil {
					return err
				}
				if tc.dispatch {
					return tx.MarkOutboxDispatched(ctx, "key-1")
				}
				return nil
			}); err != nil {
				t.Fatalf("seed: %v", err)
			}

			var entry store.QueueEntry
			var promoted bool
			if err := s.WriteInternal(ctx, func(tx *store.InternalTx) error {
				var err error
				entry, promoted, err = tx.PromoteOutbox(
					ctx, "key-1", tc.fromKind, "intent", tc.expectPayload, final)
				return err
			}); err != nil {
				t.Fatalf("PromoteOutbox: %v", err)
			}
			if promoted {
				t.Error("promoted = true, want false")
			}
			if entry.Kind != tc.seedKind || !bytes.Equal(entry.Payload, tc.seedPayload) {
				t.Errorf("row = kind %q payload %q, want it untouched (kind %q payload %q)",
					entry.Kind, entry.Payload, tc.seedKind, tc.seedPayload)
			}
		})
	}
}

func TestPromoteOutboxSecondAttemptReportsNotPromoted(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openStore(t, store.Options{})
	placeholder := []byte(`{"reserved":true}`)
	final := []byte(`{"intent":true}`)

	if err := s.WriteInternal(ctx, func(tx *store.InternalTx) error {
		if _, _, err := tx.EnqueueOutbox(ctx, "key-1", "reservation", placeholder); err != nil {
			return err
		}
		_, _, err := tx.PromoteOutbox(ctx, "key-1", "reservation", "intent", placeholder, final)
		return err
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}

	var entry store.QueueEntry
	var promoted bool
	if err := s.WriteInternal(ctx, func(tx *store.InternalTx) error {
		var err error
		entry, promoted, err = tx.PromoteOutbox(ctx, "key-1", "reservation", "intent", placeholder, final)
		return err
	}); err != nil {
		t.Fatalf("second PromoteOutbox: %v", err)
	}
	if promoted {
		t.Error("second promoted = true, want false")
	}
	if entry.Kind != "intent" || !bytes.Equal(entry.Payload, final) {
		t.Errorf("row = kind %q payload %q, want the already-promoted intent", entry.Kind, entry.Payload)
	}
}

func TestPromoteOutboxRejectsUnusableRequest(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openStore(t, store.Options{})
	if err := s.WriteInternal(ctx, func(tx *store.InternalTx) error {
		_, _, err := tx.EnqueueOutbox(ctx, "key-1", "reservation", []byte(`{}`))
		return err
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	cases := []struct {
		name     string
		key      string
		fromKind string
		toKind   string
		wantErr  error
	}{
		{"empty key", "", "reservation", "intent", nil},
		{"empty from kind", "key-1", "", "intent", nil},
		{"empty to kind", "key-1", "reservation", "", nil},
		{"unchanged kind", "key-1", "intent", "intent", nil},
		{"missing row", "key-2", "reservation", "intent", store.ErrNotFound},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := s.WriteInternal(ctx, func(tx *store.InternalTx) error {
				_, _, err := tx.PromoteOutbox(ctx, tc.key, tc.fromKind, tc.toKind, []byte(`{}`), []byte(`{}`))
				return err
			})
			if err == nil {
				t.Fatal("PromoteOutbox accepted an unusable request, want error")
			}
			if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
				t.Fatalf("PromoteOutbox error = %v, want %v", err, tc.wantErr)
			}
		})
	}
}

func TestSettleInboxMarksTheProvenRow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openStore(t, store.Options{})
	payload := []byte(`{"terminal":true}`)
	if err := s.WriteInternal(ctx, func(tx *store.InternalTx) error {
		entry, _, err := tx.RecordInbox(ctx, "key-1", "terminal", payload)
		if err != nil {
			return err
		}
		if entry.Settled() {
			t.Errorf("new inbox row status = %q, want pending", entry.Status)
		}
		if err := tx.SettleInbox(ctx, "key-1", "terminal", payload); err != nil {
			return err
		}
		return tx.SettleInbox(ctx, "key-1", "terminal", payload)
	}); err != nil {
		t.Fatalf("settle: %v", err)
	}
	if err := s.WriteInternal(ctx, func(tx *store.InternalTx) error {
		entry, inserted, err := tx.RecordInbox(ctx, "key-1", "terminal", payload)
		if err != nil {
			return err
		}
		if inserted || !entry.Settled() || !bytes.Equal(entry.Payload, payload) {
			t.Errorf("RecordInbox on a settled row = %+v inserted %t, want the settled row", entry, inserted)
		}
		return nil
	}); err != nil {
		t.Fatalf("re-record: %v", err)
	}
}

func TestSettleInboxRefusesARowItDidNotProve(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openStore(t, store.Options{})
	payload := []byte(`{"terminal":true}`)
	if err := s.WriteInternal(ctx, func(tx *store.InternalTx) error {
		_, _, err := tx.RecordInbox(ctx, "key-1", "terminal", payload)
		return err
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	for _, tc := range []struct {
		name, key, kind string
		payload         []byte
	}{
		{"different payload", "key-1", "terminal", []byte(`{"terminal":false}`)},
		{"different kind", "key-1", "other", payload},
		{"missing row", "key-2", "terminal", payload},
	} {
		err := s.WriteInternal(ctx, func(tx *store.InternalTx) error {
			return tx.SettleInbox(ctx, tc.key, tc.kind, tc.payload)
		})
		if !errors.Is(err, store.ErrImmutableConflict) {
			t.Errorf("%s: SettleInbox = %v, want ErrImmutableConflict", tc.name, err)
		}
	}
	if err := s.Read(ctx, func(tx *store.ReadTx) error {
		entry, err := tx.GetInbox(ctx, "key-1")
		if err != nil {
			return err
		}
		if entry.Settled() {
			t.Error("a refused settle left the row settled")
		}
		return nil
	}); err != nil {
		t.Fatalf("read: %v", err)
	}
}

func TestTryMarkOutboxDispatchingGrantsOneOwnerAndReleaseNeverReopensAHandoff(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openStore(t, store.Options{})
	if err := s.WriteInternal(ctx, func(tx *store.InternalTx) error {
		_, _, err := tx.EnqueueOutbox(ctx, "inv-1", "agent_invocation_requested", nil)
		return err
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	try := func(step string, want bool) {
		t.Helper()
		var got bool
		if err := s.WriteInternal(ctx, func(tx *store.InternalTx) error {
			var err error
			got, err = tx.TryMarkOutboxDispatching(ctx, "inv-1")
			return err
		}); err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		if got != want {
			t.Fatalf("%s: TryMarkOutboxDispatching = %v, want %v", step, got, want)
		}
	}
	write := func(step string, fn func(tx *store.InternalTx) error) {
		t.Helper()
		if err := s.WriteInternal(ctx, fn); err != nil {
			t.Fatalf("%s: %v", step, err)
		}
	}
	try("first claim", true)
	try("second claim while reserved", false)
	write("release", func(tx *store.InternalTx) error { return tx.ReleaseOutboxDispatch(ctx, "inv-1") })
	try("claim after release", true)
	write("mark dispatched", func(tx *store.InternalTx) error { return tx.MarkOutboxDispatched(ctx, "inv-1") })
	write("release after handoff", func(tx *store.InternalTx) error { return tx.ReleaseOutboxDispatch(ctx, "inv-1") })
	try("claim after handoff", false)
	if err := s.Read(ctx, func(tx *store.ReadTx) error {
		entry, err := tx.GetOutbox(ctx, "inv-1")
		if err != nil {
			return err
		}
		if !entry.Dispatched() {
			t.Errorf("entry after release of a handoff = %+v, want dispatched", entry)
		}
		return nil
	}); err != nil {
		t.Fatalf("read: %v", err)
	}
	write("empty keys", func(tx *store.InternalTx) error {
		if _, err := tx.TryMarkOutboxDispatching(ctx, ""); err == nil {
			t.Error("TryMarkOutboxDispatching accepted an empty key")
		}
		if err := tx.ReleaseOutboxDispatch(ctx, ""); err == nil {
			t.Error("ReleaseOutboxDispatch accepted an empty key")
		}
		return nil
	})
}
