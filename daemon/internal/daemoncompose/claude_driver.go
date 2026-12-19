package daemoncompose

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/admissionauth"
	"github.com/freeside-ai/freeside/daemon/internal/agentbaseline"
	"github.com/freeside-ai/freeside/daemon/internal/agenttree"
	"github.com/freeside-ai/freeside/daemon/internal/buildcache"
	"github.com/freeside-ai/freeside/daemon/internal/claudetoken"
	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/credential"
	"github.com/freeside-ai/freeside/daemon/internal/daemonlock"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/exec/claude"
	"github.com/freeside-ai/freeside/daemon/internal/exec/codex"
	"github.com/freeside-ai/freeside/daemon/internal/exec/stage"
	"github.com/freeside-ai/freeside/daemon/internal/export"
	"github.com/freeside-ai/freeside/daemon/internal/exportscan"
	"github.com/freeside-ai/freeside/daemon/internal/macverify"
	"github.com/freeside-ai/freeside/daemon/internal/projectimage"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
	"github.com/freeside-ai/freeside/daemon/internal/wardstore"
)

type ClaudeDriverConfig struct {
	Judgments                          JudgmentConfig
	AgentImage                         domain.ImageRef
	AgentBaseImage                     domain.ImageRef
	RecipeBinding                      *domain.RecipeBinding
	ExporterImage                      string
	ContainerBin                       string
	containersOff                      bool
	SeedRoot                           string
	StateDir                           string
	RigTokenFile                       string
	WriterStopTimeout                  time.Duration
	WriterStallInterval                time.Duration
	Rebuild                            projectimage.BuildInputs
	ImageBuildLimit                    int
	ProviderEndpoints                  []string
	PromptPackageFile                  string
	SpecificationPromptPackageFile     string
	RemediationPromptPackageFile       string
	VendorInstructions                 string
	Repo                               string
	RepositoryID                       int64
	BaseRef                            string
	HandBackLabel                      string
	AgentTreeCheckout, AgentTreeCommit string
	AllowedPaths                       []string
	SettingsRevisions                  *domain.SettingsRevisions
	ProjectID                          domain.ProjectID
	ApprovedRecipe                     domain.Digest
	ExecutionMode                      *domain.ExecutionMode
	Served                             []ServedProject
	RunConformance                     bool
	HostVerification                   MacverifyExecutorConfig
	Cordon                             cordon.BackendConfig
	ExecutionHosts                     ExecutionHostsConfig
	StateRoot                          string
	CredentialsDir                     string
	AuthorityLock                      *publish.AuthorityWriterLock
	OperatingMode                      domain.OperatingMode
	ReviewImage                        string
	ReviewInputRoot                    string
	ReviewAuthMode                     runnerio.CodexAuthMode
	ReviewAuthSnapshot                 string
	ReviewInstructions                 string
	ReviewWorkspaceSizeMB              int64
	ShadowReviewImage                  string
	ShadowReviewAuthSnapshot           string
	ShadowReviewWorkspaceSizeMB        int64
	ShadowReviewRate                   float64

	ReviewProvider              ward.RoutedReviewProvider
	ReviewAuthIdentityID        domain.AuthIdentityID
	ReviewCostOwner             string
	ReviewModel                 string
	ReviewReasoningEffort       string
	ShadowReviewAuthIdentityID  domain.AuthIdentityID
	ShadowReviewCostOwner       string
	ShadowReviewModel           string
	ShadowReviewReasoningEffort string
}

var errBackendConformanceUnavailable = errors.New("exact passing backend conformance proof is unavailable")

func (c ClaudeDriverConfig) Validate() error {
	if c.Rebuild.BaseBuildRef == "" {
		if c.Rebuild.BuildProxy != "" || len(c.Rebuild.DNS) != 0 {
			return fmt.Errorf("-build-proxy and -build-dns configure the project-image rebuild and need -base-build-ref")
		}
	} else if err := c.Rebuild.Validate(); err != nil {
		return fmt.Errorf("project-image rebuild flags: %w", err)
	}
	if err := c.validateWriterImage(); err != nil {
		return err
	}
	switch {
	case c.ExporterImage == "":
		return fmt.Errorf("-exporter-image is required in claude driver mode")
	case c.SeedRoot == "":
		return fmt.Errorf("-seed-root is required in claude driver mode")
	case len(c.ProviderEndpoints) == 0:
		return fmt.Errorf("-provider-endpoints is required in claude driver mode")
	case c.PromptPackageFile == "":
		return fmt.Errorf("-prompt-package is required in claude driver mode")
	case c.SpecificationPromptPackageFile == "":
		return fmt.Errorf("-specification-prompt-package is required in claude driver mode")
	case c.RemediationPromptPackageFile == "":
		return fmt.Errorf("-remediation-prompt-package is required in claude driver mode")
	case c.VendorInstructions == "":
		return fmt.Errorf("-vendor-instructions is required in claude driver mode")
	case c.Repo == "" || c.RepositoryID <= 0 || c.BaseRef == "":
		return fmt.Errorf("-repo, -repository-id, and -base-ref are required in claude driver mode")
	case publish.ValidateRepository(c.Repo) != nil:
		return fmt.Errorf("-repo is not a valid transport repository")
	case strings.HasPrefix(c.BaseRef, "refs/") || publish.ValidateBranchName(c.BaseRef) != nil:
		return fmt.Errorf("-base-ref is not a valid transport branch")
	case c.AgentTreeCheckout == "" || c.AgentTreeCommit == "":
		return fmt.Errorf("-agent-tree and -agent-tree-commit are required in claude driver mode")
	case !filepath.IsAbs(c.AgentTreeCheckout) || filepath.Clean(c.AgentTreeCheckout) != c.AgentTreeCheckout:
		return fmt.Errorf("-agent-tree must be a clean absolute path")
	case !engine.ExplicitAllowedPaths(c.AllowedPaths):
		return fmt.Errorf("-allowed-paths must name explicit declared paths in claude driver mode")
	case c.StateDir == "":
		return fmt.Errorf("-state-dir is required in claude driver mode")
	case c.RigTokenFile != "" &&
		(!filepath.IsAbs(c.RigTokenFile) || filepath.Clean(c.RigTokenFile) != c.RigTokenFile):
		return fmt.Errorf("-rig-token-file must be a clean absolute path")
	case c.StateRoot == "" || c.CredentialsDir == "":
		return fmt.Errorf("-publication-state-dir and -publication-credentials-dir are required in claude driver mode")
	case c.OperatingMode == domain.ModeUnattended &&
		(c.ReviewImage == "" || c.ReviewInputRoot == "" ||
			(c.ReviewAuthSnapshot == "") != (c.ReviewAuthMode == runnerio.CodexAuthCLIHeld) ||
			c.ReviewInstructions == "" || c.ReviewWorkspaceSizeMB <= 0):
		return fmt.Errorf("review configuration is required in claude driver mode")
	case c.OperatingMode == domain.ModeUnattended && domain.ImageRef(c.ReviewImage).Validate() != nil:
		return fmt.Errorf("-review-image must be digest-pinned")
	case c.OperatingMode == domain.ModeUnattended &&
		(!filepath.IsAbs(c.ReviewInputRoot) || filepath.Clean(c.ReviewInputRoot) != c.ReviewInputRoot):
		return fmt.Errorf("-review-input-root must be a clean absolute path")
	case c.OperatingMode == domain.ModeUnattended && !slices.Contains(ReviewAuthModes, c.ReviewAuthMode):
		return fmt.Errorf("-review-auth-mode is invalid")
	case c.ShadowReviewImage != "" && c.OperatingMode != domain.ModeUnattended:
		return fmt.Errorf("shadow review requires unattended mode")
	case c.ShadowReviewImage == "" && c.ShadowReviewAuthSnapshot != "":
		return fmt.Errorf("-shadow-review-image is required when shadow review fields are set")
	case c.ShadowReviewImage != "" &&
		(c.ShadowReviewAuthSnapshot == "" ||
			c.ShadowReviewWorkspaceSizeMB <= 0 || math.IsNaN(c.ShadowReviewRate) ||
			math.IsInf(c.ShadowReviewRate, 0) || c.ShadowReviewRate < 0 || c.ShadowReviewRate > 1):
		return fmt.Errorf("complete shadow review configuration is required when enabled")
	case c.ShadowReviewImage != "" && domain.ImageRef(c.ShadowReviewImage).Validate() != nil:
		return fmt.Errorf("-shadow-review-image must be digest-pinned")
	}
	if c.SettingsRevisions != nil {
		if err := c.SettingsRevisions.Validate(); err != nil {
			return fmt.Errorf("stored settings: %w", err)
		}
	}
	if c.ProjectID != "" && !contentaddr.Valid(string(c.ApprovedRecipe)) {
		return fmt.Errorf("project %q: approved recipe %q is not a digest", c.ProjectID, c.ApprovedRecipe)
	}
	return c.validateServed()
}

func (c ClaudeDriverConfig) validateWriterImage() error {
	binding := c.RecipeBinding
	switch {
	case binding != nil && c.AgentImage != "":
		return fmt.Errorf("a recipe binding and an agent image are both set: %w", domain.ErrProjectRecipeSourceAmbiguous)
	case len(c.Served) == 0 && binding == nil && c.AgentImage == "":
		return fmt.Errorf("-agent-image is required in claude driver mode")
	}
	if c.hasNoImageProject() {
		if c.OperatingMode != domain.ModeUnattended {
			return fmt.Errorf("a project with no project image runs only in unattended mode")
		}
		if c.AgentBaseImage == "" {
			return fmt.Errorf("a project with no project image needs the images.agent_base setting, which is unset")
		}
		if err := c.AgentBaseImage.Validate(); err != nil {
			return fmt.Errorf("images.agent_base: %w", err)
		}
	}
	if binding == nil {
		return nil
	}
	if err := binding.Validate(); err != nil {
		return err
	}
	if binding.Repository != c.Repo || binding.RepositoryID != c.RepositoryID {
		return fmt.Errorf("recipe_binding names repository %s (%d), not the project's %s (%d)",
			binding.Repository, binding.RepositoryID, c.Repo, c.RepositoryID)
	}
	if binding.RecipeDigest != c.ApprovedRecipe {
		return fmt.Errorf("recipe_binding binds recipe %s, which is not the approved_recipe %s",
			binding.RecipeDigest, c.ApprovedRecipe)
	}
	return nil
}

func AdmissionCapabilitySnapshot(mode domain.OperatingMode) domain.CapabilitySnapshot {
	return exec.NewCapabilitySet(AdmissionFloor(mode)...).Snapshot()
}

func AdmissionFloor(mode domain.OperatingMode) []exec.Capability {
	switch mode {
	case domain.ModeAttendedDev:
		return AttendedAdmissionFloor
	case domain.ModeUnattended:
		return unattendedAdmissionFloor
	}
	return nil
}

const AgentExpiryMargin = 5 * time.Minute

func LoadAgentSelection(ctx context.Context, cfg ClaudeDriverConfig) (*engine.AgentSelection, error) {
	tree, revision, err := ReadAgentTree(ctx, cfg.AgentTreeCheckout, cfg.AgentTreeCommit)
	if err != nil {
		return nil, err
	}
	egress := slices.Clone(cfg.ProviderEndpoints)
	slices.Sort(egress)
	byVendor := map[domain.AgentVendor][]string{
		domain.AgentVendorCodex: {"chatgpt.com:443"},
	}
	if len(egress) > 0 {
		byVendor[domain.AgentVendorClaude] = egress
	}
	return &engine.AgentSelection{
		Tree: tree, LineupRevision: revision, Launch: agentbaseline.RoleLaunch,
		EffectiveEgress: egress, VendorEffectiveEgress: byVendor, ExpiryMargin: AgentExpiryMargin,
	}, nil
}

func ReadAgentTree(ctx context.Context, checkout, commit string) (agenttree.Tree, domain.Digest, error) {
	scratch, err := os.MkdirTemp("", "freesided-agent-tree-")
	if err != nil {
		return agenttree.Tree{}, "", fmt.Errorf("agent tree scratch: %w", err)
	}
	defer func() { _ = os.RemoveAll(scratch) }()
	files, err := agenttree.ReadCommit(ctx, checkout, scratch, commit)
	if err != nil {
		return agenttree.Tree{}, "", fmt.Errorf("read agent tree: %w", err)
	}
	tree, err := agenttree.Parse(files)
	if err != nil {
		return agenttree.Tree{}, "", fmt.Errorf("parse agent tree at %s: %w", commit, err)
	}
	revision, err := agenttree.Revision(files)
	if err != nil {
		return agenttree.Tree{}, "", fmt.Errorf("agent tree revision at %s: %w", commit, err)
	}
	return tree, revision, nil
}

func readPromptPackage(path string) ([]byte, error) {
	body, err := os.ReadFile(path) //nolint:gosec // G304: operator-configured control-plane prompt package
	if err != nil {
		return nil, fmt.Errorf("read prompt package: %w", err)
	}
	if len(body) == 0 {
		return nil, fmt.Errorf("prompt package %s is empty", path)
	}
	return body, nil
}

type PromptPackages struct {
	Implementation []byte
	Specification  []byte
	Remediation    []byte
}

func ReadPromptPackages(cfg ClaudeDriverConfig) (PromptPackages, error) {
	var packages PromptPackages
	var err error
	if packages.Implementation, err = readPromptPackage(cfg.PromptPackageFile); err != nil {
		return PromptPackages{}, fmt.Errorf("implementation prompt package: %w", err)
	}
	if packages.Specification, err = readPromptPackage(cfg.SpecificationPromptPackageFile); err != nil {
		return PromptPackages{}, fmt.Errorf("specification prompt package: %w", err)
	}
	if err := claude.ValidatePromptPackageRoles(packages.Implementation, packages.Specification); err != nil {
		return PromptPackages{}, fmt.Errorf("prompt package roles: %w", err)
	}
	if packages.Remediation, err = readPromptPackage(cfg.RemediationPromptPackageFile); err != nil {
		return PromptPackages{}, fmt.Errorf("remediation prompt package: %w", err)
	}
	if err := claude.ValidatePromptPackageRoles(packages.Implementation, packages.Remediation); err != nil {
		return PromptPackages{}, fmt.Errorf("remediation prompt package roles: %w", err)
	}
	return packages, nil
}

