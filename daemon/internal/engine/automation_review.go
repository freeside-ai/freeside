package engine

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/pathfold"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type VerifiedCandidate struct {
	BaseSHA      string
	HeadSHA      string
	Verification exec.ReviewVerificationEvidence
}

type OccurrenceReviewSource interface {
	exec.ReviewSource
	exec.ReviewRequestAuthorityVerifier
	RunOccurrenceReview(context.Context, exec.ReviewRequest, func(context.Context) error) error
}

type AutomationReviewer struct {
	ProjectAuthority ProjectAuthoritySource
	ApprovedRecipes  map[domain.Digest]bool
	Role             ReviewRole
	Source           OccurrenceReviewSource
	Proof            func(context.Context) (store.CordonedReviewProof, error)
	Artifacts        ArtifactStore
	Retain           func(context.Context, PublicationCheckout, string, string) error
	Host             ReviewHostInstructions
}

func (e *Engine) AutomationReviewProof(ctx context.Context) (store.CordonedReviewProof, error) {
	proof, err := e.cordonedReviewProof(ctx)
	if err == nil && proof.OperatingMode != domain.ModeUnattended {
		return proof, domain.ErrAutomationDenied
	}
	return proof, err
}

func (j *judgment) checkRecipe(ctx context.Context, tx *store.ReadTx) error {
	f := j.input
	project, err := j.Reviewer.ProjectAuthority(ctx, tx, f.Scope.Project)
	if err != nil {
		return err
	}
	if project.ProjectID != f.Scope.Project || project.RepositoryID != f.Scope.RepositoryID || project.Repo != f.Repository ||
		strings.TrimPrefix(project.BaseRef, "refs/heads/") != strings.TrimPrefix(f.BaseRef, "refs/heads/") {
		return domain.ErrAutomationDenied
	}
	return CheckOccurrenceRecipe(ctx, tx, project, j.Reviewer.ApprovedRecipes, f.Review.Verification.RecipeDigest)
}

func CheckOccurrenceRecipe(ctx context.Context, tx *store.ReadTx, project ProjectAuthority, operator map[domain.Digest]bool, recipe domain.Digest) error {
	checksOnly := project.RecipeBinding != nil || project.MovedToCordoned
	recipes, err := projectRecipes(ctx, tx, project, operator, checksOnly)
	if err != nil {
		return err
	}
	if !recipes[recipe] {
		return domain.ErrAutomationDenied
	}
	return nil
}

func (j *judgment) reviewAdmission(ctx context.Context) (domain.ReviewAdmission, error) {
	a := j.attempt
	admission, err := j.Agents.admitReview(ctx, j.Store, j.Reviewer.Role, "", &domain.OccurrenceReview{Occurrence: a.Occurrence, Facts: a.Facts, Deadline: j.deadline}, a.ID, domain.BackendCordonedHostProcess, j.Now().UTC())
	admission.AdmittedAt = a.Reserved
	return admission, err
}

func (j *judgment) reviewRoute(ctx context.Context, tx *store.ReadTx, admission domain.ReviewAdmission, launching bool) error {
	agent, err := resolveRole(ctx, tx, j.Agents.Tree, domain.RoleReviewer, domain.DaemonHostID)
	if err != nil {
		return err
	}
	if agent.Enrollment.ID != admission.AgentBinding.EnrollmentID || agent.Generation.Ordinal != admission.AgentBinding.EnrollmentGeneration || agent.Identity.ID != admission.AuthIdentityID {
		return domain.ErrAutomationDenied
	}
	policy, _, err := policyInEffect(ctx, tx, j.Now())
	if err != nil {
		return err
	}
	if order, ok := policyRole(policy, domain.RoleReviewer); ok {
		if !slices.Contains(order.Enrollments, agent.Enrollment.ID) {
			return domain.ErrAutomationDenied
		}
	}
	if !launching {
		return nil
	}
	marks, err := poolMarks(ctx, tx, agent.Identity.EffectiveUsagePool(), agent.Line.Names.Model, j.Now())
	if err != nil {
		return err
	}
	if mark, ok := heldUntil(marks); ok {
		return &QuotaWindowExhaustedError{Hold: domain.QuotaWindowHold{Pool: agent.Identity.EffectiveUsagePool(), ExhaustedMark: mark}}
	}
	if len(marks) > 0 {
		return ErrQuotaWindowExhausted
	}
	return nil
}

