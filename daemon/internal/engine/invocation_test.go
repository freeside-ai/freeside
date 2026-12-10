package engine

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func TestDecodeInvocationRequestRejectsMalformedPayloads(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		payload string
		wantErr error
	}{
		{"empty", ``, nil},
		{"trailing value", `{"invocation_id":"inv-1","conversation_id":"conv-1","item_id":"item-1","item_version":1} {}`, nil},
		{"unknown field", `{"invocation_id":"inv-1","conversation_id":"conv-1","item_id":"item-1","item_version":1,"run_id":"run-foreign"}`, nil},
		{"missing invocation", `{"conversation_id":"conv-1","item_id":"item-1","item_version":1}`, domain.ErrEmptyID},
		{"missing conversation", `{"invocation_id":"inv-1","item_id":"item-1","item_version":1}`, domain.ErrEmptyID},
		{"missing item", `{"invocation_id":"inv-1","conversation_id":"conv-1","item_version":1}`, domain.ErrEmptyID},
		{"zero item version", `{"invocation_id":"inv-1","conversation_id":"conv-1","item_id":"item-1","item_version":0}`, domain.ErrNonPositive},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := decodeInvocationRequest([]byte(tc.payload))
			if err == nil {
				t.Fatal("decode accepted malformed payload")
			}
			if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
				t.Fatalf("decode error = %v, want %v", err, tc.wantErr)
			}
		})
	}
}

func TestDecodeInvocationRequestAcceptsCanonicalPayload(t *testing.T) {
	t.Parallel()
	got, err := decodeInvocationRequest([]byte(
		`{"invocation_id":"inv-1","conversation_id":"conv-1","item_id":"item-1","item_version":2}`,
	))
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got.InvocationID != "inv-1" || got.ConversationID != "conv-1" ||
		got.ItemID != "item-1" || got.ItemVersion != 2 {
		t.Fatalf("decoded request = %#v", got)
	}
}

func TestMutableAdmissionPolicyRefusalIsAHold(t *testing.T) {
	t.Parallel()
	for _, err := range []error{
		store.ErrBackendNotConformant,
		domain.ErrConformanceConfigurationUnbound,
		domain.ErrAdmissionConfigurationMismatch,
		domain.ErrAdmissionExceedsConformance,
		domain.ErrUnknownAdmissionFloor,
		domain.ErrCapabilityBelowFloor,
		domain.ErrCredentialModeNotApproved,
		domain.ErrWaiverNotConfigured,
		domain.ErrBackupHealthUnavailable,
		domain.ErrCheckpointNotEncrypted,
		domain.ErrCheckpointNotCurrent,
		domain.ErrArtifactClosureIncomplete,
		domain.ErrRestoreTestStale,
		domain.ErrInvalidBackupHealthStatus,
		store.ErrRepositoryUntrusted,
		publish.ErrJanitorInactive,
		domain.ErrRepositoryIdentityMismatch,
		domain.ErrTrustProfileSuperseded,
		domain.ErrReviewConfigurationUnapproved,
	} {
		if !MutableAdmissionPolicyRefusal(fmt.Errorf("accept result: %w", err)) {
			t.Errorf("%v was not classified as mutable policy drift", err)
		}
		if !unattendedDispatchRefusal(fmt.Errorf("record admission: %w", err)) {
			t.Errorf("%v was not classified as a dispatch hold", err)
		}
	}
	if MutableAdmissionPolicyRefusal(errors.New("database is corrupt")) {
		t.Fatal("unrelated correctness error was classified as mutable policy drift")
	}
	for _, err := range []error{
		domain.ErrAdmissionInconsistent,
		domain.ErrWaiverRepositoryMismatch,
		domain.ErrTrustProfileInconsistent,
	} {
		if MutableAdmissionPolicyRefusal(err) {
			t.Errorf("%v was classified as mutable policy drift", err)
		}
	}
}

