package engine

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/inference"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

const productionClosureCheckpointKind = "production_closure_checkpoint"

const productionClosureCheckpointVersion = "1"

const policySourceIssueClosureGate = "gates.source_issue_closure"

const closureLaterPublicationReason = "Superseded because a later publication proposed closure again."

func parseSourceIssueClosureHumanGate(policy domain.ResolvedPolicy) bool {
	for _, k := range policy.Keys {
		if k.Key == policySourceIssueClosureGate {
			value, err := strconv.ParseBool(k.Value)
			if err != nil {
				return true
			}
			return value
		}
	}
	return false
}

type productionClosureCheckpoint struct {
	Version       string                    `json:"version"`
	RunID         domain.RunID              `json:"run_id"`
	PublicationID domain.InvocationID       `json:"publication_id"`
	HasProposal   bool                      `json:"has_proposal"`
	InstanceID    domain.ProposalInstanceID `json:"instance_id,omitempty"`
	Origin        domain.ClosureFlagOrigin  `json:"origin,omitempty"`
	Reason        string                    `json:"reason,omitempty"`
}

func productionClosureCheckpointKey(runID domain.RunID, publicationID domain.InvocationID) string {
	return "production-closure/" + string(runID) + "/" + string(publicationID)
}

func closureProposalBatchID(runID domain.RunID) domain.ProposalBatchID {
	sum := sha256.Sum256([]byte("freeside.source-issue-closure.batch/v1\x00" + string(runID)))
	return domain.ProposalBatchID("batch-source-issue-closure-" + hex.EncodeToString(sum[:]))
}

func (w *productionPublicationWorkflow) reconcilePublicationClosure(
	ctx context.Context,
	task productionPublicationTask,
	binding productionBinding,
	targetBaseSHA string,
	checkpoint productionVerificationCheckpoint,
	reviewInstructions exec.ReviewInstructionBinding,
	checkoutDir string,
	report []byte,
) error {
	if !authoredPublicationRecipe(task.Publication.Recipe) {
		return nil
	}
	closure, err := w.reconcileClosureDecision(ctx, task, binding, checkpoint, reviewInstructions, checkoutDir, report)
	if err != nil {
		return err
	}
	if !closure.HasProposal {
		return nil
	}
	merge, err := w.publicationClosureMerge(task, binding, targetBaseSHA, checkpoint)
	if err != nil {
		return err
	}
	return w.bindClosureMerge(ctx, task.RunID, binding, closure, merge)
}

func (w *productionPublicationWorkflow) reconcileClosureDecision(
	ctx context.Context,
	task productionPublicationTask,
	binding productionBinding,
	checkpoint productionVerificationCheckpoint,
	reviewInstructions exec.ReviewInstructionBinding,
	checkoutDir string,
	report []byte,
) (productionClosureCheckpoint, error) {
	key := productionClosureCheckpointKey(task.RunID, task.PublicationID)
	want := productionClosureCheckpoint{
		Version: productionClosureCheckpointVersion, RunID: task.RunID, PublicationID: task.PublicationID,
	}
	if stored, found, err := w.loadClosureCheckpoint(ctx, key, want); err != nil {
		return productionClosureCheckpoint{}, err
	} else if found {
		return stored, nil
	}
	source, proposedTarget, ok, err := w.decideClosableSource(ctx, task, binding)
	if err != nil {
		return productionClosureCheckpoint{}, err
	}
	if !ok {
		return want, w.putClosureCheckpoint(ctx, key, want)
	}
	origin, resolves, reason, err := w.proposeClosure(ctx, task, binding, checkpoint, reviewInstructions, checkoutDir, report)
	if err != nil {
		return productionClosureCheckpoint{}, err
	}
	decided, admitted, err := w.admitClosureProposal(ctx, key, want, task, source, proposedTarget, origin, resolves, reason)
	if err != nil {
		return productionClosureCheckpoint{}, err
	}
	if !admitted {
		return want, w.putClosureCheckpoint(ctx, key, want)
	}
	return decided, nil
}

