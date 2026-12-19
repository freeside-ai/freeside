package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/agentbaseline"
	"github.com/freeside-ai/freeside/daemon/internal/agenttree"
	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/daemoncompose"
	"github.com/freeside-ai/freeside/daemon/internal/daemonlock"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/execfixture"
	"github.com/freeside-ai/freeside/daemon/internal/golden"
	"github.com/freeside-ai/freeside/daemon/internal/inference"
	"github.com/freeside-ai/freeside/daemon/internal/projectimage"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
)

type fakePreflightEnvironment struct {
	rig                  daemonlock.RigManifest
	database             databaseInspection
	imageErrors          map[string]error
	imageMissing         map[string]bool
	imageVersions        map[string]string
	imageCalls           map[string]int
	writerImageRefs      []string
	topicError           error
	seedError            error
	authVolumeError      error
	authVolumeCalls      int
	authVolumeAuthorizer ward.RuntimeResourceAuthorizer
	repositoryBaseError  error
	authorityError       error
	repositoryCalls      int
	idleError            error
	prodMode             executionMode
	prodRunning          bool
	prodError            error
	prodProbed           []string
	live                 bool
	liveByAddr           map[string]bool
	probed               []string
	codexError           error
	codexExpiresAt       *time.Time
	codexCalls           int
	publicationAuthor    engine.ProductionCommitAuthor
	agentsError          error
	reviewModel          string
	reviewHarness        domain.HarnessClientKind
	judgmentRoles        []inference.RoleCheck
	judgmentRolesError   error
	judgmentRolesCalls   int

	authVolumes           []string
	authVolumeErrors      map[string]error
	secondAuthVolume      string
	secondAuthError       error
	codexWriterIdentityID domain.AuthIdentityID
	codexWriterAuthVolume string
}

func (e *fakePreflightEnvironment) CheckJudgmentRoles(
	context.Context, preflightConfig, daemoncompose.JudgmentRuntime, string,
	ward.RuntimeResourceAuthorizer, time.Time,
) ([]inference.RoleCheck, error) {
	e.judgmentRolesCalls++
	return e.judgmentRoles, e.judgmentRolesError
}

var preflightFixtureAgents = preflightAgentSelection{
	LineupRevision: domain.Digest("sha256:" + strings.Repeat("9", 64)),
	AuthIdentityID: "claude-1", AuthVolume: "claude-auth-volume",
	ReviewProvider:       mustRoutedReviewProvider(domain.HarnessClientCodexCLI),
	ReviewAuthIdentityID: "codex-1", ReviewCostOwner: "subscription:operator",
	ReviewModel: "gpt-5.6-codex", ReviewReasoningEffort: "high",
	ShadowReviewAuthIdentityID: "claude-1", ShadowReviewCostOwner: "subscription:shadow",
	ShadowReviewModel: "claude-opus", ShadowReviewReasoningEffort: "high",
}

func (e *fakePreflightEnvironment) ResolveAgentSelection(
	_ context.Context, cfg preflightConfig, _ time.Time,
) (preflightAgentSelection, error) {
	if e.agentsError != nil {
		return preflightAgentSelection{}, e.agentsError
	}
	agents := preflightFixtureAgents
	if e.reviewModel != "" {
		agents.ReviewModel = e.reviewModel
	}
	if e.reviewHarness != "" {
		agents.ReviewProvider = mustRoutedReviewProvider(e.reviewHarness)
	}
	if cfg.SecondAuthIdentityID != "" {
		agents.SecondAuthVolume, agents.SecondAuthError = e.secondAuthVolume, e.secondAuthError
	}
	if e.codexWriterIdentityID != "" {
		agents.CodexWriterIdentityID = e.codexWriterIdentityID
		agents.CodexWriterAuthVolume = e.codexWriterAuthVolume
	}
	if cfg.ShadowReviewImage == "" {
		agents.ShadowReviewAuthIdentityID, agents.ShadowReviewCostOwner = "", ""
		agents.ShadowReviewModel, agents.ShadowReviewReasoningEffort = "", ""
	}
	return agents, nil
}

func (e *fakePreflightEnvironment) AuthenticateRig(string, string) (daemonlock.RigManifest, error) {
	return e.rig, nil
}

func (e *fakePreflightEnvironment) InspectDatabase(
	context.Context, preflightConfig, domain.Digest,
) databaseInspection {
	return e.database
}

func (e *fakePreflightEnvironment) InspectImage(
	_ context.Context, _ string, ref string, _ []string, versionTool string,
) imageInspection {
	role := versionTool
	if role == "" {
		role = "exporter"
	}
	e.imageCalls[role]++
	if role == "claude" {
		e.writerImageRefs = append(e.writerImageRefs, ref)
	}
	if e.imageMissing[role] {
		return imageInspection{Error: errors.New("inspect image " + ref + ": exit status 1\nError: image not found")}
	}
	version, ok := e.imageVersions[versionTool]
	if !ok {
		version = pinnedVersionLine(versionTool)
	}
	return imageInspection{Digest: imageDigestFromRef(ref), Version: version, Error: e.imageErrors[role]}
}

func pinnedVersionLine(cli string) string {
	switch cli {
	case "claude":
		return strings.TrimPrefix(agentbaseline.ClaudeCodeHarnessBuild, "claude-code ") + " (Claude Code)"
	case "codex":
		return agentbaseline.CodexHarnessBuild
	}
	return ""
}

func (e *fakePreflightEnvironment) InspectCodexCredential(
	_ context.Context, cfg preflightConfig, _ time.Time, _ bool,
) codexCredentialInspection {
	e.codexCalls++
	return codexCredentialInspection{
		ResolvedPath: cfg.ReviewAuthSnapshot, ExpiresAt: e.codexExpiresAt, Error: e.codexError,
	}
}

func (e *fakePreflightEnvironment) CheckTopicKey(string) error { return e.topicError }

func (e *fakePreflightEnvironment) CheckSeed(context.Context, string) error {
	return e.seedError
}

func (e *fakePreflightEnvironment) InspectRepositoryAuthority(
	_ context.Context, cfg preflightConfig, _ time.Time,
) repositoryAuthorityInspection {
	e.repositoryCalls++
	e.publicationAuthor = cfg.PublicationAuthor
	inspection := repositoryAuthorityInspection{
		BaseError: e.repositoryBaseError, AuthorityError: e.authorityError,
	}
	if e.authorityError == nil {
		inspection.Author = engine.ProductionCommitAuthor{AppSlug: "freeside-test", BotUserID: 12345}
	}
	return inspection
}

func (e *fakePreflightEnvironment) CheckWriterCredential(
	_ context.Context, _, volume, _, _ string, authorize ward.RuntimeResourceAuthorizer,
) error {
	e.authVolumeCalls++
	e.authVolumes = append(e.authVolumes, volume)
	e.authVolumeAuthorizer = authorize
	if err := e.authVolumeErrors[volume]; err != nil {
		return err
	}
	return e.authVolumeError
}

func (e *fakePreflightEnvironment) DatabaseIdle(string) error { return e.idleError }

func (e *fakePreflightEnvironment) ProdExecution(_ context.Context, dbPath string) (executionMode, bool, error) {
	e.prodProbed = append(e.prodProbed, dbPath)
	return e.prodMode, e.prodRunning, e.prodError
}

func (e *fakePreflightEnvironment) ProbeDaemon(
	_ context.Context, address string,
) (string, bool, error) {
	e.probed = append(e.probed, address)
	if e.liveByAddr != nil {
		return "test process", e.liveByAddr[address], nil
	}
	return "test process", e.live, nil
}

func TestEvaluateDaemonConflictProbesLoopbackTwin(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		listen       string
		liveByAddr   map[string]bool
		wantPass     bool
		wantProbed   []string
		wantEvidence string
	}{
		{
			name: "tailscale idle twin passes", listen: "100.64.0.1:8677",
			wantPass: true, wantProbed: []string{"100.64.0.1:8677", "127.0.0.1:8677"},
		},
		{
			name: "tailscale occupied twin fails", listen: "100.64.0.1:8677",
			liveByAddr: map[string]bool{"127.0.0.1:8677": true},
			wantPass:   false, wantProbed: []string{"100.64.0.1:8677", "127.0.0.1:8677"},
			wantEvidence: "leased loopback listener is occupied",
		},
		{
			name: "loopback lease probes once", listen: "127.0.0.1:8677",
			wantPass: true, wantProbed: []string{"127.0.0.1:8677"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := &fakePreflightEnvironment{liveByAddr: tc.liveByAddr}
			manifest := &compositionManifest{
				Checks: []compositionCheck{{Name: "daemon_conflict", Status: compositionNotRun}},
			}
			manifest.Rig.Resources.ListenAddress = tc.listen
			got := evaluateDaemonConflict(context.Background(), manifest, preflightConfig{}, env)
			if got != tc.wantPass {
				t.Fatalf("evaluateDaemonConflict = %v, want %v", got, tc.wantPass)
			}
			if !slices.Equal(env.probed, tc.wantProbed) {
				t.Fatalf("probed = %v, want %v", env.probed, tc.wantProbed)
			}
			status := compositionPassed
			if !tc.wantPass {
				status = compositionFailed
			}
			if checkStatus(*manifest, "daemon_conflict") != status {
				t.Fatalf("daemon_conflict status = %s, want %s",
					checkStatus(*manifest, "daemon_conflict"), status)
			}
			if tc.wantEvidence != "" {
				var evidence string
				for _, check := range manifest.Checks {
					if check.Name == "daemon_conflict" {
						evidence = check.Evidence
					}
				}
				if !strings.Contains(evidence, tc.wantEvidence) {
					t.Fatalf("daemon_conflict evidence = %q, want it to contain %q", evidence, tc.wantEvidence)
				}
			}
		})
	}
}

func TestEvaluateProdExecution(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name            string
		env             fakePreflightEnvironment
		wantPass        bool
		wantEvidence    string
		wantDetail      string
		wantRemediation string
	}{
		{name: "not running", wantPass: true, wantEvidence: "prod is not running"},
		{
			name: "driverless", env: fakePreflightEnvironment{prodRunning: true, prodMode: executionDisabled},
			wantPass: true, wantEvidence: "prod runs without a driver",
		},
		{
			name: "fake driver", env: fakePreflightEnvironment{prodRunning: true, prodMode: executionFake},
			wantEvidence: "prod runs with -driver fake", wantRemediation: "freesided execution pause",
		},
		{
			name: "claude driver", env: fakePreflightEnvironment{prodRunning: true, prodMode: executionClaude},
			wantEvidence: "prod runs with -driver claude", wantRemediation: "freesided execution pause",
		},
		{
			name: "unanswering advertisement", env: fakePreflightEnvironment{prodError: errors.New("connection refused")},
			wantEvidence:    "did not report its execution mode",
			wantDetail:      "connection refused",
			wantRemediation: "rewrites its control advertisement",
		},
		{
			name: "older build", env: fakePreflightEnvironment{prodRunning: true, prodError: errors.New("404")},
			wantEvidence:    "did not report its execution mode",
			wantDetail:      "404",
			wantRemediation: "update the installed build",
		},
		{
			name: "probe timed out", env: fakePreflightEnvironment{
				prodRunning: true,
				prodError:   fmt.Errorf("read prod's execution mode: contact running daemon: %w", errProdExecutionUnanswered),
			},
			wantEvidence:    "did not answer within 5s",
			wantDetail:      "contact running daemon",
			wantRemediation: "rerun prelaunch once load drops",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := tc.env
			manifest := &compositionManifest{
				Checks: []compositionCheck{{Name: "prod_execution", Status: compositionNotRun}},
			}
			appState := filepath.Join(t.TempDir(), "prod", "daemon")
			cfg := preflightConfig{PublicationStateDir: appState}
			if got := evaluateProdExecution(context.Background(), manifest, cfg, &env); got != tc.wantPass {
				t.Fatalf("evaluateProdExecution = %v, want %v", got, tc.wantPass)
			}
			if want := []string{filepath.Join(appState, "freeside.db")}; !slices.Equal(env.prodProbed, want) {
				t.Fatalf("probed = %v, want prod's database %v", env.prodProbed, want)
			}
			check := manifest.Checks[0]
			wantStatus := compositionPassed
			if !tc.wantPass {
				wantStatus = compositionFailed
			}
			if check.Status != wantStatus || (manifest.Status == compositionFailed) == tc.wantPass {
				t.Fatalf("prod_execution status = %s, manifest %s; want %s", check.Status, manifest.Status, wantStatus)
			}
			if !strings.Contains(check.Evidence, tc.wantEvidence) || !strings.Contains(check.Remediation, tc.wantRemediation) {
				t.Fatalf("prod_execution evidence %q, remediation %q; want %q and %q",
					check.Evidence, check.Remediation, tc.wantEvidence, tc.wantRemediation)
			}
			if !strings.Contains(check.Evidence, tc.wantDetail) {
				t.Fatalf("prod_execution evidence %q omits the probe's error %q", check.Evidence, tc.wantDetail)
			}
		})
	}
}

