package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"runtime/trace"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/daemoncompose"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/observe"
	"github.com/freeside-ai/freeside/daemon/internal/observe/observedb"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
	"github.com/freeside-ai/freeside/daemon/internal/usagecollect"
)

type conclusionResponse struct {
	Observation domain.RunObservation `json:"observation"`
	Conclusion  domain.RunConclusion  `json:"conclusion"`
}
type snapshotWire struct {
	Snapshot                      observedb.Snapshot   `json:"snapshot"`
	AuthenticatedConclusion       domain.RunConclusion `json:"authenticated_conclusion"`
	LastStage                     string               `json:"last_stage"`
	ProducingInvocationID         domain.InvocationID  `json:"producing_invocation_id"`
	PublicationInvocationID       domain.InvocationID  `json:"publication_invocation_id"`
	PublicationReadyAuthenticated bool                 `json:"publication_ready_authenticated"`
}

func wireSnapshot(s observedb.Snapshot) snapshotWire {
	return snapshotWire{
		Snapshot: s, AuthenticatedConclusion: s.AuthenticatedConclusion,
		LastStage: s.LastStage, ProducingInvocationID: s.ProducingInvocationID,
		PublicationInvocationID:       s.PublicationInvocationID,
		PublicationReadyAuthenticated: s.PublicationReadyAuthenticated,
	}
}

func (w snapshotWire) observation() observedb.Snapshot {
	s := w.Snapshot
	s.AuthenticatedConclusion = w.AuthenticatedConclusion
	s.LastStage = w.LastStage
	s.ProducingInvocationID = w.ProducingInvocationID
	s.PublicationInvocationID = w.PublicationInvocationID
	s.PublicationReadyAuthenticated = w.PublicationReadyAuthenticated
	return s
}

type lockedObservation struct {
	observe.Source
	access storeAccess
}

type (
	directObservationOpener    func(context.Context, string, ...domain.Digest) (*observedb.Store, error)
	directObservationOpenerKey struct{}
)

func (s *lockedObservation) Close() error { return errors.Join(s.Source.Close(), s.access.Close()) }

type remoteObservation struct {
	client          *controlClient
	approvedRecipes []domain.Digest
}

func (s *remoteObservation) Close() error { s.client.Close(); return nil }
func (s *remoteObservation) ObserveRun(ctx context.Context, runID domain.RunID) (domain.RunObservation, error) {
	var result domain.RunObservation
	err := s.client.get(ctx, "/observe/runs/"+url.PathEscape(string(runID)), nil, &result)
	return result, err
}

func (s *remoteObservation) ObserveConclusion(ctx context.Context, runID domain.RunID) (domain.RunObservation, domain.RunConclusion, error) {
	var result conclusionResponse
	err := s.client.get(ctx, "/observe/runs/"+url.PathEscape(string(runID))+"/conclusion", nil, &result)
	return result.Observation, result.Conclusion, err
}

func (s *remoteObservation) ObserveSnapshot(ctx context.Context, runID domain.RunID) (observedb.Snapshot, error) {
	var result snapshotWire
	query := url.Values{}
	for _, recipe := range s.approvedRecipes {
		query.Add("approved_recipe", string(recipe))
	}
	err := s.client.get(ctx, "/observe/runs/"+url.PathEscape(string(runID))+"/snapshot", query, &result)
	return result.observation(), err
}

func openObservation(ctx context.Context, dbPath string, approvedRecipes ...domain.Digest) (observe.Source, error) {
	access, err := openStoreOrControl(dbPath)
	if err != nil {
		return nil, err
	}
	if access.client != nil {
		return &remoteObservation{client: access.client, approvedRecipes: approvedRecipes}, nil
	}
	open, ok := ctx.Value(directObservationOpenerKey{}).(directObservationOpener)
	if !ok {
		open = observedb.Open
	}
	source, err := open(ctx, dbPath, approvedRecipes...)
	if err != nil {
		_ = access.Close()
		return nil, err
	}
	return &lockedObservation{Source: source, access: access}, nil
}

const executionReportVersion = "freeside-execution-v1"

