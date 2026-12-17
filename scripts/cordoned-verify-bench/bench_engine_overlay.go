package engine

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/exec/stage"
	"github.com/freeside-ai/freeside/daemon/internal/importer"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/verify"
)

type BenchVerificationRequest struct {
	Store       *store.Store
	Blobs       *signet.BlobStore
	Cordon      exec.ConfigurationBoundBackend
	CheckPort   CordonedCheckPort
	RunsRoot    string
	WorkDir     string
	ScratchDir  string
	CheckoutDir string
	Repo        string
	BaseRef     string
	BaseSHA     string
	HeadSHA     string
	Changes     []importer.Change
	MaxPlaces   int
	Logger      *slog.Logger
}

type BenchMarker struct {
	Label      string  `json:"label"`
	OffsetSec  float64 `json:"offset_sec"`
	RecordedAt string  `json:"recorded_at"`
}

type BenchCheckTiming struct {
	RunID              string        `json:"run_id"`
	IsBase             bool          `json:"is_base"`
	Argv               []string      `json:"argv"`
	StartedAt          string        `json:"started_at"`
	EndedAt            string        `json:"ended_at"`
	StartOffset        float64       `json:"start_offset_sec"`
	EndOffset          float64       `json:"end_offset_sec"`
	DurationSec        float64       `json:"duration_sec"`
	ExitCode           int           `json:"exit_code"`
	EndedBy            string        `json:"ended_by"`
	Truncated          bool          `json:"truncated"`
	OutputBytes        int           `json:"output_bytes"`
	TimedOut           bool          `json:"timed_out"`
	Stalled            bool          `json:"stalled"`
	Lost               bool          `json:"lost"`
	CachedPkgs         int           `json:"cached_pkgs"`
	ExecutedPkgs       int           `json:"executed_pkgs"`
	FailedPkgs         int           `json:"failed_pkgs"`
	PackageResults     []string      `json:"package_results,omitempty"`
	FailedTests        []string      `json:"failed_tests,omitempty"`
	NoTestPkgs         int           `json:"no_test_pkgs"`
	SwiftExecutedTests int           `json:"swift_executed_tests"`
	SlotWaitEvents     int           `json:"slot_wait_events"`
	ErrorKind          string        `json:"error_kind,omitempty"`
	Markers            []BenchMarker `json:"markers,omitempty"`
}

type BenchBaseComparison struct {
	BaseSHA        string `json:"base_sha"`
	HeadSHA        string `json:"head_sha"`
	Outcome        string `json:"outcome"`
	ArtifactDigest string `json:"artifact_digest,omitempty"`
}

type BenchVerificationReport struct {
	InvocationID              string               `json:"invocation_id"`
	BaseSHA                   string               `json:"base_sha"`
	HeadSHA                   string               `json:"head_sha"`
	ExpectedRecipeDigest      string               `json:"expected_recipe_digest"`
	RecipeDigest              string               `json:"recipe_digest"`
	Outcome                   string               `json:"outcome"`
	TotalElapsedSec           float64              `json:"total_elapsed_sec"`
	MilestoneElapsedSec       float64              `json:"milestone_elapsed_sec"`
	PreMilestoneSec           float64              `json:"pre_milestone_sec"`
	PostMilestoneSec          float64              `json:"post_milestone_sec"`
	ReleaseSec                float64              `json:"release_sec"`
	MilestoneStartedAt        string               `json:"milestone_started_at"`
	MilestoneEndedAt          string               `json:"milestone_ended_at"`
	MilestoneKind             string               `json:"milestone_kind"`
	AdmittedPlaces            int                  `json:"admitted_places"`
	AdmittedHost              string               `json:"admitted_host"`
	AdmittedConfigDigest      string               `json:"admitted_config_digest"`
	AdmissionEnded            bool                 `json:"admission_ended"`
	EvidenceInvocationMatch   bool                 `json:"evidence_invocation_match"`
	ReportArtifactDigest      string               `json:"report_artifact_digest"`
	TranscriptArtifactDigest  string               `json:"transcript_artifact_digest"`
	TranscriptBytes           int                  `json:"transcript_bytes"`
	PeakConcurrentChecks      int                  `json:"peak_concurrent_checks"`
	OverlapSec                float64              `json:"overlap_sec"`
	RecoverCalls              int                  `json:"recover_calls"`
	RecoverHitCalls           int                  `json:"recover_hit_calls"`
	ReleaseCalls              int                  `json:"release_calls"`
	TimeoutCount              int                  `json:"timeout_count"`
	StallCount                int                  `json:"stall_count"`
	SlotWaitCount             int                  `json:"slot_wait_count"`
	ApplicableOrdinals        []int                `json:"applicable_ordinals"`
	SkippedOrdinals           []int                `json:"skipped_ordinals"`
	Steps                     []verify.Step        `json:"steps"`
	Checks                    []BenchCheckTiming   `json:"checks"`
	BaseComparison            *BenchBaseComparison `json:"base_comparison,omitempty"`
	VerificationCommandsCount int                  `json:"verification_commands_count"`
}

