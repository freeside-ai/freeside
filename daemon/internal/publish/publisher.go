package publish

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/importer"
	"github.com/freeside-ai/freeside/daemon/internal/publicationrecord"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/verify"
)

type Candidate struct {
	Successor                 *publicationrecord.SuccessorTarget
	VerificationReport        []byte
	ImportResult              *importer.Result
	ScopeDecision             *domain.ScopeDecisionFacts
	Repo                      string
	BaseRef                   string
	BaseSHA                   string
	HandoffCheck              *domain.HandoffCheck
	Branch                    string
	HeadSHA                   string
	Title                     string
	Body                      string
	DispositionHistory        *DispositionHistory
	Advisories                []domain.CandidateFinding
	Artifacts                 []domain.Artifact
	RecipeDigest              *domain.Digest
	InvocationID              domain.InvocationID
	RunID                     domain.RunID
	AuthorizationID           *domain.Digest
	TrustProfileDigest        *domain.Digest
	AdoptedTrustProfileDigest *domain.Digest
	ClosureInstanceID         domain.ProposalInstanceID
	SourceIssueURL            string
}

type ExecutionCandidate struct {
	Candidate
	ProducingInvocationID domain.InvocationID
}

type Result struct {
	Identity      Identity
	Branch        string
	PRNumber      int
	BranchCreated bool
	PRCreated     bool
}

type Publisher struct {
	forge         *forge
	auditor       WorkflowAuditor
	ledger        IntentLedger
	trust         TrustSource
	authz         AuthorizationSource
	storeDecision *storePublicationDecision
	wiringErr     error
	transport     *Transport
}

func NewPublisher(ts TokenSource, client *http.Client, baseURL string, auditor WorkflowAuditor, ledger IntentLedger, trust TrustSource, authz AuthorizationSource) *Publisher {
	p := &Publisher{forge: newForge(ts, client, baseURL), auditor: auditor, ledger: ledger, trust: trust, authz: authz}
	sl, ledgerIsStore := ledger.(*StoreLedger)
	st, trustIsStore := trust.(*StoreTrustSource)
	sa, authzIsStore := authz.(*StoreAuthorizationSource)
	storeAdapters := 0
	for _, present := range []bool{ledgerIsStore, trustIsStore, authzIsStore} {
		if present {
			storeAdapters++
		}
	}
	if storeAdapters == 3 {
		if sl.store != st.store || sl.store != sa.store {
			p.wiringErr = errors.New("publisher: store-backed ledger, trust, and authorization adapters must share one store")
		} else {
			p.storeDecision = &storePublicationDecision{store: sl.store}
		}
	} else if storeAdapters > 1 {
		p.wiringErr = errors.New("publisher: mixed store-backed decision adapters cannot compose atomically")
	}
	return p
}

func (p *Publisher) Publish(ctx context.Context, c Candidate, approvedRecipes map[domain.Digest]bool) (Result, error) {
	return p.publish(ctx, c, approvedRecipes, nil, nil)
}

func (p *Publisher) PublishExecution(
	ctx context.Context,
	c ExecutionCandidate,
	approvedRecipes map[domain.Digest]bool,
) (Result, error) {
	return p.publish(
		ctx, c.Candidate, approvedRecipes, nil, &c.ProducingInvocationID,
	)
}

func (p *Publisher) RepositoryClass(ctx context.Context, c Candidate) (domain.SensitivityClass, error) {
	repo, err := parseRepo(c.Repo)
	if err != nil {
		return "", fmt.Errorf("repository class: %w", err)
	}
	visibility, err := p.forge.getRepositoryVisibility(ctx, repo)
	if err != nil {
		return "", fmt.Errorf("repository class: %w", err)
	}
	class, err := classForRepositoryVisibility(visibility)
	if err != nil {
		return "", fmt.Errorf("repository class: %w", err)
	}
	return class, nil
}

type IssueText struct {
	Title string
	Body  string
}

func (p *Publisher) SourceIssueText(ctx context.Context, c Candidate, number int) (IssueText, error) {
	repo, err := parseRepo(c.Repo)
	if err != nil {
		return IssueText{}, fmt.Errorf("source issue text: %w", err)
	}
	read, err := p.forge.getIssue(ctx, repo, number, "")
	if err != nil {
		return IssueText{}, fmt.Errorf("source issue text: %w", err)
	}
	if read.NotModified {
		return IssueText{}, errors.New("source issue text: unsolicited not-modified response")
	}
	if strings.TrimSpace(read.Issue.Title) == "" {
		return IssueText{}, errors.New("source issue text: response carries no title")
	}
	return IssueText{Title: read.Issue.Title, Body: read.Issue.Body}, nil
}

func classForRepositoryVisibility(resp repoVisibilityResponse) (domain.SensitivityClass, error) {
	switch resp.Visibility {
	case "public":
		if resp.Private != nil && *resp.Private {
			return "", fmt.Errorf("contradictory visibility \"public\" with private=true")
		}
		return domain.SensitivityNormal, nil
	case "private", "internal":
		return domain.SensitivitySensitive, nil
	case "":
		if resp.Private == nil {
			return "", fmt.Errorf("response carried no visibility signal")
		}
		if *resp.Private {
			return domain.SensitivitySensitive, nil
		}
		return domain.SensitivityNormal, nil
	default:
		return "", fmt.Errorf("unrecognized visibility %q", resp.Visibility)
	}
}