type executionReport struct {
	Version     string        `json:"version"`
	Environment environment   `json:"environment"`
	Execution   executionMode `json:"execution"`
}

func decodeControlPayload[T any](body json.RawMessage) (T, error) {
	var value T
	err := strictjson.Decode(body, &value, strictjson.RejectInvalidUTF8, maxControlRequestBytes)
	return value, err
}

func decodeControlPayloadAllowingUnknownFields[T any](body json.RawMessage) (T, error) {
	var value T
	err := strictjson.DecodeAllowingUnknownFields(body, &value, strictjson.RejectInvalidUTF8, maxControlRequestBytes)
	return value, err
}

type pairingControlSocket struct {
	pairing       *pairingControl
	repositoryIDs []int64
	environment   environment
	execution     executionMode
	flight        *trace.FlightRecorder
}

func (s pairingControlSocket) Serve() error { return s.pairing.Serve() }
func (s pairingControlSocket) Close() error { return s.pairing.Close() }

func (s pairingControlSocket) Configure(
	apiURL string, mint func(context.Context, domain.DeviceScope) (string, domain.PairingCode, error),
) {
	s.pairing.configure(apiURL, mint)
}

func (s pairingControlSocket) RegisterStartRoutes(in daemoncompose.StartRouteInputs) {
	mux := http.NewServeMux()
	s.pairing.registerStartRoutes(mux, in.Attention)
	if s.environment == environmentProd {
		s.pairing.registerExecutionPauseRoute(mux, in.ExecutionPause)
		s.pairing.registerExecutionMonitorRoute(mux, in.ExecutionMonitor)
	}
	s.pairing.serving.Store(mux)
}

func (s pairingControlSocket) RegisterRoutes(in daemoncompose.ControlRouteInputs) {
	repositoryIDs := s.repositoryIDs
	if len(in.RepositoryIDs) != 0 {
		repositoryIDs = in.RepositoryIDs
	}
	s.pairing.registerControlRoutes(
		s.pairing.mux, in.Store, in.Blobs, in.LocalBackupFiles, in.ApprovedRecipes, repositoryIDs,
		in.IntegrityProbe, in.Usage, s.environment, effectiveExecution(s.execution, in.Execution), in.Attention, in.CommitWorkflowClosure, in.CommitTaskStop,
		in.UpdateDrain, in.CancelRootImplementations, in.Running,
		in.ProjectReadinessGate, in.SubmissionCheck)
	s.pairing.registerPerfRoutes(s.pairing.mux, in.Store, in.Shutdown, s.flight)
	s.pairing.registerCheckHostRoute(s.pairing.mux, hostCheckerFor(in.HostChecks))
	var pauseControl *daemoncompose.ExecutionPauseControl
	if s.environment == environmentProd {
		pauseControl = in.ExecutionPause
	}
	s.pairing.registerCordonRefreshRoute(s.pairing.mux, in.Store, pauseControl)
	if s.environment == environmentProd {
		s.pairing.registerAutomation(s.pairing.mux, in.Automation)
		s.pairing.registerExecutionPauseRoute(s.pairing.mux, in.ExecutionPause)
		s.pairing.registerExecutionMonitorRoute(s.pairing.mux, in.ExecutionMonitor)
		s.pairing.registerOnboardRoute(s.pairing.mux, in.Onboard)
	}
	s.pairing.serving.Store(s.pairing.mux)
}

func (s pairingControlSocket) Publish() error { return s.pairing.publish() }

func effectiveExecution(configured executionMode, state daemoncompose.ExecutionState) executionMode {
	if !state.Runs() {
		return executionDisabled
	}
	return configured
}

const startChecksRoute = "/start-checks"

func (p *pairingControl) registerStartRoutes(mux *http.ServeMux, attention *signet.Service) {
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		writeControlError(w, daemoncompose.ErrStartChecksRunning)
	})
	p.handle(mux, updateDrainRoute, func(ctx context.Context, body json.RawMessage) (any, error) {
		cfg, err := decodeControlPayload[drainCommandConfig](body)
		if err != nil {
			return nil, err
		}
		if cfg.Action != drainStatus {
			return nil, fmt.Errorf("drain: %w", daemoncompose.ErrStartChecksRunning)
		}
		return attention.RestartReadiness(ctx)
	})
	p.registerUpdateReadinessRoutes(mux, attention, nil, binaryUpdateStamps(), binaryHandoverCapabilities())
}