func storePromptPackage(blobs *signet.BlobStore, body []byte) (domain.Digest, error) {
	sum := sha256.Sum256(body)
	digest := domain.Digest(contentaddr.Format(sum[:]))
	if _, err := blobs.Put(digest, bytes.NewReader(body)); err != nil {
		return "", fmt.Errorf("store prompt package: %w", err)
	}
	return digest, nil
}

var AttendedAdmissionFloor = []exec.Capability{
	exec.CapDetachableWorkspace,
	exec.CapPostExitExport,
	exec.CapReadOnlyRemount,
}

var unattendedAdmissionFloor = []exec.Capability{
	exec.CapDetachableWorkspace,
	exec.CapPostExitExport,
	exec.CapReadOnlyRemount,
	exec.CapNetworklessExport,
	exec.CapEnforcedProviderEgress,
}

type ExportRecorder struct {
	Store  *store.Store
	usage  engine.ClaudeUsageSink
	logger *slog.Logger
}

func (r ExportRecorder) RecordExecutionExport(
	ctx context.Context,
	record domain.ExecutionExport,
	replay claude.ExecutionReplay,
) error {
	err := engine.RecordExecutionExport(ctx, r.Store, record, productionReplayFrom(replay), r.usage, r.logger)
	if errors.Is(err, store.ErrImmutableConflict) {
		return errors.Join(err, domain.ErrImmutableTransition)
	}
	return err
}

func productionReplayFrom(replay claude.ExecutionReplay) engine.ProductionReplay {
	return engine.ProductionReplay{
		InvocationID: replay.InvocationID, ObservedBaseSHA: replay.ObservedBaseSHA,
		HeadSHA: replay.HeadSHA, Manifest: replay.Manifest,
		ManifestDigest: replay.ManifestDigest, Evidence: replay.Evidence,
		EvidenceManifestDigest: replay.EvidenceManifestDigest,
		CommitPlanDigest:       replay.CommitPlanDigest,
		ImportOptions:          replay.ImportOptions,
		Usage:                  replay.Usage,
		ClaudeUsage:            replay.ClaudeUsage,
	}
}

func (r ExportRecorder) LookupExecutionExport(
	ctx context.Context, id domain.InvocationID,
) (domain.ExecutionExport, bool, error) {
	return r.lookupExecutionExport(ctx, id, true)
}

func (r ExportRecorder) LookupExecutionExportRecord(
	ctx context.Context, id domain.InvocationID,
) (domain.ExecutionExport, bool, error) {
	return r.lookupExecutionExport(ctx, id, false)
}

func (r ExportRecorder) RecordCurrentImportStart(
	ctx context.Context, start domain.CurrentImportStart,
) error {
	err := r.Store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.RecordCurrentImportStart(ctx, start)
	})
	if errors.Is(err, store.ErrImmutableConflict) {
		return errors.Join(err, domain.ErrImmutableTransition)
	}
	return err
}

func (r ExportRecorder) LookupCurrentImportStart(
	ctx context.Context, id domain.InvocationID,
) (domain.CurrentImportStart, bool, error) {
	var start domain.CurrentImportStart
	err := r.Store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		start, err = tx.GetCurrentImportStart(ctx, id)
		return err
	})
	if errors.Is(err, store.ErrNotFound) {
		return domain.CurrentImportStart{}, false, nil
	}
	return start, err == nil, err
}

func (r ExportRecorder) lookupExecutionExport(
	ctx context.Context, id domain.InvocationID, requireCurrent bool,
) (domain.ExecutionExport, bool, error) {
	var record domain.ExecutionExport
	err := r.Store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		if requireCurrent {
			record, err = tx.GetExecutionExport(ctx, id)
		} else {
			record, err = tx.GetExecutionExportRecord(ctx, id)
		}
		return err
	})
	if errors.Is(err, store.ErrNotFound) {
		return domain.ExecutionExport{}, false, nil
	}
	return record, err == nil, err
}

func (r ExportRecorder) RecordExecutionOutcome(
	ctx context.Context, record domain.ExecutionOutcome,
) error {
	return r.Store.Write(ctx, func(tx *store.WriteTx) error {
		return tx.RecordExecutionOutcome(ctx, record)
	})
}

func (r ExportRecorder) LookupExecutionOutcome(
	ctx context.Context, id domain.InvocationID,
) (domain.ExecutionOutcome, bool, error) {
	return r.lookupExecutionOutcome(ctx, id, true)
}

func (r ExportRecorder) LookupExecutionOutcomeRecord(
	ctx context.Context, id domain.InvocationID,
) (domain.ExecutionOutcome, bool, error) {
	return r.lookupExecutionOutcome(ctx, id, false)
}

func (r ExportRecorder) lookupExecutionOutcome(
	ctx context.Context, id domain.InvocationID, requireCurrent bool,
) (domain.ExecutionOutcome, bool, error) {
	var record domain.ExecutionOutcome
	err := r.Store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		if requireCurrent {
			record, err = tx.GetExecutionOutcome(ctx, id)
		} else {
			record, err = tx.GetExecutionOutcomeRecord(ctx, id)
		}
		return err
	})
	if errors.Is(err, store.ErrNotFound) {
		return domain.ExecutionOutcome{}, false, nil
	}
	return record, err == nil, err
}

func (r ExportRecorder) RecordExportRejection(
	ctx context.Context, rejection domain.ExportRejection,
) error {
	return r.Store.Write(ctx, func(tx *store.WriteTx) error {
		return tx.RecordExportRejection(ctx, rejection)
	})
}

func (r ExportRecorder) LookupExportRejection(
	ctx context.Context, id domain.InvocationID,
) (domain.ExportRejection, bool, error) {
	var record domain.ExportRejection
	err := r.Store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		record, err = tx.GetExportRejection(ctx, id)
		return err
	})
	if errors.Is(err, store.ErrNotFound) {
		return domain.ExportRejection{}, false, nil
	}
	return record, err == nil, err
}

type artifactStore struct {
	blobs *signet.BlobStore
	store *store.Store
}

func (a artifactStore) PutBlob(_ context.Context, digest domain.Digest, body []byte) error {
	if _, err := a.blobs.Put(digest, bytes.NewReader(body)); err != nil {
		return err
	}
	return nil
}

func (a artifactStore) RecordClaims(
	ctx context.Context, id domain.InvocationID, claims []domain.AgentClaim,
) error {
	if len(claims) == 0 {
		return nil
	}
	return a.store.Write(ctx, func(tx *store.WriteTx) error {
		for _, claim := range claims {
			artifactMetadata := claim.Metadata
			artifactMetadata.Source = domain.EvidenceSourceRun
			artifact, err := domain.NewArtifact(domain.ArtifactInput{
				ID: claim.Artifact, Type: domain.ArtifactKindEvidence, Digest: claim.Digest,
				Provenance: claim.Provenance,
				Metadata:   artifactMetadata,
			}, nil)
			if err != nil {
				return fmt.Errorf("agent claim %q: %w", claim.Label, err)
			}
			if err := tx.PutArtifact(ctx, artifact); err != nil {
				return fmt.Errorf("persist agent claim %q for %s: %w", claim.Label, id, err)
			}
		}
		if err := tx.PutAgentClaims(ctx, id, claims); err != nil {
			return fmt.Errorf("persist agent claims for %s: %w", id, err)
		}
		return nil
	})
}

func (a artifactStore) LookupClaims(
	ctx context.Context, id domain.InvocationID,
) ([]domain.AgentClaim, bool, error) {
	var claims []domain.AgentClaim
	err := a.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		claims, err = tx.GetAgentClaims(ctx, id)
		return err
	})
	if errors.Is(err, store.ErrNotFound) {
		return nil, false, nil
	}
	return claims, err == nil, err
}

type transportSeeder struct{ transport *publish.Transport }

func (s transportSeeder) FetchBase(ctx context.Context, repo, baseRef, baseSHA, dir string) error {
	_, err := s.transport.FetchBase(ctx, repo, baseRef, baseSHA, dir)
	return classifyTransportSeedError(err)
}

func (s transportSeeder) FetchBaseWorktree(
	ctx context.Context, repo, baseRef, baseSHA, dir string,
) error {
	_, err := s.transport.FetchBaseWorktree(ctx, repo, baseRef, baseSHA, dir)
	return classifyTransportSeedError(err)
}

func classifyTransportSeedError(err error) error {
	if err == nil {
		return err
	}
	if errors.Is(err, publish.ErrRemoteMissingBase) {
		return fmt.Errorf("%w: %w: %w", claude.ErrSeedRefused, claude.ErrSeedBaseLeftBranch, err)
	}
	if errors.Is(err, publish.ErrMaterializationRefused) || isPermanentSeedCredentialError(err) {
		return fmt.Errorf("%w: %w", claude.ErrSeedRefused, err)
	}
	var gitErr *publish.TransportGitError
	if errors.As(err, &gitErr) && gitErr.Refusal == publish.RefusalAuth {
		return fmt.Errorf("%w: %w", claude.ErrSeedRefused, err)
	}
	var apiErr *publish.APIError
	if errors.As(err, &apiErr) &&
		apiErr.Status >= http.StatusBadRequest && apiErr.Status < http.StatusInternalServerError &&
		apiErr.Status != http.StatusRequestTimeout &&
		apiErr.Status != http.StatusConflict &&
		apiErr.Status != http.StatusTooEarly &&
		apiErr.Status != http.StatusTooManyRequests {
		return fmt.Errorf("%w: %w", claude.ErrSeedRefused, err)
	}
	return fmt.Errorf("%w: %w", claude.ErrSeedRetryable, err)
}

func isPermanentSeedCredentialError(err error) bool {
	for _, target := range []error{
		publish.ErrNoAppCredentials,
		publish.ErrNoAppRegistration,
		publish.ErrLegacyAppMigrationRequired,
		publish.ErrUnreadableRegistration,
		publish.ErrCredentialPermissions,
		publish.ErrAmbiguousAppRegistration,
		publish.ErrAppRegistrationMismatch,
		publish.ErrAppVisibilityMismatch,
		publish.ErrGrantMismatch,
		publish.ErrTokenExpiry,
		publish.ErrInstallationResolution,
		publish.ErrNoInstallation,
		publish.ErrAmbiguousInstallation,
		publish.ErrInstallationGrantUntrusted,
		publish.ErrInstallationAuthoritySnapshot,
	} {
		if errors.Is(err, target) {
			return true
		}
	}
	return false
}

type ClaudeComposition struct {
	served                          ClaudeDriverConfig
	leftOut                         []LeftOutProject
	work                            daemonWorkRunner
	driver                          *claude.Driver
	Backend                         *ward.Backend
	authority                       *publish.InstallationAuthorityStore
	keystore                        *publish.Keystore
	rawJanitor                      *publish.InstallationJanitor
	publicationTransport            engine.PublicationTransport
	publisher                       *publish.Publisher
	FollowUpFiler                   *publish.FollowUpFiler
	IssueCommentDispatcher          *publish.IssueCommentDispatcher
	ReviewReplier                   *publish.ExternalReviewReplier
	HandBackLabels                  *publish.HandBackLabelRemover
	CheckReruns                     *publish.CheckRerunner
	reviewSource                    exec.ReviewSource
	reviewLive                      *reviewLiveTranscripts
	shadowReviewSource              exec.ReviewSource
	reviewAdmission                 engine.ReviewAdmitter
	reviewRecovery                  func(context.Context) error
	ReviewConfigurationDigest       domain.Digest
	shadowReviewConfigurationDigest domain.Digest
	selectionGate                   *agentSelectionGate
	shadowReviewRate                float64
	reviewHostInstructions          engine.ReviewHostInstructions
	ContainerBin                    string
	wardScratch                     string
	hostTokens                      *claudetoken.Store
	env                             engine.AdmissionEnvironment
	specificationPromptPackage      domain.Digest
	remediationPromptPackage        domain.Digest
	derive                          engine.AdmissionDerivation
	projectAuthority                engine.ProjectAuthoritySource
	selectImage                     engine.ImageSelection
	bindImageUpkeep                 func(func(context.Context, int64) (*domain.ImageUpkeepHold, error))
	loops                           []repositoryLoop
	agentBaseBumps                  agentBaseBumps
	runConformance                  func(context.Context) error
	ward                            *wardUse
	hostVerification                *macverify.Backend
	cordon                          *ComposedCordon
	cordonCandidates                *cordonCandidateProver
	hostConfiguration               engine.HostConfiguration
	namedHosts                      []domain.ExecutionHostID
	cordonGates                     map[domain.ExecutionHostID]*cordonGate
	Closer                          SessionCloser
	janitor                         *janitorSession
	observeRepositoryTip            func(ctx context.Context, repo, branch string) (string, error)
	fetchTip                        func(ctx context.Context, repo, branch, tipSHA, dir string) (int64, error)
	observePull                     pullObserver
	observeIssue                    issueObserver
	mergeBase                       func(ctx context.Context, repo, baseRef, head string) (string, error)
	handBackLabels                  publish.HandBackLabelLookup
	observeLabelIssues              labelIssueObserver
	evictLabelIssues                func(repo, label string)
	observeReview                   NativeReviewObserver
	reviewInvalidate                func(repo string, number int)
	observeCheck                    requiredCheckObserver
	readJobLog                      jobLogReader
	appBotIdentity                  appBotIdentitySource
	evictConcluded                  func(domain.ReadyItemPRBinding, *int)
	readiness                       *projectReadinessSet
	noImageRepos                    *repositorySet
	issueReadTokens                 publish.TokenSource
	openIssues                      *publish.OpenIssueLister
}

func (c *ClaudeComposition) setWriterBuildCache(
	st *store.Store, caches *buildcache.Store, scratchDir string, logger *slog.Logger,
) {
	if c == nil || c.driver == nil || caches == nil {
		return
	}
	c.driver.SetBuildCache(engine.WriterBuildCache(st, caches, scratchDir, logger))
}

