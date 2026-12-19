package domain_test

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

const (
	testImage                = "ghcr.io/freeside-ai/agent@sha256:abababababababababababababababababababababababababababababababab"
	testBackendConfiguration = "sha256:1111111111111111111111111111111111111111111111111111111111111111"
)

func admissionInput() domain.ExecutionAdmissionInput {
	identity := domain.AuthIdentityID("auth-1")
	stageInputs, err := domain.NewStageInputSnapshot(domain.StageInputSnapshotInput{
		InputDigest:          stageDigest("1"),
		SpecificationDigest:  stageDigest("2"),
		PromptPackageDigest:  stageDigest("3"),
		PolicyDigest:         stageDigest("4"),
		PriorArtifactDigests: []domain.Digest{stageDigest("5"), stageDigest("6")},
		ImageInputDigests:    []domain.Digest{stageDigest("7")},
	})
	if err != nil {
		panic(err)
	}
	return domain.ExecutionAdmissionInput{
		InvocationID: "inv-1", RunID: "run-1", StageID: "stage-1", AttemptID: "attempt-1",
		Backend:                    "fresh_vm_read_only_volume_handoff",
		BackendConfigurationDigest: testBackendConfiguration,
		Capabilities: domain.CapabilitySnapshot{
			domain.CapPostExitExport, domain.CapDetachableWorkspace,
		},
		OperatingMode:  domain.ModeAttendedDev,
		CredentialMode: domain.CredentialSubscriptionContained,
		EgressProfile:  domain.EgressProviderOnly,
		ImageRef:       new(domain.ImageRef(testImage)),
		SpecDigest:     stageDigest("2"), PolicyDigest: stageDigest("4"), InputDigest: stageDigest("1"),
		StageInputs:    &stageInputs,
		Base:           domain.BaseRevision{Repo: "owner/repo", RepositoryID: 424242, BaseRef: "refs/heads/main", BaseSHA: "deadbeef"},
		Workspace:      "ws-1",
		AuthIdentityID: &identity,
		AdmittedAt:     time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
	}
}

func mustAdmission(t *testing.T, in domain.ExecutionAdmissionInput) domain.ExecutionAdmission {
	t.Helper()
	a, err := domain.NewExecutionAdmission(in)
	if err != nil {
		t.Fatalf("NewExecutionAdmission: %v", err)
	}
	return a
}

func TestNewExecutionAdmissionCanonicalizes(t *testing.T) {
	in := admissionInput()
	first := mustAdmission(t, in)

	shuffled := admissionInput()
	shuffled.Capabilities = domain.CapabilitySnapshot{
		domain.CapDetachableWorkspace, domain.CapPostExitExport, domain.CapPostExitExport,
	}
	shuffled.AdmittedAt = in.AdmittedAt.In(time.FixedZone("UTC+2", 2*60*60))
	second := mustAdmission(t, shuffled)

	firstBody, err := json.Marshal(first)
	if err != nil {
		t.Fatal(err)
	}
	secondBody, err := json.Marshal(second)
	if err != nil {
		t.Fatal(err)
	}
	if string(firstBody) != string(secondBody) {
		t.Fatalf("bodies diverge:\n%s\n%s", firstBody, secondBody)
	}
	if first.ID != second.ID {
		t.Fatalf("ids diverge: %s vs %s", first.ID, second.ID)
	}
}

func TestNewExecutionAdmissionDetachesCallerState(t *testing.T) {
	in := admissionInput()
	in.OperatingMode = domain.ModeUnattended
	caps := domain.CapabilitySnapshot{domain.CapDetachableWorkspace, domain.CapPostExitExport}
	identity := domain.AuthIdentityID("auth-1")
	profile := domain.Digest("sha256:profile-v1")
	waiver := domain.BackupEncryptionWaiver{RepositoryID: 424242, Reason: "supervised"}
	in.Capabilities, in.AuthIdentityID = caps, &identity
	in.TrustProfileDigest, in.BackupEncryptionWaiver = &profile, &waiver
	inputs := *in.StageInputs
	in.StageInputs = &inputs

	a := mustAdmission(t, in)
	caps[0] = domain.CapNetworklessExport
	identity = "auth-other"
	profile = "sha256:profile-v2"
	waiver.RepositoryID = 9
	in.StageInputs.PriorArtifactDigests[0] = "sha256:changed"

	if a.Capabilities[0] != domain.CapDetachableWorkspace {
		t.Errorf("capabilities followed the caller's slice: %v", a.Capabilities)
	}
	if *a.AuthIdentityID != "auth-1" {
		t.Errorf("auth identity followed the caller's pointer: %q", *a.AuthIdentityID)
	}
	if a.BackupEncryptionWaiver.RepositoryID != 424242 {
		t.Errorf("waiver followed the caller's pointer: %d", a.BackupEncryptionWaiver.RepositoryID)
	}
	if *a.TrustProfileDigest != "sha256:profile-v1" {
		t.Errorf("trust profile digest followed the caller's pointer: %q", *a.TrustProfileDigest)
	}
	if a.StageInputs.PriorArtifactDigests[0] != stageDigest("5") {
		t.Errorf("stage inputs followed the caller's slice: %q", a.StageInputs.PriorArtifactDigests[0])
	}
	if err := a.Validate(); err != nil {
		t.Errorf("detached record must still validate: %v", err)
	}
}

func TestExecutionAdmissionTamperFailsClosed(t *testing.T) {
	a := mustAdmission(t, admissionInput())
	cases := []struct {
		name  string
		edit  func(*domain.ExecutionAdmission)
		wantE error
	}{
		{"widened capabilities", func(a *domain.ExecutionAdmission) {
			a.Capabilities = domain.NewCapabilitySnapshot(domain.AllRunnerCapabilities...)
		}, domain.ErrAdmissionInconsistent},
		{
			"upgraded operating mode", func(a *domain.ExecutionAdmission) {
				a.OperatingMode = domain.ModeUnattended
			}, domain.ErrEmptyField,
		},
		{"retargeted base", func(a *domain.ExecutionAdmission) {
			a.Base.BaseSHA = "0ther"
		}, domain.ErrAdmissionInconsistent},
		{"swapped image", func(a *domain.ExecutionAdmission) {
			a.ImageRef = new(domain.ImageRef("evil/agent@sha256:" + strings.Repeat("ef", 32)))
		}, domain.ErrAdmissionInconsistent},
		{"retargeted prompt", func(a *domain.ExecutionAdmission) {
			a.StageInputs.PromptPackageDigest = stageDigest("f")
		}, domain.ErrStageInputDigestMismatch},
		{
			"forged waiver", func(a *domain.ExecutionAdmission) {
				a.BackupEncryptionWaiver = &domain.BackupEncryptionWaiver{RepositoryID: 1, Reason: "forged"}
			}, domain.ErrWaiverModeMismatch,
		},
		{
			"forged trust profile", func(a *domain.ExecutionAdmission) {
				digest := domain.Digest("sha256:profile-v9")
				a.TrustProfileDigest = &digest
			}, domain.ErrTrustProfileInconsistent,
		},
		{"added hydration skip", func(a *domain.ExecutionAdmission) {
			a.WorkspaceHydration = domain.WorkspaceHydrationNone
		}, domain.ErrAdmissionInconsistent},
		{"unknown hydration", func(a *domain.ExecutionAdmission) {
			a.WorkspaceHydration = "partial"
		}, domain.ErrInvalidWorkspaceHydration},
		{"cleared id", func(a *domain.ExecutionAdmission) { a.ID = "" }, domain.ErrEmptyID},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tampered := a
			if a.StageInputs != nil {
				inputs := *a.StageInputs
				inputs.PriorArtifactDigests = append(
					[]domain.Digest{}, a.StageInputs.PriorArtifactDigests...)
				inputs.ImageInputDigests = append(
					[]domain.Digest{}, a.StageInputs.ImageInputDigests...)
				tampered.StageInputs = &inputs
			}
			tc.edit(&tampered)
			if err := tampered.Validate(); !errors.Is(err, tc.wantE) {
				t.Fatalf("Validate() = %v, want %v", err, tc.wantE)
			}
		})
	}
}