func (p *pairingControl) registerUpdateReadinessRoutes(
	mux *http.ServeMux, attention *signet.Service, runningWork *engine.RunningWork,
	running updateStamps, handover runningHandoverCapabilities,
) {
	p.handle(mux, updateDrainReadinessRoute, func(ctx context.Context, body json.RawMessage) (any, error) {
		if _, err := decodeControlPayload[updateReadinessRequest](body); err != nil {
			return nil, err
		}
		readiness, err := attention.RestartReadiness(ctx)
		return updateReadinessResponse{RestartReadinessResponse: readiness}, err
	})
	p.handle(mux, updateDrainStatusRoute, func(ctx context.Context, body json.RawMessage) (any, error) {
		if _, err := decodeControlPayload[updateReadinessRequest](body); err != nil {
			return nil, err
		}
		return drainStatusInDaemon(ctx, attention, domain.KeepCordonedNone, false)
	})
	p.handle(mux, updateDrainStatusV2Route, func(ctx context.Context, body json.RawMessage) (any, error) {
		target, err := decodeControlPayload[updateStamps](body)
		if err != nil {
			return nil, err
		}
		keep := domain.KeepCordonedNone
		if running.collectableBy(target) {
			keep = domain.KeepCordonedAllHosts
		}
		return drainStatusInDaemon(ctx, attention, keep, false)
	})
	p.handle(mux, updateDrainStatusV3Route, func(ctx context.Context, body json.RawMessage) (any, error) {
		target, err := decodeControlPayloadAllowingUnknownFields[updateHandoverRequest](body)
		if err != nil {
			return nil, err
		}
		keepReviews := handover.keepReviewsFor(target)
		if keepReviews {
			runningWork.SetKeepReviews(true)
		}
		status, err := drainStatusInDaemon(ctx, attention, handover.keepCordonedFor(target), keepReviews)
		if err != nil {
			return nil, err
		}
		if status.Drain == nil || !keepReviews {
			runningWork.SetKeepReviews(false)
		}
		return status, nil
	})
}

