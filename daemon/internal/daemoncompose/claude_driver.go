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
	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/daemonlock"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/exec/claude"
	"github.com/freeside-ai/freeside/daemon/internal/exec/stage"
	"github.com/freeside-ai/freeside/daemon/internal/export"
	"github.com/freeside-ai/freeside/daemon/internal/exportscan"
	"github.com/freeside-ai/freeside/daemon/internal/macverify"
	"github.com/freeside-ai/freeside/daemon/internal/projectimage"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
	"github.com/freeside-ai/freeside/daemon/internal/wardstore"
)

// Production driver composition (#237): the daemon's -driver=claude mode
// wires the real ward gate, its durable journal and lease adapters, the
// Claude stage driver, and the admission gate the engine records every
// dispatch under. The fake-driver mode is untouched, so the 1A.0 walking
// skeleton keeps its exact behaviour.

// ClaudeDriverConfig is the operator-supplied half of the production
// composition. Everything here is deliberately explicit: a defaulted image,
// endpoint, or identity would put an unaudited value into the durable
// admission record.
type ClaudeDriverConfig struct {
	Judgments  JudgmentConfig
	AgentImage domain.ImageRef
	// AgentBaseImage is the images.agent_base setting: the Freeside Claude
	// agent base a project with no project image runs its warded specifier
	// on (#3705). It is empty when the setting is unset, which Validate
	// refuses for such a project. A project with an image never reads it.
	AgentBaseImage domain.ImageRef
	// RecipeBinding is the recipe_binding of a project with no project image
	// (plan §5.7), nil for a project with one. It takes AgentImage's place:
	// Validate accepts exactly one of the two.
	RecipeBinding *domain.RecipeBinding
	ExporterImage string
	ContainerBin  string
	SeedRoot      string
	StateDir      string
	RigTokenFile  string
	// WriterStopTimeout bounds how long the implementation writer container may
	// run before it must reach observed "stopped" (ward's writer-termination
	// handoff check). Zero keeps ward's built-in default (10m). Production sets
	// it larger because a legitimate implementation can exceed 10m; a too-short
	// bound aborts the run at the writer-termination handoff with a context
	// deadline instead of publishing.
	WriterStopTimeout time.Duration
	// WriterStallInterval is how long a running writer may go without a
	// provider response before the advisory invocation_stalled notice is
	// raised. It never changes WriterStopTimeout. Zero keeps ward's default.
	WriterStallInterval time.Duration
	// Rebuild holds the host-specific inputs for rebuilding a project image
	// when a candidate changes its dependencies within policy (plan §5.7). An
	// empty BaseBuildRef leaves the daemon unable to rebuild: such a candidate
	// then blocks publication as it did before.
	Rebuild projectimage.BuildInputs
	// ImageBuildLimit is how many project-image builds may run at once, from
	// the instance's image_builds setting. Zero or below means one, which is
	// what a configuration with no such setting (the deputy's) runs at.
	ImageBuildLimit   int
	ProviderEndpoints []string
	// The prompt-package files are trusted implementation, specification, and
	// remediation inputs. The daemon derives every digest from ingested bytes.
	PromptPackageFile              string
	SpecificationPromptPackageFile string
	RemediationPromptPackageFile   string
	VendorInstructions             string
	Repo                           string
	RepositoryID                   int64
	BaseRef                        string
	// HandBackLabel is the label the landing batch puts on a pull request
	// it hands back for rework (issue #3160). Empty turns hand-back rework
	// off: no pull request's labels start a cycle and none is removed.
	HandBackLabel string
	// AgentTreeCheckout and AgentTreeCommit name the admitted-agent tree: a
	// local checkout and the exact commit whose policy/ tree admission reads.
	// Every identity the daemon runs under comes from that tree's lineup.
	AgentTreeCheckout, AgentTreeCommit string
	AllowedPaths                       []string
	// SettingsRevisions names the stored settings revisions this
	// configuration was composed from, which every admission records. It is
	// nil for a configuration from a settings file (the deputy).
	SettingsRevisions *domain.SettingsRevisions
	// ProjectID and ApprovedRecipe come from the project's settings, stored
	// or from a settings file. An unattended daemon evaluates the project's
	// readiness only when ProjectID is set; a configuration composed from
	// flags names no project, so it evaluates none and gates nothing on it.
	// ApprovedRecipe is the recipe a settings-file composition's fixed
	// project authority serves (fixedProjectAuthority), which readiness and
	// the gates read, and is required when ProjectID is set. A store
	// composition reads each project's current recipe instead.
	ProjectID      domain.ProjectID
	ApprovedRecipe domain.Digest
	// WriterClass is the project's writer_class setting, nil when unset or
	// composed from flags. Admission resolves each writer attempt's class
	// from it and the task's requirement; unset resolves to the cordon.
	WriterClass *domain.RunnerBackendClass
	// Served lists the projects a stored start serves, in ProjectID order;
	// the project fields above then name the first of them (serving). Empty
	// for a configuration from a settings file or flags, which serves the one
	// project those fields name.
	Served []ServedProject
	// RunConformance executes the store-backed full ward suite against this
	// exact runtime/image/configuration before the engine can admit work.
	RunConformance bool
	// HostVerification names the macOS verification executor; an empty root
	// configures none (ComposeHostVerificationExecutor).
	HostVerification MacverifyExecutorConfig
	// Cordon names the cordoned host launch backend; an empty AgentCLI
	// configures none (composeConfiguredCordon).
	Cordon CordonBackendConfig
	// ExecutionHosts is how the daemon reaches its named execution hosts;
	// an empty launcher socket composes none (composeNamedHosts).
	ExecutionHosts ExecutionHostsConfig
	// StateRoot and CredentialsDir locate the GitHub App authority and
	// credential material the exact-base transport authenticates with.
	StateRoot      string
	CredentialsDir string
	// AuthorityLock is the App authority writer lock held on StateRoot.
	// Start sets it from StartOptions.AppAuthority; the composition opens
	// the authority only under it and refuses a lock on another directory.
	AuthorityLock               *publish.AuthorityWriterLock
	OperatingMode               domain.OperatingMode
	ReviewImage                 string
	ReviewInputRoot             string
	ReviewAuthMode              ward.CodexAuthMode
	ReviewAuthSnapshot          string
	ReviewInstructions          string
	ReviewWorkspaceSizeMB       int64
	ShadowReviewImage           string
	ShadowReviewAuthSnapshot    string
	ShadowReviewWorkspaceSizeMB int64
	ShadowReviewRate            float64

	// ReviewProvider is the routed review provider the reviewer line's
	// harness selects (ResolveReviewSelection, #397).
	ReviewProvider ward.RoutedReviewProvider
	// The review identities, cost owners, models, and efforts are resolved
	// from the reviewer and shadow reviewer lineup lines
	// (ResolveReviewSelection), never set by a flag. An effort is the native
	// value the launch passes. They feed the review sources and the approved
	// configuration digests, which is why they stay beside the review fields.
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
		// The importer's declared-path scope is a containment control (§5.6,
		// §5.8), so unattended work states it explicitly; inheriting a
		// match-everything default would let an agent rewrite any path in the
		// managed repository under a policy nobody wrote.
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
			(c.ReviewAuthSnapshot == "") != (c.ReviewAuthMode == ward.CodexAuthCLIHeld) ||
			c.ReviewInstructions == "" || c.ReviewWorkspaceSizeMB <= 0):
		return fmt.Errorf("review configuration is required in claude driver mode")
	case c.OperatingMode == domain.ModeUnattended && domain.ImageRef(c.ReviewImage).Validate() != nil:
		return fmt.Errorf("-review-image must be digest-pinned")
	case c.OperatingMode == domain.ModeUnattended &&
		(!filepath.IsAbs(c.ReviewInputRoot) || filepath.Clean(c.ReviewInputRoot) != c.ReviewInputRoot):
		return fmt.Errorf("-review-input-root must be a clean absolute path")
	case c.OperatingMode == domain.ModeUnattended && !slices.Contains(ReviewAuthModes, c.ReviewAuthMode):
		// Whether the mode suits the reviewer's harness is checked once the
		// line is resolved (RequireReviewAuthMode).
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

