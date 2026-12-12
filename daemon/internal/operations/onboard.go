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

type ProjectImageBuilder interface {
	Build(context.Context, projectimage.Request) (domain.ProjectImage, error)
}

type InstallationGate interface {
	AllowsRepository(registrationID, installationID, repositoryID int64) bool
	PendingReady(publish.PendingInstallationEnvelope) (int64, bool)
}

type OnboardPolicy struct {
	PRExecution                domain.PRExecutionMode
	CommitPlan                 domain.CommitPlanMode
	MessageRuleset             domain.MessageRuleset
	ReviewMode                 domain.ReviewMode
	ReviewConfig               domain.Digest
	ProtectedPaths             domain.ProtectedPathConfig
	ExternalReviewers          []domain.ExternalReviewer
	CandidateAutomationChanges domain.AutomationChangePolicy
}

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

type NoImageRequest struct {
	ProjectID    domain.ProjectID
	AllowedPaths []string
}

type ProjectReview struct {
	ProjectID    domain.ProjectID `json:"project_id"`
	Repository   string           `json:"repository"`
	RepositoryID int64            `json:"repository_id"`
	BaseRef      string           `json:"base_ref"`
	AllowedPaths []string         `json:"allowed_paths"`
}

type NoImageProjectDefaults struct {
	Repository   string
	RepositoryID int64
	BaseRef      string
	AllowedPaths []string
}

type InstallationReview struct {
	RegistrationID int64                      `json:"registration_id"`
	InstallationID int64                      `json:"installation_id"`
	Account        string                     `json:"account"`
	AccountID      int64                      `json:"account_id"`
	RepositoryID   int64                      `json:"repository_id"`
	Pending        *PendingInstallationReview `json:"pending,omitempty"`
}

type PendingInstallationReview struct {
	ActiveEpoch            int64     `json:"active_epoch"`
	DurableIntentRevision  int64     `json:"durable_intent_revision"`
	AuthoredInstallationID int64     `json:"authored_installation_id"`
	CurrentRepositoryIDs   []int64   `json:"current_repository_ids"`
	ExpectedRepositoryIDs  []int64   `json:"expected_repository_ids"`
	RequiredRepositoryMode string    `json:"required_repository_mode"`
	ExpiresAt              time.Time `json:"expires_at"`
}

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
	GoModuleDir       string          `json:"go_module_dir,omitempty"`
	SwiftPackageDir   string          `json:"swift_package_dir,omitempty"`
}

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

type OnboardResult struct {
	Status            string                        `json:"status"`
	ApprovalDigest    domain.Digest                 `json:"approval_digest"`
	ReviewedCommitSHA string                        `json:"reviewed_commit_sha,omitempty"`
	Carried           bool                          `json:"carried,omitempty"`
	Changes           []OnboardChange               `json:"changes,omitempty"`
	Profile           domain.AutomationTrustProfile `json:"profile"`
	Review            store.WorkflowAuditReview     `json:"review"`
	Installation      InstallationReview            `json:"installation"`
	Project           *ProjectReview                `json:"project,omitempty"`
	ImageRequest      ProjectImageReview            `json:"image_request,omitzero"`
	ProjectImage      *domain.ProjectImage          `json:"project_image,omitempty"`
	RecipeBinding     *RecipeBindingReview          `json:"recipe_binding,omitempty"`
	OperatingMode     domain.OperatingMode          `json:"operating_mode"`
	IsolationClass    string                        `json:"isolation_class"`
}

type OnboardChange struct {
	Field    string          `json:"field,omitempty"`
	Approved json.RawMessage `json:"approved,omitempty"`
	Proposed json.RawMessage `json:"proposed,omitempty"`
	Reason   string          `json:"reason,omitempty"`
}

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

type AuthorityChangedError struct {
	ApprovalDigest domain.Digest
	ProposedDigest domain.Digest
	Changes        []OnboardChange
}

func (e *AuthorityChangedError) Error() string {
	return fmt.Sprintf(
		"onboard: approval digest %s does not match proposed review %s",
		e.ApprovalDigest, e.ProposedDigest)
}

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

func NewExpiredIntentError(envelope publish.PendingInstallationEnvelope) *ExpiredIntentError {
	return &ExpiredIntentError{
		RegistrationID:        envelope.RegistrationID,
		DurableIntentRevision: envelope.DurableIntentRevision,
		ExpectedAccount:       envelope.ExpectedAccount,
		ExpectedRepositoryIDs: slices.Clone(envelope.ExpectedRepositoryIDs),
		ExpiresAt:             envelope.ExpiresAt,
	}
}

