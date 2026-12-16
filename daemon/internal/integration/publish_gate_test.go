package integration_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/export"
	"github.com/freeside-ai/freeside/daemon/internal/gitenv"
	"github.com/freeside-ai/freeside/daemon/internal/importer"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/strayrequest"
)

const (
	testRepo   = "freeside-ai/evidence-repo"
	testRecipe = domain.Digest("sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
)

var fixtureTime = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...) //nolint:gosec // G204: test running git over test-owned repos with test-chosen args
	cmd.Env = append(gitenv.Scrubbed(),
		"GIT_CONFIG_GLOBAL="+os.DevNull,
		"GIT_CONFIG_SYSTEM="+os.DevNull,
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=fixture", "GIT_AUTHOR_EMAIL=fixture@test.invalid",
		"GIT_AUTHOR_DATE=1700000000 +0000",
		"GIT_COMMITTER_NAME=fixture", "GIT_COMMITTER_EMAIL=fixture@test.invalid",
		"GIT_COMMITTER_DATE=1700000000 +0000",
		"GIT_CONFIG_COUNT=2",
		"GIT_CONFIG_KEY_0=maintenance.auto", "GIT_CONFIG_VALUE_0=false",
		"GIT_CONFIG_KEY_1=gc.auto", "GIT_CONFIG_VALUE_1=0",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestRunGitIgnoresAmbientGitDir(t *testing.T) {
	fixture := t.TempDir()
	runGit(t, fixture, "init", "-q")
	decoy := t.TempDir()
	runGit(t, decoy, "init", "-q")

	t.Setenv("GIT_DIR", filepath.Join(decoy, ".git"))
	runGit(t, fixture, "config", "freeside.fixture", "target")

	fixtureConfig, err := os.ReadFile(filepath.Join(fixture, ".git", "config")) //nolint:gosec // G304: fixed config path under a test-owned temp repository
	if err != nil {
		t.Fatal(err)
	}
	decoyConfig, err := os.ReadFile(filepath.Join(decoy, ".git", "config")) //nolint:gosec // G304: fixed config path under a test-owned temp repository
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(fixtureConfig), "fixture = target") {
		t.Error("fixture command did not update its target repository")
	}
	if strings.Contains(string(decoyConfig), "fixture = target") {
		t.Error("fixture command inherited hostile GIT_DIR and updated the decoy repository")
	}
}

