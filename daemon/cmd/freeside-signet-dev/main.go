package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/exec/fake"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

func main() {
	flags := flag.NewFlagSet("freeside-signet-dev", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	dbPath := flags.String("db", "", "SQLite database path (required; created if absent)")
	listenAddr := flags.String("listen", "127.0.0.1:0", "contract listener address (loopback only)")
	controlAddr := flags.String("control", "127.0.0.1:0", "control listener address (loopback only)")
	ntfyURL := flags.String("ntfy-url", "", "ntfy server URL for delivery submission (optional; deliveries fail closed without it)")
	topicKeyFile := flags.String("topic-key-file", "", "path to the persisted ntfy topic key (optional; must be disjoint from -db and its .blobs/.checkpoints siblings). When set, device topics survive restarts; when unset, the key is per-process and reusing -db fails closed")
	if err := flags.Parse(os.Args[1:]); err != nil {
		os.Exit(2)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	h, err := run(ctx, config{DBPath: *dbPath, ListenAddr: *listenAddr, ControlAddr: *controlAddr, NtfyURL: *ntfyURL, TopicKeyFile: *topicKeyFile})
	if err != nil {
		fmt.Fprintln(os.Stderr, "freeside-signet-dev:", err)
		os.Exit(1)
	}
	if err := json.NewEncoder(os.Stdout).Encode(h.readiness()); err != nil {
		fmt.Fprintln(os.Stderr, "freeside-signet-dev:", err)
		os.Exit(1)
	}

	<-ctx.Done()
	if err := h.Close(); err != nil {
		fmt.Fprintln(os.Stderr, "freeside-signet-dev:", err)
		os.Exit(1)
	}
}

type config struct {
	DBPath       string
	ListenAddr   string
	ControlAddr  string
	NtfyURL      string
	TopicKeyFile string
}

type readiness struct {
	APIURL     string `json:"api_url"`
	ControlURL string `json:"control_url"`
}

type harness struct {
	store         *store.Store
	apiListener   net.Listener
	controlListen net.Listener
	apiServer     *http.Server
	controlServer *http.Server
	serveErrs     chan error
}

func run(ctx context.Context, cfg config) (_ *harness, err error) {
	if cfg.DBPath == "" {
		return nil, errors.New("-db is required")
	}

	var cleanup []func()
	success := false
	defer func() {
		if !success {
			for i := len(cleanup) - 1; i >= 0; i-- {
				cleanup[i]()
			}
		}
	}()

	apiListener, err := listenLoopback(cfg.ListenAddr)
	if err != nil {
		return nil, fmt.Errorf("contract listener: %w", err)
	}
	cleanup = append(cleanup, func() { _ = apiListener.Close() })

	controlListener, err := listenLoopback(cfg.ControlAddr)
	if err != nil {
		return nil, fmt.Errorf("control listener: %w", err)
	}
	cleanup = append(cleanup, func() { _ = controlListener.Close() })

	checkpointDir := cfg.DBPath + ".checkpoints"
	if err := os.MkdirAll(checkpointDir, 0o700); err != nil {
		return nil, fmt.Errorf("create checkpoint dir: %w", err)
	}
	if err := assertPrivateDir(checkpointDir); err != nil {
		return nil, err
	}

	_, statErr := os.Stat(cfg.DBPath)
	storePreexisting := statErr == nil
	if statErr != nil && !errors.Is(statErr, fs.ErrNotExist) {
		return nil, fmt.Errorf("stat store path: %w", statErr)
	}

	var topicKey []byte
	if cfg.NtfyURL != "" {
		topicKey, err = resolveTopicKey(cfg.TopicKeyFile, cfg.DBPath, storePreexisting)
		if err != nil {
			return nil, err
		}
	}

	st, err := store.Open(ctx, cfg.DBPath, store.Options{
		AdmissionFloors: map[domain.OperatingMode]domain.CapabilitySnapshot{
			domain.ModeAttendedDev: domain.NewCapabilitySnapshot(domain.CapPostExitExport),
		},
	})
	if err != nil {
		return nil, err
	}
	cleanup = append(cleanup, func() { _ = st.Close() })
	if err := seedConvergenceEnrollments(ctx, st); err != nil {
		return nil, err
	}

	pairingKey := make([]byte, 32)
	if _, err := rand.Read(pairingKey); err != nil {
		return nil, fmt.Errorf("generate pairing key: %w", err)
	}
	blobs, err := signet.NewBlobStore(cfg.DBPath + ".blobs")
	if err != nil {
		return nil, fmt.Errorf("open blob store: %w", err)
	}
	options := []signet.Option{
		signet.WithTaskSubmitter(engine.NewTaskSubmitter(blobs, convergenceManualInitiator, nil)),
		signet.WithServedProjects([]domain.ProjectID{convergenceSubmissionProject}),
		signet.WithPairingKey(pairingKey),
		signet.WithBlobStore(blobs),
		signet.WithHostFacts(signet.HostFacts{
			DisplayName: "freeside-signet-dev", ConnectionMode: domain.ConnectionLoopback,
		}),
	}
	if cfg.NtfyURL != "" {
		options = append(options, signet.WithNtfy(signet.NtfyConfig{
			BaseURL:  cfg.NtfyURL,
			TopicKey: topicKey,
		}))
	}
	service := signet.NewService(st, options...)

	h := &harness{
		store:         st,
		apiListener:   apiListener,
		controlListen: controlListener,
		apiServer: &http.Server{
			Handler:           signet.NewHTTPHandler(service, signet.NewRequestAuthorizer(st)),
			ReadHeaderTimeout: 5 * time.Second,
		},
		controlServer: &http.Server{
			Handler:           newControlHandler(service, st, checkpointDir),
			ReadHeaderTimeout: 5 * time.Second,
		},
		serveErrs: make(chan error, 2),
	}
	h.apiServer.RegisterOnShutdown(service.Shutdown)
	go func() { h.serveErrs <- h.apiServer.Serve(apiListener) }()
	go func() { h.serveErrs <- h.controlServer.Serve(controlListener) }()
	success = true
	return h, nil
}

func (h *harness) readiness() readiness {
	return readiness{
		APIURL:     "http://" + h.apiListener.Addr().String(),
		ControlURL: "http://" + h.controlListen.Addr().String(),
	}
}

func (h *harness) Close() error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var errs []error
	errs = append(errs, h.apiServer.Shutdown(ctx), h.controlServer.Shutdown(ctx))
	for range 2 {
		if err := <-h.serveErrs; !errors.Is(err, http.ErrServerClosed) {
			errs = append(errs, err)
		}
	}
	errs = append(errs, h.store.Close())
	return errors.Join(errs...)
}

func listenLoopback(addr string) (net.Listener, error) {
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, err
	}
	tcpAddr, ok := listener.Addr().(*net.TCPAddr)
	if !ok || !tcpAddr.IP.IsLoopback() {
		_ = listener.Close()
		return nil, fmt.Errorf("refusing non-loopback address %q", listener.Addr())
	}
	return listener, nil
}