func (w *productionPublicationWorkflow) decideClosableSource(
	ctx context.Context,
	task productionPublicationTask,
	binding productionBinding,
) (domain.ClosableSource, domain.IssueSubjectRef, bool, error) {
	repo := binding.admission.Base.Repo
	repositoryID := binding.admission.Base.RepositoryID
	var taskSource *domain.SpecificationSource
	if err := w.store.Read(ctx, func(tx *store.ReadTx) error {
		fetched, err := tx.GetTask(ctx, binding.run.TaskID)
		if err != nil {
			return err
		}
		taskSource = fetched.Source
		return nil
	}); err != nil {
		return domain.ClosableSource{}, domain.IssueSubjectRef{}, false, err
	}
	if taskSource != nil && taskSource.Kind == domain.SpecificationSourceIssueSubject && taskSource.IssueSubject != nil {
		subject := taskSource.IssueSubject
		if subject.RepositoryID != repositoryID {
			return domain.ClosableSource{}, domain.IssueSubjectRef{}, false, nil
		}
		return domain.ClosableSource{
			Present: true, Provenance: domain.ClosureProvenanceVerified,
			Repo: repo, RepositoryID: repositoryID, IssueNumber: subject.IssueNumber,
		}, domain.IssueSubjectRef{}, true, nil
	}
	ownerRepo, number, ok := parseSourceIssueURL(task.Publication.SourceIssue)
	if !ok || ownerRepo != repo {
		return domain.ClosableSource{}, domain.IssueSubjectRef{}, false, nil
	}
	return domain.ClosableSource{
			Present: true, Provenance: domain.ClosureProvenanceRecommended,
			Repo: repo, RepositoryID: repositoryID,
		},
		domain.IssueSubjectRef{Repo: repo, RepositoryID: repositoryID, IssueNumber: number}, true, nil
}

const (
	closureCauseSiteUnavailable = "propose site unavailable"
	closureCauseInputFailed     = "resolve author input failed"
	closureCauseInputRefused    = "author input refused"
	closureCauseCallFailed      = "propose call failed"
	closureCauseSiteFellBack    = "propose site fell back"
)

func closureInputFailureCause(err error) string {
	var stageErr *authorInputError
	if errors.As(err, &stageErr) {
		return closureCauseInputFailed + ": " + stageErr.stage
	}
	return closureCauseInputFailed
}

func closureCallFallbackCause(proposed inference.ProposedClosure) string {
	switch {
	case proposed.InputRefusalReason != "":
		return closureCauseInputRefused + ": " + proposed.InputRefusalReason
	case proposed.FallbackReason != "" && proposed.DriverCause != "":
		return closureCauseSiteFellBack + ": " + string(proposed.FallbackReason) + ": " + string(proposed.DriverCause)
	case proposed.FallbackReason != "":
		return closureCauseSiteFellBack + ": " + string(proposed.FallbackReason)
	default:
		return closureCauseInputRefused
	}
}

func (w *productionPublicationWorkflow) proposeClosure(
	ctx context.Context,
	task productionPublicationTask,
	binding productionBinding,
	checkpoint productionVerificationCheckpoint,
	reviewInstructions exec.ReviewInstructionBinding,
	checkoutDir string,
	report []byte,
) (domain.ClosureFlagOrigin, bool, string, error) {
	if !parseSourceIssueClosureHumanGate(binding.resolvedPolicy) {
		return domain.ClosureFlagOriginPolicyDefault, true, "", nil
	}
	if w.inference == nil || !w.inference.SupportsSite(inference.PublicationAuthorProposeSiteID) {
		return domain.ClosureFlagOriginDaemonFallback, false, closureCauseSiteUnavailable, nil
	}
	input, err := w.buildPublicationAuthorInput(ctx, task, binding, checkpoint, reviewInstructions, checkoutDir, report)
	if err != nil {
		if errors.Is(err, errSourceIssueCheckpoint) {
			return "", false, "", err
		}
		return domain.ClosureFlagOriginDaemonFallback, false, closureInputFailureCause(err), nil
	}
	if err := w.claimProviderDispatch(ctx, task.RunID); err != nil {
		return "", false, "", err
	}
	proposed, err := w.inference.ProposeSourceIssueClosure(ctx, input)
	if err != nil {
		return domain.ClosureFlagOriginDaemonFallback, false, closureCauseCallFailed, nil
	}
	if proposed.Fallback {
		return domain.ClosureFlagOriginDaemonFallback, false, closureCallFallbackCause(proposed), nil
	}
	return domain.ClosureFlagOriginProposeSite, proposed.Resolves, "", nil
}