func TestExecutionAdmissionValidate(t *testing.T) {
	cleanVerification := func(in *domain.ExecutionAdmissionInput) {
		in.EgressProfile = domain.EgressCleanVerification
		in.AuthIdentityID = nil
	}
	unattended := func(in *domain.ExecutionAdmissionInput) {
		profile := domain.Digest("sha256:profile-v1")
		in.OperatingMode = domain.ModeUnattended
		in.TrustProfileDigest = &profile
	}
	cordoned := func(in *domain.ExecutionAdmissionInput) {
		in.Backend = string(domain.BackendCordonedHostProcess)
		in.EgressProfile = domain.EgressHostOpen
	}
	cases := []struct {
		name    string
		mutate  func(*domain.ExecutionAdmissionInput)
		wantErr error
	}{
		{"valid", func(*domain.ExecutionAdmissionInput) {}, nil},
		{"clean verification without an identity", cleanVerification, nil},
		{
			"waiver under attended_dev", func(in *domain.ExecutionAdmissionInput) {
				in.BackupEncryptionWaiver = &domain.BackupEncryptionWaiver{RepositoryID: 424242, Reason: "1a.2"}
			}, domain.ErrWaiverModeMismatch,
		},
		{
			"unattended without a trust profile", func(in *domain.ExecutionAdmissionInput) {
				in.OperatingMode = domain.ModeUnattended
			}, domain.ErrEmptyField,
		},
		{
			"unattended without a backend configuration", func(in *domain.ExecutionAdmissionInput) {
				in.OperatingMode = domain.ModeUnattended
				profile := domain.Digest("sha256:profile-v1")
				in.TrustProfileDigest = &profile
				in.BackendConfigurationDigest = ""
			}, domain.ErrConformanceConfigurationUnbound,
		},
		{
			"trust profile named where none is required", func(in *domain.ExecutionAdmissionInput) {
				digest := domain.Digest("sha256:profile-v1")
				in.TrustProfileDigest = &digest
			}, domain.ErrTrustProfileInconsistent,
		},
		{"no invocation", func(in *domain.ExecutionAdmissionInput) { in.InvocationID = "" }, domain.ErrEmptyID},
		{"no attempt", func(in *domain.ExecutionAdmissionInput) { in.AttemptID = "" }, domain.ErrEmptyID},
		{"no backend", func(in *domain.ExecutionAdmissionInput) { in.Backend = "" }, domain.ErrEmptyField},
		{"unknown capability", func(in *domain.ExecutionAdmissionInput) {
			in.Capabilities = domain.CapabilitySnapshot{domain.RunnerCapability("supports_teleportation")}
		}, domain.ErrInvalidRunnerCapability},
		{"unknown operating mode", func(in *domain.ExecutionAdmissionInput) {
			in.OperatingMode = domain.OperatingMode("yolo")
		}, domain.ErrInvalidOperatingMode},
		{"zero credential mode", func(in *domain.ExecutionAdmissionInput) {
			in.CredentialMode = ""
		}, domain.ErrInvalidCredentialMode},
		{"zero egress profile", func(in *domain.ExecutionAdmissionInput) {
			in.EgressProfile = ""
		}, domain.ErrInvalidEgressProfile},
		{"tag-only image", func(in *domain.ExecutionAdmissionInput) {
			in.ImageRef = new(domain.ImageRef("ghcr.io/freeside-ai/agent:1.2.3"))
		}, domain.ErrImageNotDigestPinned},
		{"short digest image", func(in *domain.ExecutionAdmissionInput) {
			in.ImageRef = new(domain.ImageRef("ghcr.io/freeside-ai/agent@sha256:" + strings.Repeat("ab", 16)))
		}, domain.ErrImageNotDigestPinned},
		{"no policy digest", func(in *domain.ExecutionAdmissionInput) {
			in.PolicyDigest = ""
		}, domain.ErrEmptyField},
		{"unresolved base", func(in *domain.ExecutionAdmissionInput) {
			in.Base.BaseSHA = ""
		}, domain.ErrEmptyField},
		{"no workspace", func(in *domain.ExecutionAdmissionInput) { in.Workspace = "" }, domain.ErrEmptyField},
		{"provider egress without an identity", func(in *domain.ExecutionAdmissionInput) {
			in.AuthIdentityID = nil
		}, domain.ErrEmptyID},
		{"clean verification naming an identity", func(in *domain.ExecutionAdmissionInput) {
			in.EgressProfile = domain.EgressCleanVerification
		}, domain.ErrAuthIdentityInconsistent},
		{"waiver without a repository", func(in *domain.ExecutionAdmissionInput) {
			in.BackupEncryptionWaiver = &domain.BackupEncryptionWaiver{Reason: "why"}
		}, domain.ErrNonPositive},
		{"waiver without a reason", func(in *domain.ExecutionAdmissionInput) {
			in.BackupEncryptionWaiver = &domain.BackupEncryptionWaiver{RepositoryID: 3}
		}, domain.ErrEmptyField},
		{"no admitted_at", func(in *domain.ExecutionAdmissionInput) {
			in.AdmittedAt = time.Time{}
		}, domain.ErrMissingTimestamp},
		{"cordoned host_open", cordoned, nil},
		{"unattended cordoned host_open", func(in *domain.ExecutionAdmissionInput) {
			unattended(in)
			cordoned(in)
		}, nil},
		{"host_open on the ward class", func(in *domain.ExecutionAdmissionInput) {
			in.EgressProfile = domain.EgressHostOpen
		}, domain.ErrInvalidEgressProfile},
		{"unattended host_open on the ward class", func(in *domain.ExecutionAdmissionInput) {
			unattended(in)
			in.EgressProfile = domain.EgressHostOpen
		}, domain.ErrInvalidEgressProfile},
		{"cordoned without a host profile", func(in *domain.ExecutionAdmissionInput) {
			in.Backend = string(domain.BackendCordonedHostProcess)
		}, domain.ErrInvalidEgressProfile},
		{"unattended cordoned without a host profile", func(in *domain.ExecutionAdmissionInput) {
			unattended(in)
			in.Backend = string(domain.BackendCordonedHostProcess)
		}, domain.ErrInvalidEgressProfile},
		{"cordoned host_open without an identity", func(in *domain.ExecutionAdmissionInput) {
			cordoned(in)
			in.AuthIdentityID = nil
		}, domain.ErrEmptyID},
		{"hydration skipped", func(in *domain.ExecutionAdmissionInput) {
			in.WorkspaceHydration = domain.WorkspaceHydrationNone
		}, nil},
		{"unknown hydration", func(in *domain.ExecutionAdmissionInput) {
			in.WorkspaceHydration = "None"
		}, domain.ErrInvalidWorkspaceHydration},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := admissionInput()
			tc.mutate(&in)
			_, err := domain.NewExecutionAdmission(in)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("NewExecutionAdmission = %v, want %v", err, tc.wantErr)
			}
		})
	}
}

