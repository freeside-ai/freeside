package daemoncompose

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/exec/fake"
	"github.com/freeside-ai/freeside/daemon/internal/exportscan"
	"github.com/freeside-ai/freeside/daemon/internal/reviewjournal"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
	"github.com/freeside-ai/freeside/daemon/internal/wardstore"
)

type unusedWardRuntime struct{ ward.Runtime }

type unusedVolumeLeaser struct {
	ward.CodexReviewVolumeLifecycleLeaser
}

func TestWardedReviewSourcesNeverLaunch(t *testing.T) {
	t.Parallel()
	const image = "example.test/review@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	for _, tc := range []struct {
		name      string
		harness   domain.HarnessClientKind
		auth      runnerio.CodexAuthMode
		lifecycle func(ward.Runtime, ward.Config, ward.RuntimeResourceAuthorizer) (*ward.CodexReviewLifecycle, error)
		digest    func(ward.CodexReviewConfig, int64, ward.CodexAuthMode, domain.AuthIdentityID, string) (domain.Digest, error)
	}{
		{
			"claude, routed or shadow", domain.HarnessClientClaudeCode, runnerio.CodexAuthSetupToken,
			ward.NewClaudeReviewLifecycle, ward.ClaudeReviewConfigurationDigest,
		},
		{
			"codex", domain.HarnessClientCodexCLI, runnerio.CodexAuthSubscription,
			ward.NewCodexReviewLifecycle, ward.CodexReviewConfigurationDigest,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			adapters, err := wardstore.New(storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{}))
			if err != nil {
				t.Fatal(err)
			}
			lifecycle, err := tc.lifecycle(unusedWardRuntime{}, ward.Config{
				ProviderEndpoints: []string{"api.example.test:443"},
				ExporterImage:     image, ExporterCommand: []string{"export"},
				ExportRoot: t.TempDir(), ScratchParent: t.TempDir(), Scanner: exportscan.Scanner{},
			}, nil)
			if err != nil {
				t.Fatal(err)
			}
			provider, ok := reviewjournal.LookupRoutedReviewProvider(tc.harness)
			if !ok {
				t.Fatalf("no review provider for %s", tc.harness)
			}
			review := RoutedReviewConfig(provider, ward.CodexReviewConfig{
				WorkspaceTarget: "/workspace/project", ProviderEndpoints: []string{"api.example.test:443"},
				ApprovedImage: image, ObserverImage: image, Model: "review-model", ReasoningEffort: "high",
				Journal: adapters.Journal, VolumeLifecycleLeaser: unusedVolumeLeaser{},
			})
			digest, err := tc.digest(review, 512, tc.auth, "identity", "operator")
			if err != nil {
				t.Fatal(err)
			}
			source, err := newWardedReviewSource(ClaudeDriverConfig{ReviewProvider: provider}, ward.CodexReviewSourceConfig{
				Lifecycle: lifecycle, Review: review, Journal: adapters.Journal, WorkspaceSizeMB: 512,
				AuthMode: tc.auth, AuthIdentityID: "identity", AuthSnapshot: "snapshot",
				InstructionArtifacts: reviewInstructionBlobs{}, ConfigurationDigest: digest, CostOwner: "operator",
			}, lifecycle)
			if err != nil {
				t.Fatal(err)
			}

			const fresh, requested = domain.InvocationID("review-fresh"), domain.InvocationID("review-requested")
			if err := source.RequestReview(ctx, fresh, wardedReviewRequest(t, fresh)); !errors.Is(err, domain.ErrWardRetired) {
				t.Fatalf("a new warded review = %v, want ErrWardRetired", err)
			}
			if err := adapters.Journal.PutCodexReviewRequest(ctx, string(requested), wardedReviewRequest(t, requested)); err != nil {
				t.Fatal(err)
			}
			if _, err := source.Inspect(ctx, requested); !errors.Is(err, domain.ErrWardRetired) {
				t.Fatalf("inspecting a requested warded review = %v, want ErrWardRetired", err)
			}
		})
	}
}

func wardedReviewRequest(t *testing.T, id domain.InvocationID) exec.ReviewRequest {
	t.Helper()
	_, instructions, err := exec.ComposeCodexReviewInstructions(exec.ReviewHostInstructionInput{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return exec.ReviewRequest{
		RunID: "run-1", Round: 1, Repo: "owner/repo", RepositoryID: 42,
		BaseRef: "main", BaseSHA: strings.Repeat("a", 40), HeadSHA: strings.Repeat("c", 40),
		Workspace: t.TempDir(), Verification: exec.ReviewVerificationEvidence{
			Outcome:                domain.VerificationPassed,
			RecipeDigest:           domain.Digest("sha256:" + strings.Repeat("c", 64)),
			EvidenceSnapshotDigest: domain.Digest("sha256:" + strings.Repeat("d", 64)),
		},
		Instructions: instructions, RequestedAt: time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC),
		Admission: fake.ReviewAdmission(domain.RoleReviewer, "run-1", id),
	}
}
