package engine

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

func publicationClosureWaitEntry(t *testing.T, kind, key string, wait productionClosureWait) store.QueueEntry {
	t.Helper()
	payload, err := json.Marshal(wait)
	if err != nil {
		t.Fatal(err)
	}
	return store.QueueEntry{Kind: kind, IdempotencyKey: key, Payload: payload}
}

func TestClosureWaitRowMustMatchItsKeyKindAndShape(t *testing.T) {
	t.Parallel()
	good := productionClosureWait{
		Version: productionClosureWaitVersion, TaskKey: "task-1", ReadyItemID: "ready-1", InstanceID: "instance-1",
	}
	digests, err := ProductionClosureWaitBackupPayloadDigests(
		publicationClosureWaitEntry(t, KindProductionClosureWait, productionClosureWaitKey("task-1"), good))
	if err != nil || len(digests) != 0 {
		t.Fatalf("valid wait = %v, %v; want no digests and no error", digests, err)
	}
	newer, noReady, noInstance := good, good, good
	newer.Version = "freeside.production-closure-wait/v2"
	noReady.ReadyItemID = ""
	noInstance.InstanceID = ""
	for name, entry := range map[string]store.QueueEntry{
		"another kind":        publicationClosureWaitEntry(t, KindProductionPublicationRequested, productionClosureWaitKey("task-1"), good),
		"another task's key":  publicationClosureWaitEntry(t, KindProductionClosureWait, productionClosureWaitKey("task-2"), good),
		"a newer version":     publicationClosureWaitEntry(t, KindProductionClosureWait, productionClosureWaitKey("task-1"), newer),
		"no ready item":       publicationClosureWaitEntry(t, KindProductionClosureWait, productionClosureWaitKey("task-1"), noReady),
		"no closure instance": publicationClosureWaitEntry(t, KindProductionClosureWait, productionClosureWaitKey("task-1"), noInstance),
	} {
		if _, err := ProductionClosureWaitBackupPayloadDigests(entry); !errors.Is(err, domain.ErrParentKeyMismatch) {
			t.Errorf("%s: %v, want ErrParentKeyMismatch", name, err)
		}
	}
}

func TestClosureHoldOnlyForAnAuthoredRecipeUnderTheHumanGate(t *testing.T) {
	t.Parallel()
	closed, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "store.db"), store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := closed.Close(); err != nil {
		t.Fatal(err)
	}
	w := &productionPublicationWorkflow{store: closed}
	gated := productionBinding{resolvedPolicy: closureTestPolicy(t, "true")}
	byPolicy := productionBinding{resolvedPolicy: closureTestPolicy(t, "")}
	for name, tc := range map[string]struct {
		recipe  string
		binding productionBinding
	}{
		"v1 recipe under the gate":  {clientPublicationRecipeV1, gated},
		"authored recipe by policy": {clientPublicationRecipeV2, byPolicy},
	} {
		task := productionPublicationTask{RunID: "run-1", PublicationID: "pub-1", Publication: ProductionPublication{Recipe: tc.recipe}}
		instance, held, err := w.closureHoldInstance(context.Background(), task, tc.binding)
		if held || instance != "" || err != nil {
			t.Errorf("%s: held=%t instance=%q err=%v, want no hold", name, held, instance, err)
		}
	}
}

func TestRetireClosureWaitsRetiresOnlyTheWaitRows(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := storetest.Open(t, filepath.Join(t.TempDir(), "store.db"), store.Options{})
	w := &productionPublicationWorkflow{store: s}
	wait := publicationClosureWaitEntry(t, KindProductionClosureWait, productionClosureWaitKey("task-1"), productionClosureWait{
		Version: productionClosureWaitVersion, TaskKey: "task-1", ReadyItemID: "ready-1", InstanceID: "instance-1",
	})
	if err := s.WriteInternal(ctx, func(tx *store.InternalTx) error {
		if _, _, err := tx.EnqueueOutbox(ctx, wait.IdempotencyKey, wait.Kind, wait.Payload); err != nil {
			return err
		}
		_, _, err := tx.EnqueueOutbox(ctx, "task-1", KindProductionPublicationRequested, []byte(`{}`))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := w.retireClosureWaits(ctx, []string{"task-1", "task-missing"}); err != nil {
		t.Fatalf("retire waits with a missing one: %v", err)
	}
	if err := s.Read(ctx, func(tx *store.ReadTx) error {
		waits, err := tx.ListPendingOutbox(ctx, KindProductionClosureWait)
		if err != nil {
			return err
		}
		tasks, err := tx.ListPendingOutbox(ctx, KindProductionPublicationRequested)
		if err != nil {
			return err
		}
		if len(waits) != 0 || len(tasks) != 1 {
			t.Errorf("pending waits %d and tasks %d, want 0 and 1", len(waits), len(tasks))
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