func (p *Publisher) VerifyOutcome(
	ctx context.Context,
	c Candidate,
	identity Identity,
	outcome Outcome,
) error {
	branch, err := resolveBranch(identity, c)
	if err != nil {
		return err
	}
	if outcome.Branch != branch {
		return fmt.Errorf("outcome branch %q differs from candidate branch %q: %w", outcome.Branch, branch, ErrPublicationConflict)
	}
	repo, err := parseRepo(c.Repo)
	if err != nil {
		return fmt.Errorf("verify publication outcome: %w", err)
	}
	prs, err := p.forge.listPRsByHead(ctx, repo, branch)
	if err != nil {
		return fmt.Errorf("verify publication outcome: %w", err)
	}
	if len(prs) != 1 {
		return fmt.Errorf(
			"verify publication outcome: found %d pull requests on identity branch %s: %w",
			len(prs), branch, ErrPublicationConflict,
		)
	}
	pr := prs[0]
	parsed, ok := ParseMarker(pr.Body)
	if !ok || parsed != identity.Digest() {
		return fmt.Errorf(
			"verify publication outcome: %w",
			&ForeignPullRequestError{Number: pr.Number, Branch: branch},
		)
	}
	if !prMatchesPublicationCoordinates(pr, repo, identity, c, branch) {
		return fmt.Errorf(
			"verify publication outcome: pull request #%d does not match candidate: %w",
			pr.Number, ErrPublicationConflict,
		)
	}
	if pr.Number != outcome.PRNumber {
		return fmt.Errorf(
			"verify publication outcome: live pull request #%d, persisted #%d: %w",
			pr.Number, outcome.PRNumber, ErrPublicationConflict,
		)
	}
	return nil
}

func (p *Publisher) ConvergeOutcome(
	ctx context.Context,
	c Candidate,
	approvedRecipes map[domain.Digest]bool,
	identity Identity,
	outcome Outcome,
) error {
	branch, err := resolveBranch(identity, c)
	if err != nil {
		return err
	}
	if outcome.Branch != branch {
		return fmt.Errorf("outcome branch %q differs from candidate branch %q: %w", outcome.Branch, branch, ErrPublicationConflict)
	}
	if c.DispositionHistory != nil {
		if err := c.DispositionHistory.validateCandidate(c.RunID, c.HeadSHA); err != nil {
			return fmt.Errorf("converge publication outcome: disposition history: %w", err)
		}
		if p.storeDecision == nil || c.DispositionHistory.sourceStore == nil ||
			c.DispositionHistory.sourceStore != p.storeDecision.store {
			return errors.New("converge publication outcome: disposition history does not come from the publisher decision store")
		}
	}
	repo, err := parseRepo(c.Repo)
	if err != nil {
		return fmt.Errorf("converge publication outcome: %w", err)
	}
	closure, err := p.resolveClosure(ctx, c, identity)
	if err != nil {
		return fmt.Errorf("converge publication outcome: %w", err)
	}
	checks, err := p.newestPullRequestChecks(ctx, c)
	if err != nil {
		return fmt.Errorf("converge publication outcome: %w", err)
	}
	title, body, err := desiredPRContent(identity, c, closure, checks)
	if err != nil {
		return fmt.Errorf("converge publication outcome: %w", err)
	}
	number, created, err := p.convergePR(
		ctx, repo, identity, c, title, body, desiredDraftState(closure), false, outcome.PRNumber, func() error {
			return p.gateOutcomeRepair(ctx, c, approvedRecipes, identity)
		},
	)
	if err != nil {
		return fmt.Errorf("converge publication outcome: %w", err)
	}
	if created || number != outcome.PRNumber {
		return fmt.Errorf("converge publication outcome: live pull request #%d, persisted #%d: %w",
			number, outcome.PRNumber, ErrPublicationConflict)
	}
	return nil
}

func (p *Publisher) newestPullRequestChecks(ctx context.Context, c Candidate) (*bool, error) {
	if p.storeDecision == nil {
		return nil, nil
	}
	var checks *bool
	err := p.storeDecision.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		checks, err = tx.NewestPullRequestChecks(ctx, c.Repo)
		return err
	})
	return checks, err
}

func (p *Publisher) gateOutcomeRepair(
	ctx context.Context,
	c Candidate,
	approvedRecipes map[domain.Digest]bool,
	identity Identity,
) error {
	if p.wiringErr != nil {
		return p.wiringErr
	}
	identityInput, err := gatedCandidateIdentityInput(c, approvedRecipes)
	if err != nil {
		return err
	}
	currentIdentity, err := DeriveIdentity(identityInput)
	if err != nil {
		return err
	}
	if currentIdentity != identity {
		return fmt.Errorf("candidate identity changed before repair: %w", ErrPublicationConflict)
	}
	if p.storeDecision != nil {
		if err := p.storeDecision.store.Read(ctx, func(tx *store.ReadTx) error {
			return validateRepairIntent(ctx, tx, c, identity)
		}); err != nil {
			return fmt.Errorf("repair publication intent: %w", err)
		}
	}
	if p.auditor == nil {
		return errors.New("repair publication outcome: no workflow auditor")
	}
	audit, err := p.publicationAudits(ctx, c)
	if err != nil {
		return fmt.Errorf("repair publication outcome: fresh workflow audit: %w", err)
	}
	if c.DispositionHistory != nil {
		if p.storeDecision == nil {
			return errors.New("repair publication outcome: no disposition-history decision store")
		}
		if err := p.nameCrossingCommit(ctx, c.Repo, p.storeDecision.revalidateOutcomeRepair(ctx, c, audit)); err != nil {
			return fmt.Errorf("repair publication outcome: current authority and disposition history: %w", err)
		}
		return nil
	}
	if err := p.gateTrustDrift(ctx, c, audit); err != nil {
		return fmt.Errorf("repair publication outcome: %w", err)
	}
	if err := p.gateAuthorization(ctx, c); err != nil {
		return fmt.Errorf("repair publication outcome: %w", err)
	}
	return nil
}