func seedAdmittedImagePointer(
	ctx context.Context, st *store.Store, image domain.ProjectImage, now time.Time,
	logger *slog.Logger,
) error {
	var kept domain.AdmittedImagePointer
	err := st.WriteInternal(ctx, func(tx *store.InternalTx) error {
		existing, _, found, err := tx.GetAdmittedImagePointer(
			ctx, image.RepositoryID, domain.HarnessClientClaudeCode)
		if err != nil || found {
			kept = existing
			return err
		}
		return tx.AdvanceAdmittedImagePointer(ctx, domain.AdmittedImagePointer{
			RepositoryID: image.RepositoryID, Repository: image.Repository,
			Harness: domain.HarnessClientClaudeCode, ImageID: image.ID,
			ImageRef: image.ImageRef, AdvancedAt: now,
		})
	})
	if err != nil {
		return fmt.Errorf("seed admitted image pointer: %w", err)
	}
	if kept.ImageID != "" && kept.ImageID != image.ID {
		logger.Info("admitted image pointer differs from the configured agent image; keeping the pointer",
			"repository_id", image.RepositoryID, "pointer_image_ref", kept.ImageRef,
			"configured_image_ref", image.ImageRef)
	}
	return nil
}

type ExactBaseFetcher func(ctx context.Context, dir string) (repositoryID int64, err error)

func ObserveCompositionBaseInputs(
	ctx context.Context, fetch ExactBaseFetcher, repositoryID int64, baseSHA string,
	layout domain.ProjectImageInputLayout,
) (domain.ProjectImageBaseInputs, error) {
	scratch, err := os.MkdirTemp("", "freesided-project-image-base-")
	if err != nil {
		return domain.ProjectImageBaseInputs{}, fmt.Errorf("create base scratch: %w", err)
	}
	defer os.RemoveAll(scratch) //nolint:errcheck // best-effort cleanup of startup-owned observation state
	dir := filepath.Join(scratch, "checkout")
	fetchedID, err := fetch(ctx, dir)
	if err != nil {
		return domain.ProjectImageBaseInputs{}, fmt.Errorf("fetch exact base: %w", err)
	}
	if fetchedID != repositoryID {
		return domain.ProjectImageBaseInputs{}, fmt.Errorf(
			"fetched base carries repository id %d, not the configured %d: %w",
			fetchedID, repositoryID, domain.ErrRepositoryIdentityMismatch)
	}
	return projectimage.ObserveBaseInputs(ctx, "git", dir, baseSHA, layout)
}

func wardEnforceableEgressProfiles() []domain.EgressProfile {
	return []domain.EgressProfile{domain.EgressProviderOnly, domain.EgressProviderRegistry}
}

func followerProve(
	prove func(ctx context.Context, image domain.ImageRef, wait bool) error,
) func(context.Context, domain.ImageRef) error {
	return func(ctx context.Context, image domain.ImageRef) error { return prove(ctx, image, true) }
}

func composeWardBackend(
	cfg ClaudeDriverConfig, adapters *wardstore.Adapters, leaser ward.AuthStoreLeaser, blobs *signet.BlobStore,
	wardScratch string, logger *slog.Logger,
) (ward.Runtime, ward.Config, *ward.Backend, error) {
	runtime := cfg.containerRuntime()
	wardConfig := ward.Config{
		AgentImage:              string(cfg.defaultWardImage()),
		ExporterImage:           cfg.ExporterImage,
		ExporterCommand:         export.HelperCommand(),
		SeedRoot:                cfg.SeedRoot,
		ExportRoot:              filepath.Join(cfg.StateDir, "ward-exports"),
		ScratchParent:           wardScratch,
		ProviderEndpoints:       cfg.ProviderEndpoints,
		WriterStopTimeout:       cfg.WriterStopTimeout,
		StallInterval:           cfg.WriterStallInterval,
		Scanner:                 exportscan.Scanner{},
		AuthStoreLeaser:         leaser,
		Journal:                 adapters.Journal,
		Logger:                  logger,
		InputBlobs:              blobs,
		ReleaseRuntimeResources: ProductionRigRuntimeReleaser(cfg.StateDir, cfg.RigTokenFile),
	}
	backend, err := ward.New(runtime, wardConfig)
	if err != nil {
		return nil, ward.Config{}, nil, fmt.Errorf("compose ward backend: %w", err)
	}
	return runtime, wardConfig, backend, nil
}

