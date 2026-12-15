package domain_test

import (
	"errors"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func validAuthorizationInput() domain.CandidateAuthorizationInput {
	return domain.CandidateAuthorizationInput{
		Repo: "freeside-ai/demo", BaseSHA: "beefcafe", HeadSHA: "cafebabe",
		ImportResultDigest:       "sha256:import-result",
		VerificationRecipeDigest: "sha256:recipe-approved",
		EvidenceSnapshotDigest:   "sha256:evidence-snapshot",
		VerificationOutcome:      domain.VerificationPassed,
		TrustProfileDigest:       "sha256:profile",
		InvocationID:             "inv-1",
		CreatedAt:                time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
	}
}

func validWaiver() *domain.WaiverRecord {
	return &domain.WaiverRecord{
		DecisionID: "decision-1", DecidedBy: domain.AuthorUser,
		DecidedAt:      time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
		Justification:  "reviewed and accepted",
		DecisionDigest: "sha256:decision",
	}
}

func blockingFinding() domain.CandidateFinding {
	return domain.CandidateFinding{
		Class: domain.FindingClassRepoChangePolicy, Origin: domain.FindingOriginImport,
		Kind: "size_violation", Path: "assets/big.bin",
		Disposition: domain.DispositionBlocking,
	}
}

func TestAuthorizationComputedTrust(t *testing.T) {
	base, err := domain.NewCandidateAuthorization(validAuthorizationInput())
	if err != nil {
		t.Fatalf("NewCandidateAuthorization: %v", err)
	}
	if base.ID == "" {
		t.Fatal("constructor left an empty id")
	}
	if !base.AuthorizesPublication {
		t.Fatal("passed, findings-free authorization does not authorize publication")
	}
	if err := base.Validate(); err != nil {
		t.Fatalf("constructed authorization rejected: %v", err)
	}

	forgedID := base
	forgedID.ID = "sha256:forged"
	if err := forgedID.Validate(); !errors.Is(err, domain.ErrAuthorizationInconsistent) {
		t.Fatalf("forged id error = %v, want ErrAuthorizationInconsistent", err)
	}

	in := validAuthorizationInput()
	in.VerificationOutcome = domain.VerificationFailed
	failed, err := domain.NewCandidateAuthorization(in)
	if err != nil {
		t.Fatalf("NewCandidateAuthorization failed-outcome: %v", err)
	}
	if failed.AuthorizesPublication {
		t.Fatal("failed verification authorizes publication")
	}
	forgedBit := failed
	forgedBit.AuthorizesPublication = true
	if err := forgedBit.Validate(); !errors.Is(err, domain.ErrAuthorizationInconsistent) {
		t.Fatalf("forged bit error = %v, want ErrAuthorizationInconsistent", err)
	}

	swappedHead := base
	swappedHead.HeadSHA = "0ddba11"
	if err := swappedHead.Validate(); !errors.Is(err, domain.ErrAuthorizationInconsistent) {
		t.Fatalf("swapped head error = %v, want ErrAuthorizationInconsistent", err)
	}

	swappedEvidence := base
	swappedEvidence.EvidenceSnapshotDigest = "sha256:substituted-evidence"
	if err := swappedEvidence.Validate(); !errors.Is(err, domain.ErrAuthorizationInconsistent) {
		t.Fatalf("swapped evidence error = %v, want ErrAuthorizationInconsistent", err)
	}

	in = validAuthorizationInput()
	in.Findings = []domain.CandidateFinding{blockingFinding()}
	blocked, err := domain.NewCandidateAuthorization(in)
	if err != nil {
		t.Fatalf("NewCandidateAuthorization blocked: %v", err)
	}
	if blocked.AuthorizesPublication {
		t.Fatal("blocking finding did not withdraw authorization")
	}
	waived := blockingFinding()
	waived.Disposition = domain.DispositionWaived
	waived.Waiver = validWaiver()
	in.Findings = []domain.CandidateFinding{waived}
	waivedAuth, err := domain.NewCandidateAuthorization(in)
	if err != nil {
		t.Fatalf("NewCandidateAuthorization waived: %v", err)
	}
	if !waivedAuth.AuthorizesPublication {
		t.Fatal("waived finding still withdraws authorization")
	}

	second := blockingFinding()
	second.Kind = "allowlist_violation"
	second.Path = "vendor/dep.go"
	in.Findings = []domain.CandidateFinding{blockingFinding(), second}
	forward, err := domain.NewCandidateAuthorization(in)
	if err != nil {
		t.Fatalf("NewCandidateAuthorization forward: %v", err)
	}
	in.Findings = []domain.CandidateFinding{second, blockingFinding()}
	reversed, err := domain.NewCandidateAuthorization(in)
	if err != nil {
		t.Fatalf("NewCandidateAuthorization reversed: %v", err)
	}
	if forward.ID != reversed.ID {
		t.Fatalf("identity depends on finding order: %q vs %q", forward.ID, reversed.ID)
	}

	outOfOrder := forward
	outOfOrder.Findings = []domain.CandidateFinding{forward.Findings[1], forward.Findings[0]}
	if err := outOfOrder.Validate(); !errors.Is(err, domain.ErrFindingsNotCanonical) {
		t.Fatalf("out-of-order findings error = %v, want ErrFindingsNotCanonical", err)
	}
	in.Findings = []domain.CandidateFinding{blockingFinding(), blockingFinding()}
	if _, err := domain.NewCandidateAuthorization(in); !errors.Is(err, domain.ErrDuplicate) {
		t.Fatalf("duplicate findings error = %v, want ErrDuplicate", err)
	}
	emptyFindings := base
	emptyFindings.Findings = []domain.CandidateFinding{}
	if err := emptyFindings.Validate(); !errors.Is(err, domain.ErrFindingsNotCanonical) {
		t.Fatalf("empty findings error = %v, want ErrFindingsNotCanonical", err)
	}
	offset := base
	offset.CreatedAt = base.CreatedAt.In(time.FixedZone("CEST", 2*60*60))
	if err := offset.Validate(); !errors.Is(err, domain.ErrTimestampNotUTC) {
		t.Fatalf("non-UTC created_at error = %v, want ErrTimestampNotUTC", err)
	}
	offsetIn := validAuthorizationInput()
	offsetIn.CreatedAt = offsetIn.CreatedAt.In(time.FixedZone("CEST", 2*60*60))
	normalized, err := domain.NewCandidateAuthorization(offsetIn)
	if err != nil {
		t.Fatalf("NewCandidateAuthorization offset instant: %v", err)
	}
	if normalized.ID != base.ID {
		t.Fatalf("identity depends on input time zone: %q vs %q", normalized.ID, base.ID)
	}
}

func TestAuthorizationValidation(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*domain.CandidateAuthorizationInput)
		want   error
	}{
		{"empty repo", func(in *domain.CandidateAuthorizationInput) { in.Repo = "" }, domain.ErrEmptyField},
		{"empty base sha", func(in *domain.CandidateAuthorizationInput) { in.BaseSHA = "" }, domain.ErrEmptyField},
		{"empty head sha", func(in *domain.CandidateAuthorizationInput) { in.HeadSHA = "" }, domain.ErrEmptyField},
		{"empty import result", func(in *domain.CandidateAuthorizationInput) { in.ImportResultDigest = "" }, domain.ErrEmptyField},
		{"empty recipe digest", func(in *domain.CandidateAuthorizationInput) { in.VerificationRecipeDigest = "" }, domain.ErrEmptyField},
		{"empty evidence digest", func(in *domain.CandidateAuthorizationInput) { in.EvidenceSnapshotDigest = "" }, domain.ErrEmptyField},
		{"invalid outcome", func(in *domain.CandidateAuthorizationInput) { in.VerificationOutcome = "inconclusive" }, domain.ErrInvalidOutcome},
		{"empty outcome", func(in *domain.CandidateAuthorizationInput) { in.VerificationOutcome = "" }, domain.ErrInvalidOutcome},
		{"empty profile digest", func(in *domain.CandidateAuthorizationInput) { in.TrustProfileDigest = "" }, domain.ErrEmptyField},
		{"empty invocation", func(in *domain.CandidateAuthorizationInput) { in.InvocationID = "" }, domain.ErrEmptyID},
		{"zero created_at", func(in *domain.CandidateAuthorizationInput) { in.CreatedAt = time.Time{} }, domain.ErrMissingTimestamp},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			in := validAuthorizationInput()
			tt.mutate(&in)
			if _, err := domain.NewCandidateAuthorization(in); !errors.Is(err, tt.want) {
				t.Fatalf("error = %v, want %v", err, tt.want)
			}
		})
	}
}

