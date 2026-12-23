package main

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/daemoncompose"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

const notReadyDetail = "no default branch"

func refuseNotReady(_ context.Context, _ *store.ReadTx, project domain.ProjectID) error {
	return &domain.ProjectNotReadyError{ProjectID: project, NotPassed: []domain.ProjectReadinessResult{{
		Check: domain.ProjectReadinessRepositoryBase, Status: domain.ProjectReadinessFailed, Detail: notReadyDetail,
	}}}
}

func requireSubmissionAbsent(t *testing.T, st *store.Store, req submitApplyRequest) {
	t.Helper()
	if err := st.Read(t.Context(), func(tx *store.ReadTx) error {
		for _, runID := range []domain.RunID{req.ImplementationRunID, req.SpecificationRunID} {
			if _, err := tx.GetRun(t.Context(), runID); !errors.Is(err, store.ErrNotFound) {
				t.Fatalf("run %s = %v, want absent", runID, err)
			}
		}
		if _, err := tx.GetManualSubmission(t.Context(), "cli:"+req.SubmissionID); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("manual submission = %v, want absent", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestSubmitApplyRefusedWhileProjectNotReady(t *testing.T) {
	t.Parallel()
	req := declareApplyRequest(t, egressApplyRequest(t, nil))
	st := storetest.Open(t, filepath.Join(t.TempDir(), "state.db"), store.Options{})
	blobs, err := signet.NewBlobStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	if _, err := applySubmissionWithGate(t.Context(), st, blobs, req, refuseNotReady, nil); !errors.Is(err, domain.ErrProjectNotReady) {
		t.Fatalf("apply = %v, want ErrProjectNotReady", err)
	}
	requireSubmissionAbsent(t, st, req)

	recorded, err := applySubmissionWithGate(t.Context(), st, blobs, req, nil, nil)
	if err != nil {
		t.Fatalf("apply once ready: %v", err)
	}
	replayed, err := applySubmissionWithGate(t.Context(), st, blobs, req, refuseNotReady, nil)
	if err != nil || replayed.ImplementationRunID != recorded.ImplementationRunID {
		t.Fatalf("replay = %+v, %v; want the recorded submission %+v", replayed, err, recorded)
	}
}

func TestSubmitApplyChecksClaimsOnlyForNewSubmissions(t *testing.T) {
	t.Parallel()
	req := declareApplyRequest(t, egressApplyRequest(t, nil))
	st := storetest.Open(t, filepath.Join(t.TempDir(), "state.db"), store.Options{})
	blobs, err := signet.NewBlobStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	refuse := func(context.Context, signet.PendingSubmission) error { return signet.ErrIssueClaimed }

	if _, err := applySubmissionWithGate(t.Context(), st, blobs, req, nil, refuse); !errors.Is(err, signet.ErrIssueClaimed) {
		t.Fatalf("apply while claimed = %v, want ErrIssueClaimed", err)
	}
	requireSubmissionAbsent(t, st, req)
	allow := func(context.Context, signet.PendingSubmission) error { return nil }
	recorded, err := applySubmissionWithGate(t.Context(), st, blobs, req, nil, allow)
	if err != nil {
		t.Fatalf("apply once released: %v", err)
	}
	replayed, err := applySubmissionWithGate(t.Context(), st, blobs, req, nil, refuse)
	if err != nil || replayed.ImplementationRunID != recorded.ImplementationRunID {
		t.Fatalf("replay = %+v, %v; want the recorded submission %+v", replayed, err, recorded)
	}

	duplicate := egressApplyRequest(t, nil)
	duplicate.SubmissionID = "egress-again"
	duplicate = declareApplyRequest(t, duplicate)
	_, err = applySubmissionWithGate(t.Context(), st, blobs, duplicate, nil, refuse)
	if named, ok := errors.AsType[duplicateSourceError](err); !ok || named.task != recorded.TaskID {
		t.Fatalf("unfinished duplicate while claimed = %v, want a refusal naming task %s", err, recorded.TaskID)
	}
}

func TestControlSocketAppliesTheReadinessGateToSubmissions(t *testing.T) {
	t.Parallel()
	req := declareApplyRequest(t, egressApplyRequest(t, nil))
	submit := func(
		t *testing.T, gate engine.ProjectReadinessGate, check signet.SubmissionCheck,
	) (*store.Store, submitResult, error) {
		t.Helper()
		root, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		dbPath := filepath.Join(root, "state.db")
		st := storetest.Open(t, dbPath, store.Options{})
		blobs, err := signet.NewBlobStore(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		control, err := newPairingControl(dbPath, t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		socket := pairingControlSocket{pairing: control, environment: environmentProd, execution: executionClaude}
		socket.Configure("http://127.0.0.1:7331", nil)
		socket.RegisterRoutes(daemoncompose.ControlRouteInputs{
			Store: st, Blobs: blobs, ProjectReadinessGate: gate, SubmissionCheck: check,
		})
		served := make(chan error, 1)
		go func() { served <- socket.Serve() }()
		t.Cleanup(func() {
			_ = socket.Close()
			if err := <-served; !errors.Is(err, http.ErrServerClosed) {
				t.Error(err)
			}
		})
		if err := socket.Publish(); err != nil {
			t.Fatal(err)
		}
		client, err := newControlClient(dbPath)
		if err != nil {
			t.Fatal(err)
		}
		var result submitResult
		err = client.call(t.Context(), "/submissions", req, &result)
		return st, result, err
	}

	t.Run("refused", func(t *testing.T) {
		t.Parallel()
		st, _, err := submit(t, refuseNotReady, nil)
		if err == nil || !strings.Contains(err.Error(), notReadyDetail) {
			t.Fatalf("submission = %v, want the gate's refusal", err)
		}
		requireSubmissionAbsent(t, st, req)
	})
	t.Run("claimed", func(t *testing.T) {
		t.Parallel()
		refusal := &signet.IssueClaimedError{Issue: "ISSUE", Holder: "hand-run session", Link: "LINK"}
		st, _, err := submit(t, nil, func(_ context.Context, in signet.PendingSubmission) error {
			if in.ProjectID != req.ProjectID || !bytes.Equal(in.Source, req.SpecBody) {
				t.Errorf("checked %s %q", in.ProjectID, in.Source)
			}
			return refusal
		})
		if err == nil || !strings.Contains(err.Error(), refusal.Error()) {
			t.Fatalf("submission = %v, want the claim refusal", err)
		}
		requireSubmissionAbsent(t, st, req)
	})
	t.Run("accepted", func(t *testing.T) {
		t.Parallel()
		st, result, err := submit(t, nil, nil)
		if err != nil || result.ImplementationRunID != req.ImplementationRunID {
			t.Fatalf("submission = %+v, %v; want run %s", result, err, req.ImplementationRunID)
		}
		if err := st.Read(t.Context(), func(tx *store.ReadTx) error {
			_, err := tx.GetRun(t.Context(), req.SpecificationRunID)
			return err
		}); err != nil {
			t.Fatalf("read the recorded run: %v", err)
		}
	})
}
