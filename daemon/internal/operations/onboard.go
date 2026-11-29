package operations

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/projectimage"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/verify"
)

// ProjectImageBuilder is the exact reusable #334 primitive consumed by
// onboarding. The interface exists only to make orchestration testable.
type ProjectImageBuilder interface {
	Build(context.Context, projectimage.Request) (domain.ProjectImage, error)
}

// InstallationGate carries the janitor's latest complete observation of
// trusted and pending remote grants. Onboarding reads it before promoting a
// pending intent, polls it until the janitor covers the promoted binding, and
// rechecks it at the final activation boundary because the project-image
// build may be long-running.
type InstallationGate interface {
	AllowsRepository(registrationID, installationID, repositoryID int64) bool
	PendingReady(publish.PendingInstallationEnvelope) (int64, bool)
}

// OnboardPolicy carries the owner choices that cannot be inferred from a
// workflow audit. Effective authority is copied from the retained audit into
// the proposed profile so the one review sees every privilege it approves.
type OnboardPolicy struct {
	PRExecution    domain.PRExecutionMode
	CommitPlan     domain.CommitPlanMode
	MessageRuleset domain.MessageRuleset
	ReviewMode     domain.ReviewMode
	ReviewConfig   domain.Digest
	ProtectedPaths domain.ProtectedPathConfig
	// ExternalReviewers is the owner's allowlist of reviewers outside
	// Freeside whose findings may start a round (plan §5.19). Empty admits
	// nobody and proposes the same profile as before the field existed.
	ExternalReviewers []domain.ExternalReviewer
	// CandidateAutomationChanges is the owner's stance on candidate edits to
	// automation-control paths (plan §5.5): block refuses them at import,
	// advisory publishes them with an advisory finding. The profile digest,
	// and so the approval digest, binds it.
	CandidateAutomationChanges domain.AutomationChangePolicy
}

// OnboardRequest binds the review and image build to one repository identity.
// ApprovalDigest is empty on the review pass and must exactly match the
// returned review digest on the applying pass. Exactly one of Image and
// NoImage is set.
type OnboardRequest struct {
	Repository     string
	RepositoryID   int64
	RegistrationID int64
	BaseRef        string
	Policy         OnboardPolicy
	ApprovalDigest domain.Digest
	Image          projectimage.Request
	NoImage        *NoImageRequest
}

// NoImageRequest onboards a project that has no project image (plan §5.7, "A
// project may have no project image"). Approving it binds Recipe, read at
// CommitSHA, in the project's recipe_binding settings section, and builds
// nothing.
type NoImageRequest struct {
	ProjectID domain.ProjectID
	CommitSHA string
	Recipe    []byte
}

// InstallationReview is the non-secret selected-installation identity bound
// to the onboarding result.
type InstallationReview struct {
	RegistrationID int64                      `json:"registration_id"`
	InstallationID int64                      `json:"installation_id"`
	Account        string                     `json:"account"`
	AccountID      int64                      `json:"account_id"`
	RepositoryID   int64                      `json:"repository_id"`
	Pending        *PendingInstallationReview `json:"pending,omitempty"`
}

// PendingInstallationReview binds approval to the exact authority frontier
// that received the janitor's temporary reconciliation exception.
type PendingInstallationReview struct {
	ActiveEpoch            int64     `json:"active_epoch"`
	DurableIntentRevision  int64     `json:"durable_intent_revision"`
	AuthoredInstallationID int64     `json:"authored_installation_id"`
	CurrentRepositoryIDs   []int64   `json:"current_repository_ids"`
	ExpectedRepositoryIDs  []int64   `json:"expected_repository_ids"`
	RequiredRepositoryMode string    `json:"required_repository_mode"`
	ExpiresAt              time.Time `json:"expires_at"`
}

// ProjectImageReview is the complete security-relevant image request rendered
// for approval. RecipeDigest binds the exact recipe bytes without embedding
// the operator-supplied document in every result.
type ProjectImageReview struct {
	Repository        string          `json:"repository"`
	RepositoryID      int64           `json:"repository_id"`
	CommitSHA         string          `json:"commit_sha"`
	RecipeDigest      domain.Digest   `json:"recipe_digest"`
	BaseImageRef      domain.ImageRef `json:"base_image_ref"`
	BaseBuildRef      string          `json:"base_build_ref"`
	Registry          string          `json:"registry"`
	LocalRegistryPort int             `json:"local_registry_port"`
	ImageName         string          `json:"image_name"`
	RefTag            string          `json:"ref_tag"`
	DNS               []string        `json:"dns"`
	BuildProxy        string          `json:"build_proxy"`
	// GoModuleDir is the declared Go module directory. It is omitted when
	// empty so a review that declares none keeps its earlier approval digest.
	GoModuleDir string `json:"go_module_dir,omitempty"`
	// SwiftPackageDir is the declared Swift package directory, omitted when
	// empty for the same reason.
	SwiftPackageDir string `json:"swift_package_dir,omitempty"`
}

// RecipeBindingReview is what a no-image approval binds: the project, and
// the recipe at the reviewed commit of its repository.
type RecipeBindingReview struct {
	ProjectID    domain.ProjectID `json:"project_id"`
	Repository   string           `json:"repository"`
	RepositoryID int64            `json:"repository_id"`
	CommitSHA    string           `json:"commit_sha"`
	RecipeDigest domain.Digest    `json:"recipe_digest"`
}

func (r RecipeBindingReview) binding() domain.RecipeBinding {
	return domain.RecipeBinding{
		Repository: r.Repository, RepositoryID: r.RepositoryID,
		CommitSHA: r.CommitSHA, RecipeDigest: r.RecipeDigest,
	}
}

// OnboardResult is either a review-required projection or a completed,
// activated profile plus its durable project image, or, for a project with
// none, the recipe binding in its settings. RecipeBinding is set only for a
// no-image request, which leaves ImageRequest and ProjectImage unset.
//
// Carried marks a review pass that completed without an approval because
// nothing the active approval trusts changed (Onboard.Run). Changes lists,
// on a review_required result for a repository with an active profile, what
// differs from that approval.
//
// ReviewedCommitSHA is set only when an approval applied at a base-ref tip
// that moved after the review: it names the reviewed commit, which the
// approval digest binds, while ImageRequest or RecipeBinding names the live
// tip the image serves or the recipe is bound at. ApprovalDigest is then the
// owner's digest, computed over that with the reviewed commit in place of the
// tip.
type OnboardResult struct {
	Status            string                        `json:"status"`
	ApprovalDigest    domain.Digest                 `json:"approval_digest"`
	ReviewedCommitSHA string                        `json:"reviewed_commit_sha,omitempty"`
	Carried           bool                          `json:"carried,omitempty"`
	Changes           []OnboardChange               `json:"changes,omitempty"`
	Profile           domain.AutomationTrustProfile `json:"profile"`
	Review            store.WorkflowAuditReview     `json:"review"`
	Installation      InstallationReview            `json:"installation"`
	ImageRequest      ProjectImageReview            `json:"image_request,omitzero"`
	ProjectImage      *domain.ProjectImage          `json:"project_image,omitempty"`
	RecipeBinding     *RecipeBindingReview          `json:"recipe_binding,omitempty"`
	OperatingMode     domain.OperatingMode          `json:"operating_mode"`
	IsolationClass    string                        `json:"isolation_class"`
}