func (w *productionPublicationWorkflow) admitClosureProposal(
	ctx context.Context,
	key string,
	want productionClosureCheckpoint,
	task productionPublicationTask,
	source domain.ClosableSource,
	proposedTarget domain.IssueSubjectRef,
	origin domain.ClosureFlagOrigin,
	resolves bool,
	reason string,
) (productionClosureCheckpoint, bool, error) {
	handle := domain.OpaqueSubjectHandle(domain.WorkUnitIDForRun(task.RunID))
	admission := domain.ProposalAdmissionKey{
		Source: domain.ProposalSourceRunEmission, InvocationID: task.PublicationID, EmissionOrdinal: 1,
	}
	batchID := closureProposalBatchID(task.RunID)
	decided := want
	err := w.store.Write(ctx, func(tx *store.WriteTx) error {
		_, policy, err := tx.ResolveProposalSubject(ctx, handle)
		if err != nil {
			return err
		}
		proposal, err := domain.NewEffectProposal(domain.EffectSourceIssueClosure, domain.SourceIssueClosureInput{
			SubjectHandle: handle, Source: source, ProposedTarget: proposedTarget,
			Origin: origin, Resolves: resolves,
		}, policy)
		if err != nil {
			return err
		}
		instance, _, err := tx.AllocateProposalInstance(ctx, admission, batchID, proposal, w.attentionCreatedAt())
		if err != nil {
			return err
		}
		if _, err := tx.RetireOpenClosureProposals(ctx, task.RunID, closureLaterPublicationReason, w.attentionCreatedAt()); err != nil {
			return err
		}
		decided.HasProposal = true
		decided.InstanceID = instance.ID
		decided.Origin = origin
		decided.Reason = reason
		return recordClosureCheckpoint(ctx, tx, key, decided)
	})
	if err != nil {
		if isClosureGateRejection(err) {
			return productionClosureCheckpoint{}, false, nil
		}
		return productionClosureCheckpoint{}, false, err
	}
	return decided, true, nil
}

func isClosureGateRejection(err error) bool {
	return errors.Is(err, domain.ErrClosableSourceAbsent) ||
		errors.Is(err, domain.ErrClosableSourceInconsistent) ||
		errors.Is(err, domain.ErrClosureProvenanceMismatch) ||
		errors.Is(err, domain.ErrClosureTargetMismatch) ||
		errors.Is(err, domain.ErrEffectProposalInconsistent) ||
		errors.Is(err, domain.ErrInvalidEffectKind) ||
		errors.Is(err, store.ErrNotFound)
}

func (w *productionPublicationWorkflow) bindClosureMerge(
	ctx context.Context,
	runID domain.RunID,
	binding productionBinding,
	closure productionClosureCheckpoint,
	merge domain.ProspectiveMerge,
) error {
	return closureBindNonBlocking(w.bindClosureMergeOnce(ctx, runID, binding, closure, merge))
}

func closureBindNonBlocking(err error) error {
	if isClosureGateRejection(err) {
		return nil
	}
	return err
}

func (w *productionPublicationWorkflow) bindClosureMergeOnce(
	ctx context.Context,
	runID domain.RunID,
	binding productionBinding,
	closure productionClosureCheckpoint,
	merge domain.ProspectiveMerge,
) error {
	if parseSourceIssueClosureHumanGate(binding.resolvedPolicy) {
		_, err := w.attention.OpenEffectProposalItem(ctx, closure.InstanceID, merge)
		return err
	}
	switch closure.Origin {
	case domain.ClosureFlagOriginPolicyDefault, domain.ClosureFlagOriginProposeSite:
		return w.store.Write(ctx, func(tx *store.WriteTx) error {
			instance, err := tx.GetProposalInstance(ctx, closure.InstanceID)
			if err != nil {
				return err
			}
			if err := verifyClosureInstanceRun(instance, runID); err != nil {
				return err
			}
			_, err = tx.RecordPolicyClosureApproval(ctx, closure.InstanceID, merge, w.attentionCreatedAt())
			return err
		})
	case domain.ClosureFlagOriginDaemonFallback:
		_, err := w.attention.OpenEffectProposalNotice(ctx, closure.InstanceID, merge)
		return err
	default:
		return fmt.Errorf("closure checkpoint origin %q: %w", closure.Origin, domain.ErrEffectProposalInconsistent)
	}
}