type GatedHead struct {
	identity Identity
	branch   string
	repo     string
	baseRef  string
	headSHA  string
	issuer   *Publisher
	owner    *Transport
	gated    bool
}

func (g GatedHead) Identity() Identity { return g.identity }

func (g GatedHead) Branch() string { return g.branch }

func (g GatedHead) Repo() string { return g.repo }

func (g GatedHead) BaseRef() string { return g.baseRef }

func (g GatedHead) SourceHeadSHA() string { return g.headSHA }

func gateHead(in IdentityInput, branch string, issuer *Publisher) (GatedHead, error) {
	identity, err := DeriveIdentity(in)
	if err != nil {
		return GatedHead{}, err
	}
	var owner *Transport
	if issuer != nil {
		owner = issuer.transport
	}
	return GatedHead{
		identity: identity,
		branch:   branch,
		repo:     in.Repo,
		baseRef:  in.BaseRef,
		headSHA:  in.SourceHeadSHA,
		issuer:   issuer,
		owner:    owner,
		gated:    true,
	}, nil
}

func (p *Publisher) PublishAfterGate(
	ctx context.Context,
	c Candidate,
	approvedRecipes map[domain.Digest]bool,
	publishHead func(context.Context, GatedHead) error,
) (Result, error) {
	if publishHead == nil {
		return Result{}, errors.New("publish: nil after-gate head publisher")
	}
	return p.publish(ctx, c, approvedRecipes, publishHead, nil)
}

func (p *Publisher) PublishAfterGateAndFinalize(
	ctx context.Context,
	c Candidate,
	approvedRecipes map[domain.Digest]bool,
	publishHead func(context.Context, GatedHead) error,
) (Result, error) {
	if p.storeDecision == nil {
		return Result{}, errors.New("publish: finalization requires one shared store decision boundary")
	}
	result, err := p.PublishAfterGate(ctx, c, approvedRecipes, publishHead)
	if err != nil {
		return Result{}, err
	}
	if err := finalizePublicationResult(
		ctx, p.storeDecision.store, c, result, "",
	); err != nil {
		return Result{}, fmt.Errorf("publish: finalize returned result: %w", err)
	}
	return result, nil
}

func (p *Publisher) PublishExecutionAfterGateAndFinalize(
	ctx context.Context,
	c ExecutionCandidate,
	approvedRecipes map[domain.Digest]bool,
	publishHead func(context.Context, GatedHead) error,
) (Result, error) {
	if publishHead == nil {
		return Result{}, errors.New("publish: nil after-gate head publisher")
	}
	if p.storeDecision == nil {
		return Result{}, errors.New("publish: finalization requires one shared store decision boundary")
	}
	result, err := p.publish(
		ctx, c.Candidate, approvedRecipes, publishHead, &c.ProducingInvocationID,
	)
	if err != nil {
		return Result{}, err
	}
	if err := finalizePublicationResult(
		ctx, p.storeDecision.store, c.Candidate, result,
		c.ProducingInvocationID,
	); err != nil {
		return Result{}, fmt.Errorf("publish: finalize returned result: %w", err)
	}
	return result, nil
}

func (p *Publisher) publish(
	ctx context.Context,
	c Candidate,
	approvedRecipes map[domain.Digest]bool,
	publishHead func(context.Context, GatedHead) error,
	producingInvocationID *domain.InvocationID,
) (Result, error) {
	if c.Successor != nil {
		return Result{}, ErrUnauthorizedPublication
	}
	return p.publishWithTransport(ctx, c, approvedRecipes, publishHead, producingInvocationID)
}