func TestAdmissionWorkspaceHydrationEncoding(t *testing.T) {
	unset := mustAdmission(t, admissionInput())
	in := admissionInput()
	in.WorkspaceHydration = domain.WorkspaceHydrationNone
	skipping := mustAdmission(t, in)
	if skipping.ID == unset.ID {
		t.Fatal("hydration skip did not change the admission identity")
	}

	unsetBody, err := json.Marshal(unset)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(unsetBody), "workspace_hydration") {
		t.Fatalf("unset hydration reached the body: %s", unsetBody)
	}

	body, err := json.Marshal(skipping)
	if err != nil {
		t.Fatal(err)
	}
	var decoded domain.ExecutionAdmission
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatal(err)
	}
	if err := decoded.Validate(); err != nil {
		t.Fatalf("decoded skipping admission: %v", err)
	}
	if decoded.WorkspaceHydration != domain.WorkspaceHydrationNone || decoded.ID != skipping.ID {
		t.Fatalf("round trip = %q/%s, want none/%s", decoded.WorkspaceHydration, decoded.ID, skipping.ID)
	}

	stripped := decoded
	stripped.WorkspaceHydration = ""
	if err := stripped.Validate(); !errors.Is(err, domain.ErrAdmissionInconsistent) {
		t.Fatalf("stripped skip Validate() = %v, want ErrAdmissionInconsistent", err)
	}

	inWithManifest := admissionInput()
	inWithManifest.CapabilityManifestDigest = new(stageDigest("e"))
	withManifest := mustAdmission(t, inWithManifest)
	if withManifest.ID == unset.ID {
		t.Fatal("capability manifest digest did not change the admission identity")
	}
}

func TestAdmissionSettingsRevisionsEncoding(t *testing.T) {
	t.Parallel()
	unset := mustAdmission(t, admissionInput())
	in := admissionInput()
	in.SettingsRevisions = &domain.SettingsRevisions{Instance: 3, Project: 2}
	bound := mustAdmission(t, in)
	if bound.ID == unset.ID {
		t.Fatal("settings revisions did not change the admission identity")
	}
	unsetBody, err := json.Marshal(unset)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(unsetBody), "settings_revisions") {
		t.Fatalf("unset settings revisions reached the body: %s", unsetBody)
	}

	in.SettingsRevisions.Instance = 9
	if bound.SettingsRevisions.Instance != 3 {
		t.Fatalf("admission followed the caller's pointer: %+v", *bound.SettingsRevisions)
	}

	body, err := json.Marshal(bound)
	if err != nil {
		t.Fatal(err)
	}
	var decoded domain.ExecutionAdmission
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatal(err)
	}
	if err := decoded.Validate(); err != nil {
		t.Fatalf("decoded admission: %v", err)
	}
	if *decoded.SettingsRevisions != (domain.SettingsRevisions{Instance: 3, Project: 2}) || decoded.ID != bound.ID {
		t.Fatalf("round trip = %+v/%s, want {3 2}/%s", *decoded.SettingsRevisions, decoded.ID, bound.ID)
	}

	edited := decoded
	edited.SettingsRevisions = &domain.SettingsRevisions{Instance: 4, Project: 2}
	if err := edited.Validate(); !errors.Is(err, domain.ErrAdmissionInconsistent) {
		t.Fatalf("edited revisions Validate() = %v, want ErrAdmissionInconsistent", err)
	}

	skipping := admissionInput()
	skipping.WorkspaceHydration = domain.WorkspaceHydrationNone
	skipping.SettingsRevisions = &domain.SettingsRevisions{Instance: 3, Project: 2}
	if both := mustAdmission(t, skipping); both.ID == bound.ID {
		t.Fatal("hydration skip did not change a settings-bound admission identity")
	}

	for _, pair := range []domain.SettingsRevisions{{Instance: 0, Project: 2}, {Instance: 3, Project: 0}, {Instance: -1, Project: 2}} {
		bad := admissionInput()
		bad.SettingsRevisions = &pair
		if _, err := domain.NewExecutionAdmission(bad); !errors.Is(err, domain.ErrNonPositive) {
			t.Errorf("revisions %+v: NewExecutionAdmission() = %v, want ErrNonPositive", pair, err)
		}
	}
}

func TestAdmissionExecutionHostEncoding(t *testing.T) {
	t.Parallel()
	in := admissionInput()
	in.RecipeBinding = new(admissionRecipeBinding())
	unset := mustAdmission(t, in)
	in.ExecutionHostID = "mac-studio"
	bound := mustAdmission(t, in)
	if bound.ID == unset.ID {
		t.Fatal("execution host did not change the admission identity")
	}
	if got := bound.Host(); got != "mac-studio" {
		t.Fatalf("Host() = %q, want mac-studio", got)
	}
	unsetBody, err := json.Marshal(unset)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(unsetBody), "execution_host_id") {
		t.Fatalf("unset execution host reached the body: %s", unsetBody)
	}

	stored, err := os.ReadFile(filepath.Join("testdata", "execution_admission_recipe_binding.golden"))
	if err != nil {
		t.Fatal(err)
	}
	var decoded domain.ExecutionAdmission
	if err := json.Unmarshal(stored, &decoded); err != nil {
		t.Fatal(err)
	}
	if err := decoded.Validate(); err != nil {
		t.Fatalf("stored admission Validate() = %v", err)
	}
	if got := decoded.Host(); got != domain.DaemonHostID {
		t.Fatalf("stored admission Host() = %q, want %q", got, domain.DaemonHostID)
	}
	edited := decoded
	edited.ExecutionHostID = domain.DaemonHostID
	if err := edited.Validate(); !errors.Is(err, domain.ErrAdmissionInconsistent) {
		t.Fatalf("host added to a stored body: Validate() = %v, want ErrAdmissionInconsistent", err)
	}
}

func TestAdmissionExecutionModeEncoding(t *testing.T) {
	t.Parallel()
	in := admissionInput()
	in.ExecutionHostID = "mac-studio"
	unset := mustAdmission(t, in)
	in.ExecutionMode = domain.ExecutionModeWard
	ward := mustAdmission(t, in)
	in.ExecutionMode = domain.ExecutionModeCordoned
	cordoned := mustAdmission(t, in)
	if ward.ID == unset.ID || cordoned.ID == unset.ID || ward.ID == cordoned.ID {
		t.Fatalf("execution mode did not change the admission identity: unset %s, ward %s, cordoned %s",
			unset.ID, ward.ID, cordoned.ID)
	}
	unsetBody, err := json.Marshal(unset)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(unsetBody), "execution_mode") {
		t.Fatalf("unset execution mode reached the body: %s", unsetBody)
	}

	in.ExecutionMode = "warded"
	if _, err := domain.NewExecutionAdmission(in); !errors.Is(err, domain.ErrInvalidExecutionMode) {
		t.Errorf("unknown execution mode = %v, want ErrInvalidExecutionMode", err)
	}
	for _, class := range []domain.RunnerBackendClass{
		domain.BackendCordonedHostProcess, domain.BackendUncordonedSimulatorHostProcess,
	} {
		underCordon := admissionInput()
		underCordon.Backend = string(class)
		underCordon.EgressProfile = domain.EgressHostOpen
		underCordon.ExecutionHostID = "mac-studio"
		underCordon.ExecutionMode = domain.ExecutionModeCordoned
		if _, err := domain.NewExecutionAdmission(underCordon); err != nil {
			t.Errorf("cordoned mode on %q = %v, want accepted", class, err)
		}
		underCordon.ExecutionMode = domain.ExecutionModeWard
		if _, err := domain.NewExecutionAdmission(underCordon); !errors.Is(err, domain.ErrWardModeUnderCordon) {
			t.Errorf("ward mode on %q = %v, want ErrWardModeUnderCordon", class, err)
		}
	}

	stored := decodeFixture[domain.ExecutionAdmission](t, "execution_admission_execution_host.golden")
	stored.ExecutionMode = domain.ExecutionModeWard
	if err := stored.Validate(); !errors.Is(err, domain.ErrAdmissionInconsistent) {
		t.Fatalf("mode added to a stored body: Validate() = %v, want ErrAdmissionInconsistent", err)
	}
}