type benchCheckObserver struct {
	inner    CordonedCheckPort
	runsRoot string
	t0       time.Time

	mu              sync.Mutex
	inFlight        int
	peak            int
	overlapStart    time.Time
	overlapTotal    time.Duration
	checks          []BenchCheckTiming
	recoverCalls    int
	recoverHitCalls int
	releaseCalls    int
	releaseTotal    time.Duration
}

func classifyCheckError(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, context.DeadlineExceeded):
		return "deadline_exceeded"
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, stage.ErrCordonDetached):
		return "cordon_detached"
	case errors.Is(err, stage.ErrCordonEndUnproven):
		return "cordon_end_unproven"
	default:
		return "check_error"
	}
}

func (o *benchCheckObserver) Check(ctx context.Context, check CordonedCheck) (CordonedCheckEnd, error) {
	started := time.Now()
	o.mu.Lock()
	o.inFlight++
	if o.inFlight > o.peak {
		o.peak = o.inFlight
	}
	if o.inFlight == 2 {
		o.overlapStart = started
	}
	o.mu.Unlock()

	transcriptPath := filepath.Join(o.runsRoot, check.RunID, "ctl", "transcript")
	markerStop := make(chan struct{})
	markerDone := make(chan []BenchMarker, 1)
	go func() {
		markerDone <- watchTranscriptMarkers(transcriptPath, o.t0, markerStop)
	}()

	end, err := o.inner.Check(ctx, check)
	ended := time.Now()
	close(markerStop)
	markers := <-markerDone

	metrics := parseCheckOutputMetrics(end.Output)
	timedOut := metrics.timedOut || (end.EndedBy == stage.CordonEndedByCanceled && errors.Is(ctx.Err(), context.DeadlineExceeded))
	stalled := end.EndedBy == stage.CordonEndedByStalled
	lost := end.EndedBy == stage.CordonEndedByLost

	o.mu.Lock()
	if o.inFlight == 2 && !o.overlapStart.IsZero() {
		o.overlapTotal += ended.Sub(o.overlapStart)
		o.overlapStart = time.Time{}
	}
	o.inFlight--
	rec := BenchCheckTiming{
		RunID:              check.RunID,
		IsBase:             strings.HasSuffix(check.RunID, "-base"),
		Argv:               append([]string(nil), check.Argv...),
		StartedAt:          started.UTC().Format(time.RFC3339Nano),
		EndedAt:            ended.UTC().Format(time.RFC3339Nano),
		StartOffset:        started.Sub(o.t0).Seconds(),
		EndOffset:          ended.Sub(o.t0).Seconds(),
		DurationSec:        ended.Sub(started).Seconds(),
		ExitCode:           end.ExitCode,
		EndedBy:            string(end.EndedBy),
		Truncated:          end.Truncated,
		OutputBytes:        len(end.Output),
		TimedOut:           timedOut,
		Stalled:            stalled,
		Lost:               lost,
		CachedPkgs:         metrics.cachedPkgs,
		ExecutedPkgs:       metrics.executedPkgs,
		FailedPkgs:         metrics.failedPkgs,
		PackageResults:     packageResult.FindAllString(string(end.Output), -1),
		FailedTests:        failedTest.FindAllString(string(end.Output), 20),
		NoTestPkgs:         metrics.noTestPkgs,
		SwiftExecutedTests: metrics.swiftExecutedTests,
		SlotWaitEvents:     metrics.slotWaitEvents,
		ErrorKind:          classifyCheckError(err),
		Markers:            markers,
	}
	o.checks = append(o.checks, rec)
	o.mu.Unlock()
	return end, err
}