// OnboardChange is one reason a review cannot carry the active approval
// forward. A field change names a top-level profile field, or
// image.recipe_digest or image.base_image_ref, with the approved and proposed
// JSON values; a reason change says in prose why the admitted image or the
// installation needs the owner.
type OnboardChange struct {
	Field    string          `json:"field,omitempty"`
	Approved json.RawMessage `json:"approved,omitempty"`
	Proposed json.RawMessage `json:"proposed,omitempty"`
	Reason   string          `json:"reason,omitempty"`
}

// MovedTipError reports that the live base-ref tip, which the fresh workflow
// audit covers, is not the requested commit, and that onboarding can't go on
// at it. Onboarding audits only the live tip, so the caller reruns the review
// at Tip. A review pass always ends here. An approval ends here only when
// something it covers differs at Tip; Changes then names what, and is never
// empty.
type MovedTipError struct {
	Tip     string
	Commit  string
	Changes []OnboardChange
}

func (e *MovedTipError) Error() string {
	if len(e.Changes) != 0 {
		return fmt.Sprintf(
			"onboard: the base ref's live tip is %s, not -commit %s, and what the approval covers "+
				"differs there; the workflow audit covers only the live tip",
			e.Tip, e.Commit)
	}
	return fmt.Sprintf(
		"onboard: the base ref's live tip is %s, not -commit %s; the workflow audit covers only the live tip",
		e.Tip, e.Commit)
}

// ExpiredIntentError reports that the pending installation intent a call
// relies on expired before onboarding promoted it. An expired intent can't be
// promoted or resumed; only a new intent recovers, and it changes the
// approval digest.
type ExpiredIntentError struct {
	RegistrationID        int64
	DurableIntentRevision int64
	ExpectedAccount       string
	ExpectedRepositoryIDs []int64
	ExpiresAt             time.Time
}

func (e *ExpiredIntentError) Error() string {
	return fmt.Sprintf(
		"onboard: pending installation intent revision %d of registration %d for account %s "+
			"and repositories %v expired at %s",
		e.DurableIntentRevision, e.RegistrationID, e.ExpectedAccount,
		e.ExpectedRepositoryIDs, e.ExpiresAt.UTC().Format(time.RFC3339))
}

// NewExpiredIntentError names envelope's intent as expired.
func NewExpiredIntentError(envelope publish.PendingInstallationEnvelope) *ExpiredIntentError {
	return &ExpiredIntentError{
		RegistrationID:        envelope.RegistrationID,
		DurableIntentRevision: envelope.DurableIntentRevision,
		ExpectedAccount:       envelope.ExpectedAccount,
		ExpectedRepositoryIDs: slices.Clone(envelope.ExpectedRepositoryIDs),
		ExpiresAt:             envelope.ExpiresAt,
	}
}

// promotedCoverageWait bounds how long an approval waits, after promoting a
// pending intent, for a janitor pass to cover the new trusted binding. The
// onboarding janitor passes every half second, so a minute is many passes;
// running out means the janitor is not reconciling the binding, not that a
// pass is slow.
const (
	promotedCoverageWait = time.Minute
	promotedCoveragePoll = 250 * time.Millisecond
)

// BaseInputsReader reads, from one exact commit, the inputs a project image
// of layout records (projectimage.ObserveBaseInputs).
type BaseInputsReader func(
	ctx context.Context, commitSHA string, layout domain.ProjectImageInputLayout,
) (domain.ProjectImageBaseInputs, error)

// RecipeReader reads the verification recipe the project image of one exact
// commit bakes.
type RecipeReader func(ctx context.Context, commitSHA string) ([]byte, error)

// RecipeBindingWriter appends binding to project's settings as a
// recipe_binding revision, through the settings gate, in tx.
type RecipeBindingWriter func(
	ctx context.Context, tx *store.WriteTx, project domain.ProjectID, binding domain.RecipeBinding,
) error

// Onboard composes a fresh workflow audit, owner policy, and the reusable
// project-image builder. It deliberately carries no second audit or image
// implementation. Builder and BaseInputs serve only an image request, and
// Bindings only a no-image one.
type Onboard struct {
	Store     *store.Store
	Builder   ProjectImageBuilder
	Bindings  RecipeBindingWriter
	Auditor   publish.WorkflowAuditor
	Authority publish.InstallationAuthoritySource
	Documents AuthorityDocumentStore
	Gate      InstallationGate
	// BaseInputs decides, with the admitted image's record, whether that
	// image serves the requested commit without a build.
	BaseInputs BaseInputsReader
	// Recipe reads the recipe at a base-ref tip that moved after the review,
	// which an approval applies at only when the recipe is the one reviewed.
	Recipe RecipeReader
	Now    func() time.Time
}

