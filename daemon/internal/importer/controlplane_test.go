package importer

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func fixtureTrustProfile(t *testing.T) domain.AutomationTrustProfile {
	t.Helper()
	return fixtureTrustProfileProtecting(t, domain.ProtectedPathConfig{
		ExtraAutomationControlPatterns:   []string{"ci/**"},
		ExtraReviewerInstructionPatterns: []string{"REVIEW.md"},
		ExtraGitMetadataPatterns:         []string{"sub/.gitattributes"},
		ExtraVerificationControlPatterns: []string{".freeside/recipe.yaml"},
		ExtraPromptsAndPolicyPatterns:    []string{"prompts/**"},
		ExtraEgressAndTrustPatterns:      []string{"config/egress-allowlist.json"},
		ExtraMaterialityRulesPatterns:    []string{"policy/**"},
	})
}

func fixtureTrustProfileProtecting(
	t *testing.T, paths domain.ProtectedPathConfig,
) domain.AutomationTrustProfile {
	t.Helper()
	return fixtureTrustProfileWithStance(t, paths, domain.AutomationChangesBlocked)
}

func fixtureTrustProfileWithStance(
	t *testing.T, paths domain.ProtectedPathConfig, stance domain.AutomationChangePolicy,
) domain.AutomationTrustProfile {
	t.Helper()
	profile, err := domain.NewAutomationTrustProfile(domain.AutomationTrustProfileInput{
		Repo:                       "freeside-ai/demo",
		RepositoryID:               123456789,
		PRExecution:                domain.PRExecutionAuditedSameRepo,
		CandidateAutomationChanges: stance,
		PRGitHubTokenPermissions:   domain.TokenPermissionsReadOnly,
		CommitPlan:                 domain.CommitPlanSingleCommit,
		MessageRuleset:             domain.MessageRulesetGitHub1,
		WorkflowAuditDigest:        "sha256:workflow-audit",
		Review: domain.ReviewSettings{
			Mode: domain.ReviewFreesideInvoked, ConfigDigest: "sha256:review-config",
		},
		ProtectedPaths: paths,
	})
	if err != nil {
		t.Fatalf("NewAutomationTrustProfile: %v", err)
	}
	return profile
}

func TestControlPlaneCategoryCoverage(t *testing.T) {
	t.Parallel()
	seen := map[domain.ControlPlaneCategory]int{}
	for _, cl := range controlPlaneClasses {
		seen[cl.category]++
	}
	for _, cat := range domain.AllControlPlaneCategories {
		if seen[cat] != 1 {
			t.Errorf("category %q appears in %d table rows, want exactly 1", cat, seen[cat])
		}
	}
	if len(controlPlaneClasses) != len(domain.AllControlPlaneCategories) {
		t.Errorf("table has %d rows, want %d (one per category)",
			len(controlPlaneClasses), len(domain.AllControlPlaneCategories))
	}
}