func (p *Publisher) publishWithTransport(
	ctx context.Context,
	c Candidate,
	approvedRecipes map[domain.Digest]bool,
	publishHead func(context.Context, GatedHead) error,
	producingInvocationID *domain.InvocationID,
) (Result, error) {
	if p.wiringErr != nil {
		return Result{}, p.wiringErr
	}
	if producingInvocationID != nil {
		if *producingInvocationID == "" {
			return Result{}, fmt.Errorf(
				"publish: empty producing invocation: %w",
				ErrExecutionExportMissing,
			)
		}
		if p.storeDecision == nil {
			return Result{}, errors.New(
				"publish: execution-bound publication requires one shared store decision boundary",
			)
		}
	}
	if p.auditor == nil {
		return Result{}, errors.New("publish: no workflow auditor")
	}
	repo, err := parseRepo(c.Repo)
	if err != nil {
		return Result{}, fmt.Errorf("publish: %w", err)
	}
	if c.Title == "" {
		return Result{}, errors.New("publish: empty title")
	}
	if err := ValidateCandidateBody(c.Body); err != nil {
		return Result{}, fmt.Errorf("publish: %w", err)
	}
	if c.DispositionHistory != nil {
		if err := c.DispositionHistory.validateCandidate(c.RunID, c.HeadSHA); err != nil {
			return Result{}, fmt.Errorf("publish: disposition history: %w", err)
		}
		if p.storeDecision == nil || c.DispositionHistory.sourceStore == nil ||
			c.DispositionHistory.sourceStore != p.storeDecision.store {
			return Result{}, errors.New("publish: disposition history does not come from the publisher decision store")
		}
	}
	if producingInvocationID != nil {
		if c.DispositionHistory == nil {
			return Result{}, errors.New("publish: execution candidate carries no disposition history")
		}
	}

	identityInput, err := gatedCandidateIdentityInput(c, approvedRecipes)
	if err != nil {
		return Result{}, fmt.Errorf("publish: %w", err)
	}
	identity, err := DeriveIdentity(identityInput)
	if err != nil {
		return Result{}, fmt.Errorf("publish: %w", err)
	}

	branch, err := resolveBranch(identity, c)
	if err != nil {
		return Result{}, err
	}

	closure, err := p.resolveClosure(ctx, c, identity)
	if err != nil {
		return Result{}, fmt.Errorf("publish: %w", err)
	}
	audit, err := p.publicationAudits(ctx, c)
	if err != nil {
		return Result{}, fmt.Errorf("publish: fresh workflow audit: %w", err)
	}
	title, body, err := desiredPRContent(identity, c, closure, audit.tip.PullRequestChecks)
	if err != nil {
		return Result{}, fmt.Errorf("publish: %w", err)
	}
	if parsed, ok := ParseMarker(body); !ok || parsed != identity.Digest() {
		return Result{}, errors.New("publish: candidate body would not parse back to the publication identity marker")
	}
	if err := p.preparePublication(
		ctx, c, audit, identity, producingInvocationID,
	); err != nil {
		return Result{}, err
	}
	if c.Successor != nil {
		if publishHead == nil {
			return Result{}, ErrUnauthorizedPublication
		}
		if _, err := p.observeSuccessorPR(ctx, repo, identity, c); err != nil {
			return Result{}, err
		}
	}
	if publishHead != nil {
		if err := p.taskEffectOpen(ctx, c); err != nil {
			return Result{}, err
		}
		gated, err := gateHead(identityInput, branch, p)
		if err != nil {
			return Result{}, fmt.Errorf("publish: gate candidate head: %w", err)
		}
		if err := publishHead(ctx, gated); err != nil {
			return Result{}, fmt.Errorf("publish: publish candidate head after gate: %w", err)
		}
	}

	result := Result{Identity: identity, Branch: branch}
	if c.Successor != nil {
		ref, err := p.forge.getRef(ctx, repo, branch, "")
		if err != nil || !ref.Exists || ref.SHA != c.HeadSHA {
			return Result{}, errors.Join(err, ErrPublicationConflict)
		}
		result.PRNumber, err = p.convergeSuccessorPR(ctx, repo, identity, c, title, body)
		return result, err
	}

	ref, err := p.forge.getRef(ctx, repo, branch, "")
	if err != nil {
		return Result{}, fmt.Errorf("publish: %w", err)
	}
	switch {
	case ref.Exists && ref.SHA == c.HeadSHA:
	case ref.Exists:
		return Result{}, fmt.Errorf("publish: branch %s exists at a different commit: %w", branch, ErrPublicationConflict)
	default:
		if err := p.taskEffectOpen(ctx, c); err != nil {
			return Result{}, err
		}
		if err := p.forge.createRef(ctx, repo, branch, c.HeadSHA); err != nil {
			return Result{}, fmt.Errorf("publish: %w", err)
		}
		result.BranchCreated = true
	}

	pr, created, err := p.convergePR(ctx, repo, identity, c, title, body, desiredDraftState(closure), true, 0, nil)
	if err != nil {
		return Result{}, err
	}
	result.PRNumber = pr
	result.PRCreated = created
	return result, nil
}

func gatedCandidateIdentityInput(
	c Candidate,
	approvedRecipes map[domain.Digest]bool,
) (IdentityInput, error) {
	digests := make([]domain.Digest, len(c.Artifacts))
	for i, a := range c.Artifacts {
		if err := domain.EligibleForEvidenceSnapshot(a, approvedRecipes); err != nil {
			return IdentityInput{}, err
		}
		if a.Provenance.HeadBinding == domain.HeadBound && a.Provenance.SourceHeadSHA != c.HeadSHA {
			return IdentityInput{}, fmt.Errorf(
				"artifact %s bound to a different head: %w", a.ID, ErrHeadMismatch,
			)
		}
		if c.RecipeDigest == nil ||
			*a.Provenance.VerificationRecipeDigest != *c.RecipeDigest {
			return IdentityInput{}, fmt.Errorf(
				"artifact %s verified under a recipe other than the candidate's: %w",
				a.ID, ErrPublicationConflict,
			)
		}
		digests[i] = a.Digest
	}
	return IdentityInput{
		Repo:            c.Repo,
		BaseRef:         c.BaseRef,
		SourceHeadSHA:   c.HeadSHA,
		ArtifactDigests: digests,
		RecipeDigest:    c.RecipeDigest,
	}, nil
}

type publicationAudits struct {
	tip           domain.WorkflowAudit
	base          *domain.WorkflowAudit
	defaultBranch *domain.WorkflowAudit
}