func writeFile(t *testing.T, root, rel, content string) {
	t.Helper()
	full := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func importControlPlaneCandidate(t *testing.T) (headSHA string, findings []importer.Finding) {
	t.Helper()
	base := t.TempDir()
	runGit(t, base, "init", "-q")
	writeFile(t, base, "README.md", "hi\n")
	runGit(t, base, "add", "-A")
	runGit(t, base, "commit", "-q", "-m", "base")
	baseSHA := runGit(t, base, "rev-parse", "HEAD")

	ws := t.TempDir()
	writeFile(t, ws, "README.md", "hi\n")
	writeFile(t, ws, ".github/workflows/ci.yml", "on: push\njobs: {}\n")

	handoff := filepath.Join(t.TempDir(), "handoff")
	if _, err := export.Export(os.DirFS(ws), handoff, export.Options{}); err != nil {
		t.Fatalf("export.Export: %v", err)
	}

	clone := filepath.Join(t.TempDir(), "clone")
	runGit(t, base, "clone", "-q", "--no-hardlinks", ".", clone)

	res, err := importer.Import(context.Background(), handoff, clone, importer.Options{
		BaseSHA:    baseSHA,
		CommitDate: fixtureTime,
	})
	if err != nil {
		t.Fatalf("importer.Import: %v", err)
	}
	if res.CommitSHA == "" {
		t.Fatal("control-plane import withheld the commit; expected a policy-only finding")
	}
	var sawControlPlane bool
	for _, f := range res.Findings {
		if f.Kind == importer.FindingAutomationControlPath {
			sawControlPlane = true
		}
	}
	if !sawControlPlane {
		t.Fatalf("import produced no automation-control finding: %+v", res.Findings)
	}
	return res.CommitSHA, res.Findings
}

func conformantTrust(t *testing.T, headSHA string) (domain.AutomationTrustProfile, domain.WorkflowAudit) {
	t.Helper()
	evidence := integrationWorkflowAuditEvidence(t, testRepo, "publish-gate")
	p, err := domain.NewAutomationTrustProfile(domain.AutomationTrustProfileInput{
		Repo:                       testRepo,
		RepositoryID:               123456789,
		PRExecution:                domain.PRExecutionAuditedSameRepo,
		CandidateAutomationChanges: domain.AutomationChangesBlocked,
		PRGitHubTokenPermissions:   domain.TokenPermissionsReadOnly,
		CommitPlan:                 domain.CommitPlanSingleCommit,
		MessageRuleset:             domain.MessageRulesetGitHub1,
		WorkflowAuditDigest:        evidence.Digest(),
		Review:                     domain.ReviewSettings{Mode: domain.ReviewFreesideInvoked, ConfigDigest: "sha256:review-config"},
	})
	if err != nil {
		t.Fatalf("NewAutomationTrustProfile: %v", err)
	}
	audit := domain.WorkflowAudit{
		Repo:                testRepo,
		AuditedCommitSHA:    headSHA,
		AuditedAt:           fixtureTime,
		WorkflowAuditDigest: evidence.Digest(),
		Evidence:            &evidence,
		EffectiveTokenPerms: domain.TokenPermissionsReadOnly,
	}
	if err := domain.EvaluateTrustLimits(p, audit); err != nil {
		t.Fatalf("fixture trust drifts: %v", err)
	}
	return p, audit
}

func evidenceArtifact(t *testing.T, headSHA string) domain.Artifact {
	t.Helper()
	r := testRecipe
	a, err := domain.NewArtifact(domain.ArtifactInput{
		ID:     "artifact-1",
		Type:   domain.ArtifactKindVerificationReport,
		Digest: domain.Digest("sha256:" + strings.Repeat("b", 64)),
		Provenance: domain.Provenance{
			ProducerClass:            domain.ProducerVerifier,
			ProducerInvocationID:     "inv-producer",
			HeadBinding:              domain.HeadBound,
			SourceHeadSHA:            headSHA,
			VerificationRecipeDigest: &r,
			SensitivityClass:         domain.SensitivityNormal,
		},
		Metadata: testRunEvidenceMetadata(1),
	}, map[domain.Digest]bool{testRecipe: true})
	if err != nil {
		t.Fatalf("NewArtifact: %v", err)
	}
	return a
}

type trustSource struct {
	profile domain.AutomationTrustProfile
	audit   domain.WorkflowAudit
}

func (s trustSource) CurrentTrust(context.Context, string) (publish.CurrentTrust, error) {
	return publish.CurrentTrust{Profile: &s.profile, Audit: &s.audit}, nil
}

func (s trustSource) Audit(_ context.Context, _, baseRef string) (domain.WorkflowAudit, error) {
	audit := s.audit
	audit.AuditedRef = baseRef
	return audit, nil
}

func (trustSource) AuditDefaultBranch(context.Context, string, string, string) (*domain.WorkflowAudit, error) {
	return nil, nil
}

func (s trustSource) AuditCandidateBase(ctx context.Context, repo, ref, sha, _ string) (domain.WorkflowAudit, error) {
	audit, err := s.Audit(ctx, repo, ref)
	audit.AuditedCommitSHA = sha
	return audit, err
}

type authzSource struct {
	auths map[domain.Digest]domain.CandidateAuthorization
}

func (s authzSource) Authorization(_ context.Context, id domain.Digest) (domain.CandidateAuthorization, bool, error) {
	a, ok := s.auths[id]
	return a, ok, nil
}

type failLedger struct{ t *testing.T }

func (l failLedger) Record(context.Context, string, string, []byte, *publish.Reservation) ([]byte, bool, error) {
	l.t.Error("outbox intent recorded: the authorization gate must fail before recordIntent")
	return nil, false, errors.New("ledger must not be reached")
}

type zeroTokenSource struct{}

func (zeroTokenSource) Token(context.Context, string) (publish.InstallationToken, error) {
	return publish.InstallationToken{}, nil
}

func TestImportFindingsBlockPublication(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	headSHA, importFindings := importControlPlaneCandidate(t)

	var findings []domain.CandidateFinding
	for _, f := range importFindings {
		findings = append(findings, f.Candidate(domain.AutomationChangesBlocked))
	}
	verificationCat := domain.ControlPlaneVerificationRecipes
	findings = append(findings, domain.CandidateFinding{
		Class:       domain.FindingClassControlPlane,
		Category:    &verificationCat,
		Origin:      domain.FindingOriginVerification,
		Kind:        "verification_control_path",
		Path:        ".freeside/recipe.yml",
		Disposition: domain.DispositionBlocking,
	})

	profile, audit := conformantTrust(t, headSHA)

	auth, err := domain.NewCandidateAuthorization(domain.CandidateAuthorizationInput{
		Repo:                     testRepo,
		BaseSHA:                  strings.Repeat("1", 40),
		HeadSHA:                  headSHA,
		ImportResultDigest:       domain.Digest("sha256:" + strings.Repeat("f", 64)),
		VerificationRecipeDigest: testRecipe,
		EvidenceSnapshotDigest:   "sha256:evidence-snapshot",
		VerificationOutcome:      domain.VerificationPassed,
		Findings:                 findings,
		TrustProfileDigest:       profile.ProfileDigest,
		InvocationID:             "inv-verify-1",
		CreatedAt:                fixtureTime,
	})
	if err != nil {
		t.Fatalf("NewCandidateAuthorization: %v", err)
	}
	if auth.AuthorizesPublication {
		t.Fatal("authorization with blocking findings unexpectedly authorizes publication")
	}

	forge := httptest.NewServer(strayrequest.Ignore(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("forge received %s %s: unauthorized candidate reached an external effect", r.Method, r.URL.Path)
		http.Error(w, "must not be called", http.StatusTeapot)
	})))
	t.Cleanup(forge.Close)

	pub := publish.NewPublisher(
		zeroTokenSource{}, forge.Client(), forge.URL,
		trustSource{profile: profile, audit: audit},
		failLedger{t},
		trustSource{profile: profile, audit: audit},
		authzSource{auths: map[domain.Digest]domain.CandidateAuthorization{auth.ID: auth}},
	)

	recipe := testRecipe
	authID := auth.ID
	profileDigest := profile.ProfileDigest
	c := publish.Candidate{
		Repo:               testRepo,
		BaseRef:            "main",
		HeadSHA:            headSHA,
		Title:              "Candidate: control-plane change",
		Body:               "Should never publish.",
		Artifacts:          []domain.Artifact{evidenceArtifact(t, headSHA)},
		RecipeDigest:       &recipe,
		InvocationID:       "inv-publish-1",
		AuthorizationID:    &authID,
		TrustProfileDigest: &profileDigest,
	}

	_, err = pub.Publish(ctx, c, map[domain.Digest]bool{testRecipe: true})
	if !errors.Is(err, publish.ErrUnauthorizedPublication) {
		t.Fatalf("Publish err = %v, want ErrUnauthorizedPublication", err)
	}
}