func TestCandidateFindingValidation(t *testing.T) {
	category := domain.ControlPlaneWorkflowConfiguration
	tests := []struct {
		name    string
		finding domain.CandidateFinding
		want    error
	}{
		{"invalid class", domain.CandidateFinding{
			Class: "advisory", Origin: domain.FindingOriginImport, Kind: "k",
			Disposition: domain.DispositionBlocking,
		}, domain.ErrInvalidFindingClass},
		{"control plane without category", domain.CandidateFinding{
			Class: domain.FindingClassControlPlane, Origin: domain.FindingOriginImport,
			Kind: "automation_control_path", Disposition: domain.DispositionBlocking,
		}, domain.ErrCategoryInconsistent},
		{"category on non-control-plane", domain.CandidateFinding{
			Class: domain.FindingClassSecret, Category: &category,
			Origin: domain.FindingOriginImport, Kind: "secret",
			Disposition: domain.DispositionBlocking,
		}, domain.ErrCategoryInconsistent},
		{"invalid category", func() domain.CandidateFinding {
			bad := domain.ControlPlaneCategory("plumbing")
			return domain.CandidateFinding{
				Class: domain.FindingClassControlPlane, Category: &bad,
				Origin: domain.FindingOriginImport, Kind: "automation_control_path",
				Disposition: domain.DispositionBlocking,
			}
		}(), domain.ErrInvalidFindingCategory},
		{"invalid origin", domain.CandidateFinding{
			Class: domain.FindingClassSecret, Origin: "scanner", Kind: "secret",
			Disposition: domain.DispositionBlocking,
		}, domain.ErrInvalidFindingOrigin},
		{"empty kind", domain.CandidateFinding{
			Class: domain.FindingClassSecret, Origin: domain.FindingOriginImport,
			Disposition: domain.DispositionBlocking,
		}, domain.ErrEmptyField},
		{"path and path_hex", domain.CandidateFinding{
			Class: domain.FindingClassSecret, Origin: domain.FindingOriginImport,
			Kind: "secret", Path: "a", PathHex: "61",
			Disposition: domain.DispositionBlocking,
		}, domain.ErrFindingPathConflict},
		{"invalid disposition", domain.CandidateFinding{
			Class: domain.FindingClassSecret, Origin: domain.FindingOriginImport,
			Kind: "secret", Disposition: "ignored",
		}, domain.ErrInvalidFindingDisposition},
		{"waived without waiver", func() domain.CandidateFinding {
			f := blockingFinding()
			f.Disposition = domain.DispositionWaived
			return f
		}(), domain.ErrWaiverInconsistent},
		{"blocking with waiver", func() domain.CandidateFinding {
			f := blockingFinding()
			f.Waiver = validWaiver()
			return f
		}(), domain.ErrWaiverInconsistent},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := tt.finding.Validate(); !errors.Is(err, tt.want) {
				t.Fatalf("error = %v, want %v", err, tt.want)
			}
		})
	}
}