func (o *benchCheckObserver) RecoverCheck(ctx context.Context, runID string) (CordonedCheckEnd, error) {
	end, err := o.inner.RecoverCheck(ctx, runID)
	o.mu.Lock()
	o.recoverCalls++
	if err == nil {
		o.recoverHitCalls++
	}
	o.mu.Unlock()
	return end, err
}

func (o *benchCheckObserver) ReleaseFinished(ctx context.Context, runIDs []string) {
	start := time.Now()
	o.inner.ReleaseFinished(ctx, runIDs)
	elapsed := time.Since(start)
	o.mu.Lock()
	o.releaseCalls++
	o.releaseTotal += elapsed
	o.mu.Unlock()
}

type allowlistedMarkerRule struct {
	prefix string
	label  string
}

var allowlistedMarkers = []allowlistedMarkerRule{
	{prefix: "== scripts ", label: "scripts_step"},
	{prefix: "== daemon vet", label: "daemon_vet"},
	{prefix: "== daemon lint", label: "daemon_lint"},
	{prefix: "== daemon build", label: "daemon_build"},
	{prefix: "== daemon test", label: "daemon_test"},
	{prefix: "daemon test: waiting for a slot", label: "daemon_test_slot_wait"},
	{prefix: "daemon test: github.com/freeside-ai/freeside/daemon/internal/integration runs as", label: "daemon_test_partition_plan"},
	{prefix: "== github.com/freeside-ai/freeside/daemon/internal/integration partition 1/", label: "daemon_test_partition_1"},
	{prefix: "== convergence run", label: "convergence_run"},
	{prefix: "building freeside-signet-dev", label: "convergence_harness_build"},
	{prefix: "harness ready:", label: "convergence_harness_ready"},
	{prefix: "running: swift build --target FreesideCore", label: "convergence_swift_core_build"},
	{prefix: "running: swift build --build-tests", label: "convergence_swift_test_build"},
	{prefix: "running: swift test ", label: "convergence_swift_test"},
	{prefix: "PASS: ", label: "check_pass"},
}

func watchTranscriptMarkers(path string, t0 time.Time, stop <-chan struct{}) []BenchMarker {
	seen := map[string]bool{}
	var markers []BenchMarker
	var offset int64
	var partial string
	scan := func() {
		f, err := os.Open(path)
		if err != nil {
			return
		}
		defer func() { _ = f.Close() }()
		if _, err := f.Seek(offset, io.SeekStart); err != nil {
			return
		}
		data, err := io.ReadAll(f)
		if err != nil || len(data) == 0 {
			return
		}
		offset += int64(len(data))
		now := time.Now()
		text := partial + string(data)
		lines := strings.Split(text, "\n")
		partial = lines[len(lines)-1]
		for _, line := range lines[:len(lines)-1] {
			trimmed := strings.TrimSpace(line)
			for _, rule := range allowlistedMarkers {
				if strings.HasPrefix(trimmed, rule.prefix) && !seen[rule.label] {
					seen[rule.label] = true
					markers = append(markers, BenchMarker{
						Label:      rule.label,
						OffsetSec:  now.Sub(t0).Seconds(),
						RecordedAt: now.UTC().Format(time.RFC3339Nano),
					})
				}
			}
		}
	}
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-stop:
			scan()
			return markers
		case <-ticker.C:
			scan()
		}
	}
}

var packageResult = regexp.MustCompile(`(?m)^(?:ok|FAIL)[ \t]+github.com/freeside-ai/freeside/daemon/[a-zA-Z0-9_./-]+[ \t]+(?:[0-9.]+s|\(cached\))`)
var failedTest = regexp.MustCompile(`(?m)^--- FAIL: Test[A-Za-z0-9_]+`)

type checkOutputMetrics struct {
	cachedPkgs         int
	executedPkgs       int
	failedPkgs         int
	noTestPkgs         int
	swiftExecutedTests int
	slotWaitEvents     int
	timedOut           bool
}