const maxControlBodyBytes = 1 << 20

func assertPrivateDir(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("checkpoint dir %s: %w", path, err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("checkpoint dir %s is not a plain directory", path)
	}
	if info.Mode().Perm() != 0o700 {
		return fmt.Errorf("checkpoint dir %s is mode %04o, want owner-only 0700", path, info.Mode().Perm())
	}
	return nil
}

func newControlHandler(service *signet.Service, st *store.Store, checkpointDir string) http.Handler {
	c := controlHandler{service: service, store: st, checkpointDir: checkpointDir}
	mux := http.NewServeMux()
	mux.Handle("POST /control/pairing-codes", http.HandlerFunc(c.mintPairingCode))
	mux.Handle("POST /control/checkpoint", http.HandlerFunc(c.checkpoint))
	mux.Handle("POST /control/restore", http.HandlerFunc(c.restore))
	mux.Handle("POST /control/epoch", http.HandlerFunc(c.rotateEpoch))
	mux.Handle("POST /control/items", http.HandlerFunc(c.putItem))
	mux.Handle("POST /control/runs", http.HandlerFunc(c.putRun))
	mux.Handle("POST /control/deliveries", http.HandlerFunc(c.submitDelivery))
	return mux
}

type controlHandler struct {
	service       *signet.Service
	store         *store.Store
	checkpointDir string
}

var checkpointName = regexp.MustCompile(`^[0-9a-f]{32}\.db$`)

func (c controlHandler) resolveCheckpoint(supplied string) (string, error) {
	name := filepath.Base(supplied)
	if !checkpointName.MatchString(name) {
		return "", fmt.Errorf("not an issued checkpoint: %q", supplied)
	}
	path := filepath.Join(c.checkpointDir, name)
	info, err := os.Lstat(path)
	if err != nil {
		return "", fmt.Errorf("checkpoint %s: %w", name, err)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("checkpoint %s is not a regular file", name)
	}
	return path, nil
}