func TestExecutionAdmissionRefusesLegacyAttendedFlag(t *testing.T) {
	t.Parallel()
	ts := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	resolvedPolicy, err := domain.NewResolvedPolicy("run-1", []domain.PolicyKey{{
		Key: "rein", Value: "tight",
		Provenance: domain.KeyProvenance{Source: domain.ProvenancePreset, Digest: "sha256:preset"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	codexStageInput, err := domain.NewStageInputSnapshot(domain.StageInputSnapshotInput{
		InputDigest:         stageDigest("1"),
		SpecificationDigest: stageDigest("2"),
		PromptPackageDigest: stageDigest("3"),
		PolicyDigest:        resolvedPolicy.Digest,
		VendorInstructions: &domain.VendorInstructionSnapshot{
			Vendor:   domain.AgentVendorCodex,
			Delivery: domain.VendorInstructionDeliveryAppendFile,
			Digest:   new(stageDigest("8")),
		},
		ConversationDigest:   new(stageDigest("7")),
		PriorArtifactDigests: []domain.Digest{stageDigest("4"), stageDigest("5")},
		ImageInputDigests:    []domain.Digest{stageDigest("6")},
	})
	if err != nil {
		t.Fatal(err)
	}
	goldenLaunch := launchSpec(t)
	goldenRoute := routeFragment(t)
	agentIdentityID := domain.AuthIdentityID("auth-openai-A")
	agentAdmission, err := domain.NewExecutionAdmission(domain.ExecutionAdmissionInput{
		InvocationID: "inv-3", RunID: "run-1", StageID: "stage-1", AttemptID: "attempt-3",
		Backend: "fresh_vm_read_only_volume_handoff",
		Capabilities: domain.CapabilitySnapshot{
			domain.CapPostExitExport, domain.CapDetachableWorkspace,
		},
		OperatingMode:  domain.ModeAttendedDev,
		CredentialMode: domain.CredentialSubscriptionContained,
		EgressProfile:  domain.EgressProviderOnly,
		ImageRef:       new(domain.ImageRef("ghcr.io/freeside-ai/agent@sha256:" + strings.Repeat("ab", 32))),
		SpecDigest:     stageDigest("2"), PolicyDigest: resolvedPolicy.Digest, InputDigest: stageDigest("1"),
		Base:           domain.BaseRevision{Repo: "owner/repo", RepositoryID: 424242, BaseRef: "refs/heads/main", BaseSHA: "deadbeef"},
		Workspace:      "freeside-handoff-run-1-ws",
		StageInputs:    &codexStageInput,
		AuthIdentityID: &agentIdentityID,
		AgentBinding: &domain.AdmissionAgentBinding{
			AgentDigest:          "sha256:fba2e91b81488102b4193bb2a7730f4ec9e5198a98b9baa6c0f2fc6ee60c3b8a",
			LaunchDigest:         goldenLaunch.Digest,
			TreatmentDigest:      stageDigest("d"),
			PricingRevision:      "2026-08",
			LineupRevision:       stageDigest("c"),
			EnrollmentID:         "enroll-openai-A-codex",
			EnrollmentGeneration: 2,
			StoreManifestDigest:  new(stageDigest("9")),
			EffectiveEgress:      goldenRoute.InferenceAuthorities,
			SelectionSource:      domain.AgentSelectionSourceLineup,
		},
		AdmittedAt: ts,
	})
	if err != nil {
		t.Fatal(err)
	}

	control := agentAdmission
	controlBinding := *agentAdmission.AgentBinding
	controlBinding.SelectionSource = ""
	control.AgentBinding = &controlBinding
	control.ID, err = control.ComputeID()
	if err != nil {
		t.Fatal(err)
	}
	controlBody, err := json.Marshal(control)
	if err != nil {
		t.Fatal(err)
	}
	var controlDecoded domain.ExecutionAdmission
	if err := json.Unmarshal(controlBody, &controlDecoded); err != nil {
		t.Fatal(err)
	}
	if err := controlDecoded.Validate(); err != nil {
		t.Fatalf("sourceless admission without attended flag: Validate() = %v, want nil", err)
	}

	const attendedFlagAdmissionID = "sha256:30c98a416a17ac8c357accdf8cfca31370765dad9e6dafab9a4e427ad647822c"
	attendedAdmission := agentAdmission
	attendedBinding := *agentAdmission.AgentBinding
	attendedBinding.SelectionSource = ""
	attendedAdmission.AgentBinding = &attendedBinding
	attendedAdmission.ID = attendedFlagAdmissionID
	attendedBody, err := json.Marshal(attendedAdmission)
	if err != nil {
		t.Fatal(err)
	}
	var attendedFields map[string]any
	if err := json.Unmarshal(attendedBody, &attendedFields); err != nil {
		t.Fatal(err)
	}
	attendedFields["agent_binding"].(map[string]any)["attended"] = true
	if attendedBody, err = json.Marshal(attendedFields); err != nil {
		t.Fatal(err)
	}
	var attendedDecoded domain.ExecutionAdmission
	if err := json.Unmarshal(attendedBody, &attendedDecoded); err != nil {
		t.Fatal(err)
	}
	if err := attendedDecoded.Validate(); !errors.Is(err, domain.ErrAdmissionInconsistent) {
		t.Fatalf("admission stored with the attended flag: Validate() = %v, want %v",
			err, domain.ErrAdmissionInconsistent)
	}
}

func admissionRecipeBinding() domain.RecipeBinding {
	return domain.RecipeBinding{
		Repository: "owner/repo", RepositoryID: 424242, CommitSHA: strings.Repeat("c", 40),
		RecipeDigest: stageDigest("8"),
	}
}

func TestAdmissionRecipeBindingEncoding(t *testing.T) {
	t.Parallel()
	settingsOnly := admissionInput()
	settingsOnly.SettingsRevisions = &domain.SettingsRevisions{Instance: 3, Project: 2}
	unset := mustAdmission(t, settingsOnly)
	in := settingsOnly
	in.RecipeBinding = new(admissionRecipeBinding())
	bound := mustAdmission(t, in)
	if bound.ID == unset.ID {
		t.Fatal("recipe binding did not change the admission identity")
	}
	unsetBody, err := json.Marshal(unset)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(unsetBody), "recipe_binding") {
		t.Fatalf("unset recipe binding reached the body: %s", unsetBody)
	}
	in.RecipeBinding.CommitSHA = strings.Repeat("d", 40)
	if bound.RecipeBinding.CommitSHA != strings.Repeat("c", 40) {
		t.Fatalf("admission followed the caller's pointer: %+v", *bound.RecipeBinding)
	}

	body, err := json.Marshal(bound)
	if err != nil {
		t.Fatal(err)
	}
	var decoded domain.ExecutionAdmission
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatal(err)
	}
	if err := decoded.Validate(); err != nil || *decoded.RecipeBinding != admissionRecipeBinding() {
		t.Fatalf("decoded admission: %v, binding %+v", err, decoded.RecipeBinding)
	}
	edited := decoded
	edited.RecipeBinding = &domain.RecipeBinding{
		Repository: "owner/repo", RepositoryID: 424242, CommitSHA: strings.Repeat("c", 40), RecipeDigest: stageDigest("9"),
	}
	if err := edited.Validate(); !errors.Is(err, domain.ErrAdmissionInconsistent) {
		t.Fatalf("edited binding Validate() = %v, want ErrAdmissionInconsistent", err)
	}

	for name, binding := range map[string]domain.RecipeBinding{
		"another repository": {
			Repository: "owner/other", RepositoryID: 424242, CommitSHA: strings.Repeat("c", 40), RecipeDigest: stageDigest("8"),
		},
		"another repository id": {
			Repository: "owner/repo", RepositoryID: 7, CommitSHA: strings.Repeat("c", 40), RecipeDigest: stageDigest("8"),
		},
	} {
		bad := admissionInput()
		bad.RecipeBinding = &binding
		if _, err := domain.NewExecutionAdmission(bad); !errors.Is(err, domain.ErrAdmissionInconsistent) {
			t.Errorf("%s: NewExecutionAdmission() = %v, want ErrAdmissionInconsistent", name, err)
		}
	}
	malformed := admissionInput()
	malformed.RecipeBinding = &domain.RecipeBinding{Repository: "owner/repo", RepositoryID: 424242}
	if _, err := domain.NewExecutionAdmission(malformed); !errors.Is(err, domain.ErrRecipeBindingInvalid) {
		t.Errorf("malformed binding: NewExecutionAdmission() = %v, want ErrRecipeBindingInvalid", err)
	}
}

func recipeBoundHostInput(class domain.RunnerBackendClass) domain.ExecutionAdmissionInput {
	in := admissionInput()
	in.Backend, in.EgressProfile = string(class), domain.EgressHostOpen
	in.Capabilities = nil
	in.ExecutionHostID = "h0123456789abcdef"
	in.RecipeBinding = new(admissionRecipeBinding())
	in.ImageRef = nil
	return in
}

func TestRecipeBoundHostAdmissionNamesNoImage(t *testing.T) {
	t.Parallel()
	for _, class := range domain.AllRunnerBackendClasses {
		in := recipeBoundHostInput(class)
		if !class.RunsUnderCordon() {
			in.EgressProfile, in.ExecutionHostID = domain.EgressProviderOnly, ""
			if _, err := domain.NewExecutionAdmission(in); !errors.Is(err, domain.ErrEmptyField) {
				t.Errorf("%s with no image: NewExecutionAdmission() = %v, want ErrEmptyField", class, err)
			}
			continue
		}
		admission := mustAdmission(t, in)
		body, err := json.Marshal(admission)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(body), `"image_ref":null`) {
			t.Errorf("%s admission body has no null image: %s", class, body)
		}
		var decoded domain.ExecutionAdmission
		if err := json.Unmarshal(body, &decoded); err != nil {
			t.Fatal(err)
		}
		if err := decoded.Validate(); err != nil || decoded.ID != admission.ID || decoded.ImageRef != nil {
			t.Errorf("%s decoded admission = %v, image %v; want the same record with no image", class, err, decoded.ImageRef)
		}
	}

	unbound := recipeBoundHostInput(domain.BackendCordonedHostProcess)
	unbound.RecipeBinding = nil
	if _, err := domain.NewExecutionAdmission(unbound); !errors.Is(err, domain.ErrEmptyField) {
		t.Errorf("no image and no recipe binding: NewExecutionAdmission() = %v, want ErrEmptyField", err)
	}
}

func TestRecordedAdmissionsKeepTheirIDs(t *testing.T) {
	t.Parallel()
	host := recipeBoundHostInput(domain.BackendCordonedHostProcess)
	host.ImageRef = new(domain.ImageRef(testImage))
	for name, recorded := range map[string]struct {
		input domain.ExecutionAdmissionInput
		id    domain.Digest
	}{
		"ward":               {admissionInput(), "sha256:e54b58363f345e284c1f21122ff7b0280a492329252690341badae77e1cd2162"},
		"recipe-bound host":  {host, "sha256:c20e86d5adf1361b101fa51e2f58c564063a97fd64d7a57f2ed7f276c0fedd75"},
		"host with no image": {recipeBoundHostInput(domain.BackendCordonedHostProcess), "sha256:e85117e87cb7f17e865e198948c6dfb79cdc79b849befc8524ebcde6b66e7df4"},
	} {
		if got := mustAdmission(t, recorded.input).ID; got != recorded.id {
			t.Errorf("%s admission id = %s, want %s: stored records no longer validate", name, got, recorded.id)
		}
	}
}

func TestAnAdmissionsImageIsPartOfItsIdentity(t *testing.T) {
	t.Parallel()
	none := mustAdmission(t, recipeBoundHostInput(domain.BackendCordonedHostProcess))
	in := recipeBoundHostInput(domain.BackendCordonedHostProcess)
	in.ImageRef = new(domain.ImageRef(testImage))
	named := mustAdmission(t, in)
	other := domain.ImageRef("registry.example/agent@sha256:" + strings.Repeat("ab", 32))
	for name, edit := range map[string]struct {
		admission domain.ExecutionAdmission
		image     *domain.ImageRef
		want      error
	}{
		"an image added":       {none, &other, domain.ErrAdmissionInconsistent},
		"the image removed":    {named, nil, domain.ErrAdmissionInconsistent},
		"the image changed":    {named, &other, domain.ErrAdmissionInconsistent},
		"an empty image":       {named, new(domain.ImageRef("")), domain.ErrEmptyField},
		"an image by its tag":  {named, new(domain.ImageRef("registry.example/agent:latest")), domain.ErrImageNotDigestPinned},
		"a tag where was none": {none, new(domain.ImageRef("registry.example/agent:latest")), domain.ErrImageNotDigestPinned},
	} {
		edited := edit.admission
		edited.ImageRef = edit.image
		if err := edited.Validate(); !errors.Is(err, edit.want) {
			t.Errorf("%s: Validate() = %v, want %v", name, err, edit.want)
		}
	}
}

func TestUnboundUnattendedAdmissionIsRefused(t *testing.T) {
	t.Parallel()
	in := admissionInput()
	in.OperatingMode = domain.ModeUnattended
	profile := domain.Digest("sha256:" + strings.Repeat("77", 32))
	in.TrustProfileDigest = &profile
	admission := mustAdmission(t, in)

	admission.BackendConfigurationDigest = ""
	id, err := admission.ComputeID()
	if err != nil {
		t.Fatalf("unbound ComputeID: %v", err)
	}
	admission.ID = id
	if err := admission.Validate(); !errors.Is(err, domain.ErrConformanceConfigurationUnbound) {
		t.Fatalf("Validate() = %v, want %v", err, domain.ErrConformanceConfigurationUnbound)
	}
}

func TestExecutionAdmissionRejectsNonUTC(t *testing.T) {
	a := mustAdmission(t, admissionInput())
	a.AdmittedAt = a.AdmittedAt.In(time.FixedZone("UTC+2", 2*60*60))
	if err := a.Validate(); !errors.Is(err, domain.ErrTimestampNotUTC) {
		t.Fatalf("Validate() = %v, want %v", err, domain.ErrTimestampNotUTC)
	}
}

func TestLegacyExecutionAdmissionRemainsReconstructable(t *testing.T) {
	in := admissionInput()
	in.StageInputs = nil
	legacy := mustAdmission(t, in)
	if legacy.StageInputs != nil {
		t.Fatal("legacy admission unexpectedly carries stage inputs")
	}
	body, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	var reconstructed domain.ExecutionAdmission
	if err := json.Unmarshal(body, &reconstructed); err != nil {
		t.Fatal(err)
	}
	if err := reconstructed.Validate(); err != nil {
		t.Fatalf("legacy admission no longer reconstructs: %v", err)
	}
}

func TestAdmittedUnder(t *testing.T) {
	attended := mustAdmission(t, admissionInput())

	profile := domain.Digest("sha256:profile-v1")
	unattendedInput := admissionInput()
	unattendedInput.OperatingMode = domain.ModeUnattended
	unattendedInput.Capabilities = domain.NewCapabilitySnapshot(domain.AllRunnerCapabilities...)
	unattendedInput.TrustProfileDigest = &profile
	unattended := mustAdmission(t, unattendedInput)

	unbackedInput := admissionInput()
	unbackedInput.OperatingMode = domain.ModeUnattended
	unbackedInput.Capabilities = domain.NewCapabilitySnapshot(domain.AllRunnerCapabilities...)
	unbackedInput.TrustProfileDigest = &profile
	unbacked := mustAdmission(t, unbackedInput)

	waivedInput := admissionInput()
	waivedInput.OperatingMode = domain.ModeUnattended
	waivedInput.Capabilities = domain.NewCapabilitySnapshot(domain.AllRunnerCapabilities...)
	waivedInput.TrustProfileDigest = &profile
	waivedInput.BackupEncryptionWaiver = &domain.BackupEncryptionWaiver{RepositoryID: 424242, Reason: "1a.2"}
	waived := mustAdmission(t, waivedInput)

	foreignInput := admissionInput()
	foreignInput.OperatingMode = domain.ModeUnattended
	foreignInput.Capabilities = domain.NewCapabilitySnapshot(domain.AllRunnerCapabilities...)
	foreignInput.TrustProfileDigest = &profile
	foreignInput.Base.Repo, foreignInput.Base.RepositoryID = "other/repo", 999
	foreignInput.BackupEncryptionWaiver = &domain.BackupEncryptionWaiver{RepositoryID: 424242, Reason: "1a.2"}
	foreignTarget := mustAdmission(t, foreignInput)

	floor := map[domain.OperatingMode]domain.CapabilitySnapshot{
		domain.ModeAttendedDev: domain.NewCapabilitySnapshot(domain.CapPostExitExport),
		domain.ModeUnattended:  domain.NewCapabilitySnapshot(domain.CapPostExitExport),
	}
	approved := []domain.CredentialMode{domain.CredentialSubscriptionContained}
	waiverID := int64(424242)
	backupHealth := healthyBackupHealth()

	cases := []struct {
		name    string
		record  domain.ExecutionAdmission
		policy  domain.AdmissionPolicy
		wantErr error
	}{
		{"admitted", attended, domain.AdmissionPolicy{Floors: floor, ApprovedCredentialModes: approved}, nil},
		{
			"nil floors admit nothing", attended,
			domain.AdmissionPolicy{},
			domain.ErrUnknownAdmissionFloor,
		},
		{
			"mode without a floor", unattended,
			domain.AdmissionPolicy{Floors: map[domain.OperatingMode]domain.CapabilitySnapshot{
				domain.ModeAttendedDev: nil,
			}},
			domain.ErrUnknownAdmissionFloor,
		},
		{
			"floor raised since admission", attended,
			domain.AdmissionPolicy{Floors: map[domain.OperatingMode]domain.CapabilitySnapshot{
				domain.ModeAttendedDev: domain.NewCapabilitySnapshot(domain.CapWorkspaceSnapshot),
			}},
			domain.ErrCapabilityBelowFloor,
		},
		{
			"unattended with the full class", unattended,
			domain.AdmissionPolicy{
				Floors: floor, ApprovedCredentialModes: approved,
				BackupHealth: &backupHealth,
			},
			nil,
		},
		{
			"unattended with no backup health", unbacked,
			domain.AdmissionPolicy{Floors: floor, ApprovedCredentialModes: approved},
			domain.ErrBackupHealthUnavailable,
		},
		{
			"unattended without networkless export",
			mustAdmission(t, func() domain.ExecutionAdmissionInput {
				in := admissionInput()
				in.OperatingMode = domain.ModeUnattended
				in.TrustProfileDigest = &profile
				return in
			}()),
			domain.AdmissionPolicy{Floors: floor, ApprovedCredentialModes: approved},
			domain.ErrCapabilityBelowFloor,
		},
		{
			"unattended without enforced provider egress",
			mustAdmission(t, func() domain.ExecutionAdmissionInput {
				in := admissionInput()
				in.OperatingMode = domain.ModeUnattended
				in.Capabilities = domain.NewCapabilitySnapshot(
					domain.CapDetachableWorkspace, domain.CapPostExitExport,
					domain.CapReadOnlyRemount, domain.CapNetworklessExport)
				in.TrustProfileDigest = &profile
				return in
			}()),
			domain.AdmissionPolicy{Floors: floor, ApprovedCredentialModes: approved},
			domain.ErrCapabilityBelowFloor,
		},
		{
			"historical waiver matching the operator's", waived,
			domain.AdmissionPolicy{
				Floors: floor, ApprovedCredentialModes: approved,
				BackupEncryptionWaiverRepositoryID: &waiverID,
				BackupHealth:                       &backupHealth,
			},
			nil,
		},
		{
			"historical waiver is inert under encrypted health", waived,
			domain.AdmissionPolicy{
				Floors: floor, ApprovedCredentialModes: approved,
				BackupHealth: &backupHealth,
			},
			nil,
		},
		{
			"waiver covering another target", foreignTarget,
			domain.AdmissionPolicy{Floors: floor, ApprovedCredentialModes: approved, BackupEncryptionWaiverRepositoryID: &waiverID},
			domain.ErrWaiverRepositoryMismatch,
		},
		{
			"unattended under an unapproved credential mode", unattended,
			domain.AdmissionPolicy{Floors: floor},
			domain.ErrCredentialModeNotApproved,
		},
		{
			"attended under an unapproved credential mode", attended,
			domain.AdmissionPolicy{Floors: floor},
			nil,
		},
		{
			"malformed record",
			domain.ExecutionAdmission{},
			domain.AdmissionPolicy{Floors: floor, ApprovedCredentialModes: approved},
			domain.ErrEmptyID,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := domain.AdmittedUnder(tc.record, tc.policy); !errors.Is(err, tc.wantErr) {
				t.Fatalf("AdmittedUnder = %v, want %v", err, tc.wantErr)
			}
		})
	}
}

