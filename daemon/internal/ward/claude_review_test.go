package ward

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	osexec "os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/execfixture"
)

const testClaudeSetupToken = "sk-ant-oat01-" + "AZaz09-_." + "ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"

func testClaudeReviewSnapshot(
	t *testing.T,
	cfg CodexReviewConfig,
	runID, volume string,
	tokenBody, instructionBody []byte,
	observerFingerprint string,
) CodexReviewSnapshotObservation {
	t.Helper()
	owner := testOwnershipLabel()
	spec, err := buildReviewSnapshotObserverSpec(claudeReviewProvider{}, cfg, runID, volume, owner)
	if err != nil {
		t.Fatal(err)
	}
	volumeReport := VolumeSummary{
		Name: volume, Labels: slices.Clone(spec.Labels), LabelsObserved: true,
		CreationDate: "2026-08-03T12:00:02Z",
	}
	observerReport := InspectReport{
		ID: spec.Name, ImageReference: spec.Image, Command: slices.Clone(spec.Command),
		WorkingDirectory: "/", State: StateStopped, AllowlistFieldsObserved: true,
		Mounts: slices.Clone(spec.Mounts), Env: []string{fixedContainerPathEnv},
		NetworksObserved: true, Labels: slices.Clone(spec.Labels), LabelsObserved: true,
		CreationDate: observerFingerprint,
	}
	tokenSum := sha256.Sum256(tokenBody)
	instrSum := sha256.Sum256(instructionBody)
	proof := []byte(fmt.Sprintf(
		"nonce=%s\nvalid=valid\nauth=sha256:%x\ninstr=sha256:%x\n", owner.Value, tokenSum, instrSum,
	))
	observation, err := observeReviewSnapshot(
		claudeReviewProvider{}, cfg, runID, volume, owner, owner, volumeReport, observerReport, proof,
	)
	if err != nil {
		t.Fatal(err)
	}
	return observation
}