func TestNonWaivableClasses(t *testing.T) {
	waivable := map[domain.CandidateFindingClass]bool{
		domain.FindingClassControlPlane:     false,
		domain.FindingClassImportIntegrity:  false,
		domain.FindingClassRepoChangePolicy: true,
		domain.FindingClassSecret:           false,
	}
	if len(waivable) != len(domain.AllCandidateFindingClasses) {
		t.Fatalf("waivability table covers %d classes, vocabulary has %d", len(waivable), len(domain.AllCandidateFindingClasses))
	}
	category := domain.ControlPlaneReviewerInstructions
	for _, class := range domain.AllCandidateFindingClasses {
		if got := class.Waivable(); got != waivable[class] {
			t.Errorf("%s.Waivable() = %v, want %v", class, got, waivable[class])
		}
		if waivable[class] {
			continue
		}
		f := domain.CandidateFinding{
			Class: class, Origin: domain.FindingOriginImport, Kind: "k",
			Disposition: domain.DispositionWaived, Waiver: validWaiver(),
		}
		if class == domain.FindingClassControlPlane {
			f.Category = &category
		}
		if err := f.Validate(); !errors.Is(err, domain.ErrNonWaivableFinding) {
			t.Errorf("waived %s finding error = %v, want ErrNonWaivableFinding", class, err)
		}
	}
	if domain.CandidateFindingClass("").Waivable() {
		t.Error("zero-value class is waivable")
	}
}