// Run returns the complete digest-bound review until the operator supplies
// that proposed profile's exact digest. The applying pass builds and records
// the project image before activating the profile, so a failed build cannot
// leave a repository with an active profile and no runtime artifact.
//
// An applying pass over a pending intent, for a repository no trust profile
// covers, promotes the installation first, before any build or reuse, so the
// build cannot outlast the intent: the owner's response and an image build
// used to have to fit in the intent's one hour (#3437). The binding is then
// trusted, but the runtime minter mints nothing for a repository without a
// profile, and this one gets its profile only after the image is recorded. A
// build that fails after promotion leaves the installation trusted, and the
// rerun reviews it as trusted, with a new approval digest. A repository that
// already has a profile promotes after the image and activates at once, as
// before, because that profile could mint through the promoted binding. See
// devlog/2026-11-20-1130-promote-before-build.md.
//
// Two shortcuts skip work the active approval already covers. The applying
// pass reuses the admitted image instead of building when that image serves
// the commit. The review pass carries the approval forward, re-activating
// the active profile with no owner approval, when the installation is
// already trusted, the proposed profile's digest equals the active one, and
// the admitted image serves the commit: the profile digest binds every
// workflow, setting, and policy fact the owner approved, and the image check
// binds the recipe, base, destination, toolchain layout, and dependency
// manifests. Anything else needs the owner, and the result's Changes say why.
//
// The workflow audit always covers the base ref's live tip. A review pass
// whose request names another commit returns MovedTipError. An approval of
// a review at a commit the tip has since left applies at the tip when
// everything the owner approved is the same there: it recomputes the
// profile from the tip's audit, recomputes the approval digest with the
// reviewed commit in place of the tip, and requires that digest and the
// tip's recipe to match the reviewed ones. It then reuses or builds the
// image at the tip. Otherwise it returns MovedTipError naming what differs
// (devlog/2026-11-21-0756-onboard-approval-at-moved-tip.md).
//
// A no-image request follows the same review, promotion, moved-tip, and
// activation rules, with the recipe binding in the image's place: the
// applying pass records the profile and the binding together, before
// activation, and builds nothing. Its approval is never carried forward.
// See devlog/2026-11-28-1911-onboard-no-image.md.
func (o Onboard) Run(ctx context.Context, req OnboardRequest) (OnboardResult, error) {
	if o.Store == nil || o.Auditor == nil || o.Authority == nil || o.Recipe == nil || o.Now == nil ||
		(req.NoImage == nil && (o.Builder == nil || o.BaseInputs == nil)) ||
		(req.NoImage != nil && o.Bindings == nil) {
		return OnboardResult{}, errors.New("onboard: nil dependency")
	}
	if req.Repository == "" || req.RepositoryID <= 0 ||
		req.RegistrationID <= 0 || req.BaseRef == "" {
		return OnboardResult{}, errors.New(
			"onboard: repository, repository ID, registration ID, and base ref are required")
	}
	var approvedImageRequest projectimage.Request
	var binding *RecipeBindingReview
	var reviewCommit string
	if req.NoImage != nil {
		if !reflect.ValueOf(req.Image).IsZero() {
			return OnboardResult{}, errors.New("onboard: a no-image request names a project image")
		}
		review, err := o.reviewRecipeBinding(ctx, req)
		if err != nil {
			return OnboardResult{}, err
		}
		binding, reviewCommit = &review, review.CommitSHA
	} else {
		approvedImageRequest = projectimage.NormalizeRequest(cloneProjectImageRequest(req.Image))
		if approvedImageRequest.Repository != req.Repository ||
			approvedImageRequest.RepositoryID != req.RepositoryID {
			return OnboardResult{}, errors.New("onboard: project image repository binding differs")
		}
		reviewCommit = approvedImageRequest.CommitSHA
	}
	owner, _, ok := strings.Cut(req.Repository, "/")
	if !ok || owner == "" {
		return OnboardResult{}, errors.New("onboard: repository must be owner/name")
	}
	authority, err := o.Authority.InstallationAuthority(ctx, req.RegistrationID)
	if err != nil {
		return OnboardResult{}, fmt.Errorf("onboard: resolve installation authority: %w", err)
	}
	var bindings []publish.TrustedInstallation
	for _, binding := range authority.TrustedInstallations {
		if slices.Contains(binding.RepositoryIDs, req.RepositoryID) {
			bindings = append(bindings, binding)
		}
	}
	if len(bindings) > 1 {
		return OnboardResult{}, fmt.Errorf(
			"onboard: repository %d resolves to %d trusted installations, want exactly one",
			req.RepositoryID, len(bindings))
	}
	var (
		installation  InstallationReview
		pending       bool
		pendingReview *publish.PendingInstallationEnvelope
	)
	if len(bindings) == 1 {
		binding := bindings[0]
		if binding.RegistrationID != req.RegistrationID ||
			!strings.EqualFold(binding.Account, owner) {
			return OnboardResult{}, errors.New("onboard: selected installation identity differs")
		}
		installation = InstallationReview{
			RegistrationID: binding.RegistrationID,
			InstallationID: binding.InstallationID,
			Account:        binding.Account,
			AccountID:      binding.AccountID,
			RepositoryID:   req.RepositoryID,
		}
	} else {
		envelope := authority.Pending
		added := pendingRepositoryDelta(envelope)
		if envelope == nil ||
			envelope.ActiveEpoch != authority.ActiveEpoch ||
			envelope.DurableIntentRevision != authority.DurableIntentRevision ||
			!strings.EqualFold(envelope.ExpectedAccount, owner) ||
			len(added) != 1 || added[0] != req.RepositoryID ||
			envelope.RequiredRepositoryMode != "selected" {
			return OnboardResult{}, fmt.Errorf(
				"onboard: repository %d has no current exact pending installation",
				req.RepositoryID)
		}
		if !envelope.ExpiresAt.After(o.Now().UTC()) {
			return OnboardResult{}, NewExpiredIntentError(*envelope)
		}
		if o.Gate == nil {
			return OnboardResult{}, errors.New(
				"onboard: pending installation has not passed canonical grant reconciliation")
		}
		installationID, ready := o.Gate.PendingReady(*envelope)
		if !ready {
			return OnboardResult{}, errors.New(
				"onboard: pending installation has not passed canonical grant reconciliation")
		}
		pendingReview = cloneResolvedPending(envelope, installationID)
		installation = InstallationReview{
			RegistrationID: req.RegistrationID,
			InstallationID: installationID,
			Account:        pendingReview.ExpectedAccount,
			AccountID:      pendingReview.ExpectedAccountID,
			RepositoryID:   req.RepositoryID,
			Pending: &PendingInstallationReview{
				ActiveEpoch:            envelope.ActiveEpoch,
				DurableIntentRevision:  envelope.DurableIntentRevision,
				AuthoredInstallationID: envelope.InstallationID,
				CurrentRepositoryIDs:   slices.Clone(envelope.CurrentRepositoryIDs),
				ExpectedRepositoryIDs:  slices.Clone(envelope.ExpectedRepositoryIDs),
				RequiredRepositoryMode: envelope.RequiredRepositoryMode,
				ExpiresAt:              envelope.ExpiresAt,
			},
		}
		pending = true
	}
	audit, err := o.Auditor.Audit(ctx, req.Repository, req.BaseRef)
	if err != nil {
		return OnboardResult{}, fmt.Errorf("onboard: audit workflow authority: %w", err)
	}
	movedTip := audit.AuditedCommitSHA != reviewCommit
	if movedTip && req.ApprovalDigest == "" {
		return OnboardResult{}, &MovedTipError{Tip: audit.AuditedCommitSHA, Commit: reviewCommit}
	}
	profile, err := proposedProfile(req, audit)
	if err != nil {
		return OnboardResult{}, err
	}
	// The approval digest binds the request as reviewed, commit included, so
	// an approval reviewed at another commit is checked against exactly what
	// the owner saw.
	var approvalDigest domain.Digest
	if binding != nil {
		approvalDigest, err = noImageApprovalDigest(profile.ProfileDigest, installation, *binding)
	} else {
		approvalDigest, err = onboardApprovalDigest(
			profile.ProfileDigest, installation, projectImageReview(approvedImageRequest))
	}
	if err != nil {
		return OnboardResult{}, err
	}
	// imageRequest is what the image serves: the approved request, or, at a
	// moved tip, the same request at the tip with the tip's recipe bytes. A
	// recipe binding moves to the tip the same way, its recipe unchanged.
	imageRequest := approvedImageRequest
	var reviewedCommit string
	if movedTip {
		if binding != nil {
			if _, err := o.movedTipRecipe(ctx, req, audit, reviewCommit, "recipe_binding.recipe_digest",
				binding.RecipeDigest, profile, approvalDigest); err != nil {
				return OnboardResult{}, err
			}
			binding.CommitSHA = audit.AuditedCommitSHA
		} else {
			imageRequest, err = o.movedTipRequest(
				ctx, req, audit, approvedImageRequest, profile, approvalDigest)
			if err != nil {
				return OnboardResult{}, err
			}
		}
		reviewedCommit = reviewCommit
	}
	if err := o.Store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		_, err := tx.RecordWorkflowAudit(ctx, audit)
		return err
	}); err != nil {
		return OnboardResult{}, fmt.Errorf("onboard: record fresh workflow audit: %w", err)
	}
	var review store.WorkflowAuditReview
	if err := o.Store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		review, err = tx.WorkflowAuditReviewForProfile(ctx, profile)
		return err
	}); err != nil {
		return OnboardResult{}, fmt.Errorf("onboard: load workflow-audit review: %w", err)
	}
	result := OnboardResult{
		Status: "review_required", Profile: profile, Review: review,
		ApprovalDigest:    approvalDigest,
		ReviewedCommitSHA: reviewedCommit,
		Installation:      installation,
		RecipeBinding:     binding,
		OperatingMode:     domain.ModeAttendedDev,
		IsolationClass:    "process_local",
	}
	var reusable *domain.ProjectImage
	var imageChanges []OnboardChange
	if binding != nil {
		imageChanges, err = o.recipeBindingChanges(ctx, *binding)
		if err != nil {
			return OnboardResult{}, err
		}
	} else {
		result.ImageRequest = projectImageReview(imageRequest)
		reusable, imageChanges, err = o.servingImage(ctx, imageRequest)
		if err != nil {
			return OnboardResult{}, err
		}
	}
	if req.ApprovalDigest == "" {
		active, found, activeChange, err := o.activeProfile(ctx, req.Repository)
		if err != nil {
			return OnboardResult{}, err
		}
		if !found {
			// A first onboarding shows no changes, except a recipe a stored
			// binding (one whose activation failed, or one settings set) names.
			if binding != nil && imageChanges[0].Field != "" {
				result.Changes = imageChanges
			}
			return result, nil
		}
		if !pending && activeChange == nil &&
			active.ProfileDigest == profile.ProfileDigest && reusable != nil {
			if err := o.recheckTrustedInstallation(ctx, req.RegistrationID, installation); err != nil {
				return OnboardResult{}, err
			}
			if err := o.activate(ctx, profile); err != nil {
				return OnboardResult{}, err
			}
			result.Status = "complete"
			result.Carried = true
			result.ProjectImage = reusable
			return result, nil
		}
		if activeChange != nil {
			result.Changes = append(result.Changes, *activeChange)
		} else {
			result.Changes, err = profileChanges(active, profile)
			if err != nil {
				return OnboardResult{}, err
			}
		}
		if pending {
			result.Changes = append(result.Changes, OnboardChange{
				Reason: "the repository's installation is a pending intent, which only an approval promotes",
			})
		}
		result.Changes = append(result.Changes, imageChanges...)
		return result, nil
	}
	if req.ApprovalDigest != result.ApprovalDigest {
		return OnboardResult{}, fmt.Errorf(
			"onboard: approval digest %s does not match proposed review %s",
			req.ApprovalDigest, result.ApprovalDigest)
	}
	// Promote first only when no trust profile could mint for the
	// repository. The runtime minter pairs a current profile with whatever
	// trusted binding the janitor covers for its repository ID, so a profile
	// already there would mint through the promoted binding before this
	// approval's profile activates. Such a repository keeps the old order:
	// promote, then activate at once.
	promoteFirst := false
	if pending {
		profiled, err := o.repositoryProfiled(ctx, req)
		if err != nil {
			return OnboardResult{}, err
		}
		promoteFirst = !profiled
	}
	if promoteFirst {
		if err := o.promote(ctx, req, *pendingReview); err != nil {
			return OnboardResult{}, err
		}
		if err := o.awaitPromotedCoverage(ctx, installation); err != nil {
			return OnboardResult{}, err
		}
	}
	var image domain.ProjectImage
	switch {
	case binding != nil:
		if err := o.bindRecipe(ctx, *binding, profile); err != nil {
			return OnboardResult{}, err
		}
	case reusable != nil:
		// The admitted image already serves the approved request, so the
		// pointer stays where it is and only the profile is recorded.
		image = *reusable
		if err := o.Store.WriteInternal(ctx, func(tx *store.InternalTx) error {
			return tx.RecordInactiveTrustProfile(ctx, profile, o.Now().UTC())
		}); err != nil {
			return OnboardResult{}, fmt.Errorf("onboard: record inactive trust profile: %w", err)
		}
	default:
		image, err = o.buildAndAdmit(ctx, req, imageRequest, profile)
		if err != nil {
			return OnboardResult{}, err
		}
	}
	if pending && !promoteFirst {
		// Nothing runs between this promotion and the activation below, so
		// the old profile never pairs with the new binding for longer than
		// the two writes take.
		if err := o.promote(ctx, req, *pendingReview); err != nil {
			return OnboardResult{}, err
		}
	} else if err := o.recheckTrustedInstallation(ctx, req.RegistrationID, installation); err != nil {
		return OnboardResult{}, err
	}
	if err := o.activate(ctx, profile); err != nil {
		return OnboardResult{}, err
	}
	result.Status = "complete"
	if binding == nil {
		result.ProjectImage = &image
	}
	return result, nil
}