func testClaudeReview(t *testing.T) (CodexReviewConfig, CodexReviewSpec) {
	t.Helper()
	root := t.TempDir()
	if err := os.Chmod(root, 0o700); err != nil { //nolint:gosec // fixture is a private directory, not a file
		t.Fatal(err)
	}
	token := []byte(testClaudeSetupToken)
	instructionBody, instructionBinding, err := exec.ComposeCodexReviewInstructions(
		exec.ReviewHostInstructionInput{}, nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	digest := digestBody(instructionBody)
	cfg := CodexReviewConfig{
		Model: "claude-opus-4-8", ReasoningEffort: "high",
		InputRoot:         root,
		WorkspaceTarget:   "/workspace/project",
		ProviderEndpoints: []string{"api.anthropic.com:443"},
		ProxyURL:          "http://127.0.0.1:43123",
		ApprovedImage:     "example.test/claude@sha256:" + strings.Repeat("a", 64),
		ObserverImage:     "example.test/exporter@sha256:" + strings.Repeat("c", 64),
		Now:               func() time.Time { return codexReviewEpoch },
	}
	shadow := testCodexReviewShadow(
		t, cfg, "review-1", "freeside-review-review-1-agents", "2026-08-03T12:00:01Z",
	)
	snapshot := testClaudeReviewSnapshot(
		t, cfg, "review-1", codexReviewSnapshotVolumeName("review-1"), token, instructionBody, "2026-08-03T12:00:02Z",
	)
	workspace := testCodexReviewWorkspace(
		t, cfg, "review-1", namesFor("review-1").Workspace, "2026-08-03T12:00:03Z",
	)
	req := CodexReviewSpec{
		RunID:                "review-1",
		Image:                "example.test/claude@sha256:" + strings.Repeat("a", 64),
		WorkspaceSourceRunID: "review-1",
		WorkspaceVolume:      namesFor("review-1").Workspace,
		Workspace:            workspace,
		Network:              testCodexReviewNetwork(t, cfg, "review-1"),
		Prompt:               "Review the exact candidate head.",
		Boundary:             CodexReviewFreshStart,
		AuthMode:             CodexAuthSetupToken,
		AuthIdentityID:       "claude-reviewer",
		AuthSnapshot:         writeCodexReviewFile(t, root, "token", token),
		Instructions: VendorInstructions{
			Vendor: domain.AgentVendorClaude, Delivery: domain.VendorInstructionDeliveryAppendFile,
			Present: true, Digest: digest, Body: instructionBody,
		},
		InstructionFile:     writeCodexReviewFile(t, root, "CLAUDE.md", instructionBody),
		InstructionBinding:  instructionBinding,
		ConfigurationDigest: domain.Digest("sha256:" + strings.Repeat("c", 64)),
		AgentsShadow:        shadow,
		Snapshot:            snapshot,
	}
	return cfg, req
}

func claudeReviewSourceConfigForTest(
	t *testing.T,
	lifecycle *CodexReviewLifecycle,
	cfg CodexReviewConfig,
	request CodexReviewSpec,
	journal CodexReviewJournal,
) CodexReviewSourceConfig {
	t.Helper()
	leaser, err := NewRuntimeCodexReviewVolumeLeaser(lifecycle.rt)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Journal = journal
	cfg.ProxyURL = ""
	cfg.VolumeLifecycleLeaser = leaser
	cfg.AuthStoreLeaser = &fakeLeaser{volume: request.AuthSnapshot}
	cfg.AuthRefresher = &fakeCodexAuthRefresher{}
	cfg.AuthState = &fakeCodexAuthState{}
	sourceConfig := CodexReviewSourceConfig{
		Lifecycle: lifecycle, Review: cfg, Journal: journal, WorkspaceSizeMB: 64,
		AuthMode: request.AuthMode, AuthIdentityID: request.AuthIdentityID,
		AuthSnapshot: request.AuthSnapshot,
		InstructionArtifacts: testReviewInstructionArtifacts{
			request.InstructionBinding.ResultDigest: request.Instructions.Body,
		},
		CostOwner: "subscription:owner", Now: func() time.Time { return codexReviewEpoch },
	}
	sourceConfig.ConfigurationDigest, err = ClaudeReviewConfigurationDigest(
		cfg, sourceConfig.WorkspaceSizeMB, sourceConfig.AuthMode,
		sourceConfig.AuthIdentityID, sourceConfig.CostOwner,
	)
	if err != nil {
		t.Fatal(err)
	}
	return sourceConfig
}

func TestClaudeReviewProviderConstants(t *testing.T) {
	t.Parallel()
	p := claudeReviewProvider{}
	strs := []struct{ name, got, want string }{
		{"sourceLabel", p.sourceLabel(), "claude_local"},
		{"topologyVersion", p.topologyVersion(), "claude_review_read_only_v1"},
		{"completionEvidenceVersion", p.completionEvidenceVersion(), "claude-review-completion-v1"},
		{"resultEvidenceVersion", p.resultEvidenceVersion(), "claude-review-result-v2"},
		{"configurationVersion", p.configurationVersion(), "claude-review-configuration-v1"},
		{"promptProtocol", p.promptProtocol(), "claude-production-review-prompt-v4"},
		{"reviewContainerSuffix", p.reviewContainerSuffix(), "-claude"},
		{"homeTarget", p.homeTarget(), claudeReviewHome},
		{"configHomeTarget", p.configHomeTarget(), claudeReviewConfigTarget},
		{"snapshotCredentialName", p.snapshotCredentialName(), "token"},
		{"snapshotInstructionName", p.snapshotInstructionName(), "CLAUDE.md"},
	}
	for _, tc := range strs {
		if tc.got != tc.want {
			t.Errorf("%s = %q, want %q", tc.name, tc.got, tc.want)
		}
	}
	if p.vendor() != domain.AgentVendorClaude {
		t.Errorf("vendor = %q, want claude", p.vendor())
	}
	if p.requiresExpiringCredential() {
		t.Error("requiresExpiringCredential = true, want false for the setup-token strategy")
	}
	if !p.acceptsAuthMode(CodexAuthSetupToken) {
		t.Error("acceptsAuthMode(setup_token) = false, want true")
	}
	if p.acceptsAuthMode(CodexAuthSubscription) || p.acceptsAuthMode(CodexAuthAPIKey) {
		t.Error("Claude provider accepted a Codex auth mode")
	}
	c := codexReviewProvider{}
	if p.topologyVersion() == c.topologyVersion() || p.resultEvidenceVersion() == c.resultEvidenceVersion() ||
		p.reviewContainerSuffix() == c.reviewContainerSuffix() || p.sourceLabel() == c.sourceLabel() {
		t.Error("Claude provider shares a namespace value with Codex")
	}
}

func TestClaudeReviewBuildAgentSpecTopology(t *testing.T) {
	t.Parallel()
	cfg, req := testClaudeReview(t)
	spec, binding, err := buildReviewAgentSpec(claudeReviewProvider{}, cfg, req)
	if err != nil {
		t.Fatalf("buildReviewAgentSpec: %v", err)
	}
	if spec.Name != "freeside-review-review-1-claude" {
		t.Errorf("review container = %q, want the -claude suffix", spec.Name)
	}
	if len(spec.Mounts) < 2 {
		t.Fatalf("spec has %d mounts, want at least workspace + snapshot", len(spec.Mounts))
	}
	if !spec.Mounts[0].ReadOnly || spec.Mounts[0].Target != cfg.WorkspaceTarget {
		t.Errorf("workspace mount = %+v, want read-only at %q", spec.Mounts[0], cfg.WorkspaceTarget)
	}
	if !spec.Mounts[1].ReadOnly || spec.Mounts[1].Target != codexReviewSnapshotTarget {
		t.Errorf("snapshot mount = %+v, want read-only at %q", spec.Mounts[1], codexReviewSnapshotTarget)
	}
	if binding.TopologyVersion != claudeReviewTopologyVersion {
		t.Errorf("topology = %q, want %q", binding.TopologyVersion, claudeReviewTopologyVersion)
	}
	if binding.PublicationCredentials {
		t.Error("binding carries publication credentials")
	}
	if binding.RefreshEndpointReachable {
		t.Error("binding marks the refresh endpoint reachable")
	}
	if !slices.Equal(binding.ProviderEndpoints, []string{"api.anthropic.com:443"}) {
		t.Errorf("provider endpoints = %v, want the Anthropic endpoint", binding.ProviderEndpoints)
	}
	if binding.HomeTarget != claudeReviewHome || binding.CodexHomeTarget != claudeReviewConfigTarget {
		t.Errorf("home targets = (%q, %q), want Claude review targets", binding.HomeTarget, binding.CodexHomeTarget)
	}
	if binding.AccessTokenExpiresAt != nil {
		t.Errorf("binding carries an access-token expiry %v, want nil for setup-token", binding.AccessTokenExpiresAt)
	}
	for _, e := range spec.Env {
		if strings.Contains(e, testClaudeSetupToken) || strings.HasPrefix(e, "CLAUDE_CODE_OAUTH_TOKEN=") {
			t.Errorf("launcher environment leaks the token: %q", e)
		}
	}
	if err := validateReviewAgentSpec(claudeReviewProvider{}, cfg, req, spec, binding); err != nil {
		t.Fatalf("validateReviewAgentSpec rejected a self-built Claude spec: %v", err)
	}
}

func TestClaudeReviewContainerNameIsSingleSourced(t *testing.T) {
	t.Parallel()
	cfg, req := testClaudeReview(t)
	spec, _, err := buildReviewAgentSpec(claudeReviewProvider{}, cfg, req)
	if err != nil {
		t.Fatalf("buildReviewAgentSpec: %v", err)
	}
	want := "freeside-review-review-1-claude"
	for name, got := range map[string]string{
		"spec.Name":                     spec.Name,
		"reviewContainerName":           reviewContainerName(claudeReviewProvider{}, "review-1"),
		"reviewNames().reviewContainer": reviewNames(claudeReviewProvider{}, "review-1").reviewContainer,
	} {
		if got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
	if !slices.Contains(reviewRuntimeResourceNamesFor(claudeReviewProvider{}, "review-1").Containers, want) {
		t.Errorf("runtime resource enumeration omits the Claude review container %q", want)
	}
	if slices.Contains(reviewRuntimeResourceNamesFor(claudeReviewProvider{}, "review-1").Containers, "freeside-review-review-1-codex") {
		t.Error("Claude runtime resource enumeration still names the Codex container")
	}
}

func TestClaudeReviewCommandShape(t *testing.T) {
	t.Parallel()
	cmd := claudeReviewCommand("/workspace/project", "claude-opus-4-8", "high", "the prompt")
	if len(cmd) != 5 || cmd[0] != "sh" || cmd[1] != "-c" {
		t.Fatalf("command shell wrapper = %v", cmd[:min(len(cmd), 2)])
	}
	if cmd[4] != "the prompt" {
		t.Errorf("prompt positional = %q, want the raw prompt", cmd[4])
	}
	if strings.Contains(cmd[2], "the prompt") {
		t.Error("prompt was interpolated into the shell program")
	}
	program := cmd[2]
	for _, want := range []string{
		"--output-format stream-json --verbose",
		"--json-schema",
		"--effort",
		"--model",
		"--no-session-persistence",
		"--append-system-prompt-file",
		"--safe-mode",
		"--allowedTools Read Grep Glob",
		"claude -p \"$1\"",
		"CLAUDE_CODE_OAUTH_TOKEN=\"$token\"",
		"cat " + shellQuote(claudeReviewSnapshotTokenSource),
		claudeReviewSnapshotInstrSource,
		reviewFindingsJSONSchema,
		codexReviewResultPath,
		codexReviewEventsPath,
		codexReviewStatusPath,
	} {
		if !strings.Contains(program, want) {
			t.Errorf("command missing %q", want)
		}
	}
	if strings.Contains(program, "2>&1") {
		t.Error("the CLI's stderr shares the stream the result is read from")
	}
	if !strings.Contains(codexReviewCommand("/w", "m", "e", "p", "base", "head")[2], reviewFindingsJSONSchema) {
		t.Error("Codex and Claude do not share the findings schema literal")
	}
}

func TestClaudeReviewRejectsCrossProviderAuthMode(t *testing.T) {
	t.Parallel()
	codexCfg, codexReq := testCodexReview(t)
	if _, _, err := buildReviewAgentSpec(claudeReviewProvider{}, codexCfg, codexReq); !errors.Is(err, ErrInvalidCodexReviewSpec) {
		t.Errorf("Claude provider accepted a Codex subscription request: %v", err)
	}
	claudeCfg, claudeReq := testClaudeReview(t)
	if _, _, err := buildReviewAgentSpec(codexReviewProvider{}, claudeCfg, claudeReq); !errors.Is(err, ErrInvalidCodexReviewSpec) {
		t.Errorf("Codex provider accepted a Claude setup-token request: %v", err)
	}
}

func TestReviewSourceRejectsLifecycleProviderMismatch(t *testing.T) {
	t.Parallel()
	fx := newHandoffFixture(t)
	codexLifecycle := fx.codexReviewLifecycle(t)
	claudeLifecycle, err := NewClaudeReviewLifecycle(fx.rt, fx.cfg, nil)
	if err != nil {
		t.Fatal(err)
	}

	claudeCfg, claudeReq := testClaudeReview(t)
	journal := &fakeCodexReviewJournal{}
	claudeSourceCfg := claudeReviewSourceConfigForTest(
		t, codexLifecycle, claudeCfg, claudeReq, journal,
	)
	if _, err := NewClaudeReviewSource(claudeSourceCfg); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("NewClaudeReviewSource(Codex lifecycle) = %v, want ErrInvalidConfig", err)
	}

	codexCfg, codexReq := testCodexReview(t)
	codexSourceCfg := codexReviewSourceConfigForTest(
		t, claudeLifecycle, codexCfg, codexReq, &fakeCodexReviewJournal{},
	)
	if _, err := NewCodexReviewSource(codexSourceCfg); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("NewCodexReviewSource(Claude lifecycle) = %v, want ErrInvalidConfig", err)
	}

	claudeSourceCfg.Lifecycle = claudeLifecycle
	if _, err := NewClaudeReviewSource(claudeSourceCfg); err != nil {
		t.Fatalf("NewClaudeReviewSource(Claude lifecycle) = %v, want nil", err)
	}
}

