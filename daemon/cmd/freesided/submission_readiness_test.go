package main

import (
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

// refuseNotReady is a readiness gate that refuses every project.
func refuseNotReady(_ context.Context, _ *store.ReadTx, project domain.ProjectID) error {
	return &domain.ProjectNotReadyError{ProjectID: project, NotPassed: []domain.ProjectReadinessResult{{
		Check: domain.ProjectReadinessRepositoryBase, Status: domain.ProjectReadinessFailed, Detail: notReadyDetail,
	}}}
}

// requireSubmissionAbsent fails unless the store holds no run or manual
// submission for req.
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

// TestSubmitApplyRefusedWhileProjectNotReady: a submission through the
// daemon's control socket for a project that is not ready is refused and
// writes no run or submission; once recorded, the same submission replays
// while the project is not ready.
func TestSubmitApplyRefusedWhileProjectNotReady(t *testing.T) {
	t.Parallel()
	req := declareApplyRequest(t, egressApplyRequest(t, nil))
	st := storetest.Open(t, filepath.Join(t.TempDir(), "state.db"), store.Options{})
	blobs, err := signet.NewBlobStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	if _, err := applyLaunchSubmission(t.Context(), st, blobs, req, nil, refuseNotReady); !errors.Is(err, domain.ErrProjectNotReady) {
		t.Fatalf("apply = %v, want ErrProjectNotReady", err)
	}
	requireSubmissionAbsent(t, st, req)

	recorded, err := applyLaunchSubmission(t.Context(), st, blobs, req, nil, nil)
	if err != nil {
		t.Fatalf("apply once ready: %v", err)
	}
	replayed, err := applyLaunchSubmission(t.Context(), st, blobs, req, nil, refuseNotReady)
	if err != nil || replayed.ImplementationRunID != recorded.ImplementationRunID {
		t.Fatalf("replay = %+v, %v; want the recorded submission %+v", replayed, err, recorded)
	}
}

// TestControlSocketAppliesTheReadinessGateToSubmissions: the socket's
// /submissions route applies the gate the route inputs carry. It refuses the
// submission and records nothing while that gate refuses, and accepts the
// same submission when the inputs carry no gate (#3797).
func TestControlSocketAppliesTheReadinessGateToSubmissions(t *testing.T) {
	t.Parallel()
	req := declareApplyRequest(t, egressApplyRequest(t, nil))
	// submit posts req to a control socket serving a fresh store.
	submit := func(t *testing.T, gate engine.ProjectReadinessGate) (*store.Store, submitResult, error) {
		t.Helper()
		// The socket compares the client's path with its own resolved one, and
		// TempDir's may go through a symlink.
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
		socket.RegisterRoutes(daemoncompose.ControlRouteInputs{Store: st, Blobs: blobs, ProjectReadinessGate: gate})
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
		st, _, err := submit(t, refuseNotReady)
		if err == nil || !strings.Contains(err.Error(), notReadyDetail) {
			t.Fatalf("submission = %v, want the gate's refusal", err)
		}
		requireSubmissionAbsent(t, st, req)
	})
	t.Run("accepted", func(t *testing.T) {
		t.Parallel()
		st, result, err := submit(t, nil)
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