func TestRequiredCapabilitiesPerClass(t *testing.T) {
	floor := domain.NewCapabilitySnapshot(domain.CapPostExitExport)
	cases := []struct {
		name    string
		mode    domain.OperatingMode
		class   domain.RunnerBackendClass
		want    []domain.RunnerCapability
		wantErr error
	}{
		{
			"unattended ward", domain.ModeUnattended, domain.BackendFreshVMReadOnlyVolumeHandoff,
			[]domain.RunnerCapability{
				domain.CapPostExitExport, domain.CapNetworklessExport, domain.CapEnforcedProviderEgress,
			},
			nil,
		},
		{
			"unattended host verification", domain.ModeUnattended, domain.BackendCredentialFreeHostVerification,
			[]domain.RunnerCapability{domain.CapCredentialFreeHostVerification},
			nil,
		},
		{
			"unattended cordoned", domain.ModeUnattended, domain.BackendCordonedHostProcess,
			[]domain.RunnerCapability{
				domain.CapCordonedDaemonProtection, domain.CapCordonedLaunchDenial,
				domain.CapCordonedRunEndProof, domain.CapCordonedSecretDenial,
			},
			nil,
		},
		{
			"unattended uncordoned simulator", domain.ModeUnattended, domain.BackendUncordonedSimulatorHostProcess,
			[]domain.RunnerCapability{
				domain.CapCordonedDaemonProtection, domain.CapCordonedLaunchDenialOutsideSimulator,
				domain.CapCordonedRunEndProof, domain.CapCordonedSecretDenial,
			},
			nil,
		},
		{
			"unattended uncordoned desktop", domain.ModeUnattended, domain.BackendUncordonedDesktopHostProcess,
			[]domain.RunnerCapability{
				domain.CapCordonedDaemonProtection, domain.CapCordonedLaunchDenial,
				domain.CapCordonedRunEndProof, domain.CapCordonedSecretDenial,
			},
			nil,
		},
		{
			"unattended unregistered class", domain.ModeUnattended, "fake-runner",
			nil, domain.ErrInvalidRunnerBackendClass,
		},
		{
			"unattended zero class", domain.ModeUnattended, "",
			nil, domain.ErrInvalidRunnerBackendClass,
		},
		{
			"attended ward", domain.ModeAttendedDev, domain.BackendFreshVMReadOnlyVolumeHandoff,
			floor, nil,
		},
		{
			"attended host verification", domain.ModeAttendedDev, domain.BackendCredentialFreeHostVerification,
			nil, nil,
		},
		{
			"attended cordoned", domain.ModeAttendedDev, domain.BackendCordonedHostProcess,
			nil, nil,
		},
		{
			"attended uncordoned", domain.ModeAttendedDev, domain.BackendUncordonedSimulatorDesktopHostProcess,
			nil, nil,
		},
		{
			"attended test backend", domain.ModeAttendedDev, "fake-runner",
			floor, nil,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := domain.RequiredCapabilities(tc.mode, tc.class, floor)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("RequiredCapabilities error = %v, want %v", err, tc.wantErr)
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("RequiredCapabilities = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestAdmittedUnderHostVerification(t *testing.T) {
	profile := domain.Digest("sha256:profile-v1")
	backupHealth := healthyBackupHealth()
	policy := domain.AdmissionPolicy{
		Floors: map[domain.OperatingMode]domain.CapabilitySnapshot{
			domain.ModeUnattended: domain.NewCapabilitySnapshot(domain.CapPostExitExport),
		},
		ApprovedCredentialModes: []domain.CredentialMode{domain.CredentialSubscriptionContained},
		BackupHealth:            &backupHealth,
	}
	record := func(backend string, caps ...domain.RunnerCapability) domain.ExecutionAdmission {
		in := admissionInput()
		in.Backend = backend
		in.OperatingMode = domain.ModeUnattended
		in.Capabilities = domain.NewCapabilitySnapshot(caps...)
		in.TrustProfileDigest = &profile
		return mustAdmission(t, in)
	}
	host := string(domain.BackendCredentialFreeHostVerification)

	if err := domain.AdmittedUnder(record(host, domain.CapCredentialFreeHostVerification), policy); err != nil {
		t.Fatalf("declared executor admission = %v, want admitted", err)
	}
	err := domain.AdmittedUnder(record(host), policy)
	if !errors.Is(err, domain.ErrCapabilityBelowFloor) {
		t.Fatalf("undeclared executor admission = %v, want ErrCapabilityBelowFloor", err)
	}
	if !strings.Contains(err.Error(), string(domain.CapCredentialFreeHostVerification)) {
		t.Errorf("refusal %q does not name the missing capability", err)
	}
	if err := domain.AdmittedUnder(record("fake-runner", domain.AllRunnerCapabilities...), policy); !errors.Is(err, domain.ErrInvalidRunnerBackendClass) {
		t.Errorf("unregistered unattended class = %v, want ErrInvalidRunnerBackendClass", err)
	}
}

func TestAdmittedUnderCordoned(t *testing.T) {
	profile := domain.Digest("sha256:profile-v1")
	backupHealth := healthyBackupHealth()
	policy := domain.AdmissionPolicy{
		Floors: map[domain.OperatingMode]domain.CapabilitySnapshot{
			domain.ModeUnattended: domain.NewCapabilitySnapshot(domain.CapPostExitExport),
		},
		ApprovedCredentialModes: []domain.CredentialMode{domain.CredentialSubscriptionContained},
		BackupHealth:            &backupHealth,
	}
	cordon := []domain.RunnerCapability{
		domain.CapCordonedSecretDenial,
		domain.CapCordonedLaunchDenial,
		domain.CapCordonedDaemonProtection,
		domain.CapCordonedRunEndProof,
	}
	record := func(caps ...domain.RunnerCapability) domain.ExecutionAdmission {
		in := admissionInput()
		in.Backend = string(domain.BackendCordonedHostProcess)
		in.EgressProfile = domain.EgressHostOpen
		in.OperatingMode = domain.ModeUnattended
		in.Capabilities = domain.NewCapabilitySnapshot(caps...)
		in.TrustProfileDigest = &profile
		return mustAdmission(t, in)
	}

	if err := domain.AdmittedUnder(record(cordon...), policy); err != nil {
		t.Fatalf("cordoned admission declaring the four = %v, want admitted", err)
	}
	err := domain.AdmittedUnder(record(cordon[:3]...), policy)
	if !errors.Is(err, domain.ErrCapabilityBelowFloor) {
		t.Fatalf("cordoned admission without %q = %v, want ErrCapabilityBelowFloor", cordon[3], err)
	}
	if !strings.Contains(err.Error(), string(cordon[3])) {
		t.Errorf("refusal %q does not name the missing capability", err)
	}
}

func TestUncordonedAdmissionNeverOnTheDaemonsHost(t *testing.T) {
	uncordoned := func(host domain.ExecutionHostID) domain.ExecutionAdmissionInput {
		in := admissionInput()
		in.Backend = string(domain.BackendUncordonedSimulatorHostProcess)
		in.EgressProfile = domain.EgressHostOpen
		in.ExecutionHostID = host
		return in
	}
	for _, host := range []domain.ExecutionHostID{domain.DaemonHostID, ""} {
		if _, err := domain.NewExecutionAdmission(uncordoned(host)); !errors.Is(err, domain.ErrUncordonedOnDaemonOwnerHost) {
			t.Errorf("uncordoned admission on host %q = %v, want ErrUncordonedOnDaemonOwnerHost", host, err)
		}
	}
	if _, err := domain.NewExecutionAdmission(uncordoned("studio")); err != nil {
		t.Errorf("uncordoned admission on another host = %v, want accepted", err)
	}
	ward := uncordoned("studio")
	ward.EgressProfile = domain.EgressProviderOnly
	if _, err := domain.NewExecutionAdmission(ward); !errors.Is(err, domain.ErrInvalidEgressProfile) {
		t.Errorf("uncordoned admission under provider_only = %v, want ErrInvalidEgressProfile", err)
	}
}

func TestAdmittedUnderDoesNotMutateTheFloor(t *testing.T) {
	in := admissionInput()
	in.OperatingMode = domain.ModeUnattended
	in.Capabilities = domain.NewCapabilitySnapshot(domain.AllRunnerCapabilities...)
	profile := domain.Digest("sha256:profile-v1")
	in.TrustProfileDigest = &profile
	record := mustAdmission(t, in)

	configured := domain.NewCapabilitySnapshot(domain.CapPostExitExport, domain.CapDetachableWorkspace)
	backupHealth := healthyBackupHealth()
	policy := domain.AdmissionPolicy{
		Floors: map[domain.OperatingMode]domain.CapabilitySnapshot{
			domain.ModeUnattended: configured,
		},
		ApprovedCredentialModes: []domain.CredentialMode{domain.CredentialSubscriptionContained},
		BackupHealth:            &backupHealth,
	}
	before := slices.Clone(configured)
	if err := domain.AdmittedUnder(record, policy); err != nil {
		t.Fatalf("AdmittedUnder: %v", err)
	}
	if !slices.Equal(policy.Floors[domain.ModeUnattended], before) {
		t.Fatalf("floor mutated to %v, want %v", policy.Floors[domain.ModeUnattended], before)
	}
}

func exportInput(a domain.ExecutionAdmission) domain.ExecutionExportInput {
	return domain.ExecutionExportInput{
		InvocationID: a.InvocationID, AdmissionID: a.ID,
		ObservedBaseSHA: a.Base.BaseSHA, HeadSHA: "cafebabe",
		ManifestDigest: "sha256:manifest",
		RecordedAt:     time.Date(2026, 1, 2, 4, 4, 5, 0, time.UTC),
	}
}

func TestExecutionExportValidate(t *testing.T) {
	a := mustAdmission(t, admissionInput())
	empty := domain.Digest("")
	cases := []struct {
		name    string
		mutate  func(*domain.ExecutionExportInput)
		wantErr error
	}{
		{"valid", func(*domain.ExecutionExportInput) {}, nil},
		{"no invocation", func(in *domain.ExecutionExportInput) { in.InvocationID = "" }, domain.ErrEmptyID},
		{"no admission", func(in *domain.ExecutionExportInput) { in.AdmissionID = "" }, domain.ErrEmptyID},
		{"no observed base", func(in *domain.ExecutionExportInput) { in.ObservedBaseSHA = "" }, domain.ErrEmptyField},
		{"no head", func(in *domain.ExecutionExportInput) { in.HeadSHA = "" }, domain.ErrEmptyField},
		{"no manifest", func(in *domain.ExecutionExportInput) { in.ManifestDigest = "" }, domain.ErrEmptyField},
		{"empty evidence digest", func(in *domain.ExecutionExportInput) {
			in.EvidenceManifestDigest = &empty
		}, domain.ErrEmptyField},
		{"no recorded_at", func(in *domain.ExecutionExportInput) { in.RecordedAt = time.Time{} }, domain.ErrMissingTimestamp},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := exportInput(a)
			tc.mutate(&in)
			_, err := domain.NewExecutionExport(in)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("NewExecutionExport = %v, want %v", err, tc.wantErr)
			}
		})
	}
}