const (
	promotedCoverageWait = time.Minute
	promotedCoveragePoll = 250 * time.Millisecond
)

type BaseInputsReader func(
	ctx context.Context, commitSHA string, layout domain.ProjectImageInputLayout,
) (domain.ProjectImageBaseInputs, error)

type RecipeReader func(ctx context.Context, commitSHA string) ([]byte, error)

type ProjectSettingsWriter func(
	ctx context.Context, tx *store.WriteTx, project domain.ProjectID,
	section domain.ProjectSettingsSection, value json.RawMessage,
) error

type Onboard struct {
	Store      *store.Store
	Builder    ProjectImageBuilder
	Bindings   ProjectSettingsWriter
	Auditor    publish.WorkflowAuditor
	Authority  publish.InstallationAuthoritySource
	Documents  AuthorityDocumentStore
	Gate       InstallationGate
	BaseInputs BaseInputsReader
	Recipe     RecipeReader
	Now        func() time.Time
}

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
	var project *ProjectReview
	var reviewCommit string
	if req.NoImage != nil {
		if !reflect.ValueOf(req.Image).IsZero() {
			return OnboardResult{}, errors.New("onboard: a no-image request names a project image")
		}
		review, err := o.reviewNoImageProject(ctx, req)
		if err != nil {
			return OnboardResult{}, err
		}
		project = &review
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
	if project != nil {
		reviewCommit = audit.AuditedCommitSHA
	}
	movedTip := audit.AuditedCommitSHA != reviewCommit
	if movedTip && req.ApprovalDigest == "" {
		return OnboardResult{}, &MovedTipError{Tip: audit.AuditedCommitSHA, Commit: reviewCommit}
	}
	profile, err := proposedProfile(req, audit)
	if err != nil {
		return OnboardResult{}, err
	}
	var approvalDigest domain.Digest
	if project != nil {
		approvalDigest, err = noImageApprovalDigest(profile.ProfileDigest, installation, *project)
	} else {
		approvalDigest, err = onboardApprovalDigest(
			profile.ProfileDigest, installation, projectImageReview(approvedImageRequest))
	}
	if err != nil {
		return OnboardResult{}, err
	}
	imageRequest := approvedImageRequest
	var reviewedCommit string
	if movedTip {
		imageRequest, err = o.movedTipRequest(
			ctx, req, audit, approvedImageRequest, profile, approvalDigest)
		if err != nil {
			return OnboardResult{}, err
		}
		reviewedCommit = reviewCommit
	}
	if project != nil && req.ApprovalDigest != "" && req.ApprovalDigest != approvalDigest {
		return OnboardResult{}, o.authorityChangedError(ctx, req, installation, *project, profile, approvalDigest)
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
		Project:           project,
		OperatingMode:     domain.ModeAttendedDev,
		IsolationClass:    "process_local",
	}
	var reusable *domain.ProjectImage
	var imageChanges []OnboardChange
	if project != nil {
		imageChanges, err = o.noImageSettingsChanges(ctx, *project)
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
			if project != nil && len(imageChanges) > 0 && imageChanges[0].Field != "" {
				result.Changes = imageChanges
			}
			return result, nil
		}
		carryable := reusable != nil
		if project != nil {
			carryable = len(imageChanges) == 0
		}
		if !pending && activeChange == nil &&
			active.ProfileDigest == profile.ProfileDigest && carryable {
			if err := o.recheckTrustedInstallation(ctx, req.RegistrationID, installation); err != nil {
				return OnboardResult{}, err
			}
			if err := o.activate(ctx, profile); err != nil {
				return OnboardResult{}, err
			}
			result.Status = "complete"
			result.Carried = true
			if project == nil {
				result.ProjectImage = reusable
			}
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
	var recipePlan noImageRecipePlan
	if project != nil {
		recipePlan, err = o.prepareNoImageRecipe(ctx, *project, audit.AuditedCommitSHA)
		if err != nil {
			return OnboardResult{}, err
		}
	}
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
	var wroteBinding *RecipeBindingReview
	switch {
	case project != nil:
		wroteBinding, err = o.writeNoImageSettings(ctx, *project, profile, recipePlan)
		if err != nil {
			return OnboardResult{}, err
		}
	case reusable != nil:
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
		if err := o.promote(ctx, req, *pendingReview); err != nil {
			return OnboardResult{}, err
		}
	} else if err := o.recheckTrustedInstallation(ctx, req.RegistrationID, installation); err != nil {
		return OnboardResult{}, err
	}
	if err := o.activate(ctx, profile); err != nil {
		return OnboardResult{}, err
	}
	if project != nil {
		if err := o.enableNoImageProject(ctx, *project, profile.ProfileDigest); err != nil {
			return OnboardResult{}, err
		}
		result.RecipeBinding = wroteBinding
	} else {
		result.ProjectImage = &image
	}
	result.Status = "complete"
	return result, nil
}

func normalizeAllowedPaths(paths []string) []string {
	out := slices.Clone(paths)
	slices.Sort(out)
	return slices.Compact(out)
}

func projectSectionValue(
	record domain.ProjectSettingsRecord, section domain.ProjectSettingsSection,
) (domain.ProjectSettings, bool, error) {
	for _, revision := range record.Sections {
		if revision.Section != section {
			continue
		}
		settings, _, err := domain.DecodeProjectSection(revision.Section, revision.Value)
		if err != nil {
			return domain.ProjectSettings{}, false, fmt.Errorf(
				"project %q settings revision %d: %w", record.ProjectID, revision.Revision, err)
		}
		return settings, true, nil
	}
	return domain.ProjectSettings{}, false, nil
}

func NoImageDefaults(
	ctx context.Context, st *store.Store, project domain.ProjectID,
) (NoImageProjectDefaults, error) {
	if project == "" {
		return NoImageProjectDefaults{}, nil
	}
	var out NoImageProjectDefaults
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		record, err := tx.ProjectSettingsRecord(ctx, project)
		if err != nil {
			return err
		}
		repo, hasRepo, err := record.Repository()
		if err != nil {
			return err
		}
		if hasRepo {
			out.Repository = repo.Repo
			out.RepositoryID = repo.RepositoryID
			out.BaseRef = repo.BaseRef
		}
		paths, hasPaths, err := projectSectionValue(record, domain.ProjectSectionAllowedPaths)
		if err != nil {
			return err
		}
		if hasPaths {
			out.AllowedPaths = slices.Clone(paths.AllowedPaths)
		}
		return nil
	}); err != nil {
		return NoImageProjectDefaults{}, fmt.Errorf("onboard: read project %q defaults: %w", project, err)
	}
	return out, nil
}