type publicationTreeAuditor interface {
	AuditDefaultBranch(ctx context.Context, repo, baseRef, tipSHA string) (*domain.WorkflowAudit, error)
	AuditCandidateBase(ctx context.Context, repo, baseRef, sha, tipSHA string) (domain.WorkflowAudit, error)
}

func (p *Publisher) publicationAudits(ctx context.Context, c Candidate) (publicationAudits, error) {
	tip, err := p.auditor.Audit(ctx, c.Repo, c.BaseRef)
	if err != nil {
		return publicationAudits{}, err
	}
	if c.AuthorizationID == nil {
		return publicationAudits{}, ErrUnauthorizedPublication
	}
	auth, found, err := p.authz.Authorization(ctx, *c.AuthorizationID)
	if err != nil {
		return publicationAudits{}, fmt.Errorf("read candidate authorization: %w", err)
	}
	if !found || auth.ID != *c.AuthorizationID || auth.Repo != c.Repo || auth.HeadSHA != c.HeadSHA {
		return publicationAudits{}, ErrUnauthorizedPublication
	}
	if err := auth.Validate(); err != nil {
		return publicationAudits{}, fmt.Errorf("candidate authorization: %w", err)
	}
	source, ok := p.auditor.(publicationTreeAuditor)
	if !ok {
		return publicationAudits{}, errors.New("cannot audit publication workflow trees")
	}
	audits := publicationAudits{tip: tip}
	if auth.BaseSHA != tip.AuditedCommitSHA {
		base, err := source.AuditCandidateBase(ctx, c.Repo, c.BaseRef, auth.BaseSHA, tip.AuditedCommitSHA)
		if err != nil {
			return publicationAudits{}, fmt.Errorf("candidate base %s: %w", auth.BaseSHA, err)
		}
		if base.AuditedCommitSHA != auth.BaseSHA || base.AuditedRef != c.BaseRef || base.Repo != c.Repo {
			return publicationAudits{}, fmt.Errorf("audit does not cover candidate base %s: %w", auth.BaseSHA, ErrTrustProfileDrift)
		}
		audits.base = &base
	}
	audits.defaultBranch, err = source.AuditDefaultBranch(ctx, c.Repo, c.BaseRef, tip.AuditedCommitSHA)
	if err != nil {
		return publicationAudits{}, fmt.Errorf("live default branch: %w", err)
	}
	return audits, nil
}

func (p *Publisher) gateTrustDrift(ctx context.Context, c Candidate, audit publicationAudits) error {
	if c.TrustProfileDigest == nil {
		return fmt.Errorf("candidate carries no trust-profile binding: %w", ErrTrustProfileDrift)
	}
	current, err := p.trust.CurrentTrust(ctx, c.Repo)
	if err != nil {
		return fmt.Errorf("read current trust: %w", err)
	}
	if current.Profile == nil {
		return fmt.Errorf("no current trust profile for %s: %w", c.Repo, ErrTrustProfileDrift)
	}
	if err := current.Profile.Validate(); err != nil {
		return fmt.Errorf("current trust profile for %s: %w", c.Repo, err)
	}
	lookup := func(digest domain.Digest) (domain.AutomationTrustProfile, bool, error) {
		source, ok := p.trust.(TrustProfileSource)
		if !ok {
			return domain.AutomationTrustProfile{}, false, nil
		}
		return source.TrustProfile(ctx, c.Repo, digest)
	}
	adoption := func(runID domain.RunID) (domain.ReviewConfigurationRecoveryTransition, bool, error) {
		source, ok := p.trust.(ReviewAdoptionSource)
		if !ok {
			return domain.ReviewConfigurationRecoveryTransition{}, false, nil
		}
		return source.ReviewConfigurationAdoption(ctx, runID)
	}
	var reviewed reviewedEvidenceLookup
	if source, ok := p.trust.(ReviewedAuditEvidenceSource); ok {
		reviewed = func(digest domain.Digest) (domain.WorkflowAuditEvidence, bool, error) {
			return source.ReviewedWorkflowAuditEvidence(ctx, c.Repo, digest)
		}
	}
	return p.nameCrossingCommit(ctx, c.Repo,
		validateTrustCandidate(c, *current.Profile, audit, lookup, adoption, reviewed))
}

func (p *Publisher) nameCrossingCommit(ctx context.Context, repo string, err error) error {
	var crossing *domain.TrustDriftError
	if !errors.As(err, &crossing) || crossing.Workflow == "" || crossing.Setting != "" || crossing.Commit != "" {
		return err
	}
	source, ok := p.auditor.(WorkflowCommitSource)
	if !ok {
		return err
	}
	if commit, lookupErr := source.LastCommitTouching(ctx, repo, crossing.Workflow, crossing.AuditedCommitSHA); lookupErr == nil {
		crossing.Commit = commit
	}
	return err
}