func TestValidateExportBinding(t *testing.T) {
	a := mustAdmission(t, admissionInput())
	valid, err := domain.NewExecutionExport(exportInput(a))
	if err != nil {
		t.Fatal(err)
	}
	if err := domain.ValidateExportBinding(a, valid); err != nil {
		t.Fatalf("matching export must bind: %v", err)
	}

	cases := []struct {
		name    string
		mutate  func(*domain.ExecutionExportInput)
		wantErr error
	}{
		{"other invocation", func(in *domain.ExecutionExportInput) {
			in.InvocationID = "inv-other"
		}, domain.ErrParentKeyMismatch},
		{"other admission", func(in *domain.ExecutionExportInput) {
			in.AdmissionID = "sha256:other"
		}, domain.ErrParentKeyMismatch},
		{"other base", func(in *domain.ExecutionExportInput) {
			in.ObservedBaseSHA = "0ther"
		}, domain.ErrExportBaseMismatch},
		{
			"recorded before admission", func(in *domain.ExecutionExportInput) {
				in.RecordedAt = a.AdmittedAt.Add(-time.Second)
			}, domain.ErrTimestampOutOfOrder,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := exportInput(a)
			tc.mutate(&in)
			x, err := domain.NewExecutionExport(in)
			if err != nil {
				t.Fatalf("NewExecutionExport: %v", err)
			}
			if err := domain.ValidateExportBinding(a, x); !errors.Is(err, tc.wantErr) {
				t.Fatalf("ValidateExportBinding = %v, want %v", err, tc.wantErr)
			}
		})
	}
}

