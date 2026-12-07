package engine

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

const (
	closureStoreRepo    = "owner/repo"
	closureStoreRepoID  = int64(123)
	closureStoreIssue   = 7
	closureStoreHead    = "head000000000000000000000000000000000000"
	closureStoreBaseRef = "main"
	closureStoreBaseSHA = "base000000000000000000000000000000000000"
	closureStoreProject = domain.ProjectID("proj-1")
)

func seedClosureChain(t *testing.T, runID domain.RunID, keys ...domain.PolicyKey) (*store.Store, domain.ResolvedPolicy, domain.TaskID) {
	source := &domain.SpecificationSource{
		Kind: domain.SpecificationSourceIssueSubject,
		IssueSubject: &domain.IssueSubjectRef{
			Repo: closureStoreRepo, RepositoryID: closureStoreRepoID, IssueNumber: closureStoreIssue,
		},
	}
	return seedClosureChainWithSource(t, runID, source, keys...)
}

func closureHumanGateKey() domain.PolicyKey {
	return domain.PolicyKey{
		Key: policySourceIssueClosureGate, Value: "true",
		Provenance: domain.KeyProvenance{Source: domain.ProvenanceOverride, Digest: domain.Digest("sha256:" + strings.Repeat("b", 64))},
	}
}

func seedClosureChainWithSource(
	t *testing.T, runID domain.RunID, source *domain.SpecificationSource, keys ...domain.PolicyKey,
) (*store.Store, domain.ResolvedPolicy, domain.TaskID) {
	t.Helper()
	s := storetest.Open(t, filepath.Join(t.TempDir(), "store.db"), store.Options{})
	policy, taskID := seedClosureRows(t, s, runID, source, keys...)
	return s, policy, taskID
}

func seedClosureRows(
	t *testing.T, s *store.Store, runID domain.RunID, source *domain.SpecificationSource, keys ...domain.PolicyKey,
) (domain.ResolvedPolicy, domain.TaskID) {
	t.Helper()
	ctx := context.Background()
	at := time.Date(2026, 9, 22, 12, 0, 0, 0, time.UTC)
	policy, err := domain.NewResolvedPolicy(runID, append([]domain.PolicyKey{{
		Key: "paths", Value: "daemon/",
		Provenance: domain.KeyProvenance{Source: domain.ProvenanceOverride, Digest: domain.Digest("sha256:" + strings.Repeat("a", 64))},
	}}, keys...))
	if err != nil {
		t.Fatalf("resolved policy: %v", err)
	}
	var taskID domain.TaskID
	if err := s.Write(ctx, func(tx *store.WriteTx) error {
		if err := tx.RegisterProject(ctx, domain.Project{ID: closureStoreProject, Repo: closureStoreRepo, RepositoryID: closureStoreRepoID}); err != nil {
			return err
		}
		if source != nil {
			task, err := tx.GetOrCreateTask(ctx, closureStoreProject, *source)
			if err != nil {
				return err
			}
			taskID = task.ID
		}
		if err := tx.PutRun(ctx, domain.Run{
			ID: runID, ProjectID: closureStoreProject, TaskID: taskID,
			SpecDigest: domain.Digest("sha256:" + strings.Repeat("c", 64)), PolicyDigest: policy.Digest, Stages: []domain.Stage{},
		}); err != nil {
			return err
		}
		if taskID == "" {
			run, err := tx.GetRun(ctx, runID)
			if err != nil {
				return err
			}
			taskID = run.TaskID
		}
		if err := tx.PutResolvedPolicy(ctx, policy); err != nil {
			return err
		}
		declaration, err := domain.NewWorkUnitDeclaration(domain.WorkUnitDeclarationInput{
			CompletionCriterion: domain.CompletionBoundPRMerged,
			DeclaredPaths:       domain.CanonicalDeclaredPaths(policy),
		}, runID, closureStoreProject, at.Add(-time.Hour))
		if err != nil {
			return err
		}
		return tx.RecordWorkUnitDeclaration(ctx, declaration)
	}); err != nil {
		t.Fatalf("seed closure chain: %v", err)
	}
	return policy, taskID
}

func closureStoreBinding(policy domain.ResolvedPolicy, taskID domain.TaskID) productionBinding {
	return productionBinding{
		run: domain.Run{ID: policy.RunID, ProjectID: closureStoreProject, TaskID: taskID},
		admission: domain.ExecutionAdmission{Base: domain.BaseRevision{
			Repo: closureStoreRepo, RepositoryID: closureStoreRepoID,
			BaseRef: closureStoreBaseRef, BaseSHA: closureStoreBaseSHA,
		}},
		resolvedPolicy: policy,
	}
}