func (c controlHandler) checkpoint(w http.ResponseWriter, r *http.Request) {
	var name [16]byte
	if _, err := rand.Read(name[:]); err != nil {
		controlError(w, err)
		return
	}
	path := filepath.Join(c.checkpointDir, fmt.Sprintf("%x.db", name))
	if err := c.store.Checkpoint(r.Context(), path); err != nil {
		controlError(w, err)
		return
	}
	controlJSON(w, http.StatusCreated, map[string]string{"checkpoint": path})
}

type restoreRequest struct {
	Checkpoint string `json:"checkpoint"`
}

func (c controlHandler) restore(w http.ResponseWriter, r *http.Request) {
	var req restoreRequest
	if !decodeControlRequest(w, r, &req) {
		return
	}
	if req.Checkpoint == "" {
		controlJSON(w, http.StatusBadRequest, map[string]string{"message": "checkpoint path is required"})
		return
	}
	path, err := c.resolveCheckpoint(req.Checkpoint)
	if err != nil {
		controlJSON(w, http.StatusBadRequest, map[string]string{"message": err.Error()})
		return
	}
	state, err := c.store.Restore(r.Context(), path)
	if err != nil {
		controlError(w, err)
		return
	}
	controlJSON(w, http.StatusOK, map[string]any{
		"sync_epoch": state.SyncEpoch,
		"revision":   state.Revision,
	})
}

func (c controlHandler) mintPairingCode(w http.ResponseWriter, r *http.Request) {
	plaintext, _, err := c.service.MintPairingCode(r.Context(), domain.DeviceScopeOperator)
	if err != nil {
		controlError(w, err)
		return
	}
	controlJSON(w, http.StatusCreated, map[string]string{"pairing_code": plaintext})
}

func (c controlHandler) rotateEpoch(w http.ResponseWriter, r *http.Request) {
	state, err := c.store.NewEpoch(r.Context())
	if err != nil {
		controlError(w, err)
		return
	}
	controlJSON(w, http.StatusOK, map[string]any{
		"sync_epoch": state.SyncEpoch,
		"revision":   state.Revision,
	})
}

type putItemRequest struct {
	ID                string   `json:"id"`
	ItemVersion       int      `json:"item_version"`
	Reason            string   `json:"reason"`
	Type              string   `json:"type"`
	RequestedDecision []string `json:"requested_decision"`
	TextClaim         string   `json:"text_claim"`
}

