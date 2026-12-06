package store_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func TestInternalTxCannotWriteSynchronizedState(t *testing.T) {
	t.Parallel()
	writeTx := reflect.TypeOf(&store.WriteTx{})
	internalTx := reflect.TypeOf(&store.InternalTx{})

	var puts []string
	for i := range writeTx.NumMethod() {
		if name := writeTx.Method(i).Name; strings.HasPrefix(name, "Put") {
			puts = append(puts, name)
		}
	}
	if len(puts) == 0 {
		t.Fatal("no Put* methods found on *store.WriteTx; the reflection surface changed")
	}
	for _, name := range puts {
		if _, ok := internalTx.MethodByName(name); ok {
			t.Errorf("*store.InternalTx exposes %s: an internal (non-revision-bumping) transaction can write synchronized state (#38 regression)", name)
		}
	}

	for _, name := range []string{
		"RecordUsagePool", "RecordAuthIdentity", "RecordClientEnrollment",
	} {
		if _, ok := writeTx.MethodByName(name); !ok {
			t.Errorf("*store.WriteTx lacks %s; update this list to the synchronized writer's current name", name)
		}
		if _, ok := internalTx.MethodByName(name); ok {
			t.Errorf("*store.InternalTx exposes %s: an internal (non-revision-bumping) transaction can write synchronized state (#2487 regression)", name)
		}
	}

	for _, name := range []string{
		"EnqueueOutbox", "RecordInbox",
		"MintPairingCode", "ConsumePairingCode", "RecordDeviceCredential",
	} {
		if _, ok := internalTx.MethodByName(name); !ok {
			t.Errorf("*store.InternalTx lost %s; the inbox/outbox internal-write use case is broken", name)
		}
		if _, ok := writeTx.MethodByName(name); !ok {
			t.Errorf("*store.WriteTx lost %s; committing a queue entry alongside a client-visible decision is broken", name)
		}
	}
	if _, ok := internalTx.MethodByName("RecordDispatchedOutbox"); ok {
		t.Error("*store.InternalTx exposes RecordDispatchedOutbox; completion facts could bypass the revision bump")
	}
}