func validateTrustCandidate(
	c Candidate, profile domain.AutomationTrustProfile, audits publicationAudits,
	lookup func(domain.Digest) (domain.AutomationTrustProfile, bool, error),
	adoption func(domain.RunID) (domain.ReviewConfigurationRecoveryTransition, bool, error),
	reviewed reviewedEvidenceLookup,
) error {
	if c.TrustProfileDigest == nil {
		return fmt.Errorf("candidate carries no trust-profile binding: %w", ErrTrustProfileDrift)
	}
	if err := profile.Validate(); err != nil {
		return fmt.Errorf("current trust profile for %s: %w", c.Repo, err)
	}
	if err := profileSatisfiesCandidateBinding(c, profile, lookup, adoption); err != nil {
		return err
	}
	for _, audit := range []*domain.WorkflowAudit{&audits.tip, audits.base, audits.defaultBranch} {
		if audit == nil {
			continue
		}
		if err := audit.Validate(); err != nil {
			return fmt.Errorf("fresh workflow audit for %s: %w", c.Repo, err)
		}
		if err := domain.EvaluateTrustLimits(profile, *audit); err != nil {
			return err
		}
		if err := evaluateReviewedSettings(profile, *audit, reviewed); err != nil {
			return err
		}
	}
	return nil
}

func profileSatisfiesCandidateBinding(
	c Candidate, profile domain.AutomationTrustProfile,
	lookup func(domain.Digest) (domain.AutomationTrustProfile, bool, error),
	adoption func(domain.RunID) (domain.ReviewConfigurationRecoveryTransition, bool, error),
) error {
	if profile.ProfileDigest == *c.TrustProfileDigest {
		return nil
	}
	drift := fmt.Errorf("candidate bound to trust profile %s, current is %s: %w",
		*c.TrustProfileDigest, profile.ProfileDigest, ErrTrustProfileDrift)
	if c.AdoptedTrustProfileDigest == nil || lookup == nil || adoption == nil ||
		c.RunID == "" || profile.ProfileDigest != *c.AdoptedTrustProfileDigest {
		return drift
	}
	transition, adopted, err := adoption(c.RunID)
	if err != nil {
		return fmt.Errorf("read review configuration adoption for run %s: %w", c.RunID, err)
	}
	if !adopted || transition.Repo != c.Repo ||
		transition.SupersededProfileDigest != *c.TrustProfileDigest ||
		transition.SupersedingProfileDigest != profile.ProfileDigest {
		return drift
	}
	superseded, found, err := lookup(*c.TrustProfileDigest)
	if err != nil {
		return fmt.Errorf("read superseded trust profile %s: %w", *c.TrustProfileDigest, err)
	}
	if !found {
		return drift
	}
	reviewOnly, err := domain.ReviewConfigurationOnlySupersession(superseded, profile)
	if err != nil {
		return fmt.Errorf("validate adopted trust supersession: %w", err)
	}
	if !reviewOnly {
		return drift
	}
	return nil
}

func (p *Publisher) gateAuthorization(ctx context.Context, c Candidate) error {
	if p.storeDecision != nil {
		if err := p.storeDecision.store.Read(ctx, func(tx *store.ReadTx) error { return validateCurrentScopeDecision(ctx, tx, c) }); err != nil {
			return err
		}
	} else if c.ScopeDecision != nil {
		return ErrUnauthorizedPublication
	}
	if c.AuthorizationID == nil {
		return fmt.Errorf("candidate carries no authorization binding: %w", ErrUnauthorizedPublication)
	}
	if c.RecipeDigest == nil {
		return fmt.Errorf("candidate carries no recipe digest to bind the authorization: %w", ErrUnauthorizedPublication)
	}
	if c.TrustProfileDigest == nil {
		return fmt.Errorf("candidate carries no trust-profile binding: %w", ErrUnauthorizedPublication)
	}
	auth, found, err := p.authz.Authorization(ctx, *c.AuthorizationID)
	if err != nil {
		return fmt.Errorf("read candidate authorization: %w", err)
	}
	if !found {
		return fmt.Errorf("no authorization recorded under %s: %w", *c.AuthorizationID, ErrUnauthorizedPublication)
	}
	return validateAuthorizationCandidate(c, auth)
}

func validateAuthorizationCandidate(c Candidate, auth domain.CandidateAuthorization) error {
	if c.AuthorizationID == nil {
		return fmt.Errorf("candidate carries no authorization binding: %w", ErrUnauthorizedPublication)
	}
	if c.RecipeDigest == nil {
		return fmt.Errorf("candidate carries no recipe digest to bind the authorization: %w", ErrUnauthorizedPublication)
	}
	if c.TrustProfileDigest == nil {
		return fmt.Errorf("candidate carries no trust-profile binding: %w", ErrUnauthorizedPublication)
	}
	if err := auth.Validate(); err != nil {
		return fmt.Errorf("candidate authorization %s: %w", *c.AuthorizationID, err)
	}
	evidenceDigest, err := domain.ComputeEvidenceSnapshotDigest(c.Artifacts)
	if err != nil {
		return fmt.Errorf("digest candidate evidence snapshot: %w", err)
	}
	if auth.Repo != c.Repo || auth.HeadSHA != c.HeadSHA ||
		auth.VerificationRecipeDigest != *c.RecipeDigest ||
		auth.EvidenceSnapshotDigest != evidenceDigest ||
		auth.TrustProfileDigest != *c.TrustProfileDigest {
		return fmt.Errorf("authorization %s does not describe the candidate: %w", auth.ID, ErrUnauthorizedPublication)
	}
	if !auth.AuthorizesPublication {
		return fmt.Errorf("authorization %s does not authorize publication: %w", auth.ID, ErrUnauthorizedPublication)
	}
	if !reflect.DeepEqual(c.Advisories, AdvisoryFindings(auth.Findings)) {
		return fmt.Errorf("candidate advisories do not match authorization %s: %w", auth.ID, ErrUnauthorizedPublication)
	}
	_, _, err = validateVerificationCandidate(c, auth)
	return err
}