func TestFindingCandidateLift(t *testing.T) {
	t.Parallel()
	wantClass := map[FindingKind]domain.CandidateFindingClass{
		FindingNonRegularChange:        domain.FindingClassImportIntegrity,
		FindingInvalidPathEntry:        domain.FindingClassImportIntegrity,
		FindingBlobOmitted:             domain.FindingClassImportIntegrity,
		FindingAllowlistViolation:      domain.FindingClassRepoChangePolicy,
		FindingSizeViolation:           domain.FindingClassRepoChangePolicy,
		FindingPathCollision:           domain.FindingClassRepoChangePolicy,
		FindingGitMetadataPath:         domain.FindingClassRepoChangePolicy,
		FindingSecret:                  domain.FindingClassSecret,
		FindingSecretScanSkipped:       domain.FindingClassSecret,
		FindingCommitPlanSecret:        domain.FindingClassSecret,
		FindingAutomationControlPath:   domain.FindingClassControlPlane,
		FindingReviewerInstructionPath: domain.FindingClassControlPlane,
		FindingVerificationRecipePath:  domain.FindingClassControlPlane,
		FindingPromptsPolicyPath:       domain.FindingClassControlPlane,
		FindingEgressTrustPath:         domain.FindingClassControlPlane,
		FindingMaterialityRulesPath:    domain.FindingClassControlPlane,
	}
	if len(wantClass) != len(AllFindingKinds) {
		t.Fatalf("wantClass covers %d kinds, AllFindingKinds has %d", len(wantClass), len(AllFindingKinds))
	}
	for _, k := range AllFindingKinds {
		cf := Finding{Kind: k, Path: "p/x", Detail: "added"}.Candidate(domain.AutomationChangesBlocked)
		if err := cf.Validate(); err != nil {
			t.Errorf("%s: Candidate().Validate() = %v", k, err)
		}
		if cf.Class != wantClass[k] {
			t.Errorf("%s: class = %q, want %q", k, cf.Class, wantClass[k])
		}
		if cf.Origin != domain.FindingOriginImport {
			t.Errorf("%s: origin = %q, want import", k, cf.Origin)
		}
		wantDisposition := domain.DispositionBlocking
		if k == FindingReviewerInstructionPath {
			wantDisposition = domain.DispositionAdvisory
		}
		if cf.Disposition != wantDisposition {
			t.Errorf("%s: disposition = %q, want %q", k, cf.Disposition, wantDisposition)
		}
		advisory := Finding{Kind: k, Path: "p/x", Detail: "added"}.Candidate(domain.AutomationChangesAdvisory)
		if err := advisory.Validate(); err != nil {
			t.Errorf("%s: Candidate(advisory).Validate() = %v", k, err)
		}
		if k == FindingAutomationControlPath {
			wantDisposition = domain.DispositionAdvisory
		}
		if advisory.Disposition != wantDisposition {
			t.Errorf("%s: disposition under advisory = %q, want %q", k, advisory.Disposition, wantDisposition)
		}
		if cf.Kind != string(k) {
			t.Errorf("%s: kind token = %q", k, cf.Kind)
		}
		if wantClass[k] == domain.FindingClassControlPlane {
			cat, ok := categoryFor(k)
			if !ok {
				t.Errorf("%s: control-plane kind not in the category table", k)
			} else if cf.Category == nil || *cf.Category != cat {
				t.Errorf("%s: category = %v, want %q", k, cf.Category, cat)
			}
		} else if cf.Category != nil {
			t.Errorf("%s: non-control-plane finding carries category %q", k, *cf.Category)
		}
	}
}

func TestFindingAdvisoryStance(t *testing.T) {
	t.Parallel()
	strict := FindingProfilePublishStrict
	spec := FindingProfileSpecification
	stances := map[domain.AutomationChangePolicy][]FindingKind{
		"":                               {FindingReviewerInstructionPath},
		domain.AutomationChangesBlocked:  {FindingReviewerInstructionPath},
		domain.AutomationChangesAdvisory: {FindingReviewerInstructionPath, FindingAutomationControlPath},
	}
	for stance, advisoryKinds := range stances {
		for _, k := range AllFindingKinds {
			f := Finding{Kind: k, Path: "p/x"}
			wantAdvisory := slices.Contains(advisoryKinds, k)
			if f.Advisory(stance) != wantAdvisory {
				t.Errorf("%q %s: Advisory() = %v, want %v", stance, k, f.Advisory(stance), wantAdvisory)
			}
			if f.Fatal(nil, stance) != !wantAdvisory || f.Fatal(&strict, stance) != !wantAdvisory {
				t.Errorf("%q %s: Fatal(nil)=%v Fatal(strict)=%v, want %v",
					stance, k, f.Fatal(nil, stance), f.Fatal(&strict, stance), !wantAdvisory)
			}
			if wantAdvisory && !f.Fatal(&spec, stance) {
				t.Errorf("%q %s: specification profile must keep the path fatal", stance, k)
			}
		}
	}
	advisory := Finding{Kind: FindingReviewerInstructionPath, Path: "AGENTS.md"}
	workflow := Finding{Kind: FindingAutomationControlPath, Path: ".github/workflows/ci.yml"}
	if !AllAdvisory(nil, "") || !AllAdvisory([]Finding{advisory}, "") ||
		AllAdvisory([]Finding{advisory, {Kind: FindingSizeViolation, Path: "big.bin"}}, "") {
		t.Error("AllAdvisory: empty and advisory-only sets qualify, a blocking sibling does not")
	}
	if AllAdvisory([]Finding{advisory, workflow}, domain.AutomationChangesBlocked) ||
		!AllAdvisory([]Finding{advisory, workflow}, domain.AutomationChangesAdvisory) {
		t.Error("AllAdvisory: a workflow edit qualifies under advisory only")
	}
}

