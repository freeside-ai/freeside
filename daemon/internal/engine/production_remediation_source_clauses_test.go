package engine

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/importer"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

func TestRemediationSourceReadsTheAdvisoryStanceFromTheBoundProfile(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                 string
		stance               domain.AutomationChangePolicy
		importedFinding      bool
		authorizationFinding bool
		refuse               bool
	}{
		{"advisory profile accepts the workflow finding", domain.AutomationChangesAdvisory, true, true, false},
		{"block profile accepts a source with no workflow finding", domain.AutomationChangesBlocked, false, false, false},
		{"block profile refuses the imported workflow finding", domain.AutomationChangesBlocked, true, false, true},
		{"block profile refuses the authorized advisory finding", domain.AutomationChangesBlocked, false, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			st := storetest.Open(t, filepath.Join(t.TempDir(), "store.db"), store.Options{})
			const (
				runID = domain.RunID("run-remediation-stance")
				repo  = "owner/repo"
			)
			baseSHA := strings.Repeat("1", 40)
			headSHA := strings.Repeat("2", 40)
			recipe := adjudicationDigest("7")
			at := time.Date(2026, 8, 24, 4, 0, 0, 0, time.UTC)
			profile, err := domain.NewAutomationTrustProfile(domain.AutomationTrustProfileInput{
				Repo: repo, RepositoryID: 1,
				PRExecution:                domain.PRExecutionAuditedSameRepo,
				CandidateAutomationChanges: tc.stance,
				PRGitHubTokenPermissions:   domain.TokenPermissionsReadOnly,
				CommitPlan:                 domain.CommitPlanPlanPreferred,
				MessageRuleset:             domain.MessageRulesetGitHub1,
				WorkflowAuditDigest:        "sha256:workflow-audit",
				Review:                     domain.ReviewSettings{Mode: domain.ReviewFreesideInvoked, ConfigDigest: "sha256:review"},
			})
			if err != nil {
				t.Fatal(err)
			}
			workflowEdit := importer.Finding{
				Path: ".github/workflows/ci.yml", Kind: importer.FindingAutomationControlPath,
			}
			imported := importer.Result{CommitSHA: headSHA, TreeSHA: strings.Repeat("3", 40)}
			if tc.importedFinding {
				imported.Findings = []importer.Finding{workflowEdit}
			}
			var authorized []domain.CandidateFinding
			if tc.authorizationFinding {
				authorized = []domain.CandidateFinding{workflowEdit.Candidate(domain.AutomationChangesAdvisory)}
			}
			importDigest, err := digestJSON(imported)
			if err != nil {
				t.Fatal(err)
			}
			evidence, err := domain.ComputeEvidenceSnapshotDigest(nil)
			if err != nil {
				t.Fatal(err)
			}
			authorization, err := domain.NewCandidateAuthorization(domain.CandidateAuthorizationInput{
				Repo: repo, BaseSHA: baseSHA, HeadSHA: headSHA,
				ImportResultDigest: importDigest, VerificationRecipeDigest: recipe,
				EvidenceSnapshotDigest: evidence, VerificationOutcome: domain.VerificationPassed,
				Findings:           authorized,
				TrustProfileDigest: profile.ProfileDigest,
				InvocationID:       productionVerificationInvocationID(runID),
				CreatedAt:          at,
			})
			if err != nil {
				t.Fatal(err)
			}
			request := remediationInvocationRequest{Round: 1, BaseSHA: baseSHA, HeadSHA: headSHA}
			task := productionPublicationTask{
				RunID: runID, HeadSHA: headSHA,
				ProducingInvocationID: remediationInvocationID(runID, 1),
			}
			payload, err := json.Marshal(productionVerificationCheckpoint{
				Version: productionVerificationVersion, TaskKey: task.intentKey(), HeadSHA: headSHA,
				Imported: imported, Authorization: authorization,
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := st.WriteInternal(ctx, func(tx *store.InternalTx) error {
				if err := tx.RecordTrustProfile(ctx, profile, at); err != nil {
					return err
				}
				if err := tx.RecordCandidateAuthorization(ctx, authorization); err != nil {
					return err
				}
				_, _, err := tx.RecordInbox(ctx,
					productionVerificationCheckpointKey(runID, headSHA, ""),
					productionVerificationCheckpointKind, payload)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			binding := productionBinding{
				admission: domain.ExecutionAdmission{Base: domain.BaseRevision{
					Repo: repo, RepositoryID: 1, BaseRef: "main", BaseSHA: baseSHA,
				}},
				profile:       profile,
				recipeBinding: &domain.RecipeBinding{RecipeDigest: recipe},
				remediation:   &authenticatedRemediationTransition{request: request},
			}
			w := &productionPublicationWorkflow{store: st}
			tree, err := w.loadRemediationSourceTree(ctx, task, binding, t.TempDir())
			if !tc.refuse {
				if err != nil || tree != imported.TreeSHA {
					t.Fatalf("loadRemediationSourceTree = %q, %v; want the checkpoint's tree", tree, err)
				}
				return
			}
			if !errors.Is(err, errRemediationSourceIdentity) || !errors.Is(err, domain.ErrParentKeyMismatch) {
				t.Fatalf("loadRemediationSourceTree = %q, %v; want a source identity refusal under the bound block stance", tree, err)
			}
		})
	}
}