func TestCompletionAcceptedByItsOwnMessageWhileAwaitingAgain(t *testing.T) {
	t.Parallel()
	conversation := domain.Conversation{
		Status: domain.ConversationAwaitingAgent,
		Messages: []domain.Message{
			{ID: "msg-agent-inv-1", Author: domain.AuthorAgent},
		},
	}
	if accepted, err := completionAlreadyAccepted(conversation, "inv-1"); err != nil || !accepted {
		t.Fatalf("older attempt with its message = %t, %v; want accepted", accepted, err)
	}
	if accepted, err := completionAlreadyAccepted(conversation, "inv-2"); err != nil || accepted {
		t.Fatalf("newer attempt without its message = %t, %v; want not yet accepted", accepted, err)
	}
}

func TestUnknownInvocationWaitsOnlyWhileItsIntentIsPending(t *testing.T) {
	t.Parallel()
	h := newDrainDispatchFixture(t, func(driver exec.StageDriver) exec.StageDriver {
		return &failFirstStart{StageDriver: driver}
	})
	h.fixture.submit(t)
	if _, err := h.engine.dispatchPendingInvocations(t.Context()); err == nil {
		t.Fatal("the injected start failure did not surface")
	}
	attempt := func() domain.Attempt {
		t.Helper()
		var found domain.Attempt
		if err := h.fixture.store.Read(t.Context(), func(tx *store.ReadTx) error {
			run, err := tx.GetRun(t.Context(), "specification-run")
			for _, stage := range run.Stages {
				for _, a := range stage.Attempts {
					if a.InvocationID == h.invocationID {
						found = a
					}
				}
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return found
	}
	started := h.engine.driver
	h.engine.driver = inspectDriver{started, exec.ErrUnknownInvocation}
	if _, ready, err := h.engine.collectTerminal(t.Context(), "specification-run", attempt()); ready || err != nil {
		t.Fatalf("unknown with its intent pending = %t, %v; want a wait", ready, err)
	}
	h.engine.driver = started
	if got := h.dispatch(t); got != 1 {
		t.Fatalf("started %d, want the recorded attempt", got)
	}
	h.engine.driver = inspectDriver{started, exec.ErrUnknownInvocation}
	if _, _, err := h.engine.collectTerminal(t.Context(), "specification-run", attempt()); !errors.Is(err, exec.ErrUnknownInvocation) {
		t.Fatalf("unknown after dispatch = %v, want the invocation lost", err)
	}
}

type statusInspectDriver struct {
	exec.StageDriver
	status exec.Status
}

func (d statusInspectDriver) Inspect(context.Context, domain.InvocationID) (exec.Inspection, error) {
	return exec.Inspection{Status: d.status, Live: d.status == exec.StatusRunning}, nil
}

func TestRunningInspectionMarksAttemptsInFlight(t *testing.T) {
	t.Parallel()
	h := newDrainDispatchFixture(t, nil)
	h.fixture.submit(t)
	if got := h.dispatch(t); got != 1 {
		t.Fatalf("started %d, want 1", got)
	}
	var attempt domain.Attempt
	if err := h.fixture.store.Read(t.Context(), func(tx *store.ReadTx) error {
		run, err := tx.GetRun(t.Context(), "specification-run")
		for _, stage := range run.Stages {
			for _, a := range stage.Attempts {
				if a.InvocationID == h.invocationID {
					attempt = a
				}
			}
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	h.engine.driver = statusInspectDriver{StageDriver: h.engine.driver, status: exec.StatusRunning}
	if _, ready, err := h.engine.collectTerminal(t.Context(), "specification-run", attempt); ready || err != nil {
		t.Fatalf("running inspect = %t, %v; want not ready and nil", ready, err)
	}
	if !h.engine.attemptsInFlight.Swap(false) {
		t.Fatal("StatusRunning inspection did not mark attemptsInFlight")
	}
}