func (p *Publisher) preparePublication(
	ctx context.Context,
	c Candidate,
	audit publicationAudits,
	identity Identity,
	producingInvocationID *domain.InvocationID,
) error {
	var sourceInvocationID domain.InvocationID
	if c.Successor != nil && (p.storeDecision == nil || producingInvocationID == nil) {
		return ErrUnauthorizedPublication
	}
	if producingInvocationID != nil {
		sourceInvocationID = *producingInvocationID
	}
	if c.ScopeDecision != nil && sourceInvocationID == "" {
		return fmt.Errorf("scope decision requires an execution-bound publication intent: %w", ErrUnauthorizedPublication)
	}
	intent, err := intentForCandidate(c, identity, sourceInvocationID)
	if err != nil {
		return fmt.Errorf("publish: %w", err)
	}
	payload, err := intent.Encode()
	if err != nil {
		return fmt.Errorf("publish: %w", err)
	}
	key, err := IntentKey(c.InvocationID, IntentKindPublication)
	if err != nil {
		return fmt.Errorf("publish: %w", err)
	}
	claim, err := candidateReservationClaim(c)
	if err != nil {
		return fmt.Errorf("publish: %w", err)
	}
	var prior []byte
	var recorded bool
	if p.storeDecision != nil {
		prior, recorded, err = p.storeDecision.prepare(
			ctx, c, identity, audit, key, payload, claim, producingInvocationID,
		)
		err = p.nameCrossingCommit(ctx, c.Repo, err)
	} else {
		if claim != nil {
			if _, ok := p.ledger.(*StoreLedger); !ok {
				return fmt.Errorf(
					"publish: invocation %s is reserved and needs a store-backed ledger: %w",
					c.InvocationID, ErrInvocationReserved,
				)
			}
		}
		if err := p.gateTrustDrift(ctx, c, audit); err != nil {
			return fmt.Errorf("publish: %w", err)
		}
		if err := p.gateAuthorization(ctx, c); err != nil {
			return fmt.Errorf("publish: %w", err)
		}
		prior, recorded, err = p.ledger.Record(ctx, key, IntentKindPublication, payload, claim)
	}
	if err != nil {
		return fmt.Errorf("publish: prepare decision: %w", err)
	}
	if !recorded {
		committed, err := DecodeIntent(prior)
		if err != nil {
			return fmt.Errorf("publish: recorded intent for %s: %w", key, err)
		}
		if !intentsCompatible(committed, intent) {
			return fmt.Errorf("publish: invocation %s already committed a different intent: %w", c.InvocationID, ErrPublicationConflict)
		}
	}
	return nil
}

func (p *Publisher) convergePR(
	ctx context.Context,
	repo repoRef,
	identity Identity,
	c Candidate,
	title string,
	body string,
	wantDraft *bool,
	allowCreate bool,
	expectedPRNumber int,
	beforeRepair func() error,
) (number int, created bool, err error) {
	branch, err := resolveBranch(identity, c)
	if err != nil {
		return 0, false, err
	}
	prs, err := p.forge.listPRsByHead(ctx, repo, branch)
	if err != nil {
		return 0, false, fmt.Errorf("publish: %w", err)
	}

	var ours []prState
	for _, pr := range prs {
		parsed, ok := ParseMarker(pr.Body)
		if !ok || parsed != identity.Digest() {
			return 0, false, fmt.Errorf("publish: %w", &ForeignPullRequestError{Number: pr.Number, Branch: branch})
		}
		ours = append(ours, pr)
	}
	switch {
	case len(ours) > 1:
		return 0, false, fmt.Errorf("publish: %d pull requests carry identity %s: %w", len(ours), identity.Digest(), ErrPublicationConflict)
	case len(ours) == 1:
		pr := ours[0]
		if expectedPRNumber > 0 && pr.Number != expectedPRNumber {
			return 0, false, fmt.Errorf(
				"publish: live pull request #%d, persisted #%d: %w",
				pr.Number, expectedPRNumber, ErrPublicationConflict,
			)
		}
		if pr.State != "open" {
			if !allowCreate && prMatchesPublicationCoordinates(pr, repo, identity, c, branch) &&
				pr.Title == title && pr.Body == body {
				return pr.Number, false, nil
			}
			return 0, false, fmt.Errorf("publish: pull request #%d for identity %s is closed: %w", pr.Number, identity.Digest(), ErrPublicationConflict)
		}
		if !prMatchesCandidate(pr, repo, identity, c, branch) {
			return 0, false, fmt.Errorf("publish: pull request #%d head or base does not match the candidate: %w", pr.Number, ErrPublicationConflict)
		}
		contentDiffers := pr.Title != title || pr.Body != body
		draftDiffers := wantDraft != nil && pr.Draft != *wantDraft
		if contentDiffers || draftDiffers {
			if beforeRepair != nil {
				if err := beforeRepair(); err != nil {
					return 0, false, fmt.Errorf("publish: repair gate: %w", err)
				}
			}
			if err := p.taskEffectOpen(ctx, c); err != nil {
				return 0, false, err
			}
		}
		if contentDiffers {
			patched, err := p.forge.updatePR(ctx, repo, pr.Number, title, body)
			if err != nil {
				return 0, false, fmt.Errorf("publish: %w", err)
			}
			if !prMatchesCandidate(patched, repo, identity, c, branch) {
				return 0, false, fmt.Errorf("publish: pull request #%d moved while converging: %w", pr.Number, ErrPublicationConflict)
			}
			if patched.Title != title || patched.Body != body {
				return 0, false, fmt.Errorf("publish: pull request #%d content was not stored as sent: %w", pr.Number, ErrPublicationConflict)
			}
			pr = patched
		}
		if wantDraft != nil && pr.Draft != *wantDraft {
			if contentDiffers {
				if err := p.taskEffectOpen(ctx, c); err != nil {
					return 0, false, err
				}
			}
			if err := p.forge.setPRDraft(ctx, repo, pr.Number, pr.NodeID, *wantDraft); err != nil {
				return 0, false, fmt.Errorf("publish: %w", err)
			}
		}
		return pr.Number, false, nil
	}
	if !allowCreate {
		return 0, false, fmt.Errorf("publish: no pull request carries identity %s: %w",
			identity.Digest(), ErrPublicationConflict)
	}

	if err := p.taskEffectOpen(ctx, c); err != nil {
		return 0, false, err
	}
	pr, err := p.forge.createPR(ctx, repo, branch, c.BaseRef, title, body, wantDraft != nil && *wantDraft)
	if err != nil {
		return 0, false, fmt.Errorf("publish: %w", err)
	}
	if !prMatchesCandidate(pr, repo, identity, c, branch) {
		return 0, false, fmt.Errorf("publish: created pull request #%d head or base does not match the candidate: %w", pr.Number, ErrPublicationConflict)
	}
	if pr.Title != title || pr.Body != body {
		return 0, false, fmt.Errorf("publish: created pull request #%d content was not stored as sent: %w", pr.Number, ErrPublicationConflict)
	}
	if wantDraft != nil && pr.Draft != *wantDraft {
		return 0, false, fmt.Errorf("publish: created pull request #%d draft state does not match: %w", pr.Number, ErrPublicationConflict)
	}
	return pr.Number, true, nil
}