func (c controlHandler) putItem(w http.ResponseWriter, r *http.Request) {
	var req putItemRequest
	if !decodeControlRequest(w, r, &req) {
		return
	}
	if req.Reason == "" {
		req.Reason = "seeded by the convergence harness"
	}
	itemType := domain.AttentionReadyForFinalReview
	if req.Type != "" {
		itemType = domain.AttentionType(req.Type)
	}
	requested := []domain.Action{domain.ActionOpenPR, domain.ActionStop, domain.ActionDismiss}
	if req.RequestedDecision != nil {
		requested = make([]domain.Action, len(req.RequestedDecision))
		for i, a := range req.RequestedDecision {
			requested[i] = domain.Action(a)
		}
	}
	runID := domain.RunID("run-" + req.ID)
	itemID := domain.ItemID(req.ID)
	var claims []domain.AgentClaim
	if req.TextClaim != "" {
		text := domain.ClaimText{MediaType: domain.MediaTypeTextMarkdown, Content: req.TextClaim}
		claims = []domain.AgentClaim{{
			Label:    "summary",
			Artifact: domain.ArtifactID("art-sum-" + req.ID),
			Digest:   text.ComputeDigest(),
			Text:     &text,
			Provenance: domain.Provenance{
				ProducerClass:        domain.ProducerAgent,
				ProducerInvocationID: domain.InvocationID("inv-" + req.ID),
				HeadBinding:          domain.HeadBound,
				SourceHeadSHA:        "cafebabe",
				SensitivityClass:     domain.SensitivityNormal,
			},
			Metadata: domain.EvidenceMetadata{
				MediaType: domain.EvidenceMediaTextMarkdown, SizeBytes: int64(len(text.Content)),
				CreatedAt: time.Now().UTC(), Source: domain.EvidenceSourceClaim,
				Availability: domain.EvidenceAvailable,
			},
		}}
	}
	var agentQuestion *domain.AgentQuestionFacts
	if itemType == domain.AttentionAgentQuestion {
		invocationID := domain.SpecificationInvocationID(runID, 1)
		itemID = domain.ItemID("question-" + string(invocationID))
		agentQuestion = &domain.AgentQuestionFacts{
			Stage: domain.StageNameSpecification, InvocationID: invocationID,
			Decisions: []domain.Decision{{
				Question:    "Which compatibility target applies?",
				WhyBlocking: "The specification cannot fix the API surface without it.",
				Options: []domain.DecisionOption{
					{Label: "Current and previous", Tradeoffs: "Wider support, more adapters."},
					{Label: "Current only", Tradeoffs: "Less code, drops older clients."},
				},
				Recommendation: "Current and previous",
			}},
		}
		digest, err := agentQuestion.ComputeDigest()
		if err != nil {
			controlError(w, err)
			return
		}
		body, err := json.Marshal(agentQuestion.Decisions)
		if err != nil {
			controlError(w, err)
			return
		}
		questionClaim := domain.AgentClaim{
			Label: domain.AgentQuestionClaimLabel, Artifact: domain.ArtifactID("decisions-" + req.ID),
			Digest: digest,
			Provenance: domain.Provenance{
				ProducerClass: domain.ProducerAgent, ProducerInvocationID: agentQuestion.InvocationID,
				HeadBinding: domain.HeadIndependent, SensitivityClass: domain.SensitivityNormal,
			},
			Metadata: domain.EvidenceMetadata{
				MediaType: domain.EvidenceMediaApplicationJSON, SizeBytes: int64(len(body)),
				CreatedAt: time.Now().UTC(), Source: domain.EvidenceSourceClaim,
				Availability: domain.EvidenceAvailable,
			},
		}
		if err := c.seedAgentQuestionAuthority(
			r.Context(), runID, itemID, questionClaim,
		); err != nil {
			controlError(w, err)
			return
		}
		claims = append(claims, questionClaim)
	}
	var reviewRecoveryBinding *domain.ReviewRecoveryBinding
	if itemType == domain.AttentionReviewContradiction {
		reviewRecoveryBinding = &domain.ReviewRecoveryBinding{
			RunID: runID, InvocationID: domain.InvocationID("review-" + req.ID), Round: 1,
			BaseSHA: "beefcafe", HeadSHA: "cafebabe",
			FailureDigest: domain.Digest("sha256:failure-" + req.ID),
		}
	}
	var reviewConfigurationRecovery *domain.ReviewConfigurationRecoveryBinding
	if itemType == domain.AttentionReviewConfiguration {
		reviewConfigurationRecovery = &domain.ReviewConfigurationRecoveryBinding{
			RunID: runID, InvocationID: domain.InvocationID("review-" + req.ID), Round: 2,
			BaseSHA: "beefcafe", HeadSHA: "cafebabe",
			FailureDigest: domain.Digest("sha256:failure-" + req.ID),
			Repo:          "freeside-ai/demo", RepositoryID: 123456789,
			SupersededProfileDigest: domain.Digest("sha256:profile-" + req.ID),
		}
	}
	var findingAdjudication *domain.FindingAdjudicationBinding
	if itemType == domain.AttentionFindingAdjudication {
		binding, err := c.seedFindingAdjudicationAuthority(r.Context(), runID, req.ID)
		if err != nil {
			controlError(w, err)
			return
		}
		findingAdjudication = &binding
	}
	createdInstant := time.Now().UTC()
	createdAt := &createdInstant
	if existing, err := c.service.GetAttentionItem(r.Context(), itemID); err == nil {
		createdAt = existing.Item.CreatedAt
	} else if !errors.Is(err, store.ErrNotFound) {
		controlJSON(w, http.StatusInternalServerError, map[string]string{"message": err.Error()})
		return
	}
	expires := createdInstant.Add(24 * time.Hour)
	var posture *domain.HealthPosture
	if itemType == domain.AttentionSystemHealth {
		blocking := domain.HealthPostureBlocking
		posture = &blocking
	}
	var codexReenrollmentRecoveryBinding *domain.CodexReenrollmentRecoveryBinding
	if itemType == domain.AttentionSystemHealth &&
		slices.Contains(requested, domain.ActionResolveReenrollment) {
		codexReenrollmentRecoveryBinding = &domain.CodexReenrollmentRecoveryBinding{
			AuthIdentityID: "codex-convergence", LeaseFence: 1,
			AuthStoreDigest:      domain.Digest("sha256:codex-reenrollment-" + req.ID),
			AccessTokenExpiresAt: expires.UTC(),
		}
	}
	var hostLossBinding *domain.HostLossBinding
	if itemType == domain.AttentionSystemHealth &&
		slices.Contains(requested, domain.ActionDeclareHostLost) {
		hostLossBinding = &domain.HostLossBinding{
			HostID:   "host-convergence",
			Launches: []domain.HostLossLaunch{{InvocationID: "invocation-convergence"}},
		}
	}
	var prReference *domain.PRReference
	if itemType == domain.AttentionReadyForFinalReview {
		prReference = &domain.PRReference{Repo: "freeside-ai/demo", Number: 123}
	}
	item, err := domain.NewAttentionItem(domain.AttentionItemInput{
		ID:                               itemID,
		ProjectID:                        "proj-convergence",
		Subject:                          domain.Subject{Type: domain.SubjectRun, ID: domain.SubjectID(runID), RunID: &runID},
		Type:                             itemType,
		Priority:                         domain.PriorityNormal,
		Reason:                           req.Reason,
		RequestedDecision:                requested,
		AgentClaims:                      claims,
		PRHeadSHA:                        "cafebabe",
		PRReference:                      prReference,
		ReviewRecoveryBinding:            reviewRecoveryBinding,
		CodexReenrollmentRecoveryBinding: codexReenrollmentRecoveryBinding,
		ReviewConfigurationRecovery:      reviewConfigurationRecovery,
		HostLossBinding:                  hostLossBinding,
		FindingAdjudication:              findingAdjudication,
		AgentQuestion:                    agentQuestion,
		ItemVersion:                      req.ItemVersion,
		InterruptionClass:                domain.InterruptionPlannedGate,
		CreatedAt:                        createdAt,
		ExpiresWhen:                      &expires,
		Posture:                          posture,
		Status:                           domain.StatusOpen,
	}, nil)
	if err != nil {
		controlJSON(w, http.StatusBadRequest, map[string]string{"message": err.Error()})
		return
	}
	err = signet.ValidateItemIntake(item)
	if err == nil {
		err = c.store.Write(r.Context(), func(tx *store.WriteTx) error {
			if _, err := tx.GetRun(r.Context(), runID); errors.Is(err, store.ErrNotFound) {
				if err := tx.PutRun(r.Context(), domain.Run{
					ID: runID, ProjectID: item.ProjectID,
					SpecDigest: "sha256:convergence", PolicyDigest: "sha256:convergence", Stages: []domain.Stage{},
				}); err != nil {
					return err
				}
			} else if err != nil {
				return err
			}
			return tx.PutAttentionItem(r.Context(), item)
		})
	}
	if err != nil {
		if errors.Is(err, signet.ErrActionNotAllowedForType) || errors.Is(err, domain.ErrNoActions) ||
			errors.Is(err, signet.ErrProposalAdmissionRequired) {
			controlJSON(w, http.StatusBadRequest, map[string]string{"message": err.Error()})
			return
		}
		controlError(w, err)
		return
	}
	state, err := c.store.ServerState(r.Context())
	if err != nil {
		controlError(w, err)
		return
	}
	controlJSON(w, http.StatusOK, map[string]any{"revision": state.Revision})
}