// reviewRecipeBinding is the binding req's no-image request proposes, for a
// project CheckNoImageProject accepts.
func (o Onboard) reviewRecipeBinding(ctx context.Context, req OnboardRequest) (RecipeBindingReview, error) {
	project := req.NoImage.ProjectID
	if project == "" {
		return RecipeBindingReview{}, errors.New("onboard: a no-image request needs a project")
	}
	review := RecipeBindingReview{
		ProjectID: project, Repository: req.Repository, RepositoryID: req.RepositoryID,
		CommitSHA: req.NoImage.CommitSHA, RecipeDigest: verify.RecipeDigest(req.NoImage.Recipe),
	}
	if err := review.binding().Validate(); err != nil {
		return RecipeBindingReview{}, fmt.Errorf("onboard: %w", err)
	}
	if err := CheckNoImageProject(
		ctx, o.Store, project, req.Repository, req.RepositoryID, req.BaseRef,
	); err != nil {
		return RecipeBindingReview{}, err
	}
	return review, nil
}

// CheckNoImageProject refuses a project whose stored settings rule a recipe
// binding of repository out: an agent_image (onboarding converts no image
// project), a projects row naming another repository, a repository section
// naming another repository or another base ref than the review's, or a
// warded writer_class, which needs a project image. Run
// checks it before it reviews, and the command before it asks for an
// installation. The store's append refuses these only once the installation
// may have been promoted, and a mismatched repository section not at all.
func CheckNoImageProject(
	ctx context.Context, st *store.Store, project domain.ProjectID,
	repository string, repositoryID int64, baseRef string,
) error {
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		if err := tx.CheckProjectRepositoryBinding(ctx, project, repositoryID); err != nil {
			return err
		}
		record, err := tx.ProjectSettingsRecord(ctx, project)
		if err != nil {
			return err
		}
		return checkNoImageSettings(record, repository, repositoryID, baseRef)
	}); err != nil {
		return fmt.Errorf("onboard: %w", err)
	}
	return nil
}