func TestDecideClosableSourceVerifiesIssueSubject(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, policy, taskID := seedClosureChain(t, "run-decide")
	w := &productionPublicationWorkflow{store: s}
	task := productionPublicationTask{
		RunID: policy.RunID, PublicationID: "pub-1", HeadSHA: closureStoreHead,
		Publication: ProductionPublication{Recipe: clientPublicationRecipeV2},
	}
	source, target, ok, err := w.decideClosableSource(ctx, task, closureStoreBinding(policy, taskID))
	if err != nil {
		t.Fatalf("decide closable source: %v", err)
	}
	if !ok {
		t.Fatal("issue-subject source not closable; want verified")
	}
	if source.Provenance != domain.ClosureProvenanceVerified || source.IssueNumber != closureStoreIssue {
		t.Errorf("source = %+v, want verified issue %d", source, closureStoreIssue)
	}
	if target != (domain.IssueSubjectRef{}) {
		t.Errorf("verified source carries a proposed target %+v; want none", target)
	}

	renamed := closureStoreBinding(policy, taskID)
	renamed.admission.Base.Repo = "owner/renamed"
	source, _, ok, err = w.decideClosableSource(ctx, task, renamed)
	if err != nil || !ok {
		t.Fatalf("decide closable source after rename: ok=%t err=%v", ok, err)
	}
	want := domain.ClosableSource{
		Present: true, Provenance: domain.ClosureProvenanceVerified,
		Repo: "owner/renamed", RepositoryID: closureStoreRepoID, IssueNumber: closureStoreIssue,
	}
	if source != want {
		t.Errorf("source after rename = %+v, want %+v", source, want)
	}
	rebound := closureStoreBinding(policy, taskID)
	rebound.admission.Base.RepositoryID++
	if _, _, ok, err := w.decideClosableSource(ctx, task, rebound); err != nil || ok {
		t.Errorf("same-name foreign-id binding: ok=%t err=%v, want no proposal", ok, err)
	}
}

func TestReconcileClosureDefaultPolicyRecordsBindingApproval(t *testing.T) {
	t.Parallel()
	for _, origin := range []domain.ClosureFlagOrigin{
		domain.ClosureFlagOriginPolicyDefault, domain.ClosureFlagOriginProposeSite,
	} {
		for _, provenance := range domain.AllClosureProvenances {
			t.Run(string(origin)+"/"+string(provenance), func(t *testing.T) {
				t.Parallel()
				testReconcileClosureDefaultPolicy(t, origin, provenance)
			})
		}
	}
}