func (o Onboard) reviewNoImageProject(ctx context.Context, req OnboardRequest) (ProjectReview, error) {
	project := req.NoImage.ProjectID
	if project == "" {
		return ProjectReview{}, errors.New("onboard: a no-image request needs a project")
	}
	paths := normalizeAllowedPaths(req.NoImage.AllowedPaths)
	repoSettings := domain.ProjectRepositorySettings{
		Repo: req.Repository, RepositoryID: req.RepositoryID, BaseRef: req.BaseRef,
	}
	if err := (domain.ProjectSettings{Repository: repoSettings}).ValidateSection(domain.ProjectSectionRepository); err != nil {
		return ProjectReview{}, fmt.Errorf("onboard: %w", err)
	}
	if err := (domain.ProjectSettings{AllowedPaths: paths}).ValidateSection(domain.ProjectSectionAllowedPaths); err != nil {
		return ProjectReview{}, fmt.Errorf("onboard: %w", err)
	}
	if err := CheckNoImageProject(
		ctx, o.Store, project, req.Repository, req.RepositoryID, req.BaseRef, paths,
	); err != nil {
		return ProjectReview{}, err
	}
	return ProjectReview{
		ProjectID:    project,
		Repository:   req.Repository,
		RepositoryID: req.RepositoryID,
		BaseRef:      req.BaseRef,
		AllowedPaths: paths,
	}, nil
}

func CheckNoImageProject(
	ctx context.Context, st *store.Store, project domain.ProjectID,
	repository string, repositoryID int64, baseRef string, allowedPaths []string,
) error {
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		if err := tx.CheckProjectRepositoryBinding(ctx, project, repositoryID); err != nil {
			return err
		}
		record, err := tx.ProjectSettingsRecord(ctx, project)
		if err != nil {
			return err
		}
		return checkNoImageSettings(record, repository, repositoryID, baseRef, allowedPaths)
	}); err != nil {
		return fmt.Errorf("onboard: %w", err)
	}
	return nil
}