func convergenceDigest(value string) domain.Digest {
	return domain.Digest(contentaddr.Sum([]byte(value)))
}

func (c controlHandler) seedAgentQuestionAuthority(
	ctx context.Context,
	runID domain.RunID,
	itemID domain.ItemID,
	claim domain.AgentClaim,
) error {
	const iteration = 1
	invocationID := domain.SpecificationInvocationID(runID, iteration)
	stageID := domain.SpecificationStageID(runID)
	attemptID := domain.AttemptID("attempt-" + string(invocationID))
	specDigest := convergenceDigest("spec-" + string(runID))
	policyDigest := convergenceDigest("policy-" + string(runID))
	run := domain.Run{
		ID: runID, ProjectID: "proj-convergence", SpecDigest: specDigest, PolicyDigest: policyDigest,
		Stages: []domain.Stage{{
			ID: stageID, RunID: runID, Name: "specification",
			Attempts: []domain.Attempt{{
				ID: attemptID, StageID: stageID, Number: iteration, InvocationID: invocationID,
			}},
		}},
	}
	invocation, err := domain.NewAgentInvocation(
		invocationID, []domain.ArtifactID{domain.ArtifactID("input-" + string(invocationID))}, nil, 0,
	)
	if err != nil {
		return err
	}
	inputDigest, err := invocation.ComputeInputDigest()
	if err != nil {
		return err
	}
	admission, err := domain.NewExecutionAdmission(domain.ExecutionAdmissionInput{
		InvocationID: invocationID, RunID: runID, StageID: stageID, AttemptID: attemptID,
		Backend:       "fresh_vm_read_only_volume_handoff",
		Capabilities:  domain.NewCapabilitySnapshot(domain.CapPostExitExport),
		OperatingMode: domain.ModeAttendedDev, CredentialMode: domain.CredentialLocalTrusted,
		EgressProfile: domain.EgressCleanVerification,
		ImageRef: new(domain.ImageRef(
			"ghcr.io/freeside-ai/convergence@sha256:" + strings.Repeat("a", 64)),
		),
		SpecDigest: specDigest, PolicyDigest: policyDigest, InputDigest: inputDigest,
		Base: domain.BaseRevision{
			Repo: "freeside-ai/convergence", RepositoryID: 1,
			BaseRef: "refs/heads/main", BaseSHA: "cafebabe",
		},
		Workspace: "workspace-" + string(runID), AdmittedAt: claim.Metadata.CreatedAt,
	})
	if err != nil {
		return err
	}
	artifactMetadata := claim.Metadata
	artifactMetadata.Source = domain.EvidenceSourceRun
	artifact, err := domain.NewArtifact(domain.ArtifactInput{
		ID: claim.Artifact, Type: domain.ArtifactKindEvidence,
		Digest: claim.Digest, Provenance: claim.Provenance, Metadata: artifactMetadata,
	}, nil)
	if err != nil {
		return err
	}
	decisionArtifactID := claim.Artifact
	terminal, err := json.Marshal(struct {
		InvocationID        domain.InvocationID `json:"invocation_id"`
		Iteration           int                 `json:"iteration"`
		Status              string              `json:"status"`
		ResearchArtifactIDs []domain.ArtifactID `json:"research_artifact_ids"`
		SpecArtifactID      *domain.ArtifactID  `json:"spec_artifact_id,omitempty"`
		ApprovalItemID      *domain.ItemID      `json:"approval_item_id,omitempty"`
		SummaryDigest       *domain.Digest      `json:"summary_digest,omitempty"`
		DecisionArtifactID  *domain.ArtifactID  `json:"decision_artifact_id,omitempty"`
		QuestionItemID      *domain.ItemID      `json:"question_item_id,omitempty"`
	}{
		InvocationID: invocationID, Iteration: iteration, Status: "completed",
		ResearchArtifactIDs: []domain.ArtifactID{}, DecisionArtifactID: &decisionArtifactID,
		QuestionItemID: &itemID,
	})
	if err != nil {
		return err
	}
	return c.store.Write(ctx, func(tx *store.WriteTx) error {
		if err := tx.PutRun(ctx, run); err != nil {
			return err
		}
		if err := tx.PutAgentInvocation(ctx, invocation); err != nil {
			return err
		}
		if err := tx.PutArtifact(ctx, artifact); err != nil {
			return err
		}
		if err := tx.RecordExecutionAdmission(ctx, admission); err != nil {
			return err
		}
		_, _, err := tx.RecordInbox(
			ctx, string(invocationID), "specification_stage_terminal", terminal,
		)
		return err
	})
}