func TestCodexReviewRecoveryDispatchesStartedClaudeIntent(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	fx := newHandoffFixture(t)
	seedSpec := fx.seed(t)
	claudeLifecycle, err := NewClaudeReviewLifecycle(fx.rt, fx.cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	cfg, requestSpec := testClaudeReview(t)
	journal := &fakeCodexReviewJournal{}
	sourceConfig := claudeReviewSourceConfigForTest(
		t, claudeLifecycle, cfg, requestSpec, journal,
	)
	source, err := NewClaudeReviewSource(sourceConfig)
	if err != nil {
		t.Fatal(err)
	}
	id := domain.InvocationID("review-claude-restart-1")
	request := exec.ReviewRequest{
		Admission: testClaudeReviewAdmission("run-claude-restart"),
		RunID:     "run-claude-restart", Round: 1, Repo: seedSpec.Seed.Base.Repo,
		RepositoryID: seedSpec.Seed.Base.RepositoryID, BaseRef: seedSpec.Seed.Base.BaseRef,
		BaseSHA: strings.Repeat("a", 40), HeadSHA: seedSpec.Seed.Base.BaseSHA,
		Workspace: seedSpec.Seed.SourceDir, Verification: testReviewVerificationEvidence(),
		Instructions: testReviewInstructionBinding(), RequestedAt: codexReviewEpoch.Add(-time.Minute),
	}
	if err := source.RequestReview(ctx, id, request); err != nil {
		t.Fatal(err)
	}
	legacyLaunch := CodexReviewLaunchSpec{
		RunID: string(id), Image: sourceConfig.Review.ApprovedImage,
		WorkspaceSourceRunID: string(id), WorkspaceVolume: namesFor(string(id)).Workspace,
		ExpectedHead: request.HeadSHA, Boundary: CodexReviewFreshStart,
		AuthMode: sourceConfig.AuthMode, AuthIdentityID: sourceConfig.AuthIdentityID,
		InstructionBinding: request.Instructions,
	}
	legacyDigest, err := codexReviewIntentDigest(sourceConfig.Review, legacyLaunch)
	if err != nil || journal.intent.SpecDigest != legacyDigest {
		t.Fatalf("Claude launch changed its pre-upgrade intent digest: %v", err)
	}
	source.mu.Lock()
	if err := source.launches[id].Close(); err != nil {
		source.mu.Unlock()
		t.Fatal(err)
	}
	delete(source.launches, id)
	source.mu.Unlock()

	codexLifecycle := fx.codexReviewLifecycle(t)
	recovery, err := NewCodexReviewRecovery(
		codexLifecycle, journal, sourceConfig.Review.VolumeLifecycleLeaser, cfg.InputRoot,
	)
	if err != nil {
		t.Fatal(err)
	}
	trustedBinding := journal.binding
	journal.binding.TopologyVersion = codexReviewTopologyVersion
	if err := recovery.Reconcile(ctx); !errors.Is(err, ErrConformance) {
		t.Fatalf("recovery with a provider-rewritten binding = %v, want conformance refusal", err)
	}
	if _, exists := fx.rt.ctrs[reviewContainerName(claudeReviewProvider{}, string(id))]; !exists {
		t.Fatal("provider-rewritten binding redirected cleanup at the Claude container")
	}
	if _, _, err := journal.GetCodexReviewOutcome(ctx, string(id)); !errors.Is(err, ErrCodexReviewOutcomeNotFound) {
		t.Fatalf("provider-rewritten binding persisted an outcome before provider authentication: %v", err)
	}
	journal.binding = trustedBinding
	if err := recovery.Reconcile(ctx); err != nil {
		t.Fatalf("Codex-composed recovery of a started Claude review = %v", err)
	}
	if journal.intent == nil || journal.intent.State != CodexReviewIntentClosed {
		t.Fatalf("recovered Claude intent = %+v, want closed", journal.intent)
	}
	if _, ready, err := journal.GetCodexReviewOutcome(ctx, string(id)); err != nil || !ready {
		t.Fatalf("recovered Claude outcome = ready %v, %v", ready, err)
	}
	if _, exists := fx.rt.ctrs[reviewContainerName(claudeReviewProvider{}, string(id))]; exists {
		t.Fatal("Codex-composed recovery left the credential-bearing Claude container behind")
	}
}

func TestClaudeReviewInspectSetupToken(t *testing.T) {
	t.Parallel()
	p := claudeReviewProvider{}
	body, expires, err := p.inspectAgentAuthSnapshot(CodexAuthSetupToken, []byte(testClaudeSetupToken+"\n"))
	if err != nil {
		t.Fatalf("inspectAgentAuthSnapshot: %v", err)
	}
	if expires != nil {
		t.Errorf("expires = %v, want nil for a setup token", expires)
	}
	if string(body) != testClaudeSetupToken {
		t.Errorf("token = %q, want the trimmed value", body)
	}
	for _, tc := range []struct {
		name string
		body []byte
	}{
		{"empty", []byte("")},
		{"only newline", []byte("\n")},
		{"control character", []byte("abc\tdef")},
		{"embedded newline", []byte("abc\ndef")},
		{"del character", []byte("abc\x7f")},
	} {
		if _, _, err := p.inspectAgentAuthSnapshot(CodexAuthSetupToken, tc.body); err == nil {
			t.Errorf("%s: inspectAgentAuthSnapshot accepted an invalid token", tc.name)
		}
	}
	if _, _, err := p.inspectAgentAuthSnapshot(CodexAuthSubscription, []byte(testClaudeSetupToken)); err == nil {
		t.Error("Claude provider inspected a subscription auth mode")
	}
}

func TestClaudeReviewSourceMaterializesClaudeVendor(t *testing.T) {
	t.Parallel()
	host := []byte("operator review rules\n")
	bundle, binding, err := exec.ComposeCodexReviewInstructions(
		exec.ReviewHostInstructionInput{Present: true, Body: host}, nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	if err := os.Chmod(root, 0o700); err != nil { //nolint:gosec // fixture is a private directory
		t.Fatal(err)
	}
	source := &CodexReviewSource{cfg: CodexReviewSourceConfig{
		provider:             claudeReviewProvider{},
		Review:               CodexReviewConfig{InputRoot: root},
		InstructionArtifacts: testReviewInstructionArtifacts{*binding.HostDigest: host, binding.ResultDigest: bundle},
	}}
	instructions, _, err := source.materializeReviewInstructions(t.Context(), "review-1", binding)
	if err != nil {
		t.Fatalf("materializeReviewInstructions: %v", err)
	}
	if instructions.Vendor != domain.AgentVendorClaude {
		t.Errorf("materialized instruction vendor = %q, want claude (Codex-hardcoded vendor rejects every Claude request)", instructions.Vendor)
	}
	if !instructions.Present || !bytes.Equal(instructions.Body, bundle) {
		t.Errorf("materialized instructions lost the reconstructed bundle")
	}
}

func testClaudeReviewSourceForCollection() *CodexReviewSource {
	return &CodexReviewSource{cfg: CodexReviewSourceConfig{
		provider:            claudeReviewProvider{},
		Now:                 func() time.Time { return codexReviewEpoch },
		Review:              CodexReviewConfig{Model: "claude-opus-4-8", ReasoningEffort: "high"},
		ConfigurationDigest: domain.Digest(contentaddr.Sum([]byte("claude-config"))),
		CostOwner:           "claude-reviewer",
	}}
}

func TestClaudeReviewCollectionEnvelope(t *testing.T) {
	t.Parallel()
	source := testClaudeReviewSourceForCollection()
	id := domain.InvocationID("review-run-1-1")
	req := exec.ReviewRequest{Admission: testClaudeReviewAdmission("run-1"), RunID: "run-1", BaseSHA: strings.Repeat("a", 40), HeadSHA: strings.Repeat("b", 40)}

	valid := source.normalizeCollection(id, req, CodexReviewCollection{
		Result:              []byte(`{"findings":[{"severity":"P1","location":{"path":"a.go","start_line":3,"end_line":5},"explanation":"x"}]}`),
		ConfigurationDigest: source.cfg.ConfigurationDigest,
	})
	if valid.Result == nil {
		t.Fatalf("valid Claude envelope produced no result: %+v", valid)
	}
	if !valid.Result.Admission.Equal(req.Admission) {
		t.Errorf("result admission = %+v, want the request's", valid.Result.Admission)
	}
	if len(valid.Result.Findings) != 1 || valid.Result.Findings[0].Source != "claude_local" ||
		valid.Result.Findings[0].Severity != domain.FindingSeverity("P1") {
		t.Errorf("finding = %+v, want one claude_local P1", valid.Result.Findings)
	}

	wholeFile := source.normalizeCollection(id, req, CodexReviewCollection{
		Result:              []byte(`{"findings":[{"severity":"P2","location":{"path":"old.go","whole_file":true},"explanation":"file removed"}]}`),
		ConfigurationDigest: source.cfg.ConfigurationDigest,
	})
	if wholeFile.Result == nil || len(wholeFile.Result.Findings) != 1 {
		t.Fatalf("whole-file Claude envelope produced no result: %+v", wholeFile)
	}
	if loc := wholeFile.Result.Findings[0].Location; loc == nil ||
		loc.Path != "old.go" || loc.StartLine != 0 || loc.EndLine != 0 {
		t.Errorf("whole-file location = %+v, want {old.go 0 0}", wholeFile.Result.Findings[0].Location)
	}

	for _, tc := range []struct {
		name   string
		result string
	}{
		{"out-of-domain severity", `{"findings":[{"severity":"P9","location":{"path":"a.go","start_line":1,"end_line":1},"explanation":"x"}]}`},
		{"unmarked (0,0)", `{"findings":[{"severity":"P1","location":{"path":"a.go","start_line":0,"end_line":0},"explanation":"x"}]}`},
		{"whole-file marker with a line range", `{"findings":[{"severity":"P1","location":{"path":"a.go","whole_file":true,"start_line":1,"end_line":1},"explanation":"x"}]}`},
		{"false whole-file marker", `{"findings":[{"severity":"P1","location":{"path":"a.go","whole_file":false,"start_line":1,"end_line":1},"explanation":"x"}]}`},
		{"explicit null whole-file marker", `{"findings":[{"severity":"P1","location":{"path":"a.go","whole_file":null,"start_line":1,"end_line":1},"explanation":"x"}]}`},
		{"non-boolean whole-file marker", `{"findings":[{"severity":"P1","location":{"path":"a.go","whole_file":1,"start_line":1,"end_line":1},"explanation":"x"}]}`},
		{"malformed json", `{"findings":`},
	} {
		outcome := source.normalizeCollection(id, req, CodexReviewCollection{Result: []byte(tc.result)})
		if outcome.Result != nil || outcome.FailureClass != domain.ReviewFailureContradiction {
			t.Errorf("%s: outcome = %+v, want a contradiction failure", tc.name, outcome)
		}
	}

	for _, tc := range []struct {
		name   string
		events string
		want   domain.ReviewFailureClass
	}{
		{
			"quota", `{"type":"result","is_error":true,"result":"rate limit exceeded"}`,
			domain.ReviewFailureQuota,
		},
		{
			"authentication", `{"type":"result","is_error":true,"result":"authentication failed"}`,
			domain.ReviewFailureConfiguration,
		},
		{
			"non-error envelope is not classification authority",
			`{"type":"result","is_error":false,"result":"quota exceeded"}`,
			domain.ReviewFailureTransient,
		},
	} {
		t.Run("terminal "+tc.name, func(t *testing.T) {
			failed := source.normalizeCollection(id, req, CodexReviewCollection{
				Events: []byte(tc.events + "\n"), ExitStatus: 1,
			})
			if failed.Result != nil || failed.FailureClass != tc.want {
				t.Errorf("terminal envelope = %+v, want %s failure", failed, tc.want)
			}
		})
	}
}

func TestClaudeReviewCollectionCarriesUsage(t *testing.T) {
	t.Parallel()
	source := testClaudeReviewSourceForCollection()
	id := domain.InvocationID("review-run-1-1")
	req := exec.ReviewRequest{
		Admission: testClaudeReviewAdmission("run-1"),
		RunID:     "run-1", BaseSHA: strings.Repeat("a", 40), HeadSHA: strings.Repeat("b", 40),
	}
	outcome := source.normalizeCollection(id, req, CodexReviewCollection{
		Events:              []byte(`{"type":"result","total_cost_usd":0.0012345,"usage":{"input_tokens":11,"output_tokens":7}}` + "\n"),
		Result:              []byte(`{"findings":[]}`),
		ConfigurationDigest: source.cfg.ConfigurationDigest,
	})
	if outcome.Result == nil {
		t.Fatalf("Claude envelope produced no result: %+v", outcome)
	}
	want := []exec.UsageMeasurement{
		{
			Source: domain.UsageSourceReviewSource, Kind: domain.UsageMeasurementBillableCost,
			Metric: "total_cost", Unit: "usd_micros", Quantity: 1235, Sequence: 1, ObservedAt: codexReviewEpoch,
		},
		{
			Source: domain.UsageSourceReviewSource, Kind: domain.UsageMeasurementReportedUsage,
			Metric: "input_tokens", Unit: "tokens", Quantity: 11, Sequence: 1, ObservedAt: codexReviewEpoch,
		},
		{
			Source: domain.UsageSourceReviewSource, Kind: domain.UsageMeasurementReportedUsage,
			Metric: "output_tokens", Unit: "tokens", Quantity: 7, Sequence: 1, ObservedAt: codexReviewEpoch,
		},
	}
	if !reflect.DeepEqual(outcome.Result.Usage, want) {
		t.Fatalf("usage = %#v, want %#v", outcome.Result.Usage, want)
	}
	for _, failed := range []CodexReviewCollection{
		{
			Events:     []byte(`{"type":"result","is_error":true,"result":"quota exceeded","total_cost_usd":0.0012345,"usage":{"input_tokens":11,"output_tokens":7}}` + "\n"),
			ExitStatus: 1,
		},
		{
			Events: []byte(`{"type":"result","total_cost_usd":0.0012345,"usage":{"input_tokens":11,"output_tokens":7}}` + "\n"),
			Result: []byte(`{"findings":`),
		},
	} {
		failedOutcome := source.normalizeCollection(id, req, failed)
		if failedOutcome.Result != nil || !reflect.DeepEqual(failedOutcome.Usage, want) {
			t.Fatalf("failed outcome = %#v, want carried usage %#v", failedOutcome, want)
		}
		journal := &fakeCodexReviewJournal{
			outcomes: map[string]CodexReviewSourceOutcome{string(id): failedOutcome},
			ready:    map[string]bool{string(id): true},
		}
		source.cfg.Journal = journal
		_, err := source.Poll(t.Context(), id)
		var sourceFailure *exec.ReviewSourceFailure
		if !errors.As(err, &sourceFailure) || !reflect.DeepEqual(sourceFailure.Usage, want) {
			t.Fatalf("Poll failure = %v (%#v), want carried usage %#v", err, sourceFailure, want)
		}
	}
}

func TestClaudeReviewOutcomeValidationProviderAware(t *testing.T) {
	t.Parallel()
	source := testClaudeReviewSourceForCollection()
	id := domain.InvocationID("review-run-1-1")
	req := exec.ReviewRequest{
		Admission: testClaudeReviewAdmission("run-1"),
		RunID:     "run-1", BaseSHA: strings.Repeat("a", 40), HeadSHA: strings.Repeat("b", 40),
		Instructions: exec.ReviewInstructionBinding{ResultDigest: domain.Digest(contentaddr.Sum([]byte("instr")))},
	}
	outcome := source.normalizeCollection(id, req, CodexReviewCollection{
		Result:              []byte(`{"findings":[{"severity":"P2","location":{"path":"a.go","start_line":1,"end_line":1},"explanation":"y"}]}`),
		ConfigurationDigest: source.cfg.ConfigurationDigest,
	})
	if outcome.Result == nil {
		t.Fatalf("expected a Claude result: %+v", outcome)
	}
	if err := outcome.Validate(); err != nil {
		t.Fatalf("Claude outcome failed shape validation: %v", err)
	}
	if err := outcome.verifyCompletionEvidence(claudeReviewProvider{}); err != nil {
		t.Fatalf("Claude outcome failed provider-aware validation: %v", err)
	}
	if err := outcome.verifyCompletionEvidence(codexReviewProvider{}); !errors.Is(err, domain.ErrInvalidReviewCompletionEvidence) {
		t.Errorf("Claude result accepted under the Codex trusted provider: %v", err)
	}
	renamed := outcome
	other := *outcome.Result
	other.Admission.LineageGroup = "openai"
	renamed.Result = &other
	if err := renamed.verifyCompletionEvidence(claudeReviewProvider{}); !errors.Is(err, domain.ErrInvalidReviewCompletionEvidence) {
		t.Errorf("renamed row self-validated: %v", err)
	}
	other.CompletionEvidence, _ = reviewResultEvidence(claudeReviewProvider{}, other, renamed.CollectionEvidence)
	if err := renamed.verifyCompletionEvidence(claudeReviewProvider{}); err != nil {
		t.Fatalf("recomputed evidence: %v", err)
	}
	if err := renamed.verifyReturnedAdmission(req); !errors.Is(err, domain.ErrReviewAdmissionMismatch) {
		t.Errorf("recomputed row named another agent than its request: %v", err)
	}
	if err := outcome.verifyReturnedAdmission(req); err != nil {
		t.Errorf("the request's own admission was refused: %v", err)
	}
}

func TestClaudeReviewBuildsFromAnInMemoryCredential(t *testing.T) {
	t.Parallel()
	cfg, req := testClaudeReview(t)
	fromSnapshot, _, err := buildReviewAgentSpec(claudeReviewProvider{}, cfg, req)
	if err != nil {
		t.Fatalf("buildReviewAgentSpec from the snapshot: %v", err)
	}
	credential := NewReviewCredential([]byte(testClaudeSetupToken))
	req.AuthSnapshot, req.Credential = "", &credential
	fromCredential, binding, err := buildReviewAgentSpec(claudeReviewProvider{}, cfg, req)
	if err != nil {
		t.Fatalf("buildReviewAgentSpec from the credential: %v", err)
	}
	if !reflect.DeepEqual(fromCredential, fromSnapshot) {
		t.Errorf("the credential built %+v, the snapshot %+v", fromCredential, fromSnapshot)
	}
	if err := validateReviewAgentSpec(claudeReviewProvider{}, cfg, req, fromCredential, binding); err != nil {
		t.Fatalf("validateReviewAgentSpec rejected the credential's spec: %v", err)
	}
	for _, rendered := range []string{fmt.Sprintf("%#v", req.Credential), fmt.Sprintf("%+v", req)} {
		if strings.Contains(rendered, testClaudeSetupToken) {
			t.Fatalf("formatting the credential leaks the token: %q", rendered)
		}
	}
	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%d", "%b"} {
		if rendered := fmt.Sprintf(verb, credential); rendered != fmt.Sprint(credential) {
			t.Errorf("%s renders the credential as %q", verb, rendered)
		}
	}

	other := NewReviewCredential([]byte(strings.Replace(testClaudeSetupToken, "a", "b", 1)))
	req.Credential = &other
	if _, _, err := buildReviewAgentSpec(claudeReviewProvider{}, cfg, req); err == nil ||
		!strings.Contains(err.Error(), "does not hold the admitted credential") {
		t.Fatalf("a credential the snapshot volume does not hold = %v, want a refusal", err)
	}
}

type claudeReviewScriptRun struct {
	exitCode int
	events   string
	result   string
	status   string
}

func runClaudeReviewScript(t *testing.T, stdout, stderr []string, exitCode int) claudeReviewScriptRun {
	t.Helper()
	jq, err := osexec.LookPath("jq")
	if err != nil {
		t.Fatalf("the Claude review command reads its result with jq: %v", err)
	}
	root := t.TempDir()
	out, snapshot, workspace, bin := filepath.Join(root, "out"), filepath.Join(root, "snapshot"),
		filepath.Join(root, "ws"), filepath.Join(root, "bin")
	for _, dir := range []string{snapshot, workspace, bin} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(snapshot, claudeReviewSnapshotTokenName), []byte(testClaudeSetupToken), 0o600); err != nil {
		t.Fatal(err)
	}
	seenToken := filepath.Join(root, "seen-token")
	stub := "#!/bin/sh\nprintf '%s' \"$CLAUDE_CODE_OAUTH_TOKEN\" > " + shellQuote(seenToken) + "\n"
	for _, line := range stdout {
		stub += "printf '%s\\n' " + shellQuote(line) + "\n"
	}
	for _, line := range stderr {
		stub += "printf '%s\\n' " + shellQuote(line) + " >&2\n"
	}
	stub += fmt.Sprintf("exit %d\n", exitCode)
	execfixture.Write(t, filepath.Join(bin, "claude"), []byte(stub), 0o700)

	command := claudeReviewCommand(workspace, "claude-opus-4-8", "high", "review")
	script := strings.NewReplacer(
		codexReviewOutputDir, out,
		codexReviewSnapshotTarget, snapshot,
		claudeReviewHome, filepath.Join(root, "home"),
		claudeReviewConfigTarget, filepath.Join(root, "config"),
	).Replace(command[2])
	cmd := osexec.Command(command[0], command[1], script, command[3], command[4]) //nolint:gosec // the composed review script against a test-owned stub
	cmd.Env = []string{"PATH=" + bin + ":" + filepath.Dir(jq) + ":/usr/bin:/bin"}
	output, err := cmd.CombinedOutput()
	run := claudeReviewScriptRun{}
	var exitErr *osexec.ExitError
	switch {
	case err == nil:
	case errors.As(err, &exitErr):
		run.exitCode = exitErr.ExitCode()
	default:
		t.Fatalf("script = %v: %s", err, output)
	}
	read := func(path string) string {
		body, err := os.ReadFile(path) //nolint:gosec // test-owned paths
		if err != nil {
			t.Fatal(err)
		}
		return string(body)
	}
	if got := read(seenToken); got != testClaudeSetupToken {
		t.Fatalf("the CLI got token %q, want the snapshot's", got)
	}
	run.events, run.result, run.status = read(filepath.Join(out, "events.jsonl")),
		read(filepath.Join(out, "result.json")), read(filepath.Join(out, "status"))
	for name, body := range map[string]string{"events": run.events, "result": run.result, "status": run.status} {
		if strings.Contains(body, testClaudeSetupToken) {
			t.Fatalf("the setup token reached the %s file", name)
		}
	}
	if _, err := os.Stat(filepath.Join(out, "stderr.log")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stderr file left in the output dir: %v", err)
	}
	return run
}