func checkNoImageSettings(
	record domain.ProjectSettingsRecord, repository string, repositoryID int64,
	baseRef string, allowedPaths []string,
) error {
	normalizedPaths := normalizeAllowedPaths(allowedPaths)
	var (
		approvedDigest domain.Digest
		hasApproved    bool
		recipeBinding  *domain.RecipeBinding
	)
	for _, revision := range record.Sections {
		if revision.Section != domain.ProjectSectionAgentImage &&
			revision.Section != domain.ProjectSectionRepository &&
			revision.Section != domain.ProjectSectionAllowedPaths &&
			revision.Section != domain.ProjectSectionApprovedRecipe &&
			revision.Section != domain.ProjectSectionRecipeBinding &&
			revision.Section != domain.ProjectSectionExecutionMode &&
			revision.Section != domain.ProjectSectionSlotVerification {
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
				(baseRef != "" && settings.Repository.BaseRef != baseRef)) {
			return fmt.Errorf("project %q settings name repository %s (%d) base ref %s, not %s (%d) base ref %s: %w",
				record.ProjectID, settings.Repository.Repo, settings.Repository.RepositoryID, settings.Repository.BaseRef,
				repository, repositoryID, baseRef, store.ErrProjectRepositoryMismatch)
		}
		if revision.Section == domain.ProjectSectionAllowedPaths &&
			len(normalizedPaths) > 0 && !slices.Equal(normalizeAllowedPaths(settings.AllowedPaths), normalizedPaths) {
			return fmt.Errorf("project %q settings name allowed_paths %q, not %q: %w",
				record.ProjectID, settings.AllowedPaths, normalizedPaths, domain.ErrPathBoundaryMismatch)
		}
		if revision.Section == domain.ProjectSectionApprovedRecipe {
			approvedDigest, hasApproved = settings.ApprovedRecipe, true
		}
		if revision.Section == domain.ProjectSectionRecipeBinding {
			recipeBinding = settings.RecipeBinding
		}
		if settings.ExecutionMode != nil && *settings.ExecutionMode == domain.ExecutionModeWard {
			return fmt.Errorf("project %q execution_mode %q: %w",
				record.ProjectID, *settings.ExecutionMode, domain.ErrWardModeWithoutProjectImage)
		}
		if settings.VerifiesInSlots() {
			return fmt.Errorf("project %q slot_verification: %w",
				record.ProjectID, domain.ErrSlotVerificationWithoutProjectImage)
		}
	}
	if recipeBinding != nil {
		if recipeBinding.Repository != repository || recipeBinding.RepositoryID != repositoryID {
			return fmt.Errorf("project %q recipe_binding names repository %s (%d), not %s (%d): %w",
				record.ProjectID, recipeBinding.Repository, recipeBinding.RepositoryID,
				repository, repositoryID, store.ErrProjectRepositoryMismatch)
		}
		if hasApproved && recipeBinding.RecipeDigest != approvedDigest {
			return fmt.Errorf("project %q recipe_binding binds recipe %s, which is not approved_recipe %s: %w",
				record.ProjectID, recipeBinding.RecipeDigest, approvedDigest, domain.ErrRecipeBindingInvalid)
		}
	}
	return nil
}

func (o Onboard) authorityChangedError(
	ctx context.Context,
	req OnboardRequest,
	installation InstallationReview,
	project ProjectReview,
	profile domain.AutomationTrustProfile,
	approvalDigest domain.Digest,
) error {
	var audits []store.WorkflowAuditRecord
	if err := o.Store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		audits, err = tx.ListWorkflowAudits(ctx, req.Repository)
		return err
	}); err != nil {
		return fmt.Errorf("onboard: read prior workflow audits: %w", err)
	}
	var changes []OnboardChange
	for _, rec := range slices.Backward(audits) {
		reviewedProfile, err := proposedProfile(req, rec.Audit)
		if err != nil {
			return err
		}
		reviewedDigest, err := noImageApprovalDigest(reviewedProfile.ProfileDigest, installation, project)
		if err != nil {
			return err
		}
		if reviewedDigest != req.ApprovalDigest {
			continue
		}
		changes, err = profileChanges(reviewedProfile, profile)
		if err != nil {
			return err
		}
		break
	}
	if len(changes) == 0 {
		changes = []OnboardChange{{Reason: fmt.Sprintf(
			"approval digest %s does not match the review recomputed at the tip, %s; "+
				"a flag, an allowed path, or the installation differs from the review",
			req.ApprovalDigest, approvalDigest)}}
	}
	return &AuthorityChangedError{
		ApprovalDigest: req.ApprovalDigest,
		ProposedDigest: approvalDigest,
		Changes:        changes,
	}
}