func (c controlHandler) seedFindingAdjudicationAuthority(
	ctx context.Context, runID domain.RunID, suffix string,
) (domain.FindingAdjudicationBinding, error) {
	createdAt := time.Date(2026, 8, 21, 12, 0, 0, 0, time.UTC)
	findingID := domain.FindingID("finding-" + suffix)
	specDigest := convergenceDigest("spec-" + suffix)
	policyDigest := convergenceDigest("policy-" + suffix)
	instructionDigest := convergenceDigest("instructions-" + suffix)
	finding := domain.Finding{
		ID: findingID, RunID: runID, Source: "codex_local",
		Location: &domain.FindingLocation{Path: "daemon/example.go", StartLine: 1, EndLine: 1},
		Message:  "the finding contradicts the approved work unit",
		RawText:  "the finding contradicts the approved work unit", CreatedAt: createdAt,
	}
	reviewID := domain.InvocationID("review-" + suffix)
	record, err := domain.NewReviewRecord(domain.ReviewRecord{
		InvocationID: reviewID, RunID: runID, Round: 1,
		Admission:           fake.SeededReviewAdmission(runID, reviewID),
		ConfigurationDigest: convergenceDigest("configuration-" + suffix),
		InstructionDigest:   instructionDigest,
		BaseSHA:             "beefcafe", HeadSHA: "cafebabe", CompletedAt: createdAt,
		CompletionEvidence: convergenceDigest("completion-" + suffix),
		Outcome:            domain.ReviewFindings, FindingIDs: []domain.FindingID{findingID},
	})
	if err != nil {
		return domain.FindingAdjudicationBinding{}, err
	}
	entry, err := domain.NewModelAdjudicationEntry(
		findingID, domain.GoalContradictory, nil, domain.RouteDecline,
		domain.ConfidenceHigh, "the finding contradicts the approved work unit",
		nil, []string{"AGENTS.md"}, []string{"the work contract is current"}, nil, nil,
	)
	if err != nil {
		return domain.FindingAdjudicationBinding{}, err
	}
	artifact, err := domain.NewFindingAdjudication(
		runID, 1, specDigest, instructionDigest, policyDigest,
		[]domain.FindingAdjudicationEntry{entry}, "", createdAt,
	)
	if err != nil {
		return domain.FindingAdjudicationBinding{}, err
	}
	if err := c.store.Write(ctx, func(tx *store.WriteTx) error {
		if err := tx.PutRun(ctx, domain.Run{
			ID: runID, ProjectID: "proj-convergence", SpecDigest: specDigest, PolicyDigest: policyDigest,
		}); err != nil {
			return err
		}
		if err := tx.PutReviewRecord(ctx, record, []domain.Finding{finding}); err != nil {
			return err
		}
		return tx.PutFindingAdjudication(ctx, artifact)
	}); err != nil {
		return domain.FindingAdjudicationBinding{}, err
	}
	return domain.FindingAdjudicationBinding{
		RunID: runID, Round: 1, AdjudicationDigest: artifact.Digest,
		Proposals: []domain.FindingAdjudicationProposal{{
			FindingID:        findingID,
			FindingMessage:   domain.NormalizeFindingMessage(finding.Message),
			FindingLocation:  finding.Location,
			Producer:         entry.Producer,
			GoalRelationship: entry.GoalRelationship, Compatibility: entry.Compatibility,
			Route: entry.Route, Rationale: entry.Rationale, Evidence: slices.Clone(entry.Evidence),
			CitedRules: entry.CitedRules, Assumptions: entry.Assumptions,
			OpenQuestions: entry.OpenQuestions, Confidence: entry.Confidence,
			OfferedAlternatives: slices.Clone(entry.OfferedAlternatives),
		}},
	}, nil
}