func parseSwiftTestRunCount(line string) int {
	const marker = "Test run with "
	idx := strings.Index(line, marker)
	if idx < 0 {
		return 0
	}
	if !strings.Contains(line, " passed after ") && !strings.Contains(line, " failed after ") {
		return 0
	}
	fields := strings.Fields(line[idx+len(marker):])
	if len(fields) < 2 || !strings.HasPrefix(fields[1], "test") {
		return 0
	}
	n, err := strconv.Atoi(fields[0])
	if err != nil || n < 0 {
		return 0
	}
	return n
}

func parseCheckOutputMetrics(output []byte) checkOutputMetrics {
	var m checkOutputMetrics
	var xctestCases, swiftTestingCases, swiftTestingSummary int
	s := bufio.NewScanner(strings.NewReader(string(output)))
	s.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for s.Scan() {
		line := strings.TrimSpace(s.Text())
		switch {
		case strings.HasPrefix(line, "ok\t") || strings.HasPrefix(line, "ok "):
			if strings.Contains(line, "(cached)") {
				m.cachedPkgs++
			} else if strings.Contains(line, "s") {
				m.executedPkgs++
			}
		case strings.HasPrefix(line, "FAIL\t") || strings.HasPrefix(line, "FAIL "):
			m.failedPkgs++
		case strings.HasPrefix(line, "?\t") && strings.Contains(line, "[no test files]"):
			m.noTestPkgs++
		}
		if strings.HasPrefix(line, "Test Case '") && (strings.Contains(line, "' passed (") || strings.Contains(line, "' failed (")) {
			xctestCases++
		}
		if (strings.HasPrefix(line, "✔ Test ") || strings.HasPrefix(line, "✘ Test ") || strings.HasPrefix(line, "Test ")) &&
			!strings.Contains(line, "Test run with ") &&
			(strings.Contains(line, " passed after ") || strings.Contains(line, " failed after ")) {
			swiftTestingCases++
		}
		swiftTestingSummary += parseSwiftTestRunCount(line)
		if strings.Contains(line, "daemon test: waiting for a slot") {
			m.slotWaitEvents++
		}
		if strings.Contains(line, "ran past the command timeout") {
			m.timedOut = true
		}
	}
	m.swiftExecutedTests = xctestCases + max(swiftTestingCases, swiftTestingSummary)
	return m
}

type noopTransport struct{}

func (noopTransport) FetchBase(context.Context, string, string, string, string) (PublicationCheckout, error) {
	return nil, errors.New("unused")
}

func (noopTransport) RetainWorktree(context.Context, PublicationCheckout, string, string) error {
	return errors.New("unused")
}

func (noopTransport) PushHead(context.Context, PublicationCheckout, publish.GatedHead) (publish.PushResult, error) {
	return publish.PushResult{}, errors.New("unused")
}

func (noopTransport) FetchHead(context.Context, PublicationCheckout, string, string) (publish.HeadFetch, error) {
	return publish.HeadFetch{}, errors.New("unused")
}

func (noopTransport) ProspectiveMerge(context.Context, PublicationCheckout, string) (string, error) {
	return "", errors.New("unused")
}

type noopRoom struct{}

func (noopRoom) ReadRecipe(context.Context) ([]byte, error) { return nil, errors.New("unused") }
func (noopRoom) Run(context.Context, string, []string) (verify.StepResult, error) {
	return verify.StepResult{}, errors.New("unused")
}

type noopDriver struct{}

func (noopDriver) Start(context.Context, domain.InvocationID, exec.StartSpec) error {
	return errors.New("unused")
}

func (noopDriver) Inspect(context.Context, domain.InvocationID) (exec.Inspection, error) {
	return exec.Inspection{}, errors.New("unused")
}

func (noopDriver) Stream(context.Context, domain.InvocationID) (io.ReadCloser, error) {
	return nil, errors.New("unused")
}

func (noopDriver) Cancel(context.Context, domain.InvocationID) error { return nil }

func (noopDriver) Collect(context.Context, domain.InvocationID) (exec.StageResult, error) {
	return exec.StageResult{}, errors.New("unused")
}

func benchDigest(seed string) domain.Digest {
	sum := sha256.Sum256([]byte(seed))
	return domain.Digest("sha256:" + hex.EncodeToString(sum[:]))
}