func TestAdvisoryDispositionCoversEveryCategoryAndStance(t *testing.T) {
	advisory := map[domain.AutomationChangePolicy]map[domain.ControlPlaneCategory]bool{
		domain.AutomationChangesBlocked: {
			domain.ControlPlaneWorkflowConfiguration: false,
			domain.ControlPlanePromptsAndPolicy:      false,
			domain.ControlPlaneEgressAndTrust:        false,
			domain.ControlPlaneVerificationRecipes:   false,
			domain.ControlPlaneMaterialityRules:      false,
			domain.ControlPlaneReviewerInstructions:  true,
		},
		domain.AutomationChangesAdvisory: {
			domain.ControlPlaneWorkflowConfiguration: true,
			domain.ControlPlanePromptsAndPolicy:      false,
			domain.ControlPlaneEgressAndTrust:        false,
			domain.ControlPlaneVerificationRecipes:   false,
			domain.ControlPlaneMaterialityRules:      false,
			domain.ControlPlaneReviewerInstructions:  true,
		},
	}
	if len(advisory) != len(domain.AllAutomationChangePolicies) {
		t.Fatalf("advisory table covers %d stances, vocabulary has %d", len(advisory), len(domain.AllAutomationChangePolicies))
	}
	representable := map[domain.ControlPlaneCategory]bool{}
	for _, policy := range domain.AllAutomationChangePolicies {
		if len(advisory[policy]) != len(domain.AllControlPlaneCategories) {
			t.Fatalf("%s table covers %d categories, vocabulary has %d",
				policy, len(advisory[policy]), len(domain.AllControlPlaneCategories))
		}
		for _, category := range domain.AllControlPlaneCategories {
			if got := category.AdvisoryUnder(policy); got != advisory[policy][category] {
				t.Errorf("%s.AdvisoryUnder(%s) = %v, want %v", category, policy, got, advisory[policy][category])
			}
			representable[category] = representable[category] || advisory[policy][category]
		}
	}
	for _, category := range domain.AllControlPlaneCategories {
		f := domain.CandidateFinding{
			Class: domain.FindingClassControlPlane, Category: &category,
			Origin: domain.FindingOriginImport, Kind: "k", Path: "AGENTS.md",
			Disposition: domain.DispositionAdvisory,
		}
		err := f.Validate()
		if representable[category] && err != nil {
			t.Errorf("advisory %s finding rejected: %v", category, err)
		}
		if !representable[category] && !errors.Is(err, domain.ErrNonAdvisoryFinding) {
			t.Errorf("advisory %s finding error = %v, want ErrNonAdvisoryFinding", category, err)
		}
		f.Disposition = domain.DispositionBlocking
		if err := f.Validate(); err != nil {
			t.Errorf("blocking %s finding rejected: %v", category, err)
		}
	}
	for _, policy := range append([]domain.AutomationChangePolicy{""}, domain.AllAutomationChangePolicies...) {
		if domain.ControlPlaneCategory("").AdvisoryUnder(policy) {
			t.Errorf("zero-value category is advisory under %q", policy)
		}
	}
	if domain.ControlPlaneWorkflowConfiguration.AdvisoryUnder("") {
		t.Error("workflow configuration is advisory under the zero stance")
	}

	category := domain.ControlPlaneReviewerInstructions
	for _, class := range domain.AllCandidateFindingClasses {
		if class == domain.FindingClassControlPlane {
			continue
		}
		f := domain.CandidateFinding{
			Class: class, Origin: domain.FindingOriginImport, Kind: "k",
			Disposition: domain.DispositionAdvisory,
		}
		if err := f.Validate(); !errors.Is(err, domain.ErrNonAdvisoryFinding) {
			t.Errorf("advisory %s finding error = %v, want ErrNonAdvisoryFinding", class, err)
		}
	}
	withWaiver := domain.CandidateFinding{
		Class: domain.FindingClassControlPlane, Category: &category,
		Origin: domain.FindingOriginImport, Kind: "k", Path: "AGENTS.md",
		Disposition: domain.DispositionAdvisory, Waiver: validWaiver(),
	}
	if err := withWaiver.Validate(); !errors.Is(err, domain.ErrWaiverInconsistent) {
		t.Errorf("advisory finding with waiver error = %v, want ErrWaiverInconsistent", err)
	}

	input := validAuthorizationInput()
	input.Findings = []domain.CandidateFinding{{
		Class: domain.FindingClassControlPlane, Category: &category,
		Origin: domain.FindingOriginImport, Kind: "reviewer_instruction_path",
		Path: "AGENTS.md", Disposition: domain.DispositionAdvisory,
	}}
	authorization, err := domain.NewCandidateAuthorization(input)
	if err != nil {
		t.Fatal(err)
	}
	if !authorization.AuthorizesPublication {
		t.Error("advisory-only finding set withheld authorization")
	}
	input.Findings = append(input.Findings, blockingFinding())
	authorization, err = domain.NewCandidateAuthorization(input)
	if err != nil {
		t.Fatal(err)
	}
	if authorization.AuthorizesPublication {
		t.Error("blocking sibling of an advisory finding authorized publication")
	}
}