func prMatchesCandidate(pr prState, repo repoRef, identity Identity, c Candidate, branch string) bool {
	return pr.State == "open" &&
		prMatchesPublicationCoordinates(pr, repo, identity, c, branch)
}

func prMatchesPublicationCoordinates(
	pr prState,
	repo repoRef,
	identity Identity,
	c Candidate,
	branch string,
) bool {
	parsed, ok := ParseMarker(pr.Body)
	return (pr.State == "open" || pr.State == "closed") &&
		pr.HeadRef == branch &&
		pr.HeadSHA == c.HeadSHA &&
		pr.HeadRepo == repo.path() &&
		pr.BaseRef == c.BaseRef &&
		pr.BaseRepo == repo.path() &&
		ok && parsed == identity.Digest()
}

func desiredPRContent(
	identity Identity, c Candidate, closure closureResolution, pullRequestChecks *bool,
) (title, body string, err error) {
	parts := make([]string, 0, 6)
	sourceReference, err := renderSourceReference(closure)
	if err != nil {
		return "", "", err
	}
	if opening := placeSourceReference(sourceReference, c.Body); opening != "" {
		parts = append(parts, opening)
	}
	report, artifact, err := candidateVerificationReport(c)
	if err != nil {
		return "", "", err
	}
	var ran *verify.Report
	if artifact != nil {
		ran = &report
	}
	if ran != nil || c.DispositionHistory != nil {
		section, err := renderVerification(ran, c.DispositionHistory, pullRequestChecks != nil && !*pullRequestChecks)
		if err != nil {
			return "", "", err
		}
		parts = append(parts, section)
	}
	if len(c.Advisories) > 0 {
		parts = append(parts, renderAdvisories(c.Advisories))
	}
	if c.ScopeDecision != nil {
		section, err := renderScopeDecision(*c.ScopeDecision)
		if err != nil {
			return "", "", err
		}
		parts = append(parts, section)
	}
	parts = append(parts, identity.Marker())
	body = strings.Join(parts, "\n\n")
	if len(body) > maxPullRequestBodyBytes {
		return "", "", fmt.Errorf(
			"composed pull request body exceeds %d bytes", maxPullRequestBodyBytes,
		)
	}
	return c.Title, body, nil
}

func desiredDraftState(closure closureResolution) *bool {
	if !closure.managed {
		return nil
	}
	draft := closure.outcome.Hold == domain.ClosureHoldDraft
	return &draft
}

func resolveBranch(identity Identity, c Candidate) (string, error) {
	if c.Successor != nil {
		if err := c.Successor.Validate(c.BaseRef); err != nil || c.Branch != c.Successor.Branch {
			return "", errors.Join(err, ErrPublicationConflict)
		}
		return c.Successor.Branch, nil
	}
	if c.Branch == "" {
		return identity.BranchName(), nil
	}
	if err := publicationrecord.ValidateDeclaredBranch(c.Branch, c.BaseRef); err != nil {
		return "", err
	}
	return c.Branch, nil
}

func ValidateIntentBranch(intent Intent, c Candidate, identity Identity) error {
	branch, err := resolveBranch(identity, c)
	if err != nil {
		return err
	}
	if branch != publicationrecord.ExpectedBranch(intent) {
		return fmt.Errorf("intent branch %q differs from candidate branch %q: %w", publicationrecord.ExpectedBranch(intent), branch, ErrPublicationConflict)
	}
	return nil
}