func testReconcileClosureDefaultPolicy(t *testing.T, origin domain.ClosureFlagOrigin, provenance domain.ClosureProvenance) {
	ctx := context.Background()
	task := productionPublicationTask{
		PublicationID: "pub-1", HeadSHA: closureStoreHead,
		Publication: ProductionPublication{Recipe: clientPublicationRecipeV2},
	}
	var s *store.Store
	var policy domain.ResolvedPolicy
	var taskID domain.TaskID
	switch provenance {
	case domain.ClosureProvenanceVerified:
		s, policy, taskID = seedClosureChain(t, "run-emit")
	case domain.ClosureProvenanceRecommended:
		s, policy, taskID = seedClosureChainWithSource(t, "run-emit", nil)
		task.Publication.SourceIssue = "https://github.com/" + closureStoreRepo + "/issues/9"
	}
	task.RunID = policy.RunID
	w := &productionPublicationWorkflow{store: s}
	binding := closureStoreBinding(policy, taskID)

	var closure productionClosureCheckpoint
	switch origin {
	case domain.ClosureFlagOriginPolicyDefault:
		decided, err := w.reconcileClosureDecision(
			ctx, task, binding, productionVerificationCheckpoint{}, exec.ReviewInstructionBinding{}, "", nil)
		if err != nil {
			t.Fatalf("reconcile closure decision: %v", err)
		}
		closure = decided
	case domain.ClosureFlagOriginProposeSite:
		source, target, ok, err := w.decideClosableSource(ctx, task, binding)
		if err != nil || !ok {
			t.Fatalf("decide closable source: ok=%t err=%v", ok, err)
		}
		key := productionClosureCheckpointKey(task.RunID, task.PublicationID)
		want := productionClosureCheckpoint{
			Version: productionClosureCheckpointVersion, RunID: task.RunID, PublicationID: task.PublicationID,
		}
		decided, admitted, err := w.admitClosureProposal(ctx, key, want, task, source, target, origin, true, "")
		if err != nil || !admitted {
			t.Fatalf("admit closure proposal: admitted=%t err=%v", admitted, err)
		}
		closure = decided
	case domain.ClosureFlagOriginDaemonFallback:
		t.Fatalf("origin %q records no policy approval", origin)
	}
	if !closure.HasProposal || closure.InstanceID == "" || closure.Origin != origin || closure.Reason != "" {
		t.Fatalf("closure checkpoint = %+v, want an admitted %q proposal with no cause", closure, origin)
	}
	instanceID := closure.InstanceID

	merge := domain.ProspectiveMerge{
		PublicationIdentity: domain.Digest("sha256:" + strings.Repeat("d", 64)),
		CandidateHeadSHA:    closureStoreHead, BaseRef: closureStoreBaseRef, BaseSHA: closureStoreBaseSHA,
	}
	if err := w.bindClosureMerge(ctx, policy.RunID, binding, closure, merge); err != nil {
		t.Fatalf("bind closure merge: %v", err)
	}

	var approval *domain.ClosureApproval
	var proposal domain.EffectProposal
	var openFound bool
	if err := s.Read(ctx, func(tx *store.ReadTx) error {
		instance, err := tx.GetProposalInstance(ctx, instanceID)
		if err != nil {
			return err
		}
		proposal = instance.Proposal
		approval, err = tx.ClosureApprovalForInstance(ctx, instanceID)
		if err != nil {
			return err
		}
		_, _, openFound, err = tx.OpenEffectItemForInstance(ctx, instanceID)
		return err
	}); err != nil {
		t.Fatalf("read back: %v", err)
	}
	if proposal.ClosureProposal == nil || !proposal.ClosureProposal.Resolves ||
		proposal.ClosureProposal.Origin != origin || proposal.ClosureProposal.Provenance != provenance {
		t.Fatalf("stored proposal = %+v, want a resolving %q %q proposal", proposal.ClosureProposal, provenance, origin)
	}
	if approval == nil {
		t.Fatal("no policy approval recorded")
	}
	if approval.Actor != domain.ClosureApprovalActorPolicy {
		t.Errorf("approval actor = %q, want policy", approval.Actor)
	}
	if !approval.AuthorizesClose(proposal, merge) {
		t.Error("recorded policy approval does not authorize the bound merge")
	}
	if openFound {
		t.Errorf("default-policy %s opened an attention item; want none", origin)
	}
}

func TestBindClosureMergeRefusesForeignInstance(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, policy, taskID := seedClosureChain(t, "run-own")
	w := &productionPublicationWorkflow{store: s}
	binding := closureStoreBinding(policy, taskID)
	task := productionPublicationTask{
		RunID: policy.RunID, PublicationID: "pub-1", HeadSHA: closureStoreHead,
		Publication: ProductionPublication{Recipe: clientPublicationRecipeV2},
	}

	source, target, ok, err := w.decideClosableSource(ctx, task, binding)
	if err != nil || !ok {
		t.Fatalf("decide closable source: ok=%t err=%v", ok, err)
	}
	key := productionClosureCheckpointKey(task.RunID, task.PublicationID)
	want := productionClosureCheckpoint{
		Version: productionClosureCheckpointVersion, RunID: task.RunID, PublicationID: task.PublicationID,
	}
	decided, admitted, err := w.admitClosureProposal(ctx, key, want, task, source, target, domain.ClosureFlagOriginProposeSite, true, "")
	if err != nil || !admitted {
		t.Fatalf("admit closure proposal: admitted=%t err=%v", admitted, err)
	}

	merge := domain.ProspectiveMerge{
		PublicationIdentity: domain.Digest("sha256:" + strings.Repeat("d", 64)),
		CandidateHeadSHA:    closureStoreHead, BaseRef: closureStoreBaseRef, BaseSHA: closureStoreBaseSHA,
	}
	closure := productionClosureCheckpoint{
		Version: productionClosureCheckpointVersion, RunID: policy.RunID, PublicationID: "pub-1",
		HasProposal: true, InstanceID: decided.InstanceID, Origin: domain.ClosureFlagOriginProposeSite,
	}
	if err := w.bindClosureMerge(ctx, "run-foreign", binding, closure, merge); !errors.Is(err, domain.ErrParentKeyMismatch) {
		t.Fatalf("bind foreign instance err = %v, want ErrParentKeyMismatch", err)
	}

	if err := s.Read(ctx, func(tx *store.ReadTx) error {
		approval, err := tx.ClosureApprovalForInstance(ctx, decided.InstanceID)
		if err != nil {
			return err
		}
		if approval != nil {
			t.Error("a policy approval was recorded for a foreign-run bind; want none")
		}
		return nil
	}); err != nil {
		t.Fatalf("read back: %v", err)
	}
}