func TestPreflightManifestGolden(t *testing.T) {
	t.Parallel()
	args, environment := preflightFixture(t)
	var stdout, stderr bytes.Buffer
	if err := runPreflightCommandWithEnvironment(
		t.Context(), args, &stdout, &stderr, environment,
		time.Date(2026, 8, 17, 12, 0, 0, 0, time.UTC), "2dce6570ee23",
	); err != nil {
		t.Fatalf("preflight: %v; stderr=%s\nmanifest=%s", err, stderr.String(), stdout.String())
	}
	golden.Assert(t, "preflight-manifest", stdout.Bytes())
	if environment.publicationAuthor.AppSlug != "freeside-test" ||
		environment.publicationAuthor.BotUserID != 12345 {
		t.Fatalf("publication author = %+v", environment.publicationAuthor)
	}
}

func TestPreflightLaunchManifestGolden(t *testing.T) {
	t.Parallel()
	args, environment := preflightFixture(t)
	cfg, err := parsePreflightConfig(args, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	cfg.TaskPath, cfg.PolicyPath, cfg.PublicationPath = "", "", ""
	cfg.ProjectID = "proj-launch"
	cfg.Launch = true
	cfg.SettingsDigest = domain.Digest("sha256:" + strings.Repeat("5", 64))
	manifest, err := composePreflight(t.Context(), cfg, environment,
		time.Date(2026, 8, 17, 12, 0, 0, 0, time.UTC), "2dce6570ee23")
	if err != nil {
		t.Fatal(err)
	}
	if manifest.Status != compositionPassed {
		t.Fatalf("launch manifest status %s: %+v", manifest.Status, manifest.Checks)
	}
	if environment.publicationAuthor != (engine.ProductionCommitAuthor{}) {
		t.Fatalf("launch preflight claimed author %+v", environment.publicationAuthor)
	}
	body, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	golden.Assert(t, "preflight-launch-manifest", append(body, '\n'))
}

func TestPreflightProbesSelectedWriterImage(t *testing.T) {
	t.Parallel()
	fixture := newCompositionImageFixture(t)
	const lock = `{"lockfileVersion":2}`
	base := compositionCommit(t, fixture.root, map[string]string{"package-lock.json": lock})
	rebuilt := fixture.rebuild(t, base, lock, "e")
	unserved := compositionCommit(t, fixture.root, map[string]string{"package.json": `{"scripts":{"build":"tsc"}}`})
	for _, tc := range []struct {
		name     string
		pointer  *domain.ProjectImage
		images   []domain.ProjectImage
		base     string
		want     domain.ProjectImage
		hold     bool
		probeErr bool
	}{
		{"seed fallback holds", nil, []domain.ProjectImage{fixture.image}, base, fixture.image, true, false},
		{"pointer serves", &rebuilt, []domain.ProjectImage{fixture.image, rebuilt}, base, rebuilt, false, false},
		{"recorded rebuild serves", &fixture.image, []domain.ProjectImage{fixture.image, rebuilt}, base, rebuilt, false, false},
		{"seed fallback selects rebuild", nil, []domain.ProjectImage{fixture.image, rebuilt}, base, rebuilt, false, false},
		{"pointer holds", &rebuilt, []domain.ProjectImage{fixture.image, rebuilt}, unserved, rebuilt, true, false},
		{"hold still requires probes", &rebuilt, []domain.ProjectImage{fixture.image, rebuilt}, unserved, rebuilt, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			args, environment := preflightFixture(t)
			cfg, err := parsePreflightConfig(args, io.Discard)
			if err != nil {
				t.Fatal(err)
			}
			cfg.Repo, cfg.RepositoryID = fixture.image.Repository, fixture.image.RepositoryID
			cfg.AgentImage, cfg.BaseSHA = string(fixture.image.ImageRef), tc.base
			cfg.RepositoryCheckout, cfg.ApprovedRecipe = fixture.root, fixture.image.RecipeDigest
			environment.database.ProfileRepo = cfg.Repo
			environment.database.ProjectImage = fixture.image
			environment.database.ProjectImages = tc.images
			if tc.pointer != nil {
				environment.database.AdmittedImage, environment.database.AdmittedImageFound = *tc.pointer, true
			}
			if tc.probeErr {
				environment.imageErrors["claude"] = errors.New("required tool absent")
			}
			manifest, err := composePreflight(t.Context(), cfg, environment,
				time.Date(2026, 8, 17, 12, 0, 0, 0, time.UTC), "2dce6570ee23")
			if err != nil {
				t.Fatal(err)
			}
			wantStatus := compositionPassed
			if tc.probeErr {
				wantStatus = compositionFailed
			}
			if manifest.Status != wantStatus {
				t.Fatalf("manifest status = %s, want %s: %+v", manifest.Status, wantStatus, manifest.Checks)
			}
			if !slices.Equal(environment.writerImageRefs, []string{string(tc.want.ImageRef)}) {
				t.Fatalf("writer probes = %v, want only %s", environment.writerImageRefs, tc.want.ImageRef)
			}
			wantInspected := ""
			if tc.want.ImageRef != fixture.image.ImageRef {
				wantInspected = string(tc.want.ImageRef)
			}
			image := manifest.Images[1]
			if image.Requested != cfg.AgentImage || image.Inspected != wantInspected ||
				image.ResolvedDigest != imageDigestFromRef(string(tc.want.ImageRef)) {
				t.Fatalf("implementer image = %+v, want inspected %q", image, wantInspected)
			}
			for _, check := range manifest.Checks {
				if check.Name != "implementer_image" {
					continue
				}
				if check.Status != wantStatus {
					t.Fatalf("implementer check = %+v", check)
				}
				if !tc.probeErr && tc.hold && (!strings.Contains(check.Evidence, "image_upkeep_pending") ||
					!strings.Contains(check.Evidence, tc.base) || !strings.Contains(check.Evidence, "writer attempts will hold")) {
					t.Fatalf("hold evidence = %q", check.Evidence)
				}
				return
			}
			t.Fatal("manifest has no implementer_image check")
		})
	}
}