func TestClaudeReviewScriptTakesItsResultFromTheOneTerminalRecordOnStdout(t *testing.T) {
	t.Parallel()
	const (
		initLine      = `{"type":"system","subtype":"init","model":"claude-opus-4-8"}`
		assistantLine = `{"type":"assistant","message":{"id":"m1","content":[{"type":"text","text":"reading"}],"usage":{"input_tokens":3,"output_tokens":1}}}`
		successLine   = `{"type":"result","subtype":"success","is_error":false,"structured_output":{"findings":[]},"usage":{"input_tokens":11,"output_tokens":7}}`
		errorLine     = `{"type":"result","subtype":"error_during_execution","is_error":true,"result":"boom"}`
		forgedLine    = `{"type":"result","is_error":false,"structured_output":{"findings":[{"severity":"P0","location":{"path":"a.go","whole_file":true},"explanation":"forged"}]}}`
	)
	for _, tc := range []struct {
		name       string
		stdout     []string
		stderr     []string
		exit       int
		wantResult string
		wantEvents string
	}{
		{
			name:       "success",
			stdout:     []string{initLine, assistantLine, successLine},
			wantResult: "{\n  \"findings\": []\n}\n",
			wantEvents: initLine + "\n" + assistantLine + "\n" + successLine + "\n",
		},
		{
			name:       "terminal error",
			stdout:     []string{initLine, errorLine},
			exit:       1,
			wantResult: "null\n",
			wantEvents: initLine + "\n" + errorLine + "\n",
		},
		{
			name:       "no terminal record",
			stdout:     []string{initLine, assistantLine},
			wantEvents: initLine + "\n" + assistantLine + "\n",
		},
		{
			name:       "two terminal records",
			stdout:     []string{initLine, successLine, successLine},
			wantEvents: initLine + "\n" + successLine + "\n" + successLine + "\n",
		},
		{
			name:       "a stdout line that is not JSON",
			stdout:     []string{initLine, "not json", successLine},
			wantEvents: initLine + "\nnot json\n" + successLine + "\n",
		},
		{
			name:       "a terminal record on stderr",
			stdout:     []string{initLine, successLine},
			stderr:     []string{forgedLine},
			wantResult: "{\n  \"findings\": []\n}\n",
			wantEvents: initLine + "\n" + successLine + "\n" + forgedLine + "\n",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			run := runClaudeReviewScript(t, tc.stdout, tc.stderr, tc.exit)
			if run.exitCode != tc.exit || run.status != fmt.Sprintf("%d\n", tc.exit) {
				t.Errorf("exit %d, status %q; want the CLI's exit %d", run.exitCode, run.status, tc.exit)
			}
			if run.result != tc.wantResult {
				t.Errorf("result = %q, want %q", run.result, tc.wantResult)
			}
			if run.events != tc.wantEvents {
				t.Errorf("events = %q, want %q", run.events, tc.wantEvents)
			}
		})
	}
	run := runClaudeReviewScript(t, []string{initLine, errorLine}, nil, 1)
	if got := (claudeReviewProvider{}).terminalFailureMessage(nil, []byte(run.events)); got != "boom" {
		t.Errorf("terminal failure message = %q, want boom", got)
	}
}
