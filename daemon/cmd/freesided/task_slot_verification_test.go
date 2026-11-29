package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

// TestTaskSlotVerificationCommand: the command sets and clears the task's
// setting, the task's record shows it, and flags that don't form one request
// change nothing.
func TestTaskSlotVerificationCommand(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	st := storetest.Open(t, dbPath, store.Options{})
	run := seedReviewedRun(t, st, "run-slot-verification")
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	task := string(run.TaskID)
	command := func(args ...string) (taskSlotVerificationResult, error) {
		t.Helper()
		var stdout bytes.Buffer
		err := runTaskSlotVerificationCommand(t.Context(), args, &stdout, io.Discard)
		var result taskSlotVerificationResult
		if err == nil {
			if decodeErr := json.Unmarshal(stdout.Bytes(), &result); decodeErr != nil {
				t.Fatalf("decode %q: %v", stdout.String(), decodeErr)
			}
		}
		return result, err
	}
	shown := func() *taskRecordSlotVerification {
		t.Helper()
		st, err := store.Open(t.Context(), dbPath, store.Options{})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = st.Close() }()
		var record taskRecord
		if err := st.Read(t.Context(), func(tx *store.ReadTx) error {
			var err error
			record, err = readTaskRecord(t.Context(), tx, run.TaskID, time.Now().UTC())
			return err
		}); err != nil || record.SlotVerificationError != nil {
			t.Fatalf("record: %v, %+v", err, record.SlotVerificationError)
		}
		return record.SlotVerification
	}

	for name, tc := range map[string]struct {
		args []string
		want error
	}{
		"missing task":          {[]string{"-db", dbPath, "-task", "task-missing", "-set"}, store.ErrNotFound},
		"no db":                 {[]string{"-task", task, "-set"}, nil},
		"no task":               {[]string{"-db", dbPath, "-set"}, nil},
		"neither set nor clear": {[]string{"-db", dbPath, "-task", task}, nil},
		"both set and clear":    {[]string{"-db", dbPath, "-task", task, "-set", "-clear"}, nil},
	} {
		if _, err := command(tc.args...); err == nil || (tc.want != nil && !errors.Is(err, tc.want)) {
			t.Errorf("%s: err = %v, want %v", name, err, tc.want)
		}
	}
	if got := shown(); got != nil {
		t.Fatalf("record after refusals: %+v", got)
	}

	set, err := command("-db", dbPath, "-task", task, "-set")
	if err != nil {
		t.Fatal(err)
	}
	if set.TaskID != run.TaskID || set.SlotVerification == nil ||
		!strings.HasPrefix(set.SlotVerification.SetBy, "cli:") || set.Removed {
		t.Fatalf("set = %+v", set)
	}
	if got := shown(); got == nil || got.SetBy != set.SlotVerification.SetBy || !got.SetAt.Equal(set.SlotVerification.SetAt) {
		t.Fatalf("record after set: %+v, want %+v", got, set.SlotVerification)
	}
	for _, want := range []bool{true, false} {
		cleared, err := command("-db", dbPath, "-task", task, "-clear")
		if err != nil || cleared.SlotVerification != nil || cleared.Removed != want {
			t.Fatalf("clear = %+v, %v; want removed %t", cleared, err, want)
		}
	}
	if got := shown(); got != nil {
		t.Fatalf("record after clear: %+v", got)
	}
}