func composeClaudeDriver(
	ctx context.Context, st *store.Store, blobs *signet.BlobStore, cfg ClaudeDriverConfig,
	wardScratch string, work daemonWorkRunner, usage engine.ClaudeUsageSink,
	liftDrain func(context.Context) error, logger *slog.Logger,
) (_ *ClaudeComposition, err error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	hostTokens, err := openClaudeTokenStore(cfg.StateDir)
	if err != nil {
		return nil, fmt.Errorf("open claude token store: %w", err)
	}
	agents, err := LoadAgentSelection(ctx, cfg)
	if err != nil {
		return nil, err
	}
	utcNow := func() time.Time { return time.Now().UTC() }
	if cfg, err = ResolveReviewSelection(ctx, st, agents.Tree, cfg, utcNow()); err != nil {
		return nil, err
	}
	reviewConfigurationDigest, err := requireApprovedReviewConfiguration(ctx, st, cfg)
	if err != nil {
		return nil, err
	}
	shadowReviewDigests, err := requireApprovedShadowReviewConfiguration(ctx, st, cfg)
	if err != nil {
		return nil, err
	}
	packages, err := ReadPromptPackages(cfg)
	if err != nil {
		return nil, err
	}
	promptPackage, err := storePromptPackage(blobs, packages.Implementation)
	if err != nil {
		return nil, fmt.Errorf("implementation prompt package: %w", err)
	}
	specificationPromptPackage, err := storePromptPackage(blobs, packages.Specification)
	if err != nil {
		return nil, fmt.Errorf("specification prompt package: %w", err)
	}
	remediationPromptPackage, err := storePromptPackage(blobs, packages.Remediation)
	if err != nil {
		return nil, fmt.Errorf("remediation prompt package: %w", err)
	}
	prepared, err := prepareServedProjects(ctx, st, cfg)
	if err != nil {
		return nil, err
	}
	cfg = prepared.cfg
	if err := cfg.AuthorityLock.Covers(cfg.StateRoot); err != nil {
		return nil, fmt.Errorf("open the App authority: %w", err)
	}
	authority, err := publish.NewInstallationAuthorityStore(cfg.AuthorityLock)
	if err != nil {
		return nil, err
	}
	transport, publisher, commitAuthors, posters, janitor, onboardAuth, reconciler, reviewReplier, sweepers, issueReadTokens, err := claudeTransport(ctx, st, blobs, cfg, authority)
	if err != nil {
		return nil, err
	}
	publicationTransport, err := engine.NewGitPublicationTransport(transport)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, janitor.Close(context.Background()))
		}
	}()
	fetchTip := func(fetchCtx context.Context, repo, branch, tipSHA, dir string) (int64, error) {
		checkout, err := transport.FetchBase(fetchCtx, repo, branch, tipSHA, dir)
		if err != nil {
			return 0, err
		}
		return checkout.RepositoryID(), nil
	}
	started, err := startServedProjects(ctx, st, prepared, refTipObserver(reconciler), utcNow(), logger)
	if err != nil {
		return nil, err
	}
	cfg = started.cfg
	baseInputs := newBaseInputsMemo(servedBaseInputs(cfg, fetchTip), logger)
	adapters, adapterErr := wardstore.New(st)
	if adapterErr != nil {
		return nil, fmt.Errorf("compose ward store adapters: %w", adapterErr)
	}
	conformanceLeaser := &AdapterConformanceLeaser{Leaser: adapters.Leaser, Store: st}
	runtime, wardConfig, backend, err := composeWardBackend(cfg, adapters, conformanceLeaser, blobs, wardScratch, logger)
	if err != nil {
		return nil, err
	}
	if err := recoverAdapterConformance(ctx, st, backend, cfg, conformanceLeaser); err != nil {
		return nil, err
	}
	reviewLifecycle, lifecycleErr := ward.NewCodexReviewLifecycle(
		runtime, wardConfig, ProductionRigRuntimeAuthorizer(cfg.StateDir, cfg.RigTokenFile),
	)
	if lifecycleErr != nil {
		return nil, fmt.Errorf("compose Codex review lifecycle: %w", lifecycleErr)
	}
	var (
		reviewSource           exec.ReviewSource
		reviewHostInstructions engine.ReviewHostInstructions
	)
	volumeLeaser, err := ward.NewRuntimeCodexReviewVolumeLeaser(runtime)
	if err != nil {
		return nil, fmt.Errorf("compose Codex review volume lifecycle: %w", err)
	}
	reviewRecovery, err := ward.NewCodexReviewRecovery(
		reviewLifecycle, adapters.Journal, volumeLeaser, cfg.ReviewInputRoot)
	if err != nil {
		return nil, fmt.Errorf("compose Codex review recovery: %w", err)
	}
	routedClaude := cfg.OperatingMode == domain.ModeUnattended &&
		cfg.ReviewProvider.Vendor == domain.AgentVendorClaude
	var (
		claudeLifecycle      *ward.CodexReviewLifecycle
		claudeReviewRecovery func(context.Context) error
	)
	if routedClaude || cfg.ShadowReviewImage != "" {
		claudeLifecycle, lifecycleErr = ward.NewClaudeReviewLifecycle(
			runtime, wardConfig, ProductionRigRuntimeAuthorizer(cfg.StateDir, cfg.RigTokenFile),
		)
		if lifecycleErr != nil {
			return nil, fmt.Errorf("compose Claude review lifecycle: %w", lifecycleErr)
		}
		claudeRecovery, recoveryErr := ward.NewCodexReviewRecovery(
			claudeLifecycle, adapters.Journal, volumeLeaser, cfg.ReviewInputRoot,
		)
		if recoveryErr != nil {
			return nil, fmt.Errorf("compose Claude review recovery: %w", recoveryErr)
		}
		claudeReviewRecovery = claudeRecovery.Reconcile
	}
	var (
		shadowReviewSource exec.ReviewSource
		codexAccess        codexAccessFunc
	)
	reviewRoles := map[domain.RoleName]engine.ReviewRole{}
	if cfg.ShadowReviewImage != "" {
		shadowRole := ReviewRole(domain.RoleShadowReviewer, ShadowReviewProvider(),
			[]string{"api.anthropic.com:443"})
		reviewRoles[domain.RoleShadowReviewer] = shadowRole
		shadowConfig := ward.CodexReviewConfig{
			InputRoot: cfg.ReviewInputRoot, WorkspaceTarget: "/workspace/project",
			ProviderEndpoints: shadowRole.EffectiveEgress,
			ApprovedImage:     cfg.ShadowReviewImage, ObserverImage: cfg.ExporterImage,
			Model: cfg.ShadowReviewModel, ReasoningEffort: cfg.ShadowReviewReasoningEffort,
			AuthStoreLeaser: adapters.Leaser, AuthState: adapters.AuthState,
			Now: func() time.Time { return time.Now().UTC() }, Journal: adapters.Journal,
			VolumeLifecycleLeaser: volumeLeaser,
		}
		shadowReviewSource, err = newWardedReviewSource(ClaudeDriverConfig{ReviewProvider: ShadowReviewProvider()}, ward.CodexReviewSourceConfig{
			Review: shadowConfig, Journal: adapters.Journal,
			WorkspaceSizeMB: cfg.ShadowReviewWorkspaceSizeMB,
			AuthMode:        runnerio.CodexAuthSetupToken, AuthIdentityID: cfg.ShadowReviewAuthIdentityID,
			AuthSnapshot: cfg.ShadowReviewAuthSnapshot, InstructionArtifacts: blobs,
			ConfigurationDigest: shadowReviewDigests.Runtime,
			CostOwner:           cfg.ShadowReviewCostOwner, Now: utcNow,
		}, claudeLifecycle)
		if err != nil {
			return nil, fmt.Errorf("compose Claude shadow review source: %w", err)
		}
	}
	if cfg.OperatingMode == domain.ModeUnattended {
		forbiddenInstructionPaths, err := codexForbiddenInstructionPaths(
			ctx, st, cfg.ReviewAuthSnapshot, cfg.ShadowReviewAuthSnapshot,
		)
		if err != nil {
			return nil, fmt.Errorf("resolve forbidden instruction paths: %w", err)
		}
		reviewHostInstructions, err = engine.SnapshotReviewHostInstructions(
			ctx, cfg.ReviewInstructions, forbiddenInstructionPaths...,
		)
		if err != nil {
			return nil, fmt.Errorf("snapshot review host instructions: %w", err)
		}
		routedRole := ReviewRole(domain.RoleReviewer, cfg.ReviewProvider,
			RoutedReviewEndpoints(cfg.ReviewProvider, cfg.ReviewAuthMode))
		reviewRoles[domain.RoleReviewer] = routedRole
		reviewConfig := routedReviewerConfig(cfg, routedRole.EffectiveEgress, adapters, volumeLeaser)
		sourceConfig := ward.CodexReviewSourceConfig{
			Lifecycle: reviewLifecycle, Review: reviewConfig, Journal: adapters.Journal,
			WorkspaceSizeMB: cfg.ReviewWorkspaceSizeMB, AuthMode: cfg.ReviewAuthMode,
			AuthIdentityID: cfg.ReviewAuthIdentityID, AuthSnapshot: cfg.ReviewAuthSnapshot,
			InstructionArtifacts: blobs,
			ConfigurationDigest:  reviewConfigurationDigest,
			CostOwner:            cfg.ReviewCostOwner, Now: utcNow,
			Credential: reviewCredential(cfg.ReviewProvider, credential.CredentialReader{
				Store:          st,
				ReadSetupToken: cfg.setupTokenVolumeReader(runtime, wardScratch),
				HostTokens:     hostTokens,
				Now:            utcNow,
				Logger:         logger,
			}.Read),
		}
		codexAccess = reviewerCodexAccess(cfg, st, reviewConfig)
		reviewSource, err = newWardedReviewSource(cfg, sourceConfig, claudeLifecycle)
		if err != nil {
			return nil, fmt.Errorf("compose %s review source: %w", cfg.ReviewProvider.HarnessClient, err)
		}
	}
	proveImage := func(runCtx context.Context, image domain.ImageRef, wait bool) error {
		return runClaudeConformance(runCtx, st, logger, transport, backend, cfg, conformanceLeaser, work, image, wait)
	}
	wardInUse := newWardUse(st, projectAuthoritySource(cfg), cfg.served(), logger)
	wardInUse.decideOff(ctx)
	startImage, startOverran, unreadable, err := startUnlessWardOff(ctx, wardInUse, cfg.RunConformance, liftDrain,
		func() (domain.ImageRef, bool, []LeftOutProject, error) {
			return startClaudeConformance(ctx, st, backend, cfg, started.tips, baseInputs, started.seeds(),
				liftThenProve(liftDrain, func(runCtx context.Context, image domain.ImageRef) error {
					return proveImage(runCtx, image, false)
				}), logger)
		})
	if err != nil {
		return nil, err
	}
	started = started.without(unreadable)
	cfg = started.cfg
	wardInUse.startServes(cfg.served())
	hostVerification, err := ComposeHostVerificationExecutor(
		ctx, st, cfg.HostVerification, cfg.RunConformance, logger, proveHostVerification)
	if err != nil {
		return nil, err
	}
	proofs := newCordonProofs(st, logger)
	trouble := newHostTrouble(st, logger)
	proofs.changed = trouble.changed
	cordonBackend, err := composeConfiguredCordon(ctx, proofs, cfg, transportSeeder{transport: transport})
	if err != nil {
		return nil, err
	}
	cordonRuns, err := cordon.RunsRoot(cfg.StateDir)
	if err != nil {
		return nil, err
	}
	gateConfig := cordonGateConfig{
		store: st,
		readToken: credential.CredentialReader{
			Store:          st,
			ReadSetupToken: cfg.setupTokenVolumeReader(runtime, wardScratch),
			HostTokens:     hostTokens,
			Now:            utcNow,
			Logger:         logger,
		}.Read,
		codexAccess: generalCodexWriterAccess(cfg, st, adapters),
		inputBlobs:  blobs,
		unattended:  cfg.OperatingMode == domain.ModeUnattended,
		scanRoot:    filepath.Join(cfg.StateDir, cordonScanDir), logger: logger,
		hostsChanged: trouble.changed,
	}
	named, err := composeNamedHosts(ctx, cfg, proofs, transportSeeder{transport: transport}, gateConfig, cordonRuns, logger)
	if err != nil {
		return nil, err
	}
	trouble.daemonLauncherBuild, trouble.launcherBuild = cfg.ExecutionHosts.LauncherBuild, named.otherBuild
	driverLifetime := ctx
	cordons := map[domain.ExecutionHostID]stage.CordonGate{}
	hostGates := map[domain.ExecutionHostID]*cordonGate{}
	var (
		gates      []*cordonGate
		daemonGate *cordonGate
		pressure   *hostPressureWatcher
	)
	if cordonBackend != nil {
		daemonGate = newCordonGate(cordonBackend.Backend, domain.DaemonHostID, proofs, gateConfig)
		cordons[domain.DaemonHostID] = daemonGate
		gates = append(gates, daemonGate)
		hostGates[domain.DaemonHostID] = daemonGate
		if pressure, err = startHostPressureWatcher(ctx, st, cordon.ReadMemoryPressure, logger); err != nil {
			return nil, errors.Join(err, named.Close(ctx))
		}
		byClass := func(
			warded exec.ReviewSource, role domain.RoleName, vendor domain.AgentVendor, digest domain.Digest,
		) (exec.ReviewSource, error) {
			if warded == nil {
				return nil, nil
			}
			launch, ok := cordonedReviewVendors[vendor]
			if !ok {
				return nil, fmt.Errorf("no cordoned review launch for vendor %q", vendor)
			}
			cordoned, err := newCordonedReviewSource(cordonedReviewConfig{
				vendor: launch, codexAccess: codexAccess, codexIdentity: cfg.ReviewAuthIdentityID,
				antigravity: newAntigravityReviews(st, utcNow),
				backend:     cordonBackend.Backend, journal: adapters.Journal, artifacts: blobs, inputBlobs: blobs,
				admit:     ReviewAdmission(st, agents.Tree, reviewRoles[role], utcNow),
				readToken: gateConfig.readToken,
				prove: func(ctx context.Context) error {
					return daemonGate.probe(ctx, domain.BackendCordonedHostProcess)
				},
				settle: func(ctx context.Context, failed error) error {
					return daemonGate.settle(ctx, domain.BackendCordonedHostProcess, failed)
				},
				configurationDigest: digest, now: utcNow,
				logger: logger.With("subsystem", "cordoned_review", "role", role),
			})
			if err != nil {
				return nil, err
			}
			return &reviewSourceByClass{warded: warded, cordoned: cordoned, admission: storedReviewAdmission(st)}, nil
		}
		if reviewSource, err = byClass(
			reviewSource, domain.RoleReviewer, cfg.ReviewProvider.Vendor, reviewConfigurationDigest,
		); err != nil {
			return nil, errors.Join(err, named.Close(ctx))
		}
		if shadowReviewSource, err = byClass(
			shadowReviewSource, domain.RoleShadowReviewer, ShadowReviewProvider().Vendor, shadowReviewDigests.Runtime,
		); err != nil {
			return nil, errors.Join(err, named.Close(ctx))
		}
	}
	if named != nil {
		for id, gate := range named.gates {
			cordons[id] = gate
			gates = append(gates, gate)
			hostGates[id] = gate
		}
	}
	cordonCloser := cordonGates{gates: gates, named: named, pressure: pressure, trouble: trouble}
	if len(gates) > 0 {
		driverLifetime = cordonDriverLifetime(ctx, cordonCloser.detach)
	}

	runningConfiguration := runningConfigurationDigestFor(backend, cordonBackend, named.hostConfiguration)
	var (
		proveHeldCordoned func(context.Context) (bool, error)
		cordonProofRetry  bool
		cordonCandidates  *cordonCandidateProver
	)
	if len(hostGates) > 0 {
		cordonProof := &CordonAdapterProof{
			Store: st,
			Selection: func(ctx context.Context) (*engine.AgentSelection, error) {
				return LoadAgentSelection(ctx, cfg)
			},
			Hosts: cordonProofHosts(hostGates, func(host domain.ExecutionHostID) domain.Digest {
				return runningConfiguration(host, domain.BackendCordonedHostProcess, "")
			}),
			ReadToken: gateConfig.readToken,
			StateDir:  cfg.StateDir, SeedRoot: cfg.SeedRoot,
			RequireProof: gateConfig.unattended,
			Logger:       logger.With("subsystem", "cordoned_adapter_conformance"),
		}
		proofBase := cfg.served()[0]
		cordonProof.Base = domain.BaseRevision{
			Repo: proofBase.Repo, RepositoryID: proofBase.RepositoryID, BaseRef: proofBase.BaseRef,
		}
		if cordonBackend != nil {
			cordonProof.Reviewer = cordonBackend.Backend
			cordonProof.CodexWriter = cordonBackend.Backend
			cordonProof.CodexWriterAccess = gateConfig.codexAccess
			cordonProof.Antigravity = newAntigravityReviews(st, utcNow)
			cordonProof.ProveAntigravity = cfg.ReviewProvider.Vendor == domain.AgentVendorAntigravity
		}
		if cordonBackend != nil && codexAccess != nil {
			cordonProof.CodexAccess = func(
				ctx context.Context, identity domain.AuthIdentityID, admitted credential.CodexAdmissionGeneration,
			) (runnerio.CodexAccessSnapshot, error) {
				if identity != cfg.ReviewAuthIdentityID {
					return runnerio.CodexAccessSnapshot{}, fmt.Errorf(
						"%w: the reviewer line runs identity %s, and the daemon delivers only %s's credential",
						runnerio.ErrInvalidCodexReviewSpec, identity, cfg.ReviewAuthIdentityID)
				}
				return codexAccess(ctx, cordonAdapterProofRunID, &admitted)
			}
		}
		if cordonBackend != nil {
			if cordonCandidates, err = newCordonCandidateProver(cfg, cordonProof, cordonBackend,
				proofs.Desktop(domain.DaemonHostID), transportSeeder{transport: transport}); err != nil {
				return nil, errors.Join(err, cordonCloser.Close(ctx))
			}
		}
		proveHeldCordoned = cordonProof.ProveHeld
		if cfg.RunConformance {
			if cordonProofRetry, err = cordonProof.ProveAtStart(ctx); err != nil {
				return nil, errors.Join(fmt.Errorf("run cordoned adapter conformance: %w", err), cordonCloser.Close(ctx))
			}
		} else if err := cordonProof.Recover(ctx); err != nil {
			return nil, errors.Join(fmt.Errorf("recover cordoned adapter conformance: %w", err), cordonCloser.Close(ctx))
		}
	}

	var follower *conformanceFollower
	driver, driverErr := claude.New(claude.Config{
		Lifetime:     driverLifetime,
		Dir:          filepath.Join(cfg.StateDir, "claude-driver"),
		SeedRoot:     cfg.SeedRoot,
		ExportRoot:   filepath.Join(cfg.StateDir, "ward-exports"),
		Gate:         backend,
		Seeder:       transportSeeder{transport: transport},
		Exports:      ExportRecorder{Store: st, usage: usage, logger: logger},
		ImportStarts: ExportRecorder{Store: st, usage: usage, logger: logger},
		Outcomes:     ExportRecorder{Store: st, usage: usage, logger: logger},
		Authority: admissionauth.Authority{
			Store: st, Blobs: blobs, Projects: projectAuthoritySource(cfg),
			CommitAuthors:                 commitAuthors,
			StartAuthors:                  admissionauth.NewCommitAuthorCache(),
			BackendConfigurationDigestFor: runningConfiguration,
		},
		Artifacts: artifactStore{blobs: blobs, store: st},
		Volumes:   adapters.Leaser,
		PreJob: func(ctx context.Context, id domain.InvocationID, image domain.ImageRef) error {
			if err := bindRigInvocationResources(cfg.StateDir, cfg.RigTokenFile, id); err != nil {
				return err
			}
			if cfg.OperatingMode == domain.ModeUnattended {
				if err := follower.use(image); err != nil {
					return err
				}
			}
			if err := backend.PreJob(ctx, string(image), ward.PreJobRunIDForInvocation(id)); err != nil {
				return err
			}
			releasePreJobContainer(ctx, runtime, wardConfig.ReleaseRuntimeResources, id, logger)
			return nil
		},
		Stall:         InvocationStallNotice(st, StallInterval(cfg.WriterStallInterval), time.Now),
		RecoveryStall: StageRecoveryNotice(st, time.Now),
		AdoptedRegistryHosts: func(ctx context.Context, repositoryID int64) ([]string, error) {
			var hosts []string
			err := st.Read(ctx, func(tx *store.ReadTx) error {
				var err error
				hosts, err = tx.AdoptedRegistryHosts(ctx, repositoryID)
				return err
			})
			return hosts, err
		},
		Preparation:    started.preparation,
		Now:            func() time.Time { return time.Now().UTC() },
		Logger:         logger,
		Cordons:        cordons,
		CordonRunsRoot: cordonRuns,
		HostLost:       hostLost(st),
		Providers: map[domain.HarnessClientKind]stage.Provider{
			domain.HarnessClientCodexCLI: codex.WriterProvider(),
		},
	})
	if driverErr != nil {
		return nil, errors.Join(fmt.Errorf("compose claude driver: %w", driverErr), cordonCloser.Close(ctx))
	}

	agents.AttemptBudget = backend.HandoffTimeout()
	writerPrompts := map[domain.RoleName]domain.Digest{
		domain.RoleSpecifier: specificationPromptPackage, domain.RoleImplementer: promptPackage,
		domain.RoleRemediator: remediationPromptPackage,
	}
	checkWriterRolesNow := func(ctx context.Context) *RoleAdmissionError {
		return checkWriterRolesOn(ctx, st, *agents, wardInUse.writerClass(), writerPrompts, utcNow())
	}
	selectionGate := newAgentSelectionGate(st, checkWriterRolesNow(ctx))
	selectionGate.check = checkWriterRolesNow
	agents.Gate = selectionGate.admit
	vendorInstructionsFor := map[domain.AgentVendor]engine.VendorInstructionConfig{
		domain.AgentVendorClaude: {
			Vendor:   domain.AgentVendorClaude,
			Delivery: domain.VendorInstructionDeliveryAppendFile,
			HostPath: cfg.VendorInstructions,
		},
	}
	if cfg.ReviewInstructions != "" {
		forbidden, err := codexForbiddenInstructionPaths(
			ctx, st, cfg.ReviewAuthSnapshot, cfg.ShadowReviewAuthSnapshot,
		)
		if err != nil {
			return nil, errors.Join(fmt.Errorf("resolve forbidden Codex instruction paths: %w", err), cordonCloser.Close(ctx))
		}
		vendorInstructionsFor[domain.AgentVendorCodex] = engine.VendorInstructionConfig{
			Vendor:             domain.AgentVendorCodex,
			Delivery:           domain.VendorInstructionDeliveryAppendFile,
			HostPath:           cfg.ReviewInstructions,
			ForbiddenHostPaths: forbidden,
		}
	}
	env := engine.AdmissionEnvironment{
		OperatingMode:             cfg.OperatingMode,
		CredentialMode:            domain.CredentialSubscriptionContained,
		EgressProfile:             domain.EgressProviderOnly,
		EnforceableEgressProfiles: wardEnforceableEgressProfiles(),
		ImageRef:                  cfg.defaultWardImage(),
		PromptPackageDigest:       promptPackage,
		ReviewConfigurationDigest: reviewConfigurationDigest,
		VendorInstructions:        vendorInstructionsFor[domain.AgentVendorClaude],
		VendorInstructionsFor:     vendorInstructionsFor,
		Agents:                    agents,
		InstanceSettingsRevision:  instanceSettingsRevision(cfg.SettingsRevisions),
	}
	follower = newConformanceFollower(followerConfig{
		Ledger: backend,
		Prove:  followerProve(proveImage),
		Retire: func(runCtx context.Context, image domain.ImageRef) error {
			return backend.RetireConformance(runCtx, string(image), StoreConformanceRecorder{Store: st, Host: domain.DaemonHostID})
		},
		ProveAdapter: func(runCtx context.Context, image domain.ImageRef) error {
			return runAdapterProofRetry(runCtx, st, logger, backend, cfg, conformanceLeaser, work, image)
		},
		ProveHeld: proveHeldCordoned,
		AfterProof: func(runCtx context.Context) {
			if err := selectionGate.recheck(runCtx, checkWriterRolesNow, utcNow()); err != nil {
				logger.Warn("recheck the writer roles after an adapter proof", "error", err)
			}
		},
		Ward:   wardInUse,
		Start:  startImage,
		Now:    time.Now,
		Logger: logger.With("subsystem", "writer_image_conformance"),
	})
	if startOverran || cordonProofRetry {
		follower.retryAdapterProof(startImage, startOverran)
	}
	var (
		selectImage     engine.ImageSelection
		bindImageUpkeep func(func(context.Context, int64) (*domain.ImageUpkeepHold, error))
		noImageRepos    = newRepositorySet(cfg.noImageRepositoryIDs())
	)
	if cfg.OperatingMode == domain.ModeUnattended && cfg.hasImageProject() {
		selector := &claudeImageSelector{
			store: st, backend: backend, base: baseInputs, follower: follower,
			agentBase: cfg.AgentBaseImage, noImageRepos: noImageRepos,
		}
		selectImage, bindImageUpkeep = selector.selectImage, selector.bindImageUpkeep
	}
	observeRefTip := refTipObserver(reconciler)
	composition := &ClaudeComposition{
		served: cfg, leftOut: started.leftOut, noImageRepos: noImageRepos, ward: wardInUse,
		work:       work,
		hostTokens: hostTokens,
		driver:     driver, Backend: backend, authority: authority,
		keystore: onboardAuth.keystore, rawJanitor: onboardAuth.janitor,
		hostVerification:       hostVerification,
		selectionGate:          selectionGate,
		FollowUpFiler:          posters.filer,
		IssueCommentDispatcher: posters.comments,
		ReviewReplier:          reviewReplier,
		HandBackLabels:         sweepers.handBackLabels,
		CheckReruns:            sweepers.checkReruns,
		issueReadTokens:        issueReadTokens,
		openIssues: publish.NewOpenIssueLister(
			issueReadTokens, &http.Client{Timeout: 30 * time.Second}, DefaultGitHubAPIBase),
		fetchTip:             fetchTip,
		observeRepositoryTip: observeRefTip,
		observePull: func(obsCtx context.Context, repo string, number int) (publish.PullObservation, error) {
			return reconciler.ReconcilePull(obsCtx, repo, number)
		},
		observeIssue: func(obsCtx context.Context, repo string, number int) (publish.IssueObservation, error) {
			return reconciler.ReconcileIssue(obsCtx, repo, number)
		},
		mergeBase: reconciler.MergeBase, handBackLabels: handBackLabelLookup(projectAuthoritySource(cfg)),
		observeLabelIssues: func(obsCtx context.Context, repo, label string) (publish.LabelIssuesObservation, error) {
			return reconciler.ReconcileLabelIssues(obsCtx, repo, label)
		},
		evictLabelIssues: reconciler.EvictLabelIssues,
		observeReview: func(obsCtx context.Context, repo string, number int) (publish.PullReviewObservation, error) {
			return reconciler.ReconcilePullReviewActivity(obsCtx, repo, number)
		},
		reviewInvalidate: reconciler.EvictPullReviewActivity,
		observeCheck:     reconciler.ReconcileRequiredCheck,
		readJobLog:       reconciler.ReadJobLogTail,
		appBotIdentity:   commitAuthors,
		evictConcluded: func(binding domain.ReadyItemPRBinding, boundIssue *int) {
			reconciler.EvictRef(binding.Repo, binding.BaseRef)
			reconciler.EvictPull(binding.Repo, binding.PRNumber)
			reconciler.EvictPullReviewActivity(binding.Repo, binding.PRNumber)
			reconciler.EvictRequiredCheck(binding.Repo)
			if boundIssue != nil {
				reconciler.EvictIssue(binding.Repo, *boundIssue)
			}
		},
		publicationTransport: publicationTransport,
		publisher:            publisher, reviewSource: reviewSource, shadowReviewSource: shadowReviewSource,
		reviewLive:      newReviewLiveTranscripts(logger),
		reviewAdmission: ReviewAdmitter(st, *agents, reviewRoles),
		reviewRecovery: func(recoveryCtx context.Context) error {
			err := reviewRecovery.Reconcile(recoveryCtx)
			if claudeReviewRecovery != nil {
				err = errors.Join(err, claudeReviewRecovery(recoveryCtx))
			}
			return err
		},
		ReviewConfigurationDigest: reviewConfigurationDigest, ContainerBin: cfg.ContainerBin,
		wardScratch:                     wardScratch,
		shadowReviewConfigurationDigest: shadowReviewDigests.Runtime,
		shadowReviewRate:                cfg.ShadowReviewRate,
		reviewHostInstructions:          reviewHostInstructions,
		env:                             env,
		specificationPromptPackage:      specificationPromptPackage,
		remediationPromptPackage:        remediationPromptPackage,
		derive:                          claudeAdmissionDerivation(st),
		projectAuthority:                projectAuthoritySource(cfg),
		selectImage:                     selectImage,
		bindImageUpkeep:                 bindImageUpkeep,
		runConformance: func(runCtx context.Context) error {
			return errors.Join(follower.runScheduled(runCtx), proofs.RunScheduled(runCtx))
		},
		cordon: cordonBackend, cordonCandidates: cordonCandidates, hostConfiguration: named.hostConfiguration, namedHosts: named.ids(),
		cordonGates: hostGates,
		Closer:      sessionGroup{cordonCloser, follower, baseInputs, driver, janitor},
		janitor:     janitor,
	}
	if cfg.OperatingMode == domain.ModeUnattended && cfg.ProjectID != "" {
		composition.readiness = composeProjectReadiness(st, cfg, reviewConfigurationDigest, projectReadinessGitHub{
			observeTip: observeRefTip, fetchTip: fetchTip, appBotIdentity: commitAuthors,
			baseInputs: readinessBaseInputs(cfg, baseInputs, fetchTip),
		}, utcNow)
	}
	trouble.start(ctx)
	return composition, nil
}