func TestValidateAdvisoryStance(t *testing.T) {
	workflow := domain.ControlPlaneWorkflowConfiguration
	reviewer := domain.ControlPlaneReviewerInstructions
	input := validAuthorizationInput()
	input.Findings = []domain.CandidateFinding{{
		Class: domain.FindingClassControlPlane, Category: &workflow,
		Origin: domain.FindingOriginImport, Kind: "automation_control_path",
		Path: ".github/workflows/ci.yml", Disposition: domain.DispositionAdvisory,
	}}
	authorization, err := domain.NewCandidateAuthorization(input)
	if err != nil {
		t.Fatal(err)
	}
	if !authorization.AuthorizesPublication {
		t.Fatal("advisory workflow finding withheld authorization")
	}
	if err := authorization.ValidateAdvisoryStance(domain.AutomationChangesAdvisory); err != nil {
		t.Errorf("advisory stance refused its own advisory: %v", err)
	}
	for _, policy := range []domain.AutomationChangePolicy{domain.AutomationChangesBlocked, ""} {
		if err := authorization.ValidateAdvisoryStance(policy); !errors.Is(err, domain.ErrNonAdvisoryFinding) {
			t.Errorf("stance %q error = %v, want ErrNonAdvisoryFinding", policy, err)
		}
	}

	input.Findings[0].Category = &reviewer
	input.Findings[0].Kind, input.Findings[0].Path = "reviewer_instruction_path", "AGENTS.md"
	authorization, err = domain.NewCandidateAuthorization(input)
	if err != nil {
		t.Fatal(err)
	}
	for _, policy := range domain.AllAutomationChangePolicies {
		if err := authorization.ValidateAdvisoryStance(policy); err != nil {
			t.Errorf("reviewer-instruction advisory refused under %s: %v", policy, err)
		}
	}
	input.Findings[0] = blockingFinding()
	authorization, err = domain.NewCandidateAuthorization(input)
	if err != nil {
		t.Fatal(err)
	}
	if err := authorization.ValidateAdvisoryStance(domain.AutomationChangesBlocked); err != nil {
		t.Errorf("blocking finding refused by the stance check: %v", err)
	}
}