func (j *judgment) startReview(ctx context.Context, checkout PublicationCheckout) (err error) {
	f, r := j.input, j.Reviewer
	if checkout == nil || checkout.Repo() != f.Repository || checkout.BaseSHA() != f.Base || strings.TrimPrefix(checkout.BaseRef(), "refs/heads/") != strings.TrimPrefix(f.BaseRef, "refs/heads/") {
		return domain.ErrParentKeyMismatch
	}
	dir, err := os.MkdirTemp("", "freeside-occurrence-review-")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(dir)) }()
	base, head := filepath.Join(dir, "base"), filepath.Join(dir, "head")
	if err := r.Retain(ctx, checkout, base, f.Base); err != nil {
		return err
	}
	composer := productionPublicationWorkflow{reviewHostInstructions: r.Host, artifacts: r.Artifacts}
	instructions, err := composer.composeReviewInstructions(base)
	if err != nil {
		return err
	}
	if err := r.Retain(ctx, checkout, head, f.Review.HeadSHA); err != nil {
		return err
	}
	a, err := j.reviewAdmission(ctx)
	if err != nil {
		return err
	}
	req := exec.ReviewRequest{
		Round: j.attempt.Number, Repo: f.Repository, RepositoryID: f.Scope.RepositoryID,
		BaseRef: strings.TrimPrefix(f.BaseRef, "refs/heads/"), BaseSHA: f.Base, HeadSHA: f.Review.HeadSHA,
		Workspace: head, Verification: f.Review.Verification, Instructions: instructions,
		Admission: a, RequestedAt: j.Now().UTC(),
	}
	authority, err := req.AuthorityDigest()
	if err != nil {
		return err
	}
	proof, err := r.Proof(ctx)
	if err != nil {
		return err
	}
	if err := j.Store.Write(ctx, func(tx *store.WriteTx) error {
		if err := j.check(ctx, &tx.ReadTx); err != nil {
			return err
		}
		if err := j.reviewRoute(ctx, &tx.ReadTx, a, true); err != nil {
			return err
		}
		return tx.BindJudgmentReview(ctx, a, authority, proof)
	}); err != nil {
		return err
	}
	j.attempt.ReviewAuthority, j.attempt.Reviewer = authority, a.AuthIdentityID
	return r.Source.RunOccurrenceReview(ctx, req, func(ctx context.Context) error {
		if !j.Now().Before(j.deadline) {
			return ErrJudgmentHeld
		}
		if err := j.fresh(ctx); err != nil {
			return err
		}
		current, err := j.reviewAdmission(ctx)
		if err != nil || !current.Equal(a) {
			return errors.Join(err, domain.ErrReviewAdmissionMismatch)
		}
		return j.Store.Read(ctx, func(tx *store.ReadTx) error {
			if err := j.check(ctx, tx); err != nil {
				return err
			}
			if err := j.reviewRoute(ctx, tx, a, true); err != nil {
				return err
			}
			return tx.RequireJudgmentReview(ctx, j.attempt.ID, authority)
		})
	})
}

func reviewTokens(usage []exec.UsageMeasurement) *int64 {
	for _, m := range usage {
		if m.Metric == "output_tokens" && m.Validate() == nil {
			return &m.Quantity
		}
	}
	return nil
}

func RecoverOccurrenceReview(ctx context.Context, st *store.Store, source exec.ReviewSource) error {
	var a store.JudgmentAttempt
	var o domain.AutomationOccurrence
	err := st.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		a, err = tx.ActiveJudgmentReview(ctx)
		if err != nil || a.ID == "" {
			return err
		}
		o, err = tx.AutomationOccurrence(ctx, a.Occurrence)
		return err
	})
	if err != nil || a.ID == "" {
		return err
	}
	j := judgment{attempt: a, input: JudgmentFacts{Scope: o.Event.Scope, PR: o.Event.PR}}
	if source != nil {
		_, err = source.Inspect(ctx, a.ID)
		if err == nil {
			return nil
		}
	}
	return st.WriteInternal(ctx, func(tx *store.InternalTx) error {
		if errors.Is(err, exec.ErrUnknownInvocation) {
			advice := domain.AutomationAdvice{CallID: a.ID, Occurrence: a.Occurrence, Facts: a.Facts, Judgment: "interrupted"}
			if err := tx.CompleteJudgment(ctx, advice, false); err != nil {
				return err
			}
		}
		return j.hold(ctx, tx)
	})
}