type putRunRequest struct {
	ID string `json:"id"`
}

func (c controlHandler) putRun(w http.ResponseWriter, r *http.Request) {
	var req putRunRequest
	if !decodeControlRequest(w, r, &req) {
		return
	}
	if req.ID == "" {
		controlJSON(w, http.StatusBadRequest, map[string]string{"message": "run id is required"})
		return
	}
	runID := domain.RunID(req.ID)
	stageID, invocationID := engine.ProductionLaneIDs(runID)
	policyDigest := domain.Digest("sha256:policy-" + req.ID)
	run := domain.Run{
		ID: runID, ProjectID: "proj-convergence",
		SpecDigest: "sha256:spec-" + domain.Digest(req.ID), PolicyDigest: policyDigest,
		Stages: []domain.Stage{{
			ID: stageID, RunID: runID, Name: "implementation",
			Attempts: []domain.Attempt{{
				ID: domain.AttemptID("attempt-" + req.ID), StageID: stageID,
				Number: 1, InvocationID: invocationID,
			}},
		}},
	}
	now := time.Date(2026, 8, 12, 12, 0, 0, 0, time.UTC)
	fireAt := now.Add(time.Hour)
	itemID := domain.ItemID("item-" + req.ID)
	itemVersion := 1
	schedule, err := domain.NewSchedule(domain.ScheduleInput{
		ID: domain.ScheduleID("schedule-" + req.ID), ProjectID: run.ProjectID,
		Kind: domain.ScheduleReviewWaitThreshold,
		Subject: domain.ScheduleSubject{
			Type:   domain.ScheduleSubjectAttentionItem,
			ItemID: &itemID, ItemVersion: &itemVersion,
		},
		RunID: &runID, PolicyDigest: &policyDigest,
		CreatedAt: now, FireAt: &fireAt,
	})
	if err != nil {
		controlJSON(w, http.StatusBadRequest, map[string]string{"message": err.Error()})
		return
	}
	payload, err := engine.ProductionInvocationRequestPayload(runID, engine.ProductionPublication{
		Title: "Convergence fixture change", Body: "A run seeded for the convergence suite.",
		CommitAuthor: engine.ProductionCommitAuthor{AppSlug: "convergence", BotUserID: 1},
	})
	if err != nil {
		controlError(w, err)
		return
	}
	if err := c.store.Write(r.Context(), func(tx *store.WriteTx) error {
		if err := tx.PutRun(r.Context(), run); err != nil {
			return err
		}
		if _, _, err := tx.EnqueueOutbox(r.Context(), string(invocationID),
			string(domain.ProductionInvocationRequestedKind), payload); err != nil {
			return err
		}
		return tx.PutSchedule(r.Context(), schedule)
	}); err != nil {
		controlError(w, err)
		return
	}
	if err := c.store.Write(r.Context(), func(tx *store.WriteTx) error {
		if err := tx.AppendRunMilestone(r.Context(), domain.RunMilestone{
			RunID: runID, Kind: domain.MilestoneRunSubmitted,
			InvocationID: &invocationID, RecordedAt: now,
		}); err != nil {
			return err
		}
		if err := tx.RecordInvocationObservation(r.Context(), domain.InvocationObservation{
			InvocationID: invocationID, RunID: runID,
			Status: domain.ObservedStatusRunning, Live: true, ObservedAt: now,
		}); err != nil {
			return err
		}
		return tx.RecordRunHold(r.Context(), domain.RunHoldObservation{
			RunID: runID, InvocationID: &invocationID,
			Reason:          domain.HoldVerificationFindings,
			FirstObservedAt: now, LastObservedAt: now,
		})
	}); err != nil {
		controlError(w, err)
		return
	}
	state, err := c.store.ServerState(r.Context())
	if err != nil {
		controlError(w, err)
		return
	}
	controlJSON(w, http.StatusOK, map[string]any{"revision": state.Revision})
}