func runningConfigurationDigestFor(
	wardBackend *ward.Backend, cordon *ComposedCordon, configuration engine.HostConfiguration,
) func(domain.ExecutionHostID, domain.RunnerBackendClass, string) domain.Digest {
	return func(host domain.ExecutionHostID, class domain.RunnerBackendClass, image string) domain.Digest {
		onDaemonHost := host == domain.DaemonHostID
		switch class {
		case domain.BackendFreshVMReadOnlyVolumeHandoff:
			if onDaemonHost {
				return wardBackend.ConfigurationDigestFor(image)
			}
		case domain.BackendCordonedHostProcess:
			if onDaemonHost {
				return cordon.ConfigurationDigest()
			}
			return configuration(host, class)
		case domain.BackendUncordonedSimulatorHostProcess, domain.BackendUncordonedDesktopHostProcess,
			domain.BackendUncordonedSimulatorDesktopHostProcess:
			return configuration(host, class)
		case domain.BackendCredentialFreeHostVerification:
		}
		return ""
	}
}

type startupProofs interface {
	proofRestorer
	ProvenImages() []string
}

func liftThenProve(
	lift func(context.Context) error, prove func(context.Context, domain.ImageRef) error,
) func(context.Context, domain.ImageRef) error {
	return func(ctx context.Context, image domain.ImageRef) error {
		if err := lift(ctx); err != nil {
			return err
		}
		return prove(ctx, image)
	}
}

func startUnlessWardOff(
	ctx context.Context, ward *wardUse, runConformance bool, lift func(context.Context) error,
	start func() (domain.ImageRef, bool, []LeftOutProject, error),
) (startImage domain.ImageRef, overran bool, leftOut []LeftOutProject, err error) {
	if !ward.isOff() {
		return start()
	}
	if runConformance {
		return "", false, nil, lift(ctx)
	}
	return "", false, nil, nil
}

func startClaudeConformance(
	ctx context.Context, st *store.Store, backend startupProofs, cfg ClaudeDriverConfig,
	tips map[int64]domain.BaseRevision, base *baseInputsMemo, seeds map[int64]domain.ImageRef,
	prove func(context.Context, domain.ImageRef) error, logger *slog.Logger,
) (startImage domain.ImageRef, overran bool, leftOut []LeftOutProject, err error) {
	startImage = cfg.defaultWardImage()
	if cfg.OperatingMode == domain.ModeUnattended && cfg.hasImageProject() {
		type recordedImages struct {
			pointed     domain.ProjectImage
			havePointer bool
			images      []domain.ProjectImage
		}
		recorded := map[int64]recordedImages{}
		var candidates []domain.ImageRef
		if cfg.hasNoImageProject() && cfg.AgentBaseImage != "" {
			candidates = append(candidates, cfg.AgentBaseImage)
		}
		if err := st.Read(ctx, func(tx *store.ReadTx) error {
			for _, repository := range cfg.imageServedRepositories() {
				var (
					read recordedImages
					err  error
				)
				_, read.pointed, read.havePointer, err = tx.GetAdmittedImagePointer(
					ctx, repository.RepositoryID, domain.HarnessClientClaudeCode)
				if err != nil {
					return err
				}
				if read.images, err = tx.ListProjectImages(ctx, repository.RepositoryID); err != nil {
					return err
				}
				if read.havePointer {
					candidates = append(candidates, read.pointed.ImageRef)
				}
				for _, image := range read.images {
					candidates = append(candidates, image.ImageRef)
				}
				recorded[repository.RepositoryID] = read
			}
			return nil
		}); err != nil {
			return "", false, nil, fmt.Errorf("read admitted images: %w", err)
		}
		restored, err := restoreRecordedProofs(ctx, st, backend, candidates)
		if err != nil {
			return "", false, nil, fmt.Errorf("restore ward backend conformance: %w", err)
		}
		picked := false
		leaveOut := func(repository ServedProject, reason func(ServedProject) LeftOutProject) {
			for _, project := range cfg.served() {
				if project.RepositoryID == repository.RepositoryID {
					leftOut = append(leftOut, reason(project))
				}
			}
		}
		for _, repository := range cfg.imageServedRepositories() {
			tipSHA, read := tips[repository.RepositoryID].BaseSHA, recorded[repository.RepositoryID]
			if read.havePointer && read.pointed.Repository != repository.Repo {
				leaveOut(repository, func(project ServedProject) LeftOutProject {
					return leftOutForPointer(project, read.pointed.Repository)
				})
				continue
			}
			if picked {
				continue
			}
			startImage = seeds[repository.RepositoryID]
			if read.havePointer {
				startImage = read.pointed.ImageRef
				selected, found, err := SelectAmongRecordedImages(read.pointed, read.images, repository.Repo, tipSHA, restored,
					func(layout domain.ProjectImageInputLayout) (domain.ProjectImageBaseInputs, error) {
						return base.read(ctx, repository.RepositoryID, tipSHA, layout)
					})
				if errors.Is(err, exec.ErrInputUnavailable) && ctx.Err() == nil {
					leaveOut(repository, func(project ServedProject) LeftOutProject { return leftOutForBase(project, err) })
					continue
				}
				if err != nil {
					return "", false, nil, err
				}
				if found {
					startImage = selected.ImageRef
				}
				if !found {
					logger.Warn("no admitted project image serves the observed tip; writer attempts hold until one does",
						"repository", repository.Repo, "tip_sha", tipSHA, "pointer_image_ref", read.pointed.ImageRef)
				}
			}
			picked = true
		}
		if !picked && cfg.hasNoImageProject() && cfg.AgentBaseImage != "" {
			startImage = cfg.AgentBaseImage
			picked = true
		}
		if !picked {
			return "", false, nil, leftOutErrors(leftOut)
		}
		logger.Info("ward writer start image", "image", startImage, "restored", restored)
	} else if _, err := restoreRecordedProofs(ctx, st, backend, []domain.ImageRef{startImage}); err != nil {
		return "", false, nil, fmt.Errorf("restore ward backend conformance: %w", err)
	}
	if cfg.RunConformance {
		proveErr := prove(ctx, startImage)
		switch {
		case adapterProofRetryable(proveErr):
			logger.Warn("the start's adapter proof ran out its budget; the daemon starts and retries it after a backoff",
				"image", startImage, "error", proveErr)
			overran = true
		case proveErr != nil:
			return "", false, nil, fmt.Errorf("run ward conformance: %w", proveErr)
		}
	} else if cfg.OperatingMode == domain.ModeUnattended && len(backend.ProvenImages()) == 0 {
		return "", false, nil, fmt.Errorf("restore production backend conformance: %w", errBackendConformanceUnavailable)
	}
	return startImage, overran, leftOut, nil
}

type codexAccessFunc func(context.Context, domain.RunID, *credential.CodexAdmissionGeneration) (runnerio.CodexAccessSnapshot, error)

func routedReviewerConfig(
	cfg ClaudeDriverConfig, egress []string, adapters *wardstore.Adapters,
	volumeLeaser ward.CodexReviewVolumeLifecycleLeaser,
) ward.CodexReviewConfig {
	return RoutedReviewConfig(cfg.ReviewProvider, ward.CodexReviewConfig{
		InputRoot: cfg.ReviewInputRoot, WorkspaceTarget: "/workspace/project",
		ProviderEndpoints: egress, ApprovedImage: cfg.ReviewImage,
		ObserverImage: cfg.ExporterImage, Model: cfg.ReviewModel,
		ReasoningEffort: cfg.ReviewReasoningEffort,
		AuthStoreLeaser: adapters.Leaser, AuthState: adapters.AuthState,
		AuthRefresher: routedCodexAuthRefresher(cfg.ReviewProvider),
		Now:           func() time.Time { return time.Now().UTC() }, Journal: adapters.Journal,
		VolumeLifecycleLeaser: volumeLeaser,
	})
}