func TestCurrentImportStartValidateAndBinding(t *testing.T) {
	a := mustAdmission(t, admissionInput())
	valid := domain.CurrentImportStart{InvocationID: a.InvocationID, AdmissionID: a.ID}
	if err := valid.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	if err := domain.ValidateCurrentImportStartBinding(a, valid); err != nil {
		t.Fatalf("ValidateCurrentImportStartBinding: %v", err)
	}
	for _, tc := range []struct {
		name    string
		start   domain.CurrentImportStart
		wantErr error
	}{
		{"no invocation", domain.CurrentImportStart{AdmissionID: a.ID}, domain.ErrEmptyID},
		{"no admission", domain.CurrentImportStart{InvocationID: a.InvocationID}, domain.ErrEmptyID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.start.Validate(); !errors.Is(err, tc.wantErr) {
				t.Fatalf("Validate = %v, want %v", err, tc.wantErr)
			}
		})
	}
	foreign := valid
	foreign.AdmissionID = "sha256:other"
	if err := domain.ValidateCurrentImportStartBinding(a, foreign); !errors.Is(err, domain.ErrParentKeyMismatch) {
		t.Fatalf("foreign binding = %v, want parent mismatch", err)
	}
}

func validExportRejectionInput(a domain.ExecutionAdmission) domain.ExportRejectionInput {
	return domain.ExportRejectionInput{
		InvocationID: a.InvocationID,
		AdmissionID:  a.ID,
		Findings: []domain.ExportRejectionFinding{
			{Kind: "secret", Path: "config.yaml", Rule: "aws_key", Line: 12, Detail: "match"},
			{Kind: "allowlist_violation", Path: "dist/bundle.js"},
		},
		TotalFindings: 2,
		RecordedAt:    a.AdmittedAt.Add(time.Minute),
	}
}