func TestProductionPreflightReadsWriterImageRecords(t *testing.T) {
	t.Parallel()
	fixture := newCompositionImageFixture(t)
	rebuilt := fixture.rebuild(t, fixture.buildCommit, compositionPackageLock, "e")
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	st := storetest.Open(t, dbPath, store.Options{})
	if err := st.WriteInternal(t.Context(), func(tx *store.InternalTx) error {
		for _, image := range []domain.ProjectImage{fixture.image, rebuilt} {
			if err := tx.RecordProjectImage(t.Context(), image); err != nil {
				return err
			}
		}
		return tx.AdvanceAdmittedImagePointer(t.Context(), domain.AdmittedImagePointer{
			Repository: rebuilt.Repository, RepositoryID: rebuilt.RepositoryID, Harness: domain.HarnessClientClaudeCode,
			ImageID: rebuilt.ID, ImageRef: rebuilt.ImageRef,
			AdvancedAt: time.Date(2026, 10, 28, 12, 0, 0, 0, time.UTC),
		})
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	cfg := fixture.config(fixture.image, fixture.buildCommit)
	cfg.DBPath = dbPath
	inspection := (productionPreflightEnvironment{}).InspectDatabase(t.Context(), cfg, "")
	if inspection.OpenError != nil || inspection.ProjectImageError != nil {
		t.Fatalf("database inspection: open=%v image=%v", inspection.OpenError, inspection.ProjectImageError)
	}
	if !inspection.ProjectImageFound || inspection.ProjectImage.ID != fixture.image.ID ||
		!inspection.AdmittedImageFound || inspection.AdmittedImage.ID != rebuilt.ID {
		t.Fatalf("seed=%s found=%t pointer=%s found=%t", inspection.ProjectImage.ID,
			inspection.ProjectImageFound, inspection.AdmittedImage.ID, inspection.AdmittedImageFound)
	}
	if len(inspection.ProjectImages) != 2 || inspection.ProjectImages[0].ID != fixture.image.ID ||
		inspection.ProjectImages[1].ID != rebuilt.ID {
		t.Fatalf("recorded images = %+v", inspection.ProjectImages)
	}
}

func TestPreflightCoversEnabledShadowReviewConfiguration(t *testing.T) {
	t.Parallel()
	args, environment := preflightFixture(t)
	setupToken := enableShadowReviewFixture(t, &args)
	var stdout, stderr bytes.Buffer
	if err := runPreflightCommandWithEnvironment(
		t.Context(), args, &stdout, &stderr, environment,
		time.Date(2026, 8, 17, 12, 0, 0, 0, time.UTC), "2dce6570ee23",
	); err != nil {
		t.Fatalf("preflight: %v; stderr=%s\nmanifest=%s", err, stderr.String(), stdout.String())
	}
	var manifest compositionManifest
	if err := json.Unmarshal(stdout.Bytes(), &manifest); err != nil {
		t.Fatal(err)
	}
	if manifest.ShadowReviewConfigurationDigest == "" ||
		checkStatus(manifest, "shadow_review_configuration") != compositionPassed ||
		checkStatus(manifest, "shadow_reviewer_image") != compositionPassed {
		t.Fatalf("shadow preflight manifest = %+v", manifest)
	}
	if strings.Contains(stdout.String(), "fixture-token") || strings.Contains(stdout.String(), setupToken) {
		t.Fatal("shadow credential material or host path leaked into the manifest")
	}
}

func TestPreflightRejectsMalformedShadowReviewCredential(t *testing.T) {
	t.Parallel()
	args, environment := preflightFixture(t)
	setupToken := enableShadowReviewFixture(t, &args)
	if err := os.WriteFile(setupToken, []byte("invalid\ntoken"), 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	err := runPreflightCommandWithEnvironment(
		t.Context(), args, &stdout, &stderr, environment,
		time.Date(2026, 8, 17, 12, 0, 0, 0, time.UTC), "2dce6570ee23",
	)
	if !errors.Is(err, errCompositionPreflight) {
		t.Fatalf("preflight error = %v; stderr=%s", err, stderr.String())
	}
	var manifest compositionManifest
	if err := json.Unmarshal(stdout.Bytes(), &manifest); err != nil {
		t.Fatal(err)
	}
	if checkStatus(manifest, "shadow_review_configuration") != compositionFailed {
		t.Fatalf("shadow review configuration check = %+v", manifest.Checks)
	}
}

func TestPreflightShadowApprovalPrecedesProtectedAccess(t *testing.T) {
	t.Parallel()
	args, environment := preflightFixture(t)
	enableShadowReviewFixture(t, &args)
	judgments, _ := judgmentFixture(t)
	args = append(args, "-judgment-claude-bin", judgments.CLI.Binary,
		"-judgment-claude-sha256", judgments.CLI.SHA256)
	environment.database.ShadowReviewError = domain.ErrShadowReviewConfigUnapproved
	var stdout, stderr bytes.Buffer
	err := runPreflightCommandWithEnvironment(
		t.Context(), args, &stdout, &stderr, environment,
		time.Date(2026, 8, 17, 12, 0, 0, 0, time.UTC), "2dce6570ee23",
	)
	if !errors.Is(err, errCompositionPreflight) {
		t.Fatalf("preflight error = %v; stderr=%s", err, stderr.String())
	}
	var manifest compositionManifest
	if err := json.Unmarshal(stdout.Bytes(), &manifest); err != nil {
		t.Fatal(err)
	}
	if checkStatus(manifest, "shadow_review_configuration") != compositionFailed ||
		checkStatus(manifest, "repository_base") != compositionNotRun ||
		checkStatus(manifest, "shadow_reviewer_image") != compositionNotRun ||
		checkStatus(manifest, "claude_credentials") != compositionNotRun ||
		checkStatus(manifest, "codex_credentials") != compositionNotRun {
		t.Fatalf("shadow approval ordering checks = %+v", manifest.Checks)
	}
	if environment.repositoryCalls != 0 || environment.authVolumeCalls != 0 ||
		environment.codexCalls != 0 {
		t.Fatalf("protected access calls: repository=%d auth-volume=%d codex=%d",
			environment.repositoryCalls, environment.authVolumeCalls, environment.codexCalls)
	}
	if checkStatus(manifest, "judgment_configuration") != compositionPassed ||
		checkStatus(manifest, "judgment_roles") != compositionNotRun || environment.judgmentRolesCalls != 0 {
		t.Fatalf("judgment roles before shadow approval: calls=%d checks=%+v",
			environment.judgmentRolesCalls, manifest.Checks)
	}
	for role, calls := range environment.imageCalls {
		if calls != 0 {
			t.Fatalf("image probe %s called %d times before shadow approval", role, calls)
		}
	}
}

func TestProductionPreflightDatabaseStopsAtShadowApproval(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	st := storetest.Open(t, dbPath, store.Options{})
	profile := approveShadowReviewProfile(t)
	if err := st.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.RecordTrustProfile(
			ctx, profile, time.Date(2026, 8, 25, 20, 0, 0, 0, time.UTC),
		)
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	cfg := preflightConfig{
		DBPath: dbPath, Repo: profile.Repo, RepositoryID: profile.RepositoryID,
		ApprovedRecipe: domain.Digest("sha256:" + strings.Repeat("7", 64)),
		ReviewAuthMode: runnerio.CodexAuthSubscription,
		Agents: preflightAgentSelection{
			AuthIdentityID: "missing-claude", ReviewAuthIdentityID: "missing-codex",
			ShadowReviewAuthIdentityID: "missing-claude", ShadowReviewCostOwner: "subscription:shadow",
			ShadowReviewModel: "claude-opus", ShadowReviewReasoningEffort: "high",
		},
		ShadowReviewImage:           "ghcr.io/x/claude@sha256:" + strings.Repeat("6", 64),
		ExporterImage:               "ghcr.io/x/exporter@sha256:" + strings.Repeat("5", 64),
		ReviewInputRoot:             "/var/freeside/review-inputs",
		ShadowReviewWorkspaceSizeMB: 4096,
		ShadowReviewRate:            0.2,
	}
	inspection := (productionPreflightEnvironment{}).InspectDatabase(
		ctx, cfg, profile.Review.ConfigDigest,
	)
	if !errors.Is(inspection.ShadowReviewError, domain.ErrShadowReviewConfigUnapproved) {
		t.Fatalf("shadow approval error = %v", inspection.ShadowReviewError)
	}
	assertNoPostShadowApprovalDatabaseProbes(t, inspection)

	shadowDigest, err := preflightShadowReviewConfigurationDigest(cfg)
	if err != nil {
		t.Fatal(err)
	}
	approval, err := domain.NewShadowReviewConfigurationApproval(
		domain.ShadowReviewConfigurationApprovalInput{
			Repo: profile.Repo, RepositoryID: profile.RepositoryID,
			Source: domain.ShadowReviewClaudeLocal, ConfigurationDigest: shadowDigest,
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	st, err = store.OpenExisting(ctx, dbPath, store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.WriteInternal(ctx, func(tx *store.InternalTx) error {
		now := time.Date(2026, 8, 25, 20, 1, 0, 0, time.UTC)
		if err := tx.RecordInactiveShadowReviewConfigurationApproval(ctx, approval, now); err != nil {
			return err
		}
		return tx.ActivateShadowReviewConfigurationApproval(
			ctx, approval.Repo, approval.Source, approval.ApprovalDigest, now,
		)
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	wrongIdentity := cfg
	wrongIdentity.RepositoryID++
	inspection = (productionPreflightEnvironment{}).InspectDatabase(
		ctx, wrongIdentity, profile.Review.ConfigDigest,
	)
	if !errors.Is(inspection.ShadowReviewError, domain.ErrShadowReviewConfigUnapproved) ||
		!errors.Is(inspection.ShadowReviewError, domain.ErrRepositoryIdentityMismatch) {
		t.Fatalf("target identity shadow approval error = %v", inspection.ShadowReviewError)
	}
	assertNoPostShadowApprovalDatabaseProbes(t, inspection)
}

func assertNoPostShadowApprovalDatabaseProbes(t *testing.T, inspection databaseInspection) {
	t.Helper()
	if inspection.ShadowReviewAuthorized || inspection.CredentialError != nil ||
		inspection.ReviewCredentialError != nil ||
		inspection.ReviewReenrollmentError != nil || inspection.ProjectImageError != nil ||
		inspection.ProjectImageFound {
		t.Fatalf("post-approval database probes ran: %+v", inspection)
	}
}

func TestPreflightRejectsShadowCredentialAsReviewInstructions(t *testing.T) {
	t.Parallel()
	args, environment := preflightFixture(t)
	setupToken := enableShadowReviewFixture(t, &args)
	for i := range args {
		if args[i] == "-review-instructions" {
			args[i+1] = setupToken
			break
		}
	}
	var stdout, stderr bytes.Buffer
	err := runPreflightCommandWithEnvironment(
		t.Context(), args, &stdout, &stderr, environment,
		time.Date(2026, 8, 17, 12, 0, 0, 0, time.UTC), "2dce6570ee23",
	)
	if !errors.Is(err, errCompositionPreflight) {
		t.Fatalf("preflight error = %v; stderr=%s", err, stderr.String())
	}
	var manifest compositionManifest
	if err := json.Unmarshal(stdout.Bytes(), &manifest); err != nil {
		t.Fatal(err)
	}
	if checkStatus(manifest, "review_instructions") != compositionFailed {
		t.Fatalf("review instructions check = %+v", manifest.Checks)
	}
}

func TestPreflightRejectsOversizedComposedAuthorInstructions(t *testing.T) {
	t.Parallel()
	args, environment := preflightFixture(t)
	repo, base := authorPreflightRepository(t, map[string]string{"AGENTS.md": "trusted repository rules\n"})
	for i := range args {
		switch args[i] {
		case "-repository-checkout":
			args[i+1] = repo
		case "-base-sha":
			args[i+1] = base
		case "-review-instructions":
			if err := os.WriteFile(args[i+1], []byte(strings.Repeat("h", 256<<10)), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	args = append(args, "-judgment-publication-author-prompt", filepath.Join(t.TempDir(), "author-prompt.md"))
	var stdout bytes.Buffer
	err := runPreflightCommandWithEnvironment(t.Context(), args, &stdout, &bytes.Buffer{}, environment,
		time.Date(2026, 8, 17, 12, 0, 0, 0, time.UTC), "2dce6570ee23")
	if !errors.Is(err, errCompositionPreflight) {
		t.Fatalf("preflight error = %v, want refusal", err)
	}
	var manifest compositionManifest
	if err := json.Unmarshal(stdout.Bytes(), &manifest); err != nil {
		t.Fatal(err)
	}
	for _, check := range manifest.Checks {
		if check.Name != "publication_author_inputs" {
			continue
		}
		if check.Status != compositionFailed || !strings.Contains(check.Evidence, "instruction_snapshot:") ||
			!strings.Contains(check.Evidence, "limit 262144") || strings.Contains(check.Evidence, "hhhh") ||
			!strings.Contains(check.Remediation, "host rules") {
			t.Fatalf("author input check = %+v", check)
		}
		return
	}
	t.Fatal("preflight omitted publication_author_inputs check")
}

func enableShadowReviewFixture(t *testing.T, args *[]string) string {
	t.Helper()
	var inputRoot string
	for i, arg := range *args {
		if arg == "-review-input-root" {
			inputRoot = (*args)[i+1]
			break
		}
	}
	if inputRoot == "" {
		t.Fatal("fixture has no review input root")
	}
	setupToken := filepath.Join(inputRoot, "claude-token")
	if err := os.WriteFile(setupToken, []byte("fixture-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	image := "registry.test/claude@sha256:" + strings.Repeat("a", 64)
	*args = append(*args,
		"-shadow-review-image", image,
		"-shadow-review-auth-snapshot", setupToken,
		"-shadow-review-workspace-size-mb", "4096",
		"-shadow-review-rate", "0.4",
	)
	return setupToken
}

func TestPreflightCredentialCheckReceivesRigAuthorizer(t *testing.T) {
	t.Parallel()
	args, environment := preflightFixture(t)
	var stdout, stderr bytes.Buffer
	if err := runPreflightCommandWithEnvironment(
		t.Context(), args, &stdout, &stderr, environment,
		time.Date(2026, 8, 17, 12, 0, 0, 0, time.UTC), "2dce6570ee23",
	); err != nil {
		t.Fatalf("preflight: %v; stderr=%s", err, stderr.String())
	}
	if environment.authVolumeCalls != 1 {
		t.Fatalf("credential check ran %d times, want 1", environment.authVolumeCalls)
	}
	if environment.authVolumeAuthorizer == nil {
		t.Fatal("credential check received a nil rig authorizer")
	}
}

func TestPreflightFailureFixtures(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		mutate func(*[]string, *fakePreflightEnvironment)
		check  string
	}{
		{"stale image", func(_ *[]string, env *fakePreflightEnvironment) {
			env.imageErrors["claude"] = errors.New("stale")
		}, "implementer_image"},
		{"unrecorded implementer image", func(_ *[]string, env *fakePreflightEnvironment) {
			env.database.ProjectImageFound = false
		}, "implementer_image"},
		{"configured path boundary mismatch", func(args *[]string, _ *fakePreflightEnvironment) {
			for i := range *args {
				if (*args)[i] == "-allowed-paths" {
					(*args)[i+1] = "docs/**"
				}
			}
		}, "source_implementation_identity"},
		{"base absent from branch", func(_ *[]string, env *fakePreflightEnvironment) {
			env.repositoryBaseError = errors.New("not reachable")
		}, "repository_base"},
		{"publication authority unavailable", func(_ *[]string, env *fakePreflightEnvironment) {
			env.authorityError = errors.New("unavailable")
		}, "publication_authority"},
		{"daemon conflict", func(_ *[]string, env *fakePreflightEnvironment) {
			env.idleError = errors.New("held")
		}, "daemon_conflict"},
		{"prod with a driver", func(_ *[]string, env *fakePreflightEnvironment) {
			env.prodRunning, env.prodMode = true, executionClaude
		}, "prod_execution"},
		{"prod that does not answer", func(_ *[]string, env *fakePreflightEnvironment) {
			env.prodError = errors.New("connection refused")
		}, "prod_execution"},
		{"role with no resolving line", func(_ *[]string, env *fakePreflightEnvironment) {
			env.agentsError = &daemoncompose.RoleAdmissionError{Role: domain.RoleReviewer, Err: engine.ErrAgentNotAdmissible}
		}, "agent_selection"},
		{"unreadable agent tree", func(_ *[]string, env *fakePreflightEnvironment) {
			env.agentsError = errors.New("commit not found")
		}, "agent_selection"},
		{"invalid work-unit declaration", func(args *[]string, _ *fakePreflightEnvironment) {
			path := filepath.Join(t.TempDir(), "work-unit.json")
			if err := os.WriteFile(path, []byte(`{}`), 0o600); err != nil {
				t.Fatal(err)
			}
			*args = append(*args, "-work-unit", path)
		}, "source_implementation_identity"},
		{"invalid review instructions", func(args *[]string, _ *fakePreflightEnvironment) {
			for i := range *args {
				if (*args)[i] == "-review-instructions" {
					(*args)[i+1] = t.TempDir()
				}
			}
		}, "review_instructions"},
		{"implementer image whose CLI predates the pin", func(_ *[]string, env *fakePreflightEnvironment) {
			env.imageVersions["claude"] = "2.1.220 (Claude Code)"
		}, "implementer_image"},
		{"reviewer image whose CLI predates the pin", func(_ *[]string, env *fakePreflightEnvironment) {
			env.imageVersions["codex"] = "codex-cli 0.146.0"
		}, "reviewer_image"},
		{"implementer image whose CLI prints no version line", func(_ *[]string, env *fakePreflightEnvironment) {
			env.imageVersions["claude"] = ""
		}, "implementer_image"},
		{"reviewer image whose CLI prints an unparseable version", func(_ *[]string, env *fakePreflightEnvironment) {
			env.imageVersions["codex"] = "0.162.1"
		}, "reviewer_image"},
		{"unsupported reviewer CLI or model", func(_ *[]string, env *fakePreflightEnvironment) {
			env.imageErrors["codex"] = errors.New("unsupported")
		}, "reviewer_image"},
		{"a reviewer agent whose model is no single argument", func(_ *[]string, env *fakePreflightEnvironment) {
			env.reviewModel = "model,readonly"
		}, "review_configuration"},
		{"missing topic key", func(_ *[]string, env *fakePreflightEnvironment) {
			env.topicError = errors.New("missing")
		}, "topic_key"},
		{"unavailable build egress", func(args *[]string, _ *fakePreflightEnvironment) {
			*args = append(*args, "-build-proxy", "https://proxy.example.test")
		}, "build_egress_configuration"},
		{"profile review mismatch", func(_ *[]string, env *fakePreflightEnvironment) {
			env.database.ReviewError = errors.New("mismatch")
		}, "review_configuration"},
		{"invalid exporter image", func(_ *[]string, env *fakePreflightEnvironment) {
			env.imageErrors["exporter"] = errors.New("unsupported")
		}, "exporter_image"},
		{"invalid Claude auth identity", func(_ *[]string, env *fakePreflightEnvironment) {
			env.database.CredentialError = errors.New("lease not declared")
		}, "claude_credentials"},
		{"invalid Claude credential manifest", func(_ *[]string, env *fakePreflightEnvironment) {
			env.authVolumeError = errors.New("invalid setup token")
		}, "claude_credentials"},
		{"invalid Codex auth identity", func(_ *[]string, env *fakePreflightEnvironment) {
			env.database.ReviewCredentialError = errors.New("wrong provider")
		}, "codex_credentials"},
		{"expired Codex credential", func(_ *[]string, env *fakePreflightEnvironment) {
			env.codexError = errors.New("below lifetime floor")
		}, "codex_credentials"},
		{"invalid Codex snapshot", func(_ *[]string, env *fakePreflightEnvironment) {
			env.codexError = errors.New("invalid credential JSON")
		}, "codex_credentials"},
		{"Codex re-enrollment hold", func(_ *[]string, env *fakePreflightEnvironment) {
			env.database.ReviewReenrollmentError = errors.New("needs re-enrollment")
		}, "codex_credentials"},
		{"mismatched Codex auth store", func(_ *[]string, env *fakePreflightEnvironment) {
			env.database.ReviewAuthStoreVolume = "/different/auth.json"
		}, "codex_credentials"},
		{"dirty seed root", func(_ *[]string, env *fakePreflightEnvironment) {
			env.seedError = errors.New("dirty")
		}, "seed_root"},
		{"wrong server URL", func(args *[]string, _ *fakePreflightEnvironment) {
			for i := range *args {
				if (*args)[i] == "-server-url" {
					(*args)[i+1] = "http://127.0.0.1:9999"
				}
			}
		}, "listener_server_url"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			args, environment := preflightFixture(t)
			tt.mutate(&args, environment)
			var stdout bytes.Buffer
			err := runPreflightCommandWithEnvironment(
				t.Context(), args, &stdout, &bytes.Buffer{}, environment,
				time.Date(2026, 8, 17, 12, 0, 0, 0, time.UTC), "2dce6570ee23",
			)
			if !errors.Is(err, errCompositionPreflight) {
				t.Fatalf("error = %v, want composition refusal", err)
			}
			var manifest compositionManifest
			if err := json.Unmarshal(stdout.Bytes(), &manifest); err != nil {
				t.Fatalf("decode manifest: %v", err)
			}
			if checkStatus(manifest, tt.check) != compositionFailed {
				t.Fatalf("%s status = %s, want failed", tt.check, checkStatus(manifest, tt.check))
			}
			if tt.check == "codex_credentials" {
				want := "enroll-codex"
				if tt.name == "expired Codex credential" {
					want = "renew-codex"
				}
				if tt.name == "Codex re-enrollment hold" {
					want = "Recover Expired Reviewer Credentials"
				}
				for _, check := range manifest.Checks {
					if check.Name == tt.check && !strings.Contains(check.Remediation, want) {
						t.Fatalf("wrong recovery hint: %s", check.Remediation)
					}
					if check.Name == tt.check && tt.name == "invalid Codex snapshot" && !strings.Contains(check.Remediation, "codex login") {
						t.Fatal("invalid subscription snapshot lacks the login and enrollment fallback")
					}
					if check.Name == tt.check && tt.name == "expired Codex credential" && !strings.Contains(check.Evidence, "lifetime floor") {
						t.Fatal("expiry condition missing")
					}
					if check.Name == tt.check && tt.name == "Codex re-enrollment hold" && !strings.Contains(check.Evidence, "hold") {
						t.Fatal("hold condition missing")
					}
				}
			}
			for cli, reported := range environment.imageVersions {
				assertVersionMismatch(t, manifest, tt.check, reported, pinnedHarnessBuild(cli))
				other := "reviewer_image"
				if tt.check == "reviewer_image" {
					other = "implementer_image"
				}
				for _, name := range []string{"exporter_image", other} {
					if status := checkStatus(manifest, name); status != compositionPassed {
						t.Fatalf("%s status = %s, want passed", name, status)
					}
				}
				if cli == "claude" && checkStatus(manifest, "shadow_reviewer_image") != "" {
					assertVersionMismatch(t, manifest, "shadow_reviewer_image", reported, pinnedHarnessBuild(cli))
				}
			}
			if tt.name == "unrecorded implementer image" && environment.imageCalls["claude"] != 0 {
				t.Fatalf("unrecorded implementer image executed %d probes", environment.imageCalls["claude"])
			}
			if tt.name == "daemon conflict" || tt.name == "prod with a driver" || tt.name == "prod that does not answer" {
				if environment.repositoryCalls != 0 {
					t.Fatalf("repository authority inspection ran %d times while a daemon could write", environment.repositoryCalls)
				}
				for _, name := range []string{"repository_base", "publication_authority"} {
					if status := checkStatus(manifest, name); status != compositionNotRun {
						t.Fatalf("%s status = %s, want not_run", name, status)
					}
				}
			}
		})
	}
}

func assertVersionMismatch(t *testing.T, manifest compositionManifest, name, reported, pinned string) {
	t.Helper()
	shown := strconv.Quote(reported)
	if reported == "" {
		shown = "no version line"
	}
	for _, check := range manifest.Checks {
		if check.Name != name {
			continue
		}
		if check.Status != compositionFailed || !strings.Contains(check.Evidence, shown) || !strings.Contains(check.Evidence, pinned) {
			t.Fatalf("%s = %s %q; want failed naming %s and %q", name, check.Status, check.Evidence, shown, pinned)
		}
		return
	}
	t.Fatalf("%s check missing", name)
}

func TestPreflightChecksAClaudeReviewerImageAgainstTheClaudeBuild(t *testing.T) {
	t.Parallel()
	args, environment := claudeReviewerPreflightFixture(t)
	environment.imageVersions["claude"] = "2.1.220 (Claude Code)"
	manifest, err := runSourcePreflight(t, args, environment)
	if !errors.Is(err, errCompositionPreflight) {
		t.Fatalf("preflight = %v, want composition refusal", err)
	}
	assertVersionMismatch(t, manifest, "reviewer_image", "2.1.220 (Claude Code)", agentbaseline.ClaudeCodeHarnessBuild)
}

func TestProbeImageToolsReturnsTheVersionLine(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	runtime := filepath.Join(dir, "container")
	execfixture.Write(t, runtime, []byte("#!/bin/sh\nPATH="+dir+"/bin:/usr/bin:/bin\nexport PATH\nshift 6\nexec \"$@\"\n"), 0o700)
	if err := os.Mkdir(filepath.Join(dir, "bin"), 0o700); err != nil {
		t.Fatal(err)
	}
	execfixture.Write(t, filepath.Join(dir, "bin", "codex"), []byte("#!/bin/sh\necho 'warning: no network' >&2\nprintf 'codex-cli 0.162.1\\r\\nsecond line\\n'\n"), 0o700)
	execfixture.Write(t, filepath.Join(dir, "bin", "broken"), []byte("#!/bin/sh\necho 'codex-cli 0.162.1'\nexit 1\n"), 0o700)
	ref := "ghcr.io/x/codex@sha256:" + strings.Repeat("1", 64)

	version, err := probeImageTools(t.Context(), runtime, ref, []string{"sh", "codex"}, "codex")
	if err != nil || version != "codex-cli 0.162.1" {
		t.Fatalf("probe = %q, %v; want the first stdout line", version, err)
	}
	if version, err := probeImageTools(t.Context(), runtime, ref, []string{"sh"}, ""); err != nil || version != "" {
		t.Fatalf("probe without a version tool = %q, %v; want empty", version, err)
	}
	if _, err := probeImageTools(t.Context(), runtime, ref, []string{"sh", "missing-tool"}, "codex"); err == nil {
		t.Fatal("probe passed with a missing tool")
	}
	if _, err := probeImageTools(t.Context(), runtime, ref, []string{"sh", "broken"}, "broken"); err == nil {
		t.Fatal("probe passed when --version exited nonzero")
	}
}

func TestReportedHarnessBuild(t *testing.T) {
	t.Parallel()
	tests := []struct {
		cli, line, want string
		ok              bool
	}{
		{"claude", "2.1.282 (Claude Code)", "claude-code 2.1.282", true},
		{"codex", "codex-cli 0.162.1", "codex-cli 0.162.1", true},
		{"claude", "", "", false},
		{"codex", "", "", false},
		{"claude", "claude-code 2.1.282", "", false},
		{"claude", " (Claude Code)", "", false},
		{"claude", "2.1.282 beta (Claude Code)", "", false},
		{"codex", "0.162.1", "", false},
		{"codex", "codex-cli ", "", false},
		{"codex", "codex-cli 0.162.1 extra", "", false},
		{"codex", "2.1.282 (Claude Code)", "", false},
		{"gemini", "gemini 1.0.0", "", false},
	}
	for _, tt := range tests {
		got, ok := reportedHarnessBuild(tt.cli, tt.line)
		if got != tt.want || ok != tt.ok {
			t.Errorf("reportedHarnessBuild(%q, %q) = %q, %v; want %q, %v", tt.cli, tt.line, got, ok, tt.want, tt.ok)
		}
	}
	for cli, want := range map[string]string{
		"claude": agentbaseline.ClaudeCodeHarnessBuild,
		"codex":  agentbaseline.CodexHarnessBuild,
	} {
		if got := pinnedHarnessBuild(cli); got != want {
			t.Errorf("pinnedHarnessBuild(%q) = %q, want %q", cli, got, want)
		}
		if got, ok := reportedHarnessBuild(cli, pinnedVersionLine(cli)); !ok || got != want {
			t.Errorf("the pinned %s version line parses to %q, %v; want %q", cli, got, ok, want)
		}
	}
}

func TestPreflightRejectsDirtyDaemonBuildIdentity(t *testing.T) {
	t.Parallel()
	args, environment := preflightFixture(t)
	var stdout bytes.Buffer
	err := runPreflightCommandWithEnvironment(
		t.Context(), args, &stdout, &bytes.Buffer{}, environment,
		time.Date(2026, 8, 17, 12, 0, 0, 0, time.UTC), "2dce6570ee23-dirty",
	)
	if !errors.Is(err, errCompositionPreflight) {
		t.Fatalf("error = %v, want composition refusal", err)
	}
	var manifest compositionManifest
	if err := json.Unmarshal(stdout.Bytes(), &manifest); err != nil {
		t.Fatal(err)
	}
	if status := checkStatus(manifest, "daemon_build"); status != compositionFailed {
		t.Fatalf("daemon_build status = %s, want failed", status)
	}
}

func TestPreflightRejectsInvalidBaseBeforeAuthenticatedObservation(t *testing.T) {
	t.Parallel()
	args, environment := preflightFixture(t)
	for i := range args {
		if args[i] == "-base-sha" {
			args[i+1] = strings.Repeat("c", 39)
		}
	}
	var stdout bytes.Buffer
	err := runPreflightCommandWithEnvironment(
		t.Context(), args, &stdout, &bytes.Buffer{}, environment,
		time.Date(2026, 8, 17, 12, 0, 0, 0, time.UTC), "2dce6570ee23",
	)
	if !errors.Is(err, errCompositionPreflight) {
		t.Fatalf("error = %v, want composition refusal", err)
	}
	var manifest compositionManifest
	if err := json.Unmarshal(stdout.Bytes(), &manifest); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"repository_base", "publication_authority"} {
		if status := checkStatus(manifest, name); status != compositionFailed {
			t.Fatalf("%s status = %s, want failed", name, status)
		}
	}
	if environment.repositoryCalls != 0 {
		t.Fatalf("repository authority inspection ran %d times for an invalid base", environment.repositoryCalls)
	}
}

func TestCompositionStatusRegistration(t *testing.T) {
	t.Parallel()
	want := []compositionStatus{compositionPassed, compositionFailed, compositionNotRun}
	if len(AllCompositionStatuses) != len(want) {
		t.Fatalf("statuses = %v, want %v", AllCompositionStatuses, want)
	}
	for i, status := range AllCompositionStatuses {
		if status != want[i] || !status.valid() {
			t.Fatalf("status[%d] = %q, want valid %q", i, status, want[i])
		}
	}
	if compositionStatus("").valid() || compositionStatus("unknown").valid() {
		t.Fatal("invalid composition status passed validation")
	}
}

func TestGitHubRemoteMatchesRepository(t *testing.T) {
	t.Parallel()
	tests := []struct {
		remote string
		want   bool
	}{
		{"git@github.com:owner/repo.git", true},
		{"git@studio.github.com:owner/repo.git", true},
		{"https://github.com/owner/repo.git", true},
		{"ssh://git@github.com/owner/repo", true},
		{"https://user:secret@github.com/owner/repo.git", false},
		{"git@example.com:owner/repo.git", false},
		{"git@github.com:owner/other.git", false},
	}
	for _, tt := range tests {
		t.Run(tt.remote, func(t *testing.T) {
			if got := githubRemoteMatchesRepository(tt.remote, "owner/repo"); got != tt.want {
				t.Fatalf("githubRemoteMatchesRepository(%q) = %t, want %t", tt.remote, got, tt.want)
			}
		})
	}
}

func TestPreflightChecksTheSecondWriterVolume(t *testing.T) {
	t.Parallel()
	const second = "claude-auth-second"
	run := func(t *testing.T, mutate func(*fakePreflightEnvironment), extra ...string) (compositionManifest, *fakePreflightEnvironment, error) {
		t.Helper()
		args, environment := preflightFixture(t)
		environment.secondAuthVolume = second
		if mutate != nil {
			mutate(environment)
		}
		var stdout bytes.Buffer
		err := runPreflightCommandWithEnvironment(
			t.Context(), append(args, extra...), &stdout, &bytes.Buffer{}, environment,
			time.Date(2026, 8, 17, 12, 0, 0, 0, time.UTC), "2dce6570ee23",
		)
		var manifest compositionManifest
		if decodeErr := json.Unmarshal(stdout.Bytes(), &manifest); decodeErr != nil {
			t.Fatalf("decode manifest: %v (preflight: %v)", decodeErr, err)
		}
		return manifest, environment, err
	}
	secondFlags := []string{"-second-auth-identity", "claude-2", "-second-auth-volume", second}

	t.Run("absent", func(t *testing.T) {
		manifest, environment, err := run(t, nil)
		if err != nil {
			t.Fatal(err)
		}
		if status := checkStatus(manifest, secondClaudeCredentialCheck); status != "" ||
			manifest.ClaudeSecondAuthVolume != "" || slices.Contains(environment.authVolumes, second) {
			t.Fatalf("one writer: check %q, manifest volume %q, probed %v", status,
				manifest.ClaudeSecondAuthVolume, environment.authVolumes)
		}
	})
	t.Run("ready", func(t *testing.T) {
		manifest, environment, err := run(t, nil, secondFlags...)
		if err != nil {
			t.Fatal(err)
		}
		if status := checkStatus(manifest, secondClaudeCredentialCheck); status != compositionPassed {
			t.Fatalf("%s = %s, want passed", secondClaudeCredentialCheck, status)
		}
		if manifest.ClaudeSecondAuthVolume != second {
			t.Fatalf("manifest second volume %q", manifest.ClaudeSecondAuthVolume)
		}
		if !slices.Contains(environment.authVolumes, "claude-auth-volume") || !slices.Contains(environment.authVolumes, second) {
			t.Fatalf("probed volumes %v, want both writer volumes", environment.authVolumes)
		}
	})
	for name, mutate := range map[string]func(*fakePreflightEnvironment){
		"missing volume": func(e *fakePreflightEnvironment) {
			e.authVolumeErrors = map[string]error{second: errors.New("no such volume")}
		},
		"no agent on the second identity": func(e *fakePreflightEnvironment) {
			e.secondAuthError = errors.New("the agent tree has no agent on enrollment claude-2/claude_code")
		},
		"agents mount another volume": func(e *fakePreflightEnvironment) {
			e.database.SecondCredentialError = errors.New("agents mount claude-auth-other")
		},
	} {
		t.Run(name, func(t *testing.T) {
			manifest, _, err := run(t, mutate, secondFlags...)
			if !errors.Is(err, errCompositionPreflight) {
				t.Fatalf("error = %v, want composition refusal", err)
			}
			for _, check := range manifest.Checks {
				if check.Name != secondClaudeCredentialCheck {
					continue
				}
				if check.Status != compositionFailed || !strings.Contains(check.Evidence, second) {
					t.Fatalf("%s = %s with evidence %q, want failed naming %s", check.Name, check.Status, check.Evidence, second)
				}
				if status := checkStatus(manifest, "claude_credentials"); status != compositionPassed {
					t.Fatalf("claude_credentials = %s, want the first writer unaffected", status)
				}
				return
			}
			t.Fatalf("manifest lacks %s", secondClaudeCredentialCheck)
		})
	}
	for name, flags := range map[string][]string{
		"identity alone":      {"-second-auth-identity", "claude-2"},
		"volume alone":        {"-second-auth-volume", second},
		"the writer's volume": {"-second-auth-identity", "claude-2", "-second-auth-volume", "claude-auth-volume"},
	} {
		t.Run("flags "+name, func(t *testing.T) {
			args, _ := preflightFixture(t)
			if _, err := parsePreflightConfig(append(args, flags...), io.Discard); err == nil ||
				!strings.Contains(err.Error(), "-second-auth-volume") {
				t.Fatalf("parse = %v, want a second-writer flag refusal", err)
			}
		})
	}
}

func TestProductionPreflightResolvesTheAdoptedSecondWriter(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newAuthAdoptFixture(t)
	f.recordSecondWriter(t, adoptSecondVolume)
	if _, _, err := f.run(t, f.secondWriterArgs()); err != nil {
		t.Fatalf("auth adopt: %v", err)
	}
	f.withStore(t, func(st *store.Store) {
		for identity, want := range map[domain.AuthIdentityID]string{
			"claude-second": adoptSecondVolume, "claude-main": adoptClaudeVolume,
		} {
			if volume, err := resolvePreflightSecondWriter(ctx, st, identity); err != nil || volume != want {
				t.Fatalf("%s resolves to %q, %v; want %s", identity, volume, err, want)
			}
		}
		if _, err := resolvePreflightSecondWriter(ctx, st, "claude-absent"); err == nil ||
			!strings.Contains(err.Error(), "second writer enrollment claude-absent/claude_code") {
			t.Fatalf("an identity with no enrollment: %v", err)
		}
	})
	for name, tc := range map[string]struct {
		identity domain.AuthIdentityID
		resolved string
		fails    bool
	}{
		"ready":            {"claude-second", adoptSecondVolume, false},
		"another volume":   {"claude-second", adoptClaudeVolume, true},
		"unknown identity": {"claude-absent", adoptSecondVolume, true},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := preflightConfig{
				DBPath: f.dbPath, SecondAuthIdentityID: tc.identity, SecondAuthVolume: adoptSecondVolume,
			}
			cfg.Agents.SecondAuthVolume = tc.resolved
			inspection := (productionPreflightEnvironment{}).InspectDatabase(ctx, cfg, "")
			if inspection.OpenError != nil {
				t.Fatal(inspection.OpenError)
			}
			if (inspection.SecondCredentialError != nil) != tc.fails {
				t.Fatalf("second credential error = %v, want failure %t", inspection.SecondCredentialError, tc.fails)
			}
		})
	}
}

func TestPreflightManifestExcludesCredentialAndProxySecrets(t *testing.T) {
	t.Parallel()
	args, environment := preflightFixture(t)
	args = append(args, "-build-proxy", "http://operator:do-not-print@proxy.example.test")
	environment.codexError = errors.New("access_token=do-not-print")
	var stdout bytes.Buffer
	_ = runPreflightCommandWithEnvironment(
		t.Context(), args, &stdout, &bytes.Buffer{}, environment,
		time.Date(2026, 8, 17, 12, 0, 0, 0, time.UTC), "2dce6570ee23",
	)
	if strings.Contains(stdout.String(), "do-not-print") || strings.Contains(stdout.String(), "access_token") {
		t.Fatalf("manifest leaked credential material: %s", stdout.String())
	}
}

func TestPreflightDatabaseFailureDoesNotPassDependentChecks(t *testing.T) {
	t.Parallel()
	args, environment := preflightFixture(t)
	environment.database.OpenError = errors.New("unreadable")
	var stdout bytes.Buffer
	_ = runPreflightCommandWithEnvironment(
		t.Context(), args, &stdout, &bytes.Buffer{}, environment,
		time.Date(2026, 8, 17, 12, 0, 0, 0, time.UTC), "2dce6570ee23",
	)
	var manifest compositionManifest
	if err := json.Unmarshal(stdout.Bytes(), &manifest); err != nil {
		t.Fatalf("decode manifest: %v", err)
	}
	for _, name := range []string{
		"trust_profile", "review_configuration", "repository_base", "publication_authority",
		"claude_credentials", "codex_credentials",
	} {
		if status := checkStatus(manifest, name); status != compositionNotRun {
			t.Errorf("%s status = %s, want not_run", name, status)
		}
	}
	if environment.repositoryCalls != 0 {
		t.Fatalf("repository authority inspection ran %d times without an auditable database", environment.repositoryCalls)
	}
}

func TestPreflightRequiresSubmissionID(t *testing.T) {
	t.Parallel()
	args, _ := preflightFixture(t)
	cfg, err := parsePreflightConfig(append(args, "-submission-id", ""), &bytes.Buffer{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := inspectCompositionIdentity(t.Context(), cfg); err == nil ||
		!strings.Contains(err.Error(), "-submission-id is required outside -launch") {
		t.Fatalf("empty submission identity = %v, want the required-identity refusal", err)
	}
}

func preflightFixture(t *testing.T) ([]string, *fakePreflightEnvironment) {
	t.Helper()
	root := t.TempDir()
	stateRoot := "/var/lib/freeside-test/state"
	seedRoot := "/var/lib/freeside-test/seed"
	taskPath, policyPath, publicationPath := writeSubmissionInputs(t, root)
	workUnitPath := filepath.Join(root, "work-unit.json")
	if err := os.WriteFile(workUnitPath, []byte(smallestWorkUnit), 0o600); err != nil {
		t.Fatal(err)
	}
	rigPath := filepath.Join(root, "rig.json")
	rig := daemoncompose.RigHoldOutput{
		Token: strings.Repeat("t", 32),
		Manifest: daemonlock.RigManifest{
			Version:    3,
			Owner:      daemonlock.RigOwner{User: "operator", Host: "studio", PID: 42},
			AcquiredAt: time.Date(2026, 8, 17, 11, 0, 0, 0, time.UTC),
			Resources: daemonlock.RigResources{
				StateRoot: stateRoot, DatabasePath: filepath.Join(stateRoot, "freeside.db"),
				ListenAddress: "127.0.0.1:8677", SeedRoot: seedRoot,
				LeaseRoot: "/var/lib/freeside-test/leases",
			},
			TokenDigest: strings.Repeat("d", 64), AmendmentPublicKey: "test-public-key",
		},
	}
	body, err := json.Marshal(rig)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rigPath, body, 0o600); err != nil {
		t.Fatal(err)
	}
	digest := "sha256:" + strings.Repeat("a", 64)
	reviewDigest := domain.Digest("sha256:" + strings.Repeat("b", 64))
	projectImage, err := domain.NewProjectImage(domain.ProjectImageInput{
		Repository: "owner/repo", RepositoryID: 42, CommitSHA: strings.Repeat("c", 40),
		RecipeDigest: reviewDigest, PreparationCommand: []string{projectimage.PreparationPath},
		BaseImageRef: domain.ImageRef("registry.test/base@" + digest),
		ImageRef:     domain.ImageRef("registry.test/agent@" + digest),
		Environment: &domain.ProjectImageEnvironment{
			PackageJSONSHA256: strings.Repeat("1", 64), PackageLockSHA256: strings.Repeat("2", 64),
			PreparationDigest: projectimage.PreparationDigest(),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	reviewInstructions := filepath.Join(root, "review-instructions.md")
	if err := os.WriteFile(reviewInstructions, []byte("Review the change."), 0o600); err != nil {
		t.Fatal(err)
	}
	reviewInputRoot := filepath.Join(root, "review")
	if err := os.MkdirAll(reviewInputRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	reviewSnapshot := filepath.Join(reviewInputRoot, "auth.json")
	if err := os.WriteFile(reviewSnapshot, []byte(`{"access_token":"test"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	expiresAt := time.Date(2026, 8, 17, 14, 0, 0, 0, time.UTC)
	environment := &fakePreflightEnvironment{
		rig: rig.Manifest, imageErrors: map[string]error{}, imageVersions: map[string]string{}, imageCalls: map[string]int{}, codexExpiresAt: &expiresAt,
		database: databaseInspection{
			SchemaVersion: 81, ExpectedSchemaVersion: 81,
			ProfileDigest: reviewDigest, ProfileRepo: "owner/repo", ProfileRepositoryID: 42,
			ReviewAuthStoreVolume: reviewSnapshot, ReviewRefreshStrategy: domain.RefreshOnDemand,
			ProjectImage: projectImage, ProjectImageFound: true,
			ProjectImages: []domain.ProjectImage{projectImage},
		},
	}
	args := []string{
		"-rig-token-file", rigPath, "-server-url", "http://127.0.0.1:8677",
		"-agent-image", "registry.test/agent@" + digest,
		"-exporter-image", "registry.test/exporter@" + digest,
		"-review-image", "registry.test/reviewer@" + digest,
		"-repo", "owner/repo", "-repository-checkout", root,
		"-repository-id", "42", "-base-ref", "main",
		"-base-sha", strings.Repeat("c", 40), "-approved-recipe", string(reviewDigest),
		"-agent-tree", root, "-agent-tree-commit", strings.Repeat("e", 40),
		"-auth-volume", "claude-auth-volume",
		"-review-input-root", reviewInputRoot,
		"-review-auth-mode", "subscription",
		"-review-auth-snapshot", reviewSnapshot,
		"-review-instructions", reviewInstructions,
		"-publication-state-dir", filepath.Join(root, "app-state"),
		"-publication-credentials-dir", filepath.Join(root, "app-creds"),
		"-task", taskPath, "-policy", policyPath, "-publication", publicationPath,
		"-work-unit", workUnitPath, "-submission-id", "preflight-test",
		"-project", "project-test", "-allowed-paths", "daemon/**",
	}
	return args, environment
}

func TestPreflightImageFailureNamesTheFix(t *testing.T) {
	t.Parallel()
	const ref = "127.0.0.1:5005/freeside-exporter@sha256:" +
		"ce4eeb61a8b204a4faf3bdd34ed4c96680846ca64aec2842e4855af6a240b7cc"
	tests := map[string]struct {
		mutate       func(*fakePreflightEnvironment)
		wantEvidence string
		wantFix      []string
	}{
		"not in the store": {
			func(env *fakePreflightEnvironment) { env.imageMissing = map[string]bool{"exporter": true} },
			"exporter image " + ref + " is not in the local container store",
			[]string{"container image pull --scheme http " + ref, "Reseed A Pinned Image That Stopped Resolving"},
		},
		"failed tool probe": {
			func(env *fakePreflightEnvironment) { env.imageErrors["exporter"] = errors.New("missing tool") },
			"exporter image digest or required executable capabilities are stale",
			[]string{"rebuild and re-pin the exporter image"},
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			args, environment := preflightFixture(t)
			for i := range args {
				if args[i] == "-exporter-image" {
					args[i+1] = ref
				}
			}
			tt.mutate(environment)
			var stdout bytes.Buffer
			err := runPreflightCommandWithEnvironment(
				t.Context(), args, &stdout, &bytes.Buffer{}, environment,
				time.Date(2026, 8, 17, 12, 0, 0, 0, time.UTC), "2dce6570ee23",
			)
			if !errors.Is(err, errCompositionPreflight) {
				t.Fatalf("error = %v, want composition refusal", err)
			}
			var manifest compositionManifest
			if err := json.Unmarshal(stdout.Bytes(), &manifest); err != nil {
				t.Fatalf("decode manifest: %v", err)
			}
			index := slices.IndexFunc(manifest.Checks, func(c compositionCheck) bool { return c.Name == "exporter_image" })
			if index < 0 {
				t.Fatal("no exporter_image check")
			}
			check := manifest.Checks[index]
			if check.Status != compositionFailed || check.Evidence != tt.wantEvidence {
				t.Fatalf("exporter_image = %+v, want failed with evidence %q", check, tt.wantEvidence)
			}
			for _, want := range tt.wantFix {
				if !strings.Contains(check.Remediation, want) {
					t.Fatalf("remediation %q lacks %q", check.Remediation, want)
				}
			}
		})
	}
}

func checkStatus(manifest compositionManifest, name string) compositionStatus {
	for _, check := range manifest.Checks {
		if check.Name == name {
			return check.Status
		}
	}
	return ""
}

func TestPreflightRefusesProdAppDirectoriesWithoutAuthority(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, state, credentials string)
		want  string
	}{
		{"no credentials", func(*testing.T, string, string) {}, "no usable GitHub App credentials"},
		{"credentials without matching authority", func(t *testing.T, state, credentials string) {
			t.Helper()
			keystore, err := openTestKeystore(t, state, credentials)
			if err != nil {
				t.Fatal(err)
			}
			if err := keystore.SaveApp(publish.AppCredentials{
				Owner: "example", OwnerID: 42, Visibility: publish.AppVisibilityPublic,
				AppID: 91, Name: "Freeside Example", Slug: "freeside-example",
				ClientID: "Iv1.example", Key: setupTestKey(t),
			}); err != nil {
				t.Fatal(err)
			}
			authority, err := openTestAuthorityStore(t, state)
			if err != nil {
				t.Fatal(err)
			}
			if err := authority.InitializeDocument(t.Context()); err != nil {
				t.Fatal(err)
			}
		}, "registration 91 has no authority entry"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			state, credentials := prodAppDirs(t, t.TempDir())
			tc.setup(t, state, credentials)
			inspection := inspectRepositoryAuthority(t.Context(), preflightConfig{
				PublicationStateDir: state, PublicationCredentialsDir: credentials, RepositoryID: 7,
			}, time.Now())
			if inspection.AuthorityError == nil || !strings.Contains(inspection.AuthorityError.Error(), tc.want) {
				t.Fatalf("AuthorityError = %v, want %q", inspection.AuthorityError, tc.want)
			}
		})
	}
}

func mustRoutedReviewProvider(client domain.HarnessClientKind) ward.RoutedReviewProvider {
	provider, ok := ward.LookupRoutedReviewProvider(client)
	if !ok {
		panic("no routed review provider for " + string(client))
	}
	return provider
}

func claudeReviewerPreflightFixture(t *testing.T) ([]string, *fakePreflightEnvironment) {
	t.Helper()
	args, environment := preflightFixture(t)
	environment.reviewHarness = domain.HarnessClientClaudeCode
	environment.reviewModel = "claude-review-fixture"
	var inputRoot string
	for i := range args {
		if args[i] == "-review-input-root" {
			inputRoot = args[i+1]
		}
	}
	token := filepath.Join(inputRoot, "claude-review-token")
	if err := os.WriteFile(token, []byte("fixture-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	for i := range args {
		switch args[i] {
		case "-review-auth-mode":
			args[i+1] = string(runnerio.CodexAuthSetupToken)
		case "-review-auth-snapshot":
			args[i+1] = token
		}
	}
	return args, environment
}

func TestPreflightCoversAClaudeReviewer(t *testing.T) {
	t.Parallel()
	args, environment := claudeReviewerPreflightFixture(t)
	manifest, err := runSourcePreflight(t, args, environment)
	if err != nil {
		t.Fatalf("preflight = %v; checks %+v", err, manifest.Checks)
	}
	if checkStatus(manifest, claudeReviewCredentialCheck) != compositionPassed ||
		checkStatus(manifest, "codex_credentials") != "" || environment.codexCalls != 0 {
		t.Fatalf("credential checks = %+v, codex probes %d", manifest.Checks, environment.codexCalls)
	}
	if environment.imageCalls["claude"] != 2 || environment.imageCalls["codex"] != 0 ||
		checkStatus(manifest, "reviewer_image") != compositionPassed {
		t.Fatalf("image probes = %v; checks %+v", environment.imageCalls, manifest.Checks)
	}
}

func TestPreflightRefusesAClaudeReviewerCredential(t *testing.T) {
	t.Parallel()
	for name, arrange := range map[string]func(*testing.T, []string, *fakePreflightEnvironment){
		"review identity is not a leased Claude identity": func(_ *testing.T, _ []string, e *fakePreflightEnvironment) {
			e.database.ReviewCredentialError = errors.New("identity is not a lease-enabled Claude identity")
		},
		"setup-token snapshot is absent": func(t *testing.T, args []string, _ *fakePreflightEnvironment) {
			for i := range args {
				if args[i] == "-review-auth-snapshot" {
					if err := os.Remove(args[i+1]); err != nil {
						t.Fatal(err)
					}
				}
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			args, environment := claudeReviewerPreflightFixture(t)
			arrange(t, args, environment)
			manifest, err := runSourcePreflight(t, args, environment)
			if !errors.Is(err, errCompositionPreflight) ||
				checkStatus(manifest, claudeReviewCredentialCheck) != compositionFailed {
				t.Fatalf("preflight = %v; checks %+v", err, manifest.Checks)
			}
		})
	}
}

func TestPreflightRefusesAnUnknownReviewAuthMode(t *testing.T) {
	t.Parallel()
	args, _ := preflightFixture(t)
	const pasted = "sk-ant-oat01-fixture"
	for i := range args {
		if args[i] == "-review-auth-mode" {
			args[i+1] = pasted
		}
	}
	_, err := parsePreflightConfig(args, &bytes.Buffer{})
	if err == nil || strings.Contains(err.Error(), pasted) {
		t.Fatalf("parse = %v, want a refusal that does not echo the value", err)
	}
}

func TestPreflightRejectsAClaudeReviewCredentialAsReviewInstructions(t *testing.T) {
	t.Parallel()
	args, environment := claudeReviewerPreflightFixture(t)
	var token string
	for i := range args {
		if args[i] == "-review-auth-snapshot" {
			token = args[i+1]
		}
	}
	for i := range args {
		if args[i] == "-review-instructions" {
			args[i+1] = token
		}
	}
	manifest, err := runSourcePreflight(t, args, environment)
	if !errors.Is(err, errCompositionPreflight) ||
		checkStatus(manifest, "review_instructions") != compositionFailed {
		t.Fatalf("preflight = %v; checks %+v", err, manifest.Checks)
	}
}

func TestPreflightNamesAMarkedGeneration(t *testing.T) {
	t.Parallel()
	for _, role := range []domain.RoleName{domain.RoleImplementer, domain.RoleReviewer, domain.RoleShadowReviewer} {
		t.Run(string(role), func(t *testing.T) {
			t.Parallel()
			args, environment := preflightFixture(t)
			mark := domain.GenerationIntegrityMark{
				EnrollmentID: "marked/claude_code", Ordinal: 3,
				Finding: domain.CredentialIntegrityCorruption,
			}
			environment.agentsError = &daemoncompose.RoleAdmissionError{Role: role, Err: errors.Join(
				engine.ErrAgentNotAdmissible, &domain.GenerationIntegrityMarkedError{Mark: mark})}
			manifest, err := runSourcePreflight(t, args, environment)
			if !errors.Is(err, errCompositionPreflight) {
				t.Fatalf("preflight = %v", err)
			}
			for _, check := range manifest.Checks {
				if check.Name != "agent_selection" {
					continue
				}
				if check.Status != compositionFailed || check.Remediation != agentSelectionMarkedFix(mark.EnrollmentID) ||
					check.Remediation == agentSelectionUnresolvedFix {
					t.Fatalf("marked selection = %+v", check)
				}
				for _, want := range []string{string(role), string(mark.EnrollmentID), "generation 3", string(mark.Finding)} {
					if !strings.Contains(check.Evidence, want) {
						t.Fatalf("evidence %q lacks %q", check.Evidence, want)
					}
				}
				return
			}
			t.Fatal("manifest has no agent_selection check")
		})
	}
}

func TestPreflightNamesAReviewProviderMismatch(t *testing.T) {
	t.Parallel()
	for name, mismatch := range map[string]*daemoncompose.ReviewProviderMismatch{
		"no routed provider": {Harness: "gemini_cli"},
		"auth mode":          {Harness: domain.HarnessClientClaudeCode, AuthMode: runnerio.CodexAuthSubscription},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			args, environment := preflightFixture(t)
			environment.agentsError = &daemoncompose.RoleAdmissionError{Role: domain.RoleReviewer, Err: mismatch}
			manifest, err := runSourcePreflight(t, args, environment)
			if !errors.Is(err, errCompositionPreflight) {
				t.Fatalf("preflight = %v", err)
			}
			for _, check := range manifest.Checks {
				if check.Name == "agent_selection" {
					if check.Status != compositionFailed || check.Evidence != mismatch.Error() {
						t.Fatalf("agent selection = %+v", check)
					}
					return
				}
			}
			t.Fatal("manifest has no agent_selection check")
		})
	}
}

func TestProductionPreflightDatabaseChecksAClaudeReviewIdentity(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		identity *domain.AuthIdentity
		ok       bool
	}{
		"leased Claude identity": {&domain.AuthIdentity{
			ID: "review", Provider: "claude", AuthStoreMutationLease: true, Enabled: true,
			Interim: domain.InterimClientFacts{AuthStoreVolume: "claude-review-auth", RefreshStrategy: domain.RefreshOnDemand},
		}, true},
		"Codex identity": {&domain.AuthIdentity{
			ID: "review", Provider: "openai", AuthStoreMutationLease: true, Enabled: true,
			Interim: domain.InterimClientFacts{
				AuthStoreVolume: "/private/auth.json", RefreshStrategy: domain.RefreshOnDemand,
				SupportsReadOnlyAuthSnapshot: true,
			},
		}, false},
		"unleased Claude identity": {&domain.AuthIdentity{
			ID: "review", Provider: "claude", Enabled: true,
			Interim: domain.InterimClientFacts{AuthStoreVolume: "claude-review-auth", RefreshStrategy: domain.RefreshOnDemand},
		}, false},
		"missing identity": {nil, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			dbPath := filepath.Join(t.TempDir(), "freeside.db")
			st := storetest.Open(t, dbPath, store.Options{})
			if tc.identity != nil {
				if err := st.Write(ctx, func(tx *store.WriteTx) error {
					return tx.RecordAuthIdentity(ctx, *tc.identity, time.Now().UTC())
				}); err != nil {
					t.Fatal(err)
				}
			}
			if err := st.Close(); err != nil {
				t.Fatal(err)
			}
			inspection := (productionPreflightEnvironment{}).InspectDatabase(ctx, preflightConfig{
				DBPath: dbPath, Repo: "owner/repo", RepositoryID: 42,
				ApprovedRecipe: domain.Digest("sha256:" + strings.Repeat("7", 64)),
				ReviewAuthMode: runnerio.CodexAuthSetupToken,
				Agents:         preflightAgentSelection{ReviewAuthIdentityID: "review"},
			}, domain.Digest("sha256:"+strings.Repeat("8", 64)))
			if inspection.OpenError != nil || inspection.ShadowReviewError != nil {
				t.Fatalf("inspection stopped early: %+v", inspection)
			}
			if (inspection.ReviewCredentialError == nil) != tc.ok {
				t.Fatalf("review credential error = %v, want ok=%t", inspection.ReviewCredentialError, tc.ok)
			}
		})
	}
}

func TestPreflightKeepsAnUninterpretableInputOutOfTheManifest(t *testing.T) {
	t.Parallel()
	args, env := preflightFixture(t)
	args = append(args, "-work-unit", declaredWorkUnit(t), "-submission-id", "source")
	cfg, err := parsePreflightConfig(args, &bytes.Buffer{})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfg.PublicationPath, []byte(`{"source_issue": "do-not-echo`), 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout bytes.Buffer
	err = runPreflightCommandWithEnvironment(t.Context(), args, &stdout, &bytes.Buffer{}, env,
		time.Date(2026, 8, 17, 12, 0, 0, 0, time.UTC), "2dce6570ee23")
	if !errors.Is(err, errCompositionPreflight) {
		t.Fatalf("preflight = %v, want composition refusal", err)
	}
	var manifest compositionManifest
	if err := json.Unmarshal(stdout.Bytes(), &manifest); err != nil {
		t.Fatal(err)
	}
	check := sourceIdentityCheck(t, manifest)
	if check.Status != compositionFailed || check.Evidence != "submission inputs could not be interpreted canonically" {
		t.Fatalf("identity check = %+v, want the generic refusal", check)
	}
	if strings.Contains(stdout.String(), "do-not-echo") {
		t.Fatalf("manifest repeats submitted bytes: %s", stdout.String())
	}
}

func TestPreflightLeavesTheReviewerImageUnprobedWithoutAResolvedLine(t *testing.T) {
	t.Parallel()
	args, environment := preflightFixture(t)
	environment.agentsError = &daemoncompose.RoleAdmissionError{Role: domain.RoleReviewer, Err: engine.ErrAgentNotAdmissible}
	manifest, err := runSourcePreflight(t, args, environment)
	if !errors.Is(err, errCompositionPreflight) {
		t.Fatalf("preflight = %v, want composition refusal", err)
	}
	if status := checkStatus(manifest, "reviewer_image"); status != compositionNotRun {
		t.Fatalf("reviewer_image = %s, want not_run", status)
	}
}

func TestProbeImageToolsReadsTheVersionFromStdoutAlone(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	runtime := filepath.Join(dir, "container")
	execfixture.Write(t, runtime, []byte("#!/bin/sh\necho 'WARNING: image platform does not match' >&2\nPATH="+dir+"/bin:/usr/bin:/bin\nexport PATH\nshift 6\nexec \"$@\"\n"), 0o700)
	if err := os.Mkdir(filepath.Join(dir, "bin"), 0o700); err != nil {
		t.Fatal(err)
	}
	execfixture.Write(t, filepath.Join(dir, "bin", "codex"), []byte("#!/bin/sh\nsleep 0.2\necho 'codex-cli 0.162.1'\n"), 0o700)
	ref := "ghcr.io/x/codex@sha256:" + strings.Repeat("1", 64)
	version, err := probeImageTools(t.Context(), runtime, ref, []string{"sh", "codex"}, "codex")
	if err != nil || version != "codex-cli 0.162.1" {
		t.Fatalf("probe = %q, %v; want the CLI's stdout line, not the runtime's warning", version, err)
	}
}

func TestAcquireAppAuthorityNamesWhoLikelyHoldsIt(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	held, err := acquireAppAuthority(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = held.Close() })
	_, err = acquireAppAuthority(stateDir)
	if !errors.Is(err, publish.ErrAuthorityWriterLockHeld) ||
		!strings.Contains(err.Error(), "an executing prod or a deputy run") ||
		!strings.Contains(err.Error(), "freesided execution pause") {
		t.Fatalf("second acquire = %v, want the held lock naming prod and the deputy", err)
	}
}

func TestSecondWriterCredentialsWaitForShadowApproval(t *testing.T) {
	t.Parallel()
	manifest := compositionManifest{Status: compositionPassed, Checks: []compositionCheck{{Name: secondClaudeCredentialCheck}}}
	cfg := preflightConfig{DBPath: "/db", SecondAuthIdentityID: "claude-second", SecondAuthVolume: "vol"}
	cfg.Agents.SecondAuthError = errors.New("unresolved")
	evaluateSecondClaudeCredentials(t.Context(), &manifest, cfg, nil, databaseInspection{}, true, nil)
	if status := checkStatus(manifest, secondClaudeCredentialCheck); status != compositionNotRun {
		t.Fatalf("%s = %s, want not_run before shadow approval", secondClaudeCredentialCheck, status)
	}
}

func TestProductionPreflightDatabaseChecksTheWriterVolumeTheLineupResolves(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		resolved string
		ok       bool
	}{
		"lineup mounts the configured volume": {"claude-writer-auth", true},
		"lineup mounts another volume":        {"claude-other-auth", false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			dbPath := filepath.Join(t.TempDir(), "freeside.db")
			st := storetest.Open(t, dbPath, store.Options{})
			if err := st.Write(ctx, func(tx *store.WriteTx) error {
				return tx.RecordAuthIdentity(ctx, domain.AuthIdentity{
					ID: "writer", Provider: "claude", AuthStoreMutationLease: true, Enabled: true,
					Interim: domain.InterimClientFacts{AuthStoreVolume: "claude-interim-auth", RefreshStrategy: domain.RefreshOnDemand},
				}, time.Now().UTC())
			}); err != nil {
				t.Fatal(err)
			}
			if err := st.Close(); err != nil {
				t.Fatal(err)
			}
			inspection := (productionPreflightEnvironment{}).InspectDatabase(ctx, preflightConfig{
				DBPath: dbPath, Repo: "owner/repo", RepositoryID: 42,
				ApprovedRecipe: domain.Digest("sha256:" + strings.Repeat("7", 64)),
				ReviewAuthMode: runnerio.CodexAuthAPIKey,
				AuthVolume:     "claude-writer-auth",
				Agents:         preflightAgentSelection{AuthIdentityID: "writer", AuthVolume: tc.resolved},
			}, domain.Digest("sha256:"+strings.Repeat("8", 64)))
			if inspection.OpenError != nil || inspection.ShadowReviewError != nil {
				t.Fatalf("inspection stopped early: %+v", inspection)
			}
			if (inspection.CredentialError == nil) != tc.ok {
				t.Fatalf("credential error = %v, want ok=%t", inspection.CredentialError, tc.ok)
			}
			if inspection.ReviewCredentialError != nil {
				t.Fatalf("an API-key reviewer has no identity to inspect: %v", inspection.ReviewCredentialError)
			}
		})
	}
}

func TestProductionPreflightRefusesAMarkedSecondWriter(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newAuthAdoptFixture(t)
	f.recordSecondWriter(t, adoptSecondVolume)
	if _, _, err := f.run(t, f.secondWriterArgs()); err != nil {
		t.Fatalf("auth adopt: %v", err)
	}
	f.withStore(t, func(st *store.Store) {
		if err := st.WriteInternal(ctx, func(tx *store.InternalTx) error {
			generation, err := tx.CurrentEnrollmentGeneration(ctx, "claude-second/claude_code")
			if err != nil {
				return err
			}
			_, err = tx.RecordGenerationIntegrityMark(ctx, domain.GenerationIntegrityMark{
				EnrollmentID: generation.EnrollmentID, Ordinal: generation.Ordinal,
				Finding: domain.CredentialIntegrityCorruption, ObservedAt: time.Now().UTC(),
			})
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if volume, err := resolvePreflightSecondWriter(ctx, st, "claude-second"); err == nil {
			t.Fatalf("a marked second writer resolves to %q, want a refusal", volume)
		}
	})
}

func TestPreflightRefusesWriterRolesOnTwoCredentialVolumes(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newAuthAdoptFixture(t)
	f.recordSecondWriter(t, adoptSecondVolume)
	_, patch, err := f.run(t, f.secondWriterArgs())
	if err != nil {
		t.Fatalf("auth adopt: %v", err)
	}
	tree := loadAdoptedPatch(t, patch)
	moved := false
	for i, line := range tree.Lineup {
		if line.Key == string(domain.RoleRemediator) {
			tree.Lineup[i].Selection.Names.Enrollment = "claude-second/claude_code"
			moved = true
		}
	}
	if !moved {
		t.Fatalf("lineup has no remediator line: %+v", tree.Lineup)
	}
	revision, err := treeRevision(tree)
	if err != nil {
		t.Fatal(err)
	}
	f.withStore(t, func(st *store.Store) {
		_, err := resolvePreflightAgents(ctx, st, tree, revision, runnerio.CodexAuthSubscription, false, time.Now().UTC())
		var admission *daemoncompose.RoleAdmissionError
		if !errors.As(err, &admission) || admission.Role != domain.RoleRemediator ||
			!strings.Contains(err.Error(), "another credential volume") {
			t.Fatalf("writer roles on two volumes = %v, want the remediator refused", err)
		}
	})
}

func TestPreflightResolvesEachWriterThroughItsLaunchAdapter(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newAuthAdoptFixture(t)
	_, patch, err := f.run(t, f.args())
	if err != nil {
		t.Fatalf("auth adopt: %v", err)
	}
	tree := loadAdoptedPatch(t, patch)
	for i, line := range tree.Lineup {
		if line.Key == string(domain.RoleRemediator) {
			tree.Lineup[i].Selection.Names.Effort = "unsent"
		}
	}
	revision, err := treeRevision(tree)
	if err != nil {
		t.Fatal(err)
	}
	f.withStore(t, func(st *store.Store) {
		_, err := resolvePreflightAgents(ctx, st, tree, revision, runnerio.CodexAuthSubscription, false, time.Now().UTC())
		var admission *daemoncompose.RoleAdmissionError
		if !errors.As(err, &admission) || admission.Role != domain.RoleRemediator ||
			!strings.Contains(err.Error(), "covers the stage launch") {
			t.Fatalf("a remediator effort no launch adapter sends = %v, want the remediator refused", err)
		}
	})
}

func TestPreflightResolvesTheShadowReviewerOnlyWhileItsArmIsOn(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newAuthAdoptFixture(t)
	_, patch, err := f.run(t, f.args())
	if err != nil {
		t.Fatalf("auth adopt: %v", err)
	}
	tree := loadAdoptedPatch(t, patch)
	if slices.ContainsFunc(tree.Lineup, func(line agenttree.LineupLine) bool {
		return line.Key == string(domain.RoleShadowReviewer)
	}) {
		t.Fatalf("the adopted lineup carries a shadow reviewer line: %+v", tree.Lineup)
	}
	revision, err := treeRevision(tree)
	if err != nil {
		t.Fatal(err)
	}
	f.withStore(t, func(st *store.Store) {
		now := time.Now().UTC()
		if _, err := resolvePreflightAgents(ctx, st, tree, revision, runnerio.CodexAuthSubscription, false, now); err != nil {
			t.Fatalf("no shadow arm, no shadow line = %v, want resolved", err)
		}
		if _, err := resolvePreflightAgents(ctx, st, tree, revision, runnerio.CodexAuthSubscription, true, now); err == nil {
			t.Fatal("a shadow arm with no shadow line resolved, want a refusal")
		}
	})
}

func TestPreflightResolvesMixedCodexImplementerAndClaudeWritersSeparately(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newAuthAdoptFixture(t)
	_, patch, err := f.run(t, f.args())
	if err != nil {
		t.Fatalf("auth adopt: %v", err)
	}
	tree := loadAdoptedPatch(t, patch)
	var codexEnrollment string
	for _, line := range tree.Lineup {
		if line.Key == string(domain.RoleReviewer) {
			codexEnrollment = line.Selection.Names.Enrollment
		}
	}
	if codexEnrollment == "" {
		t.Fatal("adopted tree has no Codex reviewer enrollment")
	}
	codexWriterAdapter, err := agentbaseline.CodexImplementationAdapter()
	if err != nil {
		t.Fatal(err)
	}
	tree.Adapters = append(tree.Adapters, agenttree.Adapter{
		Name: agentbaseline.CodexImplementationAdapterName, Fragment: codexWriterAdapter,
	})
	for i := range tree.Lineup {
		if tree.Lineup[i].Key == string(domain.RoleImplementer) {
			tree.Lineup[i].Selection.Names = domain.AgentSelectionNames{
				Enrollment: codexEnrollment, Model: "gpt-5.6-sol", Effort: string(domain.EffortHigh),
			}
		}
	}
	revision, err := treeRevision(tree)
	if err != nil {
		t.Fatal(err)
	}
	f.withStore(t, func(st *store.Store) {
		now := time.Now().UTC()
		got, err := resolvePreflightAgents(ctx, st, tree, revision, runnerio.CodexAuthSubscription, false, now)
		if err != nil {
			t.Fatalf("resolvePreflightAgents(mixed) = %v", err)
		}
		if got.CodexWriterIdentityID == "" || got.AuthIdentityID == "" || got.CodexWriterIdentityID == got.AuthIdentityID {
			t.Fatalf("mixed preflight selection did not separate Codex and Claude writers: %+v", got)
		}
		if got.CodexWriterAuthVolume == "" || got.AuthVolume == "" || got.CodexWriterAuthVolume == got.AuthVolume {
			t.Fatalf("mixed preflight volumes collided: codex=%q claude=%q", got.CodexWriterAuthVolume, got.AuthVolume)
		}

		badTree := tree
		badTree.Lineup = slices.Clone(tree.Lineup)
		for i := range badTree.Lineup {
			if badTree.Lineup[i].Key == string(domain.RoleSpecifier) {
				badTree.Lineup[i].Selection.Names = domain.AgentSelectionNames{
					Enrollment: codexEnrollment, Model: "gpt-5.6-sol", Effort: string(domain.EffortHigh),
				}
			}
		}
		badRev, err := treeRevision(badTree)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := resolvePreflightAgents(ctx, st, badTree, badRev, runnerio.CodexAuthSubscription, false, now); err == nil {
			t.Fatal("resolvePreflightAgents accepted a Codex specifier, want refusal")
		}
	})
}

func TestPreflightEvaluatesCodexWriterCredentialsAndForbidsAliasedInstructions(t *testing.T) {
	t.Parallel()
	args, environment := claudeReviewerPreflightFixture(t)
	var inputRoot string
	for i := range args {
		if args[i] == "-review-input-root" {
			inputRoot = args[i+1]
		}
	}
	codexWriterAuth := filepath.Join(inputRoot, "codex-writer-auth.json")
	if err := os.WriteFile(codexWriterAuth, []byte(`{"tokens":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	environment.codexWriterIdentityID = "codex-writer-1"
	environment.codexWriterAuthVolume = codexWriterAuth

	manifest, err := runSourcePreflight(t, args, environment)
	if err != nil {
		t.Fatalf("composePreflight(mixed Codex implementer) = %v; checks %+v", err, manifest.Checks)
	}
	if checkStatus(manifest, codexWriterCredentialCheck) != compositionPassed {
		t.Fatalf("%s = %q, want passed; checks %+v",
			codexWriterCredentialCheck, checkStatus(manifest, codexWriterCredentialCheck), manifest.Checks)
	}

	aliasedArgs := slices.Clone(args)
	for i := range aliasedArgs {
		if aliasedArgs[i] == "-review-instructions" {
			aliasedArgs[i+1] = codexWriterAuth
		}
	}
	aliasedManifest, err := runSourcePreflight(t, aliasedArgs, environment)
	if !errors.Is(err, errCompositionPreflight) ||
		checkStatus(aliasedManifest, "review_instructions") != compositionFailed {
		t.Fatalf("aliased Codex writer auth preflight = %v; checks %+v", err, aliasedManifest.Checks)
	}
}

func TestPreflightCoversACordonedCodexReviewer(t *testing.T) {
	t.Parallel()
	preflightWith := func(pin ...string) (compositionManifest, *fakePreflightEnvironment, error) {
		args, environment := preflightFixture(t)
		manifest, err := runSourcePreflight(t, append(args, pin...), environment)
		return manifest, environment, err
	}
	cli := filepath.Join(t.TempDir(), "codex")
	execfixture.Write(t, cli, []byte("pinned codex"), 0o700)
	sum := strings.TrimPrefix(contentaddr.Sum([]byte("pinned codex")), "sha256:")

	warded, _, err := preflightWith()
	if err != nil {
		t.Fatalf("warded preflight = %v; checks %+v", err, warded.Checks)
	}
	native, environment, err := preflightWith("-cordon-codex-cli", cli, "-cordon-codex-cli-sha256", sum)
	if err != nil {
		t.Fatalf("native preflight = %v; checks %+v", err, native.Checks)
	}
	if environment.imageCalls["codex"] != 0 || checkStatus(native, "reviewer_image") != compositionNotRun ||
		checkStatus(native, nativeReviewerCLICheck) != compositionPassed ||
		checkStatus(native, "codex_credentials") != compositionPassed {
		t.Fatalf("image probes = %v; checks %+v", environment.imageCalls, native.Checks)
	}
	if native.ReviewConfigurationDigest == warded.ReviewConfigurationDigest {
		t.Fatal("the cordoned reviewer reports the container reviewer's digest, so one approval covers both")
	}
	if checkStatus(warded, nativeReviewerCLICheck) != "" {
		t.Fatalf("checks %+v, want no CLI check for a container reviewer", warded.Checks)
	}

	stale, _, err := preflightWith("-cordon-codex-cli", cli, "-cordon-codex-cli-sha256", strings.Repeat("0", 64))
	if !errors.Is(err, errCompositionPreflight) || checkStatus(stale, nativeReviewerCLICheck) != compositionFailed {
		t.Fatalf("preflight on another build = %v; checks %+v", err, stale.Checks)
	}
	inert := filepath.Join(t.TempDir(), "codex")
	if err := os.WriteFile(inert, []byte("pinned codex"), 0o600); err != nil {
		t.Fatal(err)
	}
	refused, _, err := preflightWith("-cordon-codex-cli", inert, "-cordon-codex-cli-sha256", sum)
	if !errors.Is(err, errCompositionPreflight) || checkStatus(refused, nativeReviewerCLICheck) != compositionFailed {
		t.Fatalf("preflight on a file nothing can run = %v; checks %+v", err, refused.Checks)
	}
	args, unpinned := preflightFixture(t)
	var report bytes.Buffer
	if err := runPreflightCommandWithEnvironment(t.Context(), append(args, "-cordon-codex-cli", cli),
		&report, &bytes.Buffer{}, unpinned, time.Now(), "2dce6570ee23",
	); err == nil || errors.Is(err, errCompositionPreflight) || report.Len() != 0 {
		t.Fatalf("preflight with no digest = %v, report %q; want its flags refused before any check", err, report.String())
	}
}