func TestWaiverValidation(t *testing.T) {
	if err := validWaiver().Validate(); err != nil {
		t.Fatalf("valid waiver rejected: %v", err)
	}
	daemonWaiver := validWaiver()
	daemonWaiver.DecidedBy = domain.AuthorDaemon
	if err := daemonWaiver.Validate(); err != nil {
		t.Fatalf("daemon (trusted policy) waiver rejected: %v", err)
	}

	tests := []struct {
		name   string
		mutate func(*domain.WaiverRecord)
		want   error
	}{
		{"empty decision id", func(w *domain.WaiverRecord) { w.DecisionID = "" }, domain.ErrEmptyID},
		{"invalid author", func(w *domain.WaiverRecord) { w.DecidedBy = "bot" }, domain.ErrInvalidAuthor},
		{"agent author", func(w *domain.WaiverRecord) { w.DecidedBy = domain.AuthorAgent }, domain.ErrAgentWaiver},
		{"zero decided_at", func(w *domain.WaiverRecord) { w.DecidedAt = time.Time{} }, domain.ErrMissingTimestamp},
		{"non-UTC decided_at", func(w *domain.WaiverRecord) {
			w.DecidedAt = w.DecidedAt.In(time.FixedZone("CEST", 2*60*60))
		}, domain.ErrTimestampNotUTC},
		{"empty justification", func(w *domain.WaiverRecord) { w.Justification = "" }, domain.ErrEmptyField},
		{"empty decision digest", func(w *domain.WaiverRecord) { w.DecisionDigest = "" }, domain.ErrEmptyField},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := validWaiver()
			tt.mutate(w)
			if err := w.Validate(); !errors.Is(err, tt.want) {
				t.Fatalf("error = %v, want %v", err, tt.want)
			}
		})
	}
}

func TestCandidateAuthorizationDetachesFindingsFromCallerPointers(t *testing.T) {
	category := domain.ControlPlaneReviewerInstructions
	finding := domain.CandidateFinding{
		Class: domain.FindingClassControlPlane, Category: &category,
		Origin: domain.FindingOriginImport, Kind: "reviewer_instruction_path",
		Path: "AGENTS.md", Disposition: domain.DispositionBlocking,
	}
	waived := blockingFinding()
	waived.Disposition = domain.DispositionWaived
	waived.Waiver = validWaiver()
	in := validAuthorizationInput()
	in.Findings = []domain.CandidateFinding{finding, waived}
	authorization, err := domain.NewCandidateAuthorization(in)
	if err != nil {
		t.Fatal(err)
	}
	category = domain.ControlPlaneWorkflowConfiguration
	waived.Waiver.Justification = "rewritten after the fact"
	if err := authorization.Validate(); err != nil {
		t.Fatalf("caller mutation after construction reached the authorization: %v", err)
	}
}

func TestEvidenceSnapshotDigestBindsArtifactIdentityTypeAndProvenance(t *testing.T) {
	artifact := domain.Artifact{
		ID: "artifact-1", Type: domain.ArtifactKindEvidence, Digest: "sha256:blob",
		Provenance: domain.Provenance{ProducerClass: domain.ProducerVerifier, ProducerInvocationID: "inv-1"},
	}
	base, err := domain.ComputeEvidenceSnapshotDigest([]domain.Artifact{artifact})
	if err != nil {
		t.Fatal(err)
	}
	variants := map[string]func(*domain.Artifact){
		"id":         func(a *domain.Artifact) { a.ID = "artifact-2" },
		"type":       func(a *domain.Artifact) { a.Type = domain.ArtifactKindVerifyLog },
		"provenance": func(a *domain.Artifact) { a.Provenance.ProducerInvocationID = "inv-2" },
	}
	for name, mutate := range variants {
		changed := artifact
		mutate(&changed)
		got, err := domain.ComputeEvidenceSnapshotDigest([]domain.Artifact{changed})
		if err != nil {
			t.Fatal(err)
		}
		if got == base {
			t.Errorf("snapshot digest ignores the artifact's %s", name)
		}
	}
}