// validateWriterImage checks that the configuration names one image source:
// a project image, or a recipe binding beside the agent base its wards run
// on. A binding's repository and recipe are re-checked against the
// configuration it is composed into, so a stored binding gone stale under a
// changed repository or recipe composes nothing. Admission refuses a warded
// writer for one.
func (c ClaudeDriverConfig) validateWriterImage() error {
	binding := c.RecipeBinding
	switch {
	case binding == nil && c.AgentImage == "":
		return fmt.Errorf("-agent-image is required in claude driver mode")
	case binding == nil:
		return nil
	case c.AgentImage != "":
		return fmt.Errorf("a recipe binding and an agent image are both set: %w", domain.ErrProjectRecipeSourceAmbiguous)
	case c.OperatingMode != domain.ModeUnattended:
		return fmt.Errorf("a project with no project image runs only in unattended mode")
	case c.AgentBaseImage == "":
		return fmt.Errorf("a project with no project image needs the images.agent_base setting, which is unset")
	}
	if err := c.AgentBaseImage.Validate(); err != nil {
		return fmt.Errorf("images.agent_base: %w", err)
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

// noProjectImage reports whether the configured project has no project image.
func (c ClaudeDriverConfig) noProjectImage() bool { return c.RecipeBinding != nil }

// wardImage is the image the composition's wards run when no per-attempt
// selection names one: the project image, or the agent base of a project
// with none.
func (c ClaudeDriverConfig) wardImage() domain.ImageRef {
	if c.noProjectImage() {
		return c.AgentBaseImage
	}
	return c.AgentImage
}

// AdmissionCapabilitySnapshot is the selected mode's engine floor as a
// durable snapshot, for the store policy that re-gates every admission.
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

// AgentExpiryMargin is how far past an attempt's deadline an expiring
// credential must last (§5.4 step 4): slack for the teardown that still holds
// the store after the handoff budget ends.
const AgentExpiryMargin = 5 * time.Minute

// LoadAgentSelection reads the admitted-agent tree at the operator's exact
// commit and returns the selection that admits ward stages through its
// lineup. The tree is read once: a later commit takes effect at the next
// start, so every admission of one daemon run cites one revision. The caller
// sets the attempt budget and the gate once the backend is composed.
func LoadAgentSelection(ctx context.Context, cfg ClaudeDriverConfig) (*engine.AgentSelection, error) {
	tree, revision, err := ReadAgentTree(ctx, cfg.AgentTreeCheckout, cfg.AgentTreeCommit)
	if err != nil {
		return nil, err
	}
	egress := slices.Clone(cfg.ProviderEndpoints)
	slices.Sort(egress)
	return &engine.AgentSelection{
		Tree: tree, LineupRevision: revision, Launch: agentbaseline.RoleLaunch,
		EffectiveEgress: egress, ExpiryMargin: AgentExpiryMargin,
	}, nil
}

// ReadAgentTree reads and parses the admitted-agent tree at an exact commit
// of a local checkout and returns it with its revision.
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

// ReadPromptPackages shares composition's file and role checks with the
// deputy's early validation, without opening a store or writing blobs.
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

// storePromptPackage persists the exact validated bytes by content address;
// composition must not re-read a mutable file after validating its role.
func storePromptPackage(blobs *signet.BlobStore, body []byte) (domain.Digest, error) {
	sum := sha256.Sum256(body)
	digest := domain.Digest(contentaddr.Format(sum[:]))
	if _, err := blobs.Put(digest, bytes.NewReader(body)); err != nil {
		return "", fmt.Errorf("store prompt package: %w", err)
	}
	return digest, nil
}

// AttendedAdmissionFloor is ward's honest base capability class before the
// full conformance suite earns the two unattended-only proofs.
var AttendedAdmissionFloor = []exec.Capability{
	exec.CapDetachableWorkspace,
	exec.CapPostExitExport,
	exec.CapReadOnlyRemount,
}

// unattendedAdmissionFloor is the §5.7 minimum for unattended dispatch: the
// attended handoff floor plus the two capabilities the full conformance suite
// earns. It mirrors ward's own
// unattended floor; the store re-derives the same plan-mandated minimum on
// every admission, so a drift here fails closed rather than admitting less.
var unattendedAdmissionFloor = []exec.Capability{
	exec.CapDetachableWorkspace,
	exec.CapPostExitExport,
	exec.CapReadOnlyRemount,
	exec.CapNetworklessExport,
	exec.CapEnforcedProviderEgress,
}

// ExportRecorder adapts the store's internal-transaction export seam to the
// driver's port (the wardstore adapter precedent: the driver holds no store
// handle, and RecordExecutionExport is not client-visible state). usage
// receives an unattended export's Claude usage capture once the export
// commits, since that export is never collected; nil drops it with a warning
// on logger.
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

// productionReplayFrom carries every field of the driver's replay to the
// engine's. A field left behind is lost silently, as the Claude usage
// capture once was (#2716), so a test pins that the two field sets match.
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

// artifactStore persists released evidence bytes, the immutable artifact rows
// the imported claims name, and the invocation-bound claim record that carries
// the complete labeled AgentClaim set (label and inline text included) for the
// durable review surface. An artifact row alone drops the label and text, so it
// is not that record.
type artifactStore struct {
	blobs *signet.BlobStore
	store *store.Store
}

func (a artifactStore) PutBlob(_ context.Context, digest domain.Digest, body []byte) error {
	if _, err := a.blobs.Put(digest, bytes.NewReader(body)); err != nil {
		return err
	}
	// Put verifies the bytes against the digest, so a stored blob is
	// resolvable by the address the result will name.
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
			// The artifact row names the same bytes the claim does, so it carries
			// the claim's validated media type, size, and recorded time. The
			// source flips to run: an Artifact rides the run channel (the claim
			// is the claim-channel reference for the same digest).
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
		// The claim record and its artifact rows share this transaction, so the
		// invocation-bound record either lands complete or not at all: no artifact
		// row survives without the labeled claim set that names it, and RecordClaims
		// never reports success for a partial record. PutAgentClaims is write-once,
		// so a re-run replaying the identical set converges and a differing set is
		// an ErrImmutableConflict.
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

// transportSeeder adapts the publish transport's exact-base checkouts to the
// driver's Seeder port. These are the only materialization paths that stamp
// the canonical repository name and numeric identity ward refuses to seed a
// workspace without. Anything that becomes a ward SeedBaseCheckout source
// must use FetchBaseWorktree; FetchBase is for the import lane alone.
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

// ClaudeComposition is the live production wiring one daemon run owns.
//
// Unattended admission requires a durable, generation-current
// backend-conformance record. The operator may request a fresh store-backed
// startup pass for this exact composition with -run-conformance; otherwise a
// matching prior pass is restored. The daemon keeps the same conformance
// closure for every scheduled doctor pass.
type ClaudeComposition struct {
	// served is the configuration with the projects this start serves, and
	// leftOut the ones its start checks refused: a project leaves the list
	// when its image record, repository binding, or base doesn't pass, so
	// whatever runs per project reads this one, not the caller's.
	served  ClaudeDriverConfig
	leftOut []LeftOutProject
	// work runs the daemon's own proof passes and probes under memory
	// reservations.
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
	shadowReviewSource              exec.ReviewSource
	reviewAdmission                 engine.ReviewAdmitter
	reviewRecovery                  func(context.Context) error
	ReviewConfigurationDigest       domain.Digest
	shadowReviewConfigurationDigest domain.Digest
	// selectionGate holds the writer role that failed its startup admission
	// check; while it holds one, it refuses every attempt.
	selectionGate              *agentSelectionGate
	shadowReviewRate           float64
	reviewHostInstructions     engine.ReviewHostInstructions
	ContainerBin               string
	env                        engine.AdmissionEnvironment
	specificationPromptPackage domain.Digest
	remediationPromptPackage   domain.Digest
	derive                     engine.AdmissionDerivation
	projectAuthority           engine.ProjectAuthoritySource
	// selectImage selects each unattended writer attempt's image from the
	// admitted-image pointer, and bindImageUpkeep gives it image upkeep's
	// pending-resolution lookup once upkeep is composed. Both are nil for
	// an attended composition, which runs no project image, and for a
	// project with none, whose attempts all name env's agent base.
	selectImage     engine.ImageSelection
	bindImageUpkeep func(func(context.Context, int64) (*domain.ImageUpkeepHold, error))
	// loops are the served repositories' loop entries, which image upkeep and
	// the tip watches run over; ComposeClaudeWorkflow sets them.
	loops []repositoryLoop
	// agentBaseBumps handles the agent_base_bump schedule, empty when no
	// project takes its task; ComposeClaudeWorkflow sets it beside upkeep.
	agentBaseBumps agentBaseBumps
	runConformance func(context.Context) error
	// hostVerification is the macOS verification executor, nil when none
	// is configured.
	hostVerification *macverify.Backend
	// cordon is the cordoned host launch backend, nil when none is
	// configured. Admission places cordoned writer attempts on it, and the
	// driver launches them through cordonGate.
	cordon *ComposedCordon
	// hostConfiguration is the configuration each class under the cordon runs
	// under on each named host, which admission binds
	// (namedHosts.hostConfiguration).
	hostConfiguration engine.HostConfiguration
	// namedHosts are the named hosts a gate is composed for, which admission
	// offers cordoned writers on.
	namedHosts []domain.ExecutionHostID
	// cordonGates is each composed host's cordon gate, the daemon's host's
	// among them when a cordon is configured; check launches run through
	// them (#3627, #3628).
	cordonGates map[domain.ExecutionHostID]*cordonGate
	Closer      SessionCloser
	janitor     *janitorSession
	// observeRepositoryTip is the conditional ref read through the publish
	// reconciler (§5.11 conditional requests) for the active-resource
	// reconciler's tip watch and image upkeep, which feed project-image
	// upkeep (§5.7).
	observeRepositoryTip func(ctx context.Context, repo, branch string) (string, error)
	// fetchTip fetches repo's branch at tipSHA into dir for image upkeep
	// and the readiness check, and returns the repository ID the checkout
	// carries.
	fetchTip func(ctx context.Context, repo, branch, tipSHA, dir string) (int64, error)
	// observePull and observeIssue are the §5.18 completion sweep's
	// conditional reads through the same reconciler.
	observePull  pullObserver
	observeIssue issueObserver
	// mergeBase reads a head's merge base with the target branch through the
	// same reconciler, for hand-back intake (issue #3160).
	mergeBase func(ctx context.Context, repo, baseRef, head string) (string, error)
	// handBackLabels names each project's hand-back label for intake, from
	// the same project authority the gates read (#3209).
	handBackLabels publish.HandBackLabelLookup
	// observeLabelIssues is the label-intake loop's conditional read of the open
	// issues carrying one initiator label, through the same reconciler (#659).
	observeLabelIssues labelIssueObserver
	// evictLabelIssues drops a (repo, label) label-issue cache after a failed
	// durable intake write, so the next tick re-observes unconditionally.
	evictLabelIssues func(repo, label string)
	// observeReview is the §5.16 native-review observation's conditional reads
	// through the same reconciler (issue #497).
	observeReview NativeReviewObserver
	// reviewInvalidate evicts a PR's cached review-activity validators after a
	// failed durable append, so the next tick re-fetches unconditionally rather
	// than riding a 304 and stranding the un-persisted rows (issue #497).
	reviewInvalidate func(repo string, number int)
	// observeCheck reads a ready pull request's required check (#3598).
	observeCheck requiredCheckObserver
	// readJobLog reads a failed required-check job's log tail (#3598).
	readJobLog jobLogReader
	// appBotIdentity resolves the App bot the replier posts as, so the
	// reconciler can skip the bot's own conversation comments (#3127).
	appBotIdentity appBotIdentitySource
	// evictConcluded drops the four conditional-request cache entries owned by
	// a ready resource after its attention item leaves the open state.
	evictConcluded func(domain.ReadyItemPRBinding, *int)
	// readiness evaluates each served project's readiness to run unattended
	// work; nil unless the composition is unattended and names a project
	// (ClaudeDriverConfig.ProjectID).
	readiness *projectReadinessSet
	// issueReadTokens authenticates research fetches of the managed
	// repository's issues; nil when no App transport is composed.
	issueReadTokens publish.TokenSource
	// openIssues lists open issues for the follow-up duplicate search on the
	// same read-only issue grant, never on the publication token; nil when
	// no App transport is composed.
	openIssues *publish.OpenIssueLister
}

// seedAdmittedImagePointer makes the configured agent image the pointer's
// seed (plan §5.7, Project-image upkeep): a repository with no pointer for
// the Claude agent base gets one naming the configured image, whether or not
// it serves the observed tip, since a base no image serves holds attempts
// rather than refusing the start. An existing pointer is never overwritten,
// because once the upkeep job owns it the configured flag may be the older
// image; a disagreement is logged and the pointer kept. Writer selection
// reads the pointer (claudeImageSelector).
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

// ExactBaseFetcher materializes a base commit at dir, which does not
// exist yet, and reports the numeric identity of the repository it fetched
// from. Production binds it to the publication transport's FetchBase.
type ExactBaseFetcher func(ctx context.Context, dir string) (repositoryID int64, err error)

// ObserveCompositionBaseInputs fetches baseSHA once into private scratch and
// reads the project-image inputs from it. The daemon has no checkout of the
// managed repository, and the transport's exact-base fetch is the same proof
// every later boundary uses: the checkout holds baseSHA only when the
// remote's base branch does. repositoryID is the configured repository the
// fetch must have reached.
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
	// "git" from PATH is the binary the transport that fetched dir runs
	// (claudeTransport leaves TransportOptions.GitPath at its default).
	return projectimage.ObserveBaseInputs(ctx, "git", dir, baseSHA, layout)
}

// wardEnforceableEgressProfiles is the closed set of writer egress profiles
// this composition can materialize: the two the ward handoff proxy enforces
// and Suite.Full proves before supports_enforced_provider_egress is declared.
// Listing a profile here lets policy or a capability manifest select it, so a
// profile ward refuses (provider_web_read) must stay out.
func wardEnforceableEgressProfiles() []domain.EgressProfile {
	return []domain.EgressProfile{domain.EgressProviderOnly, domain.EgressProviderRegistry}
}

// followerProve is the Prove a conformance follower runs. A follower or
// scheduled pass waits for memory: it holds nothing a release needs.
func followerProve(
	prove func(ctx context.Context, image domain.ImageRef, wait bool) error,
) func(context.Context, domain.ImageRef) error {
	return func(ctx context.Context, image domain.ImageRef) error { return prove(ctx, image, true) }
}

// composeClaudeDriver builds the production ward gate and Claude driver. Its
// network work is the publication transport's: the janitor's startup pass,
// one read of the base branch's tip (startupRepositoryTip), and one
// exact-base fetch when the project image was built at a commit other than
// that tip. It starts no runtime work unless cfg.RunConformance asks for the
// suite; the caller runs the driver's restart reconciliation before the
// engine loop starts.
// usage receives an unattended writer turn's Claude usage capture when its
// export is recorded; nil, as for a daemon without the Claude collector,
// drops it with a warning. liftDrain lifts a drain a different build
// requested; the start's ward proof calls it first (liftThenProve).
func composeClaudeDriver(
	ctx context.Context, st *store.Store, blobs *signet.BlobStore, cfg ClaudeDriverConfig,
	work daemonWorkRunner, usage engine.ClaudeUsageSink, liftDrain func(context.Context) error, logger *slog.Logger,
) (_ *ClaudeComposition, err error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	agents, err := LoadAgentSelection(ctx, cfg)
	if err != nil {
		return nil, err
	}
	utcNow := func() time.Time { return time.Now().UTC() }
	// The review identities come from the lineup before anything reads them:
	// the approved configuration digests below take them as inputs.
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
	// Resolve the workspace-hydration command before any network-touching
	// composition, so an image the record alone rules out fails at startup
	// without a network round trip.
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
	// A base tree exists only on the remote, so reading it waits for the
	// transport. A janitor pass in progress keeps serving the last complete
	// coverage, so the fetch's installation token needs no coordination. A
	// miss in the engine's pass starts the fetch on the memo's worker, so
	// the pass never waits on it.
	fetchTip := func(fetchCtx context.Context, repo, branch, tipSHA, dir string) (int64, error) {
		checkout, err := transport.FetchBase(fetchCtx, repo, branch, tipSHA, dir)
		if err != nil {
			return 0, err
		}
		return checkout.RepositoryID(), nil
	}
	// Every start refreshes each served repository's stored tip before
	// anything reads it: start selection, the start's conformance pass, and
	// the first admissions.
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
	runtime := ward.NewCLIRuntime(cfg.ContainerBin)
	conformanceLeaser := &AdapterConformanceLeaser{Leaser: adapters.Leaser, Store: st}
	wardConfig := ward.Config{
		AgentImage:    string(cfg.wardImage()),
		ExporterImage: cfg.ExporterImage,
		// The trusted in-image helper's fixed argv, from the gauntlet lane's
		// own contract rather than a string repeated here: the daemon and the
		// image cannot drift apart on how the export is produced.
		ExporterCommand:   export.HelperCommand(),
		SeedRoot:          cfg.SeedRoot,
		ExportRoot:        filepath.Join(cfg.StateDir, "ward-exports"),
		ProviderEndpoints: cfg.ProviderEndpoints,
		// Zero leaves ward's own default in place (config.withDefaults).
		WriterStopTimeout: cfg.WriterStopTimeout,
		StallInterval:     cfg.WriterStallInterval,
		Scanner:           exportscan.Scanner{},
		AuthStoreLeaser:   conformanceLeaser,
		Journal:           adapters.Journal,
		Logger:            logger,
		// Operator input files are read from the same immutable,
		// digest-addressed store admission described them from; ward
		// re-hashes every byte it stages.
		InputBlobs: blobs,
		// The handoff and review namespaces leave the rig once their
		// journal records close, so one deputy hold serves any number of
		// tasks.
		ReleaseRuntimeResources: ProductionRigRuntimeReleaser(cfg.StateDir, cfg.RigTokenFile),
	}
	backend, backendErr := ward.New(runtime, wardConfig)
	if backendErr != nil {
		return nil, fmt.Errorf("compose ward backend: %w", backendErr)
	}
	if err := recoverAdapterConformance(ctx, st, backend, cfg, conformanceLeaser); err != nil {
		return nil, err
	}
	// The Codex review lifecycle, volume leaser, and recovery stay composed
	// whatever the reviewer line's harness, so a restart onto a Claude
	// reviewer still reconciles the review intents and workspaces an
	// earlier Codex reviewer left in the journal.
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
	// One Claude lifecycle and one recovery serve the routed and the shadow
	// Claude source when both run, rather than one per source.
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
		antigravityLifecycle      *ward.CodexReviewLifecycle
		antigravityReviewRecovery func(context.Context) error
	)
	if cfg.OperatingMode == domain.ModeUnattended && cfg.ReviewProvider.Vendor == domain.AgentVendorAntigravity {
		antigravityLifecycle, lifecycleErr = ward.NewAntigravityReviewLifecycle(
			runtime, wardConfig, ProductionRigRuntimeAuthorizer(cfg.StateDir, cfg.RigTokenFile),
		)
		if lifecycleErr != nil {
			return nil, fmt.Errorf("compose Antigravity review lifecycle: %w", lifecycleErr)
		}
		antigravityRecovery, recoveryErr := ward.NewCodexReviewRecovery(
			antigravityLifecycle, adapters.Journal, volumeLeaser, cfg.ReviewInputRoot,
		)
		if recoveryErr != nil {
			return nil, fmt.Errorf("compose Antigravity review recovery: %w", recoveryErr)
		}
		antigravityReviewRecovery = antigravityRecovery.Reconcile
	}
	var shadowReviewSource exec.ReviewSource
	// Each composed review role, with the allowlist its proxy admits, which a
	// review admission snapshot records for the role.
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
		shadowReviewSource, err = ward.NewClaudeReviewSource(ward.CodexReviewSourceConfig{
			Lifecycle: claudeLifecycle, Review: shadowConfig, Journal: adapters.Journal,
			WorkspaceSizeMB: cfg.ShadowReviewWorkspaceSizeMB,
			AuthMode:        ward.CodexAuthSetupToken, AuthIdentityID: cfg.ShadowReviewAuthIdentityID,
			AuthSnapshot: cfg.ShadowReviewAuthSnapshot, InstructionArtifacts: blobs,
			ConfigurationDigest: shadowReviewDigests.Runtime,
			CostOwner:           cfg.ShadowReviewCostOwner, Now: utcNow,
			Admit: ReviewAdmission(st, agents.Tree, shadowRole, utcNow),
		})
		if err != nil {
			return nil, fmt.Errorf("compose Claude shadow review source: %w", err)
		}
	}
	if cfg.OperatingMode == domain.ModeUnattended {
		var forbiddenInstructionPaths []string
		if cfg.ReviewAuthSnapshot != "" {
			forbiddenInstructionPaths = append(forbiddenInstructionPaths, cfg.ReviewAuthSnapshot)
		}
		if cfg.ShadowReviewAuthSnapshot != "" {
			forbiddenInstructionPaths = append(forbiddenInstructionPaths, cfg.ShadowReviewAuthSnapshot)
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
		reviewConfig := RoutedReviewConfig(cfg.ReviewProvider, ward.CodexReviewConfig{
			InputRoot: cfg.ReviewInputRoot, WorkspaceTarget: "/workspace/project",
			ProviderEndpoints: routedRole.EffectiveEgress, ApprovedImage: cfg.ReviewImage,
			ObserverImage: cfg.ExporterImage, Model: cfg.ReviewModel,
			ReasoningEffort: cfg.ReviewReasoningEffort,
			AuthStoreLeaser: adapters.Leaser, AuthState: adapters.AuthState,
			Now: func() time.Time { return time.Now().UTC() }, Journal: adapters.Journal,
			VolumeLifecycleLeaser: volumeLeaser, CLIHeldHome: routedCLIHeldHome(cfg.ReviewProvider, adapters.Leaser),
		})
		sourceConfig := ward.CodexReviewSourceConfig{
			Lifecycle: reviewLifecycle, Review: reviewConfig, Journal: adapters.Journal,
			WorkspaceSizeMB: cfg.ReviewWorkspaceSizeMB, AuthMode: cfg.ReviewAuthMode,
			AuthIdentityID: cfg.ReviewAuthIdentityID, AuthSnapshot: cfg.ReviewAuthSnapshot,
			InstructionArtifacts: blobs,
			ConfigurationDigest:  reviewConfigurationDigest,
			CostOwner:            cfg.ReviewCostOwner, Now: utcNow,
			Admit: ReviewAdmission(st, agents.Tree, routedRole, utcNow),
			Credential: reviewCredential(cfg.ReviewProvider, wardstore.CredentialReader{
				Store: st,
				ReadSetupToken: ProductionSetupTokenReader(
					runtime, cfg.ExporterImage, ProductionRigRuntimeAuthorizer(cfg.StateDir, cfg.RigTokenFile)),
				Now: utcNow,
			}.Read),
		}
		reviewSource, err = newRoutedReviewSource(
			cfg.ReviewProvider, sourceConfig, claudeLifecycle, antigravityLifecycle)
		if err != nil {
			return nil, fmt.Errorf("compose %s review source: %w", cfg.ReviewProvider.HarnessClient, err)
		}
	}
	proveImage := func(runCtx context.Context, image domain.ImageRef, wait bool) error {
		return runClaudeConformance(runCtx, st, transport, backend, cfg, conformanceLeaser, work, image, wait)
	}
	startImage, startOverran, unreadable, err := startClaudeConformance(ctx, st, backend, cfg, started.tips, baseInputs, started.seeds(),
		liftThenProve(liftDrain, func(runCtx context.Context, image domain.ImageRef) error {
			// The start never waits for memory: nothing frees any until the
			// engine runs. A refusal fails the start, which the operator
			// asked to prove ward now.
			return proveImage(runCtx, image, false)
		}), logger)
	if err != nil {
		return nil, err
	}
	// The base of the repository the start image is picked on is the last
	// thing a project can fail on, so from here cfg serves what it will for
	// the daemon's life.
	started = started.without(unreadable)
	cfg = started.cfg
	hostVerification, err := ComposeHostVerificationExecutor(
		ctx, st, cfg.HostVerification, cfg.RunConformance, logger, proveHostVerification)
	if err != nil {
		return nil, err
	}
	// One runner proves the cordon on every host: the daemon's, when a
	// cordon is configured here, and each named host's launcher.
	proofs := newCordonProofs(st, logger)
	trouble := newHostTrouble(st, logger)
	proofs.changed = trouble.changed
	cordonBackend, err := composeConfiguredCordon(ctx, proofs, cfg, transportSeeder{transport: transport})
	if err != nil {
		return nil, err
	}
	cordonRuns, err := cordonRunsRoot(cfg.StateDir)
	if err != nil {
		return nil, err
	}
	gateConfig := cordonGateConfig{
		store: st,
		readToken: wardstore.CredentialReader{
			Store: st,
			ReadSetupToken: ProductionSetupTokenReader(
				runtime, cfg.ExporterImage, ProductionRigRuntimeAuthorizer(cfg.StateDir, cfg.RigTokenFile)),
			Now: utcNow,
		}.Read,
		unattended: cfg.OperatingMode == domain.ModeUnattended,
		scanRoot:   filepath.Join(cfg.StateDir, cordonScanDir), logger: logger,
		hostsChanged: trouble.changed,
	}
	named, err := composeNamedHosts(ctx, cfg, proofs, transportSeeder{transport: transport}, gateConfig, cordonRuns, logger)
	if err != nil {
		return nil, err
	}
	trouble.build, trouble.launcherBuild = cfg.ExecutionHosts.Build, named.otherBuild
	// A canceled cordoned Launch cancels its run for good, so with a cordon
	// the driver's lifetime ends only after every gate detaches, and the
	// gates close first in the session group, before the driver cancels
	// its sessions. Without one the driver lives on ctx as before.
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
		// The first reading is taken before the composition returns, so no
		// launch is placed on the daemon's host by an earlier run's.
		if pressure, err = startHostPressureWatcher(ctx, st, cordon.ReadMemoryPressure, logger); err != nil {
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

	// The follower is composed after the driver, whose pre-job hook reports
	// each unattended start's image to it (conformanceFollower.use).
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
			CommitAuthors: commitAuthors,
			StartAuthors:  admissionauth.NewCommitAuthorCache(),
			// An attempt admitted under configuration A starts only while
			// this process yields A for its image (#3211), on the backend of
			// the class it was admitted to: the ward's per image, the
			// daemon's host's cordon's one configuration (#3472), and on a
			// named host the one its launcher last named for the class
			// (#3630, #3784).
			BackendConfigurationDigestFor: runningConfigurationDigestFor(backend, cordonBackend, named.hostConfiguration),
		},
		Artifacts: artifactStore{blobs: blobs, store: st},
		Volumes:   adapters.Leaser,
		PreJob: func(ctx context.Context, id domain.InvocationID, image domain.ImageRef) error {
			if err := bindRigInvocationResources(cfg.StateDir, cfg.RigTokenFile, id); err != nil {
				return err
			}
			if cfg.OperatingMode == domain.ModeUnattended {
				// Composed below; no start runs before composition ends.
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
	})
	if driverErr != nil {
		// The named hosts' forwards and observers and the pressure watcher
		// already run; stop them.
		return nil, errors.Join(fmt.Errorf("compose claude driver: %w", driverErr), cordonCloser.Close(ctx))
	}

	// Selection activates only when every writer role passes admission for the
	// prompt this daemon runs it on; until then the gate holds every attempt.
	// A marked generation is left to each attempt's admission.
	agents.AttemptBudget = backend.HandoffTimeout()
	writerPrompts := map[domain.RoleName]domain.Digest{
		domain.RoleSpecifier: specificationPromptPackage, domain.RoleImplementer: promptPackage,
		domain.RoleRemediator: remediationPromptPackage,
	}
	selectionGate := newAgentSelectionGate(st, CheckWriterRoles(ctx, st, *agents, writerPrompts, utcNow()))
	agents.Gate = selectionGate.admit
	env := engine.AdmissionEnvironment{
		OperatingMode:             cfg.OperatingMode,
		CredentialMode:            domain.CredentialSubscriptionContained,
		EgressProfile:             domain.EgressProviderOnly,
		EnforceableEgressProfiles: wardEnforceableEgressProfiles(),
		// An unattended attempt's image is selected per attempt
		// (selectImage below); this is the attended composition's, and the
		// agent base of a project with no project image.
		ImageRef:                  cfg.wardImage(),
		PromptPackageDigest:       promptPackage,
		ReviewConfigurationDigest: reviewConfigurationDigest,
		VendorInstructions: engine.VendorInstructionConfig{
			Vendor:   domain.AgentVendorClaude,
			Delivery: domain.VendorInstructionDeliveryAppendFile,
			HostPath: cfg.VendorInstructions,
		},
		// Base and Workspace are per-attempt and supplied by derive below;
		// the static values here would be wrong the moment a second task
		// is submitted.
		Agents: agents,
		// The project revision and writer class come from each
		// admission's project authority read (#3209).
		InstanceSettingsRevision: instanceSettingsRevision(cfg.SettingsRevisions),
	}
	follower = newConformanceFollower(followerConfig{
		Ledger: backend,
		Prove:  followerProve(proveImage),
		Retire: func(runCtx context.Context, image domain.ImageRef) error {
			return backend.RetireConformance(runCtx, string(image), StoreConformanceRecorder{Store: st, Host: domain.DaemonHostID})
		},
		ProveAdapter: func(runCtx context.Context, image domain.ImageRef) error {
			return runAdapterProofRetry(runCtx, st, backend, cfg, conformanceLeaser, work, image)
		},
		// agents is the selection the gate guards, fixed once composed; the
		// recheck runs the start's writer-role check again on it.
		AfterProof: func(runCtx context.Context) {
			if err := selectionGate.recheck(runCtx, func(checkCtx context.Context) *RoleAdmissionError {
				return CheckWriterRoles(checkCtx, st, *agents, writerPrompts, utcNow())
			}, utcNow()); err != nil {
				logger.Warn("recheck the writer roles after an adapter proof", "error", err)
			}
		},
		Start:  startImage,
		Now:    time.Now,
		Logger: logger.With("subsystem", "writer_image_conformance"),
	})
	if startOverran {
		follower.retryAdapterProof(startImage)
	}
	var (
		selectImage     engine.ImageSelection
		bindImageUpkeep func(func(context.Context, int64) (*domain.ImageUpkeepHold, error))
	)
	if cfg.OperatingMode == domain.ModeUnattended && !cfg.noProjectImage() {
		selector := &claudeImageSelector{
			store: st, backend: backend, base: baseInputs, follower: follower,
		}
		selectImage, bindImageUpkeep = selector.selectImage, selector.bindImageUpkeep
	}
	observeRefTip := refTipObserver(reconciler)
	composition := &ClaudeComposition{
		served: cfg, leftOut: started.leftOut,
		work:   work,
		driver: driver, Backend: backend, authority: authority,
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
		reviewAdmission: ReviewAdmitter(st, *agents, reviewRoles),
		reviewRecovery: func(recoveryCtx context.Context) error {
			err := reviewRecovery.Reconcile(recoveryCtx)
			if claudeReviewRecovery != nil {
				err = errors.Join(err, claudeReviewRecovery(recoveryCtx))
			}
			if antigravityReviewRecovery != nil {
				err = errors.Join(err, antigravityReviewRecovery(recoveryCtx))
			}
			return err
		},
		ReviewConfigurationDigest: reviewConfigurationDigest, ContainerBin: cfg.ContainerBin,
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
		// The cordon's pass follows the ward's; it returns only a record
		// the store didn't take or a proof condition it couldn't write, so
		// a failed pass never stops the daemon.
		runConformance: func(runCtx context.Context) error {
			return errors.Join(follower.runScheduled(runCtx), proofs.RunScheduled(runCtx))
		},
		cordon: cordonBackend, hostConfiguration: named.hostConfiguration, namedHosts: named.ids(),
		cordonGates: hostGates,
		// The cordon detaches first, so no session the driver cancels
		// cancels a cordoned run. The follower and the base fetches stop
		// next, so a pass or fetch in flight ends before the janitor its
		// fetches ride on closes.
		Closer:  sessionGroup{cordonCloser, follower, baseInputs, driver, janitor},
		janitor: janitor,
	}
	if cfg.OperatingMode == domain.ModeUnattended && cfg.ProjectID != "" {
		composition.readiness = composeProjectReadiness(st, cfg, reviewConfigurationDigest, projectReadinessGitHub{
			observeTip: observeRefTip, fetchTip: fetchTip, appBotIdentity: commitAuthors,
			baseInputs: readinessBaseInputs(cfg, baseInputs, fetchTip),
		}, utcNow)
	}
	// Last, so nothing after it can fail and leave the passes running.
	trouble.start(ctx)
	return composition, nil
}

// runningConfigurationDigestFor is the start authority's view of which
// configuration this process runs each class under on each host: the ward's
// per writer image and the cordon's one configuration on the daemon's host,
// when a cordon is composed there, a cordoned or uncordoned class's on the
// admission's own named host, as its launcher last named it, and ""
// otherwise, which matches no recorded admission. It reads the same digests
// admission binds (engine.WithAdmission, engine.WithCordonedWriters, and
// engine.WithHostConfigurations), so an admission starts only on the
// backend of the class and host it was admitted to, and one on a named host
// only under that host's own configuration for its class.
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

// startupProofs is the part of ward's backend a start drives.
type startupProofs interface {
	proofRestorer
	ProvenImages() []string
}

// liftThenProve returns the start's ward proof: it lifts a drain a different
// build requested, then runs prove. The start's proof is the first thing a
// start launches, so a new build's lifted row is recorded before its first
// launch, which is what the undo gate (store.CheckUpdateUndo) relies on. The
// proof itself stays behind the drain (daemonWorkRunner.run): a drain this
// build requested is not lifted and still refuses it (#3999). Only the start's
// proof goes through here; later proofs never lift.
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

// startClaudeConformance restores ward's proofs and, with -run-conformance,
// proves the start's image, which it returns. Ward restores the proof of
// every image it could run whose configuration's newest row passed: in
// unattended mode each served repository's recorded images and pointed-to
// one, in attended mode cfg.AgentImage. The start's image is, unattended,
// the image selection picks for the first served repository at its tip among
// the restored proofs, or that repository's pointed-to image when none
// serves the tip, so attempts hold until upkeep acts; attended, it is
// cfg.AgentImage. The other repositories' images are proved when an attempt
// first selects one (conformanceFollower). A project with no image restores
// and proves only its agent base, and reads no pointer and no recorded image,
// even ones an earlier onboarding left. tips and seeds are, per repository,
// the tip and the image the start seeded the pointer from, used when no
// pointer exists. An unattended start that neither proves nor restores any
// proof fails with errBackendConformanceUnavailable.
//
// A repository whose base the start cannot read is left out with every
// project on it, and the next served repository picks the start's image; the
// start fails on it only when no repository is left, as it always has with
// one. A base no image serves leaves nothing out.
//
// A failed proof fails the start whichever project's image it ran: it can't
// be told from the runner's own failure, and an earlier proof of the image
// may still be published.
//
// A proof whose suite passed but whose adapter proof ran out its budget
// (adapterProofOverran) does not fail the start: overran reports it, and
// the caller has the follower retry the adapter proof after the start.
func startClaudeConformance(
	ctx context.Context, st *store.Store, backend startupProofs, cfg ClaudeDriverConfig,
	tips map[int64]domain.BaseRevision, base *baseInputsMemo, seeds map[int64]domain.ImageRef,
	prove func(context.Context, domain.ImageRef) error, logger *slog.Logger,
) (startImage domain.ImageRef, overran bool, leftOut []LeftOutProject, err error) {
	startImage = cfg.wardImage()
	if cfg.OperatingMode == domain.ModeUnattended && !cfg.noProjectImage() {
		type recordedImages struct {
			pointed     domain.ProjectImage
			havePointer bool
			images      []domain.ProjectImage
		}
		recorded := map[int64]recordedImages{}
		var candidates []domain.ImageRef
		if err := st.Read(ctx, func(tx *store.ReadTx) error {
			for _, repository := range cfg.servedRepositories() {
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
		for _, repository := range cfg.servedRepositories() {
			tipSHA, read := tips[repository.RepositoryID].BaseSHA, recorded[repository.RepositoryID]
			// The pointer keeps the name its image was recorded under, so a
			// repository renamed since would refuse every selection, and that
			// refusal ends the pass for every project.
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
		case adapterProofOverran(proveErr):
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

// newRoutedReviewSource builds the routed review source on the provider the
// reviewer line selected. sourceConfig carries the Codex lifecycle; a Claude
// source runs on claudeLifecycle, the one the shadow source shares.
func routedCLIHeldHome(provider ward.RoutedReviewProvider, gate ward.CLIHeldHomeGate) ward.CLIHeldHomeGate {
	if provider.Vendor != domain.AgentVendorAntigravity {
		return nil
	}
	return gate
}

func newRoutedReviewSource(
	provider ward.RoutedReviewProvider, sourceConfig ward.CodexReviewSourceConfig,
	claudeLifecycle, antigravityLifecycle *ward.CodexReviewLifecycle,
) (exec.ReviewSource, error) {
	switch provider.Vendor {
	case domain.AgentVendorCodex:
		sourceConfig.Review.AuthRefresher = ward.NewCodexAuthHTTPRefresher()
		return ward.NewCodexReviewSource(sourceConfig)
	case domain.AgentVendorClaude:
		// A setup token has no refresh, so the source takes no refresher.
		sourceConfig.Lifecycle = claudeLifecycle
		return ward.NewClaudeReviewSource(sourceConfig)
	case domain.AgentVendorAntigravity:
		sourceConfig.Lifecycle = antigravityLifecycle
		return ward.NewAntigravityReviewSource(sourceConfig)
	}
	return nil, fmt.Errorf("no routed review provider for vendor %q", provider.Vendor)
}

// requireApprovedReviewConfiguration re-gates the caller-selected review and
// exporter images before composition can construct a transport or execute the
// conformance runtime against repository content.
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

// requireServedTrustProfile requires an active trust profile that names the
// repository for at least one served repository, and returns unapproved when
// none has one. A served repository with no profile is left to its project's
// readiness, whose trust-profile check holds it, so one unaudited repository
// never stops another's work. Nor does one that names another repository ID
// under a served name match: readiness holds its project too, and the start
// fails with domain.ErrRepositoryIdentityMismatch only when no served
// repository matches. A profile that doesn't decode still fails the start.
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

// ClaudeReviewConfigurationDigest is the trust-profile digest of the routed
// review the reviewer line selected, Codex or Claude. The trust profile must
// approve it before composition goes on (requireApprovedReviewConfiguration),
// so flipping the line to another harness without re-approving refuses.
func ClaudeReviewConfigurationDigest(cfg ClaudeDriverConfig) (domain.Digest, error) {
	provider := cfg.ReviewProvider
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
	}, cfg.ShadowReviewWorkspaceSizeMB, ward.CodexAuthSetupToken,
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

// ShadowReviewCompositionDigest extends ward's invocation-runtime digest with
// the deployment-owned sampling rate. The runtime digest remains the value the
// source and returned evidence re-authenticate; this outer digest is the exact
// independently owner-approved composition from #912.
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

// releasePreJobContainer releases the invocation's pre-job container after
// Backend.PreJob has reaped it. Only the pre-job container: the handoff
// namespace bound beside it is released when the handoff's journal record
// closes. A start retry runs this hook again, so it binds the name again
// before the next probe. A failed release is logged and keeps the name.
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

// ProductionRigRuntimeReleaser is the release half of
// ProductionRigRuntimeAuthorizer: nil without a rig token file, otherwise it
// unbinds names from the held rig. Callers reach it only through
// ward.ReleaseAbsentRuntimeResources (ward.RuntimeResourceReleaser).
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

// StoreConformanceRecorder records each pass a suite reports against Host,
// the execution host the suite ran on. The daemon names the host here,
// never the suite, which builds its record with no host as it builds it
// with no generation (§5.7, Conformance per host).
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
	// Full runs two synthetic handoffs, one per enforced egress profile. Each
	// is a run of its own, minted in the same conf-<16 hex> shape so both sets
	// of objects stay inside the namespace the production rig owns.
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
	// The worktree variant, exactly as the run seed uses: this directory
	// becomes a ward SeedBaseCheckout, and the gate's observer proves the
	// workspace's raw worktree against HEAD, so the repository-only fetch is
	// refused as dirty before conformance can pass. These are the only two
	// production SeedBaseCheckout sources; the publication lane's fetches
	// keep the repository-only shape on purpose.
	// Each pass seeds at the tip the tip watch last stored for the image's
	// own repository, the base a new run on it would start at now, so a
	// pass proves a workspace like the next one admission seeds.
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
	// The suite and the adapter proof run under one reservation, taken
	// before either records anything, so a pass that waits for memory leaves
	// the standing proof in place.
	return work.run(ctx, domain.RestartBlockerProofPass, engine.DaemonWork{
		Kind: domain.ReservationProofPass, ID: id, Size: proofPassSize, VMs: proofPassVMs,
	}, wait, func(ctx context.Context) error {
		return runReservedConformance(ctx, st, backend, cfg, leaser, image, base, runID, registryRunID, nonce, seedDir)
	})
}

// runAdapterProofRetry reruns the adapter proof alone in image, whose ward
// suite proof stands, at the tip the tip watch last stored for the image's
// own repository. It skips the
// suite: the image's suite proof already passed and stays published, and
// rerunning it would add the load that ran the adapter proof out of time.
// Like a follower pass it runs as a restart blocker under its own proof-pass
// reservation and waits for memory, so it waits out the load like any other
// proof pass; a drain or a pause refuses it.
func runAdapterProofRetry(
	ctx context.Context, st *store.Store, backend *ward.Backend, cfg ClaudeDriverConfig,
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
		return proveClaudeAdapter(ctx, st, backend, cfg, image, base, leaser)
	})
}

// conformanceSuiteFixture is the ward suite fixture a proof pass runs. The
// suite seeds the project's real base, so its workspace is a run's size: the
// suite's synthetic default can't hold a real repository, and a seed that
// overflows its volume fails conformance for a reason no run would meet.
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
		Seed: ward.WorkspaceSeed{
			Mode:      ward.SeedBaseCheckout,
			SourceDir: seedDir,
			Base:      base,
		},
	}
}

// runReservedConformance runs the full ward suite on image and then the
// adapter proof in it, under the proof pass's reservation.
func runReservedConformance(
	ctx context.Context, st *store.Store, backend *ward.Backend, cfg ClaudeDriverConfig,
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
	// Only a passed ward suite reaches here, so no new adapter record rests
	// on a failed runner proof. A proof that no subscription can run (the
	// implementer runs another adapter, or every subscription that could run
	// its line is marked or expiring) records nothing, and the adapter's last
	// record stands across an image change: that record is scoped to the
	// harness build its digest names, not the image.
	return proveClaudeAdapter(ctx, st, backend, cfg, image, base, leaser)
}

// claudeAdmissionDerivation supplies the per-attempt workspace, and the
// project's latest observed tip beside it.
//
// The workspace must be derived per attempt (each ward handoff owns its own
// volume) and is derived exactly as the driver derives it, so the gate
// creates the volume the admission recorded. The base is the tip the tip
// watch last stored for the task's project's repository and branch
// (observeRepositoryTip), which a start stores when none is. It is where a
// run that has not been admitted starts: the engine records it on the run
// with the run's first admission and admits every later attempt of the run
// at that recorded base instead, then applies its three exceptions (see
// engine.AdmissionDerivation). With no stored tip for the project's
// repository the attempt holds as input_unavailable rather than starting
// anywhere; a stored tip of another repository or branch, which is what a
// project's repository edit meets until the tip watch follows it (#3210),
// holds it as a repository identity mismatch.
func claudeAdmissionDerivation(st *store.Store) engine.AdmissionDerivation {
	return func(ctx context.Context, id domain.InvocationID, project engine.ProjectAuthority) (string, domain.BaseRevision, error) {
		tip, err := storedRepositoryTip(ctx, st, project.Repo, project.RepositoryID, project.BaseRef)
		if err != nil {
			return "", domain.BaseRevision{}, err
		}
		return claude.WorkspaceFor(id), tip, nil
	}
}

// bindStartupProject binds the configured project to the configured
// repository before the engine loop runs or the API serves a submission
// (#3592). Submission and specifier triage find the issue a bare-URL task
// names through that binding (engine managedSourceIssue), and both run before
// the specifier's admission, the binding's other writer on a root label
// intake has not seen. That admission writes the same binding from this same
// configuration, so binding earlier grants no repository the first admission
// would not. RegisterProject follows a rename, as a new admission does, and
// fails the start with store.ErrImmutableConflict when the row is bound to
// another repository ID, which the first admission would have refused. A
// configuration composed from flags names no project and binds nothing.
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

// startupRepositoryTip reads the tip through observe and stores it through
// the tip watch's own write, before the engine loop can admit anything, and
// returns it for the start to select ward's image at. A stored tip can be
// stale: the branch may have moved, or been reset, while the daemon was
// down, and a first admission before the watch's first pass would record
// it as the run's base. A failed read falls back to a stored tip, which the
// watch then corrects, and fails the start only when none is stored, since
// the daemon then has no base to start at.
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

// instanceSettingsRevision is the composed instance settings revision an
// admission records beside its project's, 0 for a configuration composed
// from a settings file or flags.
func instanceSettingsRevision(revisions *domain.SettingsRevisions) int {
	if revisions == nil {
		return 0
	}
	return revisions.Instance
}

// conformanceBase is the base a proof pass over image seeds at: the stored
// tip of the repository the image's record names (#3210), so one
// repository's image is never proved on another's tree. An image with no
// record, such as a configured agent image this daemon never built, seeds
// at cfg's first repository and branch; an unattended start refuses a project
// whose image has no record. A repository cfg does not serve seeds at the
// tip its own tip watch last stored, on the branch that watch read; a
// missing tip is
// exec.ErrInputUnavailable, and one stored under another repository name is
// domain.ErrRepositoryIdentityMismatch, as storedRepositoryTip reports.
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

// storedRepositoryTip reads the tip observation stored for repositoryID. A
// missing observation is exec.ErrInputUnavailable; one that names another
// repository or branch than repo and baseRef is
// domain.ErrRepositoryIdentityMismatch.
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

// GitCredentialDir is where a git invocation that carries an installation
// token reads it from: a header file written there for that invocation
// only. It sits in the publication credentials directory, beside the
// keystore's own subdirectory, for two reasons: the cordon denies that
// directory to every launch (cordonDaemonDirs), and the file is only as
// private as that denial makes it; and checkpoints exclude it, while the
// state directory is the backup surface no credential may sit in
// (publish.ErrCredentialsInsideStateDir).
func GitCredentialDir(publicationCredentialsDir string) string {
	return filepath.Join(publicationCredentialsDir, "git-credentials")
}

// claudeOnboardAuthority bundles the live keystore and concrete janitor that
// claudeTransport creates on the daemon's writer lock so in-daemon onboarding
// borrows them without widening janitorRunner.
type claudeOnboardAuthority struct {
	keystore *publish.Keystore
	janitor  *publish.InstallationJanitor
}

// claudeTransport builds the authenticated exact-base transport the driver
// seeds workspaces and import checkouts from. It reuses the publication
// lane's App-authority chain and janitor, and also returns the live keystore
// and concrete janitor as claudeOnboardAuthority so in-daemon onboarding
// borrows them without widening janitorRunner. Filing shares that authority
// but mints a separate, narrower token for its issue and identity calls, and
// so does the returned issue-read source the research fetcher authenticates
// with.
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
	// The remover's own token source mints only the label grant, so the
	// publication token never reaches the label call. It runs whether or
	// not a project names a label now, since an edit can name one later
	// (#3209); a pass over projects that name none sends nothing.
	sweepers.handBackLabels, err = publish.NewHandBackLabelRemover(st, publish.NewHandBackLabelTokenSource(minter, time.Now),
		client, DefaultGitHubAPIBase, handBackLabelLookup(projectAuthoritySource(cfg)))
	if err != nil {
		return nil, nil, nil, followUpPosters{}, nil, claudeOnboardAuthority{}, nil, nil, forgeSweepers{}, nil, err
	}
	// The rerunner's token holds only actions:write, which publication
	// never gets (#3598).
	sweepers.checkReruns, err = publish.NewCheckRerunner(st, publish.NewCheckRerunTokenSource(minter, time.Now),
		client, DefaultGitHubAPIBase)
	if err != nil {
		return nil, nil, nil, followUpPosters{}, nil, claudeOnboardAuthority{}, nil, nil, forgeSweepers{}, nil, err
	}
	transport, err := publish.NewTransport(
		tokens,
		publish.TransportOptions{RemoteBase: DefaultGitHubRemoteBase, CredentialDir: GitCredentialDir(cfg.CredentialsDir)},
	)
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
	// Research reads the managed repository's issues on its own read-only
	// grant, never on the publication token.
	issueReadTokens := publish.NewIssueReadTokenSource(minter, time.Now)
	return transport, publisher, commitAuthors, posters, session,
		claudeOnboardAuthority{keystore: keystore, janitor: janitor},
		publish.NewReconciler(tokens, client, DefaultGitHubAPIBase), reviewReplier, sweepers, issueReadTokens, nil
}

// forgeSweepers are the minute sweepers that each send one kind of GitHub
// write on a token narrowed to it.
type forgeSweepers struct {
	handBackLabels *publish.HandBackLabelRemover
	checkReruns    *publish.CheckRerunner
}

// followUpPosters are the dispatchers that post what a human approved from a
// finding: follow-up issues and comments on the open issue a finding
// duplicates.
type followUpPosters struct {
	filer    *publish.FollowUpFiler
	comments *publish.IssueCommentDispatcher
}

// composeFollowUpFiler keeps both dispatchers' issue calls and bot identity
// reads on the filing grant. Sharing the publication resolver would widen this
// path. auditor is the publisher's workflow auditor, which reads workflow
// files for both dispatchers' workflow rechecks on the publication grant's
// contents read; the filing grant carries no contents permission.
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

// FollowUpFilerBinding is read after composition, when a committed approve of
// a filing or comment wakes both dispatchers. A fake-driver composition must
// return a genuinely nil interface.
func FollowUpFilerBinding(composition *ClaudeComposition) signet.FollowUpFiler {
	if composition == nil || composition.FollowUpFiler == nil || composition.IssueCommentDispatcher == nil {
		return nil
	}
	return followUpWake{composition.FollowUpFiler, composition.IssueCommentDispatcher}
}

// followUpWake wakes both dispatchers: an approve wakes the one whose card it
// decided, and the other's pass finds nothing new to do.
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

// janitorSession exposes the daemon's janitor to the composition: its
// coverage diagnostics, and the scheduled pass the §5.16 scheduler's janitor
// kind fires. The pre-1B always-on goroutine is
// gone — startJanitorSession primes coverage with one synchronous pass (the
// same coverage-before-ready startup gate the loop start used to provide)
// and the durable scheduler owns every later pass; a pass failure there
// stops the scheduler loop, which stays daemon-fatal exactly as a stopped
// janitor was.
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
		return nil, errors.Join(fmt.Errorf(
			"installation janitor did not publish coverage for registration %d",
			registrationID), errors.Join(causes...))
	}
	return &janitorSession{janitor: janitor}, nil
}

// RunScheduledPass is the scheduler-fired janitor pass (§5.16 janitor kind).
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

// PendingReady is the janitor's onboarding transition signal, exposed for
// the installation-poll schedule kind.
func (s *janitorSession) PendingReady(
	envelope publish.PendingInstallationEnvelope,
) (int64, bool) {
	if s == nil || s.janitor == nil {
		return 0, false
	}
	return s.janitor.PendingReady(envelope)
}

// Close is retained for the session-group shape; the janitor holds no
// goroutine to stop, and the scheduler's context owns pass cancellation.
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

// stageDriver wraps the Claude driver in the production materializing seam,
// so digest verification always completes before an intent is committed.
// ReadinessGate is the composition's project readiness gate
// (projectReadinessSet.gate), nil when it evaluates no project's readiness.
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

// productionInputSource separates an operational filesystem refusal from a
// durable missing/corrupt input. Only the former may hold an outbox item for a
// later pass; the materializer keeps the permanent signet sentinels loud.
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

// refTipObserver reads a branch's tip SHA through the reconciler's
// conditional ref read. A 304 returns the cached SHA, so a caller that
// shares the cache must compare SHAs, not trust NotModified. An absent ref
// is an error: both watches need a tip to compare.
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