type submitDeliveryRequest struct {
	ItemID   string `json:"item_id"`
	DeviceID string `json:"device_id"`
}

func (c controlHandler) submitDelivery(w http.ResponseWriter, r *http.Request) {
	var req submitDeliveryRequest
	if !decodeControlRequest(w, r, &req) {
		return
	}
	row, err := c.service.SubmitDelivery(r.Context(), domain.ItemID(req.ItemID), domain.DeviceID(req.DeviceID))
	switch {
	case err == nil:
	case errors.Is(err, signet.ErrNotifierUnavailable):
		controlJSON(w, http.StatusServiceUnavailable, map[string]string{"message": err.Error()})
		return
	case errors.Is(err, signet.ErrDeviceNotActive),
		errors.Is(err, signet.ErrItemNotOpenForDelivery),
		errors.Is(err, store.ErrNotFound):
		controlJSON(w, http.StatusBadRequest, map[string]string{"message": err.Error()})
		return
	case errors.Is(err, signet.ErrChannelRejected):
		controlJSON(w, http.StatusBadGateway, map[string]any{"message": err.Error(), "delivery": row})
		return
	default:
		controlError(w, err)
		return
	}
	controlJSON(w, http.StatusOK, map[string]any{"delivery": row})
}

func decodeControlRequest(w http.ResponseWriter, r *http.Request, dst any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maxControlBodyBytes)
	err := strictjson.DecodeReader(
		r.Body, dst, strictjson.TolerateInvalidUTF8, strictjson.Limit(maxControlBodyBytes),
	)
	if errors.Is(err, strictjson.ErrTrailingData) {
		err = errors.New("request body must contain exactly one JSON value")
	}
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			controlJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"message": "request body is too large"})
		} else {
			controlJSON(w, http.StatusBadRequest, map[string]string{"message": err.Error()})
		}
		return false
	}
	return true
}

func controlError(w http.ResponseWriter, err error) {
	controlJSON(w, http.StatusInternalServerError, map[string]string{"message": err.Error()})
}

func controlJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