func checkNoImageSettings(
	record domain.ProjectSettingsRecord, repository string, repositoryID int64, baseRef string,
) error {
	for _, revision := range record.Sections {
		if revision.Section != domain.ProjectSectionAgentImage &&
			revision.Section != domain.ProjectSectionRepository &&
			revision.Section != domain.ProjectSectionWriterClass {
			continue
		}
		settings, _, err := domain.DecodeProjectSection(revision.Section, revision.Value)
		if err != nil {
			return fmt.Errorf("project %q settings revision %d: %w", record.ProjectID, revision.Revision, err)
		}
		if settings.AgentImage != nil {
			return fmt.Errorf("project %q has a project image, %s; onboarding does not convert it: %w",
				record.ProjectID, *settings.AgentImage, domain.ErrProjectRecipeSourceAmbiguous)
		}
		if revision.Section == domain.ProjectSectionRepository &&
			(settings.Repository.Repo != repository || settings.Repository.RepositoryID != repositoryID ||
				settings.Repository.BaseRef != baseRef) {
			return fmt.Errorf("project %q settings name repository %s (%d) base ref %s, not %s (%d) base ref %s: %w",
				record.ProjectID, settings.Repository.Repo, settings.Repository.RepositoryID, settings.Repository.BaseRef,
				repository, repositoryID, baseRef, store.ErrProjectRepositoryMismatch)
		}
		if settings.WriterClass != nil && *settings.WriterClass == domain.BackendFreshVMReadOnlyVolumeHandoff {
			return fmt.Errorf("project %q writer_class %q: %w",
				record.ProjectID, *settings.WriterClass, domain.ErrWardedWithoutProjectImage)
		}
	}
	return nil
}

// recipeBindingChanges is why a review of binding asks for an approval: the
// recipe digest it changes, or that no approval of a binding is carried.
func (o Onboard) recipeBindingChanges(ctx context.Context, binding RecipeBindingReview) ([]OnboardChange, error) {
	var current *domain.RecipeBinding
	if err := o.Store.Read(ctx, func(tx *store.ReadTx) error {
		record, err := tx.ProjectSettingsRecord(ctx, binding.ProjectID)
		if err != nil {
			return err
		}
		current, err = record.RecipeBinding()
		return err
	}); err != nil {
		return nil, fmt.Errorf("onboard: %w", err)
	}
	if current == nil || current.RecipeDigest == binding.RecipeDigest {
		return []OnboardChange{{Reason: "a review of a project with no project image always needs an approval"}}, nil
	}
	change, err := fieldChange("recipe_binding.recipe_digest", current.RecipeDigest, binding.RecipeDigest)
	return []OnboardChange{change}, err
}

// bindRecipe records profile inactive and the recipe binding in one write,
// so a failure leaves neither. A project already bound to exactly this
// recipe and commit keeps its revision, so a rerun after a failed activation
// appends nothing.
func (o Onboard) bindRecipe(
	ctx context.Context, review RecipeBindingReview, profile domain.AutomationTrustProfile,
) error {
	if err := o.Store.Write(ctx, func(tx *store.WriteTx) error {
		if err := tx.RecordInactiveTrustProfile(ctx, profile, o.Now().UTC()); err != nil {
			return err
		}
		record, err := tx.ProjectSettingsRecord(ctx, review.ProjectID)
		if err != nil {
			return err
		}
		current, err := record.RecipeBinding()
		if err != nil {
			return err
		}
		if current != nil && *current == review.binding() {
			return nil
		}
		return o.Bindings(ctx, tx, review.ProjectID, review.binding())
	}); err != nil {
		return fmt.Errorf("onboard: record inactive trust profile and recipe binding: %w", err)
	}
	return nil
}

// proposedProfile is the trust profile req's policy and audit propose. The
// review shows it, and the approval digest binds its digest.
func proposedProfile(
	req OnboardRequest, audit domain.WorkflowAudit,
) (domain.AutomationTrustProfile, error) {
	profile, err := domain.NewAutomationTrustProfile(domain.AutomationTrustProfileInput{
		Repo:                       req.Repository,
		RepositoryID:               req.RepositoryID,
		PRExecution:                req.Policy.PRExecution,
		CandidateAutomationChanges: req.Policy.CandidateAutomationChanges,
		PRGitHubTokenPermissions:   audit.EffectiveTokenPerms,
		AllowOIDC:                  audit.OIDCAvailable,
		AllowEnvironmentSecrets:    audit.EnvironmentSecrets,
		AllowSecretBearingPRJobs:   audit.SecretBearingPRJobs,
		AllowSelfHostedCI:          audit.SelfHostedRunners,
		AllowPullRequestTarget:     audit.PullRequestTarget,
		AllowReusableWorkflows:     audit.ReusableWorkflows,
		AllowPackagePublishing:     audit.PackagePublishing,
		AllowArtifactConsumers:     audit.ArtifactConsumers,
		// The issue_comment and issues sets mirror the audit like every other
		// observed privilege. Approving this profile's digest is the owner's
		// acceptance of comments and autonomous follow-up filings over exactly
		// these workflows, none included; declining it accepts neither.
		AllowIssueCommentWorkflows: true,
		IssueCommentWorkflows:      audit.IssueCommentWorkflows,
		AllowIssueWorkflows:        true,
		IssueWorkflows:             audit.IssueWorkflows,
		CommitPlan:                 req.Policy.CommitPlan,
		MessageRuleset:             req.Policy.MessageRuleset,
		WorkflowAuditDigest:        audit.WorkflowAuditDigest,
		Review: domain.ReviewSettings{
			Mode: req.Policy.ReviewMode, ConfigDigest: req.Policy.ReviewConfig,
		},
		ProtectedPaths:    req.Policy.ProtectedPaths,
		ExternalReviewers: req.Policy.ExternalReviewers,
	})
	if err != nil {
		return domain.AutomationTrustProfile{}, fmt.Errorf("onboard: construct trust profile: %w", err)
	}
	return profile, nil
}

// movedTipRequest decides whether req's approval, of a review at reviewed's
// commit, applies at the live tip audit covers, and returns the request the
// image then serves: reviewed at the tip, with the tip's recipe bytes.
func (o Onboard) movedTipRequest(
	ctx context.Context,
	req OnboardRequest,
	audit domain.WorkflowAudit,
	reviewed projectimage.Request,
	profile domain.AutomationTrustProfile,
	approvalDigest domain.Digest,
) (projectimage.Request, error) {
	recipe, err := o.movedTipRecipe(ctx, req, audit, reviewed.CommitSHA, "image.recipe_digest",
		verify.RecipeDigest(reviewed.Recipe), profile, approvalDigest)
	if err != nil {
		return projectimage.Request{}, err
	}
	live := cloneProjectImageRequest(reviewed)
	live.CommitSHA = audit.AuditedCommitSHA
	live.Recipe = recipe
	return live, nil
}