func TestFindingCandidateLiftPathHex(t *testing.T) {
	t.Parallel()
	cf := Finding{Kind: FindingReviewerInstructionPath, PathHex: "6261", Detail: "deleted"}.Candidate("")
	if err := cf.Validate(); err != nil {
		t.Fatalf("Validate = %v", err)
	}
	if cf.Path != "" || cf.PathHex != "6261" {
		t.Errorf("PathHex not carried losslessly: path=%q hex=%q", cf.Path, cf.PathHex)
	}
}

func TestFindingCandidateLiftSecretsDistinct(t *testing.T) {
	t.Parallel()
	a := Finding{Kind: FindingSecret, Path: "conf.env", Rule: "aws_key", Line: 3}.Candidate("")
	b := Finding{Kind: FindingSecret, Path: "conf.env", Rule: "gh_token", Line: 7}.Candidate("")
	if a.Detail == b.Detail {
		t.Fatalf("two secret matches in one file lifted to the same detail %q", a.Detail)
	}
	if _, err := domain.NewCandidateAuthorization(domain.CandidateAuthorizationInput{
		Repo:                     "freeside-ai/demo",
		BaseSHA:                  "beefcafe",
		HeadSHA:                  "cafebabe",
		ImportResultDigest:       "sha256:import-result",
		VerificationRecipeDigest: "sha256:recipe",
		EvidenceSnapshotDigest:   "sha256:evidence-snapshot",
		VerificationOutcome:      domain.VerificationFailed,
		Findings:                 []domain.CandidateFinding{a, b},
		TrustProfileDigest:       "sha256:profile",
		InvocationID:             "inv-1",
		CreatedAt:                time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
	}); err != nil {
		t.Fatalf("distinct secret findings rejected by authorization: %v", err)
	}
}

func TestProtectedPathPolicyFailClosed(t *testing.T) {
	t.Parallel()
	if _, err := (Policy{}).WithProtectedPaths(domain.AutomationTrustProfile{}); !errors.Is(err, ErrInvalidOptions) {
		t.Fatalf("zero profile: err = %v, want ErrInvalidOptions", err)
	}
	tampered := fixtureTrustProfile(t)
	tampered.ProfileDigest = "sha256:forged"
	if _, err := (Policy{}).WithProtectedPaths(tampered); !errors.Is(err, ErrInvalidOptions) {
		t.Fatalf("tampered digest: err = %v, want ErrInvalidOptions", err)
	}
	got, err := (Policy{}).WithProtectedPaths(fixtureTrustProfile(t))
	if err != nil {
		t.Fatalf("valid profile: %v", err)
	}
	if got.CommitPlan != domain.CommitPlanSingleCommit || got.MessageRuleset != domain.MessageRulesetGitHub1 {
		t.Fatalf("profile commit policy not copied: %+v", got)
	}
	for _, tc := range []struct {
		name string
		got  []string
		want []string
	}{
		{"automation", got.ExtraAutomationControlPatterns, []string{"ci/**"}},
		{"reviewer", got.ExtraReviewerInstructionPatterns, []string{"REVIEW.md"}},
		{"gitmeta", got.ExtraGitMetadataPatterns, []string{"sub/.gitattributes"}},
		{"verification (crosswalk)", got.ExtraVerificationRecipePatterns, []string{".freeside/recipe.yaml"}},
		{"prompts", got.ExtraPromptsPolicyPatterns, []string{"prompts/**"}},
		{"egress", got.ExtraEgressTrustPatterns, []string{"config/egress-allowlist.json"}},
		{"materiality", got.ExtraMaterialityRulesPatterns, []string{"policy/**"}},
	} {
		if !slices.Equal(tc.got, tc.want) {
			t.Errorf("%s widening = %v, want %v", tc.name, tc.got, tc.want)
		}
	}
	auto := got.automationControl()
	if len(auto) == 0 || !slices.Equal(auto[:len(DefaultAutomationControlPatterns)], DefaultAutomationControlPatterns) {
		t.Errorf("mandatory automation defaults dropped: %v", auto)
	}
	f := applyPolicy([]plannedChange{{path: ".freeside/recipe.yaml", kind: ChangeModified, size: 1}}, got.withDefaults())
	if len(f) != 1 || f[0].Kind != FindingVerificationRecipePath {
		t.Fatalf("verification-recipe gate not wired from profile: %+v", f)
	}
}