func TestAuthorSourceIssueSelection(t *testing.T) {
	t.Parallel()
	s, policy, taskID := seedClosureChain(t, "run-author-ref")
	w := &productionPublicationWorkflow{store: s}
	task := productionPublicationTask{
		RunID: policy.RunID, PublicationID: "pub-1", HeadSHA: closureStoreHead,
		Publication: ProductionPublication{Recipe: IntakePublicationRecipeV2, Title: "Resolve owner/repo#7", Body: "literal"},
	}
	ref, number, sameRepo, err := w.authorSourceIssue(context.Background(), task, closureStoreBinding(policy, taskID))
	if err != nil {
		t.Fatalf("author source issue: %v", err)
	}
	if want := "https://github.com/owner/repo/issues/7"; ref != want || number != 7 || !sameRepo {
		t.Errorf("intake source = (%q, %d, %t), want (%q, 7, true)", ref, number, sameRepo, want)
	}
	renamed := closureStoreBinding(policy, taskID)
	renamed.admission.Base.Repo = "owner/renamed"
	ref, number, sameRepo, err = w.authorSourceIssue(context.Background(), task, renamed)
	if err != nil {
		t.Fatalf("author renamed source issue: %v", err)
	}
	if want := "https://github.com/owner/renamed/issues/7"; ref != want || number != 7 || !sameRepo {
		t.Errorf("renamed intake source = (%q, %d, %t), want (%q, 7, true)", ref, number, sameRepo, want)
	}
	rebound := closureStoreBinding(policy, taskID)
	rebound.admission.Base.RepositoryID++
	ref, number, sameRepo, err = w.authorSourceIssue(context.Background(), task, rebound)
	if err != nil {
		t.Fatalf("author rebound source issue: %v", err)
	}
	if ref != "https://github.com/owner/repo/issues/7" || number != 0 || sameRepo {
		t.Errorf("rebound intake source = (%q, %d, %t), want reference only", ref, number, sameRepo)
	}

	s, policy, taskID = seedClosureChainWithSource(t, "run-client-ref", nil)
	w = &productionPublicationWorkflow{store: s}
	task.RunID = policy.RunID
	task.Publication = ProductionPublication{Recipe: clientPublicationRecipeV2, SourceIssue: "https://github.com/owner/repo/issues/9"}
	binding := closureStoreBinding(policy, taskID)
	ref, number, sameRepo, err = w.authorSourceIssue(context.Background(), task, binding)
	if err != nil {
		t.Fatalf("author client source issue: %v", err)
	}
	if ref != task.Publication.SourceIssue || number != 9 || !sameRepo {
		t.Errorf("same-repo client source = (%q, %d, %t), want (%q, 9, true)", ref, number, sameRepo, task.Publication.SourceIssue)
	}

	task.Publication.SourceIssue = "https://github.com/other/repo/issues/9"
	ref, number, sameRepo, err = w.authorSourceIssue(context.Background(), task, binding)
	if err != nil {
		t.Fatalf("author cross-repo source issue: %v", err)
	}
	if ref != task.Publication.SourceIssue || number != 0 || sameRepo {
		t.Errorf("cross-repo client source = (%q, %d, %t), want (%q, 0, false)", ref, number, sameRepo, task.Publication.SourceIssue)
	}
}

func publicationClosureTask(runID domain.RunID, recipe, sourceIssue string) productionPublicationTask {
	return productionPublicationTask{
		RunID: runID, PublicationID: "pub-1", HeadSHA: strings.Repeat("c", 40),
		Publication: ProductionPublication{Recipe: recipe, SourceIssue: sourceIssue},
	}
}