func (o Onboard) noImageSettingsChanges(ctx context.Context, project ProjectReview) ([]OnboardChange, error) {
	var record domain.ProjectSettingsRecord
	if err := o.Store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		record, err = tx.ProjectSettingsRecord(ctx, project.ProjectID)
		return err
	}); err != nil {
		return nil, fmt.Errorf("onboard: %w", err)
	}
	var changes []OnboardChange
	wantRepo := domain.ProjectRepositorySettings{
		Repo: project.Repository, RepositoryID: project.RepositoryID, BaseRef: project.BaseRef,
	}
	repo, hasRepo, err := record.Repository()
	if err != nil {
		return nil, fmt.Errorf("onboard: %w", err)
	}
	switch {
	case !hasRepo:
		changes = append(changes, OnboardChange{
			Reason: fmt.Sprintf("project %q has no repository setting; approval writes it", project.ProjectID),
		})
	case repo != wantRepo:
		change, err := fieldChange("project.repository", repo, wantRepo)
		if err != nil {
			return nil, err
		}
		changes = append(changes, change)
	}
	pathsSettings, hasPaths, err := projectSectionValue(record, domain.ProjectSectionAllowedPaths)
	if err != nil {
		return nil, fmt.Errorf("onboard: %w", err)
	}
	switch {
	case !hasPaths:
		changes = append(changes, OnboardChange{
			Reason: fmt.Sprintf("project %q has no allowed_paths setting; approval writes it", project.ProjectID),
		})
	case !slices.Equal(normalizeAllowedPaths(pathsSettings.AllowedPaths), project.AllowedPaths):
		change, err := fieldChange("project.allowed_paths",
			normalizeAllowedPaths(pathsSettings.AllowedPaths), project.AllowedPaths)
		if err != nil {
			return nil, err
		}
		changes = append(changes, change)
	}
	binding, err := record.RecipeBinding()
	if err != nil {
		return nil, fmt.Errorf("onboard: %w", err)
	}
	if binding == nil {
		changes = append(changes, OnboardChange{
			Reason: fmt.Sprintf("project %q has no recipe_binding setting; approval writes it", project.ProjectID),
		})
	}
	return changes, nil
}

type noImageRecipePlan struct {
	commitSHA string
	digest    domain.Digest
}

func (o Onboard) prepareNoImageRecipe(
	ctx context.Context, project ProjectReview, commitSHA string,
) (noImageRecipePlan, error) {
	var (
		approvedDigest domain.Digest
		hasApproved    bool
		storedBinding  *domain.RecipeBinding
	)
	if err := o.Store.Read(ctx, func(tx *store.ReadTx) error {
		record, err := tx.ProjectSettingsRecord(ctx, project.ProjectID)
		if err != nil {
			return err
		}
		approvedDigest, hasApproved, err = record.ApprovedRecipe()
		if err != nil {
			return err
		}
		storedBinding, err = record.RecipeBinding()
		return err
	}); err != nil {
		return noImageRecipePlan{}, fmt.Errorf("onboard: %w", err)
	}
	if storedBinding != nil {
		return noImageRecipePlan{}, nil
	}
	recipe, err := o.Recipe(ctx, commitSHA)
	if err != nil {
		return noImageRecipePlan{}, fmt.Errorf(
			"onboard: read verification recipe at commit %s: %w", commitSHA, err)
	}
	if _, err := verify.ParseRecipe(recipe); err != nil {
		return noImageRecipePlan{}, fmt.Errorf(
			"onboard: parse verification recipe at commit %s: %w", commitSHA, err)
	}
	digest := verify.RecipeDigest(recipe)
	if hasApproved && digest != approvedDigest {
		return noImageRecipePlan{}, fmt.Errorf(
			"onboard: verification recipe at commit %s has digest %s, which differs from stored approved_recipe %s",
			commitSHA, digest, approvedDigest)
	}
	return noImageRecipePlan{commitSHA: commitSHA, digest: digest}, nil
}