func RunBenchVerification(ctx context.Context, req BenchVerificationRequest) (BenchVerificationReport, error) {
	now := time.Now().UTC()
	runID := domain.RunID("bench-run-1")
	projectID := domain.ProjectID("bench-project")
	stageID := domain.StageID("bench-stage-1")
	attemptID := domain.AttemptID("bench-attempt-1")
	writerInv := productionInvocationID(runID)
	repoID := int64(4817)

	recipeBytes, err := verify.ReadRecipeAtCommit(ctx, "git", req.CheckoutDir, req.BaseSHA)
	if err != nil {
		return BenchVerificationReport{}, fmt.Errorf("read base recipe: %w", err)
	}
	recipeDigest := verify.RecipeDigest(recipeBytes)

	profile, err := domain.NewAutomationTrustProfile(domain.AutomationTrustProfileInput{
		Repo:                       req.Repo,
		RepositoryID:               repoID,
		PRExecution:                domain.PRExecutionAuditedSameRepo,
		CandidateAutomationChanges: domain.AutomationChangesBlocked,
		PRGitHubTokenPermissions:   domain.TokenPermissionsReadOnly,
		CommitPlan:                 domain.CommitPlanSingleCommit,
		MessageRuleset:             domain.MessageRulesetGitHub1,
		WorkflowAuditDigest:        benchDigest("workflow-audit"),
		Review: domain.ReviewSettings{
			Mode:         domain.ReviewFreesideInvoked,
			ConfigDigest: benchDigest("review-config"),
		},
		ProtectedPaths: domain.ProtectedPathConfig{},
	})
	if err != nil {
		return BenchVerificationReport{}, fmt.Errorf("build trust profile: %w", err)
	}

	base := domain.BaseRevision{
		Repo: req.Repo, RepositoryID: repoID, BaseRef: req.BaseRef, BaseSHA: req.BaseSHA,
	}
	recipeBinding := &domain.RecipeBinding{
		Repository: req.Repo, RepositoryID: repoID, CommitSHA: req.BaseSHA, RecipeDigest: recipeDigest,
	}
	authID := domain.AuthIdentityID("bench-identity")
	admission, err := domain.NewExecutionAdmission(domain.ExecutionAdmissionInput{
		InvocationID:               writerInv,
		RunID:                      runID,
		StageID:                    stageID,
		AttemptID:                  attemptID,
		Backend:                    string(domain.BackendCordonedHostProcess),
		Capabilities:               domain.CordonedCapabilities(),
		BackendConfigurationDigest: req.Cordon.ConfigurationDigest(),
		OperatingMode:              domain.ModeUnattended,
		CredentialMode:             domain.CredentialSubscriptionContained,
		EgressProfile:              domain.EgressHostOpen,
		ImageRef:                   domain.ImageRef("freeside/bench@" + string(benchDigest("image"))),
		SpecDigest:                 benchDigest("spec"),
		PolicyDigest:               benchDigest("policy"),
		InputDigest:                benchDigest("input"),
		Base:                       base,
		Workspace:                  "/work",
		AuthIdentityID:             &authID,
		TrustProfileDigest:         &profile.ProfileDigest,
		WorkspaceHydration:         domain.WorkspaceHydrationNone,
		RecipeBinding:              recipeBinding,
		ExecutionHostID:            domain.DaemonHostID,
		AdmittedAt:                 now,
	})
	if err != nil {
		return BenchVerificationReport{}, fmt.Errorf("build execution admission: %w", err)
	}

	run := domain.Run{
		ID:           runID,
		ProjectID:    projectID,
		SpecDigest:   benchDigest("spec"),
		PolicyDigest: benchDigest("policy"),
		Stages: []domain.Stage{
			{ID: stageID, RunID: runID, Name: string(domain.StageNameImplementation)},
		},
	}

	if err := req.Store.Write(ctx, func(tx *store.WriteTx) error {
		if err := tx.PutRun(ctx, run); err != nil {
			return err
		}
		if err := tx.RecordTrustProfile(ctx, profile, now); err != nil {
			return err
		}
		if req.MaxPlaces > 0 {
			capVal := req.MaxPlaces
			if _, err := tx.SetExecutionHostCordonedCountOverride(ctx, domain.DaemonHostID, &capVal); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return BenchVerificationReport{}, fmt.Errorf("seed store: %w", err)
	}

	t0 := time.Now()
	obs := &benchCheckObserver{inner: req.CheckPort, runsRoot: req.RunsRoot, t0: t0}
	attention := signet.NewService(req.Store)
	publisher := publish.NewPublisher(nil, nil, "https://example.invalid", nil, nil, nil, nil)
	eng, err := New(req.Store, attention, noopDriver{},
		WithLogger(req.Logger),
		WithRunningWork(NewRunningWork()),
		WithAdmission(req.Cordon, nil, AdmissionEnvironment{
			OperatingMode:             domain.ModeUnattended,
			CredentialMode:            domain.CredentialSubscriptionContained,
			EgressProfile:             domain.EgressCleanVerification,
			PromptPackageDigest:       benchDigest("prompt-package"),
			ReviewConfigurationDigest: benchDigest("review-config"),
			VendorInstructions: VendorInstructionConfig{
				Vendor:   domain.AgentVendorClaude,
				Delivery: domain.VendorInstructionDeliveryAppendFile,
				HostPath: "/dev/null",
			},
			Base: base,
		}, func() time.Time { return time.Now().UTC() }),
		WithCordonedWriters(map[domain.ExecutionHostID]exec.ConfigurationBoundBackend{
			domain.DaemonHostID: req.Cordon,
		}),
		WithCordonedChecks(CordonedCheckPorts{domain.DaemonHostID: obs}),
		WithProjectAuthority(FixedProjectAuthority(ProjectAuthority{
			Repo: req.Repo, RepositoryID: repoID, BaseRef: req.BaseRef, RecipeBinding: recipeBinding,
		})),
		WithProductionPublication(ProductionPublicationConfig{
			WorkDir:          req.WorkDir,
			VerifyScratchDir: req.ScratchDir,
			Transport:        noopTransport{},
			Publisher:        publisher,
			Artifacts:        req.Blobs,
			ApprovedRecipes:  map[domain.Digest]bool{recipeDigest: true},
			NewRoom: func(domain.ProjectImage, runnerio.ContainerSize) (ProductionVerificationRoom, error) {
				return noopRoom{}, nil
			},
			ReviewRecovery:       func(context.Context) error { return nil },
			HoldOnly:             true,
			Now:                  func() time.Time { return time.Now().UTC() },
			VerificationProgress: NewVerificationProgress(),
		}),
	)
	if err != nil {
		return BenchVerificationReport{}, fmt.Errorf("construct engine: %w", err)
	}

	task := productionPublicationTask{
		Version:               productionPublicationTaskVersion,
		RunID:                 runID,
		ProjectID:             projectID,
		ProducingInvocationID: writerInv,
		VerificationID:        productionVerificationInvocationIDForProducer(runID, writerInv),
		PublicationID:         domain.ProductionPublicationInvocationID(runID),
		HeadSHA:               req.HeadSHA,
	}
	binding := productionBinding{
		run:           run,
		admission:     admission,
		export:        domain.ExecutionExport{RecordedAt: now},
		profile:       profile,
		recipeBinding: recipeBinding,
	}
	imported := importer.Result{
		CommitSHA: req.HeadSHA,
		Changes:   req.Changes,
	}

	totalStart := time.Now()
	obs.t0 = totalStart
	checkpoint, err := eng.productionPublication.verifyAndCheckpoint(ctx, task, binding, imported, req.CheckoutDir)
	totalEnd := time.Now()
	if err != nil {
		return BenchVerificationReport{}, fmt.Errorf("verifyAndCheckpoint: %w", err)
	}

	invID := task.verificationInvocationID()
	var (
		milestones    []domain.RunMilestone
		checkAdm      domain.CordonedCheckAdmission
		checkAdmFound bool
		commands      []domain.VerificationCommand
	)
	if err := req.Store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		if milestones, err = tx.ListRunMilestones(ctx, runID); err != nil {
			return err
		}
		if checkAdm, checkAdmFound, err = tx.CordonedCheckAdmission(ctx, invID); err != nil {
			return err
		}
		commands, err = tx.ListRunVerificationCommands(ctx, runID)
		return err
	}); err != nil {
		return BenchVerificationReport{}, fmt.Errorf("read results from store: %w", err)
	}
	if !checkAdmFound || checkAdm.InvocationID != invID || checkAdm.EndedAt == nil {
		return BenchVerificationReport{}, fmt.Errorf("invalid cordoned check admission for %s (found=%t ended=%t)",
			invID, checkAdmFound, checkAdm.EndedAt != nil)
	}
	for _, cmd := range commands {
		if cmd.InvocationID != invID {
			return BenchVerificationReport{}, fmt.Errorf("verification command ordinal %d bound to %s, want %s",
				cmd.Ordinal, cmd.InvocationID, invID)
		}
	}

	var startedAt, endedAt time.Time
	var endedKind domain.RunMilestoneKind
	var startedCount, endedCount int
	for _, m := range milestones {
		switch m.Kind {
		case domain.MilestoneVerificationStarted:
			if m.InvocationID == nil || *m.InvocationID != invID {
				return BenchVerificationReport{}, fmt.Errorf("unexpected verification start milestone invocation")
			}
			startedAt = m.RecordedAt
			startedCount++
		case domain.MilestoneVerificationPassed, domain.MilestoneVerificationFailed:
			if m.InvocationID == nil || *m.InvocationID != invID {
				return BenchVerificationReport{}, fmt.Errorf("unexpected verification end milestone invocation")
			}
			endedAt = m.RecordedAt
			endedKind = m.Kind
			endedCount++
		}
	}
	if startedCount != 1 || endedCount != 1 || startedAt.IsZero() || endedAt.IsZero() || endedAt.Before(startedAt) {
		return BenchVerificationReport{}, fmt.Errorf("invalid verification milestones for %s (starts=%d ends=%d)",
			invID, startedCount, endedCount)
	}

	var vReport verify.Report
	var reportFound, transcriptFound bool
	var reportDigest, transcriptDigest domain.Digest
	var transcriptBytes int
	evidenceInvMatch := len(checkpoint.Artifacts) > 0
	for _, art := range checkpoint.Artifacts {
		if art.Provenance.ProducerInvocationID != invID ||
			art.Provenance.SourceHeadSHA != req.HeadSHA ||
			art.Provenance.VerificationRecipeDigest == nil ||
			*art.Provenance.VerificationRecipeDigest != recipeDigest {
			evidenceInvMatch = false
		}
		switch art.Type {
		case verify.ArtifactTypeVerificationReport:
			body, err := loadArtifactBlob(req.Blobs, art.Digest)
			if err != nil {
				return BenchVerificationReport{}, fmt.Errorf("load verification report artifact: %w", err)
			}
			vReport, err = verify.ParseReport(body)
			if err != nil {
				return BenchVerificationReport{}, fmt.Errorf("parse verification report: %w", err)
			}
			reportDigest = art.Digest
			reportFound = true
		case verify.ArtifactTypeCommandTranscript:
			body, err := loadArtifactBlob(req.Blobs, art.Digest)
			if err != nil {
				return BenchVerificationReport{}, fmt.Errorf("load verification transcript artifact: %w", err)
			}
			transcriptDigest = art.Digest
			transcriptBytes = len(body)
			transcriptFound = true
		}
	}
	if !reportFound || !transcriptFound {
		return BenchVerificationReport{}, fmt.Errorf("missing verification evidence artifacts (report=%t transcript=%t)",
			reportFound, transcriptFound)
	}
	if vReport.BaseSHA != req.BaseSHA || vReport.HeadSHA != req.HeadSHA || vReport.RecipeDigest != recipeDigest {
		return BenchVerificationReport{}, fmt.Errorf(
			"verification binding mismatch: base=%s/%s head=%s/%s recipe=%s/%s",
			vReport.BaseSHA, req.BaseSHA, vReport.HeadSHA, req.HeadSHA, vReport.RecipeDigest, recipeDigest,
		)
	}

	var applicable, skipped []int
	for i, step := range vReport.Steps {
		if step.NotApplicable != nil {
			skipped = append(skipped, i)
		} else {
			applicable = append(applicable, i)
		}
	}

	var baseComp *BenchBaseComparison
	storedComp, found, err := eng.productionPublication.loadBenchBaseComparison(ctx, task.verificationCheckpointKey())
	if err != nil {
		return BenchVerificationReport{}, fmt.Errorf("load base comparison: %w", err)
	}
	if found {
		if storedComp.ArtifactDigest == "" {
			return BenchVerificationReport{}, errors.New("base comparison missing artifact digest")
		}
		if _, err := loadArtifactBlob(req.Blobs, domain.Digest(storedComp.ArtifactDigest)); err != nil {
			return BenchVerificationReport{}, fmt.Errorf("load base comparison artifact: %w", err)
		}
		baseComp = &storedComp
	}

	obs.mu.Lock()
	defer obs.mu.Unlock()
	var timeoutCount, stallCount, slotWaitCount int
	for _, chk := range obs.checks {
		if chk.TimedOut {
			timeoutCount++
		}
		if chk.Stalled {
			stallCount++
		}
		slotWaitCount += chk.SlotWaitEvents
	}
	postMilestone := totalEnd.Sub(endedAt).Seconds()
	if postMilestone < 0 {
		postMilestone = 0
	}
	return BenchVerificationReport{
		InvocationID:              string(invID),
		BaseSHA:                   vReport.BaseSHA,
		HeadSHA:                   vReport.HeadSHA,
		ExpectedRecipeDigest:      string(recipeDigest),
		RecipeDigest:              string(vReport.RecipeDigest),
		Outcome:                   string(vReport.Outcome),
		TotalElapsedSec:           totalEnd.Sub(totalStart).Seconds(),
		MilestoneElapsedSec:       endedAt.Sub(startedAt).Seconds(),
		PreMilestoneSec:           startedAt.Sub(totalStart).Seconds(),
		PostMilestoneSec:          postMilestone,
		ReleaseSec:                obs.releaseTotal.Seconds(),
		MilestoneStartedAt:        startedAt.UTC().Format(time.RFC3339Nano),
		MilestoneEndedAt:          endedAt.UTC().Format(time.RFC3339Nano),
		MilestoneKind:             string(endedKind),
		AdmittedPlaces:            checkAdm.Places,
		AdmittedHost:              string(checkAdm.ExecutionHostID),
		AdmittedConfigDigest:      string(checkAdm.BackendConfigurationDigest),
		AdmissionEnded:            checkAdm.EndedAt != nil,
		EvidenceInvocationMatch:   evidenceInvMatch,
		ReportArtifactDigest:      string(reportDigest),
		TranscriptArtifactDigest:  string(transcriptDigest),
		TranscriptBytes:           transcriptBytes,
		PeakConcurrentChecks:      obs.peak,
		OverlapSec:                obs.overlapTotal.Seconds(),
		RecoverCalls:              obs.recoverCalls,
		RecoverHitCalls:           obs.recoverHitCalls,
		ReleaseCalls:              obs.releaseCalls,
		TimeoutCount:              timeoutCount,
		StallCount:                stallCount,
		SlotWaitCount:             slotWaitCount,
		ApplicableOrdinals:        applicable,
		SkippedOrdinals:           skipped,
		Steps:                     vReport.Steps,
		Checks:                    obs.checks,
		BaseComparison:            baseComp,
		VerificationCommandsCount: len(commands),
	}, nil
}

func (w *productionPublicationWorkflow) loadBenchBaseComparison(
	ctx context.Context, checkpointKey string,
) (BenchBaseComparison, bool, error) {
	var raw []byte
	var found bool
	if err := w.store.Read(ctx, func(tx *store.ReadTx) error {
		entry, err := tx.GetInbox(ctx, baseComparisonKey(checkpointKey))
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		raw, found = entry.Payload, true
		return nil
	}); err != nil || !found {
		return BenchBaseComparison{}, false, err
	}
	var comp productionBaseComparison
	if err := json.Unmarshal(raw, &comp); err != nil {
		return BenchBaseComparison{}, false, err
	}
	return BenchBaseComparison{
		BaseSHA:        comp.BaseSHA,
		HeadSHA:        comp.HeadSHA,
		Outcome:        string(comp.Outcome),
		ArtifactDigest: string(comp.Artifact.Digest),
	}, true, nil
}