func (s *AutomationJudgments) Review(ctx context.Context, id domain.Digest, read ReadJudgmentFacts, checkout PublicationCheckout) (exec.ReviewResult, error) {
	ctx, cancel := context.WithTimeout(ctx, JudgmentWindow)
	defer cancel()
	j, saved, err := s.begin(ctx, id, read, true)
	if err != nil {
		return exec.ReviewResult{}, err
	}
	candidate := j.input.Review
	fail := func(cause error, usage []exec.UsageMeasurement) (exec.ReviewResult, error) {
		if saved != nil {
			return exec.ReviewResult{}, errors.Join(ErrJudgmentHeld, cause)
		}
		_, err := j.refuse(ctx, cause, reviewTokens(usage))
		return exec.ReviewResult{}, err
	}
	if s.Reviewer == nil {
		if j.attempt.ReviewAuthority != "" {
			return exec.ReviewResult{}, ErrJudgmentHeld
		}
		return fail(domain.ErrInvalidReviewCompletionEvidence, nil)
	}
	source := s.Reviewer.Source
	valid := candidate.BaseSHA == j.input.Base && pathfold.ValidSHA1Hex(candidate.HeadSHA) &&
		candidate.Verification.Validate() == nil
	if j.attempt.ReviewAuthority == "" {
		if !valid {
			return fail(domain.ErrInvalidReviewCompletionEvidence, nil)
		}
		runCtx, stop := context.WithTimeout(ctx, j.deadline.Sub(s.Now()))
		defer stop()
		if err := j.startReview(runCtx, checkout); err != nil {
			return fail(err, nil)
		}
	}
	a := j.attempt
	status, err := source.Inspect(ctx, a.ID)
	if err != nil || status == exec.StatusRunning {
		if saved != nil {
			return fail(errors.Join(err, exec.ErrResultNotReady), nil)
		}
		if s.Now().Before(j.deadline) {
			return exec.ReviewResult{}, ErrJudgmentPending
		}
		return exec.ReviewResult{}, errors.Join(ErrJudgmentHeld, err, s.Store.WriteInternal(ctx, func(tx *store.InternalTx) error { return j.hold(ctx, tx) }))
	}
	result, err := source.Poll(ctx, a.ID)
	if err != nil {
		return fail(err, exec.ReviewSourceFailureUsage(err))
	}
	admission, err := j.reviewAdmission(ctx)
	if !valid || err != nil || !admission.Equal(result.Admission) || result.Validate() != nil || result.InvocationID != a.ID ||
		result.BaseSHA != candidate.BaseSHA || result.HeadSHA != candidate.HeadSHA || result.Findings == nil ||
		result.CompletedAt.Before(a.Reserved) || result.CompletedAt.After(j.deadline) {
		return fail(errors.Join(err, domain.ErrInvalidReviewCompletionEvidence), result.Usage)
	}
	if err := source.VerifyRequestAuthority(ctx, a.ID, a.ReviewAuthority); err != nil {
		return fail(err, result.Usage)
	}
	if err := source.Verify(ctx, a.ID, candidate.BaseSHA, candidate.HeadSHA); err != nil {
		return fail(err, result.Usage)
	}
	if saved == nil {
		if _, err := j.save(ctx, domain.AutomationAdvice{Proposal: string(result.CompletionEvidence)}, reviewTokens(result.Usage)); err != nil {
			return exec.ReviewResult{}, err
		}
	} else if saved.Proposal != string(result.CompletionEvidence) {
		return fail(domain.ErrInvalidReviewCompletionEvidence, nil)
	}
	if err := j.fresh(ctx); err != nil {
		return exec.ReviewResult{}, err
	}
	if err := s.Store.Read(ctx, func(tx *store.ReadTx) error {
		if err := j.check(ctx, tx); err != nil {
			return err
		}
		return j.reviewRoute(ctx, tx, admission, false)
	}); err != nil {
		return exec.ReviewResult{}, errors.Join(ErrJudgmentHeld, err)
	}
	return result, nil
}