func (p *pairingControl) registerControlRoutes(
	mux *http.ServeMux, st *store.Store, blobs *signet.BlobStore, backupFiles *store.LocalBackupFiles,
	approved map[domain.Digest]bool, repositoryIDs []int64, integrityProbe daemoncompose.CredentialIntegrityProbe,
	usage *usagecollect.Coordinator, env environment,
	execution executionMode, attention *signet.Service,
	commitWorkflowClosure, commitTaskStop func(context.Context, domain.TaskID, func() error) error,
	updateDrain engine.UpdateDrain, cancelRootImplementations func(context.Context) error,
	running *engine.RunningWork, readinessGate engine.ProjectReadinessGate, submissionCheck signet.SubmissionCheck,
) {
	p.registerNotifyTest(mux, st, attention)
	p.handleGet(mux, "/execution", func(context.Context, *http.Request) (any, error) {
		return executionReport{Version: executionReportVersion, Environment: env, Execution: execution}, nil
	})
	daemon := daemonStoreContext{
		store: st, blobs: blobs, backupFiles: backupFiles, dbPath: p.dbPath, approvedRecipes: approved,
		repositoryIDs: repositoryIDs, credentialIntegrityProbe: integrityProbe,
		commitWorkflowClosure: commitWorkflowClosure, commitTaskStop: commitTaskStop, usageCollection: usage,
		running: running,
	}
	observation := observedb.Borrow(st)
	p.handleGet(mux, "/observe/runs/{run_id}", func(ctx context.Context, r *http.Request) (any, error) {
		return observation.ObserveRun(ctx, domain.RunID(r.PathValue("run_id")))
	})
	p.handleGet(mux, "/observe/runs/{run_id}/conclusion", func(ctx context.Context, r *http.Request) (any, error) {
		view, conclusion, err := observation.ObserveConclusion(ctx, domain.RunID(r.PathValue("run_id")))
		return conclusionResponse{Observation: view, Conclusion: conclusion}, err
	})
	p.handleGet(mux, "/observe/runs/{run_id}/snapshot", func(ctx context.Context, r *http.Request) (any, error) {
		var recipes []domain.Digest
		requested := map[domain.Digest]bool{}
		for _, recipe := range r.URL.Query()["approved_recipe"] {
			recipes = append(recipes, domain.Digest(recipe))
			requested[domain.Digest(recipe)] = true
		}
		if err := daemon.requireApproved(ctx, requested); err != nil {
			return nil, err
		}
		view, err := observedb.Borrow(st, recipes...).ObserveSnapshot(ctx, domain.RunID(r.PathValue("run_id")))
		return wireSnapshot(view), err
	})
	withStore := func(ctx context.Context) context.Context {
		return context.WithValue(ctx, daemonStoreContextKey{}, daemon)
	}
	command := func(route string, run func(context.Context, []string, io.Writer, io.Writer) error) {
		p.handle(mux, route, func(ctx context.Context, body json.RawMessage) (any, error) {
			args, err := decodeControlPayload[[]string](body)
			if err != nil {
				return nil, err
			}
			var out bytes.Buffer
			runErr := run(withStore(ctx), args, &out, io.Discard)
			if out.Len() > 8<<20 {
				return nil, errors.New("command output exceeds control limit")
			}
			result := commandOutput{Output: out.String()}
			if runErr != nil {
				result.Error = runErr.Error()
				result.Kind = controlErrorKind(runErr)
			}
			return result, nil
		})
	}
	p.handleGet(mux, "/comprehension/measures", func(ctx context.Context, _ *http.Request) (any, error) {
		var out bytes.Buffer
		runErr := runComprehensionMeasures(withStore(ctx), []string{"-db", p.dbPath}, &out, io.Discard)
		result := commandOutput{Output: out.String()}
		if runErr != nil {
			result.Error = runErr.Error()
			result.Kind = controlErrorKind(runErr)
		}
		return result, nil
	})
	command("/comprehension/defects", runComprehensionCommand)
	command("/cause-counts", runCauseCountsCommand)
	command("/ready-share", runReadyShareCommand)
	command("/shadow-review/configuration-approvals", runApproveShadowReviewCommand)
	command("/usage-pools/limit", runSetPoolLimitCommand)
	command("/tasks/lines", runTaskLineCommand)
	command(taskExecutionModeRoute, runTaskExecutionModeCommand)
	command(executionHostRoute, runExecutionHostCommand)
	command(executionHostCountRoute, runExecutionHostCountCommand)
	command(routingPolicyRoute, runRoutingCommand)
	command(settingsRoute, runSettingsCommand)
	command("/auth/host-tokens", runAuthHostTokensCommand)
	command("/auth/list", runAuthListCommand)
	command("/auth/usage/refresh", runAuthRefreshUsageCommand)
	command("/auth/usage/seed-exhausted", runAuthSeedExhaustedCommand)
	command("/auth/collector", runAuthSetCollectorCommand)
	command(authAdoptRoute, serveAuthAdopt(execution, p.adoptDeps))
	command("/doctor", runDoctorCommand)
	p.handle(mux, "/snapshot", func(ctx context.Context, body json.RawMessage) (any, error) {
		return runSnapshotControl(ctx, st, body)
	})
	p.handle(mux, "/tasks/abandon", func(ctx context.Context, body json.RawMessage) (any, error) {
		cfg, err := decodeControlPayload[abandonCommandConfig](body)
		if err != nil {
			return nil, err
		}
		result, err := runAbandonCommand(withStore(ctx), cfg)
		if err != nil {
			result.Error = err.Error()
		}
		return result, nil
	})
	p.handle(mux, "/tasks/stop", func(ctx context.Context, body json.RawMessage) (any, error) {
		cfg, err := decodeControlPayload[stopCommandConfig](body)
		if err != nil {
			return nil, err
		}
		return stopTaskInDaemon(ctx, daemon, cfg.TaskID)
	})
	p.handle(mux, messageRoute, func(ctx context.Context, body json.RawMessage) (any, error) {
		cfg, err := decodeControlPayload[messageCommandConfig](body)
		if err != nil {
			return nil, err
		}
		return sendMessageInDaemon(ctx, attention, cfg)
	})
	p.handle(mux, updateDrainRoute, func(ctx context.Context, body json.RawMessage) (any, error) {
		cfg, err := decodeControlPayload[drainCommandConfig](body)
		if err != nil {
			return nil, err
		}
		return updateDrainInDaemon(ctx, updateDrain, cancelRootImplementations, attention, running, cfg.Action)
	})
	p.registerUpdateReadinessRoutes(mux, attention, running, binaryUpdateStamps(), binaryHandoverCapabilities())
	p.handle(mux, "/tasks/reattempt", func(ctx context.Context, body json.RawMessage) (any, error) {
		cfg, err := decodeControlPayload[reattemptCommandConfig](body)
		if err != nil {
			return nil, err
		}
		return runReattemptCommand(withStore(ctx), cfg)
	})
	p.handle(mux, raiseItemRoute, func(ctx context.Context, body json.RawMessage) (any, error) {
		req, err := decodeControlPayload[raiseItemCommandConfig](body)
		if err != nil {
			return nil, err
		}
		return raiseItem(ctx, st, env, time.Now().UTC(), req)
	})
	p.handleGet(mux, "/tasks/{task_id}/latest-run", func(ctx context.Context, r *http.Request) (any, error) {
		return latestTaskRun(ctx, st, domain.TaskID(r.PathValue("task_id")))
	})
	p.handleGet(mux, "/tasks/{task_id}/record", func(ctx context.Context, r *http.Request) (any, error) {
		return readTaskRecordFrom(ctx, st, domain.TaskID(r.PathValue("task_id")))
	})
	p.handleGet(mux, "/tasks/{task_id}/conversations", func(ctx context.Context, r *http.Request) (any, error) {
		return readTaskConversationsFrom(ctx, st, domain.TaskID(r.PathValue("task_id")))
	})
	p.handleGet(mux, "/items/{item_id}", func(ctx context.Context, r *http.Request) (any, error) {
		return readAttentionItemFrom(ctx, st, domain.ItemID(r.PathValue("item_id")))
	})
	p.handleGet(mux, "/inspect", func(ctx context.Context, _ *http.Request) (any, error) {
		return readInspectIndexFrom(ctx, st)
	})
	p.handleGet(mux, "/system-health", func(ctx context.Context, _ *http.Request) (any, error) {
		return readSystemHealthFrom(ctx, st)
	})
	p.handleGet(mux, "/proposal-cards", func(ctx context.Context, _ *http.Request) (any, error) {
		return readProposalCardsFrom(ctx, st)
	})
	p.handleGet(mux, "/project-images", func(ctx context.Context, _ *http.Request) (any, error) {
		return readProjectImagesFrom(ctx, st)
	})
	p.handleGet(mux, "/project-modes", func(ctx context.Context, _ *http.Request) (any, error) {
		return readProjectModesFrom(ctx, st)
	})
	p.handleGet(mux, "/run-breakdown", func(ctx context.Context, r *http.Request) (any, error) {
		selection, err := parseRunBreakdownQuery(r.URL.Query())
		if err != nil {
			return nil, err
		}
		return readRunBreakdownFrom(ctx, st, selection)
	})
	p.handleGet(mux, "/availability", func(ctx context.Context, r *http.Request) (any, error) {
		selection, err := parseAvailabilityQuery(r.URL.Query())
		if err != nil {
			return nil, err
		}
		return readAvailabilityFrom(ctx, st, selection)
	})
	p.handle(mux, "/submissions", func(ctx context.Context, body json.RawMessage) (any, error) {
		req, err := decodeControlPayload[submitApplyRequest](body)
		if err != nil {
			return nil, err
		}
		return applySubmissionWithGate(withStore(ctx), st, blobs, req, readinessGate, submissionCheck)
	})
}