func verifyClosureInstanceRun(instance domain.ProposalInstance, runID domain.RunID) error {
	closure := instance.Proposal.ClosureProposal
	if closure == nil || closure.SubjectHandle != domain.OpaqueSubjectHandle(domain.WorkUnitIDForRun(runID)) {
		return fmt.Errorf("closure instance %q is not bound to run %q: %w",
			instance.ID, runID, domain.ErrParentKeyMismatch)
	}
	return nil
}

func (w *productionPublicationWorkflow) publicationClosureMerge(
	task productionPublicationTask,
	binding productionBinding,
	targetBaseSHA string,
	checkpoint productionVerificationCheckpoint,
) (domain.ProspectiveMerge, error) {
	recipe, err := binding.boundRecipe()
	if err != nil {
		return domain.ProspectiveMerge{}, err
	}
	identity, err := publicationIdentity(publish.Candidate{
		Repo: binding.admission.Base.Repo, BaseRef: binding.admission.Base.BaseRef,
		HeadSHA: task.HeadSHA, Artifacts: checkpoint.Artifacts, RecipeDigest: &recipe,
	})
	if err != nil {
		return domain.ProspectiveMerge{}, err
	}
	merge := domain.ProspectiveMerge{
		PublicationIdentity: identity.Digest(),
		CandidateHeadSHA:    task.HeadSHA,
		BaseRef:             binding.admission.Base.BaseRef,
		BaseSHA:             targetBaseSHA,
	}
	if err := merge.Validate(); err != nil {
		return domain.ProspectiveMerge{}, err
	}
	return merge, nil
}

func (w *productionPublicationWorkflow) applyClosureReference(
	ctx context.Context,
	task productionPublicationTask,
	candidate *publish.Candidate,
) error {
	if !authoredPublicationRecipe(task.Publication.Recipe) {
		return nil
	}
	key := productionClosureCheckpointKey(task.RunID, task.PublicationID)
	want := productionClosureCheckpoint{
		Version: productionClosureCheckpointVersion, RunID: task.RunID, PublicationID: task.PublicationID,
	}
	closure, found, err := w.loadClosureCheckpoint(ctx, key, want)
	if err != nil {
		return err
	}
	if !found {
		return nil
	}
	if closure.HasProposal {
		candidate.ClosureInstanceID = closure.InstanceID
		return nil
	}
	candidate.SourceIssueURL = canonicalSourceIssue(task.Publication.SourceIssue)
	return nil
}

func (w *productionPublicationWorkflow) loadClosureCheckpoint(
	ctx context.Context, key string, want productionClosureCheckpoint,
) (productionClosureCheckpoint, bool, error) {
	var checkpoint productionClosureCheckpoint
	var found bool
	err := w.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		checkpoint, found, err = readClosureCheckpoint(ctx, tx, key, want)
		return err
	})
	if err != nil {
		return productionClosureCheckpoint{}, false, err
	}
	return checkpoint, found, nil
}

func readClosureCheckpoint(
	ctx context.Context, tx *store.ReadTx, key string, want productionClosureCheckpoint,
) (productionClosureCheckpoint, bool, error) {
	entry, err := tx.GetInbox(ctx, key)
	if errors.Is(err, store.ErrNotFound) {
		return productionClosureCheckpoint{}, false, nil
	}
	if err != nil {
		return productionClosureCheckpoint{}, false, err
	}
	if entry.Kind != productionClosureCheckpointKind {
		return productionClosureCheckpoint{}, false,
			fmt.Errorf("closure checkpoint kind %q: %w", entry.Kind, domain.ErrParentKeyMismatch)
	}
	var checkpoint productionClosureCheckpoint
	if err := strictjson.Decode(
		entry.Payload, &checkpoint, strictjson.TolerateInvalidUTF8, strictjson.NoLimit,
	); err != nil {
		return productionClosureCheckpoint{}, false,
			fmt.Errorf("decode closure checkpoint: %w", errors.Join(err, domain.ErrParentKeyMismatch))
	}
	if err := validateClosureCheckpoint(checkpoint, want); err != nil {
		return productionClosureCheckpoint{}, false, err
	}
	return checkpoint, true, nil
}