func generalCodexWriterAccess(cfg ClaudeDriverConfig, st *store.Store, adapters *wardstore.Adapters) codexWriterAccessFunc {
	if cfg.ReviewInputRoot == "" {
		return nil
	}
	reader := credential.CodexAccessReader{Store: st, Auth: credential.CodexAuthConfig{
		InputRoot:                   cfg.ReviewInputRoot,
		AccessTokenLifetimeFloor:    time.Hour,
		AccessTokenRefreshThreshold: 2 * time.Hour,
		AuthStoreLeaser:             adapters.Leaser,
		AuthRefresher:               credential.NewCodexAuthHTTPRefresher(),
		AuthState:                   adapters.AuthState,
		Now:                         func() time.Time { return time.Now().UTC() },
		ReleaseTimeout:              codexAccessReleaseTimeout,
	}}
	return func(
		ctx context.Context, runID domain.RunID, identity domain.AuthIdentityID, snapshotPath string,
		admitted *credential.CodexAdmissionGeneration,
	) (runnerio.CodexAccessSnapshot, error) {
		if snapshotPath == "" {
			if admitted == nil {
				return runnerio.CodexAccessSnapshot{}, fmt.Errorf(
					"%w: Codex writer access snapshot needs an admitted enrollment generation",
					runnerio.ErrInvalidCodexReviewSpec)
			}
			var gen domain.EnrollmentGeneration
			if err := st.Read(ctx, func(tx *store.ReadTx) error {
				var err error
				gen, err = tx.CurrentEnrollmentGeneration(ctx, admitted.EnrollmentID)
				return err
			}); err != nil {
				return runnerio.CodexAccessSnapshot{}, fmt.Errorf("read Codex writer enrollment generation %s: %w",
					admitted.EnrollmentID, err)
			}
			if gen.Ordinal != admitted.Generation {
				return runnerio.CodexAccessSnapshot{}, fmt.Errorf(
					"%w: enrollment %s generation %d is no longer current (%d)",
					runnerio.ErrInvalidCodexReviewSpec, admitted.EnrollmentID, admitted.Generation, gen.Ordinal)
			}
			snapshotPath = gen.AuthStoreVolume
		}
		return reader.Snapshot(ctx, credential.CodexAccessRequest{
			Launch: credential.CodexAuthLaunch{
				WorkflowRunID:  runID,
				AuthMode:       runnerio.CodexAuthSubscription,
				AuthIdentityID: identity,
				AuthSnapshot:   snapshotPath,
			},
			Admission: admitted,
		})
	}
}

func codexForbiddenInstructionPaths(
	ctx context.Context, st *store.Store, base ...string,
) ([]string, error) {
	paths := make([]string, 0, len(base))
	add := func(p string) {
		if p != "" && !slices.Contains(paths, p) {
			paths = append(paths, p)
		}
	}
	for _, p := range base {
		add(p)
	}
	if st == nil {
		return paths, nil
	}
	err := st.Read(ctx, func(tx *store.ReadTx) error {
		identities, err := tx.ListAuthIdentities(ctx)
		if err != nil {
			return err
		}
		for _, identity := range identities {
			if !identity.Enabled {
				continue
			}
			enrollments, err := tx.ListClientEnrollments(ctx, identity.ID)
			if err != nil {
				return err
			}
			for _, enrollment := range enrollments {
				if enrollment.HarnessClient != domain.HarnessClientCodexCLI ||
					enrollment.AuthMethod != domain.AuthMethodOAuth {
					continue
				}
				gen, err := tx.CurrentEnrollmentGenerationOn(ctx, enrollment.ID, domain.DaemonHostID)
				if errors.Is(err, store.ErrNotFound) {
					continue
				}
				if err != nil {
					return err
				}
				if filepath.IsAbs(gen.AuthStoreVolume) {
					add(gen.AuthStoreVolume)
				}
			}
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("read Codex credential paths for instruction isolation: %w", err)
	}
	return paths, nil
}

func reviewerCodexAccess(cfg ClaudeDriverConfig, st *store.Store, reviewConfig ward.CodexReviewConfig) codexAccessFunc {
	if cfg.ReviewProvider.Vendor != domain.AgentVendorCodex {
		return nil
	}
	reader := credential.CodexAccessReader{Store: st, Auth: credential.CodexAuthConfig{
		InputRoot:                   reviewConfig.InputRoot,
		AccessTokenLifetimeFloor:    reviewConfig.AccessTokenLifetimeFloor,
		AccessTokenRefreshThreshold: reviewConfig.AccessTokenRefreshThreshold,
		AuthStoreLeaser:             reviewConfig.AuthStoreLeaser,
		AuthRefresher:               reviewConfig.AuthRefresher,
		AuthState:                   reviewConfig.AuthState,
		Now:                         reviewConfig.Now,
		ReleaseTimeout:              codexAccessReleaseTimeout,
	}}
	return func(
		ctx context.Context, runID domain.RunID, admitted *credential.CodexAdmissionGeneration,
	) (runnerio.CodexAccessSnapshot, error) {
		return reader.Snapshot(ctx, credential.CodexAccessRequest{
			Launch: credential.CodexAuthLaunch{
				WorkflowRunID: runID, AuthMode: cfg.ReviewAuthMode,
				AuthIdentityID: cfg.ReviewAuthIdentityID, AuthSnapshot: cfg.ReviewAuthSnapshot,
			},
			Admission: admitted,
		})
	}
}

const codexAccessReleaseTimeout = 2 * time.Minute

func routedCodexAuthRefresher(provider ward.RoutedReviewProvider) ward.CodexAuthRefresher {
	if provider.Vendor != domain.AgentVendorCodex {
		return nil
	}
	return credential.NewCodexAuthHTTPRefresher()
}

func newWardedReviewSource(
	cfg ClaudeDriverConfig, sourceConfig ward.CodexReviewSourceConfig,
	claudeLifecycle *ward.CodexReviewLifecycle,
) (exec.ReviewSource, error) {
	provider := cfg.ReviewProvider
	sourceConfig.Admit = refuseWardReviewLaunch
	switch provider.Vendor {
	case domain.AgentVendorCodex:
		if NativeCodexReviewer(cfg) {
			return noWardedReview{harness: provider.HarnessClient, intents: sourceConfig.Journal}, nil
		}
		return ward.NewCodexReviewSource(sourceConfig)
	case domain.AgentVendorClaude:
		sourceConfig.Lifecycle = claudeLifecycle
		return ward.NewClaudeReviewSource(sourceConfig)
	case domain.AgentVendorAntigravity:
		return noWardedReview{harness: provider.HarnessClient, intents: sourceConfig.Journal}, nil
	}
	return nil, fmt.Errorf("no routed review provider for vendor %q", provider.Vendor)
}

func requireApprovedReviewConfiguration(
	ctx context.Context, st *store.Store, cfg ClaudeDriverConfig,
) (domain.Digest, error) {
	if cfg.OperatingMode != domain.ModeUnattended {
		return "", nil
	}
	digest, err := ClaudeReviewConfigurationDigest(cfg)
	if err != nil {
		return "", err
	}
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		profiles, err := tx.InspectLatestTrustProfiles(ctx)
		if err != nil {
			return err
		}
		if err := requireServedTrustProfile(cfg, profiles, domain.ErrReviewConfigurationUnapproved); err != nil {
			return err
		}
		return tx.RequireReviewConfigurationApproved(ctx, digest)
	}); err != nil {
		return "", fmt.Errorf("require approved review configuration: %w", err)
	}
	return digest, nil
}

func requireServedTrustProfile(
	cfg ClaudeDriverConfig, profiles []store.CurrentTrustProfileInspection, unapproved error,
) error {
	matched, mismatched := false, false
	for _, repository := range cfg.servedRepositories() {
		for _, current := range profiles {
			switch {
			case current.Repo != repository.Repo:
			case current.ReconstructionError != nil:
				return errors.Join(current.ReconstructionError, domain.ErrRepositoryIdentityMismatch)
			case current.Profile.RepositoryID != repository.RepositoryID:
				mismatched = true
			default:
				matched = true
			}
		}
	}
	switch {
	case matched:
		return nil
	case mismatched:
		return domain.ErrRepositoryIdentityMismatch
	default:
		return fmt.Errorf("no served repository has an active trust profile: %w", unapproved)
	}
}

func ClaudeReviewConfigurationDigest(cfg ClaudeDriverConfig) (domain.Digest, error) {
	provider := cfg.ReviewProvider
	if provider.Vendor == domain.AgentVendorAntigravity {
		return antigravityReviewConfigurationDigest(cfg)
	}
	if provider.Vendor == domain.AgentVendorCodex && NativeCodexReviewer(cfg) {
		return codexReviewConfigurationDigest(cfg)
	}
	digest, err := provider.ConfigurationDigest(RoutedReviewConfig(provider, ward.CodexReviewConfig{
		InputRoot: cfg.ReviewInputRoot, WorkspaceTarget: "/workspace/project",
		ProviderEndpoints: RoutedReviewEndpoints(provider, cfg.ReviewAuthMode), ApprovedImage: cfg.ReviewImage,
		ObserverImage: cfg.ExporterImage, Model: cfg.ReviewModel,
		ReasoningEffort: cfg.ReviewReasoningEffort,
	}), cfg.ReviewWorkspaceSizeMB, cfg.ReviewAuthMode, cfg.ReviewAuthIdentityID, cfg.ReviewCostOwner)
	if err != nil {
		return "", fmt.Errorf("digest %s review configuration: %w", provider.HarnessClient, err)
	}
	return digest, nil
}

func requireApprovedShadowReviewConfiguration(
	ctx context.Context, st *store.Store, cfg ClaudeDriverConfig,
) (shadowReviewDigests, error) {
	if cfg.OperatingMode != domain.ModeUnattended || cfg.ShadowReviewImage == "" {
		return shadowReviewDigests{}, nil
	}
	digests, err := ShadowReviewConfigurationDigests(cfg)
	if err != nil {
		return shadowReviewDigests{}, err
	}
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		profiles, err := tx.InspectLatestTrustProfiles(ctx)
		if err != nil {
			return err
		}
		if err := requireServedTrustProfile(cfg, profiles, domain.ErrShadowReviewConfigUnapproved); err != nil {
			return err
		}
		return tx.RequireShadowReviewConfigurationApproved(
			ctx, domain.ShadowReviewClaudeLocal, digests.Approval,
		)
	}); err != nil {
		return shadowReviewDigests{}, fmt.Errorf(
			"require approved Claude shadow review configuration: %w", err,
		)
	}
	return digests, nil
}

type shadowReviewDigests struct {
	Runtime  domain.Digest
	Approval domain.Digest
}

const shadowReviewCompositionDigestVersion = "freeside-shadow-review-composition/v1"

func ShadowReviewConfigurationDigests(cfg ClaudeDriverConfig) (shadowReviewDigests, error) {
	runtimeDigest, err := ward.ClaudeReviewConfigurationDigest(ward.CodexReviewConfig{
		InputRoot: cfg.ReviewInputRoot, WorkspaceTarget: "/workspace/project",
		ProviderEndpoints: []string{"api.anthropic.com:443"},
		ApprovedImage:     cfg.ShadowReviewImage, ObserverImage: cfg.ExporterImage,
		Model: cfg.ShadowReviewModel, ReasoningEffort: cfg.ShadowReviewReasoningEffort,
	}, cfg.ShadowReviewWorkspaceSizeMB, runnerio.CodexAuthSetupToken,
		cfg.ShadowReviewAuthIdentityID, cfg.ShadowReviewCostOwner)
	if err != nil {
		return shadowReviewDigests{}, fmt.Errorf(
			"digest Claude shadow review runtime configuration: %w", err,
		)
	}
	approvalDigest, err := ShadowReviewCompositionDigest(runtimeDigest, cfg.ShadowReviewRate)
	if err != nil {
		return shadowReviewDigests{}, err
	}
	return shadowReviewDigests{Runtime: runtimeDigest, Approval: approvalDigest}, nil
}

func ShadowReviewCompositionDigest(runtimeDigest domain.Digest, rate float64) (domain.Digest, error) {
	if !contentaddr.Valid(string(runtimeDigest)) || math.IsNaN(rate) || math.IsInf(rate, 0) ||
		rate < 0 || rate > 1 {
		return "", errors.New("invalid Claude shadow review composition")
	}
	if rate == 0 {
		rate = 0
	}
	body, err := json.Marshal(struct {
		Version       string        `json:"version"`
		RuntimeDigest domain.Digest `json:"runtime_digest"`
		Rate          float64       `json:"rate"`
	}{shadowReviewCompositionDigestVersion, runtimeDigest, rate})
	if err != nil {
		return "", fmt.Errorf("encode Claude shadow review composition: %w", err)
	}
	return domain.Digest(contentaddr.Sum(body)), nil
}

func bindRigInvocationResources(
	stateRoot, tokenFile string, invocationID domain.InvocationID,
) error {
	resources := ward.RuntimeResourceNamesFor(claude.RunIDFor(invocationID))
	resources.Containers = append(
		resources.Containers, ward.PreJobContainerNameForInvocation(invocationID),
	)
	return BindRigRuntimeResources(stateRoot, tokenFile, resources)
}

func releasePreJobContainer(
	ctx context.Context, runtime ward.Runtime, release ward.RuntimeResourceReleaser,
	id domain.InvocationID, logger *slog.Logger,
) {
	if err := ward.ReleaseAbsentRuntimeResources(ctx, runtime, release, ward.RuntimeResourceNames{
		Containers: []string{ward.PreJobContainerNameForInvocation(id)},
	}); err != nil && logger != nil {
		logger.Warn("rig pre-job container name stays bound after a failed release",
			"invocation", string(id), "error", err)
	}
}

func ProductionRigRuntimeReleaser(
	stateRoot, tokenFile string,
) ward.RuntimeResourceReleaser {
	if tokenFile == "" {
		return nil
	}
	return func(_ context.Context, resources ward.RuntimeResourceNames) error {
		token, err := ReadRigToken(tokenFile)
		if err != nil {
			return fmt.Errorf("read production rig token: %w", err)
		}
		if _, err := daemonlock.UnbindRigRuntimeResources(
			stateRoot, token, resources.Containers, resources.Volumes, resources.Networks,
		); err != nil {
			return fmt.Errorf("release production rig runtime resources: %w", err)
		}
		return nil
	}
}

func ProductionRigRuntimeAuthorizer(
	stateRoot, tokenFile string,
) ward.RuntimeResourceAuthorizer {
	if tokenFile == "" {
		return nil
	}
	return func(_ context.Context, resources ward.RuntimeResourceNames) error {
		return BindRigRuntimeResources(stateRoot, tokenFile, resources)
	}
}

func BindRigRuntimeResources(
	stateRoot, tokenFile string, resources ward.RuntimeResourceNames,
) error {
	if tokenFile == "" {
		return nil
	}
	token, err := ReadRigToken(tokenFile)
	if err != nil {
		return fmt.Errorf("read production rig token: %w", err)
	}
	if _, err := daemonlock.BindRigRuntimeResources(
		stateRoot, token, resources.Containers, resources.Volumes, resources.Networks,
	); err != nil {
		return fmt.Errorf("bind production rig runtime resources: %w", err)
	}
	return nil
}

type StoreConformanceRecorder struct {
	Store *store.Store
	Host  domain.ExecutionHostID
}

func (r StoreConformanceRecorder) RecordBackendConformance(
	ctx context.Context, record domain.BackendConformance,
) error {
	return r.Store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		_, err := tx.RecordBackendConformance(ctx, r.Host, record)
		return err
	})
}