func TestNewExportRejectionValidates(t *testing.T) {
	a := mustAdmission(t, admissionInput())
	cases := []struct {
		name    string
		mutate  func(in *domain.ExportRejectionInput)
		wantErr error
	}{
		{"no invocation", func(in *domain.ExportRejectionInput) { in.InvocationID = "" }, domain.ErrEmptyID},
		{"no admission", func(in *domain.ExportRejectionInput) { in.AdmissionID = "" }, domain.ErrEmptyID},
		{"no findings", func(in *domain.ExportRejectionInput) { in.Findings = nil }, domain.ErrExportRejectionEmpty},
		{"finding without kind", func(in *domain.ExportRejectionInput) {
			in.Findings = []domain.ExportRejectionFinding{{Path: "x"}}
		}, domain.ErrEmptyField},
		{"finding path and path_hex", func(in *domain.ExportRejectionInput) {
			in.Findings = []domain.ExportRejectionFinding{{Kind: "invalid_path_entry", Path: "x", PathHex: "6162"}}
		}, domain.ErrFindingPathConflict},
		{"zero time", func(in *domain.ExportRejectionInput) { in.RecordedAt = time.Time{} }, domain.ErrMissingTimestamp},
		{"total below retained", func(in *domain.ExportRejectionInput) { in.TotalFindings = 1 }, domain.ErrOutcomeInconsistent},
		{"truncated subset ok", func(in *domain.ExportRejectionInput) { in.TotalFindings = 9999 }, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := validExportRejectionInput(a)
			tc.mutate(&in)
			if _, err := domain.NewExportRejection(in); !errors.Is(err, tc.wantErr) {
				t.Fatalf("NewExportRejection = %v, want %v", err, tc.wantErr)
			}
		})
	}
}

func TestExportRejectionValidateRejectsNonUTC(t *testing.T) {
	a := mustAdmission(t, admissionInput())
	in := validExportRejectionInput(a)
	r := domain.ExportRejection{
		InvocationID: in.InvocationID, AdmissionID: in.AdmissionID,
		Findings: in.Findings, TotalFindings: in.TotalFindings,
		RecordedAt: in.RecordedAt.In(time.FixedZone("east", 3600)),
	}
	if err := r.Validate(); !errors.Is(err, domain.ErrTimestampNotUTC) {
		t.Fatalf("Validate = %v, want %v", err, domain.ErrTimestampNotUTC)
	}
}

func TestNewExportRejectionNormalizesTime(t *testing.T) {
	a := mustAdmission(t, admissionInput())
	in := validExportRejectionInput(a)
	in.RecordedAt = a.AdmittedAt.Add(time.Minute).In(time.FixedZone("east", 3600))
	r, err := domain.NewExportRejection(in)
	if err != nil {
		t.Fatalf("NewExportRejection: %v", err)
	}
	if r.RecordedAt.Location() != time.UTC {
		t.Fatalf("recorded_at location = %v, want UTC", r.RecordedAt.Location())
	}
	body, err := json.Marshal(r)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var round domain.ExportRejection
	if err := json.Unmarshal(body, &round); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if err := round.Validate(); err != nil {
		t.Fatalf("round-trip Validate: %v", err)
	}
}

func TestValidateExportRejectionBinding(t *testing.T) {
	a := mustAdmission(t, admissionInput())
	cases := []struct {
		name    string
		mutate  func(in *domain.ExportRejectionInput)
		wantErr error
	}{
		{"ok", func(*domain.ExportRejectionInput) {}, nil},
		{"foreign admission", func(in *domain.ExportRejectionInput) {
			in.AdmissionID = domain.Digest("sha256:" + strings.Repeat("ab", 32))
		}, domain.ErrParentKeyMismatch},
		{"recorded before admission", func(in *domain.ExportRejectionInput) {
			in.RecordedAt = a.AdmittedAt.Add(-time.Second)
		}, domain.ErrTimestampOutOfOrder},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := validExportRejectionInput(a)
			tc.mutate(&in)
			r, err := domain.NewExportRejection(in)
			if err != nil {
				t.Fatalf("NewExportRejection: %v", err)
			}
			if err := domain.ValidateExportRejectionBinding(a, r); !errors.Is(err, tc.wantErr) {
				t.Fatalf("ValidateExportRejectionBinding = %v, want %v", err, tc.wantErr)
			}
		})
	}
}