func TestNewCandidateAuthorizationCollapsesEmptyFindingsToNil(t *testing.T) {
	withNil, err := domain.NewCandidateAuthorization(validAuthorizationInput())
	if err != nil {
		t.Fatal(err)
	}
	in := validAuthorizationInput()
	in.Findings = []domain.CandidateFinding{}
	withEmpty, err := domain.NewCandidateAuthorization(in)
	if err != nil {
		t.Fatalf("empty finding list refused: %v", err)
	}
	if withEmpty.Findings != nil || withEmpty.ID != withNil.ID {
		t.Fatalf("empty findings = %#v id %q, want nil and id %q", withEmpty.Findings, withEmpty.ID, withNil.ID)
	}
}

func TestComputeIDIsOrderIndependentOnAnUnsortedLiteral(t *testing.T) {
	second := blockingFinding()
	second.Kind, second.Path = "allowlist_violation", "vendor/dep.go"
	in := validAuthorizationInput()
	in.Findings = []domain.CandidateFinding{blockingFinding(), second}
	authorization, err := domain.NewCandidateAuthorization(in)
	if err != nil {
		t.Fatal(err)
	}
	reversed := authorization
	reversed.Findings = []domain.CandidateFinding{authorization.Findings[1], authorization.Findings[0]}
	got, err := reversed.ComputeID()
	if err != nil {
		t.Fatal(err)
	}
	if got != authorization.ID {
		t.Fatalf("ComputeID on an unsorted literal = %q, want %q", got, authorization.ID)
	}
}

func TestEvidenceSnapshotDigestBindsArtifactOrderAndCompleteness(t *testing.T) {
	first := domain.Artifact{
		ID: "artifact-1", Type: domain.ArtifactKindEvidence, Digest: "sha256:blob-1",
		Provenance: domain.Provenance{ProducerClass: domain.ProducerVerifier, ProducerInvocationID: "inv-1"},
	}
	second := first
	second.ID, second.Digest = "artifact-2", "sha256:blob-2"
	digest := func(artifacts ...domain.Artifact) domain.Digest {
		t.Helper()
		got, err := domain.ComputeEvidenceSnapshotDigest(artifacts)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	base := digest(first, second)
	if digest(second, first) == base {
		t.Error("snapshot digest ignores artifact order")
	}
	if digest(first) == base {
		t.Error("snapshot digest ignores a missing artifact")
	}
	if digest(first, second, first) == base {
		t.Error("snapshot digest ignores an added artifact")
	}
}

func TestCandidateFindingRefusesACategoryOnEveryNonControlPlaneClass(t *testing.T) {
	category := domain.ControlPlaneWorkflowConfiguration
	for _, class := range []domain.CandidateFindingClass{
		domain.FindingClassImportIntegrity, domain.FindingClassRepoChangePolicy, domain.FindingClassSecret,
	} {
		finding := domain.CandidateFinding{
			Class: class, Category: &category, Origin: domain.FindingOriginImport,
			Kind: "k", Disposition: domain.DispositionBlocking,
		}
		if err := finding.Validate(); !errors.Is(err, domain.ErrCategoryInconsistent) {
			t.Errorf("%s finding with a category: %v, want ErrCategoryInconsistent", class, err)
		}
	}
}

func TestReevaluationVerificationInvocationRecognizesOnlyBuiltIDs(t *testing.T) {
	built := domain.ReevaluationVerificationInvocationID("verify-production-run-1", "cmd-1")
	if built != "verify-production-run-1/reevaluation/cmd-1" {
		t.Fatalf("built id = %q, want the stored reevaluation format", built)
	}
	for invocation, want := range map[domain.InvocationID]bool{
		built:                     true,
		"verify-production-run-1": false,
		"/reevaluation/cmd-1":     false,
		"run-1/reevaluation/":     false,
	} {
		if got := domain.IsReevaluationVerificationInvocation(invocation); got != want {
			t.Errorf("IsReevaluationVerificationInvocation(%q) = %v, want %v", invocation, got, want)
		}
	}
}