// movedTipRecipe decides whether req's approval, of a review at
// reviewedCommit, applies at the live tip audit covers, and returns the
// tip's recipe bytes.
//
// It accepts only when approvalDigest, which Run recomputed from the tip's
// audit with the reviewed commit and recipe, equals the owner's digest, and
// the tip's recipe digest equals the reviewed one. The first covers the
// profile, the installation, and every reviewed image or binding field but
// the commit and the recipe; the second covers the recipe, which the digest
// took from the reviewed commit. Otherwise it returns MovedTipError naming
// the differences, the recipe's under recipeField. The audit recorded at the
// reviewed commit only names them; acceptance never reads it.
func (o Onboard) movedTipRecipe(
	ctx context.Context,
	req OnboardRequest,
	audit domain.WorkflowAudit,
	reviewedCommit, recipeField string,
	reviewedRecipe domain.Digest,
	profile domain.AutomationTrustProfile,
	approvalDigest domain.Digest,
) ([]byte, error) {
	tip := audit.AuditedCommitSHA
	refuse := func(changes []OnboardChange) error {
		return &MovedTipError{Tip: tip, Commit: reviewedCommit, Changes: changes}
	}
	recipe, err := o.Recipe(ctx, tip)
	if err != nil {
		return nil, refuse([]OnboardChange{{
			Reason: fmt.Sprintf("cannot read the verification recipe at the tip %s: %v", tip, err),
		}})
	}
	var changes []OnboardChange
	if tipRecipe := verify.RecipeDigest(recipe); tipRecipe != reviewedRecipe {
		change, err := fieldChange(recipeField, reviewedRecipe, tipRecipe)
		if err != nil {
			return nil, err
		}
		changes = append(changes, change)
	}
	if approvalDigest != req.ApprovalDigest {
		named, err := o.reviewedProfileChanges(ctx, req, reviewedCommit, profile)
		if err != nil {
			return nil, err
		}
		if len(named) == 0 {
			named = []OnboardChange{{Reason: fmt.Sprintf(
				"approval digest %s does not match the review recomputed at the tip, %s; "+
					"the installation or an onboarding flag differs from the review",
				req.ApprovalDigest, approvalDigest)}}
		}
		changes = append(changes, named...)
	}
	if len(changes) != 0 {
		return nil, refuse(changes)
	}
	return recipe, nil
}

// reviewedProfileChanges names the profile fields that differ between the
// profile proposed at the reviewed commit, rebuilt from the latest audit
// recorded there, and the one proposed at the tip. It names none when no
// audit at the reviewed commit is recorded.
func (o Onboard) reviewedProfileChanges(
	ctx context.Context,
	req OnboardRequest,
	reviewedCommit string,
	profile domain.AutomationTrustProfile,
) ([]OnboardChange, error) {
	var audits []store.WorkflowAuditRecord
	if err := o.Store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		audits, err = tx.ListWorkflowAudits(ctx, req.Repository)
		return err
	}); err != nil {
		return nil, fmt.Errorf("onboard: read the reviewed commit's workflow audit: %w", err)
	}
	for _, rec := range slices.Backward(audits) {
		if rec.Audit.AuditedCommitSHA != reviewedCommit {
			continue
		}
		reviewedProfile, err := proposedProfile(req, rec.Audit)
		if err != nil {
			return nil, err
		}
		return profileChanges(reviewedProfile, profile)
	}
	return nil, nil
}

// promote converts the approved pending intent to a trusted binding. An
// intent that expired since the review returns ExpiredIntentError;
// PromoteInstallation refuses an expired intent on its own as well.
func (o Onboard) promote(
	ctx context.Context,
	req OnboardRequest,
	approved publish.PendingInstallationEnvelope,
) error {
	if o.Documents == nil {
		return errors.New("onboard: nil installation authority writer")
	}
	if !approved.ExpiresAt.After(o.Now().UTC()) {
		return NewExpiredIntentError(approved)
	}
	if _, ready := o.Gate.PendingReady(approved); !ready {
		return errors.New("onboard: pending installation changed before approved promotion")
	}
	if err := PromoteInstallation(ctx, o.Documents, approved, req.RepositoryID, o.Now); err != nil {
		return fmt.Errorf("onboard: promote approved installation: %w", err)
	}
	return nil
}

// awaitPromotedCoverage waits, bounded by promotedCoverageWait, for the
// janitor to cover the binding promote just trusted, so the build's clone
// token and the recheck before activation find it covered. Each check may
// itself wait for one janitor pass already running.
func (o Onboard) awaitPromotedCoverage(ctx context.Context, installation InstallationReview) error {
	covered := func() bool {
		return o.Gate.AllowsRepository(
			installation.RegistrationID, installation.InstallationID, installation.RepositoryID)
	}
	if covered() {
		return nil
	}
	deadline := time.NewTimer(promotedCoverageWait)
	defer deadline.Stop()
	poll := time.NewTicker(promotedCoveragePoll)
	defer poll.Stop()
	for {
		select {
		case <-ctx.Done():
			return fmt.Errorf("onboard: wait for the promoted installation's coverage: %w", ctx.Err())
		case <-deadline.C:
			return fmt.Errorf(
				"onboard: promoted installation %d, but the janitor did not cover repository %d "+
					"within %s; the installation stays trusted with no active profile, and "+
					"rerunning the review shows it as trusted with a new approval digest",
				installation.InstallationID, installation.RepositoryID, promotedCoverageWait)
		case <-poll.C:
			if covered() {
				return nil
			}
		}
	}
}

// repositoryProfiled reports whether any current trust profile could mint
// for req's repository: one recorded under its ID or, case-insensitively,
// its name. A profile that no longer reconstructs names no ID, so it counts
// too; the cost of a false match is only the old promotion order.
func (o Onboard) repositoryProfiled(ctx context.Context, req OnboardRequest) (bool, error) {
	var inspections []store.CurrentTrustProfileInspection
	if err := o.Store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		inspections, err = tx.InspectLatestTrustProfiles(ctx)
		return err
	}); err != nil {
		return false, fmt.Errorf("onboard: read current trust profiles: %w", err)
	}
	return slices.ContainsFunc(inspections, func(current store.CurrentTrustProfileInspection) bool {
		return current.ReconstructionError != nil ||
			current.Profile.RepositoryID == req.RepositoryID ||
			strings.EqualFold(current.Repo, req.Repository)
	}), nil
}