func runClaudeConformance(
	ctx context.Context,
	st *store.Store,
	logger *slog.Logger,
	transport *publish.Transport,
	backend *ward.Backend,
	cfg ClaudeDriverConfig,
	leaser *AdapterConformanceLeaser,
	work daemonWorkRunner,
	image domain.ImageRef,
	wait bool,
) error {
	if backend != nil {
		if err := recoverAdapterConformance(ctx, st, backend, cfg, leaser); err != nil {
			return err
		}
	}
	var nonce, registryNonce [8]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return fmt.Errorf("mint conformance run identity: %w", err)
	}
	if _, err := rand.Read(registryNonce[:]); err != nil {
		return fmt.Errorf("mint conformance registry run identity: %w", err)
	}
	runID := "conf-" + hex.EncodeToString(nonce[:])
	registryRunID := "conf-" + hex.EncodeToString(registryNonce[:])
	if err := BindRigRuntimeResources(
		cfg.StateDir, cfg.RigTokenFile,
		ward.FullConformanceRuntimeResourceNamesFor(runID, registryRunID),
	); err != nil {
		return fmt.Errorf("bind production rig conformance resources: %w", err)
	}
	if err := os.MkdirAll(cfg.SeedRoot, 0o700); err != nil {
		return fmt.Errorf("create conformance seed root: %w", err)
	}
	seedDir := filepath.Join(cfg.SeedRoot, "."+runID)
	if _, err := os.Stat(seedDir); err == nil {
		return fmt.Errorf("conformance seed path unexpectedly exists")
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("inspect conformance seed path: %w", err)
	}
	defer func() { _ = os.RemoveAll(seedDir) }()
	base, err := conformanceBase(ctx, st, cfg, image)
	if err != nil {
		return fmt.Errorf("conformance base: %w", err)
	}
	if err := (transportSeeder{transport: transport}).FetchBaseWorktree(
		ctx, base.Repo, base.BaseRef, base.BaseSHA, seedDir,
	); err != nil {
		return fmt.Errorf("fetch exact conformance base: %w", err)
	}
	id, err := engine.NewDaemonWorkID("proof-pass")
	if err != nil {
		return err
	}
	return work.run(ctx, domain.RestartBlockerProofPass, engine.DaemonWork{
		Kind: domain.ReservationProofPass, ID: id, Size: proofPassSize, VMs: proofPassVMs,
	}, wait, func(ctx context.Context) error {
		return runReservedConformance(ctx, st, logger, backend, cfg, leaser, image, base, runID, registryRunID, nonce, seedDir)
	})
}

func runAdapterProofRetry(
	ctx context.Context, st *store.Store, logger *slog.Logger, backend *ward.Backend, cfg ClaudeDriverConfig,
	leaser *AdapterConformanceLeaser, work daemonWorkRunner, image domain.ImageRef,
) error {
	if err := recoverAdapterConformance(ctx, st, backend, cfg, leaser); err != nil {
		return err
	}
	base, err := conformanceBase(ctx, st, cfg, image)
	if err != nil {
		return fmt.Errorf("adapter proof base: %w", err)
	}
	id, err := engine.NewDaemonWorkID("proof-pass")
	if err != nil {
		return err
	}
	return work.run(ctx, domain.RestartBlockerProofPass, engine.DaemonWork{
		Kind: domain.ReservationProofPass, ID: id, Size: proofPassSize, VMs: proofPassVMs,
	}, true, func(ctx context.Context) error {
		return proveClaudeAdapter(ctx, st, logger, backend, cfg, image, base, leaser)
	})
}

func conformanceSuiteFixture(
	image domain.ImageRef, base domain.BaseRevision, runID, registryRunID string, nonce [8]byte, seedDir string,
) ward.SuiteFixture {
	return ward.SuiteFixture{ //nolint:gosec // G101: fixture carries an inert synthetic marker, never a credential
		AgentImage:       string(image),
		CredentialTarget: "/var/lib/freeside/conformance-token",
		CredentialMarker: "FREESIDE_CONF_" + strings.ToUpper(hex.EncodeToString(nonce[:])),
		RunID:            runID,
		RegistryRunID:    registryRunID,
		WorkspaceSizeMB:  claude.WorkspaceSizeMB,
		Seed: runnerio.WorkspaceSeed{
			Mode:      runnerio.SeedBaseCheckout,
			SourceDir: seedDir,
			Base:      base,
		},
	}
}

func runReservedConformance(
	ctx context.Context, st *store.Store, logger *slog.Logger, backend *ward.Backend, cfg ClaudeDriverConfig,
	leaser *AdapterConformanceLeaser, image domain.ImageRef, base domain.BaseRevision,
	runID, registryRunID string, nonce [8]byte, seedDir string,
) error {
	suite, err := ward.NewSuite(
		backend, conformanceSuiteFixture(image, base, runID, registryRunID, nonce, seedDir),
		ward.WithConformanceRecorder(StoreConformanceRecorder{Store: st, Host: domain.DaemonHostID}),
	)
	if err != nil {
		return err
	}
	if err := suite.Full(ctx); err != nil {
		return err
	}
	return proveClaudeAdapter(ctx, st, logger, backend, cfg, image, base, leaser)
}

func claudeAdmissionDerivation(st *store.Store) engine.AdmissionDerivation {
	return func(ctx context.Context, id domain.InvocationID, project engine.ProjectAuthority) (string, domain.BaseRevision, error) {
		tip, err := storedRepositoryTip(ctx, st, project.Repo, project.RepositoryID, project.BaseRef)
		if err != nil {
			return "", domain.BaseRevision{}, err
		}
		return claude.WorkspaceFor(id), tip, nil
	}
}

func bindStartupProject(ctx context.Context, st *store.Store, served ServedProject) error {
	if served.ProjectID == "" {
		return nil
	}
	project, err := domain.NewProject(served.ProjectID, served.Repo, served.RepositoryID)
	if err != nil {
		return fmt.Errorf("bind project %q to %s: %w", served.ProjectID, served.Repo, err)
	}
	if err := st.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.RegisterProject(ctx, project)
	}); err != nil {
		return fmt.Errorf("bind project %q to %s (repository %d): %w",
			served.ProjectID, served.Repo, served.RepositoryID, err)
	}
	return nil
}

func startupRepositoryTip(
	ctx context.Context, st *store.Store, served ServedProject,
	observe func(ctx context.Context, repo, branch string) (string, error), now time.Time, logger *slog.Logger,
) (domain.BaseRevision, error) {
	sha, err := observe(ctx, served.Repo, served.BaseRef)
	if err != nil {
		stored, storedErr := storedRepositoryTip(ctx, st, served.Repo, served.RepositoryID, served.BaseRef)
		if storedErr != nil {
			return domain.BaseRevision{}, errors.Join(
				fmt.Errorf("read the tip of %s@%s: %w", served.Repo, served.BaseRef, err), storedErr)
		}
		logger.Warn("could not read the tip at start; starting at the stored tip until the tip watch reads it",
			"repo", served.Repo, "branch", served.BaseRef, "tip_sha", stored.BaseSHA, "error", err)
		return stored, nil
	}
	watch := repositoryTipWatch{Repo: served.Repo, RepositoryID: served.RepositoryID, Branch: served.BaseRef}
	if err := st.WriteInternal(ctx, func(tx *store.InternalTx) error {
		_, err := recordRepositoryTip(ctx, tx, watch, sha, now)
		return err
	}); err != nil {
		return domain.BaseRevision{}, fmt.Errorf("record the tip of %s@%s: %w", served.Repo, served.BaseRef, err)
	}
	return domain.BaseRevision{Repo: served.Repo, RepositoryID: served.RepositoryID, BaseRef: served.BaseRef, BaseSHA: sha}, nil
}

func instanceSettingsRevision(revisions *domain.SettingsRevisions) int {
	if revisions == nil {
		return 0
	}
	return revisions.Instance
}

func conformanceBase(
	ctx context.Context, st *store.Store, cfg ClaudeDriverConfig, image domain.ImageRef,
) (domain.BaseRevision, error) {
	var (
		recorded    domain.ProjectImage
		served      = cfg.served()[0]
		isServed    = true
		isRecorded  bool
		observation domain.RepositoryTipObservation
		found       bool
	)
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		if recorded, isRecorded, err = tx.GetProjectImageByRef(ctx, image); err != nil || !isRecorded {
			return err
		}
		if served, isServed = cfg.servedRepository(recorded.RepositoryID); isServed {
			return nil
		}
		observation, found, err = tx.GetRepositoryTipObservation(ctx, recorded.RepositoryID)
		return err
	}); err != nil {
		return domain.BaseRevision{}, fmt.Errorf("read the image's repository tip: %w", err)
	}
	if isServed {
		return storedRepositoryTip(ctx, st, served.Repo, served.RepositoryID, served.BaseRef)
	}
	if !found {
		return domain.BaseRevision{}, fmt.Errorf("no observed tip of %s, the repository image %s was built for: %w",
			recorded.Repository, image, exec.ErrInputUnavailable)
	}
	if observation.Repository != recorded.Repository {
		return domain.BaseRevision{}, fmt.Errorf("the observed tip of repository %d is on %s, not %s, which image %s was built for: %w",
			recorded.RepositoryID, observation.Repository, recorded.Repository, image,
			domain.ErrRepositoryIdentityMismatch)
	}
	return domain.BaseRevision{
		Repo: recorded.Repository, RepositoryID: recorded.RepositoryID, BaseRef: observation.Branch,
		BaseSHA: observation.TipSHA,
	}, nil
}

func storedRepositoryTip(ctx context.Context, st *store.Store, repo string, repositoryID int64, baseRef string) (domain.BaseRevision, error) {
	var (
		observation domain.RepositoryTipObservation
		found       bool
	)
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		observation, found, err = tx.GetRepositoryTipObservation(ctx, repositoryID)
		return err
	}); err != nil {
		return domain.BaseRevision{}, fmt.Errorf("read the observed tip: %w", err)
	}
	if !found {
		return domain.BaseRevision{}, fmt.Errorf("no observed tip of %s@%s: %w",
			repo, baseRef, exec.ErrInputUnavailable)
	}
	if observation.Repository != repo || observation.Branch != baseRef {
		return domain.BaseRevision{}, fmt.Errorf("the observed tip of repository %d is %s@%s, not %s@%s: %w",
			repositoryID, observation.Repository, observation.Branch, repo, baseRef,
			domain.ErrRepositoryIdentityMismatch)
	}
	return domain.BaseRevision{
		Repo: repo, RepositoryID: repositoryID, BaseRef: baseRef, BaseSHA: observation.TipSHA,
	}, nil
}

func GitCredentialDir(publicationCredentialsDir string) string {
	return filepath.Join(publicationCredentialsDir, "git-credentials")
}

func claudeTransportOptions(cfg ClaudeDriverConfig) publish.TransportOptions {
	return publish.TransportOptions{
		RemoteBase:    DefaultGitHubRemoteBase,
		CredentialDir: GitCredentialDir(cfg.CredentialsDir),
		MirrorDir:     filepath.Join(cfg.StateDir, "git-mirrors"),
	}
}

type claudeOnboardAuthority struct {
	keystore *publish.Keystore
	janitor  *publish.InstallationJanitor
}

func claudeTransport(
	ctx context.Context,
	st *store.Store,
	blobs *signet.BlobStore,
	cfg ClaudeDriverConfig,
	authority *publish.InstallationAuthorityStore,
) (*publish.Transport, *publish.Publisher, *publish.GitHubAppBotIdentityResolver, followUpPosters, *janitorSession, claudeOnboardAuthority, *publish.Reconciler, *publish.ExternalReviewReplier, forgeSweepers, publish.TokenSource, error) {
	client := &http.Client{Timeout: 30 * time.Second}
	keystore, err := publish.NewKeystore(cfg.AuthorityLock, cfg.CredentialsDir)
	if err != nil {
		return nil, nil, nil, followUpPosters{}, nil, claudeOnboardAuthority{}, nil, nil, forgeSweepers{}, nil, err
	}
	recorder, err := publish.NewStoreRecorder(st)
	if err != nil {
		return nil, nil, nil, followUpPosters{}, nil, claudeOnboardAuthority{}, nil, nil, forgeSweepers{}, nil, err
	}
	janitor, err := publish.NewInstallationJanitor(
		keystore, client, DefaultGitHubAPIBase, authority, authority, recorder, recorder, time.Now,
		DefaultJanitorRemovalBound,
	)
	if err != nil {
		return nil, nil, nil, followUpPosters{}, nil, claudeOnboardAuthority{}, nil, nil, forgeSweepers{}, nil, err
	}
	trust, err := publish.NewStoreTrustSource(st)
	if err != nil {
		return nil, nil, nil, followUpPosters{}, nil, claudeOnboardAuthority{}, nil, nil, forgeSweepers{}, nil, err
	}
	minter := publish.NewMinterWithJanitor(
		keystore, client, DefaultGitHubAPIBase, recorder, trust, time.Now, janitor,
	)
	tokens := publish.NewCachedTokenSource(minter, time.Now)
	commitAuthors, err := publish.NewGitHubAppBotIdentityResolver(
		tokens, keystore, client, DefaultGitHubAPIBase, time.Now,
	)
	if err != nil {
		return nil, nil, nil, followUpPosters{}, nil, claudeOnboardAuthority{}, nil, nil, forgeSweepers{}, nil, err
	}
	reviewReplier, err := publish.NewExternalReviewReplier(st, tokens, client, DefaultGitHubAPIBase, commitAuthors, time.Now)
	if err != nil {
		return nil, nil, nil, followUpPosters{}, nil, claudeOnboardAuthority{}, nil, nil, forgeSweepers{}, nil, err
	}
	var sweepers forgeSweepers
	sweepers.handBackLabels, err = publish.NewHandBackLabelRemover(st, publish.NewHandBackLabelTokenSource(minter, time.Now),
		client, DefaultGitHubAPIBase, handBackLabelLookup(projectAuthoritySource(cfg)))
	if err != nil {
		return nil, nil, nil, followUpPosters{}, nil, claudeOnboardAuthority{}, nil, nil, forgeSweepers{}, nil, err
	}
	sweepers.checkReruns, err = publish.NewCheckRerunner(st, publish.NewCheckRerunTokenSource(minter, time.Now),
		client, DefaultGitHubAPIBase)
	if err != nil {
		return nil, nil, nil, followUpPosters{}, nil, claudeOnboardAuthority{}, nil, nil, forgeSweepers{}, nil, err
	}
	transport, err := publish.NewTransport(tokens, claudeTransportOptions(cfg))
	if err != nil {
		return nil, nil, nil, followUpPosters{}, nil, claudeOnboardAuthority{}, nil, nil, forgeSweepers{}, nil, err
	}
	auditor, err := publish.NewGitHubWorkflowAuditor(
		tokens, client, DefaultGitHubAPIBase, time.Now,
	)
	if err != nil {
		return nil, nil, nil, followUpPosters{}, nil, claudeOnboardAuthority{}, nil, nil, forgeSweepers{}, nil, err
	}
	posters, err := composeFollowUpFiler(st, blobs, minter, keystore, client, DefaultGitHubAPIBase, auditor)
	if err != nil {
		return nil, nil, nil, followUpPosters{}, nil, claudeOnboardAuthority{}, nil, nil, forgeSweepers{}, nil, err
	}
	ledger, err := publish.NewStoreLedger(st)
	if err != nil {
		return nil, nil, nil, followUpPosters{}, nil, claudeOnboardAuthority{}, nil, nil, forgeSweepers{}, nil, err
	}
	authorizations, err := publish.NewStoreAuthorizationSource(st)
	if err != nil {
		return nil, nil, nil, followUpPosters{}, nil, claudeOnboardAuthority{}, nil, nil, forgeSweepers{}, nil, err
	}
	publisher := publish.NewPublisher(
		tokens, client, DefaultGitHubAPIBase, auditor, ledger, trust, authorizations,
	)
	if err := transport.AuthorizePublisher(publisher); err != nil {
		return nil, nil, nil, followUpPosters{}, nil, claudeOnboardAuthority{}, nil, nil, forgeSweepers{}, nil, err
	}
	apps, err := keystore.ListApps()
	if err != nil {
		return nil, nil, nil, followUpPosters{}, nil, claudeOnboardAuthority{}, nil, nil, forgeSweepers{}, nil, err
	}
	if len(apps) == 0 {
		return nil, nil, nil, followUpPosters{}, nil, claudeOnboardAuthority{}, nil, nil, forgeSweepers{}, nil, publish.ErrNoAppCredentials
	}
	registrationIDs := make([]int64, 0, len(apps))
	for _, app := range apps {
		registrationIDs = append(registrationIDs, app.AppID)
	}
	session, err := startJanitorSession(ctx, janitor, registrationIDs)
	if err != nil {
		return nil, nil, nil, followUpPosters{}, nil, claudeOnboardAuthority{}, nil, nil, forgeSweepers{}, nil, fmt.Errorf("start installation janitor: %w", err)
	}
	issueReadTokens := publish.NewIssueReadTokenSource(minter, time.Now)
	return transport, publisher, commitAuthors, posters, session,
		claudeOnboardAuthority{keystore: keystore, janitor: janitor},
		publish.NewReconciler(tokens, client, DefaultGitHubAPIBase), reviewReplier, sweepers, issueReadTokens, nil
}

