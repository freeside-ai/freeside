package engine

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
)

func admissionRulesEnvironment(profile domain.EgressProfile) AdmissionEnvironment {
	return AdmissionEnvironment{
		PromptPackageDigest: domain.Digest("sha256:" + strings.Repeat("1", 64)),
		VendorInstructions: VendorInstructionConfig{
			Vendor:   domain.AgentVendorClaude,
			Delivery: domain.VendorInstructionDeliveryAppendFile,
			HostPath: "/nonexistent/freeside-test-claude-instructions",
		},
		EgressProfile: profile,
	}
}

func admissionRulesSelection() *AgentSelection {
	return &AgentSelection{
		LineupRevision:  domain.Digest("sha256:" + strings.Repeat("2", 64)),
		Launch:          func(domain.RoleName) (domain.LaunchSpec, error) { return domain.LaunchSpec{}, nil },
		EffectiveEgress: []string{"api.anthropic.com"},
		AttemptBudget:   time.Minute,
	}
}

func TestWithAdmissionPromisesOneIdentityShapePerComposition(t *testing.T) {
	t.Parallel()
	identity := domain.AuthIdentityID("auth-1")
	for _, tc := range []struct {
		name     string
		profile  domain.EgressProfile
		identity *domain.AuthIdentityID
		agents   *AgentSelection
		refusal  string
	}{
		{"provider profile with no identity", domain.EgressProviderOnly, nil, nil, "has no auth identity"},
		{"registry profile with no identity", domain.EgressProviderRegistry, nil, nil, "has no auth identity"},
		{"web profile with no identity", domain.EgressProviderWebRead, nil, nil, "has no auth identity"},
		{"clean verification with an identity", domain.EgressCleanVerification, &identity, nil, "retains an auth identity"},
		{"lineup beside a configured identity", domain.EgressProviderOnly, &identity, admissionRulesSelection(), "are exclusive"},
		{"provider profile with its identity", domain.EgressProviderOnly, &identity, nil, ""},
		{"provider profile through the lineup", domain.EgressProviderOnly, nil, admissionRulesSelection(), ""},
		{"clean verification with none", domain.EgressCleanVerification, nil, nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			env := admissionRulesEnvironment(tc.profile)
			env.AuthIdentityID, env.Agents = tc.identity, tc.agents
			err := WithAdmission(stageInputBackend{}, nil, env, time.Now)(&Engine{})
			if tc.refusal == "" {
				if err != nil {
					t.Fatalf("WithAdmission() = %v, want the shape admitted", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.refusal) {
				t.Fatalf("WithAdmission() = %v, want it refused as %q", err, tc.refusal)
			}
		})
	}
}

func TestWithAdmissionDetachesTheCallersConfiguration(t *testing.T) {
	t.Parallel()
	identity := domain.AuthIdentityID("auth-1")
	waiver := domain.BackupEncryptionWaiver{RepositoryID: 7, Reason: "phase 1A.2"}
	enforceable := []domain.EgressProfile{domain.EgressProviderOnly, domain.EgressProviderRegistry}
	floor := []exec.Capability{exec.CapPostExitExport}
	env := admissionRulesEnvironment(domain.EgressProviderOnly)
	env.AuthIdentityID, env.BackupEncryptionWaiver, env.EnforceableEgressProfiles = &identity, &waiver, enforceable
	e := &Engine{}
	if err := WithAdmission(stageInputBackend{}, floor, env, time.Now)(e); err != nil {
		t.Fatal(err)
	}
	identity, waiver.RepositoryID = "auth-2", 8
	enforceable[1], floor[0] = domain.EgressProviderWebRead, exec.Capability("weakened")
	got := e.admission
	if *got.environment.AuthIdentityID != "auth-1" || got.environment.BackupEncryptionWaiver.RepositoryID != 7 ||
		got.environment.EnforceableEgressProfiles[1] != domain.EgressProviderRegistry || got.floor[0] != exec.CapPostExitExport {
		t.Fatalf("admitter followed the caller's later edits: identity %s, waiver %d, enforceable %v, floor %v",
			*got.environment.AuthIdentityID, got.environment.BackupEncryptionWaiver.RepositoryID,
			got.environment.EnforceableEgressProfiles, got.floor)
	}

	selection := admissionRulesSelection()
	env = admissionRulesEnvironment(domain.EgressProviderOnly)
	env.Agents = selection
	e = &Engine{}
	if err := WithAdmission(stageInputBackend{}, nil, env, time.Now)(e); err != nil {
		t.Fatal(err)
	}
	selection.EffectiveEgress[0], selection.AttemptBudget = "attacker.example", time.Hour
	if agents := e.admission.environment.Agents; agents.EffectiveEgress[0] != "api.anthropic.com" || agents.AttemptBudget != time.Minute {
		t.Fatalf("admitter's lineup followed the caller's later edits: %+v", agents)
	}
}

func TestOperatorInputRefusalIsOnlyTheAttachmentListRules(t *testing.T) {
	t.Parallel()
	for _, rule := range []error{
		domain.ErrTaskAttachmentTooLarge, domain.ErrTaskAttachmentsTooLarge, domain.ErrTooManyTaskAttachments,
		domain.ErrInvalidTaskAttachmentName, domain.ErrTaskAttachmentNameConflict,
	} {
		if !operatorInputRefusal(fmt.Errorf("snapshot: %w", rule)) {
			t.Errorf("%v is a list rule's refusal, but reads as another fault", rule)
		}
	}
	for _, fault := range []error{
		domain.ErrEmptyID, errors.New("blob not found"), domain.ErrParentKeyMismatch,
	} {
		if operatorInputRefusal(fmt.Errorf("snapshot: %w", fault)) {
			t.Errorf("%v reads as a refusal of the attachment list", fault)
		}
	}
}

func TestAdmissionSettingsRevisionsAreNoneOrAWholePair(t *testing.T) {
	t.Parallel()
	if got, err := admissionSettingsRevisions(0, 0); err != nil || got != nil {
		t.Fatalf("a composition from a file or flags = %+v, %v; want no revisions", got, err)
	}
	if got, err := admissionSettingsRevisions(5, 3); err != nil || got == nil || *got != (domain.SettingsRevisions{Instance: 5, Project: 3}) {
		t.Fatalf("a stored pair = %+v, %v; want it recorded", got, err)
	}
	for _, half := range [][2]int{{5, 0}, {0, 3}} {
		if got, err := admissionSettingsRevisions(half[0], half[1]); !errors.Is(err, domain.ErrNonPositive) || got != nil {
			t.Fatalf("half pair %v = %+v, %v; want it refused", half, got, err)
		}
	}
}

func TestWriterClassRemedyNamesTheSettingsThatResolveThePinnedClass(t *testing.T) {
	t.Parallel()
	setting := map[bool]string{false: "off", true: "on"}
	for _, tc := range []struct {
		class              domain.RunnerBackendClass
		simulator, desktop bool
	}{
		{domain.BackendCordonedHostProcess, false, false},
		{domain.BackendUncordonedSimulatorHostProcess, true, false},
		{domain.BackendUncordonedDesktopHostProcess, false, true},
		{domain.BackendUncordonedSimulatorDesktopHostProcess, true, true},
	} {
		got := writerClassRemedy(tc.class)
		for _, want := range []string{
			"simulator setting " + setting[tc.simulator], "desktop_control setting " + setting[tc.desktop],
		} {
			if !strings.Contains(got, want) {
				t.Errorf("remedy for %s = %q, want it to name %q", tc.class, got, want)
			}
		}
		resolved, uncordoned := domain.UncordonedClass(tc.simulator, tc.desktop)
		if !uncordoned {
			resolved = domain.BackendCordonedHostProcess
		}
		if resolved != tc.class {
			t.Errorf("remedy for %s names settings that resolve %s", tc.class, resolved)
		}
	}
	warded := writerClassRemedy(domain.BackendFreshVMReadOnlyVolumeHandoff)
	if want := "Set the writer class to " + string(domain.BackendFreshVMReadOnlyVolumeHandoff); warded != want {
		t.Errorf("remedy for the ward = %q, want %q", warded, want)
	}
}

func TestDiscussionFilesAreNamedForTheirSniffedType(t *testing.T) {
	t.Parallel()
	for mediaType, want := range map[domain.TaskAttachmentMediaType]string{
		domain.TaskAttachmentMediaPNG:         "png",
		domain.TaskAttachmentMediaJPEG:        "jpg",
		domain.TaskAttachmentMediaGIF:         "gif",
		domain.TaskAttachmentMediaWebP:        "webp",
		domain.TaskAttachmentMediaOctetStream: "bin",
	} {
		if got := discussionExtension(mediaType); got != want {
			t.Errorf("discussionExtension(%s) = %q, want %q", mediaType, got, want)
		}
	}
}

func TestAWaivedAdmissionsNoticeIsOneVisibleItemTheWaiverSupersedes(t *testing.T) {
	t.Parallel()
	run := domain.Run{ID: "run-1", ProjectID: "proj-1"}
	waiver := domain.BackupEncryptionWaiver{RepositoryID: 42, Reason: "temporary operator waiver"}
	createdAt := time.Date(2026, 8, 14, 1, 2, 3, 0, time.UTC)
	item, err := waivedPostureItem(run, "inv-1", waiver, createdAt)
	if err != nil {
		t.Fatal(err)
	}
	replayed, err := waivedPostureItem(run, "inv-1", waiver, createdAt.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if replayed.ID != item.ID {
		t.Fatalf("a replayed dispatch raised %s beside %s, want the same item", replayed.ID, item.ID)
	}
	if other, err := waivedPostureItem(run, "inv-2", waiver, createdAt); err != nil || other.ID == item.ID {
		t.Fatalf("another admission's notice = %s, %v; want its own item", other.ID, err)
	}
	if item.Status != domain.StatusOpen || item.Type != domain.AttentionSystemHealth {
		t.Fatalf("notice = %s %s, want an open system_health item", item.Status, item.Type)
	}
	if item.BlockingSupersession == nil || item.BlockingSupersession.Kind != domain.SupersessionBackupEncryptionWaiver ||
		item.BlockingSupersession.RepositoryID != waiver.RepositoryID {
		t.Fatalf("supersession = %+v, want the waiver naming repository %d", item.BlockingSupersession, waiver.RepositoryID)
	}
	if !slices.Contains(item.RequestedDecision, domain.ActionStopUnattended) {
		t.Fatalf("actions = %v, want stop_unattended offered", item.RequestedDecision)
	}
}