func publicationClosureWant(task productionPublicationTask) productionClosureCheckpoint {
	return productionClosureCheckpoint{
		Version: productionClosureCheckpointVersion, RunID: task.RunID, PublicationID: task.PublicationID,
	}
}

func publicationClosureKey(task productionPublicationTask) string {
	return productionClosureCheckpointKey(task.RunID, task.PublicationID)
}

func TestCrossRepositoryClientSourceRecordsANoProposalAnswer(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, policy, taskID := seedClosureChainWithSource(t, "run-cross", nil)
	w := &productionPublicationWorkflow{store: s}
	binding := closureStoreBinding(policy, taskID)
	task := publicationClosureTask(policy.RunID, clientPublicationRecipeV2, "https://github.com/other/repo/issues/9")
	if _, _, ok, err := w.decideClosableSource(ctx, task, binding); ok || err != nil {
		t.Fatalf("cross-repository client source: closable=%t err=%v, want none", ok, err)
	}
	decided, err := w.reconcileClosureDecision(ctx, task, binding, productionVerificationCheckpoint{},
		exec.ReviewInstructionBinding{}, "", nil)
	if err != nil || decided.HasProposal {
		t.Fatalf("closure decision = %+v, %v; want no proposal", decided, err)
	}
	stored, found, err := w.loadClosureCheckpoint(ctx, publicationClosureKey(task), publicationClosureWant(task))
	if err != nil || !found || stored != decided {
		t.Fatalf("stored answer = %+v (found %t, err %v), want %+v", stored, found, err, decided)
	}
}

func TestClosureGateRejectionDegradesToNoProposalButAStoreFaultPropagates(t *testing.T) {
	t.Parallel()
	if err := closureBindNonBlocking(fmt.Errorf("bind: %w", domain.ErrClosableSourceAbsent)); err != nil {
		t.Errorf("a re-gate refusal blocked the bind: %v", err)
	}
	fault := errors.New("database is locked")
	if err := closureBindNonBlocking(fault); !errors.Is(err, fault) {
		t.Errorf("a store fault = %v, want it propagated", err)
	}
	ctx := context.Background()
	s, policy, _ := seedClosureChain(t, "run-regate")
	w := &productionPublicationWorkflow{store: s}
	task := publicationClosureTask(policy.RunID, clientPublicationRecipeV2, "")
	recommended := domain.ClosableSource{
		Present: true, Provenance: domain.ClosureProvenanceRecommended,
		Repo: closureStoreRepo, RepositoryID: closureStoreRepoID,
	}
	target := domain.IssueSubjectRef{Repo: closureStoreRepo, RepositoryID: closureStoreRepoID, IssueNumber: 99}
	_, admitted, err := w.admitClosureProposal(ctx, publicationClosureKey(task), publicationClosureWant(task), task,
		recommended, target, domain.ClosureFlagOriginPolicyDefault, true, "")
	if admitted || err != nil {
		t.Fatalf("a source the store refuses: admitted=%t err=%v, want no proposal and no error", admitted, err)
	}
}

func TestClosureAdmissionAllocatesNothingWhenItsAnswerCannotBeRecorded(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, policy, taskID := seedClosureChain(t, "run-atomic")
	w := &productionPublicationWorkflow{store: s}
	task := publicationClosureTask(policy.RunID, clientPublicationRecipeV2, "")
	source, target, ok, err := w.decideClosableSource(ctx, task, closureStoreBinding(policy, taskID))
	if err != nil || !ok {
		t.Fatalf("decide closable source: ok=%t err=%v", ok, err)
	}
	if err := w.putClosureCheckpoint(ctx, publicationClosureKey(task), publicationClosureWant(task)); err != nil {
		t.Fatal(err)
	}
	_, _, err = w.admitClosureProposal(ctx, publicationClosureKey(task), publicationClosureWant(task), task,
		source, target, domain.ClosureFlagOriginPolicyDefault, true, "")
	if !errors.Is(err, domain.ErrImmutableTransition) {
		t.Fatalf("admission over a recorded answer = %v, want ErrImmutableTransition", err)
	}
	if err := s.Read(ctx, func(tx *store.ReadTx) error {
		batch, err := tx.ListProposalBatch(ctx, closureProposalBatchID(task.RunID))
		if err != nil {
			return err
		}
		if len(batch) != 0 {
			t.Errorf("refused admission left %d allocated instances, want none", len(batch))
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