// buildAndAdmit builds the approved image, proves the result is bound to the
// approved request, and records the profile inactive beside the admitted-image
// pointer advanced to that image.
func (o Onboard) buildAndAdmit(
	ctx context.Context,
	req OnboardRequest,
	approvedImageRequest projectimage.Request,
	profile domain.AutomationTrustProfile,
) (domain.ProjectImage, error) {
	image, err := o.Builder.Build(ctx, cloneProjectImageRequest(approvedImageRequest))
	if err != nil {
		return domain.ProjectImage{}, fmt.Errorf("onboard: build project image: %w", err)
	}
	if err := image.Validate(); err != nil {
		return domain.ProjectImage{}, fmt.Errorf("onboard: validate project image result: %w", err)
	}
	if err := projectimage.ValidatePublishedRef(approvedImageRequest, image.ImageRef); err != nil {
		return domain.ProjectImage{}, fmt.Errorf(
			"onboard: project image result is not bound to the approved destination: %w", err,
		)
	}
	if image.Repository != req.Repository ||
		image.RepositoryID != req.RepositoryID ||
		image.CommitSHA != approvedImageRequest.CommitSHA ||
		image.RecipeDigest != verify.RecipeDigest(approvedImageRequest.Recipe) ||
		!slices.Equal(image.PreparationCommand, []string{projectimage.PreparationPath}) ||
		image.BaseImageRef != approvedImageRequest.BaseImageRef {
		return domain.ProjectImage{}, errors.New(
			"onboard: project image result is not bound to the approved request")
	}
	// A new build always records its environment, under this binary's own
	// preparation implementation. A result without one could never be reused
	// past its build commit, and one naming another implementation would be
	// reused on evidence this binary did not produce.
	if image.Environment == nil ||
		image.Environment.PreparationDigest != projectimage.PreparationDigest() {
		return domain.ProjectImage{}, errors.New(
			"onboard: project image result does not record this builder's environment")
	}
	var recorded domain.ProjectImage
	if err := o.Store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		recorded, err = tx.GetProjectImage(ctx, image.ID)
		return err
	}); err != nil {
		return domain.ProjectImage{}, fmt.Errorf("onboard: read recorded project image: %w", err)
	}
	if !sameProjectImage(recorded, image) {
		return domain.ProjectImage{}, errors.New(
			"onboard: recorded project image differs from the builder result")
	}
	// The image just built seeds the admitted-image pointer in the same
	// transaction as the trust profile (plan §5.7, Project-image upkeep).
	// Onboarding builds from the Claude agent base only, so it seeds that
	// harness's pointer; a re-onboard advances it to the newer image.
	pointer := domain.AdmittedImagePointer{
		RepositoryID: image.RepositoryID, Repository: image.Repository,
		Harness: domain.HarnessClientClaudeCode, ImageID: image.ID,
		ImageRef: image.ImageRef, AdvancedAt: o.Now().UTC(),
	}
	if err := o.Store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		if err := tx.RecordInactiveTrustProfile(ctx, profile, o.Now().UTC()); err != nil {
			return err
		}
		return tx.AdvanceAdmittedImagePointer(ctx, pointer)
	}); err != nil {
		return domain.ProjectImage{}, fmt.Errorf("onboard: record inactive trust profile: %w", err)
	}
	return image, nil
}

// recheckTrustedInstallation re-resolves the repository's trusted installation
// and the janitor's reconciled grant just before activation: an image build
// can run for most of an hour, and a carried review activates without one.
func (o Onboard) recheckTrustedInstallation(
	ctx context.Context, registrationID int64, installation InstallationReview,
) error {
	if o.Gate == nil {
		return errors.New(
			"onboard: trusted installation has no canonical grant reconciliation")
	}
	current, err := o.Authority.InstallationAuthority(ctx, registrationID)
	if err != nil {
		return fmt.Errorf(
			"onboard: re-resolve installation authority before activation: %w", err)
	}
	var matches []publish.TrustedInstallation
	for _, binding := range current.TrustedInstallations {
		if slices.Contains(binding.RepositoryIDs, installation.RepositoryID) {
			matches = append(matches, binding)
		}
	}
	if len(matches) != 1 {
		return errors.New(
			"onboard: trusted installation changed before profile activation")
	}
	binding := matches[0]
	if binding.RegistrationID != installation.RegistrationID ||
		binding.InstallationID != installation.InstallationID ||
		// GitHub logins are case-insensitive, and promotion keeps a trusted
		// binding's stored spelling; the account ID is the identity.
		!strings.EqualFold(binding.Account, installation.Account) ||
		binding.AccountID != installation.AccountID ||
		!o.Gate.AllowsRepository(
			installation.RegistrationID,
			installation.InstallationID,
			installation.RepositoryID,
		) {
		return errors.New(
			"onboard: trusted installation changed before profile activation")
	}
	return nil
}

func (o Onboard) activate(ctx context.Context, profile domain.AutomationTrustProfile) error {
	if err := o.Store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.ActivateTrustProfile(
			ctx, profile.Repo, profile.ProfileDigest, o.Now().UTC())
	}); err != nil {
		return fmt.Errorf("onboard: activate trust profile: %w", err)
	}
	return nil
}

// activeProfile reads the repository's active trust profile. A repository
// with none returns found false. One whose stored profile no longer
// reconstructs under this build returns found true with a change naming
// that, so the owner reviews it again instead of being locked out of the
// re-approval that repairs it.
func (o Onboard) activeProfile(
	ctx context.Context, repository string,
) (domain.AutomationTrustProfile, bool, *OnboardChange, error) {
	var active domain.AutomationTrustProfile
	err := o.Store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		active, err = tx.LatestTrustProfile(ctx, repository)
		return err
	})
	switch {
	case err == nil:
		return active, true, nil, nil
	case errors.Is(err, store.ErrNotFound):
		return domain.AutomationTrustProfile{}, false, nil, nil
	case errors.Is(err, store.ErrTrustProfileUnreadable):
		return domain.AutomationTrustProfile{}, true, &OnboardChange{
			Reason: fmt.Sprintf("the active trust profile is unreadable: %v", err),
		}, nil
	}
	return domain.AutomationTrustProfile{}, false, nil,
		fmt.Errorf("onboard: read active trust profile: %w", err)
}

// servingImage returns the Claude harness's admitted image when it serves
// request's commit, so onboarding needs no build: the image bakes the
// requested recipe on the requested base, sits at the requested destination,
// bakes the requested toolchain directories, and is admissible at the commit
// (domain.ProjectImage.AdmissibleAt, over the commit's inputs). Otherwise it
// returns the changes that say why not. Only a store failure is an error; an
// unreadable commit is a reason, and the caller builds as it would without
// an admitted image.
func (o Onboard) servingImage(
	ctx context.Context, request projectimage.Request,
) (*domain.ProjectImage, []OnboardChange, error) {
	var (
		image domain.ProjectImage
		found bool
	)
	if err := o.Store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		_, image, found, err = tx.GetAdmittedImagePointer(
			ctx, request.RepositoryID, domain.HarnessClientClaudeCode)
		return err
	}); err != nil {
		return nil, nil, fmt.Errorf("onboard: read admitted project image: %w", err)
	}
	if !found {
		return nil, []OnboardChange{{
			Reason: "the repository has no admitted project image; approval builds one",
		}}, nil
	}
	var changes []OnboardChange
	if recipe := verify.RecipeDigest(request.Recipe); image.RecipeDigest != recipe {
		change, err := fieldChange("image.recipe_digest", image.RecipeDigest, recipe)
		if err != nil {
			return nil, nil, err
		}
		changes = append(changes, change)
	}
	if image.BaseImageRef != request.BaseImageRef {
		change, err := fieldChange("image.base_image_ref", image.BaseImageRef, request.BaseImageRef)
		if err != nil {
			return nil, nil, err
		}
		changes = append(changes, change)
	}
	if len(changes) != 0 {
		return nil, changes, nil
	}
	notServed := func(format string, args ...any) (*domain.ProjectImage, []OnboardChange, error) {
		return nil, []OnboardChange{{Reason: fmt.Sprintf(format, args...)}}, nil
	}
	if image.Repository != request.Repository {
		return notServed("the admitted image %s was built for repository %s, not %s",
			image.ImageRef, image.Repository, request.Repository)
	}
	if !slices.Equal(image.PreparationCommand, []string{projectimage.PreparationPath}) {
		return notServed("the admitted image %s runs preparation command %q, not %q",
			image.ImageRef, image.PreparationCommand, projectimage.PreparationPath)
	}
	layout := image.InputLayout()
	if layout.GoModuleDir != request.GoModuleDir || layout.SwiftPackageDir != request.SwiftPackageDir {
		return notServed("the admitted image %s bakes Go module directory %q and Swift package directory %q; "+
			"the request declares %q and %q",
			image.ImageRef, layout.GoModuleDir, layout.SwiftPackageDir,
			request.GoModuleDir, request.SwiftPackageDir)
	}
	// AdmissibleAt accepts any image at its own build commit, so a same-commit
	// review would otherwise reuse an image built by another binary's
	// toolchain and preparation sources, which a build here never does.
	if image.Environment == nil || image.Environment.PreparationDigest != projectimage.PreparationDigest() {
		return notServed("the admitted image %s was not built with this binary's toolchain and "+
			"preparation sources", image.ImageRef)
	}
	if err := projectimage.ValidatePublishedRef(request, image.ImageRef); err != nil {
		return notServed("the admitted image is not at the requested destination: %v", err)
	}
	inputs, err := o.BaseInputs(ctx, request.CommitSHA, layout)
	if err != nil {
		return notServed("cannot read commit %s's image inputs to reuse the admitted image %s: %v",
			request.CommitSHA, image.ImageRef, err)
	}
	if err := image.AdmissibleAt(inputs, projectimage.PreparationDigest()); err != nil {
		return notServed("%v", err)
	}
	return &image, nil, nil
}