func (o Onboard) writeNoImageSettings(
	ctx context.Context,
	project ProjectReview,
	profile domain.AutomationTrustProfile,
	recipePlan noImageRecipePlan,
) (*RecipeBindingReview, error) {
	var wroteBinding *RecipeBindingReview
	if err := o.Store.Write(ctx, func(tx *store.WriteTx) error {
		if err := tx.RecordInactiveTrustProfile(ctx, profile, o.Now().UTC()); err != nil {
			return err
		}
		record, err := tx.ProjectSettingsRecord(ctx, project.ProjectID)
		if err != nil {
			return err
		}
		if err := checkNoImageSettings(
			record, project.Repository, project.RepositoryID, project.BaseRef, project.AllowedPaths,
		); err != nil {
			return err
		}
		if _, hasRepo, err := record.Repository(); err != nil {
			return err
		} else if !hasRepo {
			raw, err := json.Marshal(domain.ProjectRepositorySettings{
				Repo: project.Repository, RepositoryID: project.RepositoryID, BaseRef: project.BaseRef,
			})
			if err != nil {
				return err
			}
			if err := o.Bindings(ctx, tx, project.ProjectID, domain.ProjectSectionRepository, raw); err != nil {
				return err
			}
		}
		if _, hasPaths, err := projectSectionValue(record, domain.ProjectSectionAllowedPaths); err != nil {
			return err
		} else if !hasPaths {
			raw, err := json.Marshal(project.AllowedPaths)
			if err != nil {
				return err
			}
			if err := o.Bindings(ctx, tx, project.ProjectID, domain.ProjectSectionAllowedPaths, raw); err != nil {
				return err
			}
		}
		approvedDigest, hasApproved, err := record.ApprovedRecipe()
		if err != nil {
			return err
		}
		storedBinding, err := record.RecipeBinding()
		if err != nil {
			return err
		}
		if !hasApproved {
			digest := recipePlan.digest
			if storedBinding != nil {
				digest = storedBinding.RecipeDigest
			}
			if digest == "" {
				return errors.New("recipe_binding became unset during approval; rerun")
			}
			raw, err := json.Marshal(digest)
			if err != nil {
				return err
			}
			if err := o.Bindings(ctx, tx, project.ProjectID, domain.ProjectSectionApprovedRecipe, raw); err != nil {
				return err
			}
			approvedDigest = digest
		}
		if storedBinding == nil {
			if recipePlan.digest == "" {
				return errors.New("recipe_binding became unset during approval; rerun")
			}
			if approvedDigest != "" && recipePlan.digest != approvedDigest {
				return fmt.Errorf(
					"verification recipe digest %s differs from stored approved_recipe %s",
					recipePlan.digest, approvedDigest)
			}
			review := RecipeBindingReview{
				ProjectID: project.ProjectID, Repository: project.Repository, RepositoryID: project.RepositoryID,
				CommitSHA: recipePlan.commitSHA, RecipeDigest: recipePlan.digest,
			}
			raw, err := json.Marshal(review.binding())
			if err != nil {
				return err
			}
			if err := o.Bindings(ctx, tx, project.ProjectID, domain.ProjectSectionRecipeBinding, raw); err != nil {
				return err
			}
			wroteBinding = &review
		}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("onboard: record inactive trust profile and project settings: %w", err)
	}
	return wroteBinding, nil
}

func (o Onboard) enableNoImageProject(
	ctx context.Context, project ProjectReview, profileDigest domain.Digest,
) error {
	if err := o.Store.Write(ctx, func(tx *store.WriteTx) error {
		record, err := tx.ProjectSettingsRecord(ctx, project.ProjectID)
		if err != nil {
			return err
		}
		if _, hasEnabled, err := projectSectionValue(record, domain.ProjectSectionEnabled); err != nil {
			return err
		} else if hasEnabled {
			return nil
		}
		return o.Bindings(ctx, tx, project.ProjectID, domain.ProjectSectionEnabled, json.RawMessage(`{"enabled":true}`))
	}); err != nil {
		return fmt.Errorf(
			"onboard: trust profile %s is active, but project %q enabled is still unset: %w",
			profileDigest, project.ProjectID, err)
	}
	return nil
}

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

func noImageApprovalDigest(
	profileDigest domain.Digest,
	installation InstallationReview,
	project ProjectReview,
) (domain.Digest, error) {
	body, err := json.Marshal(struct {
		Version       string             `json:"version"`
		ProfileDigest domain.Digest      `json:"profile_digest"`
		Installation  InstallationReview `json:"installation"`
		Project       ProjectReview      `json:"project"`
	}{
		Version:       "freeside.onboard-approval-no-image/v2",
		ProfileDigest: profileDigest,
		Installation:  installation,
		Project:       project,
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