type forgeSweepers struct {
	handBackLabels *publish.HandBackLabelRemover
	checkReruns    *publish.CheckRerunner
}

type followUpPosters struct {
	filer    *publish.FollowUpFiler
	comments *publish.IssueCommentDispatcher
}

func composeFollowUpFiler(st *store.Store, blobs *signet.BlobStore, minter *publish.Minter, keystore *publish.Keystore,
	client *http.Client, baseURL string, auditor publish.WorkflowAuditor,
) (followUpPosters, error) {
	if blobs == nil {
		return followUpPosters{}, errors.New("compose follow-up filer: nil blob store")
	}
	tokens := publish.NewFollowUpFilingTokenSource(minter, time.Now)
	identity, err := publish.NewGitHubAppBotIdentityResolver(tokens, keystore, client, baseURL, time.Now)
	if err != nil {
		return followUpPosters{}, err
	}
	openCard := func(ctx context.Context, tx *store.WriteTx, instanceID domain.ProposalInstanceID, now time.Time) error {
		_, err := signet.OpenFollowUpFilingItem(ctx, tx, blobs, instanceID, now)
		return err
	}
	filer, err := publish.NewFollowUpFiler(st, tokens, client, baseURL, identity, auditor, openCard, time.Now)
	if err != nil {
		return followUpPosters{}, err
	}
	comments, err := publish.NewIssueCommentDispatcher(st, tokens, client, baseURL, identity, auditor, time.Now)
	if err != nil {
		return followUpPosters{}, err
	}
	return followUpPosters{filer: filer, comments: comments}, nil
}

func FollowUpFilerBinding(composition *ClaudeComposition) signet.FollowUpFiler {
	if composition == nil || composition.FollowUpFiler == nil || composition.IssueCommentDispatcher == nil {
		return nil
	}
	return followUpWake{composition.FollowUpFiler, composition.IssueCommentDispatcher}
}

type followUpWake struct {
	filer    *publish.FollowUpFiler
	comments *publish.IssueCommentDispatcher
}

func (w followUpWake) Wake() {
	w.filer.Wake()
	w.comments.Wake()
}

const janitorStartupTimeout = 2 * time.Minute

type janitorRunner interface {
	RunScheduledPass(context.Context) error
	ActiveFor(int64) bool
	RegistrationFaults() []publish.JanitorRegistrationFault
	ChurningRegistrations() []publish.JanitorRegistrationChurn
	IncompleteRegistrations() []publish.JanitorRegistrationIncomplete
	PendingReady(publish.PendingInstallationEnvelope) (int64, bool)
}

type janitorSession struct {
	janitor janitorRunner
}

func startJanitorSession(
	parent context.Context,
	janitor janitorRunner,
	registrationIDs []int64,
) (*janitorSession, error) {
	if janitor == nil {
		return nil, errors.New("nil installation janitor")
	}
	if len(registrationIDs) == 0 {
		return nil, publish.ErrNoAppCredentials
	}
	startupCtx, stopWaiting := context.WithTimeout(parent, janitorStartupTimeout)
	defer stopWaiting()
	if err := janitor.RunScheduledPass(startupCtx); err != nil {
		return nil, fmt.Errorf("installation janitor startup pass: %w", err)
	}
	var (
		missing []error
		holds   []publish.JanitorMintHeldError
	)
	onlyHeld := true
	for _, registrationID := range registrationIDs {
		if janitor.ActiveFor(registrationID) {
			continue
		}
		causes := make([]error, 0, 1)
		for _, fault := range janitor.RegistrationFaults() {
			if fault.RegistrationID == registrationID {
				causes = append(causes, fault.Err)
			}
		}
		for _, churn := range janitor.ChurningRegistrations() {
			if churn.RegistrationID == registrationID {
				causes = append(causes, fmt.Errorf(
					"removal churn for %d consecutive passes",
					churn.ConsecutivePasses,
				))
			}
		}
		for _, incomplete := range janitor.IncompleteRegistrations() {
			if incomplete.RegistrationID == registrationID {
				causes = append(causes, errors.New("reconciliation incomplete: removal budget"))
			}
		}
		registrationHolds, held := mintHoldsOnly(causes)
		onlyHeld = onlyHeld && held
		holds = append(holds, registrationHolds...)
		missing = append(missing, errors.Join(fmt.Errorf(
			"installation janitor did not publish coverage for registration %d",
			registrationID), errors.Join(causes...)))
	}
	if len(missing) == 0 {
		return &janitorSession{janitor: janitor}, nil
	}
	err := errors.Join(missing...)
	if onlyHeld {
		return nil, &JanitorMintHoldsError{Holds: holds, Err: err}
	}
	return nil, err
}

type JanitorMintHoldsError struct {
	Holds []publish.JanitorMintHeldError
	Err   error
}

func (e *JanitorMintHoldsError) Error() string { return e.Err.Error() }

func (e *JanitorMintHoldsError) Unwrap() error { return e.Err }

func (e *JanitorMintHoldsError) RetryAt() time.Time {
	var latest time.Time
	for _, hold := range e.Holds {
		if hold.HeldUntil.After(latest) {
			latest = hold.HeldUntil
		}
	}
	return latest.UTC()
}

func mintHoldsOnly(causes []error) ([]publish.JanitorMintHeldError, bool) {
	if len(causes) == 0 {
		return nil, false
	}
	var holds []publish.JanitorMintHeldError
	for _, cause := range causes {
		found, ok := mintHoldLeaves(cause)
		if !ok {
			return nil, false
		}
		holds = append(holds, found...)
	}
	return holds, true
}

func mintHoldLeaves(err error) ([]publish.JanitorMintHeldError, bool) {
	switch e := err.(type) { //nolint:errorlint // walks every leaf so a hold joined with any other fault is not a hold
	case *publish.JanitorMintHeldError:
		if e == nil || e.HeldUntil.IsZero() {
			return nil, false
		}
		return []publish.JanitorMintHeldError{*e}, true
	case interface{ Unwrap() []error }:
		children := e.Unwrap()
		if len(children) == 0 {
			return nil, false
		}
		var holds []publish.JanitorMintHeldError
		for _, child := range children {
			found, ok := mintHoldLeaves(child)
			if !ok {
				return nil, false
			}
			holds = append(holds, found...)
		}
		return holds, true
	case interface{ Unwrap() error }:
		return mintHoldLeaves(e.Unwrap())
	default:
		return nil, false
	}
}

func JanitorMintHoldsOnly(err error) *JanitorMintHoldsError {
	for err != nil {
		switch e := err.(type) { //nolint:errorlint // only a single-cause chain may carry the hold
		case *JanitorMintHoldsError:
			return e
		case interface{ Unwrap() []error }:
			causes := e.Unwrap()
			if len(causes) != 1 {
				return nil
			}
			err = causes[0]
		case interface{ Unwrap() error }:
			err = e.Unwrap()
		default:
			return nil
		}
	}
	return nil
}

func (s *janitorSession) RunScheduledPass(ctx context.Context) error {
	if s == nil || s.janitor == nil {
		return errors.New("nil installation janitor session")
	}
	return s.janitor.RunScheduledPass(ctx)
}

func (s *janitorSession) RegistrationFaults() []publish.JanitorRegistrationFault {
	if s == nil || s.janitor == nil {
		return nil
	}
	return s.janitor.RegistrationFaults()
}

func (s *janitorSession) PendingReady(
	envelope publish.PendingInstallationEnvelope,
) (int64, bool) {
	if s == nil || s.janitor == nil {
		return 0, false
	}
	return s.janitor.PendingReady(envelope)
}

func (s *janitorSession) Close(context.Context) error {
	return nil
}

type sessionGroup []SessionCloser

func (g sessionGroup) Close(ctx context.Context) error {
	var result error
	for _, session := range g {
		if session != nil {
			result = errors.Join(result, session.Close(ctx))
		}
	}
	return result
}

func (c *ClaudeComposition) ReadinessGate() engine.ProjectReadinessGate {
	if c.readiness == nil {
		return nil
	}
	return c.readiness.gate
}

func (c *ClaudeComposition) stageDriver(blobs *signet.BlobStore) (exec.StageDriver, error) {
	materializer, err := ProductionMaterializer(blobs)
	if err != nil {
		return nil, fmt.Errorf("compose materializer: %w", err)
	}
	return exec.NewMaterializingStageDriver(materializer, c.driver)
}

func ProductionMaterializer(blobs *signet.BlobStore) (*exec.Materializer, error) {
	return exec.NewMaterializer(productionInputSource{blobs: blobs}, exec.MaterializerOptions{
		MaxInputBytes: exec.ProductionMaxInputBytes,
		MaxTotalBytes: exec.ProductionMaxTotalInputBytes,
	})
}

func ProductionSpecificationDeliveryValidator(
	materializer *exec.Materializer,
) func(context.Context, exec.StartSpec) error {
	return productionPromptDeliveryValidator(materializer, engine.ErrSpecificationInputUndeliverable)
}

func ProductionImplementationDeliveryValidator(
	materializer *exec.Materializer,
) func(context.Context, exec.StartSpec) error {
	return productionPromptDeliveryValidator(materializer, engine.ErrProductionInputUndeliverable)
}

func productionPromptDeliveryValidator(
	materializer *exec.Materializer,
	undeliverable error,
) func(context.Context, exec.StartSpec) error {
	return func(ctx context.Context, spec exec.StartSpec) error {
		inputs, err := materializer.Materialize(ctx, spec)
		if err != nil {
			if errors.Is(err, exec.ErrInputTooLarge) {
				return fmt.Errorf("%w: %w", undeliverable, err)
			}
			return err
		}
		if err := claude.ValidatePromptInputs(inputs); err != nil {
			if errors.Is(err, claude.ErrUnsupportedStart) {
				return fmt.Errorf("%w: %w", undeliverable, err)
			}
			return err
		}
		return nil
	}
}

type productionInputSource struct{ blobs *signet.BlobStore }

func (s productionInputSource) OpenContext(
	ctx context.Context, digest domain.Digest,
) (io.ReadCloser, error) {
	body, err := s.blobs.OpenContext(ctx, digest)
	if err != nil {
		if errors.Is(err, signet.ErrBlobNotFound) || errors.Is(err, signet.ErrInvalidDigest) {
			return nil, err
		}
		return nil, fmt.Errorf("open production input: %w",
			errors.Join(exec.ErrInputUnavailable, err))
	}
	return retryableInputReadCloser{ReadCloser: body}, nil
}

type retryableInputReadCloser struct{ io.ReadCloser }

func (r retryableInputReadCloser) Read(p []byte) (int, error) {
	n, err := r.ReadCloser.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		err = errors.Join(exec.ErrInputUnavailable, err)
	}
	return n, err
}

func (r retryableInputReadCloser) Close() error {
	if err := r.ReadCloser.Close(); err != nil {
		return errors.Join(exec.ErrInputUnavailable, err)
	}
	return nil
}

func refTipObserver(
	reconciler *publish.Reconciler,
) func(ctx context.Context, repo, branch string) (string, error) {
	return func(ctx context.Context, repo, branch string) (string, error) {
		obs, err := reconciler.ReconcileRef(ctx, repo, branch)
		if err != nil {
			return "", err
		}
		if !obs.Exists {
			return "", fmt.Errorf("ref %s/%s does not exist", repo, branch)
		}
		return obs.SHA, nil
	}
}