func TestWithProtectedPathsSnapshots(t *testing.T) {
	t.Parallel()
	profile := fixtureTrustProfile(t)
	got, err := (Policy{}).WithProtectedPaths(profile)
	if err != nil {
		t.Fatalf("WithProtectedPaths: %v", err)
	}
	profile.ProtectedPaths.ExtraPromptsAndPolicyPatterns[0] = "other/**"
	if got.ExtraPromptsPolicyPatterns[0] != "prompts/**" {
		t.Fatalf("policy aliases the profile's backing array: %v", got.ExtraPromptsPolicyPatterns)
	}
}

func TestWithProtectedPathsStance(t *testing.T) {
	t.Parallel()
	advisory, err := (Policy{}).WithProtectedPaths(
		fixtureTrustProfileWithStance(t, domain.ProtectedPathConfig{}, domain.AutomationChangesAdvisory))
	if err != nil {
		t.Fatal(err)
	}
	if advisory.CandidateAutomationChanges != domain.AutomationChangesAdvisory {
		t.Fatalf("advisory profile stance = %q, want advisory", advisory.CandidateAutomationChanges)
	}
	blocked, err := advisory.WithProtectedPaths(fixtureTrustProfileProtecting(t, domain.ProtectedPathConfig{}))
	if err != nil {
		t.Fatal(err)
	}
	if blocked.CandidateAutomationChanges != "" {
		t.Fatalf("block profile stance = %q, want the zero value", blocked.CandidateAutomationChanges)
	}
	encoded, err := json.Marshal(blocked)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "CandidateAutomationChanges") {
		t.Fatalf("block policy encodes the stance key: %s", encoded)
	}
	tampered := fixtureTrustProfileProtecting(t, domain.ProtectedPathConfig{})
	tampered.CandidateAutomationChanges = domain.AutomationChangesAdvisory
	if _, err := (Policy{}).WithProtectedPaths(tampered); !errors.Is(err, domain.ErrProfileDigestMismatch) {
		t.Fatalf("tampered stance error = %v, want ErrProfileDigestMismatch", err)
	}
}

func TestControlPlaneConfigAliasNormalization(t *testing.T) {
	t.Parallel()
	pol := Policy{
		ExtraPromptsPolicyPatterns:    []string{"prompts/system.md"},
		ExtraMaterialityRulesPatterns: []string{"policy/materiality.yaml"},
	}.withDefaults()
	cases := []struct {
		path string
		want FindingKind
	}{
		{"prompts/system.md ", FindingPromptsPolicyPath},
		{"prompts/system.md::$DATA", FindingPromptsPolicyPath},
		{"policy/materiality.yaml.", FindingMaterialityRulesPath},
	}
	for _, tc := range cases {
		f := applyPolicy([]plannedChange{{path: tc.path, kind: ChangeAdded, mode: "100644", size: 1}}, pol)
		found := false
		for _, x := range f {
			if x.Kind == tc.want {
				found = true
			}
		}
		if !found {
			t.Errorf("config alias %q did not get a %s finding: %+v", tc.path, tc.want, f)
		}
	}
}

func TestCategoryForRefusesNonControlPlaneKinds(t *testing.T) {
	t.Parallel()
	controlPlane := map[FindingKind]bool{}
	for _, cl := range controlPlaneClasses {
		controlPlane[cl.kind] = true
	}
	for _, k := range AllFindingKinds {
		if _, ok := categoryFor(k); ok != controlPlane[k] {
			t.Errorf("categoryFor(%q) ok = %v, want %v", k, ok, controlPlane[k])
		}
	}
}