// profileChanges lists each top-level field of the proposed profile whose
// JSON value differs from the active one, in field order. The profile digest
// is left out: it differs whenever any listed field does.
func profileChanges(active, proposed domain.AutomationTrustProfile) ([]OnboardChange, error) {
	approvedFields, err := profileFields(active)
	if err != nil {
		return nil, err
	}
	proposedFields, err := profileFields(proposed)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(approvedFields)+len(proposedFields))
	for name := range approvedFields {
		names = append(names, name)
	}
	for name := range proposedFields {
		if _, ok := approvedFields[name]; !ok {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	var changes []OnboardChange
	for _, name := range names {
		if name == "profile_digest" ||
			string(approvedFields[name]) == string(proposedFields[name]) {
			continue
		}
		changes = append(changes, OnboardChange{
			Field: name, Approved: approvedFields[name], Proposed: proposedFields[name],
		})
	}
	return changes, nil
}

func profileFields(profile domain.AutomationTrustProfile) (map[string]json.RawMessage, error) {
	body, err := json.Marshal(profile)
	if err != nil {
		return nil, fmt.Errorf("onboard: encode trust profile: %w", err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		return nil, fmt.Errorf("onboard: decode trust profile fields: %w", err)
	}
	return fields, nil
}

func fieldChange(field string, approved, proposed any) (OnboardChange, error) {
	approvedJSON, err := json.Marshal(approved)
	if err != nil {
		return OnboardChange{}, fmt.Errorf("onboard: encode approved %s: %w", field, err)
	}
	proposedJSON, err := json.Marshal(proposed)
	if err != nil {
		return OnboardChange{}, fmt.Errorf("onboard: encode proposed %s: %w", field, err)
	}
	return OnboardChange{Field: field, Approved: approvedJSON, Proposed: proposedJSON}, nil
}

func onboardApprovalDigest(
	profileDigest domain.Digest,
	installation InstallationReview,
	imageRequest ProjectImageReview,
) (domain.Digest, error) {
	body, err := json.Marshal(struct {
		Version       string             `json:"version"`
		ProfileDigest domain.Digest      `json:"profile_digest"`
		Installation  InstallationReview `json:"installation"`
		ImageRequest  ProjectImageReview `json:"image_request"`
	}{
		Version:       "freeside.onboard-approval/v2",
		ProfileDigest: profileDigest,
		Installation:  installation,
		ImageRequest:  imageRequest,
	})
	if err != nil {
		return "", fmt.Errorf("onboard: encode approval review: %w", err)
	}
	return domain.Digest(contentaddr.Sum(body)), nil
}

// noImageApprovalDigest is the approval digest of a no-image review. Its
// version and shape differ from onboardApprovalDigest's, so an approval of
// one kind never applies to the other.
func noImageApprovalDigest(
	profileDigest domain.Digest,
	installation InstallationReview,
	binding RecipeBindingReview,
) (domain.Digest, error) {
	body, err := json.Marshal(struct {
		Version       string              `json:"version"`
		ProfileDigest domain.Digest       `json:"profile_digest"`
		Installation  InstallationReview  `json:"installation"`
		RecipeBinding RecipeBindingReview `json:"recipe_binding"`
	}{
		Version:       "freeside.onboard-approval-no-image/v1",
		ProfileDigest: profileDigest,
		Installation:  installation,
		RecipeBinding: binding,
	})
	if err != nil {
		return "", fmt.Errorf("onboard: encode no-image approval review: %w", err)
	}
	return domain.Digest(contentaddr.Sum(body)), nil
}

func projectImageReview(request projectimage.Request) ProjectImageReview {
	return ProjectImageReview{
		Repository: request.Repository, RepositoryID: request.RepositoryID,
		CommitSHA: request.CommitSHA, RecipeDigest: verify.RecipeDigest(request.Recipe),
		BaseImageRef: request.BaseImageRef, BaseBuildRef: request.BaseBuildRef,
		Registry: request.Registry, LocalRegistryPort: request.LocalRegistryPort,
		ImageName: request.ImageName, RefTag: request.RefTag,
		DNS: slices.Clone(request.DNS), BuildProxy: request.BuildProxy,
		GoModuleDir: request.GoModuleDir, SwiftPackageDir: request.SwiftPackageDir,
	}
}

func cloneProjectImageRequest(request projectimage.Request) projectimage.Request {
	request.Recipe = slices.Clone(request.Recipe)
	request.DNS = slices.Clone(request.DNS)
	return request
}

func pendingRepositoryDelta(
	envelope *publish.PendingInstallationEnvelope,
) []int64 {
	if envelope == nil {
		return nil
	}
	var added []int64
	for _, repositoryID := range envelope.ExpectedRepositoryIDs {
		if !slices.Contains(envelope.CurrentRepositoryIDs, repositoryID) {
			added = append(added, repositoryID)
		}
	}
	return added
}

func sameProjectImage(a, b domain.ProjectImage) bool {
	return a.ID == b.ID &&
		a.Repository == b.Repository &&
		a.RepositoryID == b.RepositoryID &&
		a.CommitSHA == b.CommitSHA &&
		a.RecipeDigest == b.RecipeDigest &&
		slices.Equal(a.PreparationCommand, b.PreparationCommand) &&
		a.BaseImageRef == b.BaseImageRef &&
		a.ImageRef == b.ImageRef &&
		sameProjectImageEnvironment(a.Environment, b.Environment)
}

func sameProjectImageEnvironment(a, b *domain.ProjectImageEnvironment) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func cloneResolvedPending(
	envelope *publish.PendingInstallationEnvelope,
	installationID int64,
) *publish.PendingInstallationEnvelope {
	resolved := *envelope
	resolved.InstallationID = installationID
	resolved.CurrentRepositoryIDs = slices.Clone(envelope.CurrentRepositoryIDs)
	resolved.ExpectedRepositoryIDs = slices.Clone(envelope.ExpectedRepositoryIDs)
	return &resolved
}