type ProductionClosureAnswer struct {
	HasProposal bool
	InstanceID  domain.ProposalInstanceID
	Origin      domain.ClosureFlagOrigin
	Reason      string
}

func ProductionPublicationClosure(
	ctx context.Context, tx *store.ReadTx, runID domain.RunID,
) (ProductionClosureAnswer, bool, error) {
	publicationID, err := tx.PublishedPublicationInvocationID(ctx, runID)
	if errors.Is(err, store.ErrNoPublishedContinuationTarget) {
		publicationID, err = tx.CurrentPublicationInvocationID(ctx, runID)
	}
	if err != nil {
		return ProductionClosureAnswer{}, false, err
	}
	want := productionClosureCheckpoint{
		Version: productionClosureCheckpointVersion, RunID: runID, PublicationID: publicationID,
	}
	checkpoint, found, err := readClosureCheckpoint(ctx, tx, productionClosureCheckpointKey(runID, publicationID), want)
	if err != nil || !found {
		return ProductionClosureAnswer{}, false, err
	}
	return ProductionClosureAnswer{
		HasProposal: checkpoint.HasProposal, InstanceID: checkpoint.InstanceID,
		Origin: checkpoint.Origin, Reason: checkpoint.Reason,
	}, true, nil
}

func validateClosureCheckpoint(got, want productionClosureCheckpoint) error {
	switch {
	case got.Version != productionClosureCheckpointVersion:
		return fmt.Errorf("closure checkpoint version %q: %w", got.Version, domain.ErrParentKeyMismatch)
	case got.RunID != want.RunID:
		return fmt.Errorf("closure checkpoint run %q: %w", got.RunID, domain.ErrParentKeyMismatch)
	case got.PublicationID != want.PublicationID:
		return fmt.Errorf("closure checkpoint publication %q: %w", got.PublicationID, domain.ErrParentKeyMismatch)
	case got.HasProposal != (got.InstanceID != ""):
		return fmt.Errorf("closure checkpoint proposal/instance state inconsistent: %w", domain.ErrParentKeyMismatch)
	case got.HasProposal && got.Origin != domain.ClosureFlagOriginProposeSite &&
		got.Origin != domain.ClosureFlagOriginDaemonFallback &&
		got.Origin != domain.ClosureFlagOriginPolicyDefault:
		return fmt.Errorf("closure checkpoint origin %q: %w", got.Origin, domain.ErrParentKeyMismatch)
	case !got.HasProposal && got.Origin != "":
		return fmt.Errorf("closure checkpoint carries an origin without a proposal: %w", domain.ErrParentKeyMismatch)
	}
	return nil
}

func (w *productionPublicationWorkflow) putClosureCheckpoint(
	ctx context.Context, key string, checkpoint productionClosureCheckpoint,
) error {
	return w.store.Write(ctx, func(tx *store.WriteTx) error {
		return recordClosureCheckpoint(ctx, tx, key, checkpoint)
	})
}

func recordClosureCheckpoint(ctx context.Context, tx *store.WriteTx, key string, checkpoint productionClosureCheckpoint) error {
	payload, err := json.Marshal(checkpoint)
	if err != nil {
		return err
	}
	entry, _, err := tx.RecordInbox(ctx, key, productionClosureCheckpointKind, payload)
	if err != nil {
		return err
	}
	if entry.Kind != productionClosureCheckpointKind || !bytes.Equal(entry.Payload, payload) {
		return fmt.Errorf("production closure checkpoint disagrees with stored row: %w",
			domain.ErrImmutableTransition)
	}
	return nil
}

func parseSourceIssueURL(source string) (ownerRepo string, number int, ok bool) {
	if canonicalSourceIssue(source) == "" {
		return "", 0, false
	}
	rest := strings.TrimPrefix(source, "https://github.com/")
	owner, after, found := strings.Cut(rest, "/")
	if !found {
		return "", 0, false
	}
	repo, tail, found := strings.Cut(after, "/issues/")
	if !found {
		return "", 0, false
	}
	n, err := strconv.Atoi(tail)
	if err != nil || n < 1 {
		return "", 0, false
	}
	return owner + "/" + repo, n, true
}
